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
from budget.services.calculators import (
    calculate_retirement_projection,
    compute_monthly_outgoing_summary,
    q2,
    to_decimal,
)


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
    r"reset\s+role|pg_read_file|pg_ls_dir|lo_import|lo_export)\b|\bauth\s*\.|\bkv_settings\b",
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
            "and monthly/annual savings capability."
        ),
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
                    "credit_card_debt": float(q2(cc_debt)),
                    "loans_and_mortgage": float(q2(loans)),
                },
                "accounts": serialize_rows(accounts),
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
            "per-account Paid/Remaining cash-needed rollup, and annual sinking funds for a month (YYYY-MM)."
        ),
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
