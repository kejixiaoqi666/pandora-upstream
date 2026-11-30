#!/usr/bin/env bash
# 旧名守卫（改名批次 N1，2026-11-30）：用户端在代码里叫 customer，界面、文档、注释里叫「用户端」（docs/glossary.md）。
# 旧名的英文（区分大小写：前面不是小写字母的 portal，以及任何位置的 Portal、PORTAL，驼峰、下划线、连字符都算）
# 与中文旧称只许出现在下面的例外里，别处出现就失败并列出命中行。
# 例外按行处理：先删掉这一行里放行的片段，剩下的还有旧名才算命中，所以放行的片段旁边再写一个新旧名照样拦。
# 用法：bash .github/scripts/legacy-names.sh（在仓库任意目录跑都行，扫的是已跟踪的文件）。
set -euo pipefail
export LC_ALL=C
cd "$(git rev-parse --show-toplevel)"

banned='(^|[^a-z])portal|Portal|PORTAL'
banned_zh='门户'

# 整个文件都是例外的
excluded=(
  # 节点端另有批次在改，不归这里管
  ':(exclude)pdnd'
  # 已执行过的迁移正文不改（00185 本身是改名迁移，Down 里要写回旧键）
  ':(exclude,glob)panel/db/migrations/000[0-9][0-9]_*.sql'
  ':(exclude,glob)panel/db/migrations/001[0-7][0-9]_*.sql'
  ':(exclude,glob)panel/db/migrations/0018[0-5]_*.sql'
  # 00185 的往返用例：先退回旧键造数
  ':(exclude)panel/db/migrations/customer_rename_test.go'
  # 术语表讲改名本身，与本脚本
  ':(exclude)docs/glossary.md'
  ':(exclude).github/scripts/legacy-names.sh'
)

# 放行的片段：「路径（扩展正则，整段匹配）<TAB>片段（扩展正则）」
allowed=(
  # React 的 createPortal
  $'.*\tcreatePortal'
  # 审计里已存的登录失败原因，值不改（只追加的审计表）
  $'.*\tstaff_portal_blocked'
  # 第三方域名（分流规则与金样）
  $'.*\tdisney-portal\\.my\\.onetrust\\.com'
  # Amp 自己的 portal：orb 生成的清单目录、文档地址、services.yaml 的键、Amp 命令与说法
  $'.*\t\\.amp/portals'
  $'.*\torbs/portals'
  $'\\.amp/services\\.yaml\t^[[:space:]]*portal:[[:space:]]*$'
  $'\\.agents/skills/(run-pandora|flow-walk)/SKILL\\.md\tamp orb portal|--portal|Amp portal'
  # 浏览器里旧 localStorage 键的一次性搬迁、它的用例与删除登记（docs/backlog.md 第 3 条，到期一起删）
  $'(panel/frontend/src/core/theme-boot\\.js|panel/frontend/tests/theme-boot\\.test\\.ts|panel/frontend/tests/browser/customer-session\\.spec\\.ts|docs/backlog\\.md)\tpandora-portal-'
  # 本机构建过旧版的开发机上留下的旧嵌入目录，忽略到搬迁代码删除那天（docs/backlog.md 第 3 条）
  $'(\\.gitignore|docs/backlog\\.md)\t/panel/web/portal/'
  # 讲旧称本身的句子：用户端禁用词表（单测、页面检查脚本）与写着「旧称」的规则和文档
  $'panel/frontend/tests/mock-customer-wording\\.test\\.ts\t\'门户\'|「门户、'
  $'panel/frontend/src/admin/admin\\.test\\.ts\t\\|门户\\|'
  $'\\.agents/skills/ux-review/scripts/page-check\\.js\t\'门户\''
  $'(\\.agents/rules/redesign-2026-10-16\\.md|docs/style/frontend\\.md)\t旧称「门户」'
  $'\\.agents/rules/screens-customer\\.md\t「门户（用户端的旧称）'
)

hits=()
while IFS= read -r line; do
  path=${line%%:*}
  rest=${line#*:}
  content=${rest#*:}
  for rule in "${allowed[@]}"; do
    path_re=${rule%%$'\t'*}
    token_re=${rule#*$'\t'}
    [[ $path =~ ^($path_re)$ ]] || continue
    while [[ $content =~ $token_re ]]; do
      [ -n "${BASH_REMATCH[0]}" ] || break
      content=${content/"${BASH_REMATCH[0]}"/}
    done
  done
  if [[ $content =~ $banned || $content == *"$banned_zh"* ]]; then
    hits+=("$line")
  fi
done < <({ git grep -n -I -E "$banned" -- . "${excluded[@]}" || true
           git grep -n -I -F "$banned_zh" -- . "${excluded[@]}" || true; } | sort -u)

if [ "${#hits[@]}" -gt 0 ]; then
  echo "出现了用户端的旧名：代码里写 customer，界面和文档里写「用户端」（见 docs/glossary.md）。" >&2
  echo "确实要保留的，加进 .github/scripts/legacy-names.sh 的例外并写明原因。" >&2
  printf '%s\n' "${hits[@]}" >&2
  exit 1
fi
echo "legacy-names: ok"
