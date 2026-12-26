# Lease a Claude Agent SDK session

An agent asks `quelord` for its budget before it starts, and does not start if
the budget is gone. When one agent gets a 429 from the provider, `quelord` holds
back all of them.

[`run.py`](run.py) wraps the SDK's `query()` with the
[Python client](../../../clients/python). It needs Python 3.10 or newer.

## Run it

From the repository root, start the daemon:

```sh
go run ./cmd/quelord -config examples/quelord-model-credits.yaml
```

In another terminal:

```sh
pip install claude-agent-sdk
python examples/agents/claude-agent-sdk/run.py --demo
```

`--demo` uses scripted sessions, so it needs no API key and calls no model. The
leases are real:

```text
agent-1: ADMIT, 100 cents reserved
agent-1: settled, ok, 42 cents used
agent-2: ADMIT, 100 cents reserved
agent-2: provider said 429, retry after 60s; reported to quelord
agent-2: settled, failed, 3 cents used
DEFER: insufficient:model_credits_monthly, try again at 17:17:08 UTC
```

`agent-3` never started: `agent-2` had reported the 429. Run the demo again
within the minute and `agent-1` is deferred too.

For a real session, which spends real credits, give a prompt instead:

```sh
python examples/agents/claude-agent-sdk/run.py "Summarise the open TODOs in this repo"
```

| Exit code | Meaning |
|---|---|
| 0 | the session ran and succeeded |
| 1 | the session ran and failed |
| 42 | deferred: not started |
| 43 | no usable answer from `quelord`; if this comes after ADMIT, the session was stopped |
| 44 | denied: not started |

## What it does

1. **Reserve.** Leases `--cents` (default 100) from both budgets, and gives the
   SDK the same amount as `max_budget_usd`.
2. **Renew.** A session outlives the 30-second lease, so it renews every 10
   seconds. If a renewal fails, the budget is no longer held and the session is
   stopped.
3. **Report the status.** On a 429 it calls `observe()` with the time until the
   limit resets, when the SDK gives one. This halves the monthly budget for now.
   It reports successes too, because they win that capacity back.
4. **Settle.** Reports the SDK's `total_cost_usd`, rounded up to a cent. If there
   is no cost, for example after a crash, the whole reservation counts as used.

`total_cost_usd` is the SDK's own estimate, not your bill.

## Test it

The tests use scripted sessions and a fake client, so they need nothing else:

```sh
python -m unittest discover -s examples/agents/claude-agent-sdk
```
