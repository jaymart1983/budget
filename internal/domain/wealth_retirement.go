package domain

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	wrFreddieMacPMMSURL    = "https://www.freddiemac.com/pmms/docs/PMMS_history.csv"
	wrMortgageRateCacheTTL = 6 * time.Hour
)

var (
	wrVINRegex       = regexp.MustCompile(`^[A-HJ-NPR-Z0-9]{11,17}$`)
	wrRegexHintRegex = regexp.MustCompile(`[|^$*+?\[\]()]|\\[dwsb]`)

	wrValidAssetClasses = map[string]bool{
		"real_estate": true,
		"vehicle":     true,
		"rv_trailer":  true,
		"other":       true,
	}
	wrValidTaxInterestCats = map[string]bool{
		"none":               true,
		"mortgage_1098":      true,
		"student_loan_1098e": true,
		"heloc":              true,
	}
	wrValidSeverities = map[string]bool{
		"info":    true,
		"tip":     true,
		"warning": true,
		"alert":   true,
	}

	wrMortgageRateMu     sync.Mutex
	wrMortgageRateCached map[string]any
	wrMortgageRateAt     time.Time
)

// registerWealthAndRetirementRoutes mounts all Assets, Debts, Scenarios, Incomes,
// Planning Calculators, and Retirement & Goal History API endpoints onto mux.
func (d *Domain) registerWealthAndRetirementRoutes(mux *http.ServeMux) {
	// 1. Assets & Physical Asset Valuations
	mux.Handle("GET /api/wealth/assets", d.authWrap(d.handleListWealthAssets))
	mux.Handle("POST /api/wealth/assets/decode-vin", d.authWrap(d.handleDecodeVIN))
	mux.Handle("GET /api/wealth/assets/decode-vin", d.authWrap(d.handleDecodeVIN))
	mux.Handle("PUT /api/wealth/assets/{account_id}/profile", d.authWrap(d.handleUpsertAssetProfile))
	mux.Handle("POST /api/wealth/assets/{account_id}/valuate", d.authWrap(d.handleValuateAsset))
	mux.Handle("POST /api/wealth/assets/{account_id}/apply-valuation", d.authWrap(d.handleApplyAssetValuationByAccount))
	mux.Handle("POST /api/wealth/assets/valuations/{val_id}/apply", d.authWrap(d.handleApplyAssetValuationByID))

	// 2. Debts, PITI Profiles, Manual Reconcile & Auto-Amortization
	mux.Handle("GET /api/wealth/debts", d.authWrap(d.handleListWealthDebts))
	mux.Handle("PUT /api/wealth/debts/{account_id}/profile", d.authWrap(d.handleUpsertDebtProfile))
	mux.Handle("POST /api/wealth/debts/{account_id}/reconcile", d.authWrap(d.handleReconcileDebt))
	mux.Handle("POST /api/wealth/debts/{account_id}/amortize", d.authWrap(d.handleAmortizeSingleDebt))
	mux.Handle("POST /api/wealth/debts/run-amortization", d.authWrap(d.handleRunAllDebtAmortization))

	// 3. What-If Scenarios & Legacy Income Source Routes
	mux.Handle("GET /api/scenarios", d.authWrap(d.handleListScenarios))
	mux.Handle("POST /api/scenarios", d.authWrap(d.handleCreateScenario))
	mux.Handle("PATCH /api/scenarios/{scenario_id}", d.authWrap(d.handleUpdateScenario))
	mux.Handle("DELETE /api/scenarios/{scenario_id}", d.authWrap(d.handleDeleteScenario))
	mux.Handle("POST /api/incomes", d.authWrap(d.handleCreateIncome))
	mux.Handle("DELETE /api/incomes/{income_id}", d.authWrap(d.handleDeleteIncome))

	// 4. Planning Calculators & Live Mortgage Rates
	mux.Handle("POST /api/calculators/retirement", d.authWrap(d.handleCalcRetirement))
	mux.Handle("GET /api/calculators/mortgage-rates", d.authWrap(d.handleGetMortgageRates))
	mux.Handle("POST /api/calculators/mortgage", d.authWrap(d.handleCalcMortgage))
	mux.Handle("POST /api/calculators/debt-payoff", d.authWrap(d.handleCalcDebtPayoff))

	// 5. Retirement Planner & AI Goal History
	mux.Handle("GET /api/retirement", d.authWrap(d.handleGetRetirementPlan))
	mux.Handle("PUT /api/retirement", d.authWrap(d.handleUpdateRetirementPlan))
	mux.Handle("GET /api/retirement/goal-history", d.authWrap(d.handleListRetirementGoalHistory))
	mux.Handle("POST /api/retirement/ai-review", d.authWrap(d.handleRetirementAIReview))
}

// ---------------------------------------------------------------------------
// Local transaction & math helpers
// ---------------------------------------------------------------------------

func wrTxQueryRowsMaps(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]map[string]any, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectRowMaps(rows)
}

func wrTxQueryRowMap(ctx context.Context, tx pgx.Tx, sql string, args ...any) (map[string]any, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list, err := collectRowMaps(rows)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, pgx.ErrNoRows
	}
	return list[0], nil
}

func wrNormalizeRate(raw any, def float64) float64 {
	if raw == nil {
		return def
	}
	if s, ok := raw.(string); ok && strings.TrimSpace(s) == "" {
		return def
	}
	v := toFloat(raw)
	if v > 1.0 {
		return v / 100.0
	}
	if v < 0 {
		return 0
	}
	return v
}

func wrPaychecksPerMonth(cadence string) float64 {
	switch cadence {
	case "semi_monthly":
		return 2.0
	case "biweekly":
		return 26.0 / 12.0
	case "weekly":
		return 52.0 / 12.0
	case "monthly":
		return 1.0
	default:
		return 0.0
	}
}

// wrSSClaimMultiplier scales FRA (67) Social Security benefit:
// 62 -> 70%, 67 -> 100%, 70 -> 124% (linear interpolation).
func wrSSClaimMultiplier(claimAge int) float64 {
	age := claimAge
	if age < 62 {
		age = 62
	}
	if age > 70 {
		age = 70
	}
	if age <= 67 {
		return 0.70 + float64(age-62)*0.30/5.0
	}
	return 1.00 + float64(age-67)*0.24/3.0
}

func wrAddMonths(start time.Time, months int) time.Time {
	totalMonths := start.Year()*12 + int(start.Month()-1) + months
	year := totalMonths / 12
	zeroMonth := totalMonths % 12
	if zeroMonth < 0 {
		zeroMonth += 12
		year--
	}
	month := time.Month(zeroMonth + 1)
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	day := start.Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func wrTodayUTC() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

func wrPatternMatches(pattern, text string) bool {
	p := strings.TrimSpace(pattern)
	if p == "" {
		return false
	}
	if wrRegexHintRegex.MatchString(p) {
		if re, err := regexp.Compile("(?i)" + p); err == nil {
			return re.MatchString(text)
		}
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(p))
}

func wrIsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ---------------------------------------------------------------------------
// Exact calculation engines matching budget/services/calculators.py
// ---------------------------------------------------------------------------

func wrCalcRetirementProjection(
	currentBalance float64,
	contribPerPeriod float64,
	periodsPerYear int,
	years int,
	annualReturnRate float64,
	safeWithdrawalRate float64,
) map[string]any {
	ppy := periodsPerYear
	if ppy < 1 {
		ppy = 1
	}
	yrs := years
	if yrs < 0 {
		yrs = 0
	}
	annRate := wrNormalizeRate(annualReturnRate, 0.08)
	swr := wrNormalizeRate(safeWithdrawalRate, 0.04)
	periodRate := annRate / float64(ppy)

	fvAfterYears := func(numYears int) (float64, float64) {
		n := numYears * ppy
		totalContrib := contribPerPeriod * float64(n)
		if n == 0 {
			return currentBalance, 0
		}
		if periodRate == 0 {
			return currentBalance + totalContrib, totalContrib
		}
		growthFactor := math.Pow(1.0+periodRate, float64(n))
		fv := currentBalance*growthFactor + contribPerPeriod*((growthFactor-1.0)/periodRate)
		return fv, totalContrib
	}

	yearlyCurve := make([]map[string]any, 0, yrs+1)
	for yr := 0; yr <= yrs; yr++ {
		bal, contribCum := fvAfterYears(yr)
		annWD := round2(bal * swr)
		monWD := round2(annWD / 12.0)
		yearlyCurve = append(yearlyCurve, map[string]any{
			"year":                yr,
			"balance":             round2(bal),
			"total_contributions": round2(contribCum),
			"total_growth":        round2(bal - currentBalance - contribCum),
			"annual_withdrawal":   annWD,
			"monthly_withdrawal":  monWD,
		})
	}

	finalFV, finalContrib := fvAfterYears(yrs)
	annWD := round2(finalFV * swr)
	monWD := round2(annWD / 12.0)

	return map[string]any{
		"current_balance":      round2(currentBalance),
		"contrib_per_period":   round2(contribPerPeriod),
		"periods_per_year":     ppy,
		"years":                yrs,
		"annual_return_rate":   round4(annRate),
		"safe_withdrawal_rate": round4(swr),
		"total_contributions":  round2(finalContrib),
		"total_growth":         round2(finalFV - currentBalance - finalContrib),
		"future_value":         round2(finalFV),
		"annual_withdrawal":    annWD,
		"monthly_withdrawal":   monWD,
		"yearly_curve":         yearlyCurve,
	}
}

func wrSimulateMortgageRemaining(
	startingBalance float64,
	monthlyRate float64,
	monthlyPI float64,
	monthlyEscrow float64,
	extraMonthlyPrincipal float64,
	startPaymentNum int,
	startDate time.Time,
	maxMonths int,
	collectScheduleMonths int,
	monthlyPMI float64,
	pmiDropBalance *float64,
) (int, float64, float64, *int, []map[string]any) {
	balance := startingBalance
	totalInterest := 0.0
	totalPMI := 0.0
	var pmiDropMonth *int
	months := 0
	schedule := make([]map[string]any, 0, collectScheduleMonths)

	for balance > 0 && months < maxMonths {
		months++
		pmiThisMonth := 0.0
		if monthlyPMI > 0 {
			if pmiDropBalance == nil || balance > *pmiDropBalance {
				pmiThisMonth = monthlyPMI
			} else if pmiDropMonth == nil {
				m := months
				pmiDropMonth = &m
			}
		}

		interestPaid := 0.0
		if monthlyRate > 0 {
			interestPaid = round2(balance * monthlyRate)
		}
		scheduledPrincipal := monthlyPI - interestPaid
		if scheduledPrincipal < 0 {
			scheduledPrincipal = 0
		}

		var principalPaid, extraPaid, paymentPI float64
		if scheduledPrincipal >= balance {
			principalPaid = balance
			extraPaid = 0
			paymentPI = round2(principalPaid + interestPaid)
		} else {
			principalPaid = scheduledPrincipal
			remAfterSched := balance - principalPaid
			extraPaid = math.Min(remAfterSched, extraMonthlyPrincipal)
			paymentPI = monthlyPI
		}

		totalPrincipal := principalPaid + extraPaid
		balance = round2(balance - totalPrincipal)
		if balance < 0 {
			balance = 0
		}
		totalInterest += interestPaid
		totalPMI += pmiThisMonth

		if monthlyPMI > 0 && pmiDropBalance != nil && pmiDropMonth == nil && balance <= *pmiDropBalance {
			m := months + 1
			pmiDropMonth = &m
		}

		if months <= collectScheduleMonths {
			schedule = append(schedule, map[string]any{
				"payment_number":  startPaymentNum + months,
				"payment_date":    wrAddMonths(startDate, months).Format("2006-01-02"),
				"payment_pi":      round2(paymentPI),
				"escrow":          round2(monthlyEscrow),
				"pmi":             round2(pmiThisMonth),
				"extra_principal": round2(extraPaid),
				"total_payment":   round2(paymentPI + monthlyEscrow + pmiThisMonth + extraPaid),
				"principal_paid":  round2(totalPrincipal),
				"interest_paid":   interestPaid,
				"ending_balance":  balance,
			})
		}
	}

	return months, round2(totalInterest), round2(totalPMI), pmiDropMonth, schedule
}

func wrCalcMortgageAmortization(
	principal float64,
	annualInterestRate float64,
	termMonths int,
	monthlyEscrow float64,
	extraMonthlyPrincipal float64,
	paymentsMade int,
	homePrice *float64,
	monthlyPMI float64,
	pmiRateAnnual float64,
) map[string]any {
	origPrincipal := math.Max(0, principal)
	annRate := math.Max(0, wrNormalizeRate(annualInterestRate, 0))
	term := termMonths
	if term < 1 {
		term = 1
	}
	escrow := math.Max(0, monthlyEscrow)
	extra := math.Max(0, extraMonthlyPrincipal)
	made := paymentsMade
	if made < 0 {
		made = 0
	}
	if made > term {
		made = term
	}
	hPrice := 0.0
	if homePrice != nil && *homePrice > 0 {
		hPrice = *homePrice
	}
	explicitPMI := math.Max(0, monthlyPMI)
	pmiRate := math.Max(0, wrNormalizeRate(pmiRateAnnual, 0))
	today := wrTodayUTC()

	ltvPct := 0.0
	if hPrice > 0 {
		ltvPct = round2((origPrincipal / hPrice) * 100.0)
	}
	effMonthlyPMI := 0.0
	if explicitPMI > 0 {
		effMonthlyPMI = round2(explicitPMI)
	} else if pmiRate > 0 && (hPrice == 0 || ltvPct > 80.0) {
		effMonthlyPMI = round2((origPrincipal * pmiRate) / 12.0)
	}
	var pmiDropBalance *float64
	if hPrice > 0 {
		v := round2(hPrice * 0.78)
		pmiDropBalance = &v
	}

	if origPrincipal == 0 {
		return map[string]any{
			"principal":                            0.0,
			"home_price":                           round2(hPrice),
			"ltv_pct":                              0.0,
			"annual_interest_rate":                 round4(annRate),
			"term_months":                          term,
			"payments_made":                        made,
			"remaining_balance":                    0.0,
			"monthly_pi":                           0.0,
			"monthly_escrow":                       round2(escrow),
			"monthly_pmi":                          0.0,
			"total_pmi_paid":                       0.0,
			"pmi_drop_month":                       nil,
			"total_monthly_piti":                   round2(escrow),
			"extra_monthly_principal":              round2(extra),
			"total_monthly_payment":                round2(escrow),
			"current_principal_portion":            0.0,
			"current_interest_portion":             0.0,
			"baseline_months_remaining":            0,
			"accelerated_months_remaining":         0,
			"months_saved":                         0,
			"baseline_total_interest_remaining":    0.0,
			"accelerated_total_interest_remaining": 0.0,
			"interest_saved":                       0.0,
			"baseline_payoff_date":                 today.Format("2006-01-02"),
			"estimated_payoff_date":                today.Format("2006-01-02"),
			"schedule_next_24_months":              []map[string]any{},
		}
	}

	monthlyRate := annRate / 12.0
	var monthlyPI float64
	if monthlyRate == 0 {
		monthlyPI = round2(origPrincipal / float64(term))
	} else {
		factor := math.Pow(1.0+monthlyRate, float64(term))
		monthlyPI = round2(origPrincipal * (monthlyRate * factor) / (factor - 1.0))
	}

	currentBalance := origPrincipal
	for i := 0; i < made; i++ {
		if currentBalance <= 0 {
			break
		}
		interestStep := 0.0
		if monthlyRate > 0 {
			interestStep = round2(currentBalance * monthlyRate)
		}
		principalStep := math.Min(currentBalance, math.Max(0, monthlyPI-interestStep))
		currentBalance = round2(currentBalance - principalStep)
	}

	currentInterest := 0.0
	currentPrincipal := 0.0
	if currentBalance > 0 {
		if monthlyRate > 0 {
			currentInterest = round2(currentBalance * monthlyRate)
		}
		currentPrincipal = math.Min(currentBalance, math.Max(0, monthlyPI-currentInterest))
	}

	activePMINow := effMonthlyPMI
	if pmiDropBalance != nil && currentBalance <= *pmiDropBalance {
		activePMINow = 0
	}

	maxSimMonths := term - made + 12
	if maxSimMonths < 12 {
		maxSimMonths = 12
	}
	baselineMonths, baselineInterest, _, _, _ := wrSimulateMortgageRemaining(
		currentBalance, monthlyRate, monthlyPI, escrow, 0,
		made, today, maxSimMonths, 0, effMonthlyPMI, pmiDropBalance,
	)
	accelMonths, accelInterest, totalPMIPaid, pmiDropMonth, schedule24 := wrSimulateMortgageRemaining(
		currentBalance, monthlyRate, monthlyPI, escrow, extra,
		made, today, maxSimMonths, 24, effMonthlyPMI, pmiDropBalance,
	)

	monthsSaved := baselineMonths - accelMonths
	if monthsSaved < 0 {
		monthsSaved = 0
	}
	interestSaved := round2(math.Max(0, baselineInterest-accelInterest))
	totalPITI := round2(monthlyPI + escrow + activePMINow)
	totalMonthlyPayment := round2(totalPITI + extra)

	return map[string]any{
		"principal":                            round2(origPrincipal),
		"home_price":                           round2(hPrice),
		"ltv_pct":                              ltvPct,
		"annual_interest_rate":                 round4(annRate),
		"term_months":                          term,
		"payments_made":                        made,
		"remaining_balance":                    round2(currentBalance),
		"monthly_pi":                           monthlyPI,
		"monthly_escrow":                       round2(escrow),
		"monthly_pmi":                          activePMINow,
		"total_pmi_paid":                       totalPMIPaid,
		"pmi_drop_month":                       pmiDropMonth,
		"total_monthly_piti":                   totalPITI,
		"extra_monthly_principal":              round2(extra),
		"total_monthly_payment":                totalMonthlyPayment,
		"current_principal_portion":            round2(currentPrincipal),
		"current_interest_portion":             currentInterest,
		"baseline_months_remaining":            baselineMonths,
		"accelerated_months_remaining":         accelMonths,
		"months_saved":                         monthsSaved,
		"baseline_total_interest_remaining":    baselineInterest,
		"accelerated_total_interest_remaining": accelInterest,
		"interest_saved":                       interestSaved,
		"baseline_payoff_date":                 wrAddMonths(today, baselineMonths).Format("2006-01-02"),
		"estimated_payoff_date":                wrAddMonths(today, accelMonths).Format("2006-01-02"),
		"schedule_next_24_months":              schedule24,
	}
}

type wrDebtEntry struct {
	Name       string
	Balance    float64
	APR        float64
	MinPayment float64
}

func wrSimulateDebtStrategy(debts []wrDebtEntry, extraMonthlyBudget float64, strategy string) map[string]any {
	type simDebt struct {
		id              int
		name            string
		balance         float64
		startingBalance float64
		apr             float64
		minPayment      float64
		interestPaid    float64
		paidOffMonth    int
	}

	active := make([]*simDebt, 0, len(debts))
	for idx, d := range debts {
		bal := round2(math.Abs(d.Balance))
		if bal <= 0 {
			continue
		}
		name := strings.TrimSpace(d.Name)
		if name == "" {
			name = fmt.Sprintf("Debt %d", idx+1)
		}
		active = append(active, &simDebt{
			id:              idx,
			name:            name,
			balance:         bal,
			startingBalance: bal,
			apr:             math.Max(0, wrNormalizeRate(d.APR, 0)),
			minPayment:      round2(math.Max(0, d.MinPayment)),
		})
	}

	today := wrTodayUTC()
	if len(active) == 0 {
		return map[string]any{
			"strategy":            strategy,
			"months_to_debt_free": 0,
			"debt_free_date":      today.Format("2006-01-02"),
			"total_interest_paid": 0.0,
			"total_paid":          0.0,
			"payoff_order":        []map[string]any{},
			"monthly_timeline":    []map[string]any{},
			"capped":              false,
		}
	}

	totalMin := 0.0
	for _, d := range active {
		totalMin += d.minPayment
	}
	totalMonthlyBudget := round2(totalMin + math.Max(0, extraMonthlyBudget))

	const maxMonths = 600
	month := 0
	totalInterestAll := 0.0
	totalPaidAll := 0.0
	payoffOrder := make([]map[string]any, 0, len(active))
	monthlyTimeline := make([]map[string]any, 0)

	hasOpen := func() bool {
		for _, d := range active {
			if d.balance > 0 {
				return true
			}
		}
		return false
	}

	for hasOpen() && month < maxMonths {
		month++
		monthInterest := 0.0
		monthPayment := 0.0
		monthPrincipal := 0.0
		monthPaidOff := make([]string, 0)

		accrued := make(map[int]float64, len(active))
		for _, d := range active {
			if d.balance <= 0 {
				accrued[d.id] = 0
				continue
			}
			interest := 0.0
			if d.apr > 0 {
				interest = round2(d.balance * (d.apr / 12.0))
			}
			accrued[d.id] = interest
			d.interestPaid = round2(d.interestPaid + interest)
			monthInterest += interest
		}

		budgetRemaining := totalMonthlyBudget
		for _, d := range active {
			if d.balance <= 0 {
				continue
			}
			dueTotal := round2(d.balance + accrued[d.id])
			pmt := math.Min(dueTotal, math.Min(d.minPayment, budgetRemaining))
			pmt = round2(pmt)
			budgetRemaining = round2(budgetRemaining - pmt)
			monthPayment += pmt

			interestCovered := math.Min(pmt, accrued[d.id])
			unpaidInterest := accrued[d.id] - interestCovered
			principalReduction := pmt - interestCovered
			d.balance = round2(d.balance + unpaidInterest - principalReduction)
			monthPrincipal += principalReduction
			if d.balance <= 0 {
				d.balance = 0
				d.paidOffMonth = month
				monthPaidOff = append(monthPaidOff, d.name)
				payoffOrder = append(payoffOrder, map[string]any{
					"name":                d.name,
					"starting_balance":    d.startingBalance,
					"apr":                 round4(d.apr),
					"paid_off_month":      month,
					"paid_off_date":       wrAddMonths(today, month).Format("2006-01-02"),
					"total_interest_paid": d.interestPaid,
				})
			}
		}

		if budgetRemaining > 0 {
			openDebts := make([]*simDebt, 0, len(active))
			for _, d := range active {
				if d.balance > 0 {
					openDebts = append(openDebts, d)
				}
			}
			if strategy == "snowball" {
				sort.SliceStable(openDebts, func(i, j int) bool {
					if openDebts[i].balance != openDebts[j].balance {
						return openDebts[i].balance < openDebts[j].balance
					}
					return openDebts[i].apr > openDebts[j].apr
				})
			} else {
				sort.SliceStable(openDebts, func(i, j int) bool {
					if openDebts[i].apr != openDebts[j].apr {
						return openDebts[i].apr > openDebts[j].apr
					}
					return openDebts[i].balance < openDebts[j].balance
				})
			}

			for _, d := range openDebts {
				if budgetRemaining <= 0 {
					break
				}
				extraPmt := round2(math.Min(d.balance, budgetRemaining))
				d.balance = round2(d.balance - extraPmt)
				budgetRemaining = round2(budgetRemaining - extraPmt)
				monthPayment += extraPmt
				monthPrincipal += extraPmt
				if d.balance <= 0 {
					d.balance = 0
					d.paidOffMonth = month
					monthPaidOff = append(monthPaidOff, d.name)
					payoffOrder = append(payoffOrder, map[string]any{
						"name":                d.name,
						"starting_balance":    d.startingBalance,
						"apr":                 round4(d.apr),
						"paid_off_month":      month,
						"paid_off_date":       wrAddMonths(today, month).Format("2006-01-02"),
						"total_interest_paid": d.interestPaid,
					})
				}
			}
		}

		totalInterestAll += monthInterest
		totalPaidAll += monthPayment
		remTotal := 0.0
		for _, d := range active {
			remTotal += d.balance
		}
		monthlyTimeline = append(monthlyTimeline, map[string]any{
			"month":                   month,
			"total_remaining_balance": round2(remTotal),
			"total_payment":           round2(monthPayment),
			"interest_paid":           round2(monthInterest),
			"principal_paid":          round2(monthPrincipal),
			"debts_paid_off":          monthPaidOff,
		})
	}

	return map[string]any{
		"strategy":            strategy,
		"months_to_debt_free": month,
		"debt_free_date":      wrAddMonths(today, month).Format("2006-01-02"),
		"total_interest_paid": round2(totalInterestAll),
		"total_paid":          round2(totalPaidAll),
		"payoff_order":        payoffOrder,
		"monthly_timeline":    monthlyTimeline,
		"capped":              hasOpen(),
	}
}

func wrCalcDebtPayoff(debts []wrDebtEntry, extraMonthlyBudget float64, strategy string) (map[string]any, error) {
	chosen := strings.ToLower(strings.TrimSpace(strategy))
	if chosen == "" {
		chosen = "avalanche"
	}
	if chosen != "avalanche" && chosen != "snowball" {
		return nil, fmt.Errorf("Unsupported debt payoff strategy: %q. Use 'avalanche' or 'snowball'.", strategy)
	}

	extra := round2(math.Max(0, extraMonthlyBudget))
	avalancheRes := wrSimulateDebtStrategy(debts, extra, "avalanche")
	snowballRes := wrSimulateDebtStrategy(debts, extra, "snowball")
	primary := avalancheRes
	if chosen == "snowball" {
		primary = snowballRes
	}

	out := make(map[string]any, len(primary)+4)
	for k, v := range primary {
		out[k] = v
	}
	out["extra_monthly_budget"] = extra
	out["avalanche_payoff_order"] = avalancheRes["payoff_order"]
	out["snowball_payoff_order"] = snowballRes["payoff_order"]
	out["comparison"] = map[string]any{
		"avalanche_months":            avalancheRes["months_to_debt_free"],
		"avalanche_debt_free_date":    avalancheRes["debt_free_date"],
		"avalanche_interest":          avalancheRes["total_interest_paid"],
		"avalanche_total_paid":        avalancheRes["total_paid"],
		"avalanche_capped":            avalancheRes["capped"],
		"snowball_months":             snowballRes["months_to_debt_free"],
		"snowball_debt_free_date":     snowballRes["debt_free_date"],
		"snowball_interest":           snowballRes["total_interest_paid"],
		"snowball_total_paid":         snowballRes["total_paid"],
		"snowball_capped":             snowballRes["capped"],
		"interest_saved_by_avalanche": round2(toFloat(snowballRes["total_interest_paid"]) - toFloat(avalancheRes["total_interest_paid"])),
		"months_saved_by_avalanche":   int(toInt64(snowballRes["months_to_debt_free"]) - toInt64(avalancheRes["months_to_debt_free"])),
	}
	return out, nil
}

func wrCalcGasBudget(milesPerMonth, mpg, pricePerGallon float64) float64 {
	if mpg <= 0 || milesPerMonth <= 0 || pricePerGallon <= 0 {
		return 0
	}
	return round2((milesPerMonth / mpg) * pricePerGallon)
}

func wrProjectRealEstateAtYear(properties []any, yearOffset int) (float64, float64) {
	totalEquity := 0.0
	totalMonthlyCF := 0.0
	for _, rawProp := range properties {
		prop, ok := rawProp.(map[string]any)
		if !ok {
			continue
		}
		rawVal := prop["current_value"]
		if rawVal == nil {
			rawVal = prop["equity"]
		}
		curVal := math.Max(0, toFloat(rawVal))
		mortgage := math.Max(0, toFloat(prop["mortgage_balance"]))
		appr := wrNormalizeRate(prop["annual_appreciation"], 0.03)
		rawCF := prop["monthly_net_cashflow"]
		if rawCF == nil {
			rawCF = prop["monthly_income"]
		}
		monthlyCF := toFloat(rawCF)
		totalMonthlyCF += monthlyCF

		grownVal := curVal * math.Pow(1.0+appr, float64(yearOffset))
		remMortgage := mortgage
		if mortgage > 0 && prop["mortgage_years_remaining"] != nil {
			yl := int(toFloat(prop["mortgage_years_remaining"]))
			if yl < 1 {
				yl = 1
			}
			remRatio := math.Max(0, float64(yl-yearOffset)/float64(yl))
			remMortgage = mortgage * remRatio
		}

		equity := math.Max(0, grownVal-remMortgage)
		totalEquity += equity
	}
	return round2(totalEquity), round2(totalMonthlyCF)
}

func wrComputeScenarioMetrics(sc map[string]any, items []map[string]any) map[string]any {
	monthlyBills := 0.0
	annualBills := 0.0
	for _, it := range items {
		cadence := toString(it["cadence"])
		amt := toFloat(it["amount"])
		if cadence == "monthly" {
			monthlyBills += amt
		} else if cadence == "annual" {
			annualBills += amt
		}
	}
	annualMonthly := round2(annualBills / 12.0)
	totalOutgoing := round2(monthlyBills + annualMonthly)
	income := toFloat(sc["monthly_net_income"])
	draws := toFloat(sc["personal_draws_monthly"])
	disposable := round2(income - totalOutgoing)
	monthlyExtra := round2(disposable - draws)
	annualCap := round2(monthlyExtra*12.0 + toFloat(sc["annual_bonuses"]))

	retProj := wrCalcRetirementProjection(
		toFloat(sc["retirement_current_balance"]),
		toFloat(sc["retirement_monthly_contrib"]),
		12,
		int(toInt64(sc["retirement_years"])),
		toFloat(sc["retirement_return_rate"]),
		toFloat(sc["safe_withdrawal_rate"]),
	)
	gasEst := wrCalcGasBudget(
		toFloat(sc["gas_miles_per_month"]),
		toFloat(sc["gas_mpg"]),
		toFloat(sc["gas_price_per_gallon"]),
	)

	return map[string]any{
		"monthly_bills_total":       round2(monthlyBills),
		"annual_bills_total":        round2(annualBills),
		"annual_monthly_prorated":   annualMonthly,
		"total_monthly_outgoing":    totalOutgoing,
		"disposable_monthly":        disposable,
		"monthly_extra":             monthlyExtra,
		"annual_savings_capability": annualCap,
		"estimated_monthly_gas":     gasEst,
		"retirement_future_value":   toFloat(retProj["future_value"]),
		"retirement_monthly_swr":    toFloat(retProj["monthly_withdrawal"]),
	}
}

func wrBuildScenarioComputed(m map[string]any) map[string]any {
	return map[string]any{
		"monthly_outgoing":          m["monthly_bills_total"],
		"annual_prorated_monthly":   m["annual_monthly_prorated"],
		"gas_monthly":               m["estimated_monthly_gas"],
		"monthly_extra":             m["monthly_extra"],
		"annual_savings_capability": m["annual_savings_capability"],
		"retirement_future_value":   m["retirement_future_value"],
		"retirement_monthly_swr":    m["retirement_monthly_swr"],
	}
}

// ---------------------------------------------------------------------------
// 1. Assets & Physical Asset Valuations
// ---------------------------------------------------------------------------

func (d *Domain) handleListWealthAssets(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	assetAccounts, err := queryRowsMaps(ctx, d.db, `
		SELECT a.*, COALESCE(i.name, 'Manual') AS institution_name
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = TRUE AND a.is_asset = TRUE
		ORDER BY a.account_type ASC, a.name ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load asset accounts: %v", err))
		return
	}

	profileRows, err := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.asset_profiles`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load asset profiles: %v", err))
		return
	}
	profilesByAcct := make(map[int64]map[string]any, len(profileRows))
	for _, p := range profileRows {
		profilesByAcct[toInt64(p["account_id"])] = p
	}

	valRows, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM (
			SELECT v.*,
				   ROW_NUMBER() OVER (
					   PARTITION BY v.account_id
					   ORDER BY v.valuation_date DESC, v.id DESC
				   ) AS rn
			FROM fin.asset_valuations v
		) ranked
		WHERE rn <= 5
		ORDER BY account_id ASC, valuation_date DESC, id DESC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load asset valuations: %v", err))
		return
	}
	valsByAcct := make(map[int64][]map[string]any)
	for _, v := range valRows {
		delete(v, "rn")
		aid := toInt64(v["account_id"])
		valsByAcct[aid] = append(valsByAcct[aid], v)
	}

	holdingsRows, err := queryRowsMaps(ctx, d.db, `
		SELECT h.*, a.name AS account_name, a.code AS account_code
		FROM fin.holdings h
		JOIN fin.accounts a ON a.id = h.account_id
		WHERE a.is_active = TRUE AND a.is_asset = TRUE
		ORDER BY h.market_value DESC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load holdings: %v", err))
		return
	}
	holdingsByAcct := make(map[int64][]map[string]any)
	for _, h := range holdingsRows {
		aid := toInt64(h["account_id"])
		holdingsByAcct[aid] = append(holdingsByAcct[aid], h)
	}

	for _, acct := range assetAccounts {
		aid := toInt64(acct["id"])
		if prof, ok := profilesByAcct[aid]; ok {
			acct["asset_profile"] = prof
		} else {
			acct["asset_profile"] = nil
		}
		if vals, ok := valsByAcct[aid]; ok {
			acct["asset_valuations"] = vals
		} else {
			acct["asset_valuations"] = []map[string]any{}
		}
		if hs, ok := holdingsByAcct[aid]; ok {
			acct["holdings"] = hs
		} else {
			acct["holdings"] = []map[string]any{}
		}
	}

	hiddenAccounts, err := queryRowsMaps(ctx, d.db, `
		SELECT a.*, COALESCE(i.name, 'Manual') AS institution_name
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = FALSE
		ORDER BY COALESCE(i.name, 'Manual'), a.name
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load hidden accounts: %v", err))
		return
	}

	nwRows, err := queryRowsMaps(ctx, d.db, `
		SELECT account_type, current_balance, is_asset
		FROM fin.accounts
		WHERE is_active = TRUE AND include_in_net_worth = TRUE
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to compute net worth summary: %v", err))
		return
	}

	totalAssets := 0.0
	totalLiabilities := 0.0
	liquidCash := 0.0
	investments := 0.0
	physicalAssets := 0.0
	for _, row := range nwRows {
		bal := toFloat(row["current_balance"])
		atype := toString(row["account_type"])
		if toBool(row["is_asset"]) {
			totalAssets += bal
			switch atype {
			case "checking", "savings", "cash":
				liquidCash += bal
			case "investment", "retirement":
				investments += bal
			default:
				physicalAssets += bal
			}
		} else {
			totalLiabilities += math.Abs(bal)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":           assetAccounts,
		"assets":          assetAccounts,
		"holdings":        holdingsRows,
		"hidden_accounts": hiddenAccounts,
		"net_worth_summary": map[string]any{
			"total_assets":      round2(totalAssets),
			"total_liabilities": round2(totalLiabilities),
			"net_worth":         round2(totalAssets - totalLiabilities),
			"liquid_cash":       round2(liquidCash),
			"investments":       round2(investments),
			"physical_assets":   round2(physicalAssets),
		},
	})
}

func (d *Domain) handleDecodeVIN(w http.ResponseWriter, r *http.Request) {
	rawVIN := ""
	if r.Method == http.MethodGet {
		rawVIN = r.URL.Query().Get("vin")
	} else {
		var body struct {
			VIN string `json:"vin"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}
		rawVIN = body.VIN
	}

	vin := strings.ToUpper(strings.Join(strings.Fields(rawVIN), ""))
	if !wrVINRegex.MatchString(vin) {
		writeErr(w, http.StatusBadRequest, "VIN must be 11-17 alphanumeric characters (excluding I, O, Q).")
		return
	}

	reqCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	url := fmt.Sprintf("https://vpic.nhtsa.dot.gov/api/vehicles/DecodeVinValues/%s?format=json", vin)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("NHTSA VIN decode failed: %v", err))
		return
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("NHTSA VIN decode failed: %v", err))
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("NHTSA VIN decode failed: HTTP %d", resp.StatusCode))
		return
	}

	var payload struct {
		Results []map[string]any `json:"Results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&payload); err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("NHTSA VIN decode failed: %v", err))
		return
	}

	first := map[string]any{}
	if len(payload.Results) > 0 && payload.Results[0] != nil {
		first = payload.Results[0]
	}

	var year any
	rawYear := strings.TrimSpace(toString(first["ModelYear"]))
	if n, err := strconv.Atoi(rawYear); err == nil && n > 0 {
		year = n
	}
	makeStr := strings.TrimSpace(toString(first["Make"]))
	modelStr := strings.TrimSpace(toString(first["Model"]))
	trimStr := strings.TrimSpace(toString(first["Trim"]))
	if trimStr == "" {
		trimStr = strings.TrimSpace(toString(first["Trim2"]))
	}
	vehicleType := strings.TrimSpace(toString(first["VehicleType"]))
	if vehicleType == "" {
		vehicleType = strings.TrimSpace(toString(first["BodyClass"]))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"vin":          vin,
		"year":         year,
		"make":         makeStr,
		"model":        modelStr,
		"trim":         trimStr,
		"vehicle_type": vehicleType,
	})
}

type wrAssetProfileUpsert struct {
	AssetClass  string   `json:"asset_class"`
	Address     string   `json:"address"`
	ZipCode     string   `json:"zip_code"`
	Bedrooms    *int     `json:"bedrooms"`
	Bathrooms   *float64 `json:"bathrooms"`
	Sqft        *int     `json:"sqft"`
	VIN         string   `json:"vin"`
	Year        *int     `json:"year"`
	Make        string   `json:"make"`
	Model       string   `json:"model"`
	Trim        string   `json:"trim"`
	Mileage     *int     `json:"mileage"`
	Condition   string   `json:"condition"`
	AutoValuate *bool    `json:"auto_valuate"`
	Notes       string   `json:"notes"`
	// Optional unified edit fields for fin.accounts when supplied together.
	Name              *string  `json:"name"`
	Code              *string  `json:"code"`
	AccountType       *string  `json:"account_type"`
	CurrentBalance    *float64 `json:"current_balance"`
	IncludeInNetWorth *bool    `json:"include_in_net_worth"`
}

func (d *Domain) handleUpsertAssetProfile(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "account_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account_id")
		return
	}

	var body wrAssetProfileUpsert
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	assetClass := strings.TrimSpace(body.AssetClass)
	if assetClass == "" {
		assetClass = "other"
	}
	if !wrValidAssetClasses[assetClass] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid asset_class: %s", assetClass))
		return
	}

	condition := strings.TrimSpace(body.Condition)
	if condition == "" {
		condition = "good"
	}
	autoValuate := true
	if body.AutoValuate != nil {
		autoValuate = *body.AutoValuate
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existsID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM fin.accounts WHERE id = $1`, accountID).Scan(&existsID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}

	// Optional unified account updates when caller sends account fields alongside profile fields.
	acctClauses := make([]string, 0, 5)
	acctArgs := make([]any, 0, 6)
	if body.Name != nil && strings.TrimSpace(*body.Name) != "" {
		acctArgs = append(acctArgs, strings.TrimSpace(*body.Name))
		acctClauses = append(acctClauses, fmt.Sprintf("name = $%d", len(acctArgs)))
	}
	if body.Code != nil && strings.TrimSpace(*body.Code) != "" {
		acctArgs = append(acctArgs, strings.ToUpper(strings.TrimSpace(*body.Code)))
		acctClauses = append(acctClauses, fmt.Sprintf("code = $%d", len(acctArgs)))
	}
	if body.AccountType != nil && strings.TrimSpace(*body.AccountType) != "" {
		acctArgs = append(acctArgs, strings.TrimSpace(*body.AccountType))
		acctClauses = append(acctClauses, fmt.Sprintf("account_type = $%d", len(acctArgs)))
	}
	if body.CurrentBalance != nil {
		acctArgs = append(acctArgs, round2(*body.CurrentBalance))
		acctClauses = append(acctClauses, fmt.Sprintf("current_balance = $%d", len(acctArgs)))
	}
	if body.IncludeInNetWorth != nil {
		acctArgs = append(acctArgs, *body.IncludeInNetWorth)
		acctClauses = append(acctClauses, fmt.Sprintf("include_in_net_worth = $%d", len(acctArgs)))
	}
	if len(acctClauses) > 0 {
		acctClauses = append(acctClauses, "updated_at = NOW()")
		acctArgs = append(acctArgs, accountID)
		acctSQL := fmt.Sprintf("UPDATE fin.accounts SET %s WHERE id = $%d", strings.Join(acctClauses, ", "), len(acctArgs))
		if _, err := tx.Exec(ctx, acctSQL, acctArgs...); err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to update account: %v", err))
			return
		}
	}

	profile, err := wrTxQueryRowMap(ctx, tx, `
		INSERT INTO fin.asset_profiles (
			account_id, asset_class, address, zip_code, bedrooms, bathrooms, sqft,
			vin, year, make, model, trim, mileage, condition, auto_valuate, notes
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		ON CONFLICT (account_id) DO UPDATE SET
			asset_class = EXCLUDED.asset_class,
			address = EXCLUDED.address,
			zip_code = EXCLUDED.zip_code,
			bedrooms = EXCLUDED.bedrooms,
			bathrooms = EXCLUDED.bathrooms,
			sqft = EXCLUDED.sqft,
			vin = EXCLUDED.vin,
			year = EXCLUDED.year,
			make = EXCLUDED.make,
			model = EXCLUDED.model,
			trim = EXCLUDED.trim,
			mileage = EXCLUDED.mileage,
			condition = EXCLUDED.condition,
			auto_valuate = EXCLUDED.auto_valuate,
			notes = EXCLUDED.notes,
			updated_at = NOW()
		RETURNING *
	`,
		accountID,
		assetClass,
		strings.TrimSpace(body.Address),
		strings.TrimSpace(body.ZipCode),
		body.Bedrooms,
		body.Bathrooms,
		body.Sqft,
		strings.ToUpper(strings.TrimSpace(body.VIN)),
		body.Year,
		strings.TrimSpace(body.Make),
		strings.TrimSpace(body.Model),
		strings.TrimSpace(body.Trim),
		body.Mileage,
		condition,
		autoValuate,
		strings.TrimSpace(body.Notes),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to save asset profile: %v", err))
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Commit failed: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"profile": profile})
}

func (d *Domain) handleValuateAsset(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "account_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account_id")
		return
	}

	result, err := d.runAssetValuation(r.Context(), accountID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"valuation": result,
	})
}

func (d *Domain) handleApplyAssetValuationByID(w http.ResponseWriter, r *http.Request) {
	valID, err := pathInt64(r, "val_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid val_id")
		return
	}
	d.applyAssetValuation(w, r.Context(), valID)
}

func (d *Domain) handleApplyAssetValuationByAccount(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "account_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account_id")
		return
	}

	var body struct {
		ValuationID *int64 `json:"valuation_id"`
	}
	if r.Body != nil {
		_ = decodeJSON(r, &body)
	}

	ctx := r.Context()
	var valID int64
	if body.ValuationID != nil && *body.ValuationID > 0 {
		err = d.db.QueryRow(ctx,
			`SELECT id FROM fin.asset_valuations WHERE id = $1 AND account_id = $2`,
			*body.ValuationID, accountID,
		).Scan(&valID)
	} else {
		err = d.db.QueryRow(ctx, `
			SELECT id FROM fin.asset_valuations
			WHERE account_id = $1
			ORDER BY (status = 'needs_review') DESC, valuation_date DESC, id DESC
			LIMIT 1
		`, accountID).Scan(&valID)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Asset valuation not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}

	d.applyAssetValuation(w, ctx, valID)
}

func (d *Domain) applyAssetValuation(w http.ResponseWriter, ctx context.Context, valID int64) {
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	valRow, err := wrTxQueryRowMap(ctx, tx, `SELECT * FROM fin.asset_valuations WHERE id = $1`, valID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Asset valuation not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}

	accountID := toInt64(valRow["account_id"])
	estVal := round2(toFloat(valRow["estimated_value"]))
	valDate := parseDateOrToday(toString(valRow["valuation_date"]))

	acct, err := wrTxQueryRowMap(ctx, tx, `
		UPDATE fin.accounts
		SET current_balance = $1, updated_at = NOW()
		WHERE id = $2
		RETURNING *
	`, estVal, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to update account balance: %v", err))
		return
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
		VALUES ($1, $2, $3, 'valuation')
		ON CONFLICT (account_id, snapshot_date)
		DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
	`, accountID, valDate, estVal); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to snapshot balance: %v", err))
		return
	}

	updatedVal, err := wrTxQueryRowMap(ctx, tx, `
		UPDATE fin.asset_valuations
		SET status = 'applied'
		WHERE id = $1
		RETURNING *
	`, valID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to update valuation status: %v", err))
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE fin.asset_profiles
		SET last_valuated_at = NOW(), updated_at = NOW()
		WHERE account_id = $1
	`, accountID); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to update asset profile: %v", err))
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Commit failed: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"valuation": updatedVal,
		"account":   acct,
	})
}

// ---------------------------------------------------------------------------
// 2. Debts, Profiles, Manual Reconcile & Auto-Amortization
// ---------------------------------------------------------------------------

func (d *Domain) handleListWealthDebts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	debtAccounts, err := queryRowsMaps(ctx, d.db, `
		SELECT a.*, COALESCE(i.name, 'Manual') AS institution_name
		FROM fin.accounts a
		LEFT JOIN fin.institutions i ON i.id = a.institution_id
		WHERE a.is_active = TRUE AND a.is_asset = FALSE
		ORDER BY a.account_type ASC, a.name ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load debt accounts: %v", err))
		return
	}

	profileRows, err := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.debt_profiles`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load debt profiles: %v", err))
		return
	}
	profilesByAcct := make(map[int64]map[string]any, len(profileRows))
	for _, p := range profileRows {
		profilesByAcct[toInt64(p["account_id"])] = p
	}

	recRows, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM (
			SELECT r.*,
				   ROW_NUMBER() OVER (
					   PARTITION BY r.account_id
					   ORDER BY r.reconcile_date DESC, r.id DESC
				   ) AS rn
			FROM fin.debt_reconciliations r
		) ranked
		WHERE rn <= 10
		ORDER BY account_id ASC, reconcile_date DESC, id DESC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load debt reconciliations: %v", err))
		return
	}
	recsByAcct := make(map[int64][]map[string]any)
	for _, rec := range recRows {
		delete(rec, "rn")
		aid := toInt64(rec["account_id"])
		recsByAcct[aid] = append(recsByAcct[aid], rec)
	}

	totalDebt := 0.0
	monthlyInterestEst := 0.0
	weightedAPRNum := 0.0

	for _, acct := range debtAccounts {
		aid := toInt64(acct["id"])
		prof, hasProf := profilesByAcct[aid]
		if hasProf {
			acct["debt_profile"] = prof
		} else {
			acct["debt_profile"] = nil
		}
		if recs, ok := recsByAcct[aid]; ok {
			acct["reconciliations"] = recs
		} else {
			acct["reconciliations"] = []map[string]any{}
		}

		bal := round2(math.Abs(toFloat(acct["current_balance"])))
		rawAPR := 0.0
		if hasProf && prof["apr"] != nil {
			rawAPR = toFloat(prof["apr"])
		} else if acct["interest_rate"] != nil {
			rawAPR = toFloat(acct["interest_rate"])
		}

		var aprDec, aprPct float64
		if rawAPR > 0 && rawAPR <= 1.0 {
			aprDec = rawAPR
			aprPct = rawAPR * 100.0
		} else {
			aprPct = math.Max(0, rawAPR)
			aprDec = aprPct / 100.0
		}

		estMoInt := round2(bal * aprDec / 12.0)
		acct["balance_abs"] = bal
		acct["effective_apr_pct"] = round2(aprPct)
		acct["monthly_interest_est"] = estMoInt

		totalDebt += bal
		monthlyInterestEst += estMoInt
		weightedAPRNum += bal * aprPct
	}

	weightedAPR := 0.0
	if totalDebt > 0 {
		weightedAPR = round2(weightedAPRNum / totalDebt)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items": debtAccounts,
		"debts": debtAccounts,
		"summary": map[string]any{
			"total_debt":           round2(totalDebt),
			"monthly_interest_est": round2(monthlyInterestEst),
			"weighted_apr":         weightedAPR,
			"debt_count":           len(debtAccounts),
		},
	})
}

type wrDebtProfileUpsert struct {
	APR                 *float64 `json:"apr"`
	InterestRate        *float64 `json:"interest_rate"`
	ScheduledPayment    *float64 `json:"scheduled_payment"`
	MinimumPayment      *float64 `json:"minimum_payment"`
	OriginalPrincipal   *float64 `json:"original_principal"`
	EscrowMonthly       float64  `json:"escrow_monthly"`
	PMIMonthly          float64  `json:"pmi_monthly"`
	EscrowBalance       *float64 `json:"escrow_balance"`
	PropertyTaxMonthly  float64  `json:"property_tax_monthly"`
	InsuranceMonthly    float64  `json:"insurance_monthly"`
	PayoffDate          *string  `json:"payoff_date"`
	PayoffTargetDate    *string  `json:"payoff_target_date"`
	PaymentMatchPattern string   `json:"payment_match_pattern"`
	AutoAmortize        bool     `json:"auto_amortize"`
	TaxInterestCategory string   `json:"tax_interest_category"`
	Notes               string   `json:"notes"`
}

func (d *Domain) handleUpsertDebtProfile(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "account_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account_id")
		return
	}

	var body wrDebtProfileUpsert
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	taxCat := strings.TrimSpace(body.TaxInterestCategory)
	if taxCat == "" {
		taxCat = "none"
	}
	if !wrValidTaxInterestCats[taxCat] {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("Invalid tax_interest_category: %s", taxCat))
		return
	}

	aprVal := 0.0
	if body.APR != nil {
		aprVal = *body.APR
	} else if body.InterestRate != nil {
		aprVal = *body.InterestRate
	}
	if aprVal < 0 {
		aprVal = 0
	}
	if aprVal > 99.9999 {
		aprVal = 99.9999
	}
	aprVal = round4(aprVal)

	schedPayment := 0.0
	if body.ScheduledPayment != nil {
		schedPayment = *body.ScheduledPayment
	} else if body.MinimumPayment != nil {
		schedPayment = *body.MinimumPayment
	}

	payoffRaw := body.PayoffDate
	if payoffRaw == nil || strings.TrimSpace(*payoffRaw) == "" {
		payoffRaw = body.PayoffTargetDate
	}
	payoffDate := parseDatePtr(payoffRaw)

	var escrowBal any
	if body.EscrowBalance != nil {
		escrowBal = round2(*body.EscrowBalance)
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existsID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM fin.accounts WHERE id = $1`, accountID).Scan(&existsID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}

	profile, err := wrTxQueryRowMap(ctx, tx, `
		INSERT INTO fin.debt_profiles (
			account_id, apr, scheduled_payment,
			escrow_monthly, pmi_monthly, escrow_balance,
			property_tax_monthly, insurance_monthly,
			payoff_date, payment_match_pattern, auto_amortize,
			tax_interest_category, notes
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (account_id) DO UPDATE SET
			apr = EXCLUDED.apr,
			scheduled_payment = EXCLUDED.scheduled_payment,
			escrow_monthly = EXCLUDED.escrow_monthly,
			pmi_monthly = EXCLUDED.pmi_monthly,
			escrow_balance = EXCLUDED.escrow_balance,
			property_tax_monthly = EXCLUDED.property_tax_monthly,
			insurance_monthly = EXCLUDED.insurance_monthly,
			payoff_date = EXCLUDED.payoff_date,
			payment_match_pattern = EXCLUDED.payment_match_pattern,
			auto_amortize = EXCLUDED.auto_amortize,
			tax_interest_category = EXCLUDED.tax_interest_category,
			notes = EXCLUDED.notes,
			updated_at = NOW()
		RETURNING *
	`,
		accountID,
		aprVal,
		round2(schedPayment),
		round2(math.Max(0, body.EscrowMonthly)),
		round2(math.Max(0, body.PMIMonthly)),
		escrowBal,
		round2(math.Max(0, body.PropertyTaxMonthly)),
		round2(math.Max(0, body.InsuranceMonthly)),
		payoffDate,
		strings.TrimSpace(body.PaymentMatchPattern),
		body.AutoAmortize,
		taxCat,
		strings.TrimSpace(body.Notes),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to save debt profile: %v", err))
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE fin.accounts
		SET interest_rate = $1, updated_at = NOW()
		WHERE id = $2
	`, aprVal, accountID); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to sync account APR: %v", err))
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Commit failed: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"profile": profile})
}

func (d *Domain) handleReconcileDebt(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "account_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account_id")
		return
	}

	var body struct {
		NewBalance    *float64 `json:"new_balance"`
		ReconcileDate *string  `json:"reconcile_date"`
		Notes         string   `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if body.NewBalance == nil {
		writeErr(w, http.StatusBadRequest, "new_balance is required")
		return
	}

	recDate := wrTodayUTC()
	if body.ReconcileDate != nil && strings.TrimSpace(*body.ReconcileDate) != "" {
		recDate = parseDateOrToday(*body.ReconcileDate)
	}
	newBal := round2(math.Abs(*body.NewBalance))

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	acct, err := wrTxQueryRowMap(ctx, tx, `SELECT * FROM fin.accounts WHERE id = $1`, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}

	prevBal := round2(math.Abs(toFloat(acct["current_balance"])))
	principalDiff := round2(prevBal - newBal)

	updatedAcct, err := wrTxQueryRowMap(ctx, tx, `
		UPDATE fin.accounts
		SET current_balance = $1, updated_at = NOW()
		WHERE id = $2
		RETURNING *
	`, newBal, accountID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to update balance: %v", err))
		return
	}

	rec, err := wrTxQueryRowMap(ctx, tx, `
		INSERT INTO fin.debt_reconciliations (
			account_id, reconcile_date, kind, previous_balance, new_balance,
			principal_paid, notes
		)
		VALUES ($1, $2, 'manual_reconcile', $3, $4, $5, $6)
		RETURNING *
	`, accountID, recDate, prevBal, newBal, principalDiff, strings.TrimSpace(body.Notes))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to log reconciliation: %v", err))
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE fin.debt_profiles
		SET last_reconciled_at = NOW(), updated_at = NOW()
		WHERE account_id = $1
	`, accountID); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to update debt profile: %v", err))
		return
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
		VALUES ($1, $2, $3, 'manual')
		ON CONFLICT (account_id, snapshot_date)
		DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
	`, accountID, recDate, newBal); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to snapshot balance: %v", err))
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Commit failed: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"account":        updatedAcct,
		"reconciliation": rec,
	})
}

func (d *Domain) handleRunAllDebtAmortization(w http.ResponseWriter, r *http.Request) {
	res, err := d.runDebtAutoAmortization(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Auto-amortization failed: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (d *Domain) handleAmortizeSingleDebt(w http.ResponseWriter, r *http.Request) {
	accountID, err := pathInt64(r, "account_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid account_id")
		return
	}

	ctx := r.Context()
	var existsID int64
	if err := d.db.QueryRow(ctx, `SELECT id FROM fin.accounts WHERE id = $1`, accountID).Scan(&existsID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Account not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}

	res, err := d.amortizeSingleDebt(ctx, accountID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Amortization failed: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// amortizeSingleDebt mirrors budget/services/reconciler.py:auto_amortize_debts(conn, account_id)
// with PITI (escrow + PMI) deduction before principal/interest split.
func (d *Domain) amortizeSingleDebt(ctx context.Context, accountID int64) (map[string]any, error) {
	tx, err := d.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	profiles, err := wrTxQueryRowsMaps(ctx, tx, `
		SELECT
			dp.id AS profile_id,
			dp.account_id,
			dp.apr,
			dp.escrow_monthly,
			dp.pmi_monthly,
			dp.escrow_balance,
			dp.payment_match_pattern,
			dp.last_amortized_tx_id,
			dp.last_amortized_date,
			a.name AS account_name,
			a.current_balance
		FROM fin.debt_profiles dp
		JOIN fin.accounts a ON a.id = dp.account_id
		WHERE dp.auto_amortize = TRUE
		  AND a.is_active = TRUE
		  AND TRIM(dp.payment_match_pattern) <> ''
		  AND dp.account_id = $1
		ORDER BY dp.account_id ASC
	`, accountID)
	if err != nil {
		return nil, err
	}

	appliedEvents := make([]map[string]any, 0)
	for _, dp := range profiles {
		debtAccountID := toInt64(dp["account_id"])
		profileID := toInt64(dp["profile_id"])
		pattern := strings.TrimSpace(toString(dp["payment_match_pattern"]))
		if pattern == "" {
			continue
		}

		annualRate := wrNormalizeRate(dp["apr"], 0)
		escrowMonthly := round2(math.Max(0, toFloat(dp["escrow_monthly"])))
		pmiMonthly := round2(math.Max(0, toFloat(dp["pmi_monthly"])))
		escrowPMITotal := round2(escrowMonthly + pmiMonthly)

		var escrowBalance *float64
		if dp["escrow_balance"] != nil {
			v := round2(toFloat(dp["escrow_balance"]))
			escrowBalance = &v
		}

		balance := round2(math.Abs(toFloat(dp["current_balance"])))
		cutoffDate := time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)
		if rawCutoff := strings.TrimSpace(toString(dp["last_amortized_date"])); len(rawCutoff) >= 10 {
			if parsed, err := time.Parse("2006-01-02", rawCutoff[:10]); err == nil {
				cutoffDate = parsed
			}
		}

		txs, err := wrTxQueryRowsMaps(ctx, tx, `
			SELECT t.id, t.posted_date, t.amount, t.merchant_name, t.description
			FROM fin.transactions t
			JOIN fin.accounts a ON a.id = t.account_id
			WHERE a.is_active = TRUE
			  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
			  AND t.account_id <> $1
			  AND t.amount < 0
			  AND t.posted_date > $2
			  AND NOT EXISTS (
				  SELECT 1 FROM fin.debt_reconciliations dr
				  WHERE dr.transaction_id = t.id
			  )
			ORDER BY t.posted_date ASC, t.id ASC
		`, debtAccountID, cutoffDate)
		if err != nil {
			return nil, err
		}

		var lastTxID any = dp["last_amortized_tx_id"]
		var lastDate any = parseDatePtr(wrStrPtrIfNonEmpty(toString(dp["last_amortized_date"])))
		debtChanged := false

		for _, row := range txs {
			txText := strings.TrimSpace(toString(row["merchant_name"]) + " " + toString(row["description"]))
			if !wrPatternMatches(pattern, txText) {
				continue
			}

			payment := round2(math.Abs(toFloat(row["amount"])))
			if payment <= 0 {
				continue
			}

			prevBalance := balance
			escrowPortion := round2(math.Min(payment, escrowPMITotal))
			piPayment := round2(math.Max(0, payment-escrowPortion))
			monthlyInterest := round2(prevBalance * annualRate / 12.0)
			principal := round2(math.Max(0, piPayment-monthlyInterest))
			newBalance := round2(math.Max(0, prevBalance-principal))
			if escrowBalance != nil && escrowMonthly > 0 {
				nextEsc := round2(*escrowBalance + math.Min(payment, escrowMonthly))
				escrowBalance = &nextEsc
			}

			txID := toInt64(row["id"])
			recDate := parseDateOrToday(toString(row["posted_date"]))
			label := strings.TrimSpace(toString(row["merchant_name"]))
			if label == "" {
				label = strings.TrimSpace(toString(row["description"]))
			}
			if label == "" {
				label = "Ledger payment"
			}
			if len(label) > 120 {
				label = label[:120]
			}

			var escrowPaidArg any
			if escrowPortion > 0 {
				escrowPaidArg = escrowPortion
			}

			if _, err := tx.Exec(ctx, `
				INSERT INTO fin.debt_reconciliations (
					account_id, reconcile_date, kind, previous_balance, new_balance,
					payment_amount, principal_paid, interest_paid, escrow_paid, transaction_id, notes
				)
				VALUES ($1, $2, 'auto_payment', $3, $4, $5, $6, $7, $8, $9, $10)
			`,
				debtAccountID,
				recDate,
				prevBalance,
				newBalance,
				payment,
				principal,
				monthlyInterest,
				escrowPaidArg,
				txID,
				"Auto-amortized from "+label,
			); err != nil {
				return nil, err
			}

			if _, err := tx.Exec(ctx, `
				INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
				VALUES ($1, $2, $3, 'auto_amortize')
				ON CONFLICT (account_id, snapshot_date)
				DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
			`, debtAccountID, recDate, newBalance); err != nil {
				return nil, err
			}

			balance = newBalance
			lastTxID = txID
			lastDate = recDate
			debtChanged = true
			appliedEvents = append(appliedEvents, map[string]any{
				"account_id":       debtAccountID,
				"account_name":     toString(dp["account_name"]),
				"transaction_id":   txID,
				"reconcile_date":   recDate.Format("2006-01-02"),
				"previous_balance": prevBalance,
				"new_balance":      newBalance,
				"payment_amount":   payment,
				"principal_paid":   principal,
				"interest_paid":    monthlyInterest,
				"escrow_paid":      escrowPortion,
			})
		}

		if debtChanged {
			if _, err := tx.Exec(ctx, `
				UPDATE fin.accounts
				SET current_balance = $1, updated_at = NOW()
				WHERE id = $2
			`, balance, debtAccountID); err != nil {
				return nil, err
			}

			var escBalArg any
			if escrowBalance != nil {
				escBalArg = *escrowBalance
			}
			if _, err := tx.Exec(ctx, `
				UPDATE fin.debt_profiles
				SET last_amortized_tx_id = $1,
					last_amortized_date = $2,
					escrow_balance = COALESCE($3, escrow_balance),
					updated_at = NOW()
				WHERE id = $4
			`, lastTxID, lastDate, escBalArg, profileID); err != nil {
				return nil, err
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return map[string]any{
		"debts_checked":    len(profiles),
		"payments_applied": len(appliedEvents),
		"events":           appliedEvents,
	}, nil
}

func wrStrPtrIfNonEmpty(s string) *string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return &t
}

// ---------------------------------------------------------------------------
// 3. Scenarios & Legacy Income Source Routes
// ---------------------------------------------------------------------------

type wrScenarioItemIn struct {
	Name         string  `json:"name"`
	Cadence      string  `json:"cadence"`
	Amount       float64 `json:"amount"`
	AccountLabel string  `json:"account_label"`
	CategoryName string  `json:"category_name"`
	Notes        string  `json:"notes"`
}

func (d *Domain) handleListScenarios(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	rawScenarios, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.budget_scenarios
		ORDER BY is_baseline DESC, updated_at DESC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load scenarios: %v", err))
		return
	}

	scenarios := make([]map[string]any, 0, len(rawScenarios))
	for _, sc := range rawScenarios {
		items, err := queryRowsMaps(ctx, d.db, `
			SELECT * FROM fin.scenario_items
			WHERE scenario_id = $1
			ORDER BY cadence DESC, id ASC
		`, toInt64(sc["id"]))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load scenario items: %v", err))
			return
		}
		sc["items"] = items
		m := wrComputeScenarioMetrics(sc, items)
		sc["metrics"] = m
		sc["computed"] = wrBuildScenarioComputed(m)
		scenarios = append(scenarios, sc)
	}

	incomes, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.income_sources
		WHERE is_active = TRUE
		ORDER BY earner_name, id
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load income sources: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":          scenarios,
		"scenarios":      scenarios,
		"income_sources": incomes,
	})
}

func (d *Domain) handleCreateScenario(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name                     string             `json:"name"`
		Description              string             `json:"description"`
		IsBaseline               bool               `json:"is_baseline"`
		CloneFromID              *int64             `json:"clone_from_id"`
		MonthlyNetIncome         *float64           `json:"monthly_net_income"`
		AnnualBonuses            *float64           `json:"annual_bonuses"`
		PersonalDrawsMonthly     *float64           `json:"personal_draws_monthly"`
		RetirementCurrentBalance *float64           `json:"retirement_current_balance"`
		RetirementMonthlyContrib *float64           `json:"retirement_monthly_contrib"`
		RetirementYears          *int               `json:"retirement_years"`
		RetirementReturnRate     *float64           `json:"retirement_return_rate"`
		SafeWithdrawalRate       *float64           `json:"safe_withdrawal_rate"`
		GasMilesPerMonth         *float64           `json:"gas_miles_per_month"`
		GasMPG                   *float64           `json:"gas_mpg"`
		GasPricePerGallon        *float64           `json:"gas_price_per_gallon"`
		Items                    []wrScenarioItemIn `json:"items"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > 120 {
		writeErr(w, http.StatusBadRequest, "Scenario name must be 1-120 characters")
		return
	}

	monthlyNetIncome := 0.0
	annualBonuses := 0.0
	personalDraws := 0.0
	retCurrentBal := 0.0
	retMonthlyContrib := 0.0
	retYears := 20
	retReturnRate := 0.08
	swr := 0.04
	gasMiles := 1000.0
	gasMPG := 20.0
	gasPrice := 3.75

	itemsToInsert := make([]wrScenarioItemIn, len(body.Items))
	copy(itemsToInsert, body.Items)

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if body.CloneFromID != nil {
		src, err := wrTxQueryRowMap(ctx, tx, `SELECT * FROM fin.budget_scenarios WHERE id = $1`, *body.CloneFromID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeErr(w, http.StatusNotFound, "Source scenario not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
			return
		}
		monthlyNetIncome = toFloat(src["monthly_net_income"])
		annualBonuses = toFloat(src["annual_bonuses"])
		personalDraws = toFloat(src["personal_draws_monthly"])
		retCurrentBal = toFloat(src["retirement_current_balance"])
		retMonthlyContrib = toFloat(src["retirement_monthly_contrib"])
		retYears = int(toInt64(src["retirement_years"]))
		retReturnRate = toFloat(src["retirement_return_rate"])
		swr = toFloat(src["safe_withdrawal_rate"])
		gasMiles = toFloat(src["gas_miles_per_month"])
		gasMPG = toFloat(src["gas_mpg"])
		gasPrice = toFloat(src["gas_price_per_gallon"])

		if len(itemsToInsert) == 0 {
			srcItems, err := wrTxQueryRowsMaps(ctx, tx, `SELECT * FROM fin.scenario_items WHERE scenario_id = $1`, *body.CloneFromID)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to clone items: %v", err))
				return
			}
			for _, it := range srcItems {
				itemsToInsert = append(itemsToInsert, wrScenarioItemIn{
					Name:         toString(it["name"]),
					Cadence:      toString(it["cadence"]),
					Amount:       toFloat(it["amount"]),
					AccountLabel: toString(it["account_label"]),
					CategoryName: toString(it["category_name"]),
					Notes:        toString(it["notes"]),
				})
			}
		}
	}

	if body.MonthlyNetIncome != nil {
		monthlyNetIncome = *body.MonthlyNetIncome
	}
	if body.AnnualBonuses != nil {
		annualBonuses = *body.AnnualBonuses
	}
	if body.PersonalDrawsMonthly != nil {
		personalDraws = *body.PersonalDrawsMonthly
	}
	if body.RetirementCurrentBalance != nil {
		retCurrentBal = *body.RetirementCurrentBalance
	}
	if body.RetirementMonthlyContrib != nil {
		retMonthlyContrib = *body.RetirementMonthlyContrib
	}
	if body.RetirementYears != nil {
		retYears = *body.RetirementYears
	}
	if body.RetirementReturnRate != nil {
		retReturnRate = *body.RetirementReturnRate
	}
	if body.SafeWithdrawalRate != nil {
		swr = *body.SafeWithdrawalRate
	}
	if body.GasMilesPerMonth != nil {
		gasMiles = *body.GasMilesPerMonth
	}
	if body.GasMPG != nil {
		gasMPG = *body.GasMPG
	}
	if body.GasPricePerGallon != nil {
		gasPrice = *body.GasPricePerGallon
	}

	if body.IsBaseline {
		if _, err := tx.Exec(ctx, `UPDATE fin.budget_scenarios SET is_baseline = FALSE WHERE is_baseline = TRUE`); err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to reset baseline: %v", err))
			return
		}
	}

	sc, err := wrTxQueryRowMap(ctx, tx, `
		INSERT INTO fin.budget_scenarios (
			name, description, is_baseline, monthly_net_income, annual_bonuses,
			personal_draws_monthly, retirement_current_balance, retirement_monthly_contrib,
			retirement_years, retirement_return_rate, safe_withdrawal_rate,
			gas_miles_per_month, gas_mpg, gas_price_per_gallon
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		RETURNING *
	`,
		name,
		strings.TrimSpace(body.Description),
		body.IsBaseline,
		round2(monthlyNetIncome),
		round2(annualBonuses),
		round2(personalDraws),
		round2(retCurrentBal),
		round2(retMonthlyContrib),
		retYears,
		round4(retReturnRate),
		round4(swr),
		round2(gasMiles),
		round2(gasMPG),
		gasPrice,
	)
	if err != nil {
		if wrIsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, "A scenario with that name already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to create scenario: %v", err))
		return
	}

	scID := toInt64(sc["id"])
	savedItems := make([]map[string]any, 0, len(itemsToInsert))
	for _, it := range itemsToInsert {
		cadence := strings.TrimSpace(it.Cadence)
		if cadence == "" {
			cadence = "monthly"
		}
		saved, err := wrTxQueryRowMap(ctx, tx, `
			INSERT INTO fin.scenario_items (scenario_id, name, cadence, amount, account_label, category_name, notes)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING *
		`,
			scID,
			strings.TrimSpace(it.Name),
			cadence,
			round2(it.Amount),
			it.AccountLabel,
			it.CategoryName,
			it.Notes,
		)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to create scenario item: %v", err))
			return
		}
		savedItems = append(savedItems, saved)
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Commit failed: %v", err))
		return
	}

	sc["items"] = savedItems
	m := wrComputeScenarioMetrics(sc, savedItems)
	sc["metrics"] = m
	sc["computed"] = wrBuildScenarioComputed(m)
	writeJSON(w, http.StatusCreated, map[string]any{"scenario": sc})
}

func (d *Domain) handleUpdateScenario(w http.ResponseWriter, r *http.Request) {
	scenarioID, err := pathInt64(r, "scenario_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid scenario_id")
		return
	}

	var body struct {
		Name                     *string             `json:"name"`
		Description              *string             `json:"description"`
		IsBaseline               *bool               `json:"is_baseline"`
		MonthlyNetIncome         *float64            `json:"monthly_net_income"`
		AnnualBonuses            *float64            `json:"annual_bonuses"`
		PersonalDrawsMonthly     *float64            `json:"personal_draws_monthly"`
		RetirementCurrentBalance *float64            `json:"retirement_current_balance"`
		RetirementMonthlyContrib *float64            `json:"retirement_monthly_contrib"`
		RetirementYears          *int                `json:"retirement_years"`
		RetirementReturnRate     *float64            `json:"retirement_return_rate"`
		SafeWithdrawalRate       *float64            `json:"safe_withdrawal_rate"`
		GasMilesPerMonth         *float64            `json:"gas_miles_per_month"`
		GasMPG                   *float64            `json:"gas_mpg"`
		GasPricePerGallon        *float64            `json:"gas_price_per_gallon"`
		Items                    *[]wrScenarioItemIn `json:"items"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	clauses := make([]string, 0, 15)
	args := make([]any, 0, 16)
	addCol := func(col string, val any) {
		args = append(args, val)
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, len(args)))
	}

	if body.Name != nil {
		addCol("name", strings.TrimSpace(*body.Name))
	}
	if body.Description != nil {
		addCol("description", strings.TrimSpace(*body.Description))
	}
	if body.IsBaseline != nil {
		addCol("is_baseline", *body.IsBaseline)
	}
	if body.MonthlyNetIncome != nil {
		addCol("monthly_net_income", round2(*body.MonthlyNetIncome))
	}
	if body.AnnualBonuses != nil {
		addCol("annual_bonuses", round2(*body.AnnualBonuses))
	}
	if body.PersonalDrawsMonthly != nil {
		addCol("personal_draws_monthly", round2(*body.PersonalDrawsMonthly))
	}
	if body.RetirementCurrentBalance != nil {
		addCol("retirement_current_balance", round2(*body.RetirementCurrentBalance))
	}
	if body.RetirementMonthlyContrib != nil {
		addCol("retirement_monthly_contrib", round2(*body.RetirementMonthlyContrib))
	}
	if body.RetirementYears != nil {
		addCol("retirement_years", *body.RetirementYears)
	}
	if body.RetirementReturnRate != nil {
		addCol("retirement_return_rate", round4(*body.RetirementReturnRate))
	}
	if body.SafeWithdrawalRate != nil {
		addCol("safe_withdrawal_rate", round4(*body.SafeWithdrawalRate))
	}
	if body.GasMilesPerMonth != nil {
		addCol("gas_miles_per_month", round2(*body.GasMilesPerMonth))
	}
	if body.GasMPG != nil {
		addCol("gas_mpg", round2(*body.GasMPG))
	}
	if body.GasPricePerGallon != nil {
		addCol("gas_price_per_gallon", *body.GasPricePerGallon)
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if body.IsBaseline != nil && *body.IsBaseline {
		if _, err := tx.Exec(ctx, `UPDATE fin.budget_scenarios SET is_baseline = FALSE WHERE is_baseline = TRUE`); err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to reset baseline: %v", err))
			return
		}
	}

	var sc map[string]any
	if len(clauses) > 0 {
		clauses = append(clauses, "updated_at = NOW()")
		args = append(args, scenarioID)
		query := fmt.Sprintf("UPDATE fin.budget_scenarios SET %s WHERE id = $%d RETURNING *", strings.Join(clauses, ", "), len(args))
		sc, err = wrTxQueryRowMap(ctx, tx, query, args...)
	} else {
		sc, err = wrTxQueryRowMap(ctx, tx, `SELECT * FROM fin.budget_scenarios WHERE id = $1`, scenarioID)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Scenario not found")
			return
		}
		if wrIsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, "A scenario with that name already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to update scenario: %v", err))
		return
	}

	if body.Items != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM fin.scenario_items WHERE scenario_id = $1`, scenarioID); err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to replace scenario items: %v", err))
			return
		}
		for _, it := range *body.Items {
			cadence := strings.TrimSpace(it.Cadence)
			if cadence == "" {
				cadence = "monthly"
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO fin.scenario_items (scenario_id, name, cadence, amount, account_label, category_name, notes)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
			`,
				scenarioID,
				strings.TrimSpace(it.Name),
				cadence,
				round2(it.Amount),
				it.AccountLabel,
				it.CategoryName,
				it.Notes,
			); err != nil {
				writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to insert scenario item: %v", err))
				return
			}
		}
	}

	items, err := wrTxQueryRowsMaps(ctx, tx, `SELECT * FROM fin.scenario_items WHERE scenario_id = $1 ORDER BY id`, scenarioID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to reload scenario items: %v", err))
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Commit failed: %v", err))
		return
	}

	sc["items"] = items
	m := wrComputeScenarioMetrics(sc, items)
	sc["metrics"] = m
	sc["computed"] = wrBuildScenarioComputed(m)
	writeJSON(w, http.StatusOK, map[string]any{"scenario": sc})
}

func (d *Domain) handleDeleteScenario(w http.ResponseWriter, r *http.Request) {
	scenarioID, err := pathInt64(r, "scenario_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid scenario_id")
		return
	}

	var deletedID int64
	err = d.db.QueryRow(r.Context(), `DELETE FROM fin.budget_scenarios WHERE id = $1 RETURNING id`, scenarioID).Scan(&deletedID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Scenario not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to delete scenario: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) handleCreateIncome(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EarnerName                   string   `json:"earner_name"`
		SourceName                   string   `json:"source_name"`
		PayCadence                   string   `json:"pay_cadence"`
		NetPerPaycheck               float64  `json:"net_per_paycheck"`
		GrossAnnual                  *float64 `json:"gross_annual"`
		AnnualBonus                  float64  `json:"annual_bonus"`
		RetirementContribPerPaycheck float64  `json:"retirement_contrib_per_paycheck"`
		EmployerMatchPerPaycheck     float64  `json:"employer_match_per_paycheck"`
		Notes                        string   `json:"notes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	earner := strings.TrimSpace(body.EarnerName)
	source := strings.TrimSpace(body.SourceName)
	if earner == "" || source == "" {
		writeErr(w, http.StatusBadRequest, "earner_name and source_name are required")
		return
	}
	cadence := strings.TrimSpace(body.PayCadence)
	if cadence == "" {
		cadence = "semi_monthly"
	}

	var grossArg any
	if body.GrossAnnual != nil {
		grossArg = round2(*body.GrossAnnual)
	}

	inc, err := queryRowMap(r.Context(), d.db, `
		INSERT INTO fin.income_sources (
			earner_name, source_name, pay_cadence, net_per_paycheck, gross_annual,
			annual_bonus, retirement_contrib_per_paycheck, employer_match_per_paycheck, notes
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING *
	`,
		earner,
		source,
		cadence,
		round2(body.NetPerPaycheck),
		grossArg,
		round2(body.AnnualBonus),
		round2(body.RetirementContribPerPaycheck),
		round2(body.EmployerMatchPerPaycheck),
		strings.TrimSpace(body.Notes),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to create income source: %v", err))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"income": inc})
}

func (d *Domain) handleDeleteIncome(w http.ResponseWriter, r *http.Request) {
	incomeID, err := pathInt64(r, "income_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid income_id")
		return
	}

	var deletedID int64
	err = d.db.QueryRow(r.Context(), `
		UPDATE fin.income_sources SET is_active = FALSE WHERE id = $1 RETURNING id
	`, incomeID).Scan(&deletedID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Income source not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to delete income source: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------------------------------------------------------------------
// 4. Planning Calculators & Live Freddie Mac PMMS Mortgage Rates
// ---------------------------------------------------------------------------

func (d *Domain) handleCalcRetirement(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CurrentBalance     *float64 `json:"current_balance"`
		ContribPerPeriod   *float64 `json:"contrib_per_period"`
		PeriodsPerYear     *int     `json:"periods_per_year"`
		Years              *int     `json:"years"`
		AnnualReturnRate   *float64 `json:"annual_return_rate"`
		SafeWithdrawalRate *float64 `json:"safe_withdrawal_rate"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	curBal := 100000.0
	if body.CurrentBalance != nil {
		curBal = *body.CurrentBalance
	}
	contrib := 1000.0
	if body.ContribPerPeriod != nil {
		contrib = *body.ContribPerPeriod
	}
	ppy := 24
	if body.PeriodsPerYear != nil {
		ppy = *body.PeriodsPerYear
	}
	yrs := 20
	if body.Years != nil {
		yrs = *body.Years
	}
	annRet := 0.08
	if body.AnnualReturnRate != nil {
		annRet = *body.AnnualReturnRate
	}
	swr := 0.04
	if body.SafeWithdrawalRate != nil {
		swr = *body.SafeWithdrawalRate
	}

	res := wrCalcRetirementProjection(curBal, contrib, ppy, yrs, annRet, swr)
	writeJSON(w, http.StatusOK, res)
}

func (d *Domain) handleGetMortgageRates(w http.ResponseWriter, r *http.Request) {
	now := time.Now()

	wrMortgageRateMu.Lock()
	if wrMortgageRateCached != nil && now.Sub(wrMortgageRateAt) < wrMortgageRateCacheTTL {
		cached := wrMortgageRateCached
		wrMortgageRateMu.Unlock()
		writeJSON(w, http.StatusOK, cached)
		return
	}
	stale := wrMortgageRateCached
	wrMortgageRateMu.Unlock()

	reqCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, wrFreddieMacPMMSURL, nil)
	if err == nil {
		req.Header.Set("User-Agent", "Mozilla/5.0")
	}

	payload, fetchErr := func() (map[string]any, error) {
		if err != nil {
			return nil, err
		}
		resp, err := d.httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return nil, err
		}
		rawLines := strings.Split(string(rawBytes), "\n")
		nonEmpty := make([]string, 0, len(rawLines))
		for _, ln := range rawLines {
			if strings.TrimSpace(ln) != "" {
				nonEmpty = append(nonEmpty, ln)
			}
		}
		if len(nonEmpty) < 2 {
			return nil, errors.New("empty PMMS CSV")
		}
		start := len(nonEmpty) - 20
		if start < 0 {
			start = 0
		}
		csvReader := csv.NewReader(strings.NewReader(strings.Join(nonEmpty[start:], "\n")))
		csvReader.FieldsPerRecord = -1

		latestDate := ""
		var rate30 *float64
		var rate15 any

		for {
			row, rErr := csvReader.Read()
			if errors.Is(rErr, io.EOF) {
				break
			}
			if rErr != nil {
				continue
			}
			if len(row) >= 4 && strings.TrimSpace(row[1]) != "" {
				r30, pErr := strconv.ParseFloat(strings.TrimSpace(row[1]), 64)
				if pErr != nil {
					continue
				}
				var r15Val any
				if s15 := strings.TrimSpace(row[3]); s15 != "" {
					if v15, err15 := strconv.ParseFloat(s15, 64); err15 == nil {
						r15Val = v15
					}
				}
				latestDate = strings.TrimSpace(row[0])
				r30Copy := r30
				rate30 = &r30Copy
				rate15 = r15Val
			}
		}
		if rate30 == nil {
			return nil, errors.New("no valid PMMS rate found")
		}
		return map[string]any{
			"source":        "Freddie Mac PMMS",
			"as_of_date":    latestDate,
			"rate_30yr_pct": *rate30,
			"rate_15yr_pct": rate15,
			"live":          true,
		}, nil
	}()

	if fetchErr == nil && payload != nil {
		wrMortgageRateMu.Lock()
		wrMortgageRateCached = payload
		wrMortgageRateAt = now
		wrMortgageRateMu.Unlock()
		writeJSON(w, http.StatusOK, payload)
		return
	}

	if stale != nil {
		writeJSON(w, http.StatusOK, stale)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"source":        "Fallback estimate (Freddie Mac feed unavailable)",
		"as_of_date":    "",
		"rate_30yr_pct": 6.85,
		"rate_15yr_pct": 6.15,
		"live":          false,
	})
}

func (d *Domain) handleCalcMortgage(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Principal             *float64 `json:"principal"`
		HomePrice             *float64 `json:"home_price"`
		DownPayment           *float64 `json:"down_payment"`
		AnnualInterestRate    *float64 `json:"annual_interest_rate"`
		AnnualRatePct         *float64 `json:"annual_rate_pct"`
		TermMonths            *int     `json:"term_months"`
		TermYears             *int     `json:"term_years"`
		MonthlyEscrow         *float64 `json:"monthly_escrow"`
		PropertyTaxAnnual     float64  `json:"property_tax_annual"`
		InsuranceAnnual       float64  `json:"insurance_annual"`
		HOAMonthly            float64  `json:"hoa_monthly"`
		ExtraMonthlyPrincipal *float64 `json:"extra_monthly_principal"`
		ExtraMonthly          *float64 `json:"extra_monthly"`
		PaymentsMade          int      `json:"payments_made"`
		MonthlyPMI            float64  `json:"monthly_pmi"`
		PMIRateAnnual         *float64 `json:"pmi_rate_annual"`
		PMIRatePct            *float64 `json:"pmi_rate_pct"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	principal := 0.0
	if body.Principal != nil {
		principal = *body.Principal
	} else if body.HomePrice != nil {
		dp := 0.0
		if body.DownPayment != nil {
			dp = *body.DownPayment
		}
		principal = math.Max(0, *body.HomePrice-dp)
	}

	annRate := 0.0
	if body.AnnualInterestRate != nil {
		annRate = *body.AnnualInterestRate
	} else if body.AnnualRatePct != nil {
		annRate = *body.AnnualRatePct
	}

	termMonths := 360
	if body.TermMonths != nil && *body.TermMonths > 0 {
		termMonths = *body.TermMonths
	} else if body.TermYears != nil && *body.TermYears > 0 {
		termMonths = *body.TermYears * 12
	}

	monthlyEscrow := 0.0
	if body.MonthlyEscrow != nil {
		monthlyEscrow = *body.MonthlyEscrow
	} else if body.PropertyTaxAnnual > 0 || body.InsuranceAnnual > 0 || body.HOAMonthly > 0 {
		monthlyEscrow = (body.PropertyTaxAnnual+body.InsuranceAnnual)/12.0 + body.HOAMonthly
	}

	extraMonthly := 0.0
	if body.ExtraMonthlyPrincipal != nil {
		extraMonthly = *body.ExtraMonthlyPrincipal
	} else if body.ExtraMonthly != nil {
		extraMonthly = *body.ExtraMonthly
	}

	pmiRate := 0.0
	if body.PMIRateAnnual != nil {
		pmiRate = *body.PMIRateAnnual
	} else if body.PMIRatePct != nil {
		pmiRate = *body.PMIRatePct
	}

	res := wrCalcMortgageAmortization(
		principal,
		annRate,
		termMonths,
		monthlyEscrow,
		extraMonthly,
		body.PaymentsMade,
		body.HomePrice,
		body.MonthlyPMI,
		pmiRate,
	)
	writeJSON(w, http.StatusOK, res)
}

func (d *Domain) handleCalcDebtPayoff(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Debts []struct {
			Name           string   `json:"name"`
			Balance        float64  `json:"balance"`
			APR            *float64 `json:"apr"`
			InterestRate   *float64 `json:"interest_rate"`
			MinPayment     *float64 `json:"min_payment"`
			MinimumPayment *float64 `json:"minimum_payment"`
		} `json:"debts"`
		ExtraMonthlyBudget *float64 `json:"extra_monthly_budget"`
		ExtraMonthly       *float64 `json:"extra_monthly"`
		Strategy           string   `json:"strategy"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	entries := make([]wrDebtEntry, 0, len(body.Debts))
	for _, dIn := range body.Debts {
		apr := 0.0
		if dIn.APR != nil {
			apr = *dIn.APR
		} else if dIn.InterestRate != nil {
			apr = *dIn.InterestRate
		}
		minPmt := 0.0
		if dIn.MinPayment != nil {
			minPmt = *dIn.MinPayment
		} else if dIn.MinimumPayment != nil {
			minPmt = *dIn.MinimumPayment
		}
		entries = append(entries, wrDebtEntry{
			Name:       dIn.Name,
			Balance:    dIn.Balance,
			APR:        apr,
			MinPayment: minPmt,
		})
	}

	extra := 0.0
	if body.ExtraMonthlyBudget != nil {
		extra = *body.ExtraMonthlyBudget
	} else if body.ExtraMonthly != nil {
		extra = *body.ExtraMonthly
	}

	res, err := wrCalcDebtPayoff(entries, extra, body.Strategy)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------------------------------------------------------------------------
// 5. Retirement Planner & AI Goal History
// ---------------------------------------------------------------------------

func (d *Domain) ensurePrimaryRetirementPlan(ctx context.Context) (map[string]any, error) {
	plan, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.retirement_plans ORDER BY id ASC LIMIT 1`)
	if err == nil {
		return plan, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return queryRowMap(ctx, d.db, `INSERT INTO fin.retirement_plans DEFAULT VALUES RETURNING *`)
}

func (d *Domain) handleGetRetirementPlan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	today := wrTodayUTC()

	plan, err := d.ensurePrimaryRetirementPlan(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load retirement plan: %v", err))
		return
	}
	planID := toInt64(plan["id"])

	investAccounts, err := queryRowsMaps(ctx, d.db, `
		SELECT id, code, name, account_type, current_balance
		FROM fin.accounts
		WHERE is_active = TRUE
		  AND is_asset = TRUE
		  AND account_type IN ('investment', 'retirement')
		ORDER BY current_balance DESC, name ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load investment accounts: %v", err))
		return
	}
	liveInvBal := 0.0
	for _, a := range investAccounts {
		liveInvBal += toFloat(a["current_balance"])
	}
	liveInvBal = round2(liveInvBal)

	incomeSources, err := queryRowsMaps(ctx, d.db, `
		SELECT id, earner_name, pay_cadence,
			   retirement_contrib_per_paycheck, employer_match_per_paycheck
		FROM fin.income_sources
		WHERE is_active = TRUE
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load income sources: %v", err))
		return
	}
	cadenceByID := make(map[int64]string, len(incomeSources))
	cadenceByEarner := make(map[string]string, len(incomeSources))
	incomeSourcesMonthly := 0.0
	for _, s := range incomeSources {
		cad := toString(s["pay_cadence"])
		cadenceByID[toInt64(s["id"])] = cad
		cadenceByEarner[strings.ToLower(toString(s["earner_name"]))] = cad
		perPaycheck := toFloat(s["retirement_contrib_per_paycheck"]) + toFloat(s["employer_match_per_paycheck"])
		incomeSourcesMonthly += perPaycheck * wrPaychecksPerMonth(cad)
	}
	incomeSourcesMonthly = round2(incomeSourcesMonthly)

	latestPaystubs, err := queryRowsMaps(ctx, d.db, `
		SELECT DISTINCT ON (LOWER(earner_name))
			earner_name, income_source_id, pay_date,
			trad_401k, roth_401k, employer_401k_match
		FROM fin.paystubs
		WHERE pay_date >= CURRENT_DATE - INTERVAL '120 days'
		  AND (trad_401k + roth_401k + employer_401k_match) > 0
		ORDER BY LOWER(earner_name), pay_date DESC, id DESC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load paystubs: %v", err))
		return
	}
	paystubsMonthly := 0.0
	for _, ps := range latestPaystubs {
		perStub := toFloat(ps["trad_401k"]) + toFloat(ps["roth_401k"]) + toFloat(ps["employer_401k_match"])
		cadence := ""
		if ps["income_source_id"] != nil {
			cadence = cadenceByID[toInt64(ps["income_source_id"])]
		} else {
			cadence = cadenceByEarner[strings.ToLower(toString(ps["earner_name"]))]
		}
		if cadence == "" {
			cadence = "semi_monthly"
		}
		paystubsMonthly += perStub * wrPaychecksPerMonth(cadence)
	}
	paystubsMonthly = round2(paystubsMonthly)

	liveMonthlyContrib := incomeSourcesMonthly
	if paystubsMonthly > 0 {
		liveMonthlyContrib = paystubsMonthly
	}

	goalHistory, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.retirement_goal_history
		WHERE retirement_plan_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT 25
	`, planID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load goal history: %v", err))
		return
	}

	effectiveMonthlyContrib := liveMonthlyContrib
	if plan["monthly_contribution_override"] != nil {
		effectiveMonthlyContrib = round2(toFloat(plan["monthly_contribution_override"]))
	}

	targetDate := parseDateOrToday(toString(plan["target_retirement_date"]))
	daysDiff := targetDate.Sub(today).Hours() / 24.0
	yearsToRetirement := int(math.Round(daysDiff / 365.25))
	if yearsToRetirement < 0 {
		yearsToRetirement = 0
	}

	currentAge := int(toInt64(plan["current_age"]))
	annReturn := wrNormalizeRate(plan["expected_annual_return"], 0.075)
	inflation := wrNormalizeRate(plan["inflation_rate"], 0.028)
	swr := wrNormalizeRate(plan["safe_withdrawal_rate"], 0.04)

	projCalc := wrCalcRetirementProjection(
		liveInvBal,
		effectiveMonthlyContrib,
		12,
		yearsToRetirement,
		annReturn,
		swr,
	)

	var properties []any
	if rawRE, ok := plan["real_estate_investments"].([]any); ok {
		properties = rawRE
	}

	curve, _ := projCalc["yearly_curve"].([]map[string]any)
	projection := make([]map[string]any, 0, len(curve))
	finalPortfolioNominal := 0.0
	finalPortfolioReal := 0.0
	monthlyREIncomeReal := 0.0

	for _, pt := range curve {
		yrIdx := int(toInt64(pt["year"]))
		deflator := math.Pow(1.0+inflation, float64(yrIdx))
		portNom := round2(toFloat(pt["balance"]))
		portReal := portNom
		if deflator > 0 {
			portReal = round2(portNom / deflator)
		}

		reNom, reCFReal := wrProjectRealEstateAtYear(properties, yrIdx)
		reReal := reNom
		if deflator > 0 {
			reReal = round2(reNom / deflator)
		}
		monthlyREIncomeReal = reCFReal

		totNom := round2(portNom + reNom)
		totReal := round2(portReal + reReal)
		finalPortfolioNominal = portNom
		finalPortfolioReal = portReal

		projection = append(projection, map[string]any{
			"year":                today.Year() + yrIdx,
			"years_from_now":      yrIdx,
			"age":                 currentAge + yrIdx,
			"portfolio_nominal":   portNom,
			"portfolio_real":      portReal,
			"real_estate_nominal": reNom,
			"real_estate_real":    reReal,
			"total_nominal":       totNom,
			"total_real":          totReal,
		})
	}

	ss1Scaled := round2(toFloat(plan["ss_earner1_monthly"]) * wrSSClaimMultiplier(int(toInt64(plan["ss_earner1_claim_age"]))))
	ss2Scaled := round2(toFloat(plan["ss_earner2_monthly"]) * wrSSClaimMultiplier(int(toInt64(plan["ss_earner2_claim_age"]))))
	monthlySSIncomeReal := round2(ss1Scaled + ss2Scaled)
	monthlyPortfolioIncomeReal := round2((finalPortfolioReal * swr) / 12.0)
	totalMonthlyIncomeReal := round2(monthlyPortfolioIncomeReal + monthlySSIncomeReal + monthlyREIncomeReal)
	finalDeflator := math.Pow(1.0+inflation, float64(yearsToRetirement))
	totalMonthlyIncomeNominal := round2(totalMonthlyIncomeReal * finalDeflator)

	targetReal := round2(toFloat(plan["target_monthly_income_today"]))
	monthlyGapReal := round2(totalMonthlyIncomeReal - targetReal)
	onTrackPct := 100.0
	if targetReal > 0 {
		onTrackPct = round2((totalMonthlyIncomeReal / targetReal) * 100.0)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"plan":                           plan,
		"live_investment_balance":        liveInvBal,
		"live_monthly_contribution":      liveMonthlyContrib,
		"effective_monthly_contribution": effectiveMonthlyContrib,
		"investment_accounts":            investAccounts,
		"projection":                     projection,
		"summary": map[string]any{
			"years_to_retirement":             yearsToRetirement,
			"projected_nest_egg_nominal":      finalPortfolioNominal,
			"projected_nest_egg_real":         finalPortfolioReal,
			"monthly_portfolio_income_real":   monthlyPortfolioIncomeReal,
			"monthly_ss_income_real":          monthlySSIncomeReal,
			"ss_earner1_scaled":               ss1Scaled,
			"ss_earner2_scaled":               ss2Scaled,
			"monthly_real_estate_income_real": monthlyREIncomeReal,
			"total_monthly_income_real":       totalMonthlyIncomeReal,
			"total_monthly_income_nominal":    totalMonthlyIncomeNominal,
			"target_monthly_income_real":      targetReal,
			"monthly_gap_real":                monthlyGapReal,
			"on_track_pct":                    onTrackPct,
		},
		"goal_history": goalHistory,
	})
}

func (d *Domain) handleUpdateRetirementPlan(w http.ResponseWriter, r *http.Request) {
	var raw map[string]any
	if err := decodeJSON(r, &raw); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	allowedCols := []string{
		"name",
		"target_retirement_date",
		"current_age",
		"spouse_age",
		"monthly_contribution_override",
		"expected_annual_return",
		"inflation_rate",
		"safe_withdrawal_rate",
		"target_monthly_income_today",
		"ss_earner1_monthly",
		"ss_earner1_claim_age",
		"ss_earner2_monthly",
		"ss_earner2_claim_age",
		"real_estate_investments",
		"goal_statement",
	}

	clauses := make([]string, 0, len(allowedCols)+1)
	args := make([]any, 0, len(allowedCols)+1)
	var updatedGoalStatement string
	hasGoalStatement := false

	for _, col := range allowedCols {
		val, present := raw[col]
		if !present {
			continue
		}
		var dbVal any
		switch col {
		case "name":
			s := strings.TrimSpace(toString(val))
			if s == "" || len(s) > 140 {
				writeErr(w, http.StatusBadRequest, "name must be 1-140 characters")
				return
			}
			dbVal = s
		case "goal_statement":
			s := strings.TrimSpace(toString(val))
			dbVal = s
			updatedGoalStatement = s
			hasGoalStatement = true
		case "target_retirement_date":
			if val == nil || strings.TrimSpace(toString(val)) == "" {
				continue
			}
			s := strings.TrimSpace(toString(val))
			if len(s) < 10 {
				writeErr(w, http.StatusBadRequest, "target_retirement_date must be YYYY-MM-DD")
				return
			}
			t, err := time.Parse("2006-01-02", s[:10])
			if err != nil {
				writeErr(w, http.StatusBadRequest, "Invalid target_retirement_date")
				return
			}
			dbVal = t
		case "current_age", "spouse_age":
			if val == nil {
				continue
			}
			age := int(toInt64(val))
			if age < 18 || age > 100 {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("%s must be between 18 and 100", col))
				return
			}
			dbVal = age
		case "ss_earner1_claim_age", "ss_earner2_claim_age":
			if val == nil {
				continue
			}
			age := int(toInt64(val))
			if age < 62 || age > 70 {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("%s must be between 62 and 70", col))
				return
			}
			dbVal = age
		case "expected_annual_return", "inflation_rate", "safe_withdrawal_rate":
			if val == nil {
				continue
			}
			dbVal = round4(wrNormalizeRate(val, 0))
		case "monthly_contribution_override":
			if val == nil {
				dbVal = nil
			} else {
				dbVal = round2(toFloat(val))
			}
		case "target_monthly_income_today", "ss_earner1_monthly", "ss_earner2_monthly":
			if val == nil {
				continue
			}
			dbVal = round2(toFloat(val))
		case "real_estate_investments":
			list, ok := val.([]any)
			if !ok {
				list = []any{}
			}
			b, err := json.Marshal(list)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "Invalid real_estate_investments JSON")
				return
			}
			args = append(args, string(b))
			clauses = append(clauses, fmt.Sprintf("real_estate_investments = $%d::jsonb", len(args)))
			continue
		}

		args = append(args, dbVal)
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, len(args)))
	}

	if len(clauses) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}

	ctx := r.Context()
	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	plan, err := wrTxQueryRowMap(ctx, tx, `SELECT * FROM fin.retirement_plans ORDER BY id ASC LIMIT 1`)
	if errors.Is(err, pgx.ErrNoRows) {
		plan, err = wrTxQueryRowMap(ctx, tx, `INSERT INTO fin.retirement_plans DEFAULT VALUES RETURNING *`)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load retirement plan: %v", err))
		return
	}
	planID := toInt64(plan["id"])

	clauses = append(clauses, "updated_at = NOW()")
	args = append(args, planID)
	updateSQL := fmt.Sprintf("UPDATE fin.retirement_plans SET %s WHERE id = $%d RETURNING *", strings.Join(clauses, ", "), len(args))
	updatedPlan, err := wrTxQueryRowMap(ctx, tx, updateSQL, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to update retirement plan: %v", err))
		return
	}

	goalHistoryAdded := false
	if hasGoalStatement && updatedGoalStatement != "" {
		var latestGoal string
		histErr := tx.QueryRow(ctx, `
			SELECT goal_statement
			FROM fin.retirement_goal_history
			WHERE retirement_plan_id = $1
			ORDER BY created_at DESC, id DESC
			LIMIT 1
		`, planID).Scan(&latestGoal)

		if errors.Is(histErr, pgx.ErrNoRows) || strings.TrimSpace(latestGoal) != updatedGoalStatement {
			if _, err := tx.Exec(ctx, `
				INSERT INTO fin.retirement_goal_history (
					retirement_plan_id, goal_statement,
					target_retirement_date, target_monthly_income_today
				)
				VALUES ($1, $2, $3, $4)
			`,
				planID,
				updatedGoalStatement,
				parseDatePtr(wrStrPtrIfNonEmpty(toString(updatedPlan["target_retirement_date"]))),
				round2(toFloat(updatedPlan["target_monthly_income_today"])),
			); err != nil {
				writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to save goal history: %v", err))
				return
			}
			goalHistoryAdded = true
		} else if histErr != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to check goal history: %v", histErr))
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Commit failed: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"plan":               updatedPlan,
		"goal_history_added": goalHistoryAdded,
	})
}

func (d *Domain) handleListRetirementGoalHistory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	plan, err := d.ensurePrimaryRetirementPlan(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load retirement plan: %v", err))
		return
	}
	planID := toInt64(plan["id"])

	history, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.retirement_goal_history
		WHERE retirement_plan_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT 25
	`, planID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load goal history: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":        history,
		"goal_history": history,
	})
}

func (d *Domain) handleRetirementAIReview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	plan, err := d.ensurePrimaryRetirementPlan(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load retirement plan: %v", err))
		return
	}
	planID := toInt64(plan["id"])

	investAccounts, err := queryRowsMaps(ctx, d.db, `
		SELECT name, account_type, current_balance
		FROM fin.accounts
		WHERE is_active = TRUE
		  AND account_type IN ('investment', 'retirement')
		ORDER BY current_balance DESC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load accounts: %v", err))
		return
	}

	recentPaystubs, err := queryRowsMaps(ctx, d.db, `
		SELECT pay_date, earner_name, trad_401k, roth_401k, employer_401k_match, hsa_employee, hsa_employer
		FROM fin.paystubs
		WHERE pay_date >= CURRENT_DATE - INTERVAL '365 days'
		ORDER BY pay_date DESC
		LIMIT 48
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load paystubs: %v", err))
		return
	}

	incomeSources, err := queryRowsMaps(ctx, d.db, `
		SELECT earner_name, pay_cadence, retirement_contrib_per_paycheck, employer_match_per_paycheck
		FROM fin.income_sources
		WHERE is_active = TRUE
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load income sources: %v", err))
		return
	}

	goalHistory, err := queryRowsMaps(ctx, d.db, `
		SELECT id, goal_statement, target_retirement_date, target_monthly_income_today,
			   ai_alignment_score, ai_review_summary, created_at
		FROM fin.retirement_goal_history
		WHERE retirement_plan_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT 25
	`, planID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to load goal history: %v", err))
		return
	}

	totalInvested := 0.0
	for _, a := range investAccounts {
		totalInvested += toFloat(a["current_balance"])
	}
	totalInvested = round2(totalInvested)

	ctxJSON, _ := json.Marshal(map[string]any{
		"plan": plan,
		"total_investment_and_retirement_balance": totalInvested,
		"accounts":                  investAccounts,
		"recent_paystubs_401k":      recentPaystubs,
		"income_sources":            incomeSources,
		"goal_history_newest_first": goalHistory,
	})

	systemPrompt := "You are a fiduciary retirement planner. Score alignment 0-100 honestly and concisely."
	userPrompt := "Evaluate this household's retirement trajectory and goal alignment. " +
		"Explicitly compare the current plan and goal statement with any prior entries in " +
		"goal_history_newest_first to note how their goals or retirement timeline have shifted.\n\n" +
		"Data:\n" + string(ctxJSON) + "\n\n" +
		"Return JSON:\n" +
		`{"alignment_score": 0, "severity": "info|tip|warning", ` +
		`"summary": "concise alignment & goal-shift assessment (max 220 words)", ` +
		`"recommendations": ["concrete action 1", "concrete action 2", "concrete action 3"]}`

	parsed, rawText, err := d.callGeminiJSON(ctx, systemPrompt, userPrompt, "", nil, false)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	score := 70
	if parsed != nil && parsed["alignment_score"] != nil {
		s := int(math.Round(toFloat(parsed["alignment_score"])))
		if s < 0 {
			s = 0
		}
		if s > 100 {
			s = 100
		}
		score = s
	}

	summary := ""
	if parsed != nil {
		summary = strings.TrimSpace(toString(parsed["summary"]))
	}
	if summary == "" {
		summary = strings.TrimSpace(rawText)
	}
	if summary == "" {
		summary = "Retirement goal review completed."
	}

	recsClean := make([]string, 0, 8)
	if parsed != nil {
		if rawRecs, ok := parsed["recommendations"].([]any); ok {
			for _, item := range rawRecs {
				s := strings.TrimSpace(toString(item))
				if s != "" {
					recsClean = append(recsClean, s)
					if len(recsClean) >= 8 {
						break
					}
				}
			}
		}
	}
	recsJSON, _ := json.Marshal(recsClean)

	severity := "info"
	if parsed != nil {
		sev := strings.ToLower(strings.TrimSpace(toString(parsed["severity"])))
		if wrValidSeverities[sev] {
			severity = sev
		}
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Database error: %v", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var histRow map[string]any
	if len(goalHistory) > 0 {
		latestID := toInt64(goalHistory[0]["id"])
		histRow, err = wrTxQueryRowMap(ctx, tx, `
			UPDATE fin.retirement_goal_history
			SET ai_alignment_score = $1,
				ai_review_summary = $2,
				ai_recommendations = $3::jsonb
			WHERE id = $4
			RETURNING *
		`, score, summary, string(recsJSON), latestID)
	} else {
		goalStmt := strings.TrimSpace(toString(plan["goal_statement"]))
		if goalStmt == "" {
			goalStmt = "Primary household retirement goal"
		}
		histRow, err = wrTxQueryRowMap(ctx, tx, `
			INSERT INTO fin.retirement_goal_history (
				retirement_plan_id, goal_statement, target_retirement_date,
				target_monthly_income_today, ai_alignment_score, ai_review_summary, ai_recommendations
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)
			RETURNING *
		`,
			planID,
			goalStmt,
			parseDatePtr(wrStrPtrIfNonEmpty(toString(plan["target_retirement_date"]))),
			round2(toFloat(plan["target_monthly_income_today"])),
			score,
			summary,
			string(recsJSON),
		)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to record retirement review: %v", err))
		return
	}

	metaJSON, _ := json.Marshal(map[string]any{
		"retirement_plan_id": planID,
		"history_id":         toInt64(histRow["id"]),
		"alignment_score":    score,
		"recommendations":    recsClean,
		"total_invested":     totalInvested,
	})
	insightRow, err := wrTxQueryRowMap(ctx, tx, `
		INSERT INTO ops.ai_insights (kind, severity, title, body, source, metadata)
		VALUES ('retirement_review', $1, $2, $3, 'gemini_api', $4::jsonb)
		RETURNING *
	`,
		severity,
		fmt.Sprintf("Retirement Goal Review (Alignment: %d/100)", score),
		summary,
		string(metaJSON),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to save AI insight: %v", err))
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Commit failed: %v", err))
		return
	}

	updatedHistory, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.retirement_goal_history
		WHERE retirement_plan_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT 25
	`, planID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("Failed to reload goal history: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"review": map[string]any{
			"ok":              true,
			"alignment_score": score,
			"history":         histRow,
			"insight":         insightRow,
		},
		"goal_history": updatedHistory,
	})
}
