package report

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Config 单个算力节点的日报配置。
type Config struct {
	Server        string  `json:"server"`         // agent_id（节点标识）
	Enabled       bool    `json:"enabled"`        // 是否每日发送
	SendTime      string  `json:"send_time"`      // 发送时刻（北京时间 HH:MM，24h 制）
	UtilThreshold float64 `json:"util_threshold"` // "运算"判定的 GPU 利用率阈值（%）
	LastSentDate  string  `json:"last_sent_date"` // 最近一次成功发送的日期（北京时间 YYYY-MM-DD，用于当日去重）
	CreatedAt     int64   `json:"created_at"`     // unix 秒
	UpdatedAt     int64   `json:"updated_at"`     // unix 秒
}

// Store 日报配置的 SQLite 存取。
type Store struct {
	db *sql.DB
}

// NewStore 建表（幂等）并返回 Store。
func NewStore(db *sql.DB) (*Store, error) {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS node_reports (
		server         TEXT PRIMARY KEY,
		enabled        INTEGER NOT NULL DEFAULT 0,
		send_time      TEXT NOT NULL DEFAULT '08:00',
		util_threshold REAL NOT NULL DEFAULT 20,
		last_sent_date TEXT NOT NULL DEFAULT '',
		created_at     INTEGER NOT NULL,
		updated_at     INTEGER NOT NULL
	)`)
	if err != nil {
		return nil, fmt.Errorf("report migrate: %w", err)
	}
	return &Store{db: db}, nil
}

var sendTimeRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// normSendTime 校验并规范化发送时刻；非法值回落 08:00。
func normSendTime(s string) string {
	s = strings.TrimSpace(s)
	if !sendTimeRe.MatchString(s) {
		return "08:00"
	}
	return s
}

// normThreshold 校验利用率阈值（0 < x <= 100）；非法值回落 20。
func normThreshold(f float64) float64 {
	if f <= 0 || f > 100 {
		return 20
	}
	return f
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// List 全部配置（按节点名排序，管理界面用）。
func (s *Store) List() ([]Config, error) {
	rows, err := s.db.Query(`SELECT server, enabled, send_time, util_threshold, last_sent_date, created_at, updated_at FROM node_reports ORDER BY server`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Config
	for rows.Next() {
		var c Config
		var enabled int
		if err := rows.Scan(&c.Server, &enabled, &c.SendTime, &c.UtilThreshold, &c.LastSentDate, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.Enabled = enabled == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListEnabled 启用中的配置（引擎 tick 用）。
func (s *Store) ListEnabled() ([]Config, error) {
	rows, err := s.db.Query(`SELECT server, enabled, send_time, util_threshold, last_sent_date, created_at, updated_at FROM node_reports WHERE enabled=1 ORDER BY server`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Config
	for rows.Next() {
		var c Config
		var enabled int
		if err := rows.Scan(&c.Server, &enabled, &c.SendTime, &c.UtilThreshold, &c.LastSentDate, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.Enabled = enabled == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// Get 按节点名取单条配置；不存在返回 (nil, nil)。
func (s *Store) Get(server string) (*Config, error) {
	var c Config
	var enabled int
	err := s.db.QueryRow(`SELECT server, enabled, send_time, util_threshold, last_sent_date, created_at, updated_at FROM node_reports WHERE server=?`, server).
		Scan(&c.Server, &enabled, &c.SendTime, &c.UtilThreshold, &c.LastSentDate, &c.CreatedAt, &c.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.Enabled = enabled == 1
	return &c, nil
}

// Upsert 新建或更新配置（保留 last_sent_date，不碰去重状态）。
func (s *Store) Upsert(cfg Config) error {
	now := time.Now().Unix()
	st, th := normSendTime(cfg.SendTime), normThreshold(cfg.UtilThreshold)
	_, err := s.db.Exec(`INSERT INTO node_reports (server, enabled, send_time, util_threshold, last_sent_date, created_at, updated_at)
		VALUES (?, ?, ?, ?, '', ?, ?)
		ON CONFLICT(server) DO UPDATE SET
			enabled=excluded.enabled,
			send_time=excluded.send_time,
			util_threshold=excluded.util_threshold,
			updated_at=excluded.updated_at`,
		strings.TrimSpace(cfg.Server), b2i(cfg.Enabled), st, th, now, now)
	return err
}

// MarkSent 记录发送成功日期（同一北京时间日内不重复发送）。
func (s *Store) MarkSent(server, date string) error {
	_, err := s.db.Exec(`UPDATE node_reports SET last_sent_date=?, updated_at=? WHERE server=?`, date, time.Now().Unix(), server)
	return err
}

// Delete 移除配置。
func (s *Store) Delete(server string) error {
	_, err := s.db.Exec(`DELETE FROM node_reports WHERE server=?`, server)
	return err
}
