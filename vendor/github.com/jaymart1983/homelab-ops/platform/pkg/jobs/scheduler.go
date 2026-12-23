// Package jobs provides a lightweight background job scheduler that supports both
// always-on in-process tickers (Unraid/local) AND external webhook triggers via Bearer secret
// (Cloudflare Workers Cron Triggers, Cloud Scheduler, AWS EventBridge) for scale-to-zero containers.
package jobs

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
)

// Job defines a named periodic task.
type Job struct {
	Name     string
	Interval time.Duration
	Run      func(ctx context.Context) error
}

// Status reports the latest execution state of a registered job.
type Status struct {
	Name       string     `json:"name"`
	Interval   string     `json:"interval"`
	Running    bool       `json:"running"`
	LastRunAt  *time.Time `json:"last_run_at,omitempty"`
	LastError  string     `json:"last_error,omitempty"`
	RunCount   int64      `json:"run_count"`
	ErrorCount int64      `json:"error_count"`
}

// Scheduler runs registered periodic jobs inside the app binary with graceful shutdown.
type Scheduler struct {
	logger     *slog.Logger
	cronSecret string
	mu         sync.RWMutex
	jobs       map[string]*jobEntry
}

type jobEntry struct {
	job    Job
	status Status
	runMu  sync.Mutex
}

// NewScheduler creates a new job scheduler.
func NewScheduler(logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{
		logger: logger,
		jobs:   make(map[string]*jobEntry),
	}
}

// SetCronSecret configures an optional Bearer secret allowing external cloud cron triggers
// (Cloudflare Worker scheduled(), Cloud Scheduler, EventBridge) to invoke POST /api/jobs/{name}/run.
func (s *Scheduler) SetCronSecret(secret string) {
	s.mu.Lock()
	s.cronSecret = strings.TrimSpace(secret)
	s.mu.Unlock()
}

// Register adds a periodic job to the scheduler.
func (s *Scheduler) Register(j Job) {
	if j.Interval <= 0 {
		j.Interval = 5 * time.Minute
	}
	s.mu.Lock()
	s.jobs[j.Name] = &jobEntry{
		job: j,
		status: Status{
			Name:     j.Name,
			Interval: j.Interval.String(),
		},
	}
	s.mu.Unlock()
}

// Start launches all registered jobs in background goroutines until ctx is cancelled.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.RLock()
	entries := make([]*jobEntry, 0, len(s.jobs))
	for _, e := range s.jobs {
		entries = append(entries, e)
	}
	s.mu.RUnlock()

	for _, entry := range entries {
		go func(e *jobEntry) {
			ticker := time.NewTicker(e.job.Interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					s.execute(ctx, e)
				}
			}
		}(entry)
	}
}

// RunNow triggers a registered job immediately.
func (s *Scheduler) RunNow(ctx context.Context, name string) bool {
	s.mu.RLock()
	e, ok := s.jobs[name]
	s.mu.RUnlock()
	if !ok {
		return false
	}
	s.execute(ctx, e)
	return true
}

func (s *Scheduler) execute(ctx context.Context, e *jobEntry) {
	if !e.runMu.TryLock() {
		return // Prevent overlapping runs.
	}
	defer e.runMu.Unlock()

	s.mu.Lock()
	e.status.Running = true
	s.mu.Unlock()

	var runErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				s.logger.Error("job panicked", "job", e.job.Name, "panic", r)
			}
		}()
		runErr = e.job.Run(ctx)
	}()

	now := time.Now().UTC()
	s.mu.Lock()
	e.status.Running = false
	e.status.LastRunAt = &now
	e.status.RunCount++
	if runErr != nil {
		e.status.LastError = runErr.Error()
		e.status.ErrorCount++
		s.logger.Warn("job failed", "job", e.job.Name, "err", runErr)
	} else {
		e.status.LastError = ""
	}
	s.mu.Unlock()
}

// Snapshot returns current status for all jobs.
func (s *Scheduler) Snapshot() []Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Status, 0, len(s.jobs))
	for _, e := range s.jobs {
		out = append(out, e.status)
	}
	return out
}

func (s *Scheduler) matchesCronSecret(r *http.Request) bool {
	s.mu.RLock()
	expected := s.cronSecret
	s.mu.RUnlock()
	if expected == "" {
		return false
	}
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(hdr, "Bearer ") {
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer "))
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

// RegisterRoutes mounts GET /api/jobs (authenticated) and POST /api/jobs/{name}/run
// (authenticated Admin session OR valid Authorization: Bearer <JOB_CRON_SECRET>).
func (s *Scheduler) RegisterRoutes(mux *http.ServeMux, authSvc *auth.Service) {
	mux.Handle("GET /api/jobs", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"jobs": s.Snapshot()})
	})))

	mux.HandleFunc("POST /api/jobs/{name}/run", func(w http.ResponseWriter, r *http.Request) {
		if !s.matchesCronSecret(r) {
			u, err := authSvc.AuthenticateRequest(r)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if u.Role != "admin" {
				http.Error(w, "admin required", http.StatusForbidden)
				return
			}
		}
		name := r.PathValue("name")
		if !s.RunNow(r.Context(), name) {
			http.Error(w, "job not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "job": name})
	})
}
