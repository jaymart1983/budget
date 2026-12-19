"""Exact Decimal financial calculators for retirement, mortgage, debt payoff, gas, and bills."""

from __future__ import annotations

from calendar import monthrange
from datetime import date
from decimal import ROUND_HALF_UP, Decimal, InvalidOperation
from typing import Any

CENT = Decimal("0.01")
ZERO = Decimal("0")
TWELVE = Decimal("12")
ONE = Decimal("1")
HUNDRED = Decimal("100")


def to_decimal(value: Decimal | int | float | str | None, default: Decimal = ZERO) -> Decimal:
    """Safely convert numeric or string input to an exact Decimal."""
    if value is None:
        return default
    if isinstance(value, Decimal):
        return value
    if isinstance(value, bool):
        return default
    if isinstance(value, int):
        return Decimal(value)
    if isinstance(value, float):
        return Decimal(str(value))
    raw = str(value).strip()
    if not raw:
        return default
    cleaned = raw.replace("$", "").replace(",", "").replace(" ", "")
    if cleaned.startswith("(") and cleaned.endswith(")"):
        cleaned = "-" + cleaned[1:-1]
    try:
        return Decimal(cleaned)
    except InvalidOperation:
        return default


def q2(value: Decimal) -> Decimal:
    """Quantize a Decimal to two decimal places using standard half-up rounding."""
    return value.quantize(CENT, rounding=ROUND_HALF_UP)


def _normalize_rate(rate: Decimal | int | float | str) -> Decimal:
    """Normalize an annual rate given as either decimal (0.065) or percentage (6.5)."""
    dec = to_decimal(rate)
    if dec > ONE:
        return dec / HUNDRED
    return dec


def _add_months(start: date, months: int) -> date:
    """Add a whole number of calendar months to a date, clamping day to month end."""
    total_months = (start.year * 12 + (start.month - 1)) + months
    year, zero_month = divmod(total_months, 12)
    month = zero_month + 1
    day = min(start.day, monthrange(year, month)[1])
    return date(year, month, day)


def calculate_retirement_projection(
    current_balance: Decimal | int | float | str,
    contrib_per_period: Decimal | int | float | str,
    periods_per_year: int,
    years: int,
    annual_return_rate: Decimal | int | float | str,
    safe_withdrawal_rate: Decimal | int | float | str = Decimal("0.04"),
) -> dict[str, Any]:
    """Project retirement future value matching Excel ``-FV(rate, nper, pmt, pv)`` math.

    Uses ordinary annuity (end-of-period contribution) compounding across
    ``years * periods_per_year`` periods with exact ``Decimal`` arithmetic.
    """
    pv = to_decimal(current_balance)
    pmt = to_decimal(contrib_per_period)
    ppy = max(1, int(periods_per_year))
    yrs = max(0, int(years))
    ann_rate = _normalize_rate(annual_return_rate)
    swr = _normalize_rate(safe_withdrawal_rate)

    period_rate = ann_rate / Decimal(ppy)

    def _fv_after_years(num_years: int) -> tuple[Decimal, Decimal]:
        n = num_years * ppy
        total_contrib = pmt * Decimal(n)
        if n == 0:
            return pv, ZERO
        if period_rate == ZERO:
            return pv + total_contrib, total_contrib
        growth_factor = (ONE + period_rate) ** n
        fv_val = pv * growth_factor + pmt * ((growth_factor - ONE) / period_rate)
        return fv_val, total_contrib

    yearly_curve: list[dict[str, Any]] = []
    for yr in range(0, yrs + 1):
        bal, contrib_cum = _fv_after_years(yr)
        bal_q = q2(bal)
        contrib_q = q2(contrib_cum)
        growth_q = q2(bal - pv - contrib_cum)
        ann_wd = q2(bal * swr)
        mon_wd = q2(ann_wd / TWELVE)
        yearly_curve.append(
            {
                "year": yr,
                "balance": bal_q,
                "total_contributions": contrib_q,
                "total_growth": growth_q,
                "annual_withdrawal": ann_wd,
                "monthly_withdrawal": mon_wd,
            }
        )

    final_fv_raw, final_contrib_raw = _fv_after_years(yrs)
    future_value = q2(final_fv_raw)
    total_contributions = q2(final_contrib_raw)
    total_growth = q2(final_fv_raw - pv - final_contrib_raw)
    annual_withdrawal = q2(final_fv_raw * swr)
    monthly_withdrawal = q2(annual_withdrawal / TWELVE)

    return {
        "current_balance": q2(pv),
        "contrib_per_period": q2(pmt),
        "periods_per_year": ppy,
        "years": yrs,
        "annual_return_rate": ann_rate,
        "safe_withdrawal_rate": swr,
        "total_contributions": total_contributions,
        "total_growth": total_growth,
        "future_value": future_value,
        "annual_withdrawal": annual_withdrawal,
        "monthly_withdrawal": monthly_withdrawal,
        "yearly_curve": yearly_curve,
    }


def _simulate_mortgage_remaining(
    starting_balance: Decimal,
    monthly_rate: Decimal,
    monthly_pi: Decimal,
    monthly_escrow: Decimal,
    extra_monthly_principal: Decimal,
    start_payment_num: int,
    start_date: date,
    max_months: int,
    collect_schedule_months: int = 0,
    monthly_pmi: Decimal = ZERO,
    pmi_drop_balance: Decimal | None = None,
) -> tuple[int, Decimal, Decimal, int | None, list[dict[str, Any]]]:
    """Simulate remaining mortgage payments until payoff, including automatic PMI termination."""
    balance = starting_balance
    total_interest = ZERO
    total_pmi = ZERO
    pmi_drop_month: int | None = None
    months = 0
    schedule: list[dict[str, Any]] = []

    while balance > ZERO and months < max_months:
        months += 1
        pmi_this_month = ZERO
        if monthly_pmi > ZERO:
            if pmi_drop_balance is None or balance > pmi_drop_balance:
                pmi_this_month = monthly_pmi
            elif pmi_drop_month is None:
                pmi_drop_month = months

        interest_paid = q2(balance * monthly_rate) if monthly_rate > ZERO else ZERO
        scheduled_principal = monthly_pi - interest_paid
        if scheduled_principal < ZERO:
            scheduled_principal = ZERO
        if scheduled_principal >= balance:
            principal_paid = balance
            extra_paid = ZERO
            payment_pi = q2(principal_paid + interest_paid)
        else:
            principal_paid = scheduled_principal
            remaining_after_sched = balance - principal_paid
            extra_paid = min(remaining_after_sched, extra_monthly_principal)
            payment_pi = monthly_pi

        total_principal = principal_paid + extra_paid
        balance = q2(balance - total_principal)
        if balance < ZERO:
            balance = ZERO
        total_interest += interest_paid
        total_pmi += pmi_this_month

        if monthly_pmi > ZERO and pmi_drop_balance is not None and pmi_drop_month is None and balance <= pmi_drop_balance:
            pmi_drop_month = months + 1

        if months <= collect_schedule_months:
            schedule.append(
                {
                    "payment_number": start_payment_num + months,
                    "payment_date": _add_months(start_date, months).isoformat(),
                    "payment_pi": q2(payment_pi),
                    "escrow": q2(monthly_escrow),
                    "pmi": q2(pmi_this_month),
                    "extra_principal": q2(extra_paid),
                    "total_payment": q2(payment_pi + monthly_escrow + pmi_this_month + extra_paid),
                    "principal_paid": q2(total_principal),
                    "interest_paid": interest_paid,
                    "ending_balance": balance,
                }
            )

    return months, q2(total_interest), q2(total_pmi), pmi_drop_month, schedule


def calculate_mortgage_amortization(
    principal: Decimal | int | float | str,
    annual_interest_rate: Decimal | int | float | str,
    term_months: int,
    monthly_escrow: Decimal | int | float | str = ZERO,
    extra_monthly_principal: Decimal | int | float | str = ZERO,
    payments_made: int = 0,
    home_price: Decimal | int | float | str | None = None,
    monthly_pmi: Decimal | int | float | str = ZERO,
    pmi_rate_annual: Decimal | int | float | str = ZERO,
) -> dict[str, Any]:
    """Calculate mortgage P&I, Escrow, PMI (with 78% LTV auto-drop), extra-principal savings, and schedule."""
    orig_principal = max(ZERO, to_decimal(principal))
    ann_rate = max(ZERO, _normalize_rate(annual_interest_rate))
    term = max(1, int(term_months))
    escrow = max(ZERO, to_decimal(monthly_escrow))
    extra = max(ZERO, to_decimal(extra_monthly_principal))
    made = max(0, min(int(payments_made), term))
    h_price = max(ZERO, to_decimal(home_price)) if home_price not in (None, "") else ZERO
    explicit_pmi = max(ZERO, to_decimal(monthly_pmi))
    pmi_rate = max(ZERO, _normalize_rate(pmi_rate_annual))
    today = date.today()

    ltv_pct = q2((orig_principal / h_price) * Decimal("100")) if h_price > ZERO else ZERO
    if explicit_pmi > ZERO:
        eff_monthly_pmi = q2(explicit_pmi)
    elif pmi_rate > ZERO and (h_price == ZERO or ltv_pct > Decimal("80")):
        eff_monthly_pmi = q2((orig_principal * pmi_rate) / TWELVE)
    else:
        eff_monthly_pmi = ZERO
    pmi_drop_balance = q2(h_price * Decimal("0.78")) if h_price > ZERO else None

    if orig_principal == ZERO:
        return {
            "principal": ZERO,
            "home_price": q2(h_price),
            "ltv_pct": ZERO,
            "annual_interest_rate": ann_rate,
            "term_months": term,
            "payments_made": made,
            "remaining_balance": ZERO,
            "monthly_pi": ZERO,
            "monthly_escrow": q2(escrow),
            "monthly_pmi": ZERO,
            "total_pmi_paid": ZERO,
            "pmi_drop_month": None,
            "total_monthly_piti": q2(escrow),
            "extra_monthly_principal": q2(extra),
            "total_monthly_payment": q2(escrow),
            "current_principal_portion": ZERO,
            "current_interest_portion": ZERO,
            "baseline_months_remaining": 0,
            "accelerated_months_remaining": 0,
            "months_saved": 0,
            "baseline_total_interest_remaining": ZERO,
            "accelerated_total_interest_remaining": ZERO,
            "interest_saved": ZERO,
            "baseline_payoff_date": today.isoformat(),
            "estimated_payoff_date": today.isoformat(),
            "schedule_next_24_months": [],
        }

    monthly_rate = ann_rate / TWELVE
    if monthly_rate == ZERO:
        monthly_pi = q2(orig_principal / Decimal(term))
    else:
        factor = (ONE + monthly_rate) ** term
        monthly_pi = q2(orig_principal * (monthly_rate * factor) / (factor - ONE))

    current_balance = orig_principal
    for _ in range(made):
        if current_balance <= ZERO:
            break
        interest_step = q2(current_balance * monthly_rate) if monthly_rate > ZERO else ZERO
        principal_step = min(current_balance, max(ZERO, monthly_pi - interest_step))
        current_balance = q2(current_balance - principal_step)

    if current_balance > ZERO:
        current_interest = q2(current_balance * monthly_rate) if monthly_rate > ZERO else ZERO
        current_principal = min(current_balance, max(ZERO, monthly_pi - current_interest))
    else:
        current_interest = ZERO
        current_principal = ZERO

    if pmi_drop_balance is not None and current_balance <= pmi_drop_balance:
        active_pmi_now = ZERO
    else:
        active_pmi_now = eff_monthly_pmi

    max_sim_months = max(term - made + 12, 12)
    baseline_months, baseline_interest, _, _, _ = _simulate_mortgage_remaining(
        starting_balance=current_balance,
        monthly_rate=monthly_rate,
        monthly_pi=monthly_pi,
        monthly_escrow=escrow,
        extra_monthly_principal=ZERO,
        start_payment_num=made,
        start_date=today,
        max_months=max_sim_months,
        collect_schedule_months=0,
        monthly_pmi=eff_monthly_pmi,
        pmi_drop_balance=pmi_drop_balance,
    )

    accel_months, accel_interest, total_pmi_paid, pmi_drop_month, schedule_24 = _simulate_mortgage_remaining(
        starting_balance=current_balance,
        monthly_rate=monthly_rate,
        monthly_pi=monthly_pi,
        monthly_escrow=escrow,
        extra_monthly_principal=extra,
        start_payment_num=made,
        start_date=today,
        max_months=max_sim_months,
        collect_schedule_months=24,
        monthly_pmi=eff_monthly_pmi,
        pmi_drop_balance=pmi_drop_balance,
    )

    months_saved = max(0, baseline_months - accel_months)
    interest_saved = q2(max(ZERO, baseline_interest - accel_interest))
    total_piti = q2(monthly_pi + escrow + active_pmi_now)
    total_monthly_payment = q2(total_piti + extra)

    return {
        "principal": q2(orig_principal),
        "home_price": q2(h_price),
        "ltv_pct": ltv_pct,
        "annual_interest_rate": ann_rate,
        "term_months": term,
        "payments_made": made,
        "remaining_balance": q2(current_balance),
        "monthly_pi": monthly_pi,
        "monthly_escrow": q2(escrow),
        "monthly_pmi": active_pmi_now,
        "total_pmi_paid": total_pmi_paid,
        "pmi_drop_month": pmi_drop_month,
        "total_monthly_piti": total_piti,
        "extra_monthly_principal": q2(extra),
        "total_monthly_payment": total_monthly_payment,
        "current_principal_portion": q2(current_principal),
        "current_interest_portion": current_interest,
        "baseline_months_remaining": baseline_months,
        "accelerated_months_remaining": accel_months,
        "months_saved": months_saved,
        "baseline_total_interest_remaining": baseline_interest,
        "accelerated_total_interest_remaining": accel_interest,
        "interest_saved": interest_saved,
        "baseline_payoff_date": _add_months(today, baseline_months).isoformat(),
        "estimated_payoff_date": _add_months(today, accel_months).isoformat(),
        "schedule_next_24_months": schedule_24,
    }


def _simulate_debt_strategy(
    debts: list[dict[str, Any]],
    extra_monthly_budget: Decimal,
    strategy: str,
    max_months: int = 600,
) -> dict[str, Any]:
    """Run month-by-month debt payoff simulation for avalanche or snowball."""
    active: list[dict[str, Any]] = []
    for idx, d in enumerate(debts):
        bal = abs(to_decimal(d.get("balance", ZERO)))
        if bal <= ZERO:
            continue
        raw_rate = d.get("apr")
        if raw_rate is None:
            raw_rate = d.get("interest_rate", ZERO)
        apr = max(ZERO, _normalize_rate(raw_rate))
        raw_min = d.get("min_payment")
        if raw_min is None:
            raw_min = d.get("minimum_payment", ZERO)
        min_pmt = max(ZERO, to_decimal(raw_min))
        active.append(
            {
                "id": idx,
                "name": str(d.get("name", f"Debt {idx + 1}")),
                "balance": q2(bal),
                "starting_balance": q2(bal),
                "apr": apr,
                "min_payment": q2(min_pmt),
                "interest_paid": ZERO,
                "paid_off_month": None,
            }
        )

    if not active:
        return {
            "strategy": strategy,
            "months_to_debt_free": 0,
            "total_interest_paid": ZERO,
            "total_paid": ZERO,
            "payoff_order": [],
            "monthly_timeline": [],
            "capped": False,
        }

    total_min_commitment = sum((d["min_payment"] for d in active), ZERO)
    total_monthly_budget = total_min_commitment + max(ZERO, extra_monthly_budget)

    month = 0
    total_interest_all = ZERO
    total_paid_all = ZERO
    payoff_order: list[dict[str, Any]] = []
    monthly_timeline: list[dict[str, Any]] = []

    while any(d["balance"] > ZERO for d in active) and month < max_months:
        month += 1
        month_interest = ZERO
        month_payment = ZERO
        month_principal = ZERO
        month_paid_off: list[str] = []

        # 1. Accrue monthly interest on all open debts
        accrued: dict[int, Decimal] = {}
        for d in active:
            if d["balance"] <= ZERO:
                accrued[d["id"]] = ZERO
                continue
            interest = q2(d["balance"] * (d["apr"] / TWELVE)) if d["apr"] > ZERO else ZERO
            accrued[d["id"]] = interest
            d["interest_paid"] = q2(d["interest_paid"] + interest)
            month_interest += interest

        # 2. Pay minimum payments first on all open debts
        budget_remaining = total_monthly_budget
        for d in active:
            if d["balance"] <= ZERO:
                continue
            due_total = q2(d["balance"] + accrued[d["id"]])
            pmt = min(due_total, d["min_payment"], budget_remaining)
            budget_remaining = q2(budget_remaining - pmt)
            month_payment += pmt
            # Apply payment to accrued interest first, remainder to principal
            interest_covered = min(pmt, accrued[d["id"]])
            unpaid_interest = accrued[d["id"]] - interest_covered
            principal_reduction = pmt - interest_covered
            d["balance"] = q2(d["balance"] + unpaid_interest - principal_reduction)
            month_principal += principal_reduction
            if d["balance"] <= ZERO:
                d["balance"] = ZERO
                d["paid_off_month"] = month
                month_paid_off.append(d["name"])
                payoff_order.append(
                    {
                        "name": d["name"],
                        "starting_balance": d["starting_balance"],
                        "apr": d["apr"],
                        "paid_off_month": month,
                        "total_interest_paid": d["interest_paid"],
                    }
                )

        # 3. Direct remaining budget (extra + rollover minimums) by strategy priority
        if budget_remaining > ZERO:
            open_debts = [d for d in active if d["balance"] > ZERO]
            if strategy == "snowball":
                open_debts.sort(key=lambda item: (item["balance"], -item["apr"]))
            else:
                open_debts.sort(key=lambda item: (-item["apr"], item["balance"]))

            for d in open_debts:
                if budget_remaining <= ZERO:
                    break
                extra_pmt = min(d["balance"], budget_remaining)
                d["balance"] = q2(d["balance"] - extra_pmt)
                budget_remaining = q2(budget_remaining - extra_pmt)
                month_payment += extra_pmt
                month_principal += extra_pmt
                if d["balance"] <= ZERO:
                    d["balance"] = ZERO
                    d["paid_off_month"] = month
                    month_paid_off.append(d["name"])
                    payoff_order.append(
                        {
                            "name": d["name"],
                            "starting_balance": d["starting_balance"],
                            "apr": d["apr"],
                            "paid_off_month": month,
                            "total_interest_paid": d["interest_paid"],
                        }
                    )

        total_interest_all += month_interest
        total_paid_all += month_payment
        remaining_total = q2(sum((d["balance"] for d in active), ZERO))
        monthly_timeline.append(
            {
                "month": month,
                "total_remaining_balance": remaining_total,
                "total_payment": q2(month_payment),
                "interest_paid": q2(month_interest),
                "principal_paid": q2(month_principal),
                "debts_paid_off": month_paid_off,
            }
        )

    capped = any(d["balance"] > ZERO for d in active)
    today = date.today()
    for item in payoff_order:
        item["paid_off_date"] = _add_months(today, int(item["paid_off_month"])).isoformat()
    return {
        "strategy": strategy,
        "months_to_debt_free": month,
        "debt_free_date": _add_months(today, month).isoformat(),
        "total_interest_paid": q2(total_interest_all),
        "total_paid": q2(total_paid_all),
        "payoff_order": payoff_order,
        "monthly_timeline": monthly_timeline,
        "capped": capped,
    }


def calculate_debt_payoff(
    debts: list[dict[str, Any]],
    extra_monthly_budget: Decimal | int | float | str,
    strategy: str = "avalanche",
) -> dict[str, Any]:
    """Compare avalanche vs snowball debt payoff strategies with exact monthly timelines."""
    chosen = strategy.strip().lower()
    if chosen not in ("avalanche", "snowball"):
        raise ValueError(f"Unsupported debt payoff strategy: {strategy!r}. Use 'avalanche' or 'snowball'.")

    extra = max(ZERO, to_decimal(extra_monthly_budget))
    avalanche_res = _simulate_debt_strategy(debts, extra, "avalanche")
    snowball_res = _simulate_debt_strategy(debts, extra, "snowball")
    primary = avalanche_res if chosen == "avalanche" else snowball_res

    return {
        **primary,
        "extra_monthly_budget": q2(extra),
        "avalanche_payoff_order": avalanche_res["payoff_order"],
        "snowball_payoff_order": snowball_res["payoff_order"],
        "comparison": {
            "avalanche_months": avalanche_res["months_to_debt_free"],
            "avalanche_debt_free_date": avalanche_res["debt_free_date"],
            "avalanche_interest": avalanche_res["total_interest_paid"],
            "avalanche_total_paid": avalanche_res["total_paid"],
            "avalanche_capped": avalanche_res["capped"],
            "snowball_months": snowball_res["months_to_debt_free"],
            "snowball_debt_free_date": snowball_res["debt_free_date"],
            "snowball_interest": snowball_res["total_interest_paid"],
            "snowball_total_paid": snowball_res["total_paid"],
            "snowball_capped": snowball_res["capped"],
            "interest_saved_by_avalanche": q2(
                snowball_res["total_interest_paid"] - avalanche_res["total_interest_paid"]
            ),
            "months_saved_by_avalanche": (
                snowball_res["months_to_debt_free"] - avalanche_res["months_to_debt_free"]
            ),
        },
    }


def calculate_gas_budget(
    miles_per_month: Decimal | int | float | str,
    mpg: Decimal | int | float | str,
    price_per_gallon: Decimal | int | float | str,
) -> Decimal:
    """Calculate monthly vehicle fuel cost using exact Decimal arithmetic."""
    miles = to_decimal(miles_per_month)
    efficiency = to_decimal(mpg)
    price = to_decimal(price_per_gallon)
    if efficiency <= ZERO:
        raise ValueError("mpg must be greater than zero.")
    if miles <= ZERO or price <= ZERO:
        return Decimal("0.00")
    return q2((miles / efficiency) * price)


def compute_monthly_outgoing_summary(
    monthly_bills: list[dict[str, Any]],
    annual_bills: list[dict[str, Any]],
) -> dict[str, Any]:
    """Compute monthly outgoing totals, paid/remaining breakdown, per-account sums, and annual proration."""
    total_expected = ZERO
    total_paid = ZERO
    total_remaining = ZERO
    monthly_count = 0
    monthly_paid_count = 0

    per_account_map: dict[str, dict[str, Any]] = {}

    for bill in monthly_bills:
        if bill.get("is_active") is False:
            continue
        monthly_count += 1
        expected = to_decimal(bill.get("expected_amount", bill.get("amount", ZERO)))
        is_paid = bool(bill.get("is_paid", False))
        actual_raw = bill.get("actual_amount")
        paid_amt = to_decimal(actual_raw, expected) if is_paid else ZERO
        remaining_amt = ZERO if is_paid else expected

        if is_paid:
            monthly_paid_count += 1

        total_expected += expected
        total_paid += paid_amt
        total_remaining += remaining_amt

        label = str(bill.get("account_label") or bill.get("account_code") or "Unassigned").strip()
        if not label:
            label = "Unassigned"

        bucket = per_account_map.setdefault(
            label,
            {
                "account_label": label,
                "expected": ZERO,
                "paid": ZERO,
                "remaining": ZERO,
                "bill_count": 0,
            },
        )
        bucket["expected"] += expected
        bucket["paid"] += paid_amt
        bucket["remaining"] += remaining_amt
        bucket["bill_count"] += 1

    per_account = [
        {
            "account_label": item["account_label"],
            "expected": q2(item["expected"]),
            "paid": q2(item["paid"]),
            "remaining": q2(item["remaining"]),
            "bill_count": item["bill_count"],
        }
        for item in sorted(per_account_map.values(), key=lambda x: x["account_label"].lower())
    ]

    annual_total = ZERO
    annual_paid = ZERO
    annual_remaining = ZERO
    annual_count = 0
    for bill in annual_bills:
        if bill.get("is_active") is False:
            continue
        annual_count += 1
        expected = to_decimal(bill.get("expected_amount", bill.get("amount", ZERO)))
        is_paid = bool(bill.get("is_paid", False))
        actual_raw = bill.get("actual_amount")
        paid_amt = to_decimal(actual_raw, expected) if is_paid else ZERO
        annual_total += expected
        annual_paid += paid_amt
        if not is_paid:
            annual_remaining += expected

    annual_monthly_prorated = q2(annual_total / TWELVE)

    return {
        "total_expected": q2(total_expected),
        "total_paid": q2(total_paid),
        "total_remaining": q2(total_remaining),
        "monthly_bill_count": monthly_count,
        "monthly_paid_count": monthly_paid_count,
        "per_account": per_account,
        "annual_total": q2(annual_total),
        "annual_paid": q2(annual_paid),
        "annual_remaining": q2(annual_remaining),
        "annual_monthly_prorated": annual_monthly_prorated,
        "annual_bill_count": annual_count,
        "combined_monthly_obligation": q2(total_expected + annual_monthly_prorated),
    }
