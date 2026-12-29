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
// WebAuthn passkeys/challenges, OTP challenges, TOTP factors, and audit events in schema auth.
type PostgresStore struct {
	pool                  *pgxpool.Pool
	hasProfileColOnce     atomic.Bool
	hasAvatarColsOnce     atomic.Bool
	hasPasswordColsOnce   atomic.Bool
	hasWebAuthnTablesOnce atomic.Bool
	hasOTPTableOnce       atomic.Bool
	hasTOTPTablesOnce     atomic.Bool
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

func (p *PostgresStore) supportsWebAuthnTables(ctx context.Context) bool {
	if p.hasWebAuthnTablesOnce.Load() {
		return true
	}
	var count int
	err := p.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM information_schema.tables
		WHERE table_schema = 'auth'
		  AND table_name IN ('webauthn_credentials', 'webauthn_challenges')
	`).Scan(&count)
	if err == nil && count == 2 {
		p.hasWebAuthnTablesOnce.Store(true)
		return true
	}
	return false
}

func (p *PostgresStore) supportsOTPTable(ctx context.Context) bool {
	if p.hasOTPTableOnce.Load() {
		return true
	}
	var exists bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM information_schema.tables
			WHERE table_schema = 'auth'
			  AND table_name = 'otp_challenges'
		)
	`).Scan(&exists)
	if err == nil && exists {
		p.hasOTPTableOnce.Store(true)
		return true
	}
	return false
}

func (p *PostgresStore) supportsTOTPTables(ctx context.Context) bool {
	if p.hasTOTPTablesOnce.Load() {
		return true
	}
	var count int
	err := p.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM information_schema.tables
		WHERE table_schema = 'auth'
		  AND table_name IN ('totp_factors', 'totp_recovery_codes')
	`).Scan(&count)
	if err == nil && count == 2 {
		p.hasTOTPTablesOnce.Store(true)
		return true
	}
	return false
}

func isValidUUID(raw string) bool {
	if len(raw) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := raw[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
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

func (p *PostgresStore) PutWebAuthnChallenge(ctx context.Context, ch *WebAuthnChallenge) (*WebAuthnChallenge, error) {
	if !p.supportsWebAuthnTables(ctx) {
		return nil, ErrPasskeyUnavailable
	}
	var uidPtr *string
	if strings.TrimSpace(ch.UserID) != "" {
		uid := strings.TrimSpace(ch.UserID)
		uidPtr = &uid
	}
	out := &WebAuthnChallenge{
		Challenge:   ch.Challenge,
		Purpose:     ch.Purpose,
		UserID:      ch.UserID,
		SessionData: append([]byte(nil), ch.SessionData...),
		ExpiresAt:   ch.ExpiresAt,
	}
	err := p.pool.QueryRow(ctx, `
		INSERT INTO auth.webauthn_challenges (challenge, purpose, user_id, session_data, expires_at)
		VALUES ($1, $2, $3::uuid, $4::jsonb, $5)
		RETURNING id::text
	`, ch.Challenge, ch.Purpose, uidPtr, string(ch.SessionData), ch.ExpiresAt).Scan(&out.ID)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (p *PostgresStore) ConsumeWebAuthnChallenge(ctx context.Context, id, purpose string) (*WebAuthnChallenge, error) {
	if !p.supportsWebAuthnTables(ctx) {
		return nil, ErrPasskeyUnavailable
	}
	if !isValidUUID(id) {
		return nil, ErrInvalidToken
	}
	var out WebAuthnChallenge
	err := p.pool.QueryRow(ctx, `
		UPDATE auth.webauthn_challenges
		SET consumed_at = now()
		WHERE id = $1::uuid
		  AND purpose = $2
		  AND consumed_at IS NULL
		  AND expires_at > now()
		RETURNING id::text, challenge, purpose, COALESCE(user_id::text, ''), session_data, expires_at, consumed_at
	`, id, purpose).Scan(
		&out.ID, &out.Challenge, &out.Purpose, &out.UserID, &out.SessionData, &out.ExpiresAt, &out.ConsumedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (p *PostgresStore) CreateWebAuthnCredential(ctx context.Context, cred *WebAuthnCredential) (*WebAuthnCredential, error) {
	if !p.supportsWebAuthnTables(ctx) {
		return nil, ErrPasskeyUnavailable
	}
	transports := cred.Transports
	if transports == nil {
		transports = []string{}
	}
	aaguid := cred.AAGUID
	if aaguid == nil {
		aaguid = []byte{}
	}
	attType := cred.AttestationType
	if attType == "" {
		attType = "none"
	}
	var out WebAuthnCredential
	var signCount int64
	err := p.pool.QueryRow(ctx, `
		INSERT INTO auth.webauthn_credentials (
			user_id, credential_id, public_key, attestation_type, aaguid,
			sign_count, transports, backup_eligible, backup_state, label
		)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id::text, user_id::text, credential_id, public_key, attestation_type, aaguid,
		          sign_count, transports, backup_eligible, backup_state, label, created_at, last_used_at
	`, cred.UserID, cred.CredentialID, cred.PublicKey, attType, aaguid,
		int64(cred.SignCount), transports, cred.BackupEligible, cred.BackupState, cred.Label,
	).Scan(
		&out.ID, &out.UserID, &out.CredentialID, &out.PublicKey, &out.AttestationType, &out.AAGUID,
		&signCount, &out.Transports, &out.BackupEligible, &out.BackupState, &out.Label, &out.CreatedAt, &out.LastUsedAt,
	)
	if err != nil {
		return nil, err
	}
	if signCount >= 0 {
		out.SignCount = uint32(signCount)
	}
	if out.Transports == nil {
		out.Transports = []string{}
	}
	return &out, nil
}

func (p *PostgresStore) ListWebAuthnCredentialsByUser(ctx context.Context, userID string) ([]WebAuthnCredential, error) {
	if !p.supportsWebAuthnTables(ctx) {
		return []WebAuthnCredential{}, nil
	}
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, user_id::text, credential_id, public_key, attestation_type, aaguid,
		       sign_count, transports, backup_eligible, backup_state, label, created_at, last_used_at
		FROM auth.webauthn_credentials
		WHERE user_id = $1::uuid
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]WebAuthnCredential, 0)
	for rows.Next() {
		var c WebAuthnCredential
		var signCount int64
		if err := rows.Scan(
			&c.ID, &c.UserID, &c.CredentialID, &c.PublicKey, &c.AttestationType, &c.AAGUID,
			&signCount, &c.Transports, &c.BackupEligible, &c.BackupState, &c.Label, &c.CreatedAt, &c.LastUsedAt,
		); err != nil {
			return nil, err
		}
		if signCount >= 0 {
			c.SignCount = uint32(signCount)
		}
		if c.Transports == nil {
			c.Transports = []string{}
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *PostgresStore) GetWebAuthnCredentialByCredentialID(ctx context.Context, credentialID []byte) (*WebAuthnCredential, error) {
	if !p.supportsWebAuthnTables(ctx) {
		return nil, ErrNotFound
	}
	var c WebAuthnCredential
	var signCount int64
	err := p.pool.QueryRow(ctx, `
		SELECT id::text, user_id::text, credential_id, public_key, attestation_type, aaguid,
		       sign_count, transports, backup_eligible, backup_state, label, created_at, last_used_at
		FROM auth.webauthn_credentials
		WHERE credential_id = $1
	`, credentialID).Scan(
		&c.ID, &c.UserID, &c.CredentialID, &c.PublicKey, &c.AttestationType, &c.AAGUID,
		&signCount, &c.Transports, &c.BackupEligible, &c.BackupState, &c.Label, &c.CreatedAt, &c.LastUsedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if signCount >= 0 {
		c.SignCount = uint32(signCount)
	}
	if c.Transports == nil {
		c.Transports = []string{}
	}
	return &c, nil
}

func (p *PostgresStore) UpdateWebAuthnCredentialUsage(ctx context.Context, id string, signCount uint32, backupState bool, lastUsedAt time.Time) error {
	if !p.supportsWebAuthnTables(ctx) {
		return ErrPasskeyUnavailable
	}
	if !isValidUUID(id) {
		return ErrNotFound
	}
	tag, err := p.pool.Exec(ctx, `
		UPDATE auth.webauthn_credentials
		SET sign_count = $2, backup_state = $3, last_used_at = $4
		WHERE id = $1::uuid
	`, id, int64(signCount), backupState, lastUsedAt.UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) DeleteWebAuthnCredential(ctx context.Context, userID, id string) error {
	if !p.supportsWebAuthnTables(ctx) {
		return ErrNotFound
	}
	if !isValidUUID(id) || !isValidUUID(userID) {
		return ErrNotFound
	}
	tag, err := p.pool.Exec(ctx, `
		DELETE FROM auth.webauthn_credentials
		WHERE id = $1::uuid AND user_id = $2::uuid
	`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) PutOTPChallenge(ctx context.Context, ch *OTPChallenge) (*OTPChallenge, error) {
	if !p.supportsOTPTable(ctx) {
		return nil, ErrAuthMigrationRequired
	}
	var uidPtr *string
	if strings.TrimSpace(ch.UserID) != "" && isValidUUID(strings.TrimSpace(ch.UserID)) {
		uid := strings.TrimSpace(ch.UserID)
		uidPtr = &uid
	}
	out := &OTPChallenge{
		Channel:       ch.Channel,
		Target:        strings.ToLower(strings.TrimSpace(ch.Target)),
		UserID:        ch.UserID,
		CodeHash:      ch.CodeHash,
		LinkTokenHash: ch.LinkTokenHash,
		ExpiresAt:     ch.ExpiresAt,
	}
	err := p.pool.QueryRow(ctx, `
		INSERT INTO auth.otp_challenges (channel, target, user_id, code_hash, link_token_hash, expires_at)
		VALUES ($1, $2, $3::uuid, $4, $5, $6)
		RETURNING id::text, created_at
	`, out.Channel, out.Target, uidPtr, out.CodeHash, out.LinkTokenHash, out.ExpiresAt).Scan(&out.ID, &out.CreatedAt)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (p *PostgresStore) ConsumeOTPByLinkToken(ctx context.Context, channels []string, linkTokenHash string, maxAttempts int) (*OTPChallenge, error) {
	if !p.supportsOTPTable(ctx) {
		return nil, ErrAuthMigrationRequired
	}
	if linkTokenHash == "" {
		return nil, ErrInvalidToken
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var ch OTPChallenge
	err = tx.QueryRow(ctx, `
		SELECT id::text, channel, target, COALESCE(user_id::text, ''), code_hash, link_token_hash, expires_at, attempts, consumed_at, created_at
		FROM auth.otp_challenges
		WHERE link_token_hash = $1 AND channel = ANY($2::text[])
		FOR UPDATE
	`, linkTokenHash, channels).Scan(
		&ch.ID, &ch.Channel, &ch.Target, &ch.UserID, &ch.CodeHash, &ch.LinkTokenHash,
		&ch.ExpiresAt, &ch.Attempts, &ch.ConsumedAt, &ch.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	if ch.ConsumedAt != nil || time.Now().After(ch.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	if maxAttempts > 0 && ch.Attempts >= maxAttempts {
		return nil, ErrTokenLocked
	}
	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE auth.otp_challenges SET consumed_at = $2 WHERE id = $1::uuid`, ch.ID, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	ch.ConsumedAt = &now
	return &ch, nil
}

func (p *PostgresStore) ConsumeOTPByCode(ctx context.Context, channels []string, target, codeHash string, maxAttempts int) (*OTPChallenge, error) {
	if !p.supportsOTPTable(ctx) {
		return nil, ErrAuthMigrationRequired
	}
	normTarget := strings.ToLower(strings.TrimSpace(target))
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var ch OTPChallenge
	err = tx.QueryRow(ctx, `
		SELECT id::text, channel, target, COALESCE(user_id::text, ''), code_hash, link_token_hash, expires_at, attempts, consumed_at, created_at
		FROM auth.otp_challenges
		WHERE channel = ANY($1::text[]) AND lower(target) = $2 AND consumed_at IS NULL AND expires_at > now()
		ORDER BY created_at DESC
		LIMIT 1
		FOR UPDATE
	`, channels, normTarget).Scan(
		&ch.ID, &ch.Channel, &ch.Target, &ch.UserID, &ch.CodeHash, &ch.LinkTokenHash,
		&ch.ExpiresAt, &ch.Attempts, &ch.ConsumedAt, &ch.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	if maxAttempts > 0 && ch.Attempts >= maxAttempts {
		return nil, ErrTokenLocked
	}
	if ch.CodeHash != codeHash {
		ch.Attempts++
		if _, uerr := tx.Exec(ctx, `UPDATE auth.otp_challenges SET attempts = $2 WHERE id = $1::uuid`, ch.ID, ch.Attempts); uerr != nil {
			return nil, uerr
		}
		if cerr := tx.Commit(ctx); cerr != nil {
			return nil, cerr
		}
		if maxAttempts > 0 && ch.Attempts >= maxAttempts {
			return nil, ErrTokenLocked
		}
		return nil, ErrInvalidToken
	}
	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE auth.otp_challenges SET consumed_at = $2 WHERE id = $1::uuid`, ch.ID, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	ch.ConsumedAt = &now
	return &ch, nil
}

func (p *PostgresStore) GetUserByPhone(ctx context.Context, normalizedPhone string) (*User, error) {
	if !p.supportsProfileColumn(ctx) {
		return nil, ErrNotFound
	}
	want := normalizePhoneE164(normalizedPhone)
	if want == "" {
		return nil, ErrNotFound
	}
	wantDigits := strings.TrimPrefix(want, "+")
	shortUS := wantDigits
	if len(wantDigits) == 11 && strings.HasPrefix(wantDigits, "1") {
		shortUS = wantDigits[1:]
	}

	caps := p.userCaps(ctx)
	q := `
		SELECT ` + userSelectExpr("", caps) + `
		FROM auth.users
		WHERE COALESCE(profile->>'phone', '') <> ''
		  AND regexp_replace(profile->>'phone', '[^0-9]', '', 'g') IN ($1, $2)
		LIMIT 5
	`
	rows, err := p.pool.Query(ctx, q, wantDigits, shortUS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var u User
		var profRaw []byte
		if err := rows.Scan(userScanTargets(&u, &profRaw, caps)...); err != nil {
			return nil, err
		}
		if caps.profile {
			u.Profile = decodeProfileJSON(profRaw)
		}
		if normalizePhoneE164(u.Profile.Phone) == want {
			return &u, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return nil, ErrNotFound
}

func (p *PostgresStore) UpsertTOTPFactor(ctx context.Context, factor *TOTPFactor) error {
	if !p.supportsTOTPTables(ctx) {
		return ErrAuthMigrationRequired
	}
	_, err := p.pool.Exec(ctx, `
		INSERT INTO auth.totp_factors (user_id, secret_encrypted, enabled, verified_at, last_used_step)
		VALUES ($1::uuid, $2, $3, $4, $5)
		ON CONFLICT (user_id) DO UPDATE SET
			secret_encrypted = EXCLUDED.secret_encrypted,
			enabled = EXCLUDED.enabled,
			verified_at = EXCLUDED.verified_at,
			last_used_step = EXCLUDED.last_used_step,
			created_at = now()
	`, factor.UserID, factor.SecretEncrypted, factor.Enabled, factor.VerifiedAt, factor.LastUsedStep)
	return err
}

func (p *PostgresStore) GetTOTPFactor(ctx context.Context, userID string) (*TOTPFactor, error) {
	if !p.supportsTOTPTables(ctx) {
		return nil, ErrNotFound
	}
	if !isValidUUID(userID) {
		return nil, ErrNotFound
	}
	var f TOTPFactor
	err := p.pool.QueryRow(ctx, `
		SELECT user_id::text, secret_encrypted, enabled, created_at, verified_at, last_used_step
		FROM auth.totp_factors
		WHERE user_id = $1::uuid
	`, userID).Scan(&f.UserID, &f.SecretEncrypted, &f.Enabled, &f.CreatedAt, &f.VerifiedAt, &f.LastUsedStep)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (p *PostgresStore) EnableTOTPFactor(ctx context.Context, userID string, verifiedAt time.Time, lastUsedStep int64) error {
	if !p.supportsTOTPTables(ctx) {
		return ErrAuthMigrationRequired
	}
	tag, err := p.pool.Exec(ctx, `
		UPDATE auth.totp_factors
		SET enabled = TRUE, verified_at = $2, last_used_step = $3
		WHERE user_id = $1::uuid
	`, userID, verifiedAt.UTC(), lastUsedStep)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) AdvanceTOTPLastUsedStep(ctx context.Context, userID string, step int64) (bool, error) {
	if !p.supportsTOTPTables(ctx) {
		return false, ErrAuthMigrationRequired
	}
	tag, err := p.pool.Exec(ctx, `
		UPDATE auth.totp_factors
		SET last_used_step = $2
		WHERE user_id = $1::uuid AND enabled = TRUE AND last_used_step < $2
	`, userID, step)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (p *PostgresStore) DeleteTOTPFactor(ctx context.Context, userID string) error {
	if !p.supportsTOTPTables(ctx) {
		return nil
	}
	if !isValidUUID(userID) {
		return nil
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM auth.totp_recovery_codes WHERE user_id = $1::uuid`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM auth.totp_factors WHERE user_id = $1::uuid`, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PostgresStore) ReplaceTOTPRecoveryCodes(ctx context.Context, userID string, codeHashes []string) error {
	if !p.supportsTOTPTables(ctx) {
		return ErrAuthMigrationRequired
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM auth.totp_recovery_codes WHERE user_id = $1::uuid`, userID); err != nil {
		return err
	}
	for _, h := range codeHashes {
		if _, err := tx.Exec(ctx, `
			INSERT INTO auth.totp_recovery_codes (user_id, code_hash)
			VALUES ($1::uuid, $2)
		`, userID, h); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (p *PostgresStore) CountUnusedTOTPRecoveryCodes(ctx context.Context, userID string) (int, error) {
	if !p.supportsTOTPTables(ctx) {
		return 0, nil
	}
	if !isValidUUID(userID) {
		return 0, nil
	}
	var n int
	err := p.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM auth.totp_recovery_codes
		WHERE user_id = $1::uuid AND used_at IS NULL
	`, userID).Scan(&n)
	return n, err
}

func (p *PostgresStore) ConsumeTOTPRecoveryCode(ctx context.Context, userID, codeHash string) (bool, error) {
	if !p.supportsTOTPTables(ctx) {
		return false, ErrAuthMigrationRequired
	}
	if !isValidUUID(userID) {
		return false, nil
	}
	tag, err := p.pool.Exec(ctx, `
		UPDATE auth.totp_recovery_codes
		SET used_at = now()
		WHERE id = (
			SELECT id
			FROM auth.totp_recovery_codes
			WHERE user_id = $1::uuid AND code_hash = $2 AND used_at IS NULL
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
	`, userID, codeHash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
