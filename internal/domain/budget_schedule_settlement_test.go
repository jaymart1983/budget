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

	// User enters $1,000 Total Monthly Budget (based on a standard 4-week month -> $250/Friday):
	// - Normal 4-Friday Feb 2027 stays $1,000 (NOT $4,000!)
	// - 5-Friday Jan 2027 scales up by +1 occurrence -> $1,250 ($250/Friday)
	resFeb := ComputeScaledMonthlyAmount(ScheduleBudgetSpec{
		Cadence:          "weekly",
		AmountType:       "variable",
		ScheduleMode:     "weekdays",
		ScheduleWeekdays: []int{5},
		ExpectedAmount:   1000,
	}, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC))
	if resFeb.MonthlyAmount != 1000 || resFeb.OccurrenceCount != 4 || resFeb.PerOccurrenceAmount != 250 {
		t.Fatalf("expected 4-Friday month = $1000 ($250/occ), got %.2f (count=%d perOcc=%.2f)",
			resFeb.MonthlyAmount, resFeb.OccurrenceCount, resFeb.PerOccurrenceAmount)
	}

	resJan := ComputeScaledMonthlyAmount(ScheduleBudgetSpec{
		Cadence:          "weekly",
		AmountType:       "variable",
		ScheduleMode:     "weekdays",
		ScheduleWeekdays: []int{5},
		ExpectedAmount:   1000,
	}, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if resJan.MonthlyAmount != 1250 || resJan.OccurrenceCount != 5 || resJan.PerOccurrenceAmount != 250 {
		t.Fatalf("expected 5-Friday month = $1250 ($250/occ), got %.2f (count=%d perOcc=%.2f note=%s)",
			resJan.MonthlyAmount, resJan.OccurrenceCount, resJan.PerOccurrenceAmount, resJan.ScaleNote)
	}

	// Biweekly $1,000 Total Monthly Budget (2 occ = $500/occ):
	// 4-Friday Feb 2027 -> 2 occurrences = $1,000; 5-Friday Jan 2027 -> 3 occurrences = $1,500
	biFeb := ComputeScaledMonthlyAmount(ScheduleBudgetSpec{
		Cadence:          "biweekly",
		AmountType:       "fixed",
		ScheduleMode:     "weekdays",
		ScheduleWeekdays: []int{5},
		ExpectedAmount:   1000,
	}, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC))
	if biFeb.MonthlyAmount != 1000 || biFeb.PerOccurrenceAmount != 500 {
		t.Fatalf("expected biweekly 2-occ month = $1000 ($500/occ), got %.2f (perOcc=%.2f)",
			biFeb.MonthlyAmount, biFeb.PerOccurrenceAmount)
	}
	biJan := ComputeScaledMonthlyAmount(ScheduleBudgetSpec{
		Cadence:          "biweekly",
		AmountType:       "fixed",
		ScheduleMode:     "weekdays",
		ScheduleWeekdays: []int{5},
		ExpectedAmount:   1000,
	}, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if biJan.MonthlyAmount != 1500 || biJan.OccurrenceCount != 3 || biJan.PerOccurrenceAmount != 500 {
		t.Fatalf("expected biweekly 3-occ month = $1500 ($500/occ), got %.2f (count=%d)",
			biJan.MonthlyAmount, biJan.OccurrenceCount)
	}
}

func TestAnnualDueMonthInjectionZeroSinkingFund(t *testing.T) {
	march := 3
	spec := ScheduleBudgetSpec{
		Cadence:        "annual",
		AmountType:     "fixed",
		ExpectedAmount: 1800,
		DueMonth:       &march,
	}

	// Due month (March) gets FULL $1,800
	marRes := ComputeScaledMonthlyAmount(spec, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC))
	if !marRes.IsDueThisMonth || marRes.MonthlyAmount != 1800 {
		t.Fatalf("expected March annual due month to inject full $1800, got %.2f (due=%v)",
			marRes.MonthlyAmount, marRes.IsDueThisMonth)
	}

	// Non-due months (Feb, Apr) get $0 (ZERO 1/12th sinking-fund proration!)
	febRes := ComputeScaledMonthlyAmount(spec, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC))
	if febRes.IsDueThisMonth || febRes.MonthlyAmount != 0 {
		t.Fatalf("expected non-due month Feb = $0 (no sinking fund), got %.2f (due=%v)",
			febRes.MonthlyAmount, febRes.IsDueThisMonth)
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

	if !TransactionMatchesScheduleRule(MatchTxCandidate{
		ID: 1, PostedDate: time.Date(2027, 1, 9, 0, 0, 0, 0, time.UTC), Amount: -285.50,
		MerchantName: "Sample Grocer #42", Description: "POS Debit",
	}, rule, ms) {
		t.Fatalf("expected transaction on Jan 9 ($285.50) to match Friday ±2d rule")
	}
	if TransactionMatchesScheduleRule(MatchTxCandidate{
		ID: 2, PostedDate: time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC), Amount: -450.00,
		MerchantName: "Sample Grocer #42", Description: "POS Debit",
	}, rule, ms) {
		t.Fatalf("expected $450 transaction to be rejected by max $400 bound")
	}
	if TransactionMatchesScheduleRule(MatchTxCandidate{
		ID: 3, PostedDate: time.Date(2027, 1, 12, 0, 0, 0, 0, time.UTC), Amount: -285.50,
		MerchantName: "Sample Grocer #42", Description: "POS Debit",
	}, rule, ms) {
		t.Fatalf("expected Tuesday Jan 12 transaction to be rejected by Friday ±2d tolerance")
	}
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

func TestFindSimpleFINAccountsToArchive(t *testing.T) {
	existing := []SimpleFINTrackedAccount{
		{ID: 1, Name: "Primary Checking", ExternalID: "sf_chk_1", IsActive: true},
		{ID: 2, Name: "Closed Old Card", ExternalID: "sf_cc_old", IsActive: true},
		{ID: 3, Name: "Manual Cash", ExternalID: "", IsActive: true},
		{ID: 4, Name: "Auto-Amortize Mortgage", ExternalID: "sf_mtg_1", IsActive: true, AutoAmortize: true},
	}

	// Clean sync (0 errors) returning only sf_chk_1 -> archives ONLY ID 2 (Closed Old Card)
	ids := FindSimpleFINAccountsToArchive(existing, []string{"sf_chk_1"}, nil)
	if len(ids) != 1 || ids[0] != 2 {
		t.Fatalf("expected only removed SimpleFIN account ID 2 to archive, got %v", ids)
	}

	// Sync WITH an error -> MUST NOT archive any account!
	if errIDs := FindSimpleFINAccountsToArchive(existing, []string{"sf_chk_1"}, []string{"Institution connection error"}); len(errIDs) != 0 {
		t.Fatalf("expected zero accounts archived when SimpleFIN returned errors, got %v", errIDs)
	}

	// Sync returning empty account list -> MUST NOT archive any account!
	if emptyIDs := FindSimpleFINAccountsToArchive(existing, nil, nil); len(emptyIDs) != 0 {
		t.Fatalf("expected zero accounts archived on empty response, got %v", emptyIDs)
	}
}
