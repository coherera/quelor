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
from quelor_client import Client, Deferred, Degraded

q = Client("http://127.0.0.1:8080", holder="agent-7")   # token from $QUELOR_TOKEN

try:
    with q.lease("session-123", {"model_credits": 2000}, wait=600) as lease:
        used = run_agent_session()                     # your work
        lease.consumed = {"model_credits": used}
except Deferred as d:
    print("not now:", d.reason, "try again at", d.wake_at)
except Degraded as d:
    print("quelord did not answer; not running:", d.reason)
```

The `with` block settles the lease when it ends: exit code 0 on success, 1 if
the block raised (the exception still propagates).

| Daemon answer | Python result |
|---|---|
| ADMIT | a `Lease` |
| DEFER, SHED | `Deferred` (`kind`, `reason`, `wake_at`). With `wait=`, a DEFER is retried until admitted or out of time. |
| DENY (bad token, unknown resource) | `Denied` |
| unreachable, 5xx, unreadable, admit with no lease | `Degraded`, raised at once and never retried. Degraded is never an admit. |

Long sessions renew in quanta: `lease.renew({"model_credits": 1000})`.
Report an upstream 429 so the daemon backs off for every holder:
`q.observe("model_credits", 429, retry_after_seconds=30)`.

## Test

```
python -m unittest discover -s clients/python/tests
# with a real daemon:
go build -o /tmp/quelord ./cmd/quelord
QUELORD_BIN=/tmp/quelord python -m unittest discover -s clients/python/tests
```
