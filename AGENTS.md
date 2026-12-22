# Agent Guide — Budget Management

Self-hosted household financial & budget management **PWA + MCP server** for Unraid behind Cloudflare Tunnel, built on **`jaymart1983/modular-web-app-platform`** (`Go 1.26` single static binary + embedded SvelteKit 5 PWA + CSS `@layer` tokens + PostgreSQL 16 + dedicated `cloudflared` sidecar).

---

## 1. Security, Privacy & Auth Invariants

1. **Zero secrets or personal financial data in git or Google Drive:** Never commit `.env` files, real email addresses, private domains, Google Client IDs/Secrets, SimpleFIN access URLs, Gemini API keys, bank account numbers, balances, or personal spreadsheet exports. All real credentials live exclusively in host-local `/mnt/user/appdata/budget/env/budget.env` (`chmod 600`) with `BUDGET_*` prefixes mapped in `ops/compose.yml` to generic container env vars.
2. **Homelab Cross-App Federated Auth (`homelab-ops/docs/auth-spec.md` & `modular-web-app-platform/pkg/auth`):**
   - Human login uses **Google OpenID Connect (OIDC)** with PKCE (`S256`), JWKS signature verification, `AUTH_ALLOWED_EMAILS` allowlist, and immutable `google_sub` pinning.
   - Sessions use `__Host-budget_session` over HTTPS (`budget_session` only on local HTTP dev), `HttpOnly`, `SameSite=Lax`, `Path=/`, HMAC-SHA256 hashed in DB via `APP_SESSION_KEY`.
   - All cookie-authenticated state-changing requests (`POST`, `PUT`, `PATCH`, `DELETE`) enforce `Origin` / `Referer` CSRF validation against `APP_PUBLIC_ORIGIN`.
   - Production fails closed at startup if `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`, or `AUTH_ALLOWED_EMAILS` is empty. `AUTH_DEV_LOGIN=1` is strictly restricted to `http://localhost:...` or `http://127.0.0.1:...`.
3. **MCP `/mcp` Security (`homelab-ops/docs/mcp-spec.md` & `modular-web-app-platform/pkg/mcp`):**
   - Streamable HTTP (stateless JSON-RPC) with unified **1-click OAuth 2.1** (PKCE `S256`, always-on pending-until-approved RFC 7591 DCR, confidential client support with non-rotating refresh tokens for `oauth-redirect.googleusercontent.com`, pinned Claude CIMD, interactive `ui://budget/*` MCP Apps) **and** revocable **Personal Access Tokens** (`budget_pat_...`).
   - Enforces DNS rebinding protection (`Host` and `Origin` checked against `APP_PUBLIC_ORIGIN`, returning `421` otherwise).
   - Guarded SQL queries (`query_ledger_sql`) execute strictly under the `budget_readonly` PostgreSQL role via `pkg/db.QueryReadOnly`; `budget_readonly` has **zero privileges** on schema `auth` and `ops.kv_settings`.
4. **Zero open host ports in production:** `app` runs as a read-only distroless non-root container alongside a dedicated `cloudflared` sidecar (`TUNNEL_TOKEN`).
5. **No raw HTML injection in PWA:** Never use `{@html}`, `innerHTML`, `outerHTML`, or `insertAdjacentHTML` in `web/src/` (enforced by ESLint `npm --prefix web run lint`).

---

## 2. Repository Layout

| Path | Purpose |
|---|---|
| `cmd/budget/main.go` | Single-binary entrypoint wiring `modular-web-app-platform/pkg/*`, embedded PWA (`web/embed.go`), in-process `pkg/jobs` scheduler, and `-healthcheck` probe. |
| `internal/domain/` | Budget domain logic: accounts/ledger/reimbursements (`accounts_ledger.go`), master/monthly/alternate budgets (`budget.go`), calculators & Federal/ID/UT tax engine (`calculators.go`, `income_taxes.go`), assets/debts/PITI amortization/retirement (`wealth_retirement.go`), SimpleFIN/reconciler/Gmail/Gemini AI intake (`integrations.go`), MCP tools & `ui://` apps (`mcp_tools.go`). |
| `vendor/` | Vendored Go dependencies (including `modular-web-app-platform`) for offline-safe CI and Docker builds (`-mod=vendor`). |
| `db/migrations/` | Append-only `dbmate` SQL migrations (`0001`–`0016`) with least-privilege Postgres roles. |
| `web/` | SvelteKit 5 static PWA (`adapter-static`, TypeScript, CSS `@layer` tokens + WCAG 2.1 AA contrast gate, ESLint no-`{@html}` guard). |
| `ops/` | Unraid `compose.yml`, `compose.local.yml`, `dc.sh`, `deploy.sh`, `backup.sh`, `env/budget.env.example`. |
| `docs/` | `SETUP.md`, `DRIVE_ACCESS_GUIDE.md`, and `GEMINI-TASKS.md`. |

---

## 3. Local Checks

```bash
go vet -mod=vendor ./cmd/... ./internal/...
go test -mod=vendor -v -race ./cmd/... ./internal/...
npm --prefix web run lint && npm --prefix web run test:contrast && npm --prefix web run check && npm --prefix web run build
```
