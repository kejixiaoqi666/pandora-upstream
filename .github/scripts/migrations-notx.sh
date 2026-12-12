#!/usr/bin/env bash
# 不在事务里的迁移要先登记专项验证才合得进来（12-12 定：在合入与打标签之前拦，不等出包后升级时才拒；
# 已发布的迁移不许改，所以拦晚了后面的版本永远升不上去）。
#
#   bash .github/scripts/migrations-notx.sh [要检查的提交，缺省 HEAD]
#
# panel/db/migrations 里带 `-- +goose NO TRANSACTION`、或没有 `-- +goose Up` 的迁移，每个都要在 panel/db/NOTX-VERIFIED
# 有一行「<文件名> <sha256> <Go 测试名>」：sha256 与文件逐字节对上（改了就要重新验证、重新登记），测试名是
# panel/db/migrations/*_test.go 里的一个 func Test…（panel-newstack 的 go test 真跑它，证明中断后重跑 Up 能完成、可重复执行、
# 上一个 Release 的程序跑得了，写法见 new-migration skill「不在事务里的迁移」）。登记表里的文件不在了或不是这种迁移，也判红。
# release.sh 的 migration_verdict 按同一张表判：登记过的照常升（夜里仍留到 08:00），没登记的「迁移升级：不上线」。
# 已发布的这种迁移：不改它，在之后的提交里补验证用例与登记，下一版就能升。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
head="${1:-HEAD}"
dir=panel/db/migrations
reg_file=panel/db/NOTX-VERIFIED

files="$(git ls-tree --name-only "$head" -- "$dir/")" || { echo "读不到 $head 的迁移目录" >&2; exit 1; }
reg="$(git show "$head:$reg_file" 2>/dev/null | grep -v '^[[:space:]]*\(#\|$\)' || true)"
tests="$(git grep -h -o -E '^func Test[A-Za-z0-9_]+\(' "$head" -- "$dir/*_test.go" | sed 's/^func //; s/($//' || true)"

bad=()
notx=()
while read -r path; do
  [[ "$path" == *.sql ]] || continue
  sql="$(git show "$head:$path")"
  [[ "$sql" != *"+goose Up"* || "$sql" == *"goose NO TRANSACTION"* ]] || continue
  f="${path##*/}"; notx+=("$f")
  sum="$(git show "$head:$path" | sha256sum | awk '{print $1}')"
  line="$(awk -v f="$f" '$1 == f' <<<"$reg")"
  if [ -z "$line" ]; then bad+=("$f：不在事务里，没有在 $reg_file 登记专项验证"); continue; fi
  read -r _ rsum rtest _ <<<"$line"
  [ "$rsum" = "$sum" ] || bad+=("$f：登记的 sha256 与文件对不上（改过要重新验证、重新登记，现在是 $sum）")
  [[ "${rtest:-}" =~ ^Test[A-Za-z0-9_]+$ ]] && grep -Fxq -- "$rtest" <<<"$tests" || bad+=("$f：登记的验证用例 ${rtest:-（没写）} 不在 $dir/*_test.go 里")
done <<<"$files"
while read -r f _; do
  [ -n "$f" ] || continue
  printf '%s\n' "${notx[@]}" | grep -qxF "$f" || bad+=("$reg_file 登记了 $f，它不在或不是不在事务里的迁移：删掉这一行")
done <<<"$reg"

if [ "${#bad[@]}" -gt 0 ]; then
  echo "不在事务里的迁移要先有专项验证（中途失败会留下一半，自动回滚退不干净；拦在合入前，不留到出包后）：" >&2
  printf '  %s\n' "${bad[@]}" >&2
  exit 1
fi
echo "不在事务里的迁移：${#notx[@]} 个，都登记了专项验证"
