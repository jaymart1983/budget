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
	ErrRateLimited     = errors.New("rate limit exceeded")
	ErrSessionNeeded   = errors.New("authentication required")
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
