"""Finance, bank sync, importer, reconciliation, and Gemini AI services."""

from __future__ import annotations

from budget.services.calculators import (
    calculate_debt_payoff,
    calculate_gas_budget,
    calculate_mortgage_amortization,
    calculate_retirement_projection,
    compute_monthly_outgoing_summary,
)
from budget.services.gemini_service import (
    GeminiError,
    build_financial_context_snapshot,
    chat_financial_advisor,
    decrypt_secret,
    encrypt_secret,
    generate_ai_insights,
    parse_bill_document,
    parse_receipt_image,
    resolve_gemini_config,
)
from budget.services.importers import (
    import_family_budget_xlsx_to_db,
    import_transactions_to_db,
    parse_csv_transactions,
    parse_family_budget_xlsx,
    parse_ofx_qfx,
)
from budget.services.reconciler import (
    apply_categorization_rules,
    auto_match_recurring_bills,
    detect_and_pair_transfers,
    match_receipt_to_transaction,
)
from budget.services.simplefin import (
    SimpleFINError,
    claim_setup_token,
    fetch_accounts,
    infer_account_type,
    sync_simplefin_to_db,
)

__all__ = [
    "GeminiError",
    "SimpleFINError",
    "apply_categorization_rules",
    "auto_match_recurring_bills",
    "build_financial_context_snapshot",
    "calculate_debt_payoff",
    "calculate_gas_budget",
    "calculate_mortgage_amortization",
    "calculate_retirement_projection",
    "chat_financial_advisor",
    "claim_setup_token",
    "compute_monthly_outgoing_summary",
    "decrypt_secret",
    "detect_and_pair_transfers",
    "encrypt_secret",
    "fetch_accounts",
    "generate_ai_insights",
    "import_family_budget_xlsx_to_db",
    "import_transactions_to_db",
    "infer_account_type",
    "match_receipt_to_transaction",
    "parse_bill_document",
    "parse_csv_transactions",
    "parse_family_budget_xlsx",
    "parse_ofx_qfx",
    "parse_receipt_image",
    "resolve_gemini_config",
    "sync_simplefin_to_db",
]
