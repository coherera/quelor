# quelor-client (TypeScript)

A small client for the `quelord` lease API, with no runtime dependencies. Use it
to admit agent sessions, tool fan-outs and CI steps against shared budgets
(model credits, runner slots, dollar windows) before they start. It needs Node
18 or newer, and is an ES module.

Not on npm yet. Build it from the repo, then install the folder in your project:

```
git clone https://github.com/coherera/quelor
npm --prefix quelor/clients/typescript ci
npm --prefix quelor/clients/typescript run build
npm install ./quelor/clients/typescript
```

## Use

```ts
import { Client, Deferred, Degraded, Denied } from "quelor-client";

const q = new Client({ url: "http://127.0.0.1:8080", holder: "agent-7" }); // token from $QUELOR_TOKEN

let started = false;
try {
  await q.withLease(
    "session-123",
    { model_credits: 2000 },
    async (lease) => {
      started = true;
      const used = await runAgentSession(); // your work
      lease.consumed = { model_credits: used };
    },
    { wait: 600 },
  );
} catch (e) {
  if (started) throw e; // the work, or a later quelord call, failed
  if (e instanceof Deferred) console.log("not now:", e.reason, "try again at", e.wakeAt);
  else if (e instanceof Denied) console.log("refused; not running:", e.reason);
  else if (e instanceof Degraded) console.log("quelord did not answer; not running:", e.reason);
  else throw e;
}
```

`withLease` returns what the work returns, and settles the lease when it ends:
exit code 0 on success, 1 if the work threw (its error still propagates). If the
work succeeded and the settle fails, `withLease` throws.

For more control, call `acquire(unit, demands, { priority, wait, poll })` and then
`lease.renew()` and `lease.settle({ exitCode, httpStatus, timedOut, consumed })`.
All durations are in **seconds**, as in the Python client.

| Daemon answer | Result |
|---|---|
| ADMIT on HTTP 200 | a `Lease` |
| DEFER, SHED | `Deferred` (`kind`, `reason`, `wakeAt`). With `wait`, a DEFER is retried until admitted or out of time. |
| DENY (unknown resource; or bad token, a 401 with a DENY verdict) | `Denied` |
| 400, 403, 404, 5xx, a 401 without a DENY verdict, any other status (other 2xx included), redirects (never followed), timeouts, unreachable, unreadable or repeated-field JSON, admit with no usable lease | `Degraded`, thrown at once and never retried. Degraded is never an admit. |

**Renew long work.** A lease expires after the daemon's `lease_ttl` (default
30s) and its capacity is freed. The client does **not** renew for you: call
`lease.renew()` more often than the TTL while the work runs. Renewing an
expired lease is a 404, so `Degraded`. Settling one succeeds with
`duplicate: true`: the whole reservation was already counted as used, and the
`consumed` you report is ignored.

Long sessions renew in quanta: `lease.renew({ model_credits: 1000 })`.
Report an upstream 429 so the daemon backs off for every holder:
`q.observe("model_credits", 429, 30)`.

Bad arguments, such as a demand that is not a positive whole number, throw a
`TypeError` or `RangeError` before anything is sent. Give the daemon's final URL,
since redirects are not followed.

## Test

```
cd clients/typescript
npm ci
npm test
# with a real daemon, from the repo root:
go build -o /tmp/quelord ./cmd/quelord
QUELORD_BIN=/tmp/quelord npm --prefix clients/typescript test
```
