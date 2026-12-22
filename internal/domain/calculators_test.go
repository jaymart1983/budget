package domain

import (
	"math"
	"strings"
	"testing"
)

func almostEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func TestSimulateDebtPayoff_AvalancheVsSnowball(t *testing.T) {
	debts := []DebtInput{
		{Name: "Store Card", Balance: 1500, APR: 6.0, MinPayment: 50},
		{Name: "High APR Visa", Balance: 8000, APR: 24.0, MinPayment: 200},
		{Name: "Auto Loan", Balance: 12000, APR: 5.5, MinPayment: 300},
	}

	res := simulateDebtPayoff(debts, 400, "avalanche")

	if res["strategy"] != "avalanche" {
		t.Fatalf("expected strategy=avalanche, got %v", res["strategy"])
	}
	if toBool(res["capped"]) {
		t.Fatalf("expected debts to pay off within 600 months")
	}

	avOrder := asMapSlice(res["avalanche_payoff_order"])
	sbOrder := asMapSlice(res["snowball_payoff_order"])
	if len(avOrder) != 3 || len(sbOrder) != 3 {
		t.Fatalf("expected 3 debts in payoff order, got av=%d sb=%d", len(avOrder), len(sbOrder))
	}

	// Avalanche targets High APR Visa (24%) first; Snowball targets smallest balance (Store Card $1,500) first.
	if toString(avOrder[0]["name"]) != "High APR Visa" {
		t.Fatalf("expected avalanche to pay High APR Visa first, got %q", toString(avOrder[0]["name"]))
	}
	if toString(sbOrder[0]["name"]) != "Store Card" {
		t.Fatalf("expected snowball to pay Store Card first, got %q", toString(sbOrder[0]["name"]))
	}

	comp, ok := res["comparison"].(map[string]any)
	if !ok {
		t.Fatalf("missing comparison map")
	}
	avInt := toFloat(comp["avalanche_interest"])
	sbInt := toFloat(comp["snowball_interest"])
	saved := toFloat(comp["interest_saved_by_avalanche"])
	if !(sbInt > avInt && saved > 0) {
		t.Fatalf("expected avalanche interest (%.2f) < snowball interest (%.2f), saved=%.2f", avInt, sbInt, saved)
	}
	if !almostEqual(saved, round2(sbInt-avInt), 0.01) {
		t.Fatalf("saved mismatch: got %.2f want %.2f", saved, round2(sbInt-avInt))
	}

	timeline := asMapSlice(res["monthly_timeline"])
	if len(timeline) != int(toInt64(res["months_to_debt_free"])) {
		t.Fatalf("timeline len %d != months_to_debt_free %d", len(timeline), toInt64(res["months_to_debt_free"]))
	}
	lastPt := timeline[len(timeline)-1]
	if toFloat(lastPt["total_remaining_balance"]) != 0 {
		t.Fatalf("expected final remaining balance 0, got %.2f", toFloat(lastPt["total_remaining_balance"]))
	}

	// Empty debts returns clean zeroed result.
	empty := simulateDebtPayoff(nil, 200, "snowball")
	if toInt64(empty["months_to_debt_free"]) != 0 || toFloat(empty["total_interest_paid"]) != 0 {
		t.Fatalf("expected zeroed empty debt result, got %+v", empty)
	}
}

func TestSimulateMortgage_PITIAnd78PctLTVPMIDropOff(t *testing.T) {
	// $500k home, 10% down ($50k -> $450k loan, 90% LTV), 6.5% 30-yr fixed,
	// $4,800/yr tax, $1,800/yr ins, $100/mo HOA, 0.5% PMI rate, $300/mo extra principal.
	res := simulateMortgage(500000, 50000, 6.5, 30, 4800, 1800, 100, 0.5, 300)

	if !almostEqual(toFloat(res["principal"]), 450000, 0.01) {
		t.Fatalf("expected principal 450000, got %.2f", toFloat(res["principal"]))
	}
	if !almostEqual(toFloat(res["ltv_pct"]), 90.0, 0.01) {
		t.Fatalf("expected ltv_pct 90.0, got %.2f", toFloat(res["ltv_pct"]))
	}
	// Standard 30-yr P&I on $450,000 @ 6.5% = $2,844.31
	if !almostEqual(toFloat(res["monthly_pi"]), 2844.31, 0.05) {
		t.Fatalf("expected monthly_pi ~2844.31, got %.2f", toFloat(res["monthly_pi"]))
	}
	// Monthly escrow = 400 tax + 150 ins + 100 HOA = 650
	if !almostEqual(toFloat(res["monthly_escrow"]), 650.0, 0.01) {
		t.Fatalf("expected monthly_escrow 650.00, got %.2f", toFloat(res["monthly_escrow"]))
	}
	// Initial PMI = 450000 * 0.005 / 12 = 187.50
	if !almostEqual(toFloat(res["monthly_pmi"]), 187.50, 0.01) {
		t.Fatalf("expected monthly_pmi 187.50, got %.2f", toFloat(res["monthly_pmi"]))
	}
	// PITI = PI + Escrow + PMI
	wantPITI := round2(toFloat(res["monthly_pi"]) + 650.0 + 187.50)
	if !almostEqual(toFloat(res["total_monthly_piti"]), wantPITI, 0.01) {
		t.Fatalf("expected total_monthly_piti %.2f, got %.2f", wantPITI, toFloat(res["total_monthly_piti"]))
	}
	// PMI should automatically drop at 78% LTV ($390,000) well before 360 months.
	if res["pmi_drop_month"] == nil {
		t.Fatalf("expected pmi_drop_month to be set for 90%% LTV loan")
	}
	dropMonth := int(toInt64(res["pmi_drop_month"]))
	if dropMonth <= 1 || dropMonth >= 120 {
		t.Fatalf("unexpected pmi_drop_month=%d (expected between 2 and 119 with $300 extra)", dropMonth)
	}
	// Extra $300/mo must save significant time and interest.
	if toInt64(res["months_saved"]) <= 40 {
		t.Fatalf("expected months_saved > 40, got %d", toInt64(res["months_saved"]))
	}
	if toFloat(res["interest_saved"]) <= 50000 {
		t.Fatalf("expected interest_saved > $50k, got %.2f", toFloat(res["interest_saved"]))
	}
	sched := asMapSlice(res["schedule_next_24_months"])
	if len(sched) != 24 {
		t.Fatalf("expected 24-month schedule, got %d", len(sched))
	}

	// 20% down (80% LTV) should have zero PMI.
	noPMI := simulateMortgage(500000, 100000, 6.5, 30, 4800, 1800, 0, 0.5, 0)
	if toFloat(noPMI["monthly_pmi"]) != 0 || toFloat(noPMI["total_pmi_paid"]) != 0 {
		t.Fatalf("expected zero PMI at 80%% LTV, got monthly=%.2f total=%.2f", toFloat(noPMI["monthly_pmi"]), toFloat(noPMI["total_pmi_paid"]))
	}
}

func TestSimulateRetirement_TodaysVsFutureDollars(t *testing.T) {
	yrsLeft := 15
	res := simulateRetirement(RetirementInput{
		CurrentBalance:           200000,
		ContribPerPeriod:         2000,
		PeriodsPerYear:           12,
		Years:                    20,
		CurrentAge:               40,
		AnnualReturnRate:         0.08,
		InflationRate:            0.03,
		SafeWithdrawalRate:       0.04,
		TargetMonthlyIncomeToday: 8000,
		SSEarner1Monthly:         2500,
		SSEarner1ClaimAge:        67, // 100%
		SSEarner2Monthly:         1500,
		SSEarner2ClaimAge:        70, // 124%
		RealEstateInvestments: []RealEstateInvestment{
			{
				Name:                   "Rental Duplex",
				CurrentValue:           300000,
				MortgageBalance:        150000,
				MortgageYearsRemaining: &yrsLeft,
				AnnualAppreciation:     0.03,
				MonthlyNetCashflow:     800,
			},
		},
	})

	fvNominal := toFloat(res["future_value"])
	fvReal := toFloat(res["future_value_real"])
	// Verify exact ordinary annuity FV: 200000*(1+0.08/12)^240 + 2000*(((1+0.08/12)^240 - 1)/(0.08/12))
	r := 0.08 / 12.0
	gf := math.Pow(1+r, 240)
	wantFV := round2(200000*gf + 2000*((gf-1)/r))
	if !almostEqual(fvNominal, wantFV, 0.02) {
		t.Fatalf("expected future_value %.2f, got %.2f", wantFV, fvNominal)
	}

	// Inflation-adjusted today's dollars must equal fvNominal / (1.03^20) and be strictly less than nominal.
	wantReal := round2(wantFV / math.Pow(1.03, 20))
	if !almostEqual(fvReal, wantReal, 0.05) {
		t.Fatalf("expected future_value_real %.2f, got %.2f", wantReal, fvReal)
	}
	if !(fvReal < fvNominal) {
		t.Fatalf("expected today's dollars (%.2f) < future nominal dollars (%.2f)", fvReal, fvNominal)
	}

	// Withdrawal in today's dollars vs future nominal dollars
	if !(toFloat(res["monthly_withdrawal_real"]) < toFloat(res["monthly_withdrawal"])) {
		t.Fatalf("expected real monthly withdrawal < nominal monthly withdrawal")
	}

	summary := res["summary"].(map[string]any)
	// SS earner 1 @ 67 = 2500, SS earner 2 @ 70 = 1500 * 1.24 = 1860 -> total 4360
	if !almostEqual(toFloat(summary["ss_earner1_scaled"]), 2500.0, 0.01) {
		t.Fatalf("expected ss_earner1_scaled=2500, got %.2f", toFloat(summary["ss_earner1_scaled"]))
	}
	if !almostEqual(toFloat(summary["ss_earner2_scaled"]), 1860.0, 0.01) {
		t.Fatalf("expected ss_earner2_scaled=1860, got %.2f", toFloat(summary["ss_earner2_scaled"]))
	}
	if !almostEqual(toFloat(summary["monthly_real_estate_income_real"]), 800.0, 0.01) {
		t.Fatalf("expected real estate cashflow 800, got %.2f", toFloat(summary["monthly_real_estate_income_real"]))
	}
	// Total monthly income in future dollars should exceed today's dollars by (1.03^20).
	totReal := toFloat(summary["total_monthly_income_real"])
	totNom := toFloat(summary["total_monthly_income_nominal"])
	if !almostEqual(totNom, round2(totReal*math.Pow(1.03, 20)), 0.05) {
		t.Fatalf("expected total_monthly_income_nominal=%.2f, got %.2f", round2(totReal*math.Pow(1.03, 20)), totNom)
	}
	proj := asMapSlice(res["projection"])
	if len(proj) != 21 {
		t.Fatalf("expected 21 yearly projection points (0..20), got %d", len(proj))
	}
}

func TestTaxEngine_2026MFJIdahoAndAppliedStrategies(t *testing.T) {
	profile := map[string]any{
		"filing_status": "mfj",
		"dependents":    []map[string]any{{"name": "Child 1", "birth_year": 2021}},
		"state_residency": []map[string]any{
			{"state": "ID", "start_date": "2026-01-01", "end_date": "2026-12-31", "income_share": 1.0},
		},
		"overrides": map[string]any{},
	}
	incomeInputs := map[string]any{
		"w2_wages":           165000.0,
		"federal_withheld":   18500.0,
		"state_withheld":     map[string]any{"ID": 6800.0},
		"fsa_dependent_care": 0.0,
	}
	deductionInputs := map[string]any{
		"mortgage_interest":       18500.0,
		"property_taxes":          4200.0,
		"charitable":              1500.0,
		"student_loan_interest":   1800.0,
		"dependent_care_expenses": 0.0,
		"state_529_contribs":      map[string]any{"ID": 2700.0},
	}
	adjustments := []map[string]any{
		{
			"id":              1,
			"title":           "Claim Form 2441 Babysitter Credit",
			"adjustment_type": "dependent_care_2441",
			"amount":          3000.0,
			"state_code":      "",
			"is_applied":      true,
		},
		{
			"id":              2,
			"title":           "Add $3,000 to Idaho IDeal 529",
			"adjustment_type": "state_529",
			"amount":          3000.0,
			"state_code":      "ID",
			"is_applied":      true,
		},
		{
			"id":              3,
			"title":           "Unapplied 401(k) boost",
			"adjustment_type": "pretax_401k",
			"amount":          2500.0,
			"state_code":      "",
			"is_applied":      false,
		},
	}

	res := computeFullTaxEstimate(2026, profile, incomeInputs, deductionInputs, nil, adjustments, 6)

	if toInt64(res["tax_year"]) != 2026 || toInt64(res["rules_year"]) != 2026 {
		t.Fatalf("unexpected tax/rules year: %v / %v", res["tax_year"], res["rules_year"])
	}
	fed := res["federal"].(map[string]any)
	if !almostEqual(toFloat(fed["line_1a_wages"]), 165000, 0.01) {
		t.Fatalf("expected wages 165000, got %.2f", toFloat(fed["line_1a_wages"]))
	}
	// 2026 MFJ Child Tax Credit = $2,200 for 1 child under 17 (AGI < $400k).
	if !almostEqual(toFloat(fed["child_tax_credit"]), 2200, 0.01) {
		t.Fatalf("expected 2026 CTC=2200, got %.2f", toFloat(fed["child_tax_credit"]))
	}
	// Form 2441 credit: $3,000 * 20% = $600 (AGI > $43k).
	if !almostEqual(toFloat(fed["dependent_care_credit_2441"]), 600, 0.01) {
		t.Fatalf("expected Form 2441 credit=600, got %.2f", toFloat(fed["dependent_care_credit_2441"]))
	}
	// Strategy impact: Form 2441 saves $600 federal; $3,000 Idaho 529 saves $3,000 * 5.3% = $159 state.
	strat := res["strategy_impact"].(map[string]any)
	if toInt64(strat["applied_count"]) != 2 {
		t.Fatalf("expected applied_count=2, got %v", strat["applied_count"])
	}
	if !almostEqual(toFloat(strat["federal_savings"]), 600.0, 0.01) {
		t.Fatalf("expected federal_savings=600, got %.2f", toFloat(strat["federal_savings"]))
	}
	if !almostEqual(toFloat(strat["state_savings"]), 159.0, 0.01) {
		t.Fatalf("expected state_savings=159, got %.2f", toFloat(strat["state_savings"]))
	}

	states := asMapSlice(res["states"])
	if len(states) != 1 || toString(states[0]["state"]) != "ID" {
		t.Fatalf("expected 1 ID state worksheet, got %+v", states)
	}
	// Idaho grocery credit: 3 persons (2 spouses + 1 child) * $155 = $465; Idaho CTC = $205.
	idCredits := states[0]["credits_breakdown"].(map[string]any)
	if !almostEqual(toFloat(idCredits["idaho_grocery_credit"]), 465.0, 0.01) {
		t.Fatalf("expected idaho_grocery_credit=465, got %.2f", toFloat(idCredits["idaho_grocery_credit"]))
	}
	if !almostEqual(toFloat(idCredits["idaho_child_tax_credit"]), 205.0, 0.01) {
		t.Fatalf("expected idaho_child_tax_credit=205, got %.2f", toFloat(idCredits["idaho_child_tax_credit"]))
	}
}

func TestTaxEngine_2027PartYearIdahoUtahAndW4Tuner(t *testing.T) {
	profile := map[string]any{
		"filing_status": "mfj",
		"dependents":    []map[string]any{{"name": "Child 1", "birth_year": 2021}},
		"state_residency": []map[string]any{
			{"state": "ID", "start_date": "2027-01-01", "end_date": "2027-06-30", "income_share": 0.5},
			{"state": "UT", "start_date": "2027-07-01", "end_date": "2027-12-31", "income_share": 0.5},
		},
		"overrides": map[string]any{},
	}
	incomeInputs := map[string]any{
		"w2_wages":         180000.0,
		"federal_withheld": 15000.0, // intentionally under-withheld
		"state_withheld":   map[string]any{"ID": 3600.0, "UT": 3200.0},
	}
	deductionInputs := map[string]any{
		"mortgage_interest":  22000.0,
		"property_taxes":     4500.0,
		"state_529_contribs": map[string]any{"ID": 1500.0, "UT": 2000.0},
	}

	res := computeFullTaxEstimate(2027, profile, incomeInputs, deductionInputs, nil, nil, 12)
	states := asMapSlice(res["states"])
	if len(states) != 2 {
		t.Fatalf("expected 2 state worksheets (ID & UT), got %d", len(states))
	}
	if toString(states[0]["state"]) != "ID" || toString(states[0]["form_name"]) != "Form 43 (Part-Year)" {
		t.Fatalf("expected ID Form 43 (Part-Year), got %v / %v", states[0]["state"], states[0]["form_name"])
	}
	if toString(states[1]["state"]) != "UT" || toString(states[1]["form_name"]) != "Form TC-40B (Part-Year)" {
		t.Fatalf("expected UT Form TC-40B (Part-Year), got %v / %v", states[1]["state"], states[1]["form_name"])
	}
	// Utah my529 credit: $2,000 * 4.5% = $90.00
	utCredits := states[1]["credits_breakdown"].(map[string]any)
	if !almostEqual(toFloat(utCredits["utah_my529_credit"]), 90.0, 0.01) {
		t.Fatalf("expected utah_my529_credit=90, got %.2f", toFloat(utCredits["utah_my529_credit"]))
	}
	if toFloat(states[0]["net_tax"]) <= 0 || toFloat(states[1]["net_tax"]) <= 0 {
		t.Fatalf("expected positive net tax for both ID and UT")
	}

	// Verify W-4 tuner detects under-withholding and computes Step 4(c) per-paycheck extra.
	w4 := res["w4_tuner"].(map[string]any)
	if toString(w4["status"]) != "under_withheld" {
		t.Fatalf("expected under_withheld status, got %v", w4["status"])
	}
	if toFloat(w4["recommended_step4c_extra_per_paycheck"]) <= 0 {
		t.Fatalf("expected positive step4c recommendation")
	}

	// Marginal savings of $4,000 pretax 401(k) saves both federal and multi-state tax.
	fedSav, stSav := estimateSingleAdjustmentSavings(
		2027, profile, incomeInputs, deductionInputs, nil,
		map[string]any{"adjustment_type": "pretax_401k", "amount": 4000.0, "state_code": ""},
		nil,
	)
	if fedSav <= 0 || stSav <= 0 {
		t.Fatalf("expected positive marginal savings for pretax_401k, got fed=%.2f state=%.2f", fedSav, stSav)
	}

	// Verify W-4 on-target and over-withheld branches directly.
	onTarget := computeW4Tuner(120.0, 10)
	if toString(onTarget["status"]) != "on_target" {
		t.Fatalf("expected on_target, got %v", onTarget["status"])
	}
	overW := computeW4Tuner(1800.0, 12)
	if toString(overW["status"]) != "over_withheld" || !almostEqual(toFloat(overW["recommended_step3_credit_adjustment"]), 1800.0, 0.01) {
		t.Fatalf("unexpected over_withheld tuner output: %+v", overW)
	}
}

func TestPaystubYTDRollup_WorkdayWashLinesAndDistributions(t *testing.T) {
	// Simulate a Workday paystub with:
	// - HSA Employer appearing in both earning & posttax (wash line) + employer section
	// - GTL Imputed appearing in both earning & posttax (wash line)
	// - MBO Bonus with current_amount=0 but ytd_amount=6000 (zero-current YTD item)
	stub := map[string]any{
		"id":                   int64(101),
		"income_source_id":     int64(1),
		"earner_name":          "Alice",
		"employer_name":        "Acme Corp",
		"pay_date":             "2026-06-15",
		"state_code":           "ID",
		"gross_pay":            5000.0,
		"federal_tax_withheld": 700.0,
		"state_tax_withheld":   250.0,
		"social_security_tax":  310.0,
		"medicare_tax":         72.50,
		"trad_401k":            500.0,
		"hsa_employee":         200.0,
		"hsa_employer":         100.0,
		"net_pay":              2967.50,
		"ytd_gross":            66000.0,
		"ytd_federal_tax":      9200.0,
		"ytd_state_tax":        3100.0,
		"lines": []map[string]any{
			{"section": "earning", "label": "Regular Salary", "current_amount": 5000.0, "ytd_amount": 60000.0},
			{"section": "earning", "label": "MBO Bonus", "current_amount": 0.0, "ytd_amount": 6000.0},
			{"section": "earning", "label": "HSA Employer", "current_amount": 100.0, "ytd_amount": 1200.0},
			{"section": "earning", "label": "GTL Imputed", "current_amount": 15.0, "ytd_amount": 180.0},
			{"section": "pretax", "label": "Traditional 401(k)", "current_amount": 500.0, "ytd_amount": 6000.0},
			{"section": "pretax", "label": "HSA Employee", "current_amount": 200.0, "ytd_amount": 2400.0},
			{"section": "tax", "label": "Federal Income Tax", "current_amount": 700.0, "ytd_amount": 9200.0},
			{"section": "tax", "label": "ID State Tax", "current_amount": 250.0, "ytd_amount": 3100.0},
			{"section": "tax", "label": "Social Security", "current_amount": 310.0, "ytd_amount": 4092.0},
			{"section": "tax", "label": "Medicare", "current_amount": 72.50, "ytd_amount": 957.0},
			// Workday wash offsets must NOT inflate posttax
			{"section": "posttax", "label": "HSA Employer", "current_amount": 100.0, "ytd_amount": 1200.0},
			{"section": "posttax", "label": "GTL Imputed", "current_amount": 15.0, "ytd_amount": 180.0},
			{"section": "posttax", "label": "Supplemental Life", "current_amount": 25.0, "ytd_amount": 300.0},
			{"section": "employer", "label": "HSA Employer", "current_amount": 100.0, "ytd_amount": 1200.0},
			{"section": "employer", "label": "401(k) Employer Match", "current_amount": 250.0, "ytd_amount": 3000.0},
		},
	}

	ytdLines := extractStubYTDTotals(stub)
	if !almostEqual(ytdLines["bonus_pay"], 6000.0, 0.01) {
		t.Fatalf("expected zero-current YTD MBO Bonus=6000, got %.2f", ytdLines["bonus_pay"])
	}
	if !almostEqual(ytdLines["hsa_employer"], 1200.0, 0.01) {
		t.Fatalf("expected deduplicated hsa_employer=1200, got %.2f", ytdLines["hsa_employer"])
	}
	// Only Supplemental Life ($300) should be counted in posttax; wash lines skipped.
	if !almostEqual(ytdLines["posttax"], 300.0, 0.01) {
		t.Fatalf("expected posttax=300 (wash lines skipped), got %.2f", ytdLines["posttax"])
	}

	sources := []map[string]any{
		{
			"id":                     int64(1),
			"earner_name":            "Alice",
			"employer_name":          "Acme Corp",
			"pay_cadence":            "semi_monthly",
			"gross_annual":           120000.0,
			"bonus_cadence":          "quarterly",
			"bonus_mode":             "percent_of_salary",
			"bonus_target_pct":       10.0,
			"bonus_perf_multiplier":  1.0,
			"bonus_est_tax_rate":     0.30,
			"bonus_contrib_401k_pct": 10.0,
			"is_active":              true,
		},
	}
	enriched := enrichIncomeSource(sources[0], 6000.0)
	if toString(enriched["display_label"]) != "Alice @ Acme Corp" {
		t.Fatalf("expected display_label 'Alice @ Acme Corp', got %q", toString(enriched["display_label"]))
	}
	bonusEst := enriched["bonus_estimate"].(map[string]any)
	// 120,000 * 10% * 1.0 = 12,000 annual; 4 quarterly payouts of $3,000; remaining after $6,000 YTD = $6,000.
	if !almostEqual(toFloat(bonusEst["annual_gross_est"]), 12000.0, 0.01) {
		t.Fatalf("expected annual_gross_est=12000, got %.2f", toFloat(bonusEst["annual_gross_est"]))
	}
	if !almostEqual(toFloat(bonusEst["gross_per_payout"]), 3000.0, 0.01) {
		t.Fatalf("expected gross_per_payout=3000, got %.2f", toFloat(bonusEst["gross_per_payout"]))
	}
	if !almostEqual(toFloat(bonusEst["remaining_bonus_est"]), 6000.0, 0.01) {
		t.Fatalf("expected remaining_bonus_est=6000, got %.2f", toFloat(bonusEst["remaining_bonus_est"]))
	}

	ytdSummary, projAnnual, _ := computeIncomeYTDAndProjection(2026, sources, []map[string]any{stub}, nil)
	if !almostEqual(toFloat(ytdSummary["gross"]), 66000.0, 0.01) {
		t.Fatalf("expected YTD gross=66000, got %.2f", toFloat(ytdSummary["gross"]))
	}

	// Build Annual Distributions and verify zero buckets (e.g. DCFSA, health_insurance, local_tax, 529) are suppressed
	// and Federal/State tax targets come from computeFullTaxEstimate.
	taxEst := computeFullTaxEstimate(2026, nil, map[string]any{
		"wages":            projAnnual["w2_taxable_wages"],
		"federal_withheld": projAnnual["federal_tax"],
		"state_withheld":   projAnnual["state_tax"],
	}, nil, nil, nil, 12)

	dists := buildAnnualDistributions(2026, ytdSummary, projAnnual, taxEst, nil, []map[string]any{
		{"section": "posttax", "label": "Supplemental Life", "effective_ytd": 300.0, "line_count": 1},
		{"section": "earning", "label": "GTL Imputed", "effective_ytd": 180.0, "line_count": 1},
		{"section": "posttax", "label": "GTL Imputed", "effective_ytd": 180.0, "line_count": 1},
	})

	byKey := make(map[string]map[string]any, len(dists))
	for _, d := range dists {
		byKey[toString(d["key"])] = d
	}
	if _, ok := byKey["dependent_care_fsa"]; ok {
		t.Fatalf("expected zero dependent_care_fsa bucket to be suppressed")
	}
	if _, ok := byKey["local_tax"]; ok {
		t.Fatalf("expected zero local_tax bucket to be suppressed")
	}
	fedDist, ok := byKey["federal_income_tax"]
	if !ok {
		t.Fatalf("expected federal_income_tax distribution")
	}
	wantFedTarget := toFloat(taxEst["federal"].(map[string]any)["line_24_total_tax"])
	if !almostEqual(toFloat(fedDist["target_amount"]), wantFedTarget, 0.01) {
		t.Fatalf("expected federal target %.2f, got %.2f", wantFedTarget, toFloat(fedDist["target_amount"]))
	}
	if _, ok := byKey["custom_posttax_supplemental_life"]; !ok {
		t.Fatalf("expected custom_posttax_supplemental_life in distributions")
	}
	if _, ok := byKey["custom_posttax_gtl_imputed"]; ok {
		t.Fatalf("expected Workday posttax GTL Imputed wash line to be suppressed")
	}
}

func TestEncryptDecryptSecret_FernetRoundtrip(t *testing.T) {
	secretKey := "test-super-secret-budget-key-2026"
	plaintexts := []string{
		"dummy-gemini-api-key-for-fernet-test",
		"https://<username>:<password>@bridge.example.invalid/simplefin",
		"",
		strings.Repeat("multi-block-payload-", 10),
	}

	for _, pt := range plaintexts {
		tok, err := EncryptSecret(pt, secretKey)
		if err != nil {
			t.Fatalf("EncryptSecret(%q) error: %v", pt, err)
		}
		if tok == "" || tok == pt {
			t.Fatalf("expected non-empty encrypted Fernet token distinct from plaintext")
		}
		got := DecryptSecret(tok, secretKey, true)
		if got != pt {
			t.Fatalf("DecryptSecret roundtrip mismatch: got %q want %q", got, pt)
		}
		// Wrong key must fail authentication and return empty string.
		if wrong := DecryptSecret(tok, "wrong-secret-key", true); wrong != "" {
			t.Fatalf("expected empty string on wrong key, got %q", wrong)
		}
		// Tampered ciphertext/HMAC must fail authentication.
		tampered := tok[:len(tok)-2] + "AA"
		if tampered == tok {
			tampered = tok[:len(tok)-2] + "BB"
		}
		if bad := DecryptSecret(tampered, secretKey, true); bad != "" {
			t.Fatalf("expected empty string on tampered token, got %q", bad)
		}
	}

	// Non-secret passthrough returns raw string untouched.
	if got := DecryptSecret("gemini-3.8-flash", secretKey, false); got != "gemini-3.8-flash" {
		t.Fatalf("expected plaintext passthrough for isSecret=false, got %q", got)
	}

	// Empty key returns error on encrypt.
	if _, err := EncryptSecret("hello", ""); err == nil {
		t.Fatalf("expected error when encrypting with empty key")
	}
}
