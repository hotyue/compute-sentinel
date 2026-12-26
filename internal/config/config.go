// Package config 加载 agent / server 配置。
package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration 支持 yaml 中 "10s"/"1m" 形式的时间配置。
type Duration struct {
	time.Duration
}

// UnmarshalYAML 解析 duration 字符串。
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return err
	}
	pd, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = pd
	return nil
}

// GPUSelection GPU 采集选择：yaml 中可写 gpu: auto / gpu: none / gpu: nvidia / gpu: [nvidia, amd]。
type GPUSelection struct {
	Auto    bool
	Vendors []string
	// explicit 记录 gpu 字段是否在配置中显式出现（UnmarshalYAML 被调用过）。
	// 缺省时 LoadAgent 回落为 Auto，与 system 缺省为开启保持对称；
	// gpu: none 也会走 UnmarshalYAML，explicit=true，故不会被回落覆盖。
	explicit bool
}

// UnmarshalYAML 兼容字符串与列表两种写法。
func (g *GPUSelection) UnmarshalYAML(value *yaml.Node) error {
	g.explicit = true
	if value.Kind == yaml.SequenceNode {
		var list []string
		if err := value.Decode(&list); err != nil {
			return fmt.Errorf("gpu vendor list: %w", err)
		}
		g.Auto = false
		for _, v := range list {
			g.Vendors = append(g.Vendors, strings.ToLower(strings.TrimSpace(v)))
		}
		return nil
	}
	if value.Kind != yaml.ScalarNode {
		return fmt.Errorf("gpu selection must be string or list, got node %v", value.Kind)
	}
	// 数字（如 gpu: 5）不可能是厂商名：yaml.v3 会把它解码成字符串 "5"，
	// 若不拦截，会静默选中不存在的厂商。布尔量仍按字符串语义处理。
	if value.Tag == "!!int" || value.Tag == "!!float" {
		return fmt.Errorf("gpu selection must be string or list, got number %q", value.Value)
	}
	switch s := strings.ToLower(strings.TrimSpace(value.Value)); s {
	case "", "auto", "all", "*", "true", "yes", "on":
		g.Auto = true
	case "none", "off", "false", "no":
		g.Auto = false
		g.Vendors = nil
	default:
		g.Auto = false
		g.Vendors = []string{s}
	}
	return nil
}

// TargetConfig 一个上报目标（server 地址 + agent token）。
type TargetConfig struct {
	URL   string `yaml:"url"`
	Token string `yaml:"token"`
}

// AgentConfig agent 配置文件结构。
type AgentConfig struct {
	Targets    []TargetConfig    `yaml:"targets"`
	AgentID    string            `yaml:"agent_id"` // 缺省用主机名
	Interval   Duration          `yaml:"interval"`
	Labels     map[string]string `yaml:"labels"`
	Collectors struct {
		System *bool          `yaml:"system"` // nil → true
		GPU    GPUSelection   `yaml:"gpu"`
	} `yaml:"collectors"`
	DataDir string `yaml:"data_dir"` // 断网缓存目录，缺省 <可执行文件目录>/data
}

// LoadAgent 读取并校验 agent 配置，应用默认值。
func LoadAgent(path string) (*AgentConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	cfg := &AgentConfig{}
	if err := yaml.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if cfg.Interval.Duration <= 0 {
		cfg.Interval.Duration = 10 * time.Second
	}
	if !cfg.Collectors.GPU.explicit {
		// gpu 字段缺省时自动探测，与 system 缺省为开启保持对称；
		// 显式 gpu: none 时 explicit 为真，不受影响。
		cfg.Collectors.GPU.Auto = true
	}
	if cfg.Collectors.System == nil {
		t := true
		cfg.Collectors.System = &t
	}
	if len(cfg.Targets) == 0 {
		return nil, fmt.Errorf("config %s: at least one target required", path)
	}
	for i, t := range cfg.Targets {
		if t.URL == "" {
			return nil, fmt.Errorf("config %s: targets[%d].url required", path, i)
		}
		if t.Token == "" {
			return nil, fmt.Errorf("config %s: targets[%d].token required", path, i)
		}
	}
	return cfg, nil
}