package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/hotyue/compute-sentinel/internal/alert"
	"github.com/hotyue/compute-sentinel/internal/report"
)

// handleListReports GET /api/v1/reports —— 日报配置列表 + 已知节点名（VM label values）。
func (s *Server) handleListReports(w http.ResponseWriter, r *http.Request) {
	cfgs, err := s.Reports.List()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	servers := []string{}
	if vals, err := s.VM.LabelValues(r.Context(), "server"); err == nil {
		servers = vals
	}
	writeJSON(w, http.StatusOK, map[string]any{"reports": cfgs, "servers": servers})
}

// handleUpsertReport PUT /api/v1/admin/reports/{server} —— 新建/更新节点日报配置。
// 全量提交 enabled/send_time/util_threshold；last_sent_date 不受影响。
func (s *Server) handleUpsertReport(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("server")
	if server == "" {
		writeErr(w, http.StatusBadRequest, "server required")
		return
	}
	var cfg report.Config
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&cfg); err != nil {
		writeErr(w, http.StatusBadRequest, "bad body")
		return
	}
	cfg.Server = server
	if err := s.Reports.Upsert(cfg); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	got, _ := s.Reports.Get(server)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "config": got})
}

// handleDeleteReport DELETE /api/v1/admin/reports/{server} —— 移除节点日报配置。
func (s *Server) handleDeleteReport(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("server")
	if server == "" {
		writeErr(w, http.StatusBadRequest, "server required")
		return
	}
	if err := s.Reports.Delete(server); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTestReport POST /api/v1/admin/reports/{server}/test —— 立即生成"昨天"的
// 日报并通过 Telegram 通道发送一次（测试用，不影响定时去重状态）。
func (s *Server) handleTestReport(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("server")
	cfg, err := s.Reports.Get(server)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cfg == nil {
		writeErr(w, http.StatusNotFound, "no report config for server")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	day := time.Now().In(report.CST).AddDate(0, 0, -1)
	rep, err := report.BuildReport(ctx, s.VM, *cfg, day)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "build report: "+err.Error())
		return
	}
	if !rep.HasData() {
		writeErr(w, http.StatusUnprocessableEntity, "no data for "+rep.Date+" (node offline?)")
		return
	}
	ch, err := telegramChannel(s.Alerts)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	sender, err := alert.NewSender(*ch)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	msg := alert.Message{
		Title: fmt.Sprintf("📊 %s 算力日报 %s（测试）", cfg.Server, rep.Date),
		Body:  report.Render(rep),
		Pre:   true,
	}
	if err := sender.Send(ctx, msg); err != nil {
		writeErr(w, http.StatusBadGateway, "telegram: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "report": rep})
}

// telegramChannel 取第一个启用的 Telegram 通道。
func telegramChannel(store *alert.Store) (*alert.Channel, error) {
	chs, err := store.ListEnabledChannels()
	if err != nil {
		return nil, err
	}
	for i := range chs {
		if chs[i].Type == alert.ChannelTelegram {
			return &chs[i], nil
		}
	}
	return nil, fmt.Errorf("no enabled telegram channel")
}
