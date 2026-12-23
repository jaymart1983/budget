package mcp

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

const pinnedClaudeCIMD = "https://claude.ai/oauth/mcp-oauth-client-metadata"

var consentTmpl = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark">
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<link rel="icon" href="/favicon.ico" sizes="any">
<link rel="apple-touch-icon" href="/apple-touch-icon.png">
<title>Authorize {{.AppName}}</title>
<style>
:root { color-scheme: light dark; font-family: system-ui, -apple-system, sans-serif; }
body { margin: 0; min-height: 100dvh; display: grid; place-items: center; padding: 16px;
       background: light-dark(#f4f5f7, #0b1220); color: light-dark(#111827, #f1f5f9); }
.card { width: 100%; max-width: 440px; border-radius: 14px; padding: 24px;
        background: light-dark(#ffffff, #131c2e); border: 1px solid light-dark(#d1d5db, #26344d);
        box-shadow: 0 12px 32px rgba(0,0,0,0.18); }
.head { display: flex; justify-content: space-between; align-items: center; gap: 12px; margin-bottom: 16px; }
.brand { display: flex; align-items: center; gap: 10px; min-width: 0; }
.logo { width: 28px; height: 28px; border-radius: 6px; object-fit: contain; flex-shrink: 0; }
.badge { font-size: 12px; padding: 4px 10px; border-radius: 999px;
         background: light-dark(#e6f4f1, #123330); color: light-dark(#0f5e56, #5eead4); }
.pill { display: inline-block; font-size: 12px; padding: 4px 10px; border-radius: 999px; margin: 8px 0;
        background: light-dark(#fef3c7, #3b2d0c); color: light-dark(#78350f, #fde68a); }
.meta { font-size: 14px; color: light-dark(#4b5563, #94a3b8); margin: 4px 0 16px; }
ul { padding-left: 20px; margin: 12px 0 20px; line-height: 1.5; }
.actions { display: grid; gap: 10px; }
button { min-height: 44px; border-radius: 10px; font-size: 15px; font-weight: 600; cursor: pointer; border: 1px solid transparent; }
.primary { background: light-dark(#0f766e, #2dd4bf); color: light-dark(#ffffff, #041b19); }
.secondary { background: transparent; color: inherit; border-color: light-dark(#cbd5e1, #334155); }
code { font-family: ui-monospace, monospace; font-size: 13px; }
</style>
</head>
<body>
<main class="card">
  <div class="head">
    <div class="brand">
      <img src="/logo.svg" alt="" width="28" height="28" class="logo">
      <strong>{{.AppName}}</strong>
    </div>
    <span class="badge">{{.UserEmail}}</span>
  </div>
  <h1 style="margin:0 0 6px;font-size:20px;">Connect {{.ClientName}}?</h1>
  <p class="meta">Redirect host: <code>{{.RedirectHost}}</code></p>
  {{if .IsPending}}<div class="pill">New connector — approving will register and connect this client</div>{{end}}
  <p style="margin:0;font-size:14px;font-weight:600;">Requested permissions:</p>
  <ul>
    {{range .ScopeDescriptions}}<li>{{.}}</li>{{end}}
  </ul>
  <form method="POST" action="/authorize" class="actions">
    <input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
    <input type="hidden" name="client_id" value="{{.ClientID}}">
    <input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
    <input type="hidden" name="state" value="{{.State}}">
    <input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
    <input type="hidden" name="code_challenge_method" value="S256">
    <input type="hidden" name="scope" value="{{.Scope}}">
    <input type="hidden" name="resource" value="{{.Resource}}">
    <button type="submit" name="decision" value="approve" class="primary">Approve &amp; Connect</button>
    <button type="submit" name="decision" value="deny" class="secondary">Deny</button>
  </form>
</main>
</body>
</html>`))

func (s *Server) handleProtectedResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 s.cfg.MCPResourceURL(),
		"resource_name":            s.cfg.AppName,
		"logo_uri":                 s.cfg.PublicOrigin + "/mcp-icon.png",
		"authorization_servers":    []string{s.cfg.PublicOrigin},
		"scopes_supported":         []string{ScopeRead, ScopeWrite},
		"bearer_methods_supported": []string{"header"},
	})
}

func (s *Server) handleAuthServerMetadata(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                s.cfg.PublicOrigin,
		"authorization_endpoint":                s.cfg.PublicOrigin + "/authorize",
		"token_endpoint":                        s.cfg.PublicOrigin + "/token",
		"registration_endpoint":                 s.cfg.PublicOrigin + "/register",
		"revocation_endpoint":                   s.cfg.PublicOrigin + "/revoke",
		"logo_uri":                              s.cfg.PublicOrigin + "/mcp-icon.png",
		"service_documentation":                 s.cfg.PublicOrigin,
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post", "client_secret_basic"},
		"scopes_supported":                      []string{ScopeRead, ScopeWrite},
	})
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.registerLimiter.Allow(security.ClientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited"})
		return
	}
	_ = s.store.PurgeExpiredPendingClients(r.Context())

	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_client_metadata"})
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 10 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_redirect_uri"})
		return
	}
	for _, ru := range req.RedirectURIs {
		if !isValidRedirectURI(ru) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_redirect_uri"})
			return
		}
	}

	name := strings.TrimSpace(req.ClientName)
	if name == "" {
		name = "MCP Client"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	authMethod := req.TokenEndpointAuthMethod
	if authMethod == "" {
		authMethod = "none"
	}

	cid, err := security.RandomToken(s.cfg.AppSlug+"_cli_", 18)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
		return
	}
	var rawSecret, secretHash string
	if authMethod == "client_secret_post" || authMethod == "client_secret_basic" {
		rawSecret, err = security.RandomToken(s.cfg.AppSlug+"_sec_", 32)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
			return
		}
		secretHash = security.HashToken(s.cfg.SessionKey, rawSecret)
	}
	exp := time.Now().UTC().Add(30 * time.Minute)
	client := &OAuthClient{
		ClientID:                cid,
		ClientName:              name,
		ClientSecretHash:        secretHash,
		RedirectURIs:            req.RedirectURIs,
		TokenEndpointAuthMethod: authMethod,
		RegistrationMode:        "dcr",
		Status:                  "pending",
		ExpiresAt:               &exp,
		CreatedAt:               time.Now().UTC(),
	}
	if err := s.store.CreateClient(r.Context(), client); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
		return
	}
	_ = s.authStore.RecordAudit(r.Context(), "mcp.client.registered", "", cid, map[string]any{"client_name": name, "status": "pending"})

	resp := map[string]any{
		"client_id":                  client.ClientID,
		"client_name":                client.ClientName,
		"redirect_uris":              client.RedirectURIs,
		"token_endpoint_auth_method": client.TokenEndpointAuthMethod,
		"status":                     client.Status,
	}
	if rawSecret != "" {
		resp["client_secret"] = rawSecret
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleAuthorizeGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, err := s.authSvc.AuthenticateRequest(r)
	if err != nil {
		next := r.URL.RequestURI()
		http.Redirect(w, r, "/auth/google/start?next="+url.QueryEscape(next), http.StatusFound)
		return
	}

	q := r.URL.Query()
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	challenge := q.Get("code_challenge")
	method := q.Get("code_challenge_method")
	state := q.Get("state")
	scope := strings.TrimSpace(q.Get("scope"))
	resource := strings.TrimSpace(q.Get("resource"))

	if q.Get("response_type") != "code" || method != "S256" || challenge == "" {
		http.Error(w, "Invalid OAuth 2.1 request (response_type=code and PKCE S256 required)", http.StatusBadRequest)
		return
	}
	if !s.isAllowedResource(resource) {
		http.Error(w, "Invalid resource audience", http.StatusBadRequest)
		return
	}
	client, err := s.resolveClient(r, clientID, redirectURI)
	if err != nil {
		http.Error(w, "Unknown or invalid OAuth client", http.StatusBadRequest)
		return
	}
	if !slices.Contains(client.RedirectURIs, redirectURI) {
		http.Error(w, "Redirect URI mismatch", http.StatusBadRequest)
		return
	}
	if scope == "" {
		scope = ScopeRead + " " + ScopeWrite
	}
	scopes := normalizeScopes(scope, user.Role == "admin")

	csrfTok, err := security.RandomToken("", 24)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.AppSlug + "_authz_csrf",
		Value:    security.HashToken(s.cfg.SessionKey, csrfTok),
		Path:     "/authorize",
		HttpOnly: true,
		Secure:   s.cfg.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})

	ru, _ := url.Parse(redirectURI)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = consentTmpl.Execute(w, map[string]any{
		"AppName":           s.cfg.AppName,
		"UserEmail":         user.Email,
		"ClientID":          client.ClientID,
		"ClientName":        client.ClientName,
		"RedirectURI":       redirectURI,
		"RedirectHost":      ru.Host,
		"IsPending":         client.Status == "pending",
		"ScopeDescriptions": describeScopes(scopes, s.cfg.AppName),
		"Scope":             strings.Join(scopes, " "),
		"State":             state,
		"CodeChallenge":     challenge,
		"Resource":          resource,
		"CSRFToken":         csrfTok,
	})
}

func (s *Server) handleAuthorizePost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, err := s.authSvc.AuthenticateRequest(r)
	if err != nil {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	csrfCookie, err := r.Cookie(s.cfg.AppSlug + "_authz_csrf")
	if err != nil || !security.EqualHash(csrfCookie.Value, security.HashToken(s.cfg.SessionKey, r.FormValue("csrf_token"))) {
		http.Error(w, "Invalid consent CSRF token", http.StatusForbidden)
		return
	}

	clientID := r.FormValue("client_id")
	redirectURI := r.FormValue("redirect_uri")
	state := r.FormValue("state")
	challenge := r.FormValue("code_challenge")
	scope := r.FormValue("scope")
	resource := r.FormValue("resource")
	decision := r.FormValue("decision")

	client, err := s.resolveClient(r, clientID, redirectURI)
	if err != nil || !slices.Contains(client.RedirectURIs, redirectURI) {
		http.Error(w, "Invalid client or redirect URI", http.StatusBadRequest)
		return
	}

	target, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, "Invalid redirect URI", http.StatusBadRequest)
		return
	}
	q := target.Query()
	if state != "" {
		q.Set("state", state)
	}

	if decision != "approve" {
		_ = s.authStore.RecordAudit(r.Context(), "mcp.consent.denied", user.ID, client.ClientID, nil)
		q.Set("error", "access_denied")
		target.RawQuery = q.Encode()
		http.Redirect(w, r, target.String(), http.StatusFound)
		return
	}

	if client.Status == "pending" {
		if err := s.store.ActivateClient(r.Context(), client.ClientID, user.ID); err != nil {
			http.Error(w, "Failed to activate client", http.StatusInternalServerError)
			return
		}
	}

	scopes := normalizeScopes(scope, user.Role == "admin")
	rawCode, err := security.RandomToken("", 32)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := s.store.PutAuthCode(r.Context(), &AuthCode{
		CodeHash:      security.HashToken(s.cfg.SessionKey, rawCode),
		ClientID:      client.ClientID,
		UserID:        user.ID,
		RedirectURI:   redirectURI,
		CodeChallenge: challenge,
		Scopes:        scopes,
		Resource:      resource,
		ExpiresAt:     time.Now().UTC().Add(5 * time.Minute),
	}); err != nil {
		http.Error(w, "Failed to issue auth code", http.StatusInternalServerError)
		return
	}
	_ = s.authStore.RecordAudit(r.Context(), "mcp.consent.approved", user.ID, client.ClientID, map[string]any{"scopes": scopes})

	q.Set("code", rawCode)
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	grantType := r.FormValue("grant_type")
	clientID, clientSecret, hasBasic := r.BasicAuth()
	if !hasBasic {
		clientID = r.FormValue("client_id")
		clientSecret = r.FormValue("client_secret")
	}

	client, err := s.store.GetClient(r.Context(), clientID)
	if err != nil || client.Status != "active" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
		return
	}
	if client.ClientSecretHash != "" {
		if !security.EqualHash(client.ClientSecretHash, security.HashToken(s.cfg.SessionKey, clientSecret)) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
			return
		}
	}

	switch grantType {
	case "authorization_code":
		code := r.FormValue("code")
		verifier := r.FormValue("code_verifier")
		redirectURI := r.FormValue("redirect_uri")
		ac, err := s.store.ConsumeAuthCode(r.Context(), security.HashToken(s.cfg.SessionKey, code))
		if err != nil || ac.ClientID != client.ClientID || ac.RedirectURI != redirectURI {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		if !security.VerifyPKCES256(verifier, ac.CodeChallenge) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		familyID := newID()
		s.mintAndWriteTokenPair(w, r, familyID, client.ClientID, ac.UserID, ac.Scopes, ac.Resource)
		_ = s.authStore.RecordAudit(r.Context(), "mcp.token.issued", ac.UserID, client.ClientID, nil)

	case "refresh_token":
		rawRT := r.FormValue("refresh_token")
		rt, err := s.store.GetOAuthTokenByHash(r.Context(), security.HashToken(s.cfg.SessionKey, rawRT))
		if err != nil || rt.TokenType != "refresh" || rt.ClientID != client.ClientID || rt.RevokedAt != nil || time.Now().After(rt.ExpiresAt) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		if hasGoogleOAuthRedirect(client.RedirectURIs) {
			s.mintAccessOnly(w, r, rt.FamilyID, client.ClientID, rt.UserID, rt.Scopes, rt.Resource)
			_ = s.authStore.RecordAudit(r.Context(), "mcp.token.refreshed", rt.UserID, client.ClientID, map[string]any{"non_rotating": true})
			return
		}
		alreadyUsed, err := s.store.MarkRefreshTokenUsed(r.Context(), rt.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
			return
		}
		if alreadyUsed {
			_ = s.store.RevokeTokenFamily(r.Context(), rt.FamilyID)
			_ = s.authStore.RecordAudit(r.Context(), "mcp.token.reuse_revoked", rt.UserID, client.ClientID, nil)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		s.mintAndWriteTokenPair(w, r, rt.FamilyID, client.ClientID, rt.UserID, rt.Scopes, rt.Resource)
		_ = s.authStore.RecordAudit(r.Context(), "mcp.token.refreshed", rt.UserID, client.ClientID, nil)

	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
	}
}

func (s *Server) mintAccessOnly(w http.ResponseWriter, r *http.Request, familyID, clientID, userID string, scopes []string, resource string) {
	rawAT, err := security.RandomToken(s.cfg.TokenPrefix("at"), 32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
		return
	}
	now := time.Now().UTC()
	if err := s.store.CreateOAuthToken(r.Context(), &OAuthToken{
		FamilyID:      familyID,
		TokenType:     "access",
		TokenHash:     security.HashToken(s.cfg.SessionKey, rawAT),
		DisplayPrefix: security.DisplayPrefix(rawAT),
		ClientID:      clientID,
		UserID:        userID,
		Scopes:        scopes,
		Resource:      resource,
		ExpiresAt:     now.Add(1 * time.Hour),
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
		return
	}
	_ = s.store.TouchClient(r.Context(), clientID)
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": rawAT,
		"token_type":   "Bearer",
		"expires_in":   3600,
		"scope":        strings.Join(scopes, " "),
	})
}

func hasGoogleOAuthRedirect(uris []string) bool {
	for _, raw := range uris {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		if strings.EqualFold(u.Hostname(), "oauth-redirect.googleusercontent.com") {
			return true
		}
	}
	return false
}

func (s *Server) mintAndWriteTokenPair(w http.ResponseWriter, r *http.Request, familyID, clientID, userID string, scopes []string, resource string) {
	rawAT, err := security.RandomToken(s.cfg.TokenPrefix("at"), 32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
		return
	}
	rawRT, err := security.RandomToken(s.cfg.TokenPrefix("rt"), 32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
		return
	}
	now := time.Now().UTC()
	if err := s.store.CreateOAuthToken(r.Context(), &OAuthToken{
		FamilyID:      familyID,
		TokenType:     "access",
		TokenHash:     security.HashToken(s.cfg.SessionKey, rawAT),
		DisplayPrefix: security.DisplayPrefix(rawAT),
		ClientID:      clientID,
		UserID:        userID,
		Scopes:        scopes,
		Resource:      resource,
		ExpiresAt:     now.Add(1 * time.Hour),
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
		return
	}
	if err := s.store.CreateOAuthToken(r.Context(), &OAuthToken{
		FamilyID:      familyID,
		TokenType:     "refresh",
		TokenHash:     security.HashToken(s.cfg.SessionKey, rawRT),
		DisplayPrefix: security.DisplayPrefix(rawRT),
		ClientID:      clientID,
		UserID:        userID,
		Scopes:        scopes,
		Resource:      resource,
		ExpiresAt:     now.Add(90 * 24 * time.Hour),
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error"})
		return
	}
	_ = s.store.TouchClient(r.Context(), clientID)

	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  rawAT,
		"token_type":    "Bearer",
		"expires_in":    3600,
		"refresh_token": rawRT,
		"scope":         strings.Join(scopes, " "),
	})
}

func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_ = r.ParseForm()
	if tok := strings.TrimSpace(r.FormValue("token")); tok != "" {
		_ = s.store.RevokeTokenByHash(r.Context(), security.HashToken(s.cfg.SessionKey, tok))
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) resolveClient(r *http.Request, clientID, redirectURI string) (*OAuthClient, error) {
	if client, err := s.store.GetClient(r.Context(), clientID); err == nil {
		if client.Status == "revoked" {
			return nil, ErrNotFound
		}
		return client, nil
	}
	// Mode B: Pinned CIMD (Claude).
	if clientID == pinnedClaudeCIMD && isValidRedirectURI(redirectURI) {
		c := &OAuthClient{
			ClientID:                pinnedClaudeCIMD,
			ClientName:              "Claude",
			RedirectURIs:            []string{redirectURI},
			TokenEndpointAuthMethod: "none",
			RegistrationMode:        "cimd",
			Status:                  "pending",
			CreatedAt:               time.Now().UTC(),
		}
		_ = s.store.CreateClient(r.Context(), c)
		return c, nil
	}
	return nil, ErrNotFound
}

func (s *Server) isAllowedResource(res string) bool {
	if res == "" {
		return true
	}
	trimmed := strings.TrimRight(res, "/")
	return strings.EqualFold(trimmed, s.cfg.PublicOrigin) || strings.EqualFold(trimmed, s.cfg.MCPResourceURL())
}

func isValidRedirectURI(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u.Host != ""
	case "http":
		h := strings.ToLower(u.Hostname())
		return h == "127.0.0.1" || h == "localhost"
	default:
		// Native client custom schemes (e.g. cursor://, antigravity://) without javascript/data.
		low := strings.ToLower(u.Scheme)
		return low != "javascript" && low != "data" && low != "vbscript" && low != "file"
	}
}

func normalizeScopes(raw string, isAdmin bool) []string {
	var out []string
	for _, s := range strings.Fields(raw) {
		switch {
		case s == ScopeRead || strings.HasSuffix(s, ":read"):
			if !slices.Contains(out, ScopeRead) {
				out = append(out, ScopeRead)
			}
		case s == ScopeWrite || strings.HasSuffix(s, ":write"):
			if !slices.Contains(out, ScopeWrite) {
				out = append(out, ScopeWrite)
			}
		case s == ScopeAdmin:
			if isAdmin && !slices.Contains(out, ScopeAdmin) {
				out = append(out, ScopeAdmin)
			}
		}
	}
	if len(out) == 0 {
		return []string{ScopeRead}
	}
	return out
}

func describeScopes(scopes []string, appName string) []string {
	var desc []string
	for _, sc := range scopes {
		switch sc {
		case ScopeRead:
			desc = append(desc, fmt.Sprintf("Read your %s data, search, and queries", appName))
		case ScopeWrite:
			desc = append(desc, fmt.Sprintf("Create and update records in %s", appName))
		case ScopeAdmin:
			desc = append(desc, fmt.Sprintf("Perform administrative actions in %s", appName))
		}
	}
	return desc
}
