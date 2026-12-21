// compute-sentinel server：集中监控平台服务端。
// 接收 agent 上报写入 VictoriaMetrics；多用户 API（会话 cookie + RBAC）；
// 用户/会话/令牌元数据存 SQLite。Docker 部署见 deploy/。
package main

import (
	"context"
	"flag"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/hotyue/compute-sentinel/internal/alert"
	"github.com/hotyue/compute-sentinel/internal/api"
	"github.com/hotyue/compute-sentinel/internal/auth"
	"github.com/hotyue/compute-sentinel/internal/report"
	"github.com/hotyue/compute-sentinel/internal/store"
)

var version = "dev" // ldflags 注入

func main() {
	var showVersion = flag.Bool("version", false, "打印版本后退出")
	flag.Parse()
	if *showVersion {
		println("compute-sentinel server", version)
		return
	}

	listen := envOr("CS_LISTEN", ":8080")
	vmURL := envOr("CS_VM_URL", "http://localhost:8428")
	dataDir := envOr("CS_DATA_DIR", "./data")
	webDir := envOr("CS_WEB_DIR", "./web/dist")
	adminUser := envOr("CS_ADMIN_USER", "admin")
	adminPass := os.Getenv("CS_ADMIN_PASSWORD")

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		log.Fatalf("mkdir data dir: %v", err)
	}
	db, err := store.OpenDB(filepath.Join(dataDir, "cs.db"))
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer db.Close()

	authSvc := auth.NewService(db)
	generated, err := authSvc.BootstrapAdmin(adminUser, adminPass)
	if err != nil {
		log.Fatalf("bootstrap admin: %v", err)
	}
	if generated != "" {
		log.Printf("BOOTSTRAP: admin user %q created with generated password: %s", adminUser, generated)
		log.Printf("BOOTSTRAP: log in once and change the password, or set CS_ADMIN_PASSWORD next time")
	}

	vm := store.NewVMClient(vmURL)

	// M3 告警引擎：规则/通道存 SQLite，周期评估 PromQL → 事件 + 通知
	alertStore, err := alert.NewStore(db)
	if err != nil {
		log.Fatalf("alert store: %v", err)
	}
	reportStore, err := report.NewStore(db)
	if err != nil {
		log.Fatalf("report store: %v", err)
	}
	alertInterval, err := time.ParseDuration(envOr("CS_ALERT_INTERVAL", "30s"))
	if err != nil {
		log.Fatalf("invalid CS_ALERT_INTERVAL: %v", err)
	}
	alertEngine := alert.NewEngine(alertStore, vm, alertInterval, slog.Default())

	// 日报引擎：每天定时把各启用节点昨天的算力日报发到 Telegram（北京时间口径）
	reportInterval, err := time.ParseDuration(envOr("CS_REPORT_INTERVAL", "30s"))
	if err != nil {
		log.Fatalf("invalid CS_REPORT_INTERVAL: %v", err)
	}
	reportEngine := report.NewEngine(reportStore, vm, alertStore, reportInterval, slog.Default())

	srv := &api.Server{VM: vm, Auth: authSvc, Alerts: alertStore, Reports: reportStore, WebDir: webDir}
	httpServer := &http.Server{
		Addr:              listen,
		Handler:           api.NewRouter(srv),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// 定期清理过期会话（随进程退出）
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for range t.C {
			authSvc.CleanupSessions()
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go alertEngine.Run(ctx)
	go reportEngine.Run(ctx)
	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shCtx)
	}()

	log.Printf("compute-sentinel server %s | listen=%s vm=%s data=%s", version, listen, vmURL, dataDir)
	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
	log.Println("server stopped")
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}