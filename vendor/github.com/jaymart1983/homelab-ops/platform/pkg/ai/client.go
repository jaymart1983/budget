// Package ai provides a pluggable, multi-user-scoped AI client for MWAP applications.
//
// It supports routing LLM requests through an internal agy bridge (AI_PROVIDER=agy or auto)
// with strict multi-user isolation headers (X-MWAP-App, X-MWAP-User-ID, X-MWAP-Thread-ID),
// automatic fail-over to the Gemini REST API on 5xx/501/transport errors when GEMINI_API_KEY
// is configured, standalone AI_PROVIDER=gemini execution, and direct Gemini API bypass for
// image-generation models.
package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
)

const (
	// ProviderAuto uses the agy bridge when AI_BRIDGE_URL + AI_BRIDGE_TOKEN are configured,
	// falling back automatically to GEMINI_API_KEY.
	ProviderAuto = "auto"
	// ProviderAgy prefers the agy bridge and falls back to GEMINI_API_KEY on 5xx/501/network errors.
	ProviderAgy = "agy"
	// ProviderGemini routes directly to the Gemini REST API.
	ProviderGemini = "gemini"

	// DefaultGeminiModel is used when neither request nor config specifies a model.
	DefaultGeminiModel = "gemini-2.5-flash"
	// DefaultGeminiBaseURL is the Google Generative Language v1beta REST endpoint.
	DefaultGeminiBaseURL = "https://generativelanguage.googleapis.com/v1beta"

	// Multi-user isolation headers sent to the internal agy bridge.
	HeaderApp      = "X-MWAP-App"
	HeaderUserID   = "X-MWAP-User-ID"
	HeaderThreadID = "X-MWAP-Thread-ID"

	maxResponseBytes = 16 << 20 // 16 MiB
)

// Config controls provider routing, bridge auth, Gemini fallback, and default app scoping.
type Config struct {
	// Provider selects routing mode: "auto" (default), "agy", or "gemini".
	Provider string
	// BridgeURL is the base URL of the agy bridge (e.g. http://agy-homelab:8787).
	BridgeURL string
	// BridgeToken is the Bearer token authenticating requests to BridgeURL.
	BridgeToken string
	// GeminiAPIKey is the standalone / fallback Gemini API key (and required for image models).
	GeminiAPIKey string
	// GeminiModel is the default model name (defaults to DefaultGeminiModel).
	GeminiModel string
	// GeminiBaseURL overrides DefaultGeminiBaseURL (useful in tests or proxies).
	GeminiBaseURL string
	// AppSlug identifies the calling MWAP application in X-MWAP-App.
	AppSlug string
	// HTTPClient overrides the default HTTP client.
	HTTPClient *http.Client
}

// Scope carries per-request multi-user isolation metadata.
type Scope struct {
	AppSlug  string
	UserID   string
	ThreadID string
}

// GeminiCallOptions configures DoGeminiGenerateContent.
type GeminiCallOptions struct {
	// Config overrides env-loaded defaults when individual fields are non-empty.
	Config Config
	// AppSlug overrides Config.AppSlug / APP_SLUG for X-MWAP-App.
	AppSlug string
	// UserID sets X-MWAP-User-ID for strict per-user isolation.
	UserID string
	// ThreadID sets X-MWAP-Thread-ID for per-thread session continuity.
	ThreadID string
	// GeminiAPIKey overrides Config.GeminiAPIKey / GEMINI_API_KEY when non-empty.
	GeminiAPIKey string
	// HTTPClient overrides the HTTP client used for this call.
	HTTPClient *http.Client
}

// RawResponse captures the raw HTTP response from either the agy bridge or Gemini REST API.
type RawResponse struct {
	StatusCode int
	Body       []byte
	Provider   string // ProviderAgy or ProviderGemini
	Header     http.Header
}

// Message represents a chat turn in CompleteRequest.
type Message struct {
	Role    string `json:"role"` // "user" | "assistant" | "model" | "system"
	Content string `json:"content"`
}

// Attachment represents an optional file/image attached to CompleteRequest.
type Attachment struct {
	Name         string `json:"name,omitempty"`
	MimeType     string `json:"mime_type,omitempty"`
	PathOrBase64 string `json:"path_or_base64,omitempty"`
	Data         []byte `json:"-"`
}

// CompleteRequest is the structured multi-user completion request accepted by Client.Complete.
type CompleteRequest struct {
	AppSlug      string         `json:"app_slug,omitempty"`
	UserID       string         `json:"user_id,omitempty"`
	ThreadID     string         `json:"thread_id,omitempty"`
	Model        string         `json:"model,omitempty"`
	SystemPrompt string         `json:"system_prompt,omitempty"`
	Prompt       string         `json:"prompt,omitempty"`
	Messages     []Message      `json:"messages,omitempty"`
	Attachments  []Attachment   `json:"attachments,omitempty"`
	JSONMode     bool           `json:"json_mode,omitempty"`
	JSONSchema   map[string]any `json:"json_schema,omitempty"`
	UseWebSearch bool           `json:"use_web_search,omitempty"`
	Temperature  *float64       `json:"temperature,omitempty"`
	MaxTokens    int            `json:"max_tokens,omitempty"`
}

// CompleteResponse is the normalized completion result returned by Client.Complete.
type CompleteResponse struct {
	Text           string         `json:"text"`
	Model          string         `json:"model,omitempty"`
	Provider       string         `json:"provider,omitempty"`
	ConversationID string         `json:"conversation_id,omitempty"`
	Raw            []byte         `json:"-"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

// LoadConfig reads AI provider settings from process environment variables.
// An optional appPrefix (e.g. "CLOSET") enables <PREFIX>_AI_PROVIDER, <PREFIX>_AI_BRIDGE_URL,
// <PREFIX>_AI_BRIDGE_TOKEN, <PREFIX>_GEMINI_API_KEY, and <PREFIX>_GEMINI_MODEL overrides
// ahead of the standard generic container variables.
func LoadConfig(appPrefix ...string) Config {
	prefix := ""
	if len(appPrefix) > 0 {
		prefix = strings.TrimSpace(appPrefix[0])
	}
	return LoadConfigFrom(prefix, os.LookupEnv)
}

// LoadConfigFrom reads AI provider settings from a custom env lookup (ideal for unit tests).
func LoadConfigFrom(appPrefix string, lookup func(string) (string, bool)) Config {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	upperPrefix := strings.ToUpper(strings.Trim(strings.TrimSpace(appPrefix), "_"))
	getAny := func(keys ...string) string {
		if upperPrefix != "" {
			for _, k := range keys {
				if v, ok := lookup(upperPrefix + "_" + k); ok && strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
		}
		for _, k := range keys {
			if v, ok := lookup(k); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}

	provider := normalizeProvider(getAny("AI_PROVIDER"))
	bridgeURL := strings.TrimRight(getAny("AI_BRIDGE_URL", "CHAT_BRIDGE_URL"), "/")
	bridgeToken := getAny("AI_BRIDGE_TOKEN", "CHAT_BRIDGE_TOKEN")
	geminiKey := getAny("GEMINI_API_KEY")
	geminiModel := getAny("GEMINI_MODEL")
	if geminiModel == "" {
		geminiModel = DefaultGeminiModel
	}
	geminiBaseURL := strings.TrimRight(getAny("GEMINI_BASE_URL"), "/")
	if geminiBaseURL == "" {
		geminiBaseURL = DefaultGeminiBaseURL
	}
	appSlug := strings.ToLower(getAny("APP_SLUG"))

	return Config{
		Provider:      provider,
		BridgeURL:     bridgeURL,
		BridgeToken:   bridgeToken,
		GeminiAPIKey:  geminiKey,
		GeminiModel:   geminiModel,
		GeminiBaseURL: geminiBaseURL,
		AppSlug:       appSlug,
	}
}

// FromPlatformConfig builds an ai.Config from a loaded platform *config.Config,
// preserving env fallbacks for any unset fields.
func FromPlatformConfig(cfg *config.Config) Config {
	out := LoadConfig()
	if cfg == nil {
		return out
	}
	if strings.TrimSpace(cfg.AIProvider) != "" {
		out.Provider = normalizeProvider(cfg.AIProvider)
	}
	if strings.TrimSpace(cfg.AIBridgeURL) != "" {
		out.BridgeURL = strings.TrimRight(strings.TrimSpace(cfg.AIBridgeURL), "/")
	}
	if strings.TrimSpace(cfg.AIBridgeToken) != "" {
		out.BridgeToken = strings.TrimSpace(cfg.AIBridgeToken)
	}
	if strings.TrimSpace(cfg.GeminiAPIKey) != "" {
		out.GeminiAPIKey = strings.TrimSpace(cfg.GeminiAPIKey)
	}
	if strings.TrimSpace(cfg.GeminiModel) != "" {
		out.GeminiModel = strings.TrimSpace(cfg.GeminiModel)
	}
	if strings.TrimSpace(cfg.AppSlug) != "" {
		out.AppSlug = strings.ToLower(strings.TrimSpace(cfg.AppSlug))
	}
	return out.normalized()
}

// BridgeConfigured reports whether both BridgeURL and BridgeToken are non-empty.
func (c Config) BridgeConfigured() bool {
	return strings.TrimSpace(c.BridgeURL) != "" && strings.TrimSpace(c.BridgeToken) != ""
}

// IsConfigured reports whether either the agy bridge (when provider != "gemini")
// or a Gemini API key is configured.
func (c Config) IsConfigured() bool {
	n := c.normalized()
	if n.Provider != ProviderGemini && n.BridgeConfigured() {
		return true
	}
	return n.GeminiAPIKey != ""
}

// ShouldUseAgy reports whether non-image requests should attempt the agy bridge first.
func (c Config) ShouldUseAgy() bool {
	n := c.normalized()
	return (n.Provider == ProviderAgy || n.Provider == ProviderAuto) && n.BridgeConfigured()
}

func (c Config) normalized() Config {
	out := c
	out.Provider = normalizeProvider(out.Provider)
	out.BridgeURL = strings.TrimRight(strings.TrimSpace(out.BridgeURL), "/")
	out.BridgeToken = strings.TrimSpace(out.BridgeToken)
	out.GeminiAPIKey = strings.TrimSpace(out.GeminiAPIKey)
	out.GeminiModel = strings.TrimSpace(out.GeminiModel)
	if out.GeminiModel == "" {
		out.GeminiModel = DefaultGeminiModel
	}
	out.GeminiBaseURL = strings.TrimRight(strings.TrimSpace(out.GeminiBaseURL), "/")
	if out.GeminiBaseURL == "" {
		out.GeminiBaseURL = DefaultGeminiBaseURL
	}
	out.AppSlug = strings.ToLower(strings.TrimSpace(out.AppSlug))
	return out
}

func mergeConfig(base, override Config) Config {
	out := base
	if strings.TrimSpace(override.Provider) != "" {
		out.Provider = override.Provider
	}
	if strings.TrimSpace(override.BridgeURL) != "" {
		out.BridgeURL = override.BridgeURL
	}
	if strings.TrimSpace(override.BridgeToken) != "" {
		out.BridgeToken = override.BridgeToken
	}
	if strings.TrimSpace(override.GeminiAPIKey) != "" {
		out.GeminiAPIKey = override.GeminiAPIKey
	}
	if strings.TrimSpace(override.GeminiModel) != "" {
		out.GeminiModel = override.GeminiModel
	}
	if strings.TrimSpace(override.GeminiBaseURL) != "" {
		out.GeminiBaseURL = override.GeminiBaseURL
	}
	if strings.TrimSpace(override.AppSlug) != "" {
		out.AppSlug = override.AppSlug
	}
	if override.HTTPClient != nil {
		out.HTTPClient = override.HTTPClient
	}
	return out.normalized()
}

func normalizeProvider(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ProviderAgy:
		return ProviderAgy
	case ProviderGemini:
		return ProviderGemini
	default:
		return ProviderAuto
	}
}

// IsImageModel reports whether the requested model is an image-generation / pixel-editing model
// that must bypass the text/agent agy bridge and route directly to the Gemini API.
func IsImageModel(model string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "image")
}

// IsConfigured reports whether EITHER the agy bridge (from env, unless AI_PROVIDER=gemini)
// OR a Gemini API key (passed directly or via GEMINI_API_KEY env) is configured.
func IsConfigured(geminiAPIKey string) bool {
	cfg := LoadConfig()
	if strings.TrimSpace(geminiAPIKey) != "" {
		cfg.GeminiAPIKey = strings.TrimSpace(geminiAPIKey)
	}
	return cfg.IsConfigured()
}

// Client executes multi-user-scoped AI completions and Gemini generateContent calls
// with pluggable agy primary routing and automatic Gemini REST fallback.
type Client struct {
	cfg        Config
	httpClient *http.Client
}

// NewClient constructs a Client from cfg (filling unspecified fields from defaults).
func NewClient(cfg Config) *Client {
	n := cfg.normalized()
	hc := n.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 120 * time.Second}
	}
	return &Client{cfg: n, httpClient: hc}
}

// Config returns the normalized effective configuration for the client.
func (c *Client) Config() Config {
	return c.cfg
}

// IsConfigured reports whether the client has either agy bridge or Gemini API credentials configured.
func (c *Client) IsConfigured() bool {
	return c.cfg.IsConfigured()
}

// Complete sends a structured, multi-user-scoped completion request to POST <AI_BRIDGE_URL>/api/ai/complete
// when agy is active, falling back automatically to the Gemini REST API when AI_PROVIDER=gemini
// or on bridge 5xx/501/transport failure.
func (c *Client) Complete(ctx context.Context, req CompleteRequest) (*CompleteResponse, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = c.cfg.GeminiModel
	}
	appSlug := strings.TrimSpace(req.AppSlug)
	if appSlug == "" {
		appSlug = c.cfg.AppSlug
	}
	scope := Scope{
		AppSlug:  appSlug,
		UserID:   strings.TrimSpace(req.UserID),
		ThreadID: strings.TrimSpace(req.ThreadID),
	}

	// Pixel image models always bypass the agy bridge and call Gemini directly.
	if IsImageModel(model) {
		return c.completeViaGemini(ctx, req, model)
	}

	if c.cfg.ShouldUseAgy() {
		res, fallback, err := c.completeViaAgy(ctx, req, scope, model)
		if err == nil {
			return res, nil
		}
		if fallback && c.cfg.GeminiAPIKey != "" {
			return c.completeViaGemini(ctx, req, model)
		}
		return nil, err
	}

	return c.completeViaGemini(ctx, req, model)
}

func (c *Client) completeViaAgy(ctx context.Context, req CompleteRequest, scope Scope, model string) (*CompleteResponse, bool, error) {
	wire := req
	wire.AppSlug = scope.AppSlug
	wire.UserID = scope.UserID
	wire.ThreadID = scope.ThreadID
	wire.Model = model
	if len(req.Attachments) > 0 {
		wire.Attachments = make([]Attachment, len(req.Attachments))
		for i, att := range req.Attachments {
			if att.PathOrBase64 == "" && len(att.Data) > 0 {
				att.PathOrBase64 = base64.StdEncoding.EncodeToString(att.Data)
			}
			att.Data = nil
			wire.Attachments[i] = att
		}
	}

	bodyBytes, err := json.Marshal(wire)
	if err != nil {
		return nil, false, fmt.Errorf("marshal ai complete request: %w", err)
	}

	endpoint := c.cfg.BridgeURL + "/api/ai/complete"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.cfg.BridgeToken)
	applyScopeHeaders(httpReq.Header, scope)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, true, fmt.Errorf("agy bridge transport error: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, true, fmt.Errorf("read agy bridge response: %w", err)
	}
	if resp.StatusCode >= 500 {
		return nil, true, fmt.Errorf("agy bridge HTTP %d: %s", resp.StatusCode, trimErrBody(respBody))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false, fmt.Errorf("agy bridge HTTP %d: %s", resp.StatusCode, trimErrBody(respBody))
	}

	var parsed struct {
		Text           string         `json:"text"`
		Response       string         `json:"response"`
		Content        string         `json:"content"`
		Model          string         `json:"model"`
		ConversationID string         `json:"conversation_id"`
		Metadata       map[string]any `json:"metadata"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, false, fmt.Errorf("decode agy bridge response: %w", err)
	}
	text := parsed.Text
	if text == "" {
		text = parsed.Response
	}
	if text == "" {
		text = parsed.Content
	}
	if text == "" {
		if gemText, gErr := ExtractGeminiText(respBody); gErr == nil {
			text = gemText
		}
	}
	outModel := parsed.Model
	if outModel == "" {
		outModel = model
	}
	return &CompleteResponse{
		Text:           text,
		Model:          outModel,
		Provider:       ProviderAgy,
		ConversationID: parsed.ConversationID,
		Raw:            respBody,
		Metadata:       parsed.Metadata,
	}, false, nil
}

func (c *Client) completeViaGemini(ctx context.Context, req CompleteRequest, model string) (*CompleteResponse, error) {
	if c.cfg.GeminiAPIKey == "" {
		return nil, errors.New("ai provider not configured: neither agy bridge nor GEMINI_API_KEY is available")
	}
	payloadBytes, err := buildGeminiPayload(req)
	if err != nil {
		return nil, err
	}
	raw, err := c.doDirectGemini(ctx, model, payloadBytes)
	if err != nil {
		return nil, err
	}
	text, err := ExtractGeminiText(raw.Body)
	if err != nil {
		return nil, err
	}
	return &CompleteResponse{
		Text:     text,
		Model:    model,
		Provider: ProviderGemini,
		Raw:      raw.Body,
	}, nil
}

// DoGeminiGenerateContent posts a Gemini v1beta generateContent JSON payload through the active
// AI provider:
//   - If model contains "image" (case-insensitive), it ALWAYS routes directly to the Gemini REST API.
//   - Otherwise, when AI_PROVIDER=agy (or auto with bridge configured), it posts to
//     <AI_BRIDGE_URL>/v1beta/models/<model>:generateContent with Bearer auth and multi-user
//     isolation headers (X-MWAP-App, X-MWAP-User-ID, X-MWAP-Thread-ID), falling back
//     automatically to Gemini REST on 5xx/501/transport errors if GEMINI_API_KEY is set.
func DoGeminiGenerateContent(ctx context.Context, opts GeminiCallOptions, model string, payloadBytes []byte) (*RawResponse, error) {
	cfg := mergeConfig(LoadConfig(), opts.Config)
	if strings.TrimSpace(opts.GeminiAPIKey) != "" {
		cfg.GeminiAPIKey = strings.TrimSpace(opts.GeminiAPIKey)
	}
	if strings.TrimSpace(opts.AppSlug) != "" {
		cfg.AppSlug = strings.ToLower(strings.TrimSpace(opts.AppSlug))
	}
	if opts.HTTPClient != nil {
		cfg.HTTPClient = opts.HTTPClient
	}
	client := NewClient(cfg)
	scope := Scope{
		AppSlug:  cfg.AppSlug,
		UserID:   strings.TrimSpace(opts.UserID),
		ThreadID: strings.TrimSpace(opts.ThreadID),
	}
	return client.DoGeminiGenerateContent(ctx, scope, model, payloadBytes)
}

// DoGeminiGenerateContent executes a Gemini v1beta generateContent request using the client's config.
func (c *Client) DoGeminiGenerateContent(ctx context.Context, scope Scope, model string, payloadBytes []byte) (*RawResponse, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		model = c.cfg.GeminiModel
	}
	if strings.TrimSpace(scope.AppSlug) == "" {
		scope.AppSlug = c.cfg.AppSlug
	}

	// Pixel image models ALWAYS route directly to the Gemini API using GEMINI_API_KEY.
	if IsImageModel(model) {
		return c.doDirectGemini(ctx, model, payloadBytes)
	}

	if c.cfg.ShouldUseAgy() {
		raw, fallback, err := c.doBridgeGemini(ctx, scope, model, payloadBytes)
		if err == nil {
			return raw, nil
		}
		if fallback && c.cfg.GeminiAPIKey != "" {
			return c.doDirectGemini(ctx, model, payloadBytes)
		}
		return raw, err
	}

	return c.doDirectGemini(ctx, model, payloadBytes)
}

func (c *Client) doBridgeGemini(ctx context.Context, scope Scope, model string, payloadBytes []byte) (*RawResponse, bool, error) {
	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", c.cfg.BridgeURL, model)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.cfg.BridgeToken)
	applyScopeHeaders(httpReq.Header, scope)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, true, fmt.Errorf("agy bridge transport error: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, true, fmt.Errorf("read agy bridge response: %w", err)
	}
	raw := &RawResponse{
		StatusCode: resp.StatusCode,
		Body:       body,
		Provider:   ProviderAgy,
		Header:     resp.Header.Clone(),
	}
	if resp.StatusCode >= 500 {
		return raw, true, fmt.Errorf("agy bridge HTTP %d: %s", resp.StatusCode, trimErrBody(body))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return raw, false, fmt.Errorf("agy bridge HTTP %d: %s", resp.StatusCode, trimErrBody(body))
	}
	return raw, false, nil
}

func (c *Client) doDirectGemini(ctx context.Context, model string, payloadBytes []byte) (*RawResponse, error) {
	if c.cfg.GeminiAPIKey == "" {
		return nil, errors.New("GEMINI_API_KEY is not configured")
	}
	endpoint := fmt.Sprintf("%s/models/%s:generateContent", c.cfg.GeminiBaseURL, model)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", c.cfg.GeminiAPIKey)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("gemini transport error: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read gemini response: %w", err)
	}
	raw := &RawResponse{
		StatusCode: resp.StatusCode,
		Body:       body,
		Provider:   ProviderGemini,
		Header:     resp.Header.Clone(),
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return raw, fmt.Errorf("gemini HTTP %d: %s", resp.StatusCode, trimErrBody(body))
	}
	return raw, nil
}

// ExtractGeminiText extracts the concatenated text parts from the first candidate of a
// Gemini generateContent JSON response body.
func ExtractGeminiText(body []byte) (string, error) {
	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode gemini response: %w", err)
	}
	if len(parsed.Candidates) == 0 {
		return "", errors.New("empty gemini candidates")
	}
	var out strings.Builder
	for _, p := range parsed.Candidates[0].Content.Parts {
		out.WriteString(p.Text)
	}
	return out.String(), nil
}

func buildGeminiPayload(req CompleteRequest) ([]byte, error) {
	contents := make([]map[string]any, 0, len(req.Messages)+1)
	var sysParts []string
	if sp := strings.TrimSpace(req.SystemPrompt); sp != "" {
		sysParts = append(sysParts, sp)
	}

	for _, m := range req.Messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role == "system" {
			if strings.TrimSpace(m.Content) != "" {
				sysParts = append(sysParts, m.Content)
			}
			continue
		}
		if role == "assistant" || role == "model" {
			role = "model"
		} else {
			role = "user"
		}
		contents = append(contents, map[string]any{
			"role":  role,
			"parts": []map[string]any{{"text": m.Content}},
		})
	}

	var userParts []map[string]any
	if p := strings.TrimSpace(req.Prompt); p != "" {
		userParts = append(userParts, map[string]any{"text": p})
	}
	for _, att := range req.Attachments {
		mimeType := strings.TrimSpace(att.MimeType)
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		b64 := ""
		if len(att.Data) > 0 {
			b64 = base64.StdEncoding.EncodeToString(att.Data)
		} else if s := strings.TrimSpace(att.PathOrBase64); s != "" && !strings.HasPrefix(s, "/") {
			if strings.HasPrefix(s, "data:") {
				if _, after, ok := strings.Cut(s, ","); ok {
					s = after
				}
			}
			b64 = strings.TrimSpace(s)
		}
		if b64 != "" {
			userParts = append(userParts, map[string]any{
				"inlineData": map[string]any{
					"mimeType": mimeType,
					"data":     b64,
				},
			})
		}
	}
	if len(userParts) > 0 {
		contents = append(contents, map[string]any{
			"role":  "user",
			"parts": userParts,
		})
	}
	if len(contents) == 0 {
		return nil, errors.New("prompt or messages required")
	}

	payload := map[string]any{"contents": contents}
	if len(sysParts) > 0 {
		payload["systemInstruction"] = map[string]any{
			"parts": []map[string]any{{"text": strings.Join(sysParts, "\n\n")}},
		}
	}
	genCfg := map[string]any{}
	if req.JSONMode {
		genCfg["responseMimeType"] = "application/json"
	}
	if len(req.JSONSchema) > 0 {
		genCfg["responseMimeType"] = "application/json"
		genCfg["responseSchema"] = req.JSONSchema
	}
	if req.Temperature != nil {
		genCfg["temperature"] = *req.Temperature
	}
	if req.MaxTokens > 0 {
		genCfg["maxOutputTokens"] = req.MaxTokens
	}
	if len(genCfg) > 0 {
		payload["generationConfig"] = genCfg
	}
	if req.UseWebSearch {
		payload["tools"] = []map[string]any{{"google_search": map[string]any{}}}
	}
	return json.Marshal(payload)
}

func applyScopeHeaders(h http.Header, scope Scope) {
	if s := strings.TrimSpace(scope.AppSlug); s != "" {
		h.Set(HeaderApp, s)
	}
	if u := strings.TrimSpace(scope.UserID); u != "" {
		h.Set(HeaderUserID, u)
	}
	if t := strings.TrimSpace(scope.ThreadID); t != "" {
		h.Set(HeaderThreadID, t)
	}
}

func trimErrBody(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		return s[:300]
	}
	return s
}
