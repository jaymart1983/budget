package domain

import (
	"math"
	"strings"
	"testing"
)

func TestComputeFICATarget_Section125DeductedAnd401kIncluded(t *testing.T) {
	// Earner with $150,000 gross, $18,000 Section 125 (HSA + Medical/Dental/Vision + FSA),
	// and $23,500 Traditional 401(k) + $3,000 Roth 401(k).
	// IRS rules: Section 125 is FICA-exempt; 401(k) (Trad & Roth) stays FICA-taxable.
	res := ComputeFICATarget(2026, "mfj", []EarnerFICAInput{
		{
			Earner:           "Earner A",
			Gross:            150000,
			Section125Exempt: 18000,
			Trad401k:         23500,
			Roth401k:         3000,
		},
	})

	if res.FICATaxableWages != 132000 {
		t.Fatalf("expected FICA-taxable wages 132000 (150000 - 18000; 401k included), got %.2f", res.FICATaxableWages)
	}
	wantSS := round2(132000 * 0.062)
	wantMed := round2(132000 * 0.0145)
	if math.Abs(res.SocialSecurityTax-wantSS) > 0.01 {
		t.Fatalf("expected SS tax %.2f, got %.2f", wantSS, res.SocialSecurityTax)
	}
	if math.Abs(res.MedicareTax-wantMed) > 0.01 {
		t.Fatalf("expected Medicare tax %.2f, got %.2f", wantMed, res.MedicareTax)
	}
	if res.AdditionalMedicareTax != 0 {
		t.Fatalf("expected 0 Additional Medicare below $250k MFJ, got %.2f", res.AdditionalMedicareTax)
	}
	wantTotal := round2(wantSS + wantMed)
	if math.Abs(res.TotalFICA-wantTotal) > 0.01 {
		t.Fatalf("expected total FICA %.2f, got %.2f", wantTotal, res.TotalFICA)
	}
}

func TestComputeFICATarget_PerEarnerSSCapAcrossTaxYears(t *testing.T) {
	// Verify SS wage base constants per tax year: 2025 ($176,100), 2026 ($184,500), 2027 ($189,000).
	cases := []struct {
		year     int
		wantBase float64
	}{
		{2025, 176100},
		{2026, 184500},
		{2027, 189000},
	}
	for _, tc := range cases {
		res := ComputeFICATarget(tc.year, "mfj", []EarnerFICAInput{
			{Earner: "Earner A", Gross: 220000, Section125Exempt: 15000}, // $205,000 FICA wages -> capped at wage base
			{Earner: "Earner B", Gross: 90000, Section125Exempt: 10000},  // $80,000 FICA wages -> below wage base
		})
		if res.SSWageBase != tc.wantBase {
			t.Fatalf("year %d: expected SS wage base %.2f, got %.2f", tc.year, tc.wantBase, res.SSWageBase)
		}
		// Per-earner cap: Earner A capped at wageBase, Earner B taxed on full $80,000.
		wantSS := round2(tc.wantBase*0.062 + 80000*0.062)
		if math.Abs(res.SocialSecurityTax-wantSS) > 0.01 {
			t.Fatalf("year %d: expected per-earner SS %.2f, got %.2f", tc.year, wantSS, res.SocialSecurityTax)
		}
		// Total FICA wages = 205,000 + 80,000 = 285,000 -> Additional Medicare on 35,000 (MFJ threshold $250k).
		wantMed := round2(285000 * 0.0145)
		wantAddl := round2((285000 - 250000) * 0.009)
		if math.Abs(res.MedicareTax-wantMed) > 0.01 || math.Abs(res.AdditionalMedicareTax-wantAddl) > 0.01 {
			t.Fatalf("year %d: unexpected Medicare=%.2f (want %.2f) or Addl=%.2f (want %.2f)",
				tc.year, res.MedicareTax, wantMed, res.AdditionalMedicareTax, wantAddl)
		}
	}
}

func TestComputeFICATarget_AdditionalMedicareByFilingStatus(t *testing.T) {
	earners := []EarnerFICAInput{
		{Earner: "Earner A", Gross: 260000, Section125Exempt: 10000}, // $250,000 FICA wages
	}

	mfj := ComputeFICATarget(2026, "mfj", earners)
	if mfj.AdditionalMedicareThreshold != 250000 || mfj.AdditionalMedicareTax != 0 {
		t.Fatalf("MFJ at $250k should have $0 Additional Medicare, got threshold=%.0f tax=%.2f",
			mfj.AdditionalMedicareThreshold, mfj.AdditionalMedicareTax)
	}

	single := ComputeFICATarget(2026, "single", earners)
	wantSingleAddl := round2((250000 - 200000) * 0.009) // $450
	if single.AdditionalMedicareThreshold != 200000 || math.Abs(single.AdditionalMedicareTax-wantSingleAddl) > 0.01 {
		t.Fatalf("Single at $250k expected Addl Medicare %.2f, got %.2f", wantSingleAddl, single.AdditionalMedicareTax)
	}

	hoh := ComputeFICATarget(2026, "hoh", earners)
	if hoh.AdditionalMedicareThreshold != 200000 || math.Abs(hoh.AdditionalMedicareTax-wantSingleAddl) > 0.01 {
		t.Fatalf("HOH at $250k expected Addl Medicare %.2f, got %.2f", wantSingleAddl, hoh.AdditionalMedicareTax)
	}

	mfs := ComputeFICATarget(2026, "mfs", earners)
	wantMFSAddl := round2((250000 - 125000) * 0.009) // $1,125
	if mfs.AdditionalMedicareThreshold != 125000 || math.Abs(mfs.AdditionalMedicareTax-wantMFSAddl) > 0.01 {
		t.Fatalf("MFS at $250k expected Addl Medicare %.2f, got %.2f", wantMFSAddl, mfs.AdditionalMedicareTax)
	}
}

func TestBuildAnnualDistributions_FICASubtitleAndNoFalseShortage(t *testing.T) {
	// Earner with $160,000 gross, $16,000 Section 125 benefits -> $144,000 FICA-taxable wages.
	// Exact employer FICA withholding on $144,000: SS $8,928 + Medicare $2,088 = $11,016.
	// Previously the bug computed target on $160,000 ($12,240), falsely flagging a -$1,224 shortage!
	ytd := map[string]any{
		"social_security": 4464.0,
		"medicare":        1044.0,
		"trad_401k":       10000.0,
	}
	proj := map[string]any{
		"gross":              160000.0,
		"hsa_employee":       6000.0,
		"health_insurance":   7500.0,
		"fsa_dependent_care": 2500.0,
		"trad_401k":          20000.0,
		"social_security":    8928.0,
		"medicare":           2088.0,
		"earner_fica_projections": []EarnerFICAInput{
			{
				Earner:           "Earner A",
				Gross:            160000.0,
				Section125Exempt: 16000.0,
				Trad401k:         20000.0,
			},
		},
	}
	taxEst := map[string]any{
		"filing_status": "mfj",
		"federal":       map[string]any{"line_24_total_tax": 18000.0},
	}

	dists := buildAnnualDistributions(2026, ytd, proj, taxEst, nil, nil)
	var ficaDist map[string]any
	for _, d := range dists {
		if toString(d["key"]) == "fica_tax" {
			ficaDist = d
			break
		}
	}
	if ficaDist == nil {
		t.Fatalf("expected fica_tax distribution entry")
	}
	if math.Abs(toFloat(ficaDist["target_amount"])-11016.0) > 0.01 {
		t.Fatalf("expected FICA target 11016.00 (on $144,000 FICA wages), got %.2f", toFloat(ficaDist["target_amount"]))
	}
	if math.Abs(toFloat(ficaDist["projected_variance"])) > 0.01 {
		t.Fatalf("expected 0 projected variance (no false shortage), got %.2f", toFloat(ficaDist["projected_variance"]))
	}
	subtitle := toString(ficaDist["subtitle"])
	if !strings.Contains(subtitle, "$144,000") || !strings.Contains(subtitle, "Section 125") {
		t.Fatalf("expected FICA subtitle with $144,000 and Section 125, got %q", subtitle)
	}
}
