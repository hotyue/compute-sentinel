package alert

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Store 告警元数据（规则 / 通道 / 事件）的 SQLite 存取。
type Store struct {
	db *sql.DB
}

// NewStore 建表（幂等）并返回 Store。
func NewStore(db *sql.DB) (*Store, error) {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS alert_rules (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			name        TEXT NOT NULL UNIQUE,
			expr        TEXT NOT NULL,
			for_sec     INTEGER NOT NULL DEFAULT 0,
			severity    TEXT NOT NULL DEFAULT 'warn',
			repeat_sec  INTEGER NOT NULL DEFAULT 0,
			enabled     INTEGER NOT NULL DEFAULT 1,
			created_at  INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS alert_channels (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			name        TEXT NOT NULL UNIQUE,
			type        TEXT NOT NULL,
			config      TEXT NOT NULL,
			enabled     INTEGER NOT NULL DEFAULT 1,
			created_at  INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS alert_events (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			rule_id     INTEGER NOT NULL,
			rule_name   TEXT NOT NULL,
			state       TEXT NOT NULL,
			severity    TEXT NOT NULL,
			detail      TEXT NOT NULL,
			created_at  INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_alert_events_created ON alert_events(created_at DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return nil, fmt.Errorf("alert migrate: %w", err)
		}
	}
	return &Store{db: db}, nil
}

// ---- 规则 ----

// ListRules 全部规则（管理用）。
func (s *Store) ListRules() ([]Rule, error) {
	rows, err := s.db.Query(`SELECT id, name, expr, for_sec, severity, repeat_sec, enabled, created_at FROM alert_rules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var r Rule
		var enabled int
		if err := rows.Scan(&r.ID, &r.Name, &r.Expr, &r.ForSec, &r.Severity, &r.RepeatSec, &enabled, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Enabled = enabled == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListEnabledRules 启用中的规则（引擎评估用）。
func (s *Store) ListEnabledRules() ([]Rule, error) {
	rows, err := s.db.Query(`SELECT id, name, expr, for_sec, severity, repeat_sec, enabled, created_at FROM alert_rules WHERE enabled=1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var r Rule
		var enabled int
		if err := rows.Scan(&r.ID, &r.Name, &r.Expr, &r.ForSec, &r.Severity, &r.RepeatSec, &enabled, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Enabled = enabled == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// CreateRule 新增规则，返回新 id。
func (s *Store) CreateRule(r Rule) (int64, error) {
	res, err := s.db.Exec(
		`INSERT INTO alert_rules (name, expr, for_sec, severity, repeat_sec, enabled, created_at) VALUES (?,?,?,?,?,?,?)`,
		r.Name, r.Expr, r.ForSec, r.Severity, r.RepeatSec, b2i(r.Enabled), time.Now().UnixMilli())
	if err != nil {
		return 0, mapUnique(err, "rule name already exists")
	}
	return res.LastInsertId()
}

// UpdateRule 更新规则（name/expr/for/severity/repeat/enabled 全量覆盖）。
func (s *Store) UpdateRule(id int64, r Rule) error {
	res, err := s.db.Exec(
		`UPDATE alert_rules SET name=?, expr=?, for_sec=?, severity=?, repeat_sec=?, enabled=? WHERE id=?`,
		r.Name, r.Expr, r.ForSec, r.Severity, r.RepeatSec, b2i(r.Enabled), id)
	if err != nil {
		return mapUnique(err, "rule name already exists")
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteRule 删除规则。
func (s *Store) DeleteRule(id int64) error {
	res, err := s.db.Exec(`DELETE FROM alert_rules WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SetRuleEnabled 启用 / 停用规则。
func (s *Store) SetRuleEnabled(id int64, enabled bool) error {
	res, err := s.db.Exec(`UPDATE alert_rules SET enabled=? WHERE id=?`, b2i(enabled), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ---- 通道 ----

// ListChannels 全部通道。
func (s *Store) ListChannels() ([]Channel, error) {
	rows, err := s.db.Query(`SELECT id, name, type, config, enabled, created_at FROM alert_channels ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		var c Channel
		var enabled int
		if err := rows.Scan(&c.ID, &c.Name, &c.Type, &c.Config, &enabled, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.Enabled = enabled == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListEnabledChannels 启用中的通道（发通知用）。
func (s *Store) ListEnabledChannels() ([]Channel, error) {
	rows, err := s.db.Query(`SELECT id, name, type, config, enabled, created_at FROM alert_channels WHERE enabled=1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		var c Channel
		var enabled int
		if err := rows.Scan(&c.ID, &c.Name, &c.Type, &c.Config, &enabled, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.Enabled = enabled == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// CreateChannel 新增通道，返回新 id。
func (s *Store) CreateChannel(c Channel) (int64, error) {
	res, err := s.db.Exec(
		`INSERT INTO alert_channels (name, type, config, enabled, created_at) VALUES (?,?,?,?,?)`,
		c.Name, string(c.Type), c.Config, b2i(c.Enabled), time.Now().UnixMilli())
	if err != nil {
		return 0, mapUnique(err, "channel name already exists")
	}
	return res.LastInsertId()
}

// UpdateChannel 更新通道。
func (s *Store) UpdateChannel(id int64, c Channel) error {
	res, err := s.db.Exec(
		`UPDATE alert_channels SET name=?, type=?, config=?, enabled=? WHERE id=?`,
		c.Name, string(c.Type), c.Config, b2i(c.Enabled), id)
	if err != nil {
		return mapUnique(err, "channel name already exists")
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteChannel 删除通道。
func (s *Store) DeleteChannel(id int64) error {
	res, err := s.db.Exec(`DELETE FROM alert_channels WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ---- 事件 ----

// AddEvent 记录告警事件。
func (s *Store) AddEvent(e Event) error {
	_, err := s.db.Exec(
		`INSERT INTO alert_events (rule_id, rule_name, state, severity, detail, created_at) VALUES (?,?,?,?,?,?)`,
		e.RuleID, e.RuleName, e.State, e.Severity, e.Detail, time.Now().UnixMilli())
	return err
}

// ListEvents 最近事件（新→旧），limit 上限 500。
func (s *Store) ListEvents(limit int) ([]Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT id, rule_id, rule_name, state, severity, detail, created_at FROM alert_events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.RuleID, &e.RuleName, &e.State, &e.Severity, &e.Detail, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PruneEvents 只保留最近 keep 条事件（防膨胀）。
func (s *Store) PruneEvents(keep int) error {
	_, err := s.db.Exec(
		`DELETE FROM alert_events WHERE id NOT IN (SELECT id FROM alert_events ORDER BY id DESC LIMIT ?)`, keep)
	return err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func mapUnique(err error, msg string) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return fmt.Errorf("%s", msg)
	}
	return err
}