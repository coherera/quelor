#!/usr/bin/env bash
# The check to run before a push: build and vet everything, then test the Go packages you changed. It is a first
# look, not the suite: CI runs every test.
# usage: bash scripts/quick.sh [git ref to compare with, origin/main by default]
set -euo pipefail
cd "$(dirname "$0")/.."

base=$(git merge-base "${1:-origin/main}" HEAD)
packages=()
while IFS= read -r dir; do
  # A folder of test data belongs to the package above it.
  while [ "$dir" != . ] && ! ls "$dir"/*.go >/dev/null 2>&1; do dir=$(dirname "$dir"); done
  if ls "$dir"/*.go >/dev/null 2>&1; then packages+=("./${dir#.}"); fi
done < <({ git diff --name-only "$base"; git ls-files --others --exclude-standard; } |
  grep -E '\.go$|^(pkg|cmd)/' | sed 's|/testdata/.*|/testdata|' | while IFS= read -r f; do dirname "$f"; done | sort -u)

go build ./...
go vet ./...
if ! git diff --quiet "$base" -- go.mod go.sum; then packages=(./...); fi
if [ "${#packages[@]}" -eq 0 ]; then
  echo "quick: no Go package changed"
else
  go test "${packages[@]}"
fi
