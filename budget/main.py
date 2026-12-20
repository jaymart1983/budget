"""FastAPI application entrypoint wiring auth, REST APIs, Streamable HTTP /mcp, and SvelteKit PWA."""

from __future__ import annotations

import asyncio
import logging
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from pathlib import Path

from fastapi import FastAPI, Request
from fastapi.responses import FileResponse, JSONResponse, Response
from starlette.routing import Route

from budget import __version__
from budget.api import (
    accounts,
    ai,
    budgets_v2,
    dashboard,
    income_taxes,
    intake_gmail,
    obligations,
    receipts,
    scenarios,
    transactions,
    wealth_v2,
)
from budget.api import (
    settings as settings_api,
)
from budget.auth import oauth_config as oauth_cfg
from budget.auth import oauth_router, oidc_router
from budget.config import Settings, load_settings
from budget.db import DatabasePools
from budget.mcp.server import McpEndpoint
from budget.worker import worker_loop

log = logging.getLogger("budget.main")


def create_app(settings: Settings | None = None) -> FastAPI:
    cfg = settings or load_settings()
    mcp_endpoint = McpEndpoint()

    @asynccontextmanager
    async def lifespan(app: FastAPI) -> AsyncIterator[None]:
        cfg.validate_startup()
        if not cfg.database_url:
            raise RuntimeError("DATABASE_URL must be set.")

        pools = DatabasePools(cfg.database_url, cfg.readonly_database_url or cfg.database_url)
        await pools.open()
        app.state.settings = cfg
        app.state.db = pools

        stop_worker = asyncio.Event()
        worker_task: asyncio.Task[None] | None = None
        if cfg.enable_worker_inline:
            worker_task = asyncio.create_task(worker_loop(cfg, stop_worker))

        async with mcp_endpoint.running(cfg.app_public_origin, app_name=cfg.app_name):
            log.info("Budget Management v%s started at %s", __version__, cfg.app_public_origin)
            try:
                yield
            finally:
                if worker_task is not None:
                    stop_worker.set()
                    worker_task.cancel()
                    try:
                        await worker_task
                    except asyncio.CancelledError:
                        pass
                await pools.close()

    app = FastAPI(
        title=cfg.app_name,
        version=__version__,
        docs_url=None,
        redoc_url=None,
        openapi_url=None,
        lifespan=lifespan,
    )
    app.state.settings = cfg

    @app.middleware("http")
    async def security_headers(request: Request, call_next) -> Response:
        response = await call_next(request)
        response.headers.setdefault("X-Content-Type-Options", "nosniff")
        response.headers.setdefault("X-Frame-Options", "DENY")
        response.headers.setdefault("Referrer-Policy", "same-origin")
        if cfg.is_https:
            response.headers.setdefault("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
        # Strict self-contained CSP (zero external scripts/fonts)
        if not request.url.path.startswith("/mcp"):
            response.headers.setdefault(
                "Content-Security-Policy",
                "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; "
                "img-src 'self' data: blob: https://lh3.googleusercontent.com; connect-src 'self'; "
                "font-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'",
            )
        return response

    @app.get("/healthz")
    async def healthz() -> JSONResponse:
        return JSONResponse({"status": "ok", "version": __version__})

    # Mount federated auth (Google OIDC + OAuth 2.1 + PATs)
    app.include_router(oidc_router)
    app.include_router(oauth_router)

    # Mount financial & AI REST APIs (V1 + V2)
    app.include_router(dashboard.router)
    app.include_router(budgets_v2.router)
    app.include_router(wealth_v2.router)
    app.include_router(income_taxes.router)
    app.include_router(intake_gmail.router)
    app.include_router(accounts.router)
    app.include_router(obligations.router)
    app.include_router(transactions.router)
    app.include_router(receipts.router)
    app.include_router(scenarios.router)
    app.include_router(ai.router)
    app.include_router(settings_api.router)

    # Exact /mcp route (not a mount, so no trailing-slash redirect)
    app.router.routes.append(
        Route(oauth_cfg.MCP_PATH, endpoint=mcp_endpoint, methods=["GET", "POST", "DELETE"])
    )

    # Static SvelteKit 5 PWA serving with SPA index.html fallback
    web_dir = Path(cfg.web_dist_dir)
    if not web_dir.is_dir():
        # Local dev fallback to repo web/build
        repo_build = Path(__file__).resolve().parent.parent / "web" / "build"
        if repo_build.is_dir():
            web_dir = repo_build

    @app.get("/{full_path:path}")
    async def serve_pwa(full_path: str) -> Response:
        if full_path.startswith(("api/", "auth/", ".well-known/")):
            return JSONResponse({"detail": "Not found"}, status_code=404)
        if web_dir.is_dir():
            candidate = (web_dir / full_path).resolve()
            if full_path and candidate.is_file() and web_dir.resolve() in candidate.parents:
                headers = None
                if full_path.startswith("icons/") or full_path in ("favicon.ico", "apple-touch-icon.png"):
                    headers = {"Cache-Control": "public, max-age=3600"}
                return FileResponse(candidate, headers=headers)
            index_file = web_dir / "index.html"
            if index_file.is_file():
                return FileResponse(index_file)
        return JSONResponse({"status": "ok", "message": "Budget API running (PWA static build not found)."})

    return app


app = create_app()
