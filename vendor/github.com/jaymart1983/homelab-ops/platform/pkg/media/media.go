// Package media provides safe UUID-scoped media storage (local disk OR S3/Cloudflare R2)
// and single-use HMAC upload tickets. User-supplied filenames are NEVER used as storage keys.
package media

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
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

// Store safely stores uploaded media using server-generated hex IDs over any Backend.
type Store struct {
	cfg      *config.Config
	backend  Backend
	maxBytes int64

	mu      sync.RWMutex
	assets  map[string]*Asset
	tickets map[string]*uploadTicket
}

// NewStore creates a media store rooted at local filesystem baseDir (backward-compatible helper).
func NewStore(cfg *config.Config, baseDir string, maxBytes int64) (*Store, error) {
	b, err := NewLocalBackend(baseDir)
	if err != nil {
		return nil, err
	}
	return NewStoreWithBackend(cfg, b, maxBytes), nil
}

// NewStoreFromConfig automatically selects S3/R2 (MEDIA_BACKEND=s3) or local disk (MEDIA_BACKEND=local).
func NewStoreFromConfig(cfg *config.Config, maxBytes int64) (*Store, error) {
	if cfg.MediaBackend == "s3" {
		b, err := NewS3Backend(S3Config{
			Endpoint:        cfg.S3Endpoint,
			Region:          cfg.S3Region,
			Bucket:          cfg.S3Bucket,
			AccessKeyID:     cfg.S3AccessKeyID,
			SecretAccessKey: cfg.S3SecretAccessKey,
			PathStyle:       cfg.S3PathStyle,
		})
		if err != nil {
			return nil, err
		}
		return NewStoreWithBackend(cfg, b, maxBytes), nil
	}
	return NewStore(cfg, cfg.MediaDir, maxBytes)
}

// NewStoreWithBackend creates a Store backed by any Backend implementation.
func NewStoreWithBackend(cfg *config.Config, backend Backend, maxBytes int64) *Store {
	if maxBytes <= 0 {
		maxBytes = 25 << 20 // 25 MiB default
	}
	return &Store{
		cfg:      cfg,
		backend:  backend,
		maxBytes: maxBytes,
		assets:   make(map[string]*Asset),
		tickets:  make(map[string]*uploadTicket),
	}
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

// Save stores r under a server-generated UUID key on the configured Backend.
func (s *Store) Save(userID string, r io.Reader) (*Asset, error) {
	return s.SaveContext(context.Background(), userID, r)
}

// SaveContext stores r under a server-generated UUID key using ctx.
func (s *Store) SaveContext(ctx context.Context, userID string, r io.Reader) (*Asset, error) {
	data, err := io.ReadAll(io.LimitReader(r, s.maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > s.maxBytes {
		return nil, errors.New("file exceeds max upload size")
	}

	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(idBytes)
	key := path.Join(id[:2], id)
	contentType := http.DetectContentType(data)
	sum := sha256.Sum256(data)

	if err := s.backend.Put(ctx, key, contentType, data); err != nil {
		return nil, err
	}

	asset := &Asset{
		ID:          id,
		OwnerUserID: userID,
		StorageKey:  key,
		ContentType: contentType,
		ByteSize:    int64(len(data)),
		SHA256:      hex.EncodeToString(sum[:]),
		CreatedAt:   time.Now().UTC(),
	}
	s.mu.Lock()
	s.assets[id] = asset
	s.mu.Unlock()
	return asset, nil
}

// Open validates id is a 32-hex server ID and opens a stream from the configured Backend.
// If the asset is not in the in-memory index (for example after a container restart), it falls back
// to fetching the deterministic sharded key (<id[:2]>/<id>) directly from the Backend.
func (s *Store) Open(ctx context.Context, id string) (*Asset, io.ReadCloser, error) {
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, nil, errors.New("invalid asset id")
	}
	s.mu.RLock()
	asset, ok := s.assets[id]
	s.mu.RUnlock()
	key := path.Join(id[:2], id)
	if ok {
		key = asset.StorageKey
	}
	rc, err := s.backend.Get(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		asset = &Asset{
			ID:          id,
			StorageKey:  key,
			ContentType: "application/octet-stream",
		}
		s.mu.Lock()
		s.assets[id] = asset
		s.mu.Unlock()
	}
	return asset, rc, nil
}

// ResolvePath verifies id is a safe 32-hex server ID and returns the local filesystem path
// when the store uses LocalBackend (useful for local ffmpeg/video processing).
func (s *Store) ResolvePath(id string) (*Asset, string, error) {
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, "", errors.New("invalid asset id")
	}
	lb, ok := s.backend.(*LocalBackend)
	if !ok {
		return nil, "", errors.New("ResolvePath requires LocalBackend; use Open or ReadAsset for S3/R2")
	}
	rel := path.Join(id[:2], id)
	full, err := lb.safePath(rel)
	if err != nil {
		return nil, "", err
	}
	s.mu.RLock()
	asset, exists := s.assets[id]
	s.mu.RUnlock()
	if exists {
		return asset, full, nil
	}
	fi, err := os.Stat(full)
	if err != nil || fi.IsDir() {
		return nil, "", os.ErrNotExist
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, "", err
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	_ = f.Close()
	recovered := &Asset{
		ID:          id,
		StorageKey:  rel,
		ContentType: http.DetectContentType(head[:n]),
		ByteSize:    fi.Size(),
		CreatedAt:   fi.ModTime().UTC(),
	}
	s.mu.Lock()
	s.assets[id] = recovered
	s.mu.Unlock()
	return recovered, full, nil
}

// ReadAsset reads up to maxBytes of a stored asset from any Backend (Local or S3/R2).
func (s *Store) ReadAsset(id string, maxBytes int64) (*Asset, []byte, error) {
	asset, rc, err := s.Open(context.Background(), id)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rc.Close() }()
	if maxBytes <= 0 {
		maxBytes = 20 << 20
	}
	data, err := io.ReadAll(io.LimitReader(rc, maxBytes))
	if err != nil {
		return nil, nil, err
	}
	if asset.ContentType == "" || asset.ContentType == "application/octet-stream" {
		asset.ContentType = http.DetectContentType(data)
	}
	asset.ByteSize = int64(len(data))
	return asset, data, nil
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

		asset, err := s.SaveContext(r.Context(), userID, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(asset)
	})

	mux.Handle("GET /api/media/{id}", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asset, rc, err := s.Open(r.Context(), r.PathValue("id"))
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		defer rc.Close()
		w.Header().Set("Content-Type", asset.ContentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.Copy(w, rc)
	})))
}
