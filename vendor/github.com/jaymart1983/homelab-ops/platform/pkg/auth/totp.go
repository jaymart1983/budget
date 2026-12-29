package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

const (
	totpSecretBytes        = 20
	totpPeriodSeconds      = 30
	totpDigits             = 6
	totpEncryptPurpose     = "mwap-totp-v1"
	totpRecoveryCodeCount  = 8
	totpRecoveryAlphabet   = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	totpRecoveryRawLen     = 8
)

var totpBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// generateTOTPCode computes the RFC 6238 / RFC 4226 6-digit HMAC-SHA1 code for a 30-second step.
func generateTOTPCode(secret []byte, step int64) string {
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))

	mac := hmac.New(sha1.New, secret)
	mac.Write(counter[:])
	sum := mac.Sum(nil)

	offset := sum[len(sum)-1] & 0x0f
	truncated := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])

	return fmt.Sprintf("%06d", truncated%1000000)
}

// verifyTOTPCode checks a 6-digit TOTP code across the +/-1 30-second window (skew -1, 0, +1)
// while enforcing replay protection (matched step must be strictly greater than lastUsedStep).
func verifyTOTPCode(secret []byte, code string, now time.Time, lastUsedStep int64) (int64, bool) {
	norm, ok := normalizeSixDigitCode(code)
	if !ok || len(secret) == 0 {
		return 0, false
	}
	baseStep := now.UTC().Unix() / totpPeriodSeconds
	for _, skew := range []int64{-1, 0, 1} {
		step := baseStep + skew
		if step < 0 || step <= lastUsedStep {
			continue
		}
		expected := generateTOTPCode(secret, step)
		if subtle.ConstantTimeCompare([]byte(norm), []byte(expected)) == 1 {
			return step, true
		}
	}
	return 0, false
}

func buildOTPAuthURI(issuer, account, base32Secret string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{
		"secret":    {base32Secret},
		"issuer":    {issuer},
		"algorithm": {"SHA1"},
		"digits":    {"6"},
		"period":    {"30"},
	}
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// renderQRCodeSVG renders a crisp, self-contained vector SVG QR code locally in pure Go (zero external APIs).
func renderQRCodeSVG(content string) (string, error) {
	qr, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return "", err
	}
	bitmap := qr.Bitmap()
	size := len(bitmap)
	if size == 0 {
		return "", errors.New("empty qr bitmap")
	}

	var path strings.Builder
	for y := 0; y < size; y++ {
		row := bitmap[y]
		x := 0
		for x < len(row) {
			if !row[x] {
				x++
				continue
			}
			runStart := x
			for x < len(row) && row[x] {
				x++
			}
			runLen := x - runStart
			fmt.Fprintf(&path, "M%d %dh%dv1h-%dz", runStart, y, runLen, runLen)
		}
	}

	return fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="220" height="220" shape-rendering="crispEdges" role="img" aria-label="Authenticator QR code"><rect width="100%%" height="100%%" fill="#ffffff"/><path fill="#000000" d="%s"/></svg>`,
		size, size, path.String(),
	), nil
}

func generateRecoveryCodes(count int) ([]string, error) {
	alphabetLen := big.NewInt(int64(len(totpRecoveryAlphabet)))
	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		var buf [totpRecoveryRawLen]byte
		for j := 0; j < totpRecoveryRawLen; j++ {
			n, err := rand.Int(rand.Reader, alphabetLen)
			if err != nil {
				return nil, err
			}
			buf[j] = totpRecoveryAlphabet[n.Int64()]
		}
		out = append(out, string(buf[:4])+"-"+string(buf[4:]))
	}
	return out, nil
}

func normalizeRecoveryCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hashRecoveryCode(key []byte, raw string) string {
	return security.HashToken(key, "totp:recovery:"+normalizeRecoveryCode(raw))
}

// HandleTOTPBegin serves POST /api/me/totp/begin (authenticated).
// Generates a 20-byte Base32 secret, encrypts it with AES-256-GCM, stores a pending factor
// in auth.totp_factors, and returns the otpauth URI, manual secret, and pure-Go local SVG QR code.
func (s *Service) HandleTOTPBegin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.TOTPEnabled() {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "totp_disabled"})
		return
	}
	tStore, ok := s.store.(totpStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "totp_store_unavailable"})
		return
	}

	u, _ := UserFromContext(r.Context())
	if existing, err := tStore.GetTOTPFactor(r.Context(), u.ID); err == nil && existing.Enabled {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "totp_already_enabled"})
		return
	}

	rawSecret := make([]byte, totpSecretBytes)
	if _, err := rand.Read(rawSecret); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "secret_generation_failed"})
		return
	}
	base32Secret := totpBase32.EncodeToString(rawSecret)

	encrypted, err := security.EncryptSecret(s.cfg.SessionKey, totpEncryptPurpose, rawSecret)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "secret_encryption_failed"})
		return
	}

	if err := tStore.UpsertTOTPFactor(r.Context(), &TOTPFactor{
		UserID:          u.ID,
		SecretEncrypted: encrypted,
		Enabled:         false,
		LastUsedStep:    -1,
	}); err != nil {
		if errors.Is(err, ErrAuthMigrationRequired) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "auth_migration_required"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "totp_store_failed"})
		return
	}

	issuer := strings.TrimSpace(s.cfg.AppName)
	if issuer == "" {
		issuer = s.cfg.AppSlug
	}
	uri := buildOTPAuthURI(issuer, u.Email, base32Secret)
	qrSVG, err := renderQRCodeSVG(uri)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "qr_generation_failed"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"secret":      base32Secret,
		"otpauth_uri": uri,
		"qr_svg":      qrSVG,
		"issuer":      issuer,
		"digits":      totpDigits,
		"period":      totpPeriodSeconds,
	})
}

// HandleTOTPConfirm serves POST /api/me/totp/confirm (authenticated).
// Verifies the user's first 6-digit TOTP code (+/-1 30s step), activates TOTP,
// generates 8 single-use hashed recovery codes, and returns them once.
func (s *Service) HandleTOTPConfirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.TOTPEnabled() {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "totp_disabled"})
		return
	}
	tStore, ok := s.store.(totpStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "totp_store_unavailable"})
		return
	}

	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	u, _ := UserFromContext(r.Context())
	factor, err := tStore.GetTOTPFactor(r.Context(), u.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "totp_not_initiated"})
		return
	}
	if factor.Enabled {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "totp_already_enabled"})
		return
	}

	secret, err := security.DecryptSecret(s.cfg.SessionKey, totpEncryptPurpose, factor.SecretEncrypted)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "secret_decrypt_failed"})
		return
	}

	matchedStep, ok := verifyTOTPCode(secret, req.Code, time.Now().UTC(), factor.LastUsedStep)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_totp_code"})
		return
	}

	plainCodes, err := generateRecoveryCodes(totpRecoveryCodeCount)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "recovery_code_failed"})
		return
	}
	hashes := make([]string, 0, len(plainCodes))
	for _, c := range plainCodes {
		hashes = append(hashes, hashRecoveryCode(s.cfg.SessionKey, c))
	}

	if err := tStore.EnableTOTPFactor(r.Context(), u.ID, time.Now().UTC(), matchedStep); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "totp_enable_failed"})
		return
	}
	if err := tStore.ReplaceTOTPRecoveryCodes(r.Context(), u.ID, hashes); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "recovery_store_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.totp.enabled", u.ID, "", nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"recovery_codes": plainCodes,
	})
}

// HandleTOTPDisable serves DELETE /api/me/totp (authenticated).
// Disables and deletes the user's TOTP factor and recovery codes, auditing auth.totp.disabled.
func (s *Service) HandleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tStore, ok := s.store.(totpStore)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	u, _ := UserFromContext(r.Context())
	if err := tStore.DeleteTOTPFactor(r.Context(), u.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "totp_disable_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.totp.disabled", u.ID, "", nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// HandleMeSecurity serves GET /api/me/security (authenticated).
// Returns a unified security summary for the current user's passkeys, TOTP factor,
// remaining recovery codes, linked sign-in methods, and enabled auth capabilities.
func (s *Service) HandleMeSecurity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, _ := UserFromContext(r.Context())

	passkeys := make([]WebAuthnCredential, 0)
	if pkStore, ok := s.store.(passkeyStore); ok {
		if list, err := pkStore.ListWebAuthnCredentialsByUser(r.Context(), u.ID); err == nil && list != nil {
			passkeys = list
		}
	}

	totpEnabled := false
	var totpVerifiedAt *time.Time
	recoveryRemaining := 0
	if tStore, ok := s.store.(totpStore); ok {
		if factor, err := tStore.GetTOTPFactor(r.Context(), u.ID); err == nil && factor != nil && factor.Enabled {
			totpEnabled = true
			totpVerifiedAt = factor.VerifiedAt
			if n, err := tStore.CountUnusedTOTPRecoveryCodes(r.Context(), u.ID); err == nil {
				recoveryRemaining = n
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"passkeys":                 passkeys,
		"totp_enabled":             totpEnabled,
		"totp_verified_at":         totpVerifiedAt,
		"recovery_codes_remaining": recoveryRemaining,
		"has_password":             strings.TrimSpace(u.PasswordHash) != "",
		"has_google":               strings.TrimSpace(u.GoogleSub) != "",
		"passkey_available":        s.PasskeyEnabled(),
		"email_otp_available":      s.EmailOTPEnabled(),
		"sms_otp_available":        s.SMSOTPEnabled(),
		"totp_available":           s.TOTPEnabled(),
		"password_auth_enabled":    s.cfg.PasswordAuthEnabled,
	})
}

// HandleTOTPLogin serves POST /auth/totp/login (unauthenticated).
// Verifies a 6-digit RFC 6238 TOTP code (with atomic single-step replay protection) or a
// single-use recovery code after Turnstile + rate-limit checks, issues __Host-<app>_session,
// and audits auth.totp.login.
func (s *Service) HandleTOTPLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.TOTPEnabled() {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "totp_disabled"})
		return
	}
	if !s.checkOTPIPRate(w, r, s.passwordIPLimiter) {
		return
	}

	var req struct {
		Email                 string `json:"email"`
		Code                  string `json:"code"`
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
	rawCode := strings.TrimSpace(req.Code)
	if rawCode == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_code"})
		return
	}

	if !s.checkEmailRateLimit(w, r, "totp:"+email) {
		return
	}

	tStore, ok := s.store.(totpStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "totp_store_unavailable"})
		return
	}

	user, err := s.store.GetUserByEmail(r.Context(), email)
	if err != nil || user == nil || !user.Active {
		_ = s.store.RecordAudit(r.Context(), "auth.totp.failed", "", "", map[string]any{"reason": "invalid_credentials"})
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_credentials"})
		return
	}

	factor, err := tStore.GetTOTPFactor(r.Context(), user.ID)
	if err != nil || factor == nil || !factor.Enabled {
		_ = s.store.RecordAudit(r.Context(), "auth.totp.failed", user.ID, "", map[string]any{"reason": "totp_not_enabled"})
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_credentials"})
		return
	}

	method := ""
	if sixDigit, isSix := normalizeSixDigitCode(rawCode); isSix {
		secret, decErr := security.DecryptSecret(s.cfg.SessionKey, totpEncryptPurpose, factor.SecretEncrypted)
		if decErr == nil {
			if matchedStep, valid := verifyTOTPCode(secret, sixDigit, time.Now().UTC(), factor.LastUsedStep); valid {
				advanced, advErr := tStore.AdvanceTOTPLastUsedStep(r.Context(), user.ID, matchedStep)
				if advErr != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "totp_verify_failed"})
					return
				}
				if advanced {
					method = "totp"
				}
			}
		}
	}

	if method == "" {
		normRec := normalizeRecoveryCode(rawCode)
		if len(normRec) == totpRecoveryRawLen {
			consumed, recErr := tStore.ConsumeTOTPRecoveryCode(r.Context(), user.ID, hashRecoveryCode(s.cfg.SessionKey, normRec))
			if recErr != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "totp_verify_failed"})
				return
			}
			if consumed {
				method = "recovery_code"
			}
		}
	}

	if method == "" {
		_ = s.store.RecordAudit(r.Context(), "auth.totp.failed", user.ID, "", map[string]any{"reason": "invalid_code"})
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_credentials"})
		return
	}

	if err := s.issueSessionCookie(w, r, user); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "session_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.totp.login", user.ID, "", map[string]any{"method": method})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": filterUserProfile(user, s.cfg.ProfileFields),
		"next": security.SafeNextPath(req.Next),
	})
}
