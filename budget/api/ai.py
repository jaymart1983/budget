"""MCP-generated AI insights inbox API routes (read, mark read, dismiss)."""

from __future__ import annotations

from typing import Any

from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel

from budget.api import serialize_row, serialize_rows
from budget.auth.deps import get_db, require_user
from budget.auth.sessions import UserContext
from budget.db import DatabasePools

router = APIRouter(prefix="/api/ai", tags=["ai"])


class InsightPatch(BaseModel):
    is_read: bool | None = None
    is_dismissed: bool | None = None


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
