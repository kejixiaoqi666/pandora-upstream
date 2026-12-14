#!/usr/bin/env bash
# 改健康闸（node-round.sh 的判据、门槛、取样）之前的关卡：拿面板机平时攒下的取样（最近 7 天）重放候选的 node-round.sh，
# 在正常数据上会暂停或判坏的规则不上线（prod-ops「节点在线升级」；xiaobai 12-10 定，「新规则先拿正常数据练一遍」）。
#
#   node-gate-replay.sh <候选 node-round.sh> <取样目录>
#
# 取样目录：面板机 /var/lib/pandora-node-round/samples/ 的副本（h<小时>.tsv，巡检账号读得到），在运维或开发 orb 里取：
#   mkdir -p .amp/in/orb-backup/gate-samples && ssh prod-ro 'tar -C /var/lib/pandora-node-round -cf - samples' | tar -C .amp/in/orb-backup/gate-samples -xf -
# 里面是生产的服务器 id 与用户数：只放 orb-backup，不进仓库、不贴进回复。
#
# 做法：从最早一天起每 REPLAY_EVERY_HOURS（缺省 6）小时假装开一次轮，第 1 步各挑 REPLAY_GROUP（缺省 5）台（按 id 排序后轮着取，
# 每次换一批），拿开轮前 30 分钟的样本当基线、立刻当成升完，再按记下的样本逐分钟跑 REPLAY_MINUTES（缺省 120）分钟健康闸。
# 这些时段里节点并没有被升级，所以任何一次暂停（hold）或判坏（bad）都是误报。探测站真连那一项没有记录，不重放。
# 退出码：0 一次误报都没有；1 有误报（逐条列出时间、服务器 id 前 8 位、原因）；2 样本不够 7 天（照样重放、列出覆盖了几小时，
# 结论只作参考：数据攒够之前上线的规则，7 天后补跑一次）；64 参数不对。
set -euo pipefail
export LC_ALL=C
NR="${1:-}" SRC="${2:-}"
[ -f "$NR" ] && [ -d "$SRC" ] || { awk 'NR > 1 && !/^#/ {exit} NR > 1' "$0" >&2; exit 64; }
NR="$(cd "$(dirname "$NR")" && pwd -P)/$(basename "$NR")"; SRC="$(cd "$SRC" && pwd -P)"
EVERY=$(( ${REPLAY_EVERY_HOURS:-6} * 3600 )) GROUP="${REPLAY_GROUP:-5}" MINUTES="${REPLAY_MINUTES:-120}"

W="$(mktemp -d)"; trap 'rm -rf -- "$W"' EXIT
cat "$SRC"/h*.tsv 2>/dev/null | awk -F '\t' 'NF >= 7' | sort -t $'\t' -k1,1n >"$W/all.tsv"
[ -s "$W/all.tsv" ] || { echo "取样目录里没有样本：$SRC" >&2; exit 64; }
first="$(head -n 1 "$W/all.tsv" | cut -f1)"; last="$(tail -n 1 "$W/all.tsv" | cut -f1)"
hours=$(( (last - first) / 3600 ))
mapfile -t IDS < <(cut -f2 "$W/all.tsv" | sort -u)
mapfile -t TS < <(cut -f1 "$W/all.tsv" | uniq)

# 假面板机：psql.sh 按 NODE_ROUND_NOW 从记下的样本里答那一刻的行；节点名的查询答空（探测不重放）
sandbox() {
  rm -rf "$W/sb"; mkdir -p "$W/sb/opt/pandora/deploy" "$W/sb/opt/pandora/pdnd-dist" "$W/sb/run" "$W/sb/var/lib/pandora-upgrade"
  printf '{"version":"replay","serial":1}\n' >"$W/sb/opt/pandora/pdnd-dist/pdnd-manifest.json"
  cat >"$W/sb/opt/pandora/deploy/psql.sh" <<EOF
#!/usr/bin/env bash
case "\$*" in *"/* probe names */"* | *"FROM nodes WHERE"*) exit 0 ;; esac
awk -F '\t' -v t="\$NODE_ROUND_NOW" '\$1 == t { o = \$2; for (i = 3; i <= NF; i++) o = o "\t" \$i; print o }' "$W/all.tsv"
EOF
  chmod 0755 "$W/sb/opt/pandora/deploy/psql.sh"
}
nr() { NODE_ROUND_SANDBOX="$W/sb" NODE_ROUND_NOW="$1" bash "$NR" "${@:2}"; }

runs=0 alarms=0 g=0
: >"$W/alarms"
for ((s = first + 1800; s + MINUTES * 60 <= last; s += EVERY)); do
  sandbox
  # 开轮前 30 分钟逐点喂进去攒基线
  for t in "${TS[@]}"; do [ "$t" -lt $((s - 1800)) ] || [ "$t" -gt "$s" ] || nr "$t" tick >/dev/null; done
  # 开轮不再要求攒满基线；开不成（别的原因）就跳过这一段，跟下面记不下这一步一样
  if ! nr "$s" publish start T-replay --pin replay 1 "$(sha256sum "$W/sb/opt/pandora/pdnd-dist/pdnd-manifest.json" | cut -c1-64)" >/dev/null 2>"$W/err"; then
    echo "跳过 $(TZ=Asia/Shanghai date -d "@$s" '+%m-%d %H:%M')：$(cat "$W/err")"; continue
  fi
  # 真开轮只挑在线的（node-upgrade.sh 的 round_targets）：只从开轮那一刻在线的里轮着取，不然离线的一台会被判成「掉线」误报
  mapfile -t ON < <(awk -F '\t' -v s="$s" '$1 <= s { st[$2] = $3 } END { for (id in st) if (st[id] == 1) print id }' "$W/all.tsv" | sort)
  [ ${#ON[@]} -gt 0 ] || { echo "跳过 $(TZ=Asia/Shanghai date -d "@$s" '+%m-%d %H:%M')：没有在线的服务器"; continue; }
  ids=(); for ((i = 0; i < GROUP && i < ${#ON[@]}; i++)); do ids+=("${ON[$(( (g * GROUP + i) % ${#ON[@]} ))]}"); done; g=$((g + 1))
  if ! printf '%s\n' "${ids[@]}" | nr "$s" wave 1 >/dev/null 2>"$W/err"; then
    echo "跳过 $(TZ=Asia/Shanghai date -d "@$s" '+%m-%d %H:%M')：$(cat "$W/err")"; continue
  fi
  nr "$s" wave-done 1 >/dev/null
  runs=$((runs + 1))
  for t in "${TS[@]}"; do
    [ "$t" -gt "$s" ] && [ "$t" -le $((s + MINUTES * 60)) ] || continue
    out="$(nr "$t" tick)"
    case "$out" in
      *"：hold"* | *"：bad"*)
        printf '%s 开轮，%s：%s\n' "$(TZ=Asia/Shanghai date -d "@$s" '+%m-%d %H:%M')" "$(TZ=Asia/Shanghai date -d "@$t" '+%H:%M')" "${out#健康闸：}" >>"$W/alarms"
        alarms=$((alarms + 1)); break ;;
    esac
  done
done

echo "重放：样本覆盖 $hours 小时（$(TZ=Asia/Shanghai date -d "@$first" '+%m-%d %H:%M') 到 $(TZ=Asia/Shanghai date -d "@$last" '+%m-%d %H:%M')），${#IDS[@]} 台服务器，假装开了 $runs 次轮"
if [ "$alarms" -gt 0 ]; then
  echo "结论：正常数据上误报 $alarms 次，这版健康闸不上线："; cat "$W/alarms"; exit 1
fi
if [ "$hours" -lt 168 ]; then
  echo "结论：没有误报，但样本只有 $hours 小时（不到 7 天）：结论只作参考，攒够 7 天后补跑一次"; exit 2
fi
echo "结论：7 天正常数据上没有误报"
