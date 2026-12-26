"""Tests for run.py with scripted sessions and a fake client.

They need no daemon, no API key and no SDK. If claude-agent-sdk is installed,
they use its message types:

    python -m unittest discover -s examples/agents/claude-agent-sdk
"""

import asyncio
import contextlib
import importlib.util
import io
import sys
import types
import unittest
from pathlib import Path
from unittest import mock

if importlib.util.find_spec("claude_agent_sdk") is None:
    sdk = types.ModuleType("claude_agent_sdk")
    for name in ("ClaudeAgentOptions", "RateLimitEvent", "RateLimitInfo", "ResultMessage"):
        setattr(sdk, name, type(name, (types.SimpleNamespace,), {}))
    sdk.ResultError = type("ResultError", (Exception,), {})
    sdk.query = None
    sys.modules["claude_agent_sdk"] = sdk

sys.path.insert(0, str(Path(__file__).resolve().parent))

import run  # noqa: E402
from quelor_client import Deferred, Degraded, Denied, Lease  # noqa: E402


class FakeClient:
    """Grants every lease and records the calls."""

    def __init__(self, renew_error=None):
        self.renew_error = renew_error
        self.renewed = 0
        self.observed = []
        self.settled = []

    def acquire(self, unit, demands):
        return Lease(id="L1", unit_id=unit, holder_id="h", declared=demands, expires_at=None,
                     decision_ref="d1", client=self)

    def renew(self, lease, delta=None):
        self.renewed += 1
        if self.renew_error:
            raise self.renew_error
        return lease

    def observe(self, resource, http_status, retry_after_seconds=None):
        self.observed.append((resource, http_status, retry_after_seconds))

    def settle(self, lease, **outcome):
        lease.settled = True
        self.settled.append(outcome)


def session(client, ask):
    with contextlib.redirect_stdout(io.StringIO()):
        return asyncio.run(run.leased_session(client, "u", "prompt", 100, ask))


class LeasedSession(unittest.TestCase):
    def test_success_settles_the_cost(self):
        q = FakeClient()
        session(q, run.scripted(0.42))
        self.assertEqual(q.observed, [(run.CREDITS, 200, None)])
        self.assertEqual(q.settled, [{"exit_code": 0, "http_status": 0, "timed_out": False,
                                      "consumed": {run.CREDITS: 42, run.SPEND: 42}}])

    def test_missing_cost_reports_no_consumption(self):
        # quelord then counts the whole reservation as used.
        q = FakeClient()
        session(q, run.scripted(None))
        self.assertIsNone(q.settled[0]["consumed"])

    def test_429_is_observed_once_and_only_on_the_credits(self):
        q = FakeClient()
        session(q, run.scripted(0.03, status=429, resets_in=60))
        [(resource, status, retry_after)] = q.observed
        self.assertEqual((resource, status), (run.CREDITS, 429))
        self.assertTrue(50 < retry_after <= 60, retry_after)
        # A status here would count the 429 again, against both budgets.
        self.assertEqual((q.settled[0]["exit_code"], q.settled[0]["http_status"]), (1, 0))

    def test_failed_renewal_stops_the_session(self):
        q = FakeClient(renew_error=Degraded("unreachable"))
        stopped = []

        async def endless(*, prompt, options):
            try:
                await asyncio.sleep(60)
            except asyncio.CancelledError:
                stopped.append(True)
                raise
            yield

        with mock.patch.object(run, "RENEW_EVERY", 0.01), self.assertRaises(Degraded):
            session(q, endless)
        self.assertEqual((q.renewed, stopped), (1, [True]))
        self.assertEqual([s["exit_code"] for s in q.settled], [1])

    def test_lease_is_renewed_while_the_session_runs(self):
        q = FakeClient()

        async def slow(*, prompt, options):
            while q.renewed < 2:
                await asyncio.sleep(0.01)
            async for message in run.scripted(0.1)(prompt=prompt, options=options):
                yield message

        with mock.patch.object(run, "RENEW_EVERY", 0.01):
            session(q, slow)
        self.assertGreaterEqual(q.renewed, 2)
        self.assertEqual(q.settled[0]["exit_code"], 0)


class ExitCodes(unittest.TestCase):
    def test_refusals(self):
        for error, code in ((Deferred("later"), 42), (Degraded("unreachable"), 43), (Denied("bad token"), 44)):
            with self.subTest(code=code):
                client = mock.Mock()
                client.acquire.side_effect = error
                with mock.patch.object(run, "Client", return_value=client), \
                        mock.patch.object(sys, "argv", ["run.py", "prompt"]), \
                        contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                    self.assertEqual(run.main(), code)


if __name__ == "__main__":
    unittest.main()
