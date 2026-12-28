#!/usr/bin/env bash
set -e

args=(admit --resource "$Q_RESOURCE" --need "$Q_NEED")
has_jq=false
cli_output="${GITHUB_OUTPUT:-}"
if command -v jq >/dev/null 2>&1; then
  has_jq=true
  args+=(--json)
  if [ -n "$cli_output" ]; then
    # Stage CLI outputs so an unreadable non-admit result cannot publish them.
    cli_output="$(mktemp)"
    trap 'rm -f "$cli_output"' EXIT
  fi
fi
[ "$Q_OPTIONAL" = "true" ] && args+=(--optional)
set +e
result="$(GITHUB_OUTPUT="$cli_output" quelor "${args[@]}")"
code=$?
set -e

print_cli_stdout() {
  if [ -n "$result" ]; then printf '%s\n' "$result"; fi
}

publish_cli_output() {
  if [ "$has_jq" = true ] && [ -n "${GITHUB_OUTPUT:-}" ]; then
    cat "$cli_output" >> "$GITHUB_OUTPUT"
  fi
}

case "$code" in
  0|42|43) ;;
  *)
    print_cli_stdout
    publish_cli_output || printf '%s\n' 'quelor: could not publish CLI outputs' >&2
    exit "$code";;
esac

if [ "$has_jq" = false ]; then
  # Keep the original text-mode gate behavior on runners without jq.
  print_cli_stdout
  reset=""
  if [[ "$result" =~ [[:space:]]reset=([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)$ ]]; then
    if [ "${BASH_REMATCH[1]}" != "1970-01-01T00:00:00Z" ]; then
      reset="${BASH_REMATCH[1]}"
    fi
  fi
  if [ -n "${GITHUB_OUTPUT:-}" ]; then printf 'reset=%s\n' "$reset" >> "$GITHUB_OUTPUT"; fi
  if [ "$code" -ne 0 ]; then
    printf '%s\n' 'quelor: jq not found; skipping the admission summary and notice' >&2
    if [ "$Q_FAIL" = "true" ]; then exit "$code"; fi
  fi
  exit 0
fi

case "$code" in
  0) verdict=admit;;
  42) verdict=defer;;
  43) verdict=degraded;;
esac

# Read the pinned CLI's JSON once. Error reasons can contain request details,
# so only show the CLI's fixed messages and numeric budget explanations.
if ! fields="$(jq -ers '
  if length == 1 and (.[0] | type == "object") then .[0] else empty end |
  def integer: if type == "number" and (tostring | test("\\A[0-9]+\\z")) then tostring else "unknown" end;
  def timestamp: type == "string" and test("\\A[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z\\z");
  (.reason // "") as $reason |
  [
    (.resource | if type == "string" and test("\\Agithub_(api|search|graphql|code_search)\\z") then . else "unknown" end),
    (.need | integer),
    (.remaining | integer),
    (.reset | if timestamp and . != "1970-01-01T00:00:00Z" and . != "0001-01-01T00:00:00Z" then . else "unknown" end),
    (if $reason == "missing token: reading is unknown and is not treated as available" then "Missing token"
     elif $reason | test("\\Aremaining [0-9]+ < need [0-9]+; (demand is required|reset [0-9TZ:-]+ \\([0-9]+ seconds until reset\\))\\z") then $reason
     else "Rate-limit reading unavailable" end)
  ] | @tsv
' <<< "$result" 2>/dev/null)"; then
  if [ "$code" -eq 0 ]; then
    print_cli_stdout
    printf '%s\n' 'quelor: could not parse admit JSON; keeping the CLI result' >&2
    if [ -n "${GITHUB_OUTPUT:-}" ]; then
      publish_cli_output
      printf 'reset=\n' >> "$GITHUB_OUTPUT"
    fi
    exit 0
  fi
  printf '%s\n' 'quelor: could not parse admission JSON (jq is required)' >&2
  exit 1
fi
IFS=$'\t' read -r resource need remaining reset reason <<< "$fields"
[ "$reset" != unknown ] || reset=""
printf '%s %s need=%s remaining=%s reset=%s\n' "$verdict" "$resource" "$need" "$remaining" "$reset"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  publish_cli_output
  printf 'reset=%s\n' "$reset" >> "$GITHUB_OUTPUT"
fi

if [ "$code" -ne 0 ]; then
  if [ -z "$reset" ]; then
    reason=${reason%%; reset *}
  fi
  case "$reason" in
    'Rate-limit reading unavailable'|'Missing token') remaining=unknown;;
  esac
  message="Quelor $verdict: $reason. Remaining: $remaining. Reset: ${reset:-unknown}."
  message=${message//%/%25}
  message=${message//$'\r'/%0D}
  message=${message//$'\n'/%0A}
  printf '::notice::%s\n' "$message"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    # The allowlisted explanations contain only one Markdown-sensitive
    # character, the less-than sign in the budget comparison.
    summary_reason=${reason//</'&lt;'}
    printf '\n### Quelor: %s\n\n- Reason: %s\n- Remaining: %s\n- Reset: %s\n' \
      "$verdict" "$summary_reason" "$remaining" "${reset:-unknown}" >> "$GITHUB_STEP_SUMMARY"
  fi
  if [ "$Q_FAIL" = "true" ]; then exit "$code"; fi
fi
