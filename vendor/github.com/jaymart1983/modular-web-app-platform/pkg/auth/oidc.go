package auth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	GoogleAuthEndpoint  = "https://accounts.google.com/o/oauth2/v2/auth"
	GoogleTokenEndpoint = "https://oauth2.googleapis.com/token"
	GoogleJWKSEndpoint  = "https://www.googleapis.com/oauth2/v3/certs"
)

// OIDCClaims holds verified Google OIDC identity claims.
type OIDCClaims struct {
	Sub           string
	Email         string
	EmailVerified bool
	Name          string
	Picture       string
	Nonce         string
}

// OIDCVerifier exchanges an authorization code and verifies the Google ID token.
type OIDCVerifier interface {
	ExchangeAndVerify(ctx context.Context, code, codeVerifier, redirectURI, expectedNonce string) (*OIDCClaims, error)
}

// GoogleOIDCVerifier implements real Google OIDC token exchange + JWKS RS256 verification.
type GoogleOIDCVerifier struct {
	ClientID      string
	ClientSecret  string
	TokenEndpoint string
	JWKSEndpoint  string
	HTTPClient    *http.Client

	mu          sync.RWMutex
	keys        map[string]*rsa.PublicKey
	keysExpires time.Time
}

// NewGoogleOIDCVerifier builds a verifier targeting Google's OIDC endpoints.
func NewGoogleOIDCVerifier(clientID, clientSecret string) *GoogleOIDCVerifier {
	return &GoogleOIDCVerifier{
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		TokenEndpoint: GoogleTokenEndpoint,
		JWKSEndpoint:  GoogleJWKSEndpoint,
		HTTPClient:    &http.Client{Timeout: 10 * time.Second},
		keys:          make(map[string]*rsa.PublicKey),
	}
}

func (g *GoogleOIDCVerifier) ExchangeAndVerify(ctx context.Context, code, codeVerifier, redirectURI, expectedNonce string) (*OIDCClaims, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {codeVerifier},
		"client_id":     {g.ClientID},
		"client_secret": {g.ClientSecret},
		"redirect_uri":  {redirectURI},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := g.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("google token exchange: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("google token exchange returned HTTP %d", resp.StatusCode)
	}
	var tokenResp struct {
		IDToken string `json:"id_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return nil, fmt.Errorf("decode google token response: %w", err)
	}
	if tokenResp.IDToken == "" {
		return nil, errors.New("google token response missing id_token")
	}
	return g.VerifyIDToken(ctx, tokenResp.IDToken, expectedNonce)
}

// VerifyIDToken validates signature, issuer, audience, expiry, email_verified, and nonce.
func (g *GoogleOIDCVerifier) VerifyIDToken(ctx context.Context, rawJWT, expectedNonce string) (*OIDCClaims, error) {
	type googleJWTClaims struct {
		jwt.RegisteredClaims
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
		Picture       string `json:"picture"`
		Nonce         string `json:"nonce"`
	}

	var parsed googleJWTClaims
	tok, err := jwt.ParseWithClaims(rawJWT, &parsed, func(t *jwt.Token) (any, error) {
		if t.Method.Alg() != jwt.SigningMethodRS256.Alg() {
			return nil, fmt.Errorf("unexpected signing alg %q", t.Method.Alg())
		}
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("missing kid in JWT header")
		}
		return g.getKey(ctx, kid)
	}, jwt.WithLeeway(60*time.Second), jwt.WithAudience(g.ClientID))
	if err != nil || !tok.Valid {
		return nil, fmt.Errorf("invalid google id_token: %w", err)
	}
	if parsed.Issuer != "https://accounts.google.com" && parsed.Issuer != "accounts.google.com" {
		return nil, fmt.Errorf("invalid issuer %q", parsed.Issuer)
	}
	if !parsed.EmailVerified || strings.TrimSpace(parsed.Email) == "" {
		return nil, errors.New("google account email is not verified")
	}
	if parsed.Subject == "" {
		return nil, errors.New("google id_token missing sub")
	}
	if expectedNonce != "" && parsed.Nonce != expectedNonce {
		return nil, errors.New("google id_token nonce mismatch")
	}

	return &OIDCClaims{
		Sub:           parsed.Subject,
		Email:         strings.ToLower(strings.TrimSpace(parsed.Email)),
		EmailVerified: parsed.EmailVerified,
		Name:          parsed.Name,
		Picture:       parsed.Picture,
		Nonce:         parsed.Nonce,
	}, nil
}

func (g *GoogleOIDCVerifier) getKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	g.mu.RLock()
	if time.Now().Before(g.keysExpires) {
		if k, ok := g.keys[kid]; ok {
			g.mu.RUnlock()
			return k, nil
		}
	}
	g.mu.RUnlock()

	if err := g.refreshJWKS(ctx); err != nil {
		return nil, err
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	k, ok := g.keys[kid]
	if !ok {
		return nil, fmt.Errorf("unknown JWKS kid %q", kid)
	}
	return k, nil
}

func (g *GoogleOIDCVerifier) refreshJWKS(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.JWKSEndpoint, nil)
	if err != nil {
		return err
	}
	resp, err := g.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch google JWKS: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("google JWKS returned HTTP %d", resp.StatusCode)
	}
	var jwks struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&jwks); err != nil {
		return err
	}
	parsed := make(map[string]*rsa.PublicKey, len(jwks.Keys))
	for _, k := range jwks.Keys {
		if k.Kty != "RSA" || k.Kid == "" || k.N == "" || k.E == "" {
			continue
		}
		nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			continue
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			continue
		}
		e := 0
		for _, b := range eBytes {
			e = e<<8 | int(b)
		}
		parsed[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: e}
	}
	g.mu.Lock()
	g.keys = parsed
	g.keysExpires = time.Now().Add(30 * time.Minute)
	g.mu.Unlock()
	return nil
}
