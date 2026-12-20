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

	// GPU 采集器
	gpus := selectGPUCollectors(cfg.Collectors.GPU)
	log.Printf("compute-sentinel agent %s | agent_id=%s interval=%s targets=%d gpu_collectors=%d",
		version, agentID, cfg.Interval.Duration, len(cfg.Targets), len(gpus))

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
		for _, g := range gpus {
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
	for {
		select {
		case <-ctx.Done():
			log.Println("shutting down")
			return
		case <-ticker.C:
			cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			collect(cctx)
			cancel()
		}
	}
}

// selectGPUCollectors 按配置选择 GPU 采集器。
// auto：探测本机可用厂商；显式列表：按名字匹配（未实现的厂商给出提示）。
func selectGPUCollectors(sel config.GPUSelection) []gpuCollector {
	// 已实现的采集器（后续模块化在此追加 amd/cambricon/mthreads/hygon...）
	implemented := []gpuCollector{nvidia.New()}

	if sel.Auto {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var out []gpuCollector
		for _, g := range implemented {
			if d, ok := g.(detector); ok && d.Detect(ctx) {
				out = append(out, g)
			}
		}
		return out
	}

	var out []gpuCollector
	for _, g := range implemented {
		for _, v := range sel.Vendors {
			if v == g.Name() {
				out = append(out, g)
				break
			}
		}
	}
	for _, v := range sel.Vendors {
		known := false
		for _, g := range implemented {
			if g.Name() == v {
				known = true
				break
			}
		}
		if !known {
			log.Printf("warning: gpu vendor %q not implemented yet (see roadmap)", v)
		}
	}
	return out
}