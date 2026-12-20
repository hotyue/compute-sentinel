// Package store 服务端存储：VictoriaMetrics（时序）+ SQLite（用户/会话/令牌）。
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// VMClient VictoriaMetrics 单节点客户端（HTTP API，PromQL 兼容）。
type VMClient struct {
	BaseURL string
	HTTP    *http.Client
}

// NewVMClient 创建 VM 客户端。baseURL 形如 http://host:8428。
func NewVMClient(baseURL string) *VMClient {
	return &VMClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTP:    &http.Client{Timeout: 15 * time.Second},
	}
}

// Import 通过 VM 的 JSON line 协议批量写入时序数据。
// 每行格式: {"metric":"<name>","labels":{...},"values":[[ts_ms,val],...]}
func (v *VMClient) Import(ctx context.Context, lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.BaseURL+"/api/v1/import", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := v.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("VM import: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		snip, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("VM import returned %d: %s", resp.StatusCode, strings.TrimSpace(string(snip)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// QueryRange 透传 PromQL 范围查询原始 JSON（/api/v1/query_range）。
func (v *VMClient) QueryRange(ctx context.Context, promQL, start, end, step string) ([]byte, error) {
	q := url.Values{}
	q.Set("query", promQL)
	q.Set("start", start)
	q.Set("end", end)
	q.Set("step", step)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.BaseURL+"/api/v1/query_range?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := v.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("VM query_range: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("VM query_range returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

// QueryInstant 透传 PromQL 即时查询原始 JSON（/api/v1/query）。
func (v *VMClient) QueryInstant(ctx context.Context, promQL, ts string) ([]byte, error) {
	q := url.Values{}
	q.Set("query", promQL)
	if ts != "" {
		q.Set("time", ts)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.BaseURL+"/api/v1/query?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := v.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("VM query: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("VM query returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

// LabelValues 返回某标签的全部取值（如 server 标签 → 已注册 agent 列表）。
func (v *VMClient) LabelValues(ctx context.Context, label string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.BaseURL+"/api/v1/label/"+url.PathEscape(label)+"/values", nil)
	if err != nil {
		return nil, err
	}
	resp, err := v.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("VM label values: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("VM label values returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("VM label values decode: %w", err)
	}
	return out.Data, nil
}