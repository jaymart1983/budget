"""Dual-account Gmail ingestion service supporting IMAP App Password and Gmail OAuth 2.0."""

from __future__ import annotations

import asyncio
import base64
import email
import email.policy
import html
import imaplib
import json
import logging
import re
from dataclasses import dataclass, field
from datetime import UTC, datetime
from email.utils import parsedate_to_datetime
from typing import Any

import httpx

from budget.config import Settings
from budget.services.crypto import decrypt_secret

log = logging.getLogger("budget.services.gmail_sync")

IMAP_HOST = "imap.gmail.com"
IMAP_PORT = 993
GOOGLE_TOKEN_URL = "https://oauth2.googleapis.com/token"  # noqa: S105
GMAIL_API_BASE = "https://gmail.googleapis.com/gmail/v1/users/me"

MAX_MESSAGES_PER_SYNC = 15
MAX_ATTACHMENT_BYTES = 15 * 1024 * 1024
ALLOWED_ATTACHMENT_MIMES = frozenset(
    {
        "application/pdf",
        "image/jpeg",
        "image/png",
        "image/webp",
    }
)
_EXT_TO_MIME: dict[str, str] = {
    ".pdf": "application/pdf",
    ".jpg": "image/jpeg",
    ".jpeg": "image/jpeg",
    ".png": "image/png",
    ".webp": "image/webp",
}
_STYLE_SCRIPT_RE = re.compile(r"<(script|style)[^>]*>.*?</\1>", re.IGNORECASE | re.DOTALL)
_HTML_TAG_RE = re.compile(r"<[^>]+>")
_MULTI_SPACE_RE = re.compile(r"[ \t]+")
_MULTI_NL_RE = re.compile(r"\n{3,}")


class GmailSyncError(RuntimeError):
    """Raised when a Gmail sync operation fails for a specific account."""


@dataclass
class FetchedAttachment:
    filename: str
    mime_type: str
    data_b64: str


@dataclass
class FetchedEmail:
    external_message_id: str
    subject: str
    sender: str
    received_at: datetime | None
    body_text: str
    attachments: list[FetchedAttachment] = field(default_factory=list)


def _quote_imap_mailbox(label: str) -> str:
    clean = (label or "Budget").strip() or "Budget"
    escaped = clean.replace("\\", "\\\\").replace('"', '\\"')
    return f'"{escaped}"'


def _normalize_mime(mime_type: str, filename: str = "") -> str:
    clean = (mime_type or "").split(";")[0].strip().lower()
    if clean == "image/jpg":
        return "image/jpeg"
    if clean in ALLOWED_ATTACHMENT_MIMES:
        return clean
    if clean in ("", "application/octet-stream") and filename:
        lower_fn = filename.lower()
        for ext, inferred in _EXT_TO_MIME.items():
            if lower_fn.endswith(ext):
                return inferred
    return clean


def _strip_html(raw_html: str) -> str:
    no_scripts = _STYLE_SCRIPT_RE.sub(" ", raw_html)
    no_tags = _HTML_TAG_RE.sub("\n", no_scripts)
    unescaped = html.unescape(no_tags)
    lines = [_MULTI_SPACE_RE.sub(" ", line).strip() for line in unescaped.splitlines()]
    return _MULTI_NL_RE.sub("\n\n", "\n".join(line for line in lines if line)).strip()


def _parse_email_datetime(raw_date: str | None) -> datetime | None:
    if not raw_date:
        return None
    try:
        dt = parsedate_to_datetime(raw_date)
    except (TypeError, ValueError):
        return None
    if dt.tzinfo is None:
        return dt.replace(tzinfo=UTC)
    return dt


def _decode_b64url(data: str) -> bytes:
    cleaned = data.strip()
    padding = "=" * (-len(cleaned) % 4)
    return base64.urlsafe_b64decode(cleaned + padding)


def _parse_oauth_secret(secret_value: str) -> tuple[str, str]:
    """Return ``(refresh_token, access_token)`` from JSON or raw refresh token string."""
    raw = (secret_value or "").strip()
    if not raw:
        return "", ""
    if raw.startswith("{"):
        try:
            obj = json.loads(raw)
            if isinstance(obj, dict):
                return (
                    str(obj.get("refresh_token") or "").strip(),
                    str(obj.get("access_token") or "").strip(),
                )
        except json.JSONDecodeError:
            pass
    return raw, ""


def _parse_rfc822_message(uid_key: str, raw_bytes: bytes) -> FetchedEmail:
    msg = email.message_from_bytes(raw_bytes, policy=email.policy.default)
    subject = str(msg.get("Subject") or "").strip()
    sender = str(msg.get("From") or "").strip()
    received_at = _parse_email_datetime(msg.get("Date"))

    plain_parts: list[str] = []
    html_parts: list[str] = []
    attachments: list[FetchedAttachment] = []

    if msg.is_multipart():
        for part in msg.walk():
            if part.is_multipart():
                continue
            ctype = str(part.get_content_type() or "").lower()
            filename = str(part.get_filename() or "").strip()
            norm_mime = _normalize_mime(ctype, filename)
            disp = str(part.get_content_disposition() or "").lower()

            if norm_mime in ALLOWED_ATTACHMENT_MIMES:
                payload = part.get_payload(decode=True)
                if payload and len(payload) <= MAX_ATTACHMENT_BYTES:
                    attachments.append(
                        FetchedAttachment(
                            filename=filename or f"attachment.{norm_mime.split('/')[-1]}",
                            mime_type=norm_mime,
                            data_b64=base64.b64encode(payload).decode("ascii"),
                        )
                    )
            elif disp != "attachment" and ctype == "text/plain":
                try:
                    content = part.get_content()
                except (LookupError, ValueError):
                    raw_p = part.get_payload(decode=True) or b""
                    content = raw_p.decode("utf-8", errors="replace")
                if content:
                    plain_parts.append(str(content))
            elif disp != "attachment" and ctype == "text/html":
                try:
                    content = part.get_content()
                except (LookupError, ValueError):
                    raw_p = part.get_payload(decode=True) or b""
                    content = raw_p.decode("utf-8", errors="replace")
                if content:
                    html_parts.append(str(content))
    else:
        ctype = str(msg.get_content_type() or "").lower()
        try:
            content = msg.get_content()
        except (LookupError, ValueError):
            raw_p = msg.get_payload(decode=True) or b""
            content = raw_p.decode("utf-8", errors="replace")
        if ctype == "text/html":
            html_parts.append(str(content))
        else:
            plain_parts.append(str(content))

    body_text = "\n\n".join(p.strip() for p in plain_parts if p.strip())
    if not body_text and html_parts:
        body_text = _strip_html("\n\n".join(html_parts))

    return FetchedEmail(
        external_message_id=uid_key,
        subject=subject,
        sender=sender,
        received_at=received_at,
        body_text=body_text[:30000],
        attachments=attachments,
    )


def _imap_fetch_unseen(
    email_address: str,
    app_password: str,
    gmail_label: str,
    existing_ids: set[str],
    *,
    limit: int = MAX_MESSAGES_PER_SYNC,
) -> list[FetchedEmail]:
    label = (gmail_label or "Budget").strip() or "Budget"
    mailbox = _quote_imap_mailbox(label)
    imap = imaplib.IMAP4_SSL(IMAP_HOST, IMAP_PORT, timeout=30)
    try:
        imap.login(email_address, app_password)
        status, select_data = imap.select(mailbox, readonly=True)
        if status != "OK":
            detail = (
                select_data[0].decode("utf-8", errors="replace")
                if select_data and isinstance(select_data[0], bytes)
                else str(select_data)
            )
            raise GmailSyncError(f"IMAP label '{label}' not found or inaccessible: {detail}")

        status, search_data = imap.uid("search", None, "ALL")
        if status != "OK" or not search_data or not search_data[0]:
            return []

        raw_uids = search_data[0].decode("ascii", errors="ignore").split()
        recent_uids = raw_uids[-limit:] if len(raw_uids) > limit else raw_uids

        results: list[FetchedEmail] = []
        for uid_str in recent_uids:
            uid_key = f"imap:{label}:{uid_str}"
            if uid_key in existing_ids or uid_str in existing_ids:
                continue
            f_status, msg_data = imap.uid("fetch", uid_str, "(RFC822)")
            if f_status != "OK" or not msg_data:
                continue
            raw_bytes: bytes | None = None
            for part in msg_data:
                if isinstance(part, tuple) and len(part) >= 2 and isinstance(part[1], (bytes, bytearray)):
                    raw_bytes = bytes(part[1])
                    break
            if raw_bytes is None:
                continue
            results.append(_parse_rfc822_message(uid_key, raw_bytes))
        return results
    finally:
        try:
            imap.logout()
        except Exception as logout_exc:  # noqa: BLE001
            log.debug("IMAP logout cleanup ignored: %s", logout_exc)


def _imap_test_login(email_address: str, app_password: str, gmail_label: str) -> dict[str, Any]:
    label = (gmail_label or "Budget").strip() or "Budget"
    mailbox = _quote_imap_mailbox(label)
    imap = imaplib.IMAP4_SSL(IMAP_HOST, IMAP_PORT, timeout=20)
    try:
        imap.login(email_address, app_password)
        status, select_data = imap.select(mailbox, readonly=True)
        if status != "OK":
            detail = (
                select_data[0].decode("utf-8", errors="replace")
                if select_data and isinstance(select_data[0], bytes)
                else str(select_data)
            )
            return {
                "ok": False,
                "auth_mode": "imap_app_password",
                "detail": f"Logged in, but label '{label}' could not be selected ({detail}).",
                "message_count": None,
            }
        count: int | None = None
        if select_data and isinstance(select_data[0], bytes):
            try:
                count = int(select_data[0].decode("ascii").strip())
            except ValueError:
                count = None
        return {
            "ok": True,
            "auth_mode": "imap_app_password",
            "detail": f"Connected to {email_address} and verified label '{label}'.",
            "message_count": count,
        }
    finally:
        try:
            imap.logout()
        except Exception as logout_exc:  # noqa: BLE001
            log.debug("IMAP test logout cleanup ignored: %s", logout_exc)


async def _refresh_google_access_token(
    client: httpx.AsyncClient,
    refresh_token: str,
    settings: Settings,
) -> str:
    if not settings.google_client_id or not settings.google_client_secret:
        raise GmailSyncError("GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET must be set for Gmail OAuth.")
    resp = await client.post(
        GOOGLE_TOKEN_URL,
        data={
            "client_id": settings.google_client_id,
            "client_secret": settings.google_client_secret,
            "refresh_token": refresh_token,
            "grant_type": "refresh_token",
        },
    )
    if resp.status_code >= 400:
        err_msg = f"HTTP {resp.status_code}"
        try:
            j = resp.json()
            err_msg = j.get("error_description") or j.get("error") or err_msg
        except ValueError:
            pass
        raise GmailSyncError(f"Gmail OAuth token refresh failed: {err_msg}")
    token = str((resp.json() or {}).get("access_token") or "").strip()
    if not token:
        raise GmailSyncError("Google OAuth token endpoint did not return an access_token.")
    return token


async def _walk_gmail_oauth_parts(
    client: httpx.AsyncClient,
    headers: dict[str, str],
    msg_id: str,
    part: dict[str, Any],
    plain_parts: list[str],
    html_parts: list[str],
    attachments: list[FetchedAttachment],
) -> None:
    mime = str(part.get("mimeType") or "").lower()
    filename = str(part.get("filename") or "").strip()
    body = part.get("body") if isinstance(part.get("body"), dict) else {}
    norm_mime = _normalize_mime(mime, filename)

    if norm_mime in ALLOWED_ATTACHMENT_MIMES:
        size = int(body.get("size") or 0)
        if size <= MAX_ATTACHMENT_BYTES:
            raw_b64url = str(body.get("data") or "").strip()
            att_id = str(body.get("attachmentId") or "").strip()
            if not raw_b64url and att_id:
                att_resp = await client.get(
                    f"{GMAIL_API_BASE}/messages/{msg_id}/attachments/{att_id}",
                    headers=headers,
                )
                if att_resp.status_code == 200:
                    raw_b64url = str((att_resp.json() or {}).get("data") or "").strip()
            if raw_b64url:
                raw_bytes = _decode_b64url(raw_b64url)
                if len(raw_bytes) <= MAX_ATTACHMENT_BYTES:
                    attachments.append(
                        FetchedAttachment(
                            filename=filename or f"attachment.{norm_mime.split('/')[-1]}",
                            mime_type=norm_mime,
                            data_b64=base64.b64encode(raw_bytes).decode("ascii"),
                        )
                    )
    elif mime == "text/plain" and body.get("data"):
        plain_parts.append(_decode_b64url(str(body["data"])).decode("utf-8", errors="replace"))
    elif mime == "text/html" and body.get("data"):
        html_parts.append(_decode_b64url(str(body["data"])).decode("utf-8", errors="replace"))

    subparts = part.get("parts")
    if isinstance(subparts, list):
        for sub in subparts:
            if isinstance(sub, dict):
                await _walk_gmail_oauth_parts(
                    client, headers, msg_id, sub, plain_parts, html_parts, attachments
                )


async def _oauth_fetch_unseen(
    secret_value: str,
    gmail_label: str,
    search_query: str,
    existing_ids: set[str],
    settings: Settings,
    *,
    limit: int = MAX_MESSAGES_PER_SYNC,
) -> list[FetchedEmail]:
    refresh_token, fallback_access = _parse_oauth_secret(secret_value)
    if not refresh_token and not fallback_access:
        raise GmailSyncError("Gmail OAuth credentials are empty.")

    label = (gmail_label or "Budget").strip() or "Budget"
    label_token = f'label:"{label}"' if " " in label else f"label:{label}"
    query = f"{label_token} {search_query.strip()}".strip()

    async with httpx.AsyncClient(timeout=30.0) as client:
        access_token = (
            await _refresh_google_access_token(client, refresh_token, settings)
            if refresh_token
            else fallback_access
        )
        headers = {"Authorization": f"Bearer {access_token}"}

        list_resp = await client.get(
            f"{GMAIL_API_BASE}/messages",
            headers=headers,
            params={"q": query, "maxResults": limit},
        )
        if list_resp.status_code >= 400:
            raise GmailSyncError(f"Gmail API messages.list failed (HTTP {list_resp.status_code}).")

        msg_refs = (list_resp.json() or {}).get("messages") or []
        results: list[FetchedEmail] = []
        for ref in msg_refs:
            msg_id = str((ref or {}).get("id") or "").strip()
            if not msg_id or msg_id in existing_ids:
                continue
            msg_resp = await client.get(
                f"{GMAIL_API_BASE}/messages/{msg_id}",
                headers=headers,
                params={"format": "full"},
            )
            if msg_resp.status_code >= 400:
                continue
            msg_json = msg_resp.json() or {}
            payload = msg_json.get("payload") if isinstance(msg_json.get("payload"), dict) else {}
            hdrs = {
                str(h.get("name") or "").lower(): str(h.get("value") or "")
                for h in (payload.get("headers") or [])
                if isinstance(h, dict)
            }
            subject = hdrs.get("subject", "").strip()
            sender = hdrs.get("from", "").strip()
            received_at = _parse_email_datetime(hdrs.get("date"))

            plain_parts: list[str] = []
            html_parts: list[str] = []
            attachments: list[FetchedAttachment] = []
            await _walk_gmail_oauth_parts(
                client, headers, msg_id, payload, plain_parts, html_parts, attachments
            )
            body_text = "\n\n".join(p.strip() for p in plain_parts if p.strip())
            if not body_text and html_parts:
                body_text = _strip_html("\n\n".join(html_parts))

            results.append(
                FetchedEmail(
                    external_message_id=msg_id,
                    subject=subject,
                    sender=sender,
                    received_at=received_at,
                    body_text=body_text[:30000],
                    attachments=attachments,
                )
            )
        return results


async def sync_gmail_connections(
    conn: Any,
    settings: Settings,
    *,
    slot: int | None = None,
) -> dict[str, Any]:
    """Sync enabled Gmail connections (slot 1/2) and enqueue new emails/attachments into ``ops.intake_documents``."""
    async with conn.cursor() as cur:
        if slot is not None:
            await cur.execute(
                """
                SELECT * FROM ops.gmail_connections
                WHERE is_enabled = TRUE AND account_slot = %s
                ORDER BY account_slot ASC
                """,
                (slot,),
            )
        else:
            await cur.execute(
                """
                SELECT * FROM ops.gmail_connections
                WHERE is_enabled = TRUE
                ORDER BY account_slot ASC
                """
            )
        connections = await cur.fetchall()

    total_messages = 0
    created_doc_ids: list[int] = []
    slot_summaries: list[dict[str, Any]] = []

    for c in connections:
        conn_id = int(c["id"])
        acc_slot = int(c["account_slot"])
        email_addr = str(c["email_address"]).strip()
        auth_mode = str(c["auth_mode"] or "imap_app_password").strip()
        gmail_label = str(c.get("gmail_label") or "Budget").strip() or "Budget"
        search_query = str(c.get("search_query") or "").strip()

        try:
            secret_val = decrypt_secret(
                str(c.get("credentials_encrypted") or ""),
                settings.effective_secret_key,
                is_secret=True,
            ).strip()
            if not secret_val:
                raise GmailSyncError("No credentials stored for this Gmail slot.")

            async with conn.cursor() as cur:
                await cur.execute(
                    "SELECT external_message_id FROM ops.gmail_ingested_messages WHERE connection_id = %s",
                    (conn_id,),
                )
                existing_ids = {str(r["external_message_id"]) for r in await cur.fetchall()}

            if auth_mode == "imap_app_password":
                fetched = await asyncio.to_thread(
                    _imap_fetch_unseen,
                    email_addr,
                    secret_val,
                    gmail_label,
                    existing_ids,
                )
            elif auth_mode == "gmail_oauth":
                fetched = await _oauth_fetch_unseen(
                    secret_val,
                    gmail_label,
                    search_query,
                    existing_ids,
                    settings,
                )
            else:
                raise GmailSyncError(f"Unsupported Gmail auth_mode: {auth_mode!r}")

            slot_docs: list[int] = []
            async with conn.cursor() as cur:
                for msg in fetched:
                    context_text = (
                        f"Email Account: {email_addr}\n"
                        f"From: {msg.sender}\n"
                        f"Subject: {msg.subject}\n"
                        f"Date: {msg.received_at.isoformat() if msg.received_at else ''}\n\n"
                        f"{msg.body_text}"
                    ).strip()[:35000]

                    primary_doc_id: int | None = None
                    if msg.attachments:
                        for att in msg.attachments:
                            await cur.execute(
                                """
                                INSERT INTO ops.intake_documents (
                                    source, hint_type, filename, mime_type,
                                    file_bytes_b64, raw_text, status
                                )
                                VALUES ('gmail', 'auto', %s, %s, %s, %s, 'queued')
                                RETURNING id
                                """,
                                (att.filename[:200], att.mime_type, att.data_b64, context_text),
                            )
                            doc_id = int((await cur.fetchone())["id"])
                            if primary_doc_id is None:
                                primary_doc_id = doc_id
                            slot_docs.append(doc_id)
                            created_doc_ids.append(doc_id)
                    else:
                        safe_name = (msg.subject or "gmail-message").strip()[:120] + ".txt"
                        await cur.execute(
                            """
                            INSERT INTO ops.intake_documents (
                                source, hint_type, filename, mime_type,
                                file_bytes_b64, raw_text, status
                            )
                            VALUES ('gmail', 'auto', %s, 'text/plain', '', %s, 'queued')
                            RETURNING id
                            """,
                            (safe_name, context_text),
                        )
                        doc_id = int((await cur.fetchone())["id"])
                        primary_doc_id = doc_id
                        slot_docs.append(doc_id)
                        created_doc_ids.append(doc_id)

                    await cur.execute(
                        """
                        INSERT INTO ops.gmail_ingested_messages (
                            connection_id, external_message_id, subject, sender,
                            received_at, intake_document_id, status
                        )
                        VALUES (%s, %s, %s, %s, %s, %s, 'ingested')
                        ON CONFLICT (connection_id, external_message_id) DO NOTHING
                        """,
                        (
                            conn_id,
                            msg.external_message_id,
                            msg.subject[:300],
                            msg.sender[:200],
                            msg.received_at,
                            primary_doc_id,
                        ),
                    )

                await cur.execute(
                    """
                    UPDATE ops.gmail_connections
                    SET last_synced_at = NOW(), last_error = '', updated_at = NOW()
                    WHERE id = %s
                    """,
                    (conn_id,),
                )
            await conn.commit()

            total_messages += len(fetched)
            slot_summaries.append(
                {
                    "slot": acc_slot,
                    "email_address": email_addr,
                    "auth_mode": auth_mode,
                    "ok": True,
                    "messages_ingested": len(fetched),
                    "documents_created": len(slot_docs),
                    "document_ids": slot_docs,
                }
            )
        except Exception as exc:  # noqa: BLE001
            err_msg = str(exc)[:500]
            log.warning("Gmail sync failed for slot %s (%s): %s", acc_slot, email_addr, err_msg)
            try:
                await conn.rollback()
            except Exception as rb_exc:  # noqa: BLE001
                log.debug("Rollback cleanup failed for Gmail slot %s: %s", acc_slot, rb_exc)
            async with conn.cursor() as cur:
                await cur.execute(
                    """
                    UPDATE ops.gmail_connections
                    SET last_error = %s, updated_at = NOW()
                    WHERE id = %s
                    """,
                    (err_msg, conn_id),
                )
            await conn.commit()
            slot_summaries.append(
                {
                    "slot": acc_slot,
                    "email_address": email_addr,
                    "auth_mode": auth_mode,
                    "ok": False,
                    "error": err_msg,
                    "messages_ingested": 0,
                    "documents_created": 0,
                    "document_ids": [],
                }
            )

    return {
        "ok": all(s["ok"] for s in slot_summaries),
        "connections_checked": len(connections),
        "messages_ingested": total_messages,
        "documents_created": len(created_doc_ids),
        "created_document_ids": created_doc_ids,
        "slots": slot_summaries,
    }


async def test_gmail_connection(
    email_address: str,
    auth_mode: str,
    secret_value: str,
    gmail_label: str,
    settings: Settings,
) -> dict[str, Any]:
    """Verify Gmail IMAP credentials + label OR Gmail OAuth token refresh without raising."""
    clean_email = (email_address or "").strip()
    clean_mode = (auth_mode or "imap_app_password").strip()
    clean_secret = (secret_value or "").strip()
    label = (gmail_label or "Budget").strip() or "Budget"

    if not clean_email:
        return {"ok": False, "auth_mode": clean_mode, "detail": "Email address is required.", "message_count": None}
    if not clean_secret:
        return {"ok": False, "auth_mode": clean_mode, "detail": "Credential secret is empty.", "message_count": None}

    try:
        if clean_mode == "imap_app_password":
            return await asyncio.to_thread(_imap_test_login, clean_email, clean_secret, label)

        if clean_mode == "gmail_oauth":
            refresh_token, fallback_access = _parse_oauth_secret(clean_secret)
            async with httpx.AsyncClient(timeout=20.0) as client:
                access_token = (
                    await _refresh_google_access_token(client, refresh_token, settings)
                    if refresh_token
                    else fallback_access
                )
                if not access_token:
                    return {
                        "ok": False,
                        "auth_mode": clean_mode,
                        "detail": "Missing refresh_token or access_token.",
                        "message_count": None,
                    }
                headers = {"Authorization": f"Bearer {access_token}"}
                label_token = f'label:"{label}"' if " " in label else f"label:{label}"
                resp = await client.get(
                    f"{GMAIL_API_BASE}/messages",
                    headers=headers,
                    params={"q": label_token, "maxResults": 1},
                )
                if resp.status_code >= 400:
                    return {
                        "ok": False,
                        "auth_mode": clean_mode,
                        "detail": f"OAuth token works, but Gmail API returned HTTP {resp.status_code}.",
                        "message_count": None,
                    }
                est = (resp.json() or {}).get("resultSizeEstimate")
                return {
                    "ok": True,
                    "auth_mode": clean_mode,
                    "detail": f"OAuth token verified for {clean_email} (label '{label}').",
                    "message_count": int(est) if est is not None else 0,
                }

        return {
            "ok": False,
            "auth_mode": clean_mode,
            "detail": f"Unsupported auth_mode '{clean_mode}'.",
            "message_count": None,
        }
    except Exception as exc:  # noqa: BLE001
        return {
            "ok": False,
            "auth_mode": clean_mode,
            "detail": str(exc)[:400],
            "message_count": None,
        }
