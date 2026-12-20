package nvidia

import (
	"testing"
)

// 第一行是真实 MX150 实测输出（功耗/风扇为 [N/A]），
// 第二行是数据中心卡风格输出（含 ECC 列）。
const fixture = `0, NVIDIA GeForce MX150, GPU-2cb11b4a-a37e-a327-fb48-35a2c8a01f64, 581.80, 0, 0, 2048, 49, [N/A], [N/A], [N/A], 1480
1, NVIDIA A100-SXM4-40GB, GPU-2c64ce1e-1b1a-c3de-2611-e43f8d08ce38, 535.129.03, 87, 20480, 40960, 66, 285.5, 400.00, 62, 1410`

const eccFixture = `0, 0
1, 3`

const procFixture = `GPU-2c64ce1e-1b1a-c3de-2611-e43f8d08ce38, 1234, python3, 20480
GPU-nonexistent, 999, ghost, 1`

func TestParseQueryGPU(t *testing.T) {
	gpus, err := ParseQueryGPU(fixture)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(gpus) != 2 {
		t.Fatalf("want 2 gpus, got %d", len(gpus))
	}

	g0 := gpus[0]
	if g0.Vendor != "nvidia" || g0.Index != 0 || g0.Name != "NVIDIA GeForce MX150" {
		t.Errorf("gpu0 identity wrong: %+v", g0)
	}
	if g0.DriverVersion != "581.80" {
		t.Errorf("gpu0 driver=%q", g0.DriverVersion)
	}
	if g0.UtilPct == nil || *g0.UtilPct != 0 {
		t.Errorf("gpu0 util=%v", g0.UtilPct)
	}
	if g0.MemTotalMB == nil || *g0.MemTotalMB != 2048 {
		t.Errorf("gpu0 memTotal=%v", g0.MemTotalMB)
	}
	if g0.TempC == nil || *g0.TempC != 49 {
		t.Errorf("gpu0 temp=%v", g0.TempC)
	}
	if g0.ClockMHz == nil || *g0.ClockMHz != 1480 {
		t.Errorf("gpu0 clock=%v", g0.ClockMHz)
	}
	// [N/A] 字段必须解析为 nil
	if g0.PowerW != nil || g0.PowerCapW != nil || g0.FanPct != nil {
		t.Errorf("gpu0 N/A fields should be nil: power=%v cap=%v fan=%v", g0.PowerW, g0.PowerCapW, g0.FanPct)
	}

	g1 := gpus[1]
	if g1.UtilPct == nil || *g1.UtilPct != 87 {
		t.Errorf("gpu1 util=%v", g1.UtilPct)
	}
	if g1.MemUsedMB == nil || *g1.MemUsedMB != 20480 {
		t.Errorf("gpu1 memUsed=%v", g1.MemUsedMB)
	}
	if g1.PowerW == nil || *g1.PowerW != 285.5 {
		t.Errorf("gpu1 power=%v", g1.PowerW)
	}
	if g1.PowerCapW == nil || *g1.PowerCapW != 400 {
		t.Errorf("gpu1 powerCap=%v", g1.PowerCapW)
	}
	if g1.FanPct == nil || *g1.FanPct != 62 {
		t.Errorf("gpu1 fan=%v", g1.FanPct)
	}
}

func TestAttachECC(t *testing.T) {
	gpus, err := ParseQueryGPU(fixture)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	attachECC(gpus, eccFixture)
	if gpus[0].EccErrors == nil || *gpus[0].EccErrors != 0 {
		t.Errorf("gpu0 ecc=%v", gpus[0].EccErrors)
	}
	if gpus[1].EccErrors == nil || *gpus[1].EccErrors != 3 {
		t.Errorf("gpu1 ecc=%v", gpus[1].EccErrors)
	}
}

func TestAttachProcesses(t *testing.T) {
	gpus, err := ParseQueryGPU(fixture)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	attachProcesses(gpus, procFixture)
	if len(gpus[0].Processes) != 0 {
		t.Errorf("gpu0 should have no processes: %v", gpus[0].Processes)
	}
	if len(gpus[1].Processes) != 1 {
		t.Fatalf("gpu1 want 1 process, got %v", gpus[1].Processes)
	}
	p := gpus[1].Processes[0]
	if p.PID != 1234 || p.Name != "python3" || p.MemMB != 20480 {
		t.Errorf("process wrong: %+v", p)
	}
}

func TestParseEmpty(t *testing.T) {
	if _, err := ParseQueryGPU(""); err == nil {
		t.Fatal("empty input should error")
	}
}