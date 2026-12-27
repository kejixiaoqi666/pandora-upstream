#!/usr/bin/env bash
# release.sh diff 最后一行「迁移升级：」的判定（用户 2026-12-08 定：带迁移的版本都不先问，只有不在事务里的迁移先问；
# 生产跳过了版本时逐版升，每一步都能只换程序回滚）。在一次性的 git 仓库与假 gh 上跑，不连 GitHub：
# 七个 Release，v(n) 的发布包写明回滚兼容检查验证过 v(n-1)（v7 没有结论）：
#   v2、v3 各一条迁移；v4 一条迁移且改了安装器（走 install）；v5 两条迁移；v6 一条 NO TRANSACTION 迁移；v7 一条迁移
# RELEASE_SH=<别的版本的 release.sh> 拿它对照跑（2026-12-08 之前的版本在 b、c、d、f 上红；2026-12-10 之前的在排队与守护期几条上红；2026-12-24「一次只有一版在路上」之前的在文件末尾 W2 那一套与「没打标签的提交不算」上红；改成自动发版之前的在 night、quiet、handoff、夜里 plan、ship 同时到上红；2026-12-18 之前的在夜里 plan、handoff 上红；2026-12-21 之前的在 i、g1、handoff 礼品卡闸上红）。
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
# $W/flip 是一段脚本：答完下一次状态查询（Release、出包的 run）之后执行一次，冒充两次查询之间状态变了
trap '[ ! -f "$W/flip" ] || case "\$1 \$2" in "release view" | "run list" | "api repos/test/pandora/releases"*) mv "$W/flip" "$W/flip.run"; . "$W/flip.run" ;; esac' EXIT
case "\$1 \$2" in
  "repo view") echo test/pandora ;;
  "release download") t="\$3"; [ -f "$W/pkg/\$t.tar.gz" ] || exit 1; d=""; while [ \$# -gt 0 ]; do [ "\$1" != -D ] || d="\$2"; shift; done
    cp "$W/pkg/\$t.tar.gz" "\$d/pandora-panel_\${t}_linux_amd64.tar.gz" ;;
  "release view") [ -f "$W/pkg/\$3.tar.gz" ] && echo 1 ;;
  # GH_DOWN 冒充连不上
  "api repos/test/pandora/releases"*) [ -z "\${GH_DOWN:-}" ] || { echo 'error connecting to api.github.com' >&2; exit 1; }
    cat "$W/last-release" ;;
  "api repos/test/pandora/actions/runs/80/artifacts"*) cat "$W/artifacts" ;;
  "api repos/test/pandora/actions/runs"*) git -C "$W/origin.git" rev-parse dev; echo "\${QUEUE_HEAD:-}" ;;
  "run list")
    if [[ \$* != *--branch* ]]; then
      cat "$W/recent" 2>/dev/null || echo '[]'; exit 0
    fi
    [[ ! -f "$W/recent" ]] || exit 0
    [[ "\$*" != *databaseId* ]] || { echo "1 https://example.test/runs/1"; exit 0; }
    [ "\$(cat "$W/run-status" 2>/dev/null)" != fail ] || exit 1; cat "$W/run-status" 2>/dev/null || true ;;
  *) echo "假 gh 不认识：\$*" >&2; exit 9 ;;
esac
EOF
chmod 0755 "$W/bin/gh"
# 钟点固定在北京时间中午，夜里的用例自己改（release.sh 的 PANDORA_RELEASE_BJ_TIME）
export PANDORA_RELEASE_BJ_TIME=12:00
export PATH="$W/bin:$PATH" GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test

git init -q --bare "$W/origin.git"
git init -q -b dev "$W/repo"
cd "$W/repo"
git remote add origin "$W/origin.git"
mig() { mkdir -p panel/db/migrations; printf -- '%s-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 1;\n' "${2:-}" >"panel/db/migrations/$1.sql"; }
# 程序摘要用版本号的 sha256 冒充；恢复程序（礼品卡闸要的 PANDORA_RECOVERY_SHA256）缺省是回滚兼容检查验证的那一版的程序，
# 与 release.yml 一样两者同出于预测基准
bin() { printf '%s' "$1" | sha256sum | cut -c1-64; }
release() { # <版本> <回滚兼容检查验证过的版本> [<恢复程序的版本>]
  local rec="${3-$2}"
  git add -A; git commit -q -m "$1"; git tag "$1"
  mkdir -p "$W/p/pandora-panel_$1_linux_amd64/deploy"
  printf 'PANDORA_RECOVERY_SHA256=%s\nPANDORA_RELEASE_VERSION=%s\nPANDORA_BINARY_SHA256=%s\nPANDORA_ROLLBACK_SWAP_FROM=%s\n' \
    "${rec:+$(bin "$rec")}" "$1" "$(bin "$1")" "$2" >"$W/p/pandora-panel_$1_linux_amd64/deploy/release-artifact.env"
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
check e v5 v6 '迁移升级：不上线（00007_f.sql 不在一个事务里'
check f v6 v7 '迁移升级：直接升，回滚要退迁移（回滚兼容检查没过'
# 已发布的 00007_f 不改，后来的提交在 panel/db/NOTX-VERIFIED 补登记（12-12 定：不要求改历史迁移）：那一版起照常升；登记的 sha256 对不上（等于没验证这一份）照样不上线。在旁支上做，不动 dev
git checkout -q -b notx v6
printf '00007_f.sql %s TestNotx\n' "$(sha256sum panel/db/migrations/00007_f.sql | awk '{print $1}')" >panel/db/NOTX-VERIFIED
release v6b v5
printf '00007_f.sql %s TestNotx\n' 0000000000000000000000000000000000000000000000000000000000000000 >panel/db/NOTX-VERIFIED
release v6c v5
git checkout -q dev
check e2 v5 v6b '迁移升级：直接升，只换程序回滚'
check e3 v5 v6c '迁移升级：不上线（00007_f.sql'
# 生产跳过了好几版时，先升「从生产过去回滚只换程序」的最新一版（发版流水线合并第 2 步，2026-12-19），不再总是紧挨着生产那一个；
# 还要过礼品卡闸：恢复程序是生产的程序（12-21）。vs1、vs2 没有迁移，vs3 带迁移、只验证过 vs2，vs2 的恢复程序是 vs1 的。
# 生产 v1 → vs3 先升 vs1（vs2 直接升会被礼品卡闸拒绝），vs1 → vs3 先升 vs2
git checkout -q -b skip v1
echo 1 >s.txt; release vs1 v1
echo 2 >s.txt; release vs2 vs1
mig 00002_s; release vs3 vs2
git checkout -q dev
check i v1 vs3 '迁移升级：按顺序先升 vs1'
check i2 vs1 vs3 '迁移升级：按顺序先升 vs2'
# 失败标签要是附注标签（建立时间是此刻，和真的一样晚于 vs2 出包）：轻量标签的时间是 vs1 那个提交的时间，vs2 的提交
# 和它不在同一秒时就成了「失败之后才出的包」、被当成修好了的，这条用例跟着秒数偶发变红（2026-12-25 在跑得慢的机器上撞到）
git tag -a -m rollback prod-failed/vs1 vs1
check j v1 vs3 '迁移升级：直接升，回滚要退迁移'
git tag -d prod-failed/vs1 vs1 vs2 vs3 >/dev/null; git branch -q -D skip; rm "$W/pkg"/vs*.tar.gz
# 12-21 生产：1102 在跑，1243、1333 相继发布、中间没有新迁移，1333 的恢复程序与回滚基准都是 1243 的。直接交 1333
# 被面板机的礼品卡闸拒绝（结局 refused），要先升 1243；1243 的恢复程序就是生产的，直接升
git checkout -q -b gift v1
echo 1 >g.txt; release vg1102 v1
echo 2 >g.txt; release vg1243 vg1102
echo 3 >g.txt; release vg1333 vg1243
git checkout -q dev
check g1 vg1102 vg1333 '迁移升级：按顺序先升 vg1243'
check g2 vg1102 vg1243 '部署：'
check g3 vg1243 vg1333 '部署：'
# 交接同一判据：生产 vg1102、最新 vg1333 → 交 vg1243
git tag prod/vg1102 vg1102; git push -q origin gift --tags; echo vg1333 >"$W/last-release"
rc=0; HANDOFF_BY='auto-release test' bash "$RS" handoff >"$W/h.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -qx "handoff vg1243 $(git rev-parse vg1243)" "$W/h.out"; then echo "PASS handoff 礼品卡闸：先交 vg1243"
else echo "FAIL handoff 礼品卡闸：期望交 vg1243，实际 $rc：$(tail -n 1 "$W/h.out")"; FAILED=1; fi
for t in prod/vg1102 vg1102 vg1243 vg1333; do git push -q origin ":refs/tags/$t"; git tag -d "$t" >/dev/null; done
git push -q origin :gift; git branch -q -D gift; rm "$W/pkg"/vg*.tar.gz "$W/last-release"
# 带迁移、验证的正是生产那一版的中间版优先于更早的无迁移版本：vt1 无迁移，vt2 带迁移验证 v1，vt3 带迁移验证 vt2
git checkout -q -b skip v1
echo 1 >t.txt; release vt1 v1
mig 00002_t; release vt2 v1
mig 00003_t; release vt3 vt2
git checkout -q dev
check k v1 vt3 '迁移升级：按顺序先升 vt2'
git tag -d vt1 vt2 vt3 >/dev/null; git branch -q -D skip; rm "$W/pkg"/vt*.tar.gz
# 中间版含一个它出包之后才失败、没修的版本（vf3 含 vf2，标签早于 prod-failed/vf2）：不先升它，也不退回它
git checkout -q -b skip v1
echo 2 >f.txt; release vf2 v1
echo 3 >f.txt; release vf3 vf2
mig 00002_f; release vf4 vf3
git checkout -q dev
GIT_COMMITTER_DATE=2099-01-01T00:00:00Z git tag -a prod-failed/vf2 -m rollback vf2
check l v1 vf4 '迁移升级：直接升，回滚要退迁移'
git tag -d prod-failed/vf2 vf2 vf3 vf4 >/dev/null; git branch -q -D skip; rm "$W/pkg"/vf*.tar.gz
# 面板不分白天夜里（xiaobai 2026-12-18 定），夜里只剩不推顺利上线
q="$(PANDORA_RELEASE_BJ_TIME=23:10 bash "$RS" quiet)"; q2="$(PANDORA_RELEASE_BJ_TIME=22:50 bash "$RS" quiet)"
if [[ "$q" == 通知：夜里* && "$q2" == 通知：白天* ]]; then echo "PASS quiet：23:00 起不推顺利上线"; else echo "FAIL quiet：$q / $q2"; FAILED=1; fi
# handoff：把最新的 Release 交给升级。生产 v1、最新 v3：v3 只验证过 v2，按顺序先交 v2；签了认领后再跑一次等它（4）
git tag prod/v1 v1; git push -q origin prod/v1
echo v3 >"$W/last-release"
handoff() { # <用例> <钟点> <期望退出码> <期望输出里有的一行（grep）>
  local rc=0
  PANDORA_RELEASE_BJ_TIME="$2" HANDOFF_BY='auto-release test' bash "$RS" handoff >"$W/h.out" 2>&1 || rc=$?
  if [ "$rc" = "$3" ] && grep -q -- "$4" "$W/h.out"; then echo "PASS handoff $1：退出码 $rc"
  else echo "FAIL handoff $1：期望 $3 与「$4」，实际 $rc：$(tail -n 2 "$W/h.out" | paste -sd'|')"; FAILED=1; fi
}
handoff 先交中间版 12:00 0 "^handoff v2 $(git rev-parse v2)$"
# 交接不再推 prod-start/（撤 prod-start/ 第二段，2026-12-19）：认领没签上就再交一次，签上了就等它
[ -z "$(git ls-remote --tags origin prod-start/v2)" ] || { echo "FAIL handoff：又推了 prod-start/v2"; FAILED=1; }
handoff 没签上认领再交一次 12:00 0 "^handoff v2 $(git rev-parse v2)$"
git tag -a prod-claim/v2-1 -m 'panel-pull-v1 test' v2; git push -q origin prod-claim/v2-1
handoff 签了认领就等 12:00 4 '还在升级'
grep -q '^重交' "$W/h.out" && { echo "FAIL handoff 签了认领就等：打印了重交"; FAILED=1; }
git tag prod-guard/v2 v2; git push -q origin prod-guard/v2
handoff 守护期也等 12:00 4 '还在升级'
git tag prod/v2 v2; git push -q origin prod/v2
handoff 交最新的 23:30 0 '^handoff v3 '
git tag prod-guard/v3 v3; git push -q origin prod-guard/v3
handoff 已有结果不交 12:00 3 '已有结果标签'
# 最新 v4 走 install：夜里照样交（2026-12-18 起不分白天夜里）。v3 已标记部署完成，后台随后回滚：新交接必须重算实际生产基准
git tag prod/v3 v3; git push -q origin prod/v3; echo v4 >"$W/last-release"
GIT_COMMITTER_DATE=2020-01-01T00:00:00Z git tag -a prod-failed/v3 -m rollback v3; git push -q origin prod-failed/v3
handoff 夜里走install也交 23:30 0 '^handoff v4 '
grep -q '升级生产：v2 → v4' "$W/h.out" || { echo 'FAIL handoff：误用已回滚的生产版本'; FAILED=1; }
git tag -d prod-failed/v3 >/dev/null; git push -q origin :refs/tags/prod-failed/v3
# 交出去的记录只有签名认领 prod-claim/：同样等它，不再交一次
[ -z "$(git ls-remote --tags origin prod-start/v4)" ] || { echo "FAIL handoff：又推了 prod-start/v4"; FAILED=1; }
git tag -a prod-claim/v4-1 -m 'panel-pull-v1 test' v4; git push -q origin prod-claim/v4-1
handoff 只有认领也等 12:00 4 '还在升级'
[ -z "$(git ls-remote --tags origin prod-start/v4)" ] || { echo "FAIL handoff 只有认领：又打了 prod-start/v4"; FAILED=1; }
git tag -d prod-claim/v4-1 >/dev/null; git push -q origin :refs/tags/prod-claim/v4-1
# 旧标签兼容（第三段删）：自动发版推过 prod-start/、没签认领的重交；人在运维线程里手动交的（说明不是 auto-release）等它，不重交
git tag -a prod-start/v4 -m '已交给升级：auto-release test' v4; git push -q origin prod-start/v4
handoff 旧的自动交接重交 12:00 4 "^重交：v4 $(git rev-parse v4)$"
git tag -d prod-start/v4 >/dev/null; git push -q origin :refs/tags/prod-start/v4
git tag -a prod-start/v4 -m '已交给升级：T-00000000-0000-0000-0000-000000000001' v4; git push -q origin prod-start/v4
handoff 手动升的不重交 12:00 4 '还在升级'
grep -q '^重交' "$W/h.out" && { echo "FAIL handoff 手动升的不重交：打印了重交"; FAILED=1; }
# 上一次 v5 升级失败，v6 是 v5 守护期里出的包（含它、没修）：打 prod-failed/v6，不交
git tag prod/v4 v4; git tag prod-failed/v5 v5; git push -q origin prod/v4 prod-failed/v5
GIT_COMMITTER_DATE='2020-01-01T00:00:00Z' git tag -f -a v6 -m v6 v6 >/dev/null; git push -q -f origin v6
echo v6 >"$W/last-release"
handoff 含没修的失败版 12:00 3 '不交'
[ -n "$(git ls-remote --tags origin prod-failed/v6)" ] || { echo "FAIL handoff：没打 prod-failed/v6"; FAILED=1; }
# 发布冻结 2026-12-19 撤掉：远端留着的旧 freeze/ 标签（没有 unfreeze/）不再拦交接，出事的版本只由 prod-failed/ 挡
echo v7 >"$W/last-release"
git tag -a freeze/v4-id1 -m paused v4; git push -q origin freeze/v4-id1
rc=0; PANDORA_RELEASE_BJ_TIME=12:00 HANDOFF_BY='auto-release test' bash "$RS" handoff >"$W/h.out" 2>&1 || rc=$?
if grep -q '发布冻结' "$W/h.out"; then echo "FAIL handoff 旧 freeze/ 标签仍拦：$(tail -n 1 "$W/h.out")"; FAILED=1; else echo "PASS handoff 旧 freeze/ 标签不再拦"; fi
# 冻结撤掉后只靠 prod-failed/ 挡：v5 失败之后最近的结果标签是别的版本的 prod/（v3），失败前出的、含 v5 的 v7
# 照样不能认领、不交（只看最近一个结果标签会漏，12-19 审查）
for t in prod-failed/v6 prod-failed/v7; do git push -q origin ":refs/tags/$t" 2>/dev/null || true; git tag -d "$t" >/dev/null 2>&1 || true; done
GIT_COMMITTER_DATE=2099-01-01T00:00:00Z git tag -f -a prod-failed/v5 -m rollback v5 >/dev/null
GIT_COMMITTER_DATE=2099-06-01T00:00:00Z git tag -f -a prod/v3 -m ok v3 >/dev/null
git push -q -f origin prod-failed/v5 prod/v3
rc=0; bash "$RS" claim v7 T-00000000-0000-0000-0000-00000000000e >"$W/c.out" 2>&1 || rc=$?
if [ "$rc" = 3 ] && grep -q '不认领' "$W/c.out"; then echo "PASS claim 含没修的失败版不认领"; else echo "FAIL claim 含没修的失败版：$rc $(tail -n 1 "$W/c.out")"; FAILED=1; fi
handoff 最近结果不是失败也挡 12:00 3 '不交'
# 收拾：删掉这几个用例打的 prod* 标签
for t in $(git ls-remote --tags origin 'prod*' 'freeze/*' 'unfreeze/*' | awk '{print $2}' | grep -v '\^{}$'); do git push -q origin ":$t"; done
git tag -l 'prod*' 'freeze/*' 'unfreeze/*' | xargs -r git tag -d >/dev/null
# 带没登记的不在事务里迁移的版本（迁移升级：不上线）：交接不签认领，直接打 prod-failed/（之前照样交，面板机出计划退 9
# 后中断、不写结果，认领过期，30 分钟后 release-watch 才报 stuck）
git tag prod/v5 v5; git push -q origin prod/v5; echo v6 >"$W/last-release"
handoff 不上线的不交 12:00 3 '不上线'
grep -q '^handoff ' "$W/h.out" && { echo "FAIL handoff 不上线的不交：仍打印了 handoff"; FAILED=1; }
[ -n "$(git ls-remote --tags origin prod-failed/v6)" ] || { echo "FAIL handoff 不上线的不交：没打 prod-failed/v6"; FAILED=1; }
for t in $(git ls-remote --tags origin 'prod*' | awk '{print $2}' | grep -v '\^{}$'); do git push -q origin ":$t"; done
git tag -l 'prod*' | xargs -r git tag -d >/dev/null
# predicted-base（发版流水线合并第 1 步，2026-12-19）：回滚兼容检查对 <提交> 之前最新一个已发布、不含没修的失败版的 Release 验证
pb() { # <用例> <提交> <期望>
  local got; got="$(bash "$RS" predicted-base "$2" 2>&1)" || got="退出码 $?：$got"
  if [ "$got" = "$3" ]; then echo "PASS predicted-base $1：$got"; else echo "FAIL predicted-base $1：期望 $3，实际 $got"; FAILED=1; fi
}
pb 没有生产版 v5 ''
git tag prod/v2 v2
pb 在途那一版已发布 v5 v4
pb 生产就是前一版 v3 v2
mv "$W/pkg/v4.tar.gz" "$W/v4.held"
pb 在途那一版还没发布 v5 v3
# --pending（dev 预验证）：还没发布、release.yml 正在出包的算基准；出包跑完了还没发布（失败、取消）的不算
echo in_progress >"$W/run-status"
got="$(bash "$RS" predicted-base v5 --pending 2>&1)" || got="退出码 $?"
[ "$got" = v4 ] && echo 'PASS predicted-base --pending 正在出包的算' || { echo "FAIL predicted-base --pending 正在出包：$got"; FAILED=1; }
echo completed >"$W/run-status"
got="$(bash "$RS" predicted-base v5 --pending 2>&1)" || got="退出码 $?"
[ "$got" = v3 ] && echo 'PASS predicted-base --pending 出包跑完没发布的不算' || { echo "FAIL predicted-base --pending 出包跑完：$got"; FAILED=1; }
rm -f "$W/run-status"
# 还没打标签的提交不当基准，它的 dev 候选构建成功、产物齐全也不算（2026-12-24 起一次只有一版在路上：没打标签的提交多半并进
# 后面的版本、不单独出包。12-19 到 12-24 按候选预测它，连推时一版接一版对错基准、整套重跑）。下面的候选脚本与产物就是
# 旧做法认的那一套：v4 之后的 u1 候选号 v4.5、run 80、两个架构的产物都在
git checkout -q -b untagged v4
echo u >panel/u.go; git add -A; git commit -q -m u1; u1=$(git rev-parse HEAD)
git commit -q --allow-empty -m u2
mkdir -p .github/scripts
printf '[[ $1 == %s ]] || exit 1; [[ $2 == plan ]] && echo v4.5 || { [[ $2 == v4.5 ]] && echo 80; }\n' "$u1" >.github/scripts/panel-candidate.sh
echo '{"artifacts":[{"name":"candidate-1-amd64","expired":false},{"name":"candidate-1-arm64","expired":false}]}' >"$W/artifacts"
got="$(bash "$RS" predicted-base HEAD --pending 2>&1)" || got="退出码 $?"
[ "$got" = v3 ] && echo 'PASS predicted-base --pending 没打标签的提交不算，候选成功了也不算' || { echo "FAIL predicted-base --pending 没打标签的提交：$got"; FAILED=1; }
got="$(bash "$RS" predicted-base HEAD 2>&1)" || got="退出码 $?"
[ "$got" = v3 ] && echo 'PASS predicted-base 出包时不认没打标签的提交' || { echo "FAIL predicted-base 出包时没打标签的：$got"; FAILED=1; }
rm -f "$W/artifacts"
rm -rf .github; git checkout -q dev; git branch -q -D untagged
mv "$W/v4.held" "$W/pkg/v4.tar.gz"
git tag prod-failed/v4 v4
pb 在途那一版失败了 v5 v3
GIT_COMMITTER_DATE=2099-01-01T00:00:00Z git tag -f -a prod-failed/v3 -m rollback v3 >/dev/null
pb 失败前出的包也含它 v5 v2
git tag -d prod-failed/v4 >/dev/null
GIT_COMMITTER_DATE=2000-01-01T00:00:00Z git tag -f -a prod-failed/v3 -m rollback v3 >/dev/null
pb 失败后修好的包 v6 v5
git tag -d prod-failed/v3 >/dev/null
git tag -d prod/v2 >/dev/null
# claim：升级线程认领，第二个线程认领不到（4，打印先认领的线程）；接手带 --takeover 认领下一号；有结果标签就 3
claim() { # <用例> <期望退出码> <期望输出里有的一行（grep）> <claim 的参数…>
  local rc=0 name="$1" want="$2" pat="$3"; shift 3
  bash "$RS" claim "$@" >"$W/c.out" 2>&1 || rc=$?
  if [ "$rc" = "$want" ] && grep -q -- "$pat" "$W/c.out"; then echo "PASS claim $name：退出码 $rc"
  else echo "FAIL claim $name：期望 $want 与「$pat」，实际 $rc：$(tail -n 1 "$W/c.out")"; FAILED=1; fi
}
claim 第一个认领 0 '^claim prod-claim/v7-1 T-00000000-0000-0000-0000-00000000000a$' v7 T-00000000-0000-0000-0000-00000000000a
claim 别人已认领 4 'T-00000000-0000-0000-0000-00000000000a' v7 https://ampcode.com/threads/T-00000000-0000-0000-0000-00000000000b
claim 同线程再认领幂等 0 '^claim prod-claim/v7-1 T-00000000-0000-0000-0000-00000000000a$' v7 T-00000000-0000-0000-0000-00000000000a
# wait 2026-12-19 撤掉（守护期没了，等变更由面板机自己重试）：用法错；旧的 prod-wait/ 照样读，接手要等到恢复时刻加 30 分钟（第三段删）
rc=0; bash "$RS" wait v7 T-00000000-0000-0000-0000-00000000000a '守护期' '+2 hours' >"$W/c.out" 2>&1 || rc=$?
[ "$rc" != 0 ] && [ -z "$(git ls-remote --tags origin 'prod-wait/*')" ] && echo "PASS wait 已撤" || { echo "FAIL wait 已撤：$rc $(tail -n 1 "$W/c.out")"; FAILED=1; }
git tag -a prod-wait/v7-1 -m "等待：守护期

until=$(( $(date +%s) + 7200 ))
thread=T-00000000-0000-0000-0000-00000000000a" v7; git push -q origin prod-wait/v7-1
export HOST="$W/host"
mkdir -p "$HOST"/{run,var/lib/pandora-upgrade,opt/pandora}
cat >"$W/bin/ssh" <<'EOF'
#!/usr/bin/env bash
set -eo pipefail
[[ $1 == prod ]]; shift
sed "s|/var/lib/pandora-|$HOST/var/lib/pandora-|g;s|/run/pandora-|$HOST/run/pandora-|g;s|/opt/pandora/|$HOST/opt/pandora/|g" | bash -c "$*"
EOF
printf '%s\n' '#!/bin/bash' 'if [[ -e $HOST/active ]]; then echo running; fi' >"$W/bin/systemctl"
chmod +x "$W/bin/ssh" "$W/bin/systemctl"
export PANDORA_STOPPED_CLAIM=prod-claim/v7-1
claim 正常等待中不接手 4 '正常等待' v7 T-00000000-0000-0000-0000-00000000000b --takeover
git tag -d prod-wait/v7-1 >/dev/null; git push -q origin :refs/tags/prod-wait/v7-1
state=$HOST/var/lib/pandora-upgrade
echo PANDORA_RELEASE_VERSION=v7 >"$HOST/opt/pandora/release.env"
printf '%s\n' unit=pandora-upgrade-20261214T123456Z action=upgrade from=v6 to=v7 result=ok >"$state/result"
claim 成功只补结果 3 '只补结果' v7 T-00000000-0000-0000-0000-00000000000b --takeover
rm "$state/result"
echo PANDORA_RELEASE_VERSION=v6 >"$HOST/opt/pandora/release.env"
claim 状态未知 4 '未确认' v7 T-00000000-0000-0000-0000-00000000000b --takeover
printf '%s\n' unit=pandora-upgrade-20261214T123456Z action=upgrade from=v6 to=v7 result=refused >"$state/result"
(
  flock -n 8
  claim 持锁中 4 '未确认' v7 T-00000000-0000-0000-0000-00000000000b --takeover
  [[ $FAILED == 0 ]]
) 8>"$HOST/run/pandora-upgrade.lock"
for flag in "$HOST/active" "$state/journal" "$state/change-in-progress"; do
  touch "$flag"
  claim "拒绝接手 $flag" 4 '未确认' v7 T-00000000-0000-0000-0000-00000000000b --takeover
  rm "$flag"
done
git tag prod-guard/v7 v7; git push -q origin prod-guard/v7
claim 守护期里普通认领 3 '已有结果标签 prod-guard/v7' v7 T-00000000-0000-0000-0000-00000000000c
# 读到 -1 后另一执行者已抢到 -2，不能根据新的总数跳到 -3。
(
  git() {
    command git "$@"
    if [[ $* == 'tag -l prod-claim/v7-* --sort=-v:refname' ]]; then
      command git tag -a prod-claim/v7-2 -m '认领升级：T-00000000-0000-0000-0000-00000000000d' v7
    fi
  }
  export -f git
  if bash "$RS" claim v7 T-00000000-0000-0000-0000-00000000000b --takeover >"$W/race" 2>&1; then
    echo 'FAIL 旧认领跳号'; exit 1
  fi
  command git tag -d prod-claim/v7-2 >/dev/null
)
claim 接手 0 '^claim prod-claim/v7-2 T-00000000-0000-0000-0000-00000000000b$' v7 T-00000000-0000-0000-0000-00000000000b --takeover
claim 接手后照常规流程再认领 0 '^claim prod-claim/v7-2 T-00000000-0000-0000-0000-00000000000b$' v7 T-00000000-0000-0000-0000-00000000000b
claim 刚接手的不再接手 4 'T-00000000-0000-0000-0000-00000000000b' v7 T-00000000-0000-0000-0000-00000000000c --takeover
git tag prod/v7 v7; git push -q origin prod/v7
claim 已有结果 3 '已有结果标签 prod' v7 T-00000000-0000-0000-0000-00000000000c
claim 已有结果也不接手 3 '已有结果标签 prod/v7' v7 T-00000000-0000-0000-0000-00000000000d --takeover
for t in $(git ls-remote --tags origin 'prod*' 'freeze/*' 'unfreeze/*' | awk '{print $2}' | grep -v '\^{}$'); do git push -q origin ":$t"; done
git tag -l 'prod*' 'freeze/*' 'unfreeze/*' | xargs -r git tag -d >/dev/null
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
# 还没有部署记录（一个 prod/ 标签都没有）时不排队：v9 已发布、没有结果标签，照样出下一版。有部署记录时一次只有一版在路上，
# 见文件后面 W2 那一套
echo x >>panel/internal/x/a.go; git add -A; git commit -q -m go; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '部署：启动检查' "$W/plan.out"; then echo "PASS plan 还没有部署记录：不排队，改了清单外的 Go 统一启动检查"
else echo "FAIL plan 还没有部署记录：期望退出码 0 与统一启动检查，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
# 别的运行已推了标签 v10、release.yml 还在出包（Release 还没建出来，last_release 仍是 v9），之后没有新提交：退出码 4，
# 不给同一个提交再打号。查 run 时 gh 出错不能当成跑完了（退出码 1）；跑完了失败照旧报错
# 标签日期放早：超过 15 分钟，「没有 run」不再算在路上，只剩 run 的状态说了算
GIT_COMMITTER_DATE='2020-01-01T00:00:00Z' git tag -a v10 -m v10 HEAD; git push -q origin v10
for st in in_progress:4:'v10，还在出包' fail:1:'查不到 v10' completed:1:'已打过标签 v10'; do
  IFS=: read -r s want msg <<<"$st"
  echo "$s" >"$W/run-status"
  rc="$(bash "$RS" plan >"$W/plan.out" 2>&1 && echo 0 || echo $?)"
  if [ "$rc" = "$want" ] && grep -q "$msg" "$W/plan.out"; then echo "PASS plan 只有在出包的 v10（$s）：退出码 $want"
  else echo "FAIL plan 只有在出包的 v10（$s）：期望退出码 $want「$msg」，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
done
rm -f "$W/run-status"; git tag -d v10 >/dev/null; git push -q origin :refs/tags/v10
# 标签打在候选提交上、之后只推了说明的尾提交（main 的绿头是尾提交，见下面 tag_commit）：那一版还在出包时同样已排队，
# 不给同一份发布内容再打一个号；查不到不当成跑完了
go_commit="$(git rev-parse HEAD)"
GIT_COMMITTER_DATE='2020-01-01T00:00:00Z' git tag -a v10 -m v10 HEAD; git push -q origin v10
echo note >docs/after-tag.md; git add docs/after-tag.md; git commit -q -m docs-tail; git push -q origin dev
for st in in_progress:4:'v10，还在出包' fail:1:'查不到 v10'; do
  IFS=: read -r s want msg <<<"$st"
  echo "$s" >"$W/run-status"
  rc="$(bash "$RS" plan >"$W/plan.out" 2>&1 && echo 0 || echo $?)"
  if [ "$rc" = "$want" ] && grep -q "$msg" "$W/plan.out"; then echo "PASS plan 在出包的 v10 之后只有说明尾提交（$s）：退出码 $want"
  else echo "FAIL plan 在出包的 v10 之后只有说明尾提交（$s）：期望退出码 $want「$msg」，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
done
# 那一版出包失败了（跑完、没有 Release）。ship 那时已把 main 推到这个绿头：之后没有新提交就和标签打在绿头上时一样停下等人修，
# 不换个号把同一份内容自动重发一遍；之后又推了尾提交（多半是修 CI 的）照旧给它取新号重发
echo completed >"$W/run-status"
main_was="$(git -C "$W/origin.git" rev-parse main)"; git push -q origin dev:main
rc="$(bash "$RS" plan >"$W/plan.out" 2>&1 && echo 0 || echo $?)"
if [ "$rc" = 1 ] && grep -q '已打过标签 v10' "$W/plan.out"; then echo 'PASS plan 出包失败的 v10 之后没有新提交：不自动换号重发'
else echo "FAIL plan 出包失败的 v10 之后没有新提交：期望退出码 1「已打过标签 v10」，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
# 新号也不打回已经打过标签的那个提交：v10 是在它身上取的新号（那时它是绿头、main 只到它，候选还没编完）；现在它的
# 候选有了、号比 v10 新，照样不用，标签打在尾提交上
git push -q -f origin "$go_commit:main"
echo fix >docs/after-fail.md; git add docs/after-fail.md; git commit -q -m docs-fix; git push -q origin dev
printf '[[ $1 == %q ]] || exit 1\ncase $2 in plan) echo v11 ;; v11) echo 80 ;; *) exit 1 ;; esac\n' "$go_commit" >.github/scripts/panel-candidate.sh
rc="$(bash "$RS" plan >"$W/plan.out" 2>&1 && echo 0 || echo $?)"
if [ "$rc" = 0 ] && tail -n 1 "$W/plan.out" | grep -Eq "^ship $(git rev-parse HEAD) v20[0-9]{2}\."; then echo 'PASS plan 出包失败的 v10 之后又推了尾提交：取新号重发，不打回已有标签的提交'
else echo "FAIL plan 出包失败的 v10 之后又推了尾提交：期望退出码 0 与取新号的 ship 行，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
rm .github/scripts/panel-candidate.sh
git push -q -f origin "$main_was:main"
rm -f "$W/run-status"; git tag -d v10 >/dev/null; git push -q origin :refs/tags/v10
git revert --no-edit "$go_commit" >/dev/null; git push -q origin dev
# 只改前端页面：统一启动检查；前端加 release.yml：统一启动检查；前端加清单外的 Go：统一启动检查
mkdir -p panel/frontend/src; echo x >>panel/frontend/src/a.tsx; git add -A; git commit -q -m fe; git push -q origin dev
fe_commit="$(git rev-parse HEAD)"
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '部署：启动检查' "$W/plan.out"; then echo "PASS plan 只改前端：统一启动检查"
else echo "FAIL plan 只改前端：期望退出码 0 与统一启动检查，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
# 上版排队时已编完前端，随后又推了不出 Release 的尾提交（说明、CI、测试）。标签打在编过候选的那个提交上、用它的候选号
# （出包直接用候选，不重编），main 照样跟到最新的绿提交，尾提交里 main 要用的工作流不落下（2026-12-25：12-25 连发的 8 版里
# 5 版的标签打在没编过候选的尾提交上，出包各重编 2 到 3 分钟；之前只有 docs 与根目录的 .md 尾提交留给下一版）。
# plan 最后一行的提交是 main 要快进到的绿头，标签打在哪由 ship 按「提交、版本」再算（见后面 ship 的用例）
export QUEUE_HEAD=$fe_commit
printf '[[ $1 == "$QUEUE_HEAD" ]] || exit 1\ncase $2 in plan) echo v2020.1.1 ;; v2020.1.1) echo 80 ;; *) exit 1 ;; esac\n' >.github/scripts/panel-candidate.sh
tail_plan() { # <用例> <期望的版本，new 是取新号>
  local last
  bash "$RS" plan >"$W/plan.out" 2>&1 || true
  last="$(tail -n 1 "$W/plan.out")"
  if [ "$2" = new ]; then
    [[ $last == "ship $(git rev-parse HEAD) v"* && $last != *' v2020.1.1' ]] && grep -q "^提交：$(git rev-parse --short=9 HEAD) " "$W/plan.out"
  else
    [ "$last" = "ship $(git rev-parse HEAD) $2" ] && grep -q "^提交：${fe_commit:0:9} " "$W/plan.out"
  fi && echo "PASS plan $1" || { echo "FAIL plan $1：$(grep '^提交：' "$W/plan.out" | head -n 1)｜$last"; FAILED=1; }
}
echo note >docs/queue.md; git add docs/queue.md; git commit -qm docs; git push -q origin dev
tail_plan '说明尾提交：标签打在编过候选的前端提交上，main 跟到绿头' v2020.1.1
# main 已经越过候选提交（上一版失败的标签打在它之后的尾提交上，main 跟到了那里）：标签不往回打，取新号打在绿头上，
# 标签提交和版本号一样只往前走
main_was="$(git -C "$W/origin.git" rev-parse main)"; git push -q origin dev:main
tail_plan 'main 已越过候选提交：标签不往回打，取新号' new
git push -q -f origin "$main_was:main"
# 指定提交也不换：给了哪个提交就发哪个，它没有候选就取新号
if bash "$RS" plan HEAD | tail -n 1 | grep -q "^ship $(git rev-parse HEAD) v" && ! bash "$RS" plan HEAD | tail -n 1 | grep -q ' v2020.1.1$'; then
  echo 'PASS plan 指定提交：不换成更早的候选提交'
else echo "FAIL plan 指定提交：$(bash "$RS" plan HEAD 2>&1 | tail -n 1)"; FAILED=1; fi
printf 'if [[ $1 == "$QUEUE_HEAD" ]]; then echo "::error::候选红了"; exit 1; fi\n' >.github/scripts/release-gate.sh
tail_plan '候选提交过不了绿灯闸：标签打在绿头上，取新号' new
git restore .github/scripts/release-gate.sh
mkdir -p .github/workflows; echo ci >.github/workflows/check.yml; git add .github/workflows/check.yml; git commit -qm ci; git push -q origin dev
tail_plan '尾提交改了 CI：标签仍打在候选提交上，工作流随 main 上去' v2020.1.1
mkdir -p panel/internal/x; echo t >panel/internal/x/tail_test.go; git add panel/internal/x/tail_test.go; git commit -qm test; git push -q origin dev
tail_plan '尾提交只改测试：标签仍打在候选提交上' v2020.1.1
# 时序倒置（候选号不比最新标签大）就取新号完整重编；新号取最新标签加 1 秒、不取此刻：取此刻的话，比它早推的提交候选号
# 都比它小，后面一版接一版倒置、每版都重编（12-24 连推时 1798115941、1798116106 都比下一个提交的候选号大）
git tag v2020.1.1579046400 v1
QUEUE_HEAD=$(git rev-parse HEAD); printf '[[ $1 == "$QUEUE_HEAD" ]] || exit 1\necho "$CAND"\n' >.github/scripts/panel-candidate.sh
if CAND=v2020.1.1579046000 bash "$RS" plan | grep -qx "ship $QUEUE_HEAD v2020.1.1579046401"; then echo 'PASS plan 时序倒置取最新标签加 1 秒'
else echo "FAIL plan 时序倒置：$(CAND=v2020.1.1579046000 bash "$RS" plan 2>&1 | tail -1)"; FAILED=1; fi
if CAND=v2020.1.1579046402 bash "$RS" plan | grep -qx "ship $QUEUE_HEAD v2020.1.1579046402"; then echo 'PASS plan 候选号比最新标签大照样复用'
else echo "FAIL plan 候选号比最新标签大：$(CAND=v2020.1.1579046402 bash "$RS" plan 2>&1 | tail -1)"; FAILED=1; fi
# plan 之后别的发版先推了更大的号：ship 不推比它小的号（退出码 4，重跑 plan），main 不动
main_before=$(git -C "$W/origin.git" rev-parse main)
rc=0; bash "$RS" ship HEAD v2020.1.1579046300 >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 4 ] && grep -q 不比已有 "$W/plan.out" && [ "$(git -C "$W/origin.git" rev-parse main)" = "$main_before" ] && [ -z "$(git ls-remote --tags origin v2020.1.1579046300)" ]; then
  echo 'PASS ship 版本号比已有标签小：不推'
else echo "FAIL ship 版本号比已有标签小：退出码 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
git tag -d v2020.1.1579046400 >/dev/null
# plan 排除了的候选提交，ship 不能凭「它的候选号恰好等于这一版的版本号」把标签打回去（oracle 审查 2026-12-25）：plan 取的
# 新号是最新标签加 1 秒，可能正是那个候选号（两次推送只隔一两秒时）。在 main 后面的、已有别的 v* 标签的，ship 用 plan 同一个
# 判断排除（release.sh 的 tag_before_head_ok）；plan 另外排除的（过不了绿灯闸、指定了提交）由 plan 把新号顺延 1 秒错开。
# 每条都把 plan 的最后一行原样交给 ship，标签要打在绿头上、main 到绿头
tag_at() { git ls-remote --tags origin "refs/tags/$1^{}" | awk '{print $1}'; }
plan_ship() { # <用例> <期望 plan 给的版本> [给 plan 指定的提交]
  local last rc=0 head
  head="$(git rev-parse HEAD)"
  bash "$RS" plan ${3:+"$3"} >"$W/plan.out" 2>&1 || true
  last="$(tail -n 1 "$W/plan.out")"
  : >"$W/ship.out"
  # shellcheck disable=SC2086  # 最后一行原样照抄，就是要它分成三个词
  if [ "$last" = "ship $head $2" ]; then bash "$RS" $last >"$W/ship.out" 2>&1 || rc=$?; else rc='没到 ship'; fi
  if [ "$rc" = 0 ] && [ "$(tag_at "$2")" = "$head" ] && [ "$(git -C "$W/origin.git" rev-parse main)" = "$head" ]; then echo "PASS plan 到 ship $1"
  else echo "FAIL plan 到 ship $1：plan 给「$last」（期望版本 $2），ship 退出码 $rc，标签在 $(tag_at "$2" | cut -c1-9)（期望 ${head:0:9}）：$(tail -n 1 "$W/ship.out")"; FAILED=1; fi
  git push -q origin ":refs/tags/$2" ":refs/tags/rel-claim/$head" 2>/dev/null || true
  git tag -d "$2" "rel-claim/$head" >/dev/null 2>&1 || true
  git push -q -f origin "$main_was:main"
}
QUEUE_HEAD=$fe_commit
printf '[[ $1 == "$QUEUE_HEAD" ]] || exit 1\ncase $2 in plan) echo v2020.1.1579046401 ;; v2020.1.1579046401) echo 80 ;; *) exit 1 ;; esac\n' >.github/scripts/panel-candidate.sh
echo completed >"$W/run-status"
main_was="$(git -C "$W/origin.git" rev-parse main)"
# 上一版在候选提交之后的尾提交上取新号、出包失败了，main 已跟到那个尾提交；之后又推了尾提交
git push -q origin dev:main; git tag v2020.1.1579046400 HEAD
echo fix >docs/back.md; git add docs/back.md; git commit -qm docs-fix; git push -q origin dev
plan_ship 'main 已越过候选提交而新号撞上它的候选号：标签不倒退回去' v2020.1.1579046401
git tag -d v2020.1.1579046400 >/dev/null
# 上一版就是在候选提交自己身上取的新号（那时它是绿头、候选还没编完）、出包失败了，main 只到它。改前 ship 把新号也选到它身上、
# 报「已打过标签」，plan 每次又取同一个号，推多少个尾提交都发不出去
git push -q -f origin "$fe_commit:main"; git tag v2020.1.1579046400 "$fe_commit"
plan_ship '候选提交已有失败的标签而新号撞上它的候选号：不打回它身上，也不卡死' v2020.1.1579046401
git tag -d v2020.1.1579046400 >/dev/null
# 候选提交在 main 前面、没打过标签，只是自己过不了绿灯闸；指定提交时不换成它。两种 plan 都取新号，撞上就顺延 1 秒
git tag v2020.1.1579046400 v1
printf 'if [[ $1 == "$QUEUE_HEAD" ]]; then echo "::error::候选红了"; exit 1; fi\n' >.github/scripts/release-gate.sh
plan_ship '候选提交过不了绿灯闸而新号撞上它的候选号：顺延 1 秒，标签打在绿头上' v2020.1.1579046402
git restore .github/scripts/release-gate.sh
plan_ship '指定提交而新号撞上更早候选提交的候选号：顺延 1 秒，不换提交' v2020.1.1579046402 HEAD
git tag -d v2020.1.1579046400 >/dev/null; rm -f "$W/run-status"
unset QUEUE_HEAD
rm .github/scripts/panel-candidate.sh
mkdir -p .github/workflows; echo x >>.github/workflows/release.yml; git add -A; git commit -q -m fe-rel; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '部署：启动检查' "$W/plan.out"; then echo "PASS plan 前端加 release.yml：统一启动检查"
else echo "FAIL plan 前端加 release.yml：期望统一启动检查，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git push -q origin dev
mkdir -p panel/internal/x; echo x >>panel/internal/x/b.go; git add -A; git commit -q -m fe-go; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '部署：启动检查' "$W/plan.out"; then echo "PASS plan 前端加清单外的 Go：统一启动检查"
else echo "FAIL plan 前端加清单外的 Go：期望统一启动检查，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git revert --no-edit "$fe_commit" >/dev/null; git push -q origin dev
# 路径只决定是否发版与安装方式，不能改变启动检查。
check_plan() {
  local name="$1" f; shift
  for f in "$@"; do mkdir -p "$(dirname "$f")"; echo x >>"$f"; done
  git add -A; git commit -q -m "$name"; git push -q origin dev
  if bash "$RS" plan >"$W/plan.out" 2>&1 && grep -q "^部署：启动检查" "$W/plan.out" && ! grep -q "^守护期：" "$W/plan.out"; then echo "PASS $name"
  else echo "FAIL $name：$(tail -n 4 "$W/plan.out")"; FAILED=1; fi
  git revert --no-edit HEAD >/dev/null; git push -q origin dev
}
check_plan 钱的模块 panel/internal/module/payment/service/a.go panel/frontend/src/b.tsx
check_plan 认证模块整个算 panel/internal/module/identity/service/ops_access.go
check_plan 迁移 panel/db/migrations/00009_h.sql
check_plan 节点端 pdnd/kernel/a.go
check_plan 库底座 panel/internal/pkg/tx/tx.go
check_plan 依赖升级 panel/go.sum
check_plan 走install panel/deploy/install-lib.sh
check_plan 新模块 panel/internal/module/wallet/service/a.go
check_plan 钱模块里只改测试 panel/internal/module/payment/service/a_test.go panel/internal/module/subscription/service/a.go
check_plan 短守模块加清单外的pkg panel/internal/module/clientlog/service/a.go panel/internal/pkg/httpx/mw.go panel/frontend/src/c.tsx
check_plan 只改升级脚本 panel/deploy/upgrade.sh
mkdir -p panel/internal/x panel/frontend/src .github/workflows
plan_rc() { local rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?; echo "$rc"; }
only() { echo x >>"$1"; git add -A; git commit -q -m "$1"; git push -q origin dev; }
only docs/a.md; only .agents/skills/x/SKILL.md; only README.md; only panel/AGENTS.md
mkdir -p .agents/skills/prod-ops
only .agents/skills/prod-ops/deploy_test.sh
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
# 不分白天夜里（xiaobai 2026-12-18 定）：夜里要走 install、带不在事务里的迁移的也照发（不在事务里而没登记的由 CI 与 diff 挡）
plan_at() { local rc=0; PANDORA_RELEASE_BJ_TIME="$1" bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?; echo "$rc"; }
only panel/deploy/install-lib.sh
rc="$(plan_at 21:20)"
if [ "$rc" = 0 ] && tail -n 1 "$W/plan.out" | grep -q '^ship '; then echo "PASS plan 夜里走 install：照发"
else echo "FAIL plan 夜里走 install：期望退出码 0 与 ship 行，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git push -q origin dev
mig 00010_i '-- +goose NO TRANSACTION
'; git add -A; git commit -q -m notx; git push -q origin dev
rc="$(plan_at 03:00)"
if [ "$rc" = 0 ] && tail -n 1 "$W/plan.out" | grep -q '^ship '; then echo "PASS plan 夜里不在事务里的迁移：照发"
else echo "FAIL plan 夜里不在事务里的迁移：期望 0 与 ship 行，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; mig 00010_i; git add -A; git commit -q -m mig; git push -q origin dev
rc="$(plan_at 03:00)"
if [ "$rc" = 0 ]; then echo "PASS plan 夜里普通迁移：照发"; else echo "FAIL plan 夜里普通迁移：$rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
# ship 与别的发版同时到：本地打好 v* 标签的那一刻（取完 main 之后、推之前），别的发版把 origin 的 main 推到 <它的提交> 并推了
# 自己的 v2099.1.1（与认领标签）。光靠 --atomic 本次会再推一个不同名的 v*（2026-12-11 之前的版本在这里红）：
# 同一个提交靠认领标签挡，不同的提交靠 main 的租约挡，都退出码 4，origin 上只有别人那一个
mkdir -p "$W/hooks"; git config core.hooksPath "$W/hooks"   # 机器上可能配了全局 core.hooksPath
race() { # <用例> <别的发版推的提交>
  local rc=0 other="$2"
  cat >"$W/hooks/reference-transaction" <<HOOK
#!/usr/bin/env bash
[ "\$1" = committed ] && grep -q ' refs/tags/v2099.1.2\$' || exit 0
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE   # 钩子里 git 导出了 GIT_DIR，先去掉才动得了 origin
git -C "$W/origin.git" update-ref refs/heads/main $other
git -C "$W/origin.git" tag v2099.1.1 $other
git -C "$W/origin.git" tag -a -m other rel-claim/$other $other
rm -f -- "$W/hooks/reference-transaction"
HOOK
  chmod +x "$W/hooks/reference-transaction"
  bash "$RS" ship "$sha" v2099.1.2 >"$W/ship.out" 2>&1 || rc=$?
  if [ "$rc" = 4 ] && [ "$(git ls-remote --tags origin 'v2099*' | awk '{print $2}')" = refs/tags/v2099.1.1 ]; then echo "PASS ship 同时到（$1）：只上去一路"
  else echo "FAIL ship 同时到（$1）：期望退出码 4 且 origin 只有 v2099.1.1，实际 $rc：$(git ls-remote --tags origin 'v2099*' | awk '{print $2}' | paste -sd' ')；$(tail -n 2 "$W/ship.out" | paste -sd'|')"; FAILED=1; fi
}
sha="$(git rev-parse HEAD)"
main0="$(git -C "$W/origin.git" rev-parse main)"
race 不同的提交 "$(git rev-parse HEAD~1)"
for t in v2099.1.1 "rel-claim/$(git rev-parse HEAD~1)"; do git -C "$W/origin.git" tag -d "$t" >/dev/null; done
git -C "$W/origin.git" update-ref refs/heads/main "$main0"; git tag -d v2099.1.1 v2099.1.2 >/dev/null 2>&1 || true
race 同一个提交 "$sha"
git config --unset core.hooksPath
got="$(bash "$RS" version "$sha" 2>&1 || true)"
if [ "$got" = v2099.1.1 ]; then echo "PASS version：读 origin 上实际的标签"; else echo "FAIL version：$got"; FAILED=1; fi
git push -q origin :refs/tags/v2099.1.1 ":refs/tags/rel-claim/$sha"; git tag -d v2099.1.1 v2099.1.2 >/dev/null 2>&1 || true
# 正常 ship：推上去，打印 origin 上实际的版本号
echo x >>panel/internal/x/a.go; git add -A; git commit -q -m go3; git push -q origin dev
rc=0; bash "$RS" ship HEAD v2099.1.3 >"$W/ship.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -qx 'version v2099.1.3' "$W/ship.out" && [ "$(git -C "$W/origin.git" rev-parse main)" = "$(git rev-parse HEAD)" ]; then echo "PASS ship：推上 main 与标签"
else echo "FAIL ship：$rc：$(tail -n 3 "$W/ship.out" | paste -sd'|')"; FAILED=1; fi
# 发版暂停已撤（2026-12-19）：开关文件里留着旧的 RELEASE_PAUSED=1 也照常 plan
echo x >>panel/internal/x/a.go; mkdir -p .github; printf 'AUTO_RELEASE=on\nRELEASE_PAUSED=1\n' >.github/auto-release.env; git add -A; git commit -q -m paused; git push -q origin dev
rc=0; bash "$RS" plan >"$W/p.out" 2>&1 || rc=$?
if [ "$rc" != 3 ] && ! grep -q '发版暂停' "$W/p.out"; then echo "PASS 发版暂停已撤：plan 照常（退出码 $rc）"
else echo "FAIL 发版暂停已撤：$rc：$(tail -n 1 "$W/p.out")"; FAILED=1; fi
echo AUTO_RELEASE=on >.github/auto-release.env; git add -A; git commit -q -m off; git push -q origin dev
# ship 把标签打在哪（2026-12-25）：<提交> 是 main 要快进到的绿头；它往回最后一个改了发布输入的提交的候选号正是 <版本> 时，
# 标签打在那个提交上（出包直接用它的候选），main 照样到 <提交>，认领标签仍按 <提交> 记。之后 dev 上还有会出 Release 的改动时打印
# 「preverify dev」：它们推送时回滚预验证对着的是更早的基准，auto-release.yml 据此让 dev 头对着刚打标签的这一版补验一次
cm2() { local f; for f in "${@:2}"; do mkdir -p "$(dirname "$f")"; echo x >>"$f"; git add "$f"; done; git commit -q -m "$1"; git rev-parse HEAD; }
shipped() { # <用例> <ship 的提交> <版本> <期望标签打在的提交> <期望有没有 preverify：yes|no>
  local rc=0 pre=no
  bash "$RS" ship "$2" "$3" >"$W/ship.out" 2>&1 || rc=$?
  ! grep -qx 'preverify dev' "$W/ship.out" || pre=yes
  if [ "$rc" = 0 ] && grep -qx "version $3" "$W/ship.out" && [ "$(tag_at "$3")" = "$4" ] && [ "$pre" = "$5" ] &&
     [ "$(git -C "$W/origin.git" rev-parse main)" = "$2" ] && [ -n "$(git ls-remote --tags origin "refs/tags/rel-claim/$2")" ]; then
    echo "PASS ship $1"
  else
    echo "FAIL ship $1：退出码 $rc，标签在 $(tag_at "$3" | cut -c1-9)（期望 ${4:0:9}），main 在 $(git -C "$W/origin.git" rev-parse --short=9 main)（期望 ${2:0:9}），preverify $pre（期望 $5）：$(tail -n 2 "$W/ship.out" | paste -sd'|')"
    FAILED=1
  fi
}
printf '[[ $1 == "$QUEUE_HEAD" && $2 == "$CAND" ]] || exit 1\necho 80\n' >.github/scripts/panel-candidate.sh
fe2="$(cm2 fe2 panel/frontend/src/b.tsx)"; t2="$(cm2 tail2 docs/tail.md .github/workflows/tail.yml panel/internal/x/tail2_test.go)"
cm2 tail3 docs/tail3.md >/dev/null; git push -q origin dev
QUEUE_HEAD=$fe2 CAND=v2099.1.4 shipped '尾提交不出 Release：标签打在候选提交上，main 到绿头；之后只有说明，不补验' "$t2" v2099.1.4 "$fe2" no
# 版本号照样按 ship 的那个提交读得到（release skill「版本号以 git 为准」）
got="$(bash "$RS" version "$t2" 2>&1 || true)"
if [ "$got" = v2099.1.4 ]; then echo "PASS version：main 的绿头读到打在候选提交上的标签"; else echo "FAIL version 绿头：$got"; FAILED=1; fi
# 之后 dev 上还有会出 Release 的改动：打印 preverify dev
fe3="$(cm2 fe3 panel/frontend/src/c.tsx)"; t3="$(cm2 tail4 .agents/skills/x/run.sh)"; go4="$(cm2 go4 panel/internal/x/d.go)"; git push -q origin dev
echo '[{"headBranch":"v2099.1.50","event":"push","databaseId":50,"url":"other"},{"headBranch":"v2099.1.5","event":"push","databaseId":5,"url":"right"}]' >"$W/recent"
printf '#!/bin/sh\nexit 0\n' >"$W/bin/sleep"; chmod +x "$W/bin/sleep"
QUEUE_HEAD=$fe3 CAND=v2099.1.5 shipped '按标签漏查时从最近运行找到出包，仍让 dev 头补验' "$t3" v2099.1.5 "$fe3" yes
rm "$W/recent" "$W/bin/sleep"
if ! grep -q 'gh run watch 5 --exit-status' "$W/ship.out"; then echo 'FAIL ship 未找到对应标签的出包任务'; FAILED=1; fi
# 标签提交没有这一版的候选（取了新号、要完整重编）：标签打在 <提交> 自己身上，不越过改了发布输入的提交去用更早的候选；
# 这一版的程序要等出完包才有，现在补验对不上，不打印 preverify dev
go5="$(cm2 go5 panel/internal/x/e.go)"; git push -q origin dev
QUEUE_HEAD=$fe3 CAND=v2099.1.6 shipped '没有候选：标签打在提交自己身上，不补验' "$go4" v2099.1.6 "$go4" no
# 同一个绿头两路同时 ship、标签落点不同：别的发版没取到候选，取了新号 v2099.1.7 打在绿头上；这一路用候选号打在候选提交上。
# 认领标签按 <提交>（main 要到的绿头）记，两路撞在同一个名字上，只上去一路；按标签提交记的话两个名字不同、main 又已经
# 在这个提交上（git 当成没变、不看租约），两个版本都会上去
fe6="$(cm2 fe6 panel/frontend/src/f.tsx)"; t6="$(cm2 tail6 docs/tail6.md)"; git push -q origin dev
git config core.hooksPath "$W/hooks"
cat >"$W/hooks/reference-transaction" <<HOOK
#!/usr/bin/env bash
[ "\$1" = committed ] && grep -q ' refs/tags/v2099.1.8\$' || exit 0
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
git -C "$W/origin.git" update-ref refs/heads/main $t6
git -C "$W/origin.git" tag v2099.1.7 $t6
git -C "$W/origin.git" tag -a -m other rel-claim/$t6 $t6
rm -f -- "$W/hooks/reference-transaction"
HOOK
chmod +x "$W/hooks/reference-transaction"
rc=0; QUEUE_HEAD=$fe6 CAND=v2099.1.8 bash "$RS" ship "$t6" v2099.1.8 >"$W/ship.out" 2>&1 || rc=$?
if [ "$rc" = 4 ] && [ "$(git ls-remote --tags origin 'v2099.1.[78]' | awk '{print $2}')" = refs/tags/v2099.1.7 ]; then echo 'PASS ship 同一个绿头两路、标签落点不同：只上去一路'
else echo "FAIL ship 同一个绿头两路、标签落点不同：期望退出码 4 且 origin 只有 v2099.1.7，实际 $rc：$(git ls-remote --tags origin 'v2099.1.[78]' | awk '{print $2}' | paste -sd' ')；$(tail -n 2 "$W/ship.out" | paste -sd'|')"; FAILED=1; fi
git config --unset core.hooksPath; rm -f "$W/hooks/reference-transaction"
git push -q origin :refs/tags/v2099.1.7 ":refs/tags/rel-claim/$t6" 2>/dev/null || true; git tag -d v2099.1.7 v2099.1.8 >/dev/null 2>&1 || true
# 上一次 ship 在本地打好了这一版的标签、推送出错什么都没上去：重跑照样打在候选提交上，不把自己上次打的标签当成
# 「候选提交已打过别的标签」而改打绿头、再报本地标签指向别的提交
fe7="$(cm2 fe7 panel/frontend/src/g.tsx)"; t7="$(cm2 tail7 docs/tail7.md)"; git push -q origin dev
git tag -a -m v2099.1.9 v2099.1.9 "$fe7"
QUEUE_HEAD=$fe7 CAND=v2099.1.9 shipped '重跑：候选提交上已有这一版的本地标签，照样打在它身上' "$t7" v2099.1.9 "$fe7" no
unset QUEUE_HEAD; rm .github/scripts/panel-candidate.sh
# 跟进线程（尾注与 2026-12-19 之前登记的 track/）：x1 → x2 → x3 三个版本，old 在 TRACK_SINCE 之前；a 尾注 a1；
#   b 尾注 a2 后登记接手 b2；c 是没尾注的 squash 合并、登记 c1；d 改了发布包却没有线程；e 只改说明、没有线程；
#   f、l、m、h 各有尾注（h 与 a 同一个线程）；p 只改节点端（pdnd）；g 在 x3 里
for t in $(git ls-remote --tags origin 'prod*' | awk '{print $2}' | grep -v '\^{}$'); do git push -q origin ":$t"; done
git tag -l 'prod*' | xargs -r git tag -d >/dev/null
T() { printf 'T-00000000-0000-0000-0000-0000000000%s' "$1"; }
ago() { date -u -d "@$(( $(date +%s) - $1 ))" +%Y-%m-%dT%H:%M:%SZ; }
cm() { # <名字> <文件> [线程]
  mkdir -p "$(dirname "$2")"; echo "$1" >>"$2"; git add -A
  git commit -q -m "$1${3:+

Amp-Thread-ID: https://ampcode.com/threads/$3}"; git rev-parse HEAD
}
git tag x1
c_old="$(GIT_COMMITTER_DATE='2026-12-01T00:00:00Z' cm old panel/internal/x/t.go)"
c_a="$(cm a panel/internal/x/t.go "$(T a1)")"
c_b="$(cm b panel/internal/x/t.go "$(T a2)")"
c_c="$(cm c panel/internal/x/t.go)"
c_d="$(cm d panel/deploy/t.sh)"
c_e="$(cm e docs/t.md)"
c_f="$(cm f panel/internal/x/t.go "$(T f1)")"
c_l="$(GIT_COMMITTER_DATE='@1797050000 +0000' cm l panel/internal/x/t.go "$(T d1)")"
c_m="$(GIT_COMMITTER_DATE='@1797050001 +0000' cm m panel/internal/x/t.go "$(T a3)")"
c_h="$(cm h panel/internal/x/t.go "$(T a1)")"
c_p="$(cm p pdnd/node/t.go "$(T e1)")"
git tag x2
c_g="$(cm g panel/internal/x/t.go "$(T g1)")"
git tag x3
git push -q origin dev x1 x2 x3
for v in x1 x2; do GIT_COMMITTER_DATE="$(ago 10800)" git tag -a -m t "prod-guard/$v" "$v"; git tag "prod/$v" "$v"; done
GIT_COMMITTER_DATE="$(ago 1800)" git tag -a -m t prod-guard/x3 x3; git tag prod/x3 x3
git push -q origin 'refs/tags/prod*'
rc=0; out="$(bash "$RS" track "$c_c" "https://ampcode.com/threads/$(T c1)" '外部 PR #1' 2>&1)" || rc=$?
rc2=0; bash "$RS" track "$c_c" "$(T c1)" '再登记一次' >/dev/null 2>&1 || rc2=$?
if [ "$rc:$rc2" = 0:0 ] && [ "$out" = "track ${c_c:0:12} $(T c1)" ] && [ -n "$(git ls-remote --tags origin "track/${c_c:0:12}/$(T c1)")" ]; then echo "PASS track：登记推上去，重跑不出错"
else echo "FAIL track：$rc:$rc2：$out"; FAILED=1; fi
sleep 1   # 接手的登记比第一次登记晚（按登记时间取最后一个）
bash "$RS" track "$c_b" "$(T b2)" '接手：原线程不可用' >/dev/null
git checkout -q -b local-only; c_x="$(cm x panel/internal/x/t.go)"; git checkout -q dev
rc=0; bash "$RS" track "$c_x" "$(T c1)" x >/dev/null 2>&1 || rc=$?
if [ "$rc" = 1 ]; then echo "PASS track：不在 origin/dev 上的提交不登记"; else echo "FAIL track：不在 dev 上的提交退出码 $rc"; FAILED=1; fi
got="$(bash "$RS" threads x1 x2 | paste -sd' ')"
if [ "$got" = "$(T e1) $(T a1) $(T a3) $(T d1) $(T f1) $(T c1) $(T b2)" ]; then echo "PASS threads：接手的线程顶替尾注、登记过的 squash 合并也在"
else echo "FAIL threads：$got"; FAILED=1; fi
got="$(bash "$RS" owners x1 x2 | paste -sd',')"
want="${c_p:0:12} $(T e1),${c_h:0:12} $(T a1),${c_m:0:12} $(T a3),${c_l:0:12} $(T d1),${c_f:0:12} $(T f1),${c_d:0:12} -,${c_c:0:12} $(T c1),${c_b:0:12} $(T b2),${c_a:0:12} $(T a1),${c_old:0:12} -"
if [ "$got" = "$want" ]; then echo "PASS owners：没有线程的写 -，只改说明的不列"; else echo "FAIL owners：期望「$want」，实际「$got」"; FAILED=1; fi
# 记录标签不以 v 开头：version 只读到真版本号（v* 会跨 / 匹配，track/ 这种前缀会混进来）
git tag v9.9.9 x2; git push -q origin v9.9.9
got="$(bash "$RS" version x2 2>&1 | paste -sd' ')"
if [ "$got" = v9.9.9 ]; then echo "PASS version：记录标签不混进版本号"; else echo "FAIL version 有记录标签时：$got"; FAILED=1; fi

# panel-status：只报面板一侧上线到哪了（核验登记精简后不带核验结果，2026-12-19）
rs() { bash "$RS" "$@"; }
note=$(cm note docs/test.md)
mixed=$(cm mixed nodeapi/message.proto "$(T a1)")
agent=$(cm agent pdnd/node/t.go "$(T e1)")
if rs panel-status "$mixed" 2>/dev/null; then echo 'FAIL panel-status：不在 dev 上的提交也答了'; FAILED=1; fi
git push -q origin dev
ps() { local got; got=$(rs panel-status "$2" 2>&1) || got="退出码 $?：$got"
  if [ "$got" = "$3" ]; then echo "PASS panel-status $1"; else echo "FAIL panel-status $1：期望「$3」，实际「$got」"; FAILED=1; fi; }
ps 只改说明 "$note" 'no-release -'
ps 只改节点端 "$agent" 'node-only -'
ps 还没交 "$mixed" 'waiting -'
git tag x16; git tag -am handoff prod-start/x16 x16; git push -q origin x16 prod-start/x16
ps 交了还没上线 "$mixed" 'waiting x16'
git tag prod-guard/x16 x16; git push -q origin prod-guard/x16
ps 只有守护期标签也算上线 "$mixed" 'online x16'
git tag x17; git tag prod-failed/x17 x17; git push -q origin x17 prod-failed/x17
ps 更新的一版失败了仍报生效的那一版 "$mixed" 'online x16'
git tag prod-failed/x16 x16; git push -q origin prod-failed/x16
ps 全都回滚了 "$mixed" 'failed x17'
git tag x18; git tag prod/x18 x18; git push -q origin x18 prod/x18
ps 重上之后 "$mixed" 'online x18'
# 一次只有一版在路上（2026-12-24，取代 12-19「不等上一版上线」）：生产 v50.1，A（v50.2，只改前端）已打标签，之后又推了
# B 与带新迁移的 C。A 还在出包，或已发布而生产还没有结果时，不出下一版（12-24 12:15Z 起 27 分钟打了 13 个版本：出包逐版
# 等前一版，3 版等了约 27 分钟后失败，排在后面的版本从推送到上线 24 到 87 分钟）；它有了结果（上线、失败）或出包失败，
# 才取那时最新的绿提交 C，B 并进这一版。另起一套假 origin 与假 gh，不和上面的标签混在一起
W2="$W/two"; mkdir -p "$W2/bin" "$W2/pkg"
sed "s#$W/#$W2/#g" "$W/bin/gh" >"$W2/bin/gh"; chmod 0755 "$W2/bin/gh"
git init -q --bare "$W2/origin.git"; git init -q -b dev "$W2/repo"; cd "$W2/repo"
git remote add origin "$W2/origin.git"
mkdir -p .github/scripts panel/internal panel/frontend/src panel/db/migrations panel/deploy
printf '#!/usr/bin/env bash\nexit 0\n' >.github/scripts/release-gate.sh
printf "DBIP_MONTH='%s'\n" "$(date -u +%Y-%m)" >panel/deploy/update-geoip.sh
echo p >panel/internal/p.go; git add -A; git commit -q -m P; git tag v50.1; git tag prod/v50.1; touch "$W2/pkg/v50.1.tar.gz"
echo a >panel/frontend/src/a.tsx; git add -A; git commit -q -m A; git tag v50.2
echo b >panel/internal/b.go; git add -A; git commit -q -m B
echo 'SELECT 1;' >panel/db/migrations/00009_c.sql; git add -A; git commit -q -m C
git push -q origin dev v50.1:refs/heads/main --tags; echo v50.1 >"$W2/last-release"
head2="$(git rev-parse HEAD)"
two() { local rc=0; PATH="$W2/bin:$PATH" bash "$RS" "$@" >"$W/plan.out" 2>&1 || rc=$?; echo "$rc"; }
flying() { # <用例> <期望退出码> <期望输出里有的一段（grep）>
  local rc; rc="$(two plan)"
  if [ "$rc" = "$2" ] && grep -q -- "$3" "$W/plan.out"; then echo "PASS plan $1：退出码 $rc"
  else echo "FAIL plan $1：期望退出码 $2 与「$3」，实际 $rc：$(tail -n 2 "$W/plan.out" | paste -sd'|')"; FAILED=1; fi
}
echo in_progress >"$W2/run-status"; flying 上一版还在出包 4 'v50.2 还在路上'
# dev 上的回滚兼容预验证对着在路上的那一版验（它上线后就是下一版出包时的生产）；没打标签的 B 不算
got="$(PATH="$W2/bin:$PATH" bash "$RS" predicted-base HEAD --pending 2>&1)" || got="退出码 $?：$got"
if [ "$got" = v50.2 ]; then echo "PASS predicted-base --pending 在路上的那一版算，没打标签的提交不算"; else echo "FAIL predicted-base --pending 在路上：$got"; FAILED=1; fi
# 查不到不能当成没有（查 run 出错、查 Release 出错都是）：宁可这次不发
echo fail >"$W2/run-status"; flying 查不到上一版的出包 1 '查不到 v50.2'
echo completed >"$W2/run-status"; GH_DOWN=1 flying 查不到上一版发布了没有 1 '查不到 v50.2'
flying 上一版出包失败了 0 "^ship $head2 "
# 推之前再判一次：plan 之后别的发版刚推了标签
touch "$W2/pkg/v50.2.tar.gz"; echo v50.2 >"$W2/last-release"
flying 上一版已发布、生产还没有结果 4 'v50.2 还在路上'
main2="$(git -C "$W2/origin.git" rev-parse main)"
rc="$(two ship HEAD v50.2.1)"
if [ "$rc" = 4 ] && grep -q 'v50.2 还在路上' "$W/plan.out" && [ "$(git -C "$W2/origin.git" rev-parse main)" = "$main2" ] && [ -z "$(git ls-remote --tags origin 'v50.2.1')" ]; then
  echo "PASS ship 上一版还在路上：不推"
else echo "FAIL ship 上一版还在路上：期望退出码 4 且什么都没推，实际 $rc：$(tail -n 2 "$W/plan.out" | paste -sd'|')"; FAILED=1; fi
# 复查的两次查询之间上一版刚好发布完（先问时 Release 还没建、run 还在跑，再问时都好了）：仍然算在路上。
# 先查发布、后查出包会两头落空，多推一版（oracle 审查 12-24）；出包结束在发布之后，所以先查出包
echo in_progress >"$W2/run-status"; rm "$W2/pkg/v50.2.tar.gz"; echo v50.1 >"$W2/last-release"
printf 'echo completed >%q; touch %q; echo v50.2 >%q\n' "$W2/run-status" "$W2/pkg/v50.2.tar.gz" "$W2/last-release" >"$W2/flip"
rc="$(two ship HEAD v50.2.1)"
if [ "$rc" = 4 ] && grep -q 'v50.2 还在路上' "$W/plan.out" && [ ! -e "$W2/flip" ] && [ "$(git -C "$W2/origin.git" rev-parse main)" = "$main2" ] && [ -z "$(git ls-remote --tags origin 'v50.2.1')" ]; then
  echo "PASS ship 复查时上一版刚好发布完：不推"
else echo "FAIL ship 复查时上一版刚好发布完：期望退出码 4 且什么都没推，实际 $rc：$(tail -n 2 "$W/plan.out" | paste -sd'|')"; FAILED=1; fi
git tag -d v50.2.1 "rel-claim/$head2" >/dev/null 2>&1 || true
# 已发布的只认最新的那个 Release（handoff 只交它，或为它先升中间版）：B 上的 v50.3 是最新的、已失败，更早的 v50.2 已发布、
# 没认领也没结果，没人会再交它，不能让它一直挡着（oracle 审查 12-24：旧流程留下这种版本时 plan 永远退出码 4，巡检也不报）。
# 下一版出包时的回滚基准还是 v50.2（最新一个已发布、没失败的），handoff 会先升它（见上面「按顺序先升」的用例）
git tag v50.3 HEAD~1; git tag -a prod-failed/v50.3 -m rollback v50.3; git push -q origin v50.3 prod-failed/v50.3
touch "$W2/pkg/v50.3.tar.gz"; echo v50.3 >"$W2/last-release"
flying '更早的遗留 Release 没人会交：不挡' 0 "^ship $head2 "
got="$(PATH="$W2/bin:$PATH" bash "$RS" predicted-base HEAD 2>&1)" || got="退出码 $?：$got"
if [ "$got" = v50.2 ]; then echo "PASS predicted-base 遗留的已发布版本仍是下一版的基准"; else echo "FAIL predicted-base 遗留的已发布版本：$got"; FAILED=1; fi
git push -q origin :refs/tags/v50.3 :refs/tags/prod-failed/v50.3; git tag -d v50.3 prod-failed/v50.3 >/dev/null
rm "$W2/pkg/v50.3.tar.gz"; echo v50.2 >"$W2/last-release"
git tag -a prod/v50.2 -m ok v50.2; git push -q origin prod/v50.2
flying 上一版上线了：取最新的绿提交，中间的提交并进去 0 "^ship $head2 "
# 这时没有别的版本在路上：出包时的回滚基准就是生产在跑的程序，不用预测
got="$(PATH="$W2/bin:$PATH" bash "$RS" predicted-base HEAD 2>&1)" || got="退出码 $?：$got"
if [ "$got" = v50.2 ]; then echo "PASS predicted-base 出包时就是生产在跑的那一版"; else echo "FAIL predicted-base 出包时：$got"; FAILED=1; fi
git push -q origin :refs/tags/prod/v50.2; git tag -d prod/v50.2 >/dev/null
git tag -a prod-failed/v50.2 -m rollback v50.2; git push -q origin prod-failed/v50.2
flying 上一版升级失败了 0 "^ship $head2 "
cd "$W/repo"
# 会出 Release 的改动都要有 dev 候选构建与回滚兼容预验证：两个 workflow 的 push 触发范围要盖住 NO_RELEASE_PATHS 的取反加
# RELEASE_INPUTS（12-19 04c2fc811 只改了随包的节点轮次脚本、没有候选，出包按 plan 那一刻取号，比后面两版的候选号还新，连推的
# 两版都用不上候选、回滚兼容各重跑 5 分钟；proto、根目录文件、RUNBOOK.md 同样漏过）。对仓库里每个文件按 GitHub 的路径规则算
ROOT="$(git -C "$HERE" rev-parse --show-toplevel)"
eval "$(sed -n '/^NO_RELEASE_PATHS=(/,/^)/p; /^RELEASE_INPUTS=(/p' "$RS")"
{ git -C "$ROOT" ls-files -- . "${NO_RELEASE_PATHS[@]}"; git -C "$ROOT" ls-files -- "${RELEASE_INPUTS[@]}"; } >"$W/release-files"
for wf in panel-candidate rollback-compat; do
  miss="$(python3 - "$ROOT/.github/workflows/$wf.yml" "$W/release-files" <<'PY'
import re, sys
lines = open(sys.argv[1]).read().splitlines()
i = next(n for n, l in enumerate(lines) if l.strip() == 'push:')
i = next(n for n in range(i, len(lines)) if lines[n].strip() == 'paths:')
pats = []
for l in lines[i + 1:]:
    t = l.strip()
    if not t or t.startswith('#'):
        continue
    m = re.match(r"-\s*(['\"])(.*)\1\s*$", t)
    if not m:
        break
    pats.append(m.group(2))
def rx(p):
    out, k = '', 0
    while k < len(p):
        if p.startswith('**/', k): out += '(?:.*/)?'; k += 3
        elif p.startswith('**', k): out += '.*'; k += 2
        elif p[k] == '*': out += '[^/]*'; k += 1
        elif p[k] == '?': out += '[^/]'; k += 1
        else: out += re.escape(p[k]); k += 1
    return re.compile(out + r'\Z')
rules = [(p.startswith('!'), rx(p.lstrip('!'))) for p in pats]
for f in open(sys.argv[2]).read().split():
    hit = False
    for neg, r in rules:
        if r.match(f): hit = not neg
    if not hit:
        print(f)
PY
)"
  if [ -z "$miss" ]; then echo "PASS $wf.yml 的触发范围盖住所有会出 Release 的文件"
  else echo "FAIL $wf.yml 的触发范围漏了会出 Release 的文件：$(head -n 5 <<<"$miss" | paste -sd' ' -)"; FAILED=1; fi
done
exit "$FAILED"
