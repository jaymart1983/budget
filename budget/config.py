"""Application configuration following homelab-ops/docs/auth-spec.md."""

from __future__ import annotations

import os
from dataclasses import dataclass, field
from pathlib import Path
from urllib.parse import urlsplit


def _read_secret_file(env_var: str, default_path: str | None = None) -> str:
    """Read a trimmed secret from a file path if configured and present."""
    path_str = os.environ.get(env_var, "").strip() or (default_path or "")
    if not path_str:
        return ""
    p = Path(path_str)
    if p.is_file():
        return p.read_text(encoding="utf-8").strip()
    return ""


def _parse_email_set(raw: str) -> frozenset[str]:
    return frozenset(item.strip().lower() for item in raw.split(",") if item.strip())


def is_localhost_origin(origin: str) -> bool:
    """Return True only when origin is http://localhost[:port] or http://127.0.0.1[:port]."""
    try:
        parts = urlsplit(origin.strip())
    except ValueError:
        return False
    return parts.scheme == "http" and parts.hostname in ("localhost", "127.0.0.1")


@dataclass(frozen=True)
class Settings:
    # Public origin (no trailing slash). Drives OIDC callbacks, OAuth issuer/resource, CSRF checks.
    app_public_origin: str
    app_name: str = "Budget"
    app_short_name: str = "Budget"

    # Session & encryption keys (32-byte base64 strings)
    app_session_key: str = ""
    app_secret_store_key: str = ""

    # Google OIDC (homelab-ops/docs/auth-spec.md)
    google_client_id: str = ""
    google_client_secret: str = ""
    auth_allowed_emails: frozenset[str] = field(default_factory=frozenset)
    auth_admin_emails: frozenset[str] = field(default_factory=frozenset)
    auth_session_days: int = 60
    auth_dev_login: bool = False

    # PostgreSQL connection strings
    database_url: str = ""
    readonly_database_url: str = ""
    worker_database_url: str = ""

    # Optional external API keys / secrets (worker secret files or env fallback)
    gemini_api_key: str = ""
    gemini_model: str = "gemini-2.5-flash"
    simplefin_access_url: str = ""

    # Storage & runtime
    web_dist_dir: str = "/opt/budget/web"
    uploads_dir: str = "/data/uploads"
    sync_interval_minutes: int = 360  # 4x/day (well under SimpleFIN 24 req/day limit)
    enable_worker_inline: bool = False

    @property
    def is_https(self) -> bool:
        return urlsplit(self.app_public_origin).scheme == "https"

    @property
    def session_cookie_name(self) -> str:
        # Per homelab-ops/docs/auth-spec.md Section 3
        return "__Host-budget_session" if self.is_https else "budget_session"

    @property
    def dev_login_enabled(self) -> bool:
        # Strictly disabled for any non-localhost origin per auth-spec.md Section 7
        return self.auth_dev_login and is_localhost_origin(self.app_public_origin)

    @property
    def effective_secret_key(self) -> str:
        return self.app_secret_store_key or self.app_session_key

    def validate_startup(self) -> None:
        """Fail closed in production if required auth settings are missing."""
        if not self.app_session_key:
            raise RuntimeError("APP_SESSION_KEY must be set.")
        if not self.app_public_origin:
            raise RuntimeError("APP_PUBLIC_ORIGIN must be set.")
        if not self.dev_login_enabled:
            missing = []
            if not self.google_client_id:
                missing.append("GOOGLE_CLIENT_ID")
            if not self.google_client_secret:
                missing.append("GOOGLE_CLIENT_SECRET")
            if not self.auth_allowed_emails:
                missing.append("AUTH_ALLOWED_EMAILS")
            if missing:
                raise RuntimeError(
                    f"Production startup refused (fail-closed per auth-spec.md): missing {', '.join(missing)}"
                )


def load_settings() -> Settings:
    origin = os.environ.get("APP_PUBLIC_ORIGIN", "http://127.0.0.1:8000").strip().rstrip("/")
    db_url = os.environ.get("DATABASE_URL", "").strip()
    ro_url = os.environ.get("READONLY_DATABASE_URL", "").strip() or db_url
    wk_url = os.environ.get("WORKER_DATABASE_URL", "").strip() or db_url

    gemini_key = (
        _read_secret_file("GEMINI_API_KEY_FILE", "/run/secrets/gemini_api_key")
        or os.environ.get("GEMINI_API_KEY", "").strip()
    )
    simplefin_url = (
        _read_secret_file("SIMPLEFIN_ACCESS_URL_FILE", "/run/secrets/simplefin_access_url")
        or os.environ.get("SIMPLEFIN_ACCESS_URL", "").strip()
    )

    return Settings(
        app_public_origin=origin,
        app_name=os.environ.get("BUDGET_APP_NAME", "Budget").strip() or "Budget",
        app_short_name=os.environ.get("BUDGET_APP_SHORT_NAME", "Budget").strip() or "Budget",
        app_session_key=os.environ.get("APP_SESSION_KEY", "").strip(),
        app_secret_store_key=os.environ.get("APP_SECRET_STORE_KEY", "").strip(),
        google_client_id=os.environ.get("GOOGLE_CLIENT_ID", "").strip(),
        google_client_secret=os.environ.get("GOOGLE_CLIENT_SECRET", "").strip(),
        auth_allowed_emails=_parse_email_set(os.environ.get("AUTH_ALLOWED_EMAILS", "")),
        auth_admin_emails=_parse_email_set(os.environ.get("AUTH_ADMIN_EMAILS", "")),
        auth_session_days=max(1, min(90, int(os.environ.get("AUTH_SESSION_DAYS", "60")))),
        auth_dev_login=os.environ.get("AUTH_DEV_LOGIN", "0").strip().lower() in ("1", "true", "yes", "on"),
        database_url=db_url,
        readonly_database_url=ro_url,
        worker_database_url=wk_url,
        gemini_api_key=gemini_key,
        gemini_model=os.environ.get("GEMINI_MODEL", "gemini-2.5-flash").strip() or "gemini-2.5-flash",
        simplefin_access_url=simplefin_url,
        web_dist_dir=os.environ.get("BUDGET_WEB_DIST_DIR", "/opt/budget/web").strip(),
        uploads_dir=os.environ.get("BUDGET_UPLOADS_DIR", "/data/uploads").strip(),
        sync_interval_minutes=max(60, int(os.environ.get("BUDGET_SYNC_INTERVAL_MINUTES", "360"))),
        enable_worker_inline=os.environ.get("BUDGET_INLINE_WORKER", "0").strip().lower()
        in ("1", "true", "yes", "on"),
    )
