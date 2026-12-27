#!/usr/bin/env bash
# 按改到的路径给出这次改动走哪条路、要过哪几道关。
#   bash .agents/skills/verify/lane.sh [基准]      基准缺省 origin/dev；比的是 合并基点..HEAD 加上没提交的改动
#   bash .agents/skills/verify/lane.sh --files a b  直接判给出的路径（测试与预演用）
# 第一行「通道 轻|普通|承重」，之后是依据与要过的关。只看路径：碰到承重领域的语义
# （日志、错误响应带出令牌，对外请求，上传与路径拼接）路径判不出，见 reviewing-changes「承重怎么判断」。
set -euo pipefail
export LC_ALL=C.UTF-8

if [[ ${1:-} == --files ]]; then
  shift
  files=("$@")
else
  base="$(git merge-base "${1:-origin/dev}" HEAD)"
  mapfile -t files < <({ git diff --name-only "$base" HEAD; git diff --name-only HEAD; git ls-files --others --exclude-standard; } | sort -u)
fi
[[ ${#files[@]} -gt 0 ]] || { echo '通道 轻'; echo '没有改动'; exit 0; }

# 承重：认证与权限、钱、迁移、节点通道、部署发版与生产脚本、提交闸门（reviewing-changes「承重怎么判断」）
heavy_re='^(panel/db/migrations/'\
'|panel/internal/module/(auth|identity|access|order|payment|ledger|giftcard|promo|commission|catalog|reseller|security|idempotency)/'\
'|panel/internal/pkg/(authn|jwtx|money|crypto|ratelimit|safehttp|imagesafe|dbbackup)/'\
'|panel/internal/module/node/grpc/|nodeapi/|proto/|pdnd/panel/|pdnd/upgrade/'\
'|panel/deploy/|get\.sh$|\.github/workflows/release\.yml$'\
'|\.agents/skills/release/[^/]*\.sh$|\.agents/skills/prod-ops/(connect|check|deploy|prod-upgrade|node-upgrade|admin-api|push-tool)\.sh$|\.agents/skills/prod-admin/|\.agents/skills/data-repair/'\
'|\.githooks/|\.gitleaks\.toml$)'
# 轻：只改说明、样式、测试与故事，不改程序行为
light_re='(\.md$|^docs/|^\.agents/(rules|skills)/.*\.md$|\.css$|\.stories\.tsx?$|\.test\.tsx?$|_test\.go$|_test\.sh$|^panel/frontend/tests/)'

heavy=() front=0 light=1 back=0
for f in "${files[@]}"; do
  [[ $f == panel/frontend/* || $f =~ $light_re ]] || back=1
  [[ $f =~ $heavy_re ]] && ! [[ $f =~ (_test\.go|_test\.sh|\.md)$ ]] && heavy+=("$f")
  [[ $f == panel/frontend/* && $f != *.md ]] && front=1
  [[ $f =~ $light_re ]] || light=0
done

if [[ ${#heavy[@]} -gt 0 ]]; then
  echo '通道 承重'
  printf '依据 %s\n' "${heavy[@]:0:8}"
elif [[ $light == 1 ]]; then
  echo '通道 轻'
else
  echo '通道 普通'
fi

[[ $front == 0 ]] || echo '关 草稿 PR：改到 panel/frontend/ 下 *.md 以外的文件，先在草稿 PR 上过 CI 再推 dev'
if [[ ${#heavy[@]} -gt 0 ]]; then
  echo '关 合入前审查：整批调一次 oracle（reviewing-changes）'
  echo '关 真环境验收：面板行为变更照 verify「合入前的真环境验收」'
  echo '关 上线跟踪：照 verify「合进 dev 之后」，首次正常后满一小时再查一次'
elif [[ $light == 0 && $back == 0 ]]; then
  echo '关 改前改后截图：只改前端时用假后端截图对比（run-pandora skill）；改了接口调用或数据流才起真面板'
  echo '关 上线跟踪：只核含提交的版本上线、页面起得来'
elif [[ $light == 0 ]]; then
  echo '关 真环境验收：面板行为变更照 verify「合入前的真环境验收」；纯工具与脚本跑对应检查'
  echo '关 上线跟踪：照 verify「合进 dev 之后」'
else
  echo '关 本地检查：说明跑 docs-check，样式与测试跑前端快循环或改到的用例；不造业务场景、不审'
  [[ $front == 0 ]] || echo '关 上线跟踪：只核含提交的版本上线、页面起得来，不等业务样本'
fi
