package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ScheduleBudgetSpec describes the cadence, weekday/nth-weekday schedule,
// base monthly budget amount, due month (for annual/periodic items), and 5-weekend scaling.
type ScheduleBudgetSpec struct {
	Cadence             string
	AmountType          string // "fixed" | "variable"
	ExpectedAmount      float64
	PerOccurrenceAmount *float64
	DueDay              *int
	DueMonth            *int   // 1=Jan..12=Dec (for annual/semi_annual/quarterly due-month auto-injection)
	ScheduleMode        string // "day_of_month" | "weekdays" | "nth_weekday"
	ScheduleWeekdays    []int  // 0=Sun..6=Sat
	ScheduleNth         *int   // 1..5 or -1 (Last)
	ScaleFiveWeekends   bool
}

// ScaledBudgetResult holds the calendar-scaled monthly total, occurrence dates,
// per-occurrence target, and human-readable scaling badge.
type ScaledBudgetResult struct {
	MonthlyAmount       float64     `json:"monthly_amount"`
	PerOccurrenceAmount float64     `json:"per_occurrence_amount"`
	OccurrenceCount     int         `json:"occurrence_count"`
	ScheduledDates      []time.Time `json:"-"`
	ScheduledISOs       []string    `json:"scheduled_dates"`
	ScaleNote           string      `json:"scale_note"`
	IsMultiEntry        bool        `json:"is_multi_entry"`
	IsDueThisMonth      bool        `json:"is_due_this_month"`
}

var weekdayNames = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
var weekdayPluralNames = [7]string{"Sundays", "Mondays", "Tuesdays", "Wednesdays", "Thursdays", "Fridays", "Saturdays"}

func normalizeWeekdays(days []int) []int {
	seen := make(map[int]bool)
	out := make([]int, 0, len(days))
	for _, d := range days {
		if d >= 0 && d <= 6 && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	sort.Ints(out)
	return out
}

func parseWeekdaysFromAny(raw any) []int {
	if raw == nil {
		return []int{}
	}
	switch v := raw.(type) {
	case []int:
		return normalizeWeekdays(v)
	case []int16:
		out := make([]int, 0, len(v))
		for _, n := range v {
			out = append(out, int(n))
		}
		return normalizeWeekdays(out)
	case []int32:
		out := make([]int, 0, len(v))
		for _, n := range v {
			out = append(out, int(n))
		}
		return normalizeWeekdays(out)
	case []int64:
		out := make([]int, 0, len(v))
		for _, n := range v {
			out = append(out, int(n))
		}
		return normalizeWeekdays(out)
	case []any:
		out := make([]int, 0, len(v))
		for _, item := range v {
			out = append(out, int(toInt64(item)))
		}
		return normalizeWeekdays(out)
	default:
		return []int{}
	}
}

func weekdaysToInt16(days []int) []int16 {
	norm := normalizeWeekdays(days)
	out := make([]int16, 0, len(norm))
	for _, d := range norm {
		out = append(out, int16(d))
	}
	return out
}

// CountWeekdaysInMonth returns all UTC dates in (year, month) whose weekday is in weekdays (0=Sun..6=Sat).
func CountWeekdaysInMonth(year int, month time.Month, weekdays []int) []time.Time {
	norm := normalizeWeekdays(weekdays)
	if len(norm) == 0 {
		return nil
	}
	want := make(map[time.Weekday]bool, len(norm))
	for _, w := range norm {
		want[time.Weekday(w)] = true
	}
	dim := daysInMonth(year, month)
	out := make([]time.Time, 0, 10)
	for d := 1; d <= dim; d++ {
		dt := time.Date(year, month, d, 0, 0, 0, 0, time.UTC)
		if want[dt.Weekday()] {
			out = append(out, dt)
		}
	}
	return out
}

// NthWeekdayDateInMonth returns the Nth (1..5 or -1 for Last) occurrence of weekday (0=Sun..6=Sat) in the month.
func NthWeekdayDateInMonth(year int, month time.Month, nth int, weekday int) (time.Time, bool) {
	if weekday < 0 || weekday > 6 {
		return time.Time{}, false
	}
	dates := CountWeekdaysInMonth(year, month, []int{weekday})
	if len(dates) == 0 {
		return time.Time{}, false
	}
	if nth == -1 {
		return dates[len(dates)-1], true
	}
	if nth >= 1 && nth <= len(dates) {
		return dates[nth-1], true
	}
	return time.Time{}, false
}

// CountWeekendsInMonth returns the number of weekends (Saturdays) in a calendar month (4 or 5).
func CountWeekendsInMonth(year int, month time.Month) int {
	return len(CountWeekdaysInMonth(year, month, []int{int(time.Saturday)}))
}

func nthLabel(nth int) string {
	switch nth {
	case 1:
		return "1st"
	case 2:
		return "2nd"
	case 3:
		return "3rd"
	case 4:
		return "4th"
	case 5:
		return "5th"
	case -1:
		return "Last"
	default:
		return ""
	}
}

func fmtDollarCompact(v float64) string {
	r := round2(v)
	if math.Abs(r-math.Round(r)) < 0.005 {
		return fmt.Sprintf("$%d", int64(math.Round(r)))
	}
	return fmt.Sprintf("$%.2f", r)
}

// ComputeScaledMonthlyAmount computes the exact calendar-scaled monthly budget amount,
// scheduled target dates, and human-readable scaling badge for a month.
func ComputeScaledMonthlyAmount(spec ScheduleBudgetSpec, monthStart time.Time) ScaledBudgetResult {
	ms := normalizeMonthStart(monthStart)
	y, m := ms.Year(), ms.Month()
	cadence := strings.ToLower(strings.TrimSpace(spec.Cadence))
	if cadence == "" {
		cadence = "monthly"
	}
	mode := strings.ToLower(strings.TrimSpace(spec.ScheduleMode))
	if mode == "" {
		mode = "day_of_month"
	}
	weekdays := normalizeWeekdays(spec.ScheduleWeekdays)

	toISOs := func(dates []time.Time) []string {
		out := make([]string, 0, len(dates))
		for _, dt := range dates {
			out = append(out, dt.Format("2006-01-02"))
		}
		return out
	}

	// Sub-monthly cadences: Weekly & Biweekly divide Total Monthly Budget (based on a standard
	// 4-week / 2-occurrence month) by occurrences, keeping a 4-week month at 1x total_monthly
	// and automatically adjusting up by +1 occurrence in a 5-week / 3-occurrence month.
	if cadence == "weekly" {
		targetWeekdays := weekdays
		if len(targetWeekdays) == 0 {
			targetWeekdays = []int{int(time.Friday)}
		}
		dates := CountWeekdaysInMonth(y, m, targetWeekdays)
		count := len(dates)
		if count == 0 {
			count = 4 * len(targetWeekdays)
		}
		stdCount := 4 * len(targetWeekdays)
		baseMonthly := round2(math.Max(0, spec.ExpectedAmount))
		var perOcc float64
		if baseMonthly > 0 {
			perOcc = round2(baseMonthly / float64(stdCount))
		} else if spec.PerOccurrenceAmount != nil && *spec.PerOccurrenceAmount > 0 {
			perOcc = round2(*spec.PerOccurrenceAmount)
		}
		var total float64
		if count == stdCount && baseMonthly > 0 {
			total = baseMonthly
		} else {
			total = round2(perOcc * float64(count))
		}
		perOccTarget := round2(total / float64(count))
		var note string
		if count > stdCount && len(targetWeekdays) == 1 {
			note = fmt.Sprintf("%d %s · %s/occ", count, weekdayPluralNames[targetWeekdays[0]], fmtDollarCompact(perOccTarget))
		} else {
			note = fmt.Sprintf("%s/occ (%d×)", fmtDollarCompact(perOccTarget), count)
		}
		return ScaledBudgetResult{
			MonthlyAmount:       total,
			PerOccurrenceAmount: perOccTarget,
			OccurrenceCount:     count,
			ScheduledDates:      dates,
			ScheduledISOs:       toISOs(dates),
			ScaleNote:           note,
			IsMultiEntry:        true,
			IsDueThisMonth:      true,
		}
	}

	if cadence == "biweekly" {
		targetWeekdays := weekdays
		if len(targetWeekdays) == 0 {
			targetWeekdays = []int{int(time.Friday)}
		}
		allDates := CountWeekdaysInMonth(y, m, targetWeekdays)
		// Biweekly picks every other occurrence (0, 2, 4 -> 2 occurrences in 4-week months, 3 in 5-week months)
		biDates := make([]time.Time, 0, 3)
		for idx := 0; idx < len(allDates); idx += 2 {
			biDates = append(biDates, allDates[idx])
		}
		count := len(biDates)
		if count == 0 {
			count = 2
		}
		baseMonthly := round2(math.Max(0, spec.ExpectedAmount))
		var perOcc float64
		if baseMonthly > 0 {
			perOcc = round2(baseMonthly / 2.0)
		} else if spec.PerOccurrenceAmount != nil && *spec.PerOccurrenceAmount > 0 {
			perOcc = round2(*spec.PerOccurrenceAmount)
		}
		var total float64
		if count == 2 && baseMonthly > 0 {
			total = baseMonthly
		} else {
			total = round2(perOcc * float64(count))
		}
		perOccTarget := round2(total / float64(count))
		note := fmt.Sprintf("%s/occ (%d×)", fmtDollarCompact(perOccTarget), count)
		return ScaledBudgetResult{
			MonthlyAmount:       total,
			PerOccurrenceAmount: perOccTarget,
			OccurrenceCount:     count,
			ScheduledDates:      biDates,
			ScheduledISOs:       toISOs(biDates),
			ScaleNote:           note,
			IsMultiEntry:        true,
			IsDueThisMonth:      true,
		}
	}

	// Periodic / Annual items: ZERO 1/12th monthly sinking-fund math!
	// Auto-injected in FULL only in their due month(s); $0 in all other months.
	if cadence == "quarterly" || cadence == "semi_annual" || cadence == "annual" {
		dueThisMonth := isPeriodicDueInMonth(cadence, spec.DueMonth, int(m))
		fullAmt := round2(math.Max(0, spec.ExpectedAmount))
		if !dueThisMonth {
			return ScaledBudgetResult{
				MonthlyAmount:       0,
				PerOccurrenceAmount: fullAmt,
				OccurrenceCount:     0,
				ScheduledDates:      nil,
				ScheduledISOs:       []string{},
				ScaleNote:           "",
				IsMultiEntry:        false,
				IsDueThisMonth:      false,
			}
		}
		var dates []time.Time
		if spec.DueDay != nil && *spec.DueDay >= 1 {
			dd := *spec.DueDay
			if dim := daysInMonth(y, m); dd > dim {
				dd = dim
			}
			dates = []time.Time{time.Date(y, m, dd, 0, 0, 0, 0, time.UTC)}
		}
		return ScaledBudgetResult{
			MonthlyAmount:       fullAmt,
			PerOccurrenceAmount: fullAmt,
			OccurrenceCount:     1,
			ScheduledDates:      dates,
			ScheduledISOs:       toISOs(dates),
			ScaleNote:           fmt.Sprintf("Annual · Due %s", m.String()[:3]),
			IsMultiEntry:        false,
			IsDueThisMonth:      true,
		}
	}

	// Monthly cadence
	base := round2(math.Max(0, spec.ExpectedAmount))
	var dates []time.Time
	var note string

	if mode == "nth_weekday" && spec.ScheduleNth != nil && len(weekdays) > 0 {
		parts := make([]string, 0, len(weekdays))
		for _, w := range weekdays {
			if dt, ok := NthWeekdayDateInMonth(y, m, *spec.ScheduleNth, w); ok {
				dates = append(dates, dt)
				parts = append(parts, fmt.Sprintf("%s %s (%s)", nthLabel(*spec.ScheduleNth), weekdayNames[w], dt.Format("Jan 2")))
			}
		}
		if len(parts) > 0 {
			note = strings.Join(parts, ", ")
		}
	} else if spec.DueDay != nil && *spec.DueDay >= 1 {
		dim := daysInMonth(y, m)
		dd := *spec.DueDay
		if dd > dim {
			dd = dim
		}
		dates = []time.Time{time.Date(y, m, dd, 0, 0, 0, 0, time.UTC)}
	}

	scaled := base
	if spec.ScaleFiveWeekends {
		wknds := CountWeekendsInMonth(y, m)
		if wknds >= 5 {
			scaled = round2(base * 5.0 / 4.0)
			wkNote := fmt.Sprintf("5-weekend month (5/4× %s = %s)", fmtDollarCompact(base), fmtDollarCompact(scaled))
			if note != "" {
				note = note + " · " + wkNote
			} else {
				note = wkNote
			}
		} else if note == "" {
			note = "4-weekend month (base)"
		}
	}

	return ScaledBudgetResult{
		MonthlyAmount:       scaled,
		PerOccurrenceAmount: scaled,
		OccurrenceCount:     1,
		ScheduledDates:      dates,
		ScheduledISOs:       toISOs(dates),
		ScaleNote:           note,
		IsMultiEntry:        strings.EqualFold(spec.AmountType, "variable"),
		IsDueThisMonth:      true,
	}
}

func isPeriodicDueInMonth(cadence string, dueMonth *int, monthNum int) bool {
	if dueMonth == nil || *dueMonth < 1 || *dueMonth > 12 {
		return false
	}
	dm := *dueMonth
	switch strings.ToLower(strings.TrimSpace(cadence)) {
	case "annual":
		return monthNum == dm
	case "semi_annual":
		second := ((dm + 5) % 12) + 1
		return monthNum == dm || monthNum == second
	case "quarterly":
		return ((monthNum - dm + 12) % 3) == 0
	default:
		return false
	}
}

// MatchTxCandidate represents a ledger transaction evaluated by the schedule auto-matcher.
type MatchTxCandidate struct {
	ID           int64
	PostedDate   time.Time
	Amount       float64 // signed (negative for outflow)
	MerchantName string
	Description  string
	AccountID    int64
	IsTransfer   bool
}

// ScheduleMatchRule captures the term, amount bounds, schedule, and day tolerance for auto-matching.
type ScheduleMatchRule struct {
	Name            string
	MatchPattern    string
	MinAmount       *float64
	MaxAmount       *float64
	DayTolerance    int
	Schedule        ScheduleBudgetSpec
	AllowedAccounts map[int64]bool // optional
}

// TransactionMatchesScheduleRule evaluates whether tx matches the budget line's term,
// [min_amount, max_amount] range, and near-day schedule window (±DayTolerance days).
func TransactionMatchesScheduleRule(tx MatchTxCandidate, rule ScheduleMatchRule, monthStart time.Time) bool {
	pat := strings.TrimSpace(rule.MatchPattern)
	if pat == "" {
		return false
	}
	txText := strings.TrimSpace(tx.MerchantName + " " + tx.Description)
	if !recPatternMatches(pat, txText) {
		return false
	}

	absAmt := round2(math.Abs(tx.Amount))
	if rule.MinAmount != nil && *rule.MinAmount > 0 && absAmt < round2(*rule.MinAmount) {
		return false
	}
	if rule.MaxAmount != nil && *rule.MaxAmount > 0 && absAmt > round2(*rule.MaxAmount) {
		return false
	}

	ms := normalizeMonthStart(monthStart)
	me := budgetNextMonthStart(ms)
	tol := rule.DayTolerance
	if tol < 0 {
		tol = 3
	}

	scaled := ComputeScaledMonthlyAmount(rule.Schedule, ms)
	if len(scaled.ScheduledDates) == 0 {
		// No explicit scheduled weekday/date: match anywhere within the budget month
		return !tx.PostedDate.Before(ms) && tx.PostedDate.Before(me)
	}

	// Check if tx.PostedDate falls within ±tol days of any scheduled target date
	txDay := time.Date(tx.PostedDate.Year(), tx.PostedDate.Month(), tx.PostedDate.Day(), 0, 0, 0, 0, time.UTC)
	for _, target := range scaled.ScheduledDates {
		diffDays := int(math.Abs(txDay.Sub(target).Hours() / 24.0))
		if diffDays <= tol {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Persisting Month-End Surplus Settlement Logic & API Handlers
// ---------------------------------------------------------------------------

// SettlementClearCandidate represents a large primary-Checking outflow after month-end
// that automatically clears a pending prior-month surplus settlement.
type SettlementClearCandidate struct {
	TransactionID int64     `json:"transaction_id"`
	PostedDate    time.Time `json:"posted_date"`
	MerchantName  string    `json:"merchant_name"`
	Description   string    `json:"description"`
	Amount        float64   `json:"amount"`
	AccountID     int64     `json:"account_id"`
	AccountName   string    `json:"account_name"`
}

// FindAutoClearSettlementDebit scans outflows on primary Checking accounts posted on/after
// settlementNextMonthStart whose absolute dollar amount meets or exceeds debitThreshold.
func FindAutoClearSettlementDebit(
	candidates []SettlementClearCandidate,
	nextMonthStart time.Time,
	debitThreshold float64,
) *SettlementClearCandidate {
	thresh := round2(math.Max(1, debitThreshold))
	cutoff := normalizeMonthStart(nextMonthStart)
	var best *SettlementClearCandidate
	for i := range candidates {
		c := &candidates[i]
		if c.Amount >= 0 {
			continue // must be an outflow/debit
		}
		if c.PostedDate.Before(cutoff) {
			continue
		}
		if round2(math.Abs(c.Amount)) < thresh {
			continue
		}
		if best == nil || c.PostedDate.Before(best.PostedDate) {
			cp := *c
			best = &cp
		}
	}
	return best
}

func (d *Domain) resolveSettlementDebitThreshold(ctx context.Context) float64 {
	_, _, rules, persisted := d.loadActiveBudgetFlow(ctx)
	if persisted && rules.SettlementDebitThreshold >= 50 {
		return round2(rules.SettlementDebitThreshold)
	}
	thresh := 1000.0
	if raw, ok := d.getKVSetting(ctx, "budget_flow_config"); ok && strings.TrimSpace(raw) != "" {
		var cfg map[string]any
		if json.Unmarshal([]byte(raw), &cfg) == nil {
			if v := toFloat(cfg["settlement_debit_threshold"]); v >= 50 {
				thresh = round2(v)
			}
		}
	}
	return thresh
}

func (d *Domain) lockSettlementSnapshot(ctx context.Context, targetMonth time.Time, overwrite bool) (map[string]any, error) {
	ms := normalizeMonthStart(targetMonth)
	if !overwrite {
		if existing, err := queryRowMap(ctx, d.db, `
			SELECT * FROM fin.surplus_settlements WHERE budget_month = $1 LIMIT 1
		`, ms); err == nil && existing != nil {
			return existing, nil
		}
	}

	payload, err := d.getMonthlyBudgetPayload(ctx, ms)
	if err != nil {
		return nil, err
	}
	if !toBool(payload["exists"]) {
		return nil, nil
	}

	rawSurplus := round2(toFloat(payload["raw_projected_surplus"]))
	ccPlan, _ := payload["credit_card_plan"].(SmartCCPlan)
	thresh := d.resolveSettlementDebitThreshold(ctx)

	snapBytes, _ := json.Marshal(map[string]any{
		"month":             ms.Format("2006-01"),
		"account_breakdown": payload["account_breakdown"],
		"credit_card_plan":  ccPlan,
	})

	row, err := queryRowMap(ctx, d.db, `
		INSERT INTO fin.surplus_settlements (
			budget_month, status, checking_balance, remaining_this_month,
			expected_first_paychecks, next_month_budget_total, raw_surplus,
			cc_balance, cc_budget_total, cc_surplus_split_pct,
			est_cc_payment, snowball_surplus, snapshot_json,
			debit_threshold, locked_at, updated_at
		)
		VALUES ($1, 'pending', $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13, NOW(), NOW())
		ON CONFLICT (budget_month) DO UPDATE SET
			checking_balance = EXCLUDED.checking_balance,
			remaining_this_month = EXCLUDED.remaining_this_month,
			expected_first_paychecks = EXCLUDED.expected_first_paychecks,
			next_month_budget_total = EXCLUDED.next_month_budget_total,
			raw_surplus = EXCLUDED.raw_surplus,
			cc_balance = EXCLUDED.cc_balance,
			cc_budget_total = EXCLUDED.cc_budget_total,
			cc_surplus_split_pct = EXCLUDED.cc_surplus_split_pct,
			est_cc_payment = EXCLUDED.est_cc_payment,
			snowball_surplus = EXCLUDED.snowball_surplus,
			snapshot_json = EXCLUDED.snapshot_json,
			debit_threshold = EXCLUDED.debit_threshold,
			locked_at = NOW(),
			updated_at = NOW()
		RETURNING *
	`,
		ms,
		round2(toFloat(payload["checking_balance"])),
		round2(toFloat(payload["remaining_this_month"])),
		round2(toFloat(payload["expected_first_paychecks"])),
		round2(toFloat(payload["next_month_budget_total"])),
		rawSurplus,
		ccPlan.TotalCCBalance,
		ccPlan.CCBudgetTotal,
		ccPlan.CCSurplusSplitPct,
		ccPlan.EstCCPayment,
		ccPlan.SnowballSurplus,
		string(snapBytes),
		thresh,
	)
	return row, err
}

func (d *Domain) evaluatePendingSettlementAutoClear(ctx context.Context, settlement map[string]any) (map[string]any, error) {
	if settlement == nil || toString(settlement["status"]) != "pending" {
		return settlement, nil
	}
	bm := parseMonthStart(toString(settlement["budget_month"]))
	nextMonth := budgetNextMonthStart(bm)
	thresh := toFloat(settlement["debit_threshold"])
	if thresh <= 0 {
		thresh = d.resolveSettlementDebitThreshold(ctx)
	}

	_, _, flowRules, _ := d.loadActiveBudgetFlow(ctx)
	chkIDs := make([]int64, 0, 4)
	if flowRules.SettlementAccountID != nil && *flowRules.SettlementAccountID > 0 {
		chkIDs = append(chkIDs, *flowRules.SettlementAccountID)
	} else {
		_, _, checkingAccounts, err := d.resolveCheckingBalance(ctx, d.db, nil)
		if err != nil || len(checkingAccounts) == 0 {
			return settlement, nil
		}
		for _, a := range checkingAccounts {
			chkIDs = append(chkIDs, toInt64(a["id"]))
		}
	}

	rows, err := queryRowsMaps(ctx, d.db, `
		SELECT t.id, t.posted_date, t.merchant_name, t.description, t.amount,
		       t.account_id, a.name AS account_name
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		WHERE t.account_id = ANY($1)
		  AND t.posted_date >= $2
		  AND t.amount <= $3
		ORDER BY t.posted_date ASC, t.id ASC
		LIMIT 20
	`, chkIDs, nextMonth, -thresh)
	if err != nil {
		return settlement, err
	}
	if len(rows) == 0 {
		return settlement, nil
	}

	cands := make([]SettlementClearCandidate, 0, len(rows))
	for _, r := range rows {
		cands = append(cands, SettlementClearCandidate{
			TransactionID: toInt64(r["id"]),
			PostedDate:    parseDateOrToday(toString(r["posted_date"])),
			MerchantName:  toString(r["merchant_name"]),
			Description:   toString(r["description"]),
			Amount:        toFloat(r["amount"]),
			AccountID:     toInt64(r["account_id"]),
			AccountName:   toString(r["account_name"]),
		})
	}
	hit := FindAutoClearSettlementDebit(cands, nextMonth, thresh)
	if hit == nil {
		return settlement, nil
	}

	updated, err := queryRowMap(ctx, d.db, `
		UPDATE fin.surplus_settlements
		SET status = 'settled',
		    settled_at = NOW(),
		    settled_by = 'auto_debit',
		    matched_transaction_id = $1,
		    updated_at = NOW()
		WHERE id = $2
		RETURNING *
	`, hit.TransactionID, toInt64(settlement["id"]))
	if err != nil {
		return settlement, nil
	}
	updated["matched_transaction"] = map[string]any{
		"id":            hit.TransactionID,
		"posted_date":   hit.PostedDate.Format("2006-01-02"),
		"merchant_name": hit.MerchantName,
		"description":   hit.Description,
		"amount":        hit.Amount,
		"account_name":  hit.AccountName,
	}
	return updated, nil
}

func (d *Domain) enrichSettlementRow(ctx context.Context, row map[string]any) map[string]any {
	if row == nil {
		return nil
	}
	row["month"] = parseMonthStart(toString(row["budget_month"])).Format("2006-01")
	if row["matched_transaction_id"] != nil && row["matched_transaction"] == nil {
		if txRow, err := queryRowMap(ctx, d.db, `
			SELECT t.id, t.posted_date, t.merchant_name, t.description, t.amount, a.name AS account_name
			FROM fin.transactions t
			JOIN fin.accounts a ON a.id = t.account_id
			WHERE t.id = $1
		`, toInt64(row["matched_transaction_id"])); err == nil {
			row["matched_transaction"] = txRow
		}
	}
	return row
}

// handleGetBudgetHome returns the unified Budget Home payload:
// 1. Any pending prior-month locked settlement (auto-snapshotted on rollover and auto-cleared on large primary Checking debit)
// 2. Current/selected month live projection (Checking surplus, CC payment plan, account breakdown)
// 3. Recent settlement history
func (d *Domain) handleGetBudgetHome(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	selectedMonth := parseMonthStart(r.URL.Query().Get("month"))
	prevMonth := time.Date(selectedMonth.Year(), selectedMonth.Month()-1, 1, 0, 0, 0, 0, time.UTC)

	// Auto-lock prior month's closing settlement if prior month sheet exists and we are viewing a newer month
	var prevExists int
	_ = d.db.QueryRow(ctx, `SELECT COUNT(*) FROM fin.monthly_budgets WHERE budget_month = $1`, prevMonth).Scan(&prevExists)
	if prevExists > 0 {
		if _, err := d.lockSettlementSnapshot(ctx, prevMonth, false); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	// Evaluate auto-clear on any pending prior-month settlement
	pendingRows, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.surplus_settlements
		WHERE status = 'pending' AND budget_month < $1
		ORDER BY budget_month DESC
		LIMIT 3
	`, selectedMonth)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var pendingSettlement map[string]any
	var autoClearedSettlement map[string]any
	for _, s := range pendingRows {
		evaluated, _ := d.evaluatePendingSettlementAutoClear(ctx, s)
		evaluated = d.enrichSettlementRow(ctx, evaluated)
		if toString(evaluated["status"]) == "pending" && pendingSettlement == nil {
			pendingSettlement = evaluated
		} else if toString(evaluated["status"]) == "settled" && autoClearedSettlement == nil {
			autoClearedSettlement = evaluated
		}
	}

	recentSettlements, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.surplus_settlements
		ORDER BY budget_month DESC
		LIMIT 6
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range recentSettlements {
		recentSettlements[i] = d.enrichSettlementRow(ctx, recentSettlements[i])
	}

	currentPayload, err := d.getMonthlyBudgetPayload(ctx, selectedMonth)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"month":                   selectedMonth.Format("2006-01"),
		"pending_settlement":      pendingSettlement,
		"auto_cleared_settlement": autoClearedSettlement,
		"recent_settlements":      recentSettlements,
		"current_month":           currentPayload,
		"debit_threshold":         d.resolveSettlementDebitThreshold(ctx),
	})
}

func (d *Domain) handleLockBudgetSettlement(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ms := parseMonthStart(r.PathValue("month"))
	row, err := d.lockSettlementSnapshot(ctx, ms, true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if row == nil {
		writeErr(w, http.StatusNotFound, "Monthly budget sheet does not exist for "+ms.Format("2006-01"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settlement": d.enrichSettlementRow(ctx, row)})
}

func (d *Domain) handleSettleBudgetSettlement(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ms := parseMonthStart(r.PathValue("month"))
	body, _ := decodeJSONMap(r)

	status := strings.ToLower(mapString(body, "status", "settled"))
	if status != "settled" && status != "pending" && status != "dismissed" {
		writeErr(w, http.StatusBadRequest, "Invalid settlement status")
		return
	}

	// Ensure settlement snapshot exists before marking settled
	if _, err := d.lockSettlementSnapshot(ctx, ms, false); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var matchedTxID any
	if p := mapOptInt64(body, "matched_transaction_id"); p != nil {
		matchedTxID = *p
	}
	notes := mapString(body, "notes", "")

	var row map[string]any
	var err error
	if status == "pending" {
		row, err = queryRowMap(ctx, d.db, `
			UPDATE fin.surplus_settlements
			SET status = 'pending',
			    settled_at = NULL,
			    settled_by = '',
			    matched_transaction_id = NULL,
			    updated_at = NOW()
			WHERE budget_month = $1
			RETURNING *
		`, ms)
	} else {
		row, err = queryRowMap(ctx, d.db, `
			UPDATE fin.surplus_settlements
			SET status = $1,
			    settled_at = NOW(),
			    settled_by = 'manual',
			    matched_transaction_id = COALESCE($2, matched_transaction_id),
			    notes = CASE WHEN $3 <> '' THEN $3 ELSE notes END,
			    updated_at = NOW()
			WHERE budget_month = $4
			RETURNING *
		`, status, matchedTxID, notes, ms)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Settlement not found for "+ms.Format("2006-01"))
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settlement": d.enrichSettlementRow(ctx, row)})
}

func (d *Domain) handleUpdateBudgetSettlement(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ms := parseMonthStart(r.PathValue("month"))
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if _, err := d.lockSettlementSnapshot(ctx, ms, false); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	clauses := make([]string, 0, 3)
	args := make([]any, 0, 3)
	idx := 1
	if p := mapOptFloat(body, "debit_threshold"); p != nil {
		if *p < 0 {
			writeErr(w, http.StatusBadRequest, "debit_threshold must be >= 0")
			return
		}
		clauses = append(clauses, fmt.Sprintf("debit_threshold = $%d", idx))
		args = append(args, round2(*p))
		idx++
	}
	if _, ok := body["notes"]; ok {
		clauses = append(clauses, fmt.Sprintf("notes = $%d", idx))
		args = append(args, mapString(body, "notes", ""))
		idx++
	}
	if len(clauses) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	clauses = append(clauses, "updated_at = NOW()")
	args = append(args, ms)
	row, err := queryRowMap(ctx, d.db,
		fmt.Sprintf("UPDATE fin.surplus_settlements SET %s WHERE budget_month = $%d RETURNING *", strings.Join(clauses, ", "), idx),
		args...,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Settlement not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settlement": d.enrichSettlementRow(ctx, row)})
}
