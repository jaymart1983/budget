"""Cryptographic primitives for sessions, OAuth 2.1 tokens, PKCE, and secret storage."""

from __future__ import annotations

import base64
import hashlib
import hmac
import secrets

from cryptography.fernet import Fernet, InvalidToken


class DecryptError(ValueError):
    """Raised when a secret ciphertext cannot be decrypted with the provided key."""


def hmac_hash(key: str, value: str) -> str:
    """Return the hex-encoded HMAC-SHA256 digest of value keyed with key."""
    return hmac.new(key.encode("utf-8"), value.encode("utf-8"), hashlib.sha256).hexdigest()


def _fernet_for_key(key: str) -> Fernet:
    derived = base64.urlsafe_b64encode(hashlib.sha256(key.encode("utf-8")).digest())
    return Fernet(derived)


def encrypt_secret(key: str, plaintext: str) -> str:
    """Encrypt plaintext with Fernet using a key derived from SHA-256(key)."""
    token = _fernet_for_key(key).encrypt(plaintext.encode("utf-8"))
    return token.decode("ascii")


def decrypt_secret(key: str, ciphertext: str) -> str:
    """Decrypt ciphertext produced by encrypt_secret(). Raises DecryptError on failure."""
    try:
        raw = _fernet_for_key(key).decrypt(ciphertext.encode("ascii"))
    except (InvalidToken, ValueError) as exc:
        raise DecryptError("Failed to decrypt secret.") from exc
    return raw.decode("utf-8")


def generate_token(prefix: str, nbytes: int = 32) -> str:
    """Generate a cryptographically random URL-safe token with a fixed prefix."""
    return f"{prefix}{secrets.token_urlsafe(nbytes)}"


def pkce_s256(code_verifier: str) -> str:
    """Compute the RFC 7636 S256 PKCE code challenge (URL-safe base64 without padding)."""
    digest = hashlib.sha256(code_verifier.encode("ascii")).digest()
    return base64.urlsafe_b64encode(digest).rstrip(b"=").decode("ascii")


def constant_time_eq(a: str, b: str) -> bool:
    """Compare two strings in constant time."""
    return hmac.compare_digest(a.encode("utf-8"), b.encode("utf-8"))
