"""Unit tests for auth-spec compliance, OAuth 2.1 rules, calculators, importers, SimpleFIN, and Gemini."""

from __future__ import annotations

import base64
import io
import json
from datetime import UTC, date, datetime, timedelta
from decimal import Decimal

import httpx
import jwt
import openpyxl
import pytest
from cryptography.hazmat.primitives.asymmetric import rsa

from budget.auth.crypto import decrypt_secret, encrypt_secret, hmac_hash, pkce_s256
from budget.auth.google_oidc import OidcVerificationError, verify_google_id_token
from budget.auth.oauth_config import (
    CLAUDE_CIMD,
    is_google_redirect,
    redirect_uri_problem,
    rotates_refresh,
)
from budget.auth.sessions import is_safe_next_path
from budget.config import Settings
from budget.services.calculators import (
    calculate_debt_payoff,
    calculate_gas_budget,
    calculate_mortgage_amortization,
    calculate_retirement_projection,
    compute_monthly_outgoing_summary,
)
from budget.services.crypto import (
    decrypt_secret as svc_decrypt_secret,
)
from budget.services.crypto import (
    encrypt_secret as svc_encrypt_secret,
)
from budget.services.importers import parse_csv_transactions, parse_family_budget_xlsx, parse_ofx_qfx
from budget.services.simplefin import claim_setup_token, fetch_accounts, infer_account_type


def test_fail_closed_production_settings() -> None:
    prod = Settings(
        app_public_origin="https://budget.example.com",
        app_session_key="secret-key",
        auth_dev_login=True,  # Must be ignored for non-localhost HTTPS origin!
    )
    assert prod.dev_login_enabled is False
    assert prod.session_cookie_name == "__Host-budget_session"
    with pytest.raises(RuntimeError, match="fail-closed"):
        prod.validate_startup()

    local = Settings(
        app_public_origin="http://127.0.0.1:8000",
        app_session_key="secret-key",
        auth_dev_login=True,
    )
    assert local.dev_login_enabled is True
    assert local.session_cookie_name == "budget_session"
    local.validate_startup()


def test_crypto_and_pkce_rfc7636() -> None:
    # RFC 7636 Appendix B test vector
    verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
    assert pkce_s256(verifier) == "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
    ct = encrypt_secret("super-key", "hello-secret")
    assert decrypt_secret("super-key", ct) == "hello-secret"
    assert hmac_hash("k1", "tok") != hmac_hash("k2", "tok")


def test_oauth_config_gemini_and_claude_rules() -> None:
    from budget.auth.oauth_config import resolve_cimd_client

    assert is_google_redirect("https://oauth-redirect.googleusercontent.com/r/my-gemini-app") is True
    assert is_google_redirect("https://oauth-redirect.googleusercontent.com/a/abc123") is True
    assert is_google_redirect("https://oauth-redirect.googleusercontent.com/x/bad") is False
    assert is_google_redirect("https://oauth-redirect.googleusercontent.com/r/bad?q=1") is False
    assert rotates_refresh(["https://oauth-redirect.googleusercontent.com/r/my-gemini-app"]) is False
    assert rotates_refresh([CLAUDE_CIMD.redirect_uris[0]]) is True
    assert redirect_uri_problem("http://evil.example/cb") is not None
    assert redirect_uri_problem("http://127.0.0.1:9999/cb") is None
    assert resolve_cimd_client(CLAUDE_CIMD.client_id) == CLAUDE_CIMD
    gem_cid = "https://accountlinking.google.com/clientidmetadata/user_bound_provider/user_bound_custom-mcp-abc123"
    gem = resolve_cimd_client(gem_cid)
    assert gem is not None
    assert gem.client_kind == "gemini"
    assert "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-abc123" in gem.redirect_uris
    assert "https://oauth-redirect.googleusercontent.com/a/user_bound_custom-mcp-abc123" in gem.redirect_uris
    assert rotates_refresh(gem.redirect_uris) is False
    assert resolve_cimd_client("https://evil.example/clientidmetadata/user_bound_provider/foo1234") is None
    assert resolve_cimd_client("https://accountlinking.google.com/clientidmetadata/user_bound_provider/a..b") is None
    assert resolve_cimd_client(gem_cid + "?x=1") is None
    assert is_safe_next_path("/bills?month=2026-12") is True
    assert is_safe_next_path("//evil.com") is False
    assert is_safe_next_path("https://evil.com") is False


@pytest.mark.asyncio
async def test_google_id_token_rs256_verification() -> None:
    priv = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    pub_jwk = json.loads(jwt.algorithms.RSAAlgorithm.to_jwk(priv.public_key()))
    pub_jwk["kid"] = "test-kid-1"
    pub_jwk["use"] = "sig"
    pub_jwk["alg"] = "RS256"

    async def fake_jwks(force_refresh: bool = False) -> dict:
        return {"keys": [pub_jwk]}

    now = datetime.now(UTC)
    payload = {
        "iss": "https://accounts.google.com",
        "aud": "client-123",
        "sub": "google-sub-999",
        "email": "User@Example.test",
        "email_verified": True,
        "name": "Household Admin",
        "nonce": "nonce-abc",
        "iat": int(now.timestamp()),
        "exp": int((now + timedelta(minutes=5)).timestamp()),
    }
    token = jwt.encode(payload, priv, algorithm="RS256", headers={"kid": "test-kid-1"})

    claims = await verify_google_id_token(token, "nonce-abc", "client-123", jwks_fetcher=fake_jwks)
    assert claims["sub"] == "google-sub-999"

    with pytest.raises(OidcVerificationError):
        await verify_google_id_token(token, "wrong-nonce", "client-123", jwks_fetcher=fake_jwks)


def test_financial_calculators() -> None:
    ret = calculate_retirement_projection(
        current_balance=Decimal("100000"),
        contrib_per_period=Decimal("1000"),
        periods_per_year=24,
        years=20,
        annual_return_rate=Decimal("0.08"),
    )
    assert ret["future_value"] > Decimal("1500000")
    assert ret["monthly_withdrawal"] == (ret["annual_withdrawal"] / Decimal("12")).quantize(Decimal("0.01"))

    mort = calculate_mortgage_amortization(
        principal=Decimal("500000"),
        annual_interest_rate=Decimal("0.065"),
        term_months=360,
        monthly_escrow=Decimal("650"),
        extra_monthly_principal=Decimal("300"),
    )
    assert mort["monthly_pi"] > Decimal("3100")
    assert mort["months_saved"] > 40
    assert mort["interest_saved"] > Decimal("80000")

    debt = calculate_debt_payoff(
        debts=[
            {"name": "Card A", "balance": Decimal("3000"), "apr": Decimal("0.22"), "min_payment": Decimal("90")},
            {"name": "SoFi Loan", "balance": Decimal("18000"), "apr": Decimal("0.065"), "min_payment": Decimal("270")},
        ],
        extra_monthly_budget=Decimal("400"),
        strategy="avalanche",
    )
    assert debt["months_to_debt_free"] > 0
    assert debt["total_interest_paid"] >= Decimal("0")

    assert calculate_gas_budget(Decimal("1000"), Decimal("20"), Decimal("4.00")) == Decimal("200.00")

    summary = compute_monthly_outgoing_summary(
        monthly_bills=[
            {"account_label": "WF-J", "expected_amount": Decimal("4000"), "is_paid": True, "actual_amount": Decimal("4000")},
            {"account_label": "WF-J", "expected_amount": Decimal("100"), "is_paid": False},
            {"account_label": "CHASE", "expected_amount": Decimal("500"), "is_paid": False},
        ],
        annual_bills=[{"account_label": "WF-J", "expected_amount": Decimal("1200")}],
    )
    assert summary["total_expected"] == Decimal("4600.00")
    assert summary["total_paid"] == Decimal("4000.00")
    assert summary["total_remaining"] == Decimal("600.00")
    assert summary["annual_monthly_prorated"] == Decimal("100.00")
    by_acct = {p["account_label"]: p for p in summary["per_account"]}
    assert by_acct["WF-J"]["remaining"] == Decimal("100.00")
    assert by_acct["CHASE"]["remaining"] == Decimal("500.00")


def test_ofx_csv_and_family_budget_xlsx_importers() -> None:
    ofx = """
    <OFX><BANKMSGSRSV1><STMTTRNRS><STMTRS><BANKTRANLIST>
    <STMTTRN><TRNTYPE>DEBIT<DTPOSTED>20261205120000<TRNAMT>-85.84<FITID>TX001<NAME>SPARKLIGHT INTERNET<MEMO>Monthly Fiber</STMTTRN>
    </BANKTRANLIST></STMTRS></STMTTRNRS></BANKMSGSRSV1></OFX>
    """
    ofx_rows = parse_ofx_qfx(ofx)
    assert len(ofx_rows) == 1
    assert ofx_rows[0]["external_id"] == "TX001"
    assert ofx_rows[0]["amount"] == Decimal("-85.84")

    capone_csv = "Transaction Date,Posted Date,Card No.,Description,Category,Debit,Credit\n2026-12-03,2026-12-04,1234,COSTCO WHSE #101,Groceries,247.82,\n2026-12-05,2026-12-05,1234,PAYMENT THANK YOU,Payment,,500.00\n"
    csv_rows = parse_csv_transactions(capone_csv)
    assert len(csv_rows) == 2
    assert csv_rows[0]["amount"] == Decimal("-247.82")
    assert csv_rows[1]["amount"] == Decimal("500.00")

    # Build synthetic Family Budget workbook matching the user's sheet layout
    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "BUDGET 2026"
    ws.append(["Order", "Paid", "Due", "Acct", "Bill", "$$", "NOTES"])
    ws.append([1, 1, 1, "WF-J", "House Mortgage (PennyMac)", 3200.00, "Fixed"])
    ws.append([2, None, 11, "WF-J", "House Internet (Sparklight)", 85.84, ""])
    ws.append([3, None, 1, "WF-CC", "USMobile", 25.00, ""])
    ws.append([])
    ws.append([None, "Paid", "Date", "Acct", "Bill", "$$", "Notes"])
    ws.append([None, None, date(2026, 7, 1), "WF-J", "Geico Insurance", 1800.00, "Auto"])
    ws.append([None, None, None, None, "Yearly Total", 1800.00, None])
    buf = io.BytesIO()
    wb.save(buf)

    parsed = parse_family_budget_xlsx(buf.getvalue())
    assert parsed["sheet_used"] == "BUDGET 2026"
    assert len(parsed["monthly_bills"]) == 3
    assert len(parsed["annual_bills"]) == 1
    assert parsed["annual_bills"][0]["name"] == "Geico Insurance"


@pytest.mark.asyncio
async def test_simplefin_and_gemini_mocked_clients() -> None:
    assert infer_account_type("Sapphire Reserve", "Chase", Decimal("-1200"), []) == ("credit_card", False)
    assert infer_account_type("Mortgage Loan", "PennyMac", Decimal("-450000"), []) == ("mortgage", False)
    assert infer_account_type("Brokerage 401k", "Fidelity", Decimal("150000"), [{"symbol": "FXAIX"}]) == ("retirement", True)

    claim_url = "https://beta-bridge.simplefin.org/simplefin/claim/demo"
    setup_tok = base64.b64encode(claim_url.encode()).decode()

    def sf_handler(request: httpx.Request) -> httpx.Response:
        if request.method == "POST" and str(request.url) == claim_url:
            return httpx.Response(200, text="https://<username>:<password>@bridge.example.invalid/simplefin")
        if request.method == "GET" and request.url.path.endswith("/accounts"):
            return httpx.Response(
                200,
                json={
                    "errors": [],
                    "accounts": [
                        {
                            "id": "acct-wf-1",
                            "name": "Wells Fargo Checking",
                            "currency": "USD",
                            "balance": "5420.50",
                            "available-balance": "5420.50",
                            "org": {"domain": "wellsfargo.com", "name": "Wells Fargo", "id": "wf"},
                            "transactions": [
                                {"id": "t1", "posted": 1765000000, "amount": "-85.84", "description": "SPARKLIGHT"}
                            ],
                            "holdings": [],
                        }
                    ],
                },
            )
        return httpx.Response(404)

    async with httpx.AsyncClient(transport=httpx.MockTransport(sf_handler)) as client:
        access_url = await claim_setup_token(setup_tok, http_client=client)
        assert access_url.startswith("https://user:pass@")
        data = await fetch_accounts(access_url, http_client=client)
        assert len(data["accounts"]) == 1
        assert len(data["transactions"]) == 1

    # Verify Fernet secret roundtrip in budget.services.crypto
    enc = svc_encrypt_secret("https://<username>:<password>@bridge.example.invalid/simplefin", "unit-test-secret-key")
    assert enc != "https://<username>:<password>@bridge.example.invalid/simplefin"
    assert svc_decrypt_secret(enc, "unit-test-secret-key") == "https://<username>:<password>@bridge.example.invalid/simplefin"
    assert svc_decrypt_secret(enc, "wrong-key") == ""


def test_mortgage_pmi_and_ltv_dropoff() -> None:
    # 90% LTV ($450k loan on $500k home) with 0.60% annual PMI -> $225/mo, drops at 78% LTV ($390k)
    res = calculate_mortgage_amortization(
        principal=Decimal("450000"),
        home_price=Decimal("500000"),
        annual_interest_rate=Decimal("0.065"),
        term_months=360,
        monthly_escrow=Decimal("550"),
        pmi_rate_annual=Decimal("0.006"),
    )
    assert res["ltv_pct"] == Decimal("90.00")
    assert res["monthly_pmi"] == Decimal("225.00")
    assert res["total_monthly_piti"] == res["monthly_pi"] + Decimal("550.00") + Decimal("225.00")
    assert res["pmi_drop_month"] is not None and res["pmi_drop_month"] > 12
    assert res["total_pmi_paid"] > Decimal("0")

    # 80% LTV ($400k loan on $500k home) -> no PMI
    no_pmi = calculate_mortgage_amortization(
        principal=Decimal("400000"),
        home_price=Decimal("500000"),
        annual_interest_rate=Decimal("0.065"),
        term_months=360,
        pmi_rate_annual=Decimal("0.006"),
    )
    assert no_pmi["ltv_pct"] == Decimal("80.00")
    assert no_pmi["monthly_pmi"] == Decimal("0.00")
    assert no_pmi["total_pmi_paid"] == Decimal("0.00")


@pytest.mark.asyncio
async def test_mcp_server_exposes_guide_write_tools_and_ui_apps() -> None:
    """MCP server exposes self-documenting guide, full read/write tools, prompts, and ui:// MCP Apps."""
    from budget.mcp.server import build_server
    from budget.mcp.ui_apps import (
        GUIDE_RESOURCE_URI,
        MCP_APP_MIME_TYPE,
        UI_BILLS_URI,
        UI_DASHBOARD_URI,
        UI_DEBT_PLANNER_URI,
    )

    server = build_server("https://budget.example.com")
    assert server.name == "Budget"
    assert server.title == "Budget"
    icon_srcs = [icon.src for icon in (server.icons or [])]
    assert "https://budget.example.com/icons/icon-512.png" in icon_srcs
    assert "https://budget.example.com/icons/icon.svg" in icon_srcs
    tools = await server.list_tools()
    tool_map = {t.name: t for t in tools}

    expected_tools = {
        "get_app_guide",
        "get_financial_overview",
        "get_monthly_obligations",
        "simulate_debt_payoff",
        "simulate_mortgage",
        "list_accounts",
        "create_account",
        "update_account",
        "upsert_recurring_bill",
        "mark_bill_paid",
        "update_transaction",
        "create_categorization_rule",
        "update_category_budget",
        "ingest_receipt",
        "ingest_bill_statement",
    }
    assert expected_tools.issubset(tool_map.keys())
    assert (tool_map["get_financial_overview"].meta or {}).get("ui", {}).get("resourceUri") == UI_DASHBOARD_URI
    assert (tool_map["get_monthly_obligations"].meta or {}).get("ui", {}).get("resourceUri") == UI_BILLS_URI
    assert (tool_map["simulate_debt_payoff"].meta or {}).get("ui", {}).get("resourceUri") == UI_DEBT_PLANNER_URI

    resources = await server.list_resources()
    res_map = {str(r.uri): r for r in resources}
    assert GUIDE_RESOURCE_URI in res_map
    assert UI_DASHBOARD_URI in res_map and res_map[UI_DASHBOARD_URI].mime_type == MCP_APP_MIME_TYPE
    assert UI_BILLS_URI in res_map and res_map[UI_BILLS_URI].mime_type == MCP_APP_MIME_TYPE
    assert UI_DEBT_PLANNER_URI in res_map and res_map[UI_DEBT_PLANNER_URI].mime_type == MCP_APP_MIME_TYPE

    bills_contents = list(await server.read_resource(UI_BILLS_URI))
    assert bills_contents and "mark_bill_paid" in str(bills_contents[0].content)
    assert "ui/initialize" in str(bills_contents[0].content)

    prompts = await server.list_prompts()
    assert {"monthly_checkup", "debt_payoff_strategy", "receipt_savings_audit"}.issubset({p.name for p in prompts})


@pytest.mark.asyncio
async def test_simplefin_sync_skips_hidden_accounts() -> None:
    """Hidden (is_active=False) accounts must be skipped during SimpleFIN sync (balances, holdings, txs)."""
    from budget.services.simplefin import sync_simplefin_to_db

    updated_account_ids: list[int] = []
    snapshot_account_ids: list[int] = []
    holding_account_ids: list[int] = []
    tx_account_ids: list[int] = []

    class FakeCursor:
        def __init__(self) -> None:
            self._next: dict[str, object] | None = None

        async def __aenter__(self) -> FakeCursor:
            return self

        async def __aexit__(self, *_args: object) -> None:
            return None

        async def execute(self, sql: str, params: tuple[object, ...] | list[object] = ()) -> None:
            norm = " ".join(sql.split()).upper()
            if norm.startswith("INSERT INTO OPS.SYNC_RUNS"):
                self._next = {"id": 99}
            elif "FROM FIN.INSTITUTIONS WHERE EXTERNAL_ORG_ID" in norm:
                self._next = {"id": 10}
            elif "FROM FIN.ACCOUNTS" in norm and "EXTERNAL_ID = %S" in norm:
                ext_id = params[0]
                if ext_id == "fid-old-401k":
                    self._next = {"id": 6, "is_active": False, "auto_amortize": False}
                elif ext_id == "fid-active-ira":
                    self._next = {"id": 7, "is_active": True, "auto_amortize": False}
                else:
                    self._next = None
            elif norm.startswith("UPDATE FIN.ACCOUNTS"):
                updated_account_ids.append(int(params[-1]))
                self._next = None
            elif norm.startswith("INSERT INTO FIN.ACCOUNT_BALANCE_SNAPSHOTS"):
                snapshot_account_ids.append(int(params[0]))
                self._next = None
            elif norm.startswith("INSERT INTO FIN.HOLDINGS"):
                holding_account_ids.append(int(params[0]))
                self._next = None
            elif norm.startswith("INSERT INTO FIN.TRANSACTIONS"):
                tx_account_ids.append(int(params[0]))
                self._next = {"was_inserted": True}
            else:
                self._next = None

        async def fetchone(self) -> dict[str, object] | None:
            return self._next

    class FakeConn:
        def __init__(self) -> None:
            self.committed = 0

        def cursor(self) -> FakeCursor:
            return FakeCursor()

        async def commit(self) -> None:
            self.committed += 1

        async def rollback(self) -> None:
            return None

    simplefin_payload = {
        "errors": [],
        "accounts": [
            {
                "id": "fid-old-401k",
                "name": "Old Employer 401(k)",
                "currency": "USD",
                "balance": "12345.67",
                "available-balance": "12345.67",
                "balance-date": 1766102400,
                "org": {"domain": "fidelity.com", "name": "Fidelity", "id": "fidelity-org"},
                "holdings": [
                    {
                        "id": "h-old",
                        "symbol": "FXAIX",
                        "description": "Fidelity 500 Index",
                        "shares": "50",
                        "cost_basis": "10000",
                        "market_value": "12345.67",
                    }
                ],
                "transactions": [
                    {
                        "id": "tx-old-1",
                        "posted": 1766102400,
                        "amount": "-25.00",
                        "description": "Quarterly Recordkeeping Fee",
                    }
                ],
            },
            {
                "id": "fid-active-ira",
                "name": "Fidelity Roth IRA",
                "currency": "USD",
                "balance": "54321.00",
                "available-balance": "54321.00",
                "balance-date": 1766102400,
                "org": {"domain": "fidelity.com", "name": "Fidelity", "id": "fidelity-org"},
                "holdings": [
                    {
                        "id": "h-act",
                        "symbol": "FSKAX",
                        "description": "Fidelity Total Market",
                        "shares": "100",
                        "cost_basis": "40000",
                        "market_value": "54321.00",
                    }
                ],
                "transactions": [
                    {
                        "id": "tx-act-1",
                        "posted": 1766102400,
                        "amount": "500.00",
                        "description": "Monthly IRA Contribution",
                    }
                ],
            },
        ],
    }

    def handler(_request: httpx.Request) -> httpx.Response:
        return httpx.Response(200, json=simplefin_payload)

    conn = FakeConn()
    async with httpx.AsyncClient(transport=httpx.MockTransport(handler)) as client:
        summary = await sync_simplefin_to_db(
            conn,
            "https://<username>:<password>@bridge.example.invalid/simplefin",
            http_client=client,
        )

    assert summary["accounts_synced"] == 1
    assert summary["accounts_hidden_skipped"] == 1
    assert summary["holdings_synced"] == 1
    assert summary["transactions_added"] == 1
    assert updated_account_ids == [7]
    assert snapshot_account_ids == [7]
    assert holding_account_ids == [7]
    assert tx_account_ids == [7]


def test_paystub_ytd_rollup_from_single_stub_and_lines() -> None:
    """Uploading a single mid/late-year paystub must roll up full YTD totals from ytd_* and paystub_lines."""
    from datetime import date
    from decimal import Decimal

    from budget.api.income_taxes import _compute_income_ytd_and_projection

    stub = {
        "id": 1,
        "income_source_id": 10,
        "earner_name": "Alex",
        "employer_name": "Acme",
        "pay_date": date(2026, 12, 18),
        "gross_pay": Decimal("5000.00"),
        "pretax_deductions": Decimal("900.00"),
        "federal_tax_withheld": Decimal("600.00"),
        "state_tax_withheld": Decimal("250.00"),
        "local_tax_withheld": Decimal("0.00"),
        "state_code": "ID",
        "social_security_tax": Decimal("300.00"),
        "medicare_tax": Decimal("72.50"),
        "posttax_deductions": Decimal("50.00"),
        "net_pay": Decimal("2827.50"),
        "trad_401k": Decimal("500.00"),
        "roth_401k": Decimal("0.00"),
        "employer_401k_match": Decimal("200.00"),
        "hsa_employee": Decimal("200.00"),
        "hsa_employer": Decimal("50.00"),
        "fsa_dependent_care": Decimal("0.00"),
        "health_insurance": Decimal("200.00"),
        "bonus_pay": Decimal("0.00"),
        "ytd_gross": Decimal("135000.00"),
        "ytd_federal_tax": Decimal("16500.00"),
        "ytd_state_tax": Decimal("6500.00"),
        "lines": [
            {"section": "earning", "label": "Salary", "current_amount": 5000, "ytd_amount": 120000},
            {"section": "earning", "label": "MBO Bonus", "current_amount": 0, "ytd_amount": 12000},
            {"section": "earning", "label": "HSA Employer", "current_amount": 50, "ytd_amount": 1200},
            {"section": "posttax", "label": "HSA Employer", "current_amount": 50, "ytd_amount": 1200},
            {"section": "posttax", "label": "PET", "current_amount": 50, "ytd_amount": 1200},
            {"section": "pretax", "label": "401K Percentage", "current_amount": 500, "ytd_amount": 18000},
            {"section": "pretax", "label": "HSA", "current_amount": 200, "ytd_amount": 4800},
            {"section": "pretax", "label": "Medical", "current_amount": 150, "ytd_amount": 3600},
            {"section": "pretax", "label": "Dental", "current_amount": 50, "ytd_amount": 1200},
            {"section": "tax", "label": "Federal Income Tax", "current_amount": 600, "ytd_amount": 16500},
            {"section": "tax", "label": "ID State Income Tax", "current_amount": 250, "ytd_amount": 6500},
            {"section": "tax", "label": "Social Security Employee Tax", "current_amount": 300, "ytd_amount": 10918.20},
            {"section": "tax", "label": "Employee Medicare", "current_amount": 72.50, "ytd_amount": 1957.50},
        ],
    }

    ytd, _proj, _limits = _compute_income_ytd_and_projection(2026, [], [stub])
    assert ytd["gross"] == Decimal("135000.00")
    assert ytd["federal_tax"] == Decimal("16500.00")
    assert ytd["state_tax"] == Decimal("6500.00")
    assert ytd["state_tax_by_state"]["ID"] == Decimal("6500.00")
    assert ytd["social_security"] == Decimal("10918.20")
    assert ytd["medicare"] == Decimal("1957.50")
    assert ytd["trad_401k"] == Decimal("18000.00")
    assert ytd["hsa_employee"] == Decimal("4800.00")
    assert ytd["hsa_employer"] == Decimal("1200.00")
    assert ytd["health_insurance"] == Decimal("4800.00")
    assert ytd["bonus_pay"] == Decimal("12000.00")
    # Posttax wash line "HSA Employer" must NOT be double-counted; only PET ($1,200) counts
    assert ytd["posttax"] == Decimal("1200.00")



