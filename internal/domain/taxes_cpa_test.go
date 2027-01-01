package domain

import (
	"strings"
	"testing"
	"time"
)

func TestSelectDefaultTaxYear_FiledVsUnfiled(t *testing.T) {
	now := time.Date(2027, 2, 15, 0, 0, 0, 0, time.UTC)

	// While 2026 is still unfiled (preparing), default MUST be 2026
	yearsUnfiled := []TaxYearSummary{
		{TaxYear: 2027, Status: "planning"},
		{TaxYear: 2026, Status: "preparing"},
	}
	if got := SelectDefaultTaxYear(yearsUnfiled, now); got != 2026 {
		t.Fatalf("expected default tax year 2026 while unfiled, got %d", got)
	}

	// Once 2026 is marked filed, default MUST automatically advance to 2027!
	yearsFiled := []TaxYearSummary{
		{TaxYear: 2027, Status: "planning"},
		{TaxYear: 2026, Status: "filed"},
	}
	if got := SelectDefaultTaxYear(yearsFiled, now); got != 2027 {
		t.Fatalf("expected default tax year 2027 once 2026 is filed, got %d", got)
	}

	// When all years are filed, return newest year
	allFiled := []TaxYearSummary{
		{TaxYear: 2027, Status: "filed"},
		{TaxYear: 2026, Status: "filed"},
	}
	if got := SelectDefaultTaxYear(allFiled, now); got != 2027 {
		t.Fatalf("expected newest year 2027 when all filed, got %d", got)
	}
}

func TestComputeTaxYearVerification_RedVsGreenStatus(t *testing.T) {
	states := []TaxYearStateDTO{
		{StateCode: "CO", StateName: "Colorado", Verified: true},
		{StateCode: "OR", StateName: "Oregon", Verified: false},
	}
	docs := []TaxDocumentDTO{
		{DocType: "w2", Title: "Form W-2", Scope: "both", Required: true, Status: "missing"},
		{DocType: "1098", Title: "Form 1098", Scope: "federal", Required: true, Status: "verified"},
	}

	// Missing required doc + unverified OR -> both Federal & State red
	st1 := ComputeTaxYearVerification(true, states, docs)
	if !st1.FederalNeedsAttention || !st1.StateNeedsAttention {
		t.Fatalf("expected federal and state attention needed while required doc is missing: %+v", st1)
	}
	if !st1.StatesNeedAttention["CO"] || !st1.StatesNeedAttention["OR"] {
		t.Fatalf("expected both states flagged when shared required doc is missing: %+v", st1.StatesNeedAttention)
	}
	if st1.MissingRequiredCount != 1 || st1.VerifiedRequiredCount != 1 || st1.TotalRequiredCount != 2 {
		t.Fatalf("unexpected doc counts: %+v", st1)
	}

	// Verify W-2 & Oregon -> all red highlights clear to calm green (100% readiness!)
	docs[0].Status = "verified"
	states[1].Verified = true
	st2 := ComputeTaxYearVerification(true, states, docs)
	if st2.FederalNeedsAttention || st2.StateNeedsAttention || st2.StatesNeedAttention["CO"] || st2.StatesNeedAttention["OR"] {
		t.Fatalf("expected all red highlights cleared when verified: %+v", st2)
	}
	if st2.ReadinessPct != 100 {
		t.Fatalf("expected 100%% readiness, got %.2f", st2.ReadinessPct)
	}
}

func TestGenerateRequiredTaxDocsFromAccounts(t *testing.T) {
	accounts := []TaxAccountSeed{
		{ID: 1, Name: "High-Yield Savings", InstitutionName: "First Platypus Bank", AccountType: "savings"},
		{ID: 2, Name: "Taxable Brokerage", InstitutionName: "Apex Clearing Demo", AccountType: "investment"},
		{ID: 3, Name: "Primary Home Mortgage", InstitutionName: "Demo Mortgage Co", AccountType: "mortgage"},
		{ID: 4, Name: "Roth IRA", InstitutionName: "Apex Clearing Demo", AccountType: "retirement"},
	}
	incomes := []TaxIncomeSeed{
		{ID: 10, Name: "Acme Corp"},
	}

	docs := GenerateRequiredTaxDocsFromAccounts(accounts, incomes, nil)
	types := make(map[string]int)
	for _, d := range docs {
		types[d.DocType]++
	}
	if types["w2"] != 1 || types["1099_int"] != 1 || types["1099_div"] != 1 || types["1099_b"] != 1 || types["1098"] != 1 || types["5498"] != 1 {
		t.Fatalf("expected w2, 1099_int, 1099_div, 1099_b, 1098, 5498 auto-generated, got %+v", types)
	}

	// Re-running with existing docs must produce zero duplicates
	dupRun := GenerateRequiredTaxDocsFromAccounts(accounts, incomes, docs)
	if len(dupRun) != 0 {
		t.Fatalf("expected 0 duplicate docs on second scan, got %d", len(dupRun))
	}
}

func TestApplyTaxCPAActions_MultiStateAndMutations(t *testing.T) {
	bundle := &TaxYearWorkspaceBundle{
		TaxYear:             2027,
		FilingStatus:        "mfj",
		TargetFederalRefund: 1000,
		TargetStateRefund:   500,
		NeverOwe:            true,
		HomeCards:           DefaultTaxHomeCards(2027, 1000, 500),
		FederalForms:        DefaultFederalForms(2027),
	}

	actions := []TaxCPAAction{
		{
			Type: "upsert_state",
			Payload: map[string]any{
				"state_code":         "CO",
				"residency_type":     "part_year",
				"start_date":         "2027-01-01",
				"end_date":           "2027-06-30",
				"is_estimated_dates": true,
				"target_refund":      400,
			},
		},
		{
			Type: "upsert_state",
			Payload: map[string]any{
				"state_code":         "OR",
				"residency_type":     "part_year",
				"start_date":         "2027-07-01",
				"end_date":           "2027-12-31",
				"is_estimated_dates": true,
			},
		},
		{
			Type: "update_federal_line",
			Payload: map[string]any{
				"form_code": "1040",
				"line":      "1a",
				"amount":    185000,
				"source":    "verified",
				"doc_ref":   "W-2 Acme Corp",
			},
		},
		{
			Type: "upsert_home_card",
			Payload: map[string]any{
				"id":      "state_move_plan",
				"title":   "Mid-Year State Move Checklist",
				"kind":    "custom",
				"summary": "Part-year allocation across CO and OR.",
				"items":   []any{"Track exact move date", "Update payroll state withholding"},
			},
		},
		{
			Type: "upsert_life_event",
			Payload: map[string]any{
				"type":         "move",
				"title":        "Relocation to Oregon",
				"date":         "2027-07-01",
				"is_estimated": true,
				"from_state":   "CO",
				"to_state":     "OR",
			},
		},
	}

	applied := ApplyTaxCPAActions(bundle, actions)
	if len(applied) != 5 {
		t.Fatalf("expected 5 applied actions, got %d (%v)", len(applied), applied)
	}
	if len(bundle.States) != 2 || bundle.States[0].StateCode != "CO" || bundle.States[1].StateCode != "OR" {
		t.Fatalf("expected 2 part-year states CO & OR, got %+v", bundle.States)
	}
	if bundle.FederalForms[0].Lines[0].Amount != 185000 || bundle.FederalForms[0].Lines[0].Source != "verified" {
		t.Fatalf("expected Form 1040 line 1a updated to 185000 verified, got %+v", bundle.FederalForms[0].Lines[0])
	}
	if len(bundle.LifeEvents) != 1 || bundle.LifeEvents[0].FromState != "CO" || bundle.LifeEvents[0].ToState != "OR" {
		t.Fatalf("expected move life event recorded, got %+v", bundle.LifeEvents)
	}
}

func TestBuildTaxTXFExport(t *testing.T) {
	forms := []TaxFormDTO{
		{
			FormCode: "1040",
			Title:    "Form 1040",
			Status:   "verified",
			Lines: []TaxFormLine{
				{Line: "1a", Label: "Total wages", Amount: 145000.50, Source: "verified"},
				{Line: "25a", Label: "Federal tax withheld", Amount: 21500.00, Source: "verified"},
				{Line: "37", Label: "Amount Owe", Amount: 0, Source: "verified"}, // zero lines omitted
			},
		},
		{
			FormCode: "Schedule A",
			Title:    "Schedule A",
			Status:   "estimated",
			Lines: []TaxFormLine{
				{Line: "8a", Label: "Home mortgage interest", Amount: 14200.00, Source: "estimated"},
			},
		},
	}

	txf := BuildTaxTXFExport(2026, forms)
	for _, mustContain := range []string{"V042", "TD", "N460", "$145000.50", "N461", "$21500.00", "N283", "$14200.00", "^"} {
		if !strings.Contains(txf, mustContain) {
			t.Fatalf("expected TXF export to contain %q, got:\n%s", mustContain, txf)
		}
	}
	if strings.Contains(txf, "Amount Owe") {
		t.Fatalf("expected $0 lines omitted from TXF export")
	}
}

func TestNormalizeTaxFilingStatus(t *testing.T) {
	cases := []struct {
		raw      string
		fallback string
		want     string
	}{
		{"mfj", "", "mfj"},
		{"  MFJ  ", "", "mfj"},
		{"married_filing_jointly", "", "mfj"},
		{"Married Filing Jointly", "", "mfj"},
		{"\"mfj\"", "", "mfj"},
		{"single", "", "single"},
		{"Single", "", "single"},
		{"married_filing_separately", "", "mfs"},
		{"Married Filing Separately", "", "mfs"},
		{"head_of_household", "", "hoh"},
		{"Head of Household", "", "hoh"},
		{"", "hoh", "hoh"},
		{"", "", "mfj"},
		{"unknown_value", "single", "single"},
	}
	for _, tc := range cases {
		if got := NormalizeTaxFilingStatus(tc.raw, tc.fallback); got != tc.want {
			t.Fatalf("NormalizeTaxFilingStatus(%q, %q) = %q, want %q", tc.raw, tc.fallback, got, tc.want)
		}
	}
}
