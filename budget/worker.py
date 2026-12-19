"""Background worker for scheduled SimpleFIN sync, reconciliation, and Gemini digests."""

from __future__ import annotations

import asyncio
import logging
import signal
import time
from datetime import date
from pathlib import Path
from typing import Any

from budget.config import Settings, load_settings
from budget.db import DatabasePools
from budget.services.gemini_service import decrypt_secret, encrypt_secret
from budget.services.reconciler import (
    apply_categorization_rules,
    auto_match_recurring_bills,
    detect_and_pair_transfers,
    match_receipt_to_transaction,
)
from budget.services.simplefin import SimpleFINError, sync_simplefin_to_db

log = logging.getLogger("budget.worker")
HEARTBEAT_PATH = Path("/tmp/budget_worker_heartbeat")  # noqa: S108


async def resolve_simplefin_url(conn: Any, settings: Settings) -> str:
    """Resolve SimpleFIN access URL from ops.kv_settings or mounted secret file / env."""
    async with conn.cursor() as cur:
        await cur.execute(
            "SELECT value_encrypted, is_secret FROM ops.kv_settings WHERE key = 'simplefin_access_url'"
        )
        row = await cur.fetchone()
    if row and row["value_encrypted"]:
        val = decrypt_secret(
            str(row["value_encrypted"]),
            settings.effective_secret_key,
            is_secret=bool(row["is_secret"]),
        ).strip()
        if val:
            return val
    file_url = settings.simplefin_access_url.strip()
    if file_url and settings.effective_secret_key:
        # Mirror secret-file URL encrypted into ops.kv_settings so app status & Sync Now work seamlessly
        enc = encrypt_secret(file_url, settings.effective_secret_key)
        async with conn.cursor() as cur:
            await cur.execute(
                """
                INSERT INTO ops.kv_settings (key, value_encrypted, is_secret, updated_at)
                VALUES ('simplefin_access_url', %s, TRUE, NOW())
                ON CONFLICT (key) DO NOTHING
                """,
                (enc,),
            )
        await conn.commit()
    return file_url


async def run_reconciliation_pass(conn: Any, target_month: date | None = None) -> dict[str, Any]:
    """Run rules, transfer pairing, recurring bill matching, and unmatched receipt linking."""
    month_start = (target_month or date.today()).replace(day=1)
    categorized = await apply_categorization_rules(conn)
    transfers_paired = await detect_and_pair_transfers(conn)
    bills_res = await auto_match_recurring_bills(conn, month_start)

    receipts_matched = 0
    async with conn.cursor() as cur:
        await cur.execute(
            "SELECT id FROM fin.receipts WHERE matched_transaction_id IS NULL AND status IN ('parsed', 'needs_review')"
        )
        unmatched = await cur.fetchall()
    for r in unmatched:
        tx_id, _ = await match_receipt_to_transaction(conn, int(r["id"]))
        if tx_id is not None:
            receipts_matched += 1

    await conn.commit()
    return {
        "categorized": categorized,
        "transfers_paired": transfers_paired,
        "bills": bills_res,
        "receipts_matched": receipts_matched,
    }


async def run_full_sync_cycle(conn: Any, settings: Settings, *, lookback_days: int = 42) -> dict[str, Any]:
    """Run SimpleFIN sync (if configured) followed by full reconciliation."""
    access_url = await resolve_simplefin_url(conn, settings)
    sync_result: dict[str, Any] = {"skipped": True, "reason": "SimpleFIN not configured"}
    if access_url:
        try:
            sync_result = await sync_simplefin_to_db(conn, access_url, lookback_days=lookback_days)
        except SimpleFINError as exc:
            log.error("SimpleFIN sync failed: %s", exc)
            sync_result = {"skipped": False, "error": str(exc)}
    reconcile_result = await run_reconciliation_pass(conn)
    return {"sync": sync_result, "reconcile": reconcile_result}


def _touch_heartbeat() -> None:
    try:
        HEARTBEAT_PATH.write_text(str(int(time.time())), encoding="utf-8")
    except OSError:
        pass


async def worker_loop(settings: Settings, stop_event: asyncio.Event) -> None:
    dsn = settings.worker_database_url or settings.database_url
    if not dsn:
        raise RuntimeError("WORKER_DATABASE_URL or DATABASE_URL must be set for worker.")
    pools = DatabasePools(dsn, dsn)
    await pools.open()
    interval_sec = max(3600, settings.sync_interval_minutes * 60)
    log.info("Budget worker started (sync interval=%ds)", interval_sec)
    try:
        while not stop_event.is_set():
            _touch_heartbeat()
            try:
                async with pools.connection() as conn:
                    summary = await run_full_sync_cycle(conn, settings)
                    log.info("Worker cycle finished: %s", summary)
            except Exception:  # noqa: BLE001
                log.exception("Worker cycle failed")
            _touch_heartbeat()
            try:
                await asyncio.wait_for(stop_event.wait(), timeout=interval_sec)
            except TimeoutError:
                continue
    finally:
        await pools.close()
        log.info("Budget worker stopped cleanly.")


def main() -> None:
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s [%(name)s] %(message)s")
    settings = load_settings()
    stop_event = asyncio.Event()

    async def _run() -> None:
        loop = asyncio.get_running_loop()
        for sig in (signal.SIGTERM, signal.SIGINT):
            loop.add_signal_handler(sig, stop_event.set)
        await worker_loop(settings, stop_event)

    asyncio.run(_run())


if __name__ == "__main__":
    main()
