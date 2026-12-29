package domain

import (
	"math"
	"testing"
	"time"
)

func TestEstimateLoanPI_AutoLoan(t *testing.T) {
	asOf := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	nextDue := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

	est := EstimateLoanPI(LoanPIInput{
		CurrentBalance:    24000,
		APRPct:            6.0,
		MonthlyPayment:    500,
		NextDueDate:       &nextDue,
		EstimatePIEnabled: true,
		AsOfDate:          asOf,
	})

	if !est.HasSufficientTerms || est.NegativeAmortization {
		t.Fatalf("expected valid positive amortization, got %+v", est)
	}
	if est.NextPaymentInterest != 120.0 {
		t.Fatalf("expected next interest 120.00, got %.2f", est.NextPaymentInterest)
	}
	if est.NextPaymentPrincipal != 380.0 {
		t.Fatalf("expected next principal 380.00, got %.2f", est.NextPaymentPrincipal)
	}
	if est.NextPaymentEscrow != 0 {
		t.Fatalf("expected 0 escrow on auto loan, got %.2f", est.NextPaymentEscrow)
	}
	if len(est.Schedule12M) != 12 {
		t.Fatalf("expected 12 rows in schedule_12m, got %d", len(est.Schedule12M))
	}
	if est.Schedule12M[0].EndingBalance != 23620.0 {
		t.Fatalf("expected month 1 ending balance 23620.00, got %.2f", est.Schedule12M[0].EndingBalance)
	}
	if est.RemainingMonths < 50 || est.RemainingMonths > 60 {
		t.Fatalf("expected remaining months ~56, got %d", est.RemainingMonths)
	}
	if est.TotalRemainingInterest <= 0 || est.EstimatedPayoffDate == "" {
		t.Fatalf("expected payoff date and remaining interest, got %+v", est)
	}
}

func TestEstimateLoanPI_PersonalLoanWithExtraPrincipal(t *testing.T) {
	asOf := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	base := EstimateLoanPI(LoanPIInput{
		CurrentBalance:    15000,
		APRPct:            9.6,
		MonthlyPayment:    400,
		EstimatePIEnabled: true,
		AsOfDate:          asOf,
	})
	accel := EstimateLoanPI(LoanPIInput{
		CurrentBalance:        15000,
		APRPct:                9.6,
		MonthlyPayment:        400,
		ExtraPrincipalMonthly: 150,
		EstimatePIEnabled:     true,
		AsOfDate:              asOf,
	})

	if accel.RemainingMonths >= base.RemainingMonths {
		t.Fatalf("expected extra principal to reduce remaining months (%d vs %d)", accel.RemainingMonths, base.RemainingMonths)
	}
	if accel.TotalRemainingInterest >= base.TotalRemainingInterest {
		t.Fatalf("expected extra principal to reduce remaining interest (%.2f vs %.2f)", accel.TotalRemainingInterest, base.TotalRemainingInterest)
	}
	if math.Abs(accel.NextPaymentPrincipal-(base.NextPaymentPrincipal+150)) > 0.01 {
		t.Fatalf("expected next principal to increase by $150 (%.2f vs %.2f)", accel.NextPaymentPrincipal, base.NextPaymentPrincipal)
	}
}

func TestEstimateLoanPI_MortgageWithEscrowAndPMI(t *testing.T) {
	asOf := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	est := EstimateLoanPI(LoanPIInput{
		CurrentBalance:    360000,
		APRPct:            0.06, // decimal APR input should normalize to 6.0%
		MonthlyPayment:    2750,
		EscrowMonthly:     450,
		PMIMonthly:        100,
		EstimatePIEnabled: true,
		AsOfDate:          asOf,
	})

	if est.APRPct != 6.0 {
		t.Fatalf("expected normalized APR 6.0, got %.2f", est.APRPct)
	}
	if est.NextPaymentEscrow != 550.0 {
		t.Fatalf("expected escrow+PMI = 550.00, got %.2f", est.NextPaymentEscrow)
	}
	if est.NextPaymentInterest != 1800.0 {
		t.Fatalf("expected month 1 interest = 1800.00, got %.2f", est.NextPaymentInterest)
	}
	// P&I budget = 2750 - 550 = 2200 -> principal = 2200 - 1800 = 400
	if est.NextPaymentPrincipal != 400.0 {
		t.Fatalf("expected month 1 principal = 400.00, got %.2f", est.NextPaymentPrincipal)
	}
}

func TestEstimateLoanPI_DerivesPaymentFromOriginalTermsAndNegAmGuard(t *testing.T) {
	est := EstimateLoanPI(LoanPIInput{
		CurrentBalance:    20000,
		APRPct:            6.0,
		OriginalPrincipal: 20000,
		TermMonths:        60,
		EstimatePIEnabled: true,
	})
	if !est.HasSufficientTerms || est.MonthlyPayment < 385 || est.MonthlyPayment > 390 {
		t.Fatalf("expected derived 60-mo 6%% payment ~386.66, got %.2f", est.MonthlyPayment)
	}
	if est.RemainingMonths != 60 {
		t.Fatalf("expected 60 remaining months, got %d", est.RemainingMonths)
	}

	neg := EstimateLoanPI(LoanPIInput{
		CurrentBalance:    100000,
		APRPct:            12.0, // $1000/mo interest
		MonthlyPayment:    800,
		EstimatePIEnabled: true,
	})
	if !neg.NegativeAmortization {
		t.Fatalf("expected NegativeAmortization=true when payment < monthly interest, got %+v", neg)
	}
}

func TestSuggestMatchingAccountAndFieldDiffs(t *testing.T) {
	existing := []map[string]any{
		{
			"id":               int64(11),
			"code":             "CHK-1",
			"name":             "Everyday Checking",
			"institution_name": "Sample Bank",
			"account_type":     "checking",
			"last_four":        "1001",
			"current_balance":  5200.0,
		},
		{
			"id":               int64(22),
			"code":             "AUTO-1",
			"name":             "Sample Auto Loan",
			"institution_name": "Sample Credit Union",
			"account_type":     "loan",
			"last_four":        "4821",
			"current_balance":  23500.0,
		},
	}

	extracted := map[string]any{
		"account_name":    "Sample Auto Loan",
		"institution":     "Sample Credit Union",
		"account_type":    "loan",
		"last_four":       "4821",
		"current_balance": 22950.0,
		"apr_pct":         5.89,
		"monthly_payment": 525.0,
	}

	match := suggestMatchingAccount(existing, 0, extracted)
	if match == nil || toInt64(match["account_id"]) != 22 {
		t.Fatalf("expected match on account 22 via last-4 + institution, got %+v", match)
	}

	// Conflicting last-4 at the same institution must NOT suggest updating the other loan.
	otherLoan := map[string]any{
		"account_name": "Sample Personal Loan",
		"institution":  "Sample Credit Union",
		"account_type": "loan",
		"last_four":    "9912",
	}
	if badMatch := suggestMatchingAccount(existing, 0, otherLoan); badMatch != nil {
		t.Fatalf("expected nil match for different last-4 at same credit union, got %+v", badMatch)
	}

	diffs := buildAccountFieldDiffs(
		existing[1],
		map[string]any{"apr": 6.1, "scheduled_payment": 525.0},
		extracted,
		map[string]any{"current_balance": "high", "apr_pct": "high"},
		map[string]any{"current_balance": "Page 1 statement summary"},
	)
	if len(diffs) < 4 {
		t.Fatalf("expected >=4 field diffs, got %d", len(diffs))
	}
	foundBalDiff := false
	for _, d := range diffs {
		if d["field"] == "current_balance" {
			foundBalDiff = true
			if !toBool(d["changed"]) {
				t.Fatalf("expected current_balance diff to be marked changed")
			}
		}
	}
	if !foundBalDiff {
		t.Fatalf("expected current_balance in field diffs: %+v", diffs)
	}
}
