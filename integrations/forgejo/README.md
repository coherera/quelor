# Forgejo Actions

Build the disposable service image on your runner's Docker host:

```sh
docker build -t quelor-ci-demo:local -f integrations/ci/Dockerfile .
```

Copy [workflow.yml](workflow.yml) to `.forgejo/workflows/quelor.yml`. Configure
a Docker-capable Forgejo runner with the `docker` label (or change `runs-on`
to an existing Docker label). This complete workflow runs in a Go container
and connects to the `quelord` service by its network alias, not `localhost`.
Replace the protected `bash -c` command with your tests; add a checkout step
if they need your repository files. This hello-world fixture needs no checkout.

```yaml
name: Quelor runner slot
on: [push, workflow_dispatch]
jobs:
  heavy-tests:
    runs-on: docker
    container:
      image: golang:1.26-bookworm
    services:
      quelord:
        image: quelor-ci-demo:local
    env:
      QUELOR_URL: http://quelord:8080
      QUELOR_HOLDER: forgejo
      QUELOR_SKIP_EXIT: "43"
      QUELOR_UNIT: ${{ github.repository }}/${{ github.run_id }}/${{ github.job }}
    steps:
      - name: Install pinned lease client and wrapper
        run: |
          GOBIN=/tmp/quelor-bin go install github.com/coherera/quelor/cmd/quelor@5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3
          curl --fail --silent --show-error --location https://raw.githubusercontent.com/coherera/quelor/5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3/examples/ci/quelor-run.sh --output /tmp/quelor-run.sh
      - name: Run admitted work and settle
        run: |
          for i in $(seq 1 60); do
            curl --fail --silent "$QUELOR_URL/healthz" && break
            sleep 1
          done
          QUELOR_BIN=/tmp/quelor-bin/quelor bash /tmp/quelor-run.sh \
            --unit "$QUELOR_UNIT" --demand runner_slots=1 --wait 30s \
            --priority change -- bash -c 'echo "admit: protected work started"; printf "hello from Forgejo\n"'
```

The syntax resembles GitHub Actions, but workflows live under
`.forgejo/workflows/`; runner labels are configured by your Forgejo operator,
not GitHub-hosted runner names. The `github.repository`, `github.run_id` and
`github.job` expressions are the compatibility context supported by Forgejo.
Use fully qualified action URLs when adding actions so their origin does not
depend on the instance's default actions URL. No external action is needed here.

The fixture has a single local `runner_slots` lease and no holder token;
keep it on the job network. A per-job daemon demonstrates the lifecycle but
does not limit other workflows. To share capacity, remove `services`, point
`QUELOR_URL` at your existing shared daemon, and supply
`QUELOR_TOKEN: ${{ secrets.QUELOR_TOKEN }}` in `env`. Provision the `forgejo`
holder's token on that daemon. Never put tokens in command flags or logs.
For a runner on another host, push the demo image to your registry and use its
immutable digest. The job image needs outbound HTTPS, Go 1.26+, Bash and curl.
The CLI and wrapper are pinned to merged commit `5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3`
(#98 and #113) because the lease CLI is not yet in a release.

The unit is `repository/run_id/job`. Only admit starts the protected command;
defer/shed/degraded fail with `43`, deny with `44`. Normal completion and
SIGINT/SIGTERM settle the lease with the command's exit status. The wrapper
renews the lease automatically while the command runs (every `$QUELOR_RENEW_EVERY`
seconds, default `10`) and stops the command if renewal is denied or fails twice
in a row; SIGKILL/runner loss relies on lease expiry. The `admit:`
marker is printed inside protected work and the settle line by the real CLI.

After installing Forgejo Runner, test with its actual Docker executor:

```sh
forgejo-runner exec --workflows integrations/forgejo/workflow.yml --event push
```

See [verification.md](../verification.md) for recorded runner output.
