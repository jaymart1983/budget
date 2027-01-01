package domain

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var alLiabilityAccountTypes = map[string]bool{
	"credit_card": true,
	"mortgage":    true,
	"loan":        true,
}

var alValidTxSources = map[string]bool{
	"simplefin": true,
	"csv":       true,
	"ofx":       true,
	"manual":    true,
	"receipt":   true,
}

var alValidCategoryKinds = map[string]bool{
	"income":        true,
	"expense":       true,
	"transfer":      true,
	"savings":       true,
	"debt":          true,
	"reimbursement": true,
}

func isProtectedSystemCategory(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "Uncategorized")
}

var (
	alStmtTrnRE         = regexp.MustCompile(`(?is)<STMTTRN>(.*?)</STMTTRN>`)
	alDecimalRE         = regexp.MustCompile(`^[+-]?\d+(?:\.\d+)?$`)
	alMultiSpaceRE      = regexp.MustCompile(`\s+`)
	alMerchantStoreIDRE = regexp.MustCompile(`[#*]\s*\d+`)
	alMerchantNoiseRE   = regexp.MustCompile(`\b(inc|llc|corp|co|store|pos|debit|purchase|card|ach|web|pmt)\b`)
	alNonAlnumSpaceRE   = regexp.MustCompile(`[^a-z0-9\s]+`)
)

// registerAccountAndLedgerRoutes mounts Accounts, Autopay, Categories, Transactions,
// Categorization Rules, Receipts, CSV/OFX Importers, and Dashboard Summary routes.
func (d *Domain) registerAccountAndLedgerRoutes(mux *http.ServeMux) {
	// Accounts
	mux.Handle("GET /api/accounts", d.authWrap(d.handleListAccounts))
	mux.Handle("POST /api/accounts", d.authWrap(d.handleCreateAccount))
	mux.Handle("GET /api/accounts/{id}/holdings", d.authWrap(d.handleGetAccountHoldings))
	mux.Handle("PATCH /api/accounts/{id}", d.authWrap(d.handleUpdateAccount))
	mux.Handle("DELETE /api/accounts/{id}", d.authWrap(d.handleDeactivateAccount))
	mux.Handle("POST /api/accounts/{id}/restore", d.authWrap(d.handleRestoreAccount))

	// Categories
	mux.Handle("GET /api/categories", d.authWrap(d.handleListCategories))
	mux.Handle("POST /api/categories", d.authWrap(d.handleCreateCategory))
	mux.Handle("PATCH /api/categories/{id}", d.authWrap(d.handleUpdateCategory))
	mux.Handle("DELETE /api/categories/{id}", d.authWrap(d.handleDeleteCategory))

	// Transactions & Splits
	mux.Handle("GET /api/transactions", d.authWrap(d.handleListTransactions))
	mux.Handle("POST /api/transactions", d.authWrap(d.handleCreateTransaction))
	mux.Handle("PATCH /api/transactions/{id}", d.authWrap(d.handleUpdateTransaction))
	mux.Handle("DELETE /api/transactions/{id}", d.authWrap(d.handleDeleteTransaction))
	mux.Handle("POST /api/transactions/{id}/splits", d.authWrap(d.handleSaveTransactionSplits))

	// Categorization Rules
	mux.Handle("GET /api/rules", d.authWrap(d.handleListRules))
	mux.Handle("POST /api/rules", d.authWrap(d.handleCreateRule))
	mux.Handle("PATCH /api/rules/{id}", d.authWrap(d.handleUpdateRule))
	mux.Handle("DELETE /api/rules/{id}", d.authWrap(d.handleDeleteRule))
	mux.Handle("POST /api/rules/apply", d.authWrap(d.handleApplyRules))

	// Receipts
	mux.Handle("GET /api/receipts", d.authWrap(d.handleListReceipts))
	mux.Handle("GET /api/receipts/items/search", d.authWrap(d.handleSearchReceiptItems))
	mux.Handle("GET /api/receipts/{id}", d.authWrap(d.handleGetReceipt))
	mux.Handle("POST /api/receipts", d.authWrap(d.handleCreateReceipt))
	mux.Handle("POST /api/receipts/upload", d.authWrap(d.handleUploadReceipt))
	mux.Handle("DELETE /api/receipts/{id}", d.authWrap(d.handleDeleteReceipt))
	mux.Handle("POST /api/receipts/{id}/match", d.authWrap(d.handleMatchReceipt))

	// CSV / OFX Importers
	mux.Handle("POST /api/imports/csv", d.authWrap(d.handleImportCSVOrOFX))
	mux.Handle("POST /api/imports/ofx", d.authWrap(d.handleImportCSVOrOFX))

	// Dashboard
	mux.Handle("GET /api/dashboard/summary", d.authWrap(d.handleGetDashboard))
}

// ---------------------------------------------------------------------------
// Local DB, JSON & math helpers
// ---------------------------------------------------------------------------

func alTxQueryRowsMaps(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]map[string]any, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectRowMaps(rows)
}

func alTxQueryRowMap(ctx context.Context, tx pgx.Tx, sql string, args ...any) (map[string]any, error) {
	list, err := alTxQueryRowsMaps(ctx, tx, sql, args...)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, pgx.ErrNoRows
	}
	return list[0], nil
}

func alIsUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate key") || strings.Contains(msg, "unique")
}

func alNextMonthStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

func alTodayUTC() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

func alParseFlexFloat(raw json.RawMessage) (float64, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false, nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return f, true, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false, nil
		}
		v, err := alParseDecimalString(s)
		if err != nil {
			return 0, false, err
		}
		return v, true, nil
	}
	return 0, false, errors.New("invalid numeric value")
}

func alParseFlexInt64(raw json.RawMessage) (int64, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false, nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, true, nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int64(f), true, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false, nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false, err
		}
		return v, true, nil
	}
	return 0, false, errors.New("invalid integer value")
}

func alParseFlexBool(raw json.RawMessage) (bool, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false, false, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, true, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		sl := strings.ToLower(strings.TrimSpace(s))
		return sl == "true" || sl == "1" || sl == "yes", true, nil
	}
	return false, false, errors.New("invalid boolean value")
}

func alParseFlexString(raw json.RawMessage) (string, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", false, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true, nil
	}
	return "", false, errors.New("invalid string value")
}

func alParseDecimalString(raw string) (float64, error) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.ReplaceAll(cleaned, "$", "")
	cleaned = strings.ReplaceAll(cleaned, ",", "")
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	if strings.HasPrefix(cleaned, "(") && strings.HasSuffix(cleaned, ")") {
		cleaned = "-" + cleaned[1:len(cleaned)-1]
	}
	if cleaned == "" {
		return 0, errors.New("empty numeric value")
	}
	return strconv.ParseFloat(cleaned, 64)
}

func alLooksLikeDecimal(raw string) bool {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.ReplaceAll(cleaned, "$", "")
	cleaned = strings.ReplaceAll(cleaned, ",", "")
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	if strings.HasPrefix(cleaned, "(") && strings.HasSuffix(cleaned, ")") {
		cleaned = "-" + cleaned[1:len(cleaned)-1]
	}
	if cleaned == "" {
		return false
	}
	return alDecimalRE.MatchString(cleaned)
}

func alDecodeRawMap(r *http.Request) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := decodeJSON(r, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	return m, nil
}

// ---------------------------------------------------------------------------
// 1. Accounts & Autopay
// ---------------------------------------------------------------------------

func (d *Domain) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	uid := scope.UserID
	hhID := scope.HouseholdID
	includePhysical := queryBool(r, "include_physical")

	physFilter := ""
	if !includePhysical {
		physFilter = `
		  AND a.account_type NOT IN ('real_estate', 'vehicle')
		  AND NOT EXISTS (SELECT 1 FROM fin.asset_profiles ap WHERE ap.account_id = a.id)`
	}

	visPred := accountVisibleSQL("a", "$1", "$2")

	accounts, err := queryRowsMaps(ctx, d.db, `
		SELECT a.*,
		       COALESCE(i.name, 'Manual') AS institution_name,
		       COALESCE(i.provider, 'manual') AS institution_provider
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = TRUE AND `+visPred+physFilter+`
		ORDER BY a.is_asset DESC, a.account_type, a.name
	`, uid, hhID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	holdings, err := queryRowsMaps(ctx, d.db, `
		SELECT h.*, a.name AS account_name, a.code AS account_code
		FROM fin.holdings h
		JOIN fin.accounts a ON a.id = h.account_id
		WHERE a.is_active = TRUE AND `+visPred+physFilter+`
		ORDER BY h.market_value DESC
	`, uid, hhID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	hiddenAccounts, err := queryRowsMaps(ctx, d.db, `
		SELECT a.*,
		       COALESCE(i.name, 'Manual') AS institution_name,
		       COALESCE(i.provider, 'manual') AS institution_provider
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = FALSE AND `+visPred+physFilter+`
		ORDER BY COALESCE(i.name, 'Manual'), a.name
	`, uid, hhID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	history, err := queryRowsMaps(ctx, d.db, `
		SELECT
			s.snapshot_date AS date,
			COALESCE(SUM(CASE WHEN a.is_asset THEN s.balance ELSE 0 END), 0) AS assets,
			COALESCE(SUM(CASE WHEN NOT a.is_asset THEN ABS(s.balance) ELSE 0 END), 0) AS liabilities,
			COALESCE(SUM(CASE WHEN a.is_asset THEN s.balance ELSE -ABS(s.balance) END), 0) AS net_worth
		FROM fin.account_balance_snapshots s
		JOIN fin.accounts a ON a.id = s.account_id
		WHERE a.is_active = TRUE AND a.include_in_net_worth = TRUE AND `+visPred+`
		GROUP BY s.snapshot_date
		ORDER BY s.snapshot_date ASC
		LIMIT 180
	`, uid, hhID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	byAcctHoldings := make(map[int64][]map[string]any)
	for _, h := range holdings {
		aid := toInt64(h["account_id"])
		byAcctHoldings[aid] = append(byAcctHoldings[aid], h)
	}
	attachAccountMeta := func(a map[string]any) {
		vis := strings.TrimSpace(toString(a["visibility"]))
		if vis == "" {
			vis = "full"
		}
		ownerID := strings.TrimSpace(toString(a["owner_user_id"]))
		a["visibility"] = vis
		a["is_owner"] = ownerID == "" || ownerID == uid
		a["transactions_hidden"] = !CanUserViewAccountTransactions(vis, ownerID, uid)
		isSF, isPlaid, connectedSources := ComputeAccountConnectedSources(a)
		a["is_simplefin"] = isSF
		a["is_plaid"] = isPlaid
		a["connected_sources"] = connectedSources
		a["has_explorer"] = len(connectedSources) > 0

		posted := round2(toFloat(a["current_balance"]))
		if a["balance_current"] != nil {
			posted = round2(toFloat(a["balance_current"]))
		}
		var availPtr *float64
		if a["balance_available"] != nil {
			v := round2(toFloat(a["balance_available"]))
			availPtr = &v
		} else if a["available_balance"] != nil {
			v := round2(toFloat(a["available_balance"]))
			availPtr = &v
		}
		pendingTotal := round2(toFloat(a["pending_total"]))
		includesPending := toBool(a["balance_includes_pending"])
		a["balance_clarity"] = ComputePendingDisplaySummary(posted, availPtr, pendingTotal, includesPending)
	}
	for _, a := range accounts {
		aid := toInt64(a["id"])
		if list, ok := byAcctHoldings[aid]; ok {
			a["holdings"] = list
		} else {
			a["holdings"] = []map[string]any{}
		}
		a["is_hidden"] = !toBool(a["is_active"])
		attachAccountMeta(a)
	}
	for _, a := range hiddenAccounts {
		a["is_hidden"] = !toBool(a["is_active"])
		a["balance_abs"] = round2(math.Abs(toFloat(a["current_balance"])))
		a["is_synced"] = strings.TrimSpace(toString(a["external_id"])) != "" || toString(a["institution_provider"]) == "simplefin" || a["plaid_item_id"] != nil
		attachAccountMeta(a)
	}

	summary, physAssets, err := d.enrichFinancialAccounts(ctx, accounts)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":             accounts,
		"accounts":          accounts,
		"hidden_accounts":   hiddenAccounts,
		"holdings":          holdings,
		"net_worth_history": history,
		"summary":           summary,
		"physical_assets":   physAssets,
	})
}

func (d *Domain) handleGetAccountHoldings(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account id")
		return
	}
	rows, err := queryRowsMaps(r.Context(), d.db, `
		SELECT * FROM fin.holdings WHERE account_id = $1 ORDER BY market_value DESC
	`, accountID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": rows, "holdings": rows})
}

func (d *Domain) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	code, _, _ := alParseFlexString(raw["code"])
	code = strings.ToUpper(strings.TrimSpace(code))
	name, _, _ := alParseFlexString(raw["name"])
	name = strings.TrimSpace(name)
	if code == "" || len(code) > 40 {
		writeErr(w, http.StatusBadRequest, "code must be between 1 and 40 characters")
		return
	}
	if name == "" || len(name) > 120 {
		writeErr(w, http.StatusBadRequest, "name must be between 1 and 120 characters")
		return
	}

	instName, _, _ := alParseFlexString(raw["institution_name"])
	instName = strings.TrimSpace(instName)
	if instName == "" {
		instName = "Manual"
	}
	acctType, _, _ := alParseFlexString(raw["account_type"])
	acctType = strings.TrimSpace(acctType)
	if acctType == "" {
		acctType = "checking"
	}

	curBal, _, err := alParseFlexFloat(raw["current_balance"])
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid current_balance")
		return
	}
	var availBal any
	if v, ok, err := alParseFlexFloat(raw["available_balance"]); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid available_balance")
		return
	} else if ok {
		availBal = round2(v)
	}
	var creditLimit any
	if v, ok, err := alParseFlexFloat(raw["credit_limit"]); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid credit_limit")
		return
	} else if ok {
		creditLimit = round2(v)
	}
	var interestRate any
	if v, ok, err := alParseFlexFloat(raw["interest_rate"]); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid interest_rate")
		return
	} else if ok {
		interestRate = v
	}

	isAsset := !alLiabilityAccountTypes[acctType]
	if v, ok, err := alParseFlexBool(raw["is_asset"]); err == nil && ok {
		isAsset = v
	}
	includeNW := true
	if v, ok, err := alParseFlexBool(raw["include_in_net_worth"]); err == nil && ok {
		includeNW = v
	}
	isActive := true
	if v, ok, err := alParseFlexBool(raw["is_active"]); err == nil && ok {
		isActive = v
	} else if hv, hok, err := alParseFlexBool(raw["is_hidden"]); err == nil && hok {
		isActive = !hv
	}
	notes, _, _ := alParseFlexString(raw["notes"])
	notes = strings.TrimSpace(notes)
	lastFourRaw, _, _ := alParseFlexString(raw["last_four"])
	lastFour := sanitizeLastFour(lastFourRaw)
	var linkedAssetID *int64
	if lid, ok, err := alParseFlexInt64(raw["linked_asset_id"]); err == nil && ok && lid > 0 {
		linkedAssetID = &lid
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var instID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO fin.institutions (name, provider)
		VALUES ($1, 'manual')
		ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
		RETURNING id
	`, instName).Scan(&instID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	visibility := "full"
	if v, ok, err := alParseFlexString(raw["visibility"]); err == nil && ok {
		v = strings.ToLower(strings.TrimSpace(v))
		if !validAccountVisibilities[v] {
			writeErr(w, http.StatusBadRequest, "visibility must be 'full', 'obfuscated', or 'balance_only'")
			return
		}
		visibility = v
	}
	scope := d.resolveUserHouseholdScope(r.Context())
	var hhArg any
	if scope.HouseholdID > 0 {
		hhArg = scope.HouseholdID
	}

	acct, err := alTxQueryRowMap(ctx, tx, `
		INSERT INTO fin.accounts (
			institution_id, code, name, account_type, last_four, current_balance,
			available_balance, credit_limit, interest_rate,
			is_asset, include_in_net_worth, is_active, notes,
			owner_user_id, household_id, visibility
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NULLIF($14, '')::uuid, $15, $16)
		RETURNING *
	`, instID, code, name, acctType, lastFour, round2(curBal), availBal, creditLimit, interestRate, isAsset, includeNW, isActive, notes, scope.UserID, hhArg, visibility)
	if err != nil {
		if alIsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, fmt.Sprintf("Account short code '%s' is already in use.", code))
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	acctID := toInt64(acct["id"])
	if linkedAssetID != nil {
		if err := syncAccountAssetLinkTx(ctx, tx, acctID, linkedAssetID, "", ""); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		acct["linked_asset_id"] = *linkedAssetID
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, available_balance, source)
		VALUES ($1, CURRENT_DATE, $2, $3, 'manual')
		ON CONFLICT (account_id, snapshot_date)
		DO UPDATE SET balance = EXCLUDED.balance, available_balance = EXCLUDED.available_balance
	`, acctID, round2(curBal), availBal)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	acct["is_hidden"] = !toBool(acct["is_active"])
	writeJSON(w, http.StatusCreated, map[string]any{"account": acct})
}

func (d *Domain) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account id")
		return
	}
	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	sets := make([]string, 0, len(raw)+1)
	args := make([]any, 0, len(raw)+1)
	addSet := func(col string, val any) {
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}

	var updatedCode string
	var hasUpdatedCode bool
	var updatedBal float64
	var hasUpdatedBal bool
	var hasAccountType bool
	var updatedType string
	_, hasExplicitIsAsset := raw["is_asset"]

	if v, ok, err := alParseFlexString(raw["code"]); err == nil && ok {
		v = strings.ToUpper(strings.TrimSpace(v))
		if v == "" || len(v) > 40 {
			writeErr(w, http.StatusBadRequest, "code must be between 1 and 40 characters")
			return
		}
		addSet("code", v)
		updatedCode = v
		hasUpdatedCode = true
	}
	if v, ok, err := alParseFlexString(raw["name"]); err == nil && ok {
		addSet("name", strings.TrimSpace(v))
	}
	if v, ok, err := alParseFlexString(raw["account_type"]); err == nil && ok {
		v = strings.TrimSpace(v)
		addSet("account_type", v)
		hasAccountType = true
		updatedType = v
	}
	if v, ok, err := alParseFlexFloat(raw["current_balance"]); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid current_balance")
		return
	} else if ok {
		updatedBal = round2(v)
		hasUpdatedBal = true
		addSet("current_balance", updatedBal)
	}
	if v, ok, err := alParseFlexFloat(raw["available_balance"]); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid available_balance")
		return
	} else if ok {
		addSet("available_balance", round2(v))
	}
	if v, ok, err := alParseFlexFloat(raw["credit_limit"]); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid credit_limit")
		return
	} else if ok {
		addSet("credit_limit", round2(v))
	}
	if v, ok, err := alParseFlexFloat(raw["interest_rate"]); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid interest_rate")
		return
	} else if ok {
		addSet("interest_rate", v)
	}
	if v, ok, err := alParseFlexBool(raw["is_asset"]); err == nil && ok {
		addSet("is_asset", v)
	} else if hasAccountType && !hasExplicitIsAsset {
		addSet("is_asset", !alLiabilityAccountTypes[updatedType])
	}
	if v, ok, err := alParseFlexBool(raw["include_in_net_worth"]); err == nil && ok {
		addSet("include_in_net_worth", v)
	}
	if v, ok, err := alParseFlexBool(raw["is_active"]); err == nil && ok {
		addSet("is_active", v)
	} else if hv, hok, err := alParseFlexBool(raw["is_hidden"]); err == nil && hok {
		addSet("is_active", !hv)
	}
	if v, ok, err := alParseFlexString(raw["notes"]); err == nil && ok {
		addSet("notes", v)
	}
	if v, ok, err := alParseFlexString(raw["last_four"]); err == nil && ok {
		addSet("last_four", sanitizeLastFour(v))
	}

	var requestedVisibility string
	var hasVisibilityUpdate bool
	if v, ok, err := alParseFlexString(raw["visibility"]); err == nil && ok {
		v = strings.ToLower(strings.TrimSpace(v))
		if !validAccountVisibilities[v] {
			writeErr(w, http.StatusBadRequest, "visibility must be 'full', 'obfuscated', or 'balance_only'")
			return
		}
		requestedVisibility = v
		hasVisibilityUpdate = true
	}

	var updatedInstName string
	var hasInstUpdate bool
	if v, ok, err := alParseFlexString(raw["institution_name"]); err == nil && ok && strings.TrimSpace(v) != "" {
		updatedInstName = strings.TrimSpace(v)
		hasInstUpdate = true
	}

	_, hasLinkedAssetKey := raw["linked_asset_id"]
	var linkedAssetID *int64
	if hasLinkedAssetKey {
		if lid, ok, err := alParseFlexInt64(raw["linked_asset_id"]); err == nil && ok && lid > 0 {
			linkedAssetID = &lid
		}
	}

	if len(sets) == 0 && !hasInstUpdate && !hasLinkedAssetKey && !hasVisibilityUpdate {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}

	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	uid := scope.UserID
	existingAcct, err := queryRowMap(ctx, d.db, `SELECT owner_user_id, household_id, visibility FROM fin.accounts WHERE id = $1`, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	existingOwner := strings.TrimSpace(toString(existingAcct["owner_user_id"]))
	existingHHID := toInt64(existingAcct["household_id"])
	if !CanUserViewAccount(existingHHID, existingOwner, scope) {
		writeErr(w, http.StatusNotFound, "Account not found")
		return
	}
	if hasVisibilityUpdate {
		if existingOwner != "" && existingOwner != uid {
			writeErr(w, http.StatusForbidden, "Only the account owner can change account visibility")
			return
		}
		addSet("visibility", requestedVisibility)
		if existingOwner == "" && uid != "" {
			args = append(args, uid)
			sets = append(sets, fmt.Sprintf("owner_user_id = $%d::uuid", len(args)))
		}
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if hasInstUpdate {
		var instID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO fin.institutions (name, provider)
			VALUES ($1, 'manual')
			ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
			RETURNING id
		`, updatedInstName).Scan(&instID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		addSet("institution_id", instID)
	}

	var acct map[string]any
	if len(sets) > 0 {
		sets = append(sets, "updated_at = NOW()")
		args = append(args, accountID)
		query := fmt.Sprintf("UPDATE fin.accounts SET %s WHERE id = $%d RETURNING *", strings.Join(sets, ", "), len(args))
		acct, err = alTxQueryRowMap(ctx, tx, query, args...)
	} else {
		acct, err = alTxQueryRowMap(ctx, tx, `SELECT * FROM fin.accounts WHERE id = $1`, accountID)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		if alIsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, fmt.Sprintf("Account short code '%s' is already in use.", updatedCode))
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if hasLinkedAssetKey {
		if err := syncAccountAssetLinkTx(ctx, tx, accountID, linkedAssetID, "", ""); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if linkedAssetID != nil {
			acct["linked_asset_id"] = *linkedAssetID
		} else {
			acct["linked_asset_id"] = nil
		}
	}

	if hasUpdatedCode {
		if _, err := tx.Exec(ctx, "UPDATE fin.recurring_bills SET account_label = $1, updated_at = NOW() WHERE account_id = $2", updatedCode, accountID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if _, err := tx.Exec(ctx, "UPDATE fin.autopay_directory SET account_label = $1, updated_at = NOW() WHERE account_id = $2", updatedCode, accountID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if hasUpdatedBal {
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
			VALUES ($1, CURRENT_DATE, $2, 'manual')
			ON CONFLICT (account_id, snapshot_date) DO UPDATE SET balance = EXCLUDED.balance
		`, accountID, updatedBal); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	acct["is_hidden"] = !toBool(acct["is_active"])
	writeJSON(w, http.StatusOK, map[string]any{"account": acct})
}

func (d *Domain) handleDeactivateAccount(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account id")
		return
	}
	var id int64
	err = d.db.QueryRow(r.Context(), `
		UPDATE fin.accounts SET is_active = FALSE, updated_at = NOW() WHERE id = $1 RETURNING id
	`, accountID).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) handleRestoreAccount(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account id")
		return
	}
	acct, err := queryRowMap(r.Context(), d.db, `
		UPDATE fin.accounts SET is_active = TRUE, updated_at = NOW() WHERE id = $1 RETURNING *
	`, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	acct["is_hidden"] = false
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": acct})
}

// ---------------------------------------------------------------------------
// 2. Categories
// ---------------------------------------------------------------------------

func (d *Domain) handleListCategories(w http.ResponseWriter, r *http.Request) {
	includeInactive := queryBool(r, "include_inactive") || queryBool(r, "include_archived")
	query := `SELECT * FROM fin.categories WHERE is_active = TRUE ORDER BY sort_order, name`
	if includeInactive {
		query = `SELECT * FROM fin.categories ORDER BY is_active DESC, sort_order, name`
	}
	rows, err := queryRowsMaps(r.Context(), d.db, query)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": rows, "categories": rows})
}

func (d *Domain) handleCreateCategory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	name, _, _ := alParseFlexString(raw["name"])
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		writeErr(w, http.StatusBadRequest, "name must be between 1 and 100 characters")
		return
	}
	groupName, _, _ := alParseFlexString(raw["group_name"])
	groupName = strings.TrimSpace(groupName)
	if groupName == "" {
		groupName = "Living"
	}
	if len(groupName) > 80 {
		writeErr(w, http.StatusBadRequest, "group_name must be 80 characters or fewer")
		return
	}
	kind, _, _ := alParseFlexString(raw["kind"])
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		kind = "expense"
	}
	if !alValidCategoryKinds[kind] {
		writeErr(w, http.StatusBadRequest, "Invalid category kind (must be income, expense, transfer, savings, debt, or reimbursement)")
		return
	}
	monthlyTarget, _, err := alParseFlexFloat(raw["monthly_target"])
	if err != nil || monthlyTarget < 0 {
		writeErr(w, http.StatusBadRequest, "Invalid monthly_target")
		return
	}
	rolloverEnabled, _, _ := alParseFlexBool(raw["rollover_enabled"])
	color, _, _ := alParseFlexString(raw["color"])
	color = strings.TrimSpace(color)
	if color == "" {
		color = "#38bdf8"
	}
	if len(color) > 32 {
		writeErr(w, http.StatusBadRequest, "Invalid color")
		return
	}

	// Check case-insensitive duplicate: reactivate if archived, reject with 409 if active.
	existing, err := queryRowMap(ctx, d.db, `
		SELECT * FROM fin.categories WHERE LOWER(name) = LOWER($1) LIMIT 1
	`, name)
	if err == nil && existing != nil {
		if toBool(existing["is_active"]) {
			writeErr(w, http.StatusConflict, "Category name already exists")
			return
		}
		reactivated, uErr := queryRowMap(ctx, d.db, `
			UPDATE fin.categories
			SET name = $1,
			    group_name = $2,
			    kind = $3,
			    monthly_target = $4,
			    rollover_enabled = $5,
			    color = $6,
			    is_active = TRUE
			WHERE id = $7
			RETURNING *
		`, name, groupName, kind, round2(monthlyTarget), rolloverEnabled, color, toInt64(existing["id"]))
		if uErr != nil {
			writeErr(w, http.StatusInternalServerError, uErr.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"category": reactivated, "reactivated": true})
		return
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	cat, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.categories (name, group_name, kind, monthly_target, rollover_enabled, color)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING *
	`, name, groupName, kind, round2(monthlyTarget), rolloverEnabled, color)
	if err != nil {
		if alIsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, "Category name already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"category": cat, "reactivated": false})
}

func (d *Domain) handleUpdateCategory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	catID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid category id")
		return
	}
	existing, err := queryRowMap(ctx, d.db, "SELECT * FROM fin.categories WHERE id = $1", catID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Category not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	existingProtected := isProtectedSystemCategory(toString(existing["name"]))

	sets := make([]string, 0, len(raw))
	args := make([]any, 0, len(raw)+1)
	addSet := func(col string, val any) {
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}

	if v, ok, err := alParseFlexString(raw["name"]); err == nil && ok {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" || len(trimmed) > 100 {
			writeErr(w, http.StatusBadRequest, "name must be between 1 and 100 characters")
			return
		}
		if existingProtected && !strings.EqualFold(trimmed, toString(existing["name"])) {
			writeErr(w, http.StatusBadRequest, "System category 'Uncategorized' cannot be renamed")
			return
		}
		var dupID int64
		if dErr := d.db.QueryRow(ctx, `
			SELECT id FROM fin.categories WHERE LOWER(name) = LOWER($1) AND id <> $2 LIMIT 1
		`, trimmed, catID).Scan(&dupID); dErr == nil && dupID > 0 {
			writeErr(w, http.StatusConflict, "Category name already exists")
			return
		}
		addSet("name", trimmed)
	}
	if v, ok, err := alParseFlexString(raw["group_name"]); err == nil && ok {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" || len(trimmed) > 80 {
			writeErr(w, http.StatusBadRequest, "group_name must be between 1 and 80 characters")
			return
		}
		addSet("group_name", trimmed)
	}
	if v, ok, err := alParseFlexString(raw["kind"]); err == nil && ok {
		k := strings.ToLower(strings.TrimSpace(v))
		if !alValidCategoryKinds[k] {
			writeErr(w, http.StatusBadRequest, "Invalid category kind")
			return
		}
		addSet("kind", k)
	}
	if v, ok, err := alParseFlexFloat(raw["monthly_target"]); err != nil || (ok && v < 0) {
		writeErr(w, http.StatusBadRequest, "Invalid monthly_target")
		return
	} else if ok {
		addSet("monthly_target", round2(v))
	}
	if v, ok, err := alParseFlexBool(raw["rollover_enabled"]); err == nil && ok {
		addSet("rollover_enabled", v)
	}
	if v, ok, err := alParseFlexFloat(raw["rollover_balance"]); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid rollover_balance")
		return
	} else if ok {
		addSet("rollover_balance", round2(v))
	}
	if v, ok, err := alParseFlexString(raw["color"]); err == nil && ok {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" || len(trimmed) > 32 {
			writeErr(w, http.StatusBadRequest, "Invalid color")
			return
		}
		addSet("color", trimmed)
	}
	if v, ok, err := alParseFlexInt64(raw["sort_order"]); err == nil && ok {
		addSet("sort_order", v)
	}
	if v, ok, err := alParseFlexBool(raw["is_active"]); err == nil && ok {
		if existingProtected && !v {
			writeErr(w, http.StatusBadRequest, "System category 'Uncategorized' cannot be archived")
			return
		}
		addSet("is_active", v)
	}

	if len(sets) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	args = append(args, catID)
	query := fmt.Sprintf("UPDATE fin.categories SET %s WHERE id = $%d RETURNING *", strings.Join(sets, ", "), len(args))
	cat, err := queryRowMap(ctx, d.db, query, args...)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Category not found")
			return
		}
		if alIsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, "Category name already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"category": cat})
}

func (d *Domain) handleDeleteCategory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	catID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid category id")
		return
	}
	existing, err := queryRowMap(ctx, d.db, "SELECT * FROM fin.categories WHERE id = $1", catID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Category not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if isProtectedSystemCategory(toString(existing["name"])) {
		writeErr(w, http.StatusBadRequest, "System category 'Uncategorized' cannot be archived or deleted")
		return
	}

	hardDelete := queryBool(r, "hard") || queryBool(r, "permanent")
	if hardDelete {
		var id int64
		if err := d.db.QueryRow(ctx, "DELETE FROM fin.categories WHERE id = $1 RETURNING id", catID).Scan(&id); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "archived": false, "deleted": true})
		return
	}

	archived, err := queryRowMap(ctx, d.db, `
		UPDATE fin.categories SET is_active = FALSE WHERE id = $1 RETURNING *
	`, catID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "archived": true, "deleted": false, "category": archived})
}

// ---------------------------------------------------------------------------
// 3. Transactions & Splits
// ---------------------------------------------------------------------------

func (d *Domain) handleListTransactions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	qp := r.URL.Query()

	qText := strings.TrimSpace(qp.Get("q"))
	if qText == "" {
		qText = strings.TrimSpace(qp.Get("search"))
	}
	accountID := queryInt64Ptr(r, "account_id")
	categoryID := queryInt64Ptr(r, "category_id")
	uncategorized := queryBool(r, "uncategorized")
	excludeTransfers := queryBool(r, "exclude_transfers")
	monthStr := strings.TrimSpace(qp.Get("month"))

	startDateStr := strings.TrimSpace(qp.Get("date_from"))
	if startDateStr == "" {
		startDateStr = strings.TrimSpace(qp.Get("start_date"))
	}
	endDateStr := strings.TrimSpace(qp.Get("date_to"))
	if endDateStr == "" {
		endDateStr = strings.TrimSpace(qp.Get("end_date"))
	}
	minAmount := queryFloatPtr(r, "min_amount")
	maxAmount := queryFloatPtr(r, "max_amount")
	cashflowOnly := queryBool(r, "cashflow_only")
	reimbursementsOnly := queryBool(r, "reimbursements_only")
	includeHidden := queryBool(r, "include_hidden")

	limit := queryInt(r, "limit", 100)
	if limit < 1 {
		limit = 1
	}
	if limit > 1000 {
		limit = 1000
	}
	offset := queryInt(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}

	where := []string{"1=1"}
	args := make([]any, 0, 14)
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	// Enforce strict household isolation + 3-tier visibility ('full' | 'obfuscated' | 'balance_only')
	scope := d.resolveUserHouseholdScope(ctx)
	uidParam := addArg(scope.UserID)
	hhParam := addArg(scope.HouseholdID)
	where = append(where, transactionsVisibleSQL("a", uidParam, hhParam))

	if accountID == nil && !includeHidden {
		where = append(where, "a.is_active = TRUE")
	}
	if qText != "" {
		like := "%" + qText + "%"
		p1 := addArg(like)
		p2 := addArg(like)
		p3 := addArg(like)
		p4 := addArg(like)
		p5 := addArg(like)
		p6 := addArg(like)
		p7 := addArg(like)
		p8 := addArg(like)
		// Guard merchant/description/notes search so non-owners cannot oracle-probe obfuscated accounts
		notObfuscated := fmt.Sprintf("(COALESCE(a.visibility, 'full') <> 'obfuscated' OR a.owner_user_id IS NULL OR a.owner_user_id::text = %s OR %s = '')", uidParam, uidParam)
		clauses := []string{
			fmt.Sprintf("(%s AND t.merchant_name ILIKE %s)", notObfuscated, p1),
			fmt.Sprintf("(%s AND t.description ILIKE %s)", notObfuscated, p2),
			fmt.Sprintf("(%s AND t.notes ILIKE %s)", notObfuscated, p3),
			fmt.Sprintf("COALESCE(c.name, '') ILIKE %s", p4),
			fmt.Sprintf("a.name ILIKE %s", p5),
			fmt.Sprintf("a.code ILIKE %s", p6),
			fmt.Sprintf("TO_CHAR(t.posted_date, 'YYYY-MM-DD') ILIKE %s", p7),
			fmt.Sprintf("CAST(ABS(t.amount) AS TEXT) ILIKE %s", p8),
		}
		numClean := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(qText), "$", ""), ",", "")
		if amtVal, err := strconv.ParseFloat(numClean, 64); err == nil && amtVal != 0 {
			pAmt := addArg(round2(math.Abs(amtVal)))
			clauses = append(clauses, fmt.Sprintf("ABS(ABS(t.amount) - %s) < 0.01", pAmt))
		}
		where = append(where, "("+strings.Join(clauses, " OR ")+")")
	}
	if accountID != nil {
		where = append(where, "t.account_id = "+addArg(*accountID))
	}
	if uncategorized {
		where = append(where, "t.category_id IS NULL")
	} else if categoryID != nil {
		where = append(where, "t.category_id = "+addArg(*categoryID))
	}
	if excludeTransfers {
		where = append(where, "t.is_transfer = FALSE")
	}
	if monthStr != "" {
		ms := parseMonthStart(monthStr)
		me := alNextMonthStart(ms)
		p1 := addArg(ms)
		p2 := addArg(me)
		where = append(where, fmt.Sprintf("t.posted_date >= %s AND t.posted_date < %s", p1, p2))
	}
	if startDateStr != "" {
		if dt, err := alParseFlexibleDate(startDateStr); err == nil {
			where = append(where, "t.posted_date >= "+addArg(dt))
		}
	}
	if endDateStr != "" {
		if dt, err := alParseFlexibleDate(endDateStr); err == nil {
			where = append(where, "t.posted_date <= "+addArg(dt))
		}
	}
	if minAmount != nil {
		where = append(where, "ABS(t.amount) >= "+addArg(math.Abs(*minAmount)))
	}
	if maxAmount != nil {
		where = append(where, "ABS(t.amount) <= "+addArg(math.Abs(*maxAmount)))
	}
	if cashflowOnly {
		where = append(where, "a.account_type IN ('checking', 'savings', 'cash', 'credit_card')")
	}
	if reimbursementsOnly {
		where = append(where, "(t.is_reimbursement = TRUE OR COALESCE(c.kind, '') = 'reimbursement')")
	}

	whereSQL := strings.Join(where, " AND ")

	var total int64
	countSQL := fmt.Sprintf(`
		SELECT COUNT(*) AS cnt
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE %s
	`, whereSQL)
	if err := d.db.QueryRow(ctx, countSQL, args...).Scan(&total); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	listArgs := make([]any, len(args), len(args)+2)
	copy(listArgs, args)
	listArgs = append(listArgs, limit, offset)
	limitParam := fmt.Sprintf("$%d", len(args)+1)
	offsetParam := fmt.Sprintf("$%d", len(args)+2)

	listSQL := fmt.Sprintf(`
		SELECT
			t.*,
			a.code AS account_code, a.name AS account_name, a.account_type,
			COALESCE(a.visibility, 'full') AS account_visibility,
			a.owner_user_id AS account_owner_user_id,
			(a.account_type IN ('checking', 'savings', 'cash', 'credit_card')) AS is_cashflow_account,
			(t.is_reimbursement OR COALESCE(c.kind, '') = 'reimbursement') AS is_reimbursement_effective,
			COALESCE(c.kind, 'expense') AS category_kind,
			COALESCE(c.name, 'Uncategorized') AS category_name,
			COALESCE(c.color, '#94a3b8') AS category_color,
			(SELECT r.id FROM fin.receipts r WHERE r.matched_transaction_id = t.id LIMIT 1) AS receipt_id,
			(SELECT mbl.id
			 FROM fin.monthly_budget_lines mbl
			 LEFT JOIN fin.monthly_line_transactions mlt ON mlt.monthly_budget_line_id = mbl.id AND mlt.transaction_id = t.id
			 WHERE mlt.transaction_id IS NOT NULL OR mbl.matched_transaction_id = t.id
			 ORDER BY mbl.id DESC LIMIT 1) AS budget_line_id,
			(SELECT mbl.name
			 FROM fin.monthly_budget_lines mbl
			 LEFT JOIN fin.monthly_line_transactions mlt ON mlt.monthly_budget_line_id = mbl.id AND mlt.transaction_id = t.id
			 WHERE mlt.transaction_id IS NOT NULL OR mbl.matched_transaction_id = t.id
			 ORDER BY mbl.id DESC LIMIT 1) AS budget_line_name
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE %s
		ORDER BY t.posted_date DESC, t.id DESC
		LIMIT %s OFFSET %s
	`, whereSQL, limitParam, offsetParam)
	txs, err := queryRowsMaps(ctx, d.db, listSQL, listArgs...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	d.enrichTransactionsWithRunningBalances(ctx, txs)
	for _, tx := range txs {
		tx["is_reimbursement"] = toBool(tx["is_reimbursement_effective"])
		tx["is_cashflow_account"] = toBool(tx["is_cashflow_account"])
		RedactTransactionMap(tx, toString(tx["account_visibility"]), toString(tx["account_owner_user_id"]), scope.UserID)
		delete(tx, "account_visibility")
		delete(tx, "account_owner_user_id")
	}

	reimbSQL := fmt.Sprintf(`
		SELECT
			COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS outflow,
			COALESCE(SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END), 0) AS inflow
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE %s
		  AND (t.is_reimbursement = TRUE OR COALESCE(c.kind, '') = 'reimbursement')
	`, whereSQL)
	reimbRow, err := queryRowMap(ctx, d.db, reimbSQL, args...)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	reimbOutflow := round2(toFloat(reimbRow["outflow"]))
	reimbInflow := round2(toFloat(reimbRow["inflow"]))
	reimbursementSummary := map[string]any{
		"outflow":     reimbOutflow,
		"inflow":      reimbInflow,
		"net_pending": round2(reimbOutflow - reimbInflow),
	}

	categories, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.categories WHERE is_active = TRUE ORDER BY sort_order, name
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	rules, err := queryRowsMaps(ctx, d.db, `
		SELECT r.*, c.name AS category_name
		FROM fin.categorization_rules r
		JOIN fin.categories c ON c.id = r.category_id
		WHERE r.is_active = TRUE
		ORDER BY r.priority ASC, r.id ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":                 txs,
		"transactions":          txs,
		"total":                 total,
		"limit":                 limit,
		"offset":                offset,
		"has_more":              int64(offset+len(txs)) < total,
		"reimbursement_summary": reimbursementSummary,
		"categories":            categories,
		"rules":                 rules,
	})
}

func (d *Domain) handleCreateTransaction(w http.ResponseWriter, r *http.Request) {
	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	accountID, ok, err := alParseFlexInt64(raw["account_id"])
	if err != nil || !ok || accountID <= 0 {
		writeErr(w, http.StatusBadRequest, "account_id is required")
		return
	}
	postedStr, ok, _ := alParseFlexString(raw["posted_date"])
	if !ok || strings.TrimSpace(postedStr) == "" {
		writeErr(w, http.StatusBadRequest, "posted_date is required")
		return
	}
	postedDate, err := alParseFlexibleDate(postedStr)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid posted_date")
		return
	}
	amount, ok, err := alParseFlexFloat(raw["amount"])
	if err != nil || !ok {
		writeErr(w, http.StatusBadRequest, "amount is required")
		return
	}
	merchant, _, _ := alParseFlexString(raw["merchant_name"])
	merchant = strings.TrimSpace(merchant)
	if merchant == "" || len(merchant) > 160 {
		writeErr(w, http.StatusBadRequest, "merchant_name must be between 1 and 160 characters")
		return
	}
	description, _, _ := alParseFlexString(raw["description"])
	description = strings.TrimSpace(description)
	isTransfer, _, _ := alParseFlexBool(raw["is_transfer"])
	notes, _, _ := alParseFlexString(raw["notes"])
	notes = strings.TrimSpace(notes)

	var catID *int64
	if v, ok, err := alParseFlexInt64(raw["category_id"]); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid category_id")
		return
	} else if ok {
		catID = &v
	}

	var isReimb *bool
	if v, ok, err := alParseFlexBool(raw["is_reimbursement"]); err == nil && ok {
		isReimb = &v
	}

	tags := []string{}
	if rawTags, exists := raw["tags"]; exists && strings.TrimSpace(string(rawTags)) != "null" {
		_ = json.Unmarshal(rawTags, &tags)
		if tags == nil {
			tags = []string{}
		}
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if catID != nil {
		var catKind string
		if err := tx.QueryRow(ctx, "SELECT kind FROM fin.categories WHERE id = $1", *catID).Scan(&catKind); err == nil {
			if catKind == "reimbursement" && isReimb == nil {
				t := true
				isReimb = &t
			}
		}
	}

	if isReimb != nil && *isReimb && catID == nil {
		var reimbCatID int64
		if err := tx.QueryRow(ctx, `
			SELECT id FROM fin.categories
			WHERE name = 'Employer Reimbursement' AND is_active = TRUE
			LIMIT 1
		`).Scan(&reimbCatID); err == nil {
			catID = &reimbCatID
		}
	}

	effectiveReimb := isReimb != nil && *isReimb
	var catArg any
	if catID != nil {
		catArg = *catID
	}

	created, err := alTxQueryRowMap(ctx, tx, `
		INSERT INTO fin.transactions (
			account_id, posted_date, transacted_date, amount,
			merchant_name, description, category_id, is_transfer, is_reimbursement,
			notes, tags, source
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'manual')
		RETURNING *
	`, accountID, postedDate, postedDate, round2(amount), merchant, description, catArg, isTransfer, effectiveReimb, notes, tags)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if catID == nil {
		if _, err := d.applyRulesToUncategorized(ctx); err == nil {
			if refreshed, err := queryRowMap(ctx, d.db, "SELECT * FROM fin.transactions WHERE id = $1", toInt64(created["id"])); err == nil {
				created = refreshed
			}
		}
	}

	writeJSON(w, http.StatusCreated, map[string]any{"transaction": created})
}

func (d *Domain) handleUpdateTransaction(w http.ResponseWriter, r *http.Request) {
	txID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid transaction id")
		return
	}
	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	updates := make(map[string]any)
	catExplicitlySet := false
	reimbExplicitlySet := false

	if v, ok, err := alParseFlexString(raw["merchant_name"]); err == nil && ok {
		updates["merchant_name"] = strings.TrimSpace(v)
	}
	if v, ok, err := alParseFlexString(raw["description"]); err == nil && ok {
		updates["description"] = strings.TrimSpace(v)
	}
	if rawCat, exists := raw["category_id"]; exists {
		catExplicitlySet = true
		v, ok, err := alParseFlexInt64(rawCat)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "Invalid category_id")
			return
		}
		if ok {
			updates["category_id"] = v
		} else {
			updates["category_id"] = nil
		}
	}
	if v, ok, err := alParseFlexBool(raw["is_transfer"]); err == nil && ok {
		updates["is_transfer"] = v
	}
	if v, ok, err := alParseFlexBool(raw["is_reimbursement"]); err == nil && ok {
		reimbExplicitlySet = true
		updates["is_reimbursement"] = v
	}
	if v, ok, err := alParseFlexString(raw["notes"]); err == nil && ok {
		updates["notes"] = v
	}
	if rawTags, exists := raw["tags"]; exists && strings.TrimSpace(string(rawTags)) != "null" {
		var tags []string
		if err := json.Unmarshal(rawTags, &tags); err == nil {
			if tags == nil {
				tags = []string{}
			}
			updates["tags"] = tags
		}
	}
	if v, ok, err := alParseFlexFloat(raw["amount"]); err == nil && ok {
		updates["amount"] = round2(v)
	}
	if v, ok, err := alParseFlexString(raw["posted_date"]); err == nil && ok {
		if dt, err := alParseFlexibleDate(v); err == nil {
			updates["posted_date"] = dt
		}
	}
	if v, ok, err := alParseFlexBool(raw["is_pending"]); err == nil && ok {
		updates["is_pending"] = v
	}

	_, budgetLineExplicitlySet := raw["budget_line_id"]
	var targetBudgetLineID int64
	if budgetLineExplicitlySet {
		if v, ok, err := alParseFlexInt64(raw["budget_line_id"]); err != nil {
			writeErr(w, http.StatusBadRequest, "Invalid budget_line_id")
			return
		} else if ok && v > 0 {
			targetBudgetLineID = v
		}
	}
	createRule, _, _ := alParseFlexBool(raw["create_rule"])
	rulePattern, _, _ := alParseFlexString(raw["rule_pattern"])
	rulePattern = strings.TrimSpace(rulePattern)

	if len(updates) == 0 && !budgetLineExplicitlySet && !createRule {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := alTxQueryRowMap(ctx, tx, `
		SELECT t.id, t.category_id, t.is_reimbursement,
		       c.name AS category_name, c.kind AS category_kind
		FROM fin.transactions t
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE t.id = $1
	`, txID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Transaction not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	existingCatName := toString(existing["category_name"])
	existingCatKind := toString(existing["category_kind"])

	if catExplicitlySet && updates["category_id"] != nil {
		var newCatKind string
		if err := tx.QueryRow(ctx, "SELECT kind FROM fin.categories WHERE id = $1", updates["category_id"]).Scan(&newCatKind); err == nil {
			if newCatKind == "reimbursement" {
				if !reimbExplicitlySet {
					updates["is_reimbursement"] = true
				}
			} else if existingCatKind == "reimbursement" && !reimbExplicitlySet {
				updates["is_reimbursement"] = false
			}
		}
	}

	if reimbExplicitlySet {
		reimbVal := toBool(updates["is_reimbursement"])
		if reimbVal && !catExplicitlySet {
			if existing["category_id"] == nil {
				var reimbCatID int64
				if err := tx.QueryRow(ctx, `
					SELECT id FROM fin.categories
					WHERE name = 'Employer Reimbursement' AND is_active = TRUE
					LIMIT 1
				`).Scan(&reimbCatID); err == nil {
					updates["category_id"] = reimbCatID
				}
			}
		} else if !reimbVal && !catExplicitlySet {
			if existingCatName == "Employer Reimbursement" || existingCatKind == "reimbursement" {
				updates["category_id"] = nil
			}
		}
	}

	var updated map[string]any
	if len(updates) > 0 {
		cols := make([]string, 0, len(updates))
		for k := range updates {
			cols = append(cols, k)
		}
		sort.Strings(cols)

		sets := make([]string, 0, len(cols)+1)
		args := make([]any, 0, len(cols)+1)
		for _, col := range cols {
			args = append(args, updates[col])
			sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
		}
		sets = append(sets, "updated_at = NOW()")
		args = append(args, txID)

		query := fmt.Sprintf("UPDATE fin.transactions SET %s WHERE id = $%d RETURNING *", strings.Join(sets, ", "), len(args))
		updated, err = alTxQueryRowMap(ctx, tx, query, args...)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		updated, err = alTxQueryRowMap(ctx, tx, "SELECT * FROM fin.transactions WHERE id = $1", txID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	// Sync attached monthly budget line (link / switch / unlink) when budget_line_id is specified.
	if budgetLineExplicitlySet {
		// Find any currently linked monthly budget lines for this transaction so we can recompute them.
		prevLines, err := alTxQueryRowsMaps(ctx, tx, `
			SELECT DISTINCT mbl.id
			FROM fin.monthly_budget_lines mbl
			LEFT JOIN fin.monthly_line_transactions mlt ON mlt.monthly_budget_line_id = mbl.id AND mlt.transaction_id = $1
			WHERE mlt.transaction_id IS NOT NULL OR mbl.matched_transaction_id = $1
		`, txID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		affectedLines := make(map[int64]bool)
		for _, pl := range prevLines {
			lid := toInt64(pl["id"])
			if lid > 0 && lid != targetBudgetLineID {
				affectedLines[lid] = true
			}
		}

		// Remove previous links to other budget lines
		if _, err := tx.Exec(ctx, `
			DELETE FROM fin.monthly_line_transactions
			WHERE transaction_id = $1 AND monthly_budget_line_id <> $2
		`, txID, targetBudgetLineID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if _, err := tx.Exec(ctx, `
			UPDATE fin.monthly_budget_lines
			SET matched_transaction_id = NULL, updated_at = NOW()
			WHERE matched_transaction_id = $1 AND id <> $2
		`, txID, targetBudgetLineID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		if targetBudgetLineID > 0 {
			var lineExists int64
			if err := tx.QueryRow(ctx, `SELECT id FROM fin.monthly_budget_lines WHERE id = $1`, targetBudgetLineID).Scan(&lineExists); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					writeErr(w, http.StatusNotFound, "Budget line not found")
					return
				}
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			// Preserve any legacy matched_transaction_id on the target line before adding the new one.
			_, _ = tx.Exec(ctx, `
				INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
				SELECT id, matched_transaction_id FROM fin.monthly_budget_lines
				WHERE id = $1 AND matched_transaction_id IS NOT NULL
				ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
			`, targetBudgetLineID)
			if _, err := tx.Exec(ctx, `
				INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
				VALUES ($1, $2)
				ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
			`, targetBudgetLineID, txID); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			affectedLines[targetBudgetLineID] = true
		}

		// Recompute actual_amount, is_paid, paid_date, matched_transaction_id on all affected budget lines.
		for lid := range affectedLines {
			var lineKind string
			var lineExpected, lineManualPaid float64
			_ = tx.QueryRow(ctx, `
				SELECT COALESCE(item_kind, 'bill'), COALESCE(expected_amount, 0), COALESCE(manual_paid_amount, 0)
				FROM fin.monthly_budget_lines WHERE id = $1
			`, lid).Scan(&lineKind, &lineExpected, &lineManualPaid)

			agg, err := alTxQueryRowMap(ctx, tx, `
				SELECT
					COUNT(t.id) AS cnt,
					COALESCE(SUM(ABS(t.amount)), 0) AS total_abs,
					MAX(t.posted_date) AS latest_date,
					(SELECT t2.id
					 FROM fin.monthly_line_transactions m2
					 JOIN fin.transactions t2 ON t2.id = m2.transaction_id
					 WHERE m2.monthly_budget_line_id = $1
					 ORDER BY t2.posted_date DESC, t2.id DESC LIMIT 1) AS latest_tx_id
				FROM fin.monthly_line_transactions mlt
				JOIN fin.transactions t ON t.id = mlt.transaction_id
				WHERE mlt.monthly_budget_line_id = $1
			`, lid)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			cnt := toInt64(agg["cnt"])
			if cnt > 0 {
				totalAbs := round2(toFloat(agg["total_abs"]))
				paidFlag := true
				if lineKind == "progressive" || lineKind == "variable_bucket" {
					paidFlag = lineExpected > 0 && round2(totalAbs+lineManualPaid) >= lineExpected
				}
				if _, err := tx.Exec(ctx, `
					UPDATE fin.monthly_budget_lines
					SET actual_amount = $1,
					    is_paid = $2,
					    paid_date = $3,
					    matched_transaction_id = $4,
					    updated_at = NOW()
					WHERE id = $5
				`, totalAbs, paidFlag, agg["latest_date"], agg["latest_tx_id"], lid); err != nil {
					writeErr(w, http.StatusInternalServerError, err.Error())
					return
				}
			} else {
				paidFlag := false
				if lineKind == "progressive" || lineKind == "variable_bucket" {
					paidFlag = lineExpected > 0 && round2(lineManualPaid) >= lineExpected
				}
				if _, err := tx.Exec(ctx, `
					UPDATE fin.monthly_budget_lines
					SET actual_amount = NULL,
					    is_paid = $1,
					    paid_date = NULL,
					    matched_transaction_id = NULL,
					    updated_at = NOW()
					WHERE id = $2
				`, paidFlag, lid); err != nil {
					writeErr(w, http.StatusInternalServerError, err.Error())
					return
				}
			}
		}
	}

	// Optional "Apply to future transactions / create rule" toggle.
	ruleCreated := false
	if createRule && updated["category_id"] != nil {
		pat := rulePattern
		if pat == "" {
			pat = strings.TrimSpace(toString(updated["merchant_name"]))
		}
		if pat == "" {
			pat = strings.TrimSpace(toString(updated["description"]))
		}
		if pat != "" {
			catID := toInt64(updated["category_id"])
			var existingRuleID int64
			err := tx.QueryRow(ctx, `
				SELECT id FROM fin.categorization_rules
				WHERE LOWER(TRIM(match_pattern)) = LOWER(TRIM($1))
				ORDER BY is_active DESC, id ASC
				LIMIT 1
			`, pat).Scan(&existingRuleID)
			if err == nil && existingRuleID > 0 {
				_, _ = tx.Exec(ctx, `
					UPDATE fin.categorization_rules
					SET category_id = $1, mark_transfer = $2, is_active = TRUE
					WHERE id = $3
				`, catID, toBool(updated["is_transfer"]), existingRuleID)
				ruleCreated = true
			} else {
				_, err = tx.Exec(ctx, `
					INSERT INTO fin.categorization_rules (name, match_pattern, match_field, category_id, mark_transfer, priority)
					VALUES ($1, $2, 'any', $3, $4, 50)
				`, "Auto: "+truncateStr(pat, 70), pat, catID, toBool(updated["is_transfer"]))
				if err == nil {
					ruleCreated = true
				}
			}
		}
	}

	enriched, err := alTxQueryRowMap(ctx, tx, `
		SELECT
			t.*,
			a.code AS account_code, a.name AS account_name, a.account_type,
			COALESCE(a.visibility, 'full') AS account_visibility,
			a.owner_user_id AS account_owner_user_id,
			(a.account_type IN ('checking', 'savings', 'cash', 'credit_card')) AS is_cashflow_account,
			(t.is_reimbursement OR COALESCE(c.kind, '') = 'reimbursement') AS is_reimbursement_effective,
			COALESCE(c.kind, 'expense') AS category_kind,
			COALESCE(c.name, 'Uncategorized') AS category_name,
			COALESCE(c.color, '#94a3b8') AS category_color,
			(SELECT r.id FROM fin.receipts r WHERE r.matched_transaction_id = t.id LIMIT 1) AS receipt_id,
			(SELECT mbl.id
			 FROM fin.monthly_budget_lines mbl
			 LEFT JOIN fin.monthly_line_transactions mlt ON mlt.monthly_budget_line_id = mbl.id AND mlt.transaction_id = t.id
			 WHERE mlt.transaction_id IS NOT NULL OR mbl.matched_transaction_id = t.id
			 ORDER BY mbl.id DESC LIMIT 1) AS budget_line_id,
			(SELECT mbl.name
			 FROM fin.monthly_budget_lines mbl
			 LEFT JOIN fin.monthly_line_transactions mlt ON mlt.monthly_budget_line_id = mbl.id AND mlt.transaction_id = t.id
			 WHERE mlt.transaction_id IS NOT NULL OR mbl.matched_transaction_id = t.id
			 ORDER BY mbl.id DESC LIMIT 1) AS budget_line_name
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE t.id = $1
	`, txID)
	if err == nil {
		enriched["is_reimbursement"] = toBool(enriched["is_reimbursement_effective"])
		enriched["is_cashflow_account"] = toBool(enriched["is_cashflow_account"])
		updated = enriched
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"transaction":  updated,
		"rule_created": ruleCreated,
	})
}

func (d *Domain) handleDeleteTransaction(w http.ResponseWriter, r *http.Request) {
	txID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid transaction id")
		return
	}
	var id int64
	err = d.db.QueryRow(r.Context(), "DELETE FROM fin.transactions WHERE id = $1 RETURNING id", txID).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Transaction not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) handleSaveTransactionSplits(w http.ResponseWriter, r *http.Request) {
	txID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid transaction id")
		return
	}
	defer func() { _ = r.Body.Close() }()
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Failed to read body")
		return
	}

	type splitIn struct {
		CategoryID *int64          `json:"category_id"`
		Amount     json.RawMessage `json:"amount"`
		Memo       string          `json:"memo"`
	}
	var splits []splitIn
	if err := json.Unmarshal(bodyBytes, &splits); err != nil {
		var wrapper struct {
			Splits []splitIn `json:"splits"`
		}
		if err2 := json.Unmarshal(bodyBytes, &wrapper); err2 != nil {
			writeErr(w, http.StatusBadRequest, "Invalid splits payload")
			return
		}
		splits = wrapper.Splits
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "DELETE FROM fin.transaction_splits WHERE transaction_id = $1", txID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, sp := range splits {
		amt, _, err := alParseFlexFloat(sp.Amount)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "Invalid split amount")
			return
		}
		var catArg any
		if sp.CategoryID != nil {
			catArg = *sp.CategoryID
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.transaction_splits (transaction_id, category_id, amount, memo)
			VALUES ($1, $2, $3, $4)
		`, txID, catArg, round2(amt), strings.TrimSpace(sp.Memo)); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "split_count": len(splits)})
}

// ---------------------------------------------------------------------------
// 4. Categorization Rules
// ---------------------------------------------------------------------------

func (d *Domain) handleListRules(w http.ResponseWriter, r *http.Request) {
	rows, err := queryRowsMaps(r.Context(), d.db, `
		SELECT r.*, c.name AS category_name
		FROM fin.categorization_rules r
		JOIN fin.categories c ON c.id = r.category_id
		WHERE r.is_active = TRUE
		ORDER BY r.priority ASC, r.id ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": rows, "rules": rows})
}

func (d *Domain) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	name, _, _ := alParseFlexString(raw["name"])
	name = strings.TrimSpace(name)
	pattern, _, _ := alParseFlexString(raw["match_pattern"])
	pattern = strings.TrimSpace(pattern)
	if name == "" || len(name) > 120 {
		writeErr(w, http.StatusBadRequest, "name must be between 1 and 120 characters")
		return
	}
	if pattern == "" || len(pattern) > 200 {
		writeErr(w, http.StatusBadRequest, "match_pattern must be between 1 and 200 characters")
		return
	}
	matchField, _, _ := alParseFlexString(raw["match_field"])
	matchField = strings.TrimSpace(matchField)
	if matchField == "" {
		matchField = "any"
	}
	catID, ok, err := alParseFlexInt64(raw["category_id"])
	if err != nil || !ok || catID <= 0 {
		writeErr(w, http.StatusBadRequest, "category_id is required")
		return
	}
	var setMerchant any
	if v, ok, err := alParseFlexString(raw["set_merchant_name"]); err == nil && ok {
		setMerchant = v
	}
	markTransfer, _, _ := alParseFlexBool(raw["mark_transfer"])
	priority := int64(100)
	if v, ok, err := alParseFlexInt64(raw["priority"]); err == nil && ok {
		priority = v
	}

	rule, err := queryRowMap(r.Context(), d.db, `
		INSERT INTO fin.categorization_rules
			(name, match_pattern, match_field, category_id, set_merchant_name, mark_transfer, priority)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING *
	`, name, pattern, matchField, catID, setMerchant, markTransfer, priority)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"rule": rule})
}

func (d *Domain) handleUpdateRule(w http.ResponseWriter, r *http.Request) {
	ruleID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid rule id")
		return
	}
	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	sets := make([]string, 0, len(raw))
	args := make([]any, 0, len(raw)+1)
	addSet := func(col string, val any) {
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}

	if v, ok, err := alParseFlexString(raw["name"]); err == nil && ok {
		addSet("name", strings.TrimSpace(v))
	}
	if v, ok, err := alParseFlexString(raw["match_pattern"]); err == nil && ok {
		addSet("match_pattern", strings.TrimSpace(v))
	}
	if v, ok, err := alParseFlexString(raw["match_field"]); err == nil && ok {
		addSet("match_field", strings.TrimSpace(v))
	}
	if v, ok, err := alParseFlexInt64(raw["category_id"]); err == nil && ok {
		addSet("category_id", v)
	}
	if rawSM, exists := raw["set_merchant_name"]; exists {
		v, ok, err := alParseFlexString(rawSM)
		if err == nil {
			if ok {
				addSet("set_merchant_name", v)
			} else {
				addSet("set_merchant_name", nil)
			}
		}
	}
	if v, ok, err := alParseFlexBool(raw["mark_transfer"]); err == nil && ok {
		addSet("mark_transfer", v)
	}
	if v, ok, err := alParseFlexInt64(raw["priority"]); err == nil && ok {
		addSet("priority", v)
	}
	if v, ok, err := alParseFlexBool(raw["is_active"]); err == nil && ok {
		addSet("is_active", v)
	}

	if len(sets) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	args = append(args, ruleID)
	query := fmt.Sprintf("UPDATE fin.categorization_rules SET %s WHERE id = $%d RETURNING *", strings.Join(sets, ", "), len(args))
	rule, err := queryRowMap(r.Context(), d.db, query, args...)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Rule not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rule": rule})
}

func (d *Domain) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	ruleID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid rule id")
		return
	}
	var id int64
	err = d.db.QueryRow(r.Context(), "DELETE FROM fin.categorization_rules WHERE id = $1 RETURNING id", ruleID).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Rule not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) handleApplyRules(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	categorized, err := d.applyRulesToUncategorized(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rec, err := d.runReconciler(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	transfersPaired := toInt64(rec["transfers_paired"])
	writeJSON(w, http.StatusOK, map[string]any{
		"categorized":      categorized,
		"transfers_paired": transfersPaired,
		"reconciler":       rec,
	})
}

// ---------------------------------------------------------------------------
// 5. Receipts & Granular Line-Item Intelligence
// ---------------------------------------------------------------------------

type receiptItemInput struct {
	RawName        string
	NormalizedName string
	Quantity       float64
	Unit           string
	UnitPrice      *float64
	LineTotal      float64
	CategoryID     *int64
	CategoryHint   string
	IsTaxable      *bool
}

type receiptInsertInput struct {
	MerchantName   string
	ReceiptDate    time.Time
	ReceiptTime    *string
	Subtotal       *float64
	Tax            *float64
	Tip            *float64
	Total          float64
	PaymentMethod  string
	CardLast4      string
	Source         string
	SourcePhotoRef *string
	ContentHash    *string
	Status         string
	Notes          string
	RawExtraction  map[string]any
	Items          []receiptItemInput
}

func (d *Domain) insertReceiptWithItems(ctx context.Context, in receiptInsertInput) (map[string]any, []map[string]any, bool, error) {
	tx, err := d.db.Begin(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if in.SourcePhotoRef != nil && strings.TrimSpace(*in.SourcePhotoRef) != "" {
		existing, err := alTxQueryRowMap(ctx, tx, "SELECT * FROM fin.receipts WHERE source_photo_ref = $1", strings.TrimSpace(*in.SourcePhotoRef))
		if err == nil {
			items, err := alTxQueryRowsMaps(ctx, tx, "SELECT * FROM fin.receipt_items WHERE receipt_id = $1 ORDER BY id", toInt64(existing["id"]))
			if err != nil {
				return nil, nil, false, err
			}
			_ = tx.Commit(ctx)
			return existing, items, true, nil
		}
	}
	if in.ContentHash != nil && strings.TrimSpace(*in.ContentHash) != "" {
		existing, err := alTxQueryRowMap(ctx, tx, "SELECT * FROM fin.receipts WHERE content_hash = $1", strings.TrimSpace(*in.ContentHash))
		if err == nil {
			items, err := alTxQueryRowsMaps(ctx, tx, "SELECT * FROM fin.receipt_items WHERE receipt_id = $1 ORDER BY id", toInt64(existing["id"]))
			if err != nil {
				return nil, nil, false, err
			}
			_ = tx.Commit(ctx)
			return existing, items, true, nil
		}
	}

	catRows, err := alTxQueryRowsMaps(ctx, tx, "SELECT id, LOWER(name) AS lname FROM fin.categories WHERE is_active = TRUE")
	if err != nil {
		return nil, nil, false, err
	}
	catMap := make(map[string]int64, len(catRows))
	for _, r := range catRows {
		catMap[toString(r["lname"])] = toInt64(r["id"])
	}

	rawExt := in.RawExtraction
	if rawExt == nil {
		rawExt = map[string]any{}
	}
	rawExtBytes, _ := json.Marshal(rawExt)

	cardLast4 := strings.TrimSpace(in.CardLast4)
	if len(cardLast4) > 4 {
		cardLast4 = cardLast4[:4]
	}

	var receiptTimeArg any
	if in.ReceiptTime != nil && strings.TrimSpace(*in.ReceiptTime) != "" {
		receiptTimeArg = strings.TrimSpace(*in.ReceiptTime)
	}
	var subtotalArg, taxArg, tipArg any
	if in.Subtotal != nil {
		subtotalArg = round2(*in.Subtotal)
	}
	if in.Tax != nil {
		taxArg = round2(*in.Tax)
	}
	if in.Tip != nil {
		tipArg = round2(*in.Tip)
	}
	var photoRefArg, hashArg any
	if in.SourcePhotoRef != nil && strings.TrimSpace(*in.SourcePhotoRef) != "" {
		photoRefArg = strings.TrimSpace(*in.SourcePhotoRef)
	}
	if in.ContentHash != nil && strings.TrimSpace(*in.ContentHash) != "" {
		hashArg = strings.TrimSpace(*in.ContentHash)
	}

	receipt, err := alTxQueryRowMap(ctx, tx, `
		INSERT INTO fin.receipts (
			merchant_name, receipt_date, receipt_time, subtotal, tax, tip, total,
			payment_method, card_last4, source, source_photo_ref, content_hash,
			status, notes, raw_extraction
		)
		VALUES ($1, $2, $3::time, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15::jsonb)
		RETURNING *
	`,
		strings.TrimSpace(in.MerchantName),
		in.ReceiptDate,
		receiptTimeArg,
		subtotalArg,
		taxArg,
		tipArg,
		round2(in.Total),
		strings.TrimSpace(in.PaymentMethod),
		cardLast4,
		in.Source,
		photoRefArg,
		hashArg,
		in.Status,
		strings.TrimSpace(in.Notes),
		string(rawExtBytes),
	)
	if err != nil {
		return nil, nil, false, err
	}

	receiptID := toInt64(receipt["id"])
	savedItems := make([]map[string]any, 0, len(in.Items))
	for _, it := range in.Items {
		rawName := strings.TrimSpace(it.RawName)
		if rawName == "" {
			continue
		}
		normName := strings.TrimSpace(it.NormalizedName)
		if normName == "" {
			normName = rawName
		}
		unit := strings.TrimSpace(it.Unit)
		if unit == "" {
			unit = "ea"
		}
		if len(unit) > 24 {
			unit = unit[:24]
		}
		hint := strings.TrimSpace(it.CategoryHint)
		var catArg any
		if it.CategoryID != nil {
			catArg = *it.CategoryID
		} else if hint != "" {
			if cid, ok := catMap[strings.ToLower(hint)]; ok {
				catArg = cid
			}
		}
		var unitPriceArg any
		if it.UnitPrice != nil {
			unitPriceArg = round4(*it.UnitPrice)
		}
		var taxableArg any
		if it.IsTaxable != nil {
			taxableArg = *it.IsTaxable
		}
		qty := it.Quantity
		if qty == 0 {
			qty = 1
		}

		saved, err := alTxQueryRowMap(ctx, tx, `
			INSERT INTO fin.receipt_items (
				receipt_id, raw_name, normalized_name, quantity, unit,
				unit_price, line_total, category_id, category_hint, is_taxable
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			RETURNING *
		`, receiptID, rawName, normName, round4(qty), unit, unitPriceArg, round2(it.LineTotal), catArg, hint, taxableArg)
		if err != nil {
			return nil, nil, false, err
		}
		savedItems = append(savedItems, saved)
	}

	txID, conf, err := matchReceiptToTransactionTx(ctx, tx, receiptID)
	if err != nil {
		return nil, nil, false, err
	}
	if txID != nil {
		receipt["matched_transaction_id"] = *txID
		receipt["match_confidence"] = conf
		receipt["status"] = "matched"
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, false, err
	}
	return receipt, savedItems, false, nil
}

func matchReceiptToTransactionTx(ctx context.Context, tx pgx.Tx, receiptID int64) (*int64, float64, error) {
	receipt, err := alTxQueryRowMap(ctx, tx, `
		SELECT id, merchant_name, receipt_date, total, tip, matched_transaction_id
		FROM fin.receipts
		WHERE id = $1
		LIMIT 1
	`, receiptID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, nil
		}
		return nil, 0, err
	}

	rcptDate, err := alParseFlexibleDate(toString(receipt["receipt_date"]))
	if err != nil {
		return nil, 0, nil
	}
	rcptTotal := math.Abs(round2(toFloat(receipt["total"])))
	rcptMerchant := toString(receipt["merchant_name"])
	startD := rcptDate.AddDate(0, 0, -4)
	endD := rcptDate.AddDate(0, 0, 4)

	candidates, err := alTxQueryRowsMaps(ctx, tx, `
		SELECT t.id, t.posted_date, t.transacted_date, t.amount, t.merchant_name,
		       t.description, COALESCE(c.name, '') AS category_name
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND (t.posted_date BETWEEN $1 AND $2 OR t.transacted_date BETWEEN $3 AND $4)
		  AND t.amount < 0
		  AND t.is_transfer = FALSE
		  AND NOT EXISTS (
			  SELECT 1 FROM fin.receipts r
			  WHERE r.matched_transaction_id = t.id AND r.id <> $5
		  )
		ORDER BY t.posted_date ASC, t.id ASC
	`, startD, endD, startD, endD, receiptID)
	if err != nil {
		return nil, 0, err
	}

	var bestTxID *int64
	bestConf := 0.0

	for _, cand := range candidates {
		txAmt := math.Abs(round2(toFloat(cand["amount"])))
		amtDiff := math.Abs(txAmt - rcptTotal)
		usedTipTolerance := false
		amtScore := 0.0

		if amtDiff <= 0.05 {
			amtScore = 1.0 - amtDiff
		} else if rcptTotal > 0 && txAmt > rcptTotal && (txAmt-rcptTotal)/rcptTotal <= 0.25 {
			usedTipTolerance = true
			tipPct := (txAmt - rcptTotal) / rcptTotal
			isDining := strings.Contains(strings.ToLower(toString(cand["category_name"])), "dining")
			base := 0.76
			if isDining {
				base = 0.84
			}
			amtScore = base - (tipPct * 0.20)
		} else {
			continue
		}

		s1 := alMerchantSimilarity(rcptMerchant, toString(cand["merchant_name"]))
		s2 := alMerchantSimilarity(rcptMerchant, toString(cand["description"]))
		merchantScore := math.Max(s1, s2)
		if usedTipTolerance && merchantScore < 0.45 {
			continue
		}

		postedDate, err := alParseFlexibleDate(toString(cand["posted_date"]))
		if err != nil {
			continue
		}
		refDate := postedDate
		if tdStr := toString(cand["transacted_date"]); tdStr != "" {
			if td, err := alParseFlexibleDate(tdStr); err == nil {
				refDate = td
			}
		}
		d1 := math.Abs(postedDate.Sub(rcptDate).Hours() / 24.0)
		d2 := math.Abs(refDate.Sub(rcptDate).Hours() / 24.0)
		daysDiff := int(math.Round(math.Min(d1, d2)))
		if daysDiff > 4 {
			continue
		}
		dateScore := math.Max(0.0, 1.0-(float64(daysDiff)*0.08))

		confidence := math.Min(0.9999, (0.50*amtScore)+(0.35*merchantScore)+(0.15*dateScore))
		if confidence > bestConf {
			bestConf = confidence
			id := toInt64(cand["id"])
			bestTxID = &id
		}
	}

	if bestTxID == nil || bestConf < 0.55 {
		return nil, 0, nil
	}
	roundedConf := round4(bestConf)
	_, err = tx.Exec(ctx, `
		UPDATE fin.receipts
		SET matched_transaction_id = $1,
		    match_confidence = $2,
		    status = 'matched',
		    updated_at = NOW()
		WHERE id = $3
	`, *bestTxID, roundedConf, receiptID)
	if err != nil {
		return nil, 0, err
	}
	return bestTxID, roundedConf, nil
}

func alNormalizeMerchantName(name string) string {
	cleaned := strings.ToLower(name)
	cleaned = alMerchantStoreIDRE.ReplaceAllString(cleaned, " ")
	cleaned = alMerchantNoiseRE.ReplaceAllString(cleaned, " ")
	cleaned = alNonAlnumSpaceRE.ReplaceAllString(cleaned, " ")
	return strings.TrimSpace(alMultiSpaceRE.ReplaceAllString(cleaned, " "))
}

func alMerchantSimilarity(a, b string) float64 {
	na := alNormalizeMerchantName(a)
	nb := alNormalizeMerchantName(b)
	if na == "" || nb == "" {
		return 0
	}
	if na == nb {
		return 1.0
	}
	if strings.Contains(nb, na) || strings.Contains(na, nb) {
		shorter := len(na)
		if len(nb) < shorter {
			shorter = len(nb)
		}
		if shorter >= 4 {
			return 0.90
		}
	}
	tokensA := make(map[string]bool)
	for _, t := range strings.Fields(na) {
		if len(t) >= 2 {
			tokensA[t] = true
		}
	}
	tokensB := make(map[string]bool)
	for _, t := range strings.Fields(nb) {
		if len(t) >= 2 {
			tokensB[t] = true
		}
	}
	tokenScore := 0.0
	if len(tokensA) > 0 && len(tokensB) > 0 {
		overlap := 0
		for t := range tokensA {
			if tokensB[t] {
				overlap++
			}
		}
		denom := len(tokensA)
		if len(tokensB) < denom {
			denom = len(tokensB)
		}
		tokenScore = float64(overlap) / float64(denom)
	}
	seqScore := alBigramSimilarity(na, nb)
	return math.Max(seqScore, tokenScore*0.92)
}

func alBigramSimilarity(a, b string) float64 {
	if a == b {
		return 1.0
	}
	if len(a) < 2 || len(b) < 2 {
		return 0.0
	}
	aPairs := make(map[string]int, len(a)-1)
	for i := 0; i < len(a)-1; i++ {
		aPairs[a[i:i+2]]++
	}
	matches := 0
	for i := 0; i < len(b)-1; i++ {
		bg := b[i : i+2]
		if aPairs[bg] > 0 {
			matches++
			aPairs[bg]--
		}
	}
	return (2.0 * float64(matches)) / float64((len(a)-1)+(len(b)-1))
}

func (d *Domain) handleListReceipts(w http.ResponseWriter, r *http.Request) {
	qp := r.URL.Query()
	qText := strings.TrimSpace(qp.Get("q"))
	if qText == "" {
		qText = strings.TrimSpace(qp.Get("search"))
	}
	limit := queryInt(r, "limit", 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}

	scope := d.resolveUserHouseholdScope(r.Context())
	args := make([]any, 0, 6)
	args = append(args, scope.UserID, scope.HouseholdID)
	visClause := "(r.matched_transaction_id IS NULL OR EXISTS (SELECT 1 FROM fin.transactions t2 JOIN fin.accounts a2 ON a2.id = t2.account_id WHERE t2.id = r.matched_transaction_id AND " + transactionsVisibleSQL("a2", "$1", "$2") + "))"
	where := visClause
	if qText != "" {
		like := "%" + qText + "%"
		args = append(args, like, like, like)
		where = visClause + " AND (r.merchant_name ILIKE $3 OR EXISTS (SELECT 1 FROM fin.receipt_items ri WHERE ri.receipt_id = r.id AND (ri.raw_name ILIKE $4 OR ri.normalized_name ILIKE $5)))"
	}
	args = append(args, limit)
	limitPlaceholder := fmt.Sprintf("$%d", len(args))

	sqlStr := fmt.Sprintf(`
		SELECT
			r.*,
			(SELECT COUNT(*) FROM fin.receipt_items ri WHERE ri.receipt_id = r.id) AS item_count,
			COALESCE(
				(SELECT json_agg(json_build_object(
					'id', ri.id, 'receipt_id', ri.receipt_id,
					'raw_name', ri.raw_name, 'normalized_name', ri.normalized_name,
					'quantity', ri.quantity, 'unit', ri.unit,
					'unit_price', ri.unit_price, 'line_total', ri.line_total,
					'category_id', ri.category_id, 'category_hint', ri.category_hint,
					'category_name', COALESCE(c.name, NULLIF(ri.category_hint, ''), 'Uncategorized')
				) ORDER BY ri.id)
				FROM fin.receipt_items ri
				LEFT JOIN fin.categories c ON c.id = ri.category_id
				WHERE ri.receipt_id = r.id),
				'[]'::json
			) AS items,
			t.merchant_name AS matched_tx_merchant,
			t.posted_date AS matched_tx_date,
			t.amount AS matched_tx_amount,
			COALESCE(a.visibility, 'full') AS account_visibility,
			a.owner_user_id AS account_owner_user_id
		FROM fin.receipts r
		LEFT JOIN fin.transactions t ON t.id = r.matched_transaction_id
		LEFT JOIN fin.accounts a ON a.id = t.account_id
		WHERE %s
		ORDER BY r.receipt_date DESC, r.id DESC
		LIMIT %s
	`, where, limitPlaceholder)

	receipts, err := queryRowsMaps(r.Context(), d.db, sqlStr, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, rec := range receipts {
		if ShouldObfuscateTransaction(toString(rec["account_visibility"]), toString(rec["account_owner_user_id"]), scope.UserID) {
			rec["obfuscated"] = true
			rec["merchant_name"] = ObfuscatedPlaceholder
			rec["matched_tx_merchant"] = ObfuscatedPlaceholder
			rec["raw_text"] = ""
			rec["items"] = []any{}
		}
		delete(rec, "account_visibility")
		delete(rec, "account_owner_user_id")
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": receipts, "receipts": receipts})
}

func (d *Domain) handleSearchReceiptItems(w http.ResponseWriter, r *http.Request) {
	qp := r.URL.Query()
	qText := strings.TrimSpace(qp.Get("q"))
	if qText == "" {
		qText = strings.TrimSpace(qp.Get("search"))
	}
	limit := queryInt(r, "limit", 100)
	if limit < 1 {
		limit = 1
	}
	if limit > 300 {
		limit = 300
	}

	scope := d.resolveUserHouseholdScope(r.Context())
	args := make([]any, 0, 5)
	args = append(args, scope.UserID, scope.HouseholdID)
	visClause := "(r.matched_transaction_id IS NULL OR EXISTS (SELECT 1 FROM fin.transactions t2 JOIN fin.accounts a2 ON a2.id = t2.account_id WHERE t2.id = r.matched_transaction_id AND " + transactionsVisibleSQL("a2", "$1", "$2") + " AND (COALESCE(a2.visibility, 'full') <> 'obfuscated' OR a2.owner_user_id IS NULL OR a2.owner_user_id::text = $1 OR $1 = '')))"
	where := visClause
	if qText != "" {
		like := "%" + qText + "%"
		args = append(args, like, like, like)
		where = visClause + " AND (ri.normalized_name ILIKE $3 OR ri.raw_name ILIKE $4 OR r.merchant_name ILIKE $5)"
	}

	itemArgs := make([]any, len(args), len(args)+1)
	copy(itemArgs, args)
	itemArgs = append(itemArgs, limit)
	limitPlaceholder := fmt.Sprintf("$%d", len(itemArgs))

	itemsSQL := fmt.Sprintf(`
		SELECT
			ri.id, ri.receipt_id, r.receipt_date, r.merchant_name,
			ri.raw_name, COALESCE(NULLIF(ri.normalized_name, ''), ri.raw_name) AS item_name,
			ri.quantity, ri.unit, ri.unit_price, ri.line_total,
			COALESCE(c.name, NULLIF(ri.category_hint, ''), 'Uncategorized') AS category_name
		FROM fin.receipt_items ri
		JOIN fin.receipts r ON r.id = ri.receipt_id
		LEFT JOIN fin.categories c ON c.id = ri.category_id
		WHERE %s
		ORDER BY r.receipt_date DESC, ri.id DESC
		LIMIT %s
	`, where, limitPlaceholder)
	items, err := queryRowsMaps(r.Context(), d.db, itemsSQL, itemArgs...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	summarySQL := fmt.Sprintf(`
		SELECT
			COALESCE(NULLIF(ri.normalized_name, ''), ri.raw_name) AS item_name,
			r.merchant_name,
			COUNT(*) AS purchase_count,
			ROUND(AVG(COALESCE(ri.unit_price, ri.line_total / NULLIF(ri.quantity, 0))), 2) AS avg_unit_price,
			MIN(COALESCE(ri.unit_price, ri.line_total / NULLIF(ri.quantity, 0))) AS min_unit_price,
			MAX(COALESCE(ri.unit_price, ri.line_total / NULLIF(ri.quantity, 0))) AS max_unit_price,
			SUM(ri.line_total) AS total_spent
		FROM fin.receipt_items ri
		JOIN fin.receipts r ON r.id = ri.receipt_id
		WHERE %s
		GROUP BY 1, 2
		ORDER BY total_spent DESC
		LIMIT 30
	`, where)
	summary, err := queryRowsMaps(r.Context(), d.db, summarySQL, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"items": items, "summary": summary})
}

func (d *Domain) handleGetReceipt(w http.ResponseWriter, r *http.Request) {
	receiptID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid receipt id")
		return
	}
	ctx := r.Context()

	receipt, err := queryRowMap(ctx, d.db, "SELECT * FROM fin.receipts WHERE id = $1", receiptID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Receipt not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	items, err := queryRowsMaps(ctx, d.db, `
		SELECT ri.*, COALESCE(c.name, NULLIF(ri.category_hint, ''), 'Uncategorized') AS category_name
		FROM fin.receipt_items ri
		LEFT JOIN fin.categories c ON c.id = ri.category_id
		WHERE ri.receipt_id = $1
		ORDER BY ri.id
	`, receiptID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var matchedTx any
	if receipt["matched_transaction_id"] != nil {
		scope := d.resolveUserHouseholdScope(ctx)
		if m, err := queryRowMap(ctx, d.db, `
			SELECT t.*, a.code AS account_code, a.name AS account_name, a.visibility, a.owner_user_id, a.household_id
			FROM fin.transactions t
			JOIN fin.accounts a ON a.id = t.account_id
			WHERE t.id = $1
		`, toInt64(receipt["matched_transaction_id"])); err == nil {
			if !CanUserViewAccount(toInt64(m["household_id"]), toString(m["owner_user_id"]), scope) ||
				!CanUserViewAccountTransactions(toString(m["visibility"]), toString(m["owner_user_id"]), scope.UserID) {
				writeErr(w, http.StatusNotFound, "Receipt not found")
				return
			}
			if RedactTransactionMap(m, toString(m["visibility"]), toString(m["owner_user_id"]), scope.UserID) {
				receipt["obfuscated"] = true
				receipt["merchant_name"] = ObfuscatedPlaceholder
				receipt["raw_text"] = ""
				items = []map[string]any{}
			}
			matchedTx = m
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"receipt":             receipt,
		"items":               items,
		"matched_transaction": matchedTx,
	})
}

func (d *Domain) handleCreateReceipt(w http.ResponseWriter, r *http.Request) {
	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	merchant, _, _ := alParseFlexString(raw["merchant_name"])
	merchant = strings.TrimSpace(merchant)
	if merchant == "" || len(merchant) > 160 {
		writeErr(w, http.StatusBadRequest, "merchant_name must be between 1 and 160 characters")
		return
	}
	dateStr, _, _ := alParseFlexString(raw["receipt_date"])
	rcptDate, err := alParseFlexibleDate(dateStr)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Valid receipt_date is required")
		return
	}
	total, ok, err := alParseFlexFloat(raw["total"])
	if err != nil || !ok {
		writeErr(w, http.StatusBadRequest, "total is required")
		return
	}

	var rcptTime *string
	if s, ok, _ := alParseFlexString(raw["receipt_time"]); ok && strings.TrimSpace(s) != "" {
		s = strings.TrimSpace(s)
		rcptTime = &s
	}
	var subtotal, tax, tip *float64
	if v, ok, err := alParseFlexFloat(raw["subtotal"]); err == nil && ok {
		subtotal = &v
	}
	if v, ok, err := alParseFlexFloat(raw["tax"]); err == nil && ok {
		tax = &v
	}
	if v, ok, err := alParseFlexFloat(raw["tip"]); err == nil && ok {
		tip = &v
	}
	paymentMethod, _, _ := alParseFlexString(raw["payment_method"])
	cardLast4, _, _ := alParseFlexString(raw["card_last4"])
	source, _, _ := alParseFlexString(raw["source"])
	source = strings.TrimSpace(source)
	if source == "" {
		source = "manual"
	}
	var sourcePhotoRef *string
	if s, ok, _ := alParseFlexString(raw["source_photo_ref"]); ok && strings.TrimSpace(s) != "" {
		s = strings.TrimSpace(s)
		sourcePhotoRef = &s
	}
	notes, _, _ := alParseFlexString(raw["notes"])

	var itemsIn []receiptItemInput
	if rawItems, exists := raw["items"]; exists && strings.TrimSpace(string(rawItems)) != "null" {
		var rawList []map[string]json.RawMessage
		if err := json.Unmarshal(rawItems, &rawList); err == nil {
			for _, ri := range rawList {
				rawName, _, _ := alParseFlexString(ri["raw_name"])
				normName, _, _ := alParseFlexString(ri["normalized_name"])
				qty := 1.0
				if v, ok, err := alParseFlexFloat(ri["quantity"]); err == nil && ok {
					qty = v
				}
				unit, _, _ := alParseFlexString(ri["unit"])
				if strings.TrimSpace(unit) == "" {
					unit = "ea"
				}
				var unitPrice *float64
				if v, ok, err := alParseFlexFloat(ri["unit_price"]); err == nil && ok {
					unitPrice = &v
				}
				lineTotal, _, _ := alParseFlexFloat(ri["line_total"])
				var catID *int64
				if v, ok, err := alParseFlexInt64(ri["category_id"]); err == nil && ok {
					catID = &v
				}
				catHint, _, _ := alParseFlexString(ri["category_hint"])
				var isTaxable *bool
				if v, ok, err := alParseFlexBool(ri["is_taxable"]); err == nil && ok {
					isTaxable = &v
				}
				itemsIn = append(itemsIn, receiptItemInput{
					RawName:        rawName,
					NormalizedName: normName,
					Quantity:       qty,
					Unit:           unit,
					UnitPrice:      unitPrice,
					LineTotal:      lineTotal,
					CategoryID:     catID,
					CategoryHint:   catHint,
					IsTaxable:      isTaxable,
				})
			}
		}
	}

	receipt, savedItems, duplicate, err := d.insertReceiptWithItems(r.Context(), receiptInsertInput{
		MerchantName:   merchant,
		ReceiptDate:    rcptDate,
		ReceiptTime:    rcptTime,
		Subtotal:       subtotal,
		Tax:            tax,
		Tip:            tip,
		Total:          total,
		PaymentMethod:  paymentMethod,
		CardLast4:      cardLast4,
		Source:         source,
		SourcePhotoRef: sourcePhotoRef,
		Status:         "parsed",
		Notes:          notes,
		RawExtraction:  map[string]any{},
		Items:          itemsIn,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"receipt":   receipt,
		"items":     savedItems,
		"duplicate": duplicate,
	})
}

func (d *Domain) handleUploadReceipt(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid multipart upload")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "file is required")
		return
	}
	defer func() { _ = file.Close() }()

	const maxBytes = 15 * 1024 * 1024
	imgBytes, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Failed to read uploaded file")
		return
	}
	if len(imgBytes) == 0 {
		writeErr(w, http.StatusBadRequest, "Empty file")
		return
	}
	if len(imgBytes) > maxBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "Image too large (max 15 MB)")
		return
	}

	sum := sha256.Sum256(imgBytes)
	hashHex := hex.EncodeToString(sum[:])
	fname := "Uploaded Receipt"
	if header != nil && strings.TrimSpace(header.Filename) != "" {
		fname = strings.TrimSpace(header.Filename)
	}

	receipt, savedItems, duplicate, err := d.insertReceiptWithItems(r.Context(), receiptInsertInput{
		MerchantName:  fname,
		ReceiptDate:   alTodayUTC(),
		Total:         0,
		Source:        "pwa_upload",
		ContentHash:   &hashHex,
		Status:        "needs_review",
		Notes:         "Uploaded from PWA. For automatic itemized receipt parsing, send the receipt photo to Gemini connected via MCP (ingest_receipt).",
		RawExtraction: map[string]any{},
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	resp := make(map[string]any, len(receipt)+3)
	for k, v := range receipt {
		resp[k] = v
	}
	resp["receipt"] = receipt
	resp["items"] = savedItems
	resp["duplicate"] = duplicate
	writeJSON(w, http.StatusCreated, resp)
}

func (d *Domain) handleDeleteReceipt(w http.ResponseWriter, r *http.Request) {
	receiptID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid receipt id")
		return
	}
	var id int64
	err = d.db.QueryRow(r.Context(), "DELETE FROM fin.receipts WHERE id = $1 RETURNING id", receiptID).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Receipt not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) handleMatchReceipt(w http.ResponseWriter, r *http.Request) {
	receiptID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid receipt id")
		return
	}
	raw, err := alDecodeRawMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	txID, ok, err := alParseFlexInt64(raw["transaction_id"])
	if err != nil || !ok || txID <= 0 {
		writeErr(w, http.StatusBadRequest, "transaction_id is required")
		return
	}
	receipt, err := queryRowMap(r.Context(), d.db, `
		UPDATE fin.receipts
		SET matched_transaction_id = $1, match_confidence = 1.0, status = 'matched', updated_at = NOW()
		WHERE id = $2 RETURNING *
	`, txID, receiptID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Receipt not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipt": receipt})
}

// ---------------------------------------------------------------------------
// 6. CSV & OFX/QFX Importers
// ---------------------------------------------------------------------------

type parsedTxRow struct {
	ExternalID     string
	PostedDate     time.Time
	TransactedDate *time.Time
	Amount         float64
	MerchantName   string
	Description    string
	IsPending      bool
	RawPayload     map[string]any
}

func (d *Domain) handleImportCSVOrOFX(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid multipart upload")
		return
	}
	acctRaw := strings.TrimSpace(r.FormValue("account_id"))
	if acctRaw == "" {
		acctRaw = strings.TrimSpace(r.URL.Query().Get("account_id"))
	}
	accountID, err := strconv.ParseInt(acctRaw, 10, 64)
	if err != nil || accountID <= 0 {
		writeErr(w, http.StatusBadRequest, "account_id is required")
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "file is required")
		return
	}
	defer func() { _ = file.Close() }()

	const maxBytes = 15 * 1024 * 1024
	rawBytes, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Failed to read uploaded file")
		return
	}
	if len(rawBytes) > maxBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "File too large (max 15 MB)")
		return
	}

	text := string(rawBytes)
	fname := ""
	if header != nil {
		fname = strings.ToLower(header.Filename)
	}
	upperText := strings.ToUpper(text)
	var parsedRows []parsedTxRow
	format := "csv"
	if strings.HasSuffix(fname, ".ofx") || strings.HasSuffix(fname, ".qfx") ||
		strings.HasSuffix(r.URL.Path, "/ofx") ||
		strings.Contains(upperText, "<OFX>") || strings.Contains(upperText, "<STMTTRN>") {
		parsedRows = parseOFXQFX(text)
		format = "ofx"
	} else {
		parsedRows = parseCSVTransactions(text)
		format = "csv"
	}

	ctx := r.Context()
	added, skipped, err := d.importTransactionsToDB(ctx, accountID, parsedRows, format)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	categorized, _ := d.applyRulesToUncategorized(ctx)
	rec, _ := d.runReconciler(ctx)
	transfersPaired := toInt64(rec["transfers_paired"])

	writeJSON(w, http.StatusOK, map[string]any{
		"format":           format,
		"parsed":           len(parsedRows),
		"added":            added,
		"skipped":          skipped,
		"categorized":      categorized,
		"transfers_paired": transfersPaired,
	})
}

func (d *Domain) importTransactionsToDB(ctx context.Context, accountID int64, rows []parsedTxRow, source string) (int, int, error) {
	normSource := strings.ToLower(strings.TrimSpace(source))
	if !alValidTxSources[normSource] {
		return 0, 0, fmt.Errorf("invalid transaction source: %q", source)
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	added := 0
	skipped := 0
	for _, row := range rows {
		merchant := alTruncateStr(strings.TrimSpace(row.MerchantName), 255)
		desc := strings.TrimSpace(row.Description)
		if desc == "" {
			desc = merchant
		}
		desc = alTruncateStr(desc, 500)

		var extArg any
		if strings.TrimSpace(row.ExternalID) != "" {
			extArg = strings.TrimSpace(row.ExternalID)
		}
		var transArg any
		if row.TransactedDate != nil {
			transArg = *row.TransactedDate
		}
		payload := row.RawPayload
		if payload == nil {
			payload = map[string]any{}
		}
		payloadBytes, _ := json.Marshal(payload)

		var id int64
		err := tx.QueryRow(ctx, `
			INSERT INTO fin.transactions (
				account_id, external_id, posted_date, transacted_date,
				amount, merchant_name, description, is_pending,
				source, raw_payload
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb)
			ON CONFLICT (account_id, external_id) DO NOTHING
			RETURNING id
		`, accountID, extArg, row.PostedDate, transArg, round2(row.Amount), merchant, desc, row.IsPending, normSource, string(payloadBytes)).Scan(&id)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				skipped++
				continue
			}
			return added, skipped, err
		}
		added++
	}

	if err := tx.Commit(ctx); err != nil {
		return added, skipped, err
	}
	return added, skipped, nil
}

func extractOFXTag(block, tag string) string {
	upperBlock := strings.ToUpper(block)
	openTag := "<" + strings.ToUpper(tag) + ">"
	idx := strings.Index(upperBlock, openTag)
	if idx < 0 {
		return ""
	}
	start := idx + len(openTag)
	rest := block[start:]
	restUpper := upperBlock[start:]

	closeTag := "</" + strings.ToUpper(tag) + ">"
	end := len(rest)
	if ci := strings.Index(restUpper, closeTag); ci >= 0 && ci < end {
		end = ci
	}
	for i := 0; i < end; i++ {
		ch := rest[i]
		if ch == '\r' || ch == '\n' {
			end = i
			break
		}
		if ch == '<' && i+1 < len(rest) {
			next := rest[i+1]
			if next == '/' || (next >= 'A' && next <= 'Z') || (next >= 'a' && next <= 'z') {
				end = i
				break
			}
		}
	}
	return strings.TrimSpace(html.UnescapeString(rest[:end]))
}

func parseOFXDate(raw string) (time.Time, bool) {
	cleaned := strings.TrimSpace(raw)
	if len(cleaned) < 8 {
		return time.Time{}, false
	}
	for i := 0; i < 8; i++ {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			return time.Time{}, false
		}
	}
	t, err := time.Parse("20060102", cleaned[:8])
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func parseOFXQFX(content string) []parsedTxRow {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	matches := alStmtTrnRE.FindAllStringSubmatch(content, -1)
	rows := make([]parsedTxRow, 0, len(matches))
	seenFallback := make(map[string]int)

	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		block := m[1]
		fitid := extractOFXTag(block, "FITID")
		dtPostedRaw := extractOFXTag(block, "DTPOSTED")
		dtUserRaw := extractOFXTag(block, "DTUSER")
		trnAmtRaw := extractOFXTag(block, "TRNAMT")
		name := extractOFXTag(block, "NAME")
		memo := extractOFXTag(block, "MEMO")
		trnType := extractOFXTag(block, "TRNTYPE")
		checkNum := extractOFXTag(block, "CHECKNUM")

		postedDate, hasPosted := parseOFXDate(dtPostedRaw)
		var transactedPtr *time.Time
		if dtUserRaw != "" {
			if td, ok := parseOFXDate(dtUserRaw); ok {
				transactedPtr = &td
			}
		}
		if !hasPosted && transactedPtr != nil {
			postedDate = *transactedPtr
			hasPosted = true
		}
		if !hasPosted || trnAmtRaw == "" {
			continue
		}
		amt, err := alParseDecimalString(trnAmtRaw)
		if err != nil {
			continue
		}
		amt = round2(amt)

		merchant := alFirstNonEmpty(name, memo, trnType, "Unknown")
		merchant = alTruncateStr(strings.TrimSpace(merchant), 255)
		var desc string
		if memo != "" && name != "" && !strings.Contains(strings.ToLower(name), strings.ToLower(memo)) {
			desc = alTruncateStr(name+" — "+memo, 500)
		} else {
			desc = alTruncateStr(alFirstNonEmpty(memo, name, merchant), 500)
		}

		extID := fitid
		if extID == "" {
			key := fmt.Sprintf("%s|%.2f|%s", postedDate.Format("2006-01-02"), amt, strings.ToLower(desc))
			seenFallback[key]++
			sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", key, seenFallback[key])))
			extID = "ofx:" + hex.EncodeToString(sum[:])[:24]
		}

		rawPayload := map[string]any{
			"FITID":    fitid,
			"DTPOSTED": dtPostedRaw,
			"TRNAMT":   trnAmtRaw,
			"NAME":     name,
			"MEMO":     memo,
			"TRNTYPE":  trnType,
		}
		if checkNum != "" {
			rawPayload["CHECKNUM"] = checkNum
		}

		rows = append(rows, parsedTxRow{
			ExternalID:     extID,
			PostedDate:     postedDate,
			TransactedDate: transactedPtr,
			Amount:         amt,
			MerchantName:   merchant,
			Description:    desc,
			IsPending:      false,
			RawPayload:     rawPayload,
		})
	}
	return rows
}

var alCSVDateLayouts = []string{
	"2006-01-02",
	"01/02/2006",
	"1/2/2006",
	"01/02/06",
	"1/2/06",
	"2006/01/02",
	"01-02-2006",
	"1-2-2006",
	"01-02-06",
	"1-2-06",
	"Jan 2, 2006",
	"Jan 02, 2006",
	"January 2, 2006",
	"January 02, 2006",
	"2-Jan-2006",
	"02-Jan-2006",
	"2-Jan-06",
	"02-Jan-06",
}

func alParseFlexibleDate(raw string) (time.Time, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return time.Time{}, errors.New("empty date")
	}
	if len(cleaned) >= 10 && cleaned[4] == '-' && cleaned[7] == '-' {
		if t, err := time.Parse("2006-01-02", cleaned[:10]); err == nil {
			return t.UTC(), nil
		}
	}
	for _, layout := range alCSVDateLayouts {
		if t, err := time.Parse(layout, cleaned); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized date: %q", raw)
}

func isHeaderlessWellsFargo(row []string) bool {
	if len(row) < 5 {
		return false
	}
	if _, err := alParseFlexibleDate(row[0]); err != nil {
		return false
	}
	return alLooksLikeDecimal(row[1])
}

func findCSVCol(headersNorm []string, candidates []string) int {
	for _, cand := range candidates {
		for idx, h := range headersNorm {
			if h == cand {
				return idx
			}
		}
	}
	for idx, h := range headersNorm {
		for _, cand := range candidates {
			if strings.Contains(h, cand) {
				return idx
			}
		}
	}
	return -1
}

func synthCSVExternalID(postedDate time.Time, amount float64, description string, counter map[string]int) string {
	normDesc := strings.TrimSpace(alMultiSpaceRE.ReplaceAllString(strings.ToLower(description), " "))
	key := fmt.Sprintf("%s|%.2f|%s", postedDate.Format("2006-01-02"), amount, normDesc)
	counter[key]++
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", key, counter[key])))
	return "csv:" + hex.EncodeToString(sum[:])[:24]
}

func parseCSVTransactions(content string) []parsedTxRow {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	cleaned := strings.TrimPrefix(content, "\ufeff")
	reader := csv.NewReader(strings.NewReader(cleaned))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	allRows, err := reader.ReadAll()
	if err != nil && len(allRows) == 0 {
		return nil
	}

	nonEmpty := make([][]string, 0, len(allRows))
	for _, row := range allRows {
		hasContent := false
		for _, cell := range row {
			if strings.TrimSpace(cell) != "" {
				hasContent = true
				break
			}
		}
		if hasContent {
			nonEmpty = append(nonEmpty, row)
		}
	}
	if len(nonEmpty) == 0 {
		return nil
	}

	rowsOut := make([]parsedTxRow, 0, len(nonEmpty))
	occCounter := make(map[string]int)

	// Case 1: Wells Fargo headerless 5-column CSV
	if isHeaderlessWellsFargo(nonEmpty[0]) {
		for _, row := range nonEmpty {
			if len(row) < 2 {
				continue
			}
			posted, err := alParseFlexibleDate(row[0])
			if err != nil || !alLooksLikeDecimal(row[1]) {
				continue
			}
			amt, err := alParseDecimalString(row[1])
			if err != nil {
				continue
			}
			amt = round2(amt)
			desc := ""
			if len(row) > 4 {
				desc = strings.TrimSpace(row[4])
			} else {
				desc = strings.TrimSpace(row[len(row)-1])
			}
			merchant := alTruncateStr(desc, 255)
			extID := synthCSVExternalID(posted, amt, desc, occCounter)
			rowsOut = append(rowsOut, parsedTxRow{
				ExternalID:   extID,
				PostedDate:   posted,
				Amount:       amt,
				MerchantName: merchant,
				Description:  alTruncateStr(desc, 500),
				IsPending:    false,
				RawPayload: map[string]any{
					"format":  "wells_fargo_headerless",
					"columns": row,
				},
			})
		}
		return rowsOut
	}

	// Case 2: Skip pre-header metadata lines (common in Fidelity CSV exports)
	headerIdx := 0
	dateHints := []string{"date", "post date", "posted date", "posting date", "transaction date", "run date", "trans date"}
	scanLimit := len(nonEmpty)
	if scanLimit > 10 {
		scanLimit = 10
	}
	for idx := 0; idx < scanLimit; idx++ {
		cand := nonEmpty[idx]
		if len(cand) < 3 {
			continue
		}
		matched := false
		for _, col := range cand {
			cl := strings.ToLower(strings.TrimSpace(col))
			for _, h := range dateHints {
				if strings.Contains(cl, h) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if matched {
			headerIdx = idx
			break
		}
	}

	rawHeaders := make([]string, len(nonEmpty[headerIdx]))
	headersNorm := make([]string, len(nonEmpty[headerIdx]))
	for i, c := range nonEmpty[headerIdx] {
		rawHeaders[i] = strings.TrimSpace(c)
		headersNorm[i] = strings.ToLower(rawHeaders[i])
	}

	postedCol := findCSVCol(headersNorm, []string{"posted date", "post date", "posting date", "settlement date", "run date", "date"})
	transCol := findCSVCol(headersNorm, []string{"transaction date", "trans date"})
	if postedCol < 0 {
		postedCol = transCol
	}

	amountCol := findCSVCol(headersNorm, []string{"amount ($)", "amount", "transaction amount", "amt"})
	debitCol := findCSVCol(headersNorm, []string{"debit", "withdrawal", "outflow", "charge"})
	creditCol := findCSVCol(headersNorm, []string{"credit", "deposit", "inflow"})

	merchantCol := findCSVCol(headersNorm, []string{"merchant name", "merchant", "payee", "name", "description"})
	descCol := findCSVCol(headersNorm, []string{"description", "memo", "action", "details", "name"})
	memoCol := findCSVCol(headersNorm, []string{"memo", "details", "notes"})
	extIDCol := findCSVCol(headersNorm, []string{"fitid", "transaction id", "reference number", "reference"})
	statusCol := findCSVCol(headersNorm, []string{"status"})

	if postedCol < 0 || (amountCol < 0 && debitCol < 0 && creditCol < 0) {
		return nil
	}

	cellAt := func(row []string, idx int) string {
		if idx < 0 || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	}

	for _, row := range nonEmpty[headerIdx+1:] {
		postedDate, pErr := alParseFlexibleDate(cellAt(row, postedCol))
		var transPtr *time.Time
		if transCol >= 0 {
			if ts := cellAt(row, transCol); ts != "" {
				if td, err := alParseFlexibleDate(ts); err == nil {
					transPtr = &td
				}
			}
		}
		if pErr != nil && transPtr != nil {
			postedDate = *transPtr
			pErr = nil
		}
		if pErr != nil {
			continue
		}

		var amt float64
		hasAmt := false
		if amountCol >= 0 && alLooksLikeDecimal(cellAt(row, amountCol)) {
			if v, err := alParseDecimalString(cellAt(row, amountCol)); err == nil {
				amt = round2(v)
				hasAmt = true
			}
		} else if debitCol >= 0 || creditCol >= 0 {
			dStr := cellAt(row, debitCol)
			cStr := cellAt(row, creditCol)
			dVal := 0.0
			if alLooksLikeDecimal(dStr) {
				if v, err := alParseDecimalString(dStr); err == nil {
					dVal = math.Abs(v)
				}
			}
			cVal := 0.0
			if alLooksLikeDecimal(cStr) {
				if v, err := alParseDecimalString(cStr); err == nil {
					cVal = math.Abs(v)
				}
			}
			if dVal == 0 && cVal == 0 {
				continue
			}
			amt = round2(cVal - dVal)
			hasAmt = true
		}
		if !hasAmt {
			continue
		}

		merchantRaw := cellAt(row, merchantCol)
		descRaw := cellAt(row, descCol)
		memoRaw := cellAt(row, memoCol)

		merchant := alTruncateStr(alFirstNonEmpty(merchantRaw, descRaw, memoRaw, "Unknown"), 255)
		desc := alFirstNonEmpty(descRaw, merchantRaw, memoRaw, merchant)
		if memoRaw != "" && !strings.Contains(strings.ToLower(desc), strings.ToLower(memoRaw)) {
			desc = desc + " — " + memoRaw
		}
		desc = alTruncateStr(desc, 500)

		isPending := strings.Contains(strings.ToLower(cellAt(row, statusCol)), "pending")
		extID := cellAt(row, extIDCol)
		if extID == "" {
			extID = synthCSVExternalID(postedDate, amt, desc, occCounter)
		}

		rawDict := make(map[string]any, len(row))
		for i, val := range row {
			key := fmt.Sprintf("col_%d", i)
			if i < len(rawHeaders) && rawHeaders[i] != "" {
				key = rawHeaders[i]
			}
			rawDict[key] = strings.TrimSpace(val)
		}

		rowsOut = append(rowsOut, parsedTxRow{
			ExternalID:     extID,
			PostedDate:     postedDate,
			TransactedDate: transPtr,
			Amount:         amt,
			MerchantName:   merchant,
			Description:    desc,
			IsPending:      isPending,
			RawPayload:     rawDict,
		})
	}

	return rowsOut
}

func alFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func alTruncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

// ---------------------------------------------------------------------------
// 7. Dashboard Summary (reused by MCP tools)
// ---------------------------------------------------------------------------

func (d *Domain) handleGetDashboard(w http.ResponseWriter, r *http.Request) {
	monthParam := strings.TrimSpace(r.URL.Query().Get("month"))
	summary, err := d.buildDashboardSummaryForMonth(r.Context(), monthParam)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// buildDashboardSummary builds the current-month household dashboard summary
// (reused by MCP tools such as get_financial_overview).
func (d *Domain) buildDashboardSummary(ctx context.Context) (map[string]any, error) {
	return d.buildDashboardSummaryForMonth(ctx, "")
}

func alMonthlyIncomeFromSource(row map[string]any) float64 {
	net := toFloat(row["net_per_paycheck"])
	cadence := toString(row["pay_cadence"])
	if cadence == "" {
		cadence = "semi_monthly"
	}
	switch cadence {
	case "semi_monthly":
		return net * 2.0
	case "biweekly":
		return (net * 26.0) / 12.0
	case "weekly":
		return (net * 52.0) / 12.0
	case "monthly":
		return net
	default:
		return 0.0
	}
}

func (d *Domain) buildDashboardSummaryForMonth(ctx context.Context, monthParam string) (map[string]any, error) {
	monthStart := parseMonthStart(monthParam)
	monthEnd := alNextMonthStart(monthStart)
	monthStr := monthStart.Format("2006-01")
	scope := d.resolveUserHouseholdScope(ctx)
	uid := scope.UserID
	hhID := scope.HouseholdID

	// 1. Active accounts & Net Worth (including real_estate & vehicle physical assets)
	accounts, err := queryRowsMaps(ctx, d.db, `
		SELECT id, code, name, account_type, current_balance, is_asset, include_in_net_worth
		FROM fin.accounts a
		WHERE a.is_active = TRUE AND `+accountVisibleSQL("a", "$1", "$2")+`
		ORDER BY a.account_type, a.name
	`, uid, hhID)
	if err != nil {
		return nil, err
	}

	var (
		assets              float64
		liabilities         float64
		liquidCash          float64
		investments         float64
		propertyAndVehicles float64
		creditCardDebt      float64
		loansAndMortgage    float64
	)
	for _, a := range accounts {
		if !toBool(a["include_in_net_worth"]) {
			continue
		}
		bal := toFloat(a["current_balance"])
		atype := toString(a["account_type"])
		if toBool(a["is_asset"]) {
			assets += bal
			switch atype {
			case "checking", "savings", "cash":
				liquidCash += bal
			case "investment", "retirement":
				investments += bal
			case "real_estate", "vehicle":
				propertyAndVehicles += bal
			}
		} else {
			amt := math.Abs(bal)
			liabilities += amt
			if atype == "credit_card" {
				creditCardDebt += amt
			} else {
				loansAndMortgage += amt
			}
		}
	}

	// 2. Recurring bills & per-account outgoing matrix
	billRows, err := queryRowsMaps(ctx, d.db, `
		SELECT
			rb.id, rb.name, rb.cadence, rb.expected_amount, rb.due_day,
			rb.account_id,
			COALESCE(NULLIF(rb.account_label, ''), a.code, 'Unassigned') AS account_label,
			COALESCE(occ.expected_amount, rb.expected_amount) AS occ_expected,
			occ.actual_amount,
			COALESCE(occ.is_paid, FALSE) AS is_paid
		FROM fin.recurring_bills rb
		LEFT JOIN fin.accounts a ON a.id = rb.account_id
		LEFT JOIN fin.recurring_bill_occurrences occ
			ON occ.recurring_bill_id = rb.id AND occ.budget_month = $1
		WHERE rb.is_active = TRUE
		ORDER BY rb.sort_order, rb.due_day NULLS LAST, rb.name
	`, monthStart)
	if err != nil {
		return nil, err
	}

	type acctBucket struct {
		label     string
		accountID any
		expected  float64
		paid      float64
		remaining float64
		billCount int
		paidCount int
	}
	perAcct := make(map[string]*acctBucket)
	var (
		totalExpected  float64
		totalPaid      float64
		totalRemaining float64
		monthlyBillCnt int
		monthlyPaidCnt int
		annualTotal    float64
	)

	for _, b := range billRows {
		lbl := strings.TrimSpace(toString(b["account_label"]))
		if lbl == "" {
			lbl = "Unassigned"
		}
		cadence := toString(b["cadence"])
		if cadence == "monthly" {
			monthlyBillCnt++
			exp := toFloat(b["occ_expected"])
			isPaid := toBool(b["is_paid"])
			paidAmt := 0.0
			remAmt := exp
			if isPaid {
				monthlyPaidCnt++
				if b["actual_amount"] != nil {
					paidAmt = toFloat(b["actual_amount"])
				} else {
					paidAmt = exp
				}
				remAmt = 0.0
			}
			totalExpected += exp
			totalPaid += paidAmt
			totalRemaining += remAmt

			bk, ok := perAcct[lbl]
			if !ok {
				bk = &acctBucket{label: lbl, accountID: b["account_id"]}
				perAcct[lbl] = bk
			}
			bk.expected += exp
			bk.paid += paidAmt
			bk.remaining += remAmt
			bk.billCount++
			if isPaid {
				bk.paidCount++
			}
		} else {
			mult := 1.0
			switch cadence {
			case "annual":
				mult = 1.0
			case "semi_annual":
				mult = 2.0
			case "quarterly":
				mult = 4.0
			case "weekly":
				mult = 52.0
			}
			annualTotal += toFloat(b["expected_amount"]) * mult
		}
	}

	acctLabels := make([]string, 0, len(perAcct))
	for k := range perAcct {
		acctLabels = append(acctLabels, k)
	}
	sort.Slice(acctLabels, func(i, j int) bool {
		return strings.ToLower(acctLabels[i]) < strings.ToLower(acctLabels[j])
	})
	byAccount := make([]map[string]any, 0, len(acctLabels))
	for _, lbl := range acctLabels {
		bk := perAcct[lbl]
		expR := round2(bk.expected)
		paidR := round2(bk.paid)
		remR := round2(bk.remaining)
		byAccount = append(byAccount, map[string]any{
			"account_label":   bk.label,
			"account_id":      bk.accountID,
			"expected":        expR,
			"paid":            paidR,
			"remaining":       remR,
			"expected_total":  expR,
			"paid_total":      paidR,
			"remaining_total": remR,
			"bill_count":      bk.billCount,
			"paid_count":      bk.paidCount,
		})
	}

	expF := round2(totalExpected)
	paidF := round2(totalPaid)
	remF := round2(totalRemaining)
	annTotalF := round2(annualTotal)
	annMoF := round2(annualTotal / 12.0)

	// 3. Income baseline
	incomes, err := queryRowsMaps(ctx, d.db, "SELECT * FROM fin.income_sources WHERE is_active = TRUE")
	if err != nil {
		return nil, err
	}
	plannedMonthlyIncome := 0.0
	annualBonuses := 0.0
	defaultFirstPaychecks := 0.0
	for _, inc := range incomes {
		plannedMonthlyIncome += alMonthlyIncomeFromSource(inc)
		annualBonuses += toFloat(inc["annual_bonus"])
		if toBool(inc["is_first_of_month"]) {
			defaultFirstPaychecks += toFloat(inc["net_per_paycheck"])
		}
	}
	if plannedMonthlyIncome == 0 {
		if baseSc, err := queryRowMap(ctx, d.db, `
			SELECT monthly_net_income, annual_bonuses
			FROM fin.budget_scenarios
			WHERE is_baseline = TRUE
			ORDER BY updated_at DESC LIMIT 1
		`); err == nil {
			plannedMonthlyIncome = toFloat(baseSc["monthly_net_income"])
			annualBonuses = toFloat(baseSc["annual_bonuses"])
		}
	}
	if defaultFirstPaychecks == 0 && plannedMonthlyIncome > 0 {
		defaultFirstPaychecks = round2(plannedMonthlyIncome / 2.0)
	}

	// 4. Monthly actual cashflow (cashflow accounts only, excluding transfers & reimbursements)
	cfRow, err := queryRowMap(ctx, d.db, `
		SELECT
			COALESCE(SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END), 0) AS inflow,
			COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS spending
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND `+transactionsVisibleSQL("a", "$3", "$4")+`
		  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
		  AND t.posted_date >= $1 AND t.posted_date < $2
		  AND t.is_transfer = FALSE
		  AND t.is_reimbursement = FALSE
		  AND COALESCE(c.kind, '') <> 'reimbursement'
	`, monthStart, monthEnd, uid, hhID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	actualInflow := round2(toFloat(cfRow["inflow"]))
	actualSpending := round2(toFloat(cfRow["spending"]))

	// 5. Reimbursements summary
	reimbRow, err := queryRowMap(ctx, d.db, `
		SELECT
			COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS outflow,
			COALESCE(SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END), 0) AS inflow
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND `+transactionsVisibleSQL("a", "$3", "$4")+`
		  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
		  AND t.posted_date >= $1 AND t.posted_date < $2
		  AND t.is_transfer = FALSE
		  AND (t.is_reimbursement = TRUE OR COALESCE(c.kind, '') = 'reimbursement')
	`, monthStart, monthEnd, uid, hhID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	reimbOutflow := round2(toFloat(reimbRow["outflow"]))
	reimbInflow := round2(toFloat(reimbRow["inflow"]))
	reimbursementSummary := map[string]any{
		"outflow":     reimbOutflow,
		"inflow":      reimbInflow,
		"net_pending": round2(reimbOutflow - reimbInflow),
	}

	totalKnownMonthly := expF + annMoF
	monthlyExtra := round2(plannedMonthlyIncome - totalKnownMonthly)
	annualSavingsCapability := round2(monthlyExtra*12.0 + annualBonuses)

	// 6. Spending by category
	rawCats, err := queryRowsMaps(ctx, d.db, `
		SELECT
			c.id AS category_id,
			c.name,
			c.group_name,
			c.kind,
			c.monthly_target,
			c.rollover_enabled,
			c.rollover_balance,
			c.color,
			COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS spent,
			COUNT(t.id) FILTER (WHERE t.amount < 0) AS transaction_count
		FROM fin.categories c
		LEFT JOIN fin.transactions t
			ON t.category_id = c.id
			AND t.posted_date >= $1 AND t.posted_date < $2
			AND t.is_transfer = FALSE
			AND t.is_reimbursement = FALSE
			AND EXISTS (
				SELECT 1 FROM fin.accounts a
				WHERE a.id = t.account_id
				  AND a.is_active = TRUE
				  AND `+transactionsVisibleSQL("a", "$3", "$4")+`
				  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
			)
		WHERE c.is_active = TRUE AND c.kind IN ('expense', 'debt', 'savings')
		GROUP BY c.id
		ORDER BY spent DESC, c.sort_order, c.name
	`, monthStart, monthEnd, uid, hhID)
	if err != nil {
		return nil, err
	}

	categoryProgress := make([]map[string]any, 0, len(rawCats)+1)
	for _, r := range rawCats {
		target := round2(toFloat(r["monthly_target"]))
		spent := round2(toFloat(r["spent"]))
		rem := round2(target - spent)
		pct := 0.0
		if target > 0 {
			pct = round2((spent / target) * 100.0)
		}
		categoryProgress = append(categoryProgress, map[string]any{
			"category_id":       toInt64(r["category_id"]),
			"name":              toString(r["name"]),
			"category_name":     toString(r["name"]),
			"group_name":        toString(r["group_name"]),
			"kind":              toString(r["kind"]),
			"monthly_target":    target,
			"spent":             spent,
			"remaining":         rem,
			"pct_used":          pct,
			"rollover_enabled":  toBool(r["rollover_enabled"]),
			"rollover_balance":  round2(toFloat(r["rollover_balance"])),
			"color":             toString(r["color"]),
			"transaction_count": toInt64(r["transaction_count"]),
			"is_uncategorized":  false,
		})
	}

	uncat, err := queryRowMap(ctx, d.db, `
		SELECT
			COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS spent,
			COUNT(t.id) FILTER (WHERE t.amount < 0) AS transaction_count
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		WHERE a.is_active = TRUE
		  AND `+transactionsVisibleSQL("a", "$3", "$4")+`
		  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
		  AND t.category_id IS NULL
		  AND t.posted_date >= $1 AND t.posted_date < $2
		  AND t.is_transfer = FALSE
		  AND t.is_reimbursement = FALSE
	`, monthStart, monthEnd, uid, hhID)
	if err == nil && toFloat(uncat["spent"]) > 0 {
		uncatSpent := round2(toFloat(uncat["spent"]))
		categoryProgress = append(categoryProgress, map[string]any{
			"category_id":       int64(0),
			"name":              "Uncategorized",
			"category_name":     "Uncategorized",
			"group_name":        "Needs Review",
			"kind":              "expense",
			"monthly_target":    0.0,
			"spent":             uncatSpent,
			"remaining":         round2(-uncatSpent),
			"pct_used":          0.0,
			"rollover_enabled":  false,
			"rollover_balance":  0.0,
			"color":             "#64748b",
			"transaction_count": toInt64(uncat["transaction_count"]),
			"is_uncategorized":  true,
		})
		sort.SliceStable(categoryProgress, func(i, j int) bool {
			si := toFloat(categoryProgress[i]["spent"])
			sj := toFloat(categoryProgress[j]["spent"])
			if si != sj {
				return si > sj
			}
			return toString(categoryProgress[i]["category_name"]) < toString(categoryProgress[j]["category_name"])
		})
	}

	// 7. Recent transactions
	recentTxs, err := queryRowsMaps(ctx, d.db, `
		SELECT
			t.id, t.account_id, t.posted_date, t.amount, t.merchant_name, t.description,
			t.category_id, t.is_pending, t.is_transfer, t.notes, t.source,
			(t.is_reimbursement OR COALESCE(c.kind, '') = 'reimbursement') AS is_reimbursement,
			a.code AS account_code, a.name AS account_name, a.account_type,
			COALESCE(a.visibility, 'full') AS account_visibility,
			a.owner_user_id AS account_owner_user_id,
			(a.account_type IN ('checking', 'savings', 'cash', 'credit_card')) AS is_cashflow_account,
			COALESCE(c.name, 'Uncategorized') AS category_name,
			COALESCE(c.color, '#94a3b8') AS category_color,
			EXISTS (SELECT 1 FROM fin.receipts r WHERE r.matched_transaction_id = t.id) AS has_receipt,
			(SELECT r.id FROM fin.receipts r WHERE r.matched_transaction_id = t.id LIMIT 1) AS receipt_id,
			(SELECT mbl.id
			 FROM fin.monthly_budget_lines mbl
			 LEFT JOIN fin.monthly_line_transactions mlt ON mlt.monthly_budget_line_id = mbl.id AND mlt.transaction_id = t.id
			 WHERE mlt.transaction_id IS NOT NULL OR mbl.matched_transaction_id = t.id
			 ORDER BY mbl.id DESC LIMIT 1) AS budget_line_id,
			(SELECT mbl.name
			 FROM fin.monthly_budget_lines mbl
			 LEFT JOIN fin.monthly_line_transactions mlt ON mlt.monthly_budget_line_id = mbl.id AND mlt.transaction_id = t.id
			 WHERE mlt.transaction_id IS NOT NULL OR mbl.matched_transaction_id = t.id
			 ORDER BY mbl.id DESC LIMIT 1) AS budget_line_name
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE AND `+transactionsVisibleSQL("a", "$1", "$2")+`
		ORDER BY t.posted_date DESC, t.id DESC
		LIMIT 12
	`, uid, hhID)
	if err != nil {
		return nil, err
	}
	for _, rtx := range recentTxs {
		RedactTransactionMap(rtx, toString(rtx["account_visibility"]), toString(rtx["account_owner_user_id"]), uid)
		delete(rtx, "account_visibility")
		delete(rtx, "account_owner_user_id")
	}

	// 8. Insights & last sync
	insights, err := queryRowsMaps(ctx, d.db, `
		SELECT id, kind, severity, title, body, estimated_monthly_savings, source,
		       is_read, is_dismissed, created_at
		FROM ops.ai_insights
		WHERE is_dismissed = FALSE
		ORDER BY is_read ASC, created_at DESC
		LIMIT 5
	`)
	if err != nil {
		return nil, err
	}

	var lastSync any
	if ls, err := queryRowMap(ctx, d.db, `
		SELECT id, provider, status, accounts_synced, transactions_added, error_message, started_at, finished_at
		FROM ops.sync_runs
		ORDER BY started_at DESC
		LIMIT 1
	`); err == nil {
		lastSync = ls
	}

	// 9. Checking-only End-of-Month Projected Surplus
	eomSurplus := d.computeCheckingEOMSurplus(ctx, monthStart, monthEnd, remF, round2(expF+annMoF), round2(defaultFirstPaychecks))

	nwTotal := round2(assets - liabilities)
	assetsF := round2(assets)
	liabF := round2(liabilities)

	return map[string]any{
		"month": monthStr,
		"net_worth": map[string]any{
			"total":                 nwTotal,
			"net_worth":             nwTotal,
			"assets":                assetsF,
			"total_assets":          assetsF,
			"liabilities":           liabF,
			"total_liabilities":     liabF,
			"liquid_cash":           round2(liquidCash),
			"investments":           round2(investments),
			"property_and_vehicles": round2(propertyAndVehicles),
			"credit_card_debt":      round2(creditCardDebt),
			"loans_and_mortgage":    round2(loansAndMortgage),
		},
		"monthly_outgoing": map[string]any{
			"total_expected":         expF,
			"total_paid":             paidF,
			"total_remaining":        remF,
			"annual_total":           annTotalF,
			"annual_sinking_monthly": annMoF,
			"by_account":             byAccount,
		},
		"monthly_bills": map[string]any{
			"expected_total":          expF,
			"paid_total":              paidF,
			"remaining_total":         remF,
			"annual_prorated_monthly": annMoF,
			"bill_count":              monthlyBillCnt,
			"paid_count":              monthlyPaidCnt,
		},
		"account_matrix": byAccount,
		"cash_flow": map[string]any{
			"planned_monthly_income":    round2(plannedMonthlyIncome),
			"actual_month_inflow":       actualInflow,
			"actual_month_spending":     actualSpending,
			"monthly_extra":             monthlyExtra,
			"annual_bonuses":            round2(annualBonuses),
			"annual_savings_capability": annualSavingsCapability,
		},
		"cashflow": map[string]any{
			"monthly_net_income":        round2(plannedMonthlyIncome),
			"actual_inflow":             actualInflow,
			"actual_spending":           actualSpending,
			"monthly_extra":             monthlyExtra,
			"annual_savings_capability": annualSavingsCapability,
		},
		"checking_balance":      eomSurplus["checking_balance"],
		"projected_surplus":     eomSurplus["projected_surplus"],
		"eom_surplus":           eomSurplus,
		"reimbursement_summary": reimbursementSummary,
		"category_spending":     categoryProgress,
		"category_progress":     categoryProgress,
		"recent_transactions":   recentTxs,
		"unread_insights":       insights,
		"insights":              insights,
		"last_sync":             lastSync,
	}, nil
}

// computeCheckingEOMSurplus computes the checking-only End-of-Month Projected Surplus:
// checking_balance - remaining_this_month + expected_first_paychecks - next_month_budget_total.
func (d *Domain) computeCheckingEOMSurplus(
	ctx context.Context,
	monthStart, nextMonth time.Time,
	defaultRemaining, defaultNextMonthTotal, defaultFirstPaychecks float64,
) map[string]any {
	var prefIDs []int64
	if rawPref, ok := d.getKVSetting(ctx, "household_preferences"); ok && strings.TrimSpace(rawPref) != "" {
		var prefs map[string]any
		if err := json.Unmarshal([]byte(rawPref), &prefs); err == nil {
			if rawList, ok := prefs["primary_checking_account_ids"].([]any); ok {
				for _, item := range rawList {
					if id := toInt64(item); id > 0 {
						prefIDs = append(prefIDs, id)
					}
				}
			}
		}
	}

	var checkingRows []map[string]any
	checkingSource := "checking_accounts"
	if len(prefIDs) > 0 {
		if rows, err := queryRowsMaps(ctx, d.db, `
			SELECT id, code, name, account_type, current_balance
			FROM fin.accounts
			WHERE is_active = TRUE AND id = ANY($1)
			ORDER BY name ASC
		`, prefIDs); err == nil && len(rows) > 0 {
			checkingRows = rows
			checkingSource = "primary_checking_preference"
		}
	}
	if len(checkingRows) == 0 {
		if rows, err := queryRowsMaps(ctx, d.db, `
			SELECT id, code, name, account_type, current_balance
			FROM fin.accounts
			WHERE is_active = TRUE AND account_type = 'checking'
			ORDER BY name ASC
		`); err == nil {
			checkingRows = rows
		}
	}

	checkingBalance := 0.0
	for _, a := range checkingRows {
		checkingBalance += toFloat(a["current_balance"])
	}
	checkingBalance = round2(checkingBalance)

	remainingThisMonth := defaultRemaining
	expectedFirst := defaultFirstPaychecks
	nextMonthTotal := defaultNextMonthTotal

	if mb, err := queryRowMap(ctx, d.db, `
		SELECT id, checking_balance_override, expected_first_paychecks
		FROM fin.monthly_budgets
		WHERE budget_month = $1
		LIMIT 1
	`, monthStart); err == nil {
		if mb["checking_balance_override"] != nil {
			checkingBalance = round2(toFloat(mb["checking_balance_override"]))
			checkingSource = "override"
		}
		if mb["expected_first_paychecks"] != nil {
			expectedFirst = round2(toFloat(mb["expected_first_paychecks"]))
		}
		mbID := toInt64(mb["id"])
		if lineRow, err := queryRowMap(ctx, d.db, `
			SELECT COALESCE(SUM(
				CASE
					WHEN item_kind = 'variable_bucket' AND estimated_remaining_override IS NOT NULL
						THEN GREATEST(0, estimated_remaining_override)
					WHEN item_kind = 'variable_bucket'
						THEN GREATEST(0, expected_amount - (COALESCE(actual_amount, 0) + COALESCE(manual_paid_amount, 0)))
					WHEN is_paid = TRUE THEN 0
					ELSE expected_amount
				END
			), 0) AS rem
			FROM fin.monthly_budget_lines
			WHERE monthly_budget_id = $1
		`, mbID); err == nil {
			remainingThisMonth = round2(toFloat(lineRow["rem"]))
		}
	}

	if nextMB, err := queryRowMap(ctx, d.db, `
		SELECT COALESCE(SUM(l.expected_amount), 0) AS total
		FROM fin.monthly_budgets mb
		JOIN fin.monthly_budget_lines l ON l.monthly_budget_id = mb.id
		WHERE mb.budget_month = $1
	`, nextMonth); err == nil && toFloat(nextMB["total"]) > 0 {
		nextMonthTotal = round2(toFloat(nextMB["total"]))
	}

	projectedSurplus := round2(checkingBalance - remainingThisMonth + expectedFirst - nextMonthTotal)

	return map[string]any{
		"checking_balance":         checkingBalance,
		"checking_balance_source":  checkingSource,
		"remaining_this_month":     remainingThisMonth,
		"expected_first_paychecks": expectedFirst,
		"next_month_budget_total":  nextMonthTotal,
		"projected_surplus":        projectedSurplus,
	}
}
