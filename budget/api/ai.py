"""In-app Gemini API financial coach chat and AI insights inbox API routes."""

from __future__ import annotations

from typing import Any

from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel, Field

from budget.api import serialize_row, serialize_rows
from budget.auth.deps import get_db, get_settings, require_user
from budget.auth.sessions import UserContext
from budget.config import Settings
from budget.db import DatabasePools
from budget.services.gemini_service import (
    GeminiError,
    build_financial_context_snapshot,
    chat_financial_advisor,
    generate_ai_insights,
    resolve_gemini_config,
)

router = APIRouter(prefix="/api/ai", tags=["ai"])


class ChatMessageIn(BaseModel):
    role: str
    text: str | None = None
    content: str | None = None


class ChatRequest(BaseModel):
    message: str = Field(min_length=1, max_length=4000)
    month: str | None = None
    current_page: str = Field(default="/", max_length=200)
    allow_actions: bool = True
    history: list[ChatMessageIn] = Field(default_factory=list)


class InsightPatch(BaseModel):
    is_read: bool | None = None
    is_dismissed: bool | None = None


@router.get("/status")
async def ai_status(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    async with db.connection() as conn:
        api_key, model, source = await resolve_gemini_config(conn, settings)
    return {"gemini_configured": bool(api_key), "model": model, "source": source}


@router.post("/chat")
async def ai_chat(
    body: ChatRequest,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    async with db.connection() as conn:
        api_key, model, _source = await resolve_gemini_config(conn, settings)
        if not api_key:
            raise HTTPException(
                status_code=400,
                detail="Gemini API key is not configured. Add it in Settings -> Gemini API Key.",
            )
        snapshot = await build_financial_context_snapshot(conn, budget_month=body.month)
        history_payload = [
            {"role": m.role, "content": (m.content if m.content is not None else (m.text or ""))}
            for m in body.history
        ]
        try:
            result = await chat_financial_advisor(
                conn,
                api_key,
                model,
                body.message,
                history_payload,
                snapshot,
                current_page=body.current_page,
                budget_month=body.month,
                allow_actions=body.allow_actions,
            )
        except GeminiError as exc:
            raise HTTPException(status_code=502, detail=str(exc)) from exc
    return result


@router.get("/insights")
async def list_insights(
    include_dismissed: bool = False,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    where = "1=1" if include_dismissed else "is_dismissed = FALSE"
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"SELECT * FROM ops.ai_insights WHERE {where} ORDER BY is_read ASC, created_at DESC LIMIT 50"  # noqa: S608
            )
            rows = serialize_rows(await cur.fetchall())
    return {"items": rows, "insights": rows}


@router.post("/insights/generate")
async def trigger_generate_insights(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    async with db.connection() as conn:
        api_key, model, _source = await resolve_gemini_config(conn, settings)
        if not api_key:
            raise HTTPException(
                status_code=400,
                detail="Gemini API key is not configured. Add it in Settings -> Gemini API Key.",
            )
        snapshot = await build_financial_context_snapshot(conn)
        try:
            created = await generate_ai_insights(conn, api_key, model, snapshot)
        except GeminiError as exc:
            raise HTTPException(status_code=502, detail=str(exc)) from exc
        await conn.commit()
    return {"insights": serialize_rows(created), "count": len(created)}


@router.patch("/insights/{insight_id}")
async def update_insight(
    insight_id: int,
    body: InsightPatch,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    updates = body.model_dump(exclude_none=True)
    if not updates:
        raise HTTPException(status_code=400, detail="No fields to update")
    clauses = [f"{col} = %s" for col in updates]
    vals = list(updates.values()) + [insight_id]
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"UPDATE ops.ai_insights SET {', '.join(clauses)} WHERE id = %s RETURNING *",  # noqa: S608
                vals,
            )
            row = await cur.fetchone()
            if not row:
                raise HTTPException(status_code=404, detail="Insight not found")
        await conn.commit()
    return {"insight": serialize_row(row)}
