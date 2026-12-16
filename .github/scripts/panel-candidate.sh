#!/usr/bin/env bash
# plan 和正式构建各自从 GitHub 核对候选。只认首次成功的 dev push，避免重跑混入旧产物。
set -euo pipefail
sha=${1:?}
[[ $sha =~ ^[0-9a-f]{40}$ ]]
run=$(gh api "repos/$GITHUB_REPOSITORY/actions/workflows/panel-candidate.yml/runs?event=push&branch=dev&head_sha=$sha&per_page=1" |
  jq -er --arg sha "$sha" --arg repo "$GITHUB_REPOSITORY" '
    .workflow_runs[0] | select(.path == ".github/workflows/panel-candidate.yml" and
      .head_repository.full_name == $repo and .head_branch == "dev" and .event == "push" and
      .head_sha == $sha and .run_attempt == 1 and .status == "completed" and .conclusion == "success") |
    "\(.id) \(.created_at)"')
read -r id stamp <<< "$run"
[[ $id =~ ^[0-9]+$ && $stamp =~ ^[0-9T:-]+Z$ ]]
version=$(date -u -d "$stamp" +'v%Y.%-m.%s')
if [[ ${2:?} == plan ]]; then
  echo "$version"
else
  [[ $2 == "$version" ]]
  echo "$id"
fi
