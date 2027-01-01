// Package server composes an mwap HTTP server with standard middleware, /healthz,
// embedded SvelteKit 5 static PWA serving with SPA fallback, and graceful shutdown.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os/signal"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

// Options configures the platform HTTP server.
type Options struct {
	Config         *config.Config
	Mux            *http.ServeMux
	WebFS          fs.FS // Compiled SvelteKit static build/ directory (optional)
	Logger         *slog.Logger
	ExtraCSRFExempt []string
}

// NewHandler wraps opts.Mux with /healthz, optional SPA static serving, CSRF, and security headers.
func NewHandler(opts Options) http.Handler {
	mux := opts.Mux
	if mux == nil {
		mux = http.NewServeMux()
	}

	// Mandatory unauthenticated healthcheck with zero PII/secrets.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	if opts.WebFS != nil {
		mux.Handle("/", spaFileServer(opts.WebFS))
	}

	csrfExempt := append([]string{
		"/register",
		"/token",
		"/revoke",
		"/mcp",
		"/auth/sso/handoff",
		"/internal/auth/policy-refresh",
		"/api/ext/pair/complete",
		"/api/media/upload",
		"/webhooks/comms/",
		"/webhooks/mail/",
	}, opts.ExtraCSRFExempt...)
	if opts.Config.DevLogin {
		csrfExempt = append(csrfExempt, "/auth/dev/login")
	}

	var h http.Handler = mux
	h = security.CSRFMiddleware(opts.Config, csrfExempt, h)
	h = security.HeadersMiddleware(opts.Config, h)
	return h
}

// ListenAndServe starts the HTTP server and performs clean shutdown on SIGINT/SIGTERM.
func ListenAndServe(ctx context.Context, opts Options) error {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	srv := &http.Server{
		Addr:              opts.Config.ListenAddr,
		Handler:           NewHandler(opts),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("mwap server listening", "slug", opts.Config.AppSlug, "addr", opts.Config.ListenAddr, "origin", opts.Config.PublicOrigin)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-sigCtx.Done():
		logger.Info("shutting down gracefully")
		shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shCtx)
	}
}

func spaFileServer(webFS fs.FS) http.Handler {
	fileSrv := http.FileServer(http.FS(webFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if clean == "" {
			clean = "index.html"
		}
		if f, err := webFS.Open(clean); err == nil {
			stat, statErr := f.Stat()
			_ = f.Close()
			if statErr == nil && !stat.IsDir() {
				if strings.HasPrefix(clean, "_app/immutable/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else if clean == "sw.js" {
					w.Header().Set("Cache-Control", "no-cache")
					w.Header().Set("Service-Worker-Allowed", "/")
				}
				fileSrv.ServeHTTP(w, r)
				return
			}
		}
		// Never fall back to index.html for API/auth/well-known/webhook paths.
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/auth/") || strings.HasPrefix(r.URL.Path, "/.well-known/") || strings.HasPrefix(r.URL.Path, "/webhooks/") {
			http.NotFound(w, r)
			return
		}
		indexBytes, err := fs.ReadFile(webFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(indexBytes)
	})
}
