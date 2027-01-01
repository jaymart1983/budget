package domain

import "testing"

func TestEvaluateBudgetFlow_DefaultGraphAndCushion(t *testing.T) {
	graph := DefaultBudgetFlowGraph()
	inputs := FlowLiveInputs{
		CheckingBalance:        10000,
		ExpectedFirstPaychecks: 2000,
		RemainingThisMonth:     1500,
		NextMonthBudgetTotal:   6000,
		CreditCardBalance:      3000,
		CCBudgetTotal:          800,
	}

	// Raw surplus = 10000 - 1500 + 2000 - 6000 = 4500.
	// Default CC split = 100%, CC balance = 3000, CC budget = 800 -> Est CC Payment capped at 3000 (surplus_to_cc = 2200), Snowball = 2300.
	eval := EvaluateBudgetFlow(graph, inputs)
	if eval.RawSurplus != 4500 {
		t.Fatalf("expected raw_surplus=4500, got %.2f", eval.RawSurplus)
	}
	if !eval.CCConditionMatched || eval.EstCCPayment != 3000 || eval.SurplusToCC != 2200 || eval.SnowballSurplus != 2300 {
		t.Fatalf("unexpected default flow eval: %+v", eval)
	}
	if eval.EdgeValues["e_cond_ccpay"].Amount != 3000 || !eval.EdgeValues["e_cond_ccpay"].Active {
		t.Fatalf("expected live edge e_cond_ccpay=$3000 active, got %+v", eval.EdgeValues["e_cond_ccpay"])
	}

	// Now set Checking Cushion = $1000 and CC Split = 50% + custom Reserve node ($500)
	for i := range graph.Nodes {
		switch graph.Nodes[i].ID {
		case "fn_raw_surplus":
			graph.Nodes[i].Config["checking_cushion"] = 1000.0
		case "cond_cc_check":
			graph.Nodes[i].Config["split_pct"] = 50.0
		}
	}
	graph.Nodes = append(graph.Nodes, FlowNode{
		ID:      "custom_efund",
		Kind:    "reserve",
		Title:   "Emergency Reserve",
		X:       980,
		Y:       500,
		Enabled: true,
		Config:  map[string]any{"amount": 500.0},
	})
	graph.Edges = append(graph.Edges, FlowEdge{
		ID: "e_custom_efund", From: "cond_cc_check", To: "custom_efund", Label: "Reserve",
	})

	eval2 := EvaluateBudgetFlow(graph, inputs)
	// Distributable = 4500 - 1000 = 3500.
	// 50% of 3500 = 1750 + 800 CC budget = 2550 (below 3000 CC balance).
	// Remaining after CC = 3500 - 1750 = 1750; minus 500 custom reserve = 1250 Snowball!
	if eval2.CheckingCushion != 1000 || eval2.DistributableSurplus != 3500 {
		t.Fatalf("expected cushion=1000 distributable=3500, got cushion=%.2f dist=%.2f",
			eval2.CheckingCushion, eval2.DistributableSurplus)
	}
	if eval2.EstCCPayment != 2550 || eval2.SurplusToCC != 1750 || eval2.SnowballSurplus != 1250 {
		t.Fatalf("expected est_cc=2550 surplus_to_cc=1750 snowball=1250, got %+v", eval2)
	}
	if len(eval2.CustomOutputs) != 1 || eval2.CustomOutputs[0].Amount != 500 {
		t.Fatalf("expected custom reserve allocation $500, got %+v", eval2.CustomOutputs)
	}
}

func TestEvaluateBudgetFlow_CCConditionElseBranchAndCap(t *testing.T) {
	graph := DefaultBudgetFlowGraph()
	// Set IF CC Balance > $5000 (should evaluate FALSE for $3000 CC balance -> ELSE branch!)
	for i := range graph.Nodes {
		if graph.Nodes[i].ID == "cond_cc_check" {
			graph.Nodes[i].Config["operator"] = ">"
			graph.Nodes[i].Config["threshold"] = 5000.0
		}
	}
	inputs := FlowLiveInputs{
		CheckingBalance:      8000,
		RemainingThisMonth:   1000,
		NextMonthBudgetTotal: 4000,
		CreditCardBalance:    3000,
		CCBudgetTotal:        500,
	}
	eval := EvaluateBudgetFlow(graph, inputs)
	if eval.CCConditionMatched {
		t.Fatalf("expected CC condition (> 5000) to evaluate FALSE for $3000 balance")
	}
	if eval.EstCCPayment != 0 || eval.SnowballSurplus != 3000 {
		t.Fatalf("expected ELSE branch est_cc=0 snowball=3000, got est_cc=%.2f snowball=%.2f",
			eval.EstCCPayment, eval.SnowballSurplus)
	}
}
