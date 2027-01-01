// Command budget runs the Budget Management single-binary server built on homelab-ops/platform.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jaymart1983/budget/internal/domain"
	webassets "github.com/jaymart1983/budget/web"
	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/comms"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/db"
	"github.com/jaymart1983/homelab-ops/platform/pkg/jobs"
	"github.com/jaymart1983/homelab-ops/platform/pkg/mcp"
	"github.com/jaymart1983/homelab-ops/platform/pkg/media"
	"github.com/jaymart1983/homelab-ops/platform/pkg/notify"
	"github.com/jaymart1983/homelab-ops/platform/pkg/server"
	"github.com/jaymart1983/homelab-ops/platform/pkg/sse"
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "probe local /healthz endpoint and exit 0 if healthy")
	flag.Parse()
	if *healthcheck {
		addr := strings.TrimSpace(os.Getenv("APP_LISTEN_ADDR"))
		if addr == "" {
			addr = ":8080"
		}
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get("http://" + addr + "/healthz")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	// Default APP_SLUG / APP_NAME if not explicitly set.
	if strings.TrimSpace(os.Getenv("APP_SLUG")) == "" {
		_ = os.Setenv("APP_SLUG", "budget")
	}
	if strings.TrimSpace(os.Getenv("APP_NAME")) == "" {
		_ = os.Setenv("APP_NAME", "Budget")
	}

	cfg, err := config.LoadFromEnv()
	if err != nil {
		logger.Error("invalid configuration (fail-closed)", "err", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("database connection failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	roDSN := strings.TrimSpace(cfg.DatabaseReadonlyURL)
	var roPool = pool
	if roDSN != "" && roDSN != cfg.DatabaseURL {
		rp, err := db.Open(ctx, roDSN)
		if err != nil {
			logger.Warn("readonly database pool failed; falling back to app pool", "err", err)
		} else {
			roPool = rp
			defer rp.Close()
		}
	}

	authStore := auth.NewPostgresStore(pool)
	authSvc := auth.NewService(cfg, authStore, nil)
	defer authSvc.Close()

	mcpStore := mcp.NewPostgresStore(pool)
	mcpSrv := mcp.NewServer(cfg, mcpStore, authSvc, authStore)

	broker := sse.NewBroker()
	notifSvc := notify.NewService(broker, cfg.VAPIDPublicKey)
	commsSvc := comms.NewService(cfg, logger)
	scheduler := jobs.NewScheduler(logger)

	mediaStore, err := media.NewStore(cfg, cfg.MediaDir, 25<<20)
	if err != nil {
		logger.Warn("media store init failed", "dir", cfg.MediaDir, "err", err)
	}

	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)
	broker.RegisterRoutes(mux, authSvc)
	notifSvc.RegisterRoutes(mux, authSvc)
	scheduler.RegisterRoutes(mux, authSvc)
	if mediaStore != nil {
		mediaStore.RegisterRoutes(mux, authSvc)
	}

	// Register Budget domain APIs, MCP tools + ui:// apps, and periodic background jobs.
	dom := domain.New(domain.Deps{
		Cfg:        cfg,
		DB:         pool,
		RODB:       roPool,
		Auth:       authSvc,
		MCP:        mcpSrv,
		SSE:        broker,
		Comms:      commsSvc,
		Jobs:       scheduler,
		Media:      mediaStore,
		Logger:     logger,
		SecretKey:  resolveSecretKey(cfg),
		UploadsDir: resolveUploadsDir(cfg),
	})
	dom.RegisterRoutes(mux)
	dom.RegisterMCP()
	dom.RegisterJobs()

	// Start in-process background jobs with graceful shutdown.
	scheduler.Start(ctx)
	dom.StartStartupTasks(ctx)

	webFS, err := webassets.DistFS()
	if err != nil {
		logger.Warn("embedded web assets unavailable", "err", err)
	}

	handler := plaidCSPMiddleware(server.NewHandler(server.Options{
		Config:          cfg,
		Mux:             mux,
		WebFS:           webFS,
		Logger:          logger,
		ExtraCSRFExempt: []string{"/webhooks/plaid"},
	}))

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("budget server listening", "slug", cfg.AppSlug, "addr", cfg.ListenAddr, "origin", cfg.PublicOrigin)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("server exited with error", "err", err)
			os.Exit(1)
		}
	case <-sigCtx.Done():
		logger.Info("shutting down gracefully")
		shCtx, shCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shCancel()
		if err := srv.Shutdown(shCtx); err != nil {
			logger.Error("server shutdown error", "err", err)
		}
	}
	// Allow goroutines brief drain window.
	cancel()
	time.Sleep(100 * time.Millisecond)
}

// plaidCSPMiddleware extends script-src, connect-src, and frame-src on the CSP header
// so embedded Plaid Link (https://cdn.plaid.com & https://*.plaid.com) works seamlessly.
func plaidCSPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &cspExtendingWriter{ResponseWriter: w}
		next.ServeHTTP(rw, r)
	})
}

type cspExtendingWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *cspExtendingWriter) extendCSP() {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	csp := w.Header().Get("Content-Security-Policy")
	if csp == "" || strings.Contains(csp, "cdn.plaid.com") {
		return
	}
	parts := strings.Split(csp, ";")
	for i, p := range parts {
		trimmed := strings.TrimSpace(p)
		switch {
		case strings.HasPrefix(trimmed, "script-src "):
			parts[i] = " " + trimmed + " https://cdn.plaid.com"
		case strings.HasPrefix(trimmed, "connect-src "):
			parts[i] = " " + trimmed + " https://cdn.plaid.com https://*.plaid.com"
		case strings.HasPrefix(trimmed, "frame-src "):
			parts[i] = " " + trimmed + " https://cdn.plaid.com https://*.plaid.com"
		}
	}
	w.Header().Set("Content-Security-Policy", strings.TrimSpace(strings.Join(parts, ";")))
}

func (w *cspExtendingWriter) WriteHeader(code int) {
	w.extendCSP()
	w.ResponseWriter.WriteHeader(code)
}

func (w *cspExtendingWriter) Write(b []byte) (int, error) {
	w.extendCSP()
	return w.ResponseWriter.Write(b)
}

func (w *cspExtendingWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		w.extendCSP()
		f.Flush()
	}
}

func resolveSecretKey(cfg *config.Config) string {
	if v := strings.TrimSpace(os.Getenv("APP_SECRET_STORE_KEY")); v != "" {
		return v
	}
	return string(cfg.SessionKey)
}

func resolveUploadsDir(cfg *config.Config) string {
	if v := strings.TrimSpace(os.Getenv("BUDGET_UPLOADS_DIR")); v != "" {
		return v
	}
	if cfg.MediaDir != "" {
		return cfg.MediaDir + "/uploads"
	}
	return "/data/uploads"
}
