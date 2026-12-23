"""Report a provider's rate-limit response to quelord."""

from __future__ import annotations

import re
from email.utils import parsedate_to_datetime
from typing import Dict, List, Mapping, NamedTuple, Optional, Tuple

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
_REMAINING = tuple(name.replace("reset", "remaining") for name in _RESETS)
_NUMBER = re.compile(r"\d+(\.\d+)?", re.ASCII)
_COUNT = re.compile(r"\+?\d+(\.\d+)?", re.ASCII)
_HTTP_DATE = re.compile(r"[A-Z][a-z]{2}, \d{2} [A-Z][a-z]{2} \d{4} \d{2}:\d{2}:\d{2} GMT", re.ASCII)
_N = r"(\d+(?:\.\d+)?)"
_DURATION = re.compile(rf"(?:{_N}h)?(?:{_N}m)?(?:{_N}s)?(?:{_N}ms)?", re.ASCII)  # OpenAI: "6m0s", "20ms"
_UNITS = (3600.0, 60.0, 1.0, 0.001)


class Feedback(NamedTuple):
    """What was reported.

    ``retry_after_seconds`` is None if no wait was sent. ``unread`` names the
    rate-limit headers that were present but could not be read.
    """

    retry_after_seconds: Optional[float]
    unread: Tuple[str, ...] = ()


def _clamp(seconds: float) -> float:
    """0 if the time has passed; a wait over the daemon's maximum becomes the maximum."""
    return round(min(max(seconds, 0.0), _MAX_WAIT), 6)


def _retry_after(value: str, now: float) -> Optional[float]:
    """Delay seconds or an HTTP-date. None if unreadable."""
    if _NUMBER.fullmatch(value):
        return _clamp(float(value))
    if not _HTTP_DATE.fullmatch(value):
        return None
    try:
        return _clamp(parsedate_to_datetime(value).timestamp() - now)
    except (TypeError, ValueError, OverflowError):
        return None


def _reset(value: str, now: float) -> Optional[float]:
    """Unix time (GitHub), seconds, a duration (OpenAI) or RFC 3339 (Anthropic). None if unreadable."""
    if _NUMBER.fullmatch(value):
        n = float(value)
        if n >= 1e11:  # not seconds: a millisecond epoch would read as a wait of centuries
            return None
        return _clamp(n - now if n >= 1e9 else n)
    parts = _DURATION.fullmatch(value)
    if value and parts:
        return _clamp(sum(float(n) * u for n, u in zip(parts.groups(), _UNITS) if n))
    when = _parse_time(value)
    if when is None or when.tzinfo is None:
        return None
    return _clamp(when.timestamp() - now)


def _spent(value: str, _now: float) -> Optional[bool]:
    """Whether a remaining count is zero. None if unreadable."""
    return float(value) == 0 if _COUNT.fullmatch(value) else None


def observe_response(client: Client, resource: str, status: int,
                     headers: Mapping[str, str]) -> Optional[Feedback]:
    """Call ``client.observe`` if a provider response says we hit a limit.

    A limit is a 429, a 503, or a 403 with ``retry-after`` or a remaining count
    that is 0 or unreadable (GitHub), which is reported as 429 because the
    daemon does not back off on 403. Returns None, having sent nothing, for any
    other response. That includes a 403 whose counts all show quota left: it is
    a refused permission, and one caller's missing permission must not slow
    down every holder. Raises ``Degraded`` if the report fails.

    A limit is always reported. ``retry-after`` is the provider's own answer, so
    a reset is used only when it gives no wait. Where copies of a header
    conflict, the longest wait that can be read is sent. An unreadable copy is
    named in ``unread``; the readable wait is still sent, because sending none
    would let holders resume sooner.
    """
    found: Dict[str, List[str]] = {}
    for k, v in headers.items():  # an email.message.Message yields a repeated header once per value
        found.setdefault(str(k).strip().lower(), []).append(str(v).strip())
    now = client._now()
    unread = []

    def read(name, parse):
        values = [parse(v, now) for v in found.get(name, ())]
        if None in values and name not in unread:
            unread.append(name)
        return values

    if isinstance(status, bool) or not isinstance(status, int):
        raise ValueError("status must be an int, got %r" % (status,))
    if status == 403:
        left = [spent for name in _REMAINING for spent in read(name, _spent)]
        if "retry-after" in found or True in left or None in left:
            status = 429
    if status not in (429, 503):
        return None

    waits = [w for w in read("retry-after", _retry_after) if w]
    if not waits:
        for name, remaining in zip(_RESETS, _REMAINING):
            # Skip a limit only when every count we got says it has quota left.
            left = read(remaining, _spent)
            if not left or True in left or None in left:
                waits += [w for w in read(name, _reset) if w]
    wait = max(waits, default=None)
    client.observe(resource, status, retry_after_seconds=wait)
    return Feedback(wait, tuple(unread))
