// Package sse provides a lightweight per-user Server-Sent Events broker designed to pair
// with a single-connection cross-tab BroadcastChannel client on the frontend.
package sse

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/jaymart1983/modular-web-app-platform/pkg/auth"
)

// Event represents a typed server-sent event payload.
type Event struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

// Broker fans out real-time events to subscribed user streams.
type Broker struct {
	mu      sync.RWMutex
	clients map[string]map[chan []byte]struct{}
}

// NewBroker constructs an empty SSE broker.
func NewBroker() *Broker {
	return &Broker{
		clients: make(map[string]map[chan []byte]struct{}),
	}
}

// Subscribe registers a buffered channel for userID and returns the channel and an unsubscribe func.
func (b *Broker) Subscribe(userID string) (<-chan []byte, func()) {
	ch := make(chan []byte, 32)
	b.mu.Lock()
	if b.clients[userID] == nil {
		b.clients[userID] = make(map[chan []byte]struct{})
	}
	b.clients[userID][ch] = struct{}{}
	b.mu.Unlock()

	return ch, func() {
		b.mu.Lock()
		if subs := b.clients[userID]; subs != nil {
			delete(subs, ch)
			if len(subs) == 0 {
				delete(b.clients, userID)
			}
		}
		b.mu.Unlock()
		close(ch)
	}
}

// Publish sends an event to all active connections for userID without blocking slow consumers.
func (b *Broker) Publish(userID string, evt Event) {
	payload, err := json.Marshal(evt)
	if err != nil {
		return
	}
	b.mu.RLock()
	subs := b.clients[userID]
	for ch := range subs {
		select {
		case ch <- payload:
		default:
			// Drop if client buffer is full to keep broker non-blocking.
		}
	}
	b.mu.RUnlock()
}

// Broadcast sends an event to all connected users.
func (b *Broker) Broadcast(evt Event) {
	payload, err := json.Marshal(evt)
	if err != nil {
		return
	}
	b.mu.RLock()
	for _, subs := range b.clients {
		for ch := range subs {
			select {
			case ch <- payload:
			default:
			}
		}
	}
	b.mu.RUnlock()
}

// RegisterRoutes mounts GET /api/events/stream protected by authSvc.
func (b *Broker) RegisterRoutes(mux *http.ServeMux, authSvc *auth.Service) {
	mux.Handle("GET /api/events/stream", authSvc.RequireAuth(http.HandlerFunc(b.HandleStream)))
}

// HandleStream streams SSE frames with proxy-safe headers and 25s heartbeats.
func (b *Broker) HandleStream(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := b.Subscribe(user.ID)
	defer unsub()

	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"user_id\":%q}\n\n", user.ID)
	flusher.Flush()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg, open := <-ch:
			if !open {
				return
			}
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
			flusher.Flush()
		case <-ticker.C:
			_, _ = fmt.Fprint(w, ": heartbeat\n\n")
			flusher.Flush()
		}
	}
}
