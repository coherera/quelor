"""Lease a Claude Agent SDK session, and tell quelord when the provider says 429.

    python run.py "Summarise the open TODOs in this repo"
    python run.py --demo     # scripted sessions: no API key, no model calls

Needs quelord running with examples/quelord-model-credits.yaml. See README.md.
"""

import argparse
import asyncio
import math
import os
import sys
import time
import uuid
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[3] / "clients" / "python" / "src"))

from claude_agent_sdk import (  # noqa: E402
    ClaudeAgentOptions,
    RateLimitEvent,
    RateLimitInfo,
    ResultError,
    ResultMessage,
    query,
)
from quelor_client import Client, Deferred, Degraded, Denied  # noqa: E402

# Both are in integer cents. A 429 is reported against the first one only:
# a rate limit passes, so it should not shrink the lifetime budget.
CREDITS, SPEND = "model_credits_monthly", "model_spend_lifetime"

# Must be well under the daemon's lease_ttl (30s unless you set it).
RENEW_EVERY = 10
# The longest retry delay quelord accepts.
MAX_RETRY_AFTER = 24 * 3600


async def run_session(prompt, cents, ask):
    """Run one session. Returns its result and the seconds until a limit resets."""
    # The SDK stops the session once it has spent what we reserved.
    options = ClaudeAgentOptions(max_budget_usd=cents / 100)
    result, retry_after = None, None
    try:
        async for message in ask(prompt=prompt, options=options):
            if isinstance(message, ResultMessage):
                result = message
            elif isinstance(message, RateLimitEvent):
                info = message.rate_limit_info
                if info.status == "rejected" and info.resets_at:
                    retry_after = min(max(info.resets_at - time.time(), 0), MAX_RETRY_AFTER)
                else:
                    retry_after = None
    except ResultError:
        # Raised after a failed result. The result already says what went wrong.
        if result is None:
            raise
    if result is None:
        raise RuntimeError("the session ended without a result")
    return result, retry_after


async def renew_until_done(lease, session):
    """Keep the lease alive while the session runs. Losing it stops the session."""
    try:
        while not (await asyncio.wait({session}, timeout=RENEW_EVERY))[0]:
            await asyncio.to_thread(lease.renew)
        return session.result()
    finally:
        if session.cancel():
            await asyncio.wait({session})


async def leased_session(q, unit, prompt, cents, ask=query):
    lease = await asyncio.to_thread(q.acquire, unit, {CREDITS: cents, SPEND: cents})
    print(f"{unit}: ADMIT, {cents} cents reserved")
    with lease:  # settles as a failure if anything below raises
        session = asyncio.create_task(run_session(prompt, cents, ask))
        result, retry_after = await renew_until_done(lease, session)

        # With no cost reported, settling counts the whole reservation as used.
        if result.total_cost_usd is not None:
            used = math.ceil(round(result.total_cost_usd * 100, 6))
            lease.consumed = {CREDITS: used, SPEND: used}

        # Report before settling, so nobody is admitted in between. Successes
        # matter too: they win back the capacity an earlier 429 took away.
        status = result.api_error_status or (0 if result.is_error else 200)
        if status:
            q.observe(CREDITS, status, retry_after if status == 429 else None)
            if status == 429:
                wait = "" if retry_after is None else f", retry after {retry_after:.0f}s"
                print(f"{unit}: provider said 429{wait}; reported to quelord")

        # No http_status here: settle would count it again, against both budgets.
        lease.settle(exit_code=int(result.is_error))
        used = "cost unknown" if lease.consumed is None else f"{lease.consumed[CREDITS]} cents used"
        print(f"{unit}: settled, {'failed' if result.is_error else 'ok'}, {used}")
    return result


def scripted(cost, status=None, resets_in=None):
    """Stands in for query(), yielding the SDK's own message types."""

    async def ask(*, prompt, options):
        if resets_in is not None:
            info = RateLimitInfo(status="rejected", resets_at=int(time.time() + resets_in))
            yield RateLimitEvent(rate_limit_info=info, uuid="demo", session_id="demo")
        yield ResultMessage(
            subtype="success", duration_ms=1, duration_api_ms=1, num_turns=1, session_id="demo",
            is_error=status is not None, api_error_status=status, total_cost_usd=cost,
            result=f"(scripted reply to {prompt!r})",
        )
        if status is not None:
            raise ResultError(f"API Error: {status}")

    return ask


async def demo(q):
    """One session works, one hits a 429, and the next agent is held back."""
    await leased_session(q, "agent-1", "review the diff", 100, scripted(0.42))
    await leased_session(q, "agent-2", "write the tests", 100, scripted(0.03, status=429, resets_in=60))
    await leased_session(q, "agent-3", "update the docs", 100, scripted(0.10))


def main():
    p = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    p.add_argument("prompt", nargs="?")
    p.add_argument("--demo", action="store_true", help="scripted sessions; no API key needed")
    p.add_argument("--cents", type=int, default=100, help="budget to reserve (default 100)")
    args = p.parse_args()
    if bool(args.prompt) == args.demo:
        p.error("give a prompt, or --demo")

    q = Client(os.environ.get("QUELOR_URL") or "http://127.0.0.1:8080", holder="claude-agent-sdk-example")
    try:
        if args.demo:
            asyncio.run(demo(q))
            return 0
        result = asyncio.run(leased_session(q, f"session-{uuid.uuid4().hex[:8]}", args.prompt, args.cents))
        print(result.result or result.errors or result.subtype)
        return int(result.is_error)
    except Deferred as e:
        until = f", try again at {e.wake_at:%H:%M:%S} UTC" if e.wake_at else ""
        print(f"DEFER: {e.reason}{until}")
        return 42
    except Degraded as e:
        print(f"no usable answer from quelord: {e.reason}", file=sys.stderr)
        return 43
    except Denied as e:
        print(f"DENY: {e.reason}", file=sys.stderr)
        return 44


if __name__ == "__main__":
    sys.exit(main())
