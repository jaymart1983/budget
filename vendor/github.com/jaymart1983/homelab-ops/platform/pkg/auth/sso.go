package auth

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
	ssoHandoffType          = "mwap.sso.handoff"
	defaultSSOHandoffTTL    = 45 * time.Second
	minSSOHandoffTTL        = 10 * time.Second
	maxSSOHandoffTTL        = 60 * time.Second
	maxAcceptedSSOWindow    = 90 * time.Second
	ssoJWKSCacheTTL         = 15 * time.Minute
	ssoJWKSMinRefreshPeriod = 10 * time.Second
)

// SSOHandoffClaims holds the verified claims of a short-lived single-use Ed25519
// cross-app web SSO handoff JWT.
type SSOHandoffClaims struct {
	Type  string `json:"typ"`
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
	jwt.RegisteredClaims
}

// SSOSigner mints short-lived, single-use, audience-scoped Ed25519 SSO handoff JWTs
// and serves the corresponding public JWKS document at /.well-known/jwks.json.
type SSOSigner struct {
	issuer string
	kid    string
	priv   ed25519.PrivateKey
	pub    ed25519.PublicKey
}

// NewSSOSigner derives a deterministic Ed25519 keypair from masterKey (>= 32 bytes)
// using a domain-separated KDF label distinct from MCP Gateway signing keys.
func NewSSOSigner(issuer string, masterKey []byte) (*SSOSigner, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	if issuer == "" {
		return nil, errors.New("sso issuer is required")
	}
	if len(masterKey) < 32 {
		return nil, errors.New("master key must be at least 32 bytes")
	}
	seed := security.DeriveKey(masterKey, "mwap-web-sso-handoff-ed25519-v1")
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	sum := sha256.Sum256(pub)
	kid := "sso-" + hex.EncodeToString(sum[:8])
	return &SSOSigner{
		issuer: issuer,
		kid:    kid,
		priv:   priv,
		pub:    pub,
	}, nil
}

// Issuer returns the canonical issuer origin.
func (s *SSOSigner) Issuer() string { return s.issuer }

// KeyID returns the active JWKS key identifier.
func (s *SSOSigner) KeyID() string { return s.kid }

// PublicKey returns the Ed25519 public key.
func (s *SSOSigner) PublicKey() ed25519.PublicKey { return s.pub }

// JWK returns the single RFC 7517 Ed25519 public JWK entry for this signer.
func (s *SSOSigner) JWK() map[string]any {
	return map[string]any{
		"kty": "OKP",
		"crv": "Ed25519",
		"use": "sig",
		"alg": "EdDSA",
		"kid": s.kid,
		"x":   base64.RawURLEncoding.EncodeToString(s.pub),
	}
}

// JWKS returns an RFC 7517 JSON Web Key Set containing this signer's Ed25519 public key.
func (s *SSOSigner) JWKS() map[string]any {
	return CombineJWKS(s.JWK())
}

// CombineJWKS combines one or more RFC 7517 JWK objects into a single JWKS payload
// (useful when an app exposes both SSO handoff and MCP Gateway keys on /.well-known/jwks.json).
func CombineJWKS(keys ...map[string]any) map[string]any {
	list := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		if len(k) > 0 {
			list = append(list, k)
		}
	}
	return map[string]any{"keys": list}
}

// HandleJWKS serves GET /.well-known/jwks.json with the signer's Ed25519 public key.
func (s *SSOSigner) HandleJWKS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, s.JWKS())
}

// MintHandoffToken creates a single-use, 30-60s Ed25519 JWT scoped to targetOrigin.
func (s *SSOSigner) MintHandoffToken(targetOrigin, googleSub, email, displayName string, ttl time.Duration) (string, error) {
	targetOrigin = strings.TrimRight(strings.TrimSpace(targetOrigin), "/")
	googleSub = strings.TrimSpace(googleSub)
	email = strings.ToLower(strings.TrimSpace(email))
	if targetOrigin == "" || googleSub == "" || email == "" {
		return "", errors.New("targetOrigin, googleSub, and email are required")
	}
	if ttl <= 0 {
		ttl = defaultSSOHandoffTTL
	}
	if ttl < minSSOHandoffTTL {
		ttl = minSSOHandoffTTL
	}
	if ttl > maxSSOHandoffTTL {
		ttl = maxSSOHandoffTTL
	}

	jti, err := security.RandomToken("ssojti_", 16)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	claims := SSOHandoffClaims{
		Type:  ssoHandoffType,
		Email: email,
		Name:  strings.TrimSpace(displayName),
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    s.issuer,
			Subject:   googleSub,
			Audience:  jwt.ClaimStrings{targetOrigin},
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

// JTIReplayStore tracks consumed single-use SSO handoff token IDs until expiry.
type JTIReplayStore interface {
	// ConsumeJTI atomically records (issuer, jti) if unseen and returns true.
	// Returns false if (issuer, jti) was already consumed.
	ConsumeJTI(ctx context.Context, issuer, jti string, expiresAt time.Time) (bool, error)
}

// MemoryJTIStore is a thread-safe in-memory single-use JTI replay store with expiry pruning.
type MemoryJTIStore struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// NewMemoryJTIStore constructs an in-memory JTI replay store.
func NewMemoryJTIStore() *MemoryJTIStore {
	return &MemoryJTIStore{
		seen: make(map[string]time.Time),
	}
}

// ConsumeJTI records (issuer, jti) if not already consumed and prunes expired entries.
func (m *MemoryJTIStore) ConsumeJTI(_ context.Context, issuer, jti string, expiresAt time.Time) (bool, error) {
	now := time.Now().UTC()
	key := issuer + "\x00" + jti

	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.seen) > 1024 {
		for k, exp := range m.seen {
			if !now.Before(exp) {
				delete(m.seen, k)
			}
		}
	}
	if exp, exists := m.seen[key]; exists && now.Before(exp) {
		return false, nil
	}
	if expiresAt.Before(now) {
		expiresAt = now.Add(maxAcceptedSSOWindow)
	}
	m.seen[key] = expiresAt.Add(30 * time.Second)
	return true, nil
}

type issuerKeyCache struct {
	jwksURL     string
	keys        map[string]ed25519.PublicKey
	fetchedAt   time.Time
	lastAttempt time.Time
}

// SSOVerifier verifies incoming cross-app Ed25519 SSO handoff JWTs against an explicit
// list of trusted issuer origins, fetching and caching each issuer's /.well-known/jwks.json
// and enforcing single-use JTI replay protection.
type SSOVerifier struct {
	expectedAudience string
	jtiStore         JTIReplayStore
	httpClient       *http.Client

	mu      sync.RWMutex
	issuers map[string]*issuerKeyCache
}

// NewSSOVerifier builds a verifier for incoming cross-app SSO handoff JWTs.
func NewSSOVerifier(expectedAudience string, trustedIssuers []string, jtiStore JTIReplayStore, httpClient *http.Client) *SSOVerifier {
	if jtiStore == nil {
		jtiStore = NewMemoryJTIStore()
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	issuers := make(map[string]*issuerKeyCache, len(trustedIssuers))
	for _, raw := range trustedIssuers {
		norm := strings.TrimRight(strings.TrimSpace(raw), "/")
		if norm == "" {
			continue
		}
		issuers[strings.ToLower(norm)] = &issuerKeyCache{
			jwksURL: norm + "/.well-known/jwks.json",
			keys:    make(map[string]ed25519.PublicKey),
		}
	}
	return &SSOVerifier{
		expectedAudience: strings.TrimRight(strings.TrimSpace(expectedAudience), "/"),
		jtiStore:         jtiStore,
		httpClient:       httpClient,
		issuers:          issuers,
	}
}

// SetIssuerJWKSURL overrides the JWKS URL for a trusted issuer (useful for tests or internal bridge routing).
func (v *SSOVerifier) SetIssuerJWKSURL(issuer, jwksURL string) {
	key := strings.ToLower(strings.TrimRight(strings.TrimSpace(issuer), "/"))
	v.mu.Lock()
	defer v.mu.Unlock()
	if entry, ok := v.issuers[key]; ok {
		entry.jwksURL = strings.TrimSpace(jwksURL)
	}
}

// SetHTTPClient overrides the HTTP client used to fetch issuer JWKS documents.
func (v *SSOVerifier) SetHTTPClient(c *http.Client) {
	if c == nil {
		return
	}
	v.mu.Lock()
	v.httpClient = c
	v.mu.Unlock()
}

// VerifyHandoffToken validates signature, trusted issuer, audience, type, expiry window,
// required identity claims, and atomically consumes the single-use jti.
func (v *SSOVerifier) VerifyHandoffToken(ctx context.Context, rawToken string) (*SSOHandoffClaims, error) {
	if v == nil || v.expectedAudience == "" || strings.TrimSpace(rawToken) == "" {
		return nil, ErrInvalidToken
	}

	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuedAt(),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(15*time.Second),
	)

	var claims SSOHandoffClaims
	var untrusted bool
	tok, err := parser.ParseWithClaims(rawToken, &claims, func(t *jwt.Token) (any, error) {
		iss := strings.TrimRight(strings.TrimSpace(claims.Issuer), "/")
		if iss == "" {
			untrusted = true
			return nil, ErrUntrustedIssuer
		}
		kid, _ := t.Header["kid"].(string)
		pub, kerr := v.lookupKey(ctx, iss, kid)
		if errors.Is(kerr, ErrUntrustedIssuer) {
			untrusted = true
		}
		return pub, kerr
	})
	if err != nil || !tok.Valid {
		if untrusted {
			return nil, ErrUntrustedIssuer
		}
		return nil, ErrInvalidToken
	}

	if claims.Type != ssoHandoffType {
		return nil, ErrInvalidToken
	}

	audOK := false
	for _, a := range claims.Audience {
		if strings.EqualFold(strings.TrimRight(strings.TrimSpace(a), "/"), v.expectedAudience) {
			audOK = true
			break
		}
	}
	if !audOK {
		return nil, ErrInvalidToken
	}

	if claims.IssuedAt == nil || claims.ExpiresAt == nil {
		return nil, ErrInvalidToken
	}
	if claims.ExpiresAt.Time.Sub(claims.IssuedAt.Time) > maxAcceptedSSOWindow {
		return nil, ErrInvalidToken
	}

	claims.Issuer = strings.TrimRight(strings.TrimSpace(claims.Issuer), "/")
	claims.Subject = strings.TrimSpace(claims.Subject)
	claims.Email = strings.ToLower(strings.TrimSpace(claims.Email))
	claims.ID = strings.TrimSpace(claims.ID)
	if claims.Subject == "" || claims.Email == "" || claims.ID == "" {
		return nil, ErrInvalidToken
	}

	fresh, err := v.jtiStore.ConsumeJTI(ctx, strings.ToLower(claims.Issuer), claims.ID, claims.ExpiresAt.Time)
	if err != nil {
		return nil, fmt.Errorf("sso jti store: %w", err)
	}
	if !fresh {
		return nil, ErrTokenReplayed
	}

	return &claims, nil
}

func (v *SSOVerifier) lookupKey(ctx context.Context, issuer, kid string) (ed25519.PublicKey, error) {
	issKey := strings.ToLower(issuer)
	now := time.Now()

	v.mu.RLock()
	entry, ok := v.issuers[issKey]
	if !ok {
		v.mu.RUnlock()
		return nil, ErrUntrustedIssuer
	}
	fresh := !entry.fetchedAt.IsZero() && now.Sub(entry.fetchedAt) < ssoJWKSCacheTTL
	pub, found := pickEd25519Key(entry.keys, kid)
	v.mu.RUnlock()
	if fresh && found {
		return pub, nil
	}

	if err := v.refreshIssuerJWKS(ctx, issKey); err != nil {
		if found {
			return pub, nil
		}
		return nil, err
	}

	v.mu.RLock()
	defer v.mu.RUnlock()
	entry, ok = v.issuers[issKey]
	if !ok {
		return nil, ErrUntrustedIssuer
	}
	pub, found = pickEd25519Key(entry.keys, kid)
	if !found {
		return nil, fmt.Errorf("sso jwks key %q not found for %s", kid, issuer)
	}
	return pub, nil
}

func pickEd25519Key(keys map[string]ed25519.PublicKey, kid string) (ed25519.PublicKey, bool) {
	if kid != "" {
		k, ok := keys[kid]
		return k, ok
	}
	if len(keys) == 1 {
		for _, k := range keys {
			return k, true
		}
	}
	return nil, false
}

func (v *SSOVerifier) refreshIssuerJWKS(ctx context.Context, issKey string) error {
	v.mu.Lock()
	entry, ok := v.issuers[issKey]
	if !ok {
		v.mu.Unlock()
		return ErrUntrustedIssuer
	}
	if !entry.lastAttempt.IsZero() && time.Since(entry.lastAttempt) < ssoJWKSMinRefreshPeriod && len(entry.keys) > 0 {
		v.mu.Unlock()
		return nil
	}
	entry.lastAttempt = time.Now()
	jwksURL := entry.jwksURL
	client := v.httpClient
	v.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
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
		return fmt.Errorf("sso jwks fetch returned status %d", resp.StatusCode)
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
		return errors.New("no valid Ed25519 keys in sso JWKS")
	}

	v.mu.Lock()
	if cur, exists := v.issuers[issKey]; exists {
		cur.keys = parsed
		cur.fetchedAt = time.Now()
	}
	v.mu.Unlock()
	return nil
}
