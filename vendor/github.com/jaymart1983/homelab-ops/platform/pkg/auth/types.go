// Package auth implements Google OpenID Connect (OIDC + PKCE), allowlist & immutable sub pinning,
// HMAC-hashed server-backed sessions (__Host-<app>_session), and request authentication middleware.
package auth

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	ErrNotFound        = errors.New("not found")
	ErrEmailDenied     = errors.New("email is not in allowlist")
	ErrUserInactive    = errors.New("user account is inactive")
	ErrInvalidToken    = errors.New("invalid or expired token")
	ErrTokenReplayed   = errors.New("token already consumed")
	ErrTokenLocked     = errors.New("verification code locked after too many attempts")
	ErrUntrustedIssuer = errors.New("untrusted sso issuer")
	ErrTurnstileFailed = errors.New("turnstile verification failed")
	ErrRateLimited           = errors.New("rate limit exceeded")
	ErrSessionNeeded         = errors.New("authentication required")
	ErrPasskeyUnavailable    = errors.New("passkey store unavailable")
	ErrAuthMigrationRequired = errors.New("auth schema migration 0007 required")
)

// UserProfile holds optional toggleable per-app user profile fields stored in auth.users.profile JSONB.
type UserProfile struct {
	Phone    string `json:"phone,omitempty"`
	Address  string `json:"address,omitempty"`
	AboutMe  string `json:"about_me,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// User represents an authenticated allowlisted user.
type User struct {
	ID              string      `json:"id"`
	GoogleSub       string      `json:"-"`
	Email           string      `json:"email"`
	DisplayName     string      `json:"display_name"`
	AvatarURL       string      `json:"avatar_url"`
	AvatarData      []byte      `json:"-"`
	AvatarMime      string      `json:"-"`
	AvatarUpdatedAt *time.Time  `json:"-"`
	PasswordHash    string      `json:"-"`
	EmailVerifiedAt *time.Time  `json:"email_verified_at,omitempty"`
	Role            string      `json:"role"`
	Active          bool        `json:"active"`
	Profile         UserProfile `json:"profile"`
	CreatedAt       time.Time   `json:"created_at"`
	UpdatedAt       time.Time   `json:"updated_at"`
}

// EffectiveAvatarURL returns the cache-busted custom avatar endpoint URL when custom
// AvatarData is stored, or falls back to the Google OIDC AvatarURL (or empty string).
func (u *User) EffectiveAvatarURL() string {
	if u == nil {
		return ""
	}
	if len(u.AvatarData) > 0 && u.AvatarMime != "" && u.ID != "" {
		ts := u.UpdatedAt.Unix()
		if u.AvatarUpdatedAt != nil && !u.AvatarUpdatedAt.IsZero() {
			ts = u.AvatarUpdatedAt.Unix()
		}
		return fmt.Sprintf("/api/users/%s/avatar?v=%d", u.ID, ts)
	}
	return u.AvatarURL
}

// Session represents a persisted hashed browser session.
type Session struct {
	ID         string
	UserID     string
	TokenHash  string
	UserAgent  string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
}

// OIDCTransaction stores single-use PKCE/state/nonce material for an in-flight Google sign-in.
type OIDCTransaction struct {
	StateHash    string
	NonceHash    string
	CodeVerifier string
	NextPath     string
	ExpiresAt    time.Time
}

// EmailVerificationToken stores a single-use hashed verification link token and 6-digit code
// for opt-in email/password registration ("register") or password reset ("reset").
type EmailVerificationToken struct {
	TokenHash   string
	CodeHash    string
	Email       string
	DisplayName string
	Purpose     string
	ExpiresAt   time.Time
	ConsumedAt  *time.Time
	Attempts    int
	CreatedAt   time.Time
}

// WebAuthnCredential represents a persisted FIDO2/WebAuthn discoverable passkey bound to a user.
type WebAuthnCredential struct {
	ID              string     `json:"id"`
	UserID          string     `json:"user_id"`
	CredentialID    []byte     `json:"-"`
	PublicKey       []byte     `json:"-"`
	AttestationType string     `json:"attestation_type"`
	AAGUID          []byte     `json:"-"`
	SignCount       uint32     `json:"sign_count"`
	Transports      []string   `json:"transports"`
	BackupEligible  bool       `json:"backup_eligible"`
	BackupState     bool       `json:"backup_state"`
	Label           string     `json:"label"`
	CreatedAt       time.Time  `json:"created_at"`
	LastUsedAt      *time.Time `json:"last_used_at,omitempty"`
}

// WebAuthnChallenge stores a single-use serialized WebAuthn ceremony SessionData.
type WebAuthnChallenge struct {
	ID          string
	Challenge   string
	Purpose     string // "register" or "login"
	UserID      string // empty for discoverable login
	SessionData []byte
	ExpiresAt   time.Time
	ConsumedAt  *time.Time
}

// OTPChallenge stores a single-use HMAC-hashed passwordless OTP code and optional magic/invite link token.
type OTPChallenge struct {
	ID            string
	Channel       string // "email", "sms", or "invite"
	Target        string // normalized email or E.164 phone
	UserID        string // optional
	CodeHash      string
	LinkTokenHash string
	ExpiresAt     time.Time
	Attempts      int
	ConsumedAt    *time.Time
	CreatedAt     time.Time
}

// TOTPFactor represents a user's encrypted RFC 6238 TOTP authenticator app factor.
type TOTPFactor struct {
	UserID          string
	SecretEncrypted string
	Enabled         bool
	CreatedAt       time.Time
	VerifiedAt      *time.Time
	LastUsedStep    int64
}

// TOTPRecoveryCode represents a single-use HMAC-hashed TOTP recovery code.
type TOTPRecoveryCode struct {
	ID       string
	UserID   string
	CodeHash string
	UsedAt   *time.Time
}

// Store abstracts user, session, OIDC transaction, and audit persistence.
type Store interface {
	GetUserByID(ctx context.Context, id string) (*User, error)
	GetUserBySub(ctx context.Context, sub string) (*User, error)
	GetUserByEmail(ctx context.Context, email string) (*User, error)
	CountUsers(ctx context.Context) (int, error)
	UpsertUser(ctx context.Context, u *User) (*User, error)

	CreateSession(ctx context.Context, s *Session) error
	GetSessionByHash(ctx context.Context, tokenHash string) (*Session, *User, error)
	TouchSession(ctx context.Context, sessionID string, newExpiry time.Time) error
	RevokeSession(ctx context.Context, tokenHash string) error
	RevokeAllUserSessions(ctx context.Context, userID string) error

	PutOIDCTransaction(ctx context.Context, tx *OIDCTransaction) error
	ConsumeOIDCTransaction(ctx context.Context, stateHash string) (*OIDCTransaction, error)

	RecordAudit(ctx context.Context, eventType string, userID string, clientID string, detail map[string]any) error
}

// userBootstrapStore is an optional Store capability implemented by MemoryStore and PostgresStore
// to atomically assign "admin" to the very first user on a fresh deployment and defaultRole thereafter.
type userBootstrapStore interface {
	CreateUserWithBootstrapRole(ctx context.Context, u *User, forceAdmin bool, defaultRole string) (*User, error)
}

// passwordAuthStore is an optional Store capability implemented by MemoryStore and PostgresStore
// for storing and atomically consuming email verification tokens and 6-digit codes.
type passwordAuthStore interface {
	PutEmailVerificationToken(ctx context.Context, tok *EmailVerificationToken) error
	ConsumeEmailVerificationByToken(ctx context.Context, tokenHash, purpose string, maxAttempts int) (*EmailVerificationToken, error)
	ConsumeEmailVerificationByCode(ctx context.Context, email, codeHash, purpose string, maxAttempts int) (*EmailVerificationToken, error)
}

// passkeyStore is an optional Store capability implemented by MemoryStore and PostgresStore
// for persisting discoverable WebAuthn passkeys and single-use ceremony challenges.
type passkeyStore interface {
	PutWebAuthnChallenge(ctx context.Context, ch *WebAuthnChallenge) (*WebAuthnChallenge, error)
	ConsumeWebAuthnChallenge(ctx context.Context, id, purpose string) (*WebAuthnChallenge, error)
	CreateWebAuthnCredential(ctx context.Context, cred *WebAuthnCredential) (*WebAuthnCredential, error)
	ListWebAuthnCredentialsByUser(ctx context.Context, userID string) ([]WebAuthnCredential, error)
	GetWebAuthnCredentialByCredentialID(ctx context.Context, credentialID []byte) (*WebAuthnCredential, error)
	UpdateWebAuthnCredentialUsage(ctx context.Context, id string, signCount uint32, backupState bool, lastUsedAt time.Time) error
	DeleteWebAuthnCredential(ctx context.Context, userID, id string) error
}

// otpStore is an optional Store capability implemented by MemoryStore and PostgresStore
// for passwordless Email, SMS, and Admin Invite OTP challenges and phone lookup.
type otpStore interface {
	PutOTPChallenge(ctx context.Context, ch *OTPChallenge) (*OTPChallenge, error)
	ConsumeOTPByLinkToken(ctx context.Context, channels []string, linkTokenHash string, maxAttempts int) (*OTPChallenge, error)
	ConsumeOTPByCode(ctx context.Context, channels []string, target, codeHash string, maxAttempts int) (*OTPChallenge, error)
	GetUserByPhone(ctx context.Context, normalizedPhone string) (*User, error)
}

// totpStore is an optional Store capability implemented by MemoryStore and PostgresStore
// for encrypted RFC 6238 TOTP factors and single-use recovery codes.
type totpStore interface {
	UpsertTOTPFactor(ctx context.Context, factor *TOTPFactor) error
	GetTOTPFactor(ctx context.Context, userID string) (*TOTPFactor, error)
	EnableTOTPFactor(ctx context.Context, userID string, verifiedAt time.Time, lastUsedStep int64) error
	AdvanceTOTPLastUsedStep(ctx context.Context, userID string, step int64) (bool, error)
	DeleteTOTPFactor(ctx context.Context, userID string) error
	ReplaceTOTPRecoveryCodes(ctx context.Context, userID string, codeHashes []string) error
	CountUnusedTOTPRecoveryCodes(ctx context.Context, userID string) (int, error)
	ConsumeTOTPRecoveryCode(ctx context.Context, userID, codeHash string) (bool, error)
}

type ctxKey struct{}

// UserFromContext retrieves the authenticated user attached by middleware.
func UserFromContext(ctx context.Context) (*User, bool) {
	u, ok := ctx.Value(ctxKey{}).(*User)
	return u, ok && u != nil
}

// WithUser attaches an authenticated user to ctx.
func WithUser(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, ctxKey{}, u)
}
