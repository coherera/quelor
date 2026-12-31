# Get a lease and record it for the renew and settle steps.
set -uo pipefail

dir="${QUELOR_ORB_STATE_ROOT:-/tmp}/quelor-orb-${CIRCLE_WORKFLOW_JOB_ID:-${CIRCLE_BUILD_NUM:-local}}-${CIRCLE_NODE_INDEX:-0}"
bin=${QUELOR_ORB_BIN:-quelor}
holder=${QUELOR_ORB_HOLDER:-${QUELOR_HOLDER:-circleci}}
unit=${QUELOR_ORB_UNIT:-circleci/${CIRCLE_PROJECT_USERNAME:-}/${CIRCLE_PROJECT_REPONAME:-}/${CIRCLE_BUILD_NUM:-local}/${CIRCLE_NODE_INDEX:-0}/$$-$RANDOM}

case "$QUELOR_ORB_RENEW_EVERY" in
  ''|*[!0-9]*|0*) echo "quelor: renew_every must be a whole number of seconds, 1 or more" >&2; exit 2 ;;
esac
if ! command -v "$bin" > /dev/null 2>&1; then
  echo "quelor: binary '$bin' not found; install quelor before quelor/lease" >&2
  exit 127
fi
if [ -f "$dir/lease" ]; then
  echo "quelor: this job already holds a lease; run quelor/settle first" >&2
  exit 2
fi
rm -rf "$dir"
if ! (umask 077 && mkdir "$dir"); then
  echo "quelor: cannot create $dir" >&2
  exit 1
fi

url=()
[ -z "$QUELOR_ORB_URL" ] || url=(--url "$QUELOR_ORB_URL")

code=0
out=$("$bin" lease acquire ${url[@]+"${url[@]}"} --holder "$holder" --unit "$unit" \
  --demand "$QUELOR_ORB_DEMAND" --wait "$QUELOR_ORB_WAIT" \
  --priority "$QUELOR_ORB_PRIORITY") || code=$?
printf '%s\n' "$out"

# Do not run the work, and do not fail the job unless skip_exit says so.
skip() {
  echo "quelor: not running the work ($1)" >&2
  if [ "$QUELOR_ORB_SKIP_EXIT" != 0 ]; then
    exit "$QUELOR_ORB_SKIP_EXIT"
  fi
  # If the job cannot be halted, fail: the work must not run.
  circleci-agent step halt || exit 1
  exit 0
}

case "$code" in
  0) ;;
  42|43) skip "exit $code" ;;
  44) echo "quelor: denied" >&2; exit 44 ;;
  *) echo "quelor: lease acquire failed with exit $code" >&2; exit "$code" ;;
esac

# lease_id, when present, directly follows verdict. Anchor on that so text from
# the daemon can never be read as a lease id.
id=$(printf '%s\n' "$out" | sed -n 's/^acquire verdict=admit lease_id=\([^ ]*\).*/\1/p')
[ -n "$id" ] || skip "admitted without a lease id"

printf '%s\n' "$bin" > "$dir/bin"
printf '%s\n' "$holder" > "$dir/holder"
printf '%s\n' "$QUELOR_ORB_URL" > "$dir/url"
printf '%s\n' "$QUELOR_ORB_RENEW_EVERY" > "$dir/every"
printf '%s\n' "$id" > "$dir/lease"
