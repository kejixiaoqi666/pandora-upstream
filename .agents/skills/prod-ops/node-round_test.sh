#!/usr/bin/env bash
# node-round.sh 的契约用例：NODE_ROUND_SANDBOX 下造面板机的目录，假 psql.sh 按 $W/rows 答取样（每行：id 在线 在跑节点 在线用户 连接 发送
# [在线机器数]），NODE_ROUND_NOW 换「现在」，探测站的结果放在 NODE_ROUND_PROBE_DIR/nodes.tsv。
# 管：变更标记的租约；一直取样（按小时分文件、留 8 天）；开轮锁定 pdnd-dist、失败过一次要 --retry 写明原因、两次不再开；
# 不要求攒历史取样；健康闸只判已升完的步，失联、缺样或对照异常只暂停，程序故障有证据才定向退回。
# 面板升级时只有重启的那一段不计数，变更没完时的硬故障先只暂停；收轮 failed 记下序号与原因并换上轮次期间面板带来的新包。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
NR="${NODE_ROUND_SH:-$HERE/node-round.sh}"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
SB="$W/sb"
fail() { printf 'node-round test: FAIL %s\n' "$*" >&2; [ ! -f "$W/out" ] || tail -n 20 "$W/out" >&2; exit 1; }

A=0190a0b1-0000-7000-8000-00000000000a   # 先升的
B=0190a0b1-0000-7000-8000-00000000000b   # 先升的
C=0190a0b1-0000-7000-8000-00000000000c   # 对照
D=0190a0b1-0000-7000-8000-00000000000d   # 对照
mkdir -p "$SB/opt/pandora/deploy" "$SB/opt/pandora/pdnd-dist" "$SB/run" "$SB/var/lib/pandora-upgrade" "$W/probe"
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
cat >"$SB/opt/pandora/deploy/psql.sh" <<EOF
#!/usr/bin/env bash
[[ "\${PGOPTIONS:-}" == *default_transaction_read_only=on* ]] || { echo 'not read-only' >&2; exit 9; }
[ ! -f "$W/psql_fail" ] || exit 2
case "\$*" in
  *"/* gate evidence */"*) cat "$W/evidence" 2>/dev/null; exit 0 ;;
  *"/* probe names */"*) cat "$W/node_names" 2>/dev/null; exit 0 ;;
esac
cat "$W/rows"
EOF
chmod 0755 "$SB/opt/pandora/deploy/psql.sh"
G="$SB/var/lib/pandora-node-round"
M="$SB/var/lib/pandora-upgrade/change-in-progress"
T=$(( ($(date +%s) / 3600) * 3600 ))   # 「现在」从整点起，一分钟一分钟往前走
rows() { printf '%s\n' "$@" | tr ' ' '\t' >"$W/rows"; }
run() { local rc=0; NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" "$@" >"$W/out" 2>&1 || rc=$?; return "$rc"; }
tick() { T=$((T + 60)); run tick; }
manifest_sha() { sha256sum "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" | cut -c1-64; }
start_plan() { run publish start T-x --pin v9 9 "$(manifest_sha)" "$@"; }
ticks() { local i; for ((i = 0; i < $1; i++)); do tick; done; }
verdict() { kv "$G/gate.env" VERDICT; }
kv() { awk -v k="$2" 'index($0, k "=") == 1 { v = substr($0, length(k) + 2) } END { print v }' "$1"; }
marker() { printf 'kind=%s\nversion=x\nstarted=2026-12-10T00:00:00Z\nuntil=%s\nthread=T-x\n' "$1" "$(date -u -d "@$(( T + $2 ))" +%FT%TZ)" >"$M"; }
ALL_OK=("$A 1 2 100 500 1000000" "$B 1 1 80 400 800000" "$C 1 2 100 500 1000000" "$D 1 1 90 450 900000")
# fresh：清掉轮次与样本，按 ALL_OK 攒 30 分钟，开轮，A、B 记为第 1 步并升完
fresh() {
  rm -rf "$G"; rows "${@:-${ALL_OK[@]}}"
  ticks 30; start_plan || fail "fresh: 开轮应成功"
  printf '%s\n%s\n' "$A" "$B" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" wave 1 >"$W/out" 2>&1 || fail 'fresh: 记第 1 步应成功'
  run wave-done 1 || fail 'fresh: wave-done 应成功'
}

# 凭据轮换：A、B 已升，C 仍在旧版。同一探测站三台一起失败，真实流量正常。
printf '%s\ta\n%s\tb\n%s\tc\n' "$A" "$B" "$C" >"$W/node_names"
printf '%s\t%s\tok\n' a "$T" b "$T" c "$T" >"$W/probe/nodes.tsv"
fresh
for n in a b c; do printf '%s\t%s\tfail\n' "$n" "$((T+120))" "$n" "$((T+240))"; done >>"$W/probe/nodes.tsv"
T=$((T+180)); tick
cat "$G/gate.env"
[ "$(verdict)" = hold ] && [ ! -s "$G/revert.tsv" ] && [ ! -s "$G/failed-serials" ] || fail '旧凭据不应判坏'
rm -f "$W/node_names"; tick
[ "$(verdict)" = hold ] && grep -q '名单缺失' "$G/gate.env" || fail '丢失名单不能记绿'
printf 'BAD_IDS=%s,%s\n' "$A" "$B" >>"$G/round.env"; tick
[ "$(verdict)" = hold ] && [ ! -s "$G/failed-serials" ] && [ ! -s "$G/revert.tsv" ] || fail '不能沿用旧判据自动退回'
rm -rf "$G"; rm -f "$W/node_names" "$W/probe/nodes.tsv"

# 1. 租约：升级锁被占 → 忙；面板标记没到期 → 忙；过期的 → 写上 node-wave
( exec 9>"$SB/run/pandora-upgrade.lock"; flock 9; sleep 3 ) & sleep 0.5
rc=0; run lease node-wave 70 v9 T-x || rc=$?
[ "$rc" = 6 ] || fail "1: 升级锁被占时应退 6，实际 $rc"
wait
marker panel 1200
rc=0; run lease node-wave 70 v9 T-x || rc=$?
[ "$rc" = 6 ] && [ "$(kv "$M" kind)" = panel ] || fail "1: 面板标记没到期应退 6 且不动标记，实际 $rc"
marker panel -60
run lease node-wave 70 v9 T-x || fail '1: 过期的标记应当没有'
[ "$(kv "$M" kind)" = node-wave ] || fail "1: 标记不对：$(cat "$M")"
run unlease && [ ! -e "$M" ] || fail '1: unlease 应删掉 node-wave 标记'

# 2. 一直取样：没有轮次也取，按小时分文件；8 天前的文件换小时时删掉
rows "${ALL_OK[@]}"
mkdir -p "$G/samples"; old=$(( T / 3600 - 200 )); : >"$G/samples/h$old.tsv"; : >"$G/samples/h$(( T / 3600 - 100 )).tsv"
T=$((T - 60)); tick
[ ! -e "$G/round.env" ] && [ "$(wc -l <"$G/samples/h$((T / 3600)).tsv")" = 4 ] || fail "2: 没有轮次也该取样"
[ ! -e "$G/samples/h$old.tsv" ] && [ -e "$G/samples/h$(( T / 3600 - 100 )).tsv" ] || fail '2: 只删 8 天前的样本'
run status && grep -q '^ROUND=none' "$W/out" && grep -q '^SAMPLE_AT=' "$W/out" || fail "2: status 应报取样：$(cat "$W/out")"

# 3. 开轮：不要求攒历史取样（用户 12-13 定）；锁定 pdnd-dist、记版本与序号；不重复开；面板升级在跑不开
rm -rf "$G"; rows "${ALL_OK[@]}"; tick
( exec 9>"$SB/run/pandora-upgrade.lock"; flock 9; sleep 3 ) & sleep 0.5
rc=0; start_plan || rc=$?
[ "$rc" = 6 ] && [ ! -e "$G/round.env" ] || fail "3: 面板升级在跑时不该开轮（应退 6），实际 $rc"
wait
rc=0; run start T-x --pin v9 9 "$(manifest_sha)" --unpause || rc=$?
[ "$rc" = 64 ] && [ ! -e "$G/round.env" ] || fail '旧版 resume 推导的计划不应开轮'
rc=0; run publish start T-x || rc=$?
[ "$rc" = 64 ] && [ ! -e "$G/round.env" ] || fail '未锁定节点计划不应开轮'
start_plan || fail '3: 开轮应成功'
[ "$(kv "$G/round.env" VERSION)" = v9 ] && [ "$(kv "$G/round.env" SERIAL)" = 9 ] && [ -f "$G/dist/pdnd-manifest.json" ] || fail "3: 轮次状态不对：$(cat "$G/round.env")"
if start_plan; then fail '3: 已有一轮时不该再开'; fi

# 4. 没升完时健康闸不判（upgrading）
printf '%s\n%s\n' "$A" "$B" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" wave 1 >"$W/out" 2>&1 || fail '4: 攒够了应能开第 1 步'
rows "$A 0 0 0 0 0" "${ALL_OK[@]:1}"
tick; [ "$(verdict)" = upgrading ] || fail "4: 没升完不该判：$(cat "$G/gate.env")"

# 5. 都正常：ok，绿灯分钟往上数，DUE_AT 是绿满 30 分钟的时刻；开下一步、升完时清掉上一步的 DUE_AT 与绿灯分钟
fresh
tick; [ "$(verdict)" = ok ] && [ "$(kv "$G/round.env" GREEN)" = 1 ] || fail "5: 应 ok：$(cat "$G/gate.env")"
[ "$(kv "$G/gate.env" DUE_AT)" = $((T + 60)) ] || fail "5: DUE_AT 应在再一次检查后：$(cat "$G/gate.env")"
printf '%s\n' "$C" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" wave 2 >"$W/out" 2>&1 || fail '5: 开第 2 步应成功'
[ "$(kv "$G/gate.env" DUE_AT)" = "" ] && [ "$(kv "$G/gate.env" GREEN)" = 0 ] || fail "5: 开下一步应清掉 DUE_AT：$(cat "$G/gate.env")"
# 上一版起的定时器调的是 gate：照样跑
T=$((T + 60)); run gate || fail "5: gate 应是 tick 的别名"

# 6. A 掉线第一分钟不记绿，第二分钟暂停，恢复后重新计时。
rows "$A 0 2 100 500 1000000" "$B 1 1 80 400 800000" "$C 0 2 100 500 1000000" "$D 1 1 90 450 900000"
tick; [ "$(verdict)" = paused ] || fail "6: 掉线 1 分钟不记绿：$(cat "$G/gate.env")"
tick; [ "$(verdict)" = hold ] && [ "$(kv "$G/gate.env" HOLD)" = "$A" ] && [ -z "$(kv "$G/gate.env" BAD)" ] && grep -q '掉线' "$G/gate.env" \
  || fail "6: 只有 A 一台失联应只暂停复核：$(cat "$G/gate.env")"
# 复核后 resume：只解除，A 不进 EXEMPT（影响用户的两项之后照判）
rows "${ALL_OK[@]}"; run resume || fail "6: 失联暂停应能 resume"
[ -z "$(kv "$G/round.env" EXEMPT)" ] && [ -z "$(kv "$G/round.env" HOLD_LOST)" ] || fail "6: 失联暂停 resume 后不该进 EXEMPT：$(cat "$G/round.env")"
# 失联 16 分钟（缺数据，影响用户的两项也攒满）后恢复、resume：照样不进 EXEMPT
fresh; rows "$A 0 2 - - 1000000" "${ALL_OK[@]:1}"; ticks 16; [ -n "$(kv "$G/round.env" HOLD_IDS)" ] || fail "6: 失联 16 分钟影响用户的两项应攒满（用例前提）"; rows "${ALL_OK[@]}"; tick
run resume || fail "6: 长时间失联后应能 resume"
[ -z "$(kv "$G/round.env" EXEMPT)" ] || fail "6: 长时间失联 resume 后不该进 EXEMPT：$(cat "$G/round.env")"
# 第 1 步的 A、B 一起掉线：机房故障不算版本失败
fresh; rows "$A 0 2 100 500 1000000" "$B 0 1 80 400 800000" "$C 1 2 100 500 1000000" "$D 1 1 90 450 900000"; ticks 2
[ "$(verdict)" = hold ] && [ ! -s "$G/revert.tsv" ] && [ ! -s "$G/failed-serials" ] || fail "6: 机房断网只暂停：$(cat "$G/gate.env")"
rows "${ALL_OK[@]}"; tick
[ "$(verdict)" = ok ] && [ "$(kv "$G/round.env" GREEN)" = 1 ] || fail '6: 恢复后重新计时'
run tick & first=$!; run tick; wait "$first"
[ "$(kv "$G/round.env" GREEN)" = 1 ] || fail '6: 同一分钟不能重复计算'
# 6b. 暂不升名单里、现在跑的不是这一轮版本的不判（12-12 两台疑似被入侵要下线重装）：A 还在旧版、掉线不判；
# B 已经跑着新版，进了名单照判
# 版本按每分钟现读的服务器列表（假 pandora 答 $W/live），.servers 里的旧快照不算；读不出照判
mkdir -p "$SB/opt/pandora/bin"; printf '#!/usr/bin/env bash\n[ "$2" = servers ] && [ -f %q ] && cat %q\n' "$W/live" "$W/live" >"$SB/opt/pandora/bin/pandora"
chmod 0755 "$SB/opt/pandora/bin/pandora"
# C 还能升、节点先不动：轮次停在第 1 步，只看判
fresh; printf '%s\t甲\tonline\tv8\n%s\t乙\tonline\t%s\n%s\t丙\tonline\tv8\t2\t2\tavailable\tv9\t-\t-\t-\t-\n' "$A" "$B" "$(kv "$G/round.env" VERSION)" "$C" >"$W/live"
run pause set T-x
printf '%s\t甲\tonline\tv8\n%s\t乙\tonline\tv8\n' "$A" "$B" >"$G/.servers"
printf '%s\n%s\n' "$A" "$B" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" bash "$NR" skip add T-x '下线重装' >/dev/null || fail '6b: skip add 应成功'
rows "$A 0 2 100 500 1000000" "${ALL_OK[@]:1}"; ticks 3
[ "$(verdict)" = ok ] && [ -z "$(kv "$G/gate.env" HOLD)$(kv "$G/gate.env" BAD)" ] || fail "6b: 名单里还在旧版的 A 掉线不该判：$(cat "$G/gate.env")"
# B 在 .servers 里还是旧版（迟到升上的），现读是新版：照判
rows "$A 0 2 100 500 1000000" "$B 0 1 80 400 800000" "${ALL_OK[@]:2}"; ticks 2
[ "$(verdict)" = hold ] && [ "$(kv "$G/gate.env" HOLD)" = "$B" ] || fail "6b: 现读已跑新版的 B 进了名单也照判：$(cat "$G/gate.env")"
# 读不出服务器列表：A 也照判
fresh; printf '%s\n' "$A" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" bash "$NR" skip add T-x '下线重装' >/dev/null
printf '%s\t甲\tonline\tv8\n' "$A" >"$G/.servers"; rm -f "$W/live"
rows "$A 0 2 100 500 1000000" "${ALL_OK[@]:1}"; ticks 2
[ "$(verdict)" = hold ] && [ "$(kv "$G/gate.env" HOLD)" = "$A" ] || fail "6b: 读不出服务器列表时应照判：$(cat "$G/gate.env")"
rm -f "$SB/opt/pandora/bin/pandora" "$W/live" "$G/pause.env"
# 在跑的节点少了（人在线、程序没起来）：一台也判坏
fresh; rows "$A 1 0 100 500 1000000" "$B 1 1 80 400 800000" "$C 1 2 100 500 1000000" "$D 1 1 90 450 900000"; ticks 2
[ "$(verdict)" = hold ] && [ ! -s "$G/failed-serials" ] || fail '6: 数量减少没有版本证据只暂停'
printf '%s\t1\n' "$A" >"$W/evidence"; tick
[ "$(verdict)" = bad ] && [ "$(kv "$G/gate.env" BAD)" = "$A" ] || fail "6: 在跑的节点少了应判坏：$(cat "$G/gate.env")"

# 7. 面板升级。只有真正重启的那一段（pandora-serve 停着、起来不到 2 分钟）不判、不计数、不清零；变更标记还在的其余时间
# （下载、备份、观察窗口、守护期）照判照数
fresh
ticks 3; marker panel 1200
tick; [ "$(verdict)" = ok ] && [ "$(kv "$G/round.env" GREEN)" = 4 ] && [ "$(kv "$G/gate.env" DUE_AT)" = "$T" ] \
  || fail "7: 面板守护期里（没在重启）应照数绿灯：$(cat "$G/gate.env")"
# 停着：A 这时看着掉线（心跳没人收）也不判、不计数
echo down >"$G/.serve_started"; rows "$A 0 2 100 500 1000000" "${ALL_OK[@]:1}"
tick; tick; [ "$(verdict)" = paused ] && [ "$(kv "$G/round.env" GREEN)" = 4 ] && ! grep -q "hard	[1-9]" "$G/strikes.tsv" \
  || fail "7: 面板停着时应暂停、不计数、不清零：$(cat "$G/gate.env")"
# 起来 60 秒：还在重连，暂停；满 120 秒：接着数（不是从 0 数）
echo "$T" >"$G/.serve_started"
tick; [ "$(verdict)" = paused ] && [ "$(kv "$G/round.env" GREEN)" = 4 ] || fail "7: 面板起来不到 2 分钟应暂停：$(cat "$G/gate.env")"
rows "${ALL_OK[@]}"
tick; [ "$(verdict)" = ok ] && [ "$(kv "$G/round.env" GREEN)" = 5 ] || fail "7: 面板起来满 2 分钟应接着数：$(cat "$G/gate.env")"
# 面板的变更还没完时碰上硬故障：只暂停、不判坏（值班不退回），心跳的 gate_server 里有它；暂停时不开下一步
rows "$A 1 0 100 500 1000000" "${ALL_OK[@]:1}"
tick; [ "$(verdict)" = paused ] || fail "7: 程序没起来 1 分钟不记绿：$(cat "$G/gate.env")"
tick; [ "$(verdict)" = hold ] && [ "$(kv "$G/gate.env" BAD)" = "" ] && [ "$(kv "$G/gate.env" HOLD)" = "$A" ] && grep -q '先只暂停' "$G/gate.env" \
  || fail "7: 面板变更中的硬故障应只暂停：$(cat "$G/gate.env")"
if printf '%s\n' "$C" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" wave 2 >"$W/out" 2>&1; then fail '7: 面板变更中暂停时不该开下一步'; fi
# 标记没了、还坏着：下一分钟判坏
rm -f "$M"
tick; [ "$(verdict)" = bad ] && [ "$(kv "$G/gate.env" BAD)" = "$A" ] || fail "7: 面板变更完了还坏着应判坏：$(cat "$G/gate.env")"
# 面板变更里坏过、变更没完就自己好了：暂停留着等复核；resume 解除，A 不进 EXEMPT（影响用户的两项之后照判）
fresh
marker panel 1200; rows "$A 1 0 100 500 1000000" "${ALL_OK[@]:1}"; tick; tick
rows "${ALL_OK[@]}"; rm -f "$M"
tick; [ "$(verdict)" = hold ] && [ "$(kv "$G/gate.env" BAD)" = "" ] || fail "7: 面板变更中的暂停不该自己消失、也不该变判坏：$(cat "$G/gate.env")"
run resume || fail '7: resume 应成功'
[ "$(kv "$G/round.env" EXEMPT)" = "" ] && [ "$(kv "$G/round.env" HOLD_PANEL)" = "" ] || fail "7: 硬故障的暂停解除后不该进 EXEMPT：$(cat "$G/round.env")"
tick; [ "$(verdict)" = ok ] || fail "7: resume 后应 ok：$(cat "$G/gate.env")"
rows "$A 1 2 20 500 1000000" "${ALL_OK[@]:1}"; ticks 13
[ "$(verdict)" = hold ] && grep -q '在线用户' "$G/gate.env" || fail "7: resume 后 A 的在线用户掉到 20% 照样暂停：$(cat "$G/gate.env")"

# 8. 影响用户：A 的在线用户掉到基线的 20%，对照组不变 → 连续 10 分钟只暂停（hold，不退回）；全网一起掉 → 不判。
# 按最近 5 分钟的平均判：掉下去后第 4 分钟平均才低于一半，再连续 10 分钟，第 13 分钟暂停
soft() { # <A 的用户> <C、D 的用户> → 跑 13 分钟，打印最后的结论
  fresh
  rows "$A 1 2 $1 500 1000000" "$B 1 1 80 400 800000" "$C 1 2 $2 500 1000000" "$D 1 1 $(( $2 * 9 / 10 )) 450 900000"
  for _ in $(seq 12); do tick; [ "$(verdict)" = ok ] || fail "8: 前 12 分钟不该判：$(cat "$G/gate.env")"; done
  tick; verdict
}
[ "$(soft 20 100)" = hold ] && [ "$(kv "$G/gate.env" HOLD)" = "$A" ] && [ "$(kv "$G/gate.env" BAD)" = "" ] && grep -q '在线用户' "$G/gate.env" \
  || fail "8: 只有 A 掉到 20% 应暂停、不判坏：$(cat "$G/gate.env")"
T="$(kv "$G/gate.env" AT)"
rows "${ALL_OK[@]}"; tick; [ "$(verdict)" = hold ] || fail "8: 均值还没恢复时不该放行：$(cat "$G/gate.env")"
if printf '%s\n' "$C" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" wave 2 >"$W/out" 2>&1; then fail '8: 暂停时不该开下一步'; fi
# resume：解除暂停，A 这一轮不再判影响用户的两项，硬故障照判
rows "$A 1 2 20 500 1000000" "${ALL_OK[@]:1}"
run resume || fail "8: resume 应成功"
ticks 12; [ "$(verdict)" = ok ] && [ "$(kv "$G/round.env" EXEMPT)" = "$A" ] || fail "8: resume 后 A 的用户少不该再暂停：$(cat "$G/gate.env")"
rows "$A 1 0 20 500 1000000" "${ALL_OK[@]:1}"; tick; tick
[ "$(verdict)" = bad ] || fail "8: resume 后程序没起来照样判坏：$(cat "$G/gate.env")"
[ "$(soft 20 20)" = ok ] || fail "8: 全网一起掉不该判：$(cat "$G/gate.env")"

# 8b. 对照组里一台的数离谱（12-10 第 1 波发送速率被多机互减撑到 68 倍）：对照取中位数，不连累先升的；先升的真掉到 20% 照样暂停
conns() { # <A 的连接> <C 的连接> → 跑 13 分钟，打印最后的结论
  fresh
  rows "$A 1 2 100 $1 1000000" "$B 1 1 80 400 800000" "$C 1 2 100 $2 1000000" "$D 1 1 90 450 900000"
  ticks 13; verdict
}
[ "$(conns 450 35000)" = ok ] || fail "8b: 对照组一台离谱不该连累先升的：$(cat "$G/gate.env")"
[ "$(conns 100 35000)" = hold ] && [ "$(kv "$G/gate.env" HOLD)" = "$A" ] && grep -q 'TCP 连接' "$G/gate.env" \
  || fail "8b: A 的连接掉到 20% 应暂停：$(cat "$G/gate.env")"
# 发送速率只取样不判（12-11 重放：峰值是平均的 10 到 100 倍，各种门槛都误报）：A 掉到 2%、算不出都不暂停
fresh
rows "$A 1 2 100 500 20000" "${ALL_OK[@]:1}"; ticks 13
[ "$(verdict)" = ok ] || fail "8b: 发送速率掉了不该暂停：$(cat "$G/gate.env")"
# 在线用户基线不到 10 个的服务器（12-11 华为曼谷 3 个用户）：连接掉到 10% 也不暂停，只看硬故障；10 个以上照判
small() { # <A 的基线用户> → A 的连接从 500 掉到 50，跑 13 分钟，打印最后的结论
  fresh "$A 1 2 $1 500 1000000" "${ALL_OK[@]:1}"
  rows "$A 1 2 $1 50 1000000" "${ALL_OK[@]:1}"; ticks 13; verdict
}
[ "$(small 9)" = ok ] || fail "8b: 用户不到 10 个的不该判连接：$(cat "$G/gate.env")"
[ "$(small 10)" = hold ] && grep -q 'TCP 连接' "$G/gate.env" || fail "8b: 用户 10 个的照判连接：$(cat "$G/gate.env")"
fresh "$A 1 2 9 500 1000000" "${ALL_OK[@]:1}"
rows "$A 0 2 9 50 1000000" "${ALL_OK[@]:1}"; ticks 2
[ "$(verdict)" = hold ] && grep -q "掉线" "$G/gate.env" || fail "8b: 用户少的掉线照样判（只有一台失联：暂停复核）：$(cat "$G/gate.env")"
# 对照组里离线的（12-11 日本三台整机连不上：在线用户记 0、连接与发送记 -）不算：算进去时一半对照组是 0，偶数台取偏小的
# 中位数就是 0，A 掉到 20% 也不暂停
fresh
rows "$A 1 2 20 500 1000000" "$B 1 1 80 400 800000" "$C 0 2 0 - -" "${ALL_OK[3]}"
ticks 13; [ "$(verdict)" = hold ] && [ "$(kv "$G/gate.env" HOLD)" = "$A" ] && grep -q '在线用户' "$G/gate.env" \
  || fail "8b: 对照组里离线的不该把比值压成 0：$(cat "$G/gate.env")"
# 基线太小的项不判
fresh "$A 1 2 5 10 1000" "${ALL_OK[@]:1}"
rows "$A 1 2 0 0 0" "${ALL_OK[@]:1}"; ticks 12
[ "$(verdict)" = ok ] || fail "8b: 基线太小的项不该判：$(cat "$G/gate.env")"

# 8c. 多机服务器少了一台，连续两分钟只暂停。
fresh "$A 1 2 100 500 1000000 3" "$B 1 1 80 400 800000 1" "$C 1 2 100 500 1000000 1" "$D 1 1 90 450 900000 1"
rows "$A 1 2 100 500 1000000 2" "$B 1 1 80 400 800000 1" "$C 1 2 100 500 1000000 1" "$D 1 1 90 450 900000 1"
tick; [ "$(verdict)" = paused ] || fail "8c: 第 1 分钟不记绿：$(cat "$G/gate.env")"
tick; [ "$(verdict)" = hold ] && grep -q '在线的机器 2 台，基线 3 台' "$G/gate.env" || fail "8c: A 掉了一台机器应暂停：$(cat "$G/gate.env")"

# 9. 探测站真连（A）：这一步开始时记下「升前 3 小时内连通过」的节点，升完后最近两次都不通先暂停；只不通一次、
# 升级前就没通过 → 不判。升前那条结果后来从探测站挤掉了也照判（开步时已记下）
probe() { # <升级前的结果> <升完后的两次结果…> → 打印结论
  printf '%s\t香港 01\n' "$A" >"$W/node_names"
  local s=$(( T + 30 * 60 - 600 )) d i=1 r
  [ "$1" = - ] && : >"$W/probe/nodes.tsv" || printf '香港 01\t%s\t%s\n' "$s" "$1" >"$W/probe/nodes.tsv"
  shift
  fresh
  d="$(kv "$G/round.env" WAVE1_DONE)"
  : >"$W/probe/nodes.tsv"   # 升前的那条已经被挤掉
  for r in "$@"; do printf '香港 01\t%s\t%s\n' $((d + i * 120)) "$r" >>"$W/probe/nodes.tsv"; i=$((i + 1)); done
  T=$((d+180)); tick; verdict
}
[ "$(probe ok fail fail)" = hold ] && [ "$(kv "$G/gate.env" HOLD)" = "$A" ] && grep -q '探测站经节点「香港 01」连不通' "$G/gate.env" \
  || fail "9: 升前通、升后连续两次不通（只有一台）应暂停复核：$(cat "$G/gate.env")"
grep -q '香港 01' "$W/probe/watch.txt" || fail '9: 应请探测站测升过的节点'
T="$(kv "$G/gate.env" AT)"
[ "$(kv "$G/gate.env" RECHECK_UNTIL)" = "$((T+180))" ] || fail '9: 单台真连暂停先自动复查三分钟'
run resume || fail '9: 重复续轮应当无操作'
[ "$(verdict)" = hold ] && [ "$(kv "$G/round.env" HOLD_LOST)" = "$A" ] || fail '9: 续轮不能把仍然连不通的线路标成正常'
ticks 3
[ "$(verdict)" = hold ] && [ -z "$(kv "$G/gate.env" RECHECK_UNTIL)" ] || fail '9: 到期要告警，不能续期'
printf '香港 01\t%s\tok\n香港 01\t%s\tok\n' "$((T-60))" "$T" >>"$W/probe/nodes.tsv"
ticks 2
[ "$(verdict)" = ok ] && [ "$(kv "$G/round.env" GREEN)" = 2 ] || fail '9: 恢复后自动累计绿灯'
[ "$(probe ok fail fail)" = hold ] || fail '9: 应暂停'
T="$(kv "$G/gate.env" AT)"; touch "$W/psql_fail"; tick; rm -f "$W/psql_fail"
[ "$(verdict)" = hold ] && [ -z "$(kv "$G/gate.env" RECHECK_UNTIL)" ] || fail '9: 自动复查期间丢样应立即报'
run resume
[ "$(verdict)" = hold ] && [ "$(kv "$G/round.env" HOLD_LOST)" = "$A" ] || fail '9: 丢样后续轮不能清除真连失败'
[ "$(probe ok ok fail)" = paused ] || fail "9: 只不通一次不记绿：$(cat "$G/gate.env")"
[ "$(probe ok fail ok)" = paused ] || fail "9: 再等一次成功：$(cat "$G/gate.env")"
[ "$(probe - fail fail)" = ok ] || fail "9: 升级前没连通过（探测站本来连不到）不该判：$(cat "$G/gate.env")"
rm -f "$W/node_names" "$W/probe/nodes.tsv"
# 9b. 试点之后的步：升完 6 分钟还没有真连结果的，只要同一步里有别的实际真连通过就不拦（记 UNVERIFIED）；
# 整步都没有一台真连成功不能当成功，照旧暂停（用户 12-13：至少有实际成功证据才放行）
later() { # <A 的结果…> → 第 2 步 A、B 升完 7 分钟，B 一直没有结果，打印结论
  printf '%s\ta\n%s\tb\n' "$A" "$B" >"$W/node_names"; : >"$W/probe/nodes.tsv"
  fresh
  sed -i 's/^WAVE=1$/WAVE=2/; s/^WAVE1_DONE=/WAVE2_DONE=/; s/^WAVE1_AT=/WAVE2_AT=/' "$G/round.env"
  mv "$G/wave1" "$G/wave2"; mv "$G/base1.tsv" "$G/base2.tsv"; printf 'a\nb\n' >"$G/probe-before2.tsv"; rm -f "$G"/probe-before1.tsv
  local d i=1 r; d="$(kv "$G/round.env" WAVE2_DONE)"
  for r in "$@"; do printf 'a\t%s\t%s\n' $((d + i * 120)) "$r" >>"$W/probe/nodes.tsv"; i=$((i + 1)); done
  T=$((d + 420)); tick; verdict
}
[ "$(later)" = hold ] && grep -q '没有一台真连成功' "$G/gate.env" && [ ! -s "$G/failed-serials" ] && [ ! -s "$G/revert.tsv" ] \
  || fail "9b: 整步真连都缺样不能当成功：$(cat "$G/gate.env")"
[ "$(later ok ok)" = ok ] && [ "$(kv "$G/round.env" UNVERIFIED)" = "$B" ] || fail "9b: 同一步 A 真连通过，B 缺样只记 UNVERIFIED：$(cat "$G/gate.env")；$(cat "$G/round.env")"
rm -f "$W/node_names" "$W/probe/nodes.tsv"

# 10. 取不到样本：暂停（判断不了，不当通过，也不退回）；之后取样恢复也留着，resume 才解除
fresh
touch "$W/psql_fail"; tick; rm -f "$W/psql_fail"
[ "$(verdict)" = hold ] && grep -q '取不到样本' "$G/gate.env" || fail "10: 取样失败应暂停：$(cat "$G/gate.env")"
tick; [ "$(verdict)" = ok ] && [ "$(kv "$G/round.env" GREEN)" = 1 ] || fail "10: 取样恢复后应自动重新计时：$(cat "$G/gate.env")"

# 10b. 上一版开的轮次（WAVE_DONE、没有 WAVE<n>_AT）：照样取样、不判，status 报出来
rm -rf "$G"; rows "${ALL_OK[@]}"; mkdir -p "$G"; printf 'VERSION=v9\nSERIAL=9\nWAVE=1\nWAVE_DONE=1\nGREEN=0\n' >"$G/round.env"
tick; [ ! -e "$G/gate.env" ] && [ -d "$G/samples" ] || fail "10b: 旧轮次不该判、照样取样"
run status && grep -q '^ROUND_OLD=1' "$W/out" || fail "10b: status 应报旧轮次：$(cat "$W/out")"

# 11. 上一版开的轮次停在第 3 步（升完）：不再盯 24 小时，连续两次有效检查就到点；第 4 步照样能开、照样两次检查
fresh
sed -i 's/^WAVE=1$/WAVE=3/; s/^WAVE1_DONE=/WAVE3_DONE=/' "$G/round.env"; mv "$G/wave1" "$G/wave3"; mv "$G/base1.tsv" "$G/base3.tsv"
tick; [ "$(kv "$G/gate.env" DUE_AT)" = $((T + 60)) ] || fail "11: 第 3 步不再盯 24 小时：$(cat "$G/gate.env")"
printf '%s\n' "$C" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" wave 4 >"$W/out" 2>&1 || fail "11: 第 4 步应能开：$(cat "$W/out")"
run wave-done 4 || fail '11: 第 4 步 wave-done 应成功'
tick; [ "$(verdict)" = ok ] && [ "$(kv "$G/gate.env" DUE_AT)" = $((T + 60)) ] || fail "11: 第 4 步两次检查到点：$(cat "$G/gate.env")"
run status && grep -qx "WAVE4_IDS=$C" "$W/out" || fail "11: status 应报第 4 步的服务器：$(cat "$W/out")"

# 12. 面板升级换包中途失败（dist-invalid）：不开新的一步；收轮不换 pending-dist、提示重装
fresh
touch "$G/dist-invalid"
if printf '%s\n' "$C" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" wave 2 >"$W/out" 2>&1; then fail '12: dist-invalid 时不该开新的一步'; fi
grep -q '中途失败过' "$W/out" || fail '12: 应说明为什么不开'
mkdir -p "$G/pending-dist"; printf '{"version":"v11","serial":11}\n' >"$G/pending-dist/pdnd-manifest.json"
run end ok || fail '12: 收轮应成功'
grep -q '"serial":9' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" && grep -q 'deploy.sh install' "$W/out" || fail '12: dist-invalid 时不该换包、应提示重装'

# 13. 收轮 failed：记下序号与原因、换上轮次期间面板带来的包；失败过一次要 --retry 写明原因才开，两次不再开；取样照旧
fresh
mkdir -p "$G/pending-dist"; printf '{"version":"v10","serial":10}\n' >"$G/pending-dist/pdnd-manifest.json"
# 面板升级占着锁、等锁超时：轮次留着、失败已记；重跑 end（或另一个 round-stop）同一轮不再记
( exec 9>"$SB/run/pandora-upgrade.lock"; flock 9; sleep 3 ) & sleep 0.5
if END_WAIT=1 run end failed '健康闸判坏：掉线'; then fail '13: 等锁超时应失败'; fi
wait
[ "$(kv "$G/gate.env" WAIT_PANEL)" = 1 ] && [ -d "$G/pending-dist" ] || fail '13: 等锁应明示且不换包'
[ -e "$G/round.env" ] && [ "$(wc -l <"$G/failed-serials")" = 1 ] || fail "13: 等锁超时应留着轮次、记一次失败：$(cat "$G/failed-serials" 2>/dev/null)"
sed -i '/^FAILED_LOGGED=/d' "$G/round.env" # 日志已落盘，写回标记之前退出
run end failed '健康闸判坏：掉线' || fail '13: 收轮应成功'
[ "$(wc -l <"$G/failed-serials")" = 1 ] && awk -F '\t' '$1 == 9 && $3 == "健康闸判坏：掉线"' "$G/failed-serials" | grep -q . && [ ! -e "$G/round.env" ] && [ ! -e "$G/pending-dist" ] \
  || fail "13: 应记下序号与原因、删掉轮次：$(cat "$G/failed-serials")"
grep -q '"serial":10' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" || fail '13: 应换上 pending-dist'
[ "$(stat -c %a "$SB/opt/pandora/pdnd-dist")" = 755 ] || fail '13: pdnd-dist 应收紧到 0755'
[ -d "$G/samples" ] || fail '13: 收轮不该删样本'
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
if start_plan; then fail '13: 失败过一次、没带 --retry 不该开'; fi
grep -q -- '--retry' "$W/out" && grep -q '健康闸判坏：掉线' "$W/out" || fail '13: 应说明可以 --retry、上次的原因'
if start_plan --retry; then fail '13: --retry 不写原因不该开'; fi
start_plan --retry '重放证明是误判' || fail "13: 带 --retry 应能重试一次：$(cat "$W/out")"
[ "$(kv "$G/round.env" RETRY)" = 重放证明是误判 ] || fail '13: 应记下重试原因'
run end failed '又坏了' || fail '13: 收轮应成功'
if start_plan --retry 'x'; then fail '13: 失败过两次不该再开'; fi
grep -q '失败过 2 次' "$W/out" || fail '13: 应说明失败过两次'
# 旧格式（只有序号一行）照样认
printf '8\n' >"$G/failed-serials"; printf '{"version":"v8","serial":8}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
if run publish start T-x --pin v8 8 "$(manifest_sha)"; then fail '13: 旧格式记下的失败也要认'; fi
rm -f "$G/failed-serials"; printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"

# 14. 推进：面板机自己开轮、开步、经 pandora fleet 下发、等结局、收轮。假 pandora 按 $W/fleet/state.json 答 fleet servers
# （12 列）与 fleet upgrade（记进 $W/fleet/events）；发出去的那台下一次列表就有结局（outcome，缺省 succeeded，stay 是还在途）
mkdir -p "$W/fleet" "$SB/opt/pandora/bin"
cat >"$SB/opt/pandora/bin/pandora" <<'PY'
#!/usr/bin/env python3
import json, os, sys
F = os.environ["FAKE_FLEET"]
a = sys.argv[1:]
st = json.load(open(F + "/state.json"))
def save(): json.dump(st, open(F + "/state.json", "w"))
if a[0] != "fleet": sys.exit("fake: " + " ".join(a))
rc = st.get("rc", {}).get(a[1])
if rc:
    print("fake: 连不上", file=sys.stderr); sys.exit(rc)
if a[1] == "servers":
    for s in st["servers"]:
        if s.get("last") == "rsent":
            o = st.get("routcome", {}).get(s["id"], "succeeded")
            if o != "stay":
                s["last"] = o
                if o == "succeeded": s["sha"] = st.get("prev_sha", "-")
        if s.get("last") == "sent":
            o = st.get("outcome", {}).get(s["id"], "succeeded")
            if o != "stay":
                s["last"] = o
                if o == "succeeded": s["ver"], s["avail"] = st["target"], "up_to_date"
        print("\t".join([s["id"], s["id"][-1], s.get("online", "online"), s["ver"], str(s.get("serving", 2)), "2", s["avail"],
                         s.get("tgt", st["target"]), s.get("last", "-"), "-", st["target"] if s.get("last") else "-", s.get("sha", "-")]))
    save()
elif a[1] == "upgrade":
    open(F + "/events", "a").write("upgrade " + " ".join(a[2:]) + "\n")
    for i in a[2:]:
        if i == "--instance": break
        r = st.get("refuse", {}).get(i)
        if r: print("%s\t%s\t%s" % (i, r, st["target"])); continue
        next(x for x in st["servers"] if x["id"] == i)["last"] = "sent"
        print("%s\tsent\t%s" % (i, st["target"]))
    save()
elif a[1] == "revert":
    if a[3:] != ["--instance", a[2]]: sys.exit("退回必须限定实例")
    a = a[:3]
    open(F + "/events", "a").write("revert " + " ".join(a[2:]) + "\n")
    for i in a[2:]:
        r = st.get("refuse_revert", {}).get(i)
        if r: print("%s\t%s\t-" % (i, r)); continue
        next(x for x in st["servers"] if x["id"] == i)["last"] = "rsent"
        print("%s\tsent\t-" % i)
    save()
PY
chmod 0755 "$SB/opt/pandora/bin/pandora"
export FAKE_FLEET="$W/fleet"
# 覆盖：B 协议与架构最多，C 用户太多（超过全部的 10%）；权限组：p1 只有 C，p2 有 C、D
printf '%s\tamd64\tvless\t10\n%s\tarm64\thysteria2,vless\t10\n%s\tamd64\tvless\t500\n%s\tamd64\tvless\t10\n' "$A" "$B" "$C" "$D" >"$W/coverage"
printf 'p1\t%s\np2\t%s\np2\t%s\n' "$C" "$C" "$D" >"$W/pools"
cat >"$SB/opt/pandora/deploy/psql.sh" <<EOF
#!/usr/bin/env bash
[[ "\${PGOPTIONS:-}" == *default_transaction_read_only=on* ]] || { echo 'not read-only' >&2; exit 9; }
[ ! -f "$W/psql_fail" ] || exit 2
case "\$*" in
  *"/* coverage */"*) cat "$W/coverage"; exit 0 ;;
  *"/* wave jobs */"*) [ -f "$W/historical" ] || cut -f1 "$W/rows"; exit 0 ;;
  *"/* split ready */"*)
    [ ! -f "$W/late-rollback" ] || exit 0
    if [ -f "$W/split" ] && grep -qF -f <(cut -f1 "$W/split") <<<"\$*"; then cat "$W/split"; fi
    exit 0 ;;
  *"/* gate evidence */"*) cat "$W/evidence" 2>/dev/null; exit 0 ;;
  *"/* revert target */"*) cat "$W/revert_target" 2>/dev/null; exit 0 ;;
  *"/* pools */"*) [ ! -f "$W/pools_fail" ] || exit 1; cat "$W/pools"; exit 0 ;;
  *"/* probe names */"*) cat "$W/node_names" 2>/dev/null; exit 0 ;;
  *"/* cancel */"*) cat "$W/open_jobs"; exit ;;
esac
cat "$W/rows"
EOF
fleet_state() { # <json 片段>：A、B、C、D 都在线、在旧版 v8、可升到 v9
  jq -n --arg a "$A" --arg b "$B" --arg c "$C" --arg d "$D" --argjson x "${1:-{\}}" \
    '{target: "v9", servers: [$a, $b, $c, $d] | map({id: ., ver: "v8", avail: "available"})} * $x' >"$W/fleet/state.json"
  : >"$W/fleet/events"
}
fev() { cat "$W/fleet/events"; }
# 推进只在北京时间 08:00 到 22:40 开轮、开步：「现在」放到今天 10:00
day() { T=$(TZ=Asia/Shanghai date -d "$(TZ=Asia/Shanghai date +%F) $1" +%s); }
# 面板带来新候选包，没有暂停、服务器都可升，也不能替用户做发布决定。
rm -rf "$G" "$M"; rows "${ALL_OK[@]}"; fleet_state; day 10:00; ticks 3
[ ! -e "$G/round.env" ] && [ -z "$(fev)" ] || fail "没有节点计划时不应开轮或下发：$(fev)"
# drive_fresh：清掉轮次与样本，模拟执行已锁版的全量计划。
drive_fresh() { rm -rf "$G" "$M"; rows "${ALL_OK[@]}"; fleet_state "${1:-}"; day 10:00
  tick; start_plan; [ "$(kv "$G/round.env" WAVE)" = 0 ] && [ -z "$(fev)" ] || fail "14: 开轮时还不下发：$(fev)；$(cat "$W/out")"; }
green() { local i; for ((i = 0; i < $1; i++)); do tick; done; }

# 同一批机器上午连续批准三个版本。试点每次都验，其余机器只需在晚间追最后一版。
continuous_release() (
  rm -rf "$G" "$M"; rows "${ALL_OK[@]}"; fleet_state; day 10:00; tick
  local serial first='' wait ids count=3
  if [ "${2:-}" = --follow ]; then count=10; fi
  for ((serial=9;serial<9+count;serial++)); do
    printf '{"version":"v%s","serial":%s}\n' "$serial" "$serial" >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
    jq --arg v "v$serial" '.target=$v | .servers[] |= (.avail="available" | del(.last))' "$W/fleet/state.json" >"$W/s"
    mv "$W/s" "$W/fleet/state.json"
    if [ "$count" = 10 ] && [ "$serial" != 9 ]; then
      if [ "$serial" = 10 ]; then
        run pause set T-x 暂停; tick; run status --ro
        [ "$(kv "$W/out" FOLLOW)" = 1 ] && [ ! -e "$G/round.env" ] || fail '暂停不可开轮或丢授权'
        run pause clear
        local withdrawn="$SB/opt/pandora/pdnd-dist-versions/withdrawn/version-v10"
        mkdir -p "$withdrawn"; tick; rmdir "$withdrawn"
        [ ! -e "$G/round.env" ] || fail '撤回包不应试点'
      fi
      tick
      [ "$(kv "$G/round.env" SERIAL)" = "$serial" ] || fail "没有自动试点 v$serial"
    else
      run publish start T-x --pin "v$serial" "$serial" "$(manifest_sha)" "$@" || fail '连续发版开轮失败'
    fi
    ticks 3; [ ! -f "$G/last.env" ] || [ "$(kv "$G/last.env" SERIAL)" != "$serial" ] || fail '试点一次绿就放量'
    if [ "$count" = 10 ]; then
      ticks 8
      [ "$(kv "$G/round.env" GREEN)" = 9 ] || fail '自动试点未观察满十次就已放行'
      tick
    else
      ticks 5
    fi
    [ ! -e "$G/round.env" ] && [ "$(kv "$G/last.env" SERIAL)" = "$serial" ] || fail '试点应能收轮'
    if [ $# != 0 ]; then
      run status --ro; wait=$(kv "$W/out" PACED_WAIT)
      [ "$(kv "$W/out" LAST_PACED)" = 1 ] && [ -n "$wait" ] && [ "$wait" = "${first:-$wait}" ] || fail '连续发布重置了等待时间'
      first=$wait
      jq -e --arg b "$B" 'all(.servers[] | select(.id!=$b); .ver=="v8")' "$W/fleet/state.json" >/dev/null || fail '普通机器提前切换'
    fi
  done
  run pause set T-x 暂停; day 22:00; ticks 2
  [ ! -f "$G/round.env" ] || fail '暂停期间不能开补升'
  if [ "$count" = 10 ]; then
    jq '.servers[0].avail="deferred"' "$W/fleet/state.json" >"$W/s"; mv "$W/s" "$W/fleet/state.json"
  fi
  run pause clear; ticks 8
  if [ "$count" = 10 ]; then
    jq -e '.servers[0].ver=="v8" and all(.servers[1:][]; .ver=="v18")' "$W/fleet/state.json" >/dev/null || fail '忙碌机器应暂缓，但不阻塞其他机器'
    jq '.servers[0].avail="available"' "$W/fleet/state.json" >"$W/s"; mv "$W/s" "$W/fleet/state.json"
    ticks 8
  fi
  jq -e --arg v "v$((8+count))" 'all(.servers[]; .ver==$v)' "$W/fleet/state.json" >/dev/null || fail '到期后没有追到最终版本'
  ids=$(awk '{for(i=2;i<=NF;i++) print $i}' "$W/fleet/events")
  echo "连续发布 ${1:-立即}：下发 $(wc -l <<<"$ids") 次，试点 $(grep -cx "$B" <<<"$ids") 次，最终版本 $(jq -r '[.servers[].ver]|join(",")' "$W/fleet/state.json")"
  [ "$(grep -cx "$B" <<<"$ids")" = "$count" ] || fail '试点次数不对'
  for id in "$A" "$C" "$D"; do [ "$(grep -cx "$id" <<<"$ids")" = "$(( $# ? 1 : 3 ))" ] || fail '普通机器下发次数不对'; done
)
continuous_release
continuous_release --paced
continuous_release --paced --follow
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"

# 持续授权不允许降级。一次性计划失败不改变策略，成功才替换。
tick; [ ! -e "$G/round.env" ] || fail '跟随不应自动降级'
if start_plan --follow; then fail '不允许立即全量持续跟随'; fi
run status --ro; [ "$(kv "$W/out" FOLLOW)" = 1 ] || fail '拒绝计划误取消授权'
start_plan --paced; run status --ro
[ "$(kv "$W/out" FOLLOW)" = 0 ] || fail '一次性全量未取消跟随'

# 试点成功，主动放弃本版。每次拒绝后仍须能用原来的标识收轮。
drive_fresh; tick; tick; run pause set T-x 停止放量; green 2
started="$(kv "$G/round.env" STARTED)"
printf '%s\t%s\tT-x\t保留\n' "$D" "$T" >"$G/skip.tsv"
sha256sum "$G/pause.env" "$G/skip.tsv" >"$W/keep"
echo 0 >"$W/open_jobs"
cancel() { run cancel "${1:-v9}" "${2:-9}" "${3:-$started}" T-ops <<<不继续本版; }
reject_cancel() {
  local want=$1 rc=0; shift
  cancel "$@" || rc=$?
  [ "$rc" = "$want" ] && [ -f "$G/round.env" ] && [ ! -s "$G/failed-serials" ] && [ ! -s "$G/history.tsv" ] &&
    [ "$(fev)" = "upgrade $B" ] && grep -q '"serial":9' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" || fail "主动收轮：应拒绝 $want，实际 $rc"
}
reject_cancel 8 v8; reject_cancel 8 v9 10; reject_cancel 8 v9 9 "$((started-1))"
reject_cancel 6 # 工具已更新，但面板尚未装入配套版本
cp "$NR" "$SB/opt/pandora/deploy/node-round.sh"
( exec 6<"$SB/opt/pandora"; flock -s 6; reject_cancel 6 )
mv "$G/pause.env" "$W/pause"; reject_cancel 3; mv "$W/pause" "$G/pause.env"
for f in "$M" "$SB/var/lib/pandora-upgrade/freeze" "$G/dist-invalid"; do touch "$f"; reject_cancel 6; rm "$f"; done
( exec 7>"$SB/run/pandora-upgrade.lock"; flock 7; reject_cancel 6 )
for f in revert.tsv sending; do echo "$B" >"$G/$f"; reject_cancel 3; rm "$G/$f"; done
cp "$G/gate.env" "$W/gate"
for bad in VERDICT=bad VERDICT=hold AT=1; do echo "$bad" >>"$G/gate.env"; reject_cancel 3; cp "$W/gate" "$G/gate.env"; done
touch "$W/psql_fail"; reject_cancel 3; rm "$W/psql_fail"
echo 1 >"$W/open_jobs"; reject_cancel 3; echo 0 >"$W/open_jobs"
p="$G/pending-dist"; mkdir "$p"; echo '{"version":"v10","serial":10}' >"$p/pdnd-manifest.json"
echo PANDORA_RELEASE_VERSION=v10 >"$SB/opt/pandora/release.env"
for arch in amd64 arm64; do
  echo "$arch" >"$p/pandora-native-linux-$arch"
  echo "PANDORA_NATIVE_ARTIFACT_${arch^^}_SHA256=$(echo "$arch" | sha256sum | cut -c1-64)" >>"$SB/opt/pandora/release.env"
done
reject_cancel 3; echo fixture >"$p/pdnd-manifest.json.sig"
echo amd64 >"$p/pandora-native-linux-arm64"; reject_cancel 3; echo arm64 >"$p/pandora-native-linux-arm64"

# 另存一份现场验证正常收尾，不借助重试。
(
  cp -a "$SB" "$W/clean"; SB="$W/clean"; G="$SB/var/lib/pandora-node-round"
  cancel && [ ! -e "$G/round.env" ] && [ "$(cut -f6 "$G/history.tsv")" = failed ] &&
    grep -q '"serial":10' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" || fail '正常收轮应一次成功'
)
# 新包按独立的节点版本核对，哪怕面板版本恰好等于错误的候选也不放行。
echo PANDORA_NODE_VERSION=v11 >>"$SB/opt/pandora/release.env"
reject_cancel 3
sed -i 's/^PANDORA_RELEASE_VERSION=.*/PANDORA_RELEASE_VERSION=v12/;s/^PANDORA_NODE_VERSION=.*/PANDORA_NODE_VERSION=v10/' "$SB/opt/pandora/release.env"
# 依次中断在两次改名之间、失败登记后、历史落盘后。定时器不能抢着收成功。
mkdir "$W/cancel-bin"
cat >"$W/cancel-bin/mv" <<'EOF'
#!/usr/bin/env bash
if [[ ${!#} == */"$FAIL_AFTER" ]]; then
  /bin/mv "$@" || exit 1
  exit 77
fi
exec /bin/mv "$@"
EOF
chmod +x "$W/cancel-bin/mv"
for dest in pdnd-dist.old failed-serials history.tsv; do
  rc=0; PATH="$W/cancel-bin:$PATH" FAIL_AFTER="$dest" cancel || rc=$?
  [ "$rc" = 77 ] && [ -f "$G/round.env" ] || fail "未到中断点 $dest，退出 $rc"
  tick
  run pause clear && fail '主动收轮中断时不许解除暂停'
  run end ok && fail '主动收轮中断时不能改收成功'
  run resume && fail '主动收轮中断时不许续轮'
  if [ "$dest" = pdnd-dist.old ]; then
    echo different >"$p/pdnd-manifest.json.sig"; reject_cancel 8; echo fixture >"$p/pdnd-manifest.json.sig"
  fi
  [ -f "$G/round.env" ] && [ ! -e "$G/last.env" ] && [ "$(fev)" = "upgrade $B" ] || fail '主动结束中断后不许推进'
done
cancel || fail '健康试点应能主动收轮'
rc=0; cancel || rc=$?; [ "$rc" = 8 ] || fail '重复操作必须拒绝'
ticks 3
sha256sum --status -c "$W/keep" && [ ! -e "$G/round.env" ] && [ ! -e "$G/last.env" ] && [ ! -d "$p" ] &&
  [ "$(fev)" = "upgrade $B" ] && [ ! -s "$G/revert.tsv" ] && grep -q '"serial":10' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" &&
  [ "$(wc -l <"$G/failed-serials")" = 1 ] && [ "$(wc -l <"$G/history.tsv")" = 1 ] &&
  awk -F '\t' -v b="$B" '$4=="v9" && $6=="failed" && $9=="主动结束（T-ops）：不继续本版" && index($10,b ":")==1 && $11==$10 && $12==""' "$G/history.tsv" | grep -q . || fail '主动收轮应换包，保留暂停、试点和排除，记一次原因和实装结果'
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
rm "$SB/opt/pandora/release.env"

# 允许推进却一直读不出服务器列表（面板套接字不通）：满 30 分钟暂停交值班，不清标记、不退回、不记失败
drive_fresh; fleet_state '{"rc":{"servers":4}}'
ticks 30
[ -z "$(fev)$(kv "$G/round.env" HOLD_WHY)" ] || fail '未满 30 分钟不应下发或暂停'
marker node-wave -60
tick
grep -q '30 分钟无进展' "$G/round.env" || fail '满 30 分钟没有进展应暂停'
[ -f "$M" ] || fail '停滞检测不能清理可能正由面板接管的标记'
tick
[ "$(verdict)" = hold ] && [ -z "$(fev)" ] && [ ! -s "$G/failed-serials" ] && [ ! -s "$G/revert.tsv" ] || fail '停滞只报暂停，不退回、不记失败'
run resume; tick
[ -z "$(kv "$G/round.env" HOLD_WHY)" ] || fail '恢复时不沿用停滞时间'
# 试点掉过线：自动排除（恢复后补升），换一台试点，不卡住整轮
drive_fresh; echo "$B" >"$G/pilot-ids"
rows "${ALL_OK[0]}" "$B 0 1 80 400 800000" "${ALL_OK[@]:2}"; tick
[ -z "$(fev)" ] && awk -F '\t' -v b="$B" '$1 == b && $3 == "auto"' "$G/skip.tsv" | grep -q . || fail "试点掉过线应自动排除：$(fev)；$(cat "$W/out")"
rows "${ALL_OK[@]}"; tick
[ "$(fev)" = "upgrade $A" ] && [ -z "$(kv "$G/round.env" HOLD_WHY)" ] || fail "应换 A 当试点：$(fev)；$(cat "$W/out")"

# 列表暂不可读时也走同一兜底。合理等待打断连续计时，恢复后从头算。
drive_fresh; fleet_state '{"rc":{"servers":4}}'; tick
for reason in panel freeze pause night; do
  case "$reason" in
    panel) marker panel 600 ;;
    freeze) touch "${M%/*}/freeze" ;;
    pause) run pause set T-x ;;
    night) day 23:00 ;;
  esac
  tick
  [ -z "$(kv "$G/round.env" STREAK_STALL)" ] || fail "$reason 等待不计时"
  rm -f "$M" "${M%/*}/freeze" "$G/pause.env"
  if [ "$reason" = night ]; then day 08:00; T=$((T+86400)); fi
  tick
  [ "$(kv "$G/round.env" STREAK_STALL)" = "$T" ] || fail "$reason 结束应重新计时"
done

# 固定试点同时有普通线路和探测站明确排除的专线。没上报排除前不能猜。
mkdir -p "$SB/etc/pandora"
echo PANDORA_HEARTBEAT_URL=https://example.invalid >"$SB/etc/pandora/deploy.env"
# 自动选试点前先查全部候选。B 全排除、C 无映射、D 实测失败，只有 A 可升。
drive_fresh
printf '%s\ta\n%s\tb\n%s\td\n' "$A" "$B" "$D" >"$W/node_names"
for i in {1..11}; do
  printf 'a\t%s\tok\nb\t%s\texcluded\nd\t%s\tfail\n' "$T" "$T" "$T" >"$W/probe/nodes.tsv"
  tick; [ -z "$(fev)" ] || break
done
[ "$i" -ge 4 ] || fail "14: 有缺样的先等 3 分钟再排除：第 $i 分钟就发了"
[ "$(fev)" = "upgrade $A" ] || fail "14: 预检应只下发 A，实际 $(fev) $(cat "$W/out")"
[ "$(cut -f1 "$G/skip.tsv" | sort)" = "$(printf '%s\n' "$B" "$C" "$D" | sort)" ] || fail '14: 缺样名单不符'
[ "$(cat "$G/probe-before1.tsv")" = a ] || fail '14: 基线只记本批'
run status; grep -qx "SKIP_SCOPE_IDS=$B" "$W/out" || fail '14: 仅 B 属于明确排除'
[ "$(sed -n 's/^SKIP_PROBE_IDS=//p' "$W/out" | tr ',' '\n' | sort)" = "$(printf '%s\n' "$C" "$D" | sort)" ] || fail '14: 缺样和实测失败单独记'
# 缺样排除不占失联上限：已有 3 台缺样排除，再掉线一台照样只排除那一台、不暂停
grep -c . "$G/skip.tsv" | grep -qx 3 && [ -z "$(kv "$G/round.env" HOLD_WHY)" ] || fail "14: 缺样排除不该触发上限：$(cat "$G/round.env")"
drive_fresh
: >"$W/probe/nodes.tsv"; ticks 12
[ -z "$(fev)" ] && [ "$(verdict)" = hold ] && [ ! -s "$G/skip.tsv" ] || fail '14: 全部缺样须整轮暂停'
drive_fresh; echo "$B" >"$G/pilot-ids"
printf '%s\tprivate\n%s\tnormal\n' "$B" "$B" >"$W/node_names"
printf 'normal\t%s\tok\nprivate\t%s\texcluded\n' "$T" "$((T-400))" >"$W/probe/nodes.tsv"
rm -f "$W/probe/watch.txt"; tick
[ -z "$(fev)" ] && grep -qx private "$W/probe/watch.txt" || fail '14: 排除过期须加测，不能下发'
printf 'private\t%s\texcluded\nprivate\t%s\tfail\n' "$T" "$T" >>"$W/probe/nodes.tsv"; tick
[ -z "$(fev)" ] || fail '14: 同刻真实失败优先于排除'
printf 'private\t%s\texcluded\nnormal\t%s\tfail\n' "$T" "$((T+61))" >>"$W/probe/nodes.tsv"; tick
[ -z "$(fev)" ] || fail '14: 查询期间的新失败不能丢弃'
printf 'private\t%s\texcluded\nnormal\t%s\tok\n' "$T" "$T" >"$W/probe/nodes.tsv"; tick
[ "$(fev)" = "upgrade $B" ] && [ "$(cat "$G/probe-before1.tsv")" = normal ] || fail '14: 排除的线路不算真连，保留普通线路'
drive_fresh; echo "$B" >"$G/pilot-ids"
printf 'private\t%s\texcluded\nnormal\t%s\tfail\nnormal\t%s\tok\n' "$T" "$T" "$((T-120))" >"$W/probe/nodes.tsv"
tick
[ -z "$(fev)" ] || fail '14: 旧成功不能掩盖最新失败'
printf 'private\t%s\texcluded\n' "$T" >"$W/probe/nodes.tsv"
printf '%s\tprivate\n' "$B" >"$W/node_names"
tick
[ -z "$(fev)" ] || fail '14: 整机全排除不能当作成功'
printf '%s\tnormal\n' "$B" >>"$W/node_names"
ticks 12
[ -z "$(fev)" ] && [ "$(verdict)" = hold ] && grep -q "$B" <<<"$(kv "$G/gate.env" HOLD)" && [ ! -s "$G/failed-serials" ] || fail '14: 一台都没通过时不能无限重试或记失败'
rm -f "$SB/etc/pandora/deploy.env" "$W/node_names" "$W/probe/nodes.tsv"

drive_fresh
[ "$(kv "$G/round.env" VERSION)" = v9 ] && [ "$(kv "$G/round.env" THREAD)" = T-x ] || fail "14a: 开轮应记录计划来源：$(cat "$W/out")"
tick
[ "$(fev)" = "upgrade $B" ] && [ "$(kv "$G/round.env" WAVE)" = 1 ] || fail "14a: 第 1 步应只升覆盖最多的 B：$(fev)；$(cat "$W/out")"
[ ! -e "$M" ] || fail "14a: 下发完就该放掉变更标记，等结局时不挡面板"
# 模拟下发已提交，面板进程在收到回执前退出。下一分钟先核对，不能向 B 重发。
printf '%s\n' "$B" >"$G/sending"; : >"$G/sent1.tsv"
touch "$W/historical"; tick; rm "$W/historical"
[ -z "$(kv "$G/round.env" WAVE1_DONE)" ] && [ "$(fev)" = "upgrade $B" ] || fail '14a: 仅有历史成功不能放行或重发'
tick; [ -n "$(kv "$G/round.env" WAVE1_DONE)" ] && [ ! -e "$M" ] || fail "14a: B 成功后应记升完、放掉变更标记：$(cat "$G/round.env")"
[ "$(fev)" = "upgrade $B" ] && grep -qx "$B"$'\tsent' "$G/sent1.tsv" || fail '14a: 回执丢失不应重发或丢失记录'
green 1; [ "$(kv "$G/round.env" WAVE)" = 1 ] || fail "14a: 只有一次有效检查不该开第 2 步"
: >"$W/fleet/events"; tick
[ "$(fev)" = "upgrade $A $C $D" ] && [ "$(kv "$G/round.env" WAVE)" = 2 ] || fail "14a: 试点两次检查后应一次升其余全部（不再分一成、不留权限组保底）：$(fev)；$(cat "$W/out")"
: >"$W/fleet/events"; tick; [ -n "$(kv "$G/round.env" WAVE2_DONE)" ] || fail "14a: 第 2 步应升完：$(cat "$G/round.env")"
green 1; [ -e "$G/round.env" ] || fail "14a: 只有一次有效检查不该收轮"
green 1
[ ! -e "$G/round.env" ] && [ -z "$(fev)" ] && [ "$(kv "$G/last.env" VERSION)" = v9 ] && [ "$(kv "$G/last.env" SERIAL)" = 9 ] \
  || fail "14a: 再两次有效检查应收轮并记下 last.env：$(cat "$W/out")"
fleet_state '{"servers": []}'; jq --arg a "$A" '.servers = [{id: $a, ver: "v8", avail: "available"}]' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
tick; [ ! -e "$G/round.env" ] || fail '14a: 这个序号发过的 A 不自动再补'
# 收轮以后才上线的 E：这个序号没发过它，自动补升（KIND=catchup），只升 E，两次检查后收轮，不改 last.env
E=0190a0b1-0000-7000-8000-00000000000e
jq --arg e "$E" '.servers += [{id: $e, ver: "v8", avail: "available"}]' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
rows "${ALL_OK[@]}" "$E 1 1 10 50 1000"; ended="$(kv "$G/last.env" ENDED)"; : >"$W/fleet/events"
man="$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
cp "$man" "$W/published"; echo >>"$man"; ticks 2
[ ! -e "$G/round.env" ] && [ -z "$(fev)" ] || fail '同版本同序号但清单不同，不得补升'
mv "$W/published" "$man"
tick; [ "$(kv "$G/round.env" KIND)" = catchup ] && [ "$(cat "$G/manual-ids")" = "$E" ] || fail "14a: 新上线的应自动补升：$(cat "$W/out")"
tick; [ "$(fev)" = "upgrade $E" ] || fail "14a: 补升只升 E：$(fev)"
ticks 4; [ ! -e "$G/round.env" ] && [ "$(kv "$G/last.env" ENDED)" = "$ended" ] || fail "14a: 补升两次检查后收轮、不改 last.env：$(cat "$W/out")"
tick; [ ! -e "$G/round.env" ] && [ "$(fev)" = "upgrade $E" ] || fail "14a: 补过的不再补：$(fev)"
rows "${ALL_OK[@]}"
run status && grep -qx 'LAST_VERSION=v9' "$W/out" || fail "14a: status 应打出上一轮：$(cat "$W/out")"

# 14a2. 固定试点（pilot-ids，node-upgrade.sh 照运维项目的 NODE_PILOT_IDS 写）：第 1 步先挑它，不按覆盖挑
drive_fresh; printf '%s\n%s\n' 0190a0b1-0000-7000-8000-0000000000ff "$D" >"$G/pilot-ids"; tick
[ "$(fev)" = "upgrade $D" ] || fail "14a2: 第 1 步应升试点里第一台能升的 D：$(fev)"

# 14b. 夜里不开轮；面板的变更没完不开轮、不开步；失败过的序号不自己开。primed：清掉轮次，「现在」放到给定时刻，下一分钟就能开轮
primed() { rm -rf "$G" "$M"; mkdir -p "$G"; rows "${ALL_OK[@]}"; fleet_state; day "$1"; }
primed 22:39; ticks 3; [ ! -e "$G/round.env" ] || fail '14b: 22:40 以后不该开轮'
primed 07:58; tick; [ ! -e "$G/round.env" ] || fail '14b: 08:00 以前不该开轮'
ticks 2; [ ! -e "$G/round.env" ] || fail '14b: 到白天不等于批准发布'
primed 10:00; marker panel 1200; tick; [ ! -e "$G/round.env" ] || fail '14b: 面板的变更没完不该开轮'
if start_plan; then fail '面板变更期间不得开轮'; fi
rm -f "$M"; tick; [ ! -e "$G/round.env" ] && start_plan || fail '14b: 面板变更结束后只按计划开轮'
primed 10:00; printf '9\tx\t误判\n' >"$G/failed-serials"; tick; [ ! -e "$G/round.env" ] || fail '14b: 失败过的序号不该自己开轮'
# 冻结（面板自动回滚后 upgrade.sh 写的 freeze）：不开轮、不开新的一步；status 列出来；解冻后下一分钟接着走
F="$SB/var/lib/pandora-upgrade/freeze"; mkdir -p "${F%/*}"
primed 10:00; printf 'kind=rolled-back\nversion=v2026.12.9\nid=fz1\n' >"$F"; tick; [ ! -e "$G/round.env" ] || fail '14b: 冻结中不该开轮'
run status && grep -qx 'FREEZE_ID=fz1' "$W/out" || fail "14b: status 应列出冻结：$(cat "$W/out")"
if start_plan; then fail '冻结期间不得开轮'; fi
rm -f "$F"; tick; [ ! -e "$G/round.env" ] && start_plan || fail '14b: 解冻后只按计划开轮'
printf 'kind=paused\nid=fz2\n' >"$F"; : >"$W/fleet/events"; tick
[ -z "$(fev)" ] && [ "$(kv "$G/round.env" WAVE)" = 0 ] && [ -z "$(kv "$G/round.env" HOLD_WHY)" ] || fail "14b: 冻结中不该开第 1 步、也不算出岔子：$(fev)；$(cat "$W/out")"
rm -f "$F"; tick; [ "$(fev)" = "upgrade $B" ] || fail "14b: 解冻后下一分钟开第 1 步：$(fev)"
# 这一步记下了、还没发出去（套接字连不上）时冻结：不补发；解冻后接着发。冻结中单独开步也拒绝
drive_fresh; jq '.rc = {"upgrade": 4}' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"; tick
[ "$(kv "$G/round.env" WAVE)" = 1 ] && [ -z "$(fev)" ] || fail "14b: 套接字连不上时第 1 步应记下、没发出去：$(fev)"
printf 'kind=paused\nid=fz3\n' >"$F"; jq 'del(.rc)' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"; tick
[ -z "$(fev)" ] || fail "14b: 冻结中不该补发：$(fev)"
if printf '%s\n' "$C" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" bash "$NR" wave 2 >"$W/out" 2>&1; then fail '14b: 冻结中单独开步应拒绝'; fi
rm -f "$F"; tick; [ "$(fev)" = "upgrade $B" ] || fail "14b: 解冻后应补发：$(fev)；$(cat "$W/out")"
drive_fresh; marker panel 1200; tick
[ -z "$(fev)" ] && [ "$(kv "$G/round.env" WAVE)" = 1 ] && [ "$(kv "$M" kind)" = panel ] && [ -z "$(kv "$G/round.env" HOLD_WHY)" ] || fail "14b: 面板变更没完时第 1 步记下但不下发：$(fev)"
rm -f "$M"; tick; [ "$(fev)" = "upgrade $B" ] || fail "14b: 面板变更完了下一分钟接着开第 1 步：$(fev)"
# 一直走到夜里：试点 22:38 发出、22:39 升完，22:41 两次检查过了已过 22:40，不开第 2 步；早上 08:00 起接着升其余
primed 22:36; tick; start_plan; tick; tick; green 2
[ "$(fev)" = "upgrade $B" ] && [ "$(kv "$G/round.env" WAVE)" = 1 ] && [ -n "$(kv "$G/round.env" WAVE1_DONE)" ] && [ "$(kv "$G/round.env" GREEN)" -ge 2 ] \
  || fail "14b: 夜里检查过了也不开第 2 步、试点照记升完：$(fev)；$(cat "$G/round.env")"
: >"$W/fleet/events"; green 20; [ -z "$(fev)" ] || fail "14b: 夜里不动节点：$(fev)"
day 07:59; T=$((T + 86400)); tick
[ "$(fev)" = "upgrade $A $C $D" ] || fail "14b: 早上 08:00 接着升其余：$(fev)；$(cat "$W/out")"

# 14c. 下发被拒：单台的原因码（没连着等）自动排除这一台、不暂停，试点那一步一台都没发出去就重挑；
# 发布包级的原因码（每台都会被拒）照旧暂停交值班
drive_fresh "{\"refuse\": {\"$B\": \"not_connected\"}}"; tick
[ -z "$(kv "$G/round.env" HOLD_WHY)" ] && [ ! -e "$M" ] \
  && awk -F '\t' -v b="$B" '$1 == b && $3 == "auto" && $4 ~ /not_connected/' "$G/skip.tsv" | grep -q . || fail "14c: 单台被拒应自动排除、退回重挑：$(cat "$G/round.env")；$(cat "$G/skip.tsv" 2>&1)"
ticks 2; [ "$(fev)" = "upgrade $B
upgrade $A" ] && [ "$(kv "$G/round.env" WAVE)" = 1 ] || fail "14c: 应换 A 当试点：$(fev)；$(cat "$W/out")"
drive_fresh "{\"refuse\": {\"$B\": \"binary_mismatch\"}}"; tick
[ "$(kv "$G/round.env" HOLD_WAVE)" = "$B" ] && grep -q 'binary_mismatch' "$G/round.env" && [ ! -s "$G/skip.tsv" ] || fail "14c: 发布包级的拒绝应暂停：$(cat "$G/round.env")"
tick; [ "$(verdict)" = hold ] && [ "$(grep -c . "$W/fleet/events")" = 1 ] || fail "14c: 暂停时不该重发：$(fev)"

# 14d. 升级没成（节点自己装回旧版）：暂停，B 进 HOLD；还在途的等，20 分钟没结局暂停
drive_fresh "{\"outcome\": {\"$B\": \"rolled_back\"}}"; tick; tick
[ "$(kv "$G/round.env" HOLD_WAVE)" = "$B" ] && grep -q 'rolled_back' "$G/round.env" && [ -z "$(kv "$G/round.env" WAVE1_DONE)" ] \
  || fail "14d: 没升成应暂停、不记升完：$(cat "$G/round.env")"
drive_fresh "{\"outcome\": {\"$B\": \"stay\"}}"; tick; ticks 18
[ -z "$(kv "$G/round.env" HOLD_WHY)" ] && [ ! -e "$M" ] || fail "14d: 在途 19 分钟应接着等，不拿标记挡面板：$(cat "$G/round.env")"
ticks 2; grep -q '没有结局' "$G/round.env" && [ "$(kv "$G/round.env" HOLD_WAVE)" = "$B" ] || fail "14d: 20 分钟没结局应暂停：$(cat "$G/round.env")"

superseded_setup() { # [round.env 追加的行]
  drive_fresh "{\"outcome\": {\"$B\": \"failed\"}}"; echo "$B" >"$G/pilot-ids"; ticks 3
  [ "$(verdict)" = hold ] && [ "$(kv "$G/round.env" HOLD_WAVE)" = "$B" ] && [ "$(fev)" = "upgrade $B" ] || fail "14j: 夹具：试点没升成应暂停：$(cat "$G/round.env")"
  [ -z "${1:-}" ] || printf '%s\n' "$1" >>"$G/round.env"
}
held_still() { # <用例名>：照旧暂停、没记失败、没换包、没再下发
  ticks 3
  [ -e "$G/round.env" ] && [ "$(verdict)" = hold ] && [ ! -s "$G/failed-serials" ] && [ "$(fev)" = "upgrade $B" ] \
    && grep -q '"serial":9' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" || fail "14j: $1 应照旧暂停：$(cat "$W/out")；$(cat "$G/round.env" 2>/dev/null)"
}
superseded_setup; held_still '没有更新的节点端'
superseded_setup; mkdir -p "$G/pending-dist"; printf '{"version":"v9b","serial":9}\n' >"$G/pending-dist/pdnd-manifest.json"; held_still 'pending-dist 序号不比锁定的大'
superseded_setup; mkdir -p "$G/pending-dist"; printf '{"version":"v10","serial":10}\n' >"$G/pending-dist/pdnd-manifest.json"
printf 'HOLD_LOST=%s\n' "$C" >>"$G/round.env"; held_still '健康闸自己也暂停着'
superseded_setup 'KIND=manual'; mkdir -p "$G/pending-dist"; printf '{"version":"v10","serial":10}\n' >"$G/pending-dist/pdnd-manifest.json"; held_still '点名升级'
marker="$SB/opt/pandora/pdnd-dist-versions/withdrawn/version-v9"
mkdir -p "$marker"
held_still '只撤回，未批准接替'
p="$G/pending-dist"
echo PANDORA_RELEASE_VERSION=v10 >"$SB/opt/pandora/release.env"
for arch in amd64 arm64; do
  echo "$arch" >"$p/pandora-native-linux-$arch"
  echo "PANDORA_NATIVE_ARTIFACT_${arch^^}_SHA256=$(echo "$arch" | sha256sum | cut -c1-64)" >>"$SB/opt/pandora/release.env"
done
echo fixture >"$p/pdnd-manifest.json.sig"
run status --ro
token=$(kv "$W/out" REPLACEMENT); token=${token%% *}
[[ $token =~ ^[a-f0-9]{64}$ ]] || fail '14j: 没有接替标识'
sha=$(sha256sum "$G/pending-dist/pdnd-manifest.json" | cut -c1-64)
rm "$p/pdnd-manifest.json.sig"
if run publish start T-x --replace "$token" --pin v10 10 "$sha"; then fail '14j: 缺签名仍接替'; fi
echo fixture >"$p/pdnd-manifest.json.sig"
printf 'STARTED=%s\n' "$T" >>"$G/round.env"
if run publish start T-x --replace "$token" --pin v10 10 "$sha"; then fail '14j: 旧轮已变仍接替'; fi
[ -e "$G/pending-dist" ] && [ "$(kv "$G/round.env" VERSION)" = v9 ] || fail '14j: 过期计划换包'
rmdir "$marker"; rm -f "$G/pilot-ids"
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"

# 14e. 连不上套接字（面板正在重启，fleet 退 4）：5 分钟内下一分钟再发，5 分钟还发不出去暂停
drive_fresh '{"rc": {"upgrade": 4}}'; tick; ticks 3
[ -z "$(kv "$G/round.env" HOLD_WHY)" ] && [ "$(kv "$G/round.env" WAVE)" = 1 ] || fail "14e: 5 分钟内不该暂停：$(cat "$G/round.env")"
jq 'del(.rc)' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
tick; tick; [ "$(fev)" = "upgrade $B" ] && [ -n "$(kv "$G/round.env" WAVE1_DONE)" ] || fail "14e: 面板回来后应接着发：$(fev)；$(cat "$W/out")"
drive_fresh '{"rc": {"upgrade": 4}}'; tick; ticks 5
grep -q '5 分钟没发出去' "$G/round.env" || fail "14e: 5 分钟还发不出去应暂停：$(cat "$G/round.env")"

# 14f. 可升到的不是锁定的版本：暂停
drive_fresh; tick
jq --arg c "$C" '(.servers[] | select(.id == $c) | .tgt) = "v10"' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
: >"$W/fleet/events"; green 4
[ -z "$(fev)" ] && grep -q 'pdnd-dist 没锁住' "$G/round.env" || fail "14f: 版本没锁住应暂停：$(fev)；$(cat "$G/round.env")"
# 14h. 包锁：轮次期间面板带来的更新节点端收在 pending-dist，这一轮只升锁定的那一版，收轮时才换上
drive_fresh; tick; tick
mkdir -p "$G/pending-dist"; printf '{"version":"v10","serial":10}\n' >"$G/pending-dist/pdnd-manifest.json"
grep -q '"serial":9' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" || fail '14h: 收轮之前不该换包'
for _ in $(seq 1 10); do [ -e "$G/round.env" ] || break; tick; done
[ ! -e "$G/round.env" ] && grep -q '"serial":10' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" && [ "$(kv "$G/last.env" VERSION)" = v9 ] \
  || fail "14h: 应收轮、换上新包、记下上一轮：$(cat "$W/out")；$(cat "$G/round.env" 2>/dev/null)"
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"

# 14i. 上一版脚本开的、第 3 步在途的轮次（生产 12-13 的样子）：第 1、2 步已升完，第 3 步发了 D、还在等结局，C 当权限组保底留着；
# 上一版拿着 25 分钟的 node-wave 标记；暂不升名单里有 auto/scope 与探测缺样的旧记录；有一个推进暂停没解除。
# 换上新脚本：暂停不放开、不重发 D；resume 后等到 D 的结局、放掉标记，两次检查后升留下的 C（第 4 步），再两次检查收轮；
# 旧的排除照留（不当成升过、不自动放开）
drive_fresh; tick; tick
jq --arg a "$A" --arg b "$B" --arg d "$D" '(.servers[] | select(.id == $a or .id == $b) | .ver) = "v9" | (.servers[] | select(.id == $a or .id == $b) | .avail) = "up_to_date"
  | (.servers[] | select(.id == $d) | .last) = "sent" | .outcome[$d] = "stay"' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
printf '%s\n' "$A" >"$G/wave2"; printf '%s\tsent\n' "$A" >"$G/sent2.tsv"; cp "$G/base1.tsv" "$G/base2.tsv"
printf '%s\n' "$D" >"$G/wave3"; printf '%s\tsent\n' "$D" >"$G/sent3.tsv"; cp "$G/base1.tsv" "$G/base3.tsv"
printf 'WAVE=3\nWAVE2_AT=%s\nWAVE2_DONE=%s\nWAVE3_AT=%s\nWAVE3_SENT=%s\nWAVE3_DONE=\nGREEN=31\nHOLD_WHY=推进暂停：升前真连预检等满 10 分钟\n' "$T" "$T" "$T" "$T" >>"$G/round.env"
E1=0190a0b1-0000-7000-8000-0000000000e1 E2=0190a0b1-0000-7000-8000-0000000000e2
printf '%s\t1\tauto\tscope\n%s\t1\tauto\t升前真连失败或缺样\n' "$E1" "$E2" >"$G/skip.tsv"
run lease node-wave 25 v9 auto; : >"$W/fleet/events"
ticks 3
[ -z "$(fev)" ] && [ -n "$(kv "$G/round.env" HOLD_WHY)" ] && [ "$(verdict)" = hold ] && [ "$(kv "$M" kind)" = node-wave ] || fail "14i: 旧暂停不该自动放开、不该重发：$(fev)；$(cat "$G/round.env")"
run resume || fail '14i: resume 应成功'
tick; [ -z "$(fev)" ] && [ -z "$(kv "$G/round.env" WAVE3_DONE)" ] || fail "14i: D 还在途，不重发、不记升完：$(fev)"
jq --arg d "$D" 'del(.outcome[$d])' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
tick; [ -n "$(kv "$G/round.env" WAVE3_DONE)" ] && [ ! -e "$M" ] && [ -z "$(fev)" ] || fail "14i: D 有结局后应记升完、放掉旧标记：$(fev)；$(cat "$G/round.env")"
ticks 3; [ "$(fev)" = "upgrade $C" ] && [ "$(kv "$G/round.env" WAVE)" = 4 ] || fail "14i: 两次检查后应升留下的 C：$(fev)；$(cat "$W/out")"
for _ in $(seq 1 6); do [ -e "$G/round.env" ] || break; tick; done
[ ! -e "$G/round.env" ] && [ "$(fev)" = "upgrade $C" ] && [ "$(kv "$G/last.env" VERSION)" = v9 ] || fail "14i: 第 4 步检查过应收轮：$(fev)；$(cat "$W/out")"
grep -q "^$E1"$'\t1\tauto\tscope' "$G/skip.tsv" && grep -q "^$E2" "$G/skip.tsv" || fail "14i: 旧的排除应照留：$(cat "$G/skip.tsv")"

# 14g. 记下这一步、还没有下发记录时被打断（或上一版脚本开的这一步没升完）：暂停，不把没发的一步记成升完（oracle 12-11）
drive_fresh
run lease node-wave 25 v9 auto
printf '%s\n' "$B" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" wave 1 >"$W/out" 2>&1 || fail '14g: 记第 1 步应成功'
[ ! -e "$G/sent1.tsv" ] || fail '14g: 夹具不该有下发记录'
tick; tick
[ -z "$(kv "$G/round.env" WAVE1_DONE)" ] && grep -q '没有下发记录' "$G/round.env" && [ -z "$(fev)" ] \
  || fail "14g: 没有下发记录不能记升完、也不该盲发：$(fev)；$(cat "$G/round.env")"

# 14r. 定向退回与待恢复清单（12-12 审查）：判坏里有程序故障迹象的面板机当场经通道退回；回到旧版后核四项（摘要、心跳、
# 在跑的节点、升前连通过的节点真连）都过才移出；退不了、退 3 次不成、回到了 15 分钟核不过的交值班（gate=bad），清单不空不开新的一轮
OLD=$(printf 'a%.0s' {1..64}) NEW=$(printf 'b%.0s' {1..64})
cp "$W/node_names" "$W/node_names.bak" 2>/dev/null || :; cp "$W/probe/nodes.tsv" "$W/nodes.bak" 2>/dev/null || :
revert_setup() { # [fleet_state 的 json 片段] [base2]：开轮、第 1 步升 B（升前探测站连通过 B节点）、成功；B 的在跑节点随后掉到 0；
  # base2：另有一个后开的步的基线里 B 已经是 0（基线记全部服务器），核对只该认 B 所在那一步的
  drive_fresh "${1:-}"; printf '%s\tB节点\n' "$B" >"$W/node_names"; printf 'B节点\t%s\tok\n' $((T - 100)) >"$W/probe/nodes.tsv"
  echo "$OLD" >"$W/revert_target"
  tick; tick; [ -n "$(kv "$G/round.env" WAVE1_DONE)" ] || fail "14r: 第 1 步应升完：$(cat "$W/out")"
  jq --arg b "$B" --arg o "$OLD" --arg n "$NEW" '.prev_sha = $o | (.servers[] | select(.id == $b) | .sha) = $n' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
  if [ "${2:-}" = connection ]; then
    printf '%s\t0\n' "$B" >"$W/evidence"
    : >"$W/fleet/events"
    printf '%s\tC节点\n' "$C" >>"$W/node_names"
    rows "${ALL_OK[0]}" "$B 1 1 0 0 0" "${ALL_OK[@]:2}"
    return
  fi
  [ -z "${2:-}" ] || printf '%s\t0\t-\t-\t-\t1\n' "$B" >"$G/base2.tsv"
  printf '%s\t1\n' "$B" >"$W/evidence"
  : >"$W/fleet/events"; rows "${ALL_OK[0]}" "$B 1 0 80 400 800000" "${ALL_OK[@]:2}"; ticks 2
}
revert_setup '' connection
for result in fail fail fail fail fail fail fail ok ok; do
  printf 'B节点\t%s\tfail\nC节点\t%s\t%s\n' "$((T+120))" "$((T+120))" "$result" >>"$W/probe/nodes.tsv"
  tick
  [ ! -s "$G/failed-serials" ] && [ ! -s "$W/fleet/events" ] || fail '14r: 没有两次同轮成功的旧版对照不应退'
  tick
done
[ "$(verdict)" = hold ] && [ ! -s "$G/failed-serials" ] && [ ! -s "$W/fleet/events" ] || fail '14r: 入口断网但管理通道在线，不能退'
printf '%s\t1\n' "$B" >"$W/evidence"; tick
[ "$(verdict)" = bad ] && [ "$(cat "$W/fleet/events")" = "revert $B" ] || fail "14r: 仅退真实连接下降的 B：$(cat "$G/gate.env")"
tick; printf 'B节点\t%s\tok\n' "$T" >>"$W/probe/nodes.tsv"; tick
[ ! -e "$G/round.env" ] && [ "$(wc -l <"$G/failed-serials")" = 1 ] && [ "$(cut -f6 "$G/history.tsv")" = failed ] || fail '14r: 恢复后应自动收轮且只记一次失败'
revert_setup
[ "$(verdict)" = bad ] && grep -qx "revert $B" "$W/fleet/events" && [ "$(cut -f1,2 "$G/revert.tsv")" = "$B"$'\twait' ] \
  || fail "14r: B 在跑的节点掉了，判坏后应当场经通道退回、进待恢复清单：$(fev)；$(cat "$G/revert.tsv" 2>&1)；$(cat "$W/out")"
tick; [ "$(cut -f1 "$G/revert.tsv")" = "$B" ] || fail "14r: 回到旧版、但探测站还没在回到之后连通过 B节点，不该移出：$(cat "$G/revert.tsv")"
printf 'B节点\t%s\tok\n' "$T" >>"$W/probe/nodes.tsv"; tick
[ ! -s "$G/revert.tsv" ] && grep -q "$B"$'\tok\t' "$G/revert-log.tsv" && [ "$(grep -c '^revert' "$W/fleet/events")" = 1 ] \
  || fail "14r: 四项都过应移出、记进 revert-log、不再发退回：$(cat "$G/revert.tsv")；$(cat "$G/revert-log.tsv")；$(fev)"
# 经通道退不了（没有可退的那一版）：马上交值班；清单不空时收轮后不开新的一轮，手动开也拒绝
revert_setup "{\"refuse_revert\": {\"$B\": \"nothing_to_revert\"}}"
[ "$(cut -f2 "$G/revert.tsv")" = gaveup ] && grep -q 'nothing_to_revert' "$G/revert.tsv" || fail "14r: 退不了应马上交值班：$(cat "$G/revert.tsv")"
run status && grep -q "^REVERT_GAVEUP=$B:" "$W/out" || fail "14r: status 应列出交值班的：$(cat "$W/out")"
run end failed '测试' >/dev/null
# 四类登记：B 发过升级、收轮时已不是这一轮的版本（假 fleet 的 ver 还是 v9 时算还在新版）
tail -n 1 "$G/history.tsv" | awk -F '\t' -v b="$B" 'NF == 13 && ($11 ~ b || $12 ~ b) && $13 !~ b' | grep -q . \
  || fail "14r: 收轮应登记 B（还在新版或退回了）、不算没升：$(tail -n 1 "$G/history.tsv")"
rc=0; start_plan || rc=$?
[ "$rc" = 1 ] && grep -q '待恢复清单' "$W/out" && [ ! -e "$G/round.env" ] || fail "14r: 清单不空不该开轮：$rc $(cat "$W/out")"
# 退了没成：10 分钟一次，3 次还没回到旧版交值班
revert_setup "{\"routcome\": {\"$B\": \"failed\"}}"
ticks 9; [ "$(grep -c '^revert' "$W/fleet/events")" = 1 ] || fail "14r: 10 分钟内不该重发退回：$(fev)"
ticks 11; [ "$(grep -c '^revert' "$W/fleet/events")" = 3 ] && [ "$(cut -f2 "$G/revert.tsv")" = wait ] || fail "14r: 应重试到第 3 次：$(fev)；$(cat "$G/revert.tsv")"
ticks 12; [ "$(grep -c '^revert' "$W/fleet/events")" = 3 ] && [ "$(cut -f2 "$G/revert.tsv")" = gaveup ] && grep -q '退了 3 次' "$G/revert.tsv" \
  || fail "14r: 退 3 次不成应交值班、不再发：$(fev)；$(cat "$G/revert.tsv")"
# 值班在节点机上退好了（摘要回到旧版、真连通）：gaveup 的照样核，四项都过自动移出，不再发退回
jq --arg b "$B" --arg o "$OLD" '(.servers[] | select(.id == $b) | .sha) = $o' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
printf 'B节点\t%s\tok\n' $((T + 90000)) >>"$W/probe/nodes.tsv"; tick
[ ! -s "$G/revert.tsv" ] && [ "$(grep -c '^revert' "$W/fleet/events")" = 3 ] && tail -n 1 "$G/revert-log.tsv" | grep -q "$B"$'\tok\t' \
  || fail "14r: 值班退好后应自动移出：$(cat "$G/revert.tsv")；$(fev)；$(cat "$W/out")"
# 回到了旧版，但在跑的节点一直是 0：15 分钟后交值班（后开的步的基线里它已经是 0 也不算过）
revert_setup "" base2; jq --arg b "$B" '(.servers[] | select(.id == $b) | .serving) = 0' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
printf 'B节点\t%s\tok\n' $((T + 3000)) >>"$W/probe/nodes.tsv"
ticks 14; [ "$(cut -f2 "$G/revert.tsv")" = wait ] || fail "14r: 15 分钟内不该交值班：$(cat "$G/revert.tsv")"
ticks 2; [ "$(cut -f2 "$G/revert.tsv")" = gaveup ] && grep -q '在跑的节点 0' "$G/revert.tsv" || fail "14r: 回到旧版 15 分钟核不过应交值班：$(cat "$G/revert.tsv")"
# 值班 round-stop 处理过的交给面板机复核（revert-add）；读不出退回目标的直接交值班
rm -f "$W/revert_target"; printf '%s\n' "$A" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" bash "$NR" revert-add '值班退回' >/dev/null
awk -F '\t' -v a="$A" '$1 == a && $2 == "gaveup" && $9 ~ /没有可退的目标/ { f = 1 } END { exit !f }' "$G/revert.tsv" || fail "14r: 没有退回目标应交值班：$(cat "$G/revert.tsv")"
# 没有目标的核不了，只能值班 revert-clear 移出（要原因、不在清单里的拒绝）；tick 不动它
tick; grep -q "^$A"$'\tgaveup' "$G/revert.tsv" || fail "14r: 没有目标的 gaveup 不该被 tick 移出：$(cat "$G/revert.tsv")"
rc=0; printf '%s\n' "$A" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" bash "$NR" revert-clear >/dev/null 2>&1 || rc=$?
[ "$rc" = 64 ] || fail "14r: revert-clear 没给原因应退 64：$rc"
rc=0; printf '%s\n' "$C" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" bash "$NR" revert-clear '查过了' >/dev/null 2>&1 || rc=$?
[ "$rc" = 1 ] && grep -q "^$A" "$G/revert.tsv" || fail "14r: 不在清单里的应拒绝、什么都不动：$rc"
printf '%s\n' "$A" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" bash "$NR" revert-clear '机器重装了' >/dev/null \
  && ! grep -q "^$A" "$G/revert.tsv" && tail -n 1 "$G/revert-log.tsv" | grep -q "$A"$'\tclear\t值班移出：机器重装了' \
  || fail "14r: revert-clear 应移出并记原因：$(cat "$G/revert.tsv")；$(tail -n 2 "$G/revert-log.tsv")"
rm -rf "$G"; cp "$W/node_names.bak" "$W/node_names" 2>/dev/null || rm -f "$W/node_names"; cp "$W/nodes.bak" "$W/probe/nodes.tsv" 2>/dev/null || rm -f "$W/probe/nodes.tsv"

# 15. 统一入口（prod-upgrade.sh）用的三样：暂停自动开轮、暂不升名单、点名升级
sin() { local i=$1; shift; printf '%s\n' "$@" | NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$NR" $i >"$W/out" 2>&1; }
# 15a. 「节点先不动」：暂停时攒够取样也不开轮；清掉后下一分钟开
primed 10:00; run pause set T-x '面板先升' || fail '15a: pause set 应成功'
ticks 3; [ ! -e "$G/round.env" ] || fail '15a: 暂停时不该自己开轮'
run status && grep -qx 'PAUSE_WHY=面板先升' "$W/out" || fail "15a: status 应报暂停：$(cat "$W/out")"
run pause clear; tick; [ ! -e "$G/round.env" ] && start_plan || fail '15a: 解除暂停不能代替节点计划'
# 自动的一轮开了之后再暂停：不开新的一步，清掉后接着走
drive_fresh; run pause set T-x; : >"$W/fleet/events"; ticks 3
[ -z "$(fev)" ] && [ "$(kv "$G/round.env" WAVE)" = 0 ] || fail "15a: 暂停时自动的轮次不该开新的一步：$(fev)"
run pause clear; tick; [ "$(fev)" = "upgrade $B" ] || fail "15a: 清掉暂停应接着开第 1 步：$(fev)"
# 15b. 暂不升名单：自动的轮次挑第 1 步时跳过 B（覆盖最多），各步都不挑它；status 列出来；del 之后照常
primed 10:00; sin "skip add T-x 曼谷先别管" "$B" || fail "15b: skip add 应成功：$(cat "$W/out")"
tick; start_plan; tick; [ "$(fev)" = "upgrade $A" ] || fail "15b: 第 1 步不该挑暂不升名单里的 B：$(fev)"
run status && grep -qx "SKIP_IDS=$B" "$W/out" || fail "15b: status 应列暂不升名单：$(cat "$W/out")"
: >"$W/fleet/events"; green 31; green 31
! grep -q "$B" "$W/fleet/events" || fail "15b: 之后各步也不该升 B：$(fev)"
sin "skip del" "$B"; [ ! -s "$G/skip.tsv" ] || fail '15b: skip del 应移出名单'
# 15c. 点名升级：锁定版本（版本、序号、清单摘要任一不对退 8、什么都不动），点到暂不升名单退 1；
# 暂停不挡点名；只发名单，不写 last.env，记进 history
primed 10:00; run pause set T-x; tick
SHA="$(sha256sum "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" | cut -c1-64)"
rc=0; sin "publish manual T-x v8 9 $SHA" "$A" "$D" || rc=$?
[ "$rc" = 8 ] && [ ! -e "$G/round.env" ] && grep -q '变了' "$W/out" || fail "15c: 版本不对应退 8、不开：$rc $(cat "$W/out")"
rc=0; sin "publish manual T-x v9 9 $(printf '%064d' 0)" "$A" || rc=$?
[ "$rc" = 8 ] && grep -q '同一份节点端源码重新编的' "$W/out" || fail "15c: 同序号重编的包也应退 8 并说明：$rc $(cat "$W/out")"
sin "skip add T-x" "$C"; rc=0; sin "publish manual T-x v9 9 $SHA" "$A" "$C" || rc=$?
[ "$rc" = 1 ] && [ ! -e "$G/round.env" ] || fail "15c: 点到暂不升名单里的应退 1：$rc $(cat "$W/out")"
sin "publish manual T-x v9 9 $SHA" "$A" "$D" "$A" || fail "15c: 点名升级应开：$(cat "$W/out")"
[ "$(kv "$G/round.env" KIND)" = manual ] && [ "$(grep -c . "$G/manual-ids")" = 2 ] || fail "15c: 应记成点名、去重：$(cat "$G/round.env")"
: >"$W/fleet/events"; tick
[ "$(fev)" = "upgrade $A $D" ] && [ ! -e "$M" ] || fail "15c: 应一步下发点到的 A、D：$(fev)；$(cat "$W/out")"
tick; [ -n "$(kv "$G/round.env" WAVE1_DONE)" ] || fail "15c: 都成功应记升完：$(cat "$G/round.env")"
run status && grep -q "^SENT=$A:sent,$D:sent" "$W/out" || fail "15c: status 应列每台的下发结果：$(cat "$W/out")"
: >"$W/fleet/events"; green 1; [ -e "$G/round.env" ] || fail '15c: 只有一次有效检查不该收轮'
green 1
[ ! -e "$G/round.env" ] && [ -z "$(fev)" ] && [ ! -e "$G/last.env" ] || fail "15c: 绿满应收轮、不升别的、不写 last.env：$(fev)；$(cat "$W/out")"
tail -n 1 "$G/history.tsv" | awk -F '\t' -v ids="$A,$D" '$3 == "manual" && $4 == "v9" && $6 == "ok" && $7 == "T-x" && $8 == ids { f = 1 } END { exit !f }' \
  || fail "15c: history 应记下这次点名升级：$(cat "$G/history.tsv")"
# 四类登记：A、D 都升上了、收轮时还在新版（第 11 列带装好的时刻），没有退回的、没升的
tail -n 1 "$G/history.tsv" | awk -F '\t' -v a="$A" -v d="$D" 'NF == 13 && $11 ~ ("(^|,)" a ":[0-9]+") && $11 ~ ("(^|,)" d ":[0-9]+") && $12 == "" && $13 == ""' | grep -q . \
  || fail "15c: 应按四类登记：$(tail -n 1 "$G/history.tsv")"
run status && grep -qx 'HIST_KIND=manual' "$W/out" || fail "15c: status 应带最近一次收轮：$(cat "$W/out")"
tick; [ ! -e "$G/round.env" ] || fail '15c: 暂停着，点名升级收轮后也不该自己开轮'

# 15c2. 一步每分钟至多发 SEND_BATCH 台（12-12 一次发 36 台撑爆面板内存）：剩下的下一分钟接着发，发完才等结局
fleet_state; export NODE_ROUND_SEND_BATCH=1
sin "publish manual T-x v9 9 $SHA" "$A" "$D" || fail "15c2: 点名升级应开：$(cat "$W/out")"
tick; [ "$(fev)" = "upgrade $A" ] && [ -z "$(kv "$G/round.env" WAVE1_DONE)" ] || fail "15c2: 第一分钟只发 1 台：$(fev)；$(cat "$W/out")"
tick; [ "$(fev)" = "upgrade $A
upgrade $D" ] && [ -n "$(kv "$G/round.env" WAVE1_DONE)" ] || fail "15c2: 第二分钟发 D，都发完、都成功才记升完：$(fev)；$(cat "$G/round.env")"
unset NODE_ROUND_SEND_BATCH; green 31; [ ! -e "$G/round.env" ] || fail "15c2: 绿满应收轮：$(cat "$W/out")"
run pause clear; ticks 3; [ ! -e "$G/round.env" ] && [ "$(wc -l <"$W/fleet/events")" = 2 ] || fail '15c: 点名升级后不能扩大范围'
# 15c3. 自动的轮次第 2 步发了一半（A 已发、还在途，D 没发），每一批之前再看：
# 「先不动」与暂不升名单挡住没发的（记成不发，A 照等结局）；A 明确没升成就暂停、不发 D；面板的变更占着就下一分钟再发，接着发时重新拿变更标记
midstep() {
  drive_fresh; tick; tick; [ -n "$(kv "$G/round.env" WAVE1_DONE)" ] || fail "15c3: 第 1 步应升完：$(cat "$G/round.env")"
  printf 'WAVE=2\nWAVE2_AT=%s\nWAVE2_SENT=%s\nWAVE2_DONE=\n' "$T" "$T" >>"$G/round.env"
  printf '%s\n%s\n' "$A" "$D" >"$G/wave2"; printf '%s\tsent\n' "$A" >"$G/sent2.tsv"
  jq --arg a "$A" '(.servers[] | select(.id == $a) | .last) = "sent" | .outcome[$a] = "stay"' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
  : >"$W/fleet/events"; export NODE_ROUND_SEND_BATCH=1
}
midstep; touch "$G/dist-invalid"; tick
[ -z "$(fev)" ] && grep -q '换包' "$G/round.env" || fail "15c3: 换包中断不该续发：$(fev)"
midstep; echo ' ' >>"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"; tick
[ -z "$(fev)" ] && grep -q '清单' "$G/round.env" || fail "15c3: 清单改变不该续发：$(fev)"
cp "$G/dist/pdnd-manifest.json" "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
midstep; sed -i '/^MANIFEST_SHA=/d' "$G/round.env"; tick
[ "$(fev)" = "upgrade $D" ] || fail '15c3: 旧轮锁定副本与现场相同时允许续发'
midstep; run pause set T-x; tick
[ -z "$(fev)" ] && [ "$(awk -F '\t' -v d="$D" '$1 == d { s = $2 } END { print s }' "$G/sent2.tsv")" = skip ] || fail "15c3: 先不动时不该接着发 D：$(fev)；$(cat "$G/sent2.tsv")"
jq --arg a "$A" 'del(.outcome[$a])' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"; tick
[ -n "$(kv "$G/round.env" WAVE2_DONE)" ] || fail "15c3: A 有结局后这一步应升完（D 记成不发）：$(cat "$G/round.env")"
run pause clear
midstep; sin "skip add T-x" "$D"; tick
[ -z "$(fev)" ] && grep -qx "$D"$'\tskip' "$G/sent2.tsv" || fail "15c3: 进了暂不升名单的不该接着发：$(fev)；$(cat "$G/sent2.tsv")"
midstep; jq --arg a "$A" '.outcome[$a] = "failed"' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"; tick
[ -z "$(fev)" ] && grep -q '没升成' "$G/round.env" && [ "$(kv "$G/round.env" HOLD_WAVE)" = "$A" ] || fail "15c3: A 没升成应暂停、不发 D：$(fev)；$(cat "$G/round.env")"
midstep; marker panel 1200; tick
[ -z "$(fev)" ] && [ -z "$(kv "$G/round.env" HOLD_WHY)" ] || fail "15c3: 面板的变更占着时不接着发、也不暂停：$(fev)；$(cat "$G/round.env")"
rm -f "$M"; tick
[ "$(fev)" = "upgrade $D" ] && [ ! -e "$M" ] || fail "15c3: 面板的变更完了应接着发 D，发完放掉标记：$(fev)；$(cat "$M" 2>&1)"
# 15c4. 面板 serve 内存到了上限的六成：这一分钟不发、不暂停，降下来接着发；连着 15 分钟都这样才暂停交值班
CG="$SB/sys/fs/cgroup/system.slice/pandora-serve.service"; mkdir -p "$CG"; echo 536870912 >"$CG/memory.max"
midstep; echo 330000000 >"$CG/memory.current"; tick
[ -z "$(fev)" ] && [ -z "$(kv "$G/round.env" HOLD_WHY)" ] && grep -q '这一分钟先不发' "$W/out" || fail "15c4: 内存到了六成不该发、不该暂停：$(fev)；$(cat "$W/out")"
echo 300000000 >"$CG/memory.current"; tick
[ "$(fev)" = "upgrade $D" ] || fail "15c4: 内存降到六成以下应接着发：$(fev)；$(cat "$W/out")"
midstep; echo 330000000 >"$CG/memory.current"; ticks 14
[ -z "$(fev)" ] && [ -z "$(kv "$G/round.env" HOLD_WHY)" ] || fail "15c4: 15 分钟内只等、不暂停：$(fev)；$(cat "$G/round.env")"
ticks 2; [ -z "$(fev)" ] && grep -q '内存一直在上限' "$G/round.env" || fail "15c4: 连着 15 分钟内存高应暂停：$(fev)；$(cat "$G/round.env")"
# 冻结了 16 分钟（这期间不跑到下发），解冻后第一次碰到内存高：只等、不暂停（连续超限从第一次碰到算，不从上一批算）
echo 200000000 >"$CG/memory.current"; midstep; printf 'kind=rolled-back\nid=fz\n' >"$F"; ticks 16
rm -f "$F"; echo 330000000 >"$CG/memory.current"; tick
[ -z "$(fev)" ] && [ -z "$(kv "$G/round.env" HOLD_WHY)" ] || fail "15c4: 解冻后第一次内存高不该暂停：$(fev)；$(cat "$G/round.env")"
rm -rf "$SB/sys"
unset NODE_ROUND_SEND_BATCH
# 15e. 排除、其余先不动、解除暂停跟着开轮在同一次持锁里做：版本不对（8）什么都不改；名单丢了不拿上一轮的 .next 发；
# 自动开轮也能锁定版本（--pin）
primed 10:00; run pause set T-x; tick; run pause clear; SHA="$(sha256sum "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" | cut -c1-64)"
rc=0; sin "publish manual T-x v8 9 $SHA --skip-ids $D --hold-rest" "$A" || rc=$?
[ "$rc" = 8 ] && [ ! -s "$G/skip.tsv" ] && [ ! -e "$G/pause.env" ] || fail "15e: 版本不对应退 8、不排除、不暂停：$rc $(cat "$W/out")"
sin "publish manual T-x v9 9 $SHA --skip-ids $D --hold-rest" "$A" || fail "15e: 点名升级应开：$(cat "$W/out")"
grep -q "^$D" "$G/skip.tsv" && [ -e "$G/pause.env" ] || fail "15e: 开成之后应排除 D、暂停自动开轮"
printf '%s\n' "$C" >"$G/.next"; rm -f "$G/manual-ids"; : >"$W/fleet/events"; tick
[ -z "$(fev)" ] && grep -q '名单（manual-ids）丢了' "$G/round.env" || fail "15e: 名单丢了不该下发任何一台：$(fev)；$(cat "$G/round.env")"
run end ok
rc=0; run publish start T-x --pin v8 9 "$SHA" --unpause || rc=$?
[ "$rc" = 8 ] && [ ! -e "$G/round.env" ] && [ -e "$G/pause.env" ] || fail "15e: 自动开轮锁定的版本不对应退 8、不解除暂停：$rc"
run publish start T-x --pin v9 9 "$SHA" --skip-ids "$B" --unpause || fail "15e: 锁定版本开轮应成功：$(cat "$W/out")"
[ "$(kv "$G/round.env" KIND)" = auto ] && [ ! -e "$G/pause.env" ] && grep -q "^$B" "$G/skip.tsv" || fail "15e: 开成后应解除暂停、排除 B"
run end ok; sin "skip del" "$B" "$D"
# 开轮的附带选项没写成（暂不升名单写不进去）：轮次留在「开轮没做完」的暂停里，推进一台都不发
rm -f "$G/skip.tsv"; mkdir "$G/skip.tsv"; rc=0; sin "publish manual T-x v9 9 $SHA --skip-ids $D" "$A" || rc=$?
[ "$rc" != 0 ] && grep -q '开轮没做完' "$G/round.env" || fail "15e: 排除写不进去应失败并留着暂停：$rc $(cat "$G/round.env" 2>/dev/null)"
: >"$W/fleet/events"; tick; tick; [ -z "$(fev)" ] || fail "15e: 开轮没做完不该下发：$(fev)"
rmdir "$G/skip.tsv"; run end ok
# status --ro 不起定时器（沙盒里本来不起，这里只核参数认得）
run status --ro && grep -q '^ROUND=none' "$W/out" || fail "15e: status --ro 应照常打出：$(cat "$W/out")"

# 15d. 值班复核的结论记进这一轮（职责划分：机器、线路的只记「不归开发」），收轮时并进 history 的原因；没有轮次时拒绝
drive_fresh; run note '不归开发：对照组一起掉，线路问题' || fail "15d: note 应成功：$(cat "$W/out")"
run end ok; tail -n 1 "$G/history.tsv" | cut -f9 | grep -qx '不归开发：对照组一起掉，线路问题' || fail "15d: history 的原因应带上：$(tail -n 1 "$G/history.tsv")"
rc=0; run note x || rc=$?; [ "$rc" = 1 ] || fail "15d: 没有轮次时 note 应退 1，实际 $rc"
# 16. 下发前的可达性：最近 30 分钟掉过线的马上自动排除（记 auto，恢复后补升），挑别的升，不拖累别的机器
B_OFF=("$A 1 2 100 500 1000000" "$B 0 1 80 400 800000" "$C 1 2 100 500 1000000" "$D 1 1 90 450 900000")
drive_fresh; rows "${B_OFF[@]}"; tick
[ -z "$(fev)" ] && [ -z "$(kv "$G/round.env" HOLD_WHY)" ] && awk -F '\t' -v b="$B" '$1 == b && $3 == "auto"' "$G/skip.tsv" | grep -q . \
  || fail "16a: B 掉过线应自动排除、这一分钟不发：$(fev)；$(cat "$W/out")"
grep -q "	add	$B	" "$G/skip-log.tsv" || fail "16a: 自动排除应记进 skip-log"
tick; [ "$(fev)" = "upgrade $A" ] || fail "16a: 排除 B 后应挑别的升：$(fev)；$(cat "$W/out")"
run status && grep -qx "SKIP_AUTO_IDS=$B" "$W/out" || fail "16a: status 应列出自动排除：$(cat "$W/out")"
# 人再排除一次：覆盖自动排除（之后不会被自动放开）
printf '%s\n' "$B" | run skip add T-x '人排除' && awk -F '\t' -v b="$B" '$1 == b { print $3 }' "$G/skip.tsv" | grep -qx T-x \
  || fail "16a: 人加的应覆盖自动排除：$(cat "$G/skip.tsv")"
awk -F '\t' -v b="$B" '$1 != b' "$G/skip.tsv" >"$W/s"; printf '%s\t1\tauto\tx\n' "$B" >>"$W/s"; mv "$W/s" "$G/skip.tsv"
# 16c. 恢复：取样连续 30 分钟在线还不够，探测站没连通过不放开；连通 3 次后放开、等补升
printf '%s\tB 节点\n' "$B" >"$W/node_names"; : >"$W/probe/nodes.tsv"
rows "${ALL_OK[@]}"; ticks 31
grep -q "^$B" "$G/skip.tsv" || fail "16c: 探测站没连通过不该放开"
printf '%s\t第二条\n' "$B" >>"$W/node_names"
printf 'B 节点\t%s\tok\n' $((T - 500)) $((T - 300)) $((T - 100)) >"$W/probe/nodes.tsv"; tick
grep -q "^$B" "$G/skip.tsv" || fail '16c: 一条连通三次，另一条缺样仍不可放开'
printf '%s\t1\tT-x\t人工禁升\n' "$C" >>"$G/skip.tsv"
cp "$G/skip.tsv" "$W/original-skip"
# 模拟名单输出到一半失败，恢复调用方在条件分支里，不能依赖 errexit。
mkdir -p "$W/fault"
printf '%s\n' '#!/bin/bash' 'if [[ ${!#} == */skip.tsv && $(readlink /proc/$$/fd/1) == */skip.tsv.tmp ]]; then echo partial; exit 1; fi' 'exec /usr/bin/awk "$@"' >"$W/fault/awk"
chmod +x "$W/fault/awk"
printf '第二条\t%s\tok\n' "$T" >>"$W/probe/nodes.tsv"; PATH="$W/fault:$PATH" tick
cmp "$G/skip.tsv" "$W/original-skip" && grep -q '自动放开出错' "$W/out" || fail '16c: 写入失败必须保留完整名单并报错'
printf '第二条\t%s\tok\n' "$T" >>"$W/probe/nodes.tsv"; tick
! grep -q "^$B" "$G/skip.tsv" && { grep -qx "$B" "$G/catchup-ids" || [ "$(cat "$G/manual-ids" 2>/dev/null)" = "$B" ]; } && grep -q "	recover	$B	" "$G/skip-log.tsv" \
  || fail "16c: 恢复后应自动放开、记进 catchup-ids 与 skip-log：$(cat "$G/skip.tsv" "$G/catchup-ids" 2>/dev/null)"
run status && grep -q "^SKIP_LOG=.*:recover:$B" "$W/out" || fail "16c: status 应列出自动放开：$(cat "$W/out")"
rm -f "$W/node_names" "$W/probe/nodes.tsv"
# 16b. 自动排除的上限：4 台的服务器里上限 3 台，已有 3 台自动排除的，再要排除就暂停放量、不加
drive_fresh
printf '%s\t1\tauto\tx\n' 0190a0b1-0000-7000-8000-0000000000f1 0190a0b1-0000-7000-8000-0000000000f2 0190a0b1-0000-7000-8000-0000000000f3 >"$G/skip.tsv"
rows "${B_OFF[@]}"; ticks 25
! grep -q "^$B" "$G/skip.tsv" && [ "$(verdict)" = hold ] && grep -q '自动排除的服务器太多' "$G/round.env" \
  || fail "16b: 超过上限应暂停、不排除：$(cat "$G/round.env")"
# 16d. 补升：这个序号收过轮，等补升的有能升的就开一轮补升（暂停自动开轮时不开），只升它，收 ok 不改 last.env，记录带装好时刻
# history 记着这个序号发过 A、C：补升只挑没发过的 B、D
hist() { printf '1\t1\tauto\tv9\t9\tok\tauto\t%s\t\t\t\t\t\n' "$1" >"$G/history.tsv"; }
rm -rf "$G" "$M"; rows "${ALL_OK[@]}"; fleet_state; day 10:00; mkdir -p "$G"
printf 'VERSION=v9\nSERIAL=9\nENDED=123\n' >"$G/last.env"; hist "$A,$C"
printf '%s\n%s\n' "$B" "$D" >"$G/catchup-ids"; printf 'PAUSE_AT=1\n' >"$G/pause.env"; ticks 3
[ ! -e "$G/round.env" ] || fail "16d: 暂停自动开轮时不该补升"
rm -f "$G/pause.env"; tick; [ ! -e "$G/round.env" ] || fail '旧版历史没有锁定摘要，不得授权补升'
printf 'MANIFEST_SHA=%s\n' "$(manifest_sha)" >>"$G/last.env"; tick
[ "$(kv "$G/round.env" KIND)" = catchup ] && [ "$(sort "$G/manual-ids" | paste -sd,)" = "$(printf '%s\n' "$B" "$D" | sort | paste -sd,)" ] && [ ! -s "$G/catchup-ids" ] \
  || fail "16d: 应开补升：$(cat "$W/out")"
jq '.servers[].avail="deferred"' "$W/fleet/state.json" >"$W/s"; mv "$W/s" "$W/fleet/state.json"
tick; [ -z "$(fev)" ] || fail '补升名单产生后变忙，不应下发'
jq '.servers[].avail="available"' "$W/fleet/state.json" >"$W/s"; mv "$W/s" "$W/fleet/state.json"
# 记下这一步、还没发出去（套接字连不上）时「节点先不动」：补升不发；放开后再发
jq '.rc = {"upgrade": 4} | .outcome = {"'"$D"'": "rolled_back"}' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"; tick
printf 'PAUSE_AT=1\n' >"$G/pause.env"; jq 'del(.rc)' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"; tick
[ -z "$(fev)" ] || fail "16d: 节点先不动时补升不该发：$(fev)"
rm -f "$G/pause.env"; tick; fev | grep -q "^upgrade " || fail "16d: 放开后应补发：$(fev)；$(cat "$W/out")"
# D 没升成：暂停，复核后 resume 接着走；收轮记录只记装好的 B
tick; [ "$(verdict)" = hold ] || fail "16d: D 没升成应暂停：$(cat "$G/round.env")"
run resume || fail "16d: resume 应成功"
tick; green 31
[ ! -e "$G/round.env" ] && [ "$(kv "$G/last.env" ENDED)" = 123 ] || fail "16d: 补升绿满应收轮、不改 last.env：$(cat "$W/out")"
tail -n 1 "$G/history.tsv" | awk -F '\t' -v b="$B" '$3 == "catchup" && $6 == "ok" && $10 ~ ("^" b ":[0-9]+$")' | grep -q . \
  || fail "16d: 记录应是补升、只带装好的 B：$(tail -n 1 "$G/history.tsv")"
# 补升开了之后进了暂不升名单：不发
rm -rf "$G" "$M"; rows "${ALL_OK[@]}"; fleet_state; mkdir -p "$G"; printf 'VERSION=v9\nSERIAL=9\nENDED=123\n' >"$G/last.env"; hist "$A,$C,$D"
printf 'MANIFEST_SHA=%s\n' "$(manifest_sha)" >>"$G/last.env"
tick; [ "$(kv "$G/round.env" KIND)" = catchup ] && [ "$(cat "$G/manual-ids")" = "$B" ] || fail "16d: 应只补升没发过的 B：$(cat "$W/out")"
printf '%s\n' "$B" | run skip add T-x '人排除'; tick
[ -z "$(fev)" ] && [ ! -e "$G/round.env" ] || fail "16d: 开轮后排除的补升不该发、没有可升的就收轮：$(fev)"
tick; [ ! -e "$G/round.env" ] || fail "16d: 排除着的不该再补"
# A 的副实例已经成功，主实例稍后才可升。收轮历史不能挡住 A，也不能让 C、D 重发。
printf '%s\t%s\n' "$A" "$B" >"$W/split"
tick; [ "$(cat "$G/manual-ids")" = "$A" ] || fail '16d: 同一服务器还有未发实例'
touch "$W/late-rollback"
tick; [ -z "$(fev)" ] || fail '16d: 开轮后副实例退回，仍按整台下发'
rm "$W/late-rollback"
jq --arg a "$A" '.outcome[$a]="stay"' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
tick
jq '.servers[0].last="succeeded" | .servers[0].avail="draining"' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
tick; [ "$(fev)" = "upgrade $A --instance $B" ] || fail '16d: 排空中不可重新下发'
printf '%s\t%s\n' "$A" "$A" >"$W/split"
jq 'del(.outcome) | .servers[0].avail="available"' "$W/fleet/state.json" >"$W/s" && mv "$W/s" "$W/fleet/state.json"
tick; ticks 4
[ "$(fev)" = "upgrade $A --instance $B"$'\n'"upgrade $A --instance $A" ] && [ ! -e "$G/round.env" ] || fail "16d: 错峰补升应只再发一次并收轮：$(fev)"
rm "$W/split"
# 新的序号开自动的轮次：等补升的名单留着（那一轮里没升上的之后照补）
rm -rf "$G" "$M"; rows "${ALL_OK[@]}"; fleet_state; mkdir -p "$G"; printf '%s\n' "$B" >"$G/catchup-ids"; tick
start_plan
[ "$(kv "$G/round.env" KIND)" = auto ] && grep -qx "$B" "$G/catchup-ids" || fail "16d: 开新一轮不该清掉等补升的：$(cat "$W/out")"

# 17. 开轮就绪条件：轮次脚本不比面板发布包里的旧（包带 deploy/node-round.sh 与来历 node-round.src）。
# 旧了：status 报 SCRIPT_STALE、开轮拒绝、tick 不开轮；工具目录里跑的那份 tick 换上包里的（带来历），下一分钟照常开
PKG="$SB/opt/pandora/deploy"; mkdir -p "$PKG"
{ cat "$NR"; echo '# 包里的新版'; } >"$PKG/node-round.sh"
printf '%s c0ffee %s\n' "$((T + 999999))" "$(sha256sum "$PKG/node-round.sh" | cut -c1-64)" >"$PKG/node-round.src"
primed 10:00; tick; [ ! -e "$G/round.env" ] || fail "17: 脚本比包里的旧不该开轮：$(cat "$W/out")"
grep -q '比面板发布包里的旧' "$W/out" || fail "17: tick 应说明没就绪：$(cat "$W/out")"
run status && grep -qx 'SCRIPT_STALE=1' "$W/out" || fail "17: status 应报 SCRIPT_STALE：$(cat "$W/out")"
rc=0; start_plan || rc=$?; [ "$rc" = 1 ] && grep -q '就绪条件没满足' "$W/out" && [ ! -e "$G/round.env" ] || fail "17: 手动开轮也应拒绝：$rc $(cat "$W/out")"
TOOL="$SB/var/lib/pandora-upgrade/tool"; mkdir -p "$TOOL"; cp "$NR" "$TOOL/node-round.sh"
printf '%s c0de %s\n' "$T" "$(sha256sum "$NR" | cut -c1-64)" >"$TOOL/node-round.sh.src"
T=$((T + 60)); NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$TOOL/node-round.sh" tick >"$W/out" 2>&1 || true
cmp -s "$PKG/node-round.sh" "$TOOL/node-round.sh" && cmp -s "$PKG/node-round.src" "$TOOL/node-round.sh.src" && [ ! -e "$G/round.env" ] \
  || fail "17: 工具目录里的应换成包里的、带来历、这一分钟不开轮：$(cat "$W/out")"
T=$((T + 60)); NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" NODE_ROUND_PROBE_DIR="$W/probe" bash "$TOOL/node-round.sh" tick >"$W/out" 2>&1 || true
[ ! -e "$G/round.env" ] || fail '17: 换脚本不等于批准发布'
NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" bash "$TOOL/node-round.sh" publish start T-x --pin v9 9 "$(manifest_sha)" || fail '17: 新脚本应接受锁版计划'
# 工具目录里的比包里的新（开发检出传的）：不换、照常开
rm -rf "$G" "$M"; cp "$NR" "$TOOL/node-round.sh"; printf '%s c0de %s\n' "$((T + 9999999))" "$(sha256sum "$NR" | cut -c1-64)" >"$TOOL/node-round.sh.src"
NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW="$T" bash "$TOOL/node-round.sh" status --ro >"$W/out" 2>&1; ! grep -q SCRIPT_STALE "$W/out" || fail "17: 比包里新的不算旧"
cmp -s "$NR" "$TOOL/node-round.sh" || fail "17: 比包里新的不该被换"
rm -rf "$TOOL" "$PKG/node-round.sh" "$PKG/node-round.src" "$G" "$M"

rm -f "$SB/opt/pandora/bin/pandora"

printf 'node-round test: PASS\n'
