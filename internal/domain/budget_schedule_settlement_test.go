package domain

import (
	"testing"
	"time"
)

func TestCountWeekdaysAndFiveFridayScaling(t *testing.T) {
	// Jan 2027 has 5 Fridays (1, 8, 15, 22, 29); Feb 2027 has 4 Fridays (5, 12, 19, 26).
	if got := len(CountWeekdaysInMonth(2027, time.January, []int{5})); got != 5 {
		t.Fatalf("expected 5 Fridays in Jan 2027, got %d", got)
	}
	if got := len(CountWeekdaysInMonth(2027, time.February, []int{5})); got != 4 {
		t.Fatalf("expected 4 Fridays in Feb 2027, got %d", got)
	}

	perOcc := 300.0
	resJan := ComputeScaledMonthlyAmount(ScheduleBudgetSpec{
		Cadence:             "weekly",
		AmountType:          "variable",
		ScheduleMode:        "weekdays",
		ScheduleWeekdays:    []int{5},
		PerOccurrenceAmount: &perOcc,
		ExpectedAmount:      1200,
	}, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if resJan.MonthlyAmount != 1500 || resJan.OccurrenceCount != 5 {
		t.Fatalf("expected 5 Fridays * $300 = $1500 in Jan 2027, got %.2f (count=%d note=%s)",
			resJan.MonthlyAmount, resJan.OccurrenceCount, resJan.ScaleNote)
	}
	if resJan.ScaleNote == "" {
		t.Fatalf("expected non-empty scale_note for Jan 2027 weekly Friday rule")
	}

	resFeb := ComputeScaledMonthlyAmount(ScheduleBudgetSpec{
		Cadence:             "weekly",
		AmountType:          "variable",
		ScheduleMode:        "weekdays",
		ScheduleWeekdays:    []int{5},
		PerOccurrenceAmount: &perOcc,
		ExpectedAmount:      1200,
	}, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC))
	if resFeb.MonthlyAmount != 1200 || resFeb.OccurrenceCount != 4 {
		t.Fatalf("expected 4 Fridays * $300 = $1200 in Feb 2027, got %.2f (count=%d)",
			resFeb.MonthlyAmount, resFeb.OccurrenceCount)
	}
}

func TestNthWeekdayAndFiveWeekendScaling(t *testing.T) {
	// Jan 2027: 1st Monday = Jan 4; Last Friday = Jan 29.
	if dt, ok := NthWeekdayDateInMonth(2027, time.January, 1, 1); !ok || dt.Day() != 4 {
		t.Fatalf("expected 1st Monday of Jan 2027 = 4, got %v (ok=%v)", dt, ok)
	}
	if dt, ok := NthWeekdayDateInMonth(2027, time.January, -1, 5); !ok || dt.Day() != 29 {
		t.Fatalf("expected Last Friday of Jan 2027 = 29, got %v (ok=%v)", dt, ok)
	}

	// Jan 2027 has 5 Saturdays (2, 9, 16, 23, 30) -> 5-weekend month!
	if got := CountWeekendsInMonth(2027, time.January); got != 5 {
		t.Fatalf("expected 5 weekends in Jan 2027, got %d", got)
	}
	if got := CountWeekendsInMonth(2027, time.February); got != 4 {
		t.Fatalf("expected 4 weekends in Feb 2027, got %d", got)
	}

	scaledJan := ComputeScaledMonthlyAmount(ScheduleBudgetSpec{
		Cadence:           "monthly",
		AmountType:        "variable",
		ExpectedAmount:    800,
		ScaleFiveWeekends: true,
	}, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if scaledJan.MonthlyAmount != 1000 {
		t.Fatalf("expected 5/4x scaling ($800 -> $1000) in 5-weekend Jan 2027, got %.2f (%s)",
			scaledJan.MonthlyAmount, scaledJan.ScaleNote)
	}

	scaledFeb := ComputeScaledMonthlyAmount(ScheduleBudgetSpec{
		Cadence:           "monthly",
		AmountType:        "variable",
		ExpectedAmount:    800,
		ScaleFiveWeekends: true,
	}, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC))
	if scaledFeb.MonthlyAmount != 800 {
		t.Fatalf("expected unscaled $800 in 4-weekend Feb 2027, got %.2f", scaledFeb.MonthlyAmount)
	}
}

func TestTransactionMatchesScheduleRule(t *testing.T) {
	minAmt := 200.0
	maxAmt := 400.0
	ms := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	rule := ScheduleMatchRule{
		Name:         "Sample Weekly Groceries",
		MatchPattern: "SAMPLE GROCER",
		MinAmount:    &minAmt,
		MaxAmount:    &maxAmt,
		DayTolerance: 2,
		Schedule: ScheduleBudgetSpec{
			Cadence:          "weekly",
			ScheduleMode:     "weekdays",
			ScheduleWeekdays: []int{5}, // Fridays in Jan 2027: 1, 8, 15, 22, 29
		},
	}

	// Within tolerance (Saturday Jan 9 is +1 day from Friday Jan 8) and within $200..$400
	if !TransactionMatchesScheduleRule(MatchTxCandidate{
		ID: 1, PostedDate: time.Date(2027, 1, 9, 0, 0, 0, 0, time.UTC), Amount: -285.50,
		MerchantName: "Sample Grocer #42", Description: "POS Debit",
	}, rule, ms) {
		t.Fatalf("expected transaction on Jan 9 ($285.50) to match Friday ±2d rule")
	}
	// Outside amount bounds ($450 > $400)
	if TransactionMatchesScheduleRule(MatchTxCandidate{
		ID: 2, PostedDate: time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC), Amount: -450.00,
		MerchantName: "Sample Grocer #42", Description: "POS Debit",
	}, rule, ms) {
		t.Fatalf("expected $450 transaction to be rejected by max $400 bound")
	}
	// Outside day tolerance (Tuesday Jan 12 is +4d from Jan 8 and -3d from Jan 15)
	if TransactionMatchesScheduleRule(MatchTxCandidate{
		ID: 3, PostedDate: time.Date(2027, 1, 12, 0, 0, 0, 0, time.UTC), Amount: -285.50,
		MerchantName: "Sample Grocer #42", Description: "POS Debit",
	}, rule, ms) {
		t.Fatalf("expected Tuesday Jan 12 transaction to be rejected by Friday ±2d tolerance")
	}
	// Pattern mismatch
	if TransactionMatchesScheduleRule(MatchTxCandidate{
		ID: 4, PostedDate: time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC), Amount: -250.00,
		MerchantName: "Other Coffee Shop", Description: "POS",
	}, rule, ms) {
		t.Fatalf("expected merchant mismatch to be rejected")
	}
}

func TestFindAutoClearSettlementDebit(t *testing.T) {
	nextMonthStart := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	candidates := []SettlementClearCandidate{
		{TransactionID: 10, PostedDate: time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC), Amount: -1500, MerchantName: "Early Transfer"},
		{TransactionID: 11, PostedDate: time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), Amount: -450, MerchantName: "Small Debit"},
		{TransactionID: 12, PostedDate: time.Date(2027, 2, 2, 0, 0, 0, 0, time.UTC), Amount: -1250.75, MerchantName: "Sample CC Autopay"},
		{TransactionID: 13, PostedDate: time.Date(2027, 2, 4, 0, 0, 0, 0, time.UTC), Amount: -2200, MerchantName: "Later Debit"},
	}

	hit := FindAutoClearSettlementDebit(candidates, nextMonthStart, 1000)
	if hit == nil || hit.TransactionID != 12 {
		t.Fatalf("expected earliest post-month-end debit >= $1000 (ID 12), got %+v", hit)
	}

	if none := FindAutoClearSettlementDebit(candidates, nextMonthStart, 5000); none != nil {
		t.Fatalf("expected nil when threshold ($5000) exceeds all debits, got %+v", none)
	}
}
