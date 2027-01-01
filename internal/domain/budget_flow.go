package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ---------------------------------------------------------------------------
// Interactive Node-RED Wire-Style Budget Flow & Rules Engine
// ---------------------------------------------------------------------------

// FlowNode represents a single draggable node on the Budget Flow & Rules canvas.
type FlowNode struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"` // "input" | "formula" | "condition" | "rule" | "split" | "reserve" | "output"
	Title    string         `json:"title"`
	Subtitle string         `json:"subtitle"`
	X        float64        `json:"x"`
	Y        float64        `json:"y"`
	Enabled  bool           `json:"enabled"`
	Config   map[string]any `json:"config"`
}

// FlowEdge represents a directed bezier wire connecting two nodes.
type FlowEdge struct {
	ID     string `json:"id"`
	From   string `json:"from"`
	To     string `json:"to"`
	Label  string `json:"label"`
	Branch string `json:"branch,omitempty"` // "" | "then" | "else" | "overflow"
}

// BudgetFlowGraph is the full persisted node-and-wire graph.
type BudgetFlowGraph struct {
	Version int        `json:"version"`
	Nodes   []FlowNode `json:"nodes"`
	Edges   []FlowEdge `json:"edges"`
}

// BudgetFlowRules holds the compiled live rule parameters extracted from a BudgetFlowGraph
// and directly consumed by Budget Home, Settlement auto-clear, and Ledger auto-matching.
type BudgetFlowRules struct {
	CheckingCushion          float64 `json:"checking_cushion"`
	CCConditionEnabled       bool    `json:"cc_condition_enabled"`
	CCConditionOp            string  `json:"cc_condition_op"` // ">" | ">=" | "<" | "=="
	CCConditionThreshold     float64 `json:"cc_condition_threshold"`
	CCSurplusSplitPct        float64 `json:"cc_surplus_split_pct"`
	CCCapAtBalance           bool    `json:"cc_cap_at_balance"`
	CCMaxPaymentCap          float64 `json:"cc_max_payment_cap"` // 0 = no extra dollar cap beyond CC balance
	SettlementDebitThreshold float64 `json:"settlement_debit_threshold"`
	SettlementAccountID      *int64  `json:"settlement_account_id,omitempty"`
	ScaleFiveWeeksEnabled    bool    `json:"scale_five_weeks_enabled"`
	ScaleFiveWeekendsEnabled bool    `json:"scale_five_weekends_enabled"`
	AutoMatchDayTolerance    int     `json:"auto_match_day_tolerance"`
}

// FlowLiveInputs are the real (or simulated What-If) dollar inputs feeding the Flow Engine.
type FlowLiveInputs struct {
	CheckingBalance        float64 `json:"checking_balance"`
	ExpectedFirstPaychecks float64 `json:"expected_first_paychecks"`
	RemainingThisMonth     float64 `json:"remaining_this_month"`
	NextMonthBudgetTotal   float64 `json:"next_month_budget_total"`
	CreditCardBalance      float64 `json:"credit_card_balance"`
	CCBudgetTotal          float64 `json:"cc_budget_total"`
}

// FlowNodeRuntime holds the live computed dollar value & status for a single node.
type FlowNodeRuntime struct {
	Value   float64 `json:"value"`
	Display string  `json:"display"`
	Active  bool    `json:"active"`
	Note    string  `json:"note,omitempty"`
}

// FlowEdgeRuntime holds the live flowing dollar amount and active state of a wire edge.
type FlowEdgeRuntime struct {
	Amount  float64 `json:"amount"`
	Display string  `json:"display"`
	Active  bool    `json:"active"`
}

// CustomDestinationAllocation represents a user-added Split / Reserve / Destination output.
type CustomDestinationAllocation struct {
	NodeID string  `json:"node_id"`
	Title  string  `json:"title"`
	Amount float64 `json:"amount"`
	Kind   string  `json:"kind"`
}

// FlowEvaluationResult contains all live evaluated node/wire values and resulting outputs.
type FlowEvaluationResult struct {
	RawSurplus               float64                       `json:"raw_surplus"`
	CheckingCushion          float64                       `json:"checking_cushion"`
	DistributableSurplus     float64                       `json:"distributable_surplus"`
	CCConditionMatched       bool                          `json:"cc_condition_matched"`
	SurplusToCC              float64                       `json:"surplus_to_cc"`
	EstCCPayment             float64                       `json:"est_cc_payment"`
	SnowballSurplus          float64                       `json:"snowball_surplus"`
	CustomOutputs            []CustomDestinationAllocation `json:"custom_outputs"`
	SettlementDebitThreshold float64                       `json:"settlement_debit_threshold"`
	AutoMatchDayTolerance    int                           `json:"auto_match_day_tolerance"`
	NodeValues               map[string]FlowNodeRuntime    `json:"node_values"`
	EdgeValues               map[string]FlowEdgeRuntime    `json:"edge_values"`
}

// DefaultBudgetFlowRules returns the canonical household cashflow defaults.
func DefaultBudgetFlowRules() BudgetFlowRules {
	return BudgetFlowRules{
		CheckingCushion:          0,
		CCConditionEnabled:       true,
		CCConditionOp:            ">",
		CCConditionThreshold:     0,
		CCSurplusSplitPct:        100,
		CCCapAtBalance:           true,
		CCMaxPaymentCap:          0,
		SettlementDebitThreshold: 1000,
		ScaleFiveWeeksEnabled:    true,
		ScaleFiveWeekendsEnabled: true,
		AutoMatchDayTolerance:    3,
	}
}

// DefaultBudgetFlowGraph returns the pre-populated Node-RED wire-style household cashflow graph.
func DefaultBudgetFlowGraph() BudgetFlowGraph {
	return BudgetFlowGraph{
		Version: 1,
		Nodes: []FlowNode{
			// Column 1: Live Inputs
			{
				ID: "in_checking", Kind: "input", Title: "Primary Checking Balance",
				Subtitle: "Live checking cash", X: 28, Y: 28, Enabled: true,
				Config: map[string]any{"input_key": "checking_balance"},
			},
			{
				ID: "in_paychecks", Kind: "input", Title: "1st-of-Month Paychecks",
				Subtitle: "Expected 1st income", X: 28, Y: 132, Enabled: true,
				Config: map[string]any{"input_key": "expected_first_paychecks"},
			},
			{
				ID: "in_remaining", Kind: "input", Title: "Remaining This Month",
				Subtitle: "Unpaid fixed + variable left", X: 28, Y: 236, Enabled: true,
				Config: map[string]any{"input_key": "remaining_this_month"},
			},
			{
				ID: "in_next_month", Kind: "input", Title: "Next Month Budget",
				Subtitle: "1-month-ahead reserve", X: 28, Y: 340, Enabled: true,
				Config: map[string]any{"input_key": "next_month_budget_total"},
			},
			{
				ID: "in_cc_balance", Kind: "input", Title: "Credit Card Balance",
				Subtitle: "Active CC debt total", X: 28, Y: 454, Enabled: true,
				Config: map[string]any{"input_key": "credit_card_balance"},
			},
			{
				ID: "in_cc_budget", Kind: "input", Title: "CC-Funded Budget Items",
				Subtitle: "Budget lines paid via CC", X: 28, Y: 558, Enabled: true,
				Config: map[string]any{"input_key": "cc_budget_total"},
			},

			// Column 2: Formula & IF/THEN Engine
			{
				ID: "fn_raw_surplus", Kind: "formula", Title: "Compute Raw Surplus",
				Subtitle: "Checking − Rem + 1st Pay − Next Mo", X: 348, Y: 148, Enabled: true,
				Config: map[string]any{
					"checking_cushion": 0.0,
				},
			},
			{
				ID: "cond_cc_check", Kind: "condition", Title: "IF Credit Card Balance > $0",
				Subtitle: "Split 100% + CC Budget, Cap at Balance", X: 656, Y: 248, Enabled: true,
				Config: map[string]any{
					"operator":       ">",
					"threshold":      0.0,
					"split_pct":      100.0,
					"cap_at_balance": true,
					"max_cap":        0.0,
				},
			},

			// Operational Automation Rules (Row below main cashflow trunk)
			{
				ID: "rule_settlement", Kind: "rule", Title: "Settlement Persistence Trigger",
				Subtitle: "HOLD prior-month card until Checking debit >= $1,000", X: 348, Y: 454, Enabled: true,
				Config: map[string]any{
					"debit_threshold": 1000.0,
					"account_id":      nil,
				},
			},
			{
				ID: "rule_scaling", Kind: "rule", Title: "5-Week / 5-Weekend Scaling",
				Subtitle: "Auto-scale 5-weekday & opt-in 5/4× weekend months", X: 656, Y: 454, Enabled: true,
				Config: map[string]any{
					"scale_five_weeks":    true,
					"scale_five_weekends": true,
				},
			},
			{
				ID: "rule_automatch", Kind: "rule", Title: "Auto-Match Tolerance",
				Subtitle: "Match term + min/max $ within ±3 days", X: 656, Y: 564, Enabled: true,
				Config: map[string]any{
					"day_tolerance": 3,
				},
			},

			// Column 3: Live Outputs
			{
				ID: "out_cushion", Kind: "output", Title: "Checking Cushion / Reserve",
				Subtitle: "Held back in Checking", X: 980, Y: 96, Enabled: true,
				Config: map[string]any{"output_key": "checking_cushion"},
			},
			{
				ID: "out_cc_payment", Kind: "output", Title: "Estimated Credit Card Payment",
				Subtitle: "THEN branch → CC payment", X: 980, Y: 236, Enabled: true,
				Config: map[string]any{"output_key": "est_cc_payment"},
			},
			{
				ID: "out_snowball", Kind: "output", Title: "Debt Snowball / Surplus",
				Subtitle: "ELSE / overflow → Snowball", X: 980, Y: 376, Enabled: true,
				Config: map[string]any{"output_key": "snowball_surplus"},
			},
		},
		Edges: []FlowEdge{
			{ID: "e_chk_raw", From: "in_checking", To: "fn_raw_surplus", Label: "+ Checking"},
			{ID: "e_pay_raw", From: "in_paychecks", To: "fn_raw_surplus", Label: "+ 1st Pay"},
			{ID: "e_rem_raw", From: "in_remaining", To: "fn_raw_surplus", Label: "− Remaining"},
			{ID: "e_nxt_raw", From: "in_next_month", To: "fn_raw_surplus", Label: "− Next Mo"},

			{ID: "e_raw_cushion", From: "fn_raw_surplus", To: "out_cushion", Label: "Reserve", Branch: "reserve"},
			{ID: "e_raw_cc", From: "fn_raw_surplus", To: "cond_cc_check", Label: "Distributable"},
			{ID: "e_ccbal_cond", From: "in_cc_balance", To: "cond_cc_check", Label: "CC Bal"},
			{ID: "e_ccbud_cond", From: "in_cc_budget", To: "cond_cc_check", Label: "+ CC Budget"},

			{ID: "e_cond_ccpay", From: "cond_cc_check", To: "out_cc_payment", Label: "THEN → CC", Branch: "then"},
			{ID: "e_cond_snow", From: "cond_cc_check", To: "out_snowball", Label: "ELSE / Overflow", Branch: "else"},

			{ID: "e_chk_settle", From: "in_checking", To: "rule_settlement", Label: "Debits"},
		},
	}
}

func compareFloatOp(lhs float64, op string, rhs float64) bool {
	switch strings.TrimSpace(op) {
	case ">=":
		return lhs >= rhs
	case "<":
		return lhs < rhs
	case "<=":
		return lhs <= rhs
	case "==":
		return math.Abs(lhs-rhs) < 0.005
	default:
		return lhs > rhs
	}
}

// ExtractRulesFromGraph compiles the editable nodes of a BudgetFlowGraph into live BudgetFlowRules.
func ExtractRulesFromGraph(graph BudgetFlowGraph) BudgetFlowRules {
	rules := DefaultBudgetFlowRules()
	for _, n := range graph.Nodes {
		cfg := n.Config
		if cfg == nil {
			cfg = map[string]any{}
		}
		switch n.ID {
		case "fn_raw_surplus":
			if v := toFloat(cfg["checking_cushion"]); v >= 0 {
				rules.CheckingCushion = round2(v)
			}
		case "out_cushion":
			if v, ok := cfg["reserve_amount"]; ok && v != nil && toFloat(v) >= 0 {
				rules.CheckingCushion = round2(toFloat(v))
			}
		case "cond_cc_check":
			rules.CCConditionEnabled = n.Enabled
			if op := strings.TrimSpace(toString(cfg["operator"])); op != "" {
				rules.CCConditionOp = op
			}
			rules.CCConditionThreshold = round2(math.Max(0, toFloat(cfg["threshold"])))
			if v, ok := cfg["split_pct"]; ok && v != nil {
				pct := toFloat(v)
				if pct < 0 {
					pct = 0
				}
				if pct > 100 {
					pct = 100
				}
				rules.CCSurplusSplitPct = round2(pct)
			}
			if v, ok := cfg["cap_at_balance"]; ok && v != nil {
				rules.CCCapAtBalance = toBool(v)
			}
			if v, ok := cfg["max_cap"]; ok && v != nil && toFloat(v) > 0 {
				rules.CCMaxPaymentCap = round2(toFloat(v))
			}
		case "rule_settlement":
			if v := toFloat(cfg["debit_threshold"]); v >= 1 {
				rules.SettlementDebitThreshold = round2(v)
			}
			if v, ok := cfg["account_id"]; ok && v != nil {
				if id := toInt64(v); id > 0 {
					rules.SettlementAccountID = &id
				}
			}
		case "rule_scaling":
			if !n.Enabled {
				rules.ScaleFiveWeeksEnabled = false
				rules.ScaleFiveWeekendsEnabled = false
			} else {
				if v, ok := cfg["scale_five_weeks"]; ok && v != nil {
					rules.ScaleFiveWeeksEnabled = toBool(v)
				}
				if v, ok := cfg["scale_five_weekends"]; ok && v != nil {
					rules.ScaleFiveWeekendsEnabled = toBool(v)
				}
			}
		case "rule_automatch":
			if v, ok := cfg["day_tolerance"]; ok && v != nil {
				tol := int(toInt64(v))
				if tol < 0 {
					tol = 0
				}
				if tol > 14 {
					tol = 14
				}
				rules.AutoMatchDayTolerance = tol
			}
		}
	}
	return rules
}

func fmtFlowDollar(v float64) string {
	r := round2(v)
	if r < 0 {
		return fmt.Sprintf("-$%.2f", math.Abs(r))
	}
	return fmt.Sprintf("$%.2f", r)
}

// EvaluateBudgetFlow executes a BudgetFlowGraph deterministically against live or What-If inputs,
// returning live dollar values on every node and wire plus the resulting Budget Home outputs.
func EvaluateBudgetFlow(graph BudgetFlowGraph, inputs FlowLiveInputs) FlowEvaluationResult {
	rules := ExtractRulesFromGraph(graph)

	rawSurplus := round2(
		inputs.CheckingBalance - inputs.RemainingThisMonth + inputs.ExpectedFirstPaychecks - inputs.NextMonthBudgetTotal,
	)
	cushionApplied := 0.0
	if rules.CheckingCushion > 0 && rawSurplus > 0 {
		cushionApplied = round2(math.Min(rawSurplus, rules.CheckingCushion))
	}
	distributable := round2(rawSurplus - cushionApplied)

	// Evaluate CC IF/THEN branch
	ccCondMatched := rules.CCConditionEnabled &&
		inputs.CreditCardBalance > 0 &&
		compareFloatOp(inputs.CreditCardBalance, rules.CCConditionOp, rules.CCConditionThreshold)

	var surplusToCC, estCCPayment, remainingForSnowball float64
	if ccCondMatched {
		posDist := math.Max(0, distributable)
		desiredFromSurplus := round2(posDist * (rules.CCSurplusSplitPct / 100.0))
		rawCCPayment := round2(inputs.CCBudgetTotal + desiredFromSurplus)

		// Apply CC balance cap and optional dollar cap
		maxCap := rawCCPayment
		if rules.CCCapAtBalance {
			maxCap = math.Min(maxCap, inputs.CreditCardBalance)
		}
		if rules.CCMaxPaymentCap > 0 {
			maxCap = math.Min(maxCap, rules.CCMaxPaymentCap)
		}
		estCCPayment = round2(math.Max(0, maxCap))
		// Portion funded from surplus (after CC-funded budget items)
		surplusNeeded := round2(math.Max(0, estCCPayment-inputs.CCBudgetTotal))
		surplusToCC = round2(math.Min(posDist, surplusNeeded))
		remainingForSnowball = round2(distributable - surplusToCC)
	} else {
		surplusToCC = 0
		estCCPayment = 0
		remainingForSnowball = distributable
	}

	// Evaluate any user-added custom Reserve / Split / Condition / Destination nodes off remainingForSnowball
	customOutputs := make([]CustomDestinationAllocation, 0)
	nodeValues := make(map[string]FlowNodeRuntime, len(graph.Nodes))

	poolAfterCustom := remainingForSnowball
	for _, n := range graph.Nodes {
		// Skip core built-in nodes on this pass
		switch n.ID {
		case "in_checking", "in_paychecks", "in_remaining", "in_next_month", "in_cc_balance", "in_cc_budget",
			"fn_raw_surplus", "cond_cc_check", "rule_settlement", "rule_scaling", "rule_automatch",
			"out_cushion", "out_cc_payment", "out_snowball":
			continue
		}
		if !n.Enabled {
			nodeValues[n.ID] = FlowNodeRuntime{Value: 0, Display: "$0.00", Active: false, Note: "Disabled"}
			continue
		}
		cfg := n.Config
		if cfg == nil {
			cfg = map[string]any{}
		}
		avail := math.Max(0, poolAfterCustom)
		alloc := 0.0
		switch n.Kind {
		case "reserve":
			target := round2(math.Max(0, toFloat(cfg["amount"])))
			alloc = round2(math.Min(avail, target))
			poolAfterCustom = round2(poolAfterCustom - alloc)
			customOutputs = append(customOutputs, CustomDestinationAllocation{
				NodeID: n.ID, Title: n.Title, Amount: alloc, Kind: n.Kind,
			})
			nodeValues[n.ID] = FlowNodeRuntime{
				Value: alloc, Display: fmtFlowDollar(alloc), Active: alloc > 0,
				Note: fmt.Sprintf("Target %s", fmtFlowDollar(target)),
			}
		case "split":
			pct := math.Max(0, math.Min(100, toFloat(cfg["split_pct"])))
			alloc = round2(avail * (pct / 100.0))
			if capVal := toFloat(cfg["max_cap"]); capVal > 0 && alloc > capVal {
				alloc = round2(capVal)
			}
			poolAfterCustom = round2(poolAfterCustom - alloc)
			customOutputs = append(customOutputs, CustomDestinationAllocation{
				NodeID: n.ID, Title: n.Title, Amount: alloc, Kind: n.Kind,
			})
			nodeValues[n.ID] = FlowNodeRuntime{
				Value: alloc, Display: fmtFlowDollar(alloc), Active: alloc > 0,
				Note: fmt.Sprintf("%.0f%% split", pct),
			}
		case "condition":
			op := toString(cfg["operator"])
			if op == "" {
				op = ">"
			}
			thresh := toFloat(cfg["threshold"])
			matched := compareFloatOp(avail, op, thresh)
			if matched {
				pct := toFloat(cfg["split_pct"])
				if pct <= 0 {
					pct = 100
				}
				alloc = round2(avail * (math.Min(100, pct) / 100.0))
			}
			nodeValues[n.ID] = FlowNodeRuntime{
				Value: alloc, Display: fmtFlowDollar(alloc), Active: matched,
				Note: fmt.Sprintf("IF %s %s", op, fmtFlowDollar(thresh)),
			}
		default: // "output" / custom destination
			alloc = round2(math.Max(0, poolAfterCustom))
			if v := toFloat(cfg["amount"]); v > 0 {
				alloc = round2(math.Min(avail, v))
				poolAfterCustom = round2(poolAfterCustom - alloc)
			}
			customOutputs = append(customOutputs, CustomDestinationAllocation{
				NodeID: n.ID, Title: n.Title, Amount: alloc, Kind: n.Kind,
			})
			nodeValues[n.ID] = FlowNodeRuntime{
				Value: alloc, Display: fmtFlowDollar(alloc), Active: alloc > 0,
			}
		}
	}

	snowballSurplus := round2(poolAfterCustom)

	// Populate built-in node runtimes
	nodeValues["in_checking"] = FlowNodeRuntime{Value: inputs.CheckingBalance, Display: fmtFlowDollar(inputs.CheckingBalance), Active: true}
	nodeValues["in_paychecks"] = FlowNodeRuntime{Value: inputs.ExpectedFirstPaychecks, Display: fmtFlowDollar(inputs.ExpectedFirstPaychecks), Active: inputs.ExpectedFirstPaychecks > 0}
	nodeValues["in_remaining"] = FlowNodeRuntime{Value: inputs.RemainingThisMonth, Display: fmtFlowDollar(inputs.RemainingThisMonth), Active: inputs.RemainingThisMonth > 0}
	nodeValues["in_next_month"] = FlowNodeRuntime{Value: inputs.NextMonthBudgetTotal, Display: fmtFlowDollar(inputs.NextMonthBudgetTotal), Active: inputs.NextMonthBudgetTotal > 0}
	nodeValues["in_cc_balance"] = FlowNodeRuntime{Value: inputs.CreditCardBalance, Display: fmtFlowDollar(inputs.CreditCardBalance), Active: inputs.CreditCardBalance > 0}
	nodeValues["in_cc_budget"] = FlowNodeRuntime{Value: inputs.CCBudgetTotal, Display: fmtFlowDollar(inputs.CCBudgetTotal), Active: inputs.CCBudgetTotal > 0}

	nodeValues["fn_raw_surplus"] = FlowNodeRuntime{
		Value: rawSurplus, Display: fmtFlowDollar(rawSurplus), Active: true,
		Note: fmt.Sprintf("Distributable %s", fmtFlowDollar(distributable)),
	}
	ccNote := fmt.Sprintf("ELSE (CC %s <= %s)", fmtFlowDollar(inputs.CreditCardBalance), fmtFlowDollar(rules.CCConditionThreshold))
	if ccCondMatched {
		ccNote = fmt.Sprintf("THEN (%.0f%% split)", rules.CCSurplusSplitPct)
	}
	nodeValues["cond_cc_check"] = FlowNodeRuntime{
		Value: estCCPayment, Display: fmtFlowDollar(estCCPayment), Active: ccCondMatched, Note: ccNote,
	}
	nodeValues["rule_settlement"] = FlowNodeRuntime{
		Value: rules.SettlementDebitThreshold, Display: fmt.Sprintf(">= %s", fmtFlowDollar(rules.SettlementDebitThreshold)),
		Active: true, Note: "Auto-clear checking debit trigger",
	}
	scaleState := "Active"
	if !rules.ScaleFiveWeeksEnabled && !rules.ScaleFiveWeekendsEnabled {
		scaleState = "Paused"
	}
	nodeValues["rule_scaling"] = FlowNodeRuntime{
		Value: 0, Display: scaleState, Active: rules.ScaleFiveWeeksEnabled || rules.ScaleFiveWeekendsEnabled,
		Note: fmt.Sprintf("5-Wk: %v · 5-Wknd: %v", rules.ScaleFiveWeeksEnabled, rules.ScaleFiveWeekendsEnabled),
	}
	nodeValues["rule_automatch"] = FlowNodeRuntime{
		Value: float64(rules.AutoMatchDayTolerance), Display: fmt.Sprintf("±%dd", rules.AutoMatchDayTolerance),
		Active: true, Note: "Near-day schedule window",
	}

	nodeValues["out_cushion"] = FlowNodeRuntime{
		Value: cushionApplied, Display: fmtFlowDollar(cushionApplied), Active: cushionApplied > 0,
		Note: fmt.Sprintf("Target %s", fmtFlowDollar(rules.CheckingCushion)),
	}
	nodeValues["out_cc_payment"] = FlowNodeRuntime{
		Value: estCCPayment, Display: fmtFlowDollar(estCCPayment), Active: estCCPayment > 0,
	}
	nodeValues["out_snowball"] = FlowNodeRuntime{
		Value: math.Max(0, snowballSurplus), Display: fmtFlowDollar(math.Max(0, snowballSurplus)), Active: snowballSurplus > 0,
	}

	// Populate live flowing dollar amounts on every wire edge
	edgeValues := make(map[string]FlowEdgeRuntime, len(graph.Edges))
	for _, e := range graph.Edges {
		var amt float64
		active := true
		switch {
		case e.From == "in_checking" && e.To == "fn_raw_surplus":
			amt = inputs.CheckingBalance
		case e.From == "in_paychecks" && e.To == "fn_raw_surplus":
			amt = inputs.ExpectedFirstPaychecks
			active = amt > 0
		case e.From == "in_remaining" && e.To == "fn_raw_surplus":
			amt = -inputs.RemainingThisMonth
			active = inputs.RemainingThisMonth > 0
		case e.From == "in_next_month" && e.To == "fn_raw_surplus":
			amt = -inputs.NextMonthBudgetTotal
			active = inputs.NextMonthBudgetTotal > 0
		case e.From == "fn_raw_surplus" && e.To == "out_cushion":
			amt = cushionApplied
			active = cushionApplied > 0
		case e.From == "fn_raw_surplus" && e.To == "cond_cc_check":
			amt = distributable
			active = distributable > 0
		case e.From == "in_cc_balance" && e.To == "cond_cc_check":
			amt = inputs.CreditCardBalance
			active = inputs.CreditCardBalance > 0
		case e.From == "in_cc_budget" && e.To == "cond_cc_check":
			amt = inputs.CCBudgetTotal
			active = inputs.CCBudgetTotal > 0
		case e.From == "cond_cc_check" && e.To == "out_cc_payment":
			amt = estCCPayment
			active = ccCondMatched && estCCPayment > 0
		case e.From == "cond_cc_check" && e.To == "out_snowball":
			amt = math.Max(0, snowballSurplus)
			active = snowballSurplus > 0
		case e.From == "in_checking" && e.To == "rule_settlement":
			amt = rules.SettlementDebitThreshold
			active = true
		default:
			if rt, ok := nodeValues[e.To]; ok {
				amt = rt.Value
				active = rt.Active
			} else if rt, ok := nodeValues[e.From]; ok {
				amt = rt.Value
				active = rt.Active
			}
		}
		edgeValues[e.ID] = FlowEdgeRuntime{
			Amount:  round2(amt),
			Display: fmtFlowDollar(amt),
			Active:  active,
		}
	}

	return FlowEvaluationResult{
		RawSurplus:               rawSurplus,
		CheckingCushion:          cushionApplied,
		DistributableSurplus:     distributable,
		CCConditionMatched:       ccCondMatched,
		SurplusToCC:              surplusToCC,
		EstCCPayment:             estCCPayment,
		SnowballSurplus:          snowballSurplus,
		CustomOutputs:            customOutputs,
		SettlementDebitThreshold: rules.SettlementDebitThreshold,
		AutoMatchDayTolerance:    rules.AutoMatchDayTolerance,
		NodeValues:               nodeValues,
		EdgeValues:               edgeValues,
	}
}

// loadActiveBudgetFlow loads the persisted active flow from fin.budget_flows,
// returning DefaultBudgetFlowGraph if none has been saved yet.
func (d *Domain) loadActiveBudgetFlow(ctx context.Context) (string, BudgetFlowGraph, BudgetFlowRules, bool) {
	defaultGraph := DefaultBudgetFlowGraph()
	defaultRules := DefaultBudgetFlowRules()

	row, err := queryRowMap(ctx, d.db, `
		SELECT name, graph_json, rules_json
		FROM fin.budget_flows
		WHERE is_active = TRUE
		ORDER BY (slug = 'default') DESC, updated_at DESC
		LIMIT 1
	`)
	if err != nil || row == nil {
		return "Household Cashflow Engine", defaultGraph, defaultRules, false
	}

	name := strings.TrimSpace(toString(row["name"]))
	if name == "" {
		name = "Household Cashflow Engine"
	}

	graph := defaultGraph
	if rawGraph := row["graph_json"]; rawGraph != nil {
		if b, mErr := json.Marshal(rawGraph); mErr == nil && len(b) > 2 {
			var parsed BudgetFlowGraph
			if json.Unmarshal(b, &parsed) == nil && len(parsed.Nodes) > 0 {
				graph = parsed
			}
		}
	}
	rules := ExtractRulesFromGraph(graph)
	return name, graph, rules, true
}

func (d *Domain) gatherLiveFlowInputs(ctx context.Context, monthISO string) (string, FlowLiveInputs, error) {
	ms := parseMonthStart(monthISO)
	payload, err := d.getMonthlyBudgetPayload(ctx, ms)
	if err != nil {
		return ms.Format("2006-01"), FlowLiveInputs{}, err
	}
	inputs := FlowLiveInputs{
		CheckingBalance:        round2(toFloat(payload["checking_balance"])),
		ExpectedFirstPaychecks: round2(toFloat(payload["expected_first_paychecks"])),
		RemainingThisMonth:     round2(toFloat(payload["remaining_this_month"])),
		NextMonthBudgetTotal:   round2(toFloat(payload["next_month_budget_total"])),
	}
	if cp, ok := payload["credit_card_plan"].(SmartCCPlan); ok {
		inputs.CreditCardBalance = cp.TotalCCBalance
		inputs.CCBudgetTotal = cp.CCBudgetTotal
	} else {
		var ccBal float64
		_ = d.db.QueryRow(ctx, `
			SELECT COALESCE(SUM(ABS(current_balance)), 0)
			FROM fin.accounts
			WHERE is_active = TRUE AND account_type = 'credit_card'
		`).Scan(&ccBal)
		inputs.CreditCardBalance = round2(ccBal)
	}
	return ms.Format("2006-01"), inputs, nil
}

// syncFlowRulesToLiveTables propagates saved flow rules immediately to Budget Home & settlements.
func (d *Domain) syncFlowRulesToLiveTables(ctx context.Context, rules BudgetFlowRules) {
	// 1. Sync kv_settings fallback so settlement debit threshold is always available
	cfgBytes, _ := json.Marshal(map[string]any{
		"settlement_debit_threshold": rules.SettlementDebitThreshold,
		"checking_cushion":           rules.CheckingCushion,
		"cc_surplus_split_pct":       rules.CCSurplusSplitPct,
		"auto_match_day_tolerance":   rules.AutoMatchDayTolerance,
	})
	_ = d.setKVSetting(ctx, "budget_flow_config", string(cfgBytes), false, "Live budget flow rules config")

	// 2. Sync cc_surplus_split_pct to active monthly_budgets so Budget Home reflects immediately
	_, _ = d.db.Exec(ctx, `
		UPDATE fin.monthly_budgets
		SET cc_surplus_split_pct = $1, updated_at = NOW()
		WHERE status = 'active'
	`, rules.CCSurplusSplitPct)

	// 3. Sync debit_threshold to pending prior-month settlements
	_, _ = d.db.Exec(ctx, `
		UPDATE fin.surplus_settlements
		SET debit_threshold = $1, updated_at = NOW()
		WHERE status = 'pending'
	`, rules.SettlementDebitThreshold)
}

// ---------------------------------------------------------------------------
// HTTP Handlers: GET/PUT /api/budget/flow, POST /simulate, POST /reset
// ---------------------------------------------------------------------------

func (d *Domain) handleGetBudgetFlow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name, graph, rules, persisted := d.loadActiveBudgetFlow(ctx)
	monthStr, inputs, err := d.gatherLiveFlowInputs(ctx, r.URL.Query().Get("month"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	eval := EvaluateBudgetFlow(graph, inputs)

	writeJSON(w, http.StatusOK, map[string]any{
		"month":       monthStr,
		"name":        name,
		"persisted":   persisted,
		"graph":       graph,
		"rules":       rules,
		"live_inputs": inputs,
		"evaluation":  eval,
	})
}

func (d *Domain) handlePutBudgetFlow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		Name  string          `json:"name"`
		Month string          `json:"month"`
		Graph BudgetFlowGraph `json:"graph"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if len(req.Graph.Nodes) == 0 {
		writeErr(w, http.StatusBadRequest, "graph must contain at least one node")
		return
	}
	if req.Graph.Version <= 0 {
		req.Graph.Version = 1
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Household Cashflow Engine"
	}

	rules := ExtractRulesFromGraph(req.Graph)
	graphBytes, err := json.Marshal(req.Graph)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rulesBytes, err := json.Marshal(rules)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	_, err = d.db.Exec(ctx, `
		INSERT INTO fin.budget_flows (slug, name, graph_json, rules_json, is_active, updated_at)
		VALUES ('default', $1, $2::jsonb, $3::jsonb, TRUE, NOW())
		ON CONFLICT (slug) DO UPDATE SET
			name = EXCLUDED.name,
			graph_json = EXCLUDED.graph_json,
			rules_json = EXCLUDED.rules_json,
			is_active = TRUE,
			updated_at = NOW()
	`, name, string(graphBytes), string(rulesBytes))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	d.syncFlowRulesToLiveTables(ctx, rules)

	monthStr, inputs, err := d.gatherLiveFlowInputs(ctx, req.Month)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	eval := EvaluateBudgetFlow(req.Graph, inputs)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"month":       monthStr,
		"name":        name,
		"persisted":   true,
		"graph":       req.Graph,
		"rules":       rules,
		"live_inputs": inputs,
		"evaluation":  eval,
	})
}

func (d *Domain) handleSimulateBudgetFlow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		Month          string           `json:"month"`
		Graph          *BudgetFlowGraph `json:"graph"`
		InputsOverride *FlowLiveInputs  `json:"inputs_override"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	_, activeGraph, _, _ := d.loadActiveBudgetFlow(ctx)
	graph := activeGraph
	if req.Graph != nil && len(req.Graph.Nodes) > 0 {
		graph = *req.Graph
	}

	monthStr, inputs, err := d.gatherLiveFlowInputs(ctx, req.Month)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.InputsOverride != nil {
		inputs = *req.InputsOverride
	}

	rules := ExtractRulesFromGraph(graph)
	eval := EvaluateBudgetFlow(graph, inputs)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"simulated":  true,
		"month":      monthStr,
		"inputs":     inputs,
		"rules":      rules,
		"evaluation": eval,
	})
}

func (d *Domain) handleResetBudgetFlow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	graph := DefaultBudgetFlowGraph()
	rules := ExtractRulesFromGraph(graph)
	graphBytes, _ := json.Marshal(graph)
	rulesBytes, _ := json.Marshal(rules)

	_, err := d.db.Exec(ctx, `
		INSERT INTO fin.budget_flows (slug, name, graph_json, rules_json, is_active, updated_at)
		VALUES ('default', 'Household Cashflow Engine', $1::jsonb, $2::jsonb, TRUE, NOW())
		ON CONFLICT (slug) DO UPDATE SET
			name = EXCLUDED.name,
			graph_json = EXCLUDED.graph_json,
			rules_json = EXCLUDED.rules_json,
			is_active = TRUE,
			updated_at = NOW()
	`, string(graphBytes), string(rulesBytes))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	d.syncFlowRulesToLiveTables(ctx, rules)

	monthStr, inputs, err := d.gatherLiveFlowInputs(ctx, r.URL.Query().Get("month"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	eval := EvaluateBudgetFlow(graph, inputs)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"reset":       true,
		"month":       monthStr,
		"name":        "Household Cashflow Engine",
		"persisted":   true,
		"graph":       graph,
		"rules":       rules,
		"live_inputs": inputs,
		"evaluation":  eval,
	})
}
