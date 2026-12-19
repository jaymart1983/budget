"""Accounts, balance snapshots, investment holdings, and autopay directory API routes."""

from __future__ import annotations

from datetime import date
from decimal import Decimal
from typing import Any

from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel, Field

from budget.api import serialize_row, serialize_rows
from budget.auth.deps import get_db, require_user
from budget.auth.sessions import UserContext
from budget.db import DatabasePools

router = APIRouter(tags=["accounts"])

LIABILITY_TYPES = frozenset({"credit_card", "mortgage", "loan"})


class AccountCreate(BaseModel):
    code: str = Field(min_length=1, max_length=40)
    name: str = Field(min_length=1, max_length=120)
    institution_name: str = Field(default="Manual", max_length=120)
    account_type: str = Field(default="checking")
    current_balance: Decimal = Decimal("0")
    available_balance: Decimal | None = None
    credit_limit: Decimal | None = None
    interest_rate: Decimal | None = None
    is_asset: bool | None = None
    include_in_net_worth: bool = True
    notes: str = ""


class AccountUpdate(BaseModel):
    code: str | None = Field(default=None, min_length=1, max_length=40)
    name: str | None = None
    account_type: str | None = None
    current_balance: Decimal | None = None
    available_balance: Decimal | None = None
    credit_limit: Decimal | None = None
    interest_rate: Decimal | None = None
    is_asset: bool | None = None
    include_in_net_worth: bool | None = None
    is_active: bool | None = None
    notes: str | None = None


class BalanceSnapshotCreate(BaseModel):
    balance: Decimal
    available_balance: Decimal | None = None
    snapshot_date: date | None = None


class AutopayCreate(BaseModel):
    merchant_name: str = Field(min_length=1, max_length=120)
    account_label: str = ""
    account_id: int | None = None
    billing_address_note: str = ""
    portal_url: str = ""
    notes: str = ""


@router.get("/api/accounts")
async def list_accounts(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT
                    a.*, COALESCE(i.name, 'Manual') AS institution_name
                FROM fin.accounts a
                LEFT JOIN fin.institutions i ON i.id = a.institution_id
                WHERE a.is_active = TRUE
                ORDER BY a.is_asset DESC, a.account_type, a.name
                """
            )
            accounts = serialize_rows(await cur.fetchall())

            await cur.execute(
                """
                SELECT h.*, a.name AS account_name, a.code AS account_code
                FROM fin.holdings h
                JOIN fin.accounts a ON a.id = h.account_id
                WHERE a.is_active = TRUE
                ORDER BY h.market_value DESC
                """
            )
            holdings = serialize_rows(await cur.fetchall())

            await cur.execute(
                """
                SELECT
                    a.*, COALESCE(i.name, 'Manual') AS institution_name
                FROM fin.accounts a
                LEFT JOIN fin.institutions i ON i.id = a.institution_id
                WHERE a.is_active = FALSE
                ORDER BY COALESCE(i.name, 'Manual'), a.name
                """
            )
            hidden_accounts = serialize_rows(await cur.fetchall())

            await cur.execute(
                """
                SELECT
                    s.snapshot_date AS date,
                    COALESCE(SUM(CASE WHEN a.is_asset THEN s.balance ELSE 0 END), 0) AS assets,
                    COALESCE(SUM(CASE WHEN NOT a.is_asset THEN ABS(s.balance) ELSE 0 END), 0) AS liabilities,
                    COALESCE(SUM(CASE WHEN a.is_asset THEN s.balance ELSE -ABS(s.balance) END), 0) AS net_worth
                FROM fin.account_balance_snapshots s
                JOIN fin.accounts a ON a.id = s.account_id
                WHERE a.is_active = TRUE AND a.include_in_net_worth = TRUE
                GROUP BY s.snapshot_date
                ORDER BY s.snapshot_date ASC
                LIMIT 180
                """
            )
            history = serialize_rows(await cur.fetchall())

            by_acct_holdings: dict[int, list[dict[str, Any]]] = {}
            for h in holdings:
                by_acct_holdings.setdefault(int(h["account_id"]), []).append(h)
            for a in accounts:
                a["holdings"] = by_acct_holdings.get(int(a["id"]), [])

    return {
        "items": accounts,
        "accounts": accounts,
        "hidden_accounts": hidden_accounts,
        "holdings": holdings,
        "net_worth_history": history,
    }


@router.get("/api/accounts/{account_id}/holdings")
async def get_account_holdings(
    account_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "SELECT * FROM fin.holdings WHERE account_id = %s ORDER BY market_value DESC",
                (account_id,),
            )
            rows = serialize_rows(await cur.fetchall())
    return {"items": rows, "holdings": rows}


@router.post("/api/accounts", status_code=201)
async def create_account(
    body: AccountCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    is_asset = body.is_asset if body.is_asset is not None else (body.account_type not in LIABILITY_TYPES)
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            inst_id = None
            inst_name = body.institution_name.strip() or "Manual"
            await cur.execute(
                """
                INSERT INTO fin.institutions (name, provider)
                VALUES (%s, 'manual')
                ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
                RETURNING id
                """,
                (inst_name,),
            )
            inst_row = await cur.fetchone()
            inst_id = inst_row["id"] if inst_row else None

            await cur.execute(
                """
                INSERT INTO fin.accounts (
                    institution_id, code, name, account_type, current_balance,
                    available_balance, credit_limit, interest_rate,
                    is_asset, include_in_net_worth, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    inst_id,
                    body.code.strip().upper(),
                    body.name.strip(),
                    body.account_type,
                    body.current_balance,
                    body.available_balance,
                    body.credit_limit,
                    body.interest_rate,
                    is_asset,
                    body.include_in_net_worth,
                    body.notes.strip(),
                ),
            )
            acct = await cur.fetchone()
            await cur.execute(
                """
                INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, available_balance, source)
                VALUES (%s, CURRENT_DATE, %s, %s, 'manual')
                ON CONFLICT (account_id, snapshot_date)
                DO UPDATE SET balance = EXCLUDED.balance, available_balance = EXCLUDED.available_balance
                """,
                (acct["id"], body.current_balance, body.available_balance),
            )
        await conn.commit()
    return {"account": serialize_row(acct)}


@router.patch("/api/accounts/{account_id}")
async def update_account(
    account_id: int,
    body: AccountUpdate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_none=True)
    if not updates:
        raise HTTPException(status_code=400, detail="No fields to update")
    if "code" in updates:
        updates["code"] = str(updates["code"]).strip().upper()
    if "name" in updates:
        updates["name"] = str(updates["name"]).strip()
    if "account_type" in updates and "is_asset" not in updates:
        updates["is_asset"] = updates["account_type"] not in LIABILITY_TYPES

    set_clauses = [f"{col} = %s" for col in updates]
    set_clauses.append("updated_at = NOW()")
    values = list(updates.values()) + [account_id]

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            try:
                await cur.execute(
                    f"UPDATE fin.accounts SET {', '.join(set_clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                    values,
                )
            except Exception as exc:
                if "unique" in str(exc).lower() or "duplicate key" in str(exc).lower():
                    raise HTTPException(
                        status_code=409,
                        detail=f"Account short code '{updates.get('code')}' is already in use.",
                    ) from exc
                raise
            acct = await cur.fetchone()
            if not acct:
                raise HTTPException(status_code=404, detail="Account not found")
            if "code" in updates:
                await cur.execute(
                    "UPDATE fin.recurring_bills SET account_label = %s, updated_at = NOW() WHERE account_id = %s",
                    (updates["code"], account_id),
                )
                await cur.execute(
                    "UPDATE fin.autopay_directory SET account_label = %s, updated_at = NOW() WHERE account_id = %s",
                    (updates["code"], account_id),
                )
            if "current_balance" in updates:
                await cur.execute(
                    """
                    INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
                    VALUES (%s, CURRENT_DATE, %s, 'manual')
                    ON CONFLICT (account_id, snapshot_date) DO UPDATE SET balance = EXCLUDED.balance
                    """,
                    (account_id, updates["current_balance"]),
                )
        await conn.commit()
    return {"account": serialize_row(acct)}


@router.delete("/api/accounts/{account_id}")
async def deactivate_account(
    account_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "UPDATE fin.accounts SET is_active = FALSE, updated_at = NOW() WHERE id = %s RETURNING id",
                (account_id,),
            )
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Account not found")
        await conn.commit()
    return {"ok": True}


@router.post("/api/accounts/{account_id}/restore")
async def restore_account(
    account_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "UPDATE fin.accounts SET is_active = TRUE, updated_at = NOW() WHERE id = %s RETURNING *",
                (account_id,),
            )
            acct = await cur.fetchone()
            if not acct:
                raise HTTPException(status_code=404, detail="Account not found")
        await conn.commit()
    return {"ok": True, "account": serialize_row(acct)}


@router.post("/api/accounts/{account_id}/balance")
async def record_account_balance(
    account_id: int,
    body: BalanceSnapshotCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    snap_date = body.snapshot_date or date.today()
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                UPDATE fin.accounts
                SET current_balance = %s,
                    available_balance = COALESCE(%s, available_balance),
                    updated_at = NOW()
                WHERE id = %s RETURNING *
                """,
                (body.balance, body.available_balance, account_id),
            )
            acct = await cur.fetchone()
            if not acct:
                raise HTTPException(status_code=404, detail="Account not found")
            await cur.execute(
                """
                INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, available_balance, source)
                VALUES (%s, %s, %s, %s, 'manual')
                ON CONFLICT (account_id, snapshot_date)
                DO UPDATE SET balance = EXCLUDED.balance, available_balance = EXCLUDED.available_balance
                """,
                (account_id, snap_date, body.balance, body.available_balance),
            )
        await conn.commit()
    return {"account": serialize_row(acct)}


@router.get("/api/autopay")
async def list_autopay(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT ap.*, a.name AS account_name, a.code AS account_code
                FROM fin.autopay_directory ap
                LEFT JOIN fin.accounts a ON a.id = ap.account_id
                ORDER BY ap.merchant_name
                """
            )
            rows = serialize_rows(await cur.fetchall())
    return {"entries": rows}


@router.post("/api/autopay", status_code=201)
async def upsert_autopay(
    body: AutopayCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO fin.autopay_directory
                    (merchant_name, account_label, account_id, billing_address_note, portal_url, notes)
                VALUES (%s, %s, %s, %s, %s, %s)
                ON CONFLICT (merchant_name) DO UPDATE SET
                    account_label = EXCLUDED.account_label,
                    account_id = EXCLUDED.account_id,
                    billing_address_note = EXCLUDED.billing_address_note,
                    portal_url = EXCLUDED.portal_url,
                    notes = EXCLUDED.notes,
                    updated_at = NOW()
                RETURNING *
                """,
                (
                    body.merchant_name.strip(),
                    body.account_label.strip(),
                    body.account_id,
                    body.billing_address_note.strip(),
                    body.portal_url.strip(),
                    body.notes.strip(),
                ),
            )
            entry = await cur.fetchone()
        await conn.commit()
    return {"entry": serialize_row(entry)}


@router.delete("/api/autopay/{entry_id}")
async def delete_autopay(
    entry_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM fin.autopay_directory WHERE id = %s RETURNING id", (entry_id,))
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Entry not found")
        await conn.commit()
    return {"ok": True}
