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
# The lease is renewed every $QUELOR_RENEW_EVERY seconds (default 10) while the
# command runs. An expired lease gives the slot to the next job, so the command is
# stopped when a renewal is denied, or fails twice in a row. A renewal gives up
# after 3 seconds: keep 2 x (interval + 3) under the daemon's lease_ttl (default
# 30s) so that this happens in time.
#
# Exit status:
#   the command's own status when it ran;
#   $QUELOR_SKIP_EXIT (default 0) when Quelor said not now (defer, shed) or
#     could not answer (degraded): the command did not run;
#   44 when the request was denied (bad token, unknown resource): fix the config;
#   2 on a usage error; 128+signal when cancelled.
set -uo pipefail

QUELOR_BIN=${QUELOR_BIN:-quelor}
HOLDER=${QUELOR_HOLDER:-ci}
SKIP_EXIT=${QUELOR_SKIP_EXIT:-0}
RENEW_EVERY=${QUELOR_RENEW_EVERY:-10}
case "$RENEW_EVERY" in
  *[!0-9]*|0*) echo "quelor-run.sh: QUELOR_RENEW_EVERY must be a whole number of seconds, 1 or more" >&2; exit 2 ;;
esac

usage() {
  echo "usage: quelor-run.sh <quelor lease acquire flags> -- <command> [args...]" >&2
  exit 2
}

acq=()
common=() # flags that renew and settle need too
while [ $# -gt 0 ] && [ "$1" != "--" ]; do
  case "$1" in
    --holder|--holder=*|-holder|-holder=*)
      echo "quelor-run.sh: set the holder with QUELOR_HOLDER, not --holder (settle must use the same one)" >&2
      exit 2 ;;
    --json|--json=*|-json|-json=*)
      echo "quelor-run.sh: --json is not supported; the script reads the plain output" >&2
      exit 2 ;;
    --url|-url|--timeout|-timeout)
      [ $# -ge 2 ] || usage
      common+=("$1" "$2"); shift 2; continue ;;
    --url=*|-url=*|--timeout=*|-timeout=*)
      common+=("$1"); shift; continue ;;
  esac
  acq+=("$1"); shift
done
if [ "${1:-}" != "--" ] || [ $# -lt 2 ] || [ ${#acq[@]} -eq 0 ]; then usage; fi
shift

# lease <op> <flags...>: every call uses the same daemon and holder.
lease() {
  local op=$1; shift
  # exec, so a signal to a background lease call reaches quelor itself. A flag in
  # "$@" comes last, so it wins over the same flag from the command line.
  exec "$QUELOR_BIN" lease "$op" ${common[@]+"${common[@]}"} "$@" --holder "$HOLDER"
}

out_file=$(mktemp) || exit 1
acquirer=
child=
renewer=
lease_id=
trap 'rm -f "$out_file"' EXIT

# The plain output is one line: acquire verdict=<v> [lease_id=<id>] [reason=<text>] [wake_at=<t>]
# lease_id, when present, always directly follows verdict; anchor on that so a
# daemon-supplied reason can never be read as a lease id.
read_lease_id() {
  lease_id=$(sed -n 's/^acquire verdict=admit lease_id=\([^ ]*\).*/\1/p' "$out_file")
}

# Stop renewing, then settle once. Signals are ignored from here on, so a second
# cancel cannot interrupt the settle.
finish() {
  trap '' INT TERM HUP
  if [ -n "$renewer" ]; then
    kill "$renewer" 2>/dev/null
    wait "$renewer" 2>/dev/null
  fi
  [ -n "$lease_id" ] || return 0
  (lease settle --lease "$lease_id" --exit-code "$1") >&2 \
    || echo "quelor: settle failed; the lease will expire on its own" >&2
}

on_signal() {
  trap '' INT TERM HUP
  if [ -n "$child" ]; then
    kill -TERM -- "-$child" 2>/dev/null # the command and everything it started
    wait "$child" 2>/dev/null
  elif [ -n "$acquirer" ]; then
    kill -TERM -- "-$acquirer" 2>/dev/null
    wait "$acquirer" 2>/dev/null
    read_lease_id
  fi
  finish "$1"
  exit "$1"
}
trap 'on_signal 130' INT
trap 'on_signal 143' TERM
trap 'on_signal 129' HUP

# Job control gives a background job its own process group, so a cancel reaches
# this script at once and can stop everything the command started.
set -m
lease acquire "${acq[@]}" > "$out_file" &
acquirer=$!
wait "$acquirer"
code=$?
reason=$(sed -n 's/.* reason=\(.*\)$/\1/p' "$out_file" | sed 's/ wake_at=.*//')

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
read_lease_id
if [ -z "$lease_id" ]; then
  echo "quelor: admitted without a lease id; not running" >&2
  exit "$SKIP_EXIT"
fi

"$@" <&0 &
child=$!
set +m

renew_loop() {
  local job= misses=0
  trap '[ -n "$job" ] && kill "$job" 2>/dev/null; exit 0' TERM
  trap '' INT HUP
  while :; do
    kill -0 $$ 2>/dev/null || exit 0 # the script is gone: let the lease expire
    lease renew --timeout 3s --lease "$lease_id" > /dev/null 2>&1 & job=$!
    wait "$job"
    case $? in
      0) misses=0 ;;
      44) misses=2 ;;
      *) misses=$((misses + 1)) ;;
    esac
    [ "$misses" -eq 0 ] || echo "quelor: lease not renewed" >&2
    if [ "$misses" -ge 2 ]; then
      echo "quelor: stopping the command, the slot may be given away" >&2
      kill -TERM -- "-$child" 2>/dev/null
      exit 0
    fi
    sleep "$RENEW_EVERY" & job=$!
    wait "$job"
  done
}
renew_loop &
renewer=$!

wait "$child"
status=$?
finish "$status"
exit "$status"
