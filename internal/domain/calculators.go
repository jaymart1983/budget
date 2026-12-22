package domain

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Financial Calculator Inputs & Helpers
// ---------------------------------------------------------------------------

// DebtInput represents a single debt account for avalanche/snowball payoff simulation.
type DebtInput struct {
	Name       string  `json:"name"`
	Balance    float64 `json:"balance"`
	APR        float64 `json:"apr"`
	MinPayment float64 `json:"min_payment"`
}

// RealEstateInvestment models an optional investment property for retirement planning.
type RealEstateInvestment struct {
	Name                   string  `json:"name"`
	CurrentValue           float64 `json:"current_value"`
	Equity                 float64 `json:"equity"`
	MortgageBalance        float64 `json:"mortgage_balance"`
	MortgageYearsRemaining *int    `json:"mortgage_years_remaining,omitempty"`
	AnnualAppreciation     float64 `json:"annual_appreciation"`
	MonthlyNetCashflow     float64 `json:"monthly_net_cashflow"`
	MonthlyIncome          float64 `json:"monthly_income"`
}

// RetirementInput holds parameters for nominal & inflation-adjusted retirement projections.
type RetirementInput struct {
	CurrentBalance           float64                `json:"current_balance"`
	ContribPerPeriod         float64                `json:"contrib_per_period"`
	MonthlyContribution      float64                `json:"monthly_contribution"`
	PeriodsPerYear           int                    `json:"periods_per_year"`
	Years                    int                    `json:"years"`
	CurrentAge               int                    `json:"current_age"`
	AnnualReturnRate         float64                `json:"annual_return_rate"`
	InflationRate            float64                `json:"inflation_rate"`
	SafeWithdrawalRate       float64                `json:"safe_withdrawal_rate"`
	TargetMonthlyIncomeToday float64                `json:"target_monthly_income_today"`
	SSEarner1Monthly         float64                `json:"ss_earner1_monthly"`
	SSEarner1ClaimAge        int                    `json:"ss_earner1_claim_age"`
	SSEarner2Monthly         float64                `json:"ss_earner2_monthly"`
	SSEarner2ClaimAge        int                    `json:"ss_earner2_claim_age"`
	RealEstateInvestments    []RealEstateInvestment `json:"real_estate_investments"`
}

// normalizeRate converts a rate given as either decimal (0.065) or percentage (6.5) to decimal.
func normalizeRate(rate float64) float64 {
	if math.IsNaN(rate) || math.IsInf(rate, 0) {
		return 0
	}
	if rate > 1.0 {
		return rate / 100.0
	}
	return rate
}

// normalizePctRate converts a rate expected in percentage points (e.g. 6.5 for 6.5%, or 0.5 for 0.5% PMI),
// while tolerating small decimal inputs (e.g. 0.005 for 0.5% PMI or 0.065 for 6.5% APR).
func normalizePctRate(rate float64, decimalCutoff float64) float64 {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		return 0
	}
	if rate >= decimalCutoff {
		return rate / 100.0
	}
	return rate
}

func addMonths(start time.Time, months int) time.Time {
	totalMonths := (start.Year()*12 + int(start.Month()-1)) + months
	year := totalMonths / 12
	zeroMonth := totalMonths % 12
	if zeroMonth < 0 {
		zeroMonth += 12
		year--
	}
	month := time.Month(zeroMonth + 1)
	// Clamp day to the last day of target month.
	firstOfNext := time.Date(year, month+1, 1, 0, 0, 0, 0, time.UTC)
	lastDay := firstOfNext.AddDate(0, 0, -1).Day()
	day := start.Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func todayUTCDate() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

func ssClaimMultiplier(claimAge int) float64 {
	if claimAge <= 0 {
		claimAge = 67
	}
	if claimAge < 62 {
		claimAge = 62
	}
	if claimAge > 70 {
		claimAge = 70
	}
	if claimAge <= 67 {
		return 0.70 + (float64(claimAge-62)*0.30)/5.0
	}
	return 1.00 + (float64(claimAge-67)*0.24)/3.0
}

func projectRealEstateAtYear(properties []RealEstateInvestment, yearOffset int) (float64, float64) {
	totalEquity := 0.0
	totalMonthlyCF := 0.0
	for _, prop := range properties {
		curVal := prop.CurrentValue
		if curVal <= 0 {
			curVal = prop.Equity
		}
		if curVal < 0 {
			curVal = 0
		}
		mortgage := math.Max(0, prop.MortgageBalance)
		appr := prop.AnnualAppreciation
		if appr == 0 {
			appr = 0.03
		} else {
			appr = math.Max(0, normalizeRate(appr))
		}
		monthlyCF := prop.MonthlyNetCashflow
		if monthlyCF == 0 && prop.MonthlyIncome != 0 {
			monthlyCF = prop.MonthlyIncome
		}
		totalMonthlyCF += monthlyCF

		grownVal := curVal * math.Pow(1.0+appr, float64(yearOffset))
		remMortgage := mortgage
		if mortgage > 0 && prop.MortgageYearsRemaining != nil {
			yl := *prop.MortgageYearsRemaining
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

// ---------------------------------------------------------------------------
// 1. Retirement Projection Calculator
// ---------------------------------------------------------------------------

// simulateRetirement projects retirement nest egg and sustainable withdrawals in both
// nominal (future) dollars and inflation-adjusted (today's) dollars, matching Excel -FV
// math from budget/services/calculators.py and the wealth planner in wealth_v2.py.
func simulateRetirement(in RetirementInput) map[string]any {
	pv := in.CurrentBalance
	ppy := in.PeriodsPerYear
	pmt := in.ContribPerPeriod
	if pmt == 0 && in.MonthlyContribution != 0 {
		pmt = in.MonthlyContribution
		if ppy <= 0 {
			ppy = 12
		}
	}
	if ppy <= 0 {
		ppy = 12
	}
	yrs := in.Years
	if yrs < 0 {
		yrs = 0
	}
	annRate := normalizeRate(in.AnnualReturnRate)
	inflation := math.Max(0, normalizeRate(in.InflationRate))
	swr := normalizeRate(in.SafeWithdrawalRate)
	if swr <= 0 {
		swr = 0.04
	}
	periodRate := annRate / float64(ppy)

	fvAfterYears := func(numYears int) (float64, float64) {
		n := numYears * ppy
		totalContrib := pmt * float64(n)
		if n == 0 {
			return pv, 0
		}
		if periodRate == 0 {
			return pv + totalContrib, totalContrib
		}
		growthFactor := math.Pow(1.0+periodRate, float64(n))
		fvVal := pv*growthFactor + pmt*((growthFactor-1.0)/periodRate)
		return fvVal, totalContrib
	}

	todayYear := todayUTCDate().Year()
	yearlyCurve := make([]map[string]any, 0, yrs+1)
	projection := make([]map[string]any, 0, yrs+1)

	finalPortfolioNom := 0.0
	finalPortfolioReal := 0.0
	monthlyREIncomeReal := 0.0

	for yr := 0; yr <= yrs; yr++ {
		bal, contribCum := fvAfterYears(yr)
		balQ := round2(bal)
		contribQ := round2(contribCum)
		growthQ := round2(bal - pv - contribCum)
		annWd := round2(bal * swr)
		monWd := round2(annWd / 12.0)

		deflator := math.Pow(1.0+inflation, float64(yr))
		balReal := balQ
		if deflator > 0 {
			balReal = round2(bal / deflator)
		}
		annWdReal := round2(balReal * swr)
		monWdReal := round2(annWdReal / 12.0)

		reNom, reCFReal := projectRealEstateAtYear(in.RealEstateInvestments, yr)
		reReal := reNom
		if deflator > 0 {
			reReal = round2(reNom / deflator)
		}
		monthlyREIncomeReal = reCFReal

		totNom := round2(balQ + reNom)
		totReal := round2(balReal + reReal)

		finalPortfolioNom = balQ
		finalPortfolioReal = balReal

		curvePt := map[string]any{
			"year":                    yr,
			"balance":                 balQ,
			"balance_real":            balReal,
			"total_contributions":     contribQ,
			"total_growth":            growthQ,
			"annual_withdrawal":       annWd,
			"monthly_withdrawal":      monWd,
			"annual_withdrawal_real":  annWdReal,
			"monthly_withdrawal_real": monWdReal,
		}
		if in.CurrentAge > 0 {
			curvePt["age"] = in.CurrentAge + yr
		}
		yearlyCurve = append(yearlyCurve, curvePt)

		projection = append(projection, map[string]any{
			"year":                todayYear + yr,
			"years_from_now":      yr,
			"age":                 in.CurrentAge + yr,
			"portfolio_nominal":   balQ,
			"portfolio_real":      balReal,
			"real_estate_nominal": reNom,
			"real_estate_real":    reReal,
			"total_nominal":       totNom,
			"total_real":          totReal,
		})
	}

	finalFVRaw, finalContribRaw := fvAfterYears(yrs)
	futureValue := round2(finalFVRaw)
	totalContributions := round2(finalContribRaw)
	totalGrowth := round2(finalFVRaw - pv - finalContribRaw)
	annualWithdrawal := round2(finalFVRaw * swr)
	monthlyWithdrawal := round2(annualWithdrawal / 12.0)

	finalDeflator := math.Pow(1.0+inflation, float64(yrs))
	futureValueReal := futureValue
	if finalDeflator > 0 {
		futureValueReal = round2(finalFVRaw / finalDeflator)
	}
	annualWithdrawalReal := round2(futureValueReal * swr)
	monthlyWithdrawalReal := round2(annualWithdrawalReal / 12.0)

	ss1Scaled := round2(in.SSEarner1Monthly * ssClaimMultiplier(in.SSEarner1ClaimAge))
	ss2Scaled := round2(in.SSEarner2Monthly * ssClaimMultiplier(in.SSEarner2ClaimAge))
	monthlySSReal := round2(ss1Scaled + ss2Scaled)
	monthlyPortReal := round2((finalPortfolioReal * swr) / 12.0)
	totalMonthlyIncomeReal := round2(monthlyPortReal + monthlySSReal + monthlyREIncomeReal)
	totalMonthlyIncomeNom := round2(totalMonthlyIncomeReal * finalDeflator)

	targetReal := round2(in.TargetMonthlyIncomeToday)
	monthlyGapReal := round2(totalMonthlyIncomeReal - targetReal)
	onTrackPct := 100.0
	if targetReal > 0 {
		onTrackPct = round2((totalMonthlyIncomeReal / targetReal) * 100.0)
	}

	return map[string]any{
		"current_balance":         round2(pv),
		"contrib_per_period":      round2(pmt),
		"periods_per_year":        ppy,
		"years":                   yrs,
		"annual_return_rate":      annRate,
		"inflation_rate":          inflation,
		"safe_withdrawal_rate":    swr,
		"total_contributions":     totalContributions,
		"total_growth":            totalGrowth,
		"future_value":            futureValue,
		"future_value_real":       futureValueReal,
		"annual_withdrawal":       annualWithdrawal,
		"monthly_withdrawal":      monthlyWithdrawal,
		"annual_withdrawal_real":  annualWithdrawalReal,
		"monthly_withdrawal_real": monthlyWithdrawalReal,
		"yearly_curve":            yearlyCurve,
		"projection":              projection,
		"summary": map[string]any{
			"years_to_retirement":             yrs,
			"projected_nest_egg_nominal":      finalPortfolioNom,
			"projected_nest_egg_real":         finalPortfolioReal,
			"monthly_portfolio_income_real":   monthlyPortReal,
			"monthly_ss_income_real":          monthlySSReal,
			"ss_earner1_scaled":               ss1Scaled,
			"ss_earner2_scaled":               ss2Scaled,
			"monthly_real_estate_income_real": monthlyREIncomeReal,
			"total_monthly_income_real":       totalMonthlyIncomeReal,
			"total_monthly_income_nominal":    totalMonthlyIncomeNom,
			"target_monthly_income_real":      targetReal,
			"monthly_gap_real":                monthlyGapReal,
			"on_track_pct":                    onTrackPct,
		},
	}
}

// ---------------------------------------------------------------------------
// 2. Mortgage PITI + 78% LTV PMI Drop-off Calculator
// ---------------------------------------------------------------------------

func simulateMortgageRemaining(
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
			remainingAfterSched := balance - principalPaid
			extraPaid = math.Min(remainingAfterSched, extraMonthlyPrincipal)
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
				"payment_date":    addMonths(startDate, months).Format("2006-01-02"),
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

// calculateMortgageAmortization mirrors budget/services/calculators.py calculate_mortgage_amortization.
func calculateMortgageAmortization(
	principal float64,
	annualInterestRate float64,
	termMonths int,
	monthlyEscrow float64,
	extraMonthlyPrincipal float64,
	paymentsMade int,
	homePrice float64,
	monthlyPMI float64,
	pmiRateAnnual float64,
) map[string]any {
	origPrincipal := math.Max(0, principal)
	annRate := math.Max(0, normalizeRate(annualInterestRate))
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
	hPrice := math.Max(0, homePrice)
	explicitPMI := math.Max(0, monthlyPMI)
	pmiRate := math.Max(0, normalizeRate(pmiRateAnnual))
	today := todayUTCDate()

	ltvPct := 0.0
	if hPrice > 0 {
		ltvPct = round2((origPrincipal / hPrice) * 100.0)
	}
	var effMonthlyPMI float64
	if explicitPMI > 0 {
		effMonthlyPMI = round2(explicitPMI)
	} else if pmiRate > 0 && (hPrice == 0 || ltvPct > 80.0) {
		effMonthlyPMI = round2((origPrincipal * pmiRate) / 12.0)
	}
	var pmiDropBalance *float64
	if hPrice > 0 {
		drop := round2(hPrice * 0.78)
		pmiDropBalance = &drop
	}

	if origPrincipal == 0 {
		todayStr := today.Format("2006-01-02")
		return map[string]any{
			"principal":                            0.0,
			"home_price":                           round2(hPrice),
			"ltv_pct":                              0.0,
			"annual_interest_rate":                 annRate,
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
			"baseline_payoff_date":                 todayStr,
			"estimated_payoff_date":                todayStr,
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

	baselineMonths, baselineInterest, _, _, _ := simulateMortgageRemaining(
		currentBalance,
		monthlyRate,
		monthlyPI,
		escrow,
		0,
		made,
		today,
		maxSimMonths,
		0,
		effMonthlyPMI,
		pmiDropBalance,
	)

	accelMonths, accelInterest, totalPMIPaid, pmiDropMonth, schedule24 := simulateMortgageRemaining(
		currentBalance,
		monthlyRate,
		monthlyPI,
		escrow,
		extra,
		made,
		today,
		maxSimMonths,
		24,
		effMonthlyPMI,
		pmiDropBalance,
	)

	monthsSaved := baselineMonths - accelMonths
	if monthsSaved < 0 {
		monthsSaved = 0
	}
	interestSaved := round2(math.Max(0, baselineInterest-accelInterest))
	totalPITI := round2(monthlyPI + escrow + activePMINow)
	totalMonthlyPayment := round2(totalPITI + extra)

	var pmiDropVal any
	if pmiDropMonth != nil {
		pmiDropVal = *pmiDropMonth
	}

	return map[string]any{
		"principal":                            round2(origPrincipal),
		"home_price":                           round2(hPrice),
		"ltv_pct":                              ltvPct,
		"annual_interest_rate":                 annRate,
		"term_months":                          term,
		"payments_made":                        made,
		"remaining_balance":                    round2(currentBalance),
		"monthly_pi":                           monthlyPI,
		"monthly_escrow":                       round2(escrow),
		"monthly_pmi":                          activePMINow,
		"total_pmi_paid":                       totalPMIPaid,
		"pmi_drop_month":                       pmiDropVal,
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
		"baseline_payoff_date":                 addMonths(today, baselineMonths).Format("2006-01-02"),
		"estimated_payoff_date":                addMonths(today, accelMonths).Format("2006-01-02"),
		"schedule_next_24_months":              schedule24,
	}
}

// simulateMortgage computes full mortgage PITI, automatic 78% LTV PMI drop-off, extra-principal
// savings, and a 24-month amortization preview from high-level purchase/loan parameters.
func simulateMortgage(
	homePrice, downPayment, annualRatePct float64,
	termYears int,
	propertyTaxAnnual, insuranceAnnual, hoaMonthly, pmiRatePct, extraMonthly float64,
) map[string]any {
	hPrice := math.Max(0, homePrice)
	down := math.Max(0, downPayment)
	principal := math.Max(0, hPrice-down)
	if termYears <= 0 {
		termYears = 30
	}
	termMonths := termYears * 12

	monthlyPropTax := math.Max(0, propertyTaxAnnual) / 12.0
	monthlyIns := math.Max(0, insuranceAnnual) / 12.0
	monthlyHOA := math.Max(0, hoaMonthly)
	monthlyEscrow := monthlyPropTax + monthlyIns + monthlyHOA

	// Accept either percentage (6.5 -> 0.065; 0.5 PMI -> 0.005) or decimal (0.065; 0.005).
	annRate := normalizePctRate(annualRatePct, 0.25)
	pmiRate := normalizePctRate(pmiRatePct, 0.05)

	res := calculateMortgageAmortization(
		principal,
		annRate,
		termMonths,
		monthlyEscrow,
		extraMonthly,
		0,
		hPrice,
		0,
		pmiRate,
	)
	res["down_payment"] = round2(down)
	res["monthly_property_tax"] = round2(monthlyPropTax)
	res["monthly_insurance"] = round2(monthlyIns)
	res["monthly_hoa"] = round2(monthlyHOA)
	return res
}

// ---------------------------------------------------------------------------
// 3. Debt Payoff Simulator (Avalanche vs Snowball)
// ---------------------------------------------------------------------------

type simDebtState struct {
	id              int
	name            string
	balance         float64
	startingBalance float64
	apr             float64
	minPayment      float64
	interestPaid    float64
	paidOffMonth    *int
}

func simulateDebtStrategy(debts []DebtInput, extraMonthlyBudget float64, strategy string, maxMonths int) map[string]any {
	active := make([]*simDebtState, 0, len(debts))
	for idx, d := range debts {
		bal := math.Abs(d.Balance)
		if bal <= 0 {
			continue
		}
		apr := math.Max(0, normalizeRate(d.APR))
		minPmt := math.Max(0, d.MinPayment)
		name := strings.TrimSpace(d.Name)
		if name == "" {
			name = fmt.Sprintf("Debt %d", idx+1)
		}
		active = append(active, &simDebtState{
			id:              idx,
			name:            name,
			balance:         round2(bal),
			startingBalance: round2(bal),
			apr:             apr,
			minPayment:      round2(minPmt),
		})
	}

	today := todayUTCDate()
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

	totalMinCommitment := 0.0
	for _, d := range active {
		totalMinCommitment += d.minPayment
	}
	totalMonthlyBudget := totalMinCommitment + math.Max(0, extraMonthlyBudget)

	month := 0
	totalInterestAll := 0.0
	totalPaidAll := 0.0
	payoffOrder := make([]map[string]any, 0, len(active))
	monthlyTimeline := make([]map[string]any, 0, 64)

	hasOpenDebts := func() bool {
		for _, d := range active {
			if d.balance > 0 {
				return true
			}
		}
		return false
	}

	for hasOpenDebts() && month < maxMonths {
		month++
		monthInterest := 0.0
		monthPayment := 0.0
		monthPrincipal := 0.0
		monthPaidOff := make([]string, 0)

		// 1. Accrue monthly interest on all open debts.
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

		// 2. Pay minimum payments first on all open debts.
		budgetRemaining := totalMonthlyBudget
		for _, d := range active {
			if d.balance <= 0 {
				continue
			}
			dueTotal := round2(d.balance + accrued[d.id])
			pmt := math.Min(dueTotal, math.Min(d.minPayment, budgetRemaining))
			budgetRemaining = round2(budgetRemaining - pmt)
			monthPayment += pmt

			interestCovered := math.Min(pmt, accrued[d.id])
			unpaidInterest := accrued[d.id] - interestCovered
			principalReduction := pmt - interestCovered
			d.balance = round2(d.balance + unpaidInterest - principalReduction)
			monthPrincipal += principalReduction

			if d.balance <= 0 {
				d.balance = 0
				m := month
				d.paidOffMonth = &m
				monthPaidOff = append(monthPaidOff, d.name)
				payoffOrder = append(payoffOrder, map[string]any{
					"name":                d.name,
					"starting_balance":    d.startingBalance,
					"apr":                 d.apr,
					"paid_off_month":      month,
					"total_interest_paid": d.interestPaid,
				})
			}
		}

		// 3. Direct remaining budget (extra + rollover minimums) by strategy priority.
		if budgetRemaining > 0 {
			openDebts := make([]*simDebtState, 0, len(active))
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
				extraPmt := math.Min(d.balance, budgetRemaining)
				d.balance = round2(d.balance - extraPmt)
				budgetRemaining = round2(budgetRemaining - extraPmt)
				monthPayment += extraPmt
				monthPrincipal += extraPmt

				if d.balance <= 0 {
					d.balance = 0
					m := month
					d.paidOffMonth = &m
					monthPaidOff = append(monthPaidOff, d.name)
					payoffOrder = append(payoffOrder, map[string]any{
						"name":                d.name,
						"starting_balance":    d.startingBalance,
						"apr":                 d.apr,
						"paid_off_month":      month,
						"total_interest_paid": d.interestPaid,
					})
				}
			}
		}

		totalInterestAll += monthInterest
		totalPaidAll += monthPayment
		remainingTotal := 0.0
		for _, d := range active {
			remainingTotal += d.balance
		}
		monthlyTimeline = append(monthlyTimeline, map[string]any{
			"month":                   month,
			"total_remaining_balance": round2(remainingTotal),
			"total_payment":           round2(monthPayment),
			"interest_paid":           round2(monthInterest),
			"principal_paid":          round2(monthPrincipal),
			"debts_paid_off":          monthPaidOff,
		})
	}

	capped := hasOpenDebts()
	for _, item := range payoffOrder {
		pm := int(toInt64(item["paid_off_month"]))
		item["paid_off_date"] = addMonths(today, pm).Format("2006-01-02")
	}

	return map[string]any{
		"strategy":            strategy,
		"months_to_debt_free": month,
		"debt_free_date":      addMonths(today, month).Format("2006-01-02"),
		"total_interest_paid": round2(totalInterestAll),
		"total_paid":          round2(totalPaidAll),
		"payoff_order":        payoffOrder,
		"monthly_timeline":    monthlyTimeline,
		"capped":              capped,
	}
}

// simulateDebtPayoff compares avalanche vs snowball debt payoff strategies with exact monthly timelines.
func simulateDebtPayoff(debts []DebtInput, extraMonthly float64, strategy string) map[string]any {
	chosen := strings.ToLower(strings.TrimSpace(strategy))
	if chosen != "snowball" {
		chosen = "avalanche"
	}
	extra := math.Max(0, extraMonthly)
	avalancheRes := simulateDebtStrategy(debts, extra, "avalanche", 600)
	snowballRes := simulateDebtStrategy(debts, extra, "snowball", 600)

	primary := avalancheRes
	if chosen == "snowball" {
		primary = snowballRes
	}

	out := make(map[string]any, len(primary)+4)
	for k, v := range primary {
		out[k] = v
	}

	avInt := toFloat(avalancheRes["total_interest_paid"])
	sbInt := toFloat(snowballRes["total_interest_paid"])
	avMonths := int(toInt64(avalancheRes["months_to_debt_free"]))
	sbMonths := int(toInt64(snowballRes["months_to_debt_free"]))

	out["extra_monthly_budget"] = round2(extra)
	out["avalanche_payoff_order"] = avalancheRes["payoff_order"]
	out["snowball_payoff_order"] = snowballRes["payoff_order"]
	out["comparison"] = map[string]any{
		"avalanche_months":            avMonths,
		"avalanche_debt_free_date":    avalancheRes["debt_free_date"],
		"avalanche_interest":          avInt,
		"avalanche_total_paid":        avalancheRes["total_paid"],
		"avalanche_capped":            avalancheRes["capped"],
		"snowball_months":             sbMonths,
		"snowball_debt_free_date":     snowballRes["debt_free_date"],
		"snowball_interest":           sbInt,
		"snowball_total_paid":         snowballRes["total_paid"],
		"snowball_capped":             snowballRes["capped"],
		"interest_saved_by_avalanche": round2(sbInt - avInt),
		"months_saved_by_avalanche":   sbMonths - avMonths,
	}
	return out
}

// ---------------------------------------------------------------------------
// 4. Gas Budget & Monthly Outgoing Helpers
// ---------------------------------------------------------------------------

func calculateGasBudget(milesPerMonth, mpg, pricePerGallon float64) float64 {
	if mpg <= 0 || milesPerMonth <= 0 || pricePerGallon <= 0 {
		return 0
	}
	return round2((milesPerMonth / mpg) * pricePerGallon)
}

// ---------------------------------------------------------------------------
// 5. Pure Deterministic Federal Form 1040 + Idaho/Utah Tax Engine
//    (Ported 1:1 from budget/services/tax_engine.py)
// ---------------------------------------------------------------------------

const w4Tolerance = 250.00

var validFilingStatuses = map[string]bool{
	"mfj":    true,
	"single": true,
	"hoh":    true,
	"mfs":    true,
}

var stateNames = map[string]string{
	"ID": "Idaho",
	"UT": "Utah",
	"AK": "Alaska",
	"FL": "Florida",
	"NV": "Nevada",
	"NH": "New Hampshire",
	"SD": "South Dakota",
	"TN": "Tennessee",
	"TX": "Texas",
	"WA": "Washington",
	"WY": "Wyoming",
}

var noIncomeTaxStates = map[string]bool{
	"AK": true,
	"FL": true,
	"NV": true,
	"NH": true,
	"SD": true,
	"TN": true,
	"TX": true,
	"WA": true,
	"WY": true,
}

type taxBracket struct {
	upper *float64
	rate  float64
}

func fptr(v float64) *float64 {
	return &v
}

type saltRule struct {
	capDefault           float64
	capMFS               float64
	floorDefault         float64
	floorMFS             float64
	phaseoutStartDefault float64
	phaseoutStartMFS     float64
	phaseoutRate         float64
}

type childTaxCreditRule struct {
	perChild          float64
	perOtherDependent float64
	phaseoutStart     map[string]float64
	phaseoutPer1000   float64
}

type dependentCare2441Rule struct {
	maxExpenseOne     float64
	maxExpenseTwoPlus float64
	maxRate           float64
	minRate           float64
	agiFloor          float64
	agiStep           float64
	agiCeiling        float64
}

type studentLoanPhaseout struct {
	start float64
	end   float64
}

type studentLoanRule struct {
	maxDeduction float64
	phaseout     map[string]*studentLoanPhaseout
}

type idahoStateRule struct {
	flatRate               float64
	cap529                 map[string]float64
	childTaxCredit         float64
	groceryCreditPerPerson float64
}

type utahStateRule struct {
	flatRate                   float64
	taxpayerCreditRate         float64
	dependentExemption         float64
	taxpayerCreditPhaseoutRate float64
	taxpayerCreditThreshold    map[string]float64
	my529CreditRate            float64
	my529CapPerBeneficiary     map[string]float64
}

type taxYearRule struct {
	federalBrackets     map[string][]taxBracket
	standardDeduction   map[string]float64
	ltcgBrackets        map[string][]taxBracket
	salt                saltRule
	childTaxCredit      childTaxCreditRule
	dependentCare2441   dependentCare2441Rule
	studentLoanInterest studentLoanRule
	medicalAGIFloorRate float64
	irsLimits           map[string]float64
	idaho               idahoStateRule
	utah                utahStateRule
}

var commonSaltRule = saltRule{
	capDefault:           40000,
	capMFS:               20000,
	floorDefault:         10000,
	floorMFS:             5000,
	phaseoutStartDefault: 500000,
	phaseoutStartMFS:     250000,
	phaseoutRate:         0.30,
}

var commonDependentCareRule = dependentCare2441Rule{
	maxExpenseOne:     3000,
	maxExpenseTwoPlus: 6000,
	maxRate:           0.35,
	minRate:           0.20,
	agiFloor:          15000,
	agiStep:           2000,
	agiCeiling:        43000,
}

var commonStudentLoanRule = studentLoanRule{
	maxDeduction: 2500,
	phaseout: map[string]*studentLoanPhaseout{
		"mfj":    {start: 170000, end: 200000},
		"single": {start: 85000, end: 100000},
		"hoh":    {start: 85000, end: 100000},
		"mfs":    nil,
	},
}

var commonIdahoRule = idahoStateRule{
	flatRate: 0.053,
	cap529: map[string]float64{
		"mfj":    12000,
		"single": 6000,
		"hoh":    6000,
		"mfs":    6000,
	},
	childTaxCredit:         205,
	groceryCreditPerPerson: 155,
}

var commonUtahRule = utahStateRule{
	flatRate:                   0.045,
	taxpayerCreditRate:         0.06,
	dependentExemption:         2046,
	taxpayerCreditPhaseoutRate: 0.013,
	taxpayerCreditThreshold: map[string]float64{
		"mfj":    36936,
		"single": 18468,
		"hoh":    27702,
		"mfs":    18468,
	},
	my529CreditRate: 0.045,
	my529CapPerBeneficiary: map[string]float64{
		"mfj":    4820,
		"single": 2410,
		"hoh":    2410,
		"mfs":    2410,
	},
}

var taxYearRules = map[int]taxYearRule{
	2025: {
		federalBrackets: map[string][]taxBracket{
			"mfj": {
				{fptr(23850), 0.10}, {fptr(96950), 0.12}, {fptr(206700), 0.22},
				{fptr(394600), 0.24}, {fptr(501050), 0.32}, {fptr(751600), 0.35}, {nil, 0.37},
			},
			"single": {
				{fptr(11925), 0.10}, {fptr(48475), 0.12}, {fptr(103350), 0.22},
				{fptr(197300), 0.24}, {fptr(250525), 0.32}, {fptr(626350), 0.35}, {nil, 0.37},
			},
			"hoh": {
				{fptr(17000), 0.10}, {fptr(64850), 0.12}, {fptr(103350), 0.22},
				{fptr(197300), 0.24}, {fptr(250500), 0.32}, {fptr(626350), 0.35}, {nil, 0.37},
			},
			"mfs": {
				{fptr(11925), 0.10}, {fptr(48475), 0.12}, {fptr(103350), 0.22},
				{fptr(197300), 0.24}, {fptr(250525), 0.32}, {fptr(375800), 0.35}, {nil, 0.37},
			},
		},
		standardDeduction: map[string]float64{
			"mfj": 30000, "single": 15000, "hoh": 22500, "mfs": 15000,
		},
		ltcgBrackets: map[string][]taxBracket{
			"mfj":    {{fptr(96700), 0.00}, {fptr(600050), 0.15}, {nil, 0.20}},
			"single": {{fptr(48350), 0.00}, {fptr(533400), 0.15}, {nil, 0.20}},
			"hoh":    {{fptr(64750), 0.00}, {fptr(566700), 0.15}, {nil, 0.20}},
			"mfs":    {{fptr(48350), 0.00}, {fptr(300025), 0.15}, {nil, 0.20}},
		},
		salt: commonSaltRule,
		childTaxCredit: childTaxCreditRule{
			perChild: 2000, perOtherDependent: 500,
			phaseoutStart:   map[string]float64{"mfj": 400000, "single": 200000, "hoh": 200000, "mfs": 200000},
			phaseoutPer1000: 50,
		},
		dependentCare2441:   commonDependentCareRule,
		studentLoanInterest: commonStudentLoanRule,
		medicalAGIFloorRate: 0.075,
		irsLimits: map[string]float64{
			"401k_employee":      23500,
			"hsa_family":         8550,
			"hsa_self":           4300,
			"dependent_care_fsa": 5000,
			"ss_wage_base":       176100,
		},
		idaho: commonIdahoRule,
		utah:  commonUtahRule,
	},
	2026: {
		federalBrackets: map[string][]taxBracket{
			"mfj": {
				{fptr(24800), 0.10}, {fptr(100800), 0.12}, {fptr(211400), 0.22},
				{fptr(403550), 0.24}, {fptr(512450), 0.32}, {fptr(768700), 0.35}, {nil, 0.37},
			},
			"single": {
				{fptr(12400), 0.10}, {fptr(50400), 0.12}, {fptr(105700), 0.22},
				{fptr(201775), 0.24}, {fptr(256225), 0.32}, {fptr(640600), 0.35}, {nil, 0.37},
			},
			"hoh": {
				{fptr(17700), 0.10}, {fptr(67450), 0.12}, {fptr(105700), 0.22},
				{fptr(201775), 0.24}, {fptr(256200), 0.32}, {fptr(640600), 0.35}, {nil, 0.37},
			},
			"mfs": {
				{fptr(12400), 0.10}, {fptr(50400), 0.12}, {fptr(105700), 0.22},
				{fptr(201775), 0.24}, {fptr(256225), 0.32}, {fptr(384350), 0.35}, {nil, 0.37},
			},
		},
		standardDeduction: map[string]float64{
			"mfj": 32200, "single": 16100, "hoh": 24150, "mfs": 16100,
		},
		ltcgBrackets: map[string][]taxBracket{
			"mfj":    {{fptr(98900), 0.00}, {fptr(613700), 0.15}, {nil, 0.20}},
			"single": {{fptr(49450), 0.00}, {fptr(545500), 0.15}, {nil, 0.20}},
			"hoh":    {{fptr(66200), 0.00}, {fptr(579600), 0.15}, {nil, 0.20}},
			"mfs":    {{fptr(49450), 0.00}, {fptr(306850), 0.15}, {nil, 0.20}},
		},
		salt: commonSaltRule,
		childTaxCredit: childTaxCreditRule{
			perChild: 2200, perOtherDependent: 500,
			phaseoutStart:   map[string]float64{"mfj": 400000, "single": 200000, "hoh": 200000, "mfs": 200000},
			phaseoutPer1000: 50,
		},
		dependentCare2441:   commonDependentCareRule,
		studentLoanInterest: commonStudentLoanRule,
		medicalAGIFloorRate: 0.075,
		irsLimits: map[string]float64{
			"401k_employee":      24500,
			"hsa_family":         8750,
			"hsa_self":           4400,
			"dependent_care_fsa": 5000,
			"ss_wage_base":       184500,
		},
		idaho: commonIdahoRule,
		utah:  commonUtahRule,
	},
	2027: {
		federalBrackets: map[string][]taxBracket{
			"mfj": {
				{fptr(25400), 0.10}, {fptr(103300), 0.12}, {fptr(216700), 0.22},
				{fptr(413650), 0.24}, {fptr(525250), 0.32}, {fptr(787900), 0.35}, {nil, 0.37},
			},
			"single": {
				{fptr(12700), 0.10}, {fptr(51650), 0.12}, {fptr(108350), 0.22},
				{fptr(206825), 0.24}, {fptr(262625), 0.32}, {fptr(656600), 0.35}, {nil, 0.37},
			},
			"hoh": {
				{fptr(18150), 0.10}, {fptr(69150), 0.12}, {fptr(108350), 0.22},
				{fptr(206825), 0.24}, {fptr(262600), 0.32}, {fptr(656600), 0.35}, {nil, 0.37},
			},
			"mfs": {
				{fptr(12700), 0.10}, {fptr(51650), 0.12}, {fptr(108350), 0.22},
				{fptr(206825), 0.24}, {fptr(262625), 0.32}, {fptr(393950), 0.35}, {nil, 0.37},
			},
		},
		standardDeduction: map[string]float64{
			"mfj": 33000, "single": 16500, "hoh": 24750, "mfs": 16500,
		},
		ltcgBrackets: map[string][]taxBracket{
			"mfj":    {{fptr(101350), 0.00}, {fptr(629050), 0.15}, {nil, 0.20}},
			"single": {{fptr(50675), 0.00}, {fptr(559150), 0.15}, {nil, 0.20}},
			"hoh":    {{fptr(67850), 0.00}, {fptr(594100), 0.15}, {nil, 0.20}},
			"mfs":    {{fptr(50675), 0.00}, {fptr(314525), 0.15}, {nil, 0.20}},
		},
		salt: commonSaltRule,
		childTaxCredit: childTaxCreditRule{
			perChild: 2200, perOtherDependent: 500,
			phaseoutStart:   map[string]float64{"mfj": 400000, "single": 200000, "hoh": 200000, "mfs": 200000},
			phaseoutPer1000: 50,
		},
		dependentCare2441:   commonDependentCareRule,
		studentLoanInterest: commonStudentLoanRule,
		medicalAGIFloorRate: 0.075,
		irsLimits: map[string]float64{
			"401k_employee":      25000,
			"hsa_family":         8950,
			"hsa_self":           4500,
			"dependent_care_fsa": 5000,
			"ss_wage_base":       189000,
		},
		idaho: commonIdahoRule,
		utah:  commonUtahRule,
	},
}

func getTaxYearRules(taxYear int) (int, taxYearRule) {
	if r, ok := taxYearRules[taxYear]; ok {
		return taxYear, r
	}
	if taxYear < 2025 {
		return 2025, taxYearRules[2025]
	}
	return 2026, taxYearRules[2026]
}

func ceilDiv(numerator, denominator float64) int {
	if numerator <= 0 || denominator <= 0 {
		return 0
	}
	return int(math.Ceil(numerator / denominator))
}

func normalizeFilingStatus(raw any) string {
	cleaned := strings.ToLower(strings.TrimSpace(toString(raw)))
	if validFilingStatuses[cleaned] {
		return cleaned
	}
	return "mfj"
}

type depCountsResult struct {
	qualifyingChildrenUnder17 int
	qualifyingChildrenUnder13 int
	otherDependents           int
	totalDependents           int
}

func classifyDependents(taxYear int, rawDeps any) depCountsResult {
	var res depCountsResult
	for _, dep := range asMapSlice(rawDeps) {
		if toBool(dep["is_other_dependent"]) {
			res.otherDependents++
			continue
		}
		var age int
		if dep["birth_year"] == nil {
			if dep["age"] != nil {
				age = int(toInt64(dep["age"]))
			} else {
				age = 5
			}
		} else {
			by := int(toInt64(dep["birth_year"]))
			if by == 0 {
				age = 5
			} else {
				age = taxYear - by
			}
		}
		if age < 0 {
			continue
		}
		if age < 17 {
			res.qualifyingChildrenUnder17++
			if age < 13 {
				res.qualifyingChildrenUnder13++
			}
		} else {
			res.otherDependents++
		}
	}
	res.totalDependents = res.qualifyingChildrenUnder17 + res.otherDependents
	return res
}

type aggregatedTaxDocs struct {
	w2Wages              float64
	w2FederalWithheld    float64
	w2StateWithheld      map[string]float64
	w2FSADependentCare   float64
	hasW2                bool
	taxableInterest      float64
	ordinaryDividends    float64
	qualifiedDividends   float64
	shortTermCapGains    float64
	longTermCapGains     float64
	otherIncome          float64
	mortgageInterest     float64
	propertyTaxes        float64
	has1098              bool
	studentLoanInterest  float64
	has1098E             bool
	hsaDirectContrib     float64
	educationCredit      float64
	federalWithheldExtra float64
	stateWithheldExtra   map[string]float64
}

func aggregateTaxDocuments(docInputs any) aggregatedTaxDocs {
	out := aggregatedTaxDocs{
		w2StateWithheld:    make(map[string]float64),
		stateWithheldExtra: make(map[string]float64),
	}
	if docInputs == nil {
		return out
	}

	if m, ok := docInputs.(map[string]any); ok {
		out.w2Wages = toFloat(m["w2_wages"])
		out.w2FederalWithheld = toFloat(m["w2_federal_withheld"])
		out.w2FSADependentCare = toFloat(m["w2_fsa_dependent_care"])
		out.taxableInterest = toFloat(m["taxable_interest"])
		out.ordinaryDividends = toFloat(m["ordinary_dividends"])
		out.qualifiedDividends = toFloat(m["qualified_dividends"])
		out.shortTermCapGains = toFloat(m["short_term_cap_gains"])
		out.longTermCapGains = toFloat(m["long_term_cap_gains"])
		out.otherIncome = toFloat(m["other_income"])
		out.mortgageInterest = toFloat(m["mortgage_interest"])
		out.propertyTaxes = toFloat(m["property_taxes"])
		out.studentLoanInterest = toFloat(m["student_loan_interest"])
		out.hsaDirectContrib = toFloat(m["hsa_direct_contrib"])
		out.educationCredit = toFloat(m["education_credit"])
		out.federalWithheldExtra = toFloat(m["federal_withheld_extra"])
		out.hasW2 = toBool(m["has_w2"])
		out.has1098 = toBool(m["has_1098"])
		out.has1098E = toBool(m["has_1098e"])
		for k, v := range asFloatMap(m["w2_state_withheld"]) {
			out.w2StateWithheld[strings.ToUpper(k)] = v
		}
		for k, v := range asFloatMap(m["state_withheld_extra"]) {
			out.stateWithheldExtra[strings.ToUpper(k)] = v
		}
		return out
	}

	for _, doc := range asMapSlice(docInputs) {
		formType := strings.ToUpper(strings.TrimSpace(toString(doc["form_type"])))
		stateCode := strings.ToUpper(strings.TrimSpace(toString(doc["state_code"])))
		fields, _ := doc["extracted_fields"].(map[string]any)
		if fields == nil {
			fields = map[string]any{}
		}
		getF := func(keys ...string) float64 {
			for _, k := range keys {
				if val, exists := fields[k]; exists && val != nil && val != "" {
					return toFloat(val)
				}
			}
			return 0
		}

		switch formType {
		case "W-2":
			out.hasW2 = true
			out.w2Wages += getF("box1_wages", "wages", "box_1")
			out.w2FederalWithheld += getF("box2_fed_withheld", "federal_withheld", "box_2")
			out.w2FSADependentCare += getF("box10_dep_care", "fsa_dependent_care", "box_10")
			stTax := getF("box17_state_tax", "state_withheld", "box_17")
			st := strings.ToUpper(strings.TrimSpace(toString(fields["state_code"])))
			if st == "" {
				st = stateCode
			}
			if st != "" && stTax > 0 {
				out.w2StateWithheld[st] += stTax
			}
		case "1099-INT":
			out.taxableInterest += getF("box1_interest", "interest", "taxable_interest", "amount")
			out.federalWithheldExtra += getF("box4_fed_withheld", "federal_withheld")
		case "1099-DIV":
			ordDiv := getF("box1a_ordinary_dividends", "ordinary_dividends", "dividends", "amount")
			qualDiv := getF("box1b_qualified_dividends", "qualified_dividends")
			capDist := getF("box2a_cap_gain_dist", "capital_gain_distributions")
			out.ordinaryDividends += ordDiv
			if ordDiv > 0 {
				out.qualifiedDividends += math.Min(qualDiv, ordDiv)
			} else {
				out.qualifiedDividends += qualDiv
			}
			out.longTermCapGains += capDist
			out.federalWithheldExtra += getF("box4_fed_withheld", "federal_withheld")
		case "1099-B":
			out.shortTermCapGains += getF("short_term_gain_loss", "short_term_cap_gains", "st_gain")
			out.longTermCapGains += getF("long_term_gain_loss", "long_term_cap_gains", "lt_gain", "net_gain")
			out.federalWithheldExtra += getF("federal_withheld", "box4_fed_withheld")
		case "1099-NEC", "1099-MISC":
			out.otherIncome += getF("box1_nonemployee_comp", "other_income", "compensation", "amount")
			out.federalWithheldExtra += getF("box4_fed_withheld", "federal_withheld")
			stTax := getF("state_tax_withheld", "state_withheld")
			st := strings.ToUpper(strings.TrimSpace(toString(fields["state_code"])))
			if st == "" {
				st = stateCode
			}
			if st != "" && stTax > 0 {
				out.stateWithheldExtra[st] += stTax
			}
		case "1098":
			out.has1098 = true
			out.mortgageInterest += getF("box1_mortgage_interest", "mortgage_interest", "interest_paid", "amount")
			out.propertyTaxes += getF("box10_property_taxes", "property_taxes", "real_estate_taxes")
		case "1098-E":
			out.has1098E = true
			out.studentLoanInterest += getF("box1_student_loan_interest", "student_loan_interest", "amount")
		case "5498-SA":
			out.hsaDirectContrib += getF("box2_total_contributions", "direct_contributions", "hsa_deduction")
		case "1098-T":
			out.educationCredit += getF("estimated_credit", "education_credit")
		default:
			out.otherIncome += getF("other_income")
			out.federalWithheldExtra += getF("federal_withheld")
		}
	}

	return out
}

func computeOrdinaryBrackets(ordinaryTaxable float64, brackets []taxBracket) (float64, []map[string]any, float64) {
	taxable := math.Max(0, ordinaryTaxable)
	totalTax := 0.0
	prevBound := 0.0
	marginalRate := 0.0
	if len(brackets) > 0 {
		marginalRate = brackets[0].rate
	}
	breakdown := make([]map[string]any, 0, len(brackets))

	for _, b := range brackets {
		var inBracket float64
		if taxable <= prevBound {
			inBracket = 0
		} else if b.upper == nil {
			inBracket = taxable - prevBound
		} else {
			inBracket = math.Min(taxable, *b.upper) - prevBound
		}
		if inBracket < 0 {
			inBracket = 0
		}
		bracketTax := round2(inBracket * b.rate)
		if inBracket > 0 {
			marginalRate = b.rate
		}
		totalTax += bracketTax

		var upperVal any
		if b.upper != nil {
			upperVal = round2(*b.upper)
		}
		breakdown = append(breakdown, map[string]any{
			"rate":               b.rate,
			"rate_pct":           round2(b.rate * 100.0),
			"lower":              round2(prevBound),
			"upper":              upperVal,
			"taxable_in_bracket": round2(inBracket),
			"tax":                bracketTax,
		})
		if b.upper != nil {
			prevBound = *b.upper
		}
	}

	return round2(totalTax), breakdown, marginalRate
}

func computeLTCGTax(ordinaryTaxable, preferentialIncome float64, brackets []taxBracket) float64 {
	pref := math.Max(0, preferentialIncome)
	if pref <= 0 {
		return 0
	}
	cursor := math.Max(0, ordinaryTaxable)
	remaining := pref
	tax := 0.0

	for _, b := range brackets {
		if remaining <= 0 {
			break
		}
		var chunk float64
		if b.upper == nil {
			chunk = remaining
		} else {
			room := math.Max(0, *b.upper-cursor)
			chunk = math.Min(remaining, room)
		}
		if chunk > 0 {
			tax += round2(chunk * b.rate)
			cursor += chunk
			remaining -= chunk
		}
	}
	return round2(tax)
}

func computeSaltCap(agi float64, filingStatus string, r saltRule) float64 {
	baseCap := r.capDefault
	floorCap := r.floorDefault
	start := r.phaseoutStartDefault
	if filingStatus == "mfs" {
		baseCap = r.capMFS
		floorCap = r.floorMFS
		start = r.phaseoutStartMFS
	}
	if agi <= start {
		return round2(baseCap)
	}
	reduction := (agi - start) * r.phaseoutRate
	return round2(math.Max(floorCap, baseCap-reduction))
}

func computeStudentLoanDeduction(interestPaid, magiBeforeSLI float64, filingStatus string, r studentLoanRule) float64 {
	paid := math.Max(0, interestPaid)
	if paid <= 0 {
		return 0
	}
	bounds := r.phaseout[filingStatus]
	if bounds == nil {
		return 0
	}
	capped := math.Min(paid, r.maxDeduction)
	if magiBeforeSLI <= bounds.start {
		return round2(capped)
	}
	if magiBeforeSLI >= bounds.end {
		return 0
	}
	phaseoutRatio := (magiBeforeSLI - bounds.start) / (bounds.end - bounds.start)
	return round2(capped * (1.0 - phaseoutRatio))
}

func computeChildTaxCredit(agi float64, filingStatus string, under17, otherDeps int, r childTaxCreditRule) float64 {
	if under17 < 0 {
		under17 = 0
	}
	if otherDeps < 0 {
		otherDeps = 0
	}
	gross := float64(under17)*r.perChild + float64(otherDeps)*r.perOtherDependent
	if gross <= 0 {
		return 0
	}
	threshold, ok := r.phaseoutStart[filingStatus]
	if !ok {
		threshold = 200000
	}
	if agi <= threshold {
		return round2(gross)
	}
	thousandsOver := ceilDiv(agi-threshold, 1000.0)
	reduction := float64(thousandsOver) * r.phaseoutPer1000
	return round2(math.Max(0, gross-reduction))
}

func computeDependentCareCredit2441(agi float64, under13 int, careExpenses, fsaDepCare float64, r dependentCare2441Rule) float64 {
	if under13 <= 0 || careExpenses <= 0 {
		return 0
	}
	expenseCap := r.maxExpenseTwoPlus
	if under13 == 1 {
		expenseCap = r.maxExpenseOne
	}
	remainingCap := math.Max(0, expenseCap-math.Max(0, fsaDepCare))
	eligible := math.Min(math.Max(0, careExpenses), remainingCap)
	if eligible <= 0 {
		return 0
	}
	var rate float64
	if agi <= r.agiFloor {
		rate = r.maxRate
	} else if agi > r.agiCeiling {
		rate = r.minRate
	} else {
		steps := ceilDiv(agi-r.agiFloor, r.agiStep)
		rate = math.Max(r.minRate, r.maxRate-(0.01*float64(steps)))
	}
	return round2(eligible * rate)
}

func computeStateWorksheet(
	entry map[string]any,
	taxYear int,
	filingStatus string,
	federalAGI float64,
	federalStdDed float64,
	federalItemizedExclStateTax float64,
	depCounts depCountsResult,
	state529Contrib float64,
	otherStateDed float64,
	otherStateCredit float64,
	stateWithheld float64,
	rules taxYearRule,
) map[string]any {
	stateCode := strings.ToUpper(strings.TrimSpace(toString(entry["state"])))
	if stateCode == "" {
		stateCode = "ID"
	}
	incomeShare := 1.0
	if entry["income_share"] != nil && entry["income_share"] != "" {
		incomeShare = toFloat(entry["income_share"])
	}
	incomeShare = math.Max(0, math.Min(1.0, incomeShare))
	isPartYear := incomeShare < 1.0

	startDate := strings.TrimSpace(toString(entry["start_date"]))
	if startDate == "" {
		startDate = fmt.Sprintf("%d-01-01", taxYear)
	}
	endDate := strings.TrimSpace(toString(entry["end_date"]))
	if endDate == "" {
		endDate = fmt.Sprintf("%d-12-31", taxYear)
	}

	allocatedAGI := round2(federalAGI * incomeShare)
	stateName := stateNames[stateCode]
	if stateName == "" {
		stateName = stateCode
	}
	taxpayerCount := 1
	if filingStatus == "mfj" {
		taxpayerCount = 2
	}
	totalDeps := depCounts.totalDependents
	under17 := depCounts.qualifyingChildrenUnder17

	if stateCode == "ID" {
		id := rules.idaho
		formName := "Form 40"
		if isPartYear {
			formName = "Form 43 (Part-Year)"
		}
		baseDed := math.Max(federalStdDed, federalItemizedExclStateTax)
		allocatedDed := round2(baseDed * incomeShare)
		cap529, ok := id.cap529[filingStatus]
		if !ok {
			cap529 = 6000
		}
		ded529 := round2(math.Min(math.Max(0, state529Contrib), cap529))
		otherDed := round2(math.Max(0, otherStateDed))
		totalDed := round2(allocatedDed + ded529 + otherDed)

		taxableIncome := round2(math.Max(0, allocatedAGI-totalDed))
		grossTax := round2(taxableIncome * id.flatRate)

		idahoCTC := round2(float64(under17) * id.childTaxCredit * incomeShare)
		idahoGrocery := round2(float64(taxpayerCount+totalDeps) * id.groceryCreditPerPerson * incomeShare)
		otherCr := round2(math.Max(0, otherStateCredit))
		taxAfterNonref := math.Max(0, grossTax-idahoCTC-otherCr)
		netTax := round2(taxAfterNonref - idahoGrocery)
		totalCredits := round2(idahoCTC + idahoGrocery + otherCr)
		refundOrOwed := round2(stateWithheld - netTax)
		effRate := 0.0
		if allocatedAGI > 0 {
			effRate = round4(math.Max(0, netTax) / allocatedAGI)
		}

		return map[string]any{
			"state":                          "ID",
			"state_name":                     stateName,
			"form_name":                      formName,
			"is_part_year":                   isPartYear,
			"start_date":                     startDate,
			"end_date":                       endDate,
			"income_share":                   round4(incomeShare),
			"flat_rate":                      id.flatRate,
			"gross_agi":                      round2(federalAGI),
			"allocated_agi":                  allocatedAGI,
			"standard_or_itemized_deduction": allocatedDed,
			"state_529_contribution":         round2(math.Max(0, state529Contrib)),
			"state_529_deduction":            ded529,
			"other_state_deductions":         otherDed,
			"total_state_deductions":         totalDed,
			"taxable_income":                 taxableIncome,
			"gross_tax":                      grossTax,
			"credits_breakdown": map[string]any{
				"idaho_child_tax_credit": idahoCTC,
				"idaho_grocery_credit":   idahoGrocery,
				"other_state_credits":    otherCr,
			},
			"total_credits":        totalCredits,
			"net_tax":              netTax,
			"state_withheld":       round2(stateWithheld),
			"state_refund_or_owed": refundOrOwed,
			"effective_rate":       effRate,
		}
	}

	if stateCode == "UT" {
		ut := rules.utah
		formName := "Form TC-40"
		if isPartYear {
			formName = "Form TC-40B (Part-Year)"
		}
		otherDed := round2(math.Max(0, otherStateDed))
		fullYearTaxable := round2(math.Max(0, federalAGI-otherDed))
		allocatedTaxable := round2(fullYearTaxable * incomeShare)
		grossTax := round2(allocatedTaxable * ut.flatRate)

		utDedBase := math.Max(federalStdDed, federalItemizedExclStateTax)
		depExemptionTotal := float64(totalDeps) * ut.dependentExemption
		baseTaxpayerCredit := (utDedBase + depExemptionTotal) * ut.taxpayerCreditRate
		threshold, ok := ut.taxpayerCreditThreshold[filingStatus]
		if !ok {
			threshold = 18468
		}
		excessOverThreshold := math.Max(0, fullYearTaxable-threshold)
		phaseout := excessOverThreshold * ut.taxpayerCreditPhaseoutRate
		fullYearTaxpayerCredit := math.Max(0, baseTaxpayerCredit-phaseout)
		utahTaxpayerCredit := round2(fullYearTaxpayerCredit * incomeShare)

		beneficiaryCount := totalDeps
		if beneficiaryCount < 1 {
			beneficiaryCount = 1
		}
		capPerBen, ok := ut.my529CapPerBeneficiary[filingStatus]
		if !ok {
			capPerBen = 2410
		}
		my529Cap := capPerBen * float64(beneficiaryCount)
		eligible529 := math.Min(math.Max(0, state529Contrib), my529Cap)
		utahMy529Credit := round2(eligible529 * ut.my529CreditRate)

		otherCr := round2(math.Max(0, otherStateCredit))
		totalCredits := round2(utahTaxpayerCredit + utahMy529Credit + otherCr)
		netTax := round2(math.Max(0, grossTax-totalCredits))
		refundOrOwed := round2(stateWithheld - netTax)
		effRate := 0.0
		if allocatedAGI > 0 {
			effRate = round4(netTax / allocatedAGI)
		}

		return map[string]any{
			"state":                          "UT",
			"state_name":                     stateName,
			"form_name":                      formName,
			"is_part_year":                   isPartYear,
			"start_date":                     startDate,
			"end_date":                       endDate,
			"income_share":                   round4(incomeShare),
			"flat_rate":                      ut.flatRate,
			"gross_agi":                      round2(federalAGI),
			"allocated_agi":                  allocatedAGI,
			"standard_or_itemized_deduction": 0.0,
			"state_529_contribution":         round2(math.Max(0, state529Contrib)),
			"state_529_deduction":            0.0,
			"other_state_deductions":         otherDed,
			"total_state_deductions":         otherDed,
			"taxable_income":                 allocatedTaxable,
			"gross_tax":                      grossTax,
			"credits_breakdown": map[string]any{
				"utah_taxpayer_credit": utahTaxpayerCredit,
				"utah_my529_credit":    utahMy529Credit,
				"other_state_credits":  otherCr,
			},
			"total_credits":        totalCredits,
			"net_tax":              netTax,
			"state_withheld":       round2(stateWithheld),
			"state_refund_or_owed": refundOrOwed,
			"effective_rate":       effRate,
		}
	}

	// Generic fallback for other state codes.
	flatRate := 0.05
	formName := fmt.Sprintf("%s State Estimate", stateCode)
	if noIncomeTaxStates[stateCode] {
		flatRate = 0.0
		formName = "No State Income Tax"
	}
	allocatedDed := 0.0
	if flatRate > 0 {
		allocatedDed = round2(federalStdDed * incomeShare)
	}
	otherDed := round2(math.Max(0, otherStateDed))
	taxableIncome := 0.0
	if flatRate > 0 {
		taxableIncome = round2(math.Max(0, allocatedAGI-allocatedDed-otherDed))
	}
	grossTax := round2(taxableIncome * flatRate)
	otherCr := round2(math.Max(0, otherStateCredit))
	netTax := round2(math.Max(0, grossTax-otherCr))
	refundOrOwed := round2(stateWithheld - netTax)
	effRate := 0.0
	if allocatedAGI > 0 {
		effRate = round4(netTax / allocatedAGI)
	}

	return map[string]any{
		"state":                          stateCode,
		"state_name":                     stateName,
		"form_name":                      formName,
		"is_part_year":                   isPartYear,
		"start_date":                     startDate,
		"end_date":                       endDate,
		"income_share":                   round4(incomeShare),
		"flat_rate":                      flatRate,
		"gross_agi":                      round2(federalAGI),
		"allocated_agi":                  allocatedAGI,
		"standard_or_itemized_deduction": allocatedDed,
		"state_529_contribution":         round2(math.Max(0, state529Contrib)),
		"state_529_deduction":            0.0,
		"other_state_deductions":         otherDed,
		"total_state_deductions":         round2(allocatedDed + otherDed),
		"taxable_income":                 taxableIncome,
		"gross_tax":                      grossTax,
		"credits_breakdown": map[string]any{
			"other_state_credits": otherCr,
		},
		"total_credits":        otherCr,
		"net_tax":              netTax,
		"state_withheld":       round2(stateWithheld),
		"state_refund_or_owed": refundOrOwed,
		"effective_rate":       effRate,
	}
}

func evaluateTaxScenario(
	taxYear int,
	rules taxYearRule,
	filingStatus string,
	depCounts depCountsResult,
	residencyList []map[string]any,
	overrides map[string]any,
	incomeInputs map[string]any,
	deductionInputs map[string]any,
	docs aggregatedTaxDocs,
	activeAdjustments []map[string]any,
) map[string]any {
	var wages, fedWithheld float64
	stateWithheldMap := make(map[string]float64)

	if docs.hasW2 {
		wages = docs.w2Wages
		fedWithheld = docs.w2FederalWithheld + docs.federalWithheldExtra
		for st, val := range docs.w2StateWithheld {
			stateWithheldMap[st] = val
		}
		for st, val := range docs.stateWithheldExtra {
			stateWithheldMap[st] += val
		}
	} else {
		if incomeInputs["wages"] != nil {
			wages = toFloat(incomeInputs["wages"])
		} else {
			wages = toFloat(incomeInputs["w2_wages"])
		}
		fedWithheld = toFloat(incomeInputs["federal_withheld"]) + docs.federalWithheldExtra

		if swMap := asFloatMap(incomeInputs["state_withheld_by_state"]); len(swMap) > 0 {
			for k, v := range swMap {
				stateWithheldMap[strings.ToUpper(k)] = v
			}
		} else if swMap2 := asFloatMap(incomeInputs["state_withheld"]); len(swMap2) > 0 {
			for k, v := range swMap2 {
				stateWithheldMap[strings.ToUpper(k)] = v
			}
		} else {
			flatSW := toFloat(incomeInputs["state_withheld"])
			if flatSW > 0 && len(residencyList) > 0 {
				for _, entry := range residencyList {
					st := strings.ToUpper(strings.TrimSpace(toString(entry["state"])))
					if st == "" {
						st = "ID"
					}
					share := 1.0
					if entry["income_share"] != nil && entry["income_share"] != "" {
						share = toFloat(entry["income_share"])
					}
					share = math.Max(0, math.Min(1.0, share))
					stateWithheldMap[st] += round2(flatSW * share)
				}
			}
		}
		for st, val := range docs.stateWithheldExtra {
			stateWithheldMap[st] += val
		}
	}

	taxableInterest := toFloat(incomeInputs["taxable_interest"]) + docs.taxableInterest
	ordinaryDividends := toFloat(incomeInputs["ordinary_dividends"]) + docs.ordinaryDividends
	qualifiedDividends := toFloat(incomeInputs["qualified_dividends"]) + docs.qualifiedDividends
	shortTermCapGains := toFloat(incomeInputs["short_term_cap_gains"]) + docs.shortTermCapGains
	longTermCapGains := toFloat(incomeInputs["long_term_cap_gains"]) + docs.longTermCapGains
	otherIncome := toFloat(incomeInputs["other_income"]) + docs.otherIncome

	// 2. Base deductions & credits
	hsaDeduction := toFloat(deductionInputs["hsa_deduction"]) + docs.hsaDirectContrib
	studentLoanInterestPaid := toFloat(deductionInputs["student_loan_interest"])
	if docs.has1098E {
		studentLoanInterestPaid = docs.studentLoanInterest
	}
	otherAboveTheLine := toFloat(deductionInputs["other_adjustments"])

	mortgageInterest := toFloat(deductionInputs["mortgage_interest"])
	if docs.has1098 {
		mortgageInterest = docs.mortgageInterest
	}
	propTaxInput := toFloat(deductionInputs["property_taxes"])
	if propTaxInput == 0 && deductionInputs["property_tax"] != nil {
		propTaxInput = toFloat(deductionInputs["property_tax"])
	}
	propertyTaxes := propTaxInput + docs.propertyTaxes

	totalStateWithheldBase := 0.0
	for _, v := range stateWithheldMap {
		totalStateWithheldBase += v
	}
	stateLocalIncomeTaxes := totalStateWithheldBase
	if deductionInputs["state_local_income_taxes"] != nil && deductionInputs["state_local_income_taxes"] != "" {
		stateLocalIncomeTaxes = toFloat(deductionInputs["state_local_income_taxes"])
	}
	charitable := toFloat(deductionInputs["charitable"])
	medicalRaw := toFloat(deductionInputs["medical_expenses"])
	otherItemized := toFloat(deductionInputs["other_itemized"])
	careExpenses := toFloat(deductionInputs["dependent_care_expenses"])
	if careExpenses == 0 && deductionInputs["childcare_expenses"] != nil {
		careExpenses = toFloat(deductionInputs["childcare_expenses"])
	}
	fsaDepCare := math.Max(
		toFloat(incomeInputs["fsa_dependent_care"]),
		math.Max(toFloat(deductionInputs["fsa_dependent_care"]), docs.w2FSADependentCare),
	)
	otherCredits := toFloat(deductionInputs["other_credits"]) + docs.educationCredit

	state529Map := make(map[string]float64)
	for k, v := range asFloatMap(deductionInputs["state_529_contribs"]) {
		state529Map[strings.ToUpper(k)] = v
	}
	for k, v := range asFloatMap(deductionInputs["state_529_contributions"]) {
		if _, exists := state529Map[strings.ToUpper(k)]; !exists {
			state529Map[strings.ToUpper(k)] = v
		}
	}
	if deductionInputs["idaho_529_contrib"] != nil {
		state529Map["ID"] += toFloat(deductionInputs["idaho_529_contrib"])
	}
	if deductionInputs["utah_529_contrib"] != nil {
		state529Map["UT"] += toFloat(deductionInputs["utah_529_contrib"])
	}

	stateOtherDedMap := make(map[string]float64)
	stateOtherCreditMap := make(map[string]float64)

	// 3. Apply explicit profile overrides
	hasVal := func(m map[string]any, k string) bool {
		v, ok := m[k]
		return ok && v != nil && v != ""
	}
	if len(overrides) > 0 {
		if hasVal(overrides, "wages") {
			wages = toFloat(overrides["wages"])
		}
		if hasVal(overrides, "federal_withheld") {
			fedWithheld = toFloat(overrides["federal_withheld"])
		}
		if hasVal(overrides, "state_withheld") {
			if ovMap := asFloatMap(overrides["state_withheld"]); len(ovMap) > 0 {
				for k, v := range ovMap {
					stateWithheldMap[strings.ToUpper(k)] = v
				}
			} else {
				flatOv := toFloat(overrides["state_withheld"])
				stateWithheldMap = make(map[string]float64)
				for _, entry := range residencyList {
					st := strings.ToUpper(strings.TrimSpace(toString(entry["state"])))
					if st == "" {
						st = "ID"
					}
					share := 1.0
					if entry["income_share"] != nil && entry["income_share"] != "" {
						share = toFloat(entry["income_share"])
					}
					share = math.Max(0, math.Min(1.0, share))
					stateWithheldMap[st] = round2(flatOv * share)
				}
			}
		}
		if hasVal(overrides, "taxable_interest") {
			taxableInterest = toFloat(overrides["taxable_interest"])
		}
		if hasVal(overrides, "ordinary_dividends") {
			ordinaryDividends = toFloat(overrides["ordinary_dividends"])
		}
		if hasVal(overrides, "qualified_dividends") {
			qualifiedDividends = toFloat(overrides["qualified_dividends"])
		}
		if hasVal(overrides, "short_term_cap_gains") {
			shortTermCapGains = toFloat(overrides["short_term_cap_gains"])
		}
		if hasVal(overrides, "long_term_cap_gains") {
			longTermCapGains = toFloat(overrides["long_term_cap_gains"])
		}
		if hasVal(overrides, "other_income") {
			otherIncome = toFloat(overrides["other_income"])
		}
		if hasVal(overrides, "hsa_deduction") {
			hsaDeduction = toFloat(overrides["hsa_deduction"])
		}
		if hasVal(overrides, "student_loan_interest") {
			studentLoanInterestPaid = toFloat(overrides["student_loan_interest"])
		}
		if hasVal(overrides, "other_adjustments") {
			otherAboveTheLine = toFloat(overrides["other_adjustments"])
		}
		if hasVal(overrides, "mortgage_interest") {
			mortgageInterest = toFloat(overrides["mortgage_interest"])
		}
		if hasVal(overrides, "property_taxes") {
			propertyTaxes = toFloat(overrides["property_taxes"])
		}
		if hasVal(overrides, "state_local_income_taxes") {
			stateLocalIncomeTaxes = toFloat(overrides["state_local_income_taxes"])
		}
		if hasVal(overrides, "charitable") {
			charitable = toFloat(overrides["charitable"])
		}
		if hasVal(overrides, "medical_expenses") {
			medicalRaw = toFloat(overrides["medical_expenses"])
		}
		if hasVal(overrides, "dependent_care_expenses") {
			careExpenses = toFloat(overrides["dependent_care_expenses"])
		}
		if hasVal(overrides, "fsa_dependent_care") {
			fsaDepCare = toFloat(overrides["fsa_dependent_care"])
		}
		if hasVal(overrides, "other_credits") {
			otherCredits = toFloat(overrides["other_credits"])
		}
		if hasVal(overrides, "idaho_529_contrib") {
			state529Map["ID"] = toFloat(overrides["idaho_529_contrib"])
		}
		if hasVal(overrides, "utah_529_contrib") {
			state529Map["UT"] = toFloat(overrides["utah_529_contrib"])
		}
		for k, v := range asFloatMap(overrides["state_529_contribs"]) {
			state529Map[strings.ToUpper(k)] = v
		}
	}

	// 4. Apply active tax adjustments
	primaryState := "ID"
	if len(residencyList) > 0 {
		if st := strings.ToUpper(strings.TrimSpace(toString(residencyList[0]["state"]))); st != "" {
			primaryState = st
		}
	}
	for _, adj := range activeAdjustments {
		adjType := strings.ToLower(strings.TrimSpace(toString(adj["adjustment_type"])))
		amt := math.Max(0, toFloat(adj["amount"]))
		st := strings.ToUpper(strings.TrimSpace(toString(adj["state_code"])))
		if amt <= 0 {
			continue
		}
		switch adjType {
		case "pretax_401k":
			wages = math.Max(0, wages-amt)
		case "hsa_contrib":
			hsaDeduction += amt
		case "state_529":
			targetSt := st
			if targetSt == "" {
				targetSt = primaryState
			}
			state529Map[targetSt] += amt
		case "dependent_care_2441":
			careExpenses += amt
		case "charitable":
			charitable += amt
		case "mortgage_interest":
			mortgageInterest += amt
		case "student_loan_interest":
			studentLoanInterestPaid += amt
		case "other_deduction":
			if st != "" {
				stateOtherDedMap[st] += amt
			} else {
				otherAboveTheLine += amt
			}
		case "other_credit":
			if st != "" {
				stateOtherCreditMap[st] += amt
			} else {
				otherCredits += amt
			}
		case "w4_extra_withholding":
			if st != "" {
				stateWithheldMap[st] += amt
			} else {
				fedWithheld += amt
			}
		}
	}

	// 5. Form 1040 Income Lines
	line1aWages := round2(math.Max(0, wages))
	line2bTaxableInterest := round2(math.Max(0, taxableInterest))
	line3bOrdinaryDividends := round2(math.Max(0, ordinaryDividends))
	line3aQualifiedDividends := round2(math.Min(math.Max(0, qualifiedDividends), line3bOrdinaryDividends))

	rawCapGains := shortTermCapGains + longTermCapGains
	capLossLimit := -3000.0
	if filingStatus == "mfs" {
		capLossLimit = -1500.0
	}
	line7CapGains := round2(math.Max(capLossLimit, rawCapGains))
	netPositiveLTCG := math.Max(0, longTermCapGains+math.Min(0, shortTermCapGains))
	line8OtherIncome := round2(otherIncome)

	line9TotalIncome := round2(math.Max(0, line1aWages+line2bTaxableInterest+line3bOrdinaryDividends+line7CapGains+line8OtherIncome))

	// 6. Schedule 1 Above-the-Line Adjustments -> Line 11 AGI
	hsaAdj := round2(math.Max(0, hsaDeduction))
	otherATL := round2(math.Max(0, otherAboveTheLine))
	magiBeforeSLI := math.Max(0, line9TotalIncome-hsaAdj-otherATL)
	sliDeduction := computeStudentLoanDeduction(studentLoanInterestPaid, magiBeforeSLI, filingStatus, rules.studentLoanInterest)
	line10Adjustments := round2(hsaAdj + sliDeduction + otherATL)
	line11AGI := round2(math.Max(0, line9TotalIncome-line10Adjustments))

	// 7. Standard vs Itemized Deduction (Line 12)
	standardDeduction := round2(rules.standardDeduction[filingStatus])
	saltRaw := round2(math.Max(0, propertyTaxes) + math.Max(0, stateLocalIncomeTaxes))
	saltCap := computeSaltCap(line11AGI, filingStatus, rules.salt)
	saltCapped := round2(math.Min(saltRaw, saltCap))

	medicalFloor := round2(line11AGI * rules.medicalAGIFloorRate)
	medicalDeductible := round2(math.Max(0, medicalRaw-medicalFloor))

	mortgageIntQ := round2(math.Max(0, mortgageInterest))
	charitableQ := round2(math.Max(0, charitable))
	otherItemizedQ := round2(math.Max(0, otherItemized))

	itemizedDeduction := round2(mortgageIntQ + saltCapped + charitableQ + medicalDeductible + otherItemizedQ)

	forceMethod := ""
	if overrides != nil {
		forceMethod = strings.ToLower(strings.TrimSpace(toString(overrides["force_deduction_method"])))
	}
	var deductionWinner string
	var line12Deduction float64
	switch {
	case forceMethod == "itemized":
		deductionWinner = "itemized"
		line12Deduction = itemizedDeduction
	case forceMethod == "standard":
		deductionWinner = "standard"
		line12Deduction = standardDeduction
	case itemizedDeduction > standardDeduction:
		deductionWinner = "itemized"
		line12Deduction = itemizedDeduction
	default:
		deductionWinner = "standard"
		line12Deduction = standardDeduction
	}

	saltExclStateIncome := round2(math.Min(math.Max(0, propertyTaxes), saltCap))
	federalItemizedExclStateIncomeTax := round2(mortgageIntQ + saltExclStateIncome + charitableQ + medicalDeductible + otherItemizedQ)

	// 8. Line 15 Taxable Income & Line 16 Tax
	line15TaxableIncome := round2(math.Max(0, line11AGI-line12Deduction))
	preferentialIncome := math.Min(line15TaxableIncome, line3aQualifiedDividends+netPositiveLTCG)
	ordinaryTaxable := math.Max(0, line15TaxableIncome-preferentialIncome)

	ordinaryTax, bracketBreakdown, marginalRate := computeOrdinaryBrackets(ordinaryTaxable, rules.federalBrackets[filingStatus])
	ltcgTax := computeLTCGTax(ordinaryTaxable, preferentialIncome, rules.ltcgBrackets[filingStatus])
	line16Tax := round2(ordinaryTax + ltcgTax)

	// 9. Federal Tax Credits -> Line 24 Total Tax & Line 25 Withheld
	childTaxCredit := computeChildTaxCredit(line11AGI, filingStatus, depCounts.qualifyingChildrenUnder17, depCounts.otherDependents, rules.childTaxCredit)
	depCareCredit2441 := computeDependentCareCredit2441(line11AGI, depCounts.qualifyingChildrenUnder13, careExpenses, fsaDepCare, rules.dependentCare2441)
	otherCreditsQ := round2(math.Max(0, otherCredits))
	totalCredits := round2(childTaxCredit + depCareCredit2441 + otherCreditsQ)

	line24TotalTax := round2(math.Max(0, line16Tax-totalCredits))
	line25Withheld := round2(math.Max(0, fedWithheld))
	federalRefundOrOwed := round2(line25Withheld - line24TotalTax)
	effectiveRate := 0.0
	if line9TotalIncome > 0 {
		effectiveRate = round4(line24TotalTax / line9TotalIncome)
	}

	federalResult := map[string]any{
		"line_1a_wages":               line1aWages,
		"line_2b_taxable_interest":    line2bTaxableInterest,
		"line_3a_qualified_dividends": line3aQualifiedDividends,
		"line_3b_ordinary_dividends":  line3bOrdinaryDividends,
		"line_7_cap_gains":            line7CapGains,
		"line_8_other_income":         line8OtherIncome,
		"line_9_total_income":         line9TotalIncome,
		"line_10_adjustments":         line10Adjustments,
		"adjustments_breakdown": map[string]any{
			"hsa_deduction":         hsaAdj,
			"student_loan_interest": sliDeduction,
			"other_above_the_line":  otherATL,
		},
		"line_11_agi":        line11AGI,
		"standard_deduction": standardDeduction,
		"itemized_deduction": itemizedDeduction,
		"deduction_winner":   deductionWinner,
		"itemized_breakdown": map[string]any{
			"mortgage_interest":  mortgageIntQ,
			"salt_raw":           saltRaw,
			"salt_cap":           saltCap,
			"salt_capped":        saltCapped,
			"charitable":         charitableQ,
			"medical_raw":        round2(math.Max(0, medicalRaw)),
			"medical_deductible": medicalDeductible,
			"other_itemized":     otherItemizedQ,
		},
		"line_12_deduction":          line12Deduction,
		"line_15_taxable_income":     line15TaxableIncome,
		"ordinary_tax":               ordinaryTax,
		"ltcg_tax":                   ltcgTax,
		"line_16_tax":                line16Tax,
		"bracket_breakdown":          bracketBreakdown,
		"marginal_rate":              marginalRate,
		"effective_rate":             effectiveRate,
		"child_tax_credit":           childTaxCredit,
		"dependent_care_credit_2441": depCareCredit2441,
		"other_credits":              otherCreditsQ,
		"total_credits":              totalCredits,
		"line_24_total_tax":          line24TotalTax,
		"line_25_withheld":           line25Withheld,
		"federal_refund_or_owed":     federalRefundOrOwed,
	}

	// 10. Multi-State Worksheets
	stateResults := make([]map[string]any, 0, len(residencyList))
	totalStateTax := 0.0
	totalStateWithheld := 0.0
	totalStateRefundOrOwed := 0.0
	for _, entry := range residencyList {
		st := strings.ToUpper(strings.TrimSpace(toString(entry["state"])))
		if st == "" {
			st = "ID"
		}
		ws := computeStateWorksheet(
			entry,
			taxYear,
			filingStatus,
			line11AGI,
			standardDeduction,
			federalItemizedExclStateIncomeTax,
			depCounts,
			state529Map[st],
			stateOtherDedMap[st],
			stateOtherCreditMap[st],
			stateWithheldMap[st],
			rules,
		)
		stateResults = append(stateResults, ws)
		totalStateTax += toFloat(ws["net_tax"])
		totalStateWithheld += toFloat(ws["state_withheld"])
		totalStateRefundOrOwed += toFloat(ws["state_refund_or_owed"])
	}
	totalStateTax = round2(totalStateTax)
	totalStateWithheld = round2(totalStateWithheld)
	totalStateRefundOrOwed = round2(totalStateRefundOrOwed)
	combinedTax := round2(line24TotalTax + totalStateTax)
	combinedWithheld := round2(line25Withheld + totalStateWithheld)
	combinedRefundOrOwed := round2(federalRefundOrOwed + totalStateRefundOrOwed)
	combinedEffRate := 0.0
	if line9TotalIncome > 0 {
		combinedEffRate = round4(math.Max(0, combinedTax) / line9TotalIncome)
	}

	return map[string]any{
		"federal": federalResult,
		"states":  stateResults,
		"combined": map[string]any{
			"total_federal_tax":       line24TotalTax,
			"total_state_tax":         totalStateTax,
			"total_tax":               combinedTax,
			"total_withheld":          combinedWithheld,
			"total_state_withheld":    totalStateWithheld,
			"state_refund_or_owed":    totalStateRefundOrOwed,
			"combined_refund_or_owed": combinedRefundOrOwed,
			"combined_effective_rate": combinedEffRate,
		},
	}
}

func formatCommaMoney(v float64) string {
	neg := v < 0
	abs := math.Abs(round2(v))
	whole := int64(abs)
	cents := int64(math.Round((abs - float64(whole)) * 100))
	if cents >= 100 {
		whole++
		cents -= 100
	}
	s := fmt.Sprintf("%d", whole)
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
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
	fmt.Fprintf(&b, ".%02d", cents)
	return b.String()
}

func computeW4Tuner(federalRefundOrOwed float64, remainingPayPeriods int) map[string]any {
	gap := round2(federalRefundOrOwed)
	periods := remainingPayPeriods
	if periods < 1 {
		periods = 1
	}

	var status, guidance string
	var step4c, step3 float64

	switch {
	case math.Abs(gap) <= w4Tolerance:
		status = "on_target"
		kind := "balance due"
		if gap >= 0 {
			kind = "refund"
		}
		guidance = fmt.Sprintf(
			"Federal withholding is on target (projected %s of $%s, within the ±$250 sweet spot). No Form W-4 changes needed.",
			kind,
			formatCommaMoney(math.Abs(gap)),
		)
	case gap < -w4Tolerance:
		status = "under_withheld"
		shortfall := math.Abs(gap)
		step4c = round2(shortfall / float64(periods))
		plural := "s"
		if periods == 1 {
			plural = ""
		}
		guidance = fmt.Sprintf(
			"Projected to owe $%s in federal tax. Add $%s per paycheck on Form W-4 Step 4(c) (Extra Withholding) across the remaining %d pay period%s to reach break-even.",
			formatCommaMoney(shortfall),
			formatCommaMoney(step4c),
			periods,
			plural,
		)
	default:
		status = "over_withheld"
		step3 = round2(gap)
		perCheckBoost := round2(gap / float64(periods))
		guidance = fmt.Sprintf(
			"Projected federal refund of $%s (over-withholding by ~$%s/paycheck). Increase Form W-4 Step 3 (Claim Dependents / Credits) by $%s annually—or reduce existing Step 4(c) extra withholding—to keep more cash in each paycheck.",
			formatCommaMoney(gap),
			formatCommaMoney(perCheckBoost),
			formatCommaMoney(step3),
		)
	}

	return map[string]any{
		"federal_gap":                           gap,
		"remaining_pay_periods":                 periods,
		"recommended_step4c_extra_per_paycheck": step4c,
		"recommended_step3_credit_adjustment":   step3,
		"status":                                status,
		"guidance":                              guidance,
	}
}

// computeFullTaxEstimate runs the pure Federal Form 1040 + Idaho/Utah multi-state tax engine,
// W-4 withholding tuner, and strategy savings comparison.
func computeFullTaxEstimate(
	taxYear int,
	profile map[string]any,
	incomeInputs map[string]any,
	deductionInputs map[string]any,
	documentInputs any,
	adjustments []map[string]any,
	remainingPayPeriods int,
) map[string]any {
	rulesYear, rules := getTaxYearRules(taxYear)
	if profile == nil {
		profile = map[string]any{}
	}
	filingStatus := normalizeFilingStatus(profile["filing_status"])
	depCounts := classifyDependents(taxYear, profile["dependents"])

	residencyList := asMapSlice(profile["state_residency"])
	if len(residencyList) == 0 {
		residencyList = []map[string]any{
			{
				"state":        "ID",
				"start_date":   fmt.Sprintf("%d-01-01", taxYear),
				"end_date":     fmt.Sprintf("%d-12-31", taxYear),
				"income_share": 1.0,
			},
		}
	}

	overrides, _ := profile["overrides"].(map[string]any)
	if overrides == nil {
		overrides = map[string]any{}
	}
	if incomeInputs == nil {
		incomeInputs = map[string]any{}
	}
	if deductionInputs == nil {
		deductionInputs = map[string]any{}
	}
	docs := aggregateTaxDocuments(documentInputs)

	appliedAdjustments := make([]map[string]any, 0, len(adjustments))
	appliedTitles := make([]string, 0, len(adjustments))
	for _, a := range adjustments {
		if a != nil && toBool(a["is_applied"]) {
			appliedAdjustments = append(appliedAdjustments, a)
			appliedTitles = append(appliedTitles, toString(a["title"]))
		}
	}

	baselineEval := evaluateTaxScenario(
		taxYear, rules, filingStatus, depCounts, residencyList,
		overrides, incomeInputs, deductionInputs, docs, nil,
	)

	activeEval := baselineEval
	if len(appliedAdjustments) > 0 {
		activeEval = evaluateTaxScenario(
			taxYear, rules, filingStatus, depCounts, residencyList,
			overrides, incomeInputs, deductionInputs, docs, appliedAdjustments,
		)
	}

	baseFed := baselineEval["federal"].(map[string]any)
	actFed := activeEval["federal"].(map[string]any)
	baseComb := baselineEval["combined"].(map[string]any)
	actComb := activeEval["combined"].(map[string]any)

	federalSavings := round2(toFloat(baseFed["line_24_total_tax"]) - toFloat(actFed["line_24_total_tax"]))
	stateSavings := round2(toFloat(baseComb["total_state_tax"]) - toFloat(actComb["total_state_tax"]))
	totalSavings := round2(federalSavings + stateSavings)

	w4Tuner := computeW4Tuner(toFloat(actFed["federal_refund_or_owed"]), remainingPayPeriods)

	irsLimitsCopy := make(map[string]any, len(rules.irsLimits))
	for k, v := range rules.irsLimits {
		irsLimitsCopy[k] = v
	}

	return map[string]any{
		"tax_year":                     taxYear,
		"rules_year":                   rulesYear,
		"filing_status":                filingStatus,
		"qualifying_children_under_17": depCounts.qualifyingChildrenUnder17,
		"qualifying_children_under_13": depCounts.qualifyingChildrenUnder13,
		"other_dependents":             depCounts.otherDependents,
		"total_dependents":             depCounts.totalDependents,
		"federal":                      actFed,
		"states":                       activeEval["states"],
		"combined":                     actComb,
		"w4_tuner":                     w4Tuner,
		"baseline": map[string]any{
			"federal_total_tax":       baseFed["line_24_total_tax"],
			"federal_refund_or_owed":  baseFed["federal_refund_or_owed"],
			"state_total_tax":         baseComb["total_state_tax"],
			"state_refund_or_owed":    baseComb["state_refund_or_owed"],
			"combined_total_tax":      baseComb["total_tax"],
			"combined_refund_or_owed": baseComb["combined_refund_or_owed"],
		},
		"strategy_impact": map[string]any{
			"federal_savings": federalSavings,
			"state_savings":   stateSavings,
			"total_savings":   totalSavings,
			"applied_count":   len(appliedAdjustments),
			"applied_titles":  appliedTitles,
		},
		"irs_limits": irsLimitsCopy,
	}
}

// estimateSingleAdjustmentSavings returns exact marginal (federalSavings, stateSavings) of adding one adjustment.
func estimateSingleAdjustmentSavings(
	taxYear int,
	profile map[string]any,
	incomeInputs map[string]any,
	deductionInputs map[string]any,
	documentInputs any,
	candidateAdjustment map[string]any,
	existingAdjustments []map[string]any,
) (float64, float64) {
	appliedBase := make([]map[string]any, 0, len(existingAdjustments)+1)
	for _, a := range existingAdjustments {
		if a != nil && toBool(a["is_applied"]) {
			appliedBase = append(appliedBase, a)
		}
	}

	before := computeFullTaxEstimate(taxYear, profile, incomeInputs, deductionInputs, documentInputs, appliedBase, 1)

	candidateApplied := make(map[string]any, len(candidateAdjustment)+1)
	for k, v := range candidateAdjustment {
		candidateApplied[k] = v
	}
	candidateApplied["is_applied"] = true

	withCand := make([]map[string]any, len(appliedBase)+1)
	copy(withCand, appliedBase)
	withCand[len(appliedBase)] = candidateApplied

	after := computeFullTaxEstimate(taxYear, profile, incomeInputs, deductionInputs, documentInputs, withCand, 1)

	beforeFed := before["federal"].(map[string]any)
	afterFed := after["federal"].(map[string]any)
	beforeComb := before["combined"].(map[string]any)
	afterComb := after["combined"].(map[string]any)

	fedSavings := round2(toFloat(beforeFed["line_24_total_tax"]) - toFloat(afterFed["line_24_total_tax"]))
	stateSavings := round2(toFloat(beforeComb["total_state_tax"]) - toFloat(afterComb["total_state_tax"]))
	return math.Max(0, fedSavings), math.Max(0, stateSavings)
}

// ---------------------------------------------------------------------------
// Generic map/slice extraction helpers for JSONB & API inputs
// ---------------------------------------------------------------------------

func asMapSlice(v any) []map[string]any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case []map[string]any:
		return x
	case []any:
		out := make([]map[string]any, 0, len(x))
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func asFloatMap(v any) map[string]float64 {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case map[string]float64:
		out := make(map[string]float64, len(x))
		for k, val := range x {
			out[k] = val
		}
		return out
	case map[string]any:
		out := make(map[string]float64, len(x))
		for k, val := range x {
			out[k] = toFloat(val)
		}
		return out
	default:
		return nil
	}
}
