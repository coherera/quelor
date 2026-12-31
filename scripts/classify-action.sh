#!/usr/bin/env bash
set -e

args=(classify --exit-code "$Q_EXIT_CODE" --http-status "$Q_HTTP_STATUS")
case "$Q_TIMED_OUT" in
  true) args+=(--timed-out) ;;
  false) ;;
  *) echo "quelor: timed-out must be true or false" >&2; exit 1 ;;
esac
if [ -n "$Q_LOG_FILE" ]; then args+=(--log-file "$Q_LOG_FILE"); fi
if [ -n "$Q_RULES" ]; then args+=(--rules "$Q_RULES"); fi
# Use the established text output so pinned older releases also work.
output="$(quelor "${args[@]}" </dev/null)"
class="${output%% *}"
case "$class" in
  success) class='' ;;
  resource-exhausted|dependency-unavailable|flaky|real-defect|unknown) ;;
  *) echo "quelor: unexpected classifier output" >&2; exit 1 ;;
esac
printf 'failure_class=%s\n' "$class"
if [ -n "${GITHUB_OUTPUT:-}" ]; then printf 'failure_class=%s\n' "$class" >> "$GITHUB_OUTPUT"; fi
