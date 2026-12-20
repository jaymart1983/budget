"""Streamable HTTP /mcp ASGI endpoint protected by OAuth 2.1 + PATs and DNS rebinding checks."""

from __future__ import annotations

from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from urllib.parse import urlsplit

from mcp.server.mcpserver import MCPServer
from mcp.server.streamable_http_manager import StreamableHTTPSessionManager
from mcp.server.transport_security import TransportSecuritySettings
from mcp.types import Icon
from starlette.responses import JSONResponse
from starlette.types import Receive, Scope, Send

from budget import __version__
from budget.auth import oauth_config as cfg
from budget.auth.oauth_store import verify_bearer_token
from budget.config import Settings
from budget.db import DatabasePools
from budget.mcp.tools import McpRequestContext, register_tools, request_ctx_var
from budget.mcp.ui_apps import (
    APP_GUIDE_MARKDOWN,
    GUIDE_RESOURCE_URI,
    MCP_APP_MIME_TYPE,
    UI_BILLS_URI,
    UI_DASHBOARD_URI,
    UI_DEBT_PLANNER_URI,
    render_bills_app_html,
    render_dashboard_app_html,
    render_debt_planner_app_html,
)

SERVER_INSTRUCTIONS = (
    "You are connected to the household Budget Management MCP server (PostgreSQL 16 + SimpleFIN bank sync). "
    "Call get_app_guide (or read budget://guide) whenever you need the full schema, active account short codes "
    "(e.g. WF-J, WF-CC), categories, or workflow rules.\n\n"
    "Read & Calculator Tools:\n"
    "- get_financial_overview (MCP App: ui://budget/dashboard): Net worth, assets, liabilities, monthly cash flow, known outgoing floor, and active accounts.\n"
    "- get_monthly_obligations (MCP App: ui://budget/bills): Interactive monthly bills checklist with per-account remaining cash needed and annual sinking funds.\n"
    "- simulate_debt_payoff (MCP App: ui://budget/debt-planner): Live Debt Avalanche vs. Snowball planner populated from active liability accounts.\n"
    "- simulate_mortgage: Mortgage P&I, escrow, PMI (78% LTV drop-off), and extra-principal calculator.\n"
    "- list_accounts, query_transactions, get_spending_breakdown, search_receipt_items, get_recurring_and_bill_creep, get_scenarios_and_retirement, query_ledger_sql.\n\n"
    "Write Tools (budget:write scope):\n"
    "- create_account (add real_estate homes, paid-off vehicle cars/trailers, or manual accounts into Net Worth).\n"
    "- update_account (rename, change short code, set APR/credit limit/balance/value, or hide/unhide via is_active).\n"
    "- upsert_recurring_bill, mark_bill_paid, update_transaction, create_categorization_rule, update_category_budget.\n"
    "- ingest_receipt (deduped via source_photo_ref), ingest_bill_statement (deduped via source_ref), log_ai_insight, create_scenario_draft.\n\n"
    "Interactive Visuals:\n"
    "- Hosts supporting MCP Apps automatically render ui://budget/dashboard, ui://budget/bills, and ui://budget/debt-planner inline.\n"
    "- If your host does not render ui:// MCP App iframes directly, feel free to generate a clean interactive Canvas/HTML visual from the returned JSON when the user wants to explore or interact with their numbers visually."
)


def _register_resources_and_prompts(server: MCPServer) -> None:
    @server.resource(
        GUIDE_RESOURCE_URI,
        name="budget-app-guide",
        title="Household Budget Management Handbook",
        description="Complete operating guide explaining accounts, short codes, monthly outgoing bills, hidden accounts, SQL views, and all MCP tools.",
        mime_type="text/markdown",
    )
    def read_app_guide() -> str:
        return APP_GUIDE_MARKDOWN

    @server.resource(
        UI_DASHBOARD_URI,
        name="budget-dashboard-ui",
        title="Household Financial Overview",
        description="Interactive MCP App dashboard displaying Net Worth, Liquid Cash, Known Monthly Bills, Cash Flow, and Active Accounts.",
        mime_type=MCP_APP_MIME_TYPE,
        meta={"ui": {"prefersBorder": True}},
    )
    def read_dashboard_ui() -> str:
        return render_dashboard_app_html()

    @server.resource(
        UI_BILLS_URI,
        name="budget-bills-ui",
        title="Interactive Monthly Bills Checklist",
        description="Interactive MCP App checklist where users can click checkboxes to mark recurring bills paid live via mark_bill_paid and see per-account Remaining Cash Needed.",
        mime_type=MCP_APP_MIME_TYPE,
        meta={"ui": {"prefersBorder": True}},
    )
    def read_bills_ui() -> str:
        return render_bills_app_html()

    @server.resource(
        UI_DEBT_PLANNER_URI,
        name="budget-debt-planner-ui",
        title="Interactive Debt Avalanche vs Snowball Planner",
        description="Interactive MCP App debt payoff simulator pre-loaded with live household liabilities, extra-payment slider, and Avalanche vs. Snowball toggle.",
        mime_type=MCP_APP_MIME_TYPE,
        meta={"ui": {"prefersBorder": True}},
    )
    def read_debt_planner_ui() -> str:
        return render_debt_planner_app_html()

    @server.prompt(
        name="monthly_checkup",
        description="Run a complete household monthly budget checkup: net worth, unpaid bills by account, spending vs. targets, and top savings opportunities.",
    )
    def prompt_monthly_checkup(month: str = "") -> str:
        target = f" for {month}" if month.strip() else " for the current month"
        return (
            f"Run a complete household financial checkup{target}. "
            "Call get_financial_overview, get_monthly_obligations, and get_spending_breakdown. "
            "Highlight remaining cash needed per account (like WF-J and WF-CC), categories over target, "
            "and 3 concrete ways to save money this month."
        )

    @server.prompt(
        name="debt_payoff_strategy",
        description="Compare live Debt Avalanche vs. Snowball strategies using real household balances and APRs.",
    )
    def prompt_debt_payoff_strategy(extra_monthly: float = 500.0) -> str:
        return (
            f"Call simulate_debt_payoff with extra_monthly_payment={extra_monthly} using our live liability accounts. "
            "Compare Avalanche vs. Snowball payoff dates and total interest saved, identify which single debt to attack first, "
            "and note any accounts missing an accurate APR."
        )

    @server.prompt(
        name="receipt_savings_audit",
        description="Audit granular grocery and retail receipt line items for unit-price creep and savings ideas.",
    )
    def prompt_receipt_savings_audit(query: str = "") -> str:
        focus = f" focusing on '{query}'" if query.strip() else ""
        return (
            f"Call search_receipt_items and get_recurring_and_bill_creep{focus}. "
            "Spot price creep on frequently purchased items or recurring bills and summarize actionable savings."
        )


def build_server(public_origin: str, app_name: str = "Budget") -> MCPServer:
    origin = cfg.issuer(public_origin)
    display_name = (app_name or "").strip() or "Budget"
    server = MCPServer(
        name=display_name,
        title=display_name,
        description="Household budget, monthly bills, cashflow, income, taxes, and net worth.",
        instructions=SERVER_INSTRUCTIONS,
        version=__version__,
        website_url=origin,
        icons=[
            Icon(
                src=f"{origin}/icons/icon-512.png",
                mime_type="image/png",
                sizes=["512x512"],
            ),
            Icon(
                src=f"{origin}/icons/icon.svg",
                mime_type="image/svg+xml",
                sizes=["any"],
            ),
            Icon(
                src=f"{origin}/icons/icon-192.png",
                mime_type="image/png",
                sizes=["192x192"],
            ),
        ],
    )
    register_tools(server)
    _register_resources_and_prompts(server)
    return server


def transport_security(public_origin: str) -> TransportSecuritySettings:
    parts = urlsplit(public_origin)
    return TransportSecuritySettings(
        enable_dns_rebinding_protection=True,
        allowed_hosts=[parts.netloc],
        allowed_origins=[cfg.issuer(public_origin)],
    )


def _header(scope: Scope, target: bytes) -> str:
    for name, value in scope.get("headers", []):
        if name.lower() == target:
            return value.decode("latin-1").strip()
    return ""


def _bearer_token(scope: Scope) -> str | None:
    auth = _header(scope, b"authorization")
    if auth[:7].lower() == "bearer ":
        tok = auth[7:].strip()
        return tok or None
    return None


class McpEndpoint:
    """ASGI handler for /mcp with DNS rebinding (421) and OAuth 2.1 / PAT Bearer verification."""

    def __init__(self) -> None:
        self.session_manager: StreamableHTTPSessionManager | None = None
        self.server: MCPServer | None = None

    @asynccontextmanager
    async def running(self, public_origin: str, app_name: str = "Budget") -> AsyncIterator[None]:
        server = build_server(public_origin, app_name=app_name)
        server.streamable_http_app(
            streamable_http_path=cfg.MCP_PATH,
            json_response=True,
            stateless_http=True,
            transport_security=transport_security(public_origin),
            host=urlsplit(public_origin).hostname or "127.0.0.1",
        )
        manager = server.session_manager
        async with manager.run():
            self.session_manager = manager
            self.server = server
            try:
                yield
            finally:
                self.session_manager = None
                self.server = None

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        app = scope["app"]
        settings: Settings = app.state.settings
        db: DatabasePools = app.state.db

        # 1. Explicit DNS rebinding check per homelab-ops/docs/auth-spec.md Section 5.3
        expected_netloc = urlsplit(settings.app_public_origin).netloc.lower()
        host_hdr = _header(scope, b"host").lower()
        origin_hdr = _header(scope, b"origin").rstrip("/").lower()
        expected_origin = cfg.issuer(settings.app_public_origin).lower()

        if host_hdr and host_hdr != expected_netloc:
            resp = JSONResponse(
                {"error": "misdirected_request", "detail": "Invalid Host header"}, status_code=421
            )
            await resp(scope, receive, send)
            return
        if origin_hdr and origin_hdr != expected_origin:
            resp = JSONResponse(
                {"error": "misdirected_request", "detail": "Invalid Origin header"}, status_code=421
            )
            await resp(scope, receive, send)
            return

        # 2. Bearer token authentication (OAuth 2.1 access token OR Personal Access Token)
        raw_token = _bearer_token(scope)
        challenge = (
            f'Bearer resource_metadata="{cfg.resource_metadata_url(settings.app_public_origin)}", '
            f'scope="{cfg.SCOPE_READ} {cfg.SCOPE_WRITE}"'
        )
        if not raw_token:
            resp = JSONResponse(
                {"error": "unauthorized", "detail": "Bearer token required."},
                status_code=401,
                headers={"WWW-Authenticate": challenge},
            )
            await resp(scope, receive, send)
            return

        async with db.connection() as conn:
            caller = await verify_bearer_token(
                conn,
                settings,
                raw_token,
                expected_resource=cfg.resource_url(settings.app_public_origin),
            )
            await conn.commit()

        if caller is None:
            resp = JSONResponse(
                {"error": "invalid_token", "detail": "Bearer token is invalid or expired."},
                status_code=401,
                headers={"WWW-Authenticate": challenge},
            )
            await resp(scope, receive, send)
            return

        if self.session_manager is None:
            resp = JSONResponse({"error": "server_unavailable"}, status_code=503)
            await resp(scope, receive, send)
            return

        ctx_token = request_ctx_var.set(McpRequestContext(caller=caller, db=db, settings=settings))
        try:
            await self.session_manager.handle_request(scope, receive, send)
        finally:
            request_ctx_var.reset(ctx_token)
