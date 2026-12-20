// Package nvidia 通过 nvidia-smi CLI 采集 NVIDIA GPU 指标。
// 不使用 cgo/DCGM/NVML 库，保持 agent 为单二进制零依赖。
//
// 字段名均按 nvidia-smi --help-query-gpu / --help-query-compute-apps 实际输出核对：
//   - 核心指标: index,name,uuid,driver_version,utilization.gpu,memory.used,memory.total,
//     temperature.gpu,power.draw,power.limit,fan.speed,clocks.current.graphics
//   - ECC: ecc.errors.uncorrected.aggregate.total（best-effort，消费级卡可能不支持）
//   - 进程: --query-compute-apps=gpu_uuid,pid,process_name,used_gpu_memory
//     （Windows WDDM 模式下显存字段不可用，整体 best-effort）
// 不支持的字段驱动返回 [N/A]，解析为 nil。
package nvidia

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"github.com/hotyue/compute-sentinel/internal/model"
)

const smiBin = "nvidia-smi"

const coreFields = "index,name,uuid,driver_version,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw,power.limit,fan.speed,clocks.current.graphics"

const eccFields = "ecc.errors.uncorrected.aggregate.total"

// Collector 实现 GPU 采集器接口。
type Collector struct{}

// New 创建 NVIDIA 采集器。
func New() *Collector { return &Collector{} }

// Name 返回采集器名称。
func (Collector) Name() string { return "nvidia" }

// Detect 探测本机是否存在可用的 nvidia-smi。
func (Collector) Detect(ctx context.Context) bool {
	out, err := run(ctx, "-L")
	return err == nil && strings.TrimSpace(out) != ""
}

// Collect 采集所有 NVIDIA GPU 指标。
func (Collector) Collect(ctx context.Context) ([]model.GPUMetric, error) {
	out, err := run(ctx, "--query-gpu="+coreFields, "--format=csv,noheader,nounits")
	if err != nil {
		return nil, err
	}
	gpus, err := ParseQueryGPU(out)
	if err != nil {
		return nil, err
	}
	// best-effort：ECC 计数（不支持时整体跳过，不影响核心指标）
	if eccOut, eccErr := run(ctx, "--query-gpu=index,"+eccFields, "--format=csv,noheader,nounits"); eccErr == nil {
		attachECC(gpus, eccOut)
	}
	// best-effort：卡上进程
	if procOut, procErr := run(ctx, "--query-compute-apps=gpu_uuid,pid,process_name,used_gpu_memory", "--format=csv,noheader,nounits"); procErr == nil {
		attachProcesses(gpus, procOut)
	}
	return gpus, nil
}

func run(ctx context.Context, args ...string) (string, error) {
	c := exec.CommandContext(ctx, smiBin, args...)
	applySysProcAttr(c) // Windows: 避免控制台窗口闪烁
	var stdout, stderr strings.Builder
	c.Stdout = &stdout
	c.Stderr = &stderr
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("nvidia-smi %v: %s", args, msg)
	}
	return stdout.String(), nil
}

// ParseQueryGPU 解析 --query-gpu CSV 输出（纯函数，便于离线测试）。
// 每行字段顺序同 coreFields；字段可能带前导空格（nvidia-smi 输出风格），统一 TrimSpace。
func ParseQueryGPU(csvText string) ([]model.GPUMetric, error) {
	r := csv.NewReader(strings.NewReader(csvText))
	r.FieldsPerRecord = -1 // GPU 名称理论上可含逗号，宽容处理
	r.TrimLeadingSpace = true
	var gpus []model.GPUMetric
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse csv: %w", err)
		}
		if len(rec) < 12 {
			return nil, fmt.Errorf("expected >=12 fields, got %d: %v", len(rec), rec)
		}
		idx, err := strconv.Atoi(strings.TrimSpace(rec[0]))
		if err != nil {
			return nil, fmt.Errorf("bad index %q: %w", rec[0], err)
		}
		g := model.GPUMetric{
			Vendor:        "nvidia",
			Index:         idx,
			Name:          strings.TrimSpace(rec[1]),
			UUID:          strings.TrimSpace(rec[2]),
			DriverVersion: strings.TrimSpace(rec[3]),
			UtilPct:       parseF(rec[4]),
			MemUsedMB:     parseU(rec[5]),
			MemTotalMB:    parseU(rec[6]),
			TempC:         parseF(rec[7]),
			PowerW:        parseF(rec[8]),
			PowerCapW:     parseF(rec[9]),
			FanPct:        parseF(rec[10]),
			ClockMHz:      parseF(rec[11]),
		}
		if len(rec) > 12 {
			g.EccErrors = parseU(rec[12])
		}
		gpus = append(gpus, g)
	}
	if len(gpus) == 0 {
		return nil, fmt.Errorf("nvidia-smi returned no GPUs")
	}
	return gpus, nil
}

// attachECC 将 index,<ecc> 两列输出合并进已解析的卡。失败静默。
func attachECC(gpus []model.GPUMetric, csvText string) {
	r := csv.NewReader(strings.NewReader(csvText))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	for {
		rec, err := r.Read()
		if err != nil {
			return
		}
		if len(rec) < 2 {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(rec[0]))
		if err != nil {
			continue
		}
		for i := range gpus {
			if gpus[i].Index == idx {
				gpus[i].EccErrors = parseU(rec[1])
			}
		}
	}
}

// attachProcesses 将 gpu_uuid,pid,process_name,used_gpu_memory 输出按 UUID 挂到卡上。失败静默。
func attachProcesses(gpus []model.GPUMetric, csvText string) {
	byUUID := make(map[string]int, len(gpus))
	for i := range gpus {
		byUUID[gpus[i].UUID] = i
	}
	r := csv.NewReader(strings.NewReader(csvText))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	for {
		rec, err := r.Read()
		if err != nil {
			return
		}
		if len(rec) < 4 {
			continue
		}
		uuid := strings.TrimSpace(rec[0])
		i, ok := byUUID[uuid]
		if !ok {
			continue
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(rec[1]))
		memMB, _ := strconv.ParseUint(strings.TrimSpace(rec[3]), 10, 64)
		gpus[i].Processes = append(gpus[i].Processes, model.GPUProcess{
			PID:   pid,
			Name:  strings.TrimSpace(rec[2]),
			MemMB: memMB,
		})
	}
}

// parseF 解析浮点字段；[N/A] / [Not Supported] / 空 / 非法 → nil。
func parseF(s string) *float64 {
	s = strings.TrimSpace(s)
	if isNA(s) {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &v
}

// parseU 解析无符号整数字段；同 parseF 的容错。
func parseU(s string) *uint64 {
	s = strings.TrimSpace(s)
	if isNA(s) {
		return nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}

func isNA(s string) bool {
	switch s {
	case "", "N/A", "[N/A]", "[Not Supported]", "Not Supported", "[Not Required]":
		return true
	}
	return false
}