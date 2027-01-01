package domain

import (
	"testing"
	"time"
)

func TestPerUserAccountVisibilityMatrix(t *testing.T) {
	owner := "11111111-1111-1111-1111-111111111111"
	spouse := "22222222-2222-2222-2222-222222222222"

	// full: both owner & other household user see account AND transactions
	if !CanUserViewAccount("full", owner, spouse) || !CanUserViewAccountTransactions("full", owner, spouse) {
		t.Fatalf("expected full visibility to allow other user to see account & transactions")
	}

	// balance_only: other household user sees account balance ONLY (ZERO transactions!)
	if !CanUserViewAccount("balance_only", owner, spouse) {
		t.Fatalf("expected balance_only to allow other user to see account balance")
	}
	if CanUserViewAccountTransactions("balance_only", owner, spouse) {
		t.Fatalf("expected balance_only to HIDE individual transactions from other user")
	}
	if !CanUserViewAccountTransactions("balance_only", owner, owner) {
		t.Fatalf("expected owner to see transactions on own balance_only account")
	}

	// private: hidden completely from other user; visible to owner
	if CanUserViewAccount("private", owner, spouse) || CanUserViewAccountTransactions("private", owner, spouse) {
		t.Fatalf("expected private account to hide both account & transactions from other user")
	}
	if !CanUserViewAccount("private", owner, owner) || !CanUserViewAccountTransactions("private", owner, owner) {
		t.Fatalf("expected owner to see own private account & transactions")
	}
}

func TestComputeRunningBalances_CheckingWithPending(t *testing.T) {
	// Checking posted balance = $1,000.00 (excludes pending).
	// Transactions newest-first:
	// - Pending -$40.00 (Jan 12) -> projected running balance = $960.00 (pending=true)
	// - Posted  -$100.00 (Jan 10) -> balance after = $1,000.00 (before was $1,100.00)
	// - Posted  +$500.00 (Jan 05) -> balance after = $1,100.00 (before was $600.00)
	// - Posted  -$200.00 (Jan 01) -> balance after = $600.00
	acct := RunningBalanceAccount{
		AccountID:              1,
		AccountType:            "checking",
		PostedBalance:          1000.00,
		BalanceIncludesPending: false,
	}
	txs := []RunningBalanceTx{
		{ID: 4, AccountID: 1, PostedDate: time.Date(2027, 1, 12, 0, 0, 0, 0, time.UTC), Amount: -40.00, IsPending: true},
		{ID: 3, AccountID: 1, PostedDate: time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC), Amount: -100.00, IsPending: false},
		{ID: 2, AccountID: 1, PostedDate: time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC), Amount: 500.00, IsPending: false},
		{ID: 1, AccountID: 1, PostedDate: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Amount: -200.00, IsPending: false},
	}

	got := ComputeRunningBalances(acct, txs)
	if got[4].Balance != 960 || !got[4].IsPending {
		t.Fatalf("expected pending tx4 running_balance=960 (pending=true), got %+v", got[4])
	}
	if got[3].Balance != 1000 || got[3].IsPending {
		t.Fatalf("expected posted tx3 running_balance=1000, got %+v", got[3])
	}
	if got[2].Balance != 1100 {
		t.Fatalf("expected posted tx2 running_balance=1100, got %+v", got[2])
	}
	if got[1].Balance != 600 {
		t.Fatalf("expected posted tx1 running_balance=600, got %+v", got[1])
	}
}

func TestComputeRunningBalances_CreditCardPositiveDebt(t *testing.T) {
	// Credit card posted balance = $500 owed.
	// - Pending -$84.20 charge -> projected balance = $584.20 (pending=true)
	// - Posted  -$150.00 charge -> balance after = $500.00 (before was $350.00)
	// - Posted  +$200.00 payment -> balance after = $350.00 (before was $550.00)
	acct := RunningBalanceAccount{
		AccountID:     2,
		AccountType:   "credit_card",
		PostedBalance: 500.00,
	}
	txs := []RunningBalanceTx{
		{ID: 13, AccountID: 2, Amount: -84.20, IsPending: true},
		{ID: 12, AccountID: 2, Amount: -150.00, IsPending: false},
		{ID: 11, AccountID: 2, Amount: 200.00, IsPending: false},
	}

	got := ComputeRunningBalances(acct, txs)
	if got[13].Balance != 584.20 || !got[13].IsPending {
		t.Fatalf("expected pending CC tx13=584.20, got %+v", got[13])
	}
	if got[12].Balance != 500.00 {
		t.Fatalf("expected posted CC tx12=500.00, got %+v", got[12])
	}
	if got[11].Balance != 350.00 {
		t.Fatalf("expected posted CC tx11=350.00, got %+v", got[11])
	}
}
