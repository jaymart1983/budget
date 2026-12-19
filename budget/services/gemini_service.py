"""Async Google Gemini REST API client for receipt OCR, bill parsing, CFO chat, and AI insights."""

from __future__ import annotations

import base64
import hashlib
import json
import re
from datetime import date
from decimal import Decimal
from typing import Any

import httpx
from cryptography.fernet import Fernet, InvalidToken

from budget.config import Settings
from budget.services.calculators import compute_monthly_outgoing_summary, q2, to_decimal

GEMINI_API_BASE = "https://generativelanguage.googleapis.com/v1beta/models"

VALID_BILL_LINE_TYPES = frozenset({"plan", "device", "tax_fee", "discount", "usage", "charge"})
VALID_INSIGHT_KINDS = frozenset(
    {"savings", "bill_creep", "subscription", "anomaly", "unit_price", "monthly_digest", "general"}
)
VALID_INSIGHT_SEVERITIES = frozenset({"info", "tip", "warning", "alert"})


class GeminiError(RuntimeError):
    """Raised when a Gemini REST API request or structured response parse fails."""


def _derive_fernet_key(secret_key: str) -> bytes:
    return base64.urlsafe_b64encode(hashlib.sha256(secret_key.encode("utf-8")).digest())


def encrypt_secret(plaintext: str, secret_key: str) -> str:
    """Encrypt a secret value for storage in ``ops.kv_settings`` using Fernet."""
    if not secret_key:
        raise ValueError("Encryption key (effective_secret_key) must be configured.")
    fernet = Fernet(_derive_fernet_key(secret_key))
    return fernet.encrypt(plaintext.encode("utf-8")).decode("ascii")


def decrypt_secret(ciphertext: str, secret_key: str, *, is_secret: bool = True) -> str:
    """Decrypt a value from ``ops.kv_settings``, supporting derived or raw Fernet keys."""
    raw = (ciphertext or "").strip()
    if not raw:
        return ""
    if not is_secret and not raw.startswith("gAAAAA"):
        return raw
    if not secret_key:
        return "" if is_secret else raw

    candidates = [_derive_fernet_key(secret_key)]
    try:
        raw_bytes = secret_key.encode("utf-8")
        if len(base64.urlsafe_b64decode(raw_bytes)) == 32:
            candidates.append(raw_bytes)
    except (ValueError, TypeError):
        pass

    for key_bytes in candidates:
        try:
            return Fernet(key_bytes).decrypt(raw.encode("ascii")).decode("utf-8")
        except (InvalidToken, ValueError):
            continue

    if not is_secret:
        return raw
    return ""


async def resolve_gemini_config(
    conn: Any | None,
    settings: Settings,
) -> tuple[str, str, str]:
    """Resolve ``(api_key, model, source)`` from ``ops.kv_settings`` then secret file / env."""
    db_key = ""
    db_model = ""

    if conn is not None:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT key, value_encrypted, is_secret
                FROM ops.kv_settings
                WHERE key IN ('gemini_api_key', 'gemini_model')
                """
            )
            rows = await cur.fetchall()
            for row in rows:
                k = str(row["key"])
                val = decrypt_secret(
                    str(row["value_encrypted"] or ""),
                    settings.effective_secret_key,
                    is_secret=bool(row["is_secret"]),
                ).strip()
                if k == "gemini_api_key" and val:
                    db_key = val
                elif k == "gemini_model" and val:
                    db_model = val

    model = db_model or settings.gemini_model or "gemini-3.5-flash"
    if db_key:
        return (db_key, model, "db_kv")
    if settings.gemini_api_key:
        return (settings.gemini_api_key, model, "env_or_secret")
    return ("", model, "none")


def _strip_json_fences(text: str) -> str:
    cleaned = text.strip()
    fence = re.match(r"^```(?:json)?\s*(.*?)\s*```$", cleaned, re.IGNORECASE | re.DOTALL)
    if fence:
        return fence.group(1).strip()
    return cleaned


async def _call_gemini_raw(
    *,
    api_key: str,
    model: str,
    contents: list[dict[str, Any]],
    system_instruction: str | None = None,
    response_mime_type: str | None = None,
    temperature: float = 0.2,
    tools: list[dict[str, Any]] | None = None,
    http_client: httpx.AsyncClient | None = None,
) -> tuple[dict[str, Any], dict[str, Any]]:
    if not api_key:
        raise GeminiError("Gemini API key is not configured.")
    clean_model = (model or "gemini-3.5-flash").strip().removeprefix("models/")
    url = f"{GEMINI_API_BASE}/{clean_model}:generateContent"

    payload: dict[str, Any] = {
        "contents": contents,
        "generationConfig": {"temperature": temperature},
    }
    if response_mime_type:
        payload["generationConfig"]["responseMimeType"] = response_mime_type
    if system_instruction:
        payload["systemInstruction"] = {"parts": [{"text": system_instruction}]}
    if tools:
        payload["tools"] = tools

    owns_client = http_client is None
    client = http_client or httpx.AsyncClient(timeout=90.0)
    try:
        resp = await client.post(
            url,
            headers={
                "Content-Type": "application/json",
                "x-goog-api-key": api_key,
            },
            json=payload,
        )
    except httpx.HTTPError as exc:
        raise GeminiError(f"Gemini API network error: {exc}") from exc
    finally:
        if owns_client:
            await client.aclose()

    if resp.status_code >= 400:
        detail = ""
        try:
            err_json = resp.json()
            detail = str(err_json.get("error", {}).get("message") or "")
        except ValueError:
            detail = resp.text[:300]
        raise GeminiError(f"Gemini API error (HTTP {resp.status_code}): {detail or 'request failed'}")

    try:
        body = resp.json()
    except ValueError as exc:
        raise GeminiError("Gemini API returned invalid JSON.") from exc

    candidates = body.get("candidates") or []
    if not candidates:
        block_reason = (body.get("promptFeedback") or {}).get("blockReason")
        raise GeminiError(f"Gemini returned no candidates (blockReason={block_reason!r}).")

    content = candidates[0].get("content")
    if not isinstance(content, dict):
        content = {"role": "model", "parts": []}
    elif not content.get("role"):
        content = {**content, "role": "model"}

    usage = body.get("usageMetadata") if isinstance(body.get("usageMetadata"), dict) else {}
    return content, usage


async def _call_gemini_generate(
    *,
    api_key: str,
    model: str,
    contents: list[dict[str, Any]],
    system_instruction: str | None = None,
    response_mime_type: str | None = None,
    temperature: float = 0.2,
    http_client: httpx.AsyncClient | None = None,
) -> tuple[str, dict[str, Any]]:
    content, usage = await _call_gemini_raw(
        api_key=api_key,
        model=model,
        contents=contents,
        system_instruction=system_instruction,
        response_mime_type=response_mime_type,
        temperature=temperature,
        http_client=http_client,
    )
    parts = content.get("parts") or []
    text_chunks = [str(p.get("text")) for p in parts if isinstance(p, dict) and p.get("text") is not None]
    text_out = "\n".join(text_chunks).strip()
    if not text_out:
        raise GeminiError("Gemini returned an empty text response.")
    return text_out, usage


def _parse_json_object(raw_text: str) -> Any:
    cleaned = _strip_json_fences(raw_text)
    try:
        return json.loads(cleaned)
    except ValueError as exc:
        raise GeminiError(f"Failed to parse Gemini JSON output: {exc}") from exc


def _opt_decimal_str(val: Any) -> Decimal | None:
    if val is None or val == "":
        return None
    return q2(to_decimal(val))


async def parse_receipt_image(
    api_key: str,
    model: str,
    image_bytes: bytes,
    mime_type: str,
    http_client: httpx.AsyncClient | None = None,
) -> dict[str, Any]:
    """Extract structured receipt metadata and normalized line items from an image using Gemini."""
    if not image_bytes:
        raise GeminiError("Receipt image bytes are empty.")

    prompt = (
        "Extract every detail from this receipt image into a strict JSON object with EXACTLY these keys:\n"
        "{\n"
        '  "merchant_name": "string",\n'
        '  "receipt_date": "YYYY-MM-DD or null",\n'
        '  "receipt_time": "HH:MM:SS or null",\n'
        '  "subtotal": number or null,\n'
        '  "tax": number or null,\n'
        '  "tip": number or null,\n'
        '  "total": number,\n'
        '  "payment_method": "string (e.g. Visa, Mastercard, Debit, Cash, or empty string)",\n'
        '  "card_last4": "4 digits or empty string",\n'
        '  "items": [\n'
        "    {\n"
        '      "raw_name": "exact text printed on receipt",\n'
        '      "normalized_name": "clean human-readable product name",\n'
        '      "quantity": number (default 1),\n'
        '      "unit": "ea, lb, oz, gal, pk, etc.",\n'
        '      "unit_price": number or null,\n'
        '      "line_total": number,\n'
        '      "category_hint": "short category such as Groceries, Produce, Household, Dining, Pharmacy",\n'
        '      "is_taxable": boolean or null\n'
        "    }\n"
        "  ]\n"
        "}\n"
        "Return ONLY valid JSON. Include discounts/coupons as negative line_total items when itemized."
    )

    encoded = base64.b64encode(image_bytes).decode("ascii")
    contents = [
        {
            "role": "user",
            "parts": [
                {"text": prompt},
                {"inlineData": {"mimeType": mime_type or "image/jpeg", "data": encoded}},
            ],
        }
    ]
    raw_text, _ = await _call_gemini_generate(
        api_key=api_key,
        model=model,
        contents=contents,
        response_mime_type="application/json",
        temperature=0.1,
        http_client=http_client,
    )
    parsed = _parse_json_object(raw_text)
    if not isinstance(parsed, dict):
        raise GeminiError("Receipt extraction did not return a JSON object.")

    card_last4 = re.sub(r"\D", "", str(parsed.get("card_last4") or ""))[-4:]
    normalized_items: list[dict[str, Any]] = []
    for item in parsed.get("items") or []:
        if not isinstance(item, dict):
            continue
        raw_name = str(item.get("raw_name") or item.get("normalized_name") or "").strip()
        if not raw_name:
            continue
        norm_name = str(item.get("normalized_name") or raw_name).strip()
        qty = to_decimal(item.get("quantity"), Decimal("1"))
        if qty == Decimal("0"):
            qty = Decimal("1")
        unit_price_raw = item.get("unit_price")
        unit_price = to_decimal(unit_price_raw) if unit_price_raw not in (None, "") else None
        line_total = q2(to_decimal(item.get("line_total")))
        is_taxable = item.get("is_taxable")
        normalized_items.append(
            {
                "raw_name": raw_name,
                "normalized_name": norm_name,
                "quantity": qty,
                "unit": str(item.get("unit") or "ea").strip()[:20] or "ea",
                "unit_price": unit_price,
                "line_total": line_total,
                "category_hint": str(item.get("category_hint") or "").strip()[:80],
                "is_taxable": bool(is_taxable) if isinstance(is_taxable, bool) else None,
            }
        )

    return {
        "merchant_name": str(parsed.get("merchant_name") or "Unknown Merchant").strip(),
        "receipt_date": parsed.get("receipt_date") or None,
        "receipt_time": parsed.get("receipt_time") or None,
        "subtotal": _opt_decimal_str(parsed.get("subtotal")),
        "tax": _opt_decimal_str(parsed.get("tax")),
        "tip": _opt_decimal_str(parsed.get("tip")),
        "total": q2(to_decimal(parsed.get("total"))),
        "payment_method": str(parsed.get("payment_method") or "").strip(),
        "card_last4": card_last4,
        "items": normalized_items,
    }


async def parse_bill_document(
    api_key: str,
    model: str,
    content_bytes: bytes,
    mime_type: str,
    http_client: httpx.AsyncClient | None = None,
) -> dict[str, Any]:
    """Extract telecom/utility bill statement breakdown (T-Mobile, Sparklight, US Mobile, electric, gas)."""
    if not content_bytes:
        raise GeminiError("Bill document bytes are empty.")

    prompt = (
        "Parse this utility, internet, or telecom billing statement into a strict JSON object:\n"
        "{\n"
        '  "provider_name": "string (e.g. T-Mobile, Sparklight, US Mobile, Idaho Power)",\n'
        '  "statement_date": "YYYY-MM-DD or null",\n'
        '  "due_date": "YYYY-MM-DD or null",\n'
        '  "total_amount": number,\n'
        '  "summary": "concise 1-2 sentence summary highlighting plan costs, taxes/fees, or changes",\n'
        '  "lines": [\n'
        "    {\n"
        '      "line_label": "string (e.g. Go5G Plan, Device Payment, Regulatory Fee, AutoPay Discount)",\n'
        '      "line_type": "plan | device | tax_fee | discount | usage | charge",\n'
        '      "amount": number (negative for discounts/credits),\n'
        '      "notes": "string"\n'
        "    }\n"
        "  ]\n"
        "}\n"
        "Return ONLY valid JSON."
    )

    clean_mime = (mime_type or "application/pdf").strip().lower()
    parts: list[dict[str, Any]] = [{"text": prompt}]
    if clean_mime.startswith("text/"):
        text_doc = content_bytes.decode("utf-8", errors="replace")
        parts.append({"text": f"--- BILL DOCUMENT ({clean_mime}) ---\n{text_doc[:120000]}"})
    else:
        encoded = base64.b64encode(content_bytes).decode("ascii")
        parts.append({"inlineData": {"mimeType": clean_mime, "data": encoded}})

    raw_text, _ = await _call_gemini_generate(
        api_key=api_key,
        model=model,
        contents=[{"role": "user", "parts": parts}],
        response_mime_type="application/json",
        temperature=0.1,
        http_client=http_client,
    )
    parsed = _parse_json_object(raw_text)
    if not isinstance(parsed, dict):
        raise GeminiError("Bill extraction did not return a JSON object.")

    lines_out: list[dict[str, Any]] = []
    for line in parsed.get("lines") or []:
        if not isinstance(line, dict):
            continue
        label = str(line.get("line_label") or "").strip()
        if not label:
            continue
        raw_type = str(line.get("line_type") or "charge").strip().lower()
        line_type = raw_type if raw_type in VALID_BILL_LINE_TYPES else "charge"
        lines_out.append(
            {
                "line_label": label,
                "line_type": line_type,
                "amount": q2(to_decimal(line.get("amount"))),
                "notes": str(line.get("notes") or "").strip(),
            }
        )

    return {
        "provider_name": str(parsed.get("provider_name") or "Unknown Provider").strip(),
        "statement_date": parsed.get("statement_date") or None,
        "due_date": parsed.get("due_date") or None,
        "total_amount": q2(to_decimal(parsed.get("total_amount"))),
        "summary": str(parsed.get("summary") or "").strip(),
        "lines": lines_out,
    }


def _parse_month_start(month_str: str | None) -> date:
    if month_str:
        m = re.match(r"^(\d{4})-(\d{2})", month_str.strip())
        if m:
            year, mon = int(m.group(1)), int(m.group(2))
            if 1 <= mon <= 12:
                return date(year, mon, 1)
    return date.today().replace(day=1)


async def build_financial_context_snapshot(
    conn: Any,
    budget_month: str | None = None,
) -> dict[str, Any]:
    """Build a compact, penny-accurate household financial snapshot from PostgreSQL."""
    month_start = _parse_month_start(budget_month)
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT id, code, name, account_type, current_balance, credit_limit, interest_rate,
                   is_asset, include_in_net_worth
            FROM fin.accounts
            WHERE is_active = TRUE
            ORDER BY account_type, name
            """
        )
        accounts = await cur.fetchall()

        assets = Decimal("0")
        liabilities = Decimal("0")
        for a in accounts:
            if not a["include_in_net_worth"]:
                continue
            bal = to_decimal(a["current_balance"])
            if a["is_asset"]:
                assets += bal
            else:
                liabilities += abs(bal)

        await cur.execute(
            """
            SELECT b.id, b.name, b.cadence, b.due_day,
                   COALESCE(o.expected_amount, b.expected_amount) AS expected_amount,
                   o.actual_amount, COALESCE(o.is_paid, FALSE) AS is_paid, b.account_label
            FROM fin.recurring_bills b
            LEFT JOIN fin.recurring_bill_occurrences o
              ON o.recurring_bill_id = b.id AND o.budget_month = %s
            WHERE b.is_active = TRUE
            ORDER BY b.sort_order ASC, b.id ASC
            """,
            (month_start,),
        )
        bills = await cur.fetchall()
        monthly_bills = [b for b in bills if b["cadence"] == "monthly"]
        annual_bills = [b for b in bills if b["cadence"] == "annual"]
        outgoing_summary = compute_monthly_outgoing_summary(monthly_bills, annual_bills)

        await cur.execute(
            """
            SELECT id, name, group_name, kind, monthly_target, rollover_enabled
            FROM fin.categories
            WHERE is_active = TRUE
            ORDER BY sort_order ASC, name ASC
            """
        )
        categories = await cur.fetchall()

        await cur.execute(
            """
            SELECT COALESCE(c.name, 'Uncategorized') AS category_name,
                   SUM(ABS(t.amount)) AS spent
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            LEFT JOIN fin.categories c ON c.id = t.category_id
            WHERE a.is_active = TRUE
              AND t.is_transfer = FALSE
              AND t.amount < 0
              AND t.posted_date >= %s
              AND t.posted_date < (%s + INTERVAL '1 month')
            GROUP BY 1
            ORDER BY 2 DESC
            LIMIT 12
            """,
            (month_start, month_start),
        )
        top_categories = await cur.fetchall()

        await cur.execute(
            """
            SELECT t.id, t.posted_date, t.amount, t.merchant_name,
                   COALESCE(c.name, 'Uncategorized') AS category,
                   a.code AS account_code, t.is_transfer
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            LEFT JOIN fin.categories c ON c.id = t.category_id
            WHERE a.is_active = TRUE
            ORDER BY t.posted_date DESC, t.id DESC
            LIMIT 25
            """
        )
        recent_txs = await cur.fetchall()

        await cur.execute(
            """
            SELECT r.receipt_date, r.merchant_name, ri.normalized_name, ri.quantity, ri.unit, ri.line_total
            FROM fin.receipt_items ri
            JOIN fin.receipts r ON r.id = ri.receipt_id
            ORDER BY r.receipt_date DESC, ri.id DESC
            LIMIT 30
            """
        )
        recent_receipt_items = await cur.fetchall()

        await cur.execute(
            """
            SELECT kind, severity, title, body, estimated_monthly_savings, created_at
            FROM ops.ai_insights
            WHERE is_dismissed = FALSE
            ORDER BY created_at DESC
            LIMIT 10
            """
        )
        recent_insights = await cur.fetchall()

        await cur.execute(
            """
            SELECT id, name, is_baseline, monthly_net_income, annual_bonuses,
                   personal_draws_monthly, retirement_current_balance,
                   retirement_monthly_contrib, retirement_years, retirement_return_rate
            FROM fin.budget_scenarios
            ORDER BY is_baseline DESC, id ASC
            LIMIT 8
            """
        )
        scenarios = await cur.fetchall()

    return {
        "as_of_date": date.today().isoformat(),
        "budget_month": month_start.isoformat(),
        "net_worth": {
            "total_assets": q2(assets),
            "total_liabilities": q2(liabilities),
            "net_worth": q2(assets - liabilities),
        },
        "accounts": accounts,
        "recurring_bills": bills,
        "monthly_outgoing_summary": outgoing_summary,
        "categories": categories,
        "top_categories_mtd": top_categories,
        "recent_transactions": recent_txs,
        "recent_receipt_items": recent_receipt_items,
        "active_alerts_and_insights": recent_insights,
        "scenarios": scenarios,
    }


GEMINI_UI_TOOLS: list[dict[str, Any]] = [
    {
        "functionDeclarations": [
            {
                "name": "update_account",
                "description": (
                    "Rename or edit an existing account in the household ledger (name, short code like WF-J or WF-CC, "
                    "account_type, interest_rate APR, credit_limit, include_in_net_worth, notes, or archive via is_active=false). "
                    "Automatically updates linked recurring bills' account_label when code changes."
                ),
                "parameters": {
                    "type": "OBJECT",
                    "properties": {
                        "account_id": {"type": "INTEGER", "description": "Numeric ID of the account from the snapshot."},
                        "current_code": {"type": "STRING", "description": "Existing short code if account_id is unknown."},
                        "current_name": {"type": "STRING", "description": "Existing account name (partial match allowed) if account_id is unknown."},
                        "name": {"type": "STRING", "description": "New human-friendly account name."},
                        "code": {"type": "STRING", "description": "New short code (uppercase, e.g. WF-J, WF-CC, FID-401K)."},
                        "account_type": {
                            "type": "STRING",
                            "enum": [
                                "checking", "savings", "credit_card", "investment",
                                "retirement", "mortgage", "loan", "cash", "other",
                            ],
                        },
                        "interest_rate": {"type": "NUMBER", "description": "Annual interest rate (e.g. 6.25 for 6.25% or 0.0625)."},
                        "credit_limit": {"type": "NUMBER", "description": "Credit limit in dollars."},
                        "include_in_net_worth": {"type": "BOOLEAN"},
                        "is_active": {"type": "BOOLEAN", "description": "Set false to archive/hide the account."},
                        "notes": {"type": "STRING"},
                    },
                },
            },
            {
                "name": "upsert_recurring_bill",
                "description": "Create a new recurring monthly/annual bill or update an existing one by bill_id or name.",
                "parameters": {
                    "type": "OBJECT",
                    "properties": {
                        "bill_id": {"type": "INTEGER", "description": "Existing bill ID if updating."},
                        "name": {"type": "STRING", "description": "Bill name (e.g. Sparklight Internet, Idaho Power)."},
                        "expected_amount": {"type": "NUMBER", "description": "Expected amount per occurrence in dollars."},
                        "cadence": {"type": "STRING", "enum": ["monthly", "annual", "quarterly", "semi_annual", "weekly"]},
                        "due_day": {"type": "INTEGER", "description": "Day of month due (1-31)."},
                        "account_label": {"type": "STRING", "description": "Account code that pays this bill (e.g. WF-J, WF-CC)."},
                        "is_active": {"type": "BOOLEAN", "description": "Set false to deactivate/remove the bill."},
                        "notes": {"type": "STRING"},
                    },
                    "required": ["name"],
                },
            },
            {
                "name": "set_bill_paid",
                "description": "Mark a recurring bill as paid or unpaid for a given budget month (YYYY-MM).",
                "parameters": {
                    "type": "OBJECT",
                    "properties": {
                        "bill_id": {"type": "INTEGER", "description": "Recurring bill ID."},
                        "bill_name": {"type": "STRING", "description": "Bill name if bill_id is unknown."},
                        "month": {"type": "STRING", "description": "Budget month in YYYY-MM format (defaults to viewing month)."},
                        "is_paid": {"type": "BOOLEAN", "description": "True to mark paid, false to mark unpaid."},
                        "actual_amount": {"type": "NUMBER", "description": "Optional actual amount paid in dollars."},
                    },
                    "required": ["is_paid"],
                },
            },
            {
                "name": "update_transaction",
                "description": "Update a transaction's category, merchant display name, transfer flag, or notes.",
                "parameters": {
                    "type": "OBJECT",
                    "properties": {
                        "transaction_id": {"type": "INTEGER", "description": "Transaction ID from the snapshot."},
                        "category_name": {"type": "STRING", "description": "Target category name from fin.categories."},
                        "merchant_name": {"type": "STRING", "description": "Cleaned merchant name."},
                        "is_transfer": {"type": "BOOLEAN", "description": "True to exclude as internal transfer/card payment."},
                        "notes": {"type": "STRING"},
                    },
                    "required": ["transaction_id"],
                },
            },
            {
                "name": "create_categorization_rule",
                "description": (
                    "Create an automatic categorization rule for matching merchants/descriptions and apply it "
                    "immediately to uncategorized transactions."
                ),
                "parameters": {
                    "type": "OBJECT",
                    "properties": {
                        "name": {"type": "STRING", "description": "Short descriptive rule name."},
                        "match_pattern": {"type": "STRING", "description": "Case-insensitive regex or substring to match (e.g. 'COSTCO|WINCO')."},
                        "category_name": {"type": "STRING", "description": "Category name to assign."},
                        "match_field": {"type": "STRING", "enum": ["any", "merchant", "description"]},
                        "set_merchant_name": {"type": "STRING", "description": "Optional clean merchant label to normalize to."},
                        "mark_transfer": {"type": "BOOLEAN", "description": "True if matches should be flagged as transfers."},
                    },
                    "required": ["name", "match_pattern", "category_name"],
                },
            },
            {
                "name": "update_category_target",
                "description": "Set or update the monthly spending target or rollover setting for a budget category.",
                "parameters": {
                    "type": "OBJECT",
                    "properties": {
                        "category_name": {"type": "STRING", "description": "Exact or partial category name."},
                        "monthly_target": {"type": "NUMBER", "description": "Monthly budget target in dollars."},
                        "rollover_enabled": {"type": "BOOLEAN", "description": "Enable/disable rollover for this category."},
                    },
                    "required": ["category_name"],
                },
            },
            {
                "name": "create_scenario",
                "description": "Create a new What-If budget scenario, optionally cloning line items from an existing scenario.",
                "parameters": {
                    "type": "OBJECT",
                    "properties": {
                        "name": {"type": "STRING", "description": "Unique name for the new scenario."},
                        "description": {"type": "STRING"},
                        "clone_from_name": {"type": "STRING", "description": "Optional existing scenario name to copy line items and defaults from."},
                        "monthly_net_income": {"type": "NUMBER"},
                        "annual_bonuses": {"type": "NUMBER"},
                        "personal_draws_monthly": {"type": "NUMBER"},
                        "retirement_current_balance": {"type": "NUMBER"},
                        "retirement_monthly_contrib": {"type": "NUMBER"},
                        "retirement_years": {"type": "INTEGER"},
                        "retirement_return_rate": {"type": "NUMBER", "description": "Annual return rate (e.g. 8 for 8% or 0.08)."},
                    },
                    "required": ["name"],
                },
            },
        ]
    }
]

VALID_ACCOUNT_TYPES = frozenset(
    {"checking", "savings", "credit_card", "investment", "retirement", "mortgage", "loan", "cash", "other"}
)
LIABILITY_ACCOUNT_TYPES = frozenset({"credit_card", "mortgage", "loan"})
VALID_BILL_CADENCES = frozenset({"monthly", "annual", "quarterly", "semi_annual", "weekly"})


def _normalize_rate(val: Any) -> Decimal | None:
    if val is None or val == "":
        return None
    dec = to_decimal(val)
    if dec > Decimal("1"):
        dec = dec / Decimal("100")
    return dec.quantize(Decimal("0.0001"))


async def _execute_gemini_tool(
    conn: Any,
    tool_name: str,
    args: dict[str, Any],
    *,
    default_month: date,
) -> tuple[dict[str, Any], str]:
    """Execute a validated Gemini UI write tool against PostgreSQL.

    Returns ``(result_dict, human_summary)``. Never raises on DB errors (rolls back and returns ok=False).
    """
    try:
        async with conn.cursor() as cur:
            if tool_name == "update_account":
                acct = None
                if args.get("account_id") is not None:
                    await cur.execute("SELECT * FROM fin.accounts WHERE id = %s", (int(args["account_id"]),))
                    acct = await cur.fetchone()
                if not acct and args.get("current_code"):
                    await cur.execute(
                        "SELECT * FROM fin.accounts WHERE UPPER(code) = UPPER(%s) LIMIT 1",
                        (str(args["current_code"]).strip(),),
                    )
                    acct = await cur.fetchone()
                if not acct and args.get("current_name"):
                    await cur.execute(
                        "SELECT * FROM fin.accounts WHERE name ILIKE %s ORDER BY is_active DESC, id ASC LIMIT 1",
                        (f"%{str(args['current_name']).strip()}%",),
                    )
                    acct = await cur.fetchone()
                if not acct:
                    return {"ok": False, "error": "Account not found."}, "Account not found"

                updates: dict[str, Any] = {}
                if args.get("name"):
                    updates["name"] = str(args["name"]).strip()[:120]
                if args.get("code"):
                    updates["code"] = str(args["code"]).strip().upper()[:40]
                if args.get("account_type") in VALID_ACCOUNT_TYPES:
                    updates["account_type"] = str(args["account_type"])
                    updates["is_asset"] = updates["account_type"] not in LIABILITY_ACCOUNT_TYPES
                if args.get("interest_rate") is not None:
                    updates["interest_rate"] = _normalize_rate(args["interest_rate"])
                if args.get("credit_limit") is not None:
                    updates["credit_limit"] = q2(to_decimal(args["credit_limit"]))
                if args.get("include_in_net_worth") is not None:
                    updates["include_in_net_worth"] = bool(args["include_in_net_worth"])
                if args.get("is_active") is not None:
                    updates["is_active"] = bool(args["is_active"])
                if args.get("notes") is not None:
                    updates["notes"] = str(args["notes"]).strip()[:500]

                if not updates:
                    return {"ok": False, "error": "No valid account fields provided."}, "No account changes"

                clauses = [f"{col} = %s" for col in updates] + ["updated_at = NOW()"]
                await cur.execute(
                    f"UPDATE fin.accounts SET {', '.join(clauses)} WHERE id = %s RETURNING id, code, name, account_type, is_active",  # noqa: S608
                    [*updates.values(), int(acct["id"])],
                )
                updated = await cur.fetchone()
                if "code" in updates:
                    await cur.execute(
                        "UPDATE fin.recurring_bills SET account_label = %s, updated_at = NOW() WHERE account_id = %s",
                        (updates["code"], int(acct["id"])),
                    )
                    await cur.execute(
                        "UPDATE fin.autopay_directory SET account_label = %s, updated_at = NOW() WHERE account_id = %s",
                        (updates["code"], int(acct["id"])),
                    )
                await conn.commit()
                summary = f"Updated account {updated['code']} ({updated['name']})"
                if updates.get("is_active") is False:
                    summary = f"Archived account {updated['code']} ({updated['name']})"
                return {
                    "ok": True,
                    "account": {k: str(v) if isinstance(v, Decimal) else v for k, v in dict(updated).items()},
                }, summary

            if tool_name == "upsert_recurring_bill":
                bill_name = str(args.get("name") or "").strip()[:140]
                if not bill_name:
                    return {"ok": False, "error": "Bill name is required."}, "Missing bill name"

                existing = None
                if args.get("bill_id") is not None:
                    await cur.execute("SELECT * FROM fin.recurring_bills WHERE id = %s", (int(args["bill_id"]),))
                    existing = await cur.fetchone()
                if not existing:
                    await cur.execute(
                        "SELECT * FROM fin.recurring_bills WHERE LOWER(name) = LOWER(%s) LIMIT 1",
                        (bill_name,),
                    )
                    existing = await cur.fetchone()

                acct_label = str(args.get("account_label") or (existing["account_label"] if existing else "")).strip().upper()
                account_id = existing["account_id"] if existing else None
                if acct_label:
                    await cur.execute(
                        "SELECT id FROM fin.accounts WHERE UPPER(code) = %s AND is_active = TRUE LIMIT 1",
                        (acct_label,),
                    )
                    arow = await cur.fetchone()
                    if arow:
                        account_id = int(arow["id"])

                raw_cadence = str(args.get("cadence") or (existing["cadence"] if existing else "monthly")).strip().lower()
                cadence = raw_cadence if raw_cadence in VALID_BILL_CADENCES else "monthly"
                due_day = args.get("due_day")
                if due_day is not None:
                    due_day = max(1, min(31, int(due_day)))
                elif existing:
                    due_day = existing["due_day"]

                expected_amt = (
                    q2(to_decimal(args["expected_amount"]))
                    if args.get("expected_amount") is not None
                    else (to_decimal(existing["expected_amount"]) if existing else Decimal("0.00"))
                )
                is_active = bool(args["is_active"]) if args.get("is_active") is not None else True
                notes = str(args["notes"]).strip() if args.get("notes") is not None else (existing["notes"] if existing else "")

                if existing:
                    await cur.execute(
                        """
                        UPDATE fin.recurring_bills
                        SET name = %s, cadence = %s, expected_amount = %s, due_day = %s,
                            account_id = %s, account_label = %s, is_active = %s, notes = %s, updated_at = NOW()
                        WHERE id = %s
                        RETURNING id, name, cadence, expected_amount, due_day, account_label, is_active
                        """,
                        (bill_name, cadence, expected_amt, due_day, account_id, acct_label, is_active, notes, int(existing["id"])),
                    )
                    row = await cur.fetchone()
                    await conn.commit()
                    summary = f"Updated bill {row['name']} (${q2(to_decimal(row['expected_amount']))}/{row['cadence']})"
                else:
                    await cur.execute(
                        """
                        INSERT INTO fin.recurring_bills (
                            name, cadence, expected_amount, due_day, account_id, account_label, is_active, notes
                        )
                        VALUES (%s, %s, %s, %s, %s, %s, %s, %s)
                        RETURNING id, name, cadence, expected_amount, due_day, account_label, is_active
                        """,
                        (bill_name, cadence, expected_amt, due_day, account_id, acct_label, is_active, notes),
                    )
                    row = await cur.fetchone()
                    await conn.commit()
                    summary = f"Added bill {row['name']} (${q2(to_decimal(row['expected_amount']))}/{row['cadence']})"
                return {
                    "ok": True,
                    "bill": {k: str(v) if isinstance(v, Decimal) else v for k, v in dict(row).items()},
                }, summary

            if tool_name == "set_bill_paid":
                bill = None
                if args.get("bill_id") is not None:
                    await cur.execute("SELECT * FROM fin.recurring_bills WHERE id = %s", (int(args["bill_id"]),))
                    bill = await cur.fetchone()
                if not bill and args.get("bill_name"):
                    await cur.execute(
                        "SELECT * FROM fin.recurring_bills WHERE name ILIKE %s AND is_active = TRUE ORDER BY id ASC LIMIT 1",
                        (f"%{str(args['bill_name']).strip()}%",),
                    )
                    bill = await cur.fetchone()
                if not bill:
                    return {"ok": False, "error": "Recurring bill not found."}, "Bill not found"

                bmonth = _parse_month_start(args.get("month")) if args.get("month") else default_month
                is_paid = bool(args.get("is_paid", True))
                expected = q2(to_decimal(bill["expected_amount"]))
                actual = (
                    q2(to_decimal(args["actual_amount"]))
                    if args.get("actual_amount") is not None
                    else (expected if is_paid else None)
                )
                paid_date = date.today() if is_paid else None
                await cur.execute(
                    """
                    INSERT INTO fin.recurring_bill_occurrences (
                        recurring_bill_id, budget_month, expected_amount, actual_amount, is_paid, paid_date
                    )
                    VALUES (%s, %s, %s, %s, %s, %s)
                    ON CONFLICT (recurring_bill_id, budget_month)
                    DO UPDATE SET
                        is_paid = EXCLUDED.is_paid,
                        actual_amount = COALESCE(EXCLUDED.actual_amount, fin.recurring_bill_occurrences.actual_amount),
                        paid_date = EXCLUDED.paid_date,
                        updated_at = NOW()
                    RETURNING recurring_bill_id, budget_month, expected_amount, actual_amount, is_paid
                    """,
                    (int(bill["id"]), bmonth, expected, actual, is_paid, paid_date),
                )
                occ = await cur.fetchone()
                await conn.commit()
                status_word = "paid" if is_paid else "unpaid"
                summary = f"Marked {bill['name']} {status_word} for {bmonth.strftime('%Y-%m')}"
                return {
                    "ok": True,
                    "bill_name": bill["name"],
                    "month": bmonth.strftime("%Y-%m"),
                    "is_paid": bool(occ["is_paid"]),
                    "actual_amount": str(occ["actual_amount"]) if occ["actual_amount"] is not None else None,
                }, summary

            if tool_name == "update_transaction":
                tx_id = int(args["transaction_id"])
                updates = {}
                if args.get("category_name"):
                    cat_name = str(args["category_name"]).strip()
                    await cur.execute(
                        "SELECT id, name FROM fin.categories WHERE LOWER(name) = LOWER(%s) OR name ILIKE %s ORDER BY (LOWER(name) = LOWER(%s)) DESC LIMIT 1",
                        (cat_name, f"%{cat_name}%", cat_name),
                    )
                    crow = await cur.fetchone()
                    if not crow:
                        return {"ok": False, "error": f"Category '{cat_name}' not found."}, f"Category '{cat_name}' not found"
                    updates["category_id"] = int(crow["id"])
                if args.get("merchant_name") is not None:
                    updates["merchant_name"] = str(args["merchant_name"]).strip()[:140]
                if args.get("is_transfer") is not None:
                    updates["is_transfer"] = bool(args["is_transfer"])
                if args.get("notes") is not None:
                    updates["notes"] = str(args["notes"]).strip()[:500]
                if not updates:
                    return {"ok": False, "error": "No transaction fields provided."}, "No transaction changes"

                clauses = [f"{col} = %s" for col in updates] + ["updated_at = NOW()"]
                await cur.execute(
                    f"UPDATE fin.transactions SET {', '.join(clauses)} WHERE id = %s RETURNING id, merchant_name, amount, is_transfer",  # noqa: S608
                    [*updates.values(), tx_id],
                )
                tx = await cur.fetchone()
                if not tx:
                    return {"ok": False, "error": f"Transaction {tx_id} not found."}, f"Transaction #{tx_id} not found"
                await conn.commit()
                summary = f"Updated transaction #{tx['id']} ({tx['merchant_name']})"
                return {
                    "ok": True,
                    "transaction": {k: str(v) if isinstance(v, Decimal) else v for k, v in dict(tx).items()},
                }, summary

            if tool_name == "create_categorization_rule":
                from budget.services.reconciler import apply_categorization_rules

                cat_name = str(args.get("category_name") or "").strip()
                await cur.execute(
                    "SELECT id, name FROM fin.categories WHERE LOWER(name) = LOWER(%s) OR name ILIKE %s ORDER BY (LOWER(name) = LOWER(%s)) DESC LIMIT 1",
                    (cat_name, f"%{cat_name}%", cat_name),
                )
                crow = await cur.fetchone()
                if not crow:
                    return {"ok": False, "error": f"Category '{cat_name}' not found."}, f"Category '{cat_name}' not found"

                match_field = str(args.get("match_field") or "any").strip().lower()
                if match_field not in ("any", "merchant", "description"):
                    match_field = "any"
                rule_name = str(args.get("name") or "").strip()[:120]
                pattern = str(args.get("match_pattern") or "").strip()[:200]
                if not rule_name or not pattern:
                    return {"ok": False, "error": "Rule name and match_pattern are required."}, "Missing rule fields"

                await cur.execute(
                    """
                    INSERT INTO fin.categorization_rules (
                        name, match_pattern, match_field, category_id, set_merchant_name, mark_transfer, priority
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, 50)
                    RETURNING id, name, match_pattern
                    """,
                    (
                        rule_name,
                        pattern,
                        match_field,
                        int(crow["id"]),
                        str(args["set_merchant_name"]).strip()[:120] if args.get("set_merchant_name") else None,
                        bool(args.get("mark_transfer", False)),
                    ),
                )
                rule = await cur.fetchone()
                applied_count = await apply_categorization_rules(conn)
                await conn.commit()
                summary = f"Created rule '{rule['name']}' → {crow['name']} ({applied_count} txns updated)"
                return {
                    "ok": True,
                    "rule_id": int(rule["id"]),
                    "category_name": crow["name"],
                    "transactions_updated": int(applied_count),
                }, summary

            if tool_name == "update_category_target":
                cat_name = str(args.get("category_name") or "").strip()
                await cur.execute(
                    "SELECT id, name FROM fin.categories WHERE LOWER(name) = LOWER(%s) OR name ILIKE %s ORDER BY (LOWER(name) = LOWER(%s)) DESC LIMIT 1",
                    (cat_name, f"%{cat_name}%", cat_name),
                )
                crow = await cur.fetchone()
                if not crow:
                    return {"ok": False, "error": f"Category '{cat_name}' not found."}, f"Category '{cat_name}' not found"

                updates = {}
                if args.get("monthly_target") is not None:
                    updates["monthly_target"] = q2(to_decimal(args["monthly_target"]))
                if args.get("rollover_enabled") is not None:
                    updates["rollover_enabled"] = bool(args["rollover_enabled"])
                if not updates:
                    return {"ok": False, "error": "Specify monthly_target or rollover_enabled."}, "No category changes"

                clauses = [f"{col} = %s" for col in updates]
                await cur.execute(
                    f"UPDATE fin.categories SET {', '.join(clauses)} WHERE id = %s RETURNING id, name, monthly_target, rollover_enabled",  # noqa: S608
                    [*updates.values(), int(crow["id"])],
                )
                updated = await cur.fetchone()
                await conn.commit()
                summary = f"Set {updated['name']} target to ${q2(to_decimal(updated['monthly_target']))}/mo"
                return {
                    "ok": True,
                    "category": {k: str(v) if isinstance(v, Decimal) else v for k, v in dict(updated).items()},
                }, summary

            if tool_name == "create_scenario":
                sc_name = str(args.get("name") or "").strip()[:120]
                if not sc_name:
                    return {"ok": False, "error": "Scenario name is required."}, "Missing scenario name"

                src = None
                if args.get("clone_from_name"):
                    await cur.execute(
                        "SELECT * FROM fin.budget_scenarios WHERE name ILIKE %s ORDER BY is_baseline DESC LIMIT 1",
                        (f"%{str(args['clone_from_name']).strip()}%",),
                    )
                    src = await cur.fetchone()

                def _pick(key: str, default: Any) -> Any:
                    if args.get(key) is not None:
                        return args[key]
                    if src is not None and src.get(key) is not None:
                        return src[key]
                    return default

                ret_rate = (
                    _normalize_rate(args["retirement_return_rate"])
                    if args.get("retirement_return_rate") is not None
                    else (to_decimal(src["retirement_return_rate"]) if src else Decimal("0.0800"))
                )
                await cur.execute(
                    """
                    INSERT INTO fin.budget_scenarios (
                        name, description, is_baseline, monthly_net_income, annual_bonuses,
                        personal_draws_monthly, retirement_current_balance, retirement_monthly_contrib,
                        retirement_years, retirement_return_rate
                    )
                    VALUES (%s, %s, FALSE, %s, %s, %s, %s, %s, %s, %s)
                    RETURNING id, name, monthly_net_income
                    """,
                    (
                        sc_name,
                        str(_pick("description", "")).strip(),
                        q2(to_decimal(_pick("monthly_net_income", 0))),
                        q2(to_decimal(_pick("annual_bonuses", 0))),
                        q2(to_decimal(_pick("personal_draws_monthly", 0))),
                        q2(to_decimal(_pick("retirement_current_balance", 0))),
                        q2(to_decimal(_pick("retirement_monthly_contrib", 0))),
                        int(_pick("retirement_years", 20)),
                        ret_rate,
                    ),
                )
                created = await cur.fetchone()
                if src:
                    await cur.execute(
                        """
                        INSERT INTO fin.scenario_items (scenario_id, name, cadence, amount, account_label, category_name, notes)
                        SELECT %s, name, cadence, amount, account_label, category_name, notes
                        FROM fin.scenario_items
                        WHERE scenario_id = %s
                        """,
                        (int(created["id"]), int(src["id"])),
                    )
                await conn.commit()
                summary = f"Created scenario '{created['name']}'"
                return {
                    "ok": True,
                    "scenario": {k: str(v) if isinstance(v, Decimal) else v for k, v in dict(created).items()},
                }, summary

        return {"ok": False, "error": f"Unknown tool: {tool_name}"}, f"Unknown tool {tool_name}"
    except Exception as exc:  # noqa: BLE001
        try:
            await conn.rollback()
        except Exception:  # noqa: BLE001
            return {"ok": False, "error": str(exc)}, f"{tool_name} failed: {exc}"
        return {"ok": False, "error": str(exc)}, f"{tool_name} failed: {exc}"


async def chat_financial_advisor(
    conn: Any | None,
    api_key: str,
    model: str,
    user_message: str,
    history: list[dict[str, Any]],
    context_snapshot: dict[str, Any],
    *,
    current_page: str = "/",
    budget_month: str | None = None,
    allow_actions: bool = True,
    http_client: httpx.AsyncClient | None = None,
) -> dict[str, Any]:
    """Answer household financial questions accurately to the penny and execute user-requested UI updates."""
    snapshot = context_snapshot
    if not snapshot and conn is not None:
        snapshot = await build_financial_context_snapshot(conn, budget_month=budget_month)

    default_month = _parse_month_start(budget_month or (snapshot.get("budget_month") if isinstance(snapshot, dict) else None))
    snapshot_json = json.dumps(snapshot, default=str, separators=(",", ":"))
    tools_enabled = bool(allow_actions and conn is not None)

    action_instructions = (
        "\n\nACTION CAPABILITIES:\n"
        "You have live write tools to update the app directly when the user asks you to make changes "
        "(rename/edit/archive accounts, add/edit recurring bills, mark bills paid/unpaid, recategorize "
        "transactions, create categorization rules, change category monthly targets, or create What-If scenarios). "
        "Only call a write tool when the user asks or clearly confirms a change — never mutate data for pure "
        "questions or analysis. After calling tool(s), clearly summarize the exact change(s) you made."
        if tools_enabled
        else ""
    )

    system_prompt = (
        "You are a sharp, trustworthy Household CFO and personal finance advisor embedded directly in this family's "
        "budget app. Base every dollar figure strictly on the live financial snapshot JSON provided below — never "
        "invent balances, bills, or transactions. Be concise, penny-accurate, and proactive with concrete savings "
        "opportunities (bill creep, subscription bloat, debt payoff acceleration, account cash-flow coverage, and "
        "receipt unit-price trends). Format dollar amounts clearly.\n"
        f"CURRENT_UI_PAGE: {current_page or '/'}\n"
        f"SELECTED_BUDGET_MONTH: {default_month.strftime('%Y-%m')}"
        f"{action_instructions}\n\n"
        f"LIVE_FINANCIAL_SNAPSHOT_JSON:\n{snapshot_json}"
    )

    contents: list[dict[str, Any]] = []
    for msg in history or []:
        if not isinstance(msg, dict):
            continue
        raw_role = str(msg.get("role") or "user").strip().lower()
        role = "model" if raw_role in ("assistant", "model") else "user"
        text = str(msg.get("content") or msg.get("text") or "").strip()
        if not text:
            continue
        # Gemini generateContent requires contents to begin with a 'user' turn
        if not contents and role != "user":
            continue
        if contents and contents[-1]["role"] == role:
            contents[-1]["parts"].append({"text": text})
        else:
            contents.append({"role": role, "parts": [{"text": text}]})

    user_text = user_message.strip()
    if contents and contents[-1]["role"] == "user":
        contents[-1]["parts"].append({"text": user_text})
    else:
        contents.append({"role": "user", "parts": [{"text": user_text}]})

    actions_taken: list[dict[str, Any]] = []
    last_usage: dict[str, Any] = {}
    reply_text = ""

    max_rounds = 5 if tools_enabled else 1
    for _round in range(max_rounds):
        model_content, usage = await _call_gemini_raw(
            api_key=api_key,
            model=model,
            contents=contents,
            system_instruction=system_prompt,
            temperature=0.25,
            tools=GEMINI_UI_TOOLS if tools_enabled else None,
            http_client=http_client,
        )
        last_usage = usage
        parts = model_content.get("parts") or []
        fn_calls = [p["functionCall"] for p in parts if isinstance(p, dict) and isinstance(p.get("functionCall"), dict)]

        if fn_calls and tools_enabled and conn is not None:
            # Preserve exact model turn (including any Gemini 3.x thoughtSignature)
            contents.append(model_content)
            response_parts: list[dict[str, Any]] = []
            for call in fn_calls:
                fname = str(call.get("name") or "")
                fargs = call.get("args") if isinstance(call.get("args"), dict) else {}
                res_dict, summary = await _execute_gemini_tool(conn, fname, fargs, default_month=default_month)
                actions_taken.append({"tool": fname, "summary": summary, "ok": bool(res_dict.get("ok"))})
                response_parts.append(
                    {
                        "functionResponse": {
                            "name": fname,
                            "response": res_dict,
                        }
                    }
                )
            contents.append({"role": "user", "parts": response_parts})
            continue

        text_chunks = [str(p.get("text")) for p in parts if isinstance(p, dict) and p.get("text") is not None]
        reply_text = "\n".join(text_chunks).strip()
        break

    if not reply_text:
        if actions_taken:
            reply_text = "Done! " + "; ".join(a["summary"] for a in actions_taken) + "."
        else:
            raise GeminiError("Gemini returned an empty text response.")

    return {
        "reply": reply_text,
        "model": model,
        "usage": last_usage,
        "actions_taken": actions_taken,
        "mutated": any(a["ok"] for a in actions_taken),
    }


async def generate_ai_insights(
    conn: Any | None,
    api_key: str,
    model: str,
    context_snapshot: dict[str, Any],
    http_client: httpx.AsyncClient | None = None,
) -> list[dict[str, Any]]:
    """Generate 3-6 structured financial insights via Gemini and persist them to ``ops.ai_insights``."""
    snapshot = context_snapshot
    if not snapshot and conn is not None:
        snapshot = await build_financial_context_snapshot(conn)

    snapshot_json = json.dumps(snapshot, default=str, separators=(",", ":"))
    prompt = (
        "Analyze the household financial snapshot JSON below and return a JSON array of 3 to 6 "
        "high-value, concrete financial insights covering spending leaks, bill creep, subscription "
        "overlaps, cash-flow coverage per account, and receipt item unit-price trends.\n"
        "Each element MUST be an object with EXACTLY these keys:\n"
        "{\n"
        '  "kind": "savings | bill_creep | subscription | anomaly | unit_price | monthly_digest | general",\n'
        '  "severity": "info | tip | warning | alert",\n'
        '  "title": "short actionable headline",\n'
        '  "body": "specific 2-3 sentence analysis citing exact numbers from the snapshot",\n'
        '  "estimated_monthly_savings": number or null\n'
        "}\n"
        "Return ONLY a valid JSON array.\n\n"
        f"LIVE_FINANCIAL_SNAPSHOT_JSON:\n{snapshot_json}"
    )

    raw_text, _ = await _call_gemini_generate(
        api_key=api_key,
        model=model,
        contents=[{"role": "user", "parts": [{"text": prompt}]}],
        response_mime_type="application/json",
        temperature=0.25,
        http_client=http_client,
    )
    parsed = _parse_json_object(raw_text)
    if isinstance(parsed, dict) and isinstance(parsed.get("insights"), list):
        raw_list = parsed["insights"]
    elif isinstance(parsed, list):
        raw_list = parsed
    else:
        raise GeminiError("Gemini insights output was not a JSON array.")

    saved_insights: list[dict[str, Any]] = []
    clean_items: list[dict[str, Any]] = []
    for item in raw_list[:6]:
        if not isinstance(item, dict):
            continue
        title = str(item.get("title") or "").strip()
        body = str(item.get("body") or "").strip()
        if not title or not body:
            continue
        raw_kind = str(item.get("kind") or "general").strip().lower()
        kind = raw_kind if raw_kind in VALID_INSIGHT_KINDS else "general"
        raw_sev = str(item.get("severity") or "info").strip().lower()
        severity = raw_sev if raw_sev in VALID_INSIGHT_SEVERITIES else "info"
        savings_raw = item.get("estimated_monthly_savings")
        est_savings = q2(to_decimal(savings_raw)) if savings_raw not in (None, "") else None
        clean_items.append(
            {
                "kind": kind,
                "severity": severity,
                "title": title[:200],
                "body": body,
                "estimated_monthly_savings": est_savings,
                "source": "gemini_api",
            }
        )

    if conn is not None and clean_items:
        async with conn.cursor() as cur:
            for ins in clean_items:
                meta = {"model": model}
                await cur.execute(
                    """
                    INSERT INTO ops.ai_insights (
                        kind, severity, title, body, estimated_monthly_savings, source, metadata
                    )
                    VALUES (%s, %s, %s, %s, %s, 'gemini_api', %s::jsonb)
                    RETURNING id, created_at
                    """,
                    (
                        ins["kind"],
                        ins["severity"],
                        ins["title"],
                        ins["body"],
                        ins["estimated_monthly_savings"],
                        json.dumps(meta),
                    ),
                )
                row = await cur.fetchone()
                saved_insights.append(
                    {
                        **ins,
                        "id": int(row["id"]),
                        "created_at": row["created_at"].isoformat() if row["created_at"] else None,
                    }
                )
        await conn.commit()
    else:
        saved_insights = clean_items

    return saved_insights
