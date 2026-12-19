#!/usr/bin/env bash
# 只查 GitHub 上的成功凭据，不下载或执行另一次运行的文件。任何未命中由 Release 原地完整验证。
set -euo pipefail
api="repos/$GITHUB_REPOSITORY/actions"

# 头提交只改了不触发 Rollback compat 的文件（说明、skill、别的 CI）时，dev 上没有它的运行：沿父提交往回找最近一个有运行的，
# 条件是它到头提交之间改的每个文件都不会触发这个工作流，那次运行看到的输入就是这一版的全部输入（2026-12-19：只改说明的头
# 提交 6 次里 3 次因此整套重跑）。触发规则直接读 rollback-compat.yml 的 push 路径过滤，按 GitHub 的写法判：后面的条目覆盖
# 前面的，! 是排除，* 不跨目录，** 跨。规则里出现认不得的字符就当会触发，不复用
mapfile -t rules < <(sed -n '/^  push:/,/^  pull_request:/p' .github/workflows/rollback-compat.yml | sed -n 's/^      - "\(.*\)"$/\1/p')
(( ${#rules[@]} > 0 ))
glob_regex() {
  local g=$1 r="" i
  [[ $g =~ ^[A-Za-z0-9/._*-]+$ ]] || return 1
  for ((i = 0; i < ${#g}; i++)); do
    if [[ ${g:i:3} == '**/' ]]; then r+='(.*/)?'; ((i += 2))
    elif [[ ${g:i:2} == '**' ]]; then r+='.*'; ((i += 1))
    elif [[ ${g:i:1} == '*' ]]; then r+='[^/]*'
    elif [[ ${g:i:1} == . ]]; then r+='\.'
    else r+=${g:i:1}; fi
  done
  printf '^%s$' "$r"
}
triggers() { # <文件>：会触发就返回 0
  local f=$1 rule re hit=1
  for rule in "${rules[@]}"; do
    re=$(glob_regex "${rule#!}") || return 0
    if [[ $f =~ $re ]]; then
      if [[ $rule == '!'* ]]; then hit=1; else hit=0; fi
    fi
  done
  return "$hit"
}

c=$GITHUB_SHA
for _ in {1..20}; do
  runs=$(gh api "$api/workflows/rollback-compat.yml/runs?event=push&branch=dev&head_sha=$c&per_page=1")
  [[ $(jq '.workflow_runs | length' <<<"$runs") == 0 ]] || break
  c=$(git rev-parse --verify -q "$c^") || exit 1
  while read -r f; do
    [[ -z $f ]] || ! triggers "$f" || exit 1
  done < <(git diff --name-only --no-renames "$c" "$GITHUB_SHA")
done
run=$(jq -er --arg sha "$c" --arg repo "$GITHUB_REPOSITORY" '
    .workflow_runs[0] | select(.path == ".github/workflows/rollback-compat.yml" and
      .head_repository.full_name == $repo and .head_branch == "dev" and .event == "push" and
      .head_sha == $sha and .status == "completed" and .conclusion == "success") |
    "\(.id) \(.run_attempt)"' <<<"$runs")
read -r id attempt <<< "$run"
[[ $id =~ ^[0-9]+$ && $attempt =~ ^[0-9]+$ ]]
gh api "$api/runs/$id/artifacts" | jq -er --arg key "$attempt-${1:?}-" '
  [.artifacts[] | select(.expired == false) | .name |
    select(startswith("rollback-" + $key)) | ltrimstr("rollback-" + $key)] |
  select(length == 1) | .[0] | select(test("^[a-f0-9]{64}\\z"))'
echo "复用 dev 回滚验证：run $id（${c:0:9}），第 $attempt 次，$1" >&2
