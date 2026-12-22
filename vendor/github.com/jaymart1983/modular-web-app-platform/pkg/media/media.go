// Package media provides safe UUID-scoped filesystem media storage and single-use HMAC upload tickets.
// User-supplied filenames are NEVER used for filesystem paths.
package media

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jaymart1983/modular-web-app-platform/pkg/auth"
	"github.com/jaymart1983/modular-web-app-platform/pkg/config"
	"github.com/jaymart1983/modular-web-app-platform/pkg/security"
)

// Asset describes a stored media object.
type Asset struct {
	ID          string    `json:"id"`
	OwnerUserID string    `json:"owner_user_id"`
	StorageKey  string    `json:"-"`
	ContentType string    `json:"content_type"`
	ByteSize    int64     `json:"byte_size"`
	SHA256      string    `json:"sha256"`
	CreatedAt   time.Time `json:"created_at"`
}

type uploadTicket struct {
	UserID    string
	MaxBytes  int64
	ExpiresAt time.Time
}

// Store safely stores uploaded media under baseDir using server-generated hex IDs.
type Store struct {
	cfg      *config.Config
	baseDir  string
	maxBytes int64

	mu      sync.RWMutex
	assets  map[string]*Asset
	tickets map[string]*uploadTicket
}

// NewStore creates a media store rooted at baseDir.
func NewStore(cfg *config.Config, baseDir string, maxBytes int64) (*Store, error) {
	if maxBytes <= 0 {
		maxBytes = 25 << 20 // 25 MiB default
	}
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, err
	}
	return &Store{
		cfg:      cfg,
		baseDir:  abs,
		maxBytes: maxBytes,
		assets:   make(map[string]*Asset),
		tickets:  make(map[string]*uploadTicket),
	}, nil
}

// MintUploadTicket generates a 5-minute single-use upload ticket stored hashed at rest.
func (s *Store) MintUploadTicket(userID string) (string, error) {
	raw, err := security.RandomToken(s.cfg.TokenPrefix("upl"), 24)
	if err != nil {
		return "", err
	}
	h := security.HashToken(s.cfg.SessionKey, raw)
	s.mu.Lock()
	s.tickets[h] = &uploadTicket{
		UserID:    userID,
		MaxBytes:  s.maxBytes,
		ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
	}
	s.mu.Unlock()
	return raw, nil
}

// Save writes r to a server-generated UUID path inside baseDir and returns Asset metadata.
func (s *Store) Save(userID string, r io.Reader) (*Asset, error) {
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(idBytes)
	subDir := filepath.Join(s.baseDir, id[:2])
	if err := os.MkdirAll(subDir, 0o750); err != nil {
		return nil, err
	}
	dest := filepath.Join(subDir, id)

	f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return nil, err
	}

	limited := io.LimitReader(r, s.maxBytes+1)
	header := make([]byte, 512)
	nHead, readErr := io.ReadFull(limited, header)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		_ = f.Close()
		_ = os.Remove(dest)
		return nil, readErr
	}
	header = header[:nHead]
	contentType := http.DetectContentType(header)

	hasher := sha256.New()
	var total int64
	if nHead > 0 {
		if _, err := f.Write(header); err != nil {
			_ = f.Close()
			_ = os.Remove(dest)
			return nil, err
		}
		hasher.Write(header)
		total += int64(nHead)
	}
	nRest, err := io.Copy(io.MultiWriter(f, hasher), limited)
	_ = f.Close()
	if err != nil {
		_ = os.Remove(dest)
		return nil, err
	}
	total += nRest
	if total > s.maxBytes {
		_ = os.Remove(dest)
		return nil, errors.New("file exceeds max upload size")
	}

	asset := &Asset{
		ID:          id,
		OwnerUserID: userID,
		StorageKey:  filepath.Join(id[:2], id),
		ContentType: contentType,
		ByteSize:    total,
		SHA256:      hex.EncodeToString(hasher.Sum(nil)),
		CreatedAt:   time.Now().UTC(),
	}
	s.mu.Lock()
	s.assets[id] = asset
	s.mu.Unlock()
	return asset, nil
}

// ResolvePath verifies id is a safe 32-hex server ID and returns the full path under baseDir.
func (s *Store) ResolvePath(id string) (*Asset, string, error) {
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, "", errors.New("invalid asset id")
	}
	s.mu.RLock()
	asset, ok := s.assets[id]
	s.mu.RUnlock()
	if !ok {
		return nil, "", os.ErrNotExist
	}
	full := filepath.Join(s.baseDir, asset.StorageKey)
	if !strings.HasPrefix(full, s.baseDir+string(os.PathSeparator)) {
		return nil, "", errors.New("path escape blocked")
	}
	return asset, full, nil
}

// RegisterRoutes mounts ticket minting, ticket-authenticated upload, and authenticated media download.
func (s *Store) RegisterRoutes(mux *http.ServeMux, authSvc *auth.Service) {
	mux.Handle("POST /api/media/ticket", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		tok, err := s.MintUploadTicket(u.ID)
		if err != nil {
			http.Error(w, "ticket error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ticket": tok, "upload_url": "/api/media/upload"})
	})))

	mux.HandleFunc("POST /api/media/upload", func(w http.ResponseWriter, r *http.Request) {
		var userID string
		if raw := strings.TrimSpace(r.Header.Get("X-Upload-Ticket")); raw != "" {
			h := security.HashToken(s.cfg.SessionKey, raw)
			s.mu.Lock()
			tk, ok := s.tickets[h]
			if ok {
				delete(s.tickets, h)
			}
			s.mu.Unlock()
			if !ok || time.Now().After(tk.ExpiresAt) {
				http.Error(w, "invalid or expired upload ticket", http.StatusUnauthorized)
				return
			}
			userID = tk.UserID
		} else {
			u, err := authSvc.AuthenticateRequest(r)
			if err != nil {
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
			userID = u.ID
		}

		asset, err := s.Save(userID, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(asset)
	})

	mux.Handle("GET /api/media/{id}", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asset, full, err := s.ResolvePath(r.PathValue("id"))
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", asset.ContentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeFile(w, r, full)
	})))
}
