"""OAuth 2.1 store: clients, codes, access/refresh tokens, PATs, registration window, rate limiter."""

from __future__ import annotations

import time
import uuid
from collections import defaultdict, deque
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from typing import Any

from budget.auth import oauth_config as cfg
from budget.auth.crypto import constant_time_eq, generate_token, hmac_hash, pkce_s256
from budget.config import Settings

CLIENT_ID_PREFIX = "bg_cid_"
VALID_CLIENT_STATUSES = frozenset({"active", "pending", "disabled"})


@dataclass(frozen=True)
class BearerCaller:
    """Authenticated MCP caller resolved from an OAuth access token or Personal Access Token."""

    user_id: int
    email: str
    role: str
    client_id: str
    scopes: frozenset[str]
    auth_kind: str  # "oauth" | "pat"


class SlidingWindowRateLimiter:
    """In-memory sliding-window rate limiter for /authorize, /token, and /register."""

    def __init__(self) -> None:
        self._buckets: dict[str, deque[float]] = defaultdict(deque)

    def _prune(self, bucket: deque[float], cutoff: float) -> None:
        while bucket and bucket[0] <= cutoff:
            bucket.popleft()

    def allow(self, key: str, *, limit: int, window_seconds: int = 900) -> bool:
        """Record an event if under limit and return True; return False when rate-limited."""
        now = time.monotonic()
        cutoff = now - window_seconds
        bucket = self._buckets[key]
        self._prune(bucket, cutoff)
        if len(bucket) >= limit:
            return False
        bucket.append(now)
        return True

    def is_limited(self, key: str, *, limit: int, window_seconds: int = 900) -> bool:
        """Check whether key has reached or exceeded limit within window_seconds without recording."""
        now = time.monotonic()
        bucket = self._buckets.get(key)
        if not bucket:
            return False
        self._prune(bucket, now - window_seconds)
        return len(bucket) >= limit

    def record(self, key: str, *, window_seconds: int = 900) -> int:
        """Record an event for key and return the count in the current window."""
        now = time.monotonic()
        bucket = self._buckets[key]
        self._prune(bucket, now - window_seconds)
        bucket.append(now)
        return len(bucket)

    def reset(self) -> None:
        """Clear all rate-limit buckets."""
        self._buckets.clear()


oauth_rate_limiter = SlidingWindowRateLimiter()


def grant_id_for_code_hash(code_hash: str) -> uuid.UUID:
    """Deterministically map an authorization code hash to its OAuth grant UUID."""
    return uuid.uuid5(uuid.NAMESPACE_URL, f"budget-oauth-grant:{code_hash}")


def _validate_client_name(client_name: str) -> str:
    cleaned = (client_name or "").strip()
    if not cleaned or len(cleaned) > cfg.MAX_CLIENT_NAME_LENGTH:
        raise ValueError(f"client_name must be 1 to {cfg.MAX_CLIENT_NAME_LENGTH} characters.")
    return cleaned


def _validate_redirect_uris(redirect_uris: list[str]) -> list[str]:
    if len(redirect_uris) > cfg.MAX_REDIRECT_URIS:
        raise ValueError(f"At most {cfg.MAX_REDIRECT_URIS} redirect URIs are allowed.")
    deduped: list[str] = []
    for raw in redirect_uris:
        uri = (raw or "").strip()
        problem = cfg.redirect_uri_problem(uri)
        if problem is not None:
            raise ValueError(problem)
        if uri not in deduped:
            deduped.append(uri)
    return deduped


def _serialize_client(row: dict[str, Any]) -> dict[str, Any]:
    return {
        "id": int(row["id"]),
        "client_id": str(row["client_id"]),
        "client_name": str(row["client_name"]),
        "client_kind": str(row["client_kind"]),
        "is_confidential": row.get("secret_hash") is not None,
        "redirect_uris": list(row.get("redirect_uris") or []),
        "status": str(row["status"]),
        "created_by": int(row["created_by"]) if row.get("created_by") is not None else None,
        "created_at": row["created_at"].isoformat() if row.get("created_at") else None,
        "last_used_at": row["last_used_at"].isoformat() if row.get("last_used_at") else None,
        "active_tokens": int(row["active_tokens"]) if "active_tokens" in row else None,
    }


def _serialize_pat(row: dict[str, Any]) -> dict[str, Any]:
    return {
        "id": int(row["id"]),
        "user_id": int(row["user_id"]),
        "name": str(row["name"]),
        "token_prefix": str(row["token_prefix"]),
        "scopes": list(row.get("scopes") or []),
        "created_at": row["created_at"].isoformat() if row.get("created_at") else None,
        "expires_at": row["expires_at"].isoformat() if row.get("expires_at") else None,
        "last_used_at": row["last_used_at"].isoformat() if row.get("last_used_at") else None,
        "revoked_at": row["revoked_at"].isoformat() if row.get("revoked_at") else None,
    }


async def ensure_cimd_client(conn: Any, pinned: cfg.CimdClient) -> dict[str, Any]:
    """Ensure a pinned CIMD public client (Claude or Google Gemini) exists and matches pinned metadata."""
    cur = await conn.execute(
        """
        INSERT INTO auth.oauth_clients
            (client_id, client_name, client_kind, secret_hash, redirect_uris, status)
        VALUES (%s, %s, %s, NULL, %s, 'active')
        ON CONFLICT (client_id) DO UPDATE
           SET client_kind = EXCLUDED.client_kind,
               secret_hash = NULL,
               redirect_uris = EXCLUDED.redirect_uris
         WHERE auth.oauth_clients.deleted_at IS NULL
        RETURNING id, client_id, client_name, client_kind, secret_hash, redirect_uris,
                  status, created_by, created_at, last_used_at, deleted_at
        """,
        (pinned.client_id, pinned.client_name, pinned.client_kind, list(pinned.redirect_uris)),
    )
    row = await cur.fetchone()
    if row is not None:
        return dict(row)

    # Row existed and was soft-deleted; fetch current state
    cur = await conn.execute(
        """
        SELECT id, client_id, client_name, client_kind, secret_hash, redirect_uris,
               status, created_by, created_at, last_used_at, deleted_at
        FROM auth.oauth_clients
        WHERE client_id = %s
        """,
        (pinned.client_id,),
    )
    existing = await cur.fetchone()
    return dict(existing)


async def ensure_claude_cimd_client(conn: Any) -> dict[str, Any]:
    """Ensure the pinned Claude CIMD public client exists and matches pinned metadata."""
    return await ensure_cimd_client(conn, cfg.CLAUDE_CIMD)


async def add_oauth_client(
    conn: Any,
    settings: Settings,
    *,
    client_name: str,
    redirect_uris: list[str] | None = None,
    created_by: int | None = None,
    status: str = "active",
    confidential: bool = True,
    client_id: str | None = None,
) -> tuple[dict[str, Any], str | None]:
    """Create a new OAuth 2.1 client and return (serialized_client, raw_secret_or_none)."""
    if status not in VALID_CLIENT_STATUSES:
        raise ValueError(f"Invalid status: {status}")

    cleaned_name = _validate_client_name(client_name)
    cleaned_uris = _validate_redirect_uris(list(redirect_uris or []))
    cid = (client_id or generate_token(CLIENT_ID_PREFIX, 16)).strip()
    if not cid or len(cid) > 300:
        raise ValueError("Invalid client_id.")

    raw_secret: str | None = None
    secret_hash: str | None = None
    if confidential:
        raw_secret = generate_token(cfg.CLIENT_SECRET_PREFIX, 32)
        secret_hash = hmac_hash(settings.app_session_key, raw_secret)

    if cfg.resolve_cimd_client(cid) is not None or cleaned_uris:
        kind = cfg.client_kind_for(cid, cleaned_uris)
    else:
        kind = "mcp_other" if confidential else "public"

    cur = await conn.execute(
        """
        INSERT INTO auth.oauth_clients
            (client_id, client_name, client_kind, secret_hash, redirect_uris, status, created_by)
        VALUES (%s, %s, %s, %s, %s, %s, %s)
        RETURNING id, client_id, client_name, client_kind, secret_hash, redirect_uris,
                  status, created_by, created_at, last_used_at, deleted_at
        """,
        (cid, cleaned_name, kind, secret_hash, cleaned_uris, status, created_by),
    )
    row = await cur.fetchone()
    return _serialize_client(row), raw_secret


async def get_oauth_client(
    conn: Any,
    client_id: str,
    *,
    include_deleted: bool = False,
) -> dict[str, Any] | None:
    """Look up an OAuth client by client_id. Auto-registers pinned Claude & Google Gemini CIMD on first lookup."""
    if not client_id or len(client_id) > 300:
        return None
    pinned = cfg.resolve_cimd_client(client_id)
    if pinned is not None:
        row = await ensure_cimd_client(conn, pinned)
        if not include_deleted and row.get("deleted_at") is not None:
            return None
        return row
    if client_id.startswith(("https://", "http://")):
        # Unpinned URL client_id: never fetch remote CIMD documents
        return None

    sql = """
        SELECT id, client_id, client_name, client_kind, secret_hash, redirect_uris,
               status, created_by, created_at, last_used_at, deleted_at
        FROM auth.oauth_clients
        WHERE client_id = %s
    """
    if not include_deleted:
        sql += " AND deleted_at IS NULL"
    cur = await conn.execute(sql, (client_id,))
    row = await cur.fetchone()
    return dict(row) if row is not None else None


async def list_oauth_clients(conn: Any) -> list[dict[str, Any]]:
    """Return all non-deleted OAuth clients with active token counts (never exposing secret_hash)."""
    cur = await conn.execute(
        """
        SELECT c.id, c.client_id, c.client_name, c.client_kind, c.secret_hash,
               c.redirect_uris, c.status, c.created_by, c.created_at, c.last_used_at,
               COUNT(t.id) FILTER (
                   WHERE t.revoked_at IS NULL AND t.expires_at > NOW()
               ) AS active_tokens
        FROM auth.oauth_clients c
        LEFT JOIN auth.oauth_tokens t ON t.client_id = c.client_id
        WHERE c.deleted_at IS NULL
        GROUP BY c.id
        ORDER BY c.created_at DESC
        """
    )
    rows = await cur.fetchall()
    return [_serialize_client(row) for row in rows]


def is_redirect_allowed(client_row: dict[str, Any], redirect_uri: str) -> str | None:
    """Return 'exact' if registered, 'new' if a confidential client can bind a known AI URI, else None."""
    registered = list(client_row.get("redirect_uris") or [])
    if redirect_uri in registered:
        return "exact"
    is_confidential = client_row.get("secret_hash") is not None
    if (
        is_confidential
        and cfg.is_known_ai_redirect(redirect_uri)
        and cfg.redirect_uri_problem(redirect_uri) is None
    ):
        return "new"
    return None


async def record_client_redirect_uri(conn: Any, client_id: str, redirect_uri: str) -> None:
    """Bind a newly approved known AI redirect URI onto a confidential client."""
    cur = await conn.execute(
        """
        SELECT id, redirect_uris, client_kind
        FROM auth.oauth_clients
        WHERE client_id = %s AND deleted_at IS NULL
        FOR UPDATE
        """,
        (client_id,),
    )
    row = await cur.fetchone()
    if row is None:
        return
    uris = list(row["redirect_uris"] or [])
    if redirect_uri in uris:
        return
    updated_uris = ([u for u in uris if u != redirect_uri] + [redirect_uri])[-cfg.MAX_REDIRECT_URIS :]
    new_kind = cfg.client_kind_for(client_id, updated_uris)
    await conn.execute(
        """
        UPDATE auth.oauth_clients
        SET redirect_uris = %s, client_kind = %s
        WHERE id = %s
        """,
        (updated_uris, new_kind, row["id"]),
    )


def verify_client_secret(settings: Settings, client_row: dict[str, Any], raw_secret: str) -> bool:
    """Verify a presented client_secret against the stored HMAC-SHA256 hash in constant time."""
    stored_hash = client_row.get("secret_hash")
    if not stored_hash or not raw_secret:
        return False
    return constant_time_eq(hmac_hash(settings.app_session_key, raw_secret), str(stored_hash))


async def reset_client_secret(conn: Any, settings: Settings, client_id: str) -> str | None:
    """Rotate the secret of a non-deleted confidential OAuth client. Returns new raw secret or None."""
    raw_secret = generate_token(cfg.CLIENT_SECRET_PREFIX, 32)
    new_hash = hmac_hash(settings.app_session_key, raw_secret)
    cur = await conn.execute(
        """
        UPDATE auth.oauth_clients
        SET secret_hash = %s
        WHERE client_id = %s
          AND deleted_at IS NULL
          AND secret_hash IS NOT NULL
        RETURNING id
        """,
        (new_hash, client_id),
    )
    row = await cur.fetchone()
    return raw_secret if row is not None else None


async def revoke_client_tokens(conn: Any, client_id: str) -> int:
    """Revoke all active OAuth access/refresh tokens and mark unused codes used for client_id."""
    cur = await conn.execute(
        """
        UPDATE auth.oauth_tokens
        SET revoked_at = NOW()
        WHERE client_id = %s AND revoked_at IS NULL
        """,
        (client_id,),
    )
    revoked = int(cur.rowcount or 0)
    await conn.execute(
        """
        UPDATE auth.oauth_codes
        SET used_at = NOW()
        WHERE client_id = %s AND used_at IS NULL
        """,
        (client_id,),
    )
    return revoked


async def set_client_status(conn: Any, client_id: str, status: str) -> dict[str, Any] | None:
    """Update an OAuth client's status ('active', 'pending', 'disabled'). Disabling revokes tokens."""
    if status not in VALID_CLIENT_STATUSES:
        raise ValueError(f"Invalid client status: {status}")
    cur = await conn.execute(
        """
        UPDATE auth.oauth_clients
        SET status = %s
        WHERE client_id = %s AND deleted_at IS NULL
        RETURNING id, client_id, client_name, client_kind, secret_hash, redirect_uris,
                  status, created_by, created_at, last_used_at
        """,
        (status, client_id),
    )
    row = await cur.fetchone()
    if row is None:
        return None
    if status == "disabled":
        await revoke_client_tokens(conn, client_id)
    return _serialize_client(row)


async def delete_client(conn: Any, client_id: str) -> bool:
    """Soft-delete an OAuth client and revoke all its tokens and authorization codes."""
    cur = await conn.execute(
        """
        UPDATE auth.oauth_clients
        SET deleted_at = NOW(), status = 'disabled'
        WHERE client_id = %s AND deleted_at IS NULL
        RETURNING id
        """,
        (client_id,),
    )
    row = await cur.fetchone()
    if row is None:
        return False
    await revoke_client_tokens(conn, client_id)
    return True


async def get_registration_window(conn: Any) -> dict[str, Any]:
    """Return the current dynamic client registration window state."""
    cur = await conn.execute(
        """
        SELECT opened_by, opened_at, expires_at, max_clients, registered_count,
               (expires_at IS NOT NULL AND expires_at > NOW() AND registered_count < max_clients) AS is_open
        FROM auth.registration_window
        WHERE id = 1
        """
    )
    row = await cur.fetchone()
    if row is None:
        return {
            "is_open": False,
            "opened_by": None,
            "opened_at": None,
            "expires_at": None,
            "max_clients": 1,
            "registered_count": 0,
        }
    return {
        "is_open": bool(row["is_open"]),
        "opened_by": int(row["opened_by"]) if row["opened_by"] is not None else None,
        "opened_at": row["opened_at"].isoformat() if row["opened_at"] else None,
        "expires_at": row["expires_at"].isoformat() if row["expires_at"] else None,
        "max_clients": int(row["max_clients"]),
        "registered_count": int(row["registered_count"]),
    }


async def open_registration_window(
    conn: Any,
    opened_by: int,
    *,
    minutes: int = cfg.REGISTER_DEFAULT_MINUTES,
    max_clients: int = 1,
) -> dict[str, Any]:
    """Open the admin-gated dynamic client registration window (at most 15 minutes)."""
    if minutes < 1 or minutes > cfg.REGISTER_MAX_MINUTES:
        raise ValueError(f"minutes must be between 1 and {cfg.REGISTER_MAX_MINUTES}.")
    if max_clients < 1 or max_clients > 5:
        raise ValueError("max_clients must be between 1 and 5.")
    expires_at = datetime.now(UTC) + timedelta(minutes=minutes)
    await conn.execute(
        """
        INSERT INTO auth.registration_window
            (id, opened_by, opened_at, expires_at, max_clients, registered_count)
        VALUES (1, %s, NOW(), %s, %s, 0)
        ON CONFLICT (id) DO UPDATE
           SET opened_by = EXCLUDED.opened_by,
               opened_at = NOW(),
               expires_at = EXCLUDED.expires_at,
               max_clients = EXCLUDED.max_clients,
               registered_count = 0
        """,
        (opened_by, expires_at, max_clients),
    )
    return await get_registration_window(conn)


async def close_registration_window(conn: Any) -> dict[str, Any]:
    """Immediately close the dynamic client registration window."""
    await conn.execute(
        """
        UPDATE auth.registration_window
        SET expires_at = NULL
        WHERE id = 1
        """
    )
    return await get_registration_window(conn)


async def consume_registration_slot(conn: Any) -> bool:
    """Atomically claim one dynamic client registration slot if the window is currently open."""
    cur = await conn.execute(
        """
        UPDATE auth.registration_window
        SET registered_count = registered_count + 1
        WHERE id = 1
          AND expires_at IS NOT NULL
          AND expires_at > NOW()
          AND registered_count < max_clients
        RETURNING registered_count
        """
    )
    return (await cur.fetchone()) is not None


async def create_authorization_code(
    conn: Any,
    settings: Settings,
    *,
    client_id: str,
    user_id: int,
    redirect_uri: str,
    scopes: list[str],
    resource: str,
    code_challenge: str,
    code_challenge_method: str = "S256",
) -> str:
    """Issue a 5-minute single-use OAuth 2.1 authorization code (storing only its HMAC hash)."""
    raw_code = generate_token(cfg.CODE_PREFIX, 32)
    code_hash = hmac_hash(settings.app_session_key, raw_code)
    expires_at = datetime.now(UTC) + cfg.CODE_LIFETIME
    await conn.execute(
        """
        INSERT INTO auth.oauth_codes
            (code_hash, client_id, user_id, redirect_uri, scopes, resource,
             code_challenge, code_challenge_method, expires_at)
        VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s)
        """,
        (
            code_hash,
            client_id,
            user_id,
            redirect_uri,
            list(scopes),
            cfg.normalize_resource(resource),
            code_challenge,
            code_challenge_method,
            expires_at,
        ),
    )
    return raw_code


async def issue_token_pair(
    conn: Any,
    settings: Settings,
    *,
    grant_id: uuid.UUID,
    client_id: str,
    user_id: int,
    scopes: list[str],
    resource: str,
    issue_refresh: bool = True,
) -> dict[str, Any]:
    """Mint an access token and optionally a refresh token under grant_id."""
    now = datetime.now(UTC)
    access_token = generate_token(cfg.ACCESS_PREFIX, 32)
    access_hash = hmac_hash(settings.app_session_key, access_token)
    norm_resource = cfg.normalize_resource(resource)

    await conn.execute(
        """
        INSERT INTO auth.oauth_tokens
            (grant_id, client_id, user_id, token_type, token_hash, scopes, resource, expires_at)
        VALUES (%s, %s, %s, 'access', %s, %s, %s, %s)
        """,
        (
            grant_id,
            client_id,
            user_id,
            access_hash,
            list(scopes),
            norm_resource,
            now + cfg.ACCESS_TOKEN_LIFETIME,
        ),
    )

    payload: dict[str, Any] = {
        "access_token": access_token,
        "token_type": "Bearer",
        "expires_in": int(cfg.ACCESS_TOKEN_LIFETIME.total_seconds()),
        "scope": " ".join(scopes),
    }

    if issue_refresh:
        refresh_token = generate_token(cfg.REFRESH_PREFIX, 32)
        refresh_hash = hmac_hash(settings.app_session_key, refresh_token)
        await conn.execute(
            """
            INSERT INTO auth.oauth_tokens
                (grant_id, client_id, user_id, token_type, token_hash, scopes, resource, expires_at)
            VALUES (%s, %s, %s, 'refresh', %s, %s, %s, %s)
            """,
            (
                grant_id,
                client_id,
                user_id,
                refresh_hash,
                list(scopes),
                norm_resource,
                now + cfg.REFRESH_TOKEN_LIFETIME,
            ),
        )
        payload["refresh_token"] = refresh_token

    return payload


async def exchange_authorization_code(
    conn: Any,
    settings: Settings,
    *,
    raw_code: str,
    client_id: str,
    redirect_uri: str,
    code_verifier: str,
    resource: str | None = None,
) -> tuple[dict[str, Any] | None, str | None]:
    """Exchange a single-use authorization code with PKCE S256 verification.

    If an already-used code is replayed, all tokens belonging to that grant are immediately revoked.
    Returns (token_response_dict, None) on success or (None, oauth_error_code) on failure.
    """
    if not raw_code or not raw_code.startswith(cfg.CODE_PREFIX) or len(raw_code) > 256:
        return None, "invalid_grant"
    if not code_verifier or len(code_verifier) < 43 or len(code_verifier) > 128:
        return None, "invalid_grant"

    code_hash = hmac_hash(settings.app_session_key, raw_code)
    cur = await conn.execute(
        """
        SELECT code_hash, client_id, user_id, redirect_uri, scopes, resource,
               code_challenge, code_challenge_method, expires_at, used_at,
               (expires_at > NOW()) AS is_live
        FROM auth.oauth_codes
        WHERE code_hash = %s
        FOR UPDATE
        """,
        (code_hash,),
    )
    row = await cur.fetchone()
    if row is None:
        return None, "invalid_grant"

    grant_id = grant_id_for_code_hash(code_hash)

    # Code replay detected -> revoke all tokens issued under this grant!
    if row["used_at"] is not None:
        await conn.execute(
            """
            UPDATE auth.oauth_tokens
            SET revoked_at = NOW()
            WHERE grant_id = %s AND revoked_at IS NULL
            """,
            (grant_id,),
        )
        return None, "invalid_grant"

    # Mark single-use immediately before remaining checks
    await conn.execute(
        "UPDATE auth.oauth_codes SET used_at = NOW() WHERE code_hash = %s",
        (code_hash,),
    )

    if not row["is_live"]:
        return None, "invalid_grant"
    if str(row["client_id"]) != client_id:
        return None, "invalid_grant"
    if str(row["redirect_uri"]) != redirect_uri:
        return None, "invalid_grant"
    if str(row["code_challenge_method"]) != "S256":
        return None, "invalid_grant"

    try:
        computed_challenge = pkce_s256(code_verifier)
    except UnicodeEncodeError:
        return None, "invalid_grant"
    if not constant_time_eq(computed_challenge, str(row["code_challenge"])):
        return None, "invalid_grant"

    if resource is not None and (
        cfg.normalize_resource(resource) != cfg.normalize_resource(str(row["resource"]))
    ):
        return None, "invalid_target"

    user_cur = await conn.execute(
        "SELECT is_active FROM auth.users WHERE id = %s",
        (row["user_id"],),
    )
    user_row = await user_cur.fetchone()
    if user_row is None or not user_row["is_active"]:
        return None, "invalid_grant"

    tokens = await issue_token_pair(
        conn,
        settings,
        grant_id=grant_id,
        client_id=client_id,
        user_id=int(row["user_id"]),
        scopes=list(row["scopes"]),
        resource=str(row["resource"]),
        issue_refresh=True,
    )
    await conn.execute(
        "UPDATE auth.oauth_clients SET last_used_at = NOW() WHERE client_id = %s",
        (client_id,),
    )
    return tokens, None


async def refresh_oauth_tokens(
    conn: Any,
    settings: Settings,
    *,
    raw_refresh_token: str,
    client_row: dict[str, Any],
    requested_scope: str | None = None,
    resource: str | None = None,
) -> tuple[dict[str, Any] | None, str | None]:
    """Exchange a refresh token for a new access token, rotating refresh token unless Google redirect."""
    if (
        not raw_refresh_token
        or not raw_refresh_token.startswith(cfg.REFRESH_PREFIX)
        or len(raw_refresh_token) > 256
    ):
        return None, "invalid_grant"

    token_hash = hmac_hash(settings.app_session_key, raw_refresh_token)
    cur = await conn.execute(
        """
        SELECT id, grant_id, client_id, user_id, scopes, resource,
               revoked_at, (expires_at > NOW()) AS is_live
        FROM auth.oauth_tokens
        WHERE token_hash = %s AND token_type = 'refresh'
        FOR UPDATE
        """,
        (token_hash,),
    )
    row = await cur.fetchone()
    if row is None or str(row["client_id"]) != str(client_row["client_id"]):
        return None, "invalid_grant"

    should_rotate = cfg.rotates_refresh(list(client_row.get("redirect_uris") or []))

    # Replay of a previously revoked/rotated refresh token revokes the whole grant
    if row["revoked_at"] is not None:
        await conn.execute(
            """
            UPDATE auth.oauth_tokens
            SET revoked_at = NOW()
            WHERE grant_id = %s AND revoked_at IS NULL
            """,
            (row["grant_id"],),
        )
        return None, "invalid_grant"

    if not row["is_live"]:
        return None, "invalid_grant"

    user_cur = await conn.execute(
        "SELECT is_active FROM auth.users WHERE id = %s",
        (row["user_id"],),
    )
    user_row = await user_cur.fetchone()
    if user_row is None or not user_row["is_active"]:
        return None, "invalid_grant"

    if resource is not None and (
        cfg.normalize_resource(resource) != cfg.normalize_resource(str(row["resource"]))
    ):
        return None, "invalid_target"

    granted_scopes = list(row["scopes"])
    if requested_scope and requested_scope.strip():
        parsed, unknown = cfg.parse_scopes(requested_scope)
        if unknown or not set(parsed).issubset(set(granted_scopes)):
            return None, "invalid_scope"
        if parsed:
            granted_scopes = parsed

    if should_rotate:
        await conn.execute(
            "UPDATE auth.oauth_tokens SET revoked_at = NOW(), last_used_at = NOW() WHERE id = %s",
            (row["id"],),
        )
    else:
        # Google requires non-rotating refresh tokens: keep active and slide expiry
        await conn.execute(
            """
            UPDATE auth.oauth_tokens
            SET last_used_at = NOW(), expires_at = %s
            WHERE id = %s
            """,
            (datetime.now(UTC) + cfg.REFRESH_TOKEN_LIFETIME, row["id"]),
        )

    tokens = await issue_token_pair(
        conn,
        settings,
        grant_id=row["grant_id"],
        client_id=str(client_row["client_id"]),
        user_id=int(row["user_id"]),
        scopes=granted_scopes,
        resource=str(row["resource"]),
        issue_refresh=should_rotate,
    )
    await conn.execute(
        "UPDATE auth.oauth_clients SET last_used_at = NOW() WHERE client_id = %s",
        (client_row["client_id"],),
    )
    return tokens, None


async def create_pat(
    conn: Any,
    settings: Settings,
    *,
    user_id: int,
    name: str,
    scopes: list[str],
    expires_days: int | None = None,
) -> tuple[dict[str, Any], str]:
    """Mint a scoped Personal Access Token (bg_pat_...) for user_id. Returns (pat_meta, raw_token)."""
    cleaned_name = _validate_client_name(name)
    valid_scopes = [s for s in cfg.ALL_SCOPES if s in set(scopes)]
    if not valid_scopes or any(s not in cfg.ALL_SCOPES for s in scopes):
        raise ValueError(f"Scopes must be a non-empty subset of {cfg.ALL_SCOPES}.")
    if expires_days is not None and (expires_days < 1 or expires_days > 365):
        raise ValueError("expires_days must be between 1 and 365.")

    raw_token = generate_token(cfg.PAT_PREFIX, 32)
    token_prefix = raw_token[:14]
    token_hash = hmac_hash(settings.app_session_key, raw_token)
    expires_at = datetime.now(UTC) + timedelta(days=expires_days) if expires_days is not None else None

    cur = await conn.execute(
        """
        INSERT INTO auth.personal_access_tokens
            (user_id, name, token_prefix, token_hash, scopes, expires_at)
        VALUES (%s, %s, %s, %s, %s, %s)
        RETURNING id, user_id, name, token_prefix, scopes, created_at, expires_at, last_used_at, revoked_at
        """,
        (user_id, cleaned_name, token_prefix, token_hash, valid_scopes, expires_at),
    )
    row = await cur.fetchone()
    return _serialize_pat(row), raw_token


async def list_pats(conn: Any, user_id: int) -> list[dict[str, Any]]:
    """List non-revoked Personal Access Tokens belonging to user_id."""
    cur = await conn.execute(
        """
        SELECT id, user_id, name, token_prefix, scopes, created_at, expires_at, last_used_at, revoked_at
        FROM auth.personal_access_tokens
        WHERE user_id = %s AND revoked_at IS NULL
        ORDER BY created_at DESC
        """,
        (user_id,),
    )
    rows = await cur.fetchall()
    return [_serialize_pat(row) for row in rows]


async def revoke_pat(conn: Any, user_id: int, pat_id: int) -> bool:
    """Revoke a Personal Access Token owned by user_id."""
    cur = await conn.execute(
        """
        UPDATE auth.personal_access_tokens
        SET revoked_at = NOW()
        WHERE id = %s AND user_id = %s AND revoked_at IS NULL
        """,
        (pat_id, user_id),
    )
    return bool(cur.rowcount)


async def verify_bearer_token(
    conn: Any,
    settings: Settings,
    raw_token: str,
    expected_resource: str,
) -> BearerCaller | None:
    """Verify either an OAuth 2.1 access token (bg_at_...) or a Personal Access Token (bg_pat_...)."""
    if not raw_token or len(raw_token) > 256:
        return None

    token_hash = hmac_hash(settings.app_session_key, raw_token)

    if raw_token.startswith(cfg.ACCESS_PREFIX):
        norm_resource = cfg.normalize_resource(expected_resource)
        cur = await conn.execute(
            """
            SELECT t.id AS token_id, t.user_id, t.client_id, t.scopes, t.resource,
                   u.email, u.role
            FROM auth.oauth_tokens t
            JOIN auth.oauth_clients c ON c.client_id = t.client_id
            JOIN auth.users u ON u.id = t.user_id
            WHERE t.token_hash = %s
              AND t.token_type = 'access'
              AND t.revoked_at IS NULL
              AND t.expires_at > NOW()
              AND c.status = 'active'
              AND c.deleted_at IS NULL
              AND u.is_active = TRUE
            """,
            (token_hash,),
        )
        row = await cur.fetchone()
        if row is None:
            return None
        if cfg.normalize_resource(str(row["resource"])) != norm_resource:
            return None

        await conn.execute(
            "UPDATE auth.oauth_tokens SET last_used_at = NOW() WHERE id = %s",
            (row["token_id"],),
        )
        await conn.execute(
            "UPDATE auth.oauth_clients SET last_used_at = NOW() WHERE client_id = %s",
            (row["client_id"],),
        )
        return BearerCaller(
            user_id=int(row["user_id"]),
            email=str(row["email"]),
            role=str(row["role"]),
            client_id=str(row["client_id"]),
            scopes=frozenset(row["scopes"] or []),
            auth_kind="oauth",
        )

    if raw_token.startswith(cfg.PAT_PREFIX):
        cur = await conn.execute(
            """
            SELECT p.id AS pat_id, p.user_id, p.scopes, u.email, u.role
            FROM auth.personal_access_tokens p
            JOIN auth.users u ON u.id = p.user_id
            WHERE p.token_hash = %s
              AND p.revoked_at IS NULL
              AND (p.expires_at IS NULL OR p.expires_at > NOW())
              AND u.is_active = TRUE
            """,
            (token_hash,),
        )
        row = await cur.fetchone()
        if row is None:
            return None

        await conn.execute(
            "UPDATE auth.personal_access_tokens SET last_used_at = NOW() WHERE id = %s",
            (row["pat_id"],),
        )
        return BearerCaller(
            user_id=int(row["user_id"]),
            email=str(row["email"]),
            role=str(row["role"]),
            client_id=f"pat:{row['pat_id']}",
            scopes=frozenset(row["scopes"] or []),
            auth_kind="pat",
        )

    return None


# ---------------------------------------------------------------------------
# RFC 8628 1-Click MCP Device Approval Flow (creates scoped bg_pat_... on Approve)
# ---------------------------------------------------------------------------

MCP_DEVICE_CODE_PREFIX = "bg_dev_"
MCP_DEVICE_LIFETIME = timedelta(minutes=10)
MCP_DEVICE_POLL_INTERVAL = 3
_USER_CODE_ALPHABET = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"


def _normalize_user_code(raw: str) -> str:
    cleaned = "".join(ch for ch in (raw or "").upper() if ch.isalnum())
    if len(cleaned) == 8:
        return f"{cleaned[:4]}-{cleaned[4:]}"
    return (raw or "").strip().upper()


def _generate_user_code() -> str:
    import secrets

    chars = "".join(secrets.choice(_USER_CODE_ALPHABET) for _ in range(8))
    return f"{chars[:4]}-{chars[4:]}"


def _serialize_device_request(row: dict[str, Any]) -> dict[str, Any]:
    return {
        "id": int(row["id"]),
        "user_code": str(row["user_code"]),
        "client_name": str(row["client_name"]),
        "requested_scopes": list(row.get("requested_scopes") or []),
        "approved_scopes": list(row.get("approved_scopes") or []) if row.get("approved_scopes") is not None else None,
        "status": str(row["status"]),
        "user_id": int(row["user_id"]) if row.get("user_id") is not None else None,
        "pat_id": int(row["pat_id"]) if row.get("pat_id") is not None else None,
        "client_ip": str(row.get("client_ip") or ""),
        "created_at": row["created_at"].isoformat() if row.get("created_at") else None,
        "expires_at": row["expires_at"].isoformat() if row.get("expires_at") else None,
        "approved_at": row["approved_at"].isoformat() if row.get("approved_at") else None,
        "consumed_at": row["consumed_at"].isoformat() if row.get("consumed_at") else None,
        "is_live": bool(row.get("is_live", True)),
    }


async def create_mcp_device_request(
    conn: Any,
    settings: Settings,
    *,
    client_name: str,
    scopes: list[str],
    client_ip: str = "",
) -> tuple[dict[str, Any], str]:
    """Start an RFC 8628-compatible 1-click MCP approval session."""
    cleaned_name = _validate_client_name(client_name or "MCP Client")
    valid_scopes = [s for s in cfg.ALL_SCOPES if s in set(scopes)] or list(cfg.ALL_SCOPES)
    raw_device_code = generate_token(MCP_DEVICE_CODE_PREFIX, 32)
    device_hash = hmac_hash(settings.app_session_key, raw_device_code)
    user_code = _generate_user_code()
    expires_at = datetime.now(UTC) + MCP_DEVICE_LIFETIME

    cur = await conn.execute(
        """
        INSERT INTO auth.mcp_device_requests (
            device_code_hash, user_code, client_name, requested_scopes, status, client_ip, expires_at
        )
        VALUES (%s, %s, %s, %s, 'pending', %s, %s)
        RETURNING id, user_code, client_name, requested_scopes, approved_scopes, status,
                  user_id, pat_id, client_ip, created_at, expires_at, approved_at, consumed_at,
                  (expires_at > NOW()) AS is_live
        """,
        (device_hash, user_code, cleaned_name, valid_scopes, (client_ip or "")[:64], expires_at),
    )
    row = await cur.fetchone()
    return _serialize_device_request(row), raw_device_code


async def get_mcp_device_request_by_user_code(conn: Any, user_code: str) -> dict[str, Any] | None:
    norm = _normalize_user_code(user_code)
    if not norm:
        return None
    cur = await conn.execute(
        """
        SELECT id, user_code, client_name, requested_scopes, approved_scopes, status,
               user_id, pat_id, client_ip, created_at, expires_at, approved_at, consumed_at,
               (expires_at > NOW()) AS is_live
        FROM auth.mcp_device_requests
        WHERE user_code = %s
        """,
        (norm,),
    )
    row = await cur.fetchone()
    return _serialize_device_request(row) if row is not None else None


async def get_mcp_device_request_by_id(conn: Any, req_id: int) -> dict[str, Any] | None:
    cur = await conn.execute(
        """
        SELECT id, user_code, client_name, requested_scopes, approved_scopes, status,
               user_id, pat_id, client_ip, created_at, expires_at, approved_at, consumed_at,
               (expires_at > NOW()) AS is_live
        FROM auth.mcp_device_requests
        WHERE id = %s
        """,
        (req_id,),
    )
    row = await cur.fetchone()
    return _serialize_device_request(row) if row is not None else None


async def list_pending_mcp_device_requests(conn: Any) -> list[dict[str, Any]]:
    cur = await conn.execute(
        """
        SELECT id, user_code, client_name, requested_scopes, approved_scopes, status,
               user_id, pat_id, client_ip, created_at, expires_at, approved_at, consumed_at,
               (expires_at > NOW()) AS is_live
        FROM auth.mcp_device_requests
        WHERE status = 'pending' AND expires_at > NOW()
        ORDER BY created_at DESC
        LIMIT 20
        """
    )
    rows = await cur.fetchall()
    return [_serialize_device_request(r) for r in rows]


async def approve_mcp_device_request(
    conn: Any,
    settings: Settings,
    *,
    req_id: int,
    user_id: int,
    scopes: list[str] | None = None,
    expires_days: int | None = 90,
) -> tuple[dict[str, Any] | None, dict[str, Any] | None, str | None, str | None]:
    """Approve a pending MCP device request in 1 click, minting a scoped revocable PAT key immediately.

    Returns ``(device_req, pat_meta, raw_token, error_msg)``.
    """
    from budget.services.crypto import encrypt_secret

    cur = await conn.execute(
        """
        SELECT id, user_code, client_name, requested_scopes, status, expires_at,
               (expires_at > NOW()) AS is_live
        FROM auth.mcp_device_requests
        WHERE id = %s
        FOR UPDATE
        """,
        (req_id,),
    )
    row = await cur.fetchone()
    if row is None:
        return None, None, None, "Approval request not found."
    if row["status"] != "pending":
        return None, None, None, f"Request is already {row['status']}."
    if not row["is_live"]:
        await conn.execute(
            "UPDATE auth.mcp_device_requests SET status = 'expired', encrypted_token = NULL WHERE id = %s",
            (req_id,),
        )
        return None, None, None, "Approval request has expired."

    chosen = scopes if scopes is not None else list(row["requested_scopes"] or cfg.ALL_SCOPES)
    effective_scopes = [s for s in cfg.ALL_SCOPES if s in set(chosen)]
    if not effective_scopes:
        return None, None, None, "Select at least one permission scope."

    pat_label = f"MCP: {str(row['client_name'])}"[: cfg.MAX_CLIENT_NAME_LENGTH]
    pat_meta, raw_token = await create_pat(
        conn,
        settings,
        user_id=user_id,
        name=pat_label,
        scopes=effective_scopes,
        expires_days=expires_days,
    )
    enc_token = encrypt_secret(raw_token, settings.effective_secret_key)
    cur = await conn.execute(
        """
        UPDATE auth.mcp_device_requests
        SET status = 'approved',
            user_id = %s,
            pat_id = %s,
            approved_scopes = %s,
            encrypted_token = %s,
            approved_at = NOW()
        WHERE id = %s
        RETURNING id, user_code, client_name, requested_scopes, approved_scopes, status,
                  user_id, pat_id, client_ip, created_at, expires_at, approved_at, consumed_at,
                  (expires_at > NOW()) AS is_live
        """,
        (user_id, int(pat_meta["id"]), effective_scopes, enc_token, req_id),
    )
    updated = await cur.fetchone()
    return _serialize_device_request(updated), pat_meta, raw_token, None


async def deny_mcp_device_request(conn: Any, *, req_id: int, user_id: int) -> bool:
    cur = await conn.execute(
        """
        UPDATE auth.mcp_device_requests
        SET status = 'denied', user_id = %s, encrypted_token = NULL
        WHERE id = %s AND status = 'pending'
        """,
        (user_id, req_id),
    )
    return bool(cur.rowcount)


async def poll_mcp_device_token(
    conn: Any,
    settings: Settings,
    *,
    raw_device_code: str,
) -> tuple[dict[str, Any] | None, str | None]:
    """Poll for the minted MCP Bearer token once the user clicks Approve (one-time delivery)."""
    from budget.services.crypto import decrypt_secret

    if not raw_device_code or not raw_device_code.startswith(MCP_DEVICE_CODE_PREFIX) or len(raw_device_code) > 256:
        return None, "invalid_grant"

    device_hash = hmac_hash(settings.app_session_key, raw_device_code)
    cur = await conn.execute(
        """
        SELECT id, client_name, approved_scopes, status, pat_id, encrypted_token,
               (expires_at > NOW()) AS is_live
        FROM auth.mcp_device_requests
        WHERE device_code_hash = %s
        FOR UPDATE
        """,
        (device_hash,),
    )
    row = await cur.fetchone()
    if row is None:
        return None, "invalid_grant"

    st = str(row["status"])
    if st == "denied":
        return None, "access_denied"
    if st == "consumed":
        return None, "invalid_grant"
    if not row["is_live"] or st == "expired":
        await conn.execute(
            "UPDATE auth.mcp_device_requests SET status = 'expired', encrypted_token = NULL WHERE id = %s",
            (row["id"],),
        )
        return None, "expired_token"
    if st == "pending":
        return None, "authorization_pending"
    if st == "approved" and row.get("encrypted_token"):
        raw_token = decrypt_secret(
            str(row["encrypted_token"]),
            settings.effective_secret_key,
            is_secret=True,
        )
        # Immediately wipe encrypted pickup copy so the token is delivered once
        await conn.execute(
            """
            UPDATE auth.mcp_device_requests
            SET status = 'consumed', encrypted_token = NULL, consumed_at = NOW()
            WHERE id = %s
            """,
            (row["id"],),
        )
        if not raw_token:
            return None, "server_error"
        scopes = list(row.get("approved_scopes") or cfg.ALL_SCOPES)
        return {
            "access_token": raw_token,
            "token_type": "Bearer",
            "scope": " ".join(scopes),
            "pat_id": int(row["pat_id"]) if row.get("pat_id") is not None else None,
            "client_name": str(row["client_name"]),
        }, None

    return None, "invalid_grant"
