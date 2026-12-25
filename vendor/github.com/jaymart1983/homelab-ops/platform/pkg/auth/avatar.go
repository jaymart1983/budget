package auth

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxAvatarBytes = 1 << 20 // 1 MiB hard cap

// detectAllowedAvatarMIME validates magic bytes via http.DetectContentType (plus explicit
// RIFF/WEBP check) and accepts ONLY real image/webp, image/jpeg, or image/png images.
func detectAllowedAvatarMIME(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp", true
	}
	ct := http.DetectContentType(data)
	switch ct {
	case "image/webp", "image/jpeg", "image/png":
		return ct, true
	default:
		// Guard against false positives on tiny truncated inputs by double-checking headers.
		if len(data) >= 8 && bytes.Equal(data[0:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
			return "image/png", true
		}
		if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
			return "image/jpeg", true
		}
		return ct, false
	}
}

// HandleUploadAvatar serves POST /api/me/avatar for the authenticated user.
// Accepts either multipart/form-data (field "file") or raw image body, hard-capped at 1 MiB,
// validating real magic bytes (image/webp, image/jpeg, image/png only).
func (s *Service) HandleUploadAvatar(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, _ := UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication_required"})
		return
	}

	var (
		data []byte
		err  error
	)
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if strings.EqualFold(mediaType, "multipart/form-data") {
		mr, mErr := r.MultipartReader()
		if mErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_multipart"})
			return
		}
		found := false
		for {
			part, pErr := mr.NextPart()
			if errors.Is(pErr, io.EOF) {
				break
			}
			if pErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_multipart"})
				return
			}
			if part.FormName() == "file" || part.FileName() != "" {
				data, err = io.ReadAll(io.LimitReader(part, maxAvatarBytes+1))
				_ = part.Close()
				found = true
				break
			}
			_ = part.Close()
		}
		if !found {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_file"})
			return
		}
	} else {
		data, err = io.ReadAll(io.LimitReader(r.Body, maxAvatarBytes+1))
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "read_failed"})
		return
	}
	if len(data) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "empty_avatar"})
		return
	}
	if len(data) > maxAvatarBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"error":     "avatar_too_large",
			"max_bytes": maxAvatarBytes,
		})
		return
	}

	detectedMIME, ok := detectAllowedAvatarMIME(data)
	if !ok {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{
			"error":    "unsupported_media_type",
			"detected": detectedMIME,
			"allowed":  []string{"image/webp", "image/jpeg", "image/png"},
		})
		return
	}

	now := time.Now().UTC()
	updated := *u
	updated.AvatarData = data
	updated.AvatarMime = detectedMIME
	updated.AvatarUpdatedAt = &now

	saved, err := s.store.UpsertUser(r.Context(), &updated)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "avatar_save_failed"})
		return
	}
	_ = s.store.RecordAudit(r.Context(), "auth.avatar.updated", saved.ID, "", map[string]any{
		"mime":  detectedMIME,
		"bytes": len(data),
	})

	filtered := filterUserProfile(saved, s.cfg.ProfileFields)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"avatar_url": filtered.AvatarURL,
		"user":       filtered,
	})
}

// HandleDeleteAvatar serves DELETE /api/me/avatar, clearing any custom uploaded avatar
// so the user falls back to their Google OIDC avatar_url (or initials).
func (s *Service) HandleDeleteAvatar(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, _ := UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication_required"})
		return
	}

	updated := *u
	updated.AvatarData = nil
	updated.AvatarMime = ""
	updated.AvatarUpdatedAt = nil

	saved, err := s.store.UpsertUser(r.Context(), &updated)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "avatar_delete_failed"})
		return
	}
	_ = s.store.RecordAudit(r.Context(), "auth.avatar.deleted", saved.ID, "", nil)

	filtered := filterUserProfile(saved, s.cfg.ProfileFields)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"avatar_url": filtered.AvatarURL,
		"user":       filtered,
	})
}

// HandleGetUserAvatar serves GET /api/users/{id}/avatar for authenticated callers.
func (s *Service) HandleGetUserAvatar(w http.ResponseWriter, r *http.Request) {
	targetID := strings.TrimSpace(r.PathValue("id"))
	if targetID == "" {
		http.NotFound(w, r)
		return
	}
	u, err := s.store.GetUserByID(r.Context(), targetID)
	if err != nil || u == nil || len(u.AvatarData) == 0 || u.AvatarMime == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", u.AvatarMime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Length", strconv.Itoa(len(u.AvatarData)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(u.AvatarData)
}
