// Package auth implements Google OpenID Connect (OIDC + PKCE), allowlist & immutable sub pinning,
// HMAC-hashed server-backed sessions (__Host-<app>_session), and request authentication middleware.
package auth

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound        = errors.New("not found")
	ErrEmailDenied     = errors.New("email is not in allowlist")
	ErrUserInactive    = errors.New("user account is inactive")
	ErrInvalidToken    = errors.New("invalid or expired token")
	ErrTokenReplayed   = errors.New("token already consumed")
	ErrUntrustedIssuer = errors.New("untrusted sso issuer")
	ErrTurnstileFailed = errors.New("turnstile verification failed")
	ErrRateLimited     = errors.New("rate limit exceeded")
	ErrSessionNeeded   = errors.New("authentication required")
)

// User represents an authenticated allowlisted user.
type User struct {
	ID          string    `json:"id"`
	GoogleSub   string    `json:"-"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	AvatarURL   string    `json:"avatar_url"`
	Role        string    `json:"role"`
	Active      bool      `json:"active"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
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

// Store abstracts user, session, OIDC transaction, and audit persistence.
type Store interface {
	GetUserByID(ctx context.Context, id string) (*User, error)
	GetUserBySub(ctx context.Context, sub string) (*User, error)
	GetUserByEmail(ctx context.Context, email string) (*User, error)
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
