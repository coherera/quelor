"""Tests for quelor_client.observe_response (provider headers to /v1/observe).

Header shapes come from the providers' documentation:
GitHub: https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api
Anthropic: https://docs.anthropic.com/en/api/rate-limits
OpenAI: https://platform.openai.com/docs/guides/rate-limits
"""

import unittest
import urllib.error
import urllib.request

from test_client import FakeDaemon  # also puts src/ on sys.path

from quelor_client import Client, Degraded, Feedback, observe_response

NOW = 1_700_000_000.0  # 2023-11-14T22:13:20Z
IN_60S = "2023-11-14T22:14:20Z"


class ObserveResponseTests(unittest.TestCase):
    def check(self, status, headers, wait, sent_status=None):
        """A limit is reported once, with exactly this wait (None: no wait sent)."""
        with self.subTest(status=status, headers=headers), FakeDaemon() as d:
            d.reply("/v1/observe", 204, b"")
            got = observe_response(Client(d.url, holder="a", _now=lambda: NOW), "api", status, headers)
            body = {"holder_id": "a", "resource": "api", "http_status": sent_status or status}
            if wait is not None:
                body["retry_after_seconds"] = wait
            self.assertEqual([(p, b) for p, b, _ in d.seen], [("/v1/observe", body)])
            self.assertEqual(got, Feedback(wait))

    def test_provider_shapes(self):
        self.check(429, {"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": str(int(NOW) + 30)}, 30.0)
        self.check(429, {"retry-after": "5", "anthropic-ratelimit-requests-reset": IN_60S}, 5.0)
        self.check(503, {"anthropic-ratelimit-requests-reset": IN_60S}, 60.0)
        self.check(429, {"anthropic-ratelimit-tokens-reset": "2023-11-14T22:14:20.123456789+00:00"}, 60.123456)
        for raw, wait in (("1s", 1.0), ("6m0s", 360.0), ("1h2m3s", 3723.0), ("20ms", 0.02)):
            self.check(429, {"x-ratelimit-reset-requests": raw}, wait)

    def test_the_exhausted_limit_picks_the_reset(self):
        self.check(429, {"x-ratelimit-remaining-requests": "59", "x-ratelimit-reset-requests": "1s",
                         "x-ratelimit-remaining-tokens": "0", "x-ratelimit-reset-tokens": "6m0s"}, 360.0)
        self.check(429, {"anthropic-ratelimit-requests-remaining": "0", "anthropic-ratelimit-requests-reset": IN_60S,
                         "anthropic-ratelimit-tokens-remaining": "900",
                         "anthropic-ratelimit-tokens-reset": "2023-11-14T23:00:00Z"}, 60.0)
        # Nothing says which limit was hit: wait for the latest.
        self.check(429, {"x-ratelimit-reset-requests": "1s", "x-ratelimit-reset-tokens": "9s"}, 9.0)
        # Quota left over: that reset is not why we were refused.
        self.check(429, {"x-ratelimit-remaining": "12", "x-ratelimit-reset": str(int(NOW) + 3000)}, None)

    def test_retry_after_http_date(self):
        self.check(429, {"Retry-After": "Tue, 14 Nov 2023 22:15:20 GMT"}, 120.0)

    def test_unusable_retry_after_falls_through_to_reset(self):
        for bad in ("soon", "", "-5", "inf", "nan", "1e3", "1_000", "9" * 400, "86401", "0", IN_60S,
                    "Tue, 14 Nov 2023 22:00:00 GMT"):
            self.check(429, {"retry-after": bad, "x-ratelimit-reset": "45"}, 45.0)

    def test_nothing_usable_is_reported_not_guessed(self):
        self.check(429, {}, None)
        self.check(503, {}, None)
        # Past, over the daemon's 24h maximum (also a millisecond epoch), no time zone.
        for bad in ("bogus", "-1", "inf", "nan", "1699999999", "1700000000000", "25h", "2023-11-14T22:14:20"):
            self.check(429, {"x-ratelimit-reset": bad}, None)

    def test_rate_limit_403_is_reported_as_429(self):
        self.check(403, {"x-ratelimit-remaining": "0", "x-ratelimit-reset": str(int(NOW) + 90)}, 90.0, 429)
        self.check(403, {"retry-after": "60", "x-ratelimit-remaining": "4999"}, 60.0, 429)

    def test_non_limits_send_nothing(self):
        for status, headers in ((200, {"retry-after": "5", "x-ratelimit-remaining": "0"}), (500, {}),
                                (403, {}), (403, {"x-ratelimit-remaining": "4999", "x-ratelimit-reset": "60"})):
            with self.subTest(status=status, headers=headers), FakeDaemon() as d:
                self.assertIsNone(observe_response(Client(d.url, holder="a"), "api", status, headers))
                self.assertEqual(d.seen, [])

    def test_a_failed_report_raises(self):
        with FakeDaemon() as d:
            d.reply("/v1/observe", 500, {"error": "boom"})
            with self.assertRaises(Degraded):
                observe_response(Client(d.url, holder="a"), "api", 429, {})

    def test_end_to_end_from_a_urllib_error(self):
        with FakeDaemon() as provider, FakeDaemon() as d:
            provider.reply("/v1/messages", 429, {}, headers={"Retry-After": "7"})
            d.reply("/v1/observe", 204, b"")
            with self.assertRaises(urllib.error.HTTPError) as cm:
                urllib.request.urlopen(provider.url + "/v1/messages", data=b"{}", timeout=5)
            with cm.exception as e:
                got = observe_response(Client(d.url, holder="agent", token="t0k"), "model_credits", e.code, e.headers)
            self.assertEqual(got, Feedback(7.0))
            self.assertEqual(d.seen, [("/v1/observe", {"holder_id": "agent", "resource": "model_credits",
                                                       "http_status": 429, "retry_after_seconds": 7.0},
                                       "Bearer t0k")])


if __name__ == "__main__":
    unittest.main()
