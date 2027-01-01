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

var (
	validBudgetStatuses = map[string]bool{
		"draft":  true,
		"active": true,
		"closed": true,
	}
	validItemKinds = map[string]bool{
		"bill":            true,
		"variable_bucket": true,
		"sinking_fund":    true,
	}
	validAmountTypes = map[string]bool{
		"fixed":    true,
		"variable": true,
	}
	validScheduleModes = map[string]bool{
		"day_of_month": true,
		"weekdays":     true,
		"nth_weekday":  true,
	}
	validCutFlexibilities = map[string]bool{
		"essential":   true,
		"sticky":      true,
		"easy_to_cut": true,
	}
	validCadences = map[string]bool{
		"monthly":     true,
		"biweekly":    true,
		"weekly":      true,
		"quarterly":   true,
		"semi_annual": true,
		"annual":      true,
	}
	validAltSources = map[string]bool{
		"main":      true,
		"month":     true,
		"alternate": true,
	}
)

// registerBudgetRoutes mounts all Recurring Bills, Master/Main Budget, Monthly Budget,
// Alternate Budgets, and AI Insights/Budget Review endpoints.
func (d *Domain) registerBudgetRoutes(mux *http.ServeMux) {
	// Recurring Bills (/api/bills/*)
	mux.Handle("GET /api/bills", d.authWrap(d.handleListBills))
	mux.Handle("POST /api/bills", d.authWrap(d.handleCreateBill))
	mux.Handle("PATCH /api/bills/{bill_id}", d.authWrap(d.handleUpdateBill))
	mux.Handle("DELETE /api/bills/{bill_id}", d.authWrap(d.handleDeleteBill))

	// Master / Main Budget (/api/budget/main/*)
	mux.Handle("GET /api/budget/main", d.authWrap(d.handleGetMainBudget))
	mux.Handle("POST /api/budget/main", d.authWrap(d.handleCreateBill))
	mux.Handle("PATCH /api/budget/main/{bill_id}", d.authWrap(d.handleUpdateBill))
	mux.Handle("DELETE /api/budget/main/{bill_id}", d.authWrap(d.handleDeleteBill))
	mux.Handle("POST /api/budget/main/{bill_id}/acknowledge-price", d.authWrap(d.handleAcknowledgeBillPrice))
	mux.Handle("POST /api/budget/main/{bill_id}/revert-price", d.authWrap(d.handleRevertBillPrice))
	mux.Handle("POST /api/budget/main/{bill_id}/link-transaction", d.authWrap(d.handleLinkBillTransaction))

	// Budget Home, Persisting Month-End Settlements & Visual Flow Rules (/api/budget/home, /settlements/*, /flow/*)
	mux.Handle("GET /api/budget/home", d.authWrap(d.handleGetBudgetHome))
	mux.Handle("POST /api/budget/settlements/{month}/lock", d.authWrap(d.handleLockBudgetSettlement))
	mux.Handle("POST /api/budget/settlements/{month}/settle", d.authWrap(d.handleSettleBudgetSettlement))
	mux.Handle("PATCH /api/budget/settlements/{month}", d.authWrap(d.handleUpdateBudgetSettlement))
	mux.Handle("GET /api/budget/flow", d.authWrap(d.handleGetBudgetFlow))
	mux.Handle("PUT /api/budget/flow", d.authWrap(d.handlePutBudgetFlow))
	mux.Handle("POST /api/budget/flow/simulate", d.authWrap(d.handleSimulateBudgetFlow))
	mux.Handle("POST /api/budget/flow/reset", d.authWrap(d.handleResetBudgetFlow))

	// Unified AI /import Hub (/api/import/*)
	d.registerImportHubRoutes(mux)

	// Monthly Working Sheet (/api/budget/month/*)
	mux.Handle("GET /api/budget/month", d.authWrap(d.handleGetBudgetMonth))
	mux.Handle("GET /api/budget/month/list", d.authWrap(d.handleListBudgetMonths))
	mux.Handle("POST /api/budget/month/create", d.authWrap(d.handleCreateBudgetMonth))
	mux.Handle("PATCH /api/budget/month/{month}", d.authWrap(d.handleUpdateBudgetMonth))
	mux.Handle("DELETE /api/budget/month/{month}", d.authWrap(d.handleDeleteBudgetMonth))
	mux.Handle("POST /api/budget/month/lines", d.authWrap(d.handleAddMonthlyBudgetLine))
	mux.Handle("PATCH /api/budget/month/lines/{line_id}", d.authWrap(d.handleUpdateMonthlyBudgetLine))
	mux.Handle("DELETE /api/budget/month/lines/{line_id}", d.authWrap(d.handleDeleteMonthlyBudgetLine))
	mux.Handle("POST /api/budget/month/lines/{line_id}/transactions", d.authWrap(d.handleLinkMonthlyLineTransactions))
	mux.Handle("DELETE /api/budget/month/lines/{line_id}/transactions/{tx_id}", d.authWrap(d.handleUnlinkMonthlyLineTransaction))

	// Named Alternate Budgets (/api/budget/alternates/*)
	mux.Handle("GET /api/budget/alternates", d.authWrap(d.handleListAlternateBudgets))
	mux.Handle("POST /api/budget/alternates", d.authWrap(d.handleCreateAlternateBudget))
	mux.Handle("GET /api/budget/alternates/{alt_id}", d.authWrap(d.handleGetAlternateBudget))
	mux.Handle("PATCH /api/budget/alternates/{alt_id}", d.authWrap(d.handleUpdateAlternateBudget))
	mux.Handle("DELETE /api/budget/alternates/{alt_id}", d.authWrap(d.handleDeleteAlternateBudget))
	mux.Handle("POST /api/budget/alternates/{alt_id}/items", d.authWrap(d.handleAddAlternateBudgetItem))
	mux.Handle("PATCH /api/budget/alternates/items/{item_id}", d.authWrap(d.handleUpdateAlternateBudgetItem))
	mux.Handle("DELETE /api/budget/alternates/items/{item_id}", d.authWrap(d.handleDeleteAlternateBudgetItem))
	mux.Handle("POST /api/budget/alternates/{alt_id}/promote", d.authWrap(d.handlePromoteAlternateBudget))

	// AI Insights (/api/ai/insights/*; POST /api/ai/budget-review is registered in integrations.go)
	mux.Handle("GET /api/ai/insights", d.authWrap(d.handleListAIInsights))
	mux.Handle("PATCH /api/ai/insights/{insight_id}", d.authWrap(d.handleUpdateAIInsight))
	mux.Handle("DELETE /api/ai/insights/{insight_id}", d.authWrap(d.handleDismissAIInsight))
}

// ---------------------------------------------------------------------------
// Internal DB query, date, JSON, and calculation helpers
// ---------------------------------------------------------------------------

type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func budgetQueryMaps(ctx context.Context, q rowQuerier, sql string, args ...any) ([]map[string]any, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectRowMaps(rows)
}

func budgetQueryMap(ctx context.Context, q rowQuerier, sql string, args ...any) (map[string]any, error) {
	list, err := budgetQueryMaps(ctx, q, sql, args...)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, pgx.ErrNoRows
	}
	return list[0], nil
}

func normalizeMonthStart(t time.Time) time.Time {
	if t.IsZero() {
		return currentMonthStart()
	}
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func budgetNextMonthStart(m time.Time) time.Time {
	return time.Date(m.Year(), m.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func budgetTodayUTC() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

func decodeJSONMap(r *http.Request) (map[string]any, error) {
	m := make(map[string]any)
	if err := decodeJSON(r, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = make(map[string]any)
	}
	return m, nil
}

func mapString(m map[string]any, key, def string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	return strings.TrimSpace(toString(v))
}

func mapFloat(m map[string]any, key string, def float64) float64 {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
		return def
	}
	return toFloat(v)
}

func mapOptFloat(m map[string]any, key string) *float64 {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
		return nil
	}
	f := toFloat(v)
	return &f
}

func mapOptInt64(m map[string]any, key string) *int64 {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
		return nil
	}
	n := toInt64(v)
	return &n
}

func mapInt(m map[string]any, key string, def int) int {
	p := mapOptInt64(m, key)
	if p == nil {
		return def
	}
	return int(*p)
}

func mapBool(m map[string]any, key string, def bool) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	return toBool(v)
}

func mapOptDate(m map[string]any, key string) any {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	s := strings.TrimSpace(toString(v))
	if s == "" {
		return nil
	}
	return parseDatePtr(&s)
}

func mapInt64Slice(m map[string]any, key string) []int64 {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]int64, 0, len(arr))
	for _, elem := range arr {
		if elem == nil {
			continue
		}
		out = append(out, toInt64(elem))
	}
	return out
}

func truncateRunes(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen])
}

func budgetMonthlyIncomeFromSource(row map[string]any) float64 {
	net := toFloat(row["net_per_paycheck"])
	cadence := toString(row["pay_cadence"])
	if cadence == "" {
		cadence = "semi_monthly"
	}
	switch cadence {
	case "semi_monthly":
		return net * 2.0
	case "biweekly":
		return (net * 26.0) / 12.0
	case "weekly":
		return (net * 52.0) / 12.0
	case "monthly":
		return net
	default:
		return 0
	}
}

func proratedMonthlyAmount(expectedAmount any, cadence string) float64 {
	amt := toFloat(expectedAmount)
	switch strings.ToLower(strings.TrimSpace(cadence)) {
	case "monthly", "weekly", "biweekly", "":
		// For weekly/biweekly, expected_amount is the Total Monthly Budget based on a standard 4-week month.
		return round2(amt)
	default:
		// Annual / semi-annual / quarterly items have ZERO 1/12th monthly sinking-fund proration;
		// they are injected in full only in their due month(s).
		return 0
	}
}

func normalizeBudgetItemKind(raw string) (string, bool) {
	k := strings.ToLower(strings.TrimSpace(raw))
	if k == "" {
		return "bill", true
	}
	if k == "progressive" {
		return "variable_bucket", true
	}
	return k, validItemKinds[k]
}

func buildScheduleSpecFromMap(m map[string]any) ScheduleBudgetSpec {
	cadence := strings.ToLower(strings.TrimSpace(toString(m["cadence"])))
	if cadence == "" {
		cadence = "monthly"
	}
	amountType := strings.ToLower(strings.TrimSpace(toString(m["amount_type"])))
	if amountType == "" {
		if toString(m["item_kind"]) == "variable_bucket" || toBool(m["is_variable"]) {
			amountType = "variable"
		} else {
			amountType = "fixed"
		}
	}
	mode := strings.ToLower(strings.TrimSpace(toString(m["schedule_mode"])))
	if mode == "" {
		if cadence == "weekly" || cadence == "biweekly" {
			mode = "weekdays"
		} else {
			mode = "day_of_month"
		}
	}
	var perOcc *float64
	if m["per_occurrence_amount"] != nil {
		v := round2(toFloat(m["per_occurrence_amount"]))
		if v > 0 {
			perOcc = &v
		}
	}
	var dueDay *int
	if m["due_day"] != nil {
		dd := int(toInt64(m["due_day"]))
		if dd >= 1 && dd <= 31 {
			dueDay = &dd
		}
	}
	var dueMonth *int
	if m["due_month"] != nil {
		dm := int(toInt64(m["due_month"]))
		if dm >= 1 && dm <= 12 {
			dueMonth = &dm
		}
	} else if m["renewal_date"] != nil {
		rs := strings.TrimSpace(toString(m["renewal_date"]))
		if len(rs) >= 10 {
			if rd, pErr := time.Parse("2006-01-02", rs[:10]); pErr == nil {
				dm := int(rd.Month())
				dueMonth = &dm
			}
		}
	}
	var nth *int
	if m["schedule_nth"] != nil {
		n := int(toInt64(m["schedule_nth"]))
		if n == -1 || (n >= 1 && n <= 5) {
			nth = &n
		}
	}
	return ScheduleBudgetSpec{
		Cadence:             cadence,
		AmountType:          amountType,
		ExpectedAmount:      round2(toFloat(m["expected_amount"])),
		PerOccurrenceAmount: perOcc,
		DueDay:              dueDay,
		DueMonth:            dueMonth,
		ScheduleMode:        mode,
		ScheduleWeekdays:    parseWeekdaysFromAny(m["schedule_weekdays"]),
		ScheduleNth:         nth,
		ScaleFiveWeekends:   toBool(m["scale_five_weekends"]),
	}
}

func (d *Domain) loadHouseholdPreferences(ctx context.Context, q rowQuerier) map[string]any {
	row, err := budgetQueryMap(ctx, q,
		"SELECT value_encrypted, is_secret FROM ops.kv_settings WHERE key = 'household_preferences' LIMIT 1",
	)
	if err != nil {
		return map[string]any{}
	}
	rawEnc := toString(row["value_encrypted"])
	raw := DecryptSecret(rawEnc, d.secretKey, toBool(row["is_secret"]))
	if raw == "" {
		raw = rawEnc
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed == nil {
		return map[string]any{}
	}
	return parsed
}

func (d *Domain) resolveCheckingBalance(
	ctx context.Context,
	q rowQuerier,
	overrideVal any,
) (float64, string, []map[string]any, error) {
	prefs := d.loadHouseholdPreferences(ctx, q)
	prefIDs := mapInt64Slice(prefs, "primary_checking_account_ids")

	var acctRows []map[string]any
	source := "checking_accounts"
	if len(prefIDs) > 0 {
		rows, err := budgetQueryMaps(ctx, q, `
			SELECT id, code, name, account_type, current_balance
			FROM fin.accounts
			WHERE is_active = TRUE AND id = ANY($1)
			ORDER BY name ASC
		`, prefIDs)
		if err != nil {
			return 0, "", nil, err
		}
		if len(rows) > 0 {
			acctRows = rows
			source = "primary_checking_preference"
		}
	}

	if len(acctRows) == 0 {
		rows, err := budgetQueryMaps(ctx, q, `
			SELECT id, code, name, account_type, current_balance
			FROM fin.accounts
			WHERE is_active = TRUE AND account_type = 'checking'
			ORDER BY name ASC
		`)
		if err != nil {
			return 0, "", nil, err
		}
		acctRows = rows
		source = "checking_accounts"
	}

	var liveSum float64
	for _, a := range acctRows {
		liveSum += toFloat(a["current_balance"])
	}
	liveSum = round2(liveSum)

	if overrideVal != nil {
		return round2(toFloat(overrideVal)), "override", acctRows, nil
	}
	return liveSum, source, acctRows, nil
}

func resolveIncomeBaseline(ctx context.Context, q rowQuerier) (monthlyNet, annualBonuses, expectedFirst float64, err error) {
	incomes, err := budgetQueryMaps(ctx, q, "SELECT * FROM fin.income_sources WHERE is_active = TRUE")
	if err != nil {
		return 0, 0, 0, err
	}

	var firstOfMonth float64
	for _, inc := range incomes {
		monthlyNet += budgetMonthlyIncomeFromSource(inc)
		annualBonuses += toFloat(inc["annual_bonus"])
		if toBool(inc["is_first_of_month"]) {
			firstOfMonth += toFloat(inc["net_per_paycheck"])
		}
	}
	monthlyNet = round2(monthlyNet)
	annualBonuses = round2(annualBonuses)
	firstOfMonth = round2(firstOfMonth)

	if monthlyNet == 0 {
		sc, scErr := budgetQueryMap(ctx, q, `
			SELECT monthly_net_income, annual_bonuses
			FROM fin.budget_scenarios
			WHERE is_baseline = TRUE
			ORDER BY updated_at DESC
			LIMIT 1
		`)
		if scErr == nil && sc != nil {
			monthlyNet = round2(toFloat(sc["monthly_net_income"]))
			annualBonuses = round2(toFloat(sc["annual_bonuses"]))
		} else if scErr != nil && !errors.Is(scErr, pgx.ErrNoRows) {
			return 0, 0, 0, scErr
		}
	}

	if firstOfMonth > 0 {
		expectedFirst = firstOfMonth
	} else {
		expectedFirst = round2(monthlyNet * 0.5)
	}
	return monthlyNet, annualBonuses, expectedFirst, nil
}

func computeMainBudgetOutgoing(ctx context.Context, q rowQuerier) (float64, error) {
	rows, err := budgetQueryMaps(ctx, q, `
		SELECT cadence, item_kind, amount_type, expected_amount, per_occurrence_amount,
		       schedule_mode, schedule_weekdays, schedule_nth, scale_five_weekends,
		       due_day, due_month, renewal_date
		FROM fin.recurring_bills
		WHERE is_active = TRUE
	`)
	if err != nil {
		return 0, err
	}
	var sum float64
	for _, r := range rows {
		cad := strings.ToLower(strings.TrimSpace(toString(r["cadence"])))
		if cad == "annual" || cad == "semi_annual" || cad == "quarterly" || toString(r["item_kind"]) == "sinking_fund" {
			continue // Zero 1/12th sinking-fund proration in base monthly outgoing
		}
		sum += round2(toFloat(r["expected_amount"]))
	}
	return round2(sum), nil
}

func computeMainBudgetOutgoingForMonth(ctx context.Context, q rowQuerier, monthStart time.Time) (float64, error) {
	rows, err := budgetQueryMaps(ctx, q, `
		SELECT cadence, item_kind, amount_type, expected_amount, per_occurrence_amount,
		       schedule_mode, schedule_weekdays, schedule_nth, scale_five_weekends,
		       due_day, due_month, renewal_date
		FROM fin.recurring_bills
		WHERE is_active = TRUE
	`)
	if err != nil {
		return 0, err
	}
	ms := normalizeMonthStart(monthStart)
	var sum float64
	for _, r := range rows {
		spec := buildScheduleSpecFromMap(r)
		scaled := ComputeScaledMonthlyAmount(spec, ms)
		if scaled.IsDueThisMonth {
			sum += scaled.MonthlyAmount
		}
	}
	return round2(sum), nil
}

func resolveNextMonthBudgetTotal(ctx context.Context, q rowQuerier, monthStart time.Time) (float64, string, error) {
	nextM := budgetNextMonthStart(monthStart)
	nextMB, err := budgetQueryMap(ctx, q,
		"SELECT id FROM fin.monthly_budgets WHERE budget_month = $1 LIMIT 1",
		nextM,
	)
	if err == nil && nextMB != nil {
		totRow, err := budgetQueryMap(ctx, q, `
			SELECT COALESCE(SUM(expected_amount), 0) AS total
			FROM fin.monthly_budget_lines
			WHERE monthly_budget_id = $1
			  AND item_kind <> 'sinking_fund'
		`, toInt64(nextMB["id"]))
		if err != nil {
			return 0, "", err
		}
		return round2(toFloat(totRow["total"])), "next_month_sheet", nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, "", err
	}

	tot, err := computeMainBudgetOutgoingForMonth(ctx, q, nextM)
	if err != nil {
		return 0, "", err
	}
	return tot, "main_budget", nil
}

func cloneMainBudgetToMonth(ctx context.Context, tx pgx.Tx, monthStart time.Time) (map[string]any, bool, int, error) {
	monthStart = normalizeMonthStart(monthStart)

	existing, err := budgetQueryMap(ctx, tx,
		"SELECT * FROM fin.monthly_budgets WHERE budget_month = $1 LIMIT 1",
		monthStart,
	)
	if err == nil && existing != nil {
		var cnt int
		if err := tx.QueryRow(ctx,
			"SELECT COUNT(*) FROM fin.monthly_budget_lines WHERE monthly_budget_id = $1",
			toInt64(existing["id"]),
		).Scan(&cnt); err != nil {
			return nil, false, 0, err
		}
		return existing, false, cnt, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, 0, err
	}

	mb, err := budgetQueryMap(ctx, tx, `
		INSERT INTO fin.monthly_budgets (budget_month, status)
		VALUES ($1, 'active')
		ON CONFLICT (budget_month) DO UPDATE SET updated_at = fin.monthly_budgets.updated_at
		RETURNING *
	`, monthStart)
	if err != nil {
		return nil, false, 0, err
	}
	mbID := toInt64(mb["id"])

	var existingCnt int
	if err := tx.QueryRow(ctx,
		"SELECT COUNT(*) FROM fin.monthly_budget_lines WHERE monthly_budget_id = $1",
		mbID,
	).Scan(&existingCnt); err != nil {
		return nil, false, 0, err
	}
	if existingCnt > 0 {
		return mb, false, existingCnt, nil
	}

	bills, err := budgetQueryMaps(ctx, tx, `
		SELECT
			rb.*,
			occ.expected_amount AS occ_expected,
			occ.actual_amount AS occ_actual,
			COALESCE(occ.is_paid, FALSE) AS occ_is_paid,
			occ.paid_date AS occ_paid_date,
			occ.matched_transaction_id AS occ_matched_tx_id,
			COALESCE(occ.notes, '') AS occ_notes
		FROM fin.recurring_bills rb
		LEFT JOIN fin.recurring_bill_occurrences occ
			ON occ.recurring_bill_id = rb.id AND occ.budget_month = $1
		WHERE rb.is_active = TRUE
		ORDER BY rb.sort_order ASC, rb.due_day ASC NULLS LAST, rb.name ASC
	`, monthStart)
	if err != nil {
		return nil, false, 0, err
	}

	inserted := 0
	for _, rb := range bills {
		cadence := toString(rb["cadence"])
		rawKind, _ := normalizeBudgetItemKind(toString(rb["item_kind"]))
		spec := buildScheduleSpecFromMap(rb)
		scaled := ComputeScaledMonthlyAmount(spec, monthStart)

		var (
			lineKind    string
			expected    float64
			actual      any
			isPaid      bool
			paidDate    any
			matchedTxID any
			notes       string
			scaleNote   string
		)
		if cadence == "monthly" || cadence == "weekly" || cadence == "biweekly" {
			lineKind = rawKind
			if lineKind == "sinking_fund" {
				lineKind = "bill"
			}
			if rb["occ_expected"] != nil && cadence == "monthly" && !spec.ScaleFiveWeekends {
				expected = toFloat(rb["occ_expected"])
			} else {
				expected = scaled.MonthlyAmount
			}
			scaleNote = scaled.ScaleNote
			actual = rb["occ_actual"]
			isPaid = toBool(rb["occ_is_paid"])
			if rb["occ_paid_date"] != nil {
				s := toString(rb["occ_paid_date"])
				paidDate = parseDatePtr(&s)
			}
			matchedTxID = rb["occ_matched_tx_id"]
			notes = toString(rb["occ_notes"])
			if notes == "" {
				notes = toString(rb["notes"])
			}
		} else {
			// Annual / Semi-Annual / Quarterly: ZERO 1/12th sinking-fund proration!
			// Auto-inject full expected_amount ONLY in its due month(s); skip other months completely.
			if !scaled.IsDueThisMonth {
				continue
			}
			lineKind = "bill"
			expected = scaled.MonthlyAmount
			scaleNote = scaled.ScaleNote
			actual = rb["occ_actual"]
			isPaid = toBool(rb["occ_is_paid"])
			if rb["occ_paid_date"] != nil {
				s := toString(rb["occ_paid_date"])
				paidDate = parseDatePtr(&s)
			}
			matchedTxID = rb["occ_matched_tx_id"]
			notes = toString(rb["occ_notes"])
			if notes == "" {
				notes = toString(rb["notes"])
			}
		}

		cutFlex := toString(rb["cut_flexibility"])
		if cutFlex == "" {
			cutFlex = "essential"
		}
		priceStatus := toString(rb["price_review_status"])
		priceChanged := priceStatus == "needs_review"
		var prevAmt any
		if priceChanged {
			prevAmt = rb["previous_expected_amount"]
		}
		sortOrder := int(toInt64(rb["sort_order"]))
		if rb["sort_order"] == nil {
			sortOrder = 100
		}

		var lineID int64
		err := tx.QueryRow(ctx, `
			INSERT INTO fin.monthly_budget_lines (
				monthly_budget_id, recurring_bill_id, name, item_kind, cadence, amount_type,
				schedule_mode, schedule_weekdays, schedule_nth, per_occurrence_amount,
				match_pattern, match_min_amount, match_max_amount, match_day_tolerance,
				scale_five_weekends, scale_note, cut_flexibility,
				expected_amount, actual_amount, is_paid, paid_date, due_day,
				account_id, funding_account_id, account_label, category_id, matched_transaction_id,
				price_changed, previous_amount, sort_order, notes
			)
			VALUES (
				$1, $2, $3, $4, $5, $6,
				$7, $8, $9, $10,
				$11, $12, $13, $14,
				$15, $16, $17,
				$18, $19, $20, $21, $22,
				$23, $24, $25, $26, $27,
				$28, $29, $30, $31
			)
			RETURNING id
		`,
			mbID,
			toInt64(rb["id"]),
			toString(rb["name"]),
			lineKind,
			spec.Cadence,
			spec.AmountType,
			spec.ScheduleMode,
			weekdaysToInt16(spec.ScheduleWeekdays),
			rb["schedule_nth"],
			rb["per_occurrence_amount"],
			toString(rb["match_pattern"]),
			rb["match_min_amount"],
			rb["match_max_amount"],
			mapInt(rb, "match_day_tolerance", 3),
			spec.ScaleFiveWeekends,
			scaleNote,
			cutFlex,
			round2(expected),
			actual,
			isPaid,
			paidDate,
			rb["due_day"],
			rb["account_id"],
			rb["funding_account_id"],
			toString(rb["account_label"]),
			rb["category_id"],
			matchedTxID,
			priceChanged,
			prevAmt,
			sortOrder,
			notes,
		).Scan(&lineID)
		if err != nil {
			return nil, false, 0, err
		}

		if matchedTxID != nil {
			if _, err := tx.Exec(ctx, `
				INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
				VALUES ($1, $2)
				ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
			`, lineID, toInt64(matchedTxID)); err != nil {
				return nil, false, 0, err
			}
		}
		inserted++
	}

	return mb, true, inserted, nil
}

// ensureMonthlyBudget idempotently ensures a fin.monthly_budgets sheet (with cloned lines)
// exists for monthStart and returns its monthly_budget id.
func (d *Domain) ensureMonthlyBudget(ctx context.Context, monthStart time.Time) (int64, error) {
	tx, err := d.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	mb, _, _, err := cloneMainBudgetToMonth(ctx, tx, monthStart)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return toInt64(mb["id"]), nil
}

func fetchLineLinkedTransactions(ctx context.Context, q rowQuerier, lineID int64) ([]map[string]any, error) {
	return budgetQueryMaps(ctx, q, `
		SELECT
			t.id, t.posted_date, t.merchant_name, t.description, t.amount,
			a.code AS account_code, a.name AS account_name
		FROM fin.monthly_line_transactions mlt
		JOIN fin.transactions t ON t.id = mlt.transaction_id
		JOIN fin.accounts a ON a.id = t.account_id
		WHERE mlt.monthly_budget_line_id = $1
		ORDER BY t.posted_date DESC, t.id DESC
	`, lineID)
}

func recalculateLineFromLinks(
	ctx context.Context,
	tx pgx.Tx,
	lineID int64,
	budgetMonth time.Time,
) (updatedLine map[string]any, linkedTxs []map[string]any, actual *float64, latestTxID *int64, isPaid bool, err error) {
	linkedTxs, err = fetchLineLinkedTransactions(ctx, tx, lineID)
	if err != nil {
		return nil, nil, nil, nil, false, err
	}

	var lineKind string
	var lineExpected, lineManualPaid float64
	_ = tx.QueryRow(ctx, `
		SELECT COALESCE(item_kind, 'bill'), COALESCE(expected_amount, 0), COALESCE(manual_paid_amount, 0)
		FROM fin.monthly_budget_lines WHERE id = $1
	`, lineID).Scan(&lineKind, &lineExpected, &lineManualPaid)

	var paidDate any
	var actualArg any
	var latestTxArg any

	if len(linkedTxs) > 0 {
		var sum float64
		var maxDateStr string
		for _, t := range linkedTxs {
			sum += math.Abs(toFloat(t["amount"]))
			ds := toString(t["posted_date"])
			if ds > maxDateStr {
				maxDateStr = ds
			}
		}
		v := round2(sum)
		actual = &v
		actualArg = v
		if maxDateStr != "" {
			paidDate = parseDatePtr(&maxDateStr)
		}
		lt := toInt64(linkedTxs[0]["id"])
		latestTxID = &lt
		latestTxArg = lt
		if lineKind == "progressive" || lineKind == "variable_bucket" {
			isPaid = lineExpected > 0 && round2(v+lineManualPaid) >= lineExpected
		} else {
			isPaid = true
		}
	} else {
		if lineKind == "progressive" || lineKind == "variable_bucket" {
			isPaid = lineExpected > 0 && round2(lineManualPaid) >= lineExpected
		} else {
			isPaid = false
		}
	}

	updatedLine, err = budgetQueryMap(ctx, tx, `
		UPDATE fin.monthly_budget_lines
		SET is_paid = $1,
			actual_amount = $2,
			paid_date = $3,
			matched_transaction_id = $4,
			updated_at = NOW()
		WHERE id = $5
		RETURNING *
	`, isPaid, actualArg, paidDate, latestTxArg, lineID)
	if err != nil {
		return nil, nil, nil, nil, false, err
	}

	if updatedLine["recurring_bill_id"] != nil {
		_, err = tx.Exec(ctx, `
			INSERT INTO fin.recurring_bill_occurrences (
				recurring_bill_id, budget_month, expected_amount,
				actual_amount, is_paid, paid_date, matched_transaction_id, notes
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (recurring_bill_id, budget_month) DO UPDATE SET
				actual_amount = EXCLUDED.actual_amount,
				is_paid = EXCLUDED.is_paid,
				paid_date = EXCLUDED.paid_date,
				matched_transaction_id = EXCLUDED.matched_transaction_id,
				updated_at = NOW()
		`,
			toInt64(updatedLine["recurring_bill_id"]),
			budgetMonth,
			toFloat(updatedLine["expected_amount"]),
			actualArg,
			isPaid,
			paidDate,
			latestTxArg,
			toString(updatedLine["notes"]),
		)
		if err != nil {
			return nil, nil, nil, nil, false, err
		}
	}

	return updatedLine, linkedTxs, actual, latestTxID, isPaid, nil
}

func fetchAvailableMonths(ctx context.Context, q rowQuerier) ([]string, error) {
	rows, err := budgetQueryMaps(ctx, q, `
		SELECT to_char(budget_month, 'YYYY-MM') AS month
		FROM fin.monthly_budgets
		ORDER BY budget_month DESC
	`)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, toString(r["month"]))
	}
	return out, nil
}

func fetchLatestAIReview(ctx context.Context, q rowQuerier) (map[string]any, error) {
	row, err := budgetQueryMap(ctx, q, `
		SELECT id, kind, severity, title, body, estimated_monthly_savings,
			   source, is_read, metadata, created_at
		FROM ops.ai_insights
		WHERE is_dismissed = FALSE
		  AND kind IN ('budget_review', 'monthly_digest')
		ORDER BY created_at DESC
		LIMIT 1
	`)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

func resolveBucketCategoryIDs(bucketName string, categoryID any, catByLowerName map[string]int64) map[int64]bool {
	low := strings.ToLower(bucketName)
	foodID, hasFood := catByLowerName["food & groceries"]
	diningID, hasDining := catByLowerName["dining & going out"]
	gasID, hasGas := catByLowerName["vehicle fuel & gas"]

	matched := make(map[int64]bool)
	if categoryID != nil {
		matched[toInt64(categoryID)] = true
		if strings.Contains(low, "food") && (strings.Contains(low, "going out") || strings.Contains(low, "dining")) {
			if hasFood {
				matched[foodID] = true
			}
			if hasDining {
				matched[diningID] = true
			}
		}
		return matched
	}

	if strings.Contains(low, "food") || strings.Contains(low, "going out") || strings.Contains(low, "dining") {
		if hasFood {
			matched[foodID] = true
		}
		if hasDining {
			matched[diningID] = true
		}
	} else if (strings.Contains(low, "gas") || strings.Contains(low, "fuel")) && hasGas {
		matched[gasID] = true
	}
	return matched
}

func computeAlternateComparison(
	ctx context.Context,
	q rowQuerier,
	altRow map[string]any,
	altItems []map[string]any,
) (map[string]any, error) {
	mainOutgoing, err := computeMainBudgetOutgoing(ctx, q)
	if err != nil {
		return nil, err
	}
	mainIncome, mainBonuses, _, err := resolveIncomeBaseline(ctx, q)
	if err != nil {
		return nil, err
	}
	mainSurplus := round2(mainIncome - mainOutgoing)

	var altOutgoing float64
	for _, it := range altItems {
		enabled := true
		if v, ok := it["is_enabled"]; ok && v != nil {
			enabled = toBool(v)
		}
		if enabled {
			altOutgoing += proratedMonthlyAmount(it["expected_amount"], toString(it["cadence"]))
		}
	}
	altOutgoing = round2(altOutgoing)
	altIncome := round2(toFloat(altRow["monthly_net_income"]))
	altBonuses := round2(toFloat(altRow["annual_bonuses"]))
	altSurplus := round2(altIncome - altOutgoing)

	outgoingDelta := round2(altOutgoing - mainOutgoing)
	incomeDelta := round2(altIncome - mainIncome)
	surplusDelta := round2(altSurplus - mainSurplus)
	annualSurplusDelta := round2(surplusDelta*12.0 + (altBonuses - mainBonuses))

	return map[string]any{
		"main_monthly_outgoing": mainOutgoing,
		"alt_monthly_outgoing":  altOutgoing,
		"outgoing_delta":        outgoingDelta,
		"main_monthly_income":   mainIncome,
		"alt_monthly_income":    altIncome,
		"income_delta":          incomeDelta,
		"main_monthly_surplus":  mainSurplus,
		"alt_monthly_surplus":   altSurplus,
		"surplus_delta":         surplusDelta,
		"annual_surplus_delta":  annualSurplusDelta,
	}, nil
}

// ---------------------------------------------------------------------------
// 1. Recurring Bills (/api/bills/*)
// ---------------------------------------------------------------------------

func (d *Domain) handleListBills(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	monthStart := parseMonthStart(r.URL.Query().Get("month"))
	monthStr := monthStart.Format("2006-01")
	monthISO := monthStart.Format("2006-01-02")

	rows, err := queryRowsMaps(ctx, d.db, `
		SELECT
			rb.*,
			COALESCE(NULLIF(rb.account_label, ''), a.code, 'Unassigned') AS resolved_account_label,
			c.name AS category_name,
			occ.id AS occurrence_id,
			COALESCE(occ.expected_amount, rb.expected_amount) AS month_expected,
			occ.actual_amount,
			COALESCE(occ.is_paid, FALSE) AS is_paid,
			occ.paid_date,
			occ.matched_transaction_id,
			COALESCE(occ.notes, '') AS occurrence_notes
		FROM fin.recurring_bills rb
		LEFT JOIN fin.accounts a ON a.id = rb.account_id
		LEFT JOIN fin.categories c ON c.id = rb.category_id
		LEFT JOIN fin.recurring_bill_occurrences occ
			ON occ.recurring_bill_id = rb.id AND occ.budget_month = $1
		WHERE rb.is_active = TRUE
		ORDER BY rb.sort_order, rb.due_day NULLS LAST, rb.name
	`, monthStart)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	type acctSummary struct {
		label     string
		expected  float64
		paid      float64
		remaining float64
		billCount int
		paidCount int
	}

	monthlyBills := make([]map[string]any, 0)
	annualBills := make([]map[string]any, 0)
	perAcct := make(map[string]*acctSummary)

	var totalExpected, totalPaid, totalRemaining float64
	var annualTotal float64

	for _, item := range rows {
		label := strings.TrimSpace(toString(item["resolved_account_label"]))
		if label == "" {
			label = "Unassigned"
		}
		item["account_label"] = label
		isPaid := toBool(item["is_paid"])
		item["occurrence"] = map[string]any{
			"id":                     item["occurrence_id"],
			"budget_month":           monthISO,
			"expected_amount":        item["month_expected"],
			"actual_amount":          item["actual_amount"],
			"is_paid":                isPaid,
			"paid_date":              item["paid_date"],
			"matched_transaction_id": item["matched_transaction_id"],
			"notes":                  toString(item["occurrence_notes"]),
		}

		if toString(item["cadence"]) == "monthly" {
			exp := toFloat(item["month_expected"])
			var paidAmt, remAmt float64
			if isPaid {
				if item["actual_amount"] != nil {
					paidAmt = toFloat(item["actual_amount"])
				} else {
					paidAmt = exp
				}
			} else {
				remAmt = exp
			}

			totalExpected += exp
			totalPaid += paidAmt
			totalRemaining += remAmt

			bucket := perAcct[label]
			if bucket == nil {
				bucket = &acctSummary{label: label}
				perAcct[label] = bucket
			}
			bucket.expected += exp
			bucket.paid += paidAmt
			bucket.remaining += remAmt
			bucket.billCount++
			if isPaid {
				bucket.paidCount++
			}
			monthlyBills = append(monthlyBills, item)
		} else {
			exp := toFloat(item["expected_amount"])
			annualTotal += exp
			item["monthly_prorated"] = round2(exp / 12.0)
			annualBills = append(annualBills, item)
		}
	}

	totalExpected = round2(totalExpected)
	totalPaid = round2(totalPaid)
	totalRemaining = round2(totalRemaining)
	annualTotal = round2(annualTotal)
	annualMonthlyProrated := round2(annualTotal / 12.0)

	acctList := make([]*acctSummary, 0, len(perAcct))
	for _, b := range perAcct {
		acctList = append(acctList, b)
	}
	sort.Slice(acctList, func(i, j int) bool {
		return strings.ToLower(acctList[i].label) < strings.ToLower(acctList[j].label)
	})

	acctMatrix := make([]map[string]any, 0, len(acctList))
	for _, b := range acctList {
		exp := round2(b.expected)
		paid := round2(b.paid)
		rem := round2(b.remaining)
		acctMatrix = append(acctMatrix, map[string]any{
			"account_label":   b.label,
			"expected":        exp,
			"paid":            paid,
			"remaining":       rem,
			"expected_total":  exp,
			"paid_total":      paid,
			"remaining_total": rem,
			"bill_count":      b.billCount,
			"paid_count":      b.paidCount,
		})
	}

	statements, err := queryRowsMaps(ctx, d.db, `
		SELECT s.*,
			COALESCE(
				(SELECT json_agg(json_build_object(
					'id', l.id, 'line_label', l.line_label,
					'line_type', l.line_type, 'amount', l.amount, 'notes', l.notes
				) ORDER BY l.id)
				FROM fin.bill_statement_lines l WHERE l.bill_statement_id = s.id),
				'[]'::json
			) AS lines
		FROM fin.bill_statements s
		ORDER BY s.statement_date DESC, s.id DESC
		LIMIT 40
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	creepAlerts, err := queryRowsMaps(ctx, d.db, `
		SELECT id, severity, title, body, estimated_monthly_savings, created_at
		FROM ops.ai_insights
		WHERE kind = 'bill_creep' AND is_dismissed = FALSE
		ORDER BY created_at DESC
		LIMIT 10
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"month":                   monthStr,
		"monthly_bills":           monthlyBills,
		"annual_bills":            annualBills,
		"total_expected":          totalExpected,
		"total_paid":              totalPaid,
		"total_remaining":         totalRemaining,
		"annual_total":            annualTotal,
		"annual_monthly_prorated": annualMonthlyProrated,
		"by_account":              acctMatrix,
		"account_matrix":          acctMatrix,
		"account_summary":         acctMatrix,
		"totals": map[string]any{
			"monthly_expected":        totalExpected,
			"monthly_paid":            totalPaid,
			"monthly_remaining":       totalRemaining,
			"annual_yearly_total":     annualTotal,
			"annual_monthly_prorated": annualMonthlyProrated,
		},
		"bill_statements":   statements,
		"bill_creep_alerts": creepAlerts,
	})
}

func (d *Domain) handleCreateBill(w http.ResponseWriter, r *http.Request) {
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	name := mapString(body, "name", "")
	if name == "" || len(name) > 140 {
		writeErr(w, http.StatusBadRequest, "name is required (1-140 chars)")
		return
	}
	cadence := mapString(body, "cadence", "monthly")
	if !validCadences[cadence] {
		writeErr(w, http.StatusBadRequest, "Invalid cadence: "+cadence)
		return
	}
	itemKind, okKind := normalizeBudgetItemKind(mapString(body, "item_kind", "bill"))
	if !okKind {
		writeErr(w, http.StatusBadRequest, "Invalid item_kind: "+itemKind)
		return
	}
	amountType := strings.ToLower(mapString(body, "amount_type", ""))
	if amountType == "" {
		if itemKind == "variable_bucket" || mapBool(body, "is_variable", false) {
			amountType = "variable"
		} else {
			amountType = "fixed"
		}
	}
	if !validAmountTypes[amountType] {
		writeErr(w, http.StatusBadRequest, "Invalid amount_type: "+amountType)
		return
	}
	if amountType == "variable" && itemKind == "bill" && (cadence == "monthly" || cadence == "weekly" || cadence == "biweekly") {
		itemKind = "variable_bucket"
	}
	scheduleMode := strings.ToLower(mapString(body, "schedule_mode", ""))
	if scheduleMode == "" {
		if cadence == "weekly" || cadence == "biweekly" {
			scheduleMode = "weekdays"
		} else {
			scheduleMode = "day_of_month"
		}
	}
	if !validScheduleModes[scheduleMode] {
		writeErr(w, http.StatusBadRequest, "Invalid schedule_mode: "+scheduleMode)
		return
	}
	scheduleWeekdays := weekdaysToInt16(parseWeekdaysFromAny(body["schedule_weekdays"]))
	var scheduleNth any
	if p := mapOptInt64(body, "schedule_nth"); p != nil {
		if *p != -1 && (*p < 1 || *p > 5) {
			writeErr(w, http.StatusBadRequest, "schedule_nth must be 1-5 or -1 (Last)")
			return
		}
		scheduleNth = int16(*p)
	}
	var perOccAmt any
	if cadence == "weekly" {
		if ea := round2(mapFloat(body, "expected_amount", 0)); ea > 0 {
			numDays := len(scheduleWeekdays)
			if numDays == 0 {
				numDays = 1
			}
			perOccAmt = round2(ea / float64(4*numDays))
		} else if p := mapOptFloat(body, "per_occurrence_amount"); p != nil && *p > 0 {
			perOccAmt = round2(*p)
		}
	} else if cadence == "biweekly" {
		if ea := round2(mapFloat(body, "expected_amount", 0)); ea > 0 {
			perOccAmt = round2(ea / 2.0)
		} else if p := mapOptFloat(body, "per_occurrence_amount"); p != nil && *p > 0 {
			perOccAmt = round2(*p)
		}
	} else if p := mapOptFloat(body, "per_occurrence_amount"); p != nil && *p > 0 {
		perOccAmt = round2(*p)
	}
	var dueMonth any
	if p := mapOptInt64(body, "due_month"); p != nil {
		if *p < 1 || *p > 12 {
			writeErr(w, http.StatusBadRequest, "due_month must be between 1 and 12")
			return
		}
		dueMonth = int16(*p)
	} else if rd, ok := mapOptDate(body, "renewal_date").(time.Time); ok && !rd.IsZero() {
		dueMonth = int16(rd.Month())
	}
	var matchMinAmt, matchMaxAmt any
	if p := mapOptFloat(body, "match_min_amount"); p != nil && *p >= 0 {
		matchMinAmt = round2(*p)
	}
	if p := mapOptFloat(body, "match_max_amount"); p != nil && *p >= 0 {
		matchMaxAmt = round2(*p)
	}
	matchDayTol := mapInt(body, "match_day_tolerance", 3)
	if matchDayTol < 0 || matchDayTol > 14 {
		matchDayTol = 3
	}
	scaleFiveWeekends := mapBool(body, "scale_five_weekends", false)
	groupAll := mapBool(body, "group_all_matches", cadence == "weekly" || cadence == "biweekly")
	isVariable := amountType == "variable" || itemKind == "variable_bucket" || mapBool(body, "is_variable", false)

	cutFlex := mapString(body, "cut_flexibility", "essential")
	if !validCutFlexibilities[cutFlex] {
		writeErr(w, http.StatusBadRequest, "Invalid cut_flexibility: "+cutFlex)
		return
	}

	var dueDay any
	if _, hasDue := body["due_day"]; !hasDue {
		if scheduleMode == "day_of_month" && cadence == "monthly" {
			dueDay = 1
		}
	} else if p := mapOptInt64(body, "due_day"); p != nil {
		if *p < 1 || *p > 31 {
			writeErr(w, http.StatusBadRequest, "due_day must be between 1 and 31")
			return
		}
		dueDay = int(*p)
	}

	var accountID any
	if p := mapOptInt64(body, "account_id"); p != nil {
		accountID = *p
	}
	var fundingAccountID any
	if p := mapOptInt64(body, "funding_account_id"); p != nil {
		fundingAccountID = *p
	}
	var categoryID any
	if p := mapOptInt64(body, "category_id"); p != nil {
		categoryID = *p
	}

	matchPattern := mapString(body, "match_pattern", "")
	if matchPattern == "" {
		matchPattern = mapString(body, "merchant_pattern", "")
	}

	bill, err := queryRowMap(r.Context(), d.db, `
		INSERT INTO fin.recurring_bills (
			name, cadence, item_kind, amount_type, schedule_mode, schedule_weekdays, schedule_nth,
			per_occurrence_amount, match_min_amount, match_max_amount, match_day_tolerance,
			scale_five_weekends, cut_flexibility, expected_amount, due_day, due_month, renewal_date,
			account_id, funding_account_id, account_label, category_id, match_pattern, group_all_matches,
			is_variable, is_autopay, sort_order, notes
		)
		VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11,
			$12, $13, $14, $15, $16, $17,
			$18, $19, $20, $21, $22, $23,
			$24, $25, $26, $27
		)
		RETURNING *
	`,
		name,
		cadence,
		itemKind,
		amountType,
		scheduleMode,
		scheduleWeekdays,
		scheduleNth,
		perOccAmt,
		matchMinAmt,
		matchMaxAmt,
		matchDayTol,
		scaleFiveWeekends,
		cutFlex,
		round2(mapFloat(body, "expected_amount", 0)),
		dueDay,
		dueMonth,
		mapOptDate(body, "renewal_date"),
		accountID,
		fundingAccountID,
		mapString(body, "account_label", ""),
		categoryID,
		matchPattern,
		groupAll,
		isVariable,
		mapBool(body, "is_autopay", true),
		mapInt(body, "sort_order", 100),
		mapString(body, "notes", ""),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"bill": bill})
}

func (d *Domain) handleUpdateBill(w http.ResponseWriter, r *http.Request) {
	billID, err := pathInt64(r, "bill_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid bill_id")
		return
	}
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	// Support merchant_pattern alias for match_pattern
	if _, hasMatch := body["match_pattern"]; !hasMatch {
		if mp, hasMerch := body["merchant_pattern"]; hasMerch {
			body["match_pattern"] = mp
		}
	}

	allowedCols := []string{
		"name",
		"cadence",
		"item_kind",
		"amount_type",
		"schedule_mode",
		"schedule_weekdays",
		"schedule_nth",
		"per_occurrence_amount",
		"match_min_amount",
		"match_max_amount",
		"match_day_tolerance",
		"scale_five_weekends",
		"cut_flexibility",
		"expected_amount",
		"due_day",
		"due_month",
		"renewal_date",
		"account_id",
		"funding_account_id",
		"account_label",
		"category_id",
		"match_pattern",
		"group_all_matches",
		"is_variable",
		"is_autopay",
		"is_active",
		"sort_order",
		"notes",
	}

	clauses := make([]string, 0, len(allowedCols)+1)
	args := make([]any, 0, len(allowedCols)+1)
	argIdx := 1

	for _, col := range allowedCols {
		raw, ok := body[col]
		if !ok {
			continue
		}
		var val any
		switch col {
		case "name", "account_label", "match_pattern", "notes":
			if raw == nil {
				continue
			}
			val = strings.TrimSpace(toString(raw))
		case "cadence":
			if raw == nil {
				continue
			}
			s := strings.TrimSpace(toString(raw))
			if !validCadences[s] {
				writeErr(w, http.StatusBadRequest, "Invalid cadence: "+s)
				return
			}
			val = s
		case "item_kind":
			if raw == nil {
				continue
			}
			s, okKind := normalizeBudgetItemKind(toString(raw))
			if !okKind {
				writeErr(w, http.StatusBadRequest, "Invalid item_kind: "+s)
				return
			}
			val = s
		case "amount_type":
			if raw == nil {
				continue
			}
			s := strings.ToLower(strings.TrimSpace(toString(raw)))
			if !validAmountTypes[s] {
				writeErr(w, http.StatusBadRequest, "Invalid amount_type: "+s)
				return
			}
			val = s
		case "schedule_mode":
			if raw == nil {
				continue
			}
			s := strings.ToLower(strings.TrimSpace(toString(raw)))
			if !validScheduleModes[s] {
				writeErr(w, http.StatusBadRequest, "Invalid schedule_mode: "+s)
				return
			}
			val = s
		case "schedule_weekdays":
			val = weekdaysToInt16(parseWeekdaysFromAny(raw))
		case "schedule_nth":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				n := int(toInt64(raw))
				if n != -1 && (n < 1 || n > 5) {
					writeErr(w, http.StatusBadRequest, "schedule_nth must be 1-5 or -1")
					return
				}
				val = int16(n)
			}
		case "per_occurrence_amount", "match_min_amount", "match_max_amount":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				val = round2(math.Max(0, toFloat(raw)))
			}
		case "match_day_tolerance":
			if raw == nil {
				val = 3
			} else {
				tol := int(toInt64(raw))
				if tol < 0 || tol > 14 {
					tol = 3
				}
				val = tol
			}
		case "due_month":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				dm := int(toInt64(raw))
				if dm < 1 || dm > 12 {
					writeErr(w, http.StatusBadRequest, "due_month must be between 1 and 12")
					return
				}
				val = int16(dm)
			}
		case "cut_flexibility":
			if raw == nil {
				continue
			}
			s := strings.TrimSpace(toString(raw))
			if !validCutFlexibilities[s] {
				writeErr(w, http.StatusBadRequest, "Invalid cut_flexibility: "+s)
				return
			}
			val = s
		case "expected_amount":
			if raw == nil {
				continue
			}
			val = round2(toFloat(raw))
		case "due_day":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				dd := int(toInt64(raw))
				if dd < 1 || dd > 31 {
					writeErr(w, http.StatusBadRequest, "due_day must be between 1 and 31")
					return
				}
				val = dd
			}
		case "renewal_date":
			val = mapOptDate(body, "renewal_date")
		case "account_id", "funding_account_id", "category_id":
			if p := mapOptInt64(body, col); p != nil {
				val = *p
			} else {
				val = nil
			}
		case "group_all_matches", "is_variable", "is_autopay", "is_active", "scale_five_weekends":
			if raw == nil {
				continue
			}
			val = toBool(raw)
		case "sort_order":
			if raw == nil {
				continue
			}
			val = int(toInt64(raw))
		}
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, argIdx))
		args = append(args, val)
		argIdx++
	}

	if len(clauses) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	clauses = append(clauses, "updated_at = NOW()")
	args = append(args, billID)

	sql := fmt.Sprintf("UPDATE fin.recurring_bills SET %s WHERE id = $%d RETURNING *", strings.Join(clauses, ", "), argIdx)
	bill, err := queryRowMap(r.Context(), d.db, sql, args...)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Bill not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bill": bill})
}

func (d *Domain) handleDeleteBill(w http.ResponseWriter, r *http.Request) {
	billID, err := pathInt64(r, "bill_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid bill_id")
		return
	}
	var id int64
	err = d.db.QueryRow(r.Context(),
		"UPDATE fin.recurring_bills SET is_active = FALSE, updated_at = NOW() WHERE id = $1 RETURNING id",
		billID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Bill not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------------------------------------------------------------------
// 2. Monthly Working Sheet ("This Month") — /api/budget/month/*
// ---------------------------------------------------------------------------

// getMonthlyBudgetPayload computes the full Monthly Budget working sheet payload
// (or future preview) for monthStart. Reused by HTTP, MCP tools, and dashboard.
func (d *Domain) getMonthlyBudgetPayload(ctx context.Context, monthStart time.Time) (map[string]any, error) {
	monthStart = normalizeMonthStart(monthStart)
	monthEnd := budgetNextMonthStart(monthStart)
	monthStr := monthStart.Format("2006-01")
	today := budgetTodayUTC()
	currentMonth := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	dim := daysInMonth(monthStart.Year(), monthStart.Month())

	mb, err := queryRowMap(ctx, d.db,
		"SELECT * FROM fin.monthly_budgets WHERE budget_month = $1 LIMIT 1",
		monthStart,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		mb = nil
		err = nil
	}
	if err != nil {
		return nil, err
	}

	if mb == nil && !monthStart.After(currentMonth) {
		tx, err := d.db.Begin(ctx)
		if err != nil {
			return nil, err
		}
		mb, _, _, err = cloneMainBudgetToMonth(ctx, tx, monthStart)
		if err != nil {
			_ = tx.Rollback(ctx)
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
	}

	availableMonths, err := fetchAvailableMonths(ctx, d.db)
	if err != nil {
		return nil, err
	}
	latestAIReview, err := fetchLatestAIReview(ctx, d.db)
	if err != nil {
		return nil, err
	}

	if mb == nil {
		// Future month not yet created: return preview from Main Budget
		checkingBalance, checkingSource, checkingAccounts, err := d.resolveCheckingBalance(ctx, d.db, nil)
		if err != nil {
			return nil, err
		}
		_, _, expectedFirst, err := resolveIncomeBaseline(ctx, d.db)
		if err != nil {
			return nil, err
		}
		nextMonthTotal, nextMonthSource, err := resolveNextMonthBudgetTotal(ctx, d.db, monthStart)
		if err != nil {
			return nil, err
		}

		previewRows, err := queryRowsMaps(ctx, d.db, `
			SELECT rb.*,
				   COALESCE(a.name, NULLIF(rb.account_label, ''), 'Unassigned') AS account_name,
				   COALESCE(a.code, rb.account_label, '') AS account_code,
				   c.name AS category_name
			FROM fin.recurring_bills rb
			LEFT JOIN fin.accounts a ON a.id = rb.account_id
			LEFT JOIN fin.categories c ON c.id = rb.category_id
			WHERE rb.is_active = TRUE
			ORDER BY rb.sort_order ASC, rb.due_day ASC NULLS LAST, rb.name ASC
		`)
		if err != nil {
			return nil, err
		}

		previewBills := make([]map[string]any, 0)
		previewBuckets := make([]map[string]any, 0)
		previewProgressive := make([]map[string]any, 0)
		previewSinking := make([]map[string]any, 0)
		var unpaidPreview, bucketsPreview, progressivePreview, sinkingPreview float64

		for _, item := range previewRows {
			cadence := toString(item["cadence"])
			kind, _ := normalizeBudgetItemKind(toString(item["item_kind"]))
			spec := buildScheduleSpecFromMap(item)
			scaled := ComputeScaledMonthlyAmount(spec, monthStart)
			item["scale_note"] = scaled.ScaleNote
			item["scheduled_dates"] = scaled.ScheduledISOs
			item["occurrence_count"] = scaled.OccurrenceCount
			item["amount_type"] = spec.AmountType
			if kind == "sinking_fund" || (cadence != "monthly" && cadence != "weekly" && cadence != "biweekly") {
				// Annual / Periodic items: auto-inject FULL amount only when due in this month ($0 otherwise)
				if scaled.IsDueThisMonth {
					item["expected_amount"] = scaled.MonthlyAmount
					item["item_kind"] = "bill"
					unpaidPreview += scaled.MonthlyAmount
					previewBills = append(previewBills, item)
				}
			} else if kind == "variable_bucket" || spec.AmountType == "variable" {
				item["expected_amount"] = scaled.MonthlyAmount
				bucketsPreview += scaled.MonthlyAmount
				previewBuckets = append(previewBuckets, item)
			} else {
				item["expected_amount"] = scaled.MonthlyAmount
				unpaidPreview += scaled.MonthlyAmount
				previewBills = append(previewBills, item)
			}
		}

		unpaidPreview = round2(unpaidPreview)
		bucketsPreview = round2(bucketsPreview)
		progressivePreview = round2(progressivePreview)
		sinkingPreview = round2(sinkingPreview)
		remainingPreview := round2(unpaidPreview + bucketsPreview + progressivePreview)
		projectedSurplusPreview := round2(checkingBalance - remainingPreview + expectedFirst - nextMonthTotal)

		return map[string]any{
			"exists":                          false,
			"month":                           monthStr,
			"available_months":                availableMonths,
			"monthly_budget":                  nil,
			"checking_balance":                checkingBalance,
			"checking_balance_source":         checkingSource,
			"checking_accounts":               checkingAccounts,
			"expected_first_paychecks":        expectedFirst,
			"expected_first_paychecks_source": "income_sources",
			"next_month_budget_total":         nextMonthTotal,
			"next_month_source":               nextMonthSource,
			"remaining_this_month":            remainingPreview,
			"raw_projected_surplus":           projectedSurplusPreview,
			"net_surplus":                     projectedSurplusPreview,
			"projected_surplus":               projectedSurplusPreview,
			"preview": map[string]any{
				"recurring_bills":   previewBills,
				"variable_buckets":  previewBuckets,
				"progressive_items": previewProgressive,
				"sinking_funds":     previewSinking,
				"total_expected":    round2(unpaidPreview + bucketsPreview + progressivePreview + sinkingPreview),
			},
			"recurring_bills":        []map[string]any{},
			"variable_buckets":       []map[string]any{},
			"progressive_items":      []map[string]any{},
			"sinking_funds":          []map[string]any{},
			"account_breakdown":      []AccountBreakdownGroup{},
			"credit_card_plan":       ComputeSmartCCPaymentAndSurplus(0, 0, projectedSurplusPreview, 100),
			"discretionary_spending": map[string]any{"total": 0.0, "count": 0, "transactions": []map[string]any{}},
			"latest_ai_review":       latestAIReview,
		}, nil
	}

	mbID := toInt64(mb["id"])

	// Auto-inject any active Annual/Periodic items whose due_month matches this month (full amount, zero sinking fund)
	if annualDueRows, aErr := queryRowsMaps(ctx, d.db, `
		SELECT rb.*
		FROM fin.recurring_bills rb
		WHERE rb.is_active = TRUE
		  AND rb.cadence IN ('annual', 'semi_annual', 'quarterly')
		  AND NOT EXISTS (
		      SELECT 1 FROM fin.monthly_budget_lines l
		      WHERE l.monthly_budget_id = $1 AND l.recurring_bill_id = rb.id
		  )
	`, mbID); aErr == nil {
		for _, arb := range annualDueRows {
			spec := buildScheduleSpecFromMap(arb)
			scaled := ComputeScaledMonthlyAmount(spec, monthStart)
			if !scaled.IsDueThisMonth {
				continue
			}
			_, _ = d.db.Exec(ctx, `
				INSERT INTO fin.monthly_budget_lines (
					monthly_budget_id, recurring_bill_id, name, item_kind, cadence, amount_type,
					schedule_mode, schedule_weekdays, schedule_nth, per_occurrence_amount,
					match_pattern, match_min_amount, match_max_amount, match_day_tolerance,
					scale_five_weekends, scale_note, cut_flexibility,
					expected_amount, due_day, due_month,
					account_id, funding_account_id, account_label, category_id, sort_order, notes
				)
				VALUES (
					$1, $2, $3, 'bill', $4, $5,
					$6, $7, $8, $9,
					$10, $11, $12, $13,
					FALSE, $14, $15,
					$16, $17, $18,
					$19, $20, $21, $22, $23, $24
				)
			`,
				mbID, toInt64(arb["id"]), toString(arb["name"]), spec.Cadence, spec.AmountType,
				spec.ScheduleMode, weekdaysToInt16(spec.ScheduleWeekdays), arb["schedule_nth"], scaled.PerOccurrenceAmount,
				toString(arb["match_pattern"]), arb["match_min_amount"], arb["match_max_amount"], int(toInt64(arb["match_day_tolerance"])),
				scaled.ScaleNote, toString(arb["cut_flexibility"]),
				scaled.MonthlyAmount, arb["due_day"], arb["due_month"],
				arb["account_id"], arb["funding_account_id"], toString(arb["account_label"]), arb["category_id"],
				int(toInt64(arb["sort_order"])), toString(arb["notes"]),
			)
		}
	}

	// Load lines for this month (including resolved funding account for per-account breakdown & CC planning)
	lines, err := queryRowsMaps(ctx, d.db, `
		SELECT
			l.*,
			COALESCE(a.name, NULLIF(l.account_label, ''), 'Unassigned') AS account_name,
			COALESCE(a.code, l.account_label, '') AS account_code,
			COALESCE(l.funding_account_id, l.account_id, rb.funding_account_id, rb.account_id) AS resolved_funding_account_id,
			fa.code AS funding_account_code,
			fa.name AS funding_account_name,
			fa.account_type AS funding_account_type,
			c.name AS category_name,
			c.color AS category_color,
			rb.is_autopay,
			rb.is_variable,
			rb.match_pattern,
			COALESCE(rb.group_all_matches, FALSE) AS group_all_matches
		FROM fin.monthly_budget_lines l
		LEFT JOIN fin.accounts a ON a.id = l.account_id
		LEFT JOIN fin.recurring_bills rb ON rb.id = l.recurring_bill_id
		LEFT JOIN fin.accounts fa ON fa.id = COALESCE(l.funding_account_id, l.account_id, rb.funding_account_id, rb.account_id)
		LEFT JOIN fin.categories c ON c.id = l.category_id
		WHERE l.monthly_budget_id = $1
		ORDER BY l.sort_order ASC, l.due_day ASC NULLS LAST, l.name ASC
	`, mbID)
	if err != nil {
		return nil, err
	}

	// Load categories for bucket matching
	catRows, err := queryRowsMaps(ctx, d.db, "SELECT id, name FROM fin.categories WHERE is_active = TRUE")
	if err != nil {
		return nil, err
	}
	catByLowerName := make(map[string]int64, len(catRows))
	for _, r := range catRows {
		catByLowerName[strings.ToLower(toString(r["name"]))] = toInt64(r["id"])
	}

	// Load all non-transfer, non-reimbursement cashflow outgoing transactions for this month
	monthExpenses, err := queryRowsMaps(ctx, d.db, `
		SELECT
			t.id, t.account_id, t.posted_date, t.amount, t.merchant_name,
			t.description, t.category_id, t.is_pending, t.notes,
			a.name AS account_name, a.code AS account_code, a.account_type,
			COALESCE(c.name, 'Uncategorized') AS category_name,
			COALESCE(c.color, '#94a3b8') AS category_color
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
		  AND t.posted_date >= $1
		  AND t.posted_date < $2
		  AND t.amount < 0
		  AND t.is_transfer = FALSE
		  AND t.is_reimbursement = FALSE
		  AND COALESCE(c.kind, '') <> 'reimbursement'
		ORDER BY t.posted_date DESC, t.id DESC
	`, monthStart, monthEnd)
	if err != nil {
		return nil, err
	}

	// Load multi-transaction links for this month's lines
	mltRows, err := queryRowsMaps(ctx, d.db, `
		SELECT
			mlt.monthly_budget_line_id,
			mlt.amount_override,
			mlt.linked_at,
			t.id, t.posted_date, t.merchant_name, t.description, t.amount,
			a.code AS account_code, a.name AS account_name
		FROM fin.monthly_line_transactions mlt
		JOIN fin.monthly_budget_lines l ON l.id = mlt.monthly_budget_line_id
		JOIN fin.transactions t ON t.id = mlt.transaction_id
		JOIN fin.accounts a ON a.id = t.account_id
		WHERE l.monthly_budget_id = $1
		ORDER BY t.posted_date DESC, t.id DESC
	`, mbID)
	if err != nil {
		return nil, err
	}

	linkedByLine := make(map[int64][]map[string]any)
	linkedTxIDsByLine := make(map[int64]map[int64]bool)
	matchedTxIDs := make(map[int64]bool)

	for _, r := range mltRows {
		lid := toInt64(r["monthly_budget_line_id"])
		tid := toInt64(r["id"])
		txObj := map[string]any{
			"id":              tid,
			"posted_date":     r["posted_date"],
			"merchant_name":   r["merchant_name"],
			"description":     r["description"],
			"amount":          r["amount"],
			"amount_override": r["amount_override"],
			"linked_at":       r["linked_at"],
			"account_code":    r["account_code"],
			"account_name":    r["account_name"],
		}
		linkedByLine[lid] = append(linkedByLine[lid], txObj)
		if linkedTxIDsByLine[lid] == nil {
			linkedTxIDsByLine[lid] = make(map[int64]bool)
		}
		linkedTxIDsByLine[lid][tid] = true
		matchedTxIDs[tid] = true
	}

	// Fallback for legacy single matched_transaction_id not yet in fin.monthly_line_transactions
	type lineTxPair struct {
		lineID int64
		txID   int64
	}
	fallbackPairs := make([]lineTxPair, 0)
	fallbackIDSet := make(map[int64]bool)
	for _, line := range lines {
		lid := toInt64(line["id"])
		if line["matched_transaction_id"] != nil {
			mtxInt := toInt64(line["matched_transaction_id"])
			matchedTxIDs[mtxInt] = true
			if linkedTxIDsByLine[lid] == nil || !linkedTxIDsByLine[lid][mtxInt] {
				fallbackPairs = append(fallbackPairs, lineTxPair{lineID: lid, txID: mtxInt})
				fallbackIDSet[mtxInt] = true
			}
		}
	}

	if len(fallbackPairs) > 0 {
		fallbackIDs := make([]int64, 0, len(fallbackIDSet))
		for tid := range fallbackIDSet {
			fallbackIDs = append(fallbackIDs, tid)
		}
		fbRows, err := queryRowsMaps(ctx, d.db, `
			SELECT
				t.id, t.posted_date, t.merchant_name, t.description, t.amount,
				a.code AS account_code, a.name AS account_name
			FROM fin.transactions t
			JOIN fin.accounts a ON a.id = t.account_id
			WHERE t.id = ANY($1)
		`, fallbackIDs)
		if err != nil {
			return nil, err
		}
		fbByID := make(map[int64]map[string]any, len(fbRows))
		for _, r := range fbRows {
			fbByID[toInt64(r["id"])] = r
		}
		for _, p := range fallbackPairs {
			if txObj, ok := fbByID[p.txID]; ok {
				linkedByLine[p.lineID] = append(linkedByLine[p.lineID], txObj)
				if linkedTxIDsByLine[p.lineID] == nil {
					linkedTxIDsByLine[p.lineID] = make(map[int64]bool)
				}
				linkedTxIDsByLine[p.lineID][p.txID] = true
			}
		}
	}

	// Also collect occurrence-matched transaction IDs for discretionary exclusion
	occMatches, err := queryRowsMaps(ctx, d.db, `
		SELECT matched_transaction_id
		FROM fin.recurring_bill_occurrences
		WHERE budget_month = $1 AND matched_transaction_id IS NOT NULL
	`, monthStart)
	if err != nil {
		return nil, err
	}
	for _, r := range occMatches {
		matchedTxIDs[toInt64(r["matched_transaction_id"])] = true
	}

	// Resolve checking balance & primary checking account BEFORE partitioning so unassigned lines default to Primary Checking
	checkingBalance, checkingSource, checkingAccounts, err := d.resolveCheckingBalance(
		ctx, d.db, mb["checking_balance_override"],
	)
	if err != nil {
		return nil, err
	}
	var defaultCheckID int64
	defaultCheckCode := ""
	defaultCheckName := "Primary Checking"
	if len(checkingAccounts) > 0 {
		defaultCheckID = toInt64(checkingAccounts[0]["id"])
		defaultCheckCode = toString(checkingAccounts[0]["code"])
		if nm := strings.TrimSpace(toString(checkingAccounts[0]["name"])); nm != "" {
			defaultCheckName = nm
		}
	}

	// Partition lines (fixed bills, progressive lines, variable buckets, sinking funds)
	recurringBills := make([]map[string]any, 0)
	progressiveItems := make([]map[string]any, 0)
	variableBuckets := make([]map[string]any, 0)
	sinkingFunds := make([]map[string]any, 0)
	allBucketCategoryIDs := make(map[int64]bool)
	breakdownInputs := make([]AccountBreakdownLineInput, 0, len(lines))

	var (
		unpaidBillsTotal          float64
		paidBillsTotal            float64
		billsExpectedTotal        float64
		progressiveExpectedTotal  float64
		progressivePaidTotal      float64
		progressiveRemainingTotal float64
		bucketsExpectedTotal      float64
		bucketsSpentTotal         float64
		bucketsRemainingTotal     float64
		bucketOverageTotal        float64
		sinkingFundsTotal         float64
	)

	sumLinkedPaid := func(links []map[string]any) float64 {
		sum := 0.0
		for _, txObj := range links {
			if txObj["amount_override"] != nil {
				sum += math.Abs(toFloat(txObj["amount_override"]))
			} else {
				sum += math.Abs(toFloat(txObj["amount"]))
			}
		}
		return round2(sum)
	}

	for _, item := range lines {
		lid := toInt64(item["id"])
		lineLinks := linkedByLine[lid]
		if lineLinks == nil {
			lineLinks = []map[string]any{}
		}
		item["linked_transactions"] = lineLinks
		item["linked_count"] = len(lineLinks)
		item["group_all_matches"] = toBool(item["group_all_matches"])

		kind, _ := normalizeBudgetItemKind(toString(item["item_kind"]))
		item["item_kind"] = kind
		spec := buildScheduleSpecFromMap(item)
		scaled := ComputeScaledMonthlyAmount(spec, monthStart)
		item["cadence"] = spec.Cadence
		item["amount_type"] = spec.AmountType
		item["schedule_mode"] = spec.ScheduleMode
		item["schedule_weekdays"] = spec.ScheduleWeekdays
		item["scheduled_dates"] = scaled.ScheduledISOs
		item["occurrence_count"] = scaled.OccurrenceCount
		if strings.TrimSpace(toString(item["scale_note"])) == "" && scaled.ScaleNote != "" {
			item["scale_note"] = scaled.ScaleNote
		}
		expected := round2(toFloat(item["expected_amount"]))
		linkedPaid := sumLinkedPaid(lineLinks)
		manualPaid := round2(math.Max(0, toFloat(item["manual_paid_amount"])))
		var estRemOverride *float64
		if item["estimated_remaining_override"] != nil {
			v := round2(math.Max(0, toFloat(item["estimated_remaining_override"])))
			estRemOverride = &v
		}

		// Resolve funding account metadata (fallback -> Primary Checking)
		fundID := toInt64(item["resolved_funding_account_id"])
		fundCode := strings.TrimSpace(toString(item["funding_account_code"]))
		fundName := strings.TrimSpace(toString(item["funding_account_name"]))
		fundType := strings.ToLower(strings.TrimSpace(toString(item["funding_account_type"])))
		if fundID <= 0 || fundName == "" {
			fundID = defaultCheckID
			fundCode = defaultCheckCode
			fundName = defaultCheckName
			fundType = "checking"
		}
		item["effective_funding_account_id"] = fundID
		item["funding_account_code"] = fundCode
		item["funding_account_name"] = fundName
		item["funding_account_type"] = fundType

		switch kind {
		case "variable_bucket":
			catIDs := resolveBucketCategoryIDs(toString(item["name"]), item["category_id"], catByLowerName)
			sortedCatIDs := make([]int64, 0, len(catIDs))
			for cid := range catIDs {
				allBucketCategoryIDs[cid] = true
				sortedCatIDs = append(sortedCatIDs, cid)
			}
			sort.Slice(sortedCatIDs, func(i, j int) bool { return sortedCatIDs[i] < sortedCatIDs[j] })

			var catSpent float64
			txCount := 0
			countedTx := make(map[int64]bool)
			for _, txRow := range monthExpenses {
				if txRow["category_id"] != nil && catIDs[toInt64(txRow["category_id"])] {
					catSpent += math.Abs(toFloat(txRow["amount"]))
					countedTx[toInt64(txRow["id"])] = true
					txCount++
				}
			}
			for _, txObj := range lineLinks {
				tid := toInt64(txObj["id"])
				if !countedTx[tid] {
					if txObj["amount_override"] != nil {
						catSpent += math.Abs(toFloat(txObj["amount_override"]))
					} else {
						catSpent += math.Abs(toFloat(txObj["amount"]))
					}
					txCount++
				}
			}
			metrics := ComputeProgressiveLineMetrics(ProgressiveLineInput{
				ExpectedAmount:             expected,
				LinkedPaidTotal:            round2(catSpent),
				ManualPaidAmount:           manualPaid,
				EstimatedRemainingOverride: estRemOverride,
			})

			var pace float64
			if monthStart.Equal(currentMonth) {
				dayOfMonth := today.Day()
				if dayOfMonth < 1 {
					dayOfMonth = 1
				}
				pace = round2((metrics.TotalPaid / float64(dayOfMonth)) * float64(dim))
			} else if monthStart.Before(currentMonth) {
				pace = metrics.TotalPaid
			} else {
				pace = 0
			}

			bucketsExpectedTotal += metrics.EffectiveBudget
			bucketsSpentTotal += metrics.TotalPaid
			bucketsRemainingTotal += metrics.Remaining
			bucketOverageTotal += metrics.Overage

			item["category_ids"] = sortedCatIDs
			item["linked_paid_total"] = linkedPaid
			item["manual_paid_amount"] = metrics.ManualPaidAmount
			item["total_paid"] = metrics.TotalPaid
			item["spent"] = metrics.TotalPaid
			item["tx_count"] = txCount
			item["remaining"] = metrics.Remaining
			item["overage"] = metrics.Overage
			item["effective_budget"] = metrics.EffectiveBudget
			item["pct_used"] = metrics.PctUsed
			item["has_remaining_override"] = metrics.HasRemainingOverride
			item["projected_month_end_pace"] = pace
			variableBuckets = append(variableBuckets, item)

			breakdownInputs = append(breakdownInputs, AccountBreakdownLineInput{
				ID:                   lid,
				Name:                 toString(item["name"]),
				ItemKind:             kind,
				FundingAccountID:     fundID,
				AccountCode:          fundCode,
				AccountName:          fundName,
				AccountType:          fundType,
				Budgeted:             metrics.EffectiveBudget,
				Paid:                 metrics.TotalPaid,
				Remaining:            metrics.Remaining,
				IsPaid:               metrics.Remaining <= 0.005,
				HasRemainingOverride: metrics.HasRemainingOverride,
			})

		case "sinking_fund":
			// Legacy 1/12th sinking_fund lines are ignored (ZERO monthly sinking-fund math);
			// annual items are injected in full only in their due month as regular bills.
			continue

		default:
			billsExpectedTotal += expected
			billPaid := 0.0
			billRem := expected
			if toBool(item["is_paid"]) {
				actualVal := expected
				if item["actual_amount"] != nil {
					actualVal = toFloat(item["actual_amount"])
				}
				billPaid = round2(actualVal)
				billRem = 0
				paidBillsTotal += billPaid
			} else {
				unpaidBillsTotal += expected
			}
			item["linked_paid_total"] = linkedPaid
			item["manual_paid_amount"] = manualPaid
			item["total_paid"] = round2(math.Max(billPaid, linkedPaid+manualPaid))
			item["remaining"] = billRem
			recurringBills = append(recurringBills, item)

			breakdownInputs = append(breakdownInputs, AccountBreakdownLineInput{
				ID:               lid,
				Name:             toString(item["name"]),
				ItemKind:         "bill",
				FundingAccountID: fundID,
				AccountCode:      fundCode,
				AccountName:      fundName,
				AccountType:      fundType,
				Budgeted:         round2(math.Max(expected, billPaid)),
				Paid:             billPaid,
				Remaining:        billRem,
				IsPaid:           toBool(item["is_paid"]),
			})
		}
	}

	unpaidBillsTotal = round2(unpaidBillsTotal)
	paidBillsTotal = round2(paidBillsTotal)
	billsExpectedTotal = round2(billsExpectedTotal)
	progressiveExpectedTotal = round2(progressiveExpectedTotal)
	progressivePaidTotal = round2(progressivePaidTotal)
	progressiveRemainingTotal = round2(progressiveRemainingTotal)
	bucketsExpectedTotal = round2(bucketsExpectedTotal)
	bucketsSpentTotal = round2(bucketsSpentTotal)
	bucketsRemainingTotal = round2(bucketsRemainingTotal)
	bucketOverageTotal = round2(bucketOverageTotal)
	sinkingFundsTotal = round2(sinkingFundsTotal)

	// Per-account breakdown & CC-funded budget total
	accountBreakdown, ccBudgetTotal := BuildAccountBreakdown(breakdownInputs)

	// Total active Credit Card debt balance across all active credit_card accounts
	var totalCCBalance float64
	_ = d.db.QueryRow(ctx, `
		SELECT COALESCE(SUM(ABS(current_balance)), 0)
		FROM fin.accounts
		WHERE is_active = TRUE AND account_type = 'credit_card'
	`).Scan(&totalCCBalance)
	totalCCBalance = round2(totalCCBalance)

	// Expected 1st-of-month paychecks
	_, _, defaultFirstPaychecks, err := resolveIncomeBaseline(ctx, d.db)
	if err != nil {
		return nil, err
	}
	var expectedFirstPaychecks float64
	firstPaychecksSource := "income_sources"
	if mb["expected_first_paychecks"] != nil {
		expectedFirstPaychecks = round2(toFloat(mb["expected_first_paychecks"]))
		firstPaychecksSource = "override"
	} else {
		expectedFirstPaychecks = defaultFirstPaychecks
	}

	// Next month budget total
	nextMonthBudgetTotal, nextMonthSource, err := resolveNextMonthBudgetTotal(ctx, d.db, monthStart)
	if err != nil {
		return nil, err
	}

	// End-of-Month Projected Surplus (raw checking surplus before extra CC prepayment)
	remainingThisMonth := round2(unpaidBillsTotal + progressiveRemainingTotal + bucketsRemainingTotal)
	rawSurplus := round2(
		checkingBalance - remainingThisMonth + expectedFirstPaychecks - nextMonthBudgetTotal,
	)

	ccSplitPct := 100.0
	if mb["cc_surplus_split_pct"] != nil {
		ccSplitPct = toFloat(mb["cc_surplus_split_pct"])
	}

	// Live Flow & Rules evaluation: saved visual flow rules drive Checking Cushion,
	// CC IF/THEN condition/cap, and custom destination allocations directly on Budget Home.
	_, activeFlowGraph, flowRules, _ := d.loadActiveBudgetFlow(ctx)
	flowEval := EvaluateBudgetFlow(activeFlowGraph, FlowLiveInputs{
		CheckingBalance:        checkingBalance,
		ExpectedFirstPaychecks: expectedFirstPaychecks,
		RemainingThisMonth:     remainingThisMonth,
		NextMonthBudgetTotal:   nextMonthBudgetTotal,
		CreditCardBalance:      totalCCBalance,
		CCBudgetTotal:          ccBudgetTotal,
	})

	// Apply Checking Cushion reserve from flow rules before splitting surplus
	distributableSurplus := round2(rawSurplus - flowEval.CheckingCushion)
	ccPlan := ComputeSmartCCPaymentAndSurplus(totalCCBalance, ccBudgetTotal, distributableSurplus, ccSplitPct)
	// Honor Flow Engine CC condition disable/threshold & optional max dollar cap
	if !flowRules.CCConditionEnabled || !flowEval.CCConditionMatched {
		ccPlan.SurplusToCC = 0
		ccPlan.EstCCPayment = 0
		ccPlan.CanPayInFull = false
		ccPlan.NetSurplus = distributableSurplus
		ccPlan.SnowballSurplus = round2(math.Max(0, distributableSurplus))
		ccPlan.RemainingCCBalance = totalCCBalance
	} else if flowRules.CCMaxPaymentCap > 0 && ccPlan.EstCCPayment > flowRules.CCMaxPaymentCap {
		ccPlan.EstCCPayment = round2(flowRules.CCMaxPaymentCap)
		ccPlan.SurplusToCC = round2(math.Max(0, ccPlan.EstCCPayment-ccBudgetTotal))
		ccPlan.CanPayInFull = ccPlan.EstCCPayment >= totalCCBalance
		ccPlan.RemainingCCBalance = round2(math.Max(0, totalCCBalance-ccPlan.EstCCPayment))
		ccPlan.NetSurplus = round2(distributableSurplus - ccPlan.SurplusToCC)
		ccPlan.SnowballSurplus = round2(math.Max(0, ccPlan.NetSurplus))
	}
	projectedSurplus := rawSurplus

	// Persist cached projected_surplus if changed
	needsUpdate := mb["projected_surplus"] == nil || round2(toFloat(mb["projected_surplus"])) != projectedSurplus
	if needsUpdate {
		if _, err := d.db.Exec(ctx, `
			UPDATE fin.monthly_budgets
			SET projected_surplus = $1, updated_at = NOW()
			WHERE id = $2
		`, projectedSurplus, mbID); err != nil {
			return nil, err
		}
	}

	// Discretionary spending (expenses not matched to bills/progressive lines and not in variable bucket categories)
	discTxs := make([]map[string]any, 0)
	var discTotal float64
	for _, txRow := range monthExpenses {
		tid := toInt64(txRow["id"])
		if matchedTxIDs[tid] {
			continue
		}
		if txRow["category_id"] != nil && allBucketCategoryIDs[toInt64(txRow["category_id"])] {
			continue
		}
		discTxs = append(discTxs, txRow)
		discTotal += math.Abs(toFloat(txRow["amount"]))
	}
	discTotal = round2(discTotal)

	sort.Slice(discTxs, func(i, j int) bool {
		ai := math.Abs(toFloat(discTxs[i]["amount"]))
		aj := math.Abs(toFloat(discTxs[j]["amount"]))
		if ai != aj {
			return ai > aj
		}
		return toString(discTxs[i]["posted_date"]) > toString(discTxs[j]["posted_date"])
	})
	discTop := discTxs
	if len(discTop) > 25 {
		discTop = discTop[:25]
	}

	mb["projected_surplus"] = projectedSurplus

	return map[string]any{
		"exists":                          true,
		"month":                           monthStr,
		"available_months":                availableMonths,
		"monthly_budget":                  mb,
		"checking_balance":                checkingBalance,
		"checking_balance_source":         checkingSource,
		"checking_accounts":               checkingAccounts,
		"recurring_bills":                 recurringBills,
		"progressive_items":               progressiveItems,
		"variable_buckets":                variableBuckets,
		"sinking_funds":                   sinkingFunds,
		"unpaid_bills_total":              unpaidBillsTotal,
		"paid_bills_total":                paidBillsTotal,
		"bills_expected_total":            billsExpectedTotal,
		"progressive_expected_total":      progressiveExpectedTotal,
		"progressive_paid_total":          progressivePaidTotal,
		"progressive_remaining_total":     progressiveRemainingTotal,
		"buckets_expected_total":          bucketsExpectedTotal,
		"buckets_spent_total":             bucketsSpentTotal,
		"buckets_remaining_total":         bucketsRemainingTotal,
		"bucket_overage_total":            bucketOverageTotal,
		"sinking_funds_total":             sinkingFundsTotal,
		"remaining_this_month":            remainingThisMonth,
		"expected_first_paychecks":        expectedFirstPaychecks,
		"expected_first_paychecks_source": firstPaychecksSource,
		"next_month_budget_total":         nextMonthBudgetTotal,
		"next_month_source":               nextMonthSource,
		"raw_projected_surplus":           rawSurplus,
		"checking_cushion":                flowEval.CheckingCushion,
		"distributable_surplus":           distributableSurplus,
		"projected_surplus":               projectedSurplus,
		"net_surplus":                     ccPlan.NetSurplus,
		"account_breakdown":               accountBreakdown,
		"credit_card_plan":                ccPlan,
		"flow_rules":                      flowRules,
		"flow_evaluation":                 flowEval,
		"discretionary_spending": map[string]any{
			"total":        discTotal,
			"count":        len(discTxs),
			"transactions": discTop,
		},
		"latest_ai_review": latestAIReview,
	}, nil
}

func (d *Domain) handleGetBudgetMonth(w http.ResponseWriter, r *http.Request) {
	monthStart := parseMonthStart(r.URL.Query().Get("month"))
	payload, err := d.getMonthlyBudgetPayload(r.Context(), monthStart)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (d *Domain) handleListBudgetMonths(w http.ResponseWriter, r *http.Request) {
	rows, err := queryRowsMaps(r.Context(), d.db, `
		SELECT
			mb.*,
			to_char(mb.budget_month, 'YYYY-MM') AS month,
			(SELECT COUNT(*) FROM fin.monthly_budget_lines l WHERE l.monthly_budget_id = mb.id) AS line_count
		FROM fin.monthly_budgets mb
		ORDER BY mb.budget_month DESC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	months := make([]string, 0, len(rows))
	for _, row := range rows {
		months = append(months, toString(row["month"]))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"months": months,
		"items":  rows,
	})
}

func (d *Domain) handleCreateBudgetMonth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	monthRaw := mapString(body, "month", "")
	if monthRaw == "" {
		monthRaw = r.URL.Query().Get("month")
	}
	if len(monthRaw) < 7 || len(monthRaw) > 10 {
		writeErr(w, http.StatusBadRequest, "month is required in YYYY-MM or YYYY-MM-DD format")
		return
	}
	monthStart := parseMonthStart(monthRaw)

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	mb, created, lineCount, err := cloneMainBudgetToMonth(ctx, tx, monthStart)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":             true,
		"month":          monthStart.Format("2006-01"),
		"created":        created,
		"line_count":     lineCount,
		"monthly_budget": mb,
	})
}

func (d *Domain) handleUpdateBudgetMonth(w http.ResponseWriter, r *http.Request) {
	monthParam := strings.TrimSpace(r.PathValue("month"))
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	monthStart := parseMonthStart(monthParam)

	clauses := make([]string, 0, 5)
	args := make([]any, 0, 5)
	argIdx := 1

	for _, col := range []string{"checking_balance_override", "expected_first_paychecks", "cc_surplus_split_pct", "notes", "status"} {
		raw, ok := body[col]
		if !ok {
			continue
		}
		var val any
		switch col {
		case "status":
			s := strings.TrimSpace(toString(raw))
			if !validBudgetStatuses[s] {
				writeErr(w, http.StatusBadRequest, "Invalid status: "+s)
				return
			}
			val = s
		case "notes":
			if raw == nil {
				val = ""
			} else {
				val = strings.TrimSpace(toString(raw))
			}
		case "cc_surplus_split_pct":
			pct := toFloat(raw)
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
			val = round2(pct)
		case "checking_balance_override", "expected_first_paychecks":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				val = round2(toFloat(raw))
			}
		}
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, argIdx))
		args = append(args, val)
		argIdx++
	}

	if len(clauses) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	clauses = append(clauses, "updated_at = NOW()")
	args = append(args, monthStart)

	sql := fmt.Sprintf("UPDATE fin.monthly_budgets SET %s WHERE budget_month = $%d RETURNING *", strings.Join(clauses, ", "), argIdx)
	mb, err := queryRowMap(r.Context(), d.db, sql, args...)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("Monthly budget for %s not found", monthStart.Format("2006-01")))
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"monthly_budget": mb})
}

func (d *Domain) handleDeleteBudgetMonth(w http.ResponseWriter, r *http.Request) {
	monthStart := parseMonthStart(strings.TrimSpace(r.PathValue("month")))
	var id int64
	err := d.db.QueryRow(r.Context(),
		"DELETE FROM fin.monthly_budgets WHERE budget_month = $1 RETURNING id",
		monthStart,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("Monthly budget for %s not found", monthStart.Format("2006-01")))
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "month": monthStart.Format("2006-01")})
}

func (d *Domain) handleAddMonthlyBudgetLine(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	name := mapString(body, "name", "")
	if name == "" || len(name) > 140 {
		writeErr(w, http.StatusBadRequest, "name is required (1-140 chars)")
		return
	}
	itemKind, okKind := normalizeBudgetItemKind(mapString(body, "item_kind", "bill"))
	if !okKind {
		writeErr(w, http.StatusBadRequest, "Invalid item_kind: "+itemKind)
		return
	}
	cadence := strings.ToLower(mapString(body, "cadence", "monthly"))
	if !validCadences[cadence] {
		writeErr(w, http.StatusBadRequest, "Invalid cadence: "+cadence)
		return
	}
	amountType := strings.ToLower(mapString(body, "amount_type", ""))
	if amountType == "" {
		if itemKind == "variable_bucket" {
			amountType = "variable"
		} else {
			amountType = "fixed"
		}
	}
	if !validAmountTypes[amountType] {
		writeErr(w, http.StatusBadRequest, "Invalid amount_type: "+amountType)
		return
	}
	if amountType == "variable" && itemKind == "bill" && (cadence == "monthly" || cadence == "weekly" || cadence == "biweekly") {
		itemKind = "variable_bucket"
	}
	scheduleMode := strings.ToLower(mapString(body, "schedule_mode", ""))
	if scheduleMode == "" {
		if cadence == "weekly" || cadence == "biweekly" {
			scheduleMode = "weekdays"
		} else {
			scheduleMode = "day_of_month"
		}
	}
	if !validScheduleModes[scheduleMode] {
		writeErr(w, http.StatusBadRequest, "Invalid schedule_mode: "+scheduleMode)
		return
	}
	scheduleWeekdays := parseWeekdaysFromAny(body["schedule_weekdays"])
	var scheduleNth any
	var scheduleNthPtr *int
	if p := mapOptInt64(body, "schedule_nth"); p != nil {
		if *p != -1 && (*p < 1 || *p > 5) {
			writeErr(w, http.StatusBadRequest, "schedule_nth must be 1-5 or -1")
			return
		}
		v := int(*p)
		scheduleNth = int16(v)
		scheduleNthPtr = &v
	}
	var perOccArg any
	var perOccPtr *float64
	if p := mapOptFloat(body, "per_occurrence_amount"); p != nil && *p > 0 {
		v := round2(*p)
		perOccArg = v
		perOccPtr = &v
	}
	var matchMinArg, matchMaxArg any
	if p := mapOptFloat(body, "match_min_amount"); p != nil && *p >= 0 {
		matchMinArg = round2(*p)
	}
	if p := mapOptFloat(body, "match_max_amount"); p != nil && *p >= 0 {
		matchMaxArg = round2(*p)
	}
	matchDayTol := mapInt(body, "match_day_tolerance", 3)
	if matchDayTol < 0 || matchDayTol > 14 {
		matchDayTol = 3
	}
	scaleFiveWeekends := mapBool(body, "scale_five_weekends", false)
	matchPattern := mapString(body, "match_pattern", "")
	cutFlex := mapString(body, "cut_flexibility", "essential")
	if !validCutFlexibilities[cutFlex] {
		writeErr(w, http.StatusBadRequest, "Invalid cut_flexibility: "+cutFlex)
		return
	}

	var dueDay any
	if p := mapOptInt64(body, "due_day"); p != nil {
		if *p < 1 || *p > 31 {
			writeErr(w, http.StatusBadRequest, "due_day must be between 1 and 31")
			return
		}
		dueDay = int(*p)
	}
	var accountID any
	if p := mapOptInt64(body, "account_id"); p != nil {
		accountID = *p
	}
	var categoryID any
	if p := mapOptInt64(body, "category_id"); p != nil {
		categoryID = *p
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var mbID int64
	if p := mapOptInt64(body, "monthly_budget_id"); p != nil {
		mbID = *p
	} else {
		monthRaw := mapString(body, "month", "")
		if monthRaw == "" {
			monthRaw = strings.TrimSpace(r.PathValue("month"))
		}
		monthStart := parseMonthStart(monthRaw)
		row, qErr := budgetQueryMap(ctx, tx,
			"SELECT id FROM fin.monthly_budgets WHERE budget_month = $1 LIMIT 1",
			monthStart,
		)
		if qErr == nil && row != nil {
			mbID = toInt64(row["id"])
		} else if errors.Is(qErr, pgx.ErrNoRows) {
			if !monthStart.After(currentMonthStart()) {
				mb, _, _, cErr := cloneMainBudgetToMonth(ctx, tx, monthStart)
				if cErr != nil {
					writeErr(w, http.StatusInternalServerError, cErr.Error())
					return
				}
				mbID = toInt64(mb["id"])
			} else {
				writeErr(w, http.StatusNotFound, fmt.Sprintf("Monthly budget for %s does not exist.", monthStart.Format("2006-01")))
				return
			}
		} else {
			writeErr(w, http.StatusInternalServerError, qErr.Error())
			return
		}
	}

	var targetMonthStart time.Time
	_ = tx.QueryRow(ctx, "SELECT budget_month FROM fin.monthly_budgets WHERE id = $1", mbID).Scan(&targetMonthStart)
	if targetMonthStart.IsZero() {
		targetMonthStart = currentMonthStart()
	}

	var dueDayPtr *int
	if dueDay != nil {
		dd := dueDay.(int)
		dueDayPtr = &dd
	}
	rawExpected := round2(mapFloat(body, "expected_amount", 0))
	if perOccPtr == nil && (cadence == "weekly" || cadence == "biweekly") && rawExpected > 0 {
		v := rawExpected
		perOccPtr = &v
		perOccArg = v
	}
	scaled := ComputeScaledMonthlyAmount(ScheduleBudgetSpec{
		Cadence:             cadence,
		AmountType:          amountType,
		ExpectedAmount:      rawExpected,
		PerOccurrenceAmount: perOccPtr,
		DueDay:              dueDayPtr,
		ScheduleMode:        scheduleMode,
		ScheduleWeekdays:    scheduleWeekdays,
		ScheduleNth:         scheduleNthPtr,
		ScaleFiveWeekends:   scaleFiveWeekends,
	}, targetMonthStart)
	expected := rawExpected
	if cadence == "weekly" || cadence == "biweekly" || scaleFiveWeekends {
		expected = scaled.MonthlyAmount
	}
	isPaid := mapBool(body, "is_paid", false)
	paidDate := mapOptDate(body, "paid_date")
	if paidDate == nil && isPaid {
		paidDate = budgetTodayUTC()
	}
	var actual any
	if p := mapOptFloat(body, "actual_amount"); p != nil {
		actual = round2(*p)
	} else if isPaid {
		actual = expected
	}

	var fundingAccountID any
	if p := mapOptInt64(body, "funding_account_id"); p != nil {
		fundingAccountID = *p
	}
	manualPaid := round2(math.Max(0, mapFloat(body, "manual_paid_amount", 0)))
	var estRemOverride any
	if p := mapOptFloat(body, "estimated_remaining_override"); p != nil {
		estRemOverride = round2(math.Max(0, *p))
	}

	line, err := budgetQueryMap(ctx, tx, `
		INSERT INTO fin.monthly_budget_lines (
			monthly_budget_id, name, item_kind, cadence, amount_type,
			schedule_mode, schedule_weekdays, schedule_nth, per_occurrence_amount,
			match_pattern, match_min_amount, match_max_amount, match_day_tolerance,
			scale_five_weekends, scale_note, cut_flexibility, expected_amount,
			actual_amount, manual_paid_amount, estimated_remaining_override,
			is_paid, paid_date, due_day, account_id, funding_account_id, account_label,
			category_id, sort_order, notes
		)
		VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9,
			$10, $11, $12, $13,
			$14, $15, $16, $17,
			$18, $19, $20,
			$21, $22, $23, $24, $25, $26,
			$27, $28, $29
		)
		RETURNING *
	`,
		mbID,
		name,
		itemKind,
		cadence,
		amountType,
		scheduleMode,
		weekdaysToInt16(scheduleWeekdays),
		scheduleNth,
		perOccArg,
		matchPattern,
		matchMinArg,
		matchMaxArg,
		matchDayTol,
		scaleFiveWeekends,
		scaled.ScaleNote,
		cutFlex,
		expected,
		actual,
		manualPaid,
		estRemOverride,
		isPaid,
		paidDate,
		dueDay,
		accountID,
		fundingAccountID,
		mapString(body, "account_label", ""),
		categoryID,
		mapInt(body, "sort_order", 100),
		mapString(body, "notes", ""),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"line": line})
}

func (d *Domain) handleUpdateMonthlyBudgetLine(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	lineID, err := pathInt64(r, "line_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid line_id")
		return
	}
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	allowedCols := []string{
		"name",
		"item_kind",
		"cadence",
		"amount_type",
		"schedule_mode",
		"schedule_weekdays",
		"schedule_nth",
		"per_occurrence_amount",
		"match_pattern",
		"match_min_amount",
		"match_max_amount",
		"match_day_tolerance",
		"scale_five_weekends",
		"scale_note",
		"cut_flexibility",
		"expected_amount",
		"actual_amount",
		"manual_paid_amount",
		"estimated_remaining_override",
		"is_paid",
		"paid_date",
		"due_day",
		"account_id",
		"funding_account_id",
		"account_label",
		"category_id",
		"matched_transaction_id",
		"sort_order",
		"notes",
	}

	updates := make(map[string]any)
	order := make([]string, 0, len(allowedCols))
	for _, col := range allowedCols {
		raw, ok := body[col]
		if !ok {
			continue
		}
		var val any
		switch col {
		case "item_kind":
			s, okKind := normalizeBudgetItemKind(toString(raw))
			if !okKind {
				writeErr(w, http.StatusBadRequest, "Invalid item_kind: "+s)
				return
			}
			val = s
		case "cadence":
			s := strings.ToLower(strings.TrimSpace(toString(raw)))
			if !validCadences[s] {
				writeErr(w, http.StatusBadRequest, "Invalid cadence: "+s)
				return
			}
			val = s
		case "amount_type":
			s := strings.ToLower(strings.TrimSpace(toString(raw)))
			if !validAmountTypes[s] {
				writeErr(w, http.StatusBadRequest, "Invalid amount_type: "+s)
				return
			}
			val = s
		case "schedule_mode":
			s := strings.ToLower(strings.TrimSpace(toString(raw)))
			if !validScheduleModes[s] {
				writeErr(w, http.StatusBadRequest, "Invalid schedule_mode: "+s)
				return
			}
			val = s
		case "schedule_weekdays":
			val = weekdaysToInt16(parseWeekdaysFromAny(raw))
		case "schedule_nth":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				n := int(toInt64(raw))
				if n != -1 && (n < 1 || n > 5) {
					writeErr(w, http.StatusBadRequest, "schedule_nth must be 1-5 or -1")
					return
				}
				val = int16(n)
			}
		case "per_occurrence_amount", "match_min_amount", "match_max_amount":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				val = round2(math.Max(0, toFloat(raw)))
			}
		case "match_day_tolerance":
			if raw == nil {
				val = 3
			} else {
				tol := int(toInt64(raw))
				if tol < 0 || tol > 14 {
					tol = 3
				}
				val = tol
			}
		case "due_month":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				dm := int(toInt64(raw))
				if dm < 1 || dm > 12 {
					writeErr(w, http.StatusBadRequest, "due_month must be between 1 and 12")
					return
				}
				val = int16(dm)
			}
		case "scale_five_weekends":
			val = toBool(raw)
		case "cut_flexibility":
			s := strings.TrimSpace(toString(raw))
			if !validCutFlexibilities[s] {
				writeErr(w, http.StatusBadRequest, "Invalid cut_flexibility: "+s)
				return
			}
			val = s
		case "name", "account_label", "match_pattern", "scale_note", "notes":
			if raw == nil {
				val = ""
			} else {
				val = strings.TrimSpace(toString(raw))
			}
		case "expected_amount", "actual_amount":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				val = round2(toFloat(raw))
			}
		case "manual_paid_amount":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = 0.0
			} else {
				val = round2(math.Max(0, toFloat(raw)))
			}
		case "estimated_remaining_override":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				val = round2(math.Max(0, toFloat(raw)))
			}
		case "is_paid":
			val = toBool(raw)
		case "paid_date":
			val = mapOptDate(body, "paid_date")
		case "due_day":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				dd := int(toInt64(raw))
				if dd < 1 || dd > 31 {
					writeErr(w, http.StatusBadRequest, "due_day must be between 1 and 31")
					return
				}
				val = dd
			}
		case "account_id", "funding_account_id", "category_id", "matched_transaction_id":
			if p := mapOptInt64(body, col); p != nil {
				val = *p
			} else {
				val = nil
			}
		case "sort_order":
			if raw == nil {
				val = 100
			} else {
				val = int(toInt64(raw))
			}
		}
		updates[col] = val
		order = append(order, col)
	}

	if len(updates) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := budgetQueryMap(ctx, tx, `
		SELECT l.*, mb.budget_month
		FROM fin.monthly_budget_lines l
		JOIN fin.monthly_budgets mb ON mb.id = l.monthly_budget_id
		WHERE l.id = $1
	`, lineID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Monthly budget line not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if isPaidVal, hasIsPaid := updates["is_paid"]; hasIsPaid {
		_, hasPaidDate := updates["paid_date"]
		if toBool(isPaidVal) && !hasPaidDate && existing["paid_date"] == nil {
			updates["paid_date"] = budgetTodayUTC()
			order = append(order, "paid_date")
		} else if !toBool(isPaidVal) && !hasPaidDate {
			updates["paid_date"] = nil
			order = append(order, "paid_date")
		}
	}

	clauses := make([]string, 0, len(order)+1)
	args := make([]any, 0, len(order)+1)
	argIdx := 1
	for _, col := range order {
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, argIdx))
		args = append(args, updates[col])
		argIdx++
	}
	clauses = append(clauses, "updated_at = NOW()")
	args = append(args, lineID)

	sql := fmt.Sprintf("UPDATE fin.monthly_budget_lines SET %s WHERE id = $%d RETURNING *", strings.Join(clauses, ", "), argIdx)
	updated, err := budgetQueryMap(ctx, tx, sql, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Keep legacy recurring_bill_occurrences in sync if linked to a recurring bill
	if updated["recurring_bill_id"] != nil {
		bmStr := toString(existing["budget_month"])
		var paidDateArg any
		if updated["paid_date"] != nil {
			ps := toString(updated["paid_date"])
			paidDateArg = parseDatePtr(&ps)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.recurring_bill_occurrences (
				recurring_bill_id, budget_month, expected_amount,
				actual_amount, is_paid, paid_date, matched_transaction_id, notes
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (recurring_bill_id, budget_month) DO UPDATE SET
				expected_amount = EXCLUDED.expected_amount,
				actual_amount = EXCLUDED.actual_amount,
				is_paid = EXCLUDED.is_paid,
				paid_date = EXCLUDED.paid_date,
				matched_transaction_id = EXCLUDED.matched_transaction_id,
				notes = EXCLUDED.notes,
				updated_at = NOW()
		`,
			toInt64(updated["recurring_bill_id"]),
			parseMonthStart(bmStr),
			toFloat(updated["expected_amount"]),
			updated["actual_amount"],
			toBool(updated["is_paid"]),
			paidDateArg,
			updated["matched_transaction_id"],
			toString(updated["notes"]),
		); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"line": updated})
}

func (d *Domain) handleDeleteMonthlyBudgetLine(w http.ResponseWriter, r *http.Request) {
	lineID, err := pathInt64(r, "line_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid line_id")
		return
	}
	var id int64
	err = d.db.QueryRow(r.Context(),
		"DELETE FROM fin.monthly_budget_lines WHERE id = $1 RETURNING id",
		lineID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Monthly budget line not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) handleLinkMonthlyLineTransactions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	lineID, err := pathInt64(r, "line_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid line_id")
		return
	}
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	selectedIDs := make([]int64, 0)
	seen := make(map[int64]bool)
	if single := mapOptInt64(body, "transaction_id"); single != nil {
		selectedIDs = append(selectedIDs, *single)
		seen[*single] = true
	}
	for _, tid := range mapInt64Slice(body, "transaction_ids") {
		if !seen[tid] {
			selectedIDs = append(selectedIDs, tid)
			seen[tid] = true
		}
	}

	replaceExisting := mapBool(body, "replace_existing", false)
	updateBillPattern := mapBool(body, "update_bill_pattern", false)

	if len(selectedIDs) == 0 && !replaceExisting {
		writeErr(w, http.StatusBadRequest, "At least one transaction_id is required")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := budgetQueryMap(ctx, tx, `
		SELECT l.*, mb.budget_month
		FROM fin.monthly_budget_lines l
		JOIN fin.monthly_budgets mb ON mb.id = l.monthly_budget_id
		WHERE l.id = $1
	`, lineID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Monthly budget line not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	txByID := make(map[int64]map[string]any)
	if len(selectedIDs) > 0 {
		txRows, err := budgetQueryMaps(ctx, tx, `
			SELECT id, account_id, posted_date, amount, merchant_name, description
			FROM fin.transactions
			WHERE id = ANY($1)
		`, selectedIDs)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, row := range txRows {
			txByID[toInt64(row["id"])] = row
		}
		if len(txByID) != len(selectedIDs) {
			writeErr(w, http.StatusNotFound, "One or more transactions not found")
			return
		}
	}

	if !replaceExisting && existing["matched_transaction_id"] != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
			VALUES ($1, $2)
			ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
		`, lineID, toInt64(existing["matched_transaction_id"])); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if replaceExisting {
		if _, err := tx.Exec(ctx,
			"DELETE FROM fin.monthly_line_transactions WHERE monthly_budget_line_id = $1",
			lineID,
		); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	for _, tid := range selectedIDs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
			VALUES ($1, $2)
			ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
		`, lineID, tid); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	budgetMonth := parseMonthStart(toString(existing["budget_month"]))
	updatedLine, linkedTxs, actual, latestTxID, isPaid, err := recalculateLineFromLinks(ctx, tx, lineID, budgetMonth)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var updatedBill map[string]any
	if existing["recurring_bill_id"] != nil && len(linkedTxs) > 0 {
		billID := toInt64(existing["recurring_bill_id"])
		bill, bErr := budgetQueryMap(ctx, tx, "SELECT * FROM fin.recurring_bills WHERE id = $1", billID)
		if bErr == nil && bill != nil {
			newPattern := toString(bill["match_pattern"])
			newGroupAll := toBool(bill["group_all_matches"])

			firstTx := linkedTxs[0]
			if len(selectedIDs) > 0 {
				if ft, ok := txByID[selectedIDs[0]]; ok {
					firstTx = ft
				}
			}

			explicitPat := mapString(body, "match_pattern", "")
			if explicitPat == "" {
				explicitPat = mapString(body, "merchant_pattern", "")
			}
			if explicitPat != "" {
				newPattern = truncateRunes(explicitPat, 120)
			} else if updateBillPattern {
				cand := strings.TrimSpace(toString(firstTx["merchant_name"]))
				if cand == "" {
					cand = strings.TrimSpace(toString(firstTx["description"]))
				}
				if cand != "" {
					newPattern = truncateRunes(cand, 80)
				}
			}

			if rawGA, hasGA := body["group_all_matches"]; hasGA && rawGA != nil {
				newGroupAll = toBool(rawGA)
			} else if updateBillPattern && len(linkedTxs) > 1 {
				newGroupAll = true
			}

			var latestArg any
			if latestTxID != nil {
				latestArg = *latestTxID
			}
			updatedBill, err = budgetQueryMap(ctx, tx, `
				UPDATE fin.recurring_bills
				SET last_seen_tx_id = $1,
					last_seen_at = NOW(),
					match_pattern = $2,
					group_all_matches = $3,
					updated_at = NOW()
				WHERE id = $4
				RETURNING *
			`, latestArg, newPattern, newGroupAll, billID)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		} else if bErr != nil && !errors.Is(bErr, pgx.ErrNoRows) {
			writeErr(w, http.StatusInternalServerError, bErr.Error())
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	updatedLine["linked_transactions"] = linkedTxs
	updatedLine["linked_count"] = len(linkedTxs)
	var actualOut any
	if actual != nil {
		actualOut = *actual
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"line":                updatedLine,
		"bill":                updatedBill,
		"linked_transactions": linkedTxs,
		"linked_count":        len(linkedTxs),
		"actual_amount":       actualOut,
		"is_paid":             isPaid,
	})
}

func (d *Domain) handleUnlinkMonthlyLineTransaction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	lineID, err := pathInt64(r, "line_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid line_id")
		return
	}
	txID, err := pathInt64(r, "tx_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid tx_id")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := budgetQueryMap(ctx, tx, `
		SELECT l.*, mb.budget_month
		FROM fin.monthly_budget_lines l
		JOIN fin.monthly_budgets mb ON mb.id = l.monthly_budget_id
		WHERE l.id = $1
	`, lineID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Monthly budget line not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var deletedID int64
	delErr := tx.QueryRow(ctx, `
		DELETE FROM fin.monthly_line_transactions
		WHERE monthly_budget_line_id = $1 AND transaction_id = $2
		RETURNING id
	`, lineID, txID).Scan(&deletedID)
	deleted := delErr == nil
	if delErr != nil && !errors.Is(delErr, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, delErr.Error())
		return
	}

	legacyMatch := existing["matched_transaction_id"] != nil && toInt64(existing["matched_transaction_id"]) == txID
	if !deleted && !legacyMatch {
		writeErr(w, http.StatusNotFound, "Linked transaction not found on this line")
		return
	}

	budgetMonth := parseMonthStart(toString(existing["budget_month"]))
	updatedLine, linkedTxs, actual, _, isPaid, err := recalculateLineFromLinks(ctx, tx, lineID, budgetMonth)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	updatedLine["linked_transactions"] = linkedTxs
	updatedLine["linked_count"] = len(linkedTxs)
	var actualOut any
	if actual != nil {
		actualOut = *actual
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"line":                updatedLine,
		"linked_transactions": linkedTxs,
		"linked_count":        len(linkedTxs),
		"actual_amount":       actualOut,
		"is_paid":             isPaid,
	})
}

// ---------------------------------------------------------------------------
// 3. Master / Main Budget Template (/api/budget/main/*)
// ---------------------------------------------------------------------------

func (d *Domain) handleGetMainBudget(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	rows, err := queryRowsMaps(ctx, d.db, `
		SELECT
			rb.*,
			COALESCE(a.name, NULLIF(rb.account_label, ''), 'Unassigned') AS account_name,
			COALESCE(a.code, rb.account_label, '') AS account_code,
			c.name AS category_name,
			c.color AS category_color,
			lt.posted_date AS last_seen_tx_date,
			lt.amount AS last_seen_tx_amount,
			lt.merchant_name AS last_seen_tx_merchant
		FROM fin.recurring_bills rb
		LEFT JOIN fin.accounts a ON a.id = rb.account_id
		LEFT JOIN fin.categories c ON c.id = rb.category_id
		LEFT JOIN fin.transactions lt ON lt.id = rb.last_seen_tx_id
		WHERE rb.is_active = TRUE
		ORDER BY rb.sort_order ASC, rb.due_day ASC NULLS LAST, rb.name ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	incomeRows, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.income_sources
		WHERE is_active = TRUE
		ORDER BY earner_name ASC, source_name ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	bills := make([]map[string]any, 0)
	progressiveItems := make([]map[string]any, 0)
	variableBuckets := make([]map[string]any, 0)
	sinkingFunds := make([]map[string]any, 0)

	var (
		essentialTotal         float64
		stickyTotal            float64
		easyToCutTotal         float64
		monthlyBillsTotal      float64
		progressiveTotal       float64
		variableBucketsTotal   float64
		sinkingAnnualTotal float64
	)
	var priceReviewCount, linkedSeenCount, priceChangedCount, unlinkedCount int

	for _, item := range rows {
		item["group_all_matches"] = toBool(item["group_all_matches"])
		cadence := toString(item["cadence"])
		kind, _ := normalizeBudgetItemKind(toString(item["item_kind"]))
		item["item_kind"] = kind
		spec := buildScheduleSpecFromMap(item)
		scaled := ComputeScaledMonthlyAmount(spec, currentMonthStart())
		item["amount_type"] = spec.AmountType
		item["schedule_mode"] = spec.ScheduleMode
		item["schedule_weekdays"] = spec.ScheduleWeekdays
		item["scale_note"] = scaled.ScaleNote
		item["scheduled_dates"] = scaled.ScheduledISOs
		flex := toString(item["cut_flexibility"])
		if flex == "" {
			flex = "essential"
		}
		monthlyEq := proratedMonthlyAmount(item["expected_amount"], cadence)
		if cadence == "weekly" || cadence == "biweekly" || spec.ScaleFiveWeekends {
			monthlyEq = scaled.MonthlyAmount
		}
		item["monthly_equivalent"] = monthlyEq

		var linkHealth string
		if toString(item["price_review_status"]) == "needs_review" {
			linkHealth = "price_changed"
			priceReviewCount++
			priceChangedCount++
		} else if item["last_seen_tx_id"] != nil || item["last_seen_at"] != nil {
			linkHealth = "linked_seen"
			linkedSeenCount++
		} else {
			linkHealth = "unlinked"
			unlinkedCount++
		}
		item["link_health"] = linkHealth

		switch flex {
		case "easy_to_cut":
			easyToCutTotal += monthlyEq
		case "sticky":
			stickyTotal += monthlyEq
		default:
			essentialTotal += monthlyEq
		}

		if kind == "sinking_fund" || (cadence != "monthly" && cadence != "weekly" && cadence != "biweekly") {
			fullAmt := round2(toFloat(item["expected_amount"]))
			mult := 1.0
			if cadence == "semi_annual" {
				mult = 2.0
			} else if cadence == "quarterly" {
				mult = 4.0
			}
			sinkingAnnualTotal += round2(fullAmt * mult)
			item["monthly_prorated"] = 0.0
			item["monthly_equivalent"] = 0.0
			item["annual_total"] = round2(fullAmt * mult)
			if spec.DueMonth != nil {
				item["due_month"] = *spec.DueMonth
			}
			sinkingFunds = append(sinkingFunds, item)
		} else if kind == "variable_bucket" || spec.AmountType == "variable" {
			variableBucketsTotal += monthlyEq
			variableBuckets = append(variableBuckets, item)
		} else {
			monthlyBillsTotal += monthlyEq
			bills = append(bills, item)
		}
	}

	incomeSources := make([]map[string]any, 0, len(incomeRows))
	var monthlyNetIncome, annualBonuses float64
	for _, inc := range incomeRows {
		mNet := round2(budgetMonthlyIncomeFromSource(inc))
		monthlyNetIncome += mNet
		annualBonuses += round2(toFloat(inc["annual_bonus"]))
		inc["monthly_net"] = mNet
		incomeSources = append(incomeSources, inc)
	}

	essentialTotal = round2(essentialTotal)
	stickyTotal = round2(stickyTotal)
	easyToCutTotal = round2(easyToCutTotal)
	monthlyBillsTotal = round2(monthlyBillsTotal)
	progressiveTotal = round2(progressiveTotal)
	variableBucketsTotal = round2(variableBucketsTotal)
	sinkingAnnualTotal = round2(sinkingAnnualTotal)
	monthlyNetIncome = round2(monthlyNetIncome)
	annualBonuses = round2(annualBonuses)

	totalMonthlyOutgoing := round2(monthlyBillsTotal + progressiveTotal + variableBucketsTotal)
	monthlySurplus := round2(monthlyNetIncome - totalMonthlyOutgoing)
	annualSurplus := round2(monthlySurplus*12.0 + annualBonuses - sinkingAnnualTotal)

	writeJSON(w, http.StatusOK, map[string]any{
		"bills":              bills,
		"progressive_items":  progressiveItems,
		"variable_buckets":   variableBuckets,
		"annual_items":       sinkingFunds,
		"sinking_funds":      sinkingFunds,
		"income_sources":     incomeSources,
		"essential_total":    essentialTotal,
		"sticky_total":       stickyTotal,
		"easy_to_cut_total":  easyToCutTotal,
		"price_review_count": priceReviewCount,
		"link_health_summary": map[string]any{
			"linked_seen":   linkedSeenCount,
			"price_changed": priceChangedCount,
			"unlinked":      unlinkedCount,
		},
		"totals": map[string]any{
			"monthly_bills_total":            monthlyBillsTotal,
			"progressive_total":              progressiveTotal,
			"variable_buckets_total":         variableBucketsTotal,
			"annual_items_total":             sinkingAnnualTotal,
			"sinking_funds_annual_total":     sinkingAnnualTotal,
			"sinking_funds_monthly_prorated": 0.0,
			"total_monthly_outgoing":         totalMonthlyOutgoing,
			"monthly_net_income":             monthlyNetIncome,
			"annual_bonuses":                 annualBonuses,
			"monthly_surplus":                monthlySurplus,
			"annual_surplus":                 annualSurplus,
			"essential_total":                essentialTotal,
			"sticky_total":                   stickyTotal,
			"easy_to_cut_total":              easyToCutTotal,
		},
	})
}

func (d *Domain) handleAcknowledgeBillPrice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	billID, err := pathInt64(r, "bill_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid bill_id")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	bill, err := budgetQueryMap(ctx, tx, `
		UPDATE fin.recurring_bills
		SET price_review_status = 'ok',
			previous_expected_amount = NULL,
			updated_at = NOW()
		WHERE id = $1
		RETURNING *
	`, billID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Bill not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE fin.monthly_budget_lines
		SET price_changed = FALSE, updated_at = NOW()
		WHERE recurring_bill_id = $1 AND price_changed = TRUE
	`, billID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bill": bill})
}

func (d *Domain) handleRevertBillPrice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	billID, err := pathInt64(r, "bill_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid bill_id")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	existing, err := budgetQueryMap(ctx, tx,
		"SELECT id, previous_expected_amount FROM fin.recurring_bills WHERE id = $1",
		billID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Bill not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing["previous_expected_amount"] == nil {
		writeErr(w, http.StatusBadRequest, "No previous expected amount to revert to")
		return
	}

	bill, err := budgetQueryMap(ctx, tx, `
		UPDATE fin.recurring_bills
		SET expected_amount = previous_expected_amount,
			price_review_status = 'ok',
			previous_expected_amount = NULL,
			updated_at = NOW()
		WHERE id = $1
		RETURNING *
	`, billID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if _, err := tx.Exec(ctx, `
		UPDATE fin.monthly_budget_lines
		SET expected_amount = $1,
			price_changed = FALSE,
			previous_amount = NULL,
			updated_at = NOW()
		WHERE recurring_bill_id = $2 AND price_changed = TRUE
	`, toFloat(bill["expected_amount"]), billID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bill": bill})
}

func (d *Domain) handleLinkBillTransaction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	billID, err := pathInt64(r, "bill_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid bill_id")
		return
	}
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	selectedIDs := make([]int64, 0)
	seen := make(map[int64]bool)
	if single := mapOptInt64(body, "transaction_id"); single != nil {
		selectedIDs = append(selectedIDs, *single)
		seen[*single] = true
	}
	for _, tid := range mapInt64Slice(body, "transaction_ids") {
		if !seen[tid] {
			selectedIDs = append(selectedIDs, tid)
			seen[tid] = true
		}
	}
	if len(selectedIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "At least one transaction_id is required")
		return
	}

	updateMatchPattern := mapBool(body, "update_match_pattern", true)
	replaceExisting := mapBool(body, "replace_existing", false)
	monthRaw := mapString(body, "month", "")

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	bill, err := budgetQueryMap(ctx, tx, "SELECT * FROM fin.recurring_bills WHERE id = $1", billID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Bill not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	txRows, err := budgetQueryMaps(ctx, tx, `
		SELECT id, account_id, posted_date, amount, merchant_name, description
		FROM fin.transactions
		WHERE id = ANY($1)
	`, selectedIDs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	txByID := make(map[int64]map[string]any, len(txRows))
	for _, row := range txRows {
		txByID[toInt64(row["id"])] = row
	}
	if len(txByID) != len(selectedIDs) {
		writeErr(w, http.StatusNotFound, "Transaction not found")
		return
	}

	firstTx := txByID[selectedIDs[0]]
	var targetMonth time.Time
	if monthRaw != "" {
		targetMonth = parseMonthStart(monthRaw)
	} else {
		targetMonth = parseMonthStart(toString(firstTx["posted_date"]))
	}

	mb, _, _, err := cloneMainBudgetToMonth(ctx, tx, targetMonth)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	mbID := toInt64(mb["id"])

	line, err := budgetQueryMap(ctx, tx, `
		SELECT * FROM fin.monthly_budget_lines
		WHERE monthly_budget_id = $1 AND recurring_bill_id = $2
		LIMIT 1
	`, mbID, billID)
	if errors.Is(err, pgx.ErrNoRows) {
		cadence := toString(bill["cadence"])
		rawKind := toString(bill["item_kind"])
		if rawKind == "" {
			rawKind = "bill"
		}
		var lineKind string
		var lineExpected float64
		if cadence == "monthly" {
			if validItemKinds[rawKind] {
				lineKind = rawKind
			} else {
				lineKind = "bill"
			}
			lineExpected = round2(toFloat(bill["expected_amount"]))
		} else {
			lineKind = "sinking_fund"
			lineExpected = proratedMonthlyAmount(bill["expected_amount"], cadence)
		}
		cutFlex := toString(bill["cut_flexibility"])
		if cutFlex == "" {
			cutFlex = "essential"
		}
		sortOrder := int(toInt64(bill["sort_order"]))
		if bill["sort_order"] == nil {
			sortOrder = 100
		}

		line, err = budgetQueryMap(ctx, tx, `
			INSERT INTO fin.monthly_budget_lines (
				monthly_budget_id, recurring_bill_id, name, item_kind, cut_flexibility,
				expected_amount, due_day, account_id, account_label, category_id,
				sort_order, notes
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			RETURNING *
		`,
			mbID,
			billID,
			toString(bill["name"]),
			lineKind,
			cutFlex,
			lineExpected,
			bill["due_day"],
			bill["account_id"],
			toString(bill["account_label"]),
			bill["category_id"],
			sortOrder,
			toString(bill["notes"]),
		)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	lineID := toInt64(line["id"])
	if !replaceExisting && line["matched_transaction_id"] != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
			VALUES ($1, $2)
			ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
		`, lineID, toInt64(line["matched_transaction_id"])); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	if replaceExisting {
		if _, err := tx.Exec(ctx,
			"DELETE FROM fin.monthly_line_transactions WHERE monthly_budget_line_id = $1",
			lineID,
		); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	for _, tid := range selectedIDs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
			VALUES ($1, $2)
			ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
		`, lineID, tid); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	updatedLine, linkedTxs, actual, latestTxID, _, err := recalculateLineFromLinks(ctx, tx, lineID, targetMonth)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	newPattern := toString(bill["match_pattern"])
	explicitPat := mapString(body, "match_pattern", "")
	if explicitPat == "" {
		explicitPat = mapString(body, "merchant_pattern", "")
	}
	if explicitPat != "" {
		newPattern = truncateRunes(explicitPat, 120)
	} else if updateMatchPattern {
		cand := strings.TrimSpace(toString(firstTx["merchant_name"]))
		if cand == "" {
			cand = strings.TrimSpace(toString(firstTx["description"]))
		}
		if cand != "" {
			newPattern = truncateRunes(cand, 80)
		}
	}

	var newGroupAll bool
	if rawGA, hasGA := body["group_all_matches"]; hasGA && rawGA != nil {
		newGroupAll = toBool(rawGA)
	} else if len(linkedTxs) > 1 {
		newGroupAll = true
	} else {
		newGroupAll = toBool(bill["group_all_matches"])
	}

	var latestArg any
	if latestTxID != nil {
		latestArg = *latestTxID
	}
	updatedBill, err := budgetQueryMap(ctx, tx, `
		UPDATE fin.recurring_bills
		SET last_seen_tx_id = $1,
			last_seen_at = NOW(),
			match_pattern = $2,
			group_all_matches = $3,
			updated_at = NOW()
		WHERE id = $4
		RETURNING *
	`, latestArg, newPattern, newGroupAll, billID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	linkedIDs := make([]int64, 0, len(linkedTxs))
	for _, lt := range linkedTxs {
		linkedIDs = append(linkedIDs, toInt64(lt["id"]))
	}
	updatedLine["linked_transactions"] = linkedTxs
	updatedLine["linked_count"] = len(linkedTxs)

	actualFloat := 0.0
	if actual != nil {
		actualFloat = *actual
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"bill":                updatedBill,
		"line":                updatedLine,
		"transaction_id":      latestArg,
		"transaction_ids":     linkedIDs,
		"linked_transactions": linkedTxs,
		"linked_count":        len(linkedTxs),
		"month":               targetMonth.Format("2006-01"),
		"actual_amount":       actualFloat,
	})
}

// ---------------------------------------------------------------------------
// 4. Named Alternate Budgets (/api/budget/alternates/*)
// ---------------------------------------------------------------------------

func (d *Domain) handleListAlternateBudgets(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	mainOutgoing, err := computeMainBudgetOutgoing(ctx, d.db)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	mainIncome, mainBonuses, _, err := resolveIncomeBaseline(ctx, d.db)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	mainSurplus := round2(mainIncome - mainOutgoing)

	alts, err := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.alternate_budgets
		WHERE is_archived = FALSE
		ORDER BY sort_order ASC, id DESC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	itemsByAlt := make(map[int64][]map[string]any)
	if len(alts) > 0 {
		altIDs := make([]int64, 0, len(alts))
		for _, a := range alts {
			altIDs = append(altIDs, toInt64(a["id"]))
		}
		allItems, err := queryRowsMaps(ctx, d.db, `
			SELECT * FROM fin.alternate_budget_items
			WHERE alternate_budget_id = ANY($1)
			ORDER BY sort_order ASC, id ASC
		`, altIDs)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, it := range allItems {
			aid := toInt64(it["alternate_budget_id"])
			itemsByAlt[aid] = append(itemsByAlt[aid], it)
		}
	}

	results := make([]map[string]any, 0, len(alts))
	for _, alt := range alts {
		aid := toInt64(alt["id"])
		altItems := itemsByAlt[aid]
		var monthlyOutgoing float64
		enabledCount := 0
		for _, it := range altItems {
			if toBool(it["is_enabled"]) {
				monthlyOutgoing += proratedMonthlyAmount(it["expected_amount"], toString(it["cadence"]))
				enabledCount++
			}
		}
		monthlyOutgoing = round2(monthlyOutgoing)
		monthlyIncome := round2(toFloat(alt["monthly_net_income"]))
		monthlySurplus := round2(monthlyIncome - monthlyOutgoing)

		alt["monthly_outgoing"] = monthlyOutgoing
		alt["monthly_surplus"] = monthlySurplus
		alt["diff_outgoing_vs_main"] = round2(monthlyOutgoing - mainOutgoing)
		alt["diff_surplus_vs_main"] = round2(monthlySurplus - mainSurplus)
		alt["item_count"] = len(altItems)
		alt["enabled_item_count"] = enabledCount
		results = append(results, alt)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":      results,
		"alternates": results,
		"main_baseline": map[string]any{
			"monthly_outgoing":   mainOutgoing,
			"monthly_net_income": mainIncome,
			"annual_bonuses":     mainBonuses,
			"monthly_surplus":    mainSurplus,
		},
	})
}

func (d *Domain) handleCreateAlternateBudget(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	name := mapString(body, "name", "")
	if name == "" || len(name) > 140 {
		writeErr(w, http.StatusBadRequest, "name is required (1-140 chars)")
		return
	}
	description := mapString(body, "description", "")
	source := mapString(body, "source", "main")
	if !validAltSources[source] {
		writeErr(w, http.StatusBadRequest, "Invalid source: "+source)
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	type clonedItem struct {
		sourceRecurringBillID any
		name                  string
		itemKind              string
		cadence               string
		cutFlexibility        string
		expectedAmount        float64
		accountLabel          string
		categoryID            any
		dueDay                any
		isEnabled             bool
		sortOrder             int
		notes                 string
	}

	var (
		sourceMonthDate any
		monthlyIncome   float64
		annualBonuses   float64
		clonedRows      []clonedItem
	)

	switch source {
	case "main":
		monthlyIncome, annualBonuses, _, err = resolveIncomeBaseline(ctx, tx)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		rbs, err := budgetQueryMaps(ctx, tx, `
			SELECT * FROM fin.recurring_bills
			WHERE is_active = TRUE
			ORDER BY sort_order ASC, due_day ASC NULLS LAST, name ASC
		`)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, rb := range rbs {
			ik := toString(rb["item_kind"])
			if ik == "" {
				ik = "bill"
			}
			cf := toString(rb["cut_flexibility"])
			if cf == "" {
				cf = "essential"
			}
			so := int(toInt64(rb["sort_order"]))
			if rb["sort_order"] == nil {
				so = 100
			}
			clonedRows = append(clonedRows, clonedItem{
				sourceRecurringBillID: toInt64(rb["id"]),
				name:                  toString(rb["name"]),
				itemKind:              ik,
				cadence:               toString(rb["cadence"]),
				cutFlexibility:        cf,
				expectedAmount:        round2(toFloat(rb["expected_amount"])),
				accountLabel:          toString(rb["account_label"]),
				categoryID:            rb["category_id"],
				dueDay:                rb["due_day"],
				isEnabled:             true,
				sortOrder:             so,
				notes:                 toString(rb["notes"]),
			})
		}

	case "month":
		srcMonth := parseMonthStart(mapString(body, "source_month", ""))
		sourceMonthDate = srcMonth
		mb, err := budgetQueryMap(ctx, tx,
			"SELECT id FROM fin.monthly_budgets WHERE budget_month = $1 LIMIT 1",
			srcMonth,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Sprintf("Monthly budget for %s not found", srcMonth.Format("2006-01")))
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		monthlyIncome, annualBonuses, _, err = resolveIncomeBaseline(ctx, tx)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		lines, err := budgetQueryMaps(ctx, tx, `
			SELECT * FROM fin.monthly_budget_lines
			WHERE monthly_budget_id = $1
			ORDER BY sort_order ASC, id ASC
		`, toInt64(mb["id"]))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, line := range lines {
			so := int(toInt64(line["sort_order"]))
			if line["sort_order"] == nil {
				so = 100
			}
			clonedRows = append(clonedRows, clonedItem{
				sourceRecurringBillID: line["recurring_bill_id"],
				name:                  toString(line["name"]),
				itemKind:              toString(line["item_kind"]),
				cadence:               "monthly",
				cutFlexibility:        toString(line["cut_flexibility"]),
				expectedAmount:        round2(toFloat(line["expected_amount"])),
				accountLabel:          toString(line["account_label"]),
				categoryID:            line["category_id"],
				dueDay:                line["due_day"],
				isEnabled:             true,
				sortOrder:             so,
				notes:                 toString(line["notes"]),
			})
		}

	case "alternate":
		srcAltIDPtr := mapOptInt64(body, "source_alternate_id")
		if srcAltIDPtr == nil {
			writeErr(w, http.StatusBadRequest, "source_alternate_id is required when source='alternate'")
			return
		}
		srcAltID := *srcAltIDPtr
		srcAlt, err := budgetQueryMap(ctx, tx, "SELECT * FROM fin.alternate_budgets WHERE id = $1", srcAltID)
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Source alternate budget not found")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		monthlyIncome = round2(toFloat(srcAlt["monthly_net_income"]))
		annualBonuses = round2(toFloat(srcAlt["annual_bonuses"]))
		if srcAlt["source_month"] != nil {
			sm := toString(srcAlt["source_month"])
			sourceMonthDate = parseDatePtr(&sm)
		}
		items, err := budgetQueryMaps(ctx, tx, `
			SELECT * FROM fin.alternate_budget_items
			WHERE alternate_budget_id = $1
			ORDER BY sort_order ASC, id ASC
		`, srcAltID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, it := range items {
			so := int(toInt64(it["sort_order"]))
			if it["sort_order"] == nil {
				so = 100
			}
			clonedRows = append(clonedRows, clonedItem{
				sourceRecurringBillID: it["source_recurring_bill_id"],
				name:                  toString(it["name"]),
				itemKind:              toString(it["item_kind"]),
				cadence:               toString(it["cadence"]),
				cutFlexibility:        toString(it["cut_flexibility"]),
				expectedAmount:        round2(toFloat(it["expected_amount"])),
				accountLabel:          toString(it["account_label"]),
				categoryID:            it["category_id"],
				dueDay:                it["due_day"],
				isEnabled:             toBool(it["is_enabled"]),
				sortOrder:             so,
				notes:                 toString(it["notes"]),
			})
		}
	}

	alt, err := budgetQueryMap(ctx, tx, `
		INSERT INTO fin.alternate_budgets (
			name, description, source_month, monthly_net_income, annual_bonuses
		)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING *
	`, name, description, sourceMonthDate, monthlyIncome, annualBonuses)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	altID := toInt64(alt["id"])

	insertedItems := make([]map[string]any, 0, len(clonedRows))
	for _, row := range clonedRows {
		it, err := budgetQueryMap(ctx, tx, `
			INSERT INTO fin.alternate_budget_items (
				alternate_budget_id, source_recurring_bill_id, name, item_kind,
				cadence, cut_flexibility, expected_amount, account_label,
				category_id, due_day, is_enabled, sort_order, notes
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			RETURNING *
		`,
			altID,
			row.sourceRecurringBillID,
			row.name,
			row.itemKind,
			row.cadence,
			row.cutFlexibility,
			row.expectedAmount,
			row.accountLabel,
			row.categoryID,
			row.dueDay,
			row.isEnabled,
			row.sortOrder,
			row.notes,
		)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		insertedItems = append(insertedItems, it)
	}

	comparison, err := computeAlternateComparison(ctx, tx, alt, insertedItems)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"alternate":  alt,
		"items":      insertedItems,
		"comparison": comparison,
	})
}

func (d *Domain) handleGetAlternateBudget(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	altID, err := pathInt64(r, "alt_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid alt_id")
		return
	}

	alt, err := queryRowMap(ctx, d.db, "SELECT * FROM fin.alternate_budgets WHERE id = $1", altID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Alternate budget not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	items, err := queryRowsMaps(ctx, d.db, `
		SELECT i.*, c.name AS category_name
		FROM fin.alternate_budget_items i
		LEFT JOIN fin.categories c ON c.id = i.category_id
		WHERE i.alternate_budget_id = $1
		ORDER BY i.sort_order ASC, i.id ASC
	`, altID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	comparison, err := computeAlternateComparison(ctx, d.db, alt, items)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	for _, it := range items {
		if toBool(it["is_enabled"]) {
			it["monthly_equivalent"] = proratedMonthlyAmount(it["expected_amount"], toString(it["cadence"]))
		} else {
			it["monthly_equivalent"] = 0.0
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"alternate":  alt,
		"items":      items,
		"comparison": comparison,
	})
}

func (d *Domain) handleUpdateAlternateBudget(w http.ResponseWriter, r *http.Request) {
	altID, err := pathInt64(r, "alt_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid alt_id")
		return
	}
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	clauses := make([]string, 0, 6)
	args := make([]any, 0, 6)
	argIdx := 1

	for _, col := range []string{"name", "description", "monthly_net_income", "annual_bonuses", "sort_order"} {
		raw, ok := body[col]
		if !ok || raw == nil {
			continue
		}
		var val any
		switch col {
		case "name":
			s := strings.TrimSpace(toString(raw))
			if s == "" || len(s) > 140 {
				writeErr(w, http.StatusBadRequest, "name must be 1-140 chars")
				return
			}
			val = s
		case "description":
			val = strings.TrimSpace(toString(raw))
		case "monthly_net_income", "annual_bonuses":
			val = round2(toFloat(raw))
		case "sort_order":
			val = int(toInt64(raw))
		}
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, argIdx))
		args = append(args, val)
		argIdx++
	}

	if len(clauses) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	clauses = append(clauses, "updated_at = NOW()")
	args = append(args, altID)

	sql := fmt.Sprintf("UPDATE fin.alternate_budgets SET %s WHERE id = $%d RETURNING *", strings.Join(clauses, ", "), argIdx)
	alt, err := queryRowMap(r.Context(), d.db, sql, args...)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Alternate budget not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alternate": alt})
}

func (d *Domain) handleDeleteAlternateBudget(w http.ResponseWriter, r *http.Request) {
	altID, err := pathInt64(r, "alt_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid alt_id")
		return
	}
	var id int64
	err = d.db.QueryRow(r.Context(),
		"DELETE FROM fin.alternate_budgets WHERE id = $1 RETURNING id",
		altID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Alternate budget not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) handleAddAlternateBudgetItem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	altID, err := pathInt64(r, "alt_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid alt_id")
		return
	}
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	name := mapString(body, "name", "")
	if name == "" || len(name) > 140 {
		writeErr(w, http.StatusBadRequest, "name is required (1-140 chars)")
		return
	}
	itemKind, okKind := normalizeBudgetItemKind(mapString(body, "item_kind", "bill"))
	if !okKind {
		writeErr(w, http.StatusBadRequest, "Invalid item_kind: "+itemKind)
		return
	}
	cadence := strings.ToLower(mapString(body, "cadence", "monthly"))
	if !validCadences[cadence] {
		writeErr(w, http.StatusBadRequest, "Invalid cadence: "+cadence)
		return
	}
	amountType := strings.ToLower(mapString(body, "amount_type", ""))
	if amountType == "" {
		if itemKind == "variable_bucket" {
			amountType = "variable"
		} else {
			amountType = "fixed"
		}
	}
	if !validAmountTypes[amountType] {
		writeErr(w, http.StatusBadRequest, "Invalid amount_type: "+amountType)
		return
	}
	scheduleMode := strings.ToLower(mapString(body, "schedule_mode", "day_of_month"))
	if !validScheduleModes[scheduleMode] {
		writeErr(w, http.StatusBadRequest, "Invalid schedule_mode: "+scheduleMode)
		return
	}
	scheduleWeekdays := weekdaysToInt16(parseWeekdaysFromAny(body["schedule_weekdays"]))
	var scheduleNth any
	if p := mapOptInt64(body, "schedule_nth"); p != nil {
		if *p != -1 && (*p < 1 || *p > 5) {
			writeErr(w, http.StatusBadRequest, "schedule_nth must be 1-5 or -1")
			return
		}
		scheduleNth = int16(*p)
	}
	var perOccArg, matchMinArg, matchMaxArg any
	if p := mapOptFloat(body, "per_occurrence_amount"); p != nil && *p > 0 {
		perOccArg = round2(*p)
	}
	if p := mapOptFloat(body, "match_min_amount"); p != nil && *p >= 0 {
		matchMinArg = round2(*p)
	}
	if p := mapOptFloat(body, "match_max_amount"); p != nil && *p >= 0 {
		matchMaxArg = round2(*p)
	}
	matchDayTol := mapInt(body, "match_day_tolerance", 3)
	if matchDayTol < 0 || matchDayTol > 14 {
		matchDayTol = 3
	}
	scaleFiveWeekends := mapBool(body, "scale_five_weekends", false)
	var fundingAcctArg any
	if p := mapOptInt64(body, "funding_account_id"); p != nil {
		fundingAcctArg = *p
	}
	cutFlex := mapString(body, "cut_flexibility", "essential")
	if !validCutFlexibilities[cutFlex] {
		writeErr(w, http.StatusBadRequest, "Invalid cut_flexibility: "+cutFlex)
		return
	}

	var dueDay any
	if p := mapOptInt64(body, "due_day"); p != nil {
		if *p < 1 || *p > 31 {
			writeErr(w, http.StatusBadRequest, "due_day must be between 1 and 31")
			return
		}
		dueDay = int(*p)
	}
	var srcBillID any
	if p := mapOptInt64(body, "source_recurring_bill_id"); p != nil {
		srcBillID = *p
	}
	var categoryID any
	if p := mapOptInt64(body, "category_id"); p != nil {
		categoryID = *p
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existsID int64
	if err := tx.QueryRow(ctx, "SELECT id FROM fin.alternate_budgets WHERE id = $1", altID).Scan(&existsID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "Alternate budget not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	item, err := budgetQueryMap(ctx, tx, `
		INSERT INTO fin.alternate_budget_items (
			alternate_budget_id, source_recurring_bill_id, name, item_kind,
			cadence, amount_type, schedule_mode, schedule_weekdays, schedule_nth,
			per_occurrence_amount, match_pattern, match_min_amount, match_max_amount,
			match_day_tolerance, scale_five_weekends, funding_account_id,
			cut_flexibility, expected_amount, account_label,
			category_id, due_day, is_enabled, sort_order, notes
		)
		VALUES (
			$1, $2, $3, $4,
			$5, $6, $7, $8, $9,
			$10, $11, $12, $13,
			$14, $15, $16,
			$17, $18, $19,
			$20, $21, $22, $23, $24
		)
		RETURNING *
	`,
		altID,
		srcBillID,
		name,
		itemKind,
		cadence,
		amountType,
		scheduleMode,
		scheduleWeekdays,
		scheduleNth,
		perOccArg,
		mapString(body, "match_pattern", ""),
		matchMinArg,
		matchMaxArg,
		matchDayTol,
		scaleFiveWeekends,
		fundingAcctArg,
		cutFlex,
		round2(mapFloat(body, "expected_amount", 0)),
		mapString(body, "account_label", ""),
		categoryID,
		dueDay,
		mapBool(body, "is_enabled", true),
		mapInt(body, "sort_order", 100),
		mapString(body, "notes", ""),
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if _, err := tx.Exec(ctx, "UPDATE fin.alternate_budgets SET updated_at = NOW() WHERE id = $1", altID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"item": item})
}

func (d *Domain) handleUpdateAlternateBudgetItem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	itemID, err := pathInt64(r, "item_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid item_id")
		return
	}
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	allowedCols := []string{
		"name",
		"item_kind",
		"cadence",
		"amount_type",
		"schedule_mode",
		"schedule_weekdays",
		"schedule_nth",
		"per_occurrence_amount",
		"match_pattern",
		"match_min_amount",
		"match_max_amount",
		"match_day_tolerance",
		"scale_five_weekends",
		"funding_account_id",
		"cut_flexibility",
		"expected_amount",
		"account_label",
		"category_id",
		"due_day",
		"is_enabled",
		"sort_order",
		"notes",
	}

	clauses := make([]string, 0, len(allowedCols))
	args := make([]any, 0, len(allowedCols)+1)
	argIdx := 1

	for _, col := range allowedCols {
		raw, ok := body[col]
		if !ok {
			continue
		}
		var val any
		switch col {
		case "item_kind":
			s, okKind := normalizeBudgetItemKind(toString(raw))
			if !okKind {
				writeErr(w, http.StatusBadRequest, "Invalid item_kind: "+s)
				return
			}
			val = s
		case "cadence":
			s := strings.ToLower(strings.TrimSpace(toString(raw)))
			if !validCadences[s] {
				writeErr(w, http.StatusBadRequest, "Invalid cadence: "+s)
				return
			}
			val = s
		case "amount_type":
			s := strings.ToLower(strings.TrimSpace(toString(raw)))
			if !validAmountTypes[s] {
				writeErr(w, http.StatusBadRequest, "Invalid amount_type: "+s)
				return
			}
			val = s
		case "schedule_mode":
			s := strings.ToLower(strings.TrimSpace(toString(raw)))
			if !validScheduleModes[s] {
				writeErr(w, http.StatusBadRequest, "Invalid schedule_mode: "+s)
				return
			}
			val = s
		case "schedule_weekdays":
			val = weekdaysToInt16(parseWeekdaysFromAny(raw))
		case "schedule_nth":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				n := int(toInt64(raw))
				if n != -1 && (n < 1 || n > 5) {
					writeErr(w, http.StatusBadRequest, "schedule_nth must be 1-5 or -1")
					return
				}
				val = int16(n)
			}
		case "per_occurrence_amount", "match_min_amount", "match_max_amount":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				val = round2(math.Max(0, toFloat(raw)))
			}
		case "match_day_tolerance":
			tol := int(toInt64(raw))
			if tol < 0 || tol > 14 {
				tol = 3
			}
			val = tol
		case "scale_five_weekends":
			val = toBool(raw)
		case "funding_account_id":
			if p := mapOptInt64(body, "funding_account_id"); p != nil {
				val = *p
			} else {
				val = nil
			}
		case "cut_flexibility":
			s := strings.TrimSpace(toString(raw))
			if !validCutFlexibilities[s] {
				writeErr(w, http.StatusBadRequest, "Invalid cut_flexibility: "+s)
				return
			}
			val = s
		case "name":
			s := strings.TrimSpace(toString(raw))
			if s == "" || len(s) > 140 {
				writeErr(w, http.StatusBadRequest, "name must be 1-140 chars")
				return
			}
			val = s
		case "account_label", "match_pattern", "notes":
			if raw == nil {
				val = ""
			} else {
				val = strings.TrimSpace(toString(raw))
			}
		case "expected_amount":
			val = round2(toFloat(raw))
		case "category_id":
			if p := mapOptInt64(body, "category_id"); p != nil {
				val = *p
			} else {
				val = nil
			}
		case "due_day":
			if raw == nil || strings.TrimSpace(toString(raw)) == "" {
				val = nil
			} else {
				dd := int(toInt64(raw))
				if dd < 1 || dd > 31 {
					writeErr(w, http.StatusBadRequest, "due_day must be between 1 and 31")
					return
				}
				val = dd
			}
		case "is_enabled":
			val = toBool(raw)
		case "sort_order":
			val = int(toInt64(raw))
		}
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, argIdx))
		args = append(args, val)
		argIdx++
	}

	if len(clauses) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	args = append(args, itemID)

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	sql := fmt.Sprintf("UPDATE fin.alternate_budget_items SET %s WHERE id = $%d RETURNING *", strings.Join(clauses, ", "), argIdx)
	item, err := budgetQueryMap(ctx, tx, sql, args...)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Alternate budget item not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if _, err := tx.Exec(ctx,
		"UPDATE fin.alternate_budgets SET updated_at = NOW() WHERE id = $1",
		toInt64(item["alternate_budget_id"]),
	); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": item})
}

func (d *Domain) handleDeleteAlternateBudgetItem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	itemID, err := pathInt64(r, "item_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid item_id")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var altID int64
	err = tx.QueryRow(ctx,
		"DELETE FROM fin.alternate_budget_items WHERE id = $1 RETURNING alternate_budget_id",
		itemID,
	).Scan(&altID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Alternate budget item not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if _, err := tx.Exec(ctx, "UPDATE fin.alternate_budgets SET updated_at = NOW() WHERE id = $1", altID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Domain) handlePromoteAlternateBudget(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	altID, err := pathInt64(r, "alt_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid alt_id")
		return
	}

	tx, err := d.db.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	alt, err := budgetQueryMap(ctx, tx, "SELECT * FROM fin.alternate_budgets WHERE id = $1", altID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Alternate budget not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	altItems, err := budgetQueryMaps(ctx, tx, `
		SELECT * FROM fin.alternate_budget_items
		WHERE alternate_budget_id = $1
		ORDER BY sort_order ASC, id ASC
	`, altID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// 1. Archive a backup snapshot of the current Main Budget
	mainIncome, mainBonuses, _, err := resolveIncomeBaseline(ctx, tx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	backupName := fmt.Sprintf("Main Backup (%s)", budgetTodayUTC().Format("2006-01-02"))
	backupDesc := fmt.Sprintf("Auto-backup created before promoting '%s'", toString(alt["name"]))

	var backupID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO fin.alternate_budgets (
			name, description, monthly_net_income, annual_bonuses, is_archived
		)
		VALUES ($1, $2, $3, $4, TRUE)
		RETURNING id
	`, backupName, backupDesc, mainIncome, mainBonuses).Scan(&backupID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	currentMainBills, err := budgetQueryMaps(ctx, tx, `
		SELECT * FROM fin.recurring_bills
		WHERE is_active = TRUE
		ORDER BY sort_order ASC, id ASC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, rb := range currentMainBills {
		ik := toString(rb["item_kind"])
		if ik == "" {
			ik = "bill"
		}
		cf := toString(rb["cut_flexibility"])
		if cf == "" {
			cf = "essential"
		}
		so := int(toInt64(rb["sort_order"]))
		if rb["sort_order"] == nil {
			so = 100
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO fin.alternate_budget_items (
				alternate_budget_id, source_recurring_bill_id, name, item_kind,
				cadence, cut_flexibility, expected_amount, account_label,
				category_id, due_day, is_enabled, sort_order, notes
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, TRUE, $11, $12)
		`,
			backupID,
			toInt64(rb["id"]),
			toString(rb["name"]),
			ik,
			toString(rb["cadence"]),
			cf,
			round2(toFloat(rb["expected_amount"])),
			toString(rb["account_label"]),
			rb["category_id"],
			rb["due_day"],
			so,
			toString(rb["notes"]),
		); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	// 2. Sync fin.recurring_bills with this alternate's enabled items
	keptBillIDs := make([]int64, 0, len(altItems))
	for _, item := range altItems {
		if !toBool(item["is_enabled"]) {
			continue
		}
		so := int(toInt64(item["sort_order"]))
		if item["sort_order"] == nil {
			so = 100
		}

		var matchedID int64
		hasMatch := false

		if item["source_recurring_bill_id"] != nil {
			srcBillID := toInt64(item["source_recurring_bill_id"])
			updErr := tx.QueryRow(ctx, `
				UPDATE fin.recurring_bills
				SET name = $1,
					item_kind = $2,
					cadence = $3,
					cut_flexibility = $4,
					expected_amount = $5,
					account_label = $6,
					category_id = $7,
					due_day = $8,
					sort_order = $9,
					notes = $10,
					is_active = TRUE,
					price_review_status = 'ok',
					previous_expected_amount = NULL,
					updated_at = NOW()
				WHERE id = $11
				RETURNING id
			`,
				toString(item["name"]),
				toString(item["item_kind"]),
				toString(item["cadence"]),
				toString(item["cut_flexibility"]),
				round2(toFloat(item["expected_amount"])),
				toString(item["account_label"]),
				item["category_id"],
				item["due_day"],
				so,
				toString(item["notes"]),
				srcBillID,
			).Scan(&matchedID)
			if updErr == nil {
				hasMatch = true
			} else if !errors.Is(updErr, pgx.ErrNoRows) {
				writeErr(w, http.StatusInternalServerError, updErr.Error())
				return
			}
		}

		if !hasMatch {
			if err := tx.QueryRow(ctx, `
				INSERT INTO fin.recurring_bills (
					name, item_kind, cadence, cut_flexibility, expected_amount,
					account_label, category_id, due_day, sort_order, notes, is_active
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, TRUE)
				RETURNING id
			`,
				toString(item["name"]),
				toString(item["item_kind"]),
				toString(item["cadence"]),
				toString(item["cut_flexibility"]),
				round2(toFloat(item["expected_amount"])),
				toString(item["account_label"]),
				item["category_id"],
				item["due_day"],
				so,
				toString(item["notes"]),
			).Scan(&matchedID); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}

			if _, err := tx.Exec(ctx, `
				UPDATE fin.alternate_budget_items
				SET source_recurring_bill_id = $1
				WHERE id = $2
			`, matchedID, toInt64(item["id"])); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		}

		keptBillIDs = append(keptBillIDs, matchedID)
	}

	// Deactivate active recurring bills omitted from this alternate
	if len(keptBillIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE fin.recurring_bills
			SET is_active = FALSE, updated_at = NOW()
			WHERE is_active = TRUE AND id <> ALL($1)
		`, keptBillIDs); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else {
		if _, err := tx.Exec(ctx,
			"UPDATE fin.recurring_bills SET is_active = FALSE, updated_at = NOW() WHERE is_active = TRUE",
		); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	// 3. Mark promoted_at on this alternate
	promoted, err := budgetQueryMap(ctx, tx, `
		UPDATE fin.alternate_budgets
		SET promoted_at = NOW(), updated_at = NOW()
		WHERE id = $1
		RETURNING *
	`, altID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"promoted_alternate": promoted,
		"backup_id":          backupID,
		"backup_name":        backupName,
		"active_bills_count": len(keptBillIDs),
	})
}

// ---------------------------------------------------------------------------
// 5. AI Insights & Monthly Budget Review (/api/ai/*)
// ---------------------------------------------------------------------------

func (d *Domain) handleListAIInsights(w http.ResponseWriter, r *http.Request) {
	includeDismissed := queryBool(r, "include_dismissed")
	where := "is_dismissed = FALSE"
	if includeDismissed {
		where = "1=1"
	}
	sql := fmt.Sprintf("SELECT * FROM ops.ai_insights WHERE %s ORDER BY is_read ASC, created_at DESC LIMIT 50", where)
	rows, err := queryRowsMaps(r.Context(), d.db, sql)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":    rows,
		"insights": rows,
	})
}

func (d *Domain) handleUpdateAIInsight(w http.ResponseWriter, r *http.Request) {
	insightID, err := pathInt64(r, "insight_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid insight_id")
		return
	}
	body, err := decodeJSONMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	clauses := make([]string, 0, 2)
	args := make([]any, 0, 3)
	argIdx := 1

	for _, col := range []string{"is_read", "is_dismissed"} {
		raw, ok := body[col]
		if !ok || raw == nil {
			continue
		}
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, argIdx))
		args = append(args, toBool(raw))
		argIdx++
	}

	if len(clauses) == 0 {
		writeErr(w, http.StatusBadRequest, "No fields to update")
		return
	}
	args = append(args, insightID)

	sql := fmt.Sprintf("UPDATE ops.ai_insights SET %s WHERE id = $%d RETURNING *", strings.Join(clauses, ", "), argIdx)
	row, err := queryRowMap(r.Context(), d.db, sql, args...)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Insight not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"insight": row})
}

func (d *Domain) handleDismissAIInsight(w http.ResponseWriter, r *http.Request) {
	insightID, err := pathInt64(r, "insight_id")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid insight_id")
		return
	}
	row, err := queryRowMap(r.Context(), d.db,
		"UPDATE ops.ai_insights SET is_dismissed = TRUE WHERE id = $1 RETURNING *",
		insightID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Insight not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "insight": row})
}
