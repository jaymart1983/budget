package auth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore persists users, sessions, OIDC transactions, and audit events in schema auth.
type PostgresStore struct {
	pool              *pgxpool.Pool
	hasProfileColOnce atomic.Bool
	hasAvatarColsOnce atomic.Bool
}

// NewPostgresStore creates a Postgres-backed auth store.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (p *PostgresStore) supportsProfileColumn(ctx context.Context) bool {
	if p.hasProfileColOnce.Load() {
		return true
	}
	var exists bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM information_schema.columns
			WHERE table_schema = 'auth'
			  AND table_name = 'users'
			  AND column_name = 'profile'
		)
	`).Scan(&exists)
	if err == nil && exists {
		p.hasProfileColOnce.Store(true)
		return true
	}
	return false
}

func (p *PostgresStore) supportsAvatarColumns(ctx context.Context) bool {
	if p.hasAvatarColsOnce.Load() {
		return true
	}
	var count int
	err := p.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM information_schema.columns
		WHERE table_schema = 'auth'
		  AND table_name = 'users'
		  AND column_name IN ('avatar_data', 'avatar_mime', 'avatar_updated_at')
	`).Scan(&count)
	if err == nil && count == 3 {
		p.hasAvatarColsOnce.Store(true)
		return true
	}
	return false
}

func decodeProfileJSON(raw []byte) UserProfile {
	var prof UserProfile
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &prof)
	}
	return prof
}

func encodeProfileJSON(prof UserProfile) string {
	b, err := json.Marshal(prof)
	if err != nil || len(b) == 0 {
		return "{}"
	}
	return string(b)
}

func (p *PostgresStore) GetUserByID(ctx context.Context, id string) (*User, error) {
	return p.queryUser(ctx, `WHERE id = $1::uuid`, id)
}

func (p *PostgresStore) GetUserBySub(ctx context.Context, sub string) (*User, error) {
	return p.queryUser(ctx, `WHERE google_sub = $1`, sub)
}

func (p *PostgresStore) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	return p.queryUser(ctx, `WHERE lower(email) = $1`, strings.ToLower(strings.TrimSpace(email)))
}

func (p *PostgresStore) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := p.pool.QueryRow(ctx, `SELECT COUNT(*) FROM auth.users`).Scan(&n)
	return n, err
}

// CreateUserWithBootstrapRole atomically inserts a new user inside a transaction serialized
// with pg_advisory_xact_lock so only the very first user on a fresh deployment becomes "admin"
// (unless forceAdmin is set), and all subsequent new users strictly receive defaultRole.
func (p *PostgresStore) CreateUserWithBootstrapRole(ctx context.Context, u *User, forceAdmin bool, defaultRole string) (*User, error) {
	email := strings.ToLower(strings.TrimSpace(u.Email))
	var subPtr *string
	if u.GoogleSub != "" {
		subPtr = &u.GoogleSub
	}
	hasProfile := p.supportsProfileColumn(ctx)
	hasAvatar := p.supportsAvatarColumns(ctx)
	profJSON := encodeProfileJSON(u.Profile)

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mwap_auth_first_user_bootstrap'))`); err != nil {
		return nil, err
	}

	var anyUsers bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.users)`).Scan(&anyUsers); err != nil {
		return nil, err
	}

	role := strings.ToLower(strings.TrimSpace(defaultRole))
	if role == "" {
		role = "member"
	}
	if forceAdmin || !anyUsers {
		role = "admin"
	}

	var out User
	switch {
	case hasProfile && hasAvatar:
		var profRaw []byte
		err = tx.QueryRow(ctx, `
			INSERT INTO auth.users (google_sub, email, display_name, avatar_url, avatar_data, avatar_mime, avatar_updated_at, role, active, profile)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb)
			ON CONFLICT (email) DO UPDATE SET
				google_sub = COALESCE(auth.users.google_sub, EXCLUDED.google_sub),
				display_name = CASE WHEN auth.users.display_name = '' THEN EXCLUDED.display_name ELSE auth.users.display_name END,
				avatar_url = CASE WHEN EXCLUDED.avatar_url <> '' THEN EXCLUDED.avatar_url ELSE auth.users.avatar_url END,
				role = CASE
					WHEN $11 THEN 'admin'
					WHEN auth.users.role = '' THEN EXCLUDED.role
					ELSE auth.users.role
				END,
				profile = COALESCE(auth.users.profile, '{}'::jsonb),
				updated_at = now()
			RETURNING id::text, COALESCE(google_sub,''), email, display_name, avatar_url, avatar_data, COALESCE(avatar_mime,''), avatar_updated_at, role, active, COALESCE(profile, '{}'::jsonb), created_at, updated_at
		`, subPtr, email, u.DisplayName, u.AvatarURL, u.AvatarData, u.AvatarMime, u.AvatarUpdatedAt, role, u.Active, profJSON, forceAdmin).Scan(
			&out.ID, &out.GoogleSub, &out.Email, &out.DisplayName, &out.AvatarURL,
			&out.AvatarData, &out.AvatarMime, &out.AvatarUpdatedAt,
			&out.Role, &out.Active, &profRaw, &out.CreatedAt, &out.UpdatedAt,
		)
		if err == nil {
			out.Profile = decodeProfileJSON(profRaw)
		}
	case hasProfile:
		var profRaw []byte
		err = tx.QueryRow(ctx, `
			INSERT INTO auth.users (google_sub, email, display_name, avatar_url, role, active, profile)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)
			ON CONFLICT (email) DO UPDATE SET
				google_sub = COALESCE(auth.users.google_sub, EXCLUDED.google_sub),
				display_name = CASE WHEN auth.users.display_name = '' THEN EXCLUDED.display_name ELSE auth.users.display_name END,
				avatar_url = CASE WHEN EXCLUDED.avatar_url <> '' THEN EXCLUDED.avatar_url ELSE auth.users.avatar_url END,
				role = CASE
					WHEN $8 THEN 'admin'
					WHEN auth.users.role = '' THEN EXCLUDED.role
					ELSE auth.users.role
				END,
				profile = COALESCE(auth.users.profile, '{}'::jsonb),
				updated_at = now()
			RETURNING id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, COALESCE(profile, '{}'::jsonb), created_at, updated_at
		`, subPtr, email, u.DisplayName, u.AvatarURL, role, u.Active, profJSON, forceAdmin).Scan(
			&out.ID, &out.GoogleSub, &out.Email, &out.DisplayName, &out.AvatarURL,
			&out.Role, &out.Active, &profRaw, &out.CreatedAt, &out.UpdatedAt,
		)
		if err == nil {
			out.Profile = decodeProfileJSON(profRaw)
		}
	default:
		err = tx.QueryRow(ctx, `
			INSERT INTO auth.users (google_sub, email, display_name, avatar_url, role, active)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (email) DO UPDATE SET
				google_sub = COALESCE(auth.users.google_sub, EXCLUDED.google_sub),
				display_name = CASE WHEN auth.users.display_name = '' THEN EXCLUDED.display_name ELSE auth.users.display_name END,
				avatar_url = CASE WHEN EXCLUDED.avatar_url <> '' THEN EXCLUDED.avatar_url ELSE auth.users.avatar_url END,
				role = CASE
					WHEN $7 THEN 'admin'
					WHEN auth.users.role = '' THEN EXCLUDED.role
					ELSE auth.users.role
				END,
				updated_at = now()
			RETURNING id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, created_at, updated_at
		`, subPtr, email, u.DisplayName, u.AvatarURL, role, u.Active, forceAdmin).Scan(
			&out.ID, &out.GoogleSub, &out.Email, &out.DisplayName, &out.AvatarURL,
			&out.Role, &out.Active, &out.CreatedAt, &out.UpdatedAt,
		)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &out, nil
}

func (p *PostgresStore) queryUser(ctx context.Context, whereClause string, arg any) (*User, error) {
	hasProfile := p.supportsProfileColumn(ctx)
	hasAvatar := p.supportsAvatarColumns(ctx)
	var u User
	var err error
	switch {
	case hasProfile && hasAvatar:
		var profRaw []byte
		err = p.pool.QueryRow(ctx,
			`SELECT id::text, COALESCE(google_sub,''), email, display_name, avatar_url, avatar_data, COALESCE(avatar_mime,''), avatar_updated_at, role, active, COALESCE(profile, '{}'::jsonb), created_at, updated_at FROM auth.users `+whereClause,
			arg,
		).Scan(
			&u.ID, &u.GoogleSub, &u.Email, &u.DisplayName, &u.AvatarURL,
			&u.AvatarData, &u.AvatarMime, &u.AvatarUpdatedAt,
			&u.Role, &u.Active, &profRaw, &u.CreatedAt, &u.UpdatedAt,
		)
		if err == nil {
			u.Profile = decodeProfileJSON(profRaw)
		}
	case hasProfile:
		var profRaw []byte
		err = p.pool.QueryRow(ctx,
			`SELECT id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, COALESCE(profile, '{}'::jsonb), created_at, updated_at FROM auth.users `+whereClause,
			arg,
		).Scan(
			&u.ID, &u.GoogleSub, &u.Email, &u.DisplayName, &u.AvatarURL,
			&u.Role, &u.Active, &profRaw, &u.CreatedAt, &u.UpdatedAt,
		)
		if err == nil {
			u.Profile = decodeProfileJSON(profRaw)
		}
	default:
		err = p.pool.QueryRow(ctx,
			`SELECT id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, created_at, updated_at FROM auth.users `+whereClause,
			arg,
		).Scan(
			&u.ID, &u.GoogleSub, &u.Email, &u.DisplayName, &u.AvatarURL,
			&u.Role, &u.Active, &u.CreatedAt, &u.UpdatedAt,
		)
	}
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
	hasProfile := p.supportsProfileColumn(ctx)
	hasAvatar := p.supportsAvatarColumns(ctx)
	profJSON := encodeProfileJSON(u.Profile)

	if u.ID != "" {
		if hasProfile && hasAvatar {
			var out User
			var profRaw []byte
			err := p.pool.QueryRow(ctx, `
				UPDATE auth.users
				SET google_sub = COALESCE($2, google_sub),
				    email = $3,
				    display_name = $4,
				    avatar_url = $5,
				    avatar_data = $6,
				    avatar_mime = $7,
				    avatar_updated_at = $8,
				    role = $9,
				    active = $10,
				    profile = $11::jsonb,
				    updated_at = now()
				WHERE id = $1::uuid
				RETURNING id::text, COALESCE(google_sub,''), email, display_name, avatar_url, avatar_data, COALESCE(avatar_mime,''), avatar_updated_at, role, active, COALESCE(profile, '{}'::jsonb), created_at, updated_at
			`, u.ID, subPtr, email, u.DisplayName, u.AvatarURL, u.AvatarData, u.AvatarMime, u.AvatarUpdatedAt, u.Role, u.Active, profJSON).Scan(
				&out.ID, &out.GoogleSub, &out.Email, &out.DisplayName, &out.AvatarURL,
				&out.AvatarData, &out.AvatarMime, &out.AvatarUpdatedAt,
				&out.Role, &out.Active, &profRaw, &out.CreatedAt, &out.UpdatedAt,
			)
			if err != nil {
				return nil, err
			}
			out.Profile = decodeProfileJSON(profRaw)
			return &out, nil
		}
		if hasProfile {
			var out User
			var profRaw []byte
			err := p.pool.QueryRow(ctx, `
				UPDATE auth.users
				SET google_sub = COALESCE($2, google_sub),
				    email = $3,
				    display_name = $4,
				    avatar_url = $5,
				    role = $6,
				    active = $7,
				    profile = $8::jsonb,
				    updated_at = now()
				WHERE id = $1::uuid
				RETURNING id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, COALESCE(profile, '{}'::jsonb), created_at, updated_at
			`, u.ID, subPtr, email, u.DisplayName, u.AvatarURL, u.Role, u.Active, profJSON).Scan(
				&out.ID, &out.GoogleSub, &out.Email, &out.DisplayName, &out.AvatarURL,
				&out.Role, &out.Active, &profRaw, &out.CreatedAt, &out.UpdatedAt,
			)
			if err != nil {
				return nil, err
			}
			out.Profile = decodeProfileJSON(profRaw)
			return &out, nil
		}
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

	if hasProfile && hasAvatar {
		var out User
		var profRaw []byte
		err := p.pool.QueryRow(ctx, `
			INSERT INTO auth.users (google_sub, email, display_name, avatar_url, avatar_data, avatar_mime, avatar_updated_at, role, active, profile)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb)
			ON CONFLICT (email) DO UPDATE SET
				google_sub = COALESCE(auth.users.google_sub, EXCLUDED.google_sub),
				display_name = CASE WHEN auth.users.display_name = '' THEN EXCLUDED.display_name ELSE auth.users.display_name END,
				avatar_url = EXCLUDED.avatar_url,
				role = EXCLUDED.role,
				profile = COALESCE(auth.users.profile, '{}'::jsonb),
				updated_at = now()
			RETURNING id::text, COALESCE(google_sub,''), email, display_name, avatar_url, avatar_data, COALESCE(avatar_mime,''), avatar_updated_at, role, active, COALESCE(profile, '{}'::jsonb), created_at, updated_at
		`, subPtr, email, u.DisplayName, u.AvatarURL, u.AvatarData, u.AvatarMime, u.AvatarUpdatedAt, u.Role, u.Active, profJSON).Scan(
			&out.ID, &out.GoogleSub, &out.Email, &out.DisplayName, &out.AvatarURL,
			&out.AvatarData, &out.AvatarMime, &out.AvatarUpdatedAt,
			&out.Role, &out.Active, &profRaw, &out.CreatedAt, &out.UpdatedAt,
		)
		if err != nil {
			return nil, err
		}
		out.Profile = decodeProfileJSON(profRaw)
		return &out, nil
	}

	if hasProfile {
		var out User
		var profRaw []byte
		err := p.pool.QueryRow(ctx, `
			INSERT INTO auth.users (google_sub, email, display_name, avatar_url, role, active, profile)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)
			ON CONFLICT (email) DO UPDATE SET
				google_sub = COALESCE(auth.users.google_sub, EXCLUDED.google_sub),
				display_name = CASE WHEN auth.users.display_name = '' THEN EXCLUDED.display_name ELSE auth.users.display_name END,
				avatar_url = EXCLUDED.avatar_url,
				role = EXCLUDED.role,
				profile = COALESCE(auth.users.profile, '{}'::jsonb),
				updated_at = now()
			RETURNING id::text, COALESCE(google_sub,''), email, display_name, avatar_url, role, active, COALESCE(profile, '{}'::jsonb), created_at, updated_at
		`, subPtr, email, u.DisplayName, u.AvatarURL, u.Role, u.Active, profJSON).Scan(
			&out.ID, &out.GoogleSub, &out.Email, &out.DisplayName, &out.AvatarURL,
			&out.Role, &out.Active, &profRaw, &out.CreatedAt, &out.UpdatedAt,
		)
		if err != nil {
			return nil, err
		}
		out.Profile = decodeProfileJSON(profRaw)
		return &out, nil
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
	hasProfile := p.supportsProfileColumn(ctx)
	hasAvatar := p.supportsAvatarColumns(ctx)
	var err error
	switch {
	case hasProfile && hasAvatar:
		var profRaw []byte
		err = p.pool.QueryRow(ctx, `
			SELECT s.id::text, s.user_id::text, s.token_hash, s.user_agent, s.created_at, s.last_seen_at, s.expires_at,
			       u.id::text, COALESCE(u.google_sub,''), u.email, u.display_name, u.avatar_url, u.avatar_data, COALESCE(u.avatar_mime,''), u.avatar_updated_at, u.role, u.active, COALESCE(u.profile, '{}'::jsonb), u.created_at, u.updated_at
			FROM auth.sessions s
			JOIN auth.users u ON u.id = s.user_id
			WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now() AND u.active = TRUE
		`, tokenHash).Scan(
			&s.ID, &s.UserID, &s.TokenHash, &s.UserAgent, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt,
			&u.ID, &u.GoogleSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.AvatarData, &u.AvatarMime, &u.AvatarUpdatedAt, &u.Role, &u.Active, &profRaw, &u.CreatedAt, &u.UpdatedAt,
		)
		if err == nil {
			u.Profile = decodeProfileJSON(profRaw)
		}
	case hasProfile:
		var profRaw []byte
		err = p.pool.QueryRow(ctx, `
			SELECT s.id::text, s.user_id::text, s.token_hash, s.user_agent, s.created_at, s.last_seen_at, s.expires_at,
			       u.id::text, COALESCE(u.google_sub,''), u.email, u.display_name, u.avatar_url, u.role, u.active, COALESCE(u.profile, '{}'::jsonb), u.created_at, u.updated_at
			FROM auth.sessions s
			JOIN auth.users u ON u.id = s.user_id
			WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now() AND u.active = TRUE
		`, tokenHash).Scan(
			&s.ID, &s.UserID, &s.TokenHash, &s.UserAgent, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt,
			&u.ID, &u.GoogleSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Active, &profRaw, &u.CreatedAt, &u.UpdatedAt,
		)
		if err == nil {
			u.Profile = decodeProfileJSON(profRaw)
		}
	default:
		err = p.pool.QueryRow(ctx, `
			SELECT s.id::text, s.user_id::text, s.token_hash, s.user_agent, s.created_at, s.last_seen_at, s.expires_at,
			       u.id::text, COALESCE(u.google_sub,''), u.email, u.display_name, u.avatar_url, u.role, u.active, u.created_at, u.updated_at
			FROM auth.sessions s
			JOIN auth.users u ON u.id = s.user_id
			WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now() AND u.active = TRUE
		`, tokenHash).Scan(
			&s.ID, &s.UserID, &s.TokenHash, &s.UserAgent, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt,
			&u.ID, &u.GoogleSub, &u.Email, &u.DisplayName, &u.AvatarURL, &u.Role, &u.Active, &u.CreatedAt, &u.UpdatedAt,
		)
	}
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
