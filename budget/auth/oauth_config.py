"""OAuth 2.1 constants, scopes, token prefixes, and client/redirect validation rules."""

from __future__ import annotations

import re
from dataclasses import dataclass
from datetime import timedelta
from urllib.parse import urlsplit

# Protected MCP endpoint path
MCP_PATH = "/mcp"

# OAuth 2.1 & PAT scopes (in consent display order)
SCOPE_READ = "budget:read"
SCOPE_WRITE = "budget:write"
ALL_SCOPES: tuple[str, ...] = (SCOPE_READ, SCOPE_WRITE)
IGNORED_SCOPES: frozenset[str] = frozenset({"offline_access"})

# Distinct token prefixes for secret scanning and type dispatch
ACCESS_PREFIX = "bg_at_"
REFRESH_PREFIX = "bg_rt_"
CODE_PREFIX = "bg_ac_"
CLIENT_SECRET_PREFIX = "bg_cs_"  # noqa: S105
PAT_PREFIX = "bg_pat_"

# Lifetimes
ACCESS_TOKEN_LIFETIME = timedelta(hours=1)
REFRESH_TOKEN_LIFETIME = timedelta(days=90)
CODE_LIFETIME = timedelta(minutes=5)

# Validation & rate-limit bounds
# Gemini sends state values exceeding 1,000 characters
MAX_STATE_LENGTH = 4096
MAX_REDIRECT_URI_LENGTH = 400
MAX_REDIRECT_URIS = 5
MAX_CLIENT_NAME_LENGTH = 80
REGISTER_MAX_MINUTES = 15
REGISTER_DEFAULT_MINUTES = 15

# Google redirect prefix for Gemini custom MCP apps (only /r/ and /a/ paths)
GOOGLE_REDIRECT_PREFIX = "https://oauth-redirect.googleusercontent.com/"
GOOGLE_REDIRECT_PATHS: tuple[str, ...] = ("/r/", "/a/")
GOOGLE_CIMD_HOST = "accountlinking.google.com"
GOOGLE_CIMD_PATH_RE = re.compile(r"^/clientidmetadata/[A-Za-z0-9._-]+/([A-Za-z0-9._-]{4,160})$")


@dataclass(frozen=True)
class CimdClient:
    """Pinned Client ID Metadata Document entry (never fetched dynamically at runtime)."""

    client_id: str
    client_name: str
    client_kind: str
    redirect_uris: tuple[str, ...]


CLAUDE_CIMD = CimdClient(
    client_id="https://claude.ai/oauth/mcp-oauth-client-metadata",
    client_name="Claude",
    client_kind="claude",
    redirect_uris=("https://claude.ai/api/mcp/auth_callback",),
)

CIMD_ALLOWLIST: dict[str, CimdClient] = {CLAUDE_CIMD.client_id: CLAUDE_CIMD}
AI_APP_REDIRECT_URIS: tuple[str, ...] = (CLAUDE_CIMD.redirect_uris[0],)


def resolve_cimd_client(client_id: str) -> CimdClient | None:
    """Resolve a pinned CIMD client without making any outbound HTTP requests.

    Supports:
    - Pinned Claude CIMD (`https://claude.ai/oauth/mcp-oauth-client-metadata`)
    - Pinned Google Gemini CIMD (`https://accountlinking.google.com/clientidmetadata/<ns>/<provider_id>`)
      strictly bound to `https://oauth-redirect.googleusercontent.com/r/<provider_id>` and `/a/<provider_id>`.
    """
    if not client_id or len(client_id) > 300:
        return None
    exact = CIMD_ALLOWLIST.get(client_id)
    if exact is not None:
        return exact
    if "?" in client_id or "#" in client_id or not client_id.startswith("https://"):
        return None
    try:
        parts = urlsplit(client_id)
    except ValueError:
        return None
    if (
        parts.scheme != "https"
        or parts.netloc != GOOGLE_CIMD_HOST
        or parts.query
        or parts.fragment
        or parts.username
        or parts.password
    ):
        return None
    match = GOOGLE_CIMD_PATH_RE.match(parts.path)
    if not match:
        return None
    provider_id = match.group(1)
    if ".." in provider_id:
        return None
    return CimdClient(
        client_id=client_id,
        client_name="Google Gemini",
        client_kind="gemini",
        redirect_uris=(
            f"https://oauth-redirect.googleusercontent.com/r/{provider_id}",
            f"https://oauth-redirect.googleusercontent.com/a/{provider_id}",
        ),
    )


def issuer(origin: str) -> str:
    """Return the OAuth issuer identifier (public origin without trailing slash)."""
    return origin.strip().rstrip("/")


def resource_url(origin: str) -> str:
    """Return the canonical MCP protected resource URL."""
    return issuer(origin) + MCP_PATH


def resource_metadata_url(origin: str) -> str:
    """Return the RFC 9728 Protected Resource Metadata URL for /mcp."""
    return issuer(origin) + "/.well-known/oauth-protected-resource" + MCP_PATH


def normalize_resource(value: str) -> str:
    """Remove a single trailing slash from a resource URL path for comparison."""
    cleaned = value.strip()
    return cleaned[:-1] if cleaned.endswith("/") and cleaned.count("/") > 3 else cleaned


def is_google_redirect(uri: str) -> bool:
    """Return True only for Google Gemini OAuth callbacks under /r/... or /a/... (no query/fragment)."""
    if not uri.startswith(GOOGLE_REDIRECT_PREFIX) or len(uri) > MAX_REDIRECT_URI_LENGTH:
        return False
    if "?" in uri or "#" in uri:
        return False
    try:
        parts = urlsplit(uri)
    except ValueError:
        return False
    return (
        parts.scheme == "https"
        and parts.netloc == "oauth-redirect.googleusercontent.com"
        and parts.path.startswith(GOOGLE_REDIRECT_PATHS)
        and len(parts.path) > 3
        and not parts.query
        and not parts.fragment
    )


def is_known_ai_redirect(uri: str) -> bool:
    """Return True for a Google redirect URI or a pinned known AI app callback."""
    return is_google_redirect(uri) or uri in AI_APP_REDIRECT_URIS


def redirect_uri_problem(uri: str) -> str | None:
    """Return an error description if uri is not a valid OAuth redirect URI, else None."""
    if not uri or len(uri) > MAX_REDIRECT_URI_LENGTH:
        return "Redirect URI must be non-empty and at most 400 characters."
    if any(ch.isspace() for ch in uri):
        return "Redirect URI must not contain whitespace."
    try:
        parts = urlsplit(uri)
    except ValueError:
        return "Redirect URI is not a valid URL."
    if parts.fragment or "#" in uri:
        return "Redirect URI must not contain a fragment."
    if parts.username or parts.password:
        return "Redirect URI must not contain user info."
    if not parts.hostname:
        return "Redirect URI must include a host."
    if parts.scheme == "https":
        return None
    if parts.scheme == "http" and parts.hostname in ("localhost", "127.0.0.1", "::1"):
        return None
    return "Redirect URI must use https, or http on localhost/loopback for local testing."


def client_kind_for_redirect(uri: str) -> str:
    """Derive client_kind from a single redirect URI."""
    if is_google_redirect(uri):
        return "gemini"
    if uri in CLAUDE_CIMD.redirect_uris:
        return "claude"
    return "mcp_other"


def client_kind_for(client_id: str, redirect_uris: tuple[str, ...] | list[str]) -> str:
    """Derive client_kind from a pinned CIMD client ID or registered redirect URIs."""
    pinned = resolve_cimd_client(client_id)
    if pinned is not None:
        return pinned.client_kind
    if not redirect_uris:
        return "mcp_other"
    kinds = {client_kind_for_redirect(uri) for uri in redirect_uris}
    return kinds.pop() if len(kinds) == 1 else "mcp_other"


def rotates_refresh(redirect_uris: tuple[str, ...] | list[str]) -> bool:
    """Return False for Google redirect URIs (Google requires non-rotating refresh tokens), True otherwise."""
    return not any(is_google_redirect(uri) for uri in redirect_uris)


def parse_scopes(raw_scope: str | None) -> tuple[list[str], list[str]]:
    """Parse a space-delimited scope string into (accepted_scopes, unknown_scopes).

    Scopes in IGNORED_SCOPES (e.g. offline_access) are silently dropped.
    Accepted scopes are deduplicated and returned in ALL_SCOPES display order.
    """
    if not raw_scope or not raw_scope.strip():
        return ([], [])
    requested = raw_scope.split()
    valid_set: set[str] = set()
    unknown: list[str] = []
    for token in requested:
        if token in IGNORED_SCOPES:
            continue
        if token in ALL_SCOPES:
            valid_set.add(token)
        elif token not in unknown:
            unknown.append(token)
    ordered = [s for s in ALL_SCOPES if s in valid_set]
    return (ordered, unknown)
