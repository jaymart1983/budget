"""FastAPI dependencies for settings, database pools, session auth, CSRF, and role checks."""

from __future__ import annotations

from fastapi import Depends, HTTPException, Request, status

from budget.auth.sessions import UserContext, resolve_session, validate_csrf_origin
from budget.config import Settings
from budget.db import DatabasePools

_UNSAFE_METHODS = frozenset({"POST", "PUT", "PATCH", "DELETE"})


def get_settings(request: Request) -> Settings:
    """Return the application Settings instance from app.state."""
    return request.app.state.settings


def get_db(request: Request) -> DatabasePools:
    """Return the DatabasePools instance from app.state."""
    return request.app.state.db


async def get_optional_user(request: Request) -> UserContext | None:
    """Resolve the signed-in human user from the session cookie, or return None."""
    settings = get_settings(request)
    raw_token = request.cookies.get(settings.session_cookie_name)
    if not raw_token:
        return None
    db = get_db(request)
    async with db.connection() as conn:
        user = await resolve_session(conn, settings, raw_token)
        await conn.commit()
        return user


async def require_user(request: Request) -> UserContext:
    """Require an authenticated human session; enforce CSRF Origin/Referer on mutating requests."""
    user = await get_optional_user(request)
    if user is None:
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="Authentication required.",
        )
    if request.method.upper() in _UNSAFE_METHODS:
        settings = get_settings(request)
        if not validate_csrf_origin(request, settings):
            raise HTTPException(
                status_code=status.HTTP_403_FORBIDDEN,
                detail="CSRF origin validation failed.",
            )
    return user


async def require_admin(user: UserContext = Depends(require_user)) -> UserContext:
    """Require an authenticated admin user."""
    if user.role != "admin":
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN,
            detail="Admin privileges required.",
        )
    return user
