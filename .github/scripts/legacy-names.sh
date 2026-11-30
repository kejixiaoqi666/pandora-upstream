#!/usr/bin/env bash
# 旧名守卫（改名批次 N1，2026-11-30）：用户端在代码里叫 customer，界面、文档、注释里叫「用户端」（docs/glossary.md）。
# 旧名 portal（按词边界，不分大小写）与「门户」只许出现在下面的例外里，别处出现就失败并列出命中行。
# 用法：bash .github/scripts/legacy-names.sh（在仓库任意目录跑都行，扫的是已跟踪的文件）。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

# 整个文件都是例外的
excluded=(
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

# 单行例外（对 git grep 的「路径:行号:内容」整行匹配，扩展正则）
allowed=(
  # 浏览器里旧 localStorage 键的一次性搬迁、它的用例与删除登记（docs/backlog.md）
  'pandora-portal-'
  # Amp 自己的 portal：.amp/services.yaml 的键、amp orb portal、--portal 参数
  '^\.amp/services\.yaml:[0-9]+:[[:space:]]*portal:[[:space:]]*$'
  'amp orb portal|--portal\b|Amp\b.*\bportal\b'
  # 第三方域名（分流规则与其金样）
  'disney-portal\.my\.onetrust\.com'
  # 界面禁用词表：用户端文字守卫与后台页面帮助守卫
  '^panel/frontend/tests/mock-customer-wording\.test\.ts:[0-9]+:.*(BANNED_1016 = |没有「门户、)'
  '^panel/frontend/src/admin/admin\.test\.ts:[0-9]+:.*\|门户\|'
)

pattern=$(IFS='|'; echo "${allowed[*]}")
hits=$( { git grep -n -I -i -w -E 'portal' -- . "${excluded[@]}" || true
          git grep -n -I -F '门户' -- . "${excluded[@]}" || true; } | grep -v -E "${pattern}" || true)

if [ -n "${hits}" ]; then
  echo "出现了旧名 portal 或「门户」：代码里写 customer，界面和文档里写「用户端」（见 docs/glossary.md）。" >&2
  echo "确实要保留的，加进 .github/scripts/legacy-names.sh 的例外并写明原因。" >&2
  echo "${hits}" >&2
  exit 1
fi
echo "legacy-names: ok"
