"""MCP read and write tools for Gemini Q&A and Scheduled Tasks (Google Photos receipts & Gmail bills)."""

from __future__ import annotations

import contextvars
import json
import logging
import re
import time
from dataclasses import dataclass
from datetime import date
from datetime import time as dt_time
from decimal import Decimal
from typing import Any

from mcp.server.mcpserver import MCPServer

from budget.api import next_month_start, parse_month, serialize_row, serialize_rows, serialize_value
from budget.api.receipts import insert_receipt_with_items
from budget.auth.oauth_config import SCOPE_READ, SCOPE_WRITE
from budget.auth.oauth_store import BearerCaller
from budget.config import Settings
from budget.db import DatabasePools
from budget.mcp.ui_apps import (
    APP_GUIDE_MARKDOWN,
    UI_BILLS_URI,
    UI_DASHBOARD_URI,
    UI_DEBT_PLANNER_URI,
)
from budget.services.calculators import (
    calculate_debt_payoff,
    calculate_mortgage_amortization,
    calculate_retirement_projection,
    compute_monthly_outgoing_summary,
    q2,
    to_decimal,
)
from budget.services.reconciler import apply_categorization_rules


@dataclass(frozen=True)
class McpRequestContext:
    caller: BearerCaller
    db: DatabasePools
    settings: Settings


request_ctx_var: contextvars.ContextVar[McpRequestContext | None] = contextvars.ContextVar(
    "budget_mcp_request_ctx",
    default=None,
)

# Guardrail regex blocking DDL/DML/auth-schema references in query_ledger_sql
_FORBIDDEN_SQL_RE = re.compile(
    r"\b(insert|update|delete|drop|alter|create|truncate|grant|revoke|copy|call|do|execute|set\s+role|"
    r"reset\s+role|pg_read_file|pg_ls_dir|lo_import|lo_export)\b|\bauth\s*\.|\bkv_settings\b|"
    r"\bgmail_connections\b|\bintake_documents\b",
    re.IGNORECASE,
)


def _require_scope(scope: str) -> McpRequestContext:
    ctx = request_ctx_var.get()
    if ctx is None:
        raise RuntimeError("Missing MCP request context.")
    if scope not in ctx.caller.scopes:
        raise PermissionError(
            f"Token lacks required scope '{scope}'. Re-authorize the client with '{scope}' enabled."
        )
    return ctx


async def _audit_call(
    ctx: McpRequestContext,
    tool_name: str,
    started: float,
    status: str = "ok",
    error_message: str = "",
) -> None:
    duration_ms = int((time.monotonic() - started) * 1000)
    try:
        async with ctx.db.connection() as conn:
            async with conn.cursor() as cur:
                await cur.execute(
                    """
                    INSERT INTO ops.mcp_calls (tool_name, user_id, client_id, auth_kind, status, duration_ms, error_message)
                    VALUES (%s, %s, %s, %s, %s, %s, %s)
                    """,
                    (
                        tool_name,
                        ctx.caller.user_id,
                        ctx.caller.client_id,
                        ctx.caller.auth_kind,
                        status,
                        duration_ms,
                        error_message[:500],
                    ),
                )
            await conn.commit()
    except Exception as exc:  # noqa: BLE001
        logging.getLogger("budget.mcp").warning("MCP audit write failed: %s", exc)


def register_tools(server: MCPServer) -> None:
    """Register all budget:read and budget:write MCP tools on the server."""

    @server.tool(
        name="get_financial_overview",
        description=(
            "Return complete household net worth (assets, liabilities, liquid cash, investments, credit cards, "
            "mortgage/loans), current month cash flow, known monthly outgoing floor, annual sinking funds, "
            "active accounts, and monthly/annual savings capability. Renders interactive dashboard UI on MCP Apps hosts."
        ),
        meta={"ui": {"resourceUri": UI_DASHBOARD_URI}},
    )
    async def get_financial_overview(month: str | None = None) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            ms = parse_month(month)
            me = next_month_start(ms)
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute("SELECT * FROM fin.v_account_summary ORDER BY is_asset DESC, name")
                    accounts = await cur.fetchall()
                    await cur.execute("SELECT COUNT(*) AS cnt FROM fin.accounts WHERE is_active = FALSE")
                    hidden_cnt_row = await cur.fetchone() or {"cnt": 0}
                    hidden_accounts_count = int(hidden_cnt_row["cnt"])
                    assets = sum(
                        (
                            to_decimal(a["current_balance"])
                            for a in accounts
                            if a["is_asset"] and a["include_in_net_worth"]
                        ),
                        Decimal("0"),
                    )
                    liabilities = sum(
                        (
                            abs(to_decimal(a["current_balance"]))
                            for a in accounts
                            if not a["is_asset"] and a["include_in_net_worth"]
                        ),
                        Decimal("0"),
                    )
                    liquid = sum(
                        (
                            to_decimal(a["current_balance"])
                            for a in accounts
                            if a["account_type"] in ("checking", "savings", "cash")
                        ),
                        Decimal("0"),
                    )
                    investments = sum(
                        (
                            to_decimal(a["current_balance"])
                            for a in accounts
                            if a["account_type"] in ("investment", "retirement")
                        ),
                        Decimal("0"),
                    )
                    property_and_vehicles = sum(
                        (
                            to_decimal(a["current_balance"])
                            for a in accounts
                            if a["account_type"] in ("real_estate", "vehicle")
                        ),
                        Decimal("0"),
                    )
                    cc_debt = sum(
                        (
                            abs(to_decimal(a["current_balance"]))
                            for a in accounts
                            if a["account_type"] == "credit_card"
                        ),
                        Decimal("0"),
                    )
                    loans = sum(
                        (
                            abs(to_decimal(a["current_balance"]))
                            for a in accounts
                            if a["account_type"] in ("mortgage", "loan")
                        ),
                        Decimal("0"),
                    )

                    await cur.execute(
                        """
                        SELECT
                            COALESCE(SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END), 0) AS inflow,
                            COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS spending
                        FROM fin.transactions t
                        JOIN fin.accounts a ON a.id = t.account_id
                        WHERE a.is_active = TRUE
                          AND t.posted_date >= %s AND t.posted_date < %s
                          AND t.is_transfer = FALSE
                        """,
                        (ms, me),
                    )
                    cf = await cur.fetchone() or {"inflow": 0, "spending": 0}

                    await cur.execute(
                        """
                        SELECT
                            rb.cadence,
                            COALESCE(NULLIF(rb.account_label, ''), a.code, 'Unassigned') AS account_label,
                            COALESCE(occ.expected_amount, rb.expected_amount) AS expected_amount,
                            occ.actual_amount,
                            COALESCE(occ.is_paid, FALSE) AS is_paid
                        FROM fin.recurring_bills rb
                        LEFT JOIN fin.accounts a ON a.id = rb.account_id
                        LEFT JOIN fin.recurring_bill_occurrences occ
                            ON occ.recurring_bill_id = rb.id AND occ.budget_month = %s
                        WHERE rb.is_active = TRUE
                        """,
                        (ms,),
                    )
                    bills = await cur.fetchall()
                    m_bills = [b for b in bills if b["cadence"] == "monthly"]
                    a_bills = [b for b in bills if b["cadence"] != "monthly"]
                    outgoing = compute_monthly_outgoing_summary(m_bills, a_bills)

            result = {
                "month": ms.strftime("%Y-%m"),
                "net_worth": {
                    "total": float(q2(assets - liabilities)),
                    "assets": float(q2(assets)),
                    "liabilities": float(q2(liabilities)),
                    "liquid_cash": float(q2(liquid)),
                    "investments": float(q2(investments)),
                    "property_and_vehicles": float(q2(property_and_vehicles)),
                    "credit_card_debt": float(q2(cc_debt)),
                    "loans_and_mortgage": float(q2(loans)),
                },
                "accounts": serialize_rows(accounts),
                "hidden_accounts_count": hidden_accounts_count,
                "month_cash_flow": {
                    "inflow": float(q2(to_decimal(cf["inflow"]))),
                    "spending": float(q2(to_decimal(cf["spending"]))),
                    "net": float(q2(to_decimal(cf["inflow"]) - to_decimal(cf["spending"]))),
                },
                "monthly_outgoing": serialize_value(outgoing),
            }
            await _audit_call(ctx, "get_financial_overview", started)
            return json.dumps(result, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "get_financial_overview", started, "error", str(exc))
            raise

    @server.tool(
        name="get_monthly_obligations",
        description=(
            "Return the full monthly recurring bills checklist (expected, actual, paid status, due day), "
            "per-account Paid/Remaining cash-needed rollup, and annual sinking funds for a month (YYYY-MM). "
            "Renders interactive checkable bills UI on MCP Apps hosts."
        ),
        meta={"ui": {"resourceUri": UI_BILLS_URI}},
    )
    async def get_monthly_obligations(month: str | None = None) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            ms = parse_month(month)
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        """
                        SELECT
                            rb.id, rb.name, rb.cadence, rb.due_day, rb.renewal_date,
                            COALESCE(NULLIF(rb.account_label, ''), a.code, 'Unassigned') AS account_label,
                            COALESCE(occ.expected_amount, rb.expected_amount) AS expected_amount,
                            occ.actual_amount,
                            COALESCE(occ.is_paid, FALSE) AS is_paid,
                            occ.paid_date,
                            rb.notes
                        FROM fin.recurring_bills rb
                        LEFT JOIN fin.accounts a ON a.id = rb.account_id
                        LEFT JOIN fin.recurring_bill_occurrences occ
                            ON occ.recurring_bill_id = rb.id AND occ.budget_month = %s
                        WHERE rb.is_active = TRUE
                        ORDER BY rb.sort_order, rb.due_day NULLS LAST, rb.name
                        """,
                        (ms,),
                    )
                    rows = await cur.fetchall()
            m_bills = [r for r in rows if r["cadence"] == "monthly"]
            a_bills = [r for r in rows if r["cadence"] != "monthly"]
            summary = compute_monthly_outgoing_summary(m_bills, a_bills)
            payload = {
                "month": ms.strftime("%Y-%m"),
                "summary": serialize_value(summary),
                "monthly_bills": serialize_rows(m_bills),
                "annual_sinking_funds": serialize_rows(a_bills),
            }
            await _audit_call(ctx, "get_monthly_obligations", started)
            return json.dumps(payload, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "get_monthly_obligations", started, "error", str(exc))
            raise

    @server.tool(
        name="query_transactions",
        description=(
            "Search and filter household bank/card/investment/loan transactions by query text, "
            "account code/name, category, start_date (YYYY-MM-DD), end_date (YYYY-MM-DD), or min_amount."
        ),
    )
    async def query_transactions(
        q: str = "",
        account: str = "",
        category: str = "",
        start_date: str = "",
        end_date: str = "",
        include_transfers: bool = False,
        limit: int = 100,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            where = ["1=1"]
            params: list[Any] = []
            if not include_transfers:
                where.append("is_transfer = FALSE")
            if q.strip():
                like = f"%{q.strip()}%"
                where.append("(merchant_name ILIKE %s OR description ILIKE %s OR notes ILIKE %s)")
                params.extend([like, like, like])
            if account.strip():
                like = f"%{account.strip()}%"
                where.append("(account_code ILIKE %s OR account_name ILIKE %s)")
                params.extend([like, like])
            if category.strip():
                where.append("category_name ILIKE %s")
                params.append(f"%{category.strip()}%")
            if start_date.strip():
                where.append("posted_date >= %s")
                params.append(date.fromisoformat(start_date.strip()[:10]))
            if end_date.strip():
                where.append("posted_date <= %s")
                params.append(date.fromisoformat(end_date.strip()[:10]))

            capped = max(1, min(250, limit))
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        f"SELECT * FROM fin.v_transactions_enriched WHERE {' AND '.join(where)} "  # noqa: S608
                        "ORDER BY posted_date DESC, id DESC LIMIT %s",
                        [*params, capped],
                    )
                    rows = serialize_rows(await cur.fetchall())
            await _audit_call(ctx, "query_transactions", started)
            return json.dumps({"count": len(rows), "transactions": rows}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "query_transactions", started, "error", str(exc))
            raise

    @server.tool(
        name="get_spending_breakdown",
        description=(
            "Return spending by category and top merchants for a given month (YYYY-MM) or date range, "
            "compared against category monthly targets."
        ),
    )
    async def get_spending_breakdown(month: str | None = None) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            ms = parse_month(month)
            me = next_month_start(ms)
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        """
                        SELECT
                            c.name AS category, c.group_name, c.monthly_target, c.rollover_enabled,
                            COUNT(t.id) AS tx_count,
                            COALESCE(SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END), 0) AS spent
                        FROM fin.categories c
                        LEFT JOIN fin.transactions t
                            ON t.category_id = c.id
                            AND t.posted_date >= %s AND t.posted_date < %s
                            AND t.is_transfer = FALSE
                            AND EXISTS (SELECT 1 FROM fin.accounts a WHERE a.id = t.account_id AND a.is_active = TRUE)
                        WHERE c.is_active = TRUE AND c.kind IN ('expense', 'debt', 'savings')
                        GROUP BY c.id
                        ORDER BY spent DESC, c.name
                        """,
                        (ms, me),
                    )
                    by_cat = serialize_rows(await cur.fetchall())

                    await cur.execute(
                        """
                        SELECT
                            t.merchant_name,
                            COUNT(*) AS tx_count,
                            SUM(ABS(t.amount)) AS total_spent
                        FROM fin.transactions t
                        JOIN fin.accounts a ON a.id = t.account_id
                        WHERE a.is_active = TRUE
                          AND t.posted_date >= %s AND t.posted_date < %s
                          AND t.is_transfer = FALSE AND t.amount < 0
                        GROUP BY t.merchant_name
                        ORDER BY total_spent DESC
                        LIMIT 25
                        """,
                        (ms, me),
                    )
                    top_merchants = serialize_rows(await cur.fetchall())
            await _audit_call(ctx, "get_spending_breakdown", started)
            return json.dumps(
                {"month": ms.strftime("%Y-%m"), "by_category": by_cat, "top_merchants": top_merchants},
                indent=2,
            )
        except Exception as exc:
            await _audit_call(ctx, "get_spending_breakdown", started, "error", str(exc))
            raise

    @server.tool(
        name="search_receipt_items",
        description=(
            "Search granular parsed receipt line items across stores (e.g. 'milk', 'chicken', 'Costco', 'coffee') "
            "to see exact item spending, purchase frequency, and unit-price changes over time."
        ),
    )
    async def search_receipt_items(query: str = "", limit: int = 80) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            params: list[Any] = []
            where = "1=1"
            if query.strip():
                like = f"%{query.strip()}%"
                where = "(item_name ILIKE %s OR raw_name ILIKE %s OR merchant_name ILIKE %s OR category_name ILIKE %s)"
                params.extend([like, like, like, like])
            capped = max(1, min(200, limit))
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        f"SELECT * FROM fin.v_receipt_items_enriched WHERE {where} ORDER BY receipt_date DESC, id DESC LIMIT %s",  # noqa: S608
                        [*params, capped],
                    )
                    items = serialize_rows(await cur.fetchall())
                    await cur.execute(
                        f"""
                        SELECT
                            item_name, merchant_name,
                            COUNT(*) AS purchases,
                            ROUND(AVG(COALESCE(unit_price, line_total / NULLIF(quantity, 0))), 2) AS avg_unit_price,
                            MIN(COALESCE(unit_price, line_total / NULLIF(quantity, 0))) AS min_unit_price,
                            MAX(COALESCE(unit_price, line_total / NULLIF(quantity, 0))) AS max_unit_price,
                            SUM(line_total) AS total_spent
                        FROM fin.v_receipt_items_enriched
                        WHERE {where}
                        GROUP BY 1, 2
                        ORDER BY total_spent DESC
                        LIMIT 25
                        """,  # noqa: S608
                        params,
                    )
                    summary = serialize_rows(await cur.fetchall())
            await _audit_call(ctx, "search_receipt_items", started)
            return json.dumps({"summary": summary, "items": items}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "search_receipt_items", started, "error", str(exc))
            raise

    @server.tool(
        name="get_recurring_and_bill_creep",
        description=(
            "Return active recurring bills, recent telecom/utility bill statements (T-Mobile, Sparklight, "
            "US Mobile, electric, gas), and any bill-creep or subscription alerts."
        ),
    )
    async def get_recurring_and_bill_creep() -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        "SELECT * FROM fin.recurring_bills WHERE is_active = TRUE ORDER BY cadence, expected_amount DESC"
                    )
                    bills = serialize_rows(await cur.fetchall())
                    await cur.execute(
                        """
                        SELECT s.*,
                            COALESCE(
                                (SELECT json_agg(json_build_object(
                                    'label', l.line_label, 'type', l.line_type, 'amount', l.amount
                                )) FROM fin.bill_statement_lines l WHERE l.bill_statement_id = s.id),
                                '[]'::json
                            ) AS lines
                        FROM fin.bill_statements s
                        ORDER BY s.statement_date DESC LIMIT 25
                        """
                    )
                    statements = serialize_rows(await cur.fetchall())
                    await cur.execute(
                        """
                        SELECT id, kind, severity, title, body, estimated_monthly_savings, created_at
                        FROM ops.ai_insights
                        WHERE kind IN ('bill_creep', 'subscription') AND is_dismissed = FALSE
                        ORDER BY created_at DESC LIMIT 20
                        """
                    )
                    alerts = serialize_rows(await cur.fetchall())
            await _audit_call(ctx, "get_recurring_and_bill_creep", started)
            return json.dumps(
                {"recurring_bills": bills, "bill_statements": statements, "alerts": alerts}, indent=2
            )
        except Exception as exc:
            await _audit_call(ctx, "get_recurring_and_bill_creep", started, "error", str(exc))
            raise

    @server.tool(
        name="get_scenarios_and_retirement",
        description="Return saved What-If budget scenarios, income sources, and 401(k)/retirement projections.",
    )
    async def get_scenarios_and_retirement() -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        "SELECT * FROM fin.budget_scenarios ORDER BY is_baseline DESC, updated_at DESC"
                    )
                    scs = await cur.fetchall()
                    out_scs = []
                    for sc in scs:
                        await cur.execute(
                            "SELECT * FROM fin.scenario_items WHERE scenario_id = %s", (sc["id"],)
                        )
                        items = await cur.fetchall()
                        proj = calculate_retirement_projection(
                            current_balance=to_decimal(sc["retirement_current_balance"]),
                            contrib_per_period=to_decimal(sc["retirement_monthly_contrib"]),
                            periods_per_year=12,
                            years=int(sc["retirement_years"]),
                            annual_return_rate=to_decimal(sc["retirement_return_rate"]),
                            safe_withdrawal_rate=to_decimal(sc["safe_withdrawal_rate"]),
                        )
                        row = serialize_row(sc) or {}
                        row["items"] = serialize_rows(items)
                        row["retirement_projection"] = serialize_value(
                            {
                                "future_value": proj["future_value"],
                                "annual_withdrawal": proj["annual_withdrawal"],
                                "monthly_withdrawal": proj["monthly_withdrawal"],
                            }
                        )
                        out_scs.append(row)
                    await cur.execute("SELECT * FROM fin.income_sources WHERE is_active = TRUE")
                    incomes = serialize_rows(await cur.fetchall())
            await _audit_call(ctx, "get_scenarios_and_retirement", started)
            return json.dumps({"scenarios": out_scs, "income_sources": incomes}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "get_scenarios_and_retirement", started, "error", str(exc))
            raise

    @server.tool(
        name="query_ledger_sql",
        description=(
            "Execute a guarded read-only SELECT SQL query against fin.* views/tables "
            "(fin.v_account_summary, fin.v_transactions_enriched, fin.v_receipt_items_enriched, "
            "fin.v_monthly_spending, fin.recurring_bills, fin.bill_statements, fin.holdings) "
            "using the budget_readonly Postgres role (max 200 rows, 5s timeout)."
        ),
    )
    async def query_ledger_sql(sql: str) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            cleaned = sql.strip().rstrip(";")
            if not re.match(r"^(select|with)\b", cleaned, re.IGNORECASE):
                raise ValueError("Only SELECT / WITH read-only queries are allowed.")
            if ";" in cleaned:
                raise ValueError("Multiple SQL statements are not allowed.")
            if _FORBIDDEN_SQL_RE.search(cleaned):
                raise ValueError("Query references a disallowed keyword or restricted schema.")

            wrapped = f"SELECT * FROM ({cleaned}) AS _q LIMIT 200"  # noqa: S608
            async with ctx.db.readonly_connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(wrapped)
                    rows = serialize_rows(await cur.fetchall())
            await _audit_call(ctx, "query_ledger_sql", started)
            return json.dumps({"row_count": len(rows), "rows": rows}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "query_ledger_sql", started, "error", str(exc))
            raise

    @server.tool(
        name="ingest_receipt",
        description=(
            "Idempotently ingest a parsed receipt and all its line items (ideal for Gemini Scheduled Tasks "
            "reading receipt photos from Google Photos). Automatically deduplicates on source_photo_ref and "
            "fuzzy-matches the receipt to the corresponding bank or credit card transaction."
        ),
    )
    async def ingest_receipt(
        merchant_name: str,
        receipt_date: str,
        total: float,
        items: list[dict[str, Any]],
        subtotal: float | None = None,
        tax: float | None = None,
        tip: float | None = None,
        receipt_time: str | None = None,
        payment_method: str = "",
        card_last4: str = "",
        source_photo_ref: str | None = None,
        notes: str = "",
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        try:
            r_date = date.fromisoformat(receipt_date.strip()[:10])
            r_time = (
                dt_time.fromisoformat(receipt_time.strip()) if receipt_time and receipt_time.strip() else None
            )
            async with ctx.db.connection() as conn:
                receipt, saved_items, duplicate = await insert_receipt_with_items(
                    conn,
                    merchant_name=merchant_name,
                    receipt_date=r_date,
                    receipt_time=r_time,
                    subtotal=Decimal(str(subtotal)) if subtotal is not None else None,
                    tax=Decimal(str(tax)) if tax is not None else None,
                    tip=Decimal(str(tip)) if tip is not None else None,
                    total=Decimal(str(total)),
                    payment_method=payment_method,
                    card_last4=card_last4,
                    source="gemini_mcp",
                    source_photo_ref=source_photo_ref.strip() if source_photo_ref else None,
                    content_hash=None,
                    status="parsed",
                    notes=notes,
                    raw_extraction={"ingested_via": "mcp", "item_count": len(items)},
                    items=items,
                )
                await conn.commit()
            await _audit_call(ctx, "ingest_receipt", started)
            return json.dumps(
                {
                    "receipt_id": receipt["id"],
                    "duplicate": duplicate,
                    "status": receipt["status"],
                    "matched_transaction_id": receipt.get("matched_transaction_id"),
                    "items_saved": len(saved_items),
                },
                indent=2,
            )
        except Exception as exc:
            await _audit_call(ctx, "ingest_receipt", started, "error", str(exc))
            raise

    @server.tool(
        name="ingest_bill_statement",
        description=(
            "Idempotently ingest an itemized telecom or utility bill statement (e.g. T-Mobile, Sparklight, "
            "US Mobile, electric, gas, water) parsed from Gmail or PDF bills. Deduplicates on source_ref."
        ),
    )
    async def ingest_bill_statement(
        provider_name: str,
        statement_date: str,
        total_amount: float,
        lines: list[dict[str, Any]] | None = None,
        due_date: str | None = None,
        summary: str = "",
        source_ref: str | None = None,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        try:
            s_date = date.fromisoformat(statement_date.strip()[:10])
            d_date = date.fromisoformat(due_date.strip()[:10]) if due_date and due_date.strip() else None
            ref = source_ref.strip() if source_ref and source_ref.strip() else None
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    if ref:
                        await cur.execute("SELECT id FROM fin.bill_statements WHERE source_ref = %s", (ref,))
                        existing = await cur.fetchone()
                        if existing:
                            await _audit_call(ctx, "ingest_bill_statement", started)
                            return json.dumps({"statement_id": existing["id"], "duplicate": True}, indent=2)

                    await cur.execute(
                        """
                        SELECT id FROM fin.recurring_bills
                        WHERE is_active = TRUE AND (name ILIKE %s OR match_pattern ILIKE %s)
                        ORDER BY id LIMIT 1
                        """,
                        (f"%{provider_name.strip()}%", f"%{provider_name.strip()}%"),
                    )
                    rb = await cur.fetchone()
                    rb_id = rb["id"] if rb else None

                    await cur.execute(
                        """
                        SELECT total_amount FROM fin.bill_statements
                        WHERE LOWER(provider_name) = LOWER(%s) AND statement_date < %s
                        ORDER BY statement_date DESC LIMIT 1
                        """,
                        (provider_name.strip(), s_date),
                    )
                    prev = await cur.fetchone()
                    prev_amt = prev["total_amount"] if prev else None

                    await cur.execute(
                        """
                        INSERT INTO fin.bill_statements (
                            recurring_bill_id, provider_name, statement_date, due_date,
                            total_amount, previous_amount, source, source_ref, summary
                        )
                        VALUES (%s, %s, %s, %s, %s, %s, 'gemini_mcp', %s, %s)
                        RETURNING id
                        """,
                        (
                            rb_id,
                            provider_name.strip(),
                            s_date,
                            d_date,
                            Decimal(str(total_amount)),
                            prev_amt,
                            ref,
                            summary.strip(),
                        ),
                    )
                    stmt_id = int((await cur.fetchone())["id"])
                    valid_types = {"plan", "device", "tax_fee", "discount", "usage", "charge"}
                    saved_lines = 0
                    for ln in lines or []:
                        label = str(ln.get("line_label") or ln.get("label") or "").strip()
                        if not label:
                            continue
                        ltype = str(ln.get("line_type") or ln.get("type") or "charge").lower()
                        if ltype not in valid_types:
                            ltype = "charge"
                        await cur.execute(
                            """
                            INSERT INTO fin.bill_statement_lines (bill_statement_id, line_label, line_type, amount, notes)
                            VALUES (%s, %s, %s, %s, %s)
                            """,
                            (
                                stmt_id,
                                label,
                                ltype,
                                Decimal(str(ln.get("amount") or 0)),
                                str(ln.get("notes") or ""),
                            ),
                        )
                        saved_lines += 1
                await conn.commit()
            await _audit_call(ctx, "ingest_bill_statement", started)
            return json.dumps(
                {
                    "statement_id": stmt_id,
                    "duplicate": False,
                    "linked_recurring_bill_id": rb_id,
                    "previous_amount": float(prev_amt) if prev_amt is not None else None,
                    "lines_saved": saved_lines,
                },
                indent=2,
            )
        except Exception as exc:
            await _audit_call(ctx, "ingest_bill_statement", started, "error", str(exc))
            raise

    @server.tool(
        name="log_ai_insight",
        description="Save a structured savings recommendation, bill-creep alert, or anomaly insight into the Budget PWA inbox.",
    )
    async def log_ai_insight(
        title: str,
        body: str,
        kind: str = "savings",
        severity: str = "tip",
        estimated_monthly_savings: float | None = None,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        try:
            valid_kinds = {
                "savings",
                "bill_creep",
                "subscription",
                "anomaly",
                "unit_price",
                "monthly_digest",
                "general",
            }
            valid_sev = {"info", "tip", "warning", "alert"}
            k = kind if kind in valid_kinds else "general"
            s = severity if severity in valid_sev else "tip"
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        """
                        INSERT INTO ops.ai_insights (kind, severity, title, body, estimated_monthly_savings, source)
                        VALUES (%s, %s, %s, %s, %s, 'gemini_mcp')
                        RETURNING id
                        """,
                        (
                            k,
                            s,
                            title.strip()[:200],
                            body.strip(),
                            Decimal(str(estimated_monthly_savings))
                            if estimated_monthly_savings is not None
                            else None,
                        ),
                    )
                    ins_id = int((await cur.fetchone())["id"])
                await conn.commit()
            await _audit_call(ctx, "log_ai_insight", started)
            return json.dumps({"insight_id": ins_id, "ok": True}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "log_ai_insight", started, "error", str(exc))
            raise

    @server.tool(
        name="create_scenario_draft",
        description="Create a named What-If budget scenario draft so the household can compare it side-by-side in the PWA.",
    )
    async def create_scenario_draft(
        name: str,
        monthly_net_income: float,
        items: list[dict[str, Any]],
        description: str = "",
        annual_bonuses: float = 0.0,
        retirement_monthly_contrib: float = 0.0,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        try:
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        """
                        INSERT INTO fin.budget_scenarios (
                            name, description, is_baseline, monthly_net_income,
                            annual_bonuses, retirement_monthly_contrib
                        )
                        VALUES (%s, %s, FALSE, %s, %s, %s)
                        ON CONFLICT (name) DO UPDATE SET
                            description = EXCLUDED.description,
                            monthly_net_income = EXCLUDED.monthly_net_income,
                            annual_bonuses = EXCLUDED.annual_bonuses,
                            retirement_monthly_contrib = EXCLUDED.retirement_monthly_contrib,
                            updated_at = NOW()
                        RETURNING id
                        """,
                        (
                            name.strip()[:120],
                            description.strip(),
                            Decimal(str(monthly_net_income)),
                            Decimal(str(annual_bonuses)),
                            Decimal(str(retirement_monthly_contrib)),
                        ),
                    )
                    sc_id = int((await cur.fetchone())["id"])
                    await cur.execute("DELETE FROM fin.scenario_items WHERE scenario_id = %s", (sc_id,))
                    for it in items:
                        iname = str(it.get("name") or "").strip()
                        if not iname:
                            continue
                        cad = "annual" if str(it.get("cadence") or "").lower() == "annual" else "monthly"
                        await cur.execute(
                            """
                            INSERT INTO fin.scenario_items (scenario_id, name, cadence, amount, account_label, category_name)
                            VALUES (%s, %s, %s, %s, %s, %s)
                            """,
                            (
                                sc_id,
                                iname,
                                cad,
                                Decimal(str(it.get("amount") or 0)),
                                str(it.get("account_label") or ""),
                                str(it.get("category_name") or ""),
                            ),
                        )
                await conn.commit()
            await _audit_call(ctx, "create_scenario_draft", started)
            return json.dumps(
                {"scenario_id": sc_id, "name": name.strip(), "items_saved": len(items)}, indent=2
            )
        except Exception as exc:
            await _audit_call(ctx, "create_scenario_draft", started, "error", str(exc))
            raise

    @server.tool(
        name="get_app_guide",
        description=(
            "Return the full operating handbook for this Household Budget Management app plus live active "
            "account short codes, categories, bill counts, scenarios, and available interactive MCP Apps."
        ),
    )
    async def get_app_guide() -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        """
                        SELECT a.id, a.code, a.name, COALESCE(i.name, 'Manual') AS institution_name,
                               a.account_type, a.current_balance, a.interest_rate, a.is_asset, a.include_in_net_worth
                        FROM fin.accounts a
                        LEFT JOIN fin.institutions i ON i.id = a.institution_id
                        WHERE a.is_active = TRUE
                        ORDER BY a.is_asset DESC, a.account_type, a.name
                        """
                    )
                    active_accounts = serialize_rows(await cur.fetchall())
                    await cur.execute("SELECT COUNT(*) AS cnt FROM fin.accounts WHERE is_active = FALSE")
                    hidden_cnt = int((await cur.fetchone() or {"cnt": 0})["cnt"])
                    await cur.execute(
                        "SELECT id, name, group_name, kind, monthly_target FROM fin.categories WHERE is_active = TRUE ORDER BY sort_order, name"
                    )
                    categories = serialize_rows(await cur.fetchall())
                    await cur.execute(
                        "SELECT id, name, is_baseline, monthly_net_income FROM fin.budget_scenarios ORDER BY is_baseline DESC, name"
                    )
                    scenarios = serialize_rows(await cur.fetchall())

            payload = {
                "app_url": ctx.settings.app_public_origin,
                "guide_markdown": APP_GUIDE_MARKDOWN,
                "interactive_mcp_apps": {
                    "dashboard": {"uri": UI_DASHBOARD_URI, "tool": "get_financial_overview"},
                    "bills_checklist": {"uri": UI_BILLS_URI, "tool": "get_monthly_obligations"},
                    "debt_planner": {"uri": UI_DEBT_PLANNER_URI, "tool": "simulate_debt_payoff"},
                },
                "live_context": {
                    "active_accounts": active_accounts,
                    "hidden_accounts_count": hidden_cnt,
                    "categories": categories,
                    "scenarios": scenarios,
                },
            }
            await _audit_call(ctx, "get_app_guide", started)
            return json.dumps(payload, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "get_app_guide", started, "error", str(exc))
            raise

    @server.tool(
        name="list_accounts",
        description=(
            "List household accounts (active by default, or include_hidden=true to inspect hidden/ignored SimpleFIN accounts) "
            "along with investment holdings."
        ),
    )
    async def list_accounts(include_hidden: bool = False) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    where = "1=1" if include_hidden else "a.is_active = TRUE"
                    await cur.execute(
                        f"""
                        SELECT a.id, a.code, a.name, COALESCE(i.name, 'Manual') AS institution_name,
                               a.account_type, a.currency, a.current_balance, a.available_balance,
                               a.credit_limit, a.interest_rate, a.is_asset, a.include_in_net_worth,
                               a.is_active, (a.external_id IS NOT NULL) AS synced_via_simplefin,
                               a.last_synced_at, a.notes
                        FROM fin.accounts a
                        LEFT JOIN fin.institutions i ON i.id = a.institution_id
                        WHERE {where}
                        ORDER BY a.is_active DESC, a.is_asset DESC, a.account_type, a.name
                        """  # noqa: S608
                    )
                    accts = serialize_rows(await cur.fetchall())
                    await cur.execute(
                        """
                        SELECT h.account_id, a.code AS account_code, h.symbol, h.description,
                               h.shares, h.cost_basis, h.market_value, h.as_of_date
                        FROM fin.holdings h
                        JOIN fin.accounts a ON a.id = h.account_id
                        WHERE a.is_active = TRUE
                        ORDER BY h.market_value DESC
                        """
                    )
                    holdings = serialize_rows(await cur.fetchall())
            await _audit_call(ctx, "list_accounts", started)
            return json.dumps({"accounts": accts, "holdings": holdings}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "list_accounts", started, "error", str(exc))
            raise

    @server.tool(
        name="simulate_debt_payoff",
        description=(
            "Compare Debt Avalanche (highest APR first) vs. Debt Snowball (smallest balance first) using live "
            "active liability accounts from the ledger (or optional custom debts list). Renders interactive "
            "Debt Planner UI on MCP Apps hosts."
        ),
        meta={"ui": {"resourceUri": UI_DEBT_PLANNER_URI}},
    )
    async def simulate_debt_payoff(
        extra_monthly_payment: float = 500.0,
        include_mortgage: bool = False,
        custom_debts: list[dict[str, Any]] | None = None,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            debts_input: list[dict[str, Any]] = []
            if custom_debts:
                for d in custom_debts:
                    bal = abs(float(d.get("balance") or 0))
                    if bal <= 0:
                        continue
                    apr_raw = float(d.get("apr") or 0)
                    apr = apr_raw / 100.0 if apr_raw > 1.0 else apr_raw
                    min_p = float(d.get("min_payment") or max(25.0, round(bal * 0.02, 2)))
                    debts_input.append(
                        {
                            "name": str(d.get("name") or "Debt"),
                            "balance": round(bal, 2),
                            "apr": round(apr, 5),
                            "min_payment": round(min_p, 2),
                            "included": True,
                        }
                    )
            else:
                async with ctx.db.connection() as conn:
                    async with conn.cursor() as cur:
                        await cur.execute(
                            """
                            SELECT id, code, name, account_type, current_balance, interest_rate
                            FROM fin.accounts
                            WHERE is_active = TRUE
                              AND (NOT is_asset OR account_type IN ('credit_card', 'loan', 'mortgage'))
                            ORDER BY account_type, name
                            """
                        )
                        rows = await cur.fetchall()
                for r in rows:
                    bal = abs(float(r["current_balance"] or 0))
                    if bal <= 0:
                        continue
                    atype = str(r["account_type"])
                    default_apr = 0.22 if atype == "credit_card" else (0.065 if atype == "mortgage" else 0.06)
                    apr = float(r["interest_rate"]) if r["interest_rate"] is not None else default_apr
                    min_p = (
                        max(35.0, round(bal * 0.025, 2))
                        if atype == "credit_card"
                        else (max(100.0, round(bal * 0.0065, 2)) if atype == "mortgage" else max(50.0, round(bal * 0.011, 2)))
                    )
                    debts_input.append(
                        {
                            "account_id": int(r["id"]),
                            "code": r["code"],
                            "name": f"{r['name']} ({r['code']})",
                            "account_type": atype,
                            "balance": round(bal, 2),
                            "apr": round(apr, 5),
                            "min_payment": round(min_p, 2),
                            "included": True if (include_mortgage or atype != "mortgage") else False,
                        }
                    )

            selected = [d for d in debts_input if d.get("included", True)]
            sim = (
                calculate_debt_payoff(
                    selected,
                    extra_monthly_budget=Decimal(str(extra_monthly_payment)),
                    strategy="avalanche",
                )
                if selected
                else {
                    "months_to_debt_free": 0,
                    "total_interest_paid": Decimal("0"),
                    "avalanche_payoff_order": [],
                    "snowball_payoff_order": [],
                    "comparison": {"interest_saved_by_avalanche": Decimal("0")},
                }
            )
            payload = {
                "extra_monthly_payment": float(extra_monthly_payment),
                "debts": debts_input,
                "comparison": serialize_value(sim.get("comparison", {})),
                "avalanche_payoff_order": serialize_value(sim.get("avalanche_payoff_order", [])),
                "snowball_payoff_order": serialize_value(sim.get("snowball_payoff_order", [])),
                "avalanche_interest_savings": float(
                    q2(to_decimal((sim.get("comparison") or {}).get("interest_saved_by_avalanche", 0)))
                ),
            }
            await _audit_call(ctx, "simulate_debt_payoff", started)
            return json.dumps(payload, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "simulate_debt_payoff", started, "error", str(exc))
            raise

    @server.tool(
        name="simulate_mortgage",
        description=(
            "Calculate mortgage monthly P&I, escrow, PMI (with automatic 78% LTV drop-off), total interest, "
            "and time/interest saved with optional extra monthly principal."
        ),
    )
    async def simulate_mortgage(
        principal: float,
        annual_rate_pct: float,
        term_years: int = 30,
        extra_monthly_principal: float = 0.0,
        payments_made: int = 0,
        monthly_escrow: float = 0.0,
        monthly_pmi: float = 0.0,
        pmi_rate_annual_pct: float = 0.0,
        home_price: float = 0.0,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            res = calculate_mortgage_amortization(
                principal=Decimal(str(principal)),
                annual_interest_rate=Decimal(str(annual_rate_pct)),
                term_months=max(12, min(600, int(term_years) * 12)),
                monthly_escrow=Decimal(str(max(0.0, monthly_escrow))),
                extra_monthly_principal=Decimal(str(max(0.0, extra_monthly_principal))),
                payments_made=max(0, int(payments_made)),
                home_price=Decimal(str(home_price)) if home_price > 0 else None,
                monthly_pmi=Decimal(str(max(0.0, monthly_pmi))),
                pmi_rate_annual=Decimal(str(max(0.0, pmi_rate_annual_pct))),
            )
            await _audit_call(ctx, "simulate_mortgage", started)
            return json.dumps(serialize_value(res), indent=2)
        except Exception as exc:
            await _audit_call(ctx, "simulate_mortgage", started, "error", str(exc))
            raise

    @server.tool(
        name="create_account",
        description=(
            "Create a new manual household asset or liability (for example: real_estate for your home value, "
            "vehicle for paid-off or financed cars/trucks/trailers, cash, investment, loan, or credit_card) "
            "and record its initial balance snapshot so Net Worth updates immediately."
        ),
    )
    async def create_account(
        code: str,
        name: str,
        account_type: str = "real_estate",
        current_balance: float = 0.0,
        institution_name: str = "Property & Assets",
        interest_rate: float | None = None,
        credit_limit: float | None = None,
        include_in_net_worth: bool = True,
        notes: str = "",
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        valid_types = {
            "checking", "savings", "credit_card", "investment",
            "retirement", "mortgage", "loan", "cash", "real_estate", "vehicle", "other",
        }
        liability_types = {"credit_card", "mortgage", "loan"}
        try:
            atype = account_type.strip().lower()
            if atype not in valid_types:
                raise ValueError(f"Invalid account_type '{account_type}'. Use one of {sorted(valid_types)}.")
            is_asset = atype not in liability_types
            bal = q2(to_decimal(current_balance))
            rate_d = None
            if interest_rate is not None:
                rate_d = to_decimal(interest_rate)
                if rate_d > Decimal("1"):
                    rate_d = rate_d / Decimal("100")
                rate_d = rate_d.quantize(Decimal("0.0001"))
            lim_d = q2(to_decimal(credit_limit)) if credit_limit is not None else None
            inst_clean = (
                institution_name.strip()
                or ("Property & Vehicles" if atype in ("real_estate", "vehicle") else "Manual")
            )
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        """
                        INSERT INTO fin.institutions (name, provider)
                        VALUES (%s, 'manual')
                        ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
                        RETURNING id
                        """,
                        (inst_clean[:120],),
                    )
                    inst_row = await cur.fetchone()
                    inst_id = int(inst_row["id"]) if inst_row else None
                    await cur.execute(
                        """
                        INSERT INTO fin.accounts (
                            institution_id, code, name, account_type, current_balance,
                            credit_limit, interest_rate, is_asset, include_in_net_worth, notes
                        )
                        VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s)
                        RETURNING *
                        """,
                        (
                            inst_id,
                            code.strip().upper()[:40],
                            name.strip()[:120],
                            atype,
                            bal,
                            lim_d,
                            rate_d,
                            is_asset,
                            bool(include_in_net_worth),
                            notes.strip()[:500],
                        ),
                    )
                    acct = await cur.fetchone()
                    await cur.execute(
                        """
                        INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
                        VALUES (%s, CURRENT_DATE, %s, 'manual')
                        ON CONFLICT (account_id, snapshot_date) DO UPDATE SET balance = EXCLUDED.balance
                        """,
                        (int(acct["id"]), bal),
                    )
                await conn.commit()
            await _audit_call(ctx, "create_account", started)
            return json.dumps({"ok": True, "account": serialize_row(acct)}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "create_account", started, "error", str(exc))
            raise

    @server.tool(
        name="update_account",
        description=(
            "Edit an existing household account: rename, change short code (cascades to recurring bills & autopay), "
            "update account_type (including real_estate and vehicle), current_balance, interest_rate APR (e.g. 6.25 for 6.25%), "
            "credit_limit, include_in_net_worth, notes, or hide/unhide via is_active=false/true."
        ),
    )
    async def update_account(
        account_id: int | None = None,
        current_code: str = "",
        current_name: str = "",
        name: str | None = None,
        code: str | None = None,
        account_type: str | None = None,
        current_balance: float | None = None,
        interest_rate: float | None = None,
        credit_limit: float | None = None,
        include_in_net_worth: bool | None = None,
        is_active: bool | None = None,
        notes: str | None = None,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        valid_types = {
            "checking", "savings", "credit_card", "investment",
            "retirement", "mortgage", "loan", "cash", "real_estate", "vehicle", "other",
        }
        liability_types = {"credit_card", "mortgage", "loan"}
        try:
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    acct = None
                    if account_id is not None:
                        await cur.execute("SELECT * FROM fin.accounts WHERE id = %s", (int(account_id),))
                        acct = await cur.fetchone()
                    if not acct and current_code.strip():
                        await cur.execute(
                            "SELECT * FROM fin.accounts WHERE UPPER(code) = UPPER(%s) LIMIT 1",
                            (current_code.strip(),),
                        )
                        acct = await cur.fetchone()
                    if not acct and current_name.strip():
                        await cur.execute(
                            "SELECT * FROM fin.accounts WHERE name ILIKE %s ORDER BY is_active DESC, id ASC LIMIT 1",
                            (f"%{current_name.strip()}%",),
                        )
                        acct = await cur.fetchone()
                    if not acct:
                        raise ValueError("Account not found. Pass account_id, current_code, or current_name.")

                    updates: dict[str, Any] = {}
                    if name is not None and name.strip():
                        updates["name"] = name.strip()[:120]
                    if code is not None and code.strip():
                        updates["code"] = code.strip().upper()[:40]
                    if account_type is not None and account_type in valid_types:
                        updates["account_type"] = account_type
                        updates["is_asset"] = account_type not in liability_types
                    if current_balance is not None:
                        updates["current_balance"] = q2(to_decimal(current_balance))
                    if interest_rate is not None:
                        rate_d = to_decimal(interest_rate)
                        if rate_d > Decimal("1"):
                            rate_d = rate_d / Decimal("100")
                        updates["interest_rate"] = rate_d.quantize(Decimal("0.0001"))
                    if credit_limit is not None:
                        updates["credit_limit"] = q2(to_decimal(credit_limit))
                    if include_in_net_worth is not None:
                        updates["include_in_net_worth"] = bool(include_in_net_worth)
                    if is_active is not None:
                        updates["is_active"] = bool(is_active)
                    if notes is not None:
                        updates["notes"] = notes.strip()[:500]

                    if not updates:
                        raise ValueError("Provide at least one field to update.")

                    clauses = [f"{col} = %s" for col in updates] + ["updated_at = NOW()"]
                    await cur.execute(
                        f"UPDATE fin.accounts SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                        [*updates.values(), int(acct["id"])],
                    )
                    updated = await cur.fetchone()
                    if "code" in updates:
                        await cur.execute(
                            "UPDATE fin.recurring_bills SET account_label = %s, updated_at = NOW() WHERE account_id = %s",
                            (updates["code"], int(acct["id"])),
                        )
                        await cur.execute(
                            "UPDATE fin.autopay_directory SET account_label = %s, updated_at = NOW() WHERE account_id = %s",
                            (updates["code"], int(acct["id"])),
                        )
                    if "current_balance" in updates:
                        await cur.execute(
                            """
                            INSERT INTO fin.account_balance_snapshots (account_id, snapshot_date, balance, source)
                            VALUES (%s, CURRENT_DATE, %s, 'manual')
                            ON CONFLICT (account_id, snapshot_date) DO UPDATE SET balance = EXCLUDED.balance
                            """,
                            (int(acct["id"]), updates["current_balance"]),
                        )
                await conn.commit()
            await _audit_call(ctx, "update_account", started)
            return json.dumps({"ok": True, "account": serialize_row(updated)}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "update_account", started, "error", str(exc))
            raise

    @server.tool(
        name="upsert_recurring_bill",
        description=(
            "Create a new recurring monthly/annual bill or update an existing one by bill_id or name "
            "(amount, due_day, cadence, paying account_label like WF-J/WF-CC, or deactivate via is_active=false)."
        ),
    )
    async def upsert_recurring_bill(
        name: str,
        bill_id: int | None = None,
        expected_amount: float | None = None,
        cadence: str = "monthly",
        due_day: int | None = None,
        account_label: str | None = None,
        is_active: bool | None = None,
        notes: str | None = None,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        valid_cadences = {"monthly", "annual", "quarterly", "semi_annual", "weekly"}
        try:
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    existing = None
                    if bill_id is not None:
                        await cur.execute("SELECT * FROM fin.recurring_bills WHERE id = %s", (int(bill_id),))
                        existing = await cur.fetchone()
                    if not existing:
                        await cur.execute(
                            "SELECT * FROM fin.recurring_bills WHERE name ILIKE %s ORDER BY is_active DESC, id ASC LIMIT 1",
                            (name.strip(),),
                        )
                        existing = await cur.fetchone()

                    acct_id = None
                    clean_label = account_label.strip().upper()[:40] if account_label is not None else None
                    if clean_label:
                        await cur.execute(
                            "SELECT id FROM fin.accounts WHERE UPPER(code) = %s AND is_active = TRUE LIMIT 1",
                            (clean_label,),
                        )
                        ar = await cur.fetchone()
                        if ar:
                            acct_id = int(ar["id"])

                    if existing:
                        updates: dict[str, Any] = {}
                        if name.strip():
                            updates["name"] = name.strip()[:160]
                        if expected_amount is not None:
                            updates["expected_amount"] = q2(to_decimal(expected_amount))
                        if cadence in valid_cadences:
                            updates["cadence"] = cadence
                        if due_day is not None:
                            updates["due_day"] = max(1, min(31, int(due_day)))
                        if clean_label is not None:
                            updates["account_label"] = clean_label
                            if acct_id is not None:
                                updates["account_id"] = acct_id
                        if is_active is not None:
                            updates["is_active"] = bool(is_active)
                        if notes is not None:
                            updates["notes"] = notes.strip()[:500]
                        clauses = [f"{col} = %s" for col in updates] + ["updated_at = NOW()"]
                        await cur.execute(
                            f"UPDATE fin.recurring_bills SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                            [*updates.values(), int(existing["id"])],
                        )
                        saved = await cur.fetchone()
                    else:
                        cad = cadence if cadence in valid_cadences else "monthly"
                        amt = q2(to_decimal(expected_amount or 0))
                        dd = max(1, min(31, int(due_day))) if due_day is not None else None
                        await cur.execute(
                            """
                            INSERT INTO fin.recurring_bills (
                                name, cadence, expected_amount, due_day, account_id, account_label, notes
                            )
                            VALUES (%s, %s, %s, %s, %s, %s, %s)
                            RETURNING *
                            """,
                            (
                                name.strip()[:160],
                                cad,
                                amt,
                                dd,
                                acct_id,
                                clean_label or "",
                                (notes or "").strip()[:500],
                            ),
                        )
                        saved = await cur.fetchone()
                await conn.commit()
            await _audit_call(ctx, "upsert_recurring_bill", started)
            return json.dumps({"ok": True, "bill": serialize_row(saved)}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "upsert_recurring_bill", started, "error", str(exc))
            raise

    @server.tool(
        name="mark_bill_paid",
        description=(
            "Mark a recurring bill as paid or unpaid for a given budget month (YYYY-MM), with optional actual_amount. "
            "Also called directly by the interactive Monthly Bills MCP App widget."
        ),
    )
    async def mark_bill_paid(
        bill_id: int | None = None,
        bill_name: str = "",
        is_paid: bool = True,
        actual_amount: float | None = None,
        month: str | None = None,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        try:
            ms = parse_month(month)
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    bill = None
                    if bill_id is not None:
                        await cur.execute("SELECT * FROM fin.recurring_bills WHERE id = %s", (int(bill_id),))
                        bill = await cur.fetchone()
                    if not bill and bill_name.strip():
                        await cur.execute(
                            "SELECT * FROM fin.recurring_bills WHERE name ILIKE %s AND is_active = TRUE ORDER BY id ASC LIMIT 1",
                            (f"%{bill_name.strip()}%",),
                        )
                        bill = await cur.fetchone()
                    if not bill:
                        raise ValueError("Recurring bill not found. Provide bill_id or bill_name.")

                    exp = q2(to_decimal(bill["expected_amount"]))
                    act = q2(to_decimal(actual_amount)) if actual_amount is not None else (exp if is_paid else None)
                    paid_date = date.today() if is_paid else None
                    await cur.execute(
                        """
                        INSERT INTO fin.recurring_bill_occurrences (
                            recurring_bill_id, budget_month, expected_amount, actual_amount, is_paid, paid_date
                        )
                        VALUES (%s, %s, %s, %s, %s, %s)
                        ON CONFLICT (recurring_bill_id, budget_month) DO UPDATE SET
                            actual_amount = EXCLUDED.actual_amount,
                            is_paid = EXCLUDED.is_paid,
                            paid_date = EXCLUDED.paid_date,
                            updated_at = NOW()
                        RETURNING *
                        """,
                        (int(bill["id"]), ms, exp, act, bool(is_paid), paid_date),
                    )
                    occ = await cur.fetchone()
                await conn.commit()
            await _audit_call(ctx, "mark_bill_paid", started)
            return json.dumps(
                {
                    "ok": True,
                    "bill_id": int(bill["id"]),
                    "bill_name": bill["name"],
                    "month": ms.strftime("%Y-%m"),
                    "occurrence": serialize_row(occ),
                },
                indent=2,
            )
        except Exception as exc:
            await _audit_call(ctx, "mark_bill_paid", started, "error", str(exc))
            raise

    @server.tool(
        name="update_transaction",
        description=(
            "Update an existing transaction's merchant_name, category (by category_id or category_name), "
            "notes, or is_transfer flag."
        ),
    )
    async def update_transaction(
        transaction_id: int,
        merchant_name: str | None = None,
        category_id: int | None = None,
        category_name: str | None = None,
        notes: str | None = None,
        is_transfer: bool | None = None,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        try:
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    updates: dict[str, Any] = {}
                    if merchant_name is not None and merchant_name.strip():
                        updates["merchant_name"] = merchant_name.strip()[:160]
                    if category_id is not None:
                        updates["category_id"] = int(category_id)
                    elif category_name is not None and category_name.strip():
                        await cur.execute(
                            "SELECT id FROM fin.categories WHERE name ILIKE %s AND is_active = TRUE LIMIT 1",
                            (category_name.strip(),),
                        )
                        crow = await cur.fetchone()
                        if not crow:
                            raise ValueError(f"Category '{category_name}' not found.")
                        updates["category_id"] = int(crow["id"])
                    if notes is not None:
                        updates["notes"] = notes.strip()[:500]
                    if is_transfer is not None:
                        updates["is_transfer"] = bool(is_transfer)

                    if not updates:
                        raise ValueError("Provide at least one field to update.")

                    clauses = [f"{col} = %s" for col in updates] + ["updated_at = NOW()"]
                    await cur.execute(
                        f"UPDATE fin.transactions SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                        [*updates.values(), int(transaction_id)],
                    )
                    updated = await cur.fetchone()
                    if not updated:
                        raise ValueError(f"Transaction {transaction_id} not found.")
                await conn.commit()
            await _audit_call(ctx, "update_transaction", started)
            return json.dumps({"ok": True, "transaction": serialize_row(updated)}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "update_transaction", started, "error", str(exc))
            raise

    @server.tool(
        name="create_categorization_rule",
        description=(
            "Create a reusable auto-categorization rule matching a merchant/description substring and "
            "immediately apply it to existing uncategorized transactions."
        ),
    )
    async def create_categorization_rule(
        name: str,
        match_pattern: str,
        category_name: str,
        match_field: str = "any",
        set_merchant_name: str | None = None,
        mark_transfer: bool = False,
        priority: int = 100,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        try:
            field = match_field if match_field in {"merchant", "description", "any"} else "any"
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        "SELECT id FROM fin.categories WHERE name ILIKE %s AND is_active = TRUE LIMIT 1",
                        (category_name.strip(),),
                    )
                    crow = await cur.fetchone()
                    if not crow:
                        raise ValueError(f"Category '{category_name}' not found.")
                    cat_id = int(crow["id"])
                    await cur.execute(
                        """
                        INSERT INTO fin.categorization_rules (
                            name, match_pattern, match_field, category_id,
                            set_merchant_name, mark_transfer, priority
                        )
                        VALUES (%s, %s, %s, %s, %s, %s, %s)
                        RETURNING *
                        """,
                        (
                            name.strip()[:120],
                            match_pattern.strip()[:200],
                            field,
                            cat_id,
                            set_merchant_name.strip()[:120] if set_merchant_name else None,
                            bool(mark_transfer),
                            int(priority),
                        ),
                    )
                    rule = await cur.fetchone()
                matched_count = await apply_categorization_rules(conn)
                await conn.commit()
            await _audit_call(ctx, "create_categorization_rule", started)
            return json.dumps(
                {"ok": True, "rule": serialize_row(rule), "transactions_categorized": matched_count},
                indent=2,
            )
        except Exception as exc:
            await _audit_call(ctx, "create_categorization_rule", started, "error", str(exc))
            raise

    @server.tool(
        name="update_category_budget",
        description=(
            "Update an existing budget category's monthly_target or rollover_enabled, or create a new category "
            "if it does not exist yet."
        ),
    )
    async def update_category_budget(
        category_name: str,
        monthly_target: float | None = None,
        rollover_enabled: bool | None = None,
        group_name: str = "Living",
        kind: str = "expense",
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        valid_kinds = {"income", "expense", "transfer", "savings", "debt"}
        try:
            async with ctx.db.connection() as conn:
                async with conn.cursor() as cur:
                    await cur.execute(
                        "SELECT * FROM fin.categories WHERE name ILIKE %s LIMIT 1",
                        (category_name.strip(),),
                    )
                    existing = await cur.fetchone()
                    if existing:
                        updates: dict[str, Any] = {}
                        if monthly_target is not None:
                            updates["monthly_target"] = q2(to_decimal(monthly_target))
                        if rollover_enabled is not None:
                            updates["rollover_enabled"] = bool(rollover_enabled)
                        if not updates:
                            raise ValueError("Provide monthly_target or rollover_enabled.")
                        clauses = [f"{col} = %s" for col in updates] + ["updated_at = NOW()"]
                        await cur.execute(
                            f"UPDATE fin.categories SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                            [*updates.values(), int(existing["id"])],
                        )
                        saved = await cur.fetchone()
                    else:
                        k = kind if kind in valid_kinds else "expense"
                        await cur.execute(
                            """
                            INSERT INTO fin.categories (name, group_name, kind, monthly_target, rollover_enabled)
                            VALUES (%s, %s, %s, %s, %s)
                            RETURNING *
                            """,
                            (
                                category_name.strip()[:100],
                                group_name.strip()[:80] or "Living",
                                k,
                                q2(to_decimal(monthly_target or 0)),
                                bool(rollover_enabled or False),
                            ),
                        )
                        saved = await cur.fetchone()
                await conn.commit()
            await _audit_call(ctx, "update_category_budget", started)
            return json.dumps({"ok": True, "category": serialize_row(saved)}, indent=2)
        except Exception as exc:
            await _audit_call(ctx, "update_category_budget", started, "error", str(exc))
            raise

    @server.tool(
        name="get_tax_estimate",
        description=(
            "Return the live Federal Form 1040 + Idaho/Utah state tax estimate, Standard vs Itemized comparison, "
            "W-4 Withholding Tuner recommendation, detected ledger deductions, and active Apply-to-Estimate strategies."
        ),
    )
    async def get_tax_estimate_tool(year: int | None = None) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            from budget.api.income_taxes import get_tax_estimate as api_get_tax_estimate
            from budget.auth.sessions import UserContext

            fake_user = UserContext(
                id=ctx.caller.user_id,
                email=ctx.caller.email,
                display_name=ctx.caller.email,
                role=ctx.caller.role,
            )
            data = await api_get_tax_estimate(year=year or date.today().year, _user=fake_user, db=ctx.db)
            await _audit_call(ctx, "get_tax_estimate", started)
            return json.dumps(serialize_value(data), indent=2)
        except Exception as exc:
            await _audit_call(ctx, "get_tax_estimate", started, "error", str(exc))
            raise

    @server.tool(
        name="get_retirement_plan_and_goals",
        description=(
            "Return the household retirement plan (target date, inflation-adjusted real vs nominal nest egg, "
            "Social Security, real estate investments) and the full versioned Retirement Goal Statement history."
        ),
    )
    async def get_retirement_plan_and_goals_tool() -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            from budget.api.wealth_v2 import get_retirement as api_get_retirement
            from budget.auth.sessions import UserContext

            fake_user = UserContext(
                id=ctx.caller.user_id,
                email=ctx.caller.email,
                display_name=ctx.caller.email,
                role=ctx.caller.role,
            )
            data = await api_get_retirement(_user=fake_user, db=ctx.db)
            await _audit_call(ctx, "get_retirement_plan_and_goals", started)
            return json.dumps(serialize_value(data), indent=2)
        except Exception as exc:
            await _audit_call(ctx, "get_retirement_plan_and_goals", started, "error", str(exc))
            raise

    @server.tool(
        name="get_monthly_budget_surplus",
        description=(
            "Return the V2 This Month budget sheet including the End-of-Month Projected Surplus equation "
            "(Checking Balance - Remaining This Month + 1st Paychecks - Next Month Budget), Variable Buckets with pace, "
            "Recurring Bills with price-drift flags, Discretionary spending, and Alternate Budget list."
        ),
    )
    async def get_monthly_budget_surplus_tool(month: str | None = None) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_READ)
        try:
            from budget.api.budgets_v2 import get_monthly_budget, list_alternate_budgets
            from budget.auth.sessions import UserContext

            fake_user = UserContext(
                id=ctx.caller.user_id,
                email=ctx.caller.email,
                display_name=ctx.caller.email,
                role=ctx.caller.role,
            )
            month_data = await get_monthly_budget(month=month, _user=fake_user, db=ctx.db)
            alts = await list_alternate_budgets(_user=fake_user, db=ctx.db)
            await _audit_call(ctx, "get_monthly_budget_surplus", started)
            return json.dumps(serialize_value({"monthly_budget": month_data, "alternates": alts}), indent=2)
        except Exception as exc:
            await _audit_call(ctx, "get_monthly_budget_surplus", started, "error", str(exc))
            raise

    @server.tool(
        name="propose_tax_strategy",
        description=(
            "Save a structured tax-saving strategy card onto the Taxes page so the user can toggle "
            "'Apply to Estimate' in the UI and immediately recalculate Form 1040, ID/UT state tax, and W-4 withholding."
        ),
    )
    async def propose_tax_strategy_tool(
        tax_year: int,
        title: str,
        adjustment_type: str,
        amount: float,
        description: str = "",
        state_code: str = "",
        is_applied: bool = False,
    ) -> str:
        started = time.monotonic()
        ctx = _require_scope(SCOPE_WRITE)
        try:
            from budget.api.income_taxes import TaxAdjustmentIn, create_tax_adjustment
            from budget.auth.sessions import UserContext

            fake_user = UserContext(
                id=ctx.caller.user_id,
                email=ctx.caller.email,
                display_name=ctx.caller.email,
                role=ctx.caller.role,
            )
            body = TaxAdjustmentIn(
                tax_year=tax_year,
                title=title,
                description=description,
                adjustment_type=adjustment_type,
                amount=to_decimal(amount),
                state_code=state_code.upper().strip(),
                is_applied=is_applied,
                source="ai",
            )
            res = await create_tax_adjustment(body=body, _user=fake_user, db=ctx.db)
            await _audit_call(ctx, "propose_tax_strategy", started)
            return json.dumps(serialize_value(res), indent=2)
        except Exception as exc:
            await _audit_call(ctx, "propose_tax_strategy", started, "error", str(exc))
            raise

