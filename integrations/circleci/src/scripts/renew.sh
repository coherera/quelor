# Runs as a background step. Renews the lease until settle removes it.
set -uo pipefail

dir="${QUELOR_ORB_STATE_ROOT:-/tmp}/quelor-orb-${CIRCLE_WORKFLOW_JOB_ID:-${CIRCLE_BUILD_NUM:-local}}-${CIRCLE_NODE_INDEX:-0}"
[ -f "$dir/lease" ] || exit 0
id=$(cat "$dir/lease")
bin=$(cat "$dir/bin")
holder=$(cat "$dir/holder")
every=$(cat "$dir/every")
url=()
u=$(cat "$dir/url")
[ -z "$u" ] || url=(--url "$u")

held() { [ "$(cat "$dir/lease" 2> /dev/null)" = "$id" ]; }

misses=0
while held; do
  code=0
  "$bin" lease renew ${url[@]+"${url[@]}"} --timeout 3s --lease "$id" --holder "$holder" > /dev/null 2>&1 || code=$?
  held || break # settled while we were renewing
  case "$code" in
    0) misses=0 ;;
    *) misses=$((misses + 1))
       echo "quelor: lease not renewed (exit $code)" >&2 ;;
  esac
  if [ "$code" = 44 ] || [ "$misses" -ge 2 ]; then
    : > "$dir/lost"
    echo "quelor: WARNING: the lease may be lost. The orb cannot stop your steps." >&2
  fi
  [ "$code" != 44 ] || break
  # Sleep one second at a time, to end soon after settle.
  n=0
  while [ "$n" -lt "$every" ] && held; do
    sleep 1
    n=$((n + 1))
  done
done
