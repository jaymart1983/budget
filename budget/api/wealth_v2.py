"""V2 Wealth API: Physical Asset Valuations (VIN + Gemini), Auto-Amortizing Debts, and Retirement Planner."""

from __future__ import annotations

import re
from datetime import date
from decimal import Decimal
from typing import Any

import httpx
from fastapi import APIRouter, Depends, HTTPException
from psycopg.types.json import Jsonb
from pydantic import BaseModel, Field

from budget.api import serialize_row, serialize_rows, serialize_value
from budget.auth.deps import get_db, get_settings, require_user
from budget.auth.sessions import UserContext
from budget.config import Settings
from budget.db import DatabasePools
from budget.services.calculators import calculate_retirement_projection, q2, to_decimal
from budget.services.reconciler import auto_amortize_debts

router = APIRouter(tags=["wealth_v2"])

ZERO = Decimal("0")
ONE = Decimal("1")
TWELVE = Decimal("12")
HUNDRED = Decimal("100")

VALID_ASSET_CLASSES = frozenset({"real_estate", "vehicle", "rv_trailer", "other"})
VALID_TAX_INTEREST_CATS = frozenset({"none", "mortgage_1098", "student_loan_1098e", "heloc"})
_VIN_RE = re.compile(r"^[A-HJ-NPR-Z0-9]{11,17}$")


# ---------------------------------------------------------------------------
# Pydantic schemas
# ---------------------------------------------------------------------------


class AssetProfileUpsert(BaseModel):
    asset_class: str = "other"
    address: str = ""
    zip_code: str = ""
    bedrooms: int | None = None
    bathrooms: Decimal | None = None
    sqft: int | None = None
    vin: str = ""
    year: int | None = None
    make: str = ""
    model: str = ""
    trim: str = ""
    mileage: int | None = None
    condition: str = "good"
    auto_valuate: bool = True
    notes: str = ""


class DecodeVinRequest(BaseModel):
    vin: str = Field(min_length=8, max_length=24)


class DebtProfileUpsert(BaseModel):
    apr: Decimal = Decimal("0")
    scheduled_payment: Decimal = Decimal("0")
    escrow_monthly: Decimal = Decimal("0")
    pmi_monthly: Decimal = Decimal("0")
    escrow_balance: Decimal | None = None
    property_tax_monthly: Decimal = Decimal("0")
    insurance_monthly: Decimal = Decimal("0")
    payoff_date: date | None = None
    payment_match_pattern: str = ""
    auto_amortize: bool = False
    tax_interest_category: str = "none"
    notes: str = ""


class DebtReconcileRequest(BaseModel):
    new_balance: Decimal
    reconcile_date: date | None = None
    notes: str = ""


class RetirementPlanUpdate(BaseModel):
    name: str | None = Field(default=None, min_length=1, max_length=140)
    target_retirement_date: date | None = None
    current_age: int | None = Field(default=None, ge=18, le=100)
    spouse_age: int | None = Field(default=None, ge=18, le=100)
    monthly_contribution_override: Decimal | None = None
    expected_annual_return: Decimal | None = None
    inflation_rate: Decimal | None = None
    safe_withdrawal_rate: Decimal | None = None
    target_monthly_income_today: Decimal | None = None
    ss_earner1_monthly: Decimal | None = None
    ss_earner1_claim_age: int | None = Field(default=None, ge=62, le=70)
    ss_earner2_monthly: Decimal | None = None
    ss_earner2_claim_age: int | None = Field(default=None, ge=62, le=70)
    real_estate_investments: list[dict[str, Any]] | None = None
    goal_statement: str | None = None


# ---------------------------------------------------------------------------
# Internal helpers
# ---------------------------------------------------------------------------


def _normalize_rate(raw: Any, default: Decimal = ZERO) -> Decimal:
    dec = to_decimal(raw, default)
    if dec > ONE:
        return dec / HUNDRED
    return max(ZERO, dec)


def _paychecks_per_month(cadence: str) -> Decimal:
    if cadence == "semi_monthly":
        return Decimal("2")
    if cadence == "biweekly":
        return Decimal("26") / TWELVE
    if cadence == "weekly":
        return Decimal("52") / TWELVE
    if cadence == "monthly":
        return ONE
    return ZERO


def _ss_claim_multiplier(claim_age: int) -> Decimal:
    """Scale FRA (67) Social Security benefit: 62 -> 70%, 67 -> 100%, 70 -> 124% (linear interpolation)."""
    age = max(62, min(70, int(claim_age)))
    if age <= 67:
        return Decimal("0.70") + (Decimal(age - 62) * Decimal("0.30") / Decimal("5"))
    return Decimal("1.00") + (Decimal(age - 67) * Decimal("0.24") / Decimal("3"))


def _project_real_estate_at_year(
    properties: list[dict[str, Any]],
    year_offset: int,
) -> tuple[Decimal, Decimal]:
    """Return (projected_equity_nominal, monthly_net_cashflow_real) across configured properties."""
    total_equity = ZERO
    total_monthly_cf = ZERO
    for prop in properties:
        if not isinstance(prop, dict):
            continue
        cur_val = max(ZERO, to_decimal(prop.get("current_value", prop.get("equity", ZERO))))
        mortgage = max(ZERO, to_decimal(prop.get("mortgage_balance", ZERO)))
        appr = _normalize_rate(prop.get("annual_appreciation", Decimal("0.03")), Decimal("0.03"))
        monthly_cf = to_decimal(prop.get("monthly_net_cashflow", prop.get("monthly_income", ZERO)))
        total_monthly_cf += monthly_cf

        grown_val = cur_val * ((ONE + appr) ** year_offset)
        years_left = prop.get("mortgage_years_remaining")
        if mortgage > ZERO and years_left is not None:
            yl = max(1, int(to_decimal(years_left, ONE)))
            rem_ratio = max(ZERO, Decimal(yl - year_offset) / Decimal(yl))
            rem_mortgage = mortgage * rem_ratio
        else:
            rem_mortgage = mortgage

        equity = max(ZERO, grown_val - rem_mortgage)
        total_equity += equity
    return q2(total_equity), q2(total_monthly_cf)


# ---------------------------------------------------------------------------
# 1. Assets & Physical Asset Valuations
# ---------------------------------------------------------------------------


@router.get("/api/wealth/assets")
async def list_wealth_assets(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT a.*, COALESCE(i.name, 'Manual') AS institution_name
                FROM fin.accounts a
                LEFT JOIN fin.institutions i ON i.id = a.institution_id
                WHERE a.is_active = TRUE AND a.is_asset = TRUE
                ORDER BY a.account_type ASC, a.name ASC
                """
            )
            asset_accounts = serialize_rows(await cur.fetchall())

            await cur.execute("SELECT * FROM fin.asset_profiles")
            profiles_by_acct = {
                int(p["account_id"]): serialize_row(p) for p in await cur.fetchall()
            }

            await cur.execute(
                """
                SELECT * FROM (
                    SELECT v.*,
                           ROW_NUMBER() OVER (
                               PARTITION BY v.account_id
                               ORDER BY v.valuation_date DESC, v.id DESC
                           ) AS rn
                    FROM fin.asset_valuations v
                ) ranked
                WHERE rn <= 5
                ORDER BY account_id ASC, valuation_date DESC, id DESC
                """
            )
            vals_by_acct: dict[int, list[dict[str, Any]]] = {}
            for v in await cur.fetchall():
                v_clean = {k: val for k, val in v.items() if k != "rn"}
                vals_by_acct.setdefault(int(v["account_id"]), []).append(serialize_row(v_clean) or {})

            await cur.execute(
                """
                SELECT h.*, a.name AS account_name, a.code AS account_code
                FROM fin.holdings h
                JOIN fin.accounts a ON a.id = h.account_id
                WHERE a.is_active = TRUE AND a.is_asset = TRUE
                ORDER BY h.market_value DESC
                """
            )
            holdings_rows = serialize_rows(await cur.fetchall())
            holdings_by_acct: dict[int, list[dict[str, Any]]] = {}
            for h in holdings_rows:
                holdings_by_acct.setdefault(int(h["account_id"]), []).append(h)

            for acct in asset_accounts:
                aid = int(acct["id"])
                acct["asset_profile"] = profiles_by_acct.get(aid)
                acct["asset_valuations"] = vals_by_acct.get(aid, [])
                acct["holdings"] = holdings_by_acct.get(aid, [])

            await cur.execute(
                """
                SELECT a.*, COALESCE(i.name, 'Manual') AS institution_name
                FROM fin.accounts a
                LEFT JOIN fin.institutions i ON i.id = a.institution_id
                WHERE a.is_active = FALSE
                ORDER BY COALESCE(i.name, 'Manual'), a.name
                """
            )
            hidden_accounts = serialize_rows(await cur.fetchall())

            await cur.execute(
                """
                SELECT account_type, current_balance, is_asset
                FROM fin.accounts
                WHERE is_active = TRUE AND include_in_net_worth = TRUE
                """
            )
            nw_rows = await cur.fetchall()

    total_assets = ZERO
    total_liabilities = ZERO
    liquid_cash = ZERO
    investments = ZERO
    physical_assets = ZERO
    for r in nw_rows:
        bal = to_decimal(r["current_balance"])
        atype = str(r["account_type"])
        if bool(r["is_asset"]):
            total_assets += bal
            if atype in ("checking", "savings", "cash"):
                liquid_cash += bal
            elif atype in ("investment", "retirement"):
                investments += bal
            else:
                physical_assets += bal
        else:
            total_liabilities += abs(bal)

    net_worth_summary = {
        "total_assets": float(q2(total_assets)),
        "total_liabilities": float(q2(total_liabilities)),
        "net_worth": float(q2(total_assets - total_liabilities)),
        "liquid_cash": float(q2(liquid_cash)),
        "investments": float(q2(investments)),
        "physical_assets": float(q2(physical_assets)),
    }

    return {
        "items": asset_accounts,
        "assets": asset_accounts,
        "holdings": holdings_rows,
        "hidden_accounts": hidden_accounts,
        "net_worth_summary": net_worth_summary,
    }


@router.post("/api/wealth/assets/decode-vin")
async def decode_vehicle_vin(
    body: DecodeVinRequest,
    _user: UserContext = Depends(require_user),
) -> dict[str, Any]:
    vin = re.sub(r"\s+", "", body.vin).upper()
    if not _VIN_RE.match(vin):
        raise HTTPException(
            status_code=400,
            detail="VIN must be 11-17 alphanumeric characters (excluding I, O, Q).",
        )

    url = f"https://vpic.nhtsa.dot.gov/api/vehicles/DecodeVinValues/{vin}?format=json"
    try:
        async with httpx.AsyncClient(timeout=10.0) as client:
            resp = await client.get(url)
            resp.raise_for_status()
            payload = resp.json()
    except (httpx.HTTPError, ValueError) as exc:
        raise HTTPException(status_code=502, detail=f"NHTSA VIN decode failed: {exc}") from exc

    results = payload.get("Results") if isinstance(payload, dict) else None
    first = results[0] if isinstance(results, list) and results else {}
    raw_year = str(first.get("ModelYear") or "").strip()
    year = int(raw_year) if raw_year.isdigit() else None
    make = str(first.get("Make") or "").strip()
    model = str(first.get("Model") or "").strip()
    trim = str(first.get("Trim") or first.get("Trim2") or "").strip()
    vehicle_type = str(first.get("VehicleType") or first.get("BodyClass") or "").strip()

    return {
        "vin": vin,
        "year": year,
        "make": make,
        "model": model,
        "trim": trim,
        "vehicle_type": vehicle_type,
    }


@router.put("/api/wealth/assets/{account_id}/profile")
async def upsert_asset_profile(
    account_id: int,
    body: AssetProfileUpsert,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    if body.asset_class not in VALID_ASSET_CLASSES:
        raise HTTPException(status_code=400, detail=f"Invalid asset_class: {body.asset_class}")

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT id FROM fin.accounts WHERE id = %s", (account_id,))
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Account not found")

            await cur.execute(
                """
                INSERT INTO fin.asset_profiles (
                    account_id, asset_class, address, zip_code, bedrooms, bathrooms, sqft,
                    vin, year, make, model, trim, mileage, condition, auto_valuate, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                ON CONFLICT (account_id) DO UPDATE SET
                    asset_class = EXCLUDED.asset_class,
                    address = EXCLUDED.address,
                    zip_code = EXCLUDED.zip_code,
                    bedrooms = EXCLUDED.bedrooms,
                    bathrooms = EXCLUDED.bathrooms,
                    sqft = EXCLUDED.sqft,
                    vin = EXCLUDED.vin,
                    year = EXCLUDED.year,
                    make = EXCLUDED.make,
                    model = EXCLUDED.model,
                    trim = EXCLUDED.trim,
                    mileage = EXCLUDED.mileage,
                    condition = EXCLUDED.condition,
                    auto_valuate = EXCLUDED.auto_valuate,
                    notes = EXCLUDED.notes,
                    updated_at = NOW()
                RETURNING *
                """,
                (
                    account_id,
                    body.asset_class,
                    body.address.strip(),
                    body.zip_code.strip(),
                    body.bedrooms,
                    body.bathrooms,
                    body.sqft,
                    body.vin.strip().upper(),
                    body.year,
                    body.make.strip(),
                    body.model.strip(),
                    body.trim.strip(),
                    body.mileage,
                    body.condition.strip() or "good",
                    body.auto_valuate,
                    body.notes.strip(),
                ),
            )
            profile = await cur.fetchone()
        await conn.commit()
    return {"profile": serialize_row(profile)}


@router.post("/api/wealth/assets/{account_id}/valuate")
async def trigger_asset_valuation(
    account_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    try:
        from budget.services.ai_worker import GeminiWorkerError, valuate_asset_with_gemini
    except ImportError:
        return {
            "ok": False,
            "message": "AI asset valuation worker is not available in this build.",
        }

    async with db.connection() as conn:
        try:
            result = await valuate_asset_with_gemini(conn, account_id, settings)
        except ValueError as exc:
            raise HTTPException(status_code=404, detail=str(exc)) from exc
        except GeminiWorkerError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {"ok": True, "valuation": serialize_value(result)}


@router.post("/api/wealth/assets/valuations/{val_id}/apply")
async def apply_asset_valuation(
    val_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.asset_valuations WHERE id = %s", (val_id,))
            val_row = await cur.fetchone()
            if not val_row:
                raise HTTPException(status_code=404, detail="Asset valuation not found")

            account_id = int(val_row["account_id"])
            est_val = q2(to_decimal(val_row["estimated_value"]))
            val_date: date = val_row["valuation_date"] or date.today()

            await cur.execute(
                """
                UPDATE fin.accounts
                SET current_balance = %s, updated_at = NOW()
                WHERE id = %s
                RETURNING *
                """,
                (est_val, account_id),
            )
            acct = await cur.fetchone()
            if not acct:
                raise HTTPException(status_code=404, detail="Account not found")

            await cur.execute(
                """
                INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
                VALUES (%s, %s, %s, 'valuation')
                ON CONFLICT (account_id, snapshot_date)
                DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
                """,
                (account_id, val_date, est_val),
            )

            await cur.execute(
                """
                UPDATE fin.asset_valuations
                SET status = 'applied'
                WHERE id = %s
                RETURNING *
                """,
                (val_id,),
            )
            updated_val = await cur.fetchone()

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
        "valuation": serialize_row(updated_val),
        "account": serialize_row(acct),
    }


# ---------------------------------------------------------------------------
# 2. Debts, Profiles, Manual Reconcile & Auto-Amortization
# ---------------------------------------------------------------------------


@router.get("/api/wealth/debts")
async def list_wealth_debts(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT a.*, COALESCE(i.name, 'Manual') AS institution_name
                FROM fin.accounts a
                LEFT JOIN fin.institutions i ON i.id = a.institution_id
                WHERE a.is_active = TRUE AND a.is_asset = FALSE
                ORDER BY a.account_type ASC, a.name ASC
                """
            )
            debt_accounts = serialize_rows(await cur.fetchall())

            await cur.execute("SELECT * FROM fin.debt_profiles")
            profiles_by_acct = {
                int(p["account_id"]): serialize_row(p) for p in await cur.fetchall()
            }

            await cur.execute(
                """
                SELECT * FROM (
                    SELECT r.*,
                           ROW_NUMBER() OVER (
                               PARTITION BY r.account_id
                               ORDER BY r.reconcile_date DESC, r.id DESC
                           ) AS rn
                    FROM fin.debt_reconciliations r
                ) ranked
                WHERE rn <= 10
                ORDER BY account_id ASC, reconcile_date DESC, id DESC
                """
            )
            recs_by_acct: dict[int, list[dict[str, Any]]] = {}
            for r in await cur.fetchall():
                r_clean = {k: val for k, val in r.items() if k != "rn"}
                recs_by_acct.setdefault(int(r["account_id"]), []).append(serialize_row(r_clean) or {})

    total_debt = ZERO
    monthly_interest_est = ZERO
    weighted_apr_num = ZERO

    for acct in debt_accounts:
        aid = int(acct["id"])
        profile = profiles_by_acct.get(aid)
        acct["debt_profile"] = profile
        acct["reconciliations"] = recs_by_acct.get(aid, [])

        bal = abs(q2(to_decimal(acct["current_balance"])))
        raw_apr = (
            to_decimal(profile["apr"])
            if profile and profile.get("apr") is not None
            else to_decimal(acct.get("interest_rate"))
        )
        if ZERO < raw_apr <= ONE:
            apr_dec = raw_apr
            apr_pct = raw_apr * HUNDRED
        else:
            apr_pct = max(ZERO, raw_apr)
            apr_dec = apr_pct / HUNDRED

        est_mo_int = q2(bal * apr_dec / TWELVE)
        acct["balance_abs"] = float(bal)
        acct["effective_apr_pct"] = float(q2(apr_pct))
        acct["monthly_interest_est"] = float(est_mo_int)

        total_debt += bal
        monthly_interest_est += est_mo_int
        weighted_apr_num += bal * apr_pct

    weighted_apr = q2(weighted_apr_num / total_debt) if total_debt > ZERO else ZERO

    return {
        "items": debt_accounts,
        "debts": debt_accounts,
        "summary": {
            "total_debt": float(q2(total_debt)),
            "monthly_interest_est": float(q2(monthly_interest_est)),
            "weighted_apr": float(weighted_apr),
            "debt_count": len(debt_accounts),
        },
    }


@router.put("/api/wealth/debts/{account_id}/profile")
async def upsert_debt_profile(
    account_id: int,
    body: DebtProfileUpsert,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    if body.tax_interest_category not in VALID_TAX_INTEREST_CATS:
        raise HTTPException(
            status_code=400, detail=f"Invalid tax_interest_category: {body.tax_interest_category}"
        )

    apr_clamped = min(Decimal("99.9999"), max(ZERO, to_decimal(body.apr)))

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT id FROM fin.accounts WHERE id = %s", (account_id,))
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Account not found")

            await cur.execute(
                """
                INSERT INTO fin.debt_profiles (
                    account_id, apr, scheduled_payment,
                    escrow_monthly, pmi_monthly, escrow_balance,
                    property_tax_monthly, insurance_monthly,
                    payoff_date, payment_match_pattern, auto_amortize,
                    tax_interest_category, notes
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                ON CONFLICT (account_id) DO UPDATE SET
                    apr = EXCLUDED.apr,
                    scheduled_payment = EXCLUDED.scheduled_payment,
                    escrow_monthly = EXCLUDED.escrow_monthly,
                    pmi_monthly = EXCLUDED.pmi_monthly,
                    escrow_balance = EXCLUDED.escrow_balance,
                    property_tax_monthly = EXCLUDED.property_tax_monthly,
                    insurance_monthly = EXCLUDED.insurance_monthly,
                    payoff_date = EXCLUDED.payoff_date,
                    payment_match_pattern = EXCLUDED.payment_match_pattern,
                    auto_amortize = EXCLUDED.auto_amortize,
                    tax_interest_category = EXCLUDED.tax_interest_category,
                    notes = EXCLUDED.notes,
                    updated_at = NOW()
                RETURNING *
                """,
                (
                    account_id,
                    apr_clamped,
                    q2(body.scheduled_payment),
                    max(ZERO, q2(body.escrow_monthly)),
                    max(ZERO, q2(body.pmi_monthly)),
                    q2(body.escrow_balance) if body.escrow_balance is not None else None,
                    max(ZERO, q2(body.property_tax_monthly)),
                    max(ZERO, q2(body.insurance_monthly)),
                    body.payoff_date,
                    body.payment_match_pattern.strip(),
                    body.auto_amortize,
                    body.tax_interest_category,
                    body.notes.strip(),
                ),
            )
            profile = await cur.fetchone()

            await cur.execute(
                """
                UPDATE fin.accounts
                SET interest_rate = %s, updated_at = NOW()
                WHERE id = %s
                """,
                (apr_clamped, account_id),
            )
        await conn.commit()
    return {"profile": serialize_row(profile)}


@router.post("/api/wealth/debts/{account_id}/reconcile")
async def reconcile_debt_balance(
    account_id: int,
    body: DebtReconcileRequest,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    rec_date = body.reconcile_date or date.today()
    new_bal = q2(abs(to_decimal(body.new_balance)))

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.accounts WHERE id = %s", (account_id,))
            acct = await cur.fetchone()
            if not acct:
                raise HTTPException(status_code=404, detail="Account not found")

            prev_bal = abs(q2(to_decimal(acct["current_balance"])))
            principal_diff = q2(prev_bal - new_bal)

            await cur.execute(
                """
                UPDATE fin.accounts
                SET current_balance = %s, updated_at = NOW()
                WHERE id = %s
                RETURNING *
                """,
                (new_bal, account_id),
            )
            updated_acct = await cur.fetchone()

            await cur.execute(
                """
                INSERT INTO fin.debt_reconciliations (
                    account_id, reconcile_date, kind, previous_balance, new_balance,
                    principal_paid, notes
                )
                VALUES (%s, %s, 'manual_reconcile', %s, %s, %s, %s)
                RETURNING *
                """,
                (account_id, rec_date, prev_bal, new_bal, principal_diff, body.notes.strip()),
            )
            rec = await cur.fetchone()

            await cur.execute(
                """
                UPDATE fin.debt_profiles
                SET last_reconciled_at = NOW(), updated_at = NOW()
                WHERE account_id = %s
                """,
                (account_id,),
            )

            await cur.execute(
                """
                INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
                VALUES (%s, %s, %s, 'manual')
                ON CONFLICT (account_id, snapshot_date)
                DO UPDATE SET balance = EXCLUDED.balance, source = EXCLUDED.source
                """,
                (account_id, rec_date, new_bal),
            )
        await conn.commit()

    return {
        "ok": True,
        "account": serialize_row(updated_acct),
        "reconciliation": serialize_row(rec),
    }


@router.post("/api/wealth/debts/{account_id}/amortize")
async def trigger_debt_amortization(
    account_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT id FROM fin.accounts WHERE id = %s", (account_id,))
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Account not found")
        res = await auto_amortize_debts(conn, account_id=account_id)
    return serialize_value(res)


# ---------------------------------------------------------------------------
# 3. Retirement Planner & AI Goal History
# ---------------------------------------------------------------------------


@router.get("/api/retirement")
async def get_retirement_plan(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    today = date.today()

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.retirement_plans ORDER BY id ASC LIMIT 1")
            plan = await cur.fetchone()
            if not plan:
                await cur.execute("INSERT INTO fin.retirement_plans DEFAULT VALUES RETURNING *")
                plan = await cur.fetchone()
                await conn.commit()

            plan_id = int(plan["id"])

            # Live investment & retirement account balances
            await cur.execute(
                """
                SELECT id, code, name, account_type, current_balance
                FROM fin.accounts
                WHERE is_active = TRUE
                  AND is_asset = TRUE
                  AND account_type IN ('investment', 'retirement')
                ORDER BY current_balance DESC, name ASC
                """
            )
            invest_accounts = await cur.fetchall()
            live_investment_balance = q2(
                sum((to_decimal(a["current_balance"]) for a in invest_accounts), ZERO)
            )

            # Live monthly 401(k) + employer match from income_sources & recent paystubs
            await cur.execute(
                """
                SELECT id, earner_name, pay_cadence,
                       retirement_contrib_per_paycheck, employer_match_per_paycheck
                FROM fin.income_sources
                WHERE is_active = TRUE
                """
            )
            income_sources = await cur.fetchall()
            cadence_by_id = {int(s["id"]): str(s["pay_cadence"]) for s in income_sources}
            cadence_by_earner = {str(s["earner_name"]).lower(): str(s["pay_cadence"]) for s in income_sources}

            income_sources_monthly = q2(
                sum(
                    (
                        (
                            to_decimal(s["retirement_contrib_per_paycheck"])
                            + to_decimal(s["employer_match_per_paycheck"])
                        )
                        * _paychecks_per_month(str(s["pay_cadence"]))
                        for s in income_sources
                    ),
                    ZERO,
                )
            )

            await cur.execute(
                """
                SELECT DISTINCT ON (LOWER(earner_name))
                    earner_name, income_source_id, pay_date,
                    trad_401k, roth_401k, employer_401k_match
                FROM fin.paystubs
                WHERE pay_date >= CURRENT_DATE - INTERVAL '120 days'
                  AND (trad_401k + roth_401k + employer_401k_match) > 0
                ORDER BY LOWER(earner_name), pay_date DESC, id DESC
                """
            )
            latest_paystubs = await cur.fetchall()
            paystubs_monthly = ZERO
            for ps in latest_paystubs:
                per_stub = (
                    to_decimal(ps["trad_401k"])
                    + to_decimal(ps["roth_401k"])
                    + to_decimal(ps["employer_401k_match"])
                )
                cadence = (
                    cadence_by_id.get(int(ps["income_source_id"]))
                    if ps["income_source_id"] is not None
                    else cadence_by_earner.get(str(ps["earner_name"]).lower(), "semi_monthly")
                ) or "semi_monthly"
                paystubs_monthly += per_stub * _paychecks_per_month(cadence)
            paystubs_monthly = q2(paystubs_monthly)

            live_monthly_contrib = paystubs_monthly if paystubs_monthly > ZERO else income_sources_monthly

            await cur.execute(
                """
                SELECT * FROM fin.retirement_goal_history
                WHERE retirement_plan_id = %s
                ORDER BY created_at DESC, id DESC
                LIMIT 25
                """,
                (plan_id,),
            )
            goal_history = serialize_rows(await cur.fetchall())

    effective_monthly_contrib = (
        q2(to_decimal(plan["monthly_contribution_override"]))
        if plan["monthly_contribution_override"] is not None
        else live_monthly_contrib
    )

    target_date: date = plan["target_retirement_date"]
    years_to_retirement = max(0, round((target_date - today).days / 365.25))
    current_age = int(plan["current_age"])
    ann_return = _normalize_rate(plan["expected_annual_return"], Decimal("0.075"))
    inflation = _normalize_rate(plan["inflation_rate"], Decimal("0.028"))
    swr = _normalize_rate(plan["safe_withdrawal_rate"], Decimal("0.04"))

    proj_calc = calculate_retirement_projection(
        current_balance=live_investment_balance,
        contrib_per_period=effective_monthly_contrib,
        periods_per_year=12,
        years=years_to_retirement,
        annual_return_rate=ann_return,
        safe_withdrawal_rate=swr,
    )

    raw_re = plan["real_estate_investments"]
    properties: list[dict[str, Any]] = raw_re if isinstance(raw_re, list) else []

    projection: list[dict[str, Any]] = []
    final_portfolio_nominal = ZERO
    final_portfolio_real = ZERO
    monthly_re_income_real = ZERO

    for pt in proj_calc["yearly_curve"]:
        yr_idx = int(pt["year"])
        deflator = (ONE + inflation) ** yr_idx
        port_nom = q2(to_decimal(pt["balance"]))
        port_real = q2(port_nom / deflator) if deflator > ZERO else port_nom

        re_nom, re_cf_real = _project_real_estate_at_year(properties, yr_idx)
        re_real = q2(re_nom / deflator) if deflator > ZERO else re_nom
        monthly_re_income_real = re_cf_real

        tot_nom = q2(port_nom + re_nom)
        tot_real = q2(port_real + re_real)
        final_portfolio_nominal = port_nom
        final_portfolio_real = port_real

        projection.append(
            {
                "year": today.year + yr_idx,
                "years_from_now": yr_idx,
                "age": current_age + yr_idx,
                "portfolio_nominal": float(port_nom),
                "portfolio_real": float(port_real),
                "real_estate_nominal": float(re_nom),
                "real_estate_real": float(re_real),
                "total_nominal": float(tot_nom),
                "total_real": float(tot_real),
            }
        )

    ss1_scaled = q2(
        to_decimal(plan["ss_earner1_monthly"]) * _ss_claim_multiplier(int(plan["ss_earner1_claim_age"]))
    )
    ss2_scaled = q2(
        to_decimal(plan["ss_earner2_monthly"]) * _ss_claim_multiplier(int(plan["ss_earner2_claim_age"]))
    )
    monthly_ss_income_real = q2(ss1_scaled + ss2_scaled)
    monthly_portfolio_income_real = q2((final_portfolio_real * swr) / TWELVE)
    total_monthly_income_real = q2(
        monthly_portfolio_income_real + monthly_ss_income_real + monthly_re_income_real
    )
    final_deflator = (ONE + inflation) ** years_to_retirement
    total_monthly_income_nominal = q2(total_monthly_income_real * final_deflator)

    target_real = q2(to_decimal(plan["target_monthly_income_today"]))
    monthly_gap_real = q2(total_monthly_income_real - target_real)
    on_track_pct = (
        float(q2((total_monthly_income_real / target_real) * HUNDRED)) if target_real > ZERO else 100.0
    )

    return {
        "plan": serialize_row(plan),
        "live_investment_balance": float(live_investment_balance),
        "live_monthly_contribution": float(live_monthly_contrib),
        "effective_monthly_contribution": float(effective_monthly_contrib),
        "investment_accounts": serialize_rows(invest_accounts),
        "projection": projection,
        "summary": {
            "years_to_retirement": years_to_retirement,
            "projected_nest_egg_nominal": float(final_portfolio_nominal),
            "projected_nest_egg_real": float(final_portfolio_real),
            "monthly_portfolio_income_real": float(monthly_portfolio_income_real),
            "monthly_ss_income_real": float(monthly_ss_income_real),
            "ss_earner1_scaled": float(ss1_scaled),
            "ss_earner2_scaled": float(ss2_scaled),
            "monthly_real_estate_income_real": float(monthly_re_income_real),
            "total_monthly_income_real": float(total_monthly_income_real),
            "total_monthly_income_nominal": float(total_monthly_income_nominal),
            "target_monthly_income_real": float(target_real),
            "monthly_gap_real": float(monthly_gap_real),
            "on_track_pct": on_track_pct,
        },
        "goal_history": goal_history,
    }


@router.put("/api/retirement")
async def update_retirement_plan(
    body: RetirementPlanUpdate,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    fields = body.model_fields_set
    if not fields:
        raise HTTPException(status_code=400, detail="No fields to update")

    allowed_cols = (
        "name",
        "target_retirement_date",
        "current_age",
        "spouse_age",
        "monthly_contribution_override",
        "expected_annual_return",
        "inflation_rate",
        "safe_withdrawal_rate",
        "target_monthly_income_today",
        "ss_earner1_monthly",
        "ss_earner1_claim_age",
        "ss_earner2_monthly",
        "ss_earner2_claim_age",
        "real_estate_investments",
        "goal_statement",
    )
    updates: dict[str, Any] = {}
    for col in allowed_cols:
        if col in fields:
            val = getattr(body, col)
            if col == "name" and isinstance(val, str):
                val = val.strip()
            elif col == "goal_statement" and isinstance(val, str):
                val = val.strip()
            elif col == "real_estate_investments":
                val = Jsonb(val if isinstance(val, list) else [])
            elif col in ("expected_annual_return", "inflation_rate", "safe_withdrawal_rate") and val is not None:
                val = _normalize_rate(val)
            elif (
                col
                in (
                    "monthly_contribution_override",
                    "target_monthly_income_today",
                    "ss_earner1_monthly",
                    "ss_earner2_monthly",
                )
                and val is not None
            ):
                val = q2(to_decimal(val))
            updates[col] = val

    goal_history_added = False
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM fin.retirement_plans ORDER BY id ASC LIMIT 1")
            plan = await cur.fetchone()
            if not plan:
                await cur.execute("INSERT INTO fin.retirement_plans DEFAULT VALUES RETURNING *")
                plan = await cur.fetchone()
            plan_id = int(plan["id"])

            clauses = [f"{col} = %s" for col in updates]
            clauses.append("updated_at = NOW()")
            vals = list(updates.values()) + [plan_id]

            await cur.execute(
                f"UPDATE fin.retirement_plans SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            updated_plan = await cur.fetchone()

            if "goal_statement" in updates and str(updates["goal_statement"] or "").strip():
                new_goal = str(updates["goal_statement"]).strip()
                await cur.execute(
                    """
                    SELECT goal_statement
                    FROM fin.retirement_goal_history
                    WHERE retirement_plan_id = %s
                    ORDER BY created_at DESC, id DESC
                    LIMIT 1
                    """,
                    (plan_id,),
                )
                latest_hist = await cur.fetchone()
                if not latest_hist or str(latest_hist["goal_statement"]).strip() != new_goal:
                    await cur.execute(
                        """
                        INSERT INTO fin.retirement_goal_history (
                            retirement_plan_id, goal_statement,
                            target_retirement_date, target_monthly_income_today
                        )
                        VALUES (%s, %s, %s, %s)
                        """,
                        (
                            plan_id,
                            new_goal,
                            updated_plan["target_retirement_date"],
                            updated_plan["target_monthly_income_today"],
                        ),
                    )
                    goal_history_added = True
        await conn.commit()

    return {
        "ok": True,
        "plan": serialize_row(updated_plan),
        "goal_history_added": goal_history_added,
    }


@router.post("/api/retirement/ai-review")
async def trigger_retirement_ai_review(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    try:
        from budget.services.ai_worker import GeminiWorkerError, run_retirement_goal_review
    except ImportError:
        return {
            "ok": False,
            "message": "AI retirement review worker is not available in this build.",
        }

    async with db.connection() as conn:
        try:
            review = await run_retirement_goal_review(conn, settings)
        except GeminiWorkerError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

        async with conn.cursor() as cur:
            await cur.execute("SELECT id FROM fin.retirement_plans ORDER BY id ASC LIMIT 1")
            plan = await cur.fetchone()
            goal_history: list[dict[str, Any]] = []
            if plan:
                await cur.execute(
                    """
                    SELECT * FROM fin.retirement_goal_history
                    WHERE retirement_plan_id = %s
                    ORDER BY created_at DESC, id DESC
                    LIMIT 25
                    """,
                    (int(plan["id"]),),
                )
                goal_history = serialize_rows(await cur.fetchall())

    return {
        "ok": True,
        "review": serialize_value(review),
        "goal_history": goal_history,
    }
