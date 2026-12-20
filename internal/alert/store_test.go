package alert

import (
	"database/sql"
	"errors"
	"testing"

	_ "modernc.org/sqlite"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", t.TempDir()+"/store.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestStoreRuleCRUD(t *testing.T) {
	st := newTestStore(t)
	id, err := st.CreateRule(Rule{Name: "r1", Expr: "a > 1", ForSec: 60, Severity: "critical", RepeatSec: 300, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	// 重名
	if _, err := st.CreateRule(Rule{Name: "r1", Expr: "b > 1"}); err == nil {
		t.Error("duplicate name should fail")
	}
	rules, err := st.ListRules()
	if err != nil || len(rules) != 1 {
		t.Fatalf("list: %v %v", rules, err)
	}
	r := rules[0]
	if r.ID != id || r.ForSec != 60 || r.Severity != "critical" || !r.Enabled || r.CreatedAt == 0 {
		t.Errorf("rule = %+v", r)
	}
	// 更新
	if err := st.UpdateRule(id, Rule{Name: "r1b", Expr: "a > 2", Severity: "info", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	enabled, _ := st.ListEnabledRules()
	if len(enabled) != 0 {
		t.Error("disabled rule should not be in enabled list")
	}
	// 启用开关
	if err := st.SetRuleEnabled(id, true); err != nil {
		t.Fatal(err)
	}
	enabled, _ = st.ListEnabledRules()
	if len(enabled) != 1 || enabled[0].Name != "r1b" {
		t.Errorf("enabled = %+v", enabled)
	}
	// 不存在
	if err := st.UpdateRule(999, Rule{Name: "x", Expr: "a > 1"}); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("want ErrNoRows, got %v", err)
	}
	if err := st.DeleteRule(id); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteRule(id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("want ErrNoRows on second delete, got %v", err)
	}
}

func TestStoreChannelCRUD(t *testing.T) {
	st := newTestStore(t)
	id, err := st.CreateChannel(Channel{Name: "tg", Type: ChannelTelegram, Config: `{"bot_token":"t","chat_id":"1"}`, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	chs, err := st.ListChannels()
	if err != nil || len(chs) != 1 {
		t.Fatalf("list: %v %v", chs, err)
	}
	if chs[0].Config != `{"bot_token":"t","chat_id":"1"}` {
		t.Errorf("config = %q", chs[0].Config)
	}
	if err := st.UpdateChannel(id, Channel{Name: "tg2", Type: ChannelTelegram, Config: `{"bot_token":"t2","chat_id":"2"}`, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	enabled, _ := st.ListEnabledChannels()
	if len(enabled) != 0 {
		t.Error("disabled channel should not be listed")
	}
	if err := st.DeleteChannel(id); err != nil {
		t.Fatal(err)
	}
}

func TestStoreEvents(t *testing.T) {
	st := newTestStore(t)
	for i := 0; i < 5; i++ {
		if err := st.AddEvent(Event{RuleID: 1, RuleName: "r", State: "firing", Severity: "warn", Detail: "d"}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := st.ListEvents(3)
	if err != nil || len(events) != 3 {
		t.Fatalf("want 3, got %d %v", len(events), err)
	}
	if events[0].ID <= events[2].ID {
		t.Error("events should be newest first")
	}
	if err := st.PruneEvents(2); err != nil {
		t.Fatal(err)
	}
	events, _ = st.ListEvents(100)
	if len(events) != 2 {
		t.Errorf("after prune want 2, got %d", len(events))
	}
}