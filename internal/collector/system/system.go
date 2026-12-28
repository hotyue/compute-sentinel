// Package system 采集系统级指标（CPU/内存/磁盘/网络/温度），基于 gopsutil，
// 跨平台（Linux/Windows，amd64/arm64/loong64）。
package system

import (
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/sensors"

	"github.com/hotyue/compute-sentinel/internal/model"
)

// Collector 系统指标采集器。
// CPU 利用率由后台 goroutine 以 1s 间隔持续采样缓存，避免阻塞采集主循环。
type Collector struct {
	mu      sync.Mutex
	util    float64
	haveCP  bool
	started bool
	stop    chan struct{}
}

// New 创建采集器（不启动后台采样，首次 Collect 时惰性启动）。
func New() *Collector { return &Collector{stop: make(chan struct{})} }

// Start 启动 CPU 利用率后台采样。
func (c *Collector) Start() {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-c.stop:
				return
			case <-t.C:
				if pct, err := cpu.Percent(time.Second, false); err == nil && len(pct) > 0 {
					c.mu.Lock()
					c.util = pct[0]
					c.haveCP = true
					c.mu.Unlock()
				}
			}
		}
	}()
}

// Stop 停止后台采样。
func (c *Collector) Stop() {
	select {
	case <-c.stop:
	default:
		close(c.stop)
	}
}

// Collect 采集一次系统指标。
func (c *Collector) Collect() *model.SystemMetrics {
	m := &model.SystemMetrics{}

	// CPU 利用率（后台采样缓存；启动后第一个采样周期内为 0）
	c.mu.Lock()
	if c.haveCP {
		m.CPUUtilPct = c.util
	}
	c.mu.Unlock()

	// 负载（Windows 上通常为空/报错，忽略）
	if avg, err := load.Avg(); err == nil {
		m.CPULoad1 = avg.Load1
	}

	// 温度：best-effort，取合理区间内的最大值（不同平台传感器命名差异大）
	if temps, err := sensors.SensorsTemperatures(); err == nil {
		var maxT float64
		found := false
		for _, s := range temps {
			if s.Temperature > 5 && s.Temperature < 115 {
				if !found || s.Temperature > maxT {
					maxT = s.Temperature
					found = true
				}
			}
		}
		if found {
			m.CPUTempC = &maxT
		}
	}

	// 内存 / Swap
	if vm, err := mem.VirtualMemory(); err == nil {
		m.MemUsedMB = vm.Used / 1024 / 1024
		m.MemTotalMB = vm.Total / 1024 / 1024
	}
	if sw, err := mem.SwapMemory(); err == nil {
		m.SwapUsedMB = sw.Used / 1024 / 1024
		m.SwapTotalMB = sw.Total / 1024 / 1024
	}

	// 运行时间
	if hi, err := host.Info(); err == nil {
		m.UptimeSec = hi.Uptime
	}

	// 磁盘分区使用率
	if parts, err := disk.Partitions(false); err == nil {
		for _, p := range parts {
			if u, err := disk.Usage(p.Mountpoint); err == nil {
				m.Disks = append(m.Disks, model.DiskStat{Mount: p.Mountpoint, UsedPct: u.UsedPercent})
			}
		}
	}

	// 网络累计计数器（速率由查询侧 rate() 计算）
	if counters, err := gnet.IOCounters(false); err == nil {
		for _, n := range counters {
			if n.Name == "lo" || n.Name == "Loopback Pseudo-Interface 1" {
				continue
			}
			m.Nets = append(m.Nets, model.NetStat{Iface: n.Name, RxBytes: n.BytesRecv, TxBytes: n.BytesSent})
		}
	}

	return m
}
