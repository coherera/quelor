"""Quelor Python client surface used by response helpers."""

from __future__ import annotations

from typing import Optional


def observe(resource: str, *, retry_after_seconds: Optional[float] = None) -> None:
    """Report provider rate-limit feedback for *resource* to quelord.

    ``observe_response`` calls this after a 429 or 503 so every holder can
    back off. Transport binding (HTTP to quelord) is provided by the
    embedding app or a later client revision; the signature stays stable.
    """

    _ = (resource, retry_after_seconds)
    return None
