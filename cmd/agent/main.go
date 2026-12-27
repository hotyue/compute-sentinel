// compute-sentinel agent：部署在算力服务器上的采集端。
// 采集 CPU/GPU（当前支持 NVIDIA，其他卡模块化扩展）指标，
// 按配置周期向 server 上报；断网时本地缓存自动重发。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/hotyue/compute-sentinel/internal/collector/nvidia"
	"github.com/hotyue/compute-sentinel/internal/collector/system"
	"github.com/hotyue/compute-sentinel/internal/config"
	"github.com/hotyue/compute-sentinel/internal/model"
	"github.com/hotyue/compute-sentinel/internal/pusher"
)

var version = "dev" // ldflags 注入

// gpuCollector GPU 采集器接口（各厂商模块实现）。
type gpuCollector interface {
	Name() string
	Collect(ctx context.Context) ([]model.GPUMetric, error)
}

// detector 支持启动探测的采集器。
type detector interface {
	Detect(ctx context.Context) bool
}

func main() {
	configPath := flag.String("config", "config.yaml", "agent 配置文件路径")
	once := flag.Bool("once", false, "采集并上报一次后退出（调试用）")
	debug := flag.Bool("debug", false, "只打印采集结果，不上报")
	flag.Parse()

	cfg, err := config.LoadAgent(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	hostname, _ := os.Hostname()
	agentID := cfg.AgentID
	if agentID == "" {
		agentID = hostname
	}

	dataDir := cfg.DataDir
	if dataDir == "" {
		if exe, err := os.Executable(); err == nil {
			dataDir = filepath.Join(filepath.Dir(exe), "data")
		} else {
			dataDir = "./data"
		}
	}

	// 系统采集器
	var sysColl *system.Collector
	if *cfg.Collectors.System {
		sysColl = system.New()
		sysColl.Start()
		defer sysColl.Stop()
	}

	// GPU 采集器：auto 模式启动时先探测一次，未就绪的（如开机驱动未加载）
	// 由主循环周期性重探，而不是永久丢弃。
	set := newGPUSet(cfg.Collectors.GPU)
	{
		dctx, dcancel := context.WithTimeout(context.Background(), gpuDetectTimeout)
		set.initial(dctx)
		dcancel()
	}
	log.Printf("compute-sentinel agent %s | agent_id=%s interval=%s targets=%d gpu_collectors=%d",
		version, agentID, cfg.Interval.Duration, len(cfg.Targets), len(set.List()))

	targets := make([]pusher.Target, 0, len(cfg.Targets))
	for _, t := range cfg.Targets {
		targets = append(targets, pusher.Target{URL: t.URL, Token: t.Token})
	}
	p := pusher.New(targets, dataDir)

	collect := func(ctx context.Context) {
		rep := &model.Report{
			AgentID:      agentID,
			Hostname:     hostname,
			AgentVersion: version,
			TS:           time.Now().UnixMilli(),
			Labels:       cfg.Labels,
		}
		if sysColl != nil {
			rep.System = sysColl.Collect()
		}
		for _, g := range set.List() {
			list, err := g.Collect(ctx)
			if err != nil {
				log.Printf("gpu %s: collect failed: %v", g.Name(), err)
				continue
			}
			rep.GPUs = append(rep.GPUs, list...)
		}
		if *debug {
			b, _ := json.MarshalIndent(rep, "", "  ")
			fmt.Println(string(b))
			return
		}
		if err := p.Push(ctx, rep); err != nil {
			log.Printf("push failed (spooled): %v", err)
			return
		}
		log.Printf("reported: %d disk(s)/%d gpu(s)", len(rep.System.Disks), len(rep.GPUs))
	}

	if *once {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		collect(ctx)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(cfg.Interval.Duration)
	defer ticker.Stop()
	probeTicker := time.NewTicker(gpuProbeInterval)
	defer probeTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Println("shutting down")
			return
		case <-probeTicker.C:
			// auto 模式：驱动晚于 agent 就绪时，迟到探测到的采集器自动接入。
			if cfg.Collectors.GPU.Auto {
				dctx, dcancel := context.WithTimeout(ctx, gpuDetectTimeout)
				set.probe(dctx)
				dcancel()
			}
		case <-ticker.C:
			cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			collect(cctx)
			cancel()
		}
	}
}

// gpuDetectTimeout 单次 GPU 探测的超时。
const gpuDetectTimeout = 3 * time.Second

// gpuProbeInterval auto 模式下重探未启用采集器的间隔。
const gpuProbeInterval = 30 * time.Second

// gpuSet 管理 GPU 采集器的选择与（auto 模式）延迟探测。
// 显式列表按名字匹配、直接启用（不探测，Collect 失败时主循环已有日志处理）；
// auto 模式先探测一次，失败的采集器保留在候选里由 probe 周期性重探，
// 应对开机时驱动尚未就绪的情形。
type gpuSet struct {
	sel         config.GPUSelection
	implemented []gpuCollector
	active      []gpuCollector
}

// newGPUSet 创建采集器集合。已实现的采集器（后续模块化在此追加
// amd/cambricon/mthreads/hygon...）集中登记于此。
func newGPUSet(sel config.GPUSelection) *gpuSet {
	return &gpuSet{
		sel:         sel,
		implemented: []gpuCollector{nvidia.New()},
	}
}

// List 返回当前已启用的采集器（主循环单 goroutine 访问，无需同步）。
func (s *gpuSet) List() []gpuCollector { return s.active }

// initial 按配置做一次初始选择。
func (s *gpuSet) initial(ctx context.Context) {
	if !s.sel.Auto {
		for _, g := range s.implemented {
			for _, v := range s.sel.Vendors {
				if v == g.Name() {
					s.active = append(s.active, g)
					break
				}
			}
		}
		for _, v := range s.sel.Vendors {
			known := false
			for _, g := range s.implemented {
				if g.Name() == v {
					known = true
					break
				}
			}
			if !known {
				log.Printf("warning: gpu vendor %q not implemented yet (see roadmap)", v)
			}
		}
		return
	}
	s.probe(ctx)
}

// probe 探测尚未启用的采集器并追加；已全部启用时不执行任何探测。
func (s *gpuSet) probe(ctx context.Context) {
	for _, g := range s.implemented {
		if s.contains(g) {
			continue
		}
		if d, ok := g.(detector); ok && d.Detect(ctx) {
			log.Printf("gpu collector enabled: %s", g.Name())
			s.active = append(s.active, g)
		}
	}
}

func (s *gpuSet) contains(g gpuCollector) bool {
	for _, a := range s.active {
		if a == g {
			return true
		}
	}
	return false
}
