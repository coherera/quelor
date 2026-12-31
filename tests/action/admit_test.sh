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
  local resource="${10:-github_api}"
  local status=0 output="$root/output"
  printf 'existing=1\n' > "$output"
  printf 'existing=1\n' > "$root/expected"
  printf '%s\n' "$line" > "$root/expected-stdout"
  printf '%s\n' admit --resource "$resource" --need 5 > "$root/expected-args"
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
      unset) unset GITHUB_OUTPUT;;
    esac
    export PATH="$root:$PATH" Q_RESOURCE="$resource" Q_NEED=5 Q_OPTIONAL="$optional"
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
run_case 'known reset' 0 0 false file "admit github_api remaining=7 reset=$timestamp" "$admit" "$timestamp" false
run_case 'missing reset' 0 0 false file "admit github_api remaining=7" "$admit" "" false
run_case 'malformed reset' 0 0 false file "admit github_api remaining=7 reset=unknown" "$admit" "" false
run_case 'epoch reset is empty' 43 0 false file "degraded github_api reset=1970-01-01T00:00:00Z" "$degraded" "" false
run_case 'defer without failure flag' 42 0 false file "defer github_api reset=$timestamp" "$defer" "$timestamp" true
run_case 'defer with failure flag' 42 42 true file "defer github_api reset=$timestamp" "$defer" "$timestamp" true
run_case 'search budget defers' 42 0 false file "defer github_search remaining=0 reset=$timestamp" "$defer" "$timestamp" true github_search
run_case 'degraded with failure flag' 43 43 true file "degraded github_api reset=1970-01-01T00:00:00Z" "$degraded" "" false
run_case 'unexpected exit bypasses reset handling' 9 9 false file "error github_api reset=$timestamp" "" "" false
run_case 'empty GITHUB_OUTPUT' 0 0 false empty "admit github_api reset=$timestamp" "$admit" "" false
run_case 'unset GITHUB_OUTPUT' 0 0 false unset "admit github_api reset=$timestamp" "$admit" "" false
