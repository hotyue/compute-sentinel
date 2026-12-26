// Package pusher 负责 agent 向 server 上报指标：HTTP JSON 批量推送 + token 鉴权 + 断网本地缓存重发。
package pusher

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hotyue/compute-sentinel/internal/model"
)

// Target 一个上报目标。
type Target struct {
	URL   string
	Token string
}

const (
	spoolFile     = "spool.jsonl"
	maxSpoolLines = 20000
	ingestTimeout = 10 * time.Second
)

// Pusher 上报器。
type Pusher struct {
	targets  []Target
	client   *http.Client
	spoolDir string
	mu       sync.Mutex
}

// New 创建上报器。dataDir 用于断网缓存。
func New(targets []Target, dataDir string) *Pusher {
	return &Pusher{
		targets:  targets,
		client:   &http.Client{Timeout: ingestTimeout},
		spoolDir: dataDir,
	}
}

// Push 上报一次采集结果。全部目标失败时写入本地缓存，返回错误。
func (p *Pusher) Push(ctx context.Context, rep *model.Report) error {
	if len(p.targets) == 0 {
		return fmt.Errorf("no targets configured")
	}
	body, err := json.Marshal(rep)
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}
	var lastErr error
	for _, t := range p.targets {
		if err := p.post(ctx, t, body); err == nil {
			p.flushSpool(ctx) // 成功后顺带清积压（best-effort）
			return nil
		} else {
			lastErr = err
		}
	}
	if serr := p.spool(body); serr != nil {
		return fmt.Errorf("%w; spool failed too: %v", lastErr, serr)
	}
	return lastErr
}

func (p *Pusher) post(ctx context.Context, t Target, body []byte) error {
	u := strings.TrimRight(t.URL, "/") + "/api/v1/ingest"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.Token)
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		snip, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("server %s returned %d: %s", t.URL, resp.StatusCode, strings.TrimSpace(string(snip)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// spool 将一条报告追加到本地缓存文件，超过上限时丢弃最旧的。
func (p *Pusher) spool(body []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := os.MkdirAll(p.spoolDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(p.spoolDir, spoolFile)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(body, '\n')); err != nil {
		f.Close()
		return err
	}
	f.Close()
	p.trimSpool(path)
	return nil
}

func (p *Pusher) trimSpool(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) <= maxSpoolLines {
		return
	}
	lines = lines[len(lines)-maxSpoolLines:]
	_ = os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

// flushSpool 将积压报告逐个重发到第一个可用目标，仍失败的保留。
func (p *Pusher) flushSpool(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	path := filepath.Join(p.spoolDir, spoolFile)
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	var failed []string
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		ok := false
		for _, t := range p.targets {
			if p.post(ctx, t, []byte(line)) == nil {
				ok = true
				break
			}
		}
		if !ok {
			failed = append(failed, line)
		}
	}
	if len(failed) == 0 {
		_ = os.Remove(path)
	} else if len(failed) < len(lines) {
		_ = os.WriteFile(path, []byte(strings.Join(failed, "\n")+"\n"), 0o644)
	}
}