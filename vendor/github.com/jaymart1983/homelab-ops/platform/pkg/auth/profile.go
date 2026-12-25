package auth

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
)

const (
	maxDisplayNameRunes = 120
	maxPhoneRunes       = 40
	maxAddressRunes     = 300
	maxAboutMeRunes     = 1000
	maxTimezoneRunes    = 64
)

var timezonePattern = regexp.MustCompile(`^[A-Za-z0-9_/+.-]{1,64}$`)

// ProfileFields returns the active toggleable profile field configuration for this service.
func (s *Service) ProfileFields() config.ProfileFields {
	return s.cfg.ProfileFields
}

// SetProfileFields configures which optional profile fields are enabled in Go code.
func (s *Service) SetProfileFields(pf config.ProfileFields) {
	s.cfg.ProfileFields = pf
}

// filterUserProfile returns a copy of User whose Profile contains only enabled optional fields
// and whose AvatarURL reflects any custom uploaded avatar (/api/users/<id>/avatar?v=<ts>).
func filterUserProfile(u *User, pf config.ProfileFields) *User {
	if u == nil {
		return nil
	}
	cp := *u
	cp.AvatarURL = u.EffectiveAvatarURL()
	cp.Profile = filterProfile(u.Profile, pf)
	return &cp
}

func filterProfile(p UserProfile, pf config.ProfileFields) UserProfile {
	var out UserProfile
	if pf.Phone {
		out.Phone = p.Phone
	}
	if pf.Address {
		out.Address = p.Address
	}
	if pf.AboutMe {
		out.AboutMe = p.AboutMe
	}
	if pf.Timezone {
		out.Timezone = p.Timezone
	}
	return out
}

func sanitizeSingleLine(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == 0 || unicode.IsControl(r) {
			if r == '\t' || r == '\n' || r == '\r' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func sanitizeMultiLine(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == 0 {
			continue
		}
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// HandleGetProfile serves GET /api/me/profile for the authenticated user.
func (s *Service) HandleGetProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, _ := UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication_required"})
		return
	}
	pf := s.cfg.ProfileFields
	filtered := filterUserProfile(u, pf)
	writeJSON(w, http.StatusOK, map[string]any{
		"user":           filtered,
		"email":          filtered.Email,
		"display_name":   filtered.DisplayName,
		"avatar_url":     filtered.AvatarURL,
		"profile":        filtered.Profile,
		"profile_fields": pf,
	})
}

type patchProfileRequest struct {
	DisplayName *string `json:"display_name"`
	Phone       *string `json:"phone"`
	Address     *string `json:"address"`
	AboutMe     *string `json:"about_me"`
	Timezone    *string `json:"timezone"`
	Profile     *struct {
		Phone    *string `json:"phone"`
		Address  *string `json:"address"`
		AboutMe  *string `json:"about_me"`
		Timezone *string `json:"timezone"`
	} `json:"profile"`
}

// HandlePatchProfile serves PATCH /api/me/profile for the authenticated user.
// Always allows updating display_name; optional fields (phone, address, about_me, timezone)
// are strictly gated by cfg.ProfileFields and validated for length and safe text.
func (s *Service) HandlePatchProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, _ := UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication_required"})
		return
	}

	var req patchProfileRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	// Support both flat fields and nested {"profile": {...}} payloads.
	phonePtr := req.Phone
	addressPtr := req.Address
	aboutMePtr := req.AboutMe
	timezonePtr := req.Timezone
	if req.Profile != nil {
		if phonePtr == nil {
			phonePtr = req.Profile.Phone
		}
		if addressPtr == nil {
			addressPtr = req.Profile.Address
		}
		if aboutMePtr == nil {
			aboutMePtr = req.Profile.AboutMe
		}
		if timezonePtr == nil {
			timezonePtr = req.Profile.Timezone
		}
	}

	pf := s.cfg.ProfileFields
	updated := *u
	var changedFields []string

	if req.DisplayName != nil {
		val := sanitizeSingleLine(*req.DisplayName)
		if utf8.RuneCountInString(val) > maxDisplayNameRunes {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "field_too_long",
				"field": "display_name",
				"max":   maxDisplayNameRunes,
			})
			return
		}
		updated.DisplayName = val
		changedFields = append(changedFields, "display_name")
	}

	if phonePtr != nil {
		if !pf.Phone {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "profile_field_disabled",
				"field": "phone",
			})
			return
		}
		val := sanitizeSingleLine(*phonePtr)
		if utf8.RuneCountInString(val) > maxPhoneRunes {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "field_too_long",
				"field": "phone",
				"max":   maxPhoneRunes,
			})
			return
		}
		updated.Profile.Phone = val
		changedFields = append(changedFields, "phone")
	}

	if addressPtr != nil {
		if !pf.Address {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "profile_field_disabled",
				"field": "address",
			})
			return
		}
		val := sanitizeMultiLine(*addressPtr)
		if utf8.RuneCountInString(val) > maxAddressRunes {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "field_too_long",
				"field": "address",
				"max":   maxAddressRunes,
			})
			return
		}
		updated.Profile.Address = val
		changedFields = append(changedFields, "address")
	}

	if aboutMePtr != nil {
		if !pf.AboutMe {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "profile_field_disabled",
				"field": "about_me",
			})
			return
		}
		val := sanitizeMultiLine(*aboutMePtr)
		if utf8.RuneCountInString(val) > maxAboutMeRunes {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "field_too_long",
				"field": "about_me",
				"max":   maxAboutMeRunes,
			})
			return
		}
		updated.Profile.AboutMe = val
		changedFields = append(changedFields, "about_me")
	}

	if timezonePtr != nil {
		if !pf.Timezone {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "profile_field_disabled",
				"field": "timezone",
			})
			return
		}
		val := sanitizeSingleLine(*timezonePtr)
		if utf8.RuneCountInString(val) > maxTimezoneRunes {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "field_too_long",
				"field": "timezone",
				"max":   maxTimezoneRunes,
			})
			return
		}
		if val != "" && !timezonePattern.MatchString(val) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "invalid_timezone",
				"field": "timezone",
			})
			return
		}
		updated.Profile.Timezone = val
		changedFields = append(changedFields, "timezone")
	}

	saved, err := s.store.UpsertUser(r.Context(), &updated)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "profile_update_failed"})
		return
	}
	if len(changedFields) > 0 {
		_ = s.store.RecordAudit(r.Context(), "auth.profile.updated", saved.ID, "", map[string]any{"fields": changedFields})
	}

	filtered := filterUserProfile(saved, pf)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"user":           filtered,
		"email":          filtered.Email,
		"display_name":   filtered.DisplayName,
		"avatar_url":     filtered.AvatarURL,
		"profile":        filtered.Profile,
		"profile_fields": pf,
	})
}
