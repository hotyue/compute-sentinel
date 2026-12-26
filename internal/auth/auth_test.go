package auth

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hotyue/compute-sentinel/internal/store"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	db, err := store.OpenDB(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewService(db)
}

func TestBootstrapAdminWithPassword(t *testing.T) {
	svc := newTestService(t)
	gen, err := svc.BootstrapAdmin("admin", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if gen != "" {
		t.Errorf("explicit password should not generate one, got %q", gen)
	}
	u, err := svc.Authenticate("admin", "s3cret")
	if err != nil {
		t.Fatalf("authenticate bootstrapped admin: %v", err)
	}
	if u.Username != "admin" || u.Role != RoleAdmin {
		t.Errorf("user = %+v", u)
	}
}

func TestBootstrapAdminGeneratesPassword(t *testing.T) {
	svc := newTestService(t)
	gen, err := svc.BootstrapAdmin("root", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(gen, "CS-") || len(gen) != 27 { // "CS-" + 24 hex
		t.Errorf("generated password = %q", gen)
	}
	if _, err := svc.Authenticate("root", gen); err != nil {
		t.Fatalf("generated password should work: %v", err)
	}
}

func TestBootstrapAdminNoopWhenUsersExist(t *testing.T) {
	svc := newTestService(t)
	if _, err := svc.BootstrapAdmin("admin", "pw1"); err != nil {
		t.Fatal(err)
	}
	gen, err := svc.BootstrapAdmin("other", "pw2")
	if err != nil || gen != "" {
		t.Errorf("second bootstrap = %q, %v; want empty, nil", gen, err)
	}
	if _, err := svc.Authenticate("other", "pw2"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("second bootstrap must not create user, got %v", err)
	}
	users, _ := svc.ListUsers()
	if len(users) != 1 {
		t.Errorf("want 1 user, got %d", len(users))
	}
}

func TestCreateUserValidation(t *testing.T) {
	svc := newTestService(t)
	cases := []struct {
		name, pw string
		role     Role
		wantErr  string
	}{
		{"", "pw", RoleViewer, "username and password required"},
		{"bob", "", RoleViewer, "username and password required"},
		{"bob", "pw", Role("superuser"), "invalid role"},
		{"bob", "pw", RoleViewer, ""},
		{"bob", "pw", RoleOperator, "already exists"},
	}
	for _, tc := range cases {
		err := svc.CreateUser(tc.name, tc.pw, tc.role)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("CreateUser(%q, %q, %q): unexpected %v", tc.name, tc.pw, tc.role, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("CreateUser(%q, %q, %q): got %v, want error containing %q", tc.name, tc.pw, tc.role, err, tc.wantErr)
		}
	}
	// 全部三个合法角色都应能创建
	for _, r := range []Role{RoleAdmin, RoleOperator, RoleViewer} {
		if err := svc.CreateUser("u_"+string(r), "pw", r); err != nil {
			t.Errorf("role %s: %v", r, err)
		}
	}
}

func TestAuthenticate(t *testing.T) {
	svc := newTestService(t)
	if err := svc.CreateUser("alice", "correct", RoleOperator); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate("alice", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("wrong password: got %v, want ErrInvalidCredentials", err)
	}
	if _, err := svc.Authenticate("nobody", "correct"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("unknown user: got %v, want ErrInvalidCredentials (no enumeration)", err)
	}
	u, err := svc.Authenticate("alice", "correct")
	if err != nil || u.Role != RoleOperator {
		t.Errorf("good login: %+v %v", u, err)
	}
}

func TestAuthenticateDisabled(t *testing.T) {
	svc := newTestService(t)
	if err := svc.CreateUser("dave", "pw", RoleViewer); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Exec(`UPDATE users SET disabled=1 WHERE username='dave'`); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Authenticate("dave", "pw")
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("disabled account: got %v, want disabled error", err)
	}
}

func TestSessionLifecycle(t *testing.T) {
	svc := newTestService(t)
	if err := svc.CreateUser("carol", "pw", RoleViewer); err != nil {
		t.Fatal(err)
	}
	u, _ := svc.Authenticate("carol", "pw")
	token, expiresAt, err := svc.CreateSession(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, "cs_") || len(token) != 67 { // "cs_" + 64 hex
		t.Errorf("token = %q", token)
	}
	if time.Until(expiresAt) < 6*24*time.Hour || time.Until(expiresAt) > 8*24*time.Hour {
		t.Errorf("expiresAt should be ~7 days out, got %v", expiresAt)
	}
	got := svc.SessionUser(token)
	if got == nil || got.Username != "carol" || got.Role != RoleViewer {
		t.Errorf("SessionUser = %+v", got)
	}
	if svc.SessionUser("") != nil {
		t.Error("empty token must be invalid")
	}
	if svc.SessionUser("cs_bogus") != nil {
		t.Error("unknown token must be invalid")
	}
	svc.Logout(token)
	if svc.SessionUser(token) != nil {
		t.Error("logged-out token must be invalid")
	}
	// 库中只应存哈希，不应有明文
	var stored string
	if err := svc.db.QueryRow(`SELECT token_hash FROM sessions`).Scan(&stored); err == nil {
		t.Error("session row should be gone after logout")
	}
}

func TestSessionExpiredAndDisabled(t *testing.T) {
	svc := newTestService(t)
	if err := svc.CreateUser("eve", "pw", RoleViewer); err != nil {
		t.Fatal(err)
	}
	u, _ := svc.Authenticate("eve", "pw")
	// 直接插入一个已过期会话
	if _, err := svc.db.Exec(`INSERT INTO sessions(token_hash, user_id, expires_at) VALUES(?,?,?)`,
		hashToken("cs_expired"), u.ID, time.Now().Add(-time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if svc.SessionUser("cs_expired") != nil {
		t.Error("expired session must be invalid")
	}
	// 有效会话但用户被禁用
	token, _, err := svc.CreateSession(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Exec(`UPDATE users SET disabled=1 WHERE id=?`, u.ID); err != nil {
		t.Fatal(err)
	}
	if svc.SessionUser(token) != nil {
		t.Error("session of disabled user must be invalid")
	}
}

func TestCleanupSessionsKeepsValid(t *testing.T) {
	svc := newTestService(t)
	if err := svc.CreateUser("frank", "pw", RoleViewer); err != nil {
		t.Fatal(err)
	}
	u, _ := svc.Authenticate("frank", "pw")
	token, _, err := svc.CreateSession(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Exec(`INSERT INTO sessions(token_hash, user_id, expires_at) VALUES(?,?,?)`,
		hashToken("cs_old"), u.ID, time.Now().Add(-time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	svc.CleanupSessions()
	if svc.SessionUser(token) == nil {
		t.Error("valid session must survive cleanup")
	}
	var n int
	if err := svc.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("after cleanup want 1 session, got %d", n)
	}
}

func TestAgentTokenLifecycle(t *testing.T) {
	svc := newTestService(t)
	id, token, err := svc.CreateAgentToken("gpu-01")
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 || !strings.HasPrefix(token, "csat_") || len(token) != 53 { // "csat_" + 48 hex
		t.Errorf("token id=%d token=%q", id, token)
	}
	gotID, ok := svc.VerifyAgentToken(token)
	if !ok || gotID != id {
		t.Errorf("VerifyAgentToken = %d, %v", gotID, ok)
	}
	if _, ok := svc.VerifyAgentToken("plain-token"); ok {
		t.Error("token without csat_ prefix must be rejected")
	}
	if _, ok := svc.VerifyAgentToken("csat_unknown"); ok {
		t.Error("unknown token must be rejected")
	}
	// last_seen_at 应被更新
	infos, err := svc.ListAgentTokens()
	if err != nil || len(infos) != 1 {
		t.Fatalf("list: %v %v", infos, err)
	}
	if infos[0].Name != "gpu-01" || infos[0].LastSeenAt == 0 {
		t.Errorf("info = %+v, want last_seen_at set", infos[0])
	}
	// 吊销（置 revoked=1）后校验失败
	if _, err := svc.db.Exec(`UPDATE agent_tokens SET revoked=1 WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.VerifyAgentToken(token); ok {
		t.Error("revoked token must be rejected")
	}
	// 彻底删除后列表为空
	if err := svc.RevokeAgentToken(id); err != nil {
		t.Fatal(err)
	}
	infos, _ = svc.ListAgentTokens()
	if len(infos) != 0 {
		t.Errorf("after revoke want empty list, got %+v", infos)
	}
	if _, ok := svc.VerifyAgentToken(token); ok {
		t.Error("deleted token must be rejected")
	}
}

func TestDeleteUserRemovesSessions(t *testing.T) {
	svc := newTestService(t)
	if err := svc.CreateUser("grace", "pw", RoleViewer); err != nil {
		t.Fatal(err)
	}
	u, _ := svc.Authenticate("grace", "pw")
	token, _, err := svc.CreateSession(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteUser("grace"); err != nil {
		t.Fatal(err)
	}
	if svc.SessionUser(token) != nil {
		t.Error("sessions of deleted user must be gone")
	}
	if _, err := svc.Authenticate("grace", "pw"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("deleted user login: got %v", err)
	}
	if err := svc.DeleteUser("grace"); err == nil {
		t.Error("deleting nonexistent user should error")
	}
}

func TestListUsers(t *testing.T) {
	svc := newTestService(t)
	if _, err := svc.BootstrapAdmin("admin", "pw"); err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateUser("op", "pw", RoleOperator); err != nil {
		t.Fatal(err)
	}
	users, err := svc.ListUsers()
	if err != nil || len(users) != 2 {
		t.Fatalf("list: %v %v", users, err)
	}
	if users[0].Username != "admin" || users[0].Role != "admin" || users[0].Disabled {
		t.Errorf("users[0] = %+v", users[0])
	}
	if _, err := svc.db.Exec(`UPDATE users SET disabled=1 WHERE username='op'`); err != nil {
		t.Fatal(err)
	}
	users, _ = svc.ListUsers()
	if !users[1].Disabled {
		t.Errorf("users[1] should be disabled: %+v", users[1])
	}
}
