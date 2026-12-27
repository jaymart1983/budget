package auth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

const (
	pbkdf2Iterations        = 600000
	pbkdf2MinIterations     = 100000
	pbkdf2SaltLen           = 16
	pbkdf2KeyLen            = 32
	minPasswordLen          = 10
	maxPasswordLen          = 128
	verificationTokenTTL    = 15 * time.Minute
	verificationMaxAttempts = 5
)

// EmailSender delivers transactional verification and password-reset emails for opt-in password auth.
type EmailSender func(ctx context.Context, to, subject, body string) error

// SetEmailSender configures the transactional email sender used by /auth/password/register and /auth/password/forgot.
func (s *Service) SetEmailSender(fn EmailSender) {
	s.emailSender = fn
}

// SetPasswordRateLimiters overrides the per-IP and per-email rate limiters on /auth/password/* (useful in tests).
func (s *Service) SetPasswordRateLimiters(ipLimiter, emailLimiter *security.IPRateLimiter) {
	s.passwordIPLimiter = ipLimiter
	s.passwordEmailLimiter = emailLimiter
}

// HashPassword derives a salted PBKDF2-SHA256 hash using Go stdlib crypto/pbkdf2 (600,000 iterations).
// Encoded format: pbkdf2_sha256$600000$<salt_b64>$<hash_b64>.
func HashPassword(password string) (string, error) {
	salt := make([]byte, pbkdf2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s",
		pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

// VerifyPassword verifies a plaintext password against an encoded pbkdf2_sha256 hash in constant time.
func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < pbkdf2MinIterations || iter > 5000000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) < 16 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyPasswordVerify runs a full PBKDF2 derivation to keep timing uniform on unknown accounts.
func dummyPasswordVerify(password string) {
	_, _ = pbkdf2.Key(sha256.New, password, []byte("mwap-dummy-salt!"), pbkdf2Iterations, pbkdf2KeyLen)
}

func generateSixDigitCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func normalizeValidEmail(raw string) (string, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" || len(trimmed) > 254 || strings.ContainsAny(trimmed, " \t\r\n") {
		return "", false
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || strings.ToLower(addr.Address) != trimmed {
		return "", false
	}
	at := strings.LastIndexByte(trimmed, '@')
	if at <= 0 || at >= len(trimmed)-1 {
		return "", false
	}
	domain := trimmed[at+1:]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return "", false
	}
	return trimmed, true
}

func validatePasswordLength(password string) bool {
	n := len(password)
	return n >= minPasswordLen && n <= maxPasswordLen
}

func pickTurnstileToken(a, b, c string) string {
	for _, s := range []string{a, b, c} {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return ""
}

func (s *Service) requirePasswordAuthAndIPRate(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if !s.cfg.PasswordAuthEnabled {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "password_auth_disabled"})
		return false
	}
	clientIP := security.ClientIP(r)
	if s.passwordIPLimiter != nil && !s.passwordIPLimiter.Allow(clientIP) {
		_ = s.store.RecordAudit(r.Context(), "auth.rate_limited", "", "", map[string]any{"path": r.URL.Path})
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited"})
		return false
	}
	return true
}

func (s *Service) verifyPasswordTurnstile(w http.ResponseWriter, r *http.Request, token string) bool {
	if !s.cfg.TurnstileEnabled() {
		return true
	}
	if s.turnstile == nil || s.turnstile.Verify(r.Context(), token, security.ClientIP(r)) != nil {
		_ = s.store.RecordAudit(r.Context(), "auth.turnstile.failed", "", "", map[string]any{"path": r.URL.Path})
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "turnstile_failed"})
		return false
	}
	return true
}

func (s *Service) checkEmailRateLimit(w http.ResponseWriter, r *http.Request, email string) bool {
	if s.passwordEmailLimiter != nil && !s.passwordEmailLimiter.Allow(email) {
		_ = s.store.RecordAudit(r.Context(), "auth.rate_limited", "", "", map[string]any{"path": r.URL.Path})
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited"})
		return false
	}
	return true
}

// HandlePasswordRegister serves POST /auth/password/register.
// Sends a single-use verification link + 6-digit code email (15m TTL) after Turnstile + rate-limit checks.
func (s *Service) HandlePasswordRegister(w http.ResponseWriter, r *http.Request) {
	if !s.requirePasswordAuthAndIPRate(w, r) {
		return
	}

	var req struct {
		Email                 string `json:"email"`
		DisplayName           string `json:"display_name"`
		TurnstileToken        string `json:"turnstile_token"`
		CFTurnstileResponse   string `json:"cf-turnstile-response"`
		CFTurnstileResponseUS string `json:"cf_turnstile_response"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	if !s.verifyPasswordTurnstile(w, r, pickTurnstileToken(req.TurnstileToken, req.CFTurnstileResponse, req.CFTurnstileResponseUS)) {
		return
	}

	email, ok := normalizeValidEmail(req.Email)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_email"})
		return
	}

	if !s.checkEmailRateLimit(w, r, "register:"+email) {
		return
	}

	if s.emailSender == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "email_sender_not_configured"})
		return
	}

	pwStore, ok := s.store.(passwordAuthStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "password_store_unavailable"})
		return
	}

	const genericMsg = "If eligible, a verification email has been sent."

	// Anti-enumeration: when public signup is disabled, do not disclose allowlist membership.
	if !s.cfg.AllowPublicSignup && !s.cfg.IsAllowedEmail(email) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": genericMsg})
		return
	}

	// Do not send verification emails to deactivated/banned accounts (anti-enumeration).
	if existing, err := s.store.GetUserByEmail(r.Context(), email); err == nil && !existing.Active {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": genericMsg})
		return
	}

	displayName := sanitizeSingleLine(req.DisplayName)
	if utf8.RuneCountInString(displayName) > maxDisplayNameRunes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "field_too_long", "field": "display_name", "max": maxDisplayNameRunes})
		return
	}

	rawToken, err := security.RandomToken("", 32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "token_generation_failed"})
		return
	}
	code, err := generateSixDigitCode()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "code_generation_failed"})
		return
	}

	tok := &EmailVerificationToken{
		TokenHash:   security.HashToken(s.cfg.SessionKey, rawToken),
		CodeHash:    security.HashToken(s.cfg.SessionKey, code),
		Email:       email,
		DisplayName: displayName,
		Purpose:     "register",
		ExpiresAt:   time.Now().UTC().Add(verificationTokenTTL),
	}
	if err := pwStore.PutEmailVerificationToken(r.Context(), tok); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "token_store_failed"})
		return
	}

	verifyLink := fmt.Sprintf("%s/?auth_action=verify&token=%s&email=%s",
		s.cfg.PublicOrigin,
		url.QueryEscape(rawToken),
		url.QueryEscape(email),
	)
	subject := fmt.Sprintf("Verify your email for %s", s.cfg.AppName)
	body := fmt.Sprintf(
		"Welcome to %s!\n\n"+
			"Complete your registration by opening this link (valid for 15 minutes):\n%s\n\n"+
			"Or enter this 6-digit verification code in the app:\n%s\n\n"+
			"If you did not request this email, you can safely ignore it.\n",
		s.cfg.AppName, verifyLink, code,
	)

	if err := s.emailSender(r.Context(), email, subject, body); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "email_send_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.password.register_requested", "", "", map[string]any{"email": email})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": genericMsg})
}

func (s *Service) consumeEmailVerification(ctx context.Context, pwStore passwordAuthStore, email, rawToken, rawCode, purpose string) (*EmailVerificationToken, error) {
	rawToken = strings.TrimSpace(rawToken)
	rawCode = strings.TrimSpace(rawCode)
	if rawToken != "" {
		return pwStore.ConsumeEmailVerificationByToken(ctx, security.HashToken(s.cfg.SessionKey, rawToken), purpose, verificationMaxAttempts)
	}
	normEmail, ok := normalizeValidEmail(email)
	if !ok || len(rawCode) != 6 {
		return nil, ErrInvalidToken
	}
	return pwStore.ConsumeEmailVerificationByCode(ctx, normEmail, security.HashToken(s.cfg.SessionKey, rawCode), purpose, verificationMaxAttempts)
}

// HandlePasswordVerify serves POST /auth/password/verify.
// Verifies either the single-use URL token OR (email + 6-digit code, max 5 attempts),
// sets the PBKDF2 password hash, upserts the user, and issues the session cookie.
func (s *Service) HandlePasswordVerify(w http.ResponseWriter, r *http.Request) {
	if !s.requirePasswordAuthAndIPRate(w, r) {
		return
	}

	var req struct {
		Email       string `json:"email"`
		Token       string `json:"token"`
		Code        string `json:"code"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
		Next        string `json:"next"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	if !validatePasswordLength(req.Password) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":      "invalid_password",
			"min_length": minPasswordLen,
			"max_length": maxPasswordLen,
		})
		return
	}

	if strings.TrimSpace(req.Token) == "" && (strings.TrimSpace(req.Email) == "" || strings.TrimSpace(req.Code) == "") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_verification"})
		return
	}

	pwStore, ok := s.store.(passwordAuthStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "password_store_unavailable"})
		return
	}

	tok, err := s.consumeEmailVerification(r.Context(), pwStore, req.Email, req.Token, req.Code, "register")
	if err != nil {
		if errors.Is(err, ErrTokenLocked) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "verification_locked"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_or_expired_verification"})
		return
	}

	if !s.cfg.AllowPublicSignup && !s.cfg.IsAllowedEmail(tok.Email) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "access_denied"})
		return
	}

	pwHash, err := HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "password_hash_failed"})
		return
	}

	displayName := sanitizeSingleLine(req.DisplayName)
	if displayName == "" {
		displayName = tok.DisplayName
	}
	if utf8.RuneCountInString(displayName) > maxDisplayNameRunes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "field_too_long", "field": "display_name", "max": maxDisplayNameRunes})
		return
	}

	now := time.Now().UTC()
	defaultRole := s.cfg.EffectiveDefaultUserRole()
	isAdmin := s.cfg.IsAdminEmail(tok.Email)

	var saved *User
	if existing, err := s.store.GetUserByEmail(r.Context(), tok.Email); err == nil {
		if !existing.Active {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "account_inactive"})
			return
		}
		existing.PasswordHash = pwHash
		existing.EmailVerifiedAt = &now
		if displayName != "" && existing.DisplayName == "" {
			existing.DisplayName = displayName
		}
		if isAdmin {
			existing.Role = "admin"
		} else if strings.TrimSpace(existing.Role) == "" {
			existing.Role = defaultRole
		}
		saved, err = s.store.UpsertUser(r.Context(), existing)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "user_save_failed"})
			return
		}
	} else {
		candidate := &User{
			Email:           tok.Email,
			DisplayName:     displayName,
			PasswordHash:    pwHash,
			EmailVerifiedAt: &now,
			Active:          true,
		}
		s.bootstrapMu.Lock()
		if bs, ok := s.store.(userBootstrapStore); ok {
			saved, err = bs.CreateUserWithBootstrapRole(r.Context(), candidate, isAdmin, defaultRole)
		} else {
			role := defaultRole
			if isAdmin {
				role = "admin"
			} else if count, cerr := s.store.CountUsers(r.Context()); cerr == nil && count == 0 {
				role = "admin"
			}
			candidate.Role = role
			saved, err = s.store.UpsertUser(r.Context(), candidate)
		}
		s.bootstrapMu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "user_save_failed"})
			return
		}
	}

	if err := s.issueSessionCookie(w, r, saved); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "session_failed"})
		return
	}
	_ = s.store.RecordAudit(r.Context(), "auth.password.registered", saved.ID, "", map[string]any{"role": saved.Role})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": filterUserProfile(saved, s.cfg.ProfileFields),
		"next": security.SafeNextPath(req.Next),
	})
}

// HandlePasswordLogin serves POST /auth/password/login.
// Enforces Turnstile, rate limits, constant-time PBKDF2 verification, and active status.
func (s *Service) HandlePasswordLogin(w http.ResponseWriter, r *http.Request) {
	if !s.requirePasswordAuthAndIPRate(w, r) {
		return
	}

	var req struct {
		Email                 string `json:"email"`
		Password              string `json:"password"`
		TurnstileToken        string `json:"turnstile_token"`
		CFTurnstileResponse   string `json:"cf-turnstile-response"`
		CFTurnstileResponseUS string `json:"cf_turnstile_response"`
		Next                  string `json:"next"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	if !s.verifyPasswordTurnstile(w, r, pickTurnstileToken(req.TurnstileToken, req.CFTurnstileResponse, req.CFTurnstileResponseUS)) {
		return
	}

	email, ok := normalizeValidEmail(req.Email)
	if !ok || req.Password == "" || len(req.Password) > maxPasswordLen {
		dummyPasswordVerify(req.Password)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_credentials"})
		return
	}

	if !s.checkEmailRateLimit(w, r, "login:"+email) {
		return
	}

	u, err := s.store.GetUserByEmail(r.Context(), email)
	if err != nil || u == nil || u.PasswordHash == "" {
		dummyPasswordVerify(req.Password)
		_ = s.store.RecordAudit(r.Context(), "auth.password.login_failed", "", "", map[string]any{"email": email})
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_credentials"})
		return
	}

	if !VerifyPassword(req.Password, u.PasswordHash) {
		_ = s.store.RecordAudit(r.Context(), "auth.password.login_failed", u.ID, "", nil)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_credentials"})
		return
	}

	if !u.Active {
		_ = s.store.RecordAudit(r.Context(), "auth.password.denied", u.ID, "", map[string]any{"reason": "inactive"})
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "account_inactive"})
		return
	}

	if err := s.issueSessionCookie(w, r, u); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "session_failed"})
		return
	}
	_ = s.store.RecordAudit(r.Context(), "auth.password.login", u.ID, "", map[string]any{"role": u.Role})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": filterUserProfile(u, s.cfg.ProfileFields),
		"next": security.SafeNextPath(req.Next),
	})
}

// HandlePasswordForgot serves POST /auth/password/forgot.
// Always returns anti-enumeration 200; if an active account exists, emails reset link + 6-digit code.
func (s *Service) HandlePasswordForgot(w http.ResponseWriter, r *http.Request) {
	if !s.requirePasswordAuthAndIPRate(w, r) {
		return
	}

	var req struct {
		Email                 string `json:"email"`
		TurnstileToken        string `json:"turnstile_token"`
		CFTurnstileResponse   string `json:"cf-turnstile-response"`
		CFTurnstileResponseUS string `json:"cf_turnstile_response"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	if !s.verifyPasswordTurnstile(w, r, pickTurnstileToken(req.TurnstileToken, req.CFTurnstileResponse, req.CFTurnstileResponseUS)) {
		return
	}

	email, ok := normalizeValidEmail(req.Email)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_email"})
		return
	}

	if !s.checkEmailRateLimit(w, r, "forgot:"+email) {
		return
	}

	if s.emailSender == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "email_sender_not_configured"})
		return
	}

	pwStore, ok := s.store.(passwordAuthStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "password_store_unavailable"})
		return
	}

	const genericMsg = "If an account exists for that email, a password reset email has been sent."

	u, err := s.store.GetUserByEmail(r.Context(), email)
	if err != nil || u == nil || !u.Active {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": genericMsg})
		return
	}

	rawToken, err := security.RandomToken("", 32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "token_generation_failed"})
		return
	}
	code, err := generateSixDigitCode()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "code_generation_failed"})
		return
	}

	tok := &EmailVerificationToken{
		TokenHash: security.HashToken(s.cfg.SessionKey, rawToken),
		CodeHash:  security.HashToken(s.cfg.SessionKey, code),
		Email:     email,
		Purpose:   "reset",
		ExpiresAt: time.Now().UTC().Add(verificationTokenTTL),
	}
	if err := pwStore.PutEmailVerificationToken(r.Context(), tok); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "token_store_failed"})
		return
	}

	resetLink := fmt.Sprintf("%s/?auth_action=reset&token=%s&email=%s",
		s.cfg.PublicOrigin,
		url.QueryEscape(rawToken),
		url.QueryEscape(email),
	)
	subject := fmt.Sprintf("Reset your password for %s", s.cfg.AppName)
	body := fmt.Sprintf(
		"A password reset was requested for your %s account.\n\n"+
			"Set a new password by opening this link (valid for 15 minutes):\n%s\n\n"+
			"Or enter this 6-digit reset code in the app:\n%s\n\n"+
			"If you did not request a password reset, you can safely ignore this email.\n",
		s.cfg.AppName, resetLink, code,
	)

	if err := s.emailSender(r.Context(), email, subject, body); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "email_send_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.password.forgot_requested", u.ID, "", nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": genericMsg})
}

// HandlePasswordReset serves POST /auth/password/reset.
// Verifies reset token or 6-digit code (max 5 attempts), updates password_hash + email_verified_at,
// revokes previous sessions, and issues a fresh session cookie.
func (s *Service) HandlePasswordReset(w http.ResponseWriter, r *http.Request) {
	if !s.requirePasswordAuthAndIPRate(w, r) {
		return
	}

	var req struct {
		Email    string `json:"email"`
		Token    string `json:"token"`
		Code     string `json:"code"`
		Password string `json:"password"`
		Next     string `json:"next"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	if !validatePasswordLength(req.Password) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":      "invalid_password",
			"min_length": minPasswordLen,
			"max_length": maxPasswordLen,
		})
		return
	}

	if strings.TrimSpace(req.Token) == "" && (strings.TrimSpace(req.Email) == "" || strings.TrimSpace(req.Code) == "") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_verification"})
		return
	}

	pwStore, ok := s.store.(passwordAuthStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "password_store_unavailable"})
		return
	}

	tok, err := s.consumeEmailVerification(r.Context(), pwStore, req.Email, req.Token, req.Code, "reset")
	if err != nil {
		if errors.Is(err, ErrTokenLocked) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "verification_locked"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_or_expired_verification"})
		return
	}

	u, err := s.store.GetUserByEmail(r.Context(), tok.Email)
	if err != nil || u == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_or_expired_verification"})
		return
	}
	if !u.Active {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "account_inactive"})
		return
	}

	pwHash, err := HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "password_hash_failed"})
		return
	}

	now := time.Now().UTC()
	u.PasswordHash = pwHash
	u.EmailVerifiedAt = &now
	saved, err := s.store.UpsertUser(r.Context(), u)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "password_reset_failed"})
		return
	}

	_ = s.store.RevokeAllUserSessions(r.Context(), saved.ID)
	if err := s.issueSessionCookie(w, r, saved); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "session_failed"})
		return
	}
	_ = s.store.RecordAudit(r.Context(), "auth.password.reset", saved.ID, "", nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": filterUserProfile(saved, s.cfg.ProfileFields),
		"next": security.SafeNextPath(req.Next),
	})
}
