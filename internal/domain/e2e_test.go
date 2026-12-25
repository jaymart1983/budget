package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/db"
	"github.com/jaymart1983/homelab-ops/platform/pkg/jobs"
	"github.com/jaymart1983/homelab-ops/platform/pkg/mcp"
	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
	"github.com/jaymart1983/homelab-ops/platform/pkg/server"
	"github.com/jaymart1983/homelab-ops/platform/pkg/sse"
	"time"
)

// TestPythonFernetWireCompatibility verifies that a Fernet token encrypted by Python's
// budget/services/crypto.py decrypts identically in Go so existing Unraid ops.kv_settings
// secrets (SimpleFIN URL, Gemini API key) survive the Go cutover with zero re-entry.
func TestPythonFernetWireCompatibility(t *testing.T) {
	const (
		key   = "test-secret-key-for-fernet-compat-32bytes"
		token = "gAAAAABrK1VbsH4SNtAVNX-Hz6NssgdILrNagUpFKmmstCOeqMWrau95VQvqPbivHJRJQjmz17oOQW_Yy-IvsGYb_QjkDHze2FZ3vyLVQgcDYDqvpKJbJ_FVtN_xxCzezKClpW_2nwmO2TJ4CirxjhlDsrroXTEyjg=="
		want  = "https://<username>:<password>@bridge.example.invalid/simplefin"
	)
	got := DecryptSecret(token, key, true)
	if got != want {
		t.Fatalf("DecryptSecret(python token) = %q, want %q", got, want)
	}
}

func newTestConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":          "budget",
			"APP_NAME":          "Budget",
			"APP_PUBLIC_ORIGIN": "http://127.0.0.1:8080",
			"APP_SESSION_KEY":   strings.Repeat("b", 40),
			"AUTH_DEV_LOGIN":    "1",
			"AUTH_ADMIN_EMAILS": "admin@localhost",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

// TestBudgetServerRoutingAndMCPCompliance exercises route wiring, /healthz, auth guard,
// and full OAuth 2.1 + MCP compliance (including Gemini icons, ui:// resources, confidential DCR,
// and Gemini non-rotating refresh) without requiring PostgreSQL.
func TestBudgetServerRoutingAndMCPCompliance(t *testing.T) {
	cfg := newTestConfig(t)
	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	mcpStore := mcp.NewMemoryStore()
	mcpSrv := mcp.NewServer(cfg, mcpStore, authSvc, authStore)
	sched := jobs.NewScheduler(nil)

	dom := New(Deps{
		Cfg:        cfg,
		Auth:       authSvc,
		MCP:        mcpSrv,
		SSE:        sse.NewBroker(),
		Jobs:       sched,
		SecretKey:  string(cfg.SessionKey),
		UploadsDir: t.TempDir(),
	})

	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)
	sched.RegisterRoutes(mux, authSvc)
	dom.RegisterRoutes(mux)
	dom.RegisterMCP()
	dom.RegisterJobs()

	handler := server.NewHandler(server.Options{Config: cfg, Mux: mux})

	// 1. /healthz returns 200 ok unauthenticated with zero PII.
	recHealth := httptest.NewRecorder()
	handler.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/healthz", nil))
	if recHealth.Code != http.StatusOK || !strings.Contains(recHealth.Body.String(), `"ok"`) {
		t.Fatalf("/healthz failed: %d %s", recHealth.Code, recHealth.Body.String())
	}

	// 2. Domain routes require authentication.
	for _, ep := range []string{"/api/dashboard/summary", "/api/accounts", "/api/budget/main", "/api/income/summary", "/api/taxes/estimate"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+ep, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 on %s, got %d", ep, rec.Code)
		}
	}

	// 3. Unauthenticated /mcp returns 401 + WWW-Authenticate pointing to protected resource metadata.
	reqUnauth := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	reqUnauth.Host = "127.0.0.1:8080"
	recUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized || !strings.Contains(recUnauth.Header().Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/mcp") {
		t.Fatalf("expected 401 + WWW-Authenticate, got %d %q", recUnauth.Code, recUnauth.Header().Get("WWW-Authenticate"))
	}

	// 4. DNS rebinding check returns 421.
	reqEvil := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/mcp", strings.NewReader(`{}`))
	reqEvil.Host = "127.0.0.1:8080"
	reqEvil.Header.Set("Origin", "https://evil.example")
	recEvil := httptest.NewRecorder()
	handler.ServeHTTP(recEvil, reqEvil)
	if recEvil.Code != http.StatusMisdirectedRequest {
		t.Fatalf("expected 421 on bad origin, got %d", recEvil.Code)
	}

	// 5. Protected resource metadata includes resource_name=Budget and logo_uri=/mcp-icon.png.
	recPRM := httptest.NewRecorder()
	handler.ServeHTTP(recPRM, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/.well-known/oauth-protected-resource/mcp", nil))
	if recPRM.Code != http.StatusOK || !strings.Contains(recPRM.Body.String(), `"resource_name":"Budget"`) || !strings.Contains(recPRM.Body.String(), `/mcp-icon.png`) {
		t.Fatalf("unexpected PRM: %d %s", recPRM.Code, recPRM.Body.String())
	}

	// 6. Confidential DCR (Gemini-style redirect URI) mints client_secret and pending status.
	regBody := `{"client_name":"Gemini","redirect_uris":["https://oauth-redirect.googleusercontent.com/r/budget-test"],"token_endpoint_auth_method":"client_secret_post"}`
	recReg := httptest.NewRecorder()
	handler.ServeHTTP(recReg, httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/register", strings.NewReader(regBody)))
	if recReg.Code != http.StatusCreated {
		t.Fatalf("register failed: %d %s", recReg.Code, recReg.Body.String())
	}
	var reg struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Status       string `json:"status"`
	}
	_ = json.NewDecoder(recReg.Body).Decode(&reg)
	if reg.Status != "pending" || !strings.HasPrefix(reg.ClientID, "budget_cli_") || !strings.HasPrefix(reg.ClientSecret, "budget_sec_") {
		t.Fatalf("unexpected DCR response: %+v", reg)
	}

	// 7. Dev login + 1-click consent approval + PKCE S256 token exchange.
	recLogin := httptest.NewRecorder()
	handler.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/auth/dev/login", strings.NewReader(`{"email":"admin@localhost"}`)))
	if recLogin.Code != http.StatusOK {
		t.Fatalf("dev login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	sessionCookies := recLogin.Result().Cookies()

	verifier, _ := security.RandomToken("", 32)
	challenge := security.PKCEChallengeS256(verifier)
	redir := "https://oauth-redirect.googleusercontent.com/r/budget-test"
	authzURL := "http://127.0.0.1:8080/authorize?response_type=code&client_id=" + url.QueryEscape(reg.ClientID) +
		"&redirect_uri=" + url.QueryEscape(redir) +
		"&code_challenge=" + url.QueryEscape(challenge) +
		"&code_challenge_method=S256&scope=read+write&state=st1"
	reqAuthz := httptest.NewRequest(http.MethodGet, authzURL, nil)
	for _, c := range sessionCookies {
		reqAuthz.AddCookie(c)
	}
	recAuthz := httptest.NewRecorder()
	handler.ServeHTTP(recAuthz, reqAuthz)
	if recAuthz.Code != http.StatusOK || !strings.Contains(recAuthz.Body.String(), "Approve &amp; Connect") {
		t.Fatalf("consent page failed: %d", recAuthz.Code)
	}
	bodyStr := recAuthz.Body.String()
	marker := `name="csrf_token" value="`
	idx := strings.Index(bodyStr, marker)
	csrfVal := bodyStr[idx+len(marker) : idx+len(marker)+strings.Index(bodyStr[idx+len(marker):], `"`)]

	form := url.Values{
		"csrf_token":            {csrfVal},
		"client_id":             {reg.ClientID},
		"redirect_uri":          {redir},
		"state":                 {"st1"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {"read write"},
		"decision":              {"approve"},
	}
	reqApprove := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/authorize", strings.NewReader(form.Encode()))
	reqApprove.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqApprove.Header.Set("Origin", "http://127.0.0.1:8080")
	for _, c := range sessionCookies {
		reqApprove.AddCookie(c)
	}
	for _, c := range recAuthz.Result().Cookies() {
		reqApprove.AddCookie(c)
	}
	recApprove := httptest.NewRecorder()
	handler.ServeHTTP(recApprove, reqApprove)
	if recApprove.Code != http.StatusFound {
		t.Fatalf("approve failed: %d %s", recApprove.Code, recApprove.Body.String())
	}
	cbURL, _ := url.Parse(recApprove.Header().Get("Location"))
	code := cbURL.Query().Get("code")

	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {reg.ClientID},
		"client_secret": {reg.ClientSecret},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redir},
	}
	reqTok := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/token", strings.NewReader(tokForm.Encode()))
	reqTok.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recTok := httptest.NewRecorder()
	handler.ServeHTTP(recTok, reqTok)
	if recTok.Code != http.StatusOK {
		t.Fatalf("token exchange failed: %d %s", recTok.Code, recTok.Body.String())
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(recTok.Body).Decode(&tok)
	if !strings.HasPrefix(tok.AccessToken, "budget_at_") || !strings.HasPrefix(tok.RefreshToken, "budget_rt_") {
		t.Fatalf("unexpected token prefixes: %+v", tok)
	}

	// 8. MCP initialize returns serverInfo.name="Budget", icons, and io.modelcontextprotocol/ui.
	callMCP := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/mcp", bytes.NewBufferString(payload))
		req.Host = "127.0.0.1:8080"
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	recInit := callMCP(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	if recInit.Code != http.StatusOK || !strings.Contains(recInit.Body.String(), `"name":"Budget"`) || !strings.Contains(recInit.Body.String(), `/mcp-icon.png`) || !strings.Contains(recInit.Body.String(), `/logo.svg`) || !strings.Contains(recInit.Body.String(), `io.modelcontextprotocol/ui`) {
		t.Fatalf("unexpected initialize response: %d %s", recInit.Code, recInit.Body.String())
	}

	// 9. resources/list includes ui://budget/dashboard and tools/list includes get_app_guide + query_ledger_sql.
	recRes := callMCP(`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`)
	if recRes.Code != http.StatusOK || !strings.Contains(recRes.Body.String(), `ui://budget/dashboard`) {
		t.Fatalf("unexpected resources/list: %d %s", recRes.Code, recRes.Body.String())
	}
	recTools := callMCP(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if recTools.Code != http.StatusOK || !strings.Contains(recTools.Body.String(), `get_app_guide`) || !strings.Contains(recTools.Body.String(), `query_ledger_sql`) {
		t.Fatalf("unexpected tools/list: %d %s", recTools.Code, recTools.Body.String())
	}

	// 10. Gemini non-rotating refresh token succeeds twice in a row.
	for i := 0; i < 2; i++ {
		refForm := url.Values{
			"grant_type":    {"refresh_token"},
			"client_id":     {reg.ClientID},
			"client_secret": {reg.ClientSecret},
			"refresh_token": {tok.RefreshToken},
		}
		reqRef := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/token", strings.NewReader(refForm.Encode()))
		reqRef.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recRef := httptest.NewRecorder()
		handler.ServeHTTP(recRef, reqRef)
		if recRef.Code != http.StatusOK {
			t.Fatalf("Gemini non-rotating refresh #%d failed: %d %s", i+1, recRef.Code, recRef.Body.String())
		}
	}

	// 11. /revoke revokes the refresh token cleanly.
	revForm := url.Values{"token": {tok.RefreshToken}}
	reqRev := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/revoke", strings.NewReader(revForm.Encode()))
	reqRev.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recRev := httptest.NewRecorder()
	handler.ServeHTTP(recRev, reqRev)
	if recRev.Code != http.StatusOK {
		t.Fatalf("/revoke failed: %d", recRev.Code)
	}
}

type stubTurnstileVerifier struct {
	expected string
}

func (s stubTurnstileVerifier) Verify(_ context.Context, token, _ string) error {
	if strings.TrimSpace(token) != s.expected {
		return auth.ErrTurnstileFailed
	}
	return nil
}

// TestSSOHandoffAndTurnstileExemptions verifies platform/v0.8.0 Ed25519 cross-app SSO handoff,
// Cloudflare Turnstile enforcement on /auth/google/start, and strict exemption of MCP & OAuth
// machine endpoints (/mcp, /.well-known/*, /register, /token).
func TestSSOHandoffAndTurnstileExemptions(t *testing.T) {
	hubSigner, err := auth.NewSSOSigner("https://hub.example.com", []byte(strings.Repeat("h", 40)))
	if err != nil {
		t.Fatalf("NewSSOSigner(hub): %v", err)
	}
	evilSigner, err := auth.NewSSOSigner("https://evil.example.com", []byte(strings.Repeat("e", 40)))
	if err != nil {
		t.Fatalf("NewSSOSigner(evil): %v", err)
	}
	jwksSrv := httptest.NewServer(http.HandlerFunc(hubSigner.HandleJWKS))
	defer jwksSrv.Close()

	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":                 "budget",
			"APP_NAME":                 "Budget",
			"APP_PUBLIC_ORIGIN":        "https://budget.example.com",
			"APP_SESSION_KEY":          strings.Repeat("b", 40),
			"GOOGLE_CLIENT_ID":         "test-google-client-id",
			"GOOGLE_CLIENT_SECRET":     "test-google-client-secret",
			"AUTH_ALLOWED_EMAILS":      "admin@example.com,member@example.com",
			"AUTH_ADMIN_EMAILS":        "admin@example.com",
			"AUTH_SSO_TRUSTED_ISSUERS": "https://hub.example.com",
			"AUTH_SSO_APPS":            "hub=https://hub.example.com|Homelab HQ,budget=https://budget.example.com|Budget",
			"TURNSTILE_SITE_KEY":       "ts-site-key-test",
			"TURNSTILE_SECRET_KEY":     "ts-secret-key-test",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	authSvc.SSOVerifier().SetIssuerJWKSURL("https://hub.example.com", jwksSrv.URL)
	authSvc.SetTurnstileVerifier(stubTurnstileVerifier{expected: "valid-turnstile-token"})

	mcpStore := mcp.NewMemoryStore()
	mcpSrv := mcp.NewServer(cfg, mcpStore, authSvc, authStore)
	dom := New(Deps{
		Cfg:        cfg,
		Auth:       authSvc,
		MCP:        mcpSrv,
		SSE:        sse.NewBroker(),
		Jobs:       jobs.NewScheduler(nil),
		SecretKey:  string(cfg.SessionKey),
		UploadsDir: t.TempDir(),
	})

	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)
	dom.RegisterRoutes(mux)
	dom.RegisterMCP()
	handler := server.NewHandler(server.Options{Config: cfg, Mux: mux})

	// 1. /auth/config advertises Turnstile + SSO and CSP permits challenges.cloudflare.com.
	recCfg := httptest.NewRecorder()
	handler.ServeHTTP(recCfg, httptest.NewRequest(http.MethodGet, "https://budget.example.com/auth/config", nil))
	if recCfg.Code != http.StatusOK {
		t.Fatalf("GET /auth/config failed: %d %s", recCfg.Code, recCfg.Body.String())
	}
	csp := recCfg.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "https://challenges.cloudflare.com") {
		t.Fatalf("expected Turnstile origin in CSP, got %q", csp)
	}
	if !strings.Contains(recCfg.Body.String(), `"turnstile_enabled":true`) || !strings.Contains(recCfg.Body.String(), `"turnstile_site_key":"ts-site-key-test"`) || !strings.Contains(recCfg.Body.String(), `"sso_enabled":true`) {
		t.Fatalf("unexpected /auth/config payload: %s", recCfg.Body.String())
	}

	// 2. Turnstile-safe /auth/google/start & /authorize routing (platform/v0.8.2):
	// Interactive GET /auth/google/start without token redirects to /?next=... for SignInCard;
	// unauthenticated GET /authorize redirects to /?next=/authorize...; POST without token or forged token fails closed (403).
	recStartGet := httptest.NewRecorder()
	handler.ServeHTTP(recStartGet, httptest.NewRequest(http.MethodGet, "https://budget.example.com/auth/google/start?next=/budget", nil))
	if recStartGet.Code != http.StatusFound || recStartGet.Header().Get("Location") != "/?next=%2Fbudget" {
		t.Fatalf("expected 302 -> /?next=%%2Fbudget on GET /auth/google/start without Turnstile token, got %d loc=%q", recStartGet.Code, recStartGet.Header().Get("Location"))
	}

	recAuthzUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recAuthzUnauth, httptest.NewRequest(http.MethodGet, "https://budget.example.com/authorize?response_type=code&client_id=test-client", nil))
	if recAuthzUnauth.Code != http.StatusFound || !strings.HasPrefix(recAuthzUnauth.Header().Get("Location"), "/?next=%2Fauthorize") {
		t.Fatalf("expected 302 -> /?next=%%2Fauthorize... on unauthenticated /authorize with Turnstile enabled, got %d loc=%q", recAuthzUnauth.Code, recAuthzUnauth.Header().Get("Location"))
	}

	recStartForged := httptest.NewRecorder()
	handler.ServeHTTP(recStartForged, httptest.NewRequest(http.MethodGet, "https://budget.example.com/auth/google/start?next=/budget&cf_turnstile_response=forged-token", nil))
	if recStartForged.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on forged Turnstile token, got %d", recStartForged.Code)
	}

	reqStartMissingPost := httptest.NewRequest(http.MethodPost, "https://budget.example.com/auth/google/start", strings.NewReader(url.Values{"next": {"/budget"}}.Encode()))
	reqStartMissingPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqStartMissingPost.Header.Set("Origin", "https://budget.example.com")
	recStartMissingPost := httptest.NewRecorder()
	handler.ServeHTTP(recStartMissingPost, reqStartMissingPost)
	if recStartMissingPost.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on POST /auth/google/start without Turnstile token, got %d", recStartMissingPost.Code)
	}

	startForm := url.Values{
		"next":                  {"/budget"},
		"cf-turnstile-response": {"valid-turnstile-token"},
	}
	reqStartOK := httptest.NewRequest(http.MethodPost, "https://budget.example.com/auth/google/start", strings.NewReader(startForm.Encode()))
	reqStartOK.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqStartOK.Header.Set("Origin", "https://budget.example.com")
	recStartOK := httptest.NewRecorder()
	handler.ServeHTTP(recStartOK, reqStartOK)
	if recStartOK.Code != http.StatusFound || !strings.HasPrefix(recStartOK.Header().Get("Location"), "https://accounts.google.com/") {
		t.Fatalf("expected 302 to Google OIDC with valid Turnstile token, got %d loc=%q", recStartOK.Code, recStartOK.Header().Get("Location"))
	}

	// 3. Machine & MCP endpoints are strictly exempt from Turnstile.
	for _, path := range []string{
		"/.well-known/oauth-protected-resource/mcp",
		"/.well-known/oauth-authorization-server",
		"/.well-known/jwks.json",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://budget.example.com"+path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s should be exempt from Turnstile, got %d %s", path, rec.Code, rec.Body.String())
		}
	}

	recReg := httptest.NewRecorder()
	handler.ServeHTTP(recReg, httptest.NewRequest(http.MethodPost, "https://budget.example.com/register",
		strings.NewReader(`{"client_name":"MCP Client","redirect_uris":["https://claude.ai/api/mcp/auth_callback"]}`)))
	if recReg.Code != http.StatusCreated {
		t.Fatalf("POST /register should be exempt from Turnstile, got %d %s", recReg.Code, recReg.Body.String())
	}

	reqTok := httptest.NewRequest(http.MethodPost, "https://budget.example.com/token",
		strings.NewReader(url.Values{"grant_type": {"authorization_code"}}.Encode()))
	reqTok.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recTok := httptest.NewRecorder()
	handler.ServeHTTP(recTok, reqTok)
	if recTok.Code == http.StatusForbidden {
		t.Fatalf("POST /token must not be blocked by Turnstile (got 403)")
	}

	reqMCP := httptest.NewRequest(http.MethodPost, "https://budget.example.com/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	reqMCP.Host = "budget.example.com"
	recMCP := httptest.NewRecorder()
	handler.ServeHTTP(recMCP, reqMCP)
	if recMCP.Code != http.StatusUnauthorized {
		t.Fatalf("POST /mcp should return 401 OAuth challenge (exempt from Turnstile), got %d", recMCP.Code)
	}

	// 4. Valid Ed25519 SSO handoff from trusted issuer establishes __Host-budget_session cookie.
	validToken, err := hubSigner.MintHandoffToken("https://budget.example.com", "google-sub-admin", "admin@example.com", "Admin User", 45*time.Second)
	if err != nil {
		t.Fatalf("MintHandoffToken: %v", err)
	}
	handoffForm := url.Values{"token": {validToken}, "next": {"/budget"}}
	reqHandoff := httptest.NewRequest(http.MethodPost, "https://budget.example.com/auth/sso/handoff", strings.NewReader(handoffForm.Encode()))
	reqHandoff.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqHandoff.Header.Set("Origin", "https://hub.example.com")
	recHandoff := httptest.NewRecorder()
	handler.ServeHTTP(recHandoff, reqHandoff)
	if recHandoff.Code != http.StatusSeeOther || recHandoff.Header().Get("Location") != "/budget" {
		t.Fatalf("expected 303 -> /budget on valid SSO handoff, got %d loc=%q body=%s", recHandoff.Code, recHandoff.Header().Get("Location"), recHandoff.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range recHandoff.Result().Cookies() {
		if c.Name == "__Host-budget_session" {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("expected __Host-budget_session cookie from SSO handoff")
	}

	// 5. Authenticated /api/me exposes sso_apps and /auth/sso/launch mints outbound handoff redirect.
	reqMe := httptest.NewRequest(http.MethodGet, "https://budget.example.com/api/me", nil)
	reqMe.AddCookie(sessionCookie)
	recMe := httptest.NewRecorder()
	handler.ServeHTTP(recMe, reqMe)
	if recMe.Code != http.StatusOK || !strings.Contains(recMe.Body.String(), `"authenticated":true`) || !strings.Contains(recMe.Body.String(), `"slug":"hub"`) {
		t.Fatalf("unexpected /api/me after SSO handoff: %d %s", recMe.Code, recMe.Body.String())
	}

	reqLaunch := httptest.NewRequest(http.MethodGet, "https://budget.example.com/auth/sso/launch?app=hub&next=/overview", nil)
	reqLaunch.AddCookie(sessionCookie)
	recLaunch := httptest.NewRecorder()
	handler.ServeHTTP(recLaunch, reqLaunch)
	if recLaunch.Code != http.StatusFound || !strings.HasPrefix(recLaunch.Header().Get("Location"), "https://hub.example.com/auth/sso/handoff?") {
		t.Fatalf("expected 302 outbound SSO launch to hub, got %d loc=%q", recLaunch.Code, recLaunch.Header().Get("Location"))
	}

	// 6. Replaying the same SSO handoff token is rejected with 401.
	reqReplay := httptest.NewRequest(http.MethodGet, "https://budget.example.com/auth/sso/handoff?token="+url.QueryEscape(validToken), nil)
	recReplay := httptest.NewRecorder()
	handler.ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed SSO handoff token, got %d", recReplay.Code)
	}

	// 7. Untrusted issuer is rejected with 401.
	evilToken, err := evilSigner.MintHandoffToken("https://budget.example.com", "google-sub-admin", "admin@example.com", "Admin User", 45*time.Second)
	if err != nil {
		t.Fatalf("MintHandoffToken(evil): %v", err)
	}
	recEvilIss := httptest.NewRecorder()
	handler.ServeHTTP(recEvilIss, httptest.NewRequest(http.MethodGet, "https://budget.example.com/auth/sso/handoff?token="+url.QueryEscape(evilToken), nil))
	if recEvilIss.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on untrusted issuer, got %d", recEvilIss.Code)
	}

	// 8. Non-allowlisted email from trusted issuer is rejected with 403.
	deniedToken, err := hubSigner.MintHandoffToken("https://budget.example.com", "google-sub-outsider", "outsider@example.com", "Outsider", 45*time.Second)
	if err != nil {
		t.Fatalf("MintHandoffToken(denied): %v", err)
	}
	recDenied := httptest.NewRecorder()
	handler.ServeHTTP(recDenied, httptest.NewRequest(http.MethodGet, "https://budget.example.com/auth/sso/handoff?token="+url.QueryEscape(deniedToken), nil))
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-allowlisted email via SSO handoff, got %d", recDenied.Code)
	}
}

var tinyTestPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
	0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
	0x42, 0x60, 0x82,
}

// TestProfileAvatarAndDefaultRole verifies platform/v0.9.1 first-user admin bootstrap,
// AUTH_DEFAULT_ROLE, toggleable AUTH_PROFILE_FIELDS (GET/PATCH /api/me/profile),
// and standardized avatar upload/serve/delete endpoints.
func TestProfileAvatarAndDefaultRole(t *testing.T) {
	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":             "budget",
			"APP_NAME":             "Budget",
			"APP_PUBLIC_ORIGIN":    "http://127.0.0.1:8080",
			"APP_SESSION_KEY":      strings.Repeat("b", 40),
			"AUTH_DEV_LOGIN":       "1",
			"AUTH_ALLOWED_EMAILS":  "first@example.com,second@example.com",
			"AUTH_DEFAULT_ROLE":    "member",
			"AUTH_PROFILE_FIELDS":  "about_me,phone,timezone",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)

	// 1. First user receives admin bootstrap role; second user receives AUTH_DEFAULT_ROLE=member.
	u1, err := authSvc.ResolveFederatedUser(context.Background(), "sub-first", "first@example.com", "First User")
	if err != nil {
		t.Fatalf("ResolveFederatedUser(first): %v", err)
	}
	if u1.Role != "admin" {
		t.Fatalf("expected first user to bootstrap as admin, got %q", u1.Role)
	}
	u2, err := authSvc.ResolveFederatedUser(context.Background(), "sub-second", "second@example.com", "Second User")
	if err != nil {
		t.Fatalf("ResolveFederatedUser(second): %v", err)
	}
	if u2.Role != "member" {
		t.Fatalf("expected second user to receive AUTH_DEFAULT_ROLE=member, got %q", u2.Role)
	}

	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	handler := server.NewHandler(server.Options{Config: cfg, Mux: mux})

	// 2. Sign in via dev login and test GET/PATCH /api/me/profile + POST/GET/DELETE /api/me/avatar.
	recLogin := httptest.NewRecorder()
	handler.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/auth/dev/login", strings.NewReader(`{"email":"first@example.com"}`)))
	if recLogin.Code != http.StatusOK {
		t.Fatalf("dev login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	cookies := recLogin.Result().Cookies()

	doAuth := func(method, path, ct string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, bytes.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	recProf := doAuth(http.MethodPatch, "/api/me/profile", "application/json",
		[]byte(`{"display_name":"Household Admin","profile":{"about_me":"Zero-based budgeter","timezone":"America/Denver"}}`))
	if recProf.Code != http.StatusOK || !strings.Contains(recProf.Body.String(), `"Household Admin"`) || !strings.Contains(recProf.Body.String(), `"America/Denver"`) {
		t.Fatalf("PATCH /api/me/profile failed: %d %s", recProf.Code, recProf.Body.String())
	}

	recUp := doAuth(http.MethodPost, "/api/me/avatar", "image/png", tinyTestPNG)
	if recUp.Code != http.StatusOK || !strings.Contains(recUp.Body.String(), `/api/users/`) {
		t.Fatalf("POST /api/me/avatar failed: %d %s", recUp.Code, recUp.Body.String())
	}
	var upResp struct {
		AvatarURL string `json:"avatar_url"`
	}
	_ = json.NewDecoder(recUp.Body).Decode(&upResp)

	recImg := doAuth(http.MethodGet, upResp.AvatarURL, "", nil)
	if recImg.Code != http.StatusOK || recImg.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET %s failed: %d ct=%q", upResp.AvatarURL, recImg.Code, recImg.Header().Get("Content-Type"))
	}

	recDel := doAuth(http.MethodDelete, "/api/me/avatar", "", nil)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/me/avatar failed: %d %s", recDel.Code, recDel.Body.String())
	}

	// 3. Mobile PWA OAuth callback recovery (platform/v0.9.2):
	// Unauthenticated expired/duplicate callback -> 303 /?auth_error=state_expired;
	// Already-authenticated duplicate callback -> 303 / (never traps standalone PWA on raw 400).
	recCbUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recCbUnauth, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/auth/google/callback?state=expired&code=abc", nil))
	if recCbUnauth.Code != http.StatusSeeOther || recCbUnauth.Header().Get("Location") != "/?auth_error=state_expired" {
		t.Fatalf("expected 303 /?auth_error=state_expired on expired unauth callback, got %d loc=%q", recCbUnauth.Code, recCbUnauth.Header().Get("Location"))
	}
	recCbAuth := doAuth(http.MethodGet, "/auth/google/callback?state=expired&code=abc", "", nil)
	if recCbAuth.Code != http.StatusSeeOther || recCbAuth.Header().Get("Location") != "/" {
		t.Fatalf("expected 303 / on duplicate callback while authenticated, got %d loc=%q", recCbAuth.Code, recCbAuth.Header().Get("Location"))
	}
}

// TestPostgresE2E runs full PostgreSQL 16 integration tests against migrated 0001..0016 schemas
// when TEST_DATABASE_URL is configured (automatically enabled in GitHub Actions CI).
func TestPostgresE2E(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL 16 E2E test")
	}
	roDSN := strings.TrimSpace(os.Getenv("TEST_READONLY_DATABASE_URL"))
	if roDSN == "" {
		roDSN = dsn
	}

	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("db.Open app pool: %v", err)
	}
	defer pool.Close()

	roPool, err := db.Open(ctx, roDSN)
	if err != nil {
		t.Fatalf("db.Open readonly pool: %v", err)
	}
	defer roPool.Close()

	cfg := newTestConfig(t)
	authStore := auth.NewPostgresStore(pool)
	authSvc := auth.NewService(cfg, authStore, nil)
	mcpStore := mcp.NewPostgresStore(pool)
	mcpSrv := mcp.NewServer(cfg, mcpStore, authSvc, authStore)
	sched := jobs.NewScheduler(nil)

	dom := New(Deps{
		Cfg:        cfg,
		DB:         pool,
		RODB:       roPool,
		Auth:       authSvc,
		MCP:        mcpSrv,
		SSE:        sse.NewBroker(),
		Jobs:       sched,
		SecretKey:  string(cfg.SessionKey),
		UploadsDir: t.TempDir(),
	})

	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)
	dom.RegisterRoutes(mux)
	dom.RegisterMCP()
	handler := server.NewHandler(server.Options{Config: cfg, Mux: mux})

	// 1. Verify budget_readonly has ZERO privileges on auth.users and ops.kv_settings.
	if roDSN != dsn {
		if _, err := db.QueryReadOnly(ctx, roPool, "SELECT * FROM auth.users", 10, 0); err == nil {
			t.Fatalf("SECURITY VIOLATION: budget_readonly was able to read auth.users")
		}
		if _, err := db.QueryReadOnly(ctx, roPool, "SELECT * FROM ops.kv_settings", 10, 0); err == nil {
			t.Fatalf("SECURITY VIOLATION: budget_readonly was able to read ops.kv_settings")
		}
	}

	// 2. Sign in via dev login (creates UUID user + session in Postgres auth.users/auth.sessions).
	recLogin := httptest.NewRecorder()
	handler.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/auth/dev/login", strings.NewReader(`{"email":"admin@localhost"}`)))
	if recLogin.Code != http.StatusOK {
		t.Fatalf("postgres dev login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	cookies := recLogin.Result().Cookies()

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 3. Create checking account + mortgage account + transactions (cashflow vs non-cashflow + reimbursement).
	recChk := doReq(http.MethodPost, "/api/accounts", `{"name":"WF Joint Checking","code":"WF-J","account_type":"checking","current_balance":8500}`)
	if recChk.Code != http.StatusOK && recChk.Code != http.StatusCreated {
		t.Fatalf("create checking failed: %d %s", recChk.Code, recChk.Body.String())
	}
	var chkResp map[string]any
	_ = json.NewDecoder(recChk.Body).Decode(&chkResp)
	chkID := extractID(chkResp)
	if chkID == 0 {
		t.Fatalf("expected checking account id, got %+v", chkResp)
	}

	recMtg := doReq(http.MethodPost, "/api/accounts", `{"name":"PennyMac Mortgage","code":"PM-MTG","account_type":"mortgage","current_balance":-320000}`)
	if recMtg.Code != http.StatusOK && recMtg.Code != http.StatusCreated {
		t.Fatalf("create mortgage failed: %d %s", recMtg.Code, recMtg.Body.String())
	}
	var mtgResp map[string]any
	_ = json.NewDecoder(recMtg.Body).Decode(&mtgResp)
	mtgID := extractID(mtgResp)

	// Configure PITI escrow auto-amortize profile on mortgage.
	recProf := doReq(http.MethodPut, "/api/wealth/debts/"+itoa(mtgID)+"/profile",
		`{"apr":6.25,"scheduled_payment":2450,"escrow_monthly":420,"pmi_monthly":95,"escrow_balance":3100,"auto_amortize":true,"payment_match_pattern":"pennymac"}`)
	if recProf.Code != http.StatusOK {
		t.Fatalf("upsert debt PITI profile failed: %d %s", recProf.Code, recProf.Body.String())
	}

	// 4. Verify Dashboard, Main Budget, Monthly Budget, Income Summary, Tax Estimate, Profile, and Settings Status all return 200.
	for _, ep := range []string{
		"/api/me",
		"/api/me/profile",
		"/api/dashboard/summary",
		"/api/accounts",
		"/api/transactions",
		"/api/budget/main",
		"/api/budget/month",
		"/api/budget/alternates",
		"/api/wealth/assets",
		"/api/wealth/debts",
		"/api/retirement",
		"/api/income/summary",
		"/api/taxes/estimate",
		"/api/settings/status",
		"/api/settings/mcp",
	} {
		rec := doReq(http.MethodGet, ep, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", ep, rec.Code, rec.Body.String())
		}
	}

	// 4b. Verify Postgres 16 0017_user_profile.sql profile update + avatar upload/delete roundtrip.
	recPgProf := doReq(http.MethodPatch, "/api/me/profile", `{"display_name":"Budget Admin"}`)
	if recPgProf.Code != http.StatusOK || !strings.Contains(recPgProf.Body.String(), `"Budget Admin"`) {
		t.Fatalf("Postgres PATCH /api/me/profile failed: %d %s", recPgProf.Code, recPgProf.Body.String())
	}
	reqPgAvatar := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/me/avatar", bytes.NewReader(tinyTestPNG))
	reqPgAvatar.Header.Set("Content-Type", "image/png")
	reqPgAvatar.Header.Set("Origin", "http://127.0.0.1:8080")
	for _, c := range cookies {
		reqPgAvatar.AddCookie(c)
	}
	recPgAvatar := httptest.NewRecorder()
	handler.ServeHTTP(recPgAvatar, reqPgAvatar)
	if recPgAvatar.Code != http.StatusOK || !strings.Contains(recPgAvatar.Body.String(), `/api/users/`) {
		t.Fatalf("Postgres POST /api/me/avatar failed: %d %s", recPgAvatar.Code, recPgAvatar.Body.String())
	}
	if recPgDel := doReq(http.MethodDelete, "/api/me/avatar", ""); recPgDel.Code != http.StatusOK {
		t.Fatalf("Postgres DELETE /api/me/avatar failed: %d %s", recPgDel.Code, recPgDel.Body.String())
	}

	// 5. Mint a PAT via /api/settings/mcp/pats and call MCP query_ledger_sql + get_financial_overview.
	recPAT := doReq(http.MethodPost, "/api/settings/mcp/pats", `{"name":"CI Test PAT","scopes":["read","write"],"expiry_days":7}`)
	if recPAT.Code != http.StatusCreated {
		t.Fatalf("create PAT failed: %d %s", recPAT.Code, recPAT.Body.String())
	}
	var patResp struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(recPAT.Body).Decode(&patResp)
	if !strings.HasPrefix(patResp.Token, "budget_pat_") {
		t.Fatalf("unexpected PAT prefix: %q", patResp.Token)
	}

	reqOverview := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"get_financial_overview","arguments":{}}}`))
	reqOverview.Host = "127.0.0.1:8080"
	reqOverview.Header.Set("Authorization", "Bearer "+patResp.Token)
	recOverview := httptest.NewRecorder()
	handler.ServeHTTP(recOverview, reqOverview)
	if recOverview.Code != http.StatusOK || strings.Contains(recOverview.Body.String(), `"isError":true`) {
		t.Fatalf("MCP get_financial_overview failed: %d %s", recOverview.Code, recOverview.Body.String())
	}

	reqSQL := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"query_ledger_sql","arguments":{"sql":"SELECT count(*) AS cnt FROM fin.accounts"}}}`))
	reqSQL.Host = "127.0.0.1:8080"
	reqSQL.Header.Set("Authorization", "Bearer "+patResp.Token)
	recSQL := httptest.NewRecorder()
	handler.ServeHTTP(recSQL, reqSQL)
	if recSQL.Code != http.StatusOK || strings.Contains(recSQL.Body.String(), `"isError":true`) {
		t.Fatalf("MCP query_ledger_sql failed: %d %s", recSQL.Code, recSQL.Body.String())
	}
}

func extractID(m map[string]any) int64 {
	if id := toInt64(m["id"]); id > 0 {
		return id
	}
	if acc, ok := m["account"].(map[string]any); ok {
		return toInt64(acc["id"])
	}
	return 0
}

func itoa(n int64) string {
	return json.Number(strings.TrimSpace(toString(n))).String()
}
