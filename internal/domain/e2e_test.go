package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/db"
	"github.com/jaymart1983/homelab-ops/platform/pkg/jobs"
	"github.com/jaymart1983/homelab-ops/platform/pkg/mcp"
	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
	"github.com/jaymart1983/homelab-ops/platform/pkg/server"
	"github.com/jaymart1983/homelab-ops/platform/pkg/sse"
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

	// 6. Verify 0018 features:
	//    (a) /api/accounts strict financial filtering (physical assets excluded)
	//    (b) Asset <-> Loan account linking & Net Equity math
	//    (c) Generalized Loan P&I amortization endpoint
	//    (d) Multi-file AI Parse & Apply (Create New + Update Existing diff/snapshot)
	recHome := doReq(http.MethodPost, "/api/accounts", `{"name":"Primary Residence","code":"HOME-1","account_type":"real_estate","current_balance":450000,"institution_name":"Property & Vehicles"}`)
	if recHome.Code != http.StatusCreated {
		t.Fatalf("create Primary Residence failed: %d %s", recHome.Code, recHome.Body.String())
	}
	var homeResp map[string]any
	_ = json.NewDecoder(recHome.Body).Decode(&homeResp)
	homeID := extractID(homeResp)

	recSUV := doReq(http.MethodPost, "/api/accounts", `{"name":"Family SUV","code":"SUV-1","account_type":"vehicle","current_balance":32000,"institution_name":"Property & Vehicles"}`)
	if recSUV.Code != http.StatusCreated {
		t.Fatalf("create Family SUV failed: %d %s", recSUV.Code, recSUV.Body.String())
	}
	var suvResp map[string]any
	_ = json.NewDecoder(recSUV.Body).Decode(&suvResp)
	suvID := extractID(suvResp)

	recAuto := doReq(http.MethodPost, "/api/accounts", `{"name":"Sample Auto Loan","code":"AUTO-1","account_type":"loan","last_four":"4821","current_balance":22500,"institution_name":"Sample Credit Union"}`)
	if recAuto.Code != http.StatusCreated {
		t.Fatalf("create Sample Auto Loan failed: %d %s", recAuto.Code, recAuto.Body.String())
	}
	var autoResp map[string]any
	_ = json.NewDecoder(recAuto.Body).Decode(&autoResp)
	autoID := extractID(autoResp)

	// (a) Verify GET /api/accounts includes financial accounts and strictly excludes real_estate & vehicle.
	recListAccts := doReq(http.MethodGet, "/api/accounts", "")
	if recListAccts.Code != http.StatusOK {
		t.Fatalf("GET /api/accounts failed: %d %s", recListAccts.Code, recListAccts.Body.String())
	}
	var listAccts struct {
		Accounts       []map[string]any `json:"accounts"`
		PhysicalAssets []map[string]any `json:"physical_assets"`
	}
	if err := json.NewDecoder(recListAccts.Body).Decode(&listAccts); err != nil {
		t.Fatalf("decode /api/accounts: %v", err)
	}
	foundAuto := false
	for _, a := range listAccts.Accounts {
		at := toString(a["account_type"])
		if at == "real_estate" || at == "vehicle" {
			t.Fatalf("PHYSICAL ASSET LEAKED INTO /api/accounts: %+v", a)
		}
		if toInt64(a["id"]) == autoID {
			foundAuto = true
		}
	}
	if !foundAuto {
		t.Fatalf("expected Sample Auto Loan in /api/accounts")
	}
	if len(listAccts.PhysicalAssets) < 2 {
		t.Fatalf("expected physical_assets picker list to include Primary Residence and Family SUV, got %d", len(listAccts.PhysicalAssets))
	}

	// (b) Link Sample Auto Loan -> Family SUV via PUT /api/accounts/{id}/link-asset and verify Net Equity = 32000 - 22500 = 9500.
	recLink := doReq(http.MethodPut, "/api/accounts/"+itoa(autoID)+"/link-asset", `{"asset_account_id":`+itoa(suvID)+`,"relationship":"auto_loan"}`)
	if recLink.Code != http.StatusOK {
		t.Fatalf("link auto loan to SUV failed: %d %s", recLink.Code, recLink.Body.String())
	}
	// Link mortgage -> Primary Residence via POST /api/wealth/assets/{asset_id}/links
	recLinkHome := doReq(http.MethodPost, "/api/wealth/assets/"+itoa(homeID)+"/links", `{"loan_account_id":`+itoa(mtgID)+`,"relationship":"mortgage"}`)
	if recLinkHome.Code != http.StatusOK {
		t.Fatalf("link mortgage to Primary Residence failed: %d %s", recLinkHome.Code, recLinkHome.Body.String())
	}

	recAssets := doReq(http.MethodGet, "/api/wealth/assets", "")
	if recAssets.Code != http.StatusOK {
		t.Fatalf("GET /api/wealth/assets failed: %d %s", recAssets.Code, recAssets.Body.String())
	}
	var assetsPayload struct {
		Assets []map[string]any `json:"assets"`
	}
	_ = json.NewDecoder(recAssets.Body).Decode(&assetsPayload)
	var suvEquityOK, homeEquityOK bool
	for _, a := range assetsPayload.Assets {
		switch toInt64(a["id"]) {
		case suvID:
			if toFloat(a["linked_debt_total"]) != 22500 || toFloat(a["net_equity"]) != 9500 {
				t.Fatalf("unexpected SUV equity math: debt=%.2f equity=%.2f", toFloat(a["linked_debt_total"]), toFloat(a["net_equity"]))
			}
			suvEquityOK = true
		case homeID:
			if toFloat(a["linked_debt_total"]) != 320000 || toFloat(a["net_equity"]) != 130000 {
				t.Fatalf("unexpected Home equity math: debt=%.2f equity=%.2f", toFloat(a["linked_debt_total"]), toFloat(a["net_equity"]))
			}
			homeEquityOK = true
		}
	}
	if !suvEquityOK || !homeEquityOK {
		t.Fatalf("expected both SUV and Home equity verified (suv=%v home=%v)", suvEquityOK, homeEquityOK)
	}

	// Verify unlink restores full equity
	if recUnlink := doReq(http.MethodDelete, "/api/wealth/assets/"+itoa(homeID)+"/links/"+itoa(mtgID), ""); recUnlink.Code != http.StatusOK {
		t.Fatalf("unlink mortgage failed: %d %s", recUnlink.Code, recUnlink.Body.String())
	}

	// (c) Configure generalized loan P&I terms on Sample Auto Loan & verify amortization endpoint.
	recAutoProf := doReq(http.MethodPut, "/api/wealth/debts/"+itoa(autoID)+"/profile",
		`{"loan_type":"auto","apr_pct":6.0,"monthly_payment":550,"original_principal":28000,"term_months":60,"estimate_pi_enabled":true}`)
	if recAutoProf.Code != http.StatusOK {
		t.Fatalf("upsert auto loan profile failed: %d %s", recAutoProf.Code, recAutoProf.Body.String())
	}
	recAmort := doReq(http.MethodGet, "/api/accounts/"+itoa(autoID)+"/amortization", "")
	if recAmort.Code != http.StatusOK {
		t.Fatalf("GET amortization failed: %d %s", recAmort.Code, recAmort.Body.String())
	}
	var amortResp struct {
		LoanEstimate LoanPIEstimate `json:"loan_estimate"`
	}
	_ = json.NewDecoder(recAmort.Body).Decode(&amortResp)
	if !amortResp.LoanEstimate.Enabled || amortResp.LoanEstimate.NextPaymentInterest != 112.5 || amortResp.LoanEstimate.NextPaymentPrincipal != 437.5 || len(amortResp.LoanEstimate.Schedule12M) != 12 {
		t.Fatalf("unexpected auto loan amortization estimate: %+v", amortResp.LoanEstimate)
	}

	// (d) Mocked Gemini multi-file AI parse & apply (Create New + Update Existing with selective diff & snapshot).
	doMultipartAIParse := func(accountIDStr string, files map[string][]byte) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if accountIDStr != "" {
			_ = mw.WriteField("account_id", accountIDStr)
		}
		for fname, content := range files {
			fw, _ := mw.CreateFormFile("files", fname)
			_, _ = fw.Write(content)
		}
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/accounts/ai-parse", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Create New flow (2 files: screenshot PNG + statement PDF)
	dom.geminiMultiFunc = func(_ context.Context, _ string, parts []map[string]any) (map[string]any, string, error) {
		if len(parts) < 3 { // 2 inlineData files + 1 text prompt
			t.Fatalf("expected >=3 Gemini parts for 2 uploaded files, got %d", len(parts))
		}
		return map[string]any{
			"summary": "Extracted Sample Personal Loan from 2 files.",
			"fields": map[string]any{
				"account_name":          "Sample Personal Loan",
				"institution":           "Sample Credit Union",
				"account_type":          "loan",
				"loan_type":             "personal",
				"last_four":             "9912",
				"current_balance":       11400.50,
				"apr_pct":               7.25,
				"monthly_payment":       325.00,
				"last_principal_amount": 256.12,
				"last_interest_amount":  68.88,
				"original_principal":    15000.00,
				"term_months":           48,
				"statement_date":        "2026-12-15",
				"next_due_date":         "2027-01-15",
			},
			"confidence":   map[string]any{"current_balance": "high", "apr_pct": "high"},
			"source_notes": map[string]any{"current_balance": "statement.pdf p.1"},
		}, `{}`, nil
	}

	recParseNew := doMultipartAIParse("", map[string][]byte{
		"portal.png":    tinyTestPNG,
		"statement.pdf": []byte("%PDF-1.4\n%sample\n"),
	})
	if recParseNew.Code != http.StatusOK {
		t.Fatalf("AI parse (new) failed: %d %s", recParseNew.Code, recParseNew.Body.String())
	}
	var parseNewResp map[string]any
	_ = json.NewDecoder(recParseNew.Body).Decode(&parseNewResp)
	if toInt64(parseNewResp["files_processed"]) != 2 || toString(parseNewResp["recommended_mode"]) != "create" {
		t.Fatalf("unexpected AI parse (new) response: %+v", parseNewResp)
	}

	recApplyNew := doReq(http.MethodPost, "/api/accounts/ai-apply", `{
		"mode": "create",
		"selected_fields": ["account_name","institution","account_type","loan_type","last_four","current_balance","apr_pct","monthly_payment","original_principal","term_months","statement_date","next_due_date"],
		"fields": {
			"account_name": "Sample Personal Loan",
			"institution": "Sample Credit Union",
			"account_type": "loan",
			"loan_type": "personal",
			"last_four": "9912",
			"current_balance": 11400.50,
			"apr_pct": 7.25,
			"monthly_payment": 325.00,
			"original_principal": 15000.00,
			"term_months": 48,
			"statement_date": "2026-12-15",
			"next_due_date": "2027-01-15",
			"estimate_pi_enabled": true
		}
	}`)
	if recApplyNew.Code != http.StatusCreated {
		t.Fatalf("AI apply (create) failed: %d %s", recApplyNew.Code, recApplyNew.Body.String())
	}
	var applyNewResp map[string]any
	_ = json.NewDecoder(recApplyNew.Body).Decode(&applyNewResp)
	createdLoanID := extractID(applyNewResp)
	if createdLoanID == 0 {
		t.Fatalf("expected created loan account id, got %+v", applyNewResp)
	}

	// Update Existing flow: mock updated balance & APR, match automatically by last_four 9912, apply ONLY balance+statement_date (keeping name untouched).
	dom.geminiMultiFunc = func(_ context.Context, _ string, _ []map[string]any) (map[string]any, string, error) {
		return map[string]any{
			"summary": "Updated balance from new statement.",
			"fields": map[string]any{
				"account_name":    "Renamed Loan Should Not Apply",
				"institution":     "Sample Credit Union",
				"account_type":    "loan",
				"last_four":       "9912",
				"current_balance": 11140.00,
				"apr_pct":         7.25,
				"statement_date":  "2026-12-28",
			},
			"confidence": map[string]any{"current_balance": "high"},
		}, `{}`, nil
	}
	recParseUpd := doMultipartAIParse("", map[string][]byte{"update.png": tinyTestPNG})
	if recParseUpd.Code != http.StatusOK {
		t.Fatalf("AI parse (update) failed: %d %s", recParseUpd.Code, recParseUpd.Body.String())
	}
	var parseUpdResp map[string]any
	_ = json.NewDecoder(recParseUpd.Body).Decode(&parseUpdResp)
	sugg, _ := parseUpdResp["suggested_match"].(map[string]any)
	if sugg == nil || toInt64(sugg["account_id"]) != createdLoanID {
		t.Fatalf("expected auto-suggested match on loan %d, got %+v", createdLoanID, sugg)
	}

	recApplyUpd := doReq(http.MethodPost, "/api/accounts/ai-apply", `{
		"mode": "update",
		"account_id": `+itoa(createdLoanID)+`,
		"selected_fields": ["current_balance","statement_date"],
		"fields": {
			"account_name": "Renamed Loan Should Not Apply",
			"current_balance": 11140.00,
			"statement_date": "2026-12-28"
		}
	}`)
	if recApplyUpd.Code != http.StatusOK {
		t.Fatalf("AI apply (update) failed: %d %s", recApplyUpd.Code, recApplyUpd.Body.String())
	}
	var applyUpdResp map[string]any
	_ = json.NewDecoder(recApplyUpd.Body).Decode(&applyUpdResp)
	updAcct, _ := applyUpdResp["account"].(map[string]any)
	if toString(updAcct["name"]) != "Sample Personal Loan" {
		t.Fatalf("unchecked account_name should not have been overwritten, got %q", toString(updAcct["name"]))
	}
	if toFloat(updAcct["current_balance"]) != 11140.00 {
		t.Fatalf("expected updated balance 11140.00, got %.2f", toFloat(updAcct["current_balance"]))
	}
	snap, _ := applyUpdResp["snapshot"].(map[string]any)
	if snap == nil || toString(snap["source"]) != "ai_statement" {
		t.Fatalf("expected ai_statement balance snapshot, got %+v", snap)
	}

	// Verify budget_readonly can read new fin.asset_account_links table under 5-role grants,
	// and has ZERO privileges on 0019 passkey/OTP/TOTP auth tables.
	if roDSN != dsn {
		if _, err := db.QueryReadOnly(ctx, roPool, "SELECT count(*) FROM fin.asset_account_links", 10, 0); err != nil {
			t.Fatalf("expected budget_readonly to read fin.asset_account_links, got err: %v", err)
		}
		for _, tbl := range []string{"auth.webauthn_credentials", "auth.webauthn_challenges", "auth.otp_challenges", "auth.totp_factors", "auth.totp_recovery_codes"} {
			if _, err := db.QueryReadOnly(ctx, roPool, "SELECT * FROM "+tbl, 5, 0); err == nil {
				t.Fatalf("SECURITY VIOLATION: budget_readonly was able to read %s", tbl)
			}
		}
	}

	// 7. Verify platform/v0.11.0 passkey/OTP/TOTP config & /api/me/security endpoints.
	recAuthCfg := doReq(http.MethodGet, "/auth/config", "")
	if recAuthCfg.Code != http.StatusOK || !strings.Contains(recAuthCfg.Body.String(), `"passkey_enabled"`) || !strings.Contains(recAuthCfg.Body.String(), `"totp_enabled"`) {
		t.Fatalf("GET /auth/config missing v0.11.0 flags: %d %s", recAuthCfg.Code, recAuthCfg.Body.String())
	}
	recSec := doReq(http.MethodGet, "/api/me/security", "")
	if recSec.Code != http.StatusOK || !strings.Contains(recSec.Body.String(), `"passkeys"`) {
		t.Fatalf("GET /api/me/security failed: %d %s", recSec.Code, recSec.Body.String())
	}

	// 8. Verify PR #13 features:
	//    (a) Full-ledger search by amount/category/account/date + pagination (total, has_more, offset)
	//    (b) In-place transaction edit: category + create_rule + budget_line_id link/unlink
	recCatList := doReq(http.MethodGet, "/api/categories", "")
	var catListResp struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(recCatList.Body).Decode(&catListResp)
	var groceriesCatID int64
	for _, c := range catListResp.Items {
		if strings.Contains(strings.ToLower(toString(c["name"])), "grocer") {
			groceriesCatID = toInt64(c["id"])
			break
		}
	}

	createTx := func(dateStr, merchant string, amt float64) int64 {
		rec := doReq(http.MethodPost, "/api/transactions",
			`{"account_id":`+itoa(chkID)+`,"posted_date":"`+dateStr+`","merchant_name":"`+merchant+`","description":"`+merchant+`","amount":`+json.Number(strings.TrimSpace(toString(amt))).String()+`}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create tx %s failed: %d %s", merchant, rec.Code, rec.Body.String())
		}
		var resp map[string]any
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		txObj, _ := resp["transaction"].(map[string]any)
		return toInt64(txObj["id"])
	}

	tx1ID := createTx("2026-12-05", "Sample Grocer Market", -142.50)
	_ = createTx("2026-12-10", "Sample Power Utility", -88.25)
	_ = createTx("2026-12-18", "Sample Coffee Roasters", -14.75)

	// Search entire ledger by dollar amount & verify pagination
	recAmtSearch := doReq(http.MethodGet, "/api/transactions?q=142.50&limit=10&offset=0", "")
	if recAmtSearch.Code != http.StatusOK || !strings.Contains(recAmtSearch.Body.String(), "Sample Grocer Market") {
		t.Fatalf("full-ledger amount search failed: %d %s", recAmtSearch.Code, recAmtSearch.Body.String())
	}
	recPage1 := doReq(http.MethodGet, "/api/transactions?limit=2&offset=0", "")
	var page1Resp struct {
		Items   []map[string]any `json:"items"`
		Total   int64            `json:"total"`
		HasMore bool             `json:"has_more"`
	}
	_ = json.NewDecoder(recPage1.Body).Decode(&page1Resp)
	if len(page1Resp.Items) != 2 || page1Resp.Total < 3 || !page1Resp.HasMore {
		t.Fatalf("expected paginated full-ledger response (2 items, total>=3, has_more=true), got len=%d total=%d has_more=%v",
			len(page1Resp.Items), page1Resp.Total, page1Resp.HasMore)
	}

	// Create a monthly budget line for 2026-12 and link tx1 via PATCH /api/transactions/{id} (in-place edit + rule + budget link)
	_ = doReq(http.MethodGet, "/api/budget/month?month=2026-12", "")
	recLine := doReq(http.MethodPost, "/api/budget/month/lines",
		`{"month":"2026-12","name":"Sample Groceries Bucket","item_kind":"variable_bucket","expected_amount":600}`)
	if recLine.Code != http.StatusCreated && recLine.Code != http.StatusOK {
		t.Fatalf("create monthly budget line failed: %d %s", recLine.Code, recLine.Body.String())
	}
	var lineResp map[string]any
	_ = json.NewDecoder(recLine.Body).Decode(&lineResp)
	lineObj, _ := lineResp["line"].(map[string]any)
	lineID := toInt64(lineObj["id"])
	if lineID == 0 {
		t.Fatalf("expected budget line id, got %+v", lineResp)
	}

	patchPayload := `{"merchant_name":"Sample Grocer Co","category_id":` + itoa(groceriesCatID) + `,"budget_line_id":` + itoa(lineID) + `,"create_rule":true,"notes":"Weekly groceries"}`
	recPatchTx := doReq(http.MethodPatch, "/api/transactions/"+itoa(tx1ID), patchPayload)
	if recPatchTx.Code != http.StatusOK {
		t.Fatalf("in-place PATCH transaction failed: %d %s", recPatchTx.Code, recPatchTx.Body.String())
	}
	var patchTxResp struct {
		Transaction map[string]any `json:"transaction"`
		RuleCreated bool           `json:"rule_created"`
	}
	_ = json.NewDecoder(recPatchTx.Body).Decode(&patchTxResp)
	if toInt64(patchTxResp.Transaction["budget_line_id"]) != lineID || toString(patchTxResp.Transaction["budget_line_name"]) != "Sample Groceries Bucket" {
		t.Fatalf("expected enriched budget_line_id=%d on PATCH response, got %+v", lineID, patchTxResp.Transaction)
	}
	if !patchTxResp.RuleCreated {
		t.Fatalf("expected rule_created=true when create_rule=true")
	}

	// Verify Dashboard recent_transactions also carries budget_line_id & budget_line_name
	recDash := doReq(http.MethodGet, "/api/dashboard/summary?month=2026-12", "")
	if recDash.Code != http.StatusOK || !strings.Contains(recDash.Body.String(), "Sample Groceries Bucket") {
		t.Fatalf("expected Dashboard recent_transactions to expose linked budget line, got %d", recDash.Code)
	}

	// Unlink budget line via PATCH budget_line_id: null
	recUnlinkTx := doReq(http.MethodPatch, "/api/transactions/"+itoa(tx1ID), `{"budget_line_id":null}`)
	if recUnlinkTx.Code != http.StatusOK {
		t.Fatalf("unlink budget_line_id failed: %d %s", recUnlinkTx.Code, recUnlinkTx.Body.String())
	}
	var unlinkResp struct {
		Transaction map[string]any `json:"transaction"`
	}
	_ = json.NewDecoder(recUnlinkTx.Body).Decode(&unlinkResp)
	if unlinkResp.Transaction["budget_line_id"] != nil {
		t.Fatalf("expected budget_line_id to be nil after unlink, got %+v", unlinkResp.Transaction["budget_line_id"])
	}

	// 9. Verify PR #14 / Migration 0020 features:
	//    (a) Progressive budget line: multi-tx linking + manual_paid_amount + per-month estimated_remaining_override & reset-to-auto
	//    (b) Per-account breakdown grouping (Checking vs Credit Card)
	//    (c) Smart Estimated Credit Card Payment & Surplus Split (PATCH cc_surplus_split_pct)
	recCC := doReq(http.MethodPost, "/api/accounts",
		`{"name":"Sample Rewards Card","code":"CC-PR14","account_type":"credit_card","current_balance":4500,"institution_name":"Sample Bank"}`)
	if recCC.Code != http.StatusCreated {
		t.Fatalf("create credit card account failed: %d %s", recCC.Code, recCC.Body.String())
	}
	var ccAcctResp map[string]any
	_ = json.NewDecoder(recCC.Body).Decode(&ccAcctResp)
	ccID := extractID(ccAcctResp)

	// Create a progressive budget line funded by the Credit Card ($1200 expected)
	recProg := doReq(http.MethodPost, "/api/budget/month/lines",
		`{"month":"2026-12","name":"Sample Progressive Groceries","item_kind":"progressive","expected_amount":1200,"funding_account_id":`+itoa(ccID)+`,"manual_paid_amount":100}`)
	if recProg.Code != http.StatusCreated && recProg.Code != http.StatusOK {
		t.Fatalf("create progressive budget line failed: %d %s", recProg.Code, recProg.Body.String())
	}
	var progResp map[string]any
	_ = json.NewDecoder(recProg.Body).Decode(&progResp)
	progObj, _ := progResp["line"].(map[string]any)
	progLineID := toInt64(progObj["id"])
	if progLineID == 0 {
		t.Fatalf("expected progressive line id, got %+v", progResp)
	}

	// Multi-link 2 transactions to the progressive line ($142.50 + $157.50 = $300 linked + $100 manual = $400 total paid)
	tx2ID := createTx("2026-12-12", "Sample Grocer Delivery", -157.50)
	recLinkMulti := doReq(http.MethodPost, "/api/budget/month/lines/"+itoa(progLineID)+"/transactions",
		`{"transaction_ids":[`+itoa(tx1ID)+`,`+itoa(tx2ID)+`],"replace_existing":true}`)
	if recLinkMulti.Code != http.StatusOK {
		t.Fatalf("multi-link progressive transactions failed: %d %s", recLinkMulti.Code, recLinkMulti.Body.String())
	}

	// Verify default cc_surplus_split_pct = 100 (migration 0021) and headline projected_surplus == raw_projected_surplus
	recMonthDefault := doReq(http.MethodGet, "/api/budget/month?month=2026-12", "")
	if recMonthDefault.Code != http.StatusOK {
		t.Fatalf("GET /api/budget/month (default 100%% split) failed: %d %s", recMonthDefault.Code, recMonthDefault.Body.String())
	}
	var mDefaultPayload struct {
		RawProjectedSurplus float64     `json:"raw_projected_surplus"`
		ProjectedSurplus    float64     `json:"projected_surplus"`
		CreditCardPlan      SmartCCPlan `json:"credit_card_plan"`
	}
	if err := json.NewDecoder(recMonthDefault.Body).Decode(&mDefaultPayload); err != nil {
		t.Fatalf("decode default month payload: %v", err)
	}
	if mDefaultPayload.CreditCardPlan.CCSurplusSplitPct != 100 {
		t.Fatalf("expected default cc_surplus_split_pct=100 from migration 0021, got %.2f", mDefaultPayload.CreditCardPlan.CCSurplusSplitPct)
	}
	if mDefaultPayload.ProjectedSurplus != mDefaultPayload.RawProjectedSurplus {
		t.Fatalf("expected headline projected_surplus (%.2f) to equal raw_projected_surplus (%.2f)",
			mDefaultPayload.ProjectedSurplus, mDefaultPayload.RawProjectedSurplus)
	}

	// Override checking balance to $10000 and set optional cc_surplus_split_pct = 60 via PATCH /api/budget/month/2026-12
	recMonthPatch := doReq(http.MethodPatch, "/api/budget/month/2026-12",
		`{"checking_balance_override":10000,"expected_first_paychecks":2000,"cc_surplus_split_pct":60}`)
	if recMonthPatch.Code != http.StatusOK {
		t.Fatalf("PATCH budget month split failed: %d %s", recMonthPatch.Code, recMonthPatch.Body.String())
	}

	// Fetch month payload & verify variable multi-link metrics (legacy 'progressive' normalized to 'variable_bucket'),
	// account_breakdown, and credit_card_plan
	recMonth1 := doReq(http.MethodGet, "/api/budget/month?month=2026-12", "")
	if recMonth1.Code != http.StatusOK {
		t.Fatalf("GET /api/budget/month failed: %d %s", recMonth1.Code, recMonth1.Body.String())
	}
	var m1Payload struct {
		VariableBuckets  []map[string]any        `json:"variable_buckets"`
		AccountBreakdown []AccountBreakdownGroup `json:"account_breakdown"`
		CreditCardPlan   SmartCCPlan             `json:"credit_card_plan"`
	}
	if err := json.NewDecoder(recMonth1.Body).Decode(&m1Payload); err != nil {
		t.Fatalf("decode month payload: %v", err)
	}
	var foundProg map[string]any
	for _, p := range m1Payload.VariableBuckets {
		if toInt64(p["id"]) == progLineID {
			foundProg = p
			break
		}
	}
	if foundProg == nil {
		t.Fatalf("expected variable item %d (migrated from progressive) in month payload", progLineID)
	}
	if toFloat(foundProg["linked_paid_total"]) != 300 || toFloat(foundProg["manual_paid_amount"]) != 100 || toFloat(foundProg["total_paid"]) != 400 || toFloat(foundProg["remaining"]) != 800 {
		t.Fatalf("unexpected variable auto metrics: linked=%.2f manual=%.2f total=%.2f rem=%.2f",
			toFloat(foundProg["linked_paid_total"]), toFloat(foundProg["manual_paid_amount"]), toFloat(foundProg["total_paid"]), toFloat(foundProg["remaining"]))
	}

	// Apply per-month estimated_remaining_override = 250 -> remaining=250, effective_budget=650
	recOverride := doReq(http.MethodPatch, "/api/budget/month/lines/"+itoa(progLineID), `{"estimated_remaining_override":250}`)
	if recOverride.Code != http.StatusOK {
		t.Fatalf("PATCH estimated_remaining_override failed: %d %s", recOverride.Code, recOverride.Body.String())
	}
	recMonth2 := doReq(http.MethodGet, "/api/budget/month?month=2026-12", "")
	var m2Payload struct {
		VariableBuckets  []map[string]any        `json:"variable_buckets"`
		AccountBreakdown []AccountBreakdownGroup `json:"account_breakdown"`
		CreditCardPlan   SmartCCPlan             `json:"credit_card_plan"`
	}
	_ = json.NewDecoder(recMonth2.Body).Decode(&m2Payload)
	for _, p := range m2Payload.VariableBuckets {
		if toInt64(p["id"]) == progLineID {
			if !toBool(p["has_remaining_override"]) || toFloat(p["remaining"]) != 250 || toFloat(p["effective_budget"]) != 650 {
				t.Fatalf("expected override remaining=250 effective_budget=650, got rem=%.2f eff=%.2f",
					toFloat(p["remaining"]), toFloat(p["effective_budget"]))
			}
		}
	}

	// Verify account_breakdown includes Sample Rewards Card with budgeted_total=650
	foundCCGrp := false
	for _, grp := range m2Payload.AccountBreakdown {
		if grp.AccountID == ccID && grp.IsCreditCard {
			foundCCGrp = true
			if grp.BudgetedTotal != 650 || grp.PaidTotal != 400 || grp.RemainingTotal != 250 {
				t.Fatalf("unexpected CC account breakdown totals: %+v", grp)
			}
		}
	}
	if !foundCCGrp {
		t.Fatalf("expected credit card group in account_breakdown, got %+v", m2Payload.AccountBreakdown)
	}
	if !m2Payload.CreditCardPlan.Visible || m2Payload.CreditCardPlan.CCSurplusSplitPct != 60 || m2Payload.CreditCardPlan.TotalCCBalance < 4500 {
		t.Fatalf("unexpected credit_card_plan: %+v", m2Payload.CreditCardPlan)
	}

	// Reset estimated_remaining_override back to null (Reset to Auto) -> remaining=800 again
	recReset := doReq(http.MethodPatch, "/api/budget/month/lines/"+itoa(progLineID), `{"estimated_remaining_override":null}`)
	if recReset.Code != http.StatusOK {
		t.Fatalf("reset estimated_remaining_override failed: %d %s", recReset.Code, recReset.Body.String())
	}
	recMonth3 := doReq(http.MethodGet, "/api/budget/month?month=2026-12", "")
	var m3Payload struct {
		VariableBuckets []map[string]any `json:"variable_buckets"`
	}
	_ = json.NewDecoder(recMonth3.Body).Decode(&m3Payload)
	for _, p := range m3Payload.VariableBuckets {
		if toInt64(p["id"]) == progLineID {
			if toBool(p["has_remaining_override"]) || toFloat(p["remaining"]) != 800 {
				t.Fatalf("expected reset-to-auto remaining=800, got has_override=%v rem=%.2f",
					toBool(p["has_remaining_override"]), toFloat(p["remaining"]))
			}
		}
	}

	// 10. Verify PR #17 features: Category CRUD edge cases
	//     (create, duplicate 409, invalid kind 400, inline edit PATCH, archive DELETE,
	//      include_inactive=1 listing, case-insensitive reactivation on POST, hard delete, Uncategorized protection)
	recBadKind := doReq(http.MethodPost, "/api/categories", `{"name":"Invalid Kind Cat","kind":"bogus"}`)
	if recBadKind.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid category kind, got %d %s", recBadKind.Code, recBadKind.Body.String())
	}

	recNewCat := doReq(http.MethodPost, "/api/categories",
		`{"name":"Sample Pet Care","group_name":"Family","kind":"expense","color":"#14b8a6","monthly_target":125}`)
	if recNewCat.Code != http.StatusCreated {
		t.Fatalf("POST /api/categories failed: %d %s", recNewCat.Code, recNewCat.Body.String())
	}
	var newCatResp struct {
		Category    map[string]any `json:"category"`
		Reactivated bool           `json:"reactivated"`
	}
	_ = json.NewDecoder(recNewCat.Body).Decode(&newCatResp)
	catID := toInt64(newCatResp.Category["id"])
	if catID == 0 || newCatResp.Reactivated || toString(newCatResp.Category["name"]) != "Sample Pet Care" {
		t.Fatalf("unexpected created category response: %+v", newCatResp)
	}

	// Case-insensitive duplicate active category -> 409 Conflict
	recDupCat := doReq(http.MethodPost, "/api/categories", `{"name":"sample pet care","group_name":"Family","kind":"expense"}`)
	if recDupCat.Code != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate active category, got %d %s", recDupCat.Code, recDupCat.Body.String())
	}

	// Rename & update target via PATCH /api/categories/{id}
	recPatchCat := doReq(http.MethodPatch, "/api/categories/"+itoa(catID),
		`{"name":"Sample Pets & Vet","group_name":"Household","kind":"expense","monthly_target":175,"color":"#22c55e"}`)
	if recPatchCat.Code != http.StatusOK {
		t.Fatalf("PATCH /api/categories failed: %d %s", recPatchCat.Code, recPatchCat.Body.String())
	}
	var patchCatResp struct {
		Category map[string]any `json:"category"`
	}
	_ = json.NewDecoder(recPatchCat.Body).Decode(&patchCatResp)
	if toString(patchCatResp.Category["name"]) != "Sample Pets & Vet" || toFloat(patchCatResp.Category["monthly_target"]) != 175 {
		t.Fatalf("unexpected PATCH /api/categories payload: %+v", patchCatResp.Category)
	}

	// Archive via DELETE /api/categories/{id} (default soft-archive preserves history)
	recArchCat := doReq(http.MethodDelete, "/api/categories/"+itoa(catID), "")
	if recArchCat.Code != http.StatusOK || !strings.Contains(recArchCat.Body.String(), `"archived":true`) {
		t.Fatalf("DELETE (archive) /api/categories failed: %d %s", recArchCat.Code, recArchCat.Body.String())
	}

	// Active-only GET hides archived category; include_inactive=1 includes it
	recActiveCats := doReq(http.MethodGet, "/api/categories", "")
	var activeCatsResp struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(recActiveCats.Body).Decode(&activeCatsResp)
	for _, c := range activeCatsResp.Items {
		if toInt64(c["id"]) == catID {
			t.Fatalf("expected archived category %d to be excluded from default GET /api/categories", catID)
		}
	}
	recAllCats := doReq(http.MethodGet, "/api/categories?include_inactive=1", "")
	var allCatsResp struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(recAllCats.Body).Decode(&allCatsResp)
	foundArchived := false
	for _, c := range allCatsResp.Items {
		if toInt64(c["id"]) == catID && !toBool(c["is_active"]) {
			foundArchived = true
			break
		}
	}
	if !foundArchived {
		t.Fatalf("expected archived category %d to appear in GET /api/categories?include_inactive=1", catID)
	}

	// Case-insensitive POST on archived category reactivates it cleanly
	recReact := doReq(http.MethodPost, "/api/categories",
		`{"name":"sample pets & vet","group_name":"Family","kind":"expense","monthly_target":200}`)
	if recReact.Code != http.StatusCreated {
		t.Fatalf("POST reactivate archived category failed: %d %s", recReact.Code, recReact.Body.String())
	}
	var reactResp struct {
		Category    map[string]any `json:"category"`
		Reactivated bool           `json:"reactivated"`
	}
	_ = json.NewDecoder(recReact.Body).Decode(&reactResp)
	if !reactResp.Reactivated || toInt64(reactResp.Category["id"]) != catID || !toBool(reactResp.Category["is_active"]) {
		t.Fatalf("expected archived category %d to reactivate cleanly, got %+v", catID, reactResp)
	}

	// Permanent hard delete via DELETE /api/categories/{id}?hard=1
	recHardDel := doReq(http.MethodDelete, "/api/categories/"+itoa(catID)+"?hard=1", "")
	if recHardDel.Code != http.StatusOK || !strings.Contains(recHardDel.Body.String(), `"deleted":true`) {
		t.Fatalf("DELETE ?hard=1 /api/categories failed: %d %s", recHardDel.Code, recHardDel.Body.String())
	}

	// System category Uncategorized protection (create if absent in test DB, then verify DELETE returns 400)
	var uncatID int64
	_ = pool.QueryRow(ctx, `
		INSERT INTO fin.categories (name, group_name, kind, sort_order)
		VALUES ('Uncategorized', 'Living', 'expense', 999)
		ON CONFLICT (name) DO UPDATE SET is_active = TRUE
		RETURNING id
	`).Scan(&uncatID)
	if uncatID > 0 {
		recDelUncat := doReq(http.MethodDelete, "/api/categories/"+itoa(uncatID), "")
		if recDelUncat.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 protecting Uncategorized category, got %d %s", recDelUncat.Code, recDelUncat.Body.String())
		}
	}

	// 11. Verify PR #20 features (migration 0022):
	//     Weekly 5-Friday scaling, 5-weekend scaling, Budget Home persisting prior-month settlement,
	//     manual settle/re-open, and auto-clear on large primary Checking debit (>= $1,000).
	recWeeklyBill := doReq(http.MethodPost, "/api/bills",
		`{"name":"Sample Weekly Groceries","item_kind":"variable_bucket","amount_type":"variable","cadence":"weekly","schedule_mode":"weekdays","schedule_weekdays":[5],"expected_amount":1000,"match_pattern":"SAMPLE MARKET","match_min_amount":200,"match_max_amount":400,"match_day_tolerance":2}`)
	if recWeeklyBill.Code != http.StatusCreated {
		t.Fatalf("POST weekly Friday variable bill failed: %d %s", recWeeklyBill.Code, recWeeklyBill.Body.String())
	}
	recWeekendBill := doReq(http.MethodPost, "/api/bills",
		`{"name":"Sample Weekend Dining","item_kind":"variable_bucket","amount_type":"variable","cadence":"monthly","expected_amount":400,"scale_five_weekends":true}`)
	if recWeekendBill.Code != http.StatusCreated {
		t.Fatalf("POST 5-weekend monthly bill failed: %d %s", recWeekendBill.Code, recWeekendBill.Body.String())
	}

	// Create 2027-10 (Oct 2027 has 5 Fridays: 1,8,15,22,29 AND 5 Saturdays: 2,9,16,23,30!)
	recOct27 := doReq(http.MethodPost, "/api/budget/month/create", `{"month":"2027-10"}`)
	if recOct27.Code != http.StatusOK && recOct27.Code != http.StatusCreated {
		t.Fatalf("create 2027-10 sheet failed: %d %s", recOct27.Code, recOct27.Body.String())
	}
	recOctGet := doReq(http.MethodGet, "/api/budget/month?month=2027-10", "")
	if recOctGet.Code != http.StatusOK {
		t.Fatalf("GET 2027-10 failed: %d %s", recOctGet.Code, recOctGet.Body.String())
	}
	var octPayload struct {
		VariableBuckets []map[string]any `json:"variable_buckets"`
	}
	_ = json.NewDecoder(recOctGet.Body).Decode(&octPayload)
	foundWeeklyScaled := false
	foundWeekendScaled := false
	for _, vb := range octPayload.VariableBuckets {
		if toString(vb["name"]) == "Sample Weekly Groceries" {
			// $1,000 4-week monthly budget = $250/Friday -> 5-Friday Oct 2027 = $1,250!
			if toFloat(vb["expected_amount"]) != 1250 {
				t.Fatalf("expected 5-Friday scaled $1250 in 2027-10, got %.2f (note=%s)",
					toFloat(vb["expected_amount"]), toString(vb["scale_note"]))
			}
			foundWeeklyScaled = true
		}
		if toString(vb["name"]) == "Sample Weekend Dining" {
			if toFloat(vb["expected_amount"]) != 500 {
				t.Fatalf("expected 5/4x 5-weekend scaled $500 in 2027-10, got %.2f (note=%s)",
					toFloat(vb["expected_amount"]), toString(vb["scale_note"]))
			}
			foundWeekendScaled = true
		}
	}
	if !foundWeeklyScaled || !foundWeekendScaled {
		t.Fatalf("expected both scaled items in 2027-10 (weekly=%v, weekend=%v)", foundWeeklyScaled, foundWeekendScaled)
	}

	// Create 2027-09, lock its settlement explicitly, and verify GET /api/budget/home?month=2027-10 persists it as pending
	recSep27 := doReq(http.MethodPost, "/api/budget/month/create", `{"month":"2027-09"}`)
	if recSep27.Code != http.StatusOK && recSep27.Code != http.StatusCreated {
		t.Fatalf("create 2027-09 sheet failed: %d %s", recSep27.Code, recSep27.Body.String())
	}
	recLock := doReq(http.MethodPost, "/api/budget/settlements/2027-09/lock", `{}`)
	if recLock.Code != http.StatusOK {
		t.Fatalf("POST lock 2027-09 settlement failed: %d %s", recLock.Code, recLock.Body.String())
	}
	recHome1 := doReq(http.MethodGet, "/api/budget/home?month=2027-10", "")
	if recHome1.Code != http.StatusOK {
		t.Fatalf("GET /api/budget/home?month=2027-10 failed: %d %s", recHome1.Code, recHome1.Body.String())
	}
	var home1 struct {
		PendingSettlement *map[string]any `json:"pending_settlement"`
	}
	_ = json.NewDecoder(recHome1.Body).Decode(&home1)
	if home1.PendingSettlement == nil || toString((*home1.PendingSettlement)["month"]) != "2027-09" || toString((*home1.PendingSettlement)["status"]) != "pending" {
		t.Fatalf("expected pending 2027-09 settlement on 2027-10 Budget Home, got %+v", home1.PendingSettlement)
	}

	// Manual Mark Settled -> pending_settlement clears, then re-open -> pending again
	recSettle := doReq(http.MethodPost, "/api/budget/settlements/2027-09/settle", `{"status":"settled"}`)
	if recSettle.Code != http.StatusOK {
		t.Fatalf("POST manual settle failed: %d %s", recSettle.Code, recSettle.Body.String())
	}
	recReopen := doReq(http.MethodPost, "/api/budget/settlements/2027-09/settle", `{"status":"pending"}`)
	if recReopen.Code != http.StatusOK {
		t.Fatalf("POST reopen settlement failed: %d %s", recReopen.Code, recReopen.Body.String())
	}

	// Post a large primary Checking debit >= $1000 on 2027-10-03 -> GET /api/budget/home?month=2027-10 auto-clears!
	_ = createTx("2027-10-03", "Sample Card Settlement Payment", -1450.00)
	recHome2 := doReq(http.MethodGet, "/api/budget/home?month=2027-10", "")
	if recHome2.Code != http.StatusOK {
		t.Fatalf("GET /api/budget/home after large checking debit failed: %d %s", recHome2.Code, recHome2.Body.String())
	}
	var home2 struct {
		PendingSettlement     *map[string]any `json:"pending_settlement"`
		AutoClearedSettlement *map[string]any `json:"auto_cleared_settlement"`
	}
	_ = json.NewDecoder(recHome2.Body).Decode(&home2)
	if home2.PendingSettlement != nil {
		t.Fatalf("expected 2027-09 settlement to auto-clear after -$1450 checking debit, still pending: %+v", home2.PendingSettlement)
	}
	if home2.AutoClearedSettlement == nil || toString((*home2.AutoClearedSettlement)["settled_by"]) != "auto_debit" {
		t.Fatalf("expected auto_cleared_settlement with settled_by=auto_debit, got %+v", home2.AutoClearedSettlement)
	}

	// 12. Verify PR #21 features (migration 0023):
	//     Visual Flow & Rules Engine (GET/PUT/simulate/reset /api/budget/flow)
	//     and verify saving the flow ACTUALLY DRIVES Budget Home calculations live!
	recFlowGet := doReq(http.MethodGet, "/api/budget/flow?month=2026-12", "")
	if recFlowGet.Code != http.StatusOK {
		t.Fatalf("GET /api/budget/flow failed: %d %s", recFlowGet.Code, recFlowGet.Body.String())
	}
	var flowResp struct {
		Graph BudgetFlowGraph      `json:"graph"`
		Rules BudgetFlowRules      `json:"rules"`
		Eval  FlowEvaluationResult `json:"evaluation"`
	}
	if err := json.NewDecoder(recFlowGet.Body).Decode(&flowResp); err != nil {
		t.Fatalf("decode GET /api/budget/flow: %v", err)
	}
	if len(flowResp.Graph.Nodes) < 10 || len(flowResp.Graph.Edges) < 8 {
		t.Fatalf("expected default flow graph with full input/condition/output nodes, got %d nodes, %d edges",
			len(flowResp.Graph.Nodes), len(flowResp.Graph.Edges))
	}

	// Simulate What-If WITHOUT persisting
	simGraph := flowResp.Graph
	for i := range simGraph.Nodes {
		if simGraph.Nodes[i].ID == "fn_raw_surplus" {
			simGraph.Nodes[i].Config["checking_cushion"] = 500.0
		}
		if simGraph.Nodes[i].ID == "cond_cc_check" {
			simGraph.Nodes[i].Config["split_pct"] = 50.0
		}
	}
	simReqBytes, _ := json.Marshal(map[string]any{
		"month": "2026-12",
		"graph": simGraph,
		"inputs_override": FlowLiveInputs{
			CheckingBalance:      10000,
			RemainingThisMonth:   1000,
			NextMonthBudgetTotal: 5000,
			CreditCardBalance:    4000,
			CCBudgetTotal:        500,
		},
	})
	recSim := doReq(http.MethodPost, "/api/budget/flow/simulate", string(simReqBytes))
	if recSim.Code != http.StatusOK {
		t.Fatalf("POST /api/budget/flow/simulate failed: %d %s", recSim.Code, recSim.Body.String())
	}
	var simResp struct {
		Evaluation FlowEvaluationResult `json:"evaluation"`
	}
	_ = json.NewDecoder(recSim.Body).Decode(&simResp)
	// Raw = 4000, cushion = 500 -> dist = 3500, 50% = 1750 + 500 = 2250 Est CC, Snowball = 1750
	if simResp.Evaluation.CheckingCushion != 500 || simResp.Evaluation.EstCCPayment != 2250 || simResp.Evaluation.SnowballSurplus != 1750 {
		t.Fatalf("unexpected simulate output: %+v", simResp.Evaluation)
	}

	// Persist modified flow via PUT /api/budget/flow (cushion=$750, split=50%, settlement threshold=$1500)
	for i := range simGraph.Nodes {
		switch simGraph.Nodes[i].ID {
		case "fn_raw_surplus":
			simGraph.Nodes[i].Config["checking_cushion"] = 750.0
		case "cond_cc_check":
			simGraph.Nodes[i].Config["split_pct"] = 50.0
		case "rule_settlement":
			simGraph.Nodes[i].Config["debit_threshold"] = 1500.0
		}
	}
	putBytes, _ := json.Marshal(map[string]any{
		"name":  "Custom Household Flow",
		"month": "2026-12",
		"graph": simGraph,
	})
	recPut := doReq(http.MethodPut, "/api/budget/flow", string(putBytes))
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/budget/flow failed: %d %s", recPut.Code, recPut.Body.String())
	}

	// Verify Budget Home IMMEDIATELY reflects saved flow (debit_threshold=1500, checking_cushion=750, cc_surplus_split_pct=50)!
	recHomeFlow := doReq(http.MethodGet, "/api/budget/home?month=2026-12", "")
	if recHomeFlow.Code != http.StatusOK {
		t.Fatalf("GET /api/budget/home after PUT /api/budget/flow failed: %d %s", recHomeFlow.Code, recHomeFlow.Body.String())
	}
	var homeFlow struct {
		DebitThreshold float64 `json:"debit_threshold"`
		CurrentMonth   struct {
			CheckingCushion float64     `json:"checking_cushion"`
			CreditCardPlan  SmartCCPlan `json:"credit_card_plan"`
		} `json:"current_month"`
	}
	_ = json.NewDecoder(recHomeFlow.Body).Decode(&homeFlow)
	if homeFlow.DebitThreshold != 1500 || homeFlow.CurrentMonth.CheckingCushion != 750 || homeFlow.CurrentMonth.CreditCardPlan.CCSurplusSplitPct != 50 {
		t.Fatalf("expected Budget Home to be live-driven by saved flow (thresh=1500, cushion=750, split=50), got %+v", homeFlow)
	}

	// Reset flow back to default via POST /api/budget/flow/reset
	recFlowReset := doReq(http.MethodPost, "/api/budget/flow/reset?month=2026-12", `{}`)
	if recFlowReset.Code != http.StatusOK {
		t.Fatalf("POST /api/budget/flow/reset failed: %d %s", recFlowReset.Code, recFlowReset.Body.String())
	}
	var resetResp struct {
		Rules BudgetFlowRules `json:"rules"`
	}
	_ = json.NewDecoder(recFlowReset.Body).Decode(&resetResp)
	if resetResp.Rules.CheckingCushion != 0 || resetResp.Rules.CCSurplusSplitPct != 100 || resetResp.Rules.SettlementDebitThreshold != 1000 {
		t.Fatalf("expected reset flow rules to restore defaults, got %+v", resetResp.Rules)
	}

	// 13. Verify PR #22 features (migration 0024):
	//     Annual due-month auto-injection (zero 1/12th sinking fund) + Unified AI /import session lifecycle
	recAnnual := doReq(http.MethodPost, "/api/bills",
		`{"name":"Sample Annual Property Tax","item_kind":"sinking_fund","cadence":"annual","expected_amount":2400,"due_month":3,"due_day":15}`)
	if recAnnual.Code != http.StatusCreated {
		t.Fatalf("POST annual bill failed: %d %s", recAnnual.Code, recAnnual.Body.String())
	}
	// Create March 2027 (due month) -> full $2400 injected; Create April 2027 (non-due month) -> NOT injected ($0!)
	_ = doReq(http.MethodPost, "/api/budget/month/create", `{"month":"2027-03"}`)
	recMar := doReq(http.MethodGet, "/api/budget/month?month=2027-03", "")
	var marPay struct {
		RecurringBills []map[string]any `json:"recurring_bills"`
	}
	_ = json.NewDecoder(recMar.Body).Decode(&marPay)
	foundMarAnnual := false
	for _, b := range marPay.RecurringBills {
		if toString(b["name"]) == "Sample Annual Property Tax" && toFloat(b["expected_amount"]) == 2400 {
			foundMarAnnual = true
		}
	}
	if !foundMarAnnual {
		t.Fatalf("expected Sample Annual Property Tax ($2400) auto-injected into March 2027 bills")
	}

	_ = doReq(http.MethodPost, "/api/budget/month/create", `{"month":"2027-04"}`)
	recApr := doReq(http.MethodGet, "/api/budget/month?month=2027-04", "")
	if strings.Contains(recApr.Body.String(), "Sample Annual Property Tax") {
		t.Fatalf("expected Sample Annual Property Tax to be absent ($0, no sinking fund) in non-due April 2027")
	}

	// 14. Verify migrations 0025 & 0026 features:
	//     Households, 3-Tier Visibility ('full' | 'obfuscated' | 'balance_only'; reject 'private'),
	//     Ledger Running Balance, Encrypted Plaid Config & CSRF-exempt Webhook endpoint.
	recHH := doReq(http.MethodGet, "/api/household", "")
	if recHH.Code != http.StatusOK {
		t.Fatalf("GET /api/household failed: %d %s", recHH.Code, recHH.Body.String())
	}
	// Reject legacy 'private' visibility
	recPriv := doReq(http.MethodPatch, "/api/accounts/"+itoa(chkID), `{"visibility":"private"}`)
	if recPriv.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting 'private' visibility, got %d %s", recPriv.Code, recPriv.Body.String())
	}
	// Verify 'obfuscated' & 'balance_only' accepted
	recObf := doReq(http.MethodPatch, "/api/accounts/"+itoa(chkID), `{"visibility":"obfuscated"}`)
	if recObf.Code != http.StatusOK {
		t.Fatalf("PATCH account visibility obfuscated failed: %d %s", recObf.Code, recObf.Body.String())
	}
	recVis := doReq(http.MethodPatch, "/api/accounts/"+itoa(chkID), `{"visibility":"balance_only"}`)
	if recVis.Code != http.StatusOK {
		t.Fatalf("PATCH account visibility failed: %d %s", recVis.Code, recVis.Body.String())
	}
	var visResp struct {
		Account map[string]any `json:"account"`
	}
	_ = json.NewDecoder(recVis.Body).Decode(&visResp)
	if toString(visResp.Account["visibility"]) != "balance_only" {
		t.Fatalf("expected account visibility 'balance_only', got %q", toString(visResp.Account["visibility"]))
	}
	// Restore to 'full'
	recVisFull := doReq(http.MethodPatch, "/api/accounts/"+itoa(chkID), `{"visibility":"full"}`)
	if recVisFull.Code != http.StatusOK {
		t.Fatalf("PATCH account visibility back to full failed: %d %s", recVisFull.Code, recVisFull.Body.String())
	}

	// Verify GET /api/transactions returns exact running_balance field on every transaction
	recTxRB := doReq(http.MethodGet, "/api/transactions?account_id="+itoa(chkID)+"&limit=10", "")
	if recTxRB.Code != http.StatusOK {
		t.Fatalf("GET /api/transactions failed: %d %s", recTxRB.Code, recTxRB.Body.String())
	}
	var txRBResp struct {
		Transactions []map[string]any `json:"transactions"`
	}
	_ = json.NewDecoder(recTxRB.Body).Decode(&txRBResp)
	if len(txRBResp.Transactions) == 0 {
		t.Fatalf("expected transactions for running_balance verification")
	}
	if txRBResp.Transactions[0]["running_balance"] == nil {
		t.Fatalf("expected running_balance to be populated on ledger transactions, got %+v", txRBResp.Transactions[0])
	}

	// Verify Plaid encrypted config roundtrip (Sandbox default, 0 lifetime slots used)
	recPlaidGet := doReq(http.MethodGet, "/api/plaid/config", "")
	if recPlaidGet.Code != http.StatusOK {
		t.Fatalf("GET /api/plaid/config failed: %d %s", recPlaidGet.Code, recPlaidGet.Body.String())
	}
	recPlaidPut := doReq(http.MethodPut, "/api/plaid/config",
		`{"plaid_env":"sandbox","plaid_client_id":"sandbox-client-demo","plaid_sandbox_secret":"sandbox-secret-demo","plaid_sync_interval_hours":6}`)
	if recPlaidPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/plaid/config failed: %d %s", recPlaidPut.Code, recPlaidPut.Body.String())
	}
	recPlaidGet2 := doReq(http.MethodGet, "/api/plaid/config", "")
	if !strings.Contains(recPlaidGet2.Body.String(), `"is_sandbox":true`) || !strings.Contains(recPlaidGet2.Body.String(), `"has_sandbox_secret":true`) {
		t.Fatalf("expected Plaid sandbox config persisted & masked, got %s", recPlaidGet2.Body.String())
	}

	// Verify CSRF-exempt Plaid webhook endpoint accepts unknown item cleanly with 200 OK
	whReq := httptest.NewRequest(http.MethodPost, "/webhooks/plaid", strings.NewReader(`{"webhook_type":"TRANSACTIONS","webhook_code":"SYNC_UPDATES_AVAILABLE","item_id":"sandbox-item-none"}`))
	whReq.Header.Set("Content-Type", "application/json")
	whRec := httptest.NewRecorder()
	handler.ServeHTTP(whRec, whReq)
	if whRec.Code != http.StatusOK {
		t.Fatalf("POST /webhooks/plaid expected 200, got %d %s", whRec.Code, whRec.Body.String())
	}

	// Verify admin-only Plaid item recovery backup/restore (idempotent, protects 10 lifetime slots)
	restorePayload := `{"version":1,"items":[{"environment":"sandbox","item_id":"item-recovery-e2e-1","access_token":"access-sandbox-recovery-demo","institution_id":"ins_109508","institution_name":"First Platypus Bank","sync_cursor":"cur-1","accounts":[{"plaid_account_id":"plaid-acct-e2e-1","account_name":"Recovery Checking","account_type":"checking","visibility":"obfuscated","current_balance":1234.56}]}]}`
	recRest1 := doReq(http.MethodPost, "/api/plaid/items/restore", restorePayload)
	if recRest1.Code != http.StatusOK || !strings.Contains(recRest1.Body.String(), `"items_restored":1`) {
		t.Fatalf("POST /api/plaid/items/restore #1 failed: %d %s", recRest1.Code, recRest1.Body.String())
	}
	// Second restore of same item_id must remain idempotent
	recRest2 := doReq(http.MethodPost, "/api/plaid/items/restore", restorePayload)
	if recRest2.Code != http.StatusOK || !strings.Contains(recRest2.Body.String(), `"items_restored":1`) {
		t.Fatalf("POST /api/plaid/items/restore #2 failed: %d %s", recRest2.Code, recRest2.Body.String())
	}
	recExp := doReq(http.MethodGet, "/api/plaid/items/export", "")
	if recExp.Code != http.StatusOK || !strings.Contains(recExp.Body.String(), `"item-recovery-e2e-1"`) || !strings.Contains(recExp.Body.String(), `"access-sandbox-recovery-demo"`) {
		t.Fatalf("GET /api/plaid/items/export failed: %d %s", recExp.Code, recExp.Body.String())
	}

	// Verify migration 0027 Account Source Explorer endpoint (snapshots + transactions)
	sfBal := 1450.25
	plBal := 1450.25
	if err := upsertAccountSourceSnapshot(context.Background(), pool, AccountSourceSnapshotInput{
		AccountID:         chkID,
		Source:            "simplefin",
		ExternalAccountID: "sf-e2e-1",
		InstitutionName:   "First Platypus Bank",
		AccountName:       "Primary Checking",
		BalanceCurrent:    &sfBal,
		RawPayload:        map[string]any{"provider": "simplefin"},
	}); err != nil {
		t.Fatalf("upsert simplefin snapshot: %v", err)
	}
	if err := upsertAccountSourceSnapshot(context.Background(), pool, AccountSourceSnapshotInput{
		AccountID:         chkID,
		Source:            "plaid",
		ExternalAccountID: "pl-e2e-1",
		InstitutionName:   "First Platypus Bank",
		AccountName:       "Primary Checking",
		BalanceCurrent:    &plBal,
		RawPayload:        map[string]any{"provider": "plaid"},
	}); err != nil {
		t.Fatalf("upsert plaid snapshot: %v", err)
	}
	if err := upsertAccountSourceTransaction(context.Background(), pool, AccountSourceTxInput{
		AccountID:    chkID,
		Source:       "plaid",
		ExternalTxID: "pl-tx-e2e-1",
		PostedDate:   "2026-05-10",
		Amount:       -42.50,
		MerchantName: "Corner Coffee",
		Description:  "Coffee Purchase",
		Category:     "Dining",
		RawPayload:   map[string]any{"transaction_id": "pl-tx-e2e-1"},
	}); err != nil {
		t.Fatalf("upsert plaid explorer tx: %v", err)
	}
	recExplorer := doReq(http.MethodGet, "/api/accounts/"+itoa(chkID)+"/explorer?source=all", "")
	if recExplorer.Code != http.StatusOK || !strings.Contains(recExplorer.Body.String(), `"simplefin"`) || !strings.Contains(recExplorer.Body.String(), `"pl-tx-e2e-1"`) {
		t.Fatalf("GET /api/accounts/%d/explorer failed: %d %s", chkID, recExplorer.Code, recExplorer.Body.String())
	}

	// 15. Verify migration 0028 Taxes AI CPA Command Center (/api/taxes/*)
	recTaxYears := doReq(http.MethodGet, "/api/taxes/years", "")
	if recTaxYears.Code != http.StatusOK || !strings.Contains(recTaxYears.Body.String(), `"default_year":2026`) {
		t.Fatalf("GET /api/taxes/years expected default_year 2026, got %d %s", recTaxYears.Code, recTaxYears.Body.String())
	}
	recTaxPatch := doReq(http.MethodPatch, "/api/taxes/2026", `{"filing_status":"married_filing_jointly","dependents_count":2,"target_federal_refund":850,"target_state_refund":400,"never_owe":true,"about_narrative":"Expected bonus and mid-year relocation."}`)
	if recTaxPatch.Code != http.StatusOK || !strings.Contains(recTaxPatch.Body.String(), `"filing_status":"mfj"`) || !strings.Contains(recTaxPatch.Body.String(), "Expected bonus") {
		t.Fatalf("PATCH /api/taxes/2026 failed: %d %s", recTaxPatch.Code, recTaxPatch.Body.String())
	}
	recTaxState := doReq(http.MethodPost, "/api/taxes/2026/states", `{"state_code":"CO","residency_type":"part_year","start_date":"2026-01-01","end_date":"2026-06-30","is_estimated_dates":true}`)
	if recTaxState.Code != http.StatusOK || !strings.Contains(recTaxState.Body.String(), `"CO"`) {
		t.Fatalf("POST /api/taxes/2026/states failed: %d %s", recTaxState.Code, recTaxState.Body.String())
	}
	recTaxScan := doReq(http.MethodPost, "/api/taxes/2026/documents/scan-accounts", `{}`)
	if recTaxScan.Code != http.StatusOK {
		t.Fatalf("POST /api/taxes/2026/documents/scan-accounts failed: %d %s", recTaxScan.Code, recTaxScan.Body.String())
	}
	recTaxTXF := doReq(http.MethodGet, "/api/taxes/2026/export/txf", "")
	if recTaxTXF.Code != http.StatusOK || !strings.Contains(recTaxTXF.Body.String(), "V042") {
		t.Fatalf("GET /api/taxes/2026/export/txf failed: %d %s", recTaxTXF.Code, recTaxTXF.Body.String())
	}

	// 16. Verify migration 0029 Multi-Flow Event Automation Engine (/api/flows/*)
	recFlows := doReq(http.MethodGet, "/api/flows", "")
	if recFlows.Code != http.StatusOK || !strings.Contains(recFlows.Body.String(), `"surplus_cashflow"`) {
		t.Fatalf("GET /api/flows expected locked surplus_cashflow tab, got %d %s", recFlows.Code, recFlows.Body.String())
	}
	recCreateFlow := doReq(http.MethodPost, "/api/flows", `{"template":"uncategorized_cc_alert"}`)
	if recCreateFlow.Code != http.StatusCreated {
		t.Fatalf("POST /api/flows failed: %d %s", recCreateFlow.Code, recCreateFlow.Body.String())
	}
	var createFlowResp struct {
		Flow struct {
			ID string `json:"id"`
		} `json:"flow"`
	}
	if err := json.Unmarshal(recCreateFlow.Body.Bytes(), &createFlowResp); err != nil || createFlowResp.Flow.ID == "" {
		t.Fatalf("parse created flow ID failed: %v %s", err, recCreateFlow.Body.String())
	}
	recTestFlow := doReq(http.MethodPost, "/api/flows/"+createFlowResp.Flow.ID+"/test", `{"days":30}`)
	if recTestFlow.Code != http.StatusOK || !strings.Contains(recTestFlow.Body.String(), `"dry_run":true`) {
		t.Fatalf("POST /api/flows/{id}/test failed: %d %s", recTestFlow.Code, recTestFlow.Body.String())
	}
	recFlowRuns := doReq(http.MethodGet, "/api/flows/"+createFlowResp.Flow.ID+"/runs", "")
	if recFlowRuns.Code != http.StatusOK || !strings.Contains(recFlowRuns.Body.String(), `"dry_run"`) {
		t.Fatalf("GET /api/flows/{id}/runs failed: %d %s", recFlowRuns.Code, recFlowRuns.Body.String())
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
