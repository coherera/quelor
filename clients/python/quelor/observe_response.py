"""Turn provider rate-limit response headers into ``observe()`` calls."""

from __future__ import annotations

import re
import time
from datetime import datetime, timezone
from email.utils import parsedate_to_datetime
from typing import Callable, Mapping, Optional

from .client import observe as default_observe

ObserveFn = Callable[..., None]

_DURATION_RE = re.compile(r"^\s*(\d+(?:\.\d+)?)\s*([smhd])\s*$", re.IGNORECASE)

# Prefer Retry-After, then common reset headers (GitHub / OpenAI / Anthropic).
_RESET_HEADER_NAMES = (
    "x-ratelimit-reset",
    "x-ratelimit-reset-requests",
    "x-ratelimit-reset-tokens",
    "anthropic-ratelimit-requests-reset",
    "anthropic-ratelimit-tokens-reset",
    "anthropic-ratelimit-input-tokens-reset",
    "anthropic-ratelimit-output-tokens-reset",
)


def _normalize_headers(headers: Mapping[str, str]) -> dict[str, str]:
    return {str(k).lower(): str(v).strip() for k, v in headers.items()}


def _parse_duration_seconds(value: str) -> Optional[float]:
    match = _DURATION_RE.match(value)
    if match is None:
        return None
    amount = float(match.group(1))
    unit = match.group(2).lower()
    return amount * {"s": 1.0, "m": 60.0, "h": 3600.0, "d": 86400.0}[unit]


def _parse_absolute_seconds(value: str, *, now: float) -> Optional[float]:
    """Parse a reset/retry value into seconds-from-now, or None if unparsable."""
    if not value:
        return None

    # Plain integer / float: seconds delta, or Unix epoch if clearly absolute.
    try:
        numeric = float(value)
    except ValueError:
        numeric = None
    if numeric is not None:
        if numeric >= 1_000_000_000:  # Unix timestamp (sec)
            return max(0.0, numeric - now)
        if numeric >= 0:
            return numeric
        return None

    duration = _parse_duration_seconds(value)
    if duration is not None:
        return duration

    # RFC 3339 / ISO-8601 (Anthropic ratelimit reset).
    iso = value.replace("Z", "+00:00") if value.endswith("Z") else value
    try:
        dt = datetime.fromisoformat(iso)
    except ValueError:
        dt = None
    if dt is not None:
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=timezone.utc)
        return max(0.0, dt.timestamp() - now)

    # HTTP-date (Retry-After).
    try:
        dt = parsedate_to_datetime(value)
    except (TypeError, ValueError, IndexError):
        return None
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=timezone.utc)
    return max(0.0, dt.timestamp() - now)


def parse_retry_after_seconds(
    headers: Mapping[str, str],
    *,
    now: Optional[float] = None,
) -> Optional[float]:
    """Read retry timing from provider headers.

    Unknown or unparsable values yield ``None`` — never a guessed delay.
    """

    clock = time.time() if now is None else now
    normalized = _normalize_headers(headers)

    retry_after = normalized.get("retry-after")
    if retry_after is not None:
        parsed = _parse_absolute_seconds(retry_after, now=clock)
        if parsed is not None:
            return parsed

    for name in _RESET_HEADER_NAMES:
        raw = normalized.get(name)
        if raw is None:
            continue
        parsed = _parse_absolute_seconds(raw, now=clock)
        if parsed is not None:
            return parsed

    return None


def observe_response(
    resource: str,
    status: int,
    headers: Mapping[str, str],
    *,
    observe_fn: Optional[ObserveFn] = None,
    now: Optional[float] = None,
) -> None:
    """Feed rate-limit headers into ``observe()`` after a limiting response.

    Calls ``observe`` only for HTTP 429 or 503. A success status such as 200
    never observes. When headers are missing or unparsable,
    ``retry_after_seconds`` is omitted as ``None`` (no guess).
    """

    if status not in (429, 503):
        return

    retry_after_seconds = parse_retry_after_seconds(headers, now=now)
    sink = default_observe if observe_fn is None else observe_fn
    sink(resource, retry_after_seconds=retry_after_seconds)
