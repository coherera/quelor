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
printf '%s\n' "$@" >> "$Q_ARG_LOG"
if [ -n "${GITHUB_OUTPUT:-}" ] && [ -n "$Q_STUB_OUTPUT" ]; then
  printf '%s' "$Q_STUB_OUTPUT" >> "$GITHUB_OUTPUT"
fi
printf '%s\n' "$Q_STUB_LINE"
exit "$Q_STUB_EXIT"
STUB
chmod +x "$root/quelor"
bash_path="$(command -v bash)"
mkdir "$root/no-jq"
ln -s "$bash_path" "$root/no-jq/bash"
ln -s "$root/quelor" "$root/no-jq/quelor"

run_case() {
  local name="$1" cli_exit="$2" want_exit="$3" fail_on_defer="$4" mode="$5"
  local line="$6" cli_output="$7" reset="$8" optional="$9"
  local want_stderr="${12:-}" resource="${13:-github_api}"
  local status=0 output="$root/output" summary="$root/summary"
  : > "$root/args"
  printf 'existing summary\n' > "$summary"
  printf 'existing summary\n' > "$root/expected-summary"
  printf 'existing=1\n' > "$output"
  printf 'existing=1\n' > "$root/expected"
  printf '%s' "${10}" > "$root/expected-stdout"
  printf '%s' "${11:-}" >> "$root/expected-summary"
  printf '%s' "$want_stderr" > "$root/expected-stderr"
  printf '%s\n' admit --resource "$resource" --need 5 > "$root/expected-args"
  if [ "$mode" != no-jq ]; then printf '%s\n' --json >> "$root/expected-args"; fi
  if [ "$optional" = true ]; then printf '%s\n' --optional >> "$root/expected-args"; fi
  if [ "$mode" = file ] || [ "$mode" = no-jq ]; then
    printf '%s' "$cli_output" >> "$root/expected"
    if [ "$cli_exit" = 0 ] || [ "$cli_exit" = 42 ] || [ "$cli_exit" = 43 ]; then
      printf 'reset=%s\n' "$reset" >> "$root/expected"
    fi
  fi

  (
    case "$mode" in
      file|no-jq) export GITHUB_OUTPUT="$output";;
      empty) export GITHUB_OUTPUT="";;
      unset|no-summary) unset GITHUB_OUTPUT;;
    esac
    if [ "$mode" = no-summary ]; then
      unset GITHUB_STEP_SUMMARY
    else
      export GITHUB_STEP_SUMMARY="$summary"
    fi
    export PATH="$root:$PATH" Q_RESOURCE="$resource" Q_NEED=5 Q_OPTIONAL="$optional"
    export Q_FAIL="$fail_on_defer" Q_STUB_EXIT="$cli_exit" Q_STUB_OUTPUT="$cli_output"
    export Q_STUB_LINE="$line" Q_ARG_LOG="$root/args"
    if [ "$mode" = no-jq ]; then export PATH="$root/no-jq"; fi
    "$bash_path" "$script"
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
     ! diff -u "$root/expected-stderr" "$root/stderr"; then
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
run_case 'search budget defers' 42 0 false file "${defer_json/github_api/github_search}" "$defer" "$timestamp" true "${defer_log/github_api/github_search}" "$defer_summary" "" github_search
run_case 'defer with failure flag' 42 42 true file "$defer_json" "$defer" "$timestamp" true "$defer_log" "$defer_summary"
run_case 'degraded with missing reset' 43 0 false file "$required_json" "$required" "" false "$required_log" "$required_summary"
run_case 'degraded with epoch reset' 43 43 true file "$(result 0 '1970-01-01T00:00:00Z' '"remaining 0 < need 5; demand is required"')" "$required" "" false "$required_log" "$required_summary"
run_case 'degraded hides error detail' 43 43 true file "$unknown_json" "$degraded" "" false "$unknown_log" "$unknown_summary"
unexpected_stdout=$'first diagnostic\nsecond diagnostic'
for mode in file no-jq; do
  for fail in false true; do
    run_case "unexpected exit ($mode, fail-on-defer=$fail)" 9 9 "$fail" "$mode" \
      "$unexpected_stdout" $'existing_cli=1\n' "" false "$unexpected_stdout"$'\n'
  done
done
run_case 'empty GITHUB_OUTPUT' 42 0 false empty "$defer_json" "$defer" "" true "$defer_log" "$defer_summary"
run_case 'unset GITHUB_OUTPUT' 0 0 false unset "$admit_json" "$admit" "" false "$admit_log"
run_case 'unset summary path' 42 0 false no-summary "$defer_json" "$defer" "" true "$defer_log"
epoch_defer_json=$(result 0 '1970-01-01T00:00:00Z' '"remaining 0 < need 5; reset 1970-01-01T00:00:00Z (0 seconds until reset)"')
epoch_defer_log=$'defer github_api need=5 remaining=0 reset=\n::notice::Quelor defer: remaining 0 < need 5. Remaining: 0. Reset: unknown.\n'
epoch_defer_summary=$'\n### Quelor: defer\n\n- Reason: remaining 0 &lt; need 5\n- Remaining: 0\n- Reset: unknown\n'
run_case 'defer hides epoch reset' 42 0 false file "$epoch_defer_json" "$defer" "" true "$epoch_defer_log" "$epoch_defer_summary"

# The legacy success path must use the CLI's original text and output contract.
raw_admit_log="admit github_api need=5 remaining=7  reset=$timestamp"$'\n'
run_case 'admit without jq keeps raw output' 0 0 true no-jq "${raw_admit_log%$'\n'}" "$admit" "$timestamp" false "$raw_admit_log"

no_jq_warning=$'quelor: jq not found; skipping the admission summary and notice\n'
raw_defer="defer github_api need=5 remaining=0 reset=$timestamp"
raw_degraded="degraded github_api need=5 remaining=0 reset="
run_case 'defer without jq' 42 0 false no-jq "$raw_defer" "$defer" "$timestamp" true "$raw_defer"$'\n' "" "$no_jq_warning"
run_case 'defer without jq fails when requested' 42 42 true no-jq "$raw_defer" "$defer" "$timestamp" true "$raw_defer"$'\n' "" "$no_jq_warning"
run_case 'degraded without jq' 43 0 false no-jq "$raw_degraded" "$degraded" "" false "$raw_degraded"$'\n' "" "$no_jq_warning"
run_case 'degraded without jq fails when requested' 43 43 true no-jq "$raw_degraded" "$degraded" "" false "$raw_degraded"$'\n' "" "$no_jq_warning"

parse_warning=$'quelor: could not parse admission JSON; keeping the CLI result\n'
for bad_json in "" 'garbage'; do
  fixture=empty
  bad_stdout=""
  if [ -n "$bad_json" ]; then
    fixture=garbage
    bad_stdout="$bad_json"$'\n'
  fi
  for fail in false true; do
    run_case "admit preserves $fixture JSON (fail-on-defer=$fail)" 0 0 "$fail" file \
      "$bad_json" "$admit" "" false "$bad_stdout" "" "$parse_warning"
    run_case "admit preserves $fixture text without jq (fail-on-defer=$fail)" 0 0 "$fail" no-jq \
      "$bad_json" "$admit" "" false "$bad_stdout"
    defer_exit=0 degraded_exit=0
    if [ "$fail" = true ]; then defer_exit=42 degraded_exit=43; fi
    run_case "defer preserves $fixture JSON (fail-on-defer=$fail)" 42 "$defer_exit" "$fail" file \
      "$bad_json" "$defer" "" true "$bad_stdout" "" "$parse_warning"
    run_case "degraded preserves $fixture JSON (fail-on-defer=$fail)" 43 "$degraded_exit" "$fail" file \
      "$bad_json" "$degraded" "" false "$bad_stdout" "" "$parse_warning"
  done
done

missing_token_json=$(result 0 '0001-01-01T00:00:00Z' '"missing token: reading is unknown and is not treated as available"')
run_case 'missing token uses safe reason' 43 0 false file "$missing_token_json" "$degraded" "" false \
  "${unknown_log/Rate-limit reading unavailable/Missing token}" "${unknown_summary/Rate-limit reading unavailable/Missing token}"

bad_need_json=${required_json/\"need\":5/\"need\":5.5}
run_case 'non-integer need is unknown' 43 0 false file "$bad_need_json" "$required" "" false \
  "${required_log/need=5/need=unknown}" "$required_summary"
bad_remaining_json=$(result 0.5 "" '"remaining 0 < need 5; demand is required"')
bad_remaining_log=${required_log/remaining=0/remaining=unknown}
run_case 'non-integer remaining is unknown' 43 0 false file "$bad_remaining_json" "$degraded" "" false \
  "${bad_remaining_log/Remaining: 0/Remaining: unknown}" "${required_summary/Remaining: 0/Remaining: unknown}"
bad_resource_json=${unknown_json/github_api/unlisted}
run_case 'unlisted resource is unknown' 43 0 false file "$bad_resource_json" "$degraded" "" false \
  "${unknown_log/github_api/unknown}" "$unknown_summary"

# The CLI failed and its outputs cannot be written: keep the CLI's exit code, show its text, and say what was lost.
status=0
: > "$root/args"
PATH="$root:$PATH" Q_RESOURCE=github_api Q_NEED=5 Q_OPTIONAL=false Q_FAIL=false Q_STUB_EXIT=9 Q_STUB_LINE='cli text' \
  Q_STUB_OUTPUT=$'existing_cli=1\n' Q_ARG_LOG="$root/args" GITHUB_OUTPUT="$root" \
  "$bash_path" "$script" > "$root/stdout" 2> "$root/stderr" || status=$?
if [ "$status" != 9 ] || [ "$(cat "$root/stdout")" != 'cli text' ] || ! grep -qx 'quelor: could not publish CLI outputs' "$root/stderr"; then
  printf 'FAIL unwritable GITHUB_OUTPUT: exit %s\n' "$status" >&2
  cat "$root/stdout" "$root/stderr" >&2
  exit 1
fi
printf 'PASS unwritable GITHUB_OUTPUT\n'
