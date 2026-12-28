#!/usr/bin/env bash
# 旧名守卫（改名批次 N1，2026-11-30）：用户端在代码里叫 customer，界面、文档、注释里叫「用户端」（docs/glossary.md）。
# 旧名的英文（区分大小写的 portal、Portal、PORTAL，出现在哪都算：驼峰、下划线、连字符、拼在别的词里）
# 与中文旧称只许出现在下面的例外里，别处出现就失败并列出命中行。
# 例外按行处理：先删掉这一行里放行的片段，剩下的还有旧名才算命中，所以放行的片段旁边再写一个新旧名照样拦。
# 片段都带收尾边界（后面不能紧跟字母、数字、下划线），以放行片段开头的新名字（如 createPortalLink）照样拦。
# 用法：bash .github/scripts/legacy-names.sh（在仓库任意目录跑都行，扫的是已跟踪的文件）。
set -euo pipefail
export LC_ALL=C
cd "$(git rev-parse --show-toplevel)"

banned='portal|Portal|PORTAL'
banned_zh='门户'
end='([^A-Za-z0-9_]|$)'

# 整个文件都是例外的
excluded=(
  # 已执行过的迁移正文不改（00187 本身是改名迁移，Down 里要写回旧键）
  ':(exclude,glob)panel/db/migrations/000[0-9][0-9]_*.sql'
  ':(exclude,glob)panel/db/migrations/001[0-7][0-9]_*.sql'
  ':(exclude,glob)panel/db/migrations/0018[0-7]_*.sql'
  # 00187 的往返用例：先退回旧键造数
  ':(exclude)panel/db/migrations/customer_rename_test.go'
  # 术语表讲改名本身，与本脚本
  ':(exclude)docs/glossary.md'
  ':(exclude).github/scripts/legacy-names.sh'
)

# 放行的片段：allow <路径（扩展正则，整段匹配）> <片段（扩展正则）>
allowed=()
allow() { allowed+=("$1"$'\t'"$2"); }

# React 的 createPortal
allow '.*' "createPortal${end}"
# Base UI 浮层组件自己的部件名（shadcn 装进来的 popover、dialog、menu 都这么引）
allow 'panel/frontend/src/components/ui/[a-z-]+\.tsx' "[A-Za-z]+Primitive\\.Portal${end}"
# 同上，注册页的邮箱补全直接用 Base UI 的 Autocomplete，没有经 components/ui 包一层
allow 'panel/frontend/src/customer/EmailField\.tsx' "Autocomplete\\.Portal${end}"
# 同上，均速线的浮层直接用 Base UI 的 Popover：订阅导入页没有 Tailwind，用不了 components/ui 那份
allow 'panel/frontend/src/customer/kit/PaceBar\.tsx' "Popover\\.Portal${end}"
# 审计里已存的登录失败原因，值不改（只追加的审计表）
allow '.*' "staff_portal_blocked${end}"
# 第三方域名（分流规则与金样）
allow '.*' "disney-portal\\.my\\.onetrust\\.com${end}"
# Amp 自己的 portal：orb 生成的清单目录、文档地址、services.yaml 的键、Amp 命令与说法
allow '.*' "\\.amp/portals${end}"
allow '.*' "orbs/portals${end}"
allow '\.amp/services\.yaml' '^[[:space:]]*portal:[[:space:]]*$'
allow '\.agents/skills/(run-pandora|flow-walk|dev-server)/SKILL\.md|\.agents/skills/dev-server/ensure-dev-server\.sh' "(amp orb portal|--portal|Amp portal)${end}"
# 回复里让链接在 Amp 预览窗格打开的标记，是 Amp 定的写法
allow '\.agents/skills/run-pandora/SKILL\.md' '"amp-portal"'
# 浏览器里旧 localStorage 键的一次性搬迁、它的用例与删除登记（2027-01-29 起一起删，到期由 Amp 一次性日程提醒）。
# 只放行实际出现的几种写法：两个旧键名、通配写法 pandora-portal-*、拼键名与按前缀找旧键的 'pandora-portal-'
migration_files='panel/frontend/src/core/theme-boot\.js|panel/frontend/tests/theme-boot\.test\.ts|panel/frontend/tests/browser/customer-session\.spec\.ts'
allow "${migration_files}" 'pandora-portal-(session|appearance)([^A-Za-z0-9_-]|$)'
allow "${migration_files}" 'pandora-portal-\*'
allow "${migration_files}" "'pandora-portal-'( \\+|\\))"
# 本机构建过旧版的开发机上留下的旧嵌入目录，忽略到搬迁代码删除那天（2027-01-29 起随搬迁代码删）
allow '\.gitignore' '/panel/web/portal/\*'
# 讲旧称本身的句子：用户端禁用词表（单测、页面检查脚本）与写着「旧称」的规则和文档
allow 'panel/frontend/tests/mock-customer-wording\.test\.ts' "'门户'|「门户、"
allow 'panel/frontend/src/admin/admin\.test\.ts' '\|门户\|'
allow '\.agents/skills/ux-review/scripts/page-check\.js' "'门户'"
allow '\.agents/rules/redesign-2026-10-16\.md|docs/style/frontend\.md' '旧称「门户」'
allow '\.agents/rules/screens-customer\.md' '「门户（用户端的旧称）'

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
