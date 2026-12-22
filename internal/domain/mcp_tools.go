package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jaymart1983/modular-web-app-platform/pkg/db"
	"github.com/jaymart1983/modular-web-app-platform/pkg/mcp"
)

const (
	mcpAppMIMEType      = "text/html;profile=mcp-app"
	mcpUIDashboardURI   = "ui://budget/dashboard"
	mcpUIBillsURI       = "ui://budget/bills"
	mcpUIDebtPlannerURI = "ui://budget/debt-planner"
	mcpGuideResourceURI = "budget://guide"
)

// Guardrail regex blocking DDL/DML and restricted auth/secret/platform schema references in query_ledger_sql.
var mcpForbiddenSQLRe = regexp.MustCompile(
	`(?i)\b(insert|update|delete|drop|alter|create|truncate|grant|revoke|copy|call|do|execute|set\s+role|` +
		`reset\s+role|pg_read_file|pg_ls_dir|lo_import|lo_export)\b|\bauth\s*\.|\bplatform\s*\.|\bkv_settings\b|` +
		`\bgmail_connections\b|\bintake_documents\b`,
)

var mcpRegexHintRe = regexp.MustCompile(`[|^$*+?\[\]()]|\\[dwsb]`)

const mcpServerInstructions = `You are connected to the household Budget Management MCP server (PostgreSQL 16 + SimpleFIN bank sync).
Budget uses a zero-based, 1-month-ahead household workflow anchored on checking accounts:
- End-of-Month Projected Surplus = Checking Balance - Remaining This Month (unpaid bills + remaining variable buckets) + 1st-of-Month Paychecks - Next Month Budget.
- Call get_app_guide (or read budget://guide) whenever you need the full schema, active account short codes (e.g. WF-J, WF-CC), categories, scenarios, or workflow rules.

Read & Calculator Tools (read scope):
- get_financial_overview (MCP App: ui://budget/dashboard): Net worth, assets, liabilities, monthly cash flow, known outgoing floor, and active accounts.
- get_monthly_obligations (MCP App: ui://budget/bills): Interactive monthly bills checklist with per-account remaining cash needed and annual sinking funds.
- get_this_month_budget / get_monthly_budget_surplus: V2 This Month sheet with checking-only End-of-Month Projected Surplus, Variable Buckets with pace, Recurring Bills with drift flags, Discretionary spending, and Alternate Budgets.
- simulate_debt_payoff (MCP App: ui://budget/debt-planner): Live Debt Avalanche vs. Snowball planner populated from active liability accounts.
- simulate_mortgage: Mortgage P&I, escrow, PMI (78% LTV drop-off), and extra-principal calculator.
- get_income_and_tax_summary / get_tax_estimate: Live Federal Form 1040 + Idaho/Utah state tax estimate, Standard vs. Itemized, W-4 tuning, paystubs, and applied tax strategies.
- get_scenarios_and_retirement / get_retirement_plan_and_goals: What-If scenarios, income sources, inflation-adjusted retirement projections, and goal statement history.
- list_accounts, query_transactions, get_spending_breakdown, search_receipt_items, get_recurring_and_bill_creep, query_ledger_sql.

Write Tools (write scope):
- create_account (add real_estate homes, paid-off vehicle cars/trailers, or manual accounts into Net Worth).
- update_account (rename, change short code, set APR/credit limit/balance/value, or hide/unhide via is_active).
- upsert_recurring_bill, mark_bill_paid, update_transaction, create_categorization_rule, update_category_budget.
- ingest_receipt (deduped via source_photo_ref), ingest_bill_statement (deduped via source_ref), log_ai_insight, create_scenario_draft, propose_tax_strategy.

Interactive Visuals:
- Hosts supporting MCP Apps automatically render ui://budget/dashboard, ui://budget/bills, and ui://budget/debt-planner inline.
- If your host does not render ui:// MCP App iframes directly, generate a clean interactive HTML/Canvas visual from the returned JSON when the user wants to explore or interact with their numbers.`

const mcpAppGuideMarkdown = `# Household Budget Management — MCP Operating Guide

You are connected directly to a self-hosted Household Budget Management ledger (PostgreSQL 16 + SimpleFIN bank sync).
Budget follows a **zero-based, 1-month-ahead** workflow anchored on checking accounts so every dollar has a job and next month is funded before it begins.

## 1. Core Concepts & Data Model
- **Zero-Based 1-Month-Ahead Surplus (` + "`fin.monthly_budgets`" + ` + ` + "`fin.monthly_budget_lines`" + `):**
  - End-of-Month Projected Surplus = ` + "`Checking Balance - Remaining This Month + 1st-of-Month Paychecks - Next Month Budget`" + `.
  - Only checking accounts count toward the liquid buffer in the surplus formula (savings/investments stay protected).
- **Accounts (` + "`fin.accounts`" + ` / ` + "`fin.v_account_summary`" + `):**
  - Each account has a human-friendly ` + "`name`" + ` and uppercase short ` + "`code`" + ` (for example ` + "`WF-J`" + ` for Wells Fargo Joint Checking, ` + "`WF-CC`" + ` for Wells Fargo Credit Card, ` + "`PENNYMAC`" + `, ` + "`SOFI-STUD`" + `, etc.).
  - Accounts with ` + "`is_active = FALSE`" + ` are **hidden/ignored** (e.g., old employer 401(k)s from SimpleFIN). All summary/ledger/dashboard queries exclude them.
  - Asset types: ` + "`checking`" + `, ` + "`savings`" + `, ` + "`cash`" + `, ` + "`investment`" + `, ` + "`retirement`" + `, ` + "`real_estate`" + `, ` + "`vehicle`" + `, ` + "`other`" + `. Liability types: ` + "`credit_card`" + `, ` + "`mortgage`" + `, ` + "`loan`" + `.
- **Known Monthly Outgoing & Sinking Funds (` + "`fin.recurring_bills`" + ` + ` + "`fin.recurring_bill_occurrences`" + `):**
  - Tracks every predictable recurring bill (cadence ` + "`monthly`" + `, ` + "`annual`" + `, ` + "`quarterly`" + `, ` + "`semi_annual`" + `, ` + "`weekly`" + `), paying account (` + "`account_label`" + `), expected vs. actual paid amount, and per-month paid status.
  - Annual/periodic bills are prorated into a **monthly sinking-fund floor**.
- **Transactions & Rules (` + "`fin.transactions`" + ` / ` + "`fin.v_transactions_enriched`" + ` / ` + "`fin.categorization_rules`" + `):**
  - Bank/card transactions synced from SimpleFIN or CSV/OFX. Credit-card payments and internal moves are flagged ` + "`is_transfer = TRUE`" + ` so they never inflate spending.
- **Receipts (` + "`fin.receipts`" + ` + ` + "`fin.receipt_items`" + ` / ` + "`fin.v_receipt_items_enriched`" + `):**
  - Granular SKU-level grocery/Costco receipt items ingested via ` + "`ingest_receipt`" + `, auto-matched to bank transactions (±4 days).
- **Income, Taxes, Scenarios & Retirement:**
  - Paystub breakdowns, Federal Form 1040 + Idaho/Utah state tax estimator, What-If scenarios, Mortgage Amortization (78% LTV PMI auto-drop), Retirement projections, and Debt Avalanche vs. Snowball planner.

## 2. Tool Directory
### Read & Interactive Visual Tools
- ` + "`get_app_guide`" + ` — Returns this handbook plus live active accounts, categories, and scenarios.
- ` + "`get_financial_overview`" + ` *(UI: ` + "`ui://budget/dashboard`" + `)* — Net worth, assets, liabilities, monthly cash flow, known outgoing floor, and active accounts.
- ` + "`get_monthly_obligations`" + ` *(UI: ` + "`ui://budget/bills`" + `)* — Interactive monthly bills checklist, paid/remaining cash needed per account, and annual sinking funds.
- ` + "`get_this_month_budget`" + ` / ` + "`get_monthly_budget_surplus`" + ` — Checking-only End-of-Month Projected Surplus, Variable Buckets with pace, Recurring Bills, Discretionary spending, and Alternate Budgets.
- ` + "`simulate_debt_payoff`" + ` *(UI: ` + "`ui://budget/debt-planner`" + `)* — Interactive Debt Avalanche vs. Snowball planner preloaded with live household debts.
- ` + "`simulate_mortgage`" + ` — Mortgage P&I, escrow, PMI with 78% LTV drop-off, and extra-principal savings calculator.
- ` + "`get_income_and_tax_summary`" + ` / ` + "`get_tax_estimate`" + ` — Live income sources, paystubs, Federal Form 1040 + ID/UT tax estimate, and active strategies.
- ` + "`get_scenarios_and_retirement`" + ` / ` + "`get_retirement_plan_and_goals`" + ` — What-If scenarios, retirement projections, and goal statement history.
- ` + "`list_accounts`" + `, ` + "`query_transactions`" + `, ` + "`get_spending_breakdown`" + `, ` + "`search_receipt_items`" + `, ` + "`get_recurring_and_bill_creep`" + `, ` + "`query_ledger_sql`" + `.

### Write & Action Tools (require ` + "`write`" + ` scope)
- ` + "`create_account`" + `, ` + "`update_account`" + `, ` + "`upsert_recurring_bill`" + `, ` + "`mark_bill_paid`" + `, ` + "`update_transaction`" + `, ` + "`create_categorization_rule`" + `, ` + "`update_category_budget`" + `, ` + "`ingest_receipt`" + `, ` + "`ingest_bill_statement`" + `, ` + "`log_ai_insight`" + `, ` + "`create_scenario_draft`" + `, ` + "`propose_tax_strategy`" + `.

## 3. Interactive Visual UI Guidance
- On MCP hosts supporting **MCP Apps** (` + "`io.modelcontextprotocol/ui`" + `), calling ` + "`get_financial_overview`" + `, ` + "`get_monthly_obligations`" + `, or ` + "`simulate_debt_payoff`" + ` automatically renders an interactive UI panel alongside chat.
- Never fabricate balances or transaction amounts; always query the live tools first and quote exact numbers.
`

// RegisterMCP configures MCP server metadata, ui:// MCP App resources, and all Budget read/write tools.
func (d *Domain) RegisterMCP() {
	if d.mcp == nil {
		return
	}

	displayName := "Budget"
	origin := ""
	if d.cfg != nil {
		if n := strings.TrimSpace(d.cfg.AppName); n != "" {
			displayName = n
		}
		origin = strings.TrimRight(strings.TrimSpace(d.cfg.PublicOrigin), "/")
	}

	d.mcp.SetServerInfo(mcp.ServerInfo{
		Name:        displayName,
		Title:       displayName,
		Version:     "2.0.0",
		Description: "Household budget, zero-based 1-month-ahead cashflow, monthly bills, income, taxes, retirement, and net worth.",
		WebsiteURL:  origin,
		Icons: []mcp.Icon{
			{Src: origin + "/icons/icon-512.png", MIMEType: "image/png", Sizes: []string{"512x512"}},
			{Src: origin + "/icons/icon.svg", MIMEType: "image/svg+xml", Sizes: []string{"any"}},
			{Src: origin + "/icons/icon-192.png", MIMEType: "image/png", Sizes: []string{"192x192"}},
		},
		Instructions: mcpServerInstructions,
	})

	d.registerMCPResources()
	d.registerMCPReadTools()
	d.registerMCPWriteTools()
}

func (d *Domain) registerMCPResources() {
	d.mcp.RegisterResource(mcp.ResourceDefinition{
		URI:         mcpGuideResourceURI,
		Name:        "budget-app-guide",
		Title:       "Household Budget Management Handbook",
		Description: "Complete operating guide explaining accounts, short codes, zero-based 1-month-ahead workflow, monthly outgoing bills, SQL views, and all MCP tools.",
		MIMEType:    "text/markdown",
		Read: func(_ context.Context, _ *mcp.Principal) (string, error) {
			return mcpAppGuideMarkdown, nil
		},
	})

	d.mcp.RegisterResource(mcp.ResourceDefinition{
		URI:         mcpUIDashboardURI,
		Name:        "budget-dashboard-ui",
		Title:       "Household Financial Overview",
		Description: "Interactive MCP App dashboard displaying Net Worth, Liquid Cash, Known Monthly Bills, Cash Flow, and Active Accounts.",
		MIMEType:    mcpAppMIMEType,
		Meta:        map[string]any{"ui": map[string]any{"prefersBorder": true}},
		Read: func(_ context.Context, _ *mcp.Principal) (string, error) {
			return renderMCPDashboardHTML(), nil
		},
	})

	d.mcp.RegisterResource(mcp.ResourceDefinition{
		URI:         mcpUIBillsURI,
		Name:        "budget-bills-ui",
		Title:       "Interactive Monthly Bills Checklist",
		Description: "Interactive MCP App checklist where users can click checkboxes to mark recurring bills paid live via mark_bill_paid and see per-account Remaining Cash Needed.",
		MIMEType:    mcpAppMIMEType,
		Meta:        map[string]any{"ui": map[string]any{"prefersBorder": true}},
		Read: func(_ context.Context, _ *mcp.Principal) (string, error) {
			return renderMCPBillsHTML(), nil
		},
	})

	d.mcp.RegisterResource(mcp.ResourceDefinition{
		URI:         mcpUIDebtPlannerURI,
		Name:        "budget-debt-planner-ui",
		Title:       "Interactive Debt Avalanche vs Snowball Planner",
		Description: "Interactive MCP App debt payoff simulator pre-loaded with live household liabilities, extra-payment slider, and Avalanche vs. Snowball toggle.",
		MIMEType:    mcpAppMIMEType,
		Meta:        map[string]any{"ui": map[string]any{"prefersBorder": true}},
		Read: func(_ context.Context, _ *mcp.Principal) (string, error) {
			return renderMCPDebtPlannerHTML(), nil
		},
	})
}

func (d *Domain) auditMCPCall(ctx context.Context, principal *mcp.Principal, toolName string, started time.Time, err error) {
	durMs := int(time.Since(started).Milliseconds())
	status := "ok"
	errMsg := ""
	if err != nil {
		status = "error"
		errMsg = err.Error()
		if len(errMsg) > 500 {
			errMsg = errMsg[:500]
		}
	}
	var uid any
	clientID := ""
	authKind := "oauth"
	if principal != nil {
		if strings.TrimSpace(principal.UserID) != "" {
			uid = strings.TrimSpace(principal.UserID)
		}
		clientID = principal.ClientID
		if principal.TokenKind != "" {
			authKind = principal.TokenKind
		}
	}
	_, execErr := d.db.Exec(ctx, `
		INSERT INTO ops.mcp_calls (tool_name, user_id, client_id, auth_kind, status, duration_ms, error_message)
		VALUES ($1, $2::uuid, $3, $4, $5, $6, $7)
	`, toolName, uid, clientID, authKind, status, durMs, errMsg)
	if execErr != nil && d.logger != nil {
		d.logger.Warn("mcp audit write failed", "tool", toolName, "err", execErr)
	}
}

func mcpToolJSONResult(payload any, withStructured bool) (*mcp.ToolResult, error) {
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, err
	}
	res := &mcp.ToolResult{
		Content: []mcp.ContentBlock{{Type: "text", Text: string(b)}},
	}
	if withStructured {
		res.StructuredContent = payload
	}
	return res, nil
}

func mcpDecodeArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func mcpNextMonthStart(ms time.Time) time.Time {
	return time.Date(ms.Year(), ms.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

func mcpDateAddMonths(start time.Time, months int) time.Time {
	totalMonths := start.Year()*12 + int(start.Month()-1) + months
	y := totalMonths / 12
	m := time.Month((totalMonths % 12) + 1)
	if m <= 0 {
		y--
		m += 12
	}
	// Clamp day to month end.
	firstNext := time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
	lastDay := firstNext.AddDate(0, 0, -1).Day()
	day := start.Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
}

func mcpDaysInMonth(t time.Time) int {
	return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func mcpWrapTool(d *Domain, name string, structured bool, fn func(ctx context.Context, principal *mcp.Principal, args json.RawMessage) (any, error)) func(context.Context, *mcp.Principal, json.RawMessage) (any, error) {
	return func(ctx context.Context, principal *mcp.Principal, args json.RawMessage) (any, error) {
		started := time.Now()
		res, err := fn(ctx, principal, args)
		d.auditMCPCall(ctx, principal, name, started, err)
		if err != nil {
			return nil, err
		}
		return mcpToolJSONResult(res, structured)
	}
}

// ---------------------------------------------------------------------------
// Read Tools Registration
// ---------------------------------------------------------------------------

func (d *Domain) registerMCPReadTools() {
	// 1. get_app_guide
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_app_guide",
		Description:   "Return the full operating handbook for this Household Budget Management app plus live active account short codes, categories, bill counts, scenarios, and available interactive MCP Apps.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
		Handler: mcpWrapTool(d, "get_app_guide", false, func(ctx context.Context, _ *mcp.Principal, _ json.RawMessage) (any, error) {
			activeAccounts, err := queryRowsMaps(ctx, d.db, `
				SELECT a.id, a.code, a.name, COALESCE(i.name, 'Manual') AS institution_name,
				       a.account_type, a.current_balance, a.interest_rate, a.is_asset, a.include_in_net_worth
				FROM fin.accounts a
				LEFT JOIN fin.institutions i ON i.id = a.institution_id
				WHERE a.is_active = TRUE
				ORDER BY a.is_asset DESC, a.account_type, a.name
			`)
			if err != nil {
				return nil, err
			}
			var hiddenCnt int64
			_ = d.db.QueryRow(ctx, `SELECT COUNT(*) FROM fin.accounts WHERE is_active = FALSE`).Scan(&hiddenCnt)

			categories, err := queryRowsMaps(ctx, d.db, `
				SELECT id, name, group_name, kind, monthly_target
				FROM fin.categories
				WHERE is_active = TRUE
				ORDER BY sort_order, name
			`)
			if err != nil {
				return nil, err
			}

			scenarios, err := queryRowsMaps(ctx, d.db, `
				SELECT id, name, is_baseline, monthly_net_income
				FROM fin.budget_scenarios
				ORDER BY is_baseline DESC, name
			`)
			if err != nil {
				return nil, err
			}

			appURL := ""
			if d.cfg != nil {
				appURL = d.cfg.PublicOrigin
			}
			return map[string]any{
				"app_url":        appURL,
				"guide_markdown": mcpAppGuideMarkdown,
				"interactive_mcp_apps": map[string]any{
					"dashboard":       map[string]any{"uri": mcpUIDashboardURI, "tool": "get_financial_overview"},
					"bills_checklist": map[string]any{"uri": mcpUIBillsURI, "tool": "get_monthly_obligations"},
					"debt_planner":    map[string]any{"uri": mcpUIDebtPlannerURI, "tool": "simulate_debt_payoff"},
				},
				"live_context": map[string]any{
					"active_accounts":       activeAccounts,
					"hidden_accounts_count": hiddenCnt,
					"categories":            categories,
					"scenarios":             scenarios,
				},
			}, nil
		}),
	})

	// 2. get_financial_overview (MCP App: ui://budget/dashboard)
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_financial_overview",
		Description:   "Return complete household net worth (assets, liabilities, liquid cash, investments, credit cards, mortgage/loans), current month cash flow, known monthly outgoing floor, annual sinking funds, active accounts, and monthly/annual savings capability. Renders interactive dashboard UI on MCP Apps hosts.",
		RequiredScope: mcp.ScopeRead,
		Meta:          map[string]any{"ui": map[string]any{"resourceUri": mcpUIDashboardURI}},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"month": map[string]any{"type": "string", "description": "Optional budget month in YYYY-MM format (defaults to current month)."},
			},
		},
		Handler: mcpWrapTool(d, "get_financial_overview", true, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Month string `json:"month"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			ms := parseMonthStart(in.Month)
			me := mcpNextMonthStart(ms)

			accounts, err := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.v_account_summary ORDER BY is_asset DESC, name`)
			if err != nil {
				return nil, err
			}
			var hiddenCnt int64
			_ = d.db.QueryRow(ctx, `SELECT COUNT(*) FROM fin.accounts WHERE is_active = FALSE`).Scan(&hiddenCnt)

			var assets, liabilities, liquid, investments, propVehicles, ccDebt, loans float64
			for _, a := range accounts {
				bal := toFloat(a["current_balance"])
				isAsset := toBool(a["is_asset"])
				inclNW := toBool(a["include_in_net_worth"])
				atype := toString(a["account_type"])
				if isAsset && inclNW {
					assets += bal
				}
				if !isAsset && inclNW {
					liabilities += math.Abs(bal)
				}
				switch atype {
				case "checking", "savings", "cash":
					liquid += bal
				case "investment", "retirement":
					investments += bal
				case "real_estate", "vehicle":
					propVehicles += bal
				case "credit_card":
					ccDebt += math.Abs(bal)
				case "mortgage", "loan":
					loans += math.Abs(bal)
				}
			}

			var inflow, spending float64
			_ = d.db.QueryRow(ctx, `
				SELECT
					COALESCE(SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END), 0)::float8 AS inflow,
					COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0)::float8 AS spending
				FROM fin.transactions t
				JOIN fin.accounts a ON a.id = t.account_id
				WHERE a.is_active = TRUE
				  AND t.posted_date >= $1 AND t.posted_date < $2
				  AND t.is_transfer = FALSE
			`, ms, me).Scan(&inflow, &spending)

			bills, err := queryRowsMaps(ctx, d.db, `
				SELECT
					rb.cadence,
					COALESCE(NULLIF(rb.account_label, ''), a.code, 'Unassigned') AS account_label,
					COALESCE(occ.expected_amount, rb.expected_amount) AS expected_amount,
					occ.actual_amount,
					COALESCE(occ.is_paid, FALSE) AS is_paid
				FROM fin.recurring_bills rb
				LEFT JOIN fin.accounts a ON a.id = rb.account_id
				LEFT JOIN fin.recurring_bill_occurrences occ
					ON occ.recurring_bill_id = rb.id AND occ.budget_month = $1
				WHERE rb.is_active = TRUE
			`, ms)
			if err != nil {
				return nil, err
			}
			var mBills, aBills []map[string]any
			for _, b := range bills {
				if toString(b["cadence"]) == "monthly" {
					mBills = append(mBills, b)
				} else {
					aBills = append(aBills, b)
				}
			}
			outgoing := mcpComputeMonthlyOutgoingSummary(mBills, aBills)

			return map[string]any{
				"month": ms.Format("2006-01"),
				"net_worth": map[string]any{
					"total":                 round2(assets - liabilities),
					"assets":                round2(assets),
					"liabilities":           round2(liabilities),
					"liquid_cash":           round2(liquid),
					"investments":           round2(investments),
					"property_and_vehicles": round2(propVehicles),
					"credit_card_debt":      round2(ccDebt),
					"loans_and_mortgage":    round2(loans),
				},
				"accounts":              accounts,
				"hidden_accounts_count": hiddenCnt,
				"month_cash_flow": map[string]any{
					"inflow":   round2(inflow),
					"spending": round2(spending),
					"net":      round2(inflow - spending),
				},
				"monthly_outgoing": outgoing,
			}, nil
		}),
	})

	// 3. get_monthly_obligations (MCP App: ui://budget/bills)
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_monthly_obligations",
		Description:   "Return the full monthly recurring bills checklist (expected, actual, paid status, due day), per-account Paid/Remaining cash-needed rollup, and annual sinking funds for a month (YYYY-MM). Renders interactive checkable bills UI on MCP Apps hosts.",
		RequiredScope: mcp.ScopeRead,
		Meta:          map[string]any{"ui": map[string]any{"resourceUri": mcpUIBillsURI}},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"month": map[string]any{"type": "string", "description": "Optional budget month in YYYY-MM format (defaults to current month)."},
			},
		},
		Handler: mcpWrapTool(d, "get_monthly_obligations", true, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Month string `json:"month"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			ms := parseMonthStart(in.Month)
			rows, err := queryRowsMaps(ctx, d.db, `
				SELECT
					rb.id, rb.name, rb.cadence, rb.due_day, rb.renewal_date,
					COALESCE(NULLIF(rb.account_label, ''), a.code, 'Unassigned') AS account_label,
					COALESCE(occ.expected_amount, rb.expected_amount) AS expected_amount,
					occ.actual_amount,
					COALESCE(occ.is_paid, FALSE) AS is_paid,
					occ.paid_date,
					rb.notes
				FROM fin.recurring_bills rb
				LEFT JOIN fin.accounts a ON a.id = rb.account_id
				LEFT JOIN fin.recurring_bill_occurrences occ
					ON occ.recurring_bill_id = rb.id AND occ.budget_month = $1
				WHERE rb.is_active = TRUE
				ORDER BY rb.sort_order, rb.due_day NULLS LAST, rb.name
			`, ms)
			if err != nil {
				return nil, err
			}
			mBills := make([]map[string]any, 0)
			aBills := make([]map[string]any, 0)
			for _, r := range rows {
				if toString(r["cadence"]) == "monthly" {
					mBills = append(mBills, r)
				} else {
					aBills = append(aBills, r)
				}
			}
			summary := mcpComputeMonthlyOutgoingSummary(mBills, aBills)
			return map[string]any{
				"month":                ms.Format("2006-01"),
				"summary":              summary,
				"monthly_bills":        mBills,
				"annual_sinking_funds": aBills,
			}, nil
		}),
	})

	// 4 & 5. get_this_month_budget + get_monthly_budget_surplus
	thisMonthBudgetHandler := func(toolName string) func(context.Context, *mcp.Principal, json.RawMessage) (any, error) {
		return mcpWrapTool(d, toolName, false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Month string `json:"month"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			ms := parseMonthStart(in.Month)
			monthData, err := d.mcpBuildThisMonthBudget(ctx, ms)
			if err != nil {
				return nil, err
			}
			alts, err := queryRowsMaps(ctx, d.db, `
				SELECT ab.*,
					COALESCE((SELECT COUNT(*) FROM fin.alternate_budget_items abi WHERE abi.alternate_budget_id = ab.id AND abi.is_enabled = TRUE), 0) AS enabled_item_count
				FROM fin.alternate_budgets ab
				WHERE ab.is_archived = FALSE
				ORDER BY ab.sort_order ASC, ab.id ASC
			`)
			if err != nil {
				alts = []map[string]any{}
			}
			return map[string]any{
				"monthly_budget": monthData,
				"alternates":     alts,
			}, nil
		})
	}
	thisMonthSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"month": map[string]any{"type": "string", "description": "Optional budget month in YYYY-MM format (defaults to current month)."},
		},
	}
	thisMonthDesc := "Return the V2 This Month zero-based budget sheet including the checking-only End-of-Month Projected Surplus equation (Checking Balance - Remaining This Month + 1st Paychecks - Next Month Budget), Variable Buckets with pace, Recurring Bills with price-drift flags, Discretionary spending, and Alternate Budgets."

	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_this_month_budget",
		Description:   thisMonthDesc,
		RequiredScope: mcp.ScopeRead,
		InputSchema:   thisMonthSchema,
		Handler:       thisMonthBudgetHandler("get_this_month_budget"),
	})
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_monthly_budget_surplus",
		Description:   thisMonthDesc,
		RequiredScope: mcp.ScopeRead,
		InputSchema:   thisMonthSchema,
		Handler:       thisMonthBudgetHandler("get_monthly_budget_surplus"),
	})

	// 6. list_accounts
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "list_accounts",
		Description:   "List household accounts (active by default, or include_hidden=true to inspect hidden/ignored SimpleFIN accounts) along with investment holdings.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"include_hidden": map[string]any{"type": "boolean", "description": "Set true to include hidden/inactive accounts."},
			},
		},
		Handler: mcpWrapTool(d, "list_accounts", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				IncludeHidden bool `json:"include_hidden"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			where := "a.is_active = TRUE"
			if in.IncludeHidden {
				where = "1=1"
			}
			accts, err := queryRowsMaps(ctx, d.db, `
				SELECT a.id, a.code, a.name, COALESCE(i.name, 'Manual') AS institution_name,
				       a.account_type, a.currency, a.current_balance, a.available_balance,
				       a.credit_limit, a.interest_rate, a.is_asset, a.include_in_net_worth,
				       a.is_active, (a.external_id IS NOT NULL) AS synced_via_simplefin,
				       a.last_synced_at, a.notes
				FROM fin.accounts a
				LEFT JOIN fin.institutions i ON i.id = a.institution_id
				WHERE `+where+`
				ORDER BY a.is_active DESC, a.is_asset DESC, a.account_type, a.name
			`)
			if err != nil {
				return nil, err
			}
			holdings, err := queryRowsMaps(ctx, d.db, `
				SELECT h.account_id, a.code AS account_code, h.symbol, h.description,
				       h.shares, h.cost_basis, h.market_value, h.as_of_date
				FROM fin.holdings h
				JOIN fin.accounts a ON a.id = h.account_id
				WHERE a.is_active = TRUE
				ORDER BY h.market_value DESC
			`)
			if err != nil {
				return nil, err
			}
			return map[string]any{"accounts": accts, "holdings": holdings}, nil
		}),
	})

	// 7. query_transactions
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "query_transactions",
		Description:   "Search and filter household bank/card/investment/loan transactions by query text, account code/name, category, start_date (YYYY-MM-DD), end_date (YYYY-MM-DD), or min_amount.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"q":                 map[string]any{"type": "string", "description": "Search merchant, description, or notes."},
				"account":           map[string]any{"type": "string", "description": "Filter by account code or name substring."},
				"category":          map[string]any{"type": "string", "description": "Filter by category name substring."},
				"start_date":        map[string]any{"type": "string", "description": "Inclusive start posted_date (YYYY-MM-DD)."},
				"end_date":          map[string]any{"type": "string", "description": "Inclusive end posted_date (YYYY-MM-DD)."},
				"min_amount":        map[string]any{"type": "number", "description": "Optional minimum absolute transaction amount."},
				"include_transfers": map[string]any{"type": "boolean", "description": "Include internal transfers and credit card payments (default false)."},
				"limit":             map[string]any{"type": "integer", "description": "Max rows to return (1-250, default 100)."},
			},
		},
		Handler: mcpWrapTool(d, "query_transactions", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Q                string   `json:"q"`
				Account          string   `json:"account"`
				Category         string   `json:"category"`
				StartDate        string   `json:"start_date"`
				EndDate          string   `json:"end_date"`
				MinAmount        *float64 `json:"min_amount"`
				IncludeTransfers bool     `json:"include_transfers"`
				Limit            int      `json:"limit"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			clauses := []string{"1=1"}
			args := make([]any, 0, 8)
			addArg := func(v any) string {
				args = append(args, v)
				return fmt.Sprintf("$%d", len(args))
			}

			if !in.IncludeTransfers {
				clauses = append(clauses, "is_transfer = FALSE")
			}
			if q := strings.TrimSpace(in.Q); q != "" {
				p := addArg("%" + q + "%")
				clauses = append(clauses, fmt.Sprintf("(merchant_name ILIKE %s OR description ILIKE %s OR notes ILIKE %s)", p, p, p))
			}
			if acct := strings.TrimSpace(in.Account); acct != "" {
				p := addArg("%" + acct + "%")
				clauses = append(clauses, fmt.Sprintf("(account_code ILIKE %s OR account_name ILIKE %s)", p, p))
			}
			if cat := strings.TrimSpace(in.Category); cat != "" {
				p := addArg("%" + cat + "%")
				clauses = append(clauses, fmt.Sprintf("category_name ILIKE %s", p))
			}
			if sd := strings.TrimSpace(in.StartDate); len(sd) >= 10 {
				t, err := time.Parse("2006-01-02", sd[:10])
				if err != nil {
					return nil, fmt.Errorf("invalid start_date %q: use YYYY-MM-DD", sd)
				}
				clauses = append(clauses, fmt.Sprintf("posted_date >= %s", addArg(t)))
			}
			if ed := strings.TrimSpace(in.EndDate); len(ed) >= 10 {
				t, err := time.Parse("2006-01-02", ed[:10])
				if err != nil {
					return nil, fmt.Errorf("invalid end_date %q: use YYYY-MM-DD", ed)
				}
				clauses = append(clauses, fmt.Sprintf("posted_date <= %s", addArg(t)))
			}
			if in.MinAmount != nil && *in.MinAmount > 0 {
				clauses = append(clauses, fmt.Sprintf("ABS(amount) >= %s", addArg(*in.MinAmount)))
			}

			limit := in.Limit
			if limit <= 0 {
				limit = 100
			}
			if limit > 250 {
				limit = 250
			}
			limitPh := addArg(limit)

			sql := "SELECT * FROM fin.v_transactions_enriched WHERE " + strings.Join(clauses, " AND ") +
				" ORDER BY posted_date DESC, id DESC LIMIT " + limitPh
			rows, err := queryRowsMaps(ctx, d.db, sql, args...)
			if err != nil {
				return nil, err
			}
			return map[string]any{"count": len(rows), "transactions": rows}, nil
		}),
	})

	// 8. get_spending_breakdown
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_spending_breakdown",
		Description:   "Return spending by category and top merchants for a given month (YYYY-MM) or date range, compared against category monthly targets.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"month": map[string]any{"type": "string", "description": "Optional budget month in YYYY-MM format (defaults to current month)."},
			},
		},
		Handler: mcpWrapTool(d, "get_spending_breakdown", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Month string `json:"month"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			ms := parseMonthStart(in.Month)
			me := mcpNextMonthStart(ms)

			byCat, err := queryRowsMaps(ctx, d.db, `
				SELECT
					c.name AS category, c.group_name, c.monthly_target, c.rollover_enabled,
					COUNT(t.id) AS tx_count,
					COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS spent
				FROM fin.categories c
				LEFT JOIN fin.transactions t
					ON t.category_id = c.id
					AND t.posted_date >= $1 AND t.posted_date < $2
					AND t.is_transfer = FALSE
					AND EXISTS (SELECT 1 FROM fin.accounts a WHERE a.id = t.account_id AND a.is_active = TRUE)
				WHERE c.is_active = TRUE AND c.kind IN ('expense', 'debt', 'savings')
				GROUP BY c.id
				ORDER BY spent DESC, c.name
			`, ms, me)
			if err != nil {
				return nil, err
			}

			topMerchants, err := queryRowsMaps(ctx, d.db, `
				SELECT
					t.merchant_name,
					COUNT(*) AS tx_count,
					SUM(ABS(t.amount)) AS total_spent
				FROM fin.transactions t
				JOIN fin.accounts a ON a.id = t.account_id
				WHERE a.is_active = TRUE
				  AND t.posted_date >= $1 AND t.posted_date < $2
				  AND t.is_transfer = FALSE AND t.amount < 0
				GROUP BY t.merchant_name
				ORDER BY total_spent DESC
				LIMIT 25
			`, ms, me)
			if err != nil {
				return nil, err
			}

			return map[string]any{
				"month":         ms.Format("2006-01"),
				"by_category":   byCat,
				"top_merchants": topMerchants,
			}, nil
		}),
	})

	// 9. search_receipt_items
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "search_receipt_items",
		Description:   "Search granular parsed receipt line items across stores (e.g. 'milk', 'chicken', 'Costco', 'coffee') to see exact item spending, purchase frequency, and unit-price changes over time.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "Optional search text matching item name, raw name, merchant, or category."},
				"limit": map[string]any{"type": "integer", "description": "Max line items to return (1-200, default 80)."},
			},
		},
		Handler: mcpWrapTool(d, "search_receipt_items", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 80
			}
			if limit > 200 {
				limit = 200
			}
			q := strings.TrimSpace(in.Query)
			var (
				items   []map[string]any
				summary []map[string]any
				err     error
			)
			if q != "" {
				like := "%" + q + "%"
				items, err = queryRowsMaps(ctx, d.db, `
					SELECT * FROM fin.v_receipt_items_enriched
					WHERE item_name ILIKE $1 OR raw_name ILIKE $1 OR merchant_name ILIKE $1 OR category_name ILIKE $1
					ORDER BY receipt_date DESC, id DESC LIMIT $2
				`, like, limit)
				if err != nil {
					return nil, err
				}
				summary, err = queryRowsMaps(ctx, d.db, `
					SELECT
						item_name, merchant_name,
						COUNT(*) AS purchases,
						ROUND(AVG(COALESCE(unit_price, line_total / NULLIF(quantity, 0))), 2) AS avg_unit_price,
						MIN(COALESCE(unit_price, line_total / NULLIF(quantity, 0))) AS min_unit_price,
						MAX(COALESCE(unit_price, line_total / NULLIF(quantity, 0))) AS max_unit_price,
						SUM(line_total) AS total_spent
					FROM fin.v_receipt_items_enriched
					WHERE item_name ILIKE $1 OR raw_name ILIKE $1 OR merchant_name ILIKE $1 OR category_name ILIKE $1
					GROUP BY 1, 2
					ORDER BY total_spent DESC
					LIMIT 25
				`, like)
				if err != nil {
					return nil, err
				}
			} else {
				items, err = queryRowsMaps(ctx, d.db, `
					SELECT * FROM fin.v_receipt_items_enriched
					ORDER BY receipt_date DESC, id DESC LIMIT $1
				`, limit)
				if err != nil {
					return nil, err
				}
				summary, err = queryRowsMaps(ctx, d.db, `
					SELECT
						item_name, merchant_name,
						COUNT(*) AS purchases,
						ROUND(AVG(COALESCE(unit_price, line_total / NULLIF(quantity, 0))), 2) AS avg_unit_price,
						MIN(COALESCE(unit_price, line_total / NULLIF(quantity, 0))) AS min_unit_price,
						MAX(COALESCE(unit_price, line_total / NULLIF(quantity, 0))) AS max_unit_price,
						SUM(line_total) AS total_spent
					FROM fin.v_receipt_items_enriched
					GROUP BY 1, 2
					ORDER BY total_spent DESC
					LIMIT 25
				`)
				if err != nil {
					return nil, err
				}
			}
			return map[string]any{"summary": summary, "items": items}, nil
		}),
	})

	// 10. get_recurring_and_bill_creep
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_recurring_and_bill_creep",
		Description:   "Return active recurring bills, recent telecom/utility bill statements (T-Mobile, Sparklight, US Mobile, electric, gas), and any bill-creep or subscription alerts.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
		Handler: mcpWrapTool(d, "get_recurring_and_bill_creep", false, func(ctx context.Context, _ *mcp.Principal, _ json.RawMessage) (any, error) {
			bills, err := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.recurring_bills WHERE is_active = TRUE ORDER BY cadence, expected_amount DESC`)
			if err != nil {
				return nil, err
			}
			statements, err := queryRowsMaps(ctx, d.db, `
				SELECT s.*,
					COALESCE(
						(SELECT json_agg(json_build_object(
							'label', l.line_label, 'type', l.line_type, 'amount', l.amount
						)) FROM fin.bill_statement_lines l WHERE l.bill_statement_id = s.id),
						'[]'::json
					) AS lines
				FROM fin.bill_statements s
				ORDER BY s.statement_date DESC LIMIT 25
			`)
			if err != nil {
				return nil, err
			}
			alerts, err := queryRowsMaps(ctx, d.db, `
				SELECT id, kind, severity, title, body, estimated_monthly_savings, created_at
				FROM ops.ai_insights
				WHERE kind IN ('bill_creep', 'subscription') AND is_dismissed = FALSE
				ORDER BY created_at DESC LIMIT 20
			`)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"recurring_bills": bills,
				"bill_statements": statements,
				"alerts":          alerts,
			}, nil
		}),
	})

	// 11. simulate_debt_payoff (MCP App: ui://budget/debt-planner)
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "simulate_debt_payoff",
		Description:   "Compare Debt Avalanche (highest APR first) vs. Debt Snowball (smallest balance first) using live active liability accounts from the ledger (or optional custom debts list). Renders interactive Debt Planner UI on MCP Apps hosts.",
		RequiredScope: mcp.ScopeRead,
		Meta:          map[string]any{"ui": map[string]any{"resourceUri": mcpUIDebtPlannerURI}},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"extra_monthly_payment": map[string]any{"type": "number", "description": "Extra monthly principal applied above minimum payments (default 500)."},
				"include_mortgage":      map[string]any{"type": "boolean", "description": "Include mortgage accounts in the payoff simulation (default false)."},
				"custom_debts": map[string]any{
					"type":        "array",
					"description": "Optional override list of debts [{name, balance, apr, min_payment}].",
					"items":       map[string]any{"type": "object"},
				},
			},
		},
		Handler: mcpWrapTool(d, "simulate_debt_payoff", true, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				ExtraMonthlyPayment *float64         `json:"extra_monthly_payment"`
				IncludeMortgage     bool             `json:"include_mortgage"`
				CustomDebts         []map[string]any `json:"custom_debts"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			extra := 500.0
			if in.ExtraMonthlyPayment != nil {
				extra = math.Max(0, *in.ExtraMonthlyPayment)
			}

			debtsInput := make([]map[string]any, 0)
			if len(in.CustomDebts) > 0 {
				for _, item := range in.CustomDebts {
					bal := math.Abs(toFloat(item["balance"]))
					if bal <= 0 {
						continue
					}
					aprRaw := toFloat(item["apr"])
					apr := aprRaw
					if apr > 1.0 {
						apr = apr / 100.0
					}
					minP := toFloat(item["min_payment"])
					if minP <= 0 {
						minP = math.Max(25.0, round2(bal*0.02))
					}
					name := strings.TrimSpace(toString(item["name"]))
					if name == "" {
						name = "Debt"
					}
					debtsInput = append(debtsInput, map[string]any{
						"name":        name,
						"balance":     round2(bal),
						"apr":         round4(apr),
						"min_payment": round2(minP),
						"included":    true,
					})
				}
			} else {
				rows, err := queryRowsMaps(ctx, d.db, `
					SELECT id, code, name, account_type, current_balance, interest_rate
					FROM fin.accounts
					WHERE is_active = TRUE
					  AND (NOT is_asset OR account_type IN ('credit_card', 'loan', 'mortgage'))
					ORDER BY account_type, name
				`)
				if err != nil {
					return nil, err
				}
				for _, r := range rows {
					bal := math.Abs(toFloat(r["current_balance"]))
					if bal <= 0 {
						continue
					}
					atype := toString(r["account_type"])
					defaultAPR := 0.06
					if atype == "credit_card" {
						defaultAPR = 0.22
					} else if atype == "mortgage" {
						defaultAPR = 0.065
					}
					apr := defaultAPR
					if r["interest_rate"] != nil {
						apr = toFloat(r["interest_rate"])
						if apr > 1.0 {
							apr = apr / 100.0
						}
					}
					var minP float64
					switch atype {
					case "credit_card":
						minP = math.Max(35.0, round2(bal*0.025))
					case "mortgage":
						minP = math.Max(100.0, round2(bal*0.0065))
					default:
						minP = math.Max(50.0, round2(bal*0.011))
					}
					included := in.IncludeMortgage || atype != "mortgage"
					debtsInput = append(debtsInput, map[string]any{
						"account_id":   toInt64(r["id"]),
						"code":         toString(r["code"]),
						"name":         fmt.Sprintf("%s (%s)", toString(r["name"]), toString(r["code"])),
						"account_type": atype,
						"balance":      round2(bal),
						"apr":          round4(apr),
						"min_payment":  round2(minP),
						"included":     included,
					})
				}
			}

			selected := make([]map[string]any, 0, len(debtsInput))
			for _, item := range debtsInput {
				if toBool(item["included"]) {
					selected = append(selected, item)
				}
			}
			sim := mcpSimulateDebtPayoff(selected, extra)
			comp, _ := sim["comparison"].(map[string]any)
			return map[string]any{
				"extra_monthly_payment":      round2(extra),
				"debts":                      debtsInput,
				"comparison":                 comp,
				"avalanche_payoff_order":     sim["avalanche_payoff_order"],
				"snowball_payoff_order":      sim["snowball_payoff_order"],
				"avalanche_interest_savings": round2(toFloat(comp["interest_saved_by_avalanche"])),
			}, nil
		}),
	})

	// 12. simulate_mortgage
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "simulate_mortgage",
		Description:   "Calculate mortgage monthly P&I, escrow, PMI (with automatic 78% LTV drop-off), total interest, and time/interest saved with optional extra monthly principal.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"principal":               map[string]any{"type": "number", "description": "Loan principal amount in USD."},
				"annual_rate_pct":         map[string]any{"type": "number", "description": "Annual interest rate (e.g. 6.5 or 0.065)."},
				"term_years":              map[string]any{"type": "integer", "description": "Loan term in years (default 30)."},
				"extra_monthly_principal": map[string]any{"type": "number", "description": "Optional extra monthly principal payment."},
				"payments_made":           map[string]any{"type": "integer", "description": "Number of monthly payments already completed."},
				"monthly_escrow":          map[string]any{"type": "number", "description": "Monthly property tax + homeowners insurance escrow."},
				"monthly_pmi":             map[string]any{"type": "number", "description": "Explicit monthly PMI dollar amount."},
				"pmi_rate_annual_pct":     map[string]any{"type": "number", "description": "Annual PMI rate percentage (e.g. 0.55) if monthly_pmi is not provided."},
				"home_price":              map[string]any{"type": "number", "description": "Original home purchase price used for LTV and 78% PMI drop-off."},
			},
			"required": []string{"principal", "annual_rate_pct"},
		},
		Handler: mcpWrapTool(d, "simulate_mortgage", false, func(_ context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Principal             float64 `json:"principal"`
				AnnualRatePct         float64 `json:"annual_rate_pct"`
				TermYears             int     `json:"term_years"`
				ExtraMonthlyPrincipal float64 `json:"extra_monthly_principal"`
				PaymentsMade          int     `json:"payments_made"`
				MonthlyEscrow         float64 `json:"monthly_escrow"`
				MonthlyPMI            float64 `json:"monthly_pmi"`
				PMIRateAnnualPct      float64 `json:"pmi_rate_annual_pct"`
				HomePrice             float64 `json:"home_price"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			if in.TermYears <= 0 {
				in.TermYears = 30
			}
			termMonths := in.TermYears * 12
			if termMonths < 12 {
				termMonths = 12
			}
			if termMonths > 600 {
				termMonths = 600
			}
			return mcpSimulateMortgage(
				in.Principal,
				in.AnnualRatePct,
				termMonths,
				math.Max(0, in.MonthlyEscrow),
				math.Max(0, in.ExtraMonthlyPrincipal),
				max(0, in.PaymentsMade),
				math.Max(0, in.HomePrice),
				math.Max(0, in.MonthlyPMI),
				math.Max(0, in.PMIRateAnnualPct),
			), nil
		}),
	})

	// 13 & 14. get_income_and_tax_summary + get_tax_estimate
	taxSummaryHandler := func(toolName string) func(context.Context, *mcp.Principal, json.RawMessage) (any, error) {
		return mcpWrapTool(d, toolName, false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Year int `json:"year"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			year := in.Year
			if year < 2020 || year > 2035 {
				year = time.Now().UTC().Year()
			}
			return d.mcpBuildIncomeAndTaxSummary(ctx, year)
		})
	}
	taxSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"year": map[string]any{"type": "integer", "description": "Tax year (defaults to current calendar year)."},
		},
	}

	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_income_and_tax_summary",
		Description:   "Return household income sources, recent paystubs, live Federal Form 1040 + Idaho/Utah state tax estimate, Standard vs Itemized comparison, W-4 withholding summary, and active Apply-to-Estimate tax strategies.",
		RequiredScope: mcp.ScopeRead,
		InputSchema:   taxSchema,
		Handler:       taxSummaryHandler("get_income_and_tax_summary"),
	})
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_tax_estimate",
		Description:   "Return the live Federal Form 1040 + Idaho/Utah state tax estimate, Standard vs Itemized comparison, W-4 Withholding Tuner recommendation, detected ledger deductions, and active Apply-to-Estimate strategies.",
		RequiredScope: mcp.ScopeRead,
		InputSchema:   taxSchema,
		Handler:       taxSummaryHandler("get_tax_estimate"),
	})

	// 15. get_scenarios_and_retirement
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_scenarios_and_retirement",
		Description:   "Return saved What-If budget scenarios, income sources, and 401(k)/retirement projections.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
		Handler: mcpWrapTool(d, "get_scenarios_and_retirement", false, func(ctx context.Context, _ *mcp.Principal, _ json.RawMessage) (any, error) {
			scs, err := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.budget_scenarios ORDER BY is_baseline DESC, updated_at DESC`)
			if err != nil {
				return nil, err
			}
			outScs := make([]map[string]any, 0, len(scs))
			for _, sc := range scs {
				items, err := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.scenario_items WHERE scenario_id = $1`, toInt64(sc["id"]))
				if err != nil {
					items = []map[string]any{}
				}
				proj := mcpSimulateRetirement(
					toFloat(sc["retirement_current_balance"]),
					toFloat(sc["retirement_monthly_contrib"]),
					12,
					int(toInt64(sc["retirement_years"])),
					toFloat(sc["retirement_return_rate"]),
					toFloat(sc["safe_withdrawal_rate"]),
				)
				sc["items"] = items
				sc["retirement_projection"] = map[string]any{
					"future_value":       proj["future_value"],
					"annual_withdrawal":  proj["annual_withdrawal"],
					"monthly_withdrawal": proj["monthly_withdrawal"],
				}
				outScs = append(outScs, sc)
			}
			incomes, err := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.income_sources WHERE is_active = TRUE`)
			if err != nil {
				return nil, err
			}
			retPlan, _ := d.mcpBuildRetirementPlanPayload(ctx)
			return map[string]any{
				"scenarios":       outScs,
				"income_sources":  incomes,
				"retirement_plan": retPlan,
			}, nil
		}),
	})

	// 16. get_retirement_plan_and_goals
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "get_retirement_plan_and_goals",
		Description:   "Return the household retirement plan (target date, inflation-adjusted real vs nominal nest egg, Social Security, real estate investments) and the full versioned Retirement Goal Statement history.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
		Handler: mcpWrapTool(d, "get_retirement_plan_and_goals", false, func(ctx context.Context, _ *mcp.Principal, _ json.RawMessage) (any, error) {
			return d.mcpBuildRetirementPlanPayload(ctx)
		}),
	})

	// 17. query_ledger_sql (STRICTLY via db.QueryReadOnly on d.rodb / budget_readonly!)
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "query_ledger_sql",
		Description:   "Execute a guarded read-only SELECT SQL query against fin.* views/tables (fin.v_account_summary, fin.v_transactions_enriched, fin.v_receipt_items_enriched, fin.v_monthly_spending, fin.recurring_bills, fin.bill_statements, fin.holdings) using the budget_readonly Postgres role (max 200 rows, 5s timeout).",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"sql":      map[string]any{"type": "string", "description": "Single read-only SELECT or WITH SQL statement against fin.* / non-secret ops.*."},
				"max_rows": map[string]any{"type": "integer", "description": "Optional max rows (1-200, default 200)."},
			},
			"required": []string{"sql"},
		},
		Handler: mcpWrapTool(d, "query_ledger_sql", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				SQL     string `json:"sql"`
				MaxRows int    `json:"max_rows"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			cleaned := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(in.SQL), ";"))
			if cleaned == "" {
				return nil, errors.New("sql is required")
			}
			upper := strings.ToUpper(cleaned)
			if !strings.HasPrefix(upper, "SELECT ") && !strings.HasPrefix(upper, "WITH ") && !strings.HasPrefix(upper, "SELECT\n") && !strings.HasPrefix(upper, "WITH\n") {
				return nil, errors.New("only SELECT / WITH read-only queries are allowed")
			}
			if strings.Contains(cleaned, ";") {
				return nil, errors.New("multiple SQL statements are not allowed")
			}
			if mcpForbiddenSQLRe.MatchString(cleaned) {
				return nil, errors.New("query references a disallowed keyword or restricted schema")
			}
			maxRows := in.MaxRows
			if maxRows <= 0 || maxRows > 200 {
				maxRows = 200
			}
			res, err := db.QueryReadOnly(ctx, d.rodb, cleaned, maxRows, 5*time.Second)
			if err != nil {
				return nil, err
			}
			// Normalize pgx values (pgtype.Numeric, time.Time, UUID) to clean JSON primitives.
			normRows := make([]map[string]any, len(res.Rows))
			for i, row := range res.Rows {
				m := make(map[string]any, len(row))
				for k, v := range row {
					m[k] = mcpNormalizeArbitraryPGValue(v)
				}
				normRows[i] = m
			}
			return map[string]any{
				"columns":   res.Columns,
				"row_count": len(normRows),
				"truncated": res.Truncated,
				"rows":      normRows,
			}, nil
		}),
	})
}

// ---------------------------------------------------------------------------
// Write Tools Registration
// ---------------------------------------------------------------------------

func (d *Domain) registerMCPWriteTools() {
	validAccountTypes := map[string]bool{
		"checking": true, "savings": true, "credit_card": true, "investment": true,
		"retirement": true, "mortgage": true, "loan": true, "cash": true,
		"real_estate": true, "vehicle": true, "other": true,
	}
	liabilityTypes := map[string]bool{
		"credit_card": true, "mortgage": true, "loan": true,
	}

	// 18. create_account
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "create_account",
		Description:   "Create a new manual household asset or liability (for example: real_estate for your home value, vehicle for paid-off or financed cars/trucks/trailers, cash, investment, loan, or credit_card) and record its initial balance snapshot so Net Worth updates immediately.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"code":                 map[string]any{"type": "string", "description": "Short uppercase code (e.g. HOME, TRUCK, WF-J)."},
				"name":                 map[string]any{"type": "string", "description": "Human-friendly account name."},
				"account_type":         map[string]any{"type": "string", "description": "One of checking, savings, credit_card, investment, retirement, mortgage, loan, cash, real_estate, vehicle, other (default real_estate)."},
				"current_balance":      map[string]any{"type": "number", "description": "Initial balance or market value in USD."},
				"institution_name":     map[string]any{"type": "string", "description": "Institution name (default 'Property & Assets')."},
				"interest_rate":        map[string]any{"type": "number", "description": "Optional APR as percentage (6.25) or decimal (0.0625)."},
				"credit_limit":         map[string]any{"type": "number", "description": "Optional credit limit for credit cards."},
				"include_in_net_worth": map[string]any{"type": "boolean", "description": "Include in Net Worth calculation (default true)."},
				"notes":                map[string]any{"type": "string", "description": "Optional notes."},
			},
			"required": []string{"code", "name"},
		},
		Handler: mcpWrapTool(d, "create_account", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Code              string   `json:"code"`
				Name              string   `json:"name"`
				AccountType       string   `json:"account_type"`
				CurrentBalance    float64  `json:"current_balance"`
				InstitutionName   string   `json:"institution_name"`
				InterestRate      *float64 `json:"interest_rate"`
				CreditLimit       *float64 `json:"credit_limit"`
				IncludeInNetWorth *bool    `json:"include_in_net_worth"`
				Notes             string   `json:"notes"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			code := mcpTruncate(strings.ToUpper(strings.TrimSpace(in.Code)), 40)
			name := mcpTruncate(strings.TrimSpace(in.Name), 120)
			if code == "" || name == "" {
				return nil, errors.New("code and name are required")
			}
			atype := strings.ToLower(strings.TrimSpace(in.AccountType))
			if atype == "" {
				atype = "real_estate"
			}
			if !validAccountTypes[atype] {
				return nil, fmt.Errorf("invalid account_type %q", in.AccountType)
			}
			isAsset := !liabilityTypes[atype]
			bal := round2(in.CurrentBalance)
			var rateVal any
			if in.InterestRate != nil {
				r := *in.InterestRate
				if r > 1.0 {
					r = r / 100.0
				}
				rateVal = round4(r)
			}
			var limVal any
			if in.CreditLimit != nil {
				limVal = round2(*in.CreditLimit)
			}
			inclNW := true
			if in.IncludeInNetWorth != nil {
				inclNW = *in.IncludeInNetWorth
			}
			instClean := strings.TrimSpace(in.InstitutionName)
			if instClean == "" {
				if atype == "real_estate" || atype == "vehicle" {
					instClean = "Property & Vehicles"
				} else {
					instClean = "Manual"
				}
			}

			tx, err := d.db.Begin(ctx)
			if err != nil {
				return nil, err
			}
			defer func() { _ = tx.Rollback(ctx) }()

			var instID int64
			if err := tx.QueryRow(ctx, `
				INSERT INTO fin.institutions (name, provider)
				VALUES ($1, 'manual')
				ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
				RETURNING id
			`, mcpTruncate(instClean, 120)).Scan(&instID); err != nil {
				return nil, err
			}

			rows, err := tx.Query(ctx, `
				INSERT INTO fin.accounts (
					institution_id, code, name, account_type, current_balance,
					credit_limit, interest_rate, is_asset, include_in_net_worth, notes
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
				RETURNING *
			`, instID, code, name, atype, bal, limVal, rateVal, isAsset, inclNW, mcpTruncate(strings.TrimSpace(in.Notes), 500))
			if err != nil {
				return nil, err
			}
			acctList, err := collectRowMaps(rows)
			rows.Close()
			if err != nil || len(acctList) == 0 {
				return nil, fmt.Errorf("insert account failed: %w", err)
			}
			acct := acctList[0]
			if _, err := tx.Exec(ctx, `
				INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
				VALUES ($1, CURRENT_DATE, $2, 'manual')
				ON CONFLICT (account_id, snapshot_date) DO UPDATE SET balance = EXCLUDED.balance
			`, toInt64(acct["id"]), bal); err != nil {
				return nil, err
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "account": acct}, nil
		}),
	})

	// 19. update_account
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "update_account",
		Description:   "Edit an existing household account: rename, change short code (cascades to recurring bills & autopay), update account_type (including real_estate and vehicle), current_balance, interest_rate APR (e.g. 6.25 for 6.25%), credit_limit, include_in_net_worth, notes, or hide/unhide via is_active=false/true.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"account_id":           map[string]any{"type": "integer"},
				"current_code":         map[string]any{"type": "string"},
				"current_name":         map[string]any{"type": "string"},
				"name":                 map[string]any{"type": "string"},
				"code":                 map[string]any{"type": "string"},
				"account_type":         map[string]any{"type": "string"},
				"current_balance":      map[string]any{"type": "number"},
				"interest_rate":        map[string]any{"type": "number"},
				"credit_limit":         map[string]any{"type": "number"},
				"include_in_net_worth": map[string]any{"type": "boolean"},
				"is_active":            map[string]any{"type": "boolean"},
				"notes":                map[string]any{"type": "string"},
			},
		},
		Handler: mcpWrapTool(d, "update_account", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				AccountID         *int64   `json:"account_id"`
				CurrentCode       string   `json:"current_code"`
				CurrentName       string   `json:"current_name"`
				Name              *string  `json:"name"`
				Code              *string  `json:"code"`
				AccountType       *string  `json:"account_type"`
				CurrentBalance    *float64 `json:"current_balance"`
				InterestRate      *float64 `json:"interest_rate"`
				CreditLimit       *float64 `json:"credit_limit"`
				IncludeInNetWorth *bool    `json:"include_in_net_worth"`
				IsActive          *bool    `json:"is_active"`
				Notes             *string  `json:"notes"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}

			var acctID int64
			found := false
			if in.AccountID != nil {
				if err := d.db.QueryRow(ctx, `SELECT id FROM fin.accounts WHERE id = $1`, *in.AccountID).Scan(&acctID); err == nil {
					found = true
				}
			}
			if !found && strings.TrimSpace(in.CurrentCode) != "" {
				if err := d.db.QueryRow(ctx, `SELECT id FROM fin.accounts WHERE UPPER(code) = UPPER($1) LIMIT 1`, strings.TrimSpace(in.CurrentCode)).Scan(&acctID); err == nil {
					found = true
				}
			}
			if !found && strings.TrimSpace(in.CurrentName) != "" {
				if err := d.db.QueryRow(ctx, `SELECT id FROM fin.accounts WHERE name ILIKE $1 ORDER BY is_active DESC, id ASC LIMIT 1`, "%"+strings.TrimSpace(in.CurrentName)+"%").Scan(&acctID); err == nil {
					found = true
				}
			}
			if !found {
				return nil, errors.New("account not found; pass account_id, current_code, or current_name")
			}

			sets := make([]string, 0, 10)
			args := make([]any, 0, 11)
			addSet := func(col string, val any) {
				args = append(args, val)
				sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
			}

			var newCode string
			codeChanged := false
			var newBalance float64
			balChanged := false

			if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
				addSet("name", mcpTruncate(strings.TrimSpace(*in.Name), 120))
			}
			if in.Code != nil && strings.TrimSpace(*in.Code) != "" {
				newCode = mcpTruncate(strings.ToUpper(strings.TrimSpace(*in.Code)), 40)
				codeChanged = true
				addSet("code", newCode)
			}
			if in.AccountType != nil {
				at := strings.ToLower(strings.TrimSpace(*in.AccountType))
				if validAccountTypes[at] {
					addSet("account_type", at)
					addSet("is_asset", !liabilityTypes[at])
				}
			}
			if in.CurrentBalance != nil {
				newBalance = round2(*in.CurrentBalance)
				balChanged = true
				addSet("current_balance", newBalance)
			}
			if in.InterestRate != nil {
				r := *in.InterestRate
				if r > 1.0 {
					r = r / 100.0
				}
				addSet("interest_rate", round4(r))
			}
			if in.CreditLimit != nil {
				addSet("credit_limit", round2(*in.CreditLimit))
			}
			if in.IncludeInNetWorth != nil {
				addSet("include_in_net_worth", *in.IncludeInNetWorth)
			}
			if in.IsActive != nil {
				addSet("is_active", *in.IsActive)
			}
			if in.Notes != nil {
				addSet("notes", mcpTruncate(strings.TrimSpace(*in.Notes), 500))
			}
			if len(sets) == 0 {
				return nil, errors.New("provide at least one field to update")
			}

			sets = append(sets, "updated_at = NOW()")
			args = append(args, acctID)
			idPh := fmt.Sprintf("$%d", len(args))

			tx, err := d.db.Begin(ctx)
			if err != nil {
				return nil, err
			}
			defer func() { _ = tx.Rollback(ctx) }()

			rows, err := tx.Query(ctx, "UPDATE fin.accounts SET "+strings.Join(sets, ", ")+" WHERE id = "+idPh+" RETURNING *", args...)
			if err != nil {
				return nil, err
			}
			updatedList, err := collectRowMaps(rows)
			rows.Close()
			if err != nil || len(updatedList) == 0 {
				return nil, fmt.Errorf("update account failed: %w", err)
			}

			if codeChanged {
				_, _ = tx.Exec(ctx, `UPDATE fin.recurring_bills SET account_label = $1, updated_at = NOW() WHERE account_id = $2`, newCode, acctID)
				_, _ = tx.Exec(ctx, `UPDATE fin.autopay_directory SET account_label = $1, updated_at = NOW() WHERE account_id = $2`, newCode, acctID)
			}
			if balChanged {
				_, _ = tx.Exec(ctx, `
					INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
					VALUES ($1, CURRENT_DATE, $2, 'manual')
					ON CONFLICT (account_id, snapshot_date) DO UPDATE SET balance = EXCLUDED.balance
				`, acctID, newBalance)
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "account": updatedList[0]}, nil
		}),
	})

	// 20. upsert_recurring_bill
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "upsert_recurring_bill",
		Description:   "Create a new recurring monthly/annual bill or update an existing one by bill_id or name (amount, due_day, cadence, paying account_label like WF-J/WF-CC, or deactivate via is_active=false).",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":            map[string]any{"type": "string", "description": "Bill name (used for lookup if bill_id is omitted)."},
				"bill_id":         map[string]any{"type": "integer"},
				"expected_amount": map[string]any{"type": "number"},
				"cadence":         map[string]any{"type": "string", "description": "monthly, annual, quarterly, semi_annual, or weekly (default monthly)."},
				"due_day":         map[string]any{"type": "integer", "description": "Day of month 1-31."},
				"account_label":   map[string]any{"type": "string", "description": "Paying account code/label (e.g. WF-J, WF-CC)."},
				"is_active":       map[string]any{"type": "boolean"},
				"notes":           map[string]any{"type": "string"},
			},
			"required": []string{"name"},
		},
		Handler: mcpWrapTool(d, "upsert_recurring_bill", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Name           string   `json:"name"`
				BillID         *int64   `json:"bill_id"`
				ExpectedAmount *float64 `json:"expected_amount"`
				Cadence        string   `json:"cadence"`
				DueDay         *int     `json:"due_day"`
				AccountLabel   *string  `json:"account_label"`
				IsActive       *bool    `json:"is_active"`
				Notes          *string  `json:"notes"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			validCad := map[string]bool{"monthly": true, "annual": true, "quarterly": true, "semi_annual": true, "weekly": true}

			var existingID int64
			found := false
			if in.BillID != nil {
				if err := d.db.QueryRow(ctx, `SELECT id FROM fin.recurring_bills WHERE id = $1`, *in.BillID).Scan(&existingID); err == nil {
					found = true
				}
			}
			if !found && strings.TrimSpace(in.Name) != "" {
				if err := d.db.QueryRow(ctx, `SELECT id FROM fin.recurring_bills WHERE name ILIKE $1 ORDER BY is_active DESC, id ASC LIMIT 1`, strings.TrimSpace(in.Name)).Scan(&existingID); err == nil {
					found = true
				}
			}

			var acctID *int64
			var cleanLabel *string
			if in.AccountLabel != nil {
				lbl := mcpTruncate(strings.ToUpper(strings.TrimSpace(*in.AccountLabel)), 40)
				cleanLabel = &lbl
				if lbl != "" {
					var aid int64
					if err := d.db.QueryRow(ctx, `SELECT id FROM fin.accounts WHERE UPPER(code) = $1 AND is_active = TRUE LIMIT 1`, lbl).Scan(&aid); err == nil {
						acctID = &aid
					}
				}
			}

			if found {
				sets := make([]string, 0, 8)
				args := make([]any, 0, 9)
				addSet := func(col string, val any) {
					args = append(args, val)
					sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
				}
				if strings.TrimSpace(in.Name) != "" {
					addSet("name", mcpTruncate(strings.TrimSpace(in.Name), 160))
				}
				if in.ExpectedAmount != nil {
					addSet("expected_amount", round2(*in.ExpectedAmount))
				}
				if cad := strings.ToLower(strings.TrimSpace(in.Cadence)); validCad[cad] {
					addSet("cadence", cad)
				}
				if in.DueDay != nil {
					dd := max(1, min(31, *in.DueDay))
					addSet("due_day", dd)
				}
				if cleanLabel != nil {
					addSet("account_label", *cleanLabel)
					if acctID != nil {
						addSet("account_id", *acctID)
					}
				}
				if in.IsActive != nil {
					addSet("is_active", *in.IsActive)
				}
				if in.Notes != nil {
					addSet("notes", mcpTruncate(strings.TrimSpace(*in.Notes), 500))
				}
				sets = append(sets, "updated_at = NOW()")
				args = append(args, existingID)
				idPh := fmt.Sprintf("$%d", len(args))
				saved, err := queryRowMap(ctx, d.db, "UPDATE fin.recurring_bills SET "+strings.Join(sets, ", ")+" WHERE id = "+idPh+" RETURNING *", args...)
				if err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "bill": saved}, nil
			}

			cad := strings.ToLower(strings.TrimSpace(in.Cadence))
			if !validCad[cad] {
				cad = "monthly"
			}
			amt := 0.0
			if in.ExpectedAmount != nil {
				amt = round2(*in.ExpectedAmount)
			}
			var dd any
			if in.DueDay != nil {
				dd = max(1, min(31, *in.DueDay))
			}
			var aidVal any
			if acctID != nil {
				aidVal = *acctID
			}
			lblVal := ""
			if cleanLabel != nil {
				lblVal = *cleanLabel
			}
			notesVal := ""
			if in.Notes != nil {
				notesVal = mcpTruncate(strings.TrimSpace(*in.Notes), 500)
			}
			saved, err := queryRowMap(ctx, d.db, `
				INSERT INTO fin.recurring_bills (
					name, cadence, expected_amount, due_day, account_id, account_label, notes
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				RETURNING *
			`, mcpTruncate(strings.TrimSpace(in.Name), 160), cad, amt, dd, aidVal, lblVal, notesVal)
			if err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "bill": saved}, nil
		}),
	})

	// 21. mark_bill_paid
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "mark_bill_paid",
		Description:   "Mark a recurring bill as paid or unpaid for a given budget month (YYYY-MM), with optional actual_amount. Also called directly by the interactive Monthly Bills MCP App widget.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"bill_id":       map[string]any{"type": "integer"},
				"bill_name":     map[string]any{"type": "string"},
				"is_paid":       map[string]any{"type": "boolean", "description": "true to mark paid (default true), false to mark unpaid."},
				"actual_amount": map[string]any{"type": "number"},
				"month":         map[string]any{"type": "string", "description": "Budget month in YYYY-MM format (defaults to current month)."},
			},
		},
		Handler: mcpWrapTool(d, "mark_bill_paid", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				BillID       *int64   `json:"bill_id"`
				BillName     string   `json:"bill_name"`
				IsPaid       *bool    `json:"is_paid"`
				ActualAmount *float64 `json:"actual_amount"`
				Month        string   `json:"month"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			isPaid := true
			if in.IsPaid != nil {
				isPaid = *in.IsPaid
			}
			ms := parseMonthStart(in.Month)

			var bill map[string]any
			var err error
			if in.BillID != nil {
				bill, err = queryRowMap(ctx, d.db, `SELECT * FROM fin.recurring_bills WHERE id = $1`, *in.BillID)
			}
			if (bill == nil || err != nil) && strings.TrimSpace(in.BillName) != "" {
				bill, err = queryRowMap(ctx, d.db, `SELECT * FROM fin.recurring_bills WHERE name ILIKE $1 AND is_active = TRUE ORDER BY id ASC LIMIT 1`, "%"+strings.TrimSpace(in.BillName)+"%")
			}
			if bill == nil || err != nil {
				return nil, errors.New("recurring bill not found; provide bill_id or bill_name")
			}

			billID := toInt64(bill["id"])
			exp := round2(toFloat(bill["expected_amount"]))
			var act any
			if in.ActualAmount != nil {
				act = round2(*in.ActualAmount)
			} else if isPaid {
				act = exp
			}
			var paidDate any
			if isPaid {
				now := time.Now().UTC()
				paidDate = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
			}

			occ, err := queryRowMap(ctx, d.db, `
				INSERT INTO fin.recurring_bill_occurrences (
					recurring_bill_id, budget_month, expected_amount, actual_amount, is_paid, paid_date
				)
				VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (recurring_bill_id, budget_month) DO UPDATE SET
					actual_amount = EXCLUDED.actual_amount,
					is_paid = EXCLUDED.is_paid,
					paid_date = EXCLUDED.paid_date,
					updated_at = NOW()
				RETURNING *
			`, billID, ms, exp, act, isPaid, paidDate)
			if err != nil {
				return nil, err
			}

			// Mirror onto V2 monthly_budget_lines if that month's sheet exists.
			_, _ = d.db.Exec(ctx, `
				UPDATE fin.monthly_budget_lines l
				SET is_paid = $1, actual_amount = $2, paid_date = $3, updated_at = NOW()
				FROM fin.monthly_budgets mb
				WHERE l.monthly_budget_id = mb.id
				  AND mb.budget_month = $4
				  AND l.recurring_bill_id = $5
			`, isPaid, act, paidDate, ms, billID)

			return map[string]any{
				"ok":         true,
				"bill_id":    billID,
				"bill_name":  toString(bill["name"]),
				"month":      ms.Format("2006-01"),
				"occurrence": occ,
			}, nil
		}),
	})

	// 22. update_transaction
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "update_transaction",
		Description:   "Update an existing transaction's merchant_name, category (by category_id or category_name), notes, or is_transfer flag.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"transaction_id": map[string]any{"type": "integer"},
				"merchant_name":  map[string]any{"type": "string"},
				"category_id":    map[string]any{"type": "integer"},
				"category_name":  map[string]any{"type": "string"},
				"notes":          map[string]any{"type": "string"},
				"is_transfer":    map[string]any{"type": "boolean"},
			},
			"required": []string{"transaction_id"},
		},
		Handler: mcpWrapTool(d, "update_transaction", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				TransactionID int64   `json:"transaction_id"`
				MerchantName  *string `json:"merchant_name"`
				CategoryID    *int64  `json:"category_id"`
				CategoryName  *string `json:"category_name"`
				Notes         *string `json:"notes"`
				IsTransfer    *bool   `json:"is_transfer"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			if in.TransactionID <= 0 {
				return nil, errors.New("transaction_id is required")
			}

			sets := make([]string, 0, 5)
			args := make([]any, 0, 6)
			addSet := func(col string, val any) {
				args = append(args, val)
				sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
			}
			if in.MerchantName != nil && strings.TrimSpace(*in.MerchantName) != "" {
				addSet("merchant_name", mcpTruncate(strings.TrimSpace(*in.MerchantName), 160))
			}
			if in.CategoryID != nil {
				addSet("category_id", *in.CategoryID)
			} else if in.CategoryName != nil && strings.TrimSpace(*in.CategoryName) != "" {
				var cid int64
				if err := d.db.QueryRow(ctx, `SELECT id FROM fin.categories WHERE name ILIKE $1 AND is_active = TRUE LIMIT 1`, strings.TrimSpace(*in.CategoryName)).Scan(&cid); err != nil {
					return nil, fmt.Errorf("category %q not found", *in.CategoryName)
				}
				addSet("category_id", cid)
			}
			if in.Notes != nil {
				addSet("notes", mcpTruncate(strings.TrimSpace(*in.Notes), 500))
			}
			if in.IsTransfer != nil {
				addSet("is_transfer", *in.IsTransfer)
			}
			if len(sets) == 0 {
				return nil, errors.New("provide at least one field to update")
			}

			sets = append(sets, "updated_at = NOW()")
			args = append(args, in.TransactionID)
			idPh := fmt.Sprintf("$%d", len(args))
			updated, err := queryRowMap(ctx, d.db, "UPDATE fin.transactions SET "+strings.Join(sets, ", ")+" WHERE id = "+idPh+" RETURNING *", args...)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil, fmt.Errorf("transaction %d not found", in.TransactionID)
				}
				return nil, err
			}
			return map[string]any{"ok": true, "transaction": updated}, nil
		}),
	})

	// 23. create_categorization_rule
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "create_categorization_rule",
		Description:   "Create a reusable auto-categorization rule matching a merchant/description substring and immediately apply it to existing uncategorized transactions.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":              map[string]any{"type": "string"},
				"match_pattern":     map[string]any{"type": "string"},
				"category_name":     map[string]any{"type": "string"},
				"match_field":       map[string]any{"type": "string", "description": "merchant, description, or any (default any)."},
				"set_merchant_name": map[string]any{"type": "string"},
				"mark_transfer":     map[string]any{"type": "boolean"},
				"priority":          map[string]any{"type": "integer", "description": "Lower priority runs first (default 100)."},
			},
			"required": []string{"name", "match_pattern", "category_name"},
		},
		Handler: mcpWrapTool(d, "create_categorization_rule", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Name            string  `json:"name"`
				MatchPattern    string  `json:"match_pattern"`
				CategoryName    string  `json:"category_name"`
				MatchField      string  `json:"match_field"`
				SetMerchantName *string `json:"set_merchant_name"`
				MarkTransfer    bool    `json:"mark_transfer"`
				Priority        *int    `json:"priority"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			field := strings.ToLower(strings.TrimSpace(in.MatchField))
			if field != "merchant" && field != "description" && field != "any" {
				field = "any"
			}
			priority := 100
			if in.Priority != nil {
				priority = *in.Priority
			}

			var catID int64
			if err := d.db.QueryRow(ctx, `SELECT id FROM fin.categories WHERE name ILIKE $1 AND is_active = TRUE LIMIT 1`, strings.TrimSpace(in.CategoryName)).Scan(&catID); err != nil {
				return nil, fmt.Errorf("category %q not found", in.CategoryName)
			}
			var setMerch any
			if in.SetMerchantName != nil && strings.TrimSpace(*in.SetMerchantName) != "" {
				setMerch = mcpTruncate(strings.TrimSpace(*in.SetMerchantName), 120)
			}
			rule, err := queryRowMap(ctx, d.db, `
				INSERT INTO fin.categorization_rules (
					name, match_pattern, match_field, category_id,
					set_merchant_name, mark_transfer, priority
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				RETURNING *
			`, mcpTruncate(strings.TrimSpace(in.Name), 120), mcpTruncate(strings.TrimSpace(in.MatchPattern), 200), field, catID, setMerch, in.MarkTransfer, priority)
			if err != nil {
				return nil, err
			}
			matchedCount, _ := d.mcpApplyCategorizationRules(ctx)
			return map[string]any{
				"ok":                       true,
				"rule":                     rule,
				"transactions_categorized": matchedCount,
			}, nil
		}),
	})

	// 24. update_category_budget
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "update_category_budget",
		Description:   "Update an existing budget category's monthly_target or rollover_enabled, or create a new category if it does not exist yet.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"category_name":    map[string]any{"type": "string"},
				"monthly_target":   map[string]any{"type": "number"},
				"rollover_enabled": map[string]any{"type": "boolean"},
				"group_name":       map[string]any{"type": "string", "description": "Default 'Living' when creating."},
				"kind":             map[string]any{"type": "string", "description": "income, expense, transfer, savings, or debt (default expense)."},
			},
			"required": []string{"category_name"},
		},
		Handler: mcpWrapTool(d, "update_category_budget", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				CategoryName    string   `json:"category_name"`
				MonthlyTarget   *float64 `json:"monthly_target"`
				RolloverEnabled *bool    `json:"rollover_enabled"`
				GroupName       string   `json:"group_name"`
				Kind            string   `json:"kind"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			catName := strings.TrimSpace(in.CategoryName)
			if catName == "" {
				return nil, errors.New("category_name is required")
			}

			var existingID int64
			err := d.db.QueryRow(ctx, `SELECT id FROM fin.categories WHERE name ILIKE $1 LIMIT 1`, catName).Scan(&existingID)
			if err == nil {
				sets := make([]string, 0, 3)
				args := make([]any, 0, 4)
				addSet := func(col string, val any) {
					args = append(args, val)
					sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
				}
				if in.MonthlyTarget != nil {
					addSet("monthly_target", round2(*in.MonthlyTarget))
				}
				if in.RolloverEnabled != nil {
					addSet("rollover_enabled", *in.RolloverEnabled)
				}
				if len(sets) == 0 {
					return nil, errors.New("provide monthly_target or rollover_enabled")
				}
				sets = append(sets, "updated_at = NOW()")
				args = append(args, existingID)
				idPh := fmt.Sprintf("$%d", len(args))
				saved, err := queryRowMap(ctx, d.db, "UPDATE fin.categories SET "+strings.Join(sets, ", ")+" WHERE id = "+idPh+" RETURNING *", args...)
				if err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "category": saved}, nil
			}

			validKinds := map[string]bool{"income": true, "expense": true, "transfer": true, "savings": true, "debt": true}
			k := strings.ToLower(strings.TrimSpace(in.Kind))
			if !validKinds[k] {
				k = "expense"
			}
			grp := mcpTruncate(strings.TrimSpace(in.GroupName), 80)
			if grp == "" {
				grp = "Living"
			}
			target := 0.0
			if in.MonthlyTarget != nil {
				target = round2(*in.MonthlyTarget)
			}
			rollover := false
			if in.RolloverEnabled != nil {
				rollover = *in.RolloverEnabled
			}
			saved, err := queryRowMap(ctx, d.db, `
				INSERT INTO fin.categories (name, group_name, kind, monthly_target, rollover_enabled)
				VALUES ($1, $2, $3, $4, $5)
				RETURNING *
			`, mcpTruncate(catName, 100), grp, k, target, rollover)
			if err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "category": saved}, nil
		}),
	})

	// 25. ingest_receipt
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "ingest_receipt",
		Description:   "Idempotently ingest a parsed receipt and all its line items (ideal for Gemini Scheduled Tasks reading receipt photos from Google Photos). Automatically deduplicates on source_photo_ref and fuzzy-matches the receipt to the corresponding bank or credit card transaction.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"merchant_name":    map[string]any{"type": "string"},
				"receipt_date":     map[string]any{"type": "string", "description": "YYYY-MM-DD"},
				"total":            map[string]any{"type": "number"},
				"items":            map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"subtotal":         map[string]any{"type": "number"},
				"tax":              map[string]any{"type": "number"},
				"tip":              map[string]any{"type": "number"},
				"receipt_time":     map[string]any{"type": "string", "description": "Optional HH:MM:SS"},
				"payment_method":   map[string]any{"type": "string"},
				"card_last4":       map[string]any{"type": "string"},
				"source_photo_ref": map[string]any{"type": "string"},
				"notes":            map[string]any{"type": "string"},
			},
			"required": []string{"merchant_name", "receipt_date", "total", "items"},
		},
		Handler: mcpWrapTool(d, "ingest_receipt", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				MerchantName   string           `json:"merchant_name"`
				ReceiptDate    string           `json:"receipt_date"`
				Total          float64          `json:"total"`
				Items          []map[string]any `json:"items"`
				Subtotal       *float64         `json:"subtotal"`
				Tax            *float64         `json:"tax"`
				Tip            *float64         `json:"tip"`
				ReceiptTime    *string          `json:"receipt_time"`
				PaymentMethod  string           `json:"payment_method"`
				CardLast4      string           `json:"card_last4"`
				SourcePhotoRef *string          `json:"source_photo_ref"`
				Notes          string           `json:"notes"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			if strings.TrimSpace(in.MerchantName) == "" {
				return nil, errors.New("merchant_name is required")
			}
			sd := strings.TrimSpace(in.ReceiptDate)
			if len(sd) < 10 {
				return nil, errors.New("receipt_date must be YYYY-MM-DD")
			}
			rDate, err := time.Parse("2006-01-02", sd[:10])
			if err != nil {
				return nil, fmt.Errorf("invalid receipt_date %q", in.ReceiptDate)
			}
			var rTime any
			if in.ReceiptTime != nil && strings.TrimSpace(*in.ReceiptTime) != "" {
				rTime = strings.TrimSpace(*in.ReceiptTime)
			}
			var photoRef any
			photoRefStr := ""
			if in.SourcePhotoRef != nil && strings.TrimSpace(*in.SourcePhotoRef) != "" {
				photoRefStr = strings.TrimSpace(*in.SourcePhotoRef)
				photoRef = photoRefStr
			}

			if photoRefStr != "" {
				existing, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.receipts WHERE source_photo_ref = $1`, photoRefStr)
				if err == nil {
					var itemCnt int64
					_ = d.db.QueryRow(ctx, `SELECT COUNT(*) FROM fin.receipt_items WHERE receipt_id = $1`, toInt64(existing["id"])).Scan(&itemCnt)
					return map[string]any{
						"receipt_id":             toInt64(existing["id"]),
						"duplicate":              true,
						"status":                 toString(existing["status"]),
						"matched_transaction_id": existing["matched_transaction_id"],
						"items_saved":            itemCnt,
					}, nil
				}
			}

			catRows, _ := queryRowsMaps(ctx, d.db, `SELECT id, LOWER(name) AS lname FROM fin.categories WHERE is_active = TRUE`)
			catMap := make(map[string]int64, len(catRows))
			for _, cr := range catRows {
				catMap[toString(cr["lname"])] = toInt64(cr["id"])
			}

			rawExt, _ := json.Marshal(map[string]any{"ingested_via": "mcp", "item_count": len(in.Items)})
			tx, err := d.db.Begin(ctx)
			if err != nil {
				return nil, err
			}
			defer func() { _ = tx.Rollback(ctx) }()

			var subVal, taxVal, tipVal any
			if in.Subtotal != nil {
				subVal = round2(*in.Subtotal)
			}
			if in.Tax != nil {
				taxVal = round2(*in.Tax)
			}
			if in.Tip != nil {
				tipVal = round2(*in.Tip)
			}

			var receiptID int64
			if err := tx.QueryRow(ctx, `
				INSERT INTO fin.receipts (
					merchant_name, receipt_date, receipt_time, subtotal, tax, tip, total,
					payment_method, card_last4, source, source_photo_ref, content_hash,
					status, notes, raw_extraction
				)
				VALUES ($1, $2, $3::time, $4, $5, $6, $7, $8, $9, 'gemini_mcp', $10, NULL, 'parsed', $11, $12::jsonb)
				RETURNING id
			`,
				strings.TrimSpace(in.MerchantName),
				rDate,
				rTime,
				subVal,
				taxVal,
				tipVal,
				round2(in.Total),
				strings.TrimSpace(in.PaymentMethod),
				mcpTruncate(strings.TrimSpace(in.CardLast4), 4),
				photoRef,
				strings.TrimSpace(in.Notes),
				string(rawExt),
			).Scan(&receiptID); err != nil {
				return nil, err
			}

			savedItems := 0
			for _, it := range in.Items {
				rawName := strings.TrimSpace(toString(it["raw_name"]))
				if rawName == "" {
					rawName = strings.TrimSpace(toString(it["name"]))
				}
				if rawName == "" {
					continue
				}
				normName := strings.TrimSpace(toString(it["normalized_name"]))
				if normName == "" {
					normName = rawName
				}
				qty := 1.0
				if it["quantity"] != nil {
					qty = toFloat(it["quantity"])
				}
				unit := mcpTruncate(strings.TrimSpace(toString(it["unit"])), 24)
				if unit == "" {
					unit = "ea"
				}
				var unitPrice any
				if it["unit_price"] != nil {
					unitPrice = round4(toFloat(it["unit_price"]))
				}
				lineTotal := round2(toFloat(it["line_total"]))
				hint := strings.TrimSpace(toString(it["category_hint"]))
				var catID any
				if it["category_id"] != nil && toInt64(it["category_id"]) > 0 {
					catID = toInt64(it["category_id"])
				} else if cid, ok := catMap[strings.ToLower(hint)]; ok {
					catID = cid
				}
				var isTaxable any
				if it["is_taxable"] != nil {
					isTaxable = toBool(it["is_taxable"])
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO fin.receipt_items (
						receipt_id, raw_name, normalized_name, quantity, unit,
						unit_price, line_total, category_id, category_hint, is_taxable
					)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
				`, receiptID, rawName, normName, qty, unit, unitPrice, lineTotal, catID, hint, isTaxable); err != nil {
					return nil, err
				}
				savedItems++
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}

			matchedTxID, _ := d.mcpMatchReceiptToTransaction(ctx, receiptID)
			status := "parsed"
			var matchedVal any
			if matchedTxID != nil {
				status = "matched"
				matchedVal = *matchedTxID
			}
			return map[string]any{
				"receipt_id":             receiptID,
				"duplicate":              false,
				"status":                 status,
				"matched_transaction_id": matchedVal,
				"items_saved":            savedItems,
			}, nil
		}),
	})

	// 26. ingest_bill_statement
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "ingest_bill_statement",
		Description:   "Idempotently ingest an itemized telecom or utility bill statement (e.g. T-Mobile, Sparklight, US Mobile, electric, gas, water) parsed from Gmail or PDF bills. Deduplicates on source_ref.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"provider_name":  map[string]any{"type": "string"},
				"statement_date": map[string]any{"type": "string", "description": "YYYY-MM-DD"},
				"total_amount":   map[string]any{"type": "number"},
				"lines":          map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"due_date":       map[string]any{"type": "string", "description": "Optional YYYY-MM-DD"},
				"summary":        map[string]any{"type": "string"},
				"source_ref":     map[string]any{"type": "string"},
			},
			"required": []string{"provider_name", "statement_date", "total_amount"},
		},
		Handler: mcpWrapTool(d, "ingest_bill_statement", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				ProviderName  string           `json:"provider_name"`
				StatementDate string           `json:"statement_date"`
				TotalAmount   float64          `json:"total_amount"`
				Lines         []map[string]any `json:"lines"`
				DueDate       *string          `json:"due_date"`
				Summary       string           `json:"summary"`
				SourceRef     *string          `json:"source_ref"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			prov := strings.TrimSpace(in.ProviderName)
			if prov == "" {
				return nil, errors.New("provider_name is required")
			}
			sd := strings.TrimSpace(in.StatementDate)
			if len(sd) < 10 {
				return nil, errors.New("statement_date must be YYYY-MM-DD")
			}
			sDate, err := time.Parse("2006-01-02", sd[:10])
			if err != nil {
				return nil, fmt.Errorf("invalid statement_date %q", in.StatementDate)
			}
			dDate := parseDatePtr(in.DueDate)

			var refVal any
			refStr := ""
			if in.SourceRef != nil && strings.TrimSpace(*in.SourceRef) != "" {
				refStr = strings.TrimSpace(*in.SourceRef)
				refVal = refStr
				var existingID int64
				if err := d.db.QueryRow(ctx, `SELECT id FROM fin.bill_statements WHERE source_ref = $1`, refStr).Scan(&existingID); err == nil {
					return map[string]any{"statement_id": existingID, "duplicate": true}, nil
				}
			}

			var rbIDVal any
			var rbID int64
			if err := d.db.QueryRow(ctx, `
				SELECT id FROM fin.recurring_bills
				WHERE is_active = TRUE AND (name ILIKE $1 OR match_pattern ILIKE $1)
				ORDER BY id LIMIT 1
			`, "%"+prov+"%").Scan(&rbID); err == nil {
				rbIDVal = rbID
			}

			var prevAmtVal any
			var prevAmt float64
			if err := d.db.QueryRow(ctx, `
				SELECT total_amount::float8 FROM fin.bill_statements
				WHERE LOWER(provider_name) = LOWER($1) AND statement_date < $2
				ORDER BY statement_date DESC LIMIT 1
			`, prov, sDate).Scan(&prevAmt); err == nil {
				prevAmtVal = round2(prevAmt)
			}

			tx, err := d.db.Begin(ctx)
			if err != nil {
				return nil, err
			}
			defer func() { _ = tx.Rollback(ctx) }()

			var stmtID int64
			if err := tx.QueryRow(ctx, `
				INSERT INTO fin.bill_statements (
					recurring_bill_id, provider_name, statement_date, due_date,
					total_amount, previous_amount, source, source_ref, summary
				)
				VALUES ($1, $2, $3, $4, $5, $6, 'gemini_mcp', $7, $8)
				RETURNING id
			`, rbIDVal, prov, sDate, dDate, round2(in.TotalAmount), prevAmtVal, refVal, strings.TrimSpace(in.Summary)).Scan(&stmtID); err != nil {
				return nil, err
			}

			validTypes := map[string]bool{"plan": true, "device": true, "tax_fee": true, "discount": true, "usage": true, "charge": true}
			savedLines := 0
			for _, ln := range in.Lines {
				label := strings.TrimSpace(toString(ln["line_label"]))
				if label == "" {
					label = strings.TrimSpace(toString(ln["label"]))
				}
				if label == "" {
					continue
				}
				ltype := strings.ToLower(strings.TrimSpace(toString(ln["line_type"])))
				if ltype == "" {
					ltype = strings.ToLower(strings.TrimSpace(toString(ln["type"])))
				}
				if !validTypes[ltype] {
					ltype = "charge"
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO fin.bill_statement_lines (bill_statement_id, line_label, line_type, amount, notes)
					VALUES ($1, $2, $3, $4, $5)
				`, stmtID, label, ltype, round2(toFloat(ln["amount"])), strings.TrimSpace(toString(ln["notes"]))); err != nil {
					return nil, err
				}
				savedLines++
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return map[string]any{
				"statement_id":             stmtID,
				"duplicate":                false,
				"linked_recurring_bill_id": rbIDVal,
				"previous_amount":          prevAmtVal,
				"lines_saved":              savedLines,
			}, nil
		}),
	})

	// 27. log_ai_insight
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "log_ai_insight",
		Description:   "Save a structured savings recommendation, bill-creep alert, or anomaly insight into the Budget PWA inbox.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title":                     map[string]any{"type": "string"},
				"body":                      map[string]any{"type": "string"},
				"kind":                      map[string]any{"type": "string", "description": "savings, bill_creep, subscription, anomaly, unit_price, monthly_digest, or general (default savings)."},
				"severity":                  map[string]any{"type": "string", "description": "info, tip, warning, or alert (default tip)."},
				"estimated_monthly_savings": map[string]any{"type": "number"},
			},
			"required": []string{"title", "body"},
		},
		Handler: mcpWrapTool(d, "log_ai_insight", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Title                   string   `json:"title"`
				Body                    string   `json:"body"`
				Kind                    string   `json:"kind"`
				Severity                string   `json:"severity"`
				EstimatedMonthlySavings *float64 `json:"estimated_monthly_savings"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			validKinds := map[string]bool{
				"savings": true, "bill_creep": true, "subscription": true,
				"anomaly": true, "unit_price": true, "monthly_digest": true, "general": true,
			}
			validSev := map[string]bool{"info": true, "tip": true, "warning": true, "alert": true}
			k := strings.ToLower(strings.TrimSpace(in.Kind))
			if k == "" {
				k = "savings"
			}
			if !validKinds[k] {
				k = "general"
			}
			s := strings.ToLower(strings.TrimSpace(in.Severity))
			if !validSev[s] {
				s = "tip"
			}
			var estSav any
			if in.EstimatedMonthlySavings != nil {
				estSav = round2(*in.EstimatedMonthlySavings)
			}
			var insID int64
			if err := d.db.QueryRow(ctx, `
				INSERT INTO ops.ai_insights (kind, severity, title, body, estimated_monthly_savings, source)
				VALUES ($1, $2, $3, $4, $5, 'gemini_mcp')
				RETURNING id
			`, k, s, mcpTruncate(strings.TrimSpace(in.Title), 200), strings.TrimSpace(in.Body), estSav).Scan(&insID); err != nil {
				return nil, err
			}
			return map[string]any{"insight_id": insID, "ok": true}, nil
		}),
	})

	// 28. create_scenario_draft
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "create_scenario_draft",
		Description:   "Create a named What-If budget scenario draft so the household can compare it side-by-side in the PWA.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":                       map[string]any{"type": "string"},
				"monthly_net_income":         map[string]any{"type": "number"},
				"items":                      map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"description":                map[string]any{"type": "string"},
				"annual_bonuses":             map[string]any{"type": "number"},
				"retirement_monthly_contrib": map[string]any{"type": "number"},
			},
			"required": []string{"name", "monthly_net_income", "items"},
		},
		Handler: mcpWrapTool(d, "create_scenario_draft", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				Name                     string           `json:"name"`
				MonthlyNetIncome         float64          `json:"monthly_net_income"`
				Items                    []map[string]any `json:"items"`
				Description              string           `json:"description"`
				AnnualBonuses            float64          `json:"annual_bonuses"`
				RetirementMonthlyContrib float64          `json:"retirement_monthly_contrib"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			scName := mcpTruncate(strings.TrimSpace(in.Name), 120)
			if scName == "" {
				return nil, errors.New("name is required")
			}

			tx, err := d.db.Begin(ctx)
			if err != nil {
				return nil, err
			}
			defer func() { _ = tx.Rollback(ctx) }()

			var scID int64
			if err := tx.QueryRow(ctx, `
				INSERT INTO fin.budget_scenarios (
					name, description, is_baseline, monthly_net_income,
					annual_bonuses, retirement_monthly_contrib
				)
				VALUES ($1, $2, FALSE, $3, $4, $5)
				ON CONFLICT (name) DO UPDATE SET
					description = EXCLUDED.description,
					monthly_net_income = EXCLUDED.monthly_net_income,
					annual_bonuses = EXCLUDED.annual_bonuses,
					retirement_monthly_contrib = EXCLUDED.retirement_monthly_contrib,
					updated_at = NOW()
				RETURNING id
			`, scName, strings.TrimSpace(in.Description), round2(in.MonthlyNetIncome), round2(in.AnnualBonuses), round2(in.RetirementMonthlyContrib)).Scan(&scID); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM fin.scenario_items WHERE scenario_id = $1`, scID); err != nil {
				return nil, err
			}
			saved := 0
			for _, it := range in.Items {
				iname := strings.TrimSpace(toString(it["name"]))
				if iname == "" {
					continue
				}
				cad := "monthly"
				if strings.EqualFold(strings.TrimSpace(toString(it["cadence"])), "annual") {
					cad = "annual"
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO fin.scenario_items (scenario_id, name, cadence, amount, account_label, category_name)
					VALUES ($1, $2, $3, $4, $5, $6)
				`, scID, iname, cad, round2(toFloat(it["amount"])), strings.TrimSpace(toString(it["account_label"])), strings.TrimSpace(toString(it["category_name"]))); err != nil {
					return nil, err
				}
				saved++
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return map[string]any{"scenario_id": scID, "name": scName, "items_saved": saved}, nil
		}),
	})

	// 29. propose_tax_strategy
	d.mcp.RegisterTool(mcp.ToolDefinition{
		Name:          "propose_tax_strategy",
		Description:   "Save a structured tax-saving strategy card onto the Taxes page so the user can toggle 'Apply to Estimate' in the UI and immediately recalculate Form 1040, ID/UT state tax, and W-4 withholding.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"tax_year":        map[string]any{"type": "integer"},
				"title":           map[string]any{"type": "string"},
				"adjustment_type": map[string]any{"type": "string", "description": "pretax_401k, hsa_contrib, state_529, dependent_care_2441, charitable, mortgage_interest, student_loan_interest, other_deduction, other_credit, or w4_extra_withholding."},
				"amount":          map[string]any{"type": "number"},
				"description":     map[string]any{"type": "string"},
				"state_code":      map[string]any{"type": "string"},
				"is_applied":      map[string]any{"type": "boolean"},
			},
			"required": []string{"tax_year", "title", "adjustment_type", "amount"},
		},
		Handler: mcpWrapTool(d, "propose_tax_strategy", false, func(ctx context.Context, _ *mcp.Principal, raw json.RawMessage) (any, error) {
			var in struct {
				TaxYear        int     `json:"tax_year"`
				Title          string  `json:"title"`
				AdjustmentType string  `json:"adjustment_type"`
				Amount         float64 `json:"amount"`
				Description    string  `json:"description"`
				StateCode      string  `json:"state_code"`
				IsApplied      bool    `json:"is_applied"`
			}
			if err := mcpDecodeArgs(raw, &in); err != nil {
				return nil, err
			}
			validAdj := map[string]bool{
				"pretax_401k": true, "hsa_contrib": true, "state_529": true, "dependent_care_2441": true,
				"charitable": true, "mortgage_interest": true, "student_loan_interest": true,
				"other_deduction": true, "other_credit": true, "w4_extra_withholding": true,
			}
			if !validAdj[in.AdjustmentType] {
				return nil, fmt.Errorf("invalid adjustment_type %q", in.AdjustmentType)
			}
			year := in.TaxYear
			if year < 2020 || year > 2035 {
				year = time.Now().UTC().Year()
			}
			st := strings.ToUpper(strings.TrimSpace(in.StateCode))
			estFed, estState := mcpEstimateTaxAdjustmentSavings(in.AdjustmentType, in.Amount, st)

			row, err := queryRowMap(ctx, d.db, `
				INSERT INTO fin.tax_adjustments (
					tax_year, title, description, adjustment_type, amount, state_code,
					estimated_federal_savings, estimated_state_savings, is_applied, source
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'ai')
				RETURNING *
			`, year, strings.TrimSpace(in.Title), strings.TrimSpace(in.Description), in.AdjustmentType, round2(in.Amount), st, estFed, estState, in.IsApplied)
			if err != nil {
				return nil, err
			}
			return map[string]any{"adjustment": row}, nil
		}),
	})
}

// ---------------------------------------------------------------------------
// Self-contained calculation & domain query helpers for MCP tools
// ---------------------------------------------------------------------------

func mcpTruncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

func mcpNormalizeArbitraryPGValue(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case pgtype.Numeric:
		f, err := x.Float64Value()
		if err != nil || !f.Valid {
			return 0.0
		}
		return f.Float64
	case time.Time:
		if x.Hour() == 0 && x.Minute() == 0 && x.Second() == 0 && x.Nanosecond() == 0 {
			return x.Format("2006-01-02")
		}
		return x.UTC().Format(time.RFC3339)
	case pgtype.Date:
		if !x.Valid {
			return nil
		}
		return x.Time.Format("2006-01-02")
	case [16]byte:
		return formatUUID(x)
	case pgtype.UUID:
		if !x.Valid {
			return nil
		}
		return formatUUID(x.Bytes)
	case []byte:
		var decoded any
		if err := json.Unmarshal(x, &decoded); err == nil {
			return decoded
		}
		return string(x)
	default:
		return v
	}
}

func mcpComputeMonthlyOutgoingSummary(monthlyBills, annualBills []map[string]any) map[string]any {
	var totalExpected, totalPaid, totalRemaining float64
	monthlyCount := 0
	monthlyPaidCount := 0

	type acctRollup struct {
		AccountLabel string
		Expected     float64
		Paid         float64
		Remaining    float64
		BillCount    int
	}
	perAcctMap := make(map[string]*acctRollup)

	for _, b := range monthlyBills {
		if activeVal, exists := b["is_active"]; exists && !toBool(activeVal) {
			continue
		}
		monthlyCount++
		expected := toFloat(b["expected_amount"])
		if expected == 0 && b["amount"] != nil {
			expected = toFloat(b["amount"])
		}
		isPaid := toBool(b["is_paid"])
		var paidAmt, remAmt float64
		if isPaid {
			monthlyPaidCount++
			if b["actual_amount"] != nil {
				paidAmt = toFloat(b["actual_amount"])
			} else {
				paidAmt = expected
			}
		} else {
			remAmt = expected
		}
		totalExpected += expected
		totalPaid += paidAmt
		totalRemaining += remAmt

		label := strings.TrimSpace(toString(b["account_label"]))
		if label == "" {
			label = strings.TrimSpace(toString(b["account_code"]))
		}
		if label == "" {
			label = "Unassigned"
		}
		r, ok := perAcctMap[label]
		if !ok {
			r = &acctRollup{AccountLabel: label}
			perAcctMap[label] = r
		}
		r.Expected += expected
		r.Paid += paidAmt
		r.Remaining += remAmt
		r.BillCount++
	}

	keys := make([]string, 0, len(perAcctMap))
	for k := range perAcctMap {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return strings.ToLower(keys[i]) < strings.ToLower(keys[j])
	})

	perAccount := make([]map[string]any, 0, len(keys))
	byAccount := make(map[string]any, len(keys))
	for _, k := range keys {
		r := perAcctMap[k]
		entry := map[string]any{
			"account_label": r.AccountLabel,
			"expected":      round2(r.Expected),
			"paid":          round2(r.Paid),
			"remaining":     round2(r.Remaining),
			"bill_count":    r.BillCount,
		}
		perAccount = append(perAccount, entry)
		byAccount[r.AccountLabel] = entry
	}

	var annualTotal, annualPaid, annualRemaining float64
	annualCount := 0
	for _, b := range annualBills {
		if activeVal, exists := b["is_active"]; exists && !toBool(activeVal) {
			continue
		}
		annualCount++
		expected := toFloat(b["expected_amount"])
		if expected == 0 && b["amount"] != nil {
			expected = toFloat(b["amount"])
		}
		isPaid := toBool(b["is_paid"])
		var paidAmt float64
		if isPaid {
			if b["actual_amount"] != nil {
				paidAmt = toFloat(b["actual_amount"])
			} else {
				paidAmt = expected
			}
		} else {
			annualRemaining += expected
		}
		annualTotal += expected
		annualPaid += paidAmt
	}
	annualMonthlyProrated := round2(annualTotal / 12.0)

	return map[string]any{
		"total_expected":              round2(totalExpected),
		"total_paid":                  round2(totalPaid),
		"total_remaining":             round2(totalRemaining),
		"monthly_bill_count":          monthlyCount,
		"monthly_paid_count":          monthlyPaidCount,
		"per_account":                 perAccount,
		"by_account":                  byAccount,
		"annual_total":                round2(annualTotal),
		"annual_paid":                 round2(annualPaid),
		"annual_remaining":            round2(annualRemaining),
		"annual_monthly_prorated":     annualMonthlyProrated,
		"annual_bill_count":           annualCount,
		"combined_monthly_obligation": round2(totalExpected + annualMonthlyProrated),
	}
}

func mcpProratedMonthlyAmount(expected float64, cadence string) float64 {
	switch cadence {
	case "monthly":
		return round2(expected)
	case "quarterly":
		return round2((expected * 4.0) / 12.0)
	case "semi_annual":
		return round2((expected * 2.0) / 12.0)
	case "weekly":
		return round2((expected * 52.0) / 12.0)
	default:
		return round2(expected / 12.0)
	}
}

func mcpPaychecksPerMonth(cadence string) float64 {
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

func (d *Domain) mcpBuildThisMonthBudget(ctx context.Context, ms time.Time) (map[string]any, error) {
	me := mcpNextMonthStart(ms)
	monthStr := ms.Format("2006-01")
	now := time.Now().UTC()
	curMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	daysInMonth := mcpDaysInMonth(ms)

	// Checking accounts only for the zero-based surplus buffer.
	checkingAccts, _ := queryRowsMaps(ctx, d.db, `
		SELECT id, code, name, current_balance
		FROM fin.accounts
		WHERE is_active = TRUE AND account_type = 'checking'
		ORDER BY current_balance DESC, name ASC
	`)
	var liveChecking float64
	for _, a := range checkingAccts {
		liveChecking += toFloat(a["current_balance"])
	}

	// Expected 1st-of-month paychecks from active income_sources.
	var defaultFirstPaychecks float64
	_ = d.db.QueryRow(ctx, `
		SELECT COALESCE(SUM(net_per_paycheck), 0)::float8
		FROM fin.income_sources
		WHERE is_active = TRUE AND is_first_of_month = TRUE
	`).Scan(&defaultFirstPaychecks)

	// Next month budget total (either next month's sheet or main budget baseline).
	var nextMonthTotal float64
	nextMonthSource := "main_budget"
	nextMs := mcpNextMonthStart(ms)
	var nextMBID int64
	if err := d.db.QueryRow(ctx, `SELECT id FROM fin.monthly_budgets WHERE budget_month = $1 LIMIT 1`, nextMs).Scan(&nextMBID); err == nil {
		_ = d.db.QueryRow(ctx, `
			SELECT COALESCE(SUM(expected_amount), 0)::float8
			FROM fin.monthly_budget_lines
			WHERE monthly_budget_id = $1 AND item_kind IN ('bill', 'variable_bucket')
		`, nextMBID).Scan(&nextMonthTotal)
		nextMonthSource = "next_month_sheet"
	} else {
		mainBills, _ := queryRowsMaps(ctx, d.db, `SELECT expected_amount, cadence, item_kind FROM fin.recurring_bills WHERE is_active = TRUE`)
		for _, rb := range mainBills {
			cad := toString(rb["cadence"])
			kind := toString(rb["item_kind"])
			if cad == "monthly" && kind != "sinking_fund" {
				nextMonthTotal += toFloat(rb["expected_amount"])
			}
		}
	}

	mb, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.monthly_budgets WHERE budget_month = $1 LIMIT 1`, ms)
	if err != nil {
		// Preview from Main Budget when no monthly_budgets sheet exists yet.
		previewRows, _ := queryRowsMaps(ctx, d.db, `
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
		pBills := make([]map[string]any, 0)
		pBuckets := make([]map[string]any, 0)
		pSinking := make([]map[string]any, 0)
		var unpaidPrev, bucketsPrev, sinkingPrev float64
		for _, rb := range previewRows {
			cad := toString(rb["cadence"])
			kind := toString(rb["item_kind"])
			exp := toFloat(rb["expected_amount"])
			if cad != "monthly" || kind == "sinking_fund" {
				pr := mcpProratedMonthlyAmount(exp, cad)
				rb["monthly_prorated"] = pr
				sinkingPrev += pr
				pSinking = append(pSinking, rb)
			} else if kind == "variable_bucket" {
				bucketsPrev += exp
				pBuckets = append(pBuckets, rb)
			} else {
				unpaidPrev += exp
				pBills = append(pBills, rb)
			}
		}
		remPrev := round2(unpaidPrev + bucketsPrev)
		surplusPrev := round2(liveChecking - remPrev + defaultFirstPaychecks - nextMonthTotal)
		return map[string]any{
			"exists":                          false,
			"month":                           monthStr,
			"monthly_budget":                  nil,
			"checking_balance":                round2(liveChecking),
			"checking_balance_source":         "live_checking",
			"checking_accounts":               checkingAccts,
			"expected_first_paychecks":        round2(defaultFirstPaychecks),
			"expected_first_paychecks_source": "income_sources",
			"next_month_budget_total":         round2(nextMonthTotal),
			"next_month_source":               nextMonthSource,
			"remaining_this_month":            remPrev,
			"projected_surplus":               surplusPrev,
			"preview": map[string]any{
				"recurring_bills":  pBills,
				"variable_buckets": pBuckets,
				"sinking_funds":    pSinking,
				"total_expected":   round2(unpaidPrev + bucketsPrev + sinkingPrev),
			},
		}, nil
	}

	mbID := toInt64(mb["id"])
	lines, err := queryRowsMaps(ctx, d.db, `
		SELECT
			l.*,
			COALESCE(a.name, NULLIF(l.account_label, ''), 'Unassigned') AS account_name,
			COALESCE(a.code, l.account_label, '') AS account_code,
			c.name AS category_name
		FROM fin.monthly_budget_lines l
		LEFT JOIN fin.accounts a ON a.id = l.account_id
		LEFT JOIN fin.categories c ON c.id = l.category_id
		WHERE l.monthly_budget_id = $1
		ORDER BY l.sort_order ASC, l.due_day ASC NULLS LAST, l.name ASC
	`, mbID)
	if err != nil {
		return nil, err
	}

	monthExpenses, _ := queryRowsMaps(ctx, d.db, `
		SELECT t.id, t.posted_date, t.amount, t.merchant_name, t.description, t.category_id,
		       COALESCE(c.name, 'Uncategorized') AS category_name, a.code AS account_code
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND t.posted_date >= $1 AND t.posted_date < $2
		  AND t.is_transfer = FALSE
		  AND t.amount < 0
		ORDER BY t.posted_date DESC, t.id DESC
	`, ms, me)

	matchedTxIDs := make(map[int64]bool)
	linkedRows, _ := queryRowsMaps(ctx, d.db, `
		SELECT mlt.transaction_id
		FROM fin.monthly_line_transactions mlt
		JOIN fin.monthly_budget_lines l ON l.id = mlt.monthly_budget_line_id
		WHERE l.monthly_budget_id = $1
	`, mbID)
	for _, lr := range linkedRows {
		matchedTxIDs[toInt64(lr["transaction_id"])] = true
	}

	recurringBills := make([]map[string]any, 0)
	variableBuckets := make([]map[string]any, 0)
	sinkingFunds := make([]map[string]any, 0)
	bucketCatIDs := make(map[int64]bool)

	var billsExp, paidBills, unpaidBills, bucketsExp, bucketsSpent, bucketsRem, bucketOverage, sinkingTotal float64

	for _, line := range lines {
		if line["matched_transaction_id"] != nil {
			matchedTxIDs[toInt64(line["matched_transaction_id"])] = true
		}
		kind := toString(line["item_kind"])
		exp := toFloat(line["expected_amount"])

		switch kind {
		case "variable_bucket":
			var catID int64
			if line["category_id"] != nil {
				catID = toInt64(line["category_id"])
				bucketCatIDs[catID] = true
			}
			var spent float64
			txCnt := 0
			for _, tx := range monthExpenses {
				if catID > 0 && tx["category_id"] != nil && toInt64(tx["category_id"]) == catID {
					spent += math.Abs(toFloat(tx["amount"]))
					txCnt++
				}
			}
			rem := math.Max(0, exp-spent)
			over := math.Max(0, spent-exp)
			pctUsed := 0.0
			if exp > 0 {
				pctUsed = round2((spent / exp) * 100.0)
			}
			pace := 0.0
			if ms.Equal(curMonth) {
				dom := max(1, now.Day())
				pace = round2((spent / float64(dom)) * float64(daysInMonth))
			} else if ms.Before(curMonth) {
				pace = round2(spent)
			}
			bucketsExp += exp
			bucketsSpent += spent
			bucketsRem += rem
			bucketOverage += over

			line["spent"] = round2(spent)
			line["tx_count"] = txCnt
			line["remaining"] = round2(rem)
			line["overage"] = round2(over)
			line["pct_used"] = pctUsed
			line["projected_month_end_pace"] = pace
			variableBuckets = append(variableBuckets, line)
		case "sinking_fund":
			sinkingTotal += exp
			sinkingFunds = append(sinkingFunds, line)
		default:
			billsExp += exp
			if toBool(line["is_paid"]) {
				act := exp
				if line["actual_amount"] != nil {
					act = toFloat(line["actual_amount"])
				}
				paidBills += act
			} else {
				unpaidBills += exp
			}
			recurringBills = append(recurringBills, line)
		}
	}

	checkingBal := liveChecking
	checkingSrc := "live_checking"
	if mb["checking_balance_override"] != nil {
		checkingBal = toFloat(mb["checking_balance_override"])
		checkingSrc = "override"
	}
	expectedFirst := defaultFirstPaychecks
	firstSrc := "income_sources"
	if mb["expected_first_paychecks"] != nil {
		expectedFirst = toFloat(mb["expected_first_paychecks"])
		firstSrc = "override"
	}

	remainingThisMonth := round2(unpaidBills + bucketsRem)
	projectedSurplus := round2(checkingBal - remainingThisMonth + expectedFirst - nextMonthTotal)

	discTxs := make([]map[string]any, 0)
	var discTotal float64
	for _, tx := range monthExpenses {
		txID := toInt64(tx["id"])
		if matchedTxIDs[txID] {
			continue
		}
		if tx["category_id"] != nil && bucketCatIDs[toInt64(tx["category_id"])] {
			continue
		}
		discTotal += math.Abs(toFloat(tx["amount"]))
		discTxs = append(discTxs, tx)
	}
	sort.Slice(discTxs, func(i, j int) bool {
		return math.Abs(toFloat(discTxs[i]["amount"])) > math.Abs(toFloat(discTxs[j]["amount"]))
	})
	if len(discTxs) > 25 {
		discTxs = discTxs[:25]
	}

	return map[string]any{
		"exists":                          true,
		"month":                           monthStr,
		"monthly_budget":                  mb,
		"checking_balance":                round2(checkingBal),
		"checking_balance_source":         checkingSrc,
		"checking_accounts":               checkingAccts,
		"recurring_bills":                 recurringBills,
		"variable_buckets":                variableBuckets,
		"sinking_funds":                   sinkingFunds,
		"unpaid_bills_total":              round2(unpaidBills),
		"paid_bills_total":                round2(paidBills),
		"bills_expected_total":            round2(billsExp),
		"buckets_expected_total":          round2(bucketsExp),
		"buckets_spent_total":             round2(bucketsSpent),
		"buckets_remaining_total":         round2(bucketsRem),
		"bucket_overage_total":            round2(bucketOverage),
		"sinking_funds_total":             round2(sinkingTotal),
		"remaining_this_month":            remainingThisMonth,
		"expected_first_paychecks":        round2(expectedFirst),
		"expected_first_paychecks_source": firstSrc,
		"next_month_budget_total":         round2(nextMonthTotal),
		"next_month_source":               nextMonthSource,
		"projected_surplus":               projectedSurplus,
		"discretionary_spending": map[string]any{
			"total":        round2(discTotal),
			"count":        len(discTxs),
			"transactions": discTxs,
		},
	}, nil
}

func mcpSimulateRetirement(currentBalance, contribPerPeriod float64, periodsPerYear, years int, annualReturnRate, safeWithdrawalRate float64) map[string]any {
	if periodsPerYear < 1 {
		periodsPerYear = 12
	}
	if years < 0 {
		years = 0
	}
	if annualReturnRate > 1.0 {
		annualReturnRate /= 100.0
	}
	if safeWithdrawalRate <= 0 {
		safeWithdrawalRate = 0.04
	} else if safeWithdrawalRate > 1.0 {
		safeWithdrawalRate /= 100.0
	}
	periodRate := annualReturnRate / float64(periodsPerYear)

	fvAfter := func(yrs int) (float64, float64) {
		n := yrs * periodsPerYear
		totContrib := contribPerPeriod * float64(n)
		if n == 0 {
			return currentBalance, 0
		}
		if periodRate == 0 {
			return currentBalance + totContrib, totContrib
		}
		gf := math.Pow(1.0+periodRate, float64(n))
		fv := currentBalance*gf + contribPerPeriod*((gf-1.0)/periodRate)
		return fv, totContrib
	}

	curve := make([]map[string]any, 0, years+1)
	for y := 0; y <= years; y++ {
		bal, cCum := fvAfter(y)
		annWD := round2(bal * safeWithdrawalRate)
		curve = append(curve, map[string]any{
			"year":                y,
			"balance":             round2(bal),
			"total_contributions": round2(cCum),
			"total_growth":        round2(bal - currentBalance - cCum),
			"annual_withdrawal":   annWD,
			"monthly_withdrawal":  round2(annWD / 12.0),
		})
	}
	finalFV, finalContrib := fvAfter(years)
	annWD := round2(finalFV * safeWithdrawalRate)
	return map[string]any{
		"current_balance":      round2(currentBalance),
		"contrib_per_period":   round2(contribPerPeriod),
		"periods_per_year":     periodsPerYear,
		"years":                years,
		"annual_return_rate":   round4(annualReturnRate),
		"safe_withdrawal_rate": round4(safeWithdrawalRate),
		"total_contributions":  round2(finalContrib),
		"total_growth":         round2(finalFV - currentBalance - finalContrib),
		"future_value":         round2(finalFV),
		"annual_withdrawal":    annWD,
		"monthly_withdrawal":   round2(annWD / 12.0),
		"yearly_curve":         curve,
	}
}

func (d *Domain) mcpBuildRetirementPlanPayload(ctx context.Context) (map[string]any, error) {
	today := time.Now().UTC()
	plan, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.retirement_plans ORDER BY id ASC LIMIT 1`)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			plan, err = queryRowMap(ctx, d.db, `INSERT INTO fin.retirement_plans DEFAULT VALUES RETURNING *`)
		}
		if err != nil {
			return nil, err
		}
	}
	planID := toInt64(plan["id"])

	investAccts, _ := queryRowsMaps(ctx, d.db, `
		SELECT id, code, name, account_type, current_balance
		FROM fin.accounts
		WHERE is_active = TRUE AND is_asset = TRUE AND account_type IN ('investment', 'retirement')
		ORDER BY current_balance DESC, name ASC
	`)
	var liveInvest float64
	for _, a := range investAccts {
		liveInvest += toFloat(a["current_balance"])
	}

	incSources, _ := queryRowsMaps(ctx, d.db, `
		SELECT id, earner_name, pay_cadence, retirement_contrib_per_paycheck, employer_match_per_paycheck
		FROM fin.income_sources WHERE is_active = TRUE
	`)
	var srcMonthly float64
	for _, s := range incSources {
		srcMonthly += (toFloat(s["retirement_contrib_per_paycheck"]) + toFloat(s["employer_match_per_paycheck"])) * mcpPaychecksPerMonth(toString(s["pay_cadence"]))
	}

	effContrib := srcMonthly
	if plan["monthly_contribution_override"] != nil {
		effContrib = toFloat(plan["monthly_contribution_override"])
	}

	targetDate := parseDateOrToday(toString(plan["target_retirement_date"]))
	yearsToRet := max(0, int(math.Round(targetDate.Sub(today).Hours()/(24.0*365.25))))
	annRet := toFloat(plan["expected_annual_return"])
	if annRet <= 0 {
		annRet = 0.075
	}
	infl := toFloat(plan["inflation_rate"])
	if infl <= 0 {
		infl = 0.028
	}
	swr := toFloat(plan["safe_withdrawal_rate"])
	if swr <= 0 {
		swr = 0.04
	}

	proj := mcpSimulateRetirement(liveInvest, effContrib, 12, yearsToRet, annRet, swr)
	finalNom := toFloat(proj["future_value"])
	deflator := math.Pow(1.0+infl, float64(yearsToRet))
	finalReal := finalNom
	if deflator > 0 {
		finalReal = round2(finalNom / deflator)
	}

	ssMult := func(age int) float64 {
		age = max(62, min(70, age))
		if age <= 67 {
			return 0.70 + float64(age-62)*0.30/5.0
		}
		return 1.00 + float64(age-67)*0.24/3.0
	}
	ss1 := round2(toFloat(plan["ss_earner1_monthly"]) * ssMult(int(toInt64(plan["ss_earner1_claim_age"]))))
	ss2 := round2(toFloat(plan["ss_earner2_monthly"]) * ssMult(int(toInt64(plan["ss_earner2_claim_age"]))))
	monthlySS := round2(ss1 + ss2)
	monthlyPortReal := round2((finalReal * swr) / 12.0)
	totalMonthlyReal := round2(monthlyPortReal + monthlySS)
	targetReal := round2(toFloat(plan["target_monthly_income_today"]))

	goalHistory, _ := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.retirement_goal_history
		WHERE retirement_plan_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT 25
	`, planID)

	return map[string]any{
		"plan":                           plan,
		"investment_accounts":            investAccts,
		"live_investment_balance":        round2(liveInvest),
		"live_monthly_contribution":      round2(srcMonthly),
		"effective_monthly_contribution": round2(effContrib),
		"years_to_retirement":            yearsToRet,
		"projected_portfolio_nominal":    finalNom,
		"projected_portfolio_real":       finalReal,
		"monthly_portfolio_income_real":  monthlyPortReal,
		"monthly_social_security_real":   monthlySS,
		"total_monthly_income_real":      totalMonthlyReal,
		"total_monthly_income_nominal":   round2(totalMonthlyReal * deflator),
		"target_monthly_income_today":    targetReal,
		"monthly_gap_or_surplus_real":    round2(totalMonthlyReal - targetReal),
		"on_track":                       totalMonthlyReal >= targetReal,
		"goal_history":                   goalHistory,
		"projection":                     proj["yearly_curve"],
	}, nil
}

func mcpSimulateDebtStrategy(debts []map[string]any, extraMonthly float64, strategy string) map[string]any {
	type simDebt struct {
		Name            string
		Balance         float64
		StartingBalance float64
		APR             float64
		MinPayment      float64
		InterestPaid    float64
		PaidOffMonth    int
	}
	active := make([]*simDebt, 0, len(debts))
	for i, d := range debts {
		bal := math.Abs(toFloat(d["balance"]))
		if bal <= 0 {
			continue
		}
		apr := toFloat(d["apr"])
		if apr == 0 && d["interest_rate"] != nil {
			apr = toFloat(d["interest_rate"])
		}
		if apr > 1.0 {
			apr /= 100.0
		}
		if apr < 0 {
			apr = 0
		}
		minP := toFloat(d["min_payment"])
		if minP == 0 && d["minimum_payment"] != nil {
			minP = toFloat(d["minimum_payment"])
		}
		if minP < 0 {
			minP = 0
		}
		name := strings.TrimSpace(toString(d["name"]))
		if name == "" {
			name = fmt.Sprintf("Debt %d", i+1)
		}
		active = append(active, &simDebt{
			Name:            name,
			Balance:         round2(bal),
			StartingBalance: round2(bal),
			APR:             apr,
			MinPayment:      round2(minP),
		})
	}

	today := time.Now().UTC()
	if len(active) == 0 {
		return map[string]any{
			"strategy":            strategy,
			"months_to_debt_free": 0,
			"debt_free_date":      today.Format("2006-01-02"),
			"total_interest_paid": 0.0,
			"total_paid":          0.0,
			"payoff_order":        []map[string]any{},
			"capped":              false,
		}
	}

	var totalMin float64
	for _, d := range active {
		totalMin += d.MinPayment
	}
	totalBudget := totalMin + math.Max(0, extraMonthly)

	month := 0
	var totalInterestAll, totalPaidAll float64
	payoffOrder := make([]map[string]any, 0, len(active))

	hasOpen := func() bool {
		for _, d := range active {
			if d.Balance > 0.005 {
				return true
			}
		}
		return false
	}

	for hasOpen() && month < 600 {
		month++
		accrued := make([]float64, len(active))
		var mInterest, mPayment float64

		for i, d := range active {
			if d.Balance <= 0.005 {
				continue
			}
			interest := 0.0
			if d.APR > 0 {
				interest = round2(d.Balance * (d.APR / 12.0))
			}
			accrued[i] = interest
			d.InterestPaid = round2(d.InterestPaid + interest)
			mInterest += interest
		}

		budgetRem := totalBudget
		for i, d := range active {
			if d.Balance <= 0.005 {
				continue
			}
			due := round2(d.Balance + accrued[i])
			pmt := math.Min(due, math.Min(d.MinPayment, budgetRem))
			budgetRem = round2(budgetRem - pmt)
			mPayment += pmt
			intCov := math.Min(pmt, accrued[i])
			unpaidInt := accrued[i] - intCov
			prinRed := pmt - intCov
			d.Balance = round2(d.Balance + unpaidInt - prinRed)
			if d.Balance <= 0.005 {
				d.Balance = 0
				d.PaidOffMonth = month
				payoffOrder = append(payoffOrder, map[string]any{
					"name":                d.Name,
					"starting_balance":    d.StartingBalance,
					"apr":                 round4(d.APR),
					"paid_off_month":      month,
					"paid_off_date":       mcpDateAddMonths(today, month).Format("2006-01-02"),
					"total_interest_paid": d.InterestPaid,
				})
			}
		}

		if budgetRem > 0.005 {
			openIdx := make([]int, 0, len(active))
			for i, d := range active {
				if d.Balance > 0.005 {
					openIdx = append(openIdx, i)
				}
			}
			sort.Slice(openIdx, func(a, b int) bool {
				da, db := active[openIdx[a]], active[openIdx[b]]
				if strategy == "snowball" {
					if da.Balance != db.Balance {
						return da.Balance < db.Balance
					}
					return da.APR > db.APR
				}
				if da.APR != db.APR {
					return da.APR > db.APR
				}
				return da.Balance < db.Balance
			})
			for _, idx := range openIdx {
				if budgetRem <= 0.005 {
					break
				}
				d := active[idx]
				extraPmt := math.Min(d.Balance, budgetRem)
				d.Balance = round2(d.Balance - extraPmt)
				budgetRem = round2(budgetRem - extraPmt)
				mPayment += extraPmt
				if d.Balance <= 0.005 {
					d.Balance = 0
					d.PaidOffMonth = month
					payoffOrder = append(payoffOrder, map[string]any{
						"name":                d.Name,
						"starting_balance":    d.StartingBalance,
						"apr":                 round4(d.APR),
						"paid_off_month":      month,
						"paid_off_date":       mcpDateAddMonths(today, month).Format("2006-01-02"),
						"total_interest_paid": d.InterestPaid,
					})
				}
			}
		}
		totalInterestAll += mInterest
		totalPaidAll += mPayment
	}

	return map[string]any{
		"strategy":            strategy,
		"months_to_debt_free": month,
		"debt_free_date":      mcpDateAddMonths(today, month).Format("2006-01-02"),
		"total_interest_paid": round2(totalInterestAll),
		"total_paid":          round2(totalPaidAll),
		"payoff_order":        payoffOrder,
		"capped":              hasOpen(),
	}
}

func mcpSimulateDebtPayoff(debts []map[string]any, extraMonthly float64) map[string]any {
	av := mcpSimulateDebtStrategy(debts, extraMonthly, "avalanche")
	sb := mcpSimulateDebtStrategy(debts, extraMonthly, "snowball")
	avInt := toFloat(av["total_interest_paid"])
	sbInt := toFloat(sb["total_interest_paid"])
	avM := int(toInt64(av["months_to_debt_free"]))
	sbM := int(toInt64(sb["months_to_debt_free"]))
	return map[string]any{
		"extra_monthly_budget":   round2(extraMonthly),
		"avalanche_payoff_order": av["payoff_order"],
		"snowball_payoff_order":  sb["payoff_order"],
		"comparison": map[string]any{
			"avalanche_months":            avM,
			"avalanche_debt_free_date":    av["debt_free_date"],
			"avalanche_interest":          avInt,
			"avalanche_total_paid":        av["total_paid"],
			"avalanche_capped":            av["capped"],
			"snowball_months":             sbM,
			"snowball_debt_free_date":     sb["debt_free_date"],
			"snowball_interest":           sbInt,
			"snowball_total_paid":         sb["total_paid"],
			"snowball_capped":             sb["capped"],
			"interest_saved_by_avalanche": round2(sbInt - avInt),
			"months_saved_by_avalanche":   sbM - avM,
		},
	}
}

func mcpSimulateMortgage(principal, annualRateRaw float64, termMonths int, escrow, extraPrincipal float64, paymentsMade int, homePrice, explicitPMI, pmiRateRaw float64) map[string]any {
	origPrin := math.Max(0, principal)
	annRate := math.Max(0, annualRateRaw)
	if annRate > 1.0 {
		annRate /= 100.0
	}
	pmiRate := math.Max(0, pmiRateRaw)
	if pmiRate > 1.0 {
		pmiRate /= 100.0
	}
	if paymentsMade > termMonths {
		paymentsMade = termMonths
	}
	today := time.Now().UTC()

	ltvPct := 0.0
	if homePrice > 0 {
		ltvPct = round2((origPrin / homePrice) * 100.0)
	}
	effPMI := 0.0
	if explicitPMI > 0 {
		effPMI = round2(explicitPMI)
	} else if pmiRate > 0 && (homePrice == 0 || ltvPct > 80.0) {
		effPMI = round2((origPrin * pmiRate) / 12.0)
	}
	var pmiDropBal *float64
	if homePrice > 0 {
		v := round2(homePrice * 0.78)
		pmiDropBal = &v
	}

	if origPrin <= 0 {
		return map[string]any{
			"principal":               0.0,
			"remaining_balance":       0.0,
			"monthly_pi":              0.0,
			"monthly_escrow":          round2(escrow),
			"monthly_pmi":             0.0,
			"total_monthly_piti":      round2(escrow),
			"total_monthly_payment":   round2(escrow),
			"months_saved":            0,
			"interest_saved":          0.0,
			"baseline_payoff_date":    today.Format("2006-01-02"),
			"estimated_payoff_date":   today.Format("2006-01-02"),
			"schedule_next_24_months": []map[string]any{},
		}
	}

	monthlyRate := annRate / 12.0
	var monthlyPI float64
	if monthlyRate == 0 {
		monthlyPI = round2(origPrin / float64(termMonths))
	} else {
		f := math.Pow(1.0+monthlyRate, float64(termMonths))
		monthlyPI = round2(origPrin * (monthlyRate * f) / (f - 1.0))
	}

	curBal := origPrin
	for i := 0; i < paymentsMade && curBal > 0; i++ {
		iStep := round2(curBal * monthlyRate)
		pStep := math.Min(curBal, math.Max(0, monthlyPI-iStep))
		curBal = round2(curBal - pStep)
	}

	var curInt, curPrin float64
	if curBal > 0 {
		curInt = round2(curBal * monthlyRate)
		curPrin = math.Min(curBal, math.Max(0, monthlyPI-curInt))
	}
	activePMI := effPMI
	if pmiDropBal != nil && curBal <= *pmiDropBal {
		activePMI = 0
	}

	simRem := func(extra float64, collect int) (int, float64, float64, *int, []map[string]any) {
		bal := curBal
		var totInt, totPMI float64
		var dropM *int
		months := 0
		maxM := max(termMonths-paymentsMade+12, 12)
		sched := make([]map[string]any, 0, collect)
		for bal > 0.005 && months < maxM {
			months++
			pmiNow := 0.0
			if effPMI > 0 {
				if pmiDropBal == nil || bal > *pmiDropBal {
					pmiNow = effPMI
				} else if dropM == nil {
					m := months
					dropM = &m
				}
			}
			intPaid := round2(bal * monthlyRate)
			schedPrin := math.Max(0, monthlyPI-intPaid)
			var prinPaid, exPaid, payPI float64
			if schedPrin >= bal {
				prinPaid = bal
				payPI = round2(prinPaid + intPaid)
			} else {
				prinPaid = schedPrin
				exPaid = math.Min(bal-prinPaid, extra)
				payPI = monthlyPI
			}
			totPrin := prinPaid + exPaid
			bal = round2(math.Max(0, bal-totPrin))
			totInt += intPaid
			totPMI += pmiNow
			if effPMI > 0 && pmiDropBal != nil && dropM == nil && bal <= *pmiDropBal {
				m := months + 1
				dropM = &m
			}
			if months <= collect {
				sched = append(sched, map[string]any{
					"payment_number":  paymentsMade + months,
					"payment_date":    mcpDateAddMonths(today, months).Format("2006-01-02"),
					"payment_pi":      round2(payPI),
					"escrow":          round2(escrow),
					"pmi":             round2(pmiNow),
					"extra_principal": round2(exPaid),
					"total_payment":   round2(payPI + escrow + pmiNow + exPaid),
					"principal_paid":  round2(totPrin),
					"interest_paid":   intPaid,
					"ending_balance":  bal,
				})
			}
		}
		return months, round2(totInt), round2(totPMI), dropM, sched
	}

	baseM, baseInt, _, _, _ := simRem(0, 0)
	accM, accInt, totPMI, pmiDropM, sched24 := simRem(extraPrincipal, 24)
	totalPITI := round2(monthlyPI + escrow + activePMI)

	return map[string]any{
		"principal":                            round2(origPrin),
		"home_price":                           round2(homePrice),
		"ltv_pct":                              ltvPct,
		"annual_interest_rate":                 round4(annRate),
		"term_months":                          termMonths,
		"payments_made":                        paymentsMade,
		"remaining_balance":                    round2(curBal),
		"monthly_pi":                           monthlyPI,
		"monthly_escrow":                       round2(escrow),
		"monthly_pmi":                          activePMI,
		"total_pmi_paid":                       totPMI,
		"pmi_drop_month":                       pmiDropM,
		"total_monthly_piti":                   totalPITI,
		"extra_monthly_principal":              round2(extraPrincipal),
		"total_monthly_payment":                round2(totalPITI + extraPrincipal),
		"current_principal_portion":            round2(curPrin),
		"current_interest_portion":             round2(curInt),
		"baseline_months_remaining":            baseM,
		"accelerated_months_remaining":         accM,
		"months_saved":                         max(0, baseM-accM),
		"baseline_total_interest_remaining":    baseInt,
		"accelerated_total_interest_remaining": accInt,
		"interest_saved":                       round2(math.Max(0, baseInt-accInt)),
		"baseline_payoff_date":                 mcpDateAddMonths(today, baseM).Format("2006-01-02"),
		"estimated_payoff_date":                mcpDateAddMonths(today, accM).Format("2006-01-02"),
		"schedule_next_24_months":              sched24,
	}
}

func (d *Domain) mcpBuildIncomeAndTaxSummary(ctx context.Context, year int) (map[string]any, error) {
	profile, err := queryRowMap(ctx, d.db, `SELECT * FROM fin.tax_year_profiles WHERE tax_year = $1`, year)
	if err != nil {
		profile = map[string]any{
			"tax_year":      year,
			"filing_status": "mfj",
		}
	}

	incomeSources, _ := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.income_sources WHERE is_active = TRUE ORDER BY id ASC`)
	paystubs, _ := queryRowsMaps(ctx, d.db, `
		SELECT * FROM fin.paystubs
		WHERE EXTRACT(YEAR FROM pay_date)::int = $1
		ORDER BY pay_date DESC, id DESC
		LIMIT 60
	`, year)
	taxDocs, _ := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.tax_documents WHERE tax_year = $1 ORDER BY form_type, id`, year)
	adjustments, _ := queryRowsMaps(ctx, d.db, `SELECT * FROM fin.tax_adjustments WHERE tax_year = $1 ORDER BY is_applied DESC, id DESC`, year)

	var grossIncome, pretax401k, pretaxHSA, pretaxOther, fedWithheld, stateWithheld float64
	if len(paystubs) > 0 {
		for _, ps := range paystubs {
			grossIncome += toFloat(ps["gross_pay"])
			pretax401k += toFloat(ps["trad_401k"])
			pretaxHSA += toFloat(ps["hsa_employee"])
			pretaxOther += toFloat(ps["pretax_deductions"])
			fedWithheld += toFloat(ps["federal_tax_withheld"])
			stateWithheld += toFloat(ps["state_tax_withheld"])
		}
	} else {
		for _, src := range incomeSources {
			grossIncome += toFloat(src["gross_annual"]) + toFloat(src["annual_bonus"])
		}
	}

	var appliedPretax, appliedCredits, appliedExtraW4 float64
	for _, adj := range adjustments {
		if !toBool(adj["is_applied"]) {
			continue
		}
		amt := toFloat(adj["amount"])
		switch toString(adj["adjustment_type"]) {
		case "pretax_401k", "hsa_contrib", "student_loan_interest", "other_deduction":
			appliedPretax += amt
		case "other_credit", "dependent_care_2441":
			appliedCredits += amt
		case "w4_extra_withholding":
			appliedExtraW4 += amt
		}
	}

	filingStatus := strings.ToLower(toString(profile["filing_status"]))
	if filingStatus == "" {
		filingStatus = "mfj"
	}
	stdDed := 30000.0
	if filingStatus == "single" || filingStatus == "mfs" {
		stdDed = 15000.0
	} else if filingStatus == "hoh" {
		stdDed = 22500.0
	}

	pretaxTotal := math.Max(pretax401k+pretaxHSA, pretaxOther)
	agi := math.Max(0, grossIncome-pretaxTotal-appliedPretax)
	taxableFed := math.Max(0, agi-stdDed)
	fedTax, marginalRate := mcpComputeFedTax(taxableFed, filingStatus)
	fedTaxNet := math.Max(0, fedTax-appliedCredits)
	fedBalance := round2(fedTaxNet - (fedWithheld + appliedExtraW4))

	// Idaho flat 5.695% baseline state estimate.
	stateTax := round2(taxableFed * 0.05695)
	stateBalance := round2(stateTax - stateWithheld)

	effRate := 0.0
	if grossIncome > 0 {
		effRate = round4(fedTaxNet / grossIncome)
	}

	return map[string]any{
		"tax_year":       year,
		"profile":        profile,
		"income_sources": incomeSources,
		"paystub_count":  len(paystubs),
		"recent_paystubs": func() []map[string]any {
			if len(paystubs) > 10 {
				return paystubs[:10]
			}
			return paystubs
		}(),
		"documents":   taxDocs,
		"adjustments": adjustments,
		"federal": map[string]any{
			"filing_status":         filingStatus,
			"gross_income":          round2(grossIncome),
			"agi":                   round2(agi),
			"standard_deduction":    stdDed,
			"taxable_income":        round2(taxableFed),
			"estimated_tax":         round2(fedTaxNet),
			"withheld":              round2(fedWithheld + appliedExtraW4),
			"balance_due_or_refund": fedBalance,
			"marginal_rate":         marginalRate,
			"effective_rate":        effRate,
		},
		"state_summary": map[string]any{
			"estimated_state_tax":   stateTax,
			"state_withheld":        round2(stateWithheld),
			"balance_due_or_refund": stateBalance,
		},
	}, nil
}

func mcpComputeFedTax(taxable float64, filingStatus string) (float64, float64) {
	type bracket struct {
		cap  float64
		rate float64
	}
	brackets := []bracket{
		{23850, 0.10},
		{96950, 0.12},
		{206700, 0.22},
		{394600, 0.24},
		{501050, 0.32},
		{751600, 0.35},
		{math.MaxFloat64, 0.37},
	}
	if filingStatus == "single" || filingStatus == "mfs" {
		brackets = []bracket{
			{11925, 0.10},
			{48475, 0.12},
			{103350, 0.22},
			{197300, 0.24},
			{250525, 0.32},
			{626350, 0.35},
			{math.MaxFloat64, 0.37},
		}
	}
	var tax, prev, marginal float64
	for _, b := range brackets {
		if taxable <= prev {
			break
		}
		slice := math.Min(taxable, b.cap) - prev
		tax += slice * b.rate
		marginal = b.rate
		prev = b.cap
	}
	return round2(tax), marginal
}

func mcpEstimateTaxAdjustmentSavings(adjType string, amount float64, stateCode string) (float64, float64) {
	amt := math.Max(0, amount)
	switch adjType {
	case "other_credit", "dependent_care_2441":
		return round2(amt), 0
	case "state_529":
		rate := 0.05695
		if stateCode == "UT" {
			rate = 0.0455
		}
		return 0, round2(amt * rate)
	case "w4_extra_withholding":
		return 0, 0
	default:
		return round2(amt * 0.22), round2(amt * 0.05695)
	}
}

func mcpPatternMatches(pattern, text string) bool {
	pat := strings.TrimSpace(pattern)
	if pat == "" || text == "" {
		return false
	}
	explicitRegex := false
	lowPat := strings.ToLower(pat)
	if strings.HasPrefix(lowPat, "regex:") {
		pat = strings.TrimSpace(pat[6:])
		explicitRegex = true
	} else if strings.HasPrefix(lowPat, "re:") {
		pat = strings.TrimSpace(pat[3:])
		explicitRegex = true
	}
	if explicitRegex || mcpRegexHintRe.MatchString(pat) {
		if re, err := regexp.Compile("(?i)" + pat); err == nil {
			return re.MatchString(text)
		}
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(pat))
}

func (d *Domain) mcpApplyCategorizationRules(ctx context.Context) (int, error) {
	var uncatID *int64
	var uid int64
	if err := d.db.QueryRow(ctx, `SELECT id FROM fin.categories WHERE name = 'Uncategorized' AND is_active = TRUE LIMIT 1`).Scan(&uid); err == nil {
		uncatID = &uid
	}

	rules, err := queryRowsMaps(ctx, d.db, `
		SELECT id, match_pattern, match_field, category_id, set_merchant_name, mark_transfer
		FROM fin.categorization_rules
		WHERE is_active = TRUE
		ORDER BY priority ASC, id ASC
	`)
	if err != nil {
		return 0, err
	}

	var txs []map[string]any
	if uncatID != nil {
		txs, err = queryRowsMaps(ctx, d.db, `
			SELECT id, merchant_name, description, category_id, is_transfer
			FROM fin.transactions
			WHERE category_id IS NULL OR category_id = $1
		`, *uncatID)
	} else {
		txs, err = queryRowsMaps(ctx, d.db, `
			SELECT id, merchant_name, description, category_id, is_transfer
			FROM fin.transactions
			WHERE category_id IS NULL
		`)
	}
	if err != nil {
		return 0, err
	}

	updated := 0
	for _, tx := range txs {
		merchant := toString(tx["merchant_name"])
		desc := toString(tx["description"])
		combined := strings.TrimSpace(merchant + " " + desc)
		for _, rule := range rules {
			field := toString(rule["match_field"])
			haystack := combined
			if field == "merchant" {
				haystack = merchant
			} else if field == "description" {
				haystack = desc
			}
			if !mcpPatternMatches(toString(rule["match_pattern"]), haystack) {
				continue
			}
			catID := toInt64(rule["category_id"])
			var newMerch any
			if sm := strings.TrimSpace(toString(rule["set_merchant_name"])); sm != "" {
				newMerch = sm
			}
			markTransfer := toBool(tx["is_transfer"]) || toBool(rule["mark_transfer"])
			_, uerr := d.db.Exec(ctx, `
				UPDATE fin.transactions
				SET category_id = $1,
				    merchant_name = COALESCE($2, merchant_name),
				    is_transfer = $3,
				    updated_at = NOW()
				WHERE id = $4
			`, catID, newMerch, markTransfer, toInt64(tx["id"]))
			if uerr == nil {
				updated++
			}
			break
		}
	}
	return updated, nil
}

func mcpNormalizeMerchant(name string) string {
	s := strings.ToLower(name)
	s = regexp.MustCompile(`[#*]\s*\d+`).ReplaceAllString(s, " ")
	s = regexp.MustCompile(`\b(inc|llc|corp|co|store|pos|debit|purchase|card|ach|web|pmt)\b`).ReplaceAllString(s, " ")
	s = regexp.MustCompile(`[^a-z0-9\s]+`).ReplaceAllString(s, " ")
	return strings.TrimSpace(regexp.MustCompile(`\s+`).ReplaceAllString(s, " "))
}

func mcpMerchantSimilarity(a, b string) float64 {
	na := mcpNormalizeMerchant(a)
	nb := mcpNormalizeMerchant(b)
	if na == "" || nb == "" {
		return 0
	}
	if na == nb {
		return 1.0
	}
	if (strings.Contains(na, nb) || strings.Contains(nb, na)) && min(len(na), len(nb)) >= 4 {
		return 0.90
	}
	ta := make(map[string]bool)
	for _, w := range strings.Fields(na) {
		if len(w) >= 2 {
			ta[w] = true
		}
	}
	tb := make(map[string]bool)
	for _, w := range strings.Fields(nb) {
		if len(w) >= 2 {
			tb[w] = true
		}
	}
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	overlap := 0
	for w := range ta {
		if tb[w] {
			overlap++
		}
	}
	return (float64(overlap) / float64(min(len(ta), len(tb)))) * 0.92
}

func (d *Domain) mcpMatchReceiptToTransaction(ctx context.Context, receiptID int64) (*int64, float64) {
	rcpt, err := queryRowMap(ctx, d.db, `SELECT id, merchant_name, receipt_date, total FROM fin.receipts WHERE id = $1 LIMIT 1`, receiptID)
	if err != nil {
		return nil, 0
	}
	rDate := parseDateOrToday(toString(rcpt["receipt_date"]))
	rTotal := math.Abs(round2(toFloat(rcpt["total"])))
	rMerch := toString(rcpt["merchant_name"])
	startD := rDate.AddDate(0, 0, -4)
	endD := rDate.AddDate(0, 0, 4)

	cands, err := queryRowsMaps(ctx, d.db, `
		SELECT t.id, t.posted_date, t.transacted_date, t.amount, t.merchant_name,
		       t.description, COALESCE(c.name, '') AS category_name
		FROM fin.transactions t
		JOIN fin.accounts a ON a.id = t.account_id
		LEFT JOIN fin.categories c ON c.id = t.category_id
		WHERE a.is_active = TRUE
		  AND (t.posted_date BETWEEN $1 AND $2 OR t.transacted_date BETWEEN $1 AND $2)
		  AND t.amount < 0
		  AND t.is_transfer = FALSE
		  AND NOT EXISTS (
		      SELECT 1 FROM fin.receipts r
		      WHERE r.matched_transaction_id = t.id AND r.id <> $3
		  )
		ORDER BY t.posted_date ASC, t.id ASC
	`, startD, endD, receiptID)
	if err != nil {
		return nil, 0
	}

	var bestID int64
	bestConf := 0.0
	for _, tx := range cands {
		txAmt := math.Abs(round2(toFloat(tx["amount"])))
		diff := math.Abs(txAmt - rTotal)
		usedTip := false
		var amtScore float64
		if diff <= 0.05 {
			amtScore = 1.0 - diff
		} else if rTotal > 0 && txAmt > rTotal && (txAmt-rTotal)/rTotal <= 0.25 {
			usedTip = true
			tipPct := (txAmt - rTotal) / rTotal
			base := 0.76
			if strings.Contains(strings.ToLower(toString(tx["category_name"])), "dining") {
				base = 0.84
			}
			amtScore = base - tipPct*0.20
		} else {
			continue
		}
		mScore := math.Max(
			mcpMerchantSimilarity(rMerch, toString(tx["merchant_name"])),
			mcpMerchantSimilarity(rMerch, toString(tx["description"])),
		)
		if usedTip && mScore < 0.45 {
			continue
		}
		postD := parseDateOrToday(toString(tx["posted_date"]))
		daysDiff := math.Abs(postD.Sub(rDate).Hours()) / 24.0
		if daysDiff > 4 {
			continue
		}
		dateScore := math.Max(0, 1.0-daysDiff*0.08)
		conf := math.Min(0.9999, 0.50*amtScore+0.35*mScore+0.15*dateScore)
		if conf > bestConf {
			bestConf = conf
			bestID = toInt64(tx["id"])
		}
	}
	if bestID == 0 || bestConf < 0.55 {
		return nil, 0
	}
	rc := round4(bestConf)
	_, _ = d.db.Exec(ctx, `
		UPDATE fin.receipts
		SET matched_transaction_id = $1, match_confidence = $2, status = 'matched', updated_at = NOW()
		WHERE id = $3
	`, bestID, rc, receiptID)
	return &bestID, rc
}

// ---------------------------------------------------------------------------
// Self-contained MCP Apps (ui://) HTML Widgets (text/html;profile=mcp-app)
// ---------------------------------------------------------------------------

const mcpSharedCSS = `
:root {
  --bg: #0b1220;
  --surface: #121c2e;
  --surface-2: #18253d;
  --border: rgba(148, 163, 184, 0.18);
  --text: #e2e8f0;
  --muted: #94a3b8;
  --emerald: #34d399;
  --emerald-bg: rgba(52, 211, 153, 0.14);
  --rose: #fb7185;
  --rose-bg: rgba(251, 113, 133, 0.14);
  --amber: #fbbf24;
  --amber-bg: rgba(251, 191, 36, 0.14);
  --sky: #38bdf8;
  --sky-bg: rgba(56, 189, 248, 0.14);
}
* { box-sizing: border-box; }
body {
  margin: 0;
  padding: 14px;
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
  background: var(--bg);
  color: var(--text);
  font-size: 13.5px;
  line-height: 1.45;
}
.stack { display: flex; flex-direction: column; gap: 12px; }
.row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.row-between { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
.grid-kpi { display: grid; grid-template-columns: repeat(auto-fit, minmax(140px, 1fr)); gap: 10px; }
.card {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: 12px;
  padding: 12px 14px;
}
.kpi {
  background: var(--surface-2);
  border: 1px solid var(--border);
  border-radius: 10px;
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.kpi.accent { border-color: rgba(52, 211, 153, 0.45); background: rgba(16, 185, 129, 0.08); }
.kpi-label { font-size: 11px; text-transform: uppercase; letter-spacing: 0.04em; color: var(--muted); font-weight: 600; }
.kpi-val { font-size: 19px; font-weight: 700; font-variant-numeric: tabular-nums; }
.kpi-sub { font-size: 11.5px; color: var(--muted); }
.pos { color: var(--emerald); }
.neg { color: var(--rose); }
.warn { color: var(--amber); }
.sky { color: var(--sky); }
.muted { color: var(--muted); }
.num { font-variant-numeric: tabular-nums; }
.badge {
  display: inline-flex; align-items: center; padding: 2px 7px; border-radius: 999px;
  font-size: 11px; font-weight: 600; background: var(--surface-2); border: 1px solid var(--border);
}
.badge-sky { color: var(--sky); background: var(--sky-bg); border-color: rgba(56, 189, 248, 0.3); }
.badge-green { color: var(--emerald); background: var(--emerald-bg); border-color: rgba(52, 211, 153, 0.3); }
.badge-amber { color: var(--amber); background: var(--amber-bg); border-color: rgba(251, 191, 36, 0.3); }
.badge-red { color: var(--rose); background: var(--rose-bg); border-color: rgba(251, 113, 133, 0.3); }
.btn {
  appearance: none; border: 1px solid var(--border); background: var(--surface-2); color: var(--text);
  border-radius: 8px; padding: 5px 10px; font-size: 12px; font-weight: 600; cursor: pointer;
}
.btn:hover:not(:disabled) { border-color: var(--sky); color: #fff; }
.btn:disabled { opacity: 0.5; cursor: not-allowed; }
.btn-primary { background: var(--emerald); color: #052e16; border-color: var(--emerald); }
.btn-primary:hover:not(:disabled) { filter: brightness(1.06); color: #052e16; }
table { width: 100%; border-collapse: collapse; font-size: 12.5px; }
th, td { padding: 7px 8px; border-bottom: 1px solid var(--border); text-align: left; }
th { color: var(--muted); font-size: 11px; text-transform: uppercase; letter-spacing: 0.04em; }
.right { text-align: right; }
.progress { height: 6px; border-radius: 999px; background: rgba(148, 163, 184, 0.16); overflow: hidden; }
.progress > div { height: 100%; background: var(--emerald); transition: width 0.2s ease; }
.status-bar { font-size: 12px; color: var(--muted); min-height: 18px; }
.check-btn {
  width: 22px; height: 22px; border-radius: 6px; border: 1.5px solid var(--border);
  background: var(--surface-2); color: #052e16; font-weight: 800; cursor: pointer;
  display: inline-flex; align-items: center; justify-content: center;
}
.check-btn.paid { background: var(--emerald); border-color: var(--emerald); }
input[type="range"] { accent-color: var(--emerald); width: 100%; }
`

const mcpAppBridgeJS = `
const McpAppBridge = (() => {
  let reqId = 1;
  const pending = new Map();
  let onResultCb = null;

  function post(msg) {
    if (window.parent && window.parent !== window) {
      window.parent.postMessage(msg, '*');
    }
  }

  function request(method, params) {
    const id = reqId++;
    return new Promise((resolve, reject) => {
      pending.set(id, { resolve, reject });
      post({ jsonrpc: '2.0', id, method, params: params || {} });
      setTimeout(() => {
        if (pending.has(id)) {
          pending.delete(id);
          reject(new Error('Host timed out on ' + method));
        }
      }, 20000);
    });
  }

  function notify(method, params) {
    post({ jsonrpc: '2.0', method, params: params || {} });
  }

  function parseToolPayload(params) {
    if (!params) return null;
    if (params.structuredContent && typeof params.structuredContent === 'object') {
      return params.structuredContent;
    }
    const content = params.content || (params.result && params.result.content);
    if (Array.isArray(content)) {
      for (const part of content) {
        if (part && part.type === 'text' && typeof part.text === 'string') {
          try { return JSON.parse(part.text); } catch (_) {}
        }
      }
    }
    if (typeof params === 'object' && !Array.isArray(params)) return params;
    return null;
  }

  window.addEventListener('message', (ev) => {
    const msg = ev.data;
    if (!msg || typeof msg !== 'object') return;
    if (msg.id && pending.has(msg.id)) {
      const p = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) p.reject(new Error(msg.error.message || 'RPC error'));
      else p.resolve(msg.result);
      return;
    }
    if (msg.method === 'ui/notifications/tool-result' || msg.method === 'notifications/tool-result') {
      const data = parseToolPayload(msg.params);
      if (data && onResultCb) {
        onResultCb(data);
        reportSize();
      }
    }
  });

  function reportSize() {
    requestAnimationFrame(() => {
      const h = Math.max(260, document.documentElement.scrollHeight + 8);
      notify('ui/notifications/size-changed', { height: h });
    });
  }

  async function init(appName, onResult) {
    onResultCb = onResult;
    try {
      await request('ui/initialize', {
        protocolVersion: '2026-01-26',
        appInfo: { name: appName, version: '2.0.0' },
        appCapabilities: {}
      });
      notify('ui/notifications/initialized', {});
    } catch (_) {
      // Standalone preview or host without handshake
    }
    reportSize();
  }

  async function callTool(name, args) {
    const res = await request('tools/call', { name, arguments: args || {} });
    return parseToolPayload(res) || res;
  }

  function sendMessage(text) {
    return request('ui/message', {
      role: 'user',
      content: [{ type: 'text', text }]
    }).catch(() => {});
  }

  function fmtMoney(n, whole) {
    const num = Number(n || 0);
    return new Intl.NumberFormat('en-US', {
      style: 'currency',
      currency: 'USD',
      minimumFractionDigits: whole ? 0 : 2,
      maximumFractionDigits: whole ? 0 : 2
    }).format(num);
  }

  function el(tag, attrs, children) {
    const node = document.createElement(tag);
    if (attrs) {
      for (const [k, v] of Object.entries(attrs)) {
        if (k === 'className') node.className = v;
        else if (k === 'text') node.textContent = v;
        else if (k.startsWith('on') && typeof v === 'function') node.addEventListener(k.slice(2).toLowerCase(), v);
        else if (v !== null && v !== undefined) node.setAttribute(k, String(v));
      }
    }
    if (Array.isArray(children)) {
      for (const c of children) {
        if (c !== null && c !== undefined) node.appendChild(typeof c === 'string' ? document.createTextNode(c) : c);
      }
    }
    return node;
  }

  return { init, callTool, sendMessage, reportSize, fmtMoney, el };
})();
`

func renderMCPDashboardHTML() string {
	return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>Household Financial Overview</title>
<style>` + mcpSharedCSS + `</style>
</head>
<body>
<div id="app" class="stack">
  <div class="card"><span class="muted">Waiting for financial overview data from MCP…</span></div>
</div>
<script>` + mcpAppBridgeJS + `
let currentData = null;

function render(data) {
  currentData = data;
  const root = document.getElementById('app');
  root.textContent = '';
  const nw = data.net_worth || {};
  const cf = data.month_cash_flow || {};
  const out = data.monthly_outgoing || {};
  const accts = Array.isArray(data.accounts) ? data.accounts : [];

  const header = McpAppBridge.el('div', { className: 'row-between' }, [
    McpAppBridge.el('div', {}, [
      McpAppBridge.el('strong', { text: 'Household Financial Overview · ' + (data.month || '') }),
      McpAppBridge.el('div', { className: 'kpi-sub', text: accts.length + ' active accounts' + (data.hidden_accounts_count ? ' · ' + data.hidden_accounts_count + ' hidden' : '') })
    ]),
    McpAppBridge.el('div', { className: 'row' }, [
      McpAppBridge.el('button', {
        className: 'btn',
        text: 'Refresh',
        onClick: async () => {
          try {
            const fresh = await McpAppBridge.callTool('get_financial_overview', { month: data.month });
            if (fresh && fresh.net_worth) render(fresh);
          } catch (_) {}
        }
      }),
      McpAppBridge.el('button', {
        className: 'btn btn-primary',
        text: 'Open Bills Checklist',
        onClick: () => McpAppBridge.sendMessage('Show me my interactive monthly bills checklist for ' + (data.month || 'this month'))
      })
    ])
  ]);
  root.appendChild(header);

  const kpis = McpAppBridge.el('div', { className: 'grid-kpi' }, [
    McpAppBridge.el('div', { className: 'kpi accent' }, [
      McpAppBridge.el('span', { className: 'kpi-label', text: 'Net Worth' }),
      McpAppBridge.el('span', { className: 'kpi-val num', text: McpAppBridge.fmtMoney(nw.total, true) }),
      McpAppBridge.el('span', { className: 'kpi-sub', text: 'Assets ' + McpAppBridge.fmtMoney(nw.assets, true) + ' · Debt ' + McpAppBridge.fmtMoney(nw.liabilities, true) })
    ]),
    McpAppBridge.el('div', { className: 'kpi' }, [
      McpAppBridge.el('span', { className: 'kpi-label', text: 'Liquid Cash' }),
      McpAppBridge.el('span', { className: 'kpi-val num pos', text: McpAppBridge.fmtMoney(nw.liquid_cash, true) }),
      McpAppBridge.el('span', { className: 'kpi-sub', text: 'Investments ' + McpAppBridge.fmtMoney(nw.investments, true) })
    ]),
    McpAppBridge.el('div', { className: 'kpi' }, [
      McpAppBridge.el('span', { className: 'kpi-label', text: 'Known Monthly Bills' }),
      McpAppBridge.el('span', { className: 'kpi-val num warn', text: McpAppBridge.fmtMoney(out.total_remaining, false) }),
      McpAppBridge.el('span', { className: 'kpi-sub', text: 'Remaining of ' + McpAppBridge.fmtMoney(out.total_expected, false) + ' (' + McpAppBridge.fmtMoney(out.total_paid, false) + ' paid)' })
    ]),
    McpAppBridge.el('div', { className: 'kpi' }, [
      McpAppBridge.el('span', { className: 'kpi-label', text: 'Month Cash Flow' }),
      McpAppBridge.el('span', { className: 'kpi-val num ' + ((cf.net || 0) >= 0 ? 'pos' : 'neg'), text: McpAppBridge.fmtMoney(cf.net, false) }),
      McpAppBridge.el('span', { className: 'kpi-sub', text: 'In ' + McpAppBridge.fmtMoney(cf.inflow, true) + ' · Out ' + McpAppBridge.fmtMoney(cf.spending, true) })
    ])
  ]);
  root.appendChild(kpis);

  const table = McpAppBridge.el('table', {}, [
    McpAppBridge.el('thead', {}, [
      McpAppBridge.el('tr', {}, [
        McpAppBridge.el('th', { text: 'Code' }),
        McpAppBridge.el('th', { text: 'Account' }),
        McpAppBridge.el('th', { text: 'Type' }),
        McpAppBridge.el('th', { className: 'right', text: 'Balance' })
      ])
    ]),
    McpAppBridge.el('tbody', {}, accts.map((a) =>
      McpAppBridge.el('tr', {}, [
        McpAppBridge.el('td', {}, [McpAppBridge.el('span', { className: 'badge badge-sky', text: a.code || '' })]),
        McpAppBridge.el('td', { text: (a.name || '') + (a.institution_name ? ' · ' + a.institution_name : '') }),
        McpAppBridge.el('td', { className: 'muted', text: String(a.account_type || '').replace('_', ' ') }),
        McpAppBridge.el('td', {
          className: 'right num ' + (a.is_asset ? 'pos' : 'neg'),
          text: McpAppBridge.fmtMoney(Math.abs(Number(a.current_balance || 0)), false)
        })
      ])
    ))
  ]);

  root.appendChild(McpAppBridge.el('div', { className: 'card' }, [
    McpAppBridge.el('div', { className: 'row-between', style: 'margin-bottom:8px;' }, [
      McpAppBridge.el('strong', { text: 'Active Accounts' }),
      McpAppBridge.el('button', {
        className: 'btn',
        text: 'Simulate Debt Payoff →',
        onClick: () => McpAppBridge.sendMessage('Run simulate_debt_payoff on my live liabilities and show me the interactive planner')
      })
    ]),
    table
  ]));
  McpAppBridge.reportSize();
}

McpAppBridge.init('budget-dashboard', render);
</script>
</body>
</html>`
}

func renderMCPBillsHTML() string {
	return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>Monthly Bills Checklist</title>
<style>` + mcpSharedCSS + `</style>
</head>
<body>
<div id="app" class="stack">
  <div class="card"><span class="muted">Loading monthly bills checklist from MCP…</span></div>
</div>
<script>` + mcpAppBridgeJS + `
let state = { data: null, filter: 'all', busyId: null, statusText: '' };

async function togglePaid(bill) {
  if (state.busyId !== null) return;
  state.busyId = bill.id;
  state.statusText = (bill.is_paid ? 'Unmarking ' : 'Marking paid: ') + bill.name + '…';
  render();
  try {
    await McpAppBridge.callTool('mark_bill_paid', {
      bill_id: bill.id,
      is_paid: !bill.is_paid,
      month: state.data.month
    });
    const fresh = await McpAppBridge.callTool('get_monthly_obligations', { month: state.data.month });
    if (fresh && fresh.monthly_bills) {
      state.data = fresh;
      state.statusText = 'Updated ' + bill.name + ' (' + (!bill.is_paid ? 'Paid' : 'Unpaid') + ').';
    }
  } catch (err) {
    state.statusText = 'Could not update bill: ' + (err && err.message ? err.message : 'host blocked write');
  } finally {
    state.busyId = null;
    render();
  }
}

function render(incoming) {
  if (incoming) state.data = incoming;
  const data = state.data;
  if (!data) return;
  const root = document.getElementById('app');
  root.textContent = '';

  const summary = data.summary || {};
  const bills = Array.isArray(data.monthly_bills) ? data.monthly_bills : [];
  const byAcct = summary.by_account || {};
  const paidCount = bills.filter((b) => b.is_paid).length;
  const filtered = bills.filter((b) => {
    if (state.filter === 'unpaid') return !b.is_paid;
    if (state.filter === 'paid') return Boolean(b.is_paid);
    return true;
  });

  root.appendChild(McpAppBridge.el('div', { className: 'row-between' }, [
    McpAppBridge.el('div', {}, [
      McpAppBridge.el('strong', { text: 'Monthly Bills · ' + (data.month || '') }),
      McpAppBridge.el('div', { className: 'kpi-sub', text: paidCount + ' of ' + bills.length + ' paid · Click any checkbox to update live' })
    ]),
    McpAppBridge.el('div', { className: 'row' }, ['all', 'unpaid', 'paid'].map((f) =>
      McpAppBridge.el('button', {
        className: 'btn ' + (state.filter === f ? 'btn-primary' : ''),
        text: f === 'all' ? 'All (' + bills.length + ')' : f === 'unpaid' ? 'Unpaid (' + (bills.length - paidCount) + ')' : 'Paid (' + paidCount + ')',
        onClick: () => { state.filter = f; render(); }
      })
    ))
  ]));

  const acctCards = Object.entries(byAcct).map(([acct, row]) => {
    const exp = Number(row.expected || 0);
    const paid = Number(row.paid || 0);
    const rem = Number(row.remaining || 0);
    const pct = exp > 0 ? Math.min(100, Math.round((paid / exp) * 100)) : 0;
    const fill = McpAppBridge.el('div', { style: 'width:' + pct + '%' });
    return McpAppBridge.el('div', { className: 'kpi' }, [
      McpAppBridge.el('div', { className: 'row-between' }, [
        McpAppBridge.el('span', { className: 'badge badge-sky', text: acct }),
        McpAppBridge.el('span', { className: 'kpi-sub', text: pct + '% paid' })
      ]),
      McpAppBridge.el('span', { className: 'kpi-val num ' + (rem > 0 ? 'warn' : 'pos'), text: McpAppBridge.fmtMoney(rem, false) }),
      McpAppBridge.el('span', { className: 'kpi-sub', text: 'Remaining of ' + McpAppBridge.fmtMoney(exp, false) }),
      McpAppBridge.el('div', { className: 'progress' }, [fill])
    ]);
  });

  if (acctCards.length > 0) {
    root.appendChild(McpAppBridge.el('div', { className: 'grid-kpi' }, acctCards));
  }

  if (state.statusText) {
    root.appendChild(McpAppBridge.el('div', { className: 'status-bar', text: state.statusText }));
  }

  const tbody = McpAppBridge.el('tbody', {}, filtered.map((b) => {
    const btn = McpAppBridge.el('button', {
      className: 'check-btn ' + (b.is_paid ? 'paid' : ''),
      text: b.is_paid ? '✓' : '',
      disabled: state.busyId === b.id ? 'disabled' : null,
      title: b.is_paid ? 'Mark unpaid' : 'Mark paid',
      onClick: () => togglePaid(b)
    });
    return McpAppBridge.el('tr', {}, [
      McpAppBridge.el('td', {}, [btn]),
      McpAppBridge.el('td', { className: 'muted num', text: b.due_day ? 'Day ' + b.due_day : '—' }),
      McpAppBridge.el('td', {}, [McpAppBridge.el('span', { className: 'badge badge-sky', text: b.account_label || 'Unassigned' })]),
      McpAppBridge.el('td', { text: b.name || '' }),
      McpAppBridge.el('td', {
        className: 'right num ' + (b.is_paid ? 'pos' : ''),
        text: McpAppBridge.fmtMoney(b.actual_amount != null ? b.actual_amount : b.expected_amount, false)
      })
    ]);
  }));

  root.appendChild(McpAppBridge.el('div', { className: 'card' }, [
    McpAppBridge.el('table', {}, [
      McpAppBridge.el('thead', {}, [
        McpAppBridge.el('tr', {}, [
          McpAppBridge.el('th', { text: 'Paid' }),
          McpAppBridge.el('th', { text: 'Due' }),
          McpAppBridge.el('th', { text: 'Acct' }),
          McpAppBridge.el('th', { text: 'Bill' }),
          McpAppBridge.el('th', { className: 'right', text: 'Amount' })
        ])
      ]),
      tbody
    ])
  ]));
  McpAppBridge.reportSize();
}

McpAppBridge.init('budget-bills', render);
</script>
</body>
</html>`
}

func renderMCPDebtPlannerHTML() string {
	return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>Debt Avalanche vs Snowball Planner</title>
<style>` + mcpSharedCSS + `</style>
</head>
<body>
<div id="app" class="stack">
  <div class="card"><span class="muted">Loading live household debts from MCP…</span></div>
</div>
<script>` + mcpAppBridgeJS + `
let state = {
  debts: [],
  extraMonthly: 500,
  strategy: 'avalanche',
  included: new Set(),
  serverSummary: null
};

function simulateClient(items, extra, strategy) {
  const active = items.filter((d) => d.balance > 0 && d.min_payment > 0).map((d) => ({ ...d, rem: Number(d.balance) }));
  if (active.length === 0) return { months: 0, total_interest: 0, order: [] };
  let month = 0;
  let totalInterest = 0;
  const order = [];
  const cap = 480;
  while (month < cap && active.some((d) => d.rem > 0.01)) {
    month += 1;
    let pool = Number(extra || 0);
    for (const d of active) {
      if (d.rem <= 0.01) {
        pool += Number(d.min_payment);
        continue;
      }
      const interest = d.rem * (Number(d.apr || 0) / 12);
      totalInterest += interest;
      d.rem += interest;
      const pmt = Math.min(d.rem, Number(d.min_payment));
      d.rem -= pmt;
      if (d.rem <= 0.01) {
        d.rem = 0;
        order.push({ name: d.name, month, apr: d.apr });
      }
    }
    const remaining = active.filter((d) => d.rem > 0.01);
    remaining.sort((a, b) => strategy === 'avalanche' ? (b.apr - a.apr || a.rem - b.rem) : (a.rem - b.rem || b.apr - a.apr));
    for (const d of remaining) {
      if (pool <= 0.01) break;
      const applied = Math.min(d.rem, pool);
      d.rem -= applied;
      pool -= applied;
      if (d.rem <= 0.01) {
        d.rem = 0;
        order.push({ name: d.name, month, apr: d.apr });
      }
    }
  }
  return { months: month, total_interest: totalInterest, order };
}

function payoffDate(months) {
  if (!months) return 'Paid off';
  const d = new Date();
  d.setMonth(d.getMonth() + months);
  return d.toLocaleDateString('en-US', { month: 'short', year: 'numeric' });
}

function initFromTool(data) {
  state.serverSummary = data;
  state.debts = Array.isArray(data.debts) ? data.debts : [];
  state.extraMonthly = Number(data.extra_monthly_payment ?? 500);
  state.included = new Set(state.debts.filter((d) => d.included !== false).map((d) => d.name));
  render();
}

function render() {
  const root = document.getElementById('app');
  root.textContent = '';
  const selected = state.debts.filter((d) => state.included.has(d.name));
  const av = simulateClient(selected, state.extraMonthly, 'avalanche');
  const sb = simulateClient(selected, state.extraMonthly, 'snowball');
  const activeRes = state.strategy === 'avalanche' ? av : sb;
  const totalBal = selected.reduce((s, d) => s + Number(d.balance || 0), 0);
  const interestDiff = Math.max(0, sb.total_interest - av.total_interest);

  root.appendChild(McpAppBridge.el('div', { className: 'row-between' }, [
    McpAppBridge.el('div', {}, [
      McpAppBridge.el('strong', { text: 'Debt Avalanche vs. Snowball Planner' }),
      McpAppBridge.el('div', { className: 'kpi-sub', text: 'Pre-loaded from live household accounts · Drag slider to test extra monthly payments' })
    ]),
    McpAppBridge.el('div', { className: 'row' }, [
      McpAppBridge.el('button', {
        className: 'btn ' + (state.strategy === 'avalanche' ? 'btn-primary' : ''),
        text: 'Avalanche (Highest APR)',
        onClick: () => { state.strategy = 'avalanche'; render(); }
      }),
      McpAppBridge.el('button', {
        className: 'btn ' + (state.strategy === 'snowball' ? 'btn-primary' : ''),
        text: 'Snowball (Smallest Bal)',
        onClick: () => { state.strategy = 'snowball'; render(); }
      })
    ])
  ]));

  const slider = McpAppBridge.el('input', {
    type: 'range',
    min: '0',
    max: '3000',
    step: '25',
    value: String(state.extraMonthly),
    onInput: (ev) => { state.extraMonthly = Number(ev.target.value); render(); }
  });

  root.appendChild(McpAppBridge.el('div', { className: 'card stack' }, [
    McpAppBridge.el('div', { className: 'row-between' }, [
      McpAppBridge.el('span', { className: 'muted', text: 'Extra Monthly Principal Payment' }),
      McpAppBridge.el('strong', { className: 'pos num', style: 'font-size:16px;', text: McpAppBridge.fmtMoney(state.extraMonthly, true) + ' / mo' })
    ]),
    slider
  ]));

  root.appendChild(McpAppBridge.el('div', { className: 'grid-kpi' }, [
    McpAppBridge.el('div', { className: 'kpi' }, [
      McpAppBridge.el('span', { className: 'kpi-label', text: 'Selected Debt' }),
      McpAppBridge.el('span', { className: 'kpi-val num neg', text: McpAppBridge.fmtMoney(totalBal, true) }),
      McpAppBridge.el('span', { className: 'kpi-sub', text: selected.length + ' of ' + state.debts.length + ' accounts included' })
    ]),
    McpAppBridge.el('div', { className: 'kpi accent' }, [
      McpAppBridge.el('span', { className: 'kpi-label', text: 'Debt-Free Date (' + state.strategy + ')' }),
      McpAppBridge.el('span', { className: 'kpi-val num pos', text: payoffDate(activeRes.months) }),
      McpAppBridge.el('span', { className: 'kpi-sub', text: activeRes.months + ' months (' + (activeRes.months / 12).toFixed(1) + ' yrs)' })
    ]),
    McpAppBridge.el('div', { className: 'kpi' }, [
      McpAppBridge.el('span', { className: 'kpi-label', text: 'Total Interest' }),
      McpAppBridge.el('span', { className: 'kpi-val num warn', text: McpAppBridge.fmtMoney(activeRes.total_interest, true) }),
      McpAppBridge.el('span', { className: 'kpi-sub', text: 'Avalanche saves ' + McpAppBridge.fmtMoney(interestDiff, true) + ' vs Snowball' })
    ])
  ]));

  const rows = state.debts.map((d) => {
    const checked = state.included.has(d.name);
    const cb = McpAppBridge.el('button', {
      className: 'check-btn ' + (checked ? 'paid' : ''),
      text: checked ? '✓' : '',
      onClick: () => {
        if (state.included.has(d.name)) state.included.delete(d.name);
        else state.included.add(d.name);
        render();
      }
    });
    const hit = activeRes.order.find((o) => o.name === d.name);
    return McpAppBridge.el('tr', {}, [
      McpAppBridge.el('td', {}, [cb]),
      McpAppBridge.el('td', { text: d.name }),
      McpAppBridge.el('td', { className: 'right num neg', text: McpAppBridge.fmtMoney(d.balance, false) }),
      McpAppBridge.el('td', { className: 'right num warn', text: (Number(d.apr || 0) * 100).toFixed(2) + '%' }),
      McpAppBridge.el('td', { className: 'right num muted', text: McpAppBridge.fmtMoney(d.min_payment, false) }),
      McpAppBridge.el('td', { className: 'right num pos', text: checked && hit ? payoffDate(hit.month) : '—' })
    ]);
  });

  root.appendChild(McpAppBridge.el('div', { className: 'card' }, [
    McpAppBridge.el('table', {}, [
      McpAppBridge.el('thead', {}, [
        McpAppBridge.el('tr', {}, [
          McpAppBridge.el('th', { text: 'Use' }),
          McpAppBridge.el('th', { text: 'Debt' }),
          McpAppBridge.el('th', { className: 'right', text: 'Balance' }),
          McpAppBridge.el('th', { className: 'right', text: 'APR' }),
          McpAppBridge.el('th', { className: 'right', text: 'Min/Mo' }),
          McpAppBridge.el('th', { className: 'right', text: 'Paid Off' })
        ])
      ]),
      McpAppBridge.el('tbody', {}, rows)
    ])
  ]));
  McpAppBridge.reportSize();
}

McpAppBridge.init('budget-debt-planner', initFromTool);
</script>
</body>
</html>`
}
