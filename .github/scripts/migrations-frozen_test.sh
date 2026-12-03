#!/usr/bin/env bash
# migrations-frozen.sh 的契约用例：在临时仓库里造标签与提交，核它找的基准与结论。
#   1 基准标签不是被检查的提交的祖先（main 上 --no-ff 合并后打的标签，从 dev 看就不是）：照样拿它当基准，改了已发布的迁移判红
#   2 同一基准下只新增更高的号：通过，并说明基准是哪个标签
#   3 打在被检查的提交自己身上的标签不算基准：取下一个，改过的已发布迁移照样判红
#   4 浅克隆直接判红
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
SCRIPT="$HERE/migrations-frozen.sh"
T="$(mktemp -d)"
trap 'rm -rf -- "$T"' EXIT
fail() { printf 'migrations-frozen test: FAIL %s\n' "$*" >&2; [ ! -f "$T/out" ] || cat "$T/out" >&2; exit 1; }

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
R="$T/repo"
mig="panel/db/migrations"
# at <秒>：之后的提交与附注标签用这个时间（标签按 creatordate 排）
at() { export GIT_AUTHOR_DATE="@$1 +0000" GIT_COMMITTER_DATE="@$1 +0000"; }
commit() { git -C "$R" add -A && git -C "$R" commit -qm "$1"; }
check() { local rc=0; (cd "$R" && bash "$SCRIPT" "$@") >"$T/out" 2>&1 || rc=$?; return "$rc"; }

git init -q -b dev "$R"
mkdir -p "$R/$mig" "$R/panel/deploy"
at 1000
echo 'SELECT 1;' >"$R/$mig/00001_a.sql"
echo 'SELECT 2;' >"$R/$mig/00002_b.sql"
echo 'echo MIGRATE-MANIFEST' >"$R/panel/deploy/build-release.sh"
commit base
# main 从 base 分出去，--no-ff 合并的提交只在 main 上，标签 v1 打在它上面
git -C "$R" checkout -qb main
at 2000
echo notes >"$R/RELEASE"
commit release
git -C "$R" tag -a v1 -m v1
git -C "$R" checkout -q dev
git -C "$R" merge-base --is-ancestor v1 dev && fail 'setup: v1 不该是 dev 的祖先'

# 1
at 3000
echo 'SELECT 11;' >"$R/$mig/00001_a.sql"
commit edit
if check; then fail '1: 改了已发布的迁移应判红（基准标签不是祖先）'; fi
grep -q '已发布（v1）' "$T/out" && grep -q "改了：$mig/00001_a.sql" "$T/out" || fail '1: 应以 v1 为基准列出改了的文件'

# 3（接着 1：在这个提交上再打一个更新的标签 v2，它不算基准）
at 4000
git -C "$R" tag -a v2 -m v2
if check; then fail '3: 打在自己身上的 v2 不算基准，改过的 00001 应判红'; fi
grep -q '已发布（v1）' "$T/out" || fail '3: 基准应是 v1'
git -C "$R" tag -d v2 >/dev/null

# 2
git -C "$R" reset -q --hard HEAD~1
at 5000
echo 'SELECT 3;' >"$R/$mig/00003_c.sql"
commit add
check || fail '2: 只新增更高的号应通过'
grep -q '迁移与 v1 一致' "$T/out" || fail '2: 应说明基准是 v1'

# 4
git clone -q --depth 1 "file://$R" "$T/shallow"
R="$T/shallow"
if check; then fail '4: 浅克隆应判红'; fi
grep -q '浅克隆' "$T/out" || fail '4: 应说明是浅克隆'

echo 'migrations-frozen test: 4 cases passed'
