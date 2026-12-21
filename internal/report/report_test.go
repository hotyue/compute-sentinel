package report

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hotyue/compute-sentinel/internal/store"
)

// fakeQuerier 按 promQL 返回预制 JSON；未命中的查询返回空 matrix。
type fakeQuerier struct {
	responses map[string][]byte
	calls     []string
}

func (f *fakeQuerier) QueryRange(ctx context.Context, promQL, start, end, step string) ([]byte, error) {
	f.calls = append(f.calls, promQL)
	if b, ok := f.responses[promQL]; ok {
		return b, nil
	}
	return []byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`), nil
}

// matrixJSON 构造 VM matrix 响应。每个 series 是 {"metric":{...},"values":[[ts,"v"],...]}。
func matrixJSON(series ...map[string]any) []byte {
	b, err := json.Marshal(map[string]any{
		"status": "success",
		"data": map[string]any{
			"resultType": "matrix",
			"result":     series,
		},
	})
	if err != nil {
		panic(err)
	}
	return b
}

func utilSeries(labels map[string]string, points [][2]any) map[string]any {
	m := map[string]string{"server": "node-a", "gpu_index": "0", "gpu_name": "RTX 4090"}
	for k, v := range labels {
		m[k] = v
	}
	return map[string]any{"metric": m, "values": points}
}

// dayPoints 生成 dayStart 起、间隔 60s 的 n 个采样点，util 值按小时段给定。
func dayPoints(dayStart time.Time, hourUtils map[int]float64, n int) [][2]any {
	pts := make([][2]any, 0, n)
	for i := 0; i < n; i++ {
		ts := dayStart.Unix() + int64(i*60)
		h := i / 60
		u, ok := hourUtils[h]
		if !ok {
			u = 0
		}
		pts = append(pts, [2]any{float64(ts), fmt.Sprintf("%.1f", u)})
	}
	return pts
}

func testDay() time.Time {
	return time.Date(2026, 12, 20, 15, 30, 0, 0, CST) // 当日任意时刻，BuildReport 只取日期
}

func TestBuildReportSingleGPU(t *testing.T) {
	day := testDay()
	dayStart := time.Date(2026, 12, 20, 0, 0, 0, 0, CST)
	q := &fakeQuerier{responses: map[string][]byte{
		`cs_gpu_util_pct{server="node-a"}`: matrixJSON(
			utilSeries(nil, dayPoints(dayStart, map[int]float64{0: 100, 1: 10, 2: 50}, 180)),
		),
		`cs_gpu_throttle_mask{server="node-a"}`: func() []byte {
			// 第 0 小时前 30 个采样点命中 sw_power_cap(4)，其余为 0
			pts := make([][2]any, 0, 180)
			for i := 0; i < 180; i++ {
				mask := 0.0
				if i < 30 {
					mask = 4
				}
				pts = append(pts, [2]any{float64(dayStart.Unix() + int64(i*60)), fmt.Sprintf("%.0f", mask)})
			}
			return matrixJSON(utilSeries(map[string]string{"gpu_name": ""}, pts))
		}(),
	}}

	rep, err := BuildReport(context.Background(), q, Config{Server: "node-a", UtilThreshold: 20}, day)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Date != "2026-12-20" || rep.Weekday != "周日" {
		t.Errorf("date/weekday = %s %s", rep.Date, rep.Weekday)
	}
	if !rep.ThrottleOK || rep.GPUCount != 1 {
		t.Errorf("throttleOK=%v gpuCount=%d", rep.ThrottleOK, rep.GPUCount)
	}

	h0, h1, h2 := rep.Hours[0], rep.Hours[1], rep.Hours[2]
	if h0.BusyMin != 60 || h0.BusyAvgUtil != 100 || h0.EffPct != 100 {
		t.Errorf("hour0 = busy %.1f avg %.1f eff %.1f", h0.BusyMin, h0.BusyAvgUtil, h0.EffPct)
	}
	if h0.ThrottleMin != 30 {
		t.Errorf("hour0 throttleMin = %.1f, want 30", h0.ThrottleMin)
	}
	if h1.BusyMin != 0 || h1.EffPct != 0 || h1.Samples != 60 {
		t.Errorf("hour1 = busy %.1f eff %.1f samples %d", h1.BusyMin, h1.EffPct, h1.Samples)
	}
	if h2.BusyMin != 60 || h2.BusyAvgUtil != 50 || h2.EffPct != 50 {
		t.Errorf("hour2 = busy %.1f avg %.1f eff %.1f", h2.BusyMin, h2.BusyAvgUtil, h2.EffPct)
	}
	if rep.TotalBusyMin != 120 || rep.TotalThrottleMin != 30 {
		t.Errorf("totals busy %.1f throttle %.1f", rep.TotalBusyMin, rep.TotalThrottleMin)
	}
	// 全天有效利用率 = (100×60 + 0×60 + 50×60) / 180 = 50
	if rep.OverallEffPct != 50 {
		t.Errorf("overallEff = %.2f, want 50", rep.OverallEffPct)
	}
	// 运算时平均 util = (60×100 + 60×50)/120 = 75
	if rep.BusyAvgUtil != 75 {
		t.Errorf("busyAvgUtil = %.2f, want 75", rep.BusyAvgUtil)
	}
	if !rep.HasData() {
		t.Error("HasData() = false")
	}
}

func TestBuildReportMultiGPUAggregation(t *testing.T) {
	day := testDay()
	dayStart := time.Date(2026, 12, 20, 0, 0, 0, 0, CST)
	// 同一时刻两卡：util 100 与 50 → 聚合均值 75（≥20 阈值，判运算）
	q := &fakeQuerier{responses: map[string][]byte{
		`cs_gpu_util_pct{server="node-a"}`: matrixJSON(
			utilSeries(map[string]string{"gpu_index": "0"}, dayPoints(dayStart, map[int]float64{0: 100}, 60)),
			utilSeries(map[string]string{"gpu_index": "1", "gpu_name": "A100"}, dayPoints(dayStart, map[int]float64{0: 50}, 60)),
		),
	}}
	rep, err := BuildReport(context.Background(), q, Config{Server: "node-a"}, day)
	if err != nil {
		t.Fatal(err)
	}
	if rep.GPUCount != 2 {
		t.Errorf("gpuCount = %d, want 2", rep.GPUCount)
	}
	h0 := rep.Hours[0]
	if h0.BusyAvgUtil != 75 || h0.EffPct != 75 {
		t.Errorf("hour0 avg %.1f eff %.1f, want 75/75", h0.BusyAvgUtil, h0.EffPct)
	}
	if rep.ThrottleOK {
		t.Error("throttleOK should be false without mask series")
	}
	if h0.ThrottleMin != 0 {
		t.Errorf("throttleMin = %.1f, want 0 (no data)", h0.ThrottleMin)
	}
}

func TestBuildReportNoData(t *testing.T) {
	q := &fakeQuerier{}
	rep, err := BuildReport(context.Background(), q, Config{Server: "ghost"}, testDay())
	if err != nil {
		t.Fatal(err)
	}
	if rep.HasData() {
		t.Error("HasData() should be false")
	}
	for i, h := range rep.Hours {
		if h.Samples != 0 || h.Hour != i {
			t.Errorf("hour %d = %+v", i, h)
		}
	}
}

func TestBuildReportBadJSON(t *testing.T) {
	q := &fakeQuerier{responses: map[string][]byte{
		`cs_gpu_util_pct{server="node-a"}`: []byte(`not json`),
	}}
	if _, err := BuildReport(context.Background(), q, Config{Server: "node-a"}, testDay()); err == nil {
		t.Error("expected error for bad JSON")
	}
}

func TestParsePointsSkipsBad(t *testing.T) {
	raw := []json.RawMessage{
		json.RawMessage(`[1703088000, "42.5"]`),
		json.RawMessage(`[1703088060, "oops"]`), // 值非数字
		json.RawMessage(`"garbage"`),            // 非数组
		json.RawMessage(`[1703088120, "0"]`),
	}
	pts := parsePoints(raw)
	if len(pts) != 2 || pts[0].Val != 42.5 || pts[1].TS != 1703088120 {
		t.Errorf("pts = %+v", pts)
	}
}

func TestRenderSmoke(t *testing.T) {
	rep := &DayReport{
		Server: "node-a", Date: "2026-12-20", Weekday: "周日",
		GPUNames: []string{"RTX 4090"}, GPUCount: 1, ThrottleOK: true,
		TotalBusyMin: 712, TotalThrottleMin: 85, BusyAvgUtil: 78, OverallEffPct: 54.3,
		Hours: make([]HourStat, 24),
	}
	for i := range rep.Hours {
		rep.Hours[i].Hour = i
		rep.Hours[i].Samples = 60
		rep.Hours[i].EffPct = float64(i * 4)
		if i%7 == 0 {
			rep.Hours[i].ThrottleMin = 45
		}
	}
	out := Render(rep)
	for _, want := range []string{"全天有效利用率 54%", "运算 712m", "受限 85m", "RTX 4090", "█", "░", "⚡", "00 ", "23 "} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q", want)
		}
	}
	// 无数据小时的占位
	rep.Hours[5].Samples = 0
	if !strings.Contains(Render(rep), "--%") {
		t.Error("no-data hour placeholder missing")
	}
}

func TestStoreCRUD(t *testing.T) {
	db, err := store.OpenDB(filepath.Join(t.TempDir(), "report.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	// Upsert 新建（非法 send_time/threshold 应被规范化）
	if err := st.Upsert(Config{Server: "node-a", Enabled: true, SendTime: "99:99", UtilThreshold: 0}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Get("node-a")
	if err != nil || got == nil {
		t.Fatal(err, got)
	}
	if got.SendTime != "08:00" || got.UtilThreshold != 20 || !got.Enabled {
		t.Errorf("normalized cfg = %+v", got)
	}
	// Upsert 更新保留 last_sent_date
	if err := st.MarkSent("node-a", "2026-12-20"); err != nil {
		t.Fatal(err)
	}
	if err := st.Upsert(Config{Server: "node-a", Enabled: false, SendTime: "07:30", UtilThreshold: 30}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Get("node-a")
	if got.Enabled || got.SendTime != "07:30" || got.LastSentDate != "2026-12-20" {
		t.Errorf("after update = %+v", got)
	}
	// List / ListEnabled
	if err := st.Upsert(Config{Server: "node-b", Enabled: true, SendTime: "08:00"}); err != nil {
		t.Fatal(err)
	}
	all, err := st.List()
	if err != nil || len(all) != 2 {
		t.Fatalf("list = %v %v", all, err)
	}
	en, err := st.ListEnabled()
	if err != nil || len(en) != 1 || en[0].Server != "node-b" {
		t.Fatalf("enabled = %v %v", en, err)
	}
	// Delete
	if err := st.Delete("node-b"); err != nil {
		t.Fatal(err)
	}
	got, err = st.Get("node-b")
	if err != nil || got != nil {
		t.Errorf("after delete = %v %v", got, err)
	}
}

func TestTickSkipsWhenAlreadySentOrTooEarly(t *testing.T) {
	db, err := store.OpenDB(filepath.Join(t.TempDir(), "tick.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	// node-a 今天已发；node-b 未到时刻
	if err := st.Upsert(Config{Server: "node-a", Enabled: true, SendTime: "08:00"}); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkSent("node-a", "2026-12-20"); err != nil {
		t.Fatal(err)
	}
	if err := st.Upsert(Config{Server: "node-b", Enabled: true, SendTime: "23:00"}); err != nil {
		t.Fatal(err)
	}
	q := &fakeQuerier{} // 空数据：即使误触也只会走 no-data 分支
	e := NewEngine(st, q, nil, time.Minute, nil)
	// 注入"北京时间 2026-12-20 12:00"
	e.now = func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, CST) }
	e.tick(context.Background())
	// node-a 已发 → 不变；node-b 未到 23:00 → 不变
	a, _ := st.Get("node-a")
	b, _ := st.Get("node-b")
	if a.LastSentDate != "2026-12-20" || b.LastSentDate != "" {
		t.Errorf("a=%+v b=%+v", a, b)
	}
	if len(q.calls) != 0 {
		t.Errorf("unexpected VM queries: %v", q.calls)
	}
}

// 回归：去重标记必须写「发送当天」的日期（tick 用 today 比较），
// 否则数据日期(昨天)与今天永不相等 → 每个 tick 重发一次（2026-12-21 生产事故）。
func TestTickMarksSentWithTodayDate(t *testing.T) {
	db, err := store.OpenDB(filepath.Join(t.TempDir(), "tick2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Upsert(Config{Server: "node-a", Enabled: true, SendTime: "00:00"}); err != nil {
		t.Fatal(err)
	}
	q := &fakeQuerier{} // 空数据 → no-data 分支（不需要 telegram 通道）
	e := NewEngine(st, q, nil, time.Minute, nil)
	// 注入"北京时间 2026-12-21 12:00"，数据日=2026-12-20
	e.now = func() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, CST) }
	e.tick(context.Background())
	a, _ := st.Get("node-a")
	if a.LastSentDate != "2026-12-21" {
		t.Errorf("LastSentDate = %q, want send-date 2026-12-21", a.LastSentDate)
	}
	// 同一天的第二个 tick：不得再查询/再发送
	callsBefore := len(q.calls)
	e.tick(context.Background())
	if len(q.calls) != callsBefore {
		t.Errorf("second tick re-ran %d queries (dedup broken)", len(q.calls)-callsBefore)
	}
}
