// Package config loads and validates portable, fail-closed application configuration
// across Unraid, Cloudflare Containers, Cloud Run/ECS, and local Docker/Podman hosts.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	slugPattern = regexp.MustCompile(`^[a-z][a-z0-9]{1,15}$`)
	rolePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

// SSOAppConfig describes a federated peer app available in the App Switcher and /auth/sso/launch?app=<slug>.
type SSOAppConfig struct {
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Origin string `json:"origin"`
}

// ProfileFields controls which optional user profile fields are enabled for an app.
// display_name is always editable; optional fields are opted in via AUTH_PROFILE_FIELDS
// or configured directly in Go code.
type ProfileFields struct {
	Phone    bool `json:"phone"`
	Address  bool `json:"address"`
	AboutMe  bool `json:"about_me"`
	Timezone bool `json:"timezone"`
}

// AnyOptional reports whether at least one optional profile field is enabled.
func (p ProfileFields) AnyOptional() bool {
	return p.Phone || p.Address || p.AboutMe || p.Timezone
}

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
	AllowPublicSignup   bool
	GoogleAuthEnabled   bool
	PasswordAuthEnabled bool
	PasskeyEnabled      bool
	EmailOTPEnabled     bool
	SMSOTPEnabled       bool
	TOTPEnabled         bool
	DefaultUserRole     string
	AuthPolicyHubURL    string
	AuthPolicyToken     string
	SessionDays         int
	DevLogin            bool
	DatabaseURL         string
	DatabaseReadonlyURL string
	// Media storage: "local" (default, Unraid/local volume) or "s3" (Cloudflare R2 / AWS S3 / MinIO).
	MediaBackend      string
	MediaDir          string
	S3Endpoint        string
	S3Region          string
	S3Bucket          string
	S3AccessKeyID     string
	S3SecretAccessKey string
	S3PathStyle       bool

	// Background jobs: in-process ticker (Unraid/always-on) or external webhook cron (scale-to-zero cloud).
	JobCronSecret              string
	DisableInternalJobSchedule bool

	// Optional Trusted MCP Gateway SSO (Ed25519 JWKS verification).
	MCPGatewayIssuer  string
	MCPGatewayJWKSURL string

	// Optional Cross-App Web SSO Handoff (short-lived single-use Ed25519 JWT via /.well-known/jwks.json).
	SSOTrustedIssuers []string
	SSOAllowedTargets []string
	SSOApps           []SSOAppConfig
	SSOIssuerEnabled  bool

	// Optional Cloudflare Turnstile CAPTCHA on /auth/google/start (disabled when both keys unset).
	TurnstileSiteKey   string
	TurnstileSecretKey string
	TurnstileVerifyURL string

	// Per-IP rate limit (requests/min) on /auth/google/start and /auth/sso/handoff (default 20).
	AuthStartRateLimit int

	// Toggleable optional user profile fields (AUTH_PROFILE_FIELDS=phone,address,about_me,timezone).
	ProfileFields ProfileFields

	// Optional AI, Web Push, Comms, and WebRTC integrations.
	AIProvider          string
	AIBridgeURL         string
	AIBridgeToken       string
	GeminiAPIKey        string
	GeminiModel         string
	VAPIDPublicKey      string
	VAPIDPrivateKey     string
	VAPIDSubject        string
	CommsSMSProvider    string
	CommsEmailProvider  string
	TelnyxAPIKey        string
	TelnyxFromNumber    string
	TelnyxFromEmail     string
	TelnyxPublicKey     string
	TelnyxWebhookSecret string
	TelnyxDomainID      string
	EmailDomain         string
	ResendAPIKey        string
	ResendFromEmail     string
	ResendWebhookSecret string
	SignalAPIURL        string
	SignalFromNumber    string
	SignalWebhookSecret string
	TwilioAccountSID    string
	TwilioAuthToken     string
	TwilioFromNumber    string
	SMTPHost            string
	SMTPPort            string
	SMTPUser            string
	SMTPPass            string
	SMTPFromEmail       string
	RTCTurnTokenID      string
	RTCTurnAPIToken     string
	RTCStunURLs         string
	RTCTurnURL          string
	RTCTurnUsername     string
	RTCTurnCredential   string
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

	devLogin := parseBool(get("AUTH_DEV_LOGIN", ""))

	listenAddr := get("APP_LISTEN_ADDR", "")
	if listenAddr == "" {
		if port := get("PORT", ""); port != "" {
			listenAddr = ":" + port
		} else {
			listenAddr = ":8080"
		}
	}

	mediaBackend := strings.ToLower(get("MEDIA_BACKEND", "local"))
	s3PathStyle := true
	if raw := get("S3_PATH_STYLE", ""); raw != "" {
		s3PathStyle = parseBool(raw)
	}

	authStartRateLimit := 20
	if raw := get("AUTH_START_RATE_LIMIT", ""); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 10000 {
			return nil, fmt.Errorf("AUTH_START_RATE_LIMIT must be an integer between 0 and 10000")
		}
		authStartRateLimit = n
	}

	ssoTrustedIssuers, err := parseOriginList(get("AUTH_SSO_TRUSTED_ISSUERS", ""), "AUTH_SSO_TRUSTED_ISSUERS")
	if err != nil {
		return nil, err
	}
	ssoAllowedTargets, err := parseOriginList(get("AUTH_SSO_ALLOWED_TARGETS", ""), "AUTH_SSO_ALLOWED_TARGETS")
	if err != nil {
		return nil, err
	}
	ssoApps, err := parseSSOApps(get("AUTH_SSO_APPS", ""))
	if err != nil {
		return nil, err
	}
	profileFields, err := parseProfileFields(get("AUTH_PROFILE_FIELDS", ""))
	if err != nil {
		return nil, err
	}

	publicOrigin := strings.TrimRight(get("APP_PUBLIC_ORIGIN", ""), "/")

	cfg := &Config{
		AppSlug:                    strings.ToLower(get("APP_SLUG", "")),
		AppName:                    get("APP_NAME", ""),
		PublicOrigin:               publicOrigin,
		ListenAddr:                 listenAddr,
		SessionKey:                 []byte(get("APP_SESSION_KEY", "")),
		GoogleClientID:             get("GOOGLE_CLIENT_ID", ""),
		GoogleClientSecret:         get("GOOGLE_CLIENT_SECRET", ""),
		AllowedEmails:              parseEmailSet(get("AUTH_ALLOWED_EMAILS", "")),
		AdminEmails:                parseEmailSet(get("AUTH_ADMIN_EMAILS", "")),
		AllowPublicSignup:          parseBool(get("AUTH_ALLOW_PUBLIC_SIGNUP", "")),
		GoogleAuthEnabled:          parseBoolDefault(get("AUTH_GOOGLE_ENABLED", ""), true),
		PasswordAuthEnabled:        parseBool(get("AUTH_PASSWORD_ENABLED", "")),
		PasskeyEnabled:             parseBoolDefault(get("AUTH_PASSKEY_ENABLED", ""), publicOrigin != ""),
		EmailOTPEnabled:            parseBoolDefault(get("AUTH_EMAIL_OTP_ENABLED", ""), true),
		SMSOTPEnabled:              parseBoolDefault(get("AUTH_SMS_OTP_ENABLED", ""), false),
		TOTPEnabled:                parseBoolDefault(get("AUTH_TOTP_ENABLED", ""), true),
		DefaultUserRole:            strings.ToLower(get("AUTH_DEFAULT_ROLE", "member")),
		AuthPolicyHubURL:           strings.TrimRight(get("AUTH_POLICY_HUB_URL", ""), "/"),
		AuthPolicyToken:            get("AUTH_POLICY_TOKEN", ""),
		SessionDays:                sessionDays,
		DevLogin:                   devLogin,
		DatabaseURL:                get("DATABASE_URL", ""),
		DatabaseReadonlyURL:        get("DATABASE_READONLY_URL", ""),
		MediaBackend:               mediaBackend,
		MediaDir:                   get("MEDIA_DIR", "/data/media"),
		S3Endpoint:                 strings.TrimRight(get("S3_ENDPOINT", ""), "/"),
		S3Region:                   get("S3_REGION", "auto"),
		S3Bucket:                   get("S3_BUCKET", ""),
		S3AccessKeyID:              get("S3_ACCESS_KEY_ID", ""),
		S3SecretAccessKey:          get("S3_SECRET_ACCESS_KEY", ""),
		S3PathStyle:                s3PathStyle,
		JobCronSecret:              get("JOB_CRON_SECRET", ""),
		DisableInternalJobSchedule: parseBool(get("JOBS_DISABLE_INTERNAL_SCHEDULER", "")),
		MCPGatewayIssuer:           strings.TrimRight(get("MCP_GATEWAY_ISSUER", ""), "/"),
		MCPGatewayJWKSURL:          strings.TrimSpace(get("MCP_GATEWAY_JWKS_URL", "")),
		SSOTrustedIssuers:          ssoTrustedIssuers,
		SSOAllowedTargets:          ssoAllowedTargets,
		SSOApps:                    ssoApps,
		SSOIssuerEnabled:           parseBool(get("AUTH_SSO_ISSUER_ENABLED", "")),
		TurnstileSiteKey:           get("TURNSTILE_SITE_KEY", ""),
		TurnstileSecretKey:         get("TURNSTILE_SECRET_KEY", ""),
		TurnstileVerifyURL:         get("TURNSTILE_VERIFY_URL", "https://challenges.cloudflare.com/turnstile/v0/siteverify"),
		AuthStartRateLimit:         authStartRateLimit,
		ProfileFields:              profileFields,
		AIProvider:                 strings.ToLower(get("AI_PROVIDER", "auto")),
		AIBridgeURL:                strings.TrimRight(get("AI_BRIDGE_URL", get("CHAT_BRIDGE_URL", "")), "/"),
		AIBridgeToken:              get("AI_BRIDGE_TOKEN", get("CHAT_BRIDGE_TOKEN", "")),
		GeminiAPIKey:               get("GEMINI_API_KEY", ""),
		GeminiModel:                get("GEMINI_MODEL", "gemini-2.5-flash"),
		VAPIDPublicKey:             get("VAPID_PUBLIC_KEY", ""),
		VAPIDPrivateKey:            get("VAPID_PRIVATE_KEY", ""),
		VAPIDSubject:               get("VAPID_SUBJECT", ""),
		CommsSMSProvider:           strings.ToLower(get("COMMS_SMS_PROVIDER", "telnyx")),
		CommsEmailProvider:         strings.ToLower(get("COMMS_EMAIL_PROVIDER", "telnyx")),
		TelnyxAPIKey:               get("TELNYX_API_KEY", ""),
		TelnyxFromNumber:           normalizeE164(get("TELNYX_FROM_NUMBER", get("TELNYX_PHONE_NUMBER", ""))),
		TelnyxFromEmail:            get("TELNYX_FROM_EMAIL", ""),
		TelnyxPublicKey:            get("TELNYX_PUBLIC_KEY", ""),
		TelnyxWebhookSecret:        get("TELNYX_WEBHOOK_SECRET", ""),
		TelnyxDomainID:             get("TELNYX_DOMAIN_ID", ""),
		EmailDomain:                strings.ToLower(get("EMAIL_DOMAIN", "")),
		ResendAPIKey:               get("RESEND_API_KEY", ""),
		ResendFromEmail:            get("RESEND_FROM_EMAIL", ""),
		ResendWebhookSecret:        get("RESEND_WEBHOOK_SECRET", ""),
		SignalAPIURL:               strings.TrimRight(get("SIGNAL_API_URL", ""), "/"),
		SignalFromNumber:           get("SIGNAL_FROM_NUMBER", ""),
		SignalWebhookSecret:        get("SIGNAL_WEBHOOK_SECRET", ""),
		TwilioAccountSID:           get("TWILIO_ACCOUNT_SID", ""),
		TwilioAuthToken:            get("TWILIO_AUTH_TOKEN", ""),
		TwilioFromNumber:           get("TWILIO_FROM_NUMBER", ""),
		SMTPHost:                   get("SMTP_HOST", ""),
		SMTPPort:                   get("SMTP_PORT", "587"),
		SMTPUser:                   get("SMTP_USER", ""),
		SMTPPass:                   get("SMTP_PASS", ""),
		SMTPFromEmail:              get("SMTP_FROM_EMAIL", ""),
		RTCTurnTokenID:             get("RTC_TURN_TOKEN_ID", ""),
		RTCTurnAPIToken:            get("RTC_TURN_API_TOKEN", ""),
		RTCStunURLs:                get("RTC_STUN_URLS", "stun:stun.cloudflare.com:3478,stun:stun.l.google.com:19302"),
		RTCTurnURL:                 get("RTC_TURN_URL", ""),
		RTCTurnUsername:            get("RTC_TURN_USERNAME", ""),
		RTCTurnCredential:          get("RTC_TURN_CREDENTIAL", ""),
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

	c.DefaultUserRole = strings.ToLower(strings.TrimSpace(c.DefaultUserRole))
	if c.DefaultUserRole == "" {
		c.DefaultUserRole = "member"
	}
	if !IsValidRole(c.DefaultUserRole) {
		return fmt.Errorf("AUTH_DEFAULT_ROLE %q must match ^[a-z][a-z0-9_-]{0,31}$", c.DefaultUserRole)
	}

	if c.MediaBackend != "" && c.MediaBackend != "local" && c.MediaBackend != "s3" {
		return fmt.Errorf("MEDIA_BACKEND %q must be 'local' or 's3'", c.MediaBackend)
	}
	if c.MediaBackend == "s3" {
		if c.S3Endpoint == "" || c.S3Bucket == "" || c.S3AccessKeyID == "" || c.S3SecretAccessKey == "" {
			return errors.New("MEDIA_BACKEND=s3 requires S3_ENDPOINT, S3_BUCKET, S3_ACCESS_KEY_ID, and S3_SECRET_ACCESS_KEY")
		}
	}

	isLocal := IsLocalOrigin(u)
	if c.DevLogin && !isLocal {
		return fmt.Errorf("AUTH_DEV_LOGIN=1 is forbidden for non-localhost origin %q", c.PublicOrigin)
	}

	if !c.DevLogin {
		if c.GoogleAuthEnabled {
			if c.GoogleClientID == "" {
				return errors.New("GOOGLE_CLIENT_ID is required in production")
			}
			if c.GoogleClientSecret == "" {
				return errors.New("GOOGLE_CLIENT_SECRET is required in production")
			}
		}
		if c.AllowPublicSignup {
			if c.TurnstileSiteKey == "" || c.TurnstileSecretKey == "" {
				return errors.New("AUTH_ALLOW_PUBLIC_SIGNUP=true requires both TURNSTILE_SITE_KEY and TURNSTILE_SECRET_KEY in production")
			}
			if len(c.AllowedEmails) == 0 && len(c.AdminEmails) == 0 {
				return errors.New("AUTH_ALLOW_PUBLIC_SIGNUP=true requires AUTH_ADMIN_EMAILS (or AUTH_ALLOWED_EMAILS) to contain at least one email in production")
			}
		} else if len(c.AllowedEmails) == 0 {
			return errors.New("AUTH_ALLOWED_EMAILS must contain at least one email in production")
		}
		if c.PasswordAuthEnabled && (c.TurnstileSiteKey == "" || c.TurnstileSecretKey == "") {
			return errors.New("AUTH_PASSWORD_ENABLED=true requires both TURNSTILE_SITE_KEY and TURNSTILE_SECRET_KEY in production")
		}
	}

	if c.AuthPolicyHubURL != "" {
		pu, err := url.Parse(c.AuthPolicyHubURL)
		if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			return fmt.Errorf("AUTH_POLICY_HUB_URL %q must be a valid http(s) URL", c.AuthPolicyHubURL)
		}
	}

	if c.AIProvider == "" {
		c.AIProvider = "auto"
	}
	switch c.AIProvider {
	case "auto", "agy", "gemini":
	default:
		return fmt.Errorf("AI_PROVIDER %q must be auto, agy, or gemini", c.AIProvider)
	}
	if c.AIBridgeURL != "" {
		bu, err := url.Parse(c.AIBridgeURL)
		if err != nil || (bu.Scheme != "http" && bu.Scheme != "https") || bu.Host == "" {
			return fmt.Errorf("AI_BRIDGE_URL %q must be a valid http(s) URL", c.AIBridgeURL)
		}
	}

	if c.MCPGatewayIssuer != "" {
		norm, err := normalizeOriginURL(c.MCPGatewayIssuer, "MCP_GATEWAY_ISSUER")
		if err != nil {
			return err
		}
		c.MCPGatewayIssuer = norm
	}

	if (c.TurnstileSiteKey == "") != (c.TurnstileSecretKey == "") {
		return errors.New("TURNSTILE_SITE_KEY and TURNSTILE_SECRET_KEY must both be set or both be empty")
	}

	for i, iss := range c.SSOTrustedIssuers {
		norm, err := normalizeOriginURL(iss, "AUTH_SSO_TRUSTED_ISSUERS")
		if err != nil {
			return err
		}
		c.SSOTrustedIssuers[i] = norm
	}
	for i, tgt := range c.SSOAllowedTargets {
		norm, err := normalizeOriginURL(tgt, "AUTH_SSO_ALLOWED_TARGETS")
		if err != nil {
			return err
		}
		c.SSOAllowedTargets[i] = norm
	}
	for i := range c.SSOApps {
		c.SSOApps[i].Slug = strings.ToLower(strings.TrimSpace(c.SSOApps[i].Slug))
		if !IsValidSlug(c.SSOApps[i].Slug) {
			return fmt.Errorf("AUTH_SSO_APPS slug %q must match ^[a-z][a-z0-9]{1,15}$", c.SSOApps[i].Slug)
		}
		norm, err := normalizeOriginURL(c.SSOApps[i].Origin, "AUTH_SSO_APPS")
		if err != nil {
			return err
		}
		c.SSOApps[i].Origin = norm
		if strings.TrimSpace(c.SSOApps[i].Name) == "" {
			c.SSOApps[i].Name = strings.ToUpper(c.SSOApps[i].Slug[:1]) + c.SSOApps[i].Slug[1:]
		}
		if !c.IsAllowedSSOTarget(norm) {
			c.SSOAllowedTargets = append(c.SSOAllowedTargets, norm)
		}
	}

	return nil
}

// TurnstileEnabled reports whether Cloudflare Turnstile CAPTCHA verification is active.
func (c *Config) TurnstileEnabled() bool {
	return c.TurnstileSiteKey != "" && c.TurnstileSecretKey != ""
}

// SSOIssuerActive reports whether this app mints outbound Ed25519 SSO handoff tokens.
func (c *Config) SSOIssuerActive() bool {
	return c.SSOIssuerEnabled || len(c.SSOAllowedTargets) > 0 || len(c.SSOApps) > 0
}

// LookupSSOApp finds a configured federated peer app by canonical lowercase slug.
func (c *Config) LookupSSOApp(slug string) (SSOAppConfig, bool) {
	want := strings.ToLower(strings.TrimSpace(slug))
	for _, a := range c.SSOApps {
		if a.Slug == want {
			return a, true
		}
	}
	return SSOAppConfig{}, false
}

// IsTrustedSSOIssuer reports whether origin is listed in AUTH_SSO_TRUSTED_ISSUERS.
func (c *Config) IsTrustedSSOIssuer(origin string) bool {
	norm := strings.TrimRight(strings.TrimSpace(origin), "/")
	for _, iss := range c.SSOTrustedIssuers {
		if strings.EqualFold(iss, norm) {
			return true
		}
	}
	return false
}

// IsAllowedSSOTarget reports whether origin is listed in AUTH_SSO_ALLOWED_TARGETS.
func (c *Config) IsAllowedSSOTarget(origin string) bool {
	norm := strings.TrimRight(strings.TrimSpace(origin), "/")
	for _, tgt := range c.SSOAllowedTargets {
		if strings.EqualFold(tgt, norm) {
			return true
		}
	}
	return false
}

// EffectiveMCPGatewayJWKSURL returns the configured MCP_GATEWAY_JWKS_URL override or
// derives <MCP_GATEWAY_ISSUER>/.well-known/jwks.json when MCP_GATEWAY_ISSUER is set.
func (c *Config) EffectiveMCPGatewayJWKSURL() string {
	if c.MCPGatewayJWKSURL != "" {
		return c.MCPGatewayJWKSURL
	}
	if c.MCPGatewayIssuer != "" {
		return c.MCPGatewayIssuer + "/.well-known/jwks.json"
	}
	return ""
}

// IsValidSlug validates a canonical lowercase app slug.
func IsValidSlug(slug string) bool {
	return slugPattern.MatchString(slug)
}

// IsValidRole validates a lowercase user role identifier (e.g. "member", "client", "trainer", "admin").
func IsValidRole(role string) bool {
	return rolePattern.MatchString(role)
}

// EffectiveDefaultUserRole returns the configured DefaultUserRole, falling back to "member".
func (c *Config) EffectiveDefaultUserRole() string {
	role := strings.ToLower(strings.TrimSpace(c.DefaultUserRole))
	if role == "" {
		return "member"
	}
	return role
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

func normalizeOriginURL(raw, field string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%s %q must be a valid http(s) origin", field, raw)
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("%s %q must not include a path", field, raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%s %q must not include query or fragment", field, raw)
	}
	return strings.ToLower(u.Scheme) + "://" + u.Host, nil
}

func parseOriginList(raw, field string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	seen := make(map[string]struct{})
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		norm, err := normalizeOriginURL(part, field)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(norm)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, norm)
	}
	return out, nil
}

// parseSSOApps parses AUTH_SSO_APPS from either:
//   - compact form: "hub=https://hub.example.com|Hub,email=https://email.example.com"
//   - JSON array:   [{"slug":"hub","name":"Hub","origin":"https://hub.example.com"}]
func parseSSOApps(raw string) ([]SSOAppConfig, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if strings.HasPrefix(s, "[") {
		var apps []SSOAppConfig
		if err := json.Unmarshal([]byte(s), &apps); err != nil {
			return nil, fmt.Errorf("AUTH_SSO_APPS invalid JSON: %w", err)
		}
		return apps, nil
	}
	seen := make(map[string]struct{})
	var out []SSOAppConfig
	for _, entry := range strings.Split(s, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		slugPart, rest, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("AUTH_SSO_APPS entry %q must be slug=origin or slug=origin|Name", entry)
		}
		slug := strings.ToLower(strings.TrimSpace(slugPart))
		originPart, namePart, _ := strings.Cut(rest, "|")
		origin := strings.TrimSpace(originPart)
		name := strings.TrimSpace(namePart)
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}
		out = append(out, SSOAppConfig{Slug: slug, Name: name, Origin: origin})
	}
	return out, nil
}

// parseProfileFields parses AUTH_PROFILE_FIELDS (comma-separated: phone,address,about_me,timezone).
func parseProfileFields(raw string) (ProfileFields, error) {
	var pf ProfileFields
	if strings.TrimSpace(raw) == "" {
		return pf, nil
	}
	for _, part := range strings.Split(raw, ",") {
		field := strings.ToLower(strings.TrimSpace(part))
		if field == "" {
			continue
		}
		switch field {
		case "phone":
			pf.Phone = true
		case "address":
			pf.Address = true
		case "about_me":
			pf.AboutMe = true
		case "timezone":
			pf.Timezone = true
		default:
			return ProfileFields{}, fmt.Errorf("AUTH_PROFILE_FIELDS contains unknown field %q (allowed: phone, address, about_me, timezone)", field)
		}
	}
	return pf, nil
}

func parseBool(raw string) bool {
	return raw == "1" || strings.EqualFold(raw, "true") || strings.EqualFold(raw, "yes")
}

func parseBoolDefault(raw string, def bool) bool {
	if strings.TrimSpace(raw) == "" {
		return def
	}
	return parseBool(raw)
}

func normalizeE164(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "+") {
		return s
	}
	var digits strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	d := digits.String()
	if len(d) == 10 {
		return "+1" + d
	}
	if len(d) == 11 && strings.HasPrefix(d, "1") {
		return "+" + d
	}
	return s
}
