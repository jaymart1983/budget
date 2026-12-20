"""Unit tests for V2 Federal Form 1040 + Idaho/Utah tax engine, W-4 tuner, and strategy savings."""

from __future__ import annotations

from decimal import Decimal

from budget.services.tax_engine import compute_full_tax_estimate, estimate_single_adjustment_savings


def test_2026_mfj_idaho_full_year_and_applied_strategies() -> None:
    profile = {
        "filing_status": "mfj",
        "dependents": [{"name": "Child 1", "birth_year": 2021}],
        "state_residency": [
            {"state": "ID", "start_date": "2026-01-01", "end_date": "2026-12-31", "income_share": 1.0}
        ],
        "overrides": {},
    }
    income_inputs = {
        "w2_wages": Decimal("165000"),
        "federal_withheld": Decimal("18500"),
        "state_withheld": {"ID": Decimal("6800")},
        "hsa_employee": Decimal("4000"),
        "trad_401k": Decimal("18000"),
        "fsa_dependent_care": Decimal("0"),
    }
    deduction_inputs = {
        "mortgage_interest": Decimal("18500"),
        "property_tax": Decimal("4200"),
        "charitable": Decimal("1500"),
        "student_loan_interest": Decimal("1800"),
        "childcare_expenses": Decimal("6000"),
        "state_529_contributions": {"ID": Decimal("2700")},
    }
    adjustments = [
        {
            "id": 1,
            "title": "Claim Form 2441 Babysitter Credit",
            "adjustment_type": "dependent_care_2441",
            "amount": Decimal("3000"),
            "state_code": "",
            "is_applied": True,
        },
        {
            "id": 2,
            "title": "Add $3,000 to Idaho IDeal 529",
            "adjustment_type": "state_529",
            "amount": Decimal("3000"),
            "state_code": "ID",
            "is_applied": True,
        },
        {
            "id": 3,
            "title": "Unapplied 401(k) boost",
            "adjustment_type": "pretax_401k",
            "amount": Decimal("2500"),
            "state_code": "",
            "is_applied": False,
        },
    ]

    res = compute_full_tax_estimate(
        tax_year=2026,
        profile=profile,
        income_inputs=income_inputs,
        deduction_inputs=deduction_inputs,
        adjustments=adjustments,
        remaining_pay_periods=6,
    )

    assert res["tax_year"] == 2026
    assert res["federal"]["line_1a_wages"] == 165000.0
    assert res["federal"]["deduction_winner"] in ("standard", "itemized")
    assert res["federal"]["child_tax_credit"] > 0
    assert len(res["states"]) == 1
    assert res["states"][0]["state"] == "ID"
    assert res["strategy_impact"]["applied_count"] == 2
    assert res["strategy_impact"]["state_savings"] > 0
    assert "recommended_step4c_extra_per_paycheck" in res["w4_tuner"]


def test_2027_part_year_idaho_and_utah_split() -> None:
    profile = {
        "filing_status": "mfj",
        "dependents": [{"name": "Child 1", "birth_year": 2021}],
        "state_residency": [
            {"state": "ID", "start_date": "2027-01-01", "end_date": "2027-06-30", "income_share": 0.5},
            {"state": "UT", "start_date": "2027-07-01", "end_date": "2027-12-31", "income_share": 0.5},
        ],
        "overrides": {},
    }
    income_inputs = {
        "w2_wages": Decimal("180000"),
        "federal_withheld": Decimal("21000"),
        "state_withheld": {"ID": Decimal("3600"), "UT": Decimal("3200")},
    }
    deduction_inputs = {
        "mortgage_interest": Decimal("22000"),
        "property_tax": Decimal("4500"),
        "state_529_contributions": {"ID": Decimal("1500"), "UT": Decimal("2000")},
    }

    res = compute_full_tax_estimate(
        tax_year=2027,
        profile=profile,
        income_inputs=income_inputs,
        deduction_inputs=deduction_inputs,
        adjustments=[],
        remaining_pay_periods=12,
    )

    state_codes = [s["state"] for s in res["states"]]
    assert state_codes == ["ID", "UT"]
    id_sheet = next(s for s in res["states"] if s["state"] == "ID")
    ut_sheet = next(s for s in res["states"] if s["state"] == "UT")
    assert id_sheet["income_share"] == 0.5
    assert ut_sheet["income_share"] == 0.5
    assert id_sheet["net_tax"] > 0
    assert ut_sheet["net_tax"] > 0

    fed_sav, state_sav = estimate_single_adjustment_savings(
        tax_year=2027,
        profile=profile,
        income_inputs=income_inputs,
        deduction_inputs=deduction_inputs,
        document_inputs=[],
        candidate_adjustment={
            "adjustment_type": "pretax_401k",
            "amount": Decimal("4000"),
            "state_code": "",
        },
    )
    assert fed_sav > 0
    assert state_sav > 0
