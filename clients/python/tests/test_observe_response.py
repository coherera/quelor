"""Table tests for observe_response header → observe() mapping."""

from __future__ import annotations

from typing import Any, Dict, List, Optional, Tuple
from unittest.mock import MagicMock

import pytest

from quelor.observe_response import observe_response, parse_retry_after_seconds

# Fixed clock for deterministic reset-header math.
_NOW = 1_700_000_000.0


def _calls(mock: MagicMock) -> List[Tuple[Tuple[Any, ...], Dict[str, Any]]]:
    return [(c.args, c.kwargs) for c in mock.call_args_list]


@pytest.mark.parametrize(
    "status,headers,expected_retry,note",
    [
        # GitHub REST rate-limit headers:
        # https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api
        (
            429,
            {
                "x-ratelimit-limit": "5000",
                "x-ratelimit-remaining": "0",
                "x-ratelimit-reset": str(int(_NOW + 45)),
                "retry-after": "45",
            },
            45.0,
            "github: retry-after seconds wins",
        ),
        (
            403,
            {
                "x-ratelimit-remaining": "0",
                "x-ratelimit-reset": str(int(_NOW + 90)),
            },
            None,
            "github: non-429/503 must not observe (checked separately)",
        ),
        (
            429,
            {
                "X-RateLimit-Limit": "5000",
                "X-RateLimit-Remaining": "0",
                "X-RateLimit-Reset": str(int(_NOW + 30)),
            },
            30.0,
            "github: x-ratelimit-reset unix epoch",
        ),
        # Anthropic rate-limit headers:
        # https://docs.anthropic.com/en/api/rate-limits
        (
            429,
            {
                "retry-after": "5",
                "anthropic-ratelimit-requests-limit": "50",
                "anthropic-ratelimit-requests-remaining": "0",
                "anthropic-ratelimit-requests-reset": "2023-11-14T22:14:20Z",
            },
            5.0,
            "anthropic: retry-after preferred over reset",
        ),
        (
            503,
            {
                "anthropic-ratelimit-requests-reset": "2023-11-14T22:14:20Z",
            },
            60.0,
            "anthropic: RFC3339 reset only (now=2023-11-14T22:13:20Z)",
        ),
        (
            429,
            {
                "retry-after": "not-a-number",
                "x-ratelimit-reset": "bogus",
                "anthropic-ratelimit-requests-reset": "also-bogus",
            },
            None,
            "malformed headers → no retry hint",
        ),
    ],
)
def test_observe_response_table(
    status: int,
    headers: Dict[str, str],
    expected_retry: Optional[float],
    note: str,
) -> None:
    mock = MagicMock()
    # Anthropic RFC3339 case pins now to 60s before reset.
    now = (
        1_700_000_000.0
        if "RFC3339" not in note
        else __import__("datetime")
        .datetime(2023, 11, 14, 22, 13, 20, tzinfo=__import__("datetime").timezone.utc)
        .timestamp()
    )

    observe_response("model_credits", status, headers, observe_fn=mock, now=now)

    if status not in (429, 503):
        mock.assert_not_called()
        return

    mock.assert_called_once_with(
        "model_credits",
        retry_after_seconds=expected_retry,
    )


def test_200_never_calls_observe() -> None:
    mock = MagicMock()
    observe_response(
        "github_api",
        200,
        {
            "retry-after": "120",
            "x-ratelimit-remaining": "0",
            "x-ratelimit-reset": str(int(_NOW + 120)),
        },
        observe_fn=mock,
        now=_NOW,
    )
    mock.assert_not_called()


def test_malformed_header_observe_without_retry_hint() -> None:
    mock = MagicMock()
    observe_response(
        "github_api",
        429,
        {"retry-after": "soon", "x-ratelimit-reset": "yesterday"},
        observe_fn=mock,
        now=_NOW,
    )
    mock.assert_called_once_with("github_api", retry_after_seconds=None)


def test_parse_retry_after_openai_duration_shape() -> None:
    # OpenAI reset style (duration string), documented alongside rate limits:
    # https://platform.openai.com/docs/guides/rate-limits
    got = parse_retry_after_seconds(
        {"x-ratelimit-reset-requests": "1.5s"},
        now=_NOW,
    )
    assert got == pytest.approx(1.5)


def test_parse_unknown_headers_returns_none() -> None:
    assert parse_retry_after_seconds({}, now=_NOW) is None
    assert parse_retry_after_seconds({"x-request-id": "abc"}, now=_NOW) is None
