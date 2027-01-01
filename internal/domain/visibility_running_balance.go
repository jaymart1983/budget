package domain

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
)

// ---------------------------------------------------------------------------
// Independent Users + Household Isolation + 3-Tier Account Visibility
// ('full' | 'obfuscated' | 'balance_only') — 'private' is explicitly rejected
// ---------------------------------------------------------------------------

var validAccountVisibilities = map[string]bool{
	"full":         true,
	"obfuscated":   true,
	"balance_only": true,
}

const (
	VisibilityFull        = "full"
	VisibilityObfuscated  = "obfuscated"
	VisibilityBalanceOnly = "balance_only"
	ObfuscatedPlaceholder = "Private Transaction"
)

func IsValidAccountVisibility(v string) bool {
	return validAccountVisibilities[strings.ToLower(strings.TrimSpace(v))]
}

func currentAuthUserID(ctx context.Context) string {
	if u, ok := auth.UserFromContext(ctx); ok && u != nil {
		return strings.TrimSpace(u.ID)
	}
	return ""
}

// accountVisibleSQL returns a SQL predicate enforcing Independent-User vs Household account isolation:
// - If viewer is in a household (hhIDParam > 0): sees all accounts in that household + own accounts.
// - If viewer is an independent user (hhIDParam == 0 and uidParam != ''): sees ONLY own accounts
//   (plus legacy unowned/unlinked accounts only when uidParam == '' in unauthenticated/system contexts).
// All 3 visibility modes ('full', 'obfuscated', 'balance_only') keep the account tile & balance visible
// to members of the same household.
func accountVisibleSQL(alias, uidParam, hhIDParam string) string {
	return fmt.Sprintf(
		"((%s = '' AND %s = 0) OR (%s.owner_user_id IS NOT NULL AND %s.owner_user_id::text = %s) OR (%s > 0 AND %s.household_id = %s))",
		uidParam, hhIDParam,
		alias, alias, uidParam,
		hhIDParam, alias, hhIDParam,
	)
}

// transactionsVisibleSQL returns a SQL predicate enforcing both household isolation AND
// strict 3-tier transaction visibility:
// - 'full' and 'obfuscated' accounts return individual transaction rows to household members
//   (with 'obfuscated' scrubbed server-side via RedactTransactionMap before JSON serialization).
// - 'balance_only' accounts return ZERO individual transactions to non-owners.
func transactionsVisibleSQL(alias, uidParam, hhIDParam string) string {
	return fmt.Sprintf(
		"(%s AND (COALESCE(%s.visibility, 'full') IN ('full', 'obfuscated') OR %s.owner_user_id IS NULL OR %s.owner_user_id::text = %s OR %s = ''))",
		accountVisibleSQL(alias, uidParam, hhIDParam),
		alias, alias, alias, uidParam, uidParam,
	)
}

// CanUserAccessAccountInScope evaluates pure Go household + independent-user isolation.
func CanUserAccessAccountInScope(acctHouseholdID int64, acctOwnerID string, viewer HouseholdScope) bool {
	vUID := strings.TrimSpace(viewer.UserID)
	oUID := strings.TrimSpace(acctOwnerID)
	if vUID == "" && viewer.HouseholdID == 0 {
		return true
	}
	if oUID != "" && oUID == vUID {
		return true
	}
	if viewer.HouseholdID > 0 && acctHouseholdID > 0 && acctHouseholdID == viewer.HouseholdID {
		return true
	}
	return false
}

// CanUserViewAccount evaluates whether viewer can see the account tile/balance.
func CanUserViewAccount(acctHouseholdID int64, acctOwnerID string, viewer HouseholdScope) bool {
	return CanUserAccessAccountInScope(acctHouseholdID, acctOwnerID, viewer)
}

// CanUserViewAccountTransactions evaluates pure Go transaction-level visibility rules
// (assuming the account is already in the viewer's household/independent scope).
func CanUserViewAccountTransactions(visibility, ownerUserID, viewerUserID string) bool {
	vis := strings.ToLower(strings.TrimSpace(visibility))
	if vis == "" || vis == VisibilityFull || vis == VisibilityObfuscated {
		return true
	}
	if strings.TrimSpace(ownerUserID) == "" || strings.TrimSpace(viewerUserID) == "" {
		return true
	}
	return strings.TrimSpace(ownerUserID) == strings.TrimSpace(viewerUserID)
}

// ShouldObfuscateTransaction returns true iff the account is set to 'obfuscated'
// and the viewer is NOT the account owner.
func ShouldObfuscateTransaction(visibility, ownerUserID, viewerUserID string) bool {
	vis := strings.ToLower(strings.TrimSpace(visibility))
	if vis != VisibilityObfuscated {
		return false
	}
	oUID := strings.TrimSpace(ownerUserID)
	vUID := strings.TrimSpace(viewerUserID)
	if oUID == "" || vUID == "" {
		return false
	}
	return oUID != vUID
}

// RedactTransactionMap scrubs sensitive merchant/description/memo/notes fields server-side
// for non-owners viewing an 'obfuscated' account while preserving exact amount, date,
// running balance, and category. Never leaks raw strings in API JSON!
func RedactTransactionMap(tx map[string]any, visibility, ownerUserID, viewerUserID string) bool {
	if !ShouldObfuscateTransaction(visibility, ownerUserID, viewerUserID) {
		tx["obfuscated"] = false
		return false
	}
	tx["obfuscated"] = true
	tx["merchant_name"] = ObfuscatedPlaceholder
	tx["description"] = ""
	tx["notes"] = ""
	if _, ok := tx["raw_merchant"]; ok {
		tx["raw_merchant"] = ""
	}
	if _, ok := tx["budget_line_name"]; ok {
		tx["budget_line_name"] = nil
	}
	if _, ok := tx["receipt_id"]; ok {
		tx["receipt_id"] = nil
	}
	if _, ok := tx["has_receipt"]; ok {
		tx["has_receipt"] = false
	}
	return true
}

// ---------------------------------------------------------------------------
// Exact Chronological Ledger Running Account Balance Computation
// ---------------------------------------------------------------------------

// RunningBalanceTx is a minimal transaction record ordered newest-first for running balance math.
type RunningBalanceTx struct {
	ID         int64
	AccountID  int64
	PostedDate time.Time
	Amount     float64
	IsPending  bool
}

// RunningBalanceAccount captures an account's authoritative current posted balance & sign convention.
type RunningBalanceAccount struct {
	AccountID              int64
	AccountType            string
	PostedBalance          float64
	BalanceIncludesPending bool
}

// RunningBalanceEntry holds the exact running balance at a given transaction row.
type RunningBalanceEntry struct {
	Balance   float64
	IsPending bool
}

// ComputeRunningBalances computes the exact account running balance immediately after each transaction.
// Input txs MUST be ordered newest-first (posted_date DESC, id DESC) for a single account.
func ComputeRunningBalances(acct RunningBalanceAccount, txsDesc []RunningBalanceTx) map[int64]RunningBalanceEntry {
	out := make(map[int64]RunningBalanceEntry, len(txsDesc))
	if len(txsDesc) == 0 {
		return out
	}

	isLiability := alLiabilityAccountTypes[strings.ToLower(strings.TrimSpace(acct.AccountType))]
	positiveDebt := isLiability && acct.PostedBalance >= 0

	deltaFor := func(amt float64) float64 {
		if positiveDebt {
			return round2(-amt)
		}
		return round2(amt)
	}

	pendingDesc := make([]RunningBalanceTx, 0)
	postedDesc := make([]RunningBalanceTx, 0, len(txsDesc))
	var sumPendingDelta float64
	for _, t := range txsDesc {
		if t.IsPending {
			pendingDesc = append(pendingDesc, t)
			sumPendingDelta += deltaFor(t.Amount)
		} else {
			postedDesc = append(postedDesc, t)
		}
	}

	postedAnchor := round2(acct.PostedBalance)
	if acct.BalanceIncludesPending {
		postedAnchor = round2(postedAnchor - sumPendingDelta)
	}

	// 1. Walk backward through posted transactions from postedAnchor
	cur := postedAnchor
	for _, t := range postedDesc {
		out[t.ID] = RunningBalanceEntry{
			Balance:   round2(cur),
			IsPending: false,
		}
		cur = round2(cur - deltaFor(t.Amount))
	}

	// 2. Walk forward through pending transactions (oldest pending -> newest pending) starting at postedAnchor
	curPending := postedAnchor
	for i := len(pendingDesc) - 1; i >= 0; i-- {
		t := pendingDesc[i]
		curPending = round2(curPending + deltaFor(t.Amount))
		out[t.ID] = RunningBalanceEntry{
			Balance:   round2(curPending),
			IsPending: true,
		}
	}

	return out
}

// enrichTransactionsWithRunningBalances computes and attaches running_balance & running_balance_pending
// for every transaction row returned by GET /api/transactions (works for single-account AND All Accounts).
func (d *Domain) enrichTransactionsWithRunningBalances(ctx context.Context, txs []map[string]any) {
	if len(txs) == 0 {
		return
	}

	acctIDs := make([]int64, 0, 8)
	seenAcct := make(map[int64]bool)
	var minDate time.Time
	for _, tx := range txs {
		aid := toInt64(tx["account_id"])
		if aid > 0 && !seenAcct[aid] {
			seenAcct[aid] = true
			acctIDs = append(acctIDs, aid)
		}
		if dtStr := strings.TrimSpace(toString(tx["posted_date"])); len(dtStr) >= 10 {
			if dt, err := time.Parse("2006-01-02", dtStr[:10]); err == nil {
				if minDate.IsZero() || dt.Before(minDate) {
					minDate = dt
				}
			}
		}
	}
	if len(acctIDs) == 0 {
		return
	}
	if minDate.IsZero() {
		minDate = time.Now().UTC().AddDate(0, -3, 0)
	}

	acctRows, err := queryRowsMaps(ctx, d.db, `
		SELECT id, account_type,
		       COALESCE(balance_current, current_balance, 0) AS posted_balance,
		       COALESCE(balance_includes_pending, FALSE) AS balance_includes_pending
		FROM fin.accounts
		WHERE id = ANY($1)
	`, acctIDs)
	if err != nil {
		return
	}
	acctMeta := make(map[int64]RunningBalanceAccount, len(acctRows))
	for _, a := range acctRows {
		id := toInt64(a["id"])
		acctMeta[id] = RunningBalanceAccount{
			AccountID:              id,
			AccountType:            toString(a["account_type"]),
			PostedBalance:          round2(toFloat(a["posted_balance"])),
			BalanceIncludesPending: toBool(a["balance_includes_pending"]),
		}
	}

	histRows, err := queryRowsMaps(ctx, d.db, `
		SELECT id, account_id, posted_date, amount, COALESCE(is_pending, FALSE) AS is_pending
		FROM fin.transactions
		WHERE account_id = ANY($1)
		  AND posted_date >= $2
		ORDER BY account_id ASC, posted_date DESC, id DESC
	`, acctIDs, minDate)
	if err != nil {
		return
	}

	byAcct := make(map[int64][]RunningBalanceTx, len(acctIDs))
	for _, r := range histRows {
		aid := toInt64(r["account_id"])
		var dt time.Time
		if ds := strings.TrimSpace(toString(r["posted_date"])); len(ds) >= 10 {
			dt, _ = time.Parse("2006-01-02", ds[:10])
		}
		byAcct[aid] = append(byAcct[aid], RunningBalanceTx{
			ID:         toInt64(r["id"]),
			AccountID:  aid,
			PostedDate: dt,
			Amount:     round2(toFloat(r["amount"])),
			IsPending:  toBool(r["is_pending"]),
		})
	}

	balByTxID := make(map[int64]RunningBalanceEntry, len(histRows))
	for aid, list := range byAcct {
		meta, ok := acctMeta[aid]
		if !ok {
			continue
		}
		res := ComputeRunningBalances(meta, list)
		for tid, entry := range res {
			balByTxID[tid] = entry
		}
	}

	for _, tx := range txs {
		tid := toInt64(tx["id"])
		if entry, ok := balByTxID[tid]; ok {
			tx["running_balance"] = entry.Balance
			tx["running_balance_pending"] = entry.IsPending
		} else {
			tx["running_balance"] = nil
			tx["running_balance_pending"] = false
		}
	}
}

// ComputePendingDisplaySummary builds crystal-clear posted/pending/available balance metadata.
func ComputePendingDisplaySummary(
	postedBalance float64,
	availableBalance *float64,
	pendingTotal float64,
	includesPending bool,
) map[string]any {
	pAbs := round2(math.Abs(pendingTotal))
	subtitle := "Posted balance"
	if pAbs > 0 {
		if includesPending {
			subtitle = fmt.Sprintf("Includes %s pending", fmtFlowDollar(pAbs))
		} else {
			subtitle = fmt.Sprintf("Posted balance · excludes %s pending", fmtFlowDollar(pAbs))
		}
	}
	res := map[string]any{
		"posted_balance":           round2(postedBalance),
		"pending_total":            pAbs,
		"balance_includes_pending": includesPending,
		"balance_subtitle":         subtitle,
	}
	if availableBalance != nil {
		res["available_balance"] = round2(*availableBalance)
	}
	return res
}
