package api

import (
	"encoding/json"
	"strconv"

	"github.com/hotyue/compute-sentinel/internal/model"
)

// vmLine 是 VictoriaMetrics JSON line 协议的一行（见 VM 文档 json-line-format）：
// {"metric":{"__name__":"<name>",<labels...>},"values":[<val>...],"timestamps":[<ts_ms>...]}
// values 与 timestamps 为等长扁平数组，一一对应。
type vmLine struct {
	Metric     map[string]any `json:"metric"`
	Values     []float64      `json:"values"`
	Timestamps []int64        `json:"timestamps"`
}

// ReportToLines 把一次 agent 上报转成 VM 导入行。
// 约定：MB 字段统一换算为字节；指针字段为 nil（驱动不支持）时不产生序列；
// GPU 指标带 server/gpu_index/gpu_name/vendor 标签；用户标签合并进基础标签。
func ReportToLines(r *model.Report) []string {
	var lines []string
	base := map[string]string{"server": r.AgentID}
	for k, v := range r.Labels {
		base[k] = v
	}
	mk := func(metric string, extra map[string]string, v float64) {
		m := make(map[string]any, len(base)+len(extra)+1)
		m["__name__"] = metric
		for k, val := range base {
			m[k] = val
		}
		for k, val := range extra {
			m[k] = val
		}
		line, err := json.Marshal(vmLine{
			Metric:     m,
			Values:     []float64{v},
			Timestamps: []int64{r.TS},
		})
		if err == nil {
			lines = append(lines, string(line))
		}
	}
	addF := func(metric string, extra map[string]string, v *float64) {
		if v != nil {
			mk(metric, extra, *v)
		}
	}
	addU := func(metric string, extra map[string]string, v *uint64) {
		if v != nil {
			mk(metric, extra, float64(*v))
		}
	}
	mb := func(v *uint64) float64 {
		if v == nil {
			return 0
		}
		return float64(*v) * 1024 * 1024
	}

	if sys := r.System; sys != nil {
		mk("cs_cpu_util_pct", nil, sys.CPUUtilPct)
		mk("cs_cpu_load1", nil, sys.CPULoad1)
		addF("cs_cpu_temp_c", nil, sys.CPUTempC)
		mk("cs_mem_used_bytes", nil, mb(&sys.MemUsedMB))
		mk("cs_mem_total_bytes", nil, mb(&sys.MemTotalMB))
		mk("cs_swap_used_bytes", nil, mb(&sys.SwapUsedMB))
		mk("cs_swap_total_bytes", nil, mb(&sys.SwapTotalMB))
		mk("cs_uptime_sec", nil, float64(sys.UptimeSec))
		for _, d := range sys.Disks {
			mk("cs_disk_used_pct", map[string]string{"mount": d.Mount}, d.UsedPct)
		}
		for _, n := range sys.Nets {
			mk("cs_net_rx_bytes_total", map[string]string{"iface": n.Iface}, float64(n.RxBytes))
			mk("cs_net_tx_bytes_total", map[string]string{"iface": n.Iface}, float64(n.TxBytes))
		}
	}

	for _, g := range r.GPUs {
		gl := map[string]string{
			"gpu_index": strconv.Itoa(g.Index),
			"gpu_name":  g.Name,
			"vendor":    g.Vendor,
		}
		addF("cs_gpu_util_pct", gl, g.UtilPct)
		// GPU 显存：nvidia-smi 返回 MiB，换算为字节（与系统内存口径一致）
		mk("cs_gpu_mem_used_bytes", gl, mb(g.MemUsedMB))
		mk("cs_gpu_mem_total_bytes", gl, mb(g.MemTotalMB))
		addF("cs_gpu_temp_c", gl, g.TempC)
		addF("cs_gpu_power_w", gl, g.PowerW)
		addF("cs_gpu_power_limit_w", gl, g.PowerCapW)
		addF("cs_gpu_fan_pct", gl, g.FanPct)
		addF("cs_gpu_clock_mhz", gl, g.ClockMHz)
		addU("cs_gpu_ecc_errors", gl, g.EccErrors)
		if g.ThrottleOK {
			// 降频原因位掩码（见 collector/nvidia Throttle* 常量）；驱动不支持时不产生序列
			mk("cs_gpu_throttle_mask", gl, float64(g.ThrottleMask))
		}
	}
	return lines
}
