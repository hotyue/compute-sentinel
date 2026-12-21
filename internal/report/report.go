// Package report 实现"算力日报"：每天定时把各启用节点昨天的 GPU 利用率
// 从 VictoriaMetrics 聚合为逐小时 ASCII 柱状图，经现有告警通道（Telegram）发送。
//
// 口径（定稿）：
//   - 统计窗口：北京时间（UTC+8）昨天完整 24 小时，不依赖服务器本地时区
//   - 利用率：GPU 利用率 cs_gpu_util_pct（不用功率）
//   - 多卡聚合：同一时刻取各卡 util 均值；任一卡命中降频原因即计该采样点"受限"
//   - 运算 = util ≥ 阈值（默认 20%）的采样点
//   - 受限 = 运算采样中命中降频原因位（功耗/温度/硬件类）的采样点
//   - 有效利用率（每小时）= 运算分钟/60 × 运算时平均 util/100 × 100
package report

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/hotyue/compute-sentinel/internal/alert"
	"github.com/hotyue/compute-sentinel/internal/collector/nvidia"
)

// CST 日报固定时区（北京时间 UTC+8）。窗口与发送时刻一律以此为准。
var CST = time.FixedZone("CST", 8*3600)

// RangeQuerier 日报引擎需要的 VictoriaMetrics 查询能力（*store.VMClient 满足）。
type RangeQuerier interface {
	QueryRange(ctx context.Context, promQL, start, end, step string) ([]byte, error)
}

// ChannelLister 取可用通知通道（*alert.Store 满足）。
type ChannelLister interface {
	ListEnabledChannels() ([]alert.Channel, error)
}

// HourStat 单小时聚合结果。
type HourStat struct {
	Hour        int     `json:"hour"`          // 0-23（北京时间）
	BusyMin     float64 `json:"busy_min"`      // 运算分钟数（util ≥ 阈值）
	ThrottleMin float64 `json:"throttle_min"`  // 受限分钟数（运算且命中降频原因）
	BusyAvgUtil float64 `json:"busy_avg_util"` // 运算时平均 GPU 利用率 %
	BusyMaxUtil float64 `json:"busy_max_util"` // 运算时 GPU 利用率峰值 %
	EffPct      float64 `json:"eff_pct"`       // 有效利用率 % = 运算分钟/60 × 平均 util/100
	Samples     int     `json:"samples"`       // 该小时采样点数（0 = 无数据）
}

// DayReport 单节点全天日报。
type DayReport struct {
	Server           string     `json:"server"`
	Date             string     `json:"date"` // YYYY-MM-DD（北京时间）
	Weekday          string     `json:"weekday"`
	GPUNames         []string   `json:"gpu_names"`
	GPUCount         int        `json:"gpu_count"`
	ThrottleOK       bool       `json:"throttle_ok"` // 是否有降频原因数据（无则受限分钟不计）
	TotalBusyMin     float64    `json:"total_busy_min"`
	TotalThrottleMin float64    `json:"total_throttle_min"`
	BusyAvgUtil      float64    `json:"busy_avg_util"`   // 全天运算时平均 util
	OverallEffPct    float64    `json:"overall_eff_pct"` // 全天有效利用率 %（按采样数加权）
	Hours            []HourStat `json:"hours"`           // 24 项，下标 = 小时
}

// HasData 是否有任何采样数据。
func (r *DayReport) HasData() bool {
	for i := range r.Hours {
		if r.Hours[i].Samples > 0 {
			return true
		}
	}
	return false
}

// ---- 调度引擎 ----

// Engine 日报调度器：周期检查各节点是否到达发送时刻，到点生成昨天日报并发送；
// 每节点每天至多发送一次（last_sent_date 去重）。
type Engine struct {
	store    *Store
	vm       RangeQuerier
	channels ChannelLister
	interval time.Duration
	log      *slog.Logger

	mu  sync.Mutex
	now func() time.Time // 测试可注入
}

// NewEngine 构造日报引擎。interval 建议 30s~60s（发送时刻匹配精度）。
func NewEngine(store *Store, vm RangeQuerier, channels ChannelLister, interval time.Duration, log *slog.Logger) *Engine {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &Engine{store: store, vm: vm, channels: channels, interval: interval, log: log, now: time.Now}
}

// Run 主循环（阻塞直到 ctx 结束）。
func (e *Engine) Run(ctx context.Context) {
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
			e.log.Error("report tick panic", "recover", r)
		}
	}()
	e.tick(ctx)
}

func (e *Engine) tick(ctx context.Context) {
	cfgs, err := e.store.ListEnabled()
	if err != nil {
		e.log.Error("report list configs", "err", err)
		return
	}
	nowCST := e.now().In(CST)
	today := nowCST.Format("2006-01-02")
	hhmm := nowCST.Format("15:04")
	for _, cfg := range cfgs {
		if cfg.LastSentDate == today {
			continue // 今天已发
		}
		if hhmm < cfg.SendTime {
			continue // 未到发送时刻（HH:MM 字典序比较安全）；服务器宕机错过时刻时恢复后补发
		}
		e.sendFor(ctx, cfg, nowCST.AddDate(0, 0, -1))
	}
}

// sendFor 生成并发送单节点日报；成功后标记去重日期。
// 注意：去重标记必须用「发送当天」的日期（tick 用 today 比较），
// 而消息标题/统计窗口用的是数据日期（昨天），两者不同。
func (e *Engine) sendFor(ctx context.Context, cfg Config, day time.Time) {
	date := day.In(CST).Format("2006-01-02")
	sentDate := e.now().In(CST).Format("2006-01-02")
	rep, err := BuildReport(ctx, e.vm, cfg, day)
	if err != nil {
		e.log.Error("report build failed", "server", cfg.Server, "date", date, "err", err)
		return
	}
	if !rep.HasData() {
		// 昨天完全没数据（节点离线等）：不发空报，标记已发避免每 tick 重试
		e.log.Warn("report: no data for yesterday, skipped", "server", cfg.Server, "date", date)
		_ = e.store.MarkSent(cfg.Server, sentDate)
		return
	}
	ch, err := e.telegramChannel()
	if err != nil {
		e.log.Error("report: no telegram channel", "server", cfg.Server, "date", date, "err", err)
		return
	}
	sender, err := alert.NewSender(*ch)
	if err != nil {
		e.log.Error("report sender", "server", cfg.Server, "err", err)
		return
	}
	msg := alert.Message{
		Title: fmt.Sprintf("📊 %s 算力日报 %s", cfg.Server, date),
		Body:  Render(rep),
		Pre:   true, // 等宽渲染，柱状图对齐
	}
	if err := sender.Send(ctx, msg); err != nil {
		e.log.Error("report telegram send failed", "server", cfg.Server, "date", date, "err", err)
		return
	}
	if err := e.store.MarkSent(cfg.Server, sentDate); err != nil {
		e.log.Error("report mark sent", "server", cfg.Server, "err", err)
	}
	e.log.Info("report sent", "server", cfg.Server, "date", date, "eff_pct", math1(rep.OverallEffPct))
}

// telegramChannel 取第一个启用的 Telegram 通道（日报只走 TG，定稿口径）。
func (e *Engine) telegramChannel() (*alert.Channel, error) {
	chs, err := e.channels.ListEnabledChannels()
	if err != nil {
		return nil, err
	}
	for i := range chs {
		if chs[i].Type == alert.ChannelTelegram {
			return &chs[i], nil
		}
	}
	return nil, fmt.Errorf("no enabled telegram channel")
}

// ---- 报告构建 ----

// sample VM 范围查询的单个采样点。
type sample struct {
	TS  int64 // unix 秒
	Val float64
}

// BuildReport 生成节点在 day 所在日（北京时间）的日报。day 取当日任意时刻即可。
func BuildReport(ctx context.Context, q RangeQuerier, cfg Config, day time.Time) (*DayReport, error) {
	dayCST := day.In(CST)
	dayStart := time.Date(dayCST.Year(), dayCST.Month(), dayCST.Day(), 0, 0, 0, 0, CST)
	dayEnd := dayStart.AddDate(0, 0, 1)

	utilSeries, gpuNames, err := queryUtil(ctx, q, cfg.Server, dayStart, dayEnd)
	if err != nil {
		return nil, err
	}
	maskSeries, throttleOK, err := queryThrottle(ctx, q, cfg.Server, dayStart, dayEnd)
	if err != nil {
		return nil, err
	}

	rep := &DayReport{
		Server:     cfg.Server,
		Date:       dayStart.Format("2006-01-02"),
		Weekday:    weekdayCN(dayStart.Weekday()),
		GPUNames:   gpuNames,
		GPUCount:   len(gpuNames),
		ThrottleOK: throttleOK,
		Hours:      make([]HourStat, 24),
	}
	for i := range rep.Hours {
		rep.Hours[i].Hour = i
	}

	// 按时间戳聚合多卡：util 取均值；任一卡命中受限位即置该采样点受限
	type tsAgg struct {
		utilSum, utilN float64
		mask           uint16
	}
	byTS := make(map[int64]*tsAgg)
	order := make([]int64, 0, 1440)
	touch := func(ts int64) *tsAgg {
		a := byTS[ts]
		if a == nil {
			a = &tsAgg{}
			byTS[ts] = a
			order = append(order, ts)
		}
		return a
	}
	for _, series := range utilSeries {
		for _, s := range series {
			a := touch(s.TS)
			a.utilSum += s.Val
			a.utilN++
		}
	}
	if throttleOK {
		for _, series := range maskSeries {
			for _, s := range series {
				touch(s.TS).mask |= uint16(s.Val)
			}
		}
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })

	threshold := cfg.UtilThreshold
	if threshold <= 0 || threshold > 100 {
		threshold = 20
	}
	startUnix := dayStart.Unix()

	// 第一遍：按小时计数与累加
	type hourAcc struct {
		samples, busy, throttled int
		busySumUtil, busyMaxUtil float64
	}
	acc := make([]hourAcc, 24)
	for _, ts := range order {
		h := int((ts - startUnix) / 3600)
		if h < 0 || h > 23 {
			continue
		}
		a := byTS[ts]
		acc[h].samples++
		if a.utilN == 0 {
			continue // 只有 throttle 采样、缺 util，不计利用率
		}
		util := a.utilSum / a.utilN
		if util < threshold {
			continue
		}
		acc[h].busy++
		acc[h].busySumUtil += util
		if util > acc[h].busyMaxUtil {
			busyMax := util
			acc[h].busyMaxUtil = busyMax
		}
		if throttleOK && a.mask&nvidia.ThrottleRestrictedMask != 0 {
			acc[h].throttled++
		}
	}

	// 第二遍：换算为分钟与百分比（采样密度归一化：分钟 = 计数/该小时采样数 × 60）
	var busyCountAll int
	var busySumUtilAll float64
	var effNum, effDen float64
	for h := 0; h < 24; h++ {
		a := &acc[h]
		hs := &rep.Hours[h]
		hs.Samples = a.samples
		if a.samples == 0 {
			continue
		}
		scale := 60.0 / float64(a.samples)
		hs.BusyMin = float64(a.busy) * scale
		hs.ThrottleMin = float64(a.throttled) * scale
		busyCountAll += a.busy
		busySumUtilAll += a.busySumUtil
		rep.TotalBusyMin += hs.BusyMin
		rep.TotalThrottleMin += hs.ThrottleMin
		if a.busy > 0 {
			hs.BusyAvgUtil = a.busySumUtil / float64(a.busy)
			hs.BusyMaxUtil = a.busyMaxUtil
		}
		// 有效利用率 = 运算分钟/60 × 运算时平均 util/100（零运算小时为 0，计入全天加权）
		hs.EffPct = hs.BusyMin * hs.BusyAvgUtil / 60
		effNum += hs.EffPct * float64(a.samples)
		effDen += float64(a.samples)
	}
	if busyCountAll > 0 {
		rep.BusyAvgUtil = busySumUtilAll / float64(busyCountAll)
	}
	if effDen > 0 {
		rep.OverallEffPct = effNum / effDen
	}
	return rep, nil
}

// queryUtil 查询节点昨天的逐卡 GPU 利用率序列；同时收集 GPU 型号名。
func queryUtil(ctx context.Context, q RangeQuerier, server string, start, end time.Time) ([][]sample, []string, error) {
	promQL := fmt.Sprintf("cs_gpu_util_pct{server=%q}", server)
	body, err := q.QueryRange(ctx, promQL, start.Format(time.RFC3339), end.Format(time.RFC3339), "60s")
	if err != nil {
		return nil, nil, err
	}
	result, err := decodeMatrix(body)
	if err != nil {
		return nil, nil, err
	}
	nameSet := map[string]bool{}
	out := make([][]sample, 0, len(result))
	for _, r := range result {
		pts := parsePoints(r.Values)
		if len(pts) == 0 {
			continue
		}
		out = append(out, pts)
		if name := r.Metric["gpu_name"]; name != "" {
			nameSet[name] = true
		}
	}
	names := make([]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Strings(names)
	return out, names, nil
}

// queryThrottle 查询节点昨天的降频原因位掩码序列。
// 第二返回值表示是否存在该序列（驱动/agent 不支持时为 false）。
func queryThrottle(ctx context.Context, q RangeQuerier, server string, start, end time.Time) ([][]sample, bool, error) {
	promQL := fmt.Sprintf("cs_gpu_throttle_mask{server=%q}", server)
	body, err := q.QueryRange(ctx, promQL, start.Format(time.RFC3339), end.Format(time.RFC3339), "60s")
	if err != nil {
		return nil, false, err
	}
	result, err := decodeMatrix(body)
	if err != nil {
		return nil, false, err
	}
	out := make([][]sample, 0, len(result))
	for _, r := range result {
		pts := parsePoints(r.Values)
		if len(pts) > 0 {
			out = append(out, pts)
		}
	}
	return out, len(out) > 0, nil
}

// ---- VM 响应解析 ----

type vmSeries struct {
	Metric map[string]string `json:"metric"`
	Values []json.RawMessage `json:"values"`
}

type vmRangeResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string     `json:"resultType"`
		Result     []vmSeries `json:"result"`
	} `json:"data"`
}

func decodeMatrix(body []byte) ([]vmSeries, error) {
	var resp vmRangeResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("decode vm response: %w", err)
	}
	if resp.Status != "success" {
		return nil, fmt.Errorf("vm response status %q", resp.Status)
	}
	return resp.Data.Result, nil
}

// parsePoints 解析 matrix 的 values 数组（元素为 [ts秒, "值"] 对）。坏点跳过。
func parsePoints(raw []json.RawMessage) []sample {
	out := make([]sample, 0, len(raw))
	for _, r := range raw {
		var p [2]json.RawMessage
		if err := json.Unmarshal(r, &p); err != nil {
			continue
		}
		var ts float64
		if err := json.Unmarshal(p[0], &ts); err != nil {
			continue
		}
		var vs string
		if err := json.Unmarshal(p[1], &vs); err != nil {
			continue
		}
		v, err := strconv.ParseFloat(vs, 64)
		if err != nil {
			continue
		}
		out = append(out, sample{TS: int64(ts), Val: v})
	}
	return out
}

// ---- 小工具 ----

var weekdayNames = [7]string{"日", "一", "二", "三", "四", "五", "六"}

func weekdayCN(w time.Weekday) string {
	return "周" + weekdayNames[w]
}

func math1(f float64) float64 {
	// 日志用：保留 1 位小数
	return float64(int64(f*10+0.5)) / 10
}
