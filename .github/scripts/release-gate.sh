#!/usr/bin/env bash
# 发版绿灯闸（release.yml 的 preflight 在推标签发版时调用，12-04 定）：测试都在 dev 上跑完，main 只是快进到
# dev 上已全绿的那个提交、只跑 gitleaks。签名与构建之前，这里核两件事，任一不过就失败，不签名、不出包：
#   1 从上一个已发布的 Release（不是任意 v* 标签：发版失败的标签可能还留着）到标签提交，这段 dev 上的 CI 全绿。
#     测试 workflow 都按路径过滤，后来只改文档的推送不会重跑面板测试，所以不能只看标签提交自己的 run：
#     区间里 dev 推送触发的 run（加上标签提交上推 main 的 run），每个（workflow, 分支）取最靠近标签提交的那个提交上
#     最新的一次，都要已跑完且结论是 success / skipped / neutral。标签提交自己必须有 dev 推送的 run
#     （它是某次 dev 推送的头，dev 的 CI 测的就是它）。没跑完的就等（最多 GATE_WAIT_SECONDS 秒，缺省 1200）。
#     release.yml 自己的 run 不算。
#   2 节点端的 ARM64 race 覆盖到发布的代码：总要有一次成功的 pandora-native.yml（push 或手动触发，跑的就是它的
#     head 提交），head 是标签提交的祖先或就是它、pdnd/、nodeapi/、proto/（不含 .md）与标签提交逐字相同，
#     并且其中「Native ARM64」开头的 job 都真跑了且成功。不按「上个标签以来没改节点端」放行：
#     每次动节点端的 dev 推送都跑 ARM64，祖先上总找得到。
# 用法：bash .github/scripts/release-gate.sh <标签提交>
# 要 GH_TOKEN（actions: read、contents: read）、GITHUB_REPOSITORY、完整历史（checkout 的 fetch-depth: 0）；
# GITHUB_RUN_ID 用来排除自己。
set -euo pipefail

sha="${1:?用法：release-gate.sh <标签提交>}"
repo="${GITHUB_REPOSITORY:?缺 GITHUB_REPOSITORY}"
self="${GITHUB_RUN_ID:-0}"
wait_secs="${GATE_WAIT_SECONDS:-1200}"
sha="$(git rev-parse --verify "${sha}^{commit}")"

# GitHub API 偶发 502：重试两次。--paginate 失败重试会重复输出前几页，下面按 id 去重或逐个核对，重复无害
gh_api() {
  local i
  for i in 1 2 3; do
    gh api "$@" && return 0
    sleep 5
  done
  return 1
}

# ---- 1 区间里 dev 的 CI ----
base=""
while read -r t; do
  c="$(git rev-parse -q --verify "refs/tags/${t}^{commit}" 2>/dev/null)" || continue
  [ "${c}" != "${sha}" ] || continue
  git merge-base --is-ancestor "${c}" "${sha}" || continue
  # 取离标签提交最近的那个
  if [ -z "${base}" ] || git merge-base --is-ancestor "${base}" "${c}"; then base="${c}"; base_tag="${t}"; fi
done < <(gh_api --paginate "repos/${repo}/releases?per_page=100" --jq '.[] | select(.draft | not) | .tag_name')
if [ -n "${base}" ]; then
  echo "区间：上一个已发布的 Release ${base_tag}（${base}）.. ${sha}"
  range="$(git rev-list "${base}..${sha}")"
  since="$(date -u -d "$(git show -s --format=%cI "${base}") - 1 day" +%Y-%m-%d)"
else
  echo "没有是祖先的已发布 Release：区间取标签提交往前 300 个提交"
  range="$(git rev-list --max-count=300 "${sha}")"
  since="$(date -u -d "$(git show -s --format=%cI "$(printf '%s\n' "${range}" | tail -1)") - 1 day" +%Y-%m-%d)"
fi
# 提交 → 序号（0 是标签提交，越大越旧）
order="$(printf '%s\n' "${range}" | jq -R -s 'split("\n") | map(select(length > 0)) | to_entries | map({(.value): .key}) | add // {}')"

deadline=$((SECONDS + wait_secs))
while :; do
  latest="$( {
      gh_api --paginate "repos/${repo}/actions/runs?branch=dev&event=push&created=>=${since}&per_page=100" --jq '.workflow_runs[]'
      gh_api --paginate "repos/${repo}/actions/runs?head_sha=${sha}&event=push&per_page=100" --jq '.workflow_runs[]'
    } | jq -s --argjson self "${self}" --argjson order "${order}" --arg sha "${sha}" '
        [ .[] | select(.id != $self and (.path | startswith(".github/workflows/release.yml") | not))
              | select(.head_branch == "dev" or .head_sha == $sha)
              | select($order[.head_sha] != null) | . + {idx: $order[.head_sha]} ]
        | unique_by(.id)
        | group_by([.workflow_id, .head_branch])
        | map(sort_by([-.idx, .created_at]) | last)')"
  printf '%s' "${latest}" | jq -r '.[] | "  \(.head_branch)\t\(.name)\t\(.head_sha[0:9])\t\(.status)/\(.conclusion // "-")\t\(.html_url)"'
  pending="$(printf '%s' "${latest}" | jq '[.[] | select(.status != "completed")] | length')"
  if [ "${pending}" -eq 0 ]; then break; fi
  if [ "${SECONDS}" -ge "${deadline}" ]; then
    echo "::error::还有 ${pending} 个 workflow 没跑完（已等 ${wait_secs} 秒）；等它们跑完后在这个 run 上 Re-run failed jobs"
    exit 1
  fi
  echo "还有 ${pending} 个没跑完，30 秒后再看"
  sleep 30
done
bad="$(printf '%s' "${latest}" | jq -r '.[] | select(.conclusion as $c | ["success","skipped","neutral"] | index($c) | not) | "\(.head_branch) \(.name) @ \(.head_sha[0:9]): \(.conclusion) \(.html_url)"')"
if [ -n "${bad}" ]; then
  printf '::error::区间里各 workflow 最近一次的结论有没过的（后面的推送没有重跑它们）：\n%s\n' "${bad}"
  exit 1
fi
if ! printf '%s' "${latest}" | jq -e 'any(.[]; .head_branch == "dev" and .idx == 0)' >/dev/null; then
  echo "::error::标签提交 ${sha} 没有 dev 推送触发的 CI：main 只能快进到某次 dev 推送的头提交（发版 skill 第 2 节）"
  exit 1
fi
echo "区间里 dev 的 CI 全绿"

# ---- 2 ARM64 race 覆盖 ----
paths=(pdnd nodeapi proto ':(exclude)*.md')
while read -r id head; do
  git merge-base --is-ancestor "${head}" "${sha}" 2>/dev/null || continue
  git diff --quiet "${head}" "${sha}" -- "${paths[@]}" || continue
  if gh_api "repos/${repo}/actions/runs/${id}/jobs?filter=latest&per_page=100" \
      --jq '[.jobs[] | select(.name | startswith("Native ARM64"))] | length > 0 and all(.[]; .conclusion == "success")' \
      | grep -qx true; then
    echo "ARM64 覆盖：pandora-native run ${id}（提交 ${head}）与标签提交的节点端代码逐字相同，ARM64 job 全部成功"
    exit 0
  fi
done < <(gh_api --paginate "repos/${repo}/actions/workflows/pandora-native.yml/runs?status=success&per_page=100" \
  --jq '.workflow_runs[] | select(.event == "push" or .event == "workflow_dispatch") | "\(.id) \(.head_sha)"')
echo "::error::找不到覆盖标签提交 ${sha} 节点端代码的成功 ARM64 race（pandora-native.yml）：等 dev 上那次推送的 ARM64 跑完，或 gh workflow run pandora-native.yml --ref dev 补跑一次"
exit 1
