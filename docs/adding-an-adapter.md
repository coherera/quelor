# Adding an adapter

An adapter connects Quelor to a place where work runs: a CI system, an agent
framework, a language, a scheduler. Every adapter has the same three moves and
the same four outcomes, so most adapters are small.

## The three moves

1. **Acquire before the work starts.** Send a unit id, a holder id and the
   demands (`runner_slots=1`, `model_credits=2000`). Use a unit id that is stable
   for one piece of work (a CI job id, an agent session id), so a retry replays the
   same lease instead of taking a second one.
2. **Renew if the work is long.** Reserve the next quantum (`delta`) as you go,
   rather than declaring the whole budget up front.
3. **Settle when the work ends,** however it ends: success, failure, timeout,
   cancellation. Send what was really consumed and the outcome (exit code, HTTP
   status, timed out). Settle in a `finally`, a post step, an `always()` step or a
   trap. A lease you never settle expires on its own, but the slot is lost until it
   does.

## The four outcomes

| Verdict | What the adapter does |
|---|---|
| admit | run the work |
| defer, shed | do not run it now; optionally wait (`wake_at` is a hint) and ask again. Shed means superseded: do not retry |
| deny | do not run it; surface the reason, because this is a configuration problem |
| degraded (no answer from the daemon) | do not run it, or run it only if your user explicitly opted into fail-open. **Never** report it as admit |

Unknown is never available. That one rule is what makes Quelor safe to put in
front of anything.

## Pick a base

- **Shell-capable system** (most CI): call `quelor lease` or wrap the command with
  `examples/ci/quelor-run.sh`. Exit codes: 0 admit, 42 defer/shed, 43 degraded,
  44 deny.
- **Python:** `clients/python` (`with client.lease(...)`).
- **TypeScript or JavaScript:** `clients/typescript` (`client.withLease(...)`).
- **Go:** call the HTTP API directly, or embed `pkg/engine` if you do not want a
  daemon at all.
- **Another language:** the HTTP API is four POST endpoints. See
  [architecture.md](architecture.md) and the request and response types in
  `pkg/quelor/types.go`.

## Where it lives

Start in this repo under `integrations/<name>/` (or `clients/<language>/`,
`examples/agents/<framework>/`). Once an adapter has a release path of its own (an
orb registry, a plugin index, a package registry) it can move to its own
repository.

## What a good adapter PR has

- A test for each of the four outcomes, including a degraded case that proves
  the work does not run.
- One example a user can copy, and the output of a real run pasted in the PR.
- No secrets in flags or logs: tokens come from the environment
  (`QUELOR_TOKEN`) or the platform's secret store.
- Signed-off commits (`git commit -s`).

Open adapters are labelled
[`integration`](https://github.com/coherera/quelor/labels/integration); the full
list with status is on [integrations.md](integrations.md).
