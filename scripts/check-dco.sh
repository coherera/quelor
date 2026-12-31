#!/usr/bin/env bash
set -euo pipefail

# Merge commits combine existing history and carry no separate contribution.
commits=$(git log --no-merges --format=%H "$1..$2")
failed=0
for commit in $commits; do
  author=$(git show -s --format=%ae "$commit")
  # Require both the GitHub PR actor and commit author for Dependabot.
  if [[ ${PR_AUTHOR:-} == 'dependabot[bot]' &&
        $author == '49699333+dependabot[bot]@users.noreply.github.com' ]]; then
    continue
  fi

  signoffs=$(git show -s --format='%(trailers:key=Signed-off-by,valueonly,unfold)' "$commit")
  matched=false
  while IFS= read -r signoff; do
    if [[ $signoff == *"<$author>" ]]; then
      matched=true
      break
    fi
  done <<< "$signoffs"

  if [[ $matched == false ]]; then
    printf 'Commit %s needs a Signed-off-by trailer matching its author email (%s).\n' "$commit" "$author" >&2
    failed=1
  fi
done

if (( failed )); then
  printf 'Use git commit --amend -s for the latest commit or git rebase --signoff for multiple commits.\n' >&2
fi
exit "$failed"
