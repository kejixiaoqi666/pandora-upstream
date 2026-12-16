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
#   3 必跑清单（12-12 定：查不到不等于正常，没启动不等于通过）：区间里每个提交改了哪些文件，按标签提交上各 workflow 的
#     触发条件（.github/scripts/required-workflows.sh）算出 dev 推送时必须跑的 workflow；每个都要有 run，而且 run 的提交
#     不早于区间里最后一个碰到它的提交。缺了的：设了 GATE_DISPATCH_REF（release.yml 填标签名）就在那个 ref 上补跑一次
#     （workflow_dispatch，跑的就是标签提交；只认 dispatch 接口返回的那个 run id，拿不到 id 不放行），等它跑完照常判，
#     补跑红了或到时间还没出来就不放行。release.sh plan 设
#     GATE_MISSING_OK=1：只缺 run（没有红的、没有没跑完的）时打印「发版时补跑：…」放行，补跑与最终判定交给打标签后的
#     release.yml；两个都没设时缺了就不放行。ARM64 覆盖（第 2 条）同样处理。
#   每一次查 GitHub 都单独核退出码（12-12：两次查询放在一个管道里，前一次失败、后一次成功时整体照样退 0，漏掉区间里的红灯）。
#   查询失败当成「还没查到」：在等待时间内每 30 秒重查，到时间还查不到就失败，不出包。
# 用法：bash .github/scripts/release-gate.sh <标签提交>
# 要 GH_TOKEN（actions: read、contents: read；补跑要 actions: write）、GITHUB_REPOSITORY、完整历史（checkout 的 fetch-depth: 0）；
# GITHUB_RUN_ID 用来排除自己。
set -euo pipefail

sha="${1:?用法：release-gate.sh <标签提交>}"
repo="${GITHUB_REPOSITORY:?缺 GITHUB_REPOSITORY}"
self="${GITHUB_RUN_ID:-0}"
wait_secs="${GATE_WAIT_SECONDS:-1200}"
dispatch_ref="${GATE_DISPATCH_REF:-}"
missing_ok="${GATE_MISSING_OK:-}"
sha="$(git rev-parse --verify "${sha}^{commit}")"
here="$(cd "$(dirname "$0")" && pwd -P)"
poll="${GATE_POLL_SECONDS:-30}"
deadline=$((SECONDS + wait_secs))

# GitHub API 偶发 502：重试两次。--paginate 失败重试会重复输出前几页，下面按 id 去重或逐个核对，重复无害。
# 调用方一律把输出收进变量、单独看退出码，不放进管道或 < <(…)（那样失败会被吞掉）
gh_api() {
  local i
  for i in 1 2 3; do
    gh api "$@" && return 0
    sleep 5
  done
  return 1
}
# main 上的检查常在第一轮查询后就结束。仅第一次等在跑的检查时提前看，长任务和 API 故障保持原频率。
first_poll=1
wait_more() { # <原因>
  local delay=$poll
  if [ "${SECONDS}" -ge "${deadline}" ]; then
    echo "::error::$1（已等 ${wait_secs} 秒）；等它跑完或 GitHub 恢复后在这个 run 上 Re-run failed jobs"
    return 1
  fi
  if [[ $first_poll == 1 && ${2:-} == pending && -z ${GATE_POLL_SECONDS:-} ]]; then delay=8; fi
  first_poll=0
  echo "$1，${delay} 秒后再看"
  sleep "${delay}"
}

# ---- 1 区间里 dev 的 CI ----
until releases="$(gh_api --paginate "repos/${repo}/releases?per_page=100" --jq '.[] | select(.draft | not) | .tag_name')"; do
  wait_more "查不到已发布的 Release" || exit 1
done
base=""
while read -r t; do
  [ -n "${t}" ] || continue
  c="$(git rev-parse -q --verify "refs/tags/${t}^{commit}" 2>/dev/null)" || continue
  [ "${c}" != "${sha}" ] || continue
  git merge-base --is-ancestor "${c}" "${sha}" || continue
  # 取离标签提交最近的那个
  if [ -z "${base}" ] || git merge-base --is-ancestor "${base}" "${c}"; then base="${c}"; base_tag="${t}"; fi
done <<<"${releases}"
if [ -n "${base}" ]; then
  echo "区间：上一个已发布的 Release ${base_tag}（${base}）.. ${sha}"
  range="$(git rev-list "${base}..${sha}")"
  since="$(date -u -d "$(git show -s --format=%cI "${base}") - 1 day" +%Y-%m-%d)"
  log_range=("${base}..${sha}")
else
  echo "没有是祖先的已发布 Release：区间取标签提交往前 300 个提交"
  range="$(git rev-list --max-count=300 "${sha}")"
  since="$(date -u -d "$(git show -s --format=%cI "$(printf '%s\n' "${range}" | tail -1)") - 1 day" +%Y-%m-%d)"
  log_range=(--max-count=300 "${sha}")
fi
# 提交 → 序号（0 是标签提交，越大越旧）
order="$(printf '%s\n' "${range}" | jq -R -s 'split("\n") | map(select(length > 0)) | to_entries | map({(.value): .key}) | add // {}')"
# 必跑清单：{workflow 文件名: 区间里最后一个碰到它的提交的序号}；算不出来就不放行
req_lines="$(git -c core.quotePath=false log --name-only --no-renames --diff-merges=first-parent --format=@%H "${log_range[@]}" | bash "${here}/required-workflows.sh" push "${sha}")" \
  || { echo "::error::算不出必跑的 workflow 清单"; exit 1; }
required="$(printf '%s\n' "${req_lines}" | jq -R -s --argjson order "${order}" \
  'split("\n") | map(select(length > 0) | split(" ") | {(.[0]): $order[.[1]]}) | add // {}')"
echo "必跑：$(jq -r 'keys | join(", ")' <<<"${required}")"

dispatched=""   # 这次发出去的补跑，每行「<workflow 文件名> <run id>」：只认这些 id 的结果（以前在这个标签上手动跑的不算）
while :; do
  # 两次查询分别核退出码：任何一次失败都当没查到，重查，不拿半份结果判绿
  if ! dev_runs="$(gh_api --paginate "repos/${repo}/actions/runs?branch=dev&event=push&created=>=${since}&per_page=100" --jq '.workflow_runs[]')"; then
    wait_more "查不到 dev 推送的 run" || exit 1; continue
  fi
  if ! sha_runs="$(gh_api --paginate "repos/${repo}/actions/runs?head_sha=${sha}&per_page=100" --jq '.workflow_runs[]')"; then
    wait_more "查不到标签提交上的 run" || exit 1; continue
  fi
  # 每个 workflow 取最靠近标签提交的那个提交上最新的一次：dev 的推送，或标签提交上的推送与补跑（workflow_dispatch）
  # 补跑只认这一次在 GATE_DISPATCH_REF 上为缺的 workflow 发出去的（别人手动跑的、跑在 dev 上的不能顶替推送的结论）
  latest="$(printf '%s\n%s\n' "${dev_runs}" "${sha_runs}" | jq -s --argjson self "${self}" --argjson order "${order}" --arg sha "${sha}" \
      --arg disp "${dispatched}" '
      ($disp | split("\n") | map(select(length > 0) | split(" ") | .[1] | tonumber)) as $ids
      | [ .[] | select(.id != $self and (.path | startswith(".github/workflows/release.yml") | not))
            | . + {file: (.path | split("@")[0] | split("/") | last)}
            | select((.head_branch == "dev" and .event == "push")
                     or (.head_sha == $sha and .event == "push")
                     or (.head_sha == $sha and .event == "workflow_dispatch" and (.id as $i | $ids | index($i))))
            | select($order[.head_sha] != null)
            | . + {idx: $order[.head_sha]} ]
      | unique_by(.id)
      | group_by([.workflow_id, .head_branch])
      | map(sort_by([-.idx, .created_at]) | last)')"
  printf '%s' "${latest}" | jq -r '.[] | "  \(.event)\t\(.name)\t\(.head_sha[0:9])\t\(.status)/\(.conclusion // "-")\t\(.html_url)"'
  # 必跑却没有 run、或 run 早于最后一次改动的
  missing="$(jq -r --argjson req "${required}" '
      (group_by(.file) | map({(.[0].file): (map(.idx) | min)}) | add // {}) as $have
      | $req | to_entries[] | select(($have[.key] // 1e9) > .value) | .key' <<<"${latest}")"
  pending="$(printf '%s' "${latest}" | jq '[.[] | select(.status != "completed")] | length')"
  if [ -n "${missing}" ] && [ -n "${dispatch_ref}" ]; then
    for w in ${missing}; do
      grep -q "^${w} " <<<"${dispatched}" && continue
      echo "补跑 ${w}（${dispatch_ref}）：区间里改到了它管的路径，却没有覆盖到的 run"
      # 这个 API 版本的 dispatch 回 200 带 workflow_run_id；拿不到 id 就认不出哪个 run 是这次的，不放行
      run_id=""
      for _ in 1 2 3; do
        run_id="$(gh api -X POST -H 'X-GitHub-Api-Version: 2026-03-10' "repos/${repo}/actions/workflows/${w}/dispatches" \
          -f ref="${dispatch_ref}" --jq '.workflow_run_id // empty')" && [[ "${run_id}" =~ ^[0-9]+$ ]] && break
        run_id=""; sleep 5
      done
      [ -n "${run_id}" ] || { echo "::error::补跑 ${w} 没发出去或拿不到 run id"; exit 1; }
      dispatched+="${w} ${run_id}"$'\n'
    done
  elif [ -n "${missing}" ] && [ -n "${missing_ok}" ]; then
    echo "发版时补跑：$(paste -sd, - <<<"${missing}")"
    missing=""
  elif [ -n "${missing}" ]; then
    printf '::error::区间里改到了这些 workflow 管的路径，却没有覆盖到的 dev 推送 run（没启动不算通过）：%s\n' "$(paste -sd, - <<<"${missing}")"
    exit 1
  fi
  if [ "${pending}" -eq 0 ] && [ -z "${missing}" ]; then break; fi
  wait_more "还有 ${pending} 个没跑完、$(grep -c . <<<"${missing}" || true) 个必跑的补跑还没出结果" pending || exit 1
done
bad="$(printf '%s' "${latest}" | jq -r '.[] | select(.conclusion as $c | ["success","skipped","neutral"] | index($c) | not) | "\(.event) \(.name) @ \(.head_sha[0:9]): \(.conclusion) \(.html_url)"')"
if [ -n "${bad}" ]; then
  printf '::error::区间里各 workflow 最近一次的结论有没过的（后面的推送没有重跑它们）：\n%s\n' "${bad}"
  exit 1
fi
if ! printf '%s' "${dev_runs}" | jq -s -e --arg sha "${sha}" 'any(.[]; .head_sha == $sha and .head_branch == "dev" and .event == "push")' >/dev/null; then
  echo "::error::标签提交 ${sha} 没有 dev 推送触发的 CI：main 只能快进到某次 dev 推送的头提交（发版 skill 第 2 节）"
  exit 1
fi
echo "区间里 dev 的 CI 全绿，必跑的都跑了"

# ---- 2 ARM64 race 覆盖 ----
paths=(pdnd nodeapi proto ':(exclude)*.md')
arm_dispatched=""
native_url="repos/${repo}/actions/workflows/pandora-native.yml/runs?status=success"
native_query='.workflow_runs[] | select(.event == "push" or .event == "workflow_dispatch") | "\(.id) \(.head_sha)"'
check_native() {
  local id head ok
  while read -r id head; do
    [ -n "${id}" ] || continue
    git merge-base --is-ancestor "${head}" "${sha}" 2>/dev/null || continue
    git diff --quiet "${head}" "${sha}" -- "${paths[@]}" || continue
    # 查 job 失败当成这个 run 没证明什么，看下一个；都不行就补跑或等
    ok="$(gh_api "repos/${repo}/actions/runs/${id}/jobs?filter=latest&per_page=100" \
      --jq '[.jobs[] | select(.name | startswith("Native ARM64"))] | length > 0 and all(.[]; .conclusion == "success")')" || ok=""
    if [ "${ok}" = true ]; then
      echo "ARM64 覆盖：pandora-native run ${id}（提交 ${head}）与标签提交的节点端代码逐字相同，ARM64 job 全部成功"
      exit 0
    fi
  done <<<"$1"
}
while :; do
  # 一次完全匹配的成功记录就够。最近十次不能证明覆盖时再翻完历史，补跑条件不变。
  if native="$(gh_api "${native_url}&per_page=10" --jq "$native_query")"; then
    check_native "$native"
  fi
  if ! native="$(gh_api --paginate "${native_url}&per_page=100" --jq "$native_query")"; then
    wait_more "查不到 pandora-native 的 run" || exit 1; continue
  fi
  check_native "$native"
  if [ -n "${dispatch_ref}" ] && [ -z "${arm_dispatched}" ]; then
    echo "补跑 pandora-native.yml（${dispatch_ref}）：找不到覆盖标签提交节点端代码的成功 ARM64 race"
    for _ in 1 2 3; do gh workflow run pandora-native.yml -R "${repo}" --ref "${dispatch_ref}" && { arm_dispatched=1; break; }; sleep 5; done
    [ -n "${arm_dispatched}" ] || { echo "::error::补跑 pandora-native.yml 没发出去"; exit 1; }
  elif [ -n "${missing_ok}" ]; then
    echo "发版时补跑：pandora-native.yml"
    exit 0
  elif [ -z "${dispatch_ref}" ]; then
    break
  fi
  wait_more "等补跑的 ARM64 race" || exit 1
done
echo "::error::找不到覆盖标签提交 ${sha} 节点端代码的成功 ARM64 race（pandora-native.yml）：等 dev 上那次推送的 ARM64 跑完，或 gh workflow run pandora-native.yml --ref dev 补跑一次"
exit 1
