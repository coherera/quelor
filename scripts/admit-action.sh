#!/usr/bin/env bash
set -e

args=(admit --resource "$Q_RESOURCE" --need "$Q_NEED")
[ "$Q_OPTIONAL" = "true" ] && args+=(--optional)
set +e
line="$(quelor "${args[@]}")"
code=$?
set -e
if [ -n "$line" ]; then printf '%s\n' "$line"; fi
case "$code" in 0|42|43) ;; *) exit "$code";; esac
# Pinned CLI releases print the reset time but do not write it to GITHUB_OUTPUT.
reset=""
if [[ "$line" =~ [[:space:]]reset=([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)$ ]]; then
  if [ "${BASH_REMATCH[1]}" != "1970-01-01T00:00:00Z" ]; then
    reset="${BASH_REMATCH[1]}"
  fi
fi
if [ -n "${GITHUB_OUTPUT:-}" ]; then printf 'reset=%s\n' "$reset" >> "$GITHUB_OUTPUT"; fi
if [ "$code" -ne 0 ] && [ "$Q_FAIL" = "true" ]; then exit "$code"; fi
