package domain

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jaymart1983/homelab-ops/platform/pkg/ai"
)

var (
	validLoanTypes = map[string]bool{
		"mortgage":    true,
		"auto":        true,
		"personal":    true,
		"student":     true,
		"heloc":       true,
		"credit_card": true,
		"other":       true,
	}
	validAssetLinkRelationships = map[string]bool{
		"mortgage":      true,
		"auto_loan":     true,
		"heloc":         true,
		"personal_loan": true,
		"loan":          true,
		"other":         true,
	}
	validFinancialAccountTypes = map[string]bool{
		"checking":    true,
		"savings":     true,
		"credit_card": true,
		"investment":  true,
		"retirement":  true,
		"mortgage":    true,
		"loan":        true,
		"cash":        true,
		"other":       true,
	}
	allowedAccountAIMimes = map[string]string{
		"image/png":       "image/png",
		"image/jpeg":      "image/jpeg",
		"image/jpg":       "image/jpeg",
		"image/webp":      "image/webp",
		"application/pdf": "application/pdf",
	}
	nonAlnumCodeRE = regexp.MustCompile(`[^A-Z0-9]+`)
)

// registerAccountLoanAIRoutes mounts dedicated /accounts enhancements:
// manual balance snapshots, generalized loan P&I amortization, physical asset <-> loan linking,
// and multi-document AI account builder/updater endpoints.
func (d *Domain) registerAccountLoanAIRoutes(mux *http.ServeMux) {
	mux.Handle("POST /api/accounts/{id}/balance", d.authWrap(d.handleRecordAccountBalance))
	mux.Handle("GET /api/accounts/{id}/amortization", d.authWrap(d.handleGetAccountAmortization))
	mux.Handle("PUT /api/accounts/{id}/link-asset", d.authWrap(d.handleLinkAccountToAsset))

	mux.Handle("POST /api/wealth/assets/{asset_id}/links", d.authWrap(d.handleAddAssetAccountLink))
	mux.Handle("DELETE /api/wealth/assets/{asset_id}/links/{loan_id}", d.authWrap(d.handleDeleteAssetAccountLink))

	mux.Handle("POST /api/accounts/ai-parse", d.authWrap(d.handleAccountsAIParse))
	mux.Handle("POST /api/accounts/ai-apply", d.authWrap(d.handleAccountsAIApply))
}

// ============================================================================
// 1. Generalized Loan Principal & Interest Estimation & Amortization Engine
// ============================================================================

// LoanPIInput captures all generalized loan terms across auto, personal, mortgage, student, and HELOC loans.
type LoanPIInput struct {
	CurrentBalance        float64
	APRPct                float64 // accepts either percentage (6.25) or decimal (0.0625)
	MonthlyPayment        float64 // total scheduled payment (including escrow/PMI when present)
	EscrowMonthly         float64
	PMIMonthly            float64
	ExtraPrincipalMonthly float64
	OriginalPrincipal     float64
	TermMonths            int
	OriginationDate       *time.Time
	NextDueDate           *time.Time
	EstimatePIEnabled     bool
	AsOfDate              time.Time
}

// LoanScheduleRow represents one projected monthly payment in the amortization breakdown.
type LoanScheduleRow struct {
	MonthIndex      int     `json:"month_index"`
	PaymentDate     string  `json:"payment_date"`
	StartingBalance float64 `json:"starting_balance"`
	Payment         float64 `json:"payment"`
	Principal       float64 `json:"principal"`
	Interest        float64 `json:"interest"`
	Escrow          float64 `json:"escrow"`
	EndingBalance   float64 `json:"ending_balance"`
}

// LoanPIEstimate holds the projected next-payment split, payoff horizon, and 12-month schedule.
type LoanPIEstimate struct {
	Enabled                bool              `json:"estimate_pi_enabled"`
	HasSufficientTerms     bool              `json:"has_sufficient_terms"`
	NegativeAmortization   bool              `json:"negative_amortization"`
	CurrentBalance         float64           `json:"current_balance"`
	APRPct                 float64           `json:"apr_pct"`
	MonthlyPayment         float64           `json:"monthly_payment"`
	EscrowMonthly          float64           `json:"escrow_monthly"`
	ExtraPrincipalMonthly  float64           `json:"extra_principal_monthly"`
	NextPaymentDate        string            `json:"next_payment_date"`
	NextPaymentPrincipal   float64           `json:"next_payment_principal"`
	NextPaymentInterest    float64           `json:"next_payment_interest"`
	NextPaymentEscrow      float64           `json:"next_payment_escrow"`
	NextPaymentTotal       float64           `json:"next_payment_total"`
	RemainingMonths        int               `json:"remaining_months"`
	EstimatedPayoffDate    string            `json:"estimated_payoff_date"`
	TotalRemainingInterest float64           `json:"total_remaining_interest"`
	TotalRemainingPayments float64           `json:"total_remaining_payments"`
	Schedule12M            []LoanScheduleRow `json:"schedule_12m"`
}

// normalizeAPRPct converts either decimal (0.0625) or percentage (6.25) into percentage (6.25).
func normalizeAPRPct(raw float64) float64 {
	if raw <= 0 || math.IsNaN(raw) || math.IsInf(raw, 0) {
		return 0
	}
	if raw > 0 && raw < 1.0 {
		return round4(raw * 100.0)
	}
	return round4(raw)
}

// EstimateLoanPI computes deterministic principal/interest splits, payoff date, remaining months,
// remaining interest, and next-12-months schedule for any amortized loan (auto, personal, mortgage, student, HELOC).
func EstimateLoanPI(in LoanPIInput) LoanPIEstimate {
	bal := round2(math.Abs(in.CurrentBalance))
	aprPct := normalizeAPRPct(in.APRPct)
	monthlyRate := (aprPct / 100.0) / 12.0
	escrow := round2(math.Max(0, in.EscrowMonthly) + math.Max(0, in.PMIMonthly))
	extra := round2(math.Max(0, in.ExtraPrincipalMonthly))
	payment := round2(math.Max(0, in.MonthlyPayment))

	asOf := in.AsOfDate
	if asOf.IsZero() {
		asOf = alTodayUTC()
	}
	firstPayDate := wrAddMonths(asOf, 1)
	if in.NextDueDate != nil && !in.NextDueDate.IsZero() {
		firstPayDate = *in.NextDueDate
	}

	// Derive scheduled P&I payment automatically if omitted but original principal & term exist.
	if payment <= 0 && in.TermMonths > 0 {
		basePrincipal := in.OriginalPrincipal
		if basePrincipal <= 0 {
			basePrincipal = bal
		}
		if basePrincipal > 0 {
			var pi float64
			if monthlyRate == 0 {
				pi = basePrincipal / float64(in.TermMonths)
			} else {
				factor := math.Pow(1.0+monthlyRate, float64(in.TermMonths))
				pi = basePrincipal * (monthlyRate * factor) / (factor - 1.0)
			}
			payment = round2(pi + escrow)
		}
	}

	out := LoanPIEstimate{
		Enabled:               in.EstimatePIEnabled,
		CurrentBalance:        bal,
		APRPct:                round2(aprPct),
		MonthlyPayment:        payment,
		EscrowMonthly:         escrow,
		ExtraPrincipalMonthly: extra,
		NextPaymentDate:       firstPayDate.Format("2006-01-02"),
		NextPaymentEscrow:     escrow,
		Schedule12M:           []LoanScheduleRow{},
	}

	if bal <= 0.005 {
		out.HasSufficientTerms = true
		out.EstimatedPayoffDate = asOf.Format("2006-01-02")
		return out
	}

	nextInt := round2(bal * monthlyRate)
	out.NextPaymentInterest = nextInt

	if payment <= 0 && extra <= 0 {
		out.HasSufficientTerms = false
		return out
	}

	out.HasSufficientTerms = true
	piBudget := math.Max(0, payment-escrow)
	if piBudget+extra <= nextInt+0.005 && monthlyRate > 0 {
		out.NegativeAmortization = true
		out.NextPaymentPrincipal = 0
		out.NextPaymentTotal = round2(payment + extra)
		return out
	}

	remBal := bal
	totalInt := 0.0
	totalPaid := 0.0
	months := 0
	const maxMonths = 600

	for remBal > 0.005 && months < maxMonths {
		months++
		payDate := wrAddMonths(firstPayDate, months-1)
		startBal := remBal
		interest := round2(startBal * monthlyRate)
		availForPrincipal := round2(math.Max(0, piBudget-interest) + extra)
		if availForPrincipal <= 0 && monthlyRate == 0 && piBudget+extra > 0 {
			availForPrincipal = round2(piBudget + extra)
		}
		if availForPrincipal <= 0 {
			out.NegativeAmortization = true
			break
		}
		principal := availForPrincipal
		if principal > startBal {
			principal = startBal
		}
		principal = round2(principal)
		endBal := round2(math.Max(0, startBal-principal))
		actualPayment := round2(principal + interest + escrow)

		totalInt = round2(totalInt + interest)
		totalPaid = round2(totalPaid + actualPayment)

		if months == 1 {
			out.NextPaymentPrincipal = principal
			out.NextPaymentInterest = interest
			out.NextPaymentEscrow = escrow
			out.NextPaymentTotal = actualPayment
		}
		if months <= 12 {
			out.Schedule12M = append(out.Schedule12M, LoanScheduleRow{
				MonthIndex:      months,
				PaymentDate:     payDate.Format("2006-01-02"),
				StartingBalance: startBal,
				Payment:         actualPayment,
				Principal:       principal,
				Interest:        interest,
				Escrow:          escrow,
				EndingBalance:   endBal,
			})
		}
		remBal = endBal
	}

	out.RemainingMonths = months
	out.TotalRemainingInterest = round2(totalInt)
	out.TotalRemainingPayments = round2(totalPaid)
	if months > 0 && !out.NegativeAmortization {
		out.EstimatedPayoffDate = wrAddMonths(firstPayDate, months-1).Format("2006-01-02")
	}
	return out
}

func buildLoanEstimateFromRows(acct map[string]any, prof map[string]any) *LoanPIEstimate {
	if acct == nil {
		return nil
	}
	acctType := toString(acct["account_type"])
	isLiability := !toBool(acct["is_asset"]) || alLiabilityAccountTypes[acctType]
	if !isLiability {
		return nil
	}

	bal := math.Abs(toFloat(acct["current_balance"]))
	apr := toFloat(acct["interest_rate"])
	in := LoanPIInput{
		CurrentBalance: bal,
		APRPct:         apr,
		AsOfDate:       alTodayUTC(),
	}
	if prof != nil {
		if prof["apr"] != nil && toFloat(prof["apr"]) > 0 {
			in.APRPct = toFloat(prof["apr"])
		}
		in.MonthlyPayment = toFloat(prof["scheduled_payment"])
		in.EscrowMonthly = toFloat(prof["escrow_monthly"])
		in.PMIMonthly = toFloat(prof["pmi_monthly"])
		in.ExtraPrincipalMonthly = toFloat(prof["extra_principal_monthly"])
		in.OriginalPrincipal = toFloat(prof["original_principal"])
		in.TermMonths = int(toInt64(prof["term_months"]))
		in.EstimatePIEnabled = toBool(prof["estimate_pi_enabled"])
		if raw := strings.TrimSpace(toString(prof["origination_date"])); len(raw) >= 10 {
			if t, err := time.Parse("2006-01-02", raw[:10]); err == nil {
				in.OriginationDate = &t
			}
		}
		if raw := strings.TrimSpace(toString(prof["next_due_date"])); len(raw) >= 10 {
			if t, err := time.Parse("2006-01-02", raw[:10]); err == nil {
				in.NextDueDate = &t
			}
		}
	}

	est := EstimateLoanPI(in)
	return &est
}

// ============================================================================
// 2. Account Enrichment, Module Badges & Physical Asset Linking Helpers
// ============================================================================

func isPhysicalAssetType(acctType string) bool {
	return acctType == "real_estate" || acctType == "vehicle"
}

func defaultRelationshipForLoan(acctType, loanType string) string {
	lt := strings.ToLower(strings.TrimSpace(loanType))
	at := strings.ToLower(strings.TrimSpace(acctType))
	switch {
	case at == "mortgage" || lt == "mortgage":
		return "mortgage"
	case lt == "auto":
		return "auto_loan"
	case lt == "heloc":
		return "heloc"
	case lt == "personal":
		return "personal_loan"
	default:
		return "loan"
	}
}

func moduleBadgesForAccount(acctType string, isAsset bool) []string {
	switch acctType {
	case "checking":
		return []string{"Ledger", "Income", "Debts & Assets"}
	case "savings", "cash":
		return []string{"Ledger", "Debts & Assets"}
	case "credit_card":
		return []string{"Ledger", "Debts & Assets"}
	case "mortgage", "loan":
		return []string{"Ledger", "Debts & Assets"}
	case "investment":
		return []string{"Debts & Assets", "Retirement & Goals"}
	case "retirement":
		return []string{"Income", "Debts & Assets", "Retirement & Goals"}
	default:
		if isAsset {
			return []string{"Ledger", "Debts & Assets"}
		}
		return []string{"Debts & Assets"}
	}
}

// enrichFinancialAccounts attaches debt_profile, loan_estimate, linked_asset (with equity),
// is_synced, balance_abs, and module_badges to each financial account row.
func (d *Domain) enrichFinancialAccounts(ctx context.Context, accounts []map[string]any) (map[string]any, []map[string]any, error) {
	debtProfiles, err := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.debt_profiles`)
	if err != nil {
		return nil, nil, err
	}
	profByAcct := make(map[int64]map[string]any, len(debtProfiles))
	for _, p := range debtProfiles {
		profByAcct[toInt64(p["account_id"])] = p
	}

	// Physical assets for picker & equity lookup
	physAssets, err := queryRowsMaps(ctx, d.db, `
		SELECT a.id, a.code, a.name, a.account_type, a.current_balance,
		       COALESCE(ap.asset_class, a.account_type) AS asset_class
		FROM fin.accounts a
		LEFT JOIN fin.asset_profiles ap ON ap.account_id = a.id
		WHERE a.is_active = TRUE
		  AND (a.account_type IN ('real_estate', 'vehicle') OR ap.account_id IS NOT NULL)
		ORDER BY a.account_type, a.name
	`)
	if err != nil {
		return nil, nil, err
	}
	physByID := make(map[int64]map[string]any, len(physAssets))
	for _, pa := range physAssets {
		physByID[toInt64(pa["id"])] = pa
	}

	// Links from fin.asset_account_links (plus fallback to fin.accounts.linked_asset_id)
	linkRows, err := queryRowsMaps(ctx, d.db, `
		SELECT l.asset_account_id, l.loan_account_id, l.relationship, l.notes,
		       ABS(la.current_balance) AS loan_balance_abs
		FROM fin.asset_account_links l
		JOIN fin.accounts la ON la.id = l.loan_account_id
		WHERE la.is_active = TRUE
	`)
	if err != nil {
		return nil, nil, err
	}

	assetDebtTotals := make(map[int64]float64)
	loanToLink := make(map[int64]map[string]any)
	for _, lr := range linkRows {
		assetID := toInt64(lr["asset_account_id"])
		loanID := toInt64(lr["loan_account_id"])
		assetDebtTotals[assetID] = round2(assetDebtTotals[assetID] + toFloat(lr["loan_balance_abs"]))
		if _, exists := loanToLink[loanID]; !exists {
			loanToLink[loanID] = lr
		}
	}

	// Compute summary totals across active accounts
	cashTotal := 0.0
	ccTotal := 0.0
	loansTotal := 0.0
	investTotal := 0.0
	syncedCount := 0
	manualCount := 0
	estMonthlyPrincipal := 0.0
	estMonthlyInterest := 0.0
	estMonthlyEscrow := 0.0

	for _, a := range accounts {
		aid := toInt64(a["id"])
		atype := toString(a["account_type"])
		isAsset := toBool(a["is_asset"])
		bal := round2(toFloat(a["current_balance"]))
		balAbs := round2(math.Abs(bal))
		provider := toString(a["institution_provider"])
		isSynced := strings.TrimSpace(toString(a["external_id"])) != "" || provider == "simplefin"

		a["balance_abs"] = balAbs
		a["is_synced"] = isSynced
		a["module_badges"] = moduleBadgesForAccount(atype, isAsset)

		if isSynced {
			syncedCount++
		} else {
			manualCount++
		}

		prof := profByAcct[aid]
		if prof != nil {
			a["debt_profile"] = prof
		} else {
			a["debt_profile"] = nil
		}

		if est := buildLoanEstimateFromRows(a, prof); est != nil {
			a["loan_estimate"] = est
			if est.Enabled && est.HasSufficientTerms {
				estMonthlyPrincipal = round2(estMonthlyPrincipal + est.NextPaymentPrincipal)
				estMonthlyInterest = round2(estMonthlyInterest + est.NextPaymentInterest)
				estMonthlyEscrow = round2(estMonthlyEscrow + est.NextPaymentEscrow)
			}
		} else {
			a["loan_estimate"] = nil
		}

		// Linked physical asset lookup
		var linkedAssetID int64
		rel := "loan"
		if lr, ok := loanToLink[aid]; ok {
			linkedAssetID = toInt64(lr["asset_account_id"])
			rel = toString(lr["relationship"])
		} else if a["linked_asset_id"] != nil {
			linkedAssetID = toInt64(a["linked_asset_id"])
		}
		if linkedAssetID > 0 {
			if pa, ok := physByID[linkedAssetID]; ok {
				assetVal := round2(toFloat(pa["current_balance"]))
				linkedDebt := assetDebtTotals[linkedAssetID]
				if linkedDebt <= 0 {
					linkedDebt = balAbs
				}
				a["linked_asset_id"] = linkedAssetID
				a["linked_asset"] = map[string]any{
					"id":                linkedAssetID,
					"code":              pa["code"],
					"name":              pa["name"],
					"account_type":      pa["account_type"],
					"asset_class":       pa["asset_class"],
					"current_balance":   assetVal,
					"linked_debt_total": round2(linkedDebt),
					"net_equity":        round2(assetVal - linkedDebt),
					"relationship":      rel,
				}
			} else {
				a["linked_asset"] = nil
			}
		} else {
			a["linked_asset"] = nil
		}

		if toBool(a["is_active"]) {
			switch atype {
			case "checking", "savings", "cash":
				cashTotal = round2(cashTotal + bal)
			case "credit_card":
				ccTotal = round2(ccTotal + balAbs)
			case "mortgage", "loan":
				loansTotal = round2(loansTotal + balAbs)
			case "investment", "retirement":
				investTotal = round2(investTotal + bal)
			default:
				if isAsset {
					cashTotal = round2(cashTotal + bal)
				} else {
					loansTotal = round2(loansTotal + balAbs)
				}
			}
		}
	}

	summary := map[string]any{
		"cash_total":                round2(cashTotal),
		"credit_cards_total":        round2(ccTotal),
		"loans_total":               round2(loansTotal),
		"investments_total":         round2(investTotal),
		"total_financial_assets":    round2(cashTotal + investTotal),
		"total_financial_debt":      round2(ccTotal + loansTotal),
		"net_financial_position":    round2((cashTotal + investTotal) - (ccTotal + loansTotal)),
		"synced_count":              syncedCount,
		"manual_count":              manualCount,
		"monthly_pi_principal_est":  round2(estMonthlyPrincipal),
		"monthly_pi_interest_est":   round2(estMonthlyInterest),
		"monthly_escrow_est":        round2(estMonthlyEscrow),
	}

	return summary, physAssets, nil
}

// enrichPhysicalAssetsWithLinks attaches linked_loans, linked_debt_total, and net_equity to each physical asset.
func (d *Domain) enrichPhysicalAssetsWithLinks(ctx context.Context, assetAccounts []map[string]any) ([]map[string]any, error) {
	linkRows, err := queryRowsMaps(ctx, d.db, `
		SELECT l.id AS link_id, l.asset_account_id, l.loan_account_id, l.relationship, l.notes AS link_notes,
		       la.code, la.name, la.account_type, la.current_balance, la.interest_rate, la.last_four,
		       COALESCE(i.name, 'Manual') AS institution_name,
		       dp.apr AS profile_apr, dp.scheduled_payment, dp.escrow_monthly, dp.estimate_pi_enabled, dp.loan_type
		FROM fin.asset_account_links l
		JOIN fin.accounts la ON la.id = l.loan_account_id
		LEFT JOIN fin.institutions i ON i.id = la.institution_id
		LEFT JOIN fin.debt_profiles dp ON dp.account_id = la.id
		WHERE la.is_active = TRUE
		ORDER BY ABS(la.current_balance) DESC, la.name ASC
	`)
	if err != nil {
		return nil, err
	}

	// Also include any direct fin.accounts.linked_asset_id links not already present in asset_account_links.
	directRows, err := queryRowsMaps(ctx, d.db, `
		SELECT la.linked_asset_id AS asset_account_id, la.id AS loan_account_id,
		       la.code, la.name, la.account_type, la.current_balance, la.interest_rate, la.last_four,
		       COALESCE(i.name, 'Manual') AS institution_name,
		       dp.apr AS profile_apr, dp.scheduled_payment, dp.escrow_monthly, dp.estimate_pi_enabled, dp.loan_type
		FROM fin.accounts la
		LEFT JOIN fin.institutions i ON i.id = la.institution_id
		LEFT JOIN fin.debt_profiles dp ON dp.account_id = la.id
		WHERE la.is_active = TRUE AND la.linked_asset_id IS NOT NULL
	`)
	if err != nil {
		return nil, err
	}

	seenPair := make(map[string]bool)
	byAsset := make(map[int64][]map[string]any)
	appendLoan := func(row map[string]any) {
		assetID := toInt64(row["asset_account_id"])
		loanID := toInt64(row["loan_account_id"])
		key := fmt.Sprintf("%d:%d", assetID, loanID)
		if seenPair[key] {
			return
		}
		seenPair[key] = true
		balAbs := round2(math.Abs(toFloat(row["current_balance"])))
		apr := toFloat(row["profile_apr"])
		if apr <= 0 {
			apr = toFloat(row["interest_rate"])
		}
		rel := toString(row["relationship"])
		if rel == "" {
			rel = defaultRelationshipForLoan(toString(row["account_type"]), toString(row["loan_type"]))
		}
		byAsset[assetID] = append(byAsset[assetID], map[string]any{
			"id":                  loanID,
			"loan_account_id":     loanID,
			"code":                row["code"],
			"name":                row["name"],
			"account_type":        row["account_type"],
			"institution_name":    row["institution_name"],
			"last_four":           row["last_four"],
			"current_balance":     round2(toFloat(row["current_balance"])),
			"balance_abs":         balAbs,
			"apr_pct":             round2(normalizeAPRPct(apr)),
			"monthly_payment":     round2(toFloat(row["scheduled_payment"])),
			"escrow_monthly":      round2(toFloat(row["escrow_monthly"])),
			"estimate_pi_enabled": toBool(row["estimate_pi_enabled"]),
			"relationship":        rel,
		})
	}
	for _, r := range linkRows {
		appendLoan(r)
	}
	for _, r := range directRows {
		appendLoan(r)
	}

	for _, acct := range assetAccounts {
		aid := toInt64(acct["id"])
		loans := byAsset[aid]
		if loans == nil {
			loans = []map[string]any{}
		}
		debtTotal := 0.0
		for _, ln := range loans {
			debtTotal = round2(debtTotal + toFloat(ln["balance_abs"]))
		}
		assetVal := round2(toFloat(acct["current_balance"]))
		acct["linked_loans"] = loans
		acct["linked_debt_total"] = debtTotal
		acct["net_equity"] = round2(assetVal - debtTotal)
	}

	availableLoans, err := queryRowsMaps(ctx, d.db, `
		SELECT a.id, a.code, a.name, a.account_type, a.current_balance, a.linked_asset_id, a.last_four,
		       COALESCE(i.name, 'Manual') AS institution_name
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = TRUE AND (a.is_asset = FALSE OR a.account_type IN ('mortgage', 'loan', 'credit_card'))
		ORDER BY a.account_type, a.name
	`)
	if err != nil {
		return nil, err
	}
	for _, ln := range availableLoans {
		ln["balance_abs"] = round2(math.Abs(toFloat(ln["current_balance"])))
	}
	return availableLoans, nil
}

// syncAccountAssetLinkTx synchronizes fin.accounts.linked_asset_id and fin.asset_account_links atomically.
func syncAccountAssetLinkTx(ctx context.Context, tx pgx.Tx, loanAccountID int64, assetAccountID *int64, relationship string, notes string) error {
	if assetAccountID == nil || *assetAccountID <= 0 {
		if _, err := tx.Exec(ctx, `UPDATE fin.accounts SET linked_asset_id = NULL, updated_at = NOW() WHERE id = $1`, loanAccountID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM fin.asset_account_links WHERE loan_account_id = $1`, loanAccountID); err != nil {
			return err
		}
		return nil
	}

	targetID := *assetAccountID
	if targetID == loanAccountID {
		return errors.New("cannot link an account to itself")
	}

	var targetType string
	var hasAssetProfile bool
	err := tx.QueryRow(ctx, `
		SELECT a.account_type, EXISTS(SELECT 1 FROM fin.asset_profiles ap WHERE ap.account_id = a.id)
		FROM fin.accounts a WHERE a.id = $1
	`, targetID).Scan(&targetType, &hasAssetProfile)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("linked physical asset not found")
		}
		return err
	}
	if !isPhysicalAssetType(targetType) && !hasAssetProfile {
		return errors.New("linked_asset_id must reference a physical asset (real estate, vehicle, or RV/trailer)")
	}

	rel := strings.TrimSpace(relationship)
	if !validAssetLinkRelationships[rel] {
		var loanType, acctType string
		_ = tx.QueryRow(ctx, `
			SELECT a.account_type, COALESCE(dp.loan_type, '')
			FROM fin.accounts a
			LEFT JOIN fin.debt_profiles dp ON dp.account_id = a.id
			WHERE a.id = $1
		`, loanAccountID).Scan(&acctType, &loanType)
		rel = defaultRelationshipForLoan(acctType, loanType)
	}

	if _, err := tx.Exec(ctx, `UPDATE fin.accounts SET linked_asset_id = $1, updated_at = NOW() WHERE id = $2`, targetID, loanAccountID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM fin.asset_account_links WHERE loan_account_id = $1 AND asset_account_id <> $2`, loanAccountID, targetID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO fin.asset_account_links (asset_account_id, loan_account_id, relationship, notes)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (asset_account_id, loan_account_id) DO UPDATE SET
			relationship = EXCLUDED.relationship,
			notes = CASE WHEN EXCLUDED.notes <> '' THEN EXCLUDED.notes ELSE fin.asset_account_links.notes END,
			updated_at = NOW()
	`, targetID, loanAccountID, rel, strings.TrimSpace(notes))
	return err
}

// ============================================================================
// 3. Dedicated Manual Balance Update, Amortization & Asset Link HTTP Handlers
// ============================================================================

func (d *Domain) handleRecordAccountBalance(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account id")
		return
	}
	var body struct {
		CurrentBalance *float64 `json:"current_balance"`
		Balance        *float64 `json:"balance"`
		AsOfDate       string   `json:"as_of_date"`
		Notes          string   `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	valPtr := body.CurrentBalance
	if valPtr == nil {
		valPtr = body.Balance
	}
	if valPtr == nil {
		writeErr(w, http.StatusBadRequest, "current_balance is required")
		return
	}

	snapDate := alTodayUTC()
	if strings.TrimSpace(body.AsOfDate) != "" {
		snapDate = parseDateOrToday(body.AsOfDate)
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	acct, err := alTxQueryRowMap(ctx, tx, `SELECT * FROM fin.accounts WHERE id = $1`, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	newBal := round2(*valPtr)
	if !toBool(acct["is_asset"]) && newBal > 0 && toFloat(acct["current_balance"]) < 0 {
		newBal = -newBal
	}

	updated, err := alTxQueryRowMap(ctx, tx, `
		UPDATE fin.accounts
		SET current_balance = $1,
		    notes = CASE WHEN $2 <> '' THEN $2 ELSE notes END,
		    updated_at = NOW()
		WHERE id = $3
		RETURNING *
	`, newBal, strings.TrimSpace(body.Notes), accountID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	snap, err := alTxQueryRowMap(ctx, tx, `
		INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
		VALUES ($1, $2, $3, 'manual')
		ON CONFLICT (account_id, snapshot_date)
		DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
		RETURNING *
	`, accountID, snapDate, newBal)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": updated, "snapshot": snap})
}

func (d *Domain) handleGetAccountAmortization(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account id")
		return
	}
	ctx := r.Context()
	acct, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.accounts WHERE id = $1`, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	prof, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.debt_profiles WHERE account_id = $1`, accountID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	est := buildLoanEstimateFromRows(acct, prof)
	writeJSON(w, http.StatusOK, map[string]any{
		"account_id":    accountID,
		"debt_profile":  prof,
		"loan_estimate": est,
	})
}

func (d *Domain) handleLinkAccountToAsset(w http.ResponseWriter, r *http.Request) {
	loanAccountID, err := pathInt64(r, "id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account id")
		return
	}
	var body struct {
		AssetAccountID *int64 `json:"asset_account_id"`
		LinkedAssetID  *int64 `json:"linked_asset_id"`
		Relationship   string `json:"relationship"`
		Notes          string `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	target := body.AssetAccountID
	if target == nil {
		target = body.LinkedAssetID
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existsID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM fin.accounts WHERE id = $1`, loanAccountID).Scan(&existsID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := syncAccountAssetLinkTx(ctx, tx, loanAccountID, target, body.Relationship, body.Notes); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"loan_account_id":  loanAccountID,
		"asset_account_id": target,
	})
}

func (d *Domain) handleAddAssetAccountLink(w http.ResponseWriter, r *http.Request) {
	assetID, err := pathInt64(r, "asset_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid asset_id")
		return
	}
	var body struct {
		LoanAccountID int64  `json:"loan_account_id"`
		Relationship  string `json:"relationship"`
		Notes         string `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil || body.LoanAccountID <= 0 {
		writeErr(w, http.StatusBadRequest, "loan_account_id is required")
		return
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := syncAccountAssetLinkTx(ctx, tx, body.LoanAccountID, &assetID, body.Relationship, body.Notes); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"asset_account_id": assetID,
		"loan_account_id":  body.LoanAccountID,
	})
}

func (d *Domain) handleDeleteAssetAccountLink(w http.ResponseWriter, r *http.Request) {
	assetID, err := pathInt64(r, "asset_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid asset_id")
		return
	}
	loanID, err := pathInt64(r, "loan_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid loan_id")
		return
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM fin.asset_account_links WHERE asset_account_id = $1 AND loan_account_id = $2`, assetID, loanID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, err := tx.Exec(ctx, `UPDATE fin.accounts SET linked_asset_id = NULL, updated_at = NOW() WHERE id = $1 AND linked_asset_id = $2`, loanID, assetID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ============================================================================
// 4. Multi-File AI Document & Screenshot Account Builder / Updater
// ============================================================================

const accountAIParseSystemPrompt = `You are a precision financial statement and banking screenshot parser.
You are given 1 to 5 images (PNG/JPG/WebP screenshots) and/or PDF statements for a single financial account or loan.
Synthesize facts across ALL uploaded files into ONE clean JSON object. Never invent values that do not appear in the documents; omit or set null for missing values.
Return ONLY valid JSON matching this exact schema:
{
  "summary": "1-2 sentence overview of what was extracted across the files",
  "fields": {
    "account_name": "string or null (e.g. Sample Auto Loan, Everyday Checking)",
    "institution": "string or null (e.g. Sample Credit Union)",
    "account_type": "one of: checking, savings, credit_card, investment, retirement, mortgage, loan, cash, other (or null)",
    "loan_type": "one of: mortgage, auto, personal, student, heloc, credit_card, other (or null)",
    "last_four": "last 4 digits only as string (e.g. '4821') or null",
    "current_balance": "number (positive magnitude for loans/credit cards OR signed balance) or null",
    "apr_pct": "number as annual percentage (e.g. 5.89 for 5.89%) or null",
    "monthly_payment": "number (scheduled monthly payment) or null",
    "last_principal_amount": "number or null",
    "last_interest_amount": "number or null",
    "escrow_monthly": "number or null",
    "original_principal": "number or null",
    "term_months": "integer or null",
    "remaining_months": "integer or null",
    "payoff_date": "YYYY-MM-DD or null",
    "next_due_date": "YYYY-MM-DD or null",
    "statement_date": "YYYY-MM-DD or null",
    "notes": "string or null"
  },
  "confidence": {
    "account_name": "high|medium|low",
    "current_balance": "high|medium|low"
  },
  "source_notes": {
    "current_balance": "short note explaining which page/file the value came from"
  }
}`

func (d *Domain) callGeminiMultiPartsJSON(ctx context.Context, systemPrompt string, parts []map[string]any) (map[string]any, string, error) {
	if d.geminiMultiFunc != nil {
		return d.geminiMultiFunc(ctx, systemPrompt, parts)
	}
	parsed, rawText, _, _, err := d.callGeminiRaw(ctx, systemPrompt, parts, false, true, 90*time.Second)
	if err != nil {
		return nil, rawText, err
	}
	if parsed == nil {
		return nil, rawText, errors.New("Gemini did not return a structured JSON object.")
	}
	return parsed, rawText, nil
}

func detectAllowedAccountMime(filename, headerMime string, data []byte) string {
	hm := strings.ToLower(strings.TrimSpace(strings.Split(headerMime, ";")[0]))
	if norm, ok := allowedAccountAIMimes[hm]; ok {
		return norm
	}
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".pdf":
		return "application/pdf"
	}
	sniff := strings.ToLower(strings.Split(http.DetectContentType(data), ";")[0])
	if norm, ok := allowedAccountAIMimes[sniff]; ok {
		return norm
	}
	return ""
}

func sanitizeLastFour(raw string) string {
	var digits []rune
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			digits = append(digits, r)
		}
	}
	if len(digits) > 4 {
		digits = digits[len(digits)-4:]
	}
	return string(digits)
}

func generateAccountCode(name, inst, lastFour string) string {
	base := strings.ToUpper(strings.TrimSpace(name))
	if base == "" {
		base = strings.ToUpper(strings.TrimSpace(inst))
	}
	clean := nonAlnumCodeRE.ReplaceAllString(base, "-")
	clean = strings.Trim(clean, "-")
	if len(clean) > 12 {
		clean = clean[:12]
	}
	if clean == "" {
		clean = "ACCT"
	}
	if lf := sanitizeLastFour(lastFour); lf != "" {
		return fmt.Sprintf("%s-%s", clean, lf)
	}
	return clean
}

func suggestMatchingAccount(existing []map[string]any, targetAccountID int64, extracted map[string]any) map[string]any {
	if targetAccountID > 0 {
		for _, a := range existing {
			if toInt64(a["id"]) == targetAccountID {
				return map[string]any{
					"account_id":       targetAccountID,
					"code":             a["code"],
					"name":             a["name"],
					"institution_name": a["institution_name"],
					"account_type":     a["account_type"],
					"score":            100,
					"match_reason":     "Selected account",
				}
			}
		}
	}

	extLast4 := sanitizeLastFour(toString(extracted["last_four"]))
	extInst := strings.ToLower(strings.TrimSpace(toString(extracted["institution"])))
	extName := strings.ToLower(strings.TrimSpace(toString(extracted["account_name"])))
	extType := strings.ToLower(strings.TrimSpace(toString(extracted["account_type"])))

	var best map[string]any
	bestScore := 0
	bestReason := ""

	for _, a := range existing {
		score := 0
		var reasons []string
		aLast4 := sanitizeLastFour(toString(a["last_four"]))
		aInst := strings.ToLower(strings.TrimSpace(toString(a["institution_name"])))
		aName := strings.ToLower(strings.TrimSpace(toString(a["name"])))
		aType := strings.ToLower(strings.TrimSpace(toString(a["account_type"])))

		if extLast4 != "" && aLast4 != "" {
			if extLast4 != aLast4 {
				// Conflicting last-4 digits means these are distinct accounts even at the same institution.
				continue
			}
			score += 60
			reasons = append(reasons, "last-4 match")
		}
		if extInst != "" && aInst != "" && (strings.Contains(aInst, extInst) || strings.Contains(extInst, aInst)) {
			score += 25
			reasons = append(reasons, "institution match")
		}
		if extName != "" && aName != "" {
			if aName == extName {
				score += 40
				reasons = append(reasons, "exact name match")
			} else if strings.Contains(aName, extName) || strings.Contains(extName, aName) {
				score += 20
				reasons = append(reasons, "name match")
			}
		}
		if extType != "" && aType == extType {
			score += 10
		}

		if score > bestScore && score >= 45 {
			bestScore = score
			best = a
			bestReason = strings.Join(reasons, " + ")
		}
	}

	if best == nil {
		return nil
	}
	return map[string]any{
		"account_id":       toInt64(best["id"]),
		"code":             best["code"],
		"name":             best["name"],
		"institution_name": best["institution_name"],
		"account_type":     best["account_type"],
		"score":            bestScore,
		"match_reason":     bestReason,
	}
}

func buildAccountFieldDiffs(existing map[string]any, existingProf map[string]any, extracted map[string]any, confidence map[string]any, sourceNotes map[string]any) []map[string]any {
	type fieldSpec struct {
		key   string
		label string
		cur   func() any
	}

	curStr := func(m map[string]any, k string) any {
		if m == nil {
			return nil
		}
		v := strings.TrimSpace(toString(m[k]))
		if v == "" {
			return nil
		}
		return v
	}
	curDate := func(m map[string]any, k string) any {
		if m == nil || m[k] == nil {
			return nil
		}
		s := strings.TrimSpace(toString(m[k]))
		if len(s) >= 10 {
			return s[:10]
		}
		if s == "" {
			return nil
		}
		return s
	}
	curNum := func(m map[string]any, k string) any {
		if m == nil || m[k] == nil {
			return nil
		}
		return round2(toFloat(m[k]))
	}

	specs := []fieldSpec{
		{"account_name", "Account Name", func() any { return curStr(existing, "name") }},
		{"institution", "Institution", func() any { return curStr(existing, "institution_name") }},
		{"account_type", "Account Type", func() any { return curStr(existing, "account_type") }},
		{"loan_type", "Loan Type", func() any { return curStr(existingProf, "loan_type") }},
		{"last_four", "Last 4 Digits", func() any { return curStr(existing, "last_four") }},
		{"current_balance", "Current Balance", func() any {
			if existing == nil {
				return nil
			}
			return round2(math.Abs(toFloat(existing["current_balance"])))
		}},
		{"apr_pct", "APR (%)", func() any {
			if existingProf != nil && existingProf["apr"] != nil && toFloat(existingProf["apr"]) > 0 {
				return round2(normalizeAPRPct(toFloat(existingProf["apr"])))
			}
			if existing != nil && existing["interest_rate"] != nil && toFloat(existing["interest_rate"]) > 0 {
				return round2(normalizeAPRPct(toFloat(existing["interest_rate"])))
			}
			return nil
		}},
		{"monthly_payment", "Monthly Payment", func() any { return curNum(existingProf, "scheduled_payment") }},
		{"last_principal_amount", "Last Principal Paid", func() any { return curNum(existingProf, "last_principal_amount") }},
		{"last_interest_amount", "Last Interest Paid", func() any { return curNum(existingProf, "last_interest_amount") }},
		{"escrow_monthly", "Monthly Escrow", func() any { return curNum(existingProf, "escrow_monthly") }},
		{"original_principal", "Original Principal", func() any { return curNum(existingProf, "original_principal") }},
		{"term_months", "Term (Months)", func() any {
			if existingProf == nil || existingProf["term_months"] == nil {
				return nil
			}
			return toInt64(existingProf["term_months"])
		}},
		{"remaining_months", "Remaining Months", func() any { return nil }},
		{"payoff_date", "Payoff Date", func() any { return curDate(existingProf, "payoff_date") }},
		{"next_due_date", "Next Due Date", func() any { return curDate(existingProf, "next_due_date") }},
		{"statement_date", "Statement Date", func() any { return curDate(existingProf, "last_statement_date") }},
		{"notes", "Notes", func() any { return curStr(existing, "notes") }},
	}

	diffs := make([]map[string]any, 0, len(specs))
	for _, sp := range specs {
		extVal, hasExt := extracted[sp.key]
		if !hasExt || extVal == nil {
			continue
		}
		if s, ok := extVal.(string); ok && strings.TrimSpace(s) == "" {
			continue
		}
		curVal := sp.cur()
		changed := fmt.Sprintf("%v", curVal) != fmt.Sprintf("%v", extVal)
		conf := toString(confidence[sp.key])
		if conf == "" {
			conf = "medium"
		}
		diffs = append(diffs, map[string]any{
			"field":           sp.key,
			"label":           sp.label,
			"current_value":   curVal,
			"extracted_value": extVal,
			"changed":         changed,
			"confidence":      conf,
			"source_note":     toString(sourceNotes[sp.key]),
		})
	}
	return diffs
}

func (d *Domain) handleAccountsAIParse(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if d.geminiMultiFunc == nil {
		apiKey, _ := d.resolveGeminiConfig(ctx)
		if !ai.IsConfigured(apiKey) {
			writeErr(w, http.StatusBadRequest, "AI provider is not configured. Configure AI_PROVIDER=agy (bridge) or set BUDGET_GEMINI_API_KEY in Settings > AI to parse account statements and screenshots.")
			return
		}
	}

	// Limit total multipart payload to 35 MiB
	r.Body = http.MaxBytesReader(w, r.Body, 35<<20)
	if err := r.ParseMultipartForm(35 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "Expected multipart/form-data upload with 1 to 5 PNG/JPG/WebP/PDF files (max 35 MB total).")
		return
	}

	fileHeaders := append([]*http.Request{}, r) // unused placeholder avoided below
	_ = fileHeaders
	var uploads []struct {
		name string
		mime string
		data []byte
	}
	seenHeaders := r.MultipartForm.File["files"]
	if len(seenHeaders) == 0 {
		seenHeaders = r.MultipartForm.File["file"]
	}
	if len(seenHeaders) == 0 {
		for _, list := range r.MultipartForm.File {
			seenHeaders = append(seenHeaders, list...)
		}
	}
	if len(seenHeaders) == 0 {
		writeErr(w, http.StatusBadRequest, "Please upload between 1 and 5 files (PNG, JPG, WebP, or PDF).")
		return
	}
	if len(seenHeaders) > 5 {
		writeErr(w, http.StatusBadRequest, "Maximum 5 files allowed per AI account parse.")
		return
	}

	for _, fh := range seenHeaders {
		if fh.Size > 15<<20 {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("File %q exceeds the 15 MB per-file limit.", fh.Filename))
			return
		}
		f, err := fh.Open()
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Could not read file %q.", fh.Filename))
			return
		}
		rawBytes, readErr := io.ReadAll(io.LimitReader(f, (15<<20)+1))
		_ = f.Close()
		if readErr != nil || len(rawBytes) == 0 {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("File %q is empty or unreadable.", fh.Filename))
			return
		}
		mimeType := detectAllowedAccountMime(fh.Filename, fh.Header.Get("Content-Type"), rawBytes)
		if mimeType == "" {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Unsupported file format for %q. Allowed: PNG, JPG, WebP, PDF.", fh.Filename))
			return
		}
		uploads = append(uploads, struct {
			name string
			mime string
			data []byte
		}{name: fh.Filename, mime: mimeType, data: rawBytes})
	}

	var targetAccountID int64
	if rawID := strings.TrimSpace(r.FormValue("account_id")); rawID != "" {
		if parsedID, err := strconv.ParseInt(rawID, 10, 64); err == nil && parsedID > 0 {
			targetAccountID = parsedID
		}
	}
	userHint := strings.TrimSpace(r.FormValue("hint"))

	// Load active financial accounts (strictly excluding physical assets) for matching & diffing
	existingAccounts, err := queryRowsMaps(ctx, d.db, `
		SELECT a.*, COALESCE(i.name, 'Manual') AS institution_name
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = TRUE
		  AND a.account_type NOT IN ('real_estate', 'vehicle')
		  AND NOT EXISTS (SELECT 1 FROM fin.asset_profiles ap WHERE ap.account_id = a.id)
		ORDER BY a.name ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	parts := make([]map[string]any, 0, len(uploads)+1)
	fileNames := make([]string, 0, len(uploads))
	for idx, u := range uploads {
		fileNames = append(fileNames, u.name)
		parts = append(parts, map[string]any{
			"inlineData": map[string]any{
				"mimeType": u.mime,
				"data":     base64.StdEncoding.EncodeToString(u.data),
			},
		})
		_ = idx
	}

	promptLines := []string{
		fmt.Sprintf("Uploaded %d file(s): %s.", len(fileNames), strings.Join(fileNames, ", ")),
		"Extract all account balances, loan terms, APR, scheduled payment, P&I split, escrow, original principal, term, payoff date, next due date, and statement date.",
	}
	if userHint != "" {
		promptLines = append(promptLines, "User note: "+userHint)
	}
	if targetAccountID > 0 {
		for _, a := range existingAccounts {
			if toInt64(a["id"]) == targetAccountID {
				promptLines = append(promptLines, fmt.Sprintf("Target account being updated: %s (%s, type=%s, last4=%s).",
					toString(a["name"]), toString(a["institution_name"]), toString(a["account_type"]), toString(a["last_four"])))
				break
			}
		}
	}
	parts = append(parts, map[string]any{"text": strings.Join(promptLines, "\n")})

	parsed, _, err := d.callGeminiMultiPartsJSON(ctx, accountAIParseSystemPrompt, parts)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}

	// Normalize parsed response whether Gemini returned {fields:{...}} or flat keys.
	extracted, _ := parsed["fields"].(map[string]any)
	if extracted == nil {
		extracted = map[string]any{}
		for _, k := range []string{
			"account_name", "institution", "account_type", "loan_type", "last_four",
			"current_balance", "apr_pct", "monthly_payment", "last_principal_amount",
			"last_interest_amount", "escrow_monthly", "original_principal", "term_months",
			"remaining_months", "payoff_date", "next_due_date", "statement_date", "notes",
		} {
			if v, ok := parsed[k]; ok && v != nil {
				extracted[k] = v
			}
		}
	}

	// Clean & normalize extracted fields
	if lf := sanitizeLastFour(toString(extracted["last_four"])); lf != "" {
		extracted["last_four"] = lf
	} else {
		delete(extracted, "last_four")
	}
	if at := strings.ToLower(strings.TrimSpace(toString(extracted["account_type"]))); at != "" {
		if validFinancialAccountTypes[at] {
			extracted["account_type"] = at
		} else if at == "auto_loan" || at == "auto" || at == "personal_loan" || at == "student_loan" || at == "heloc" {
			extracted["account_type"] = "loan"
			if toString(extracted["loan_type"]) == "" {
				extracted["loan_type"] = strings.TrimSuffix(at, "_loan")
			}
		} else {
			extracted["account_type"] = "other"
		}
	}
	if extracted["apr_pct"] != nil {
		extracted["apr_pct"] = round2(normalizeAPRPct(toFloat(extracted["apr_pct"])))
	}
	for _, numKey := range []string{
		"current_balance", "monthly_payment", "last_principal_amount",
		"last_interest_amount", "escrow_monthly", "original_principal",
	} {
		if v, ok := extracted[numKey]; ok && v != nil {
			extracted[numKey] = round2(math.Abs(toFloat(v)))
		}
	}
	for _, intKey := range []string{"term_months", "remaining_months"} {
		if v, ok := extracted[intKey]; ok && v != nil {
			if iv := int(toInt64(v)); iv > 0 {
				extracted[intKey] = iv
			} else {
				delete(extracted, intKey)
			}
		}
	}

	confidence, _ := parsed["confidence"].(map[string]any)
	if confidence == nil {
		confidence = map[string]any{}
	}
	sourceNotes, _ := parsed["source_notes"].(map[string]any)
	if sourceNotes == nil {
		sourceNotes = map[string]any{}
	}
	summary := strings.TrimSpace(toString(parsed["summary"]))
	if summary == "" {
		summary = fmt.Sprintf("Extracted account details from %d uploaded file(s).", len(uploads))
	}

	suggested := suggestMatchingAccount(existingAccounts, targetAccountID, extracted)
	var matchedAcct map[string]any
	var matchedProf map[string]any
	if suggested != nil {
		matchID := toInt64(suggested["account_id"])
		for _, a := range existingAccounts {
			if toInt64(a["id"]) == matchID {
				matchedAcct = a
				break
			}
		}
		if matchedAcct != nil {
			prof, pErr := queryRowMap(ctx, d.db, `SELECT * FROM fin.debt_profiles WHERE account_id = $1`, matchID)
			if pErr == nil {
				matchedProf = prof
			}
		}
	}

	diffs := buildAccountFieldDiffs(matchedAcct, matchedProf, extracted, confidence, sourceNotes)
	recommendedMode := "create"
	if suggested != nil {
		recommendedMode = "update"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"files_processed":  len(uploads),
		"file_names":       fileNames,
		"summary":          summary,
		"recommended_mode": recommendedMode,
		"suggested_match":  suggested,
		"fields":           extracted,
		"confidence":       confidence,
		"source_notes":     sourceNotes,
		"field_diffs":      diffs,
	})
}

type accountAIApplyRequest struct {
	Mode           string         `json:"mode"` // "create" or "update"
	AccountID      int64          `json:"account_id"`
	SelectedFields []string       `json:"selected_fields"`
	Fields         map[string]any `json:"fields"`
}

func (d *Domain) handleAccountsAIApply(w http.ResponseWriter, r *http.Request) {
	var body accountAIApplyRequest
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	mode := strings.ToLower(strings.TrimSpace(body.Mode))
	if mode == "" {
		if body.AccountID > 0 {
			mode = "update"
		} else {
			mode = "create"
		}
	}
	if mode != "create" && mode != "update" {
		writeErr(w, http.StatusBadRequest, "mode must be 'create' or 'update'")
		return
	}
	if mode == "update" && body.AccountID <= 0 {
		writeErr(w, http.StatusBadRequest, "account_id is required when mode is 'update'")
		return
	}
	if body.Fields == nil {
		body.Fields = map[string]any{}
	}

	selected := make(map[string]bool, len(body.SelectedFields))
	for _, f := range body.SelectedFields {
		selected[strings.TrimSpace(f)] = true
	}
	useField := func(k string) bool {
		v, ok := body.Fields[k]
		if !ok || v == nil {
			return false
		}
		if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
			return false
		}
		if len(selected) == 0 {
			return true
		}
		return selected[k]
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var acct map[string]any
	var prevBal float64
	var balanceUpdated bool

	if mode == "create" {
		name := strings.TrimSpace(toString(body.Fields["account_name"]))
		if name == "" {
			writeErr(w, http.StatusBadRequest, "account_name is required to create an account")
			return
		}
		instName := strings.TrimSpace(toString(body.Fields["institution"]))
		if instName == "" {
			instName = "Manual"
		}
		acctType := strings.ToLower(strings.TrimSpace(toString(body.Fields["account_type"])))
		if !validFinancialAccountTypes[acctType] {
			acctType = "loan"
		}
		lastFour := sanitizeLastFour(toString(body.Fields["last_four"]))
		code := strings.ToUpper(strings.TrimSpace(toString(body.Fields["code"])))
		if code == "" {
			code = generateAccountCode(name, instName, lastFour)
		}

		// Ensure code uniqueness cleanly
		baseCode := code
		for suffix := 2; suffix <= 99; suffix++ {
			var existing int64
			err := tx.QueryRow(ctx, `SELECT id FROM fin.accounts WHERE code = $1`, code).Scan(&existing)
			if errors.Is(err, pgx.ErrNoRows) {
				break
			}
			code = fmt.Sprintf("%s-%d", baseCode, suffix)
		}

		isAsset := !alLiabilityAccountTypes[acctType]
		bal := round2(toFloat(body.Fields["current_balance"]))
		if !isAsset {
			bal = round2(math.Abs(bal))
		}
		var aprAny any
		if useField("apr_pct") {
			aprAny = round4(normalizeAPRPct(toFloat(body.Fields["apr_pct"])))
		}
		notes := strings.TrimSpace(toString(body.Fields["notes"]))

		var instID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO fin.institutions (name, provider)
			VALUES ($1, 'manual')
			ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
			RETURNING id
		`, instName).Scan(&instID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		acct, err = alTxQueryRowMap(ctx, tx, `
			INSERT INTO fin.accounts (
				institution_id, code, name, account_type, last_four,
				current_balance, interest_rate, is_asset, include_in_net_worth, is_active, notes
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, TRUE, TRUE, $9)
			RETURNING *
		`, instID, code, name, acctType, lastFour, bal, aprAny, isAsset, notes)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to create account: %v", err))
			return
		}
		balanceUpdated = true
	} else {
		existing, err := alTxQueryRowMap(ctx, tx, `SELECT * FROM fin.accounts WHERE id = $1`, body.AccountID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeErr(w, http.StatusNotFound, "Account not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		prevBal = round2(math.Abs(toFloat(existing["current_balance"])))

		sets := make([]string, 0, 8)
		args := make([]any, 0, 8)
		addSet := func(col string, val any) {
			args = append(args, val)
			sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
		}

		if useField("institution") {
			instName := strings.TrimSpace(toString(body.Fields["institution"]))
			if instName != "" {
				var instID int64
				if err := tx.QueryRow(ctx, `
					INSERT INTO fin.institutions (name, provider)
					VALUES ($1, 'manual')
					ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
					RETURNING id
				`, instName).Scan(&instID); err != nil {
					writeErr(w, http.StatusInternalServerError, err.Error())
					return
				}
				addSet("institution_id", instID)
			}
		}
		if useField("account_name") {
			addSet("name", strings.TrimSpace(toString(body.Fields["account_name"])))
		}
		if useField("account_type") {
			at := strings.ToLower(strings.TrimSpace(toString(body.Fields["account_type"])))
			if validFinancialAccountTypes[at] {
				addSet("account_type", at)
				addSet("is_asset", !alLiabilityAccountTypes[at])
			}
		}
		if useField("last_four") {
			addSet("last_four", sanitizeLastFour(toString(body.Fields["last_four"])))
		}
		if useField("current_balance") {
			newBal := round2(toFloat(body.Fields["current_balance"]))
			if !toBool(existing["is_asset"]) {
				if toFloat(existing["current_balance"]) < 0 {
					newBal = -math.Abs(newBal)
				} else {
					newBal = math.Abs(newBal)
				}
			}
			addSet("current_balance", newBal)
			balanceUpdated = true
		}
		if useField("apr_pct") {
			addSet("interest_rate", round4(normalizeAPRPct(toFloat(body.Fields["apr_pct"]))))
		}
		if useField("notes") {
			addSet("notes", strings.TrimSpace(toString(body.Fields["notes"])))
		}

		if len(sets) > 0 {
			sets = append(sets, "updated_at = NOW()")
			args = append(args, body.AccountID)
			acct, err = alTxQueryRowMap(ctx, tx,
				fmt.Sprintf("UPDATE fin.accounts SET %s WHERE id = $%d RETURNING *", strings.Join(sets, ", "), len(args)),
				args...,
			)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		} else {
			acct = existing
		}
	}

	acctID := toInt64(acct["id"])
	acctType := toString(acct["account_type"])
	isLiability := !toBool(acct["is_asset"]) || alLiabilityAccountTypes[acctType]

	// Record clean balance history snapshot
	snapDate := alTodayUTC()
	if rawDate := strings.TrimSpace(toString(body.Fields["statement_date"])); rawDate != "" {
		snapDate = parseDateOrToday(rawDate)
	}
	var snapshot map[string]any
	if balanceUpdated {
		snapshot, err = alTxQueryRowMap(ctx, tx, `
			INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
			VALUES ($1, $2, $3, 'ai_statement')
			ON CONFLICT (account_id, snapshot_date)
			DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
			RETURNING *
		`, acctID, snapDate, round2(toFloat(acct["current_balance"])))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	// Upsert generalized debt_profile if liability and any loan/statement field was provided
	var debtProfile map[string]any
	hasLoanField := useField("apr_pct") || useField("monthly_payment") || useField("escrow_monthly") ||
		useField("original_principal") || useField("term_months") || useField("payoff_date") ||
		useField("next_due_date") || useField("statement_date") || useField("last_principal_amount") ||
		useField("last_interest_amount") || useField("loan_type") || useField("estimate_pi_enabled")
	if isLiability && hasLoanField {
		existingProf, _ := alTxQueryRowMap(ctx, tx, `SELECT * FROM fin.debt_profiles WHERE account_id = $1`, acctID)

		aprVal := 0.0
		if existingProf != nil {
			aprVal = toFloat(existingProf["apr"])
		}
		if useField("apr_pct") {
			aprVal = round4(normalizeAPRPct(toFloat(body.Fields["apr_pct"])))
		}
		schedPay := 0.0
		if existingProf != nil {
			schedPay = toFloat(existingProf["scheduled_payment"])
		}
		if useField("monthly_payment") {
			schedPay = round2(math.Abs(toFloat(body.Fields["monthly_payment"])))
		}
		escrowMo := 0.0
		if existingProf != nil {
			escrowMo = toFloat(existingProf["escrow_monthly"])
		}
		if useField("escrow_monthly") {
			escrowMo = round2(math.Max(0, toFloat(body.Fields["escrow_monthly"])))
		}
		loanType := "other"
		if existingProf != nil && toString(existingProf["loan_type"]) != "" {
			loanType = toString(existingProf["loan_type"])
		} else if acctType == "mortgage" {
			loanType = "mortgage"
		} else if acctType == "credit_card" {
			loanType = "credit_card"
		}
		if useField("loan_type") {
			lt := strings.ToLower(strings.TrimSpace(toString(body.Fields["loan_type"])))
			if validLoanTypes[lt] {
				loanType = lt
			}
		}

		var origPrincipal any
		if existingProf != nil {
			origPrincipal = existingProf["original_principal"]
		}
		if useField("original_principal") {
			origPrincipal = round2(math.Abs(toFloat(body.Fields["original_principal"])))
		}

		var termMonths any
		if existingProf != nil {
			termMonths = existingProf["term_months"]
		}
		if useField("term_months") {
			if tm := int(toInt64(body.Fields["term_months"])); tm > 0 {
				termMonths = tm
			}
		}

		var payoffDate any
		if existingProf != nil {
			payoffDate = existingProf["payoff_date"]
		}
		if useField("payoff_date") {
			s := strings.TrimSpace(toString(body.Fields["payoff_date"]))
			payoffDate = parseDatePtr(&s)
		}

		var nextDueDate any
		if existingProf != nil {
			nextDueDate = existingProf["next_due_date"]
		}
		if useField("next_due_date") {
			s := strings.TrimSpace(toString(body.Fields["next_due_date"]))
			nextDueDate = parseDatePtr(&s)
		}

		var lastStmtDate any
		if existingProf != nil {
			lastStmtDate = existingProf["last_statement_date"]
		}
		if useField("statement_date") {
			s := strings.TrimSpace(toString(body.Fields["statement_date"]))
			lastStmtDate = parseDatePtr(&s)
		}

		var lastPrin any
		if existingProf != nil {
			lastPrin = existingProf["last_principal_amount"]
		}
		if useField("last_principal_amount") {
			lastPrin = round2(math.Abs(toFloat(body.Fields["last_principal_amount"])))
		}

		var lastInt any
		if existingProf != nil {
			lastInt = existingProf["last_interest_amount"]
		}
		if useField("last_interest_amount") {
			lastInt = round2(math.Abs(toFloat(body.Fields["last_interest_amount"])))
		}

		estPI := false
		if existingProf != nil {
			estPI = toBool(existingProf["estimate_pi_enabled"])
		}
		if v, ok := body.Fields["estimate_pi_enabled"]; ok && v != nil {
			estPI = toBool(v)
		} else if mode == "create" && acctType != "credit_card" && (aprVal > 0 || schedPay > 0) {
			estPI = true
		}

		debtProfile, err = alTxQueryRowMap(ctx, tx, `
			INSERT INTO fin.debt_profiles (
				account_id, loan_type, apr, scheduled_payment, escrow_monthly,
				original_principal, term_months, payoff_date, next_due_date,
				last_statement_date, last_principal_amount, last_interest_amount,
				estimate_pi_enabled, last_reconciled_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NOW())
			ON CONFLICT (account_id) DO UPDATE SET
				loan_type = EXCLUDED.loan_type,
				apr = EXCLUDED.apr,
				scheduled_payment = EXCLUDED.scheduled_payment,
				escrow_monthly = EXCLUDED.escrow_monthly,
				original_principal = EXCLUDED.original_principal,
				term_months = EXCLUDED.term_months,
				payoff_date = EXCLUDED.payoff_date,
				next_due_date = EXCLUDED.next_due_date,
				last_statement_date = EXCLUDED.last_statement_date,
				last_principal_amount = EXCLUDED.last_principal_amount,
				last_interest_amount = EXCLUDED.last_interest_amount,
				estimate_pi_enabled = EXCLUDED.estimate_pi_enabled,
				last_reconciled_at = NOW(),
				updated_at = NOW()
			RETURNING *
		`, acctID, loanType, aprVal, schedPay, escrowMo, origPrincipal, termMonths, payoffDate, nextDueDate, lastStmtDate, lastPrin, lastInt, estPI)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to save debt profile: %v", err))
			return
		}

		// Log statement reconciliation on update when balance changed
		if mode == "update" && balanceUpdated {
			newBalAbs := round2(math.Abs(toFloat(acct["current_balance"])))
			_, _ = tx.Exec(ctx, `
				INSERT INTO fin.debt_reconciliations (
					account_id, reconcile_date, kind, previous_balance, new_balance,
					payment_amount, principal_paid, interest_paid, escrow_paid, notes
				)
				VALUES ($1, $2, 'statement_upload', $3, $4, $5, $6, $7, $8, 'AI statement/screenshot update')
			`, acctID, snapDate, prevBal, newBalAbs, schedPay, lastPrin, lastInt, escrowMo)
		}
	}

	// Optional linked_asset_id update
	if v, ok := body.Fields["linked_asset_id"]; ok && v != nil {
		if laID := toInt64(v); laID > 0 {
			if err := syncAccountAssetLinkTx(ctx, tx, acctID, &laID, "", ""); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	est := buildLoanEstimateFromRows(acct, debtProfile)
	appliedKeys := make([]string, 0, len(selected))
	for k := range selected {
		appliedKeys = append(appliedKeys, k)
	}
	sort.Strings(appliedKeys)

	status := http.StatusOK
	if mode == "create" {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{
		"ok":             true,
		"mode":           mode,
		"account":        acct,
		"debt_profile":   debtProfile,
		"loan_estimate":  est,
		"snapshot":       snapshot,
		"applied_fields": appliedKeys,
	})
}
