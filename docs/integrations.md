# Integrations

Quelor decides whether work should start, given the resources it needs. The
decision is the same wherever the work runs: a CI job, an agent session, a batch
Job on a cluster, a tool call. This page lists every way in, what exists today
and what is open for contributors.

Two ways to ask:

- **No daemon.** `quelor admit` checks one live GitHub rate-limit reading;
  `quelor mcp` admits each MCP tool call in-process. Nothing to run.
- **With `quelord`.** One daemon holds many resources (runner slots, model credit
  windows, dollar budgets, dependency circuits) and arbitrates between many
  holders, with priority, waiting and coalescing. Clients lease before the work,
  renew for long work, and settle when it ends.

Every client follows one contract: **admit** runs the work; **defer** or **shed**
means not now; **deny** is a definite refusal (bad token, unknown resource);
anything that is not an answer from the daemon is **degraded**, and degraded is
never treated as admit.

## Status

| Where the work runs | How | Status |
|---|---|---|
| GitHub Actions, rate limits | [`coherera/quelor@v0`](../action.yml) (`admit`) | shipped |
| GitHub Actions, shared slots and budgets | `quelor lease` in a step: [example](../examples/workflows/runner-slot-lease.yml) | shipped in v0.3.0; Action inputs #100 |
| MCP tool calls (any agent client) | [`quelor mcp`](mcp.md) | shipped |
| Any shell or CI system | [`quelor lease`](../README.md#run-the-daemon), [`examples/ci/quelor-run.sh`](../examples/ci/quelor-run.sh) | shipped in v0.3.0 |
| GitLab CI | [template and guide](../integrations/gitlab/README.md) (#101) | on `main`, not yet in a release |
| Buildkite | recipe below; plugin #102 | recipe here, **open** |
| CircleCI | [orb source and guide](../integrations/circleci/README.md) (#103) | in the repository, not yet in the orb registry |
| Jenkins | recipe below; shared library #104 | recipe here, **open** |
| Woodpecker, Forgejo Actions | [Woodpecker](../integrations/woodpecker/README.md), [Forgejo](../integrations/forgejo/README.md) (#105) | on `main`, not yet in a release |
| Kubernetes Jobs | init-container lease #112 | **open** |
| Python agent code | [`clients/python`](../clients/python) | shipped in v0.3.0 |
| TypeScript agent code | [`clients/typescript`](../clients/typescript) | on `main`, not yet in a release |
| LiteLLM | #107 | **open** |
| Claude Agent SDK | [example](../examples/agents/claude-agent-sdk) | on `main`, not yet in a release |
| LangGraph, OpenAI Agents SDK | examples #108, #109 | **open** |
| Provider 429 feedback | `observe()`; from response headers: [`observe_response`](../clients/python/README.md#report-provider-rate-limits) (Python) | `observe()` shipped in v0.3.0; the helper is on `main`, not yet in a release |
| Model-provider quota as a live reading | #93 | **open** |
| Machine load as a resource | `quelor admit --resource host_load` ([README](../README.md)) | on `main`, not yet in a release |

Open items are labelled [`integration`](https://github.com/coherera/quelor/labels/integration).
Comment on one to claim it. [Adding an adapter](adding-an-adapter.md) explains the shape every
integration shares.

## Recipes for any CI system

`examples/ci/quelor-run.sh` leases, runs a command, and settles with the command's exit
code. If Quelor says not now, or cannot answer, the command does not run and the script
exits `$QUELOR_SKIP_EXIT` (default `0`, so the job stays green). It exits `44` on a deny.

While the command runs, the script renews the lease every `$QUELOR_RENEW_EVERY` seconds
(default `10`). When a lease expires its slot goes to the next job, so the script stops
the command when a renewal is denied, or fails twice in a row. A renewal gives up after 3
seconds: keep twice the interval plus 6 seconds under the daemon's `lease_ttl` (default `30s`).

Set `QUELOR_URL`, and `QUELOR_TOKEN` if your `quelord` uses holder tokens, as masked CI
variables.

**GitLab CI**

```yaml
heavy-tests:
  script:
    - go install github.com/coherera/quelor/cmd/quelor@da93052036340b0842c27a47631f2c2fcae569f5   # pin a release once lease ships
    - ./examples/ci/quelor-run.sh --unit "$CI_PROJECT_PATH/$CI_JOB_ID"
        --demand runner_slots=1 --wait 10m -- make heavy-test
```

**Buildkite**

```yaml
steps:
  - label: heavy tests
    command: ./examples/ci/quelor-run.sh --unit "$BUILDKITE_PIPELINE_SLUG/$BUILDKITE_JOB_ID" --demand runner_slots=1 --wait 10m -- make heavy-test
```

**Jenkins (declarative)**

```groovy
stage('Heavy tests') {
  steps {
    sh './examples/ci/quelor-run.sh --unit "$JOB_NAME/$BUILD_NUMBER/heavy-tests" --demand runner_slots=1 --wait 10m -- make heavy-test'
  }
}
```

Use `--priority maintenance` for bot-driven builds so a person's build gets the next free
slot first.

`--unit` must be different for every job that can run at the same time. A second acquire
with the same holder and unit is read as a repeat of the first: it gets the same lease and
takes no new slot, so two jobs would run on one. This helps a retried step, and hurts
matrix jobs, parallel stages and re-runs. Use the CI system's own id for one job run, such
as `$CI_JOB_ID` in GitLab or `$BUILDKITE_JOB_ID` in Buildkite. If it has none, add the
matrix or stage name to the unit.
