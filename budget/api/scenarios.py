"""What-If budget scenarios, income sources, and 401(k) / mortgage / debt calculators API."""

from __future__ import annotations

from decimal import Decimal
from typing import Any

from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel, Field

from budget.api import serialize_row, serialize_rows, serialize_value
from budget.auth.deps import get_db, require_user
from budget.auth.sessions import UserContext
from budget.db import DatabasePools
from budget.services.calculators import (
    calculate_debt_payoff,
    calculate_gas_budget,
    calculate_mortgage_amortization,
    calculate_retirement_projection,
    q2,
    to_decimal,
)

router = APIRouter(tags=["scenarios"])


class ScenarioItemIn(BaseModel):
    name: str = Field(min_length=1, max_length=140)
    cadence: str = "monthly"
    amount: Decimal = Decimal("0")
    account_label: str = ""
    category_name: str = ""
    notes: str = ""


class ScenarioCreate(BaseModel):
    name: str = Field(min_length=1, max_length=120)
    description: str = ""
    is_baseline: bool = False
    clone_from_id: int | None = None
    monthly_net_income: Decimal = Decimal("0")
    annual_bonuses: Decimal = Decimal("0")
    personal_draws_monthly: Decimal = Decimal("0")
    retirement_current_balance: Decimal = Decimal("0")
    retirement_monthly_contrib: Decimal = Decimal("0")
    retirement_years: int = 20
    retirement_return_rate: Decimal = Decimal("0.08")
    safe_withdrawal_rate: Decimal = Decimal("0.04")
    gas_miles_per_month: Decimal = Decimal("1000")
    gas_mpg: Decimal = Decimal("20")
    gas_price_per_gallon: Decimal = Decimal("3.75")
    items: list[ScenarioItemIn] = Field(default_factory=list)


class ScenarioUpdate(BaseModel):
    name: str | None = None
    description: str | None = None
    is_baseline: bool | None = None
    monthly_net_income: Decimal | None = None
    annual_bonuses: Decimal | None = None
    personal_draws_monthly: Decimal | None = None
    retirement_current_balance: Decimal | None = None
    retirement_monthly_contrib: Decimal | None = None
    retirement_years: int | None = None
    retirement_return_rate: Decimal | None = None
    safe_withdrawal_rate: Decimal | None = None
    gas_miles_per_month: Decimal | None = None
    gas_mpg: Decimal | None = None
    gas_price_per_gallon: Decimal | None = None
    items: list[ScenarioItemIn] | None = None


class IncomeCreate(BaseModel):
    earner_name: str = Field(min_length=1, max_length=80)
    source_name: str = Field(min_length=1, max_length=120)
    pay_cadence: str = "semi_monthly"
    net_per_paycheck: Decimal = Decimal("0")
    gross_annual: Decimal | None = None
    annual_bonus: Decimal = Decimal("0")
    retirement_contrib_per_paycheck: Decimal = Decimal("0")
    employer_match_per_paycheck: Decimal = Decimal("0")
    notes: str = ""


class RetirementCalcRequest(BaseModel):
    current_balance: Decimal = Decimal("100000")
    contrib_per_period: Decimal = Decimal("1000")
    periods_per_year: int = 24
    years: int = 20
    annual_return_rate: Decimal = Decimal("0.08")
    safe_withdrawal_rate: Decimal = Decimal("0.04")


class MortgageCalcRequest(BaseModel):
    principal: Decimal
    annual_interest_rate: Decimal
    term_months: int = 360
    monthly_escrow: Decimal = Decimal("0")
    extra_monthly_principal: Decimal = Decimal("0")
    payments_made: int = 0
    home_price: Decimal | None = None
    monthly_pmi: Decimal = Decimal("0")
    pmi_rate_annual: Decimal = Decimal("0")


class DebtEntryIn(BaseModel):
    name: str
    balance: Decimal
    apr: Decimal
    min_payment: Decimal


class DebtPayoffCalcRequest(BaseModel):
    debts: list[DebtEntryIn]
    extra_monthly_budget: Decimal = Decimal("0")
    strategy: str = "avalanche"


def _compute_scenario_metrics(sc: dict[str, Any], items: list[dict[str, Any]]) -> dict[str, Any]:
    monthly_bills = sum((to_decimal(i["amount"]) for i in items if i["cadence"] == "monthly"), Decimal("0"))
    annual_bills = sum((to_decimal(i["amount"]) for i in items if i["cadence"] == "annual"), Decimal("0"))
    annual_monthly = q2(annual_bills / Decimal("12"))
    total_outgoing = q2(monthly_bills + annual_monthly)
    income = to_decimal(sc["monthly_net_income"])
    draws = to_decimal(sc["personal_draws_monthly"])
    disposable = q2(income - total_outgoing)
    monthly_extra = q2(disposable - draws)
    annual_cap = q2(monthly_extra * Decimal("12") + to_decimal(sc["annual_bonuses"]))
    ret_proj = calculate_retirement_projection(
        current_balance=to_decimal(sc["retirement_current_balance"]),
        contrib_per_period=to_decimal(sc["retirement_monthly_contrib"]),
        periods_per_year=12,
        years=int(sc["retirement_years"]),
        annual_return_rate=to_decimal(sc["retirement_return_rate"]),
        safe_withdrawal_rate=to_decimal(sc["safe_withdrawal_rate"]),
    )
    gas_est = calculate_gas_budget(
        to_decimal(sc["gas_miles_per_month"]),
        to_decimal(sc["gas_mpg"]),
        to_decimal(sc["gas_price_per_gallon"]),
    )
    return {
        "monthly_bills_total": float(q2(monthly_bills)),
        "annual_bills_total": float(q2(annual_bills)),
        "annual_monthly_prorated": float(annual_monthly),
        "total_monthly_outgoing": float(total_outgoing),
        "disposable_monthly": float(disposable),
        "monthly_extra": float(monthly_extra),
        "annual_savings_capability": float(annual_cap),
        "estimated_monthly_gas": float(gas_est),
        "retirement_future_value": float(ret_proj["future_value"]),
        "retirement_monthly_swr": float(ret_proj["monthly_withdrawal"]),
    }


@router.get("/api/scenarios")
async def list_scenarios(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.budget_scenarios ORDER BY is_baseline DESC, updated_at DESC")
            raw_scenarios = await cur.fetchall()
            scenarios = []
            for sc in raw_scenarios:
                await cur.execute(
                    "SELECT * FROM fin.scenario_items WHERE scenario_id = %s ORDER BY cadence DESC, id ASC",
                    (sc["id"],),
                )
                items = await cur.fetchall()
                s_dict = serialize_row(sc) or {}
                s_dict["items"] = serialize_rows(items)
                m = _compute_scenario_metrics(sc, items)
                s_dict["metrics"] = m
                s_dict["computed"] = {
                    "monthly_outgoing": m["monthly_bills_total"],
                    "annual_prorated_monthly": m["annual_monthly_prorated"],
                    "gas_monthly": m["estimated_monthly_gas"],
                    "monthly_extra": m["monthly_extra"],
                    "annual_savings_capability": m["annual_savings_capability"],
                    "retirement_future_value": m["retirement_future_value"],
                    "retirement_monthly_swr": m["retirement_monthly_swr"],
                }
                scenarios.append(s_dict)

            await cur.execute(
                "SELECT * FROM fin.income_sources WHERE is_active = TRUE ORDER BY earner_name, id"
            )
            incomes = serialize_rows(await cur.fetchall())

    return {"items": scenarios, "scenarios": scenarios, "income_sources": incomes}


@router.post("/api/scenarios", status_code=201)
async def create_scenario(
    body: ScenarioCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            items_to_insert = list(body.items)
            sc_data = body.model_dump(exclude={"clone_from_id", "items"})

            if body.clone_from_id is not None:
                await cur.execute("SELECT * FROM fin.budget_scenarios WHERE id = %s", (body.clone_from_id,))
                src = await cur.fetchone()
                if not src:
                    raise HTTPException(status_code=404, detail="Source scenario not found")
                for col in (
                    "monthly_net_income",
                    "annual_bonuses",
                    "personal_draws_monthly",
                    "retirement_current_balance",
                    "retirement_monthly_contrib",
                    "retirement_years",
                    "retirement_return_rate",
                    "safe_withdrawal_rate",
                    "gas_miles_per_month",
                    "gas_mpg",
                    "gas_price_per_gallon",
                ):
                    if sc_data[col] == ScenarioCreate.model_fields[col].default:
                        sc_data[col] = src[col]
                if not items_to_insert:
                    await cur.execute(
                        "SELECT * FROM fin.scenario_items WHERE scenario_id = %s", (body.clone_from_id,)
                    )
                    items_to_insert = [
                        ScenarioItemIn(
                            name=r["name"],
                            cadence=r["cadence"],
                            amount=r["amount"],
                            account_label=r["account_label"],
                            category_name=r["category_name"],
                            notes=r["notes"],
                        )
                        for r in await cur.fetchall()
                    ]

            if sc_data["is_baseline"]:
                await cur.execute(
                    "UPDATE fin.budget_scenarios SET is_baseline = FALSE WHERE is_baseline = TRUE"
                )

            await cur.execute(
                """
                INSERT INTO fin.budget_scenarios (
                    name, description, is_baseline, monthly_net_income, annual_bonuses,
                    personal_draws_monthly, retirement_current_balance, retirement_monthly_contrib,
                    retirement_years, retirement_return_rate, safe_withdrawal_rate,
                    gas_miles_per_month, gas_mpg, gas_price_per_gallon
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    sc_data["name"].strip(),
                    sc_data["description"].strip(),
                    sc_data["is_baseline"],
                    sc_data["monthly_net_income"],
                    sc_data["annual_bonuses"],
                    sc_data["personal_draws_monthly"],
                    sc_data["retirement_current_balance"],
                    sc_data["retirement_monthly_contrib"],
                    sc_data["retirement_years"],
                    sc_data["retirement_return_rate"],
                    sc_data["safe_withdrawal_rate"],
                    sc_data["gas_miles_per_month"],
                    sc_data["gas_mpg"],
                    sc_data["gas_price_per_gallon"],
                ),
            )
            sc = await cur.fetchone()
            saved_items = []
            for it in items_to_insert:
                await cur.execute(
                    """
                    INSERT INTO fin.scenario_items (scenario_id, name, cadence, amount, account_label, category_name, notes)
                    VALUES (%s, %s, %s, %s, %s, %s, %s)
                    RETURNING *
                    """,
                    (
                        sc["id"],
                        it.name.strip(),
                        it.cadence,
                        it.amount,
                        it.account_label,
                        it.category_name,
                        it.notes,
                    ),
                )
                saved_items.append(await cur.fetchone())
        await conn.commit()

    out = serialize_row(sc) or {}
    out["items"] = serialize_rows(saved_items)
    out["metrics"] = _compute_scenario_metrics(sc, saved_items)
    return {"scenario": out}


@router.patch("/api/scenarios/{scenario_id}")
async def update_scenario(
    scenario_id: int,
    body: ScenarioUpdate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_none=True, exclude={"items"})
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            if updates.get("is_baseline"):
                await cur.execute(
                    "UPDATE fin.budget_scenarios SET is_baseline = FALSE WHERE is_baseline = TRUE"
                )
            if updates:
                clauses = [f"{col} = %s" for col in updates]
                clauses.append("updated_at = NOW()")
                await cur.execute(
                    f"UPDATE fin.budget_scenarios SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                    list(updates.values()) + [scenario_id],
                )
                sc = await cur.fetchone()
            else:
                await cur.execute("SELECT * FROM fin.budget_scenarios WHERE id = %s", (scenario_id,))
                sc = await cur.fetchone()
            if not sc:
                raise HTTPException(status_code=404, detail="Scenario not found")

            if body.items is not None:
                await cur.execute("DELETE FROM fin.scenario_items WHERE scenario_id = %s", (scenario_id,))
                for it in body.items:
                    await cur.execute(
                        """
                        INSERT INTO fin.scenario_items (scenario_id, name, cadence, amount, account_label, category_name, notes)
                        VALUES (%s, %s, %s, %s, %s, %s, %s)
                        """,
                        (
                            scenario_id,
                            it.name.strip(),
                            it.cadence,
                            it.amount,
                            it.account_label,
                            it.category_name,
                            it.notes,
                        ),
                    )
            await cur.execute(
                "SELECT * FROM fin.scenario_items WHERE scenario_id = %s ORDER BY id", (scenario_id,)
            )
            items = await cur.fetchall()
        await conn.commit()
    out = serialize_row(sc) or {}
    out["items"] = serialize_rows(items)
    out["metrics"] = _compute_scenario_metrics(sc, items)
    return {"scenario": out}


@router.delete("/api/scenarios/{scenario_id}")
async def delete_scenario(
    scenario_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM fin.budget_scenarios WHERE id = %s RETURNING id", (scenario_id,))
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Scenario not found")
        await conn.commit()
    return {"ok": True}


@router.post("/api/incomes", status_code=201)
async def create_income(
    body: IncomeCreate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO fin.income_sources (
                    earner_name, source_name, pay_cadence, net_per_paycheck, gross_annual,
                    annual_bonus, retirement_contrib_per_paycheck, employer_match_per_paycheck, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s)
                RETURNING *
                """,
                (
                    body.earner_name.strip(),
                    body.source_name.strip(),
                    body.pay_cadence,
                    body.net_per_paycheck,
                    body.gross_annual,
                    body.annual_bonus,
                    body.retirement_contrib_per_paycheck,
                    body.employer_match_per_paycheck,
                    body.notes.strip(),
                ),
            )
            inc = await cur.fetchone()
        await conn.commit()
    return {"income": serialize_row(inc)}


@router.delete("/api/incomes/{income_id}")
async def delete_income(
    income_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "UPDATE fin.income_sources SET is_active = FALSE WHERE id = %s RETURNING id", (income_id,)
            )
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Income source not found")
        await conn.commit()
    return {"ok": True}


@router.post("/api/calculators/retirement")
async def calc_retirement(
    body: RetirementCalcRequest,
    _user: UserContext = Depends(require_user),
) -> dict[str, Any]:
    return serialize_value(
        calculate_retirement_projection(
            current_balance=body.current_balance,
            contrib_per_period=body.contrib_per_period,
            periods_per_year=body.periods_per_year,
            years=body.years,
            annual_return_rate=body.annual_return_rate,
            safe_withdrawal_rate=body.safe_withdrawal_rate,
        )
    )


_MORTGAGE_RATE_CACHE: dict[str, Any] = {"fetched_at": 0.0, "data": None}
_FREDDIE_MAC_PMMS_URL = "https://www.freddiemac.com/pmms/docs/PMMS_history.csv"


@router.get("/api/calculators/mortgage-rates")
async def get_current_mortgage_rates(
    _user: UserContext = Depends(require_user),
) -> dict[str, Any]:
    """Fetch official weekly US average 30-Yr & 15-Yr Fixed rates from Freddie Mac PMMS (6h cache)."""
    import csv
    import io
    import time

    import httpx

    now = time.monotonic()
    if _MORTGAGE_RATE_CACHE["data"] is not None and (now - float(_MORTGAGE_RATE_CACHE["fetched_at"])) < 21600:
        return _MORTGAGE_RATE_CACHE["data"]

    try:
        async with httpx.AsyncClient(timeout=10.0, follow_redirects=True) as client:
            resp = await client.get(_FREDDIE_MAC_PMMS_URL, headers={"User-Agent": "Mozilla/5.0"})
            resp.raise_for_status()
        lines = [ln for ln in resp.text.splitlines() if ln.strip()]
        if len(lines) < 2:
            raise ValueError("Empty PMMS CSV")
        # Parse last non-empty row with a valid 30-year rate
        reader = csv.reader(io.StringIO("\n".join(lines[-20:])))
        latest_date = ""
        rate_30 = None
        rate_15 = None
        for row in reader:
            if len(row) >= 4 and row[1].strip():
                try:
                    r30 = float(row[1].strip())
                    r15 = float(row[3].strip()) if row[3].strip() else None
                    latest_date = row[0].strip()
                    rate_30 = r30
                    rate_15 = r15
                except ValueError:
                    continue
        if rate_30 is None:
            raise ValueError("No valid PMMS rate found")
        payload = {
            "source": "Freddie Mac PMMS",
            "as_of_date": latest_date,
            "rate_30yr_pct": rate_30,
            "rate_15yr_pct": rate_15,
            "live": True,
        }
        _MORTGAGE_RATE_CACHE["fetched_at"] = now
        _MORTGAGE_RATE_CACHE["data"] = payload
        return payload
    except Exception:  # noqa: BLE001
        if _MORTGAGE_RATE_CACHE["data"] is not None:
            return _MORTGAGE_RATE_CACHE["data"]
        return {
            "source": "Fallback estimate (Freddie Mac feed unavailable)",
            "as_of_date": "",
            "rate_30yr_pct": 6.85,
            "rate_15yr_pct": 6.15,
            "live": False,
        }


@router.post("/api/calculators/mortgage")
async def calc_mortgage(
    body: MortgageCalcRequest,
    _user: UserContext = Depends(require_user),
) -> dict[str, Any]:
    return serialize_value(
        calculate_mortgage_amortization(
            principal=body.principal,
            annual_interest_rate=body.annual_interest_rate,
            term_months=body.term_months,
            monthly_escrow=body.monthly_escrow,
            extra_monthly_principal=body.extra_monthly_principal,
            payments_made=body.payments_made,
            home_price=body.home_price,
            monthly_pmi=body.monthly_pmi,
            pmi_rate_annual=body.pmi_rate_annual,
        )
    )


@router.post("/api/calculators/debt-payoff")
async def calc_debt_payoff(
    body: DebtPayoffCalcRequest,
    _user: UserContext = Depends(require_user),
) -> dict[str, Any]:
    return serialize_value(
        calculate_debt_payoff(
            debts=[d.model_dump() for d in body.debts],
            extra_monthly_budget=body.extra_monthly_budget,
            strategy=body.strategy,
        )
    )
