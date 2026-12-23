# Setup Guide — Budget Management

Budget Management runs as a single ~25 MB Go 1.26 distroless binary (embedding the SvelteKit 5 PWA and background worker jobs) alongside PostgreSQL 16 and a dedicated `cloudflared` sidecar on Unraid — zero published host ports.

## 1. Google Cloud OAuth 2.0 Client (Sign in with Google)
1. In your Google Cloud Project, use the shared **Homelab** Web application OAuth 2.0 Client ID.
2. Add Authorized Redirect URIs on that client:
   - Production: `https://budget.<your-domain>/auth/google/callback`
   - Optional Preview: `https://budget-preview.<your-domain>/auth/google/callback`
3. Populate `HOMELAB_GOOGLE_CLIENT_ID` and `HOMELAB_GOOGLE_CLIENT_SECRET` in `/mnt/user/appdata/budget/env/budget.env`.

## 2. Cloudflare Tunnel
1. Create a dedicated Cloudflare Tunnel for Budget and copy the tunnel token into `BUDGET_CLOUDFLARE_TUNNEL_TOKEN`.
2. Add a Public Hostname `budget.<your-domain>` pointing to `http://app:8080` (or `http://127.0.0.1:8000` if setting `BUDGET_LISTEN_ADDR=:8000` with the sidecar sharing `app`'s network namespace).
3. Add a Cloudflare Cache Rule bypassing cache on:
   - `/mcp`, `/auth/*`, `/authorize`, `/token`, `/register`, `/revoke`, `/.well-known/*`, `/api/*`
4. Keep Cloudflare Access **OFF** on `/mcp` and `/.well-known/*` (MCP uses its own OAuth 2.1 + PKCE `S256` authentication).

## 3. Host Environment File (`chmod 600`)
1. Copy `ops/env/budget.env.example` to `/mnt/user/appdata/budget/env/budget.env` and `chmod 600`.
2. Generate random 36-byte secrets for `BUDGET_SESSION_SECRET` and `BUDGET_SECRET_STORE_KEY`:
   ```bash
   openssl rand -base64 36
   ```
3. Ensure upload/media directories are writable by `nonroot` (`65532:65532`):
   ```bash
   mkdir -p /mnt/user/appdata/budget/uploads /mnt/user/appdata/budget/media
   chown -R 65532:65532 /mnt/user/appdata/budget/uploads /mnt/user/appdata/budget/media
   ```

## 4. Database Bootstrap & Migrations
1. Start Postgres: `./ops/dc.sh up -d db`
2. On a brand-new database, run `db/migrations/0001_roles_and_extensions.sql` as `postgres` and assign login passwords to `budget_owner`, `budget_app`, `budget_worker`, `budget_readonly`, and `budget_backup`.
3. Apply migrations `0002`–`0016`:
   ```bash
   ./ops/dc.sh --profile tools run --rm migrate
   ```

## 5. Deploy & Connect AI Assistants
1. Deploy:
   ```bash
   ./ops/deploy.sh
   ```
2. Sign in at `https://budget.<your-domain>` with your allowlisted Google account.
3. Connect **Gemini** or **Claude** by entering `https://budget.<your-domain>/mcp` — 1-click pending-until-approved OAuth 2.1 DCR is always on, and connected clients or Personal Access Tokens (`budget_pat_...`) can be managed in **Settings → Connected AI & MCP Clients**.
