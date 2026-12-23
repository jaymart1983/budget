package mcp

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

const (
	defaultGatewayAssertionTTL = 60 * time.Second
	maxGatewayAssertionTTL     = 120 * time.Second
	maxAcceptedAssertionWindow = 5 * time.Minute
	jwksCacheTTL               = 15 * time.Minute
	jwksMinRefreshInterval     = 10 * time.Second
)

// GatewayClaims holds the verified claims of a Trusted MCP Gateway Ed25519 JWT assertion.
type GatewayClaims struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
	Scope string `json:"scope,omitempty"`
	AZP   string `json:"azp,omitempty"`
	jwt.RegisteredClaims
}

// GatewaySigner mints short-lived, audience-scoped Ed25519 JWT assertions carrying a user's
// verified immutable Google sub and email, and serves the matching public JWKS document.
type GatewaySigner struct {
	issuer string
	kid    string
	priv   ed25519.PrivateKey
	pub    ed25519.PublicKey
}

// NewGatewaySigner derives a deterministic Ed25519 signing keypair from masterKey (>= 32 bytes).
// Deriving from APP_SESSION_KEY keeps read-only containers stateless while automatically rotating
// the signing key whenever APP_SESSION_KEY is rotated.
func NewGatewaySigner(issuer string, masterKey []byte) (*GatewaySigner, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	if issuer == "" {
		return nil, errors.New("gateway issuer is required")
	}
	if len(masterKey) < 32 {
		return nil, errors.New("master key must be at least 32 bytes")
	}
	seed := security.DeriveKey(masterKey, "mwap-mcp-gateway-ed25519-v1")
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	sum := sha256.Sum256(pub)
	kid := "gw-" + hex.EncodeToString(sum[:8])
	return &GatewaySigner{
		issuer: issuer,
		kid:    kid,
		priv:   priv,
		pub:    pub,
	}, nil
}

// KeyID returns the active JWKS key identifier.
func (s *GatewaySigner) KeyID() string {
	return s.kid
}

// Issuer returns the canonical gateway issuer origin.
func (s *GatewaySigner) Issuer() string {
	return s.issuer
}

// PublicKey returns the Ed25519 public key.
func (s *GatewaySigner) PublicKey() ed25519.PublicKey {
	return s.pub
}

// JWKS returns the RFC 7517 public JSON Web Key Set for /.well-known/jwks.json.
func (s *GatewaySigner) JWKS() map[string]any {
	return map[string]any{
		"keys": []map[string]any{
			{
				"kty": "OKP",
				"crv": "Ed25519",
				"use": "sig",
				"alg": "EdDSA",
				"kid": s.kid,
				"x":   base64.RawURLEncoding.EncodeToString(s.pub),
			},
		},
	}
}

// HandleJWKS serves GET /.well-known/jwks.json with the gateway's Ed25519 public key.
func (s *GatewaySigner) HandleJWKS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, s.JWKS())
}

// MintAssertion creates a short-lived Ed25519 JWT assertion scoped to a single downstream MCP endpoint.
func (s *GatewaySigner) MintAssertion(aud, googleSub, email, displayName, azp string, scopes []string, ttl time.Duration) (string, error) {
	aud = strings.TrimSpace(aud)
	googleSub = strings.TrimSpace(googleSub)
	email = strings.ToLower(strings.TrimSpace(email))
	if aud == "" || googleSub == "" || email == "" {
		return "", errors.New("aud, googleSub, and email are required")
	}
	if ttl <= 0 {
		ttl = defaultGatewayAssertionTTL
	}
	if ttl > maxGatewayAssertionTTL {
		ttl = maxGatewayAssertionTTL
	}
	jti, err := security.RandomToken("jti_", 16)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	claims := GatewayClaims{
		Email: email,
		Name:  strings.TrimSpace(displayName),
		Scope: strings.Join(scopes, " "),
		AZP:   strings.TrimSpace(azp),
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    s.issuer,
			Subject:   googleSub,
			Audience:  jwt.ClaimStrings{aud},
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			ID:        jti,
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	tok.Header["kid"] = s.kid
	return tok.SignedString(s.priv)
}

// GatewayVerifier validates short-lived Ed25519 JWT assertions minted by a trusted MCP Gateway.
type GatewayVerifier struct {
	issuer           string
	jwksURL          string
	expectedResource string
	expectedOrigin   string
	httpClient       *http.Client

	mu          sync.RWMutex
	keys        map[string]ed25519.PublicKey
	fetchedAt   time.Time
	lastAttempt time.Time
}

// NewGatewayVerifier constructs a JWKS-backed verifier for Trusted MCP Gateway SSO assertions.
func NewGatewayVerifier(issuer, jwksURL, expectedResource, expectedOrigin string, httpClient *http.Client) *GatewayVerifier {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	return &GatewayVerifier{
		issuer:           strings.TrimRight(strings.TrimSpace(issuer), "/"),
		jwksURL:          strings.TrimSpace(jwksURL),
		expectedResource: strings.TrimRight(strings.TrimSpace(expectedResource), "/"),
		expectedOrigin:   strings.TrimRight(strings.TrimSpace(expectedOrigin), "/"),
		httpClient:       httpClient,
		keys:             make(map[string]ed25519.PublicKey),
	}
}

// SetHTTPClient overrides the HTTP client used to fetch the gateway JWKS (useful in tests).
func (v *GatewayVerifier) SetHTTPClient(c *http.Client) {
	if c == nil {
		return
	}
	v.mu.Lock()
	v.httpClient = c
	v.mu.Unlock()
}

// Verify parses and validates an Ed25519 gateway assertion JWT.
func (v *GatewayVerifier) Verify(ctx context.Context, rawToken string) (*GatewayClaims, error) {
	if v == nil || v.issuer == "" || v.jwksURL == "" {
		return nil, ErrUnauthorized
	}

	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuer(v.issuer),
		jwt.WithIssuedAt(),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(30*time.Second),
	)

	var claims GatewayClaims
	tok, err := parser.ParseWithClaims(rawToken, &claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		return v.lookupKey(ctx, kid)
	})
	if err != nil || !tok.Valid {
		return nil, ErrUnauthorized
	}

	// Verify audience matches this app's MCP resource URL (or origin).
	audOK := false
	for _, a := range claims.Audience {
		norm := strings.TrimRight(strings.TrimSpace(a), "/")
		if norm == v.expectedResource || norm == v.expectedOrigin {
			audOK = true
			break
		}
	}
	if !audOK {
		return nil, ErrUnauthorized
	}

	// Reject long-lived assertions even if validly signed.
	if claims.IssuedAt == nil || claims.ExpiresAt == nil {
		return nil, ErrUnauthorized
	}
	if claims.ExpiresAt.Time.Sub(claims.IssuedAt.Time) > maxAcceptedAssertionWindow {
		return nil, ErrUnauthorized
	}

	if strings.TrimSpace(claims.Subject) == "" || strings.TrimSpace(claims.Email) == "" {
		return nil, ErrUnauthorized
	}
	claims.Email = strings.ToLower(strings.TrimSpace(claims.Email))
	return &claims, nil
}

func (v *GatewayVerifier) lookupKey(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	now := time.Now()
	v.mu.RLock()
	fresh := !v.fetchedAt.IsZero() && now.Sub(v.fetchedAt) < jwksCacheTTL
	pub, ok := v.pickKeyLocked(kid)
	v.mu.RUnlock()
	if fresh && ok {
		return pub, nil
	}

	if err := v.refreshJWKS(ctx); err != nil {
		// Fall back to existing key if cache refresh failed transiently.
		if ok {
			return pub, nil
		}
		return nil, err
	}

	v.mu.RLock()
	defer v.mu.RUnlock()
	pub, ok = v.pickKeyLocked(kid)
	if !ok {
		return nil, fmt.Errorf("gateway jwks key %q not found", kid)
	}
	return pub, nil
}

func (v *GatewayVerifier) pickKeyLocked(kid string) (ed25519.PublicKey, bool) {
	if kid != "" {
		k, ok := v.keys[kid]
		return k, ok
	}
	if len(v.keys) == 1 {
		for _, k := range v.keys {
			return k, true
		}
	}
	return nil, false
}

func (v *GatewayVerifier) refreshJWKS(ctx context.Context) error {
	v.mu.Lock()
	if !v.lastAttempt.IsZero() && time.Since(v.lastAttempt) < jwksMinRefreshInterval && len(v.keys) > 0 {
		v.mu.Unlock()
		return nil
	}
	v.lastAttempt = time.Now()
	client := v.httpClient
	v.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("jwks fetch returned status %d", resp.StatusCode)
	}

	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			Alg string `json:"alg"`
			Use string `json:"use"`
			Kid string `json:"kid"`
			X   string `json:"x"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&doc); err != nil {
		return err
	}

	parsed := make(map[string]ed25519.PublicKey)
	for _, k := range doc.Keys {
		if k.Kty != "OKP" || k.Crv != "Ed25519" {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if k.Alg != "" && !slices.Contains([]string{"EdDSA"}, k.Alg) {
			continue
		}
		raw, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			continue
		}
		id := k.Kid
		if id == "" {
			sum := sha256.Sum256(raw)
			id = hex.EncodeToString(sum[:8])
		}
		parsed[id] = ed25519.PublicKey(raw)
	}
	if len(parsed) == 0 {
		return errors.New("no valid Ed25519 keys in gateway JWKS")
	}

	v.mu.Lock()
	v.keys = parsed
	v.fetchedAt = time.Now()
	v.mu.Unlock()
	return nil
}
