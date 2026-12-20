package alert

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSenders(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	msg := Message{Title: "[critical] t", Body: "b", Severity: "critical", State: "firing"}

	// Telegram
	oldBase := telegramAPIBase
	telegramAPIBase = srv.URL
	defer func() { telegramAPIBase = oldBase }()
	tg, err := NewSender(Channel{Type: ChannelTelegram, Config: `{"bot_token":"TOK123","chat_id":"42"}`})
	if err != nil {
		t.Fatal(err)
	}
	if err := tg.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/botTOK123/sendMessage" {
		t.Errorf("tg path = %q", gotPath)
	}
	if gotBody["chat_id"] != "42" || gotBody["text"] != "[critical] t\nb" {
		t.Errorf("tg body = %v", gotBody)
	}

	// Bark
	bark, err := NewSender(Channel{Type: ChannelBark, Config: `{"server_url":"` + srv.URL + `","key":"K","group":"g","sound":"bell"}`})
	if err != nil {
		t.Fatal(err)
	}
	if err := bark.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/push" {
		t.Errorf("bark path = %q", gotPath)
	}
	if gotBody["device_key"] != "K" || gotBody["title"] != "[critical] t" || gotBody["body"] != "b" || gotBody["group"] != "g" || gotBody["sound"] != "bell" {
		t.Errorf("bark body = %v", gotBody)
	}

	// Home Assistant
	ha, err := NewSender(Channel{Type: ChannelHomeAssistant, Config: `{"url":"` + srv.URL + `","webhook_id":"cs_alert"}`})
	if err != nil {
		t.Fatal(err)
	}
	if err := ha.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/webhook/cs_alert" {
		t.Errorf("ha path = %q", gotPath)
	}
	if gotBody["title"] != "[critical] t" || gotBody["message"] != "b" || gotBody["severity"] != "critical" || gotBody["state"] != "firing" || gotBody["source"] != "compute-sentinel" {
		t.Errorf("ha body = %v", gotBody)
	}

	// 服务端错误应返回 error
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer errSrv.Close()
	bark2, _ := NewSender(Channel{Type: ChannelBark, Config: `{"server_url":"` + errSrv.URL + `","key":"K"}`})
	if err := bark2.Send(context.Background(), msg); err == nil {
		t.Error("want error on 500")
	}

	// 未知类型
	if _, err := NewSender(Channel{Type: "smtp"}); err == nil {
		t.Error("want error for unknown type")
	}
}

func TestValidateChannelConfig(t *testing.T) {
	// bark 缺省 server_url
	cfg, err := ValidateChannelConfig(ChannelBark, `{"key":"abc"}`)
	if err != nil {
		t.Fatal(err)
	}
	var b BarkConfig
	_ = json.Unmarshal([]byte(cfg), &b)
	if b.ServerURL != "https://api.day.app" {
		t.Errorf("default server_url = %q", b.ServerURL)
	}
	// 缺 key
	if _, err := ValidateChannelConfig(ChannelBark, `{"server_url":"https://x"}`); err == nil {
		t.Error("bark without key should fail")
	}
	// telegram 缺 chat_id
	if _, err := ValidateChannelConfig(ChannelTelegram, `{"bot_token":"t"}`); err == nil {
		t.Error("telegram without chat_id should fail")
	}
	// HA 缺 webhook_id
	if _, err := ValidateChannelConfig(ChannelHomeAssistant, `{"url":"http://h:8123"}`); err == nil {
		t.Error("ha without webhook_id should fail")
	}
	// 非法 JSON
	if _, err := ValidateChannelConfig(ChannelBark, `{`); err == nil {
		t.Error("bad json should fail")
	}
	// 未知类型
	if _, err := ValidateChannelConfig("wechat", `{"key":"k"}`); err == nil {
		t.Error("unknown type should fail")
	}
}

func TestConfigSummaryMasks(t *testing.T) {
	c := Channel{Type: ChannelTelegram, Config: `{"bot_token":"1234567890ABC","chat_id":"42"}`}
	sum := c.ConfigSummary().(channelConfigSummary)
	if len(sum.BotToken) < 5 || sum.BotToken[:4] != "****" {
		t.Errorf("bot_token not masked: %q", sum.BotToken)
	}
	if sum.ChatID != "42" {
		t.Errorf("chat_id = %q", sum.ChatID)
	}
}

func TestRuleValidate(t *testing.T) {
	r := Rule{Name: " x ", Expr: " cs_cpu_util_pct > 90 "}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if r.Name != "x" || r.Expr != "cs_cpu_util_pct > 90" {
		t.Errorf("not trimmed: %+v", r)
	}
	if r.Severity != "warn" {
		t.Errorf("default severity = %q", r.Severity)
	}
	if err := (&Rule{Expr: "a > 1"}).Validate(); err == nil {
		t.Error("empty name should fail")
	}
	if err := (&Rule{Name: "n"}).Validate(); err == nil {
		t.Error("empty expr should fail")
	}
	if err := (&Rule{Name: "n", Expr: "cs_cpu_util_pct"}).Validate(); err == nil {
		t.Error("expr without comparison should fail")
	}
	if err := (&Rule{Name: "n", Expr: "a > 1", Severity: "urgent"}).Validate(); err == nil {
		t.Error("bad severity should fail")
	}
	if err := (&Rule{Name: "n", Expr: "a > 1", ForSec: -1}).Validate(); err == nil {
		t.Error("negative for_sec should fail")
	}
}