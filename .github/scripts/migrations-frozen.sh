#!/usr/bin/env bash
# 已发布的迁移不许改、删、改名，只能新增更高的号（.agents/rules/panel-migrations.md、RUNBOOK 第 23 章）。
#
#   bash .github/scripts/migrations-frozen.sh [要检查的提交，缺省 HEAD]
#
# 基准是带迁移清单（build-release.sh 生成 deploy/MIGRATE-MANIFEST）的最近一个 v* 标签：从这一版起，pandora migrate 每次执行
# 都把迁移的 sha256 记进账表、下一次先对账，改过的已发布迁移会让之后的升级被拒（确认变量也放不过）。已发布的迁移永远不许改，
# 所以不要求标签是被检查的提交的祖先（main 上 --no-ff 合并后打的标签，从 dev 看就不是）。打在被检查的提交自己身上的标签
# 不算基准（那样永远和自己比），取下一个。还没有这样的标签就跳过。
# 要完整历史与标签（actions/checkout 的 fetch-depth: 0）：浅克隆找不到基准会悄悄跳过，所以直接判红。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
head="${1:-HEAD}"
dir=panel/db/migrations

if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
  echo "浅克隆：没有完整历史与标签，找不到基准。checkout 要 fetch-depth: 0" >&2
  exit 1
fi
head_commit="$(git rev-parse --verify "$head^{commit}")"

base=""
while IFS= read -r t; do
  [ "$(git rev-parse "$t^{commit}")" != "$head_commit" ] || continue
  # 不用 git show | grep -q：pipefail 下 grep 提前退出会让 git show 挨 SIGPIPE
  case "$(git show "$t:panel/deploy/build-release.sh" 2>/dev/null || true)" in
    *MIGRATE-MANIFEST*) base="$t"; break ;;
  esac
done < <(git tag -l 'v*' --sort=-creatordate)
if [ -z "$base" ]; then
  echo "还没有带清单的发布，跳过"
  exit 0
fi

# 每行「blob 路径」，只看迁移 SQL
sql_blobs() { git ls-tree "$1" -- "$dir/" | awk '$4 ~ /\.sql$/ { print $3, $4 }'; }
declare -A old=()
max=0
while read -r blob path; do
  old[$path]="$blob"
  v="${path##*/}"; v="${v%%_*}"
  (( 10#$v > max )) && max=$((10#$v))
done < <(sql_blobs "$base")
[ "${#old[@]}" -gt 0 ] || { echo "$base 里没有迁移文件，没法比" >&2; exit 1; }

bad=()
declare -A now=()
while read -r blob path; do
  now[$path]="$blob"
  if [ -n "${old[$path]:-}" ]; then
    [ "${old[$path]}" = "$blob" ] || bad+=("改了：$path")
  else
    v="${path##*/}"; v="${v%%_*}"
    (( 10#$v > max )) || bad+=("新增的号不比 $base 的最高号 $max 大（改名或补了旧号）：$path")
  fi
done < <(sql_blobs "$head")
for path in "${!old[@]}"; do
  [ -n "${now[$path]:-}" ] || bad+=("删了或改了名：$path")
done

if [ "${#bad[@]}" -gt 0 ]; then
  printf '%s\n' "已发布（$base）的迁移只能新增更高的号，不能改、删、改名：面板机迁移前按账表核内容，改过的会让之后的升级被拒（RUNBOOK 第 23 章）。要改行为另写新迁移；撤回下面这些改动：" >&2
  printf '  %s\n' "${bad[@]}" | sort >&2
  exit 1
fi
echo "迁移与 $base 一致：${#old[@]} 个已发布的没动，新增的号都大于 $max"
