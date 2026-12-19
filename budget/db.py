"""PostgreSQL async connection pools (app pool + least-privilege readonly pool)."""

from __future__ import annotations

from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from typing import Any

from psycopg.rows import dict_row
from psycopg_pool import AsyncConnectionPool


class DatabasePools:
    """Manages separate connection pools for app operations and budget_readonly SQL queries."""

    def __init__(self, app_dsn: str, readonly_dsn: str | None = None) -> None:
        self._app_dsn = app_dsn
        self._readonly_dsn = readonly_dsn or app_dsn
        self.app: AsyncConnectionPool | None = None
        self.readonly: AsyncConnectionPool | None = None

    async def open(self) -> None:
        self.app = AsyncConnectionPool(
            conninfo=self._app_dsn,
            min_size=1,
            max_size=10,
            kwargs={"row_factory": dict_row, "autocommit": False},
            open=False,
        )
        await self.app.open()

        self.readonly = AsyncConnectionPool(
            conninfo=self._readonly_dsn,
            min_size=1,
            max_size=4,
            kwargs={
                "row_factory": dict_row,
                "autocommit": True,
                "options": "-c default_transaction_read_only=on -c statement_timeout=5000",
            },
            open=False,
        )
        await self.readonly.open()

    async def close(self) -> None:
        if self.readonly is not None:
            await self.readonly.close()
            self.readonly = None
        if self.app is not None:
            await self.app.close()
            self.app = None

    @asynccontextmanager
    async def connection(self) -> AsyncIterator[Any]:
        assert self.app is not None, "DatabasePools not opened"
        async with self.app.connection() as conn:
            yield conn

    @asynccontextmanager
    async def readonly_connection(self) -> AsyncIterator[Any]:
        assert self.readonly is not None, "DatabasePools not opened"
        async with self.readonly.connection() as conn:
            yield conn
