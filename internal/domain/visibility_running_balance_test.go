package domain

import (
	"math"
	"testing"
	"time"
)

func TestIndependentUsersAndHouseholdIsolation(t *testing.T) {
	userA := "00000000-0000-0000-0000-00000000000a"
	userB := "00000000-0000-0000-0000-00000000000b"
	userC := "00000000-0000-0000-0000-00000000000c"

	// Independent users (HouseholdID == 0) ONLY see their own accounts
	indepA := HouseholdScope{UserID: userA, HouseholdID: 0}
	indepB := HouseholdScope{UserID: userB, HouseholdID: 0}
	if !CanUserAccessAccountInScope(0, userA, indepA) {
		t.Fatalf("independent user A should see own account")
	}
	if CanUserAccessAccountInScope(0, userA, indepB) {
		t.Fatalf("independent user B must NOT see independent user A's account")
	}
	if CanUserAccessAccountInScope(42, userA, indepB) {
		t.Fatalf("independent user B must NOT see household 42's account before accepting invite")
	}

	// Once user B accepts invite into household 42, both see household 42 accounts,
	// while independent user C (or household 99) remains strictly isolated
	hhA := HouseholdScope{UserID: userA, HouseholdID: 42, IsOwner: true, ActiveMemberCount: 2}
	hhB := HouseholdScope{UserID: userB, HouseholdID: 42, IsOwner: false, ActiveMemberCount: 2}
	hhOther := HouseholdScope{UserID: userC, HouseholdID: 99, IsOwner: true, ActiveMemberCount: 1}

	if !CanUserAccessAccountInScope(42, userA, hhB) {
		t.Fatalf("household member B should see household 42 account owned by A")
	}
	if !CanUserAccessAccountInScope(42, userB, hhA) {
		t.Fatalf("household owner A should see household 42 account owned by B")
	}
	if CanUserAccessAccountInScope(42, userA, hhOther) {
		t.Fatalf("member of household 99 must NOT see household 42 account")
	}
}

func TestHouseholdOwnerTransferRules(t *testing.T) {
	owner := "00000000-0000-0000-0000-000000000001"
	member := "00000000-0000-0000-0000-000000000002"

	// Solo household (1 active member) cannot transfer ownership
	if err := CanTransferHouseholdOwner(owner, owner, 1, true); err == nil {
		t.Fatalf("expected error when transferring ownership with < 2 active members")
	}
	// Non-owner cannot transfer ownership even with 2+ members
	if err := CanTransferHouseholdOwner(member, owner, 2, true); err == nil {
		t.Fatalf("expected error when non-owner attempts ownership transfer")
	}
	// Target must be an active member (not pending invite)
	if err := CanTransferHouseholdOwner(owner, owner, 2, false); err == nil {
		t.Fatalf("expected error when target is not an active member")
	}
	// Owner with 2+ active members transferring to active member succeeds
	if err := CanTransferHouseholdOwner(owner, owner, 2, true); err != nil {
		t.Fatalf("expected valid ownership transfer to succeed, got %v", err)
	}
}

func TestThreeTierVisibilityAndObfuscatedRedaction(t *testing.T) {
	owner := "00000000-0000-0000-0000-000000000001"
	spouse := "00000000-0000-0000-0000-000000000002"

	// 'private' is completely removed and must be rejected!
	if IsValidAccountVisibility("private") {
		t.Fatalf("expected 'private' visibility to be rejected")
	}
	for _, valid := range []string{"full", "obfuscated", "balance_only"} {
		if !IsValidAccountVisibility(valid) {
			t.Fatalf("expected %q to be valid visibility", valid)
		}
	}

	// 1. 'full': both owner & household member see unredacted transactions
	if !CanUserViewAccountTransactions("full", owner, spouse) {
		t.Fatalf("full: spouse should see transactions")
	}
	txFull := map[string]any{
		"amount":          -42.50,
		"posted_date":     "2026-05-10",
		"running_balance": 1200.00,
		"category_name":   "Dining",
		"merchant_name":   "Corner Cafe",
		"description":     "Lunch order #123",
		"notes":           "With coworker",
	}
	if RedactTransactionMap(txFull, "full", owner, spouse) {
		t.Fatalf("full: must NOT redact transactions")
	}
	if txFull["merchant_name"] != "Corner Cafe" || txFull["obfuscated"] != false {
		t.Fatalf("full: unexpected redaction: %+v", txFull)
	}

	// 2. 'obfuscated':
	//    - Owner sees real merchant/description/notes
	//    - Spouse STILL sees row + exact amount, date, running balance, category,
	//      with ZERO raw merchant/description/notes leakage and obfuscated=true!
	if !CanUserViewAccountTransactions("obfuscated", owner, spouse) {
		t.Fatalf("obfuscated: spouse must still see transaction rows")
	}
	txOwner := map[string]any{
		"amount":          -89.95,
		"posted_date":     "2026-05-11",
		"running_balance": 1110.05,
		"category_name":   "Gifts",
		"merchant_name":   "Secret Gift Boutique",
		"description":     "Anniversary surprise",
		"notes":           "Hidden note",
	}
	if RedactTransactionMap(txOwner, "obfuscated", owner, owner) {
		t.Fatalf("obfuscated: owner must NOT be redacted")
	}
	if txOwner["merchant_name"] != "Secret Gift Boutique" || txOwner["obfuscated"] != false {
		t.Fatalf("obfuscated: owner lost real fields: %+v", txOwner)
	}

	txSpouse := map[string]any{
		"amount":           -89.95,
		"posted_date":      "2026-05-11",
		"running_balance":  1110.05,
		"category_name":    "Gifts",
		"merchant_name":    "Secret Gift Boutique",
		"description":      "Anniversary surprise",
		"notes":            "Hidden note",
		"raw_merchant":     "SECRET GIFT BOUTIQUE #44",
		"budget_line_name": "Gift Budget",
		"receipt_id":       int64(77),
		"has_receipt":      true,
	}
	if !RedactTransactionMap(txSpouse, "obfuscated", owner, spouse) {
		t.Fatalf("obfuscated: expected redaction for non-owner")
	}
	if txSpouse["obfuscated"] != true {
		t.Fatalf("expected obfuscated=true")
	}
	if txSpouse["merchant_name"] != ObfuscatedPlaceholder || txSpouse["description"] != "" || txSpouse["notes"] != "" || txSpouse["raw_merchant"] != "" || txSpouse["budget_line_name"] != nil {
		t.Fatalf("obfuscated: leaked sensitive text to non-owner: %+v", txSpouse)
	}
	// Exact amount, date, running balance, and category MUST be preserved!
	if txSpouse["amount"] != -89.95 || txSpouse["posted_date"] != "2026-05-11" || txSpouse["running_balance"] != 1110.05 || txSpouse["category_name"] != "Gifts" {
		t.Fatalf("obfuscated: must preserve amount, date, running_balance, category: %+v", txSpouse)
	}

	// 3. 'balance_only': owner sees txs; spouse sees ZERO txs (balance tile still visible in household)
	if !CanUserViewAccountTransactions("balance_only", owner, owner) {
		t.Fatalf("balance_only: owner should see own transactions")
	}
	if CanUserViewAccountTransactions("balance_only", owner, spouse) {
		t.Fatalf("balance_only: spouse must see ZERO transactions")
	}
}

func TestComputeRunningBalances_CheckingWithPending(t *testing.T) {
	acct := RunningBalanceAccount{
		AccountID:              1,
		AccountType:            "checking",
		PostedBalance:          1000.00,
		BalanceIncludesPending: false,
	}
	txs := []RunningBalanceTx{
		{ID: 103, AccountID: 1, PostedDate: time.Date(2026, 5, 12, 0, 0, 0, 0, time.UTC), Amount: -50.00, IsPending: true},
		{ID: 102, AccountID: 1, PostedDate: time.Date(2026, 5, 11, 0, 0, 0, 0, time.UTC), Amount: -100.00, IsPending: false},
		{ID: 101, AccountID: 1, PostedDate: time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC), Amount: 300.00, IsPending: false},
	}

	res := ComputeRunningBalances(acct, txs)
	if math.Abs(res[102].Balance-1000.00) > 0.001 || res[102].IsPending {
		t.Fatalf("tx 102 expected posted running balance 1000.00, got %+v", res[102])
	}
	if math.Abs(res[101].Balance-1100.00) > 0.001 || res[101].IsPending {
		t.Fatalf("tx 101 expected posted running balance 1100.00, got %+v", res[101])
	}
	if math.Abs(res[103].Balance-950.00) > 0.001 || !res[103].IsPending {
		t.Fatalf("tx 103 expected pending running balance 950.00, got %+v", res[103])
	}
}

func TestComputeRunningBalances_CreditCardPositiveDebt(t *testing.T) {
	acct := RunningBalanceAccount{
		AccountID:              2,
		AccountType:            "credit_card",
		PostedBalance:          500.00,
		BalanceIncludesPending: false,
	}
	txs := []RunningBalanceTx{
		{ID: 203, AccountID: 2, PostedDate: time.Date(2026, 5, 12, 0, 0, 0, 0, time.UTC), Amount: -40.00, IsPending: true},
		{ID: 202, AccountID: 2, PostedDate: time.Date(2026, 5, 11, 0, 0, 0, 0, time.UTC), Amount: -120.00, IsPending: false},
		{ID: 201, AccountID: 2, PostedDate: time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC), Amount: 200.00, IsPending: false},
	}

	res := ComputeRunningBalances(acct, txs)
	if math.Abs(res[202].Balance-500.00) > 0.001 {
		t.Fatalf("tx 202 expected CC balance 500.00, got %+v", res[202])
	}
	if math.Abs(res[201].Balance-380.00) > 0.001 {
		t.Fatalf("tx 201 expected CC balance 380.00, got %+v", res[201])
	}
	if math.Abs(res[203].Balance-540.00) > 0.001 || !res[203].IsPending {
		t.Fatalf("tx 203 expected pending CC balance 540.00, got %+v", res[203])
	}
}
