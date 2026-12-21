"""Whether the main meter is being read, and so overload protection works."""

import time

# The monitor polls every 15 s; allow for a poll delayed by throttling cars.
_MAX_READING_AGE_SECS = 60

_last_ok_at: float | None = None


def record(*, ok: bool) -> None:
    """Record the outcome of one main meter reading."""
    global _last_ok_at
    _last_ok_at = time.monotonic() if ok else None


def overload_protection_active(*, monitor_active: bool) -> bool:
    """Whether the monitor runs and its latest reading worked and is recent."""
    return (
        monitor_active
        and _last_ok_at is not None
        and time.monotonic() - _last_ok_at < _MAX_READING_AGE_SECS
    )
