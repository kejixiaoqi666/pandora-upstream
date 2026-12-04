#!/usr/bin/env bash
# 发版绿灯闸（release.yml 的 preflight 在推标签发版时调用，12-04 定）：测试都在 dev 上跑完，main 只是快进到
# dev 上已全绿的那个提交、只跑 gitleaks。签名与构建之前，这里核两件事，任一不过就失败，不签名、不出包：
#   1 标签提交本身的 CI 全绿：这个提交上 push 事件触发的 workflow（dev 的推送，以及推 main 的 gitleaks），
#     每个 workflow 在每个分支上取最新一次，都已跑完且结论是 success / skipped / neutral；至少有一次是 dev 上的推送
#     （证明它走过 dev 的整套 CI）。还有没跑完的就等（最多 GATE_WAIT_SECONDS 秒，缺省 1200），所以推完 main 可以马上打标签。
#     release.yml 自己的 run（这次与以前失败重打的）不算。
#   2 节点端的 ARM64 race 覆盖到发布的代码：上个 v* 标签以来 pdnd/、nodeapi/、proto/（不含 .md）有改动时，要有一次
#     成功的 pandora-native.yml（push 或手动触发，跑的就是它的 head 提交），它的 head 是标签提交的祖先或就是它、
#     这三个目录与标签提交逐字相同，并且其中「Native ARM64」开头的 job 都真跑了且成功。
#     ARM64 只在 dev 推送、指向 main 的 PR 与手动触发时跑，日常就是 dev 的推送。
# 用法：bash .github/scripts/release-gate.sh <标签提交> [当前标签名]
# 要 GH_TOKEN（actions: read）、GITHUB_REPOSITORY、完整历史与标签（checkout 的 fetch-depth: 0）；GITHUB_RUN_ID 用来排除自己。
set -euo pipefail

sha="${1:?用法：release-gate.sh <标签提交> [当前标签名]}"
tag="${2:-}"
repo="${GITHUB_REPOSITORY:?缺 GITHUB_REPOSITORY}"
self="${GITHUB_RUN_ID:-0}"
wait_secs="${GATE_WAIT_SECONDS:-1200}"
sha="$(git rev-parse --verify "${sha}^{commit}")"

# GitHub API 偶发 502：重试两次。--paginate 失败重试会重复输出前几页，下面按 id 分组或逐个核对，重复无害
gh_api() {
  local i
  for i in 1 2 3; do
    gh api "$@" && return 0
    sleep 5
  done
  return 1
}

# ---- 1 标签提交本身的 CI ----
deadline=$((SECONDS + wait_secs))
while :; do
  # 每个（workflow, 分支）只看最新创建的一次；重跑（Re-run）会更新同一个 run 的状态
  latest="$(gh_api --paginate "repos/${repo}/actions/runs?head_sha=${sha}&event=push&per_page=100" --jq '.workflow_runs[]' \
    | jq -s --argjson self "${self}" '
        [ .[] | select(.id != $self and (.path | startswith(".github/workflows/release.yml") | not)) ]
        | group_by([.workflow_id, .head_branch]) | map(max_by(.created_at))')"
  printf '%s' "${latest}" | jq -r '.[] | "  \(.head_branch)\t\(.name)\t\(.status)/\(.conclusion // "-")\t\(.html_url)"'
  pending="$(printf '%s' "${latest}" | jq '[.[] | select(.status != "completed")] | length')"
  if [ "${pending}" -eq 0 ]; then break; fi
  if [ "${SECONDS}" -ge "${deadline}" ]; then
    echo "::error::标签提交 ${sha} 上还有 ${pending} 个 workflow 没跑完（已等 ${wait_secs} 秒）；等它们跑完后在这个 run 上 Re-run failed jobs"
    exit 1
  fi
  echo "还有 ${pending} 个没跑完，30 秒后再看"
  sleep 30
done
bad="$(printf '%s' "${latest}" | jq -r '.[] | select(.conclusion as $c | ["success","skipped","neutral"] | index($c) | not) | "\(.head_branch) \(.name): \(.conclusion) \(.html_url)"')"
if [ -n "${bad}" ]; then
  printf '::error::标签提交 %s 上有没过的 workflow：\n%s\n' "${sha}" "${bad}"
  exit 1
fi
if ! printf '%s' "${latest}" | jq -e 'any(.[]; .head_branch == "dev")' >/dev/null; then
  echo "::error::标签提交 ${sha} 没有 dev 上推送触发的 CI：main 只能快进到 dev 推送时跑过整套 CI 的那个提交（发版 skill 第 2 节）"
  exit 1
fi
echo "标签提交 ${sha} 的 CI 全绿"

# ---- 2 ARM64 race 覆盖 ----
paths=(pdnd nodeapi proto ':(exclude)*.md')
describe=(git describe --tags --abbrev=0 --match 'v[0-9]*')
if [ -n "${tag}" ]; then describe+=(--exclude "${tag}"); fi
prev="$("${describe[@]}" "${sha}" 2>/dev/null || true)"
if [ -n "${prev}" ] && git diff --quiet "${prev}" "${sha}" -- "${paths[@]}"; then
  echo "上个标签 ${prev} 以来 pdnd/、nodeapi/、proto/ 没有改动，不要求新的 ARM64 结果"
  exit 0
fi
while read -r id head; do
  git merge-base --is-ancestor "${head}" "${sha}" 2>/dev/null || continue
  git diff --quiet "${head}" "${sha}" -- "${paths[@]}" || continue
  if gh_api "repos/${repo}/actions/runs/${id}/jobs?filter=latest&per_page=100" \
      --jq '[.jobs[] | select(.name | startswith("Native ARM64"))] | length > 0 and all(.[]; .conclusion == "success")' \
      | grep -qx true; then
    echo "ARM64 覆盖：pandora-native run ${id}（提交 ${head}）与标签提交的节点端代码逐字相同，ARM64 job 全部成功"
    exit 0
  fi
done < <(gh_api "repos/${repo}/actions/workflows/pandora-native.yml/runs?status=success&per_page=100" \
  --jq '.workflow_runs[] | select(.event == "push" or .event == "workflow_dispatch") | "\(.id) \(.head_sha)"')
echo "::error::上个标签 ${prev:-（无）} 以来节点端有改动，但找不到覆盖标签提交 ${sha} 节点端代码的成功 ARM64 race（pandora-native.yml）：等 dev 上那次推送的 ARM64 跑完，或 gh workflow run pandora-native.yml --ref dev 补跑一次"
exit 1
