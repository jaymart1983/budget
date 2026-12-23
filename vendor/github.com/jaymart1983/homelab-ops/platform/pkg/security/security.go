// Package security provides crypto token hashing, PKCE helpers, CSP/security headers,
// Origin/Referer CSRF middleware, DNS rebinding protection, and IP rate limiting.
package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
)

// HashToken computes hex-encoded HMAC-SHA256(key, rawToken) so raw secrets are never persisted.
func HashToken(key []byte, rawToken string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(rawToken))
	return hex.EncodeToString(mac.Sum(nil))
}

// DeriveKey derives a 32-byte domain-separated subkey from masterKey using HMAC-SHA256.
func DeriveKey(masterKey []byte, purpose string) []byte {
	mac := hmac.New(sha256.New, masterKey)
	mac.Write([]byte("mwap-kdf-v1:" + purpose))
	return mac.Sum(nil)
}

// EncryptSecret encrypts plaintext with AES-256-GCM using a domain-separated key derived from masterKey.
// Output format: "v1:" + base64url(nonce || ciphertext).
func EncryptSecret(masterKey []byte, purpose string, plaintext []byte) (string, error) {
	if len(masterKey) < 32 {
		return "", errors.New("master key must be at least 32 bytes")
	}
	block, err := aes.NewCipher(DeriveKey(masterKey, purpose))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, []byte(purpose))
	return "v1:" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// DecryptSecret decrypts a value produced by EncryptSecret.
func DecryptSecret(masterKey []byte, purpose, encoded string) ([]byte, error) {
	if len(masterKey) < 32 {
		return nil, errors.New("master key must be at least 32 bytes")
	}
	if !strings.HasPrefix(encoded, "v1:") {
		return nil, errors.New("unsupported ciphertext format")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encoded, "v1:"))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(DeriveKey(masterKey, purpose))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns+gcm.Overhead() {
		return nil, errors.New("ciphertext too short")
	}
	return gcm.Open(nil, raw[:ns], raw[ns:], []byte(purpose))
}

// EqualHash performs a constant-time comparison of two hex digests.
func EqualHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// RandomToken generates a URL-safe random token with nBytes of entropy and an optional prefix.
func RandomToken(prefix string, nBytes int) (string, error) {
	if nBytes < 16 {
		nBytes = 32
	}
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// DisplayPrefix returns a non-secret display preview of a token (e.g. "boxes_pat_a1b2…").
func DisplayPrefix(raw string) string {
	if len(raw) <= 14 {
		return raw
	}
	return raw[:14] + "…"
}

// PKCEChallengeS256 returns the base64url-encoded SHA-256 challenge for a PKCE verifier.
func PKCEChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// VerifyPKCES256 verifies a PKCE verifier against an S256 challenge in constant time.
func VerifyPKCES256(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 || challenge == "" {
		return false
	}
	got := PKCEChallengeS256(verifier)
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

// SafeNextPath validates a post-login redirect path so open redirects are impossible.
func SafeNextPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\r\n\\") {
		return "/"
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return s
}

// HeadersMiddleware attaches strict security headers and CSP.
// On /authorize, restrictive form-action is intentionally omitted so 302 OAuth redirects
// to external client callbacks (Gemini, Claude, localhost, native schemes) succeed.
func HeadersMiddleware(cfg *config.Config, next http.Handler) http.Handler {
	scriptSrc := "'self' 'unsafe-inline'"
	connectSrc := "'self' wss:"
	if !cfg.IsHTTPS() {
		connectSrc = "'self' ws: wss:"
	}
	frameSrc := "'self'"
	if cfg.TurnstileEnabled() {
		scriptSrc += " https://challenges.cloudflare.com"
		connectSrc += " https://challenges.cloudflare.com"
		frameSrc += " https://challenges.cloudflare.com"
	}
	baseCSP := "default-src 'self'; script-src " + scriptSrc + "; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; media-src 'self' blob:; connect-src " + connectSrc + "; frame-src " + frameSrc + "; font-src 'self' data:; worker-src 'self' blob:; manifest-src 'self'; base-uri 'self'; frame-ancestors 'none'; object-src 'none'"
	strictCSP := baseCSP + "; form-action 'self' https://accounts.google.com"

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(self), microphone=(self), geolocation=(self)")
		if cfg.IsHTTPS() {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		if r.URL.Path == "/authorize" {
			h.Set("Content-Security-Policy", baseCSP)
		} else {
			h.Set("Content-Security-Policy", strictCSP)
		}
		next.ServeHTTP(w, r)
	})
}

// CSRFMiddleware enforces Origin / Referer matching APP_PUBLIC_ORIGIN on cookie-authenticated
// state-changing requests (POST, PUT, PATCH, DELETE).
func CSRFMiddleware(cfg *config.Config, exemptPrefixes []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		// Requests using Authorization: Bearer do not rely on browser cookies.
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			next.ServeHTTP(w, r)
			return
		}
		for _, p := range exemptPrefixes {
			if r.URL.Path == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(r.URL.Path, p)) {
				next.ServeHTTP(w, r)
				return
			}
		}

		expected := cfg.PublicOrigin
		origin := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/")
		if origin != "" {
			if !strings.EqualFold(origin, expected) {
				http.Error(w, "CSRF origin mismatch", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		ref := strings.TrimSpace(r.Header.Get("Referer"))
		if ref != "" {
			u, err := url.Parse(ref)
			if err == nil && strings.EqualFold(u.Scheme+"://"+u.Host, expected) {
				next.ServeHTTP(w, r)
				return
			}
		}

		http.Error(w, "Missing or invalid Origin/Referer header", http.StatusForbidden)
	})
}

// CheckDNSRebinding validates Host and optional Origin against APP_PUBLIC_ORIGIN.
// Returns false when mismatched so callers can respond with 421 Misdirected Request.
func CheckDNSRebinding(cfg *config.Config, r *http.Request) bool {
	expectedHost := strings.ToLower(cfg.PublicOriginURL.Host)
	reqHost := strings.ToLower(strings.TrimSpace(r.Host))
	if reqHost == "" {
		return false
	}
	if reqHost != expectedHost {
		// Allow matching hostname without default port (e.g. :443 or :80).
		if stripDefaultPort(reqHost, cfg.IsHTTPS()) != stripDefaultPort(expectedHost, cfg.IsHTTPS()) {
			return false
		}
	}
	if origin := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/"); origin != "" {
		if !strings.EqualFold(origin, cfg.PublicOrigin) {
			return false
		}
	}
	return true
}

func stripDefaultPort(host string, https bool) string {
	h, p, err := net.SplitHostPort(host)
	if err != nil {
		return host
	}
	if (https && p == "443") || (!https && p == "80") {
		return h
	}
	return host
}

// ClientIP extracts the best-effort client IP from Cloudflare/proxy headers or RemoteAddr.
func ClientIP(r *http.Request) string {
	if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
		return cf
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return xff
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// IPRateLimiter is a lightweight fixed-window per-IP rate limiter.
type IPRateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	buckets map[string]*rateBucket
}

type rateBucket struct {
	count   int
	resetAt time.Time
}

// NewIPRateLimiter creates a rate limiter permitting limit requests per window per IP.
func NewIPRateLimiter(limit int, window time.Duration) *IPRateLimiter {
	return &IPRateLimiter{
		limit:   limit,
		window:  window,
		buckets: make(map[string]*rateBucket),
	}
}

// Allow reports whether the key (IP) is within the allowed rate limit.
func (l *IPRateLimiter) Allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) > 4096 {
		for k, b := range l.buckets {
			if now.After(b.resetAt) {
				delete(l.buckets, k)
			}
		}
	}

	b, ok := l.buckets[key]
	if !ok || now.After(b.resetAt) {
		l.buckets[key] = &rateBucket{count: 1, resetAt: now.Add(l.window)}
		return true
	}
	if b.count >= l.limit {
		return false
	}
	b.count++
	return true
}
