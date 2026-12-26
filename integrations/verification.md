# CI adapter verification

These are real local Docker executor runs, not shell-only simulations. The
GitLab job ran on an ephemeral GitLab CE 18.6.1 instance with GitLab Runner
18.6.1; Woodpecker CLI 3.21.0 and Forgejo Runner 12.13.3 executed the checked-in
pipeline files with their Docker backends. The daemon in all three was built
with `integrations/ci/Dockerfile` (digest-pinned base images, non-root `quelord`
user, and merged `5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3` source). No holder
token was needed for the isolated demo daemon.

The recipes now pin merged commit `5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3`
(combining #98 and #113), including automatic background lease renewal in
`examples/ci/quelor-run.sh`. The wrapper captures the acquire output;
the `admit:` marker below is emitted inside the protected command and can only
appear after the wrapper receives admit plus a lease ID. The settle output is
emitted by the real CLI, not the demo command.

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

## Admission contract

`go test -v ./integrations/ci` executes the acquisition commands extracted
from all three YAML files against a protocol fixture. All 36 cases passed
(12 per platform): admit, work exit 7 (settled with 7), settle failure,
defer, shed, degraded, deny, admit without a lease ID, unexpected acquire
exit codes 1 and 2, and SIGINT/SIGTERM cancellation (settled with 130/143).
Refused work never prints the protected marker or calls settle. The GitLab
check also verifies the project/pipeline/job unit and that input text
containing shell syntax remains one literal demand argument. Wrapper renewal,
HUP, and lost-lease termination are also covered by `tests/quelor-run_test.sh`.

These deterministic cases test adapter behavior; they are separate from the
real-daemon, real-runner admission/settlement runs above.

`go test -race ./...` passed for the complete repository plus this adapter
package on Linux/amd64 (Go 1.26 in the pipeline image). The shell contract
tests target Linux, matching the three recipes' Linux container images.
`go build ./...`, `go vet ./...`, and `golangci-lint run` (v2.15.0,
repository configuration) also passed; the linter reported `0 issues`.
