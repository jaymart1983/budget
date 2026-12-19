# Connecting Gemini & Automated Scheduled Tasks

Budget Management exposes a Streamable HTTP MCP endpoint at:

```text
https://budget.<your-domain>/mcp
```

It supports **OAuth 2.1** (designed specifically for **Gemini Custom Apps** and **Claude Connectors**) as well as scoped **Personal Access Tokens** (`bg_pat_...`) for CLI/automation clients like Antigravity.

---

## 1. Connect the Gemini App (OAuth 2.1)

1. Sign in to Budget as an admin and go to **Settings → OAuth 2.1 Clients**.
2. Click **Add Client**, name it e.g. `Gemini Household`, and copy the one-time **Client ID** and **Client Secret**.
3. In Gemini, add a new custom MCP app/connector:
   - **MCP URL:** `https://budget.<your-domain>/mcp`
   - **OAuth Client ID / Secret:** paste the values from step 2.
4. Authorize the connection:
   - You'll be redirected to your Budget app's consent screen (via Google sign-in if not already logged in).
   - Check **`budget:read`** (for Q&A) and optionally **`budget:write`** (required if you want Gemini Scheduled Tasks to ingest receipts from Google Photos and bill breakdowns from Gmail).
   - Click **Approve**.
5. Test in Gemini:
   > `@Budget Give me our full financial overview for this month, including how much is still remaining to clear on each account.`

---

## 2. Gemini Scheduled Task #1: Nightly Google Photos Receipt Ingestion

Because Google deprecated third-party `photoslibrary.readonly` access in March 2025, **Gemini Scheduled Tasks** are the cleanest, zero-maintenance way to bridge Google Photos receipts into your ledger.

### One-Time Photo Habit
- Create a shared Google Photos album called **`Receipts`** (or just snap receipt photos—Gemini can search by album or date).

### Scheduled Task Setup (in `gemini.google.com` → **Tasks** → Schedule: Daily at 10:00 PM)

Paste this prompt:

```text
Check my Google Photos album "Receipts" (and any receipt photos taken in the last 36 hours).
For each receipt photo found:
1. Read the image carefully and extract:
   - merchant_name
   - receipt_date (YYYY-MM-DD) and receipt_time (HH:MM if visible)
   - subtotal, tax, tip, total (exact numbers)
   - payment_method and card_last4 (if printed)
   - every individual line item: raw_name, normalized_name (clean generic product name like "Organic Whole Milk 1gal"), quantity, unit, unit_price, line_total, category_hint (e.g. "Food & Groceries", "Shopping & Household", "Dining & Going Out"), and is_taxable.
2. Call @Budget tool `ingest_receipt` with source_photo_ref set to a unique identifier for that photo (e.g. filename + timestamp) so duplicate runs are safely skipped.
3. Briefly summarize how many new receipts were added, which bank/card transactions they matched automatically, and flag any surprising item prices or duplicate purchases.
```

---

## 3. Gemini Scheduled Task #2: Weekly Telecom & Utility Bill Breakdown (Gmail → `@Budget`)

T-Mobile, Sparklight, US Mobile, and utility providers don't expose banking APIs, but they email detailed monthly statements.

### Scheduled Task Setup (Schedule: Weekly on Sundays at 7:00 PM)

Paste this prompt:

```text
Search my Gmail from the last 10 days for monthly bill or statement emails from:
my wireless, internet, electric, natural gas, water, sanitation, and insurance providers.
For each bill email found:
1. Extract provider_name, statement_date (YYYY-MM-DD), due_date (YYYY-MM-DD if shown), total_amount, a 1-sentence summary (including any promo expiration or rate change notice), and itemized lines (plan charge, device installment, taxes/fees, autopay discount, usage).
2. Call @Budget tool `ingest_bill_statement` with a deterministic source_ref (e.g. "gmail:<message_id>") so repeats are deduplicated.
3. If any bill increased by more than 5% compared to the prior statement or baseline, also call `log_ai_insight` with kind="bill_creep" and severity="warning".
4. Give me a concise summary of all bills logged and any rate increases detected.
```

---

## 4. Gemini Scheduled Task #3: Monthly Savings & Penny-Audit Briefing

### Scheduled Task Setup (Schedule: 1st of every month at 9:00 AM)

Paste this prompt:

```text
Use @Budget to run a full household penny-audit for last month:
1. Call `get_financial_overview`, `get_monthly_obligations`, `get_spending_breakdown`, `get_recurring_and_bill_creep`, and `search_receipt_items`.
2. Identify:
   - Total actual outgoing vs. our known monthly floor
   - Top 3 categories that ran over target
   - Specific grocery/retail receipt items driving spend or unit-price inflation
   - Overlapping or underused subscriptions and any bill creep
   - 3 concrete actions that could save $100-$500/month next month
3. Call `log_ai_insight` for the top 3 actionable findings so they appear in our Budget PWA inbox.
```

---

## 5. Available MCP Tools Reference

| Tool | Scope | Purpose |
|---|---|---|
| `get_financial_overview` | `budget:read` | Net worth, liquid cash, investments, debt, current month cash flow & savings capability |
| `get_monthly_obligations` | `budget:read` | Monthly recurring bills, Paid/Remaining **per account**, and annual sinking funds |
| `query_transactions` | `budget:read` | Search/filter transactions across all connected bank, credit card, investment, and loan accounts |
| `get_spending_breakdown` | `budget:read` | Category & merchant totals, targets, rollovers, and month-over-month deltas |
| `search_receipt_items` | `budget:read` | Granular line-item search & unit-price history across stores |
| `get_recurring_and_bill_creep` | `budget:read` | Recurring bills, telecom/utility statements, upcoming annual renewals, and rate-hike alerts |
| `get_scenarios_and_retirement` | `budget:read` | Saved What-If scenarios and 401(k) / 4% SWR projections |
| `query_ledger_sql` | `budget:read` | Guarded read-only SQL (`budget_readonly` role, 5s timeout, zero access to `auth`) |
| `ingest_receipt` | `budget:write` | Idempotently save a parsed receipt + all line items and auto-match to the bank/card transaction |
| `ingest_bill_statement` | `budget:write` | Idempotently save an itemized telecom/utility bill statement and check for bill creep |
| `log_ai_insight` | `budget:write` | Save an actionable savings, anomaly, or bill-creep insight into the PWA inbox |
| `create_scenario_draft` | `budget:write` | Create a new What-If budget scenario for side-by-side comparison in the PWA |
