package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hotyue/compute-sentinel/internal/model"
)

func fp(f float64) *float64 { return &f }
func up(u uint64) *uint64   { return &u }

func TestReportToLines(t *testing.T) {
	rep := &model.Report{
		AgentID: "node-1",
		TS:      1734681600000,
		Labels:  map[string]string{"site": "lab"},
		System: &model.SystemMetrics{
			CPUUtilPct:  12.5,
			MemUsedMB:   1024,
			MemTotalMB:  8192,
			SwapUsedMB:  128,
			SwapTotalMB: 2048,
			UptimeSec:   3600,
			Disks:       []model.DiskStat{{Mount: "/", UsedPct: 42.0}},
		},
		GPUs: []model.GPUMetric{{
			Vendor: "nvidia", Index: 0, Name: "MX150", UUID: "GPU-x",
			UtilPct: fp(0), MemUsedMB: up(0), MemTotalMB: up(2048),
			TempC: fp(49), PowerW: nil, ClockMHz: fp(1480),
		}},
	}
	lines := ReportToLines(rep)
	// system: cpu_util, cpu_load1, mem_used, mem_total, swap_used, swap_total, uptime, disk = 8
	// gpu: util, mem_used, mem_total, temp, clock = 5（power 为 N/A 应缺省）
	if len(lines) != 13 {
		t.Fatalf("want 13 lines, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "cs_gpu_power_w") {
		t.Fatal("N/A power should be omitted")
	}
	if !strings.Contains(joined, `"__name__":"cs_gpu_temp_c"`) {
		t.Fatal("cs_gpu_temp_c missing")
	}
	if !strings.Contains(joined, `"server":"node-1"`) || !strings.Contains(joined, `"site":"lab"`) {
		t.Fatal("base/user labels missing")
	}
	if !strings.Contains(joined, `"mount":"/"`) {
		t.Fatal("disk mount label missing")
	}
	var memBytesOK bool
	for _, l := range lines {
		var v vmLine
		if err := json.Unmarshal([]byte(l), &v); err != nil {
			t.Fatalf("line not valid JSON: %v", err)
		}
		if v.Metric["__name__"] == "cs_swap_total_bytes" && v.Values[0] != 2048*1024*1024 {
			t.Fatalf("swap_total MB→bytes conversion wrong: %v", v.Values[0])
		}
		if v.Metric["__name__"] == "cs_mem_used_bytes" {
			memBytesOK = true
			if v.Values[0] != 1024*1024*1024 {
				t.Fatalf("MB→bytes conversion wrong: %v", v.Values[0])
			}
			if v.Timestamps[0] != 1734681600000 {
				t.Fatalf("timestamp wrong: %v", v.Timestamps[0])
			}
			if v.Metric["server"] != "node-1" {
				t.Fatalf("server label wrong: %v", v.Metric["server"])
			}
		}
	}
	if !memBytesOK {
		t.Fatal("cs_mem_used_bytes missing")
	}
}
