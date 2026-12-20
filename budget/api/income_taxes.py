"""V2 Income (Paystub Breakdown & IRS Limits) and Multi-State Federal 1040 + Idaho/Utah Tax API routes."""

from __future__ import annotations

import csv
import inspect
import io
import re
from datetime import date
from decimal import Decimal
from typing import Any

from fastapi import APIRouter, Depends, HTTPException, Query
from fastapi.responses import Response
from psycopg.types.json import Jsonb
from pydantic import BaseModel, Field

from budget.api import serialize_row, serialize_rows, serialize_value
from budget.auth.deps import get_db, get_settings, require_user
from budget.auth.sessions import UserContext
from budget.config import Settings
from budget.db import DatabasePools
from budget.services.calculators import HUNDRED, ZERO, q2, to_decimal
from budget.services.tax_engine import (
    VALID_FILING_STATUSES,
    compute_full_tax_estimate,
    estimate_single_adjustment_savings,
    get_tax_year_rules,
)

router = APIRouter(tags=["income_taxes"])

_PAY_CADENCES = frozenset(
    {"weekly", "biweekly", "semi_monthly", "monthly", "quarterly", "annual", "annual_bonus"}
)
_CADENCE_PERIODS: dict[str, int] = {
    "weekly": 52,
    "biweekly": 26,
    "semi_monthly": 24,
    "monthly": 12,
    "quarterly": 4,
    "annual": 1,
    "annual_bonus": 1,
}
_BONUS_CADENCES = frozenset({"none", "quarterly", "semi_annual", "annual"})
_BONUS_CADENCE_PAYOUTS: dict[str, int] = {
    "none": 0,
    "quarterly": 4,
    "semi_annual": 2,
    "annual": 1,
}
_BONUS_MODES = frozenset({"fixed", "percent_of_salary"})
_PAYSTUB_SOURCES = frozenset({"manual", "camera_upload", "pdf_upload", "gmail", "projected"})
_PAYSTUB_LINE_SECTIONS = frozenset({"earning", "pretax", "tax", "posttax", "employer"})

_STANDARD_PAYSTUB_LINE_RE = re.compile(
    r"("
    r"401\s*\(?k\)?|roth\s*401|trad(?:itional)?\s*401|employer\s*match"
    r"|fed(?:eral)?\s*(?:income\s*)?(?:tax|withhold|w/?h)|\bfit\b"
    r"|state\s*(?:income\s*)?(?:tax|withhold|w/?h)|\bsit\b|\b(?:id|ut|idaho|utah)\s*(?:state\s*)?(?:income\s*)?tax\b"
    r"|social\s*sec(?:urity)?|\boasdi\b|\bfica\b|medicare|\bss\s*tax\b"
    r"|\bhsa\b|health\s*savings"
    r"|dep(?:endent)?\s*care|\bdcfsa\b|\bfsa\b"
    r"|health\s*(?:ins|plan|prem|care)|medical\s*(?:ins|plan|prem)"
    r"|\b529\b"
    r"|\bregular\b|\bsalary\b|\bbase\s*pay\b|\bhourly\b|\bgross\b|\bbonus\b|\bnet\s*pay\b"
    r")",
    re.IGNORECASE,
)
_LOCAL_TAX_LINE_RE = re.compile(
    r"\b(local\s*(?:income\s*)?(?:tax|withhold|w/?h)|city\s*tax|county\s*tax|municipal\s*tax)\b",
    re.IGNORECASE,
)
_LINE_529_RE = re.compile(r"\b529\b|college\s*savings", re.IGNORECASE)
_TAX_FORM_TYPES = frozenset(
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
_TAX_ADJUSTMENT_TYPES = frozenset(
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
_TAX_ADJUSTMENT_SOURCES = frozenset({"ai", "manual"})

_SOURCE_UPDATE_COLS = frozenset(
    {
        "earner_name",
        "source_name",
        "employer_name",
        "pay_cadence",
        "net_per_paycheck",
        "gross_annual",
        "annual_bonus",
        "bonus_cadence",
        "bonus_mode",
        "bonus_fixed_amount",
        "bonus_target_pct",
        "bonus_perf_multiplier",
        "bonus_est_tax_rate",
        "bonus_contrib_401k_pct",
        "retirement_contrib_per_paycheck",
        "employer_match_per_paycheck",
        "is_first_of_month",
        "default_breakdown",
        "is_active",
        "notes",
    }
)

_PAYSTUB_UPDATE_COLS = frozenset(
    {
        "income_source_id",
        "earner_name",
        "employer_name",
        "pay_date",
        "period_start",
        "period_end",
        "gross_pay",
        "pretax_deductions",
        "federal_tax_withheld",
        "state_tax_withheld",
        "local_tax_withheld",
        "state_code",
        "social_security_tax",
        "medicare_tax",
        "posttax_deductions",
        "net_pay",
        "trad_401k",
        "roth_401k",
        "employer_401k_match",
        "hsa_employee",
        "hsa_employer",
        "fsa_dependent_care",
        "health_insurance",
        "bonus_pay",
        "ytd_gross",
        "ytd_federal_tax",
        "ytd_state_tax",
        "matched_transaction_id",
        "is_estimated",
        "source",
        "raw_extraction",
        "notes",
    }
)

_ADJUSTMENT_UPDATE_COLS = frozenset(
    {
        "title",
        "description",
        "adjustment_type",
        "amount",
        "state_code",
        "estimated_federal_savings",
        "estimated_state_savings",
        "is_applied",
    }
)

_TAX_DISCLAIMER = (
    "Planning estimate only — not formal tax, legal, or CPA advice. "
    "Verify final numbers against official IRS Form 1040, Idaho Form 40/43, and Utah Form TC-40 instructions before filing."
)

_LEDGER_DETECTION_PATTERNS: list[tuple[str, str, str, re.Pattern[str]]] = [
    (
        "childcare",
        "Childcare & Babysitting (Form 2441 Candidate)",
        "dependent_care_2441",
        re.compile(
            r"\b(babysit\w*|daycare|child\s*care|preschool|nanny|care\.com|bright\s*horizons|kindercare|montessori|after\s*school)\b",
            re.IGNORECASE,
        ),
    ),
    (
        "charitable",
        "Charitable Donations (Schedule A Candidate)",
        "charitable",
        re.compile(
            r"\b(church|tithe|tithing|charity|charit\w+|red\s*cross|united\s*way|salvation\s*army|goodwill|donat\w+|foundation|humane\s*society|food\s*bank|habitat\s*for\s*humanity|gofundme)\b",
            re.IGNORECASE,
        ),
    ),
    (
        "property_tax",
        "Property Taxes (Schedule A SALT Candidate)",
        "other_deduction",
        re.compile(
            r"\b(property\s*tax\w*|county\s*treas\w*|tax\s*collector|assessor|ada\s*county|canyon\s*county|salt\s*lake\s*county|utah\s*county\s*treas\w*)\b",
            re.IGNORECASE,
        ),
    ),
    (
        "state_529",
        "529 Education Savings (IDeal / my529 Candidate)",
        "state_529",
        re.compile(
            r"\b(529|ideal\s*idaho|my529|uesp|college\s*savings|idaho\s*college\s*savings)\b",
            re.IGNORECASE,
        ),
    ),
    (
        "medical",
        "Out-of-Pocket Medical & Dental (Schedule A >7.5% AGI Candidate)",
        "other_deduction",
        re.compile(
            r"\b(hospital|clinic|dental|dentist|orthodont\w*|optometr\w*|pharmacy|urgent\s*care|pediatric\w*|medical\s*center|health\s*system|labcorp|quest\s*diag\w*|st\.\s*luke|intermountain)\b",
            re.IGNORECASE,
        ),
    ),
]


# ---------------------------------------------------------------------------
# Pydantic schemas
# ---------------------------------------------------------------------------


class IncomeSourceCreate(BaseModel):
    earner_name: str = Field(min_length=1, max_length=120)
    source_name: str = Field(default="", max_length=140)
    employer_name: str = Field(default="", max_length=140)
    pay_cadence: str = "semi_monthly"
    net_per_paycheck: Decimal = Decimal("0")
    gross_annual: Decimal | None = None
    annual_bonus: Decimal = Decimal("0")
    bonus_cadence: str = "none"
    bonus_mode: str = "fixed"
    bonus_fixed_amount: Decimal = Decimal("0")
    bonus_target_pct: Decimal = Decimal("0")
    bonus_perf_multiplier: Decimal = Field(default=Decimal("1.0"), ge=Decimal("0"), le=Decimal("2.0"))
    bonus_est_tax_rate: Decimal = Decimal("0.30")
    bonus_contrib_401k_pct: Decimal = Decimal("0")
    retirement_contrib_per_paycheck: Decimal = Decimal("0")
    employer_match_per_paycheck: Decimal = Decimal("0")
    is_first_of_month: bool = True
    default_breakdown: dict[str, Any] = Field(default_factory=dict)
    notes: str = ""


class IncomeSourceUpdate(BaseModel):
    earner_name: str | None = Field(default=None, min_length=1, max_length=120)
    source_name: str | None = Field(default=None, min_length=1, max_length=140)
    employer_name: str | None = Field(default=None, max_length=140)
    pay_cadence: str | None = None
    net_per_paycheck: Decimal | None = None
    gross_annual: Decimal | None = None
    annual_bonus: Decimal | None = None
    bonus_cadence: str | None = None
    bonus_mode: str | None = None
    bonus_fixed_amount: Decimal | None = None
    bonus_target_pct: Decimal | None = None
    bonus_perf_multiplier: Decimal | None = Field(default=None, ge=Decimal("0"), le=Decimal("2.0"))
    bonus_est_tax_rate: Decimal | None = None
    bonus_contrib_401k_pct: Decimal | None = None
    retirement_contrib_per_paycheck: Decimal | None = None
    employer_match_per_paycheck: Decimal | None = None
    is_first_of_month: bool | None = None
    default_breakdown: dict[str, Any] | None = None
    is_active: bool | None = None
    notes: str | None = None


class PaystubLineIn(BaseModel):
    section: str = "earning"
    label: str = Field(min_length=1, max_length=160)
    current_amount: Decimal = Decimal("0")
    ytd_amount: Decimal | None = None


class PaystubCreate(BaseModel):
    income_source_id: int | None = None
    earner_name: str = Field(min_length=1, max_length=120)
    employer_name: str = Field(default="", max_length=140)
    pay_date: date
    period_start: date | None = None
    period_end: date | None = None
    gross_pay: Decimal = Decimal("0")
    pretax_deductions: Decimal = Decimal("0")
    federal_tax_withheld: Decimal = Decimal("0")
    state_tax_withheld: Decimal = Decimal("0")
    local_tax_withheld: Decimal = Decimal("0")
    state_code: str = Field(default="ID", max_length=8)
    social_security_tax: Decimal = Decimal("0")
    medicare_tax: Decimal = Decimal("0")
    posttax_deductions: Decimal = Decimal("0")
    net_pay: Decimal = Decimal("0")
    trad_401k: Decimal = Decimal("0")
    roth_401k: Decimal = Decimal("0")
    employer_401k_match: Decimal = Decimal("0")
    hsa_employee: Decimal = Decimal("0")
    hsa_employer: Decimal = Decimal("0")
    fsa_dependent_care: Decimal = Decimal("0")
    health_insurance: Decimal = Decimal("0")
    bonus_pay: Decimal = Decimal("0")
    ytd_gross: Decimal | None = None
    ytd_federal_tax: Decimal | None = None
    ytd_state_tax: Decimal | None = None
    matched_transaction_id: int | None = None
    is_estimated: bool = False
    source: str = "manual"
    raw_extraction: dict[str, Any] = Field(default_factory=dict)
    notes: str = ""
    lines: list[PaystubLineIn] = Field(default_factory=list)


class PaystubUpdate(BaseModel):
    income_source_id: int | None = None
    earner_name: str | None = Field(default=None, min_length=1, max_length=120)
    employer_name: str | None = Field(default=None, max_length=140)
    pay_date: date | None = None
    period_start: date | None = None
    period_end: date | None = None
    gross_pay: Decimal | None = None
    pretax_deductions: Decimal | None = None
    federal_tax_withheld: Decimal | None = None
    state_tax_withheld: Decimal | None = None
    local_tax_withheld: Decimal | None = None
    state_code: str | None = Field(default=None, max_length=8)
    social_security_tax: Decimal | None = None
    medicare_tax: Decimal | None = None
    posttax_deductions: Decimal | None = None
    net_pay: Decimal | None = None
    trad_401k: Decimal | None = None
    roth_401k: Decimal | None = None
    employer_401k_match: Decimal | None = None
    hsa_employee: Decimal | None = None
    hsa_employer: Decimal | None = None
    fsa_dependent_care: Decimal | None = None
    health_insurance: Decimal | None = None
    bonus_pay: Decimal | None = None
    ytd_gross: Decimal | None = None
    ytd_federal_tax: Decimal | None = None
    ytd_state_tax: Decimal | None = None
    matched_transaction_id: int | None = None
    is_estimated: bool | None = None
    source: str | None = None
    raw_extraction: dict[str, Any] | None = None
    notes: str | None = None
    lines: list[PaystubLineIn] | None = None


class TaxProfilePut(BaseModel):
    filing_status: str = "mfj"
    dependents: list[dict[str, Any]] | None = None
    state_residency: list[dict[str, Any]] | None = None
    overrides: dict[str, Any] | None = None
    notes: str | None = None


class TaxDocumentCreate(BaseModel):
    tax_year: int = Field(ge=2020, le=2035)
    form_type: str
    issuer_name: str = ""
    recipient_name: str = ""
    state_code: str = ""
    extracted_fields: dict[str, Any] = Field(default_factory=dict)
    source: str = "manual"
    notes: str = ""


class TaxAdjustmentCreate(BaseModel):
    tax_year: int = Field(ge=2020, le=2035)
    title: str = Field(min_length=1, max_length=180)
    description: str = ""
    adjustment_type: str
    amount: Decimal = Decimal("0")
    state_code: str = ""
    estimated_federal_savings: Decimal | None = None
    estimated_state_savings: Decimal | None = None
    is_applied: bool = False
    source: str = "manual"


class TaxAdjustmentUpdate(BaseModel):
    title: str | None = Field(default=None, min_length=1, max_length=180)
    description: str | None = None
    adjustment_type: str | None = None
    amount: Decimal | None = None
    state_code: str | None = None
    estimated_federal_savings: Decimal | None = None
    estimated_state_savings: Decimal | None = None
    is_applied: bool | None = None


# ---------------------------------------------------------------------------
# Internal helpers
# ---------------------------------------------------------------------------


def _default_state_residency(tax_year: int) -> list[dict[str, Any]]:
    if tax_year == 2027:
        return [
            {
                "state": "ID",
                "start_date": "2027-01-01",
                "end_date": "2027-06-30",
                "income_share": 0.5,
            },
            {
                "state": "UT",
                "start_date": "2027-07-01",
                "end_date": "2027-12-31",
                "income_share": 0.5,
            },
        ]
    return [
        {
            "state": "ID",
            "start_date": f"{tax_year}-01-01",
            "end_date": f"{tax_year}-12-31",
            "income_share": 1.0,
        }
    ]


def _default_dependents() -> list[dict[str, Any]]:
    return [{"name": "Child 1", "birth_year": 2021}]


async def _ensure_tax_profile(conn: Any, tax_year: int) -> dict[str, Any]:
    """Load or auto-seed ``fin.tax_year_profiles`` for ``tax_year``."""
    async with conn.cursor() as cur:
        await cur.execute(
            """
            INSERT INTO fin.tax_year_profiles (tax_year, filing_status, dependents, state_residency)
            VALUES (%s, 'mfj', %s, %s)
            ON CONFLICT (tax_year) DO NOTHING
            """,
            (tax_year, Jsonb(_default_dependents()), Jsonb(_default_state_residency(tax_year))),
        )
        await cur.execute("SELECT * FROM fin.tax_year_profiles WHERE tax_year = %s", (tax_year,))
        row = await cur.fetchone()
    await conn.commit()
    return dict(row)


async def _find_matching_checking_tx(
    conn: Any,
    pay_date: date,
    net_pay: Decimal,
    *,
    exclude_stub_id: int | None = None,
) -> int | None:
    """Match a paystub net deposit to an active checking transaction (±4 days, ±$2.00)."""
    if net_pay <= ZERO:
        return None
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT t.id
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            WHERE a.is_active = TRUE
              AND a.account_type = 'checking'
              AND t.amount > 0
              AND t.posted_date BETWEEN (%s::date - INTERVAL '4 days') AND (%s::date + INTERVAL '4 days')
              AND ABS(t.amount - %s) <= 2.00
              AND NOT EXISTS (
                  SELECT 1 FROM fin.paystubs p2
                  WHERE p2.matched_transaction_id = t.id
                    AND (%s::bigint IS NULL OR p2.id <> %s::bigint)
              )
            ORDER BY ABS(t.amount - %s) ASC, ABS(t.posted_date - %s::date) ASC, t.id DESC
            LIMIT 1
            """,
            (pay_date, pay_date, net_pay, exclude_stub_id, exclude_stub_id, net_pay, pay_date),
        )
        row = await cur.fetchone()
    return int(row["id"]) if row else None


async def _fetch_paystubs_for_year(conn: Any, year: int) -> list[dict[str, Any]]:
    """Fetch paystubs for a calendar year with nested ``lines`` and matched Ledger tx info."""
    start = date(year, 1, 1)
    end = date(year, 12, 31)
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT
                p.*,
                t.posted_date AS matched_tx_date,
                t.amount AS matched_tx_amount,
                t.merchant_name AS matched_tx_merchant,
                t.description AS matched_tx_description,
                a.name AS matched_tx_account_name,
                COALESCE(
                    (
                        SELECT json_agg(
                            json_build_object(
                                'id', l.id,
                                'paystub_id', l.paystub_id,
                                'section', l.section,
                                'label', l.label,
                                'current_amount', l.current_amount,
                                'ytd_amount', l.ytd_amount
                            )
                            ORDER BY l.id
                        )
                        FROM fin.paystub_lines l
                        WHERE l.paystub_id = p.id
                    ),
                    '[]'::json
                ) AS lines
            FROM fin.paystubs p
            LEFT JOIN fin.transactions t ON t.id = p.matched_transaction_id
            LEFT JOIN fin.accounts a ON a.id = t.account_id
            WHERE p.pay_date >= %s AND p.pay_date <= %s
            ORDER BY p.pay_date DESC, p.id DESC
            """,
            (start, end),
        )
        rows = await cur.fetchall()
    return [dict(r) for r in rows]


async def _fetch_single_paystub(conn: Any, stub_id: int) -> dict[str, Any] | None:
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT
                p.*,
                t.posted_date AS matched_tx_date,
                t.amount AS matched_tx_amount,
                t.merchant_name AS matched_tx_merchant,
                t.description AS matched_tx_description,
                a.name AS matched_tx_account_name,
                COALESCE(
                    (
                        SELECT json_agg(
                            json_build_object(
                                'id', l.id,
                                'paystub_id', l.paystub_id,
                                'section', l.section,
                                'label', l.label,
                                'current_amount', l.current_amount,
                                'ytd_amount', l.ytd_amount
                            )
                            ORDER BY l.id
                        )
                        FROM fin.paystub_lines l
                        WHERE l.paystub_id = p.id
                    ),
                    '[]'::json
                ) AS lines
            FROM fin.paystubs p
            LEFT JOIN fin.transactions t ON t.id = p.matched_transaction_id
            LEFT JOIN fin.accounts a ON a.id = t.account_id
            WHERE p.id = %s
            """,
            (stub_id,),
        )
        row = await cur.fetchone()
    return dict(row) if row else None


def _format_paystub_row(row: dict[str, Any]) -> dict[str, Any]:
    out = serialize_row(row) or {}
    matched_id = out.get("matched_transaction_id")
    if matched_id is not None:
        out["matched_transaction"] = {
            "id": matched_id,
            "posted_date": out.get("matched_tx_date"),
            "amount": out.get("matched_tx_amount"),
            "merchant_name": out.get("matched_tx_merchant") or "",
            "description": out.get("matched_tx_description") or "",
            "account_name": out.get("matched_tx_account_name") or "",
        }
    else:
        out["matched_transaction"] = None
    return out


def _effective_pretax(stub: dict[str, Any]) -> Decimal:
    explicit = to_decimal(stub.get("pretax_deductions"))
    if explicit > ZERO:
        return explicit
    return (
        to_decimal(stub.get("trad_401k"))
        + to_decimal(stub.get("hsa_employee"))
        + to_decimal(stub.get("fsa_dependent_care"))
        + to_decimal(stub.get("health_insurance"))
    )


def _source_display_label(earner_name: str | None, employer_name: str | None) -> str:
    earner = str(earner_name or "").strip()
    employer = str(employer_name or "").strip()
    return f"{earner} @ {employer}" if employer else earner


def _normalize_bonus_tax_rate(raw_rate: Any, default: Decimal = Decimal("0.30")) -> Decimal:
    rate = max(ZERO, to_decimal(raw_rate, default))
    if rate > Decimal("1"):
        rate = rate / HUNDRED
    return min(Decimal("1"), rate).quantize(Decimal("0.0001"))


def _is_bonus_stub(stub: Any) -> bool:
    if isinstance(stub, dict):
        bonus_pay = to_decimal(stub.get("bonus_pay"))
        gross_pay = to_decimal(stub.get("gross_pay"))
    else:
        bonus_pay = to_decimal(getattr(stub, "bonus_pay", ZERO))
        gross_pay = to_decimal(getattr(stub, "gross_pay", ZERO))
    return bonus_pay > ZERO and bonus_pay >= (gross_pay * Decimal("0.5"))


def _compute_source_bonus_estimate(
    src: dict[str, Any],
    actual_bonus_ytd: Decimal = ZERO,
) -> dict[str, Any]:
    """Compute per-payout and annual estimated bonus gross, 401(k), taxes, and net."""
    cadence = str(src.get("bonus_cadence") or "none").strip().lower()
    if cadence not in _BONUS_CADENCES:
        cadence = "none"
    mode = str(src.get("bonus_mode") or "fixed").strip().lower()
    if mode not in _BONUS_MODES:
        mode = "fixed"

    payouts_per_year = _BONUS_CADENCE_PAYOUTS.get(cadence, 0)
    gross_annual = max(ZERO, to_decimal(src.get("gross_annual")))
    fixed_amount = max(ZERO, to_decimal(src.get("bonus_fixed_amount")))
    target_pct = max(ZERO, to_decimal(src.get("bonus_target_pct")))
    perf_mult = max(ZERO, min(Decimal("2.0"), to_decimal(src.get("bonus_perf_multiplier"), Decimal("1.0"))))
    tax_rate = _normalize_bonus_tax_rate(src.get("bonus_est_tax_rate"), Decimal("0.30"))
    contrib_401k_pct = max(ZERO, min(HUNDRED, to_decimal(src.get("bonus_contrib_401k_pct"))))
    fallback_annual_bonus = max(ZERO, to_decimal(src.get("annual_bonus")))
    actual_ytd = q2(max(ZERO, to_decimal(actual_bonus_ytd)))

    if cadence == "none":
        annual_gross_est = q2(fallback_annual_bonus) if fallback_annual_bonus > ZERO else ZERO
        gross_per_payout = ZERO
        est_401k_per_payout = ZERO
        est_taxes_per_payout = ZERO
        net_per_payout = ZERO
        est_401k_annual = q2(annual_gross_est * (contrib_401k_pct / HUNDRED))
        est_taxes_annual = q2(max(ZERO, annual_gross_est - est_401k_annual) * tax_rate)
        net_annual = q2(max(ZERO, annual_gross_est - est_401k_annual - est_taxes_annual))
    else:
        if mode == "percent_of_salary":
            annual_gross_est = q2(gross_annual * (target_pct / HUNDRED) * perf_mult)
        else:
            annual_gross_est = q2(fixed_amount * Decimal(payouts_per_year) * perf_mult)

        gross_per_payout = (
            q2(annual_gross_est / Decimal(payouts_per_year)) if payouts_per_year > 0 else ZERO
        )
        est_401k_per_payout = q2(gross_per_payout * (contrib_401k_pct / HUNDRED))
        est_taxes_per_payout = q2(max(ZERO, gross_per_payout - est_401k_per_payout) * tax_rate)
        net_per_payout = q2(max(ZERO, gross_per_payout - est_401k_per_payout - est_taxes_per_payout))
        est_401k_annual = q2(est_401k_per_payout * Decimal(payouts_per_year))
        est_taxes_annual = q2(est_taxes_per_payout * Decimal(payouts_per_year))
        net_annual = q2(net_per_payout * Decimal(payouts_per_year))

    return {
        "bonus_cadence": cadence,
        "bonus_mode": mode,
        "payouts_per_year": payouts_per_year,
        "perf_multiplier": perf_mult,
        "est_tax_rate": tax_rate,
        "contrib_401k_pct": contrib_401k_pct,
        "annual_gross_est": annual_gross_est,
        "gross_per_payout": gross_per_payout,
        "est_401k_per_payout": est_401k_per_payout,
        "est_taxes_per_payout": est_taxes_per_payout,
        "net_per_payout": net_per_payout,
        "est_401k_annual": est_401k_annual,
        "est_taxes_annual": est_taxes_annual,
        "net_annual": net_annual,
        "actual_bonus_ytd": actual_ytd,
        "remaining_bonus_est": q2(max(ZERO, annual_gross_est - actual_ytd)),
    }


def _enrich_income_source(src: dict[str, Any], actual_bonus_ytd: Decimal = ZERO) -> dict[str, Any]:
    out = serialize_row(src) or {}
    out["display_label"] = _source_display_label(out.get("earner_name"), out.get("employer_name"))
    out["bonus_estimate"] = serialize_value(_compute_source_bonus_estimate(src, actual_bonus_ytd))
    return out


_YTD_FED_RE = re.compile(r"fed(?:eral)?\s*(?:income\s*)?(?:tax|withhold|w/?h)|\bfit\b", re.IGNORECASE)
_YTD_STATE_RE = re.compile(
    r"state\s*(?:income\s*)?(?:tax|withhold|w/?h)|\bsit\b|\b(?:id|ut|idaho|utah)\s*(?:state\s*)?(?:income\s*)?tax\b",
    re.IGNORECASE,
)
_YTD_SS_RE = re.compile(r"social\s*sec(?:urity)?|\boasdi\b|\bss\s*(?:employee\s*)?tax\b", re.IGNORECASE)
_YTD_MED_RE = re.compile(r"medicare", re.IGNORECASE)
_YTD_401K_RE = re.compile(r"401\s*\(?k\)?", re.IGNORECASE)
_YTD_ROTH_RE = re.compile(r"\broth\b", re.IGNORECASE)
_YTD_MATCH_RE = re.compile(r"\bmatch\b|employer\s*401", re.IGNORECASE)
_YTD_HSA_RE = re.compile(r"\bhsa\b|health\s*savings", re.IGNORECASE)
_YTD_EMPLOYER_RE = re.compile(r"\bemployer\b|\ber\b|\bcompany\b", re.IGNORECASE)
_YTD_FSA_RE = re.compile(r"dep(?:endent)?\s*care|\bdcfsa\b|\bfsa\b", re.IGNORECASE)
_YTD_HEALTH_RE = re.compile(r"\bmedical\b|\bhealth\b|\bdental\b|\bvision\b", re.IGNORECASE)
_YTD_BONUS_RE = re.compile(r"\bbonus\b|\bmbo\b|\bcommission\b|\bsti\b", re.IGNORECASE)


def _extract_stub_ytd_totals(stub: dict[str, Any]) -> dict[str, Decimal]:
    """Extract YTD totals from a paystub's top-level ytd_* columns and nested paystub_lines."""
    out: dict[str, Decimal] = {
        "gross": max(ZERO, to_decimal(stub.get("ytd_gross"))),
        "pretax": ZERO,
        "federal_tax": max(ZERO, to_decimal(stub.get("ytd_federal_tax"))),
        "state_tax": max(ZERO, to_decimal(stub.get("ytd_state_tax"))),
        "local_tax": ZERO,
        "social_security": ZERO,
        "medicare": ZERO,
        "posttax": ZERO,
        "net_pay": ZERO,
        "trad_401k": ZERO,
        "roth_401k": ZERO,
        "employer_401k_match": ZERO,
        "hsa_employee": ZERO,
        "hsa_employer": ZERO,
        "fsa_dependent_care": ZERO,
        "health_insurance": ZERO,
        "bonus_pay": ZERO,
    }
    raw_lines = stub.get("lines")
    if not isinstance(raw_lines, list) or not raw_lines:
        return out

    earning_labels = {
        str(ln.get("label") or "").strip().lower()
        for ln in raw_lines
        if isinstance(ln, dict) and str(ln.get("section") or "").strip().lower() == "earning"
    }
    line_fed = ZERO
    line_state = ZERO
    line_hsa_er = ZERO

    for ln in raw_lines:
        if not isinstance(ln, dict):
            continue
        ytd_amt = max(ZERO, to_decimal(ln.get("ytd_amount")))
        if ytd_amt <= ZERO:
            continue
        sec = str(ln.get("section") or "").strip().lower()
        label = str(ln.get("label") or "").strip()
        low = label.lower()

        if sec == "tax":
            if _YTD_FED_RE.search(label):
                line_fed += ytd_amt
            elif _YTD_STATE_RE.search(label):
                line_state += ytd_amt
            elif _LOCAL_TAX_LINE_RE.search(label):
                out["local_tax"] += ytd_amt
            elif _YTD_SS_RE.search(label):
                out["social_security"] += ytd_amt
            elif _YTD_MED_RE.search(label):
                out["medicare"] += ytd_amt
        elif sec == "pretax":
            out["pretax"] += ytd_amt
            if _YTD_401K_RE.search(label):
                if _YTD_ROTH_RE.search(label):
                    out["roth_401k"] += ytd_amt
                else:
                    out["trad_401k"] += ytd_amt
            elif _YTD_HSA_RE.search(label) and not _YTD_EMPLOYER_RE.search(label):
                out["hsa_employee"] += ytd_amt
            elif _YTD_FSA_RE.search(label):
                out["fsa_dependent_care"] += ytd_amt
            elif _YTD_HEALTH_RE.search(label):
                out["health_insurance"] += ytd_amt
        elif sec == "posttax":
            if _YTD_401K_RE.search(label) and _YTD_ROTH_RE.search(label):
                out["roth_401k"] += ytd_amt
            # Skip Workday imputed/employer wash lines that duplicate an earning label
            if low not in earning_labels:
                out["posttax"] += ytd_amt
        elif sec == "employer":
            if _YTD_401K_RE.search(label) or _YTD_MATCH_RE.search(label):
                out["employer_401k_match"] += ytd_amt
            elif _YTD_HSA_RE.search(label):
                line_hsa_er = max(line_hsa_er, ytd_amt)
        elif sec == "earning":
            if _YTD_HSA_RE.search(label) and _YTD_EMPLOYER_RE.search(label):
                line_hsa_er = max(line_hsa_er, ytd_amt)
            elif _YTD_BONUS_RE.search(label):
                out["bonus_pay"] += ytd_amt

    out["federal_tax"] = max(out["federal_tax"], line_fed)
    out["state_tax"] = max(out["state_tax"], line_state)
    out["hsa_employer"] = max(out["hsa_employer"], line_hsa_er)
    out["pretax"] = max(
        out["pretax"],
        out["trad_401k"] + out["hsa_employee"] + out["fsa_dependent_care"] + out["health_insurance"],
    )
    if out["gross"] > ZERO:
        total_taxes = (
            out["federal_tax"] + out["state_tax"] + out["local_tax"] + out["social_security"] + out["medicare"]
        )
        out["net_pay"] = max(ZERO, out["gross"] - out["pretax"] - total_taxes - out["posttax"])
    return out


def _compute_income_ytd_and_projection(
    year: int,
    sources: list[dict[str, Any]],
    paystubs: list[dict[str, Any]],
    *,
    latest_stubs_by_source: dict[int, dict[str, Any]] | None = None,
) -> tuple[dict[str, Any], dict[str, Any], list[dict[str, Any]]]:
    """Compute YTD totals (honoring paystub & line-item YTD values), projections, and IRS caps."""
    metric_keys = (
        "gross",
        "pretax",
        "federal_tax",
        "state_tax",
        "local_tax",
        "social_security",
        "medicare",
        "posttax",
        "net_pay",
        "trad_401k",
        "roth_401k",
        "employer_401k_match",
        "hsa_employee",
        "hsa_employer",
        "fsa_dependent_care",
        "health_insurance",
        "bonus_pay",
    )
    ytd: dict[str, Decimal] = {k: ZERO for k in metric_keys}
    state_tax_by_state: dict[str, Decimal] = {}
    stubs_by_source: dict[int, list[dict[str, Any]]] = {}
    stubs_by_earner_group: dict[str, list[dict[str, Any]]] = {}

    for p in paystubs:
        src_id = p.get("income_source_id")
        if src_id is not None:
            stubs_by_source.setdefault(int(src_id), []).append(p)
            grp_key = f"src:{int(src_id)}"
        else:
            ename = str(p.get("earner_name") or "").strip().lower()
            emp = str(p.get("employer_name") or "").strip().lower()
            grp_key = f"name:{ename}@{emp}"
        stubs_by_earner_group.setdefault(grp_key, []).append(p)

    # For each earner/employer group, compare summed current periods vs latest stub's YTD columns/lines
    for grp_stubs in stubs_by_earner_group.values():
        grp_sum: dict[str, Decimal] = {k: ZERO for k in metric_keys}
        grp_state_sum: dict[str, Decimal] = {}

        for p in grp_stubs:
            st_tax = to_decimal(p.get("state_tax_withheld"))
            st_code = str(p.get("state_code") or "ID").strip().upper() or "ID"

            grp_sum["gross"] += to_decimal(p.get("gross_pay"))
            grp_sum["pretax"] += _effective_pretax(p)
            grp_sum["federal_tax"] += to_decimal(p.get("federal_tax_withheld"))
            grp_sum["state_tax"] += st_tax
            grp_sum["local_tax"] += to_decimal(p.get("local_tax_withheld"))
            grp_sum["social_security"] += to_decimal(p.get("social_security_tax"))
            grp_sum["medicare"] += to_decimal(p.get("medicare_tax"))
            grp_sum["posttax"] += to_decimal(p.get("posttax_deductions"))
            grp_sum["net_pay"] += to_decimal(p.get("net_pay"))
            grp_sum["trad_401k"] += to_decimal(p.get("trad_401k"))
            grp_sum["roth_401k"] += to_decimal(p.get("roth_401k"))
            grp_sum["employer_401k_match"] += to_decimal(p.get("employer_401k_match"))
            grp_sum["hsa_employee"] += to_decimal(p.get("hsa_employee"))
            grp_sum["hsa_employer"] += to_decimal(p.get("hsa_employer"))
            grp_sum["fsa_dependent_care"] += to_decimal(p.get("fsa_dependent_care"))
            grp_sum["health_insurance"] += to_decimal(p.get("health_insurance"))
            grp_sum["bonus_pay"] += to_decimal(p.get("bonus_pay"))

            if st_tax > ZERO:
                grp_state_sum[st_code] = grp_state_sum.get(st_code, ZERO) + st_tax

        # Paystubs are ordered pay_date DESC, id DESC -> grp_stubs[0] is the latest stub for this earner
        latest_stub = grp_stubs[0]
        stub_ytd = _extract_stub_ytd_totals(latest_stub)
        for k in metric_keys:
            ytd[k] += max(grp_sum[k], stub_ytd[k])

        latest_state_code = str(latest_stub.get("state_code") or "ID").strip().upper() or "ID"
        eff_state_total = max(grp_sum["state_tax"], stub_ytd["state_tax"])
        sum_state_total = sum(grp_state_sum.values(), ZERO)
        if eff_state_total > sum_state_total:
            extra_state = eff_state_total - sum_state_total
            grp_state_sum[latest_state_code] = grp_state_sum.get(latest_state_code, ZERO) + extra_state
        for sc, val in grp_state_sum.items():
            if val > ZERO:
                state_tax_by_state[sc] = state_tax_by_state.get(sc, ZERO) + val

    # Projection for remaining pay periods
    today = date.today()
    proj = dict(ytd)
    proj_state_tax_by_state = dict(state_tax_by_state)
    max_remaining_periods = 0

    if year >= today.year:
        year_end = date(year, 12, 31)
        year_start = date(year, 1, 1)
        total_days = max(1, (year_end - year_start).days + 1)

        for src in sources:
            if not src.get("is_active", True):
                continue
            src_id = int(src["id"])
            cadence = str(src.get("pay_cadence") or "semi_monthly")
            periods_per_year = _CADENCE_PERIODS.get(cadence, 24)
            src_stubs = stubs_by_source.get(src_id, [])
            regular_stubs = [s for s in src_stubs if not _is_bonus_stub(s)]
            recorded_bonus = sum((to_decimal(s.get("bonus_pay")) for s in src_stubs), ZERO)
            bonus_est = _compute_source_bonus_estimate(src, recorded_bonus)

            if cadence == "annual_bonus":
                if not src_stubs:
                    bonus_amt = bonus_est["annual_gross_est"] or to_decimal(src.get("gross_annual"))
                    if bonus_amt > ZERO:
                        proj["gross"] += bonus_amt
                        proj["bonus_pay"] += bonus_amt
                        proj["net_pay"] += to_decimal(src.get("net_per_paycheck")) or (
                            bonus_est["net_annual"]
                            if bonus_est["net_annual"] > ZERO
                            else q2(bonus_amt * Decimal("0.72"))
                        )
                continue

            if year > today.year:
                remaining = max(0, periods_per_year - len(regular_stubs))
            else:
                ref_date = today
                if regular_stubs:
                    latest_pay = regular_stubs[0].get("pay_date")
                    if isinstance(latest_pay, date) and latest_pay > ref_date:
                        ref_date = latest_pay
                days_left = max(0, (year_end - ref_date).days)
                frac_left = Decimal(days_left) / Decimal(total_days)
                est_rem = int((frac_left * Decimal(periods_per_year)).to_integral_value())
                remaining = max(0, min(est_rem, max(0, periods_per_year - len(regular_stubs))))

            if remaining > max_remaining_periods:
                max_remaining_periods = remaining

            if remaining > 0:
                # Pick regular paycheck template: latest non-bonus stub this year -> latest stub any year -> default_breakdown
                latest_any = (latest_stubs_by_source or {}).get(src_id)
                if latest_any is not None and _is_bonus_stub(latest_any):
                    latest_any = None
                template = regular_stubs[0] if regular_stubs else latest_any
                breakdown = (
                    src.get("default_breakdown") if isinstance(src.get("default_breakdown"), dict) else {}
                )

                def _tpl(
                    stub_key: str,
                    bd_key: str | None = None,
                    fallback: Decimal = ZERO,
                    *,
                    _template: dict[str, Any] | None = template,
                    _breakdown: dict[str, Any] = breakdown,
                ) -> Decimal:
                    if _template is not None and _template.get(stub_key) is not None:
                        return to_decimal(_template.get(stub_key))
                    if bd_key and bd_key in _breakdown and _breakdown[bd_key] is not None:
                        return to_decimal(_breakdown.get(bd_key))
                    if stub_key in _breakdown and _breakdown[stub_key] is not None:
                        return to_decimal(_breakdown.get(stub_key))
                    return fallback

                gross_fallback = (
                    q2(to_decimal(src.get("gross_annual")) / Decimal(periods_per_year))
                    if to_decimal(src.get("gross_annual")) > ZERO
                    else to_decimal(src.get("net_per_paycheck"))
                )
                net_fallback = to_decimal(src.get("net_per_paycheck"))
                ret_fallback = to_decimal(src.get("retirement_contrib_per_paycheck"))
                match_fallback = to_decimal(src.get("employer_match_per_paycheck"))

                per_gross = _tpl("gross_pay", "gross", gross_fallback)
                per_trad_401k = _tpl("trad_401k", "trad_401k", ret_fallback)
                per_roth_401k = _tpl("roth_401k", "roth_401k", ZERO)
                per_match = _tpl("employer_401k_match", "employer_401k_match", match_fallback)
                per_hsa_emp = _tpl("hsa_employee", "hsa_employee", ZERO)
                per_hsa_er = _tpl("hsa_employer", "hsa_employer", ZERO)
                per_fsa = _tpl("fsa_dependent_care", "fsa_dependent_care", ZERO)
                per_health = _tpl("health_insurance", "health_insurance", ZERO)
                explicit_pretax = _tpl("pretax_deductions", "pretax", ZERO)
                per_pretax = (
                    explicit_pretax
                    if explicit_pretax > ZERO
                    else (per_trad_401k + per_hsa_emp + per_fsa + per_health)
                )
                per_fed = _tpl("federal_tax_withheld", "federal_tax", ZERO)
                per_st = _tpl("state_tax_withheld", "state_tax", ZERO)
                per_local = _tpl("local_tax_withheld", "local_tax", ZERO)
                per_ss = _tpl("social_security_tax", "social_security", ZERO)
                per_med = _tpl("medicare_tax", "medicare", ZERO)
                per_posttax = _tpl("posttax_deductions", "posttax", ZERO)
                per_net = _tpl("net_pay", "net_pay", net_fallback)
                st_code = str(
                    (template.get("state_code") if template else None)
                    or breakdown.get("state_code")
                    or "ID"
                ).strip().upper() or "ID"

                rem_dec = Decimal(remaining)
                proj["gross"] += per_gross * rem_dec
                proj["pretax"] += per_pretax * rem_dec
                proj["federal_tax"] += per_fed * rem_dec
                proj["state_tax"] += per_st * rem_dec
                proj["local_tax"] += per_local * rem_dec
                proj["social_security"] += per_ss * rem_dec
                proj["medicare"] += per_med * rem_dec
                proj["posttax"] += per_posttax * rem_dec
                proj["net_pay"] += per_net * rem_dec
                proj["trad_401k"] += per_trad_401k * rem_dec
                proj["roth_401k"] += per_roth_401k * rem_dec
                proj["employer_401k_match"] += per_match * rem_dec
                proj["hsa_employee"] += per_hsa_emp * rem_dec
                proj["hsa_employer"] += per_hsa_er * rem_dec
                proj["fsa_dependent_care"] += per_fsa * rem_dec
                proj["health_insurance"] += per_health * rem_dec

                if per_st > ZERO:
                    proj_state_tax_by_state[st_code] = proj_state_tax_by_state.get(st_code, ZERO) + (
                        per_st * rem_dec
                    )

            # Include remaining estimated bonus configured on the source
            rem_bonus = bonus_est["remaining_bonus_est"]
            if rem_bonus > ZERO and bonus_est["annual_gross_est"] > ZERO:
                ratio = rem_bonus / bonus_est["annual_gross_est"]
                rem_bonus_401k = q2(bonus_est["est_401k_annual"] * ratio)
                rem_bonus_net = q2(bonus_est["net_annual"] * ratio)
                proj["gross"] += rem_bonus
                proj["bonus_pay"] += rem_bonus
                if rem_bonus_401k > ZERO:
                    proj["trad_401k"] += rem_bonus_401k
                    proj["pretax"] += rem_bonus_401k
                if rem_bonus_net > ZERO:
                    proj["net_pay"] += rem_bonus_net

    # IRS Annual Contribution Limit Trackers
    _, rules = get_tax_year_rules(year)
    limits_cfg = rules["irs_limits"]

    def _limit_entry(key: str, label: str, ytd_val: Decimal, proj_val: Decimal, cap_val: Decimal) -> dict[str, Any]:
        ytd_q = q2(ytd_val)
        proj_q = q2(proj_val)
        cap_q = q2(cap_val)
        rem_q = q2(max(ZERO, cap_q - ytd_q))
        pct = q2((ytd_q / cap_q) * HUNDRED) if cap_q > ZERO else ZERO
        proj_pct = q2((proj_q / cap_q) * HUNDRED) if cap_q > ZERO else ZERO
        return {
            "key": key,
            "label": label,
            "ytd": ytd_q,
            "projected_annual": proj_q,
            "cap": cap_q,
            "remaining": rem_q,
            "pct": pct,
            "projected_pct": proj_pct,
        }

    irs_limits = [
        _limit_entry(
            "401k_employee",
            "401(k) Employee Deferral (Trad + Roth)",
            ytd["trad_401k"] + ytd["roth_401k"],
            proj["trad_401k"] + proj["roth_401k"],
            limits_cfg["401k_employee"],
        ),
        _limit_entry(
            "hsa_family",
            "Family HSA (Employee + Employer)",
            ytd["hsa_employee"] + ytd["hsa_employer"],
            proj["hsa_employee"] + proj["hsa_employer"],
            limits_cfg["hsa_family"],
        ),
        _limit_entry(
            "dependent_care_fsa",
            "Dependent Care FSA",
            ytd["fsa_dependent_care"],
            proj["fsa_dependent_care"],
            limits_cfg["dependent_care_fsa"],
        ),
        _limit_entry(
            "ss_wage_base",
            "Social Security Wage Base Cap",
            ytd["gross"],
            proj["gross"],
            limits_cfg["ss_wage_base"],
        ),
    ]

    ytd_out: dict[str, Any] = {k: q2(v) for k, v in ytd.items()}
    ytd_out["paystub_count"] = len(paystubs)
    ytd_out["state_tax_by_state"] = {k: q2(v) for k, v in state_tax_by_state.items()}

    proj_out: dict[str, Any] = {k: q2(v) for k, v in proj.items()}
    proj_out["w2_taxable_wages"] = q2(max(ZERO, proj["gross"] - proj["pretax"]))
    proj_out["remaining_pay_periods"] = max_remaining_periods
    proj_out["state_tax_by_state"] = {k: q2(v) for k, v in proj_state_tax_by_state.items()}

    return ytd_out, proj_out, irs_limits


async def _fetch_paystub_lines_summary_for_year(conn: Any, year: int) -> list[dict[str, Any]]:
    """Aggregate ``fin.paystub_lines`` by ``(section, label)`` using per-earner GREATEST(current sum, YTD)."""
    start = date(year, 1, 1)
    end = date(year, 12, 31)
    async with conn.cursor() as cur:
        await cur.execute(
            """
            WITH per_earner AS (
                SELECT
                    COALESCE(p.income_source_id, -1) AS src_key,
                    LOWER(TRIM(COALESCE(p.earner_name, ''))) AS earner_key,
                    l.section,
                    TRIM(l.label) AS label,
                    COALESCE(SUM(l.current_amount), 0) AS cur_sum,
                    COALESCE(MAX(l.ytd_amount), 0) AS ytd_max,
                    COUNT(*) AS line_count
                FROM fin.paystub_lines l
                JOIN fin.paystubs p ON p.id = l.paystub_id
                WHERE p.pay_date >= %s AND p.pay_date <= %s
                GROUP BY
                    COALESCE(p.income_source_id, -1),
                    LOWER(TRIM(COALESCE(p.earner_name, ''))),
                    l.section,
                    TRIM(l.label)
                HAVING COALESCE(SUM(l.current_amount), 0) > 0 OR COALESCE(MAX(l.ytd_amount), 0) > 0
            )
            SELECT
                section,
                label,
                COALESCE(SUM(cur_sum), 0) AS total_current,
                COALESCE(SUM(ytd_max), 0) AS max_ytd,
                COALESCE(SUM(GREATEST(cur_sum, ytd_max)), 0) AS effective_ytd,
                SUM(line_count) AS line_count
            FROM per_earner
            GROUP BY section, label
            ORDER BY COALESCE(SUM(GREATEST(cur_sum, ytd_max)), 0) DESC, label ASC
            """,
            (start, end),
        )
        rows = await cur.fetchall()
    return [dict(r) for r in rows]


def _build_annual_distributions(
    year: int,
    ytd_summary: dict[str, Any],
    projected_annual: dict[str, Any],
    tax_estimate: dict[str, Any],
    detected_ledger_items: list[dict[str, Any]],
    paystub_line_agg: list[dict[str, Any]],
) -> list[dict[str, Any]]:
    """Build dynamic Annual Distributions with live Tax Targets, active contributions, and AI custom items."""
    _, rules = get_tax_year_rules(year)
    limits_cfg = rules["irs_limits"]
    distributions: list[dict[str, Any]] = []

    def _entry(
        *,
        key: str,
        label: str,
        category: str,
        ytd_amount: Decimal,
        projected_amount: Decimal,
        target_amount: Decimal | None = None,
        target_label: str = "",
        employer_amount: Decimal | None = None,
        employer_projected_amount: Decimal | None = None,
        section: str | None = None,
        line_count: int | None = None,
    ) -> dict[str, Any]:
        ytd_q = q2(ytd_amount)
        proj_q = q2(projected_amount)
        tgt_q = q2(target_amount) if target_amount is not None else None
        rem_q = q2(max(ZERO, tgt_q - ytd_q)) if tgt_q is not None else None
        var_q = q2(proj_q - tgt_q) if tgt_q is not None else None
        ytd_pct = q2((ytd_q / tgt_q) * HUNDRED) if (tgt_q is not None and tgt_q > ZERO) else None
        proj_pct = q2((proj_q / tgt_q) * HUNDRED) if (tgt_q is not None and tgt_q > ZERO) else None
        item: dict[str, Any] = {
            "key": key,
            "label": label,
            "category": category,
            "ytd_amount": ytd_q,
            "projected_amount": proj_q,
            "target_amount": tgt_q,
            "remaining_amount": rem_q,
            "projected_variance": var_q,
            "target_label": target_label,
            "ytd_pct": ytd_pct,
            "projected_pct": proj_pct,
        }
        if employer_amount is not None:
            item["employer_amount"] = q2(employer_amount)
        if employer_projected_amount is not None:
            item["employer_projected_amount"] = q2(employer_projected_amount)
        if section is not None:
            item["section"] = section
        if line_count is not None:
            item["line_count"] = line_count
        return item

    # 1. Tax Distributions (category = 'tax')
    fed_ytd = to_decimal(ytd_summary.get("federal_tax"))
    fed_proj = to_decimal(projected_annual.get("federal_tax"))
    fed_est = tax_estimate.get("federal") if isinstance(tax_estimate.get("federal"), dict) else {}
    fed_target = to_decimal(fed_est.get("line_24_total_tax"))
    if fed_ytd > ZERO or fed_target > ZERO:
        distributions.append(
            _entry(
                key="federal_income_tax",
                label="Federal Income Tax",
                category="tax",
                ytd_amount=fed_ytd,
                projected_amount=fed_proj,
                target_amount=fed_target,
                target_label="Est. 1040 Required",
            )
        )

    ytd_state_map = {
        str(k).upper(): to_decimal(v)
        for k, v in (ytd_summary.get("state_tax_by_state") or {}).items()
    }
    proj_state_map = {
        str(k).upper(): to_decimal(v)
        for k, v in (projected_annual.get("state_tax_by_state") or {}).items()
    }
    state_ws_list = tax_estimate.get("states") if isinstance(tax_estimate.get("states"), list) else []
    state_ws_map: dict[str, dict[str, Any]] = {}
    ordered_states: list[str] = []
    for ws in state_ws_list:
        if not isinstance(ws, dict):
            continue
        st_code = str(ws.get("state") or "").strip().upper()
        if st_code:
            state_ws_map[st_code] = ws
            if st_code not in ordered_states:
                ordered_states.append(st_code)
    for st_code in (*ytd_state_map.keys(), *proj_state_map.keys()):
        if st_code and st_code not in ordered_states:
            ordered_states.append(st_code)

    for st_code in ordered_states:
        ws = state_ws_map.get(st_code)
        st_ytd = ytd_state_map.get(st_code, ZERO)
        if st_code in proj_state_map:
            st_proj = proj_state_map[st_code]
        elif ws is not None:
            st_proj = to_decimal(ws.get("state_withheld"))
        else:
            st_proj = st_ytd
        st_target = to_decimal(ws.get("net_tax")) if ws is not None else ZERO
        if st_ytd > ZERO or st_target > ZERO:
            distributions.append(
                _entry(
                    key=f"state_tax_{st_code.lower()}",
                    label=f"State Tax ({st_code})",
                    category="tax",
                    ytd_amount=st_ytd,
                    projected_amount=st_proj,
                    target_amount=st_target,
                    target_label=f"Est. {st_code} Required",
                )
            )

    local_ytd = to_decimal(ytd_summary.get("local_tax"))
    local_proj = to_decimal(projected_annual.get("local_tax"))
    if local_ytd > ZERO:
        distributions.append(
            _entry(
                key="local_tax",
                label="Local Tax",
                category="tax",
                ytd_amount=local_ytd,
                projected_amount=local_proj,
            )
        )

    fica_ytd = to_decimal(ytd_summary.get("social_security")) + to_decimal(ytd_summary.get("medicare"))
    fica_proj = to_decimal(projected_annual.get("social_security")) + to_decimal(
        projected_annual.get("medicare")
    )
    proj_gross = max(ZERO, to_decimal(projected_annual.get("gross")))
    ss_wage_base = to_decimal(limits_cfg["ss_wage_base"])
    fica_target = q2(
        min(proj_gross, ss_wage_base) * Decimal("0.062")
        + proj_gross * Decimal("0.0145")
        + max(ZERO, proj_gross - Decimal("250000")) * Decimal("0.009")
    )
    if fica_ytd > ZERO or fica_target > ZERO:
        distributions.append(
            _entry(
                key="fica_tax",
                label="FICA (Social Security & Medicare)",
                category="tax",
                ytd_amount=fica_ytd,
                projected_amount=fica_proj,
                target_amount=fica_target,
                target_label="Est. FICA Required",
            )
        )

    # 2. Contribution & Benefit Distributions (category = 'contribution', ONLY when YTD > 0)
    emp_401k_ytd = to_decimal(ytd_summary.get("trad_401k")) + to_decimal(ytd_summary.get("roth_401k"))
    emp_401k_proj = to_decimal(projected_annual.get("trad_401k")) + to_decimal(
        projected_annual.get("roth_401k")
    )
    er_401k_ytd = to_decimal(ytd_summary.get("employer_401k_match"))
    er_401k_proj = to_decimal(projected_annual.get("employer_401k_match"))
    if emp_401k_ytd > ZERO or er_401k_ytd > ZERO:
        distributions.append(
            _entry(
                key="401k_contributions",
                label="401(k) Contributions",
                category="contribution",
                ytd_amount=emp_401k_ytd,
                projected_amount=emp_401k_proj,
                target_amount=to_decimal(limits_cfg["401k_employee"]),
                target_label=f"{year} IRS Employee Limit",
                employer_amount=er_401k_ytd,
                employer_projected_amount=er_401k_proj,
            )
        )

    hsa_ytd = to_decimal(ytd_summary.get("hsa_employee")) + to_decimal(ytd_summary.get("hsa_employer"))
    hsa_proj = to_decimal(projected_annual.get("hsa_employee")) + to_decimal(
        projected_annual.get("hsa_employer")
    )
    if hsa_ytd > ZERO:
        distributions.append(
            _entry(
                key="hsa",
                label="Health Savings Account (HSA)",
                category="contribution",
                ytd_amount=hsa_ytd,
                projected_amount=hsa_proj,
                target_amount=to_decimal(limits_cfg["hsa_family"]),
                target_label=f"{year} IRS Family HSA Limit",
                employer_amount=to_decimal(ytd_summary.get("hsa_employer")),
                employer_projected_amount=to_decimal(projected_annual.get("hsa_employer")),
            )
        )

    fsa_ytd = to_decimal(ytd_summary.get("fsa_dependent_care"))
    fsa_proj = to_decimal(projected_annual.get("fsa_dependent_care"))
    if fsa_ytd > ZERO:
        distributions.append(
            _entry(
                key="dependent_care_fsa",
                label="Dependent Care FSA",
                category="contribution",
                ytd_amount=fsa_ytd,
                projected_amount=fsa_proj,
                target_amount=to_decimal(limits_cfg["dependent_care_fsa"]),
                target_label=f"{year} IRS DCFSA Limit",
            )
        )

    health_ytd = to_decimal(ytd_summary.get("health_insurance"))
    health_proj = to_decimal(projected_annual.get("health_insurance"))
    if health_ytd > ZERO:
        distributions.append(
            _entry(
                key="health_insurance",
                label="Health / Medical Insurance",
                category="contribution",
                ytd_amount=health_ytd,
                projected_amount=health_proj,
            )
        )

    ledger_529 = ZERO
    for bucket in detected_ledger_items:
        if isinstance(bucket, dict) and bucket.get("bucket") == "state_529":
            ledger_529 += max(ZERO, to_decimal(bucket.get("total_amount")))

    def _line_effective_ytd(ln: dict[str, Any]) -> Decimal:
        if ln.get("effective_ytd") is not None:
            return max(ZERO, q2(to_decimal(ln.get("effective_ytd"))))
        return max(
            ZERO,
            q2(to_decimal(ln.get("total_current"))),
            q2(to_decimal(ln.get("max_ytd"))),
        )

    paystub_529 = ZERO
    for ln in paystub_line_agg:
        lbl = str(ln.get("label") or "").strip()
        if lbl and _LINE_529_RE.search(lbl):
            paystub_529 += _line_effective_ytd(ln)

    total_529_ytd = q2(ledger_529 + paystub_529)
    if total_529_ytd > ZERO:
        distributions.append(
            _entry(
                key="college_529",
                label="529 College Savings",
                category="contribution",
                ytd_amount=total_529_ytd,
                projected_amount=total_529_ytd,
            )
        )

    # 3. Dynamic AI / Custom Paystub Line Items (category = 'custom')
    earning_line_labels = {
        str(ln.get("label") or "").strip().lower()
        for ln in paystub_line_agg
        if str(ln.get("section") or "").strip().lower() == "earning"
    }
    seen_custom_keys: set[str] = set()
    for ln in paystub_line_agg:
        section = str(ln.get("section") or "").strip().lower()
        label = str(ln.get("label") or "").strip()
        amt = _line_effective_ytd(ln)
        if not label or amt <= ZERO:
            continue
        if _STANDARD_PAYSTUB_LINE_RE.search(label) or _LINE_529_RE.search(label):
            continue
        # Pretax medical/dental/vision are already included in Health / Medical Insurance above
        if section == "pretax" and _YTD_HEALTH_RE.search(label):
            continue
        # Skip Workday posttax imputed offset lines that duplicate an earning label
        if section == "posttax" and label.lower() in earning_line_labels:
            continue
        if local_ytd > ZERO and _LOCAL_TAX_LINE_RE.search(label):
            continue
        slug = re.sub(r"[^a-z0-9]+", "_", f"{section}_{label}".lower()).strip("_") or "item"
        key = f"custom_{slug}"
        if key in seen_custom_keys:
            continue
        seen_custom_keys.add(key)
        distributions.append(
            _entry(
                key=key,
                label=label,
                category="custom",
                ytd_amount=amt,
                projected_amount=amt,
                section=section,
                line_count=int(ln.get("line_count") or 1),
            )
        )

    return distributions


async def _detect_ledger_tax_items(conn: Any, year: int) -> list[dict[str, Any]]:
    """Scan ``fin.transactions`` for ``year`` to surface potential tax-deductible items."""
    start = date(year, 1, 1)
    end = date(year, 12, 31)
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT
                t.id,
                t.posted_date,
                t.amount,
                t.merchant_name,
                t.description,
                COALESCE(c.name, '') AS category_name
            FROM fin.transactions t
            JOIN fin.accounts a ON a.id = t.account_id
            LEFT JOIN fin.categories c ON c.id = t.category_id
            WHERE a.is_active = TRUE
              AND t.is_transfer = FALSE
              AND t.amount < 0
              AND t.posted_date >= %s
              AND t.posted_date <= %s
            ORDER BY t.posted_date DESC, t.id DESC
            """,
            (start, end),
        )
        rows = await cur.fetchall()

    buckets: dict[str, dict[str, Any]] = {}
    for row in rows:
        merchant = str(row.get("merchant_name") or "")
        desc = str(row.get("description") or "")
        cat = str(row.get("category_name") or "")
        haystack = f"{merchant} {desc}"
        amt = abs(to_decimal(row.get("amount")))
        if amt <= ZERO:
            continue

        matched_bucket: tuple[str, str, str] | None = None
        if cat.lower() == "childcare & family":
            matched_bucket = ("childcare", "Childcare & Babysitting (Form 2441 Candidate)", "dependent_care_2441")
        elif cat.lower() == "529 & investing" and ("529" in haystack.lower() or "ideal" in haystack.lower() or "my529" in haystack.lower()):
            matched_bucket = ("state_529", "529 Education Savings (IDeal / my529 Candidate)", "state_529")

        if matched_bucket is None:
            for key, label, adj_type, pattern in _LEDGER_DETECTION_PATTERNS:
                if pattern.search(haystack):
                    matched_bucket = (key, label, adj_type)
                    break

        if matched_bucket is None:
            continue

        key, label, adj_type = matched_bucket
        bucket = buckets.setdefault(
            key,
            {
                "bucket": key,
                "label": label,
                "suggested_adjustment_type": adj_type,
                "total_amount": ZERO,
                "tx_count": 0,
                "transactions": [],
            },
        )
        bucket["total_amount"] += amt
        bucket["tx_count"] += 1
        if len(bucket["transactions"]) < 10:
            bucket["transactions"].append(
                {
                    "id": int(row["id"]),
                    "posted_date": row["posted_date"].isoformat() if isinstance(row["posted_date"], date) else str(row["posted_date"]),
                    "merchant_name": merchant,
                    "description": desc,
                    "category_name": cat,
                    "amount": float(q2(amt)),
                }
            )

    result = []
    for item in buckets.values():
        result.append(
            {
                "bucket": item["bucket"],
                "label": item["label"],
                "suggested_adjustment_type": item["suggested_adjustment_type"],
                "total_amount": float(q2(item["total_amount"])),
                "tx_count": item["tx_count"],
                "transactions": item["transactions"],
            }
        )
    result.sort(key=lambda x: -x["total_amount"])
    return result


async def _fetch_debt_interest_for_year(conn: Any, year: int) -> tuple[Decimal, Decimal]:
    """Sum mortgage and student loan interest recorded in ``fin.debt_reconciliations`` for ``year``."""
    start = date(year, 1, 1)
    end = date(year, 12, 31)
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT
                dp.tax_interest_category,
                COALESCE(SUM(dr.interest_paid), 0) AS total_interest
            FROM fin.debt_reconciliations dr
            JOIN fin.debt_profiles dp ON dp.account_id = dr.account_id
            JOIN fin.accounts a ON a.id = dr.account_id
            WHERE a.is_active = TRUE
              AND dr.reconcile_date >= %s
              AND dr.reconcile_date <= %s
              AND dp.tax_interest_category IN ('mortgage_1098', 'heloc', 'student_loan_1098e')
            GROUP BY dp.tax_interest_category
            """,
            (start, end),
        )
        rows = await cur.fetchall()

    mortgage_int = ZERO
    student_loan_int = ZERO
    for r in rows:
        cat = str(r.get("tax_interest_category") or "")
        amt = max(ZERO, to_decimal(r.get("total_interest")))
        if cat in ("mortgage_1098", "heloc"):
            mortgage_int += amt
        elif cat == "student_loan_1098e":
            student_loan_int += amt
    return q2(mortgage_int), q2(student_loan_int)


async def _fetch_latest_stubs_by_source(conn: Any) -> dict[int, dict[str, Any]]:
    """Fetch the most recent paystub per ``income_source_id`` across all years for forward projections."""
    async with conn.cursor() as cur:
        await cur.execute(
            """
            SELECT DISTINCT ON (income_source_id) *
            FROM fin.paystubs
            WHERE income_source_id IS NOT NULL
            ORDER BY
                income_source_id,
                (bonus_pay > 0 AND bonus_pay >= gross_pay * 0.5) ASC,
                pay_date DESC,
                id DESC
            """
        )
        rows = await cur.fetchall()
    return {int(r["income_source_id"]): dict(r) for r in rows if r.get("income_source_id") is not None}


async def _build_tax_estimate_bundle(
    conn: Any,
    year: int,
    *,
    sources: list[dict[str, Any]] | None = None,
    paystubs: list[dict[str, Any]] | None = None,
    projected_annual: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """Load all tax inputs from PostgreSQL and compute the full Federal + Multi-State tax estimate."""
    profile = await _ensure_tax_profile(conn, year)

    async with conn.cursor() as cur:
        if sources is None:
            await cur.execute("SELECT * FROM fin.income_sources WHERE is_active = TRUE ORDER BY earner_name, id")
            sources = [dict(r) for r in await cur.fetchall()]

        await cur.execute(
            "SELECT * FROM fin.tax_documents WHERE tax_year = %s ORDER BY form_type, id DESC",
            (year,),
        )
        documents = [dict(r) for r in await cur.fetchall()]

        await cur.execute(
            """
            SELECT * FROM fin.tax_adjustments
            WHERE tax_year = %s
            ORDER BY is_applied DESC, (estimated_federal_savings + estimated_state_savings) DESC, id DESC
            """,
            (year,),
        )
        adjustments = [dict(r) for r in await cur.fetchall()]

    if paystubs is None:
        paystubs = await _fetch_paystubs_for_year(conn, year)
    if projected_annual is None:
        latest_by_source = await _fetch_latest_stubs_by_source(conn) if year > date.today().year else None
        _, projected_annual, _ = _compute_income_ytd_and_projection(
            year,
            sources,
            paystubs,
            latest_stubs_by_source=latest_by_source,
        )

    debt_mortgage_int, debt_student_loan_int = await _fetch_debt_interest_for_year(conn, year)
    detected_ledger_items = await _detect_ledger_tax_items(conn, year)

    # Distribute projected state withholding across residency states when projecting a future relocation year
    # with zero actual paystubs for that year yet.
    residency = profile.get("state_residency") if isinstance(profile.get("state_residency"), list) else []
    proj_state_map = dict(projected_annual.get("state_tax_by_state") or {})
    if not paystubs and len(residency) > 1 and projected_annual["state_tax"] > ZERO:
        total_proj_st = projected_annual["state_tax"]
        proj_state_map = {}
        for entry in residency:
            st = str(entry.get("state") or "ID").upper()
            share = max(ZERO, min(Decimal("1"), to_decimal(entry.get("income_share"), Decimal("1"))))
            proj_state_map[st] = q2(total_proj_st * share)

    income_inputs: dict[str, Any] = {
        "wages": projected_annual["w2_taxable_wages"],
        "federal_withheld": projected_annual["federal_tax"],
        "state_withheld": projected_annual["state_tax"],
        "state_withheld_by_state": proj_state_map,
        "fsa_dependent_care": projected_annual["fsa_dependent_care"],
    }
    deduction_inputs: dict[str, Any] = {
        "mortgage_interest": debt_mortgage_int,
        "student_loan_interest": debt_student_loan_int,
    }
    remaining_periods = max(1, int(projected_annual.get("remaining_pay_periods") or 1))

    estimate = compute_full_tax_estimate(
        tax_year=year,
        profile=profile,
        income_inputs=income_inputs,
        deduction_inputs=deduction_inputs,
        document_inputs=documents,
        adjustments=adjustments,
        remaining_pay_periods=remaining_periods,
    )

    using_w2 = any(str(d.get("form_type") or "").upper() == "W-2" for d in documents)

    return {
        "year": year,
        "profile": serialize_row(profile),
        "estimate": serialize_value(estimate),
        "raw_context": {
            "profile": profile,
            "income_inputs": income_inputs,
            "deduction_inputs": deduction_inputs,
            "documents": documents,
            "adjustments": adjustments,
        },
        "data_sources": {
            "using_w2_documents": using_w2,
            "paystub_count": len(paystubs),
            "remaining_pay_periods": int(projected_annual.get("remaining_pay_periods") or 0),
            "debt_reconciliation_mortgage_interest": float(debt_mortgage_int),
            "debt_reconciliation_student_loan_interest": float(debt_student_loan_int),
        },
        "documents": serialize_rows(documents),
        "adjustments": serialize_rows(adjustments),
        "detected_ledger_items": detected_ledger_items,
        "disclaimer": _TAX_DISCLAIMER,
    }


# ---------------------------------------------------------------------------
# Income & Paystub Endpoints
# ---------------------------------------------------------------------------


@router.get("/api/income/summary")
async def get_income_summary(
    year: int | None = Query(default=None, ge=2020, le=2035),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    target_year = year or date.today().year
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "SELECT * FROM fin.income_sources WHERE is_active = TRUE ORDER BY earner_name, id"
            )
            sources = [dict(r) for r in await cur.fetchall()]
        paystubs_raw = await _fetch_paystubs_for_year(conn, target_year)
        latest_by_source = await _fetch_latest_stubs_by_source(conn) if target_year > date.today().year else None

        ytd_summary, projected_annual, irs_limits = _compute_income_ytd_and_projection(
            target_year,
            sources,
            paystubs_raw,
            latest_stubs_by_source=latest_by_source,
        )

        tax_bundle = await _build_tax_estimate_bundle(
            conn,
            target_year,
            sources=sources,
            paystubs=paystubs_raw,
            projected_annual=projected_annual,
        )
        paystub_line_agg = await _fetch_paystub_lines_summary_for_year(conn, target_year)

    actual_bonus_by_source: dict[int, Decimal] = {}
    for p in paystubs_raw:
        src_id = p.get("income_source_id")
        if src_id is not None:
            actual_bonus_by_source[int(src_id)] = actual_bonus_by_source.get(int(src_id), ZERO) + to_decimal(
                p.get("bonus_pay")
            )

    enriched_sources = [
        _enrich_income_source(src, actual_bonus_by_source.get(int(src["id"]), ZERO))
        for src in sources
    ]

    annual_distributions = _build_annual_distributions(
        target_year,
        ytd_summary,
        projected_annual,
        tax_bundle["estimate"],
        tax_bundle["detected_ledger_items"],
        paystub_line_agg,
    )

    return {
        "year": target_year,
        "income_sources": enriched_sources,
        "paystubs": [_format_paystub_row(p) for p in paystubs_raw],
        "ytd_summary": serialize_value(ytd_summary),
        "irs_limits": serialize_value(irs_limits),
        "annual_distributions": serialize_value(annual_distributions),
        "projected_annual": serialize_value(projected_annual),
    }


@router.post("/api/income/sources", status_code=201)
async def create_income_source(
    body: IncomeSourceCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    if body.pay_cadence not in _PAY_CADENCES:
        raise HTTPException(
            status_code=400,
            detail=f"Invalid pay_cadence {body.pay_cadence!r}. Allowed: {sorted(_PAY_CADENCES)}",
        )
    bonus_cadence = body.bonus_cadence.strip().lower()
    if bonus_cadence not in _BONUS_CADENCES:
        raise HTTPException(
            status_code=400,
            detail=f"Invalid bonus_cadence {body.bonus_cadence!r}. Allowed: {sorted(_BONUS_CADENCES)}",
        )
    bonus_mode = body.bonus_mode.strip().lower()
    if bonus_mode not in _BONUS_MODES:
        raise HTTPException(
            status_code=400,
            detail=f"Invalid bonus_mode {body.bonus_mode!r}. Allowed: {sorted(_BONUS_MODES)}",
        )

    earner_clean = body.earner_name.strip()
    employer_clean = body.employer_name.strip()
    source_name = body.source_name.strip() or _source_display_label(earner_clean, employer_clean)
    norm_tax_rate = _normalize_bonus_tax_rate(body.bonus_est_tax_rate, Decimal("0.30"))
    norm_401k_pct = max(ZERO, min(Decimal("99.99"), to_decimal(body.bonus_contrib_401k_pct)))

    effective_annual_bonus = body.annual_bonus
    if bonus_cadence != "none":
        est = _compute_source_bonus_estimate(
            {
                "gross_annual": body.gross_annual,
                "annual_bonus": body.annual_bonus,
                "bonus_cadence": bonus_cadence,
                "bonus_mode": bonus_mode,
                "bonus_fixed_amount": body.bonus_fixed_amount,
                "bonus_target_pct": body.bonus_target_pct,
                "bonus_perf_multiplier": body.bonus_perf_multiplier,
                "bonus_est_tax_rate": norm_tax_rate,
                "bonus_contrib_401k_pct": norm_401k_pct,
            }
        )
        effective_annual_bonus = est["annual_gross_est"]

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO fin.income_sources (
                    earner_name, source_name, employer_name, pay_cadence,
                    net_per_paycheck, gross_annual, annual_bonus,
                    bonus_cadence, bonus_mode, bonus_fixed_amount, bonus_target_pct,
                    bonus_perf_multiplier, bonus_est_tax_rate, bonus_contrib_401k_pct,
                    retirement_contrib_per_paycheck, employer_match_per_paycheck,
                    is_first_of_month, default_breakdown, notes
                )
                VALUES (
                    %s, %s, %s, %s,
                    %s, %s, %s,
                    %s, %s, %s, %s,
                    %s, %s, %s,
                    %s, %s,
                    %s, %s, %s
                )
                RETURNING *
                """,
                (
                    earner_clean,
                    source_name,
                    employer_clean,
                    body.pay_cadence,
                    body.net_per_paycheck,
                    body.gross_annual,
                    effective_annual_bonus,
                    bonus_cadence,
                    bonus_mode,
                    body.bonus_fixed_amount,
                    body.bonus_target_pct,
                    body.bonus_perf_multiplier,
                    norm_tax_rate,
                    norm_401k_pct,
                    body.retirement_contrib_per_paycheck,
                    body.employer_match_per_paycheck,
                    body.is_first_of_month,
                    Jsonb(body.default_breakdown),
                    body.notes.strip(),
                ),
            )
            row = await cur.fetchone()
        await conn.commit()
    return {"income_source": _enrich_income_source(dict(row))}


@router.patch("/api/income/sources/{source_id}")
async def update_income_source(
    source_id: int,
    body: IncomeSourceUpdate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_unset=True)
    if not updates:
        raise HTTPException(status_code=400, detail="No fields to update")
    if "pay_cadence" in updates and updates["pay_cadence"] not in _PAY_CADENCES:
        raise HTTPException(status_code=400, detail=f"Invalid pay_cadence {updates['pay_cadence']!r}")
    if "bonus_cadence" in updates:
        bc = str(updates["bonus_cadence"] or "").strip().lower()
        if bc not in _BONUS_CADENCES:
            raise HTTPException(status_code=400, detail=f"Invalid bonus_cadence {updates['bonus_cadence']!r}")
        updates["bonus_cadence"] = bc
    if "bonus_mode" in updates:
        bm = str(updates["bonus_mode"] or "").strip().lower()
        if bm not in _BONUS_MODES:
            raise HTTPException(status_code=400, detail=f"Invalid bonus_mode {updates['bonus_mode']!r}")
        updates["bonus_mode"] = bm
    if "bonus_est_tax_rate" in updates and updates["bonus_est_tax_rate"] is not None:
        updates["bonus_est_tax_rate"] = _normalize_bonus_tax_rate(updates["bonus_est_tax_rate"])
    if "bonus_contrib_401k_pct" in updates and updates["bonus_contrib_401k_pct"] is not None:
        updates["bonus_contrib_401k_pct"] = max(
            ZERO, min(Decimal("99.99"), to_decimal(updates["bonus_contrib_401k_pct"]))
        )

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.income_sources WHERE id = %s", (source_id,))
            existing = await cur.fetchone()
            if not existing:
                raise HTTPException(status_code=404, detail="Income source not found")

            merged = {**dict(existing), **updates}
            eff_bonus_cadence = str(merged.get("bonus_cadence") or "none").strip().lower()
            if eff_bonus_cadence != "none":
                est = _compute_source_bonus_estimate(merged)
                updates["annual_bonus"] = est["annual_gross_est"]
            elif "bonus_cadence" in updates and "annual_bonus" not in updates:
                updates["annual_bonus"] = ZERO

            clauses: list[str] = []
            vals: list[Any] = []
            for col, val in updates.items():
                if col not in _SOURCE_UPDATE_COLS:
                    continue
                if isinstance(val, str):
                    val = val.strip()
                if col == "default_breakdown":
                    val = Jsonb(val or {})
                clauses.append(f"{col} = %s")
                vals.append(val)

            if not clauses:
                raise HTTPException(status_code=400, detail="No valid fields to update")

            clauses.append("updated_at = NOW()")
            vals.append(source_id)

            await cur.execute(
                f"UPDATE fin.income_sources SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            row = await cur.fetchone()
        await conn.commit()
    return {"income_source": _enrich_income_source(dict(row))}


@router.delete("/api/income/sources/{source_id}")
async def delete_income_source(
    source_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "UPDATE fin.income_sources SET is_active = FALSE, updated_at = NOW() WHERE id = %s RETURNING id",
                (source_id,),
            )
            row = await cur.fetchone()
            if not row:
                raise HTTPException(status_code=404, detail="Income source not found")
        await conn.commit()
    return {"ok": True, "id": int(row["id"])}


@router.post("/api/income/paystubs", status_code=201)
async def create_paystub(
    body: PaystubCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    if body.source not in _PAYSTUB_SOURCES:
        raise HTTPException(status_code=400, detail=f"Invalid paystub source {body.source!r}")
    for line in body.lines:
        if line.section not in _PAYSTUB_LINE_SECTIONS:
            raise HTTPException(status_code=400, detail=f"Invalid paystub line section {line.section!r}")

    earner_clean = body.earner_name.strip()
    employer_clean = body.employer_name.strip()
    state_code = (body.state_code or "ID").strip().upper() or "ID"
    is_bonus = _is_bonus_stub(body)
    income_source_id = body.income_source_id
    auto_created_source = False

    async with db.connection() as conn:
        matched_tx_id = body.matched_transaction_id
        if matched_tx_id is None and body.net_pay > ZERO:
            matched_tx_id = await _find_matching_checking_tx(conn, body.pay_date, body.net_pay)

        async with conn.cursor() as cur:
            if income_source_id is None:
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
                    (earner_clean, employer_clean, employer_clean),
                )
                matched_src = await cur.fetchone()
                if matched_src:
                    income_source_id = int(matched_src["id"])
                    if employer_clean and not str(matched_src.get("employer_name") or "").strip():
                        await cur.execute(
                            """
                            UPDATE fin.income_sources
                            SET employer_name = %s, updated_at = NOW()
                            WHERE id = %s
                            """,
                            (employer_clean, income_source_id),
                        )
                else:
                    src_label = _source_display_label(earner_clean, employer_clean)
                    init_net = body.net_pay if body.bonus_pay == ZERO else ZERO
                    init_ret = q2(body.trad_401k + body.roth_401k) if not is_bonus else ZERO
                    init_match = body.employer_401k_match if not is_bonus else ZERO
                    await cur.execute(
                        """
                        INSERT INTO fin.income_sources (
                            earner_name, source_name, employer_name, pay_cadence,
                            net_per_paycheck, retirement_contrib_per_paycheck,
                            employer_match_per_paycheck, is_active, notes
                        )
                        VALUES (%s, %s, %s, 'semi_monthly', %s, %s, %s, TRUE, 'Auto-created from paystub')
                        RETURNING id
                        """,
                        (
                            earner_clean,
                            src_label,
                            employer_clean,
                            init_net,
                            init_ret,
                            init_match,
                        ),
                    )
                    created_src = await cur.fetchone()
                    income_source_id = int(created_src["id"])
                    auto_created_source = True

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
                    %s, %s, %s, %s, %s
                )
                RETURNING id
                """,
                (
                    income_source_id,
                    earner_clean,
                    employer_clean,
                    body.pay_date,
                    body.period_start,
                    body.period_end,
                    body.gross_pay,
                    body.pretax_deductions,
                    body.federal_tax_withheld,
                    body.state_tax_withheld,
                    body.local_tax_withheld,
                    state_code,
                    body.social_security_tax,
                    body.medicare_tax,
                    body.posttax_deductions,
                    body.net_pay,
                    body.trad_401k,
                    body.roth_401k,
                    body.employer_401k_match,
                    body.hsa_employee,
                    body.hsa_employer,
                    body.fsa_dependent_care,
                    body.health_insurance,
                    body.bonus_pay,
                    body.ytd_gross,
                    body.ytd_federal_tax,
                    body.ytd_state_tax,
                    matched_tx_id,
                    body.is_estimated,
                    body.source,
                    Jsonb(body.raw_extraction),
                    body.notes.strip(),
                ),
            )
            stub_id = int((await cur.fetchone())["id"])

            for line in body.lines:
                await cur.execute(
                    """
                    INSERT INTO fin.paystub_lines (paystub_id, section, label, current_amount, ytd_amount)
                    VALUES (%s, %s, %s, %s, %s)
                    """,
                    (stub_id, line.section, line.label.strip(), line.current_amount, line.ytd_amount),
                )

            if income_source_id is not None and not is_bonus:
                breakdown_snapshot = {
                    "gross_pay": float(body.gross_pay),
                    "pretax_deductions": float(body.pretax_deductions),
                    "federal_tax_withheld": float(body.federal_tax_withheld),
                    "state_tax_withheld": float(body.state_tax_withheld),
                    "local_tax_withheld": float(body.local_tax_withheld),
                    "state_code": state_code,
                    "social_security_tax": float(body.social_security_tax),
                    "medicare_tax": float(body.medicare_tax),
                    "posttax_deductions": float(body.posttax_deductions),
                    "net_pay": float(body.net_pay),
                    "trad_401k": float(body.trad_401k),
                    "roth_401k": float(body.roth_401k),
                    "employer_401k_match": float(body.employer_401k_match),
                    "hsa_employee": float(body.hsa_employee),
                    "hsa_employer": float(body.hsa_employer),
                    "fsa_dependent_care": float(body.fsa_dependent_care),
                    "health_insurance": float(body.health_insurance),
                }
                ret_contrib = body.trad_401k + body.roth_401k
                await cur.execute(
                    """
                    UPDATE fin.income_sources
                    SET
                        net_per_paycheck = CASE WHEN %s > 0 THEN %s ELSE net_per_paycheck END,
                        retirement_contrib_per_paycheck = CASE WHEN %s > 0 THEN %s ELSE retirement_contrib_per_paycheck END,
                        employer_match_per_paycheck = CASE WHEN %s > 0 THEN %s ELSE employer_match_per_paycheck END,
                        default_breakdown = %s,
                        updated_at = NOW()
                    WHERE id = %s
                    """,
                    (
                        body.net_pay,
                        body.net_pay,
                        ret_contrib,
                        ret_contrib,
                        body.employer_401k_match,
                        body.employer_401k_match,
                        Jsonb(breakdown_snapshot),
                        income_source_id,
                    ),
                )

        await conn.commit()
        full_stub = await _fetch_single_paystub(conn, stub_id)

    return {
        "paystub": _format_paystub_row(full_stub or {}),
        "auto_created_source": auto_created_source,
    }


@router.patch("/api/income/paystubs/{stub_id}")
async def update_paystub(
    stub_id: int,
    body: PaystubUpdate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_unset=True)
    lines = updates.pop("lines", None)
    if not updates and lines is None:
        raise HTTPException(status_code=400, detail="No fields to update")

    if "source" in updates and updates["source"] not in _PAYSTUB_SOURCES:
        raise HTTPException(status_code=400, detail=f"Invalid paystub source {updates['source']!r}")
    if lines is not None:
        for line in body.lines or []:
            if line.section not in _PAYSTUB_LINE_SECTIONS:
                raise HTTPException(status_code=400, detail=f"Invalid paystub line section {line.section!r}")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.paystubs WHERE id = %s", (stub_id,))
            existing = await cur.fetchone()
            if not existing:
                raise HTTPException(status_code=404, detail="Paystub not found")

            # Auto-match if pay_date or net_pay changed and stub isn't matched yet
            if (
                "matched_transaction_id" not in updates
                and existing.get("matched_transaction_id") is None
                and ("net_pay" in updates or "pay_date" in updates)
            ):
                eff_date = updates.get("pay_date") or existing["pay_date"]
                eff_net = to_decimal(updates.get("net_pay", existing["net_pay"]))
                if eff_net > ZERO and isinstance(eff_date, date):
                    auto_tx = await _find_matching_checking_tx(
                        conn, eff_date, eff_net, exclude_stub_id=stub_id
                    )
                    if auto_tx is not None:
                        updates["matched_transaction_id"] = auto_tx

            if updates:
                clauses: list[str] = []
                vals: list[Any] = []
                for col, val in updates.items():
                    if col not in _PAYSTUB_UPDATE_COLS:
                        continue
                    if col == "state_code" and isinstance(val, str):
                        val = val.strip().upper() or "ID"
                    elif isinstance(val, str):
                        val = val.strip()
                    elif col == "raw_extraction":
                        val = Jsonb(val or {})
                    clauses.append(f"{col} = %s")
                    vals.append(val)
                if clauses:
                    vals.append(stub_id)
                    await cur.execute(
                        f"UPDATE fin.paystubs SET {', '.join(clauses)} WHERE id = %s",  # noqa: S608
                        vals,
                    )

            if lines is not None:
                await cur.execute("DELETE FROM fin.paystub_lines WHERE paystub_id = %s", (stub_id,))
                for line in body.lines or []:
                    await cur.execute(
                        """
                        INSERT INTO fin.paystub_lines (paystub_id, section, label, current_amount, ytd_amount)
                        VALUES (%s, %s, %s, %s, %s)
                        """,
                        (stub_id, line.section, line.label.strip(), line.current_amount, line.ytd_amount),
                    )

        await conn.commit()
        full_stub = await _fetch_single_paystub(conn, stub_id)

    return {"paystub": _format_paystub_row(full_stub or {})}


@router.delete("/api/income/paystubs/{stub_id}")
async def delete_paystub(
    stub_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM fin.paystubs WHERE id = %s RETURNING id", (stub_id,))
            row = await cur.fetchone()
            if not row:
                raise HTTPException(status_code=404, detail="Paystub not found")
        await conn.commit()
    return {"ok": True, "id": int(row["id"])}


# ---------------------------------------------------------------------------
# Tax Estimator (Federal Form 1040 + Idaho & Utah) Endpoints
# ---------------------------------------------------------------------------


@router.get("/api/taxes/estimate")
async def get_tax_estimate(
    year: int | None = Query(default=None, ge=2020, le=2035),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    target_year = year or date.today().year
    async with db.connection() as conn:
        bundle = await _build_tax_estimate_bundle(conn, target_year)
    bundle.pop("raw_context", None)
    return bundle


@router.put("/api/taxes/profile/{year}")
async def upsert_tax_profile(
    year: int,
    body: TaxProfilePut,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    if year < 2020 or year > 2035:
        raise HTTPException(status_code=400, detail="tax_year must be between 2020 and 2035")
    filing_status = body.filing_status.strip().lower()
    if filing_status not in VALID_FILING_STATUSES:
        raise HTTPException(
            status_code=400,
            detail=f"Invalid filing_status {body.filing_status!r}. Allowed: {sorted(VALID_FILING_STATUSES)}",
        )

    if body.state_residency is not None:
        for entry in body.state_residency:
            st = str(entry.get("state") or "").strip().upper()
            if not st or len(st) > 8:
                raise HTTPException(status_code=400, detail="Each state_residency entry must include a valid state code")
            share = to_decimal(entry.get("income_share"), Decimal("1"))
            if share < ZERO or share > Decimal("1"):
                raise HTTPException(status_code=400, detail="income_share must be between 0 and 1")

    async with db.connection() as conn:
        existing = await _ensure_tax_profile(conn, year)
        new_dependents = body.dependents if body.dependents is not None else existing["dependents"]
        new_residency = body.state_residency if body.state_residency is not None else existing["state_residency"]
        new_overrides = body.overrides if body.overrides is not None else existing["overrides"]
        new_notes = body.notes.strip() if body.notes is not None else existing["notes"]

        async with conn.cursor() as cur:
            await cur.execute(
                """
                UPDATE fin.tax_year_profiles
                SET
                    filing_status = %s,
                    dependents = %s,
                    state_residency = %s,
                    overrides = %s,
                    notes = %s,
                    updated_at = NOW()
                WHERE tax_year = %s
                RETURNING *
                """,
                (
                    filing_status,
                    Jsonb(new_dependents),
                    Jsonb(new_residency),
                    Jsonb(new_overrides),
                    new_notes,
                    year,
                ),
            )
            row = await cur.fetchone()
        await conn.commit()
    return {"profile": serialize_row(row)}


@router.post("/api/taxes/documents", status_code=201)
async def create_tax_document(
    body: TaxDocumentCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    form_type = body.form_type.strip()
    if form_type not in _TAX_FORM_TYPES:
        raise HTTPException(
            status_code=400,
            detail=f"Invalid form_type {form_type!r}. Allowed: {sorted(_TAX_FORM_TYPES)}",
        )
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO fin.tax_documents (
                    tax_year, form_type, issuer_name, recipient_name,
                    state_code, extracted_fields, source, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    body.tax_year,
                    form_type,
                    body.issuer_name.strip(),
                    body.recipient_name.strip(),
                    body.state_code.strip().upper(),
                    Jsonb(body.extracted_fields),
                    body.source.strip() or "manual",
                    body.notes.strip(),
                ),
            )
            row = await cur.fetchone()
        await conn.commit()
    return {"document": serialize_row(row)}


@router.delete("/api/taxes/documents/{doc_id}")
async def delete_tax_document(
    doc_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM fin.tax_documents WHERE id = %s RETURNING id", (doc_id,))
            row = await cur.fetchone()
            if not row:
                raise HTTPException(status_code=404, detail="Tax document not found")
        await conn.commit()
    return {"ok": True, "id": int(row["id"])}


@router.post("/api/taxes/adjustments", status_code=201)
async def create_tax_adjustment(
    body: TaxAdjustmentCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    if body.adjustment_type not in _TAX_ADJUSTMENT_TYPES:
        raise HTTPException(
            status_code=400,
            detail=f"Invalid adjustment_type {body.adjustment_type!r}. Allowed: {sorted(_TAX_ADJUSTMENT_TYPES)}",
        )
    if body.source not in _TAX_ADJUSTMENT_SOURCES:
        raise HTTPException(status_code=400, detail=f"Invalid source {body.source!r}")

    state_code = body.state_code.strip().upper()
    est_fed = body.estimated_federal_savings
    est_state = body.estimated_state_savings

    async with db.connection() as conn:
        if est_fed is None or est_state is None:
            bundle = await _build_tax_estimate_bundle(conn, body.tax_year)
            ctx = bundle["raw_context"]
            calc_fed, calc_state = estimate_single_adjustment_savings(
                tax_year=body.tax_year,
                profile=ctx["profile"],
                income_inputs=ctx["income_inputs"],
                deduction_inputs=ctx["deduction_inputs"],
                document_inputs=ctx["documents"],
                candidate_adjustment={
                    "adjustment_type": body.adjustment_type,
                    "amount": body.amount,
                    "state_code": state_code,
                },
                existing_adjustments=ctx["adjustments"],
            )
            if est_fed is None:
                est_fed = calc_fed
            if est_state is None:
                est_state = calc_state

        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO fin.tax_adjustments (
                    tax_year, title, description, adjustment_type, amount, state_code,
                    estimated_federal_savings, estimated_state_savings, is_applied, source
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    body.tax_year,
                    body.title.strip(),
                    body.description.strip(),
                    body.adjustment_type,
                    body.amount,
                    state_code,
                    est_fed,
                    est_state,
                    body.is_applied,
                    body.source,
                ),
            )
            row = await cur.fetchone()
        await conn.commit()
    return {"adjustment": serialize_row(row)}


@router.patch("/api/taxes/adjustments/{adj_id}")
async def update_tax_adjustment(
    adj_id: int,
    body: TaxAdjustmentUpdate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_unset=True)
    if not updates:
        raise HTTPException(status_code=400, detail="No fields to update")
    if "adjustment_type" in updates and updates["adjustment_type"] not in _TAX_ADJUSTMENT_TYPES:
        raise HTTPException(status_code=400, detail=f"Invalid adjustment_type {updates['adjustment_type']!r}")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.tax_adjustments WHERE id = %s", (adj_id,))
            existing = await cur.fetchone()
            if not existing:
                raise HTTPException(status_code=404, detail="Tax adjustment not found")

        # Recompute estimated savings if amount/type/state changed and caller did not pass explicit savings
        if (
            any(k in updates for k in ("amount", "adjustment_type", "state_code"))
            and "estimated_federal_savings" not in updates
            and "estimated_state_savings" not in updates
        ):
            target_year = int(existing["tax_year"])
            bundle = await _build_tax_estimate_bundle(conn, target_year)
            ctx = bundle["raw_context"]
            other_adjs = [a for a in ctx["adjustments"] if int(a["id"]) != adj_id]
            calc_fed, calc_state = estimate_single_adjustment_savings(
                tax_year=target_year,
                profile=ctx["profile"],
                income_inputs=ctx["income_inputs"],
                deduction_inputs=ctx["deduction_inputs"],
                document_inputs=ctx["documents"],
                candidate_adjustment={
                    "adjustment_type": updates.get("adjustment_type", existing["adjustment_type"]),
                    "amount": updates.get("amount", existing["amount"]),
                    "state_code": str(updates.get("state_code", existing["state_code"]) or "").upper(),
                },
                existing_adjustments=other_adjs,
            )
            updates["estimated_federal_savings"] = calc_fed
            updates["estimated_state_savings"] = calc_state

        clauses: list[str] = []
        vals: list[Any] = []
        for col, val in updates.items():
            if col not in _ADJUSTMENT_UPDATE_COLS:
                continue
            if col == "state_code" and isinstance(val, str):
                val = val.strip().upper()
            elif isinstance(val, str):
                val = val.strip()
            clauses.append(f"{col} = %s")
            vals.append(val)

        clauses.append("updated_at = NOW()")
        vals.append(adj_id)

        async with conn.cursor() as cur:
            await cur.execute(
                f"UPDATE fin.tax_adjustments SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            row = await cur.fetchone()
        await conn.commit()

    return {"adjustment": serialize_row(row)}


@router.delete("/api/taxes/adjustments/{adj_id}")
async def delete_tax_adjustment(
    adj_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM fin.tax_adjustments WHERE id = %s RETURNING id", (adj_id,))
            row = await cur.fetchone()
            if not row:
                raise HTTPException(status_code=404, detail="Tax adjustment not found")
        await conn.commit()
    return {"ok": True, "id": int(row["id"])}


@router.post("/api/taxes/ai-audit")
async def trigger_tax_ai_audit(
    year: int | None = Query(default=None, ge=2020, le=2035),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    target_year = year or date.today().year
    try:
        from budget.services.ai_worker import run_tax_strategy_audit
    except (ImportError, AttributeError) as exc:
        raise HTTPException(
            status_code=503,
            detail="AI tax strategy audit worker is not available.",
        ) from exc

    async with db.connection() as conn:
        sig = inspect.signature(run_tax_strategy_audit)
        params = list(sig.parameters.keys())
        kwargs: dict[str, Any] = {}
        if "conn" in params:
            kwargs["conn"] = conn
        elif "db" in params:
            kwargs["db"] = db
        if "settings" in params:
            kwargs["settings"] = settings
        if "tax_year" in params:
            kwargs["tax_year"] = target_year
        elif "year" in params:
            kwargs["year"] = target_year

        if kwargs:
            audit_result = await run_tax_strategy_audit(**kwargs)
        else:
            audit_result = await run_tax_strategy_audit(conn, settings, target_year)
        await conn.commit()

        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT * FROM fin.tax_adjustments
                WHERE tax_year = %s
                ORDER BY is_applied DESC, (estimated_federal_savings + estimated_state_savings) DESC, id DESC
                """,
                (target_year,),
            )
            adjustments = serialize_rows(await cur.fetchall())

    return {
        "year": target_year,
        "audit": serialize_value(audit_result),
        "adjustments": adjustments,
    }


@router.get("/api/taxes/export")
async def export_tax_estimate_csv(
    year: int | None = Query(default=None, ge=2020, le=2035),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> Response:
    target_year = year or date.today().year
    async with db.connection() as conn:
        bundle = await _build_tax_estimate_bundle(conn, target_year)

    est = bundle["estimate"]
    fed = est["federal"]
    ib = fed["itemized_breakdown"]
    ab = fed["adjustments_breakdown"]
    w4 = est["w4_tuner"]
    strat = est["strategy_impact"]
    combined = est["combined"]

    buf = io.StringIO()
    writer = csv.writer(buf)
    writer.writerow(["Section", "Line", "Description", "Amount", "Notes"])

    writer.writerow(["Profile", "Year", "Tax Year", target_year, f"Rules Year: {est['rules_year']}"])
    writer.writerow(["Profile", "Filing Status", "Filing Status", est["filing_status"].upper(), ""])
    writer.writerow(
        [
            "Profile",
            "Dependents",
            "Total Dependents",
            est["total_dependents"],
            f"Under 17: {est['qualifying_children_under_17']}, Under 13: {est['qualifying_children_under_13']}, Other: {est['other_dependents']}",
        ]
    )

    # Federal Form 1040 lines
    fed_rows = [
        ("1a", "Wages, salaries, tips (W-2 Box 1)", fed["line_1a_wages"], ""),
        ("2b", "Taxable interest", fed["line_2b_taxable_interest"], ""),
        ("3a", "Qualified dividends", fed["line_3a_qualified_dividends"], "Subset of Line 3b"),
        ("3b", "Ordinary dividends", fed["line_3b_ordinary_dividends"], ""),
        ("7", "Capital gain or (loss)", fed["line_7_cap_gains"], ""),
        ("8", "Other income", fed["line_8_other_income"], ""),
        ("9", "Total income", fed["line_9_total_income"], ""),
        (
            "10",
            "Adjustments to income (Schedule 1)",
            fed["line_10_adjustments"],
            f"HSA: {ab['hsa_deduction']:.2f}, Student Loan Int: {ab['student_loan_interest']:.2f}, Other: {ab['other_above_the_line']:.2f}",
        ),
        ("11", "Adjusted Gross Income (AGI)", fed["line_11_agi"], ""),
        ("12-Std", "Standard deduction", fed["standard_deduction"], ""),
        (
            "12-Item",
            "Itemized deduction (Schedule A)",
            fed["itemized_deduction"],
            f"Mortgage: {ib['mortgage_interest']:.2f}, SALT: {ib['salt_capped']:.2f} (raw {ib['salt_raw']:.2f}, cap {ib['salt_cap']:.2f}), Charitable: {ib['charitable']:.2f}, Medical: {ib['medical_deductible']:.2f}",
        ),
        ("12", f"Deduction claimed ({fed['deduction_winner'].title()})", fed["line_12_deduction"], ""),
        ("15", "Taxable income", fed["line_15_taxable_income"], ""),
        (
            "16",
            "Regular + LTCG tax",
            fed["line_16_tax"],
            f"Ordinary: {fed['ordinary_tax']:.2f}, LTCG: {fed['ltcg_tax']:.2f}, Marginal: {fed['marginal_rate'] * 100:.1f}%",
        ),
        ("19", "Child Tax Credit & Other Dependent Credit", fed["child_tax_credit"], ""),
        ("20-2441", "Child & Dependent Care Credit (Form 2441)", fed["dependent_care_credit_2441"], ""),
        ("20-Other", "Other federal credits", fed["other_credits"], ""),
        (
            "24",
            "Total federal tax",
            fed["line_24_total_tax"],
            f"Effective rate: {fed['effective_rate'] * 100:.2f}%",
        ),
        ("25", "Federal income tax withheld", fed["line_25_withheld"], ""),
        (
            "34/37",
            "Federal refund (+) or amount owed (-)",
            fed["federal_refund_or_owed"],
            "Refund" if fed["federal_refund_or_owed"] >= 0 else "Amount Owed",
        ),
    ]
    for line_no, desc, amt, note in fed_rows:
        writer.writerow(["Federal Form 1040", line_no, desc, f"{amt:.2f}", note])

    # W-4 Withholding Tuner
    writer.writerow(["W-4 Tuner", "Status", w4["status"], f"{w4['federal_gap']:.2f}", w4["guidance"]])
    writer.writerow(
        [
            "W-4 Tuner",
            "Step 4(c)",
            "Recommended Extra Withholding / Paycheck",
            f"{w4['recommended_step4c_extra_per_paycheck']:.2f}",
            f"Remaining pay periods: {w4['remaining_pay_periods']}",
        ]
    )
    writer.writerow(
        [
            "W-4 Tuner",
            "Step 3",
            "Recommended Annual Credit Adjustment",
            f"{w4['recommended_step3_credit_adjustment']:.2f}",
            "",
        ]
    )

    # State Worksheets
    for st in est["states"]:
        section = f"State {st['state']} ({st['form_name']})"
        writer.writerow([section, "Residency", f"{st['start_date']} to {st['end_date']}", f"{st['income_share'] * 100:.1f}%", "Part-Year" if st["is_part_year"] else "Full-Year"])
        writer.writerow([section, "AGI", "Allocated State AGI", f"{st['allocated_agi']:.2f}", f"Gross Federal AGI: {st['gross_agi']:.2f}"])
        writer.writerow([section, "Deductions", "State Deductions (Std/Itemized + 529 + Other)", f"{st['total_state_deductions']:.2f}", f"529 Deduction: {st['state_529_deduction']:.2f} (Contrib: {st['state_529_contribution']:.2f})"])
        writer.writerow([section, "Taxable", "State Taxable Income", f"{st['taxable_income']:.2f}", f"Flat Rate: {st['flat_rate'] * 100:.2f}%"])
        writer.writerow([section, "Gross Tax", "State Gross Tax", f"{st['gross_tax']:.2f}", ""])
        cr_notes = ", ".join(f"{k}: {v:.2f}" for k, v in (st.get("credits_breakdown") or {}).items())
        writer.writerow([section, "Credits", "State Tax Credits", f"{st['total_credits']:.2f}", cr_notes])
        writer.writerow([section, "Net Tax", "State Net Tax", f"{st['net_tax']:.2f}", f"Effective rate: {st['effective_rate'] * 100:.2f}%"])
        writer.writerow([section, "Withheld", "State Tax Withheld", f"{st['state_withheld']:.2f}", ""])
        writer.writerow([section, "Refund/Owed", "State Refund (+) or Owed (-)", f"{st['state_refund_or_owed']:.2f}", "Refund" if st["state_refund_or_owed"] >= 0 else "Amount Owed"])

    # Combined & Strategy Impact
    writer.writerow(["Combined", "Total Tax", "Combined Federal + State Tax", f"{combined['total_tax']:.2f}", f"Effective rate: {combined['combined_effective_rate'] * 100:.2f}%"])
    writer.writerow(["Combined", "Withheld", "Combined Federal + State Withheld", f"{combined['total_withheld']:.2f}", ""])
    writer.writerow(["Combined", "Net Result", "Combined Refund (+) or Owed (-)", f"{combined['combined_refund_or_owed']:.2f}", ""])
    writer.writerow(
        [
            "Strategy Impact",
            "Savings",
            f"Total Tax Savings ({strat['applied_count']} applied)",
            f"{strat['total_savings']:.2f}",
            f"Federal: {strat['federal_savings']:.2f}, State: {strat['state_savings']:.2f}",
        ]
    )

    # Adjustments
    for adj in bundle["adjustments"]:
        writer.writerow(
            [
                "Tax Adjustment",
                adj["adjustment_type"],
                adj["title"],
                f"{float(adj['amount']):.2f}",
                f"Applied: {adj['is_applied']}, State: {adj['state_code'] or 'FED'}, Est Savings: Fed {float(adj['estimated_federal_savings']):.2f} / State {float(adj['estimated_state_savings']):.2f}",
            ]
        )

    # Supporting Tax Documents
    for doc in bundle["documents"]:
        fields_summary = ", ".join(f"{k}={v}" for k, v in (doc.get("extracted_fields") or {}).items())
        writer.writerow(
            [
                "Tax Document",
                doc["form_type"],
                f"{doc['issuer_name']} ({doc['recipient_name'] or 'Household'})".strip(),
                doc["state_code"] or "FED",
                fields_summary,
            ]
        )

    return Response(
        content=buf.getvalue(),
        media_type="text/csv; charset=utf-8",
        headers={"Content-Disposition": f'attachment; filename="tax-estimate-{target_year}.csv"'},
    )
