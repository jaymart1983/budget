package domain

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Full Plaid Integration (Sandbox-First, Production-Ready, 24-Month History,
// Cursor-Based /transactions/sync, Webhooks, Pending Replacement & Dedupe)
// ---------------------------------------------------------------------------

// PlaidConfig holds decrypted Plaid API credentials and environment selection.
type PlaidConfig struct {
	Env                     string `json:"plaid_env"` // "sandbox" | "production"
	ClientID                string `json:"plaid_client_id"`
	SandboxSecret           string `json:"-"`
	ProductionSecret        string `json:"-"`
	SyncIntervalHours       int    `json:"plaid_sync_interval_hours"`
	EnvFromEnv              bool   `json:"env_from_env"`
	ClientIDFromEnv         bool   `json:"client_id_from_env"`
	SandboxSecretFromEnv    bool   `json:"sandbox_secret_from_env"`
	ProductionSecretFromEnv bool   `json:"production_secret_from_env"`
}

func (c PlaidConfig) ActiveSecret() string {
	if c.Env == "production" {
		return c.ProductionSecret
	}
	return c.SandboxSecret
}

func (c PlaidConfig) BaseURL() string {
	if c.Env == "production" {
		return "https://production.plaid.com"
	}
	return "https://sandbox.plaid.com"
}

func (c PlaidConfig) IsConfigured() bool {
	return strings.TrimSpace(c.ClientID) != "" && strings.TrimSpace(c.ActiveSecret()) != ""
}

// encryptAESGCM encrypts a sensitive Plaid token/secret with AES-256-GCM.
func encryptAESGCM(plaintext, keyMaterial string) (string, error) {
	if strings.TrimSpace(plaintext) == "" {
		return "", nil
	}
	key := sha256.Sum256([]byte(keyMaterial))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return "gcm:" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// decryptAESGCM decrypts an AES-256-GCM encrypted token/secret.
func decryptAESGCM(ciphertext, keyMaterial string) (string, error) {
	ct := strings.TrimSpace(ciphertext)
	if ct == "" {
		return "", nil
	}
	if !strings.HasPrefix(ct, "gcm:") {
		return ct, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ct, "gcm:"))
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(keyMaterial))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("ciphertext too short")
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func (d *Domain) loadPlaidConfig(ctx context.Context) PlaidConfig {
	cfg := PlaidConfig{
		Env:               "sandbox",
		SyncIntervalHours: 6,
	}
	// Environment variable fallbacks
	if e := strings.ToLower(strings.TrimSpace(os.Getenv("PLAID_ENV"))); e == "production" || e == "sandbox" {
		cfg.Env = e
		cfg.EnvFromEnv = true
	}
	if cid := strings.TrimSpace(os.Getenv("PLAID_CLIENT_ID")); cid != "" {
		cfg.ClientID = cid
		cfg.ClientIDFromEnv = true
	}
	if envSec := strings.TrimSpace(os.Getenv("PLAID_SECRET")); envSec != "" {
		if cfg.Env == "production" {
			cfg.ProductionSecret = envSec
			cfg.ProductionSecretFromEnv = true
		} else {
			cfg.SandboxSecret = envSec
			cfg.SandboxSecretFromEnv = true
		}
	}
	if envSb := strings.TrimSpace(os.Getenv("PLAID_SANDBOX_SECRET")); envSb != "" {
		cfg.SandboxSecret = envSb
		cfg.SandboxSecretFromEnv = true
	}
	if envProd := strings.TrimSpace(os.Getenv("PLAID_PRODUCTION_SECRET")); envProd != "" {
		cfg.ProductionSecret = envProd
		cfg.ProductionSecretFromEnv = true
	}

	// Encrypted kv_settings overrides
	if d.db == nil {
		return cfg
	}
	if v, ok := d.getKVSetting(ctx, "plaid_env"); ok && (v == "sandbox" || v == "production") {
		cfg.Env = v
	}
	if v, ok := d.getKVSetting(ctx, "plaid_client_id"); ok && strings.TrimSpace(v) != "" {
		if dec, err := decryptAESGCM(v, d.secretKey); err == nil && dec != "" {
			cfg.ClientID = dec
		}
	}
	if v, ok := d.getKVSetting(ctx, "plaid_sandbox_secret"); ok && strings.TrimSpace(v) != "" {
		if dec, err := decryptAESGCM(v, d.secretKey); err == nil && dec != "" {
			cfg.SandboxSecret = dec
		}
	}
	if v, ok := d.getKVSetting(ctx, "plaid_production_secret"); ok && strings.TrimSpace(v) != "" {
		if dec, err := decryptAESGCM(v, d.secretKey); err == nil && dec != "" {
			cfg.ProductionSecret = dec
		}
	}
	if v, ok := d.getKVSetting(ctx, "plaid_sync_interval_hours"); ok && strings.TrimSpace(v) != "" {
		if hrs := int(toInt64(v)); hrs >= 1 && hrs <= 168 {
			cfg.SyncIntervalHours = hrs
		}
	}
	return cfg
}

// registerPlaidRoutes mounts all Plaid config, Link, Exchange, Mapping, Sync, Sandbox & Webhook routes.
func (d *Domain) registerPlaidRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/plaid/config", d.authWrap(d.handleGetPlaidConfig))
	mux.Handle("PUT /api/plaid/config", d.authWrap(d.handlePutPlaidConfig))
	mux.Handle("POST /api/plaid/link-token", d.authWrap(d.handlePlaidLinkToken))
	mux.Handle("POST /api/plaid/exchange", d.authWrap(d.handlePlaidExchange))
	mux.Handle("POST /api/plaid/items/{id}/map", d.authWrap(d.handlePlaidMapAccounts))
	mux.Handle("DELETE /api/plaid/items/{id}", d.authWrap(d.handlePlaidDeleteItem))
	mux.Handle("GET /api/plaid/items/export", d.adminWrap(d.handlePlaidExportItems))
	mux.Handle("POST /api/plaid/items/restore", d.adminWrap(d.handlePlaidRestoreItems))
	mux.Handle("POST /api/plaid/sync", d.authWrap(d.handlePlaidSync))
	mux.Handle("POST /api/plaid/sandbox/fire-webhook", d.authWrap(d.handlePlaidSandboxFireWebhook))

	// Public CSRF-exempt Plaid Webhook receiver (verifies item_id against local DB)
	mux.HandleFunc("POST /webhooks/plaid", d.handlePlaidWebhook)
}

func (d *Domain) callPlaidAPI(ctx context.Context, cfg PlaidConfig, endpoint string, payload map[string]any) (map[string]any, int, error) {
	if !cfg.IsConfigured() {
		return nil, http.StatusBadRequest, errors.New("Plaid client_id and secret are not configured for " + cfg.Env + " mode")
	}
	reqBody := make(map[string]any, len(payload)+2)
	for k, v := range payload {
		reqBody[k] = v
	}
	reqBody["client_id"] = cfg.ClientID
	reqBody["secret"] = cfg.ActiveSecret()

	rawBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BaseURL()+endpoint, bytes.NewReader(rawBytes))
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Plaid-Version", "2020-09-14")

	client := &http.Client{Timeout: 35 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var parsed map[string]any
	_ = json.Unmarshal(respBytes, &parsed)
	if resp.StatusCode >= 400 {
		msg := toString(parsed["error_message"])
		if msg == "" {
			msg = toString(parsed["display_message"])
		}
		if msg == "" {
			msg = fmt.Sprintf("Plaid API error (%d)", resp.StatusCode)
		}
		return parsed, resp.StatusCode, errors.New(msg)
	}
	return parsed, resp.StatusCode, nil
}

// MapPlaidAccountType translates Plaid type/subtype to Household Budget fin.accounts.account_type.
func MapPlaidAccountType(plaidType, plaidSubtype string) (acctType string, isAsset bool) {
	pt := strings.ToLower(strings.TrimSpace(plaidType))
	sub := strings.ToLower(strings.TrimSpace(plaidSubtype))
	switch pt {
	case "depository":
		if strings.Contains(sub, "saving") || strings.Contains(sub, "money market") || strings.Contains(sub, "cd") {
			return "savings", true
		}
		return "checking", true
	case "credit":
		return "credit_card", false
	case "loan":
		if strings.Contains(sub, "mortgage") {
			return "mortgage", false
		}
		return "loan", false
	case "investment":
		if strings.Contains(sub, "401") || strings.Contains(sub, "ira") || strings.Contains(sub, "roth") || strings.Contains(sub, "pension") || strings.Contains(sub, "403") {
			return "retirement", true
		}
		return "investment", true
	default:
		return "other", true
	}
}

// NormalizePlaidTxAmount converts Plaid's sign convention (positive = outflow/spend, negative = inflow/refund)
// to Household Budget's ledger convention (negative = outflow/spend, positive = inflow/deposit).
func NormalizePlaidTxAmount(plaidAmount float64) float64 {
	return round2(-plaidAmount)
}

func (d *Domain) handleGetPlaidConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := d.loadPlaidConfig(ctx)
	scope := d.resolveUserHouseholdScope(ctx)
	uid := scope.UserID
	hhID := scope.HouseholdID

	items, err := queryRowsMaps(ctx, d.db, `
		SELECT p.id, p.owner_user_id, p.item_id, p.institution_id, p.institution_name,
		       p.env, p.last_synced_at, p.status, p.error_message, p.created_at, p.updated_at,
		       (SELECT COUNT(*) FROM fin.accounts a WHERE a.plaid_item_id = p.id AND a.is_active = TRUE) AS account_count
		FROM fin.plaid_items p
		WHERE p.owner_user_id IS NULL OR p.owner_user_id::text = $1 OR EXISTS (
			SELECT 1 FROM fin.accounts a WHERE a.plaid_item_id = p.id AND `+accountVisibleSQL("a", "$1", "$2")+`
		)
		ORDER BY p.created_at DESC
	`, uid, hhID)
	if err != nil {
		items = []map[string]any{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"plaid_env":                  cfg.Env,
		"is_sandbox":                 cfg.Env == "sandbox",
		"configured":                 cfg.IsConfigured(),
		"is_configured":              cfg.IsConfigured(),
		"plaid_client_id":            cfg.ClientID,
		"has_client_id":              cfg.ClientID != "",
		"has_sandbox_secret":         cfg.SandboxSecret != "",
		"has_production_secret":      cfg.ProductionSecret != "",
		"env_from_env":               cfg.EnvFromEnv,
		"client_id_from_env":         cfg.ClientIDFromEnv,
		"sandbox_secret_from_env":    cfg.SandboxSecretFromEnv,
		"production_secret_from_env": cfg.ProductionSecretFromEnv,
		"backed_by_env":              cfg.ClientIDFromEnv || cfg.SandboxSecretFromEnv || cfg.ProductionSecretFromEnv,
		"plaid_sync_interval_hours":  cfg.SyncIntervalHours,
		"webhook_url":                d.plaidWebhookURL(),
		"redirect_uri":               d.plaidRedirectURI(),
		"items":                      items,
	})
}

func (d *Domain) plaidPublicOrigin() string {
	candidates := []string{
		func() string {
			if d.cfg != nil {
				return d.cfg.PublicOrigin
			}
			return ""
		}(),
		os.Getenv("APP_PUBLIC_ORIGIN"),
		os.Getenv("PUBLIC_ORIGIN"),
	}
	for _, raw := range candidates {
		origin := strings.TrimRight(strings.TrimSpace(raw), "/")
		if origin != "" {
			return origin
		}
	}
	return ""
}

func (d *Domain) plaidWebhookURL() string {
	origin := d.plaidPublicOrigin()
	if strings.HasPrefix(origin, "https://") {
		return origin + "/webhooks/plaid"
	}
	return ""
}

// plaidRedirectURI returns the HTTPS OAuth redirect URI (<origin>/accounts) required by
// major US OAuth banks in Plaid Link. Returns "" on non-HTTPS local origins.
func (d *Domain) plaidRedirectURI() string {
	origin := d.plaidPublicOrigin()
	if strings.HasPrefix(origin, "https://") {
		return origin + "/accounts"
	}
	return ""
}

func (d *Domain) handlePutPlaidConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	if env := strings.ToLower(mapString(body, "plaid_env", "")); env != "" {
		if env != "sandbox" && env != "production" {
			writeErr(w, http.StatusBadRequest, "plaid_env must be 'sandbox' or 'production'")
			return
		}
		_ = d.setKVSetting(ctx, "plaid_env", env, false, "Plaid environment (sandbox or production)")
	}
	if cid := mapString(body, "plaid_client_id", ""); cid != "" {
		if enc, eErr := encryptAESGCM(cid, d.secretKey); eErr == nil {
			_ = d.setKVSetting(ctx, "plaid_client_id", enc, true, "Encrypted Plaid Client ID")
		}
	}
	if sb := mapString(body, "plaid_sandbox_secret", ""); sb != "" {
		if enc, eErr := encryptAESGCM(sb, d.secretKey); eErr == nil {
			_ = d.setKVSetting(ctx, "plaid_sandbox_secret", enc, true, "Encrypted Plaid Sandbox Secret")
		}
	}
	if prod := mapString(body, "plaid_production_secret", ""); prod != "" {
		if enc, eErr := encryptAESGCM(prod, d.secretKey); eErr == nil {
			_ = d.setKVSetting(ctx, "plaid_production_secret", enc, true, "Encrypted Plaid Production Secret")
		}
	}
	if hrs := mapInt(body, "plaid_sync_interval_hours", 0); hrs >= 1 && hrs <= 168 {
		_ = d.setKVSetting(ctx, "plaid_sync_interval_hours", fmt.Sprintf("%d", hrs), false, "Plaid auto-sync interval hours")
	}

	d.handleGetPlaidConfig(w, r)
}

func (d *Domain) handlePlaidLinkToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := d.loadPlaidConfig(ctx)
	if !cfg.IsConfigured() {
		writeErr(w, http.StatusBadRequest, "Configure Plaid Client ID and Secret in Settings or Accounts first.")
		return
	}

	body, _ := decodeJSONMap(r)
	uid := currentAuthUserID(ctx)
	if uid == "" {
		uid = "household-primary"
	}

	reqPayload := map[string]any{
		"client_name":   "Household Budget",
		"country_codes": []string{"US"},
		"language":      "en",
		"user": map[string]any{
			"client_user_id": uid,
		},
	}
	if wh := d.plaidWebhookURL(); wh != "" {
		reqPayload["webhook"] = wh
	}
	if redir := d.plaidRedirectURI(); redir != "" {
		reqPayload["redirect_uri"] = redir
	}

	// Optional update_mode for re-authenticating an existing Plaid item
	updateItemID := mapOptInt64(body, "plaid_item_id")
	if updateItemID == nil || *updateItemID <= 0 {
		updateItemID = mapOptInt64(body, "update_item_id")
	}
	if updateItemID != nil && *updateItemID > 0 {
		var encTok string
		if err := d.db.QueryRow(ctx, `SELECT access_token_enc FROM fin.plaid_items WHERE id = $1`, *updateItemID).Scan(&encTok); err != nil {
			writeErr(w, http.StatusNotFound, "Plaid item not found")
			return
		}
		tok, err := decryptAESGCM(encTok, d.secretKey)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Could not decrypt Plaid access token")
			return
		}
		reqPayload["access_token"] = tok
	} else {
		reqPayload["products"] = []string{"transactions"}
		reqPayload["transactions"] = map[string]any{
			"days_requested": 730, // Full 24 months of transaction history
		}
	}

	resp, code, err := d.callPlaidAPI(ctx, cfg, "/link/token/create", reqPayload)
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"link_token": toString(resp["link_token"]),
		"expiration": toString(resp["expiration"]),
		"plaid_env":  cfg.Env,
		"is_sandbox": cfg.Env == "sandbox",
	})
}

func (d *Domain) handlePlaidExchange(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := d.loadPlaidConfig(ctx)
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	publicToken := mapString(body, "public_token", "")
	if publicToken == "" {
		writeErr(w, http.StatusBadRequest, "public_token is required")
		return
	}
	instID := mapString(body, "institution_id", "")
	instName := mapString(body, "institution_name", "Connected Bank")

	exch, code, err := d.callPlaidAPI(ctx, cfg, "/item/public_token/exchange", map[string]any{
		"public_token": publicToken,
	})
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}
	accessToken := toString(exch["access_token"])
	itemID := toString(exch["item_id"])
	if accessToken == "" || itemID == "" {
		writeErr(w, http.StatusBadGateway, "Plaid exchange returned empty token or item_id")
		return
	}

	encToken, err := encryptAESGCM(accessToken, d.secretKey)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	uid := currentAuthUserID(ctx)
	var ownerArg any
	if uid != "" {
		ownerArg = uid
	}

	itemRow, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.plaid_items (
			owner_user_id, item_id, access_token_enc, institution_id, institution_name, env, status
		)
		VALUES ($1, $2, $3, $4, $5, $6, 'active')
		ON CONFLICT (item_id) DO UPDATE SET
			access_token_enc = EXCLUDED.access_token_enc,
			institution_id = COALESCE(NULLIF(EXCLUDED.institution_id, ''), fin.plaid_items.institution_id),
			institution_name = COALESCE(NULLIF(EXCLUDED.institution_name, ''), fin.plaid_items.institution_name),
			env = EXCLUDED.env,
			status = 'active',
			error_message = '',
			updated_at = NOW()
		RETURNING id, owner_user_id, item_id, institution_id, institution_name, env, status, created_at
	`, ownerArg, itemID, encToken, instID, instName, cfg.Env)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Fetch live accounts & balances for the mapping step
	balResp, _, balErr := d.callPlaidAPI(ctx, cfg, "/accounts/get", map[string]any{
		"access_token": accessToken,
	})
	plaidAccounts := make([]map[string]any, 0)
	if balErr == nil {
		if rawList, ok := balResp["accounts"].([]any); ok {
			for _, raw := range rawList {
				am, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				bals, _ := am["balances"].(map[string]any)
				pType := toString(am["type"])
				pSub := toString(am["subtype"])
				mappedType, isAsset := MapPlaidAccountType(pType, pSub)
				plaidAccounts = append(plaidAccounts, map[string]any{
					"plaid_account_id":  toString(am["account_id"]),
					"name":              toString(am["name"]),
					"official_name":     toString(am["official_name"]),
					"mask":              toString(am["mask"]),
					"plaid_type":        pType,
					"plaid_subtype":     pSub,
					"mapped_type":       mappedType,
					"is_asset":          isAsset,
					"balance_current":   round2(toFloat(bals["current"])),
					"balance_available": bals["available"],
					"currency":          toString(bals["iso_currency_code"]),
				})
			}
		}
	}

	scope := d.resolveUserHouseholdScope(ctx)
	existingAccounts, _ := queryRowsMaps(ctx, d.db, `
		SELECT a.id, a.code, a.name, a.account_type, a.last_four, a.current_balance,
		       a.visibility, a.plaid_account_id, COALESCE(i.name, 'Manual') AS institution_name
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = TRUE
		  AND `+accountVisibleSQL("a", "$1", "$2")+`
		ORDER BY a.name ASC
	`, scope.UserID, scope.HouseholdID)

	// Attach suggested existing SimpleFIN/manual account match to every discovered Plaid account
	for _, pa := range plaidAccounts {
		suggID := SuggestMatchingSimpleFINAccount(
			instName,
			toString(pa["name"]),
			toString(pa["mask"]),
			toString(pa["mapped_type"]),
			existingAccounts,
		)
		if suggID > 0 {
			pa["suggested_existing_account_id"] = suggID
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"plaid_item_id":     toInt64(itemRow["id"]),
		"institution_name":  instName,
		"item":              itemRow,
		"accounts":          plaidAccounts,
		"plaid_accounts":    plaidAccounts,
		"existing_accounts": existingAccounts,
	})
}

func (d *Domain) handlePlaidMapAccounts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	plaidItemDBID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid plaid item id")
		return
	}

	var req struct {
		Mappings []struct {
			PlaidAccountID    string   `json:"plaid_account_id"`
			Mode              string   `json:"mode"`   // "create" | "attach" | "skip"
			Action            string   `json:"action"` // alias for mode
			ExistingAccountID *int64   `json:"existing_account_id"`
			Name              string   `json:"name"`
			AccountType       string   `json:"account_type"`
			Type              string   `json:"type"`
			Subtype           string   `json:"subtype"`
			Visibility        string   `json:"visibility"` // "full" | "obfuscated" | "balance_only"
			BalanceCurrent    float64  `json:"balance_current"`
			CurrentBalance    float64  `json:"current_balance"`
			BalanceAvailable  *float64 `json:"balance_available"`
			AvailableBalance  *float64 `json:"available_balance"`
			Mask              string   `json:"mask"`
		} `json:"mappings"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	var instName string
	if err := d.db.QueryRow(ctx, `SELECT institution_name FROM fin.plaid_items WHERE id = $1`, plaidItemDBID).Scan(&instName); err != nil {
		writeErr(w, http.StatusNotFound, "Plaid item not found")
		return
	}
	scope := d.resolveUserHouseholdScope(ctx)
	var ownerArg any
	if scope.UserID != "" {
		ownerArg = scope.UserID
	}
	var hhArg any
	if scope.HouseholdID > 0 {
		hhArg = scope.HouseholdID
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Ensure institution row exists for Plaid
	var instDBID int64
	_ = tx.QueryRow(ctx, `
		INSERT INTO fin.institutions (name, provider)
		VALUES ($1, 'manual')
		ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
		RETURNING id
	`, strings.TrimSpace(instName)).Scan(&instDBID)

	linked := 0
	for _, m := range req.Mappings {
		mode := strings.ToLower(strings.TrimSpace(m.Mode))
		if mode == "" {
			mode = strings.ToLower(strings.TrimSpace(m.Action))
		}
		if mode == "skip" || strings.TrimSpace(m.PlaidAccountID) == "" {
			continue
		}
		vis := strings.ToLower(strings.TrimSpace(m.Visibility))
		if !validAccountVisibilities[vis] {
			vis = "full"
		}
		acctType := strings.TrimSpace(m.AccountType)
		if acctType == "" && (m.Type != "" || m.Subtype != "") {
			acctType, _ = MapPlaidAccountType(m.Type, m.Subtype)
		}
		if acctType == "" {
			acctType = "checking"
		}
		isAsset := !alLiabilityAccountTypes[acctType]
		balCur := m.BalanceCurrent
		if balCur == 0 && m.CurrentBalance != 0 {
			balCur = m.CurrentBalance
		}
		var availArg any
		if m.BalanceAvailable != nil {
			availArg = round2(*m.BalanceAvailable)
		} else if m.AvailableBalance != nil {
			availArg = round2(*m.AvailableBalance)
		}

		if mode == "attach" && m.ExistingAccountID != nil && *m.ExistingAccountID > 0 {
			_, uErr := tx.Exec(ctx, `
				UPDATE fin.accounts
				SET plaid_item_id = $1,
				    plaid_account_id = $2,
				    owner_user_id = COALESCE(owner_user_id, $3),
				    household_id = COALESCE(household_id, $4),
				    visibility = $5,
				    current_balance = $6,
				    balance_current = $6,
				    available_balance = COALESCE($7, available_balance),
				    balance_available = COALESCE($7, balance_available),
				    balance_includes_pending = FALSE,
				    is_active = TRUE,
				    is_archived = FALSE,
				    last_synced_at = NOW(),
				    updated_at = NOW()
				WHERE id = $8
			`, plaidItemDBID, m.PlaidAccountID, ownerArg, hhArg, vis, round2(balCur), availArg, *m.ExistingAccountID)
			if uErr != nil {
				writeErr(w, http.StatusInternalServerError, uErr.Error())
				return
			}
			linked++
		} else {
			name := strings.TrimSpace(m.Name)
			if name == "" {
				name = instName + " Account"
			}
			codeBase := strings.ToUpper(reBadNameChars.ReplaceAllString(name, ""))
			codeBase = strings.ReplaceAll(codeBase, " ", "")
			if len(codeBase) > 10 {
				codeBase = codeBase[:10]
			}
			suffix := m.Mask
			if suffix == "" && len(m.PlaidAccountID) >= 4 {
				suffix = strings.ToUpper(m.PlaidAccountID[len(m.PlaidAccountID)-4:])
			}
			code := fmt.Sprintf("PL-%s-%s", codeBase, suffix)
			var instArg any
			if instDBID > 0 {
				instArg = instDBID
			}
			_, iErr := tx.Exec(ctx, `
				INSERT INTO fin.accounts (
					institution_id, code, name, account_type, current_balance, available_balance,
					balance_current, balance_available, balance_includes_pending,
					is_asset, include_in_net_worth, is_active, is_archived,
					owner_user_id, household_id, visibility, plaid_item_id, plaid_account_id, last_synced_at
				)
				VALUES ($1, $2, $3, $4, $5, $6, $5, $6, FALSE, $7, TRUE, TRUE, FALSE, $8, $9, $10, $11, $12, NOW())
				ON CONFLICT (plaid_account_id) WHERE plaid_account_id IS NOT NULL AND plaid_account_id <> ''
				DO UPDATE SET
					plaid_item_id = EXCLUDED.plaid_item_id,
					household_id = COALESCE(fin.accounts.household_id, EXCLUDED.household_id),
					visibility = EXCLUDED.visibility,
					current_balance = EXCLUDED.current_balance,
					balance_current = EXCLUDED.balance_current,
					available_balance = EXCLUDED.available_balance,
					balance_available = EXCLUDED.balance_available,
					is_active = TRUE,
					is_archived = FALSE,
					updated_at = NOW()
			`, instArg, code, name, acctType, round2(balCur), availArg, isAsset, ownerArg, hhArg, vis, plaidItemDBID, m.PlaidAccountID)
			if iErr != nil {
				writeErr(w, http.StatusInternalServerError, iErr.Error())
				return
			}
			linked++
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Trigger immediate incremental sync for this newly mapped item
	syncSummary, _ := d.syncPlaidItem(ctx, plaidItemDBID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"accounts_linked": linked,
		"sync":           syncSummary,
	})
}

func (d *Domain) handlePlaidDeleteItem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid item id")
		return
	}
	_, _ = d.db.Exec(ctx, `UPDATE fin.accounts SET plaid_item_id = NULL, plaid_account_id = NULL WHERE plaid_item_id = $1`, id)
	_, err = d.db.Exec(ctx, `DELETE FROM fin.plaid_items WHERE id = $1`, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_id": id})
}

func (d *Domain) handlePlaidSync(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body, _ := decodeJSONMap(r)
	if targetID := mapOptInt64(body, "plaid_item_id"); targetID != nil && *targetID > 0 {
		res, err := d.syncPlaidItem(ctx, *targetID)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "results": []map[string]any{res}})
		return
	}

	results, err := d.syncAllPlaidItems(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "results": results})
}

func (d *Domain) handlePlaidSandboxFireWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := d.loadPlaidConfig(ctx)
	if cfg.Env != "sandbox" {
		writeErr(w, http.StatusBadRequest, "Sandbox test helper is only available in Sandbox mode")
		return
	}
	body, _ := decodeJSONMap(r)
	var itemDBID int64
	var encTok string
	if targetID := mapOptInt64(body, "plaid_item_id"); targetID != nil && *targetID > 0 {
		err := d.db.QueryRow(ctx, `SELECT id, access_token_enc FROM fin.plaid_items WHERE id = $1 AND env = 'sandbox'`, *targetID).Scan(&itemDBID, &encTok)
		if err != nil {
			writeErr(w, http.StatusNotFound, "Sandbox Plaid item not found")
			return
		}
	} else {
		err := d.db.QueryRow(ctx, `SELECT id, access_token_enc FROM fin.plaid_items WHERE env = 'sandbox' ORDER BY updated_at DESC LIMIT 1`).Scan(&itemDBID, &encTok)
		if err != nil {
			writeErr(w, http.StatusNotFound, "Connect a Sandbox bank account first to fire a test webhook")
			return
		}
	}

	tok, err := decryptAESGCM(encTok, d.secretKey)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	whResp, _, whErr := d.callPlaidAPI(ctx, cfg, "/sandbox/item/fire_webhook", map[string]any{
		"access_token": tok,
		"webhook_type": "TRANSACTIONS",
		"webhook_code": "SYNC_UPDATES_AVAILABLE",
	})
	syncRes, _ := d.syncPlaidItem(ctx, itemDBID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            whErr == nil,
		"webhook_fired": whErr == nil,
		"webhook_error": func() string { if whErr != nil { return whErr.Error() }; return "" }(),
		"plaid_response": whResp,
		"sync":          syncRes,
	})
}

func (d *Domain) handlePlaidWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	whType := strings.ToUpper(mapString(body, "webhook_type", ""))
	whCode := strings.ToUpper(mapString(body, "webhook_code", ""))
	itemID := mapString(body, "item_id", "")
	if itemID == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true})
		return
	}

	var dbID int64
	if err := d.db.QueryRow(ctx, `SELECT id FROM fin.plaid_items WHERE item_id = $1`, itemID).Scan(&dbID); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unknown_item": true})
		return
	}

	slog.Info("received Plaid webhook", "webhook_type", whType, "webhook_code", whCode, "plaid_item_db_id", dbID)

	switch {
	case whType == "TRANSACTIONS" && (whCode == "SYNC_UPDATES_AVAILABLE" || whCode == "DEFAULT_UPDATE" || whCode == "HISTORICAL_UPDATE" || whCode == "INITIAL_UPDATE"):
		go func(id int64) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			if _, sErr := d.syncPlaidItem(bgCtx, id); sErr != nil {
				slog.Warn("Plaid webhook sync failed", "plaid_item_db_id", id, "err", sErr)
			}
		}(dbID)
	case whType == "ITEM" && (whCode == "ERROR" || whCode == "PENDING_EXPIRATION" || whCode == "USER_PERMISSION_REVOKED"):
		_, _ = d.db.Exec(ctx, `
			UPDATE fin.plaid_items
			SET status = 'needs_reauth', error_message = $1, updated_at = NOW()
			WHERE id = $2
		`, whCode, dbID)
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) syncAllPlaidItems(ctx context.Context) ([]map[string]any, error) {
	rows, err := queryRowsMaps(ctx, d.db, `
		SELECT id FROM fin.plaid_items WHERE status IN ('active', 'error') ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	results := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		res, sErr := d.syncPlaidItem(ctx, toInt64(r["id"]))
		if sErr != nil {
			results = append(results, map[string]any{"plaid_item_id": toInt64(r["id"]), "error": sErr.Error()})
		} else {
			results = append(results, res)
		}
	}
	return results, nil
}

// syncPlaidItem executes cursor-based /transactions/sync for a single connected Plaid item,
// replaces pending transactions via pending_transaction_id, deduplicates against SimpleFIN history,
// updates posted/available/pending balances, and runs rules & budget reconciler.
func (d *Domain) syncPlaidItem(ctx context.Context, plaidItemDBID int64) (map[string]any, error) {
	cfg := d.loadPlaidConfig(ctx)
	var encTok, cursor, itemEnv, instName string
	err := d.db.QueryRow(ctx, `
		SELECT access_token_enc, COALESCE(sync_cursor, ''), env, institution_name
		FROM fin.plaid_items
		WHERE id = $1
	`, plaidItemDBID).Scan(&encTok, &cursor, &itemEnv, &instName)
	if err != nil {
		return nil, err
	}
	cfg.Env = itemEnv
	accessToken, err := decryptAESGCM(encTok, d.secretKey)
	if err != nil {
		return nil, err
	}

	// Build plaid_account_id -> fin.accounts.id lookup
	acctRows, err := queryRowsMaps(ctx, d.db, `
		SELECT id, plaid_account_id, account_type
		FROM fin.accounts
		WHERE plaid_item_id = $1 AND plaid_account_id IS NOT NULL AND plaid_account_id <> ''
	`, plaidItemDBID)
	if err != nil {
		return nil, err
	}
	acctByPlaid := make(map[string]int64, len(acctRows))
	for _, a := range acctRows {
		acctByPlaid[toString(a["plaid_account_id"])] = toInt64(a["id"])
	}

	addedCount, modifiedCount, removedCount := 0, 0, 0
	nextCursor := cursor
	hasMore := true
	pages := 0

	tx, err := d.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var syncedTxIDs []int64
	upsertPlaidTx := func(raw map[string]any) (bool, error) {
		pAcctID := toString(raw["account_id"])
		finAcctID, ok := acctByPlaid[pAcctID]
		if !ok {
			return false, nil
		}
		pTxID := toString(raw["transaction_id"])
		if pTxID == "" {
			return false, nil
		}
		pendingTxID := toString(raw["pending_transaction_id"])
		isPending := toBool(raw["pending"])
		amt := NormalizePlaidTxAmount(toFloat(raw["amount"]))
		dateStr := toString(raw["date"])
		if dateStr == "" {
			dateStr = toString(raw["authorized_date"])
		}
		dt := normalizeFlexibleDate(dateStr)
		merch := strings.TrimSpace(toString(raw["merchant_name"]))
		desc := strings.TrimSpace(toString(raw["name"]))
		if merch == "" {
			merch = desc
		}
		if desc == "" {
			desc = merch
		}
		rawBytes, _ := json.Marshal(raw)
		plaidCat := ""
		if pfc, ok := raw["personal_finance_category"].(map[string]any); ok {
			plaidCat = strings.TrimSpace(toString(pfc["primary"]))
		}
		if plaidCat == "" {
			if cats, ok := raw["category"].([]any); ok && len(cats) > 0 {
				plaidCat = strings.TrimSpace(toString(cats[0]))
			}
		}
		recordSourceTx := func(matchedID int64) {
			var mp *int64
			if matchedID > 0 {
				mp = &matchedID
				syncedTxIDs = append(syncedTxIDs, matchedID)
			}
			_ = upsertAccountSourceTransaction(ctx, tx, AccountSourceTxInput{
				AccountID:            finAcctID,
				Source:               "plaid",
				ExternalTxID:         pTxID,
				PostedDate:           dt,
				Amount:               amt,
				Description:          desc,
				MerchantName:         merch,
				Pending:              isPending,
				Category:             plaidCat,
				MatchedTransactionID: mp,
				RawPayload:           raw,
			})
		}

		// 1. Replace pending transaction in-place when posted transaction arrives
		if pendingTxID != "" {
			var replacedID int64
			uErr := tx.QueryRow(ctx, `
				UPDATE fin.transactions
				SET plaid_transaction_id = $1,
				    plaid_pending_transaction_id = $2,
				    posted_date = $3::date,
				    amount = $4,
				    merchant_name = CASE WHEN merchant_name = '' THEN $5 ELSE merchant_name END,
				    description = $6,
				    is_pending = $7,
				    raw_payload = $8::jsonb,
				    updated_at = NOW()
				WHERE account_id = $9 AND plaid_transaction_id = $2
				RETURNING id
			`, pTxID, pendingTxID, dt, amt, merch, desc, isPending, string(rawBytes), finAcctID).Scan(&replacedID)
			if uErr == nil && replacedID > 0 {
				recordSourceTx(replacedID)
				return false, nil
			}
		}

		// 2. Deduplicate against existing SimpleFIN / imported transaction (same account + ±2 days + same amount)
		var existingID int64
		dedupeErr := tx.QueryRow(ctx, `
			SELECT id FROM fin.transactions
			WHERE account_id = $1
			  AND (plaid_transaction_id IS NULL OR plaid_transaction_id = '')
			  AND ABS(amount - $2) < 0.01
			  AND ABS(posted_date - $3::date) <= 2
			ORDER BY ABS(posted_date - $3::date) ASC, id ASC
			LIMIT 1
		`, finAcctID, amt, dt).Scan(&existingID)
		if dedupeErr == nil && existingID > 0 {
			_, _ = tx.Exec(ctx, `
				UPDATE fin.transactions
				SET plaid_transaction_id = $1,
				    plaid_pending_transaction_id = NULLIF($2, ''),
				    is_pending = $3,
				    updated_at = NOW()
				WHERE id = $4
			`, pTxID, pendingTxID, isPending, existingID)
			recordSourceTx(existingID)
			return false, nil
		}

		// 3. Upsert by plaid_transaction_id
		var ledgerTxID int64
		var wasInserted bool
		err := tx.QueryRow(ctx, `
			INSERT INTO fin.transactions (
				account_id, external_id, plaid_transaction_id, plaid_pending_transaction_id,
				posted_date, amount, merchant_name, description, is_pending, source, raw_payload
			)
			VALUES ($1, $2, $2, NULLIF($3, ''), $4::date, $5, $6, $7, $8, 'plaid', $9::jsonb)
			ON CONFLICT (plaid_transaction_id) WHERE plaid_transaction_id IS NOT NULL AND plaid_transaction_id <> ''
			DO UPDATE SET
				posted_date = EXCLUDED.posted_date,
				amount = EXCLUDED.amount,
				merchant_name = CASE WHEN fin.transactions.merchant_name = '' THEN EXCLUDED.merchant_name ELSE fin.transactions.merchant_name END,
				description = EXCLUDED.description,
				is_pending = EXCLUDED.is_pending,
				raw_payload = EXCLUDED.raw_payload,
				updated_at = NOW()
			RETURNING id, (xmax = 0) AS was_inserted
		`, finAcctID, pTxID, pendingTxID, dt, amt, merch, desc, isPending, string(rawBytes)).Scan(&ledgerTxID, &wasInserted)
		if err == nil {
			recordSourceTx(ledgerTxID)
		}
		return wasInserted, err
	}

	for hasMore && pages < 25 {
		pages++
		syncReq := map[string]any{
			"access_token": accessToken,
			"count":        500,
		}
		if nextCursor != "" {
			syncReq["cursor"] = nextCursor
		}
		resp, _, callErr := d.callPlaidAPI(ctx, cfg, "/transactions/sync", syncReq)
		if callErr != nil {
			_, _ = d.db.Exec(ctx, `
				UPDATE fin.plaid_items SET status = 'error', error_message = $1, updated_at = NOW() WHERE id = $2
			`, truncateStr(callErr.Error(), 500), plaidItemDBID)
			return nil, callErr
		}

		if addedList, ok := resp["added"].([]any); ok {
			for _, raw := range addedList {
				if m, ok := raw.(map[string]any); ok {
					ins, uErr := upsertPlaidTx(m)
					if uErr == nil && ins {
						addedCount++
					}
				}
			}
		}
		if modList, ok := resp["modified"].([]any); ok {
			for _, raw := range modList {
				if m, ok := raw.(map[string]any); ok {
					if _, uErr := upsertPlaidTx(m); uErr == nil {
						modifiedCount++
					}
				}
			}
		}
		if remList, ok := resp["removed"].([]any); ok {
			for _, raw := range remList {
				if m, ok := raw.(map[string]any); ok {
					if pTxID := toString(m["transaction_id"]); pTxID != "" {
						if tag, dErr := tx.Exec(ctx, `DELETE FROM fin.transactions WHERE plaid_transaction_id = $1`, pTxID); dErr == nil && tag.RowsAffected() > 0 {
							removedCount++
						}
					}
				}
			}
		}

		// Update account posted & available balances returned alongside sync
		if accts, ok := resp["accounts"].([]any); ok {
			for _, raw := range accts {
				am, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				pAcctID := toString(am["account_id"])
				finAcctID, ok := acctByPlaid[pAcctID]
				if !ok {
					continue
				}
				bals, _ := am["balances"].(map[string]any)
				curBal := round2(toFloat(bals["current"]))
				var availArg any
				var availPtr *float64
				if bals["available"] != nil {
					av := round2(toFloat(bals["available"]))
					availArg = av
					availPtr = &av
				}
				_, _ = tx.Exec(ctx, `
					UPDATE fin.accounts
					SET current_balance = $1,
					    balance_current = $1,
					    available_balance = COALESCE($2, available_balance),
					    balance_available = COALESCE($2, balance_available),
					    balance_includes_pending = FALSE,
					    last_synced_at = NOW(),
					    updated_at = NOW()
					WHERE id = $3
				`, curBal, availArg, finAcctID)

				// Record Plaid source snapshot for unified Account Data Explorer
				_ = upsertAccountSourceSnapshot(ctx, tx, AccountSourceSnapshotInput{
					AccountID:              finAcctID,
					Source:                 "plaid",
					ExternalAccountID:      pAcctID,
					InstitutionName:        instName,
					AccountName:            toString(am["name"]),
					BalanceCurrent:         &curBal,
					BalanceAvailable:       availPtr,
					BalanceIncludesPending: false,
					RawPayload:             am,
				})
			}
		}

		nextCursor = toString(resp["next_cursor"])
		hasMore = toBool(resp["has_more"])
	}

	// Recompute pending_total for every account linked to this Plaid item (both fin.accounts & explorer snapshot)
	for _, finAcctID := range acctByPlaid {
		_, _ = tx.Exec(ctx, `
			UPDATE fin.accounts
			SET pending_total = COALESCE((
				SELECT SUM(ABS(amount)) FROM fin.transactions
				WHERE account_id = $1 AND is_pending = TRUE
			), 0),
			updated_at = NOW()
			WHERE id = $1
		`, finAcctID)
		refreshSourceSnapshotPendingTotal(ctx, tx, finAcctID, "plaid")
	}

	_, err = tx.Exec(ctx, `
		UPDATE fin.plaid_items
		SET sync_cursor = $1,
		    last_synced_at = NOW(),
		    status = 'active',
		    error_message = '',
		    updated_at = NOW()
		WHERE id = $2
	`, nextCursor, plaidItemDBID)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	// Run auto-categorization & recurring bill auto-matcher asynchronously/inline
	if addedCount > 0 || modifiedCount > 0 {
		_, _ = d.reconcileTransactionsAndRules(ctx)
	}
	// Evaluate transaction automation flows on newly synced/updated transactions
	// (strict 7-day lookback guard & per-(flow, tx) dedup prevent historical backfill spam)
	if len(syncedTxIDs) > 0 {
		d.EvaluateTransactionFlows(ctx, nil, syncedTxIDs)
	}

	return map[string]any{
		"plaid_item_id":    plaidItemDBID,
		"institution_name": instName,
		"env":              itemEnv,
		"added":            addedCount,
		"modified":         modifiedCount,
		"removed":          removedCount,
		"pages":            pages,
	}, nil
}

// reconcileTransactionsAndRules runs categorization rules & budget bill matching after Plaid sync.
func (d *Domain) reconcileTransactionsAndRules(ctx context.Context) (int, error) {
	_, err := d.runReconciler(ctx)
	return 0, err
}

// ---------------------------------------------------------------------------
// Admin-Only Plaid Item Token Backup & Idempotent Restore
// (Protects the 10 lifetime Production Item slots across DB/container rebuilds)
// ---------------------------------------------------------------------------

// PlaidRecoveryAccount captures a linked account mapping inside a recovery backup.
type PlaidRecoveryAccount struct {
	PlaidAccountID   string   `json:"plaid_account_id"`
	AccountCode      string   `json:"account_code,omitempty"`
	AccountName      string   `json:"account_name"`
	AccountType      string   `json:"account_type,omitempty"`
	LastFour         string   `json:"last_four,omitempty"`
	Visibility       string   `json:"visibility"`
	OwnerEmail       string   `json:"owner_email,omitempty"`
	CurrentBalance   float64  `json:"current_balance,omitempty"`
	AvailableBalance *float64 `json:"available_balance,omitempty"`
	IsAsset          *bool    `json:"is_asset,omitempty"`
}

// PlaidRecoveryItem captures a single Plaid Item & its decrypted access_token for offline vault backup.
type PlaidRecoveryItem struct {
	Environment     string                 `json:"environment"` // "sandbox" | "production"
	ItemID          string                 `json:"item_id"`
	AccessToken     string                 `json:"access_token"`
	InstitutionID   string                 `json:"institution_id"`
	InstitutionName string                 `json:"institution_name"`
	SyncCursor      string                 `json:"sync_cursor"`
	Status          string                 `json:"status,omitempty"`
	OwnerEmail      string                 `json:"owner_email,omitempty"`
	Accounts        []PlaidRecoveryAccount `json:"accounts"`
}

// PlaidRecoveryBundle is the portable JSON format exported/restored by admins or PLAID_RECOVERY_JSON/FILE.
type PlaidRecoveryBundle struct {
	Version    int                 `json:"version"`
	ExportedAt string              `json:"exported_at"`
	Items      []PlaidRecoveryItem `json:"items"`
}

// ParsePlaidRecoveryBundle validates and normalizes a recovery JSON payload (idempotently deduplicating item_ids).
func ParsePlaidRecoveryBundle(raw []byte) (PlaidRecoveryBundle, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return PlaidRecoveryBundle{}, errors.New("recovery JSON is empty")
	}
	var bundle PlaidRecoveryBundle
	if err := json.Unmarshal(trimmed, &bundle); err != nil {
		return PlaidRecoveryBundle{}, fmt.Errorf("invalid recovery JSON: %w", err)
	}
	if len(bundle.Items) == 0 {
		return PlaidRecoveryBundle{}, errors.New("recovery JSON contains zero Plaid items")
	}

	seen := make(map[string]int, len(bundle.Items))
	normalized := make([]PlaidRecoveryItem, 0, len(bundle.Items))
	for _, it := range bundle.Items {
		it.ItemID = strings.TrimSpace(it.ItemID)
		it.AccessToken = strings.TrimSpace(it.AccessToken)
		if it.ItemID == "" || it.AccessToken == "" {
			return PlaidRecoveryBundle{}, errors.New("each recovery item must include non-empty item_id and access_token")
		}
		env := strings.ToLower(strings.TrimSpace(it.Environment))
		if env != "production" {
			env = "sandbox"
		}
		it.Environment = env
		it.InstitutionID = strings.TrimSpace(it.InstitutionID)
		it.InstitutionName = strings.TrimSpace(it.InstitutionName)
		if it.InstitutionName == "" {
			it.InstitutionName = "Plaid Institution"
		}
		it.OwnerEmail = strings.ToLower(strings.TrimSpace(it.OwnerEmail))
		st := strings.ToLower(strings.TrimSpace(it.Status))
		if st != "active" && st != "needs_reauth" && st != "error" {
			st = "active"
		}
		it.Status = st

		cleanAccts := make([]PlaidRecoveryAccount, 0, len(it.Accounts))
		seenAcct := make(map[string]bool, len(it.Accounts))
		for _, a := range it.Accounts {
			a.PlaidAccountID = strings.TrimSpace(a.PlaidAccountID)
			if a.PlaidAccountID == "" || seenAcct[a.PlaidAccountID] {
				continue
			}
			seenAcct[a.PlaidAccountID] = true
			a.AccountName = strings.TrimSpace(a.AccountName)
			if a.AccountName == "" {
				a.AccountName = it.InstitutionName + " Account"
			}
			a.OwnerEmail = strings.ToLower(strings.TrimSpace(a.OwnerEmail))
			vis := strings.ToLower(strings.TrimSpace(a.Visibility))
			if vis == "private" {
				vis = VisibilityBalanceOnly
			}
			if !IsValidAccountVisibility(vis) {
				vis = VisibilityFull
			}
			a.Visibility = vis
			cleanAccts = append(cleanAccts, a)
		}
		it.Accounts = cleanAccts

		if idx, dup := seen[it.ItemID]; dup {
			normalized[idx] = it
		} else {
			seen[it.ItemID] = len(normalized)
			normalized = append(normalized, it)
		}
	}

	if bundle.Version <= 0 {
		bundle.Version = 1
	}
	bundle.Items = normalized
	return bundle, nil
}

func (d *Domain) handlePlaidExportItems(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := queryRowsMaps(ctx, d.db, `
		SELECT p.id, p.item_id, p.access_token_enc, p.institution_id, p.institution_name,
		       p.env, p.sync_cursor, p.status, COALESCE(u.email, '') AS owner_email
		FROM fin.plaid_items p
		LEFT JOIN auth.users u ON u.id = p.owner_user_id
		WHERE p.status <> 'disconnected'
		ORDER BY p.id ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	acctRows, err := queryRowsMaps(ctx, d.db, `
		SELECT a.plaid_item_id, a.plaid_account_id, a.code, a.name, a.account_type,
		       COALESCE(a.last_four, '') AS last_four,
		       COALESCE(a.visibility, 'full') AS visibility,
		       COALESCE(a.balance_current, a.current_balance, 0) AS current_balance,
		       COALESCE(a.balance_available, a.available_balance) AS available_balance,
		       a.is_asset,
		       COALESCE(u.email, '') AS owner_email
		FROM fin.accounts a
		LEFT JOIN auth.users u ON u.id = a.owner_user_id
		WHERE a.plaid_item_id IS NOT NULL
		  AND a.plaid_account_id IS NOT NULL
		  AND a.plaid_account_id <> ''
		ORDER BY a.id ASC
	`)
	if err != nil {
		acctRows = nil
	}

	acctsByItem := make(map[int64][]PlaidRecoveryAccount)
	for _, a := range acctRows {
		pid := toInt64(a["plaid_item_id"])
		isAssetVal := toBool(a["is_asset"])
		var availPtr *float64
		if a["available_balance"] != nil {
			v := round2(toFloat(a["available_balance"]))
			availPtr = &v
		}
		acctsByItem[pid] = append(acctsByItem[pid], PlaidRecoveryAccount{
			PlaidAccountID:   toString(a["plaid_account_id"]),
			AccountCode:      toString(a["code"]),
			AccountName:      toString(a["name"]),
			AccountType:      toString(a["account_type"]),
			LastFour:         toString(a["last_four"]),
			Visibility:       toString(a["visibility"]),
			OwnerEmail:       strings.ToLower(strings.TrimSpace(toString(a["owner_email"]))),
			CurrentBalance:   round2(toFloat(a["current_balance"])),
			AvailableBalance: availPtr,
			IsAsset:          &isAssetVal,
		})
	}

	bundle := PlaidRecoveryBundle{
		Version:    1,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Items:      make([]PlaidRecoveryItem, 0, len(rows)),
	}
	for _, row := range rows {
		tok, decErr := decryptAESGCM(toString(row["access_token_enc"]), d.secretKey)
		if decErr != nil {
			writeErr(w, http.StatusInternalServerError, "Failed to decrypt a stored Plaid item token")
			return
		}
		pid := toInt64(row["id"])
		accts := acctsByItem[pid]
		if accts == nil {
			accts = []PlaidRecoveryAccount{}
		}
		bundle.Items = append(bundle.Items, PlaidRecoveryItem{
			Environment:     toString(row["env"]),
			ItemID:          toString(row["item_id"]),
			AccessToken:     tok,
			InstitutionID:   toString(row["institution_id"]),
			InstitutionName: toString(row["institution_name"]),
			SyncCursor:      toString(row["sync_cursor"]),
			Status:          toString(row["status"]),
			OwnerEmail:      strings.ToLower(strings.TrimSpace(toString(row["owner_email"]))),
			Accounts:        accts,
		})
	}

	filename := fmt.Sprintf("plaid-items-recovery-%s.json", time.Now().UTC().Format("2006-01-02"))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(bundle)
}

func (d *Domain) handlePlaidRestoreItems(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Failed to read request body")
		return
	}
	bundle, err := ParsePlaidRecoveryBundle(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	itemsRestored, acctsRestored, err := d.restorePlaidRecoveryBundle(r.Context(), bundle)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"items_restored":    itemsRestored,
		"accounts_restored": acctsRestored,
	})
}

func (d *Domain) restorePlaidRecoveryBundle(ctx context.Context, bundle PlaidRecoveryBundle) (int, int, error) {
	if d.db == nil {
		return 0, 0, errors.New("database unavailable")
	}

	resolveOwnerAndHousehold := func(email string) (any, any) {
		e := strings.ToLower(strings.TrimSpace(email))
		if e == "" {
			return nil, nil
		}
		var uid string
		if err := d.db.QueryRow(ctx, `SELECT id::text FROM auth.users WHERE LOWER(email) = LOWER($1) LIMIT 1`, e).Scan(&uid); err != nil || uid == "" {
			return nil, nil
		}
		var hhID int64
		if err := d.db.QueryRow(ctx, `
			SELECT household_id FROM fin.household_members
			WHERE user_id::text = $1 AND status = 'active'
			ORDER BY id ASC LIMIT 1
		`, uid).Scan(&hhID); err == nil && hhID > 0 {
			return uid, hhID
		}
		return uid, nil
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	itemsRestored := 0
	acctsRestored := 0
	for _, it := range bundle.Items {
		encTok, encErr := encryptAESGCM(it.AccessToken, d.secretKey)
		if encErr != nil {
			return 0, 0, fmt.Errorf("encrypt access token: %w", encErr)
		}
		itemOwnerArg, itemHHArg := resolveOwnerAndHousehold(it.OwnerEmail)

		var itemDBID int64
		err := tx.QueryRow(ctx, `
			INSERT INTO fin.plaid_items (
				owner_user_id, item_id, access_token_enc, institution_id, institution_name,
				env, sync_cursor, status, error_message
			)
			VALUES (NULLIF($1, '')::uuid, $2, $3, $4, $5, $6, $7, $8, '')
			ON CONFLICT (item_id) DO UPDATE SET
				access_token_enc = EXCLUDED.access_token_enc,
				institution_id = COALESCE(NULLIF(EXCLUDED.institution_id, ''), fin.plaid_items.institution_id),
				institution_name = COALESCE(NULLIF(EXCLUDED.institution_name, ''), fin.plaid_items.institution_name),
				env = EXCLUDED.env,
				sync_cursor = COALESCE(NULLIF(EXCLUDED.sync_cursor, ''), fin.plaid_items.sync_cursor),
				owner_user_id = COALESCE(fin.plaid_items.owner_user_id, EXCLUDED.owner_user_id),
				status = 'active',
				error_message = '',
				updated_at = NOW()
			RETURNING id
		`, toString(itemOwnerArg), it.ItemID, encTok, it.InstitutionID, it.InstitutionName, it.Environment, it.SyncCursor, it.Status).Scan(&itemDBID)
		if err != nil {
			return 0, 0, err
		}
		itemsRestored++

		var instDBID int64
		_ = tx.QueryRow(ctx, `
			INSERT INTO fin.institutions (name, provider)
			VALUES ($1, 'manual')
			ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
			RETURNING id
		`, it.InstitutionName).Scan(&instDBID)
		var instArg any
		if instDBID > 0 {
			instArg = instDBID
		}

		for _, a := range it.Accounts {
			acctOwnerArg, acctHHArg := resolveOwnerAndHousehold(a.OwnerEmail)
			if acctOwnerArg == nil {
				acctOwnerArg = itemOwnerArg
			}
			if acctHHArg == nil {
				acctHHArg = itemHHArg
			}
			acctType := strings.TrimSpace(a.AccountType)
			if acctType == "" {
				acctType = "checking"
			}
			isAsset := !alLiabilityAccountTypes[acctType]
			if a.IsAsset != nil {
				isAsset = *a.IsAsset
			}
			code := strings.ToUpper(strings.TrimSpace(a.AccountCode))
			if code == "" {
				base := strings.ToUpper(reBadNameChars.ReplaceAllString(a.AccountName, ""))
				base = strings.ReplaceAll(base, " ", "")
				if len(base) > 10 {
					base = base[:10]
				}
				suffix := sanitizeLastFour(a.LastFour)
				if suffix == "" && len(a.PlaidAccountID) >= 4 {
					suffix = strings.ToUpper(a.PlaidAccountID[len(a.PlaidAccountID)-4:])
				}
				code = fmt.Sprintf("PL-%s-%s", base, suffix)
			}
			var availArg any
			if a.AvailableBalance != nil {
				availArg = round2(*a.AvailableBalance)
			}
			_, aErr := tx.Exec(ctx, `
				INSERT INTO fin.accounts (
					institution_id, code, name, account_type, last_four,
					current_balance, available_balance, balance_current, balance_available,
					balance_includes_pending, is_asset, include_in_net_worth, is_active, is_archived,
					owner_user_id, household_id, visibility, plaid_item_id, plaid_account_id
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $6, $7, FALSE, $8, TRUE, TRUE, FALSE,
				        NULLIF($9, '')::uuid, $10, $11, $12, $13)
				ON CONFLICT (plaid_account_id) WHERE plaid_account_id IS NOT NULL AND plaid_account_id <> ''
				DO UPDATE SET
					plaid_item_id = EXCLUDED.plaid_item_id,
					owner_user_id = COALESCE(fin.accounts.owner_user_id, EXCLUDED.owner_user_id),
					household_id = COALESCE(fin.accounts.household_id, EXCLUDED.household_id),
					visibility = EXCLUDED.visibility,
					is_active = TRUE,
					is_archived = FALSE,
					updated_at = NOW()
			`, instArg, code, a.AccountName, acctType, sanitizeLastFour(a.LastFour),
				round2(a.CurrentBalance), availArg, isAsset,
				toString(acctOwnerArg), acctHHArg, a.Visibility, itemDBID, a.PlaidAccountID)
			if aErr != nil {
				return 0, 0, aErr
			}
			acctsRestored++
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return itemsRestored, acctsRestored, nil
}

// restorePlaidFromEnvIfConfigured supports zero-touch container disaster recovery via
// PLAID_RECOVERY_JSON or PLAID_RECOVERY_FILE without ever logging access tokens.
func (d *Domain) restorePlaidFromEnvIfConfigured(ctx context.Context) {
	if d.db == nil {
		return
	}
	rawStr := strings.TrimSpace(os.Getenv("PLAID_RECOVERY_JSON"))
	if rawStr == "" {
		if path := strings.TrimSpace(os.Getenv("PLAID_RECOVERY_FILE")); path != "" {
			b, err := os.ReadFile(path)
			if err != nil {
				d.logger.Warn("plaid recovery file unreadable", "path", path, "err", err)
				return
			}
			rawStr = string(b)
		}
	}
	if rawStr == "" {
		return
	}
	bundle, err := ParsePlaidRecoveryBundle([]byte(rawStr))
	if err != nil {
		d.logger.Warn("plaid startup recovery payload invalid", "err", err)
		return
	}
	itemsN, acctsN, err := d.restorePlaidRecoveryBundle(ctx, bundle)
	if err != nil {
		d.logger.Warn("plaid startup recovery failed", "err", err)
		return
	}
	d.logger.Info("plaid startup recovery completed", "items_restored", itemsN, "accounts_restored", acctsN)
}
