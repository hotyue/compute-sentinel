package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const oneTarget = `
targets:
  - url: http://127.0.0.1:18080
    token: csat_test
`

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustLoad(t *testing.T, content string) *AgentConfig {
	t.Helper()
	cfg, err := LoadAgent(writeConfig(t, content))
	if err != nil {
		t.Fatalf("LoadAgent: %v", err)
	}
	return cfg
}

func TestLoadAgentFull(t *testing.T) {
	cfg := mustLoad(t, `
targets:
  - url: http://a:18080
    token: t1
  - url: https://b:443
    token: t2
agent_id: gpu-01
interval: 30s
labels:
  room: lab
  role: train
collectors:
  system: false
  gpu: nvidia
data_dir: /var/lib/cs
`)
	if len(cfg.Targets) != 2 || cfg.Targets[1].URL != "https://b:443" || cfg.Targets[1].Token != "t2" {
		t.Errorf("targets = %+v", cfg.Targets)
	}
	if cfg.AgentID != "gpu-01" || cfg.Interval.Duration != 30*time.Second {
		t.Errorf("agent_id=%q interval=%v", cfg.AgentID, cfg.Interval.Duration)
	}
	if cfg.Labels["room"] != "lab" || cfg.Labels["role"] != "train" {
		t.Errorf("labels = %v", cfg.Labels)
	}
	if cfg.Collectors.System == nil || *cfg.Collectors.System {
		t.Error("system should be explicitly false")
	}
	if cfg.Collectors.GPU.Auto || len(cfg.Collectors.GPU.Vendors) != 1 || cfg.Collectors.GPU.Vendors[0] != "nvidia" {
		t.Errorf("gpu = %+v", cfg.Collectors.GPU)
	}
	if cfg.DataDir != "/var/lib/cs" {
		t.Errorf("data_dir = %q", cfg.DataDir)
	}
}

func TestLoadAgentDefaults(t *testing.T) {
	cfg := mustLoad(t, oneTarget)
	if cfg.Interval.Duration != 10*time.Second {
		t.Errorf("default interval = %v, want 10s", cfg.Interval.Duration)
	}
	if cfg.Collectors.System == nil || !*cfg.Collectors.System {
		t.Error("system should default to true")
	}
	if !cfg.Collectors.GPU.Auto || len(cfg.Collectors.GPU.Vendors) != 0 {
		t.Errorf("gpu should default to auto, got %+v", cfg.Collectors.GPU)
	}
}

func TestLoadAgentGPUSelection(t *testing.T) {
	cases := []struct {
		yaml    string
		auto    bool
		vendors []string
	}{
		{"auto", true, nil},
		{"AUTO", true, nil},
		{" auto ", true, nil},
		{"none", false, nil},
		{"off", false, nil},
		{"false", false, nil},
		{"nvidia", false, []string{"nvidia"}},
		{"NVIDIA", false, []string{"nvidia"}},
		{"[nvidia, AMD]", false, []string{"nvidia", "amd"}},
		{"[nvidia]", false, []string{"nvidia"}},
		{`""`, true, nil},
	}
	for _, tc := range cases {
		cfg := mustLoad(t, oneTarget+"\ncollectors:\n  gpu: "+tc.yaml+"\n")
		g := cfg.Collectors.GPU
		if g.Auto != tc.auto {
			t.Errorf("gpu: %s → Auto=%v, want %v", tc.yaml, g.Auto, tc.auto)
		}
		if fmt.Sprint(g.Vendors) != fmt.Sprint(tc.vendors) {
			t.Errorf("gpu: %s → Vendors=%v, want %v", tc.yaml, g.Vendors, tc.vendors)
		}
	}
}

func TestLoadAgentInterval(t *testing.T) {
	cases := map[string]time.Duration{
		"30s": 30 * time.Second,
		"1m":  time.Minute,
		"0":   10 * time.Second, // 非正数回落默认值
		"-5s": 10 * time.Second, // 负数回落默认值
	}
	for _, iv := range []string{"30s", "1m", "0", "-5s"} {
		cfg := mustLoad(t, oneTarget+"interval: "+iv+"\n")
		if cfg.Interval.Duration != cases[iv] {
			t.Errorf("interval %s = %v, want %v", iv, cfg.Interval.Duration, cases[iv])
		}
	}
}

func TestLoadAgentValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"no targets", "agent_id: x\n"},
		{"empty file", ""},
		{"target missing url", "targets:\n  - token: t\n"},
		{"target missing token", "targets:\n  - url: http://a\n"},
		{"bad interval", oneTarget + "interval: 10x\n"},
		{"gpu wrong type", oneTarget + "collectors:\n  gpu: 5\n"},
		{"malformed yaml", "targets: [unclosed\n"},
	}
	for _, tc := range cases {
		if _, err := LoadAgent(writeConfig(t, tc.content)); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}
	if _, err := LoadAgent(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("missing file: expected error")
	}
}

func TestDurationUnmarshal(t *testing.T) {
	var cfg struct {
		D Duration `yaml:"d"`
	}
	if err := yaml.Unmarshal([]byte("d: 1m30s\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.D.Duration != 90*time.Second {
		t.Errorf("1m30s = %v", cfg.D.Duration)
	}
	if err := yaml.Unmarshal([]byte("d: soon\n"), &cfg); err == nil || !strings.Contains(err.Error(), "invalid duration") {
		t.Errorf("invalid duration: got %v", err)
	}
}
