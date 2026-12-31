#!/usr/bin/env bash
# Exercise the same classification script the composite Action runs, without GitHub.
set -euo pipefail
script="${1:?usage: classify_test.sh <classify-script>}"
script="$(cd "$(dirname "$script")" && pwd)/$(basename "$script")"
root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT

cat > "$root/quelor" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$Q_ARG_LOG"
printf '%s\n' "$Q_STUB_LINE"
exit "$Q_STUB_EXIT"
STUB
chmod +x "$root/quelor"

# run_case <name> <CLI line> <CLI exit> <expected class, or "fails"> <timed-out> <log-file> <rules> [extra CLI args...]
run_case() {
  local name="$1" line="$2" cli_exit="$3" want="$4" timed_out="$5" log_file="$6" rules="$7"
  shift 7
  local status=0 output="$root/output"
  : > "$output"
  : > "$root/args"
  : > "$root/expected"
  if [ "$want" != fails ]; then printf 'failure_class=%s\n' "$want" > "$root/expected"; fi
  (
    export PATH="$root:$PATH" GITHUB_OUTPUT="$output" Q_ARG_LOG="$root/args"
    export Q_STUB_LINE="$line" Q_STUB_EXIT="$cli_exit" Q_EXIT_CODE=1 Q_HTTP_STATUS=0
    export Q_TIMED_OUT="$timed_out" Q_LOG_FILE="$log_file" Q_RULES="$rules"
    bash "$script"
  ) > /dev/null 2> "$root/stderr" || status=$?
  if { [ "$want" = fails ] && [ "$status" = 0 ]; } || { [ "$want" != fails ] && [ "$status" != 0 ]; }; then
    printf 'FAIL %s: exit %s\n' "$name" "$status" >&2
    cat "$root/stderr" >&2
    return 1
  fi
  if ! diff -u "$root/expected" "$output"; then
    printf 'FAIL %s: output differs\n' "$name" >&2
    return 1
  fi
  if [ "$want" != fails ]; then
    printf '%s\n' classify --exit-code 1 --http-status 0 "$@" > "$root/expected-args"
    if ! diff -u "$root/expected-args" "$root/args"; then
      printf 'FAIL %s: arguments differ\n' "$name" >&2
      return 1
    fi
  elif [ "$timed_out" != true ] && [ "$timed_out" != false ] && [ -s "$root/args" ]; then
    printf 'FAIL %s: the CLI ran with an invalid timed-out\n' "$name" >&2
    return 1
  fi
  printf 'PASS %s\n' "$name"
}

for class in resource-exhausted dependency-unavailable flaky real-defect unknown; do
  run_case "$class" "$class rule=example" 0 "$class" false "" ""
done
run_case 'success is empty' 'success' 0 "" false "" ""
run_case 'timed out' 'flaky rule=example' 0 flaky true "" "" --timed-out
run_case 'log file and rules' 'flaky rule=example' 0 flaky false 'my log.txt' 'my rules.yaml' \
  --log-file 'my log.txt' --rules 'my rules.yaml'
for value in True 1 yes ''; do
  run_case "invalid timed-out '$value'" 'flaky' 0 fails "$value" "" ""
done
run_case 'unexpected output' 'surprise' 0 fails false "" ""
run_case 'empty output' '' 0 fails false "" ""
run_case 'CLI failure' 'flaky' 2 fails false "" ""
