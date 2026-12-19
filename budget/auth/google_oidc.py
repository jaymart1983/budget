"""Google OpenID Connect (OIDC) sign-in flow, JWKS verification, dev-login, and auth API routes."""

from __future__ import annotations

import asyncio
import html
import inspect
import re
import secrets
import time
from datetime import UTC, datetime, timedelta
from typing import Any
from urllib.parse import urlencode

import httpx
import jwt
from fastapi import APIRouter, Depends, HTTPException, Query, Request, Response, status
from fastapi.responses import HTMLResponse, JSONResponse, RedirectResponse
from pydantic import BaseModel, Field

from budget.auth.crypto import constant_time_eq, hmac_hash, pkce_s256
from budget.auth.deps import get_db, get_optional_user, get_settings, require_user
from budget.auth.sessions import (
    UserContext,
    clear_session_cookie,
    client_ip,
    create_device_code,
    create_session,
    is_safe_next_path,
    record_audit,
    redeem_device_code,
    revoke_all_user_sessions,
    revoke_session,
    set_session_cookie,
    validate_csrf_origin,
)
from budget.config import Settings

GOOGLE_AUTH_ENDPOINT = "https://accounts.google.com/o/oauth2/v2/auth"
GOOGLE_TOKEN_ENDPOINT = "https://oauth2.googleapis.com/token"  # noqa: S105
GOOGLE_JWKS_URL = "https://www.googleapis.com/oauth2/v3/certs"
GOOGLE_ISSUERS = frozenset({"https://accounts.google.com", "accounts.google.com"})
ALLOWED_ID_TOKEN_ALGS = ("RS256", "ES256")
OIDC_TX_LIFETIME = timedelta(minutes=10)
ID_TOKEN_LEEWAY_SECONDS = 60

_MAX_AGE_RE = re.compile(r"max-age\s*=\s*(\d+)", re.IGNORECASE)
_DEFAULT_JWKS_TTL = 3600
_MIN_JWKS_TTL = 60
_MAX_JWKS_TTL = 86400


class OidcVerificationError(ValueError):
    """Raised when a Google OIDC token or transaction fails verification."""


class GoogleJwksCache:
    """In-memory Google JWKS cache honoring HTTP Cache-Control max-age and unknown-kid refresh."""

    def __init__(self, jwks_url: str = GOOGLE_JWKS_URL, timeout: float = 10.0) -> None:
        self._jwks_url = jwks_url
        self._timeout = timeout
        self._keys: dict[str, Any] = {}
        self._expires_at: float = 0.0
        self._lock = asyncio.Lock()

    @staticmethod
    def _parse_ttl(cache_control: str) -> int:
        match = _MAX_AGE_RE.search(cache_control or "")
        if not match:
            return _DEFAULT_JWKS_TTL
        val = int(match.group(1))
        return max(_MIN_JWKS_TTL, min(_MAX_JWKS_TTL, val))

    async def _refresh(self) -> None:
        async with httpx.AsyncClient(timeout=self._timeout) as client:
            resp = await client.get(self._jwks_url)
            resp.raise_for_status()
            payload = resp.json()
            ttl = self._parse_ttl(resp.headers.get("cache-control", ""))

        keys_list = payload.get("keys")
        if not isinstance(keys_list, list):
            raise OidcVerificationError("Invalid JWKS payload from Google.")

        parsed: dict[str, Any] = {}
        for item in keys_list:
            if not isinstance(item, dict) or not item.get("kid"):
                continue
            parsed[str(item["kid"])] = jwt.PyJWK.from_dict(item).key

        self._keys = parsed
        self._expires_at = time.monotonic() + ttl

    async def get_signing_key(self, kid: str, *, force_refresh: bool = False) -> Any:
        now = time.monotonic()
        if not force_refresh and now < self._expires_at and kid in self._keys:
            return self._keys[kid]

        async with self._lock:
            now = time.monotonic()
            if not force_refresh and now < self._expires_at and kid in self._keys:
                return self._keys[kid]
            try:
                await self._refresh()
            except (httpx.HTTPError, ValueError, jwt.PyJWTError) as exc:
                raise OidcVerificationError(f"Failed to fetch Google JWKS: {exc}") from exc

            if kid in self._keys:
                return self._keys[kid]
            raise OidcVerificationError(f"Signing key id '{kid}' not found in Google JWKS.")


_DEFAULT_JWKS_CACHE = GoogleJwksCache()


def _extract_key_from_jwks_dict(jwks: dict[str, Any], kid: str) -> Any:
    for item in jwks.get("keys", []):
        if isinstance(item, dict) and str(item.get("kid", "")) == kid:
            return jwt.PyJWK.from_dict(item).key
    raise OidcVerificationError(f"Signing key id '{kid}' not found in JWKS.")


async def _resolve_signing_key(jwks_fetcher: Any, kid: str) -> Any:
    fetcher = jwks_fetcher if jwks_fetcher is not None else _DEFAULT_JWKS_CACHE

    if isinstance(fetcher, dict):
        return _extract_key_from_jwks_dict(fetcher, kid)

    if hasattr(fetcher, "get_signing_key"):
        result = fetcher.get_signing_key(kid)
        if inspect.isawaitable(result):
            return await result
        return result

    if callable(fetcher):
        sig = inspect.signature(fetcher)
        result = fetcher(kid) if len(sig.parameters) >= 1 else fetcher()
        if inspect.isawaitable(result):
            result = await result
        if isinstance(result, dict) and "keys" in result:
            return _extract_key_from_jwks_dict(result, kid)
        return result

    raise OidcVerificationError("Unsupported jwks_fetcher provided.")


async def verify_google_id_token(
    id_token: str,
    expected_nonce: str | None,
    client_id: str,
    *,
    jwks_fetcher: Any = None,
    expected_nonce_hash: str | None = None,
    hash_key: str | None = None,
) -> dict[str, Any]:
    """Verify a Google OIDC id_token signature, issuer, audience, expiry, nonce, and email_verified."""
    if not id_token or not client_id:
        raise OidcVerificationError("Missing id_token or client_id.")

    try:
        header = jwt.get_unverified_header(id_token)
    except jwt.PyJWTError as exc:
        raise OidcVerificationError("Malformed JWT header.") from exc

    alg = str(header.get("alg") or "")
    kid = str(header.get("kid") or "")
    if alg not in ALLOWED_ID_TOKEN_ALGS or not kid:
        raise OidcVerificationError("Unsupported id_token algorithm or missing kid.")

    signing_key = await _resolve_signing_key(jwks_fetcher, kid)

    try:
        claims = jwt.decode(
            id_token,
            key=signing_key,
            algorithms=list(ALLOWED_ID_TOKEN_ALGS),
            audience=client_id,
            leeway=ID_TOKEN_LEEWAY_SECONDS,
            options={"require": ["exp", "iss", "aud", "sub"]},
        )
    except jwt.PyJWTError as exc:
        raise OidcVerificationError(f"ID token verification failed: {exc}") from exc

    if claims.get("iss") not in GOOGLE_ISSUERS:
        raise OidcVerificationError("Unexpected token issuer.")

    token_nonce = claims.get("nonce")
    if not isinstance(token_nonce, str) or not token_nonce:
        raise OidcVerificationError("Missing nonce claim in id_token.")

    if expected_nonce is not None:
        if not constant_time_eq(token_nonce, expected_nonce):
            raise OidcVerificationError("Nonce mismatch.")
    elif expected_nonce_hash is not None and hash_key is not None:
        if not constant_time_eq(hmac_hash(hash_key, token_nonce), expected_nonce_hash):
            raise OidcVerificationError("Nonce mismatch.")
    else:
        raise OidcVerificationError("No expected nonce or nonce hash supplied.")

    if claims.get("email_verified") is not True:
        raise OidcVerificationError("Google account email is not verified.")

    email = str(claims.get("email") or "").strip().lower()
    sub = str(claims.get("sub") or "").strip()
    if not email or not sub:
        raise OidcVerificationError("Missing email or sub claim.")

    claims["email"] = email
    claims["sub"] = sub
    return claims


async def exchange_google_code(
    *,
    code: str,
    code_verifier: str,
    settings: Settings,
    timeout: float = 10.0,
) -> dict[str, Any]:
    """Exchange an authorization code + PKCE verifier at Google's token endpoint."""
    redirect_uri = f"{settings.app_public_origin.rstrip('/')}/auth/google/callback"
    async with httpx.AsyncClient(timeout=timeout) as client:
        resp = await client.post(
            GOOGLE_TOKEN_ENDPOINT,
            data={
                "grant_type": "authorization_code",
                "code": code,
                "client_id": settings.google_client_id,
                "client_secret": settings.google_client_secret,
                "redirect_uri": redirect_uri,
                "code_verifier": code_verifier,
            },
            headers={"Accept": "application/json"},
        )
    if resp.status_code != 200:
        raise OidcVerificationError(f"Google token exchange failed with status {resp.status_code}.")
    try:
        payload = resp.json()
    except ValueError as exc:
        raise OidcVerificationError("Invalid JSON from Google token endpoint.") from exc
    if not isinstance(payload, dict) or not payload.get("id_token"):
        raise OidcVerificationError("Google token response missing id_token.")
    return payload


async def resolve_or_bind_google_user(
    conn: Any,
    settings: Settings,
    claims: dict[str, Any],
    *,
    ip_address: str = "",
) -> UserContext | None:
    """Resolve user by immutable google_sub first; otherwise check allowlist and pin google_sub."""
    sub = str(claims["sub"]).strip()
    email = str(claims["email"]).strip().lower()
    display_name = str(claims.get("name") or email.split("@")[0]).strip()[:120]
    avatar_url = str(claims.get("picture") or "").strip()[:500]

    # 1. Look up by immutable google_sub first
    cur = await conn.execute(
        """
        SELECT id, email, display_name, avatar_url, role, is_active
        FROM auth.users
        WHERE google_sub = %s
        """,
        (sub,),
    )
    row = await cur.fetchone()
    if row is not None:
        if not row["is_active"]:
            await record_audit(
                conn,
                "auth.google.denied",
                user_id=int(row["id"]),
                actor_email=email,
                ip_address=ip_address,
                detail={"reason": "user_inactive"},
            )
            return None
        upd = await conn.execute(
            """
            UPDATE auth.users
            SET email = %s,
                display_name = %s,
                avatar_url = %s,
                last_login_at = NOW(),
                updated_at = NOW()
            WHERE id = %s
            RETURNING id, email, display_name, avatar_url, role
            """,
            (email, display_name, avatar_url, row["id"]),
        )
        updated = await upd.fetchone()
        return UserContext(
            id=int(updated["id"]),
            email=str(updated["email"]),
            display_name=str(updated["display_name"]),
            avatar_url=str(updated["avatar_url"]),
            role=str(updated["role"]),
        )

    # 2. Not found by google_sub -> enforce strict email allowlist
    if email not in settings.auth_allowed_emails:
        await record_audit(
            conn,
            "auth.google.denied",
            actor_email=email,
            ip_address=ip_address,
            detail={"reason": "not_in_allowlist"},
        )
        return None

    role = "admin" if email in settings.auth_admin_emails else "member"

    # 3. Bind to pre-seeded user row (if any) or insert new user with pinned google_sub
    cur = await conn.execute(
        """
        SELECT id, google_sub, is_active
        FROM auth.users
        WHERE LOWER(email) = %s
        """,
        (email,),
    )
    existing = await cur.fetchone()
    if existing is not None:
        if not existing["is_active"]:
            await record_audit(
                conn,
                "auth.google.denied",
                user_id=int(existing["id"]),
                actor_email=email,
                ip_address=ip_address,
                detail={"reason": "user_inactive"},
            )
            return None
        if existing["google_sub"] and existing["google_sub"] != sub:
            await record_audit(
                conn,
                "auth.google.denied",
                user_id=int(existing["id"]),
                actor_email=email,
                ip_address=ip_address,
                detail={"reason": "google_sub_mismatch"},
            )
            return None
        upd = await conn.execute(
            """
            UPDATE auth.users
            SET google_sub = %s,
                email = %s,
                display_name = %s,
                avatar_url = %s,
                role = %s,
                last_login_at = NOW(),
                updated_at = NOW()
            WHERE id = %s
            RETURNING id, email, display_name, avatar_url, role
            """,
            (sub, email, display_name, avatar_url, role, existing["id"]),
        )
        bound = await upd.fetchone()
    else:
        ins = await conn.execute(
            """
            INSERT INTO auth.users
                (google_sub, email, display_name, avatar_url, role, is_active, last_login_at)
            VALUES (%s, %s, %s, %s, %s, TRUE, NOW())
            RETURNING id, email, display_name, avatar_url, role
            """,
            (sub, email, display_name, avatar_url, role),
        )
        bound = await ins.fetchone()

    return UserContext(
        id=int(bound["id"]),
        email=str(bound["email"]),
        display_name=str(bound["display_name"]),
        avatar_url=str(bound["avatar_url"]),
        role=str(bound["role"]),
    )


def _error_html_page(title: str, message: str, status_code: int) -> HTMLResponse:
    safe_title = html.escape(title, quote=True)
    safe_message = html.escape(message, quote=True)
    body = f"""<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{safe_title}</title>
  <style>
    body {{ font-family: system-ui, -apple-system, sans-serif; background: #0f172a; color: #e2e8f0;
           display: flex; align-items: center; justify-content: center;
           min-height: 100vh; margin: 0; padding: 1rem; }}
    .card {{ background: #1e293b; border: 1px solid #334155; border-radius: 12px; padding: 2rem;
             max-width: 440px; width: 100%; box-shadow: 0 10px 30px rgba(0,0,0,.35); }}
    h1 {{ margin-top: 0; font-size: 1.35rem; color: #f8fafc; }}
    p {{ line-height: 1.5; color: #cbd5e1; }}
    a {{ display: inline-block; margin-top: 1rem; color: #38bdf8; text-decoration: none; font-weight: 600; }}
  </style>
</head>
<body>
  <main class="card">
    <h1>{safe_title}</h1>
    <p>{safe_message}</p>
    <a href="/">Return to sign-in</a>
  </main>
</body>
</html>"""
    csp = "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'"
    return HTMLResponse(
        content=body,
        status_code=status_code,
        headers={
            "Cache-Control": "no-store",
            "Content-Security-Policy": csp,
            "X-Frame-Options": "DENY",
        },
    )


def _user_dict(user: UserContext) -> dict[str, Any]:
    return {
        "id": user.id,
        "email": user.email,
        "display_name": user.display_name,
        "avatar_url": user.avatar_url,
        "role": user.role,
    }


class DevLoginRequest(BaseModel):
    email: str | None = Field(default=None, max_length=254)
    display_name: str | None = Field(default=None, max_length=120)
    role: str | None = Field(default=None, pattern="^(admin|member)$")


class RedeemDeviceCodeRequest(BaseModel):
    code: str = Field(min_length=1, max_length=128)


router = APIRouter(tags=["auth"])


@router.get("/auth/google/start")
async def google_oidc_start(
    request: Request,
    next: str = Query(default="/"),
) -> RedirectResponse:
    """Start the Google OIDC Authorization Code + PKCE S256 sign-in flow."""
    settings = get_settings(request)
    if not settings.google_client_id or not settings.google_client_secret:
        raise HTTPException(
            status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
            detail="Google OIDC is not configured.",
        )

    next_path = next if is_safe_next_path(next) else "/"
    state = secrets.token_urlsafe(32)
    nonce = secrets.token_urlsafe(32)
    code_verifier = secrets.token_urlsafe(48)
    state_hash = hmac_hash(settings.app_session_key, state)
    nonce_hash = hmac_hash(settings.app_session_key, nonce)
    expires_at = datetime.now(UTC) + OIDC_TX_LIFETIME

    db = get_db(request)
    async with db.connection() as conn:
        await conn.execute("DELETE FROM auth.oidc_transactions WHERE expires_at < NOW() - INTERVAL '1 hour'")
        await conn.execute(
            """
            INSERT INTO auth.oidc_transactions (state_hash, nonce_hash, code_verifier, next_path, expires_at)
            VALUES (%s, %s, %s, %s, %s)
            """,
            (state_hash, nonce_hash, code_verifier, next_path, expires_at),
        )
        await conn.commit()

    redirect_uri = f"{settings.app_public_origin.rstrip('/')}/auth/google/callback"
    params = urlencode(
        {
            "client_id": settings.google_client_id,
            "redirect_uri": redirect_uri,
            "response_type": "code",
            "scope": "openid email profile",
            "code_challenge": pkce_s256(code_verifier),
            "code_challenge_method": "S256",
            "state": state,
            "nonce": nonce,
            "prompt": "select_account",
        }
    )
    return RedirectResponse(
        url=f"{GOOGLE_AUTH_ENDPOINT}?{params}",
        status_code=status.HTTP_302_FOUND,
        headers={"Cache-Control": "no-store"},
    )


@router.get("/auth/google/callback", response_model=None)
async def google_oidc_callback(
    request: Request,
    code: str | None = Query(default=None),
    state: str | None = Query(default=None),
    error: str | None = Query(default=None),
) -> Response:
    """Complete Google OIDC callback: consume state, exchange code, verify ID token, create session."""
    settings = get_settings(request)
    db = get_db(request)
    ip = client_ip(request)

    if error:
        return _error_html_page(
            "Sign-in cancelled",
            "Google sign-in was cancelled or denied. Please try again.",
            status.HTTP_403_FORBIDDEN,
        )
    if not code or not state:
        return _error_html_page(
            "Invalid sign-in response",
            "Missing authorization code or state parameter.",
            status.HTTP_400_BAD_REQUEST,
        )

    state_hash = hmac_hash(settings.app_session_key, state)
    async with db.connection() as conn:
        cur = await conn.execute(
            """
            UPDATE auth.oidc_transactions
            SET consumed_at = NOW()
            WHERE state_hash = %s
              AND consumed_at IS NULL
              AND expires_at > NOW()
            RETURNING nonce_hash, code_verifier, next_path
            """,
            (state_hash,),
        )
        tx = await cur.fetchone()
        await conn.commit()

    if tx is None:
        return _error_html_page(
            "Sign-in expired",
            "This sign-in attempt has expired or was already used. Please start again.",
            status.HTTP_400_BAD_REQUEST,
        )

    token_exchanger = getattr(request.app.state, "oidc_token_exchanger", None)
    jwks_fetcher = getattr(request.app.state, "oidc_jwks_fetcher", None)

    try:
        if token_exchanger is not None:
            token_resp = token_exchanger(code=code, code_verifier=tx["code_verifier"], settings=settings)
            if inspect.isawaitable(token_resp):
                token_resp = await token_resp
        else:
            token_resp = await exchange_google_code(
                code=code,
                code_verifier=str(tx["code_verifier"]),
                settings=settings,
            )

        claims = await verify_google_id_token(
            str(token_resp.get("id_token", "")),
            expected_nonce=None,
            client_id=settings.google_client_id,
            jwks_fetcher=jwks_fetcher,
            expected_nonce_hash=str(tx["nonce_hash"]),
            hash_key=settings.app_session_key,
        )
    except (OidcVerificationError, httpx.HTTPError, ValueError) as exc:
        async with db.connection() as conn:
            await record_audit(
                conn,
                "auth.google.error",
                ip_address=ip,
                detail={"error": str(exc)[:200]},
            )
            await conn.commit()
        return _error_html_page(
            "Sign-in verification failed",
            "Could not verify your Google sign-in token. Please try again.",
            status.HTTP_401_UNAUTHORIZED,
        )

    async with db.connection() as conn:
        user = await resolve_or_bind_google_user(conn, settings, claims, ip_address=ip)
        if user is None:
            await conn.commit()
            return _error_html_page(
                "Access denied",
                "This Google account is not authorized to access this application.",
                status.HTTP_403_FORBIDDEN,
            )
        raw_token, _ = await create_session(
            conn,
            settings,
            user.id,
            user_agent=request.headers.get("user-agent", ""),
        )
        await record_audit(
            conn,
            "auth.google.login",
            user_id=user.id,
            actor_email=user.email,
            ip_address=ip,
        )
        await conn.commit()

    next_path = str(tx["next_path"]) if is_safe_next_path(str(tx["next_path"])) else "/"
    response = RedirectResponse(
        url=next_path,
        status_code=status.HTTP_303_SEE_OTHER,
        headers={"Cache-Control": "no-store"},
    )
    set_session_cookie(response, settings, raw_token)
    return response


@router.post("/auth/dev-login")
async def dev_login(
    request: Request,
    body: DevLoginRequest | None = None,
) -> JSONResponse:
    """Localhost-only development/test login helper (returns 404 unless AUTH_DEV_LOGIN=1 on localhost)."""
    settings = get_settings(request)
    if not settings.dev_login_enabled:
        raise HTTPException(status_code=status.HTTP_404_NOT_FOUND, detail="Not found.")

    req = body or DevLoginRequest()
    if req.email:
        email = req.email.strip().lower()
    elif settings.auth_allowed_emails:
        email = sorted(settings.auth_allowed_emails)[0]
    else:
        email = "dev@localhost"

    if settings.auth_allowed_emails and email not in settings.auth_allowed_emails:
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN,
            detail="Email is not in AUTH_ALLOWED_EMAILS.",
        )

    display_name = (req.display_name or email.split("@")[0]).strip()[:120]
    if email in settings.auth_admin_emails:
        role = "admin"
    elif req.role:
        role = req.role
    elif not settings.auth_admin_emails:
        role = "admin"
    else:
        role = "member"

    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        cur = await conn.execute(
            """
            INSERT INTO auth.users (email, display_name, role, is_active, last_login_at)
            VALUES (%s, %s, %s, TRUE, NOW())
            ON CONFLICT (email) DO UPDATE
               SET display_name = EXCLUDED.display_name,
                   role = EXCLUDED.role,
                   is_active = TRUE,
                   last_login_at = NOW(),
                   updated_at = NOW()
            RETURNING id, email, display_name, avatar_url, role
            """,
            (email, display_name, role),
        )
        row = await cur.fetchone()
        user = UserContext(
            id=int(row["id"]),
            email=str(row["email"]),
            display_name=str(row["display_name"]),
            avatar_url=str(row["avatar_url"]),
            role=str(row["role"]),
        )
        raw_token, _ = await create_session(
            conn,
            settings,
            user.id,
            user_agent=request.headers.get("user-agent", ""),
        )
        await record_audit(
            conn,
            "auth.dev.login",
            user_id=user.id,
            actor_email=user.email,
            ip_address=ip,
        )
        await conn.commit()

    response = JSONResponse({"authenticated": True, "user": _user_dict(user)})
    set_session_cookie(response, settings, raw_token)
    return response


@router.get("/api/auth/me")
async def auth_me(request: Request) -> JSONResponse:
    """Return current session authentication status and user profile."""
    settings = get_settings(request)
    user = await get_optional_user(request)
    return JSONResponse(
        {
            "authenticated": user is not None,
            "dev_login_enabled": settings.dev_login_enabled,
            "user": _user_dict(user) if user is not None else None,
        },
        headers={"Cache-Control": "no-store"},
    )


@router.post("/api/auth/logout")
async def auth_logout(request: Request) -> JSONResponse:
    """Revoke the current session and clear the session cookie (CSRF protected)."""
    settings = get_settings(request)
    if not validate_csrf_origin(request, settings):
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN,
            detail="CSRF origin validation failed.",
        )

    raw_token = request.cookies.get(settings.session_cookie_name)
    if raw_token:
        db = get_db(request)
        ip = client_ip(request)
        token_hash = hmac_hash(settings.app_session_key, raw_token)
        async with db.connection() as conn:
            cur = await conn.execute(
                """
                SELECT u.id, u.email
                FROM auth.sessions s
                JOIN auth.users u ON u.id = s.user_id
                WHERE s.token_hash = %s AND s.revoked_at IS NULL
                """,
                (token_hash,),
            )
            row = await cur.fetchone()
            await revoke_session(conn, settings, raw_token)
            await record_audit(
                conn,
                "auth.logout",
                user_id=int(row["id"]) if row else None,
                actor_email=str(row["email"]) if row else "",
                ip_address=ip,
            )
            await conn.commit()

    response = JSONResponse({"ok": True})
    clear_session_cookie(response, settings)
    return response


@router.post("/api/auth/logout-all")
async def auth_logout_all(
    request: Request,
    user: UserContext = Depends(require_user),
) -> JSONResponse:
    """Revoke all sessions for the current user across every device (CSRF protected)."""
    settings = get_settings(request)
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        revoked_count = await revoke_all_user_sessions(conn, user.id)
        await record_audit(
            conn,
            "auth.logout_all",
            user_id=user.id,
            actor_email=user.email,
            ip_address=ip,
            detail={"revoked_count": revoked_count},
        )
        await conn.commit()

    response = JSONResponse({"ok": True, "revoked_count": revoked_count})
    clear_session_cookie(response, settings)
    return response


@router.post("/api/auth/device-code")
async def auth_create_device_code(
    request: Request,
    user: UserContext = Depends(require_user),
) -> JSONResponse:
    """Generate a 2-minute one-time sign-in code for standalone iOS PWAs (CSRF protected)."""
    settings = get_settings(request)
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        code, ttl = await create_device_code(conn, settings, user.id)
        await record_audit(
            conn,
            "auth.device_code.created",
            user_id=user.id,
            actor_email=user.email,
            ip_address=ip,
        )
        await conn.commit()

    return JSONResponse(
        {"code": code, "expires_in": ttl},
        headers={"Cache-Control": "no-store"},
    )


@router.post("/api/auth/device-code/redeem")
async def auth_redeem_device_code(
    request: Request,
    body: RedeemDeviceCodeRequest,
) -> JSONResponse:
    """Redeem a 2-minute one-time device code and set a session cookie."""
    settings = get_settings(request)
    if not validate_csrf_origin(request, settings):
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN,
            detail="CSRF origin validation failed.",
        )

    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        user = await redeem_device_code(conn, settings, body.code)
        if user is None:
            await record_audit(conn, "auth.device_code.failed", ip_address=ip)
            await conn.commit()
            raise HTTPException(
                status_code=status.HTTP_401_UNAUTHORIZED,
                detail="Invalid or expired device code.",
            )
        raw_token, _ = await create_session(
            conn,
            settings,
            user.id,
            user_agent=request.headers.get("user-agent", ""),
        )
        await record_audit(
            conn,
            "auth.device_code.redeemed",
            user_id=user.id,
            actor_email=user.email,
            ip_address=ip,
        )
        await conn.commit()

    response = JSONResponse(
        {"authenticated": True, "user": _user_dict(user)},
        headers={"Cache-Control": "no-store"},
    )
    set_session_cookie(response, settings, raw_token)
    return response
