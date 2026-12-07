"""Tests for quelor_client.

Unit tests run against a small fake daemon. The integration tests start a real
quelord when QUELORD_BIN points at a built binary, and are skipped otherwise:

    go build -o /tmp/quelord ./cmd/quelord
    QUELORD_BIN=/tmp/quelord python -m unittest discover -s clients/python/tests
"""

import json
import os
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "src"))

from quelor_client import Client, Deferred, Degraded, Denied  # noqa: E402


class _Fake(BaseHTTPRequestHandler):
    """Replies with whatever the test put in server.replies[path]."""

    def log_message(self, *a):
        pass

    def do_POST(self):
        n = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(n) or b"{}")
        self.server.seen.append((self.path, body, self.headers.get("Authorization", "")))
        status, payload = self.server.replies[self.path].pop(0)
        raw = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(raw)


class FakeDaemon:
    def __enter__(self):
        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), _Fake)
        self.srv.replies = {}
        self.srv.seen = []
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.url = "http://127.0.0.1:%d" % self.srv.server_address[1]
        return self

    def reply(self, path, status, payload):
        self.srv.replies.setdefault(path, []).append((status, payload))

    @property
    def seen(self):
        return self.srv.seen

    def __exit__(self, *a):
        self.srv.shutdown()
        self.srv.server_close()


ADMIT = {"verdict": {"kind": "ADMIT"}, "decision_ref": "d1",
         "lease": {"id": "L1", "unit_id": "u", "declared": {"slots": 1},
                   "expires_at": "2026-12-05T00:00:00.123456789Z"}}
DEFER = {"verdict": {"kind": "DEFER", "reason": "insufficient:slots"}, "decision_ref": "d2"}
SETTLED = {"lease_id": "L1", "declared": {"slots": 1}, "consumed": {"slots": 1}, "delta": {}, "duplicate": False}


class UnitTests(unittest.TestCase):
    def test_admit_and_context_manager_settles(self):
        with FakeDaemon() as d:
            d.reply("/v1/lease/acquire", 200, ADMIT)
            d.reply("/v1/lease/settle", 200, SETTLED)
            c = Client(d.url, holder="agent", token="t0k")
            with c.lease("u", {"slots": 1}, priority="maintenance") as lease:
                self.assertEqual(lease.id, "L1")
                self.assertEqual(lease.expires_at.year, 2026)
                lease.consumed = {"slots": 1}
            self.assertTrue(lease.settled)
            path, body, auth = d.seen[0]
            self.assertEqual(body["envelope"]["priority"], "maintenance")
            self.assertEqual(auth, "Bearer t0k")
            path, body, _ = d.seen[1]
            self.assertEqual(path, "/v1/lease/settle")
            self.assertEqual(body["outcome"], {"exit_code": 0})
            self.assertEqual(body["consumed"], {"slots": 1})

    def test_failed_work_settles_as_failure_and_reraises(self):
        with FakeDaemon() as d:
            d.reply("/v1/lease/acquire", 200, ADMIT)
            d.reply("/v1/lease/settle", 200, SETTLED)
            c = Client(d.url, holder="agent")
            with self.assertRaises(RuntimeError):
                with c.lease("u", {"slots": 1}):
                    raise RuntimeError("boom")
            self.assertEqual(d.seen[1][1]["outcome"], {"exit_code": 1})

    def test_bad_consumed_never_hides_the_work_error(self):
        with FakeDaemon() as d:
            d.reply("/v1/lease/acquire", 200, ADMIT)
            c = Client(d.url, holder="agent")
            with self.assertRaises(RuntimeError):
                with c.lease("u", {"slots": 1}) as lease:
                    lease.consumed = {"slots": "lots"}   # settle will fail on int()
                    raise RuntimeError("work failed")

    def test_defer_raises_with_wake(self):
        with FakeDaemon() as d:
            defer = json.loads(json.dumps(DEFER))
            defer["verdict"]["wake_at"] = "2026-12-05T01:02:03Z"
            d.reply("/v1/lease/acquire", 200, defer)
            with self.assertRaises(Deferred) as cm:
                Client(d.url, holder="a").acquire("u", {"slots": 1})
            self.assertEqual(cm.exception.reason, "insufficient:slots")
            self.assertEqual(cm.exception.wake_at.hour, 1)

    def test_wait_retries_defer_then_admits(self):
        with FakeDaemon() as d:
            d.reply("/v1/lease/acquire", 200, DEFER)
            d.reply("/v1/lease/acquire", 200, DEFER)
            d.reply("/v1/lease/acquire", 200, ADMIT)
            slept = []
            c = Client(d.url, holder="a", _sleep=slept.append)
            lease = c.acquire("u", {"slots": 1}, wait=60, poll=2)
            self.assertEqual(lease.id, "L1")
            self.assertEqual(slept, [2, 2])

    def test_shed_is_not_retried(self):
        with FakeDaemon() as d:
            d.reply("/v1/lease/acquire", 200, {"verdict": {"kind": "SHED", "reason": "superseded"}})
            with self.assertRaises(Deferred) as cm:
                Client(d.url, holder="a", _sleep=lambda s: None).acquire("u", {"slots": 1}, wait=60)
            self.assertEqual(cm.exception.kind, "SHED")
            self.assertEqual(len(d.seen), 1)

    def test_deny_and_401(self):
        with FakeDaemon() as d:
            d.reply("/v1/lease/acquire", 401, {"verdict": {"kind": "DENY", "reason": "unauthenticated-holder"}})
            with self.assertRaises(Denied) as cm:
                Client(d.url, holder="a").acquire("u", {"slots": 1})
            self.assertEqual(cm.exception.reason, "unauthenticated-holder")

    def test_degraded_never_admits(self):
        cases = [
            (500, {"error": "boom"}),
            (200, b"not json"),
            (200, {"verdict": {"kind": "MAYBE"}}),
            (200, {"verdict": {"kind": "ADMIT"}}),  # admit without a lease
        ]
        for status, payload in cases:
            with self.subTest(payload=payload), FakeDaemon() as d:
                d.reply("/v1/lease/acquire", status, payload)
                with self.assertRaises(Degraded):
                    Client(d.url, holder="a", _sleep=lambda s: None).acquire("u", {"slots": 1}, wait=60)
                self.assertEqual(len(d.seen), 1, "a degraded answer must not be retried")

    def test_unreachable_is_degraded(self):
        s = socket.socket()
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
        s.close()
        with self.assertRaises(Degraded):
            Client("http://127.0.0.1:%d" % port, holder="a", timeout=2).acquire("u", {"slots": 1}, wait=30)

    def test_input_validation(self):
        c = Client("http://127.0.0.1:1", holder="a")
        for kw in ({"unit": "", "demands": {"s": 1}}, {"unit": "u", "demands": {}},
                   {"unit": "u", "demands": {"s": 0}}, {"unit": "u", "demands": {"s": 1}, "priority": "urgent"}):
            with self.subTest(kw=kw), self.assertRaises(ValueError):
                c.acquire(**kw)
        with self.assertRaises(ValueError):
            Client("http://127.0.0.1:1", holder=" ")


def _free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


@unittest.skipUnless(os.environ.get("QUELORD_BIN"), "set QUELORD_BIN to a built quelord to run")
class IntegrationTests(unittest.TestCase):
    def setUp(self):
        port = _free_port()
        self.dir = tempfile.TemporaryDirectory()
        cfg = os.path.join(self.dir.name, "q.yaml")
        with open(cfg, "w") as f:
            f.write("listen: 127.0.0.1:%d\nresources:\n  - id: runner_slots\n"
                    "    capacity_model: lease\n    capacity: 1\n" % port)
        self.proc = subprocess.Popen([os.environ["QUELORD_BIN"], "-config", cfg],
                                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.url = "http://127.0.0.1:%d" % port
        for _ in range(100):
            try:
                socket.create_connection(("127.0.0.1", port), timeout=0.1).close()
                break
            except OSError:
                time.sleep(0.05)

    def tearDown(self):
        self.proc.terminate()
        self.proc.wait(5)
        self.dir.cleanup()

    def test_slot_is_exclusive_and_released(self):
        c = Client(self.url, holder="ci")
        with c.lease("a", {"runner_slots": 1}) as lease:
            self.assertTrue(lease.id)
            with self.assertRaises(Deferred):
                c.acquire("b", {"runner_slots": 1})
            lease.renew()
        b = c.acquire("b", {"runner_slots": 1})
        self.assertTrue(b.id)
        out = b.settle(exit_code=0)
        self.assertEqual(out["lease_id"], b.id)

    def test_unknown_resource_is_denied(self):
        with self.assertRaises(Denied):
            Client(self.url, holder="ci").acquire("x", {"nope": 1})

    def test_wait_admits_when_freed(self):
        c = Client(self.url, holder="ci")
        a = c.acquire("a", {"runner_slots": 1})
        threading.Timer(0.3, lambda: a.settle(exit_code=0)).start()
        b = c.acquire("b", {"runner_slots": 1}, wait=5, poll=0.05)
        self.assertTrue(b.id)


if __name__ == "__main__":
    unittest.main()
