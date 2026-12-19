"""Database-backed PWA sessions, cookie helpers, CSRF validation, device codes, and audit logging."""

from __future__ import annotations

from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from typing import Any
from urllib.parse import urlsplit

from fastapi import Request, Response
from psycopg.types.json import Jsonb

from budget.auth.crypto import generate_token, hmac_hash
from budget.config import Settings

SESSION_TOKEN_PREFIX = "bg_ses_"  # noqa: S105
DEVICE_CODE_PREFIX = "bg_dev_"
DEVICE_CODE_TTL_SECONDS = 120


@dataclass(frozen=True)
class UserContext:
    """Authenticated human user resolved from a server-backed session."""

    id: int
    email: str
    display_name: str
    avatar_url: str
    role: str


def client_ip(request: Request) -> str:
    """Extract the client IP address from reverse-proxy headers or connection info."""
    cf_ip = request.headers.get("cf-connecting-ip", "").strip()
    if cf_ip:
        return cf_ip[:64]
    xff = request.headers.get("x-forwarded-for", "").strip()
    if xff:
        return xff.split(",")[0].strip()[:64]
    if request.client and request.client.host:
        return request.client.host[:64]
    return ""


async def create_session(
    conn: Any,
    settings: Settings,
    user_id: int,
    user_agent: str = "",
) -> tuple[str, datetime]:
    """Create a new server-backed session row and return (raw_token, expires_at)."""
    raw_token = generate_token(SESSION_TOKEN_PREFIX, 32)
    token_hash = hmac_hash(settings.app_session_key, raw_token)
    expires_at = datetime.now(UTC) + timedelta(days=settings.auth_session_days)
    ua = (user_agent or "")[:512]
    await conn.execute(
        """
        INSERT INTO auth.sessions (user_id, token_hash, user_agent, expires_at)
        VALUES (%s, %s, %s, %s)
        """,
        (user_id, token_hash, ua, expires_at),
    )
    return raw_token, expires_at


async def resolve_session(
    conn: Any,
    settings: Settings,
    raw_token: str,
) -> UserContext | None:
    """Validate a raw session token, slide expiry, update last_seen_at, and return UserContext."""
    if not raw_token or len(raw_token) > 256:
        return None
    token_hash = hmac_hash(settings.app_session_key, raw_token)
    cur = await conn.execute(
        """
        SELECT s.id AS session_id, u.id, u.email, u.display_name, u.avatar_url, u.role
        FROM auth.sessions s
        JOIN auth.users u ON u.id = s.user_id
        WHERE s.token_hash = %s
          AND s.revoked_at IS NULL
          AND s.expires_at > NOW()
          AND u.is_active = TRUE
        """,
        (token_hash,),
    )
    row = await cur.fetchone()
    if row is None:
        return None

    new_expires_at = datetime.now(UTC) + timedelta(days=settings.auth_session_days)
    await conn.execute(
        """
        UPDATE auth.sessions
        SET last_seen_at = NOW(), expires_at = %s
        WHERE id = %s
        """,
        (new_expires_at, row["session_id"]),
    )
    return UserContext(
        id=int(row["id"]),
        email=str(row["email"]),
        display_name=str(row["display_name"]),
        avatar_url=str(row["avatar_url"]),
        role=str(row["role"]),
    )


async def revoke_session(conn: Any, settings: Settings, raw_token: str) -> bool:
    """Revoke a single session by raw token. Returns True if a live session was revoked."""
    if not raw_token:
        return False
    token_hash = hmac_hash(settings.app_session_key, raw_token)
    cur = await conn.execute(
        """
        UPDATE auth.sessions
        SET revoked_at = NOW()
        WHERE token_hash = %s AND revoked_at IS NULL
        """,
        (token_hash,),
    )
    return bool(cur.rowcount)


async def revoke_all_user_sessions(conn: Any, user_id: int) -> int:
    """Revoke all active sessions for user_id. Returns number of revoked sessions."""
    cur = await conn.execute(
        """
        UPDATE auth.sessions
        SET revoked_at = NOW()
        WHERE user_id = %s AND revoked_at IS NULL
        """,
        (user_id,),
    )
    return int(cur.rowcount or 0)


def set_session_cookie(response: Response, settings: Settings, raw_token: str) -> None:
    """Attach the session cookie with strict security attributes per auth-spec.md Section 3."""
    response.set_cookie(
        key=settings.session_cookie_name,
        value=raw_token,
        max_age=settings.auth_session_days * 86400,
        httponly=True,
        secure=settings.is_https,
        samesite="lax",
        path="/",
    )


def clear_session_cookie(response: Response, settings: Settings) -> None:
    """Expire and remove the session cookie."""
    response.delete_cookie(
        key=settings.session_cookie_name,
        httponly=True,
        secure=settings.is_https,
        samesite="lax",
        path="/",
    )


def is_safe_next_path(path: str) -> bool:
    """Return True only when path is a safe same-origin relative path (no open redirect)."""
    if not path or not isinstance(path, str):
        return False
    if not path.startswith("/") or path.startswith("//"):
        return False
    if "\\" in path:
        return False
    if any(ord(ch) < 32 or ord(ch) == 127 for ch in path):
        return False
    try:
        parts = urlsplit(path)
    except ValueError:
        return False
    return not parts.scheme and not parts.netloc


def validate_csrf_origin(request: Request, settings: Settings) -> bool:
    """Verify Origin (or Referer fallback) matches APP_PUBLIC_ORIGIN per auth-spec.md Section 3."""
    expected = settings.app_public_origin.strip().rstrip("/").lower()
    if not expected:
        return False

    origin = request.headers.get("origin", "").strip()
    if origin:
        return origin.rstrip("/").lower() == expected

    referer = request.headers.get("referer", "").strip()
    if referer:
        try:
            parts = urlsplit(referer)
        except ValueError:
            return False
        if not parts.scheme or not parts.netloc:
            return False
        ref_origin = f"{parts.scheme}://{parts.netloc}".lower()
        return ref_origin == expected

    return False


async def create_device_code(
    conn: Any,
    settings: Settings,
    user_id: int,
) -> tuple[str, int]:
    """Create a 2-minute single-use device sign-in code for standalone iOS PWAs."""
    code = generate_token(DEVICE_CODE_PREFIX, 16)
    code_hash = hmac_hash(settings.app_session_key, code)
    expires_at = datetime.now(UTC) + timedelta(seconds=DEVICE_CODE_TTL_SECONDS)
    await conn.execute(
        """
        INSERT INTO auth.device_login_codes (code_hash, user_id, expires_at)
        VALUES (%s, %s, %s)
        """,
        (code_hash, user_id, expires_at),
    )
    return code, DEVICE_CODE_TTL_SECONDS


async def redeem_device_code(
    conn: Any,
    settings: Settings,
    code: str,
) -> UserContext | None:
    """Consume a valid, unexpired single-use device login code and return the active UserContext."""
    cleaned = (code or "").strip()
    if not cleaned or len(cleaned) > 128:
        return None
    code_hash = hmac_hash(settings.app_session_key, cleaned)
    cur = await conn.execute(
        """
        UPDATE auth.device_login_codes
        SET consumed_at = NOW()
        WHERE code_hash = %s
          AND consumed_at IS NULL
          AND expires_at > NOW()
        RETURNING user_id
        """,
        (code_hash,),
    )
    row = await cur.fetchone()
    if row is None:
        return None

    user_cur = await conn.execute(
        """
        SELECT id, email, display_name, avatar_url, role
        FROM auth.users
        WHERE id = %s AND is_active = TRUE
        """,
        (row["user_id"],),
    )
    user_row = await user_cur.fetchone()
    if user_row is None:
        return None
    return UserContext(
        id=int(user_row["id"]),
        email=str(user_row["email"]),
        display_name=str(user_row["display_name"]),
        avatar_url=str(user_row["avatar_url"]),
        role=str(user_row["role"]),
    )


async def record_audit(
    conn: Any,
    event_type: str,
    user_id: int | None = None,
    actor_email: str = "",
    client_id: str = "",
    ip_address: str = "",
    detail: dict[str, Any] | None = None,
) -> None:
    """Write a structured security audit event to auth.audit_log."""
    await conn.execute(
        """
        INSERT INTO auth.audit_log (event_type, user_id, actor_email, client_id, ip_address, detail)
        VALUES (%s, %s, %s, %s, %s, %s)
        """,
        (
            event_type,
            user_id,
            (actor_email or "")[:254],
            (client_id or "")[:300],
            (ip_address or "")[:64],
            Jsonb(detail or {}),
        ),
    )
