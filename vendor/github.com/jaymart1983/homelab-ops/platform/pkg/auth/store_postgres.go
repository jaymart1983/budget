package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore persists users, sessions, OIDC transactions, email verification tokens,
// and audit events in schema auth.
type PostgresStore struct {
	pool                *pgxpool.Pool
	hasProfileColOnce   atomic.Bool
	hasAvatarColsOnce   atomic.Bool
	hasPasswordColsOnce atomic.Bool
}

type userSchemaCaps struct {
	profile  bool
	avatar   bool
	password bool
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

func (p *PostgresStore) supportsPasswordColumns(ctx context.Context) bool {
	if p.hasPasswordColsOnce.Load() {
		return true
	}
	var count int
	err := p.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM information_schema.columns
		WHERE table_schema = 'auth'
		  AND table_name = 'users'
		  AND column_name IN ('password_hash', 'email_verified_at')
	`).Scan(&count)
	if err == nil && count == 2 {
		p.hasPasswordColsOnce.Store(true)
		return true
	}
	return false
}

func (p *PostgresStore) userCaps(ctx context.Context) userSchemaCaps {
	return userSchemaCaps{
		profile:  p.supportsProfileColumn(ctx),
		avatar:   p.supportsAvatarColumns(ctx),
		password: p.supportsPasswordColumns(ctx),
	}
}

func userSelectExpr(prefix string, caps userSchemaCaps) string {
	col := func(name string) string {
		if prefix == "" {
			return name
		}
		return prefix + "." + name
	}
	cols := []string{
		col("id") + "::text",
		"COALESCE(" + col("google_sub") + ",'')",
		col("email"),
		col("display_name"),
		col("avatar_url"),
	}
	if caps.avatar {
		cols = append(cols,
			col("avatar_data"),
			"COALESCE("+col("avatar_mime")+",'')",
			col("avatar_updated_at"),
		)
	}
	if caps.password {
		cols = append(cols,
			"COALESCE("+col("password_hash")+",'')",
			col("email_verified_at"),
		)
	}
	cols = append(cols, col("role"), col("active"))
	if caps.profile {
		cols = append(cols, "COALESCE("+col("profile")+", '{}'::jsonb)")
	}
	cols = append(cols, col("created_at"), col("updated_at"))
	return strings.Join(cols, ", ")
}

func userScanTargets(u *User, profRaw *[]byte, caps userSchemaCaps) []any {
	targets := []any{&u.ID, &u.GoogleSub, &u.Email, &u.DisplayName, &u.AvatarURL}
	if caps.avatar {
		targets = append(targets, &u.AvatarData, &u.AvatarMime, &u.AvatarUpdatedAt)
	}
	if caps.password {
		targets = append(targets, &u.PasswordHash, &u.EmailVerifiedAt)
	}
	targets = append(targets, &u.Role, &u.Active)
	if caps.profile {
		targets = append(targets, profRaw)
	}
	targets = append(targets, &u.CreatedAt, &u.UpdatedAt)
	return targets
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

func (p *PostgresStore) queryUser(ctx context.Context, whereClause string, arg any) (*User, error) {
	caps := p.userCaps(ctx)
	var u User
	var profRaw []byte
	q := `SELECT ` + userSelectExpr("", caps) + ` FROM auth.users ` + whereClause
	err := p.pool.QueryRow(ctx, q, arg).Scan(userScanTargets(&u, &profRaw, caps)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if caps.profile {
		u.Profile = decodeProfileJSON(profRaw)
	}
	return &u, nil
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
	caps := p.userCaps(ctx)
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

	cols := []string{"google_sub", "email", "display_name", "avatar_url", "role", "active"}
	args := []any{subPtr, email, u.DisplayName, u.AvatarURL, role, u.Active}
	valExprs := []string{"$1", "$2", "$3", "$4", "$5", "$6"}

	if caps.avatar {
		cols = append(cols, "avatar_data", "avatar_mime", "avatar_updated_at")
		args = append(args, u.AvatarData, u.AvatarMime, u.AvatarUpdatedAt)
		valExprs = append(valExprs, fmt.Sprintf("$%d", len(args)-2), fmt.Sprintf("$%d", len(args)-1), fmt.Sprintf("$%d", len(args)))
	}
	if caps.password {
		cols = append(cols, "password_hash", "email_verified_at")
		args = append(args, u.PasswordHash, u.EmailVerifiedAt)
		valExprs = append(valExprs, fmt.Sprintf("$%d", len(args)-1), fmt.Sprintf("$%d", len(args)))
	}
	if caps.profile {
		cols = append(cols, "profile")
		args = append(args, profJSON)
		valExprs = append(valExprs, fmt.Sprintf("$%d::jsonb", len(args)))
	}

	args = append(args, forceAdmin)
	forceAdminIdx := len(args)

	conflictSets := []string{
		"google_sub = COALESCE(auth.users.google_sub, EXCLUDED.google_sub)",
		"display_name = CASE WHEN auth.users.display_name = '' THEN EXCLUDED.display_name ELSE auth.users.display_name END",
		"avatar_url = CASE WHEN EXCLUDED.avatar_url <> '' THEN EXCLUDED.avatar_url ELSE auth.users.avatar_url END",
		fmt.Sprintf("role = CASE WHEN $%d THEN 'admin' WHEN auth.users.role = '' THEN EXCLUDED.role ELSE auth.users.role END", forceAdminIdx),
		"updated_at = now()",
	}
	if caps.password {
		conflictSets = append(conflictSets,
			"password_hash = CASE WHEN EXCLUDED.password_hash <> '' THEN EXCLUDED.password_hash ELSE auth.users.password_hash END",
			"email_verified_at = COALESCE(EXCLUDED.email_verified_at, auth.users.email_verified_at)",
		)
	}
	if caps.profile {
		conflictSets = append(conflictSets, "profile = COALESCE(auth.users.profile, '{}'::jsonb)")
	}

	q := fmt.Sprintf(
		`INSERT INTO auth.users (%s) VALUES (%s) ON CONFLICT (email) DO UPDATE SET %s RETURNING %s`,
		strings.Join(cols, ", "),
		strings.Join(valExprs, ", "),
		strings.Join(conflictSets, ", "),
		userSelectExpr("", caps),
	)

	var out User
	var profRaw []byte
	if err := tx.QueryRow(ctx, q, args...).Scan(userScanTargets(&out, &profRaw, caps)...); err != nil {
		return nil, err
	}
	if caps.profile {
		out.Profile = decodeProfileJSON(profRaw)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &out, nil
}

func (p *PostgresStore) UpsertUser(ctx context.Context, u *User) (*User, error) {
	email := strings.ToLower(strings.TrimSpace(u.Email))
	var subPtr *string
	if u.GoogleSub != "" {
		subPtr = &u.GoogleSub
	}
	caps := p.userCaps(ctx)
	profJSON := encodeProfileJSON(u.Profile)

	var out User
	var profRaw []byte

	if u.ID != "" {
		args := []any{u.ID, subPtr, email, u.DisplayName, u.AvatarURL, u.Role, u.Active}
		sets := []string{
			"google_sub = COALESCE($2, google_sub)",
			"email = $3",
			"display_name = $4",
			"avatar_url = $5",
			"role = $6",
			"active = $7",
			"updated_at = now()",
		}
		if caps.avatar {
			args = append(args, u.AvatarData, u.AvatarMime, u.AvatarUpdatedAt)
			sets = append(sets,
				fmt.Sprintf("avatar_data = $%d", len(args)-2),
				fmt.Sprintf("avatar_mime = $%d", len(args)-1),
				fmt.Sprintf("avatar_updated_at = $%d", len(args)),
			)
		}
		if caps.password {
			args = append(args, u.PasswordHash, u.EmailVerifiedAt)
			sets = append(sets,
				fmt.Sprintf("password_hash = $%d", len(args)-1),
				fmt.Sprintf("email_verified_at = $%d", len(args)),
			)
		}
		if caps.profile {
			args = append(args, profJSON)
			sets = append(sets, fmt.Sprintf("profile = $%d::jsonb", len(args)))
		}

		q := fmt.Sprintf(
			`UPDATE auth.users SET %s WHERE id = $1::uuid RETURNING %s`,
			strings.Join(sets, ", "),
			userSelectExpr("", caps),
		)
		if err := p.pool.QueryRow(ctx, q, args...).Scan(userScanTargets(&out, &profRaw, caps)...); err != nil {
			return nil, err
		}
		if caps.profile {
			out.Profile = decodeProfileJSON(profRaw)
		}
		return &out, nil
	}

	cols := []string{"google_sub", "email", "display_name", "avatar_url", "role", "active"}
	args := []any{subPtr, email, u.DisplayName, u.AvatarURL, u.Role, u.Active}
	valExprs := []string{"$1", "$2", "$3", "$4", "$5", "$6"}

	if caps.avatar {
		cols = append(cols, "avatar_data", "avatar_mime", "avatar_updated_at")
		args = append(args, u.AvatarData, u.AvatarMime, u.AvatarUpdatedAt)
		valExprs = append(valExprs, fmt.Sprintf("$%d", len(args)-2), fmt.Sprintf("$%d", len(args)-1), fmt.Sprintf("$%d", len(args)))
	}
	if caps.password {
		cols = append(cols, "password_hash", "email_verified_at")
		args = append(args, u.PasswordHash, u.EmailVerifiedAt)
		valExprs = append(valExprs, fmt.Sprintf("$%d", len(args)-1), fmt.Sprintf("$%d", len(args)))
	}
	if caps.profile {
		cols = append(cols, "profile")
		args = append(args, profJSON)
		valExprs = append(valExprs, fmt.Sprintf("$%d::jsonb", len(args)))
	}

	conflictSets := []string{
		"google_sub = COALESCE(auth.users.google_sub, EXCLUDED.google_sub)",
		"display_name = CASE WHEN auth.users.display_name = '' THEN EXCLUDED.display_name ELSE auth.users.display_name END",
		"avatar_url = CASE WHEN EXCLUDED.avatar_url <> '' THEN EXCLUDED.avatar_url ELSE auth.users.avatar_url END",
		"role = EXCLUDED.role",
		"updated_at = now()",
	}
	if caps.password {
		conflictSets = append(conflictSets,
			"password_hash = CASE WHEN EXCLUDED.password_hash <> '' THEN EXCLUDED.password_hash ELSE auth.users.password_hash END",
			"email_verified_at = COALESCE(EXCLUDED.email_verified_at, auth.users.email_verified_at)",
		)
	}
	if caps.profile {
		conflictSets = append(conflictSets, "profile = COALESCE(auth.users.profile, '{}'::jsonb)")
	}

	q := fmt.Sprintf(
		`INSERT INTO auth.users (%s) VALUES (%s) ON CONFLICT (email) DO UPDATE SET %s RETURNING %s`,
		strings.Join(cols, ", "),
		strings.Join(valExprs, ", "),
		strings.Join(conflictSets, ", "),
		userSelectExpr("", caps),
	)
	if err := p.pool.QueryRow(ctx, q, args...).Scan(userScanTargets(&out, &profRaw, caps)...); err != nil {
		return nil, err
	}
	if caps.profile {
		out.Profile = decodeProfileJSON(profRaw)
	}
	return &out, nil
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
	var profRaw []byte
	caps := p.userCaps(ctx)

	q := `
		SELECT s.id::text, s.user_id::text, s.token_hash, s.user_agent, s.created_at, s.last_seen_at, s.expires_at,
		       ` + userSelectExpr("u", caps) + `
		FROM auth.sessions s
		JOIN auth.users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now() AND u.active = TRUE
	`
	targets := append([]any{
		&s.ID, &s.UserID, &s.TokenHash, &s.UserAgent, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt,
	}, userScanTargets(&u, &profRaw, caps)...)

	err := p.pool.QueryRow(ctx, q, tokenHash).Scan(targets...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if caps.profile {
		u.Profile = decodeProfileJSON(profRaw)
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

func (p *PostgresStore) PutEmailVerificationToken(ctx context.Context, tok *EmailVerificationToken) error {
	email := strings.ToLower(strings.TrimSpace(tok.Email))
	_, err := p.pool.Exec(ctx, `
		INSERT INTO auth.email_verification_tokens (token_hash, code_hash, email, display_name, purpose, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, tok.TokenHash, tok.CodeHash, email, tok.DisplayName, tok.Purpose, tok.ExpiresAt)
	return err
}

func (p *PostgresStore) ConsumeEmailVerificationByToken(ctx context.Context, tokenHash, purpose string, maxAttempts int) (*EmailVerificationToken, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var tok EmailVerificationToken
	err = tx.QueryRow(ctx, `
		SELECT token_hash, code_hash, email, display_name, purpose, expires_at, consumed_at, attempts, created_at
		FROM auth.email_verification_tokens
		WHERE token_hash = $1 AND purpose = $2
		FOR UPDATE
	`, tokenHash, purpose).Scan(
		&tok.TokenHash, &tok.CodeHash, &tok.Email, &tok.DisplayName, &tok.Purpose,
		&tok.ExpiresAt, &tok.ConsumedAt, &tok.Attempts, &tok.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	if tok.ConsumedAt != nil || time.Now().After(tok.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	if maxAttempts > 0 && tok.Attempts >= maxAttempts {
		return nil, ErrTokenLocked
	}
	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE auth.email_verification_tokens SET consumed_at = $2 WHERE token_hash = $1`, tok.TokenHash, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	tok.ConsumedAt = &now
	return &tok, nil
}

func (p *PostgresStore) ConsumeEmailVerificationByCode(ctx context.Context, email, codeHash, purpose string, maxAttempts int) (*EmailVerificationToken, error) {
	targetEmail := strings.ToLower(strings.TrimSpace(email))
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var tok EmailVerificationToken
	err = tx.QueryRow(ctx, `
		SELECT token_hash, code_hash, email, display_name, purpose, expires_at, consumed_at, attempts, created_at
		FROM auth.email_verification_tokens
		WHERE lower(email) = $1 AND purpose = $2 AND consumed_at IS NULL AND expires_at > now()
		ORDER BY created_at DESC
		LIMIT 1
		FOR UPDATE
	`, targetEmail, purpose).Scan(
		&tok.TokenHash, &tok.CodeHash, &tok.Email, &tok.DisplayName, &tok.Purpose,
		&tok.ExpiresAt, &tok.ConsumedAt, &tok.Attempts, &tok.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	if maxAttempts > 0 && tok.Attempts >= maxAttempts {
		return nil, ErrTokenLocked
	}
	if tok.CodeHash != codeHash {
		tok.Attempts++
		if _, uerr := tx.Exec(ctx, `UPDATE auth.email_verification_tokens SET attempts = $2 WHERE token_hash = $1`, tok.TokenHash, tok.Attempts); uerr != nil {
			return nil, uerr
		}
		if cerr := tx.Commit(ctx); cerr != nil {
			return nil, cerr
		}
		if maxAttempts > 0 && tok.Attempts >= maxAttempts {
			return nil, ErrTokenLocked
		}
		return nil, ErrInvalidToken
	}

	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE auth.email_verification_tokens SET consumed_at = $2 WHERE token_hash = $1`, tok.TokenHash, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	tok.ConsumedAt = &now
	return &tok, nil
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
