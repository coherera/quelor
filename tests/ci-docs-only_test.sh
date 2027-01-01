#!/usr/bin/env bash
set -euo pipefail
script=$(dirname "$0")/../scripts/ci-docs-only.sh

# One entry of `git diff --raw -z`: path, old mode, new mode.
change() { printf ':%s %s 1111111 2222222 M\0%s\0' "${2:-100644}" "${3:-100644}" "$1"; }
# It runs at the end of a pipe, so it stops the script with its exit code: a variable would be lost there.
expect() {
  local want=$1 name=$2 got
  got=$(bash "$script")
  if [ "$got" != "$want" ]; then echo "FAIL: $name: want $want, got $got" >&2; return 1; fi
}

for path in README.md CONTRIBUTING.md SECURITY.md docs/mcp.md .github/PULL_REQUEST_TEMPLATE.md .github/ISSUE_TEMPLATE/bug_report.md; do
  change "$path" | expect true "$path"
done
for path in pkg/engine/engine.go go.mod go.sum action.yml .github/workflows/ci.yml scripts/ci-docs-only.sh \
  integrations/gitlab/README.md clients/python/README.md examples/x.md docs/policy.yaml LICENSE new-file 'docs/a b.go'; do
  change "$path" | expect false "$path"
  { change README.md; change "$path"; } | expect false "README.md and $path"
done
change README.md 100644 120000 | expect false 'a link'
change README.md 100755 100644 | expect false 'a program'
change docs/new.md 000000 100644 | expect true 'a new document'
printf '' | expect false 'no change'
printf ':100644 100644 1 2 M\0' | expect false 'no path'
{ change README.md; printf 'rest'; } | expect false 'something left over'

echo "ci-docs-only: ok"
