package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

// Server serves Streamable HTTP MCP (/mcp), OAuth 2.1 endpoints, and Settings MCP management APIs.
type Server struct {
	cfg             *config.Config
	store           Store
	authSvc         *auth.Service
	authStore       auth.Store
	registerLimiter *security.IPRateLimiter
	gatewayVerifier *GatewayVerifier

	mu              sync.RWMutex
	serverInfo      ServerInfo
	tools           map[string]ToolDefinition
	resources       map[string]ResourceDefinition
	dynamicProvider DynamicProvider
}

func defaultServerIcons(publicOrigin string) []Icon {
	origin := strings.TrimRight(strings.TrimSpace(publicOrigin), "/")
	if origin == "" {
		return nil
	}
	return []Icon{
		{Src: origin + "/mcp-icon.png", MIMEType: "image/png", Sizes: []string{"512x512"}},
		{Src: origin + "/logo.svg", MIMEType: "image/svg+xml", Sizes: []string{"any"}},
	}
}

// NewServer creates a new MCP server.
// If cfg.MCPGatewayIssuer is configured, the server automatically verifies short-lived Ed25519
// Trusted MCP Gateway JWT assertions against the gateway's JWKS endpoint.
func NewServer(cfg *config.Config, store Store, authSvc *auth.Service, authStore auth.Store) *Server {
	var gv *GatewayVerifier
	if cfg.MCPGatewayIssuer != "" {
		gv = NewGatewayVerifier(cfg.MCPGatewayIssuer, cfg.EffectiveMCPGatewayJWKSURL(), cfg.MCPResourceURL(), cfg.PublicOrigin, nil)
	}
	return &Server{
		cfg:             cfg,
		store:           store,
		authSvc:         authSvc,
		authStore:       authStore,
		registerLimiter: security.NewIPRateLimiter(10, time.Minute),
		gatewayVerifier: gv,
		serverInfo: ServerInfo{
			Name:       cfg.AppSlug,
			Title:      cfg.AppName,
			Version:    "1.0.0",
			WebsiteURL: cfg.PublicOrigin,
			Icons:      defaultServerIcons(cfg.PublicOrigin),
		},
		tools:     make(map[string]ToolDefinition),
		resources: make(map[string]ResourceDefinition),
	}
}

// SetDynamicProvider attaches a dynamic tool/resource provider (used by MCP Gateway / proxy apps).
func (s *Server) SetDynamicProvider(p DynamicProvider) {
	s.mu.Lock()
	s.dynamicProvider = p
	s.mu.Unlock()
}

// SetGatewayHTTPClient overrides the HTTP client used by the Trusted Gateway JWKS verifier.
func (s *Server) SetGatewayHTTPClient(c *http.Client) {
	if s.gatewayVerifier != nil {
		s.gatewayVerifier.SetHTTPClient(c)
	}
}

// SetServerInfo customizes MCP serverInfo metadata (icons, description, title, instructions).
func (s *Server) SetServerInfo(info ServerInfo) {
	s.mu.Lock()
	if info.Name == "" {
		info.Name = s.cfg.AppSlug
	}
	if info.Title == "" {
		info.Title = s.cfg.AppName
	}
	if info.Version == "" {
		info.Version = "1.0.0"
	}
	if info.WebsiteURL == "" {
		info.WebsiteURL = s.cfg.PublicOrigin
	}
	if len(info.Icons) == 0 {
		info.Icons = defaultServerIcons(s.cfg.PublicOrigin)
	}
	s.serverInfo = info
	s.mu.Unlock()
}

// RegisterTool adds a domain tool to the MCP registry.
func (s *Server) RegisterTool(def ToolDefinition) {
	if def.RequiredScope == "" {
		def.RequiredScope = ScopeRead
	}
	if def.InputSchema == nil {
		def.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	s.mu.Lock()
	s.tools[def.Name] = def
	s.mu.Unlock()
}

// RegisterResource adds an MCP resource (such as a ui:// MCP App view) to the server.
func (s *Server) RegisterResource(def ResourceDefinition) {
	s.mu.Lock()
	s.resources[def.URI] = def
	s.mu.Unlock()
}

// RegisterRoutes mounts discovery, OAuth 2.1, /mcp, and /api/settings/mcp/* routes.
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.handleProtectedResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.handleProtectedResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.handleAuthServerMetadata)
	mux.HandleFunc("POST /register", s.handleRegister)
	mux.HandleFunc("GET /authorize", s.handleAuthorizeGet)
	mux.HandleFunc("POST /authorize", s.handleAuthorizePost)
	mux.HandleFunc("POST /token", s.handleToken)
	mux.HandleFunc("POST /revoke", s.handleRevoke)

	mux.HandleFunc("POST /mcp", s.handleMCPPost)
	mux.HandleFunc("GET /mcp", s.handleMCPGet)
	mux.HandleFunc("DELETE /mcp", s.handleMCPDelete)

	// Self-service Settings → Connected AI & MCP Clients endpoints.
	mux.Handle("GET /api/settings/mcp", s.authSvc.RequireAuth(http.HandlerFunc(s.handleSettingsOverview)))
	mux.Handle("DELETE /api/settings/mcp/clients/{id}", s.authSvc.RequireAuth(http.HandlerFunc(s.handleRevokeClient)))
	mux.Handle("POST /api/settings/mcp/pats", s.authSvc.RequireAuth(http.HandlerFunc(s.handleCreatePAT)))
	mux.Handle("DELETE /api/settings/mcp/pats/{id}", s.authSvc.RequireAuth(http.HandlerFunc(s.handleRevokePAT)))
	mux.Handle("POST /api/settings/mcp/static-clients", s.authSvc.RequireAdmin(http.HandlerFunc(s.handleCreateStaticClient)))
}

func (s *Server) authenticateBearer(r *http.Request) (*Principal, error) {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(hdr, "Bearer ") {
		return nil, ErrUnauthorized
	}
	raw := strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer "))
	if raw == "" {
		return nil, ErrUnauthorized
	}

	// Trusted MCP Gateway SSO assertion (short-lived Ed25519 JWT carrying Google sub + email).
	if s.gatewayVerifier != nil && strings.Count(raw, ".") == 2 {
		claims, err := s.gatewayVerifier.Verify(r.Context(), raw)
		if err != nil {
			return nil, ErrUnauthorized
		}
		user, err := s.authSvc.ResolveFederatedUser(r.Context(), claims.Subject, claims.Email, claims.Name)
		if err != nil {
			_ = s.authStore.RecordAudit(r.Context(), "mcp.gateway.denied", "", "gateway", map[string]any{"email": claims.Email})
			return nil, ErrUnauthorized
		}
		scopes := normalizeScopes(claims.Scope, user.Role == "admin")
		clientID := "gateway"
		if claims.AZP != "" {
			clientID = "gateway:" + claims.AZP
		}
		return &Principal{
			UserID:    user.ID,
			ClientID:  clientID,
			Scopes:    scopes,
			TokenKind: "gateway_jwt",
		}, nil
	}

	hash := security.HashToken(s.cfg.SessionKey, raw)

	lookupPAT := func() (*Principal, error) {
		pat, err := s.store.GetPATByHash(r.Context(), hash)
		if err != nil {
			return nil, ErrUnauthorized
		}
		_ = s.store.TouchPAT(r.Context(), pat.ID)
		return &Principal{
			UserID:    pat.UserID,
			ClientID:  "pat:" + pat.ID,
			Scopes:    pat.Scopes,
			TokenKind: "pat",
		}, nil
	}

	if strings.HasPrefix(raw, s.cfg.TokenPrefix("pat")) {
		return lookupPAT()
	}

	tok, err := s.store.GetOAuthTokenByHash(r.Context(), hash)
	if err == nil && tok.TokenType == "access" && tok.RevokedAt == nil && !time.Now().After(tok.ExpiresAt) {
		_ = s.store.TouchClient(r.Context(), tok.ClientID)
		return &Principal{
			UserID:    tok.UserID,
			ClientID:  tok.ClientID,
			Scopes:    tok.Scopes,
			TokenKind: "oauth",
		}, nil
	}

	// Fallback to PAT lookup so migrated legacy PAT prefixes continue working seamlessly.
	return lookupPAT()
}

func (s *Server) writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, s.cfg.PublicOrigin))
	writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
}

func (s *Server) handleMCPGet(w http.ResponseWriter, r *http.Request) {
	if !security.CheckDNSRebinding(s.cfg, r) {
		http.Error(w, "Misdirected Request", http.StatusMisdirectedRequest)
		return
	}
	if _, err := s.authenticateBearer(r); err != nil {
		s.writeUnauthorized(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (s *Server) handleMCPDelete(w http.ResponseWriter, r *http.Request) {
	if !security.CheckDNSRebinding(s.cfg, r) {
		http.Error(w, "Misdirected Request", http.StatusMisdirectedRequest)
		return
	}
	if _, err := s.authenticateBearer(r); err != nil {
		s.writeUnauthorized(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMCPPost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")

	if !security.CheckDNSRebinding(s.cfg, r) {
		http.Error(w, "Misdirected Request", http.StatusMisdirectedRequest)
		return
	}
	principal, err := s.authenticateBearer(r)
	if err != nil {
		s.writeUnauthorized(w)
		return
	}

	var rpc struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&rpc); err != nil {
		writeJSON(w, http.StatusBadRequest, rpcError(nil, -32700, "parse error"))
		return
	}

	switch rpc.Method {
	case "initialize":
		s.mu.RLock()
		info := s.serverInfo
		dyn := s.dynamicProvider
		hasResources := len(s.resources) > 0
		hasUIApps := false
		for uri := range s.resources {
			if strings.HasPrefix(uri, "ui://") {
				hasUIApps = true
				break
			}
		}
		s.mu.RUnlock()

		instructions := info.Instructions
		if dyn != nil {
			if dyn.HasUIApps(r.Context(), principal) {
				hasUIApps = true
				hasResources = true
			} else if !hasResources {
				if dynRes, err := dyn.ListResources(r.Context(), principal); err == nil && len(dynRes) > 0 {
					hasResources = true
				}
			}
			if extra := strings.TrimSpace(dyn.Instructions(r.Context(), principal)); extra != "" {
				if instructions != "" {
					instructions = instructions + "\n\n" + extra
				} else {
					instructions = extra
				}
			}
		}

		caps := map[string]any{
			"tools": map[string]any{"listChanged": dyn != nil},
		}
		if hasResources {
			caps["resources"] = map[string]any{"listChanged": dyn != nil, "subscribe": false}
		}
		if hasUIApps {
			caps["extensions"] = map[string]any{
				"io.modelcontextprotocol/ui": map[string]any{},
			}
		}

		res := map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    caps,
			"serverInfo":      info,
		}
		if instructions != "" {
			res["instructions"] = instructions
		}
		writeJSON(w, http.StatusOK, rpcResult(rpc.ID, res))
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		writeJSON(w, http.StatusOK, rpcResult(rpc.ID, map[string]any{}))
	case "tools/list":
		s.mu.RLock()
		dyn := s.dynamicProvider
		names := make([]string, 0, len(s.tools))
		for k := range s.tools {
			names = append(names, k)
		}
		sort.Strings(names)
		list := make([]map[string]any, 0, len(names))
		seen := make(map[string]struct{}, len(names))
		for _, k := range names {
			t := s.tools[k]
			if !principal.HasScope(t.RequiredScope) {
				continue
			}
			item := map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": t.InputSchema,
			}
			if t.Title != "" {
				item["title"] = t.Title
			}
			if len(t.OutputSchema) > 0 {
				item["outputSchema"] = t.OutputSchema
			}
			if len(t.Annotations) > 0 {
				item["annotations"] = t.Annotations
			}
			if len(t.Meta) > 0 {
				item["_meta"] = t.Meta
			}
			list = append(list, item)
			seen[t.Name] = struct{}{}
		}
		s.mu.RUnlock()

		if dyn != nil {
			dynTools, err := dyn.ListTools(r.Context(), principal)
			if err != nil {
				writeJSON(w, http.StatusOK, rpcError(rpc.ID, -32603, err.Error()))
				return
			}
			sort.Slice(dynTools, func(i, j int) bool { return dynTools[i].Name < dynTools[j].Name })
			for _, t := range dynTools {
				if _, dup := seen[t.Name]; dup {
					continue
				}
				if t.RequiredScope != "" && !principal.HasScope(t.RequiredScope) {
					continue
				}
				schema := t.InputSchema
				if schema == nil {
					schema = map[string]any{"type": "object", "properties": map[string]any{}}
				}
				item := map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"inputSchema": schema,
				}
				if t.Title != "" {
					item["title"] = t.Title
				}
				if len(t.OutputSchema) > 0 {
					item["outputSchema"] = t.OutputSchema
				}
				if len(t.Annotations) > 0 {
					item["annotations"] = t.Annotations
				}
				if len(t.Meta) > 0 {
					item["_meta"] = t.Meta
				}
				list = append(list, item)
				seen[t.Name] = struct{}{}
			}
		}

		writeJSON(w, http.StatusOK, rpcResult(rpc.ID, map[string]any{"tools": list}))
	case "resources/list":
		s.mu.RLock()
		dyn := s.dynamicProvider
		uris := make([]string, 0, len(s.resources))
		for u := range s.resources {
			uris = append(uris, u)
		}
		sort.Strings(uris)
		list := make([]map[string]any, 0, len(uris))
		seen := make(map[string]struct{}, len(uris))
		for _, u := range uris {
			res := s.resources[u]
			list = append(list, resourceToMap(res))
			seen[res.URI] = struct{}{}
		}
		s.mu.RUnlock()

		if dyn != nil {
			dynRes, err := dyn.ListResources(r.Context(), principal)
			if err != nil {
				writeJSON(w, http.StatusOK, rpcError(rpc.ID, -32603, err.Error()))
				return
			}
			sort.Slice(dynRes, func(i, j int) bool { return dynRes[i].URI < dynRes[j].URI })
			for _, res := range dynRes {
				if _, dup := seen[res.URI]; dup {
					continue
				}
				list = append(list, resourceToMap(res))
				seen[res.URI] = struct{}{}
			}
		}

		writeJSON(w, http.StatusOK, rpcResult(rpc.ID, map[string]any{"resources": list}))
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(rpc.Params, &p); err != nil || strings.TrimSpace(p.URI) == "" {
			writeJSON(w, http.StatusOK, rpcError(rpc.ID, -32602, "invalid params"))
			return
		}
		s.mu.RLock()
		resDef, ok := s.resources[p.URI]
		dyn := s.dynamicProvider
		s.mu.RUnlock()
		if ok && resDef.Read != nil {
			text, err := resDef.Read(r.Context(), principal)
			if err != nil {
				writeJSON(w, http.StatusOK, rpcError(rpc.ID, -32603, err.Error()))
				return
			}
			entry := map[string]any{
				"uri":  resDef.URI,
				"text": text,
			}
			if resDef.MIMEType != "" {
				entry["mimeType"] = resDef.MIMEType
			}
			if len(resDef.Meta) > 0 {
				entry["_meta"] = resDef.Meta
			}
			writeJSON(w, http.StatusOK, rpcResult(rpc.ID, map[string]any{
				"contents": []map[string]any{entry},
			}))
			return
		}
		if dyn != nil {
			content, found, err := dyn.ReadResource(r.Context(), principal, p.URI)
			if err != nil {
				writeJSON(w, http.StatusOK, rpcError(rpc.ID, -32603, err.Error()))
				return
			}
			if found && content != nil {
				entry := map[string]any{
					"uri": content.URI,
				}
				if content.URI == "" {
					entry["uri"] = p.URI
				}
				if content.Blob != "" {
					entry["blob"] = content.Blob
				} else {
					entry["text"] = content.Text
				}
				if content.MIMEType != "" {
					entry["mimeType"] = content.MIMEType
				}
				if len(content.Meta) > 0 {
					entry["_meta"] = content.Meta
				}
				writeJSON(w, http.StatusOK, rpcResult(rpc.ID, map[string]any{
					"contents": []map[string]any{entry},
				}))
				return
			}
		}
		writeJSON(w, http.StatusOK, rpcError(rpc.ID, -32002, "resource not found"))
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(rpc.Params, &p); err != nil {
			writeJSON(w, http.StatusOK, rpcError(rpc.ID, -32602, "invalid params"))
			return
		}
		s.mu.RLock()
		tool, ok := s.tools[p.Name]
		dyn := s.dynamicProvider
		s.mu.RUnlock()
		if ok {
			if !principal.HasScope(tool.RequiredScope) {
				writeJSON(w, http.StatusForbidden, rpcError(rpc.ID, -32003, "insufficient scope"))
				return
			}
			_ = s.authStore.RecordAudit(r.Context(), "mcp.tool.called", principal.UserID, principal.ClientID, map[string]any{"tool": tool.Name})
			res, err := tool.Handler(r.Context(), principal, p.Arguments)
			if err != nil {
				writeJSON(w, http.StatusOK, rpcResult(rpc.ID, map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				}))
				return
			}
			switch typed := res.(type) {
			case *ToolResult:
				if typed != nil {
					writeJSON(w, http.StatusOK, rpcResult(rpc.ID, typed))
					return
				}
			case ToolResult:
				writeJSON(w, http.StatusOK, rpcResult(rpc.ID, typed))
				return
			}
			b, _ := json.Marshal(res)
			writeJSON(w, http.StatusOK, rpcResult(rpc.ID, map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(b)}},
			}))
			return
		}
		if dyn != nil {
			_ = s.authStore.RecordAudit(r.Context(), "mcp.tool.called", principal.UserID, principal.ClientID, map[string]any{"tool": p.Name, "dynamic": true})
			res, found, err := dyn.CallTool(r.Context(), principal, p.Name, p.Arguments)
			if err != nil {
				writeJSON(w, http.StatusOK, rpcResult(rpc.ID, map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				}))
				return
			}
			if found && res != nil {
				writeJSON(w, http.StatusOK, rpcResult(rpc.ID, res))
				return
			}
		}
		writeJSON(w, http.StatusOK, rpcError(rpc.ID, -32601, "unknown tool"))
	default:
		writeJSON(w, http.StatusOK, rpcError(rpc.ID, -32601, "method not found"))
	}
}

func resourceToMap(res ResourceDefinition) map[string]any {
	item := map[string]any{
		"uri":  res.URI,
		"name": res.Name,
	}
	if res.Title != "" {
		item["title"] = res.Title
	}
	if res.Description != "" {
		item["description"] = res.Description
	}
	if res.MIMEType != "" {
		item["mimeType"] = res.MIMEType
	}
	if len(res.Meta) > 0 {
		item["_meta"] = res.Meta
	}
	return item
}

func (s *Server) handleSettingsOverview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, _ := auth.UserFromContext(r.Context())
	clients, err := s.store.ListActiveClients(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "load_clients_failed"})
		return
	}
	pats, err := s.store.ListPATsByUser(r.Context(), user.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "load_pats_failed"})
		return
	}
	if clients == nil {
		clients = []*OAuthClient{}
	}
	if pats == nil {
		pats = []*PersonalAccessToken{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mcp_url": s.cfg.MCPResourceURL(),
		"clients": clients,
		"pats":    pats,
	})
}

func (s *Server) handleRevokeClient(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id := r.PathValue("id")
	if err := s.store.RevokeClient(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "revoke_failed"})
		return
	}
	_ = s.authStore.RecordAudit(r.Context(), "mcp.client.revoked", user.ID, id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCreatePAT(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	var req struct {
		Name       string   `json:"name"`
		Scopes     []string `json:"scopes"`
		ExpiryDays int      `json:"expiry_days"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name_required"})
		return
	}
	scopes := normalizeScopes(strings.Join(req.Scopes, " "), user.Role == "admin")
	rawToken, err := security.RandomToken(s.cfg.TokenPrefix("pat"), 32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "token_gen_failed"})
		return
	}
	var exp *time.Time
	if req.ExpiryDays > 0 {
		t := time.Now().UTC().Add(time.Duration(req.ExpiryDays) * 24 * time.Hour)
		exp = &t
	}
	pat := &PersonalAccessToken{
		UserID:        user.ID,
		Name:          name,
		TokenHash:     security.HashToken(s.cfg.SessionKey, rawToken),
		DisplayPrefix: security.DisplayPrefix(rawToken),
		Scopes:        scopes,
		ExpiresAt:     exp,
	}
	if err := s.store.CreatePAT(r.Context(), pat); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "create_pat_failed"})
		return
	}
	_ = s.authStore.RecordAudit(r.Context(), "mcp.pat.created", user.ID, "pat:"+pat.ID, map[string]any{"scopes": scopes})
	writeJSON(w, http.StatusCreated, map[string]any{
		"pat":   pat,
		"token": rawToken, // Displayed once at creation.
	})
}

func (s *Server) handleRevokePAT(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id := r.PathValue("id")
	if err := s.store.RevokePAT(r.Context(), id, user.ID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return
	}
	_ = s.authStore.RecordAudit(r.Context(), "mcp.pat.revoked", user.ID, "pat:"+id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCreateStaticClient(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil || len(req.RedirectURIs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	for _, ru := range req.RedirectURIs {
		if !isValidRedirectURI(ru) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_redirect_uri"})
			return
		}
	}
	cid, _ := security.RandomToken(s.cfg.AppSlug+"_static_", 18)
	secret, _ := security.RandomToken(s.cfg.AppSlug+"_sec_", 32)
	now := time.Now().UTC()
	c := &OAuthClient{
		ClientID:                cid,
		ClientName:              strings.TrimSpace(req.ClientName),
		ClientSecretHash:        security.HashToken(s.cfg.SessionKey, secret),
		RedirectURIs:            req.RedirectURIs,
		TokenEndpointAuthMethod: "client_secret_post",
		RegistrationMode:        "static",
		Status:                  "active",
		ApprovedByUserID:        user.ID,
		ApprovedAt:              &now,
		CreatedAt:               now,
	}
	if err := s.store.CreateClient(r.Context(), c); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "create_failed"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":     cid,
		"client_secret": secret, // Shown once.
		"client_name":   c.ClientName,
	})
}

func rpcResult(id any, res any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": res}
}

func rpcError(id any, code int, msg string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
