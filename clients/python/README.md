# quelor-client (Python)

A small, dependency-free client for the `quelord` lease API. Use it to admit
agent sessions, tool fan-outs and CI steps against shared budgets (model
credits, runner slots, dollar windows) before they start.

Not on PyPI yet. Install from the repo:

```
pip install "git+https://github.com/coherera/quelor#subdirectory=clients/python"
```

## Use

```python
from quelor_client import Client, Deferred, Degraded, Denied, QuelorError

q = Client("http://127.0.0.1:8080", holder="agent-7")   # token from $QUELOR_TOKEN

try:
    lease = q.lease("session-123", {"model_credits": 2000}, wait=600)
except Deferred as d:
    print("not now:", d.reason, "try again at", d.wake_at)
except Denied as d:
    print("refused; not running:", d.reason)
except Degraded as d:
    print("quelord did not answer; not running:", d.reason)
else:
    try:
        with lease:
            used = run_agent_session()                 # your work
            lease.consumed = {"model_credits": used}
    except QuelorError as e:                           # the work has already started
        print("the work started, but a later quelord call failed:", e.reason)
```

The `with` block settles the lease when it ends: exit code 0 on success, 1 if
the block raised (the exception still propagates). If the work succeeded and the
settle fails, the `with` statement raises.

| Daemon answer | Python result |
|---|---|
| ADMIT on HTTP 200 | a `Lease` |
| DEFER, SHED | `Deferred` (`kind`, `reason`, `wake_at`). With `wait=`, a DEFER is retried until admitted or out of time. |
| DENY (unknown resource; or bad token, a 401 with a DENY verdict) | `Denied` |
| 400, 403, 404, 5xx, a 401 without a DENY verdict, any other status (other 2xx included), redirects (never followed), timeouts, unreachable, unreadable or repeated-field JSON, admit with no usable lease | `Degraded`, raised at once and never retried. Degraded is never an admit. |

**Renew long work.** A lease expires after the daemon's `lease_ttl` (default
30s) and its capacity is freed. The client does **not** renew for you: call
`lease.renew()` more often than the TTL while the work runs. Renewing an
expired lease is a 404, so `Degraded`. Settling one succeeds with
`duplicate: true`: the whole reservation was already counted as used, and the
`consumed` you report is ignored.

Long sessions renew in quanta: `lease.renew({"model_credits": 1000})`.
Report an upstream 429 so the daemon backs off for every holder:
`q.observe("model_credits", 429, retry_after_seconds=30)`.

The token must be printable ASCII with no whitespace inside it, or `Client`
raises `ValueError`. Give the daemon's final URL, since redirects are not followed.

## Report provider rate limits

`observe_response` reads a provider's response headers and calls `observe` for
you, so every holder backs off:

```python
from quelor_client import observe_response

# status and headers of the provider's response, e.g. e.code and e.headers of a urllib HTTPError
feedback = observe_response(q, "model_credits", status, headers)
if feedback and feedback.retry_after_seconds is None:
    print("limit reported, but the provider gave no usable wait")
```

It reports a 429 or 503. It also reports a 403 (sent as 429) that has `retry-after`
or any rate-limit header, unless every limit shows quota left. Anything else returns `None` and sends
nothing. A 403 whose counts all show quota left is a refused permission, not a
limit, so it does not slow other holders down. A GitHub secondary limit that shows only in the response body cannot be
detected from headers; call `q.observe` yourself.

Limit headers are known by their shape, not from a list: `x-ratelimit-remaining-minute`,
`anthropic-ratelimit-tokens-reset` and `ratelimit-reset` all work.

The wait comes from `retry-after` or `retry-after-ms`, else from the latest reset of a
limit that has nothing left. If GitHub's `x-ratelimit-remaining` is 0, the wait also
lasts at least until `x-ratelimit-reset`, as GitHub asks. If every count shows quota left, the request needed more
than that, and the latest reset is used. If a
header is repeated with different values, the longest wait is used. A wait over 24
hours is sent as 24 hours, the most the daemon accepts.

A limit is always reported, even when no wait can be read. `feedback.unread`
names the headers that were present but could not be read. A failed report raises
`Degraded`.

## Test

```
python -m unittest discover -s clients/python/tests
# with a real daemon:
go build -o /tmp/quelord ./cmd/quelord
QUELORD_BIN=/tmp/quelord python -m unittest discover -s clients/python/tests
```
