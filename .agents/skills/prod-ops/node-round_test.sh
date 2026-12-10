#!/usr/bin/env bash
# node-round.sh 的契约用例：NODE_ROUND_SANDBOX 下造面板机的目录，假 psql.sh 按 $W/rows 答取样（每行：id 在线 在跑节点 在线用户 连接 发送
# [在线机器数]；不带最后一列的是改前的取样，照常判）。
# 管：变更标记的租约（升级锁被占、别的变更没到期是忙 6，过期的照常）；开轮锁定 pdnd-dist、不重复开轮；健康闸只判已升完的波次、
# 掉线连续 2 分钟判坏、多机服务器掉了一台机器连续 2 分钟判坏、影响用户的下滑按对照组扣掉大盘起落（大家一起掉不判）、面板升级时暂停不计数；
# 收轮 failed 记下序号（下一轮不再升它）并换上轮次期间面板带来的新包。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
NR="${NODE_ROUND_SH:-$HERE/node-round.sh}"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
SB="$W/sb"
fail() { printf 'node-round test: FAIL %s\n' "$*" >&2; [ ! -f "$W/out" ] || tail -n 20 "$W/out" >&2; exit 1; }

A=0190a0b1-0000-7000-8000-00000000000a   # 金丝雀
B=0190a0b1-0000-7000-8000-00000000000b   # 金丝雀
C=0190a0b1-0000-7000-8000-00000000000c   # 对照
D=0190a0b1-0000-7000-8000-00000000000d   # 对照
mkdir -p "$SB/opt/pandora/deploy" "$SB/opt/pandora/pdnd-dist" "$SB/run" "$SB/var/lib/pandora-upgrade"
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
cat >"$SB/opt/pandora/deploy/psql.sh" <<EOF
#!/usr/bin/env bash
[[ "\${PGOPTIONS:-}" == *default_transaction_read_only=on* ]] || { echo 'not read-only' >&2; exit 9; }
[ ! -f "$W/psql_fail" ] || exit 2
cat "$W/rows"
EOF
chmod 0755 "$SB/opt/pandora/deploy/psql.sh"
rows() { printf '%s\n' "$@" | tr ' ' '\t' >"$W/rows"; }
run() { local rc=0; NODE_ROUND_SANDBOX="$SB" bash "$NR" "$@" >"$W/out" 2>&1 || rc=$?; return "$rc"; }
G="$SB/var/lib/pandora-node-round"
M="$SB/var/lib/pandora-upgrade/change-in-progress"
kv() { awk -v k="$2" 'index($0, k "=") == 1 { v = substr($0, length(k) + 2) } END { print v }' "$1"; }
marker() { printf 'kind=%s\nversion=x\nstarted=2026-12-10T00:00:00Z\nuntil=%s\nthread=T-x\n' "$1" "$(date -u -d "$2" +%FT%TZ)" >"$M"; }
ALL_OK=("$A 1 2 100 500 1000000" "$B 1 1 80 400 800000" "$C 1 2 100 500 1000000" "$D 1 1 90 450 900000")

# 1. 租约：升级锁被占 → 忙；面板标记没到期 → 忙；过期的 → 写上 node-wave
( exec 9>"$SB/run/pandora-upgrade.lock"; flock 9; sleep 3 ) & sleep 0.5
rc=0; run lease node-wave 70 v9 T-x || rc=$?
[ "$rc" = 6 ] || fail "1: 升级锁被占时应退 6，实际 $rc"
wait
marker panel '+20 minutes'
rc=0; run lease node-wave 70 v9 T-x || rc=$?
[ "$rc" = 6 ] && [ "$(kv "$M" kind)" = panel ] || fail "1: 面板标记没到期应退 6 且不动标记，实际 $rc"
marker panel '-1 minute'
run lease node-wave 70 v9 T-x || fail '1: 过期的标记应当没有'
[ "$(kv "$M" kind)" = node-wave ] && [ "$(date -u -d "$(kv "$M" until)" +%s)" -gt $(( $(date +%s) + 3600 )) ] || fail "1: 标记不对：$(cat "$M")"
run unlease && [ ! -e "$M" ] || fail '1: unlease 应删掉 node-wave 标记'

# 2. 开轮：锁定 pdnd-dist、记版本与序号；不重复开
rows "${ALL_OK[@]}"
( exec 9>"$SB/run/pandora-upgrade.lock"; flock 9; sleep 3 ) & sleep 0.5
rc=0; run start T-x || rc=$?
[ "$rc" = 6 ] && [ ! -e "$G/round.env" ] || fail "2: 面板升级在跑时不该开轮（应退 6），实际 $rc"
wait
run start T-x || fail '2: 开轮应成功'
[ "$(kv "$G/round.env" VERSION)" = v9 ] && [ "$(kv "$G/round.env" SERIAL)" = 9 ] && [ -f "$G/dist/pdnd-manifest.json" ] || fail "2: 轮次状态不对：$(cat "$G/round.env")"
if run start T-x; then fail '2: 已有一轮时不该再开'; fi

# 3. 第 1 波（A、B）：基线取最近 30 分钟的样本；没升完时健康闸不判（upgrading）
t0=$(( $(date +%s) - 600 ))
for r in "${ALL_OK[@]}"; do printf '%s\t%s\n' "$t0" "$r" | tr ' ' '\t'; done >"$G/samples.tsv"
printf '%s\n%s\n' "$A" "$B" | NODE_ROUND_SANDBOX="$SB" bash "$NR" wave 1 >"$W/out" 2>&1 || fail '3: 记第 1 波应成功'
rows "$A 0 0 0 0 0" "${ALL_OK[@]:1}"
run gate; [ "$(kv "$G/gate.env" VERDICT)" = upgrading ] || fail "3: 没升完不该判：$(cat "$G/gate.env")"
run wave-done 1 || fail '3: wave-done 应成功'

# 4. 都正常：ok，绿灯分钟加一
rows "${ALL_OK[@]}"
run gate; [ "$(kv "$G/gate.env" VERDICT)" = ok ] && [ "$(kv "$G/round.env" GREEN)" = 1 ] || fail "4: 应 ok：$(cat "$G/gate.env")"

# 5. A 掉线：第 1 分钟不判，连续第 2 分钟判坏，BAD 只有 A；对照组 C 掉线不算
rows "$A 0 2 100 500 1000000" "$B 1 1 80 400 800000" "$C 0 2 100 500 1000000" "$D 1 1 90 450 900000"
run gate; [ "$(kv "$G/gate.env" VERDICT)" = ok ] || fail "5: 掉线 1 分钟不该判：$(cat "$G/gate.env")"
run gate; [ "$(kv "$G/gate.env" VERDICT)" = bad ] && [ "$(kv "$G/gate.env" BAD)" = "$A" ] || fail "5: 应只判 A：$(cat "$G/gate.env")"
[ "$(kv "$G/round.env" GREEN)" = 0 ] || fail '5: 判坏后绿灯分钟应清零'
grep -q '掉线' "$G/gate.env" || fail "5: PROBLEMS 应说明掉线：$(cat "$G/gate.env")"

# 6. 面板升级（panel 标记没到期）：暂停、不计数
marker panel '+20 minutes'; : >"$G/strikes.tsv"
run gate; [ "$(kv "$G/gate.env" VERDICT)" = paused ] && [ ! -s "$G/strikes.tsv" ] || fail "6: 面板升级时应暂停：$(cat "$G/gate.env")"
rm -f "$M"

# 7. 影响用户：A 的在线用户掉到基线的 20%，对照组不变 → 连续 10 分钟判坏；全网一起掉（晚高峰过后）→ 不判
soft() { # <A 的用户> <C、D 的用户> → 跑 10 轮，打印最后的结论
  for r in "${ALL_OK[@]}"; do printf '%s\t%s\n' "$t0" "$r" | tr ' ' '\t'; done >"$G/samples.tsv"
  : >"$G/strikes.tsv"
  rows "$A 1 2 $1 500 1000000" "$B 1 1 80 400 800000" "$C 1 2 $2 500 1000000" "$D 1 1 $(( $2 * 9 / 10 )) 450 900000"
  for _ in 1 2 3 4 5 6 7 8 9; do run gate; [ "$(kv "$G/gate.env" VERDICT)" = ok ] || fail "7: 前 9 分钟不该判：$(cat "$G/gate.env")"; done
  run gate; kv "$G/gate.env" VERDICT
}
[ "$(soft 20 100)" = bad ] && [ "$(kv "$G/gate.env" BAD)" = "$A" ] && grep -q '在线用户' "$G/gate.env" \
  || fail "7: 只有 A 掉到 20% 应判坏：$(cat "$G/gate.env")"
[ "$(soft 20 20)" = ok ] || fail "7: 全网一起掉不该判：$(cat "$G/gate.env")"
# 7b. 对照组里一台的发送速率离谱（12-10 第 1 波：一个 id 下两台机器交替上报，累计字节互减，那台是基线的 70 倍）：
# 对照比值取中位数，金丝雀照常不判；金丝雀真掉到 20% 照样判
tx() { # <A 的发送> <C 的发送> → 跑 10 轮，打印最后的结论
  for r in "${ALL_OK[@]}"; do printf '%s\t%s\n' "$t0" "$r" | tr ' ' '\t'; done >"$G/samples.tsv"
  : >"$G/strikes.tsv"
  rows "$A 1 2 100 500 $1" "$B 1 1 80 400 720000" "$C 1 2 100 500 $2" "$D 1 1 90 450 810000"
  for _ in 1 2 3 4 5 6 7 8 9 10; do run gate; done
  kv "$G/gate.env" VERDICT
}
[ "$(tx 900000 70000000)" = ok ] || fail "7b: 对照组一台离谱不该连累金丝雀：$(cat "$G/gate.env")"
[ "$(tx 200000 70000000)" = bad ] && [ "$(kv "$G/gate.env" BAD)" = "$A" ] && grep -q '发送速率' "$G/gate.env" \
  || fail "7b: A 的发送掉到 20% 应判坏：$(cat "$G/gate.env")"
# 金丝雀自己是多机交替上报：升完后发送速率一直算不出（-），这一项判断不了、不判坏
[ "$(tx - 900000)" = ok ] || fail "7b: 金丝雀发送速率算不出不该判坏：$(cat "$G/gate.env")"
# 基线太小的项不判（B 的连接 400 够、用户 80 够，这里改成 A 基线只有 5 个用户）
for r in "$A 1 2 5 10 1000" "${ALL_OK[@]:1}"; do printf '%s\t%s\n' "$t0" "$r" | tr ' ' '\t'; done >"$G/samples.tsv"
printf '%s\n%s\n' "$A" "$B" >"$G/wave1"
awk -F '\t' '{ print $2 "\t" $4 "\t" $5 "\t" $6 "\t" $7 }' "$G/samples.tsv" >"$G/base1.tsv"
: >"$G/strikes.tsv"; rows "$A 1 2 0 0 0" "${ALL_OK[@]:1}"
for _ in $(seq 1 12); do run gate; done
[ "$(kv "$G/gate.env" VERDICT)" = ok ] || fail "7: 基线太小的项不该判：$(cat "$G/gate.env")"

# 7c. 多机服务器（一个 id 下几台机器，在线升级逐台下发）：A 基线 3 台机器在线，升完后剩 2 台，服务器心跳照常（任一台在就算在线）
# → 连续 2 分钟判坏；机器数不少就不判；改前的基线（没有机器数）不判这一项
mach() { # <A 基线的机器数> <A 现在的机器数> → 跑 2 轮，打印最后的结论
  local base=("$A 1 2 100 500 1000000 $1" "$B 1 1 80 400 800000 1" "$C 1 2 100 500 1000000 1" "$D 1 1 90 450 900000 1")
  for r in "${base[@]}"; do printf '%s\t%s\n' "$t0" "$r" | tr ' ' '\t'; done >"$G/samples.tsv"
  rows "${base[@]}"   # 记波次时还会取一次样
  rm -f "$G/wave1" "$G/base1.tsv"
  kv_round() { sed -i "s/^WAVE=.*/WAVE=0/" "$G/round.env"; }; kv_round
  printf '%s\n%s\n' "$A" "$B" | NODE_ROUND_SANDBOX="$SB" bash "$NR" wave 1 >"$W/out" 2>&1 || fail '7c: 记第 1 波应成功'
  run wave-done 1 || fail '7c: wave-done 应成功'
  : >"$G/strikes.tsv"
  rows "$A 1 2 100 500 1000000 $2" "$B 1 1 80 400 800000 1" "$C 1 2 100 500 1000000 1" "$D 1 1 90 450 900000 1"
  run gate; [ "$(kv "$G/gate.env" VERDICT)" = ok ] || fail "7c: 第 1 分钟不该判：$(cat "$G/gate.env")"
  run gate; kv "$G/gate.env" VERDICT
}
[ "$(mach 3 2)" = bad ] && [ "$(kv "$G/gate.env" BAD)" = "$A" ] && grep -q '在线的机器 2 台，基线 3 台' "$G/gate.env" \
  || fail "7c: A 掉了一台机器应判坏：$(cat "$G/gate.env")"
[ "$(mach 3 3)" = ok ] || fail "7c: 机器数没少不该判：$(cat "$G/gate.env")"
[ "$(mach - 1)" = ok ] || fail "7c: 基线没有机器数不该判：$(cat "$G/gate.env")"

# 8. 取不到样本：判坏（缺数据不当成通过）
touch "$W/psql_fail"; run gate; rm -f "$W/psql_fail"
[ "$(kv "$G/gate.env" VERDICT)" = bad ] || fail "8: 取样失败应判坏：$(cat "$G/gate.env")"

# 8b. 面板升级换包中途失败（dist-invalid）：不开新的一波；收轮不换 pending-dist、提示重装
touch "$G/dist-invalid"
if printf '%s\n' "$C" | NODE_ROUND_SANDBOX="$SB" bash "$NR" wave 2 >"$W/out" 2>&1; then fail '8b: dist-invalid 时不该开新的一波'; fi
grep -q '中途失败过' "$W/out" || fail '8b: 应说明为什么不开'
mkdir -p "$G/pending-dist"; printf '{"version":"v11","serial":11}\n' >"$G/pending-dist/pdnd-manifest.json"
cp -a "$G" "$W/round-backup"
run end ok || fail '8b: 收轮应成功'
grep -q '"serial":9' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" && grep -q 'deploy.sh install' "$W/out" || fail '8b: dist-invalid 时不该换包、应提示重装'
rm -rf "$G"; cp -a "$W/round-backup" "$G"; rm -f "$G/dist-invalid" "$G/pending-dist/pdnd-manifest.json"; rmdir "$G/pending-dist"

# 9. 收轮 failed：记下序号、换上轮次期间面板带来的包；同一序号不再开轮
mkdir -p "$G/pending-dist"; printf '{"version":"v10","serial":10}\n' >"$G/pending-dist/pdnd-manifest.json"
run end failed || fail '9: 收轮应成功'
grep -qx 9 "$G/failed-serials" && [ ! -e "$G/round.env" ] && [ ! -e "$G/pending-dist" ] || fail '9: 应记下序号、删掉轮次'
grep -q '"serial":10' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" || fail '9: 应换上 pending-dist'
[ "$(stat -c %a "$SB/opt/pandora/pdnd-dist")" = 755 ] || fail '9: pdnd-dist 应收紧到 0755'
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
if run start T-x; then fail '9: 失败过的序号不该再开轮'; fi
grep -q '上一轮失败过' "$W/out" || fail '9: 应说明上一轮失败过'

printf 'node-round test: PASS\n'
