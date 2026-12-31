"""A small client for the quelord lease API.

Standard library only. The contract is the one the Go CLI uses:

* ADMIT gives you a lease; run the work, then settle it.
* DEFER or SHED means do not run now. ``Deferred`` carries ``wake_at``.
* DENY is a definite refusal (bad token, unknown resource). ``Denied``.
* Anything that is not an answer from the daemon (unreachable, 5xx,
  unreadable body, an admit with no lease) is ``Degraded``. Degraded is
  never treated as an admit.

Typical use in an agent loop::

    from quelor_client import Client

    q = Client("http://127.0.0.1:8080", holder="agent-7")
    with q.lease("session-123", {"model_credits": 2000}, wait=600) as lease:
        result = run_agent_session()
        lease.consumed = {"model_credits": result.tokens_used}

The token is read from the ``QUELOR_TOKEN`` environment variable unless you
pass ``token=``.
"""

from __future__ import annotations

import http.client
import json
import os
import time
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from datetime import datetime, timezone
from typing import Callable, Dict, List, Optional, Tuple

__all__ = [
    "Client",
    "Lease",
    "QuelorError",
    "Deferred",
    "Denied",
    "Degraded",
    "Feedback",
    "observe_response",
    "PRIORITIES",
]

__version__ = "0.1.0"

PRIORITIES = (
    "operator-directive",
    "release-critical",
    "change",
    "scheduled",
    "maintenance",
)


class QuelorError(Exception):
    """Base class. ``reason`` is the daemon's reason string when there is one."""

    def __init__(self, reason: str, *, decision_ref: str = "") -> None:
        super().__init__(reason)
        self.reason = reason
        self.decision_ref = decision_ref


class Deferred(QuelorError):
    """DEFER or SHED: do not run now. ``wake_at`` is a hint, or None."""

    def __init__(self, reason: str, *, kind: str = "DEFER", wake_at: Optional[datetime] = None,
                 decision_ref: str = "") -> None:
        super().__init__(reason, decision_ref=decision_ref)
        self.kind = kind
        self.wake_at = wake_at


class Denied(QuelorError):
    """DENY: a definite refusal. Retrying the same request will not help."""


class Degraded(QuelorError):
    """No usable answer from the daemon. Never treat this as an admit."""


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """A followed redirect would carry the bearer token to another host."""

    def redirect_request(self, *args):
        return None


_OPENER = urllib.request.build_opener(_NoRedirect)


def _no_repeats(pairs: list) -> dict:
    out = dict(pairs)
    if len(out) != len(pairs):
        raise ValueError("repeated field")
    return out


def _parse_lease(lease: object, dref: str) -> Tuple[str, Dict[str, int], Optional[datetime]]:
    """Check the id, declared and expires_at of a lease in a reply."""
    if not isinstance(lease, dict):
        raise Degraded("admit-without-lease", decision_ref=dref)
    lid = lease.get("id")
    if not (isinstance(lid, str) and lid and lid.isprintable() and not any(c.isspace() for c in lid)):
        raise Degraded("admit-without-lease", decision_ref=dref)
    declared = {} if lease.get("declared") is None else lease["declared"]
    expires = lease.get("expires_at")
    expires_at = _parse_time(expires)
    if (not isinstance(declared, dict) or any(type(n) is not int for n in declared.values())
            or (expires is not None and expires_at is None)):
        raise Degraded("malformed lease", decision_ref=dref)
    return lid, declared, expires_at


def _parse_time(v: Optional[str]) -> Optional[datetime]:
    if not v or not isinstance(v, str):
        return None
    s = v.strip()
    if s.endswith("Z"):
        s = s[:-1] + "+00:00"
    # Go emits up to nine fractional digits; Python takes six.
    if "." in s:
        head, rest = s.split(".", 1)
        frac = ""
        i = 0
        while i < len(rest) and rest[i].isdigit():
            frac += rest[i]
            i += 1
        s = head + "." + frac[:6].ljust(6, "0") + rest[i:]
    try:
        return datetime.fromisoformat(s)
    except ValueError:
        return None


@dataclass
class Lease:
    """A granted lease. Settle it exactly once; the context manager does."""

    id: str
    unit_id: str
    holder_id: str
    declared: Dict[str, int]
    expires_at: Optional[datetime]
    decision_ref: str
    client: "Client" = field(repr=False, compare=False)
    consumed: Optional[Dict[str, int]] = None
    settled: bool = False

    def renew(self, delta: Optional[Dict[str, int]] = None) -> "Lease":
        return self.client.renew(self, delta)

    def settle(self, *, exit_code: Optional[int] = None, http_status: int = 0, timed_out: bool = False,
               consumed: Optional[Dict[str, int]] = None) -> dict:
        return self.client.settle(self, exit_code=exit_code, http_status=http_status, timed_out=timed_out,
                                  consumed=consumed if consumed is not None else self.consumed)

    def __enter__(self) -> "Lease":
        return self

    def __exit__(self, exc_type, exc, tb) -> None:
        if self.settled:
            return
        # A failure to settle must never replace the work's own exception.
        try:
            self.settle(exit_code=0 if exc_type is None else 1)
        except Exception:
            if exc_type is None:
                raise


class Client:
    """A quelord client for one holder."""

    def __init__(self, url: Optional[str] = None, *, holder: str, token: Optional[str] = None,
                 tenant: str = "default", timeout: float = 10.0,
                 _sleep: Callable[[float], None] = time.sleep,
                 _now: Callable[[], float] = time.time) -> None:
        base = (url or os.environ.get("QUELOR_URL", "")).strip().rstrip("/")
        if not base:
            raise ValueError("url is required (or set QUELOR_URL)")
        if not holder.strip():
            raise ValueError("holder is required")
        self.url = base
        self.holder = holder.strip()
        self.token = (token if token is not None else os.environ.get("QUELOR_TOKEN", "")).strip()
        if not all("!" <= c <= "~" for c in self.token):
            raise ValueError("token must be printable ASCII with no whitespace")
        self.tenant = tenant
        self.timeout = timeout
        self._sleep = _sleep
        self._now = _now

    # -- transport -------------------------------------------------------

    def _safe(self, text: object) -> str:
        """Text for an exception: whatever the peer echoed, without the token."""
        return str(text).replace(self.token, "***") if self.token else str(text)

    def _send(self, path: str, body: dict) -> Tuple[int, str, bytes]:
        data = json.dumps(body).encode()
        req = urllib.request.Request(self.url + path, data=data, method="POST")
        req.add_header("Content-Type", "application/json")
        req.add_header("User-Agent", "quelor-python/" + __version__)
        if self.token:
            req.add_header("Authorization", "Bearer " + self.token)
        try:
            try:
                with _OPENER.open(req, timeout=self.timeout) as resp:
                    return resp.status, resp.reason, resp.read(1 << 20)
            except urllib.error.HTTPError as e:
                with e:
                    return e.code, e.reason, e.read(1 << 20)
        except (urllib.error.URLError, http.client.HTTPException, OSError, ValueError) as e:
            raise Degraded(self._safe(f"unreachable: {e}")) from None

    def _post(self, path: str, body: dict) -> dict:
        """The body of a 200. A DENY on a 401 raises Denied; all else is Degraded."""
        status, why, raw = self._send(path, body)
        try:
            out = json.loads(raw, object_pairs_hook=_no_repeats)
        except (ValueError, RecursionError):
            out = None
        if not isinstance(out, dict):
            if status == 200:
                raise Degraded("unreadable response")
            out = {}
        if status == 200:
            return out
        v = out.get("verdict")
        if status == 401 and isinstance(v, dict) and v.get("kind") == "DENY":
            raise Denied(self._safe(v.get("reason", "")), decision_ref=out.get("decision_ref", ""))
        raise Degraded(self._safe(f"http {status}: {out.get('error') or why}"))

    @staticmethod
    def _verdict(out: dict) -> dict:
        v = out.get("verdict")
        if not isinstance(v, dict) or v.get("kind") not in ("ADMIT", "DEFER", "SHED", "DENY"):
            raise Degraded("response has no verdict")
        return v

    def _raise_refusal(self, v: dict, dref: str) -> None:
        kind, reason = v["kind"], self._safe(v.get("reason", ""))
        if kind in ("DEFER", "SHED"):
            raise Deferred(reason, kind=kind, wake_at=_parse_time(v.get("wake_at")), decision_ref=dref)
        if kind == "DENY":
            raise Denied(reason, decision_ref=dref)

    # -- API -------------------------------------------------------------

    def acquire(self, unit: str, demands: Dict[str, int], *, priority: Optional[str] = None,
                coalesce_key: str = "", wait: float = 0.0, poll: float = 5.0) -> Lease:
        """Lease ``demands`` for ``unit``. With ``wait`` > 0, keep asking on a
        deferral until admitted or out of time; a degraded answer is raised at
        once, never retried into an admit."""
        if not unit:
            raise ValueError("unit is required")
        if not demands or any(int(n) <= 0 for n in demands.values()):
            raise ValueError("demands must be non-empty and positive")
        if priority is not None and priority not in PRIORITIES:
            raise ValueError(f"unknown priority {priority!r}")
        if wait < 0 or poll <= 0:
            raise ValueError("wait must be >= 0 and poll > 0")
        env = {
            "unit_id": unit,
            "tenant_id": self.tenant,
            "holder_id": self.holder,
            "demands": {k: int(n) for k, n in demands.items()},
        }
        if priority:
            env["priority"] = priority
        if coalesce_key:
            env["coalesce_key"] = coalesce_key
        deadline = self._now() + wait
        while True:
            out = self._post("/v1/lease/acquire", {"envelope": env})
            v = self._verdict(out)
            dref = out.get("decision_ref", "")
            if v["kind"] == "ADMIT":
                lease = out.get("lease")
                lid, declared, expires_at = _parse_lease(lease, dref)
                unit_id = lease.get("unit_id", unit)
                if not isinstance(unit_id, str):
                    raise Degraded("malformed lease", decision_ref=dref)
                return Lease(
                    id=lid,
                    unit_id=unit_id,
                    holder_id=self.holder,
                    declared=declared,
                    expires_at=expires_at,
                    decision_ref=dref,
                    client=self,
                )
            try:
                self._raise_refusal(v, dref)
            except Deferred as d:
                left = deadline - self._now()
                if d.kind != "DEFER" or left <= 0:
                    raise
                step = poll
                if d.wake_at is not None:
                    until = d.wake_at.timestamp() - self._now()
                    if until > 0:
                        step = until
                self._sleep(min(step, left))

    def lease(self, unit: str, demands: Dict[str, int], **kw) -> Lease:
        """Same as ``acquire``; reads better in a ``with`` statement."""
        return self.acquire(unit, demands, **kw)

    def renew(self, lease: Lease, delta: Optional[Dict[str, int]] = None) -> Lease:
        body: dict = {"lease_id": lease.id, "holder_id": self.holder}
        if delta:
            body["delta"] = {k: int(n) for k, n in delta.items()}
        out = self._post("/v1/lease/renew", body)
        v = self._verdict(out)
        dref = out.get("decision_ref", "")
        if v["kind"] != "ADMIT":
            self._raise_refusal(v, dref)
        lid, declared, expires_at = _parse_lease(out.get("lease"), dref)
        if lid != lease.id:
            raise Degraded("renew answered for another lease", decision_ref=dref)
        lease.expires_at = expires_at or lease.expires_at
        lease.declared = declared or lease.declared
        return lease

    def settle(self, lease: Lease, *, exit_code: Optional[int] = None, http_status: int = 0,
               timed_out: bool = False, consumed: Optional[Dict[str, int]] = None) -> dict:
        body: dict = {"lease_id": lease.id, "holder_id": self.holder}
        if consumed:
            body["consumed"] = {k: int(n) for k, n in consumed.items()}
        if exit_code is not None or http_status or timed_out:
            outcome: dict = {"exit_code": int(exit_code or 0)}
            if http_status:
                outcome["http_status"] = int(http_status)
            if timed_out:
                outcome["timed_out"] = True
            body["outcome"] = outcome
        out = self._post("/v1/lease/settle", body)
        if out.get("lease_id") != lease.id:
            raise Degraded("unreadable settle response")
        lease.settled = True
        return out

    def observe(self, resource: str, http_status: int, retry_after_seconds: Optional[float] = None) -> None:
        """Report an upstream status (for example a 429) so quelord backs off."""
        body: dict = {"holder_id": self.holder, "resource": resource, "http_status": int(http_status)}
        if retry_after_seconds is not None:
            body["retry_after_seconds"] = float(retry_after_seconds)
        status, why, _ = self._send("/v1/observe", body)
        if status != 204:
            raise Degraded(self._safe(f"http {status}: {why}"))


from .ratelimit import Feedback, observe_response  # noqa: E402
