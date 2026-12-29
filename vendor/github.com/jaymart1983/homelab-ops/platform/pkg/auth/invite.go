package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

const inviteTokenTTL = 72 * time.Hour

// SendUserInvite upserts a user in auth.users (preserving any existing role or assigning
// EffectiveDefaultUserRole()), stores a single-use channel="invite" token + 6-digit code
// in auth.otp_challenges (72h TTL), emails a 1-click invite link + 6-digit code, and returns
// the invite URL so invited users can sign in passwordlessly or optionally set a password/passkey.
func (s *Service) SendUserInvite(ctx context.Context, email, displayName, redirectPath string) (string, error) {
	normEmail, ok := normalizeValidEmail(email)
	if !ok {
		return "", errors.New("invalid email address")
	}

	cleanName := sanitizeSingleLine(displayName)
	if utf8.RuneCountInString(cleanName) > maxDisplayNameRunes {
		return "", fmt.Errorf("display_name exceeds %d characters", maxDisplayNameRunes)
	}

	if s.emailSender == nil {
		return "", errors.New("email sender is not configured")
	}

	store, ok := s.store.(otpStore)
	if !ok {
		return "", errors.New("otp store is unavailable")
	}

	defaultRole := s.cfg.EffectiveDefaultUserRole()
	isAdmin := s.cfg.IsAdminEmail(normEmail)

	var user *User
	if existing, err := s.store.GetUserByEmail(ctx, normEmail); err == nil {
		if cleanName != "" && existing.DisplayName == "" {
			existing.DisplayName = cleanName
		}
		if isAdmin {
			existing.Role = "admin"
		} else if strings.TrimSpace(existing.Role) == "" {
			existing.Role = defaultRole
		}
		existing.Active = true
		user, err = s.store.UpsertUser(ctx, existing)
		if err != nil {
			return "", err
		}
	} else {
		if cleanName == "" {
			if at := strings.IndexByte(normEmail, '@'); at > 0 {
				cleanName = normEmail[:at]
			}
		}
		candidate := &User{
			Email:       normEmail,
			DisplayName: cleanName,
			Active:      true,
		}
		s.bootstrapMu.Lock()
		if bs, ok := s.store.(userBootstrapStore); ok {
			user, err = bs.CreateUserWithBootstrapRole(ctx, candidate, isAdmin, defaultRole)
		} else {
			role := defaultRole
			if isAdmin {
				role = "admin"
			} else if count, cErr := s.store.CountUsers(ctx); cErr == nil && count == 0 {
				role = "admin"
			}
			candidate.Role = role
			user, err = s.store.UpsertUser(ctx, candidate)
		}
		s.bootstrapMu.Unlock()
		if err != nil {
			return "", err
		}
	}

	rawToken, err := security.RandomToken("", 32)
	if err != nil {
		return "", err
	}
	code, err := generateSixDigitCode()
	if err != nil {
		return "", err
	}

	if _, err := store.PutOTPChallenge(ctx, &OTPChallenge{
		Channel:       "invite",
		Target:        normEmail,
		UserID:        user.ID,
		CodeHash:      hashOTPCode(s.cfg.SessionKey, code),
		LinkTokenHash: hashOTPLinkToken(s.cfg.SessionKey, rawToken),
		ExpiresAt:     time.Now().UTC().Add(inviteTokenTTL),
	}); err != nil {
		return "", err
	}

	safeNext := security.SafeNextPath(redirectPath)
	q := url.Values{
		"auth_action": {"invite"},
		"token":       {rawToken},
		"email":       {normEmail},
		"next":        {safeNext},
	}
	inviteLink := s.cfg.PublicOrigin + "/?" + q.Encode()

	subject := fmt.Sprintf("You're invited to %s", s.cfg.AppName)
	body := fmt.Sprintf(
		"You have been invited to join %s.\n\nClick this link to sign in (valid for 72 hours):\n\n%s\n\nOr enter this 6-digit invite code on the sign-in screen:\n\n%s\n\nOnce signed in, you can optionally add a Passkey, Authenticator App, or Password in your security settings.\n",
		s.cfg.AppName, inviteLink, code,
	)
	if err := s.emailSender(ctx, normEmail, subject, body); err != nil {
		_ = s.store.RecordAudit(ctx, "auth.invite.send_failed", user.ID, "", map[string]any{"email": normEmail})
		return "", err
	}

	_ = s.store.RecordAudit(ctx, "auth.invite.sent", user.ID, "", map[string]any{
		"email": normEmail,
		"role":  user.Role,
	})
	return inviteLink, nil
}

// HandleAdminInvite serves POST /api/auth/invite (RequireAdmin + CSRF-protected).
func (s *Service) HandleAdminInvite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Email        string `json:"email"`
		DisplayName  string `json:"display_name"`
		Next         string `json:"next"`
		RedirectPath string `json:"redirect_path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	normEmail, ok := normalizeValidEmail(req.Email)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_email"})
		return
	}
	if s.emailSender == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "email_sender_not_configured"})
		return
	}

	redirect := strings.TrimSpace(req.RedirectPath)
	if redirect == "" {
		redirect = strings.TrimSpace(req.Next)
	}

	if _, err := s.SendUserInvite(r.Context(), normEmail, req.DisplayName, redirect); err != nil {
		if errors.Is(err, ErrAuthMigrationRequired) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "auth_migration_required"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "invite_failed"})
		return
	}

	admin, _ := UserFromContext(r.Context())
	if admin != nil {
		_ = s.store.RecordAudit(r.Context(), "auth.invite.admin_requested", admin.ID, "", map[string]any{"email": normEmail})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"email":            normEmail,
		"expires_in_hours": int(inviteTokenTTL / time.Hour),
	})
}
