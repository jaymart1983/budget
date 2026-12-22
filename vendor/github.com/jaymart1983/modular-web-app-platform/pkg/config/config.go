// Package config loads and validates portable, fail-closed application configuration.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var slugPattern = regexp.MustCompile(`^[a-z][a-z0-9]{1,15}$`)

// Config holds the canonical generic container configuration for any mwap app.
type Config struct {
	AppSlug             string
	AppName             string
	PublicOrigin        string
	PublicOriginURL     *url.URL
	ListenAddr          string
	SessionKey          []byte
	GoogleClientID      string
	GoogleClientSecret  string
	AllowedEmails       map[string]struct{}
	AdminEmails         map[string]struct{}
	SessionDays         int
	DevLogin            bool
	DatabaseURL         string
	DatabaseReadonlyURL string
	MediaDir            string
	GeminiAPIKey        string
	GeminiModel         string
	VAPIDPublicKey      string
	VAPIDPrivateKey     string
	VAPIDSubject        string
}

// LoadFromEnv loads configuration from standard generic container environment variables
// and enforces fail-closed security invariants.
func LoadFromEnv() (*Config, error) {
	return Load(os.LookupEnv)
}

// Load parses and validates configuration using a custom lookup function (ideal for tests).
func Load(lookup func(string) (string, bool)) (*Config, error) {
	get := func(k, def string) string {
		if v, ok := lookup(k); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}

	sessionDays := 60
	if raw := get("AUTH_SESSION_DAYS", ""); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 365 {
			return nil, fmt.Errorf("AUTH_SESSION_DAYS must be an integer between 1 and 365")
		}
		sessionDays = n
	}

	devLogin := get("AUTH_DEV_LOGIN", "") == "1" || strings.EqualFold(get("AUTH_DEV_LOGIN", ""), "true")

	cfg := &Config{
		AppSlug:             strings.ToLower(get("APP_SLUG", "")),
		AppName:             get("APP_NAME", ""),
		PublicOrigin:        strings.TrimRight(get("APP_PUBLIC_ORIGIN", ""), "/"),
		ListenAddr:          get("APP_LISTEN_ADDR", ":8080"),
		SessionKey:          []byte(get("APP_SESSION_KEY", "")),
		GoogleClientID:      get("GOOGLE_CLIENT_ID", ""),
		GoogleClientSecret:  get("GOOGLE_CLIENT_SECRET", ""),
		AllowedEmails:       parseEmailSet(get("AUTH_ALLOWED_EMAILS", "")),
		AdminEmails:         parseEmailSet(get("AUTH_ADMIN_EMAILS", "")),
		SessionDays:         sessionDays,
		DevLogin:            devLogin,
		DatabaseURL:         get("DATABASE_URL", ""),
		DatabaseReadonlyURL: get("DATABASE_READONLY_URL", ""),
		MediaDir:            get("MEDIA_DIR", "/data/media"),
		GeminiAPIKey:        get("GEMINI_API_KEY", ""),
		GeminiModel:         get("GEMINI_MODEL", "gemini-2.5-flash"),
		VAPIDPublicKey:      get("VAPID_PUBLIC_KEY", ""),
		VAPIDPrivateKey:     get("VAPID_PRIVATE_KEY", ""),
		VAPIDSubject:        get("VAPID_SUBJECT", ""),
	}

	// Admin emails are implicitly allowed.
	for email := range cfg.AdminEmails {
		cfg.AllowedEmails[email] = struct{}{}
	}

	if cfg.AppName == "" && cfg.AppSlug != "" {
		cfg.AppName = strings.ToUpper(cfg.AppSlug[:1]) + cfg.AppSlug[1:]
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks all fail-closed invariants.
func (c *Config) Validate() error {
	if !IsValidSlug(c.AppSlug) {
		return fmt.Errorf("APP_SLUG %q must match ^[a-z][a-z0-9]{1,15}$", c.AppSlug)
	}
	if c.PublicOrigin == "" {
		return errors.New("APP_PUBLIC_ORIGIN is required")
	}
	u, err := url.Parse(c.PublicOrigin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("APP_PUBLIC_ORIGIN %q must be a valid http(s) origin", c.PublicOrigin)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("APP_PUBLIC_ORIGIN %q must not include a path", c.PublicOrigin)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("APP_PUBLIC_ORIGIN %q must not include query or fragment", c.PublicOrigin)
	}
	u.Path = ""
	c.PublicOriginURL = u
	c.PublicOrigin = u.Scheme + "://" + u.Host

	if len(c.SessionKey) < 32 {
		return errors.New("APP_SESSION_KEY must be at least 32 bytes")
	}

	isLocal := IsLocalOrigin(u)
	if c.DevLogin && !isLocal {
		return fmt.Errorf("AUTH_DEV_LOGIN=1 is forbidden for non-localhost origin %q", c.PublicOrigin)
	}

	if !c.DevLogin {
		if c.GoogleClientID == "" {
			return errors.New("GOOGLE_CLIENT_ID is required in production")
		}
		if c.GoogleClientSecret == "" {
			return errors.New("GOOGLE_CLIENT_SECRET is required in production")
		}
		if len(c.AllowedEmails) == 0 {
			return errors.New("AUTH_ALLOWED_EMAILS must contain at least one email in production")
		}
	}

	return nil
}

// IsValidSlug validates a canonical lowercase app slug.
func IsValidSlug(slug string) bool {
	return slugPattern.MatchString(slug)
}

// IsLocalOrigin reports whether u points to localhost or 127.0.0.1.
func IsLocalOrigin(u *url.URL) bool {
	if u == nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "localhost" || h == "127.0.0.1"
}

// IsHTTPS reports whether the app's canonical public origin uses HTTPS.
func (c *Config) IsHTTPS() bool {
	return c.PublicOriginURL != nil && c.PublicOriginURL.Scheme == "https"
}

// SessionCookieName returns __Host-<slug>_session over HTTPS or <slug>_session on local HTTP.
func (c *Config) SessionCookieName() string {
	if c.IsHTTPS() {
		return "__Host-" + c.AppSlug + "_session"
	}
	return c.AppSlug + "_session"
}

// SessionTTL returns the configured sliding session duration.
func (c *Config) SessionTTL() time.Duration {
	days := c.SessionDays
	if days <= 0 {
		days = 60
	}
	return time.Duration(days) * 24 * time.Hour
}

// TokenPrefix returns a standardized per-app token prefix such as "<slug>_at_", "<slug>_rt_", "<slug>_pat_", or "<slug>_ext_".
func (c *Config) TokenPrefix(kind string) string {
	return c.AppSlug + "_" + kind + "_"
}

// CallbackURL returns the Google OIDC redirect URI derived from APP_PUBLIC_ORIGIN.
func (c *Config) CallbackURL() string {
	return c.PublicOrigin + "/auth/google/callback"
}

// MCPResourceURL returns the canonical MCP endpoint URL.
func (c *Config) MCPResourceURL() string {
	return c.PublicOrigin + "/mcp"
}

// IsAllowedEmail reports whether email (normalized lowercase) is allowlisted.
func (c *Config) IsAllowedEmail(email string) bool {
	_, ok := c.AllowedEmails[strings.ToLower(strings.TrimSpace(email))]
	return ok
}

// IsAdminEmail reports whether email (normalized lowercase) has admin privileges.
func (c *Config) IsAdminEmail(email string) bool {
	_, ok := c.AdminEmails[strings.ToLower(strings.TrimSpace(email))]
	return ok
}

func parseEmailSet(raw string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		e := strings.ToLower(strings.TrimSpace(part))
		if e != "" {
			out[e] = struct{}{}
		}
	}
	return out
}
