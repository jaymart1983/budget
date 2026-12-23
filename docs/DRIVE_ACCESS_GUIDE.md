# Budget — Access & Operations Guide

*(Human-reviewable reference mirrored to the Budget Google Drive folder. NEVER paste real secrets, tokens, or personal financial figures here.)*

## 1. Architecture Summary
- **Platform:** Built on `jaymart1983/modular-web-app-platform` (`Go 1.26` single static distroless binary + embedded SvelteKit 5 PWA + CSS `@layer` WCAG 2.1 AA tokens + in-process `pkg/jobs` scheduler).
- **Database:** PostgreSQL 16 (`budget_owner`, `budget_app`, `budget_readonly` with zero `auth` or `ops.kv_settings` privileges).
- **Ingress:** Zero published host ports; dedicated `cloudflared` sidecar container connected outbound via Cloudflare Tunnel.

## 2. Live URLs
- **Production PWA:** `https://budget.<domain>`
- **MCP Endpoint:** `https://budget.<domain>/mcp`
- **OAuth Protected Resource Metadata:** `https://budget.<domain>/.well-known/oauth-protected-resource/mcp`
- **OAuth Authorization Server Metadata:** `https://budget.<domain>/.well-known/oauth-authorization-server`
- **Health Check:** `https://budget.<domain>/healthz`

## 3. UI Routes
| Route | Purpose |
|---|---|
| `/` | Dashboard — Net Worth (with physical assets), Cashflow, End-of-Month Projected Surplus, Spending by Category |
| `/ledger` | Full Transaction Ledger (cashflow vs. neutral non-cashflow entries, Employer Reimbursements, date/dollar search, CSV/OFX import, Receipts & AI Intake) |
| `/budget` | Master Budget (merchant memory & bill-creep review), This Month Budget (multi-tx bill linking & checking-only EOM surplus), Alternate Budgets |
| `/income-taxes` | Income & Taxes — `Person @ Company` dynamic bonuses, YTD Paystub rollups, Taxes-backed Annual Distributions, Federal Form 1040 + Idaho/Utah Estimator & W-4 Tuner |
| `/net-worth` | Assets & Debts — Unified Asset Editor, VIN Decode, Gemini Search Valuation, PITI Escrow/PMI Auto-Amortize, Debt Snowball/Avalanche & Mortgage Calculators |
| `/retirement` | Retirement & Goals — Today's vs. Future Dollars, Real Estate, Social Security, AI Goal History & Review |
| `/settings` | Theme Picker, Connected AI & MCP Clients (1-click OAuth 2.1 + PATs), Internal Gemini AI (`gemini-3.8-flash`), SimpleFIN Sync, Dual Gmail Intake |

## 4. Google Cloud OAuth Checklist
- Shared Homelab OAuth 2.0 Web Client ID (`HOMELAB_GOOGLE_CLIENT_ID` / `HOMELAB_GOOGLE_CLIENT_SECRET`)
- Authorized Redirect URI (Prod): `https://budget.<domain>/auth/google/callback`
- Authorized Redirect URI (Preview): `https://budget-preview.<domain>/auth/google/callback`
- Household access enforced via `BUDGET_AUTH_ALLOWED_EMAILS` + immutable `google_sub` pinning

## 5. Cloudflare Tunnel Checklist
- Public Hostname: `budget.<domain>`
- Cache Bypass Rule: `/mcp`, `/auth/*`, `/authorize`, `/token`, `/register`, `/revoke`, `/.well-known/*`, `/api/*`
- Cloudflare Access: **OFF** on `/mcp` and `/.well-known/*`

## 6. Host Environment Variables (`/mnt/user/appdata/budget/env/budget.env`, `chmod 600`)
- `BUDGET_APP_URL`, `BUDGET_LISTEN_ADDR`
- `BUDGET_SESSION_SECRET`, `BUDGET_SECRET_STORE_KEY`
- `HOMELAB_GOOGLE_CLIENT_ID`, `HOMELAB_GOOGLE_CLIENT_SECRET`
- `BUDGET_AUTH_ALLOWED_EMAILS`, `BUDGET_AUTH_ADMIN_EMAILS`, `BUDGET_AUTH_SESSION_DAYS`
- `BUDGET_CLOUDFLARE_TUNNEL_TOKEN`
- `BUDGET_DB_SUPERUSER_PASSWORD`, `BUDGET_DB_OWNER_PASSWORD`, `BUDGET_DB_APP_PASSWORD`, `BUDGET_DB_READONLY_PASSWORD`
- Optional: `BUDGET_GEMINI_API_KEY`, `BUDGET_GEMINI_MODEL`, `BUDGET_SIMPLEFIN_ACCESS_URL`

## 7. Connecting AI Assistants (Gemini / Claude)
1. Add `https://budget.<domain>/mcp` as a custom MCP server in Gemini or Claude.
2. When prompted, sign in with Google and click **Approve & Connect** on the 1-click consent card (no registration window required).
3. Revoke any connected client or mint/revoke scoped `budget_pat_...` tokens anytime in **Settings → Connected AI & MCP Clients**.
