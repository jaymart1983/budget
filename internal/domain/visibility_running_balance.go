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
// Per-User Account Ownership & Visibility Enforcement
// ('full' | 'balance_only' | 'private')
// ---------------------------------------------------------------------------

var validAccountVisibilities = map[string]bool{
	"full":         true,
	"balance_only": true,
	"private":      true,
}

func currentAuthUserID(ctx context.Context) string {
	if u, ok := auth.UserFromContext(ctx); ok && u != nil {
		return strings.TrimSpace(u.ID)
	}
	return ""
}

// accountVisibleSQL returns a SQL predicate enforcing account visibility for account listings & balances:
// - 'full' and 'balance_only' accounts are visible to all household users
// - 'private' accounts are visible ONLY to their owner_user_id
func accountVisibleSQL(alias, uidParam string) string {
	return fmt.Sprintf(
		"(COALESCE(%s.visibility, 'full') <> 'private' OR %s.owner_user_id IS NULL OR %s.owner_user_id::text = %s)",
		alias, alias, alias, uidParam,
	)
}

// transactionsVisibleSQL returns a SQL predicate enforcing strict transaction privacy:
// - 'full' accounts expose individual transactions to all household users
// - 'balance_only' and 'private' accounts expose ZERO individual transactions to non-owners
func transactionsVisibleSQL(alias, uidParam string) string {
	return fmt.Sprintf(
		"(COALESCE(%s.visibility, 'full') = 'full' OR %s.owner_user_id IS NULL OR %s.owner_user_id::text = %s)",
		alias, alias, alias, uidParam,
	)
}

// CanUserViewAccount evaluates pure Go account-level visibility rules (for tests & handlers).
func CanUserViewAccount(visibility, ownerUserID, viewerUserID string) bool {
	vis := strings.ToLower(strings.TrimSpace(visibility))
	if vis == "" {
		vis = "full"
	}
	if vis != "private" {
		return true
	}
	if strings.TrimSpace(ownerUserID) == "" {
		return true
	}
	return strings.TrimSpace(ownerUserID) == strings.TrimSpace(viewerUserID)
}

// CanUserViewAccountTransactions evaluates pure Go transaction-level visibility rules.
func CanUserViewAccountTransactions(visibility, ownerUserID, viewerUserID string) bool {
	vis := strings.ToLower(strings.TrimSpace(visibility))
	if vis == "" || vis == "full" {
		return true
	}
	if strings.TrimSpace(ownerUserID) == "" {
		return true
	}
	return strings.TrimSpace(ownerUserID) == strings.TrimSpace(viewerUserID)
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
//
// Sign convention:
// - Checking / Savings / Asset (or negatively stored CC balance):
//     outflow is negative (-$50), inflow is positive (+$100).
//     Walking backward from authoritative postedBalance:
//       rowBalance = cur; nextOlder = cur - tx.Amount.
// - Positively stored Liability (Credit Card / Loan where current_balance >= 0 represents amount owed):
//     charge is negative (-$50 increases owed balance by +$50), payment is positive (+$200 reduces debt by $200).
//     Walking backward from authoritative postedBalance:
//       rowBalance = cur; nextOlder = cur + tx.Amount.
// - Pending transactions sit chronologically above posted transactions and show projected balance
//   including pending (with IsPending = true).
func ComputeRunningBalances(acct RunningBalanceAccount, txsDesc []RunningBalanceTx) map[int64]RunningBalanceEntry {
	out := make(map[int64]RunningBalanceEntry, len(txsDesc))
	if len(txsDesc) == 0 {
		return out
	}

	isLiability := alLiabilityAccountTypes[strings.ToLower(strings.TrimSpace(acct.AccountType))]
	positiveDebt := isLiability && acct.PostedBalance >= 0

	// Helper: signed effect of tx.Amount on the displayed account balance
	// (how much the transaction CHANGED the displayed balance when it occurred)
	deltaFor := func(amt float64) float64 {
		if positiveDebt {
			return round2(-amt)
		}
		return round2(amt)
	}

	// Separate pending vs posted while preserving newest-first order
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

	// Authoritative posted balance (strip pending delta if provider's balance already included pending)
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

	// Fetch all transactions from minDate forward for those accounts so backward walk from today's balance is exact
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
