# CircleCI orb

Two commands:

- `quelor/lease` gets a lease before the work and renews it while the job runs.
- `quelor/settle` gives the lease back and reports the job outcome.

**The orb is not in the CircleCI registry yet.** Publishing it is a maintainer
step. Until then, use [example-config.yml](example-config.yml): it carries the
orb inline, so you can copy it into `.circleci/config.yml`.

## Use

Set `QUELOR_URL` and, when the daemon uses holder tokens, `QUELOR_TOKEN` in the
project settings or a context. Do not write the token in the config. The token
must belong to the holder id (default `circleci`). Your steps can read the
token too, so do not print `env` or run untrusted code in this job.

Install the `quelor` binary (v0.3.0 or later) before `quelor/lease`. The
daemon must be reachable from the job.

After the orb is published, a job looks like this:

```yaml
version: 2.1
orbs:
  quelor: coherera/quelor@1.0.0
jobs:
  test:
    docker:
      - image: cimg/go:1.26
    steps:
      - checkout
      - run: go install github.com/coherera/quelor/cmd/quelor@v0.3.0
      - quelor/lease:
          demand: runner_slots=1
      - run: go test ./...
      - quelor/settle # keep this last
workflows:
  test:
    jobs:
      - test
```

## Parameters of `quelor/lease`

| Name | Default | Meaning |
|---|---|---|
| `demand` | required | One `resource=n` pair. |
| `wait` | `10m` | Longest time to wait for admission. |
| `priority` | `change` | `operator-directive`, `release-critical`, `change`, `scheduled` or `maintenance`. |
| `url` | `$QUELOR_URL` | Daemon URL. |
| `holder` | `$QUELOR_HOLDER`, else `circleci` | Holder id. |
| `unit` | project, build, node and a random part | Unit id. |
| `renew_every` | `10` | Seconds between renewals. |
| `skip_exit` | `0` | What to do on defer, shed or degraded. |
| `quelor_bin` | `quelor` | Name or path of the binary. |

`quelor/settle` has no parameters.

## What happens

| Answer to `lease` | Result |
|---|---|
| admit | The job goes on. |
| defer or shed (42), degraded (43), admit without a lease id | The work does not run. The job stops and is **green** (`circleci-agent step halt`). With `skip_exit` above 0, the step fails with that status. |
| denied (44) | The step fails with 44. |
| `quelor` is missing | The step fails with 127. |

A halted job counts as successful, so **jobs that depend on it still start**.
If a later job needs this work to be done, set `skip_exit: 43`.

## How settle knows the outcome

A CircleCI step cannot read the job status. So `quelor/settle` has two steps:

1. A `when: on_success` step writes a marker. CircleCI runs it only when every
   earlier step succeeded.
2. A `when: always` step settles. It sends exit code 0 if the marker is there,
   and 1 if not. It does not send the real exit code of the step that failed.

A settle error is printed and does not change the job status.

## How renewal works

A lease expires after the daemon's `lease_ttl` (default 30s) unless it is
renewed. `quelor/lease` starts a background step that renews it every
`renew_every` seconds. `quelor/settle` ends that step. Keep
`2 x (renew_every + 3)` seconds under `lease_ttl`.

## Limits

- **A lost lease does not stop your steps.** If renewal is denied or fails twice
  in a row, the renew step and `settle` print a warning, and the work goes on.
  The daemon may give the slot to another job. If the work must stop, run it
  with [`quelor-run.sh`](../../examples/ci/quelor-run.sh) instead.
- `settle` must be the last step. A step after it is not part of the outcome.
- The outcome does not cover `background: true` steps that are still running or
  that failed.
- A cancelled job, a job that reaches its time limit, or a lost runner does not
  settle. The lease then expires after `lease_ttl`.
- One lease at a time in a job. Each parallel node gets its own lease.
- The scripts need Bash. They are not tested on Windows executors.
- These commands have not been run in a real CircleCI job yet. The tests run the
  command scripts against a stub `quelor` and a stub `circleci-agent`.

## Develop

The source is in `src/`. Pack and validate with the
[CircleCI CLI](https://circleci.com/docs/local-cli/), from the repository root:

```sh
circleci orb pack integrations/circleci/src > /tmp/orb.yml
circleci orb validate /tmp/orb.yml
circleci config validate integrations/circleci/example-config.yml
```

`example-config.yml` is built from `src/`. After a change to the source, build
it again and run the tests:

```sh
UPDATE=1 go test ./integrations/ci -run CircleCIExample
go test ./integrations/ci -run CircleCI
```
