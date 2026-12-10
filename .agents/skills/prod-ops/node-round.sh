#!/usr/bin/env bash
# 节点轮次在面板机上的一半（release skill 第 4 节）：变更标记、轮次状态、锁定的节点升级包、健康闸。以 root 跑，
# 由运维 orb 里的 node-upgrade.sh 传到 /var/lib/pandora-upgrade/tool/ 再经 ssh prod 调；健康闸由它起的临时定时器
# pandora-node-gate.timer 每分钟跑一次 `node-round.sh gate`。面板机上不一定有 jq：只用 bash、awk 与 psql.sh。
#
#   node-round.sh lease <kind> <分钟> <版本> <线程>   写变更标记（/var/lib/pandora-upgrade/change-in-progress）；
#                                                   别的变更没到期时退出码 6（忙）。kind 只认 node-wave
#   node-round.sh unlease                           删掉 node-wave 的变更标记（别的 kind 不动）
#   node-round.sh start <线程>                      开一轮：锁定 /opt/pandora/pdnd-dist（拷进轮次目录），记版本与发版序号，
#                                                   取一次样，起健康闸。已有一轮、这个序号上一轮失败过：退出码 1
#   node-round.sh wave <n>                          第 n 波的服务器 id 从标准输入读（每行一个）：记下、按最近 30 分钟的样本记基线
#   node-round.sh wave-done <n>                     第 n 波升完（node-upgrade.sh upgrade 以 0 结束），健康闸从此开始判它们
#   node-round.sh gate                              健康闸一轮（定时器调）
#   node-round.sh end ok|failed                     收轮：停健康闸；failed 记下这个序号；把轮次期间面板升级带来的
#                                                   节点升级包（pending-dist）换上；删轮次状态
#   node-round.sh status                            打印轮次与健康闸（KEY=VALUE），轮次在跑而定时器没了就重新起
#
# 文件（/var/lib/pandora-node-round/，目录 0755、文件 0644，巡检账号读得到；不含秘密）：
#   round.env    VERSION SERIAL STARTED THREAD WAVE WAVE_AT WAVE_DONE GREEN PEAK_GREEN（时间都是 epoch 秒）
#   wave<n>      第 n 波的服务器 id；base<n>.tsv 那一波开始时全部服务器的基线
#   samples.tsv  最近 90 分钟的样本：epoch id 在线 在跑节点 在线用户 TCP连接 发送字节每秒 在线机器数（缺数据为 -）
#   gate.env     AT VERDICT（ok|bad|paused|upgrading）BAD（逗号分隔的服务器 id）PROBLEMS GREEN PEAK_GREEN
#   strikes.tsv  每台每项连续不健康的分钟数；failed-serials 失败过的发版序号
#   dist/        轮次锁定的 pdnd-dist；pending-dist/ 轮次期间面板升级换下来的新包（upgrade.sh 放，见它的 hold_dist）
#
# 判坏（只判已升完的波次里的服务器；面板升级中、pandora-serve 起来不到 5 分钟时暂停计数，不清零）：
#   硬故障连续 2 分钟：掉线（心跳超过 90 秒）、没有样本、在跑的节点比基线少、在线的机器比基线少
#   （一个服务器 id 下可以有几台机器，在线升级逐台下发；服务器的心跳是任一台在就算在线，掉了一台只有这一项看得见）
#   影响用户连续 10 分钟：在线用户、TCP 连接、发送速率，本机「现在 / 基线」低于对照组（还没升的服务器）比值的一半；
#   对照组比值取各台「现在 / 基线」的中位数（偶数台取偏小的那个），只算基线够大的：一台的数离谱撑不动它。
#   基线太小（用户 < 10、连接 < 50、发送 < 128 KiB/s）的那一项不判。没有对照组（最后一波）时对照比值按 1
# 发送速率只用同一台机器的相邻两点（开机秒数之差与时间差对得上）：一个服务器 id 下多台机器交替上报时，
# 两台的累计字节互减会算出每秒几 TB，这种记为缺数据（12-10 第 1 波就是这样误判的）；金丝雀的发送速率缺数据时这一项不判。
# 判坏的那一刻起 pandora-health.service，心跳马上带上 gate=bad（healthcheck.sh），探测站叫醒值班线程。
set -euo pipefail
umask 022
export LC_ALL=C

SB="${NODE_ROUND_SANDBOX:-}"
INSTALL_DIR="$SB/opt/pandora"
DIR="$SB/var/lib/pandora-node-round"
MARKER="$SB/var/lib/pandora-upgrade/change-in-progress"
LOCK="$SB/run/pandora-upgrade.lock"
SELF="$(cd "$(dirname "$0")" && pwd -P)/$(basename "$0")"
GATE_UNIT=pandora-node-gate
MIN_USERS=10 MIN_CONNS=50 MIN_TX=131072 HARD_STRIKES=2 SOFT_STRIKES=10

die() { printf 'node-round: %s\n' "$1" >&2; exit "${2:-1}"; }
now() { date +%s; }
iso() { date -u -d "@$1" +%FT%TZ; }
epoch_of() { date -u -d "$1" +%s 2>/dev/null || echo 0; }

# KEY=VALUE 文件逐键读（不 source）
kv() { [ -f "$1" ] || return 0; awk -v k="$2" 'index($0, k "=") == 1 { v = substr($0, length(k) + 2) } END { print v }' "$1"; }
# 原子地改一个 KEY=VALUE 文件里的若干键：kv_set <文件> K=V …
kv_set() {
  local f="$1" tmp; shift
  tmp="$(mktemp "$f.XXXXXX")"
  { [ ! -f "$f" ] || cat -- "$f"; printf '%s\n' "$@"; } \
    | awk -F= '{ k = $1; if (!(k in v)) o[++n] = k; v[k] = substr($0, length(k) + 2) } END { for (i = 1; i <= n; i++) print o[i] "=" v[o[i]] }' >"$tmp"
  chmod 0644 "$tmp"; mv -f -- "$tmp" "$f"
}
round_lock() { exec 8>"$DIR/.lock"; flock 8; }

psql_ro() {
  PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=20s' "$INSTALL_DIR/deploy/psql.sh" -X -qtA -F $'\t' -c "$1"
}

#--- 变更标记 ---
# 标记没到期（until 晚于现在）就算有变更在进行；过期的当没有
marker_live() { [ -f "$MARKER" ] && [ "$(epoch_of "$(kv "$MARKER" until)")" -gt "$(now)" ]; }

cmd_lease() {
  local kind="${1:-}" mins="${2:-}" version="${3:-}" thread="${4:-}" t
  [ "$kind" = node-wave ] || die "lease 只认 node-wave" 64
  [[ "$mins" =~ ^[0-9]+$ ]] && (( mins > 0 && mins <= 180 )) || die "分钟数不对：$mins" 64
  [[ "$version$thread" =~ ^[A-Za-z0-9._:/-]*$ ]] || die "版本或线程不合规" 64
  mkdir -p "${LOCK%/*}" "${MARKER%/*}"
  exec 9>"$LOCK"
  flock -n 9 || die "面板升级或回滚正在跑（$LOCK），这一波不开：20 分钟后再试" 6
  if marker_live && [ "$(kv "$MARKER" kind)" != node-wave ]; then
    die "有别的变更在进行（$(kv "$MARKER" kind) $(kv "$MARKER" version)，到 $(kv "$MARKER" until)）：20 分钟后再试" 6
  fi
  t="$(now)"
  printf 'kind=node-wave\nversion=%s\nstarted=%s\nuntil=%s\nthread=%s\n' "$version" "$(iso "$t")" "$(iso $((t + mins * 60)))" "$thread" >"$MARKER.tmp"
  chmod 0644 "$MARKER.tmp"; mv -f -- "$MARKER.tmp" "$MARKER"
  echo "变更标记：node-wave 到 $(iso $((t + mins * 60)))"
}

cmd_unlease() {
  [ -f "$MARKER" ] && [ "$(kv "$MARKER" kind)" = node-wave ] || return 0
  rm -f -- "$MARKER"
}

#--- 取样 ---
# 每台就绪服务器一行：id、在线（心跳 90 秒内）、在跑的节点、5 分钟内的在线用户、最新的 TCP 连接数、发送速率（最近两个指标点，
# 开机秒数之差与时间差相差超过 10 秒的不是同一台机器、或重启过，不算；开机秒数是取整的，加上传输延迟留 10 秒）、
# 在线的机器数（身份有效、90 秒内有心跳的 server_instances；机器心跳 45 秒一写）
SAMPLE_SQL="SELECT s.id,
  CASE WHEN s.last_heartbeat_at > now() - interval '90 seconds' THEN 1 ELSE 0 END,
  (SELECT count(*) FROM nodes n WHERE n.server_id = s.id AND n.deleted_at IS NULL AND n.serving_status = 'active' AND n.runtime_status = 'running'),
  (SELECT count(DISTINCT a.subscription_id) FROM node_alive_ips a JOIN nodes n ON n.id = a.node_id
     WHERE n.server_id = s.id AND a.last_seen_at > now() - interval '5 minutes'),
  coalesce(m.c[1]::text, '-'),
  CASE WHEN m.x[2] IS NOT NULL AND m.x[1] >= m.x[2] AND m.t[1] > m.t[2]
         AND abs((m.u[1] - m.u[2]) - (m.t[1] - m.t[2])) <= 10
    THEN ((m.x[1] - m.x[2]) / (m.t[1] - m.t[2]))::bigint::text ELSE '-' END,
  (SELECT count(*) FROM server_instances si WHERE si.server_id = s.id AND si.last_heartbeat_at > now() - interval '90 seconds'
     AND EXISTS (SELECT 1 FROM server_identities i WHERE i.instance_id = si.id AND i.status = 'active'))
FROM servers s
LEFT JOIN LATERAL (
  SELECT array_agg(tcp_conns ORDER BY recorded_at DESC) AS c, array_agg(net_tx_bytes ORDER BY recorded_at DESC) AS x,
         array_agg(uptime_sec ORDER BY recorded_at DESC) AS u, array_agg(extract(epoch FROM recorded_at) ORDER BY recorded_at DESC) AS t
  FROM (SELECT tcp_conns, net_tx_bytes, uptime_sec, recorded_at FROM node_metrics
        WHERE server_id = s.id AND recorded_at > now() - interval '3 minutes' ORDER BY recorded_at DESC LIMIT 2) p
) m ON true
WHERE s.deleted_at IS NULL AND s.status = 'ready'"

take_sample() {
  local t rows
  t="$(now)"
  rows="$(psql_ro "$SAMPLE_SQL")" || { echo "取样失败（psql）" >&2; return 1; }
  printf '%s\n' "$rows" | awk -F '\t' -v t="$t" 'NF >= 6 { print t "\t" $1 "\t" $2 "\t" $3 "\t" $4 "\t" $5 "\t" $6 "\t" (NF >= 7 ? $7 : "-") }' >>"$DIR/samples.tsv"
  awk -F '\t' -v c="$((t - 5400))" '$1 >= c' "$DIR/samples.tsv" >"$DIR/samples.tsv.tmp"
  mv -f -- "$DIR/samples.tsv.tmp" "$DIR/samples.tsv"
}

#--- 开轮、波次、收轮 ---
cmd_start() {
  local thread="${1:-}" man serial version
  [[ "$thread" =~ ^[A-Za-z0-9._:/-]*$ ]] || die "线程不合规" 64
  install -d -m 0755 "$DIR"
  round_lock
  [ ! -f "$DIR/round.env" ] || die "已有一轮在进行（$(kv "$DIR/round.env" VERSION)，第 $(kv "$DIR/round.env" WAVE) 波）"
  # 读包、拷包、写 round.env 期间面板升级不能换 pdnd-dist：拿同一把升级锁（锁序与 end 相同：先轮次锁，再升级锁）
  mkdir -p "${LOCK%/*}"
  exec 9>"$LOCK"
  flock -n 9 || die "面板升级或回滚正在跑，这一轮不开：20 分钟后再试" 6
  if marker_live && [ "$(kv "$MARKER" kind)" = panel ]; then die "面板正在升级（变更标记没到期），这一轮不开：20 分钟后再试" 6; fi
  man="$INSTALL_DIR/pdnd-dist/pdnd-manifest.json"
  [ -f "$man" ] || die "面板发布包里没有 pdnd-manifest.json，不能在线升级"
  serial="$(grep -o '"serial"[[:space:]]*:[[:space:]]*[0-9]*' "$man" | grep -o '[0-9]*$' | head -n 1)"
  version="$(grep -o '"version"[[:space:]]*:[[:space:]]*"[^"]*"' "$man" | sed 's/.*"\([^"]*\)"$/\1/' | head -n 1)"
  [ -n "$serial" ] && [ -n "$version" ] || die "读不出 pdnd-manifest.json 的 version / serial"
  if [ -f "$DIR/failed-serials" ] && grep -qx "$serial" "$DIR/failed-serials"; then
    die "节点端 $version（发版序号 $serial）上一轮失败过，不再升它：等修复发出更新的节点端" 1
  fi
  rm -rf -- "$DIR/dist" "$DIR/dist.new" "$DIR/pending-dist" "$DIR/dist-invalid" "$DIR"/wave[0-9]* "$DIR"/base[0-9]*.tsv "$DIR/strikes.tsv" "$DIR/gate.env" "$DIR/samples.tsv"
  cp -a "$INSTALL_DIR/pdnd-dist" "$DIR/dist.new" && mv -- "$DIR/dist.new" "$DIR/dist"
  : >"$DIR/samples.tsv"; : >"$DIR/strikes.tsv"
  take_sample || true
  kv_set "$DIR/round.env" "VERSION=$version" "SERIAL=$serial" "STARTED=$(now)" "THREAD=$thread" \
    WAVE=0 WAVE_AT= WAVE_DONE= GREEN=0 PEAK_GREEN=0
  gate_timer_start
  echo "开轮：节点端 $version（发版序号 $serial），pdnd-dist 锁定到轮次结束"
}

cmd_wave() {
  local n="${1:-}" ids t
  [[ "$n" =~ ^[123]$ ]] || die "波次只有 1、2、3" 64
  ids="$(grep -E '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' || true)"
  [ -n "$ids" ] || die "没有读到服务器 id" 64
  round_lock
  [ -f "$DIR/round.env" ] || die "没有在进行的轮次"
  [ "$(kv "$DIR/round.env" WAVE)" = $((n - 1)) ] || die "现在是第 $(kv "$DIR/round.env" WAVE) 波，不能开第 $n 波"
  [ ! -e "$DIR/dist-invalid" ] || die "面板升级换节点升级包时中途失败过（$DIR/dist-invalid），pdnd-dist 是哪一版说不准：不开新的一波，跑 round-stop 后交 xiaobai"
  take_sample || true
  t="$(now)"
  printf '%s\n' "$ids" >"$DIR/wave$n"
  # 基线：每台最近 30 分钟样本的平均（缺数据的不算），在跑的节点与在线机器取最新一点
  awk -F '\t' -v c="$((t - 1800))" '
    $1 >= c {
      id = $2; run[id] = $4; mach[id] = (NF >= 8 ? $8 : "-")
      if ($5 != "-") { u[id] += $5; nu[id]++ }
      if ($6 != "-") { k[id] += $6; nk[id]++ }
      if ($7 != "-") { x[id] += $7; nx[id]++ }
      seen[id] = 1
    }
    END { for (id in seen) printf "%s\t%s\t%s\t%s\t%s\t%s\n", id, run[id],
            (nu[id] ? u[id] / nu[id] : "-"), (nk[id] ? k[id] / nk[id] : "-"), (nx[id] ? x[id] / nx[id] : "-"), mach[id] }
  ' "$DIR/samples.tsv" >"$DIR/base$n.tsv"
  kv_set "$DIR/round.env" "WAVE=$n" "WAVE_AT=$t" WAVE_DONE= GREEN=0
  echo "第 $n 波：$(printf '%s\n' "$ids" | wc -l) 台，基线已记"
}

cmd_wave_done() {
  local n="${1:-}"
  round_lock
  [ -f "$DIR/round.env" ] && [ "$(kv "$DIR/round.env" WAVE)" = "$n" ] || die "现在不是第 $n 波"
  kv_set "$DIR/round.env" "WAVE_DONE=$(now)" GREEN=0
  echo "第 $n 波升完，健康闸开始判它们"
}

gate_timer_start() {
  [ -z "$SB" ] || return 0
  systemctl is-active --quiet "$GATE_UNIT.timer" && return 0
  systemctl reset-failed "$GATE_UNIT.timer" "$GATE_UNIT.service" 2>/dev/null || true
  systemd-run --unit="$GATE_UNIT" --quiet --on-calendar='*-*-* *:*:00' --timer-property=AccuracySec=5s \
    -p TimeoutStartSec=50s bash "$SELF" gate
}
gate_timer_stop() {
  [ -z "$SB" ] || return 0
  systemctl stop "$GATE_UNIT.timer" 2>/dev/null || true
}

cmd_end() {
  local how="${1:-}"
  case "$how" in ok | failed) ;; *) die "end ok|failed" 64 ;; esac
  round_lock
  [ -f "$DIR/round.env" ] || { echo "没有在进行的轮次"; return 0; }
  gate_timer_stop
  [ "$how" = ok ] || kv "$DIR/round.env" SERIAL >>"$DIR/failed-serials"
  # 轮次期间面板升级带来的节点升级包现在换上：与 upgrade.sh 同一把锁，不和面板升级同时动 pdnd-dist
  exec 9>"$LOCK"
  flock -w 600 9 || die "等了 10 分钟面板升级还没完，pdnd-dist 没换；轮次状态保留，稍后再 end"
  if [ -e "$DIR/dist-invalid" ]; then
    echo "注意：面板升级换节点升级包时中途失败过，pending-dist 不可信，没换：用 deploy.sh install <面板现在的版本> 重装一次，pdnd-dist 才对得上面板" >&2
    rm -rf -- "$DIR/pending-dist" "$DIR/dist-invalid"
  elif [ -d "$DIR/pending-dist" ]; then
    rm -rf -- "$INSTALL_DIR/pdnd-dist.new" "$INSTALL_DIR/pdnd-dist.old"
    cp -a "$DIR/pending-dist" "$INSTALL_DIR/pdnd-dist.new"
    mv -- "$INSTALL_DIR/pdnd-dist" "$INSTALL_DIR/pdnd-dist.old"
    mv -- "$INSTALL_DIR/pdnd-dist.new" "$INSTALL_DIR/pdnd-dist" || { mv -- "$INSTALL_DIR/pdnd-dist.old" "$INSTALL_DIR/pdnd-dist"; die "换 pdnd-dist 失败"; }
    rm -rf -- "$INSTALL_DIR/pdnd-dist.old" "$DIR/pending-dist"
    chmod 0755 "$INSTALL_DIR/pdnd-dist"
    find "$INSTALL_DIR/pdnd-dist" -mindepth 1 -maxdepth 1 -type f -exec chmod 0644 {} +
    [ -n "$SB" ] || chown -R root:root "$INSTALL_DIR/pdnd-dist"
    echo "换上了轮次期间面板升级带来的节点升级包"
  fi
  rm -f -- "$DIR/round.env" "$DIR/gate.env" "$DIR/strikes.tsv"
  rm -rf -- "$DIR/dist"
  echo "收轮：$how"
}

#--- 健康闸 ---
# 面板在升级（标记 kind=panel 没到期）或 pandora-serve 起来不到 5 分钟：节点都在重连，暂停
panel_unsettled() {
  local since
  if marker_live && [ "$(kv "$MARKER" kind)" = panel ]; then return 0; fi
  [ -z "$SB" ] || { [ -f "$DIR/.serve_started" ] && [ $(( $(now) - $(cat "$DIR/.serve_started") )) -lt 300 ]; return; }
  since="$(epoch_of "$(systemctl show -p ActiveEnterTimestamp --value pandora-serve 2>/dev/null)")"
  [ "$since" -gt 0 ] && [ $(( $(now) - since )) -lt 300 ]
}

cmd_gate() {
  [ -f "$DIR/round.env" ] || exit 0
  round_lock
  [ -f "$DIR/round.env" ] || exit 0
  local t wave done_at verdict bad problems green peak prev hour sampled=1 checked
  t="$(now)"
  wave="$(kv "$DIR/round.env" WAVE)"; done_at="$(kv "$DIR/round.env" WAVE_DONE)"
  green="$(kv "$DIR/round.env" GREEN)"; peak="$(kv "$DIR/round.env" PEAK_GREEN)"
  prev="$(kv "$DIR/gate.env" VERDICT)"
  take_sample || sampled=0
  # 要判的：已升完的波次
  checked=""
  for ((i = 1; i <= wave; i++)); do
    [ "$i" -lt "$wave" ] || [ -n "$done_at" ] || continue
    checked+="$(sed "s/\$/\t$i/" "$DIR/wave$i")"$'\n'
  done
  if panel_unsettled; then
    verdict=paused
  elif [ "$sampled" = 0 ]; then
    verdict=bad; bad=""; problems="健康闸取不到样本（psql 失败），判断不了"
  elif [ -z "$checked" ]; then
    verdict=upgrading
  else
    local out
    # 输入：要判的 id 与波次、各波的基线、最近 5 分钟的样本、上一轮的计数；输出新的计数与判坏的行
    out="$(printf '%s' "$checked" | awk -F '\t' -v t="$t" -v waves="$wave" -v dir="$DIR" \
      -v mu="$MIN_USERS" -v mc="$MIN_CONNS" -v mx="$MIN_TX" -v hs="$HARD_STRIKES" -v ss="$SOFT_STRIKES" '
      BEGIN {
        for (w = 1; w <= waves; w++) {
          f = dir "/base" w ".tsv"
          while ((getline l < f) > 0) { n6 = split(l, a, "\t"); br[w, a[1]] = a[2]; bv[w, a[1], 1] = a[3]; bv[w, a[1], 2] = a[4]; bv[w, a[1], 3] = a[5]; bm[w, a[1]] = (n6 >= 6 ? a[6] : "-") }
          close(f)
          f = dir "/wave" w
          while ((getline l < f) > 0) inwave[l] = 1
          close(f)
        }
        f = dir "/samples.tsv"
        while ((getline l < f) > 0) {
          n8 = split(l, a, "\t"); if (a[1] < t - 300) continue
          id = a[2]
          if (a[1] >= last[id]) { last[id] = a[1]; on[id] = a[3]; run[id] = a[4]; mach[id] = (n8 >= 8 ? a[8] : "-") }
          for (m = 1; m <= 3; m++) if (a[m + 4] != "-") { s[id, m] += a[m + 4]; n[id, m]++ }
          ids[id] = 1
        }
        close(f)
        f = dir "/strikes.tsv"
        while ((getline l < f) > 0) { split(l, a, "\t"); old[a[1], a[2]] = a[3] }
        close(f)
        name[1] = "在线用户"; name[2] = "TCP 连接"; name[3] = "发送速率"
        min[1] = mu; min[2] = mc; min[3] = mx
        # 对照组：不在任何一波里、这一项基线够大的服务器，按每一波的基线算各台「现在 / 基线」，取中位数（偶数台取偏小的）。
        # 不用合计比值：合计会被一台数离谱的服务器整个带走（12-10 一台把对照组撑到 68 倍）
        for (w = 1; w <= waves; w++) for (m = 1; m <= 3; m++) {
          k = 0
          for (id in ids) if (!(id in inwave) && n[id, m] && ((w, id, m) in bv) && bv[w, id, m] != "-" && bv[w, id, m] >= min[m]) {
            r = s[id, m] / n[id, m] / bv[w, id, m]
            for (j = ++k; j > 1 && rs[j - 1] > r; j--) rs[j] = rs[j - 1]
            rs[j] = r
          }
          ctl[w, m] = (k ? rs[int((k + 1) / 2)] : 1)
        }
      }
      {
        id = $1; w = $2
        hard = ""
        if (!(id in ids)) hard = "没有样本（不在就绪服务器里或心跳表没有它）"
        else if (on[id] != 1) hard = "掉线（心跳超过 90 秒）"
        else if (run[id] < br[w, id]) hard = "在跑的节点 " run[id] "，基线 " br[w, id]
        else if (mach[id] != "-" && bm[w, id] != "-" && mach[id] + 0 < bm[w, id] + 0) hard = "在线的机器 " mach[id] " 台，基线 " bm[w, id] " 台"
        c = (hard != "" ? old[id, "hard"] + 1 : 0); print "S\t" id "\thard\t" c
        if (c >= hs) print "B\t" id "\t" hard "（连续 " c " 分钟）"
        for (m = 1; m <= 3; m++) {
          b = bv[w, id, m]; why = ""
          if (b != "-" && b >= min[m]) {
            # 发送速率算不出（多机交替上报、重启）只是判断不了，不算坏；另两项缺数据照旧算
            if (!n[id, m]) why = (m == 3 ? "" : "没有数据")
            else { r = (s[id, m] / n[id, m]) / b; if (r < 0.5 * ctl[w, m]) why = sprintf("现在是基线的 %.0f%%，对照组 %.0f%%", r * 100, ctl[w, m] * 100) }
          }
          c = (why != "" ? old[id, m] + 1 : 0); print "S\t" id "\t" m "\t" c
          if (c >= ss) print "B\t" id "\t" name[m] why "（连续 " c " 分钟）"
        }
      }')"
    printf '%s\n' "$out" | awk -F '\t' '$1 == "S" { print $2 "\t" $3 "\t" $4 }' >"$DIR/strikes.tsv.tmp"
    mv -f -- "$DIR/strikes.tsv.tmp" "$DIR/strikes.tsv"; chmod 0644 "$DIR/strikes.tsv"
    bad="$(printf '%s\n' "$out" | awk -F '\t' '$1 == "B" && !seen[$2]++ { print $2 }' | paste -sd, -)"
    problems="$(printf '%s\n' "$out" | awk -F '\t' '$1 == "B" { printf "%s%s：%s", (n++ ? "；" : ""), substr($2, 1, 8), $3 }')"
    verdict=ok; [ -z "$bad" ] || verdict=bad
  fi
  if [ "$verdict" = ok ]; then
    green=$((green + 1))
    hour="$(TZ=Asia/Shanghai date -d "@$t" +%H)"
    if [ "$wave" = 1 ] && [ "$((10#$hour))" -ge 20 ] && [ "$((10#$hour))" -lt 23 ]; then peak=$((peak + 1)); fi
  elif [ "$verdict" = bad ]; then
    green=0
  fi
  kv_set "$DIR/round.env" "GREEN=$green" "PEAK_GREEN=$peak"
  kv_set "$DIR/gate.env" "AT=$t" "VERDICT=$verdict" "BAD=${bad:-}" "PROBLEMS=${problems:-}" "GREEN=$green" "PEAK_GREEN=$peak"
  # 刚变坏：马上跑一轮巡检，心跳带上 gate=bad，不等 10 分钟一次的定时器
  if [ "$verdict" = bad ] && [ "$prev" != bad ] && [ -z "$SB" ]; then
    systemctl start --no-block pandora-health.service || true
  fi
  echo "健康闸：$verdict${problems:+：$problems}"
}

cmd_status() {
  if [ ! -f "$DIR/round.env" ]; then echo "ROUND=none"; return 0; fi
  echo "ROUND=active"
  cat -- "$DIR/round.env"
  [ ! -f "$DIR/gate.env" ] || sed 's/^/GATE_/' "$DIR/gate.env"
  local i
  for i in 1 2 3; do [ ! -f "$DIR/wave$i" ] || printf 'WAVE%s_IDS=%s\n' "$i" "$(paste -sd, "$DIR/wave$i")"; done
  if [ -z "$SB" ] && [ "$(id -u)" = 0 ] && ! systemctl is-active --quiet "$GATE_UNIT.timer"; then
    gate_timer_start && echo "GATE_TIMER=restarted"
  fi
}

case "${1:-}" in
  lease) shift; cmd_lease "$@" ;;
  unlease) cmd_unlease ;;
  start) shift; cmd_start "$@" ;;
  wave) shift; cmd_wave "$@" ;;
  wave-done) shift; cmd_wave_done "$@" ;;
  gate) cmd_gate ;;
  end) shift; cmd_end "$@" ;;
  status) cmd_status ;;
  *) awk 'NR > 1 && !/^#/ {exit} NR > 1' "$0" >&2; exit 64 ;;
esac
