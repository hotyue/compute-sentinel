package main

import (
	"context"
	"testing"

	"github.com/hotyue/compute-sentinel/internal/config"
	"github.com/hotyue/compute-sentinel/internal/model"
)

// fakeGPU 可切换 Detect 结果的假采集器，用于验证 probe 的重探行为。
type fakeGPU struct {
	name   string
	detect bool
}

func (f *fakeGPU) Name() string { return f.name }

func (f *fakeGPU) Collect(ctx context.Context) ([]model.GPUMetric, error) {
	return nil, nil
}

func (f *fakeGPU) Detect(ctx context.Context) bool { return f.detect }

// auto 模式下初始探测失败不应永久丢弃采集器：probe 重探成功后接入，
// 且重复 probe 不会重复添加。
func TestGPUSetAutoProbeRetry(t *testing.T) {
	f := &fakeGPU{name: "nvidia"}
	set := &gpuSet{
		sel:         config.GPUSelection{Auto: true},
		implemented: []gpuCollector{f},
	}
	set.initial(context.Background())
	if got := len(set.List()); got != 0 {
		t.Fatalf("initial: want 0 active, got %d", got)
	}
	f.detect = true // 模拟驱动迟到就绪
	set.probe(context.Background())
	if got := len(set.List()); got != 1 {
		t.Fatalf("after probe: want 1 active, got %d", got)
	}
	set.probe(context.Background())
	if got := len(set.List()); got != 1 {
		t.Fatalf("second probe: want still 1 active, got %d", got)
	}
}

// 显式列表按名字直接启用，不经探测（即使 Detect 失败）。
func TestGPUSetExplicitNoProbe(t *testing.T) {
	f := &fakeGPU{name: "nvidia"} // detect 保持 false
	set := &gpuSet{
		sel:         config.GPUSelection{Vendors: []string{"nvidia"}},
		implemented: []gpuCollector{f},
	}
	set.initial(context.Background())
	if got := len(set.List()); got != 1 {
		t.Fatalf("explicit: want 1 active, got %d", got)
	}
}
