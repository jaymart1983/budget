# Unraid & Production Deployment Guide

Step-by-step guide to deploy **Budget Management** on your Unraid server behind a **Cloudflare Tunnel** with **Google OIDC sign-in** (per `homelab-ops/docs/auth-spec.md`), **SimpleFIN bank sync**, and **Gemini** connectivity.

> **Security Rule:** Never commit real email addresses, Google Client IDs/Secrets, SimpleFIN access URLs, Gemini API keys, or personal spreadsheets to git. All credentials live strictly in `/mnt/user/appdata/budget/{env,secrets}` (`chmod 600` / `chmod 400`).

---

## 1. Host Directories & Permissions on Unraid

```bash
BASE=/mnt/user/appdata/budget
mkdir -p "$BASE"/{env,secrets,uploads} /mnt/cache/appdata/budget/pgdata /mnt/main/budget-backups
chmod 700 "$BASE"/{env,secrets}
chown -R 10001:10001 "$BASE/uploads" /mnt/main/budget-backups
```

Copy `ops/env/*.env.example` into `$BASE/env/*.env` with mode `600`:

```bash
for f in host db migrate app worker; do
  install -m 600 ops/env/${f}.env.example "$BASE/env/${f}.env"
done
```

Generate strong random keys and database passwords:

```bash
openssl rand -base64 32   # APP_SESSION_KEY
openssl rand -base64 32   # APP_SECRET_STORE_KEY (distinct from session key)
openssl rand -base64 32 > "$BASE/secrets/backup_passphrase"
touch "$BASE/secrets/gemini_api_key" "$BASE/secrets/simplefin_access_url"
chown -R 10001:10001 "$BASE/secrets"
chmod 400 "$BASE/secrets/"*

# Generate 5 distinct Postgres role passwords:
for r in postgres budget_owner budget_app budget_worker budget_readonly budget_backup; do
  printf '%s=%s\n' "$r" "$(openssl rand -hex 24)"
done
```

---

## 2. Google OIDC Setup (Sign in with Google)

Per `homelab-ops/docs/auth-spec.md`:

1. Open [Google Cloud Console → APIs & Services → Credentials](https://console.cloud.google.com/apis/credentials).
2. Create (or reuse your homelab) **OAuth 2.0 Client ID** of type **Web application**.
3. Add Authorized Redirect URI:
   ```text
   https://budget.<your-domain>/auth/google/callback
   ```
4. Put `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`, `APP_PUBLIC_ORIGIN=https://budget.<your-domain>`, `AUTH_ALLOWED_EMAILS`, and `AUTH_ADMIN_EMAILS` into `$BASE/env/app.env`.

---

## 3. Cloudflare Tunnel Setup (Zero Open Ports)

1. In Cloudflare Zero Trust → **Networks → Tunnels**, create a tunnel (e.g. `budget`).
2. Add a Public Hostname: `budget.<your-domain>` → `http://127.0.0.1:8000`.
3. Copy the tunnel token into `TUNNEL_TOKEN=` in `$BASE/env/app.env`.
4. *(Recommended)* Add a Cloudflare WAF rate-limit rule on `/auth/*`, `/authorize`, `/token`, `/register` (e.g. 60 req/min per IP — do not go lower, as Gemini/Claude share egress IPs).

---

## 4. Bootstrap PostgreSQL Roles & Run Migrations

```bash
cd /path/to/budget-management/ops
./dc.sh up -d db

# Bootstrap the 5 least-privilege roles as postgres superuser:
./dc.sh exec -T db psql -U postgres -d budget -v ON_ERROR_STOP=1 < ../db/migrations/0001_roles_and_extensions.sql

# Grant LOGIN and assign passwords matching your env files:
./dc.sh exec -T db psql -U postgres -d budget -v ON_ERROR_STOP=1 <<'SQL'
ALTER ROLE budget_owner    WITH LOGIN PASSWORD '<OWNER_PW>';
ALTER ROLE budget_app      WITH LOGIN PASSWORD '<APP_PW>';
ALTER ROLE budget_worker   WITH LOGIN PASSWORD '<WORKER_PW>';
ALTER ROLE budget_readonly WITH LOGIN PASSWORD '<READONLY_PW>';
ALTER ROLE budget_backup   WITH LOGIN PASSWORD '<BACKUP_PW>';
SQL

# Run all migrations and start app + worker:
./deploy.sh
```

---

## 5. First Sign-In, PWA Install & Data Onboarding

1. Open `https://budget.<your-domain>` and click **Sign in with Google** using an allowlisted email.
2. **Install as PWA:**
   - **iOS (Safari):** Tap **Share → Add to Home Screen**. (If an older iOS standalone PWA doesn't share Safari cookies, generate a 2-minute **Device Sign-In Code** in **Settings** on Safari and paste it into the standalone app.)
   - **Android (Chrome):** Tap **Install app** from the browser menu.
3. **Import your existing 2025/2026 Family Budget Google Sheets:**
   - Export your Google Sheet as `.xlsx` (`File → Download → Microsoft Excel`).
   - Go to **Ledger → Import Family Budget (.xlsx)** to seed your monthly bills, per-account mapping, annual sinking funds, incomes, 401(k) assumptions, and autopay directory.
4. **Connect Banks via SimpleFIN (all connected bank, credit card, investment, and loan accounts):**
   - Link your institutions at [SimpleFIN Bridge](https://bridge.simplefin.org/) (\$15/yr) or [Lunch Flow](https://www.lunchflow.app/) (multi-aggregator SimpleFIN server).
   - Generate a one-time **Setup Token**, paste it in **Settings → SimpleFIN Bank Sync**, and click **Claim & Sync**.
   - For multi-year history backfill (>90 days) or statements, upload CSV/OFX/QFX files in **Ledger → Import CSV / OFX**.
5. **Configure Gemini API Key (In-App Receipt OCR, Chat & Insights):**
   - Put your key in `$BASE/secrets/gemini_api_key` **or** save it encrypted in **Settings → Gemini API Key** (defaults to `gemini-2.5-flash`).
6. **Connect Gemini App & Scheduled Tasks (`/mcp`):**
   - Follow [docs/GEMINI-TASKS.md](GEMINI-TASKS.md).
