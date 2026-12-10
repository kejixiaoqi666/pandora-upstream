#!/usr/bin/env bash
# release.sh diff 最后一行「迁移升级：」的判定（用户 2026-12-08 定：带迁移的版本都不先问，只有不在事务里的迁移先问；
# 生产跳过了版本时逐版升，每一步都能只换程序回滚）。在一次性的 git 仓库与假 gh 上跑，不连 GitHub：
# 七个 Release，v(n) 的发布包写明回滚兼容检查验证过 v(n-1)（v7 没有结论）：
#   v2、v3 各一条迁移；v4 一条迁移且改了安装器（走 install）；v5 两条迁移；v6 一条 NO TRANSACTION 迁移；v7 一条迁移
# RELEASE_SH=<别的版本的 release.sh> 拿它对照跑（2026-12-08 之前的版本在 b、c、d、f 上红；2026-12-10 之前的在排队与守护期几条上红）。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
RS="${RELEASE_SH:-$HERE/release.sh}"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0

mkdir -p "$W/bin" "$W/pkg"
cat >"$W/bin/gh" <<EOF
#!/usr/bin/env bash
# 假 gh：只答 release.sh diff 用到的三句
case "\$1 \$2" in
  "repo view") echo test/pandora ;;
  "release download") t="\$3"; [ -f "$W/pkg/\$t.tar.gz" ] || exit 1; d=""; while [ \$# -gt 0 ]; do [ "\$1" != -D ] || d="\$2"; shift; done
    cp "$W/pkg/\$t.tar.gz" "\$d/pandora-panel_\${t}_linux_amd64.tar.gz" ;;
  "release view") [ -f "$W/pkg/\$3.tar.gz" ] && echo 1 ;;
  "api repos/test/pandora/releases"*) cat "$W/last-release" ;;
  "api repos/test/pandora/actions/runs"*) git -C "$W/origin.git" rev-parse dev ;;
  *) echo "假 gh 不认识：\$*" >&2; exit 9 ;;
esac
EOF
chmod 0755 "$W/bin/gh"
export PATH="$W/bin:$PATH" GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test

git init -q --bare "$W/origin.git"
git init -q -b dev "$W/repo"
cd "$W/repo"
git remote add origin "$W/origin.git"
mig() { mkdir -p panel/db/migrations; printf -- '%s-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;\n' "${2:-}" >"panel/db/migrations/$1.sql"; }
release() { # <版本> <回滚兼容检查验证过的版本>
  git add -A; git commit -q -m "$1"; git tag "$1"
  mkdir -p "$W/p/pandora-panel_$1_linux_amd64/deploy"
  printf 'PANDORA_RELEASE_VERSION=%s\nPANDORA_ROLLBACK_SWAP_FROM=%s\n' "$1" "$2" >"$W/p/pandora-panel_$1_linux_amd64/deploy/release-artifact.env"
  tar -czf "$W/pkg/$1.tar.gz" -C "$W/p" "pandora-panel_$1_linux_amd64"
}
mig 00001_base; release v1 ""
mig 00002_a; release v2 v1
mig 00003_b; release v3 v2
mig 00004_c; mkdir -p panel/deploy; echo '# 改了安装器' >panel/deploy/install-lib.sh; release v4 v3
mig 00005_d; mig 00006_e; release v5 v4
mig 00007_f '-- +goose NO TRANSACTION
'; release v6 v5
mig 00008_g; release v7 ""
git push -q origin dev dev:main --tags

verdict() { bash "$RS" diff "$1" "$2" 2>&1 | tail -n 1; }
check() { # <用例> <生产版本> <目标版本> <期望的开头>
  local got
  got="$(verdict "$2" "$3")"
  if [[ "$got" == "$4"* ]]; then echo "PASS $1：$2 → $3：$got"
  else echo "FAIL $1：$2 → $3：期望「$4…」，实际「$got」"; FAILED=1; fi
}
check a v1 v2 '迁移升级：直接升，只换程序回滚'
check b v1 v3 '迁移升级：按顺序先升 v2'
check c v3 v4 '迁移升级：直接升，回滚要退迁移（走 install'
check d v4 v5 '迁移升级：直接升，只换程序回滚'
check e v5 v6 '迁移升级：先问用户（00007_f.sql 不在一个事务里'
check f v6 v7 '迁移升级：直接升，回滚要退迁移（回滚兼容检查没过'
# threads：只列区间里的提交带的线程，去重，不带区间外的（v2 之前那个）
git commit -q --allow-empty -m 'x

Amp-Thread-ID: https://ampcode.com/threads/T-00000000-0000-0000-0000-00000000000a'
git tag v8
git commit -q --allow-empty -m 'y

Amp-Thread-ID: https://ampcode.com/threads/T-00000000-0000-0000-0000-00000000000b'
git commit -q --allow-empty -m 'z

Amp-Thread-ID: T-00000000-0000-0000-0000-00000000000b'
git commit -q --allow-empty -m 'w'
git tag v9
git push -q origin dev --tags
got="$(bash "$RS" threads v8 v9 2>&1 | tr '\n' ' ')"
if [ "$got" = "T-00000000-0000-0000-0000-00000000000b " ]; then echo "PASS threads：$got"
else echo "FAIL threads：期望「T-…0b」，实际「$got」"; FAILED=1; fi
# 生产跳过的中间版本没有发布出来（release.yml 失败、没有包）：不能升它，跳到下一个发布了的
rm "$W/pkg/v2.tar.gz"
check g v1 v4 '迁移升级：按顺序先升 v3'
# plan：上个 Release v9 之后只改了说明、skill、测试、CI 的不出 Release（退出码 3）；带上发布包里的 RUNBOOK.md 就出。
# 假的绿灯闸一律放行，CI 测过的推送头取 dev 最新提交
echo v9 >"$W/last-release"
mkdir -p .github/scripts .github/workflows panel/deploy docs .agents/skills/x panel/internal/x panel/frontend/src
printf '#!/usr/bin/env bash\nexit 0\n' >.github/scripts/release-gate.sh
printf "DBIP_MONTH='%s'\n" "$(date -u +%Y-%m)" >panel/deploy/update-geoip.sh
git add -A; git commit -q -m 'gate'; git tag -f v9 >/dev/null; git push -q -f origin dev dev:main --tags
# 同一时间只有一版在路上：v9 还没有 prod/、prod-guard/、prod-failed/ 时排队（退出码 4）；过了观察窗口（prod-guard/）就能出下一版
echo x >>panel/internal/x/a.go; git add -A; git commit -q -m go; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 4 ] && grep -q '已排队' "$W/plan.out"; then echo "PASS plan 上一版还在路上：排队"
else echo "FAIL plan 上一版还在路上：期望退出码 4，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
git tag prod-guard/v9 v9; git push -q origin --tags
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '守护期：照常' "$W/plan.out"; then echo "PASS plan 上一版在守护期：出下一版，改了 Go 照常守"
else echo "FAIL plan 上一版在守护期：期望退出码 0 与照常守，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git push -q origin dev
# 只改前端页面：不守；前端加 Go 一起改：照常守
mkdir -p panel/frontend/src; echo x >>panel/frontend/src/a.tsx; git add -A; git commit -q -m fe; git push -q origin dev
fe_commit="$(git rev-parse HEAD)"
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '守护期：不守' "$W/plan.out"; then echo "PASS plan 只改前端：不守"
else echo "FAIL plan 只改前端：期望退出码 0 与不守，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
mkdir -p .github/workflows; echo x >>.github/workflows/release.yml; git add -A; git commit -q -m fe-rel; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '守护期：照常' "$W/plan.out"; then echo "PASS plan 前端加 release.yml：照常守"
else echo "FAIL plan 前端加 release.yml：期望照常守，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git push -q origin dev
mkdir -p panel/internal/x; echo x >>panel/internal/x/b.go; git add -A; git commit -q -m fe-go; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '守护期：照常' "$W/plan.out"; then echo "PASS plan 前端加 Go：照常守"
else echo "FAIL plan 前端加 Go：期望照常守，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git revert --no-edit "$fe_commit" >/dev/null; git push -q origin dev
mkdir -p panel/internal/x panel/frontend/src .github/workflows
plan_rc() { local rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?; echo "$rc"; }
only() { echo x >>"$1"; git add -A; git commit -q -m "$1"; git push -q origin dev; }
only docs/a.md; only .agents/skills/x/SKILL.md; only README.md; only panel/AGENTS.md
only panel/internal/x/x_test.go; only panel/frontend/src/a.test.ts; only .github/workflows/ci.yml
rc="$(plan_rc)"
if [ "$rc" = 3 ] && grep -q '只改了说明' "$W/plan.out"; then echo "PASS plan 只改说明与测试：退出码 3"
else echo "FAIL plan 只改说明与测试：期望退出码 3，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
only .github/workflows/release.yml
rc="$(plan_rc)"
if [ "$rc" = 0 ]; then echo "PASS plan 改了 release.yml：出 Release"
else echo "FAIL plan 改了 release.yml：期望退出码 0，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git push -q origin dev
only panel/deploy/RUNBOOK.md
rc="$(plan_rc)"
if [ "$rc" = 0 ] && tail -n 1 "$W/plan.out" | grep -q '^ship '; then echo "PASS plan 改了发布包里的 RUNBOOK：出 Release"
else echo "FAIL plan 改了 RUNBOOK：期望退出码 0 与 ship 行，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
exit "$FAILED"
