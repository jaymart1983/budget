package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jaymart1983/modular-web-app-platform/pkg/config"
	"github.com/jaymart1983/modular-web-app-platform/pkg/security"
)

// Service orchestrates Google OIDC sign-in, allowlist + sub pinning, and browser sessions.
type Service struct {
	cfg          *config.Config
	store        Store
	verifier     OIDCVerifier
	authEndpoint string
}

// NewService constructs an auth Service. If verifier is nil, GoogleOIDCVerifier is used.
func NewService(cfg *config.Config, store Store, verifier OIDCVerifier) *Service {
	if verifier == nil {
		verifier = NewGoogleOIDCVerifier(cfg.GoogleClientID, cfg.GoogleClientSecret)
	}
	return &Service{
		cfg:          cfg,
		store:        store,
		verifier:     verifier,
		authEndpoint: GoogleAuthEndpoint,
	}
}

// RegisterRoutes mounts /auth/* and /api/me on mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/google/start", s.HandleGoogleStart)
	mux.HandleFunc("GET /auth/google/callback", s.HandleGoogleCallback)
	mux.HandleFunc("POST /auth/logout", s.HandleLogout)
	mux.HandleFunc("POST /auth/logout-all", s.RequireAuth(http.HandlerFunc(s.HandleLogoutAll)).ServeHTTP)
	mux.HandleFunc("GET /api/me", s.HandleMe)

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

func (s *Service) HandleGoogleStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	nextPath := security.SafeNextPath(r.URL.Query().Get("next"))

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

func (s *Service) HandleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		http.Error(w, "Sign-in cancelled or denied", http.StatusForbidden)
		return
	}
	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	if state == "" || code == "" {
		http.Error(w, "Missing state or code", http.StatusBadRequest)
		return
	}

	tx, err := s.store.ConsumeOIDCTransaction(r.Context(), security.HashToken(s.cfg.SessionKey, state))
	if err != nil {
		http.Error(w, "Invalid or expired sign-in state", http.StatusBadRequest)
		return
	}

	nonceCookie, err := r.Cookie(s.cfg.AppSlug + "_oidc_n")
	if err != nil || !security.EqualHash(security.HashToken(s.cfg.SessionKey, nonceCookie.Value), tx.NonceHash) {
		http.Error(w, "Sign-in nonce verification failed", http.StatusBadRequest)
		return
	}
	// Clear temporary nonce cookie.
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.AppSlug + "_oidc_n",
		Value:    "",
		Path:     "/auth/google/callback",
		HttpOnly: true,
		Secure:   s.cfg.IsHTTPS(),
		MaxAge:   -1,
	})

	claims, err := s.verifier.ExchangeAndVerify(r.Context(), code, tx.CodeVerifier, s.cfg.CallbackURL(), nonceCookie.Value)
	if err != nil {
		_ = s.store.RecordAudit(r.Context(), "auth.google.failed", "", "", map[string]any{"reason": "oidc_verify_failed"})
		http.Error(w, "Google authentication verification failed", http.StatusUnauthorized)
		return
	}

	user, err := s.resolveOrBindUser(r.Context(), claims)
	if err != nil {
		if errors.Is(err, ErrEmailDenied) || errors.Is(err, ErrUserInactive) {
			_ = s.store.RecordAudit(r.Context(), "auth.google.denied", "", "", map[string]any{"email": claims.Email})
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
	_ = s.store.RecordAudit(r.Context(), "auth.google.success", user.ID, "", map[string]any{"role": user.Role})
	http.Redirect(w, r, security.SafeNextPath(tx.NextPath), http.StatusSeeOther)
}

func (s *Service) resolveOrBindUser(ctx context.Context, claims *OIDCClaims) (*User, error) {
	// 1. Lookup by immutable Google sub first.
	if u, err := s.store.GetUserBySub(ctx, claims.Sub); err == nil {
		if !u.Active {
			return nil, ErrUserInactive
		}
		u.Email = claims.Email
		if claims.Name != "" {
			u.DisplayName = claims.Name
		}
		if claims.Picture != "" {
			u.AvatarURL = claims.Picture
		}
		if s.cfg.IsAdminEmail(claims.Email) {
			u.Role = "admin"
		}
		return s.store.UpsertUser(ctx, u)
	}

	// 2. First login for this sub: verify allowlist.
	if !s.cfg.IsAllowedEmail(claims.Email) {
		return nil, ErrEmailDenied
	}

	role := "member"
	if s.cfg.IsAdminEmail(claims.Email) {
		role = "admin"
	}

	if existing, err := s.store.GetUserByEmail(ctx, claims.Email); err == nil {
		if !existing.Active {
			return nil, ErrUserInactive
		}
		existing.GoogleSub = claims.Sub
		if claims.Name != "" {
			existing.DisplayName = claims.Name
		}
		if claims.Picture != "" {
			existing.AvatarURL = claims.Picture
		}
		existing.Role = role
		return s.store.UpsertUser(ctx, existing)
	}

	return s.store.UpsertUser(ctx, &User{
		GoogleSub:   claims.Sub,
		Email:       claims.Email,
		DisplayName: claims.Name,
		AvatarURL:   claims.Picture,
		Role:        role,
		Active:      true,
	})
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

func (s *Service) HandleMe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, err := s.AuthenticateRequest(r)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": false,
			"app_slug":      s.cfg.AppSlug,
			"app_name":      s.cfg.AppName,
			"dev_login":     s.cfg.DevLogin,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"app_slug":      s.cfg.AppSlug,
		"app_name":      s.cfg.AppName,
		"dev_login":     s.cfg.DevLogin,
		"user":          u,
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
