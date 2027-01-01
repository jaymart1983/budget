package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

// SMSSender delivers transactional SMS verification codes for opt-in SMS OTP auth.
type SMSSender func(ctx context.Context, to, body string) error

// Service orchestrates Google OIDC sign-in, allowlist + sub pinning, browser sessions,
// cross-app Ed25519 SSO handoff, discoverable WebAuthn passkeys, Cloudflare Turnstile
// verification, and auth rate limiting.
type Service struct {
	cfg                  *config.Config
	store                Store
	verifier             OIDCVerifier
	authEndpoint         string
	ssoSigner            *SSOSigner
	ssoVerifier          *SSOVerifier
	disableJWKSRoute     bool
	turnstile            TurnstileVerifier
	startLimiter         *security.IPRateLimiter
	passwordIPLimiter    *security.IPRateLimiter
	passwordEmailLimiter *security.IPRateLimiter
	smsIPLimiter         *security.IPRateLimiter
	smsTargetLimiter     *security.IPRateLimiter
	emailSender          EmailSender
	smsSender            SMSSender
	webauthn             *webauthn.WebAuthn
	bootstrapMu          sync.Mutex
	policyMu             sync.RWMutex
	livePolicy           *AuthPolicy
	liveAllowedSet       map[string]struct{}
	policyClient         *http.Client
	policyStopCh         chan struct{}
	policyStopOnce       sync.Once
}

// NewService constructs an auth Service. If verifier is nil, GoogleOIDCVerifier is used.
func NewService(cfg *config.Config, store Store, verifier OIDCVerifier) *Service {
	if verifier == nil {
		verifier = NewGoogleOIDCVerifier(cfg.GoogleClientID, cfg.GoogleClientSecret)
	}
	svc := &Service{
		cfg:          cfg,
		store:        store,
		verifier:     verifier,
		authEndpoint: GoogleAuthEndpoint,
	}
	if cfg.SSOIssuerActive() {
		if signer, err := NewSSOSigner(cfg.PublicOrigin, cfg.SessionKey); err == nil {
			svc.ssoSigner = signer
		}
	}
	if len(cfg.SSOTrustedIssuers) > 0 {
		svc.ssoVerifier = NewSSOVerifier(cfg.PublicOrigin, cfg.SSOTrustedIssuers, NewMemoryJTIStore(), nil)
	}
	if cfg.TurnstileEnabled() {
		svc.turnstile = NewCloudflareTurnstileVerifier(cfg.TurnstileSecretKey, cfg.TurnstileVerifyURL, nil)
	}
	if cfg.AuthStartRateLimit > 0 {
		svc.startLimiter = security.NewIPRateLimiter(cfg.AuthStartRateLimit, time.Minute)
		svc.passwordIPLimiter = security.NewIPRateLimiter(cfg.AuthStartRateLimit, time.Minute)
		svc.passwordEmailLimiter = security.NewIPRateLimiter(10, time.Minute)
		smsIPLimit := cfg.AuthStartRateLimit
		if smsIPLimit > 10 {
			smsIPLimit = 10
		}
		svc.smsIPLimiter = security.NewIPRateLimiter(smsIPLimit, time.Minute)
		svc.smsTargetLimiter = security.NewIPRateLimiter(5, time.Minute)
	}
	if cfg.PublicOriginURL != nil && cfg.PublicOrigin != "" {
		if wa, err := newWebAuthnRP(cfg); err == nil {
			svc.webauthn = wa
		}
	}
	svc.startPolicyConsumer()
	return svc
}

// SetSMSSender configures the transactional SMS sender used for opt-in SMS OTP authentication.
func (s *Service) SetSMSSender(fn SMSSender) {
	s.smsSender = fn
}

// SMSOTPEnabled reports whether passwordless SMS OTP authentication is active.
func (s *Service) SMSOTPEnabled() bool {
	return s.cfg.SMSOTPEnabled && s.smsSender != nil
}

// TOTPEnabled reports whether optional RFC 6238 TOTP authenticator app MFA is enabled.
func (s *Service) TOTPEnabled() bool {
	return s.cfg.TOTPEnabled
}

// SSOSigner returns the active Ed25519 SSO handoff signer (or nil if outbound SSO is not enabled).
func (s *Service) SSOSigner() *SSOSigner { return s.ssoSigner }

// SSOVerifier returns the active Ed25519 SSO handoff verifier (or nil if no trusted issuers are configured).
func (s *Service) SSOVerifier() *SSOVerifier { return s.ssoVerifier }

// SetSSOSigner overrides the Ed25519 SSO handoff signer.
func (s *Service) SetSSOSigner(signer *SSOSigner) { s.ssoSigner = signer }

// SetSSOVerifier overrides the Ed25519 SSO handoff verifier (useful in tests or custom JTI stores).
func (s *Service) SetSSOVerifier(v *SSOVerifier) { s.ssoVerifier = v }

// SetDisableJWKSRoute prevents RegisterRoutes from mounting GET /.well-known/jwks.json
// when the host application serves a combined JWKS handler (e.g., SSO + MCP Gateway keys).
func (s *Service) SetDisableJWKSRoute(disable bool) { s.disableJWKSRoute = disable }

// SetTurnstileVerifier overrides the Cloudflare Turnstile verifier (useful in tests).
func (s *Service) SetTurnstileVerifier(v TurnstileVerifier) { s.turnstile = v }

// SetStartRateLimiter overrides the per-IP rate limiter on /auth/google/start and /auth/sso/handoff.
func (s *Service) SetStartRateLimiter(l *security.IPRateLimiter) { s.startLimiter = l }

// MintHandoffToken mints a short-lived single-use Ed25519 SSO handoff JWT for user targeting targetOrigin.
func (s *Service) MintHandoffToken(targetOrigin string, u *User, ttl time.Duration) (string, error) {
	if s.ssoSigner == nil || u == nil {
		return "", ErrInvalidToken
	}
	if !s.cfg.IsAllowedSSOTarget(targetOrigin) {
		return "", errors.New("sso target origin is not allowed")
	}
	return s.ssoSigner.MintHandoffToken(targetOrigin, u.GoogleSub, u.Email, u.DisplayName, ttl)
}

// RegisterRoutes mounts /auth/*, /api/me, and (when outbound SSO is enabled) /.well-known/jwks.json on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/google/start", s.HandleGoogleStart)
	mux.HandleFunc("POST /auth/google/start", s.HandleGoogleStart)
	mux.HandleFunc("GET /auth/google/callback", s.HandleGoogleCallback)
	mux.HandleFunc("GET /auth/sso/launch", s.HandleSSOLaunch)
	mux.HandleFunc("POST /auth/sso/launch", s.HandleSSOLaunch)
	mux.HandleFunc("GET /auth/sso/handoff", s.HandleSSOHandoff)
	mux.HandleFunc("POST /auth/sso/handoff", s.HandleSSOHandoff)
	mux.HandleFunc("GET /auth/config", s.HandleAuthConfig)
	mux.HandleFunc("POST /auth/password/register", s.HandlePasswordRegister)
	mux.HandleFunc("POST /auth/password/verify", s.HandlePasswordVerify)
	mux.HandleFunc("POST /auth/password/login", s.HandlePasswordLogin)
	mux.HandleFunc("POST /auth/password/forgot", s.HandlePasswordForgot)
	mux.HandleFunc("POST /auth/password/reset", s.HandlePasswordReset)
	mux.HandleFunc("POST /auth/passkey/login/begin", s.HandlePasskeyLoginBegin)
	mux.HandleFunc("POST /auth/passkey/login/finish", s.HandlePasskeyLoginFinish)
	mux.HandleFunc("POST /auth/otp/email/start", s.HandleEmailOTPStart)
	mux.HandleFunc("GET /auth/otp/email/verify", s.HandleEmailOTPVerify)
	mux.HandleFunc("POST /auth/otp/email/verify", s.HandleEmailOTPVerify)
	mux.HandleFunc("POST /auth/otp/sms/start", s.HandleSMSOTPStart)
	mux.HandleFunc("POST /auth/otp/sms/verify", s.HandleSMSOTPVerify)
	mux.HandleFunc("POST /auth/totp/login", s.HandleTOTPLogin)
	mux.HandleFunc("POST /auth/logout", s.HandleLogout)
	mux.HandleFunc("POST /auth/logout-all", s.RequireAuth(http.HandlerFunc(s.HandleLogoutAll)).ServeHTTP)
	mux.HandleFunc("GET /api/me", s.HandleMe)
	mux.HandleFunc("GET /api/me/profile", s.RequireAuth(http.HandlerFunc(s.HandleGetProfile)).ServeHTTP)
	mux.HandleFunc("PATCH /api/me/profile", s.RequireAuth(http.HandlerFunc(s.HandlePatchProfile)).ServeHTTP)
	mux.HandleFunc("POST /api/me/avatar", s.RequireAuth(http.HandlerFunc(s.HandleUploadAvatar)).ServeHTTP)
	mux.HandleFunc("DELETE /api/me/avatar", s.RequireAuth(http.HandlerFunc(s.HandleDeleteAvatar)).ServeHTTP)
	mux.HandleFunc("GET /api/me/passkeys", s.RequireAuth(http.HandlerFunc(s.HandleListPasskeys)).ServeHTTP)
	mux.HandleFunc("POST /api/me/passkeys/begin", s.RequireAuth(http.HandlerFunc(s.HandlePasskeyRegisterBegin)).ServeHTTP)
	mux.HandleFunc("POST /api/me/passkeys/finish", s.RequireAuth(http.HandlerFunc(s.HandlePasskeyRegisterFinish)).ServeHTTP)
	mux.HandleFunc("DELETE /api/me/passkeys/{id}", s.RequireAuth(http.HandlerFunc(s.HandleDeletePasskey)).ServeHTTP)
	mux.HandleFunc("POST /api/me/totp/begin", s.RequireAuth(http.HandlerFunc(s.HandleTOTPBegin)).ServeHTTP)
	mux.HandleFunc("POST /api/me/totp/confirm", s.RequireAuth(http.HandlerFunc(s.HandleTOTPConfirm)).ServeHTTP)
	mux.HandleFunc("DELETE /api/me/totp", s.RequireAuth(http.HandlerFunc(s.HandleTOTPDisable)).ServeHTTP)
	mux.HandleFunc("GET /api/me/security", s.RequireAuth(http.HandlerFunc(s.HandleMeSecurity)).ServeHTTP)
	mux.HandleFunc("POST /api/auth/invite", s.RequireAdmin(http.HandlerFunc(s.HandleAdminInvite)).ServeHTTP)
	mux.HandleFunc("POST /internal/auth/policy-refresh", s.HandlePolicyRefresh)
	mux.HandleFunc("GET /api/users/{id}/avatar", s.RequireAuth(http.HandlerFunc(s.HandleGetUserAvatar)).ServeHTTP)

	if s.ssoSigner != nil && !s.disableJWKSRoute {
		mux.HandleFunc("GET /.well-known/jwks.json", s.ssoSigner.HandleJWKS)
	}

	if s.cfg.DevLogin && config.IsLocalOrigin(s.cfg.PublicOriginURL) {
		mux.HandleFunc("POST /auth/dev/login", s.HandleDevLogin)
	}
}

// AuthenticateRequest resolves the current browser session cookie (if any) and returns the User.
func (s *Service) AuthenticateRequest(r *http.Request) (*User, error) {
	c, err := r.Cookie(s.cfg.SessionCookieName())
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return nil, ErrSessionNeeded
	}
	hash := security.HashToken(s.cfg.SessionKey, c.Value)
	sess, user, err := s.store.GetSessionByHash(r.Context(), hash)
	if err != nil {
		return nil, ErrSessionNeeded
	}
	// Sliding window refresh when older than 12h since last seen.
	if time.Since(sess.LastSeenAt) > 12*time.Hour {
		_ = s.store.TouchSession(r.Context(), sess.ID, time.Now().UTC().Add(s.cfg.SessionTTL()))
	}
	return user, nil
}

// RequireAuth middleware enforces an authenticated session cookie.
func (s *Service) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, err := s.AuthenticateRequest(r)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication_required"})
			return
		}
		next.ServeHTTP(w, r.WithContext(WithUser(r.Context(), u)))
	})
}

// RequireAdmin middleware enforces an authenticated admin session.
func (s *Service) RequireAdmin(next http.Handler) http.Handler {
	return s.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := UserFromContext(r.Context())
		if u == nil || u.Role != "admin" {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "admin_required"})
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// SignInRedirectURL returns the browser sign-in entry URL preserving next.
// When Cloudflare Turnstile is enabled, unauthenticated browsers are routed to
// "/?next=..." so SignInCard renders the Turnstile widget before posting to
// /auth/google/start; when Turnstile is disabled, it redirects straight to
// "/auth/google/start?next=...".
func (s *Service) SignInRedirectURL(next string) string {
	safeNext := unwrapSignInNextPath(next)
	if s.cfg.TurnstileEnabled() {
		return "/?next=" + url.QueryEscape(safeNext)
	}
	return "/auth/google/start?next=" + url.QueryEscape(safeNext)
}

// unwrapSignInNextPath normalizes a post-login next path and safely unwraps a single
// "/?next=..." or "/login?next=..." wrapper produced when an SPA forwards its own URL.
func unwrapSignInNextPath(raw string) string {
	safe := security.SafeNextPath(raw)
	u, err := url.Parse(safe)
	if err == nil && (u.Path == "/" || u.Path == "/login") {
		if inner := strings.TrimSpace(u.Query().Get("next")); inner != "" {
			return security.SafeNextPath(inner)
		}
	}
	return safe
}

func (s *Service) HandleGoogleStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.GoogleEnabled() {
		http.Error(w, "Sign in with Google is disabled for this app.", http.StatusForbidden)
		return
	}
	clientIP := security.ClientIP(r)
	if s.startLimiter != nil && !s.startLimiter.Allow(clientIP) {
		_ = s.store.RecordAudit(r.Context(), "auth.rate_limited", "", "", map[string]any{"path": "/auth/google/start"})
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Too many sign-in attempts. Please wait a minute and try again.", http.StatusTooManyRequests)
		return
	}

	nextRaw := r.URL.Query().Get("next")
	turnstileToken := strings.TrimSpace(r.URL.Query().Get("cf_turnstile_response"))
	if turnstileToken == "" {
		turnstileToken = strings.TrimSpace(r.URL.Query().Get("cf-turnstile-response"))
	}
	if turnstileToken == "" {
		turnstileToken = strings.TrimSpace(r.URL.Query().Get("turnstile_token"))
	}
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		if v := strings.TrimSpace(r.FormValue("next")); v != "" && nextRaw == "" {
			nextRaw = v
		}
		if turnstileToken == "" {
			turnstileToken = strings.TrimSpace(r.FormValue("cf-turnstile-response"))
		}
		if turnstileToken == "" {
			turnstileToken = strings.TrimSpace(r.FormValue("cf_turnstile_response"))
		}
		if turnstileToken == "" {
			turnstileToken = strings.TrimSpace(r.FormValue("turnstile_token"))
		}
	}

	nextPath := unwrapSignInNextPath(nextRaw)

	if s.cfg.TurnstileEnabled() {
		// Interactive GET navigations without a Turnstile token (e.g., direct links or
		// bookmarks) are sent back to SignInCard at /?next=... to solve Turnstile first,
		// while POST submissions with a missing token or any invalid/forged token fail closed.
		if r.Method == http.MethodGet && turnstileToken == "" {
			http.Redirect(w, r, "/?next="+url.QueryEscape(nextPath), http.StatusFound)
			return
		}
		if s.turnstile == nil || s.turnstile.Verify(r.Context(), turnstileToken, clientIP) != nil {
			_ = s.store.RecordAudit(r.Context(), "auth.turnstile.failed", "", "", map[string]any{"path": "/auth/google/start"})
			http.Error(w, "Human verification failed. Please complete the Turnstile check and try again.", http.StatusForbidden)
			return
		}
	}

	state, err := security.RandomToken("", 32)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	nonce, err := security.RandomToken("", 32)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	verifier, err := security.RandomToken("", 32)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	tx := &OIDCTransaction{
		StateHash:    security.HashToken(s.cfg.SessionKey, state),
		NonceHash:    security.HashToken(s.cfg.SessionKey, nonce),
		CodeVerifier: verifier,
		NextPath:     nextPath,
		ExpiresAt:    time.Now().UTC().Add(10 * time.Minute),
	}
	if err := s.store.PutOIDCTransaction(r.Context(), tx); err != nil {
		http.Error(w, "failed to start sign-in", http.StatusInternalServerError)
		return
	}

	// Store raw nonce in a short-lived HttpOnly cookie so callback can pass expectedNonce without persisting plaintext nonce.
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.AppSlug + "_oidc_n",
		Value:    nonce,
		Path:     "/auth/google/callback",
		HttpOnly: true,
		Secure:   s.cfg.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})

	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {s.cfg.GoogleClientID},
		"redirect_uri":          {s.cfg.CallbackURL()},
		"scope":                 {"openid email profile"},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {security.PKCEChallengeS256(verifier)},
		"code_challenge_method": {"S256"},
		"prompt":                {"select_account"},
	}
	http.Redirect(w, r, s.authEndpoint+"?"+q.Encode(), http.StatusFound)
}

func (s *Service) clearOIDCNonceCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.AppSlug + "_oidc_n",
		Value:    "",
		Path:     "/auth/google/callback",
		HttpOnly: true,
		Secure:   s.cfg.IsHTTPS(),
		MaxAge:   -1,
	})
}

func (s *Service) redirectAuthError(w http.ResponseWriter, r *http.Request, code string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/?auth_error="+code, http.StatusSeeOther)
}

func (s *Service) HandleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.GoogleEnabled() {
		s.clearOIDCNonceCookie(w)
		http.Error(w, "Sign in with Google is disabled for this app.", http.StatusForbidden)
		return
	}
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		s.clearOIDCNonceCookie(w)
		if _, authErr := s.AuthenticateRequest(r); authErr == nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.redirectAuthError(w, r, "cancelled")
		return
	}
	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	if state == "" || code == "" {
		s.clearOIDCNonceCookie(w)
		if _, authErr := s.AuthenticateRequest(r); authErr == nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.redirectAuthError(w, r, "state_expired")
		return
	}

	tx, err := s.store.ConsumeOIDCTransaction(r.Context(), security.HashToken(s.cfg.SessionKey, state))
	if err != nil {
		s.clearOIDCNonceCookie(w)
		if _, authErr := s.AuthenticateRequest(r); authErr == nil {
			// Duplicate callback (e.g. mobile PWA Custom Tab -> standalone handoff) after
			// Request #1 already established a valid session cookie.
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.redirectAuthError(w, r, "state_expired")
		return
	}

	nonceCookie, err := r.Cookie(s.cfg.AppSlug + "_oidc_n")
	if err != nil || !security.EqualHash(security.HashToken(s.cfg.SessionKey, nonceCookie.Value), tx.NonceHash) {
		s.clearOIDCNonceCookie(w)
		if _, authErr := s.AuthenticateRequest(r); authErr == nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.redirectAuthError(w, r, "nonce_failed")
		return
	}
	// Clear temporary nonce cookie.
	s.clearOIDCNonceCookie(w)

	claims, err := s.verifier.ExchangeAndVerify(r.Context(), code, tx.CodeVerifier, s.cfg.CallbackURL(), nonceCookie.Value)
	if err != nil {
		_ = s.store.RecordAudit(r.Context(), "auth.google.failed", "", "", map[string]any{"reason": "oidc_verify_failed"})
		s.redirectAuthError(w, r, "verify_failed")
		return
	}

	user, err := s.resolveOrBindUser(r.Context(), claims)
	if err != nil {
		if errors.Is(err, ErrEmailDenied) || errors.Is(err, ErrUserInactive) {
			_ = s.store.RecordAudit(r.Context(), "auth.google.denied", "", "", map[string]any{"email": claims.Email})
			s.redirectAuthError(w, r, "denied")
			return
		}
		s.redirectAuthError(w, r, "verify_failed")
		return
	}

	if err := s.issueSessionCookie(w, r, user); err != nil {
		s.redirectAuthError(w, r, "verify_failed")
		return
	}
	_ = s.store.RecordAudit(r.Context(), "auth.google.success", user.ID, "", map[string]any{"role": user.Role})
	http.Redirect(w, r, security.SafeNextPath(tx.NextPath), http.StatusSeeOther)
}

// ResolveFederatedUser resolves or binds a user from a verified federated identity assertion
// (such as a trusted MCP Gateway Ed25519 JWT carrying the user's immutable Google sub and email),
// enforcing the exact same allowlist, active status, and sub-pinning rules as Google OIDC.
func (s *Service) ResolveFederatedUser(ctx context.Context, sub, email, displayName string) (*User, error) {
	sub = strings.TrimSpace(sub)
	email = strings.ToLower(strings.TrimSpace(email))
	if sub == "" || email == "" {
		return nil, ErrInvalidToken
	}
	return s.resolveOrBindUser(ctx, &OIDCClaims{
		Sub:           sub,
		Email:         email,
		EmailVerified: true,
		Name:          strings.TrimSpace(displayName),
	})
}

func (s *Service) resolveOrBindUser(ctx context.Context, claims *OIDCClaims) (*User, error) {
	defaultRole := s.cfg.EffectiveDefaultUserRole()
	isAdmin := s.cfg.IsAdminEmail(claims.Email)

	// 1. Lookup by immutable Google sub first.
	if u, err := s.store.GetUserBySub(ctx, claims.Sub); err == nil {
		if !u.Active {
			return nil, ErrUserInactive
		}
		u.Email = claims.Email
		if claims.Name != "" && u.DisplayName == "" {
			u.DisplayName = claims.Name
		}
		if claims.Picture != "" {
			u.AvatarURL = claims.Picture
		}
		if isAdmin {
			u.Role = "admin"
		} else if strings.TrimSpace(u.Role) == "" {
			u.Role = defaultRole
		}
		return s.store.UpsertUser(ctx, u)
	}

	// 2. First login for this sub: verify allowlist unless opt-in public signup is enabled
	//    for a Google-verified email address.
	if !s.IsEmailAllowed(claims.Email) {
		if !s.PublicSignupEnabled() || !claims.EmailVerified {
			return nil, ErrEmailDenied
		}
	}

	// 3. Link an existing pre-provisioned user row by email, preserving any admin-assigned role.
	if existing, err := s.store.GetUserByEmail(ctx, claims.Email); err == nil {
		if !existing.Active {
			return nil, ErrUserInactive
		}
		existing.GoogleSub = claims.Sub
		if claims.Name != "" && existing.DisplayName == "" {
			existing.DisplayName = claims.Name
		}
		if claims.Picture != "" {
			existing.AvatarURL = claims.Picture
		}
		if isAdmin {
			existing.Role = "admin"
		} else if strings.TrimSpace(existing.Role) == "" {
			existing.Role = defaultRole
		}
		return s.store.UpsertUser(ctx, existing)
	}

	// 4. Brand-new user: atomically bootstrap first user as admin (if store is empty),
	//    otherwise strictly assign DefaultUserRole unless explicitly listed in AUTH_ADMIN_EMAILS.
	candidate := &User{
		GoogleSub:   claims.Sub,
		Email:       claims.Email,
		DisplayName: claims.Name,
		AvatarURL:   claims.Picture,
		Active:      true,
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

func (s *Service) issueSessionCookie(w http.ResponseWriter, r *http.Request, u *User) error {
	rawToken, err := security.RandomToken("", 32)
	if err != nil {
		return err
	}
	expiresAt := time.Now().UTC().Add(s.cfg.SessionTTL())
	sess := &Session{
		UserID:    u.ID,
		TokenHash: security.HashToken(s.cfg.SessionKey, rawToken),
		UserAgent: r.UserAgent(),
		ExpiresAt: expiresAt,
	}
	if err := s.store.CreateSession(r.Context(), sess); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.SessionCookieName(),
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
		Expires:  expiresAt,
		MaxAge:   int(s.cfg.SessionTTL().Seconds()),
	})
	return nil
}

func (s *Service) HandleLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if c, err := r.Cookie(s.cfg.SessionCookieName()); err == nil && c.Value != "" {
		_ = s.store.RevokeSession(r.Context(), security.HashToken(s.cfg.SessionKey, c.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.SessionCookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) HandleLogoutAll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, _ := UserFromContext(r.Context())
	if err := s.store.RevokeAllUserSessions(r.Context(), u.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "revoke_failed"})
		return
	}
	_ = s.store.RecordAudit(r.Context(), "auth.logout_all", u.ID, "", nil)
	s.HandleLogout(w, r)
}

// HandleSSOLaunch mints a short-lived single-use Ed25519 handoff token for an authenticated
// user navigating to another federated app listed in AUTH_SSO_APPS or AUTH_SSO_ALLOWED_TARGETS.
// GET /auth/sso/launch?app=<slug>&next=/path (or ?target=https://app.example.com&next=/path)
// redirects directly to <target>/auth/sso/handoff?token=<jwt>&next=<path>.
// POST /auth/sso/launch accepts JSON {"app":"<slug>","target":"...","next":"/"} and returns
// {"redirect_url":"...","expires_in":45}.
func (s *Service) HandleSSOLaunch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.ssoSigner == nil {
		http.Error(w, "SSO handoff issuer is not enabled", http.StatusNotFound)
		return
	}

	user, err := s.AuthenticateRequest(r)
	if err != nil {
		if r.Method == http.MethodPost {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication_required"})
			return
		}
		http.Redirect(w, r, s.SignInRedirectURL(r.URL.RequestURI()), http.StatusFound)
		return
	}

	var appSlug, target, nextPath string
	if r.Method == http.MethodPost {
		var body struct {
			App    string `json:"app"`
			Target string `json:"target"`
			Next   string `json:"next"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
			return
		}
		appSlug = strings.ToLower(strings.TrimSpace(body.App))
		target = strings.TrimRight(strings.TrimSpace(body.Target), "/")
		nextPath = security.SafeNextPath(body.Next)
	} else {
		appSlug = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("app")))
		target = strings.TrimRight(strings.TrimSpace(r.URL.Query().Get("target")), "/")
		nextPath = security.SafeNextPath(r.URL.Query().Get("next"))
	}

	if appSlug != "" {
		appCfg, ok := s.cfg.LookupSSOApp(appSlug)
		if !ok {
			if r.Method == http.MethodPost {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "sso_app_not_allowed"})
				return
			}
			http.Error(w, "SSO target app is not configured", http.StatusForbidden)
			return
		}
		target = appCfg.Origin
	}

	if target == "" || !s.cfg.IsAllowedSSOTarget(target) {
		if r.Method == http.MethodPost {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "sso_target_not_allowed"})
			return
		}
		http.Error(w, "SSO target origin is not allowed", http.StatusForbidden)
		return
	}

	token, err := s.MintHandoffToken(target, user, defaultSSOHandoffTTL)
	if err != nil {
		if r.Method == http.MethodPost {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "sso_mint_failed"})
			return
		}
		http.Error(w, "Failed to mint SSO handoff token", http.StatusInternalServerError)
		return
	}

	q := url.Values{
		"token": {token},
		"next":  {nextPath},
	}
	redirectURL := target + "/auth/sso/handoff?" + q.Encode()
	_ = s.store.RecordAudit(r.Context(), "auth.sso.launch", user.ID, "", map[string]any{"target": target})

	if r.Method == http.MethodPost {
		writeJSON(w, http.StatusOK, map[string]any{
			"redirect_url": redirectURL,
			"expires_in":   int(defaultSSOHandoffTTL.Seconds()),
		})
		return
	}
	http.Redirect(w, r, redirectURL, http.StatusFound)
}

// HandleSSOHandoff verifies an incoming single-use Ed25519 SSO handoff JWT from a trusted
// issuer, enforces this app's own AUTH_ALLOWED_EMAILS + immutable google_sub pinning via
// ResolveFederatedUser, issues the normal __Host-<app>_session cookie, and redirects to next.
func (s *Service) HandleSSOHandoff(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.ssoVerifier == nil {
		http.Error(w, "SSO handoff is not configured for this app", http.StatusNotFound)
		return
	}

	clientIP := security.ClientIP(r)
	if s.startLimiter != nil && !s.startLimiter.Allow(clientIP) {
		_ = s.store.RecordAudit(r.Context(), "auth.rate_limited", "", "", map[string]any{"path": "/auth/sso/handoff"})
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Too many authentication attempts. Please wait a minute and try again.", http.StatusTooManyRequests)
		return
	}

	var rawToken, nextRaw string
	if r.Method == http.MethodPost {
		ct := strings.ToLower(r.Header.Get("Content-Type"))
		if strings.Contains(ct, "application/json") {
			var body struct {
				Token string `json:"token"`
				Next  string `json:"next"`
			}
			_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body)
			rawToken = strings.TrimSpace(body.Token)
			nextRaw = body.Next
		} else {
			_ = r.ParseForm()
			rawToken = strings.TrimSpace(r.FormValue("token"))
			nextRaw = r.FormValue("next")
		}
	} else {
		rawToken = strings.TrimSpace(r.URL.Query().Get("token"))
		nextRaw = r.URL.Query().Get("next")
	}

	if rawToken == "" {
		http.Error(w, "Missing SSO handoff token", http.StatusBadRequest)
		return
	}

	claims, err := s.ssoVerifier.VerifyHandoffToken(r.Context(), rawToken)
	if err != nil {
		reason := "invalid_token"
		if errors.Is(err, ErrTokenReplayed) {
			reason = "token_replayed"
		} else if errors.Is(err, ErrUntrustedIssuer) {
			reason = "untrusted_issuer"
		}
		_ = s.store.RecordAudit(r.Context(), "auth.sso.failed", "", "", map[string]any{"reason": reason})
		http.Error(w, "SSO handoff verification failed", http.StatusUnauthorized)
		return
	}

	user, err := s.ResolveFederatedUser(r.Context(), claims.Subject, claims.Email, claims.Name)
	if err != nil {
		if errors.Is(err, ErrEmailDenied) || errors.Is(err, ErrUserInactive) {
			_ = s.store.RecordAudit(r.Context(), "auth.sso.denied", "", "", map[string]any{"email": claims.Email, "issuer": claims.Issuer})
			http.Error(w, "Access denied: this Google account is not allowlisted for this app.", http.StatusForbidden)
			return
		}
		http.Error(w, "Failed to sign in user", http.StatusInternalServerError)
		return
	}

	if err := s.issueSessionCookie(w, r, user); err != nil {
		http.Error(w, "Failed to create session", http.StatusInternalServerError)
		return
	}
	_ = s.store.RecordAudit(r.Context(), "auth.sso.success", user.ID, "", map[string]any{"issuer": claims.Issuer, "jti": claims.ID})
	http.Redirect(w, r, security.SafeNextPath(nextRaw), http.StatusSeeOther)
}

// HandleAuthConfig returns public, non-secret login UI configuration (including Turnstile site key
// when enabled) so SignInCard can render consistently without requiring an existing session.
func (s *Service) HandleAuthConfig(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	bi := config.BuildInfo()
	writeJSON(w, http.StatusOK, map[string]any{
		"app_slug":              s.cfg.AppSlug,
		"app_name":              s.cfg.AppName,
		"dev_login":             s.cfg.DevLogin,
		"turnstile_enabled":     s.cfg.TurnstileEnabled(),
		"turnstile_site_key":    s.cfg.TurnstileSiteKey,
		"sso_enabled":           s.ssoSigner != nil,
		"public_signup_enabled": s.PublicSignupEnabled(),
		"google_enabled":        s.GoogleEnabled(),
		"password_auth_enabled": s.PasswordAuthEnabled(),
		"passkey_enabled":       s.PasskeyEnabled(),
		"email_otp_enabled":     s.EmailOTPEnabled(),
		"sms_otp_enabled":       s.SMSOTPEnabled(),
		"totp_enabled":          s.TOTPEnabled(),
		"version":               bi.Version,
		"app_commit":            bi.AppCommit,
		"app_version":           bi.AppVersion,
		"platform_version":      bi.PlatformVersion,
	})
}

func (s *Service) HandleMe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	bi := config.BuildInfo()
	u, err := s.AuthenticateRequest(r)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated":         false,
			"app_slug":              s.cfg.AppSlug,
			"app_name":              s.cfg.AppName,
			"dev_login":             s.cfg.DevLogin,
			"turnstile_enabled":     s.cfg.TurnstileEnabled(),
			"turnstile_site_key":    s.cfg.TurnstileSiteKey,
			"sso_enabled":           s.ssoSigner != nil,
			"public_signup_enabled": s.PublicSignupEnabled(),
			"google_enabled":        s.GoogleEnabled(),
			"password_auth_enabled": s.PasswordAuthEnabled(),
			"passkey_enabled":       s.PasskeyEnabled(),
			"email_otp_enabled":     s.EmailOTPEnabled(),
			"sms_otp_enabled":       s.SMSOTPEnabled(),
			"totp_enabled":          s.TOTPEnabled(),
			"version":               bi.Version,
			"app_commit":            bi.AppCommit,
			"app_version":           bi.AppVersion,
			"platform_version":      bi.PlatformVersion,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":         true,
		"app_slug":              s.cfg.AppSlug,
		"app_name":              s.cfg.AppName,
		"dev_login":             s.cfg.DevLogin,
		"turnstile_enabled":     s.cfg.TurnstileEnabled(),
		"turnstile_site_key":    s.cfg.TurnstileSiteKey,
		"sso_enabled":           s.ssoSigner != nil,
		"public_signup_enabled": s.PublicSignupEnabled(),
		"google_enabled":        s.GoogleEnabled(),
		"password_auth_enabled": s.PasswordAuthEnabled(),
		"passkey_enabled":       s.PasskeyEnabled(),
		"email_otp_enabled":     s.EmailOTPEnabled(),
		"sms_otp_enabled":       s.SMSOTPEnabled(),
		"totp_enabled":          s.TOTPEnabled(),
		"version":               bi.Version,
		"app_commit":            bi.AppCommit,
		"app_version":           bi.AppVersion,
		"platform_version":      bi.PlatformVersion,
		"sso_apps":              s.cfg.SSOApps,
		"sso_targets":           s.cfg.SSOAllowedTargets,
		"profile_fields":        s.cfg.ProfileFields,
		"user":                  filterUserProfile(u, s.cfg.ProfileFields),
	})
}

// HandleDevLogin issues a session on localhost only when AUTH_DEV_LOGIN=1.
func (s *Service) HandleDevLogin(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.DevLogin || !config.IsLocalOrigin(s.cfg.PublicOriginURL) {
		http.Error(w, "dev login disabled", http.StatusNotFound)
		return
	}
	var body struct {
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if strings.TrimSpace(body.Email) == "" {
		body.Email = "dev@localhost"
	}
	if body.DisplayName == "" {
		body.DisplayName = "Local Developer"
	}
	if body.Role != "member" {
		body.Role = "admin"
	}
	u, err := s.store.UpsertUser(r.Context(), &User{
		GoogleSub:   "dev:" + strings.ToLower(body.Email),
		Email:       body.Email,
		DisplayName: body.DisplayName,
		Role:        body.Role,
		Active:      true,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "dev_login_failed"})
		return
	}
	if err := s.issueSessionCookie(w, r, u); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "session_failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": u})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
