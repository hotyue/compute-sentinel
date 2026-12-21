package nvidia

import (
	"testing"
)

func TestParseThrottle(t *testing.T) {
	// 列序：index, gpu_idle, applications_clocks_setting, sw_power_cap, hw_slowdown,
	//       sync_boost, sw_thermal_slowdown, hw_thermal_slowdown, hw_power_brake_slowdown
	csvText := "0, Not Active, Not Active, Active, Not Active, Not Active, Not Active, Not Active, Not Active\n" +
		"1, Active, Not Active, Not Active, Not Active, Not Active, Not Active, Active, Not Active\n" +
		"2, [N/A], [N/A], [N/A], [N/A], [N/A], [N/A], [N/A], [N/A]\n" +
		"bad-line\n"

	got := ParseThrottle(csvText)
	if len(got) != 3 {
		t.Fatalf("parsed %d cards, want 3", len(got))
	}

	// GPU0：仅 sw_power_cap → 受限位命中
	if got[0].Mask != ThrottleSWPowerCap {
		t.Errorf("gpu0 mask = %d, want %d", got[0].Mask, ThrottleSWPowerCap)
	}
	if len(got[0].Reasons) != 1 || got[0].Reasons[0] != "sw_power_cap" {
		t.Errorf("gpu0 reasons = %v", got[0].Reasons)
	}
	if got[0].Mask&ThrottleRestrictedMask == 0 {
		t.Error("gpu0 should hit restricted mask")
	}

	// GPU1：idle（不计受限）+ hw_thermal（计受限）
	if got[1].Mask != ThrottleIdle|ThrottleHWThermal {
		t.Errorf("gpu1 mask = %d, want %d", got[1].Mask, ThrottleIdle|ThrottleHWThermal)
	}
	if got[1].Mask&ThrottleRestrictedMask == 0 {
		t.Error("gpu1 should hit restricted mask via hw_thermal")
	}
	// idle 本身不在受限掩码内
	if ThrottleIdle&ThrottleRestrictedMask != 0 {
		t.Error("idle must not be in restricted mask")
	}

	// GPU2：[N/A] 全部视为未激活
	if got[2].Mask != 0 || len(got[2].Reasons) != 0 {
		t.Errorf("gpu2 = %+v, want zero state", got[2])
	}
}

func TestParseThrottleEmpty(t *testing.T) {
	if got := ParseThrottle(""); len(got) != 0 {
		t.Errorf("empty input = %+v", got)
	}
	if got := ParseThrottle("[N/A], [N/A]\n"); len(got) != 0 {
		t.Errorf("short row = %+v", got)
	}
}

func TestThrottleRestrictedMaskValue(t *testing.T) {
	// 位值固定（与 nvidia-smi 字段一一对应，改动需同步日报口径）
	want := uint16(ThrottleSWPowerCap | ThrottleHWSlowdown | ThrottleSWThermal | ThrottleHWThermal | ThrottleHWPBrake)
	if ThrottleRestrictedMask != want {
		t.Errorf("restricted mask = %d, want %d", ThrottleRestrictedMask, want)
	}
	if ThrottleRestrictedMask != 0xEC { // 4|8|32|64|128
		t.Errorf("restricted mask = %#x, want 0xEC", ThrottleRestrictedMask)
	}
}
