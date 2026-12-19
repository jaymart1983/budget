"""Receipts & granular line-item intelligence API (manual, Gemini Vision upload, item unit-price search)."""

from __future__ import annotations

import hashlib
import json
from datetime import date, time
from decimal import Decimal
from typing import Any

from fastapi import APIRouter, Depends, File, HTTPException, Query, UploadFile
from pydantic import BaseModel, Field

from budget.api import serialize_row, serialize_rows
from budget.auth.deps import get_db, get_settings, require_user
from budget.auth.sessions import UserContext
from budget.config import Settings
from budget.db import DatabasePools
from budget.services.gemini_service import GeminiError, parse_receipt_image, resolve_gemini_config
from budget.services.reconciler import match_receipt_to_transaction

router = APIRouter(prefix="/api/receipts", tags=["receipts"])


class ReceiptItemIn(BaseModel):
    raw_name: str = Field(min_length=1)
    normalized_name: str = ""
    quantity: Decimal = Decimal("1")
    unit: str = "ea"
    unit_price: Decimal | None = None
    line_total: Decimal
    category_id: int | None = None
    category_hint: str = ""
    is_taxable: bool | None = None


class ReceiptCreate(BaseModel):
    merchant_name: str = Field(min_length=1, max_length=160)
    receipt_date: date
    receipt_time: time | None = None
    subtotal: Decimal | None = None
    tax: Decimal | None = None
    tip: Decimal | None = None
    total: Decimal
    payment_method: str = ""
    card_last4: str = ""
    source: str = "manual"
    source_photo_ref: str | None = None
    notes: str = ""
    items: list[ReceiptItemIn] = Field(default_factory=list)


class ReceiptMatchRequest(BaseModel):
    transaction_id: int


async def insert_receipt_with_items(
    conn: Any,
    *,
    merchant_name: str,
    receipt_date: date,
    receipt_time: time | None,
    subtotal: Decimal | None,
    tax: Decimal | None,
    tip: Decimal | None,
    total: Decimal,
    payment_method: str,
    card_last4: str,
    source: str,
    source_photo_ref: str | None,
    content_hash: str | None,
    status: str,
    notes: str,
    raw_extraction: dict[str, Any],
    items: list[dict[str, Any]],
) -> tuple[dict[str, Any], list[dict[str, Any]], bool]:
    """Insert receipt + items idempotently (deduplicating on source_photo_ref or content_hash)."""
    async with conn.cursor() as cur:
        if source_photo_ref:
            await cur.execute("SELECT * FROM fin.receipts WHERE source_photo_ref = %s", (source_photo_ref,))
            existing = await cur.fetchone()
            if existing:
                await cur.execute(
                    "SELECT * FROM fin.receipt_items WHERE receipt_id = %s ORDER BY id",
                    (existing["id"],),
                )
                return existing, await cur.fetchall(), True
        if content_hash:
            await cur.execute("SELECT * FROM fin.receipts WHERE content_hash = %s", (content_hash,))
            existing = await cur.fetchone()
            if existing:
                await cur.execute(
                    "SELECT * FROM fin.receipt_items WHERE receipt_id = %s ORDER BY id",
                    (existing["id"],),
                )
                return existing, await cur.fetchall(), True

        # Map category hints to category IDs
        await cur.execute("SELECT id, LOWER(name) AS lname FROM fin.categories WHERE is_active = TRUE")
        cat_map = {r["lname"]: r["id"] for r in await cur.fetchall()}

        await cur.execute(
            """
            INSERT INTO fin.receipts (
                merchant_name, receipt_date, receipt_time, subtotal, tax, tip, total,
                payment_method, card_last4, source, source_photo_ref, content_hash,
                status, notes, raw_extraction
            )
            VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s::jsonb)
            RETURNING *
            """,
            (
                merchant_name.strip(),
                receipt_date,
                receipt_time,
                subtotal,
                tax,
                tip,
                total,
                payment_method.strip(),
                card_last4.strip()[:4],
                source,
                source_photo_ref,
                content_hash,
                status,
                notes.strip(),
                json.dumps(raw_extraction, default=str),
            ),
        )
        receipt = await cur.fetchone()
        saved_items: list[dict[str, Any]] = []
        for it in items:
            raw_name = str(it.get("raw_name") or "").strip()
            if not raw_name:
                continue
            norm_name = str(it.get("normalized_name") or raw_name).strip()
            hint = str(it.get("category_hint") or "").strip()
            cat_id = it.get("category_id") or cat_map.get(hint.lower())
            await cur.execute(
                """
                INSERT INTO fin.receipt_items (
                    receipt_id, raw_name, normalized_name, quantity, unit,
                    unit_price, line_total, category_id, category_hint, is_taxable
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    receipt["id"],
                    raw_name,
                    norm_name,
                    Decimal(str(it.get("quantity") if it.get("quantity") is not None else 1)),
                    str(it.get("unit") or "ea")[:24],
                    Decimal(str(it["unit_price"])) if it.get("unit_price") is not None else None,
                    Decimal(str(it.get("line_total") if it.get("line_total") is not None else 0)),
                    cat_id,
                    hint,
                    it.get("is_taxable"),
                ),
            )
            saved_items.append(await cur.fetchone())

    tx_id, conf = await match_receipt_to_transaction(conn, int(receipt["id"]))
    if tx_id is not None:
        receipt["matched_transaction_id"] = tx_id
        receipt["match_confidence"] = conf
        receipt["status"] = "matched"
    return receipt, saved_items, False


@router.get("")
async def list_receipts(
    q: str = Query(default=""),
    limit: int = Query(default=50, ge=1, le=200),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    where = ["1=1"]
    params: list[Any] = []
    if q.strip():
        like = f"%{q.strip()}%"
        where.append(
            "(r.merchant_name ILIKE %s OR EXISTS (SELECT 1 FROM fin.receipt_items ri "
            "WHERE ri.receipt_id = r.id AND (ri.raw_name ILIKE %s OR ri.normalized_name ILIKE %s)))"
        )
        params.extend([like, like, like])
    where_sql = " AND ".join(where)

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"""
                SELECT
                    r.*,
                    (SELECT COUNT(*) FROM fin.receipt_items ri WHERE ri.receipt_id = r.id) AS item_count,
                    COALESCE(
                        (SELECT json_agg(json_build_object(
                            'id', ri.id, 'receipt_id', ri.receipt_id,
                            'raw_name', ri.raw_name, 'normalized_name', ri.normalized_name,
                            'quantity', ri.quantity, 'unit', ri.unit,
                            'unit_price', ri.unit_price, 'line_total', ri.line_total,
                            'category_id', ri.category_id, 'category_hint', ri.category_hint,
                            'category_name', COALESCE(c.name, NULLIF(ri.category_hint, ''), 'Uncategorized')
                        ) ORDER BY ri.id)
                        FROM fin.receipt_items ri
                        LEFT JOIN fin.categories c ON c.id = ri.category_id
                        WHERE ri.receipt_id = r.id),
                        '[]'::json
                    ) AS items,
                    t.merchant_name AS matched_tx_merchant,
                    t.posted_date AS matched_tx_date,
                    t.amount AS matched_tx_amount
                FROM fin.receipts r
                LEFT JOIN fin.transactions t ON t.id = r.matched_transaction_id
                WHERE {where_sql}
                ORDER BY r.receipt_date DESC, r.id DESC
                LIMIT %s
                """,  # noqa: S608
                [*params, limit],
            )
            receipts = serialize_rows(await cur.fetchall())
    return {"items": receipts, "receipts": receipts}


@router.get("/items/search")
async def search_receipt_items(
    q: str = Query(default=""),
    limit: int = Query(default=100, ge=1, le=300),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    params: list[Any] = []
    where = "1=1"
    if q.strip():
        like = f"%{q.strip()}%"
        where = "(ri.normalized_name ILIKE %s OR ri.raw_name ILIKE %s OR r.merchant_name ILIKE %s)"
        params.extend([like, like, like])

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"""
                SELECT
                    ri.id, ri.receipt_id, r.receipt_date, r.merchant_name,
                    ri.raw_name, COALESCE(NULLIF(ri.normalized_name, ''), ri.raw_name) AS item_name,
                    ri.quantity, ri.unit, ri.unit_price, ri.line_total,
                    COALESCE(c.name, NULLIF(ri.category_hint, ''), 'Uncategorized') AS category_name
                FROM fin.receipt_items ri
                JOIN fin.receipts r ON r.id = ri.receipt_id
                LEFT JOIN fin.categories c ON c.id = ri.category_id
                WHERE {where}
                ORDER BY r.receipt_date DESC, ri.id DESC
                LIMIT %s
                """,  # noqa: S608
                [*params, limit],
            )
            items = serialize_rows(await cur.fetchall())

            await cur.execute(
                f"""
                SELECT
                    COALESCE(NULLIF(ri.normalized_name, ''), ri.raw_name) AS item_name,
                    r.merchant_name,
                    COUNT(*) AS purchase_count,
                    ROUND(AVG(COALESCE(ri.unit_price, ri.line_total / NULLIF(ri.quantity, 0))), 2) AS avg_unit_price,
                    MIN(COALESCE(ri.unit_price, ri.line_total / NULLIF(ri.quantity, 0))) AS min_unit_price,
                    MAX(COALESCE(ri.unit_price, ri.line_total / NULLIF(ri.quantity, 0))) AS max_unit_price,
                    SUM(ri.line_total) AS total_spent
                FROM fin.receipt_items ri
                JOIN fin.receipts r ON r.id = ri.receipt_id
                WHERE {where}
                GROUP BY 1, 2
                ORDER BY total_spent DESC
                LIMIT 30
                """,  # noqa: S608
                params,
            )
            summary = serialize_rows(await cur.fetchall())

    return {"items": items, "summary": summary}


@router.get("/{receipt_id}")
async def get_receipt(
    receipt_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.receipts WHERE id = %s", (receipt_id,))
            receipt = await cur.fetchone()
            if not receipt:
                raise HTTPException(status_code=404, detail="Receipt not found")
            await cur.execute(
                """
                SELECT ri.*, COALESCE(c.name, NULLIF(ri.category_hint, ''), 'Uncategorized') AS category_name
                FROM fin.receipt_items ri
                LEFT JOIN fin.categories c ON c.id = ri.category_id
                WHERE ri.receipt_id = %s
                ORDER BY ri.id
                """,
                (receipt_id,),
            )
            items = serialize_rows(await cur.fetchall())
            matched_tx = None
            if receipt["matched_transaction_id"]:
                await cur.execute(
                    """
                    SELECT t.*, a.code AS account_code, a.name AS account_name
                    FROM fin.transactions t
                    JOIN fin.accounts a ON a.id = t.account_id
                    WHERE t.id = %s
                    """,
                    (receipt["matched_transaction_id"],),
                )
                matched_tx = serialize_row(await cur.fetchone())
    return {"receipt": serialize_row(receipt), "items": items, "matched_transaction": matched_tx}


@router.post("", status_code=201)
async def create_receipt(
    body: ReceiptCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        receipt, items, duplicate = await insert_receipt_with_items(
            conn,
            merchant_name=body.merchant_name,
            receipt_date=body.receipt_date,
            receipt_time=body.receipt_time,
            subtotal=body.subtotal,
            tax=body.tax,
            tip=body.tip,
            total=body.total,
            payment_method=body.payment_method,
            card_last4=body.card_last4,
            source=body.source,
            source_photo_ref=body.source_photo_ref,
            content_hash=None,
            status="parsed",
            notes=body.notes,
            raw_extraction={},
            items=[it.model_dump() for it in body.items],
        )
        await conn.commit()
    return {"receipt": serialize_row(receipt), "items": serialize_rows(items), "duplicate": duplicate}


@router.post("/upload", status_code=201)
async def upload_receipt_image(
    file: UploadFile = File(...),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    img_bytes = await file.read()
    if not img_bytes:
        raise HTTPException(status_code=400, detail="Empty file")
    if len(img_bytes) > 15 * 1024 * 1024:
        raise HTTPException(status_code=413, detail="Image too large (max 15 MB)")
    mime_type = file.content_type or "image/jpeg"
    content_hash = hashlib.sha256(img_bytes).hexdigest()

    async with db.connection() as conn:
        api_key, model, _source = await resolve_gemini_config(conn, settings)
        parsed: dict[str, Any] = {}
        parse_note = ""
        status = "parsed"
        if api_key:
            try:
                parsed = await parse_receipt_image(api_key, model, img_bytes, mime_type)
            except GeminiError as exc:
                status = "needs_review"
                parse_note = f"Gemini parse failed: {exc}"
        else:
            status = "needs_review"
            parse_note = "Configure GEMINI_API_KEY in Settings for automatic vision parsing."

        r_date_raw = str(parsed.get("receipt_date") or "")
        try:
            r_date = date.fromisoformat(r_date_raw[:10])
        except ValueError:
            r_date = date.today()

        r_time_raw = str(parsed.get("receipt_time") or "").strip()
        r_time = None
        if r_time_raw:
            try:
                r_time = time.fromisoformat(r_time_raw)
            except ValueError:
                r_time = None

        receipt, items, duplicate = await insert_receipt_with_items(
            conn,
            merchant_name=str(parsed.get("merchant_name") or file.filename or "Uploaded Receipt"),
            receipt_date=r_date,
            receipt_time=r_time,
            subtotal=Decimal(str(parsed["subtotal"])) if parsed.get("subtotal") is not None else None,
            tax=Decimal(str(parsed["tax"])) if parsed.get("tax") is not None else None,
            tip=Decimal(str(parsed["tip"])) if parsed.get("tip") is not None else None,
            total=Decimal(str(parsed.get("total") or 0)),
            payment_method=str(parsed.get("payment_method") or ""),
            card_last4=str(parsed.get("card_last4") or ""),
            source="pwa_upload",
            source_photo_ref=None,
            content_hash=content_hash,
            status=status,
            notes=parse_note,
            raw_extraction=parsed,
            items=list(parsed.get("items") or []),
        )
        await conn.commit()

    rec_out = serialize_row(receipt) or {}
    items_out = serialize_rows(items)
    return {
        **rec_out,
        "receipt": rec_out,
        "items": items_out,
        "duplicate": duplicate,
        "gemini_parsed": bool(api_key and status != "needs_review"),
    }


@router.delete("/{receipt_id}")
async def delete_receipt(
    receipt_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM fin.receipts WHERE id = %s RETURNING id", (receipt_id,))
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Receipt not found")
        await conn.commit()
    return {"ok": True}


@router.post("/{receipt_id}/match")
async def manual_match_receipt(
    receipt_id: int,
    body: ReceiptMatchRequest,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                UPDATE fin.receipts
                SET matched_transaction_id = %s, match_confidence = 1.0, status = 'matched', updated_at = NOW()
                WHERE id = %s RETURNING *
                """,
                (body.transaction_id, receipt_id),
            )
            receipt = await cur.fetchone()
            if not receipt:
                raise HTTPException(status_code=404, detail="Receipt not found")
        await conn.commit()
    return {"receipt": serialize_row(receipt)}
