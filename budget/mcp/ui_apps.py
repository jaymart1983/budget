"""Self-contained MCP Apps (ui://) interactive HTML widgets and app guide for Budget Management.

Follows the official MCP Apps extension (2026-01-26) MIME type ``text/html;profile=mcp-app``:
- Zero external CDN scripts, stylesheets, or fonts (safe in strict sandboxed iframes).
- Bidirectional JSON-RPC over ``window.parent.postMessage`` (``ui/initialize``,
  ``ui/notifications/initialized``, ``ui/notifications/tool-result``, ``tools/call``,
  ``ui/message``, ``ui/notifications/size-changed``).
- Safe DOM rendering via ``textContent`` (no unsanitized HTML injection).
"""

from __future__ import annotations

MCP_APP_MIME_TYPE = "text/html;profile=mcp-app"

UI_DASHBOARD_URI = "ui://budget/dashboard"
UI_BILLS_URI = "ui://budget/bills"
UI_DEBT_PLANNER_URI = "ui://budget/debt-planner"
GUIDE_RESOURCE_URI = "budget://guide"

APP_GUIDE_MARKDOWN = """# Household Budget Management — MCP Operating Guide

You are connected directly to a self-hosted Household Budget Management ledger (PostgreSQL 16 + SimpleFIN bank sync).
This server is **MCP-only** — you are the household's primary AI financial advisor, bookkeeper, and interactive planner.

## 1. Core Concepts & Data Model
- **Accounts (`fin.accounts` / `fin.v_account_summary`):**
  - Each account has a human-friendly `name` and uppercase short `code` (for example `WF-J` for Wells Fargo Joint Checking, `WF-CC` for Wells Fargo Credit Card, `PENNYMAC`, `SOFI-STUD`, etc.).
  - Accounts with `is_active = FALSE` are **hidden/ignored** (e.g., old employer 401(k)s from SimpleFIN). SimpleFIN sync automatically skips hidden accounts, and all summary/ledger/dashboard queries exclude them.
  - Asset types: `checking`, `savings`, `cash`, `investment`, `retirement`, `real_estate` (homes/land), `vehicle` (paid-off or financed cars/trucks/trailers), `other`. Liability types: `credit_card`, `mortgage`, `loan`.
- **Known Monthly Outgoing & Sinking Funds (`fin.recurring_bills` + `fin.recurring_bill_occurrences`):**
  - Tracks every predictable recurring bill (cadence `monthly`, `annual`, `quarterly`, `semi_annual`, `weekly`), which account pays it (`account_label`), expected vs. actual paid amount, and per-month paid status.
  - Annual/periodic bills are automatically prorated into a **monthly sinking-fund floor** so the household always knows its true baseline outgoing need per account.
- **Transactions & Rules (`fin.transactions` / `fin.v_transactions_enriched` / `fin.categorization_rules`):**
  - Bank/card transactions synced from SimpleFIN or CSV/OFX. Credit-card payments and internal moves are flagged `is_transfer = TRUE` so they never inflate spending.
  - Categorization rules auto-tag transactions by merchant/description pattern.
- **Receipts (`fin.receipts` + `fin.receipt_items` / `fin.v_receipt_items_enriched`):**
  - Granular SKU-level grocery/Costco receipt items parsed by you from Google Photos or chat uploads via `ingest_receipt`, auto-matched to bank transactions (±4 days).
- **Scenarios & Calculators (`fin.budget_scenarios`):**
  - What-If monthly budgets, Retirement compound projections, Mortgage Amortization with PMI (78% LTV auto-drop), and live Debt Avalanche vs. Snowball payoff planners.

## 2. Tool Directory
### Read & Interactive Visual Tools
- `get_app_guide` — Returns this handbook plus live active accounts, categories, and scenarios. Call first if you need exact account IDs/codes or category names.
- `get_financial_overview` *(UI: `ui://budget/dashboard`)* — Net worth, assets (cash, investments, home & vehicles), liabilities, monthly cash flow, known outgoing floor, and active accounts.
- `get_monthly_obligations` *(UI: `ui://budget/bills`)* — Interactive monthly bills checklist, paid/remaining cash needed per account, and annual sinking funds.
- `simulate_debt_payoff` *(UI: `ui://budget/debt-planner`)* — Interactive Debt Avalanche vs. Snowball planner preloaded with live household debts (or custom overrides).
- `simulate_mortgage` — Mortgage P&I, escrow, PMI with 78% LTV drop-off, and extra-principal savings calculator.
- `list_accounts` — Active (and optionally hidden) accounts plus investment holdings.
- `query_transactions` — Search/filter bank & card transactions by text, account, category, or date range.
- `get_spending_breakdown` — Category spending vs. monthly targets and top merchants for a month.
- `search_receipt_items` — Search granular parsed receipt items (e.g., milk, coffee, chicken) to compare unit prices over time.
- `get_recurring_and_bill_creep` — Track utility/subscription statements and month-over-month price increases.
- `get_scenarios_and_retirement` — Read What-If scenarios and compound retirement projections.
- `query_ledger_sql` — Run read-only SQL `SELECT` queries under the restricted `budget_readonly` role against `fin.v_account_summary`, `fin.v_transactions_enriched`, `fin.v_receipt_items_enriched`, `fin.v_monthly_spending`, `fin.recurring_bills`, `fin.holdings`, etc.

### Write & Action Tools (require `budget:write` scope)
- `create_account` — Add a new manual asset or liability (e.g. `real_estate` home value, `vehicle` paid-off car/trailer, or manual loan) into Net Worth.
- `update_account` — Rename an account, update its short `code` (auto-cascades to bills & autopay), update APR / credit limit / balance / market value / notes, toggle Net Worth inclusion, or hide/unhide (`is_active=false/true`).
- `upsert_recurring_bill` — Create or update a monthly/annual recurring bill.
- `mark_bill_paid` — Mark a recurring bill paid/unpaid for a month (with optional actual amount).
- `update_transaction` — Recategorize a transaction, clean up merchant name, add notes, or toggle `is_transfer`.
- `create_categorization_rule` — Create a reusable auto-categorization rule and immediately apply it to uncategorized transactions.
- `update_category_budget` — Create a category or update its monthly target and rollover settings.
- `ingest_receipt` — Save a parsed receipt + line items (deduped by `source_photo_ref`) and auto-match to the bank transaction.
- `ingest_bill_statement` — Save a utility/loan statement (T-Mobile, Sparklight, Aidvantage, etc.) and detect bill creep.
- `log_ai_insight` — Post an actionable savings tip or alert to the app's Dashboard insights inbox.
- `create_scenario_draft` — Create a new What-If budget scenario (optionally cloning an existing baseline).

## 3. Interactive Visual UI Guidance
- On MCP hosts supporting **MCP Apps** (`io.modelcontextprotocol/ui`), calling `get_financial_overview`, `get_monthly_obligations`, or `simulate_debt_payoff` automatically renders an interactive UI panel alongside chat (users can check off bills or drag debt payoff sliders directly!).
- On hosts that do **not** render `ui://` iframes (such as standard Gemini chat), use the structured JSON returned by these tools to build a clean, interactive **Canvas** widget or visual summary whenever the user asks to see, explore, or interact with their budget visually.
- Never fabricate balances or transaction amounts; always query the live tools first and quote exact numbers.
"""

_SHARED_CSS = """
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
"""

_MCP_APP_BRIDGE_JS = """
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
        appInfo: { name: appName, version: '1.0.0' },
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
"""


def render_dashboard_app_html() -> str:
    """Interactive Household Overview MCP App (ui://budget/dashboard)."""
    return f"""<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>Household Financial Overview</title>
<style>{_SHARED_CSS}</style>
</head>
<body>
<div id="app" class="stack">
  <div class="card"><span class="muted">Waiting for financial overview data from MCP…</span></div>
</div>
<script>{_MCP_APP_BRIDGE_JS}
let currentData = null;

function render(data) {{
  currentData = data;
  const root = document.getElementById('app');
  root.textContent = '';
  const nw = data.net_worth || {{}};
  const cf = data.month_cash_flow || {{}};
  const out = data.monthly_outgoing || {{}};
  const accts = Array.isArray(data.accounts) ? data.accounts : [];

  const header = McpAppBridge.el('div', {{ className: 'row-between' }}, [
    McpAppBridge.el('div', {{}}, [
      McpAppBridge.el('strong', {{ text: 'Household Financial Overview · ' + (data.month || '') }}),
      McpAppBridge.el('div', {{ className: 'kpi-sub', text: accts.length + ' active accounts' + (data.hidden_accounts_count ? ' · ' + data.hidden_accounts_count + ' hidden' : '') }})
    ]),
    McpAppBridge.el('div', {{ className: 'row' }}, [
      McpAppBridge.el('button', {{
        className: 'btn',
        text: 'Refresh',
        onClick: async () => {{
          try {{
            const fresh = await McpAppBridge.callTool('get_financial_overview', {{ month: data.month }});
            if (fresh && fresh.net_worth) render(fresh);
          }} catch (_) {{}}
        }}
      }}),
      McpAppBridge.el('button', {{
        className: 'btn btn-primary',
        text: 'Open Bills Checklist',
        onClick: () => McpAppBridge.sendMessage('Show me my interactive monthly bills checklist for ' + (data.month || 'this month'))
      }})
    ])
  ]);
  root.appendChild(header);

  const kpis = McpAppBridge.el('div', {{ className: 'grid-kpi' }}, [
    McpAppBridge.el('div', {{ className: 'kpi accent' }}, [
      McpAppBridge.el('span', {{ className: 'kpi-label', text: 'Net Worth' }}),
      McpAppBridge.el('span', {{ className: 'kpi-val num', text: McpAppBridge.fmtMoney(nw.total, true) }}),
      McpAppBridge.el('span', {{ className: 'kpi-sub', text: 'Assets ' + McpAppBridge.fmtMoney(nw.assets, true) + ' · Debt ' + McpAppBridge.fmtMoney(nw.liabilities, true) }})
    ]),
    McpAppBridge.el('div', {{ className: 'kpi' }}, [
      McpAppBridge.el('span', {{ className: 'kpi-label', text: 'Liquid Cash' }}),
      McpAppBridge.el('span', {{ className: 'kpi-val num pos', text: McpAppBridge.fmtMoney(nw.liquid_cash, true) }}),
      McpAppBridge.el('span', {{ className: 'kpi-sub', text: 'Investments ' + McpAppBridge.fmtMoney(nw.investments, true) }})
    ]),
    McpAppBridge.el('div', {{ className: 'kpi' }}, [
      McpAppBridge.el('span', {{ className: 'kpi-label', text: 'Known Monthly Bills' }}),
      McpAppBridge.el('span', {{ className: 'kpi-val num warn', text: McpAppBridge.fmtMoney(out.total_remaining, false) }}),
      McpAppBridge.el('span', {{ className: 'kpi-sub', text: 'Remaining of ' + McpAppBridge.fmtMoney(out.total_expected, false) + ' (' + McpAppBridge.fmtMoney(out.total_paid, false) + ' paid)' }})
    ]),
    McpAppBridge.el('div', {{ className: 'kpi' }}, [
      McpAppBridge.el('span', {{ className: 'kpi-label', text: 'Month Cash Flow' }}),
      McpAppBridge.el('span', {{ className: 'kpi-val num ' + ((cf.net || 0) >= 0 ? 'pos' : 'neg'), text: McpAppBridge.fmtMoney(cf.net, false) }}),
      McpAppBridge.el('span', {{ className: 'kpi-sub', text: 'In ' + McpAppBridge.fmtMoney(cf.inflow, true) + ' · Out ' + McpAppBridge.fmtMoney(cf.spending, true) }})
    ])
  ]);
  root.appendChild(kpis);

  const table = McpAppBridge.el('table', {{}}, [
    McpAppBridge.el('thead', {{}}, [
      McpAppBridge.el('tr', {{}}, [
        McpAppBridge.el('th', {{ text: 'Code' }}),
        McpAppBridge.el('th', {{ text: 'Account' }}),
        McpAppBridge.el('th', {{ text: 'Type' }}),
        McpAppBridge.el('th', {{ className: 'right', text: 'Balance' }})
      ])
    ]),
    McpAppBridge.el('tbody', {{}}, accts.map((a) =>
      McpAppBridge.el('tr', {{}}, [
        McpAppBridge.el('td', {{}}, [McpAppBridge.el('span', {{ className: 'badge badge-sky', text: a.code || '' }})]),
        McpAppBridge.el('td', {{ text: (a.name || '') + (a.institution_name ? ' · ' + a.institution_name : '') }}),
        McpAppBridge.el('td', {{ className: 'muted', text: String(a.account_type || '').replace('_', ' ') }}),
        McpAppBridge.el('td', {{
          className: 'right num ' + (a.is_asset ? 'pos' : 'neg'),
          text: McpAppBridge.fmtMoney(Math.abs(Number(a.current_balance || 0)), false)
        }})
      ])
    ))
  ]);

  root.appendChild(McpAppBridge.el('div', {{ className: 'card' }}, [
    McpAppBridge.el('div', {{ className: 'row-between', style: 'margin-bottom:8px;' }}, [
      McpAppBridge.el('strong', {{ text: 'Active Accounts' }}),
      McpAppBridge.el('button', {{
        className: 'btn',
        text: 'Simulate Debt Payoff →',
        onClick: () => McpAppBridge.sendMessage('Run simulate_debt_payoff on my live liabilities and show me the interactive planner')
      }})
    ]),
    table
  ]));
  McpAppBridge.reportSize();
}}

McpAppBridge.init('budget-dashboard', render);
</script>
</body>
</html>"""


def render_bills_app_html() -> str:
    """Interactive Monthly Bills Checklist MCP App (ui://budget/bills) with live Mark Paid actions."""
    return f"""<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>Monthly Bills Checklist</title>
<style>{_SHARED_CSS}</style>
</head>
<body>
<div id="app" class="stack">
  <div class="card"><span class="muted">Loading monthly bills checklist from MCP…</span></div>
</div>
<script>{_MCP_APP_BRIDGE_JS}
let state = {{ data: null, filter: 'all', busyId: null, statusText: '' }};

async function togglePaid(bill) {{
  if (state.busyId !== null) return;
  state.busyId = bill.id;
  state.statusText = (bill.is_paid ? 'Unmarking ' : 'Marking paid: ') + bill.name + '…';
  render();
  try {{
    await McpAppBridge.callTool('mark_bill_paid', {{
      bill_id: bill.id,
      is_paid: !bill.is_paid,
      month: state.data.month
    }});
    const fresh = await McpAppBridge.callTool('get_monthly_obligations', {{ month: state.data.month }});
    if (fresh && fresh.monthly_bills) {{
      state.data = fresh;
      state.statusText = 'Updated ' + bill.name + ' (' + (!bill.is_paid ? 'Paid' : 'Unpaid') + ').';
    }}
  }} catch (err) {{
    state.statusText = 'Could not update bill: ' + (err && err.message ? err.message : 'host blocked write');
  }} finally {{
    state.busyId = null;
    render();
  }}
}}

function render(incoming) {{
  if (incoming) state.data = incoming;
  const data = state.data;
  if (!data) return;
  const root = document.getElementById('app');
  root.textContent = '';

  const summary = data.summary || {{}};
  const bills = Array.isArray(data.monthly_bills) ? data.monthly_bills : [];
  const byAcct = summary.by_account || {{}};
  const paidCount = bills.filter((b) => b.is_paid).length;
  const filtered = bills.filter((b) => {{
    if (state.filter === 'unpaid') return !b.is_paid;
    if (state.filter === 'paid') return Boolean(b.is_paid);
    return true;
  }});

  root.appendChild(McpAppBridge.el('div', {{ className: 'row-between' }}, [
    McpAppBridge.el('div', {{}}, [
      McpAppBridge.el('strong', {{ text: 'Monthly Bills · ' + (data.month || '') }}),
      McpAppBridge.el('div', {{ className: 'kpi-sub', text: paidCount + ' of ' + bills.length + ' paid · Click any checkbox to update live' }})
    ]),
    McpAppBridge.el('div', {{ className: 'row' }}, ['all', 'unpaid', 'paid'].map((f) =>
      McpAppBridge.el('button', {{
        className: 'btn ' + (state.filter === f ? 'btn-primary' : ''),
        text: f === 'all' ? 'All (' + bills.length + ')' : f === 'unpaid' ? 'Unpaid (' + (bills.length - paidCount) + ')' : 'Paid (' + paidCount + ')',
        onClick: () => {{ state.filter = f; render(); }}
      }})
    ))
  ]));

  const acctCards = Object.entries(byAcct).map(([acct, row]) => {{
    const exp = Number(row.expected || 0);
    const paid = Number(row.paid || 0);
    const rem = Number(row.remaining || 0);
    const pct = exp > 0 ? Math.min(100, Math.round((paid / exp) * 100)) : 0;
    const fill = McpAppBridge.el('div', {{ style: 'width:' + pct + '%' }});
    return McpAppBridge.el('div', {{ className: 'kpi' }}, [
      McpAppBridge.el('div', {{ className: 'row-between' }}, [
        McpAppBridge.el('span', {{ className: 'badge badge-sky', text: acct }}),
        McpAppBridge.el('span', {{ className: 'kpi-sub', text: pct + '% paid' }})
      ]),
      McpAppBridge.el('span', {{ className: 'kpi-val num ' + (rem > 0 ? 'warn' : 'pos'), text: McpAppBridge.fmtMoney(rem, false) }}),
      McpAppBridge.el('span', {{ className: 'kpi-sub', text: 'Remaining of ' + McpAppBridge.fmtMoney(exp, false) }}),
      McpAppBridge.el('div', {{ className: 'progress' }}, [fill])
    ]);
  }});

  if (acctCards.length > 0) {{
    root.appendChild(McpAppBridge.el('div', {{ className: 'grid-kpi' }}, acctCards));
  }}

  if (state.statusText) {{
    root.appendChild(McpAppBridge.el('div', {{ className: 'status-bar', text: state.statusText }}));
  }}

  const tbody = McpAppBridge.el('tbody', {{}}, filtered.map((b) => {{
    const btn = McpAppBridge.el('button', {{
      className: 'check-btn ' + (b.is_paid ? 'paid' : ''),
      text: b.is_paid ? '✓' : '',
      disabled: state.busyId === b.id ? 'disabled' : null,
      title: b.is_paid ? 'Mark unpaid' : 'Mark paid',
      onClick: () => togglePaid(b)
    }});
    return McpAppBridge.el('tr', {{}}, [
      McpAppBridge.el('td', {{}}, [btn]),
      McpAppBridge.el('td', {{ className: 'muted num', text: b.due_day ? 'Day ' + b.due_day : '—' }}),
      McpAppBridge.el('td', {{}}, [McpAppBridge.el('span', {{ className: 'badge badge-sky', text: b.account_label || 'Unassigned' }})]),
      McpAppBridge.el('td', {{ text: b.name || '' }}),
      McpAppBridge.el('td', {{
        className: 'right num ' + (b.is_paid ? 'pos' : ''),
        text: McpAppBridge.fmtMoney(b.actual_amount != null ? b.actual_amount : b.expected_amount, false)
      }})
    ]);
  }}));

  root.appendChild(McpAppBridge.el('div', {{ className: 'card' }}, [
    McpAppBridge.el('table', {{}}, [
      McpAppBridge.el('thead', {{}}, [
        McpAppBridge.el('tr', {{}}, [
          McpAppBridge.el('th', {{ text: 'Paid' }}),
          McpAppBridge.el('th', {{ text: 'Due' }}),
          McpAppBridge.el('th', {{ text: 'Acct' }}),
          McpAppBridge.el('th', {{ text: 'Bill' }}),
          McpAppBridge.el('th', {{ className: 'right', text: 'Amount' }})
        ])
      ]),
      tbody
    ])
  ]));
  McpAppBridge.reportSize();
}}

McpAppBridge.init('budget-bills', render);
</script>
</body>
</html>"""


def render_debt_planner_app_html() -> str:
    """Interactive Debt Avalanche vs. Snowball Planner MCP App (ui://budget/debt-planner)."""
    return f"""<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>Debt Avalanche vs Snowball Planner</title>
<style>{_SHARED_CSS}</style>
</head>
<body>
<div id="app" class="stack">
  <div class="card"><span class="muted">Loading live household debts from MCP…</span></div>
</div>
<script>{_MCP_APP_BRIDGE_JS}
let state = {{
  debts: [],
  extraMonthly: 500,
  strategy: 'avalanche',
  included: new Set(),
  serverSummary: null
}};

function simulateClient(items, extra, strategy) {{
  const active = items.filter((d) => d.balance > 0 && d.min_payment > 0).map((d) => ({{ ...d, rem: Number(d.balance) }}));
  if (active.length === 0) return {{ months: 0, total_interest: 0, order: [] }};
  let month = 0;
  let totalInterest = 0;
  const order = [];
  const cap = 480;
  while (month < cap && active.some((d) => d.rem > 0.01)) {{
    month += 1;
    let pool = Number(extra || 0);
    for (const d of active) {{
      if (d.rem <= 0.01) {{
        pool += Number(d.min_payment);
        continue;
      }}
      const interest = d.rem * (Number(d.apr || 0) / 12);
      totalInterest += interest;
      d.rem += interest;
      const pmt = Math.min(d.rem, Number(d.min_payment));
      d.rem -= pmt;
      if (d.rem <= 0.01) {{
        d.rem = 0;
        order.push({{ name: d.name, month, apr: d.apr }});
      }}
    }}
    const remaining = active.filter((d) => d.rem > 0.01);
    remaining.sort((a, b) => strategy === 'avalanche' ? (b.apr - a.apr || a.rem - b.rem) : (a.rem - b.rem || b.apr - a.apr));
    for (const d of remaining) {{
      if (pool <= 0.01) break;
      const applied = Math.min(d.rem, pool);
      d.rem -= applied;
      pool -= applied;
      if (d.rem <= 0.01) {{
        d.rem = 0;
        order.push({{ name: d.name, month, apr: d.apr }});
      }}
    }}
  }}
  return {{ months: month, total_interest: totalInterest, order }};
}}

function payoffDate(months) {{
  if (!months) return 'Paid off';
  const d = new Date();
  d.setMonth(d.getMonth() + months);
  return d.toLocaleDateString('en-US', {{ month: 'short', year: 'numeric' }});
}}

function initFromTool(data) {{
  state.serverSummary = data;
  state.debts = Array.isArray(data.debts) ? data.debts : [];
  state.extraMonthly = Number(data.extra_monthly_payment ?? 500);
  state.included = new Set(state.debts.filter((d) => d.included !== false).map((d) => d.name));
  render();
}}

function render() {{
  const root = document.getElementById('app');
  root.textContent = '';
  const selected = state.debts.filter((d) => state.included.has(d.name));
  const av = simulateClient(selected, state.extraMonthly, 'avalanche');
  const sb = simulateClient(selected, state.extraMonthly, 'snowball');
  const activeRes = state.strategy === 'avalanche' ? av : sb;
  const totalBal = selected.reduce((s, d) => s + Number(d.balance || 0), 0);
  const interestDiff = Math.max(0, sb.total_interest - av.total_interest);

  root.appendChild(McpAppBridge.el('div', {{ className: 'row-between' }}, [
    McpAppBridge.el('div', {{}}, [
      McpAppBridge.el('strong', {{ text: 'Debt Avalanche vs. Snowball Planner' }}),
      McpAppBridge.el('div', {{ className: 'kpi-sub', text: 'Pre-loaded from live household accounts · Drag slider to test extra monthly payments' }})
    ]),
    McpAppBridge.el('div', {{ className: 'row' }}, [
      McpAppBridge.el('button', {{
        className: 'btn ' + (state.strategy === 'avalanche' ? 'btn-primary' : ''),
        text: 'Avalanche (Highest APR)',
        onClick: () => {{ state.strategy = 'avalanche'; render(); }}
      }}),
      McpAppBridge.el('button', {{
        className: 'btn ' + (state.strategy === 'snowball' ? 'btn-primary' : ''),
        text: 'Snowball (Smallest Bal)',
        onClick: () => {{ state.strategy = 'snowball'; render(); }}
      }})
    ])
  ]));

  const slider = McpAppBridge.el('input', {{
    type: 'range',
    min: '0',
    max: '3000',
    step: '25',
    value: String(state.extraMonthly),
    onInput: (ev) => {{ state.extraMonthly = Number(ev.target.value); render(); }}
  }});

  root.appendChild(McpAppBridge.el('div', {{ className: 'card stack' }}, [
    McpAppBridge.el('div', {{ className: 'row-between' }}, [
      McpAppBridge.el('span', {{ className: 'muted', text: 'Extra Monthly Principal Payment' }}),
      McpAppBridge.el('strong', {{ className: 'pos num', style: 'font-size:16px;', text: McpAppBridge.fmtMoney(state.extraMonthly, true) + ' / mo' }})
    ]),
    slider
  ]));

  root.appendChild(McpAppBridge.el('div', {{ className: 'grid-kpi' }}, [
    McpAppBridge.el('div', {{ className: 'kpi' }}, [
      McpAppBridge.el('span', {{ className: 'kpi-label', text: 'Selected Debt' }}),
      McpAppBridge.el('span', {{ className: 'kpi-val num neg', text: McpAppBridge.fmtMoney(totalBal, true) }}),
      McpAppBridge.el('span', {{ className: 'kpi-sub', text: selected.length + ' of ' + state.debts.length + ' accounts included' }})
    ]),
    McpAppBridge.el('div', {{ className: 'kpi accent' }}, [
      McpAppBridge.el('span', {{ className: 'kpi-label', text: 'Debt-Free Date (' + state.strategy + ')' }}),
      McpAppBridge.el('span', {{ className: 'kpi-val num pos', text: payoffDate(activeRes.months) }}),
      McpAppBridge.el('span', {{ className: 'kpi-sub', text: activeRes.months + ' months (' + (activeRes.months / 12).toFixed(1) + ' yrs)' }})
    ]),
    McpAppBridge.el('div', {{ className: 'kpi' }}, [
      McpAppBridge.el('span', {{ className: 'kpi-label', text: 'Total Interest' }}),
      McpAppBridge.el('span', {{ className: 'kpi-val num warn', text: McpAppBridge.fmtMoney(activeRes.total_interest, true) }}),
      McpAppBridge.el('span', {{ className: 'kpi-sub', text: 'Avalanche saves ' + McpAppBridge.fmtMoney(interestDiff, true) + ' vs Snowball' }})
    ])
  ]));

  const rows = state.debts.map((d) => {{
    const checked = state.included.has(d.name);
    const cb = McpAppBridge.el('button', {{
      className: 'check-btn ' + (checked ? 'paid' : ''),
      text: checked ? '✓' : '',
      onClick: () => {{
        if (state.included.has(d.name)) state.included.delete(d.name);
        else state.included.add(d.name);
        render();
      }}
    }});
    const hit = activeRes.order.find((o) => o.name === d.name);
    return McpAppBridge.el('tr', {{}}, [
      McpAppBridge.el('td', {{}}, [cb]),
      McpAppBridge.el('td', {{ text: d.name }}),
      McpAppBridge.el('td', {{ className: 'right num neg', text: McpAppBridge.fmtMoney(d.balance, false) }}),
      McpAppBridge.el('td', {{ className: 'right num warn', text: (Number(d.apr || 0) * 100).toFixed(2) + '%' }}),
      McpAppBridge.el('td', {{ className: 'right num muted', text: McpAppBridge.fmtMoney(d.min_payment, false) }}),
      McpAppBridge.el('td', {{ className: 'right num pos', text: checked && hit ? payoffDate(hit.month) : '—' }})
    ]);
  }});

  root.appendChild(McpAppBridge.el('div', {{ className: 'card' }}, [
    McpAppBridge.el('table', {{}}, [
      McpAppBridge.el('thead', {{}}, [
        McpAppBridge.el('tr', {{}}, [
          McpAppBridge.el('th', {{ text: 'Use' }}),
          McpAppBridge.el('th', {{ text: 'Debt' }}),
          McpAppBridge.el('th', {{ className: 'right', text: 'Balance' }}),
          McpAppBridge.el('th', {{ className: 'right', text: 'APR' }}),
          McpAppBridge.el('th', {{ className: 'right', text: 'Min/Mo' }}),
          McpAppBridge.el('th', {{ className: 'right', text: 'Paid Off' }})
        ])
      ]),
      McpAppBridge.el('tbody', {{}}, rows)
    ])
  ]));
  McpAppBridge.reportSize();
}}

McpAppBridge.init('budget-debt-planner', initFromTool);
</script>
</body>
</html>"""
