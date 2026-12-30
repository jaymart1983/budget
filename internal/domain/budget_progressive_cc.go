package domain

import (
	"math"
	"sort"
	"strings"
)

// ProgressiveLineInput captures inputs for progressive and variable bucket budget lines.
type ProgressiveLineInput struct {
	ExpectedAmount             float64
	LinkedPaidTotal            float64
	ManualPaidAmount           float64
	EstimatedRemainingOverride *float64
}

// ProgressiveLineMetrics holds computed paid, remaining, and effective budget totals for a month.
type ProgressiveLineMetrics struct {
	LinkedPaidTotal      float64 `json:"linked_paid_total"`
	ManualPaidAmount     float64 `json:"manual_paid_amount"`
	TotalPaid            float64 `json:"total_paid"`
	Remaining            float64 `json:"remaining"`
	Overage              float64 `json:"overage"`
	EffectiveBudget      float64 `json:"effective_budget"`
	PctUsed              float64 `json:"pct_used"`
	HasRemainingOverride bool    `json:"has_remaining_override"`
}

// ComputeProgressiveLineMetrics computes paid, remaining, overage, and effective monthly budget
// for progressive items and spending buckets, honoring per-month estimated_remaining_override.
func ComputeProgressiveLineMetrics(in ProgressiveLineInput) ProgressiveLineMetrics {
	expected := round2(math.Max(0, in.ExpectedAmount))
	linkedPaid := round2(math.Max(0, in.LinkedPaidTotal))
	manualPaid := round2(math.Max(0, in.ManualPaidAmount))
	totalPaid := round2(linkedPaid + manualPaid)

	var remaining, effectiveBudget, overage float64
	hasOverride := in.EstimatedRemainingOverride != nil
	if hasOverride {
		remaining = round2(math.Max(0, *in.EstimatedRemainingOverride))
		effectiveBudget = round2(totalPaid + remaining)
		overage = round2(math.Max(0, effectiveBudget-expected))
	} else {
		remaining = round2(math.Max(0, expected-totalPaid))
		overage = round2(math.Max(0, totalPaid-expected))
		effectiveBudget = round2(math.Max(expected, totalPaid))
	}

	pctUsed := 0.0
	denom := expected
	if hasOverride && effectiveBudget > 0 {
		denom = effectiveBudget
	}
	if denom > 0 {
		pctUsed = round2((totalPaid / denom) * 100.0)
	}

	return ProgressiveLineMetrics{
		LinkedPaidTotal:      linkedPaid,
		ManualPaidAmount:     manualPaid,
		TotalPaid:            totalPaid,
		Remaining:            remaining,
		Overage:              overage,
		EffectiveBudget:      effectiveBudget,
		PctUsed:              pctUsed,
		HasRemainingOverride: hasOverride,
	}
}

// AccountBreakdownItem represents one budget item inside a funding-account group.
type AccountBreakdownItem struct {
	ID                   int64   `json:"id"`
	Name                 string  `json:"name"`
	ItemKind             string  `json:"item_kind"`
	Budgeted             float64 `json:"budgeted"`
	Paid                 float64 `json:"paid"`
	Remaining            float64 `json:"remaining"`
	IsPaid               bool    `json:"is_paid"`
	HasRemainingOverride bool    `json:"has_remaining_override"`
}

// AccountBreakdownGroup aggregates a month's budget items funded by one financial account.
type AccountBreakdownGroup struct {
	AccountID      int64                  `json:"account_id"`
	AccountCode    string                 `json:"account_code"`
	AccountName    string                 `json:"account_name"`
	AccountType    string                 `json:"account_type"`
	IsCreditCard   bool                   `json:"is_credit_card"`
	IsChecking     bool                   `json:"is_checking"`
	BudgetedTotal  float64                `json:"budgeted_total"`
	PaidTotal      float64                `json:"paid_total"`
	RemainingTotal float64                `json:"remaining_total"`
	ItemCount      int                    `json:"item_count"`
	Items          []AccountBreakdownItem `json:"items"`
}

// AccountBreakdownLineInput captures normalized per-line funding and amounts for grouping.
type AccountBreakdownLineInput struct {
	ID                   int64
	Name                 string
	ItemKind             string
	FundingAccountID     int64
	AccountCode          string
	AccountName          string
	AccountType          string
	Budgeted             float64
	Paid                 float64
	Remaining            float64
	IsPaid               bool
	HasRemainingOverride bool
}

// BuildAccountBreakdown groups monthly budget items by funding account (Checking first, Credit Cards next, Other last)
// and returns the grouped summary plus total CC-funded budgeted amount.
func BuildAccountBreakdown(lines []AccountBreakdownLineInput) ([]AccountBreakdownGroup, float64) {
	type groupKey struct {
		id   int64
		name string
	}
	byKey := make(map[groupKey]*AccountBreakdownGroup)
	keys := make([]groupKey, 0)

	ccBudgetTotal := 0.0
	for _, ln := range lines {
		aid := ln.FundingAccountID
		name := strings.TrimSpace(ln.AccountName)
		if name == "" {
			name = "Primary Checking"
		}
		code := strings.TrimSpace(ln.AccountCode)
		atype := strings.ToLower(strings.TrimSpace(ln.AccountType))
		if atype == "" {
			atype = "checking"
		}
		isCC := atype == "credit_card"
		isChecking := atype == "checking" || atype == "savings" || atype == "cash"

		k := groupKey{id: aid, name: strings.ToLower(name)}
		if aid > 0 {
			k = groupKey{id: aid}
		}
		grp, ok := byKey[k]
		if !ok {
			grp = &AccountBreakdownGroup{
				AccountID:    aid,
				AccountCode:  code,
				AccountName:  name,
				AccountType:  atype,
				IsCreditCard: isCC,
				IsChecking:   isChecking,
				Items:        []AccountBreakdownItem{},
			}
			byKey[k] = grp
			keys = append(keys, k)
		}

		b := round2(math.Max(0, ln.Budgeted))
		p := round2(math.Max(0, ln.Paid))
		r := round2(math.Max(0, ln.Remaining))
		grp.BudgetedTotal = round2(grp.BudgetedTotal + b)
		grp.PaidTotal = round2(grp.PaidTotal + p)
		grp.RemainingTotal = round2(grp.RemainingTotal + r)
		grp.ItemCount++
		grp.Items = append(grp.Items, AccountBreakdownItem{
			ID:                   ln.ID,
			Name:                 ln.Name,
			ItemKind:             ln.ItemKind,
			Budgeted:             b,
			Paid:                 p,
			Remaining:            r,
			IsPaid:               ln.IsPaid,
			HasRemainingOverride: ln.HasRemainingOverride,
		})

		if isCC {
			ccBudgetTotal = round2(ccBudgetTotal + b)
		}
	}

	out := make([]AccountBreakdownGroup, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		rank := func(g AccountBreakdownGroup) int {
			if g.IsChecking {
				return 0
			}
			if g.IsCreditCard {
				return 1
			}
			return 2
		}
		ri, rj := rank(out[i]), rank(out[j])
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(out[i].AccountName) < strings.ToLower(out[j].AccountName)
	})
	return out, round2(ccBudgetTotal)
}

// SmartCCPlan holds the Smart Estimated Credit Card Payment & Surplus Split for Debt Snowball.
type SmartCCPlan struct {
	Visible            bool    `json:"visible"`
	TotalCCBalance     float64 `json:"total_cc_balance"`
	CCBudgetTotal      float64 `json:"cc_budget_total"`
	RawSurplus         float64 `json:"raw_surplus"`
	MaxCCCapacity      float64 `json:"max_cc_capacity"`
	CanPayInFull       bool    `json:"can_pay_in_full"`
	CCSurplusSplitPct  float64 `json:"cc_surplus_split_pct"`
	SurplusToCC        float64 `json:"surplus_to_cc"`
	EstCCPayment       float64 `json:"est_cc_payment"`
	NetSurplus         float64 `json:"net_surplus"`
	SnowballSurplus    float64 `json:"snowball_surplus"`
	RemainingCCBalance float64 `json:"remaining_cc_balance"`
}

// ComputeSmartCCPaymentAndSurplus calculates the exact Estimated Credit Card Payment and Net Surplus
// available for Debt Snowball across all 3 scenarios:
//  1. totalCCBalance <= 0: hidden (visible=false), est_cc_payment=0, net_surplus=rawSurplus.
//  2. max(0, rawSurplus) + ccBudgetTotal >= totalCCBalance: pays CC in full; remaining surplus goes to Snowball.
//  3. max(0, rawSurplus) + ccBudgetTotal < totalCCBalance: splits max(0, rawSurplus) via ccSurplusSplitPct (0..100).
func ComputeSmartCCPaymentAndSurplus(totalCCBalance, ccBudgetTotal, rawSurplus, ccSurplusSplitPct float64) SmartCCPlan {
	ccBal := round2(math.Max(0, totalCCBalance))
	ccBudget := round2(math.Max(0, ccBudgetTotal))
	raw := round2(rawSurplus)
	posRaw := round2(math.Max(0, raw))

	splitPct := ccSurplusSplitPct
	if splitPct < 0 {
		splitPct = 0
	}
	if splitPct > 100 {
		splitPct = 100
	}
	splitPct = round2(splitPct)

	if ccBal <= 0 {
		return SmartCCPlan{
			Visible:            false,
			TotalCCBalance:     0,
			CCBudgetTotal:      ccBudget,
			RawSurplus:         raw,
			MaxCCCapacity:      round2(posRaw + ccBudget),
			CanPayInFull:       true,
			CCSurplusSplitPct:  splitPct,
			SurplusToCC:        0,
			EstCCPayment:       0,
			NetSurplus:         raw,
			SnowballSurplus:    posRaw,
			RemainingCCBalance: 0,
		}
	}

	maxCap := round2(posRaw + ccBudget)
	if maxCap >= ccBal {
		surplusToCC := round2(math.Max(0, ccBal-ccBudget))
		netSurplus := round2(raw - surplusToCC)
		return SmartCCPlan{
			Visible:            true,
			TotalCCBalance:     ccBal,
			CCBudgetTotal:      ccBudget,
			RawSurplus:         raw,
			MaxCCCapacity:      maxCap,
			CanPayInFull:       true,
			CCSurplusSplitPct:  splitPct,
			SurplusToCC:        surplusToCC,
			EstCCPayment:       ccBal,
			NetSurplus:         netSurplus,
			SnowballSurplus:    round2(math.Max(0, netSurplus)),
			RemainingCCBalance: 0,
		}
	}

	// Capacity < total CC balance: split positive raw surplus via splitPct
	surplusToCC := round2(posRaw * (splitPct / 100.0))
	estCCPayment := round2(math.Min(ccBal, ccBudget+surplusToCC))
	netSurplus := round2(posRaw - surplusToCC)
	if raw < 0 {
		netSurplus = raw
	}
	return SmartCCPlan{
		Visible:            true,
		TotalCCBalance:     ccBal,
		CCBudgetTotal:      ccBudget,
		RawSurplus:         raw,
		MaxCCCapacity:      maxCap,
		CanPayInFull:       false,
		CCSurplusSplitPct:  splitPct,
		SurplusToCC:        surplusToCC,
		EstCCPayment:       estCCPayment,
		NetSurplus:         netSurplus,
		SnowballSurplus:    round2(math.Max(0, netSurplus)),
		RemainingCCBalance: round2(math.Max(0, ccBal-estCCPayment)),
	}
}
