"""Integrations & Admin Settings API: SimpleFIN setup/sync and encrypted Gemini API key config."""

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
from budget.services.gemini_service import encrypt_secret, resolve_gemini_config
from budget.services.simplefin import SimpleFINError, claim_setup_token
from budget.worker import resolve_simplefin_url, run_full_sync_cycle

router = APIRouter(tags=["settings"])


class SimpleFINClaimRequest(BaseModel):
    setup_token: str = Field(min_length=8)
    sync_immediately: bool = True


class GeminiConfigRequest(BaseModel):
    api_key: str | None = None
    model: str = Field(default="gemini-2.5-flash", min_length=3, max_length=80)


@router.get("/api/settings/integrations")
@router.get("/api/settings/status")
async def get_integrations(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    async with db.connection() as conn:
        sf_url = await resolve_simplefin_url(conn, settings)
        gemini_key, gemini_model, gemini_source = await resolve_gemini_config(conn, settings)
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
        "gemini_configured": bool(gemini_key),
        "gemini_model": gemini_model,
        "gemini_source": gemini_source,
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


@router.post("/api/settings/gemini")
async def save_gemini_settings(
    body: GeminiConfigRequest,
    user: UserContext = Depends(require_admin),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            if body.api_key is not None and body.api_key.strip():
                enc = encrypt_secret(body.api_key.strip(), settings.effective_secret_key)
                await cur.execute(
                    """
                    INSERT INTO ops.kv_settings (key, value_encrypted, is_secret, updated_by, updated_at)
                    VALUES ('gemini_api_key', %s, TRUE, %s, NOW())
                    ON CONFLICT (key) DO UPDATE SET
                        value_encrypted = EXCLUDED.value_encrypted,
                        updated_by = EXCLUDED.updated_by,
                        updated_at = NOW()
                    """,
                    (enc, user.id),
                )
            await cur.execute(
                """
                INSERT INTO ops.kv_settings (key, value_encrypted, is_secret, updated_by, updated_at)
                VALUES ('gemini_model', %s, FALSE, %s, NOW())
                ON CONFLICT (key) DO UPDATE SET
                    value_encrypted = EXCLUDED.value_encrypted,
                    is_secret = FALSE,
                    updated_by = EXCLUDED.updated_by,
                    updated_at = NOW()
                """,
                (body.model.strip(), user.id),
            )
        await record_audit(conn, "settings.gemini.updated", user_id=user.id, actor_email=user.email)
        await conn.commit()
        key, model, source = await resolve_gemini_config(conn, settings)
    return {"ok": True, "gemini_configured": bool(key), "model": model, "source": source}


@router.delete("/api/settings/gemini")
async def clear_gemini_key(
    user: UserContext = Depends(require_admin),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM ops.kv_settings WHERE key = 'gemini_api_key'")
        await record_audit(conn, "settings.gemini.cleared", user_id=user.id, actor_email=user.email)
        await conn.commit()
    return {"ok": True}
