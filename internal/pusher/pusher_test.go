package pusher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hotyue/compute-sentinel/internal/model"
)

type recordedRequest struct {
	path        string
	auth        string
	contentType string
	body        []byte
}

type fakeServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []recordedRequest
	accept   atomic.Value // func(agentID string) bool；nil 表示接受全部
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	fs := &fakeServer{}
	fs.accept.Store(func(string) bool { return true })
	fs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 0, 512)
		buf := make([]byte, 4096)
		for {
			n, err := r.Body.Read(buf)
			body = append(body, buf[:n]...)
			if err != nil {
				break
			}
		}
		fs.mu.Lock()
		fs.requests = append(fs.requests, recordedRequest{r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), body})
		fs.mu.Unlock()
		accept := fs.accept.Load()
		var rep model.Report
		_ = json.Unmarshal(body, &rep)
		if accept.(func(string) bool)(rep.AgentID) {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
		}
	}))
	t.Cleanup(fs.Server.Close)
	return fs
}

func (fs *fakeServer) setAccept(f func(string) bool) {
	if f == nil {
		f = func(string) bool { return true }
	}
	fs.accept.Store(f)
}

func (fs *fakeServer) requestCount() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return len(fs.requests)
}

func (fs *fakeServer) lastRequest() recordedRequest {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.requests[len(fs.requests)-1]
}

func sampleReport(agentID string) *model.Report {
	return &model.Report{AgentID: agentID, TS: 1700000000000}
}

func spoolLines(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, spoolFile))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func TestPushSuccess(t *testing.T) {
	srv := newFakeServer(t)
	p := New([]Target{{URL: srv.URL, Token: "tok-1"}}, t.TempDir())
	if err := p.Push(context.Background(), sampleReport("host-a")); err != nil {
		t.Fatal(err)
	}
	if srv.requestCount() != 1 {
		t.Fatalf("want 1 request, got %d", srv.requestCount())
	}
	req := srv.lastRequest()
	if req.path != "/api/v1/ingest" {
		t.Errorf("path = %q", req.path)
	}
	if req.auth != "Bearer tok-1" {
		t.Errorf("auth = %q", req.auth)
	}
	if req.contentType != "application/json" {
		t.Errorf("content-type = %q", req.contentType)
	}
	var rep model.Report
	if err := json.Unmarshal(req.body, &rep); err != nil || rep.AgentID != "host-a" {
		t.Errorf("body decode: %v %+v", err, rep)
	}
}

func TestPushTrailingSlashURL(t *testing.T) {
	srv := newFakeServer(t)
	p := New([]Target{{URL: srv.URL + "/", Token: "t"}}, t.TempDir())
	if err := p.Push(context.Background(), sampleReport("h")); err != nil {
		t.Fatal(err)
	}
	if got := srv.lastRequest().path; got != "/api/v1/ingest" {
		t.Errorf("path = %q (double slash?)", got)
	}
}

func TestPushFallbackToSecondTarget(t *testing.T) {
	bad := newFakeServer(t)
	bad.setAccept(func(string) bool { return false })
	good := newFakeServer(t)
	p := New([]Target{{URL: bad.URL, Token: "t1"}, {URL: good.URL, Token: "t2"}}, t.TempDir())
	if err := p.Push(context.Background(), sampleReport("h")); err != nil {
		t.Fatal(err)
	}
	if bad.requestCount() != 1 || good.requestCount() != 1 {
		t.Errorf("bad=%d good=%d, want 1/1", bad.requestCount(), good.requestCount())
	}
}

func TestPushAllFailSpools(t *testing.T) {
	srv := newFakeServer(t)
	srv.setAccept(func(string) bool { return false })
	dir := t.TempDir()
	p := New([]Target{{URL: srv.URL, Token: "t"}}, dir)
	err := p.Push(context.Background(), sampleReport("host-offline"))
	if err == nil {
		t.Fatal("all targets failed, want error")
	}
	if !strings.Contains(err.Error(), "returned 500") {
		t.Errorf("error should include status: %v", err)
	}
	lines := spoolLines(t, dir)
	if len(lines) != 1 {
		t.Fatalf("want 1 spooled line, got %d", len(lines))
	}
	var rep model.Report
	if err := json.Unmarshal([]byte(lines[0]), &rep); err != nil || rep.AgentID != "host-offline" {
		t.Errorf("spooled line: %v %+v", err, rep)
	}
}

func TestPushNoTargets(t *testing.T) {
	dir := t.TempDir()
	p := New(nil, dir)
	if err := p.Push(context.Background(), sampleReport("h")); err == nil {
		t.Error("no targets must be an error, not silent success")
	}
	if _, err := os.Stat(filepath.Join(dir, spoolFile)); !os.IsNotExist(err) {
		t.Error("no spool file should be created when there are no targets")
	}
}

func TestFlushSpoolOnSuccess(t *testing.T) {
	srv := newFakeServer(t)
	srv.setAccept(func(string) bool { return false })
	dir := t.TempDir()
	p := New([]Target{{URL: srv.URL, Token: "t"}}, dir)
	if err := p.Push(context.Background(), sampleReport("old")); err == nil {
		t.Fatal("expected first push to fail and spool")
	}
	if len(spoolLines(t, dir)) != 1 {
		t.Fatal("expected 1 spooled line")
	}
	srv.setAccept(nil) // 恢复
	if err := p.Push(context.Background(), sampleReport("new")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, spoolFile)); !os.IsNotExist(err) {
		t.Error("spool file should be removed after successful flush")
	}
	if srv.requestCount() < 3 { // 1 失败 + 1 新 + 1 重发
		t.Errorf("want >= 3 requests, got %d", srv.requestCount())
	}
}

func TestFlushSpoolPartialFailureKeepsFailed(t *testing.T) {
	srv := newFakeServer(t)
	srv.setAccept(func(string) bool { return false })
	dir := t.TempDir()
	p := New([]Target{{URL: srv.URL, Token: "t"}}, dir)
	_ = p.Push(context.Background(), sampleReport("bad"))
	_ = p.Push(context.Background(), sampleReport("good"))
	if len(spoolLines(t, dir)) != 2 {
		t.Fatal("expected 2 spooled lines")
	}
	srv.setAccept(func(id string) bool { return id == "good" || id == "trigger" })
	if err := p.Push(context.Background(), sampleReport("trigger")); err != nil {
		t.Fatal(err)
	}
	lines := spoolLines(t, dir)
	if len(lines) != 1 {
		t.Fatalf("want only the failed line kept, got %d lines", len(lines))
	}
	var rep model.Report
	if err := json.Unmarshal([]byte(lines[0]), &rep); err != nil || rep.AgentID != "bad" {
		t.Errorf("kept line = %+v %v, want AgentID=bad", rep, err)
	}
}

func TestFlushSpoolAllFailLeavesFileUntouched(t *testing.T) {
	srv := newFakeServer(t)
	srv.setAccept(func(string) bool { return false })
	dir := t.TempDir()
	p := New([]Target{{URL: srv.URL, Token: "t"}}, dir)
	_ = p.Push(context.Background(), sampleReport("stuck"))
	srv.setAccept(func(id string) bool { return id == "trigger" })
	if err := p.Push(context.Background(), sampleReport("trigger")); err != nil {
		t.Fatal(err)
	}
	lines := spoolLines(t, dir)
	if len(lines) != 1 {
		t.Fatalf("spool should still hold the stuck line, got %d", len(lines))
	}
	var rep model.Report
	if err := json.Unmarshal([]byte(lines[0]), &rep); err != nil || rep.AgentID != "stuck" {
		t.Errorf("spool line = %+v %v", rep, err)
	}
}

func TestSpoolTrimKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	for i := 0; i < maxSpoolLines+3; i++ {
		fmt.Fprintf(&sb, "line-%d\n", i)
	}
	if err := os.WriteFile(filepath.Join(dir, spoolFile), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	p := New(nil, dir)
	if err := p.spool([]byte("newest")); err != nil {
		t.Fatal(err)
	}
	lines := spoolLines(t, dir)
	if len(lines) != maxSpoolLines {
		t.Fatalf("want %d lines after trim, got %d", maxSpoolLines, len(lines))
	}
	if lines[0] != "line-4" {
		t.Errorf("oldest 4 lines should be dropped (pre-existing +3, then appended 1), first = %q", lines[0])
	}
	if lines[len(lines)-1] != "newest" {
		t.Errorf("last line = %q", lines[len(lines)-1])
	}
}

func TestSpoolCreatesNestedDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "data")
	p := New(nil, dir)
	if err := p.spool([]byte(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	if lines := spoolLines(t, dir); len(lines) != 1 {
		t.Errorf("want 1 line, got %d", len(lines))
	}
}
