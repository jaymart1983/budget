# Agent Guide — Budget Management

Self-hosted household financial & budget management **PWA** for Unraid behind Cloudflare Tunnel, built with FastAPI, PostgreSQL 16, SvelteKit 5, SimpleFIN bank sync, and two-way Gemini integration (OAuth 2.1 MCP + Gemini API).

---

## 1. Security, Privacy & Auth Invariants

1. **Zero secrets or personal financial data in git:** Never commit `.env` files, real email addresses, Google Client IDs/Secrets, SimpleFIN access URLs, Gemini API keys, bank account numbers, balances, or personal spreadsheet exports. All real credentials live exclusively in host-local `.env` and secret files on Unraid (`chmod 600` / `chmod 400`).
2. **Homelab Cross-App Federated Auth (`homelab-ops/docs/auth-spec.md`):**
   - Human login uses **Google OpenID Connect (OIDC)** with PKCE (`S256`), JWKS signature verification, `AUTH_ALLOWED_EMAILS` allowlist, and immutable `google_sub` pinning. No per-app passwords or TOTP apps.
   - Sessions use `__Host-budget_session` over HTTPS (`budget_session` only on local HTTP dev), `HttpOnly`, `SameSite=Lax`, `Path=/`, HMAC-SHA256 hashed in DB via `APP_SESSION_KEY`.
   - All cookie-authenticated state-changing requests (`POST`, `PUT`, `PATCH`, `DELETE`) enforce `Origin` / `Referer` CSRF validation against `APP_PUBLIC_ORIGIN`.
   - Production fails closed at startup if `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`, or `AUTH_ALLOWED_EMAILS` is empty. `AUTH_DEV_LOGIN=1` is strictly restricted to `http://localhost:...` or `http://127.0.0.1:...`.
3. **MCP `/mcp` Security:**
   - Streamable HTTP (stateless JSON) protected by **OAuth 2.1** (PKCE `S256`, confidential clients for Gemini with `oauth-redirect.googleusercontent.com` `/r/` & `/a/` and non-rotating refresh tokens, pinned Claude CIMD public client, admin-gated `/register` window <= 15m) **and** revocable **Personal Access Tokens** (`bg_pat_...`).
   - Enforces DNS rebinding protection (`Host` and `Origin` checked against `APP_PUBLIC_ORIGIN`, returning `421` otherwise).
   - Guarded SQL queries (`query_ledger_sql`) execute strictly under the `budget_readonly` PostgreSQL role with statement timeout and row limits; `budget_readonly` has **zero privileges** on schema `auth`.
4. **Zero open host ports in production:** `app` runs Uvicorn on `127.0.0.1:8000` alongside bundled `cloudflared` (`TUNNEL_TOKEN`).
5. **No raw HTML injection in PWA:** Never use `{@html}`, `innerHTML`, or third-party CDN scripts in `web/`.

---

## 2. Repository Layout

| Path | Purpose |
|---|---|
| `budget/` | Python 3.12 FastAPI app, Google OIDC & OAuth 2.1 MCP server, SimpleFIN/importers/Gemini services, background worker. |
| `db/migrations/` | Append-only `dbmate` SQL migrations (`0001`–`0006`) with 5 least-privilege Postgres roles. |
| `web/` | SvelteKit 5 static PWA (`adapter-static`, TypeScript, installable on Android & iOS). |
| `ops/` | Unraid `compose.yml`, `compose.local.yml`, `app-entry.sh`, `dc.sh`, `deploy.sh`, `backup.sh`, `env/*.env.example`. |
| `docs/` | `SETUP.md` (Unraid + Cloudflare + Google OIDC + SimpleFIN + Gemini) and `GEMINI-TASKS.md` (scheduled task prompts). |
| `tests/` | Automated unit & integration tests (auth spec, OAuth 2.1 MCP, importers, SimpleFIN, calculators, Gemini, E2E API). |

---

## 3. Local Checks

```bash
uv run ruff check budget tests
uv run pytest -v
npm --prefix web run check && npm --prefix web run build
```
