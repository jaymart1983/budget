package auth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore persists users, sessions, OIDC transactions, and audit events in schema auth.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore creates a Postgres-backed auth store.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (p *PostgresStore) GetUserByID(ctx context.Context, id string) (*User, error) {
	return p.scanUser(ctx, `SELECT id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, created_at, updated_at FROM auth.users WHERE id = $1::uuid`, id)
}

func (p *PostgresStore) GetUserBySub(ctx context.Context, sub string) (*User, error) {
	return p.scanUser(ctx, `SELECT id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, created_at, updated_at FROM auth.users WHERE google_sub = $1`, sub)
}

func (p *PostgresStore) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	return p.scanUser(ctx, `SELECT id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, created_at, updated_at FROM auth.users WHERE lower(email) = $1`, strings.ToLower(strings.TrimSpace(email)))
}

func (p *PostgresStore) scanUser(ctx context.Context, q string, arg any) (*User, error) {
	var u User
	err := p.pool.QueryRow(ctx, q, arg).Scan(
		&u.ID, &u.GoogleSub, &u.Email, &u.DisplayName, &u.AvatarURL,
		&u.Role, &u.Active, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (p *PostgresStore) UpsertUser(ctx context.Context, u *User) (*User, error) {
	email := strings.ToLower(strings.TrimSpace(u.Email))
	var subPtr *string
	if u.GoogleSub != "" {
		subPtr = &u.GoogleSub
	}
	if u.ID != "" {
		var out User
		err := p.pool.QueryRow(ctx, `
			UPDATE auth.users
			SET google_sub = COALESCE($2, google_sub),
			    email = $3,
			    display_name = $4,
			    avatar_url = $5,
			    role = $6,
			    active = $7,
			    updated_at = now()
			WHERE id = $1::uuid
			RETURNING id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, created_at, updated_at
		`, u.ID, subPtr, email, u.DisplayName, u.AvatarURL, u.Role, u.Active).Scan(
			&out.ID, &out.GoogleSub, &out.Email, &out.DisplayName, &out.AvatarURL,
			&out.Role, &out.Active, &out.CreatedAt, &out.UpdatedAt,
		)
		return &out, err
	}
	var out User
	err := p.pool.QueryRow(ctx, `
		INSERT INTO auth.users (google_sub, email, display_name, avatar_url, role, active)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (email) DO UPDATE SET
			google_sub = COALESCE(auth.users.google_sub, EXCLUDED.google_sub),
			display_name = EXCLUDED.display_name,
			avatar_url = EXCLUDED.avatar_url,
			role = EXCLUDED.role,
			updated_at = now()
		RETURNING id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, created_at, updated_at
	`, subPtr, email, u.DisplayName, u.AvatarURL, u.Role, u.Active).Scan(
		&out.ID, &out.GoogleSub, &out.Email, &out.DisplayName, &out.AvatarURL,
		&out.Role, &out.Active, &out.CreatedAt, &out.UpdatedAt,
	)
	return &out, err
}

func (p *PostgresStore) CreateSession(ctx context.Context, s *Session) error {
	return p.pool.QueryRow(ctx, `
		INSERT INTO auth.sessions (user_id, token_hash, user_agent, expires_at)
		VALUES ($1::uuid, $2, $3, $4)
		RETURNING id::text
	`, s.UserID, s.TokenHash, s.UserAgent, s.ExpiresAt).Scan(&s.ID)
}

func (p *PostgresStore) GetSessionByHash(ctx context.Context, tokenHash string) (*Session, *User, error) {
	var s Session
	var u User
	err := p.pool.QueryRow(ctx, `
		SELECT s.id::text, s.user_id::text, s.token_hash, s.user_agent, s.created_at, s.last_seen_at, s.expires_at,
		       u.id::text, COALESCE(u.google_sub,''), u.email, u.display_name, u.avatar_url, u.role, u.active, u.created_at, u.updated_at
		FROM auth.sessions s
		JOIN auth.users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now() AND u.active = TRUE
	`, tokenHash).Scan(
		&s.ID, &s.UserID, &s.TokenHash, &s.UserAgent, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt,
		&u.ID, &u.GoogleSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Active, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	return &s, &u, nil
}

func (p *PostgresStore) TouchSession(ctx context.Context, sessionID string, newExpiry time.Time) error {
	_, err := p.pool.Exec(ctx, `UPDATE auth.sessions SET last_seen_at = now(), expires_at = $2 WHERE id = $1::uuid`, sessionID, newExpiry)
	return err
}

func (p *PostgresStore) RevokeSession(ctx context.Context, tokenHash string) error {
	_, err := p.pool.Exec(ctx, `UPDATE auth.sessions SET revoked_at = now() WHERE token_hash = $1 AND revoked_at IS NULL`, tokenHash)
	return err
}

func (p *PostgresStore) RevokeAllUserSessions(ctx context.Context, userID string) error {
	_, err := p.pool.Exec(ctx, `UPDATE auth.sessions SET revoked_at = now() WHERE user_id = $1::uuid AND revoked_at IS NULL`, userID)
	return err
}

func (p *PostgresStore) PutOIDCTransaction(ctx context.Context, tx *OIDCTransaction) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO auth.oidc_transactions (state_hash, nonce_hash, code_verifier, next_path, expires_at)
		VALUES ($1, $2, $3, $4, $5)
	`, tx.StateHash, tx.NonceHash, tx.CodeVerifier, tx.NextPath, tx.ExpiresAt)
	return err
}

func (p *PostgresStore) ConsumeOIDCTransaction(ctx context.Context, stateHash string) (*OIDCTransaction, error) {
	var tx OIDCTransaction
	err := p.pool.QueryRow(ctx, `
		DELETE FROM auth.oidc_transactions
		WHERE state_hash = $1
		RETURNING state_hash, nonce_hash, code_verifier, next_path, expires_at
	`, stateHash).Scan(&tx.StateHash, &tx.NonceHash, &tx.CodeVerifier, &tx.NextPath, &tx.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if time.Now().After(tx.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	return &tx, nil
}

func (p *PostgresStore) RecordAudit(ctx context.Context, eventType, userID, clientID string, detail map[string]any) error {
	b, _ := json.Marshal(detail)
	if len(b) == 0 {
		b = []byte("{}")
	}
	var uidPtr *string
	if userID != "" {
		uidPtr = &userID
	}
	_, err := p.pool.Exec(ctx, `
		INSERT INTO auth.audit_log (event_type, user_id, client_id, detail)
		VALUES ($1, $2::uuid, $3, $4::jsonb)
	`, eventType, uidPtr, clientID, string(b))
	return err
}
