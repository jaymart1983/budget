"""V2 Core Budget API: This Month working sheets, Main Budget link health & price drift, and Alternate Budgets."""

from __future__ import annotations

import json
from calendar import monthrange
from datetime import date
from decimal import Decimal
from typing import Any

from fastapi import APIRouter, Depends, HTTPException, Query
from pydantic import BaseModel, Field

from budget.api import next_month_start, parse_month, serialize_row, serialize_rows
from budget.auth.deps import get_db, get_settings, require_user
from budget.auth.sessions import UserContext
from budget.config import Settings
from budget.db import DatabasePools
from budget.services.calculators import q2, to_decimal
from budget.services.crypto import decrypt_secret

router = APIRouter(prefix="/api/budget", tags=["budget_v2"])

ZERO = Decimal("0")
TWELVE = Decimal("12")

VALID_BUDGET_STATUSES = frozenset({"draft", "active", "closed"})
VALID_ITEM_KINDS = frozenset({"bill", "variable_bucket", "sinking_fund"})
VALID_CUT_FLEXIBILITIES = frozenset({"essential", "sticky", "easy_to_cut"})
VALID_CADENCES = frozenset({"monthly", "annual", "quarterly", "semi_annual", "weekly"})
VALID_ALT_SOURCES = frozenset({"main", "month", "alternate"})


# ---------------------------------------------------------------------------
# Pydantic request schemas
# ---------------------------------------------------------------------------


class MonthlyBudgetCreateRequest(BaseModel):
    month: str = Field(min_length=7, max_length=10)


class MonthlyBudgetPatch(BaseModel):
    checking_balance_override: Decimal | None = None
    expected_first_paychecks: Decimal | None = None
    notes: str | None = None
    status: str | None = None


class MonthlyBudgetLineCreate(BaseModel):
    month: str | None = None
    monthly_budget_id: int | None = None
    name: str = Field(min_length=1, max_length=140)
    item_kind: str = "bill"
    cut_flexibility: str = "essential"
    expected_amount: Decimal = Decimal("0")
    actual_amount: Decimal | None = None
    is_paid: bool = False
    paid_date: date | None = None
    due_day: int | None = Field(default=None, ge=1, le=31)
    account_id: int | None = None
    account_label: str = ""
    category_id: int | None = None
    sort_order: int = 100
    notes: str = ""


class MonthlyBudgetLinePatch(BaseModel):
    name: str | None = None
    item_kind: str | None = None
    cut_flexibility: str | None = None
    expected_amount: Decimal | None = None
    actual_amount: Decimal | None = None
    is_paid: bool | None = None
    paid_date: date | None = None
    due_day: int | None = Field(default=None, ge=1, le=31)
    account_id: int | None = None
    account_label: str | None = None
    category_id: int | None = None
    matched_transaction_id: int | None = None
    sort_order: int | None = None
    notes: str | None = None


class LinkTransactionRequest(BaseModel):
    transaction_id: int | None = None
    transaction_ids: list[int] = Field(default_factory=list)
    update_match_pattern: bool = True
    match_pattern: str | None = None
    group_all_matches: bool | None = None
    month: str | None = None
    replace_existing: bool = False


class LineLinkTransactionsRequest(BaseModel):
    transaction_ids: list[int] = Field(default_factory=list)
    replace_existing: bool = False
    update_bill_pattern: bool = False
    match_pattern: str | None = None
    group_all_matches: bool | None = None


class AlternateBudgetCreate(BaseModel):
    name: str = Field(min_length=1, max_length=140)
    description: str = ""
    source: str = Field(default="main")
    source_month: str | None = None
    source_alternate_id: int | None = None


class AlternateBudgetPatch(BaseModel):
    name: str | None = Field(default=None, min_length=1, max_length=140)
    description: str | None = None
    monthly_net_income: Decimal | None = None
    annual_bonuses: Decimal | None = None
    sort_order: int | None = None


class AlternateBudgetItemCreate(BaseModel):
    source_recurring_bill_id: int | None = None
    name: str = Field(min_length=1, max_length=140)
    item_kind: str = "bill"
    cadence: str = "monthly"
    cut_flexibility: str = "essential"
    expected_amount: Decimal = Decimal("0")
    account_label: str = ""
    category_id: int | None = None
    due_day: int | None = Field(default=None, ge=1, le=31)
    is_enabled: bool = True
    sort_order: int = 100
    notes: str = ""


class AlternateBudgetItemPatch(BaseModel):
    name: str | None = Field(default=None, min_length=1, max_length=140)
    item_kind: str | None = None
    cadence: str | None = None
    cut_flexibility: str | None = None
    expected_amount: Decimal | None = None
    account_label: str | None = None
    category_id: int | None = None
    due_day: int | None = Field(default=None, ge=1, le=31)
    is_enabled: bool | None = None
    sort_order: int | None = None
    notes: str | None = None


# ---------------------------------------------------------------------------
# Internal calculation & DB helpers
# ---------------------------------------------------------------------------


def _monthly_income_from_source(row: dict[str, Any]) -> Decimal:
    net = to_decimal(row.get("net_per_paycheck"))
    cadence = str(row.get("pay_cadence") or "semi_monthly")
    if cadence == "semi_monthly":
        return net * Decimal("2")
    if cadence == "biweekly":
        return (net * Decimal("26")) / TWELVE
    if cadence == "weekly":
        return (net * Decimal("52")) / TWELVE
    if cadence == "monthly":
        return net
    return ZERO


def _prorated_monthly_amount(expected_amount: Any, cadence: str) -> Decimal:
    amt = to_decimal(expected_amount)
    if cadence == "monthly":
        return q2(amt)
    if cadence == "quarterly":
        return q2((amt * Decimal("4")) / TWELVE)
    if cadence == "semi_annual":
        return q2((amt * Decimal("2")) / TWELVE)
    if cadence == "weekly":
        return q2((amt * Decimal("52")) / TWELVE)
    return q2(amt / TWELVE)


async def _load_household_preferences(cur: Any, settings: Settings) -> dict[str, Any]:
    await cur.execute(
        "SELECT value_encrypted, is_secret FROM ops.kv_settings WHERE key = 'household_preferences' LIMIT 1"
    )
    row = await cur.fetchone()
    if not row:
        return {}
    raw = decrypt_secret(
        str(row["value_encrypted"] or ""),
        settings.effective_secret_key,
        is_secret=bool(row["is_secret"]),
    )
    if not raw:
        raw = str(row["value_encrypted"] or "")
    try:
        parsed = json.loads(raw)
        return parsed if isinstance(parsed, dict) else {}
    except (ValueError, TypeError):
        return {}


async def _resolve_checking_balance(
    cur: Any,
    settings: Settings,
    override_value: Any,
) -> tuple[Decimal, str, list[dict[str, Any]]]:
    prefs = await _load_household_preferences(cur, settings)
    raw_ids = prefs.get("primary_checking_account_ids")
    pref_ids: list[int] = []
    if isinstance(raw_ids, list):
        for item in raw_ids:
            try:
                pref_ids.append(int(item))
            except (TypeError, ValueError):
                continue

    acct_rows: list[dict[str, Any]] = []
    source = "checking_accounts"
    if pref_ids:
        await cur.execute(
            """
            SELECT id, code, name, account_type, current_balance
            FROM fin.accounts
            WHERE is_active = TRUE AND id = ANY(%s)
            ORDER BY name ASC
            """,
            (pref_ids,),
        )
        acct_rows = await cur.fetchall()
        if acct_rows:
            source = "primary_checking_preference"

    if not acct_rows:
        await cur.execute(
            """
            SELECT id, code, name, account_type, current_balance
            FROM fin.accounts
            WHERE is_active = TRUE AND account_type = 'checking'
            ORDER BY name ASC
            """
        )
        acct_rows = await cur.fetchall()
        source = "checking_accounts"

    live_sum = q2(sum((to_decimal(a["current_balance"]) for a in acct_rows), ZERO))
    if override_value is not None:
        return q2(to_decimal(override_value)), "override", serialize_rows(acct_rows)
    return live_sum, source, serialize_rows(acct_rows)


async def _resolve_income_baseline(cur: Any) -> tuple[Decimal, Decimal, Decimal]:
    """Return (monthly_net_income, annual_bonuses, default_first_paychecks)."""
    await cur.execute("SELECT * FROM fin.income_sources WHERE is_active = TRUE")
    incomes = await cur.fetchall()

    monthly_net = q2(sum((_monthly_income_from_source(i) for i in incomes), ZERO))
    annual_bonuses = q2(sum((to_decimal(i["annual_bonus"]) for i in incomes), ZERO))

    first_of_month = q2(
        sum(
            (to_decimal(i["net_per_paycheck"]) for i in incomes if bool(i.get("is_first_of_month"))),
            ZERO,
        )
    )

    if monthly_net == ZERO:
        await cur.execute(
            """
            SELECT monthly_net_income, annual_bonuses
            FROM fin.budget_scenarios
            WHERE is_baseline = TRUE
            ORDER BY updated_at DESC
            LIMIT 1
            """
        )
        sc = await cur.fetchone()
        if sc:
            monthly_net = q2(to_decimal(sc["monthly_net_income"]))
            annual_bonuses = q2(to_decimal(sc["annual_bonuses"]))

    expected_first = first_of_month if first_of_month > ZERO else q2(monthly_net * Decimal("0.5"))
    return monthly_net, annual_bonuses, expected_first


async def _compute_main_budget_outgoing(cur: Any) -> Decimal:
    await cur.execute(
        """
        SELECT cadence, expected_amount
        FROM fin.recurring_bills
        WHERE is_active = TRUE
        """
    )
    rows = await cur.fetchall()
    return q2(sum((_prorated_monthly_amount(r["expected_amount"], str(r["cadence"])) for r in rows), ZERO))


async def _resolve_next_month_budget_total(cur: Any, month_start: date) -> tuple[Decimal, str]:
    next_m = next_month_start(month_start)
    await cur.execute(
        "SELECT id FROM fin.monthly_budgets WHERE budget_month = %s LIMIT 1",
        (next_m,),
    )
    next_mb = await cur.fetchone()
    if next_mb:
        await cur.execute(
            """
            SELECT COALESCE(SUM(expected_amount), 0) AS total
            FROM fin.monthly_budget_lines
            WHERE monthly_budget_id = %s
            """,
            (int(next_mb["id"]),),
        )
        tot = await cur.fetchone()
        return q2(to_decimal(tot["total"] if tot else ZERO)), "next_month_sheet"
    return await _compute_main_budget_outgoing(cur), "main_budget"


async def _clone_main_budget_to_month(cur: Any, month_start: date) -> tuple[dict[str, Any], bool, int]:
    """Idempotently create fin.monthly_budgets + fin.monthly_budget_lines for month_start."""
    await cur.execute(
        "SELECT * FROM fin.monthly_budgets WHERE budget_month = %s LIMIT 1",
        (month_start,),
    )
    existing = await cur.fetchone()
    if existing:
        await cur.execute(
            "SELECT COUNT(*) AS cnt FROM fin.monthly_budget_lines WHERE monthly_budget_id = %s",
            (int(existing["id"]),),
        )
        cnt_row = await cur.fetchone()
        return existing, False, int(cnt_row["cnt"] if cnt_row else 0)

    await cur.execute(
        """
        INSERT INTO fin.monthly_budgets (budget_month, status)
        VALUES (%s, 'active')
        ON CONFLICT (budget_month) DO UPDATE SET updated_at = fin.monthly_budgets.updated_at
        RETURNING *
        """,
        (month_start,),
    )
    mb = await cur.fetchone()
    mb_id = int(mb["id"])

    # Guard against concurrent creation: only insert lines if sheet currently has none
    await cur.execute(
        "SELECT COUNT(*) AS cnt FROM fin.monthly_budget_lines WHERE monthly_budget_id = %s",
        (mb_id,),
    )
    existing_cnt = int((await cur.fetchone())["cnt"])
    if existing_cnt > 0:
        return mb, False, existing_cnt

    await cur.execute(
        """
        SELECT
            rb.*,
            occ.expected_amount AS occ_expected,
            occ.actual_amount AS occ_actual,
            COALESCE(occ.is_paid, FALSE) AS occ_is_paid,
            occ.paid_date AS occ_paid_date,
            occ.matched_transaction_id AS occ_matched_tx_id,
            COALESCE(occ.notes, '') AS occ_notes
        FROM fin.recurring_bills rb
        LEFT JOIN fin.recurring_bill_occurrences occ
            ON occ.recurring_bill_id = rb.id AND occ.budget_month = %s
        WHERE rb.is_active = TRUE
        ORDER BY rb.sort_order ASC, rb.due_day ASC NULLS LAST, rb.name ASC
        """,
        (month_start,),
    )
    bills = await cur.fetchall()

    inserted = 0
    for rb in bills:
        cadence = str(rb["cadence"])
        raw_kind = str(rb.get("item_kind") or "bill")
        if cadence == "monthly":
            line_kind = raw_kind if raw_kind in VALID_ITEM_KINDS else "bill"
            expected = (
                to_decimal(rb["occ_expected"])
                if rb["occ_expected"] is not None
                else to_decimal(rb["expected_amount"])
            )
            actual = rb["occ_actual"]
            is_paid = bool(rb["occ_is_paid"])
            paid_date = rb["occ_paid_date"]
            matched_tx_id = rb["occ_matched_tx_id"]
            notes = str(rb["occ_notes"] or rb["notes"] or "")
        else:
            line_kind = "sinking_fund"
            expected = _prorated_monthly_amount(rb["expected_amount"], cadence)
            actual = None
            is_paid = False
            paid_date = None
            matched_tx_id = None
            base_note = str(rb["notes"] or "").strip()
            prorate_note = f"Prorated {cadence} (${q2(to_decimal(rb['expected_amount'])):.2f})"
            notes = f"{base_note} — {prorate_note}" if base_note else prorate_note

        price_changed = str(rb.get("price_review_status") or "ok") == "needs_review"
        prev_amt = rb.get("previous_expected_amount") if price_changed else None

        await cur.execute(
            """
            INSERT INTO fin.monthly_budget_lines (
                monthly_budget_id, recurring_bill_id, name, item_kind, cut_flexibility,
                expected_amount, actual_amount, is_paid, paid_date, due_day,
                account_id, account_label, category_id, matched_transaction_id,
                price_changed, previous_amount, sort_order, notes
            )
            VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
            RETURNING id
            """,
            (
                mb_id,
                int(rb["id"]),
                str(rb["name"]),
                line_kind,
                str(rb.get("cut_flexibility") or "essential"),
                q2(expected),
                actual,
                is_paid,
                paid_date,
                rb["due_day"],
                rb["account_id"],
                str(rb["account_label"] or ""),
                rb["category_id"],
                matched_tx_id,
                price_changed,
                prev_amt,
                int(rb["sort_order"] or 100),
                notes,
            ),
        )
        line_row = await cur.fetchone()
        if line_row and matched_tx_id is not None:
            await cur.execute(
                """
                INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
                VALUES (%s, %s)
                ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
                """,
                (int(line_row["id"]), int(matched_tx_id)),
            )
        inserted += 1

    return mb, True, inserted


async def _fetch_line_linked_transactions(cur: Any, line_id: int) -> list[dict[str, Any]]:
    await cur.execute(
        """
        SELECT
            t.id, t.posted_date, t.merchant_name, t.description, t.amount,
            a.code AS account_code, a.name AS account_name
        FROM fin.monthly_line_transactions mlt
        JOIN fin.transactions t ON t.id = mlt.transaction_id
        JOIN fin.accounts a ON a.id = t.account_id
        WHERE mlt.monthly_budget_line_id = %s
        ORDER BY t.posted_date DESC, t.id DESC
        """,
        (line_id,),
    )
    return await cur.fetchall()


async def _recalculate_line_from_links(
    cur: Any,
    line_id: int,
    budget_month: date,
) -> tuple[dict[str, Any], list[dict[str, Any]], Decimal | None, date | None, int | None, bool]:
    linked_txs = await _fetch_line_linked_transactions(cur, line_id)
    if linked_txs:
        actual: Decimal | None = q2(sum((abs(to_decimal(t["amount"])) for t in linked_txs), ZERO))
        paid_date: date | None = max(t["posted_date"] for t in linked_txs)
        latest_tx_id: int | None = int(linked_txs[0]["id"])
        is_paid = True
    else:
        actual = None
        paid_date = None
        latest_tx_id = None
        is_paid = False

    await cur.execute(
        """
        UPDATE fin.monthly_budget_lines
        SET is_paid = %s,
            actual_amount = %s,
            paid_date = %s,
            matched_transaction_id = %s,
            updated_at = NOW()
        WHERE id = %s
        RETURNING *
        """,
        (is_paid, actual, paid_date, latest_tx_id, line_id),
    )
    updated_line = await cur.fetchone()

    if updated_line and updated_line["recurring_bill_id"] is not None:
        await cur.execute(
            """
            INSERT INTO fin.recurring_bill_occurrences (
                recurring_bill_id, budget_month, expected_amount,
                actual_amount, is_paid, paid_date, matched_transaction_id, notes
            )
            VALUES (%s, %s, %s, %s, %s, %s, %s, %s)
            ON CONFLICT (recurring_bill_id, budget_month) DO UPDATE SET
                actual_amount = EXCLUDED.actual_amount,
                is_paid = EXCLUDED.is_paid,
                paid_date = EXCLUDED.paid_date,
                matched_transaction_id = EXCLUDED.matched_transaction_id,
                updated_at = NOW()
            """,
            (
                int(updated_line["recurring_bill_id"]),
                budget_month,
                updated_line["expected_amount"],
                actual,
                is_paid,
                paid_date,
                latest_tx_id,
                str(updated_line["notes"] or ""),
            ),
        )

    return updated_line, linked_txs, actual, paid_date, latest_tx_id, is_paid


async def _fetch_available_months(cur: Any) -> list[str]:
    await cur.execute(
        """
        SELECT to_char(budget_month, 'YYYY-MM') AS month
        FROM fin.monthly_budgets
        ORDER BY budget_month DESC
        """
    )
    return [str(r["month"]) for r in await cur.fetchall()]


async def _fetch_latest_ai_review(cur: Any) -> dict[str, Any] | None:
    await cur.execute(
        """
        SELECT id, kind, severity, title, body, estimated_monthly_savings,
               source, is_read, metadata, created_at
        FROM ops.ai_insights
        WHERE is_dismissed = FALSE
          AND kind IN ('budget_review', 'monthly_digest')
        ORDER BY created_at DESC
        LIMIT 1
        """
    )
    return serialize_row(await cur.fetchone())


def _resolve_bucket_category_ids(
    bucket_name: str,
    category_id: int | None,
    cat_by_lower_name: dict[str, int],
) -> set[int]:
    low = (bucket_name or "").lower()
    food_id = cat_by_lower_name.get("food & groceries")
    dining_id = cat_by_lower_name.get("dining & going out")
    gas_id = cat_by_lower_name.get("vehicle fuel & gas")

    matched: set[int] = set()
    if category_id is not None:
        matched.add(int(category_id))
        if "food" in low and ("going out" in low or "dining" in low):
            if food_id is not None:
                matched.add(food_id)
            if dining_id is not None:
                matched.add(dining_id)
        return matched

    if "food" in low or "going out" in low or "dining" in low:
        if food_id is not None:
            matched.add(food_id)
        if dining_id is not None:
            matched.add(dining_id)
    elif ("gas" in low or "fuel" in low) and gas_id is not None:
        matched.add(gas_id)
    return matched


async def _compute_alternate_comparison(
    cur: Any,
    alt_row: dict[str, Any],
    alt_items: list[dict[str, Any]],
) -> dict[str, Any]:
    main_outgoing = await _compute_main_budget_outgoing(cur)
    main_income, main_bonuses, _ = await _resolve_income_baseline(cur)
    main_surplus = q2(main_income - main_outgoing)

    alt_outgoing = q2(
        sum(
            (
                _prorated_monthly_amount(i["expected_amount"], str(i["cadence"]))
                for i in alt_items
                if bool(i.get("is_enabled", True))
            ),
            ZERO,
        )
    )
    alt_income = q2(to_decimal(alt_row.get("monthly_net_income")))
    alt_bonuses = q2(to_decimal(alt_row.get("annual_bonuses")))
    alt_surplus = q2(alt_income - alt_outgoing)

    outgoing_delta = q2(alt_outgoing - main_outgoing)
    income_delta = q2(alt_income - main_income)
    surplus_delta = q2(alt_surplus - main_surplus)
    annual_surplus_delta = q2(surplus_delta * TWELVE + (alt_bonuses - main_bonuses))

    return {
        "main_monthly_outgoing": float(main_outgoing),
        "alt_monthly_outgoing": float(alt_outgoing),
        "outgoing_delta": float(outgoing_delta),
        "main_monthly_income": float(main_income),
        "alt_monthly_income": float(alt_income),
        "income_delta": float(income_delta),
        "main_monthly_surplus": float(main_surplus),
        "alt_monthly_surplus": float(alt_surplus),
        "surplus_delta": float(surplus_delta),
        "annual_surplus_delta": float(annual_surplus_delta),
    }


# ---------------------------------------------------------------------------
# 1. Monthly Working Sheet ("This Month")
# ---------------------------------------------------------------------------


@router.get("/month")
async def get_budget_month(
    month: str | None = Query(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    month_start = parse_month(month)
    month_end = next_month_start(month_start)
    month_str = month_start.strftime("%Y-%m")
    today = date.today()
    current_month = today.replace(day=1)
    days_in_month = monthrange(month_start.year, month_start.month)[1]

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "SELECT * FROM fin.monthly_budgets WHERE budget_month = %s LIMIT 1",
                (month_start,),
            )
            mb = await cur.fetchone()

            if mb is None and month_start <= current_month:
                mb, _, _ = await _clone_main_budget_to_month(cur, month_start)
                await conn.commit()

            available_months = await _fetch_available_months(cur)
            latest_ai_review = await _fetch_latest_ai_review(cur)

            if mb is None:
                # Future month not yet created: return preview from Main Budget
                checking_balance, checking_source, checking_accounts = await _resolve_checking_balance(
                    cur, settings, None
                )
                _, _, expected_first = await _resolve_income_baseline(cur)
                next_month_total, next_month_source = await _resolve_next_month_budget_total(cur, month_start)

                await cur.execute(
                    """
                    SELECT rb.*,
                           COALESCE(a.name, NULLIF(rb.account_label, ''), 'Unassigned') AS account_name,
                           COALESCE(a.code, rb.account_label, '') AS account_code,
                           c.name AS category_name
                    FROM fin.recurring_bills rb
                    LEFT JOIN fin.accounts a ON a.id = rb.account_id
                    LEFT JOIN fin.categories c ON c.id = rb.category_id
                    WHERE rb.is_active = TRUE
                    ORDER BY rb.sort_order ASC, rb.due_day ASC NULLS LAST, rb.name ASC
                    """
                )
                preview_rows = await cur.fetchall()
                preview_bills: list[dict[str, Any]] = []
                preview_buckets: list[dict[str, Any]] = []
                preview_sinking: list[dict[str, Any]] = []
                for rb in preview_rows:
                    item = serialize_row(rb) or {}
                    cadence = str(rb["cadence"])
                    kind = str(rb.get("item_kind") or "bill")
                    if cadence != "monthly" or kind == "sinking_fund":
                        item["monthly_prorated"] = float(
                            _prorated_monthly_amount(rb["expected_amount"], cadence)
                        )
                        preview_sinking.append(item)
                    elif kind == "variable_bucket":
                        preview_buckets.append(item)
                    else:
                        preview_bills.append(item)

                unpaid_preview = q2(
                    sum((to_decimal(b["expected_amount"]) for b in preview_bills), ZERO)
                )
                buckets_preview = q2(
                    sum((to_decimal(b["expected_amount"]) for b in preview_buckets), ZERO)
                )
                sinking_preview = q2(
                    sum((to_decimal(s["monthly_prorated"]) for s in preview_sinking), ZERO)
                )
                remaining_preview = q2(unpaid_preview + buckets_preview)
                projected_surplus_preview = q2(
                    checking_balance - remaining_preview + expected_first - next_month_total
                )

                return {
                    "exists": False,
                    "month": month_str,
                    "available_months": available_months,
                    "monthly_budget": None,
                    "checking_balance": float(checking_balance),
                    "checking_balance_source": checking_source,
                    "checking_accounts": checking_accounts,
                    "expected_first_paychecks": float(expected_first),
                    "expected_first_paychecks_source": "income_sources",
                    "next_month_budget_total": float(next_month_total),
                    "next_month_source": next_month_source,
                    "remaining_this_month": float(remaining_preview),
                    "projected_surplus": float(projected_surplus_preview),
                    "preview": {
                        "recurring_bills": preview_bills,
                        "variable_buckets": preview_buckets,
                        "sinking_funds": preview_sinking,
                        "total_expected": float(q2(unpaid_preview + buckets_preview + sinking_preview)),
                    },
                    "recurring_bills": [],
                    "variable_buckets": [],
                    "sinking_funds": [],
                    "discretionary_spending": {"total": 0.0, "count": 0, "transactions": []},
                    "latest_ai_review": latest_ai_review,
                }

            mb_id = int(mb["id"])

            # Load lines for this month
            await cur.execute(
                """
                SELECT
                    l.*,
                    COALESCE(a.name, NULLIF(l.account_label, ''), 'Unassigned') AS account_name,
                    COALESCE(a.code, l.account_label, '') AS account_code,
                    c.name AS category_name,
                    c.color AS category_color,
                    rb.is_autopay,
                    rb.is_variable,
                    rb.match_pattern,
                    COALESCE(rb.group_all_matches, FALSE) AS group_all_matches
                FROM fin.monthly_budget_lines l
                LEFT JOIN fin.accounts a ON a.id = l.account_id
                LEFT JOIN fin.categories c ON c.id = l.category_id
                LEFT JOIN fin.recurring_bills rb ON rb.id = l.recurring_bill_id
                WHERE l.monthly_budget_id = %s
                ORDER BY l.sort_order ASC, l.due_day ASC NULLS LAST, l.name ASC
                """,
                (mb_id,),
            )
            lines = await cur.fetchall()

            # Load categories for bucket matching
            await cur.execute("SELECT id, name FROM fin.categories WHERE is_active = TRUE")
            cat_by_lower_name = {str(r["name"]).lower(): int(r["id"]) for r in await cur.fetchall()}

            # Load all non-transfer, non-reimbursement cashflow outgoing transactions for this month
            await cur.execute(
                """
                SELECT
                    t.id, t.account_id, t.posted_date, t.amount, t.merchant_name,
                    t.description, t.category_id, t.is_pending, t.notes,
                    a.name AS account_name, a.code AS account_code, a.account_type,
                    COALESCE(c.name, 'Uncategorized') AS category_name,
                    COALESCE(c.color, '#94a3b8') AS category_color
                FROM fin.transactions t
                JOIN fin.accounts a ON a.id = t.account_id
                LEFT JOIN fin.categories c ON c.id = t.category_id
                WHERE a.is_active = TRUE
                  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
                  AND t.posted_date >= %s
                  AND t.posted_date < %s
                  AND t.amount < 0
                  AND t.is_transfer = FALSE
                  AND t.is_reimbursement = FALSE
                  AND COALESCE(c.kind, '') <> 'reimbursement'
                ORDER BY t.posted_date DESC, t.id DESC
                """,
                (month_start, month_end),
            )
            month_expenses = await cur.fetchall()

            # Load multi-transaction links for this month's lines
            await cur.execute(
                """
                SELECT
                    mlt.monthly_budget_line_id,
                    t.id, t.posted_date, t.merchant_name, t.description, t.amount,
                    a.code AS account_code, a.name AS account_name
                FROM fin.monthly_line_transactions mlt
                JOIN fin.monthly_budget_lines l ON l.id = mlt.monthly_budget_line_id
                JOIN fin.transactions t ON t.id = mlt.transaction_id
                JOIN fin.accounts a ON a.id = t.account_id
                WHERE l.monthly_budget_id = %s
                ORDER BY t.posted_date DESC, t.id DESC
                """,
                (mb_id,),
            )
            mlt_rows = await cur.fetchall()

            linked_by_line: dict[int, list[dict[str, Any]]] = {}
            linked_tx_ids_by_line: dict[int, set[int]] = {}
            matched_tx_ids: set[int] = set()
            for r in mlt_rows:
                lid = int(r["monthly_budget_line_id"])
                tid = int(r["id"])
                tx_obj = serialize_row(
                    {
                        "id": tid,
                        "posted_date": r["posted_date"],
                        "merchant_name": r["merchant_name"],
                        "description": r["description"],
                        "amount": r["amount"],
                        "account_code": r["account_code"],
                        "account_name": r["account_name"],
                    }
                )
                if tx_obj is not None:
                    linked_by_line.setdefault(lid, []).append(tx_obj)
                    linked_tx_ids_by_line.setdefault(lid, set()).add(tid)
                    matched_tx_ids.add(tid)

            # Fallback for legacy single matched_transaction_id not yet in fin.monthly_line_transactions
            fallback_pairs: list[tuple[int, int]] = []
            for line in lines:
                lid = int(line["id"])
                mtx = line["matched_transaction_id"]
                if mtx is not None:
                    mtx_int = int(mtx)
                    matched_tx_ids.add(mtx_int)
                    if mtx_int not in linked_tx_ids_by_line.get(lid, set()):
                        fallback_pairs.append((lid, mtx_int))

            if fallback_pairs:
                fallback_ids = sorted({tid for _, tid in fallback_pairs})
                await cur.execute(
                    """
                    SELECT
                        t.id, t.posted_date, t.merchant_name, t.description, t.amount,
                        a.code AS account_code, a.name AS account_name
                    FROM fin.transactions t
                    JOIN fin.accounts a ON a.id = t.account_id
                    WHERE t.id = ANY(%s)
                    """,
                    (fallback_ids,),
                )
                fb_by_id: dict[int, dict[str, Any]] = {}
                for r in await cur.fetchall():
                    serialized = serialize_row(r)
                    if serialized is not None:
                        fb_by_id[int(r["id"])] = serialized
                for lid, tid in fallback_pairs:
                    if tid in fb_by_id:
                        linked_by_line.setdefault(lid, []).append(fb_by_id[tid])
                        linked_tx_ids_by_line.setdefault(lid, set()).add(tid)

            # Also collect occurrence-matched transaction IDs for discretionary exclusion
            await cur.execute(
                """
                SELECT matched_transaction_id
                FROM fin.recurring_bill_occurrences
                WHERE budget_month = %s AND matched_transaction_id IS NOT NULL
                """,
                (month_start,),
            )
            for r in await cur.fetchall():
                matched_tx_ids.add(int(r["matched_transaction_id"]))

            # Partition lines
            recurring_bills: list[dict[str, Any]] = []
            variable_buckets: list[dict[str, Any]] = []
            sinking_funds: list[dict[str, Any]] = []
            all_bucket_category_ids: set[int] = set()

            unpaid_bills_total = ZERO
            paid_bills_total = ZERO
            bills_expected_total = ZERO
            buckets_expected_total = ZERO
            buckets_spent_total = ZERO
            buckets_remaining_total = ZERO
            bucket_overage_total = ZERO
            sinking_funds_total = ZERO

            for line in lines:
                item = serialize_row(line) or {}
                lid = int(line["id"])
                line_links = linked_by_line.get(lid, [])
                item["linked_transactions"] = line_links
                item["linked_count"] = len(line_links)
                item["group_all_matches"] = bool(line.get("group_all_matches"))
                kind = str(line["item_kind"])
                expected = q2(to_decimal(line["expected_amount"]))

                if kind == "variable_bucket":
                    cat_ids = _resolve_bucket_category_ids(
                        str(line["name"]), line["category_id"], cat_by_lower_name
                    )
                    all_bucket_category_ids.update(cat_ids)

                    bucket_txs = [
                        tx
                        for tx in month_expenses
                        if tx["category_id"] is not None and int(tx["category_id"]) in cat_ids
                    ]
                    spent = q2(sum((abs(to_decimal(tx["amount"])) for tx in bucket_txs), ZERO))
                    remaining = q2(max(ZERO, expected - spent))
                    overage = q2(max(ZERO, spent - expected))
                    effective_budget = q2(max(expected, spent))
                    pct_used = (
                        float(q2((spent / expected) * Decimal("100"))) if expected > ZERO else 0.0
                    )

                    if month_start == current_month:
                        day_of_month = max(1, today.day)
                        pace = q2((spent / Decimal(day_of_month)) * Decimal(days_in_month))
                    elif month_start < current_month:
                        pace = spent
                    else:
                        pace = ZERO

                    buckets_expected_total += expected
                    buckets_spent_total += spent
                    buckets_remaining_total += remaining
                    bucket_overage_total += overage

                    item.update(
                        {
                            "category_ids": sorted(cat_ids),
                            "spent": float(spent),
                            "tx_count": len(bucket_txs),
                            "remaining": float(remaining),
                            "overage": float(overage),
                            "effective_budget": float(effective_budget),
                            "pct_used": pct_used,
                            "projected_month_end_pace": float(pace),
                        }
                    )
                    variable_buckets.append(item)

                elif kind == "sinking_fund":
                    sinking_funds_total += expected
                    sinking_funds.append(item)

                else:
                    bills_expected_total += expected
                    if bool(line["is_paid"]):
                        actual_val = (
                            to_decimal(line["actual_amount"])
                            if line["actual_amount"] is not None
                            else expected
                        )
                        paid_bills_total += q2(actual_val)
                    else:
                        unpaid_bills_total += expected
                    recurring_bills.append(item)

            # Checking balance
            checking_balance, checking_source, checking_accounts = await _resolve_checking_balance(
                cur, settings, mb["checking_balance_override"]
            )

            # Expected 1st-of-month paychecks
            _, _, default_first_paychecks = await _resolve_income_baseline(cur)
            if mb["expected_first_paychecks"] is not None:
                expected_first_paychecks = q2(to_decimal(mb["expected_first_paychecks"]))
                first_paychecks_source = "override"
            else:
                expected_first_paychecks = default_first_paychecks
                first_paychecks_source = "income_sources"

            # Next month budget total
            next_month_budget_total, next_month_source = await _resolve_next_month_budget_total(
                cur, month_start
            )

            # Exact End-of-Month Projected Surplus formula
            remaining_this_month = q2(unpaid_bills_total + buckets_remaining_total)
            projected_surplus = q2(
                checking_balance - remaining_this_month + expected_first_paychecks - next_month_budget_total
            )

            # Persist cached projected_surplus if changed
            stored_surplus = (
                q2(to_decimal(mb["projected_surplus"])) if mb["projected_surplus"] is not None else None
            )
            if stored_surplus != projected_surplus:
                await cur.execute(
                    """
                    UPDATE fin.monthly_budgets
                    SET projected_surplus = %s, updated_at = NOW()
                    WHERE id = %s
                    """,
                    (projected_surplus, mb_id),
                )
                await conn.commit()

            # Discretionary spending (expenses not matched to bills and not in variable bucket categories)
            disc_txs = [
                tx
                for tx in month_expenses
                if int(tx["id"]) not in matched_tx_ids
                and (tx["category_id"] is None or int(tx["category_id"]) not in all_bucket_category_ids)
            ]
            disc_total = q2(sum((abs(to_decimal(tx["amount"])) for tx in disc_txs), ZERO))
            disc_sorted = sorted(
                disc_txs,
                key=lambda t: (abs(to_decimal(t["amount"])), t["posted_date"]),
                reverse=True,
            )[:25]

            mb_serialized = serialize_row(mb) or {}
            mb_serialized["projected_surplus"] = float(projected_surplus)

    return {
        "exists": True,
        "month": month_str,
        "available_months": available_months,
        "monthly_budget": mb_serialized,
        "checking_balance": float(checking_balance),
        "checking_balance_source": checking_source,
        "checking_accounts": checking_accounts,
        "recurring_bills": recurring_bills,
        "variable_buckets": variable_buckets,
        "sinking_funds": sinking_funds,
        "unpaid_bills_total": float(q2(unpaid_bills_total)),
        "paid_bills_total": float(q2(paid_bills_total)),
        "bills_expected_total": float(q2(bills_expected_total)),
        "buckets_expected_total": float(q2(buckets_expected_total)),
        "buckets_spent_total": float(q2(buckets_spent_total)),
        "buckets_remaining_total": float(q2(buckets_remaining_total)),
        "bucket_overage_total": float(q2(bucket_overage_total)),
        "sinking_funds_total": float(q2(sinking_funds_total)),
        "remaining_this_month": float(remaining_this_month),
        "expected_first_paychecks": float(expected_first_paychecks),
        "expected_first_paychecks_source": first_paychecks_source,
        "next_month_budget_total": float(next_month_budget_total),
        "next_month_source": next_month_source,
        "projected_surplus": float(projected_surplus),
        "discretionary_spending": {
            "total": float(disc_total),
            "count": len(disc_txs),
            "transactions": serialize_rows(disc_sorted),
        },
        "latest_ai_review": latest_ai_review,
    }


@router.post("/month/create", status_code=201)
async def create_budget_month(
    body: MonthlyBudgetCreateRequest,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    month_start = parse_month(body.month)
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            mb, created, line_count = await _clone_main_budget_to_month(cur, month_start)
        await conn.commit()
    return {
        "ok": True,
        "month": month_start.strftime("%Y-%m"),
        "created": created,
        "line_count": line_count,
        "monthly_budget": serialize_row(mb),
    }


@router.post("/month/lines", status_code=201)
async def add_monthly_budget_line(
    body: MonthlyBudgetLineCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    if body.item_kind not in VALID_ITEM_KINDS:
        raise HTTPException(status_code=400, detail=f"Invalid item_kind: {body.item_kind}")
    if body.cut_flexibility not in VALID_CUT_FLEXIBILITIES:
        raise HTTPException(status_code=400, detail=f"Invalid cut_flexibility: {body.cut_flexibility}")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            mb_id = body.monthly_budget_id
            if mb_id is None:
                month_start = parse_month(body.month)
                await cur.execute(
                    "SELECT id FROM fin.monthly_budgets WHERE budget_month = %s LIMIT 1",
                    (month_start,),
                )
                row = await cur.fetchone()
                if row:
                    mb_id = int(row["id"])
                elif month_start <= date.today().replace(day=1):
                    mb, _, _ = await _clone_main_budget_to_month(cur, month_start)
                    mb_id = int(mb["id"])
                else:
                    raise HTTPException(
                        status_code=404,
                        detail=f"Monthly budget for {month_start.strftime('%Y-%m')} does not exist.",
                    )

            paid_date = body.paid_date or (date.today() if body.is_paid else None)
            actual = (
                body.actual_amount
                if body.actual_amount is not None
                else (body.expected_amount if body.is_paid else None)
            )

            await cur.execute(
                """
                INSERT INTO fin.monthly_budget_lines (
                    monthly_budget_id, name, item_kind, cut_flexibility, expected_amount,
                    actual_amount, is_paid, paid_date, due_day, account_id, account_label,
                    category_id, sort_order, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    mb_id,
                    body.name.strip(),
                    body.item_kind,
                    body.cut_flexibility,
                    q2(body.expected_amount),
                    q2(actual) if actual is not None else None,
                    body.is_paid,
                    paid_date,
                    body.due_day,
                    body.account_id,
                    body.account_label.strip(),
                    body.category_id,
                    body.sort_order,
                    body.notes.strip(),
                ),
            )
            line = await cur.fetchone()
        await conn.commit()
    return {"line": serialize_row(line)}


@router.patch("/month/lines/{line_id}")
async def update_monthly_budget_line(
    line_id: int,
    body: MonthlyBudgetLinePatch,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    fields = body.model_fields_set
    if not fields:
        raise HTTPException(status_code=400, detail="No fields to update")

    allowed_cols = (
        "name",
        "item_kind",
        "cut_flexibility",
        "expected_amount",
        "actual_amount",
        "is_paid",
        "paid_date",
        "due_day",
        "account_id",
        "account_label",
        "category_id",
        "matched_transaction_id",
        "sort_order",
        "notes",
    )
    updates: dict[str, Any] = {}
    for col in allowed_cols:
        if col in fields:
            val = getattr(body, col)
            if col == "item_kind" and val not in VALID_ITEM_KINDS:
                raise HTTPException(status_code=400, detail=f"Invalid item_kind: {val}")
            if col == "cut_flexibility" and val not in VALID_CUT_FLEXIBILITIES:
                raise HTTPException(status_code=400, detail=f"Invalid cut_flexibility: {val}")
            if col in ("name", "account_label", "notes") and isinstance(val, str):
                val = val.strip()
            if col in ("expected_amount", "actual_amount") and val is not None:
                val = q2(to_decimal(val))
            updates[col] = val

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT l.*, mb.budget_month
                FROM fin.monthly_budget_lines l
                JOIN fin.monthly_budgets mb ON mb.id = l.monthly_budget_id
                WHERE l.id = %s
                """,
                (line_id,),
            )
            existing = await cur.fetchone()
            if not existing:
                raise HTTPException(status_code=404, detail="Monthly budget line not found")

            if "is_paid" in updates:
                if updates["is_paid"] and "paid_date" not in updates and existing["paid_date"] is None:
                    updates["paid_date"] = date.today()
                elif not updates["is_paid"] and "paid_date" not in updates:
                    updates["paid_date"] = None

            clauses = [f"{col} = %s" for col in updates]
            clauses.append("updated_at = NOW()")
            vals = list(updates.values()) + [line_id]

            await cur.execute(
                f"UPDATE fin.monthly_budget_lines SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            updated = await cur.fetchone()

            # Keep legacy recurring_bill_occurrences in sync if linked to a recurring bill
            if updated and updated["recurring_bill_id"] is not None:
                await cur.execute(
                    """
                    INSERT INTO fin.recurring_bill_occurrences (
                        recurring_bill_id, budget_month, expected_amount,
                        actual_amount, is_paid, paid_date, matched_transaction_id, notes
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, %s, %s)
                    ON CONFLICT (recurring_bill_id, budget_month) DO UPDATE SET
                        expected_amount = EXCLUDED.expected_amount,
                        actual_amount = EXCLUDED.actual_amount,
                        is_paid = EXCLUDED.is_paid,
                        paid_date = EXCLUDED.paid_date,
                        matched_transaction_id = EXCLUDED.matched_transaction_id,
                        notes = EXCLUDED.notes,
                        updated_at = NOW()
                    """,
                    (
                        int(updated["recurring_bill_id"]),
                        existing["budget_month"],
                        updated["expected_amount"],
                        updated["actual_amount"],
                        bool(updated["is_paid"]),
                        updated["paid_date"],
                        updated["matched_transaction_id"],
                        str(updated["notes"] or ""),
                    ),
                )
        await conn.commit()
    return {"line": serialize_row(updated)}


@router.delete("/month/lines/{line_id}")
async def delete_monthly_budget_line(
    line_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "DELETE FROM fin.monthly_budget_lines WHERE id = %s RETURNING id",
                (line_id,),
            )
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Monthly budget line not found")
        await conn.commit()
    return {"ok": True}


@router.post("/month/lines/{line_id}/transactions")
async def link_monthly_line_transactions(
    line_id: int,
    body: LineLinkTransactionsRequest,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    selected_ids: list[int] = []
    seen: set[int] = set()
    for tid in body.transaction_ids:
        itid = int(tid)
        if itid not in seen:
            selected_ids.append(itid)
            seen.add(itid)

    if not selected_ids and not body.replace_existing:
        raise HTTPException(status_code=400, detail="At least one transaction_id is required")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT l.*, mb.budget_month
                FROM fin.monthly_budget_lines l
                JOIN fin.monthly_budgets mb ON mb.id = l.monthly_budget_id
                WHERE l.id = %s
                """,
                (line_id,),
            )
            existing = await cur.fetchone()
            if not existing:
                raise HTTPException(status_code=404, detail="Monthly budget line not found")

            tx_by_id: dict[int, dict[str, Any]] = {}
            if selected_ids:
                await cur.execute(
                    """
                    SELECT id, account_id, posted_date, amount, merchant_name, description
                    FROM fin.transactions
                    WHERE id = ANY(%s)
                    """,
                    (selected_ids,),
                )
                for tx_row in await cur.fetchall():
                    tx_by_id[int(tx_row["id"])] = tx_row
                if len(tx_by_id) != len(selected_ids):
                    raise HTTPException(status_code=404, detail="One or more transactions not found")

            if not body.replace_existing and existing["matched_transaction_id"] is not None:
                await cur.execute(
                    """
                    INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
                    VALUES (%s, %s)
                    ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
                    """,
                    (line_id, int(existing["matched_transaction_id"])),
                )

            if body.replace_existing:
                await cur.execute(
                    "DELETE FROM fin.monthly_line_transactions WHERE monthly_budget_line_id = %s",
                    (line_id,),
                )

            for tid in selected_ids:
                await cur.execute(
                    """
                    INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
                    VALUES (%s, %s)
                    ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
                    """,
                    (line_id, tid),
                )

            updated_line, linked_txs, actual, _, latest_tx_id, is_paid = await _recalculate_line_from_links(
                cur, line_id, existing["budget_month"]
            )

            updated_bill = None
            if existing["recurring_bill_id"] is not None and linked_txs:
                bill_id = int(existing["recurring_bill_id"])
                await cur.execute("SELECT * FROM fin.recurring_bills WHERE id = %s", (bill_id,))
                bill = await cur.fetchone()
                if bill:
                    new_pattern = str(bill["match_pattern"] or "")
                    new_group_all = bool(bill.get("group_all_matches"))
                    first_tx = tx_by_id[selected_ids[0]] if selected_ids else linked_txs[0]

                    if body.match_pattern is not None and body.match_pattern.strip():
                        new_pattern = body.match_pattern.strip()[:120]
                    elif body.update_bill_pattern:
                        cand = str(first_tx["merchant_name"] or first_tx["description"] or "").strip()[:80]
                        if cand:
                            new_pattern = cand

                    if body.group_all_matches is not None:
                        new_group_all = bool(body.group_all_matches)
                    elif body.update_bill_pattern and len(linked_txs) > 1:
                        new_group_all = True

                    await cur.execute(
                        """
                        UPDATE fin.recurring_bills
                        SET last_seen_tx_id = %s,
                            last_seen_at = NOW(),
                            match_pattern = %s,
                            group_all_matches = %s,
                            updated_at = NOW()
                        WHERE id = %s
                        RETURNING *
                        """,
                        (latest_tx_id, new_pattern, new_group_all, bill_id),
                    )
                    updated_bill = await cur.fetchone()
        await conn.commit()

    serialized_links = serialize_rows(linked_txs)
    line_out = serialize_row(updated_line) or {}
    line_out["linked_transactions"] = serialized_links
    line_out["linked_count"] = len(serialized_links)
    return {
        "ok": True,
        "line": line_out,
        "bill": serialize_row(updated_bill),
        "linked_transactions": serialized_links,
        "linked_count": len(serialized_links),
        "actual_amount": float(actual) if actual is not None else None,
        "is_paid": is_paid,
    }


@router.delete("/month/lines/{line_id}/transactions/{tx_id}")
async def unlink_monthly_line_transaction(
    line_id: int,
    tx_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT l.*, mb.budget_month
                FROM fin.monthly_budget_lines l
                JOIN fin.monthly_budgets mb ON mb.id = l.monthly_budget_id
                WHERE l.id = %s
                """,
                (line_id,),
            )
            existing = await cur.fetchone()
            if not existing:
                raise HTTPException(status_code=404, detail="Monthly budget line not found")

            await cur.execute(
                """
                DELETE FROM fin.monthly_line_transactions
                WHERE monthly_budget_line_id = %s AND transaction_id = %s
                RETURNING id
                """,
                (line_id, tx_id),
            )
            deleted = await cur.fetchone()
            legacy_match = (
                existing["matched_transaction_id"] is not None
                and int(existing["matched_transaction_id"]) == tx_id
            )
            if not deleted and not legacy_match:
                raise HTTPException(status_code=404, detail="Linked transaction not found on this line")

            updated_line, linked_txs, actual, _, _, is_paid = await _recalculate_line_from_links(
                cur, line_id, existing["budget_month"]
            )
        await conn.commit()

    serialized_links = serialize_rows(linked_txs)
    line_out = serialize_row(updated_line) or {}
    line_out["linked_transactions"] = serialized_links
    line_out["linked_count"] = len(serialized_links)
    return {
        "ok": True,
        "line": line_out,
        "linked_transactions": serialized_links,
        "linked_count": len(serialized_links),
        "actual_amount": float(actual) if actual is not None else None,
        "is_paid": is_paid,
    }


@router.patch("/month/{month}")
async def update_budget_month(
    month: str,
    body: MonthlyBudgetPatch,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    fields = body.model_fields_set
    if not fields:
        raise HTTPException(status_code=400, detail="No fields to update")

    month_start = parse_month(month)
    updates: dict[str, Any] = {}
    for col in ("checking_balance_override", "expected_first_paychecks", "notes", "status"):
        if col in fields:
            val = getattr(body, col)
            if col == "status":
                if val not in VALID_BUDGET_STATUSES:
                    raise HTTPException(status_code=400, detail=f"Invalid status: {val}")
            elif col == "notes":
                val = (val or "").strip()
            elif val is not None:
                val = q2(to_decimal(val))
            updates[col] = val

    clauses = [f"{col} = %s" for col in updates]
    clauses.append("updated_at = NOW()")
    vals = list(updates.values()) + [month_start]

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"UPDATE fin.monthly_budgets SET {', '.join(clauses)} WHERE budget_month = %s RETURNING *",  # noqa: S608
                vals,
            )
            mb = await cur.fetchone()
            if not mb:
                raise HTTPException(
                    status_code=404,
                    detail=f"Monthly budget for {month_start.strftime('%Y-%m')} not found",
                )
        await conn.commit()
    return {"monthly_budget": serialize_row(mb)}


# ---------------------------------------------------------------------------
# 2. Main Budget Template (Unified Bills, Buckets, Sinking Funds, Price Drift)
# ---------------------------------------------------------------------------


@router.get("/main")
async def get_main_budget(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT
                    rb.*,
                    COALESCE(a.name, NULLIF(rb.account_label, ''), 'Unassigned') AS account_name,
                    COALESCE(a.code, rb.account_label, '') AS account_code,
                    c.name AS category_name,
                    c.color AS category_color,
                    lt.posted_date AS last_seen_tx_date,
                    lt.amount AS last_seen_tx_amount,
                    lt.merchant_name AS last_seen_tx_merchant
                FROM fin.recurring_bills rb
                LEFT JOIN fin.accounts a ON a.id = rb.account_id
                LEFT JOIN fin.categories c ON c.id = rb.category_id
                LEFT JOIN fin.transactions lt ON lt.id = rb.last_seen_tx_id
                WHERE rb.is_active = TRUE
                ORDER BY rb.sort_order ASC, rb.due_day ASC NULLS LAST, rb.name ASC
                """
            )
            rows = await cur.fetchall()

            await cur.execute(
                """
                SELECT * FROM fin.income_sources
                WHERE is_active = TRUE
                ORDER BY earner_name ASC, source_name ASC
                """
            )
            income_rows = await cur.fetchall()

    bills: list[dict[str, Any]] = []
    variable_buckets: list[dict[str, Any]] = []
    sinking_funds: list[dict[str, Any]] = []

    essential_total = ZERO
    sticky_total = ZERO
    easy_to_cut_total = ZERO
    monthly_bills_total = ZERO
    variable_buckets_total = ZERO
    sinking_annual_total = ZERO
    sinking_monthly_prorated = ZERO

    price_review_count = 0
    linked_seen_count = 0
    price_changed_count = 0
    unlinked_count = 0

    for rb in rows:
        item = serialize_row(rb) or {}
        item["group_all_matches"] = bool(rb.get("group_all_matches"))
        cadence = str(rb["cadence"])
        kind = str(rb.get("item_kind") or "bill")
        flex = str(rb.get("cut_flexibility") or "essential")
        monthly_eq = _prorated_monthly_amount(rb["expected_amount"], cadence)
        item["monthly_equivalent"] = float(monthly_eq)

        if str(rb.get("price_review_status") or "ok") == "needs_review":
            link_health = "price_changed"
            price_review_count += 1
            price_changed_count += 1
        elif rb.get("last_seen_tx_id") is not None or rb.get("last_seen_at") is not None:
            link_health = "linked_seen"
            linked_seen_count += 1
        else:
            link_health = "unlinked"
            unlinked_count += 1
        item["link_health"] = link_health

        if flex == "easy_to_cut":
            easy_to_cut_total += monthly_eq
        elif flex == "sticky":
            sticky_total += monthly_eq
        else:
            essential_total += monthly_eq

        if kind == "variable_bucket":
            variable_buckets_total += monthly_eq
            variable_buckets.append(item)
        elif kind == "sinking_fund" or cadence != "monthly":
            sinking_annual_total += q2(monthly_eq * TWELVE)
            sinking_monthly_prorated += monthly_eq
            item["monthly_prorated"] = float(monthly_eq)
            sinking_funds.append(item)
        else:
            monthly_bills_total += monthly_eq
            bills.append(item)

    income_sources: list[dict[str, Any]] = []
    monthly_net_income = ZERO
    annual_bonuses = ZERO
    for inc in income_rows:
        m_net = q2(_monthly_income_from_source(inc))
        monthly_net_income += m_net
        annual_bonuses += q2(to_decimal(inc["annual_bonus"]))
        inc_item = serialize_row(inc) or {}
        inc_item["monthly_net"] = float(m_net)
        income_sources.append(inc_item)

    total_monthly_outgoing = q2(monthly_bills_total + variable_buckets_total + sinking_monthly_prorated)
    monthly_surplus = q2(monthly_net_income - total_monthly_outgoing)
    annual_surplus = q2(monthly_surplus * TWELVE + annual_bonuses)

    return {
        "bills": bills,
        "variable_buckets": variable_buckets,
        "sinking_funds": sinking_funds,
        "income_sources": income_sources,
        "essential_total": float(q2(essential_total)),
        "sticky_total": float(q2(sticky_total)),
        "easy_to_cut_total": float(q2(easy_to_cut_total)),
        "price_review_count": price_review_count,
        "link_health_summary": {
            "linked_seen": linked_seen_count,
            "price_changed": price_changed_count,
            "unlinked": unlinked_count,
        },
        "totals": {
            "monthly_bills_total": float(q2(monthly_bills_total)),
            "variable_buckets_total": float(q2(variable_buckets_total)),
            "sinking_funds_annual_total": float(q2(sinking_annual_total)),
            "sinking_funds_monthly_prorated": float(q2(sinking_monthly_prorated)),
            "total_monthly_outgoing": float(total_monthly_outgoing),
            "monthly_net_income": float(q2(monthly_net_income)),
            "annual_bonuses": float(q2(annual_bonuses)),
            "monthly_surplus": float(monthly_surplus),
            "annual_surplus": float(annual_surplus),
            "essential_total": float(q2(essential_total)),
            "sticky_total": float(q2(sticky_total)),
            "easy_to_cut_total": float(q2(easy_to_cut_total)),
        },
    }


@router.post("/main/{bill_id}/acknowledge-price")
async def acknowledge_bill_price(
    bill_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                UPDATE fin.recurring_bills
                SET price_review_status = 'ok',
                    previous_expected_amount = NULL,
                    updated_at = NOW()
                WHERE id = %s
                RETURNING *
                """,
                (bill_id,),
            )
            bill = await cur.fetchone()
            if not bill:
                raise HTTPException(status_code=404, detail="Bill not found")
            await cur.execute(
                """
                UPDATE fin.monthly_budget_lines
                SET price_changed = FALSE, updated_at = NOW()
                WHERE recurring_bill_id = %s AND price_changed = TRUE
                """,
                (bill_id,),
            )
        await conn.commit()
    return {"ok": True, "bill": serialize_row(bill)}


@router.post("/main/{bill_id}/revert-price")
async def revert_bill_price(
    bill_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "SELECT id, previous_expected_amount FROM fin.recurring_bills WHERE id = %s",
                (bill_id,),
            )
            existing = await cur.fetchone()
            if not existing:
                raise HTTPException(status_code=404, detail="Bill not found")
            if existing["previous_expected_amount"] is None:
                raise HTTPException(status_code=400, detail="No previous expected amount to revert to")

            await cur.execute(
                """
                UPDATE fin.recurring_bills
                SET expected_amount = previous_expected_amount,
                    price_review_status = 'ok',
                    previous_expected_amount = NULL,
                    updated_at = NOW()
                WHERE id = %s
                RETURNING *
                """,
                (bill_id,),
            )
            bill = await cur.fetchone()
            await cur.execute(
                """
                UPDATE fin.monthly_budget_lines
                SET expected_amount = %s,
                    price_changed = FALSE,
                    previous_amount = NULL,
                    updated_at = NOW()
                WHERE recurring_bill_id = %s AND price_changed = TRUE
                """,
                (bill["expected_amount"], bill_id),
            )
        await conn.commit()
    return {"ok": True, "bill": serialize_row(bill)}


@router.post("/main/{bill_id}/link-transaction")
async def link_bill_transaction(
    bill_id: int,
    body: LinkTransactionRequest,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    selected_ids: list[int] = []
    seen: set[int] = set()
    if body.transaction_id is not None:
        itid = int(body.transaction_id)
        selected_ids.append(itid)
        seen.add(itid)
    for tid in body.transaction_ids:
        itid = int(tid)
        if itid not in seen:
            selected_ids.append(itid)
            seen.add(itid)

    if not selected_ids:
        raise HTTPException(status_code=400, detail="At least one transaction_id is required")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.recurring_bills WHERE id = %s", (bill_id,))
            bill = await cur.fetchone()
            if not bill:
                raise HTTPException(status_code=404, detail="Bill not found")

            await cur.execute(
                """
                SELECT id, account_id, posted_date, amount, merchant_name, description
                FROM fin.transactions
                WHERE id = ANY(%s)
                """,
                (selected_ids,),
            )
            tx_by_id = {int(r["id"]): r for r in await cur.fetchall()}
            if len(tx_by_id) != len(selected_ids):
                raise HTTPException(status_code=404, detail="Transaction not found")

            first_tx = tx_by_id[selected_ids[0]]
            target_month = (
                parse_month(body.month) if body.month else first_tx["posted_date"].replace(day=1)
            )

            # Ensure monthly budget & monthly budget line exist for the target month
            mb, _, _ = await _clone_main_budget_to_month(cur, target_month)
            mb_id = int(mb["id"])

            await cur.execute(
                """
                SELECT * FROM fin.monthly_budget_lines
                WHERE monthly_budget_id = %s AND recurring_bill_id = %s
                LIMIT 1
                """,
                (mb_id, bill_id),
            )
            line = await cur.fetchone()
            if not line:
                cadence = str(bill["cadence"])
                raw_kind = str(bill.get("item_kind") or "bill")
                if cadence == "monthly":
                    line_kind = raw_kind if raw_kind in VALID_ITEM_KINDS else "bill"
                    line_expected = q2(to_decimal(bill["expected_amount"]))
                else:
                    line_kind = "sinking_fund"
                    line_expected = _prorated_monthly_amount(bill["expected_amount"], cadence)

                await cur.execute(
                    """
                    INSERT INTO fin.monthly_budget_lines (
                        monthly_budget_id, recurring_bill_id, name, item_kind, cut_flexibility,
                        expected_amount, due_day, account_id, account_label, category_id,
                        sort_order, notes
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                    RETURNING *
                    """,
                    (
                        mb_id,
                        bill_id,
                        str(bill["name"]),
                        line_kind,
                        str(bill.get("cut_flexibility") or "essential"),
                        line_expected,
                        bill["due_day"],
                        bill["account_id"],
                        str(bill["account_label"] or ""),
                        bill["category_id"],
                        int(bill["sort_order"] or 100),
                        str(bill["notes"] or ""),
                    ),
                )
                line = await cur.fetchone()

            line_id = int(line["id"])
            if not body.replace_existing and line["matched_transaction_id"] is not None:
                await cur.execute(
                    """
                    INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
                    VALUES (%s, %s)
                    ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
                    """,
                    (line_id, int(line["matched_transaction_id"])),
                )

            if body.replace_existing:
                await cur.execute(
                    "DELETE FROM fin.monthly_line_transactions WHERE monthly_budget_line_id = %s",
                    (line_id,),
                )

            for tid in selected_ids:
                await cur.execute(
                    """
                    INSERT INTO fin.monthly_line_transactions (monthly_budget_line_id, transaction_id)
                    VALUES (%s, %s)
                    ON CONFLICT (monthly_budget_line_id, transaction_id) DO NOTHING
                    """,
                    (line_id, tid),
                )

            updated_line, linked_txs, actual, _, latest_tx_id, _ = await _recalculate_line_from_links(
                cur, line_id, target_month
            )

            new_pattern = str(bill["match_pattern"] or "")
            if body.match_pattern is not None and body.match_pattern.strip():
                new_pattern = body.match_pattern.strip()[:120]
            elif body.update_match_pattern:
                candidate_pat = str(first_tx["merchant_name"] or first_tx["description"] or "").strip()[:80]
                if candidate_pat:
                    new_pattern = candidate_pat

            if body.group_all_matches is not None:
                new_group_all = bool(body.group_all_matches)
            elif len(linked_txs) > 1:
                new_group_all = True
            else:
                new_group_all = bool(bill.get("group_all_matches"))

            await cur.execute(
                """
                UPDATE fin.recurring_bills
                SET last_seen_tx_id = %s,
                    last_seen_at = NOW(),
                    match_pattern = %s,
                    group_all_matches = %s,
                    updated_at = NOW()
                WHERE id = %s
                RETURNING *
                """,
                (latest_tx_id, new_pattern, new_group_all, bill_id),
            )
            updated_bill = await cur.fetchone()
        await conn.commit()

    serialized_links = serialize_rows(linked_txs)
    line_out = serialize_row(updated_line) or {}
    line_out["linked_transactions"] = serialized_links
    line_out["linked_count"] = len(serialized_links)
    return {
        "ok": True,
        "bill": serialize_row(updated_bill),
        "line": line_out,
        "transaction_id": latest_tx_id,
        "transaction_ids": [int(t["id"]) for t in linked_txs],
        "linked_transactions": serialized_links,
        "linked_count": len(serialized_links),
        "month": target_month.strftime("%Y-%m"),
        "actual_amount": float(actual) if actual is not None else 0.0,
    }


# ---------------------------------------------------------------------------
# 3. Named Alternate Budgets
# ---------------------------------------------------------------------------


@router.get("/alternates")
async def list_alternate_budgets(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            main_outgoing = await _compute_main_budget_outgoing(cur)
            main_income, main_bonuses, _ = await _resolve_income_baseline(cur)
            main_surplus = q2(main_income - main_outgoing)

            await cur.execute(
                """
                SELECT * FROM fin.alternate_budgets
                WHERE is_archived = FALSE
                ORDER BY sort_order ASC, id DESC
                """
            )
            alts = await cur.fetchall()

            items_by_alt: dict[int, list[dict[str, Any]]] = {}
            if alts:
                alt_ids = [int(a["id"]) for a in alts]
                await cur.execute(
                    """
                    SELECT * FROM fin.alternate_budget_items
                    WHERE alternate_budget_id = ANY(%s)
                    ORDER BY sort_order ASC, id ASC
                    """,
                    (alt_ids,),
                )
                for it in await cur.fetchall():
                    items_by_alt.setdefault(int(it["alternate_budget_id"]), []).append(it)

            results: list[dict[str, Any]] = []
            for alt in alts:
                aid = int(alt["id"])
                alt_items = items_by_alt.get(aid, [])
                monthly_outgoing = q2(
                    sum(
                        (
                            _prorated_monthly_amount(i["expected_amount"], str(i["cadence"]))
                            for i in alt_items
                            if bool(i["is_enabled"])
                        ),
                        ZERO,
                    )
                )
                monthly_income = q2(to_decimal(alt["monthly_net_income"]))
                monthly_surplus = q2(monthly_income - monthly_outgoing)

                entry = serialize_row(alt) or {}
                entry.update(
                    {
                        "monthly_outgoing": float(monthly_outgoing),
                        "monthly_surplus": float(monthly_surplus),
                        "diff_outgoing_vs_main": float(q2(monthly_outgoing - main_outgoing)),
                        "diff_surplus_vs_main": float(q2(monthly_surplus - main_surplus)),
                        "item_count": len(alt_items),
                        "enabled_item_count": sum(1 for i in alt_items if bool(i["is_enabled"])),
                    }
                )
                results.append(entry)

    return {
        "items": results,
        "alternates": results,
        "main_baseline": {
            "monthly_outgoing": float(main_outgoing),
            "monthly_net_income": float(main_income),
            "annual_bonuses": float(main_bonuses),
            "monthly_surplus": float(main_surplus),
        },
    }


@router.post("/alternates", status_code=201)
async def create_alternate_budget(
    body: AlternateBudgetCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    if body.source not in VALID_ALT_SOURCES:
        raise HTTPException(status_code=400, detail=f"Invalid source: {body.source}")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            source_month_date: date | None = None
            cloned_rows: list[dict[str, Any]] = []

            if body.source == "main":
                monthly_income, annual_bonuses, _ = await _resolve_income_baseline(cur)
                await cur.execute(
                    """
                    SELECT * FROM fin.recurring_bills
                    WHERE is_active = TRUE
                    ORDER BY sort_order ASC, due_day ASC NULLS LAST, name ASC
                    """
                )
                for rb in await cur.fetchall():
                    cloned_rows.append(
                        {
                            "source_recurring_bill_id": int(rb["id"]),
                            "name": str(rb["name"]),
                            "item_kind": str(rb.get("item_kind") or "bill"),
                            "cadence": str(rb["cadence"]),
                            "cut_flexibility": str(rb.get("cut_flexibility") or "essential"),
                            "expected_amount": q2(to_decimal(rb["expected_amount"])),
                            "account_label": str(rb["account_label"] or ""),
                            "category_id": rb["category_id"],
                            "due_day": rb["due_day"],
                            "is_enabled": True,
                            "sort_order": int(rb["sort_order"] or 100),
                            "notes": str(rb["notes"] or ""),
                        }
                    )

            elif body.source == "month":
                source_month_date = parse_month(body.source_month)
                await cur.execute(
                    "SELECT id FROM fin.monthly_budgets WHERE budget_month = %s LIMIT 1",
                    (source_month_date,),
                )
                mb = await cur.fetchone()
                if not mb:
                    raise HTTPException(
                        status_code=404,
                        detail=f"Monthly budget for {source_month_date.strftime('%Y-%m')} not found",
                    )
                monthly_income, annual_bonuses, _ = await _resolve_income_baseline(cur)
                await cur.execute(
                    """
                    SELECT * FROM fin.monthly_budget_lines
                    WHERE monthly_budget_id = %s
                    ORDER BY sort_order ASC, id ASC
                    """,
                    (int(mb["id"]),),
                )
                for line in await cur.fetchall():
                    cloned_rows.append(
                        {
                            "source_recurring_bill_id": line["recurring_bill_id"],
                            "name": str(line["name"]),
                            "item_kind": str(line["item_kind"]),
                            "cadence": "monthly",
                            "cut_flexibility": str(line["cut_flexibility"]),
                            "expected_amount": q2(to_decimal(line["expected_amount"])),
                            "account_label": str(line["account_label"] or ""),
                            "category_id": line["category_id"],
                            "due_day": line["due_day"],
                            "is_enabled": True,
                            "sort_order": int(line["sort_order"] or 100),
                            "notes": str(line["notes"] or ""),
                        }
                    )

            else:  # body.source == "alternate"
                if body.source_alternate_id is None:
                    raise HTTPException(
                        status_code=400, detail="source_alternate_id is required when source='alternate'"
                    )
                await cur.execute(
                    "SELECT * FROM fin.alternate_budgets WHERE id = %s",
                    (body.source_alternate_id,),
                )
                src_alt = await cur.fetchone()
                if not src_alt:
                    raise HTTPException(status_code=404, detail="Source alternate budget not found")
                monthly_income = q2(to_decimal(src_alt["monthly_net_income"]))
                annual_bonuses = q2(to_decimal(src_alt["annual_bonuses"]))
                source_month_date = src_alt["source_month"]
                await cur.execute(
                    """
                    SELECT * FROM fin.alternate_budget_items
                    WHERE alternate_budget_id = %s
                    ORDER BY sort_order ASC, id ASC
                    """,
                    (body.source_alternate_id,),
                )
                for it in await cur.fetchall():
                    cloned_rows.append(
                        {
                            "source_recurring_bill_id": it["source_recurring_bill_id"],
                            "name": str(it["name"]),
                            "item_kind": str(it["item_kind"]),
                            "cadence": str(it["cadence"]),
                            "cut_flexibility": str(it["cut_flexibility"]),
                            "expected_amount": q2(to_decimal(it["expected_amount"])),
                            "account_label": str(it["account_label"] or ""),
                            "category_id": it["category_id"],
                            "due_day": it["due_day"],
                            "is_enabled": bool(it["is_enabled"]),
                            "sort_order": int(it["sort_order"] or 100),
                            "notes": str(it["notes"] or ""),
                        }
                    )

            await cur.execute(
                """
                INSERT INTO fin.alternate_budgets (
                    name, description, source_month, monthly_net_income, annual_bonuses
                )
                VALUES (%s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    body.name.strip(),
                    body.description.strip(),
                    source_month_date,
                    monthly_income,
                    annual_bonuses,
                ),
            )
            alt = await cur.fetchone()
            alt_id = int(alt["id"])

            inserted_items: list[dict[str, Any]] = []
            for row in cloned_rows:
                await cur.execute(
                    """
                    INSERT INTO fin.alternate_budget_items (
                        alternate_budget_id, source_recurring_bill_id, name, item_kind,
                        cadence, cut_flexibility, expected_amount, account_label,
                        category_id, due_day, is_enabled, sort_order, notes
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                    RETURNING *
                    """,
                    (
                        alt_id,
                        row["source_recurring_bill_id"],
                        row["name"],
                        row["item_kind"],
                        row["cadence"],
                        row["cut_flexibility"],
                        row["expected_amount"],
                        row["account_label"],
                        row["category_id"],
                        row["due_day"],
                        row["is_enabled"],
                        row["sort_order"],
                        row["notes"],
                    ),
                )
                inserted_items.append(await cur.fetchone())

            comparison = await _compute_alternate_comparison(cur, alt, inserted_items)
        await conn.commit()

    return {
        "alternate": serialize_row(alt),
        "items": serialize_rows(inserted_items),
        "comparison": comparison,
    }


@router.patch("/alternates/items/{item_id}")
async def update_alternate_budget_item(
    item_id: int,
    body: AlternateBudgetItemPatch,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    fields = body.model_fields_set
    if not fields:
        raise HTTPException(status_code=400, detail="No fields to update")

    allowed_cols = (
        "name",
        "item_kind",
        "cadence",
        "cut_flexibility",
        "expected_amount",
        "account_label",
        "category_id",
        "due_day",
        "is_enabled",
        "sort_order",
        "notes",
    )
    updates: dict[str, Any] = {}
    for col in allowed_cols:
        if col in fields:
            val = getattr(body, col)
            if col == "item_kind" and val not in VALID_ITEM_KINDS:
                raise HTTPException(status_code=400, detail=f"Invalid item_kind: {val}")
            if col == "cadence" and val not in VALID_CADENCES:
                raise HTTPException(status_code=400, detail=f"Invalid cadence: {val}")
            if col == "cut_flexibility" and val not in VALID_CUT_FLEXIBILITIES:
                raise HTTPException(status_code=400, detail=f"Invalid cut_flexibility: {val}")
            if col in ("name", "account_label", "notes") and isinstance(val, str):
                val = val.strip()
            if col == "expected_amount" and val is not None:
                val = q2(to_decimal(val))
            updates[col] = val

    clauses = [f"{col} = %s" for col in updates]
    vals = list(updates.values()) + [item_id]

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"UPDATE fin.alternate_budget_items SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            item = await cur.fetchone()
            if not item:
                raise HTTPException(status_code=404, detail="Alternate budget item not found")
            await cur.execute(
                "UPDATE fin.alternate_budgets SET updated_at = NOW() WHERE id = %s",
                (int(item["alternate_budget_id"]),),
            )
        await conn.commit()
    return {"item": serialize_row(item)}


@router.delete("/alternates/items/{item_id}")
async def delete_alternate_budget_item(
    item_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "DELETE FROM fin.alternate_budget_items WHERE id = %s RETURNING alternate_budget_id",
                (item_id,),
            )
            row = await cur.fetchone()
            if not row:
                raise HTTPException(status_code=404, detail="Alternate budget item not found")
            await cur.execute(
                "UPDATE fin.alternate_budgets SET updated_at = NOW() WHERE id = %s",
                (int(row["alternate_budget_id"]),),
            )
        await conn.commit()
    return {"ok": True}


@router.get("/alternates/{alt_id}")
async def get_alternate_budget(
    alt_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.alternate_budgets WHERE id = %s", (alt_id,))
            alt = await cur.fetchone()
            if not alt:
                raise HTTPException(status_code=404, detail="Alternate budget not found")

            await cur.execute(
                """
                SELECT i.*, c.name AS category_name
                FROM fin.alternate_budget_items i
                LEFT JOIN fin.categories c ON c.id = i.category_id
                WHERE i.alternate_budget_id = %s
                ORDER BY i.sort_order ASC, i.id ASC
                """,
                (alt_id,),
            )
            items = await cur.fetchall()
            comparison = await _compute_alternate_comparison(cur, alt, items)

    serialized_items = []
    for it in items:
        row = serialize_row(it) or {}
        row["monthly_equivalent"] = float(
            _prorated_monthly_amount(it["expected_amount"], str(it["cadence"]))
            if bool(it["is_enabled"])
            else ZERO
        )
        serialized_items.append(row)

    return {
        "alternate": serialize_row(alt),
        "items": serialized_items,
        "comparison": comparison,
    }


@router.patch("/alternates/{alt_id}")
async def update_alternate_budget(
    alt_id: int,
    body: AlternateBudgetPatch,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_none=True)
    if not updates:
        raise HTTPException(status_code=400, detail="No fields to update")

    if "name" in updates:
        updates["name"] = str(updates["name"]).strip()
    if "description" in updates:
        updates["description"] = str(updates["description"]).strip()
    if "monthly_net_income" in updates:
        updates["monthly_net_income"] = q2(to_decimal(updates["monthly_net_income"]))
    if "annual_bonuses" in updates:
        updates["annual_bonuses"] = q2(to_decimal(updates["annual_bonuses"]))

    clauses = [f"{col} = %s" for col in updates]
    clauses.append("updated_at = NOW()")
    vals = list(updates.values()) + [alt_id]

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"UPDATE fin.alternate_budgets SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            alt = await cur.fetchone()
            if not alt:
                raise HTTPException(status_code=404, detail="Alternate budget not found")
        await conn.commit()
    return {"alternate": serialize_row(alt)}


@router.delete("/alternates/{alt_id}")
async def delete_alternate_budget(
    alt_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "DELETE FROM fin.alternate_budgets WHERE id = %s RETURNING id",
                (alt_id,),
            )
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Alternate budget not found")
        await conn.commit()
    return {"ok": True}


@router.post("/alternates/{alt_id}/items", status_code=201)
async def add_alternate_budget_item(
    alt_id: int,
    body: AlternateBudgetItemCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    if body.item_kind not in VALID_ITEM_KINDS:
        raise HTTPException(status_code=400, detail=f"Invalid item_kind: {body.item_kind}")
    if body.cadence not in VALID_CADENCES:
        raise HTTPException(status_code=400, detail=f"Invalid cadence: {body.cadence}")
    if body.cut_flexibility not in VALID_CUT_FLEXIBILITIES:
        raise HTTPException(status_code=400, detail=f"Invalid cut_flexibility: {body.cut_flexibility}")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT id FROM fin.alternate_budgets WHERE id = %s", (alt_id,))
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Alternate budget not found")

            await cur.execute(
                """
                INSERT INTO fin.alternate_budget_items (
                    alternate_budget_id, source_recurring_bill_id, name, item_kind,
                    cadence, cut_flexibility, expected_amount, account_label,
                    category_id, due_day, is_enabled, sort_order, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    alt_id,
                    body.source_recurring_bill_id,
                    body.name.strip(),
                    body.item_kind,
                    body.cadence,
                    body.cut_flexibility,
                    q2(body.expected_amount),
                    body.account_label.strip(),
                    body.category_id,
                    body.due_day,
                    body.is_enabled,
                    body.sort_order,
                    body.notes.strip(),
                ),
            )
            item = await cur.fetchone()
            await cur.execute(
                "UPDATE fin.alternate_budgets SET updated_at = NOW() WHERE id = %s",
                (alt_id,),
            )
        await conn.commit()
    return {"item": serialize_row(item)}


@router.post("/alternates/{alt_id}/promote")
async def promote_alternate_budget(
    alt_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.alternate_budgets WHERE id = %s", (alt_id,))
            alt = await cur.fetchone()
            if not alt:
                raise HTTPException(status_code=404, detail="Alternate budget not found")

            await cur.execute(
                """
                SELECT * FROM fin.alternate_budget_items
                WHERE alternate_budget_id = %s
                ORDER BY sort_order ASC, id ASC
                """,
                (alt_id,),
            )
            alt_items = await cur.fetchall()

            # 1. Archive a backup snapshot of the current Main Budget
            main_income, main_bonuses, _ = await _resolve_income_baseline(cur)
            backup_name = f"Main Backup ({date.today().isoformat()})"
            backup_desc = f"Auto-backup created before promoting '{alt['name']}'"
            await cur.execute(
                """
                INSERT INTO fin.alternate_budgets (
                    name, description, monthly_net_income, annual_bonuses, is_archived
                )
                VALUES (%s, %s, %s, %s, TRUE)
                RETURNING id
                """,
                (backup_name, backup_desc, main_income, main_bonuses),
            )
            backup_id = int((await cur.fetchone())["id"])

            await cur.execute(
                """
                SELECT * FROM fin.recurring_bills
                WHERE is_active = TRUE
                ORDER BY sort_order ASC, id ASC
                """
            )
            current_main_bills = await cur.fetchall()
            for rb in current_main_bills:
                await cur.execute(
                    """
                    INSERT INTO fin.alternate_budget_items (
                        alternate_budget_id, source_recurring_bill_id, name, item_kind,
                        cadence, cut_flexibility, expected_amount, account_label,
                        category_id, due_day, is_enabled, sort_order, notes
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, TRUE, %s, %s)
                    """,
                    (
                        backup_id,
                        int(rb["id"]),
                        str(rb["name"]),
                        str(rb.get("item_kind") or "bill"),
                        str(rb["cadence"]),
                        str(rb.get("cut_flexibility") or "essential"),
                        q2(to_decimal(rb["expected_amount"])),
                        str(rb["account_label"] or ""),
                        rb["category_id"],
                        rb["due_day"],
                        int(rb["sort_order"] or 100),
                        str(rb["notes"] or ""),
                    ),
                )

            # 2. Sync fin.recurring_bills with this alternate's enabled items
            kept_bill_ids: list[int] = []
            for item in alt_items:
                if not bool(item["is_enabled"]):
                    continue

                src_bill_id = item["source_recurring_bill_id"]
                matched_id: int | None = None
                if src_bill_id is not None:
                    await cur.execute(
                        """
                        UPDATE fin.recurring_bills
                        SET name = %s,
                            item_kind = %s,
                            cadence = %s,
                            cut_flexibility = %s,
                            expected_amount = %s,
                            account_label = %s,
                            category_id = %s,
                            due_day = %s,
                            sort_order = %s,
                            notes = %s,
                            is_active = TRUE,
                            price_review_status = 'ok',
                            previous_expected_amount = NULL,
                            updated_at = NOW()
                        WHERE id = %s
                        RETURNING id
                        """,
                        (
                            str(item["name"]),
                            str(item["item_kind"]),
                            str(item["cadence"]),
                            str(item["cut_flexibility"]),
                            q2(to_decimal(item["expected_amount"])),
                            str(item["account_label"] or ""),
                            item["category_id"],
                            item["due_day"],
                            int(item["sort_order"] or 100),
                            str(item["notes"] or ""),
                            int(src_bill_id),
                        ),
                    )
                    upd_row = await cur.fetchone()
                    if upd_row:
                        matched_id = int(upd_row["id"])

                if matched_id is None:
                    await cur.execute(
                        """
                        INSERT INTO fin.recurring_bills (
                            name, item_kind, cadence, cut_flexibility, expected_amount,
                            account_label, category_id, due_day, sort_order, notes, is_active
                        )
                        VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, TRUE)
                        RETURNING id
                        """,
                        (
                            str(item["name"]),
                            str(item["item_kind"]),
                            str(item["cadence"]),
                            str(item["cut_flexibility"]),
                            q2(to_decimal(item["expected_amount"])),
                            str(item["account_label"] or ""),
                            item["category_id"],
                            item["due_day"],
                            int(item["sort_order"] or 100),
                            str(item["notes"] or ""),
                        ),
                    )
                    matched_id = int((await cur.fetchone())["id"])
                    await cur.execute(
                        """
                        UPDATE fin.alternate_budget_items
                        SET source_recurring_bill_id = %s
                        WHERE id = %s
                        """,
                        (matched_id, int(item["id"])),
                    )

                kept_bill_ids.append(matched_id)

            # Deactivate active recurring bills omitted from this alternate
            if kept_bill_ids:
                await cur.execute(
                    """
                    UPDATE fin.recurring_bills
                    SET is_active = FALSE, updated_at = NOW()
                    WHERE is_active = TRUE AND id <> ALL(%s)
                    """,
                    (kept_bill_ids,),
                )
            else:
                await cur.execute(
                    "UPDATE fin.recurring_bills SET is_active = FALSE, updated_at = NOW() WHERE is_active = TRUE"
                )

            # 3. Mark promoted_at on this alternate
            await cur.execute(
                """
                UPDATE fin.alternate_budgets
                SET promoted_at = NOW(), updated_at = NOW()
                WHERE id = %s
                RETURNING *
                """,
                (alt_id,),
            )
            promoted = await cur.fetchone()
        await conn.commit()

    return {
        "ok": True,
        "promoted_alternate": serialize_row(promoted),
        "backup_id": backup_id,
        "backup_name": backup_name,
        "active_bills_count": len(kept_bill_ids),
    }
