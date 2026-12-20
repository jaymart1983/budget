"""Monthly recurring obligations, annual sinking funds, telecom/utility statements & bill creep API."""

from __future__ import annotations

from datetime import date
from decimal import Decimal
from typing import Any

from fastapi import APIRouter, Depends, HTTPException, Query
from pydantic import BaseModel, Field

from budget.api import parse_month, serialize_row, serialize_rows
from budget.auth.deps import get_db, require_user
from budget.auth.sessions import UserContext
from budget.db import DatabasePools
from budget.services.calculators import compute_monthly_outgoing_summary, to_decimal
from budget.services.reconciler import auto_match_recurring_bills

router = APIRouter(prefix="/api/bills", tags=["bills"])


class RecurringBillCreate(BaseModel):
    name: str = Field(min_length=1, max_length=140)
    cadence: str = Field(default="monthly")
    item_kind: str = Field(default="bill")
    cut_flexibility: str = Field(default="essential")
    expected_amount: Decimal = Decimal("0")
    due_day: int | None = Field(default=1, ge=1, le=31)
    renewal_date: date | None = None
    account_id: int | None = None
    account_label: str = ""
    category_id: int | None = None
    match_pattern: str = ""
    group_all_matches: bool = False
    is_variable: bool = False
    is_autopay: bool = True
    sort_order: int = 100
    notes: str = ""


class RecurringBillUpdate(BaseModel):
    name: str | None = None
    cadence: str | None = None
    item_kind: str | None = None
    cut_flexibility: str | None = None
    expected_amount: Decimal | None = None
    due_day: int | None = None
    renewal_date: date | None = None
    account_id: int | None = None
    account_label: str | None = None
    category_id: int | None = None
    match_pattern: str | None = None
    group_all_matches: bool | None = None
    is_variable: bool | None = None
    is_autopay: bool | None = None
    is_active: bool | None = None
    sort_order: int | None = None
    notes: str | None = None


class OccurrenceUpsert(BaseModel):
    month: str | None = None
    is_paid: bool = True
    actual_amount: Decimal | None = None
    expected_amount: Decimal | None = None
    paid_date: date | None = None
    notes: str = ""


class BillStatementLineIn(BaseModel):
    line_label: str = Field(min_length=1)
    line_type: str = "charge"
    amount: Decimal
    notes: str = ""


class BillStatementCreate(BaseModel):
    recurring_bill_id: int | None = None
    provider_name: str = Field(min_length=1, max_length=120)
    statement_date: date
    due_date: date | None = None
    total_amount: Decimal
    summary: str = ""
    source: str = "manual"
    source_ref: str | None = None
    lines: list[BillStatementLineIn] = Field(default_factory=list)


@router.get("")
async def list_bills(
    month: str | None = Query(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    month_start = parse_month(month)
    month_str = month_start.strftime("%Y-%m")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT
                    rb.*,
                    COALESCE(NULLIF(rb.account_label, ''), a.code, 'Unassigned') AS resolved_account_label,
                    c.name AS category_name,
                    occ.id AS occurrence_id,
                    COALESCE(occ.expected_amount, rb.expected_amount) AS month_expected,
                    occ.actual_amount,
                    COALESCE(occ.is_paid, FALSE) AS is_paid,
                    occ.paid_date,
                    occ.matched_transaction_id,
                    COALESCE(occ.notes, '') AS occurrence_notes
                FROM fin.recurring_bills rb
                LEFT JOIN fin.accounts a ON a.id = rb.account_id
                LEFT JOIN fin.categories c ON c.id = rb.category_id
                LEFT JOIN fin.recurring_bill_occurrences occ
                    ON occ.recurring_bill_id = rb.id AND occ.budget_month = %s
                WHERE rb.is_active = TRUE
                ORDER BY rb.sort_order, rb.due_day NULLS LAST, rb.name
                """,
                (month_start,),
            )
            rows = await cur.fetchall()

            monthly_bills = []
            annual_bills = []
            paid_by_acct: dict[str, int] = {}
            for r in rows:
                item = serialize_row(r) or {}
                item["account_label"] = item["resolved_account_label"]
                item["occurrence"] = {
                    "id": item.get("occurrence_id"),
                    "budget_month": month_start.isoformat(),
                    "expected_amount": item.get("month_expected"),
                    "actual_amount": item.get("actual_amount"),
                    "is_paid": bool(item.get("is_paid")),
                    "paid_date": item.get("paid_date"),
                    "matched_transaction_id": item.get("matched_transaction_id"),
                    "notes": item.get("occurrence_notes", ""),
                }
                if r["cadence"] == "monthly":
                    if item["is_paid"]:
                        paid_by_acct[item["account_label"]] = paid_by_acct.get(item["account_label"], 0) + 1
                    monthly_bills.append(item)
                else:
                    item["monthly_prorated"] = round(float(item.get("expected_amount") or 0) / 12.0, 2)
                    annual_bills.append(item)

            summary = compute_monthly_outgoing_summary(
                [
                    {
                        "account_label": b["account_label"],
                        "expected_amount": b["month_expected"],
                        "actual_amount": b["actual_amount"],
                        "is_paid": b["is_paid"],
                    }
                    for b in monthly_bills
                ],
                [
                    {
                        "account_label": b["account_label"],
                        "expected_amount": b["expected_amount"],
                    }
                    for b in annual_bills
                ],
            )

            await cur.execute(
                """
                SELECT s.*,
                    COALESCE(
                        (SELECT json_agg(json_build_object(
                            'id', l.id, 'line_label', l.line_label,
                            'line_type', l.line_type, 'amount', l.amount, 'notes', l.notes
                        ) ORDER BY l.id)
                        FROM fin.bill_statement_lines l WHERE l.bill_statement_id = s.id),
                        '[]'::json
                    ) AS lines
                FROM fin.bill_statements s
                ORDER BY s.statement_date DESC, s.id DESC
                LIMIT 40
                """
            )
            statements = serialize_rows(await cur.fetchall())

            await cur.execute(
                """
                SELECT id, severity, title, body, estimated_monthly_savings, created_at
                FROM ops.ai_insights
                WHERE kind = 'bill_creep' AND is_dismissed = FALSE
                ORDER BY created_at DESC
                LIMIT 10
                """
            )
            creep_alerts = serialize_rows(await cur.fetchall())

    acct_matrix = [
        {
            "account_label": p["account_label"],
            "expected": float(p["expected"]),
            "paid": float(p["paid"]),
            "remaining": float(p["remaining"]),
            "expected_total": float(p["expected"]),
            "paid_total": float(p["paid"]),
            "remaining_total": float(p["remaining"]),
            "bill_count": p["bill_count"],
            "paid_count": paid_by_acct.get(p["account_label"], 0),
        }
        for p in summary["per_account"]
    ]

    return {
        "month": month_str,
        "monthly_bills": monthly_bills,
        "annual_bills": annual_bills,
        "total_expected": float(summary["total_expected"]),
        "total_paid": float(summary["total_paid"]),
        "total_remaining": float(summary["total_remaining"]),
        "annual_total": float(summary["annual_total"]),
        "annual_monthly_prorated": float(summary["annual_monthly_prorated"]),
        "by_account": acct_matrix,
        "account_matrix": acct_matrix,
        "account_summary": acct_matrix,
        "totals": {
            "monthly_expected": float(summary["total_expected"]),
            "monthly_paid": float(summary["total_paid"]),
            "monthly_remaining": float(summary["total_remaining"]),
            "annual_yearly_total": float(summary["annual_total"]),
            "annual_monthly_prorated": float(summary["annual_monthly_prorated"]),
        },
        "bill_statements": statements,
        "bill_creep_alerts": creep_alerts,
    }


@router.get("/statements")
async def list_bill_statements(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT s.*,
                    CASE WHEN s.previous_amount IS NOT NULL THEN s.total_amount - s.previous_amount ELSE NULL END AS delta_amount,
                    COALESCE(
                        (SELECT json_agg(json_build_object(
                            'id', l.id, 'line_label', l.line_label,
                            'line_type', l.line_type, 'amount', l.amount, 'notes', l.notes
                        ) ORDER BY l.id)
                        FROM fin.bill_statement_lines l WHERE l.bill_statement_id = s.id),
                        '[]'::json
                    ) AS lines
                FROM fin.bill_statements s
                ORDER BY s.statement_date DESC, s.id DESC
                LIMIT 50
                """
            )
            rows = serialize_rows(await cur.fetchall())
    return {"items": rows, "bill_statements": rows}


@router.get("/autopay")
async def list_bills_autopay(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.autopay_directory ORDER BY merchant_name")
            rows = serialize_rows(await cur.fetchall())
    return {"items": rows, "entries": rows}


class _AutopayIn(BaseModel):
    merchant_name: str = Field(min_length=1, max_length=120)
    account_label: str = ""
    account_id: int | None = None
    billing_address_note: str = ""
    portal_url: str = ""
    notes: str = ""


@router.post("/autopay", status_code=201)
async def create_bills_autopay(
    body: _AutopayIn,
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
            row = await cur.fetchone()
        await conn.commit()
    return {"entry": serialize_row(row)}


@router.post("", status_code=201)
async def create_bill(
    body: RecurringBillCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO fin.recurring_bills (
                    name, cadence, item_kind, cut_flexibility, expected_amount, due_day, renewal_date,
                    account_id, account_label, category_id, match_pattern, group_all_matches,
                    is_variable, is_autopay, sort_order, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    body.name.strip(),
                    body.cadence,
                    body.item_kind,
                    body.cut_flexibility,
                    body.expected_amount,
                    body.due_day,
                    body.renewal_date,
                    body.account_id,
                    body.account_label.strip(),
                    body.category_id,
                    body.match_pattern.strip(),
                    body.group_all_matches,
                    body.is_variable,
                    body.is_autopay,
                    body.sort_order,
                    body.notes.strip(),
                ),
            )
            bill = await cur.fetchone()
        await conn.commit()
    return {"bill": serialize_row(bill)}


@router.patch("/{bill_id}")
async def update_bill(
    bill_id: int,
    body: RecurringBillUpdate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_none=True)
    if not updates:
        raise HTTPException(status_code=400, detail="No fields to update")
    clauses = [f"{col} = %s" for col in updates]
    clauses.append("updated_at = NOW()")
    vals = list(updates.values()) + [bill_id]
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"UPDATE fin.recurring_bills SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            bill = await cur.fetchone()
            if not bill:
                raise HTTPException(status_code=404, detail="Bill not found")
        await conn.commit()
    return {"bill": serialize_row(bill)}


@router.delete("/{bill_id}")
async def delete_bill(
    bill_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "UPDATE fin.recurring_bills SET is_active = FALSE, updated_at = NOW() WHERE id = %s RETURNING id",
                (bill_id,),
            )
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Bill not found")
        await conn.commit()
    return {"ok": True}


@router.post("/{bill_id}/occurrence")
async def upsert_occurrence(
    bill_id: int,
    body: OccurrenceUpsert,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    month_start = parse_month(body.month)
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT expected_amount FROM fin.recurring_bills WHERE id = %s", (bill_id,))
            bill = await cur.fetchone()
            if not bill:
                raise HTTPException(status_code=404, detail="Bill not found")
            expected = (
                body.expected_amount
                if body.expected_amount is not None
                else to_decimal(bill["expected_amount"])
            )
            paid_date = body.paid_date or (date.today() if body.is_paid else None)
            actual = (
                body.actual_amount if body.actual_amount is not None else (expected if body.is_paid else None)
            )
            await cur.execute(
                """
                INSERT INTO fin.recurring_bill_occurrences
                    (recurring_bill_id, budget_month, expected_amount, actual_amount, is_paid, paid_date, notes)
                VALUES (%s, %s, %s, %s, %s, %s, %s)
                ON CONFLICT (recurring_bill_id, budget_month) DO UPDATE SET
                    expected_amount = EXCLUDED.expected_amount,
                    actual_amount = EXCLUDED.actual_amount,
                    is_paid = EXCLUDED.is_paid,
                    paid_date = EXCLUDED.paid_date,
                    notes = EXCLUDED.notes,
                    updated_at = NOW()
                RETURNING *
                """,
                (bill_id, month_start, expected, actual, body.is_paid, paid_date, body.notes.strip()),
            )
            occ = await cur.fetchone()
        await conn.commit()
    return {"occurrence": serialize_row(occ)}


@router.post("/auto-match")
async def trigger_auto_match(
    month: str | None = Query(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    month_start = parse_month(month)
    async with db.connection() as conn:
        result = await auto_match_recurring_bills(conn, month_start)
        await conn.commit()
    return result


@router.post("/statements", status_code=201)
async def create_bill_statement(
    body: BillStatementCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            # Find prior statement for the same provider to compute previous_amount
            await cur.execute(
                """
                SELECT total_amount FROM fin.bill_statements
                WHERE LOWER(provider_name) = LOWER(%s) AND statement_date < %s
                ORDER BY statement_date DESC LIMIT 1
                """,
                (body.provider_name.strip(), body.statement_date),
            )
            prev = await cur.fetchone()
            prev_amt = prev["total_amount"] if prev else None

            await cur.execute(
                """
                INSERT INTO fin.bill_statements (
                    recurring_bill_id, provider_name, statement_date, due_date,
                    total_amount, previous_amount, source, source_ref, summary
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    body.recurring_bill_id,
                    body.provider_name.strip(),
                    body.statement_date,
                    body.due_date,
                    body.total_amount,
                    prev_amt,
                    body.source,
                    body.source_ref,
                    body.summary.strip(),
                ),
            )
            stmt = await cur.fetchone()
            for line in body.lines:
                await cur.execute(
                    """
                    INSERT INTO fin.bill_statement_lines (bill_statement_id, line_label, line_type, amount, notes)
                    VALUES (%s, %s, %s, %s, %s)
                    """,
                    (stmt["id"], line.line_label.strip(), line.line_type, line.amount, line.notes.strip()),
                )
        await conn.commit()
    return {"statement": serialize_row(stmt)}
