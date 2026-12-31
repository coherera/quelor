# Runs only when every earlier step succeeded (when: on_success).
dir="${QUELOR_ORB_STATE_ROOT:-/tmp}/quelor-orb-${CIRCLE_WORKFLOW_JOB_ID:-${CIRCLE_BUILD_NUM:-local}}-${CIRCLE_NODE_INDEX:-0}"
if [ -f "$dir/lease" ]; then
  cp "$dir/lease" "$dir/succeeded"
fi
