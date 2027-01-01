package domain

import (
	"context"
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
	"github.com/jaymart1983/homelab-ops/platform/pkg/comms"
)

// ---------------------------------------------------------------------------
// Multi-Flow Event Automation Engine (Migration 0029 + @mwap/ui FlowBuilder)
// ---------------------------------------------------------------------------

const (
	FlowKindSurplusCashflow = "surplus_cashflow"
	FlowKindTransactionRule = "transaction_rule"

	// AutomationLookbackDays prevents historical 24-month Plaid/SimpleFIN backfills
	// from ever spamming live SMS/Email alerts.
	AutomationLookbackDays = 7
)

// AutomationFlowPort matches @mwap/ui FlowPort.
type AutomationFlowPort struct {
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
	Type  string `json:"type,omitempty"`
}

// AutomationFlowNode matches @mwap/ui FlowNode.
type AutomationFlowNode struct {
	ID       string               `json:"id"`
	Kind     string               `json:"kind"`
	Title    string               `json:"title"`
	Subtitle string               `json:"subtitle,omitempty"`
	X        float64              `json:"x"`
	Y        float64              `json:"y"`
	Width    float64              `json:"width,omitempty"`
	Height   float64              `json:"height,omitempty"`
	Enabled  bool                 `json:"enabled"`
	Inputs   []AutomationFlowPort `json:"inputs,omitempty"`
	Outputs  []AutomationFlowPort `json:"outputs,omitempty"`
	Config   map[string]any       `json:"config,omitempty"`
	Badge    string               `json:"badge,omitempty"`
	Meta     map[string]any       `json:"meta,omitempty"`
}

// AutomationFlowEdge matches @mwap/ui FlowEdge.
type AutomationFlowEdge struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	FromPort string `json:"fromPort,omitempty"`
	To       string `json:"to"`
	ToPort   string `json:"toPort,omitempty"`
	Label    string `json:"label,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Active   bool   `json:"active,omitempty"`
	Color    string `json:"color,omitempty"`
}

// AutomationFlowGraph matches @mwap/ui FlowGraph (`{version, nodes, edges}`).
type AutomationFlowGraph struct {
	Version int                  `json:"version"`
	Nodes   []AutomationFlowNode `json:"nodes"`
	Edges   []AutomationFlowEdge `json:"edges"`
}

// AutomationFlowDTO represents a single FlowTab persisted in fin.automation_flows.
type AutomationFlowDTO struct {
	ID          string              `json:"id"`
	HouseholdID *int64              `json:"household_id,omitempty"`
	OwnerUserID string              `json:"owner_user_id,omitempty"`
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Kind        string              `json:"kind"`
	Enabled     bool                `json:"enabled"`
	Locked      bool                `json:"locked"`
	Graph       AutomationFlowGraph `json:"graph"`
	SortOrder   int                 `json:"sort_order"`
	LastRunAt   *time.Time          `json:"last_run_at,omitempty"`
	CreatedAt   time.Time           `json:"created_at"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

// AutomationFlowRunDTO represents an execution or dry-run entry in fin.automation_flow_runs.
type AutomationFlowRunDTO struct {
	ID            string         `json:"id"`
	FlowID        string         `json:"flow_id"`
	TransactionID *int64         `json:"transaction_id,omitempty"`
	Status        string         `json:"status"`
	Summary       string         `json:"summary"`
	Details       map[string]any `json:"details"`
	CreatedAt     time.Time      `json:"created_at"`
	MerchantName  string         `json:"merchant_name,omitempty"`
	AccountName   string         `json:"account_name,omitempty"`
	Amount        *float64       `json:"amount,omitempty"`
	PostedDate    string         `json:"posted_date,omitempty"`
}

// AutoTxRecord is the normalized transaction input fed to transaction automation flows.
type AutoTxRecord struct {
	ID           int64     `json:"id"`
	AccountID    int64     `json:"account_id"`
	AccountName  string    `json:"account_name"`
	AccountType  string    `json:"account_type"`
	PostedDate   time.Time `json:"posted_date"`
	Amount       float64   `json:"amount"`
	MerchantName string    `json:"merchant_name"`
	Description  string    `json:"description"`
	CategoryID   *int64    `json:"category_id,omitempty"`
	CategoryName string    `json:"category_name"`
	IsPending    bool      `json:"is_pending"`
	Source       string    `json:"source"`
}

// PlannedFlowAction describes a single rendered action produced by evaluating a transaction rule.
type PlannedFlowAction struct {
	NodeID            string   `json:"node_id"`
	Kind              string   `json:"kind"` // action_sms | action_email | action_categorize | action_attach_budget
	Title             string   `json:"title"`
	Recipients        []string `json:"recipients,omitempty"`
	MemberUserIDs     []string `json:"member_user_ids,omitempty"`
	Subject           string   `json:"subject,omitempty"`
	Body              string   `json:"body,omitempty"`
	CategoryID        *int64   `json:"category_id,omitempty"`
	CategoryName      string   `json:"category_name,omitempty"`
	OnlyUncategorized bool     `json:"only_if_uncategorized,omitempty"`
	BudgetItemID      *int64   `json:"budget_item_id,omitempty"`
	BudgetItemName    string   `json:"budget_item_name,omitempty"`
}

// TransactionFlowEvalResult is the pure result of evaluating a transaction against a flow graph.
type TransactionFlowEvalResult struct {
	Matched        bool                `json:"matched"`
	MatchedSources []string            `json:"matched_sources,omitempty"`
	MatchedConds   []string            `json:"matched_conditions,omitempty"`
	Actions        []PlannedFlowAction `json:"actions,omitempty"`
	SkipReason     string              `json:"skip_reason,omitempty"`
}

// TestRunMatchPreview previews a single matched transaction in dry-run mode.
type TestRunMatchPreview struct {
	TransactionID int64               `json:"transaction_id"`
	PostedDate    string              `json:"posted_date"`
	AccountName   string              `json:"account_name"`
	MerchantName  string              `json:"merchant_name"`
	Amount        float64             `json:"amount"`
	CategoryName  string              `json:"category_name"`
	IsPending     bool                `json:"is_pending"`
	Actions       []PlannedFlowAction `json:"actions"`
}

// DefaultUncategorizedCCAlertGraph returns the 1-click template graph for
// "Uncategorized CC Alert ($1+)":
// Account Selector (All Credit Cards) -> Transaction Condition (Amount > $1 AND Uncategorized) -> Send SMS.
func DefaultUncategorizedCCAlertGraph() AutomationFlowGraph {
	return AutomationFlowGraph{
		Version: 1,
		Nodes: []AutomationFlowNode{
			{
				ID:       "src_cc_accounts",
				Kind:     "account_source",
				Title:    "Account Selector",
				Subtitle: "All Credit Cards",
				X:        40,
				Y:        140,
				Enabled:  true,
				Inputs:   []AutomationFlowPort{},
				Outputs:  []AutomationFlowPort{{ID: "on_transaction", Label: "On Transaction", Type: "tx"}},
				Config: map[string]any{
					"preset":      "all_credit_cards",
					"account_ids": []int64{},
				},
			},
			{
				ID:       "cond_uncat_1",
				Kind:     "tx_condition",
				Title:    "Transaction Condition",
				Subtitle: "Amount > $1 & Uncategorized",
				X:        360,
				Y:        140,
				Enabled:  true,
				Inputs:   []AutomationFlowPort{{ID: "in", Label: "Tx", Type: "tx"}},
				Outputs:  []AutomationFlowPort{{ID: "match", Label: "Match", Type: "tx"}},
				Config: map[string]any{
					"amount_enabled":   true,
					"amount_op":        ">",
					"amount_value":     1.0,
					"category_mode":    "uncategorized",
					"category_id":      nil,
					"merchant_mode":    "any",
					"merchant_pattern": "",
					"pending_mode":     "any",
					"direction":        "any",
				},
			},
			{
				ID:       "act_sms_alert",
				Kind:     "action_sms",
				Title:    "Send SMS",
				Subtitle: "Alert on uncategorized charge",
				X:        680,
				Y:        140,
				Enabled:  true,
				Inputs:   []AutomationFlowPort{{ID: "in", Label: "Match", Type: "tx"}},
				Outputs:  []AutomationFlowPort{},
				Config: map[string]any{
					"recipients":      "",
					"member_user_ids": []string{},
					"template":        "Budget Alert: Uncategorized {{account}} charge of {{amount}} at {{merchant}} on {{date}}.",
				},
			},
		},
		Edges: []AutomationFlowEdge{
			{
				ID:       "e_src_cond",
				From:     "src_cc_accounts",
				FromPort: "on_transaction",
				To:       "cond_uncat_1",
				ToPort:   "in",
				Label:    "On Transaction",
				Active:   true,
			},
			{
				ID:       "e_cond_sms",
				From:     "cond_uncat_1",
				FromPort: "match",
				To:       "act_sms_alert",
				ToPort:   "in",
				Label:    "Match",
				Active:   true,
			},
		},
	}
}

// DefaultBlankTransactionRuleGraph returns a clean starter transaction rule graph.
func DefaultBlankTransactionRuleGraph() AutomationFlowGraph {
	return AutomationFlowGraph{
		Version: 1,
		Nodes: []AutomationFlowNode{
			{
				ID:       "src_accounts",
				Kind:     "account_source",
				Title:    "Account Selector",
				Subtitle: "Any Account",
				X:        40,
				Y:        140,
				Enabled:  true,
				Inputs:   []AutomationFlowPort{},
				Outputs:  []AutomationFlowPort{{ID: "on_transaction", Label: "On Transaction", Type: "tx"}},
				Config: map[string]any{
					"preset":      "any_account",
					"account_ids": []int64{},
				},
			},
			{
				ID:       "cond_rule",
				Kind:     "tx_condition",
				Title:    "Transaction Condition",
				Subtitle: "Amount > $0",
				X:        360,
				Y:        140,
				Enabled:  true,
				Inputs:   []AutomationFlowPort{{ID: "in", Label: "Tx", Type: "tx"}},
				Outputs:  []AutomationFlowPort{{ID: "match", Label: "Match", Type: "tx"}},
				Config: map[string]any{
					"amount_enabled":   true,
					"amount_op":        ">",
					"amount_value":     0.0,
					"category_mode":    "any",
					"category_id":      nil,
					"merchant_mode":    "any",
					"merchant_pattern": "",
					"pending_mode":     "any",
					"direction":        "any",
				},
			},
		},
		Edges: []AutomationFlowEdge{
			{
				ID:       "e_src_cond",
				From:     "src_accounts",
				FromPort: "on_transaction",
				To:       "cond_rule",
				ToPort:   "in",
				Label:    "On Transaction",
				Active:   true,
			},
		},
	}
}

// IsWithinAutomationLookbackWindow returns true only when postedDate is within
// the last AutomationLookbackDays (7 days) of now, guarding against historical
// 24-month Plaid/SimpleFIN backfills triggering SMS/Email storms.
func IsWithinAutomationLookbackWindow(postedDate time.Time, now time.Time) bool {
	if postedDate.IsZero() {
		return false
	}
	cutoff := now.UTC().AddDate(0, 0, -AutomationLookbackDays)
	// Normalize both to UTC date boundary so timezone offsets never falsely reject today's transactions.
	postedUTC := time.Date(postedDate.Year(), postedDate.Month(), postedDate.Day(), 23, 59, 59, 0, time.UTC)
	return !postedUTC.Before(cutoff)
}

// RenderAutomationTemplate interpolates {{merchant}}, {{amount}}, {{account}},
// {{date}}, {{category}}, {{description}}, and {{status}} placeholders.
func RenderAutomationTemplate(tmpl string, tx AutoTxRecord) string {
	merchant := strings.TrimSpace(tx.MerchantName)
	if merchant == "" {
		merchant = strings.TrimSpace(tx.Description)
	}
	if merchant == "" {
		merchant = "Unknown Merchant"
	}
	account := strings.TrimSpace(tx.AccountName)
	if account == "" {
		account = fmt.Sprintf("Account #%d", tx.AccountID)
	}
	category := strings.TrimSpace(tx.CategoryName)
	if category == "" || tx.CategoryID == nil {
		category = "Uncategorized"
	}
	dateStr := ""
	if !tx.PostedDate.IsZero() {
		dateStr = tx.PostedDate.Format("2006-01-02")
	}
	status := "Posted"
	if tx.IsPending {
		status = "Pending"
	}
	absAmt := math.Abs(tx.Amount)
	amountStr := fmt.Sprintf("$%.2f", absAmt)

	replacer := strings.NewReplacer(
		"{{merchant}}", merchant,
		"{{amount}}", amountStr,
		"{{account}}", account,
		"{{date}}", dateStr,
		"{{category}}", category,
		"{{description}}", strings.TrimSpace(tx.Description),
		"{{status}}", status,
	)
	return replacer.Replace(tmpl)
}

// EvaluateTransactionRuleGraph evaluates a single transaction against a transaction_rule graph
// by traversing enabled account_source -> tx_condition (1 or more) -> action_* nodes.
func EvaluateTransactionRuleGraph(graph AutomationFlowGraph, tx AutoTxRecord) TransactionFlowEvalResult {
	res := TransactionFlowEvalResult{}
	nodeMap := make(map[string]AutomationFlowNode, len(graph.Nodes))
	for _, n := range graph.Nodes {
		nodeMap[n.ID] = n
	}

	outgoing := make(map[string][]AutomationFlowEdge, len(graph.Edges))
	for _, e := range graph.Edges {
		outgoing[e.From] = append(outgoing[e.From], e)
	}

	// Step 1: Identify matching enabled Account Selector source nodes.
	matchedSourceSet := make(map[string]bool)
	for _, n := range graph.Nodes {
		if !n.Enabled || n.Kind != "account_source" {
			continue
		}
		if matchAccountSourceNode(n.Config, tx) {
			matchedSourceSet[n.ID] = true
			res.MatchedSources = append(res.MatchedSources, n.ID)
		}
	}
	if len(matchedSourceSet) == 0 {
		res.SkipReason = "account_not_selected"
		return res
	}

	// Step 2: BFS from matched sources through tx_condition nodes to action nodes.
	visited := make(map[string]bool)
	queue := make([]string, 0, len(res.MatchedSources))
	for _, id := range res.MatchedSources {
		visited[id] = true
		queue = append(queue, id)
	}

	seenActions := make(map[string]bool)
	condPassed := false
	hasAnyCond := false

	for len(queue) > 0 {
		currID := queue[0]
		queue = queue[1:]

		for _, edge := range outgoing[currID] {
			dst, ok := nodeMap[edge.To]
			if !ok || !dst.Enabled {
				continue
			}

			switch dst.Kind {
			case "tx_condition":
				hasAnyCond = true
				if matchTxConditionNode(dst.Config, tx) {
					condPassed = true
					if !visited[dst.ID] {
						visited[dst.ID] = true
						res.MatchedConds = append(res.MatchedConds, dst.ID)
						queue = append(queue, dst.ID)
					}
				}
			case "action_sms", "action_email", "action_categorize", "action_attach_budget":
				if !seenActions[dst.ID] {
					seenActions[dst.ID] = true
					if act, ok := buildPlannedAction(dst, tx); ok {
						res.Actions = append(res.Actions, act)
					}
				}
			}
		}
	}

	if hasAnyCond && !condPassed {
		res.SkipReason = "condition_not_matched"
		res.Actions = nil
		return res
	}

	if len(res.Actions) == 0 && !condPassed {
		res.SkipReason = "no_matched_actions"
		return res
	}

	res.Matched = len(res.Actions) > 0 || condPassed
	return res
}

func matchAccountSourceNode(cfg map[string]any, tx AutoTxRecord) bool {
	preset := strings.ToLower(strings.TrimSpace(toString(cfg["preset"])))
	switch preset {
	case "any_account", "all":
		return true
	case "all_credit_cards":
		if strings.EqualFold(tx.AccountType, "credit_card") {
			return true
		}
	case "all_checking":
		if strings.EqualFold(tx.AccountType, "checking") {
			return true
		}
	}

	// Multi-select 1 or n+1 explicit account_ids
	ids := extractInt64Slice(cfg["account_ids"])
	for _, id := range ids {
		if id == tx.AccountID {
			return true
		}
	}
	// If preset is empty and no account_ids provided, treat as non-matching to avoid surprise spam.
	return false
}

func matchTxConditionNode(cfg map[string]any, tx AutoTxRecord) bool {
	// 1. Amount filter (default enabled)
	amountEnabled := true
	if raw, ok := cfg["amount_enabled"]; ok {
		amountEnabled = toBool(raw)
	}
	if amountEnabled {
		op := strings.TrimSpace(toString(cfg["amount_op"]))
		if op == "" {
			op = ">"
		}
		threshold := toFloat(cfg["amount_value"])
		absAmt := math.Abs(tx.Amount)
		switch op {
		case ">":
			if !(absAmt > threshold) {
				return false
			}
		case ">=":
			if !(absAmt >= threshold-1e-9) {
				return false
			}
		case "<":
			if !(absAmt < threshold) {
				return false
			}
		case "<=":
			if !(absAmt <= threshold+1e-9) {
				return false
			}
		case "=", "==":
			if math.Abs(absAmt-threshold) > 0.005 {
				return false
			}
		}
	}

	// 2. Category filter
	catMode := strings.ToLower(strings.TrimSpace(toString(cfg["category_mode"])))
	switch catMode {
	case "uncategorized":
		if tx.CategoryID != nil && *tx.CategoryID > 0 {
			return false
		}
	case "specific":
		targetCat := int64(toFloat(cfg["category_id"]))
		if targetCat > 0 {
			if tx.CategoryID == nil || *tx.CategoryID != targetCat {
				return false
			}
		}
	case "not_specific":
		targetCat := int64(toFloat(cfg["category_id"]))
		if targetCat > 0 && tx.CategoryID != nil && *tx.CategoryID == targetCat {
			return false
		}
	}

	// 3. Merchant filter (optional contains or regex)
	merchMode := strings.ToLower(strings.TrimSpace(toString(cfg["merchant_mode"])))
	pattern := strings.TrimSpace(toString(cfg["merchant_pattern"]))
	if pattern != "" && merchMode != "" && merchMode != "any" {
		haystack := strings.TrimSpace(tx.MerchantName + " " + tx.Description)
		switch merchMode {
		case "contains":
			if !strings.Contains(strings.ToLower(haystack), strings.ToLower(pattern)) {
				return false
			}
		case "regex":
			re, err := regexp.Compile("(?i)" + pattern)
			if err != nil || !re.MatchString(haystack) {
				return false
			}
		}
	}

	// 4. Pending vs Posted filter
	pendingMode := strings.ToLower(strings.TrimSpace(toString(cfg["pending_mode"])))
	switch pendingMode {
	case "posted_only":
		if tx.IsPending {
			return false
		}
	case "pending_only":
		if !tx.IsPending {
			return false
		}
	}

	// 5. Debit vs Credit direction filter (in Budget, outflows/charges are < 0, inflows/credits are > 0)
	direction := strings.ToLower(strings.TrimSpace(toString(cfg["direction"])))
	switch direction {
	case "debit":
		if !(tx.Amount < 0) {
			return false
		}
	case "credit":
		if !(tx.Amount > 0) {
			return false
		}
	}

	return true
}

func buildPlannedAction(node AutomationFlowNode, tx AutoTxRecord) (PlannedFlowAction, bool) {
	act := PlannedFlowAction{
		NodeID: node.ID,
		Kind:   node.Kind,
		Title:  node.Title,
	}
	cfg := node.Config
	switch node.Kind {
	case "action_sms":
		act.Recipients = parseRecipientList(cfg["recipients"])
		act.MemberUserIDs = extractStringSlice(cfg["member_user_ids"])
		tmpl := strings.TrimSpace(toString(cfg["template"]))
		if tmpl == "" {
			tmpl = "Budget Alert: {{account}} {{amount}} at {{merchant}} on {{date}} ({{category}})."
		}
		act.Body = RenderAutomationTemplate(tmpl, tx)
		return act, true

	case "action_email":
		act.Recipients = parseRecipientList(cfg["recipients"])
		act.MemberUserIDs = extractStringSlice(cfg["member_user_ids"])
		subjTmpl := strings.TrimSpace(toString(cfg["subject"]))
		if subjTmpl == "" {
			subjTmpl = "Budget Alert: {{merchant}} ({{amount}})"
		}
		bodyTmpl := strings.TrimSpace(toString(cfg["body"]))
		if bodyTmpl == "" {
			bodyTmpl = "Transaction detected on {{account}}: {{merchant}} for {{amount}} on {{date}} (Category: {{category}}, Status: {{status}})."
		}
		act.Subject = RenderAutomationTemplate(subjTmpl, tx)
		act.Body = RenderAutomationTemplate(bodyTmpl, tx)
		return act, true

	case "action_categorize":
		catID := int64(toFloat(cfg["category_id"]))
		if catID > 0 {
			act.CategoryID = &catID
		}
		act.CategoryName = strings.TrimSpace(toString(cfg["category_name"]))
		onlyUncat := true
		if raw, ok := cfg["only_if_uncategorized"]; ok {
			onlyUncat = toBool(raw)
		}
		act.OnlyUncategorized = onlyUncat
		return act, true

	case "action_attach_budget":
		itemID := int64(toFloat(cfg["budget_item_id"]))
		if itemID > 0 {
			act.BudgetItemID = &itemID
		}
		act.BudgetItemName = strings.TrimSpace(toString(cfg["budget_item_name"]))
		return act, true
	}
	return act, false
}

func extractInt64Slice(v any) []int64 {
	if v == nil {
		return nil
	}
	var out []int64
	switch raw := v.(type) {
	case []int64:
		return append(out, raw...)
	case []int:
		for _, n := range raw {
			if n > 0 {
				out = append(out, int64(n))
			}
		}
	case []any:
		for _, item := range raw {
			if id := int64(toFloat(item)); id > 0 {
				out = append(out, id)
			}
		}
	case string:
		for _, part := range strings.Split(raw, ",") {
			if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
				out = append(out, id)
			}
		}
	}
	return out
}

func extractStringSlice(v any) []string {
	if v == nil {
		return nil
	}
	var out []string
	switch raw := v.(type) {
	case []string:
		for _, s := range raw {
			if tr := strings.TrimSpace(s); tr != "" {
				out = append(out, tr)
			}
		}
	case []any:
		for _, item := range raw {
			if tr := strings.TrimSpace(toString(item)); tr != "" {
				out = append(out, tr)
			}
		}
	case string:
		for _, part := range strings.Split(raw, ",") {
			if tr := strings.TrimSpace(part); tr != "" {
				out = append(out, tr)
			}
		}
	}
	return out
}

func parseRecipientList(v any) []string {
	raw := extractStringSlice(v)
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		for _, piece := range strings.FieldsFunc(item, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n'
		}) {
			tr := strings.TrimSpace(piece)
			if tr == "" {
				continue
			}
			key := strings.ToLower(tr)
			if !seen[key] {
				seen[key] = true
				out = append(out, tr)
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Testable Batch Executor (Supports Live Dedup + Dry-Run Test Mode)
// ---------------------------------------------------------------------------

// AutomationDedupClaimer atomically claims a (flowID, txID) execution slot.
// Returns (claimed=true, runID, nil) on first execution, or (claimed=false, "", nil) if already executed.
type AutomationDedupClaimer interface {
	Claim(ctx context.Context, flowID string, txID int64, summary string, details map[string]any) (claimed bool, runID string, err error)
	MarkError(ctx context.Context, runID string, errSummary string, details map[string]any) error
}

// AutomationActionExecutor executes matched actions for live runs.
type AutomationActionExecutor interface {
	ExecuteAction(ctx context.Context, tx AutoTxRecord, act PlannedFlowAction) (string, error)
}

// BatchExecStats summarizes a batch execution of transaction automation flows.
type BatchExecStats struct {
	Evaluated     int                   `json:"evaluated"`
	SkippedOld    int                   `json:"skipped_old"`
	SkippedDedup  int                   `json:"skipped_dedup"`
	Matched       int                   `json:"matched"`
	Executed      int                   `json:"executed"`
	Errors        int                   `json:"errors"`
	Previews      []TestRunMatchPreview `json:"previews,omitempty"`
}

// ExecuteTransactionFlowBatch evaluates a batch of transactions against a single flow.
// When dryRun is true: skips the 7-day guard (uses the caller's 30-day preview window),
// never claims dedup slots, and NEVER dispatches real SMS/Email/DB mutations.
// When dryRun is false: strictly enforces the 7-day backfill guard and per-(flow, tx) dedup.
func ExecuteTransactionFlowBatch(
	ctx context.Context,
	flowID string,
	graph AutomationFlowGraph,
	txs []AutoTxRecord,
	now time.Time,
	dryRun bool,
	claimer AutomationDedupClaimer,
	executor AutomationActionExecutor,
) BatchExecStats {
	stats := BatchExecStats{}
	for _, tx := range txs {
		stats.Evaluated++
		if !dryRun && !IsWithinAutomationLookbackWindow(tx.PostedDate, now) {
			stats.SkippedOld++
			continue
		}

		eval := EvaluateTransactionRuleGraph(graph, tx)
		if !eval.Matched {
			continue
		}
		stats.Matched++

		if dryRun {
			stats.Previews = append(stats.Previews, TestRunMatchPreview{
				TransactionID: tx.ID,
				PostedDate:    tx.PostedDate.Format("2006-01-02"),
				AccountName:   tx.AccountName,
				MerchantName:  firstNonEmpty(tx.MerchantName, tx.Description),
				Amount:        tx.Amount,
				CategoryName:  firstNonEmpty(tx.CategoryName, "Uncategorized"),
				IsPending:     tx.IsPending,
				Actions:       eval.Actions,
			})
			continue
		}

		if len(eval.Actions) == 0 {
			continue
		}

		summary := fmt.Sprintf("Matched %s ($%.2f) on %s — %d action(s)",
			firstNonEmpty(tx.MerchantName, tx.Description), math.Abs(tx.Amount), tx.AccountName, len(eval.Actions))
		details := map[string]any{
			"transaction_id": tx.ID,
			"account_id":     tx.AccountID,
			"account_name":   tx.AccountName,
			"merchant":       firstNonEmpty(tx.MerchantName, tx.Description),
			"amount":         tx.Amount,
			"posted_date":    tx.PostedDate.Format("2006-01-02"),
			"actions":        eval.Actions,
		}

		var runID string
		if claimer != nil {
			claimed, id, err := claimer.Claim(ctx, flowID, tx.ID, summary, details)
			if err != nil {
				stats.Errors++
				continue
			}
			if !claimed {
				stats.SkippedDedup++
				continue
			}
			runID = id
		}

		var actionNotes []string
		var actionErrs []string
		for _, act := range eval.Actions {
			if executor == nil {
				continue
			}
			note, err := executor.ExecuteAction(ctx, tx, act)
			if err != nil {
				actionErrs = append(actionErrs, fmt.Sprintf("%s: %s", act.Kind, err.Error()))
			} else if note != "" {
				actionNotes = append(actionNotes, note)
			}
		}

		if len(actionErrs) > 0 {
			stats.Errors++
			details["results"] = actionNotes
			details["errors"] = actionErrs
			if claimer != nil && runID != "" {
				_ = claimer.MarkError(ctx, runID, strings.Join(actionErrs, "; "), details)
			}
		} else {
			stats.Executed++
		}
	}
	return stats
}

// ---------------------------------------------------------------------------
// Live Sync Hook: EvaluateTransactionFlows (SimpleFIN & Plaid Sync)
// ---------------------------------------------------------------------------

// EvaluateTransactionFlows evaluates all enabled transaction_rule flows for newly
// synced or updated transaction IDs. Strictly enforces the 7-day backfill guard
// and atomic (flow_id, transaction_id) deduplication so repeated syncs never double-send.
func (d *Domain) EvaluateTransactionFlows(ctx context.Context, householdID *int64, txIDs []int64) BatchExecStats {
	total := BatchExecStats{}
	if d == nil || d.db == nil || len(txIDs) == 0 {
		return total
	}

	// Deduplicate incoming txIDs
	uniq := make([]int64, 0, len(txIDs))
	seen := make(map[int64]bool, len(txIDs))
	for _, id := range txIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return total
	}

	txs, err := d.loadAutoTxRecordsByIDs(ctx, uniq)
	if err != nil || len(txs) == 0 {
		return total
	}

	// Load all enabled transaction_rule flows (scoped to household if provided, else all active flows).
	var rows pgx.Rows
	if householdID != nil && *householdID > 0 {
		rows, err = d.db.Query(ctx, `
			SELECT id::text, graph_json
			FROM fin.automation_flows
			WHERE kind = 'transaction_rule'
			  AND enabled = TRUE
			  AND (household_id = $1 OR household_id IS NULL)
			ORDER BY sort_order ASC, created_at ASC
		`, *householdID)
	} else {
		rows, err = d.db.Query(ctx, `
			SELECT id::text, graph_json
			FROM fin.automation_flows
			WHERE kind = 'transaction_rule'
			  AND enabled = TRUE
			ORDER BY sort_order ASC, created_at ASC
		`)
	}
	if err != nil {
		return total
	}
	type flowSpec struct {
		ID    string
		Graph AutomationFlowGraph
	}
	var flows []flowSpec
	for rows.Next() {
		var fid string
		var gBytes []byte
		if rows.Scan(&fid, &gBytes) == nil {
			var g AutomationFlowGraph
			if json.Unmarshal(gBytes, &g) == nil && len(g.Nodes) > 0 {
				flows = append(flows, flowSpec{ID: fid, Graph: g})
			}
		}
	}
	rows.Close()

	if len(flows) == 0 {
		return total
	}

	now := time.Now().UTC()
	claimer := &dbAutomationDedupClaimer{db: d.db}
	executor := &dbAutomationActionExecutor{d: d}

	for _, f := range flows {
		st := ExecuteTransactionFlowBatch(ctx, f.ID, f.Graph, txs, now, false, claimer, executor)
		total.Evaluated += st.Evaluated
		total.SkippedOld += st.SkippedOld
		total.SkippedDedup += st.SkippedDedup
		total.Matched += st.Matched
		total.Executed += st.Executed
		total.Errors += st.Errors
		if st.Executed > 0 || st.Errors > 0 {
			_, _ = d.db.Exec(ctx, `UPDATE fin.automation_flows SET last_run_at = NOW(), updated_at = NOW() WHERE id = $1::uuid`, f.ID)
		}
	}

	if total.Executed > 0 || total.Errors > 0 {
		d.logger.Info("transaction automation flows evaluated",
			"txs", len(txs), "flows", len(flows),
			"matched", total.Matched, "executed", total.Executed,
			"skipped_old", total.SkippedOld, "skipped_dedup", total.SkippedDedup,
			"errors", total.Errors)
	}
	return total
}

type dbAutomationDedupClaimer struct {
	db *pgxpool.Pool
}

func (c *dbAutomationDedupClaimer) Claim(ctx context.Context, flowID string, txID int64, summary string, details map[string]any) (bool, string, error) {
	detBytes, _ := json.Marshal(details)
	var runID string
	err := c.db.QueryRow(ctx, `
		INSERT INTO fin.automation_flow_runs (flow_id, transaction_id, status, summary, details)
		VALUES ($1::uuid, $2, 'executed', $3, $4::jsonb)
		ON CONFLICT (flow_id, transaction_id)
			WHERE transaction_id IS NOT NULL AND status = 'executed'
		DO NOTHING
		RETURNING id::text
	`, flowID, txID, summary, string(detBytes)).Scan(&runID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, runID, nil
}

func (c *dbAutomationDedupClaimer) MarkError(ctx context.Context, runID string, errSummary string, details map[string]any) error {
	detBytes, _ := json.Marshal(details)
	_, err := c.db.Exec(ctx, `
		UPDATE fin.automation_flow_runs
		SET status = 'error',
		    summary = $1,
		    details = $2::jsonb
		WHERE id = $3::uuid
	`, truncateStr(errSummary, 500), string(detBytes), runID)
	return err
}

type dbAutomationActionExecutor struct {
	d *Domain
}

func (e *dbAutomationActionExecutor) ExecuteAction(ctx context.Context, tx AutoTxRecord, act PlannedFlowAction) (string, error) {
	switch act.Kind {
	case "action_sms":
		if e.d.comms == nil {
			return "", errors.New("comms SMS service not initialized")
		}
		phones := e.resolvePhones(ctx, act.Recipients, act.MemberUserIDs)
		if len(phones) == 0 {
			return "", errors.New("no SMS recipient phone numbers configured")
		}
		sent := 0
		for _, phone := range phones {
			if _, err := e.d.comms.Send(ctx, comms.OutboundMessage{
				Channel: comms.ChannelSMS,
				To:      phone,
				Body:    act.Body,
			}); err != nil {
				return "", err
			}
			sent++
		}
		return fmt.Sprintf("sent SMS to %d recipient(s)", sent), nil

	case "action_email":
		if e.d.comms == nil {
			return "", errors.New("comms Email service not initialized")
		}
		emails := e.resolveEmails(ctx, act.Recipients, act.MemberUserIDs)
		if len(emails) == 0 {
			return "", errors.New("no Email recipients configured")
		}
		sent := 0
		for _, addr := range emails {
			if _, err := e.d.comms.Send(ctx, comms.OutboundMessage{
				Channel: comms.ChannelEmail,
				To:      addr,
				Subject: act.Subject,
				Body:    act.Body,
			}); err != nil {
				return "", err
			}
			sent++
		}
		return fmt.Sprintf("sent Email to %d recipient(s)", sent), nil

	case "action_categorize":
		if act.CategoryID == nil || *act.CategoryID <= 0 {
			return "", errors.New("no category selected for Auto-Categorize")
		}
		if act.OnlyUncategorized && tx.CategoryID != nil && *tx.CategoryID > 0 {
			return "skipped categorize (already categorized)", nil
		}
		if _, err := e.d.db.Exec(ctx, `
			UPDATE fin.transactions
			SET category_id = $1, updated_at = NOW()
			WHERE id = $2
		`, *act.CategoryID, tx.ID); err != nil {
			return "", err
		}
		return fmt.Sprintf("categorized as %s", firstNonEmpty(act.CategoryName, fmt.Sprintf("#%d", *act.CategoryID))), nil

	case "action_attach_budget":
		if act.BudgetItemID == nil || *act.BudgetItemID <= 0 {
			return "", errors.New("no budget item selected for Attach to Budget Item")
		}
		monthStart := time.Date(tx.PostedDate.Year(), tx.PostedDate.Month(), 1, 0, 0, 0, 0, time.UTC)
		var lineID int64
		err := e.d.db.QueryRow(ctx, `
			SELECT mbl.id
			FROM fin.monthly_budget_lines mbl
			JOIN fin.monthly_budgets mb ON mb.id = mbl.monthly_budget_id
			WHERE mb.budget_month = $1::date
			  AND mbl.recurring_bill_id = $2
			ORDER BY mbl.id ASC
			LIMIT 1
		`, monthStart.Format("2006-01-02"), *act.BudgetItemID).Scan(&lineID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "no monthly budget sheet line found for month", nil
		}
		if err != nil {
			return "", err
		}
		if _, err := e.d.db.Exec(ctx, `
			INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
			VALUES ($1, $2)
			ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
		`, lineID, tx.ID); err != nil {
			return "", err
		}
		_, _ = e.d.db.Exec(ctx, `
			UPDATE fin.monthly_budget_lines
			SET matched_transaction_id = COALESCE(matched_transaction_id, $1),
			    updated_at = NOW()
			WHERE id = $2
		`, tx.ID, lineID)
		return fmt.Sprintf("attached to budget line #%d", lineID), nil
	}
	return "", nil
}

func (e *dbAutomationActionExecutor) resolvePhones(ctx context.Context, direct []string, memberIDs []string) []string {
	out := append([]string(nil), direct...)
	if len(memberIDs) > 0 && e.d.db != nil {
		rows, err := e.d.db.Query(ctx, `
			SELECT COALESCE(profile->>'phone', '')
			FROM auth.users
			WHERE id::text = ANY($1)
		`, memberIDs)
		if err == nil {
			for rows.Next() {
				var p string
				if rows.Scan(&p) == nil && strings.TrimSpace(p) != "" {
					out = append(out, strings.TrimSpace(p))
				}
			}
			rows.Close()
		}
	}
	return parseRecipientList(out)
}

func (e *dbAutomationActionExecutor) resolveEmails(ctx context.Context, direct []string, memberIDs []string) []string {
	out := append([]string(nil), direct...)
	if len(memberIDs) > 0 && e.d.db != nil {
		rows, err := e.d.db.Query(ctx, `
			SELECT COALESCE(email, '')
			FROM auth.users
			WHERE id::text = ANY($1)
		`, memberIDs)
		if err == nil {
			for rows.Next() {
				var em string
				if rows.Scan(&em) == nil && strings.TrimSpace(em) != "" {
					out = append(out, strings.TrimSpace(em))
				}
			}
			rows.Close()
		}
	}
	return parseRecipientList(out)
}

// ---------------------------------------------------------------------------
// DB Loaders & Surpus Cashflow Bridge
// ---------------------------------------------------------------------------

func (d *Domain) loadAutoTxRecordsByIDs(ctx context.Context, txIDs []int64) ([]AutoTxRecord, error) {
	rows, err := d.db.Query(ctx, `
		SELECT t.id, t.account_id, COALESCE(a.name, ''), COALESCE(a.account_type, ''),
		       t.posted_date, t.amount::float8, COALESCE(t.merchant_name, ''),
		       COALESCE(t.description, ''), t.category_id, COALESCE(c.name, ''),
		       t.is_pending, COALESCE(t.source, '')
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE t.id = ANY($1)
		ORDER BY t.posted_date DESC, t.id DESC
	`, txIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AutoTxRecord
	for rows.Next() {
		var r AutoTxRecord
		if rows.Scan(
			&r.ID, &r.AccountID, &r.AccountName, &r.AccountType,
			&r.PostedDate, &r.Amount, &r.MerchantName, &r.Description,
			&r.CategoryID, &r.CategoryName, &r.IsPending, &r.Source,
		) == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

func (d *Domain) loadRecentAutoTxRecords(ctx context.Context, days int, limit int) ([]AutoTxRecord, error) {
	if days <= 0 {
		days = 30
	}
	if limit <= 0 {
		limit = 250
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days).Format("2006-01-02")
	rows, err := d.db.Query(ctx, `
		SELECT t.id, t.account_id, COALESCE(a.name, ''), COALESCE(a.account_type, ''),
		       t.posted_date, t.amount::float8, COALESCE(t.merchant_name, ''),
		       COALESCE(t.description, ''), t.category_id, COALESCE(c.name, ''),
		       t.is_pending, COALESCE(t.source, '')
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE t.posted_date >= $1::date
		  AND COALESCE(a.is_archived, FALSE) = FALSE
		ORDER BY t.posted_date DESC, t.id DESC
		LIMIT $2
	`, cutoff, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AutoTxRecord
	for rows.Next() {
		var r AutoTxRecord
		if rows.Scan(
			&r.ID, &r.AccountID, &r.AccountName, &r.AccountType,
			&r.PostedDate, &r.Amount, &r.MerchantName, &r.Description,
			&r.CategoryID, &r.CategoryName, &r.IsPending, &r.Source,
		) == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

func convertBudgetFlowToAutomationGraph(g BudgetFlowGraph) AutomationFlowGraph {
	nodes := make([]AutomationFlowNode, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		nodes = append(nodes, AutomationFlowNode{
			ID:       n.ID,
			Kind:     n.Kind,
			Title:    n.Title,
			Subtitle: n.Subtitle,
			X:        n.X,
			Y:        n.Y,
			Enabled:  n.Enabled,
			Config:   n.Config,
		})
	}
	edges := make([]AutomationFlowEdge, 0, len(g.Edges))
	for _, e := range g.Edges {
		edges = append(edges, AutomationFlowEdge{
			ID:     e.ID,
			From:   e.From,
			To:     e.To,
			Label:  e.Label,
			Branch: e.Branch,
		})
	}
	ver := g.Version
	if ver <= 0 {
		ver = 1
	}
	return AutomationFlowGraph{Version: ver, Nodes: nodes, Edges: edges}
}

func convertAutomationToBudgetFlowGraph(g AutomationFlowGraph) BudgetFlowGraph {
	nodes := make([]FlowNode, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		nodes = append(nodes, FlowNode{
			ID:       n.ID,
			Kind:     n.Kind,
			Title:    n.Title,
			Subtitle: n.Subtitle,
			X:        n.X,
			Y:        n.Y,
			Enabled:  n.Enabled,
			Config:   n.Config,
		})
	}
	edges := make([]FlowEdge, 0, len(g.Edges))
	for _, e := range g.Edges {
		edges = append(edges, FlowEdge{
			ID:     e.ID,
			From:   e.From,
			To:     e.To,
			Label:  e.Label,
			Branch: e.Branch,
		})
	}
	ver := g.Version
	if ver <= 0 {
		ver = 1
	}
	return BudgetFlowGraph{Version: ver, Nodes: nodes, Edges: edges}
}

func (d *Domain) flowScopePredicate(alias, hhParam, uidParam string) string {
	return fmt.Sprintf(
		"((%s > 0 AND %s.household_id = %s) OR (%s = 0 AND %s.household_id IS NULL AND (%s = '' OR %s.owner_user_id::text = %s OR %s.owner_user_id IS NULL)))",
		hhParam, alias, hhParam,
		hhParam, alias, uidParam, alias, uidParam, alias,
	)
}

func (d *Domain) ensureDefaultSurplusFlowTab(ctx context.Context, scope HouseholdScope) error {
	var exists bool
	pred := d.flowScopePredicate("f", "$1", "$2")
	_ = d.db.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM fin.automation_flows f
			WHERE `+pred+` AND f.kind = 'surplus_cashflow'
		)
	`, scope.HouseholdID, scope.UserID).Scan(&exists)
	if exists {
		return nil
	}

	_, bgGraph, _, _ := d.loadActiveBudgetFlow(ctx)
	ag := convertBudgetFlowToAutomationGraph(bgGraph)
	gBytes, _ := json.Marshal(ag)
	var hhArg any
	if scope.HouseholdID > 0 {
		hhArg = scope.HouseholdID
	}
	_, err := d.db.Exec(ctx, `
		INSERT INTO fin.automation_flows (
			household_id, owner_user_id, name, description, kind, enabled, locked, graph_json, sort_order
		)
		VALUES ($1, NULLIF($2, '')::uuid, 'Surplus & CC Payoff', 'Live household cashflow, credit card payoff & settlement rules engine', 'surplus_cashflow', TRUE, TRUE, $3::jsonb, 0)
	`, hhArg, scope.UserID, string(gBytes))
	return err
}

func (d *Domain) listAutomationFlows(ctx context.Context, scope HouseholdScope) ([]AutomationFlowDTO, error) {
	if err := d.ensureDefaultSurplusFlowTab(ctx, scope); err != nil {
		return nil, err
	}
	pred := d.flowScopePredicate("f", "$1", "$2")
	rows, err := d.db.Query(ctx, `
		SELECT f.id::text, f.household_id, COALESCE(f.owner_user_id::text, ''),
		       f.name, f.description, f.kind, f.enabled, f.locked,
		       f.graph_json, f.sort_order, f.last_run_at, f.created_at, f.updated_at
		FROM fin.automation_flows f
		WHERE `+pred+`
		ORDER BY f.locked DESC, f.sort_order ASC, f.created_at ASC
	`, scope.HouseholdID, scope.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AutomationFlowDTO, 0)
	for rows.Next() {
		var f AutomationFlowDTO
		var gBytes []byte
		if err := rows.Scan(
			&f.ID, &f.HouseholdID, &f.OwnerUserID,
			&f.Name, &f.Description, &f.Kind, &f.Enabled, &f.Locked,
			&gBytes, &f.SortOrder, &f.LastRunAt, &f.CreatedAt, &f.UpdatedAt,
		); err != nil {
			continue
		}
		_ = json.Unmarshal(gBytes, &f.Graph)
		if f.Graph.Nodes == nil {
			f.Graph.Nodes = []AutomationFlowNode{}
		}
		if f.Graph.Edges == nil {
			f.Graph.Edges = []AutomationFlowEdge{}
		}
		out = append(out, f)
	}
	return out, nil
}

func (d *Domain) loadAutomationFlowByID(ctx context.Context, scope HouseholdScope, flowID string) (*AutomationFlowDTO, error) {
	pred := d.flowScopePredicate("f", "$2", "$3")
	var f AutomationFlowDTO
	var gBytes []byte
	err := d.db.QueryRow(ctx, `
		SELECT f.id::text, f.household_id, COALESCE(f.owner_user_id::text, ''),
		       f.name, f.description, f.kind, f.enabled, f.locked,
		       f.graph_json, f.sort_order, f.last_run_at, f.created_at, f.updated_at
		FROM fin.automation_flows f
		WHERE f.id = $1::uuid AND `+pred+`
	`, flowID, scope.HouseholdID, scope.UserID).Scan(
		&f.ID, &f.HouseholdID, &f.OwnerUserID,
		&f.Name, &f.Description, &f.Kind, &f.Enabled, &f.Locked,
		&gBytes, &f.SortOrder, &f.LastRunAt, &f.CreatedAt, &f.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(gBytes, &f.Graph)
	if f.Graph.Nodes == nil {
		f.Graph.Nodes = []AutomationFlowNode{}
	}
	if f.Graph.Edges == nil {
		f.Graph.Edges = []AutomationFlowEdge{}
	}
	return &f, nil
}

// ---------------------------------------------------------------------------
// HTTP Route Registration & Handlers (/api/flows/*)
// ---------------------------------------------------------------------------

func (d *Domain) registerAutomationFlowRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/flows", d.authWrap(d.handleListAutomationFlows))
	mux.Handle("POST /api/flows", d.authWrap(d.handleCreateAutomationFlow))
	mux.Handle("PUT /api/flows/{id}", d.authWrap(d.handleUpdateAutomationFlow))
	mux.Handle("DELETE /api/flows/{id}", d.authWrap(d.handleDeleteAutomationFlow))
	mux.Handle("POST /api/flows/{id}/test", d.authWrap(d.handleTestAutomationFlow))
	mux.Handle("GET /api/flows/{id}/runs", d.authWrap(d.handleListAutomationFlowRuns))
}

func (d *Domain) handleListAutomationFlows(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	flows, err := d.listAutomationFlows(ctx, scope)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Sync Tab 1 (surplus_cashflow) live graph from fin.budget_flows so edits via legacy /api/budget/flow stay in sync.
	_, liveBG, _, _ := d.loadActiveBudgetFlow(ctx)
	for i := range flows {
		if flows[i].Kind == FlowKindSurplusCashflow && len(liveBG.Nodes) > 0 {
			flows[i].Graph = convertBudgetFlowToAutomationGraph(liveBG)
		}
	}

	// Metadata helpers for palette & inspector dropdowns: categories, budget items, household members, comms status.
	categories := make([]map[string]any, 0)
	if rows, qErr := d.db.Query(ctx, `SELECT id, name, group_name, kind FROM fin.categories ORDER BY sort_order ASC, name ASC`); qErr == nil {
		for rows.Next() {
			var id int64
			var name, grp, kind string
			if rows.Scan(&id, &name, &grp, &kind) == nil {
				categories = append(categories, map[string]any{"id": id, "name": name, "group_name": grp, "kind": kind})
			}
		}
		rows.Close()
	}

	budgetItems := make([]map[string]any, 0)
	if rows, qErr := d.db.Query(ctx, `SELECT id, name, item_kind, expected_amount::float8 FROM fin.recurring_bills WHERE is_active = TRUE ORDER BY name ASC`); qErr == nil {
		for rows.Next() {
			var id int64
			var name, kind string
			var amt float64
			if rows.Scan(&id, &name, &kind, &amt) == nil {
				budgetItems = append(budgetItems, map[string]any{"id": id, "name": name, "item_kind": kind, "expected_amount": amt})
			}
		}
		rows.Close()
	}

	members := make([]map[string]any, 0)
	if scope.HouseholdID > 0 {
		if rows, qErr := d.db.Query(ctx, `
			SELECT u.id::text, COALESCE(u.name, u.email), COALESCE(u.email, ''), COALESCE(u.profile->>'phone', '')
			FROM fin.household_members hm
			JOIN auth.users u ON u.id = hm.user_id
			WHERE hm.household_id = $1 AND hm.status = 'active'
			ORDER BY u.email ASC
		`, scope.HouseholdID); qErr == nil {
			for rows.Next() {
				var uid, name, email, phone string
				if rows.Scan(&uid, &name, &email, &phone) == nil {
					members = append(members, map[string]any{"id": uid, "name": name, "email": email, "phone": phone})
				}
			}
			rows.Close()
		}
	} else if scope.UserID != "" {
		var uid, name, email, phone string
		if d.db.QueryRow(ctx, `SELECT id::text, COALESCE(name, email), COALESCE(email, ''), COALESCE(profile->>'phone', '') FROM auth.users WHERE id = $1::uuid`, scope.UserID).Scan(&uid, &name, &email, &phone) == nil {
			members = append(members, map[string]any{"id": uid, "name": name, "email": email, "phone": phone})
		}
	}

	commsStatus := map[string]string{"sms": "log", "email": "log"}
	if d.comms != nil {
		ps := d.comms.ProviderStatus()
		if v := ps[comms.ChannelSMS]; v != "" {
			commsStatus["sms"] = v
		}
		if v := ps[comms.ChannelEmail]; v != "" {
			commsStatus["email"] = v
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"flows":             flows,
		"categories":        categories,
		"budget_items":      budgetItems,
		"household_members": members,
		"comms_status":      commsStatus,
	})
}

func (d *Domain) handleCreateAutomationFlow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)

	var req struct {
		Name        string               `json:"name"`
		Description string               `json:"description"`
		Template    string               `json:"template"`
		Enabled     *bool                `json:"enabled"`
		Graph       *AutomationFlowGraph `json:"graph"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	if err := d.ensureDefaultSurplusFlowTab(ctx, scope); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	name := strings.TrimSpace(req.Name)
	desc := strings.TrimSpace(req.Description)
	var graph AutomationFlowGraph

	switch strings.ToLower(strings.TrimSpace(req.Template)) {
	case "uncategorized_cc_alert":
		if name == "" {
			name = "Uncategorized CC Alert ($1+)"
		}
		if desc == "" {
			desc = "Alerts via SMS whenever any credit card charge over $1.00 is uncategorized."
		}
		graph = DefaultUncategorizedCCAlertGraph()
	default:
		if name == "" {
			name = "Transaction Automation"
		}
		if req.Graph != nil && len(req.Graph.Nodes) > 0 {
			graph = *req.Graph
		} else {
			graph = DefaultBlankTransactionRuleGraph()
		}
	}
	if graph.Version <= 0 {
		graph.Version = 1
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	var maxSort int
	pred := d.flowScopePredicate("f", "$1", "$2")
	_ = d.db.QueryRow(ctx, `SELECT COALESCE(MAX(f.sort_order), 0) FROM fin.automation_flows f WHERE `+pred, scope.HouseholdID, scope.UserID).Scan(&maxSort)

	var hhArg any
	if scope.HouseholdID > 0 {
		hhArg = scope.HouseholdID
	}
	gBytes, _ := json.Marshal(graph)
	var flowID string
	err := d.db.QueryRow(ctx, `
		INSERT INTO fin.automation_flows (
			household_id, owner_user_id, name, description, kind, enabled, locked, graph_json, sort_order
		)
		VALUES ($1, NULLIF($2, '')::uuid, $3, $4, 'transaction_rule', $5, FALSE, $6::jsonb, $7)
		RETURNING id::text
	`, hhArg, scope.UserID, name, desc, enabled, string(gBytes), maxSort+1).Scan(&flowID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	created, err := d.loadAutomationFlowByID(ctx, scope, flowID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "flow": created})
}

func (d *Domain) handleUpdateAutomationFlow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	flowID := strings.TrimSpace(r.PathValue("id"))
	if flowID == "" {
		writeErr(w, http.StatusBadRequest, "missing flow id")
		return
	}

	existing, err := d.loadAutomationFlowByID(ctx, scope, flowID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "flow not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var req struct {
		Name        *string              `json:"name"`
		Description *string              `json:"description"`
		Enabled     *bool                `json:"enabled"`
		SortOrder   *int                 `json:"sort_order"`
		Graph       *AutomationFlowGraph `json:"graph"`
		Month       string               `json:"month"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	name := existing.Name
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		name = strings.TrimSpace(*req.Name)
	}
	desc := existing.Description
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
	}
	enabled := existing.Enabled
	if req.Enabled != nil && !existing.Locked {
		enabled = *req.Enabled
	}
	sortOrder := existing.SortOrder
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	graph := existing.Graph
	if req.Graph != nil {
		graph = *req.Graph
		if graph.Version <= 0 {
			graph.Version = 1
		}
	}

	gBytes, _ := json.Marshal(graph)
	if _, err := d.db.Exec(ctx, `
		UPDATE fin.automation_flows
		SET name = $1,
		    description = $2,
		    enabled = $3,
		    sort_order = $4,
		    graph_json = $5::jsonb,
		    updated_at = NOW()
		WHERE id = $6::uuid
	`, name, desc, enabled, sortOrder, string(gBytes), flowID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// If this is the locked Surplus & CC Payoff flow, keep fin.budget_flows & live rules in sync!
	if existing.Kind == FlowKindSurplusCashflow && len(graph.Nodes) > 0 {
		bg := convertAutomationToBudgetFlowGraph(graph)
		rules := ExtractRulesFromGraph(bg)
		bgBytes, _ := json.Marshal(bg)
		rulesBytes, _ := json.Marshal(rules)
		_, _ = d.db.Exec(ctx, `
			INSERT INTO fin.budget_flows (slug, name, graph_json, rules_json, is_active, updated_at)
			VALUES ('default', $1, $2::jsonb, $3::jsonb, TRUE, NOW())
			ON CONFLICT (slug) DO UPDATE SET
				name = EXCLUDED.name,
				graph_json = EXCLUDED.graph_json,
				rules_json = EXCLUDED.rules_json,
				is_active = TRUE,
				updated_at = NOW()
		`, name, string(bgBytes), string(rulesBytes))
		d.syncFlowRulesToLiveTables(ctx, rules)
	}

	updated, err := d.loadAutomationFlowByID(ctx, scope, flowID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "flow": updated})
}

func (d *Domain) handleDeleteAutomationFlow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	flowID := strings.TrimSpace(r.PathValue("id"))
	if flowID == "" {
		writeErr(w, http.StatusBadRequest, "missing flow id")
		return
	}

	existing, err := d.loadAutomationFlowByID(ctx, scope, flowID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "flow not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing.Locked || existing.Kind == FlowKindSurplusCashflow {
		writeErr(w, http.StatusBadRequest, "locked Surplus & CC Payoff flow cannot be deleted")
		return
	}

	if _, err := d.db.Exec(ctx, `DELETE FROM fin.automation_flows WHERE id = $1::uuid`, flowID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_id": flowID})
}

func (d *Domain) handleTestAutomationFlow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	flowID := strings.TrimSpace(r.PathValue("id"))
	if flowID == "" {
		writeErr(w, http.StatusBadRequest, "missing flow id")
		return
	}

	flow, err := d.loadAutomationFlowByID(ctx, scope, flowID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "flow not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	var req struct {
		Graph *AutomationFlowGraph `json:"graph"`
		Days  int                  `json:"days"`
	}
	_ = decodeJSON(r, &req)
	days := req.Days
	if days <= 0 || days > 90 {
		days = 30
	}

	graph := flow.Graph
	if req.Graph != nil && len(req.Graph.Nodes) > 0 {
		graph = *req.Graph
	}

	if flow.Kind == FlowKindSurplusCashflow {
		monthStr, inputs, mErr := d.gatherLiveFlowInputs(ctx, "")
		if mErr != nil {
			writeErr(w, http.StatusInternalServerError, mErr.Error())
			return
		}
		eval := EvaluateBudgetFlow(convertAutomationToBudgetFlowGraph(graph), inputs)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"dry_run":    true,
			"kind":       flow.Kind,
			"month":      monthStr,
			"evaluation": eval,
		})
		return
	}

	txs, err := d.loadRecentAutoTxRecords(ctx, days, 300)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	stats := ExecuteTransactionFlowBatch(ctx, flow.ID, graph, txs, time.Now().UTC(), true, nil, nil)

	// Sort previews newest first and cap to 50 for crisp UI display.
	sort.SliceStable(stats.Previews, func(i, j int) bool {
		return stats.Previews[i].PostedDate > stats.Previews[j].PostedDate
	})
	previews := stats.Previews
	if len(previews) > 50 {
		previews = previews[:50]
	}

	summary := fmt.Sprintf("Dry run (last %d days): %d/%d transactions matched (no real SMS/emails sent)", days, stats.Matched, stats.Evaluated)
	detBytes, _ := json.Marshal(map[string]any{
		"days":      days,
		"evaluated": stats.Evaluated,
		"matched":   stats.Matched,
		"dry_run":   true,
	})
	_, _ = d.db.Exec(ctx, `
		INSERT INTO fin.automation_flow_runs (flow_id, transaction_id, status, summary, details)
		VALUES ($1::uuid, NULL, 'dry_run', $2, $3::jsonb)
	`, flow.ID, summary, string(detBytes))

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"dry_run":   true,
		"kind":      flow.Kind,
		"days":      days,
		"evaluated": stats.Evaluated,
		"matched":   stats.Matched,
		"summary":   summary,
		"matches":   previews,
	})
}

func (d *Domain) handleListAutomationFlowRuns(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := d.resolveUserHouseholdScope(ctx)
	flowID := strings.TrimSpace(r.PathValue("id"))
	if flowID == "" {
		writeErr(w, http.StatusBadRequest, "missing flow id")
		return
	}

	if _, err := d.loadAutomationFlowByID(ctx, scope, flowID); errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "flow not found")
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	rows, err := d.db.Query(ctx, `
		SELECT r.id::text, r.flow_id::text, r.transaction_id, r.status, r.summary,
		       r.details, r.created_at,
		       COALESCE(t.merchant_name, t.description, ''),
		       COALESCE(a.name, ''),
		       t.amount::float8,
		       COALESCE(TO_CHAR(t.posted_date, 'YYYY-MM-DD'), '')
		FROM fin.automation_flow_runs r
		LEFT JOIN fin.transactions t ON t.id = r.transaction_id
		LEFT JOIN fin.accounts a ON a.id = t.account_id
		WHERE r.flow_id = $1::uuid
		ORDER BY r.created_at DESC
		LIMIT 60
	`, flowID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	runs := make([]AutomationFlowRunDTO, 0)
	for rows.Next() {
		var run AutomationFlowRunDTO
		var detBytes []byte
		if err := rows.Scan(
			&run.ID, &run.FlowID, &run.TransactionID, &run.Status, &run.Summary,
			&detBytes, &run.CreatedAt, &run.MerchantName, &run.AccountName,
			&run.Amount, &run.PostedDate,
		); err != nil {
			continue
		}
		_ = json.Unmarshal(detBytes, &run.Details)
		if run.Details == nil {
			run.Details = map[string]any{}
		}
		runs = append(runs, run)
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}
