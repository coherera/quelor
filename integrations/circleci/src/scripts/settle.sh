# Settle the lease once. Never report success without the success marker.
set -uo pipefail

dir="${QUELOR_ORB_STATE_ROOT:-/tmp}/quelor-orb-${CIRCLE_WORKFLOW_JOB_ID:-${CIRCLE_BUILD_NUM:-local}}-${CIRCLE_NODE_INDEX:-0}"
if [ ! -f "$dir/lease" ]; then
  echo "quelor: no lease to settle"
  exit 0
fi
id=$(cat "$dir/lease")
bin=$(cat "$dir/bin")
holder=$(cat "$dir/holder")
url=()
u=$(cat "$dir/url")
[ -z "$u" ] || url=(--url "$u")

status=1
if [ "$(cat "$dir/succeeded" 2> /dev/null)" = "$id" ]; then
  status=0
fi
[ ! -f "$dir/lost" ] || echo "quelor: WARNING: renewal failed during this job; work may have run without a lease" >&2

# Removing the lease file ends the renew step.
rm -f "$dir/lease"
if ! "$bin" lease settle ${url[@]+"${url[@]}"} --lease "$id" --holder "$holder" --exit-code "$status"; then
  echo "quelor: settle failed; the lease will expire on its own" >&2
fi
rm -rf "$dir"
