"""Tests for quelor_client.observe_response (provider headers to /v1/observe).

Header shapes come from the providers' documentation:
GitHub: https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api
Anthropic: https://docs.anthropic.com/en/api/rate-limits
OpenAI: https://platform.openai.com/docs/guides/rate-limits
"""

import unittest
import urllib.error
import urllib.request
from email.message import Message

from test_client import FakeDaemon  # also puts src/ on sys.path

from quelor_client import Client, Degraded, Feedback, observe_response

NOW = 1_700_000_000.0  # 2023-11-14T22:13:20Z
IN_60S = "2023-11-14T22:14:20Z"


class ObserveResponseTests(unittest.TestCase):
    def check(self, status, headers, wait, sent_status=None, unread=()):
        """A limit is reported once, with exactly this wait (None: no wait sent)."""
        with self.subTest(status=status, headers=headers), FakeDaemon() as d:
            d.reply("/v1/observe", 204, b"")
            got = observe_response(Client(d.url, holder="a", _now=lambda: NOW), "api", status, headers)
            body = {"holder_id": "a", "resource": "api", "http_status": sent_status or status}
            if wait is not None:
                body["retry_after_seconds"] = wait
            self.assertEqual([(p, b) for p, b, _ in d.seen], [("/v1/observe", body)])
            self.assertEqual(got, Feedback(wait, unread))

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
        # Every count shows quota left: the request needed more than that, so the reset still counts.
        self.check(429, {"x-ratelimit-remaining": "12", "x-ratelimit-reset": str(int(NOW) + 3000)}, 3000.0)
        self.check(429, {"x-ratelimit-remaining-requests": "59", "x-ratelimit-reset-requests": "1s",
                         "x-ratelimit-remaining-tokens": "900", "x-ratelimit-reset-tokens": "6m0s"}, 360.0)

    def test_an_exhausted_github_limit_outlasts_a_short_retry_after(self):
        # GitHub: do not retry before retry-after, and with x-ratelimit-remaining 0 not before x-ratelimit-reset either.
        reset = str(int(NOW) + 3600)
        self.check(429, {"retry-after": "1", "x-ratelimit-remaining": "0", "x-ratelimit-reset": reset}, 3600.0)
        self.check(403, {"retry-after": "1", "x-ratelimit-remaining": "0", "x-ratelimit-reset": reset}, 3600.0, 429)
        self.check(429, {"retry-after": "60", "x-ratelimit-remaining": "0", "x-ratelimit-reset": str(int(NOW) + 5)}, 60.0)
        # Quota left, or an unreadable count: retry-after stands alone.
        self.check(429, {"retry-after": "60", "x-ratelimit-remaining": "4000", "x-ratelimit-reset": reset}, 60.0)
        self.check(429, {"retry-after": "60", "x-ratelimit-remaining": "x", "x-ratelimit-reset": reset}, 60.0,
                   unread=("x-ratelimit-remaining",))
        # OpenAI and Anthropic: retry-after is the time to wait, also when a limit is at 0.
        self.check(429, {"retry-after": "2", "x-ratelimit-remaining-tokens": "0", "x-ratelimit-reset-tokens": "6m0s"}, 2.0)
        self.check(429, {"retry-after": "2", "anthropic-ratelimit-tokens-remaining": "0",
                         "anthropic-ratelimit-tokens-reset": IN_60S}, 2.0)

    def test_a_limit_header_is_known_by_its_shape(self):
        for left, reset in (("x-ratelimit-remaining-minute", "x-ratelimit-reset-minute"),
                            ("x-ratelimit-remaining-hour", "x-ratelimit-reset-hour"),
                            ("ratelimit-remaining", "ratelimit-reset"), ("x-rate-limit-remaining", "x-rate-limit-reset"),
                            ("acme-ratelimit-images-remaining", "acme-ratelimit-images-reset")):
            self.check(403, {left: "0"}, None, 429)
            self.check(403, {left: "0", reset: "60"}, 60.0, 429)
            self.check(403, {reset: "60"}, 60.0, 429)  # no count: nothing says there is quota left
            self.check(429, {left: "0", reset: "60", "x-ratelimit-remaining-day": "9", "x-ratelimit-reset-day": "7h"}, 60.0)
        for name in ("x-remaining", "x-ratelimited-by", "x-reset"):
            with self.subTest(name=name), FakeDaemon() as d:
                self.assertIsNone(observe_response(Client(d.url, holder="a"), "api", 403, {name: "0"}))

    def test_retry_after_in_milliseconds(self):
        self.check(403, {"retry-after-ms": "60000"}, 60.0, 429)
        self.check(429, {"retry-after-ms": "1500", "retry-after": "1"}, 1.5)
        self.check(429, {"retry-after-ms": "soon", "x-ratelimit-reset": "45"}, 45.0, unread=("retry-after-ms",))

    def test_a_403_that_speaks_of_a_limit_without_a_count_is_reported(self):
        for name in ("RateLimit", "Rate-Limit", "X-RateLimit", "x-ratelimit-remainingtokens", "x-ratelimit-used", "ratelimit-policy"):
            self.check(403, {name: '"default";r=0;t=60'}, None, 429)
        for name in ("x-ratelimit-retry-after", "x-ms-retry-after"):
            self.check(403, {name: "60"}, 60.0, 429)
            self.check(403, {name + "-ms": "60000"}, 60.0, 429)

    def test_each_limit_is_judged_by_its_own_count(self):
        spare = {"x-ratelimit-remaining-requests": "59", "x-ratelimit-reset-requests": "1s"}
        self.check(403, dict(spare, **{"x-ratelimit-reset-tokens": "6m0s"}), 360.0, 429)
        # The limit we hit gives no readable reset: the reset of another limit is not our wait.
        self.check(429, dict(spare, **{"x-ratelimit-remaining-tokens": "0", "x-ratelimit-reset-tokens": "bogus"}), None,
                   unread=("x-ratelimit-reset-tokens",))
        self.check(429, dict(spare, **{"x-ratelimit-remaining-tokens": "0"}), None)

    def test_other_spellings(self):
        self.check(429, {"Retry-After": "5, 3600", "x-ratelimit-reset": "1"}, 3600.0)
        self.check(403, {"x-ratelimit-remaining": "9, 0"}, None, 429)
        self.check(403, {"X_RateLimit_Remaining": "0"}, None, 429)

    def test_retry_after_http_date(self):
        self.check(429, {"Retry-After": "Tue, 14 Nov 2023 22:15:20 GMT"}, 120.0)

    def test_retry_after_without_a_wait_falls_through_to_reset(self):
        for past in ("0", "Tue, 14 Nov 2023 22:00:00 GMT"):
            self.check(429, {"retry-after": past, "x-ratelimit-reset": "45"}, 45.0)
        for bad in ("soon", "", "-5", "inf", "nan", "1e3", "1_000", "5, x", "5,", IN_60S,
                    "Tue, 14 Nov 2023 22:15:20 +0000 garbage", "Tue, 99 Nov 2023 22:15:20 GMT"):
            self.check(429, {"retry-after": bad, "x-ratelimit-reset": "45"}, 45.0, unread=("retry-after",))
            self.check(429, {"retry-after": bad}, None, unread=("retry-after",))

    def test_a_wait_over_the_maximum_is_sent_as_the_maximum(self):
        for name, raw in (("retry-after", "86401"), ("retry-after", "9" * 400), ("retry-after", "Tue, 21 Nov 2023 22:15:20 GMT"),
                          ("x-ratelimit-reset", "25h"), ("x-ratelimit-reset", str(int(NOW) + 90000))):
            self.check(429, {name: raw, "x-ratelimit-reset-tokens": "5"}, 86400.0)

    def test_conflicting_headers_never_shorten_the_wait(self):
        for one, two in (("3600", "1"), ("1", "3600")):
            self.check(429, {"Retry-After": one, "retry-after": two}, 3600.0)
            repeated = Message()
            repeated["Retry-After"] = one
            repeated["Retry-After"] = two
            self.check(429, repeated, 3600.0)
        self.check(429, {"Retry-After": "7", "retry-after": "soon"}, 7.0, unread=("retry-after",))
        for one, two in (("0", "50"), ("50", "0")):
            both = {"X-RateLimit-Remaining": one, "x-ratelimit-remaining": two}
            self.check(429, dict(both, **{"x-ratelimit-reset": "30"}), 30.0)
            self.check(403, dict(both, **{"x-ratelimit-reset": "30"}), 30.0, 429)

    def test_any_spelling_of_zero_is_exhausted(self):
        for zero in ("0", "00", "0.0", "+0"):
            self.check(429, {"x-ratelimit-remaining": zero, "x-ratelimit-reset": "3000"}, 3000.0)
            self.check(403, {"x-ratelimit-remaining": zero}, None, 429)

    def test_an_unreadable_remaining_keeps_its_reset(self):
        for bad in ("none", "", "-1"):
            self.check(429, {"x-ratelimit-remaining": bad, "x-ratelimit-reset": "30"}, 30.0,
                       unread=("x-ratelimit-remaining",))

    def test_a_403_with_an_unreadable_remaining_is_reported(self):
        for bad in ("none", "", "0e0", "-0", "0,", "\u0660"):
            self.check(403, {"x-ratelimit-remaining": bad, "x-ratelimit-reset": "30"}, 30.0, 429,
                       unread=("x-ratelimit-remaining",))
            self.check(403, {"x-ratelimit-remaining": bad}, None, 429, unread=("x-ratelimit-remaining",))

    def test_a_status_that_is_not_an_int_is_refused(self):
        for status in ("429", 429.0, None, True):
            with self.subTest(status=status), FakeDaemon() as d:
                with self.assertRaises(ValueError):
                    observe_response(Client(d.url, holder="a"), "api", status, {})
                self.assertEqual(d.seen, [])

    def test_nothing_usable_is_reported_not_guessed(self):
        self.check(429, {}, None)
        self.check(503, {}, None)
        self.check(429, {"x-ratelimit-reset": "1699999999"}, None)  # past
        # Not a wait, a millisecond epoch, no time zone, units out of order or repeated.
        for bad in ("bogus", "", "-1", "inf", "nan", "1700000000000", "2023-11-14T22:14:20", "3s1h", "1m1m"):
            self.check(429, {"x-ratelimit-reset": bad}, None, unread=("x-ratelimit-reset",))

    def test_rate_limit_403_is_reported_as_429(self):
        self.check(403, {"x-ratelimit-remaining": "0", "x-ratelimit-reset": str(int(NOW) + 90)}, 90.0, 429)
        self.check(403, {"retry-after": "60", "x-ratelimit-remaining": "4999"}, 60.0, 429)

    def test_a_403_with_any_exhausted_limit_is_reported(self):
        for name in ("x-ratelimit-remaining-requests", "x-ratelimit-remaining-tokens",
                     "anthropic-ratelimit-requests-remaining", "anthropic-ratelimit-tokens-remaining",
                     "anthropic-ratelimit-input-tokens-remaining", "anthropic-ratelimit-output-tokens-remaining"):
            self.check(403, {name: "0"}, None, 429)
            self.check(403, {name: "none"}, None, 429, unread=(name,))
        self.check(403, {"x-ratelimit-remaining-requests": "59", "x-ratelimit-reset-requests": "1s",
                         "x-ratelimit-remaining-tokens": "0", "x-ratelimit-reset-tokens": "6m0s"}, 360.0, 429)

    def test_padding_around_a_header_is_ignored(self):
        self.check(403, {"x-ratelimit-remaining ": " 0"}, None, 429)
        self.check(403, {"Retry-After\t": " 60 "}, 60.0, 429)
        self.check(429, {" retry-after": "60", "retry-after": "5"}, 60.0)

    def test_non_limits_send_nothing(self):
        for status, headers in ((200, {"retry-after": "5", "x-ratelimit-remaining": "0"}), (500, {}),
                                (403, {}), (403, {"x-ratelimit-remaining": "4999", "x-ratelimit-reset": "60"}),
                                (403, {"x-ratelimit-remaining-requests": "59", "x-ratelimit-remaining-tokens": "900"})):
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
