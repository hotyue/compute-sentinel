// Package api HTTP API：agent 上报（令牌鉴权）+ 用户会话（多用户）+ 管理接口 + 查询代理。
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hotyue/compute-sentinel/internal/alert"
	"github.com/hotyue/compute-sentinel/internal/auth"
	"github.com/hotyue/compute-sentinel/internal/model"
	"github.com/hotyue/compute-sentinel/internal/report"
	"github.com/hotyue/compute-sentinel/internal/store"
)

const (
	sessionCookie  = "cs_session"
	maxIngestBody  = 8 << 20 // 8MB
	sessionMaxAge  = 7 * 24 * 3600
	metricNameRe   = `^[a-zA-Z_:][a-zA-Z0-9_:]*$`
	defaultQueryStep = "15s"
)

var metricRe = regexp.MustCompile(metricNameRe)

// Server API 依赖。
type Server struct {
	VM      *store.VMClient
	Auth    *auth.Service
	Alerts  *alert.Store
	Reports *report.Store
	WebDir  string // 可选：静态前端目录
}

// NewRouter 构建路由。
func NewRouter(s *Server) http.Handler {
	mux := http.NewServeMux()

	// 健康检查（docker healthcheck 用，含 VM 连通性）
	mux.HandleFunc("GET /healthz", s.handleHealth)

	// agent 上报（Bearer 令牌）
	mux.HandleFunc("POST /api/v1/ingest", s.handleIngest)

	// 用户会话
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/v1/auth/me", s.requireSession(s.handleMe))

	// 查询（任意登录用户）
	mux.HandleFunc("GET /api/v1/servers", s.requireSession(s.handleServers))
	mux.HandleFunc("GET /api/v1/servers/{id}/query_range", s.requireSession(s.handleQueryRange))

	// 管理（admin / operator）
	mux.HandleFunc("GET /api/v1/admin/users", s.requireRole(auth.RoleAdmin, s.handleListUsers))
	mux.HandleFunc("POST /api/v1/admin/users", s.requireRole(auth.RoleAdmin, s.handleCreateUser))
	mux.HandleFunc("DELETE /api/v1/admin/users/{name}", s.requireRole(auth.RoleAdmin, s.handleDeleteUser))
	mux.HandleFunc("GET /api/v1/admin/agent-tokens", s.requireRole(auth.RoleOperator, s.handleListAgentTokens))
	mux.HandleFunc("POST /api/v1/admin/agent-tokens", s.requireRole(auth.RoleOperator, s.handleCreateAgentToken))
	mux.HandleFunc("DELETE /api/v1/admin/agent-tokens/{id}", s.requireRole(auth.RoleOperator, s.handleRevokeAgentToken))

	// 告警：规则/事件查看（所有登录用户）；规则/通道管理（operator+）
	mux.HandleFunc("GET /api/v1/alert-rules", s.requireSession(s.handleListAlertRules))
	mux.HandleFunc("GET /api/v1/alert-events", s.requireSession(s.handleListAlertEvents))
	mux.HandleFunc("POST /api/v1/admin/alert-rules", s.requireRole(auth.RoleOperator, s.handleCreateAlertRule))
	mux.HandleFunc("PUT /api/v1/admin/alert-rules/{id}", s.requireRole(auth.RoleOperator, s.handleUpdateAlertRule))
	mux.HandleFunc("DELETE /api/v1/admin/alert-rules/{id}", s.requireRole(auth.RoleOperator, s.handleDeleteAlertRule))
	mux.HandleFunc("GET /api/v1/admin/alert-channels", s.requireRole(auth.RoleOperator, s.handleListAlertChannels))
	mux.HandleFunc("POST /api/v1/admin/alert-channels", s.requireRole(auth.RoleOperator, s.handleCreateAlertChannel))
	mux.HandleFunc("PUT /api/v1/admin/alert-channels/{id}", s.requireRole(auth.RoleOperator, s.handleUpdateAlertChannel))
	mux.HandleFunc("DELETE /api/v1/admin/alert-channels/{id}", s.requireRole(auth.RoleOperator, s.handleDeleteAlertChannel))
	mux.HandleFunc("POST /api/v1/admin/alert-channels/{id}/test", s.requireRole(auth.RoleOperator, s.handleTestAlertChannel))

	// 日报：配置列表（所有登录用户）；配置管理与测试发送（operator+）
	mux.HandleFunc("GET /api/v1/reports", s.requireSession(s.handleListReports))
	mux.HandleFunc("PUT /api/v1/admin/reports/{server}", s.requireRole(auth.RoleOperator, s.handleUpsertReport))
	mux.HandleFunc("DELETE /api/v1/admin/reports/{server}", s.requireRole(auth.RoleOperator, s.handleDeleteReport))
	mux.HandleFunc("POST /api/v1/admin/reports/{server}/test", s.requireRole(auth.RoleOperator, s.handleTestReport))

	// 静态前端（可选）
	if s.WebDir != "" {
		if fi, err := os.Stat(s.WebDir); err == nil && fi.IsDir() {
			mux.Handle("GET /", http.FileServer(http.Dir(s.WebDir)))
		}
	}
	return mux
}

// ---- 中间件 ----

type ctxKey int

const ctxUser ctxKey = 0

func userFromContext(ctx context.Context) *auth.User {
	u, _ := ctx.Value(ctxUser).(*auth.User)
	return u
}

func (s *Server) requireSession(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.Auth.SessionUser(getSessionCookie(r))
		if u == nil {
			writeErr(w, http.StatusUnauthorized, "not logged in")
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
	}
}

func (s *Server) requireRole(min auth.Role, h http.HandlerFunc) http.HandlerFunc {
	return s.requireSession(func(w http.ResponseWriter, r *http.Request) {
		u := userFromContext(r.Context())
		if roleRank(u.Role) < roleRank(min) {
			writeErr(w, http.StatusForbidden, "requires role "+string(min))
			return
		}
		h(w, r)
	})
}

func roleRank(r auth.Role) int {
	switch r {
	case auth.RoleAdmin:
		return 3
	case auth.RoleOperator:
		return 2
	case auth.RoleViewer:
		return 1
	}
	return 0
}

func getSessionCookie(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	return strings.TrimSpace(strings.TrimPrefix(h, "Bearer"))
}

// ---- handlers ----

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if _, err := s.VM.LabelValues(ctx, "server"); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "degraded", "vm": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.Auth.VerifyAgentToken(bearerToken(r)); !ok {
		writeErr(w, http.StatusUnauthorized, "invalid agent token")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxIngestBody)
	var rep model.Report
	if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
		writeErr(w, http.StatusBadRequest, "bad report: "+err.Error())
		return
	}
	if rep.AgentID == "" {
		writeErr(w, http.StatusBadRequest, "agent_id required")
		return
	}
	if rep.TS <= 0 {
		writeErr(w, http.StatusBadRequest, "ts required (unix ms)")
		return
	}
	lines := ReportToLines(&rep)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.VM.Import(ctx, lines); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "points": len(lines)})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad body")
		return
	}
	u, err := s.Auth.Authenticate(req.Username, req.Password)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	token, expires, err := s.Auth.CreateSession(u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "create session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
		MaxAge:   sessionMaxAge,
	})
	writeJSON(w, http.StatusOK, map[string]any{"user": map[string]any{"username": u.Username, "role": string(u.Role)}})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.Auth.Logout(getSessionCookie(r))
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u := userFromContext(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"username": u.Username, "role": string(u.Role)})
}

func (s *Server) handleServers(w http.ResponseWriter, r *http.Request) {
	servers, err := s.VM.LabelValues(r.Context(), "server")
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": servers})
}

func (s *Server) handleQueryRange(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	metric := r.URL.Query().Get("metric")
	if !metricRe.MatchString(metric) {
		writeErr(w, http.StatusBadRequest, "invalid metric name")
		return
	}
	end := r.URL.Query().Get("end")
	start := r.URL.Query().Get("start")
	step := r.URL.Query().Get("step")
	if end == "" {
		end = strconv.FormatInt(time.Now().UnixMilli(), 10)
	}
	if start == "" {
		start = strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)
	}
	if step == "" {
		step = defaultQueryStep
	}
	// rate=1：累计计数器转瞬时速率（字节/秒），5 分钟窗口
	promQL := fmt.Sprintf("%s{server=%q}", metric, id)
	if r.URL.Query().Get("rate") == "1" {
		promQL = fmt.Sprintf("rate(%s{server=%q}[5m])", metric, id)
	}
	body, err := s.VM.QueryRange(r.Context(), promQL, start, end, step)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.Auth.ListUsers()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad body")
		return
	}
	if err := s.Auth.CreateUser(req.Username, req.Password, auth.Role(req.Role)); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if u := userFromContext(r.Context()); u != nil && u.Username == name {
		writeErr(w, http.StatusBadRequest, "cannot delete yourself")
		return
	}
	if err := s.Auth.DeleteUser(name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListAgentTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.Auth.ListAgentTokens()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) handleCreateAgentToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeErr(w, http.StatusBadRequest, "name required")
		return
	}
	id, token, err := s.Auth.CreateAgentToken(strings.TrimSpace(req.Name))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "token": token, "note": "token shown once, store it now"})
}

func (s *Server) handleRevokeAgentToken(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.Auth.RevokeAgentToken(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}