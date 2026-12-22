#!/usr/bin/env bash
set -euo pipefail

check_dco="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/scripts/check-dco.sh"
repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
cd "$repo"
git init -q -b main
git config user.name 'Example Contributor'
git config user.email 'contributor@example.com'

git commit -q --allow-empty -m 'Existing unsigned commit'
base=$(git rev-parse HEAD)
git checkout -qb contribution
git commit -qs --allow-empty -m 'Signed commit'
signed=$(git rev-parse HEAD)
bash "$check_dco" "$base" "$signed"

git commit -q --allow-empty -m 'Unsigned commit'
unsigned=$(git rev-parse HEAD)
git commit -q --allow-empty -m 'Wrong signer' -m 'Signed-off-by: Another Person <other@example.com>'
wrong_signer=$(git rev-parse HEAD)
if output=$(bash "$check_dco" "$base" "$wrong_signer" 2>&1); then
  echo 'Unsigned and mismatched commits passed the DCO check' >&2
  exit 1
fi
grep -F "$unsigned" <<< "$output"
grep -F "$wrong_signer" <<< "$output"
grep -F 'git commit --amend -s' <<< "$output"

git checkout -q main
git merge -q --no-ff --no-edit "$signed"
bash "$check_dco" "$base" HEAD

git checkout -q --detach "$base"
git commit -q --allow-empty -m 'Dependency update' \
  --author='dependabot[bot] <49699333+dependabot[bot]@users.noreply.github.com>'
PR_AUTHOR='dependabot[bot]' bash "$check_dco" "$base" HEAD
if PR_AUTHOR='external-contributor' bash "$check_dco" "$base" HEAD; then
  echo 'A contributor PR bypassed the DCO check with a bot author' >&2
  exit 1
fi

git checkout -q --detach "$base"
git commit -q --allow-empty -m 'Unsigned human commit'
if PR_AUTHOR='dependabot[bot]' bash "$check_dco" "$base" HEAD; then
  echo 'A Dependabot PR bypassed the DCO check with a non-bot author' >&2
  exit 1
fi

unknown=0000000000000000000000000000000000000000
for range in "$unknown $signed" "$base $unknown"; do
  read -r test_base test_head <<< "$range"
  if bash "$check_dco" "$test_base" "$test_head"; then
    echo 'An unknown revision passed the DCO check' >&2
    exit 1
  fi
done
