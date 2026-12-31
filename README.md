# Quelor

**Stop CI jobs and AI agents from going red on rate limits and quotas.** Quelor checks the budget before work starts and defers instead of failing, so only real defects page you.

[![License](https://img.shields.io/github/license/coherera/quelor)](LICENSE)
[![CI](https://github.com/coherera/quelor/actions/workflows/ci.yml/badge.svg)](https://github.com/coherera/quelor/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/coherera/quelor)](https://goreportcard.com/report/github.com/coherera/quelor)
[![Go Reference](https://pkg.go.dev/badge/github.com/coherera/quelor.svg)](https://pkg.go.dev/github.com/coherera/quelor)
[![Release](https://img.shields.io/github/v/release/coherera/quelor?include_prereleases)](https://github.com/coherera/quelor/releases)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/coherera/quelor/badge)](https://securityscorecards.dev/viewer/?uri=github.com/coherera/quelor)
[![Stars](https://img.shields.io/github/stars/coherera/quelor?style=social)](https://github.com/coherera/quelor/stargazers)
[![Conformance: candidate](https://img.shields.io/badge/conformance-candidate-lightgrey.svg)](docs/conformance.md)

**Who it's for:** platform and CI teams whose workflows hammer the GitHub API or model quotas, and agent authors whose long sessions die mid-run on a 429. Apache-2.0, a single Go binary, and a one-step GitHub Action.

| Without Quelor | With Quelor |
|---|---|
| A chatty step starts with 40 API calls left, hits the rate limit, the job goes red and someone gets paged for a "failure" no code change can fix. | A gate reads the live budget first and returns `defer`. The step is skipped with a reason, and the run stays honest. |
| A long agent session runs out of model credits at hour five and loses its work. | The session holds a short lease and renews it. A refused renewal means checkpoint now and resume later. |
| Every red build looks like a bug. | A five-class classifier separates exhaustion, outages and flakes from real defects. Only real defects go red. |

**How it fits with what you already use.** Rate limiters (Gubernator, Envoy) price each call. Durable engines (Temporal) keep running work alive through crashes. Kueue queues Kubernetes jobs. Quelor sits in front of all of them and answers one question: should this work start at all, given the budget that is actually left? Read the [manifesto](https://quelor.dev/manifesto/) for the longer argument.

## Try it in 2 minutes

You need Go ([version in go.mod](go.mod)). GitHub rate-limit checks need a GitHub token; Docker Hub pull-budget checks are anonymous unless you provide credentials.

```
go install github.com/coherera/quelor/cmd/quelor@latest
GITHUB_TOKEN=$(gh auth token) quelor admit --resource github_api --need 50
```

Real output from a run of this command:

```
admit github_api need=50 remaining=4823 reset=2026-11-01T09:31:10Z
```

Exit codes: `0` admit (enough budget), `42` defer (not enough budget and you passed `--optional`), `43` degraded (not enough budget for a required demand, or the reading is unknown, for example no token). Unknown is never treated as available. A GitHub secondary rate limit also gives `42` with `--optional` (`43` without); its reason starts with `secondary_rate_limit`. Add `--json` for machine output, including `retry_after_seconds` when GitHub says how long to wait.

## The problem

CI pipelines and agent sessions start work against budgets they never check: API rate windows, runner slots, model credit windows, dollar caps, and dependencies that are already down. The result is a wall of red that is not defects, paged humans who cannot fix a 429, and reruns that spend the same empty bucket twice.

Quelor admits work against machine resources: API budgets, executor slots, model credit windows, dollar budgets, dependency health. Each resource is declared as a YAML manifest with one of five capacity models ([docs/resource-classes.md](docs/resource-classes.md)). The GitHub Action and `quelor admit` check one live reading (a GitHub rate limit, Docker Hub's pull budget or, for the CLI, this machine's load), with no daemon; `quelord` holds many resources and arbitrates between many holders.

## Quickstart (GitHub Action)

```yaml
- name: Admit before start
  id: gate
  uses: coherera/quelor@v0
  with:
    resource: github_api
    need: '300'        # calls the next step expects to make
    optional: 'true'   # defer (skip) instead of going red when short

- name: API-heavy step
  if: steps.gate.outputs.verdict == 'admit'
  run: ./scripts/chatty-step.sh
```

Add it as the first step of a chatty workflow. If the shared token budget is spent or GitHub cannot be read, the gate reports `defer` or `degraded` without failing by default. Use `decision` (an alias of `verdict`) to gate work, `remaining` for the reported quota, and `reset` for the primary window's reset time in UTC RFC 3339. Unknown quota and reset values are empty. The quickstart uses `verdict` for compatibility with older Action releases. To use `decision` or `reset`, pin an Action ref that includes those outputs. See the [job-level example](examples/workflows/skip-on-defer.yml) for skipping an API-heavy job and recording the next reset.

The same check runs anywhere, with no daemon:

```
$ GITHUB_TOKEN=$(gh auth token) quelor admit --resource github_api --need 50
admit github_api need=50 remaining=4950 reset=2026-10-31T15:00:00Z
```

Check Docker Hub's shared pull budget before starting a job:

```
$ quelor admit --resource dockerhub_pulls --need 1 --optional
admit dockerhub_pulls need=1 remaining=98 reset=
```

The anonymous registry budget is checked by default. To use an authenticated account, set `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN`; Quelor uses them only to request a short-lived registry token and does not store or print them. Docker Hub does not provide a reset time for this reading, so `reset` stays blank. If the remaining-count header is missing, Quelor treats the reading as unknown and returns `degraded`. If Docker Hub refuses the request because the budget is spent, it still reports the count, so that is a known reading of `0` and `--optional` defers on it rather than degrading.

When the verdict is not `admit`, Quelor prints the reason to stderr, so a missing secret is not mistaken for a spent budget.

The GitHub Action also accepts optional `dockerhub-username` and `dockerhub-token` inputs. Pass repository or organization secrets when using them:

```yaml
- uses: coherera/quelor@v0
  with:
    resource: dockerhub_pulls
    need: '1'
    optional: 'true'
    dockerhub-username: ${{ secrets.DOCKERHUB_USERNAME }}
    dockerhub-token: ${{ secrets.DOCKERHUB_TOKEN }}
```

Exit codes are as in "Try it in 2 minutes" above. The Action keeps the existing `verdict` and `remaining` outputs. Gate later steps on `steps.gate.outputs.verdict == 'admit'`. Set `fail-on-defer: 'true'` to fail on `defer` or `degraded`.

For an optional step that searches issues or repositories, check the GitHub search budget with
`quelor admit --resource github_search --need 5 --optional` and set `GITHUB_TOKEN` to the token the step will use.
In the Action above, set `resource: github_search`, `need: '5'`, and `optional: 'true'`.
With fewer than five requests remaining in the search bucket, the CLI returns exit 42 and the Action reports
`verdict: defer`.

**Verdict names.** The engine's lease verdicts (`ADMIT`, `DEFER`, `SHED`, `DENY`; [docs/architecture.md](docs/architecture.md)) and the Action/CLI verdicts (`admit`, `defer`, `degraded`) are separate vocabularies, because the CLI does not run the engine. `admit` and `defer` mean what `ADMIT` and `DEFER` mean; `degraded` is a refusal of a required demand or an unknown reading and has no exact engine twin (closest: `DENY`). `SHED` (dropped by coalescing) exists only in the engine.

To classify a completed execution, set `command: classify` and supply its
`exit-code`, `http-status`, `timed-out` or `log-file` as appropriate. The step fails if
`timed-out` is anything other than `true` or `false`.

```yaml
- name: Classify the execution
  id: classify
  uses: coherera/quelor@v0
  with:
    command: classify
    http-status: '429'
```

The Action exports `failure_class`, using the same five classes as the CLI.
It is empty for a successful execution. The equivalent machine-readable CLI
invocation is `quelor classify --http-status 429 --json`, which emits
`{"failure_class":"resource-exhausted"}`.

### Machine load

On Linux, `host_load` checks this machine before a heavy local command starts, which helps when several agents share one host:

```
quelor admit --resource host_load --need 1 --optional --config quelor.yaml && npm test
```

```yaml
# quelor.yaml
host_load:
  max_load_per_core: 2.5   # the default
```

One unit is one point of load. `remaining` is `max_load_per_core` times the core count, minus the 1-minute load average from `/proc/loadavg`, rounded down. If that file cannot be read, as on macOS and Windows, the verdict is `degraded`. The load average takes a while to rise, so commands started within seconds of each other can all be admitted.

## Stop the agent tool stampede: `quelor mcp`

[Watch the offline demo](examples/mcp-defer-demo/demo.cast) or run `examples/mcp-defer-demo/run.sh` with Python 3 and `quelor` on PATH. Eight calls enter; compare the client replies with the IDs the echo server actually receives.

Wrap any stdio MCP server in `.mcp.json` to put Quelor's embedded admission engine in front of every `tools/call`:

```json
{
  "mcpServers": {
    "github": {
      "command": "quelor",
      "args": [
        "mcp",
        "--rate", "30/1m",
        "--max-concurrent", "4",
        "--coalesce",
        "--trace", "mcp.jsonl",
        "--",
        "npx", "-y", "@modelcontextprotocol/server-github"
      ]
    }
  }
}
```

Stderr from a real run against a stub server with `--rate 2/1m --coalesce` (stdout carries only MCP JSON-RPC protocol bytes):

```text
[quelor] ADMIT id=1 tool="search_code" reason=ok
[quelor] SHED id=2 tool="search_code" reason=coalesced:drop-new
[quelor] ADMIT id=3 tool="search_code" reason=ok
[quelor] DEFER id=4 tool="search_code" reason=insufficient:mcp_rate
```

`quelor mcp` brings admission control to agent tools with no daemon: it admits each `tools/call` before the tool runs, enforces a rate window that refills while it runs and a concurrency cap, optionally (`--coalesce`, off by default) sheds duplicate in-flight calls, and backs off automatically via AIMD when a server answers with HTTP 429 or a rate-limit error, regaining capacity as calls succeed. Every `tools/call` is gated or refused; every JSON-RPC batch is refused, so send calls one per message. With `--trace` it records a JSONL decision trace that `quelor replay --trace <file> --decider <decider.yaml>` can read (`--decider` is required); the trace holds up to 512 bytes of each failed call's error text. See [docs/mcp.md](docs/mcp.md) for flags and defaults.

## What it is

- A **lease API**: `AcquireLease`, `RenewLease`, `SettleLease`. Admit, renew, settle, classify. See [docs/architecture.md](docs/architecture.md).
- `quelord`: a single deterministic daemon. Floors and caps, coalescing, AIMD on observed 429/503, progressive renewal for long sessions, scarcest-resource tickets with aging, per-holder reservation quotas, authenticated holders. In one line each:
  - **AIMD** (additive increase, multiplicative decrease): an upstream 429 or 503 halves a resource's effective capacity; each success raises it by 5 percent of declared capacity ([architecture](docs/architecture.md#capacity-models-and-feedback)).
  - **Coalescing**: units that share a `coalesce_key` do not run twice; the newcomer or the older run is shed ([architecture](docs/architecture.md)).
  - **Tickets**: contention on a scarce resource is queued by priority rank, and rank improves with waiting (`aging_step`) so low-priority work is not starved.
  - **Progressive renewal**: a long session holds a short lease and renews it a quantum at a time; a refused renewal tells the holder to checkpoint (`Hibernate`) instead of dying mid-run.
- A **five-class outcome classifier**: `resource-exhausted`, `dependency-unavailable`, `flaky`, `real-defect`, `unknown`. Only `real-defect` goes red. `quelor classify` ships a default ruleset for GitHub Actions failures.
- A **pluggable Decider** interface ([docs/decider-interface.md](docs/decider-interface.md)) with a rules-first reference Decider (YAML + CEL, [docs/policy-cel.md](docs/policy-cel.md)), content-addressed rulesets, and log-only shadow slots.
- **Replay** (`quelor replay --trace t.jsonl --decider ref.yaml`) and a **conformance suite** ([docs/conformance.md](docs/conformance.md)), so you can prove your own Decider or engine.
- A **decision trace** as JSONL with a published schema ([schema/trace.v1.json](schema/trace.v1.json)) and optional OpenTelemetry spans.
- Benchmarks with published methodology ([docs/benchmarks.md](docs/benchmarks.md)): `go run ./cmd/quelor-bench`.

## What it is not

- Not a durable execution engine. Temporal, Hatchet, Inngest and friends run already-admitted work.
- Not a CI runner or a merge queue.
- Not a per-token LLM gateway. Gateways enforce per call; Quelor admits per unit and renews per quantum.
- Not a queue you must hand your payloads and credentials to. The default mode keeps both with you.
- Not a model on your outage path. The hot path is deterministic. Always.

## Run the daemon

```
go install github.com/coherera/quelor/cmd/quelor@latest
go install github.com/coherera/quelor/cmd/quelord@latest
quelord -config examples/quelord.yaml
```

[examples/quelord.yaml](examples/quelord.yaml) is a minimal valid config (two resources, listening on 127.0.0.1:8080); `curl 127.0.0.1:8080/healthz` confirms it is up. Without a token, `quelord` prints a warning, and it refuses to start on a non-loopback address: set `shared_token_env` or `holder_tokens`, or pass `-insecure-no-auth`.

Endpoints: `POST /v1/lease/acquire`, `/v1/lease/renew`, `/v1/lease/settle`, `/v1/observe` (same token as the lease calls), `GET /healthz`, `GET /metrics`. Resource classes are declared as YAML manifests ([docs/resource-classes.md](docs/resource-classes.md)).

Lease from any shell, CI system or agent wrapper with `quelor lease`:

```
export QUELOR_URL=http://127.0.0.1:8080
quelor lease acquire --holder ci --unit build-42 --demand runner_slots=1 --wait 10m
# ... run the work, then:
quelor lease settle --holder ci --lease <lease_id> --exit-code 0
```

Exit codes match `quelor admit`: 0 admit, 42 defer or shed, 43 degraded (the daemon could not be reached or read; never an admit), 44 denied. `--wait` retries a deferral until the daemon admits it or the time runs out. The holder token comes from `$QUELOR_TOKEN`, never a flag. [examples/workflows/runner-slot-lease.yml](examples/workflows/runner-slot-lease.yml) shares a pool of slots between GitHub Actions jobs, with bot PRs at `maintenance` priority.

## Status

`0.x`. Envelope and verdict schemas freeze at `1.0` after a production census. Four independent version lines apply: lease API, envelope schema, trace schema, Decider interface. Pricing for hosted cells is unset; the open engine is complete on its own.

## Where this leads

Hosted multi-tenant cells from ARAMAI. Nothing in this repository depends on them.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Contributions are accepted under the Developer Certificate of Origin (`git commit -s`). Security reports: [SECURITY.md](SECURITY.md). Governance: [GOVERNANCE.md](GOVERNANCE.md). Trademarks: [TRADEMARKS.md](TRADEMARKS.md). Starter work: [docs/good-first-issues.md](docs/good-first-issues.md).

**Bring Quelor to your stack.** GitLab CI, Buildkite, CircleCI, Jenkins, Kubernetes, LiteLLM, a TypeScript client, LangGraph and agent-SDK examples are all open and labelled [`integration`](https://github.com/coherera/quelor/labels/integration). Most are small. Start with [docs/integrations.md](docs/integrations.md) and [docs/adding-an-adapter.md](docs/adding-an-adapter.md).

---

Quelor is built and maintained by [ARAMAI](https://aramai.net). Apache-2.0.
