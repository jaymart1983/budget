package domain

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---------------------------------------------------------------------------
// Constants & Compiled Regexes (matching budget/api/income_taxes.py)
// ---------------------------------------------------------------------------

var cadencePeriods = map[string]int{
	"weekly":       52,
	"biweekly":     26,
	"semi_monthly": 24,
	"monthly":      12,
	"quarterly":    4,
	"annual":       1,
	"annual_bonus": 1,
}

var bonusCadencePayouts = map[string]int{
	"none":        0,
	"quarterly":   4,
	"semi_annual": 2,
	"annual":      1,
}

var validBonusModes = map[string]bool{
	"fixed":             true,
	"percent_of_salary": true,
}

var validPaystubSources = map[string]bool{
	"manual":        true,
	"camera_upload": true,
	"pdf_upload":    true,
	"gmail":         true,
	"projected":     true,
}

var validPaystubLineSections = map[string]bool{
	"earning":  true,
	"pretax":   true,
	"tax":      true,
	"posttax":  true,
	"employer": true,
}

var validTaxFormTypes = map[string]bool{
	"W-2":       true,
	"1099-INT":  true,
	"1099-DIV":  true,
	"1099-B":    true,
	"1099-NEC":  true,
	"1099-MISC": true,
	"1098":      true,
	"1098-E":    true,
	"1098-T":    true,
	"5498-SA":   true,
	"other":     true,
}

var validTaxAdjustmentTypes = map[string]bool{
	"pretax_401k":           true,
	"hsa_contrib":           true,
	"state_529":             true,
	"dependent_care_2441":   true,
	"charitable":            true,
	"mortgage_interest":     true,
	"student_loan_interest": true,
	"other_deduction":       true,
	"other_credit":          true,
	"w4_extra_withholding":  true,
}

var validTaxAdjustmentSources = map[string]bool{
	"ai":     true,
	"manual": true,
}

var sourceUpdateCols = map[string]bool{
	"earner_name":                     true,
	"source_name":                     true,
	"employer_name":                   true,
	"pay_cadence":                     true,
	"net_per_paycheck":                true,
	"gross_annual":                    true,
	"annual_bonus":                    true,
	"bonus_cadence":                   true,
	"bonus_mode":                      true,
	"bonus_fixed_amount":              true,
	"bonus_target_pct":                true,
	"bonus_perf_multiplier":           true,
	"bonus_est_tax_rate":              true,
	"bonus_contrib_401k_pct":          true,
	"retirement_contrib_per_paycheck": true,
	"employer_match_per_paycheck":     true,
	"is_first_of_month":               true,
	"default_breakdown":               true,
	"is_active":                       true,
	"notes":                           true,
}

var paystubUpdateCols = map[string]bool{
	"income_source_id":       true,
	"earner_name":            true,
	"employer_name":          true,
	"pay_date":               true,
	"period_start":           true,
	"period_end":             true,
	"gross_pay":              true,
	"pretax_deductions":      true,
	"federal_tax_withheld":   true,
	"state_tax_withheld":     true,
	"local_tax_withheld":     true,
	"state_code":             true,
	"social_security_tax":    true,
	"medicare_tax":           true,
	"posttax_deductions":     true,
	"net_pay":                true,
	"trad_401k":              true,
	"roth_401k":              true,
	"employer_401k_match":    true,
	"hsa_employee":           true,
	"hsa_employer":           true,
	"fsa_dependent_care":     true,
	"health_insurance":       true,
	"bonus_pay":              true,
	"ytd_gross":              true,
	"ytd_federal_tax":        true,
	"ytd_state_tax":          true,
	"matched_transaction_id": true,
	"is_estimated":           true,
	"source":                 true,
	"raw_extraction":         true,
	"notes":                  true,
}

var adjustmentUpdateCols = map[string]bool{
	"title":                     true,
	"description":               true,
	"adjustment_type":           true,
	"amount":                    true,
	"state_code":                true,
	"estimated_federal_savings": true,
	"estimated_state_savings":   true,
	"is_applied":                true,
}

const taxDisclaimer = "Planning estimate only — not formal tax, legal, or CPA advice. Verify final numbers against official IRS Form 1040, Idaho Form 40/43, and Utah Form TC-40 instructions before filing."

var (
	standardPaystubLineRe = regexp.MustCompile(
		`(?i)(` +
			`401\s*\(?k\)?|roth\s*401|trad(?:itional)?\s*401|employer\s*match` +
			`|fed(?:eral)?\s*(?:income\s*)?(?:tax|withhold|w/?h)|\bfit\b` +
			`|state\s*(?:income\s*)?(?:tax|withhold|w/?h)|\bsit\b|\b(?:id|ut|idaho|utah)\s*(?:state\s*)?(?:income\s*)?tax\b` +
			`|social\s*sec(?:urity)?|\boasdi\b|\bfica\b|medicare|\bss\s*tax\b` +
			`|\bhsa\b|health\s*savings` +
			`|dep(?:endent)?\s*care|\bdcfsa\b|\bfsa\b` +
			`|health\s*(?:ins|plan|prem|care)|medical\s*(?:ins|plan|prem)` +
			`|\b529\b` +
			`|\bregular\b|\bsalary\b|\bbase\s*pay\b|\bhourly\b|\bgross\b|\bbonus\b|\bnet\s*pay\b` +
			`)`,
	)
	localTaxLineRe = regexp.MustCompile(`(?i)\b(local\s*(?:income\s*)?(?:tax|withhold|w/?h)|city\s*tax|county\s*tax|municipal\s*tax)\b`)
	line529Re      = regexp.MustCompile(`(?i)\b529\b|college\s*savings`)
	slugNonAlnumRe = regexp.MustCompile(`[^a-z0-9]+`)

	ytdFedRe      = regexp.MustCompile(`(?i)fed(?:eral)?\s*(?:income\s*)?(?:tax|withhold|w/?h)|\bfit\b`)
	ytdStateRe    = regexp.MustCompile(`(?i)state\s*(?:income\s*)?(?:tax|withhold|w/?h)|\bsit\b|\b(?:id|ut|idaho|utah)\s*(?:state\s*)?(?:income\s*)?tax\b`)
	ytdSSRe       = regexp.MustCompile(`(?i)social\s*sec(?:urity)?|\boasdi\b|\bss\s*(?:employee\s*)?tax\b`)
	ytdMedRe      = regexp.MustCompile(`(?i)medicare`)
	ytd401kRe     = regexp.MustCompile(`(?i)401\s*\(?k\)?`)
	ytdRothRe     = regexp.MustCompile(`(?i)\broth\b`)
	ytdMatchRe    = regexp.MustCompile(`(?i)\bmatch\b|employer\s*401`)
	ytdHSARe      = regexp.MustCompile(`(?i)\bhsa\b|health\s*savings`)
	ytdEmployerRe = regexp.MustCompile(`(?i)\bemployer\b|\ber\b|\bcompany\b`)
	ytdFSARe             = regexp.MustCompile(`(?i)dep(?:endent)?\s*care|\bdcfsa\b|\bfsa\b`)
	ytdHealthRe          = regexp.MustCompile(`(?i)\bmedical\b|\bhealth\b|\bdental\b|\bvision\b`)
	ytdSection125ExtraRe = regexp.MustCompile(`(?i)\bcommuter\b|\btransit\b|\bparking\b|cafeteria|sec(?:tion)?\s*125|\bhcfsa\b|health\s*care\s*fsa|medical\s*fsa|limited\s*purpose\s*fsa`)
	ytdBonusRe           = regexp.MustCompile(`(?i)\bbonus\b|\bmbo\b|\bcommission\b|\bsti\b`)
)

type ledgerDetectionPattern struct {
	bucket  string
	label   string
	adjType string
	re      *regexp.Regexp
}

var ledgerDetectionPatterns = []ledgerDetectionPattern{
	{
		bucket:  "childcare",
		label:   "Childcare & Babysitting (Form 2441 Candidate)",
		adjType: "dependent_care_2441",
		re:      regexp.MustCompile(`(?i)\b(babysit\w*|daycare|child\s*care|preschool|nanny|care\.com|bright\s*horizons|kindercare|montessori|after\s*school)\b`),
	},
	{
		bucket:  "charitable",
		label:   "Charitable Donations (Schedule A Candidate)",
		adjType: "charitable",
		re:      regexp.MustCompile(`(?i)\b(church|tithe|tithing|charity|charit\w+|red\s*cross|united\s*way|salvation\s*army|goodwill|donat\w+|foundation|humane\s*society|food\s*bank|habitat\s*for\s*humanity|gofundme)\b`),
	},
	{
		bucket:  "property_tax",
		label:   "Property Taxes (Schedule A SALT Candidate)",
		adjType: "other_deduction",
		re:      regexp.MustCompile(`(?i)\b(property\s*tax\w*|county\s*treas\w*|tax\s*collector|assessor|ada\s*county|canyon\s*county|salt\s*lake\s*county|utah\s*county\s*treas\w*)\b`),
	},
	{
		bucket:  "state_529",
		label:   "529 Education Savings (IDeal / my529 Candidate)",
		adjType: "state_529",
		re:      regexp.MustCompile(`(?i)\b(529|ideal\s*idaho|my529|uesp|college\s*savings|idaho\s*college\s*savings)\b`),
	},
	{
		bucket:  "medical",
		label:   "Out-of-Pocket Medical & Dental (Schedule A >7.5% AGI Candidate)",
		adjType: "other_deduction",
		re:      regexp.MustCompile(`(?i)\b(hospital|clinic|dental|dentist|orthodont\w*|optometr\w*|pharmacy|urgent\s*care|pediatric\w*|medical\s*center|health\s*system|labcorp|quest\s*diag\w*|st\.\s*luke|intermountain)\b`),
	},
}

var paystubMetricKeys = []string{
	"gross",
	"pretax",
	"federal_tax",
	"state_tax",
	"local_tax",
	"social_security",
	"medicare",
	"posttax",
	"net_pay",
	"trad_401k",
	"roth_401k",
	"employer_401k_match",
	"hsa_employee",
	"hsa_employer",
	"fsa_dependent_care",
	"health_insurance",
	"section125_other",
	"bonus_pay",
}

// ---------------------------------------------------------------------------
// Route Registration
// ---------------------------------------------------------------------------

func (d *Domain) registerIncomeAndTaxRoutes(mux *http.ServeMux) {
	// Income & Paystub routes
	mux.Handle("GET /api/income/summary", d.authWrap(d.handleGetIncomeSummary))
	mux.Handle("POST /api/income/sources", d.authWrap(d.handleCreateIncomeSource))
	mux.Handle("PATCH /api/income/sources/{id}", d.authWrap(d.handleUpdateIncomeSource))
	mux.Handle("DELETE /api/income/sources/{id}", d.authWrap(d.handleDeleteIncomeSource))
	mux.Handle("POST /api/income/paystubs", d.authWrap(d.handleCreatePaystub))
	mux.Handle("PATCH /api/income/paystubs/{id}", d.authWrap(d.handleUpdatePaystub))
	mux.Handle("DELETE /api/income/paystubs/{id}", d.authWrap(d.handleDeletePaystub))

	// Tax Estimator routes
	mux.Handle("GET /api/taxes/estimate", d.authWrap(d.handleGetTaxEstimate))
	mux.Handle("PUT /api/taxes/profile/{year}", d.authWrap(d.handleUpsertTaxProfile))
	mux.Handle("POST /api/taxes/documents", d.authWrap(d.handleCreateTaxDocument))
	mux.Handle("DELETE /api/taxes/documents/{id}", d.authWrap(d.handleDeleteTaxDocument))
	mux.Handle("POST /api/taxes/adjustments", d.authWrap(d.handleCreateTaxAdjustment))
	mux.Handle("PATCH /api/taxes/adjustments/{id}", d.authWrap(d.handleUpdateTaxAdjustment))
	mux.Handle("DELETE /api/taxes/adjustments/{id}", d.authWrap(d.handleDeleteTaxAdjustment))
	mux.Handle("POST /api/taxes/ai-audit", d.authWrap(d.handleTriggerTaxAIAudit))
	mux.Handle("GET /api/taxes/export", d.authWrap(d.handleExportTaxEstimateCSV))
}

// ---------------------------------------------------------------------------
// Internal Domain Helpers (Bonus, YTD Rollups, Distributions, DB Queries)
// ---------------------------------------------------------------------------

func marshalJSONString(v any, empty string) string {
	if v == nil {
		return empty
	}
	b, err := json.Marshal(v)
	if err != nil {
		return empty
	}
	return string(b)
}

func defaultStateResidency(taxYear int) []map[string]any {
	if taxYear == 2027 {
		return []map[string]any{
			{"state": "ID", "start_date": "2027-01-01", "end_date": "2027-06-30", "income_share": 0.5},
			{"state": "UT", "start_date": "2027-07-01", "end_date": "2027-12-31", "income_share": 0.5},
		}
	}
	return []map[string]any{
		{
			"state":        "ID",
			"start_date":   fmt.Sprintf("%d-01-01", taxYear),
			"end_date":     fmt.Sprintf("%d-12-31", taxYear),
			"income_share": 1.0,
		},
	}
}

func defaultDependents() []map[string]any {
	return []map[string]any{
		{"name": "Child 1", "birth_year": 2021},
	}
}

func ensureTaxProfile(ctx context.Context, db *pgxpool.Pool, taxYear int) (map[string]any, error) {
	depsJSON := marshalJSONString(defaultDependents(), "[]")
	resJSON := marshalJSONString(defaultStateResidency(taxYear), "[]")
	_, err := db.Exec(ctx, `
		INSERT INTO fin.tax_year_profiles (tax_year, filing_status, dependents, state_residency)
		VALUES ($1, 'mfj', $2::jsonb, $3::jsonb)
		ON CONFLICT (tax_year) DO NOTHING
	`, taxYear, depsJSON, resJSON)
	if err != nil {
		return nil, err
	}
	return queryRowMap(ctx, db, `SELECT * FROM fin.tax_year_profiles WHERE tax_year = $1`, taxYear)
}

func findMatchingCheckingTx(ctx context.Context, db *pgxpool.Pool, payDate time.Time, netPay float64, excludeStubID *int64) (*int64, error) {
	if netPay <= 0 {
		return nil, nil
	}
	payDateStr := payDate.Format("2006-01-02")
	var excl any
	if excludeStubID != nil {
		excl = *excludeStubID
	}
	var txID int64
	err := db.QueryRow(ctx, `
		SELECT t.id
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		WHERE a.is_active = TRUE
		  AND a.account_type = 'checking'
		  AND t.amount > 0
		  AND t.posted_date BETWEEN ($1::date - INTERVAL '4 days') AND ($1::date + INTERVAL '4 days')
		  AND ABS(t.amount - $2) <= 2.00
		  AND NOT EXISTS (
			  SELECT 1 FROM fin.paystubs p2
			  WHERE p2.matched_transaction_id = t.id
			    AND ($3::bigint IS NULL OR p2.id <> $3::bigint)
		  )
		ORDER BY ABS(t.amount - $2) ASC, ABS(t.posted_date - $1::date) ASC, t.id DESC
		LIMIT 1
	`, payDateStr, netPay, excl).Scan(&txID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &txID, nil
}

const paystubWithLinesSelect = `
	SELECT
		p.*,
		t.posted_date AS matched_tx_date,
		t.amount AS matched_tx_amount,
		t.merchant_name AS matched_tx_merchant,
		t.description AS matched_tx_description,
		a.name AS matched_tx_account_name,
		COALESCE(
			(
				SELECT json_agg(
					json_build_object(
						'id', l.id,
						'paystub_id', l.paystub_id,
						'section', l.section,
						'label', l.label,
						'current_amount', l.current_amount,
						'ytd_amount', l.ytd_amount
					)
					ORDER BY l.id
				)
				FROM fin.paystub_lines l
				WHERE l.paystub_id = p.id
			),
			'[]'::json
		) AS lines
	FROM fin.paystubs p
	LEFT JOIN fin.transactions t ON t.id = p.matched_transaction_id
	LEFT JOIN fin.accounts a ON a.id = t.account_id
`

func fetchPaystubsForYear(ctx context.Context, db *pgxpool.Pool, year int) ([]map[string]any, error) {
	start := fmt.Sprintf("%d-01-01", year)
	end := fmt.Sprintf("%d-12-31", year)
	return queryRowsMaps(ctx, db, paystubWithLinesSelect+`
		WHERE p.pay_date >= $1::date AND p.pay_date <= $2::date
		ORDER BY p.pay_date DESC, p.id DESC
	`, start, end)
}

func fetchSinglePaystub(ctx context.Context, db *pgxpool.Pool, stubID int64) (map[string]any, error) {
	row, err := queryRowMap(ctx, db, paystubWithLinesSelect+` WHERE p.id = $1`, stubID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

func formatPaystubRow(row map[string]any) map[string]any {
	if row == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(row)+1)
	for k, v := range row {
		out[k] = v
	}
	if out["lines"] == nil {
		out["lines"] = []any{}
	}
	if out["matched_transaction_id"] != nil {
		out["matched_transaction"] = map[string]any{
			"id":            out["matched_transaction_id"],
			"posted_date":   out["matched_tx_date"],
			"amount":        out["matched_tx_amount"],
			"merchant_name": toString(out["matched_tx_merchant"]),
			"description":   toString(out["matched_tx_description"]),
			"account_name":  toString(out["matched_tx_account_name"]),
		}
	} else {
		out["matched_transaction"] = nil
	}
	return out
}

func effectivePretax(stub map[string]any) float64 {
	explicit := toFloat(stub["pretax_deductions"])
	if explicit > 0 {
		return explicit
	}
	return toFloat(stub["trad_401k"]) +
		toFloat(stub["hsa_employee"]) +
		toFloat(stub["fsa_dependent_care"]) +
		toFloat(stub["health_insurance"])
}

func sourceDisplayLabel(earnerName, employerName string) string {
	earner := strings.TrimSpace(earnerName)
	employer := strings.TrimSpace(employerName)
	if employer != "" {
		return earner + " @ " + employer
	}
	return earner
}

func normalizeBonusTaxRate(raw any, def float64) float64 {
	rate := def
	if raw != nil && raw != "" {
		rate = toFloat(raw)
	}
	if rate < 0 {
		rate = 0
	}
	if rate > 1.0 {
		rate = rate / 100.0
	}
	if rate > 1.0 {
		rate = 1.0
	}
	return round4(rate)
}

func isBonusStub(stub map[string]any) bool {
	bonusPay := toFloat(stub["bonus_pay"])
	grossPay := toFloat(stub["gross_pay"])
	return bonusPay > 0 && bonusPay >= (grossPay*0.5)
}

func computeSourceBonusEstimate(src map[string]any, actualBonusYTD float64) map[string]any {
	cadence := strings.ToLower(strings.TrimSpace(toString(src["bonus_cadence"])))
	if _, ok := bonusCadencePayouts[cadence]; !ok {
		cadence = "none"
	}
	mode := strings.ToLower(strings.TrimSpace(toString(src["bonus_mode"])))
	if !validBonusModes[mode] {
		mode = "fixed"
	}

	payoutsPerYear := bonusCadencePayouts[cadence]
	grossAnnual := math.Max(0, toFloat(src["gross_annual"]))
	fixedAmount := math.Max(0, toFloat(src["bonus_fixed_amount"]))
	targetPct := math.Max(0, toFloat(src["bonus_target_pct"]))
	perfMult := 1.0
	if src["bonus_perf_multiplier"] != nil && src["bonus_perf_multiplier"] != "" {
		perfMult = toFloat(src["bonus_perf_multiplier"])
	}
	perfMult = math.Max(0, math.Min(2.0, perfMult))
	taxRate := normalizeBonusTaxRate(src["bonus_est_tax_rate"], 0.30)
	contrib401kPct := math.Max(0, math.Min(100.0, toFloat(src["bonus_contrib_401k_pct"])))
	fallbackAnnualBonus := math.Max(0, toFloat(src["annual_bonus"]))
	actualYTD := round2(math.Max(0, actualBonusYTD))

	var annualGrossEst, grossPerPayout, est401kPerPayout, estTaxesPerPayout, netPerPayout float64
	var est401kAnnual, estTaxesAnnual, netAnnual float64

	if cadence == "none" {
		if fallbackAnnualBonus > 0 {
			annualGrossEst = round2(fallbackAnnualBonus)
		}
		est401kAnnual = round2(annualGrossEst * (contrib401kPct / 100.0))
		estTaxesAnnual = round2(math.Max(0, annualGrossEst-est401kAnnual) * taxRate)
		netAnnual = round2(math.Max(0, annualGrossEst-est401kAnnual-estTaxesAnnual))
	} else {
		if mode == "percent_of_salary" {
			annualGrossEst = round2(grossAnnual * (targetPct / 100.0) * perfMult)
		} else {
			annualGrossEst = round2(fixedAmount * float64(payoutsPerYear) * perfMult)
		}
		if payoutsPerYear > 0 {
			grossPerPayout = round2(annualGrossEst / float64(payoutsPerYear))
		}
		est401kPerPayout = round2(grossPerPayout * (contrib401kPct / 100.0))
		estTaxesPerPayout = round2(math.Max(0, grossPerPayout-est401kPerPayout) * taxRate)
		netPerPayout = round2(math.Max(0, grossPerPayout-est401kPerPayout-estTaxesPerPayout))
		est401kAnnual = round2(est401kPerPayout * float64(payoutsPerYear))
		estTaxesAnnual = round2(estTaxesPerPayout * float64(payoutsPerYear))
		netAnnual = round2(netPerPayout * float64(payoutsPerYear))
	}

	return map[string]any{
		"bonus_cadence":        cadence,
		"bonus_mode":           mode,
		"payouts_per_year":     payoutsPerYear,
		"perf_multiplier":      perfMult,
		"est_tax_rate":         taxRate,
		"contrib_401k_pct":     contrib401kPct,
		"annual_gross_est":     annualGrossEst,
		"gross_per_payout":     grossPerPayout,
		"est_401k_per_payout":  est401kPerPayout,
		"est_taxes_per_payout": estTaxesPerPayout,
		"net_per_payout":       netPerPayout,
		"est_401k_annual":      est401kAnnual,
		"est_taxes_annual":     estTaxesAnnual,
		"net_annual":           netAnnual,
		"actual_bonus_ytd":     actualYTD,
		"remaining_bonus_est":  round2(math.Max(0, annualGrossEst-actualYTD)),
	}
}

func enrichIncomeSource(src map[string]any, actualBonusYTD float64) map[string]any {
	out := make(map[string]any, len(src)+2)
	for k, v := range src {
		out[k] = v
	}
	out["display_label"] = sourceDisplayLabel(toString(out["earner_name"]), toString(out["employer_name"]))
	out["bonus_estimate"] = computeSourceBonusEstimate(src, actualBonusYTD)
	return out
}

// extractStubYTDTotals extracts YTD totals from a paystub's top-level ytd_* columns
// and nested paystub_lines, skipping Workday posttax wash lines (HSA Employer / GTL Imputed)
// and capturing zero-current YTD earning lines like MBO Bonus.
func extractStubYTDTotals(stub map[string]any) map[string]float64 {
	out := make(map[string]float64, len(paystubMetricKeys))
	for _, k := range paystubMetricKeys {
		out[k] = 0
	}
	out["gross"] = math.Max(0, toFloat(stub["ytd_gross"]))
	out["federal_tax"] = math.Max(0, toFloat(stub["ytd_federal_tax"]))
	out["state_tax"] = math.Max(0, toFloat(stub["ytd_state_tax"]))

	lines := asMapSlice(stub["lines"])
	if len(lines) == 0 {
		return out
	}

	earningLabels := make(map[string]bool)
	for _, ln := range lines {
		if strings.ToLower(strings.TrimSpace(toString(ln["section"]))) == "earning" {
			lbl := strings.ToLower(strings.TrimSpace(toString(ln["label"])))
			if lbl != "" {
				earningLabels[lbl] = true
			}
		}
	}

	lineFed := 0.0
	lineState := 0.0
	lineHSAEr := 0.0

	for _, ln := range lines {
		ytdAmt := math.Max(0, toFloat(ln["ytd_amount"]))
		if ytdAmt <= 0 {
			continue
		}
		sec := strings.ToLower(strings.TrimSpace(toString(ln["section"])))
		label := strings.TrimSpace(toString(ln["label"]))
		low := strings.ToLower(label)

		switch sec {
		case "tax":
			switch {
			case ytdFedRe.MatchString(label):
				lineFed += ytdAmt
			case ytdStateRe.MatchString(label):
				lineState += ytdAmt
			case localTaxLineRe.MatchString(label):
				out["local_tax"] += ytdAmt
			case ytdSSRe.MatchString(label):
				out["social_security"] += ytdAmt
			case ytdMedRe.MatchString(label):
				out["medicare"] += ytdAmt
			}
		case "pretax":
			out["pretax"] += ytdAmt
			switch {
			case ytd401kRe.MatchString(label):
				if ytdRothRe.MatchString(label) {
					out["roth_401k"] += ytdAmt
				} else {
					out["trad_401k"] += ytdAmt
				}
			case ytdHSARe.MatchString(label) && !ytdEmployerRe.MatchString(label):
				out["hsa_employee"] += ytdAmt
			case ytdFSARe.MatchString(label):
				out["fsa_dependent_care"] += ytdAmt
			case ytdHealthRe.MatchString(label):
				out["health_insurance"] += ytdAmt
			case ytdSection125ExtraRe.MatchString(label):
				out["section125_other"] += ytdAmt
			}
		case "posttax":
			if ytd401kRe.MatchString(label) && ytdRothRe.MatchString(label) {
				out["roth_401k"] += ytdAmt
			}
			// Skip Workday imputed/employer wash lines that duplicate an earning label.
			if !earningLabels[low] {
				out["posttax"] += ytdAmt
			}
		case "employer":
			if ytd401kRe.MatchString(label) || ytdMatchRe.MatchString(label) {
				out["employer_401k_match"] += ytdAmt
			} else if ytdHSARe.MatchString(label) {
				lineHSAEr = math.Max(lineHSAEr, ytdAmt)
			}
		case "earning":
			if ytdHSARe.MatchString(label) && ytdEmployerRe.MatchString(label) {
				lineHSAEr = math.Max(lineHSAEr, ytdAmt)
			} else if ytdBonusRe.MatchString(label) {
				out["bonus_pay"] += ytdAmt
			}
		}
	}

	out["federal_tax"] = math.Max(out["federal_tax"], lineFed)
	out["state_tax"] = math.Max(out["state_tax"], lineState)
	out["hsa_employer"] = math.Max(out["hsa_employer"], lineHSAEr)
	out["pretax"] = math.Max(
		out["pretax"],
		out["trad_401k"]+out["hsa_employee"]+out["fsa_dependent_care"]+out["health_insurance"]+out["section125_other"],
	)
	if out["gross"] > 0 {
		totalTaxes := out["federal_tax"] + out["state_tax"] + out["local_tax"] + out["social_security"] + out["medicare"]
		out["net_pay"] = math.Max(0, out["gross"]-out["pretax"]-totalTaxes-out["posttax"])
	}
	return out
}

// extractStubCurrentSection125Other sums current-period Section 125 pre-tax lines not already
// captured by hsa_employee, fsa_dependent_care, or health_insurance (e.g. commuter/cafeteria).
func extractStubCurrentSection125Other(stub map[string]any) float64 {
	if stub == nil {
		return 0
	}
	total := 0.0
	for _, ln := range asMapSlice(stub["lines"]) {
		if strings.ToLower(strings.TrimSpace(toString(ln["section"]))) != "pretax" {
			continue
		}
		label := strings.TrimSpace(toString(ln["label"]))
		if ytd401kRe.MatchString(label) || ytdHSARe.MatchString(label) || ytdFSARe.MatchString(label) || ytdHealthRe.MatchString(label) {
			continue
		}
		if ytdSection125ExtraRe.MatchString(label) {
			total += math.Max(0, toFloat(ln["current_amount"]))
		}
	}
	return round2(total)
}

// EarnerFICAInput holds projected annual wages and IRS Section 125 FICA-exempt pre-tax deductions for one earner.
type EarnerFICAInput struct {
	Earner           string  `json:"earner"`
	Gross            float64 `json:"gross"`
	Section125Exempt float64 `json:"section125_exempt"`
	Trad401k         float64 `json:"trad_401k"`
	Roth401k         float64 `json:"roth_401k"`
}

// FICATargetResult holds IRS-accurate FICA (Social Security + Medicare + Additional Medicare) estimates.
type FICATargetResult struct {
	GrossWages                  float64 `json:"gross_wages"`
	Section125Exempt            float64 `json:"section125_exempt"`
	FICATaxableWages            float64 `json:"fica_taxable_wages"`
	SSWageBase                  float64 `json:"ss_wage_base"`
	SocialSecurityTax           float64 `json:"social_security_tax"`
	MedicareTax                 float64 `json:"medicare_tax"`
	AdditionalMedicareThreshold float64 `json:"additional_medicare_threshold"`
	AdditionalMedicareTax       float64 `json:"additional_medicare_tax"`
	TotalFICA                   float64 `json:"total_fica"`
	FilingStatus                string  `json:"filing_status"`
	EarnerCount                 int     `json:"earner_count"`
}

// AdditionalMedicareThreshold returns the IRS Form 8959 Additional Medicare 0.9% threshold for the filing status.
func AdditionalMedicareThreshold(filingStatus string) float64 {
	switch normalizeFilingStatus(filingStatus) {
	case "mfj":
		return 250000.0
	case "mfs":
		return 125000.0
	default: // single, hoh
		return 200000.0
	}
}

// ComputeFICATarget computes IRS-accurate annual FICA target:
//   - Subtracts Section 125 FICA-exempt pre-tax deductions (HSA employee, Medical/Health, Dental, Vision,
//     Healthcare/Dependent Care FSA, commuter/cafeteria) from each earner's gross pay.
//   - Keeps Traditional 401(k) and Roth 401(k) INCLUDED in FICA-taxable wages per IRS rules.
//   - Applies Social Security 6.2% capped PER EARNER at the tax year's ss_wage_base.
//   - Applies Medicare 1.45% on total FICA-taxable wages + Additional Medicare 0.9% above filing-status threshold.
func ComputeFICATarget(year int, filingStatus string, earners []EarnerFICAInput) FICATargetResult {
	_, rules := getTaxYearRules(year)
	ssWageBase := rules.irsLimits["ss_wage_base"]
	fs := normalizeFilingStatus(filingStatus)
	addlThreshold := AdditionalMedicareThreshold(fs)

	totalGross := 0.0
	totalSec125 := 0.0
	totalFicaWages := 0.0
	totalSS := 0.0

	for _, e := range earners {
		gross := math.Max(0, e.Gross)
		sec125 := math.Max(0, math.Min(gross, e.Section125Exempt))
		ficaWages := math.Max(0, gross-sec125)
		totalGross += gross
		totalSec125 += sec125
		totalFicaWages += ficaWages
		totalSS += math.Min(ficaWages, ssWageBase) * 0.062
	}

	medicareBase := totalFicaWages * 0.0145
	addlMedicare := math.Max(0, totalFicaWages-addlThreshold) * 0.009
	totalFICA := round2(totalSS + medicareBase + addlMedicare)

	return FICATargetResult{
		GrossWages:                  round2(totalGross),
		Section125Exempt:            round2(totalSec125),
		FICATaxableWages:            round2(totalFicaWages),
		SSWageBase:                  round2(ssWageBase),
		SocialSecurityTax:           round2(totalSS),
		MedicareTax:                 round2(medicareBase),
		AdditionalMedicareThreshold: round2(addlThreshold),
		AdditionalMedicareTax:       round2(addlMedicare),
		TotalFICA:                   totalFICA,
		FilingStatus:                fs,
		EarnerCount:                 len(earners),
	}
}

func formatWholeMoneyCommas(v float64) string {
	n := int64(math.Round(math.Abs(v)))
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func computeIncomeYTDAndProjection(
	year int,
	sources []map[string]any,
	paystubs []map[string]any,
	latestStubsBySource map[int64]map[string]any,
) (map[string]any, map[string]any, []map[string]any) {
	ytd := make(map[string]float64, len(paystubMetricKeys))
	for _, k := range paystubMetricKeys {
		ytd[k] = 0
	}
	stateTaxByState := make(map[string]float64)
	stubsBySource := make(map[int64][]map[string]any)
	stubsByEarnerGroup := make(map[string][]map[string]any)
	groupOrder := make([]string, 0)
	sourceEarnerByID := make(map[int64]string, len(sources))
	for _, s := range sources {
		if sid := toInt64(s["id"]); sid > 0 {
			sourceEarnerByID[sid] = strings.TrimSpace(toString(s["earner_name"]))
		}
	}
	earnerFICA := make(map[string]*EarnerFICAInput)
	earnerOrder := make([]string, 0)
	addEarnerFICA := func(earnerLabel string, gross, sec125, trad401k, roth401k float64) {
		norm := strings.ToLower(strings.TrimSpace(earnerLabel))
		if norm == "" {
			norm = "primary"
		}
		entry, ok := earnerFICA[norm]
		if !ok {
			disp := strings.TrimSpace(earnerLabel)
			if disp == "" {
				disp = "Primary"
			}
			entry = &EarnerFICAInput{Earner: disp}
			earnerFICA[norm] = entry
			earnerOrder = append(earnerOrder, norm)
		}
		entry.Gross += gross
		entry.Section125Exempt += sec125
		entry.Trad401k += trad401k
		entry.Roth401k += roth401k
	}

	for _, p := range paystubs {
		var grpKey string
		if p["income_source_id"] != nil {
			srcID := toInt64(p["income_source_id"])
			stubsBySource[srcID] = append(stubsBySource[srcID], p)
			grpKey = fmt.Sprintf("src:%d", srcID)
		} else {
			ename := strings.ToLower(strings.TrimSpace(toString(p["earner_name"])))
			emp := strings.ToLower(strings.TrimSpace(toString(p["employer_name"])))
			grpKey = fmt.Sprintf("name:%s@%s", ename, emp)
		}
		if _, exists := stubsByEarnerGroup[grpKey]; !exists {
			groupOrder = append(groupOrder, grpKey)
		}
		stubsByEarnerGroup[grpKey] = append(stubsByEarnerGroup[grpKey], p)
	}

	// For each earner/employer group, compare summed current periods vs latest stub's YTD columns/lines.
	for _, grpKey := range groupOrder {
		grpStubs := stubsByEarnerGroup[grpKey]
		grpSum := make(map[string]float64, len(paystubMetricKeys))
		grpStateSum := make(map[string]float64)

		for _, p := range grpStubs {
			stTax := toFloat(p["state_tax_withheld"])
			stCode := strings.ToUpper(strings.TrimSpace(toString(p["state_code"])))
			if stCode == "" {
				stCode = "ID"
			}

			grpSum["gross"] += toFloat(p["gross_pay"])
			grpSum["pretax"] += effectivePretax(p)
			grpSum["federal_tax"] += toFloat(p["federal_tax_withheld"])
			grpSum["state_tax"] += stTax
			grpSum["local_tax"] += toFloat(p["local_tax_withheld"])
			grpSum["social_security"] += toFloat(p["social_security_tax"])
			grpSum["medicare"] += toFloat(p["medicare_tax"])
			grpSum["posttax"] += toFloat(p["posttax_deductions"])
			grpSum["net_pay"] += toFloat(p["net_pay"])
			grpSum["trad_401k"] += toFloat(p["trad_401k"])
			grpSum["roth_401k"] += toFloat(p["roth_401k"])
			grpSum["employer_401k_match"] += toFloat(p["employer_401k_match"])
			grpSum["hsa_employee"] += toFloat(p["hsa_employee"])
			grpSum["hsa_employer"] += toFloat(p["hsa_employer"])
			grpSum["fsa_dependent_care"] += toFloat(p["fsa_dependent_care"])
			grpSum["health_insurance"] += toFloat(p["health_insurance"])
			grpSum["section125_other"] += extractStubCurrentSection125Other(p)
			grpSum["bonus_pay"] += toFloat(p["bonus_pay"])

			if stTax > 0 {
				grpStateSum[stCode] += stTax
			}
		}

		// Paystubs are ordered pay_date DESC, id DESC -> grpStubs[0] is the latest stub for this earner.
		latestStub := grpStubs[0]
		stubYTD := extractStubYTDTotals(latestStub)
		grpEff := make(map[string]float64, len(paystubMetricKeys))
		for _, k := range paystubMetricKeys {
			grpEff[k] = math.Max(grpSum[k], stubYTD[k])
			ytd[k] += grpEff[k]
		}
		earnerLbl := strings.TrimSpace(toString(latestStub["earner_name"]))
		if earnerLbl == "" && latestStub["income_source_id"] != nil {
			earnerLbl = sourceEarnerByID[toInt64(latestStub["income_source_id"])]
		}
		if earnerLbl == "" {
			earnerLbl = grpKey
		}
		grpSec125 := grpEff["hsa_employee"] + grpEff["health_insurance"] + grpEff["fsa_dependent_care"] + grpEff["section125_other"]
		addEarnerFICA(earnerLbl, grpEff["gross"], grpSec125, grpEff["trad_401k"], grpEff["roth_401k"])

		latestStateCode := strings.ToUpper(strings.TrimSpace(toString(latestStub["state_code"])))
		if latestStateCode == "" {
			latestStateCode = "ID"
		}
		effStateTotal := math.Max(grpSum["state_tax"], stubYTD["state_tax"])
		sumStateTotal := 0.0
		for _, v := range grpStateSum {
			sumStateTotal += v
		}
		if effStateTotal > sumStateTotal {
			grpStateSum[latestStateCode] += effStateTotal - sumStateTotal
		}
		for sc, val := range grpStateSum {
			if val > 0 {
				stateTaxByState[sc] += val
			}
		}
	}

	// Projection for remaining pay periods
	today := todayUTCDate()
	proj := make(map[string]float64, len(ytd))
	for k, v := range ytd {
		proj[k] = v
	}
	projStateTaxByState := make(map[string]float64, len(stateTaxByState))
	for k, v := range stateTaxByState {
		projStateTaxByState[k] = v
	}
	maxRemainingPeriods := 0

	if year >= today.Year() {
		yearStart := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
		yearEnd := time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
		totalDays := int(yearEnd.Sub(yearStart).Hours()/24) + 1
		if totalDays < 1 {
			totalDays = 1
		}

		for _, src := range sources {
			if src["is_active"] != nil && !toBool(src["is_active"]) {
				continue
			}
			srcID := toInt64(src["id"])
			cadence := strings.TrimSpace(toString(src["pay_cadence"]))
			if cadence == "" {
				cadence = "semi_monthly"
			}
			periodsPerYear, ok := cadencePeriods[cadence]
			if !ok {
				periodsPerYear = 24
			}
			srcStubs := stubsBySource[srcID]
			regularStubs := make([]map[string]any, 0, len(srcStubs))
			recordedBonus := 0.0
			for _, s := range srcStubs {
				if !isBonusStub(s) {
					regularStubs = append(regularStubs, s)
				}
				recordedBonus += toFloat(s["bonus_pay"])
			}
			if len(srcStubs) > 0 {
				latestYTD := extractStubYTDTotals(srcStubs[0])
				if latestYTD["bonus_pay"] > recordedBonus {
					recordedBonus = latestYTD["bonus_pay"]
				}
			}
			bonusEst := computeSourceBonusEstimate(src, recordedBonus)

			if cadence == "annual_bonus" {
				if len(srcStubs) == 0 {
					bonusAmt := toFloat(bonusEst["annual_gross_est"])
					if bonusAmt == 0 {
						bonusAmt = toFloat(src["gross_annual"])
					}
					if bonusAmt > 0 {
						proj["gross"] += bonusAmt
						proj["bonus_pay"] += bonusAmt
						addEarnerFICA(toString(src["earner_name"]), bonusAmt, 0, 0, 0)
						netPer := toFloat(src["net_per_paycheck"])
						if netPer > 0 {
							proj["net_pay"] += netPer
						} else if toFloat(bonusEst["net_annual"]) > 0 {
							proj["net_pay"] += toFloat(bonusEst["net_annual"])
						} else {
							proj["net_pay"] += round2(bonusAmt * 0.72)
						}
					}
				}
				continue
			}

			var remaining int
			if year > today.Year() {
				remaining = periodsPerYear - len(regularStubs)
				if remaining < 0 {
					remaining = 0
				}
			} else {
				refDate := today
				if len(regularStubs) > 0 {
					if lp, err := time.Parse("2006-01-02", toString(regularStubs[0]["pay_date"])); err == nil && lp.After(refDate) {
						refDate = lp
					}
				}
				daysLeft := int(yearEnd.Sub(refDate).Hours() / 24)
				if daysLeft < 0 {
					daysLeft = 0
				}
				fracLeft := float64(daysLeft) / float64(totalDays)
				estRem := int(math.Round(fracLeft * float64(periodsPerYear)))
				capRem := periodsPerYear - len(regularStubs)
				if capRem < 0 {
					capRem = 0
				}
				remaining = estRem
				if remaining > capRem {
					remaining = capRem
				}
				if remaining < 0 {
					remaining = 0
				}
			}

			if remaining > maxRemainingPeriods {
				maxRemainingPeriods = remaining
			}

			if remaining > 0 {
				var latestAny map[string]any
				if latestStubsBySource != nil {
					latestAny = latestStubsBySource[srcID]
					if latestAny != nil && isBonusStub(latestAny) {
						latestAny = nil
					}
				}
				var tpl map[string]any
				if len(regularStubs) > 0 {
					tpl = regularStubs[0]
				} else {
					tpl = latestAny
				}
				breakdown, _ := src["default_breakdown"].(map[string]any)
				if breakdown == nil {
					breakdown = map[string]any{}
				}

				getTpl := func(stubKey, bdKey string, fallback float64) float64 {
					if tpl != nil && tpl[stubKey] != nil {
						return toFloat(tpl[stubKey])
					}
					if bdKey != "" && breakdown[bdKey] != nil {
						return toFloat(breakdown[bdKey])
					}
					if breakdown[stubKey] != nil {
						return toFloat(breakdown[stubKey])
					}
					return fallback
				}

				grossAnn := toFloat(src["gross_annual"])
				netFallback := toFloat(src["net_per_paycheck"])
				grossFallback := netFallback
				if grossAnn > 0 {
					grossFallback = round2(grossAnn / float64(periodsPerYear))
				}
				retFallback := toFloat(src["retirement_contrib_per_paycheck"])
				matchFallback := toFloat(src["employer_match_per_paycheck"])

				perGross := getTpl("gross_pay", "gross", grossFallback)
				perTrad401k := getTpl("trad_401k", "trad_401k", retFallback)
				perRoth401k := getTpl("roth_401k", "roth_401k", 0)
				perMatch := getTpl("employer_401k_match", "employer_401k_match", matchFallback)
				perHSAEmp := getTpl("hsa_employee", "hsa_employee", 0)
				perHSAEr := getTpl("hsa_employer", "hsa_employer", 0)
				perFSA := getTpl("fsa_dependent_care", "fsa_dependent_care", 0)
				perHealth := getTpl("health_insurance", "health_insurance", 0)
				perSec125Other := extractStubCurrentSection125Other(tpl)
				explicitPretax := getTpl("pretax_deductions", "pretax", 0)
				perPretax := explicitPretax
				if perPretax <= 0 {
					perPretax = perTrad401k + perHSAEmp + perFSA + perHealth + perSec125Other
				}
				perFed := getTpl("federal_tax_withheld", "federal_tax", 0)
				perSt := getTpl("state_tax_withheld", "state_tax", 0)
				perLocal := getTpl("local_tax_withheld", "local_tax", 0)
				perSS := getTpl("social_security_tax", "social_security", 0)
				perMed := getTpl("medicare_tax", "medicare", 0)
				perPosttax := getTpl("posttax_deductions", "posttax", 0)
				perNet := getTpl("net_pay", "net_pay", netFallback)

				stCode := ""
				if tpl != nil {
					stCode = strings.ToUpper(strings.TrimSpace(toString(tpl["state_code"])))
				}
				if stCode == "" {
					stCode = strings.ToUpper(strings.TrimSpace(toString(breakdown["state_code"])))
				}
				if stCode == "" {
					stCode = "ID"
				}

				remF := float64(remaining)
				proj["gross"] += perGross * remF
				proj["pretax"] += perPretax * remF
				proj["federal_tax"] += perFed * remF
				proj["state_tax"] += perSt * remF
				proj["local_tax"] += perLocal * remF
				proj["social_security"] += perSS * remF
				proj["medicare"] += perMed * remF
				proj["posttax"] += perPosttax * remF
				proj["net_pay"] += perNet * remF
				proj["trad_401k"] += perTrad401k * remF
				proj["roth_401k"] += perRoth401k * remF
				proj["employer_401k_match"] += perMatch * remF
				proj["hsa_employee"] += perHSAEmp * remF
				proj["hsa_employer"] += perHSAEr * remF
				proj["fsa_dependent_care"] += perFSA * remF
				proj["health_insurance"] += perHealth * remF
				proj["section125_other"] += perSec125Other * remF

				srcEarner := strings.TrimSpace(toString(src["earner_name"]))
				if srcEarner == "" {
					srcEarner = fmt.Sprintf("src:%d", srcID)
				}
				perSec125 := perHSAEmp + perHealth + perFSA + perSec125Other
				addEarnerFICA(srcEarner, perGross*remF, perSec125*remF, perTrad401k*remF, perRoth401k*remF)

				if perSt > 0 {
					projStateTaxByState[stCode] += perSt * remF
				}
			}

			// Include remaining estimated bonus configured on the source.
			remBonus := toFloat(bonusEst["remaining_bonus_est"])
			annBonusGross := toFloat(bonusEst["annual_gross_est"])
			if remBonus > 0 && annBonusGross > 0 {
				ratio := remBonus / annBonusGross
				remBonus401k := round2(toFloat(bonusEst["est_401k_annual"]) * ratio)
				remBonusNet := round2(toFloat(bonusEst["net_annual"]) * ratio)
				proj["gross"] += remBonus
				proj["bonus_pay"] += remBonus
				srcEarner := strings.TrimSpace(toString(src["earner_name"]))
				if srcEarner == "" {
					srcEarner = fmt.Sprintf("src:%d", srcID)
				}
				addEarnerFICA(srcEarner, remBonus, 0, remBonus401k, 0)
				if remBonus401k > 0 {
					proj["trad_401k"] += remBonus401k
					proj["pretax"] += remBonus401k
				}
				if remBonusNet > 0 {
					proj["net_pay"] += remBonusNet
				}
			}
		}
	}

	// IRS Annual Contribution Limit Trackers
	_, rules := getTaxYearRules(year)
	limitsCfg := rules.irsLimits

	limitEntry := func(key, label string, ytdVal, projVal, capVal float64) map[string]any {
		ytdQ := round2(ytdVal)
		projQ := round2(projVal)
		capQ := round2(capVal)
		remQ := round2(math.Max(0, capQ-ytdQ))
		pct := 0.0
		projPct := 0.0
		if capQ > 0 {
			pct = round2((ytdQ / capQ) * 100.0)
			projPct = round2((projQ / capQ) * 100.0)
		}
		return map[string]any{
			"key":              key,
			"label":            label,
			"ytd":              ytdQ,
			"projected_annual": projQ,
			"cap":              capQ,
			"remaining":        remQ,
			"pct":              pct,
			"projected_pct":    projPct,
		}
	}

	irsLimits := []map[string]any{
		limitEntry(
			"401k_employee",
			"401(k) Employee Deferral (Trad + Roth)",
			ytd["trad_401k"]+ytd["roth_401k"],
			proj["trad_401k"]+proj["roth_401k"],
			limitsCfg["401k_employee"],
		),
		limitEntry(
			"hsa_family",
			"Family HSA (Employee + Employer)",
			ytd["hsa_employee"]+ytd["hsa_employer"],
			proj["hsa_employee"]+proj["hsa_employer"],
			limitsCfg["hsa_family"],
		),
		limitEntry(
			"dependent_care_fsa",
			"Dependent Care FSA",
			ytd["fsa_dependent_care"],
			proj["fsa_dependent_care"],
			limitsCfg["dependent_care_fsa"],
		),
		limitEntry(
			"ss_wage_base",
			"Social Security Wage Base Cap",
			ytd["gross"],
			proj["gross"],
			limitsCfg["ss_wage_base"],
		),
	}

	ytdOut := make(map[string]any, len(paystubMetricKeys)+2)
	for _, k := range paystubMetricKeys {
		ytdOut[k] = round2(ytd[k])
	}
	ytdOut["paystub_count"] = len(paystubs)
	ytdStateOut := make(map[string]float64, len(stateTaxByState))
	for k, v := range stateTaxByState {
		ytdStateOut[k] = round2(v)
	}
	ytdOut["state_tax_by_state"] = ytdStateOut

	projOut := make(map[string]any, len(paystubMetricKeys)+6)
	for _, k := range paystubMetricKeys {
		projOut[k] = round2(proj[k])
	}
	projOut["w2_taxable_wages"] = round2(math.Max(0, proj["gross"]-proj["pretax"]))
	totalSec125Proj := round2(proj["hsa_employee"] + proj["health_insurance"] + proj["fsa_dependent_care"] + proj["section125_other"])
	projOut["section125_exempt"] = totalSec125Proj
	projOut["fica_taxable_wages"] = round2(math.Max(0, proj["gross"]-totalSec125Proj))
	earnerFICAList := make([]EarnerFICAInput, 0, len(earnerOrder))
	for _, ek := range earnerOrder {
		e := earnerFICA[ek]
		earnerFICAList = append(earnerFICAList, EarnerFICAInput{
			Earner:           e.Earner,
			Gross:            round2(e.Gross),
			Section125Exempt: round2(e.Section125Exempt),
			Trad401k:         round2(e.Trad401k),
			Roth401k:         round2(e.Roth401k),
		})
	}
	projOut["earner_fica_projections"] = earnerFICAList
	projOut["remaining_pay_periods"] = maxRemainingPeriods
	projStateOut := make(map[string]float64, len(projStateTaxByState))
	for k, v := range projStateTaxByState {
		projStateOut[k] = round2(v)
	}
	projOut["state_tax_by_state"] = projStateOut

	return ytdOut, projOut, irsLimits
}

func fetchPaystubLinesSummaryForYear(ctx context.Context, db *pgxpool.Pool, year int) ([]map[string]any, error) {
	start := fmt.Sprintf("%d-01-01", year)
	end := fmt.Sprintf("%d-12-31", year)
	return queryRowsMaps(ctx, db, `
		WITH per_earner AS (
			SELECT
				COALESCE(p.income_source_id, -1) AS src_key,
				LOWER(TRIM(COALESCE(p.earner_name, ''))) AS earner_key,
				l.section,
				TRIM(l.label) AS label,
				COALESCE(SUM(l.current_amount), 0) AS cur_sum,
				COALESCE(MAX(l.ytd_amount), 0) AS ytd_max,
				COUNT(*) AS line_count
			FROM fin.paystub_lines l
			JOIN fin.paystubs p ON p.id = l.paystub_id
			WHERE p.pay_date >= $1::date AND p.pay_date <= $2::date
			GROUP BY
				COALESCE(p.income_source_id, -1),
				LOWER(TRIM(COALESCE(p.earner_name, ''))),
				l.section,
				TRIM(l.label)
			HAVING COALESCE(SUM(l.current_amount), 0) > 0 OR COALESCE(MAX(l.ytd_amount), 0) > 0
		)
		SELECT
			section,
			label,
			COALESCE(SUM(cur_sum), 0) AS total_current,
			COALESCE(SUM(ytd_max), 0) AS max_ytd,
			COALESCE(SUM(GREATEST(cur_sum, ytd_max)), 0) AS effective_ytd,
			SUM(line_count) AS line_count
		FROM per_earner
		GROUP BY section, label
		ORDER BY COALESCE(SUM(GREATEST(cur_sum, ytd_max)), 0) DESC, label ASC
	`, start, end)
}

func buildAnnualDistributions(
	year int,
	ytdSummary map[string]any,
	projectedAnnual map[string]any,
	taxEstimate map[string]any,
	detectedLedgerItems []map[string]any,
	paystubLineAgg []map[string]any,
) []map[string]any {
	_, rules := getTaxYearRules(year)
	limitsCfg := rules.irsLimits
	distributions := make([]map[string]any, 0, 16)

	makeEntry := func(
		key, label, category string,
		ytdAmt, projAmt float64,
		targetAmt *float64,
		targetLabel string,
		employerAmt, employerProjAmt *float64,
		section *string,
		lineCount *int,
	) map[string]any {
		ytdQ := round2(ytdAmt)
		projQ := round2(projAmt)
		var tgtVal, remVal, varVal, ytdPct, projPct any
		if targetAmt != nil {
			tq := round2(*targetAmt)
			tgtVal = tq
			remVal = round2(math.Max(0, tq-ytdQ))
			varVal = round2(projQ - tq)
			if tq > 0 {
				ytdPct = round2((ytdQ / tq) * 100.0)
				projPct = round2((projQ / tq) * 100.0)
			}
		}
		item := map[string]any{
			"key":                key,
			"label":              label,
			"category":           category,
			"ytd_amount":         ytdQ,
			"projected_amount":   projQ,
			"target_amount":      tgtVal,
			"remaining_amount":   remVal,
			"projected_variance": varVal,
			"target_label":       targetLabel,
			"ytd_pct":            ytdPct,
			"projected_pct":      projPct,
		}
		if employerAmt != nil {
			item["employer_amount"] = round2(*employerAmt)
		}
		if employerProjAmt != nil {
			item["employer_projected_amount"] = round2(*employerProjAmt)
		}
		if section != nil {
			item["section"] = *section
		}
		if lineCount != nil {
			item["line_count"] = *lineCount
		}
		return item
	}

	// 1. Tax Distributions (category = 'tax')
	fedYTD := toFloat(ytdSummary["federal_tax"])
	fedProj := toFloat(projectedAnnual["federal_tax"])
	fedEst, _ := taxEstimate["federal"].(map[string]any)
	fedTarget := toFloat(fedEst["line_24_total_tax"])
	if fedYTD > 0 || fedTarget > 0 {
		distributions = append(distributions, makeEntry(
			"federal_income_tax",
			"Federal Income Tax",
			"tax",
			fedYTD,
			fedProj,
			&fedTarget,
			"Est. 1040 Required",
			nil, nil, nil, nil,
		))
	}

	ytdStateMap := make(map[string]float64)
	for k, v := range asFloatMap(ytdSummary["state_tax_by_state"]) {
		ytdStateMap[strings.ToUpper(k)] = v
	}
	projStateMap := make(map[string]float64)
	for k, v := range asFloatMap(projectedAnnual["state_tax_by_state"]) {
		projStateMap[strings.ToUpper(k)] = v
	}

	stateWSList := asMapSlice(taxEstimate["states"])
	stateWSMap := make(map[string]map[string]any, len(stateWSList))
	orderedStates := make([]string, 0, len(stateWSList)+2)
	seenStates := make(map[string]bool)
	for _, ws := range stateWSList {
		stCode := strings.ToUpper(strings.TrimSpace(toString(ws["state"])))
		if stCode != "" {
			stateWSMap[stCode] = ws
			if !seenStates[stCode] {
				seenStates[stCode] = true
				orderedStates = append(orderedStates, stCode)
			}
		}
	}
	extraStateCodes := make([]string, 0)
	for k := range ytdStateMap {
		if k != "" && !seenStates[k] {
			seenStates[k] = true
			extraStateCodes = append(extraStateCodes, k)
		}
	}
	for k := range projStateMap {
		if k != "" && !seenStates[k] {
			seenStates[k] = true
			extraStateCodes = append(extraStateCodes, k)
		}
	}
	sort.Strings(extraStateCodes)
	orderedStates = append(orderedStates, extraStateCodes...)

	for _, stCode := range orderedStates {
		ws := stateWSMap[stCode]
		stYTD := ytdStateMap[stCode]
		var stProj float64
		if v, ok := projStateMap[stCode]; ok {
			stProj = v
		} else if ws != nil {
			stProj = toFloat(ws["state_withheld"])
		} else {
			stProj = stYTD
		}
		stTarget := 0.0
		if ws != nil {
			stTarget = toFloat(ws["net_tax"])
		}
		if stYTD > 0 || stTarget > 0 {
			tgt := stTarget
			distributions = append(distributions, makeEntry(
				"state_tax_"+strings.ToLower(stCode),
				fmt.Sprintf("State Tax (%s)", stCode),
				"tax",
				stYTD,
				stProj,
				&tgt,
				fmt.Sprintf("Est. %s Required", stCode),
				nil, nil, nil, nil,
			))
		}
	}

	localYTD := toFloat(ytdSummary["local_tax"])
	localProj := toFloat(projectedAnnual["local_tax"])
	if localYTD > 0 {
		distributions = append(distributions, makeEntry(
			"local_tax",
			"Local Tax",
			"tax",
			localYTD,
			localProj,
			nil, "",
			nil, nil, nil, nil,
		))
	}

	ficaYTD := toFloat(ytdSummary["social_security"]) + toFloat(ytdSummary["medicare"])
	ficaProj := toFloat(projectedAnnual["social_security"]) + toFloat(projectedAnnual["medicare"])
	filingStatus := normalizeFilingStatus(taxEstimate["filing_status"])
	var earners []EarnerFICAInput
	switch rawEarns := projectedAnnual["earner_fica_projections"].(type) {
	case []EarnerFICAInput:
		earners = rawEarns
	case []any:
		for _, item := range rawEarns {
			if m, ok := item.(map[string]any); ok {
				earners = append(earners, EarnerFICAInput{
					Earner:           toString(m["earner"]),
					Gross:            toFloat(m["gross"]),
					Section125Exempt: toFloat(m["section125_exempt"]),
					Trad401k:         toFloat(m["trad_401k"]),
					Roth401k:         toFloat(m["roth_401k"]),
				})
			}
		}
	}
	if len(earners) == 0 {
		projGross := math.Max(0, toFloat(projectedAnnual["gross"]))
		sec125 := toFloat(projectedAnnual["hsa_employee"]) +
			toFloat(projectedAnnual["health_insurance"]) +
			toFloat(projectedAnnual["fsa_dependent_care"]) +
			toFloat(projectedAnnual["section125_other"])
		if projGross > 0 {
			earners = []EarnerFICAInput{{
				Earner:           "Household",
				Gross:            projGross,
				Section125Exempt: sec125,
				Trad401k:         toFloat(projectedAnnual["trad_401k"]),
				Roth401k:         toFloat(projectedAnnual["roth_401k"]),
			}}
		}
	}
	ficaRes := ComputeFICATarget(year, filingStatus, earners)
	ficaTarget := ficaRes.TotalFICA
	if ficaYTD > 0 || ficaTarget > 0 {
		ficaEntry := makeEntry(
			"fica_tax",
			"FICA (Social Security & Medicare)",
			"tax",
			ficaYTD,
			ficaProj,
			&ficaTarget,
			"Est. FICA Required",
			nil, nil, nil, nil,
		)
		if ficaRes.Section125Exempt > 0 {
			ficaEntry["subtitle"] = fmt.Sprintf(
				"FICA-taxable wages: $%s (Gross − Section 125 HSA/Health/Dental/Vision/FSA)",
				formatWholeMoneyCommas(ficaRes.FICATaxableWages),
			)
		} else {
			ficaEntry["subtitle"] = fmt.Sprintf(
				"FICA-taxable wages: $%s (401(k) included per IRS rules)",
				formatWholeMoneyCommas(ficaRes.FICATaxableWages),
			)
		}
		ficaEntry["fica_breakdown"] = ficaRes
		distributions = append(distributions, ficaEntry)
	}

	// 2. Contribution & Benefit Distributions (category = 'contribution', ONLY when YTD > 0)
	emp401kYTD := toFloat(ytdSummary["trad_401k"]) + toFloat(ytdSummary["roth_401k"])
	emp401kProj := toFloat(projectedAnnual["trad_401k"]) + toFloat(projectedAnnual["roth_401k"])
	er401kYTD := toFloat(ytdSummary["employer_401k_match"])
	er401kProj := toFloat(projectedAnnual["employer_401k_match"])
	if emp401kYTD > 0 || er401kYTD > 0 {
		cap401k := limitsCfg["401k_employee"]
		distributions = append(distributions, makeEntry(
			"401k_contributions",
			"401(k) Contributions",
			"contribution",
			emp401kYTD,
			emp401kProj,
			&cap401k,
			fmt.Sprintf("%d IRS Employee Limit", year),
			&er401kYTD, &er401kProj, nil, nil,
		))
	}

	hsaEmpYTD := toFloat(ytdSummary["hsa_employee"])
	hsaErYTD := toFloat(ytdSummary["hsa_employer"])
	hsaYTD := hsaEmpYTD + hsaErYTD
	hsaErProj := toFloat(projectedAnnual["hsa_employer"])
	hsaProj := toFloat(projectedAnnual["hsa_employee"]) + hsaErProj
	if hsaYTD > 0 {
		capHSA := limitsCfg["hsa_family"]
		distributions = append(distributions, makeEntry(
			"hsa",
			"Health Savings Account (HSA)",
			"contribution",
			hsaYTD,
			hsaProj,
			&capHSA,
			fmt.Sprintf("%d IRS Family HSA Limit", year),
			&hsaErYTD, &hsaErProj, nil, nil,
		))
	}

	fsaYTD := toFloat(ytdSummary["fsa_dependent_care"])
	fsaProj := toFloat(projectedAnnual["fsa_dependent_care"])
	if fsaYTD > 0 {
		capFSA := limitsCfg["dependent_care_fsa"]
		distributions = append(distributions, makeEntry(
			"dependent_care_fsa",
			"Dependent Care FSA",
			"contribution",
			fsaYTD,
			fsaProj,
			&capFSA,
			fmt.Sprintf("%d IRS DCFSA Limit", year),
			nil, nil, nil, nil,
		))
	}

	healthYTD := toFloat(ytdSummary["health_insurance"])
	healthProj := toFloat(projectedAnnual["health_insurance"])
	if healthYTD > 0 {
		distributions = append(distributions, makeEntry(
			"health_insurance",
			"Health / Medical Insurance",
			"contribution",
			healthYTD,
			healthProj,
			nil, "",
			nil, nil, nil, nil,
		))
	}

	ledger529 := 0.0
	for _, bucket := range detectedLedgerItems {
		if toString(bucket["bucket"]) == "state_529" {
			ledger529 += math.Max(0, toFloat(bucket["total_amount"]))
		}
	}

	lineEffectiveYTD := func(ln map[string]any) float64 {
		if ln["effective_ytd"] != nil {
			return math.Max(0, round2(toFloat(ln["effective_ytd"])))
		}
		return math.Max(0, math.Max(round2(toFloat(ln["total_current"])), round2(toFloat(ln["max_ytd"]))))
	}

	paystub529 := 0.0
	for _, ln := range paystubLineAgg {
		lbl := strings.TrimSpace(toString(ln["label"]))
		if lbl != "" && line529Re.MatchString(lbl) {
			paystub529 += lineEffectiveYTD(ln)
		}
	}

	total529YTD := round2(ledger529 + paystub529)
	if total529YTD > 0 {
		distributions = append(distributions, makeEntry(
			"college_529",
			"529 College Savings",
			"contribution",
			total529YTD,
			total529YTD,
			nil, "",
			nil, nil, nil, nil,
		))
	}

	// 3. Dynamic AI / Custom Paystub Line Items (category = 'custom')
	earningLineLabels := make(map[string]bool)
	for _, ln := range paystubLineAgg {
		if strings.ToLower(strings.TrimSpace(toString(ln["section"]))) == "earning" {
			lbl := strings.ToLower(strings.TrimSpace(toString(ln["label"])))
			if lbl != "" {
				earningLineLabels[lbl] = true
			}
		}
	}
	seenCustomKeys := make(map[string]bool)
	for _, ln := range paystubLineAgg {
		section := strings.ToLower(strings.TrimSpace(toString(ln["section"])))
		label := strings.TrimSpace(toString(ln["label"]))
		amt := lineEffectiveYTD(ln)
		if label == "" || amt <= 0 {
			continue
		}
		if standardPaystubLineRe.MatchString(label) || line529Re.MatchString(label) {
			continue
		}
		// Pretax medical/dental/vision are already included in Health / Medical Insurance above.
		if section == "pretax" && ytdHealthRe.MatchString(label) {
			continue
		}
		// Skip Workday posttax imputed offset lines that duplicate an earning label.
		if section == "posttax" && earningLineLabels[strings.ToLower(label)] {
			continue
		}
		if localYTD > 0 && localTaxLineRe.MatchString(label) {
			continue
		}
		slug := strings.Trim(slugNonAlnumRe.ReplaceAllString(strings.ToLower(section+"_"+label), "_"), "_")
		if slug == "" {
			slug = "item"
		}
		key := "custom_" + slug
		if seenCustomKeys[key] {
			continue
		}
		seenCustomKeys[key] = true
		lc := int(toInt64(ln["line_count"]))
		if lc < 1 {
			lc = 1
		}
		secCopy := section
		distributions = append(distributions, makeEntry(
			key,
			label,
			"custom",
			amt,
			amt,
			nil, "",
			nil, nil,
			&secCopy,
			&lc,
		))
	}

	return distributions
}

func detectLedgerTaxItems(ctx context.Context, db *pgxpool.Pool, year int) ([]map[string]any, error) {
	start := fmt.Sprintf("%d-01-01", year)
	end := fmt.Sprintf("%d-12-31", year)
	rows, err := queryRowsMaps(ctx, db, `
		SELECT
			t.id,
			t.posted_date,
			t.amount,
			t.merchant_name,
			t.description,
			COALESCE(c.name, '') AS category_name
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND t.is_transfer = FALSE
		  AND t.amount < 0
		  AND t.posted_date >= $1::date
		  AND t.posted_date <= $2::date
		ORDER BY t.posted_date DESC, t.id DESC
	`, start, end)
	if err != nil {
		return nil, err
	}

	type bucketAcc struct {
		bucket  string
		label   string
		adjType string
		total   float64
		count   int
		txs     []map[string]any
	}
	buckets := make(map[string]*bucketAcc)

	for _, row := range rows {
		merchant := toString(row["merchant_name"])
		desc := toString(row["description"])
		cat := toString(row["category_name"])
		haystack := merchant + " " + desc
		amt := math.Abs(toFloat(row["amount"]))
		if amt <= 0 {
			continue
		}

		var matchKey, matchLabel, matchAdj string
		catLow := strings.ToLower(cat)
		hayLow := strings.ToLower(haystack)

		if catLow == "childcare & family" {
			matchKey = "childcare"
			matchLabel = "Childcare & Babysitting (Form 2441 Candidate)"
			matchAdj = "dependent_care_2441"
		} else if catLow == "529 & investing" && (strings.Contains(hayLow, "529") || strings.Contains(hayLow, "ideal") || strings.Contains(hayLow, "my529")) {
			matchKey = "state_529"
			matchLabel = "529 Education Savings (IDeal / my529 Candidate)"
			matchAdj = "state_529"
		}

		if matchKey == "" {
			for _, pat := range ledgerDetectionPatterns {
				if pat.re.MatchString(haystack) {
					matchKey = pat.bucket
					matchLabel = pat.label
					matchAdj = pat.adjType
					break
				}
			}
		}
		if matchKey == "" {
			continue
		}

		b, exists := buckets[matchKey]
		if !exists {
			b = &bucketAcc{
				bucket:  matchKey,
				label:   matchLabel,
				adjType: matchAdj,
				txs:     make([]map[string]any, 0, 10),
			}
			buckets[matchKey] = b
		}
		b.total += amt
		b.count++
		if len(b.txs) < 10 {
			b.txs = append(b.txs, map[string]any{
				"id":            toInt64(row["id"]),
				"posted_date":   toString(row["posted_date"]),
				"merchant_name": merchant,
				"description":   desc,
				"category_name": cat,
				"amount":        round2(amt),
			})
		}
	}

	result := make([]map[string]any, 0, len(buckets))
	for _, b := range buckets {
		result = append(result, map[string]any{
			"bucket":                    b.bucket,
			"label":                     b.label,
			"suggested_adjustment_type": b.adjType,
			"total_amount":              round2(b.total),
			"tx_count":                  b.count,
			"transactions":              b.txs,
		})
	}
	sort.Slice(result, func(i, j int) bool {
		return toFloat(result[i]["total_amount"]) > toFloat(result[j]["total_amount"])
	})
	return result, nil
}

func fetchDebtInterestForYear(ctx context.Context, db *pgxpool.Pool, year int) (float64, float64, error) {
	start := fmt.Sprintf("%d-01-01", year)
	end := fmt.Sprintf("%d-12-31", year)
	rows, err := queryRowsMaps(ctx, db, `
		SELECT
			dp.tax_interest_category,
			COALESCE(SUM(dr.interest_paid), 0) AS total_interest
		FROM fin.debt_reconciliations dr
		JOIN fin.debt_profiles dp ON dp.account_id = dr.account_id
		JOIN fin.accounts a ON a.id = dr.account_id
		WHERE a.is_active = TRUE
		  AND dr.reconcile_date >= $1::date
		  AND dr.reconcile_date <= $2::date
		  AND dp.tax_interest_category IN ('mortgage_1098', 'heloc', 'student_loan_1098e')
		GROUP BY dp.tax_interest_category
	`, start, end)
	if err != nil {
		return 0, 0, err
	}
	mortgageInt := 0.0
	studentLoanInt := 0.0
	for _, r := range rows {
		cat := toString(r["tax_interest_category"])
		amt := math.Max(0, toFloat(r["total_interest"]))
		if cat == "mortgage_1098" || cat == "heloc" {
			mortgageInt += amt
		} else if cat == "student_loan_1098e" {
			studentLoanInt += amt
		}
	}
	return round2(mortgageInt), round2(studentLoanInt), nil
}

func fetchLatestStubsBySource(ctx context.Context, db *pgxpool.Pool) (map[int64]map[string]any, error) {
	rows, err := queryRowsMaps(ctx, db, `
		SELECT DISTINCT ON (income_source_id) *
		FROM fin.paystubs
		WHERE income_source_id IS NOT NULL
		ORDER BY
			income_source_id,
			(bonus_pay > 0 AND bonus_pay >= gross_pay * 0.5) ASC,
			pay_date DESC,
			id DESC
	`)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]map[string]any, len(rows))
	for _, r := range rows {
		if r["income_source_id"] != nil {
			out[toInt64(r["income_source_id"])] = r
		}
	}
	return out, nil
}

type taxBundleRawContext struct {
	profile         map[string]any
	incomeInputs    map[string]any
	deductionInputs map[string]any
	documents       []map[string]any
	adjustments     []map[string]any
}

func buildTaxEstimateBundle(
	ctx context.Context,
	db *pgxpool.Pool,
	year int,
	sources []map[string]any,
	paystubs []map[string]any,
	projectedAnnual map[string]any,
) (map[string]any, taxBundleRawContext, error) {
	var rawCtx taxBundleRawContext

	profile, err := ensureTaxProfile(ctx, db, year)
	if err != nil {
		return nil, rawCtx, err
	}

	if sources == nil {
		sources, err = queryRowsMaps(ctx, db, `SELECT * FROM fin.income_sources WHERE is_active = TRUE ORDER BY earner_name, id`)
		if err != nil {
			return nil, rawCtx, err
		}
	}

	documents, err := queryRowsMaps(ctx, db, `SELECT * FROM fin.tax_documents WHERE tax_year = $1 ORDER BY form_type, id DESC`, year)
	if err != nil {
		return nil, rawCtx, err
	}

	adjustments, err := queryRowsMaps(ctx, db, `
		SELECT * FROM fin.tax_adjustments
		WHERE tax_year = $1
		ORDER BY is_applied DESC, (estimated_federal_savings + estimated_state_savings) DESC, id DESC
	`, year)
	if err != nil {
		return nil, rawCtx, err
	}

	if paystubs == nil {
		paystubs, err = fetchPaystubsForYear(ctx, db, year)
		if err != nil {
			return nil, rawCtx, err
		}
	}

	if projectedAnnual == nil {
		var latestBySource map[int64]map[string]any
		if year > todayUTCDate().Year() {
			latestBySource, err = fetchLatestStubsBySource(ctx, db)
			if err != nil {
				return nil, rawCtx, err
			}
		}
		_, projectedAnnual, _ = computeIncomeYTDAndProjection(year, sources, paystubs, latestBySource)
	}

	debtMortgageInt, debtStudentLoanInt, err := fetchDebtInterestForYear(ctx, db, year)
	if err != nil {
		return nil, rawCtx, err
	}

	detectedLedgerItems, err := detectLedgerTaxItems(ctx, db, year)
	if err != nil {
		return nil, rawCtx, err
	}

	// Distribute projected state withholding across residency states when projecting a future
	// relocation year with zero actual paystubs yet.
	residency := asMapSlice(profile["state_residency"])
	projStateMap := asFloatMap(projectedAnnual["state_tax_by_state"])
	if projStateMap == nil {
		projStateMap = map[string]float64{}
	}
	if len(paystubs) == 0 && len(residency) > 1 && toFloat(projectedAnnual["state_tax"]) > 0 {
		totalProjSt := toFloat(projectedAnnual["state_tax"])
		projStateMap = make(map[string]float64, len(residency))
		for _, entry := range residency {
			st := strings.ToUpper(strings.TrimSpace(toString(entry["state"])))
			if st == "" {
				st = "ID"
			}
			share := 1.0
			if entry["income_share"] != nil && entry["income_share"] != "" {
				share = toFloat(entry["income_share"])
			}
			share = math.Max(0, math.Min(1.0, share))
			projStateMap[st] = round2(totalProjSt * share)
		}
	}

	incomeInputs := map[string]any{
		"wages":                   projectedAnnual["w2_taxable_wages"],
		"federal_withheld":        projectedAnnual["federal_tax"],
		"state_withheld":          projectedAnnual["state_tax"],
		"state_withheld_by_state": projStateMap,
		"fsa_dependent_care":      projectedAnnual["fsa_dependent_care"],
	}
	deductionInputs := map[string]any{
		"mortgage_interest":     debtMortgageInt,
		"student_loan_interest": debtStudentLoanInt,
	}
	remainingPeriods := int(toInt64(projectedAnnual["remaining_pay_periods"]))
	if remainingPeriods < 1 {
		remainingPeriods = 1
	}

	estimate := computeFullTaxEstimate(
		year,
		profile,
		incomeInputs,
		deductionInputs,
		documents,
		adjustments,
		remainingPeriods,
	)

	usingW2 := false
	for _, doc := range documents {
		if strings.ToUpper(strings.TrimSpace(toString(doc["form_type"]))) == "W-2" {
			usingW2 = true
			break
		}
	}

	rawCtx = taxBundleRawContext{
		profile:         profile,
		incomeInputs:    incomeInputs,
		deductionInputs: deductionInputs,
		documents:       documents,
		adjustments:     adjustments,
	}

	bundle := map[string]any{
		"year":     year,
		"profile":  profile,
		"estimate": estimate,
		"data_sources": map[string]any{
			"using_w2_documents":                        usingW2,
			"paystub_count":                             len(paystubs),
			"remaining_pay_periods":                     int(toInt64(projectedAnnual["remaining_pay_periods"])),
			"debt_reconciliation_mortgage_interest":     debtMortgageInt,
			"debt_reconciliation_student_loan_interest": debtStudentLoanInt,
		},
		"documents":             documents,
		"adjustments":           adjustments,
		"detected_ledger_items": detectedLedgerItems,
		"disclaimer":            taxDisclaimer,
	}
	return bundle, rawCtx, nil
}

// computeTaxEstimate loads all tax inputs from PostgreSQL and returns the complete
// Federal Form 1040 + Idaho/Utah tax estimate bundle (used by HTTP API & MCP tools).
func computeTaxEstimate(ctx context.Context, db *pgxpool.Pool, taxYear int) (map[string]any, error) {
	if taxYear <= 0 {
		taxYear = todayUTCDate().Year()
	}
	bundle, _, err := buildTaxEstimateBundle(ctx, db, taxYear, nil, nil, nil)
	return bundle, err
}

func parseTargetYearQuery(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("year"))
	if raw == "" {
		return todayUTCDate().Year(), nil
	}
	yr, err := strconv.Atoi(raw)
	if err != nil || yr < 2020 || yr > 2035 {
		return 0, errors.New("year must be between 2020 and 2035")
	}
	return yr, nil
}

// ---------------------------------------------------------------------------
// Income & Paystub HTTP Handlers
// ---------------------------------------------------------------------------

func (d *Domain) handleGetIncomeSummary(w http.ResponseWriter, r *http.Request) {
	targetYear, err := parseTargetYearQuery(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()

	sources, err := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.income_sources WHERE is_active = TRUE ORDER BY earner_name, id`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load income sources: "+err.Error())
		return
	}
	paystubsRaw, err := fetchPaystubsForYear(ctx, d.db, targetYear)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load paystubs: "+err.Error())
		return
	}

	var latestBySource map[int64]map[string]any
	if targetYear > todayUTCDate().Year() {
		latestBySource, err = fetchLatestStubsBySource(ctx, d.db)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Failed to load latest paystubs: "+err.Error())
			return
		}
	}

	ytdSummary, projectedAnnual, irsLimits := computeIncomeYTDAndProjection(targetYear, sources, paystubsRaw, latestBySource)

	taxBundle, _, err := buildTaxEstimateBundle(ctx, d.db, targetYear, sources, paystubsRaw, projectedAnnual)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to compute tax estimate: "+err.Error())
		return
	}
	paystubLineAgg, err := fetchPaystubLinesSummaryForYear(ctx, d.db, targetYear)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to aggregate paystub lines: "+err.Error())
		return
	}

	actualBonusBySource := make(map[int64]float64)
	latestBonusYTDBySource := make(map[int64]float64)
	seenLatestSrc := make(map[int64]bool)
	for _, p := range paystubsRaw {
		if p["income_source_id"] != nil {
			srcID := toInt64(p["income_source_id"])
			actualBonusBySource[srcID] += toFloat(p["bonus_pay"])
			if !seenLatestSrc[srcID] {
				seenLatestSrc[srcID] = true
				latestBonusYTDBySource[srcID] = extractStubYTDTotals(p)["bonus_pay"]
			}
		}
	}
	for srcID, ytdBonus := range latestBonusYTDBySource {
		if ytdBonus > actualBonusBySource[srcID] {
			actualBonusBySource[srcID] = ytdBonus
		}
	}

	enrichedSources := make([]map[string]any, 0, len(sources))
	for _, src := range sources {
		srcID := toInt64(src["id"])
		enrichedSources = append(enrichedSources, enrichIncomeSource(src, actualBonusBySource[srcID]))
	}

	formattedPaystubs := make([]map[string]any, 0, len(paystubsRaw))
	for _, p := range paystubsRaw {
		formattedPaystubs = append(formattedPaystubs, formatPaystubRow(p))
	}

	taxEstimate, _ := taxBundle["estimate"].(map[string]any)
	detectedLedger := asMapSlice(taxBundle["detected_ledger_items"])

	annualDistributions := buildAnnualDistributions(
		targetYear,
		ytdSummary,
		projectedAnnual,
		taxEstimate,
		detectedLedger,
		paystubLineAgg,
	)

	writeJSON(w, http.StatusOK, map[string]any{
		"year":                 targetYear,
		"income_sources":       enrichedSources,
		"paystubs":             formattedPaystubs,
		"ytd_summary":          ytdSummary,
		"irs_limits":           irsLimits,
		"annual_distributions": annualDistributions,
		"projected_annual":     projectedAnnual,
	})
}

func (d *Domain) handleCreateIncomeSource(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EarnerName                   string         `json:"earner_name"`
		SourceName                   string         `json:"source_name"`
		EmployerName                 string         `json:"employer_name"`
		PayCadence                   string         `json:"pay_cadence"`
		NetPerPaycheck               float64        `json:"net_per_paycheck"`
		GrossAnnual                  *float64       `json:"gross_annual"`
		AnnualBonus                  float64        `json:"annual_bonus"`
		BonusCadence                 string         `json:"bonus_cadence"`
		BonusMode                    string         `json:"bonus_mode"`
		BonusFixedAmount             float64        `json:"bonus_fixed_amount"`
		BonusTargetPct               float64        `json:"bonus_target_pct"`
		BonusPerfMultiplier          *float64       `json:"bonus_perf_multiplier"`
		BonusEstTaxRate              *float64       `json:"bonus_est_tax_rate"`
		BonusContrib401kPct          float64        `json:"bonus_contrib_401k_pct"`
		RetirementContribPerPaycheck float64        `json:"retirement_contrib_per_paycheck"`
		EmployerMatchPerPaycheck     float64        `json:"employer_match_per_paycheck"`
		IsFirstOfMonth               *bool          `json:"is_first_of_month"`
		DefaultBreakdown             map[string]any `json:"default_breakdown"`
		Notes                        string         `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	earnerClean := strings.TrimSpace(body.EarnerName)
	if earnerClean == "" || len(earnerClean) > 120 {
		writeErr(w, http.StatusBadRequest, "earner_name is required (1-120 chars)")
		return
	}
	payCadence := strings.TrimSpace(body.PayCadence)
	if payCadence == "" {
		payCadence = "semi_monthly"
	}
	if _, ok := cadencePeriods[payCadence]; !ok {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid pay_cadence %q", payCadence))
		return
	}
	bonusCadence := strings.ToLower(strings.TrimSpace(body.BonusCadence))
	if bonusCadence == "" {
		bonusCadence = "none"
	}
	if _, ok := bonusCadencePayouts[bonusCadence]; !ok {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid bonus_cadence %q", body.BonusCadence))
		return
	}
	bonusMode := strings.ToLower(strings.TrimSpace(body.BonusMode))
	if bonusMode == "" {
		bonusMode = "fixed"
	}
	if !validBonusModes[bonusMode] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid bonus_mode %q", body.BonusMode))
		return
	}

	perfMult := 1.0
	if body.BonusPerfMultiplier != nil {
		if *body.BonusPerfMultiplier < 0 || *body.BonusPerfMultiplier > 2.0 {
			writeErr(w, http.StatusBadRequest, "bonus_perf_multiplier must be between 0 and 2.0")
			return
		}
		perfMult = *body.BonusPerfMultiplier
	}

	employerClean := strings.TrimSpace(body.EmployerName)
	sourceName := strings.TrimSpace(body.SourceName)
	if sourceName == "" {
		sourceName = sourceDisplayLabel(earnerClean, employerClean)
	}
	var rawTaxRate any
	if body.BonusEstTaxRate != nil {
		rawTaxRate = *body.BonusEstTaxRate
	}
	normTaxRate := normalizeBonusTaxRate(rawTaxRate, 0.30)
	norm401kPct := math.Max(0, math.Min(99.99, body.BonusContrib401kPct))

	isFirstOfMonth := true
	if body.IsFirstOfMonth != nil {
		isFirstOfMonth = *body.IsFirstOfMonth
	}

	effectiveAnnualBonus := body.AnnualBonus
	if bonusCadence != "none" {
		var grossVal any
		if body.GrossAnnual != nil {
			grossVal = *body.GrossAnnual
		}
		est := computeSourceBonusEstimate(map[string]any{
			"gross_annual":           grossVal,
			"annual_bonus":           body.AnnualBonus,
			"bonus_cadence":          bonusCadence,
			"bonus_mode":             bonusMode,
			"bonus_fixed_amount":     body.BonusFixedAmount,
			"bonus_target_pct":       body.BonusTargetPct,
			"bonus_perf_multiplier":  perfMult,
			"bonus_est_tax_rate":     normTaxRate,
			"bonus_contrib_401k_pct": norm401kPct,
		}, 0)
		effectiveAnnualBonus = toFloat(est["annual_gross_est"])
	}

	var grossArg any
	if body.GrossAnnual != nil {
		grossArg = *body.GrossAnnual
	}
	bdJSON := marshalJSONString(body.DefaultBreakdown, "{}")

	row, err := queryRowMap(r.Context(), d.db, `
		INSERT INTO fin.income_sources (
			earner_name, source_name, employer_name, pay_cadence,
			net_per_paycheck, gross_annual, annual_bonus,
			bonus_cadence, bonus_mode, bonus_fixed_amount, bonus_target_pct,
			bonus_perf_multiplier, bonus_est_tax_rate, bonus_contrib_401k_pct,
			retirement_contrib_per_paycheck, employer_match_per_paycheck,
			is_first_of_month, default_breakdown, notes
		)
		VALUES (
			$1, $2, $3, $4,
			$5, $6, $7,
			$8, $9, $10, $11,
			$12, $13, $14,
			$15, $16,
			$17, $18::jsonb, $19
		)
		RETURNING *
	`,
		earnerClean, sourceName, employerClean, payCadence,
		body.NetPerPaycheck, grossArg, effectiveAnnualBonus,
		bonusCadence, bonusMode, body.BonusFixedAmount, body.BonusTargetPct,
		perfMult, normTaxRate, norm401kPct,
		body.RetirementContribPerPaycheck, body.EmployerMatchPerPaycheck,
		isFirstOfMonth, bdJSON, strings.TrimSpace(body.Notes),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to create income source: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"income_source": enrichIncomeSource(row, 0)})
}

func (d *Domain) handleUpdateIncomeSource(w http.ResponseWriter, r *http.Request) {
	sourceID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid income source id")
		return
	}
	var updates map[string]any
	if err := decodeJSON(r, &updates); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if len(updates) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}

	if v, ok := updates["pay_cadence"]; ok {
		pc := strings.TrimSpace(toString(v))
		if _, valid := cadencePeriods[pc]; !valid {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid pay_cadence %q", pc))
			return
		}
		updates["pay_cadence"] = pc
	}
	if v, ok := updates["bonus_cadence"]; ok {
		bc := strings.ToLower(strings.TrimSpace(toString(v)))
		if _, valid := bonusCadencePayouts[bc]; !valid {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid bonus_cadence %q", bc))
			return
		}
		updates["bonus_cadence"] = bc
	}
	if v, ok := updates["bonus_mode"]; ok {
		bm := strings.ToLower(strings.TrimSpace(toString(v)))
		if !validBonusModes[bm] {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid bonus_mode %q", bm))
			return
		}
		updates["bonus_mode"] = bm
	}
	if v, ok := updates["bonus_perf_multiplier"]; ok && v != nil {
		pm := toFloat(v)
		if pm < 0 || pm > 2.0 {
			writeErr(w, http.StatusBadRequest, "bonus_perf_multiplier must be between 0 and 2.0")
			return
		}
		updates["bonus_perf_multiplier"] = pm
	}
	if v, ok := updates["bonus_est_tax_rate"]; ok && v != nil {
		updates["bonus_est_tax_rate"] = normalizeBonusTaxRate(v, 0.30)
	}
	if v, ok := updates["bonus_contrib_401k_pct"]; ok && v != nil {
		updates["bonus_contrib_401k_pct"] = math.Max(0, math.Min(99.99, toFloat(v)))
	}

	ctx := r.Context()
	existing, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.income_sources WHERE id = $1`, sourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Income source not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load income source: "+err.Error())
		return
	}

	merged := make(map[string]any, len(existing)+len(updates))
	for k, v := range existing {
		merged[k] = v
	}
	for k, v := range updates {
		merged[k] = v
	}

	effBonusCadence := strings.ToLower(strings.TrimSpace(toString(merged["bonus_cadence"])))
	if effBonusCadence == "" {
		effBonusCadence = "none"
	}
	if effBonusCadence != "none" {
		est := computeSourceBonusEstimate(merged, 0)
		updates["annual_bonus"] = toFloat(est["annual_gross_est"])
	} else if _, hasBC := updates["bonus_cadence"]; hasBC {
		if _, hasAB := updates["annual_bonus"]; !hasAB {
			updates["annual_bonus"] = 0.0
		}
	}

	keys := make([]string, 0, len(updates))
	for col := range updates {
		if sourceUpdateCols[col] {
			keys = append(keys, col)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		writeErr(w, http.StatusBadRequest, "No valid fields to update")
		return
	}

	clauses := make([]string, 0, len(keys)+1)
	vals := make([]any, 0, len(keys)+1)
	for _, col := range keys {
		val := updates[col]
		if s, ok := val.(string); ok {
			val = strings.TrimSpace(s)
		}
		if col == "default_breakdown" {
			vals = append(vals, marshalJSONString(val, "{}"))
			clauses = append(clauses, fmt.Sprintf("%s = $%d::jsonb", col, len(vals)))
		} else {
			vals = append(vals, val)
			clauses = append(clauses, fmt.Sprintf("%s = $%d", col, len(vals)))
		}
	}
	clauses = append(clauses, "updated_at = NOW()")
	vals = append(vals, sourceID)

	sql := fmt.Sprintf("UPDATE fin.income_sources SET %s WHERE id = $%d RETURNING *", strings.Join(clauses, ", "), len(vals))
	row, err := queryRowMap(ctx, d.db, sql, vals...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to update income source: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"income_source": enrichIncomeSource(row, 0)})
}

func (d *Domain) handleDeleteIncomeSource(w http.ResponseWriter, r *http.Request) {
	sourceID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid income source id")
		return
	}
	var deletedID int64
	err = d.db.QueryRow(r.Context(), `
		UPDATE fin.income_sources SET is_active = FALSE, updated_at = NOW()
		WHERE id = $1 RETURNING id
	`, sourceID).Scan(&deletedID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Income source not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to delete income source: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": deletedID})
}

type paystubLineIn struct {
	Section       string   `json:"section"`
	Label         string   `json:"label"`
	CurrentAmount float64  `json:"current_amount"`
	YTDAmount     *float64 `json:"ytd_amount"`
}

func (d *Domain) handleCreatePaystub(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IncomeSourceID       *int64          `json:"income_source_id"`
		EarnerName           string          `json:"earner_name"`
		EmployerName         string          `json:"employer_name"`
		PayDate              string          `json:"pay_date"`
		PeriodStart          *string         `json:"period_start"`
		PeriodEnd            *string         `json:"period_end"`
		GrossPay             float64         `json:"gross_pay"`
		PretaxDeductions     float64         `json:"pretax_deductions"`
		FederalTaxWithheld   float64         `json:"federal_tax_withheld"`
		StateTaxWithheld     float64         `json:"state_tax_withheld"`
		LocalTaxWithheld     float64         `json:"local_tax_withheld"`
		StateCode            string          `json:"state_code"`
		SocialSecurityTax    float64         `json:"social_security_tax"`
		MedicareTax          float64         `json:"medicare_tax"`
		PosttaxDeductions    float64         `json:"posttax_deductions"`
		NetPay               float64         `json:"net_pay"`
		Trad401k             float64         `json:"trad_401k"`
		Roth401k             float64         `json:"roth_401k"`
		Employer401kMatch    float64         `json:"employer_401k_match"`
		HSAEmployee          float64         `json:"hsa_employee"`
		HSAEmployer          float64         `json:"hsa_employer"`
		FSADependentCare     float64         `json:"fsa_dependent_care"`
		HealthInsurance      float64         `json:"health_insurance"`
		BonusPay             float64         `json:"bonus_pay"`
		YTDGross             *float64        `json:"ytd_gross"`
		YTDFederalTax        *float64        `json:"ytd_federal_tax"`
		YTDStateTax          *float64        `json:"ytd_state_tax"`
		MatchedTransactionID *int64          `json:"matched_transaction_id"`
		IsEstimated          bool            `json:"is_estimated"`
		Source               string          `json:"source"`
		RawExtraction        map[string]any  `json:"raw_extraction"`
		Notes                string          `json:"notes"`
		Lines                []paystubLineIn `json:"lines"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	earnerClean := strings.TrimSpace(body.EarnerName)
	if earnerClean == "" || len(earnerClean) > 120 {
		writeErr(w, http.StatusBadRequest, "earner_name is required")
		return
	}
	if strings.TrimSpace(body.PayDate) == "" {
		writeErr(w, http.StatusBadRequest, "pay_date is required (YYYY-MM-DD)")
		return
	}
	payDate, err := time.Parse("2006-01-02", strings.TrimSpace(body.PayDate)[:min(10, len(strings.TrimSpace(body.PayDate)))])
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid pay_date format; expected YYYY-MM-DD")
		return
	}

	source := strings.TrimSpace(body.Source)
	if source == "" {
		source = "manual"
	}
	if !validPaystubSources[source] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid paystub source %q", source))
		return
	}
	for i := range body.Lines {
		if body.Lines[i].Section == "" {
			body.Lines[i].Section = "earning"
		}
		if !validPaystubLineSections[body.Lines[i].Section] {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid paystub line section %q", body.Lines[i].Section))
			return
		}
		if strings.TrimSpace(body.Lines[i].Label) == "" {
			writeErr(w, http.StatusBadRequest, "Paystub line label is required")
			return
		}
	}

	employerClean := strings.TrimSpace(body.EmployerName)
	stateCode := strings.ToUpper(strings.TrimSpace(body.StateCode))
	if stateCode == "" {
		stateCode = "ID"
	}
	if len(stateCode) > 8 {
		stateCode = stateCode[:8]
	}

	isBonus := body.BonusPay > 0 && body.BonusPay >= (body.GrossPay*0.5)
	incomeSourceID := body.IncomeSourceID
	autoCreatedSource := false

	ctx := r.Context()
	matchedTxID := body.MatchedTransactionID
	if matchedTxID == nil && body.NetPay > 0 {
		matchedTxID, _ = findMatchingCheckingTx(ctx, d.db, payDate, body.NetPay, nil)
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to start transaction")
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if incomeSourceID == nil {
		var matchedID int64
		var matchedEmp string
		err = tx.QueryRow(ctx, `
			SELECT id, COALESCE(employer_name, '')
			FROM fin.income_sources
			WHERE is_active = TRUE
			  AND LOWER(TRIM(earner_name)) = LOWER(TRIM($1))
			  AND (
				  LOWER(TRIM(employer_name)) = LOWER(TRIM($2))
				  OR TRIM(employer_name) = ''
			  )
			ORDER BY
				CASE WHEN LOWER(TRIM(employer_name)) = LOWER(TRIM($2)) THEN 0 ELSE 1 END,
				id ASC
			LIMIT 1
		`, earnerClean, employerClean).Scan(&matchedID, &matchedEmp)

		if err == nil {
			incomeSourceID = &matchedID
			if employerClean != "" && strings.TrimSpace(matchedEmp) == "" {
				if _, uerr := tx.Exec(ctx, `
					UPDATE fin.income_sources SET employer_name = $1, updated_at = NOW() WHERE id = $2
				`, employerClean, matchedID); uerr != nil {
					writeErr(w, http.StatusInternalServerError, "Failed to update income source employer: "+uerr.Error())
					return
				}
			}
		} else if errors.Is(err, pgx.ErrNoRows) {
			srcLabel := sourceDisplayLabel(earnerClean, employerClean)
			initNet := 0.0
			if body.BonusPay == 0 {
				initNet = body.NetPay
			}
			initRet := 0.0
			initMatch := 0.0
			if !isBonus {
				initRet = round2(body.Trad401k + body.Roth401k)
				initMatch = body.Employer401kMatch
			}
			var createdID int64
			err = tx.QueryRow(ctx, `
				INSERT INTO fin.income_sources (
					earner_name, source_name, employer_name, pay_cadence,
					net_per_paycheck, retirement_contrib_per_paycheck,
					employer_match_per_paycheck, is_active, notes
				)
				VALUES ($1, $2, $3, 'semi_monthly', $4, $5, $6, TRUE, 'Auto-created from paystub')
				RETURNING id
			`, earnerClean, srcLabel, employerClean, initNet, initRet, initMatch).Scan(&createdID)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "Failed to auto-create income source: "+err.Error())
				return
			}
			incomeSourceID = &createdID
			autoCreatedSource = true
		} else {
			writeErr(w, http.StatusInternalServerError, "Failed to lookup income source: "+err.Error())
			return
		}
	}

	var stubID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO fin.paystubs (
			income_source_id, earner_name, employer_name, pay_date, period_start, period_end,
			gross_pay, pretax_deductions, federal_tax_withheld, state_tax_withheld,
			local_tax_withheld, state_code,
			social_security_tax, medicare_tax, posttax_deductions, net_pay,
			trad_401k, roth_401k, employer_401k_match, hsa_employee, hsa_employer,
			fsa_dependent_care, health_insurance, bonus_pay,
			ytd_gross, ytd_federal_tax, ytd_state_tax,
			matched_transaction_id, is_estimated, source, raw_extraction, notes
		)
		VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12,
			$13, $14, $15, $16,
			$17, $18, $19, $20, $21,
			$22, $23, $24,
			$25, $26, $27,
			$28, $29, $30, $31::jsonb, $32
		)
		RETURNING id
	`,
		incomeSourceID, earnerClean, employerClean, payDate, parseDatePtr(body.PeriodStart), parseDatePtr(body.PeriodEnd),
		body.GrossPay, body.PretaxDeductions, body.FederalTaxWithheld, body.StateTaxWithheld,
		body.LocalTaxWithheld, stateCode,
		body.SocialSecurityTax, body.MedicareTax, body.PosttaxDeductions, body.NetPay,
		body.Trad401k, body.Roth401k, body.Employer401kMatch, body.HSAEmployee, body.HSAEmployer,
		body.FSADependentCare, body.HealthInsurance, body.BonusPay,
		body.YTDGross, body.YTDFederalTax, body.YTDStateTax,
		matchedTxID, body.IsEstimated, source, marshalJSONString(body.RawExtraction, "{}"), strings.TrimSpace(body.Notes),
	).Scan(&stubID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to create paystub: "+err.Error())
		return
	}

	for _, line := range body.Lines {
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.paystub_lines (paystub_id, section, label, current_amount, ytd_amount)
			VALUES ($1, $2, $3, $4, $5)
		`, stubID, line.Section, strings.TrimSpace(line.Label), line.CurrentAmount, line.YTDAmount); err != nil {
			writeErr(w, http.StatusInternalServerError, "Failed to insert paystub line: "+err.Error())
			return
		}
	}

	if incomeSourceID != nil && !isBonus {
		breakdownSnapshot := map[string]any{
			"gross_pay":            body.GrossPay,
			"pretax_deductions":    body.PretaxDeductions,
			"federal_tax_withheld": body.FederalTaxWithheld,
			"state_tax_withheld":   body.StateTaxWithheld,
			"local_tax_withheld":   body.LocalTaxWithheld,
			"state_code":           stateCode,
			"social_security_tax":  body.SocialSecurityTax,
			"medicare_tax":         body.MedicareTax,
			"posttax_deductions":   body.PosttaxDeductions,
			"net_pay":              body.NetPay,
			"trad_401k":            body.Trad401k,
			"roth_401k":            body.Roth401k,
			"employer_401k_match":  body.Employer401kMatch,
			"hsa_employee":         body.HSAEmployee,
			"hsa_employer":         body.HSAEmployer,
			"fsa_dependent_care":   body.FSADependentCare,
			"health_insurance":     body.HealthInsurance,
		}
		retContrib := body.Trad401k + body.Roth401k
		if _, err := tx.Exec(ctx, `
			UPDATE fin.income_sources
			SET
				net_per_paycheck = CASE WHEN $1 > 0 THEN $1 ELSE net_per_paycheck END,
				retirement_contrib_per_paycheck = CASE WHEN $2 > 0 THEN $2 ELSE retirement_contrib_per_paycheck END,
				employer_match_per_paycheck = CASE WHEN $3 > 0 THEN $3 ELSE employer_match_per_paycheck END,
				default_breakdown = $4::jsonb,
				updated_at = NOW()
			WHERE id = $5
		`, body.NetPay, retContrib, body.Employer401kMatch, marshalJSONString(breakdownSnapshot, "{}"), *incomeSourceID); err != nil {
			writeErr(w, http.StatusInternalServerError, "Failed to sync income source template: "+err.Error())
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to commit paystub: "+err.Error())
		return
	}

	fullStub, err := fetchSinglePaystub(ctx, d.db, stubID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to reload paystub: "+err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"paystub":             formatPaystubRow(fullStub),
		"auto_created_source": autoCreatedSource,
	})
}

func (d *Domain) handleUpdatePaystub(w http.ResponseWriter, r *http.Request) {
	stubID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid paystub id")
		return
	}
	var updates map[string]any
	if err := decodeJSON(r, &updates); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	rawLines, hasLines := updates["lines"]
	delete(updates, "lines")

	if len(updates) == 0 && !hasLines {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	if v, ok := updates["source"]; ok {
		src := strings.TrimSpace(toString(v))
		if !validPaystubSources[src] {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid paystub source %q", src))
			return
		}
		updates["source"] = src
	}

	var parsedLines []paystubLineIn
	if hasLines && rawLines != nil {
		for _, m := range asMapSlice(rawLines) {
			sec := strings.TrimSpace(toString(m["section"]))
			if sec == "" {
				sec = "earning"
			}
			if !validPaystubLineSections[sec] {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid paystub line section %q", sec))
				return
			}
			lbl := strings.TrimSpace(toString(m["label"]))
			if lbl == "" {
				writeErr(w, http.StatusBadRequest, "Paystub line label is required")
				return
			}
			var ytdPtr *float64
			if m["ytd_amount"] != nil {
				v := toFloat(m["ytd_amount"])
				ytdPtr = &v
			}
			parsedLines = append(parsedLines, paystubLineIn{
				Section:       sec,
				Label:         lbl,
				CurrentAmount: toFloat(m["current_amount"]),
				YTDAmount:     ytdPtr,
			})
		}
	}

	ctx := r.Context()
	existing, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.paystubs WHERE id = $1`, stubID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Paystub not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load paystub: "+err.Error())
		return
	}

	// Auto-match if pay_date or net_pay changed and stub isn't matched yet.
	_, hasMatchedInUpd := updates["matched_transaction_id"]
	_, hasNetInUpd := updates["net_pay"]
	_, hasDateInUpd := updates["pay_date"]
	if !hasMatchedInUpd && existing["matched_transaction_id"] == nil && (hasNetInUpd || hasDateInUpd) {
		effDateStr := toString(existing["pay_date"])
		if hasDateInUpd && updates["pay_date"] != nil {
			effDateStr = toString(updates["pay_date"])
		}
		effNet := toFloat(existing["net_pay"])
		if hasNetInUpd {
			effNet = toFloat(updates["net_pay"])
		}
		if effNet > 0 && len(effDateStr) >= 10 {
			if dt, perr := time.Parse("2006-01-02", effDateStr[:10]); perr == nil {
				if autoTx, merr := findMatchingCheckingTx(ctx, d.db, dt, effNet, &stubID); merr == nil && autoTx != nil {
					updates["matched_transaction_id"] = *autoTx
				}
			}
		}
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to start transaction")
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if len(updates) > 0 {
		keys := make([]string, 0, len(updates))
		for col := range updates {
			if paystubUpdateCols[col] {
				keys = append(keys, col)
			}
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			clauses := make([]string, 0, len(keys))
			vals := make([]any, 0, len(keys)+1)
			for _, col := range keys {
				val := updates[col]
				switch col {
				case "state_code":
					sc := strings.ToUpper(strings.TrimSpace(toString(val)))
					if sc == "" {
						sc = "ID"
					}
					vals = append(vals, sc)
					clauses = append(clauses, fmt.Sprintf("%s = $%d", col, len(vals)))
				case "raw_extraction":
					vals = append(vals, marshalJSONString(val, "{}"))
					clauses = append(clauses, fmt.Sprintf("%s = $%d::jsonb", col, len(vals)))
				case "pay_date", "period_start", "period_end":
					if val == nil || strings.TrimSpace(toString(val)) == "" {
						vals = append(vals, nil)
					} else {
						s := strings.TrimSpace(toString(val))
						dt, perr := time.Parse("2006-01-02", s[:min(10, len(s))])
						if perr != nil {
							writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid %s format; expected YYYY-MM-DD", col))
							return
						}
						vals = append(vals, dt)
					}
					clauses = append(clauses, fmt.Sprintf("%s = $%d", col, len(vals)))
				default:
					if s, ok := val.(string); ok {
						val = strings.TrimSpace(s)
					}
					vals = append(vals, val)
					clauses = append(clauses, fmt.Sprintf("%s = $%d", col, len(vals)))
				}
			}
			vals = append(vals, stubID)
			sql := fmt.Sprintf("UPDATE fin.paystubs SET %s WHERE id = $%d", strings.Join(clauses, ", "), len(vals))
			if _, err := tx.Exec(ctx, sql, vals...); err != nil {
				writeErr(w, http.StatusInternalServerError, "Failed to update paystub: "+err.Error())
				return
			}
		}
	}

	if hasLines {
		if _, err := tx.Exec(ctx, `DELETE FROM fin.paystub_lines WHERE paystub_id = $1`, stubID); err != nil {
			writeErr(w, http.StatusInternalServerError, "Failed to clear paystub lines: "+err.Error())
			return
		}
		for _, line := range parsedLines {
			if _, err := tx.Exec(ctx, `
				INSERT INTO fin.paystub_lines (paystub_id, section, label, current_amount, ytd_amount)
				VALUES ($1, $2, $3, $4, $5)
			`, stubID, line.Section, line.Label, line.CurrentAmount, line.YTDAmount); err != nil {
				writeErr(w, http.StatusInternalServerError, "Failed to insert paystub line: "+err.Error())
				return
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to commit paystub update: "+err.Error())
		return
	}

	fullStub, err := fetchSinglePaystub(ctx, d.db, stubID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to reload paystub: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"paystub": formatPaystubRow(fullStub)})
}

func (d *Domain) handleDeletePaystub(w http.ResponseWriter, r *http.Request) {
	stubID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid paystub id")
		return
	}
	var deletedID int64
	err = d.db.QueryRow(r.Context(), `DELETE FROM fin.paystubs WHERE id = $1 RETURNING id`, stubID).Scan(&deletedID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Paystub not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to delete paystub: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": deletedID})
}

// ---------------------------------------------------------------------------
// Tax Estimator HTTP Handlers
// ---------------------------------------------------------------------------

func (d *Domain) handleGetTaxEstimate(w http.ResponseWriter, r *http.Request) {
	targetYear, err := parseTargetYearQuery(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	bundle, err := computeTaxEstimate(r.Context(), d.db, targetYear)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to compute tax estimate: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, bundle)
}

func (d *Domain) handleUpsertTaxProfile(w http.ResponseWriter, r *http.Request) {
	yr64, err := pathInt64(r, "year")
	if err != nil || yr64 < 2020 || yr64 > 2035 {
		writeErr(w, http.StatusBadRequest, "tax_year must be between 2020 and 2035")
		return
	}
	year := int(yr64)

	var body struct {
		FilingStatus   string           `json:"filing_status"`
		Dependents     []map[string]any `json:"dependents"`
		StateResidency []map[string]any `json:"state_residency"`
		Overrides      map[string]any   `json:"overrides"`
		Notes          *string          `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	filingStatus := strings.ToLower(strings.TrimSpace(body.FilingStatus))
	if filingStatus == "" {
		filingStatus = "mfj"
	}
	if !validFilingStatuses[filingStatus] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid filing_status %q", body.FilingStatus))
		return
	}

	if body.StateResidency != nil {
		for _, entry := range body.StateResidency {
			st := strings.ToUpper(strings.TrimSpace(toString(entry["state"])))
			if st == "" || len(st) > 8 {
				writeErr(w, http.StatusBadRequest, "Each state_residency entry must include a valid state code")
				return
			}
			share := 1.0
			if entry["income_share"] != nil && entry["income_share"] != "" {
				share = toFloat(entry["income_share"])
			}
			if share < 0 || share > 1.0 {
				writeErr(w, http.StatusBadRequest, "income_share must be between 0 and 1")
				return
			}
		}
	}

	ctx := r.Context()
	existing, err := ensureTaxProfile(ctx, d.db, year)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load tax profile: "+err.Error())
		return
	}

	var newDeps any = existing["dependents"]
	if body.Dependents != nil {
		newDeps = body.Dependents
	}
	var newRes any = existing["state_residency"]
	if body.StateResidency != nil {
		newRes = body.StateResidency
	}
	var newOverrides any = existing["overrides"]
	if body.Overrides != nil {
		newOverrides = body.Overrides
	}
	newNotes := toString(existing["notes"])
	if body.Notes != nil {
		newNotes = strings.TrimSpace(*body.Notes)
	}

	row, err := queryRowMap(ctx, d.db, `
		UPDATE fin.tax_year_profiles
		SET
			filing_status = $1,
			dependents = $2::jsonb,
			state_residency = $3::jsonb,
			overrides = $4::jsonb,
			notes = $5,
			updated_at = NOW()
		WHERE tax_year = $6
		RETURNING *
	`,
		filingStatus,
		marshalJSONString(newDeps, "[]"),
		marshalJSONString(newRes, "[]"),
		marshalJSONString(newOverrides, "{}"),
		newNotes,
		year,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to update tax profile: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": row})
}

func (d *Domain) handleCreateTaxDocument(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TaxYear         int            `json:"tax_year"`
		FormType        string         `json:"form_type"`
		IssuerName      string         `json:"issuer_name"`
		RecipientName   string         `json:"recipient_name"`
		StateCode       string         `json:"state_code"`
		ExtractedFields map[string]any `json:"extracted_fields"`
		Source          string         `json:"source"`
		Notes           string         `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if body.TaxYear < 2020 || body.TaxYear > 2035 {
		writeErr(w, http.StatusBadRequest, "tax_year must be between 2020 and 2035")
		return
	}
	formType := strings.TrimSpace(body.FormType)
	if !validTaxFormTypes[formType] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid form_type %q", formType))
		return
	}
	src := strings.TrimSpace(body.Source)
	if src == "" {
		src = "manual"
	}

	row, err := queryRowMap(r.Context(), d.db, `
		INSERT INTO fin.tax_documents (
			tax_year, form_type, issuer_name, recipient_name,
			state_code, extracted_fields, source, notes
		)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8)
		RETURNING *
	`,
		body.TaxYear,
		formType,
		strings.TrimSpace(body.IssuerName),
		strings.TrimSpace(body.RecipientName),
		strings.ToUpper(strings.TrimSpace(body.StateCode)),
		marshalJSONString(body.ExtractedFields, "{}"),
		src,
		strings.TrimSpace(body.Notes),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to create tax document: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"document": row})
}

func (d *Domain) handleDeleteTaxDocument(w http.ResponseWriter, r *http.Request) {
	docID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid tax document id")
		return
	}
	var deletedID int64
	err = d.db.QueryRow(r.Context(), `DELETE FROM fin.tax_documents WHERE id = $1 RETURNING id`, docID).Scan(&deletedID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Tax document not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to delete tax document: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": deletedID})
}

func (d *Domain) handleCreateTaxAdjustment(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TaxYear                 int      `json:"tax_year"`
		Title                   string   `json:"title"`
		Description             string   `json:"description"`
		AdjustmentType          string   `json:"adjustment_type"`
		Amount                  float64  `json:"amount"`
		StateCode               string   `json:"state_code"`
		EstimatedFederalSavings *float64 `json:"estimated_federal_savings"`
		EstimatedStateSavings   *float64 `json:"estimated_state_savings"`
		IsApplied               bool     `json:"is_applied"`
		Source                  string   `json:"source"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if body.TaxYear < 2020 || body.TaxYear > 2035 {
		writeErr(w, http.StatusBadRequest, "tax_year must be between 2020 and 2035")
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" || len(title) > 180 {
		writeErr(w, http.StatusBadRequest, "title is required (1-180 chars)")
		return
	}
	if !validTaxAdjustmentTypes[body.AdjustmentType] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid adjustment_type %q", body.AdjustmentType))
		return
	}
	src := strings.TrimSpace(body.Source)
	if src == "" {
		src = "manual"
	}
	if !validTaxAdjustmentSources[src] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid source %q", src))
		return
	}

	stateCode := strings.ToUpper(strings.TrimSpace(body.StateCode))
	var estFed, estState float64
	ctx := r.Context()

	if body.EstimatedFederalSavings == nil || body.EstimatedStateSavings == nil {
		_, rawCtx, err := buildTaxEstimateBundle(ctx, d.db, body.TaxYear, nil, nil, nil)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Failed to compute marginal tax savings: "+err.Error())
			return
		}
		calcFed, calcState := estimateSingleAdjustmentSavings(
			body.TaxYear,
			rawCtx.profile,
			rawCtx.incomeInputs,
			rawCtx.deductionInputs,
			rawCtx.documents,
			map[string]any{
				"adjustment_type": body.AdjustmentType,
				"amount":          body.Amount,
				"state_code":      stateCode,
			},
			rawCtx.adjustments,
		)
		estFed = calcFed
		estState = calcState
	}
	if body.EstimatedFederalSavings != nil {
		estFed = *body.EstimatedFederalSavings
	}
	if body.EstimatedStateSavings != nil {
		estState = *body.EstimatedStateSavings
	}

	row, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.tax_adjustments (
			tax_year, title, description, adjustment_type, amount, state_code,
			estimated_federal_savings, estimated_state_savings, is_applied, source
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING *
	`,
		body.TaxYear,
		title,
		strings.TrimSpace(body.Description),
		body.AdjustmentType,
		body.Amount,
		stateCode,
		estFed,
		estState,
		body.IsApplied,
		src,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to create tax adjustment: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"adjustment": row})
}

func (d *Domain) handleUpdateTaxAdjustment(w http.ResponseWriter, r *http.Request) {
	adjID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid tax adjustment id")
		return
	}
	var updates map[string]any
	if err := decodeJSON(r, &updates); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if len(updates) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	if v, ok := updates["adjustment_type"]; ok {
		at := strings.TrimSpace(toString(v))
		if !validTaxAdjustmentTypes[at] {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid adjustment_type %q", at))
			return
		}
		updates["adjustment_type"] = at
	}

	ctx := r.Context()
	existing, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.tax_adjustments WHERE id = $1`, adjID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Tax adjustment not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load tax adjustment: "+err.Error())
		return
	}

	// Recompute estimated savings if amount/type/state changed and caller did not pass explicit savings.
	_, hasAmt := updates["amount"]
	_, hasType := updates["adjustment_type"]
	_, hasState := updates["state_code"]
	_, hasEstFed := updates["estimated_federal_savings"]
	_, hasEstState := updates["estimated_state_savings"]
	if (hasAmt || hasType || hasState) && !hasEstFed && !hasEstState {
		targetYear := int(toInt64(existing["tax_year"]))
		_, rawCtx, err := buildTaxEstimateBundle(ctx, d.db, targetYear, nil, nil, nil)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Failed to recompute tax savings: "+err.Error())
			return
		}
		otherAdjs := make([]map[string]any, 0, len(rawCtx.adjustments))
		for _, a := range rawCtx.adjustments {
			if toInt64(a["id"]) != adjID {
				otherAdjs = append(otherAdjs, a)
			}
		}
		adjType := toString(existing["adjustment_type"])
		if hasType {
			adjType = toString(updates["adjustment_type"])
		}
		amt := toFloat(existing["amount"])
		if hasAmt {
			amt = toFloat(updates["amount"])
		}
		stCode := toString(existing["state_code"])
		if hasState {
			stCode = toString(updates["state_code"])
		}
		calcFed, calcState := estimateSingleAdjustmentSavings(
			targetYear,
			rawCtx.profile,
			rawCtx.incomeInputs,
			rawCtx.deductionInputs,
			rawCtx.documents,
			map[string]any{
				"adjustment_type": adjType,
				"amount":          amt,
				"state_code":      strings.ToUpper(strings.TrimSpace(stCode)),
			},
			otherAdjs,
		)
		updates["estimated_federal_savings"] = calcFed
		updates["estimated_state_savings"] = calcState
	}

	keys := make([]string, 0, len(updates))
	for col := range updates {
		if adjustmentUpdateCols[col] {
			keys = append(keys, col)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		writeErr(w, http.StatusBadRequest, "No valid fields to update")
		return
	}

	clauses := make([]string, 0, len(keys)+1)
	vals := make([]any, 0, len(keys)+1)
	for _, col := range keys {
		val := updates[col]
		if col == "state_code" {
			val = strings.ToUpper(strings.TrimSpace(toString(val)))
		} else if s, ok := val.(string); ok {
			val = strings.TrimSpace(s)
		}
		vals = append(vals, val)
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, len(vals)))
	}
	clauses = append(clauses, "updated_at = NOW()")
	vals = append(vals, adjID)

	sql := fmt.Sprintf("UPDATE fin.tax_adjustments SET %s WHERE id = $%d RETURNING *", strings.Join(clauses, ", "), len(vals))
	row, err := queryRowMap(ctx, d.db, sql, vals...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to update tax adjustment: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"adjustment": row})
}

func (d *Domain) handleDeleteTaxAdjustment(w http.ResponseWriter, r *http.Request) {
	adjID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid tax adjustment id")
		return
	}
	var deletedID int64
	err = d.db.QueryRow(r.Context(), `DELETE FROM fin.tax_adjustments WHERE id = $1 RETURNING id`, adjID).Scan(&deletedID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Tax adjustment not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to delete tax adjustment: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": deletedID})
}

// handleTriggerTaxAIAudit audits paystubs, ledger deductions, debts, and tax profile via Gemini
// to suggest 2-5 non-duplicate tax adjustments (matching budget/services/ai_worker.py run_tax_strategy_audit).
func (d *Domain) handleTriggerTaxAIAudit(w http.ResponseWriter, r *http.Request) {
	targetYear, err := parseTargetYearQuery(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()

	yearStart := fmt.Sprintf("%d-01-01", targetYear)
	yearEnd := fmt.Sprintf("%d-01-01", targetYear+1)

	profile, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.tax_year_profiles WHERE tax_year = $1`, targetYear)
	if errors.Is(err, pgx.ErrNoRows) {
		profile = map[string]any{
			"tax_year":        targetYear,
			"filing_status":   "mfj",
			"dependents":      []any{},
			"state_residency": []map[string]any{{"state": "ID", "income_share": 1.0}},
		}
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load tax profile: "+err.Error())
		return
	}

	paystubSummary, err := queryRowsMaps(ctx, d.db, `
		SELECT earner_name, state_code, COUNT(*) AS stub_count,
			   SUM(gross_pay) AS gross_pay,
			   SUM(federal_tax_withheld) AS federal_tax_withheld,
			   SUM(state_tax_withheld) AS state_tax_withheld,
			   SUM(trad_401k) AS trad_401k,
			   SUM(roth_401k) AS roth_401k,
			   SUM(hsa_employee) AS hsa_employee,
			   SUM(hsa_employer) AS hsa_employer,
			   SUM(fsa_dependent_care) AS fsa_dependent_care,
			   SUM(health_insurance) AS health_insurance,
			   SUM(bonus_pay) AS bonus_pay
		FROM fin.paystubs
		WHERE pay_date >= $1::date AND pay_date < $2::date
		GROUP BY earner_name, state_code
	`, yearStart, yearEnd)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to summarize paystubs: "+err.Error())
		return
	}

	taxDocs, err := queryRowsMaps(ctx, d.db, `
		SELECT form_type, issuer_name, recipient_name, state_code, extracted_fields
		FROM fin.tax_documents
		WHERE tax_year = $1
		ORDER BY id ASC
	`, targetYear)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load tax documents: "+err.Error())
		return
	}

	potentialDeductions, err := queryRowsMaps(ctx, d.db, `
		SELECT t.posted_date, t.amount, t.merchant_name, t.description,
			   COALESCE(c.name, '') AS category_name
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND t.is_transfer = FALSE
		  AND t.amount < 0
		  AND t.posted_date >= $1::date AND t.posted_date < $2::date
		  AND (
			  LOWER(t.merchant_name || ' ' || t.description || ' ' || COALESCE(c.name, '')) ~
			  '(babysit|childcare|daycare|preschool|nanny|charit|donat|church|tith|529|idaho ideal|property tax|county treas|medical|dental|vision|hospital|clinic|pharmacy|hsa|student loan|mortgage)'
		  )
		ORDER BY ABS(t.amount) DESC
		LIMIT 80
	`, yearStart, yearEnd)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to scan ledger deductions: "+err.Error())
		return
	}

	debts, err := queryRowsMaps(ctx, d.db, `
		SELECT a.name, a.account_type, a.current_balance, d.apr, d.scheduled_payment,
			   d.tax_interest_category
		FROM fin.debt_profiles d
		JOIN fin.accounts a ON a.id = d.account_id
		WHERE a.is_active = TRUE
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load debt profiles: "+err.Error())
		return
	}

	existingAdjs, err := queryRowsMaps(ctx, d.db, `SELECT id, title, adjustment_type FROM fin.tax_adjustments WHERE tax_year = $1`, targetYear)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to load existing adjustments: "+err.Error())
		return
	}

	existingTitles := make(map[string]bool, len(existingAdjs))
	sortedTitles := make([]string, 0, len(existingAdjs))
	for _, r := range existingAdjs {
		t := strings.ToLower(strings.TrimSpace(toString(r["title"])))
		if t != "" && !existingTitles[t] {
			existingTitles[t] = true
			sortedTitles = append(sortedTitles, t)
		}
	}
	sort.Strings(sortedTitles)

	snapshotJSON := marshalJSONString(map[string]any{
		"tax_year":                    targetYear,
		"profile":                     profile,
		"paystub_summary":             paystubSummary,
		"tax_documents":               taxDocs,
		"ledger_potential_deductions": potentialDeductions,
		"debts":                       debts,
		"existing_adjustment_titles":  sortedTitles,
	}, "{}")

	systemPrompt := "You are a CPA tax strategist specializing in US federal 1040 and Idaho/Utah state taxes."
	userPrompt := fmt.Sprintf(
		"Perform a practical US federal + state tax strategy audit for tax year %d. "+
			"Identify 2 to 5 concrete, non-duplicate tax strategies (e.g., maxing traditional 401(k), "+
			"HSA contribution room, state 529 deduction, Form 2441 dependent care credit/FSA, charitable giving, "+
			"mortgage/student loan interest, or W-4 withholding adjustment). "+
			"Do NOT repeat anything in existing_adjustment_titles.\n\n"+
			"Household Tax Snapshot:\n%s\n\n"+
			"Return JSON:\n"+
			`{"summary": "2-sentence overview", "strategies": [`+
			`{"title": "string", "description": "actionable explanation", `+
			`"adjustment_type": "pretax_401k|hsa_contrib|state_529|dependent_care_2441|charitable|mortgage_interest|student_loan_interest|other_deduction|other_credit|w4_extra_withholding", `+
			`"amount": 0.0, "state_code": "ID or UT or empty", `+
			`"estimated_federal_savings": 0.0, "estimated_state_savings": 0.0}]}`,
		targetYear,
		snapshotJSON,
	)

	parsed, _, err := d.callGeminiJSON(ctx, systemPrompt, userPrompt, "", nil, false)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "AI tax audit failed: "+err.Error())
		return
	}

	strategies := asMapSlice(parsed["strategies"])
	overview := strings.TrimSpace(toString(parsed["summary"]))

	created := make([]map[string]any, 0, 5)
	skipped := 0
	for i, item := range strategies {
		if i >= 5 {
			break
		}
		title := strings.TrimSpace(toString(item["title"]))
		if len(title) > 180 {
			title = title[:180]
		}
		if title == "" {
			continue
		}
		normTitle := strings.ToLower(title)
		if existingTitles[normTitle] {
			skipped++
			continue
		}
		existingTitles[normTitle] = true

		adjType := strings.ToLower(strings.TrimSpace(toString(item["adjustment_type"])))
		if !validTaxAdjustmentTypes[adjType] {
			adjType = "other_deduction"
		}
		stCode := strings.ToUpper(strings.TrimSpace(toString(item["state_code"])))
		if len(stCode) > 10 {
			stCode = stCode[:10]
		}

		row, ierr := queryRowMap(ctx, d.db, `
			INSERT INTO fin.tax_adjustments (
				tax_year, title, description, adjustment_type, amount,
				state_code, estimated_federal_savings, estimated_state_savings,
				is_applied, source
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, FALSE, 'ai')
			RETURNING *
		`,
			targetYear,
			title,
			strings.TrimSpace(toString(item["description"])),
			adjType,
			round2(toFloat(item["amount"])),
			stCode,
			round2(toFloat(item["estimated_federal_savings"])),
			round2(toFloat(item["estimated_state_savings"])),
		)
		if ierr != nil {
			writeErr(w, http.StatusInternalServerError, "Failed to save AI tax strategy: "+ierr.Error())
			return
		}
		created = append(created, row)
	}

	if len(created) > 0 {
		totalSav := 0.0
		adjIDs := make([]int64, 0, len(created))
		for _, c := range created {
			totalSav += toFloat(c["estimated_federal_savings"]) + toFloat(c["estimated_state_savings"])
			adjIDs = append(adjIDs, toInt64(c["id"]))
		}
		bodyText := overview
		if bodyText == "" {
			bodyText = "New AI tax adjustment suggestions are ready to toggle in the Taxes tab."
		}
		var monthlySav any
		if totalSav > 0 {
			monthlySav = round2(totalSav / 12.0)
		}
		metaJSON := marshalJSONString(map[string]any{"tax_year": targetYear, "adjustment_ids": adjIDs}, "{}")
		_, _ = d.db.Exec(ctx, `
			INSERT INTO ops.ai_insights (
				kind, severity, title, body, estimated_monthly_savings, source, metadata
			)
			VALUES ('tax_strategy', 'tip', $1, $2, $3, 'gemini_api', $4::jsonb)
		`,
			fmt.Sprintf("%d Tax Strategy Audit: %d new ideas (~$%.0f est. savings)", targetYear, len(created), totalSav),
			bodyText,
			monthlySav,
			metaJSON,
		)
	}

	adjustments, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.tax_adjustments
		WHERE tax_year = $1
		ORDER BY is_applied DESC, (estimated_federal_savings + estimated_state_savings) DESC, id DESC
	`, targetYear)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to reload adjustments: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"year": targetYear,
		"audit": map[string]any{
			"ok":                 true,
			"tax_year":           targetYear,
			"summary":            overview,
			"created":            created,
			"skipped_duplicates": skipped,
		},
		"adjustments": adjustments,
	})
}

func (d *Domain) handleExportTaxEstimateCSV(w http.ResponseWriter, r *http.Request) {
	targetYear, err := parseTargetYearQuery(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	bundle, err := computeTaxEstimate(r.Context(), d.db, targetYear)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to compute tax estimate: "+err.Error())
		return
	}

	est, _ := bundle["estimate"].(map[string]any)
	fed, _ := est["federal"].(map[string]any)
	ib, _ := fed["itemized_breakdown"].(map[string]any)
	ab, _ := fed["adjustments_breakdown"].(map[string]any)
	w4, _ := est["w4_tuner"].(map[string]any)
	strat, _ := est["strategy_impact"].(map[string]any)
	combined, _ := est["combined"].(map[string]any)

	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)

	_ = cw.Write([]string{"Section", "Line", "Description", "Amount", "Notes"})
	_ = cw.Write([]string{"Profile", "Year", "Tax Year", fmt.Sprintf("%d", targetYear), fmt.Sprintf("Rules Year: %d", toInt64(est["rules_year"]))})
	_ = cw.Write([]string{"Profile", "Filing Status", "Filing Status", strings.ToUpper(toString(est["filing_status"])), ""})
	_ = cw.Write([]string{
		"Profile",
		"Dependents",
		"Total Dependents",
		fmt.Sprintf("%d", toInt64(est["total_dependents"])),
		fmt.Sprintf("Under 17: %d, Under 13: %d, Other: %d",
			toInt64(est["qualifying_children_under_17"]),
			toInt64(est["qualifying_children_under_13"]),
			toInt64(est["other_dependents"]),
		),
	})

	dedWinner := toString(fed["deduction_winner"])
	if len(dedWinner) > 0 {
		dedWinner = strings.ToUpper(dedWinner[:1]) + dedWinner[1:]
	}
	fedRefundLabel := "Amount Owed"
	if toFloat(fed["federal_refund_or_owed"]) >= 0 {
		fedRefundLabel = "Refund"
	}

	type csvRow struct {
		line string
		desc string
		amt  float64
		note string
	}
	fedRows := []csvRow{
		{"1a", "Wages, salaries, tips (W-2 Box 1)", toFloat(fed["line_1a_wages"]), ""},
		{"2b", "Taxable interest", toFloat(fed["line_2b_taxable_interest"]), ""},
		{"3a", "Qualified dividends", toFloat(fed["line_3a_qualified_dividends"]), "Subset of Line 3b"},
		{"3b", "Ordinary dividends", toFloat(fed["line_3b_ordinary_dividends"]), ""},
		{"7", "Capital gain or (loss)", toFloat(fed["line_7_cap_gains"]), ""},
		{"8", "Other income", toFloat(fed["line_8_other_income"]), ""},
		{"9", "Total income", toFloat(fed["line_9_total_income"]), ""},
		{"10", "Adjustments to income (Schedule 1)", toFloat(fed["line_10_adjustments"]),
			fmt.Sprintf("HSA: %.2f, Student Loan Int: %.2f, Other: %.2f",
				toFloat(ab["hsa_deduction"]), toFloat(ab["student_loan_interest"]), toFloat(ab["other_above_the_line"]))},
		{"11", "Adjusted Gross Income (AGI)", toFloat(fed["line_11_agi"]), ""},
		{"12-Std", "Standard deduction", toFloat(fed["standard_deduction"]), ""},
		{"12-Item", "Itemized deduction (Schedule A)", toFloat(fed["itemized_deduction"]),
			fmt.Sprintf("Mortgage: %.2f, SALT: %.2f (raw %.2f, cap %.2f), Charitable: %.2f, Medical: %.2f",
				toFloat(ib["mortgage_interest"]), toFloat(ib["salt_capped"]), toFloat(ib["salt_raw"]),
				toFloat(ib["salt_cap"]), toFloat(ib["charitable"]), toFloat(ib["medical_deductible"]))},
		{"12", fmt.Sprintf("Deduction claimed (%s)", dedWinner), toFloat(fed["line_12_deduction"]), ""},
		{"15", "Taxable income", toFloat(fed["line_15_taxable_income"]), ""},
		{"16", "Regular + LTCG tax", toFloat(fed["line_16_tax"]),
			fmt.Sprintf("Ordinary: %.2f, LTCG: %.2f, Marginal: %.1f%%",
				toFloat(fed["ordinary_tax"]), toFloat(fed["ltcg_tax"]), toFloat(fed["marginal_rate"])*100.0)},
		{"19", "Child Tax Credit & Other Dependent Credit", toFloat(fed["child_tax_credit"]), ""},
		{"20-2441", "Child & Dependent Care Credit (Form 2441)", toFloat(fed["dependent_care_credit_2441"]), ""},
		{"20-Other", "Other federal credits", toFloat(fed["other_credits"]), ""},
		{"24", "Total federal tax", toFloat(fed["line_24_total_tax"]),
			fmt.Sprintf("Effective rate: %.2f%%", toFloat(fed["effective_rate"])*100.0)},
		{"25", "Federal income tax withheld", toFloat(fed["line_25_withheld"]), ""},
		{"34/37", "Federal refund (+) or amount owed (-)", toFloat(fed["federal_refund_or_owed"]), fedRefundLabel},
	}
	for _, fr := range fedRows {
		_ = cw.Write([]string{"Federal Form 1040", fr.line, fr.desc, fmt.Sprintf("%.2f", fr.amt), fr.note})
	}

	// W-4 Tuner
	_ = cw.Write([]string{"W-4 Tuner", "Status", toString(w4["status"]), fmt.Sprintf("%.2f", toFloat(w4["federal_gap"])), toString(w4["guidance"])})
	_ = cw.Write([]string{"W-4 Tuner", "Step 4(c)", "Recommended Extra Withholding / Paycheck",
		fmt.Sprintf("%.2f", toFloat(w4["recommended_step4c_extra_per_paycheck"])),
		fmt.Sprintf("Remaining pay periods: %d", toInt64(w4["remaining_pay_periods"]))})
	_ = cw.Write([]string{"W-4 Tuner", "Step 3", "Recommended Annual Credit Adjustment",
		fmt.Sprintf("%.2f", toFloat(w4["recommended_step3_credit_adjustment"])), ""})

	// State Worksheets
	for _, st := range asMapSlice(est["states"]) {
		section := fmt.Sprintf("State %s (%s)", toString(st["state"]), toString(st["form_name"]))
		residencyKind := "Full-Year"
		if toBool(st["is_part_year"]) {
			residencyKind = "Part-Year"
		}
		_ = cw.Write([]string{section, "Residency", fmt.Sprintf("%s to %s", toString(st["start_date"]), toString(st["end_date"])),
			fmt.Sprintf("%.1f%%", toFloat(st["income_share"])*100.0), residencyKind})
		_ = cw.Write([]string{section, "AGI", "Allocated State AGI", fmt.Sprintf("%.2f", toFloat(st["allocated_agi"])),
			fmt.Sprintf("Gross Federal AGI: %.2f", toFloat(st["gross_agi"]))})
		_ = cw.Write([]string{section, "Deductions", "State Deductions (Std/Itemized + 529 + Other)",
			fmt.Sprintf("%.2f", toFloat(st["total_state_deductions"])),
			fmt.Sprintf("529 Deduction: %.2f (Contrib: %.2f)", toFloat(st["state_529_deduction"]), toFloat(st["state_529_contribution"]))})
		_ = cw.Write([]string{section, "Taxable", "State Taxable Income", fmt.Sprintf("%.2f", toFloat(st["taxable_income"])),
			fmt.Sprintf("Flat Rate: %.2f%%", toFloat(st["flat_rate"])*100.0)})
		_ = cw.Write([]string{section, "Gross Tax", "State Gross Tax", fmt.Sprintf("%.2f", toFloat(st["gross_tax"])), ""})

		cbMap := asFloatMap(st["credits_breakdown"])
		cbKeys := make([]string, 0, len(cbMap))
		for k := range cbMap {
			cbKeys = append(cbKeys, k)
		}
		sort.Strings(cbKeys)
		crParts := make([]string, 0, len(cbKeys))
		for _, k := range cbKeys {
			crParts = append(crParts, fmt.Sprintf("%s: %.2f", k, cbMap[k]))
		}
		_ = cw.Write([]string{section, "Credits", "State Tax Credits", fmt.Sprintf("%.2f", toFloat(st["total_credits"])), strings.Join(crParts, ", ")})
		_ = cw.Write([]string{section, "Net Tax", "State Net Tax", fmt.Sprintf("%.2f", toFloat(st["net_tax"])),
			fmt.Sprintf("Effective rate: %.2f%%", toFloat(st["effective_rate"])*100.0)})
		_ = cw.Write([]string{section, "Withheld", "State Tax Withheld", fmt.Sprintf("%.2f", toFloat(st["state_withheld"])), ""})
		stRefundLabel := "Amount Owed"
		if toFloat(st["state_refund_or_owed"]) >= 0 {
			stRefundLabel = "Refund"
		}
		_ = cw.Write([]string{section, "Refund/Owed", "State Refund (+) or Owed (-)", fmt.Sprintf("%.2f", toFloat(st["state_refund_or_owed"])), stRefundLabel})
	}

	// Combined & Strategy Impact
	_ = cw.Write([]string{"Combined", "Total Tax", "Combined Federal + State Tax", fmt.Sprintf("%.2f", toFloat(combined["total_tax"])),
		fmt.Sprintf("Effective rate: %.2f%%", toFloat(combined["combined_effective_rate"])*100.0)})
	_ = cw.Write([]string{"Combined", "Withheld", "Combined Federal + State Withheld", fmt.Sprintf("%.2f", toFloat(combined["total_withheld"])), ""})
	_ = cw.Write([]string{"Combined", "Net Result", "Combined Refund (+) or Owed (-)", fmt.Sprintf("%.2f", toFloat(combined["combined_refund_or_owed"])), ""})
	_ = cw.Write([]string{"Strategy Impact", "Savings",
		fmt.Sprintf("Total Tax Savings (%d applied)", toInt64(strat["applied_count"])),
		fmt.Sprintf("%.2f", toFloat(strat["total_savings"])),
		fmt.Sprintf("Federal: %.2f, State: %.2f", toFloat(strat["federal_savings"]), toFloat(strat["state_savings"]))})

	// Adjustments
	for _, adj := range asMapSlice(bundle["adjustments"]) {
		stLabel := toString(adj["state_code"])
		if stLabel == "" {
			stLabel = "FED"
		}
		_ = cw.Write([]string{
			"Tax Adjustment",
			toString(adj["adjustment_type"]),
			toString(adj["title"]),
			fmt.Sprintf("%.2f", toFloat(adj["amount"])),
			fmt.Sprintf("Applied: %v, State: %s, Est Savings: Fed %.2f / State %.2f",
				toBool(adj["is_applied"]), stLabel,
				toFloat(adj["estimated_federal_savings"]), toFloat(adj["estimated_state_savings"])),
		})
	}

	// Supporting Tax Documents
	for _, doc := range asMapSlice(bundle["documents"]) {
		recip := toString(doc["recipient_name"])
		if recip == "" {
			recip = "Household"
		}
		stLabel := toString(doc["state_code"])
		if stLabel == "" {
			stLabel = "FED"
		}
		fieldsMap, _ := doc["extracted_fields"].(map[string]any)
		fKeys := make([]string, 0, len(fieldsMap))
		for k := range fieldsMap {
			fKeys = append(fKeys, k)
		}
		sort.Strings(fKeys)
		fParts := make([]string, 0, len(fKeys))
		for _, k := range fKeys {
			fParts = append(fParts, fmt.Sprintf("%s=%v", k, fieldsMap[k]))
		}
		_ = cw.Write([]string{
			"Tax Document",
			toString(doc["form_type"]),
			strings.TrimSpace(fmt.Sprintf("%s (%s)", toString(doc["issuer_name"]), recip)),
			stLabel,
			strings.Join(fParts, ", "),
		})
	}

	cw.Flush()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tax-estimate-%d.csv"`, targetYear))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}
