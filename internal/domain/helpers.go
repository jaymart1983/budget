// Package domain implements the Budget household finance APIs, calculators, tax engine,
// SimpleFIN/Gmail/Gemini integrations, and MCP tools on top of homelab-ops/platform.
package domain

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/comms"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/jobs"
	"github.com/jaymart1983/homelab-ops/platform/pkg/mcp"
	"github.com/jaymart1983/homelab-ops/platform/pkg/media"
	"github.com/jaymart1983/homelab-ops/platform/pkg/sse"
)

// Deps holds the platform dependencies injected into the Budget domain.
type Deps struct {
	Cfg        *config.Config
	DB         *pgxpool.Pool
	RODB       *pgxpool.Pool
	Auth       *auth.Service
	MCP        *mcp.Server
	SSE        *sse.Broker
	Comms      *comms.Service
	Jobs       *jobs.Scheduler
	Media      *media.Store
	Logger     *slog.Logger
	SecretKey  string
	UploadsDir string
}

// Domain coordinates all Budget HTTP handlers, background jobs, and MCP tools.
type Domain struct {
	cfg        *config.Config
	db         *pgxpool.Pool
	rodb       *pgxpool.Pool
	auth       *auth.Service
	mcp        *mcp.Server
	sse        *sse.Broker
	comms      *comms.Service
	jobs       *jobs.Scheduler
	media      *media.Store
	logger     *slog.Logger
	secretKey  string
	uploadsDir string
	httpClient *http.Client
	// Optional test seam for mocking multi-file Gemini parsing without network calls.
	geminiMultiFunc func(ctx context.Context, systemPrompt string, parts []map[string]any) (map[string]any, string, error)
}

// New creates a new Budget Domain instance.
func New(d Deps) *Domain {
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ro := d.RODB
	if ro == nil {
		ro = d.DB
	}
	uploads := d.UploadsDir
	if uploads == "" {
		uploads = "/data/uploads"
	}
	_ = os.MkdirAll(uploads, 0o750)
	return &Domain{
		cfg:        d.Cfg,
		db:         d.DB,
		rodb:       ro,
		auth:       d.Auth,
		mcp:        d.MCP,
		sse:        d.SSE,
		comms:      d.Comms,
		jobs:       d.Jobs,
		media:      d.Media,
		logger:     logger,
		secretKey:  d.SecretKey,
		uploadsDir: uploads,
		httpClient: &http.Client{Timeout: 60 * time.Second},
	}
}

// RegisterRoutes mounts all Budget domain routes onto mux.
func (d *Domain) RegisterRoutes(mux *http.ServeMux) {
	d.registerHouseholdRoutes(mux)
	d.registerAccountAndLedgerRoutes(mux)
	d.registerAccountExplorerRoutes(mux)
	d.registerAccountLoanAIRoutes(mux)
	d.registerBudgetRoutes(mux)
	d.registerAutomationFlowRoutes(mux)
	d.registerWealthAndRetirementRoutes(mux)
	d.registerIncomeAndTaxRoutes(mux)
	d.registerTaxesCPARoutes(mux)
	d.registerIntegrationAndSettingsRoutes(mux)
	d.registerPlaidRoutes(mux)
}

// authWrap wraps an authenticated handler with RequireAuth.
func (d *Domain) authWrap(h http.HandlerFunc) http.Handler {
	return d.auth.RequireAuth(h)
}

// adminWrap wraps an admin-only handler with RequireAdmin.
func (d *Domain) adminWrap(h http.HandlerFunc) http.Handler {
	return d.auth.RequireAdmin(h)
}

// ---------------------------------------------------------------------------
// Pure-Go Fernet encryption/decryption (100% wire-compatible with Python cryptography.fernet.Fernet)
// ---------------------------------------------------------------------------

// fernetKeyBytes derives the 32-byte key (16B signing + 16B AES-128-CBC encryption)
// identically to budget/services/crypto.py: base64.urlsafe_b64encode(sha256(secret_key)).
func fernetKeyBytes(secretKey string) (signingKey, encKey []byte) {
	sum := sha256.Sum256([]byte(secretKey))
	return sum[:16], sum[16:]
}

// EncryptSecret encrypts plaintext into a standard Fernet token string.
func EncryptSecret(plaintext, secretKey string) (string, error) {
	if secretKey == "" {
		return "", errors.New("secret encryption key is empty")
	}
	signingKey, encKey := fernetKeyBytes(secretKey)
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return "", err
	}
	padded := pkcs7Pad([]byte(plaintext), aes.BlockSize)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)

	// Fernet payload: version(1) || timestamp(8 BE) || iv(16) || ciphertext
	var buf bytes.Buffer
	buf.WriteByte(0x80)
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(time.Now().UTC().Unix()))
	buf.Write(ts[:])
	buf.Write(iv)
	buf.Write(ciphertext)

	mac := hmac.New(sha256.New, signingKey)
	mac.Write(buf.Bytes())
	buf.Write(mac.Sum(nil))

	return base64.URLEncoding.EncodeToString(buf.Bytes()), nil
}

// DecryptSecret decrypts a Python/Go Fernet token (or returns plaintext if isSecret=false).
func DecryptSecret(token, secretKey string, isSecret bool) string {
	if !isSecret {
		return token
	}
	if token == "" || secretKey == "" {
		return ""
	}
	raw, err := base64.URLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		raw, err = base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
		if err != nil {
			return ""
		}
	}
	// Minimum size: 1 (ver) + 8 (ts) + 16 (iv) + 16 (min block) + 32 (hmac) = 73 bytes.
	if len(raw) < 73 || raw[0] != 0x80 {
		return ""
	}
	payload := raw[:len(raw)-32]
	gotMAC := raw[len(raw)-32:]
	signingKey, encKey := fernetKeyBytes(secretKey)
	mac := hmac.New(sha256.New, signingKey)
	mac.Write(payload)
	if !hmac.Equal(mac.Sum(nil), gotMAC) {
		return ""
	}
	iv := payload[9:25]
	ct := payload[25:]
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return ""
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return ""
	}
	pt := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, ct)
	unpadded, err := pkcs7Unpad(pt, aes.BlockSize)
	if err != nil {
		return ""
	}
	return string(unpadded)
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	out := make([]byte, len(data)+pad)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("invalid padding length")
	}
	pad := int(data[len(data)-1])
	if pad == 0 || pad > blockSize || pad > len(data) {
		return nil, errors.New("invalid padding value")
	}
	for i := len(data) - pad; i < len(data); i++ {
		if int(data[i]) != pad {
			return nil, errors.New("invalid padding byte")
		}
	}
	return data[:len(data)-pad], nil
}

// ---------------------------------------------------------------------------
// ops.kv_settings helpers
// ---------------------------------------------------------------------------

func (d *Domain) getKVSetting(ctx context.Context, key string) (string, bool) {
	if d.db == nil {
		return "", false
	}
	var raw string
	var isSecret bool
	err := d.db.QueryRow(ctx, `SELECT value_encrypted, is_secret FROM ops.kv_settings WHERE key = $1`, key).Scan(&raw, &isSecret)
	if err != nil {
		return "", false
	}
	val := DecryptSecret(raw, d.secretKey, isSecret)
	return val, true
}

func (d *Domain) setKVSetting(ctx context.Context, key, value string, isSecret bool, updatedBy string) error {
	stored := value
	if isSecret {
		enc, err := EncryptSecret(value, d.secretKey)
		if err != nil {
			return err
		}
		stored = enc
	}
	var uid any
	if strings.TrimSpace(updatedBy) != "" {
		uid = updatedBy
	}
	_, err := d.db.Exec(ctx, `
		INSERT INTO ops.kv_settings (key, value_encrypted, is_secret, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (key) DO UPDATE SET
			value_encrypted = EXCLUDED.value_encrypted,
			is_secret = EXCLUDED.is_secret,
			updated_by = EXCLUDED.updated_by,
			updated_at = NOW()
	`, key, stored, isSecret, uid)
	return err
}

func (d *Domain) deleteKVSetting(ctx context.Context, key string) error {
	_, err := d.db.Exec(ctx, `DELETE FROM ops.kv_settings WHERE key = $1`, key)
	return err
}

// resolveGeminiConfig resolves the active Gemini API key and model from kv_settings or container env.
func (d *Domain) resolveGeminiConfig(ctx context.Context) (apiKey, model string) {
	if v, ok := d.getKVSetting(ctx, "gemini_api_key"); ok && strings.TrimSpace(v) != "" {
		apiKey = strings.TrimSpace(v)
	}
	if apiKey == "" {
		if d.cfg != nil && strings.TrimSpace(d.cfg.GeminiAPIKey) != "" {
			apiKey = strings.TrimSpace(d.cfg.GeminiAPIKey)
		} else if envK := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); envK != "" {
			apiKey = envK
		} else {
			apiKey = strings.TrimSpace(os.Getenv("BUDGET_GEMINI_API_KEY"))
		}
	}
	if v, ok := d.getKVSetting(ctx, "gemini_model"); ok && strings.TrimSpace(v) != "" {
		model = strings.TrimSpace(v)
	}
	if model == "" {
		if envM := strings.TrimSpace(os.Getenv("GEMINI_MODEL")); envM != "" {
			model = envM
		} else if envBM := strings.TrimSpace(os.Getenv("BUDGET_GEMINI_MODEL")); envBM != "" {
			model = envBM
		} else {
			model = "gemini-3.8-flash"
		}
	}
	return apiKey, model
}

// resolveSimpleFINAccessURL returns the active SimpleFIN access URL from kv_settings or container env.
func (d *Domain) resolveSimpleFINAccessURL(ctx context.Context) string {
	if v, ok := d.getKVSetting(ctx, "simplefin_access_url"); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(os.Getenv("SIMPLEFIN_ACCESS_URL"))
}

// ---------------------------------------------------------------------------
// HTTP JSON & query helpers
// ---------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"detail": msg, "error": msg})
}

func decodeJSON(r *http.Request, dst any) error {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	return dec.Decode(dst)
}

func pathInt64(r *http.Request, name string) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(r.PathValue(name)), 10, 64)
}

func queryInt(r *http.Request, name string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}

func queryFloatPtr(r *http.Request, name string) *float64 {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil
	}
	return &v
}

func queryInt64Ptr(r *http.Request, name string) *int64 {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}

func queryBool(r *http.Request, name string) bool {
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(name)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func round4(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10000) / 10000
}

// queryRowsJSON executes a query and converts rows to []map[string]any with JSON-safe values
// (pgtype.Numeric -> float64, time.Time -> ISO string, UUID -> string, JSONB -> decoded).
func queryRowsMaps(ctx context.Context, db *pgxpool.Pool, sql string, args ...any) ([]map[string]any, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectRowMaps(rows)
}

func queryRowMap(ctx context.Context, db *pgxpool.Pool, sql string, args ...any) (map[string]any, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list, err := collectRowMaps(rows)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, pgx.ErrNoRows
	}
	return list[0], nil
}

func collectRowMaps(rows pgx.Rows) ([]map[string]any, error) {
	descs := rows.FieldDescriptions()
	cols := make([]string, len(descs))
	for i, d := range descs {
		cols[i] = string(d.Name)
	}
	out := make([]map[string]any, 0)
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			m[c] = normalizePGValue(vals[i], descs[i].DataTypeOID)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func normalizePGValue(v any, oid uint32) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case pgtype.Numeric:
		f, err := x.Float64Value()
		if err != nil || !f.Valid {
			return 0.0
		}
		return f.Float64
	case time.Time:
		// PostgreSQL DATE OID = 1082 -> YYYY-MM-DD
		if oid == 1082 {
			return x.Format("2006-01-02")
		}
		return x.UTC().Format(time.RFC3339)
	case pgtype.Date:
		if !x.Valid {
			return nil
		}
		return x.Time.Format("2006-01-02")
	case pgtype.Time:
		if !x.Valid {
			return nil
		}
		us := x.Microseconds
		h := us / 3600000000
		m := (us % 3600000000) / 60000000
		s := (us % 60000000) / 1000000
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	case [16]byte:
		return formatUUID(x)
	case pgtype.UUID:
		if !x.Valid {
			return nil
		}
		return formatUUID(x.Bytes)
	case []byte:
		if oid == 3802 || oid == 114 { // jsonb / json
			var decoded any
			if err := json.Unmarshal(x, &decoded); err == nil {
				return decoded
			}
		}
		return string(x)
	default:
		return v
	}
}

func formatUUID(b [16]byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func toFloat(v any) float64 {
	if v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case pgtype.Numeric:
		f, _ := x.Float64Value()
		return f.Float64
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f
	default:
		return 0
	}
}

func toInt64(v any) int64 {
	if v == nil {
		return 0
	}
	switch x := v.(type) {
	case int64:
		return x
	case int32:
		return int64(x)
	case int16:
		return int64(x)
	case int8:
		return int64(x)
	case int:
		return int64(x)
	case uint64:
		return int64(x)
	case uint32:
		return int64(x)
	case uint16:
		return int64(x)
	case uint:
		return int64(x)
	case float64:
		return int64(x)
	case float32:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

func toString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprintf("%v", v)
	}
}

func toBool(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "true" || s == "1" || s == "yes"
	case float64:
		return x != 0
	case int:
		return x != 0
	default:
		return false
	}
}

func currentMonthStart() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func parseMonthStart(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if len(s) == 7 {
		if t, err := time.Parse("2006-01", s); err == nil {
			return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		}
	}
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		}
	}
	return currentMonthStart()
}

func parseDateOrToday(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return t
		}
	}
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

func parseDatePtr(raw *string) any {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return nil
	}
	s := strings.TrimSpace(*raw)
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return t
		}
	}
	return nil
}

func currentUserID(r *http.Request) string {
	if u, ok := auth.UserFromContext(r.Context()); ok && u != nil {
		return u.ID
	}
	return ""
}
