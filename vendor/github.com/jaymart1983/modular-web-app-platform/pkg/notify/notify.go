// Package notify provides in-app user notifications, real-time SSE fan-out, and Web Push subscription storage.
package notify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/jaymart1983/modular-web-app-platform/pkg/auth"
	"github.com/jaymart1983/modular-web-app-platform/pkg/sse"
)

// Notification represents an in-app user notification.
type Notification struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	LinkURL   string     `json:"link_url,omitempty"`
	Level     string     `json:"level"` // info | ok | warn | danger
	ReadAt    *time.Time `json:"read_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// PushSubscription stores a browser Web Push subscription endpoint & keys.
type PushSubscription struct {
	UserID    string `json:"user_id"`
	Endpoint  string `json:"endpoint"`
	P256DH    string `json:"p256dh"`
	Auth      string `json:"auth"`
	UserAgent string `json:"user_agent"`
}

// Service manages notifications and push subscriptions.
type Service struct {
	broker   *sse.Broker
	vapidPub string

	mu     sync.RWMutex
	items  map[string][]*Notification
	pushes map[string][]PushSubscription
}

// NewService constructs a notification service with optional SSE live delivery.
func NewService(broker *sse.Broker, vapidPublicKey string) *Service {
	return &Service{
		broker:   broker,
		vapidPub: vapidPublicKey,
		items:    make(map[string][]*Notification),
		pushes:   make(map[string][]PushSubscription),
	}
}

// Send creates a notification for userID and publishes an SSE event if broker is configured.
func (s *Service) Send(_ context.Context, n Notification) *Notification {
	if n.ID == "" {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		n.ID = hex.EncodeToString(b)
	}
	if n.Level == "" {
		n.Level = "info"
	}
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now().UTC()
	}
	cp := n
	s.mu.Lock()
	s.items[cp.UserID] = append([]*Notification{&cp}, s.items[cp.UserID]...)
	if len(s.items[cp.UserID]) > 100 {
		s.items[cp.UserID] = s.items[cp.UserID][:100]
	}
	s.mu.Unlock()

	if s.broker != nil {
		s.broker.Publish(cp.UserID, sse.Event{Type: "notification", Data: &cp})
	}
	return &cp
}

// List returns recent notifications for userID.
func (s *Service) List(userID string) []*Notification {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.items[userID]
	out := make([]*Notification, len(src))
	copy(out, src)
	return out
}

// MarkAllRead marks all notifications for userID as read.
func (s *Service) MarkAllRead(userID string) {
	now := time.Now().UTC()
	s.mu.Lock()
	for _, n := range s.items[userID] {
		if n.ReadAt == nil {
			n.ReadAt = &now
		}
	}
	s.mu.Unlock()
}

// RegisterRoutes mounts /api/notifications and /api/push/subscribe.
func (s *Service) RegisterRoutes(mux *http.ServeMux, authSvc *auth.Service) {
	mux.Handle("GET /api/notifications", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"notifications":    s.List(u.ID),
			"vapid_public_key": s.vapidPub,
		})
	})))

	mux.Handle("POST /api/notifications/read-all", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		s.MarkAllRead(u.ID)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})))

	mux.Handle("POST /api/push/subscribe", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		var req struct {
			Endpoint string `json:"endpoint"`
			Keys     struct {
				P256DH string `json:"p256dh"`
				Auth   string `json:"auth"`
			} `json:"keys"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil || req.Endpoint == "" {
			http.Error(w, "invalid subscription", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.pushes[u.ID] = append(s.pushes[u.ID], PushSubscription{
			UserID:    u.ID,
			Endpoint:  req.Endpoint,
			P256DH:    req.Keys.P256DH,
			Auth:      req.Keys.Auth,
			UserAgent: r.UserAgent(),
		})
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})))
}
