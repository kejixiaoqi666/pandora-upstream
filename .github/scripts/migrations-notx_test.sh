#!/usr/bin/env bash
# migrations-notx.sh 的契约用例：没登记的拦、登记后改了文件拦、验证用例不存在拦、登记了不存在的拦、登记齐全放行。
# 在一次性 git 仓库里跑。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test
git init -q "$W/repo"
cd "$W/repo"
mkdir -p .github/scripts panel/db/migrations
cp "$HERE/migrations-notx.sh" .github/scripts/
printf -- '-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;\n' >panel/db/migrations/00001_a.sql
printf 'package migrations\n\nfunc TestNotxIdx(t *testing.T) {}\n' >panel/db/migrations/notx_test.go
git add -A; git commit -q -m base
check() { # <名字> <期望退出码> <输出里要有的字>
  git add -A; git commit -q -m step --allow-empty
  rc=0; out="$(bash .github/scripts/migrations-notx.sh 2>&1)" || rc=$?
  if [ "$rc" = "$2" ] && grep -q -- "$3" <<<"$out"; then echo "PASS $1"; else echo "FAIL $1：期望 $2 与「$3」，实际 $rc：$out"; FAILED=1; fi
}
check "没有这种迁移：放行" 0 '0 个'
printf -- '-- +goose NO TRANSACTION\n-- +goose Up\nCREATE INDEX CONCURRENTLY i ON t (a);\n-- +goose Down\nDROP INDEX CONCURRENTLY i;\n' >panel/db/migrations/00002_idx.sql
check "没登记：拦" 1 '00002_idx.sql：不在事务里，没有在'
sum="$(sha256sum panel/db/migrations/00002_idx.sql | awk '{print $1}')"
printf '# 注释\n00002_idx.sql %s TestNotxIdx\n' "$sum" >panel/db/NOTX-VERIFIED
check "登记齐全：放行" 0 '1 个，都登记了'
printf '00002_idx.sql %s TestNope\n' "$sum" >panel/db/NOTX-VERIFIED
check "验证用例不存在：拦" 1 'TestNope 不在'
printf '00002_idx.sql %s TestNotxIdx\n' "$sum" >panel/db/NOTX-VERIFIED
echo '-- 改了一个字' >>panel/db/migrations/00002_idx.sql
check "登记后改了文件：拦" 1 'sha256 与文件对不上'
git checkout -q HEAD~1 -- panel/db/migrations/00002_idx.sql
printf '00002_idx.sql %s TestNotxIdx\n00009_gone.sql %s TestNotxIdx\n' "$sum" "$sum" >panel/db/NOTX-VERIFIED
check "登记了不存在的：拦" 1 '00009_gone.sql，它不在'
printf '00002_idx.sql %s Test.*\n' "$sum" >panel/db/NOTX-VERIFIED
check "测试名写成正则：拦" 1 'Test.* 不在'
printf -- 'SELECT 1;\n' >panel/db/migrations/00003_noup.sql
printf '00002_idx.sql %s TestNotxIdx\n' "$sum" >panel/db/NOTX-VERIFIED
check "没有 goose Up 的也算：拦" 1 '00003_noup.sql'
exit "$FAILED"
