"""Fernet symmetric encryption helpers for database-stored secrets (SimpleFIN URL, OAuth client secrets)."""

from __future__ import annotations

import base64
import hashlib

from cryptography.fernet import Fernet, InvalidToken


def _fernet_from_key(secret_key: str) -> Fernet:
    digest = hashlib.sha256(secret_key.encode("utf-8")).digest()
    return Fernet(base64.urlsafe_b64encode(digest))


def encrypt_secret(plaintext: str, secret_key: str) -> str:
    """Encrypt a secret string using Fernet derived from ``APP_SECRET_KEY``."""
    if not secret_key:
        raise ValueError("Secret encryption key is empty.")
    return _fernet_from_key(secret_key).encrypt(plaintext.encode("utf-8")).decode("ascii")


def decrypt_secret(ciphertext: str, secret_key: str, *, is_secret: bool = True) -> str:
    """Decrypt a secret stored in ``ops.kv_settings`` (or return plaintext if ``is_secret=False``)."""
    if not is_secret:
        return ciphertext
    if not ciphertext:
        return ""
    if not secret_key:
        return ""
    try:
        return _fernet_from_key(secret_key).decrypt(ciphertext.encode("ascii")).decode("utf-8")
    except (InvalidToken, ValueError):
        return ""
