#!/usr/bin/env bash
# 只查 GitHub 上的成功凭据，不下载或执行另一次运行的文件。任何未命中由 Release 原地完整验证。
set -euo pipefail
api="repos/$GITHUB_REPOSITORY/actions"
run=$(gh api "$api/workflows/rollback-compat.yml/runs?event=push&branch=dev&head_sha=$GITHUB_SHA&per_page=1" |
  jq -er --arg sha "$GITHUB_SHA" --arg repo "$GITHUB_REPOSITORY" '
    .workflow_runs[0] | select(.path == ".github/workflows/rollback-compat.yml" and
      .head_repository.full_name == $repo and .head_branch == "dev" and .event == "push" and
      .head_sha == $sha and .status == "completed" and .conclusion == "success") |
    "\(.id) \(.run_attempt)"')
read -r id attempt <<< "$run"
[[ $id =~ ^[0-9]+$ && $attempt =~ ^[0-9]+$ ]]
gh api "$api/runs/$id/artifacts" | jq -er --arg key "$attempt-${1:?}-" '
  [.artifacts[] | select(.expired == false) | .name |
    ("rollback-" + $key, "rollback-inflight-" + $key) as $prefix |
    select(startswith($prefix)) | ltrimstr($prefix)] |
  select(length == 1) | .[0] | select(test("^[a-f0-9]{64}\\z"))'
echo "复用 dev 回滚验证：run $id，第 $attempt 次，$1" >&2
