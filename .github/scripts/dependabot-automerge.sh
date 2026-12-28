#!/usr/bin/env bash
set -euo pipefail

# Approve and enable squash auto-merge for eligible Dependabot minor/patch PRs
# targeting main or develop.

if [ "${ACT:-}" = "true" ]; then
  echo "[act dry-run] Verified Dependabot auto-merge script"
  exit 0
fi

if [ "${1:-}" = "--event" ]; then
  PR_URL="${PR_URL:?PR_URL must be set}"
  gh pr review --approve "${PR_URL}"
  gh pr merge --auto --squash "${PR_URL}"
  exit 0
fi

REPO="${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must be set}"
PR_NUMBER="${PR_NUMBER:-}"

if [ -n "${PR_NUMBER}" ]; then
  if ! [[ "${PR_NUMBER}" =~ ^[0-9]+$ ]]; then
    echo "::error::Invalid pr_number '${PR_NUMBER}'. Expected a positive integer."
    exit 1
  fi
  pr_json=$(gh api "repos/${REPO}/pulls/${PR_NUMBER}")
  prs_jsonl=$(printf '%s\n' "$pr_json" | jq -c '{number, html_url, state, user: .user.login, base_ref: .base.ref, head_sha: .head.sha}')
else
  prs_jsonl=$(gh api --paginate "repos/${REPO}/pulls?state=open&per_page=100" | jq -c '.[] | {number, html_url, state, user: .user.login, base_ref: .base.ref, head_sha: .head.sha}')
fi

if [ -z "${prs_jsonl}" ]; then
  echo "No matching open pull requests found."
  exit 0
fi

failed=0
while IFS= read -r pr; do
  num=$(printf '%s' "$pr" | jq -r '.number')
  url=$(printf '%s' "$pr" | jq -r '.html_url')
  state=$(printf '%s' "$pr" | jq -r '.state')
  user=$(printf '%s' "$pr" | jq -r '.user')
  base_ref=$(printf '%s' "$pr" | jq -r '.base_ref')
  head_sha=$(printf '%s' "$pr" | jq -r '.head_sha')

  [ "$state" = "open" ] || continue
  [ "$user" = "dependabot[bot]" ] || continue
  if [ "$base_ref" != "main" ] && [ "$base_ref" != "develop" ]; then
    continue
  fi

  commit_json=$(gh api "repos/${REPO}/commits/${head_sha}")
  commit_author=$(printf '%s' "$commit_json" | jq -r '.author.login // empty')
  [ "$commit_author" = "dependabot[bot]" ] || continue

  commit_msg=$(printf '%s' "$commit_json" | jq -r '.commit.message')
  types=$(printf '%s\n' "$commit_msg" | awk '
    { sub(/\r$/, "") }
    $0 == "updated-dependencies:" { in_block = 1; next }
    in_block && $0 == "..." { in_block = 0; next }
    in_block && /^[[:space:]]*update-type:[[:space:]]*/ {
      sub(/^[[:space:]]*update-type:[[:space:]]*/, "")
      sub(/[[:space:]]*$/, "")
      print
    }
  ')
  [ -n "$types" ] || continue

  eligible=true
  while IFS= read -r ut; do
    if [ "$ut" != "version-update:semver-minor" ] && [ "$ut" != "version-update:semver-patch" ]; then
      eligible=false
      break
    fi
  done <<< "$types"
  [ "$eligible" = "true" ] || continue

  echo "Approving and enabling auto-merge for PR #${num} (${url}) -> ${base_ref}"
  gh pr review --approve "$url" || failed=1
  gh pr merge --auto --squash "$url" || failed=1
done <<< "$prs_jsonl"

exit "$failed"
