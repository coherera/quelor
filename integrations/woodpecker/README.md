# Woodpecker

Build the disposable daemon fixture on the Docker host used by your agent:

```sh
docker build -t quelor-ci-demo:local -f integrations/ci/Dockerfile .
```

Copy [pipeline.yaml](pipeline.yaml) to `.woodpecker/quelor.yaml`. It is a
complete pipeline: a job-local `quelord` service, a pinned CLI and wrapper,
readiness polling, and a protected command that prints `admit: protected work
started`. Replace the final `bash -c` command with your tests. The fixture
config reserves one `runner_slots` lease and deliberately has no token; keep
it on the job network. Each pipeline gets its own daemon, so this is an
executable demonstration, not a shared limit across all pipelines.

```yaml
steps:
  - name: heavy-tests
    image: golang:1.26-bookworm
    environment:
      QUELOR_URL: http://quelord:8080
      QUELOR_HOLDER: woodpecker
      QUELOR_SKIP_EXIT: "43"
    commands:
      - export GOBIN=/tmp/quelor-bin
      - go install github.com/coherera/quelor/cmd/quelor@5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3
      - curl --fail --silent --show-error --location https://raw.githubusercontent.com/coherera/quelor/5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3/examples/ci/quelor-run.sh --output /tmp/quelor-run.sh
      - for i in $(seq 1 60); do curl --fail --silent "$QUELOR_URL/healthz" && break; sleep 1; done
      - >-
        QUELOR_BIN=/tmp/quelor-bin/quelor bash /tmp/quelor-run.sh
        --unit "$CI_REPO/$CI_PIPELINE_NUMBER/$CI_STEP_NAME"
        --demand runner_slots=1 --wait 30s --priority change --
        bash -c 'echo "admit: protected work started"; printf "hello from Woodpecker\n"'
services:
  - name: quelord
    image: quelor-ci-demo:local
```

To enforce a shared pool, remove the demo service, set `QUELOR_URL` to your
shared daemon, and inject `QUELOR_TOKEN` from a Woodpecker secret:

```yaml
environment:
  QUELOR_URL: https://quelord.example.com
  QUELOR_HOLDER: woodpecker
  QUELOR_TOKEN:
    from_secret: quelor_token
  QUELOR_SKIP_EXIT: "43"
```

Provision the holder token on the daemon. Do not print it or pass it as a
flag. For agents on another Docker host, publish the demo image in your own
registry and replace the service image with its immutable digest. The Go job
image supplies Bash, curl and Go 1.26+; allow outbound HTTPS for installation.
The CLI and wrapper are pinned to merged commit `5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3`
(#98 and #113) until released.

The unit is `$CI_REPO/$CI_PIPELINE_NUMBER/$CI_STEP_NAME`. Only an admitted
lease runs the command; defer/shed/degraded fail with `43`, deny with `44`.
Settle preserves the command's exit status and also runs for SIGINT/SIGTERM.
The wrapper renews the lease automatically while the command runs (every
`$QUELOR_RENEW_EVERY` seconds, default `10`) and stops the command if renewal is
denied or fails twice in a row; SIGKILL/runner loss relies on lease expiry.
The `admit:` marker is inside the protected command, followed by the CLI's
`settle verdict=settled` line.

Run it locally with the actual Woodpecker Docker executor:

```sh
woodpecker-cli exec --local --backend-engine docker \
  --repo coherera/quelor --pipeline-number 105 integrations/woodpecker/pipeline.yaml
```

See [verification.md](../verification.md) for recorded runner output.
