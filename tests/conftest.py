"""Shared pytest fixtures for unit and live PostgreSQL 16 end-to-end tests."""

from __future__ import annotations

import os

import pytest

from budget.config import Settings


@pytest.fixture
def test_settings() -> Settings:
    return Settings(
        app_public_origin="http://127.0.0.1:8000",
        app_name="Budget Test",
        app_short_name="Budget",
        app_session_key="dGVzdF9zZXNzaW9uX2tleV8zMl9ieXRlc19leGFjdGx5",
        app_secret_store_key="dGVzdF9zZWNyZXRfa2V5XzMyX2J5dGVzX2V4YWN0bHk",
        google_client_id="test-google-client-id.apps.googleusercontent.com",
        google_client_secret="test-google-client-secret",
        auth_allowed_emails=frozenset({"admin@example.test", "partner@example.test"}),
        auth_admin_emails=frozenset({"admin@example.test"}),
        auth_session_days=60,
        auth_dev_login=True,
        database_url=os.environ.get("TEST_DATABASE_URL", ""),
        readonly_database_url=os.environ.get("TEST_READONLY_DATABASE_URL", ""),
    )
