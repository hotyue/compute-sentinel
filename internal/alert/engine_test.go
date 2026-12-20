package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// fakeQuerier 可编程的即时查询桩。
type fakeQuerier struct {
	mu   sync.Mutex
	resp []byte
	err  error
}

func (f *fakeQuerier) QueryInstant(ctx context.Context, promQL, ts string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resp, f.err
}

func (f *fakeQuerier) set(resp []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resp = resp
}

var emptyResp = []byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`)

// respWith 构造含一条序列的 VM 即时查询响应。
func respWith(labels map[string]string, value string) []byte {
	m := map[string]any{"metric": labels, "value": []any{float64(time.Now().UnixMilli()), value}}
	b, _ := json.Marshal(map[string]any{
		"status": "success",
		"data":   map[string]any{"resultType": "vector", "result": []any{m}},
	})
	return b
}

// mockBark 记录收到的推送。
type mockBark struct {
	mu   sync.Mutex
	msgs []map[string]any
}

func (m *mockBark) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		m.mu.Lock()
		m.msgs = append(m.msgs, p)
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}
}

func (m *mockBark) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.msgs)
}

func newTestEngine(t *testing.T) (*Engine, *Store, *fakeQuerier, *mockBark) {
	t.Helper()
	db, err := sql.Open("sqlite", t.TempDir()+"/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	mock := &mockBark{}
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)
	_, err = st.CreateChannel(Channel{
		Name: "bark-mock", Type: ChannelBark, Enabled: true,
		Config: `{"server_url":"` + srv.URL + `","key":"***"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	q := &fakeQuerier{resp: emptyResp}
	e := NewEngine(st, q, 30*time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return e, st, q, mock
}

func TestFiringAndResolved(t *testing.T) {
	e, st, q, mock := newTestEngine(t)
	ctx := context.Background()
	_, err := st.CreateRule(Rule{Name: "cpu-high", Expr: "cs_cpu_util_pct > 90", ForSec: 0, Severity: "critical", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	q.set(respWith(map[string]string{"server": "t480-dev"}, "95.2"))
	e.tick(ctx)

	events, _ := st.ListEvents(10)
	if len(events) != 1 || events[0].State != "firing" {
		t.Fatalf("want 1 firing event, got %+v", events)
	}
	if events[0].Detail != "server=t480-dev = 95.2" {
		t.Errorf("detail = %q", events[0].Detail)
	}
	if mock.count() != 1 {
		t.Fatalf("want 1 notification, got %d", mock.count())
	}

	// 持续违规：不重复发（repeat=0）
	e.tick(ctx)
	if mock.count() != 1 {
		t.Errorf("repeat notification should not fire with repeat_sec=0, got %d", mock.count())
	}
	events, _ = st.ListEvents(10)
	if len(events) != 1 {
		t.Errorf("want still 1 event, got %d", len(events))
	}

	// 恢复
	q.set(emptyResp)
	e.tick(ctx)
	events, _ = st.ListEvents(10)
	if len(events) != 2 || events[0].State != "resolved" {
		t.Fatalf("want resolved event, got %+v", events)
	}
	if mock.count() != 2 {
		t.Errorf("want 2 notifications, got %d", mock.count())
	}
}

func TestForDuration(t *testing.T) {
	e, st, q, mock := newTestEngine(t)
	ctx := context.Background()
	_, err := st.CreateRule(Rule{Name: "temp", Expr: "cs_gpu_temp_c > 85", ForSec: 60, Severity: "warn", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	e.now = func() time.Time { return base }
	q.set(respWith(map[string]string{"server": "t480-dev", "gpu_index": "0"}, "91.0"))

	e.tick(ctx) // 首次违规 → pending
	if n := len(mustEvents(t, st)); n != 0 || mock.count() != 0 {
		t.Fatalf("for=60s: first tick should only be pending, events=%d msgs=%d", n, mock.count())
	}

	e.now = func() time.Time { return base.Add(30 * time.Second) }
	e.tick(ctx) // 30s < 60s → 仍 pending
	if n := len(mustEvents(t, st)); n != 0 {
		t.Fatalf("30s should still be pending, events=%d", n)
	}

	e.now = func() time.Time { return base.Add(61 * time.Second) }
	e.tick(ctx) // ≥60s → firing
	events := mustEvents(t, st)
	if len(events) != 1 || events[0].State != "firing" {
		t.Fatalf("want firing after 61s, got %+v", events)
	}
	if mock.count() != 1 {
		t.Errorf("want 1 notification, got %d", mock.count())
	}
}

func TestRepeatNotify(t *testing.T) {
	e, st, q, mock := newTestEngine(t)
	ctx := context.Background()
	_, err := st.CreateRule(Rule{Name: "disk", Expr: "cs_disk_used_pct > 90", ForSec: 0, RepeatSec: 100, Severity: "warn", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	e.now = func() time.Time { return base }
	q.set(respWith(map[string]string{"server": "t480-dev", "mount": "/"}, "93.0"))

	e.tick(ctx) // firing，第 1 条
	if mock.count() != 1 {
		t.Fatalf("want 1 msg, got %d", mock.count())
	}

	e.now = func() time.Time { return base.Add(50 * time.Second) }
	e.tick(ctx) // 50s < 100s → 不重发
	if mock.count() != 1 {
		t.Errorf("repeat not due, got %d msgs", mock.count())
	}

	e.now = func() time.Time { return base.Add(110 * time.Second) }
	e.tick(ctx) // ≥100s → 重复提醒
	if mock.count() != 2 {
		t.Errorf("want repeat notification, got %d msgs", mock.count())
	}
	if n := len(mustEvents(t, st)); n != 1 {
		t.Errorf("repeat should not add events, got %d", n)
	}
}

func TestDisabledRuleIgnored(t *testing.T) {
	e, st, q, mock := newTestEngine(t)
	_, err := st.CreateRule(Rule{Name: "off", Expr: "cs_cpu_util_pct > 90", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	q.set(respWith(map[string]string{"server": "x"}, "99"))
	e.tick(context.Background())
	if len(mustEvents(t, st)) != 0 || mock.count() != 0 {
		t.Fatal("disabled rule should not fire")
	}
}

func TestQueryErrorKeepsState(t *testing.T) {
	e, st, q, _ := newTestEngine(t)
	ctx := context.Background()
	_, _ = st.CreateRule(Rule{Name: "r", Expr: "bad{", ForSec: 0, Enabled: true})
	q.set(respWith(map[string]string{"server": "x"}, "99"))
	e.tick(ctx) // firing
	if len(mustEvents(t, st)) != 1 {
		t.Fatal("want firing")
	}
	q.mu.Lock()
	q.err = sql.ErrConnDone
	q.mu.Unlock()
	e.tick(ctx) // 查询失败 → 状态保持，不误发恢复
	events := mustEvents(t, st)
	if len(events) != 1 || events[0].State != "firing" {
		t.Fatalf("query error must not resolve, got %+v", events)
	}
}

func mustEvents(t *testing.T, st *Store) []Event {
	t.Helper()
	events, err := st.ListEvents(100)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestParseInstant(t *testing.T) {
	body := respWith(map[string]string{"server": "t480-dev", "__name__": "cs_cpu_util_pct"}, "95.2")
	got, err := parseInstant(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 series, got %d", len(got))
	}
	// __name__ 不进指纹
	if got[0].fingerprint != "server=t480-dev" {
		t.Errorf("fingerprint = %q", got[0].fingerprint)
	}
	if got[0].value != "95.2" {
		t.Errorf("value = %q", got[0].value)
	}

	empty, _ := parseInstant(emptyResp)
	if len(empty) != 0 {
		t.Errorf("want empty, got %v", empty)
	}
	if _, err := parseInstant([]byte(`{"status":"error"}`)); err == nil {
		t.Error("want error for status=error")
	}
	if _, err := parseInstant([]byte(`not json`)); err == nil {
		t.Error("want error for bad json")
	}
}