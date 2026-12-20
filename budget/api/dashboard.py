"""Dashboard overview API: net worth, known monthly outgoing per account, cash flow, and insights."""

from __future__ import annotations

from decimal import Decimal
from typing import Any

from fastapi import APIRouter, Depends, Query

from budget.api import next_month_start, parse_month, serialize_row, serialize_rows
from budget.auth.deps import get_db, require_user
from budget.auth.sessions import UserContext
from budget.db import DatabasePools
from budget.services.calculators import compute_monthly_outgoing_summary, q2, to_decimal

router = APIRouter(prefix="/api/dashboard", tags=["dashboard"])


def _monthly_income_from_source(row: dict[str, Any]) -> Decimal:
    net = to_decimal(row.get("net_per_paycheck"))
    cadence = str(row.get("pay_cadence") or "semi_monthly")
    if cadence == "semi_monthly":
        return net * Decimal("2")
    if cadence == "biweekly":
        return (net * Decimal("26")) / Decimal("12")
    if cadence == "weekly":
        return (net * Decimal("52")) / Decimal("12")
    if cadence == "monthly":
        return net
    return Decimal("0")


@router.get("")
@router.get("/summary")
async def get_dashboard(
    month: str | None = Query(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    month_start = parse_month(month)
    month_end = next_month_start(month_start)
    month_str = month_start.strftime("%Y-%m")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT id, code, name, account_type, current_balance, is_asset, include_in_net_worth
                FROM fin.accounts
                WHERE is_active = TRUE
                ORDER BY account_type, name
                """
            )
            accounts = await cur.fetchall()

            assets = Decimal("0")
            liabilities = Decimal("0")
            liquid_cash = Decimal("0")
            investments = Decimal("0")
            property_and_vehicles = Decimal("0")
            credit_card_debt = Decimal("0")
            loans_and_mortgage = Decimal("0")
            for a in accounts:
                bal = to_decimal(a["current_balance"])
                atype = a["account_type"]
                if not a["include_in_net_worth"]:
                    continue
                if a["is_asset"]:
                    assets += bal
                    if atype in ("checking", "savings", "cash"):
                        liquid_cash += bal
                    elif atype in ("investment", "retirement"):
                        investments += bal
                    elif atype in ("real_estate", "vehicle"):
                        property_and_vehicles += bal
                else:
                    amt = abs(bal)
                    liabilities += amt
                    if atype == "credit_card":
                        credit_card_debt += amt
                    else:
                        loans_and_mortgage += amt

            await cur.execute(
                """
                SELECT
                    rb.id, rb.name, rb.cadence, rb.expected_amount, rb.due_day,
                    rb.account_id,
                    COALESCE(NULLIF(rb.account_label, ''), a.code, 'Unassigned') AS account_label,
                    COALESCE(occ.expected_amount, rb.expected_amount) AS occ_expected,
                    occ.actual_amount,
                    COALESCE(occ.is_paid, FALSE) AS is_paid
                FROM fin.recurring_bills rb
                LEFT JOIN fin.accounts a ON a.id = rb.account_id
                LEFT JOIN fin.recurring_bill_occurrences occ
                    ON occ.recurring_bill_id = rb.id AND occ.budget_month = %s
                WHERE rb.is_active = TRUE
                ORDER BY rb.sort_order, rb.due_day NULLS LAST, rb.name
                """,
                (month_start,),
            )
            bill_rows = await cur.fetchall()

            monthly_bills_calc = []
            annual_bills_calc = []
            acct_id_by_label: dict[str, int | None] = {}
            paid_count_by_label: dict[str, int] = {}
            total_paid_count = 0
            for b in bill_rows:
                lbl = b["account_label"]
                acct_id_by_label.setdefault(lbl, b["account_id"])
                if b["cadence"] == "monthly":
                    if b["is_paid"]:
                        total_paid_count += 1
                        paid_count_by_label[lbl] = paid_count_by_label.get(lbl, 0) + 1
                    monthly_bills_calc.append(
                        {
                            "account_label": lbl,
                            "expected_amount": b["occ_expected"],
                            "actual_amount": b["actual_amount"],
                            "is_paid": b["is_paid"],
                        }
                    )
                else:
                    mult = {
                        "annual": Decimal("1"),
                        "semi_annual": Decimal("2"),
                        "quarterly": Decimal("4"),
                        "weekly": Decimal("52"),
                    }.get(b["cadence"], Decimal("1"))
                    annual_bills_calc.append(
                        {
                            "account_label": lbl,
                            "expected_amount": to_decimal(b["expected_amount"]) * mult,
                        }
                    )

            outgoing = compute_monthly_outgoing_summary(monthly_bills_calc, annual_bills_calc)
            by_account = [
                {
                    "account_label": item["account_label"],
                    "account_id": acct_id_by_label.get(item["account_label"]),
                    "expected": float(item["expected"]),
                    "paid": float(item["paid"]),
                    "remaining": float(item["remaining"]),
                    "expected_total": float(item["expected"]),
                    "paid_total": float(item["paid"]),
                    "remaining_total": float(item["remaining"]),
                    "bill_count": item["bill_count"],
                    "paid_count": paid_count_by_label.get(item["account_label"], 0),
                }
                for item in outgoing["per_account"]
            ]

            await cur.execute("SELECT * FROM fin.income_sources WHERE is_active = TRUE")
            incomes = await cur.fetchall()
            planned_monthly_income = sum((_monthly_income_from_source(i) for i in incomes), Decimal("0"))
            annual_bonuses = sum((to_decimal(i["annual_bonus"]) for i in incomes), Decimal("0"))

            if planned_monthly_income == 0:
                await cur.execute(
                    """
                    SELECT monthly_net_income, annual_bonuses
                    FROM fin.budget_scenarios
                    WHERE is_baseline = TRUE
                    ORDER BY updated_at DESC LIMIT 1
                    """
                )
                base_sc = await cur.fetchone()
                if base_sc:
                    planned_monthly_income = to_decimal(base_sc["monthly_net_income"])
                    annual_bonuses = to_decimal(base_sc["annual_bonuses"])

            await cur.execute(
                """
                SELECT
                    COALESCE(SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END), 0) AS inflow,
                    COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS spending
                FROM fin.transactions t
                JOIN fin.accounts a ON a.id = t.account_id
                LEFT JOIN fin.categories c ON c.id = t.category_id
                WHERE a.is_active = TRUE
                  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
                  AND t.posted_date >= %s AND t.posted_date < %s
                  AND t.is_transfer = FALSE
                  AND t.is_reimbursement = FALSE
                  AND COALESCE(c.kind, '') <> 'reimbursement'
                """,
                (month_start, month_end),
            )
            cf_row = await cur.fetchone() or {"inflow": 0, "spending": 0}
            actual_inflow = to_decimal(cf_row["inflow"])
            actual_spending = to_decimal(cf_row["spending"])

            await cur.execute(
                """
                SELECT
                    COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS outflow,
                    COALESCE(SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END), 0) AS inflow
                FROM fin.transactions t
                JOIN fin.accounts a ON a.id = t.account_id
                LEFT JOIN fin.categories c ON c.id = t.category_id
                WHERE a.is_active = TRUE
                  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
                  AND t.posted_date >= %s AND t.posted_date < %s
                  AND t.is_transfer = FALSE
                  AND (t.is_reimbursement = TRUE OR COALESCE(c.kind, '') = 'reimbursement')
                """,
                (month_start, month_end),
            )
            reimb_row = await cur.fetchone() or {"outflow": 0, "inflow": 0}
            reimb_outflow = q2(to_decimal(reimb_row["outflow"]))
            reimb_inflow = q2(to_decimal(reimb_row["inflow"]))
            reimbursement_summary = {
                "outflow": float(reimb_outflow),
                "inflow": float(reimb_inflow),
                "net_pending": float(q2(reimb_outflow - reimb_inflow)),
            }

            total_known_monthly = outgoing["total_expected"] + outgoing["annual_monthly_prorated"]
            monthly_extra = q2(planned_monthly_income - total_known_monthly)
            annual_savings_capability = q2(monthly_extra * Decimal("12") + annual_bonuses)

            await cur.execute(
                """
                SELECT
                    c.id AS category_id,
                    c.name,
                    c.group_name,
                    c.kind,
                    c.monthly_target,
                    c.rollover_enabled,
                    c.rollover_balance,
                    c.color,
                    COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS spent,
                    COUNT(t.id) FILTER (WHERE t.amount < 0) AS transaction_count
                FROM fin.categories c
                LEFT JOIN fin.transactions t
                    ON t.category_id = c.id
                    AND t.posted_date >= %s AND t.posted_date < %s
                    AND t.is_transfer = FALSE
                    AND t.is_reimbursement = FALSE
                    AND EXISTS (
                        SELECT 1 FROM fin.accounts a
                        WHERE a.id = t.account_id
                          AND a.is_active = TRUE
                          AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
                    )
                WHERE c.is_active = TRUE AND c.kind IN ('expense', 'debt', 'savings')
                GROUP BY c.id
                ORDER BY spent DESC, c.sort_order, c.name
                """,
                (month_start, month_end),
            )
            raw_cats = await cur.fetchall()
            category_progress = []
            for r in raw_cats:
                target = to_decimal(r["monthly_target"])
                spent = to_decimal(r["spent"])
                rem = q2(target - spent)
                pct = float(q2((spent / target) * Decimal("100"))) if target > 0 else 0.0
                category_progress.append(
                    {
                        "category_id": r["category_id"],
                        "name": r["name"],
                        "category_name": r["name"],
                        "group_name": r["group_name"],
                        "kind": r["kind"],
                        "monthly_target": float(target),
                        "spent": float(spent),
                        "remaining": float(rem),
                        "pct_used": pct,
                        "rollover_enabled": r["rollover_enabled"],
                        "rollover_balance": float(to_decimal(r["rollover_balance"])),
                        "color": r["color"],
                        "transaction_count": int(r["transaction_count"] or 0),
                        "is_uncategorized": False,
                    }
                )

            await cur.execute(
                """
                SELECT
                    COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS spent,
                    COUNT(t.id) FILTER (WHERE t.amount < 0) AS transaction_count
                FROM fin.transactions t
                JOIN fin.accounts a ON a.id = t.account_id
                WHERE a.is_active = TRUE
                  AND a.account_type IN ('checking', 'savings', 'cash', 'credit_card')
                  AND t.category_id IS NULL
                  AND t.posted_date >= %s AND t.posted_date < %s
                  AND t.is_transfer = FALSE
                  AND t.is_reimbursement = FALSE
                """,
                (month_start, month_end),
            )
            uncat = await cur.fetchone()
            if uncat and to_decimal(uncat["spent"]) > 0:
                uncat_spent = to_decimal(uncat["spent"])
                category_progress.append(
                    {
                        "category_id": 0,
                        "name": "Uncategorized",
                        "category_name": "Uncategorized",
                        "group_name": "Needs Review",
                        "kind": "expense",
                        "monthly_target": 0.0,
                        "spent": float(uncat_spent),
                        "remaining": float(-uncat_spent),
                        "pct_used": 0.0,
                        "rollover_enabled": False,
                        "rollover_balance": 0.0,
                        "color": "#64748b",
                        "transaction_count": int(uncat["transaction_count"] or 0),
                        "is_uncategorized": True,
                    }
                )
                category_progress.sort(key=lambda item: (-item["spent"], item["category_name"]))

            await cur.execute(
                """
                SELECT
                    t.id, t.account_id, t.posted_date, t.amount, t.merchant_name, t.description,
                    t.category_id, t.is_pending, t.is_transfer, t.notes, t.source,
                    (t.is_reimbursement OR COALESCE(c.kind, '') = 'reimbursement') AS is_reimbursement,
                    a.code AS account_code, a.name AS account_name, a.account_type,
                    (a.account_type IN ('checking', 'savings', 'cash', 'credit_card')) AS is_cashflow_account,
                    COALESCE(c.name, 'Uncategorized') AS category_name,
                    COALESCE(c.color, '#94a3b8') AS category_color,
                    EXISTS (SELECT 1 FROM fin.receipts r WHERE r.matched_transaction_id = t.id) AS has_receipt,
                    (SELECT r.id FROM fin.receipts r WHERE r.matched_transaction_id = t.id LIMIT 1) AS receipt_id
                FROM fin.transactions t
                JOIN fin.accounts a ON a.id = t.account_id
                LEFT JOIN fin.categories c ON c.id = t.category_id
                WHERE a.is_active = TRUE
                ORDER BY t.posted_date DESC, t.id DESC
                LIMIT 12
                """
            )
            recent_txs = serialize_rows(await cur.fetchall())

            await cur.execute(
                """
                SELECT id, kind, severity, title, body, estimated_monthly_savings, source,
                       is_read, is_dismissed, created_at
                FROM ops.ai_insights
                WHERE is_dismissed = FALSE
                ORDER BY is_read ASC, created_at DESC
                LIMIT 5
                """
            )
            insights = serialize_rows(await cur.fetchall())

            await cur.execute(
                """
                SELECT id, provider, status, accounts_synced, transactions_added, error_message, started_at, finished_at
                FROM ops.sync_runs
                ORDER BY started_at DESC
                LIMIT 1
                """
            )
            last_sync = serialize_row(await cur.fetchone())

    nw_total = float(q2(assets - liabilities))
    assets_f = float(q2(assets))
    liab_f = float(q2(liabilities))
    exp_f = float(outgoing["total_expected"])
    paid_f = float(outgoing["total_paid"])
    rem_f = float(outgoing["total_remaining"])
    ann_mo_f = float(outgoing["annual_monthly_prorated"])

    return {
        "month": month_str,
        "net_worth": {
            "total": nw_total,
            "net_worth": nw_total,
            "assets": assets_f,
            "total_assets": assets_f,
            "liabilities": liab_f,
            "total_liabilities": liab_f,
            "liquid_cash": float(q2(liquid_cash)),
            "investments": float(q2(investments)),
            "property_and_vehicles": float(q2(property_and_vehicles)),
            "credit_card_debt": float(q2(credit_card_debt)),
            "loans_and_mortgage": float(q2(loans_and_mortgage)),
        },
        "monthly_outgoing": {
            "total_expected": exp_f,
            "total_paid": paid_f,
            "total_remaining": rem_f,
            "annual_total": float(outgoing["annual_total"]),
            "annual_sinking_monthly": ann_mo_f,
            "by_account": by_account,
        },
        "monthly_bills": {
            "expected_total": exp_f,
            "paid_total": paid_f,
            "remaining_total": rem_f,
            "annual_prorated_monthly": ann_mo_f,
            "bill_count": len(monthly_bills_calc),
            "paid_count": total_paid_count,
        },
        "account_matrix": by_account,
        "cash_flow": {
            "planned_monthly_income": float(q2(planned_monthly_income)),
            "actual_month_inflow": float(q2(actual_inflow)),
            "actual_month_spending": float(q2(actual_spending)),
            "monthly_extra": float(monthly_extra),
            "annual_bonuses": float(q2(annual_bonuses)),
            "annual_savings_capability": float(annual_savings_capability),
        },
        "cashflow": {
            "monthly_net_income": float(q2(planned_monthly_income)),
            "actual_inflow": float(q2(actual_inflow)),
            "actual_spending": float(q2(actual_spending)),
            "monthly_extra": float(monthly_extra),
            "annual_savings_capability": float(annual_savings_capability),
        },
        "reimbursement_summary": reimbursement_summary,
        "category_spending": category_progress,
        "category_progress": category_progress,
        "recent_transactions": recent_txs,
        "unread_insights": insights,
        "insights": insights,
        "last_sync": last_sync,
    }
