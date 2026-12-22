// Package auth 多用户体系：用户（admin/operator/viewer 三角色）、会话（cookie）、
// agent 上报令牌。密码 bcrypt，会话/令牌仅存 SHA-256 哈希。
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Role 用户角色。admin 全权限；operator 可管理 agent 令牌但不可管用户；viewer 只读。
type Role string

const (
	RoleAdmin    Role = "admin"
	RoleOperator Role = "operator"
	RoleViewer   Role = "viewer"
)

// User 登录用户。
type User struct {
	ID       int64
	Username string
	Role     Role
}

// ErrInvalidCredentials 用户名或密码错误。
var ErrInvalidCredentials = errors.New("invalid username or password")

// Service 认证服务。
type Service struct {
	db *sql.DB
}

// NewService 创建认证服务。
func NewService(db *sql.DB) *Service { return &Service{db: db} }

const sessionTTL = 7 * 24 * time.Hour

// BootstrapAdmin 确保至少存在一个 admin：
// users 表为空时用 username/password 创建；password 为空则生成随机密码并返回（调用方打印一次）。
// 已有用户时不做任何事，返回空字符串。
func (s *Service) BootstrapAdmin(username, password string) (string, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return "", fmt.Errorf("count users: %w", err)
	}
	if n > 0 {
		return "", nil
	}
	generated := ""
	if password == "" {
		b := make([]byte, 12)
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		password = "CS-" + hex.EncodeToString(b)
		generated = password
	}
	if _, err := s.createUser(username, password, RoleAdmin); err != nil {
		return "", err
	}
	return generated, nil
}

func (s *Service) createUser(username, password string, role Role) (int64, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO users(username, password_hash, role, created_at) VALUES(?,?,?,?)`,
		username, string(hash), string(role), time.Now().UnixMilli())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, fmt.Errorf("user %q already exists", username)
		}
		return 0, err
	}
	return res.LastInsertId()
}

// CreateUser 管理员创建用户。
func (s *Service) CreateUser(username, password string, role Role) error {
	if username == "" || password == "" {
		return errors.New("username and password required")
	}
	if role != RoleAdmin && role != RoleOperator && role != RoleViewer {
		return fmt.Errorf("invalid role %q", role)
	}
	_, err := s.createUser(username, password, role)
	return err
}

// Authenticate 校验用户名密码，成功返回用户。
func (s *Service) Authenticate(username, password string) (*User, error) {
	var id int64
	var hash string
	var roleStr string
	var disabled int
	err := s.db.QueryRow(`SELECT id, password_hash, role, disabled FROM users WHERE username=?`, username).
		Scan(&id, &hash, &roleStr, &disabled)
	if err == sql.ErrNoRows {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if disabled != 0 {
		return nil, errors.New("account disabled")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return nil, ErrInvalidCredentials
	}
	return &User{ID: id, Username: username, Role: Role(roleStr)}, nil
}

// CreateSession 为用户签发会话 token（明文只返回一次，库中存哈希）。
func (s *Service) CreateSession(userID int64) (token string, expiresAt time.Time, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	token = "cs_" + hex.EncodeToString(b)
	expiresAt = time.Now().Add(sessionTTL)
	_, err = s.db.Exec(`INSERT INTO sessions(token_hash, user_id, expires_at) VALUES(?,?,?)`,
		hashToken(token), userID, expiresAt.UnixMilli())
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expiresAt, nil
}

// SessionUser 校验会话 token，返回用户；无效/过期返回 nil。
func (s *Service) SessionUser(token string) *User {
	if token == "" {
		return nil
	}
	var id int64
	var username string
	var roleStr string
	var disabled int
	var expiresAt int64
	err := s.db.QueryRow(`
		SELECT s.user_id, u.username, u.role, u.disabled, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash=?`, hashToken(token)).
		Scan(&id, &username, &roleStr, &disabled, &expiresAt)
	if err != nil {
		return nil
	}
	if disabled != 0 || expiresAt < time.Now().UnixMilli() {
		return nil
	}
	return &User{ID: id, Username: username, Role: Role(roleStr)}
}

// Logout 删除会话。
func (s *Service) Logout(token string) {
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, hashToken(token))
}

// CleanupSessions 清理过期会话（server 定时调用）。
func (s *Service) CleanupSessions() {
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, time.Now().UnixMilli())
}

// CreateAgentToken 签发 agent 上报令牌，明文只返回一次。格式 csat_<48hex>。
func (s *Service) CreateAgentToken(name string) (int64, string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return 0, "", err
	}
	token := "csat_" + hex.EncodeToString(b)
	res, err := s.db.Exec(`INSERT INTO agent_tokens(name, token_hash, created_at) VALUES(?,?,?)`,
		name, hashToken(token), time.Now().UnixMilli())
	if err != nil {
		return 0, "", err
	}
	id, _ := res.LastInsertId()
	return id, token, nil
}

// VerifyAgentToken 校验 agent 令牌，返回令牌 ID；无效/已吊销返回 false。
// 顺带更新 last_seen_at（best-effort）。
func (s *Service) VerifyAgentToken(token string) (int64, bool) {
	if !strings.HasPrefix(token, "csat_") {
		return 0, false
	}
	var id int64
	var revoked int
	err := s.db.QueryRow(`SELECT id, revoked FROM agent_tokens WHERE token_hash=?`, hashToken(token)).
		Scan(&id, &revoked)
	if err != nil || revoked != 0 {
		return 0, false
	}
	_, _ = s.db.Exec(`UPDATE agent_tokens SET last_seen_at=? WHERE id=?`, time.Now().UnixMilli(), id)
	return id, true
}

// AgentTokenInfo agent 令牌信息（不含哈希）。
type AgentTokenInfo struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt int64  `json:"last_seen_at"`
	Revoked    bool   `json:"revoked"`
}

// ListAgentTokens 列出全部 agent 令牌。
func (s *Service) ListAgentTokens() ([]AgentTokenInfo, error) {
	rows, err := s.db.Query(`SELECT id, name, created_at, last_seen_at, revoked FROM agent_tokens ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentTokenInfo
	for rows.Next() {
		var t AgentTokenInfo
		var revoked int
		if err := rows.Scan(&t.ID, &t.Name, &t.CreatedAt, &t.LastSeenAt, &revoked); err != nil {
			return nil, err
		}
		t.Revoked = revoked != 0
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeAgentToken 删除令牌（彻底移除记录，不再保留吊销状态）。
func (s *Service) RevokeAgentToken(id int64) error {
	_, err := s.db.Exec(`DELETE FROM agent_tokens WHERE id=?`, id)
	return err
}

// UserInfo 用户信息（不含哈希）。
type UserInfo struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	CreatedAt int64  `json:"created_at"`
	Disabled  bool   `json:"disabled"`
}

// ListUsers 列出全部用户。
func (s *Service) ListUsers() ([]UserInfo, error) {
	rows, err := s.db.Query(`SELECT id, username, role, created_at, disabled FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserInfo
	for rows.Next() {
		var u UserInfo
		var disabled int
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.CreatedAt, &disabled); err != nil {
			return nil, err
		}
		u.Disabled = disabled != 0
		out = append(out, u)
	}
	return out, rows.Err()
}

// DeleteUser 删除用户（及其会话）。
func (s *Service) DeleteUser(username string) error {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM users WHERE username=?`, username).Scan(&id)
	if err == sql.ErrNoRows {
		return fmt.Errorf("user %q not found", username)
	}
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM sessions WHERE user_id=?`, id)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM users WHERE id=?`, id)
	return err
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}