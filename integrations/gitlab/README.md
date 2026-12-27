# GitLab CI

Include the template and extend `.quelor`. This is a complete ten-line
`.gitlab-ci.yml`:

```yaml
include:
  - remote: https://raw.githubusercontent.com/coherera/quelor/<commit-sha>/integrations/gitlab/template.yml  # pin to the merged commit SHA or release tag
    inputs:
      demand: runner_slots=1
      wait: 10m
      priority: change
heavy-tests:
  extends: .quelor
  variables:
    QUELOR_COMMAND: 'echo "admit: protected work started"; make test'
```

Add `QUELOR_URL` and, when holder authentication is configured, `QUELOR_TOKEN`
under **Settings → CI/CD → Variables**. Mask tokens, protect them when
appropriate, and do not put them in YAML, command arguments, or job logs. Note
that `bash -c "$QUELOR_COMMAND"` runs as a child of `quelor-run.sh` and inherits
`QUELOR_TOKEN` from the job environment, so do not print `env` or run untrusted
code in the leased job. The daemon must be reachable from the runner;
`localhost` inside a Docker job is the job container, not the runner host. The
holder is `gitlab/$CI_PROJECT_PATH`; provision that holder's token on the daemon.

The unit is `$CI_PROJECT_PATH/$CI_PIPELINE_ID/$CI_JOB_ID`. Inputs are passed as
quoted environment values, never inserted into shell source. `demand` accepts
one `resource=n` pair; `wait` is a Go duration; `priority` is one of the five
documented priorities. Change `QUELOR_COMMAND` to your shell command; its exit
status becomes the job's exit status and is sent in settle. Set the job's
`timeout` longer than the wait plus the work. The wrapper renews the lease
automatically every `$QUELOR_RENEW_EVERY` seconds (default `10`) while the
command runs and stops the command if renewal is denied or fails twice in a row
(keep `2 * (interval + 3s)` below the daemon's `lease_ttl`, default `30s`).

The template installs the lease CLI and the auto-renewing, cancellation-safe
wrapper from merged commit `da93052036340b0842c27a47631f2c2fcae569f5` (which
includes #98 and #113) because the released CLI does not yet contain `lease`.
Replace `<commit-sha>` in the `include` above with the merged commit SHA or a
release tag so production pipelines never float on a mutable branch. A runner
needs outbound HTTPS, Go 1.26+, Bash and curl; the default image provides those.
If you override `before_script`, preserve the install steps.

Only an admit with a lease ID starts the command. Defer, shed and degraded
responses do not run it and fail the job with `43` (`QUELOR_SKIP_EXIT`); deny
fails with `44`. To deliberately mark skipped work successful, set
`QUELOR_SKIP_EXIT: "0"`. Settle runs on success, failure, SIGINT and SIGTERM;
SIGKILL or runner loss can only be recovered by lease expiry. The `admit:` line
in the example is printed by protected work, so its presence shows admission;
`settle verdict=settled` comes from the real CLI.

Validate the consuming configuration with GitLab **Build → Pipeline editor →
Validate** (CI lint resolves the include and its inputs). See
[verification.md](../verification.md) for the real runner validation.
