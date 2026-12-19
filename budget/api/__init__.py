"""FastAPI API route modules and shared JSON/date helpers."""

from __future__ import annotations

from datetime import date, datetime, time
from decimal import Decimal
from typing import Any


def parse_month(month: str | None) -> date:
    """Parse YYYY-MM (or YYYY-MM-DD) into the first day of that month; defaults to current month."""
    if not month:
        return date.today().replace(day=1)
    cleaned = month.strip()
    if len(cleaned) == 7:
        cleaned = f"{cleaned}-01"
    try:
        return date.fromisoformat(cleaned).replace(day=1)
    except ValueError:
        return date.today().replace(day=1)


def next_month_start(month_start: date) -> date:
    if month_start.month == 12:
        return date(month_start.year + 1, 1, 1)
    return date(month_start.year, month_start.month + 1, 1)


def serialize_value(val: Any) -> Any:
    if isinstance(val, Decimal):
        return float(val)
    if isinstance(val, (datetime, date, time)):
        return val.isoformat()
    if isinstance(val, list):
        return [serialize_value(v) for v in val]
    if isinstance(val, dict):
        return {k: serialize_value(v) for k, v in val.items()}
    return val


def serialize_row(row: dict[str, Any] | None) -> dict[str, Any] | None:
    if row is None:
        return None
    return {k: serialize_value(v) for k, v in row.items()}


def serialize_rows(rows: list[dict[str, Any]]) -> list[dict[str, Any]]:
    return [serialize_row(r) or {} for r in rows]
