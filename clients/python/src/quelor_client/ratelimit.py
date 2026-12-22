"""Report a provider's rate-limit response to quelord."""

from __future__ import annotations

import re
from datetime import timezone
from email.utils import parsedate_to_datetime
from typing import Mapping, NamedTuple, Optional

from . import Client, _parse_time

_MAX_WAIT = 86400.0  # the daemon answers 400 to a longer retry_after_seconds

_RESETS = (
    "x-ratelimit-reset",
    "x-ratelimit-reset-requests",
    "x-ratelimit-reset-tokens",
    "anthropic-ratelimit-requests-reset",
    "anthropic-ratelimit-tokens-reset",
    "anthropic-ratelimit-input-tokens-reset",
    "anthropic-ratelimit-output-tokens-reset",
)
_NUMBER = re.compile(r"\d+(\.\d+)?", re.ASCII)
_PART = re.compile(r"(\d+(?:\.\d+)?)(ms|h|m|s)", re.ASCII)  # OpenAI: "6m0s", "20ms"
_UNITS = {"h": 3600.0, "m": 60.0, "s": 1.0, "ms": 0.001}


class Feedback(NamedTuple):
    """What was reported. ``retry_after_seconds`` is None if no wait was sent."""

    retry_after_seconds: Optional[float]


def _usable(seconds: float) -> Optional[float]:
    """A wait the daemon acts on: above zero, at most its maximum."""
    seconds = round(seconds, 6)
    return seconds if 0 < seconds <= _MAX_WAIT else None


def _retry_after(value: str, now: float) -> Optional[float]:
    """Delay seconds or an HTTP-date."""
    if _NUMBER.fullmatch(value):
        return _usable(float(value))
    try:
        when = parsedate_to_datetime(value)
        if when.tzinfo is None:
            when = when.replace(tzinfo=timezone.utc)
        return _usable(when.timestamp() - now)
    except (TypeError, ValueError, OverflowError):
        return None


def _reset(value: str, now: float) -> Optional[float]:
    """Unix time (GitHub), seconds, a duration (OpenAI) or RFC 3339 (Anthropic)."""
    if _NUMBER.fullmatch(value):
        n = float(value)
        return _usable(n - now if n >= 1e9 else n)
    if _PART.sub("", value) == "":
        return _usable(sum(float(n) * _UNITS[u] for n, u in _PART.findall(value)))
    when = _parse_time(value)
    if when is None or when.tzinfo is None:
        return None
    return _usable(when.timestamp() - now)


def _wait(headers: Mapping[str, str], now: float) -> Optional[float]:
    wait = _retry_after(headers.get("retry-after", ""), now)
    if wait is not None:
        return wait
    waits = []
    for name in _RESETS:
        # A limit with quota left is not the one that refused the call.
        if headers.get(name.replace("reset", "remaining"), "0") == "0":
            waits.append(_reset(headers.get(name, ""), now))
    return max((w for w in waits if w is not None), default=None)


def observe_response(client: Client, resource: str, status: int,
                     headers: Mapping[str, str]) -> Optional[Feedback]:
    """Call ``client.observe`` if a provider response says we hit a limit.

    A limit is a 429, a 503, or a 403 with ``retry-after`` or
    ``x-ratelimit-remaining: 0`` (GitHub), which is reported as 429 because
    the daemon does not back off on 403. Returns None, having sent nothing,
    for any other response. Raises ``Degraded`` if the report fails.
    """
    found = {str(k).lower(): str(v).strip() for k, v in headers.items()}
    if status == 403 and ("retry-after" in found or found.get("x-ratelimit-remaining") == "0"):
        status = 429
    if status not in (429, 503):
        return None
    wait = _wait(found, client._now())
    client.observe(resource, status, retry_after_seconds=wait)
    return Feedback(wait)
