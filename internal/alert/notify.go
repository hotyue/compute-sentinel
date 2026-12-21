package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Message 一条告警通知。
type Message struct {
	Title    string // 如 "[critical] GPU 温度过高"
	Body     string // 详情（指标、当前值、时间）
	Severity string
	State    string // firing / resolved
	Pre      bool   // Body 以等宽字体渲染（仅 Telegram 生效，<pre>），用于 ASCII 图表对齐
}

// Sender 向单个通道发送消息。
type Sender interface {
	Send(ctx context.Context, msg Message) error
}

// NewSender 按通道构造发送器。
func NewSender(c Channel) (Sender, error) {
	switch c.Type {
	case ChannelTelegram:
		var cfg TelegramConfig
		if err := json.Unmarshal([]byte(c.Config), &cfg); err != nil {
			return nil, fmt.Errorf("telegram config: %w", err)
		}
		return &telegramSender{token: cfg.BotToken, chatID: cfg.ChatID}, nil
	case ChannelBark:
		var cfg BarkConfig
		if err := json.Unmarshal([]byte(c.Config), &cfg); err != nil {
			return nil, fmt.Errorf("bark config: %w", err)
		}
		if cfg.ServerURL == "" {
			cfg.ServerURL = "https://api.day.app"
		}
		return &barkSender{serverURL: strings.TrimRight(cfg.ServerURL, "/"), key: cfg.Key, group: cfg.Group, sound: cfg.Sound}, nil
	case ChannelHomeAssistant:
		var cfg HAConfig
		if err := json.Unmarshal([]byte(c.Config), &cfg); err != nil {
			return nil, fmt.Errorf("ha config: %w", err)
		}
		return &haSender{url: strings.TrimRight(cfg.URL, "/"), webhookID: cfg.WebhookID}, nil
	}
	return nil, fmt.Errorf("unknown channel type %q", c.Type)
}

var httpTimeout = 10 * time.Second

func postJSON(ctx context.Context, url string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s returned %d", url, resp.StatusCode)
	}
	return nil
}

// telegramAPIBase Telegram Bot API 基地址（测试可覆盖）。
var telegramAPIBase = "https://api.telegram.org"

// ---- Telegram ----

type telegramSender struct {
	token  string
	chatID string
}

func (t *telegramSender) Send(ctx context.Context, msg Message) error {
	url := telegramAPIBase + "/bot" + t.token + "/sendMessage"
	body := escapeTelegramHTML(msg.Body)
	if msg.Pre {
		body = "<pre>" + body + "</pre>"
	}
	return postJSON(ctx, url, map[string]any{
		"chat_id":    t.chatID,
		"text":       escapeTelegramHTML(msg.Title) + "\n" + body,
		"parse_mode": "HTML",
	})
}

// escapeTelegramHTML 转义 Telegram HTML 解析模式的特殊字符。
func escapeTelegramHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

// ---- Bark ----

type barkSender struct {
	serverURL string
	key       string
	group     string
	sound     string
}

func (b *barkSender) Send(ctx context.Context, msg Message) error {
	payload := map[string]any{
		"device_key": b.key,
		"title":      msg.Title,
		"body":       msg.Body,
		"group":      "compute-sentinel",
	}
	if b.group != "" {
		payload["group"] = b.group
	}
	if b.sound != "" {
		payload["sound"] = b.sound
	}
	return postJSON(ctx, b.serverURL+"/push", payload)
}

// ---- Home Assistant webhook ----

type haSender struct {
	url       string
	webhookID string
}

func (h *haSender) Send(ctx context.Context, msg Message) error {
	url := fmt.Sprintf("%s/api/webhook/%s", h.url, h.webhookID)
	return postJSON(ctx, url, map[string]any{
		"title":    msg.Title,
		"message":  msg.Body,
		"severity": msg.Severity,
		"state":    msg.State,
		"source":   "compute-sentinel",
	})
}

// NotifyAll 向所有启用通道发送消息，返回每个通道的错误（通道名 → error）。
func NotifyAll(ctx context.Context, channels []Channel, msg Message) map[string]error {
	results := map[string]error{}
	for _, c := range channels {
		sender, err := NewSender(c)
		if err != nil {
			results[c.Name] = err
			continue
		}
		if err := sender.Send(ctx, msg); err != nil {
			results[c.Name] = err
		}
	}
	return results
}