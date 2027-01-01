#!/usr/bin/env bash
# Says whether a change is documentation only. CI then skips the jobs that cannot find anything in it.
# usage: git diff --raw -z --no-renames BASE HEAD | bash scripts/ci-docs-only.sh      prints true or false
# What is not on the list below is code. So are the READMEs outside docs/: a test reads one of them.
set -euo pipefail

answer() { echo "$1"; exit 0; }

count=0
meta=
while IFS= read -r -d '' meta; do
  IFS= read -r -d '' path || answer false
  read -r old new _ <<<"${meta#:}"
  # A plain file, or no file. A link or a program under one of these names is code.
  for mode in "$old" "$new"; do
    case $mode in 100644 | 000000) ;; *) answer false ;; esac
  done
  case $path in
    README.md | CONTRIBUTING.md | CODE_OF_CONDUCT.md | GOVERNANCE.md | MAINTAINERS.md | SECURITY.md | TRADEMARKS.md) ;;
    docs/*.md | .github/PULL_REQUEST_TEMPLATE.md | .github/ISSUE_TEMPLATE/*.md) ;;
    *) answer false ;;
  esac
  count=$((count + 1))
  meta=
done
# Nothing read, or something left over, is code.
if [ "$count" -gt 0 ] && [ -z "$meta" ]; then answer true; fi
answer false
