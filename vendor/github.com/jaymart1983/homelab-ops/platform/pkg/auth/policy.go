package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	defaultPolicyRefreshInterval = 30 * time.Second
	defaultPolicyHTTPTimeout     = 3 * time.Second
	maxPolicyResponseBytes       = 1 << 20 // 1 MiB
)

// AuthPolicy mirrors the live central auth policy JSON served by Hub at AUTH_POLICY_HUB_URL.
// Pointer fields allow partial overrides so omitted toggles cleanly fall back to local .env config.
type AuthPolicy struct {
	AppSlug             string   `json:"app_slug"`
	AllowedEmails       []string `json:"allowed_emails"`
	PublicSignupEnabled *bool    `json:"public_signup_enabled,omitempty"`
	GoogleEnabled       *bool    `json:"google_enabled,omitempty"`
	EmailOTPEnabled     *bool    `json:"email_otp_enabled,omitempty"`
	PasswordAuthEnabled *bool    `json:"password_auth_enabled,omitempty"`
	PasskeyEnabled      *bool    `json:"passkey_enabled,omitempty"`
	UpdatedAt           string   `json:"updated_at"`
}

func cloneAuthPolicy(p *AuthPolicy) *AuthPolicy {
	if p == nil {
		return nil
	}
	cp := *p
	if p.AllowedEmails != nil {
		cp.AllowedEmails = append([]string(nil), p.AllowedEmails...)
	}
	if p.PublicSignupEnabled != nil {
		v := *p.PublicSignupEnabled
		cp.PublicSignupEnabled = &v
	}
	if p.GoogleEnabled != nil {
		v := *p.GoogleEnabled
		cp.GoogleEnabled = &v
	}
	if p.EmailOTPEnabled != nil {
		v := *p.EmailOTPEnabled
		cp.EmailOTPEnabled = &v
	}
	if p.PasswordAuthEnabled != nil {
		v := *p.PasswordAuthEnabled
		cp.PasswordAuthEnabled = &v
	}
	if p.PasskeyEnabled != nil {
		v := *p.PasskeyEnabled
		cp.PasskeyEnabled = &v
	}
	return &cp
}

func (s *Service) startPolicyConsumer() {
	if s.cfg == nil || s.cfg.AuthPolicyHubURL == "" {
		return
	}
	if s.policyClient == nil {
		s.policyClient = &http.Client{Timeout: defaultPolicyHTTPTimeout}
	}
	s.policyStopCh = make(chan struct{})
	stopCh := s.policyStopCh

	go func() {
		// Non-blocking startup fetch with short 3s timeout; fail-safe on Hub downtime.
		ctx, cancel := context.WithTimeout(context.Background(), defaultPolicyHTTPTimeout)
		_, _ = s.RefreshAuthPolicy(ctx)
		cancel()

		ticker := time.NewTicker(defaultPolicyRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				reqCtx, reqCancel := context.WithTimeout(context.Background(), defaultPolicyHTTPTimeout)
				_, _ = s.RefreshAuthPolicy(reqCtx)
				reqCancel()
			}
		}
	}()
}

// Stop terminates any background central auth policy refresh goroutine.
func (s *Service) Stop() {
	s.policyStopOnce.Do(func() {
		if s.policyStopCh != nil {
			close(s.policyStopCh)
		}
	})
}

// Close is an alias for Stop to satisfy io.Closer-style shutdown hooks.
func (s *Service) Close() {
	s.Stop()
}

// SetPolicyHTTPClient overrides the HTTP client used to fetch live auth policy from Hub (useful in tests).
func (s *Service) SetPolicyHTTPClient(c *http.Client) {
	if c == nil {
		return
	}
	s.policyMu.Lock()
	s.policyClient = c
	s.policyMu.Unlock()
}

// CachedAuthPolicy returns a copy of the currently cached live AuthPolicy, or nil if none has been fetched.
func (s *Service) CachedAuthPolicy() *AuthPolicy {
	s.policyMu.RLock()
	defer s.policyMu.RUnlock()
	return cloneAuthPolicy(s.livePolicy)
}

// RefreshAuthPolicy fetches the latest AuthPolicy from AUTH_POLICY_HUB_URL synchronously.
// On any error, any previously cached policy is preserved untouched (fail-safe).
func (s *Service) RefreshAuthPolicy(ctx context.Context) (*AuthPolicy, error) {
	if s.cfg == nil || s.cfg.AuthPolicyHubURL == "" {
		return nil, errors.New("auth policy hub URL is not configured")
	}

	s.policyMu.RLock()
	client := s.policyClient
	s.policyMu.RUnlock()
	if client == nil {
		client = &http.Client{Timeout: defaultPolicyHTTPTimeout}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.AuthPolicyHubURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if s.cfg.AuthPolicyToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.AuthPolicyToken)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("policy hub returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPolicyResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxPolicyResponseBytes {
		return nil, errors.New("policy response exceeds maximum size")
	}

	var parsed AuthPolicy
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("invalid policy JSON: %w", err)
	}

	var allowedSet map[string]struct{}
	if parsed.AllowedEmails != nil {
		allowedSet = make(map[string]struct{}, len(parsed.AllowedEmails)+len(s.cfg.AdminEmails))
		for _, raw := range parsed.AllowedEmails {
			e := strings.ToLower(strings.TrimSpace(raw))
			if e != "" {
				allowedSet[e] = struct{}{}
			}
		}
		// Always merge configured AdminEmails so admins can never lock themselves out.
		for adminEmail := range s.cfg.AdminEmails {
			allowedSet[adminEmail] = struct{}{}
		}
	}

	stored := cloneAuthPolicy(&parsed)
	s.policyMu.Lock()
	s.livePolicy = stored
	s.liveAllowedSet = allowedSet
	s.policyMu.Unlock()

	return cloneAuthPolicy(stored), nil
}

// IsEmailAllowed checks whether email is permitted to sign in, using the live cached Hub policy
// when loaded (merged with AdminEmails so admins can never lock themselves out) and falling back
// seamlessly to local cfg.IsAllowedEmail when Hub policy is unset or unavailable.
func (s *Service) IsEmailAllowed(email string) bool {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return false
	}
	if s.cfg.IsAdminEmail(norm) {
		return true
	}
	s.policyMu.RLock()
	set := s.liveAllowedSet
	s.policyMu.RUnlock()
	if set != nil {
		_, ok := set[norm]
		return ok
	}
	return s.cfg.IsAllowedEmail(norm)
}

// PublicSignupEnabled reports whether open self-registration is active under live policy or local config,
// enforcing Turnstile presence in production.
func (s *Service) PublicSignupEnabled() bool {
	enabled := s.cfg.AllowPublicSignup
	s.policyMu.RLock()
	if s.livePolicy != nil && s.livePolicy.PublicSignupEnabled != nil {
		enabled = *s.livePolicy.PublicSignupEnabled
	}
	s.policyMu.RUnlock()
	if enabled && !s.cfg.DevLogin && !s.cfg.TurnstileEnabled() {
		return false
	}
	return enabled
}

// GoogleEnabled reports whether Sign in with Google is active under live policy or local config,
// respecting underlying OIDC client prerequisites in production.
func (s *Service) GoogleEnabled() bool {
	if !s.cfg.DevLogin && (s.cfg.GoogleClientID == "" || s.cfg.GoogleClientSecret == "") {
		return false
	}
	enabled := s.cfg.GoogleAuthEnabled
	s.policyMu.RLock()
	if s.livePolicy != nil && s.livePolicy.GoogleEnabled != nil {
		enabled = *s.livePolicy.GoogleEnabled
	}
	s.policyMu.RUnlock()
	return enabled
}

func (s *Service) emailOTPFlagEnabled() bool {
	enabled := s.cfg.EmailOTPEnabled
	s.policyMu.RLock()
	if s.livePolicy != nil && s.livePolicy.EmailOTPEnabled != nil {
		enabled = *s.livePolicy.EmailOTPEnabled
	}
	s.policyMu.RUnlock()
	return enabled
}

// EmailOTPEnabled reports whether passwordless email OTP authentication is active.
func (s *Service) EmailOTPEnabled() bool {
	return s.emailOTPFlagEnabled() && s.emailSender != nil
}

// PasswordAuthEnabled reports whether opt-in email/password auth is active under live policy or local config,
// enforcing Turnstile presence in production.
func (s *Service) PasswordAuthEnabled() bool {
	enabled := s.cfg.PasswordAuthEnabled
	s.policyMu.RLock()
	if s.livePolicy != nil && s.livePolicy.PasswordAuthEnabled != nil {
		enabled = *s.livePolicy.PasswordAuthEnabled
	}
	s.policyMu.RUnlock()
	if enabled && !s.cfg.DevLogin && !s.cfg.TurnstileEnabled() {
		return false
	}
	return enabled
}

// PasskeyEnabled reports whether discoverable WebAuthn passkey authentication is active.
func (s *Service) PasskeyEnabled() bool {
	if s.webauthn == nil {
		return false
	}
	enabled := s.cfg.PasskeyEnabled
	s.policyMu.RLock()
	if s.livePolicy != nil && s.livePolicy.PasskeyEnabled != nil {
		enabled = *s.livePolicy.PasskeyEnabled
	}
	s.policyMu.RUnlock()
	return enabled
}

// HandlePolicyRefresh serves POST /internal/auth/policy-refresh.
// When AUTH_POLICY_TOKEN is set, requires Authorization: Bearer <AUTH_POLICY_TOKEN> (constant-time).
// Triggers an immediate synchronous policy fetch from AUTH_POLICY_HUB_URL.
func (s *Service) HandlePolicyRefresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.AuthPolicyToken != "" {
		authz := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(authz, prefix) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		got := strings.TrimSpace(strings.TrimPrefix(authz, prefix))
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.AuthPolicyToken)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
	}

	if s.cfg.AuthPolicyHubURL == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"configured": false,
			"updated_at": "",
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), defaultPolicyHTTPTimeout)
	defer cancel()
	p, err := s.RefreshAuthPolicy(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "policy_refresh_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.policy.refreshed", "", "", map[string]any{"updated_at": p.UpdatedAt})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"updated_at": p.UpdatedAt,
	})
}
