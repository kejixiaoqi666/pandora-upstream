#!/usr/bin/env bash
# prod-upgrade.sh 的契约用例：假 ssh 把远端命令在本机的假面板机上跑（真 node-round.sh 在 NODE_ROUND_SANDBOX 里、假 pandora fleet、
# 假 psql.sh），假 sleep 让面板机每次「等一会儿」就 tick 一下，不连生产。
# 管：status 列出没升的与原因；plan nodes 按名字点名（含糊的拒绝）、--except 进暂不升名单、点到暂不升名单的阻塞、夜里阻塞；
# 待恢复清单在 status 里列出、挡住节点计划，revert-clear 移出；apply 只认没过期、没执行过的计划，节点端与计划锁定的不同退出码 8、什么都不动；点名升级经面板机的同一个执行程序下发、
# 逐台结果、绿 30 分钟前以 5 返回；--hold-rest 暂停自动开轮；resume 给没升全的出接着做的计划；unskip 移出名单。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
PU="${PROD_UPGRADE_SH:-$HERE/prod-upgrade.sh}"
NR="$HERE/node-round.sh"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
fail() { printf 'prod-upgrade test: FAIL %s\n' "$*" >&2; [ ! -f "$W/out" ] || tail -n 30 "$W/out" >&2; exit 1; }
SB="$W/sb" G="$W/sb/var/lib/pandora-node-round"
mkdir -p "$W/bin" "$SB/opt/pandora/deploy" "$SB/opt/pandora/pdnd-dist" "$SB/opt/pandora/bin" "$SB/run" "$SB/var/lib/pandora-upgrade/tool" "$W/probe" "$G/samples"
A=0190a0b1-0000-7000-8000-00000000000a B=0190a0b1-0000-7000-8000-00000000000b
C=0190a0b1-0000-7000-8000-00000000000c D=0190a0b1-0000-7000-8000-00000000000d
# 「现在」是今天北京时间 10:00（node-round.sh 的 NODE_ROUND_NOW，prod-upgrade.sh 的 PANDORA_RELEASE_BJ_TIME）
NOW=$(TZ=Asia/Shanghai date -d "$(TZ=Asia/Shanghai date +%F) 10:00" +%s)
export FAKE="$W" SB NR NODE_ROUND_NOW="$NOW" NODE_ROUND_PROBE_DIR="$W/probe" PANDORA_RELEASE_BJ_TIME=10:00 \
  PANDORA_PROD_UPGRADE_STATE="$W/plans" PANDORA_DEPLOY_PAUSE_ENV="$W/auto-release.env" PANDORA_PROD_UPGRADE_POLL=1 PANDORA_PROD_UPGRADE_WAIT=60 AMP_CURRENT_THREAD_ID=T-test PATH="$W/bin:$PATH"

printf 'AUTO_RELEASE=on\n' >"$W/auto-release.env"
printf 'PANDORA_RELEASE_VERSION=v2\n' >"$SB/opt/pandora/release.env"
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
# 取样：最近 30 分钟每分钟一点（开点名升级要 20 个点），四台都正常
awk -v n="$NOW" -v a="$A" -v b="$B" -v c="$C" -v d="$D" -v g="$G/samples" 'BEGIN {
  for (t = n - 1740; t <= n; t += 60) { f = g "/h" int(t / 3600) ".tsv"
    printf "%d\t%s\t1\t2\t100\t500\t1000\t1\n%d\t%s\t1\t1\t80\t400\t800\t1\n%d\t%s\t1\t2\t100\t500\t1000\t1\n%d\t%s\t1\t1\t90\t450\t900\t1\n", t, a, t, b, t, c, t, d >> f } }'
printf '%s\t1\t2\t100\t500\t1000\t1\n%s\t1\t1\t80\t400\t800\t1\n%s\t1\t2\t100\t500\t1000\t1\n%s\t1\t1\t90\t450\t900\t1\n' "$A" "$B" "$C" "$D" >"$W/rows"
cat >"$SB/opt/pandora/deploy/psql.sh" <<'EOF'
#!/usr/bin/env bash
case "$*" in *"FROM nodes"*) exit 0 ;; esac
cat "$FAKE/rows"
EOF
chmod 0755 "$SB/opt/pandora/deploy/psql.sh"
# 假 pandora fleet：服务器在 state.json；发出去的那台下一次列表就升上了（outcome 改结局）
cat >"$SB/opt/pandora/bin/pandora" <<'PY'
#!/usr/bin/env python3
import json, os, sys
F = os.environ["FAKE"] + "/state.json"
st = json.load(open(F)); a = sys.argv[1:]
if a[:2] == ["fleet", "servers"]:
    for s in st["servers"]:
        if s.get("last") == "sent":
            o = st.get("outcome", {}).get(s["id"], "succeeded"); s["last"] = o
            if o == "succeeded": s["ver"], s["avail"] = st["target"], "up_to_date"
        print("\t".join([s["id"], s["name"], s.get("online", "online"), s["ver"], "2", "2", s["avail"], st["target"],
                         s.get("last", "-"), "-", st["target"] if s.get("last") else "-", "-"]))
elif a[:2] == ["fleet", "upgrade"]:
    open(os.environ["FAKE"] + "/events", "a").write("upgrade " + " ".join(a[2:]) + "\n")
    for i in a[2:]:
        next(x for x in st["servers"] if x["id"] == i)["last"] = "sent"; print("%s\tsent\t%s" % (i, st["target"]))
else: sys.exit("fake pandora: " + " ".join(a))
json.dump(st, open(F, "w"))
PY
chmod 0755 "$SB/opt/pandora/bin/pandora"
fleet_state() {
  jq -n --arg a "$A" --arg b "$B" --arg c "$C" --arg d "$D" --argjson x "${1:-{\}}" '{target: "v9", servers: [
    {id: $a, name: "台湾家宽1-bage"}, {id: $b, name: "日本家宽sonet"}, {id: $c, name: "香港hkt2-vv"}, {id: $d, name: "华为曼谷"}]
    | map(. + {ver: "v8", avail: "available"})} * $x' >"$W/state.json"
  : >"$W/events"
}
# 假 ssh：面板机上的路径换进沙盒，node-round.sh 换成本检出的（NODE_ROUND_SANDBOX 下跑）
cat >"$W/bin/ssh" <<'EOF'
#!/usr/bin/env bash
while [ "${1:-}" != prod ]; do shift; done; shift
cmd="$*"
cmd="${cmd//\/var\/lib\/pandora-upgrade\/tool\/node-round.sh/$NR}"
cmd="${cmd//\/var\/lib\/pandora-upgrade/$SB/var/lib/pandora-upgrade}"
cmd="${cmd//\/opt\/pandora/$SB/opt/pandora}"
NODE_ROUND_SANDBOX="$SB" exec bash -c "$cmd"
EOF
cat >"$W/bin/scp" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE/scp.log"
a=(); for x in "$@"; do [ "$x" = -q ] || a+=("$x"); done
d="${a[-1]#prod:}"; cp -- "${a[@]:0:${#a[@]}-1}" "${d//\/var\/lib\/pandora-upgrade/$SB/var/lib/pandora-upgrade}"
EOF
# 面板机上没有在跑的升级单元
printf '#!/usr/bin/env bash\nexit 0\n' >"$W/bin/systemctl"
printf '#!/usr/bin/env bash\ncase "$*" in "release view"*) echo v2 ;; "release download"*) echo sums ;; esac\n' >"$W/bin/gh"
# 等一会儿 = 面板机的定时器跑一次 tick
printf '#!/usr/bin/env bash\nNODE_ROUND_SANDBOX="$SB" bash "$NR" tick >>"$FAKE/ticks.log" 2>&1 || true\n' >"$W/bin/sleep"
chmod 0755 "$W/bin"/*
run() { local rc=0; bash "$PU" "$@" >"$W/out" 2>&1 || rc=$?; return "$rc"; }
plan_id() { sed -n 's/^计划号：\(p[0-9a-f]*\).*/\1/p' "$W/out"; }

fleet_state

# 1. status：面板版本、节点按版本分组、还没升的逐台列出
run status || fail "1: status 应正常"
grep -q '面板：生产 v2；最新 Release v2，已是最新' "$W/out" && grep -q '还没升到 v9 的 4 台' "$W/out" && grep -q '华为曼谷（v8）：可升' "$W/out" \
  || fail "1: status 内容不对"
grep -q '暂停：出包 照常；部署 照常；节点放量 照常' "$W/out" || fail "1: status 应列三档暂停"
printf 'RELEASE_PAUSED=1\nDEPLOY_PAUSED=1\n' >"$W/auto-release.env"
run status; grep -q '暂停：出包 停着；部署 停着' "$W/out" || fail "1: 两档都停时 status 应写明"
printf 'AUTO_RELEASE=on\n' >"$W/auto-release.env"

# 2. plan nodes：名字含糊拒绝；点名三台、排除曼谷；夜里阻塞
rc=0; run plan nodes 家宽 || rc=$?
[ "$rc" = 1 ] && grep -q '对上了 2 台' "$W/out" || fail "2: 含糊的名字应拒绝：$rc"
PANDORA_RELEASE_BJ_TIME=23:10 run plan nodes 台湾 && fail "2: 夜里不该出计划" || true
grep -q '夜里' "$W/out" && [ -z "$(plan_id)" ] || fail "2: 夜里应写明阻塞、不出计划号"
run plan nodes 台湾 日本 香港 --except 曼谷 --hold-rest || fail "2: 点名三台应出计划"
grep -q '目标版本：v9（发版序号 9' "$W/out" && grep -q '范围：3 台' "$W/out" && grep -q '排除：华为曼谷（写进暂不升名单' "$W/out" \
  && grep -q '^之后：' "$W/out" || fail "2: 计划内容不对"
P1="$(plan_id)"; [ -n "$P1" ] || fail '2: 应有计划号'

# 3. 节点端换了（同一份源码重新编，序号不变）：apply 退 8、什么都没动
cp "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" "$W/man"
printf '{"version":"v9b","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
rc=0; run apply "$P1" || rc=$?
[ "$rc" = 8 ] && grep -q '同一份节点端源码重新编的' "$W/out" && [ ! -e "$G/round.env" ] && [ ! -s "$G/skip.tsv" ] && [ ! -s "$W/events" ] \
  || fail "3: 版本变了应退 8、不排除、不下发：$rc"
cp "$W/man" "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
rc=0; run apply "$P1" || rc=$?; [ "$rc" = 1 ] && grep -q '已经执行过' "$W/out" || fail "3: 执行过的计划不能再用：$rc"

# 4. 点名升级：曼谷进暂不升名单，其余暂停自动开轮，一步下发三台，逐台结果，绿满之前以 5 返回
run plan nodes 台湾 日本 香港 --except 曼谷 --hold-rest; P2="$(plan_id)"
rc=0; run apply "$P2" || rc=$?
[ "$rc" = 5 ] || fail "4: 都升上了应以 5 返回：$rc"
[ "$(cat "$W/events")" = "upgrade $A $B $C" ] || fail "4: 应一步下发三台：$(cat "$W/events")"
grep -q '台湾家宽1-bage：v9，在线，最近一次升级 succeeded' "$W/out" || fail "4: 应列逐台结果"
grep -qx "$D.*" "$G/skip.tsv" && [ -f "$G/pause.env" ] && [ "$(awk -F= '$1 == "KIND" { print $2 }' "$G/round.env")" = manual ] \
  || fail "4: 曼谷应进暂不升名单、暂停自动开轮、轮次是点名升级"
run status; grep -q '轮次：点名升级，节点端 v9' "$W/out" && grep -q '暂不升名单：华为曼谷' "$W/out" && grep -q '节点暂停自动开轮：是' "$W/out" \
  || fail "4: status 应报点名升级、暂不升名单与暂停"

# 5. 一轮在进行时再出计划：阻塞；点到暂不升名单里的：阻塞
rc=0; run plan nodes 曼谷 || rc=$?
[ "$rc" = 9 ] && grep -q '已有一轮在进行' "$W/out" && grep -q '在暂不升名单里' "$W/out" || fail "5: 应列出两条阻塞：$rc"

# 6. 收轮后 resume：上一次点名升级里有一台没升上（日本），给它出接着做的计划；unskip 移出名单
NODE_ROUND_SANDBOX="$SB" bash "$NR" end failed '测试' >/dev/null
jq --arg b "$B" '(.servers[] | select(.id == $b)) |= (.ver = "v8" | .avail = "available" | .last = "rolled_back")' "$W/state.json" >"$W/s" && mv "$W/s" "$W/state.json"
run resume || fail "6: resume 应出计划"
grep -q '还有 1 台没升到 v9' "$W/out" && grep -q '范围：1 台：日本家宽sonet' "$W/out" && [ -n "$(plan_id)" ] || fail "6: resume 应只接着升日本"
run unskip 曼谷 && [ ! -s "$G/skip.tsv" ] || fail "6: unskip 应移出暂不升名单"
# skip：不出计划直接写进暂不升名单，原因原样带上（带空格、引号、$ 也不被远端的 shell 拆开或执行）；没给原因退 64
rc=0; run skip 曼谷 || rc=$?; [ "$rc" = 64 ] && [ ! -s "$G/skip.tsv" ] || fail "6: skip 没给原因应退 64：$rc"
run skip 曼谷 --why "疑似被入侵 停机重装 \"x\" \$(touch $W/pwned)" \
  && awk -F '\t' -v d="$D" -v w="疑似被入侵 停机重装 \"x\" \$(touch $W/pwned)" '$1 == d && $4 == w { f = 1 } END { exit !f }' "$G/skip.tsv" \
  && [ ! -e "$W/pwned" ] || fail "6: skip 应写进暂不升名单并原样带上原因：$(cat "$G/skip.tsv")；$(cat "$W/out")"
run unskip 曼谷 && [ ! -s "$G/skip.tsv" ] || fail "6: skip 之后 unskip 应移出"

# 7. 面板计划锁定的生产版本变了：退 8，不调 deploy.sh
install -d -m 0700 "$W/plans"
printf 'CREATED=%s\nKIND=panel\nFROM=v1\nVERSION=v3\n' "$(date +%s)" >"$W/plans/p1234.env"
rc=0; run apply p1234 || rc=$?; [ "$rc" = 8 ] && grep -q '出计划时生产是 v1' "$W/out" || fail "7: 生产版本变了应退 8：$rc"
printf 'CREATED=%s\nKIND=panel\n' "$(( $(date +%s) - 8000 ))" >"$W/plans/p5678.env"
rc=0; run apply p5678 || rc=$?; [ "$rc" = 1 ] && grep -q '超过两小时' "$W/out" || fail "7: 过期的计划应拒绝：$rc"

# 8. 运维项目的 NODE_SKIP_IDS（曼谷）：出计划时当作已排除、点名它就阻塞；apply 开轮时写进面板机的暂不升名单；unskip 不动它
NODE_ROUND_SANDBOX="$SB" bash "$NR" end ok >/dev/null 2>&1 || true
rm -f "$G/skip.tsv" "$G/pause.env"; fleet_state
export NODE_SKIP_IDS="$D"
rc=0; run plan nodes 曼谷 || rc=$?
[ "$rc" = 9 ] && grep -q '华为曼谷 在暂不升名单里' "$W/out" || fail "8: 点名 NODE_SKIP_IDS 里的应阻塞：$rc"
run plan nodes all --retry '测试里记的失败' || fail "8: plan nodes all 应出计划"
grep -q '范围：3 台还没升' "$W/out" && ! grep -q '范围：.*华为曼谷' "$W/out" && grep -q '排除：持续排除 华为曼谷' "$W/out" || fail "8: 范围不该含曼谷、排除里要写明"
P8="$(plan_id)"
# 出计划后项目变量没了：照计划排除
unset NODE_SKIP_IDS; run apply "$P8" || fail "8: apply 应开轮"; export NODE_SKIP_IDS="$D"
grep -q "^$D" "$G/skip.tsv" && [ "$(awk -F= '$1 == "KIND" { print $2 }' "$G/round.env")" = auto ] || fail "8: 开轮时应把曼谷写进暂不升名单"
rc=0; run unskip 曼谷 || rc=$?
[ "$rc" = 1 ] && grep -q 'NODE_SKIP_IDS' "$W/out" && grep -q "^$D" "$G/skip.tsv" || fail "8: unskip 不该动 NODE_SKIP_IDS 里的：$rc"
# 出计划后才把点名的那台加进项目变量：面板机持锁拒绝，什么都不改
NODE_ROUND_SANDBOX="$SB" bash "$NR" end ok >/dev/null 2>&1; NODE_ROUND_SANDBOX="$SB" bash "$NR" skip del <<<"$D" >/dev/null
unset NODE_SKIP_IDS; fleet_state; run plan nodes 曼谷; P9="$(plan_id)"; [ -n "$P9" ] || fail "8: 没有项目变量时点名曼谷应出计划"
export NODE_SKIP_IDS="$D"; : >"$W/events"
rc=0; run apply "$P9" || rc=$?
[ "$rc" != 0 ] && [ ! -e "$G/round.env" ] && [ ! -s "$W/events" ] && ! grep -q "^$D" "$G/skip.tsv" || fail "8: 点名与持续排除重叠应拒绝、什么都不改：$rc"
unset NODE_SKIP_IDS
# 没设项目变量时照常（set -u 下不报未绑定）
run status || fail "8: 没有 NODE_SKIP_IDS 时 status 应正常"

# 9. 冻结（面板自动回滚后 upgrade.sh 写的 freeze）：status 列出来；节点计划阻塞
NODE_ROUND_SANDBOX="$SB" bash "$NR" end ok >/dev/null 2>&1 || true
rm -f "$G/skip.tsv" "$G/pause.env"; fleet_state
mkdir -p "$SB/var/lib/pandora-upgrade"; printf 'kind=rolled-back\nversion=v2026.12.9\nid=fz1\nreason=示例\n' >"$SB/var/lib/pandora-upgrade/freeze"
run status || fail "9: status 应正常"
grep -q '冻结：rolled-back v2026.12.9（冻结号 fz1，示例）' "$W/out" || fail "9: status 应列出冻结"
rc=0; run plan nodes all || rc=$?
[ "$rc" = 9 ] && grep -q '冻结中' "$W/out" || fail "9: 冻结中节点计划应阻塞：$rc"
rm -f "$SB/var/lib/pandora-upgrade/freeze"

# 10. 待恢复清单（面板机定向退回）：status 列出、有交值班的以 3 结束；清单不空节点计划阻塞；revert-clear 要原因、移出后照常
printf '%s\twait\t%s\t-\t2\t1\t%s\t-\t判坏：在跑的节点掉了\n%s\tgaveup\t%s\t-\t1\t0\t-\t-\t经通道退不了（nothing_to_revert）\n' \
  "$A" "$NOW" "$NOW" "$D" "$NOW" >"$G/revert.tsv"
printf '%s\t%s\tadd\t判坏\n%s\t%s\tgaveup\t退不了\n' "$NOW" "$A" "$NOW" "$D" >"$G/revert-log.tsv"
rc=0; run status || rc=$?
[ "$rc" = 3 ] && grep -q '待恢复清单（面板机在定向退回、核对四项）：台湾家宽1-bage、华为曼谷' "$W/out" \
  && grep -q '退不回来、交值班：华为曼谷：经通道退不了（nothing_to_revert）' "$W/out" && grep -q '华为曼谷 退不回来、交值班' "$W/out" \
  || fail "10: status 应列出待恢复清单、以 3 结束：$rc"
rc=0; run plan nodes all || rc=$?
[ "$rc" = 9 ] && grep -q '待恢复清单还有' "$W/out" || fail "10: 清单不空节点计划应阻塞：$rc"
rc=0; run revert-clear 曼谷 || rc=$?; [ "$rc" = 64 ] && grep -q "^$D" "$G/revert.tsv" || fail "10: revert-clear 没给原因应退 64：$rc"
run revert-clear 曼谷 台湾 --why '机器重装了' && [ ! -s "$G/revert.tsv" ] || fail "10: revert-clear 应移出：$(cat "$G/revert.tsv")"
run status || fail "10: 清单空了 status 应正常"
# 11. 面板机上的 node-round.sh 只经发版换新：status、plan、节点的 apply、revert-clear 都不推本检出的脚本（12-12 停在 dev 的检出
# 跑 status 把没发版的推上了生产）
[ ! -s "$FAKE/scp.log" ] || fail "11: 面板升级以外的子命令不该推脚本：$(cat "$FAKE/scp.log")"

printf 'prod-upgrade test: PASS\n'
