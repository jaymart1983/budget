"""Unified Camera/PDF/Gmail AI Intake Queue, AI & Gmail Settings, and Household Preferences API."""

from __future__ import annotations

import asyncio
import base64
import json
import logging
from typing import Any, Literal

from fastapi import APIRouter, Body, Depends, File, Form, HTTPException, Query, Request, UploadFile
from pydantic import BaseModel, Field

from budget.api import parse_month, serialize_row, serialize_rows
from budget.auth.deps import get_db, get_settings, require_admin, require_user
from budget.auth.sessions import UserContext, record_audit
from budget.config import Settings
from budget.db import DatabasePools
from budget.services.ai_worker import (
    DEFAULT_GEMINI_MODEL,
    GeminiWorkerError,
    apply_intake_document,
    process_intake_document,
    resolve_gemini_config,
    run_monthly_budget_review,
)
from budget.services.crypto import decrypt_secret, encrypt_secret
from budget.services.gmail_sync import sync_gmail_connections, test_gmail_connection

log = logging.getLogger("budget.api.intake_gmail")

router = APIRouter(tags=["intake_gmail"])

MAX_UPLOAD_BYTES = 15 * 1024 * 1024
_VALID_HINT_TYPES = frozenset({"auto", "paystub", "receipt", "tax_form", "bill_statement"})
_VALID_SOURCES = frozenset({"camera", "upload", "gmail"})
_EXT_TO_MIME: dict[str, str] = {
    ".pdf": "application/pdf",
    ".jpg": "image/jpeg",
    ".jpeg": "image/jpeg",
    ".png": "image/png",
    ".webp": "image/webp",
    ".heic": "image/heic",
    ".heif": "image/heif",
    ".gif": "image/gif",
    ".txt": "text/plain",
    ".csv": "text/csv",
}
_DEFAULT_PREFERENCES: dict[str, Any] = {
    "primary_checking_account_ids": [],
    "default_theme": "system",
    "auto_create_monthly_budget": True,
}
_AVAILABLE_GEMINI_MODELS = (
    "gemini-3.8-flash",
    "gemini-3.5-flash-lite",
    "gemini-3.5-flash",
    "gemini-4-hydrogen",
    "gemini-4-neon",
)

# Hold strong references to background tasks until completion
_BACKGROUND_TASKS: set[asyncio.Task[Any]] = set()

_INTAKE_LIST_COLS = """
    id, source, hint_type, detected_type, filename, mime_type,
    raw_text, user_instructions, status, extracted_json, confidence,
    error_message, target_table, target_id,
    (file_bytes_b64 <> '') AS has_file,
    created_at, updated_at
"""


def _spawn_intake_processing(db: DatabasePools, doc_id: int, settings: Settings) -> None:
    async def _runner() -> None:
        try:
            async with db.connection() as conn:
                await process_intake_document(conn, doc_id, settings)
        except Exception:  # noqa: BLE001
            log.exception("Background intake processing failed for document %s", doc_id)

    task = asyncio.create_task(_runner())
    _BACKGROUND_TASKS.add(task)
    task.add_done_callback(_BACKGROUND_TASKS.discard)


def _resolve_upload_mime(content_type: str | None, filename: str) -> str:
    raw = (content_type or "").split(";")[0].strip().lower()
    if raw == "image/jpg":
        return "image/jpeg"
    if raw.startswith("image/") or raw == "application/pdf" or raw.startswith("text/"):
        return raw
    lower_fn = (filename or "").lower()
    for ext, inferred in _EXT_TO_MIME.items():
        if lower_fn.endswith(ext):
            return inferred
    return ""


class IntakeConfirmRequest(BaseModel):
    overrides: dict[str, Any] | None = None


class IntakeReprocessRequest(BaseModel):
    user_instructions: str | None = None
    hint_type: str | None = None


class AiSettingsUpdate(BaseModel):
    gemini_api_key: str | None = None
    gemini_model: str | None = None
    clear: bool = False


class GmailSlotUpdate(BaseModel):
    email_address: str = Field(min_length=3, max_length=254)
    display_label: str = Field(default="", max_length=120)
    auth_mode: Literal["imap_app_password", "gmail_oauth"] = "imap_app_password"
    secret: str | None = None
    gmail_label: str = Field(default="Budget", min_length=1, max_length=120)
    search_query: str = Field(default="", max_length=300)
    is_enabled: bool = True


class GmailSlotTestRequest(BaseModel):
    email_address: str | None = None
    auth_mode: Literal["imap_app_password", "gmail_oauth"] | None = None
    secret: str | None = None
    gmail_label: str | None = None


class PreferencesUpdate(BaseModel):
    primary_checking_account_ids: list[int] | None = None
    default_theme: Literal[
        "midnight-emerald",
        "obsidian-violet",
        "nordic-slate",
        "daylight-clean",
        "warm-parchment",
        "system",
        "light",
        "dark",
    ] | None = None
    auto_create_monthly_budget: bool | None = None


# ---------------------------------------------------------------------------
# Unified Camera / PDF / Text Intake Endpoints
# ---------------------------------------------------------------------------


@router.post("/api/intake/upload", status_code=202)
async def upload_intake_document(
    request: Request,
    file: UploadFile = File(...),
    hint_type: str = Form(default="auto"),
    source: str = Form(default="upload"),
    user_instructions: str = Form(default=""),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    clean_hint = hint_type.strip().lower() or "auto"
    if clean_hint not in _VALID_HINT_TYPES:
        raise HTTPException(status_code=400, detail=f"Invalid hint_type: {hint_type!r}")
    clean_source = source.strip().lower() or "upload"
    if clean_source not in _VALID_SOURCES:
        raise HTTPException(status_code=400, detail=f"Invalid source: {source!r}")

    raw_bytes = await file.read()
    if not raw_bytes:
        raise HTTPException(status_code=400, detail="Uploaded file is empty.")
    if len(raw_bytes) > MAX_UPLOAD_BYTES:
        raise HTTPException(status_code=413, detail="File too large (maximum 15 MB).")

    filename = str(file.filename or "upload").strip()[:200]
    mime_type = _resolve_upload_mime(file.content_type, filename)
    if not mime_type:
        raise HTTPException(
            status_code=400,
            detail="Unsupported file type. Upload an image (JPG/PNG/WebP/HEIC), PDF, or text file.",
        )

    b64_payload = base64.b64encode(raw_bytes).decode("ascii")
    raw_text = raw_bytes.decode("utf-8", errors="replace")[:35000] if mime_type.startswith("text/") else ""

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"""
                INSERT INTO ops.intake_documents (
                    source, hint_type, detected_type, filename, mime_type,
                    file_bytes_b64, raw_text, user_instructions, status
                )
                VALUES (%s, %s, 'pending', %s, %s, %s, %s, %s, 'queued')
                RETURNING {_INTAKE_LIST_COLS}
                """,  # noqa: S608
                (
                    clean_source,
                    clean_hint,
                    filename,
                    mime_type,
                    b64_payload,
                    raw_text,
                    user_instructions.strip()[:2000],
                ),
            )
            doc = serialize_row(await cur.fetchone()) or {}
        await conn.commit()

    doc_id = int(doc["id"])
    _spawn_intake_processing(request.app.state.db, doc_id, request.app.state.settings)
    return {**doc, "document": doc}


@router.get("/api/intake/documents")
async def list_intake_documents(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"""
                SELECT {_INTAKE_LIST_COLS}
                FROM ops.intake_documents
                ORDER BY created_at DESC, id DESC
                LIMIT 50
                """  # noqa: S608
            )
            rows = serialize_rows(await cur.fetchall())
    return {"items": rows, "documents": rows}


@router.get("/api/intake/documents/{doc_id}")
async def get_intake_document(
    doc_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                f"SELECT {_INTAKE_LIST_COLS} FROM ops.intake_documents WHERE id = %s",  # noqa: S608
                (doc_id,),
            )
            row = await cur.fetchone()
    if not row:
        raise HTTPException(status_code=404, detail="Intake document not found.")
    doc = serialize_row(row) or {}
    return {**doc, "document": doc}


@router.post("/api/intake/documents/{doc_id}/confirm")
async def confirm_intake_document(
    doc_id: int,
    body: IntakeConfirmRequest | None = Body(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    overrides = body.overrides if body else None
    async with db.connection() as conn:
        try:
            return await apply_intake_document(conn, doc_id, overrides=overrides)
        except ValueError as exc:
            msg = str(exc)
            status_code = 404 if "not found" in msg.lower() else 400
            raise HTTPException(status_code=status_code, detail=msg) from exc


@router.post("/api/intake/documents/{doc_id}/reprocess", status_code=202)
async def reprocess_intake_document(
    doc_id: int,
    request: Request,
    body: IntakeReprocessRequest | None = Body(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    req = body or IntakeReprocessRequest()
    new_hint: str | None = None
    if req.hint_type is not None:
        clean_hint = req.hint_type.strip().lower()
        if clean_hint not in _VALID_HINT_TYPES:
            raise HTTPException(status_code=400, detail=f"Invalid hint_type: {req.hint_type!r}")
        new_hint = clean_hint

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT id, hint_type, user_instructions FROM ops.intake_documents WHERE id = %s", (doc_id,))
            existing = await cur.fetchone()
            if not existing:
                raise HTTPException(status_code=404, detail="Intake document not found.")

            updated_hint = new_hint if new_hint is not None else existing["hint_type"]
            updated_instr = (
                req.user_instructions.strip()[:2000]
                if req.user_instructions is not None
                else existing["user_instructions"]
            )
            await cur.execute(
                f"""
                UPDATE ops.intake_documents
                SET hint_type = %s,
                    user_instructions = %s,
                    detected_type = 'pending',
                    status = 'queued',
                    error_message = '',
                    updated_at = NOW()
                WHERE id = %s
                RETURNING {_INTAKE_LIST_COLS}
                """,  # noqa: S608
                (updated_hint, updated_instr, doc_id),
            )
            doc = serialize_row(await cur.fetchone()) or {}
        await conn.commit()

    _spawn_intake_processing(request.app.state.db, doc_id, request.app.state.settings)
    return {**doc, "document": doc}


@router.delete("/api/intake/documents/{doc_id}")
async def delete_intake_document(
    doc_id: int,
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("DELETE FROM ops.intake_documents WHERE id = %s RETURNING id", (doc_id,))
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail="Intake document not found.")
        await conn.commit()
    return {"ok": True, "id": doc_id}


# ---------------------------------------------------------------------------
# AI Settings & Monthly Budget Review
# ---------------------------------------------------------------------------


@router.get("/api/settings/ai")
async def get_ai_settings(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "SELECT key, value_encrypted, is_secret FROM ops.kv_settings WHERE key IN ('gemini_api_key', 'gemini_model')"
            )
            kv_rows = {str(r["key"]): r for r in await cur.fetchall()}
        api_key, model = await resolve_gemini_config(conn, settings)

    db_key = ""
    if "gemini_api_key" in kv_rows:
        db_key = decrypt_secret(
            str(kv_rows["gemini_api_key"]["value_encrypted"] or ""),
            settings.effective_secret_key,
            is_secret=bool(kv_rows["gemini_api_key"]["is_secret"]),
        ).strip()

    if db_key:
        key_source = "database"
    elif settings.gemini_api_key.strip():
        key_source = "env_or_file"
    else:
        key_source = "none"

    return {
        "gemini_configured": bool(api_key),
        "key_source": key_source,
        "gemini_model": model,
        "default_model": DEFAULT_GEMINI_MODEL,
        "available_models": list(_AVAILABLE_GEMINI_MODELS),
    }


@router.put("/api/settings/ai")
async def update_ai_settings(
    body: AiSettingsUpdate,
    user: UserContext = Depends(require_admin),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            if body.clear:
                await cur.execute("DELETE FROM ops.kv_settings WHERE key = 'gemini_api_key'")
            elif body.gemini_api_key is not None and body.gemini_api_key.strip():
                encrypted = encrypt_secret(body.gemini_api_key.strip(), settings.effective_secret_key)
                await cur.execute(
                    """
                    INSERT INTO ops.kv_settings (key, value_encrypted, is_secret, updated_by, updated_at)
                    VALUES ('gemini_api_key', %s, TRUE, %s, NOW())
                    ON CONFLICT (key) DO UPDATE SET
                        value_encrypted = EXCLUDED.value_encrypted,
                        is_secret = TRUE,
                        updated_by = EXCLUDED.updated_by,
                        updated_at = NOW()
                    """,
                    (encrypted, user.id),
                )

            if body.gemini_model is not None and body.gemini_model.strip():
                clean_model = body.gemini_model.strip()[:80]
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
                    (clean_model, user.id),
                )

        await record_audit(
            conn,
            "settings.ai.updated",
            user_id=user.id,
            actor_email=user.email,
            detail={"cleared": body.clear, "model_updated": bool(body.gemini_model)},
        )
        await conn.commit()
        api_key, model = await resolve_gemini_config(conn, settings)

    return {
        "ok": True,
        "gemini_configured": bool(api_key),
        "gemini_model": model,
        "default_model": DEFAULT_GEMINI_MODEL,
    }


@router.post("/api/ai/budget-review")
async def trigger_budget_review(
    month: str | None = Query(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    month_start = parse_month(month)
    async with db.connection() as conn:
        try:
            insight = await run_monthly_budget_review(conn, month_start, settings)
        except GeminiWorkerError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {"ok": True, "month": month_start.strftime("%Y-%m"), "insight": insight}


# ---------------------------------------------------------------------------
# Dual-Account Gmail Settings & Sync Endpoints
# ---------------------------------------------------------------------------


def _validate_slot(slot: int) -> None:
    if slot not in (1, 2):
        raise HTTPException(status_code=400, detail="Gmail account slot must be 1 or 2.")


def _prepare_gmail_secret(auth_mode: str, raw_secret: str) -> str:
    clean = raw_secret.strip()
    if auth_mode == "gmail_oauth" and clean and not clean.startswith("{"):
        return json.dumps({"refresh_token": clean})
    return clean


@router.get("/api/settings/gmail")
async def get_gmail_settings(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                """
                SELECT id, account_slot, email_address, display_label, auth_mode,
                       (credentials_encrypted <> '') AS has_credentials,
                       gmail_label, search_query, is_enabled, last_synced_at, last_error,
                       created_at, updated_at
                FROM ops.gmail_connections
                ORDER BY account_slot ASC
                """
            )
            slots = serialize_rows(await cur.fetchall())

            await cur.execute(
                """
                SELECT m.id, m.connection_id, c.account_slot, c.email_address,
                       m.external_message_id, m.subject, m.sender, m.received_at,
                       m.intake_document_id, m.status, m.created_at
                FROM ops.gmail_ingested_messages m
                JOIN ops.gmail_connections c ON c.id = m.connection_id
                ORDER BY m.created_at DESC, m.id DESC
                LIMIT 20
                """
            )
            recent_messages = serialize_rows(await cur.fetchall())

    return {"slots": slots, "recent_messages": recent_messages}


@router.put("/api/settings/gmail/{slot}")
async def upsert_gmail_slot(
    slot: int,
    body: GmailSlotUpdate,
    user: UserContext = Depends(require_admin),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    _validate_slot(slot)
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "SELECT id, credentials_encrypted FROM ops.gmail_connections WHERE account_slot = %s",
                (slot,),
            )
            existing = await cur.fetchone()

            if body.secret is not None and body.secret.strip():
                normalized_secret = _prepare_gmail_secret(body.auth_mode, body.secret)
                cred_enc = encrypt_secret(normalized_secret, settings.effective_secret_key)
            elif existing:
                cred_enc = str(existing["credentials_encrypted"] or "")
            else:
                raise HTTPException(
                    status_code=400,
                    detail="A credential secret (App Password or OAuth refresh token) is required when creating a Gmail slot.",
                )

            await cur.execute(
                """
                INSERT INTO ops.gmail_connections (
                    account_slot, email_address, display_label, auth_mode,
                    credentials_encrypted, gmail_label, search_query, is_enabled, updated_at
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, NOW())
                ON CONFLICT (account_slot) DO UPDATE SET
                    email_address = EXCLUDED.email_address,
                    display_label = EXCLUDED.display_label,
                    auth_mode = EXCLUDED.auth_mode,
                    credentials_encrypted = EXCLUDED.credentials_encrypted,
                    gmail_label = EXCLUDED.gmail_label,
                    search_query = EXCLUDED.search_query,
                    is_enabled = EXCLUDED.is_enabled,
                    last_error = '',
                    updated_at = NOW()
                RETURNING id, account_slot, email_address, display_label, auth_mode,
                          (credentials_encrypted <> '') AS has_credentials,
                          gmail_label, search_query, is_enabled, last_synced_at, last_error,
                          created_at, updated_at
                """,
                (
                    slot,
                    body.email_address.strip(),
                    body.display_label.strip(),
                    body.auth_mode,
                    cred_enc,
                    body.gmail_label.strip() or "Budget",
                    body.search_query.strip(),
                    body.is_enabled,
                ),
            )
            saved = serialize_row(await cur.fetchone()) or {}
        await record_audit(
            conn,
            "settings.gmail.updated",
            user_id=user.id,
            actor_email=user.email,
            detail={"slot": slot, "auth_mode": body.auth_mode},
        )
        await conn.commit()

    return {"ok": True, "slot": saved}


@router.delete("/api/settings/gmail/{slot}")
async def delete_gmail_slot(
    slot: int,
    user: UserContext = Depends(require_admin),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    _validate_slot(slot)
    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute(
                "DELETE FROM ops.gmail_connections WHERE account_slot = %s RETURNING id",
                (slot,),
            )
            if not await cur.fetchone():
                raise HTTPException(status_code=404, detail=f"Gmail slot {slot} is not configured.")
        await record_audit(
            conn,
            "settings.gmail.deleted",
            user_id=user.id,
            actor_email=user.email,
            detail={"slot": slot},
        )
        await conn.commit()
    return {"ok": True, "slot": slot}


@router.post("/api/settings/gmail/{slot}/test")
async def test_gmail_slot(
    slot: int,
    body: GmailSlotTestRequest | None = Body(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    _validate_slot(slot)
    req = body or GmailSlotTestRequest()

    async with db.connection() as conn:
        async with conn.cursor() as cur:
            await cur.execute("SELECT * FROM ops.gmail_connections WHERE account_slot = %s", (slot,))
            existing = await cur.fetchone()

    email_address = (req.email_address or (existing["email_address"] if existing else "") or "").strip()
    auth_mode = (req.auth_mode or (existing["auth_mode"] if existing else "imap_app_password") or "imap_app_password").strip()
    gmail_label = (req.gmail_label or (existing["gmail_label"] if existing else "Budget") or "Budget").strip()

    if req.secret and req.secret.strip():
        secret_value = _prepare_gmail_secret(auth_mode, req.secret)
    elif existing and existing.get("credentials_encrypted"):
        secret_value = decrypt_secret(
            str(existing["credentials_encrypted"]),
            settings.effective_secret_key,
            is_secret=True,
        )
    else:
        raise HTTPException(status_code=404, detail=f"Gmail slot {slot} is not configured and no secret provided.")

    return await test_gmail_connection(email_address, auth_mode, secret_value, gmail_label, settings)


@router.post("/api/settings/gmail/sync-now")
async def sync_gmail_now(
    request: Request,
    slot: int | None = Query(default=None),
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
    settings: Settings = Depends(get_settings),
) -> dict[str, Any]:
    if slot is not None:
        _validate_slot(slot)
    async with db.connection() as conn:
        summary = await sync_gmail_connections(conn, settings, slot=slot)

    for doc_id in summary.get("created_document_ids") or []:
        _spawn_intake_processing(request.app.state.db, int(doc_id), request.app.state.settings)

    return summary


# ---------------------------------------------------------------------------
# Household Preferences (non-secret JSON in ops.kv_settings)
# ---------------------------------------------------------------------------


async def _load_preferences(conn: Any) -> dict[str, Any]:
    prefs = dict(_DEFAULT_PREFERENCES)
    async with conn.cursor() as cur:
        await cur.execute("SELECT value_encrypted FROM ops.kv_settings WHERE key = 'household_preferences'")
        row = await cur.fetchone()
    if row and row.get("value_encrypted"):
        try:
            stored = json.loads(str(row["value_encrypted"]))
            if isinstance(stored, dict):
                prefs.update(stored)
        except json.JSONDecodeError:
            pass
    return prefs


@router.get("/api/settings/preferences")
async def get_preferences(
    _user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        prefs = await _load_preferences(conn)
    return {**prefs, "preferences": prefs}


@router.put("/api/settings/preferences")
async def update_preferences(
    body: PreferencesUpdate,
    user: UserContext = Depends(require_user),
    db: DatabasePools = Depends(get_db),
) -> dict[str, Any]:
    async with db.connection() as conn:
        prefs = await _load_preferences(conn)
        updates = body.model_dump(exclude_none=True)
        if "primary_checking_account_ids" in updates:
            prefs["primary_checking_account_ids"] = [int(x) for x in updates["primary_checking_account_ids"]]
        if "default_theme" in updates:
            prefs["default_theme"] = updates["default_theme"]
        if "auto_create_monthly_budget" in updates:
            prefs["auto_create_monthly_budget"] = bool(updates["auto_create_monthly_budget"])

        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO ops.kv_settings (key, value_encrypted, is_secret, updated_by, updated_at)
                VALUES ('household_preferences', %s, FALSE, %s, NOW())
                ON CONFLICT (key) DO UPDATE SET
                    value_encrypted = EXCLUDED.value_encrypted,
                    is_secret = FALSE,
                    updated_by = EXCLUDED.updated_by,
                    updated_at = NOW()
                """,
                (json.dumps(prefs), user.id),
            )
        await conn.commit()
    return {**prefs, "preferences": prefs}
