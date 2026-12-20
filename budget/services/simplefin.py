"""SimpleFIN Bridge v1/v2 async client and PostgreSQL sync service (SimpleFIN & Lunch Flow compatible)."""

from __future__ import annotations

import base64
import binascii
import hashlib
import json
import re
from datetime import UTC, date, datetime, timedelta
from decimal import Decimal
from typing import Any
from urllib.parse import unquote, urlsplit, urlunsplit

import httpx
import psycopg

from budget.services.calculators import q2, to_decimal


class SimpleFINError(RuntimeError):
    """Raised when a SimpleFIN setup token claim or account fetch fails."""


def _validate_https_url(url: str, *, label: str) -> Any:
    parts = urlsplit(url.strip())
    if parts.scheme != "https" or not parts.hostname:
        raise SimpleFINError(f"Invalid {label}: must be a valid https:// URL.")
    return parts


def _decode_setup_token(setup_token: str) -> str:
    cleaned = "".join(setup_token.strip().split())
    if not cleaned:
        raise SimpleFINError("Setup token is empty.")
    padding = "=" * (-len(cleaned) % 4)
    try:
        decoded = base64.b64decode(cleaned + padding, validate=False).decode("utf-8").strip()
    except (binascii.Error, UnicodeDecodeError, ValueError) as exc:
        raise SimpleFINError("Setup token is not valid Base64 UTF-8.") from exc
    _validate_https_url(decoded, label="SimpleFIN claim URL")
    return decoded


async def claim_setup_token(
    setup_token: str,
    http_client: httpx.AsyncClient | None = None,
) -> str:
    """Exchange a Base64 SimpleFIN setup token for a private HTTPS access URL."""
    claim_url = _decode_setup_token(setup_token)
    owns_client = http_client is None
    client = http_client or httpx.AsyncClient(timeout=30.0, follow_redirects=False)
    try:
        resp = await client.post(claim_url, content=b"")
    except httpx.HTTPError as exc:
        raise SimpleFINError(f"Failed to contact SimpleFIN claim URL: {exc}") from exc
    finally:
        if owns_client:
            await client.aclose()

    if resp.status_code == 403:
        raise SimpleFINError("SimpleFIN setup token was rejected (403): already claimed or expired.")
    if resp.status_code >= 400:
        raise SimpleFINError(f"SimpleFIN claim failed with HTTP {resp.status_code}.")

    access_url = resp.text.strip()
    _validate_https_url(access_url, label="SimpleFIN access URL")
    return access_url


def infer_account_type(
    name: str,
    org_name: str,
    balance: Decimal,
    holdings: list[dict[str, Any]],
) -> tuple[str, bool]:
    """Classify an account into ``(account_type, is_asset)`` for ``fin.accounts``."""
    name_l = (name or "").strip().lower()
    org_l = (org_name or "").strip().lower()
    combined = f"{org_l} {name_l}".strip()

    # 1. Explicit credit card signals (check before bank/brokerage names like Fidelity Visa or Chase)
    credit_card_tokens = (
        "credit card",
        "credit crd",
        "visa",
        "mastercard",
        "amex",
        "american express",
        "discover",
        "sapphire",
        "freedom",
        "slate",
        "venture",
        "quicksilver",
        "savor",
        "active cash",
        "autograph",
        "double cash",
        "reflect card",
        "wf-cc",
        "wf cc",
        "prime card",
        "rewards card",
    )
    if any(tok in combined for tok in credit_card_tokens) or re.search(r"(^|[\s\-_])cc($|[\s\-_])", name_l):
        return ("credit_card", False)

    # 2. Mortgage signals (PennyMac, home loans)
    mortgage_tokens = (
        "mortgage",
        "pennymac",
        "home loan",
        "rocket mortgage",
        "mr. cooper",
        "freedom mortgage",
        "fha loan",
        "va loan",
    )
    if any(tok in combined for tok in mortgage_tokens):
        return ("mortgage", False)

    # 3. Retirement accounts (401k, IRA, Roth, pension)
    retirement_tokens = (
        "401k",
        "401(k)",
        "403b",
        "403(b)",
        "457",
        "ira",
        "roth",
        "pension",
        "tsp",
        "retirement",
        "retire",
    )
    if any(tok in combined for tok in retirement_tokens):
        return ("retirement", True)

    # 4. Loans (SoFi student/personal, Aidvantage, auto loans, HELOC)
    loan_tokens = (
        "student loan",
        "auto loan",
        "car loan",
        "personal loan",
        "aidvantage",
        "mohela",
        "nelnet",
        "navient",
        "heloc",
        "line of credit",
        "installment",
        "loan",
    )
    if any(tok in combined for tok in loan_tokens):
        return ("loan", False)

    # 5. Checking & savings (check before brokerage fallback so SoFi/Schwab/Fidelity CMA work)
    savings_tokens = (
        "savings",
        "saving",
        "way2save",
        "money market",
        "high yield",
        "hysa",
        "vault",
        "360 performance",
        "certificate of deposit",
        "hsa",
    )
    if any(tok in combined for tok in savings_tokens) or re.search(r"(^|[\s\-_])cd($|[\s\-_])", name_l):
        return ("savings", True)

    checking_tokens = (
        "checking",
        "everyday",
        "clear access",
        "cash management",
        "360 checking",
        "total checking",
        "spend account",
        "wf-j",
        "wf-e",
        "wf-s",
    )
    if any(tok in combined for tok in checking_tokens):
        return ("checking", True)

    # 6. Investment / brokerage / 529 (or any account with holdings)
    investment_tokens = (
        "529",
        "brokerage",
        "investment",
        "invest",
        "individual",
        "tod",
        "taxable",
        "espp",
        "rsu",
        "fidelity",
        "vanguard",
        "schwab",
        "etrade",
        "e*trade",
        "robinhood",
        "wealthfront",
        "betterment",
    )
    if holdings or any(tok in combined for tok in investment_tokens):
        return ("investment", True)

    # 7. Institution defaults when account name is generic
    if "sofi" in org_l:
        return ("loan", False) if balance < Decimal("0") else ("checking", True)
    if "capital one" in org_l or "chase" in org_l:
        return ("credit_card", False) if balance < Decimal("0") else ("checking", True)
    if "wells fargo" in org_l or name_l.startswith("wf"):
        return ("credit_card", False) if balance < Decimal("0") else ("checking", True)

    if "cash" in name_l or "wallet" in name_l:
        return ("cash", True)
    if balance < Decimal("0"):
        return ("credit_card", False)
    return ("other", True)


def _epoch_to_date(raw: Any, fallback: date | None = None) -> date | None:
    if raw is None or raw == "" or raw == 0:
        return fallback
    try:
        ts = int(raw)
        if ts <= 0:
            return fallback
        return datetime.fromtimestamp(ts, tz=UTC).date()
    except (TypeError, ValueError, OSError, OverflowError):
        return fallback


def _extract_merchant(tx: dict[str, Any]) -> tuple[str, str]:
    payee = str(tx.get("payee") or "").strip()
    description = str(tx.get("description") or "").strip()
    memo = str(tx.get("memo") or "").strip()
    merchant = payee or description or memo
    full_desc = description or memo or payee
    if memo and memo.lower() not in full_desc.lower():
        full_desc = f"{full_desc} — {memo}" if full_desc else memo
    return merchant[:255], full_desc[:500]


async def fetch_accounts(
    access_url: str,
    start_date: date | None = None,
    end_date: date | None = None,
    pending: bool = True,
    http_client: httpx.AsyncClient | None = None,
) -> dict[str, Any]:
    """Fetch and normalize institutions, accounts, transactions, and holdings from SimpleFIN."""
    parts = _validate_https_url(access_url, label="SimpleFIN access URL")
    username = unquote(parts.username or "")
    password = unquote(parts.password or "")

    host_port = parts.hostname or ""
    if parts.port:
        host_port = f"{host_port}:{parts.port}"
    base_path = parts.path.rstrip("/")
    accounts_url = urlunsplit((parts.scheme, host_port, f"{base_path}/accounts", "", ""))

    params: dict[str, str] = {}
    if start_date is not None:
        start_dt = datetime(start_date.year, start_date.month, start_date.day, tzinfo=UTC)
        params["start-date"] = str(int(start_dt.timestamp()))
    if end_date is not None:
        end_dt = datetime(end_date.year, end_date.month, end_date.day, 23, 59, 59, tzinfo=UTC)
        params["end-date"] = str(int(end_dt.timestamp()))
    if pending:
        params["pending"] = "1"

    auth = httpx.BasicAuth(username, password) if (username or password) else None
    owns_client = http_client is None
    client = http_client or httpx.AsyncClient(timeout=60.0)
    try:
        resp = await client.get(accounts_url, params=params, auth=auth)
    except httpx.HTTPError as exc:
        raise SimpleFINError(f"SimpleFIN network request failed: {exc}") from exc
    finally:
        if owns_client:
            await client.aclose()

    if resp.status_code == 403:
        raise SimpleFINError("SimpleFIN access denied (403): credentials revoked or invalid.")
    if resp.status_code == 402:
        raise SimpleFINError("SimpleFIN payment required (402).")
    if resp.status_code >= 400:
        raise SimpleFINError(f"SimpleFIN /accounts returned HTTP {resp.status_code}.")

    try:
        payload = resp.json()
    except ValueError as exc:
        raise SimpleFINError("SimpleFIN returned invalid JSON.") from exc

    if not isinstance(payload, dict):
        raise SimpleFINError("SimpleFIN response payload was not a JSON object.")

    errors = [str(e) for e in (payload.get("errors") or [])]
    institutions_map: dict[str, dict[str, Any]] = {}
    accounts_out: list[dict[str, Any]] = []
    transactions_out: list[dict[str, Any]] = []
    holdings_out: list[dict[str, Any]] = []
    today = date.today()

    for raw_acct in payload.get("accounts") or []:
        if not isinstance(raw_acct, dict):
            continue
        org = raw_acct.get("org") or {}
        org_domain = str(org.get("domain") or "").strip()
        org_name = str(org.get("name") or org_domain or "Unknown Institution").strip()
        org_ext_id = str(org.get("id") or org.get("sfin-url") or org_domain or org_name).strip()

        if org_ext_id not in institutions_map:
            institutions_map[org_ext_id] = {
                "external_org_id": org_ext_id,
                "name": org_name,
                "domain": org_domain,
            }

        acct_ext_id = str(raw_acct.get("id") or "").strip()
        if not acct_ext_id:
            continue
        acct_name = str(raw_acct.get("name") or "Account").strip()
        currency = str(raw_acct.get("currency") or "USD").strip().upper()[:3] or "USD"
        balance = q2(to_decimal(raw_acct.get("balance")))
        avail_raw = raw_acct.get("available-balance")
        available_balance = (
            q2(to_decimal(avail_raw)) if avail_raw is not None and str(avail_raw) != "" else None
        )
        balance_date = _epoch_to_date(raw_acct.get("balance-date"), fallback=today) or today

        raw_holdings = raw_acct.get("holdings") or []
        acct_holdings: list[dict[str, Any]] = []
        for raw_h in raw_holdings:
            if not isinstance(raw_h, dict):
                continue
            symbol = str(raw_h.get("symbol") or raw_h.get("id") or "UNKNOWN").strip().upper()
            cost_raw = raw_h.get("cost_basis")
            h_item = {
                "account_external_id": acct_ext_id,
                "external_id": str(raw_h.get("id") or "").strip() or None,
                "symbol": symbol,
                "description": str(raw_h.get("description") or "").strip(),
                "shares": to_decimal(raw_h.get("shares")),
                "cost_basis": q2(to_decimal(cost_raw)) if cost_raw not in (None, "") else None,
                "market_value": q2(to_decimal(raw_h.get("market_value"))),
                "as_of_date": _epoch_to_date(raw_h.get("created"), fallback=balance_date) or balance_date,
            }
            acct_holdings.append(h_item)
            holdings_out.append(h_item)

        account_type, is_asset = infer_account_type(acct_name, org_name, balance, acct_holdings)
        accounts_out.append(
            {
                "external_id": acct_ext_id,
                "institution_external_id": org_ext_id,
                "institution_name": org_name,
                "name": acct_name,
                "currency": currency,
                "balance": balance,
                "available_balance": available_balance,
                "balance_date": balance_date,
                "account_type": account_type,
                "is_asset": is_asset,
                "extra": raw_acct.get("extra") if isinstance(raw_acct.get("extra"), dict) else {},
            }
        )

        for raw_tx in raw_acct.get("transactions") or []:
            if not isinstance(raw_tx, dict):
                continue
            tx_ext_id = str(raw_tx.get("id") or "").strip()
            amount = q2(to_decimal(raw_tx.get("amount")))
            is_pending = bool(raw_tx.get("pending", False))
            transacted_date = _epoch_to_date(raw_tx.get("transacted_at"))
            posted_date = _epoch_to_date(raw_tx.get("posted"), fallback=transacted_date or today) or today
            merchant_name, description = _extract_merchant(raw_tx)
            if not tx_ext_id:
                digest = hashlib.sha256(
                    f"{acct_ext_id}|{posted_date.isoformat()}|{amount:.2f}|{description}".encode()
                ).hexdigest()[:24]
                tx_ext_id = f"sf:{digest}"

            transactions_out.append(
                {
                    "account_external_id": acct_ext_id,
                    "external_id": tx_ext_id,
                    "posted_date": posted_date,
                    "transacted_date": transacted_date,
                    "amount": amount,
                    "merchant_name": merchant_name,
                    "description": description,
                    "is_pending": is_pending,
                    "raw_payload": raw_tx,
                }
            )

    return {
        "institutions": list(institutions_map.values()),
        "accounts": accounts_out,
        "transactions": transactions_out,
        "holdings": holdings_out,
        "errors": errors,
    }


def _make_account_code(org_name: str, account_name: str, external_id: str) -> str:
    org_slug = re.sub(r"[^A-Za-z0-9]+", "", org_name)[:6].upper() or "SF"
    acct_slug = re.sub(r"[^A-Za-z0-9]+", "", account_name)[:8].upper() or "ACCT"
    suffix = hashlib.sha256(external_id.encode("utf-8")).hexdigest()[:4].upper()
    return f"{org_slug}-{acct_slug}-{suffix}"


async def sync_simplefin_to_db(
    conn: Any,
    access_url: str,
    lookback_days: int = 60,
    http_client: httpx.AsyncClient | None = None,
) -> dict[str, Any]:
    """Run an idempotent SimpleFIN sync into PostgreSQL and record an ``ops.sync_runs`` row."""
    async with conn.cursor() as cur:
        await cur.execute(
            """
            INSERT INTO ops.sync_runs (provider, status)
            VALUES ('simplefin', 'running')
            RETURNING id
            """
        )
        run_row = await cur.fetchone()
        sync_run_id = int(run_row["id"])
    await conn.commit()

    today = date.today()
    start_date = today - timedelta(days=max(1, int(lookback_days)))

    try:
        data = await fetch_accounts(
            access_url=access_url,
            start_date=start_date,
            end_date=today,
            pending=True,
            http_client=http_client,
        )

        inst_id_by_ext: dict[str, int] = {}
        acct_id_by_ext: dict[str, int] = {}
        tx_added = 0
        tx_updated = 0
        holdings_synced = 0

        async with conn.cursor() as cur:
            for inst in data["institutions"]:
                await cur.execute(
                    """
                    SELECT id FROM fin.institutions
                    WHERE external_org_id = %s OR LOWER(name) = LOWER(%s)
                    LIMIT 1
                    """,
                    (inst["external_org_id"], inst["name"]),
                )
                existing_inst = await cur.fetchone()
                if existing_inst:
                    inst_id = int(existing_inst["id"])
                    await cur.execute(
                        """
                        UPDATE fin.institutions
                        SET domain = COALESCE(NULLIF(%s, ''), domain),
                            provider = 'simplefin',
                            external_org_id = COALESCE(external_org_id, %s),
                            updated_at = NOW()
                        WHERE id = %s
                        """,
                        (inst["domain"], inst["external_org_id"], inst_id),
                    )
                else:
                    await cur.execute(
                        """
                        INSERT INTO fin.institutions (name, domain, provider, external_org_id)
                        VALUES (%s, %s, 'simplefin', %s)
                        RETURNING id
                        """,
                        (inst["name"], inst["domain"], inst["external_org_id"]),
                    )
                    inst_id = int((await cur.fetchone())["id"])
                inst_id_by_ext[inst["external_org_id"]] = inst_id

            accounts_hidden_skipped = 0
            for acct in data["accounts"]:
                inst_id = inst_id_by_ext.get(acct["institution_external_id"])
                await cur.execute(
                    """
                    SELECT a.id, a.is_active, COALESCE(dp.auto_amortize, FALSE) AS auto_amortize
                    FROM fin.accounts a
                    LEFT JOIN fin.debt_profiles dp ON dp.account_id = a.id
                    WHERE a.external_id = %s
                    LIMIT 1
                    """,
                    (acct["external_id"],),
                )
                existing_acct = await cur.fetchone()
                if existing_acct:
                    if not existing_acct.get("is_active", True) or existing_acct.get("auto_amortize", False):
                        accounts_hidden_skipped += 1
                        continue
                    acct_id = int(existing_acct["id"])
                    await cur.execute(
                        """
                        UPDATE fin.accounts
                        SET institution_id = COALESCE(%s, institution_id),
                            currency = %s,
                            current_balance = %s,
                            available_balance = %s,
                            last_synced_at = NOW(),
                            updated_at = NOW()
                        WHERE id = %s
                        """,
                        (
                            inst_id,
                            acct["currency"],
                            acct["balance"],
                            acct["available_balance"],
                            acct_id,
                        ),
                    )
                else:
                    clean_name = re.sub(r"[\ufffd®™]+", "", str(acct["name"])).strip()
                    clean_name = re.sub(r"\s{2,}", " ", clean_name) or str(acct["name"])
                    code = _make_account_code(
                        acct["institution_name"],
                        clean_name,
                        acct["external_id"],
                    )
                    await cur.execute(
                        """
                        INSERT INTO fin.accounts (
                            institution_id, external_id, code, name, account_type,
                            currency, current_balance, available_balance, is_asset,
                            last_synced_at
                        )
                        VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, NOW())
                        RETURNING id
                        """,
                        (
                            inst_id,
                            acct["external_id"],
                            code,
                            clean_name,
                            acct["account_type"],
                            acct["currency"],
                            acct["balance"],
                            acct["available_balance"],
                            acct["is_asset"],
                        ),
                    )
                    acct_id = int((await cur.fetchone())["id"])

                acct_id_by_ext[acct["external_id"]] = acct_id

                await cur.execute(
                    """
                    INSERT INTO fin.account_balance_snapshots (
                        account_id, snapshot_date, balance, available_balance, source
                    )
                    VALUES (%s, %s, %s, %s, 'simplefin')
                    ON CONFLICT (account_id, snapshot_date) DO UPDATE
                    SET balance = EXCLUDED.balance,
                        available_balance = EXCLUDED.available_balance,
                        source = EXCLUDED.source
                    """,
                    (
                        acct_id,
                        acct["balance_date"],
                        acct["balance"],
                        acct["available_balance"],
                    ),
                )

            for holding in data["holdings"]:
                acct_id = acct_id_by_ext.get(holding["account_external_id"])
                if acct_id is None:
                    continue
                await cur.execute(
                    """
                    INSERT INTO fin.holdings (
                        account_id, external_id, symbol, description, shares,
                        cost_basis, market_value, as_of_date
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, %s, %s)
                    ON CONFLICT (account_id, symbol) DO UPDATE
                    SET external_id = COALESCE(EXCLUDED.external_id, fin.holdings.external_id),
                        description = EXCLUDED.description,
                        shares = EXCLUDED.shares,
                        cost_basis = EXCLUDED.cost_basis,
                        market_value = EXCLUDED.market_value,
                        as_of_date = EXCLUDED.as_of_date,
                        updated_at = NOW()
                    """,
                    (
                        acct_id,
                        holding["external_id"],
                        holding["symbol"],
                        holding["description"],
                        holding["shares"],
                        holding["cost_basis"],
                        holding["market_value"],
                        holding["as_of_date"],
                    ),
                )
                holdings_synced += 1

            for tx in data["transactions"]:
                acct_id = acct_id_by_ext.get(tx["account_external_id"])
                if acct_id is None:
                    continue
                await cur.execute(
                    """
                    INSERT INTO fin.transactions (
                        account_id, external_id, posted_date, transacted_date,
                        amount, merchant_name, description, is_pending,
                        source, raw_payload
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, %s, %s, 'simplefin', %s::jsonb)
                    ON CONFLICT (account_id, external_id) DO UPDATE
                    SET posted_date = EXCLUDED.posted_date,
                        transacted_date = COALESCE(
                            EXCLUDED.transacted_date,
                            fin.transactions.transacted_date
                        ),
                        amount = EXCLUDED.amount,
                        merchant_name = CASE
                            WHEN fin.transactions.merchant_name = '' THEN EXCLUDED.merchant_name
                            ELSE fin.transactions.merchant_name
                        END,
                        description = EXCLUDED.description,
                        is_pending = EXCLUDED.is_pending,
                        raw_payload = EXCLUDED.raw_payload,
                        updated_at = NOW()
                    RETURNING (xmax = 0) AS was_inserted
                    """,
                    (
                        acct_id,
                        tx["external_id"],
                        tx["posted_date"],
                        tx["transacted_date"],
                        tx["amount"],
                        tx["merchant_name"],
                        tx["description"],
                        tx["is_pending"],
                        json.dumps(tx["raw_payload"], default=str),
                    ),
                )
                res_row = await cur.fetchone()
                if res_row and res_row["was_inserted"]:
                    tx_added += 1
                else:
                    tx_updated += 1

            error_summary = "; ".join(data["errors"])[:1000] if data["errors"] else ""
            await cur.execute(
                """
                UPDATE ops.sync_runs
                SET status = 'succeeded',
                    accounts_synced = %s,
                    transactions_added = %s,
                    transactions_updated = %s,
                    error_message = %s,
                    finished_at = NOW()
                WHERE id = %s
                """,
                (
                    len(acct_id_by_ext),
                    tx_added,
                    tx_updated,
                    error_summary,
                    sync_run_id,
                ),
            )

        await conn.commit()
    except (SimpleFINError, httpx.HTTPError, psycopg.Error, ValueError) as exc:
        await conn.rollback()
        async with conn.cursor() as cur:
            await cur.execute(
                """
                UPDATE ops.sync_runs
                SET status = 'failed',
                    error_message = %s,
                    finished_at = NOW()
                WHERE id = %s
                """,
                (str(exc)[:1000], sync_run_id),
            )
        await conn.commit()
        raise

    return {
        "sync_run_id": sync_run_id,
        "status": "succeeded",
        "accounts_synced": len(acct_id_by_ext),
        "accounts_hidden_skipped": accounts_hidden_skipped,
        "transactions_added": tx_added,
        "transactions_updated": tx_updated,
        "holdings_synced": holdings_synced,
        "errors": data["errors"],
    }
