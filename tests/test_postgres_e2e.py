"""End-to-end integration tests against a live PostgreSQL 16 database with all 6 migrations and 5 roles."""

from __future__ import annotations

import io
import json
import os
import re
import secrets
from datetime import UTC, date, datetime, timedelta
from urllib.parse import parse_qs, urlsplit

import httpx
import jwt
import openpyxl
import psycopg
import pytest
from cryptography.hazmat.primitives.asymmetric import rsa

from budget.auth.crypto import pkce_s256
from budget.config import Settings
from budget.main import create_app

pytestmark = pytest.mark.skipif(
    not os.environ.get("TEST_DATABASE_URL"),
    reason="Set TEST_DATABASE_URL to run live PostgreSQL 16 E2E tests.",
)


def _live_settings() -> Settings:
    return Settings(
        app_public_origin="http://127.0.0.1:8000",
        app_name="Budget E2E",
        app_short_name="Budget",
        app_session_key="ZTJlX3Nlc3Npb25fa2V5XzMyX2J5dGVzX3Rlc3Rfb2s=",
        app_secret_store_key="ZTJlX3NlY3JldF9rZXlfMzJfYnl0ZXNfdGVzdF9vaz0=",
        google_client_id="e2e-google-client.apps.googleusercontent.com",
        google_client_secret="e2e-google-secret",
        auth_allowed_emails=frozenset({"admin@example.test", "partner@example.test"}),
        auth_admin_emails=frozenset({"admin@example.test"}),
        auth_session_days=60,
        auth_dev_login=True,
        database_url=os.environ["TEST_DATABASE_URL"],
        readonly_database_url=os.environ.get("TEST_READONLY_DATABASE_URL") or os.environ["TEST_DATABASE_URL"],
    )


@pytest.mark.asyncio
async def test_readonly_role_isolation() -> None:
    ro_dsn = os.environ.get("TEST_READONLY_DATABASE_URL")
    if not ro_dsn:
        pytest.skip("TEST_READONLY_DATABASE_URL not set")
    async with await psycopg.AsyncConnection.connect(ro_dsn) as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT COUNT(*) FROM fin.categories")
            assert (await cur.fetchone())[0] >= 10
            with pytest.raises(psycopg.errors.InsufficientPrivilege):
                await cur.execute("SELECT * FROM auth.users")
            await conn.rollback()
            with pytest.raises(psycopg.errors.InsufficientPrivilege):
                await cur.execute("SELECT * FROM ops.kv_settings")


@pytest.mark.asyncio
async def test_full_oidc_api_and_gemini_mcp_flow() -> None:
    settings = _live_settings()
    app = create_app(settings)

    # Wire deterministic RSA keypair for Google OIDC callback test
    priv = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    pub_jwk = json.loads(jwt.algorithms.RSAAlgorithm.to_jwk(priv.public_key()))
    pub_jwk["kid"] = "e2e-kid"
    pub_jwk["use"] = "sig"
    pub_jwk["alg"] = "RS256"

    async def fake_jwks(force_refresh: bool = False) -> dict:
        return {"keys": [pub_jwk]}

    captured_nonce: dict[str, str] = {"nonce": "", "email": "admin@example.test", "sub": "sub-admin-1"}

    async def fake_exchange(code: str, code_verifier: str, settings: Settings) -> dict:
        cfg = settings
        now = datetime.now(UTC)
        id_tok = jwt.encode(
            {
                "iss": "https://accounts.google.com",
                "aud": cfg.google_client_id,
                "sub": captured_nonce["sub"],
                "email": captured_nonce["email"],
                "email_verified": True,
                "name": "Household Admin",
                "nonce": captured_nonce["nonce"],
                "iat": int(now.timestamp()),
                "exp": int((now + timedelta(minutes=5)).timestamp()),
            },
            priv,
            algorithm="RS256",
            headers={"kid": "e2e-kid"},
        )
        return {"id_token": id_tok, "access_token": "unused"}

    app.state.oidc_jwks_fetcher = fake_jwks
    app.state.oidc_token_exchanger = fake_exchange

    async with app.router.lifespan_context(app):
        async with app.state.db.connection() as conn:
            async with conn.cursor() as cur:
                for tbl in (
                    "fin.receipt_items",
                    "fin.receipts",
                    "fin.bill_statement_lines",
                    "fin.bill_statements",
                    "fin.recurring_bill_occurrences",
                    "fin.recurring_bills",
                    "fin.transaction_splits",
                    "fin.transactions",
                    "fin.account_balance_snapshots",
                    "fin.holdings",
                    "fin.accounts",
                    "fin.institutions",
                    "fin.scenario_items",
                    "fin.budget_scenarios",
                    "fin.income_sources",
                    "fin.autopay_directory",
                    "ops.sync_runs",
                    "ops.ai_insights",
                    "ops.mcp_calls",
                    "ops.kv_settings",
                    "auth.oauth_tokens",
                    "auth.oauth_codes",
                    "auth.oauth_clients",
                    "auth.personal_access_tokens",
                    "auth.device_login_codes",
                    "auth.oidc_transactions",
                    "auth.sessions",
                    "auth.users",
                ):
                    await cur.execute(f"DELETE FROM {tbl}")
            await conn.commit()
        transport = httpx.ASGITransport(app=app)
        async with httpx.AsyncClient(transport=transport, base_url="http://127.0.0.1:8000", follow_redirects=False) as client:
            # 1. Health check
            h = await client.get("/healthz")
            assert h.status_code == 200

            # 2. Denied Google user gets 403
            start = await client.get("/auth/google/start?next=/bills")
            assert start.status_code == 302
            q = parse_qs(urlsplit(start.headers["location"]).query)
            captured_nonce["nonce"] = q["nonce"][0]
            captured_nonce["email"] = "intruder@evil.test"
            captured_nonce["sub"] = "sub-evil"
            denied = await client.get(f"/auth/google/callback?code=c1&state={q['state'][0]}")
            assert denied.status_code == 403

            # 3. Allowlisted Google user signs in and pins sub
            start2 = await client.get("/auth/google/start?next=/bills")
            q2 = parse_qs(urlsplit(start2.headers["location"]).query)
            captured_nonce["nonce"] = q2["nonce"][0]
            captured_nonce["email"] = "admin@example.test"
            captured_nonce["sub"] = "sub-admin-1"
            cb = await client.get(f"/auth/google/callback?code=c2&state={q2['state'][0]}")
            assert cb.status_code == 303
            assert cb.headers["location"] == "/bills"
            assert "budget_session" in client.cookies

            me = await client.get("/api/auth/me")
            assert me.status_code == 200
            assert me.json()["user"]["role"] == "admin"

            # 4. CSRF check blocks cross-origin POST
            bad_csrf = await client.post(
                "/api/accounts",
                json={"code": "BAD", "name": "Bad"},
                headers={"Origin": "https://evil.example"},
            )
            assert bad_csrf.status_code == 403

            origin_hdr = {"Origin": "http://127.0.0.1:8000"}

            # 5. Create accounts + import Family Budget .xlsx + import CSV
            r_wf = await client.post(
                "/api/accounts",
                json={"code": "WF-J", "name": "Wells Fargo Checking", "institution_name": "Wells Fargo", "account_type": "checking", "current_balance": 12500.00},
                headers=origin_hdr,
            )
            assert r_wf.status_code == 201
            wf_id = r_wf.json()["account"]["id"]

            r_cc = await client.post(
                "/api/accounts",
                json={"code": "CHASE", "name": "Chase Sapphire", "institution_name": "Chase", "account_type": "credit_card", "current_balance": 1247.82},
                headers=origin_hdr,
            )
            assert r_cc.status_code == 201
            cc_id = r_cc.json()["account"]["id"]

            # Upload synthetic Family Budget .xlsx
            wb = openpyxl.Workbook()
            ws = wb.active
            ws.title = "BUDGET 2026"
            ws.append(["Order", "Paid", "Due", "Acct", "Bill", "$$", "NOTES"])
            ws.append([1, 1, 1, "WF-J", "House Mortgage (PennyMac)", 3200.00, ""])
            ws.append([2, None, 11, "WF-J", "House Internet (Sparklight)", 85.84, ""])
            ws.append([3, None, 1, "CHASE", "T-Mobile Home Backup", 27.10, ""])
            ws.append([])
            ws.append([None, "Paid", "Date", "Acct", "Bill", "$$", "Notes"])
            ws.append([None, None, date(2026, 7, 1), "WF-J", "Geico Insurance", 1800.00, ""])
            ws.append([None, None, None, None, "Yearly Total", 1800.00, None])
            buf = io.BytesIO()
            wb.save(buf)

            imp = await client.post(
                "/api/import/budget-xlsx",
                files={"file": ("budget_2026.xlsx", buf.getvalue(), "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")},
                headers=origin_hdr,
            )
            assert imp.status_code == 200
            assert imp.json()["monthly_bills_imported"] == 3
            assert imp.json()["annual_bills_imported"] == 1

            # Import a Costco CC charge so receipt auto-matcher can link to it
            today_str = date.today().isoformat()
            csv_body = f"Date,Description,Amount\n{today_str},COSTCO WHSE #101,-247.82\n{today_str},SPARKLIGHT INTERNET,-95.00\n"
            csv_imp = await client.post(
                "/api/import/csv-ofx",
                data={"account_id": str(cc_id)},
                files={"file": ("chase.csv", csv_body.encode(), "text/csv")},
                headers=origin_hdr,
            )
            assert csv_imp.status_code == 200
            assert csv_imp.json()["added"] == 2

            # Verify Dashboard per-account rollups
            dash = await client.get("/api/dashboard")
            assert dash.status_code == 200
            d = dash.json()
            assert d["monthly_outgoing"]["total_expected"] > 3300
            assert d["monthly_outgoing"]["annual_sinking_monthly"] == 150.0
            assert len(d["monthly_outgoing"]["by_account"]) >= 2

            # Verify MCP-only settings status reports /mcp endpoint cleanly
            st_res = await client.get("/api/settings/status")
            assert st_res.status_code == 200
            assert st_res.json()["mcp_url"].endswith("/mcp")

            # 6. OAuth 2.1 + Gemini /mcp flow
            prm = await client.get("/.well-known/oauth-protected-resource/mcp")
            assert prm.status_code == 200
            assert prm.json()["resource"] == "http://127.0.0.1:8000/mcp"

            unauth_mcp = await client.post("/mcp", json={"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
            assert unauth_mcp.status_code == 401
            assert "resource_metadata=" in unauth_mcp.headers["www-authenticate"]

            # DNS rebinding check returns 421
            bad_host = await client.post(
                "/mcp",
                json={"jsonrpc": "2.0", "id": 1, "method": "tools/list"},
                headers={"Host": "evil.attacker:8000"},
            )
            assert bad_host.status_code == 421

            # Admin creates confidential OAuth client for Gemini
            c_res = await client.post(
                "/api/settings/oauth-clients",
                json={"client_name": "Gemini Household"},
                headers=origin_hdr,
            )
            assert c_res.status_code == 201
            client_id = c_res.json()["client_id"]
            client_secret = c_res.json()["client_secret"]

            # Gemini /authorize with Google redirect URI & 1200-char state + PKCE
            verifier = secrets.token_urlsafe(48)
            challenge = pkce_s256(verifier)
            gemini_redirect = "https://oauth-redirect.googleusercontent.com/r/budget-household"
            long_state = "s" * 1200
            auth_qs = (
                f"response_type=code&client_id={client_id}&redirect_uri={gemini_redirect}"
                f"&scope=budget:read+budget:write&state={long_state}"
                f"&code_challenge={challenge}&code_challenge_method=S256"
                f"&resource=http://127.0.0.1:8000/mcp"
            )
            consent_page = await client.get(f"/authorize?{auth_qs}")
            assert consent_page.status_code == 200
            assert "oauth-redirect.googleusercontent.com" in consent_page.text

            # Extract csrf_token from consent HTML form
            marker = 'name="csrf_token" value="'
            idx = consent_page.text.index(marker) + len(marker)
            csrf_tok = consent_page.text[idx : consent_page.text.index('"', idx)]

            approved = await client.post(
                "/authorize",
                data={
                    "csrf_token": csrf_tok,
                    "decision": "approve",
                    "response_type": "code",
                    "scope": "budget:read budget:write",
                    "client_id": client_id,
                    "redirect_uri": gemini_redirect,
                    "state": long_state,
                    "code_challenge": challenge,
                    "code_challenge_method": "S256",
                    "resource": "http://127.0.0.1:8000/mcp",
                    "scopes": ["budget:read", "budget:write"],
                },
                headers=origin_hdr,
            )
            assert approved.status_code == 303
            loc_q = parse_qs(urlsplit(approved.headers["location"]).query)
            assert loc_q["state"][0] == long_state
            auth_code = loc_q["code"][0]

            # Exchange auth code for access + refresh token
            tok_res = await client.post(
                "/token",
                data={
                    "grant_type": "authorization_code",
                    "code": auth_code,
                    "redirect_uri": gemini_redirect,
                    "client_id": client_id,
                    "client_secret": client_secret,
                    "code_verifier": verifier,
                    "resource": "http://127.0.0.1:8000/mcp",
                },
            )
            assert tok_res.status_code == 200
            tok_data = tok_res.json()
            access_token = tok_data["access_token"]
            refresh_token = tok_data["refresh_token"]
            assert access_token.startswith("bg_at_")
            assert refresh_token.startswith("bg_rt_")

            # Verify non-rotating refresh token for Google Gemini
            ref_res = await client.post(
                "/token",
                data={
                    "grant_type": "refresh_token",
                    "refresh_token": refresh_token,
                    "client_id": client_id,
                    "client_secret": client_secret,
                },
            )
            assert ref_res.status_code == 200
            assert ref_res.json()["access_token"].startswith("bg_at_")
            assert ref_res.json().get("refresh_token", refresh_token) == refresh_token
            # Second refresh with same refresh_token succeeds (non-rotating for Google!)
            ref_res2 = await client.post(
                "/token",
                data={
                    "grant_type": "refresh_token",
                    "refresh_token": refresh_token,
                    "client_id": client_id,
                    "client_secret": client_secret,
                },
            )
            assert ref_res2.status_code == 200

            # Call live Streamable HTTP /mcp endpoints as Gemini!
            mcp_hdrs = {
                "Authorization": f"Bearer {access_token}",
                "Accept": "application/json, text/event-stream",
            }
            init_r = await client.post(
                "/mcp",
                headers=mcp_hdrs,
                json={
                    "jsonrpc": "2.0",
                    "id": 1,
                    "method": "initialize",
                    "params": {
                        "protocolVersion": "2025-03-26",
                        "capabilities": {},
                        "clientInfo": {"name": "gemini-test", "version": "1.0"},
                    },
                },
            )
            assert init_r.status_code == 200
            server_info = init_r.json()["result"]["serverInfo"]
            assert server_info["name"] == "Budget E2E"
            assert server_info["title"] == "Budget E2E"
            assert any(i["src"].endswith("/icons/icon-512.png") for i in server_info.get("icons", []))

            list_r = await client.post("/mcp", headers=mcp_hdrs, json={"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
            assert list_r.status_code == 200
            tool_names = {t["name"] for t in list_r.json()["result"]["tools"]}
            assert {"get_financial_overview", "ingest_receipt", "ingest_bill_statement", "query_ledger_sql"}.issubset(tool_names)

            # Ingest Costco receipt via MCP -> should auto-match the -$247.82 Costco transaction!
            ing_r = await client.post(
                "/mcp",
                headers=mcp_hdrs,
                json={
                    "jsonrpc": "2.0",
                    "id": 3,
                    "method": "tools/call",
                    "params": {
                        "name": "ingest_receipt",
                        "arguments": {
                            "merchant_name": "Costco Wholesale",
                            "receipt_date": today_str,
                            "total": 247.82,
                            "source_photo_ref": "gphotos:costco-receipt-001",
                            "items": [
                                {"raw_name": "KS ORG MILK", "normalized_name": "Organic Milk", "quantity": 2, "unit": "gal", "unit_price": 6.49, "line_total": 12.98, "category_hint": "Food & Groceries"},
                                {"raw_name": "KS PAPER TOWELS", "normalized_name": "Paper Towels", "quantity": 1, "unit": "pk", "unit_price": 21.99, "line_total": 21.99, "category_hint": "Shopping & Household"},
                            ],
                        },
                    },
                },
            )
            assert ing_r.status_code == 200
            ing_payload = json.loads(ing_r.json()["result"]["content"][0]["text"])
            assert ing_payload["duplicate"] is False
            assert ing_payload["matched_transaction_id"] is not None
            assert ing_payload["items_saved"] == 2

            # Repeat call deduplicates cleanly on source_photo_ref!
            ing_dup = await client.post(
                "/mcp",
                headers=mcp_hdrs,
                json={
                    "jsonrpc": "2.0",
                    "id": 4,
                    "method": "tools/call",
                    "params": {
                        "name": "ingest_receipt",
                        "arguments": {
                            "merchant_name": "Costco Wholesale",
                            "receipt_date": today_str,
                            "total": 247.82,
                            "source_photo_ref": "gphotos:costco-receipt-001",
                            "items": [],
                        },
                    },
                },
            )
            dup_payload = json.loads(ing_dup.json()["result"]["content"][0]["text"])
            assert dup_payload["duplicate"] is True

            # Guarded SQL tool runs via budget_readonly and blocks auth.*
            sql_ok = await client.post(
                "/mcp",
                headers=mcp_hdrs,
                json={
                    "jsonrpc": "2.0",
                    "id": 5,
                    "method": "tools/call",
                    "params": {"name": "query_ledger_sql", "arguments": {"sql": "SELECT item_name, line_total FROM fin.v_receipt_items_enriched"}},
                },
            )
            assert sql_ok.status_code == 200
            assert "Organic Milk" in sql_ok.json()["result"]["content"][0]["text"]

            sql_bad = await client.post(
                "/mcp",
                headers=mcp_hdrs,
                json={
                    "jsonrpc": "2.0",
                    "id": 6,
                    "method": "tools/call",
                    "params": {"name": "query_ledger_sql", "arguments": {"sql": "SELECT * FROM auth.users"}},
                },
            )
            assert sql_bad.json()["result"]["isError"] is True

            # 7. Personal Access Token (PAT) works on /mcp and revokes cleanly
            pat_r = await client.post(
                "/api/settings/pats",
                json={"name": "Antigravity CLI", "scopes": ["budget:read"], "expires_days": 30},
                headers=origin_hdr,
            )
            assert pat_r.status_code == 201
            pat_token = pat_r.json()["token"]
            pat_id = pat_r.json()["record"]["id"]
            assert pat_token.startswith("bg_pat_")

            pat_mcp = await client.post(
                "/mcp",
                headers={"Authorization": f"Bearer {pat_token}", "Accept": "application/json, text/event-stream"},
                json={"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": {"name": "get_financial_overview", "arguments": {}}},
            )
            assert pat_mcp.status_code == 200
            assert wf_id > 0

            del_pat = await client.delete(f"/api/settings/pats/{pat_id}", headers=origin_hdr)
            assert del_pat.status_code == 200
            revoked_mcp = await client.post(
                "/mcp",
                headers={"Authorization": f"Bearer {pat_token}", "Accept": "application/json, text/event-stream"},
                json={"jsonrpc": "2.0", "id": 8, "method": "tools/list"},
            )
            assert revoked_mcp.status_code == 401

            # 8. 1-Click MCP Device Approval Flow (/mcp/device -> /mcp/approve -> /mcp/device/token -> /mcp)
            dev_start = await client.post(
                "/mcp/device",
                json={"client_name": "Antigravity Agent", "scopes": ["budget:read", "budget:write"]},
            )
            assert dev_start.status_code == 200
            dev_json = dev_start.json()
            device_code = dev_json["device_code"]
            user_code = dev_json["user_code"]
            assert dev_json["verification_uri_complete"].endswith(f"/mcp/approve?code={user_code}")

            # Polling before approval -> authorization_pending
            poll_pending = await client.post("/mcp/device/token", json={"device_code": device_code})
            assert poll_pending.status_code == 400
            assert poll_pending.json()["error"] == "authorization_pending"

            # Open 1-click approval page and click Approve
            approve_page = await client.get(f"/mcp/approve?code={user_code}")
            assert approve_page.status_code == 200
            assert "Antigravity Agent" in approve_page.text
            csrf_match = re.search(r'name="csrf_token"\s+value="([^"]+)"', approve_page.text)
            assert csrf_match is not None
            approve_post = await client.post(
                "/mcp/approve",
                data={
                    "code": user_code,
                    "csrf_token": csrf_match.group(1),
                    "decision": "approve",
                    "scopes": ["budget:read", "budget:write"],
                },
                headers=origin_hdr,
            )
            assert approve_post.status_code == 200
            assert "Approved Antigravity Agent" in approve_post.text

            # Polling now returns the minted bg_pat_... key once and wipes temporary copy
            poll_ok = await client.post("/mcp/device/token", json={"device_code": device_code})
            assert poll_ok.status_code == 200
            minted_key = poll_ok.json()["access_token"]
            assert minted_key.startswith("bg_pat_")

            # Second poll fails (one-time delivery)
            poll_replay = await client.post("/mcp/device/token", json={"device_code": device_code})
            assert poll_replay.status_code == 400
            assert poll_replay.json()["error"] == "invalid_grant"

            # Minted key works immediately on /mcp
            dev_mcp = await client.post(
                "/mcp",
                headers={"Authorization": f"Bearer {minted_key}", "Accept": "application/json, text/event-stream"},
                json={"jsonrpc": "2.0", "id": 9, "method": "tools/list"},
            )
            assert dev_mcp.status_code == 200

            # Hide / Unhide account isolation across accounts, transactions, dashboard, and views
            old_401k_res = await client.post(
                "/api/accounts",
                json={
                    "code": "FID-OLD401K",
                    "name": "Fidelity Old Employer 401(k)",
                    "institution_name": "Fidelity",
                    "account_type": "retirement",
                    "current_balance": 15000.00,
                },
                headers=origin_hdr,
            )
            assert old_401k_res.status_code == 201
            old_401k_id = old_401k_res.json()["account"]["id"]

            tx_401k = await client.post(
                "/api/transactions",
                json={
                    "account_id": old_401k_id,
                    "posted_date": today_str,
                    "amount": -42.50,
                    "merchant_name": "OLD 401K FEE",
                    "description": "Quarterly plan fee",
                },
                headers=origin_hdr,
            )
            assert tx_401k.status_code == 201

            # Hide the old 401(k)
            hide_res = await client.delete(f"/api/accounts/{old_401k_id}", headers=origin_hdr)
            assert hide_res.status_code == 200

            accts_after_hide = (await client.get("/api/accounts")).json()
            assert all(a["id"] != old_401k_id for a in accts_after_hide["accounts"])
            assert any(a["id"] == old_401k_id for a in accts_after_hide["hidden_accounts"])

            # Hidden account transactions must not appear in default /api/transactions or /api/dashboard
            txs_after_hide = (await client.get("/api/transactions", params={"q": "OLD 401K FEE"})).json()
            assert txs_after_hide["total"] == 0
            assert txs_after_hide["items"] == []

            dash_after_hide = (await client.get("/api/dashboard")).json()
            assert all(t["account_id"] != old_401k_id for t in dash_after_hide["recent_transactions"])

            # Restore the hidden account
            restore_res = await client.post(f"/api/accounts/{old_401k_id}/restore", headers=origin_hdr)
            assert restore_res.status_code == 200
            assert restore_res.json()["account"]["is_active"] is True

            accts_after_restore = (await client.get("/api/accounts")).json()
            assert any(a["id"] == old_401k_id for a in accts_after_restore["accounts"])
            assert all(a["id"] != old_401k_id for a in accts_after_restore["hidden_accounts"])

            # Verify MCP Apps resources & new guide / calculator / write tools over /mcp
            res_list = await client.post(
                "/mcp",
                headers=mcp_hdrs,
                json={"jsonrpc": "2.0", "id": 10, "method": "resources/list"},
            )
            assert res_list.status_code == 200
            uris = {r["uri"] for r in res_list.json()["result"]["resources"]}
            assert {"budget://guide", "ui://budget/dashboard", "ui://budget/bills", "ui://budget/debt-planner"}.issubset(uris)

            guide_call = await client.post(
                "/mcp",
                headers=mcp_hdrs,
                json={"jsonrpc": "2.0", "id": 11, "method": "tools/call", "params": {"name": "get_app_guide", "arguments": {}}},
            )
            assert guide_call.status_code == 200
            guide_data = json.loads(guide_call.json()["result"]["content"][0]["text"])
            assert "WF-J" in {a["code"] for a in guide_data["live_context"]["active_accounts"]}

            debt_call = await client.post(
                "/mcp",
                headers=mcp_hdrs,
                json={
                    "jsonrpc": "2.0",
                    "id": 12,
                    "method": "tools/call",
                    "params": {"name": "simulate_debt_payoff", "arguments": {"extra_monthly_payment": 300}},
                },
            )
            assert debt_call.status_code == 200
            debt_data = json.loads(debt_call.json()["result"]["content"][0]["text"])
            assert "comparison" in debt_data

            paid_call = await client.post(
                "/mcp",
                headers=mcp_hdrs,
                json={
                    "jsonrpc": "2.0",
                    "id": 13,
                    "method": "tools/call",
                    "params": {"name": "mark_bill_paid", "arguments": {"bill_name": "Sparklight", "is_paid": True}},
                },
            )
            assert paid_call.status_code == 200
            paid_data = json.loads(paid_call.json()["result"]["content"][0]["text"])
            assert paid_data["ok"] is True
            assert paid_data["occurrence"]["is_paid"] is True

            # Verify Google Gemini CIMD 1-click OAuth flow without prior /register
            cimd_id = "https://accountlinking.google.com/clientidmetadata/user_bound_provider/user_bound_custom-mcp-e2etest01"
            cimd_redir = "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-e2etest01"
            cimd_verifier = "gemini-cimd-pkce-verifier-0123456789abcdefghijklmnopqrstuvwxyz"
            cimd_challenge = pkce_s256(cimd_verifier)

            cimd_auth_get = await client.get(
                "/authorize",
                params={
                    "response_type": "code",
                    "client_id": cimd_id,
                    "redirect_uri": cimd_redir,
                    "scope": "budget:read budget:write",
                    "resource": "http://127.0.0.1:8000/mcp",
                    "code_challenge": cimd_challenge,
                    "code_challenge_method": "S256",
                    "state": "cimd-state-123",
                },
            )
            assert cimd_auth_get.status_code == 200
            cimd_csrf_m = re.search(r'name="csrf_token"\s+value="([^"]+)"', cimd_auth_get.text)
            assert cimd_csrf_m is not None

            cimd_auth_post = await client.post(
                "/authorize",
                data={
                    "decision": "approve",
                    "response_type": "code",
                    "scope": "budget:read budget:write",
                    "csrf_token": cimd_csrf_m.group(1),
                    "client_id": cimd_id,
                    "redirect_uri": cimd_redir,
                    "state": "cimd-state-123",
                    "code_challenge": cimd_challenge,
                    "code_challenge_method": "S256",
                    "resource": "http://127.0.0.1:8000/mcp",
                    "scopes": ["budget:read", "budget:write"],
                },
                headers=origin_hdr,
                follow_redirects=False,
            )
            assert cimd_auth_post.status_code == 303
            cimd_code = parse_qs(urlsplit(cimd_auth_post.headers["location"]).query)["code"][0]

            cimd_tok = await client.post(
                "/token",
                data={
                    "grant_type": "authorization_code",
                    "code": cimd_code,
                    "client_id": cimd_id,
                    "redirect_uri": cimd_redir,
                    "code_verifier": cimd_verifier,
                    "resource": "http://127.0.0.1:8000/mcp",
                },
            )
            assert cimd_tok.status_code == 200
            cimd_at = cimd_tok.json()["access_token"]
            assert cimd_at.startswith("bg_at_")
            cimd_mcp = await client.post(
                "/mcp",
                headers={"Authorization": f"Bearer {cimd_at}", "Accept": "application/json, text/event-stream"},
                json={"jsonrpc": "2.0", "id": 14, "method": "tools/list"},
            )
            assert cimd_mcp.status_code == 200

            # Add Home (real_estate) via API and Paid-Off Vehicle (vehicle) via MCP create_account -> included in Net Worth!
            home_res = await client.post(
                "/api/accounts",
                json={
                    "code": "HOME",
                    "name": "Primary Residence",
                    "institution_name": "Property & Vehicles",
                    "account_type": "real_estate",
                    "current_balance": 650000.00,
                },
                headers=origin_hdr,
            )
            assert home_res.status_code == 201
            assert home_res.json()["account"]["is_asset"] is True

            car_mcp = await client.post(
                "/mcp",
                headers={"Authorization": f"Bearer {cimd_at}", "Accept": "application/json, text/event-stream"},
                json={
                    "jsonrpc": "2.0",
                    "id": 15,
                    "method": "tools/call",
                    "params": {
                        "name": "create_account",
                        "arguments": {
                            "code": "CAR-PAID",
                            "name": "Paid-Off SUV",
                            "account_type": "vehicle",
                            "current_balance": 28000.0,
                        },
                    },
                },
            )
            assert car_mcp.status_code == 200
            car_data = json.loads(car_mcp.json()["result"]["content"][0]["text"])
            assert car_data["ok"] is True
            assert car_data["account"]["is_asset"] is True

            dash_prop = (await client.get("/api/dashboard")).json()
            assert dash_prop["net_worth"]["property_and_vehicles"] == 678000.0
            assert dash_prop["net_worth"]["total_assets"] >= 678000.0

            # Verify category drill-down filters (exclude_transfers + uncategorized) and transaction_count
            cats_res = (await client.get("/api/categories")).json()["items"]
            groc_cat = next(c for c in cats_res if "Grocer" in c["name"] or c["kind"] == "expense")
            drill_month = "2026-04"
            wf_id = next(a["id"] for a in accts_after_restore["accounts"] if a["code"] == "WF-J")

            for payload in (
                {
                    "account_id": wf_id,
                    "posted_date": "2026-04-05",
                    "amount": -85.50,
                    "merchant_name": "TRADER JOES",
                    "description": "Trader Joes Grocery",
                    "category_id": groc_cat["id"],
                    "is_transfer": False,
                },
                {
                    "account_id": wf_id,
                    "posted_date": "2026-04-06",
                    "amount": -200.00,
                    "merchant_name": "INTERNAL TRANSFER",
                    "description": "Transfer test",
                    "category_id": groc_cat["id"],
                    "is_transfer": True,
                },
                {
                    "account_id": wf_id,
                    "posted_date": "2026-04-07",
                    "amount": -42.25,
                    "merchant_name": "MYSTERY SHOP",
                    "description": "Uncategorized purchase",
                    "category_id": None,
                    "is_transfer": False,
                },
            ):
                r_tx = await client.post("/api/transactions", json=payload, headers=origin_hdr)
                assert r_tx.status_code == 201

            dash_drill = (await client.get("/api/dashboard/summary", params={"month": drill_month})).json()
            groc_prog = next(c for c in dash_drill["category_progress"] if c["category_id"] == groc_cat["id"])
            assert groc_prog["spent"] == 85.5
            assert groc_prog["transaction_count"] == 1
            uncat_prog = next(c for c in dash_drill["category_progress"] if c.get("is_uncategorized"))
            assert uncat_prog["spent"] == 42.25
            assert uncat_prog["transaction_count"] == 1

            cat_drill_txs = (
                await client.get(
                    "/api/transactions",
                    params={"month": drill_month, "category_id": groc_cat["id"], "exclude_transfers": "true"},
                )
            ).json()["items"]
            assert [t["merchant_name"] for t in cat_drill_txs] == ["TRADER JOES"]

            uncat_drill_txs = (
                await client.get(
                    "/api/transactions",
                    params={"month": drill_month, "uncategorized": "true", "exclude_transfers": "true"},
                )
            ).json()["items"]
            assert [t["merchant_name"] for t in uncat_drill_txs] == ["MYSTERY SHOP"]

            # --- V2 E2E verification ---
            # 1. This Month budget sheet auto-creation + EOM surplus + Create Next Month early
            m_res = await client.get("/api/budget/month", params={"month": "2026-04"})
            assert m_res.status_code == 200
            m_data = m_res.json()
            assert m_data["exists"] is True
            assert "projected_surplus" in m_data
            assert "checking_balance" in m_data

            next_m_res = await client.post(
                "/api/budget/month/create",
                json={"month": "2027-02"},
                headers=origin_hdr,
            )
            assert next_m_res.status_code in (200, 201)

            # 2. Main Budget + Named Alternate Budget + Promote to Main
            main_res = await client.get("/api/budget/main")
            assert main_res.status_code == 200
            assert "bills" in main_res.json()

            alt_create = await client.post(
                "/api/budget/alternates",
                json={"name": "Utah Move 2027", "source": "main", "description": "Relocation model"},
                headers=origin_hdr,
            )
            assert alt_create.status_code in (200, 201)
            alt_id = alt_create.json()["alternate"]["id"]
            alt_detail = (await client.get(f"/api/budget/alternates/{alt_id}")).json()
            assert alt_detail["alternate"]["name"] == "Utah Move 2027"
            assert "comparison" in alt_detail

            alt_item_res = await client.post(
                f"/api/budget/alternates/{alt_id}/items",
                json={
                    "name": "Utah Fiber Internet",
                    "item_kind": "bill",
                    "cadence": "monthly",
                    "cut_flexibility": "essential",
                    "expected_amount": 70.00,
                    "account_label": "WF-J",
                },
                headers=origin_hdr,
            )
            assert alt_item_res.status_code in (200, 201)

            promo_res = await client.post(
                f"/api/budget/alternates/{alt_id}/promote",
                headers=origin_hdr,
            )
            assert promo_res.status_code == 200
            assert promo_res.json()["ok"] is True

            # 3. Assets profile + Debts auto-amortize & manual reconciliation
            assets_res = await client.get("/api/wealth/assets")
            assert assets_res.status_code == 200
            prof_res = await client.put(
                f"/api/wealth/assets/{home_res.json()['account']['id']}/profile",
                json={"asset_class": "real_estate", "zip_code": "83616", "bedrooms": 4, "sqft": 2800},
                headers=origin_hdr,
            )
            assert prof_res.status_code == 200

            aid_acct = await client.post(
                "/api/accounts",
                json={
                    "code": "AIDV",
                    "name": "Aidvantage Loans",
                    "account_type": "loan",
                    "current_balance": 20000.0,
                    "interest_rate": 5.25,
                },
                headers=origin_hdr,
            )
            assert aid_acct.status_code == 201
            aid_id = aid_acct.json()["account"]["id"]
            dp_res = await client.put(
                f"/api/wealth/debts/{aid_id}/profile",
                json={
                    "apr": 5.25,
                    "scheduled_payment": 256.19,
                    "payment_match_pattern": "AIDVANTAGE",
                    "auto_amortize": True,
                    "tax_interest_category": "student_loan_1098e",
                },
                headers=origin_hdr,
            )
            assert dp_res.status_code == 200

            rec_res = await client.post(
                f"/api/wealth/debts/{aid_id}/reconcile",
                json={"new_balance": 19500.0, "notes": "Annual exact balance check"},
                headers=origin_hdr,
            )
            assert rec_res.status_code == 200
            assert float(rec_res.json()["reconciliation"]["new_balance"]) == 19500.0

            # 4. Retirement plan + versioned Goal Statement history
            ret_get = await client.get("/api/retirement")
            assert ret_get.status_code == 200
            ret_put = await client.put(
                "/api/retirement",
                json={
                    "target_retirement_date": "2044-06-01",
                    "inflation_rate": 0.028,
                    "goal_statement": "Retire in June 2044 with $8,500/mo in today's dollars and paid-off home.",
                },
                headers=origin_hdr,
            )
            assert ret_put.status_code == 200
            ret_after = (await client.get("/api/retirement")).json()
            assert len(ret_after["goal_history"]) >= 1
            assert "projected_nest_egg_real" in ret_after["summary"]

            # 5. Income paystub + Multi-State Taxes (2026 ID + 2027 ID/UT) + Apply Strategy
            stub_res = await client.post(
                "/api/income/paystubs",
                json={
                    "earner_name": "Earner 1",
                    "employer_name": "Acme Corp",
                    "pay_date": "2026-04-01",
                    "gross_pay": 6500.0,
                    "pretax_deductions": 900.0,
                    "trad_401k": 650.0,
                    "hsa_employee": 250.0,
                    "federal_tax_withheld": 820.0,
                    "state_tax_withheld": 280.0,
                    "state_code": "ID",
                    "social_security_tax": 403.0,
                    "medicare_tax": 94.25,
                    "net_pay": 4002.75,
                },
                headers=origin_hdr,
            )
            assert stub_res.status_code == 201

            inc_sum = (await client.get("/api/income/summary", params={"year": 2026})).json()
            assert inc_sum["ytd_summary"]["gross"] >= 6500.0

            tax_2026 = (await client.get("/api/taxes/estimate", params={"year": 2026})).json()
            assert tax_2026["estimate"]["states"][0]["state"] == "ID"

            adj_res = await client.post(
                "/api/taxes/adjustments",
                json={
                    "tax_year": 2026,
                    "title": "Add $3,000 to Idaho 529",
                    "adjustment_type": "state_529",
                    "amount": 3000.0,
                    "state_code": "ID",
                    "is_applied": True,
                },
                headers=origin_hdr,
            )
            assert adj_res.status_code == 201

            tax_2027 = (await client.get("/api/taxes/estimate", params={"year": 2027})).json()
            assert {s["state"] for s in tax_2027["estimate"]["states"]} == {"ID", "UT"}

            # 6. Settings: Preferences (Theme + Primary Checking), AI Key & Gmail slot (never returns secrets)
            pref_put = await client.put(
                "/api/settings/preferences",
                json={"default_theme": "daylight-clean", "primary_checking_account_ids": [wf_id]},
                headers=origin_hdr,
            )
            assert pref_put.status_code == 200
            assert pref_put.json()["preferences"]["default_theme"] == "daylight-clean"

            gm_put = await client.put(
                "/api/settings/gmail/1",
                json={
                    "email_address": "bills@example.com",
                    "display_label": "Primary Bills",
                    "auth_mode": "imap_app_password",
                    "secret": "test-app-password-16ch",
                    "gmail_label": "Budget",
                },
                headers=origin_hdr,
            )
            assert gm_put.status_code == 200
            gm_get = (await client.get("/api/settings/gmail")).json()
            assert "test-app-password-16ch" not in json.dumps(gm_get)

            # --- V2 Refinements (Migration 0014) E2E ---
            # A. Date & dollar range Ledger search + Non-cashflow mortgage transaction exclusion + Employer Reimbursement
            mort_acct = await client.post(
                "/api/accounts",
                json={
                    "code": "PMAC",
                    "name": "PennyMac Mortgage",
                    "account_type": "mortgage",
                    "current_balance": 410000.0,
                },
                headers=origin_hdr,
            )
            assert mort_acct.status_code == 201
            mort_id = mort_acct.json()["account"]["id"]

            escrow_tx = await client.post(
                "/api/transactions",
                json={
                    "account_id": mort_id,
                    "posted_date": "2026-04-10",
                    "amount": -350.00,
                    "merchant_name": "ESCROW DISBURSEMENT",
                    "description": "Escrow refund from mortgage account",
                    "is_transfer": False,
                },
                headers=origin_hdr,
            )
            assert escrow_tx.status_code == 201

            reimb_tx = await client.post(
                "/api/transactions",
                json={
                    "account_id": wf_id,
                    "posted_date": "2026-04-11",
                    "amount": -125.00,
                    "merchant_name": "WORK HOTEL",
                    "description": "Conference lodging",
                    "is_reimbursement": True,
                },
                headers=origin_hdr,
            )
            assert reimb_tx.status_code == 201

            tx_filtered = (
                await client.get(
                    "/api/transactions",
                    params={
                        "date_from": "2026-04-10",
                        "date_to": "2026-04-12",
                        "min_amount": "100",
                        "max_amount": "400",
                    },
                )
            ).json()
            by_merch = {t["merchant_name"]: t for t in tx_filtered["items"]}
            assert by_merch["ESCROW DISBURSEMENT"]["is_cashflow_account"] is False
            assert by_merch["WORK HOTEL"]["is_cashflow_account"] is True
            assert by_merch["WORK HOTEL"]["is_reimbursement"] is True

            # Dashboard spending for 2026-04 must still exclude mortgage escrow debit AND reimbursable expense
            dash_apr = (await client.get("/api/dashboard/summary", params={"month": "2026-04"})).json()
            assert dash_apr["cashflow"]["actual_spending"] == 127.75  # 85.50 Trader Joes + 42.25 Mystery Shop only!
            assert dash_apr["reimbursement_summary"]["outflow"] == 125.0

            # B. Multi-transaction linking to a single monthly budget line (weekly Venmo babysitter)
            v1 = (
                await client.post(
                    "/api/transactions",
                    json={
                        "account_id": wf_id,
                        "posted_date": "2026-04-03",
                        "amount": -250.00,
                        "merchant_name": "VENMO BABYSITTER",
                        "description": "Week 1 sitter",
                    },
                    headers=origin_hdr,
                )
            ).json()["transaction"]["id"]
            v2 = (
                await client.post(
                    "/api/transactions",
                    json={
                        "account_id": wf_id,
                        "posted_date": "2026-04-10",
                        "amount": -250.00,
                        "merchant_name": "VENMO BABYSITTER",
                        "description": "Week 2 sitter",
                    },
                    headers=origin_hdr,
                )
            ).json()["transaction"]["id"]

            apr_sheet = (await client.get("/api/budget/month", params={"month": "2026-04"})).json()
            first_bill_line = apr_sheet["recurring_bills"][0]["id"]
            multi_link = await client.post(
                f"/api/budget/month/lines/{first_bill_line}/transactions",
                json={
                    "transaction_ids": [v1, v2],
                    "replace_existing": True,
                    "update_bill_pattern": True,
                    "match_pattern": "VENMO BABYSITTER",
                    "group_all_matches": True,
                },
                headers=origin_hdr,
            )
            assert multi_link.status_code == 200
            assert float(multi_link.json()["line"]["actual_amount"]) == 500.0
            assert len(multi_link.json()["linked_transactions"]) == 2

            # C. Person @ Company quarterly bonus + % performance bonus + dynamic Annual Distributions
            q_src = await client.post(
                "/api/income/sources",
                json={
                    "earner_name": "Alex",
                    "employer_name": "TechCo",
                    "source_name": "Alex @ TechCo",
                    "pay_cadence": "semi_monthly",
                    "net_per_paycheck": 4100.0,
                    "gross_annual": 140000.0,
                    "bonus_cadence": "quarterly",
                    "bonus_mode": "fixed",
                    "bonus_fixed_amount": 2500.0,
                    "bonus_perf_multiplier": 1.0,
                    "bonus_est_tax_rate": 0.30,
                    "bonus_contrib_401k_pct": 6.0,
                },
                headers=origin_hdr,
            )
            assert q_src.status_code == 201
            assert q_src.json()["income_source"]["bonus_estimate"]["annual_gross_est"] == 10000.0

            inc_after = (await client.get("/api/income/summary", params={"year": 2026})).json()
            dist_labels = [d["label"] for d in inc_after["annual_distributions"]]
            assert any("Federal" in lbl for lbl in dist_labels)
            # Dependent Care FSA was $0 so it must be omitted from Annual Distributions!
            assert not any("Dependent Care FSA" in lbl for lbl in dist_labels)

            # D. Mortgage PITI Escrow Auto-Amortize + Statement Upload Reconciliation (migration 0015)
            mort_r = await client.post(
                "/api/accounts",
                json={
                    "code": "PM-MORT",
                    "name": "PennyMac Mortgage",
                    "account_type": "mortgage",
                    "current_balance": 360000.00,
                    "is_asset": False,
                    "interest_rate": 0.06,
                },
                headers=origin_hdr,
            )
            assert mort_r.status_code == 201
            mort_id = mort_r.json()["account"]["id"]

            dp_r = await client.put(
                f"/api/wealth/debts/{mort_id}/profile",
                json={
                    "apr": 0.06,
                    "scheduled_payment": 2700.00,
                    "escrow_monthly": 500.00,
                    "pmi_monthly": 0.00,
                    "escrow_balance": 2000.00,
                    "payment_match_pattern": "PENNYMAC",
                    "auto_amortize": True,
                    "tax_interest_category": "mortgage_1098",
                },
                headers=origin_hdr,
            )
            assert dp_r.status_code == 200
            assert float(dp_r.json()["profile"]["escrow_monthly"]) == 500.0

            # Post a $2,700 PennyMac ACH debit from Wells Fargo checking:
            # Escrow = $500, P&I = $2,200, Monthly Interest = $360k * 6%/12 = $1,800, Principal = $400 -> New Balance = $359,600!
            pm_tx = await client.post(
                "/api/transactions",
                json={
                    "account_id": wf_id,
                    "posted_date": "2026-05-01",
                    "amount": -2700.00,
                    "merchant_name": "PENNYMAC LOAN SERVICES",
                    "description": "Monthly mortgage ACH",
                },
                headers=origin_hdr,
            )
            assert pm_tx.status_code == 201

            amort_r = await client.post(f"/api/wealth/debts/{mort_id}/amortize", headers=origin_hdr)
            assert amort_r.status_code == 200
            assert amort_r.json()["payments_applied"] == 1
            ev = amort_r.json()["events"][0]
            assert float(ev["escrow_paid"]) == 500.0
            assert float(ev["interest_paid"]) == 1800.0
            assert float(ev["principal_paid"]) == 400.0
            assert float(ev["new_balance"]) == 359600.0



