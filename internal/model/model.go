// Package model 定义 compute-sentinel 的核心数据结构：agent 上报的指标载荷。
package model

// Report 是 agent 向 server 上报一次的完整载荷。
type Report struct {
	AgentID      string            `json:"agent_id"`           // 服务器唯一标识（默认主机名）
	Hostname     string            `json:"hostname,omitempty"` // 主机名
	AgentVersion string            `json:"agent_version,omitempty"`
	TS           int64             `json:"ts"`               // 采集时间，Unix 毫秒
	Labels       map[string]string `json:"labels,omitempty"` // 用户自定义标签（机房/角色等）
	System       *SystemMetrics    `json:"system,omitempty"` // 系统指标
	GPUs         []GPUMetric       `json:"gpus,omitempty"`   // GPU 指标（可能多卡）
}

// SystemMetrics 系统级指标。
type SystemMetrics struct {
	CPUUtilPct  float64    `json:"cpu_util_pct"`         // CPU 总利用率 %
	CPULoad1    float64    `json:"cpu_load1"`            // 1 分钟负载
	CPUTempC    *float64   `json:"cpu_temp_c,omitempty"` // CPU 温度（不支持时缺省）
	MemUsedMB   uint64     `json:"mem_used_mb"`          // 内存已用 MB
	MemTotalMB  uint64     `json:"mem_total_mb"`         // 内存总量 MB
	SwapUsedMB  uint64     `json:"swap_used_mb"`         // Swap 已用 MB
	SwapTotalMB uint64     `json:"swap_total_mb"`        // Swap 总量 MB
	UptimeSec   uint64     `json:"uptime_sec"`           // 开机时长秒
	Disks       []DiskStat `json:"disks,omitempty"`      // 各分区
	Nets        []NetStat  `json:"nets,omitempty"`       // 各网卡累计字节数
}

// DiskStat 分区指标。
type DiskStat struct {
	Mount   string  `json:"mount"`    // 挂载点
	UsedPct float64 `json:"used_pct"` // 使用率 %
}

// NetStat 网卡累计计数器（由 server/VM 侧计算速率）。
type NetStat struct {
	Iface   string `json:"iface"`
	RxBytes uint64 `json:"rx_bytes_total"`
	TxBytes uint64 `json:"tx_bytes_total"`
}

// GPUMetric 单张 GPU 卡指标。指针字段 = 该卡/驱动不支持时缺省。
type GPUMetric struct {
	Vendor        string   `json:"vendor"`         // nvidia / amd / ascend / cambricon / mthreads ...
	Index         int      `json:"index"`          // 卡序号
	Name          string   `json:"name"`           // 型号名
	UUID          string   `json:"uuid,omitempty"` // 卡 UUID
	DriverVersion string   `json:"driver_version,omitempty"`
	UtilPct       *float64 `json:"util_pct,omitempty"`     // GPU 利用率 %
	MemUsedMB     *uint64  `json:"mem_used_mb,omitempty"`  // 显存已用 MB
	MemTotalMB    *uint64  `json:"mem_total_mb,omitempty"` // 显存总量 MB
	TempC         *float64 `json:"temp_c,omitempty"`       // 温度 ℃
	PowerW        *float64 `json:"power_w,omitempty"`      // 功耗 W
	PowerCapW     *float64 `json:"power_cap_w,omitempty"`  // 功耗上限 W
	FanPct        *float64 `json:"fan_pct,omitempty"`      // 风扇 %
	ClockMHz      *float64 `json:"clock_mhz,omitempty"`    // 核心频率 MHz
	EccErrors     *uint64  `json:"ecc_errors,omitempty"`   // ECC 错误计数
	// 降频原因（nvidia clocks_throttle_reasons 位掩码，见 collector/nvidia 的 Throttle* 常量）。
	// ThrottleOK=false 表示驱动/型号不支持该查询，此时掩码无意义。
	ThrottleMask    uint16       `json:"throttle_mask"`
	ThrottleReasons []string     `json:"throttle_reasons,omitempty"` // 当前激活的原因名（日志/排错用）
	ThrottleOK      bool         `json:"throttle_ok"`
	Processes       []GPUProcess `json:"processes,omitempty"` // 卡上进程
}

// GPUProcess 占用 GPU 的进程。
type GPUProcess struct {
	PID   int    `json:"pid"`
	User  string `json:"user,omitempty"`
	Name  string `json:"name,omitempty"`
	MemMB uint64 `json:"mem_mb,omitempty"`
}
