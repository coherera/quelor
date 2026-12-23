#!/usr/bin/env bash
# Exercise the same admission script the composite Action runs, without GitHub.
set -euo pipefail
script="${1:?usage: admit_test.sh <admit-script>}"
script="$(cd "$(dirname "$script")" && pwd)/$(basename "$script")"
root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT

cat > "$root/quelor" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$@" > "$Q_ARG_LOG"
if [ -n "${GITHUB_OUTPUT:-}" ] && [ -n "$Q_STUB_OUTPUT" ]; then
  printf '%s' "$Q_STUB_OUTPUT" >> "$GITHUB_OUTPUT"
fi
printf '%s\n' "$Q_STUB_LINE"
exit "$Q_STUB_EXIT"
STUB
chmod +x "$root/quelor"

run_case() {
  local name="$1" cli_exit="$2" want_exit="$3" fail_on_defer="$4" mode="$5"
  local line="$6" cli_output="$7" reset="$8" optional="$9"
  local status=0 output="$root/output" summary="$root/summary"
  printf 'existing summary\n' > "$summary"
  printf 'existing summary\n' > "$root/expected-summary"
  printf 'existing=1\n' > "$output"
  printf 'existing=1\n' > "$root/expected"
  printf '%s' "${10}" > "$root/expected-stdout"
  printf '%s' "${11:-}" >> "$root/expected-summary"
  printf '%s\n' admit --resource github_api --need 5 --json > "$root/expected-args"
  if [ "$optional" = true ]; then printf '%s\n' --optional >> "$root/expected-args"; fi
  if [ "$mode" = file ]; then
    printf '%s' "$cli_output" >> "$root/expected"
    if [ "$cli_exit" = 0 ] || [ "$cli_exit" = 42 ] || [ "$cli_exit" = 43 ]; then
      printf 'reset=%s\n' "$reset" >> "$root/expected"
    fi
  fi

  (
    case "$mode" in
      file) export GITHUB_OUTPUT="$output";;
      empty) export GITHUB_OUTPUT="";;
      unset|no-summary) unset GITHUB_OUTPUT;;
    esac
    if [ "$mode" = no-summary ]; then
      unset GITHUB_STEP_SUMMARY
    else
      export GITHUB_STEP_SUMMARY="$summary"
    fi
    export PATH="$root:$PATH" Q_RESOURCE=github_api Q_NEED=5 Q_OPTIONAL="$optional"
    export Q_FAIL="$fail_on_defer" Q_STUB_EXIT="$cli_exit" Q_STUB_OUTPUT="$cli_output"
    export Q_STUB_LINE="$line" Q_ARG_LOG="$root/args"
    bash "$script"
  ) > "$root/stdout" 2> "$root/stderr" || status=$?
  if [ "$status" != "$want_exit" ]; then
    printf 'FAIL %s: exit %s, expected %s\n' "$name" "$status" "$want_exit" >&2
    cat "$root/stderr" >&2
    return 1
  fi
  if ! diff -u "$root/expected" "$output" ||
     ! diff -u "$root/expected-stdout" "$root/stdout" ||
     ! diff -u "$root/expected-summary" "$summary" ||
     ! diff -u "$root/expected-args" "$root/args" ||
     [ -s "$root/stderr" ]; then
    printf 'FAIL %s: output differs\n' "$name" >&2
    cat "$root/stderr" >&2
    return 1
  fi
  printf 'PASS %s\n' "$name"
}

timestamp=2026-10-31T15:00:00Z
admit=$'verdict=admit\nremaining=7\n'
defer=$'verdict=defer\nremaining=0\n'
degraded=$'verdict=degraded\nremaining=\n'
required=$'verdict=degraded\nremaining=0\n'
result() {
  printf '{"resource":"github_api","need":5,"remaining":%s,"reset":"%s","reason":%s}' "$1" "$2" "$3"
}
admit_json=$(result 7 "$timestamp" '"remaining covers need"')
defer_reason="remaining 0 < need 5; reset $timestamp (60 seconds until reset)"
defer_json=$(result 0 "$timestamp" "\"$defer_reason\"")
required_json=$(result 0 "" '"remaining 0 < need 5; demand is required"')
unknown_json=$(result 0 '0001-01-01T00:00:00Z' '"rate-limit read failed: private URL\r\n::error::%0A<script>[link](https://example.test)"')

admit_log="admit github_api need=5 remaining=7 reset=$timestamp"$'\n'
defer_log="defer github_api need=5 remaining=0 reset=$timestamp"$'\n'
defer_log+="::notice::Quelor defer: $defer_reason. Remaining: 0. Reset: $timestamp."$'\n'
defer_summary=$'\n### Quelor: defer\n\n'
defer_summary+="- Reason: remaining 0 &lt; need 5; reset $timestamp (60 seconds until reset)"$'\n'
defer_summary+="- Remaining: 0"$'\n'"- Reset: $timestamp"$'\n'
unknown_log=$'degraded github_api need=5 remaining=0 reset=\n::notice::Quelor degraded: Rate-limit reading unavailable. Remaining: unknown. Reset: unknown.\n'
unknown_summary=$'\n### Quelor: degraded\n\n- Reason: Rate-limit reading unavailable\n- Remaining: unknown\n- Reset: unknown\n'
required_log=$'degraded github_api need=5 remaining=0 reset=\n::notice::Quelor degraded: remaining 0 < need 5; demand is required. Remaining: 0. Reset: unknown.\n'
required_summary=$'\n### Quelor: degraded\n\n- Reason: remaining 0 &lt; need 5; demand is required\n- Remaining: 0\n- Reset: unknown\n'

run_case 'admit stays quiet' 0 0 false file "$admit_json" "$admit" "$timestamp" false "$admit_log"
run_case 'defer' 42 0 false file "$defer_json" "$defer" "$timestamp" true "$defer_log" "$defer_summary"
run_case 'defer with failure flag' 42 42 true file "$defer_json" "$defer" "$timestamp" true "$defer_log" "$defer_summary"
run_case 'degraded with missing reset' 43 0 false file "$required_json" "$required" "" false "$required_log" "$required_summary"
run_case 'degraded with epoch reset' 43 43 true file "$(result 0 '1970-01-01T00:00:00Z' '"remaining 0 < need 5; demand is required"')" "$required" "" false "$required_log" "$required_summary"
run_case 'degraded hides error detail' 43 43 true file "$unknown_json" "$degraded" "" false "$unknown_log" "$unknown_summary"
run_case 'unexpected exit' 9 9 false file "" "" "" false ""
run_case 'empty GITHUB_OUTPUT' 42 0 false empty "$defer_json" "$defer" "" true "$defer_log" "$defer_summary"
run_case 'unset GITHUB_OUTPUT' 0 0 false unset "$admit_json" "$admit" "" false "$admit_log"
run_case 'unset summary path' 42 0 false no-summary "$defer_json" "$defer" "" true "$defer_log"
epoch_defer_json=$(result 0 '1970-01-01T00:00:00Z' '"remaining 0 < need 5; reset 1970-01-01T00:00:00Z (0 seconds until reset)"')
epoch_defer_log=$'defer github_api need=5 remaining=0 reset=\n::notice::Quelor defer: remaining 0 < need 5. Remaining: 0. Reset: unknown.\n'
epoch_defer_summary=$'\n### Quelor: defer\n\n- Reason: remaining 0 &lt; need 5\n- Remaining: 0\n- Reset: unknown\n'
run_case 'defer hides epoch reset' 42 0 false file "$epoch_defer_json" "$defer" "" true "$epoch_defer_log" "$epoch_defer_summary"
