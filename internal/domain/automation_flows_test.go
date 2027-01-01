package domain

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type memDedupClaimer struct {
	claimed map[string]bool
	errors  map[string]string
}

func newMemDedupClaimer() *memDedupClaimer {
	return &memDedupClaimer{
		claimed: make(map[string]bool),
		errors:  make(map[string]string),
	}
}

func (m *memDedupClaimer) Claim(_ context.Context, flowID string, txID int64, _ string, _ map[string]any) (bool, string, error) {
	key := fmt.Sprintf("%s:%d", flowID, txID)
	if m.claimed[key] {
		return false, "", nil
	}
	m.claimed[key] = true
	return true, key, nil
}

func (m *memDedupClaimer) MarkError(_ context.Context, runID string, errSummary string, _ map[string]any) error {
	m.errors[runID] = errSummary
	return nil
}

type recordingActionExecutor struct {
	executed []PlannedFlowAction
}

func (r *recordingActionExecutor) ExecuteAction(_ context.Context, _ AutoTxRecord, act PlannedFlowAction) (string, error) {
	r.executed = append(r.executed, act)
	return "ok", nil
}

func TestEvaluateTransactionRuleGraph_MultiAccountAndSMSTemplate(t *testing.T) {
	// Multi-account (n+1) Account Selector -> Amount > $1 AND Uncategorized -> Send SMS
	graph := AutomationFlowGraph{
		Version: 1,
		Nodes: []AutomationFlowNode{
			{
				ID:      "src_multi",
				Kind:    "account_source",
				Title:   "Selected Credit Cards",
				Enabled: true,
				Config: map[string]any{
					"preset":      "custom",
					"account_ids": []any{float64(101), float64(202), float64(303)}, // n+1 accounts
				},
			},
			{
				ID:      "cond_uncat",
				Kind:    "tx_condition",
				Title:   "Uncategorized > $1",
				Enabled: true,
				Config: map[string]any{
					"amount_enabled": true,
					"amount_op":      ">",
					"amount_value":   1.0,
					"category_mode":  "uncategorized",
				},
			},
			{
				ID:      "act_sms",
				Kind:    "action_sms",
				Title:   "Send SMS Alert",
				Enabled: true,
				Config: map[string]any{
					"recipients": "+15550100123",
					"template":   "Alert: {{account}} {{amount}} at {{merchant}} on {{date}} [{{category}}]",
				},
			},
		},
		Edges: []AutomationFlowEdge{
			{ID: "e1", From: "src_multi", FromPort: "on_transaction", To: "cond_uncat", ToPort: "in"},
			{ID: "e2", From: "cond_uncat", FromPort: "match", To: "act_sms", ToPort: "in"},
		},
	}

	now := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)

	// 1. Matches 3rd selected account (#303), uncategorized, $42.50 -> triggers rendered SMS
	txMatch := AutoTxRecord{
		ID:           5001,
		AccountID:    303,
		AccountName:  "Rewards Visa",
		AccountType:  "credit_card",
		PostedDate:   now.AddDate(0, 0, -1),
		Amount:       -42.50,
		MerchantName: "Corner Coffee Roasters",
		CategoryID:   nil,
	}
	res := EvaluateTransactionRuleGraph(graph, txMatch)
	if !res.Matched || len(res.Actions) != 1 {
		t.Fatalf("expected match with 1 SMS action, got %+v", res)
	}
	wantSMS := "Alert: Rewards Visa $42.50 at Corner Coffee Roasters on 2027-01-14 [Uncategorized]"
	if res.Actions[0].Body != wantSMS {
		t.Fatalf("unexpected SMS template interpolation:\ngot:  %q\nwant: %q", res.Actions[0].Body, wantSMS)
	}
	if len(res.Actions[0].Recipients) != 1 || res.Actions[0].Recipients[0] != "+15550100123" {
		t.Fatalf("unexpected SMS recipients: %+v", res.Actions[0].Recipients)
	}

	// 2. Non-selected account (#999) MUST NOT match
	txWrongAcct := txMatch
	txWrongAcct.AccountID = 999
	if r := EvaluateTransactionRuleGraph(graph, txWrongAcct); r.Matched {
		t.Fatalf("expected unselected account to be skipped, got %+v", r)
	}

	// 3. Amount <= $1.00 MUST NOT match
	txTiny := txMatch
	txTiny.Amount = -0.99
	if r := EvaluateTransactionRuleGraph(graph, txTiny); r.Matched {
		t.Fatalf("expected $0.99 charge to fail > $1 condition, got %+v", r)
	}

	// 4. Already categorized transaction MUST NOT match
	catID := int64(7)
	txCat := txMatch
	txCat.CategoryID = &catID
	txCat.CategoryName = "Dining"
	if r := EvaluateTransactionRuleGraph(graph, txCat); r.Matched {
		t.Fatalf("expected categorized transaction to fail uncategorized filter, got %+v", r)
	}
}

func TestExecuteTransactionFlowBatch_DedupAndBackfillGuard(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2027, 1, 20, 10, 0, 0, 0, time.UTC)
	graph := DefaultUncategorizedCCAlertGraph()
	// Configure recipient phone on SMS node
	graph.Nodes[2].Config["recipients"] = "+15550100999"

	txs := []AutoTxRecord{
		{
			ID:           9001,
			AccountID:    11,
			AccountName:  "Primary CC",
			AccountType:  "credit_card",
			PostedDate:   now.AddDate(0, 0, -2), // Recent (2 days ago) -> MUST trigger
			Amount:       -28.75,
			MerchantName: "Sample Hardware Store",
		},
		{
			ID:           9002,
			AccountID:    11,
			AccountName:  "Primary CC",
			AccountType:  "credit_card",
			PostedDate:   now.AddDate(0, 0, -14), // Historical (>7 days ago) -> MUST be skipped!
			Amount:       -120.00,
			MerchantName: "Old Backfill Charge",
		},
	}

	claimer := newMemDedupClaimer()
	exec := &recordingActionExecutor{}

	// Sync #1: triggers #9001, skips #9002 due to 7-day backfill guard
	st1 := ExecuteTransactionFlowBatch(ctx, "flow-1", graph, txs, now, false, claimer, exec)
	if st1.Executed != 1 || st1.SkippedOld != 1 || st1.SkippedDedup != 0 {
		t.Fatalf("sync #1 unexpected stats: %+v", st1)
	}
	if len(exec.executed) != 1 || !strings.Contains(exec.executed[0].Body, "Sample Hardware Store") {
		t.Fatalf("expected 1 executed SMS for Sample Hardware Store, got %+v", exec.executed)
	}

	// Sync #2 with the exact same transactions: MUST dedup #9001 and NEVER double-send!
	st2 := ExecuteTransactionFlowBatch(ctx, "flow-1", graph, txs, now, false, claimer, exec)
	if st2.Executed != 0 || st2.SkippedDedup != 1 || st2.SkippedOld != 1 {
		t.Fatalf("sync #2 should dedup #9001 and never double-send, got %+v", st2)
	}
	if len(exec.executed) != 1 {
		t.Fatalf("expected total SMS count to remain 1 after second sync, got %d", len(exec.executed))
	}
}

func TestExecuteTransactionFlowBatch_DryRunTestMode(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2027, 1, 20, 10, 0, 0, 0, time.UTC)
	graph := DefaultUncategorizedCCAlertGraph()
	graph.Nodes[2].Config["recipients"] = "+15550100777"

	// Include a 20-day-old tx (within 30-day Test Run preview window!)
	txs := []AutoTxRecord{
		{
			ID:           7701,
			AccountID:    12,
			AccountName:  "Travel Card",
			AccountType:  "credit_card",
			PostedDate:   now.AddDate(0, 0, -20),
			Amount:       -85.00,
			MerchantName: "Regional Rail",
		},
	}

	claimer := newMemDedupClaimer()
	exec := &recordingActionExecutor{}

	st := ExecuteTransactionFlowBatch(ctx, "flow-dry", graph, txs, now, true, claimer, exec)
	if st.Matched != 1 || len(st.Previews) != 1 {
		t.Fatalf("expected 1 dry-run preview match, got %+v", st)
	}
	if st.Executed != 0 || len(exec.executed) != 0 {
		t.Fatalf("dry-run MUST NEVER dispatch real SMS/actions: executed=%d", len(exec.executed))
	}
	if len(claimer.claimed) != 0 {
		t.Fatalf("dry-run MUST NEVER lock live dedup slots: claimed=%d", len(claimer.claimed))
	}
	if !strings.Contains(st.Previews[0].Actions[0].Body, "$85.00") || !strings.Contains(st.Previews[0].Actions[0].Body, "Regional Rail") {
		t.Fatalf("unexpected dry-run rendered preview: %+v", st.Previews[0].Actions[0])
	}
}

func TestEvaluateTransactionRuleGraph_MultiActionFanoutAndMerchantRegex(t *testing.T) {
	catID := int64(42)
	itemID := int64(88)
	graph := AutomationFlowGraph{
		Version: 1,
		Nodes: []AutomationFlowNode{
			{
				ID:      "src_chk",
				Kind:    "account_source",
				Title:   "All Checking",
				Enabled: true,
				Config:  map[string]any{"preset": "all_checking"},
			},
			{
				ID:      "cond_util",
				Kind:    "tx_condition",
				Title:   "Utility Match",
				Enabled: true,
				Config: map[string]any{
					"amount_enabled":   true,
					"amount_op":        ">=",
					"amount_value":     10.0,
					"category_mode":    "any",
					"merchant_mode":    "regex",
					"merchant_pattern": "city\\s+water|power\\s+co",
					"pending_mode":     "posted_only",
					"direction":        "debit",
				},
			},
			{
				ID:      "act_cat",
				Kind:    "action_categorize",
				Title:   "Categorize Utilities",
				Enabled: true,
				Config:  map[string]any{"category_id": catID, "category_name": "Utilities"},
			},
			{
				ID:      "act_budget",
				Kind:    "action_attach_budget",
				Title:   "Attach Water Bill",
				Enabled: true,
				Config:  map[string]any{"budget_item_id": itemID, "budget_item_name": "Water Utility"},
			},
			{
				ID:      "act_email",
				Kind:    "action_email",
				Title:   "Email Confirmation",
				Enabled: true,
				Config: map[string]any{
					"recipients": "household@example.test",
					"subject":    "Utility Paid: {{merchant}}",
					"body":       "{{account}} paid {{amount}} to {{merchant}}.",
				},
			},
		},
		Edges: []AutomationFlowEdge{
			{ID: "e1", From: "src_chk", To: "cond_util"},
			{ID: "e2", From: "cond_util", To: "act_cat"},
			{ID: "e3", From: "cond_util", To: "act_budget"},
			{ID: "e4", From: "cond_util", To: "act_email"},
		},
	}

	tx := AutoTxRecord{
		ID:           3001,
		AccountID:    5,
		AccountName:  "Main Checking",
		AccountType:  "checking",
		PostedDate:   time.Date(2027, 1, 18, 0, 0, 0, 0, time.UTC),
		Amount:       -64.20,
		MerchantName: "City Water Utility",
		IsPending:    false,
	}

	res := EvaluateTransactionRuleGraph(graph, tx)
	if !res.Matched || len(res.Actions) != 3 {
		t.Fatalf("expected 3 fanout actions, got %+v", res)
	}
}
