// Package media provides safe UUID-scoped media storage (local disk OR S3/Cloudflare R2)
// and single-use HMAC upload tickets. User-supplied filenames are NEVER used as storage keys.
package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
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

type prefixedReadCloser struct {
	io.Reader
	io.Closer
}

// detectMediaContentType sniffs real magic bytes for common image, video, and audio
// formats (including WebP, WebM, and MP4 which http.DetectContentType misses) and falls
// back to http.DetectContentType. hintMime is only used to disambiguate audio vs video
// containers (WebM / MP4) after magic-byte verification.
func detectMediaContentType(data []byte, hintMime string) string {
	hint := strings.ToLower(strings.TrimSpace(hintMime))
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	if len(data) >= 8 && bytes.Equal(data[0:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	if len(data) >= 6 && (string(data[0:6]) == "GIF87a" || string(data[0:6]) == "GIF89a") {
		return "image/gif"
	}
	// EBML header (WebM / Matroska)
	if len(data) >= 4 && bytes.Equal(data[0:4], []byte{0x1A, 0x45, 0xDF, 0xA3}) {
		if strings.HasPrefix(hint, "audio/webm") {
			return "audio/webm"
		}
		return "video/webm"
	}
	// ISO Base Media File Format (MP4 / M4A)
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		brand := string(data[8:12])
		if brand == "M4A " || strings.HasPrefix(hint, "audio/") {
			return "audio/mp4"
		}
		return "video/mp4"
	}
	return http.DetectContentType(data)
}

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
	return s.saveWithHint(ctx, userID, r, "")
}

func (s *Store) saveWithHint(ctx context.Context, userID string, r io.Reader, hintMime string) (*Asset, error) {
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
	contentType := detectMediaContentType(data, hintMime)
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
// to fetching the deterministic sharded key (<id[:2]>/<id>) directly from the Backend and sniffs
// the real magic-byte Content-Type from the leading bytes.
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
	if !ok || asset.ContentType == "" || asset.ContentType == "application/octet-stream" {
		head := make([]byte, 512)
		n, readErr := io.ReadFull(rc, head)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			_ = rc.Close()
			return nil, nil, readErr
		}
		sniffed := detectMediaContentType(head[:n], "")
		if !ok {
			asset = &Asset{
				ID:          id,
				StorageKey:  key,
				ContentType: sniffed,
			}
		} else {
			cp := *asset
			cp.ContentType = sniffed
			asset = &cp
		}
		s.mu.Lock()
		s.assets[id] = asset
		s.mu.Unlock()
		rc = prefixedReadCloser{
			Reader: io.MultiReader(bytes.NewReader(head[:n]), rc),
			Closer: rc,
		}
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
		ContentType: detectMediaContentType(head[:n], ""),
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

		var (
			asset *Asset
			err   error
		)
		mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if strings.EqualFold(mediaType, "multipart/form-data") {
			mr, mErr := r.MultipartReader()
			if mErr != nil {
				http.Error(w, "invalid multipart upload", http.StatusBadRequest)
				return
			}
			var found bool
			for {
				part, pErr := mr.NextPart()
				if errors.Is(pErr, io.EOF) {
					break
				}
				if pErr != nil {
					http.Error(w, "invalid multipart part", http.StatusBadRequest)
					return
				}
				if part.FormName() == "file" || part.FileName() != "" {
					hint := part.Header.Get("Content-Type")
					asset, err = s.saveWithHint(r.Context(), userID, part, hint)
					_ = part.Close()
					found = true
					break
				}
				_ = part.Close()
			}
			if !found {
				http.Error(w, "missing multipart file part", http.StatusBadRequest)
				return
			}
		} else {
			asset, err = s.saveWithHint(r.Context(), userID, r.Body, r.Header.Get("Content-Type"))
		}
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
