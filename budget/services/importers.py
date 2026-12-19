"""Importers for OFX/QFX bank exports, multi-bank CSV files, and Family Budget XLSX workbooks."""

from __future__ import annotations

import csv
import hashlib
import html
import io
import json
import re
from datetime import date, datetime, timedelta
from decimal import Decimal
from typing import Any

import openpyxl

from budget.services.calculators import q2, to_decimal
from budget.services.simplefin import infer_account_type

EXCEL_EPOCH = date(1899, 12, 30)

VALID_TX_SOURCES = frozenset({"simplefin", "csv", "ofx", "manual", "receipt"})

_DATE_FORMATS = (
    "%Y-%m-%d",
    "%m/%d/%Y",
    "%m/%d/%y",
    "%Y/%m/%d",
    "%m-%d-%Y",
    "%m-%d-%y",
    "%b %d, %Y",
    "%B %d, %Y",
    "%d-%b-%Y",
    "%d-%b-%y",
)

_TRUTHY_PAID = frozenset({"x", "y", "yes", "paid", "true", "1", "✓", "✔", "done", "ok"})

_STMTTRN_RE = re.compile(r"<STMTTRN>(.*?)</STMTTRN>", re.IGNORECASE | re.DOTALL)


def _extract_ofx_tag(block: str, tag: str) -> str:
    """Extract a tag value from an OFX SGML or XML block."""
    pattern = re.compile(
        rf"<{tag}>(.*?)(?:</{tag}>|(?=<[A-Za-z/])|\r|\n|$)",
        re.IGNORECASE | re.DOTALL,
    )
    match = pattern.search(block)
    if not match:
        return ""
    return html.unescape(match.group(1)).strip()


def _parse_ofx_date(raw: str) -> date | None:
    cleaned = raw.strip()
    if len(cleaned) < 8 or not cleaned[:8].isdigit():
        return None
    try:
        return date(int(cleaned[0:4]), int(cleaned[4:6]), int(cleaned[6:8]))
    except ValueError:
        return None


def parse_ofx_qfx(content: str) -> list[dict[str, Any]]:
    """Parse OFX or QFX (SGML or XML) bank/credit card statements into normalized transaction dicts."""
    if not content or not content.strip():
        return []

    rows: list[dict[str, Any]] = []
    seen_fallback_keys: dict[tuple[str, str, str], int] = {}

    for match in _STMTTRN_RE.finditer(content):
        block = match.group(1)
        fitid = _extract_ofx_tag(block, "FITID")
        dtposted_raw = _extract_ofx_tag(block, "DTPOSTED")
        dtuser_raw = _extract_ofx_tag(block, "DTUSER")
        trnamt_raw = _extract_ofx_tag(block, "TRNAMT")
        name = _extract_ofx_tag(block, "NAME")
        memo = _extract_ofx_tag(block, "MEMO")
        trntype = _extract_ofx_tag(block, "TRNTYPE")
        checknum = _extract_ofx_tag(block, "CHECKNUM")

        posted_date = _parse_ofx_date(dtposted_raw)
        transacted_date = _parse_ofx_date(dtuser_raw) if dtuser_raw else None
        if posted_date is None:
            posted_date = transacted_date
        if posted_date is None or not trnamt_raw:
            continue

        amount = q2(to_decimal(trnamt_raw))
        merchant_name = (name or memo or trntype or "Unknown").strip()[:255]
        if memo and name and memo.lower() not in name.lower():
            description = f"{name} — {memo}"[:500]
        else:
            description = (memo or name or merchant_name)[:500]

        if fitid:
            external_id = fitid
        else:
            key = (posted_date.isoformat(), f"{amount:.2f}", description.lower())
            occ = seen_fallback_keys.get(key, 0) + 1
            seen_fallback_keys[key] = occ
            digest = hashlib.sha256(f"{key[0]}|{key[1]}|{key[2]}|{occ}".encode()).hexdigest()[:24]
            external_id = f"ofx:{digest}"

        raw_payload: dict[str, Any] = {
            "FITID": fitid,
            "DTPOSTED": dtposted_raw,
            "TRNAMT": trnamt_raw,
            "NAME": name,
            "MEMO": memo,
            "TRNTYPE": trntype,
        }
        if checknum:
            raw_payload["CHECKNUM"] = checknum

        rows.append(
            {
                "external_id": external_id,
                "posted_date": posted_date,
                "transacted_date": transacted_date,
                "amount": amount,
                "merchant_name": merchant_name,
                "description": description,
                "is_pending": False,
                "raw_payload": raw_payload,
            }
        )

    return rows


def _parse_date_string(raw: str) -> date | None:
    cleaned = raw.strip()
    if not cleaned:
        return None
    # Handle ISO timestamp prefixes like 2026-01-15T12:30:00Z
    if len(cleaned) >= 10 and cleaned[4] == "-" and cleaned[7] == "-":
        try:
            return date.fromisoformat(cleaned[:10])
        except ValueError:
            pass
    for fmt in _DATE_FORMATS:
        try:
            return datetime.strptime(cleaned, fmt).date()
        except ValueError:
            continue
    return None


def _looks_like_decimal(raw: str) -> bool:
    cleaned = raw.strip().replace("$", "").replace(",", "").replace(" ", "")
    if cleaned.startswith("(") and cleaned.endswith(")"):
        cleaned = "-" + cleaned[1:-1]
    if not cleaned:
        return False
    return bool(re.fullmatch(r"[+-]?\d+(?:\.\d+)?", cleaned))


def _is_headerless_wells_fargo(row: list[str]) -> bool:
    """Detect Wells Fargo headerless CSV format: Date, Amount, '*', CheckNum, Description."""
    if len(row) < 5:
        return False
    return _parse_date_string(row[0]) is not None and _looks_like_decimal(row[1])


def _find_col(headers_norm: list[str], candidates: tuple[str, ...]) -> int | None:
    for cand in candidates:
        if cand in headers_norm:
            return headers_norm.index(cand)
    for idx, hdr in enumerate(headers_norm):
        for cand in candidates:
            if cand in hdr:
                return idx
    return None


def _synth_csv_external_id(
    posted_date: date,
    amount: Decimal,
    description: str,
    occurrence_counter: dict[tuple[str, str, str], int],
) -> str:
    norm_desc = re.sub(r"\s+", " ", description.strip().lower())
    key = (posted_date.isoformat(), f"{amount:.2f}", norm_desc)
    occ = occurrence_counter.get(key, 0) + 1
    occurrence_counter[key] = occ
    digest = hashlib.sha256(f"{key[0]}|{key[1]}|{key[2]}|{occ}".encode()).hexdigest()[:24]
    return f"csv:{digest}"


def parse_csv_transactions(content: str) -> list[dict[str, Any]]:
    """Auto-detect and parse Chase, Capital One, Wells Fargo, Fidelity, SoFi, and generic bank CSVs."""
    if not content or not content.strip():
        return []

    cleaned_content = content.lstrip("\ufeff")
    reader = csv.reader(io.StringIO(cleaned_content))
    non_empty_rows = [row for row in reader if any(cell.strip() for cell in row)]
    if not non_empty_rows:
        return []

    rows_out: list[dict[str, Any]] = []
    occ_counter: dict[tuple[str, str, str], int] = {}

    # Case 1: Wells Fargo headerless 5-column CSV
    if _is_headerless_wells_fargo(non_empty_rows[0]):
        for row in non_empty_rows:
            if len(row) < 2:
                continue
            posted = _parse_date_string(row[0])
            if posted is None or not _looks_like_decimal(row[1]):
                continue
            amount = q2(to_decimal(row[1]))
            desc = (row[4] if len(row) > 4 else row[-1]).strip()
            merchant = desc[:255]
            ext_id = _synth_csv_external_id(posted, amount, desc, occ_counter)
            rows_out.append(
                {
                    "external_id": ext_id,
                    "posted_date": posted,
                    "transacted_date": None,
                    "amount": amount,
                    "merchant_name": merchant,
                    "description": desc[:500],
                    "is_pending": False,
                    "raw_payload": {"format": "wells_fargo_headerless", "columns": row},
                }
            )
        return rows_out

    # Case 2: Skip pre-header metadata lines (common in Fidelity CSV exports)
    header_idx = 0
    date_header_hints = (
        "date",
        "post date",
        "posted date",
        "posting date",
        "transaction date",
        "run date",
        "trans date",
    )
    for idx, candidate in enumerate(non_empty_rows[:10]):
        lowered = [c.strip().lower() for c in candidate]
        if any(any(h in col for h in date_header_hints) for col in lowered) and len(candidate) >= 3:
            header_idx = idx
            break

    raw_headers = [c.strip() for c in non_empty_rows[header_idx]]
    headers_norm = [h.lower() for h in raw_headers]

    posted_col = _find_col(
        headers_norm,
        ("posted date", "post date", "posting date", "settlement date", "run date", "date"),
    )
    trans_col = _find_col(headers_norm, ("transaction date", "trans date"))
    if posted_col is None:
        posted_col = trans_col

    amount_col = _find_col(headers_norm, ("amount ($)", "amount", "transaction amount", "amt"))
    debit_col = _find_col(headers_norm, ("debit", "withdrawal", "outflow", "charge"))
    credit_col = _find_col(headers_norm, ("credit", "deposit", "inflow"))

    merchant_col = _find_col(headers_norm, ("merchant name", "merchant", "payee", "name", "description"))
    desc_col = _find_col(headers_norm, ("description", "memo", "action", "details", "name"))
    memo_col = _find_col(headers_norm, ("memo", "details", "notes"))
    ext_id_col = _find_col(headers_norm, ("fitid", "transaction id", "reference number", "reference"))
    status_col = _find_col(headers_norm, ("status",))

    if posted_col is None or (amount_col is None and debit_col is None and credit_col is None):
        return []

    def _cell(row: list[str], idx: int | None) -> str:
        if idx is None or idx >= len(row):
            return ""
        return row[idx].strip()

    for row in non_empty_rows[header_idx + 1 :]:
        posted_str = _cell(row, posted_col)
        trans_str = _cell(row, trans_col) if trans_col is not None else ""
        posted_date = _parse_date_string(posted_str)
        transacted_date = _parse_date_string(trans_str) if trans_str else None
        if posted_date is None:
            posted_date = transacted_date
        if posted_date is None:
            continue

        amount: Decimal | None = None
        if amount_col is not None and _looks_like_decimal(_cell(row, amount_col)):
            amount = q2(to_decimal(_cell(row, amount_col)))
        elif debit_col is not None or credit_col is not None:
            debit_str = _cell(row, debit_col)
            credit_str = _cell(row, credit_col)
            debit_val = abs(to_decimal(debit_str)) if _looks_like_decimal(debit_str) else Decimal("0")
            credit_val = abs(to_decimal(credit_str)) if _looks_like_decimal(credit_str) else Decimal("0")
            if debit_val == Decimal("0") and credit_val == Decimal("0"):
                continue
            amount = q2(credit_val - debit_val)

        if amount is None:
            continue

        merchant_raw = _cell(row, merchant_col)
        desc_raw = _cell(row, desc_col)
        memo_raw = _cell(row, memo_col)

        merchant = (merchant_raw or desc_raw or memo_raw or "Unknown")[:255]
        description = desc_raw or merchant_raw or memo_raw or merchant
        if memo_raw and memo_raw.lower() not in description.lower():
            description = f"{description} — {memo_raw}"
        description = description[:500]

        status_raw = _cell(row, status_col).lower()
        is_pending = "pending" in status_raw

        explicit_ext = _cell(row, ext_id_col)
        external_id = (
            explicit_ext
            if explicit_ext
            else _synth_csv_external_id(posted_date, amount, description, occ_counter)
        )

        raw_dict = {
            raw_headers[i] if i < len(raw_headers) else f"col_{i}": val.strip() for i, val in enumerate(row)
        }

        rows_out.append(
            {
                "external_id": external_id,
                "posted_date": posted_date,
                "transacted_date": transacted_date,
                "amount": amount,
                "merchant_name": merchant,
                "description": description,
                "is_pending": is_pending,
                "raw_payload": raw_dict,
            }
        )

    return rows_out


async def import_transactions_to_db(
    conn: Any,
    account_id: int,
    rows: list[dict[str, Any]],
    source: str,
) -> dict[str, int]:
    """Idempotently insert parsed transactions for an account into ``fin.transactions``."""
    norm_source = source.strip().lower()
    if norm_source not in VALID_TX_SOURCES:
        raise ValueError(f"Invalid transaction source: {source!r}")

    added = 0
    skipped = 0

    async with conn.cursor() as cur:
        for row in rows:
            posted = row["posted_date"]
            if isinstance(posted, str):
                posted = date.fromisoformat(posted)
            transacted = row.get("transacted_date")
            if isinstance(transacted, str):
                transacted = date.fromisoformat(transacted)

            amount = q2(to_decimal(row["amount"]))
            merchant = str(row.get("merchant_name") or "").strip()[:255]
            description = str(row.get("description") or merchant).strip()[:500]
            external_id = str(row.get("external_id") or "").strip() or None
            is_pending = bool(row.get("is_pending", False))
            raw_payload = row.get("raw_payload") if isinstance(row.get("raw_payload"), dict) else {}

            await cur.execute(
                """
                INSERT INTO fin.transactions (
                    account_id, external_id, posted_date, transacted_date,
                    amount, merchant_name, description, is_pending,
                    source, raw_payload
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s::jsonb)
                ON CONFLICT (account_id, external_id) DO NOTHING
                RETURNING id
                """,
                (
                    account_id,
                    external_id,
                    posted,
                    transacted,
                    amount,
                    merchant,
                    description,
                    is_pending,
                    norm_source,
                    json.dumps(raw_payload, default=str),
                ),
            )
            inserted = await cur.fetchone()
            if inserted:
                added += 1
            else:
                skipped += 1

    await conn.commit()
    return {"added": added, "skipped": skipped}


def _select_budget_sheet(sheet_names: list[str], requested: str | None) -> str:
    if not sheet_names:
        raise ValueError("Workbook contains no worksheets.")
    if requested:
        for name in sheet_names:
            if name == requested or name.strip().lower() == requested.strip().lower():
                return name
        raise ValueError(f"Worksheet {requested!r} not found. Available: {', '.join(sheet_names)}")

    # Prefer exact BUDGET <latest_year> / BUDGET baseline over scenario tabs (e.g. SLC BUDGET 2027)
    budget_candidates: list[tuple[int, int, str]] = []
    for name in sheet_names:
        norm = name.strip().upper()
        if "BUDGET" in norm:
            is_exact_baseline = 1 if re.fullmatch(r"BUDGET(?:\s+20\d{2})?", norm) else 0
            year_match = re.search(r"(20\d{2})", norm)
            year_score = int(year_match.group(1)) if year_match else 0
            budget_candidates.append((is_exact_baseline, year_score, name))
    if budget_candidates:
        budget_candidates.sort(key=lambda item: (item[0], item[1]), reverse=True)
        return budget_candidates[0][2]

    return sheet_names[-1]


def _cell_str(val: Any) -> str:
    if val is None:
        return ""
    if isinstance(val, datetime):
        return val.date().isoformat()
    if isinstance(val, date):
        return val.isoformat()
    return str(val).strip()


def _parse_paid_flag(val: Any) -> bool:
    if isinstance(val, bool):
        return val
    if isinstance(val, (int, float)):
        return val != 0
    return _cell_str(val).lower() in _TRUTHY_PAID


def _parse_due_day(val: Any) -> int | None:
    if val is None or val == "":
        return None
    if isinstance(val, datetime):
        return val.day
    if isinstance(val, date):
        return val.day
    if isinstance(val, (int, float)):
        day = int(val)
        if 1 <= day <= 31:
            return day
        if day > 20000:
            converted = EXCEL_EPOCH + timedelta(days=day)
            return converted.day
        return None
    raw = str(val).strip()
    match = re.match(r"^(\d{1,2})(?:st|nd|rd|th)?$", raw, re.IGNORECASE)
    if match:
        day = int(match.group(1))
        return day if 1 <= day <= 31 else None
    parsed_date = _parse_date_string(raw)
    return parsed_date.day if parsed_date else None


def _parse_excel_date_iso(val: Any) -> str | None:
    if val is None or val == "":
        return None
    if isinstance(val, datetime):
        return val.date().isoformat()
    if isinstance(val, date):
        return val.isoformat()
    if isinstance(val, (int, float)):
        num = int(val)
        if 20000 <= num <= 70000:
            return (EXCEL_EPOCH + timedelta(days=num)).isoformat()
        return None
    raw = str(val).strip()
    parsed = _parse_date_string(raw)
    if parsed:
        return parsed.isoformat()
    # Handle short month/day like "Jan 15" or "3/15"
    md_match = re.fullmatch(r"(\d{1,2})/(\d{1,2})", raw)
    if md_match:
        try:
            return date(date.today().year, int(md_match.group(1)), int(md_match.group(2))).isoformat()
        except ValueError:
            return None
    for fmt in ("%b %d", "%B %d"):
        try:
            dt = datetime.strptime(raw, fmt)
            return date(date.today().year, dt.month, dt.day).isoformat()
        except ValueError:
            continue
    return None


def _is_total_label(text: str) -> bool:
    norm = text.strip().lower()
    return norm in (
        "total",
        "monthly total",
        "yearly total",
        "annual total",
        "subtotal",
        "grand total",
        "total bills",
        "total monthly",
    ) or norm.startswith(("yearly total", "annual total", "monthly total"))


def _parse_right_side_incomes_and_retirement(
    grid: list[list[Any]],
    start_col: int,
) -> tuple[list[dict[str, Any]], dict[str, Any]]:
    """Extract right-side income rows and 401(k) / gas / scenario parameters from a budget sheet."""
    incomes: list[dict[str, Any]] = []
    params: dict[str, Any] = {}
    seen_income_keys: set[tuple[str, str]] = set()

    for r_idx, row in enumerate(grid):
        if len(row) <= start_col:
            continue
        for c in range(start_col, len(row)):
            label_raw = _cell_str(row[c])
            if not label_raw or _looks_like_decimal(label_raw):
                continue
            label_l = label_raw.lower()

            # Check for earner block: [EarnerName] | ["Pay Net"...] | [MonthlyTotal]
            if c + 2 < len(row) and "pay net" in _cell_str(row[c + 1]).lower():
                earner = label_raw.strip()
                pay_vals: list[Decimal] = []
                for sub_r in range(r_idx + 1, min(len(grid), r_idx + 5)):
                    srow = grid[sub_r]
                    if len(srow) > c + 1:
                        idx_cell = _cell_str(srow[c])
                        amt_cell = srow[c + 1]
                        if re.fullmatch(r"[1-4](?:\.0)?", idx_cell) and isinstance(
                            amt_cell, (int, float, Decimal)
                        ):
                            amt_d = to_decimal(amt_cell)
                            if amt_d > Decimal("0"):
                                pay_vals.append(q2(amt_d))
                        elif idx_cell:
                            break
                if pay_vals:
                    # Use first two regular paychecks average if semi-monthly
                    reg = pay_vals[:2] if len(pay_vals) >= 2 else pay_vals
                    per_check = q2(sum(reg, Decimal("0")) / Decimal(len(reg)))
                    key = (earner, f"{earner} Paycheck")
                    if key not in seen_income_keys:
                        seen_income_keys.add(key)
                        incomes.append(
                            {
                                "earner_name": earner,
                                "source_name": f"{earner} Paycheck",
                                "pay_cadence": "semi_monthly",
                                "net_per_paycheck": per_check,
                                "annual_bonus": Decimal("0.00"),
                                "notes": "Imported from budget workbook",
                            }
                        )
                continue

            # Check for column-header values stored in the row directly below (e.g. J Bonus, E Bonus, Estimated Miles, Est PPG, Est MPG)
            below_num: Decimal | None = None
            if r_idx + 1 < len(grid) and c < len(grid[r_idx + 1]):
                cand_below = grid[r_idx + 1][c]
                if isinstance(cand_below, (int, float, Decimal)) and not isinstance(cand_below, bool):
                    below_num = to_decimal(cand_below)

            if below_num is not None:
                if "bonus" in label_l and below_num > Decimal("0"):
                    params["annual_bonuses"] = q2(params.get("annual_bonuses", Decimal("0")) + below_num)
                    key = ("Household", label_raw)
                    if key not in seen_income_keys:
                        seen_income_keys.add(key)
                        incomes.append(
                            {
                                "earner_name": "Household",
                                "source_name": label_raw,
                                "pay_cadence": "annual_bonus",
                                "net_per_paycheck": Decimal("0.00"),
                                "annual_bonus": q2(below_num),
                                "notes": "Imported from budget workbook",
                            }
                        )
                    continue
                if "estimated miles" in label_l and below_num > Decimal("0"):
                    params["gas_miles_per_month"] = q2(below_num)
                    continue
                if label_l in ("est ppg", "ppg") and below_num > Decimal("0"):
                    params["gas_price_per_gallon"] = below_num.quantize(Decimal("0.001"))
                    continue
                if label_l in ("est mpg", "mpg") and below_num > Decimal("0"):
                    params["gas_mpg"] = q2(below_num)
                    continue

            # Look for a numeric value in the next 1-3 cells to the right
            val_num: Decimal | None = None
            for offset in (1, 2, 3):
                if c + offset < len(row):
                    candidate = row[c + offset]
                    if isinstance(candidate, (int, float, Decimal)) and not isinstance(candidate, bool):
                        val_num = to_decimal(candidate)
                        break
                    cand_s = _cell_str(candidate)
                    if cand_s.endswith("%") and _looks_like_decimal(cand_s[:-1]):
                        val_num = to_decimal(cand_s[:-1]) / Decimal("100")
                        break
                    if _looks_like_decimal(cand_s):
                        val_num = to_decimal(cand_s)
                        break

            if val_num is None:
                continue

            # Retirement / 401(k) parameters
            if any(k in label_l for k in ("401k", "401(k)", "retirement")) and any(
                k in label_l for k in ("balance", "current", "start", "value")
            ):
                params["current_balance"] = q2(val_num)
            elif label_l in ("monthly contribution", "401k monthly contribution") or (
                any(k in label_l for k in ("401k", "401(k)", "retirement"))
                and any(k in label_l for k in ("contrib", "deposit", "monthly", "paycheck"))
            ):
                if "paycheck" in label_l or "period" in label_l:
                    params["contrib_per_period"] = q2(val_num)
                else:
                    params["monthly_contrib"] = q2(val_num)
            elif "return" in label_l and "rate" in label_l:
                params["annual_return_rate"] = val_num / Decimal("100") if val_num > Decimal("1") else val_num
            elif any(k in label_l for k in ("withdrawal", "swr", "4% rule")):
                params["safe_withdrawal_rate"] = (
                    val_num / Decimal("100") if val_num > Decimal("1") else val_num
                )
            elif label_l == "years" or (
                "years" in label_l and any(k in label_l for k in ("retire", "invest", "401", "grow", "horizon"))
            ):
                if 1 <= int(val_num) <= 60:
                    params["years"] = int(val_num)
            elif ("periods" in label_l or "payments" in label_l) and ("year" in label_l or "p/yr" in label_l):
                params["periods_per_year"] = int(val_num)
            elif "miles" in label_l and ("month" in label_l or "gas" in label_l):
                params["gas_miles_per_month"] = q2(val_num)
            elif label_l in ("mpg", "avg mpg", "gas mpg") or "miles per gallon" in label_l:
                params["gas_mpg"] = q2(val_num)
            elif ("gas" in label_l or "fuel" in label_l) and ("price" in label_l or "gallon" in label_l):
                params["gas_price_per_gallon"] = val_num.quantize(Decimal("0.001"))
            elif "personal draw" in label_l or "allowance" in label_l:
                params["personal_draws_monthly"] = q2(val_num)
            elif any(
                k in label_l for k in ("income totals", "monthly net income", "total monthly income", "net monthly")
            ):
                params["monthly_net_income"] = q2(val_num)
            elif "bonus" in label_l and val_num > Decimal("0"):
                params["annual_bonuses"] = q2(params.get("annual_bonuses", Decimal("0")) + val_num)
                key = ("Household", label_raw)
                if key not in seen_income_keys:
                    seen_income_keys.add(key)
                    incomes.append(
                        {
                            "earner_name": "Household",
                            "source_name": label_raw,
                            "pay_cadence": "annual_bonus",
                            "net_per_paycheck": Decimal("0.00"),
                            "annual_bonus": q2(val_num),
                            "notes": "Imported from budget workbook",
                        }
                    )
            elif any(k in label_l for k in ("paycheck", "salary", "income", "take home")) and not any(
                skip in label_l for skip in ("total", "leftover", "remaining", "ratio", "tax")
            ):
                if val_num <= Decimal("0"):
                    continue
                cadence = "semi_monthly"
                if "biweekly" in label_l or "bi-weekly" in label_l:
                    cadence = "biweekly"
                elif "weekly" in label_l:
                    cadence = "weekly"
                elif "monthly" in label_l:
                    cadence = "monthly"
                earner = label_raw.split()[0] if len(label_raw.split()) > 1 else "Household"
                key = (earner, label_raw)
                if key not in seen_income_keys:
                    seen_income_keys.add(key)
                    incomes.append(
                        {
                            "earner_name": earner,
                            "source_name": label_raw,
                            "pay_cadence": cadence,
                            "net_per_paycheck": q2(val_num),
                            "annual_bonus": Decimal("0.00"),
                            "notes": "Imported from budget workbook",
                        }
                    )

    return incomes, params


def parse_family_budget_xlsx(
    file_bytes: bytes,
    sheet_name: str | None = None,
) -> dict[str, Any]:
    """Parse a 2025/2026 Family Budget Excel workbook into bills, sinking funds, autopay, and parameters."""
    wb = openpyxl.load_workbook(io.BytesIO(file_bytes), data_only=True, read_only=False)
    try:
        sheets_found = list(wb.sheetnames)
        selected = _select_budget_sheet(sheets_found, sheet_name)
        ws = wb[selected]
        grid: list[list[Any]] = [list(row) for row in ws.iter_rows(values_only=True)]
    finally:
        wb.close()

    def _find_header_cols(row: list[Any], *, max_col: int = 12) -> dict[str, int]:
        mapping: dict[str, int] = {}
        for idx, cell in enumerate(row[:max_col]):
            text = _cell_str(cell).lower()
            if not text:
                continue
            if text in ("order", "#", "ord"):
                mapping["order"] = idx
            elif text == "paid":
                mapping["paid"] = idx
            elif text in ("due", "due day", "due date"):
                mapping["due"] = idx
            elif text in ("date", "renewal", "renewal date"):
                mapping["date"] = idx
            elif text in ("acct", "account", "acct."):
                mapping["acct"] = idx
            elif text in ("bill", "item", "expense", "description"):
                mapping["bill"] = idx
            elif text in ("$$", "$", "amount", "cost", "budget"):
                mapping["amount"] = idx
            elif text in ("notes", "note", "comments"):
                mapping["notes"] = idx
        return mapping

    # Locate Monthly header row and Annual header row (where 'Bill' appears again)
    monthly_header_row: int | None = None
    monthly_cols: dict[str, int] = {}
    annual_header_row: int | None = None
    annual_cols: dict[str, int] = {}
    autopay_header_row: int | None = None
    autopay_cols: dict[str, int] = {}

    for r_idx, row in enumerate(grid):
        hdr = _find_header_cols(row)
        if "bill" in hdr and ("amount" in hdr or "acct" in hdr):
            if monthly_header_row is None:
                monthly_header_row = r_idx
                monthly_cols = hdr
            elif annual_header_row is None:
                annual_header_row = r_idx
                annual_cols = hdr
                continue

        # Detect Autopay / Account Directory header row
        if autopay_header_row is None and (annual_header_row is not None or r_idx >= 45):
            lowered = [_cell_str(c).lower() for c in row[:12]]
            has_account = any(c in ("account", "acct", "autopay", "merchant", "vendor") for c in lowered)
            has_address = any(c in ("address", "billing address", "portal", "url", "login") for c in lowered)
            if has_account and has_address:
                autopay_header_row = r_idx
                for idx, txt in enumerate(lowered):
                    if txt in ("merchant", "vendor", "bill", "company", "autopay"):
                        autopay_cols["merchant"] = idx
                    elif txt in ("account", "acct"):
                        autopay_cols["account"] = idx
                    elif txt in ("address", "billing address"):
                        autopay_cols["address"] = idx
                    elif txt in ("portal", "url", "website", "login"):
                        autopay_cols["portal"] = idx
                    elif txt in ("notes", "note"):
                        autopay_cols["notes"] = idx

    monthly_bills: list[dict[str, Any]] = []
    annual_bills: list[dict[str, Any]] = []
    autopay_entries: list[dict[str, Any]] = []

    def _safe_get(row: list[Any], idx: int | None) -> Any:
        if idx is None or idx >= len(row):
            return None
        return row[idx]

    # Parse Monthly Recurring Bills
    if monthly_header_row is not None:
        end_row = annual_header_row if annual_header_row is not None else len(grid)
        seq = 0
        for r_idx in range(monthly_header_row + 1, end_row):
            row = grid[r_idx]
            bill_name = _cell_str(_safe_get(row, monthly_cols.get("bill")))
            if not bill_name:
                continue
            if _is_total_label(bill_name):
                continue
            amt_raw = _safe_get(row, monthly_cols.get("amount"))
            acct_label = _cell_str(_safe_get(row, monthly_cols.get("acct")))
            if amt_raw is None and not acct_label:
                # Section banner / subtitle row
                continue
            seq += 1
            order_raw = _safe_get(row, monthly_cols.get("order"))
            try:
                sort_order = int(order_raw) if order_raw is not None and str(order_raw).strip() else seq
            except (TypeError, ValueError):
                sort_order = seq

            monthly_bills.append(
                {
                    "name": bill_name,
                    "cadence": "monthly",
                    "expected_amount": q2(to_decimal(amt_raw)),
                    "due_day": _parse_due_day(_safe_get(row, monthly_cols.get("due"))),
                    "account_label": acct_label,
                    "is_paid": _parse_paid_flag(_safe_get(row, monthly_cols.get("paid"))),
                    "sort_order": sort_order,
                    "notes": _cell_str(_safe_get(row, monthly_cols.get("notes"))),
                }
            )

    # Parse Annual / Irregular Sinking Funds
    annual_end_row = len(grid)
    if annual_header_row is not None:
        seq = 0
        limit_row = autopay_header_row if autopay_header_row is not None else len(grid)
        for r_idx in range(annual_header_row + 1, limit_row):
            row = grid[r_idx]
            row_texts = [_cell_str(c).lower() for c in row[:10]]
            if any("yearly total" in t or "annual total" in t for t in row_texts):
                annual_end_row = r_idx
                break

            bill_name = _cell_str(_safe_get(row, annual_cols.get("bill")))
            if not bill_name or _is_total_label(bill_name):
                continue

            amt_raw = _safe_get(row, annual_cols.get("amount"))
            date_col = annual_cols.get("date") if "date" in annual_cols else annual_cols.get("due")
            renewal_date = _parse_excel_date_iso(_safe_get(row, date_col))
            acct_label = _cell_str(_safe_get(row, annual_cols.get("acct")))
            if amt_raw is None and not acct_label and renewal_date is None:
                continue

            seq += 1
            annual_bills.append(
                {
                    "name": bill_name,
                    "cadence": "annual",
                    "expected_amount": q2(to_decimal(amt_raw)),
                    "renewal_date": renewal_date,
                    "account_label": acct_label,
                    "is_paid": _parse_paid_flag(_safe_get(row, annual_cols.get("paid"))),
                    "sort_order": seq,
                    "notes": _cell_str(_safe_get(row, annual_cols.get("notes"))),
                }
            )

    # Parse Autopay / Account Directory
    if autopay_header_row is not None:
        merchant_idx = autopay_cols.get("merchant")
        acct_idx = autopay_cols.get("account")
        addr_idx = autopay_cols.get("address")
        portal_idx = autopay_cols.get("portal")
        notes_idx = autopay_cols.get("notes")

        # If header had only "Account" and "Address", infer merchant from Account col or col-1
        if merchant_idx is None and acct_idx is not None:
            if acct_idx > 0 and _cell_str(grid[autopay_header_row][acct_idx - 1]):
                merchant_idx = acct_idx - 1
            else:
                merchant_idx = acct_idx
                acct_idx = None

        seen_merchants: set[str] = set()
        for r_idx in range(autopay_header_row + 1, len(grid)):
            row = grid[r_idx]
            merchant_name = _cell_str(_safe_get(row, merchant_idx))
            if not merchant_name or _is_total_label(merchant_name):
                continue
            acct_val = _cell_str(_safe_get(row, acct_idx))
            addr_val = _cell_str(_safe_get(row, addr_idx))
            portal_val = _cell_str(_safe_get(row, portal_idx))
            notes_val = _cell_str(_safe_get(row, notes_idx))
            if not any((acct_val, addr_val, portal_val, notes_val)):
                continue
            key = merchant_name.lower()
            if key in seen_merchants:
                continue
            seen_merchants.add(key)
            autopay_entries.append(
                {
                    "merchant_name": merchant_name,
                    "account_label": acct_val,
                    "billing_address_note": addr_val,
                    "portal_url": portal_val,
                    "notes": notes_val,
                }
            )
    elif annual_end_row < len(grid):
        # Fallback: scan rows after Yearly Total (especially >= row 50) for merchant/address pairs
        start_scan = max(annual_end_row + 1, 50)
        for r_idx in range(start_scan, len(grid)):
            row = grid[r_idx][:8]
            non_empty = [(i, _cell_str(c)) for i, c in enumerate(row) if _cell_str(c)]
            if len(non_empty) >= 2 and not _is_total_label(non_empty[0][1]):
                merchant_name = non_empty[0][1]
                second_val = non_empty[1][1]
                third_val = non_empty[2][1] if len(non_empty) >= 3 else ""
                if not _looks_like_decimal(merchant_name):
                    autopay_entries.append(
                        {
                            "merchant_name": merchant_name,
                            "account_label": second_val if len(second_val) <= 20 else "",
                            "billing_address_note": third_val or (second_val if len(second_val) > 20 else ""),
                            "portal_url": "",
                            "notes": "",
                        }
                    )

    # Parse right-side Income Sources & 401(k) parameters
    main_max_col = max(monthly_cols.values(), default=6)
    incomes, retirement_params = _parse_right_side_incomes_and_retirement(grid, start_col=main_max_col + 1)

    return {
        "sheets_found": sheets_found,
        "sheet_used": selected,
        "monthly_bills": monthly_bills,
        "annual_bills": annual_bills,
        "autopay_entries": autopay_entries,
        "incomes": incomes,
        "retirement_params": retirement_params,
    }


def _guess_bill_category_name(bill_name: str, cadence: str) -> str:
    if cadence == "annual":
        return "Annual Sinking Funds"
    low = bill_name.lower()
    if any(k in low for k in ("mortgage", "pennymac", "rent", "hoa")):
        return "Mortgage & Housing"
    if any(k in low for k in ("electric", "power", "water", "sewer", "trash", "gas", "utility")):
        return "Utilities (Electric/Gas/Water/Trash)"
    if any(k in low for k in ("internet", "sparklight", "t-mobile", "tmobile", "us mobile", "phone", "cell")):
        return "Internet & Mobile"
    if any(k in low for k in ("sofi", "student", "aidvantage", "loan")):
        return "Student Loans & Debt"
    if any(k in low for k in ("auto", "car ", "vehicle", "truck")):
        return "Auto Payment & Maintenance"
    if any(k in low for k in ("daycare", "child", "school", "tuition", "family")):
        return "Childcare & Family"
    if any(k in low for k in ("529", "invest", "fidelity", "roth")):
        return "529 & Investing"
    if any(k in low for k in ("insurance", "health", "gym", "fitness", "dental", "medical")):
        return "Health, Fitness & Insurance"
    if any(k in low for k in ("netflix", "spotify", "hulu", "disney", "youtube", "apple", "prime", "icloud")):
        return "Subscriptions & Streaming"
    if any(k in low for k in ("grocer", "costco", "food")):
        return "Food & Groceries"
    return "Uncategorized"


async def import_family_budget_xlsx_to_db(
    conn: Any,
    file_bytes: bytes,
    sheet_name: str | None = None,
) -> dict[str, Any]:
    """Idempotently import a parsed Family Budget XLSX workbook into PostgreSQL."""
    parsed = parse_family_budget_xlsx(file_bytes, sheet_name=sheet_name)

    accounts_created = 0
    monthly_upserted = 0
    annual_upserted = 0
    autopay_upserted = 0
    incomes_upserted = 0

    account_labels: set[str] = set()
    for bill in parsed["monthly_bills"] + parsed["annual_bills"]:
        lbl = str(bill.get("account_label") or "").strip()
        if lbl:
            account_labels.add(lbl)
    for ap in parsed["autopay_entries"]:
        lbl = str(ap.get("account_label") or "").strip()
        if lbl:
            account_labels.add(lbl)

    current_month = date.today().replace(day=1)

    async with conn.cursor() as cur:
        # Load category name -> id map
        await cur.execute("SELECT id, name FROM fin.categories")
        cat_rows = await cur.fetchall()
        cat_by_name = {row["name"]: int(row["id"]) for row in cat_rows}

        # Ensure accounts exist by code (case-insensitive)
        acct_id_by_label: dict[str, int] = {}
        for label in sorted(account_labels):
            await cur.execute(
                "SELECT id, code FROM fin.accounts WHERE LOWER(code) = LOWER(%s) LIMIT 1",
                (label,),
            )
            existing = await cur.fetchone()
            if existing:
                acct_id_by_label[label.lower()] = int(existing["id"])
            else:
                acct_type, is_asset = infer_account_type(label, "", Decimal("0"), [])
                await cur.execute(
                    """
                    INSERT INTO fin.accounts (code, name, account_type, is_asset, notes)
                    VALUES (%s, %s, %s, %s, 'Created from Family Budget XLSX import')
                    RETURNING id
                    """,
                    (label, label, acct_type, is_asset),
                )
                acct_id_by_label[label.lower()] = int((await cur.fetchone())["id"])
                accounts_created += 1

        # Upsert monthly bills + current month occurrence when marked paid
        for bill in parsed["monthly_bills"]:
            acct_label = str(bill.get("account_label") or "").strip()
            acct_id = acct_id_by_label.get(acct_label.lower())
            cat_id = cat_by_name.get(_guess_bill_category_name(bill["name"], "monthly"))
            is_variable = any(
                kw in bill["name"].lower()
                for kw in ("electric", "power", "water", "gas", "utility", "trash", "sewer", "fuel")
            )
            await cur.execute(
                """
                SELECT id FROM fin.recurring_bills
                WHERE LOWER(name) = LOWER(%s) AND cadence = 'monthly'
                LIMIT 1
                """,
                (bill["name"],),
            )
            existing_bill = await cur.fetchone()
            if existing_bill:
                bill_id = int(existing_bill["id"])
                await cur.execute(
                    """
                    UPDATE fin.recurring_bills
                    SET expected_amount = %s,
                        due_day = COALESCE(%s, due_day),
                        account_id = COALESCE(%s, account_id),
                        account_label = COALESCE(NULLIF(%s, ''), account_label),
                        category_id = COALESCE(category_id, %s),
                        sort_order = %s,
                        notes = COALESCE(NULLIF(%s, ''), notes),
                        is_active = TRUE,
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (
                        bill["expected_amount"],
                        bill.get("due_day"),
                        acct_id,
                        acct_label,
                        cat_id,
                        bill.get("sort_order", 100),
                        bill.get("notes", ""),
                        bill_id,
                    ),
                )
            else:
                await cur.execute(
                    """
                    INSERT INTO fin.recurring_bills (
                        name, cadence, expected_amount, due_day, account_id,
                        account_label, category_id, is_variable, sort_order, notes
                    )
                    VALUES (%s, 'monthly', %s, %s, %s, %s, %s, %s, %s, %s)
                    RETURNING id
                    """,
                    (
                        bill["name"],
                        bill["expected_amount"],
                        bill.get("due_day"),
                        acct_id,
                        acct_label,
                        cat_id,
                        is_variable,
                        bill.get("sort_order", 100),
                        bill.get("notes", ""),
                    ),
                )
                bill_id = int((await cur.fetchone())["id"])
            monthly_upserted += 1

            await cur.execute(
                """
                INSERT INTO fin.recurring_bill_occurrences (
                    recurring_bill_id, budget_month, expected_amount, actual_amount, is_paid, paid_date
                )
                VALUES (%s, %s, %s, %s, %s, %s)
                ON CONFLICT (recurring_bill_id, budget_month) DO UPDATE
                SET expected_amount = EXCLUDED.expected_amount,
                    is_paid = fin.recurring_bill_occurrences.is_paid OR EXCLUDED.is_paid,
                    actual_amount = COALESCE(
                        fin.recurring_bill_occurrences.actual_amount,
                        EXCLUDED.actual_amount
                    ),
                    paid_date = COALESCE(fin.recurring_bill_occurrences.paid_date, EXCLUDED.paid_date),
                    updated_at = NOW()
                """,
                (
                    bill_id,
                    current_month,
                    bill["expected_amount"],
                    bill["expected_amount"] if bill.get("is_paid") else None,
                    bool(bill.get("is_paid", False)),
                    date.today() if bill.get("is_paid") else None,
                ),
            )

        # Upsert annual bills
        for bill in parsed["annual_bills"]:
            acct_label = str(bill.get("account_label") or "").strip()
            acct_id = acct_id_by_label.get(acct_label.lower())
            cat_id = cat_by_name.get("Annual Sinking Funds")
            renewal_val = date.fromisoformat(bill["renewal_date"]) if bill.get("renewal_date") else None

            await cur.execute(
                """
                SELECT id FROM fin.recurring_bills
                WHERE LOWER(name) = LOWER(%s) AND cadence = 'annual'
                LIMIT 1
                """,
                (bill["name"],),
            )
            existing_bill = await cur.fetchone()
            if existing_bill:
                await cur.execute(
                    """
                    UPDATE fin.recurring_bills
                    SET expected_amount = %s,
                        renewal_date = COALESCE(%s, renewal_date),
                        account_id = COALESCE(%s, account_id),
                        account_label = COALESCE(NULLIF(%s, ''), account_label),
                        category_id = COALESCE(category_id, %s),
                        sort_order = %s,
                        notes = COALESCE(NULLIF(%s, ''), notes),
                        is_active = TRUE,
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (
                        bill["expected_amount"],
                        renewal_val,
                        acct_id,
                        acct_label,
                        cat_id,
                        bill.get("sort_order", 100),
                        bill.get("notes", ""),
                        int(existing_bill["id"]),
                    ),
                )
            else:
                await cur.execute(
                    """
                    INSERT INTO fin.recurring_bills (
                        name, cadence, expected_amount, renewal_date, account_id,
                        account_label, category_id, sort_order, notes
                    )
                    VALUES (%s, 'annual', %s, %s, %s, %s, %s, %s, %s)
                    """,
                    (
                        bill["name"],
                        bill["expected_amount"],
                        renewal_val,
                        acct_id,
                        acct_label,
                        cat_id,
                        bill.get("sort_order", 100),
                        bill.get("notes", ""),
                    ),
                )
            annual_upserted += 1

        # Upsert Autopay directory
        for ap in parsed["autopay_entries"]:
            acct_label = str(ap.get("account_label") or "").strip()
            acct_id = acct_id_by_label.get(acct_label.lower())
            await cur.execute(
                """
                INSERT INTO fin.autopay_directory (
                    merchant_name, account_label, account_id,
                    billing_address_note, portal_url, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s)
                ON CONFLICT (merchant_name) DO UPDATE
                SET account_label = COALESCE(
                        NULLIF(EXCLUDED.account_label, ''),
                        fin.autopay_directory.account_label
                    ),
                    account_id = COALESCE(EXCLUDED.account_id, fin.autopay_directory.account_id),
                    billing_address_note = COALESCE(
                        NULLIF(EXCLUDED.billing_address_note, ''),
                        fin.autopay_directory.billing_address_note
                    ),
                    portal_url = COALESCE(NULLIF(EXCLUDED.portal_url, ''), fin.autopay_directory.portal_url),
                    notes = COALESCE(NULLIF(EXCLUDED.notes, ''), fin.autopay_directory.notes),
                    updated_at = NOW()
                """,
                (
                    ap["merchant_name"],
                    acct_label,
                    acct_id,
                    ap.get("billing_address_note", ""),
                    ap.get("portal_url", ""),
                    ap.get("notes", ""),
                ),
            )
            autopay_upserted += 1

        # Upsert Income sources
        for inc in parsed["incomes"]:
            await cur.execute(
                """
                SELECT id FROM fin.income_sources
                WHERE LOWER(earner_name) = LOWER(%s) AND LOWER(source_name) = LOWER(%s)
                LIMIT 1
                """,
                (inc["earner_name"], inc["source_name"]),
            )
            existing_inc = await cur.fetchone()
            if existing_inc:
                await cur.execute(
                    """
                    UPDATE fin.income_sources
                    SET pay_cadence = %s,
                        net_per_paycheck = %s,
                        annual_bonus = %s,
                        notes = %s,
                        is_active = TRUE,
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (
                        inc["pay_cadence"],
                        inc["net_per_paycheck"],
                        inc["annual_bonus"],
                        inc.get("notes", ""),
                        int(existing_inc["id"]),
                    ),
                )
            else:
                await cur.execute(
                    """
                    INSERT INTO fin.income_sources (
                        earner_name, source_name, pay_cadence, net_per_paycheck, annual_bonus, notes
                    )
                    VALUES (%s, %s, %s, %s, %s, %s)
                    """,
                    (
                        inc["earner_name"],
                        inc["source_name"],
                        inc["pay_cadence"],
                        inc["net_per_paycheck"],
                        inc["annual_bonus"],
                        inc.get("notes", ""),
                    ),
                )
            incomes_upserted += 1

        # Create/update Baseline scenario
        rp = parsed["retirement_params"]
        monthly_net_income = to_decimal(rp.get("monthly_net_income"))
        if monthly_net_income == Decimal("0") and parsed["incomes"]:
            cadence_mult = {
                "weekly": Decimal("52") / Decimal("12"),
                "biweekly": Decimal("26") / Decimal("12"),
                "semi_monthly": Decimal("2"),
                "monthly": Decimal("1"),
                "annual_bonus": Decimal("0"),
            }
            monthly_net_income = q2(
                sum(
                    (
                        to_decimal(i["net_per_paycheck"]) * cadence_mult.get(i["pay_cadence"], Decimal("0"))
                        for i in parsed["incomes"]
                    ),
                    Decimal("0"),
                )
            )
        annual_bonuses = to_decimal(rp.get("annual_bonuses"))
        if annual_bonuses == Decimal("0") and parsed["incomes"]:
            annual_bonuses = q2(sum((to_decimal(i["annual_bonus"]) for i in parsed["incomes"]), Decimal("0")))

        monthly_ret_contrib = to_decimal(rp.get("monthly_contrib"))
        if monthly_ret_contrib == Decimal("0") and rp.get("contrib_per_period"):
            ppy = Decimal(int(rp.get("periods_per_year", 24)))
            monthly_ret_contrib = q2(to_decimal(rp["contrib_per_period"]) * ppy / Decimal("12"))

        scenario_name = f"Baseline ({parsed['sheet_used']})"
        await cur.execute(
            """
            INSERT INTO fin.budget_scenarios (
                name, description, is_baseline,
                monthly_net_income, annual_bonuses, personal_draws_monthly,
                retirement_current_balance, retirement_monthly_contrib,
                retirement_years, retirement_return_rate, safe_withdrawal_rate,
                gas_miles_per_month, gas_mpg, gas_price_per_gallon
            )
            VALUES (%s, %s, TRUE, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
            ON CONFLICT (name) DO UPDATE
            SET is_baseline = TRUE,
                monthly_net_income = EXCLUDED.monthly_net_income,
                annual_bonuses = EXCLUDED.annual_bonuses,
                personal_draws_monthly = EXCLUDED.personal_draws_monthly,
                retirement_current_balance = EXCLUDED.retirement_current_balance,
                retirement_monthly_contrib = EXCLUDED.retirement_monthly_contrib,
                retirement_years = EXCLUDED.retirement_years,
                retirement_return_rate = EXCLUDED.retirement_return_rate,
                safe_withdrawal_rate = EXCLUDED.safe_withdrawal_rate,
                gas_miles_per_month = EXCLUDED.gas_miles_per_month,
                gas_mpg = EXCLUDED.gas_mpg,
                gas_price_per_gallon = EXCLUDED.gas_price_per_gallon,
                updated_at = NOW()
            RETURNING id
            """,
            (
                scenario_name,
                f"Imported from workbook sheet {parsed['sheet_used']}",
                monthly_net_income,
                annual_bonuses,
                to_decimal(rp.get("personal_draws_monthly")),
                to_decimal(rp.get("current_balance")),
                monthly_ret_contrib,
                int(rp.get("years", 20)),
                to_decimal(rp.get("annual_return_rate"), Decimal("0.08")),
                to_decimal(rp.get("safe_withdrawal_rate"), Decimal("0.04")),
                to_decimal(rp.get("gas_miles_per_month"), Decimal("1000")),
                to_decimal(rp.get("gas_mpg"), Decimal("20")),
                to_decimal(rp.get("gas_price_per_gallon"), Decimal("3.75")),
            ),
        )
        scenario_id = int((await cur.fetchone())["id"])

        await cur.execute("DELETE FROM fin.scenario_items WHERE scenario_id = %s", (scenario_id,))
        for bill in parsed["monthly_bills"] + parsed["annual_bills"]:
            cat_name = _guess_bill_category_name(bill["name"], bill["cadence"])
            await cur.execute(
                """
                INSERT INTO fin.scenario_items (
                    scenario_id, name, cadence, amount, account_label, category_name, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s)
                """,
                (
                    scenario_id,
                    bill["name"],
                    bill["cadence"],
                    bill["expected_amount"],
                    bill.get("account_label", ""),
                    cat_name,
                    bill.get("notes", ""),
                ),
            )

    await conn.commit()
    return {
        "sheet_used": parsed["sheet_used"],
        "sheets_found": parsed["sheets_found"],
        "accounts_created": accounts_created,
        "monthly_bills_upserted": monthly_upserted,
        "annual_bills_upserted": annual_upserted,
        "autopay_upserted": autopay_upserted,
        "incomes_upserted": incomes_upserted,
        "scenario_id": scenario_id,
    }
