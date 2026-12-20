"""Pure, deterministic Decimal tax engine for Federal Form 1040 + Idaho (Form 40/43) & Utah (Form TC-40)."""

from __future__ import annotations

from decimal import ROUND_CEILING, ROUND_HALF_UP, Decimal
from typing import Any

from budget.services.calculators import HUNDRED, ONE, ZERO, q2, to_decimal

RATE_Q = Decimal("0.0001")
PCT_Q = Decimal("0.01")
W4_TOLERANCE = Decimal("250.00")

VALID_FILING_STATUSES = frozenset({"mfj", "single", "hoh", "mfs"})

_STATE_NAMES: dict[str, str] = {
    "ID": "Idaho",
    "UT": "Utah",
    "AK": "Alaska",
    "FL": "Florida",
    "NV": "Nevada",
    "NH": "New Hampshire",
    "SD": "South Dakota",
    "TN": "Tennessee",
    "TX": "Texas",
    "WA": "Washington",
    "WY": "Wyoming",
}

_NO_INCOME_TAX_STATES = frozenset({"AK", "FL", "NV", "NH", "SD", "TN", "TX", "WA", "WY"})

TAX_YEAR_RULES: dict[int, dict[str, Any]] = {
    2025: {
        "federal_brackets": {
            "mfj": [
                (Decimal("23850"), Decimal("0.10")),
                (Decimal("96950"), Decimal("0.12")),
                (Decimal("206700"), Decimal("0.22")),
                (Decimal("394600"), Decimal("0.24")),
                (Decimal("501050"), Decimal("0.32")),
                (Decimal("751600"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
            "single": [
                (Decimal("11925"), Decimal("0.10")),
                (Decimal("48475"), Decimal("0.12")),
                (Decimal("103350"), Decimal("0.22")),
                (Decimal("197300"), Decimal("0.24")),
                (Decimal("250525"), Decimal("0.32")),
                (Decimal("626350"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
            "hoh": [
                (Decimal("17000"), Decimal("0.10")),
                (Decimal("64850"), Decimal("0.12")),
                (Decimal("103350"), Decimal("0.22")),
                (Decimal("197300"), Decimal("0.24")),
                (Decimal("250500"), Decimal("0.32")),
                (Decimal("626350"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
            "mfs": [
                (Decimal("11925"), Decimal("0.10")),
                (Decimal("48475"), Decimal("0.12")),
                (Decimal("103350"), Decimal("0.22")),
                (Decimal("197300"), Decimal("0.24")),
                (Decimal("250525"), Decimal("0.32")),
                (Decimal("375800"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
        },
        "standard_deduction": {
            "mfj": Decimal("30000"),
            "single": Decimal("15000"),
            "hoh": Decimal("22500"),
            "mfs": Decimal("15000"),
        },
        "ltcg_brackets": {
            "mfj": [
                (Decimal("96700"), Decimal("0.00")),
                (Decimal("600050"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
            "single": [
                (Decimal("48350"), Decimal("0.00")),
                (Decimal("533400"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
            "hoh": [
                (Decimal("64750"), Decimal("0.00")),
                (Decimal("566700"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
            "mfs": [
                (Decimal("48350"), Decimal("0.00")),
                (Decimal("300025"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
        },
        "salt": {
            "cap_default": Decimal("40000"),
            "cap_mfs": Decimal("20000"),
            "floor_default": Decimal("10000"),
            "floor_mfs": Decimal("5000"),
            "phaseout_start_default": Decimal("500000"),
            "phaseout_start_mfs": Decimal("250000"),
            "phaseout_rate": Decimal("0.30"),
        },
        "child_tax_credit": {
            "per_child": Decimal("2000"),
            "per_other_dependent": Decimal("500"),
            "phaseout_start": {
                "mfj": Decimal("400000"),
                "single": Decimal("200000"),
                "hoh": Decimal("200000"),
                "mfs": Decimal("200000"),
            },
            "phaseout_per_1000": Decimal("50"),
        },
        "dependent_care_2441": {
            "max_expense_one": Decimal("3000"),
            "max_expense_two_plus": Decimal("6000"),
            "max_rate": Decimal("0.35"),
            "min_rate": Decimal("0.20"),
            "agi_floor": Decimal("15000"),
            "agi_step": Decimal("2000"),
            "agi_ceiling": Decimal("43000"),
        },
        "student_loan_interest": {
            "max_deduction": Decimal("2500"),
            "phaseout": {
                "mfj": (Decimal("170000"), Decimal("200000")),
                "single": (Decimal("85000"), Decimal("100000")),
                "hoh": (Decimal("85000"), Decimal("100000")),
                "mfs": None,
            },
        },
        "medical_agi_floor_rate": Decimal("0.075"),
        "irs_limits": {
            "401k_employee": Decimal("23500"),
            "hsa_family": Decimal("8550"),
            "hsa_self": Decimal("4300"),
            "dependent_care_fsa": Decimal("5000"),
            "ss_wage_base": Decimal("176100"),
        },
        "states": {
            "ID": {
                "flat_rate": Decimal("0.053"),
                "529_deduction_cap": {
                    "mfj": Decimal("12000"),
                    "single": Decimal("6000"),
                    "hoh": Decimal("6000"),
                    "mfs": Decimal("6000"),
                },
                "child_tax_credit": Decimal("205"),
                "grocery_credit_per_person": Decimal("155"),
            },
            "UT": {
                "flat_rate": Decimal("0.045"),
                "taxpayer_credit_rate": Decimal("0.06"),
                "dependent_exemption": Decimal("2046"),
                "taxpayer_credit_phaseout_rate": Decimal("0.013"),
                "taxpayer_credit_threshold": {
                    "mfj": Decimal("36936"),
                    "single": Decimal("18468"),
                    "hoh": Decimal("27702"),
                    "mfs": Decimal("18468"),
                },
                "my529_credit_rate": Decimal("0.045"),
                "my529_cap_per_beneficiary": {
                    "mfj": Decimal("4820"),
                    "single": Decimal("2410"),
                    "hoh": Decimal("2410"),
                    "mfs": Decimal("2410"),
                },
            },
        },
    },
    2026: {
        "federal_brackets": {
            "mfj": [
                (Decimal("24800"), Decimal("0.10")),
                (Decimal("100800"), Decimal("0.12")),
                (Decimal("211400"), Decimal("0.22")),
                (Decimal("403550"), Decimal("0.24")),
                (Decimal("512450"), Decimal("0.32")),
                (Decimal("768700"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
            "single": [
                (Decimal("12400"), Decimal("0.10")),
                (Decimal("50400"), Decimal("0.12")),
                (Decimal("105700"), Decimal("0.22")),
                (Decimal("201775"), Decimal("0.24")),
                (Decimal("256225"), Decimal("0.32")),
                (Decimal("640600"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
            "hoh": [
                (Decimal("17700"), Decimal("0.10")),
                (Decimal("67450"), Decimal("0.12")),
                (Decimal("105700"), Decimal("0.22")),
                (Decimal("201775"), Decimal("0.24")),
                (Decimal("256200"), Decimal("0.32")),
                (Decimal("640600"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
            "mfs": [
                (Decimal("12400"), Decimal("0.10")),
                (Decimal("50400"), Decimal("0.12")),
                (Decimal("105700"), Decimal("0.22")),
                (Decimal("201775"), Decimal("0.24")),
                (Decimal("256225"), Decimal("0.32")),
                (Decimal("384350"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
        },
        "standard_deduction": {
            "mfj": Decimal("32200"),
            "single": Decimal("16100"),
            "hoh": Decimal("24150"),
            "mfs": Decimal("16100"),
        },
        "ltcg_brackets": {
            "mfj": [
                (Decimal("98900"), Decimal("0.00")),
                (Decimal("613700"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
            "single": [
                (Decimal("49450"), Decimal("0.00")),
                (Decimal("545500"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
            "hoh": [
                (Decimal("66200"), Decimal("0.00")),
                (Decimal("579600"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
            "mfs": [
                (Decimal("49450"), Decimal("0.00")),
                (Decimal("306850"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
        },
        "salt": {
            "cap_default": Decimal("40000"),
            "cap_mfs": Decimal("20000"),
            "floor_default": Decimal("10000"),
            "floor_mfs": Decimal("5000"),
            "phaseout_start_default": Decimal("500000"),
            "phaseout_start_mfs": Decimal("250000"),
            "phaseout_rate": Decimal("0.30"),
        },
        "child_tax_credit": {
            "per_child": Decimal("2200"),
            "per_other_dependent": Decimal("500"),
            "phaseout_start": {
                "mfj": Decimal("400000"),
                "single": Decimal("200000"),
                "hoh": Decimal("200000"),
                "mfs": Decimal("200000"),
            },
            "phaseout_per_1000": Decimal("50"),
        },
        "dependent_care_2441": {
            "max_expense_one": Decimal("3000"),
            "max_expense_two_plus": Decimal("6000"),
            "max_rate": Decimal("0.35"),
            "min_rate": Decimal("0.20"),
            "agi_floor": Decimal("15000"),
            "agi_step": Decimal("2000"),
            "agi_ceiling": Decimal("43000"),
        },
        "student_loan_interest": {
            "max_deduction": Decimal("2500"),
            "phaseout": {
                "mfj": (Decimal("170000"), Decimal("200000")),
                "single": (Decimal("85000"), Decimal("100000")),
                "hoh": (Decimal("85000"), Decimal("100000")),
                "mfs": None,
            },
        },
        "medical_agi_floor_rate": Decimal("0.075"),
        "irs_limits": {
            "401k_employee": Decimal("24500"),
            "hsa_family": Decimal("8750"),
            "hsa_self": Decimal("4400"),
            "dependent_care_fsa": Decimal("5000"),
            "ss_wage_base": Decimal("184500"),
        },
        "states": {
            "ID": {
                "flat_rate": Decimal("0.053"),
                "529_deduction_cap": {
                    "mfj": Decimal("12000"),
                    "single": Decimal("6000"),
                    "hoh": Decimal("6000"),
                    "mfs": Decimal("6000"),
                },
                "child_tax_credit": Decimal("205"),
                "grocery_credit_per_person": Decimal("155"),
            },
            "UT": {
                "flat_rate": Decimal("0.045"),
                "taxpayer_credit_rate": Decimal("0.06"),
                "dependent_exemption": Decimal("2046"),
                "taxpayer_credit_phaseout_rate": Decimal("0.013"),
                "taxpayer_credit_threshold": {
                    "mfj": Decimal("36936"),
                    "single": Decimal("18468"),
                    "hoh": Decimal("27702"),
                    "mfs": Decimal("18468"),
                },
                "my529_credit_rate": Decimal("0.045"),
                "my529_cap_per_beneficiary": {
                    "mfj": Decimal("4820"),
                    "single": Decimal("2410"),
                    "hoh": Decimal("2410"),
                    "mfs": Decimal("2410"),
                },
            },
        },
    },
    2027: {
        "federal_brackets": {
            "mfj": [
                (Decimal("25400"), Decimal("0.10")),
                (Decimal("103300"), Decimal("0.12")),
                (Decimal("216700"), Decimal("0.22")),
                (Decimal("413650"), Decimal("0.24")),
                (Decimal("525250"), Decimal("0.32")),
                (Decimal("787900"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
            "single": [
                (Decimal("12700"), Decimal("0.10")),
                (Decimal("51650"), Decimal("0.12")),
                (Decimal("108350"), Decimal("0.22")),
                (Decimal("206825"), Decimal("0.24")),
                (Decimal("262625"), Decimal("0.32")),
                (Decimal("656600"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
            "hoh": [
                (Decimal("18150"), Decimal("0.10")),
                (Decimal("69150"), Decimal("0.12")),
                (Decimal("108350"), Decimal("0.22")),
                (Decimal("206825"), Decimal("0.24")),
                (Decimal("262600"), Decimal("0.32")),
                (Decimal("656600"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
            "mfs": [
                (Decimal("12700"), Decimal("0.10")),
                (Decimal("51650"), Decimal("0.12")),
                (Decimal("108350"), Decimal("0.22")),
                (Decimal("206825"), Decimal("0.24")),
                (Decimal("262625"), Decimal("0.32")),
                (Decimal("393950"), Decimal("0.35")),
                (None, Decimal("0.37")),
            ],
        },
        "standard_deduction": {
            "mfj": Decimal("33000"),
            "single": Decimal("16500"),
            "hoh": Decimal("24750"),
            "mfs": Decimal("16500"),
        },
        "ltcg_brackets": {
            "mfj": [
                (Decimal("101350"), Decimal("0.00")),
                (Decimal("629050"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
            "single": [
                (Decimal("50675"), Decimal("0.00")),
                (Decimal("559150"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
            "hoh": [
                (Decimal("67850"), Decimal("0.00")),
                (Decimal("594100"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
            "mfs": [
                (Decimal("50675"), Decimal("0.00")),
                (Decimal("314525"), Decimal("0.15")),
                (None, Decimal("0.20")),
            ],
        },
        "salt": {
            "cap_default": Decimal("40000"),
            "cap_mfs": Decimal("20000"),
            "floor_default": Decimal("10000"),
            "floor_mfs": Decimal("5000"),
            "phaseout_start_default": Decimal("500000"),
            "phaseout_start_mfs": Decimal("250000"),
            "phaseout_rate": Decimal("0.30"),
        },
        "child_tax_credit": {
            "per_child": Decimal("2200"),
            "per_other_dependent": Decimal("500"),
            "phaseout_start": {
                "mfj": Decimal("400000"),
                "single": Decimal("200000"),
                "hoh": Decimal("200000"),
                "mfs": Decimal("200000"),
            },
            "phaseout_per_1000": Decimal("50"),
        },
        "dependent_care_2441": {
            "max_expense_one": Decimal("3000"),
            "max_expense_two_plus": Decimal("6000"),
            "max_rate": Decimal("0.35"),
            "min_rate": Decimal("0.20"),
            "agi_floor": Decimal("15000"),
            "agi_step": Decimal("2000"),
            "agi_ceiling": Decimal("43000"),
        },
        "student_loan_interest": {
            "max_deduction": Decimal("2500"),
            "phaseout": {
                "mfj": (Decimal("170000"), Decimal("200000")),
                "single": (Decimal("85000"), Decimal("100000")),
                "hoh": (Decimal("85000"), Decimal("100000")),
                "mfs": None,
            },
        },
        "medical_agi_floor_rate": Decimal("0.075"),
        "irs_limits": {
            "401k_employee": Decimal("25000"),
            "hsa_family": Decimal("8950"),
            "hsa_self": Decimal("4500"),
            "dependent_care_fsa": Decimal("5000"),
            "ss_wage_base": Decimal("189000"),
        },
        "states": {
            "ID": {
                "flat_rate": Decimal("0.053"),
                "529_deduction_cap": {
                    "mfj": Decimal("12000"),
                    "single": Decimal("6000"),
                    "hoh": Decimal("6000"),
                    "mfs": Decimal("6000"),
                },
                "child_tax_credit": Decimal("205"),
                "grocery_credit_per_person": Decimal("155"),
            },
            "UT": {
                "flat_rate": Decimal("0.045"),
                "taxpayer_credit_rate": Decimal("0.06"),
                "dependent_exemption": Decimal("2046"),
                "taxpayer_credit_phaseout_rate": Decimal("0.013"),
                "taxpayer_credit_threshold": {
                    "mfj": Decimal("36936"),
                    "single": Decimal("18468"),
                    "hoh": Decimal("27702"),
                    "mfs": Decimal("18468"),
                },
                "my529_credit_rate": Decimal("0.045"),
                "my529_cap_per_beneficiary": {
                    "mfj": Decimal("4820"),
                    "single": Decimal("2410"),
                    "hoh": Decimal("2410"),
                    "mfs": Decimal("2410"),
                },
            },
        },
    },
}


def get_tax_year_rules(tax_year: int) -> tuple[int, dict[str, Any]]:
    """Return ``(effective_rules_year, rules_dict)`` with safe fallback to 2026 rules for future years."""
    yr = int(tax_year)
    if yr in TAX_YEAR_RULES:
        return yr, TAX_YEAR_RULES[yr]
    if yr < min(TAX_YEAR_RULES):
        fallback_year = min(TAX_YEAR_RULES)
        return fallback_year, TAX_YEAR_RULES[fallback_year]
    return 2026, TAX_YEAR_RULES[2026]


def _q4(val: Decimal) -> Decimal:
    return val.quantize(RATE_Q, rounding=ROUND_HALF_UP)


def _ceil_div(numerator: Decimal, denominator: Decimal) -> int:
    if numerator <= ZERO or denominator <= ZERO:
        return 0
    return int((numerator / denominator).to_integral_value(rounding=ROUND_CEILING))


def _normalize_filing_status(raw: str | None) -> str:
    cleaned = str(raw or "mfj").strip().lower()
    return cleaned if cleaned in VALID_FILING_STATUSES else "mfj"


def _classify_dependents(tax_year: int, dependents: list[dict[str, Any]] | None) -> dict[str, int]:
    """Count qualifying children (<17 for CTC, <13 for Form 2441) and other dependents."""
    under_17 = 0
    under_13 = 0
    other_deps = 0
    for dep in dependents or []:
        if not isinstance(dep, dict):
            continue
        if dep.get("is_other_dependent") is True:
            other_deps += 1
            continue
        birth_year_raw = dep.get("birth_year")
        if birth_year_raw is None:
            age_raw = dep.get("age")
            age = int(age_raw) if age_raw is not None else 5
        else:
            try:
                age = int(tax_year) - int(birth_year_raw)
            except (TypeError, ValueError):
                age = 5
        if age < 0:
            continue
        if age < 17:
            under_17 += 1
            if age < 13:
                under_13 += 1
        else:
            other_deps += 1
    return {
        "qualifying_children_under_17": under_17,
        "qualifying_children_under_13": under_13,
        "other_dependents": other_deps,
        "total_dependents": under_17 + other_deps,
    }


def _aggregate_documents(document_inputs: dict[str, Any] | list[dict[str, Any]] | None) -> dict[str, Any]:
    """Normalize either a pre-aggregated dict or a list of ``fin.tax_documents`` rows."""
    out: dict[str, Any] = {
        "w2_wages": ZERO,
        "w2_federal_withheld": ZERO,
        "w2_state_withheld": {},
        "w2_fsa_dependent_care": ZERO,
        "has_w2": False,
        "taxable_interest": ZERO,
        "ordinary_dividends": ZERO,
        "qualified_dividends": ZERO,
        "short_term_cap_gains": ZERO,
        "long_term_cap_gains": ZERO,
        "other_income": ZERO,
        "mortgage_interest": ZERO,
        "property_taxes": ZERO,
        "has_1098": False,
        "student_loan_interest": ZERO,
        "has_1098e": False,
        "hsa_direct_contrib": ZERO,
        "education_credit": ZERO,
        "federal_withheld_extra": ZERO,
        "state_withheld_extra": {},
    }
    if not document_inputs:
        return out

    if isinstance(document_inputs, dict):
        for key in (
            "w2_wages",
            "w2_federal_withheld",
            "w2_fsa_dependent_care",
            "taxable_interest",
            "ordinary_dividends",
            "qualified_dividends",
            "short_term_cap_gains",
            "long_term_cap_gains",
            "other_income",
            "mortgage_interest",
            "property_taxes",
            "student_loan_interest",
            "hsa_direct_contrib",
            "education_credit",
            "federal_withheld_extra",
        ):
            if key in document_inputs:
                out[key] = to_decimal(document_inputs.get(key))
        out["has_w2"] = bool(document_inputs.get("has_w2", False))
        out["has_1098"] = bool(document_inputs.get("has_1098", False))
        out["has_1098e"] = bool(document_inputs.get("has_1098e", False))
        for st_key in ("w2_state_withheld", "state_withheld_extra"):
            raw_map = document_inputs.get(st_key)
            if isinstance(raw_map, dict):
                out[st_key] = {str(k).upper(): to_decimal(v) for k, v in raw_map.items()}
        return out

    for doc in document_inputs:
        if not isinstance(doc, dict):
            continue
        form_type = str(doc.get("form_type") or "").strip().upper()
        state_code = str(doc.get("state_code") or "").strip().upper()
        fields = doc.get("extracted_fields")
        if not isinstance(fields, dict):
            fields = {}

        def _f(*keys: str, _fields: dict[str, Any] = fields) -> Decimal:
            for k in keys:
                if k in _fields and _fields[k] not in (None, ""):
                    return to_decimal(_fields[k])
            return ZERO

        if form_type == "W-2":
            out["has_w2"] = True
            out["w2_wages"] += _f("box1_wages", "wages", "box_1")
            out["w2_federal_withheld"] += _f("box2_fed_withheld", "federal_withheld", "box_2")
            out["w2_fsa_dependent_care"] += _f("box10_dep_care", "fsa_dependent_care", "box_10")
            st_tax = _f("box17_state_tax", "state_withheld", "box_17")
            st = str(fields.get("state_code") or state_code or "").strip().upper()
            if st and st_tax > ZERO:
                out["w2_state_withheld"][st] = out["w2_state_withheld"].get(st, ZERO) + st_tax
        elif form_type == "1099-INT":
            out["taxable_interest"] += _f("box1_interest", "interest", "taxable_interest", "amount")
            out["federal_withheld_extra"] += _f("box4_fed_withheld", "federal_withheld")
        elif form_type == "1099-DIV":
            ord_div = _f("box1a_ordinary_dividends", "ordinary_dividends", "dividends", "amount")
            qual_div = _f("box1b_qualified_dividends", "qualified_dividends")
            cap_dist = _f("box2a_cap_gain_dist", "capital_gain_distributions")
            out["ordinary_dividends"] += ord_div
            out["qualified_dividends"] += min(qual_div, ord_div) if ord_div > ZERO else qual_div
            out["long_term_cap_gains"] += cap_dist
            out["federal_withheld_extra"] += _f("box4_fed_withheld", "federal_withheld")
        elif form_type == "1099-B":
            out["short_term_cap_gains"] += _f("short_term_gain_loss", "short_term_cap_gains", "st_gain")
            out["long_term_cap_gains"] += _f("long_term_gain_loss", "long_term_cap_gains", "lt_gain", "net_gain")
            out["federal_withheld_extra"] += _f("federal_withheld", "box4_fed_withheld")
        elif form_type in ("1099-NEC", "1099-MISC"):
            out["other_income"] += _f("box1_nonemployee_comp", "other_income", "compensation", "amount")
            out["federal_withheld_extra"] += _f("box4_fed_withheld", "federal_withheld")
            st_tax = _f("state_tax_withheld", "state_withheld")
            st = str(fields.get("state_code") or state_code or "").strip().upper()
            if st and st_tax > ZERO:
                out["state_withheld_extra"][st] = out["state_withheld_extra"].get(st, ZERO) + st_tax
        elif form_type == "1098":
            out["has_1098"] = True
            out["mortgage_interest"] += _f("box1_mortgage_interest", "mortgage_interest", "interest_paid", "amount")
            out["property_taxes"] += _f("box10_property_taxes", "property_taxes", "real_estate_taxes")
        elif form_type == "1098-E":
            out["has_1098e"] = True
            out["student_loan_interest"] += _f("box1_student_loan_interest", "student_loan_interest", "amount")
        elif form_type == "5498-SA":
            out["hsa_direct_contrib"] += _f("box2_total_contributions", "direct_contributions", "hsa_deduction")
        elif form_type == "1098-T":
            out["education_credit"] += _f("estimated_credit", "education_credit")
        else:
            out["other_income"] += _f("other_income")
            out["federal_withheld_extra"] += _f("federal_withheld")

    return out


def _compute_ordinary_brackets(
    ordinary_taxable: Decimal,
    brackets: list[tuple[Decimal | None, Decimal]],
) -> tuple[Decimal, list[dict[str, Any]], Decimal]:
    """Compute progressive ordinary income tax, per-bracket breakdown, and marginal rate."""
    taxable = max(ZERO, ordinary_taxable)
    total_tax = ZERO
    prev_bound = ZERO
    marginal_rate = brackets[0][1] if brackets else ZERO
    breakdown: list[dict[str, Any]] = []

    for upper, rate in brackets:
        if taxable <= prev_bound:
            in_bracket = ZERO
        elif upper is None:
            in_bracket = taxable - prev_bound
        else:
            in_bracket = min(taxable, upper) - prev_bound

        in_bracket = max(ZERO, in_bracket)
        bracket_tax = q2(in_bracket * rate)
        if in_bracket > ZERO:
            marginal_rate = rate
        total_tax += bracket_tax
        breakdown.append(
            {
                "rate": rate,
                "rate_pct": q2(rate * HUNDRED),
                "lower": q2(prev_bound),
                "upper": q2(upper) if upper is not None else None,
                "taxable_in_bracket": q2(in_bracket),
                "tax": bracket_tax,
            }
        )
        if upper is not None:
            prev_bound = upper

    return q2(total_tax), breakdown, marginal_rate


def _compute_ltcg_tax(
    ordinary_taxable: Decimal,
    preferential_income: Decimal,
    ltcg_brackets: list[tuple[Decimal | None, Decimal]],
) -> Decimal:
    """Compute tax on long-term capital gains and qualified dividends stacked atop ordinary income."""
    pref = max(ZERO, preferential_income)
    if pref <= ZERO:
        return ZERO

    cursor = max(ZERO, ordinary_taxable)
    remaining = pref
    tax = ZERO

    for upper, rate in ltcg_brackets:
        if remaining <= ZERO:
            break
        if upper is None:
            chunk = remaining
        else:
            room = max(ZERO, upper - cursor)
            chunk = min(remaining, room)
        if chunk > ZERO:
            tax += q2(chunk * rate)
            cursor += chunk
            remaining -= chunk

    return q2(tax)


def _compute_salt_cap(agi: Decimal, filing_status: str, salt_rules: dict[str, Decimal]) -> Decimal:
    """Compute OBBBA SALT deduction cap ($40,000 MFJ phasing down to $10,000 above $500k MAGI)."""
    is_mfs = filing_status == "mfs"
    base_cap = salt_rules["cap_mfs"] if is_mfs else salt_rules["cap_default"]
    floor_cap = salt_rules["floor_mfs"] if is_mfs else salt_rules["floor_default"]
    start = salt_rules["phaseout_start_mfs"] if is_mfs else salt_rules["phaseout_start_default"]
    rate = salt_rules["phaseout_rate"]

    if agi <= start:
        return q2(base_cap)
    reduction = (agi - start) * rate
    return q2(max(floor_cap, base_cap - reduction))


def _compute_student_loan_deduction(
    interest_paid: Decimal,
    magi_before_sli: Decimal,
    filing_status: str,
    sli_rules: dict[str, Any],
) -> Decimal:
    """Compute Schedule 1 Student Loan Interest Deduction (up to $2,500 with MAGI phaseout)."""
    paid = max(ZERO, interest_paid)
    if paid <= ZERO:
        return ZERO
    bounds = sli_rules["phaseout"].get(filing_status)
    if bounds is None:
        return ZERO
    start, end = bounds
    capped = min(paid, sli_rules["max_deduction"])
    if magi_before_sli <= start:
        return q2(capped)
    if magi_before_sli >= end:
        return ZERO
    phaseout_ratio = (magi_before_sli - start) / (end - start)
    return q2(capped * (ONE - phaseout_ratio))


def _compute_child_tax_credit(
    agi: Decimal,
    filing_status: str,
    qualifying_children_under_17: int,
    other_dependents: int,
    ctc_rules: dict[str, Any],
) -> Decimal:
    """Compute federal Child Tax Credit + Other Dependent Credit after MAGI phaseout."""
    gross_credit = (
        Decimal(max(0, qualifying_children_under_17)) * ctc_rules["per_child"]
        + Decimal(max(0, other_dependents)) * ctc_rules["per_other_dependent"]
    )
    if gross_credit <= ZERO:
        return ZERO
    threshold = ctc_rules["phaseout_start"].get(filing_status, Decimal("200000"))
    if agi <= threshold:
        return q2(gross_credit)
    thousands_over = _ceil_div(agi - threshold, Decimal("1000"))
    reduction = Decimal(thousands_over) * ctc_rules["phaseout_per_1000"]
    return q2(max(ZERO, gross_credit - reduction))


def _compute_dependent_care_credit_2441(
    agi: Decimal,
    qualifying_children_under_13: int,
    care_expenses: Decimal,
    fsa_dependent_care: Decimal,
    care_rules: dict[str, Decimal],
) -> Decimal:
    """Compute Form 2441 Child & Dependent Care Credit (net of pre-tax Dependent Care FSA)."""
    if qualifying_children_under_13 <= 0 or care_expenses <= ZERO:
        return ZERO
    expense_cap = (
        care_rules["max_expense_one"]
        if qualifying_children_under_13 == 1
        else care_rules["max_expense_two_plus"]
    )
    remaining_cap = max(ZERO, expense_cap - max(ZERO, fsa_dependent_care))
    eligible_expenses = min(max(ZERO, care_expenses), remaining_cap)
    if eligible_expenses <= ZERO:
        return ZERO

    if agi <= care_rules["agi_floor"]:
        rate = care_rules["max_rate"]
    elif agi > care_rules["agi_ceiling"]:
        rate = care_rules["min_rate"]
    else:
        steps = _ceil_div(agi - care_rules["agi_floor"], care_rules["agi_step"])
        rate = max(care_rules["min_rate"], care_rules["max_rate"] - (Decimal("0.01") * Decimal(steps)))

    return q2(eligible_expenses * rate)


def _compute_state_worksheet(
    *,
    entry: dict[str, Any],
    tax_year: int,
    filing_status: str,
    federal_agi: Decimal,
    federal_standard_deduction: Decimal,
    federal_itemized_excl_state_income_tax: Decimal,
    dep_counts: dict[str, int],
    state_529_contrib: Decimal,
    other_state_deduction: Decimal,
    other_state_credit: Decimal,
    state_withheld: Decimal,
    rules: dict[str, Any],
) -> dict[str, Any]:
    """Compute a single state tax worksheet (Idaho Form 40/43, Utah TC-40/TC-40B, or fallback)."""
    state_code = str(entry.get("state") or "ID").strip().upper()
    share_raw = to_decimal(entry.get("income_share"), ONE)
    income_share = max(ZERO, min(ONE, share_raw))
    is_part_year = income_share < ONE
    start_date = str(entry.get("start_date") or f"{tax_year}-01-01")
    end_date = str(entry.get("end_date") or f"{tax_year}-12-31")
    allocated_agi = q2(federal_agi * income_share)
    state_name = _STATE_NAMES.get(state_code, state_code)
    taxpayer_count = 2 if filing_status == "mfj" else 1
    total_dependents = dep_counts["total_dependents"]
    children_under_17 = dep_counts["qualifying_children_under_17"]

    if state_code == "ID":
        id_rules = rules["states"]["ID"]
        flat_rate: Decimal = id_rules["flat_rate"]
        form_name = "Form 43 (Part-Year)" if is_part_year else "Form 40"
        base_deduction = max(federal_standard_deduction, federal_itemized_excl_state_income_tax)
        allocated_deduction = q2(base_deduction * income_share)
        cap_529 = id_rules["529_deduction_cap"].get(filing_status, Decimal("6000"))
        deduction_529 = q2(min(max(ZERO, state_529_contrib), cap_529))
        other_ded = q2(max(ZERO, other_state_deduction))
        total_deductions = q2(allocated_deduction + deduction_529 + other_ded)

        taxable_income = q2(max(ZERO, allocated_agi - total_deductions))
        gross_tax = q2(taxable_income * flat_rate)

        idaho_ctc = q2(Decimal(children_under_17) * id_rules["child_tax_credit"] * income_share)
        idaho_grocery = q2(
            Decimal(taxpayer_count + total_dependents)
            * id_rules["grocery_credit_per_person"]
            * income_share
        )
        other_cr = q2(max(ZERO, other_state_credit))
        tax_after_nonref = max(ZERO, gross_tax - idaho_ctc - other_cr)
        net_tax = q2(tax_after_nonref - idaho_grocery)
        total_credits = q2(idaho_ctc + idaho_grocery + other_cr)
        refund_or_owed = q2(state_withheld - net_tax)
        eff_rate = _q4(max(ZERO, net_tax) / allocated_agi) if allocated_agi > ZERO else ZERO

        return {
            "state": "ID",
            "state_name": state_name,
            "form_name": form_name,
            "is_part_year": is_part_year,
            "start_date": start_date,
            "end_date": end_date,
            "income_share": _q4(income_share),
            "flat_rate": flat_rate,
            "gross_agi": q2(federal_agi),
            "allocated_agi": allocated_agi,
            "standard_or_itemized_deduction": allocated_deduction,
            "state_529_contribution": q2(max(ZERO, state_529_contrib)),
            "state_529_deduction": deduction_529,
            "other_state_deductions": other_ded,
            "total_state_deductions": total_deductions,
            "taxable_income": taxable_income,
            "gross_tax": gross_tax,
            "credits_breakdown": {
                "idaho_child_tax_credit": idaho_ctc,
                "idaho_grocery_credit": idaho_grocery,
                "other_state_credits": other_cr,
            },
            "total_credits": total_credits,
            "net_tax": net_tax,
            "state_withheld": q2(state_withheld),
            "state_refund_or_owed": refund_or_owed,
            "effective_rate": eff_rate,
        }

    if state_code == "UT":
        ut_rules = rules["states"]["UT"]
        flat_rate = ut_rules["flat_rate"]
        form_name = "Form TC-40B (Part-Year)" if is_part_year else "Form TC-40"
        other_ded = q2(max(ZERO, other_state_deduction))
        full_year_taxable = q2(max(ZERO, federal_agi - other_ded))
        allocated_taxable = q2(full_year_taxable * income_share)
        gross_tax = q2(allocated_taxable * flat_rate)

        # Utah Taxpayer Tax Credit: 6% of (Federal Std/Itemized excl. state income tax + $2,046 * dependents)
        # phased out by 1.3% of full-year Utah taxable income over filing-status threshold, then apportioned.
        ut_deduction_base = max(federal_standard_deduction, federal_itemized_excl_state_income_tax)
        dep_exemption_total = Decimal(total_dependents) * ut_rules["dependent_exemption"]
        base_taxpayer_credit = (ut_deduction_base + dep_exemption_total) * ut_rules["taxpayer_credit_rate"]
        threshold = ut_rules["taxpayer_credit_threshold"].get(filing_status, Decimal("18468"))
        excess_over_threshold = max(ZERO, full_year_taxable - threshold)
        phaseout = excess_over_threshold * ut_rules["taxpayer_credit_phaseout_rate"]
        full_year_taxpayer_credit = max(ZERO, base_taxpayer_credit - phaseout)
        utah_taxpayer_credit = q2(full_year_taxpayer_credit * income_share)

        # Utah my529 Credit: 4.5% of contributions up to $4,820 MFJ ($2,410 single) per beneficiary.
        beneficiary_count = max(1, total_dependents)
        my529_cap = (
            ut_rules["my529_cap_per_beneficiary"].get(filing_status, Decimal("2410"))
            * Decimal(beneficiary_count)
        )
        eligible_529 = min(max(ZERO, state_529_contrib), my529_cap)
        utah_my529_credit = q2(eligible_529 * ut_rules["my529_credit_rate"])

        other_cr = q2(max(ZERO, other_state_credit))
        total_credits = q2(utah_taxpayer_credit + utah_my529_credit + other_cr)
        net_tax = q2(max(ZERO, gross_tax - total_credits))
        refund_or_owed = q2(state_withheld - net_tax)
        eff_rate = _q4(net_tax / allocated_agi) if allocated_agi > ZERO else ZERO

        return {
            "state": "UT",
            "state_name": state_name,
            "form_name": form_name,
            "is_part_year": is_part_year,
            "start_date": start_date,
            "end_date": end_date,
            "income_share": _q4(income_share),
            "flat_rate": flat_rate,
            "gross_agi": q2(federal_agi),
            "allocated_agi": allocated_agi,
            "standard_or_itemized_deduction": ZERO,
            "state_529_contribution": q2(max(ZERO, state_529_contrib)),
            "state_529_deduction": ZERO,
            "other_state_deductions": other_ded,
            "total_state_deductions": other_ded,
            "taxable_income": allocated_taxable,
            "gross_tax": gross_tax,
            "credits_breakdown": {
                "utah_taxpayer_credit": utah_taxpayer_credit,
                "utah_my529_credit": utah_my529_credit,
                "other_state_credits": other_cr,
            },
            "total_credits": total_credits,
            "net_tax": net_tax,
            "state_withheld": q2(state_withheld),
            "state_refund_or_owed": refund_or_owed,
            "effective_rate": eff_rate,
        }

    # Generic fallback for other state codes (0% for no-income-tax states, 5% placeholder otherwise)
    flat_rate = ZERO if state_code in _NO_INCOME_TAX_STATES else Decimal("0.05")
    form_name = "No State Income Tax" if flat_rate == ZERO else f"{state_code} State Estimate"
    allocated_deduction = q2(federal_standard_deduction * income_share) if flat_rate > ZERO else ZERO
    other_ded = q2(max(ZERO, other_state_deduction))
    taxable_income = q2(max(ZERO, allocated_agi - allocated_deduction - other_ded)) if flat_rate > ZERO else ZERO
    gross_tax = q2(taxable_income * flat_rate)
    other_cr = q2(max(ZERO, other_state_credit))
    net_tax = q2(max(ZERO, gross_tax - other_cr))
    refund_or_owed = q2(state_withheld - net_tax)
    eff_rate = _q4(net_tax / allocated_agi) if allocated_agi > ZERO else ZERO

    return {
        "state": state_code,
        "state_name": state_name,
        "form_name": form_name,
        "is_part_year": is_part_year,
        "start_date": start_date,
        "end_date": end_date,
        "income_share": _q4(income_share),
        "flat_rate": flat_rate,
        "gross_agi": q2(federal_agi),
        "allocated_agi": allocated_agi,
        "standard_or_itemized_deduction": allocated_deduction,
        "state_529_contribution": q2(max(ZERO, state_529_contrib)),
        "state_529_deduction": ZERO,
        "other_state_deductions": other_ded,
        "total_state_deductions": q2(allocated_deduction + other_ded),
        "taxable_income": taxable_income,
        "gross_tax": gross_tax,
        "credits_breakdown": {"other_state_credits": other_cr},
        "total_credits": other_cr,
        "net_tax": net_tax,
        "state_withheld": q2(state_withheld),
        "state_refund_or_owed": refund_or_owed,
        "effective_rate": eff_rate,
    }


def _evaluate_tax_scenario(
    *,
    tax_year: int,
    rules: dict[str, Any],
    filing_status: str,
    dep_counts: dict[str, int],
    residency_list: list[dict[str, Any]],
    overrides: dict[str, Any],
    income_inputs: dict[str, Any],
    deduction_inputs: dict[str, Any],
    docs: dict[str, Any],
    active_adjustments: list[dict[str, Any]],
) -> dict[str, Any]:
    """Run one full Federal Form 1040 + Multi-State pass with a specific set of active adjustments."""
    # 1. Base income inputs (prefer authoritative W-2 docs if present, then income_inputs, then overrides)
    if docs["has_w2"]:
        wages = docs["w2_wages"]
        fed_withheld = docs["w2_federal_withheld"] + docs["federal_withheld_extra"]
        state_withheld_map: dict[str, Decimal] = dict(docs["w2_state_withheld"])
        for st, val in docs["state_withheld_extra"].items():
            state_withheld_map[st] = state_withheld_map.get(st, ZERO) + val
    else:
        wages = to_decimal(income_inputs.get("wages", income_inputs.get("w2_wages")))
        fed_withheld = to_decimal(income_inputs.get("federal_withheld")) + docs["federal_withheld_extra"]
        raw_sw = income_inputs.get("state_withheld_by_state")
        if isinstance(raw_sw, dict):
            state_withheld_map = {str(k).upper(): to_decimal(v) for k, v in raw_sw.items()}
        else:
            state_withheld_map = {}
            flat_sw = to_decimal(income_inputs.get("state_withheld"))
            if flat_sw > ZERO and residency_list:
                for entry in residency_list:
                    st = str(entry.get("state") or "ID").upper()
                    share = max(ZERO, min(ONE, to_decimal(entry.get("income_share"), ONE)))
                    state_withheld_map[st] = state_withheld_map.get(st, ZERO) + q2(flat_sw * share)
        for st, val in docs["state_withheld_extra"].items():
            state_withheld_map[st] = state_withheld_map.get(st, ZERO) + val

    taxable_interest = to_decimal(income_inputs.get("taxable_interest")) + docs["taxable_interest"]
    ordinary_dividends = to_decimal(income_inputs.get("ordinary_dividends")) + docs["ordinary_dividends"]
    qualified_dividends = to_decimal(income_inputs.get("qualified_dividends")) + docs["qualified_dividends"]
    short_term_cap_gains = to_decimal(income_inputs.get("short_term_cap_gains")) + docs["short_term_cap_gains"]
    long_term_cap_gains = to_decimal(income_inputs.get("long_term_cap_gains")) + docs["long_term_cap_gains"]
    other_income = to_decimal(income_inputs.get("other_income")) + docs["other_income"]

    # 2. Base deductions & credits inputs
    hsa_deduction = to_decimal(deduction_inputs.get("hsa_deduction")) + docs["hsa_direct_contrib"]
    student_loan_interest_paid = (
        docs["student_loan_interest"]
        if docs["has_1098e"]
        else to_decimal(deduction_inputs.get("student_loan_interest"))
    )
    other_above_the_line = to_decimal(deduction_inputs.get("other_adjustments"))

    mortgage_interest = (
        docs["mortgage_interest"]
        if docs["has_1098"]
        else to_decimal(deduction_inputs.get("mortgage_interest"))
    )
    property_taxes = to_decimal(deduction_inputs.get("property_taxes")) + docs["property_taxes"]
    total_state_withheld_base = sum(state_withheld_map.values(), ZERO)
    state_local_income_taxes = to_decimal(
        deduction_inputs.get("state_local_income_taxes"),
        total_state_withheld_base,
    )
    charitable = to_decimal(deduction_inputs.get("charitable"))
    medical_raw = to_decimal(deduction_inputs.get("medical_expenses"))
    other_itemized = to_decimal(deduction_inputs.get("other_itemized"))
    care_expenses = to_decimal(deduction_inputs.get("dependent_care_expenses"))
    fsa_dependent_care = max(
        to_decimal(income_inputs.get("fsa_dependent_care")),
        to_decimal(deduction_inputs.get("fsa_dependent_care")),
        docs["w2_fsa_dependent_care"],
    )
    other_credits = to_decimal(deduction_inputs.get("other_credits")) + docs["education_credit"]

    state_529_map: dict[str, Decimal] = {}
    raw_529 = deduction_inputs.get("state_529_contribs")
    if isinstance(raw_529, dict):
        for k, v in raw_529.items():
            state_529_map[str(k).upper()] = to_decimal(v)
    if "idaho_529_contrib" in deduction_inputs:
        state_529_map["ID"] = state_529_map.get("ID", ZERO) + to_decimal(deduction_inputs.get("idaho_529_contrib"))
    if "utah_529_contrib" in deduction_inputs:
        state_529_map["UT"] = state_529_map.get("UT", ZERO) + to_decimal(deduction_inputs.get("utah_529_contrib"))

    state_other_ded_map: dict[str, Decimal] = {}
    state_other_credit_map: dict[str, Decimal] = {}

    # 3. Apply explicit profile overrides
    if overrides:
        if "wages" in overrides and overrides["wages"] not in (None, ""):
            wages = to_decimal(overrides["wages"])
        if "federal_withheld" in overrides and overrides["federal_withheld"] not in (None, ""):
            fed_withheld = to_decimal(overrides["federal_withheld"])
        if "state_withheld" in overrides and overrides["state_withheld"] not in (None, ""):
            ov_sw = overrides["state_withheld"]
            if isinstance(ov_sw, dict):
                for k, v in ov_sw.items():
                    state_withheld_map[str(k).upper()] = to_decimal(v)
            else:
                flat_ov = to_decimal(ov_sw)
                state_withheld_map = {}
                for entry in residency_list:
                    st = str(entry.get("state") or "ID").upper()
                    share = max(ZERO, min(ONE, to_decimal(entry.get("income_share"), ONE)))
                    state_withheld_map[st] = q2(flat_ov * share)
        if "taxable_interest" in overrides and overrides["taxable_interest"] not in (None, ""):
            taxable_interest = to_decimal(overrides["taxable_interest"])
        if "ordinary_dividends" in overrides and overrides["ordinary_dividends"] not in (None, ""):
            ordinary_dividends = to_decimal(overrides["ordinary_dividends"])
        if "qualified_dividends" in overrides and overrides["qualified_dividends"] not in (None, ""):
            qualified_dividends = to_decimal(overrides["qualified_dividends"])
        if "short_term_cap_gains" in overrides and overrides["short_term_cap_gains"] not in (None, ""):
            short_term_cap_gains = to_decimal(overrides["short_term_cap_gains"])
        if "long_term_cap_gains" in overrides and overrides["long_term_cap_gains"] not in (None, ""):
            long_term_cap_gains = to_decimal(overrides["long_term_cap_gains"])
        if "other_income" in overrides and overrides["other_income"] not in (None, ""):
            other_income = to_decimal(overrides["other_income"])
        if "hsa_deduction" in overrides and overrides["hsa_deduction"] not in (None, ""):
            hsa_deduction = to_decimal(overrides["hsa_deduction"])
        if "student_loan_interest" in overrides and overrides["student_loan_interest"] not in (None, ""):
            student_loan_interest_paid = to_decimal(overrides["student_loan_interest"])
        if "other_adjustments" in overrides and overrides["other_adjustments"] not in (None, ""):
            other_above_the_line = to_decimal(overrides["other_adjustments"])
        if "mortgage_interest" in overrides and overrides["mortgage_interest"] not in (None, ""):
            mortgage_interest = to_decimal(overrides["mortgage_interest"])
        if "property_taxes" in overrides and overrides["property_taxes"] not in (None, ""):
            property_taxes = to_decimal(overrides["property_taxes"])
        if "state_local_income_taxes" in overrides and overrides["state_local_income_taxes"] not in (None, ""):
            state_local_income_taxes = to_decimal(overrides["state_local_income_taxes"])
        if "charitable" in overrides and overrides["charitable"] not in (None, ""):
            charitable = to_decimal(overrides["charitable"])
        if "medical_expenses" in overrides and overrides["medical_expenses"] not in (None, ""):
            medical_raw = to_decimal(overrides["medical_expenses"])
        if "dependent_care_expenses" in overrides and overrides["dependent_care_expenses"] not in (None, ""):
            care_expenses = to_decimal(overrides["dependent_care_expenses"])
        if "fsa_dependent_care" in overrides and overrides["fsa_dependent_care"] not in (None, ""):
            fsa_dependent_care = to_decimal(overrides["fsa_dependent_care"])
        if "other_credits" in overrides and overrides["other_credits"] not in (None, ""):
            other_credits = to_decimal(overrides["other_credits"])
        if "idaho_529_contrib" in overrides and overrides["idaho_529_contrib"] not in (None, ""):
            state_529_map["ID"] = to_decimal(overrides["idaho_529_contrib"])
        if "utah_529_contrib" in overrides and overrides["utah_529_contrib"] not in (None, ""):
            state_529_map["UT"] = to_decimal(overrides["utah_529_contrib"])
        if isinstance(overrides.get("state_529_contribs"), dict):
            for k, v in overrides["state_529_contribs"].items():
                state_529_map[str(k).upper()] = to_decimal(v)

    # 4. Apply active tax adjustments
    primary_state = str(residency_list[0].get("state") or "ID").upper() if residency_list else "ID"
    for adj in active_adjustments:
        adj_type = str(adj.get("adjustment_type") or "").strip().lower()
        amt = max(ZERO, to_decimal(adj.get("amount")))
        st = str(adj.get("state_code") or "").strip().upper()
        if amt <= ZERO:
            continue
        if adj_type == "pretax_401k":
            wages = max(ZERO, wages - amt)
        elif adj_type == "hsa_contrib":
            hsa_deduction += amt
        elif adj_type == "state_529":
            target_st = st or primary_state
            state_529_map[target_st] = state_529_map.get(target_st, ZERO) + amt
        elif adj_type == "dependent_care_2441":
            care_expenses += amt
        elif adj_type == "charitable":
            charitable += amt
        elif adj_type == "mortgage_interest":
            mortgage_interest += amt
        elif adj_type == "student_loan_interest":
            student_loan_interest_paid += amt
        elif adj_type == "other_deduction":
            if st:
                state_other_ded_map[st] = state_other_ded_map.get(st, ZERO) + amt
            else:
                other_above_the_line += amt
        elif adj_type == "other_credit":
            if st:
                state_other_credit_map[st] = state_other_credit_map.get(st, ZERO) + amt
            else:
                other_credits += amt
        elif adj_type == "w4_extra_withholding":
            if st:
                state_withheld_map[st] = state_withheld_map.get(st, ZERO) + amt
            else:
                fed_withheld += amt

    # 5. Form 1040 Income Lines
    line_1a_wages = q2(max(ZERO, wages))
    line_2b_taxable_interest = q2(max(ZERO, taxable_interest))
    line_3b_ordinary_dividends = q2(max(ZERO, ordinary_dividends))
    line_3a_qualified_dividends = q2(min(max(ZERO, qualified_dividends), line_3b_ordinary_dividends))

    raw_cap_gains = short_term_cap_gains + long_term_cap_gains
    cap_loss_limit = Decimal("-1500") if filing_status == "mfs" else Decimal("-3000")
    line_7_cap_gains = q2(max(cap_loss_limit, raw_cap_gains))
    net_positive_ltcg = max(ZERO, long_term_cap_gains + min(ZERO, short_term_cap_gains))
    line_8_other_income = q2(other_income)

    line_9_total_income = q2(
        max(
            ZERO,
            line_1a_wages
            + line_2b_taxable_interest
            + line_3b_ordinary_dividends
            + line_7_cap_gains
            + line_8_other_income,
        )
    )

    # 6. Schedule 1 Above-the-Line Adjustments -> Line 11 AGI
    hsa_adj = q2(max(ZERO, hsa_deduction))
    other_atl = q2(max(ZERO, other_above_the_line))
    magi_before_sli = max(ZERO, line_9_total_income - hsa_adj - other_atl)
    sli_deduction = _compute_student_loan_deduction(
        student_loan_interest_paid,
        magi_before_sli,
        filing_status,
        rules["student_loan_interest"],
    )
    line_10_adjustments = q2(hsa_adj + sli_deduction + other_atl)
    line_11_agi = q2(max(ZERO, line_9_total_income - line_10_adjustments))

    # 7. Standard vs Itemized Deduction (Line 12)
    standard_deduction = q2(rules["standard_deduction"][filing_status])
    salt_raw = q2(max(ZERO, property_taxes) + max(ZERO, state_local_income_taxes))
    salt_cap = _compute_salt_cap(line_11_agi, filing_status, rules["salt"])
    salt_capped = q2(min(salt_raw, salt_cap))

    medical_floor = q2(line_11_agi * rules["medical_agi_floor_rate"])
    medical_deductible = q2(max(ZERO, medical_raw - medical_floor))

    mortgage_int_q = q2(max(ZERO, mortgage_interest))
    charitable_q = q2(max(ZERO, charitable))
    other_itemized_q = q2(max(ZERO, other_itemized))

    itemized_deduction = q2(
        mortgage_int_q + salt_capped + charitable_q + medical_deductible + other_itemized_q
    )

    force_method = str(overrides.get("force_deduction_method") or "").strip().lower() if overrides else ""
    if force_method == "itemized":
        deduction_winner = "itemized"
        line_12_deduction = itemized_deduction
    elif force_method == "standard":
        deduction_winner = "standard"
        line_12_deduction = standard_deduction
    elif itemized_deduction > standard_deduction:
        deduction_winner = "itemized"
        line_12_deduction = itemized_deduction
    else:
        deduction_winner = "standard"
        line_12_deduction = standard_deduction

    # For state conformity (Idaho / Utah): itemized deduction excluding state/local income tax
    salt_excl_state_income = q2(min(max(ZERO, property_taxes), salt_cap))
    federal_itemized_excl_state_income_tax = q2(
        mortgage_int_q + salt_excl_state_income + charitable_q + medical_deductible + other_itemized_q
    )

    # 8. Line 15 Taxable Income & Line 16 Tax (Ordinary + LTCG Stacking)
    line_15_taxable_income = q2(max(ZERO, line_11_agi - line_12_deduction))
    preferential_income = min(line_15_taxable_income, line_3a_qualified_dividends + net_positive_ltcg)
    ordinary_taxable = max(ZERO, line_15_taxable_income - preferential_income)

    ordinary_tax, bracket_breakdown, marginal_rate = _compute_ordinary_brackets(
        ordinary_taxable,
        rules["federal_brackets"][filing_status],
    )
    ltcg_tax = _compute_ltcg_tax(
        ordinary_taxable,
        preferential_income,
        rules["ltcg_brackets"][filing_status],
    )
    line_16_tax = q2(ordinary_tax + ltcg_tax)

    # 9. Federal Tax Credits -> Line 24 Total Tax & Line 25 Withheld
    child_tax_credit = _compute_child_tax_credit(
        line_11_agi,
        filing_status,
        dep_counts["qualifying_children_under_17"],
        dep_counts["other_dependents"],
        rules["child_tax_credit"],
    )
    dependent_care_credit_2441 = _compute_dependent_care_credit_2441(
        line_11_agi,
        dep_counts["qualifying_children_under_13"],
        care_expenses,
        fsa_dependent_care,
        rules["dependent_care_2441"],
    )
    other_credits_q = q2(max(ZERO, other_credits))
    total_credits = q2(child_tax_credit + dependent_care_credit_2441 + other_credits_q)

    line_24_total_tax = q2(max(ZERO, line_16_tax - total_credits))
    line_25_withheld = q2(max(ZERO, fed_withheld))
    federal_refund_or_owed = q2(line_25_withheld - line_24_total_tax)
    effective_rate = _q4(line_24_total_tax / line_9_total_income) if line_9_total_income > ZERO else ZERO

    federal_result = {
        "line_1a_wages": line_1a_wages,
        "line_2b_taxable_interest": line_2b_taxable_interest,
        "line_3a_qualified_dividends": line_3a_qualified_dividends,
        "line_3b_ordinary_dividends": line_3b_ordinary_dividends,
        "line_7_cap_gains": line_7_cap_gains,
        "line_8_other_income": line_8_other_income,
        "line_9_total_income": line_9_total_income,
        "line_10_adjustments": line_10_adjustments,
        "adjustments_breakdown": {
            "hsa_deduction": hsa_adj,
            "student_loan_interest": sli_deduction,
            "other_above_the_line": other_atl,
        },
        "line_11_agi": line_11_agi,
        "standard_deduction": standard_deduction,
        "itemized_deduction": itemized_deduction,
        "deduction_winner": deduction_winner,
        "itemized_breakdown": {
            "mortgage_interest": mortgage_int_q,
            "salt_raw": salt_raw,
            "salt_cap": salt_cap,
            "salt_capped": salt_capped,
            "charitable": charitable_q,
            "medical_raw": q2(max(ZERO, medical_raw)),
            "medical_deductible": medical_deductible,
            "other_itemized": other_itemized_q,
        },
        "line_12_deduction": line_12_deduction,
        "line_15_taxable_income": line_15_taxable_income,
        "ordinary_tax": ordinary_tax,
        "ltcg_tax": ltcg_tax,
        "line_16_tax": line_16_tax,
        "bracket_breakdown": bracket_breakdown,
        "marginal_rate": marginal_rate,
        "effective_rate": effective_rate,
        "child_tax_credit": child_tax_credit,
        "dependent_care_credit_2441": dependent_care_credit_2441,
        "other_credits": other_credits_q,
        "total_credits": total_credits,
        "line_24_total_tax": line_24_total_tax,
        "line_25_withheld": line_25_withheld,
        "federal_refund_or_owed": federal_refund_or_owed,
    }

    # 10. Multi-State Worksheets
    state_results: list[dict[str, Any]] = []
    for entry in residency_list:
        st = str(entry.get("state") or "ID").strip().upper()
        state_results.append(
            _compute_state_worksheet(
                entry=entry,
                tax_year=tax_year,
                filing_status=filing_status,
                federal_agi=line_11_agi,
                federal_standard_deduction=standard_deduction,
                federal_itemized_excl_state_income_tax=federal_itemized_excl_state_income_tax,
                dep_counts=dep_counts,
                state_529_contrib=state_529_map.get(st, ZERO),
                other_state_deduction=state_other_ded_map.get(st, ZERO),
                other_state_credit=state_other_credit_map.get(st, ZERO),
                state_withheld=state_withheld_map.get(st, ZERO),
                rules=rules,
            )
        )

    total_state_tax = q2(sum((s["net_tax"] for s in state_results), ZERO))
    total_state_withheld = q2(sum((s["state_withheld"] for s in state_results), ZERO))
    total_state_refund_or_owed = q2(sum((s["state_refund_or_owed"] for s in state_results), ZERO))
    combined_tax = q2(line_24_total_tax + total_state_tax)
    combined_withheld = q2(line_25_withheld + total_state_withheld)
    combined_refund_or_owed = q2(federal_refund_or_owed + total_state_refund_or_owed)
    combined_eff_rate = (
        _q4(max(ZERO, combined_tax) / line_9_total_income) if line_9_total_income > ZERO else ZERO
    )

    return {
        "federal": federal_result,
        "states": state_results,
        "combined": {
            "total_federal_tax": line_24_total_tax,
            "total_state_tax": total_state_tax,
            "total_tax": combined_tax,
            "total_withheld": combined_withheld,
            "total_state_withheld": total_state_withheld,
            "state_refund_or_owed": total_state_refund_or_owed,
            "combined_refund_or_owed": combined_refund_or_owed,
            "combined_effective_rate": combined_eff_rate,
        },
    }


def _compute_w4_tuner(federal_refund_or_owed: Decimal, remaining_pay_periods: int) -> dict[str, Any]:
    """Compute actionable Form W-4 Step 4(c) / Step 3 withholding recommendations."""
    gap = q2(federal_refund_or_owed)
    periods = max(1, int(remaining_pay_periods))

    if abs(gap) <= W4_TOLERANCE:
        status = "on_target"
        step4c = Decimal("0.00")
        step3 = Decimal("0.00")
        guidance = (
            f"Federal withholding is on target (projected {'refund' if gap >= ZERO else 'balance due'} "
            f"of ${abs(gap):,.2f}, within the ±$250 sweet spot). No Form W-4 changes needed."
        )
    elif gap < -W4_TOLERANCE:
        status = "under_withheld"
        shortfall = abs(gap)
        step4c = q2(shortfall / Decimal(periods))
        step3 = Decimal("0.00")
        guidance = (
            f"Projected to owe ${shortfall:,.2f} in federal tax. Add ${step4c:,.2f} per paycheck "
            f"on Form W-4 Step 4(c) (Extra Withholding) across the remaining {periods} pay "
            f"period{'s' if periods != 1 else ''} to reach break-even."
        )
    else:
        status = "over_withheld"
        step4c = Decimal("0.00")
        step3 = q2(gap)
        per_check_boost = q2(gap / Decimal(periods))
        guidance = (
            f"Projected federal refund of ${gap:,.2f} (over-withholding by ~${per_check_boost:,.2f}/paycheck). "
            f"Increase Form W-4 Step 3 (Claim Dependents / Credits) by ${step3:,.2f} annually—or reduce "
            f"existing Step 4(c) extra withholding—to keep more cash in each paycheck."
        )

    return {
        "federal_gap": gap,
        "remaining_pay_periods": periods,
        "recommended_step4c_extra_per_paycheck": step4c,
        "recommended_step3_credit_adjustment": step3,
        "status": status,
        "guidance": guidance,
    }


def compute_full_tax_estimate(
    tax_year: int,
    profile: dict[str, Any] | None,
    income_inputs: dict[str, Any] | None,
    deduction_inputs: dict[str, Any] | None,
    document_inputs: dict[str, Any] | list[dict[str, Any]] | None = None,
    adjustments: list[dict[str, Any]] | None = None,
    remaining_pay_periods: int = 1,
) -> dict[str, Any]:
    """Compute complete Federal Form 1040, Idaho/Utah state worksheets, W-4 tuner, and strategy savings."""
    yr = int(tax_year)
    rules_year, rules = get_tax_year_rules(yr)

    prof = profile or {}
    filing_status = _normalize_filing_status(prof.get("filing_status"))
    dep_counts = _classify_dependents(yr, prof.get("dependents"))

    raw_residency = prof.get("state_residency")
    if isinstance(raw_residency, list) and len(raw_residency) > 0:
        residency_list = [r for r in raw_residency if isinstance(r, dict)]
    else:
        residency_list = [
            {
                "state": "ID",
                "start_date": f"{yr}-01-01",
                "end_date": f"{yr}-12-31",
                "income_share": 1.0,
            }
        ]
    if not residency_list:
        residency_list = [
            {
                "state": "ID",
                "start_date": f"{yr}-01-01",
                "end_date": f"{yr}-12-31",
                "income_share": 1.0,
            }
        ]

    overrides = prof.get("overrides") if isinstance(prof.get("overrides"), dict) else {}
    inc = income_inputs or {}
    ded = deduction_inputs or {}
    docs = _aggregate_documents(document_inputs)
    all_adjustments = [a for a in (adjustments or []) if isinstance(a, dict)]
    applied_adjustments = [a for a in all_adjustments if bool(a.get("is_applied"))]

    # Baseline evaluation (without applied tax adjustments)
    baseline_eval = _evaluate_tax_scenario(
        tax_year=yr,
        rules=rules,
        filing_status=filing_status,
        dep_counts=dep_counts,
        residency_list=residency_list,
        overrides=overrides,
        income_inputs=inc,
        deduction_inputs=ded,
        docs=docs,
        active_adjustments=[],
    )

    # Strategy evaluation (with all is_applied=True adjustments)
    if applied_adjustments:
        active_eval = _evaluate_tax_scenario(
            tax_year=yr,
            rules=rules,
            filing_status=filing_status,
            dep_counts=dep_counts,
            residency_list=residency_list,
            overrides=overrides,
            income_inputs=inc,
            deduction_inputs=ded,
            docs=docs,
            active_adjustments=applied_adjustments,
        )
    else:
        active_eval = baseline_eval

    federal_savings = q2(
        baseline_eval["federal"]["line_24_total_tax"] - active_eval["federal"]["line_24_total_tax"]
    )
    state_savings = q2(
        baseline_eval["combined"]["total_state_tax"] - active_eval["combined"]["total_state_tax"]
    )
    total_savings = q2(federal_savings + state_savings)

    w4_tuner = _compute_w4_tuner(
        active_eval["federal"]["federal_refund_or_owed"],
        remaining_pay_periods=remaining_pay_periods,
    )

    return {
        "tax_year": yr,
        "rules_year": rules_year,
        "filing_status": filing_status,
        **dep_counts,
        "federal": active_eval["federal"],
        "states": active_eval["states"],
        "combined": active_eval["combined"],
        "w4_tuner": w4_tuner,
        "baseline": {
            "federal_total_tax": baseline_eval["federal"]["line_24_total_tax"],
            "federal_refund_or_owed": baseline_eval["federal"]["federal_refund_or_owed"],
            "state_total_tax": baseline_eval["combined"]["total_state_tax"],
            "state_refund_or_owed": baseline_eval["combined"]["state_refund_or_owed"],
            "combined_total_tax": baseline_eval["combined"]["total_tax"],
            "combined_refund_or_owed": baseline_eval["combined"]["combined_refund_or_owed"],
        },
        "strategy_impact": {
            "federal_savings": federal_savings,
            "state_savings": state_savings,
            "total_savings": total_savings,
            "applied_count": len(applied_adjustments),
            "applied_titles": [str(a.get("title") or "") for a in applied_adjustments],
        },
        "irs_limits": dict(rules["irs_limits"]),
    }


def estimate_single_adjustment_savings(
    *,
    tax_year: int,
    profile: dict[str, Any] | None,
    income_inputs: dict[str, Any] | None,
    deduction_inputs: dict[str, Any] | None,
    document_inputs: dict[str, Any] | list[dict[str, Any]] | None,
    candidate_adjustment: dict[str, Any],
    existing_adjustments: list[dict[str, Any]] | None = None,
) -> tuple[Decimal, Decimal]:
    """Compute exact marginal ``(federal_savings, state_savings)`` of adding one tax adjustment."""
    applied_base = [
        a for a in (existing_adjustments or []) if isinstance(a, dict) and bool(a.get("is_applied"))
    ]
    before = compute_full_tax_estimate(
        tax_year=tax_year,
        profile=profile,
        income_inputs=income_inputs,
        deduction_inputs=deduction_inputs,
        document_inputs=document_inputs,
        adjustments=applied_base,
    )
    candidate_applied = {**candidate_adjustment, "is_applied": True}
    after = compute_full_tax_estimate(
        tax_year=tax_year,
        profile=profile,
        income_inputs=income_inputs,
        deduction_inputs=deduction_inputs,
        document_inputs=document_inputs,
        adjustments=[*applied_base, candidate_applied],
    )
    fed_savings = q2(before["federal"]["line_24_total_tax"] - after["federal"]["line_24_total_tax"])
    state_savings = q2(before["combined"]["total_state_tax"] - after["combined"]["total_state_tax"])
    return max(ZERO, fed_savings), max(ZERO, state_savings)
