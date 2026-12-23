// Package mcp implements Streamable HTTP MCP (/mcp) with unified 1-click OAuth 2.1,
// pending-until-approved RFC 7591 DCR, pinned CIMD, Personal Access Tokens, and scoped tool dispatch.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("insufficient scope")
	ErrReuseRevoked = errors.New("refresh token reuse detected; family revoked")
)

const (
	ScopeRead  = "read"
	ScopeWrite = "write"
	ScopeAdmin = "admin"
)

// OAuthClient represents a registered DCR, CIMD, or static OAuth 2.1 client.
type OAuthClient struct {
	ClientID                string     `json:"client_id"`
	ClientName              string     `json:"client_name"`
	ClientSecretHash        string     `json:"-"`
	RedirectURIs            []string   `json:"redirect_uris"`
	TokenEndpointAuthMethod string     `json:"token_endpoint_auth_method"`
	RegistrationMode        string     `json:"registration_mode"` // dcr | cimd | static
	Status                  string     `json:"status"`            // pending | active | revoked
	ApprovedByUserID        string     `json:"approved_by_user_id,omitempty"`
	ApprovedAt              *time.Time `json:"approved_at,omitempty"`
	LastUsedAt              *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt               *time.Time `json:"expires_at,omitempty"`
	CreatedAt               time.Time  `json:"created_at"`
}

// AuthCode represents a single-use OAuth authorization code bound to PKCE S256.
type AuthCode struct {
	CodeHash      string
	ClientID      string
	UserID        string
	RedirectURI   string
	CodeChallenge string
	Scopes        []string
	Resource      string
	ExpiresAt     time.Time
	ConsumedAt    *time.Time
}

// OAuthToken represents a hashed access or refresh token.
type OAuthToken struct {
	ID            string
	FamilyID      string
	TokenType     string // access | refresh
	TokenHash     string
	DisplayPrefix string
	ClientID      string
	UserID        string
	Scopes        []string
	Resource      string
	ExpiresAt     time.Time
	UsedAt        *time.Time
	RevokedAt     *time.Time
}

// PersonalAccessToken represents a user-minted static Bearer token (<app>_pat_...).
type PersonalAccessToken struct {
	ID            string     `json:"id"`
	UserID        string     `json:"user_id"`
	Name          string     `json:"name"`
	TokenHash     string     `json:"-"`
	DisplayPrefix string     `json:"display_prefix"`
	Scopes        []string   `json:"scopes"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	LastUsedAt    *time.Time `json:"last_used_at,omitempty"`
	RevokedAt     *time.Time `json:"revoked_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// Principal identifies the authenticated caller of an MCP tool.
type Principal struct {
	UserID    string
	ClientID  string
	Scopes    []string
	TokenKind string // oauth | pat
}

// HasScope checks whether the principal holds scope (admin implies read/write; write implies read).
func (p *Principal) HasScope(needed string) bool {
	for _, s := range p.Scopes {
		if s == needed || s == ScopeAdmin {
			return true
		}
		if needed == ScopeRead && s == ScopeWrite {
			return true
		}
	}
	return false
}

// Icon advertises an application icon in MCP serverInfo.icons.
type Icon struct {
	Src      string   `json:"src"`
	MIMEType string   `json:"mimeType,omitempty"`
	Sizes    []string `json:"sizes,omitempty"`
}

// ServerInfo customizes MCP initialize serverInfo metadata and optional instructions.
type ServerInfo struct {
	Name         string `json:"name"`
	Title        string `json:"title,omitempty"`
	Version      string `json:"version"`
	Description  string `json:"description,omitempty"`
	WebsiteURL   string `json:"websiteUrl,omitempty"`
	Icons        []Icon `json:"icons,omitempty"`
	Instructions string `json:"-"`
}

// ContentBlock represents an MCP content block (text, image, audio, resource, or resource_link).
type ContentBlock struct {
	Type        string         `json:"type"`                  // "text" | "image" | "audio" | "resource" | "resource_link"
	Text        string         `json:"text,omitempty"`        // for type=="text"
	Data        string         `json:"data,omitempty"`        // base64 for type=="image" / "audio"
	MIMEType    string         `json:"mimeType,omitempty"`    // for type=="image" / "audio" / "resource_link"
	URI         string         `json:"uri,omitempty"`         // for type=="resource_link"
	Name        string         `json:"name,omitempty"`        // for type=="resource_link"
	Title       string         `json:"title,omitempty"`       // for type=="resource_link"
	Description string         `json:"description,omitempty"` // for type=="resource_link"
	Resource    map[string]any `json:"resource,omitempty"`    // for type=="resource"
	Annotations map[string]any `json:"annotations,omitempty"`
	Meta        map[string]any `json:"_meta,omitempty"`
}

// ToolResult allows a tool handler to return rich content blocks (text/image/resource)
// and/or structuredContent (used by MCP Apps ui:// views).
type ToolResult struct {
	Content           []ContentBlock `json:"content"`
	StructuredContent any            `json:"structuredContent,omitempty"`
	IsError           bool           `json:"isError,omitempty"`
	Meta              map[string]any `json:"_meta,omitempty"`
}

// ResourceContent represents a single resource entry returned by resources/read.
type ResourceContent struct {
	URI      string         `json:"uri"`
	MIMEType string         `json:"mimeType,omitempty"`
	Text     string         `json:"text,omitempty"`
	Blob     string         `json:"blob,omitempty"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// ResourceDefinition describes an MCP resource (including ui:// MCP App views).
type ResourceDefinition struct {
	URI         string         `json:"uri"`
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	MIMEType    string         `json:"mimeType,omitempty"`
	Meta        map[string]any `json:"_meta,omitempty"`
	Read        func(ctx context.Context, principal *Principal) (string, error) `json:"-"`
}

// ToolDefinition describes an MCP tool exposed by an application.
type ToolDefinition struct {
	Name          string         `json:"name"`
	Title         string         `json:"title,omitempty"`
	Description   string         `json:"description"`
	RequiredScope string         `json:"-"` // read | write | admin (default read)
	InputSchema   map[string]any `json:"inputSchema"`
	OutputSchema  map[string]any `json:"outputSchema,omitempty"`
	Annotations   map[string]any `json:"annotations,omitempty"`
	Meta          map[string]any `json:"_meta,omitempty"`
	Handler       func(ctx context.Context, principal *Principal, args json.RawMessage) (any, error) `json:"-"`
}

// DynamicTool describes a runtime-discovered or proxied MCP tool (e.g. from an MCP Gateway upstream).
type DynamicTool struct {
	Name          string         `json:"name"`
	Title         string         `json:"title,omitempty"`
	Description   string         `json:"description"`
	RequiredScope string         `json:"-"` // optional; if empty, upstream enforces scope
	InputSchema   map[string]any `json:"inputSchema"`
	OutputSchema  map[string]any `json:"outputSchema,omitempty"`
	Annotations   map[string]any `json:"annotations,omitempty"`
	Meta          map[string]any `json:"_meta,omitempty"`
}

// DynamicProvider allows an MCP server (such as an MCP Gateway) to dynamically serve
// per-user tools, ui:// MCP App resources, and instructions on top of pkg/mcp OAuth 2.1.
type DynamicProvider interface {
	ListTools(ctx context.Context, principal *Principal) ([]DynamicTool, error)
	CallTool(ctx context.Context, principal *Principal, name string, args json.RawMessage) (*ToolResult, bool, error)
	ListResources(ctx context.Context, principal *Principal) ([]ResourceDefinition, error)
	ReadResource(ctx context.Context, principal *Principal, uri string) (*ResourceContent, bool, error)
	HasUIApps(ctx context.Context, principal *Principal) bool
	Instructions(ctx context.Context, principal *Principal) string
}

// Store abstracts persistence for OAuth clients, codes, tokens, and PATs.
type Store interface {
	CreateClient(ctx context.Context, c *OAuthClient) error
	GetClient(ctx context.Context, clientID string) (*OAuthClient, error)
	ActivateClient(ctx context.Context, clientID, userID string) error
	ListActiveClients(ctx context.Context) ([]*OAuthClient, error)
	RevokeClient(ctx context.Context, clientID string) error
	TouchClient(ctx context.Context, clientID string) error
	PurgeExpiredPendingClients(ctx context.Context) error

	PutAuthCode(ctx context.Context, c *AuthCode) error
	ConsumeAuthCode(ctx context.Context, codeHash string) (*AuthCode, error)

	CreateOAuthToken(ctx context.Context, t *OAuthToken) error
	GetOAuthTokenByHash(ctx context.Context, tokenHash string) (*OAuthToken, error)
	MarkRefreshTokenUsed(ctx context.Context, tokenID string) (alreadyUsed bool, err error)
	RevokeTokenFamily(ctx context.Context, familyID string) error
	RevokeTokenByHash(ctx context.Context, tokenHash string) error
	RevokeClientTokens(ctx context.Context, clientID string) error

	CreatePAT(ctx context.Context, pat *PersonalAccessToken) error
	GetPATByHash(ctx context.Context, tokenHash string) (*PersonalAccessToken, error)
	TouchPAT(ctx context.Context, patID string) error
	ListPATsByUser(ctx context.Context, userID string) ([]*PersonalAccessToken, error)
	RevokePAT(ctx context.Context, patID, userID string) error
}
