#!/usr/bin/env bash
# quelor-run: lease from quelord, run a command, settle with its exit code.
#
# Works in any CI system or shell that can run bash: GitLab CI, Buildkite,
# Jenkins, CircleCI, Woodpecker, Forgejo Actions, a cron job, an agent wrapper.
#
#   QUELOR_URL=http://quelord:8080 QUELOR_HOLDER=ci \
#     examples/ci/quelor-run.sh --unit "build-$CI_JOB_ID" --demand runner_slots=1 --wait 10m -- make test
#
# Everything before `--` is passed to `quelor lease acquire`; everything after
# it is the command. $QUELOR_TOKEN, if set, is the holder token.
#
# Exit status:
#   the command's own status when it ran;
#   $QUELOR_SKIP_EXIT (default 0) when Quelor said not now (defer, shed) or
#     could not answer (degraded): the command did not run;
#   44 when the request was denied (bad token, unknown resource): fix the config.
set -uo pipefail

QUELOR_BIN=${QUELOR_BIN:-quelor}
HOLDER=${QUELOR_HOLDER:-ci}
SKIP_EXIT=${QUELOR_SKIP_EXIT:-0}

acq=()
while [ $# -gt 0 ] && [ "$1" != "--" ]; do acq+=("$1"); shift; done
if [ "${1:-}" != "--" ] || [ $# -lt 2 ]; then
  echo "usage: quelor-run.sh <quelor lease acquire flags> -- <command> [args...]" >&2
  exit 2
fi
shift

# The plain output is one line: acquire verdict=<v> [lease_id=<id>] [reason=<text>] [wake_at=<t>]
out=$("$QUELOR_BIN" lease acquire --holder "$HOLDER" "${acq[@]}")
code=$?
lease_id=$(printf '%s\n' "$out" | sed -n 's/.* lease_id=\([^ ]*\).*/\1/p')
reason=$(printf '%s\n' "$out" | sed -n 's/.* reason=\(.*\)$/\1/p' | sed 's/ wake_at=.*//')

case "$code" in
  0) ;;
  42|43)
    echo "quelor: not running (exit $code${reason:+, $reason})" >&2
    exit "$SKIP_EXIT" ;;
  44)
    echo "quelor: denied${reason:+ ($reason)}" >&2
    exit 44 ;;
  *)
    echo "quelor: lease acquire failed with exit $code" >&2
    exit "$code" ;;
esac
if [ -z "$lease_id" ]; then
  echo "quelor: admitted without a lease id; not running" >&2
  exit "$SKIP_EXIT"
fi

settle() {
  "$QUELOR_BIN" lease settle --holder "$HOLDER" --lease "$lease_id" --exit-code "$1" >&2 \
    || echo "quelor: settle failed; the lease will expire on its own" >&2
}
# Settle even when the job is cancelled.
trap 'settle 130; exit 130' INT TERM

"$@"
status=$?
trap - INT TERM
settle "$status"
exit "$status"
