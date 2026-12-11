#!/usr/bin/env bash
# release.sh diff 最后一行「迁移升级：」的判定（用户 2026-12-08 定：带迁移的版本都不先问，只有不在事务里的迁移先问；
# 生产跳过了版本时逐版升，每一步都能只换程序回滚）。在一次性的 git 仓库与假 gh 上跑，不连 GitHub：
# 七个 Release，v(n) 的发布包写明回滚兼容检查验证过 v(n-1)（v7 没有结论）：
#   v2、v3 各一条迁移；v4 一条迁移且改了安装器（走 install）；v5 两条迁移；v6 一条 NO TRANSACTION 迁移；v7 一条迁移
# RELEASE_SH=<别的版本的 release.sh> 拿它对照跑（2026-12-08 之前的版本在 b、c、d、f 上红；2026-12-10 之前的在排队与守护期几条上红；2026-12-11 之前的在「别的标签还在出包」两条上红）。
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
  "run list") [ "\$(cat "$W/run-status" 2>/dev/null)" != fail ] || exit 1; cat "$W/run-status" 2>/dev/null || true ;;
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
# pdnd：只算改了节点端代码的提交；节点端的测试与说明不算
mkdir -p pdnd/node pdnd/tests
echo t >pdnd/node/x_test.go && echo t >pdnd/tests/a.txt && echo t >pdnd/README.md && git add -A
git commit -q -m 'pt

Amp-Thread-ID: T-00000000-0000-0000-0000-00000000000c'
echo t >pdnd/node/x.go && git add -A
git commit -q -m 'pn

Amp-Thread-ID: T-00000000-0000-0000-0000-00000000000d'
git tag v9
git push -q origin dev --tags
got="$(bash "$RS" threads v8 v9 2>&1 | tr '\n' ' ')"
if [ "$got" = "T-00000000-0000-0000-0000-00000000000d T-00000000-0000-0000-0000-00000000000c T-00000000-0000-0000-0000-00000000000b " ]; then echo "PASS threads：$got"
else echo "FAIL threads：期望「T-…0b、0c、0d」，实际「$got」"; FAILED=1; fi
got="$(bash "$RS" threads v8 v9 pdnd 2>&1 | tr '\n' ' ' || true)"
if [ "$got" = "T-00000000-0000-0000-0000-00000000000d " ]; then echo "PASS threads pdnd：$got"
else echo "FAIL threads pdnd：期望「T-…0d」，实际「$got」"; FAILED=1; fi
# 生产跳过的中间版本没有发布出来（release.yml 失败、没有包）：不能升它，跳到下一个发布了的
rm "$W/pkg/v2.tar.gz"
check g v1 v4 '迁移升级：按顺序先升 v3'
# 中间版 v3 升级失败、回滚了（prod-failed/）：不再「先升」它，按生产 v1 直接算（v4 走 install）
git tag prod-failed/v3 v3
check h v1 v4 '迁移升级：直接升，回滚要退迁移（走 install'
git tag -d prod-failed/v3 >/dev/null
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
if [ "$rc" = 0 ] && grep -q '守护期：短守' "$W/plan.out"; then echo "PASS plan 上一版在守护期：出下一版，改了清单外的 Go 短守"
else echo "FAIL plan 上一版在守护期：期望退出码 0 与短守，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
# 别的运行已推了标签 v10、release.yml 还在出包（Release 还没建出来，last_release 仍是 v9）：plan 与 ship 都排队，ship 什么都不推。
# 12-10 两次发版相隔 3 分钟就是漏了这种
# 标签日期放早：超过 15 分钟，「没有 run」不再算在路上，只剩 run 的状态说了算
GIT_COMMITTER_DATE='2020-01-01T00:00:00Z' git tag -a v10 -m v10 HEAD; git push -q origin v10
echo x >>panel/internal/x/a.go; git add -A; git commit -q -m go2; git push -q origin dev
echo in_progress >"$W/run-status"
rc="$(bash "$RS" plan >"$W/plan.out" 2>&1 && echo 0 || echo $?)"
if [ "$rc" = 4 ] && grep -q 'v10 还在出包' "$W/plan.out"; then echo "PASS plan 别的标签还在出包：排队"
else echo "FAIL plan 别的标签还在出包：期望退出码 4，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
main_before="$(git -C "$W/origin.git" rev-parse main)"
rc="$(bash "$RS" ship HEAD v2099.1.1 >"$W/plan.out" 2>&1 && echo 0 || echo $?)"
if [ "$rc" = 4 ] && [ "$(git -C "$W/origin.git" rev-parse main)" = "$main_before" ] && [ -z "$(git ls-remote --tags origin v2099.1.1)" ]; then
  echo "PASS ship 别的标签还在出包：排队、没推"
else echo "FAIL ship 别的标签还在出包：期望退出码 4 且不推，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
# 查 run 时 gh 出错：不能当成不忙放行，plan 与 ship 都报错（退出码 1），什么都不推
echo fail >"$W/run-status"
rc="$(bash "$RS" plan >"$W/plan.out" 2>&1 && echo 0 || echo $?)"
if [ "$rc" = 1 ] && grep -q '查不到 v10' "$W/plan.out"; then echo "PASS plan 查不到 run：报错不放行"
else echo "FAIL plan 查不到 run：期望退出码 1，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
rc="$(bash "$RS" ship HEAD v2099.1.1 >"$W/plan.out" 2>&1 && echo 0 || echo $?)"
if [ "$rc" = 1 ] && [ "$(git -C "$W/origin.git" rev-parse main)" = "$main_before" ] && [ -z "$(git ls-remote --tags origin v2099.1.1)" ]; then
  echo "PASS ship 查不到 run：报错、没推"
else echo "FAIL ship 查不到 run：期望退出码 1 且不推，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
# 那次 release.yml 失败了（跑完、没建出 Release）：不再挡后面的版本
echo completed >"$W/run-status"
rc="$(bash "$RS" plan >"$W/plan.out" 2>&1 && echo 0 || echo $?)"
if [ "$rc" = 0 ]; then echo "PASS plan 别的标签出包失败：照常出"
else echo "FAIL plan 别的标签出包失败：期望退出码 0，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
rm -f "$W/run-status"; git tag -d v10 >/dev/null; git push -q origin :refs/tags/v10
git revert --no-edit HEAD >/dev/null; git revert --no-edit HEAD~2 >/dev/null; git push -q origin dev
# 只改前端页面：不守；前端加 release.yml：满守；前端加清单外的 Go：短守
mkdir -p panel/frontend/src; echo x >>panel/frontend/src/a.tsx; git add -A; git commit -q -m fe; git push -q origin dev
fe_commit="$(git rev-parse HEAD)"
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '守护期：不守' "$W/plan.out"; then echo "PASS plan 只改前端：不守"
else echo "FAIL plan 只改前端：期望退出码 0 与不守，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
mkdir -p .github/workflows; echo x >>.github/workflows/release.yml; git add -A; git commit -q -m fe-rel; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '守护期：满守' "$W/plan.out" && grep -q '  - .github/workflows/release.yml' "$W/plan.out"; then echo "PASS plan 前端加 release.yml：满守"
else echo "FAIL plan 前端加 release.yml：期望满守并列出 release.yml，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git push -q origin dev
mkdir -p panel/internal/x; echo x >>panel/internal/x/b.go; git add -A; git commit -q -m fe-go; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '守护期：短守' "$W/plan.out"; then echo "PASS plan 前端加清单外的 Go：短守"
else echo "FAIL plan 前端加清单外的 Go：期望短守，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git revert --no-edit "$fe_commit" >/dev/null; git push -q origin dev
# 守护期分档按路径清单（用户 2026-12-11 定）：每个用例在干净的 v9 之后改几个文件，看档位与列出的命中路径。
# 期望列出的那一行按整行比对；钱的模块下只改测试不算命中
tier() { # <用例> <期望档位> <期望列出的一行，空则不查> <文件…>
  local name="$1" want="$2" line="$3" f got; shift 3
  for f in "$@"; do mkdir -p "$(dirname "$f")"; echo x >>"$f"; done
  git add -A; git commit -q -m "$name"; git push -q origin dev
  bash "$RS" plan >"$W/plan.out" 2>&1 || true
  got="$(grep '^守护期：' "$W/plan.out" || true)"
  if [[ "$got" == "守护期：${want}"* ]] && { [ -z "$line" ] || grep -qxF -- "  - $line" "$W/plan.out"; }; then echo "PASS 守护期 $name：$want"
  else echo "FAIL 守护期 $name：期望「$want」与「$line」，实际「$got」：$(sed -n '/^守护期：/,$p' "$W/plan.out" | head -n 4 | paste -sd'|')"; FAILED=1; fi
  git revert --no-edit HEAD >/dev/null; git push -q origin dev
}
tier 钱的模块 满守 panel/internal/module/payment/service/a.go panel/internal/module/payment/service/a.go panel/frontend/src/b.tsx
tier 认证模块整个算 满守 panel/internal/module/identity/service/ops_access.go panel/internal/module/identity/service/ops_access.go
tier 迁移 满守 panel/db/migrations/00009_h.sql panel/db/migrations/00009_h.sql
tier 节点端 满守 pdnd/kernel/a.go pdnd/kernel/a.go
tier 库底座 满守 panel/internal/pkg/tx/tx.go panel/internal/pkg/tx/tx.go
tier 依赖升级 满守 panel/go.sum panel/go.sum
tier 走install 满守 '走 install' panel/deploy/install-lib.sh
tier 没归档的模块 满守 'panel/internal/module/wallet/（没归进 release.sh 的守护期清单，按满守算）' panel/internal/module/wallet/service/a.go
tier 钱模块里只改测试 短守 panel/internal/module/subscription/service/a.go panel/internal/module/payment/service/a_test.go panel/internal/module/subscription/service/a.go
tier 短守模块加清单外的pkg 短守 panel/internal/pkg/httpx/mw.go panel/internal/module/clientlog/service/a.go panel/internal/pkg/httpx/mw.go panel/frontend/src/c.tsx
tier 只改升级脚本 短守 panel/deploy/upgrade.sh panel/deploy/upgrade.sh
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
