"""Integrations & Admin Settings API: SimpleFIN setup/sync and MCP endpoint metadata."""

from __future__ import annotations

from typing import Any

from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel, Field

from budget.api import serialize_rows
from budget.auth.deps import get_db, get_settings, require_admin, require_user
from budget.auth.oauth_config import resource_url
from budget.auth.sessions import UserContext, record_audit
from budget.config import Settings
from budget.db import DatabasePools
from budget.services.crypto import encrypt_secret
from budget.services.simplefin import SimpleFINError, claim_setup_token
from budget.worker import resolve_simplefin_url, run_full_sync_cycle

router = APIRouter(tags=["settings"])


class SimpleFINClaimRequest(BaseModel):
    setup_token: str = Field(min_length=8)
    sync_immediately: bool = True


@router.get("/api/settings/integrations")
@router.get("/api/settings/status")
async def get_integrations(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    async with db.connection() as conn:
        sf_url = await resolve_simplefin_url(conn, settings)
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT id, provider, status, accounts_synced, transactions_added,
                       transactions_updated, bills_matched, error_message, started_at, finished_at
                FROM ops.sync_runs
                ORDER BY started_at DESC
                LIMIT 15
                """
            )
            runs = serialize_rows(await cur.fetchall())

    sf_connected = bool(sf_url) or any(r.get("provider") == "simplefin" and r.get("status") == "succeeded" for r in runs)

    return {
        "simplefin_configured": sf_connected,
        "last_sync": runs[0] if runs else None,
        "sync_runs": runs,
        "app_public_origin": settings.app_public_origin,
        "mcp_endpoint_url": resource_url(settings.app_public_origin),
        "mcp_url": resource_url(settings.app_public_origin),
    }


@router.get("/api/sync/runs")
async def list_sync_runs(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT id, provider, status, accounts_synced, transactions_added,
                       transactions_updated, bills_matched, error_message, started_at, finished_at
                FROM ops.sync_runs
                ORDER BY started_at DESC
                LIMIT 20
                """
            )
            runs = serialize_rows(await cur.fetchall())
    return {"items": runs, "runs": runs}


@router.post("/api/settings/simplefin/claim")
async def claim_simplefin_token(
    body: SimpleFINClaimRequest,
    user: UserContext = Depends(require_admin),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    try:
        access_url = await claim_setup_token(body.setup_token)
    except SimpleFINError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc

    encrypted = encrypt_secret(access_url, settings.effective_secret_key)
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO ops.kv_settings (key, value_encrypted, is_secret, updated_by, updated_at)
                VALUES ('simplefin_access_url', %s, TRUE, %s, NOW())
                ON CONFLICT (key) DO UPDATE SET
                    value_encrypted = EXCLUDED.value_encrypted,
                    is_secret = TRUE,
                    updated_by = EXCLUDED.updated_by,
                    updated_at = NOW()
                """,
                (encrypted, user.id),
            )
        await record_audit(conn, "settings.simplefin.claimed", user_id=user.id, actor_email=user.email)
        await conn.commit()

        sync_summary = None
        if body.sync_immediately:
            sync_summary = await run_full_sync_cycle(conn, settings, lookback_days=42)

    return {"ok": True, "simplefin_configured": True, "sync": sync_summary}


@router.post("/api/settings/simplefin/sync")
@router.post("/api/sync/simplefin")
async def trigger_simplefin_sync(
    lookback_days: int = 42,
    user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    async with db.connection() as conn:
        sf_url = await resolve_simplefin_url(conn, settings)
        if not sf_url:
            raise HTTPException(status_code=400, detail="SimpleFIN is not configured yet.")
        summary = await run_full_sync_cycle(conn, settings, lookback_days=max(7, min(90, lookback_days)))
        await record_audit(conn, "settings.simplefin.sync", user_id=user.id, actor_email=user.email)
        await conn.commit()
    return summary
