package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// Querier 即时查询接口（*store.VMClient 满足）。
type Querier interface {
	QueryInstant(ctx context.Context, promQL, ts string) ([]byte, error)
}

// Engine 告警评估引擎：周期执行规则 → 状态机 → 事件 + 通知。
type Engine struct {
	store    *Store
	vm       Querier
	interval time.Duration
	log      *slog.Logger
	now      func() time.Time // 时间源（测试可注入）

	mu    sync.Mutex
	state map[int64]*ruleState
}

type ruleState struct {
	series map[string]*seriesState // fingerprint → 状态
}

type seriesState struct {
	firstViolated time.Time // 首次观察到违规（pending 起点）
	firing        bool
	lastNotified  time.Time
	lastValue     string
}

// NewEngine 创建引擎。interval 为评估周期。
func NewEngine(st *Store, vm Querier, interval time.Duration, log *slog.Logger) *Engine {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &Engine{store: st, vm: vm, interval: interval, log: log, now: time.Now, state: map[int64]*ruleState{}}
}

// Run 启动评估循环（阻塞，ctx 取消时退出）。
func (e *Engine) Run(ctx context.Context) {
	e.safeTick(ctx)
	t := time.NewTicker(e.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.safeTick(ctx)
		}
	}
}

func (e *Engine) safeTick(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			e.log.Error("alert tick panic", "panic", r)
		}
	}()
	e.tick(ctx)
}

func (e *Engine) tick(ctx context.Context) {
	rules, err := e.store.ListEnabledRules()
	if err != nil {
		e.log.Error("alert: load rules", "err", err)
		return
	}
	channels, err := e.store.ListEnabledChannels()
	if err != nil {
		e.log.Error("alert: load channels", "err", err)
		return
	}
	live := map[int64]bool{}
	for _, rule := range rules {
		live[rule.ID] = true
		e.evalRule(ctx, rule, channels)
	}
	// 清理已删除规则的状态
	e.mu.Lock()
	for id := range e.state {
		if !live[id] {
			delete(e.state, id)
		}
	}
	e.mu.Unlock()
	if err := e.store.PruneEvents(2000); err != nil {
		e.log.Error("alert: prune events", "err", err)
	}
}

func (e *Engine) evalRule(ctx context.Context, rule Rule, channels []Channel) {
	body, err := e.vm.QueryInstant(ctx, rule.Expr, "")
	if err != nil {
		e.log.Error("alert: query rule", "rule", rule.Name, "err", err)
		return
	}
	violated, err := parseInstant(body)
	if err != nil {
		e.log.Error("alert: parse result", "rule", rule.Name, "err", err)
		return
	}

	rs := e.getRuleState(rule.ID)
	now := e.now()
	var firedDetail, resolvedDetail, repeatDetail []string
	seen := map[string]bool{}

	for _, s := range violated {
		seen[s.fingerprint] = true
		st := rs.series[s.fingerprint]
		if st == nil {
			st = &seriesState{firstViolated: now}
			rs.series[s.fingerprint] = st
		}
		st.lastValue = s.value
		detail := fmt.Sprintf("%s = %s", s.label, s.value)
		if st.firing {
			// 重复提醒
			if rule.RepeatSec > 0 && now.Sub(st.lastNotified) >= time.Duration(rule.RepeatSec)*time.Second {
				st.lastNotified = now
				repeatDetail = append(repeatDetail, detail)
			}
			continue
		}
		if rule.ForSec == 0 || now.Sub(st.firstViolated) >= time.Duration(rule.ForSec)*time.Second {
			st.firing = true
			st.lastNotified = now
			firedDetail = append(firedDetail, detail)
			if err := e.store.AddEvent(Event{
				RuleID: rule.ID, RuleName: rule.Name, State: "firing",
				Severity: rule.Severity, Detail: detail,
			}); err != nil {
				e.log.Error("alert: add firing event", "err", err)
			}
		}
	}
	// 违规消失 → 恢复
	for fp, st := range rs.series {
		if seen[fp] {
			continue
		}
		if st.firing {
			detail := fmt.Sprintf("%s (last = %s)", fp, st.lastValue)
			resolvedDetail = append(resolvedDetail, detail)
			if err := e.store.AddEvent(Event{
				RuleID: rule.ID, RuleName: rule.Name, State: "resolved",
				Severity: rule.Severity, Detail: detail,
			}); err != nil {
				e.log.Error("alert: add resolved event", "err", err)
			}
		}
		delete(rs.series, fp)
	}

	if len(firedDetail) > 0 {
		e.notify(ctx, channels, rule, "firing", strings.Join(firedDetail, "\n"))
	}
	if len(resolvedDetail) > 0 {
		e.notify(ctx, channels, rule, "resolved", strings.Join(resolvedDetail, "\n"))
	}
	if len(repeatDetail) > 0 {
		e.notify(ctx, channels, rule, "firing", strings.Join(repeatDetail, "\n")+"\n(重复提醒)")
	}
}

func (e *Engine) notify(ctx context.Context, channels []Channel, rule Rule, state, detail string) {
	msg := Message{
		Title:    fmt.Sprintf("[%s] %s", rule.Severity, rule.Name),
		Body:     fmt.Sprintf("state: %s\n%s\nexpr: %s\ntime: %s", state, detail, rule.Expr, time.Now().Format(time.RFC3339)),
		Severity: rule.Severity,
		State:    state,
	}
	if len(channels) == 0 {
		e.log.Warn("alert: no enabled channels", "rule", rule.Name, "state", state)
	}
	for name, err := range NotifyAll(ctx, channels, msg) {
		e.log.Warn("alert: notify failed", "rule", rule.Name, "channel", name, "err", err)
	}
	e.log.Info("alert notified", "rule", rule.Name, "state", state, "detail", detail)
}

func (e *Engine) getRuleState(ruleID int64) *ruleState {
	e.mu.Lock()
	defer e.mu.Unlock()
	rs := e.state[ruleID]
	if rs == nil {
		rs = &ruleState{series: map[string]*seriesState{}}
		e.state[ruleID] = rs
	}
	return rs
}

// ---- VM 即时查询结果解析 ----

type violatedSeries struct {
	fingerprint string // 排序后的标签（不含 __name__），如 server=t480-dev
	label       string // 展示用标签
	value       string
}

type instantResp struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"` // [ts, "value"]
		} `json:"result"`
	} `json:"data"`
}

func parseInstant(body []byte) ([]violatedSeries, error) {
	var resp instantResp
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("bad vm response: %w", err)
	}
	if resp.Status != "success" {
		return nil, fmt.Errorf("vm status %q", resp.Status)
	}
	out := make([]violatedSeries, 0, len(resp.Data.Result))
	for _, r := range resp.Data.Result {
		fp := fingerprint(r.Metric)
		label := fp
		if label == "" {
			label = "(all)"
		}
		value := ""
		if len(r.Value) >= 2 {
			if s, ok := r.Value[1].(string); ok {
				value = s
			}
		}
		out = append(out, violatedSeries{fingerprint: fp, label: label, value: value})
	}
	return out, nil
}

func fingerprint(metric map[string]string) string {
	keys := make([]string, 0, len(metric))
	for k := range metric {
		if k == "__name__" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+metric[k])
	}
	return strings.Join(parts, ",")
}