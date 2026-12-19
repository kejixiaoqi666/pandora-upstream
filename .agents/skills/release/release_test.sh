#!/usr/bin/env bash
# release.sh diff 最后一行「迁移升级：」的判定（用户 2026-12-08 定：带迁移的版本都不先问，只有不在事务里的迁移先问；
# 生产跳过了版本时逐版升，每一步都能只换程序回滚）。在一次性的 git 仓库与假 gh 上跑，不连 GitHub：
# 七个 Release，v(n) 的发布包写明回滚兼容检查验证过 v(n-1)（v7 没有结论）：
#   v2、v3 各一条迁移；v4 一条迁移且改了安装器（走 install）；v5 两条迁移；v6 一条 NO TRANSACTION 迁移；v7 一条迁移
# RELEASE_SH=<别的版本的 release.sh> 拿它对照跑（2026-12-08 之前的版本在 b、c、d、f 上红；2026-12-10 之前的在排队与守护期几条上红；2026-12-11 之前的在「别的标签还在出包」两条上红；改成自动发版之前的在 night、quiet、handoff、夜里 plan、ship 同时到上红；2026-12-18 之前的在夜里 plan、handoff 上红）。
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
  "api repos/test/pandora/actions/runs/80/artifacts"*) cat "$W/artifacts" ;;
  "api repos/test/pandora/actions/runs"*) git -C "$W/origin.git" rev-parse dev; echo "\${QUEUE_HEAD:-}" ;;
  "run list") [[ "\$*" != *databaseId* ]] || { echo "1 https://example.test/runs/1"; exit 0; }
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
# 生产跳过了好几版时，先升「从生产过去回滚只换程序」的最新一版（发版流水线合并第 2 步，2026-12-19），不再总是紧挨着生产那一个：
# vs1、vs2 没有迁移，vs3 带迁移、只验证过 vs2。生产 v1 → vs3 先升 vs2；vs2 失败了就退回 vs1
git checkout -q -b skip v1
echo 1 >s.txt; release vs1 v1
echo 2 >s.txt; release vs2 vs1
mig 00002_s; release vs3 vs2
git checkout -q dev
check i v1 vs3 '迁移升级：按顺序先升 vs2'
git tag prod-failed/vs2 vs2
check j v1 vs3 '迁移升级：按顺序先升 vs1'
git tag -d prod-failed/vs2 vs1 vs2 vs3 >/dev/null; git branch -q -D skip; rm "$W/pkg"/vs*.tar.gz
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
# 发布冻结：面板机报 v4 出事、打了 freeze/v4-<冻结号>，v7 含 v4：不交；有了同一冻结号的 unfreeze/v4-<冻结号> 才不再因冻结拦下
echo v7 >"$W/last-release"
git tag -a freeze/v4-id1 -m paused v4; git push -q origin freeze/v4-id1
handoff 冻结着不交 12:00 3 '发布冻结：v4'
[ -z "$(git ls-remote --tags origin prod-start/v7)" ] || { echo "FAIL handoff 冻结着：打了 prod-start/v7"; FAILED=1; }
git tag -a unfreeze/v4-id1 -m 'misjudge 测试

freeze-id=id1' v4; git push -q origin unfreeze/v4-id1
rc=0; PANDORA_RELEASE_BJ_TIME=12:00 HANDOFF_BY='auto-release test' bash "$RS" handoff >"$W/h.out" 2>&1 || rc=$?
if grep -q '发布冻结' "$W/h.out"; then echo "FAIL handoff 解冻后仍拦：$(tail -n 1 "$W/h.out")"; FAILED=1; else echo "PASS handoff 解冻后不再因冻结拦下"; fi
# 收拾：删掉这几个用例打的 prod* 标签
for t in $(git ls-remote --tags origin 'prod*' 'freeze/*' 'unfreeze/*' | awk '{print $2}' | grep -v '\^{}$'); do git push -q origin ":$t"; done
git tag -l 'prod*' 'freeze/*' 'unfreeze/*' | xargs -r git tag -d >/dev/null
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
# --pending：上一个提交还没打标签（它的 CI 还没绿），dev 候选构建已成功，就以它为基准、版本号取候选定的号，打印「<版本> <提交>」
# （12-19 连推时三版出包都因上一个提交还没标签而对错基准、整套重跑）。候选没成功的不算，往前找
git checkout -q -b untagged v4
echo u >panel/u.go; git add -A; git commit -q -m u1; u1=$(git rev-parse HEAD)
git commit -q --allow-empty -m u2
mkdir -p .github/scripts
printf '[[ $1 == %s && -z ${CAND_FAIL:-} ]] || exit 1; [[ $2 == plan ]] && echo v4.5 || { [[ $2 == v4.5 ]] && echo 80; }\n' "$u1" >.github/scripts/panel-candidate.sh
echo '{"artifacts":[{"name":"candidate-1-amd64","expired":false},{"name":"candidate-1-arm64","expired":false}]}' >"$W/artifacts"
got="$(bash "$RS" predicted-base HEAD --pending 2>&1)" || got="退出码 $?"
[ "$got" = "v4.5 $u1" ] && echo 'PASS predicted-base --pending 没打标签、候选已成功的上一个提交算' || { echo "FAIL predicted-base --pending 没打标签的上一个提交：$got"; FAILED=1; }
got="$(bash "$RS" predicted-base HEAD 2>&1)" || got="退出码 $?"
[ "$got" = v3 ] && echo 'PASS predicted-base 出包时不认没打标签的提交' || { echo "FAIL predicted-base 出包时没打标签的：$got"; FAILED=1; }
got="$(CAND_FAIL=1 bash "$RS" predicted-base HEAD --pending 2>&1)" || got="退出码 $?"
[ "$got" = v3 ] && echo 'PASS predicted-base --pending 候选没成功的不算' || { echo "FAIL predicted-base --pending 候选没成功：$got"; FAILED=1; }
# 候选成功记录还在、产物已过期（只留 1 天）：下载不到，不算，往前找
echo '{"artifacts":[{"name":"candidate-1-amd64","expired":true},{"name":"candidate-1-arm64","expired":false}]}' >"$W/artifacts"
got="$(bash "$RS" predicted-base HEAD --pending 2>&1)" || got="退出码 $?"
[ "$got" = v3 ] && echo 'PASS predicted-base --pending 候选产物过期的不算' || { echo "FAIL predicted-base --pending 候选产物过期：$got"; FAILED=1; }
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
# 只差前端的在途版本会热切换前端，程序仍是生产那一版（生产记 actual= 的情形见 panel-receipt_test.sh）
git checkout -q -b web v7
mkdir -p panel/frontend/src; echo w >panel/frontend/src/w.tsx; git add -A; git commit -q -m web; git tag vw; cp "$W/pkg/v7.tar.gz" "$W/pkg/vw.tar.gz"
git commit -q --allow-empty -m next
git tag prod/v7 v7
pb 在途版本只改前端 HEAD v7
git checkout -q dev; git branch -q -D web; git tag -d vw prod/v7 prod/v2 >/dev/null; rm "$W/pkg/vw.tar.gz"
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
for flag in "$HOST/active" "$state/journal" "$state/freeze" "$state/change-in-progress"; do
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
# frozen：v4 冻结，v7 含它就被挡、不认领；unfreeze 写 fix <提交>，含那个提交的才放行；misjudge 全放行
GIT_COMMITTER_DATE="$(date -d '-2 hours' -Iseconds)" git tag -a freeze/v4-id1 -m paused v4; git push -q origin freeze/v4-id1
fz() { local rc=0; bash "$RS" frozen "$2" >"$W/f.out" 2>&1 || rc=$?; [ "$rc" = "$3" ] && echo "PASS frozen $1" || { echo "FAIL frozen $1：期望 $3 实际 $rc $(tail -n 1 "$W/f.out")"; FAILED=1; }; }
fz 含冻结版被挡 v6 0
fz 冻结版之前的不挡 v3 3
claim 冻结着不认领 3 '发布冻结：v4' v6 T-00000000-0000-0000-0000-00000000000e
git tag -a unfreeze/v4-id1 -m "fix $(git rev-parse v6)

freeze-id=id1" v4; git push -q origin unfreeze/v4-id1
fz 含修复提交的放行 v6 3
fz 冻结版本身还挡着 v4 0
# 解冻后同一版再冻（新冻结号 id2）：旧证据 unfreeze/v4-id1 放不行，补上 id2 的证据才放行；正文冻结号对不上的不算
git tag -a freeze/v4-id2 -m rollback-failed v4; git push -q origin freeze/v4-id2
fz 再冻后旧证据不放行 v6 0
git tag -a unfreeze/v4-id2 -m 'misjudge 健康闸误报' v4; git push -q origin unfreeze/v4-id2
fz 证据正文没有冻结号不算 v6 0
git tag -d unfreeze/v4-id2 >/dev/null; git push -q origin :refs/tags/unfreeze/v4-id2
git tag -a unfreeze/v4-id2 -m 'misjudge 健康闸误报

freeze-id=id2' v4; git push -q origin unfreeze/v4-id2
fz 误报全放行 v4 3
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
# 不等上一版上线（xiaobai 2026-12-19 定）：v9 已发布、还没有任何结果标签，照样出下一版
echo x >>panel/internal/x/a.go; git add -A; git commit -q -m go; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '部署：启动检查' "$W/plan.out"; then echo "PASS plan 上一版还没上线：照样出下一版，改了清单外的 Go 统一启动检查"
else echo "FAIL plan 上一版还没上线：期望退出码 0 与统一启动检查，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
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
# 只改前端页面：统一启动检查；前端加 release.yml：统一启动检查；前端加清单外的 Go：统一启动检查
mkdir -p panel/frontend/src; echo x >>panel/frontend/src/a.tsx; git add -A; git commit -q -m fe; git push -q origin dev
fe_commit="$(git rev-parse HEAD)"
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] && grep -q '部署：启动检查' "$W/plan.out"; then echo "PASS plan 只改前端：统一启动检查"
else echo "FAIL plan 只改前端：期望退出码 0 与统一启动检查，实际 $rc：$(tail -n 3 "$W/plan.out")"; FAILED=1; fi
# 上版排队时已编完前端，随后又推了说明。只复用同一提交的版本，不能跳过 main 需要的工作流。
export QUEUE_HEAD=$fe_commit
printf '[[ $1 == "$QUEUE_HEAD" ]] || exit 1\necho v2020.1.1\n' >.github/scripts/panel-candidate.sh
echo note >docs/queue.md; git add docs/queue.md; git commit -qm docs; git push -q origin dev
bash "$RS" plan >"$W/plan.out"
if grep -qx "ship $fe_commit v2020.1.1" "$W/plan.out"; then echo 'PASS 说明尾提交复用前端候选'
else echo "FAIL 说明尾提交重编：$(tail -1 "$W/plan.out")"; FAILED=1; fi
bash "$RS" plan HEAD | grep -q "^ship $(git rev-parse HEAD) "
printf 'if [[ $1 == "$QUEUE_HEAD" ]]; then echo "::error::候选红了"; exit 1; fi\n' >.github/scripts/release-gate.sh
bash "$RS" plan | grep -q "^ship $(git rev-parse HEAD) "
git restore .github/scripts/release-gate.sh
mkdir -p .github/workflows; echo ci >.github/workflows/check.yml; git add .github/workflows/check.yml; git commit -qm ci; git push -q origin dev
bash "$RS" plan | grep -q "^ship $(git rev-parse HEAD) "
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
# 带新迁移、预测基准取决于一个只改前端还没结果的 Release（oracle 审查 2026-12-19）：它热切还是整包升级定不了回滚基准，
# 等它有结果；不带迁移的照样出。生产 v9.4，v9.5 只改前端、已发布
git tag v9.4; git tag -a prod/v9.4 -m ok v9.4; mkdir -p panel/frontend/src; echo f >>panel/frontend/src/f.tsx; git add -A; git commit -q -m fe-only
GIT_COMMITTER_DATE='2020-01-01T00:00:00Z' git tag -a v9.5 -m v9.5 HEAD; cp "$W/pkg/v7.tar.gz" "$W/pkg/v9.5.tar.gz"; echo v9.5 >"$W/last-release"
mkdir -p panel/internal/x; echo x >>panel/internal/x/c.go; git add -A; git commit -q -m go-after-fe; git push -q origin dev --tags
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ]; then echo "PASS plan 只改前端的上一版没结果、这一版不带迁移：照样出"
else echo "FAIL plan 只改前端的上一版没结果、不带迁移：期望 0，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
mkdir -p panel/db/migrations; echo m >panel/db/migrations/00010_fe.sql; git add -A; git commit -q -m mig-after-fe; git push -q origin dev
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 4 ] && grep -q '只改前端的 v9.5 还没有结果' "$W/plan.out"; then echo "PASS plan 带迁移、只改前端的上一版没结果：等它"
else echo "FAIL plan 带迁移、只改前端的上一版没结果：期望 4，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
git tag -a prod/v9.5 -m ok v9.5; git push -q origin prod/v9.5
rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?
if [ "$rc" = 0 ]; then echo "PASS plan 只改前端的上一版有了结果：出带迁移的下一版"
else echo "FAIL plan 只改前端的上一版有了结果：期望 0，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
git push -q origin :refs/tags/v9.4 :refs/tags/prod/v9.4 :refs/tags/prod/v9.5 :refs/tags/v9.5; git tag -d v9.4 prod/v9.4 prod/v9.5 v9.5 >/dev/null
rm "$W/pkg/v9.5.tar.gz"; echo v9 >"$W/last-release"
git revert --no-edit HEAD HEAD~1 HEAD~2 >/dev/null; git push -q origin dev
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
check_plan 随包轮次脚本 .agents/skills/prod-ops/node-round.sh
mkdir -p panel/internal/x panel/frontend/src .github/workflows
plan_rc() { local rc=0; bash "$RS" plan >"$W/plan.out" 2>&1 || rc=$?; echo "$rc"; }
only() { echo x >>"$1"; git add -A; git commit -q -m "$1"; git push -q origin dev; }
only docs/a.md; only .agents/skills/x/SKILL.md; only README.md; only panel/AGENTS.md
mkdir -p .agents/skills/prod-ops
only .agents/skills/prod-ops/node-round_test.sh
only panel/internal/x/x_test.go; only panel/frontend/src/a.test.ts; only .github/workflows/ci.yml
rc="$(plan_rc)"
if [ "$rc" = 3 ] && grep -q '只改了说明' "$W/plan.out"; then echo "PASS plan 只改说明与测试：退出码 3"
else echo "FAIL plan 只改说明与测试：期望退出码 3，实际 $rc：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
only .agents/skills/prod-ops/node-round.sh
rc="$(plan_rc)"
if [ "$rc" = 0 ] && grep -q '^ship ' "$W/plan.out"; then echo 'PASS plan 随包轮次脚本单独触发发版'
else echo "FAIL plan 漏发轮次脚本：$(tail -n 2 "$W/plan.out")"; FAILED=1; fi
git revert --no-edit HEAD >/dev/null; git push -q origin dev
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
# 跟进线程与核验结果（track/、checked/ 标签，xiaobai 12-12 定）：x1 → x2 → x3 三个版本，
#   old 在 TRACK_SINCE 之前；a 尾注 a1、x2 上核验过；b 尾注 a2 后登记接手 b2，没核验；c 是没尾注的 squash 合并、登记 c1、
#   在更新的 x3 上核验过；d 改了发布包却没有线程；e 只改说明、没有线程；f 尾注 f1、只在不含它的 x1 上「核验过」；
#   g 在 x3 里，x3 刚过观察窗口 30 分钟，还不到查的时候；h 与 a 同一个线程 a1，a1 只核了 a（12-12：不能顶替）；
#   l 在 CHECK_V2_SINCE 之前，按旧记法 checked/x2/<线程> 认；m 同样在它之前，用 verified 记了 ok（旧记法已没有命令能写，也要认）；p 只改节点端（pdnd），面板一侧不查，收轮（node/）后单独核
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
c_d="$(cm d .agents/skills/prod-ops/node-round.sh)"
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
GIT_COMMITTER_DATE="$(ago 10800)" git tag -a -m t "checked/x1/$(T f1)" x1
GIT_COMMITTER_DATE="$(ago 10800)" git tag -a -m t "checked/x2/$(T d1)" x2
git push -q origin 'refs/tags/prod*' "refs/tags/checked/x1/$(T f1)" "refs/tags/checked/x2/$(T d1)"
rc=0; out="$(bash "$RS" track "$c_c" "https://ampcode.com/threads/$(T c1)" '外部 PR #1' 2>&1)" || rc=$?
rc2=0; bash "$RS" track "$c_c" "$(T c1)" '再登记一次' >/dev/null 2>&1 || rc2=$?
if [ "$rc:$rc2" = 0:0 ] && [ "$out" = "track ${c_c:0:12} $(T c1)" ] && [ -n "$(git ls-remote --tags origin "track/${c_c:0:12}/$(T c1)")" ]; then echo "PASS track：登记推上去，重跑不出错"
else echo "FAIL track：$rc:$rc2：$out"; FAILED=1; fi
sleep 1   # 接手的登记比第一次登记晚（按登记时间取最后一个）
bash "$RS" track "$c_b" "$(T b2)" '接手：原线程不可用' >/dev/null
bash "$RS" verified "$c_a" panel x2 ok "$(T a1)" '上线时与 1 小时后都正常' >/dev/null
bash "$RS" verified "$c_c" panel x3 ok "$(T c1)" '正常' >/dev/null
bash "$RS" verified "$c_m" panel x2 ok "$(T a3)" 'CHECK_V2_SINCE 之前的提交也认 verified 的 ok' >/dev/null
vrc() { rc=0; bash "$RS" verified "$@" >/dev/null 2>&1 || rc=$?; echo "$rc"; }
if [ "$(vrc "$c_c" panel x9 ok "$(T c1)" 正常)" = 1 ] && [ "$(vrc "$c_c" panel x1 ok "$(T c1)" 正常)" = 1 ] \
  && [ "$(vrc "$c_p" panel x2 ok "$(T e1)" 正常)" = 1 ] && [ "$(vrc "$c_p" pdnd x2 ok "$(T e1)" 正常)" = 1 ] \
  && [ "$(vrc "$c_c" panel x2 fine "$(T c1)" 正常)" = 1 ]; then
  echo "PASS verified：没上过生产、不含这个提交、没改这种对象、节点没收轮、结果不认识的都不记"
else echo "FAIL verified：该拒的没拒"; FAILED=1; fi
git checkout -q -b local-only; c_x="$(cm x panel/internal/x/t.go)"; git checkout -q dev
rc=0; bash "$RS" track "$c_x" "$(T c1)" x >/dev/null 2>&1 || rc=$?
if [ "$rc" = 1 ]; then echo "PASS track：不在 origin/dev 上的提交不登记"; else echo "FAIL track：不在 dev 上的提交退出码 $rc"; FAILED=1; fi
got="$(bash "$RS" threads x1 x2 | paste -sd' ')"
if [ "$got" = "$(T e1) $(T a1) $(T a3) $(T d1) $(T f1) $(T c1) $(T b2)" ]; then echo "PASS threads：接手的线程顶替尾注、登记过的 squash 合并也在"
else echo "FAIL threads：$got"; FAILED=1; fi
got="$(bash "$RS" owners x1 x2 | paste -sd',')"
want="${c_p:0:12} $(T e1),${c_h:0:12} $(T a1),${c_m:0:12} $(T a3),${c_l:0:12} $(T d1),${c_f:0:12} $(T f1),${c_d:0:12} -,${c_c:0:12} $(T c1),${c_b:0:12} $(T b2),${c_a:0:12} $(T a1),${c_old:0:12} -"
if [ "$got" = "$want" ]; then echo "PASS owners：没有线程的写 -，只改说明的不列"; else echo "FAIL owners：期望「$want」，实际「$got」"; FAILED=1; fi
uv() { rc=0; got="$(bash "$RS" unverified 2>/dev/null | paste -sd',')" || rc=$?; }
uv
want="x2 ${c_b:0:12} panel missing $(T b2),x2 ${c_d:0:12} panel missing -,x2 ${c_f:0:12} panel missing $(T f1),x2 ${c_h:0:12} panel missing $(T a1)"
if [ "$rc" = 0 ] && [ "$got" = "$want" ]; then echo "PASS unverified：按提交与对象报，同一线程核了 a 不顶替 h，旧记法照认"
else echo "FAIL unverified：期望「$want」，实际 $rc「$got」"; FAILED=1; fi
first="$(bash "$RS" verified "$c_b" panel x2 no-traffic "$(T b2)" '健康，缺样本')"
uv
if [ "$rc" = 0 ] && [[ "$got" = "${want#*,}" ]] && [[ "$first" = *'retry-once' ]]; then echo 'PASS 无样本不接手，仍报其他漏检'
else echo "FAIL 无样本：$first $got"; FAILED=1; fi
second="$(bash "$RS" verified "$c_b" panel x3 no-traffic "$(T b2)" '换版仍缺样本')"
if [[ "$second" = *'stop' ]]; then echo 'PASS 换版不续约'; else echo "FAIL 换版：$second"; FAILED=1; fi
sleep 1
bash "$RS" verified "$c_b" panel x3 collect-failed "$(T b2)" '日志读不到' >/dev/null
uv
if grep -q "${c_b:0:12} panel collect-failed" <<<"$got"; then echo 'PASS 无样本后采集失败仍接手'; else echo "FAIL 采集失败：$got"; FAILED=1; fi
sleep 1
# 核出轻微缺陷不算通过，状态写最后记的结果；修好再记 ok 才清
bash "$RS" verified "$c_b" panel x2 minor-bug "$(T b2)" '按钮文案错位' >/dev/null
uv
if grep -q "x2 ${c_b:0:12} panel minor-bug" <<<"$got"; then echo "PASS unverified：minor-bug 不算核过"; else echo "FAIL unverified minor-bug：$got"; FAILED=1; fi
stamp="$(ago 0)"
GIT_COMMITTER_DATE="$stamp" bash "$RS" verified "$c_b" panel x2 severe-bug "$(T b2)" '确认故障' >/dev/null
GIT_COMMITTER_DATE="$stamp" bash "$RS" verified "$c_b" panel x3 no-traffic "$(T b1)" '迟到的无样本' >/dev/null
uv
if grep -q "${c_b:0:12} panel severe-bug" <<<"$got"; then echo 'PASS 跨版同秒无样本不能解除故障'; else echo "FAIL 故障被覆盖：$got"; FAILED=1; fi
sleep 1
bash "$RS" verified "$c_b" panel x2 ok "$(T b2)" '修了文案后正常' >/dev/null
# 节点一侧：收轮（node/）2 小时后才查
for v in x1 x2; do GIT_COMMITTER_DATE="$(ago 10800)" git tag -a -m t "node/$v" "$v"; done
git push -q origin refs/tags/node/x1 refs/tags/node/x2
uv
if grep -q "x2 ${c_p:0:12} pdnd missing $(T e1)" <<<"$got" && ! grep -q "${c_b:0:12}" <<<"$got"; then echo "PASS unverified：节点收轮后单独核，面板核过不算节点"
else echo "FAIL unverified 节点：$rc「$got」"; FAILED=1; fi
for c in "$c_d" "$c_f" "$c_h"; do bash "$RS" track "$c" "$(T e9)" '接手' >/dev/null; bash "$RS" verified "$c" panel x2 ok "$(T e9)" '接手核验正常' >/dev/null; done
bash "$RS" verified "$c_p" pdnd x2 ok "$(T e1)" '节点那一侧正常' >/dev/null
uv
if [ "$rc" = 3 ]; then echo "PASS unverified：每个提交与对象核完才清零"; else echo "FAIL unverified：核完后退出码 $rc「$got」"; FAILED=1; fi
# 打了 prod-guard/、升级线程断了没补 prod/ 的版本也在生产上：照样查；回滚了的（prod-failed/）不算生效
c_q="$(cm q panel/internal/x/t.go "$(T a1)")"; git tag x5; git push -q origin dev x5
GIT_COMMITTER_DATE="$(ago 10800)" git tag -a -m t prod-guard/x5 x5; git push -q origin refs/tags/prod-guard/x5
uv
if [ "$rc" = 0 ] && grep -q "x5 ${c_q:0:12} panel missing" <<<"$got"; then echo "PASS unverified：只有 prod-guard/ 的版本照样查"
else echo "FAIL unverified 只有 prod-guard：$rc「$got」"; FAILED=1; fi
bash "$RS" verified "$c_q" panel x5 no-traffic "$(T a1)" '守护期中无样本' >/dev/null
bash "$RS" verified "$c_q" panel x5 ok "$(T a1)" '守护期中正常' >/dev/null
git tag prod-failed/x5 x5; git push -q origin refs/tags/prod-failed/x5
uv
if [ "$rc" = 3 ]; then echo "PASS unverified：回滚了的版本不算生效"; else echo "FAIL unverified 回滚了的：$rc「$got」"; FAILED=1; fi
if bash "$RS" verified "$c_q" panel x5 ok "$(T a1)" '迟到的核验' >/dev/null 2>&1; then echo 'FAIL 已回滚仍能登记通过'; FAILED=1; fi
git tag x6; GIT_COMMITTER_DATE="$(ago 10000)" git tag -a -m t prod/x6 x6; git push -q origin x6 refs/tags/prod/x6
uv
if [ "$rc" = 0 ] && grep -q "x6 ${c_q:0:12} panel missing" <<<"$got"; then echo 'PASS 回滚再上线必须重新核验'
else echo "FAIL 回滚再上线漏核验 $rc「$got」"; FAILED=1; fi
again="$(bash "$RS" verified "$c_q" panel x6 no-traffic "$(T a1)" '重新上线后首次无样本')"
if [[ "$again" = *retry-once ]]; then echo 'PASS 回滚记录不占复查次数'; else echo "FAIL 回滚后复查：$again"; FAILED=1; fi
# 旧格式同样不能抵掉下一次上线。x3 未满两小时，另补一个满两小时的后续版本。
git tag prod-failed/x2 x2; git tag prod-failed/x3 x3
git push -q origin refs/tags/prod-failed/x2 refs/tags/prod-failed/x3
uv
if grep -q "x6 ${c_l:0:12} panel missing" <<<"$got"; then echo 'PASS 已回滚的旧核验失效'
else echo 'FAIL 已回滚的旧核验仍生效'; FAILED=1; fi
# 读不到就是出错（退出码 1），不能当成都核过了：prod/ 指向的版本标签没了
git tag prod/x8 x2; git push -q origin refs/tags/prod/x8
uv
if [ "$rc" = 1 ]; then echo "PASS unverified：读不到版本标签退出码 1"; else echo "FAIL unverified 读不到：退出码 $rc"; FAILED=1; fi
git push -q origin :refs/tags/prod/x8; git tag -d prod/x8 >/dev/null
# 核验标签不以 v 开头：version 只读到真版本号（v* 会跨 / 匹配，verified/ 这种前缀会混进来）
git tag v9.9.9 x2; git push -q origin v9.9.9
got="$(bash "$RS" version x2 2>&1 | paste -sd' ')"
if [ "$got" = v9.9.9 ]; then echo "PASS version：核验标签不混进版本号"; else echo "FAIL version 有核验标签时：$got"; FAILED=1; fi

# 新任务才登记，不把现有的待自然验证项当作待办。独立检查待办，避免老任务被重复通知。
rs() { bash "$RS" "$@"; }
empty_queue() { local status=0; rs pending || status=$?; [ "$status" = 3 ]; }
empty_queue
parent=$(cm parent panel/internal/x/t.go "$(T a1)")
agent=$(cm agent pdnd/node/t.go "$(T e1)")
dep=$(cm dependency panel/internal/x/t.go "$(T c1)")
git tag x10; git push -q origin dev x10
for tag in prod/x10 node-failed/x10; do GIT_COMMITTER_DATE="$(ago 10800)" git tag -am "节点验收：$(T d1)" "$tag" x10; git push -q origin "$tag"; done
empty_queue
rs follow "$parent"
rs follow "$agent"
rs follow "$agent"
[ "$(rs panel-status "$agent")" = 'node-only - - - - -' ]
rs pending | grep -Fx "x10 ${parent:0:12} panel missing $(T a1)"
rs verified "$parent" panel x10 no-traffic "$(T a1)" 等依赖
rs after "$parent" panel "$dep" panel
rs verified "$dep" panel x10 no-traffic "$(T c1)" 未验证
[ "$(rs pending)" = "x10 ${agent:0:12} pdnd partial $(T d1)" ]
if rs partial "$agent" x10 100 10 2 90; then exit 1; fi
rs partial "$agent" x10 100 10 0 90
rs partial "$agent" x10 100 8 2 90
rs partial "$agent" x10 100 8 2 90
marker="partial/${agent:0:12}/x10"
[ "$(git ls-remote --refs origin 'refs/tags/partial/*' | cut -f2)" = "refs/tags/$marker" ] || { echo 'FAIL 公开标签包含节点数量'; exit 1; }
[ "$(git for-each-ref --format='%(contents:subject)' "refs/tags/$marker")" = "$marker" ]
[ "$(vrc "$agent" pdnd x10 ok "$(T e1)" 仅部分)" = 1 ]
empty_queue
rs verified "$dep" panel x10 ok "$(T c1)" 依赖通过
rs track "$parent" "$(T e9)" 换人
ready=$(rs pending)
[[ $ready == "x10 ${parent:0:12} panel resume-"*" $(T e9)" ]]
[ "$(rs pending)" = "$ready" ]
watch_key=$(GITHUB_WORKFLOW='Release watch' rs unverified | awk '{print $1}' | sort -V | tail -1)
[[ $watch_key =~ ^zasync\.[0-9]+\.[a-f0-9]{12}$ ]]
read -r _ _ _ token _ <<<"$ready"
if rs receipt "$parent" panel "$token" >/dev/null 2>&1; then echo 'FAIL 未重核就能签收'; exit 1; fi
[ "$(rs pending)" = "$ready" ]
rs verified "$parent" panel x10 no-traffic "$(T e9)" 重核仍缺样本 "$token"
empty_queue
GIT_COMMITTER_DATE="$(ago 10800)" git tag -am "节点验收：$(T d2)" node/x10 x10; git push -q origin node/x10
[ "$(rs pending)" = "x10 ${agent:0:12} pdnd missing $(T d2)" ]
rs unverified | grep -Fx "x10 ${agent:0:12} pdnd missing $(T d2)"
rs verified "$agent" pdnd x10 ok "$(T d2)" 已收轮
empty_queue
git tag prod-failed/x10 x10; git push -q origin prod-failed/x10
if rs verified "$parent" panel x10 no-traffic "$(T e9)" 旧回执 "$token"; then exit 1; fi
empty_queue
git tag x11; git tag -am test prod/x11 x11; git push -q origin x11 prod/x11
rs verified "$dep" panel x11 ok "$(T c1)" 重上
again=$(rs pending)
[[ $again == "x11 ${parent:0:12} panel resume-"*" $(T e9)" && $again != *"$token"* ]]
if rs verified "$parent" panel x11 no-traffic "$(T e9)" 旧编号 "$token"; then exit 1; fi
rs verified "$parent" panel x11 ok "$(T e9)" 重核通过
empty_queue
echo 'PASS 新任务按依赖恢复、重复投递直到回执、部分验收不能顶替收轮，旧任务不进队列'
sample=$(cm sample panel/internal/x/t.go "$(T a1)")
git tag x12; git tag -am test prod/x12 x12; git push -q origin dev x12 prod/x12
wait_sample() { rs verified "$sample" panel x12 no-traffic "$(T a1)" 待样本 sample; }
if wait_sample <<<task:notify:scan; then exit 1; fi
rs follow "$sample"
if wait_sample <<<'route:GET:/v1/test?token'; then exit 1; fi
wait_sample <<<task:notify:scan | grep -Fx wait-sample
row=$(rs samples); [[ $row =~ ^[a-f0-9]{16}\.de5eeb2f137f77ab\.[0-9]{10}$ ]]
id=${row%%.*}
[ "$(rs samples "$id")" = "x12 ${sample:0:12} panel sample.$id $(T a1)" ]
wait_sample <<<route:GET:/v1/orders/:id
[[ $(rs samples) == *.ea93f3d6ad230ff3.* ]]
if rs samples "$id"; then exit 1; fi
wait_sample <<<'node:fixture'
[[ $(rs samples) == *.$(printf node:fixture | sha256sum | head -c16).* ]]
git tag prod-failed/x12 x12; git push -q origin prod-failed/x12
[ -z "$(rs samples)" ]
echo 'PASS 仅新任务可等样本，核验更新和回滚后旧提醒失效'

# 原线程不再运行。只从远端历史重建交付清单，由新负责人接手。
task=$(cm receipts panel/internal/x/t.go "$(T a1)")
git tag x13; git tag -am handoff prod-start/x13 x13
git push -q origin dev x13 prod-start/x13
rs follow "$task"
rs track "$task" "$(T e9)" 接手
git clone -q -b dev "$W/origin.git" "$W/recovered"
cd "$W/recovered"
ledger() { rs panel-receipts | grep -F " ${task:0:12} "; }
# 面板已认领且本机成功，值班关闭时 ok 和 stuck 都未入队。远端只有交接和认领。
git tag -am 'panel-pull-v1 test/pandora x12 x13' prod-claim/x13-1 x13
git push -q origin prod-claim/x13-1
before=$(git ls-remote --refs origin)
status_of_task() { rs panel-status "${task:0:12}"; }
[ "$(status_of_task)" = "waiting x13 missing - $(T e9) follow" ]
[ "$(ledger)" = "x13 ${task:0:12} unknown missing pending" ]
[ "$(ledger)" = "x13 ${task:0:12} unknown missing pending" ]
empty_queue
[ "$before" = "$(git ls-remote --refs origin)" ]
git tag -am ok prod/x13 x13; git push -q origin prod/x13
[ "$(ledger)" = "x13 ${task:0:12} online missing pending" ]
rs verified "$task" panel x13 no-traffic "$(T e9)" 待样本 sample <<<task:notify:scan
row=$(rs samples); id=${row%%.*}
[ "$(rs samples "$id")" = "x13 ${task:0:12} panel sample.$id $(T e9)" ]
if rs verified "$task" panel x13 ok "$(T a1)" 迟到; then exit 1; fi
[ "$(ledger)" = "x13 ${task:0:12} online received no-traffic" ]
rs verified "$task" panel x13 ok "$(T e9)" 真实样本
rs verified "$task" panel x13 ok "$(T e9)" 真实样本
if rs verified "$task" panel x13 no-traffic "$(T e9)" 迟到的无样本; then exit 1; fi
[ "$(ledger)" = "x13 ${task:0:12} online received ok" ]
[ -z "$(rs samples)" ]
git tag prod-failed/x13 x13; git push -q origin prod-failed/x13
[ "$(status_of_task)" = "failed x13 missing - $(T e9) follow" ]
[ "$(ledger)" = "x13 ${task:0:12} failed invalid pending" ]
git tag x14; git tag -am ok prod/x14 x14; git push -q origin x14 prod/x14
[ "$(status_of_task)" = "online x14 missing - $(T e9) follow" ]
[ "$(ledger)" = "x14 ${task:0:12} online missing pending" ]
git tag x15; git tag -am ok prod/x15 x15; git push -q origin x15 prod/x15
rs verified "$task" panel x15 no-traffic "$(T e9)" 仍缺样本 sample <<<task:notify:scan
row=$(rs samples)
local_ok="checked/${task:0:12}/panel/x15/2-ok"
git tag -am "ok $(T e9)" "$local_ok" "$task"
if [ "$(ledger)" != "x15 ${task:0:12} online received no-traffic" ] || [ "$(rs samples)" != "$row" ]; then echo 'FAIL 本地未推回执污染清单'; FAILED=1; fi
git tag -d "$local_ok"
if rs verified "$task" panel x14 collect-failed "$(T e9)" 旧版采集失败; then echo 'FAIL 旧版采集失败覆盖新回执'; FAILED=1; fi
if rs verified "$task" panel x14 ok "$(T e9)" 旧版通过; then exit 1; fi
# 模拟仍在用旧客户端的迟到写入。
stale="checked/${task:0:12}/panel/x14/3-ok"
GIT_COMMITTER_DATE="$(ago -60)" git tag -am "ok $(T e9)" "$stale" "$task"
git push -q origin "$stale"
[ "$(rs samples)" = "$row" ]
[ "$(ledger)" = "x15 ${task:0:12} online received no-traffic" ]
echo 'PASS 归档后重建，交接不算上线，回执不算通过，拒绝旧负责人，回滚撤销通过'
[ "$(status_of_task)" = "online x15 no-traffic x15 $(T e9) follow" ]
note=$(cm note docs/test.md)
mixed=$(cm mixed nodeapi/message.proto "$(T a1)")
if rs panel-status "$mixed"; then exit 1; fi
git push -q origin dev
[ "$(rs panel-status "$note")" = 'no-release - - - - -' ]
[ "$(rs panel-status "$mixed")" = "waiting - missing - $(T a1) untracked" ]
rs follow "$mixed"
git tag x16; git tag prod-guard/x16; git push -q origin x16 prod-guard/x16
rs verified "$mixed" panel x16 ok "$(T a1)" 真实样本
[ "$(rs panel-status "$mixed")" = "online x16 ok x16 $(T a1) follow" ]
git tag x17; git tag prod/x17; git push -q origin x17 prod/x17
[ "$(rs panel-status "$mixed")" = "online x17 ok x16 $(T a1) follow" ]
echo 'PASS 按提交查远端面板状态，区分实际候选与核验版本、节点和无需发布'
exit "$FAILED"
