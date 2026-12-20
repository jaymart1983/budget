"""Worker-only Gemini REST API engine for multimodal intake, valuations, budget, retirement, and tax AI."""

from __future__ import annotations

import base64
import hashlib
import json
import logging
import re
from datetime import date, timedelta
from decimal import Decimal
from typing import Any

import httpx

from budget.api import next_month_start, serialize_row, serialize_rows
from budget.config import Settings
from budget.services.calculators import q2, to_decimal
from budget.services.crypto import decrypt_secret
from budget.services.reconciler import match_receipt_to_transaction

log = logging.getLogger("budget.services.ai_worker")

DEFAULT_GEMINI_MODEL = "gemini-3.8-flash"
GEMINI_API_BASE = "https://generativelanguage.googleapis.com/v1beta/models"

_VALID_INTAKE_TYPES = frozenset({"paystub", "tax_form", "receipt", "bill_statement"})
_VALID_PAYSTUB_SECTIONS = frozenset({"earning", "pretax", "tax", "posttax", "employer"})
_VALID_TAX_FORM_TYPES = frozenset(
    {
        "W-2",
        "1099-INT",
        "1099-DIV",
        "1099-B",
        "1099-NEC",
        "1099-MISC",
        "1098",
        "1098-E",
        "1098-T",
        "5498-SA",
        "other",
    }
)
_VALID_BILL_LINE_TYPES = frozenset({"plan", "device", "tax_fee", "discount", "usage", "charge"})
_VALID_TAX_ADJUSTMENT_TYPES = frozenset(
    {
        "pretax_401k",
        "hsa_contrib",
        "state_529",
        "dependent_care_2441",
        "charitable",
        "mortgage_interest",
        "student_loan_interest",
        "other_deduction",
        "other_credit",
        "w4_extra_withholding",
    }
)
_VALID_SEVERITIES = frozenset({"info", "tip", "warning", "alert"})
_CODE_FENCE_RE = re.compile(r"^```(?:json)?\s*|\s*```$", re.IGNORECASE)


class GeminiWorkerError(RuntimeError):
    """Raised when Gemini configuration is missing or the API returns an unusable response."""


def _parse_optional_date(val: Any) -> date | None:
    if val is None or val == "":
        return None
    if isinstance(val, date):
        return val
    raw = str(val).strip()
    if not raw:
        return None
    # Handle ISO datetime strings by taking YYYY-MM-DD prefix
    if len(raw) >= 10 and raw[4:5] == "-" and raw[7:8] == "-":
        try:
            return date.fromisoformat(raw[:10])
        except ValueError:
            return None
    return None


def _parse_optional_decimal(val: Any) -> Decimal | None:
    if val is None or val == "":
        return None
    return q2(to_decimal(val))


def _strip_and_parse_json(text: str) -> Any:
    """Safely parse JSON from Gemini text output, stripping markdown fences if present."""
    cleaned = text.strip()
    if not cleaned:
        return None
    cleaned = _CODE_FENCE_RE.sub("", cleaned).strip()
    try:
        return json.loads(cleaned)
    except json.JSONDecodeError:
        pass

    # Fallback: locate the outermost JSON object or array
    for open_ch, close_ch in (("{", "}"), ("[", "]")):
        start = cleaned.find(open_ch)
        end = cleaned.rfind(close_ch)
        if start != -1 and end > start:
            try:
                return json.loads(cleaned[start : end + 1])
            except json.JSONDecodeError:
                continue
    return None


def _extract_citations(candidate: dict[str, Any]) -> list[dict[str, str]]:
    """Extract deduplicated web citations from Gemini groundingMetadata."""
    meta = candidate.get("groundingMetadata") or {}
    chunks = meta.get("groundingChunks") or []
    seen: set[str] = set()
    citations: list[dict[str, str]] = []
    for chunk in chunks:
        if not isinstance(chunk, dict):
            continue
        web = chunk.get("web")
        if not isinstance(web, dict):
            continue
        uri = str(web.get("uri") or "").strip()
        title = str(web.get("title") or "").strip()
        if not uri or uri in seen:
            continue
        seen.add(uri)
        citations.append({"title": title or uri, "uri": uri})
    return citations


async def resolve_gemini_config(conn: Any, settings: Settings) -> tuple[str, str]:
    """Return ``(api_key, model)`` from ``ops.kv_settings`` with env/default fallback."""
    api_key = ""
    model = ""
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
        key = str(row["key"])
        val = decrypt_secret(
            str(row["value_encrypted"] or ""),
            settings.effective_secret_key,
            is_secret=bool(row["is_secret"]),
        ).strip()
        if key == "gemini_api_key" and val:
            api_key = val
        elif key == "gemini_model" and val:
            model = val

    if not api_key:
        api_key = settings.gemini_api_key.strip()
    if not model:
        model = DEFAULT_GEMINI_MODEL
    return api_key, model


async def call_gemini(
    api_key: str,
    model: str,
    parts: list[dict[str, Any]],
    *,
    system_instruction: str = "",
    use_google_search: bool = False,
    json_mode: bool = True,
    timeout: float = 60.0,
) -> dict[str, Any]:
    """Call Gemini REST ``generateContent`` API and return text, parsed JSON, and grounding citations."""
    clean_key = (api_key or "").strip()
    if not clean_key:
        raise GeminiWorkerError("Gemini API key is not configured.")

    effective_model = (model or DEFAULT_GEMINI_MODEL).strip() or DEFAULT_GEMINI_MODEL
    url = f"{GEMINI_API_BASE}/{effective_model}:generateContent"

    gen_config: dict[str, Any] = {"temperature": 0.1}
    if json_mode and not use_google_search:
        gen_config["responseMimeType"] = "application/json"

    payload: dict[str, Any] = {
        "contents": [{"role": "user", "parts": parts}],
        "generationConfig": gen_config,
    }
    if system_instruction.strip():
        payload["systemInstruction"] = {"parts": [{"text": system_instruction.strip()}]}
    if use_google_search:
        payload["tools"] = [{"google_search": {}}]

    headers = {
        "x-goog-api-key": clean_key,
        "Content-Type": "application/json",
    }

    try:
        async with httpx.AsyncClient(timeout=timeout) as client:
            resp = await client.post(url, headers=headers, json=payload)
    except httpx.HTTPError as exc:
        raise GeminiWorkerError(f"Gemini request failed: {exc.__class__.__name__}") from exc

    if resp.status_code >= 400:
        err_detail = f"HTTP {resp.status_code}"
        try:
            err_body = resp.json()
            msg = (err_body.get("error") or {}).get("message")
            if msg:
                err_detail = f"HTTP {resp.status_code}: {msg}"
        except ValueError:
            pass
        raise GeminiWorkerError(f"Gemini API error ({err_detail})")

    try:
        data = resp.json()
    except ValueError as exc:
        raise GeminiWorkerError("Gemini API returned invalid JSON.") from exc

    candidates = data.get("candidates") or []
    if not candidates:
        block_reason = ((data.get("promptFeedback") or {}).get("blockReason")) or "no candidates returned"
        raise GeminiWorkerError(f"Gemini returned no content ({block_reason}).")

    first = candidates[0] if isinstance(candidates[0], dict) else {}
    content = first.get("content") or {}
    out_parts = content.get("parts") or []
    text_chunks = [str(p.get("text")) for p in out_parts if isinstance(p, dict) and p.get("text")]
    text = "\n".join(text_chunks).strip()
    citations = _extract_citations(first)
    parsed = _strip_and_parse_json(text)

    return {
        "text": text,
        "parsed": parsed,
        "citations": citations,
        "model": effective_model,
        "usage": data.get("usageMetadata") or {},
    }


_INTAKE_SYSTEM_PROMPT = """You are a precise household financial document extraction engine.
Classify the uploaded image, PDF, or email text into exactly one of:
- "paystub"
- "tax_form"
- "receipt"
- "bill_statement"

Always return a single valid JSON object with this envelope:
{
  "detected_type": "paystub" | "tax_form" | "receipt" | "bill_statement",
  "confidence": 0.95,
  "data": { ... }
}

Follow the exact schema for "data" based on detected_type:

1. If detected_type == "paystub":
{
  "earner_name": "string",
  "employer_name": "string",
  "pay_date": "YYYY-MM-DD",
  "period_start": "YYYY-MM-DD or null",
  "period_end": "YYYY-MM-DD or null",
  "gross_pay": 0.00,
  "pretax_deductions": 0.00,
  "federal_tax_withheld": 0.00,
  "state_tax_withheld": 0.00,
  "local_tax_withheld": 0.00,
  "state_code": "2-letter state code e.g. ID or UT",
  "social_security_tax": 0.00,
  "medicare_tax": 0.00,
  "posttax_deductions": 0.00,
  "net_pay": 0.00,
  "trad_401k": 0.00,
  "roth_401k": 0.00,
  "employer_401k_match": 0.00,
  "hsa_employee": 0.00,
  "hsa_employer": 0.00,
  "fsa_dependent_care": 0.00,
  "health_insurance": 0.00,
  "bonus_pay": 0.00,
  "ytd_gross": null,
  "ytd_federal_tax": null,
  "ytd_state_tax": null,
  "lines": [
    {"section": "earning|pretax|tax|posttax|employer", "label": "string", "current_amount": 0.00, "ytd_amount": null}
  ]
}
(For paystubs: ALWAYS extract local_tax_withheld if any city/county/local tax appears, and capture EVERY line item on the paystub in "lines" — including local taxes, dental, vision, ESPP, life/disability insurance, 529 payroll deductions, bonus pay, employer benefits, etc. — so they automatically populate Annual Distributions. If the stub is a bonus paycheck, populate "bonus_pay" with the bonus amount.)

2. If detected_type == "tax_form":
{
  "tax_year": 2026,
  "form_type": "W-2|1099-INT|1099-DIV|1099-B|1099-NEC|1099-MISC|1098|1098-E|1098-T|5498-SA|other",
  "issuer_name": "string",
  "recipient_name": "string",
  "state_code": "2-letter state code or empty",
  "fields": {
    "wages": 0.00,
    "federal_withheld": 0.00,
    "state_withheld": 0.00,
    "interest": 0.00,
    "dividends": 0.00,
    "mortgage_interest": 0.00,
    "student_loan_interest": 0.00
  }
}
(Include only the numeric/string fields present on the form inside "fields".)

3. If detected_type == "receipt":
{
  "merchant_name": "string",
  "receipt_date": "YYYY-MM-DD",
  "subtotal": 0.00,
  "tax": 0.00,
  "tip": 0.00,
  "total": 0.00,
  "payment_method": "string",
  "card_last4": "4 digits or empty",
  "items": [
    {
      "raw_name": "string",
      "normalized_name": "clean readable item name",
      "quantity": 1,
      "unit": "ea",
      "unit_price": 0.00,
      "line_total": 0.00,
      "category_hint": "Food & Groceries | Dining & Going Out | Shopping & Household | etc."
    }
  ]
}

4. If detected_type == "bill_statement":
{
  "provider_name": "string (e.g. PennyMac, Sparklight, Aidvantage)",
  "statement_date": "YYYY-MM-DD",
  "due_date": "YYYY-MM-DD or null",
  "total_amount": 0.00,
  "previous_amount": null,
  "is_loan_statement": false,
  "loan_type": "mortgage|student_loan|auto_loan|personal_loan|null",
  "principal_balance": null,
  "interest_rate_apr": null,
  "monthly_principal": null,
  "monthly_interest": null,
  "monthly_escrow": null,
  "monthly_pmi": null,
  "property_tax_monthly": null,
  "insurance_monthly": null,
  "escrow_balance": null,
  "payoff_date": "YYYY-MM-DD or null",
  "ytd_interest_paid": null,
  "ytd_property_tax_paid": null,
  "summary": "concise 1-2 sentence summary including notable PITI or bill changes",
  "lines": [
    {"line_label": "string", "line_type": "plan|device|tax_fee|discount|usage|charge", "amount": 0.00}
  ]
}
For mortgage or loan statements (e.g. PennyMac, SoFi, Aidvantage), set is_loan_statement=true and extract EVERY PITI component shown (principal_balance, interest_rate_apr as percentage like 6.25, monthly_principal, monthly_interest, monthly_escrow, monthly_pmi, property_tax_monthly, insurance_monthly, escrow_balance, payoff_date/maturity_date, ytd_interest_paid, ytd_property_tax_paid) and also include Principal, Interest, Escrow, PMI, and Fees as items in lines[].

Use positive numbers for amounts unless a discount/credit is explicitly negative.
Never fabricate values; use 0 or null when a field is absent.
If USER INSTRUCTIONS are provided, obey them carefully (for example, overriding earner name, tax year, or how to classify the document)."""


async def process_intake_document(conn: Any, doc_id: int, settings: Settings) -> dict[str, Any]:
    """Parse an ``ops.intake_documents`` row with Gemini multimodal API and mark it ``needs_review``."""
    async with conn.cursor() as cur:
        await cur.execute("SELECT * FROM ops.intake_documents WHERE id = %s", (doc_id,))
        doc = await cur.fetchone()
        if not doc:
            raise ValueError(f"Intake document {doc_id} not found.")
        await cur.execute(
            """
            UPDATE ops.intake_documents
            SET status = 'processing', error_message = '', updated_at = NOW()
            WHERE id = %s
            """,
            (doc_id,),
        )
    await conn.commit()

    try:
        api_key, model = await resolve_gemini_config(conn, settings)
        if not api_key:
            raise GeminiWorkerError("Gemini API key is not configured in Settings > AI.")

        parts: list[dict[str, Any]] = []
        mime_type = str(doc.get("mime_type") or "").strip().lower()
        file_b64 = str(doc.get("file_bytes_b64") or "").strip()
        extra_decoded_text = ""

        if file_b64:
            if mime_type.startswith("image/") or mime_type == "application/pdf":
                parts.append({"inlineData": {"mimeType": mime_type, "data": file_b64}})
            elif mime_type.startswith("text/"):
                try:
                    extra_decoded_text = base64.b64decode(file_b64).decode("utf-8", errors="replace")[:30000]
                except ValueError:
                    extra_decoded_text = ""

        hint_type = str(doc.get("hint_type") or "auto").strip()
        user_instructions = str(doc.get("user_instructions") or "").strip()
        raw_text = str(doc.get("raw_text") or "").strip()
        filename = str(doc.get("filename") or "").strip()
        source = str(doc.get("source") or "upload").strip()

        prompt_sections: list[str] = [
            f"Document metadata: filename={filename!r}, source={source!r}, hint_type={hint_type!r}.",
        ]
        if hint_type in _VALID_INTAKE_TYPES:
            prompt_sections.append(
                f"Hint: The user indicated this is likely a '{hint_type}' document (verify against content)."
            )
        if user_instructions:
            prompt_sections.append(
                "=== USER INSTRUCTIONS (HIGH PRIORITY — FOLLOW CAREFULLY) ===\n"
                f"{user_instructions}\n"
                "=== END USER INSTRUCTIONS ==="
            )
        combined_text = "\n\n".join(t for t in (raw_text, extra_decoded_text) if t).strip()
        if combined_text:
            prompt_sections.append(
                "=== DOCUMENT / EMAIL TEXT ===\n"
                f"{combined_text[:35000]}\n"
                "=== END DOCUMENT TEXT ==="
            )
        prompt_sections.append("Return ONLY the structured JSON envelope.")
        parts.append({"text": "\n\n".join(prompt_sections)})

        result = await call_gemini(
            api_key,
            model,
            parts,
            system_instruction=_INTAKE_SYSTEM_PROMPT,
            use_google_search=False,
            json_mode=True,
            timeout=90.0,
        )
        parsed = result.get("parsed")
        if not isinstance(parsed, dict):
            raise GeminiWorkerError("Gemini did not return a structured JSON object.")

        raw_detected = str(parsed.get("detected_type") or "").strip().lower()
        if raw_detected not in _VALID_INTAKE_TYPES:
            raw_detected = hint_type if hint_type in _VALID_INTAKE_TYPES else "receipt"

        data_obj = parsed.get("data")
        if not isinstance(data_obj, dict):
            # Support responses where fields were placed at top level instead of nested under "data"
            data_obj = {k: v for k, v in parsed.items() if k not in ("detected_type", "confidence")}

        conf_raw = parsed.get("confidence")
        conf_val: Decimal | None = None
        if conf_raw is not None:
            conf_dec = to_decimal(conf_raw, Decimal("0.85"))
            if conf_dec > Decimal("1"):
                conf_dec = conf_dec / Decimal("100")
            conf_val = max(Decimal("0"), min(Decimal("1"), conf_dec)).quantize(Decimal("0.0001"))

        async with conn.cursor() as cur:
            await cur.execute(
                """
                UPDATE ops.intake_documents
                SET detected_type = %s,
                    extracted_json = %s::jsonb,
                    confidence = %s,
                    status = 'needs_review',
                    error_message = '',
                    updated_at = NOW()
                WHERE id = %s
                RETURNING id, source, hint_type, detected_type, filename, mime_type,
                          raw_text, user_instructions, status, extracted_json, confidence,
                          error_message, target_table, target_id, created_at, updated_at
                """,
                (raw_detected, json.dumps(data_obj, default=str), conf_val, doc_id),
            )
            updated = await cur.fetchone()
        await conn.commit()
        return serialize_row(updated) or {}
    except Exception as exc:  # noqa: BLE001
        err_msg = str(exc)[:1000]
        log.warning("Intake document %s processing failed: %s", doc_id, err_msg)
        try:
            await conn.rollback()
        except Exception as rb_exc:  # noqa: BLE001
            log.debug("Rollback cleanup failed for intake doc %s: %s", doc_id, rb_exc)
        async with conn.cursor() as cur:
            await cur.execute(
                """
                UPDATE ops.intake_documents
                SET status = 'failed',
                    error_message = %s,
                    updated_at = NOW()
                WHERE id = %s
                RETURNING id, source, hint_type, detected_type, filename, mime_type,
                          raw_text, user_instructions, status, extracted_json, confidence,
                          error_message, target_table, target_id, created_at, updated_at
                """,
                (err_msg, doc_id),
            )
            failed = await cur.fetchone()
        await conn.commit()
        return serialize_row(failed) or {"id": doc_id, "status": "failed", "error_message": err_msg}


def _merge_extracted(base: dict[str, Any], overrides: dict[str, Any] | None) -> dict[str, Any]:
    merged = dict(base)
    if not overrides:
        return merged
    for key, val in overrides.items():
        if key == "fields" and isinstance(val, dict) and isinstance(merged.get("fields"), dict):
            merged["fields"] = {**merged["fields"], **val}
        else:
            merged[key] = val
    return merged


_GENERIC_CATEGORY_HINTS = frozenset(
    {
        "other",
        "misc",
        "miscellaneous",
        "unknown",
        "uncategorized",
        "general",
        "n/a",
        "na",
        "none",
        "item",
        "items",
        "tax",
        "fee",
        "fees",
        "discount",
        "total",
        "subtotal",
    }
)


async def _apply_paystub(
    conn: Any,
    doc: dict[str, Any],
    data: dict[str, Any],
) -> tuple[str, int, dict[str, Any], dict[str, Any]]:
    earner_name = str(data.get("earner_name") or "").strip() or "Household Earner"
    employer_name = str(data.get("employer_name") or "").strip()
    pay_date = _parse_optional_date(data.get("pay_date")) or date.today()
    period_start = _parse_optional_date(data.get("period_start"))
    period_end = _parse_optional_date(data.get("period_end"))

    gross_pay = q2(to_decimal(data.get("gross_pay")))
    pretax_deductions = q2(to_decimal(data.get("pretax_deductions")))
    federal_tax_withheld = q2(to_decimal(data.get("federal_tax_withheld")))
    state_tax_withheld = q2(to_decimal(data.get("state_tax_withheld")))
    local_tax_withheld = q2(to_decimal(data.get("local_tax_withheld")))
    state_code = (str(data.get("state_code") or "ID").strip().upper() or "ID")[:10]
    social_security_tax = q2(to_decimal(data.get("social_security_tax")))
    medicare_tax = q2(to_decimal(data.get("medicare_tax")))
    posttax_deductions = q2(to_decimal(data.get("posttax_deductions")))
    net_pay = q2(to_decimal(data.get("net_pay")))
    trad_401k = q2(to_decimal(data.get("trad_401k")))
    roth_401k = q2(to_decimal(data.get("roth_401k")))
    employer_401k_match = q2(to_decimal(data.get("employer_401k_match")))
    hsa_employee = q2(to_decimal(data.get("hsa_employee")))
    hsa_employer = q2(to_decimal(data.get("hsa_employer")))
    fsa_dependent_care = q2(to_decimal(data.get("fsa_dependent_care")))
    health_insurance = q2(to_decimal(data.get("health_insurance")))
    bonus_pay = q2(to_decimal(data.get("bonus_pay")))
    ytd_gross = _parse_optional_decimal(data.get("ytd_gross"))
    ytd_federal_tax = _parse_optional_decimal(data.get("ytd_federal_tax"))
    ytd_state_tax = _parse_optional_decimal(data.get("ytd_state_tax"))

    is_bonus = bonus_pay > Decimal("0") and bonus_pay >= (gross_pay * Decimal("0.5"))
    new_source_created = False
    async with conn.cursor() as cur:
        # Match existing active income_source by (earner_name, employer_name) case-insensitively
        income_source_id: int | None = None
        if data.get("income_source_id"):
            income_source_id = int(data["income_source_id"])
        else:
            await cur.execute(
                """
                SELECT id, employer_name
                FROM fin.income_sources
                WHERE is_active = TRUE
                  AND LOWER(TRIM(earner_name)) = LOWER(TRIM(%s))
                  AND (
                      LOWER(TRIM(employer_name)) = LOWER(TRIM(%s))
                      OR TRIM(employer_name) = ''
                  )
                ORDER BY
                    CASE WHEN LOWER(TRIM(employer_name)) = LOWER(TRIM(%s)) THEN 0 ELSE 1 END,
                    id ASC
                LIMIT 1
                """,
                (earner_name, employer_name, employer_name),
            )
            existing_src = await cur.fetchone()
            if existing_src:
                income_source_id = int(existing_src["id"])
                if employer_name and not str(existing_src.get("employer_name") or "").strip():
                    await cur.execute(
                        "UPDATE fin.income_sources SET employer_name = %s, updated_at = NOW() WHERE id = %s",
                        (employer_name, income_source_id),
                    )
            else:
                source_name = f"{earner_name} @ {employer_name}" if employer_name else earner_name
                init_net = net_pay if not is_bonus else Decimal("0")
                init_ret = q2(trad_401k + roth_401k) if not is_bonus else Decimal("0")
                init_match = employer_401k_match if not is_bonus else Decimal("0")
                await cur.execute(
                    """
                    INSERT INTO fin.income_sources (
                        earner_name, source_name, employer_name, pay_cadence,
                        net_per_paycheck, retirement_contrib_per_paycheck,
                        employer_match_per_paycheck, is_active, notes
                    )
                    VALUES (%s, %s, %s, 'semi_monthly', %s, %s, %s, TRUE, 'Auto-created from paystub intake')
                    RETURNING id
                    """,
                    (
                        earner_name,
                        source_name,
                        employer_name,
                        init_net,
                        init_ret,
                        init_match,
                    ),
                )
                created_src = await cur.fetchone()
                income_source_id = int(created_src["id"])
                new_source_created = True

        # Attempt to match positive checking deposit within ±4 days of pay_date
        matched_tx_id: int | None = None
        if net_pay > Decimal("0"):
            await cur.execute(
                """
                SELECT t.id
                FROM fin.transactions t
                JOIN fin.accounts a ON a.id = t.account_id
                WHERE a.is_active = TRUE
                  AND a.account_type IN ('checking', 'savings')
                  AND t.is_transfer = FALSE
                  AND t.amount > 0
                  AND t.posted_date BETWEEN %s AND %s
                  AND ABS(t.amount - %s) <= 2.00
                  AND NOT EXISTS (
                      SELECT 1 FROM fin.paystubs p WHERE p.matched_transaction_id = t.id
                  )
                ORDER BY ABS(t.amount - %s) ASC, ABS(t.posted_date - %s) ASC
                LIMIT 1
                """,
                (
                    pay_date - timedelta(days=4),
                    pay_date + timedelta(days=4),
                    net_pay,
                    net_pay,
                    pay_date,
                ),
            )
            tx_match = await cur.fetchone()
            if tx_match:
                matched_tx_id = int(tx_match["id"])

        doc_source = str(doc.get("source") or "upload")
        mime_type = str(doc.get("mime_type") or "").lower()
        if doc_source == "gmail":
            paystub_source = "gmail"
        elif doc_source == "camera":
            paystub_source = "camera_upload"
        elif mime_type == "application/pdf":
            paystub_source = "pdf_upload"
        else:
            paystub_source = "camera_upload"

        await cur.execute(
            """
            INSERT INTO fin.paystubs (
                income_source_id, earner_name, employer_name, pay_date, period_start, period_end,
                gross_pay, pretax_deductions, federal_tax_withheld, state_tax_withheld,
                local_tax_withheld, state_code,
                social_security_tax, medicare_tax, posttax_deductions, net_pay,
                trad_401k, roth_401k, employer_401k_match, hsa_employee, hsa_employer,
                fsa_dependent_care, health_insurance, bonus_pay,
                ytd_gross, ytd_federal_tax, ytd_state_tax,
                matched_transaction_id, is_estimated, source, raw_extraction, notes
            )
            VALUES (
                %s, %s, %s, %s, %s, %s,
                %s, %s, %s, %s,
                %s, %s,
                %s, %s, %s, %s,
                %s, %s, %s, %s, %s,
                %s, %s, %s,
                %s, %s, %s,
                %s, FALSE, %s, %s::jsonb, %s
            )
            RETURNING *
            """,
            (
                income_source_id,
                earner_name,
                employer_name,
                pay_date,
                period_start,
                period_end,
                gross_pay,
                pretax_deductions,
                federal_tax_withheld,
                state_tax_withheld,
                local_tax_withheld,
                state_code,
                social_security_tax,
                medicare_tax,
                posttax_deductions,
                net_pay,
                trad_401k,
                roth_401k,
                employer_401k_match,
                hsa_employee,
                hsa_employer,
                fsa_dependent_care,
                health_insurance,
                bonus_pay,
                ytd_gross,
                ytd_federal_tax,
                ytd_state_tax,
                matched_tx_id,
                paystub_source,
                json.dumps(data, default=str),
                str(data.get("notes") or "").strip(),
            ),
        )
        paystub = await cur.fetchone()
        paystub_id = int(paystub["id"])

        raw_lines = data.get("lines") if isinstance(data.get("lines"), list) else []
        for ln in raw_lines:
            if not isinstance(ln, dict):
                continue
            label = str(ln.get("label") or "").strip()
            if not label:
                continue
            sec = str(ln.get("section") or "earning").strip().lower()
            if sec not in _VALID_PAYSTUB_SECTIONS:
                sec = "earning"
            await cur.execute(
                """
                INSERT INTO fin.paystub_lines (paystub_id, section, label, current_amount, ytd_amount)
                VALUES (%s, %s, %s, %s, %s)
                """,
                (
                    paystub_id,
                    sec,
                    label[:200],
                    q2(to_decimal(ln.get("current_amount"))),
                    _parse_optional_decimal(ln.get("ytd_amount")),
                ),
            )

        # Keep regular paycheck template fresh on non-bonus paystubs without corrupting it with bonus stubs
        if income_source_id is not None and not is_bonus:
            breakdown_snapshot = {
                "gross_pay": float(gross_pay),
                "pretax_deductions": float(pretax_deductions),
                "federal_tax_withheld": float(federal_tax_withheld),
                "state_tax_withheld": float(state_tax_withheld),
                "local_tax_withheld": float(local_tax_withheld),
                "state_code": state_code,
                "social_security_tax": float(social_security_tax),
                "medicare_tax": float(medicare_tax),
                "posttax_deductions": float(posttax_deductions),
                "net_pay": float(net_pay),
                "trad_401k": float(trad_401k),
                "roth_401k": float(roth_401k),
                "employer_401k_match": float(employer_401k_match),
                "hsa_employee": float(hsa_employee),
                "hsa_employer": float(hsa_employer),
                "fsa_dependent_care": float(fsa_dependent_care),
                "health_insurance": float(health_insurance),
            }
            ret_contrib = q2(trad_401k + roth_401k)
            await cur.execute(
                """
                UPDATE fin.income_sources
                SET
                    net_per_paycheck = CASE WHEN %s > 0 THEN %s ELSE net_per_paycheck END,
                    retirement_contrib_per_paycheck = CASE WHEN %s > 0 THEN %s ELSE retirement_contrib_per_paycheck END,
                    employer_match_per_paycheck = CASE WHEN %s > 0 THEN %s ELSE employer_match_per_paycheck END,
                    default_breakdown = %s::jsonb,
                    updated_at = NOW()
                WHERE id = %s
                """,
                (
                    net_pay,
                    net_pay,
                    ret_contrib,
                    ret_contrib,
                    employer_401k_match,
                    employer_401k_match,
                    json.dumps(breakdown_snapshot),
                    income_source_id,
                ),
            )

    extra = {
        "income_source_id": income_source_id,
        "new_source_created": new_source_created,
        "matched_transaction_id": matched_tx_id,
    }
    return "fin.paystubs", paystub_id, serialize_row(paystub) or {}, extra


async def _apply_tax_form(
    conn: Any,
    doc: dict[str, Any],
    data: dict[str, Any],
) -> tuple[str, int, dict[str, Any], dict[str, Any]]:
    raw_year = data.get("tax_year")
    try:
        tax_year = int(raw_year) if raw_year is not None else date.today().year
    except (TypeError, ValueError):
        tax_year = date.today().year

    form_type = str(data.get("form_type") or "other").strip()
    if form_type not in _VALID_TAX_FORM_TYPES:
        form_type = "other"

    fields = data.get("fields")
    if not isinstance(fields, dict):
        fields = {
            k: v
            for k, v in data.items()
            if k not in ("tax_year", "form_type", "issuer_name", "recipient_name", "state_code", "notes")
        }

    async with conn.cursor() as cur:
        await cur.execute(
            """
            INSERT INTO fin.tax_documents (
                tax_year, form_type, issuer_name, recipient_name, state_code,
                extracted_fields, source, notes
            )
            VALUES (%s, %s, %s, %s, %s, %s::jsonb, %s, %s)
            RETURNING *
            """,
            (
                tax_year,
                form_type,
                str(data.get("issuer_name") or "").strip(),
                str(data.get("recipient_name") or "").strip(),
                str(data.get("state_code") or "").strip().upper()[:10],
                json.dumps(fields, default=str),
                str(doc.get("source") or "upload"),
                str(data.get("notes") or "").strip(),
            ),
        )
        tax_doc = await cur.fetchone()
    return "fin.tax_documents", int(tax_doc["id"]), serialize_row(tax_doc) or {}, {}


async def _apply_receipt(
    conn: Any,
    doc: dict[str, Any],
    data: dict[str, Any],
) -> tuple[str, int, dict[str, Any], dict[str, Any]]:
    merchant_name = str(data.get("merchant_name") or doc.get("filename") or "Receipt").strip()
    receipt_date = _parse_optional_date(data.get("receipt_date")) or date.today()
    subtotal = _parse_optional_decimal(data.get("subtotal"))
    tax = _parse_optional_decimal(data.get("tax"))
    tip = _parse_optional_decimal(data.get("tip"))
    total = q2(to_decimal(data.get("total")))
    payment_method = str(data.get("payment_method") or "").strip()
    card_last4 = str(data.get("card_last4") or "").strip()[:4]

    file_b64 = str(doc.get("file_bytes_b64") or "").strip()
    content_hash = hashlib.sha256(file_b64.encode("ascii")).hexdigest() if file_b64 else None
    source_photo_ref = f"intake:{doc['id']}"
    created_categories: list[str] = []

    async with conn.cursor() as cur:
        await cur.execute("SELECT id, name, LOWER(name) AS lname, is_active FROM fin.categories")
        cat_rows = await cur.fetchall()
        cat_map: dict[str, int] = {r["lname"]: int(r["id"]) for r in cat_rows}
        active_cat_map: dict[str, int] = {
            r["lname"]: int(r["id"]) for r in cat_rows if bool(r.get("is_active", True))
        }

        async def _resolve_receipt_category(raw_cat_id: Any, hint_str: str) -> int | None:
            if raw_cat_id:
                return int(raw_cat_id)
            clean_hint = " ".join(hint_str.split()).strip()[:60]
            if not clean_hint:
                return None
            lower_hint = clean_hint.lower()

            # 1. Exact case-insensitive match (reactivate if previously soft-deleted)
            if lower_hint in cat_map:
                cid = cat_map[lower_hint]
                if lower_hint not in active_cat_map:
                    await cur.execute("UPDATE fin.categories SET is_active = TRUE WHERE id = %s", (cid,))
                    active_cat_map[lower_hint] = cid
                return cid

            # 2. Clean substring match against existing active categories (e.g. "Groceries" -> "Food & Groceries")
            if len(lower_hint) >= 4:
                for existing_lower, cid in active_cat_map.items():
                    if lower_hint in existing_lower or (len(existing_lower) >= 4 and existing_lower in lower_hint):
                        return cid

            # 3. Auto-create AI-discovered spending category when hint is specific & meaningful
            if len(clean_hint) >= 3 and lower_hint not in _GENERIC_CATEGORY_HINTS:
                await cur.execute(
                    """
                    INSERT INTO fin.categories (name, group_name, kind, monthly_target, color, sort_order)
                    VALUES (%s, 'AI Discovered', 'expense', 0, '#a855f7', 85)
                    ON CONFLICT (name) DO UPDATE SET is_active = TRUE
                    RETURNING id
                    """,
                    (clean_hint,),
                )
                created = await cur.fetchone()
                if created:
                    cid = int(created["id"])
                    cat_map[lower_hint] = cid
                    active_cat_map[lower_hint] = cid
                    created_categories.append(clean_hint)
                    return cid

            return None

        existing = None
        if content_hash:
            await cur.execute("SELECT * FROM fin.receipts WHERE content_hash = %s", (content_hash,))
            existing = await cur.fetchone()

        if existing:
            receipt = existing
        else:
            await cur.execute(
                """
                INSERT INTO fin.receipts (
                    merchant_name, receipt_date, subtotal, tax, tip, total,
                    payment_method, card_last4, source, source_photo_ref, content_hash,
                    status, notes, raw_extraction
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, 'gemini_api', %s, %s, 'parsed', %s, %s::jsonb)
                RETURNING *
                """,
                (
                    merchant_name,
                    receipt_date,
                    subtotal,
                    tax,
                    tip,
                    total,
                    payment_method,
                    card_last4,
                    source_photo_ref,
                    content_hash,
                    str(data.get("notes") or "").strip(),
                    json.dumps(data, default=str),
                ),
            )
            receipt = await cur.fetchone()
            items = data.get("items") if isinstance(data.get("items"), list) else []
            for it in items:
                if not isinstance(it, dict):
                    continue
                raw_name = str(it.get("raw_name") or it.get("normalized_name") or "").strip()
                if not raw_name:
                    continue
                norm_name = str(it.get("normalized_name") or raw_name).strip()
                hint = str(it.get("category_hint") or "").strip()
                cat_id = await _resolve_receipt_category(it.get("category_id"), hint)
                await cur.execute(
                    """
                    INSERT INTO fin.receipt_items (
                        receipt_id, raw_name, normalized_name, quantity, unit,
                        unit_price, line_total, category_id, category_hint
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s)
                    """,
                    (
                        receipt["id"],
                        raw_name,
                        norm_name,
                        to_decimal(it.get("quantity"), Decimal("1")),
                        str(it.get("unit") or "ea")[:24],
                        to_decimal(it["unit_price"]) if it.get("unit_price") is not None else None,
                        q2(to_decimal(it.get("line_total"))),
                        cat_id,
                        hint,
                    ),
                )

    receipt_id = int(receipt["id"])
    matched_tx_id, match_conf = await match_receipt_to_transaction(conn, receipt_id)
    rec_out = serialize_row(receipt) or {}
    if matched_tx_id is not None:
        rec_out["matched_transaction_id"] = matched_tx_id
        rec_out["match_confidence"] = match_conf
        rec_out["status"] = "matched"
    return (
        "fin.receipts",
        receipt_id,
        rec_out,
        {
            "matched_transaction_id": matched_tx_id,
            "match_confidence": match_conf,
            "created_categories": created_categories,
        },
    )


async def _apply_bill_statement(
    conn: Any,
    doc: dict[str, Any],
    data: dict[str, Any],
) -> tuple[str, int, dict[str, Any], dict[str, Any]]:
    provider_name = str(data.get("provider_name") or doc.get("filename") or "Bill Statement").strip()
    statement_date = _parse_optional_date(data.get("statement_date")) or date.today()
    due_date = _parse_optional_date(data.get("due_date"))
    total_amount = q2(to_decimal(data.get("total_amount")))
    previous_amount = _parse_optional_decimal(data.get("previous_amount"))
    summary = str(data.get("summary") or "").strip()
    stmt_source = "email" if str(doc.get("source")) == "gmail" else "gemini_api"
    source_ref = f"intake:{doc['id']}"

    async with conn.cursor() as cur:
        # Match recurring bill if possible
        await cur.execute(
            """
            SELECT id FROM fin.recurring_bills
            WHERE is_active = TRUE
              AND (LOWER(name) ILIKE %s OR (match_pattern <> '' AND LOWER(%s) LIKE '%%' || LOWER(match_pattern) || '%%'))
            ORDER BY id ASC
            LIMIT 1
            """,
            (f"%{provider_name}%", provider_name),
        )
        bill_row = await cur.fetchone()
        recurring_bill_id = int(bill_row["id"]) if bill_row else None

        if previous_amount is None:
            await cur.execute(
                """
                SELECT total_amount FROM fin.bill_statements
                WHERE LOWER(provider_name) = LOWER(%s)
                  AND statement_date < %s
                ORDER BY statement_date DESC, id DESC
                LIMIT 1
                """,
                (provider_name, statement_date),
            )
            prev_row = await cur.fetchone()
            if prev_row:
                previous_amount = q2(to_decimal(prev_row["total_amount"]))

        await cur.execute(
            """
            INSERT INTO fin.bill_statements (
                recurring_bill_id, provider_name, statement_date, due_date,
                total_amount, previous_amount, source, source_ref, summary, raw_metadata
            )
            VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s::jsonb)
            ON CONFLICT (source_ref) DO UPDATE SET
                recurring_bill_id = EXCLUDED.recurring_bill_id,
                provider_name = EXCLUDED.provider_name,
                statement_date = EXCLUDED.statement_date,
                due_date = EXCLUDED.due_date,
                total_amount = EXCLUDED.total_amount,
                previous_amount = EXCLUDED.previous_amount,
                summary = EXCLUDED.summary,
                raw_metadata = EXCLUDED.raw_metadata
            RETURNING *
            """,
            (
                recurring_bill_id,
                provider_name,
                statement_date,
                due_date,
                total_amount,
                previous_amount,
                stmt_source,
                source_ref,
                summary,
                json.dumps(data, default=str),
            ),
        )
        stmt = await cur.fetchone()
        stmt_id = int(stmt["id"])

        await cur.execute("DELETE FROM fin.bill_statement_lines WHERE bill_statement_id = %s", (stmt_id,))
        lines = data.get("lines") if isinstance(data.get("lines"), list) else []
        for ln in lines:
            if not isinstance(ln, dict):
                continue
            label = str(ln.get("line_label") or ln.get("label") or "").strip()
            if not label:
                continue
            ltype = str(ln.get("line_type") or "charge").strip().lower()
            if ltype not in _VALID_BILL_LINE_TYPES:
                ltype = "charge"
            await cur.execute(
                """
                INSERT INTO fin.bill_statement_lines (bill_statement_id, line_label, line_type, amount, notes)
                VALUES (%s, %s, %s, %s, %s)
                """,
                (
                    stmt_id,
                    label[:200],
                    ltype,
                    q2(to_decimal(ln.get("amount"))),
                    str(ln.get("notes") or "").strip(),
                ),
            )

        # If this is a mortgage/loan statement with PITI / principal details, reconcile the matching debt account
        is_loan = bool(data.get("is_loan_statement"))
        principal_bal = _parse_optional_decimal(data.get("principal_balance"))
        monthly_escrow = _parse_optional_decimal(data.get("monthly_escrow"))
        monthly_pmi = _parse_optional_decimal(data.get("monthly_pmi"))
        monthly_principal = _parse_optional_decimal(data.get("monthly_principal"))
        monthly_interest = _parse_optional_decimal(data.get("monthly_interest"))
        prop_tax_mo = _parse_optional_decimal(data.get("property_tax_monthly"))
        ins_mo = _parse_optional_decimal(data.get("insurance_monthly"))
        escrow_bal = _parse_optional_decimal(data.get("escrow_balance"))
        apr_raw = _parse_optional_decimal(data.get("interest_rate_apr"))
        payoff_dt = _parse_optional_date(data.get("payoff_date"))
        loan_type = str(data.get("loan_type") or "").strip().lower()
        explicit_account_id = data.get("account_id")

        reconciled_debt: dict[str, Any] | None = None
        if is_loan or principal_bal is not None or (monthly_escrow is not None and monthly_escrow > Decimal("0")):
            debt_acct = None
            if explicit_account_id is not None:
                await cur.execute(
                    "SELECT * FROM fin.accounts WHERE id = %s AND is_active = TRUE AND is_asset = FALSE",
                    (int(explicit_account_id),),
                )
                debt_acct = await cur.fetchone()
            if not debt_acct:
                await cur.execute(
                    """
                    SELECT a.*
                    FROM fin.accounts a
                    LEFT JOIN fin.institutions i ON i.id = a.institution_id
                    LEFT JOIN fin.debt_profiles dp ON dp.account_id = a.id
                    WHERE a.is_active = TRUE
                      AND a.is_asset = FALSE
                      AND (
                          LOWER(a.name) ILIKE %s
                          OR LOWER(%s) LIKE '%%' || LOWER(SPLIT_PART(a.name, ' ', 1)) || '%%'
                          OR (i.name IS NOT NULL AND LOWER(i.name) ILIKE %s)
                          OR (dp.payment_match_pattern IS NOT NULL
                              AND TRIM(dp.payment_match_pattern) <> ''
                              AND LOWER(%s) LIKE '%%' || LOWER(dp.payment_match_pattern) || '%%')
                      )
                    ORDER BY (a.account_type = 'mortgage') DESC, a.id ASC
                    LIMIT 1
                    """,
                    (f"%{provider_name}%", provider_name, f"%{provider_name}%", provider_name),
                )
                debt_acct = await cur.fetchone()
            if not debt_acct and (loan_type == "mortgage" or "mortgage" in provider_name.lower()):
                await cur.execute(
                    """
                    SELECT * FROM fin.accounts
                    WHERE is_active = TRUE AND is_asset = FALSE AND account_type = 'mortgage'
                    ORDER BY id ASC
                    LIMIT 1
                    """
                )
                debt_acct = await cur.fetchone()

            if debt_acct:
                aid = int(debt_acct["id"])
                prev_bal = abs(q2(to_decimal(debt_acct["current_balance"])))
                new_bal = q2(abs(principal_bal)) if principal_bal is not None else prev_bal

                apr_dec: Decimal | None = None
                if apr_raw is not None and apr_raw > Decimal("0"):
                    apr_dec = (
                        apr_raw / Decimal("100") if apr_raw > Decimal("1") else apr_raw
                    ).quantize(Decimal("0.0001"))

                await cur.execute("SELECT * FROM fin.debt_profiles WHERE account_id = %s", (aid,))
                existing_dp = await cur.fetchone()

                eff_apr = (
                    apr_dec
                    if apr_dec is not None
                    else (
                        to_decimal(existing_dp["apr"])
                        if existing_dp and existing_dp.get("apr") is not None
                        else to_decimal(debt_acct.get("interest_rate"))
                    )
                )
                eff_sched = (
                    total_amount
                    if total_amount > Decimal("0")
                    else (to_decimal(existing_dp["scheduled_payment"]) if existing_dp else Decimal("0"))
                )
                eff_escrow = (
                    max(Decimal("0"), q2(monthly_escrow))
                    if monthly_escrow is not None
                    else (
                        q2(max(Decimal("0"), prop_tax_mo or Decimal("0")) + max(Decimal("0"), ins_mo or Decimal("0")))
                        if (prop_tax_mo is not None or ins_mo is not None)
                        else (to_decimal(existing_dp["escrow_monthly"]) if existing_dp else Decimal("0"))
                    )
                )
                eff_pmi = (
                    max(Decimal("0"), q2(monthly_pmi))
                    if monthly_pmi is not None
                    else (to_decimal(existing_dp["pmi_monthly"]) if existing_dp else Decimal("0"))
                )
                eff_prop_tax = (
                    max(Decimal("0"), q2(prop_tax_mo))
                    if prop_tax_mo is not None
                    else (to_decimal(existing_dp["property_tax_monthly"]) if existing_dp else Decimal("0"))
                )
                eff_ins = (
                    max(Decimal("0"), q2(ins_mo))
                    if ins_mo is not None
                    else (to_decimal(existing_dp["insurance_monthly"]) if existing_dp else Decimal("0"))
                )
                eff_escrow_bal = (
                    q2(escrow_bal)
                    if escrow_bal is not None
                    else (existing_dp.get("escrow_balance") if existing_dp else None)
                )
                eff_payoff = payoff_dt or (existing_dp.get("payoff_date") if existing_dp else None)
                eff_pattern = (
                    str(existing_dp["payment_match_pattern"]).strip()
                    if existing_dp and str(existing_dp.get("payment_match_pattern") or "").strip()
                    else provider_name.split()[0]
                )
                eff_tax_cat = (
                    str(existing_dp["tax_interest_category"])
                    if existing_dp and existing_dp.get("tax_interest_category") not in (None, "none")
                    else (
                        "mortgage_1098"
                        if (loan_type == "mortgage" or str(debt_acct["account_type"]) == "mortgage")
                        else ("student_loan_1098e" if loan_type == "student_loan" else "none")
                    )
                )
                prev_amort_date = existing_dp.get("last_amortized_date") if existing_dp else None
                eff_amort_date = (
                    max(prev_amort_date, statement_date) if prev_amort_date is not None else statement_date
                )

                await cur.execute(
                    """
                    UPDATE fin.accounts
                    SET current_balance = %s,
                        interest_rate = COALESCE(%s, interest_rate),
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (new_bal, apr_dec, aid),
                )
                await cur.execute(
                    """
                    INSERT INTO fin.debt_profiles (
                        account_id, apr, scheduled_payment,
                        escrow_monthly, pmi_monthly, escrow_balance,
                        property_tax_monthly, insurance_monthly,
                        payoff_date, payment_match_pattern, auto_amortize,
                        last_amortized_date, last_reconciled_at,
                        tax_interest_category, notes
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, TRUE, %s, NOW(), %s, %s)
                    ON CONFLICT (account_id) DO UPDATE SET
                        apr = EXCLUDED.apr,
                        scheduled_payment = EXCLUDED.scheduled_payment,
                        escrow_monthly = EXCLUDED.escrow_monthly,
                        pmi_monthly = EXCLUDED.pmi_monthly,
                        escrow_balance = COALESCE(EXCLUDED.escrow_balance, fin.debt_profiles.escrow_balance),
                        property_tax_monthly = EXCLUDED.property_tax_monthly,
                        insurance_monthly = EXCLUDED.insurance_monthly,
                        payoff_date = COALESCE(EXCLUDED.payoff_date, fin.debt_profiles.payoff_date),
                        payment_match_pattern = EXCLUDED.payment_match_pattern,
                        auto_amortize = TRUE,
                        last_amortized_date = GREATEST(
                            COALESCE(fin.debt_profiles.last_amortized_date, '1900-01-01'::date),
                            EXCLUDED.last_amortized_date
                        ),
                        last_reconciled_at = NOW(),
                        tax_interest_category = EXCLUDED.tax_interest_category,
                        updated_at = NOW()
                    """,
                    (
                        aid,
                        eff_apr,
                        eff_sched,
                        eff_escrow,
                        eff_pmi,
                        eff_escrow_bal,
                        eff_prop_tax,
                        eff_ins,
                        eff_payoff,
                        eff_pattern,
                        eff_amort_date,
                        eff_tax_cat,
                        str(existing_dp["notes"]) if existing_dp else "",
                    ),
                )
                await cur.execute(
                    """
                    INSERT INTO fin.debt_reconciliations (
                        account_id, reconcile_date, kind, previous_balance, new_balance,
                        payment_amount, principal_paid, interest_paid, escrow_paid, notes
                    )
                    VALUES (%s, %s, 'statement_upload', %s, %s, %s, %s, %s, %s, %s)
                    """,
                    (
                        aid,
                        statement_date,
                        prev_bal,
                        new_bal,
                        total_amount if total_amount > Decimal("0") else None,
                        q2(monthly_principal) if monthly_principal is not None else q2(prev_bal - new_bal),
                        q2(monthly_interest) if monthly_interest is not None else None,
                        q2(eff_escrow + eff_pmi) if (eff_escrow + eff_pmi) > Decimal("0") else None,
                        f"Reconciled from {provider_name} PITI statement (#{stmt_id})",
                    ),
                )
                await cur.execute(
                    """
                    INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
                    VALUES (%s, %s, %s, 'manual')
                    ON CONFLICT (account_id, snapshot_date)
                    DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
                    """,
                    (aid, statement_date, new_bal),
                )
                reconciled_debt = {
                    "account_id": aid,
                    "account_name": str(debt_acct["name"]),
                    "previous_balance": float(prev_bal),
                    "new_balance": float(new_bal),
                    "escrow_monthly": float(eff_escrow),
                    "pmi_monthly": float(eff_pmi),
                }

    return (
        "fin.bill_statements",
        stmt_id,
        serialize_row(stmt) or {},
        {
            "recurring_bill_id": recurring_bill_id,
            "reconciled_debt": reconciled_debt,
        },
    )


async def apply_intake_document(
    conn: Any,
    doc_id: int,
    overrides: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """Merge user overrides onto an intake document and apply it into the target financial table."""
    async with conn.cursor() as cur:
        await cur.execute("SELECT * FROM ops.intake_documents WHERE id = %s", (doc_id,))
        doc = await cur.fetchone()
    if not doc:
        raise ValueError(f"Intake document {doc_id} not found.")

    extracted = doc.get("extracted_json") if isinstance(doc.get("extracted_json"), dict) else {}
    merged = _merge_extracted(extracted, overrides)

    detected_type = str(
        (overrides or {}).get("detected_type") or doc.get("detected_type") or doc.get("hint_type") or ""
    ).strip().lower()
    if detected_type not in _VALID_INTAKE_TYPES:
        raise ValueError(f"Unsupported or undetermined document type: {detected_type!r}")

    if detected_type == "paystub":
        target_table, target_id, record, extra = await _apply_paystub(conn, doc, merged)
    elif detected_type == "tax_form":
        target_table, target_id, record, extra = await _apply_tax_form(conn, doc, merged)
    elif detected_type == "receipt":
        target_table, target_id, record, extra = await _apply_receipt(conn, doc, merged)
    else:
        target_table, target_id, record, extra = await _apply_bill_statement(conn, doc, merged)

    async with conn.cursor() as cur:
        await cur.execute(
            """
            UPDATE ops.intake_documents
            SET detected_type = %s,
                extracted_json = %s::jsonb,
                status = 'applied',
                target_table = %s,
                target_id = %s,
                error_message = '',
                updated_at = NOW()
            WHERE id = %s
            RETURNING id, source, hint_type, detected_type, filename, mime_type,
                      user_instructions, status, extracted_json, confidence,
                      target_table, target_id, created_at, updated_at
            """,
            (detected_type, json.dumps(merged, default=str), target_table, target_id, doc_id),
        )
        updated_doc = await cur.fetchone()
    await conn.commit()

    return {
        "ok": True,
        "doc_id": doc_id,
        "detected_type": detected_type,
        "status": "applied",
        "target_table": target_table,
        "target_id": target_id,
        "record": record,
        "document": serialize_row(updated_doc) or {},
        **extra,
    }


async def valuate_asset_with_gemini(
    conn: Any,
    account_id: int,
    settings: Settings,
) -> dict[str, Any]:
    """Valuate a physical asset via Gemini Google Search grounding with a ±15% sanity guardrail."""
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT a.id, a.code, a.name, a.account_type, a.current_balance,
                   p.asset_class, p.address, p.zip_code, p.bedrooms, p.bathrooms, p.sqft,
                   p.vin, p.year, p.make, p.model, p.trim, p.mileage, p.condition, p.notes
            FROM fin.accounts a
            LEFT JOIN fin.asset_profiles p ON p.account_id = a.id
            WHERE a.id = %s
            """,
            (account_id,),
        )
        asset = await cur.fetchone()
    if not asset:
        raise ValueError(f"Asset account {account_id} not found.")

    api_key, model = await resolve_gemini_config(conn, settings)
    if not api_key:
        raise GeminiWorkerError("Gemini API key is not configured.")

    asset_class = str(asset.get("asset_class") or asset.get("account_type") or "other")
    prev_balance = q2(to_decimal(asset.get("current_balance")))

    details = {
        "account_name": asset["name"],
        "asset_class": asset_class,
        "current_recorded_value": float(prev_balance),
        "address": asset.get("address") or "",
        "zip_code": asset.get("zip_code") or "",
        "bedrooms": asset.get("bedrooms"),
        "bathrooms": float(asset["bathrooms"]) if asset.get("bathrooms") is not None else None,
        "sqft": asset.get("sqft"),
        "vin": asset.get("vin") or "",
        "year": asset.get("year"),
        "make": asset.get("make") or "",
        "model": asset.get("model") or "",
        "trim": asset.get("trim") or "",
        "mileage": asset.get("mileage"),
        "condition": asset.get("condition") or "good",
        "notes": asset.get("notes") or "",
    }
    prompt = (
        "Estimate the current fair market value (USD) for this household asset using Google Search "
        "(KBB, Edmunds, JD Power, RVTrader, Zillow, Redfin, Realtor.com, or comparable local listings "
        "as appropriate for the asset class).\n\n"
        f"Asset details:\n{json.dumps(details, indent=2)}\n\n"
        "Respond with ONLY a JSON object (no extra prose) matching:\n"
        '{"estimated_value": 0, "low_value": 0, "high_value": 0, "summary": "2-3 sentence rationale citing comps/ranges"}'
    )

    res = await call_gemini(
        api_key,
        model,
        [{"text": prompt}],
        system_instruction="You are a conservative asset valuation analyst. Return valid JSON only.",
        use_google_search=True,
        json_mode=False,
        timeout=75.0,
    )
    parsed = res.get("parsed")
    if not isinstance(parsed, dict):
        raise GeminiWorkerError("Gemini valuation response did not contain valid JSON.")

    est_val = q2(to_decimal(parsed.get("estimated_value")))
    if est_val <= Decimal("0"):
        raise GeminiWorkerError("Gemini returned a non-positive valuation estimate.")
    low_val = _parse_optional_decimal(parsed.get("low_value"))
    high_val = _parse_optional_decimal(parsed.get("high_value"))
    summary = str(parsed.get("summary") or res.get("text") or "").strip()[:1500]
    citations = res.get("citations") or []

    # ±15% sanity guardrail vs previous current_balance
    pct_change: Decimal | None = None
    if prev_balance > Decimal("0"):
        pct_change = abs(est_val - prev_balance) / prev_balance
    exceeds_guardrail = pct_change is not None and pct_change > Decimal("0.15")
    val_status = "needs_review" if exceeds_guardrail else "applied"

    async with conn.cursor() as cur:
        await cur.execute(
            """
            INSERT INTO fin.asset_valuations (
                account_id, valuation_date, estimated_value, low_value, high_value,
                source, status, summary, citations
            )
            VALUES (%s, CURRENT_DATE, %s, %s, %s, 'gemini_search', %s, %s, %s::jsonb)
            RETURNING *
            """,
            (
                account_id,
                est_val,
                low_val,
                high_val,
                val_status,
                summary,
                json.dumps(citations),
            ),
        )
        valuation = await cur.fetchone()

        if val_status == "applied":
            await cur.execute(
                """
                UPDATE fin.accounts
                SET current_balance = %s, updated_at = NOW()
                WHERE id = %s
                """,
                (est_val, account_id),
            )
            await cur.execute(
                """
                INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
                VALUES (%s, CURRENT_DATE, %s, 'gemini_valuation')
                ON CONFLICT (account_id, snapshot_date) DO UPDATE SET
                    balance = EXCLUDED.balance,
                    source = EXCLUDED.source
                """,
                (account_id, est_val),
            )
        else:
            delta_pct = round(float(pct_change or 0) * 100, 1)
            await cur.execute(
                """
                INSERT INTO ops.ai_insights (kind, severity, title, body, source, metadata)
                VALUES ('asset_valuation', 'warning', %s, %s, 'gemini_api', %s::jsonb)
                """,
                (
                    f"Valuation review needed: {asset['name']} ({delta_pct:+.1f}%)",
                    f"Gemini estimated {asset['name']} at ${est_val:,.2f} vs recorded ${prev_balance:,.2f} "
                    f"(exceeds ±15% guardrail). {summary}",
                    json.dumps(
                        {
                            "account_id": account_id,
                            "valuation_id": int(valuation["id"]),
                            "previous_balance": float(prev_balance),
                            "estimated_value": float(est_val),
                        }
                    ),
                ),
            )

        await cur.execute(
            """
            UPDATE fin.asset_profiles
            SET last_valuated_at = NOW(), updated_at = NOW()
            WHERE account_id = %s
            """,
            (account_id,),
        )
    await conn.commit()

    return {
        "ok": True,
        "account_id": account_id,
        "status": val_status,
        "guardrail_triggered": exceeds_guardrail,
        "previous_balance": float(prev_balance),
        "estimated_value": float(est_val),
        "valuation": serialize_row(valuation) or {},
        "citations": citations,
    }


async def run_monthly_budget_review(
    conn: Any,
    month_start: date,
    settings: Settings,
) -> dict[str, Any]:
    """Generate a concise household budget review for ``month_start`` and store in ``ops.ai_insights``."""
    m_start = month_start.replace(day=1)
    m_end = next_month_start(m_start)

    api_key, model = await resolve_gemini_config(conn, settings)
    if not api_key:
        raise GeminiWorkerError("Gemini API key is not configured.")

    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT l.name, l.item_kind, l.cut_flexibility, l.expected_amount, l.actual_amount,
                   l.is_paid, l.price_changed, l.previous_amount
            FROM fin.monthly_budget_lines l
            JOIN fin.monthly_budgets b ON b.id = l.monthly_budget_id
            WHERE b.budget_month = %s
            ORDER BY l.sort_order ASC, l.id ASC
            """,
            (m_start,),
        )
        budget_lines = serialize_rows(await cur.fetchall())

        await cur.execute(
            """
            SELECT name, item_kind, cadence, cut_flexibility, expected_amount,
                   previous_expected_amount, price_review_status
            FROM fin.recurring_bills
            WHERE is_active = TRUE
            ORDER BY sort_order ASC, id ASC
            """
        )
        recurring_bills = serialize_rows(await cur.fetchall())

        await cur.execute(
            """
            SELECT COALESCE(c.name, 'Uncategorized') AS category,
                   COALESCE(c.group_name, 'Other') AS group_name,
                   COUNT(*) AS tx_count,
                   ROUND(SUM(ABS(t.amount)), 2) AS total_spent
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            LEFT JOIN fin.categories c ON c.id = t.category_id
            WHERE a.is_active = TRUE
              AND t.is_transfer = FALSE
              AND t.amount < 0
              AND t.posted_date >= %s AND t.posted_date < %s
            GROUP BY 1, 2
            ORDER BY total_spent DESC
            LIMIT 25
            """,
            (m_start, m_end),
        )
        spending_by_cat = serialize_rows(await cur.fetchall())

        await cur.execute(
            """
            SELECT COALESCE(SUM(t.amount), 0) AS total_income
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            WHERE a.is_active = TRUE
              AND t.is_transfer = FALSE
              AND t.amount > 0
              AND t.posted_date >= %s AND t.posted_date < %s
            """,
            (m_start, m_end),
        )
        inc_row = await cur.fetchone()
        total_income = float(to_decimal((inc_row or {}).get("total_income")))

    price_changed = [
        b
        for b in recurring_bills
        if b.get("price_review_status") == "needs_review"
        or (
            b.get("previous_expected_amount") is not None
            and b.get("previous_expected_amount") != b.get("expected_amount")
        )
    ]

    context = {
        "month": m_start.strftime("%Y-%m"),
        "total_income_recorded": total_income,
        "monthly_budget_lines": budget_lines[:60],
        "variable_buckets": [b for b in recurring_bills if b.get("item_kind") == "variable_bucket"],
        "price_changed_bills": price_changed,
        "spending_by_category": spending_by_cat,
    }
    prompt = (
        "Review this household's monthly budget and spending snapshot. Focus on: "
        "(1) bills that changed price, (2) variable buckets over/under pace, "
        "(3) discretionary spending opportunities ('easy_to_cut' items or top discretionary categories), "
        "and (4) 3 concrete actions for next month.\n\n"
        f"Snapshot:\n{json.dumps(context, default=str)}\n\n"
        "Return JSON:\n"
        '{"title": "short headline", "severity": "info|tip|warning|alert", '
        '"body": "concise markdown summary (max 220 words)", '
        '"estimated_monthly_savings": 0.0, "highlights": ["..."], "action_items": ["..."]}'
    )

    res = await call_gemini(
        api_key,
        model,
        [{"text": prompt}],
        system_instruction="You are a concise, practical household CFP and budget coach.",
        use_google_search=False,
        json_mode=True,
        timeout=60.0,
    )
    parsed = res.get("parsed")
    if not isinstance(parsed, dict):
        parsed = {"title": f"Budget Review ({m_start:%b %Y})", "body": res.get("text") or "Review complete."}

    severity = str(parsed.get("severity") or "tip").strip().lower()
    if severity not in _VALID_SEVERITIES:
        severity = "tip"
    title = str(parsed.get("title") or f"Monthly Budget Review — {m_start:%B %Y}").strip()[:180]
    body = str(parsed.get("body") or "").strip() or "No significant variances detected."
    est_savings = _parse_optional_decimal(parsed.get("estimated_monthly_savings"))

    metadata = {
        "month": m_start.strftime("%Y-%m"),
        "highlights": parsed.get("highlights") if isinstance(parsed.get("highlights"), list) else [],
        "action_items": parsed.get("action_items") if isinstance(parsed.get("action_items"), list) else [],
        "model": res.get("model"),
    }

    async with conn.cursor() as cur:
        await cur.execute(
            """
            INSERT INTO ops.ai_insights (
                kind, severity, title, body, estimated_monthly_savings, source, metadata
            )
            VALUES ('budget_review', %s, %s, %s, %s, 'gemini_api', %s::jsonb)
            RETURNING *
            """,
            (severity, title, body, est_savings, json.dumps(metadata, default=str)),
        )
        insight = await cur.fetchone()
    await conn.commit()
    return serialize_row(insight) or {}


async def run_retirement_goal_review(conn: Any, settings: Settings) -> dict[str, Any]:
    """Evaluate retirement plan alignment against live balances, 401k flow, and prior goal history."""
    api_key, model = await resolve_gemini_config(conn, settings)
    if not api_key:
        raise GeminiWorkerError("Gemini API key is not configured.")

    async with conn.cursor() as cur:
        await cur.execute("SELECT * FROM fin.retirement_plans ORDER BY id ASC LIMIT 1")
        plan = await cur.fetchone()
        if not plan:
            await cur.execute("INSERT INTO fin.retirement_plans DEFAULT VALUES RETURNING *")
            plan = await cur.fetchone()
        plan_id = int(plan["id"])

        await cur.execute(
            """
            SELECT name, account_type, current_balance
            FROM fin.accounts
            WHERE is_active = TRUE
              AND account_type IN ('investment', 'retirement')
            ORDER BY current_balance DESC
            """
        )
        invest_accounts = serialize_rows(await cur.fetchall())

        await cur.execute(
            """
            SELECT pay_date, earner_name, trad_401k, roth_401k, employer_401k_match, hsa_employee, hsa_employer
            FROM fin.paystubs
            WHERE pay_date >= CURRENT_DATE - INTERVAL '365 days'
            ORDER BY pay_date DESC
            LIMIT 48
            """
        )
        recent_paystubs = serialize_rows(await cur.fetchall())

        await cur.execute(
            """
            SELECT earner_name, pay_cadence, retirement_contrib_per_paycheck, employer_match_per_paycheck
            FROM fin.income_sources
            WHERE is_active = TRUE
            """
        )
        income_sources = serialize_rows(await cur.fetchall())

        await cur.execute(
            """
            SELECT id, goal_statement, target_retirement_date, target_monthly_income_today,
                   ai_alignment_score, ai_review_summary, created_at
            FROM fin.retirement_goal_history
            WHERE retirement_plan_id = %s
            ORDER BY created_at DESC, id DESC
            LIMIT 25
            """,
            (plan_id,),
        )
        goal_history = serialize_rows(await cur.fetchall())

    total_invested = sum(float(a.get("current_balance") or 0) for a in invest_accounts)
    context = {
        "plan": serialize_row(plan),
        "total_investment_and_retirement_balance": round(total_invested, 2),
        "accounts": invest_accounts,
        "recent_paystubs_401k": recent_paystubs,
        "income_sources": income_sources,
        "goal_history_newest_first": goal_history,
    }

    prompt = (
        "Evaluate this household's retirement trajectory and goal alignment. "
        "Explicitly compare the current plan and goal statement with any prior entries in "
        "goal_history_newest_first to note how their goals or retirement timeline have shifted.\n\n"
        f"Data:\n{json.dumps(context, default=str)}\n\n"
        "Return JSON:\n"
        '{"alignment_score": 0, "severity": "info|tip|warning", '
        '"summary": "concise alignment & goal-shift assessment (max 220 words)", '
        '"recommendations": ["concrete action 1", "concrete action 2", "concrete action 3"]}'
    )

    res = await call_gemini(
        api_key,
        model,
        [{"text": prompt}],
        system_instruction="You are a fiduciary retirement planner. Score alignment 0-100 honestly and concisely.",
        use_google_search=False,
        json_mode=True,
        timeout=60.0,
    )
    parsed = res.get("parsed")
    if not isinstance(parsed, dict):
        parsed = {"alignment_score": 70, "summary": res.get("text") or "", "recommendations": []}

    try:
        score = max(0, min(100, int(round(float(parsed.get("alignment_score", 70))))))
    except (TypeError, ValueError):
        score = 70
    summary = str(parsed.get("summary") or "").strip() or "Retirement goal review completed."
    recs = parsed.get("recommendations") if isinstance(parsed.get("recommendations"), list) else []
    recs_clean = [str(r).strip() for r in recs if str(r).strip()][:8]
    severity = str(parsed.get("severity") or "info").strip().lower()
    if severity not in _VALID_SEVERITIES:
        severity = "info"

    async with conn.cursor() as cur:
        if goal_history:
            latest_id = int(goal_history[0]["id"])
            await cur.execute(
                """
                UPDATE fin.retirement_goal_history
                SET ai_alignment_score = %s,
                    ai_review_summary = %s,
                    ai_recommendations = %s::jsonb
                WHERE id = %s
                RETURNING *
                """,
                (score, summary, json.dumps(recs_clean), latest_id),
            )
            hist_row = await cur.fetchone()
        else:
            await cur.execute(
                """
                INSERT INTO fin.retirement_goal_history (
                    retirement_plan_id, goal_statement, target_retirement_date,
                    target_monthly_income_today, ai_alignment_score, ai_review_summary, ai_recommendations
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s::jsonb)
                RETURNING *
                """,
                (
                    plan_id,
                    str(plan.get("goal_statement") or "Primary household retirement goal"),
                    plan.get("target_retirement_date"),
                    plan.get("target_monthly_income_today"),
                    score,
                    summary,
                    json.dumps(recs_clean),
                ),
            )
            hist_row = await cur.fetchone()

        await cur.execute(
            """
            INSERT INTO ops.ai_insights (kind, severity, title, body, source, metadata)
            VALUES ('retirement_review', %s, %s, %s, 'gemini_api', %s::jsonb)
            RETURNING *
            """,
            (
                severity,
                f"Retirement Goal Review (Alignment: {score}/100)",
                summary,
                json.dumps(
                    {
                        "retirement_plan_id": plan_id,
                        "history_id": int(hist_row["id"]),
                        "alignment_score": score,
                        "recommendations": recs_clean,
                        "total_invested": round(total_invested, 2),
                    }
                ),
            ),
        )
        insight = await cur.fetchone()
    await conn.commit()

    return {
        "ok": True,
        "alignment_score": score,
        "history": serialize_row(hist_row) or {},
        "insight": serialize_row(insight) or {},
    }


async def run_tax_strategy_audit(
    conn: Any,
    tax_year: int,
    settings: Settings,
) -> dict[str, Any]:
    """Audit paystubs, ledger deductions, debts, and tax profile to suggest 2-5 tax adjustments."""
    api_key, model = await resolve_gemini_config(conn, settings)
    if not api_key:
        raise GeminiWorkerError("Gemini API key is not configured.")

    year_start = date(tax_year, 1, 1)
    year_end = date(tax_year + 1, 1, 1)

    async with conn.cursor() as cur:
        await cur.execute("SELECT * FROM fin.tax_year_profiles WHERE tax_year = %s", (tax_year,))
        profile = serialize_row(await cur.fetchone()) or {
            "tax_year": tax_year,
            "filing_status": "mfj",
            "dependents": [],
            "state_residency": [{"state": "ID", "income_share": 1.0}],
        }

        await cur.execute(
            """
            SELECT earner_name, state_code, COUNT(*) AS stub_count,
                   SUM(gross_pay) AS gross_pay,
                   SUM(federal_tax_withheld) AS federal_tax_withheld,
                   SUM(state_tax_withheld) AS state_tax_withheld,
                   SUM(trad_401k) AS trad_401k,
                   SUM(roth_401k) AS roth_401k,
                   SUM(hsa_employee) AS hsa_employee,
                   SUM(hsa_employer) AS hsa_employer,
                   SUM(fsa_dependent_care) AS fsa_dependent_care,
                   SUM(health_insurance) AS health_insurance,
                   SUM(bonus_pay) AS bonus_pay
            FROM fin.paystubs
            WHERE pay_date >= %s AND pay_date < %s
            GROUP BY earner_name, state_code
            """,
            (year_start, year_end),
        )
        paystub_summary = serialize_rows(await cur.fetchall())

        await cur.execute(
            """
            SELECT form_type, issuer_name, recipient_name, state_code, extracted_fields
            FROM fin.tax_documents
            WHERE tax_year = %s
            ORDER BY id ASC
            """,
            (tax_year,),
        )
        tax_docs = serialize_rows(await cur.fetchall())

        # Scan ledger for deductible/credit-eligible categories & keywords
        await cur.execute(
            """
            SELECT t.posted_date, t.amount, t.merchant_name, t.description,
                   COALESCE(c.name, '') AS category_name
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            LEFT JOIN fin.categories c ON c.id = t.category_id
            WHERE a.is_active = TRUE
              AND t.is_transfer = FALSE
              AND t.amount < 0
              AND t.posted_date >= %s AND t.posted_date < %s
              AND (
                  LOWER(t.merchant_name || ' ' || t.description || ' ' || COALESCE(c.name, '')) ~
                  '(babysit|childcare|daycare|preschool|nanny|charit|donat|church|tith|529|idaho ideal|property tax|county treas|medical|dental|vision|hospital|clinic|pharmacy|hsa|student loan|mortgage)'
              )
            ORDER BY ABS(t.amount) DESC
            LIMIT 80
            """,
            (year_start, year_end),
        )
        potential_deductions = serialize_rows(await cur.fetchall())

        await cur.execute(
            """
            SELECT a.name, a.account_type, a.current_balance, d.apr, d.scheduled_payment,
                   d.tax_interest_category
            FROM fin.debt_profiles d
            JOIN fin.accounts a ON a.id = d.account_id
            WHERE a.is_active = TRUE
            """
        )
        debts = serialize_rows(await cur.fetchall())

        await cur.execute(
            "SELECT id, title, adjustment_type FROM fin.tax_adjustments WHERE tax_year = %s",
            (tax_year,),
        )
        existing_adjustments = serialize_rows(await cur.fetchall())

    existing_titles = {str(r["title"]).strip().lower() for r in existing_adjustments}
    context = {
        "tax_year": tax_year,
        "profile": profile,
        "paystub_summary": paystub_summary,
        "tax_documents": tax_docs,
        "ledger_potential_deductions": potential_deductions,
        "debts": debts,
        "existing_adjustment_titles": sorted(existing_titles),
    }

    prompt = (
        f"Perform a practical US federal + state tax strategy audit for tax year {tax_year}. "
        "Identify 2 to 5 concrete, non-duplicate tax strategies (e.g., maxing traditional 401(k), "
        "HSA contribution room, state 529 deduction, Form 2441 dependent care credit/FSA, charitable giving, "
        "mortgage/student loan interest, or W-4 withholding adjustment). "
        "Do NOT repeat anything in existing_adjustment_titles.\n\n"
        f"Household Tax Snapshot:\n{json.dumps(context, default=str)}\n\n"
        "Return JSON:\n"
        '{"summary": "2-sentence overview", "strategies": ['
        '{"title": "string", "description": "actionable explanation", '
        '"adjustment_type": "pretax_401k|hsa_contrib|state_529|dependent_care_2441|charitable|mortgage_interest|student_loan_interest|other_deduction|other_credit|w4_extra_withholding", '
        '"amount": 0.0, "state_code": "ID or UT or empty", '
        '"estimated_federal_savings": 0.0, "estimated_state_savings": 0.0}]}'
    )

    res = await call_gemini(
        api_key,
        model,
        [{"text": prompt}],
        system_instruction="You are a CPA tax strategist specializing in US federal 1040 and Idaho/Utah state taxes.",
        use_google_search=False,
        json_mode=True,
        timeout=75.0,
    )
    parsed = res.get("parsed")
    if not isinstance(parsed, dict):
        raise GeminiWorkerError("Gemini tax audit response did not contain valid JSON.")

    strategies = parsed.get("strategies")
    if not isinstance(strategies, list):
        strategies = []
    overview = str(parsed.get("summary") or "").strip()

    created: list[dict[str, Any]] = []
    skipped = 0
    async with conn.cursor() as cur:
        for item in strategies[:5]:
            if not isinstance(item, dict):
                continue
            title = str(item.get("title") or "").strip()[:180]
            if not title:
                continue
            norm_title = title.lower()
            if norm_title in existing_titles:
                skipped += 1
                continue
            existing_titles.add(norm_title)

            adj_type = str(item.get("adjustment_type") or "other_deduction").strip().lower()
            if adj_type not in _VALID_TAX_ADJUSTMENT_TYPES:
                adj_type = "other_deduction"

            await cur.execute(
                """
                INSERT INTO fin.tax_adjustments (
                    tax_year, title, description, adjustment_type, amount,
                    state_code, estimated_federal_savings, estimated_state_savings,
                    is_applied, source
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, FALSE, 'ai')
                RETURNING *
                """,
                (
                    tax_year,
                    title,
                    str(item.get("description") or "").strip(),
                    adj_type,
                    q2(to_decimal(item.get("amount"))),
                    str(item.get("state_code") or "").strip().upper()[:10],
                    q2(to_decimal(item.get("estimated_federal_savings"))),
                    q2(to_decimal(item.get("estimated_state_savings"))),
                ),
            )
            created.append(serialize_row(await cur.fetchone()) or {})

        if created:
            total_sav = sum(
                float(c.get("estimated_federal_savings") or 0) + float(c.get("estimated_state_savings") or 0)
                for c in created
            )
            await cur.execute(
                """
                INSERT INTO ops.ai_insights (
                    kind, severity, title, body, estimated_monthly_savings, source, metadata
                )
                VALUES ('tax_strategy', 'tip', %s, %s, %s, 'gemini_api', %s::jsonb)
                """,
                (
                    f"{tax_year} Tax Strategy Audit: {len(created)} new ideas (~${total_sav:,.0f} est. savings)",
                    overview or "New AI tax adjustment suggestions are ready to toggle in the Taxes tab.",
                    q2(Decimal(str(total_sav / 12))) if total_sav > 0 else None,
                    json.dumps({"tax_year": tax_year, "adjustment_ids": [c["id"] for c in created]}),
                ),
            )
    await conn.commit()

    return {
        "ok": True,
        "tax_year": tax_year,
        "summary": overview,
        "created": created,
        "skipped_duplicates": skipped,
    }
