// Package db provides PostgreSQL 16/17 pooling, RLS user scoping, guarded read-only SQL execution,
// and canonical 5-role SQL migration templates for mwap applications.
package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed sql/*.sql
var EmbeddedSQL embed.FS

// Open creates a pgxpool.Pool with production-safe defaults and verifies connectivity.
func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("DATABASE_URL is empty")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if cfg.MaxConns == 0 || cfg.MaxConns > 12 {
		cfg.MaxConns = 10
	}
	cfg.MinConns = 1
	cfg.MaxConnIdleTime = 10 * time.Minute
	cfg.MaxConnLifetime = 1 * time.Hour

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// WithUserScope runs fn inside a transaction with app.current_user_id set locally for Postgres RLS.
func WithUserScope(ctx context.Context, pool *pgxpool.Pool, userID string, fn func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return fmt.Errorf("set RLS user scope: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReadOnlyResult holds tabular output from a guarded read-only SQL query.
type ReadOnlyResult struct {
	Columns   []string         `json:"columns"`
	Rows      []map[string]any `json:"rows"`
	Truncated bool             `json:"truncated"`
}

// ValidateReadOnlySQL performs static safety validation before executing against the readonly role.
func ValidateReadOnlySQL(query string) (string, error) {
	q := strings.TrimSpace(query)
	q = strings.TrimRight(q, ";")
	q = strings.TrimSpace(q)
	if q == "" {
		return "", errors.New("SQL query is empty")
	}
	if strings.Contains(q, ";") {
		return "", errors.New("multiple SQL statements are not allowed")
	}
	upper := strings.ToUpper(q)
	if !strings.HasPrefix(upper, "SELECT ") && !strings.HasPrefix(upper, "WITH ") && !strings.HasPrefix(upper, "EXPLAIN ") {
		return "", errors.New("only SELECT, WITH, or EXPLAIN read-only statements are permitted")
	}
	return q, nil
}

// QueryReadOnly executes a guarded single-statement read-only query using the <app>_readonly pool.
func QueryReadOnly(ctx context.Context, roPool *pgxpool.Pool, rawQuery string, maxRows int, timeout time.Duration) (*ReadOnlyResult, error) {
	if roPool == nil {
		return nil, errors.New("read-only database pool is not configured")
	}
	q, err := ValidateReadOnlySQL(rawQuery)
	if err != nil {
		return nil, err
	}
	if maxRows <= 0 || maxRows > 1000 {
		maxRows = 200
	}
	if timeout <= 0 || timeout > 30*time.Second {
		timeout = 5 * time.Second
	}

	tx, err := roPool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", timeout.Milliseconds())); err != nil {
		return nil, err
	}

	rows, err := tx.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	descs := rows.FieldDescriptions()
	cols := make([]string, len(descs))
	for i, d := range descs {
		cols[i] = string(d.Name)
	}

	out := &ReadOnlyResult{Columns: cols, Rows: make([]map[string]any, 0)}
	for rows.Next() {
		if len(out.Rows) >= maxRows {
			out.Truncated = true
			break
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		rec := make(map[string]any, len(cols))
		for i, c := range cols {
			rec[c] = vals[i]
		}
		out.Rows = append(out.Rows, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// RenderSQLTemplate substitutes {{SLUG}} in an embedded SQL template.
func RenderSQLTemplate(name, slug string) (string, error) {
	raw, err := EmbeddedSQL.ReadFile("sql/" + name)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(raw), "{{SLUG}}", slug), nil
}
