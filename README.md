# Budget Management

Self-hosted household financial & budget management **PWA + MCP server** for **Unraid** behind **Cloudflare Tunnel**, built on **`jaymart1983/modular-web-app-platform`** (`Go 1.26` single static distroless binary + embedded SvelteKit 5 PWA + CSS `@layer` WCAG 2.1 AA tokens + PostgreSQL 16 + dedicated `cloudflared` sidecar).

## Highlights

- **Zero-Based 1-Month-Ahead Budgeting:**
  - **Main Budget** with merchant memory (`match_pattern`), multi-transaction grouping (`group_all_matches`), and automatic price-drift / bill-creep detection.
  - **This Month Working Sheet** with automatic month creation, multi-transaction bill linking, variable expense pace tracking, discretionary spend breakdown (excluding Employer Reimbursements and non-cashflow loan/escrow accounts), and the checking-only **End-of-Month Projected Surplus** equation.
  - **Named Alternate Budgets** to duplicate and compare job/move/purchase scenarios side-by-side and promote an alternate budget to Main.
- **Income, Paystubs & Multi-State Tax Estimator:**
  - `Person @ Company` income sources with dynamic quarterly/annual fixed or performance-based bonus estimates.
  - AI paystub intake (camera/PDF upload or dual-account Gmail sync) extracting current and full YTD line items, powering **Taxes-backed Annual Distributions**.
  - Deterministic **Federal Form 1040 + Schedules + Idaho & Utah** (full- and part-year) tax engine, W-4 Withholding Tuner, and AI Tax Audit strategies with live Apply-to-Estimate toggles.
- **Net Worth, Physical Assets, Debts & Retirement:**
  - Unified Asset Editor with NHTSA VIN decoding and Gemini Search Grounding market valuations (±15% sanity guardrails).
  - Debt tracking with PITI escrow/PMI **auto-amortization** and AI mortgage statement reconciliation (plus Debt Avalanche/Snowball and Mortgage PITI + 78% LTV PMI drop-off calculators).
  - Retirement planner with Today's vs. Future dollars, Social Security claim-age scaling, real estate investments, and versioned Retirement Goal Statements.
- **Two-Way AI & MCP Integration (`/mcp`):**
  - Streamable HTTP MCP server (`Budget`) with unified **1-click OAuth 2.1** (PKCE `S256`, always-on pending-until-approved RFC 7591 DCR, Gemini non-rotating refresh tokens, pinned Claude CIMD), scoped Personal Access Tokens (`budget_pat_...`), interactive `ui://budget/*` MCP Apps, and guarded `query_ledger_sql` running under `budget_readonly`.
- **Hardened Single-Binary Deployment:**
  - Federated **Sign in with Google** (OIDC + PKCE, email allowlist + immutable `google_sub` pinning, `__Host-budget_session` cookies, Origin CSRF validation).
  - ~19 MB read-only `distroless/static-debian12:nonroot` container with embedded PWA and in-process `pkg/jobs` scheduler, zero published host ports, dedicated `cloudflared` sidecar, and 5 least-privilege PostgreSQL roles (`budget_readonly` has zero access to `auth` and `ops.kv_settings`).

## Local Checks

```bash
go vet -mod=vendor ./cmd/... ./internal/...
go test -mod=vendor -v -race ./cmd/... ./internal/...
npm --prefix web run lint && npm --prefix web run test:contrast && npm --prefix web run check && npm --prefix web run build
```

## Documentation

- [Unraid, Cloudflare Tunnel, Google OIDC & Deployment Setup](docs/SETUP.md)
- [Access & Operations Guide (Google Drive Mirror)](docs/DRIVE_ACCESS_GUIDE.md)
- [Gemini Scheduled Tasks Guide (Google Photos Receipts & Gmail Bills)](docs/GEMINI-TASKS.md)
- [Agent & Security Invariants](AGENTS.md)
