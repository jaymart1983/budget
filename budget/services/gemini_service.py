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

    model = db_model or settings.gemini_model or "gemini-2.5-flash"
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
    if not api_key:
        raise GeminiError("Gemini API key is not configured.")
    clean_model = (model or "gemini-2.5-flash").strip().removeprefix("models/")
    url = f"{GEMINI_API_BASE}/{clean_model}:generateContent"

    payload: dict[str, Any] = {
        "contents": contents,
        "generationConfig": {"temperature": temperature},
    }
    if response_mime_type:
        payload["generationConfig"]["responseMimeType"] = response_mime_type
    if system_instruction:
        payload["systemInstruction"] = {"parts": [{"text": system_instruction}]}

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

    parts = (candidates[0].get("content") or {}).get("parts") or []
    text_chunks = [str(p.get("text")) for p in parts if isinstance(p, dict) and p.get("text") is not None]
    text_out = "\n".join(text_chunks).strip()
    if not text_out:
        raise GeminiError("Gemini returned an empty text response.")

    usage = body.get("usageMetadata") if isinstance(body.get("usageMetadata"), dict) else {}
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


async def build_financial_context_snapshot(conn: Any) -> dict[str, Any]:
    """Build a compact, penny-accurate household financial snapshot from PostgreSQL."""
    month_start = date.today().replace(day=1)
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT code, name, account_type, current_balance, is_asset, include_in_net_worth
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
            SELECT b.name, b.cadence, COALESCE(o.expected_amount, b.expected_amount) AS expected_amount,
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
            SELECT COALESCE(c.name, 'Uncategorized') AS category_name,
                   SUM(ABS(t.amount)) AS spent
            FROM fin.transactions t
            LEFT JOIN fin.categories c ON c.id = t.category_id
            WHERE t.is_transfer = FALSE
              AND t.amount < 0
              AND t.posted_date >= %s
            GROUP BY 1
            ORDER BY 2 DESC
            LIMIT 12
            """,
            (month_start,),
        )
        top_categories = await cur.fetchall()

        await cur.execute(
            """
            SELECT t.posted_date, t.amount, t.merchant_name, COALESCE(c.name, 'Uncategorized') AS category,
                   a.code AS account_code
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            LEFT JOIN fin.categories c ON c.id = t.category_id
            WHERE t.is_transfer = FALSE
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
            SELECT name, is_baseline, monthly_net_income, annual_bonuses,
                   retirement_current_balance, retirement_monthly_contrib,
                   retirement_years, retirement_return_rate
            FROM fin.budget_scenarios
            ORDER BY is_baseline DESC, id ASC
            LIMIT 5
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
        "monthly_outgoing_summary": outgoing_summary,
        "top_categories_mtd": top_categories,
        "recent_transactions": recent_txs,
        "recent_receipt_items": recent_receipt_items,
        "active_alerts_and_insights": recent_insights,
        "scenarios": scenarios,
    }


async def chat_financial_advisor(
    conn: Any | None,
    api_key: str,
    model: str,
    user_message: str,
    history: list[dict[str, Any]],
    context_snapshot: dict[str, Any],
    http_client: httpx.AsyncClient | None = None,
) -> dict[str, Any]:
    """Answer household financial questions accurately to the penny using live ledger context."""
    snapshot = context_snapshot
    if not snapshot and conn is not None:
        snapshot = await build_financial_context_snapshot(conn)

    snapshot_json = json.dumps(snapshot, default=str, separators=(",", ":"))
    system_prompt = (
        "You are a sharp, trustworthy Household CFO and personal finance advisor for this family. "
        "Base every dollar figure strictly on the live financial snapshot JSON provided below — never "
        "invent balances, bills, or transactions. Be concise, penny-accurate, and proactive with "
        "concrete savings opportunities (bill creep, subscription bloat, debt payoff acceleration, "
        "account cash-flow coverage, and receipt unit-price trends). Format dollar amounts clearly.\n\n"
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

    reply_text, usage = await _call_gemini_generate(
        api_key=api_key,
        model=model,
        contents=contents,
        system_instruction=system_prompt,
        temperature=0.3,
        http_client=http_client,
    )
    return {
        "reply": reply_text,
        "model": model,
        "usage": usage,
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
