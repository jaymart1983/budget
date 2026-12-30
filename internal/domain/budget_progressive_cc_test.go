package domain

import (
	"math"
	"testing"
)

func progAlmostEqual(a, b float64) bool {
	return math.Abs(a-b) < 0.005
}

func TestComputeProgressiveLineMetrics(t *testing.T) {
	// 1. Multi-linked + manual paid without override (auto remaining)
	m1 := ComputeProgressiveLineMetrics(ProgressiveLineInput{
		ExpectedAmount:   1200,
		LinkedPaidTotal:  425.50,
		ManualPaidAmount: 74.50,
	})
	if !progAlmostEqual(m1.TotalPaid, 500) || !progAlmostEqual(m1.Remaining, 700) || !progAlmostEqual(m1.EffectiveBudget, 1200) || m1.HasRemainingOverride {
		t.Fatalf("unexpected auto metrics: %+v", m1)
	}
	if !progAlmostEqual(m1.PctUsed, 41.67) {
		t.Fatalf("expected pct_used ~41.67, got %.2f", m1.PctUsed)
	}

	// 2. Per-month estimated_remaining_override (adjusts remaining & effective budget directly)
	overrideLow := 250.0
	m2 := ComputeProgressiveLineMetrics(ProgressiveLineInput{
		ExpectedAmount:             1200,
		LinkedPaidTotal:            425.50,
		ManualPaidAmount:           74.50,
		EstimatedRemainingOverride: &overrideLow,
	})
	if !m2.HasRemainingOverride || !progAlmostEqual(m2.Remaining, 250) || !progAlmostEqual(m2.EffectiveBudget, 750) || !progAlmostEqual(m2.Overage, 0) {
		t.Fatalf("unexpected lowered override metrics: %+v", m2)
	}

	// 3. Per-month override higher than expected (tracks overage cleanly)
	overrideHigh := 900.0
	m3 := ComputeProgressiveLineMetrics(ProgressiveLineInput{
		ExpectedAmount:             1200,
		LinkedPaidTotal:            500,
		ManualPaidAmount:           100,
		EstimatedRemainingOverride: &overrideHigh,
	})
	if !progAlmostEqual(m3.Remaining, 900) || !progAlmostEqual(m3.EffectiveBudget, 1500) || !progAlmostEqual(m3.Overage, 300) {
		t.Fatalf("unexpected over-budget override metrics: %+v", m3)
	}

	// 4. Explicit $0 remaining override ("done spending this month")
	zero := 0.0
	m4 := ComputeProgressiveLineMetrics(ProgressiveLineInput{
		ExpectedAmount:             1200,
		LinkedPaidTotal:            400,
		EstimatedRemainingOverride: &zero,
	})
	if !m4.HasRemainingOverride || !progAlmostEqual(m4.Remaining, 0) || !progAlmostEqual(m4.EffectiveBudget, 400) || !progAlmostEqual(m4.PctUsed, 100) {
		t.Fatalf("unexpected zero remaining override metrics: %+v", m4)
	}
}

func TestBuildAccountBreakdown(t *testing.T) {
	groups, ccTotal := BuildAccountBreakdown([]AccountBreakdownLineInput{
		{ID: 1, Name: "Groceries", ItemKind: "progressive", FundingAccountID: 20, AccountCode: "CC-1", AccountName: "Sample Rewards Card", AccountType: "credit_card", Budgeted: 900, Paid: 400, Remaining: 500},
		{ID: 2, Name: "Mortgage", ItemKind: "bill", FundingAccountID: 10, AccountCode: "CHK-1", AccountName: "Primary Checking", AccountType: "checking", Budgeted: 2200, Paid: 2200, Remaining: 0, IsPaid: true},
		{ID: 3, Name: "Dining", ItemKind: "variable_bucket", FundingAccountID: 20, AccountCode: "CC-1", AccountName: "Sample Rewards Card", AccountType: "credit_card", Budgeted: 300, Paid: 150, Remaining: 150},
		{ID: 4, Name: "Power", ItemKind: "bill", FundingAccountID: 10, AccountCode: "CHK-1", AccountName: "Primary Checking", AccountType: "checking", Budgeted: 180, Paid: 0, Remaining: 180},
	})

	if len(groups) != 2 {
		t.Fatalf("expected 2 account groups, got %d", len(groups))
	}
	// Checking must sort before Credit Card
	if !groups[0].IsChecking || groups[0].AccountName != "Primary Checking" {
		t.Fatalf("expected Checking group first, got %+v", groups[0])
	}
	if !progAlmostEqual(groups[0].BudgetedTotal, 2380) || !progAlmostEqual(groups[0].PaidTotal, 2200) || !progAlmostEqual(groups[0].RemainingTotal, 180) {
		t.Fatalf("unexpected Checking totals: %+v", groups[0])
	}
	if !groups[1].IsCreditCard || groups[1].AccountName != "Sample Rewards Card" {
		t.Fatalf("expected Credit Card group second, got %+v", groups[1])
	}
	if !progAlmostEqual(groups[1].BudgetedTotal, 1200) || !progAlmostEqual(groups[1].PaidTotal, 550) || !progAlmostEqual(groups[1].RemainingTotal, 650) {
		t.Fatalf("unexpected Credit Card totals: %+v", groups[1])
	}
	if !progAlmostEqual(ccTotal, 1200) {
		t.Fatalf("expected ccBudgetTotal=1200, got %.2f", ccTotal)
	}
}

func TestComputeSmartCCPaymentAndSurplus(t *testing.T) {
	// Case 1: total_cc_balance == 0 -> hidden, full surplus flows to Snowball
	c1 := ComputeSmartCCPaymentAndSurplus(0, 500, 1400, 100)
	if c1.Visible || !progAlmostEqual(c1.EstCCPayment, 0) || !progAlmostEqual(c1.NetSurplus, 1400) || !progAlmostEqual(c1.SnowballSurplus, 1400) {
		t.Fatalf("Case 1 (ccBal=0) failed: %+v", c1)
	}

	// Case 2: max_cc_capacity (raw_surplus 1500 + cc_budget 1200 = 2700) >= total_cc_balance (2000)
	// -> pay CC in full ($2000), surplus_to_cc = 2000 - 1200 = 800, net_surplus = 1500 - 800 = 700
	c2 := ComputeSmartCCPaymentAndSurplus(2000, 1200, 1500, 100)
	if !c2.Visible || !c2.CanPayInFull || !progAlmostEqual(c2.EstCCPayment, 2000) || !progAlmostEqual(c2.SurplusToCC, 800) || !progAlmostEqual(c2.NetSurplus, 700) || !progAlmostEqual(c2.SnowballSurplus, 700) {
		t.Fatalf("Case 2 (full payoff) failed: %+v", c2)
	}

	// Case 2b: cc_budget (1200) alone already covers total_cc_balance (900)
	// -> est_cc_payment = 900, surplus_to_cc = 0, full raw_surplus (1500) remains for Snowball
	c2b := ComputeSmartCCPaymentAndSurplus(900, 1200, 1500, 100)
	if !c2b.Visible || !c2b.CanPayInFull || !progAlmostEqual(c2b.EstCCPayment, 900) || !progAlmostEqual(c2b.SurplusToCC, 0) || !progAlmostEqual(c2b.NetSurplus, 1500) {
		t.Fatalf("Case 2b (budget covers CC) failed: %+v", c2b)
	}

	// Case 3a: Default 100% split when capacity (raw_surplus 1000 + cc_budget 1200 = 2200) < total_cc_balance (4500)
	// -> 100% of raw_surplus ($1000) + $1200 CC budget = $2200 EstCCPayment, $0 left for Snowball
	c3Default := ComputeSmartCCPaymentAndSurplus(4500, 1200, 1000, 100)
	if !c3Default.Visible || c3Default.CanPayInFull || !progAlmostEqual(c3Default.SurplusToCC, 1000) || !progAlmostEqual(c3Default.EstCCPayment, 2200) || !progAlmostEqual(c3Default.NetSurplus, 0) || !progAlmostEqual(c3Default.SnowballSurplus, 0) {
		t.Fatalf("Case 3a (default 100%% split) failed: %+v", c3Default)
	}

	// Case 3b: Optional 50/50 split -> surplus_to_cc = 500, est_cc_payment = 1700, net_surplus = 500
	c3 := ComputeSmartCCPaymentAndSurplus(4500, 1200, 1000, 50)
	if !c3.Visible || c3.CanPayInFull || !progAlmostEqual(c3.SurplusToCC, 500) || !progAlmostEqual(c3.EstCCPayment, 1700) || !progAlmostEqual(c3.NetSurplus, 500) || !progAlmostEqual(c3.SnowballSurplus, 500) {
		t.Fatalf("Case 3b (50/50 split) failed: %+v", c3)
	}

	// Case 3c: Custom 75/25 split -> surplus_to_cc = 750, est_cc_payment = 1950, net_surplus = 250
	c3b := ComputeSmartCCPaymentAndSurplus(4500, 1200, 1000, 75)
	if !progAlmostEqual(c3b.SurplusToCC, 750) || !progAlmostEqual(c3b.EstCCPayment, 1950) || !progAlmostEqual(c3b.NetSurplus, 250) || !progAlmostEqual(c3b.SnowballSurplus, 250) {
		t.Fatalf("Case 3c (75/25 split) failed: %+v", c3b)
	}

	// Case 3d: Negative raw surplus -> surplus_to_cc = 0, est_cc_payment = min(ccBal, ccBudget), snowball_surplus = 0
	c3c := ComputeSmartCCPaymentAndSurplus(4500, 1200, -300, 100)
	if !c3c.Visible || c3c.CanPayInFull || !progAlmostEqual(c3c.SurplusToCC, 0) || !progAlmostEqual(c3c.EstCCPayment, 1200) || !progAlmostEqual(c3c.NetSurplus, -300) || !progAlmostEqual(c3c.SnowballSurplus, 0) {
		t.Fatalf("Case 3d (negative raw surplus) failed: %+v", c3c)
	}
}
