"""OAuth 2.1 Authorization Server routes, RFC 9728/8414 metadata, RFC 7591 registration, and settings API."""

from __future__ import annotations

import base64
import binascii
import html
from typing import Any
from urllib.parse import parse_qsl, unquote_plus, urlencode, urlsplit, urlunsplit

from fastapi import APIRouter, Depends, HTTPException, Request, Response, status
from fastapi.responses import HTMLResponse, JSONResponse, RedirectResponse
from pydantic import BaseModel, Field

from budget.auth import oauth_config as cfg
from budget.auth.crypto import constant_time_eq, hmac_hash
from budget.auth.deps import get_db, get_optional_user, get_settings, require_admin, require_user
from budget.auth.oauth_store import (
    MCP_DEVICE_LIFETIME,
    MCP_DEVICE_POLL_INTERVAL,
    VALID_CLIENT_STATUSES,
    add_oauth_client,
    approve_mcp_device_request,
    close_registration_window,
    consume_registration_slot,
    create_authorization_code,
    create_mcp_device_request,
    create_pat,
    delete_client,
    deny_mcp_device_request,
    exchange_authorization_code,
    get_mcp_device_request_by_user_code,
    get_oauth_client,
    get_registration_window,
    is_redirect_allowed,
    list_oauth_clients,
    list_pats,
    list_pending_mcp_device_requests,
    oauth_rate_limiter,
    open_registration_window,
    poll_mcp_device_token,
    record_client_redirect_uri,
    refresh_oauth_tokens,
    reset_client_secret,
    revoke_client_tokens,
    revoke_pat,
    set_client_status,
    verify_client_secret,
)
from budget.auth.sessions import UserContext, client_ip, record_audit, validate_csrf_origin
from budget.config import Settings

_AUTHORIZE_IP_LIMIT = 60
_TOKEN_CLIENT_IP_LIMIT = 30
_TOKEN_IP_LIMIT = 120
_REGISTER_IP_LIMIT = 20
_DEVICE_IP_LIMIT = 30
_RATE_WINDOW_SECONDS = 900

_NO_STORE_HEADERS = {
    "Cache-Control": "no-store",
    "Pragma": "no-cache",
}

_HTML_SECURITY_HEADERS = {
    "Cache-Control": "no-store",
    "Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'",
    "X-Frame-Options": "DENY",
}

router = APIRouter(tags=["oauth"])


def _oauth_error_json(
    error: str,
    description: str,
    status_code: int = status.HTTP_400_BAD_REQUEST,
    extra_headers: dict[str, str] | None = None,
) -> JSONResponse:
    headers = dict(_NO_STORE_HEADERS)
    if extra_headers:
        headers.update(extra_headers)
    return JSONResponse(
        {"error": error, "error_description": description},
        status_code=status_code,
        headers=headers,
    )


def _append_query_params(uri: str, params: dict[str, str]) -> str:
    parts = urlsplit(uri)
    existing = parse_qsl(parts.query, keep_blank_values=True)
    existing.extend((k, v) for k, v in params.items() if v is not None)
    return urlunsplit((parts.scheme, parts.netloc, parts.path, urlencode(existing), ""))


def _redirect_oauth_error(
    redirect_uri: str,
    error: str,
    description: str,
    state: str | None = None,
) -> RedirectResponse:
    params: dict[str, str] = {"error": error, "error_description": description}
    if state:
        params["state"] = state
    return RedirectResponse(
        url=_append_query_params(redirect_uri, params),
        status_code=status.HTTP_303_SEE_OTHER,
        headers=_NO_STORE_HEADERS,
    )


def _consent_csrf_token(
    settings: Settings,
    raw_session_token: str,
    client_id: str,
    redirect_uri: str,
    code_challenge: str,
) -> str:
    payload = f"oauth-consent:{raw_session_token}:{client_id}:{redirect_uri}:{code_challenge}"
    return hmac_hash(settings.app_session_key, payload)


def _device_csrf_token(settings: Settings, raw_session_token: str, user_code: str) -> str:
    payload = f"mcp-device-approve:{raw_session_token}:{user_code}"
    return hmac_hash(settings.app_session_key, payload)


def _render_oauth_error_page(title: str, message: str, status_code: int = 400) -> HTMLResponse:
    safe_title = html.escape(title, quote=True)
    safe_msg = html.escape(message, quote=True)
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
             max-width: 480px; width: 100%; box-shadow: 0 10px 30px rgba(0,0,0,.35); }}
    h1 {{ margin-top: 0; font-size: 1.35rem; color: #f8fafc; }}
    p {{ line-height: 1.5; color: #cbd5e1; }}
  </style>
</head>
<body>
  <main class="card">
    <h1>{safe_title}</h1>
    <p>{safe_msg}</p>
  </main>
</body>
</html>"""
    return HTMLResponse(content=body, status_code=status_code, headers=_HTML_SECURITY_HEADERS)


def _render_consent_page(
    *,
    app_name: str,
    user: UserContext,
    client_name: str,
    client_id: str,
    redirect_uri: str,
    requested_scopes: list[str],
    state: str,
    code_challenge: str,
    code_challenge_method: str,
    resource: str,
    csrf_token: str,
    error_banner: str = "",
    is_pending_client: bool = False,
) -> HTMLResponse:
    redirect_host = urlsplit(redirect_uri).netloc
    safe_app = html.escape(app_name, quote=True)
    safe_client = html.escape(client_name, quote=True)
    safe_host = html.escape(redirect_host, quote=True)
    safe_uri = html.escape(redirect_uri, quote=True)
    safe_email = html.escape(user.email, quote=True)

    scope_labels = {
        cfg.SCOPE_READ: "Read accounts, budgets, transactions, and reports (budget:read)",
        cfg.SCOPE_WRITE: "Create or update budgets, categories, transactions, and notes (budget:write)",
    }
    checked_set = set(requested_scopes) or set(cfg.ALL_SCOPES)
    checkbox_rows = []
    for scope in cfg.ALL_SCOPES:
        checked = " checked" if scope in checked_set else ""
        safe_scope = html.escape(scope, quote=True)
        safe_label = html.escape(scope_labels.get(scope, scope), quote=True)
        checkbox_rows.append(
            f'<label class="scope"><input type="checkbox" name="scopes" value="{safe_scope}"{checked}> '
            f"<span>{safe_label}</span></label>"
        )
    checkboxes_html = "\n".join(checkbox_rows)
    banner_html = f'<div class="banner">{html.escape(error_banner, quote=True)}</div>' if error_banner else ""
    pending_html = (
        '<div class="pending-note">New MCP client — clicking <strong>Approve</strong> will activate this client '
        "and issue its access keys in one click.</div>"
        if is_pending_client
        else ""
    )

    hidden_fields = {
        "csrf_token": csrf_token,
        "client_id": client_id,
        "redirect_uri": redirect_uri,
        "response_type": "code",
        "code_challenge": code_challenge,
        "code_challenge_method": code_challenge_method,
        "state": state,
        "resource": resource,
        "scope": " ".join(requested_scopes),
    }
    hidden_html = "\n".join(
        f'<input type="hidden" name="{html.escape(k, quote=True)}" value="{html.escape(v, quote=True)}">'
        for k, v in hidden_fields.items()
    )

    body = f"""<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="icon" href="/favicon.ico" sizes="any">
  <link rel="icon" type="image/svg+xml" href="/icons/icon.svg">
  <link rel="icon" type="image/png" sizes="192x192" href="/icons/icon-192.png">
  <title>Authorize {safe_client} — {safe_app}</title>
  <style>
    body {{ font-family: system-ui, -apple-system, sans-serif; background: #0f172a; color: #e2e8f0;
           display: flex; align-items: center; justify-content: center;
           min-height: 100vh; margin: 0; padding: 1rem; }}
    .card {{ background: #1e293b; border: 1px solid #334155; border-radius: 14px; padding: 1.75rem;
             max-width: 520px; width: 100%; box-shadow: 0 12px 32px rgba(0,0,0,.4); }}
    .brand {{ display: flex; align-items: center; gap: .75rem; margin-bottom: .75rem; }}
    .brand img {{ width: 40px; height: 40px; border-radius: 10px; flex-shrink: 0; }}
    h1 {{ margin: 0 0 .2rem; font-size: 1.35rem; color: #f8fafc; }}
    .sub {{ color: #94a3b8; font-size: .92rem; margin: 0 0 1.25rem; }}
    .meta {{ background: #0f172a; border: 1px solid #334155; border-radius: 8px; padding: .85rem 1rem;
             font-size: .88rem; margin-bottom: 1.25rem; word-break: break-all; }}
    .meta div {{ margin-bottom: .45rem; }}
    .meta div:last-child {{ margin-bottom: 0; }}
    .label {{ color: #94a3b8; font-weight: 600; }}
    .scope {{ display: flex; gap: .6rem; align-items: flex-start;
              margin: .65rem 0; font-size: .95rem; cursor: pointer; }}
    .scope input {{ margin-top: .25rem; }}
    .banner {{ background: #7f1d1d; border: 1px solid #ef4444; color: #fecaca; border-radius: 8px;
               padding: .7rem .9rem; margin-bottom: 1rem; font-size: .9rem; }}
    .pending-note {{ background: rgba(245, 158, 11, 0.14); border: 1px solid rgba(245, 158, 11, 0.4);
                     color: #fde68a; border-radius: 8px; padding: .7rem .9rem; margin-bottom: 1rem; font-size: .88rem; }}
    .actions {{ display: flex; gap: .75rem; margin-top: 1.5rem; }}
    button {{ flex: 1; padding: .75rem 1rem; border-radius: 8px; border: none; font-size: .95rem;
              font-weight: 600; cursor: pointer; }}
    .approve {{ background: #10b981; color: #052e16; }}
    .deny {{ background: #334155; color: #e2e8f0; }}
  </style>
</head>
<body>
  <main class="card">
    <div class="brand">
      <img src="/icons/icon-192.png" alt="{safe_app}" width="40" height="40">
      <div>
        <h1>Authorize {safe_client}</h1>
      </div>
    </div>
    <p class="sub">Connect to <strong>{safe_app}</strong> as <strong>{safe_email}</strong></p>
    {banner_html}
    {pending_html}
    <section class="meta">
      <div><span class="label">Application:</span> {safe_client}</div>
      <div><span class="label">Host receiving code:</span> {safe_host}</div>
      <div><span class="label">Redirect URI:</span> <code>{safe_uri}</code></div>
    </section>
    <form method="post" action="/authorize">
      {hidden_html}
      <fieldset style="border:none; padding:0; margin:0;">
        <legend class="label" style="margin-bottom:.5rem;">Permissions to grant:</legend>
        {checkboxes_html}
      </fieldset>
      <div class="actions">
        <button type="submit" name="decision" value="deny" class="deny">Deny</button>
        <button type="submit" name="decision" value="approve" class="approve">Approve</button>
      </div>
    </form>
  </main>
</body>
</html>"""
    return HTMLResponse(content=body, status_code=status.HTTP_200_OK, headers=_HTML_SECURITY_HEADERS)


def _extract_basic_credentials(request: Request) -> tuple[str | None, str | None, bool]:
    """Parse HTTP Basic Authorization header per RFC 6749 Section 2.3.1.

    Returns (client_id, client_secret, used_basic). Raises ValueError on malformed header.
    """
    auth_header = request.headers.get("authorization", "").strip()
    if not auth_header:
        return None, None, False
    parts = auth_header.split(None, 1)
    if len(parts) != 2 or parts[0].lower() != "basic":
        return None, None, False
    try:
        decoded = base64.b64decode(parts[1].strip(), validate=True).decode("utf-8")
    except (binascii.Error, UnicodeDecodeError) as exc:
        raise ValueError("Invalid Basic authorization encoding.") from exc
    if ":" not in decoded:
        raise ValueError("Malformed Basic credentials.")
    raw_id, raw_secret = decoded.split(":", 1)
    return unquote_plus(raw_id), unquote_plus(raw_secret), True


# ---------------------------------------------------------------------------
# RFC 9728 & RFC 8414 Metadata
# ---------------------------------------------------------------------------


@router.get("/.well-known/oauth-protected-resource")
@router.get("/.well-known/oauth-protected-resource/mcp")
async def oauth_protected_resource_metadata(request: Request) -> JSONResponse:
    """RFC 9728 Protected Resource Metadata for /mcp."""
    settings = get_settings(request)
    origin = settings.app_public_origin
    iss = cfg.issuer(origin)
    return JSONResponse(
        {
            "resource": cfg.resource_url(origin),
            "authorization_servers": [iss],
            "bearer_methods_supported": ["header"],
            "scopes_supported": list(cfg.ALL_SCOPES),
            "resource_name": settings.app_name,
            "resource_documentation": f"{iss}/",
            "logo_uri": f"{iss}/icons/icon-512.png",
        },
        headers=_NO_STORE_HEADERS,
    )


@router.get("/.well-known/oauth-authorization-server")
async def oauth_authorization_server_metadata(request: Request) -> JSONResponse:
    """RFC 8414 Authorization Server Metadata (includes registration_endpoint only when window is open)."""
    settings = get_settings(request)
    db = get_db(request)
    async with db.connection() as conn:
        window = await get_registration_window(conn)

    iss = cfg.issuer(settings.app_public_origin)
    metadata: dict[str, Any] = {
        "issuer": iss,
        "authorization_endpoint": f"{iss}/authorize",
        "token_endpoint": f"{iss}/token",
        "device_authorization_endpoint": f"{iss}/mcp/device",
        "response_types_supported": ["code"],
        "grant_types_supported": [
            "authorization_code",
            "refresh_token",
            "urn:ietf:params:oauth:grant-type:device_code",
        ],
        "token_endpoint_auth_methods_supported": [
            "client_secret_basic",
            "client_secret_post",
            "none",
        ],
        "code_challenge_methods_supported": ["S256"],
        "scopes_supported": list(cfg.ALL_SCOPES),
        "client_id_metadata_document_supported": True,
    }
    if window["is_open"]:
        metadata["registration_endpoint"] = f"{iss}/register"

    return JSONResponse(metadata, headers=_NO_STORE_HEADERS)


# ---------------------------------------------------------------------------
# OAuth 2.1 /authorize (GET consent screen, POST approval/denial)
# ---------------------------------------------------------------------------


async def _validate_authorize_request(
    conn: Any,
    settings: Settings,
    *,
    user: UserContext,
    client_id: str,
    redirect_uri: str,
    response_type: str,
    code_challenge: str,
    code_challenge_method: str,
    state: str,
    scope_raw: str,
    resource_raw: str,
) -> tuple[dict[str, Any] | None, str | None, list[str], str, HTMLResponse | RedirectResponse | None]:
    """Validate OAuth 2.1 /authorize parameters.

    Returns (client_row, redirect_match_kind, scopes, normalized_resource, error_response).
    """
    if not client_id:
        return None, None, [], "", _render_oauth_error_page("Invalid request", "Missing client_id.")

    client_row = await get_oauth_client(conn, client_id)
    if client_row is None:
        return (
            None,
            None,
            [],
            "",
            _render_oauth_error_page("Unknown client", "This OAuth client is not registered."),
        )
    client_status = str(client_row["status"])
    if client_status == "pending":
        if user.role != "admin":
            return (
                None,
                None,
                [],
                "",
                _render_oauth_error_page(
                    "Admin approval required",
                    "This new MCP client is waiting for admin approval. An admin can approve it in 1 click on this screen or in Settings.",
                    status_code=status.HTTP_403_FORBIDDEN,
                ),
            )
    elif client_status != "active":
        return (
            None,
            None,
            [],
            "",
            _render_oauth_error_page(
                "Client not active",
                (
                    f"This OAuth client is currently {client_status}. "
                    "An admin must enable it in Settings."
                ),
                status_code=status.HTTP_403_FORBIDDEN,
            ),
        )

    if not redirect_uri:
        return None, None, [], "", _render_oauth_error_page("Invalid redirect URI", "Missing redirect_uri.")

    match_kind = is_redirect_allowed(client_row, redirect_uri)
    if match_kind is None:
        return (
            None,
            None,
            [],
            "",
            _render_oauth_error_page(
                "Invalid redirect URI",
                "The requested redirect_uri is not allowed for this OAuth client.",
            ),
        )

    if len(state) > cfg.MAX_STATE_LENGTH:
        return (
            None,
            None,
            [],
            "",
            _redirect_oauth_error(redirect_uri, "invalid_request", "state exceeds maximum length."),
        )

    if response_type != "code":
        return (
            None,
            None,
            [],
            "",
            _redirect_oauth_error(
                redirect_uri,
                "unsupported_response_type",
                "Only response_type=code is supported.",
                state=state,
            ),
        )

    if code_challenge_method != "S256" or not (43 <= len(code_challenge) <= 128):
        return (
            None,
            None,
            [],
            "",
            _redirect_oauth_error(
                redirect_uri,
                "invalid_request",
                "PKCE S256 code_challenge is required.",
                state=state,
            ),
        )

    canonical_resource = cfg.resource_url(settings.app_public_origin)
    if resource_raw.strip():
        if cfg.normalize_resource(resource_raw) != cfg.normalize_resource(canonical_resource):
            return (
                None,
                None,
                [],
                "",
                _redirect_oauth_error(
                    redirect_uri,
                    "invalid_target",
                    "Requested resource does not match this MCP server.",
                    state=state,
                ),
            )
        target_resource = cfg.normalize_resource(resource_raw)
    else:
        target_resource = canonical_resource

    parsed_scopes, unknown_scopes = cfg.parse_scopes(scope_raw)
    if unknown_scopes:
        return (
            None,
            None,
            [],
            "",
            _redirect_oauth_error(
                redirect_uri,
                "invalid_scope",
                f"Unsupported scope(s): {' '.join(unknown_scopes)}",
                state=state,
            ),
        )
    effective_scopes = parsed_scopes or list(cfg.ALL_SCOPES)
    return client_row, match_kind, effective_scopes, target_resource, None


@router.get("/authorize", response_model=None)
async def oauth_authorize_get(request: Request) -> Response:
    """Render the OAuth 2.1 human consent screen, or redirect to Google sign-in if unauthenticated."""
    settings = get_settings(request)
    ip = client_ip(request)
    if not oauth_rate_limiter.allow(
        f"authorize:{ip}", limit=_AUTHORIZE_IP_LIMIT, window_seconds=_RATE_WINDOW_SECONDS
    ):
        return _render_oauth_error_page(
            "Too many requests",
            "Rate limit exceeded. Please wait and try again.",
            status_code=status.HTTP_429_TOO_MANY_REQUESTS,
        )

    user = await get_optional_user(request)
    if user is None:
        full_next = request.url.path + (f"?{request.url.query}" if request.url.query else "")
        return RedirectResponse(
            url=f"/auth/google/start?{urlencode({'next': full_next})}",
            status_code=status.HTTP_302_FOUND,
            headers=_NO_STORE_HEADERS,
        )

    q = request.query_params
    client_id = q.get("client_id", "").strip()
    redirect_uri = q.get("redirect_uri", "").strip()
    response_type = q.get("response_type", "").strip()
    code_challenge = q.get("code_challenge", "").strip()
    code_challenge_method = q.get("code_challenge_method", "").strip()
    state = q.get("state", "")
    scope_raw = q.get("scope", "")
    resource_raw = q.get("resource", "")

    db = get_db(request)
    async with db.connection() as conn:
        client_row, _match_kind, scopes, resource, err_resp = await _validate_authorize_request(
            conn,
            settings,
            user=user,
            client_id=client_id,
            redirect_uri=redirect_uri,
            response_type=response_type,
            code_challenge=code_challenge,
            code_challenge_method=code_challenge_method,
            state=state,
            scope_raw=scope_raw,
            resource_raw=resource_raw,
        )
        await conn.commit()

    if err_resp is not None or client_row is None:
        return err_resp or _render_oauth_error_page("Invalid request", "Unable to authorize request.")

    raw_session = request.cookies.get(settings.session_cookie_name, "")
    csrf_token = _consent_csrf_token(settings, raw_session, client_id, redirect_uri, code_challenge)

    return _render_consent_page(
        app_name=settings.app_name,
        user=user,
        client_name=str(client_row["client_name"]),
        client_id=client_id,
        redirect_uri=redirect_uri,
        requested_scopes=scopes,
        state=state,
        code_challenge=code_challenge,
        code_challenge_method=code_challenge_method,
        resource=resource,
        csrf_token=csrf_token,
        is_pending_client=(str(client_row["status"]) == "pending"),
    )


@router.post("/authorize", response_model=None)
async def oauth_authorize_post(request: Request) -> Response:
    """Process human OAuth 2.1 consent approval or denial and issue an authorization code."""
    settings = get_settings(request)
    ip = client_ip(request)
    if not oauth_rate_limiter.allow(
        f"authorize:{ip}", limit=_AUTHORIZE_IP_LIMIT, window_seconds=_RATE_WINDOW_SECONDS
    ):
        return _render_oauth_error_page(
            "Too many requests",
            "Rate limit exceeded. Please wait and try again.",
            status_code=status.HTTP_429_TOO_MANY_REQUESTS,
        )

    user = await get_optional_user(request)
    if user is None:
        return RedirectResponse(
            url="/auth/google/start?next=/",
            status_code=status.HTTP_303_SEE_OTHER,
            headers=_NO_STORE_HEADERS,
        )

    if not validate_csrf_origin(request, settings):
        return _render_oauth_error_page(
            "Forbidden",
            "Origin verification failed.",
            status_code=status.HTTP_403_FORBIDDEN,
        )

    form = await request.form()
    client_id = str(form.get("client_id") or "").strip()
    redirect_uri = str(form.get("redirect_uri") or "").strip()
    response_type = str(form.get("response_type") or "").strip()
    code_challenge = str(form.get("code_challenge") or "").strip()
    code_challenge_method = str(form.get("code_challenge_method") or "").strip()
    state = str(form.get("state") or "")
    scope_raw = str(form.get("scope") or "")
    resource_raw = str(form.get("resource") or "")
    decision = str(form.get("decision") or "").strip().lower()
    presented_csrf = str(form.get("csrf_token") or "")

    raw_session = request.cookies.get(settings.session_cookie_name, "")
    expected_csrf = _consent_csrf_token(settings, raw_session, client_id, redirect_uri, code_challenge)
    if not presented_csrf or not constant_time_eq(presented_csrf, expected_csrf):
        return _render_oauth_error_page(
            "Forbidden",
            "Invalid consent form CSRF token. Please reload the authorization page.",
            status_code=status.HTTP_403_FORBIDDEN,
        )

    db = get_db(request)
    async with db.connection() as conn:
        client_row, match_kind, requested_scopes, resource, err_resp = await _validate_authorize_request(
            conn,
            settings,
            user=user,
            client_id=client_id,
            redirect_uri=redirect_uri,
            response_type=response_type,
            code_challenge=code_challenge,
            code_challenge_method=code_challenge_method,
            state=state,
            scope_raw=scope_raw,
            resource_raw=resource_raw,
        )
        if err_resp is not None or client_row is None:
            await conn.commit()
            return err_resp or _render_oauth_error_page("Invalid request", "Unable to authorize request.")

        was_pending = str(client_row["status"]) == "pending"

        if decision != "approve":
            if was_pending and user.role == "admin":
                await set_client_status(conn, client_id, "disabled")
            await record_audit(
                conn,
                "oauth.authorize.denied",
                user_id=user.id,
                actor_email=user.email,
                client_id=client_id,
                ip_address=ip,
            )
            await conn.commit()
            return _redirect_oauth_error(
                redirect_uri,
                "access_denied",
                "The user denied the authorization request.",
                state=state,
            )

        selected_raw = [str(v) for v in form.getlist("scopes")]
        selected_scopes = [s for s in cfg.ALL_SCOPES if s in set(selected_raw)]
        if not selected_scopes:
            await conn.commit()
            return _render_consent_page(
                app_name=settings.app_name,
                user=user,
                client_name=str(client_row["client_name"]),
                client_id=client_id,
                redirect_uri=redirect_uri,
                requested_scopes=requested_scopes,
                state=state,
                code_challenge=code_challenge,
                code_challenge_method=code_challenge_method,
                resource=resource,
                csrf_token=expected_csrf,
                error_banner="Select at least one permission to approve access.",
                is_pending_client=was_pending,
            )

        if was_pending and user.role == "admin":
            await set_client_status(conn, client_id, "active")

        if match_kind == "new":
            await record_client_redirect_uri(conn, client_id, redirect_uri)

        raw_code = await create_authorization_code(
            conn,
            settings,
            client_id=client_id,
            user_id=user.id,
            redirect_uri=redirect_uri,
            scopes=selected_scopes,
            resource=resource,
            code_challenge=code_challenge,
            code_challenge_method=code_challenge_method,
        )
        await record_audit(
            conn,
            "oauth.authorize.approved",
            user_id=user.id,
            actor_email=user.email,
            client_id=client_id,
            ip_address=ip,
            detail={"scopes": selected_scopes, "redirect_uri": redirect_uri, "activated_pending": was_pending},
        )
        await conn.commit()

    params: dict[str, str] = {"code": raw_code}
    if state:
        params["state"] = state
    return RedirectResponse(
        url=_append_query_params(redirect_uri, params),
        status_code=status.HTTP_303_SEE_OTHER,
        headers=_NO_STORE_HEADERS,
    )


# ---------------------------------------------------------------------------
# OAuth 2.1 /token (authorization_code + refresh_token)
# ---------------------------------------------------------------------------


@router.post("/token")
async def oauth_token(request: Request) -> JSONResponse:
    """OAuth 2.1 token endpoint supporting authorization_code (PKCE S256) and refresh_token."""
    settings = get_settings(request)
    ip = client_ip(request)
    if oauth_rate_limiter.is_limited(
        f"token_ip:{ip}", limit=_TOKEN_IP_LIMIT, window_seconds=_RATE_WINDOW_SECONDS
    ):
        return _oauth_error_json(
            "temporarily_unavailable",
            "Too many token requests.",
            status_code=status.HTTP_429_TOO_MANY_REQUESTS,
            extra_headers={"Retry-After": str(_RATE_WINDOW_SECONDS)},
        )

    try:
        basic_id, basic_secret, used_basic = _extract_basic_credentials(request)
    except ValueError as exc:
        oauth_rate_limiter.record(f"token_ip:{ip}", window_seconds=_RATE_WINDOW_SECONDS)
        return _oauth_error_json(
            "invalid_client",
            str(exc),
            status_code=status.HTTP_401_UNAUTHORIZED,
            extra_headers={"WWW-Authenticate": 'Basic realm="oauth"'},
        )

    form = await request.form()
    grant_type = str(form.get("grant_type") or "").strip()

    if grant_type == "urn:ietf:params:oauth:grant-type:device_code":
        raw_device_code = str(form.get("device_code") or "").strip()
        db = get_db(request)
        async with db.connection() as conn:
            token_resp, err = await poll_mcp_device_token(
                conn, settings, raw_device_code=raw_device_code
            )
            await conn.commit()
        if err is not None or token_resp is None:
            return _oauth_error_json(
                err or "authorization_pending",
                "Waiting for user approval or device code invalid.",
            )
        return JSONResponse(token_resp, status_code=status.HTTP_200_OK, headers=_NO_STORE_HEADERS)

    form_client_id = str(form.get("client_id") or "").strip()
    form_client_secret = str(form.get("client_secret") or "")

    if used_basic and form_client_secret:
        return _oauth_error_json(
            "invalid_request",
            "Client credentials must not be sent in both Authorization header and form body.",
        )

    client_id = basic_id if used_basic else form_client_id
    if used_basic and form_client_id and form_client_id != basic_id:
        return _oauth_error_json("invalid_request", "Conflicting client_id values.")
    client_secret = basic_secret if used_basic else form_client_secret

    if not client_id:
        oauth_rate_limiter.record(f"token_ip:{ip}", window_seconds=_RATE_WINDOW_SECONDS)
        return _oauth_error_json("invalid_client", "Missing client_id.", status.HTTP_401_UNAUTHORIZED)

    client_ip_key = f"token_client:{client_id}:{ip}"
    if oauth_rate_limiter.is_limited(
        client_ip_key, limit=_TOKEN_CLIENT_IP_LIMIT, window_seconds=_RATE_WINDOW_SECONDS
    ):
        return _oauth_error_json(
            "temporarily_unavailable",
            "Too many failed token attempts for this client.",
            status_code=status.HTTP_429_TOO_MANY_REQUESTS,
            extra_headers={"Retry-After": str(_RATE_WINDOW_SECONDS)},
        )

    db = get_db(request)
    async with db.connection() as conn:
        client_row = await get_oauth_client(conn, client_id)
        if client_row is None or client_row["status"] != "active":
            oauth_rate_limiter.record(f"token_ip:{ip}", window_seconds=_RATE_WINDOW_SECONDS)
            oauth_rate_limiter.record(client_ip_key, window_seconds=_RATE_WINDOW_SECONDS)
            await record_audit(
                conn,
                "oauth.token.invalid_client",
                client_id=client_id,
                ip_address=ip,
            )
            await conn.commit()
            return _oauth_error_json(
                "invalid_client",
                "Unknown or inactive OAuth client.",
                status_code=status.HTTP_401_UNAUTHORIZED,
                extra_headers={"WWW-Authenticate": 'Basic realm="oauth"'} if used_basic else None,
            )

        is_confidential = client_row.get("secret_hash") is not None
        if is_confidential and not verify_client_secret(settings, client_row, client_secret or ""):
            oauth_rate_limiter.record(f"token_ip:{ip}", window_seconds=_RATE_WINDOW_SECONDS)
            oauth_rate_limiter.record(client_ip_key, window_seconds=_RATE_WINDOW_SECONDS)
            await record_audit(
                conn,
                "oauth.token.bad_secret",
                client_id=client_id,
                ip_address=ip,
            )
            await conn.commit()
            return _oauth_error_json(
                "invalid_client",
                "Client authentication failed.",
                status_code=status.HTTP_401_UNAUTHORIZED,
                extra_headers={"WWW-Authenticate": 'Basic realm="oauth"'} if used_basic else None,
            )

        resource_param = str(form.get("resource") or "").strip() or None

        if grant_type == "authorization_code":
            code = str(form.get("code") or "").strip()
            redirect_uri = str(form.get("redirect_uri") or "").strip()
            code_verifier = str(form.get("code_verifier") or "").strip()
            tokens, err = await exchange_authorization_code(
                conn,
                settings,
                raw_code=code,
                client_id=client_id,
                redirect_uri=redirect_uri,
                code_verifier=code_verifier,
                resource=resource_param,
            )
            if err is not None or tokens is None:
                oauth_rate_limiter.record(f"token_ip:{ip}", window_seconds=_RATE_WINDOW_SECONDS)
                oauth_rate_limiter.record(client_ip_key, window_seconds=_RATE_WINDOW_SECONDS)
                await record_audit(
                    conn,
                    "oauth.token.exchange_failed",
                    client_id=client_id,
                    ip_address=ip,
                    detail={"error": err or "invalid_grant"},
                )
                await conn.commit()
                return _oauth_error_json(
                    err or "invalid_grant",
                    "Authorization code is invalid, expired, already used, or PKCE verification failed.",
                )

            await record_audit(
                conn,
                "oauth.token.issued",
                client_id=client_id,
                ip_address=ip,
                detail={"grant_type": "authorization_code", "scope": tokens["scope"]},
            )
            await conn.commit()
            return JSONResponse(tokens, status_code=status.HTTP_200_OK, headers=_NO_STORE_HEADERS)

        if grant_type == "refresh_token":
            refresh_token = str(form.get("refresh_token") or "").strip()
            scope_param = str(form.get("scope") or "").strip() or None
            tokens, err = await refresh_oauth_tokens(
                conn,
                settings,
                raw_refresh_token=refresh_token,
                client_row=client_row,
                requested_scope=scope_param,
                resource=resource_param,
            )
            if err is not None or tokens is None:
                oauth_rate_limiter.record(f"token_ip:{ip}", window_seconds=_RATE_WINDOW_SECONDS)
                oauth_rate_limiter.record(client_ip_key, window_seconds=_RATE_WINDOW_SECONDS)
                await record_audit(
                    conn,
                    "oauth.token.refresh_failed",
                    client_id=client_id,
                    ip_address=ip,
                    detail={"error": err or "invalid_grant"},
                )
                await conn.commit()
                return _oauth_error_json(
                    err or "invalid_grant",
                    "Refresh token is invalid, expired, or revoked.",
                )

            await record_audit(
                conn,
                "oauth.token.refreshed",
                client_id=client_id,
                ip_address=ip,
                detail={"grant_type": "refresh_token", "scope": tokens["scope"]},
            )
            await conn.commit()
            return JSONResponse(tokens, status_code=status.HTTP_200_OK, headers=_NO_STORE_HEADERS)

        await conn.commit()
        return _oauth_error_json(
            "unsupported_grant_type",
            "Only authorization_code and refresh_token grant types are supported.",
        )


# ---------------------------------------------------------------------------
# RFC 7591 Dynamic Client Registration (strictly admin-window gated)
# ---------------------------------------------------------------------------


@router.post("/register")
async def oauth_dynamic_register(request: Request) -> JSONResponse:
    """RFC 7591 Dynamic Client Registration, allowed only while the admin window is open."""
    settings = get_settings(request)
    ip = client_ip(request)
    if not oauth_rate_limiter.allow(
        f"register:{ip}", limit=_REGISTER_IP_LIMIT, window_seconds=_RATE_WINDOW_SECONDS
    ):
        return _oauth_error_json(
            "temporarily_unavailable",
            "Too many registration requests.",
            status_code=status.HTTP_429_TOO_MANY_REQUESTS,
            extra_headers={"Retry-After": str(_RATE_WINDOW_SECONDS)},
        )

    db = get_db(request)
    async with db.connection() as conn:
        window = await get_registration_window(conn)
        if not window["is_open"]:
            return _oauth_error_json(
                "registration_closed",
                "Dynamic client registration is closed.",
                status_code=status.HTTP_403_FORBIDDEN,
            )

        try:
            body = await request.json()
        except ValueError:
            return _oauth_error_json("invalid_client_metadata", "Request body must be valid JSON.")
        if not isinstance(body, dict):
            return _oauth_error_json("invalid_client_metadata", "Request body must be a JSON object.")

        client_name = str(body.get("client_name") or "").strip() or "Registered MCP Client"
        redirect_uris = body.get("redirect_uris")
        if not isinstance(redirect_uris, list) or not redirect_uris:
            return _oauth_error_json(
                "invalid_redirect_uri",
                "redirect_uris must be a non-empty list of valid URIs.",
            )
        if not all(isinstance(u, str) for u in redirect_uris):
            return _oauth_error_json("invalid_redirect_uri", "All redirect_uris must be strings.")

        auth_method = str(body.get("token_endpoint_auth_method") or "client_secret_basic").strip()
        if auth_method not in ("none", "client_secret_basic", "client_secret_post"):
            return _oauth_error_json(
                "invalid_client_metadata",
                "Unsupported token_endpoint_auth_method.",
            )
        confidential = auth_method != "none"

        if not await consume_registration_slot(conn):
            await conn.commit()
            return _oauth_error_json(
                "registration_closed",
                "Dynamic client registration window is closed or full.",
                status_code=status.HTTP_403_FORBIDDEN,
            )

        try:
            client_meta, raw_secret = await add_oauth_client(
                conn,
                settings,
                client_name=client_name[: cfg.MAX_CLIENT_NAME_LENGTH],
                redirect_uris=redirect_uris,
                created_by=None,
                status="pending",
                confidential=confidential,
            )
        except ValueError as exc:
            await conn.rollback()
            return _oauth_error_json("invalid_client_metadata", str(exc))

        await record_audit(
            conn,
            "oauth.client.registered",
            client_id=client_meta["client_id"],
            ip_address=ip,
            detail={"client_name": client_meta["client_name"], "status": "pending"},
        )
        await conn.commit()

    resp_payload: dict[str, Any] = {
        "client_id": client_meta["client_id"],
        "client_name": client_meta["client_name"],
        "redirect_uris": client_meta["redirect_uris"],
        "token_endpoint_auth_method": auth_method,
        "grant_types": ["authorization_code", "refresh_token"],
        "response_types": ["code"],
        "status": client_meta["status"],
    }
    if raw_secret is not None:
        resp_payload["client_secret"] = raw_secret
        resp_payload["client_secret_expires_at"] = 0

    return JSONResponse(resp_payload, status_code=status.HTTP_201_CREATED, headers=_NO_STORE_HEADERS)


# ---------------------------------------------------------------------------
# Settings API: OAuth Clients (Admin only) & PATs (Authenticated user)
# ---------------------------------------------------------------------------


class CreateOAuthClientRequest(BaseModel):
    client_name: str = Field(min_length=1, max_length=cfg.MAX_CLIENT_NAME_LENGTH)
    redirect_uris: list[str] = Field(default_factory=list, max_length=cfg.MAX_REDIRECT_URIS)
    confidential: bool = True


class UpdateClientStatusRequest(BaseModel):
    status: str = Field(pattern="^(active|pending|disabled)$")


class RegisterWindowRequest(BaseModel):
    action: str = Field(default="open", pattern="^(open|close)$")
    minutes: int = Field(default=cfg.REGISTER_DEFAULT_MINUTES, ge=1, le=cfg.REGISTER_MAX_MINUTES)
    max_clients: int = Field(default=1, ge=1, le=5)


class CreatePatRequest(BaseModel):
    name: str = Field(min_length=1, max_length=cfg.MAX_CLIENT_NAME_LENGTH)
    scopes: list[str] = Field(default_factory=lambda: [cfg.SCOPE_READ])
    expires_days: int | None = Field(default=None, ge=1, le=365)


@router.get("/api/settings/oauth-clients")
async def settings_list_oauth_clients(
    request: Request,
    _admin: UserContext = Depends(require_admin),
) -> JSONResponse:
    """List all non-deleted OAuth clients and the current registration window state."""
    db = get_db(request)
    async with db.connection() as conn:
        clients = await list_oauth_clients(conn)
        window = await get_registration_window(conn)
    return JSONResponse(
        {"clients": clients, "registration_window": window},
        headers=_NO_STORE_HEADERS,
    )


@router.post("/api/settings/oauth-clients", status_code=status.HTTP_201_CREATED)
async def settings_create_oauth_client(
    request: Request,
    body: CreateOAuthClientRequest,
    admin: UserContext = Depends(require_admin),
) -> JSONResponse:
    """Create a new active OAuth 2.1 client (confidential by default, for Gemini/custom apps)."""
    settings = get_settings(request)
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        try:
            client_meta, raw_secret = await add_oauth_client(
                conn,
                settings,
                client_name=body.client_name,
                redirect_uris=body.redirect_uris,
                created_by=admin.id,
                status="active",
                confidential=body.confidential,
            )
        except ValueError as exc:
            raise HTTPException(status_code=status.HTTP_400_BAD_REQUEST, detail=str(exc)) from exc

        await record_audit(
            conn,
            "oauth.client.created",
            user_id=admin.id,
            actor_email=admin.email,
            client_id=client_meta["client_id"],
            ip_address=ip,
            detail={"client_name": client_meta["client_name"], "confidential": body.confidential},
        )
        await conn.commit()

    return JSONResponse(
        {"client": client_meta, "client_id": client_meta["client_id"], "client_secret": raw_secret},
        status_code=status.HTTP_201_CREATED,
        headers=_NO_STORE_HEADERS,
    )


@router.post("/api/settings/oauth-clients/{client_id:path}/reset-secret")
async def settings_reset_client_secret(
    client_id: str,
    request: Request,
    admin: UserContext = Depends(require_admin),
) -> JSONResponse:
    """Rotate the client_secret for a confidential OAuth client."""
    settings = get_settings(request)
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        new_secret = await reset_client_secret(conn, settings, client_id)
        if new_secret is None:
            raise HTTPException(
                status_code=status.HTTP_404_NOT_FOUND,
                detail="Confidential OAuth client not found.",
            )
        await record_audit(
            conn,
            "oauth.client.secret_reset",
            user_id=admin.id,
            actor_email=admin.email,
            client_id=client_id,
            ip_address=ip,
        )
        await conn.commit()

    return JSONResponse(
        {"client_id": client_id, "client_secret": new_secret},
        headers=_NO_STORE_HEADERS,
    )


@router.post("/api/settings/oauth-clients/{client_id:path}/revoke")
async def settings_revoke_client_tokens(
    client_id: str,
    request: Request,
    admin: UserContext = Depends(require_admin),
) -> JSONResponse:
    """Revoke all active OAuth tokens issued to client_id."""
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        client_row = await get_oauth_client(conn, client_id)
        if client_row is None:
            raise HTTPException(status_code=status.HTTP_404_NOT_FOUND, detail="OAuth client not found.")
        revoked_count = await revoke_client_tokens(conn, client_id)
        await record_audit(
            conn,
            "oauth.client.tokens_revoked",
            user_id=admin.id,
            actor_email=admin.email,
            client_id=client_id,
            ip_address=ip,
            detail={"revoked_count": revoked_count},
        )
        await conn.commit()

    return JSONResponse(
        {"client_id": client_id, "revoked_count": revoked_count},
        headers=_NO_STORE_HEADERS,
    )


@router.post("/api/settings/oauth-clients/{client_id:path}/status")
async def settings_set_client_status(
    client_id: str,
    body: UpdateClientStatusRequest,
    request: Request,
    admin: UserContext = Depends(require_admin),
) -> JSONResponse:
    """Approve (active), hold (pending), or disable an OAuth client."""
    if body.status not in VALID_CLIENT_STATUSES:
        raise HTTPException(status_code=status.HTTP_400_BAD_REQUEST, detail="Invalid status.")
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        updated = await set_client_status(conn, client_id, body.status)
        if updated is None:
            raise HTTPException(status_code=status.HTTP_404_NOT_FOUND, detail="OAuth client not found.")
        await record_audit(
            conn,
            "oauth.client.status_changed",
            user_id=admin.id,
            actor_email=admin.email,
            client_id=client_id,
            ip_address=ip,
            detail={"status": body.status},
        )
        await conn.commit()

    return JSONResponse({"client": updated}, headers=_NO_STORE_HEADERS)


@router.delete("/api/settings/oauth-clients/{client_id:path}")
async def settings_delete_client(
    client_id: str,
    request: Request,
    admin: UserContext = Depends(require_admin),
) -> JSONResponse:
    """Soft-delete an OAuth client and revoke all its tokens."""
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        deleted = await delete_client(conn, client_id)
        if not deleted:
            raise HTTPException(status_code=status.HTTP_404_NOT_FOUND, detail="OAuth client not found.")
        await record_audit(
            conn,
            "oauth.client.deleted",
            user_id=admin.id,
            actor_email=admin.email,
            client_id=client_id,
            ip_address=ip,
        )
        await conn.commit()

    return JSONResponse({"ok": True, "client_id": client_id}, headers=_NO_STORE_HEADERS)


@router.post("/api/settings/oauth-register-window")
async def settings_oauth_register_window(
    body: RegisterWindowRequest,
    request: Request,
    admin: UserContext = Depends(require_admin),
) -> JSONResponse:
    """Open (up to 15 minutes) or close the dynamic OAuth client registration window."""
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        if body.action == "close":
            window = await close_registration_window(conn)
            event = "oauth.register_window.closed"
        else:
            try:
                window = await open_registration_window(
                    conn,
                    admin.id,
                    minutes=body.minutes,
                    max_clients=body.max_clients,
                )
            except ValueError as exc:
                raise HTTPException(status_code=status.HTTP_400_BAD_REQUEST, detail=str(exc)) from exc
            event = "oauth.register_window.opened"
        await record_audit(
            conn,
            event,
            user_id=admin.id,
            actor_email=admin.email,
            ip_address=ip,
            detail={"action": body.action, "minutes": body.minutes, "max_clients": body.max_clients},
        )
        await conn.commit()

    return JSONResponse({"registration_window": window}, headers=_NO_STORE_HEADERS)


@router.get("/api/settings/pats")
async def settings_list_pats(
    request: Request,
    user: UserContext = Depends(require_user),
) -> JSONResponse:
    """List the authenticated user's active Personal Access Tokens."""
    db = get_db(request)
    async with db.connection() as conn:
        pats = await list_pats(conn, user.id)
    return JSONResponse({"pats": pats}, headers=_NO_STORE_HEADERS)


@router.post("/api/settings/pats", status_code=status.HTTP_201_CREATED)
async def settings_create_pat(
    body: CreatePatRequest,
    request: Request,
    user: UserContext = Depends(require_user),
) -> JSONResponse:
    """Create a scoped Personal Access Token for the authenticated user (one-time token reveal)."""
    settings = get_settings(request)
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        try:
            pat_meta, raw_token = await create_pat(
                conn,
                settings,
                user_id=user.id,
                name=body.name,
                scopes=body.scopes,
                expires_days=body.expires_days,
            )
        except ValueError as exc:
            raise HTTPException(status_code=status.HTTP_400_BAD_REQUEST, detail=str(exc)) from exc

        await record_audit(
            conn,
            "pat.created",
            user_id=user.id,
            actor_email=user.email,
            client_id=f"pat:{pat_meta['id']}",
            ip_address=ip,
            detail={"name": pat_meta["name"], "scopes": pat_meta["scopes"]},
        )
        await conn.commit()

    return JSONResponse(
        {"pat": pat_meta, "record": pat_meta, "token": raw_token},
        status_code=status.HTTP_201_CREATED,
        headers=_NO_STORE_HEADERS,
    )


@router.delete("/api/settings/pats/{pat_id}")
async def settings_revoke_pat(
    pat_id: int,
    request: Request,
    user: UserContext = Depends(require_user),
) -> JSONResponse:
    """Revoke one of the authenticated user's Personal Access Tokens."""
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        revoked = await revoke_pat(conn, user.id, pat_id)
        if not revoked:
            raise HTTPException(status_code=status.HTTP_404_NOT_FOUND, detail="PAT not found.")
        await record_audit(
            conn,
            "pat.revoked",
            user_id=user.id,
            actor_email=user.email,
            client_id=f"pat:{pat_id}",
            ip_address=ip,
        )
        await conn.commit()

    return JSONResponse({"ok": True, "id": pat_id}, headers=_NO_STORE_HEADERS)


# ---------------------------------------------------------------------------
# RFC 8628 1-Click MCP Device Approval Flow (/mcp/device, /mcp/approve, /mcp/device/token)
# ---------------------------------------------------------------------------


def _render_device_approve_page(
    *,
    app_name: str,
    user: UserContext,
    device_req: dict[str, Any] | None,
    pending_list: list[dict[str, Any]],
    csrf_token: str = "",
    error_banner: str = "",
    success_banner: str = "",
    minted_prefix: str = "",
) -> HTMLResponse:
    safe_app = html.escape(app_name, quote=True)
    safe_email = html.escape(user.email, quote=True)
    err_html = f'<div class="banner err">{html.escape(error_banner, quote=True)}</div>' if error_banner else ""
    ok_html = f'<div class="banner ok">{html.escape(success_banner, quote=True)}</div>' if success_banner else ""

    if success_banner:
        prefix_line = (
            f'<div class="meta"><div><span class="label">Minted Key Prefix:</span> <code>{html.escape(minted_prefix, quote=True)}…</code></div>'
            f'<div><span class="label">Revoke Anytime:</span> <a href="/settings" style="color:#34d399;">Settings → Personal Access Tokens</a></div></div>'
            if minted_prefix
            else ""
        )
        content_html = f"""
        {ok_html}
        {prefix_line}
        <p class="sub" style="margin-top:1rem;">You can close this tab — your MCP client receives its newly created key automatically.</p>
        <div class="actions">
          <a href="/settings" class="btn-link">Open Settings</a>
          <a href="/" class="btn-link primary">Go to Dashboard</a>
        </div>"""
    elif device_req is None:
        pending_items = ""
        if pending_list:
            rows = []
            for p in pending_list:
                code_esc = html.escape(str(p["user_code"]), quote=True)
                name_esc = html.escape(str(p["client_name"]), quote=True)
                rows.append(
                    f'<a class="pending-item" href="/mcp/approve?code={code_esc}">'
                    f'<strong>{name_esc}</strong> <code>{code_esc}</code></a>'
                )
            pending_items = (
                '<div style="margin-top:1.25rem;"><div class="label" style="margin-bottom:.5rem;">Pending MCP requests:</div>'
                + "".join(rows)
                + "</div>"
            )
        content_html = f"""
        {err_html}
        <form method="get" action="/mcp/approve" class="code-form">
          <label class="label" for="code-in">Enter 8-character MCP approval code:</label>
          <input id="code-in" name="code" type="text" placeholder="ABCD-EFGH" autocomplete="off" required>
          <button type="submit" class="approve" style="margin-top:.75rem;">Continue</button>
        </form>
        {pending_items}"""
    else:
        safe_client = html.escape(str(device_req["client_name"]), quote=True)
        safe_code = html.escape(str(device_req["user_code"]), quote=True)
        scope_labels = {
            cfg.SCOPE_READ: "Read accounts, bills, transactions, receipts & scenarios (budget:read)",
            cfg.SCOPE_WRITE: "Create/update bills, receipts, categories, rules & scenarios (budget:write)",
        }
        req_scopes = set(device_req.get("requested_scopes") or cfg.ALL_SCOPES)
        scope_rows = []
        for sc in cfg.ALL_SCOPES:
            checked = " checked" if sc in req_scopes else ""
            scope_rows.append(
                f'<label class="scope"><input type="checkbox" name="scopes" value="{html.escape(sc, quote=True)}"{checked}> '
                f'<span>{html.escape(scope_labels.get(sc, sc), quote=True)}</span></label>'
            )
        content_html = f"""
        {err_html}
        <section class="meta">
          <div><span class="label">MCP Client:</span> <strong>{safe_client}</strong></div>
          <div><span class="label">Verification Code:</span> <code style="font-size:1.05rem;letter-spacing:.08em;">{safe_code}</code></div>
          <div><span class="label">Key Action:</span> Clicking <strong>Approve</strong> automatically creates a revocable <code>bg_pat_…</code> key and delivers it to the client.</div>
        </section>
        <form method="post" action="/mcp/approve">
          <input type="hidden" name="code" value="{safe_code}">
          <input type="hidden" name="csrf_token" value="{html.escape(csrf_token, quote=True)}">
          <fieldset style="border:none; padding:0; margin:0;">
            <legend class="label" style="margin-bottom:.5rem;">Permissions to grant:</legend>
            {"".join(scope_rows)}
          </fieldset>
          <div class="actions">
            <button type="submit" name="decision" value="deny" class="deny">Deny</button>
            <button type="submit" name="decision" value="approve" class="approve">Approve &amp; Create Key</button>
          </div>
        </form>"""

    body = f"""<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Approve MCP Access — {safe_app}</title>
  <style>
    body {{ font-family: system-ui, -apple-system, sans-serif; background: #070d18; color: #f1f5f9;
           display: flex; align-items: center; justify-content: center;
           min-height: 100vh; margin: 0; padding: 1rem; }}
    .card {{ background: #0f172a; border: 1px solid rgba(148,163,184,.2); border-radius: 16px; padding: 1.75rem;
             max-width: 520px; width: 100%; box-shadow: 0 14px 36px rgba(0,0,0,.45); }}
    h1 {{ margin: 0 0 .45rem; font-size: 1.35rem; }}
    .sub {{ color: #94a3b8; font-size: .92rem; margin: 0 0 1.2rem; }}
    .meta {{ background: #162033; border: 1px solid rgba(148,163,184,.18); border-radius: 10px;
             padding: .9rem 1rem; font-size: .88rem; margin-bottom: 1.2rem; }}
    .meta div {{ margin-bottom: .45rem; }}
    .meta div:last-child {{ margin-bottom: 0; }}
    .label {{ color: #94a3b8; font-weight: 600; }}
    .scope {{ display: flex; gap: .6rem; align-items: flex-start; margin: .65rem 0; font-size: .94rem; cursor: pointer; }}
    .scope input {{ margin-top: .25rem; }}
    .banner {{ border-radius: 10px; padding: .8rem 1rem; margin-bottom: 1rem; font-size: .92rem; }}
    .banner.err {{ background: rgba(239,68,68,.15); border: 1px solid rgba(239,68,68,.4); color: #fecaca; }}
    .banner.ok {{ background: rgba(16,185,129,.15); border: 1px solid rgba(16,185,129,.45); color: #a7f3d0; }}
    .code-form input {{ width: 100%; box-sizing: border-box; margin-top: .45rem; padding: .75rem .9rem;
                        border-radius: 9px; border: 1px solid rgba(148,163,184,.28); background: #162033;
                        color: #f8fafc; font-size: 1.1rem; letter-spacing: .12em; text-transform: uppercase; }}
    .pending-item {{ display: flex; justify-content: space-between; align-items: center; padding: .65rem .85rem;
                     margin-bottom: .5rem; border-radius: 9px; background: #162033; color: #f1f5f9;
                     border: 1px solid rgba(148,163,184,.18); text-decoration: none; }}
    .pending-item:hover {{ border-color: #10b981; }}
    .actions {{ display: flex; gap: .75rem; margin-top: 1.4rem; }}
    button, .btn-link {{ flex: 1; padding: .78rem 1rem; border-radius: 9px; border: none; font-size: .95rem;
                         font-weight: 600; cursor: pointer; text-align: center; text-decoration: none; }}
    .approve, .btn-link.primary {{ background: #10b981; color: #052e16; }}
    .deny, .btn-link {{ background: #1e293b; color: #e2e8f0; border: 1px solid rgba(148,163,184,.22); }}
  </style>
</head>
<body>
  <main class="card">
    <h1>1-Click MCP Approval</h1>
    <p class="sub">Signed in as <strong>{safe_email}</strong></p>
    {content_html}
  </main>
</body>
</html>"""
    return HTMLResponse(content=body, status_code=status.HTTP_200_OK, headers=_HTML_SECURITY_HEADERS)


@router.post("/mcp/device")
async def mcp_device_start(request: Request) -> JSONResponse:
    """Start an RFC 8628 1-click MCP device approval flow (returns clickable /mcp/approve?code=... URL)."""
    settings = get_settings(request)
    ip = client_ip(request)
    if not oauth_rate_limiter.allow(
        f"device:{ip}", limit=_DEVICE_IP_LIMIT, window_seconds=_RATE_WINDOW_SECONDS
    ):
        return _oauth_error_json(
            "temporarily_unavailable",
            "Too many device approval requests.",
            status_code=status.HTTP_429_TOO_MANY_REQUESTS,
            extra_headers={"Retry-After": str(_RATE_WINDOW_SECONDS)},
        )

    ctype = (request.headers.get("content-type") or "").lower()
    if "application/json" in ctype:
        try:
            body = await request.json()
        except ValueError:
            body = {}
        data = body if isinstance(body, dict) else {}
    else:
        form = await request.form()
        data = {k: str(v) for k, v in form.items()}

    client_name = str(data.get("client_name") or data.get("name") or "MCP Client").strip()
    raw_scopes = data.get("scopes") if isinstance(data.get("scopes"), list) else str(data.get("scope") or "")
    if isinstance(raw_scopes, list):
        scopes, unknown = cfg.parse_scopes(" ".join(str(s) for s in raw_scopes))
    else:
        scopes, unknown = cfg.parse_scopes(raw_scopes)
    if unknown:
        return _oauth_error_json("invalid_scope", f"Unsupported scope(s): {' '.join(unknown)}")
    effective_scopes = scopes or list(cfg.ALL_SCOPES)

    db = get_db(request)
    async with db.connection() as conn:
        try:
            rec, raw_device_code = await create_mcp_device_request(
                conn,
                settings,
                client_name=client_name[: cfg.MAX_CLIENT_NAME_LENGTH],
                scopes=effective_scopes,
                client_ip=ip,
            )
        except ValueError as exc:
            return _oauth_error_json("invalid_request", str(exc))
        await record_audit(
            conn,
            "mcp.device.started",
            client_id=f"device:{rec['id']}",
            ip_address=ip,
            detail={"client_name": rec["client_name"], "scopes": rec["requested_scopes"]},
        )
        await conn.commit()

    origin = cfg.issuer(settings.app_public_origin)
    verification_uri = f"{origin}/mcp/approve"
    verification_uri_complete = f"{verification_uri}?{urlencode({'code': rec['user_code']})}"
    return JSONResponse(
        {
            "device_code": raw_device_code,
            "user_code": rec["user_code"],
            "verification_uri": verification_uri,
            "verification_uri_complete": verification_uri_complete,
            "expires_in": int(MCP_DEVICE_LIFETIME.total_seconds()),
            "interval": MCP_DEVICE_POLL_INTERVAL,
            "scope": " ".join(rec["requested_scopes"]),
        },
        status_code=status.HTTP_200_OK,
        headers=_NO_STORE_HEADERS,
    )


@router.post("/mcp/device/token")
async def mcp_device_poll_token(request: Request) -> JSONResponse:
    """Poll for the minted MCP Bearer key once the user clicks Approve on /mcp/approve."""
    settings = get_settings(request)
    ip = client_ip(request)
    if oauth_rate_limiter.is_limited(
        f"token_ip:{ip}", limit=_TOKEN_IP_LIMIT, window_seconds=_RATE_WINDOW_SECONDS
    ):
        return _oauth_error_json(
            "temporarily_unavailable",
            "Too many token requests.",
            status_code=status.HTTP_429_TOO_MANY_REQUESTS,
            extra_headers={"Retry-After": str(_RATE_WINDOW_SECONDS)},
        )

    ctype = (request.headers.get("content-type") or "").lower()
    if "application/json" in ctype:
        try:
            body = await request.json()
        except ValueError:
            body = {}
        raw_device_code = str((body if isinstance(body, dict) else {}).get("device_code") or "").strip()
    else:
        form = await request.form()
        raw_device_code = str(form.get("device_code") or "").strip()

    db = get_db(request)
    async with db.connection() as conn:
        token_resp, err = await poll_mcp_device_token(conn, settings, raw_device_code=raw_device_code)
        await conn.commit()

    if err is not None or token_resp is None:
        return _oauth_error_json(
            err or "authorization_pending",
            "Waiting for user approval or device code invalid.",
        )
    return JSONResponse(token_resp, status_code=status.HTTP_200_OK, headers=_NO_STORE_HEADERS)


@router.get("/mcp/approve", response_model=None)
async def mcp_device_approve_get(request: Request) -> Response:
    """1-click Google-authenticated approval page for MCP Device Flow (/mcp/approve?code=...)."""
    settings = get_settings(request)
    user = await get_optional_user(request)
    if user is None:
        full_next = request.url.path + (f"?{request.url.query}" if request.url.query else "")
        return RedirectResponse(
            url=f"/auth/google/start?{urlencode({'next': full_next})}",
            status_code=status.HTTP_302_FOUND,
            headers=_NO_STORE_HEADERS,
        )

    code_param = request.query_params.get("code", "").strip()
    db = get_db(request)
    async with db.connection() as conn:
        pending_list = await list_pending_mcp_device_requests(conn)
        device_req = await get_mcp_device_request_by_user_code(conn, code_param) if code_param else None

    if code_param and device_req is None:
        return _render_device_approve_page(
            app_name=settings.app_name,
            user=user,
            device_req=None,
            pending_list=pending_list,
            error_banner="That approval code was not found. Double-check the code or pick a pending request below.",
        )
    if device_req is not None and (device_req["status"] != "pending" or not device_req["is_live"]):
        return _render_device_approve_page(
            app_name=settings.app_name,
            user=user,
            device_req=None,
            pending_list=pending_list,
            error_banner=f"Code {device_req['user_code']} is already {device_req['status'] if device_req['is_live'] else 'expired'}.",
        )

    raw_session = request.cookies.get(settings.session_cookie_name, "")
    csrf_token = _device_csrf_token(settings, raw_session, str(device_req["user_code"])) if device_req else ""
    return _render_device_approve_page(
        app_name=settings.app_name,
        user=user,
        device_req=device_req,
        pending_list=pending_list,
        csrf_token=csrf_token,
    )


@router.post("/mcp/approve", response_model=None)
async def mcp_device_approve_post(request: Request) -> Response:
    """Process 1-click Approve or Deny on /mcp/approve, minting the scoped bg_pat_... key on Approve."""
    settings = get_settings(request)
    user = await get_optional_user(request)
    if user is None:
        return RedirectResponse(
            url="/auth/google/start?next=/mcp/approve",
            status_code=status.HTTP_303_SEE_OTHER,
            headers=_NO_STORE_HEADERS,
        )

    if not validate_csrf_origin(request, settings):
        return _render_oauth_error_page("Forbidden", "Origin verification failed.", status_code=403)

    form = await request.form()
    code = str(form.get("code") or "").strip()
    decision = str(form.get("decision") or "").strip().lower()
    presented_csrf = str(form.get("csrf_token") or "")

    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        device_req = await get_mcp_device_request_by_user_code(conn, code)
        pending_list = await list_pending_mcp_device_requests(conn)
        if device_req is None:
            return _render_device_approve_page(
                app_name=settings.app_name,
                user=user,
                device_req=None,
                pending_list=pending_list,
                error_banner="Approval request not found.",
            )

        raw_session = request.cookies.get(settings.session_cookie_name, "")
        expected_csrf = _device_csrf_token(settings, raw_session, str(device_req["user_code"]))
        if not presented_csrf or not constant_time_eq(presented_csrf, expected_csrf):
            return _render_oauth_error_page("Forbidden", "Invalid CSRF token. Reload and try again.", status_code=403)

        if decision != "approve":
            await deny_mcp_device_request(conn, req_id=int(device_req["id"]), user_id=user.id)
            await record_audit(
                conn,
                "mcp.device.denied",
                user_id=user.id,
                actor_email=user.email,
                client_id=f"device:{device_req['id']}",
                ip_address=ip,
            )
            await conn.commit()
            return _render_device_approve_page(
                app_name=settings.app_name,
                user=user,
                device_req=None,
                pending_list=[],
                success_banner=f"Denied MCP access request for {device_req['client_name']}.",
            )

        selected_scopes = [str(v) for v in form.getlist("scopes")]
        updated, pat_meta, _raw_token, err_msg = await approve_mcp_device_request(
            conn,
            settings,
            req_id=int(device_req["id"]),
            user_id=user.id,
            scopes=selected_scopes or list(device_req["requested_scopes"]),
        )
        if err_msg or updated is None or pat_meta is None:
            await conn.commit()
            return _render_device_approve_page(
                app_name=settings.app_name,
                user=user,
                device_req=device_req,
                pending_list=pending_list,
                csrf_token=expected_csrf,
                error_banner=err_msg or "Could not approve request.",
            )

        await record_audit(
            conn,
            "mcp.device.approved",
            user_id=user.id,
            actor_email=user.email,
            client_id=f"pat:{pat_meta['id']}",
            ip_address=ip,
            detail={"client_name": updated["client_name"], "scopes": pat_meta["scopes"]},
        )
        await conn.commit()

    return _render_device_approve_page(
        app_name=settings.app_name,
        user=user,
        device_req=None,
        pending_list=[],
        success_banner=f"Approved {updated['client_name']}! Created scoped MCP key automatically.",
        minted_prefix=str(pat_meta["token_prefix"]),
    )


class ApproveDeviceBody(BaseModel):
    scopes: list[str] | None = None
    expires_days: int | None = Field(default=90, ge=1, le=365)


@router.get("/api/settings/mcp-approvals")
async def settings_list_mcp_approvals(
    request: Request,
    _user: UserContext = Depends(require_user),
) -> JSONResponse:
    """List pending 1-click MCP device approval requests (and pending OAuth clients for admins)."""
    db = get_db(request)
    async with db.connection() as conn:
        pending_devices = await list_pending_mcp_device_requests(conn)
        pending_oauth = [c for c in await list_oauth_clients(conn) if c["status"] == "pending"]
    return JSONResponse(
        {"pending_device_requests": pending_devices, "pending_oauth_clients": pending_oauth},
        headers=_NO_STORE_HEADERS,
    )


@router.post("/api/settings/mcp-approvals/{req_id}/approve")
async def settings_approve_mcp_device(
    req_id: int,
    request: Request,
    body: ApproveDeviceBody | None = None,
    user: UserContext = Depends(require_user),
) -> JSONResponse:
    """Approve a pending MCP device request in 1 click from Settings, minting its bg_pat_... key."""
    settings = get_settings(request)
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        updated, pat_meta, raw_token, err_msg = await approve_mcp_device_request(
            conn,
            settings,
            req_id=req_id,
            user_id=user.id,
            scopes=body.scopes if body else None,
            expires_days=body.expires_days if body else 90,
        )
        if err_msg or updated is None or pat_meta is None:
            await conn.commit()
            raise HTTPException(status_code=400, detail=err_msg or "Approval failed.")
        await record_audit(
            conn,
            "mcp.device.approved",
            user_id=user.id,
            actor_email=user.email,
            client_id=f"pat:{pat_meta['id']}",
            ip_address=ip,
            detail={"client_name": updated["client_name"], "scopes": pat_meta["scopes"], "via": "settings"},
        )
        await conn.commit()
    return JSONResponse(
        {"ok": True, "request": updated, "pat": pat_meta, "token": raw_token},
        headers=_NO_STORE_HEADERS,
    )


@router.post("/api/settings/mcp-approvals/{req_id}/deny")
async def settings_deny_mcp_device(
    req_id: int,
    request: Request,
    user: UserContext = Depends(require_user),
) -> JSONResponse:
    """Deny a pending MCP device approval request from Settings."""
    db = get_db(request)
    ip = client_ip(request)
    async with db.connection() as conn:
        denied = await deny_mcp_device_request(conn, req_id=req_id, user_id=user.id)
        if not denied:
            raise HTTPException(status_code=404, detail="Pending approval request not found.")
        await record_audit(
            conn,
            "mcp.device.denied",
            user_id=user.id,
            actor_email=user.email,
            client_id=f"device:{req_id}",
            ip_address=ip,
            detail={"via": "settings"},
        )
        await conn.commit()
    return JSONResponse({"ok": True, "id": req_id}, headers=_NO_STORE_HEADERS)
