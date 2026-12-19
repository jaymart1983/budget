# Budget Management

Self-hosted household financial & budget management **PWA** for **Unraid** (accessible on Android, iOS, and desktop via **Cloudflare Tunnel**), featuring automated bank sync (**SimpleFIN** / **Lunch Flow**), granular **receipt line-item tracking**, **What-If budget & 401(k) scenario modeling**, and **two-way Gemini integration** (OAuth 2.1 `/mcp` + Gemini API key).

## Highlights

- **Flexible Zero-Based Budgeting Without Lock-In:**
  - **Known Monthly Outgoing Floor:** Recurring monthly bills with due days, assigned payment account, one-tap Paid/Remaining tracking, and **per-account cash-needed rollups** (so you always know how much still needs to clear from checking vs. each credit card).
  - **Annual & Irregular Sinking Funds:** Yearly renewals (insurance, taxes, HOA, memberships, annual subscriptions) automatically prorated (`Yearly / 12`) into your monthly baseline.
  - **Disposable & Annual Savings Capability:** Net income minus known outgoing and flexible variable category targets (with optional per-category rollover).
  - **What-If Scenarios & Calculators:** Clone your baseline budget to model moves, 401(k) contribution changes, mortgage P&I/escrow splits, and debt payoff (avalanche vs. snowball).
- **Bank, Investment, Loan & Utility Sync:**
  - **SimpleFIN Protocol** connector (compatible with **SimpleFIN Bridge** and **Lunch Flow**) for Wells Fargo, Chase, Capital One, Fidelity, SoFi, and PennyMac.
  - Built-in **OFX / QFX / CSV** importer plus a dedicated **Family Budget `.xlsx` Importer** to migrate existing budget spreadsheets.
  - **Telecom & Utility Bill Tracking** (T-Mobile, Sparklight, US Mobile, electric/gas/water) via automatic bank-charge matching, bill-creep alerts, and itemized bill-statement ingestion.
- **Two-Way Gemini Integration:**
  - **Gemini App Custom Connector (`/mcp`):** Streamable HTTP MCP server protected by **OAuth 2.1** (PKCE, Google redirect URIs, non-rotating refresh tokens) and revocable **Personal Access Tokens** (`bg_pat_...`). Ask `@Budget` any financial question—or run **Gemini Scheduled Tasks** to read receipt photos from Google Photos and bill emails from Gmail and push every parsed line item straight into your ledger.
  - **Built-in Gemini API Key Support:** Snap receipt photos directly in the mobile PWA camera for instant Gemini Vision line-item parsing, chat with the live tool-backed Financial Coach, and generate proactive monthly savings & anomaly insights.
- **Homelab Federated Auth & Unraid Hardening:**
  - Follows `homelab-ops/docs/auth-spec.md`: **Sign in with Google (OIDC + PKCE)** with email allowlist & `google_sub` pinning (zero per-app passwords or TOTP apps), `__Host-budget_session` cookies, Origin CSRF checks, and 2-minute one-time device codes for older iOS standalone PWAs.
  - **Zero open host ports** in production (`app` bundles Uvicorn + `cloudflared`), PostgreSQL 16 with 5 least-privilege roles (`budget_readonly` has zero access to `auth`), and encrypted `pg_dump` backups.

## Quick Local Test

```bash
# Start PostgreSQL 16 + Budget app locally on http://127.0.0.1:8080 (with dev login enabled)
docker compose -f ops/compose.local.yml up --build
```

## Documentation

- [Unraid, Cloudflare Tunnel, Google OIDC & SimpleFIN Setup Guide](docs/SETUP.md)
- [Gemini Custom App & Scheduled Tasks Guide (Google Photos Receipts & Gmail Bills)](docs/GEMINI-TASKS.md)
- [Agent & Security Rules](AGENTS.md)
