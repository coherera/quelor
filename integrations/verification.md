# CI adapter verification

These are real local Docker executor runs, not shell-only simulations. The
GitLab job ran on an ephemeral GitLab CE 18.6.1 instance with GitLab Runner
18.6.1; Woodpecker CLI 3.21.0 and Forgejo Runner 12.13.3 executed the checked-in
pipeline files with their Docker backends. The daemon in all three was built
with `integrations/ci/Dockerfile` (digest-pinned base images, non-root `quelord`
user, and merged `5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3` source).

The recipes now pin merged commit `da93052036340b0842c27a47631f2c2fcae569f5`
(which includes #98, #113, and #132), configure `shared_token_env: QUELOR_TOKEN`
on the demo `quelord` service and job steps, and append a per-invocation
`JOB_ID=$(cat /proc/sys/kernel/random/uuid)` to the Woodpecker and Forgejo
units so parallel matrix jobs and re-runs never share one lease. The wrapper
captures the acquire output; the `admit:` marker below is emitted inside the
protected command and can only appear after the wrapper receives admit plus a
lease ID. The settle output is emitted by the real CLI, not the demo command.

## GitLab

Uploaded `gitlab/template.yml` unchanged as `/template.yml` and consumed it
using `include:local` with inputs `runner_slots=1`, `30s`, `maintenance`.
The `heavy-tests` job extends `.quelor`, adds the demo `quelord` service, sets
`QUELOR_URL=http://quelord:8080`, and uses this command:

```sh
echo "admit: protected work started"; echo "hello from GitLab"
```

`POST /api/v4/projects/1/ci/lint` returned `valid: true`, `errors: []`,
`warnings: []`. Its merged YAML contained the supplied input values. Pipeline
1 / job 1 completed with status `success`:

```text
admit: protected work started
hello from GitLab
settle verdict=settled lease_id=bac71749c746fc3827c9f7811fa291f2
Job succeeded
```

GitLab.com additionally accepted the template plus a consuming job as
"Pipeline syntax is correct" in its pipeline editor. Running a job there was
blocked by the account's additional CI identity verification, so the actual
runner evidence above is from the local GitLab instance.

## Woodpecker

```sh
docker build -t quelor-ci-demo:local -f integrations/ci/Dockerfile .
woodpecker-cli exec --local --backend-engine docker \
  --repo coherera/quelor --pipeline-number 105 integrations/woodpecker/pipeline.yaml
```

The process exited 0:

```text
[heavy-tests:L25:15s] admit: protected work started
[heavy-tests:L26:15s] hello from Woodpecker
[heavy-tests:L27:15s] settle verdict=settled lease_id=63135f56efd89737d647724e7b6a0e31
```

## Forgejo

```sh
forgejo-runner exec --workflows integrations/forgejo/workflow.yml --event push
```

The process exited 0 and the runner cleaned up its service and network:

```text
[Quelor runner slot/heavy-tests]   | admit: protected work started
[Quelor runner slot/heavy-tests]   | hello from Forgejo
[Quelor runner slot/heavy-tests]   | settle verdict=settled lease_id=6dc6bb3f19db6c089f477c917110a50d
[Quelor runner slot/heavy-tests]   Success - Main Run admitted work and settle
[Quelor runner slot/heavy-tests] Job succeeded
```

## Authenticated `da93052` fixture verification

After updating the pinned commit to `da93052036340b0842c27a47631f2c2fcae569f5`,
adding `shared_token_env: QUELOR_TOKEN` to `integrations/ci/quelord.yaml` (#132),
and appending `JOB_ID=$(cat /proc/sys/kernel/random/uuid)` to the Woodpecker and
Forgejo units, the rebuilt `quelor-ci-demo:local` image was verified directly on
a Docker bridge network:

1. Starting `quelor-ci-demo:local` without `QUELOR_TOKEN` exited `1` with
   `quelord: refusing to serve 0.0.0.0:8080 without authentication`.
2. Starting `quelor-ci-demo:local` with `QUELOR_TOKEN` set ran as
   `uid=10001(quelord)` and answered `/healthz` with `{"status":"ok",...}`.
3. Running the pinned `da93052` `quelor` CLI and `examples/ci/quelor-run.sh` in
   a sibling `golang:1.26-bookworm` container on the same Docker network with
   `QUELOR_TOKEN` and `--unit "$CI_REPO/$CI_PIPELINE_NUMBER/$CI_STEP_NAME/$JOB_ID"`
   exited `0`:

```text
JOB_ID=cd0c3d6d-399f-4724-a3e6-e8b86fb5faa8
settle verdict=settled lease_id=6079934d50f7c0d7f5a8042f9cb2882c
```

(The full GitLab Runner, Woodpecker CLI, and Forgejo Runner transcripts above
were captured earlier on `5b91db7`; this Docker run verifies the updated
`da93052` token and UUID-unit flow against the rebuilt fixture.)

## Admission contract

`go test -v ./integrations/ci` executes the commands extracted from all three
YAML files against a protocol fixture. All 54 contract tests passed (36
admission and signal cases—12 per platform: admit, work exit 7 settled with 7,
settle failure, defer, shed, degraded, deny, admit without a lease ID,
unexpected acquire exit codes 1 and 2, and SIGINT/SIGTERM cancellation settled
with 130/143—plus 2 parallel-unit uniqueness cases, 1 demo daemon token-wiring
check across Woodpecker, Forgejo, and GitLab, 2 demo-daemon fail-closed tests
verifying `quelord` exits 1 when `QUELOR_TOKEN` is unset or empty, 4
readiness-loop and readiness-timeout cases across Woodpecker and Forgejo, and 9
install-step success/failure checks covering `go install` and `curl --fail`
across GitLab `before_script`, Woodpecker, and Forgejo).
Refused work never prints the protected marker or calls settle. The GitLab
check also verifies the project/pipeline/job unit and that input text
containing shell syntax remains one literal demand argument; the Woodpecker
and Forgejo checks assert the per-invocation UUID suffix and distinct units
across runs. Wrapper renewal, HUP, and lost-lease termination are also covered
by `tests/quelor-run_test.sh`.

These deterministic cases test adapter behavior; they are separate from the
real-daemon, real-runner admission/settlement runs above.

`go test -race ./...` passed for the complete repository plus this adapter
package on Linux/amd64 (Go 1.26 in the pipeline image). The shell contract
tests target Linux, matching the three recipes' Linux container images.
`go build ./...`, `go vet ./...`, and `golangci-lint run` (v2.15.0,
repository configuration) also passed; the linter reported `0 issues`.
