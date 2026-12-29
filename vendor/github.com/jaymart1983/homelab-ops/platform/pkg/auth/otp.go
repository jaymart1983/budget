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

	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

const (
	emailOTPTTL    = 15 * time.Minute
	smsOTPTTL      = 10 * time.Minute
	otpMaxAttempts = 5
)

func hashOTPLinkToken(key []byte, rawToken string) string {
	return security.HashToken(key, "otp:link:"+rawToken)
}

func hashOTPCode(key []byte, code string) string {
	return security.HashToken(key, "otp:code:"+code)
}

func normalizeSixDigitCode(raw string) (string, bool) {
	var digits strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		} else if r == ' ' || r == '-' {
			continue
		} else {
			return "", false
		}
	}
	s := digits.String()
	if len(s) != 6 {
		return "", false
	}
	return s, true
}

// normalizePhoneE164 normalizes common US/international phone inputs into canonical E.164 (+<digits>).
func normalizePhoneE164(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	hasPlus := strings.HasPrefix(s, "+")
	var digits strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	d := digits.String()
	if len(d) == 10 && !hasPlus {
		return "+1" + d
	}
	if len(d) == 11 && strings.HasPrefix(d, "1") {
		return "+" + d
	}
	if hasPlus && len(d) >= 8 && len(d) <= 15 {
		return "+" + d
	}
	return ""
}

func (s *Service) checkOTPIPRate(w http.ResponseWriter, r *http.Request, limiter *security.IPRateLimiter) bool {
	if limiter == nil {
		limiter = s.startLimiter
	}
	if limiter != nil && !limiter.Allow(security.ClientIP(r)) {
		_ = s.store.RecordAudit(r.Context(), "auth.rate_limited", "", "", map[string]any{"path": r.URL.Path})
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited"})
		return false
	}
	return true
}

func (s *Service) resolveOrUpsertVerifiedEmailUser(ctx context.Context, email, displayName string, allowInvited bool) (*User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	defaultRole := s.cfg.EffectiveDefaultUserRole()
	isAdmin := s.cfg.IsAdminEmail(email)
	now := time.Now().UTC()

	if existing, err := s.store.GetUserByEmail(ctx, email); err == nil {
		if !existing.Active {
			return nil, ErrUserInactive
		}
		if displayName != "" && existing.DisplayName == "" {
			existing.DisplayName = displayName
		}
		if existing.EmailVerifiedAt == nil {
			existing.EmailVerifiedAt = &now
		}
		if isAdmin {
			existing.Role = "admin"
		} else if strings.TrimSpace(existing.Role) == "" {
			existing.Role = defaultRole
		}
		return s.store.UpsertUser(ctx, existing)
	}

	if !allowInvited && !s.cfg.AllowPublicSignup && !s.cfg.IsAllowedEmail(email) {
		return nil, ErrEmailDenied
	}

	if displayName == "" {
		if at := strings.IndexByte(email, '@'); at > 0 {
			displayName = email[:at]
		}
	}

	candidate := &User{
		Email:           email,
		DisplayName:     displayName,
		EmailVerifiedAt: &now,
		Active:          true,
	}

	s.bootstrapMu.Lock()
	defer s.bootstrapMu.Unlock()

	if bs, ok := s.store.(userBootstrapStore); ok {
		return bs.CreateUserWithBootstrapRole(ctx, candidate, isAdmin, defaultRole)
	}

	role := defaultRole
	if isAdmin {
		role = "admin"
	} else if count, err := s.store.CountUsers(ctx); err == nil && count == 0 {
		role = "admin"
	}
	candidate.Role = role
	return s.store.UpsertUser(ctx, candidate)
}

// HandleEmailOTPStart serves POST /auth/otp/email/start.
// Sends a single-use 1-click magic link and 6-digit verification code (15m TTL, max 5 attempts)
// after Turnstile and per-IP/per-email rate-limit checks, returning an anti-enumeration 200 response.
func (s *Service) HandleEmailOTPStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.cfg.EmailOTPEnabled {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "email_otp_disabled"})
		return
	}
	if !s.checkOTPIPRate(w, r, s.passwordIPLimiter) {
		return
	}

	var req struct {
		Email                 string `json:"email"`
		Next                  string `json:"next"`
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

	if !s.checkEmailRateLimit(w, r, "otp-email:"+email) {
		return
	}

	if s.emailSender == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "email_sender_not_configured"})
		return
	}

	store, ok := s.store.(otpStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "otp_store_unavailable"})
		return
	}

	const genericMsg = "If eligible, a sign-in code and link have been sent."

	var userID string
	existing, existErr := s.store.GetUserByEmail(r.Context(), email)
	if existErr == nil {
		if !existing.Active {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": genericMsg})
			return
		}
		userID = existing.ID
	} else if !s.cfg.AllowPublicSignup && !s.cfg.IsAllowedEmail(email) {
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

	if _, err := store.PutOTPChallenge(r.Context(), &OTPChallenge{
		Channel:       "email",
		Target:        email,
		UserID:        userID,
		CodeHash:      hashOTPCode(s.cfg.SessionKey, code),
		LinkTokenHash: hashOTPLinkToken(s.cfg.SessionKey, rawToken),
		ExpiresAt:     time.Now().UTC().Add(emailOTPTTL),
	}); err != nil {
		if errors.Is(err, ErrAuthMigrationRequired) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "auth_migration_required"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "otp_store_failed"})
		return
	}

	safeNext := security.SafeNextPath(req.Next)
	q := url.Values{
		"token": {rawToken},
		"next":  {safeNext},
	}
	magicLink := s.cfg.PublicOrigin + "/auth/otp/email/verify?" + q.Encode()

	subject := fmt.Sprintf("Sign in to %s", s.cfg.AppName)
	body := fmt.Sprintf(
		"Sign in to %s using this one-click link (expires in 15 minutes):\n\n%s\n\nOr enter this 6-digit code:\n\n%s\n\nIf you did not request this sign-in email, you can safely ignore it.\n",
		s.cfg.AppName, magicLink, code,
	)
	if err := s.emailSender(r.Context(), email, subject, body); err != nil {
		_ = s.store.RecordAudit(r.Context(), "auth.otp.email.send_failed", userID, "", map[string]any{"email": email})
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "email_delivery_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.otp.email.sent", userID, "", map[string]any{"email": email})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": genericMsg})
}

// HandleEmailOTPVerify serves GET|POST /auth/otp/email/verify.
// Verifies a single-use magic/invite link token OR a 6-digit code + email (accepting both
// channel="email" and channel="invite"), creates the browser session cookie, and audits auth.otp.email.login.
func (s *Service) HandleEmailOTPVerify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	isGET := r.Method == http.MethodGet
	fail := func(status int, apiCode, redirectCode string) {
		if isGET {
			s.redirectAuthError(w, r, redirectCode)
			return
		}
		writeJSON(w, status, map[string]any{"error": apiCode})
	}

	if s.passwordIPLimiter != nil && !s.passwordIPLimiter.Allow(security.ClientIP(r)) {
		_ = s.store.RecordAudit(r.Context(), "auth.rate_limited", "", "", map[string]any{"path": r.URL.Path})
		w.Header().Set("Retry-After", "60")
		fail(http.StatusTooManyRequests, "rate_limited", "rate_limited")
		return
	}

	store, ok := s.store.(otpStore)
	if !ok {
		fail(http.StatusServiceUnavailable, "otp_store_unavailable", "verify_failed")
		return
	}

	var rawToken, rawEmail, rawCode, nextRaw string
	if isGET {
		rawToken = strings.TrimSpace(r.URL.Query().Get("token"))
		rawEmail = strings.TrimSpace(r.URL.Query().Get("email"))
		rawCode = strings.TrimSpace(r.URL.Query().Get("code"))
		nextRaw = r.URL.Query().Get("next")
	} else {
		var req struct {
			Token string `json:"token"`
			Email string `json:"email"`
			Code  string `json:"code"`
			Next  string `json:"next"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
			return
		}
		rawToken = strings.TrimSpace(req.Token)
		rawEmail = strings.TrimSpace(req.Email)
		rawCode = strings.TrimSpace(req.Code)
		nextRaw = req.Next
	}

	channels := []string{"invite"}
	if s.cfg.EmailOTPEnabled {
		channels = []string{"email", "invite"}
	}

	var (
		ch     *OTPChallenge
		err    error
		method string
	)
	if rawToken != "" {
		method = "link"
		ch, err = store.ConsumeOTPByLinkToken(r.Context(), channels, hashOTPLinkToken(s.cfg.SessionKey, rawToken), otpMaxAttempts)
	} else {
		email, ok := normalizeValidEmail(rawEmail)
		if !ok {
			fail(http.StatusBadRequest, "invalid_email", "verify_failed")
			return
		}
		code, ok := normalizeSixDigitCode(rawCode)
		if !ok {
			fail(http.StatusBadRequest, "invalid_code", "verify_failed")
			return
		}
		method = "code"
		ch, err = store.ConsumeOTPByCode(r.Context(), channels, email, hashOTPCode(s.cfg.SessionKey, code), otpMaxAttempts)
	}

	if err != nil {
		if errors.Is(err, ErrAuthMigrationRequired) {
			fail(http.StatusServiceUnavailable, "auth_migration_required", "verify_failed")
			return
		}
		if errors.Is(err, ErrTokenLocked) {
			_ = s.store.RecordAudit(r.Context(), "auth.otp.email.locked", "", "", map[string]any{"method": method})
			fail(http.StatusTooManyRequests, "code_locked", "code_locked")
			return
		}
		_ = s.store.RecordAudit(r.Context(), "auth.otp.email.failed", "", "", map[string]any{"method": method})
		fail(http.StatusUnauthorized, "invalid_code", "invalid_token")
		return
	}

	user, err := s.resolveOrUpsertVerifiedEmailUser(r.Context(), ch.Target, "", ch.Channel == "invite")
	if err != nil {
		if errors.Is(err, ErrEmailDenied) || errors.Is(err, ErrUserInactive) {
			_ = s.store.RecordAudit(r.Context(), "auth.otp.email.denied", "", "", map[string]any{"email": ch.Target})
			fail(http.StatusForbidden, "access_denied", "denied")
			return
		}
		fail(http.StatusInternalServerError, "login_failed", "verify_failed")
		return
	}

	if err := s.issueSessionCookie(w, r, user); err != nil {
		fail(http.StatusInternalServerError, "session_failed", "verify_failed")
		return
	}

	safeNext := security.SafeNextPath(nextRaw)
	_ = s.store.RecordAudit(r.Context(), "auth.otp.email.login", user.ID, "", map[string]any{
		"channel": ch.Channel,
		"method":  method,
	})

	if isGET {
		http.Redirect(w, r, safeNext, http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": filterUserProfile(user, s.cfg.ProfileFields),
		"next": safeNext,
	})
}

// HandleSMSOTPStart serves POST /auth/otp/sms/start.
// Requires SMSOTPEnabled() (flag + SMSSender), Turnstile, and strict per-IP & per-phone rate limiting.
func (s *Service) HandleSMSOTPStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.cfg.SMSOTPEnabled {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "sms_otp_disabled"})
		return
	}
	if !s.checkOTPIPRate(w, r, s.smsIPLimiter) {
		return
	}

	var req struct {
		Phone                 string `json:"phone"`
		Email                 string `json:"email"`
		Target                string `json:"target"`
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

	if s.smsSender == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "sms_sender_not_configured"})
		return
	}

	store, ok := s.store.(otpStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "otp_store_unavailable"})
		return
	}

	rawTarget := strings.TrimSpace(req.Phone)
	if rawTarget == "" {
		rawTarget = strings.TrimSpace(req.Email)
	}
	if rawTarget == "" {
		rawTarget = strings.TrimSpace(req.Target)
	}
	if rawTarget == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_target"})
		return
	}

	var (
		user      *User
		normPhone string
		rateKey   string
	)
	if strings.Contains(rawTarget, "@") {
		email, ok := normalizeValidEmail(rawTarget)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_email"})
			return
		}
		rateKey = "sms-email:" + email
		if u, err := s.store.GetUserByEmail(r.Context(), email); err == nil {
			user = u
			normPhone = normalizePhoneE164(u.Profile.Phone)
		}
	} else {
		normPhone = normalizePhoneE164(rawTarget)
		if normPhone == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_phone"})
			return
		}
		rateKey = "sms-phone:" + normPhone
		if u, err := store.GetUserByPhone(r.Context(), normPhone); err == nil {
			user = u
		}
	}

	if s.smsTargetLimiter != nil && !s.smsTargetLimiter.Allow(rateKey) {
		_ = s.store.RecordAudit(r.Context(), "auth.rate_limited", "", "", map[string]any{"path": r.URL.Path})
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited"})
		return
	}

	const genericMsg = "If eligible, an SMS verification code has been sent."
	if user == nil || !user.Active || normPhone == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": genericMsg})
		return
	}

	code, err := generateSixDigitCode()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "code_generation_failed"})
		return
	}

	if _, err := store.PutOTPChallenge(r.Context(), &OTPChallenge{
		Channel:   "sms",
		Target:    normPhone,
		UserID:    user.ID,
		CodeHash:  hashOTPCode(s.cfg.SessionKey, code),
		ExpiresAt: time.Now().UTC().Add(smsOTPTTL),
	}); err != nil {
		if errors.Is(err, ErrAuthMigrationRequired) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "auth_migration_required"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "otp_store_failed"})
		return
	}

	smsBody := fmt.Sprintf("Your %s sign-in code is %s (expires in 10 minutes).", s.cfg.AppName, code)
	if err := s.smsSender(r.Context(), normPhone, smsBody); err != nil {
		_ = s.store.RecordAudit(r.Context(), "auth.otp.sms.send_failed", user.ID, "", nil)
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "sms_delivery_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.otp.sms.sent", user.ID, "", nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": genericMsg})
}

// HandleSMSOTPVerify serves POST /auth/otp/sms/verify.
// Verifies a 6-digit SMS code against a phone number or email-with-phone, checks active status,
// issues the __Host-<app>_session cookie, and audits auth.otp.sms.login.
func (s *Service) HandleSMSOTPVerify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.SMSOTPEnabled() {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "sms_otp_disabled"})
		return
	}
	if !s.checkOTPIPRate(w, r, s.smsIPLimiter) {
		return
	}

	var req struct {
		Phone  string `json:"phone"`
		Email  string `json:"email"`
		Target string `json:"target"`
		Code   string `json:"code"`
		Next   string `json:"next"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	code, ok := normalizeSixDigitCode(req.Code)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_code"})
		return
	}

	store, ok := s.store.(otpStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "otp_store_unavailable"})
		return
	}

	rawTarget := strings.TrimSpace(req.Phone)
	if rawTarget == "" {
		rawTarget = strings.TrimSpace(req.Email)
	}
	if rawTarget == "" {
		rawTarget = strings.TrimSpace(req.Target)
	}
	if rawTarget == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_target"})
		return
	}

	var normPhone string
	if strings.Contains(rawTarget, "@") {
		email, ok := normalizeValidEmail(rawTarget)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_email"})
			return
		}
		if u, err := s.store.GetUserByEmail(r.Context(), email); err == nil {
			normPhone = normalizePhoneE164(u.Profile.Phone)
		}
		if normPhone == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_code"})
			return
		}
	} else {
		normPhone = normalizePhoneE164(rawTarget)
		if normPhone == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_phone"})
			return
		}
	}

	ch, err := store.ConsumeOTPByCode(r.Context(), []string{"sms"}, normPhone, hashOTPCode(s.cfg.SessionKey, code), otpMaxAttempts)
	if err != nil {
		if errors.Is(err, ErrAuthMigrationRequired) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "auth_migration_required"})
			return
		}
		if errors.Is(err, ErrTokenLocked) {
			_ = s.store.RecordAudit(r.Context(), "auth.otp.sms.locked", "", "", nil)
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "code_locked"})
			return
		}
		_ = s.store.RecordAudit(r.Context(), "auth.otp.sms.failed", "", "", nil)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_code"})
		return
	}

	var user *User
	if ch.UserID != "" {
		user, err = s.store.GetUserByID(r.Context(), ch.UserID)
	} else {
		user, err = store.GetUserByPhone(r.Context(), normPhone)
	}
	if err != nil || user == nil || !user.Active {
		_ = s.store.RecordAudit(r.Context(), "auth.otp.sms.denied", ch.UserID, "", nil)
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "access_denied"})
		return
	}

	if err := s.issueSessionCookie(w, r, user); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "session_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.otp.sms.login", user.ID, "", nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": filterUserProfile(user, s.cfg.ProfileFields),
		"next": security.SafeNextPath(req.Next),
	})
}
