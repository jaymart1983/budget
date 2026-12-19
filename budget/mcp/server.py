"""Streamable HTTP /mcp ASGI endpoint protected by OAuth 2.1 + PATs and DNS rebinding checks."""

from __future__ import annotations

from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from urllib.parse import urlsplit

from mcp.server.mcpserver import MCPServer
from mcp.server.streamable_http_manager import StreamableHTTPSessionManager
from mcp.server.transport_security import TransportSecuritySettings
from starlette.responses import JSONResponse
from starlette.types import Receive, Scope, Send

from budget import __version__
from budget.auth import oauth_config as cfg
from budget.auth.oauth_store import verify_bearer_token
from budget.config import Settings
from budget.db import DatabasePools
from budget.mcp.tools import McpRequestContext, register_tools, request_ctx_var

SERVER_INSTRUCTIONS = (
    "You are connected to the household Budget Management ledger. "
    "Use get_financial_overview and get_monthly_obligations for net worth, cash flow, and per-account "
    "remaining bills. Use query_transactions, get_spending_breakdown, search_receipt_items, and "
    "query_ledger_sql for penny-accurate analysis. When running a scheduled receipt or bill workflow, "
    "use ingest_receipt (with source_photo_ref for deduplication) or ingest_bill_statement (with source_ref)."
)


def build_server(public_origin: str) -> MCPServer:
    server = MCPServer(
        name="budget",
        title="Budget Management",
        instructions=SERVER_INSTRUCTIONS,
        version=__version__,
        website_url=cfg.issuer(public_origin),
    )
    register_tools(server)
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
    async def running(self, public_origin: str) -> AsyncIterator[None]:
        server = build_server(public_origin)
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
