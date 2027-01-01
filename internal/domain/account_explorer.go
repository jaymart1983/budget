package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ---------------------------------------------------------------------------
// Unified SimpleFIN + Plaid Account Data Explorer
// (Per-source balance snapshots, pulled transactions & side-by-side inspection)
// ---------------------------------------------------------------------------

type sqlExecer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// AccountSourceSnapshotInput is the normalized payload stored in fin.account_source_snapshots.
type AccountSourceSnapshotInput struct {
	AccountID              int64
	Source                 string // "simplefin" | "plaid"
	ExternalAccountID      string
	InstitutionName        string
	AccountName            string
	BalanceCurrent         *float64
	BalanceAvailable       *float64
	PendingTotal           float64
	BalanceIncludesPending bool
	RawPayload             any
}

// AccountSourceTxInput is the normalized payload stored in fin.account_source_transactions.
type AccountSourceTxInput struct {
	AccountID            int64
	Source               string // "simplefin" | "plaid"
	ExternalTxID         string
	PostedDate           string // YYYY-MM-DD
	Amount               float64
	Description          string
	MerchantName         string
	Pending              bool
	Category             string
	MatchedTransactionID *int64
	RawPayload           any
}

func marshalExplorerJSON(v any) string {
	if v == nil {
		return "{}"
	}
	if s, ok := v.(string); ok {
		ts := strings.TrimSpace(s)
		if ts == "" {
			return "{}"
		}
		return ts
	}
	if b, ok := v.([]byte); ok {
		ts := strings.TrimSpace(string(b))
		if ts == "" {
			return "{}"
		}
		return ts
	}
	b, err := json.Marshal(v)
	if err != nil || len(b) == 0 {
		return "{}"
	}
	return string(b)
}

func upsertAccountSourceSnapshot(ctx context.Context, exec sqlExecer, in AccountSourceSnapshotInput) error {
	src := strings.ToLower(strings.TrimSpace(in.Source))
	if in.AccountID <= 0 || (src != "simplefin" && src != "plaid") {
		return nil
	}
	var balCur, balAvail any
	if in.BalanceCurrent != nil {
		balCur = round2(*in.BalanceCurrent)
	}
	if in.BalanceAvailable != nil {
		balAvail = round2(*in.BalanceAvailable)
	}
	rawJSON := marshalExplorerJSON(in.RawPayload)
	_, err := exec.Exec(ctx, `
		INSERT INTO fin.account_source_snapshots (
			account_id, source, external_account_id, institution_name, account_name,
			balance_current, balance_available, pending_total, balance_includes_pending,
			raw_payload, synced_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, NOW())
		ON CONFLICT (account_id, source) DO UPDATE SET
			external_account_id = COALESCE(NULLIF(EXCLUDED.external_account_id, ''), fin.account_source_snapshots.external_account_id),
			institution_name = COALESCE(NULLIF(EXCLUDED.institution_name, ''), fin.account_source_snapshots.institution_name),
			account_name = COALESCE(NULLIF(EXCLUDED.account_name, ''), fin.account_source_snapshots.account_name),
			balance_current = COALESCE(EXCLUDED.balance_current, fin.account_source_snapshots.balance_current),
			balance_available = COALESCE(EXCLUDED.balance_available, fin.account_source_snapshots.balance_available),
			pending_total = EXCLUDED.pending_total,
			balance_includes_pending = EXCLUDED.balance_includes_pending,
			raw_payload = EXCLUDED.raw_payload,
			synced_at = NOW()
	`, in.AccountID, src, strings.TrimSpace(in.ExternalAccountID), strings.TrimSpace(in.InstitutionName),
		strings.TrimSpace(in.AccountName), balCur, balAvail, round2(in.PendingTotal),
		in.BalanceIncludesPending, rawJSON)
	return err
}

func upsertAccountSourceTransaction(ctx context.Context, exec sqlExecer, in AccountSourceTxInput) error {
	src := strings.ToLower(strings.TrimSpace(in.Source))
	extID := strings.TrimSpace(in.ExternalTxID)
	if in.AccountID <= 0 || extID == "" || (src != "simplefin" && src != "plaid") {
		return nil
	}
	dt := normalizeFlexibleDate(in.PostedDate)
	rawJSON := marshalExplorerJSON(in.RawPayload)
	_, err := exec.Exec(ctx, `
		INSERT INTO fin.account_source_transactions (
			account_id, source, external_tx_id, posted_date, amount,
			description, merchant_name, pending, category,
			matched_transaction_id, raw_payload, synced_at
		)
		VALUES ($1, $2, $3, $4::date, $5, $6, $7, $8, $9, $10, $11::jsonb, NOW())
		ON CONFLICT (account_id, source, external_tx_id) DO UPDATE SET
			posted_date = EXCLUDED.posted_date,
			amount = EXCLUDED.amount,
			description = EXCLUDED.description,
			merchant_name = EXCLUDED.merchant_name,
			pending = EXCLUDED.pending,
			category = COALESCE(NULLIF(EXCLUDED.category, ''), fin.account_source_transactions.category),
			matched_transaction_id = COALESCE(EXCLUDED.matched_transaction_id, fin.account_source_transactions.matched_transaction_id),
			raw_payload = EXCLUDED.raw_payload,
			synced_at = NOW()
	`, in.AccountID, src, extID, dt, round2(in.Amount),
		strings.TrimSpace(in.Description), strings.TrimSpace(in.MerchantName),
		in.Pending, strings.TrimSpace(in.Category), in.MatchedTransactionID, rawJSON)
	return err
}

func refreshSourceSnapshotPendingTotal(ctx context.Context, exec sqlExecer, accountID int64, source string) {
	if accountID <= 0 || (source != "simplefin" && source != "plaid") {
		return
	}
	_, _ = exec.Exec(ctx, `
		UPDATE fin.account_source_snapshots s
		SET pending_total = COALESCE((
			SELECT SUM(ABS(t.amount))
			FROM fin.account_source_transactions t
			WHERE t.account_id = $1 AND t.source = $2 AND t.pending = TRUE
		), 0)
		WHERE s.account_id = $1 AND s.source = $2
	`, accountID, source)
}

// RedactExplorerTransaction enforces strict visibility redaction for Account Explorer transactions:
// non-owners viewing an 'obfuscated' account NEVER receive merchant_name, description, or raw_payload.
func RedactExplorerTransaction(tx map[string]any, visibility, ownerUserID, viewerUserID string) bool {
	if !ShouldObfuscateTransaction(visibility, ownerUserID, viewerUserID) {
		tx["obfuscated"] = false
		return false
	}
	tx["obfuscated"] = true
	tx["merchant_name"] = ObfuscatedPlaceholder
	tx["description"] = ""
	tx["raw_payload"] = map[string]any{"redacted": true, "reason": "obfuscated_visibility"}
	return true
}

// RedactExplorerSnapshot scrubs raw_payload for non-owners on non-full accounts while preserving balances.
func RedactExplorerSnapshot(snap map[string]any, visibility, ownerUserID, viewerUserID string) bool {
	vis := strings.ToLower(strings.TrimSpace(visibility))
	oUID := strings.TrimSpace(ownerUserID)
	vUID := strings.TrimSpace(viewerUserID)
	if vis == "" || vis == VisibilityFull || oUID == "" || vUID == "" || oUID == vUID {
		return false
	}
	snap["raw_payload"] = map[string]any{"redacted": true, "reason": vis + "_visibility"}
	return true
}

// ComputeAccountConnectedSources returns clean connected source list for a fin.accounts row.
func ComputeAccountConnectedSources(a map[string]any) (isSimpleFIN bool, isPlaid bool, sources []string) {
	isSimpleFIN = strings.TrimSpace(toString(a["external_id"])) != "" ||
		strings.EqualFold(strings.TrimSpace(toString(a["institution_provider"])), "simplefin")
	isPlaid = a["plaid_item_id"] != nil ||
		strings.TrimSpace(toString(a["plaid_account_id"])) != ""
	sources = make([]string, 0, 2)
	if isSimpleFIN {
		sources = append(sources, "simplefin")
	}
	if isPlaid {
		sources = append(sources, "plaid")
	}
	return isSimpleFIN, isPlaid, sources
}

// SuggestMatchingSimpleFINAccount scores existing accounts against a Plaid account by mask,
// institution, account type, and name tokens so SimpleFIN + Plaid combine into 1 record effortlessly.
func SuggestMatchingSimpleFINAccount(plaidInst, plaidName, plaidMask, plaidType string, existing []map[string]any) int64 {
	cleanMask := sanitizeLastFour(plaidMask)
	normInst := strings.ToLower(strings.TrimSpace(plaidInst))
	normName := strings.ToLower(strings.TrimSpace(plaidName))
	normType := strings.ToLower(strings.TrimSpace(plaidType))
	nameTokens := strings.Fields(reBadNameChars.ReplaceAllString(normName, " "))

	var bestID int64
	bestScore := 0
	for _, ea := range existing {
		if strings.TrimSpace(toString(ea["plaid_account_id"])) != "" {
			continue
		}
		score := 0
		eaMask := sanitizeLastFour(toString(ea["last_four"]))
		eaInst := strings.ToLower(strings.TrimSpace(toString(ea["institution_name"])))
		eaName := strings.ToLower(strings.TrimSpace(toString(ea["name"])))
		eaType := strings.ToLower(strings.TrimSpace(toString(ea["account_type"])))

		if cleanMask != "" && eaMask != "" && cleanMask == eaMask {
			score += 60
		}
		if normInst != "" && eaInst != "" && (strings.Contains(eaInst, normInst) || strings.Contains(normInst, eaInst)) {
			score += 25
		}
		if normType != "" && eaType != "" && normType == eaType {
			score += 15
		}
		for _, tok := range nameTokens {
			if len(tok) >= 3 && strings.Contains(eaName, tok) {
				score += 10
			}
		}
		if score > bestScore && score >= 40 {
			bestScore = score
			bestID = toInt64(ea["id"])
		}
	}
	return bestID
}

func (d *Domain) registerAccountExplorerRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/accounts/{id}/explorer", d.authWrap(d.handleGetAccountExplorer))
	mux.Handle("POST /api/accounts/{id}/explorer/sync", d.authWrap(d.handleSyncAccountExplorer))
}

func (d *Domain) handleGetAccountExplorer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account id")
		return
	}

	acct, err := queryRowMap(ctx, d.db, `
		SELECT a.*,
		       COALESCE(i.name, 'Manual') AS institution_name,
		       COALESCE(i.provider, 'manual') AS institution_provider
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.id = $1
	`, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	scope := d.resolveUserHouseholdScope(ctx)
	ownerID := strings.TrimSpace(toString(acct["owner_user_id"]))
	hhID := toInt64(acct["household_id"])
	vis := strings.TrimSpace(toString(acct["visibility"]))
	if vis == "" {
		vis = VisibilityFull
	}

	if !CanUserViewAccount(hhID, ownerID, scope) {
		writeErr(w, http.StatusNotFound, "Account not found")
		return
	}

	isSF, isPlaid, connectedSources := ComputeAccountConnectedSources(acct)
	acct["is_simplefin"] = isSF
	acct["is_plaid"] = isPlaid
	acct["connected_sources"] = connectedSources
	acct["has_explorer"] = len(connectedSources) > 0
	acct["is_owner"] = ownerID == "" || ownerID == scope.UserID
	txHidden := !CanUserViewAccountTransactions(vis, ownerID, scope.UserID)
	isObfuscated := ShouldObfuscateTransaction(vis, ownerID, scope.UserID)
	acct["transactions_hidden"] = txHidden

	sourceFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))
	if sourceFilter != "simplefin" && sourceFilter != "plaid" {
		sourceFilter = "all"
	}
	qText := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := queryInt(r, "limit", 200)
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}

	snapRows, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.account_source_snapshots
		WHERE account_id = $1
		ORDER BY source ASC
	`, accountID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	snapshots := make(map[string]any, 2)
	for _, s := range snapRows {
		src := toString(s["source"])
		RedactExplorerSnapshot(s, vis, ownerID, scope.UserID)
		snapshots[src] = s
	}

	// Strict visibility enforcement: non-owners on 'balance_only' receive ZERO raw transactions
	txRows := make([]map[string]any, 0)
	if !txHidden {
		where := []string{"st.account_id = $1"}
		args := []any{accountID}
		addArg := func(v any) string {
			args = append(args, v)
			return fmt.Sprintf("$%d", len(args))
		}
		if sourceFilter != "all" {
			where = append(where, "st.source = "+addArg(sourceFilter))
		}
		if qText != "" {
			like := "%" + qText + "%"
			p1 := addArg(like)
			if isObfuscated {
				// Guard against merchant/description search oracle on obfuscated accounts
				where = append(where, fmt.Sprintf("(st.category ILIKE %s OR TO_CHAR(st.posted_date, 'YYYY-MM-DD') ILIKE %s OR CAST(ABS(st.amount) AS TEXT) ILIKE %s)", p1, p1, p1))
			} else {
				where = append(where, fmt.Sprintf("(st.merchant_name ILIKE %s OR st.description ILIKE %s OR st.category ILIKE %s OR TO_CHAR(st.posted_date, 'YYYY-MM-DD') ILIKE %s OR CAST(ABS(st.amount) AS TEXT) ILIKE %s)", p1, p1, p1, p1, p1))
			}
		}
		limitParam := addArg(limit)
		rows, txErr := queryRowsMaps(ctx, d.db, fmt.Sprintf(`
			SELECT
				st.*,
				(st.matched_transaction_id IS NOT NULL) AS is_matched,
				lt.posted_date AS ledger_posted_date,
				lt.amount AS ledger_amount,
				lt.source AS ledger_source
			FROM fin.account_source_transactions st
			LEFT JOIN fin.transactions lt ON lt.id = st.matched_transaction_id
			WHERE %s
			ORDER BY st.posted_date DESC, st.id DESC
			LIMIT %s
		`, strings.Join(where, " AND "), limitParam), args...)
		if txErr != nil {
			writeErr(w, http.StatusInternalServerError, txErr.Error())
			return
		}
		for _, row := range rows {
			RedactExplorerTransaction(row, vis, ownerID, scope.UserID)
		}
		txRows = rows
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"account":             acct,
		"connected_sources":   connectedSources,
		"source":              sourceFilter,
		"snapshots":           snapshots,
		"transactions":        txRows,
		"transactions_hidden": txHidden,
		"obfuscated":          isObfuscated,
	})
}

func (d *Domain) handleSyncAccountExplorer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account id")
		return
	}

	acct, err := queryRowMap(ctx, d.db, `
		SELECT a.id, a.owner_user_id, a.household_id, a.external_id, a.plaid_item_id,
		       COALESCE(i.provider, 'manual') AS institution_provider
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.id = $1
	`, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	scope := d.resolveUserHouseholdScope(ctx)
	if !CanUserViewAccount(toInt64(acct["household_id"]), strings.TrimSpace(toString(acct["owner_user_id"])), scope) {
		writeErr(w, http.StatusNotFound, "Account not found")
		return
	}

	body, _ := decodeJSONMap(r)
	reqSource := strings.ToLower(strings.TrimSpace(mapString(body, "source", "all")))
	isSF, isPlaid, _ := ComputeAccountConnectedSources(acct)

	syncSummary := map[string]any{}
	if (reqSource == "all" || reqSource == "plaid") && isPlaid && acct["plaid_item_id"] != nil {
		res, pErr := d.syncPlaidItem(ctx, toInt64(acct["plaid_item_id"]))
		if pErr != nil {
			syncSummary["plaid_error"] = pErr.Error()
		} else {
			syncSummary["plaid"] = res
		}
	}
	if (reqSource == "all" || reqSource == "simplefin") && isSF {
		accessURL := d.resolveAndMirrorSimpleFINURL(ctx)
		if accessURL == "" {
			syncSummary["simplefin_error"] = "SimpleFIN is not configured"
		} else {
			res, sErr := d.syncSimpleFINToDB(ctx, accessURL, 42)
			if sErr != nil {
				syncSummary["simplefin_error"] = sErr.Error()
			} else {
				syncSummary["simplefin"] = res
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"synced": syncSummary,
	})
}
