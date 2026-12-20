"""Transactions ledger, categories, categorization rules, CSV/OFX and Family Budget .xlsx importers."""

from __future__ import annotations

from datetime import date
from decimal import Decimal
from typing import Any

from fastapi import APIRouter, Depends, File, Form, HTTPException, Query, UploadFile
from pydantic import BaseModel, Field

from budget.api import next_month_start, parse_month, serialize_row, serialize_rows
from budget.auth.deps import get_db, require_user
from budget.auth.sessions import UserContext
from budget.db import DatabasePools
from budget.services.calculators import q2, to_decimal
from budget.services.importers import (
    import_family_budget_xlsx_to_db,
    import_transactions_to_db,
    parse_csv_transactions,
    parse_ofx_qfx,
)
from budget.services.reconciler import apply_categorization_rules, detect_and_pair_transfers

router = APIRouter(tags=["transactions"])


class TransactionCreate(BaseModel):
    account_id: int
    posted_date: date
    amount: Decimal
    merchant_name: str = Field(min_length=1, max_length=160)
    description: str = ""
    category_id: int | None = None
    is_transfer: bool = False
    is_reimbursement: bool | None = None
    notes: str = ""
    tags: list[str] = Field(default_factory=list)


class TransactionUpdate(BaseModel):
    merchant_name: str | None = None
    description: str | None = None
    category_id: int | None = None
    is_transfer: bool | None = None
    is_reimbursement: bool | None = None
    notes: str | None = None
    tags: list[str] | None = None


class SplitIn(BaseModel):
    category_id: int | None = None
    amount: Decimal
    memo: str = ""


class CategoryCreate(BaseModel):
    name: str = Field(min_length=1, max_length=100)
    group_name: str = "Living"
    kind: str = "expense"
    monthly_target: Decimal = Decimal("0")
    rollover_enabled: bool = False
    color: str = "#38bdf8"


class CategoryUpdate(BaseModel):
    name: str | None = None
    group_name: str | None = None
    monthly_target: Decimal | None = None
    rollover_enabled: bool | None = None
    rollover_balance: Decimal | None = None
    color: str | None = None


class RuleCreate(BaseModel):
    name: str = Field(min_length=1, max_length=120)
    match_pattern: str = Field(min_length=1, max_length=200)
    match_field: str = "any"
    category_id: int
    set_merchant_name: str | None = None
    mark_transfer: bool = False
    priority: int = 100


@router.get("/api/transactions")
async def list_transactions(
    q: str = Query(default=""),
    account_id: int | None = Query(default=None),
    category_id: int | None = Query(default=None),
    uncategorized: bool = Query(default=False),
    exclude_transfers: bool = Query(default=False),
    month: str | None = Query(default=None),
    date_from: date | None = Query(default=None),
    date_to: date | None = Query(default=None),
    min_amount: Decimal | None = Query(default=None),
    max_amount: Decimal | None = Query(default=None),
    cashflow_only: bool = Query(default=False),
    include_hidden: bool = Query(default=False),
    limit: int = Query(default=100, ge=1, le=1000),
    offset: int = Query(default=0, ge=0),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    where = ["1=1"]
    params: list[Any] = []
    if account_id is None and not include_hidden:
        where.append("a.is_active = TRUE")
    if q.strip():
        like = f"%{q.strip()}%"
        where.append("(t.merchant_name ILIKE %s OR t.description ILIKE %s OR t.notes ILIKE %s)")
        params.extend([like, like, like])
    if account_id is not None:
        where.append("t.account_id = %s")
        params.append(account_id)
    if uncategorized:
        where.append("t.category_id IS NULL")
    elif category_id is not None:
        where.append("t.category_id = %s")
        params.append(category_id)
    if exclude_transfers:
        where.append("t.is_transfer = FALSE")
    if month:
        ms = parse_month(month)
        me = next_month_start(ms)
        where.append("t.posted_date >= %s AND t.posted_date < %s")
        params.extend([ms, me])
    if date_from is not None:
        where.append("t.posted_date >= %s")
        params.append(date_from)
    if date_to is not None:
        where.append("t.posted_date <= %s")
        params.append(date_to)
    if min_amount is not None:
        where.append("ABS(t.amount) >= %s")
        params.append(abs(min_amount))
    if max_amount is not None:
        where.append("ABS(t.amount) <= %s")
        params.append(abs(max_amount))
    if cashflow_only:
        where.append("a.account_type IN ('checking', 'savings', 'cash', 'credit_card')")

    where_sql = " AND ".join(where)

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"SELECT COUNT(*) AS cnt FROM fin.transactions t JOIN fin.accounts a ON a.id = t.account_id WHERE {where_sql}",  # noqa: S608
                params,
            )
            total = int((await cur.fetchone())["cnt"])

            await cur.execute(
                f"""
                SELECT
                    t.*,
                    a.code AS account_code, a.name AS account_name, a.account_type,
                    (a.account_type IN ('checking', 'savings', 'cash', 'credit_card')) AS is_cashflow_account,
                    (t.is_reimbursement OR COALESCE(c.kind, '') = 'reimbursement') AS is_reimbursement_effective,
                    COALESCE(c.kind, 'expense') AS category_kind,
                    COALESCE(c.name, 'Uncategorized') AS category_name,
                    COALESCE(c.color, '#94a3b8') AS category_color,
                    (SELECT r.id FROM fin.receipts r WHERE r.matched_transaction_id = t.id LIMIT 1) AS receipt_id
                FROM fin.transactions t
                JOIN fin.accounts a ON a.id = t.account_id
                LEFT JOIN fin.categories c ON c.id = t.category_id
                WHERE {where_sql}
                ORDER BY t.posted_date DESC, t.id DESC
                LIMIT %s OFFSET %s
                """,  # noqa: S608
                [*params, limit, offset],
            )
            txs = serialize_rows(await cur.fetchall())
            for tx in txs:
                tx["is_reimbursement"] = bool(tx.get("is_reimbursement_effective"))
                tx["is_cashflow_account"] = bool(tx.get("is_cashflow_account"))

            await cur.execute(
                f"""
                SELECT
                    COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS outflow,
                    COALESCE(SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END), 0) AS inflow
                FROM fin.transactions t
                JOIN fin.accounts a ON a.id = t.account_id
                LEFT JOIN fin.categories c ON c.id = t.category_id
                WHERE {where_sql}
                  AND (t.is_reimbursement = TRUE OR COALESCE(c.kind, '') = 'reimbursement')
                """,  # noqa: S608
                params,
            )
            reimb_row = await cur.fetchone() or {"outflow": 0, "inflow": 0}
            reimb_outflow = q2(to_decimal(reimb_row["outflow"]))
            reimb_inflow = q2(to_decimal(reimb_row["inflow"]))
            reimbursement_summary = {
                "outflow": float(reimb_outflow),
                "inflow": float(reimb_inflow),
                "net_pending": float(q2(reimb_outflow - reimb_inflow)),
            }

            await cur.execute("SELECT * FROM fin.categories WHERE is_active = TRUE ORDER BY sort_order, name")
            categories = serialize_rows(await cur.fetchall())

            await cur.execute(
                """
                SELECT r.*, c.name AS category_name
                FROM fin.categorization_rules r
                JOIN fin.categories c ON c.id = r.category_id
                WHERE r.is_active = TRUE
                ORDER BY r.priority ASC, r.id ASC
                """
            )
            rules = serialize_rows(await cur.fetchall())

    return {
        "items": txs,
        "transactions": txs,
        "total": total,
        "reimbursement_summary": reimbursement_summary,
        "categories": categories,
        "rules": rules,
    }


@router.get("/api/categories")
async def list_categories(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.categories WHERE is_active = TRUE ORDER BY sort_order, name")
            rows = serialize_rows(await cur.fetchall())
    return {"items": rows, "categories": rows}


@router.get("/api/rules")
async def list_rules(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT r.*, c.name AS category_name
                FROM fin.categorization_rules r
                JOIN fin.categories c ON c.id = r.category_id
                WHERE r.is_active = TRUE
                ORDER BY r.priority ASC, r.id ASC
                """
            )
            rows = serialize_rows(await cur.fetchall())
    return {"items": rows, "rules": rows}


@router.post("/api/transactions", status_code=201)
async def create_transaction(
    body: TransactionCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            cat_id = body.category_id
            is_reimb = body.is_reimbursement

            if cat_id is not None:
                await cur.execute("SELECT kind FROM fin.categories WHERE id = %s", (cat_id,))
                cat_row = await cur.fetchone()
                if cat_row and cat_row["kind"] == "reimbursement" and is_reimb is None:
                    is_reimb = True

            if is_reimb is True and cat_id is None:
                await cur.execute(
                    """
                    SELECT id FROM fin.categories
                    WHERE name = 'Employer Reimbursement' AND is_active = TRUE
                    LIMIT 1
                    """
                )
                reimb_cat = await cur.fetchone()
                if reimb_cat:
                    cat_id = int(reimb_cat["id"])

            effective_reimb = bool(is_reimb) if is_reimb is not None else False

            await cur.execute(
                """
                INSERT INTO fin.transactions (
                    account_id, posted_date, transacted_date, amount,
                    merchant_name, description, category_id, is_transfer, is_reimbursement,
                    notes, tags, source
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, 'manual')
                RETURNING *
                """,
                (
                    body.account_id,
                    body.posted_date,
                    body.posted_date,
                    body.amount,
                    body.merchant_name.strip(),
                    body.description.strip(),
                    cat_id,
                    body.is_transfer,
                    effective_reimb,
                    body.notes.strip(),
                    body.tags,
                ),
            )
            tx = await cur.fetchone()
            if cat_id is None:
                await apply_categorization_rules(conn, [int(tx["id"])])
        await conn.commit()
    return {"transaction": serialize_row(tx)}


@router.patch("/api/transactions/{tx_id}")
async def update_transaction(
    tx_id: int,
    body: TransactionUpdate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_none=True)
    if "category_id" in body.model_fields_set and body.category_id is None:
        updates["category_id"] = None
    if not updates:
        raise HTTPException(status_code=400, detail="No fields to update")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT t.id, t.category_id, t.is_reimbursement,
                       c.name AS category_name, c.kind AS category_kind
                FROM fin.transactions t
                LEFT JOIN fin.categories c ON c.id = t.category_id
                WHERE t.id = %s
                """,
                (tx_id,),
            )
            existing = await cur.fetchone()
            if not existing:
                raise HTTPException(status_code=404, detail="Transaction not found")

            cat_explicitly_set = "category_id" in updates
            reimb_explicitly_set = "is_reimbursement" in updates

            if cat_explicitly_set and updates["category_id"] is not None:
                await cur.execute(
                    "SELECT kind FROM fin.categories WHERE id = %s",
                    (updates["category_id"],),
                )
                new_cat = await cur.fetchone()
                if new_cat and new_cat["kind"] == "reimbursement":
                    if not reimb_explicitly_set:
                        updates["is_reimbursement"] = True
                elif existing["category_kind"] == "reimbursement" and not reimb_explicitly_set:
                    updates["is_reimbursement"] = False

            if reimb_explicitly_set:
                if updates["is_reimbursement"] is True and not cat_explicitly_set:
                    if existing["category_id"] is None:
                        await cur.execute(
                            """
                            SELECT id FROM fin.categories
                            WHERE name = 'Employer Reimbursement' AND is_active = TRUE
                            LIMIT 1
                            """
                        )
                        reimb_cat = await cur.fetchone()
                        if reimb_cat:
                            updates["category_id"] = int(reimb_cat["id"])
                elif updates["is_reimbursement"] is False and not cat_explicitly_set:
                    if (
                        existing["category_name"] == "Employer Reimbursement"
                        or existing["category_kind"] == "reimbursement"
                    ):
                        updates["category_id"] = None

            clauses = [f"{col} = %s" for col in updates]
            clauses.append("updated_at = NOW()")
            vals = list(updates.values()) + [tx_id]
            await cur.execute(
                f"UPDATE fin.transactions SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            tx = await cur.fetchone()
        await conn.commit()
    return {"transaction": serialize_row(tx)}


@router.post("/api/transactions/{tx_id}/splits")
async def save_transaction_splits(
    tx_id: int,
    splits: list[SplitIn],
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM fin.transaction_splits WHERE transaction_id = %s", (tx_id,))
            for sp in splits:
                await cur.execute(
                    """
                    INSERT INTO fin.transaction_splits (transaction_id, category_id, amount, memo)
                    VALUES (%s, %s, %s, %s)
                    """,
                    (tx_id, sp.category_id, sp.amount, sp.memo.strip()),
                )
        await conn.commit()
    return {"ok": True, "split_count": len(splits)}


@router.post("/api/categories", status_code=201)
async def create_category(
    body: CategoryCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO fin.categories (name, group_name, kind, monthly_target, rollover_enabled, color)
                VALUES (%s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    body.name.strip(),
                    body.group_name.strip(),
                    body.kind,
                    body.monthly_target,
                    body.rollover_enabled,
                    body.color,
                ),
            )
            cat = await cur.fetchone()
        await conn.commit()
    return {"category": serialize_row(cat)}


@router.patch("/api/categories/{cat_id}")
async def update_category(
    cat_id: int,
    body: CategoryUpdate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_none=True)
    if not updates:
        raise HTTPException(status_code=400, detail="No fields to update")
    clauses = [f"{col} = %s" for col in updates]
    vals = list(updates.values()) + [cat_id]
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"UPDATE fin.categories SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            cat = await cur.fetchone()
            if not cat:
                raise HTTPException(status_code=404, detail="Category not found")
        await conn.commit()
    return {"category": serialize_row(cat)}


@router.post("/api/rules", status_code=201)
async def create_rule(
    body: RuleCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO fin.categorization_rules
                    (name, match_pattern, match_field, category_id, set_merchant_name, mark_transfer, priority)
                VALUES (%s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    body.name.strip(),
                    body.match_pattern.strip(),
                    body.match_field,
                    body.category_id,
                    body.set_merchant_name,
                    body.mark_transfer,
                    body.priority,
                ),
            )
            rule = await cur.fetchone()
        await conn.commit()
    return {"rule": serialize_row(rule)}


@router.delete("/api/rules/{rule_id}")
async def delete_rule(
    rule_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM fin.categorization_rules WHERE id = %s RETURNING id", (rule_id,))
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Rule not found")
        await conn.commit()
    return {"ok": True}


@router.post("/api/rules/apply")
async def apply_rules_now(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        categorized = await apply_categorization_rules(conn)
        transfers = await detect_and_pair_transfers(conn)
        await conn.commit()
    return {"categorized": categorized, "transfers_paired": transfers}


@router.post("/api/import/csv-ofx")
@router.post("/api/imports/csv")
@router.post("/api/imports/ofx")
@router.post("/api/imports/csv-ofx")
async def import_csv_or_ofx(
    account_id: int = Form(...),
    file: UploadFile = File(...),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    raw = await file.read()
    if len(raw) > 15 * 1024 * 1024:
        raise HTTPException(status_code=413, detail="File too large (max 15 MB)")
    text = raw.decode("utf-8", errors="replace")
    fname = (file.filename or "").lower()
    if fname.endswith((".ofx", ".qfx")) or "<OFX>" in text.upper() or "<STMTTRN>" in text.upper():
        rows = parse_ofx_qfx(text)
        fmt = "ofx"
    else:
        rows = parse_csv_transactions(text)
        fmt = "csv"

    async with db.connection() as conn:
        res = await import_transactions_to_db(conn, account_id, rows, source=fmt)
        categorized = await apply_categorization_rules(conn)
        transfers = await detect_and_pair_transfers(conn)
        await conn.commit()
    return {
        "format": fmt,
        "parsed": len(rows),
        "added": res["added"],
        "skipped": res["skipped"],
        "categorized": categorized,
        "transfers_paired": transfers,
    }


@router.post("/api/import/budget-xlsx")
@router.post("/api/imports/xlsx")
async def import_budget_xlsx(
    file: UploadFile = File(...),
    sheet_name: str | None = Form(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    raw = await file.read()
    if len(raw) > 25 * 1024 * 1024:
        raise HTTPException(status_code=413, detail="Spreadsheet too large (max 25 MB)")
    async with db.connection() as conn:
        summary = await import_family_budget_xlsx_to_db(conn, raw, sheet_name=sheet_name or None)
        await conn.commit()
    summary["monthly_bills_imported"] = summary.get("monthly_bills_upserted", 0)
    summary["annual_bills_imported"] = summary.get("annual_bills_upserted", 0)
    return summary
