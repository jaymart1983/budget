package mcp

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore persists OAuth 2.1 clients, codes, tokens, and PATs in schema auth.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore creates a Postgres-backed MCP OAuth store.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (p *PostgresStore) CreateClient(ctx context.Context, c *OAuthClient) error {
	var approvedBy *string
	if c.ApprovedByUserID != "" {
		approvedBy = &c.ApprovedByUserID
	}
	_, err := p.pool.Exec(ctx, `
		INSERT INTO auth.oauth_clients
			(client_id, client_name, client_secret_hash, redirect_uris, token_endpoint_auth_method, registration_mode, status, approved_by_user_id, approved_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8::uuid,$9,$10)
		ON CONFLICT (client_id) DO NOTHING
	`, c.ClientID, c.ClientName, c.ClientSecretHash, c.RedirectURIs, c.TokenEndpointAuthMethod, c.RegistrationMode, c.Status, approvedBy, c.ApprovedAt, c.ExpiresAt)
	return err
}

func (p *PostgresStore) GetClient(ctx context.Context, clientID string) (*OAuthClient, error) {
	var c OAuthClient
	err := p.pool.QueryRow(ctx, `
		SELECT client_id, client_name, client_secret_hash, redirect_uris, token_endpoint_auth_method,
		       registration_mode, status, COALESCE(approved_by_user_id::text,''), approved_at, last_used_at, expires_at, created_at
		FROM auth.oauth_clients
		WHERE client_id = $1
		  AND NOT (status = 'pending' AND expires_at IS NOT NULL AND expires_at <= now())
	`, clientID).Scan(
		&c.ClientID, &c.ClientName, &c.ClientSecretHash, &c.RedirectURIs, &c.TokenEndpointAuthMethod,
		&c.RegistrationMode, &c.Status, &c.ApprovedByUserID, &c.ApprovedAt, &c.LastUsedAt, &c.ExpiresAt, &c.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &c, err
}

func (p *PostgresStore) ActivateClient(ctx context.Context, clientID, userID string) error {
	ct, err := p.pool.Exec(ctx, `
		UPDATE auth.oauth_clients
		SET status = 'active', approved_by_user_id = $2::uuid, approved_at = now(), expires_at = NULL
		WHERE client_id = $1 AND status IN ('pending','active')
	`, clientID, userID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) ListActiveClients(ctx context.Context) ([]*OAuthClient, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT client_id, client_name, redirect_uris, token_endpoint_auth_method,
		       registration_mode, status, COALESCE(approved_by_user_id::text,''), approved_at, last_used_at, created_at
		FROM auth.oauth_clients
		WHERE status = 'active'
		ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*OAuthClient
	for rows.Next() {
		var c OAuthClient
		if err := rows.Scan(&c.ClientID, &c.ClientName, &c.RedirectURIs, &c.TokenEndpointAuthMethod,
			&c.RegistrationMode, &c.Status, &c.ApprovedByUserID, &c.ApprovedAt, &c.LastUsedAt, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

func (p *PostgresStore) RevokeClient(ctx context.Context, clientID string) error {
	if _, err := p.pool.Exec(ctx, `UPDATE auth.oauth_clients SET status = 'revoked' WHERE client_id = $1`, clientID); err != nil {
		return err
	}
	return p.RevokeClientTokens(ctx, clientID)
}

func (p *PostgresStore) TouchClient(ctx context.Context, clientID string) error {
	_, err := p.pool.Exec(ctx, `UPDATE auth.oauth_clients SET last_used_at = now() WHERE client_id = $1`, clientID)
	return err
}

func (p *PostgresStore) PurgeExpiredPendingClients(ctx context.Context) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM auth.oauth_clients WHERE status = 'pending' AND expires_at IS NOT NULL AND expires_at <= now()`)
	return err
}

func (p *PostgresStore) PutAuthCode(ctx context.Context, c *AuthCode) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO auth.oauth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge, scopes, resource, expires_at)
		VALUES ($1,$2,$3::uuid,$4,$5,$6,$7,$8)
	`, c.CodeHash, c.ClientID, c.UserID, c.RedirectURI, c.CodeChallenge, c.Scopes, c.Resource, c.ExpiresAt)
	return err
}

func (p *PostgresStore) ConsumeAuthCode(ctx context.Context, codeHash string) (*AuthCode, error) {
	var c AuthCode
	err := p.pool.QueryRow(ctx, `
		UPDATE auth.oauth_codes
		SET consumed_at = now()
		WHERE code_hash = $1 AND consumed_at IS NULL AND expires_at > now()
		RETURNING code_hash, client_id, user_id::text, redirect_uri, code_challenge, scopes, resource, expires_at, consumed_at
	`, codeHash).Scan(&c.CodeHash, &c.ClientID, &c.UserID, &c.RedirectURI, &c.CodeChallenge, &c.Scopes, &c.Resource, &c.ExpiresAt, &c.ConsumedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &c, err
}

func (p *PostgresStore) CreateOAuthToken(ctx context.Context, t *OAuthToken) error {
	return p.pool.QueryRow(ctx, `
		INSERT INTO auth.oauth_tokens (family_id, token_type, token_hash, display_prefix, client_id, user_id, scopes, resource, expires_at)
		VALUES ($1::uuid,$2,$3,$4,$5,$6::uuid,$7,$8,$9)
		RETURNING id::text
	`, t.FamilyID, t.TokenType, t.TokenHash, t.DisplayPrefix, t.ClientID, t.UserID, t.Scopes, t.Resource, t.ExpiresAt).Scan(&t.ID)
}

func (p *PostgresStore) GetOAuthTokenByHash(ctx context.Context, tokenHash string) (*OAuthToken, error) {
	var t OAuthToken
	err := p.pool.QueryRow(ctx, `
		SELECT id::text, family_id::text, token_type, token_hash, display_prefix, client_id, user_id::text, scopes, resource, expires_at, used_at, revoked_at
		FROM auth.oauth_tokens
		WHERE token_hash = $1
	`, tokenHash).Scan(&t.ID, &t.FamilyID, &t.TokenType, &t.TokenHash, &t.DisplayPrefix, &t.ClientID, &t.UserID, &t.Scopes, &t.Resource, &t.ExpiresAt, &t.UsedAt, &t.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &t, err
}

func (p *PostgresStore) MarkRefreshTokenUsed(ctx context.Context, tokenID string) (bool, error) {
	var prev *time.Time
	err := p.pool.QueryRow(ctx, `
		WITH old AS (SELECT used_at FROM auth.oauth_tokens WHERE id = $1::uuid)
		UPDATE auth.oauth_tokens
		SET used_at = COALESCE(used_at, now())
		WHERE id = $1::uuid
		RETURNING (SELECT used_at FROM old)
	`, tokenID).Scan(&prev)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	return prev != nil, err
}

func (p *PostgresStore) RevokeTokenFamily(ctx context.Context, familyID string) error {
	_, err := p.pool.Exec(ctx, `UPDATE auth.oauth_tokens SET revoked_at = now() WHERE family_id = $1::uuid AND revoked_at IS NULL`, familyID)
	return err
}

func (p *PostgresStore) RevokeTokenByHash(ctx context.Context, tokenHash string) error {
	_, err := p.pool.Exec(ctx, `UPDATE auth.oauth_tokens SET revoked_at = now() WHERE token_hash = $1 AND revoked_at IS NULL`, tokenHash)
	return err
}

func (p *PostgresStore) RevokeClientTokens(ctx context.Context, clientID string) error {
	_, err := p.pool.Exec(ctx, `UPDATE auth.oauth_tokens SET revoked_at = now() WHERE client_id = $1 AND revoked_at IS NULL`, clientID)
	return err
}

func (p *PostgresStore) CreatePAT(ctx context.Context, pat *PersonalAccessToken) error {
	return p.pool.QueryRow(ctx, `
		INSERT INTO auth.personal_access_tokens (user_id, name, token_hash, display_prefix, scopes, expires_at)
		VALUES ($1::uuid,$2,$3,$4,$5,$6)
		RETURNING id::text, created_at
	`, pat.UserID, pat.Name, pat.TokenHash, pat.DisplayPrefix, pat.Scopes, pat.ExpiresAt).Scan(&pat.ID, &pat.CreatedAt)
}

func (p *PostgresStore) GetPATByHash(ctx context.Context, tokenHash string) (*PersonalAccessToken, error) {
	var pat PersonalAccessToken
	err := p.pool.QueryRow(ctx, `
		SELECT id::text, user_id::text, name, token_hash, display_prefix, scopes, expires_at, last_used_at, revoked_at, created_at
		FROM auth.personal_access_tokens
		WHERE token_hash = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())
	`, tokenHash).Scan(&pat.ID, &pat.UserID, &pat.Name, &pat.TokenHash, &pat.DisplayPrefix, &pat.Scopes, &pat.ExpiresAt, &pat.LastUsedAt, &pat.RevokedAt, &pat.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &pat, err
}

func (p *PostgresStore) TouchPAT(ctx context.Context, patID string) error {
	_, err := p.pool.Exec(ctx, `UPDATE auth.personal_access_tokens SET last_used_at = now() WHERE id = $1::uuid`, patID)
	return err
}

func (p *PostgresStore) ListPATsByUser(ctx context.Context, userID string) ([]*PersonalAccessToken, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, user_id::text, name, display_prefix, scopes, expires_at, last_used_at, created_at
		FROM auth.personal_access_tokens
		WHERE user_id = $1::uuid AND revoked_at IS NULL
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*PersonalAccessToken
	for rows.Next() {
		var pat PersonalAccessToken
		if err := rows.Scan(&pat.ID, &pat.UserID, &pat.Name, &pat.DisplayPrefix, &pat.Scopes, &pat.ExpiresAt, &pat.LastUsedAt, &pat.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &pat)
	}
	return out, rows.Err()
}

func (p *PostgresStore) RevokePAT(ctx context.Context, patID, userID string) error {
	ct, err := p.pool.Exec(ctx, `UPDATE auth.personal_access_tokens SET revoked_at = now() WHERE id = $1::uuid AND user_id = $2::uuid AND revoked_at IS NULL`, patID, userID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
