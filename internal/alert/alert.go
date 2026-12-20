// Package alert 告警引擎：规则存 SQLite，服务端周期评估 PromQL 表达式，
// 违规持续超过 for 时长后触发（firing），恢复后发送 resolved 通知。
// 通知通道：Telegram / Bark / Home Assistant webhook。
package alert

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Severity 告警级别。
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarn     Severity = "warn"
	SeverityCritical Severity = "critical"
)

// Rule 告警规则。Expr 为 PromQL 比较表达式（如 `cs_gpu_temp_c > 85`），
// 即时查询返回非空即视为违规。
type Rule struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Expr      string `json:"expr"`
	ForSec    int64  `json:"for_sec"`    // 违规需持续的秒数，0 = 立即触发
	Severity  string `json:"severity"`   // info / warn / critical
	RepeatSec int64  `json:"repeat_sec"` // firing 期间重复通知间隔，0 = 只通知一次
	Enabled   bool   `json:"enabled"`
	CreatedAt int64  `json:"created_at"` // unix ms
}

// Validate 规则合法性。
func (r *Rule) Validate() error {
	if strings.TrimSpace(r.Name) == "" {
		return fmt.Errorf("name required")
	}
	if len(r.Name) > 128 {
		return fmt.Errorf("name too long (max 128)")
	}
	expr := strings.TrimSpace(r.Expr)
	if expr == "" {
		return fmt.Errorf("expr required")
	}
	if len(expr) > 1000 {
		return fmt.Errorf("expr too long (max 1000)")
	}
	if !strings.ContainsAny(expr, "><=!") {
		return fmt.Errorf("expr must be a comparison, e.g. `cs_cpu_util_pct > 90`")
	}
	r.Name = strings.TrimSpace(r.Name)
	r.Expr = expr
	if r.ForSec < 0 {
		return fmt.Errorf("for_sec must be >= 0")
	}
	if r.RepeatSec < 0 {
		return fmt.Errorf("repeat_sec must be >= 0")
	}
	switch Severity(r.Severity) {
	case SeverityInfo, SeverityWarn, SeverityCritical:
	case "":
		r.Severity = string(SeverityWarn)
	default:
		return fmt.Errorf("severity must be info/warn/critical")
	}
	return nil
}

// ChannelType 通知通道类型。
type ChannelType string

const (
	ChannelTelegram       ChannelType = "telegram"
	ChannelBark           ChannelType = "bark"
	ChannelHomeAssistant  ChannelType = "homeassistant"
)

// Channel 通知通道。Config 为按类型校验的 JSON。
type Channel struct {
	ID        int64       `json:"id"`
	Name      string      `json:"name"`
	Type      ChannelType `json:"type"`
	Config    string      `json:"-"` // 含凭据，不回传
	Enabled   bool        `json:"enabled"`
	CreatedAt int64       `json:"created_at"`
}

// TelegramConfig Telegram Bot 配置。
type TelegramConfig struct {
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
}

// BarkConfig Bark 配置。ServerURL 缺省 https://api.day.app（自建填自己的地址）。
type BarkConfig struct {
	ServerURL string `json:"server_url"`
	Key       string `json:"key"`
	Group     string `json:"group"`
	Sound     string `json:"sound"`
}

// HAConfig Home Assistant webhook 配置（HA 中用 webhook trigger 自动化接收）。
type HAConfig struct {
	URL       string `json:"url"`        // 如 http://homeassistant:8123
	WebhookID string `json:"webhook_id"` // 自动化里定义的 webhook_id
}

// channelConfigSummary 列表接口返回的脱敏配置。
type channelConfigSummary struct {
	BotToken string `json:"bot_token,omitempty"` // 脱敏
	ChatID   string `json:"chat_id,omitempty"`
	Key      string `json:"key,omitempty"` // 脱敏
	ServerURL string `json:"server_url,omitempty"`
	Group    string `json:"group,omitempty"`
	URL      string `json:"url,omitempty"`
	WebhookID string `json:"webhook_id,omitempty"`
}

// ConfigSummary 返回脱敏后的配置摘要（密钥只留末 4 位）。
func (c *Channel) ConfigSummary() any {
	switch c.Type {
	case ChannelTelegram:
		var cfg TelegramConfig
		_ = json.Unmarshal([]byte(c.Config), &cfg)
		return channelConfigSummary{BotToken: maskSecret(cfg.BotToken), ChatID: cfg.ChatID}
	case ChannelBark:
		var cfg BarkConfig
		_ = json.Unmarshal([]byte(c.Config), &cfg)
		return channelConfigSummary{Key: maskSecret(cfg.Key), ServerURL: cfg.ServerURL, Group: cfg.Group}
	case ChannelHomeAssistant:
		var cfg HAConfig
		_ = json.Unmarshal([]byte(c.Config), &cfg)
		return channelConfigSummary{URL: cfg.URL, WebhookID: cfg.WebhookID}
	}
	return nil
}

func maskSecret(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "****"
	}
	return "****" + s[len(s)-4:]
}

// ValidateChannelConfig 按类型校验配置 JSON 并规范化（补默认值）。
func ValidateChannelConfig(t ChannelType, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("config required (JSON)")
	}
	switch t {
	case ChannelTelegram:
		var cfg TelegramConfig
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return "", fmt.Errorf("config: %w", err)
		}
		if cfg.BotToken == "" || cfg.ChatID == "" {
			return "", fmt.Errorf("telegram config requires bot_token and chat_id")
		}
		b, _ := json.Marshal(cfg)
		return string(b), nil
	case ChannelBark:
		var cfg BarkConfig
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return "", fmt.Errorf("config: %w", err)
		}
		if cfg.Key == "" {
			return "", fmt.Errorf("bark config requires key")
		}
		if cfg.ServerURL == "" {
			cfg.ServerURL = "https://api.day.app"
		}
		cfg.ServerURL = strings.TrimRight(cfg.ServerURL, "/")
		b, _ := json.Marshal(cfg)
		return string(b), nil
	case ChannelHomeAssistant:
		var cfg HAConfig
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return "", fmt.Errorf("config: %w", err)
		}
		if cfg.URL == "" || cfg.WebhookID == "" {
			return "", fmt.Errorf("homeassistant config requires url and webhook_id")
		}
		cfg.URL = strings.TrimRight(cfg.URL, "/")
		b, _ := json.Marshal(cfg)
		return string(b), nil
	}
	return "", fmt.Errorf("unknown channel type %q (telegram/bark/homeassistant)", t)
}

// Event 告警事件（触发 / 恢复）。
type Event struct {
	ID        int64  `json:"id"`
	RuleID    int64  `json:"rule_id"`
	RuleName  string `json:"rule_name"`
	State     string `json:"state"` // firing / resolved
	Severity  string `json:"severity"`
	Detail    string `json:"detail"`
	CreatedAt int64  `json:"created_at"` // unix ms
}