#!/usr/bin/env bash
# 节点放量（release skill 第 4 节），整轮在面板机上自己推进：一直取样、变更标记、轮次状态、锁定的节点升级包、健康闸，
# 以及开轮、开步、下发、等结局、收轮。以 root 跑，由运维 orb 里的 prod-upgrade.sh 与 node-upgrade.sh 传到 /var/lib/pandora-upgrade/tool/；
# 它起的临时定时器 pandora-node-gate.timer 每分钟跑一次 `node-round.sh tick`。下发经本机运维套接字（/opt/pandora/bin/pandora
# fleet，不用后台账号；没有这个程序时只取样、判，不推进）。面板机上不一定有 jq：只用 bash、awk、curl 与 psql.sh。
#
#   node-round.sh tick                              每分钟取样。默认只补升同一清单；显式 --paced --follow 才自动试点更高序号。
#                                                   轮次进行中跑健康闸，再推进一步（见下面「推进」）
#   node-round.sh lease <kind> <分钟> <版本> <线程>   写变更标记（/var/lib/pandora-upgrade/change-in-progress）；
#                                                   别的变更没到期时退出码 6（忙）。kind 只认 node-wave
#   node-round.sh unlease                           删掉 node-wave 的变更标记（别的 kind 不动）
#   node-round.sh publish start <线程> --pin <版本> <序号> <清单 sha256> [--retry <为什么>] [--skip-ids …] [--unpause]
#                                                   开一轮：锁定 /opt/pandora/pdnd-dist（拷进轮次目录），记版本与发版序号。
#                                                   不要求攒历史取样（退出码 7 不再出现，调用方的分支留着无害）。
#                                                   已有一轮、这个序号失败过两次：退出码 1；失败过一次要带 --retry 写明
#                                                   为什么那次不是版本的错（误判、工具问题），只许重试这一次
#                                                   （选项见 parse_opts；--pin 是 prod-upgrade.sh 锁定的版本，不同退出码 8）
#   node-round.sh publish manual <线程> <版本> <序号> <清单 sha256> [--skip-ids …] [--hold-rest]  点名升级（prod-upgrade.sh apply）：服务器 id 从标准输入读，开一轮只有一步的
#                                                   轮次（KIND=manual），同一把锁、同一个健康闸，连续两次有效检查后收轮；发布包里的节点端与计划
#                                                   锁定的不同退出码 8，点到暂不升名单里的退出码 1，面板升级在跑 6
#   node-round.sh note <文字>                         给进行中的这一轮记一笔（「不归开发：<现象>」），收轮时并进 history.tsv
#   node-round.sh pause set <线程> [原因] | pause clear  「节点先不动」：不自己开轮、自动的轮次不开新的一步（点名升级不受挡）
#   node-round.sh skip add <线程> [原因] | skip del  暂不升名单（服务器 id 从标准输入读）：自动的轮次一直跳过，点名点到就拒绝
#   node-round.sh revert-add [原因]                 加进待恢复清单（服务器 id 从标准输入读；round-stop 处理过的交面板机复核、退回）
#   node-round.sh revert-clear '<原因>'              移出待恢复清单（服务器 id 从标准输入读；值班查明不用再退的）
#   node-round.sh wave <n>                          第 n 步（1 试点一台、2 其余在线可升的；3、4 只给中途上线的与上一版开的轮次）的服务器 id
#                                                   从标准输入读：按最近 30 分钟里有的样本记基线（有几个算几个，不设门槛）；
#                                                   升前真连缺样退出码 8，缺的服务器写在 .before-missing
#   node-round.sh wave-done <n>                     第 n 步升完（推进等到每台都成功），健康闸从此开始判它们
#   node-round.sh resume [服务器 id…]                复核过「暂停」（hold）不是版本的错：清掉暂停，给出的服务器（缺省是被暂停的
#                                                   那几台）这一轮不再判影响用户的两项；绿灯分钟从 0 重新数。判坏（bad）的不能 resume
#   node-round.sh cancel <版本> <序号> <开轮秒> <线程>  主动结束暂停放量的健康自动轮，原因从标准输入读
#   node-round.sh status                            打印轮次、健康闸与取样（KEY=VALUE），变更标记没到期时带 MARKER_KIND、
#                                                   MARKER_UNTIL，收过轮时带 LAST_VERSION、LAST_ENDED；定时器没了或是旧版起的就重新起
#
# 文件（/var/lib/pandora-node-round/，目录 0755、文件 0644，巡检账号读得到；不含秘密）：
#   samples/h<小时>.tsv  每小时一个（<小时> = epoch 秒 / 3600），留 8 天：epoch id 在线 在跑节点 在线用户 TCP连接 发送字节每秒
#                        在线机器数（缺数据为 -）。改健康闸之前拿它重放（node-gate-replay.sh），在正常数据上会报的规则不上线
#   pause.env    PAUSE_AT PAUSE_THREAD PAUSE_WHY（在就是节点暂停自动开轮）；skip.tsv 暂不升名单：id epoch 线程 原因
#   skip-log.tsv 暂不升名单里程序做的事：epoch add|recover id 原因（留 500 行）；catchup-ids 自动放开、等补升的服务器
#   revert.tsv、revert-probe.tsv、revert-log.tsv 待恢复清单（见下面「定向退回与待恢复清单」）
#   manual-ids   点名升级的服务器；history.tsv 一轮一行：收轮 开轮 auto|manual 版本 序号 ok|failed 线程 服务器 原因（留 200 行）
#   round.env    KIND（auto|manual|catchup，旧版开的没有，按 auto）VERSION SERIAL STARTED THREAD RETRY WAVE WAVE<n>_AT WAVE<n>_DONE GREEN BAD_IDS HOLD_IDS HOLD_SAMPLE HOLD_PANEL HOLD_LOST
#                HOLD_WAVE HOLD_WHY EXEMPT UNVERIFIED（点名时升前未通过的，或后续步升完 6 分钟仍缺真连结果的）（时间都是 epoch 秒；THREAD=auto 是面板机自己开的）
#   sent<n>.tsv  第 n 步每台的下发结果：id sent|skip|no:<原因码>（后写的算数；resume 给推进暂停的那几台补 skip）
#   last.env     上一次全量收 ok 的轮次：VERSION SERIAL ENDED MANIFEST_SHA（没有摘要的旧记录不授权补升）
#   pilot-ids    固定试点，一行一个服务器 id（node-upgrade.sh 照运维项目的 NODE_PILOT_IDS 写）
#   wave<n>      第 n 步的服务器 id；base<n>.tsv 那一步开始时全部服务器的基线
#   gate.env     AT VERDICT（ok|hold|bad|paused|upgrading）BAD HOLD PROBLEMS GREEN（连续有效检查的次数）DUE_AT（下一步到点的时刻，空是说不准）
#   strikes.tsv  每台每项连续不健康的分钟数；failed-serials 一轮失败一行：序号 时间 原因（Tab 分隔；同一轮只记一次；只有序号的是旧格式）
#   probe-names.tsv 升过的服务器名下在役节点的名字；probe.tsv 探测站最近的真连结果（名字 epoch ok|fail）；
#   probe-before<n>.tsv 第 n 步开始时、名下节点最近 3 小时里探测站连通过的（这一项只判它们）
#   dist/        轮次锁定的 pdnd-dist；pending-dist/ 轮次期间面板升级换下来的新包（upgrade.sh 放，见它的 hold_dist）
#
# 判据（只判已升完的步里的服务器）。面板升级时只有真正重启的那一段不判、不计数也不清零（paused）：pandora-serve 停着，或起来
# 不到 2 分钟（节点在重连；与 upgrade.sh 的 PANDORA_UPGRADE_SIGNAL_GRACE 同值）。下载、备份、观察窗口、守护期照判照数：
# 12-11 九次面板升级，重启前 3 分钟到后 10 分钟在线服务器、在跑节点、在线用户、连接都没有下跌，而整段暂停让节点每一步白等一版面板。
#   只有本轮升级成功且摘要匹配的程序故障才判 bad，由面板机定向退回。
#     面板的变更还没完（变更标记 kind=panel 没到期）时碰上硬故障：分不清是面板新版还是节点新版的错，先只暂停（HOLD_PANEL，
#     不退回，面板自己的守护期会先处理面板的问题）；标记没了以后还坏着，下一分钟照判坏
#     失联、机器减少不论台数只暂停。在线且程序起不来，或真连连续失败、同轮旧版通且实际用户与连接持续下跌才退。
#   影响用户 → hold（暂停放量、叫值班线程复核，不退回）：在线用户、TCP 连接连续 10 分钟，本机「现在 / 基线」低于
#     对照组（还没升、在线的服务器）比值的一半；对照组比值取各台「现在 / 基线」的中位数（偶数台取偏小的那个），只算基线够大的。
#     基线太小（用户 < 10、连接 < 50）的那一项不判；在线用户基线 < 10 的服务器两项都不判、也不进对照组，只靠上面的硬故障与
#     探测站真连：几个人开始或停下下载，连接就差几倍。没有对照组（最后一步，或剩下的都离线）时对照比值按 1。
#     发送速率照样取样（复核时看），不判：12-11 拿 14 小时生产取样重放，它在用户 < 10、< 30 的门槛下都误报，峰值是平均的
#     10 到 100 倍（12-10 两台、12-11 华为曼谷都是它误停的）；去掉它、再不判用户 < 10 的连接，重放零误报。
#     取样失败（psql）也是 hold：判断不了，不当通过，也不退回
# bad 锁住轮次直至恢复。取样、失联、流量暂停随新证据复查，恢复后从头计绿。
# 发送速率只用同一台机器的相邻两点（开机秒数之差与时间差对得上）：一个服务器 id 下多台机器交替上报时，两台的累计字节互减会算出
# 每秒几 TB，这种记为缺数据（12-10 第 1 波就是这样误判的）。
# 有效检查：这一分钟取到了样、面板没在重启、要判的都过了（升完后最近两次真连都通；升完 6 分钟还没有真连结果的不拦别的机器，
# 只要同一步里有别的服务器真连实际通过，就记进 UNVERIFIED；整步都没有一台真连成功的照旧暂停，第 1 步（试点、点名、补升）缺样
# 照旧暂停：至少要有实际成功的证据才放行）。软的两项（用户、连接）要连续 10 分钟才报，
# 两次有效检查就收轮时基本不起作用，留着给暂停、复核后拖长的轮次。
# 下一步到点：每一步升完后连续 STEP_GREEN（2）次有效检查（每分钟一次）；DUE_AT 是这个时刻。轮次期间面板带来的更新节点端
# 收在 pending-dist，收轮时换上作为候选，等另一次节点计划。
# 判坏或暂停时起 pandora-health.service。仅单台真连失败先自动复查，超时、异常扩大立即报，恢复后发心跳。
#
# 推进（cmd_drive，tick 判完健康闸后；判坏、暂停时不推）：开轮后马上开第 1 步（试点一台）；连续两次有效检查后开第 2 步（其余
# 在线可升的全部，夜里不开）；再连续两次有效检查收轮。第 2 步期间新上线的（还没升、在线可升）照样再开一步，至多到第 4 步；
# 收轮以后上线或恢复的由补升（KIND=catchup）升。一步：记基线、pandora fleet upgrade（每分钟至多 SEND_BATCH 台，发完为止），
# 之后每分钟看 fleet servers 里每台的结局，都成功才 wave-done。变更标记只在调 fleet upgrade 的那几秒拿着，等结局时不挡面板升级。
# 单台机器的事单独处理、不拖累别的：掉过线的、升前真连缺样或失败的、下发被拒（不在线、没就绪等）的自动排除（暂不升名单记 auto），
# 恢复后自动放开、补升；一步里一台都没发出去就退回上一步重挑。出岔子记成暂停（HOLD_WHY，相关的服务器进 HOLD_WAVE，gate=hold
# 叫值班）：发布包级的拒绝、没升成（failed、rolled_back、timed_out）、20 分钟没结局、5 分钟连不上套接字（fleet 退 4：面板没在跑
# 或正在重启，之前每分钟重试）、可升到的版本不是锁定的、自动排除超过上限。允许推进却连续 30 分钟没有进展也暂停，不派发退回。
set -euo pipefail
umask 022
export LC_ALL=C

SB="${NODE_ROUND_SANDBOX:-}"
INSTALL_DIR="$SB/opt/pandora"
DIR="$SB/var/lib/pandora-node-round"
SAMPLES="$DIR/samples"
MARKER="$SB/var/lib/pandora-upgrade/change-in-progress"
# 面板自动回滚后的冻结（upgrade.sh 写，KEY=VALUE：kind version reason at unit id）：文件在就是冻结中，不开轮、不开新的一步，
# 已发出去的一步照等结局、照判、照退回。只看文件在不在（回滚时 pdnd-dist 已换回旧包），在持着升级锁之后看
FREEZE="$SB/var/lib/pandora-upgrade/freeze"
LOCK="$SB/run/pandora-upgrade.lock"
DEPLOY_ENV="$SB/etc/pandora/deploy.env"
SELF="$(cd "$(dirname "$0")" && pwd -P)/$(basename "$0")"
GATE_UNIT=pandora-node-gate
MIN_USERS=10 MIN_CONNS=50 HARD_STRIKES=2 SOFT_STRIKES=10
# 下发前的可达性与自动排除（12-12 审查）：最近 REACH 秒里有样本说它掉过线的自动排除（暂不升名单里记 auto；没有样本的按现在在线算，
# 不要求攒历史）。掉线、下发被拒的自动排除累计超过 max(SKIP_AUTO_MIN, 全部服务器的 SKIP_AUTO_PCT%) 就暂停放量（像是面板、网络的
# 问题，不像单台坏了）；升前真连缺样或失败的（PROBE_WHY）与线路全被探测站明确排除的（scope）不占这个上限：不升它们本身没有风险。
# 自动排除的连续 RECOVER 秒在线、取样不缺（至少 RECOVER_POINTS 个点）、探测站至少 RECOVER_PROBES 次连通且没有不通，自动放开、记进
# catchup-ids，这个序号的轮次收过之后由面板机开一次补升（KIND=catchup，一步、连续两次有效检查后收轮）
REACH=1800 SKIP_AUTO_MIN=3 SKIP_AUTO_PCT=10 RECOVER=1800 RECOVER_POINTS=29 RECOVER_PROBES=3
PROBE_WHY='升前真连失败或缺样'
# 每一步升完后要连续几次有效检查（每分钟一次）；选批时有缺真连样本的，先等 PREFLIGHT_WAIT 秒让探测站加测，再排除缺的、升通过的
STEP_GREEN=2 PREFLIGHT_WAIT=180 KEEP_HOURS=192 PROBE_BEFORE=10800 RESTART_GRACE=120
# 推进：开步后 5 分钟还发不出去（连不上套接字）、20 分钟还等不到每台的结局（面板 13 分钟判超时）就暂停
SEND_WAIT=300 OUTCOME_WAIT=1200
# 一步里每分钟至多发几台（12-12：一次发 36 台，面板 6 秒后被 512M 内存上限杀掉；同时发 4 台时没事）
SEND_BATCH=8
# 面板内存余量（12-12 第 3 步一次发 36 台，serve 撞上 MemoryMax 被杀）：serve 单元用到上限的 SEND_MEM_PCT% 以上这一分钟不发，
# 连着 SEND_MEM_WAIT 秒都这样就暂停交值班。平时 serve 用三四成；读不出（没有 cgroup v2、单元没上限）就不看这一项
SEND_MEM_PCT=60 SEND_MEM_WAIT=900
SERVE_CGROUP="${NODE_ROUND_SANDBOX:-}/sys/fs/cgroup/system.slice/pandora-serve.service"
[ -z "${NODE_ROUND_SANDBOX:-}" ] || SEND_BATCH="${NODE_ROUND_SEND_BATCH:-$SEND_BATCH}"

die() { printf 'node-round: %s\n' "$1" >&2; exit "${2:-1}"; }
# 沙盒里（用例、重放）可以用 NODE_ROUND_NOW 换「现在」；生产上一律是真时间
now() { if [ -n "$SB" ] && [ -n "${NODE_ROUND_NOW:-}" ]; then echo "$NODE_ROUND_NOW"; else date +%s; fi; }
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
# 轮次锁。拿到后导出 ROUND_LOCKED：推进时调的子进程（bash "$SELF" wave …）继承同一个打开的锁文件，不再重拿（重拿会等自己）
round_lock() { [ -z "${ROUND_LOCKED:-}" ] || return 0; exec 8>"$DIR/.lock"; flock 8; export ROUND_LOCKED=1; }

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
  flock -n 9 || die "面板升级或回滚正在跑（$LOCK），这一步不开：下一分钟再看" 6
  [ ! -f "$FREEZE" ] || die "冻结中（$(kv "$FREEZE" kind) $(kv "$FREEZE" version)，冻结号 $(kv "$FREEZE" id)），这一步不开：解冻后再开" 6
  if marker_live && [ "$(kv "$MARKER" kind)" != node-wave ]; then
    die "有别的变更在进行（$(kv "$MARKER" kind) $(kv "$MARKER" version)，到 $(kv "$MARKER" until)）：下一分钟再看" 6
  fi
  # 每一批（包括续发）都在面板升级锁内核对，避免换包中断后把新候选发给旧名单。
  if [ -f "$DIR/round.env" ]; then
    local expected actual
    [ ! -e "$DIR/dist-invalid" ] || die '换包中断，不能确认节点清单' 8
    expected="$(kv "$DIR/round.env" MANIFEST_SHA)"
    if [ -z "$expected" ]; then
      expected="$(sha256sum "$DIR/dist/pdnd-manifest.json" | cut -c1-64)" || die '旧轮锁定清单不可读' 8
    fi
    actual="$(sha256sum "$INSTALL_DIR/pdnd-dist/pdnd-manifest.json" | cut -c1-64)" || die '节点清单不可读' 8
    [[ $expected =~ ^[0-9a-f]{64}$ && $expected == "$actual" ]] || die '节点清单与轮次不符' 8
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

# take_sample <epoch>：取一次样追加进这一小时的文件；换小时时删掉 8 天前的文件
take_sample() {
  local t=$1 rows f h old
  rows="$(psql_ro "$SAMPLE_SQL")" || { echo "取样失败（psql）" >&2; return 1; }
  install -d -m 0755 "$SAMPLES"
  h=$((t / 3600)) f="$SAMPLES/h$h.tsv"
  if [ ! -f "$f" ]; then
    for old in "$SAMPLES"/h*.tsv; do
      [ -e "$old" ] || continue
      old="${old##*/h}"; old="${old%.tsv}"
      [[ "$old" =~ ^[0-9]+$ ]] && [ "$old" -lt $((h - KEEP_HOURS)) ] && rm -f -- "$SAMPLES/h$old.tsv"
    done
  fi
  printf '%s\n' "$rows" | awk -F '\t' -v t="$t" 'NF >= 6 { print t "\t" $1 "\t" $2 "\t" $3 "\t" $4 "\t" $5 "\t" $6 "\t" (NF >= 7 ? $7 : "-") }' >>"$f"
}

# recent <起点 epoch> [<终点 epoch>]：两个时刻之间的样本（按小时文件读，不扫整周）
recent() {
  local from=$1 to=${2:-$(now)} h
  for ((h = from / 3600; h <= to / 3600; h++)); do
    [ ! -f "$SAMPLES/h$h.tsv" ] || awk -F '\t' -v a="$from" -v b="$to" '$1 >= a && $1 <= b' "$SAMPLES/h$h.tsv"
  done
}

# base_points <epoch>：最近 30 分钟有几个取样点
base_points() { recent $(($1 - 1800)) "$1" | cut -f1 | sort -u | wc -l; }

#--- 探测站：升过的节点真连一次（经心跳接收端的 /watch 请它测，/nodes 读结果）---
probe_base() { kv "$DEPLOY_ENV" PANDORA_HEARTBEAT_URL; }
# 在役节点 → 探测站认的名字（服务器 id Tab 名字），调用方接上 n.server_id 的条件。探测站只按订阅线路名测（去掉协议前缀），
# 名字取订阅里的写法：显示名优先。入口链式组在落地服务器上开的内部链路节点（「链路-…」）不进任何订阅，用户经它走的是
# 入口上的成员线路，就测那条线路（名字与面板 repo/delivery.go 的成员线路同一写法）：落地升级后链路坏了，这条线路连不通。
# 成员或组停用、入口不在役时没有这样的线路，照旧用链路节点自己的名字：探测站测不到，缺样就暂停，不当通过。
# 显示名与成员名可以重名，探测站的结果只认名字：先在全部在役节点上算，被两台以上服务器认领的名字前面加「[重名]」
# （探测站报来的名字已去掉开头的方括号前缀，对不上），这几台缺样暂停，不借别台的成功样本。
# 守卫：面板 node 模块的 TestRoundProbeNamesMatchSubscriptionPG 拿这段 SQL 对照订阅线路名（SQL 里不要写双引号）
PROBE_NAMES_SQL="WITH p AS (SELECT n.server_id, coalesce(l.line, nullif(n.display_name, ''), n.name) AS probe_name
  FROM nodes n
  LEFT JOIN LATERAL (SELECT coalesce(cm.name, nullif(ln.display_name, ''), ln.name, '#' || cm.code) AS line
      FROM chain_members cm
      JOIN chain_groups g ON g.id = cm.group_id AND g.enabled
      JOIN nodes en ON en.id = g.entry_node_id AND en.deleted_at IS NULL AND en.serving_status = 'active'
      JOIN nodes ln ON ln.id = cm.landing_node_id AND ln.deleted_at IS NULL AND ln.serving_status <> 'retired'
     WHERE cm.link_node_id = n.id AND cm.enabled) l ON true
 WHERE n.deleted_at IS NULL AND n.serving_status = 'active')
SELECT /* probe names */ n.server_id,
       CASE WHEN (SELECT count(DISTINCT o.server_id) FROM p o WHERE o.probe_name = n.probe_name) > 1
            THEN '[重名]' || n.probe_name ELSE n.probe_name END AS probe_name
  FROM p n WHERE"
# probe_ask <到期 epoch> <名字文件>：请探测站在到期之前每 2 分钟测这些节点
probe_ask() {
  if [ -n "$SB" ]; then [ -z "${NODE_ROUND_PROBE_DIR:-}" ] || { echo "until=$1"; cat -- "$2"; } >"$NODE_ROUND_PROBE_DIR/watch.txt"; return 0; fi
  local url; url="$(probe_base)"
  [ -n "$url" ] || return 0
  case "$url" in *[\"\\]* | *[[:cntrl:]]*) return 0 ;; esac
  printf 'url = "%s/watch"\n' "$url" | curl -sS -f -m 10 -K - -X POST --data-urlencode "until=$1" --data-urlencode "nodes@$2" >/dev/null 2>&1 || true
}
# probe_fetch：探测站最近的结果，一行一个「名字 Tab epoch Tab ok|fail」；拿不到就是空（这一项不判）
probe_fetch() {
  if [ -n "$SB" ]; then
    [ -n "${NODE_ROUND_PROBE_DIR:-}" ] && [ -e "$NODE_ROUND_PROBE_DIR/nodes.tsv" ] || return 0
    cat -- "$NODE_ROUND_PROBE_DIR/nodes.tsv" 2>/dev/null; return $?
  fi
  local url; url="$(probe_base)"
  [ -n "$url" ] || return 0
  case "$url" in *[\"\\]* | *[[:cntrl:]]*) return 0 ;; esac
  printf 'url = "%s/nodes%s"\n' "$url" "${1:-}" | curl -sS -f -m 10 -K - 2>/dev/null | awk -F '\t' 'NF == 3 && $2 ~ /^[0-9]+$/ && ($3 == "ok" || $3 == "fail" || $3 == "excluded")'
}
# probe_before <n> <epoch> <ids>：这一步开始这一刻，名下节点最近 3 小时里探测站连通过的，写进 probe-before<n>.tsv（名字一行一个），
# 留到收轮：探测站只留每个节点最近 3 小时、至多 40 条，放量期间 2 分钟一条，升前的那条一个多小时后就被挤掉了
probe_before() {
  local n=$1 t=$2 in
  in="$(printf '%s\n' "$3" | sed "s/.*/'&'/" | paste -sd, -)"
  psql_ro "$PROBE_NAMES_SQL n.server_id IN ($in)" >"$DIR/.before-names" || return 1
  if [ -n "$(probe_base)" ]; then
    # /watch 整单替换。加测候选时保留已升级节点与旧版对照。
    { cut -f2 "$DIR/.before-names"; if [ -s "$DIR/probe-names.tsv" ]; then cut -f2 "$DIR/probe-names.tsv"; fi; } | sort -u >"$DIR/.probe-ask"
    probe_ask $((t + 900)) "$DIR/.probe-ask"
  fi
  probe_fetch '?scope=1' >"$DIR/.before-results" || return 1
  t="$(now)"
  # 明确排除不算成功。每台至少一个真连成功，其余可测节点一个也不能缺。
  : >"$DIR/.before-excluded" || return 1
  awk -F '\t' -v t="$t" -v pb="$PROBE_BEFORE" -v missing="$DIR/.before-missing" -v out="$DIR/.before-excluded" '
    FILENAME == ARGV[1] { servers[$1]=1; next }
    FILENAME == ARGV[2] {
      if ($2 > t) { uncertain[$1]=1; next }
      if ($3 == "excluded" && $2 >= t-360) excluded[$1]=$2
      if ($3 == "ok" && $2 >= t-pb && $2 < t && $2 > ok[$1]) ok[$1]=$2
      if ($3 == "fail" && $2 > failed[$1]) failed[$1]=$2
      next
    }
    $1 in servers {
      if (uncertain[$2] || NF != 2) { incomplete[$1]=1; next }
      if (excluded[$2] > ok[$2] && excluded[$2] > failed[$2]) { explicit[$1]=1; next }
      if (ok[$2] <= failed[$2]) incomplete[$1]=1
      else { print $2; covered[$1]=1 }
    }
    END { for (s in servers) if (!covered[s] || incomplete[s]) {
      print s > missing
      if (explicit[s] && !incomplete[s] && !covered[s]) print s > out
    } }
  ' <(printf '%s\n' "$3") "$DIR/.before-results" "$DIR/.before-names" >"$DIR/probe-before$n.tsv"
}
probe_sync() { # <epoch>：记下升过的服务器在役节点的名字，请探测站测，取回结果
  local t=$1 ids
  # 升过的、自动排除的（恢复要看探测站连没连通）与待恢复清单里的（退回后要核真连）
  ids="$( { cat "$DIR"/wave[0-9] 2>/dev/null; awk -F '\t' '$3 == "auto" { print $1 }' "$DIR/skip.tsv" 2>/dev/null; cut -f1 "$DIR/revert.tsv" 2>/dev/null; } | grep -E '^[0-9a-f-]{36}$' | awk '!seen[$0]++' | sed "s/.*/'&'/" | paste -sd, -)"
  [ -n "$ids" ] || return 0
  # 同一轮真连顺带测还在旧版的对照。版本来自发布清单，进入 SQL 前限制字符集。
  local version controls=''
  version="$(kv "$DIR/round.env" VERSION)"
  if [[ "$version" =~ ^[a-zA-Z0-9._+-]+$ ]]; then
    controls="OR n.server_id IN (SELECT id FROM servers WHERE deleted_at IS NULL AND status = 'ready' AND agent_version <> '$version' AND agent_version <> '' AND last_heartbeat_at > now() - interval '90 seconds')"
  fi
  psql_ro "$PROBE_NAMES_SQL (n.server_id IN ($ids) $controls)" \
    | awk -F '\t' 'NF == 2' >"$DIR/probe-names.tsv.tmp" 2>/dev/null && mv -f -- "$DIR/probe-names.tsv.tmp" "$DIR/probe-names.tsv" || {
      rm -f -- "$DIR/probe-names.tsv.tmp" "$DIR/probe-names.tsv" "$DIR/probe.tsv"
      return 1
    }
  [ -s "$DIR/probe-names.tsv" ] || return 0
  cut -f2 "$DIR/probe-names.tsv" | sort -u >"$DIR/.probe-ask"
  probe_ask $((t + 900)) "$DIR/.probe-ask"
  if ! probe_fetch >"$DIR/probe.tsv.tmp"; then
    rm -f -- "$DIR/probe.tsv.tmp" "$DIR/probe.tsv"
    return 1
  fi
  mv -f -- "$DIR/probe.tsv.tmp" "$DIR/probe.tsv"
}

#--- 暂停自动开轮、暂不升名单 ---
UUID_RE='^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
# 原因按字符截（cut -c 按字节截，会把中文截成半个字），去掉换行、制表符与等号（要写进 KEY=VALUE 与 Tab 分隔的文件）
clean_why() { (export LC_ALL=C.UTF-8; w="$(printf '%s' "$1" | tr -d '\n\t=')"; printf '%s' "${w:0:$2}"); }
skip_ids() { [ ! -f "$DIR/skip.tsv" ] || cut -f1 "$DIR/skip.tsv"; }
# 去掉暂不升名单里的服务器（标准输入一行一个 id）
skip_filter() { awk -F '\t' 'FILENAME == ARGV[1] { s[$1] = 1; next } !($1 in s)' <(skip_ids) -; }

# pause set <线程> [原因] | pause clear：「节点先不动」。暂停时面板机不自己开新的一轮、自动的一轮不开新的一步（已发出去的照等结局、
# 照判、照收轮）；点名升级（manual）不受它挡，那是人当场点的名
cmd_pause() {
  install -d -m 0755 "$DIR"
  round_lock
  case "${1:-}" in
    set) [[ "${2:-}" =~ ^[A-Za-z0-9._:/-]*$ ]] || die "线程不合规" 64
         printf 'PAUSE_AT=%s\nPAUSE_THREAD=%s\nPAUSE_WHY=%s\n' "$(now)" "${2:-}" "$(clean_why "${3:-}" 200)" >"$DIR/pause.env.tmp"
         chmod 0644 "$DIR/pause.env.tmp"; mv -f -- "$DIR/pause.env.tmp" "$DIR/pause.env"
         echo "节点暂停自动开轮" ;;
    clear) [ -z "$(kv "$DIR/round.env" CANCEL_WHY)" ] || die '主动收轮未完成，不能恢复放量' 3
           rm -f -- "$DIR/pause.env"; echo "已解除暂停，不发布新版本" ;;
    *) die "pause set <线程> [原因] | pause clear" 64 ;;
  esac
}

# skip add <线程> [原因] | skip del：服务器 id 从标准输入读。暂不升名单里的服务器自动的轮次一律不挑（开轮、各步都跳过），
# 一直留到 skip del；点名升级点到它就拒绝（先 del 再点名，免得「曼谷先别管」被一次点名悄悄冲掉）
cmd_skip() {
  local op="${1:-}" ids
  case "$op" in add | del) ;; *) die "skip add <线程> [原因] | skip del（服务器 id 从标准输入读）" 64 ;; esac
  [ "$op" = del ] || [[ "${2:-}" =~ ^[A-Za-z0-9._:/-]*$ ]] || die "线程不合规" 64
  ids="$(grep -E "$UUID_RE" | awk '!seen[$0]++' || true)"
  [ -n "$ids" ] || die "没有读到服务器 id" 64
  install -d -m 0755 "$DIR"
  round_lock
  skip_apply "$op" "$ids" "${2:-}" "${3:-}"
  echo "暂不升名单：$(grep -c . "$DIR/skip.tsv" || true) 台"
}
# skip_apply <add|del> <id，一行一个> [线程] [原因]：持轮次锁调
skip_apply() {
  touch "$DIR/skip.tsv" && [ -f "$DIR/skip.tsv" ] || return 1
  # 人加的覆盖自动排除。写失败时必须保住原名单，包括同批之外的人工禁升。
  printf '%s\n' "$2" | awk -F '\t' -v op="$1" -v t="$(now)" -v th="${3:-}" -v w="$(clean_why "${4:-}" 200)" '
    FILENAME == "-" { if (!($1 in want)) order[++n]=$1; want[$1]=1; next }
    ($1 in want) && (op == "del" || ($3 == "auto" && th != "auto")) { next }
    { print; kept[$1]=1 }
    END { if (op == "add") for (i=1; i<=n; i++) if (!(order[i] in kept)) print order[i] "\t" t "\t" th "\t" w }
  ' - "$DIR/skip.tsv" >"$DIR/skip.tsv.tmp" || return 1
  chmod 0644 "$DIR/skip.tsv.tmp" || return 1
  mv -fT -- "$DIR/skip.tsv.tmp" "$DIR/skip.tsv"
}

skip_log() { # <add|recover> <id，一行一个> <原因>
  printf '%s\n' "$2" | awk -v t="$(now)" -v op="$1" -v w="$3" 'NF { print t "\t" op "\t" $0 "\t" w }' >>"$DIR/skip-log.tsv"
  tail -n 500 "$DIR/skip-log.tsv" >"$DIR/skip-log.tsv.tmp"; chmod 0644 "$DIR/skip-log.tsv.tmp"; mv -f -- "$DIR/skip-log.tsv.tmp" "$DIR/skip-log.tsv"
}

# reach_split <id 文件>：下发前按最近 REACH 秒的取样分「id Tab ok|down」：样本里掉过线的是 down（自动排除，恢复后补升）；
# 没有样本的（取样刚起来）按现在在线算 ok：调用方给的都是 fleet servers 这一分钟在线的
reach_split() {
  local t; t="$(now)"
  recent $((t - REACH)) "$t" | awk -F '\t' '
    FILENAME == ARGV[1] { if (!($1 in want)) order[++m] = $1; want[$1] = 1; next }
    ($2 in want) { pts[$2]++; if ($3 == 1) up[$2]++ }
    END { for (i = 1; i <= m; i++) { id = order[i]; print id "\t" (up[id] < pts[id] ? "down" : "ok") } }' "$1" -
}

# skip_auto <id，一行一个> [原因] [nocap]：自动排除（持轮次锁调）。不带 nocap 的累计超过上限就暂停放量、什么都不加，返回 1
skip_auto() {
  local new cur total cap
  new="$(printf '%s\n' "$1" | grep -E "$UUID_RE" | skip_filter || true)"
  [ -n "$new" ] || return 0
  cur="$(awk -F '\t' -v p="$PROBE_WHY" '$3 == "auto" && $4 != "scope" && $4 != p' "$DIR/skip.tsv" 2>/dev/null | grep -c . || true)"
  total="$(grep -c . "$DIR/.servers" 2>/dev/null || true)"
  cap=$(( (total * SKIP_AUTO_PCT + 99) / 100 )); (( cap >= SKIP_AUTO_MIN )) || cap=$SKIP_AUTO_MIN
  if [ "${3:-}" != nocap ] && (( cur + $(printf '%s\n' "$new" | grep -c .) > cap )); then
    record_hold "要自动排除的服务器太多（已有 $cur 台，这次又 $(printf '%s\n' "$new" | grep -c .) 台：$(printf '%s\n' "$new" | names)，上限 $cap 台）：像是面板、网络或取样的问题，不像单台机器坏了，复核后再 resume" \
      "$(printf '%s\n' "$new" | paste -sd, -)"
    return 1
  fi
  local why=${2:-最近 30 分钟掉过线}
  skip_apply add "$new" auto "$why" || return 1
  skip_log add "$new" "$why"
  echo "推进：自动排除 $(printf '%s\n' "$new" | names)（$why；恢复正常 30 分钟后自动放开、补升）"
}

# 选批前向探测站要全量样本（固定试点也查：试点缺样就换一台，不让一台卡住整轮）。预检不用作升前基线，真正开步仍对本批重查。
# 有缺的先等 PREFLIGHT_WAIT 秒（探测站 2 分钟测一次）；之后缺的自动排除、升通过的，不拖累别的机器。
# 一台都没通过时像是探测站的问题：等满 10 分钟暂停交值班，不排除任何一台
probe_preflight() {
  local t ids unknown scope waited
  t="$(now)"; ids="$(cat "$DIR/.targets")"
  : >"$DIR/.before-missing" || return 1
  if ! probe_before preflight "$t" "$ids"; then
    record_hold '升前真连预检查询失败，未下发'
    return 1
  fi
  if [ ! -s "$DIR/.before-missing" ]; then streak_clear PREFLIGHT; return 0; fi
  awk 'FILENAME==ARGV[1] {x[$1]=1; next} !($1 in x)' "$DIR/.before-missing" "$DIR/.targets" >"$DIR/.ready" || return 1
  waited=$((t - $(streak PREFLIGHT "$t")))
  if [ ! -s "$DIR/.ready" ]; then
    [ "$waited" -lt 600 ] || record_hold '升前真连预检等满 10 分钟，没有一台整机通过' "$(paste -sd, "$DIR/.before-missing")"
    return 1
  fi
  [ "$waited" -ge "$PREFLIGHT_WAIT" ] || return 1
  # 新鲜、明确的整机排除记 scope；无映射、混合缺样和实测失败记 PROBE_WHY。两种都不占失联上限：不升它们本身没有风险
  unknown="$(awk 'FILENAME==ARGV[1] {x[$1]=1; next} !($1 in x)' "$DIR/.before-excluded" "$DIR/.before-missing")" || return 1
  scope="$(cat "$DIR/.before-excluded")" || return 1
  [ -z "$unknown" ] || skip_auto "$unknown" "$PROBE_WHY" nocap || return 1
  if [ -n "$scope" ]; then
    skip_apply add "$scope" auto scope || return 1
    skip_log add "$scope" '全部线路被探测站明确排除'
  fi
  mv -f -- "$DIR/.ready" "$DIR/.targets" || return 1
  streak_clear PREFLIGHT
}

# auto_recover <epoch>：自动排除的服务器恢复了就放开（持轮次锁调）
auto_recover() {
  local t=$1 ok
  [ -s "$DIR/skip.tsv" ] || return 0
  awk -F '\t' '$3 == "auto" { print $1 }' "$DIR/skip.tsv" >"$DIR/.auto-skip"
  [ -s "$DIR/.auto-skip" ] || return 0
  ok="$(recent $((t - RECOVER)) "$t" | awk -F '\t' -v pmin="$RECOVER_POINTS" -v np="$RECOVER_PROBES" -v t="$t" -v win="$RECOVER" \
    -v ask="$DIR/.auto-skip" -v names="$DIR/probe-names.tsv" -v probes="$DIR/probe.tsv" '
    BEGIN {
      while ((getline l < ask) > 0) want[l] = 1
      while ((getline l < names) > 0) { split(l, a, "\t"); if (a[1] in want) node[a[2]] = a[1] }
      while ((getline l < probes) > 0) { split(l, a, "\t"); if ((a[1] in node) && a[2] + 0 >= t - win && a[2] + 0 <= t) { if (a[3] == "ok") pok[node[a[1]]]++; else pbad[node[a[1]]]++ } }
    }
    ($2 in want) { pts[$2]++; if ($3 == 1) up[$2]++ }
    END { for (id in want) if (pts[id] >= pmin && up[id] == pts[id] && pok[id] >= np && !pbad[id]) print id }')"
  [ -n "$ok" ] || return 0
  # 同一条线路成功三次不代表整机恢复。先复核全部可测线路，再记补升，最后放开。
  : >"$DIR/.before-missing" || return 1
  probe_before recover "$t" "$ok" || return 1
  ok="$(printf '%s\n' "$ok" | awk 'FILENAME==ARGV[1] {x[$1]=1; next} !($1 in x)' "$DIR/.before-missing" -)" || return 1
  [ -n "$ok" ] || return 0
  touch "$DIR/catchup-ids" || return 1
  printf '%s\n' "$ok" | cat - "$DIR/catchup-ids" | grep -E "$UUID_RE" | awk '!seen[$0]++' >"$DIR/catchup-ids.tmp" || return 1
  chmod 0644 "$DIR/catchup-ids.tmp" && mv -f -- "$DIR/catchup-ids.tmp" "$DIR/catchup-ids" || return 1
  skip_apply del "$ok" || return 1
  skip_log recover "$ok" "连续 30 分钟在线、探测站连通"
  echo "推进：自动放开 $(printf '%s\n' "$ok" | names)（连续 30 分钟正常、探测站连通），等补升"
}

#--- 定向退回与待恢复清单（12-12 审查）---
# revert.tsv 一行一台：id 状态(wait|gaveup) 加入时刻 目标摘要 在跑节点的基线 已发退回次数 上次发的时刻 回到目标的时刻 原因。
# 健康闸判坏后只由 tick 加入并推进，告警接收方不另发退回。
# 每分钟：没回到目标（主机器最近一次成功的在线升级之前的摘要，与面板经通道退回的同一个）就经本机套接字 pandora fleet revert，
# 每 REVERT_GAP 秒至多一次、至多 REVERT_TRIES 次；回到了就核四项：摘要是目标、心跳在线、在跑的节点不少于基线、
# 升前探测站连通过的节点回到之后真连都通。四项都过就移出（记进 revert-log.tsv）；退不回去、或回到了 REVERT_VERIFY 秒还没
# 全过的记 gaveup，心跳带 gate=bad 交值班（登录节点机 node-upgrade.sh rollback、或查机器）；gaveup 的照样每分钟核，值班退好后
# 四项都过就自动移出，读不出目标或查明不用退的由值班 revert-clear 移出。清单不空时不开新的一轮。
# revert-probe.tsv：id Tab 节点名，加进清单时记下的升前连通过的节点（收轮会删掉 probe-before*.tsv）
REVERT_TRIES=3 REVERT_GAP=600 REVERT_VERIFY=900
revert_target() { # <id>：主机器最近一次成功的在线升级之前的摘要；没有打出空
  psql_ro "SELECT /* revert target */ coalesce(from_sha256, '') FROM server_instance_upgrades WHERE server_id = '$1' AND instance_id = server_id AND kind = 'upgrade' AND status = 'succeeded' ORDER BY created_at DESC LIMIT 1" \
    | grep -xE '[0-9a-f]{64}' || true
}
revert_log() { # <id> <ok|gaveup|add> <说明>
  printf '%s\t%s\t%s\t%s\n' "$(now)" "$1" "$2" "$(clean_why "$3" 300)" >>"$DIR/revert-log.tsv"
  tail -n 500 "$DIR/revert-log.tsv" >"$DIR/revert-log.tsv.tmp"; chmod 0644 "$DIR/revert-log.tsv.tmp"; mv -f -- "$DIR/revert-log.tsv.tmp" "$DIR/revert-log.tsv"
}
# revert_add <id，一行一个> <原因>：加进待恢复清单（已在的不重复加）。持轮次锁调
revert_add() {
  local id tgt base st why w i
  touch "$DIR/revert.tsv" "$DIR/revert-probe.tsv"
  for id in $(printf '%s\n' "$1" | grep -E "$UUID_RE" | awk '!seen[$0]++'); do
    ! cut -f1 "$DIR/revert.tsv" | grep -qxF "$id" || continue
    # 基线与升前连通过的节点只取它所在那一步开始时记的（base<n>.tsv 记的是全部服务器，后面几步开始时它可能已经掉了）；
    # 不在这一轮任何一步里的（值班点名的）没有基线：在跑的节点大于 0 就算
    w=""; for i in 4 3 2 1; do grep -qxF "$id" "$DIR/wave$i" 2>/dev/null && { w=$i; break; }; done
    base=-
    if [ -n "$w" ]; then
      base="$(awk -F '\t' -v id="$id" '$1 == id { b = $2 } END { print (b == "" ? "-" : b) }' "$DIR/base$w.tsv" 2>/dev/null || echo -)"
      awk -F '\t' -v id="$id" 'FILENAME ~ /probe-names/ { if ($1 == id) n[$2] = 1; next } ($1 in n) { print id "\t" $1 }' \
        "$DIR/probe-names.tsv" "$DIR/probe-before$w.tsv" 2>/dev/null | sort -u >>"$DIR/revert-probe.tsv" || true
    fi
    tgt="$(revert_target "$id")"; st=wait why="$2"
    [ -n "$tgt" ] || { tgt=-; st=gaveup; why="$2；没有可退的目标（读不出最近一次成功的在线升级之前的摘要）"; }
    printf '%s\t%s\t%s\t%s\t%s\t0\t-\t-\t%s\n' "$id" "$st" "$(now)" "$tgt" "$base" "$(clean_why "$why" 300)" >>"$DIR/revert.tsv"
    revert_log "$id" add "$why"
    [ "$st" = wait ] || revert_log "$id" gaveup "$why"
  done
  chmod 0644 "$DIR/revert.tsv" "$DIR/revert-probe.tsv"
}
# revert_drive：推进待恢复清单（tick 持轮次锁调）。读不出服务器列表就下一分钟再看
revert_drive() {
  [ -s "$DIR/revert.tsv" ] && [ -x "$PANDORA" ] || return 0
  fleet_servers || return 0
  local t id st add tgt base tries last matched why row dig on run lst fail out rc res
  t="$(now)"
  : >"$DIR/revert.tsv.new"
  # 空值一律写成 -：read 把连着的 Tab 当成一个分隔符
  while IFS=$'\t' read -r id st add tgt base tries last matched why; do
    [ -n "$id" ] || continue
    # gaveup 的不再发退回、不再计时，只接着核：值班在节点机上退回后四项都过就自动移出；没有目标的只能 revert-clear
    if [ "$st" != wait ] && [ "$tgt" = - ]; then printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$id" "$st" "$add" "$tgt" "$base" "$tries" "$last" "$matched" "$why" >>"$DIR/revert.tsv.new"; continue; fi
    [ "$last" != - ] || last=""; [ "$matched" != - ] || matched=""
    row="$(awk -F '\t' -v id="$id" '$1 == id' "$DIR/.servers")"
    dig="$(cut -f12 <<<"$row")"; on="$(cut -f3 <<<"$row")"; run="$(cut -f5 <<<"$row")"; lst="$(cut -f9 <<<"$row")"
    if [ -n "$row" ] && [ "$dig" = "$tgt" ]; then
      [ -n "$matched" ] || matched=$t
      fail=""
      [ "$on" = online ] || fail="心跳不在线"
      [[ "$run" =~ ^[0-9]+$ ]] && { [ "$base" = - ] && [ "$run" -gt 0 ] || { [ "$base" != - ] && [ "$run" -ge "${base%.*}" ]; }; } \
        || fail="${fail:+$fail、}在跑的节点 ${run:-?}（基线 $base）"
      # 要核的节点有就必须有回到之后的 ok：结果文件读不出（收轮删了、这一分钟没取到）也算没过
      if awk -F '\t' -v id="$id" '$1 == id { f = 1 } END { exit !f }' "$DIR/revert-probe.tsv"; then
        res="$(awk -F '\t' -v id="$id" -v m="$matched" 'FILENAME ~ /revert-probe/ { if ($1 == id) want[$2] = 1; next }
          ($1 in want) && $2 + 0 >= m + 0 && $2 + 0 >= at[$1] + 0 { at[$1] = $2; r[$1] = $3 }
          END { for (x in want) if (r[x] != "ok") printf "%s%s", (k++ ? "、" : ""), x }' "$DIR/revert-probe.tsv" "$DIR/probe.tsv" 2>/dev/null)" \
          || res="读不出探测站的结果"
        [ -z "$res" ] || fail="${fail:+$fail、}探测站还没连通（$res）"
      fi
      if [ -z "$fail" ]; then
        revert_log "$id" ok "回到了旧版，四项都过：摘要、心跳、在跑的节点、真连"
        echo "推进：$(names <<<"$id") 退回后核对通过，移出待恢复清单"; continue
      fi
      if [ "$st" = wait ] && [ $((t - matched)) -ge "$REVERT_VERIFY" ]; then
        st=gaveup why="回到了旧版，但 $((REVERT_VERIFY / 60)) 分钟里没核过：$fail"
        revert_log "$id" gaveup "$why"; echo "推进：$(names <<<"$id") $why，交值班"
      fi
    else
      matched=""
      case "$st:$lst" in gaveup:* | *:sent | *:staged) ;; *)
        if [ "$tries" -ge "$REVERT_TRIES" ]; then
          st=gaveup why="退了 $tries 次还没回到旧版（最近一次 ${lst:--}${row:+ $(cut -f10 <<<"$row")}）"
          revert_log "$id" gaveup "$why"; echo "推进：$(names <<<"$id") $why，交值班"
        elif [ -z "$last" ] || [ $((t - last)) -ge "$REVERT_GAP" ]; then
          # 退回只认本轮的升级。机器已换成别的版本、面板正在变更、目标有变都不发。
          if [ -f "$DIR/round.env" ] && { [ "$(cut -f4 <<<"$row")" != "$(kv "$DIR/round.env" VERSION)" ] || [ "$(revert_target "$id")" != "$tgt" ]; }; then
            st=gaveup why="版本或退回目标已变，暂停核对"
            revert_log "$id" gaveup "$why"
          else
          rc=0; out="$(
            exec 9>"$LOCK" || exit 4
            flock -n 9 && ! panel_changing && [ ! -f "$FREEZE" ] || exit 4
            fleet revert "$id" --instance "$id" </dev/null 2>"$DIR/.fleet.err"
          )" || rc=$?
          if [ "$rc" != 4 ]; then
            tries=$((tries + 1)) last=$t
            res="$(awk -F '\t' -v id="$id" '$1 == id { print $2 }' <<<"$out")"
            case "${res:-fleet 退出码 $rc}" in
              sent) echo "推进：$(names <<<"$id") 经通道下发了退回（第 $tries 次）" ;;
              nothing_to_revert | no_revert_support)
                st=gaveup why="经通道退不了（$res）：值班登录节点机 node-upgrade.sh rollback"
                revert_log "$id" gaveup "$why"; echo "推进：$(names <<<"$id") $why" ;;
              *) echo "推进：$(names <<<"$id") 退回没下发（${res:-fleet 退出码 $rc：$(ferr)}），$((REVERT_GAP / 60)) 分钟后再试" ;;
            esac
          fi
          fi
        fi ;;
      esac
    fi
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$id" "$st" "$add" "$tgt" "$base" "$tries" "${last:--}" "${matched:--}" "$why" >>"$DIR/revert.tsv.new"
  done <"$DIR/revert.tsv"
  chmod 0644 "$DIR/revert.tsv.new"; mv -f -- "$DIR/revert.tsv.new" "$DIR/revert.tsv"
  # 清单空了：探测站要测的节点也不再留
  [ -s "$DIR/revert.tsv" ] || : >"$DIR/revert-probe.tsv"
}
cmd_revert_add() { # 服务器 id 从标准输入读；值班 round-stop 处理过的交给面板机复核、没退回的接着退
  local ids
  ids="$(grep -E "$UUID_RE" | awk '!seen[$0]++' || true)"
  [ -n "$ids" ] || die "没有读到服务器 id" 64
  install -d -m 0755 "$DIR"
  round_lock
  revert_add "$ids" "$(clean_why "${1:-值班退回}" 200)"
  echo "待恢复清单：$(grep -c . "$DIR/revert.tsv" || true) 台"
}
cmd_revert_clear() { # 服务器 id 从标准输入读：值班查明不用再退（读不出目标、机器重装等）后移出待恢复清单，原因记进 revert-log.tsv
  local ids id why
  ids="$(grep -E "$UUID_RE" | awk '!seen[$0]++' || true)" why="$(clean_why "${1:-}" 200)"
  [ -n "$ids" ] && [ -n "$why" ] || die "revert-clear '<原因>'，服务器 id 从标准输入读" 64
  round_lock
  touch "$DIR/revert.tsv"
  for id in $ids; do
    cut -f1 "$DIR/revert.tsv" | grep -qxF "$id" || die "$id 不在待恢复清单里" 1
  done
  awk -F '\t' 'NR == FNR { d[$1] = 1; next } !($1 in d)' <(printf '%s\n' "$ids") "$DIR/revert.tsv" >"$DIR/revert.tsv.new"
  chmod 0644 "$DIR/revert.tsv.new"; mv -f -- "$DIR/revert.tsv.new" "$DIR/revert.tsv"
  for id in $ids; do revert_log "$id" clear "值班移出：$why"; done
  [ -s "$DIR/revert.tsv" ] || : >"$DIR/revert-probe.tsv"
  echo "待恢复清单：$(grep -c . "$DIR/revert.tsv" || true) 台"
}

# 开轮的附带选项（prod-upgrade.sh apply 用，开轮的检查都过了、round.env 写好之后才生效，开不成什么都不改）：
#   --pin <版本> <序号> <清单 sha256>  面板发布包里的节点端必须是计划锁定的这一版，否则退出码 8
#   --skip-ids <id,id>               加进暂不升名单（用户的排除）
#   --hold-rest                      暂停自动开轮（点名升级时「其余先不动」）
#   --unpause                        解除暂停自动开轮（「节点都升了吧」）
OPT_PIN='' OPT_SKIP='' OPT_HOLD='' OPT_UNPAUSE='' OPT_RETRY='' OPT_REPLACE='' OPT_PACED='' OPT_FOLLOW=''
parse_opts() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --paced) OPT_PACED=1; shift ;;
      --follow) OPT_FOLLOW=1; shift ;;
      --pin) [[ -z $OPT_PIN && "${2:-}" =~ ^[A-Za-z0-9._-]+$ ]] && [[ "${3:-}" =~ ^[0-9]+$ ]] && [[ "${4:-}" =~ ^[0-9a-f]{64}$ ]] || die "--pin <版本> <序号> <清单 sha256>" 64
             OPT_PIN="$2 $3 $4"; shift 4 ;;
      --skip-ids) OPT_SKIP="$(printf '%s' "${2:-}" | tr ',' '\n' | grep -E "$UUID_RE" || true)"; [ -n "$OPT_SKIP" ] || die "--skip-ids 要服务器 id" 64; shift 2 ;;
      --hold-rest) OPT_HOLD=1; shift ;;
      --unpause) OPT_UNPAUSE=1; shift ;;
      --replace) [[ ${2:-} =~ ^[a-f0-9]{64}$ ]] || die '接替标识无效' 64; OPT_REPLACE=$2; shift 2 ;;
      --retry) OPT_RETRY="${2:-}"; [ -n "$OPT_RETRY" ] || die "--retry 要写明为什么上一次不是版本的错" 64; shift 2 ;;
      *) die "不认识的参数：$1" 64 ;;
    esac
  done
}

# note <文字>：给这一轮记一笔（值班复核的结论，如「不归开发：对照组一起掉，线路问题」），收轮时并进 history.tsv 的原因。
# 职责划分（根 AGENTS.md「常驻任务与自动化 › 职责划分」）：查明是机器、线路、配置的，只记在这里，不交开发、不通知
cmd_note() {
  local w
  w="$(clean_why "${1:-}" 200)"
  [ -n "$w" ] || die "note 要写内容" 64
  round_lock
  [ -f "$DIR/round.env" ] || die "没有在进行的轮次"
  kv_set "$DIR/round.env" "NOTES=$(kv "$DIR/round.env" NOTES)${w//;/，}; "
  echo "已记下：$w"
}

#--- 开轮、各步、收轮 ---
cmd_start() {
  local thread="${1:-}"
  shift || true
  parse_opts "$@"
  [ -z "$OPT_HOLD" ] || die "start 不认 --hold-rest" 64
  [ -z "$OPT_FOLLOW" ] || [ -n "$OPT_PACED" ] || die '持续跟随必须错峰' 64
  [ -n "$OPT_PIN" ] || die '全量发布须由节点计划锁定版本、序号和清单摘要' 64
  open_round "$thread" auto "$OPT_RETRY" $OPT_PIN
}

# manual <线程> <版本> <发版序号> <清单 sha256>：点名升级（prod-upgrade.sh apply），服务器 id 从标准输入读（至多 50 台）。
# 与自动的轮次同一套：同一把锁与变更标记、锁定 pdnd-dist、tick 下发并等结局、健康闸判，只有一步，升完连续两次有效检查后收轮。
# 面板发布包里的节点端与计划锁定的（版本、序号、清单摘要）不一样就退出码 8、什么都不动：不擅自换版。
# 失败过的序号不拦（人当场点的名，计划里写明风险）；收 ok 不写 last.env，不授权其他机器
cmd_manual() {
  local ids thread="${1:-}"
  [[ "${3:-}" =~ ^[0-9]+$ ]] && [[ "${4:-}" =~ ^[0-9a-f]{64}$ ]] && [[ "${2:-}" =~ ^[A-Za-z0-9._-]+$ ]] \
    || die "manual <线程> <版本> <发版序号> <清单 sha256> [--skip-ids …] [--hold-rest]（服务器 id 从标准输入读）" 64
  parse_opts --pin "$2" "$3" "$4" "${@:5}"
  [ -z "$OPT_PACED$OPT_FOLLOW" ] || die '点名不能错峰或持续跟随' 64
  [ -z "$OPT_UNPAUSE$OPT_RETRY" ] || die "manual 不认 --unpause、--retry" 64
  ids="$(grep -E "$UUID_RE" | awk '!seen[$0]++' || true)"
  [ -n "$ids" ] || die "没有读到服务器 id" 64
  [ "$(printf '%s\n' "$ids" | wc -l)" -le 50 ] || die "一次最多 50 台" 64
  install -d -m 0755 "$DIR"
  round_lock
  [ "$(printf '%s\n' "$ids" | skip_filter | wc -l)" = "$(printf '%s\n' "$ids" | wc -l)" ] \
    || die "点到的服务器在暂不升名单里：先 skip del 再点名" 1
  [ -z "$OPT_SKIP" ] || ! printf '%s\n' "$OPT_SKIP" | grep -qxF -f <(printf '%s\n' "$ids") || die "同一台既点名又排除" 64
  MANUAL_IDS="$ids" open_round "$thread" manual "" $OPT_PIN
  echo "MANUAL_STARTED=$(kv "$DIR/round.env" STARTED)"
}

# 与 fleet 的撤回目录一致。撤回只停发；必须另有明确计划才能移交调度权。
withdrawn() {
  local store=/var/lib/pandora-node-packages
  [ -z "$SB" ] || store="$INSTALL_DIR/pdnd-dist-versions"
  [ -d "$store/withdrawn/version-$1" ]
}

replacement() {
  local r="$DIR/round.env" old serial started m v s sha token
  old=$(kv "$r" VERSION); serial=$(kv "$r" SERIAL); started=$(kv "$r" STARTED)
  [[ $old =~ ^[A-Za-z0-9._+-]+$ && $serial =~ ^[0-9]+$ && $started =~ ^[0-9]+$ ]] || return 1
  withdrawn "$old" && [ ! -e "$DIR/dist-invalid" ] && [ ! -e "$DIR/sending" ] || return 1
  [ -z "$(kv "$r" CANCEL_WHY)$(kv "$r" BAD_IDS)$(kv "$r" HOLD_PANEL)$(kv "$r" HOLD_SAMPLE)$(kv "$r" HOLD_LOST)$(kv "$r" HOLD_IDS)$(kv "$r" PROBE_LOST)" ] || return 1
  m=$(manifest "$DIR/pending-dist") || return 1
  s=${m%%$'\t'*}; v=${m#*$'\t'}
  [[ $v =~ ^[A-Za-z0-9._-]+$ && $s -gt $serial ]] && ! withdrawn "$v" || return 1
  sha=$(sha256sum "$DIR/pending-dist/pdnd-manifest.json" | cut -c1-64) || return 1
  local package
  package=$(cancel_package "$DIR/pending-dist" "$serial") || return 1
  token=$(printf '%s\n' "$old" "$serial" "$started" "$package" | sha256sum | cut -c1-64)
  printf '%s %s %s %s\n' "$token" "$v" "$s" "$sha"
}

# open_round <线程> <auto|manual|catchup> <重试原因> <版本> <序号> <清单 sha256>：开一轮（锁定 pdnd-dist）。核对
# 面板发布包里的节点端是不是这一版（持着两把锁、拷包之前），不是退出码 8
open_round() {
  local thread="$1" kind="$2" retry="$3" man serial version fails sha
  [[ "$thread" =~ ^[A-Za-z0-9._:/-]*$ ]] || die "线程不合规" 64
  retry="$(printf '%s' "$retry" | tr -d '\n\t=' | cut -c1-300)"
  install -d -m 0755 "$DIR"
  round_lock
  [ ! -f "$DIR/round.env" ] || [ -n "$OPT_REPLACE" ] || die "已有一轮在进行（$(kv "$DIR/round.env" VERSION)，第 $(kv "$DIR/round.env" WAVE) 步）"
  ! script_stale || die "开轮的就绪条件没满足：节点轮次脚本比面板发布包里的旧（$INSTALL_DIR/deploy/node-round.src），面板机下一分钟换上包里的再开" 1
  [ ! -s "$DIR/revert.tsv" ] || die "待恢复清单里还有 $(grep -c . "$DIR/revert.tsv") 台（退回了还没核对完，或退不回去交了值班）：恢复前不开新的一轮"
  # 读包、拷包、写 round.env 期间面板升级不能换 pdnd-dist：拿同一把升级锁（锁序与 end 相同：先轮次锁，再升级锁）
  mkdir -p "${LOCK%/*}"
  exec 9>"$LOCK"
  flock -n 9 || die "面板升级或回滚正在跑，这一轮不开：下一分钟再看" 6
  [ ! -f "$FREEZE" ] || die "冻结中（$(kv "$FREEZE" kind) $(kv "$FREEZE" version)，冻结号 $(kv "$FREEZE" id)），这一轮不开：解冻后再开" 6
  if marker_live && [ "$(kv "$MARKER" kind)" = panel ]; then die "面板正在升级（变更标记没到期），这一轮不开：下一分钟再看" 6; fi
  man="$INSTALL_DIR/pdnd-dist/pdnd-manifest.json"
  if [ -n "$OPT_REPLACE" ]; then
    [ "$kind" != catchup ] && [ "$(replacement)" = "$OPT_REPLACE $4 $5 $6" ] || die '旧轮或候选包已变' 8
    man="$DIR/pending-dist/pdnd-manifest.json"
  fi
  ! withdrawn "$4" || die '目标版本已撤回' 8
  [ -f "$man" ] || die "面板发布包里没有 pdnd-manifest.json，不能在线升级"
  serial="$(grep -o '"serial"[[:space:]]*:[[:space:]]*[0-9]*' "$man" | grep -o '[0-9]*$' | head -n 1)"
  version="$(grep -o '"version"[[:space:]]*:[[:space:]]*"[^"]*"' "$man" | sed 's/.*"\([^"]*\)"$/\1/' | head -n 1)"
  [ -n "$serial" ] && [ -n "$version" ] || die "读不出 pdnd-manifest.json 的 version / serial"
  sha="$(sha256sum "$man" | cut -c1-64)"
  [ "$version $serial $sha" = "$4 $5 $6" ] \
    || die "面板发布包里的节点端变了：计划锁定的是 $4（发版序号 $5），现在是 $version（发版序号 $serial$([ "$serial" != "$5" ] || echo '，同一份节点端源码重新编的')）。什么都没动：重新出计划确认" 8
  fails=0
  [ ! -f "$DIR/failed-serials" ] || fails="$(awk -F '\t' -v s="$serial" '$1 == s' "$DIR/failed-serials" | wc -l)"
  if [ "$kind" = manual ]; then :
  elif [ "$fails" -ge 2 ]; then
    die "节点端 $version（发版序号 $serial）已经失败过 $fails 次，不再升它：等修复发出更新的节点端" 1
  elif [ "$fails" = 1 ] && [ -z "$retry" ]; then
    die "节点端 $version（发版序号 $serial）上一轮失败过（$(awk -F '\t' -v s="$serial" '$1 == s { print ($3 == "" ? "没记原因" : $3) }' "$DIR/failed-serials")）。查明那次是误判或工具问题、不是版本的错，才用 --retry '<为什么>' 重试这一次；否则等更新的节点端" 1
  fi
  if [ -n "$OPT_REPLACE" ]; then
    # 旧任务留给 fleet 按实例和任务号对账。未决不计作退回，也不签发补升授权。
    exec 7<"$INSTALL_DIR"
    flock -n 7 || die '正在创建任务' 6
    finish_round replaced "已撤回，由 $version 接替；在途结果查机器任务" $'?\t?\t?'
    exec 7<&-
  fi
  rm -rf -- "$DIR/dist" "$DIR/dist.new" "$DIR/pending-dist" "$DIR/dist-invalid" "$DIR"/wave[0-9]* "$DIR"/base[0-9]*.tsv \
    "$DIR/strikes.tsv" "$DIR/gate.env" "$DIR/probe-names.tsv" "$DIR/probe.tsv" "$DIR/samples.tsv" "$DIR"/probe-before[0-9]*.tsv \
    "$DIR"/sent[0-9]*.tsv "$DIR/manual-ids" "$DIR/sending"
  cp -a "$INSTALL_DIR/pdnd-dist" "$DIR/dist.new" && mv -- "$DIR/dist.new" "$DIR/dist"
  : >"$DIR/strikes.tsv"
  # 点名的服务器先写好再写 round.env：round.env 一出现，tick 就会按它推进
  [ -z "${MANUAL_IDS:-}" ] || { printf '%s\n' "$MANUAL_IDS" >"$DIR/manual-ids"; chmod 0644 "$DIR/manual-ids"; }
  if [ "$kind" = catchup ] && [ -n "${SPLIT_TARGETS:-}" ]; then
    printf '%s\n' "${SPLIT_TARGETS:-}" >"$DIR/split.tsv" || return 1
  fi
  # 先以「开轮没做完」暂停着写 round.env：下面的排除、暂停写完才清掉。中途失败或被打断就一直暂停（推进不发、值班看得到），
  # 不会在排除还没写进去时就升了被排除的那台
  kv_set "$DIR/round.env" "VERSION=$version" "SERIAL=$serial" "MANIFEST_SHA=$sha" "STARTED=$(now)" "THREAD=$thread" "RETRY=$retry" "KIND=$kind" \
    "SPLIT=${SPLIT_TARGETS:+1}" WAVE=0 GREEN=0 BAD_IDS= HOLD_IDS= HOLD_SAMPLE= HOLD_PANEL= HOLD_LOST= HOLD_WAVE= "HOLD_WHY=推进暂停：开轮没做完（排除、暂停没写成）：查明后 round-stop 再重新出计划" EXEMPT= NOTES=
  # 附带的选项在开成之后才改（开不成就什么都没改）；仍在轮次锁里
  if [ -n "$OPT_PACED" ]; then kv_set "$DIR/round.env" PACED=1; fi
  [ -z "$OPT_SKIP" ] || { skip_apply add "$OPT_SKIP" "$thread" "用户排除"; echo "暂不升名单：加上 $(grep -c . <<<"$OPT_SKIP") 台"; }
  [ -z "$OPT_HOLD" ] || { cmd_pause set "$thread" "点名升级，其余先不动" >/dev/null; echo "节点暂停自动开轮"; }
  if [ "$kind" = auto ]; then
    rm -f -- "$DIR/idle.env" || die '清理空轮记录失败'
    if [ -n "$OPT_FOLLOW" ]; then
      kv_set "$DIR/round.env" FOLLOW_PILOT=1 || die '写入试点策略失败'
      kv_set "$DIR/follow.env" "SERIAL=$serial" "MANIFEST_SHA=$sha" || die '写入跟随授权失败'
    else
      rm -f -- "$DIR/follow.env" || die '取消跟随授权失败'
    fi
  fi
  [ -z "$OPT_UNPAUSE" ] || { rm -f -- "$DIR/pause.env"; echo "已解除暂停，按本次计划放量"; }
  kv_set "$DIR/round.env" HOLD_WHY=
  gate_timer_start
  if [ "$kind" = catchup ]; then
    echo "补升：节点端 $version（发版序号 $serial），$(grep -c . "$DIR/manual-ids") 台恢复了的，pdnd-dist 锁定到收轮"
  elif [ "$kind" = manual ]; then
    echo "点名升级：节点端 $version（发版序号 $serial），$(grep -c . "$DIR/manual-ids") 台，pdnd-dist 锁定到收轮"
  else
    echo "开轮：节点端 $version（发版序号 $serial）${retry:+，重试（$retry）}，pdnd-dist 锁定到轮次结束"
  fi
}

cmd_wave() {
  local n="${1:-}" ids t points missing=''
  [[ "$n" =~ ^[1234]$ ]] || die "只有第 1、2、3、4 步" 64
  ids="$(grep -E '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' || true)"
  [ -n "$ids" ] || die "没有读到服务器 id" 64
  round_lock
  [ -f "$DIR/round.env" ] || die "没有在进行的轮次"
  [ "$(kv "$DIR/round.env" WAVE)" = $((n - 1)) ] || die "现在是第 $(kv "$DIR/round.env" WAVE) 步，不能开第 $n 步"
  [ ! -e "$DIR/dist-invalid" ] || die "面板升级换节点升级包时中途失败过（$DIR/dist-invalid），pdnd-dist 是哪一版说不准：不开新的一步，跑 round-stop 后交 xiaobai"
  [ ! -f "$FREEZE" ] || die "冻结中（冻结号 $(kv "$FREEZE" id)），不开新的一步" 6
  ! held || die "健康闸判坏或暂停着，不开新的一步"
  t="$(now)"
  # 基线：每台最近 30 分钟里有的样本的平均（缺数据的不算），在跑的节点与在线机器取最新一点。不设取样点门槛：
  # tick 先取样再推进，至少有这一分钟的一点；只用来判软的两项与在跑节点是否减少
  points="$(base_points "$t")"
  : >"$DIR/.before-missing"
  probe_before "$n" "$t" "$ids" || die "升前探测基线查询失败" 8
  if [ -n "$(probe_base)" ] && [ -s "$DIR/.before-missing" ]; then
    # 点名只开一步。保留原名单作收轮对账，只把本次整机通过的写进 wave，不加入自动排除和补升。
    if [ "$(kv "$DIR/round.env" KIND)" = manual ]; then
      missing="$(grep -xF -f "$DIR/.before-missing" <<<"$ids" | paste -sd, -)" || die "读不出升前缺样名单" 8
      ids="$(awk 'FILENAME == ARGV[1] { miss[$1]=1; next } !($1 in miss)' "$DIR/.before-missing" - <<<"$ids")" || die "读不出升前缺样名单" 8
    fi
    [ -n "$missing" ] && [ -n "$ids" ] || die "升前真连样本不足，每台至少一条成功且可测节点应全部通过" 8
  fi
  printf '%s\n' "$ids" >"$DIR/wave$n"
  recent $((t - 1800)) "$t" | awk -F '\t' '
    {
      id = $2; if ($1 >= at[id]) { at[id] = $1; run[id] = $4; mach[id] = (NF >= 8 ? $8 : "-") }
      if ($5 != "-") { u[id] += $5; nu[id]++ }
      if ($6 != "-") { k[id] += $6; nk[id]++ }
      if ($7 != "-") { x[id] += $7; nx[id]++ }
      seen[id] = 1
    }
    END { for (id in seen) printf "%s\t%s\t%s\t%s\t%s\t%s\n", id, run[id],
            (nu[id] ? u[id] / nu[id] : "-"), (nk[id] ? k[id] / nk[id] : "-"), (nx[id] ? x[id] / nx[id] : "-"), mach[id] }
  ' >"$DIR/base$n.tsv"
  kv_set "$DIR/round.env" "WAVE=$n" "WAVE${n}_AT=$t" "WAVE${n}_SENT=" "WAVE${n}_DONE=" GREEN=0 ${missing:+"UNVERIFIED=$missing"}
  [ ! -f "$DIR/gate.env" ] || kv_set "$DIR/gate.env" DUE_AT= GREEN=0
  echo "第 $n 步：$(printf '%s\n' "$ids" | wc -l) 台，基线 $points 个取样点"
}

cmd_wave_done() {
  local n="${1:-}"
  round_lock
  [ -f "$DIR/round.env" ] && [ "$(kv "$DIR/round.env" WAVE)" = "$n" ] || die "现在不是第 $n 步"
  kv_set "$DIR/round.env" "WAVE${n}_DONE=$(now)" GREEN=0
  [ ! -f "$DIR/gate.env" ] || kv_set "$DIR/gate.env" DUE_AT= GREEN=0
  echo "第 $n 步升完，健康闸开始判它们"
}

cmd_resume() {
  local id held ids
  for id in "$@"; do [[ "$id" =~ ^[0-9a-f-]{36}$ ]] || die "不是服务器 id：$id" 64; done
  round_lock
  [ -f "$DIR/round.env" ] || die "没有在进行的轮次"
  [ -z "$(kv "$DIR/round.env" CANCEL_WHY)" ] || die '主动收轮未完成，只能用 round-end 续做' 3
  [ -z "$(kv "$DIR/round.env" BAD_IDS)" ] || die "健康闸判坏（$(kv "$DIR/round.env" BAD_IDS)），不能 resume：跑 round-stop"
  # 失联的（HOLD_LOST）缺数据时影响用户的两项也会攒满：从自动豁免里扣掉，只认人当场点名的
  held="$(printf '%s\n' "$(kv "$DIR/round.env" HOLD_IDS)" | tr ',' '\n' | grep -vxF -f <(kv "$DIR/round.env" HOLD_LOST | tr ',' '\n' | grep . || echo x) | paste -sd, - || true)"
  ids="$( { printf '%s\n' "$held" | tr ',' '\n'; printf '%s\n' "$@"; kv "$DIR/round.env" EXEMPT | tr ',' '\n'; } | { grep -E '^[0-9a-f-]{36}$' || true; } | sort -u | paste -sd, -)"
  # 面板变更时碰上硬故障而暂停的（HOLD_PANEL）、单台失联而暂停的（HOLD_LOST）只解除，不进 EXEMPT：那不是影响用户的两项误判，之后照常判
  # 推进出岔子的暂停（HOLD_WHY：没下发、没升成、等不到结局、套接字连不上）同样只解除，下一分钟接着推进；这一步里
  # 涉及的那几台（HOLD_WAVE）记成这一步不再等（sent<n>.tsv 里补一行 skip），它们照样由健康闸判硬故障
  local w hw
  w="$(kv "$DIR/round.env" WAVE)"; hw="$(kv "$DIR/round.env" HOLD_WAVE)"
  if [ -n "$hw" ] && [ -f "$DIR/sent$w.tsv" ] && [ -z "$(kv "$DIR/round.env" "WAVE${w}_DONE")" ]; then
    printf '%s\n' "$hw" | tr ',' '\n' | awk 'NF { print $0 "\tskip" }' >>"$DIR/sent$w.tsv"
  fi
  if [ -n "$(kv "$DIR/round.env" PROBE_LOST)" ]; then
    # 只解除下发故障，不能把丢样或未恢复的真连写成正常。
    kv_set "$DIR/round.env" HOLD_WAVE= HOLD_WHY= STREAK_STALL=
    echo '真连仍在自动复查，恢复后自动继续；没有解除健康闸或豁免服务器'
    return 0
  fi
  kv_set "$DIR/round.env" HOLD_IDS= HOLD_SAMPLE= HOLD_PANEL= HOLD_LOST= HOLD_WAVE= HOLD_WHY= "EXEMPT=$ids" GREEN=0 STREAK_STALL=
  # 影响用户那两项的计数清零（硬故障的照留）
  if [ -f "$DIR/strikes.tsv" ]; then
    awk -F '\t' '$2 == "startup" || $2 == "lost"' "$DIR/strikes.tsv" >"$DIR/strikes.tsv.tmp"
    mv -f -- "$DIR/strikes.tsv.tmp" "$DIR/strikes.tsv"
  fi
  kv_set "$DIR/gate.env" VERDICT=ok HOLD= PROBLEMS= GREEN=0 DUE_AT=
  echo "已解除暂停；这一轮不再判这几台影响用户的两项：${ids:-（无）}"
}

# 定时器每分钟跑 tick（取样、健康闸、推进）。说明字段带着这一版的设定：旧版起的（跑 gate、50 秒超时，推进放不下）
# 换成这一版的。tick 自己调到这里（开轮）时不换：换要停掉正在跑的自己
GATE_DESC="pandora 节点取样、健康闸与放量推进（v3，110 秒）"
gate_timer_start() {
  [ -z "$SB" ] && [ -z "${IN_TICK:-}" ] || return 0
  if systemctl is-active --quiet "$GATE_UNIT.timer"; then
    [ "$(systemctl show -p Description --value "$GATE_UNIT.timer" 2>/dev/null)" != "$GATE_DESC" ] || return 0
    # 等正在跑的 tick 放下轮次锁（判与推进都在锁里）再停，不在下发中途打断它
    round_lock
    systemctl stop "$GATE_UNIT.timer" "$GATE_UNIT.service" 2>/dev/null || true
  fi
  systemctl reset-failed "$GATE_UNIT.timer" "$GATE_UNIT.service" 2>/dev/null || true
  systemd-run --unit="$GATE_UNIT" --quiet --description="$GATE_DESC" --on-calendar='*-*-* *:*:00' \
    --timer-property=AccuracySec=5s -p TimeoutStartSec=110s bash "$SELF" tick
  TIMER_RESTARTED=1
}

# installed_at：这一轮每台装好（那一步都升完）的时刻「id:epoch」，逗号分隔（核验从这里取观察期起点）
# 只记确认装好的：那一步升完（WAVE<n>_DONE）时 sent<n>.tsv 里最后一条还是 sent 的（没升成、被 resume 记成 skip 的不算）
installed_at() {
  local i d
  for i in 1 2 3 4; do
    d="$(kv "$DIR/round.env" "WAVE${i}_DONE")"
    [ -n "$d" ] && [ -f "$DIR/sent$i.tsv" ] || continue
    awk -F '\t' -v d="$d" '{ s[$1] = $2; if (!($1 in o)) o[$1] = ++n } END { for (i in o) k[o[i]] = i; for (j = 1; j <= n; j++) if (s[k[j]] == "sent") print k[j] ":" d }' "$DIR/sent$i.tsv"
  done | paste -sd, -
}

# round_outcome：收轮那一刻按四类登记这一轮的服务器（12-12 审查），打三列（Tab 分隔）：
#   还在新版「id:epoch」（epoch 是装好的时刻，第 10 列有就用它，没有的（没走完的那一步里升上的）用收轮时刻）、
#   退回了「id」（发过升级、现在不是这一轮的版本）、没升「id」（在名单里、一次都没发出去）。
# 「实际升了」就是第 10 列。读不出服务器列表时前两列写 ?（核验线程自己现读）
round_outcome() {
  local ids sent inst ver t
  ver="$(kv "$DIR/round.env" VERSION)" t="$(now)"
  ids="$(cat "$DIR/manual-ids" "$DIR"/wave[0-9] 2>/dev/null | grep -E "$UUID_RE" | awk '!seen[$0]++' || true)"
  sent="$(cat "$DIR"/sent[0-9].tsv 2>/dev/null | awk -F '\t' '$2 == "sent" { print $1 }' | awk '!seen[$0]++' || true)"
  inst="$(installed_at | tr ',' '\n')"
  if [ -x "$PANDORA" ] && fleet_servers 2>/dev/null; then
    awk -F '\t' -v v="$ver" -v t="$t" 'FILENAME == ARGV[1] { if ($1 != "") sent[$1] = 1; next }
      FILENAME == ARGV[2] { split($0, a, ":"); if (a[1] != "") at[a[1]] = a[2]; next }
      ($1 in sent) { if ($4 == v) { printf "%s%s:%s", (n++ ? "," : ""), $1, ($1 in at ? at[$1] : t) } else back[++m] = $1 }
      END { printf "\t"; for (i = 1; i <= m; i++) printf "%s%s", (i > 1 ? "," : ""), back[i] }' \
      <(printf '%s\n' "$sent") <(printf '%s\n' "$inst") "$DIR/.servers"
  else
    printf '?\t?'
  fi
  printf '\t%s\n' "$(printf '%s\n' "$ids" | grep -vxF -f <(printf '%s\nx\n' "$sent") | paste -sd, - || true)"
}

record_failure() {
  local serial round_id
  [ -z "$(kv "$DIR/round.env" FAILED_LOGGED)" ] || return 0
  serial="$(kv "$DIR/round.env" SERIAL)"; round_id="$(kv "$DIR/round.env" FAILURE_ID)"
  # 日志替换后、写回轮次前被打断，重试也能认出这一轮。
  if [ -z "$round_id" ]; then
    round_id="$(cat /proc/sys/kernel/random/uuid)"
    kv_set "$DIR/round.env" "FAILURE_ID=$round_id"
  fi
  if [ ! -f "$DIR/failed-serials" ] || ! awk -F '\t' -v id="$round_id" '$4 == id {seen=1} END {exit !seen}' "$DIR/failed-serials"; then
    { [ ! -f "$DIR/failed-serials" ] || cat "$DIR/failed-serials"; printf '%s\t%s\t%s\t%s\n' "$serial" "$(iso "$(now)")" "${1:-没写原因}" "$round_id"; } >"$DIR/failed-serials.tmp"
    mv -f -- "$DIR/failed-serials.tmp" "$DIR/failed-serials"
  fi
  kv_set "$DIR/round.env" FAILED_LOGGED=1
}

# 核对面板安装记录。把清单、签名和两架构摘要一起锁定，中断后不能误换另一份包。
cancel_package() {
  local d=$1 serial=$2 pending arch digest expected
  pending="$(manifest "$d")" || die '读不出候选包' 3
  expected="$(kv "$INSTALL_DIR/release.env" PANDORA_NODE_VERSION)"
  # 旧包只记面板版本，当时两者同版。
  [ -n "$expected" ] || expected="$(kv "$INSTALL_DIR/release.env" PANDORA_RELEASE_VERSION)"
  [ "${pending%%$'\t'*}" -gt "$serial" ] && [ "${pending#*$'\t'}" = "$expected" ] &&
    [ -s "$d/pdnd-manifest.json.sig" ] || die '候选包未更新、与安装记录不符或缺签名' 3
  for arch in amd64 arm64; do
    digest="$(kv "$INSTALL_DIR/release.env" "PANDORA_NATIVE_ARTIFACT_${arch^^}_SHA256")"
    [[ $digest =~ ^[a-f0-9]{64}$ ]] && printf '%s  %s\n' "$digest" "$d/pandora-native-linux-$arch" | sha256sum --status -c - || die "候选包 $arch 摘要不符" 3
  done
  (cd "$d" && sha256sum pdnd-manifest.json{,.sig} pandora-native-linux-{amd64,arm64}) | sha256sum | cut -c1-64
}

# 只取消已经完成一步且仍健康的自动轮。重试会复用版本和序号，开轮时刻也必须一致。
cmd_cancel() {
  local LC_ALL=C.UTF-8 why r="$DIR/round.env" g="$DIR/gate.env" wave at green t jobs outcome installed still
  local dist="$INSTALL_DIR/pdnd-dist" pending="$DIR/pending-dist" package=none intent live
  [[ $# == 4 && $1 =~ ^[A-Za-z0-9._+-]+$ && $2 =~ ^[1-9][0-9]*$ && $3 =~ ^[1-9][0-9]*$ && $4 =~ ^(T-[A-Za-z0-9-]+|-)$ ]] || die '轮次标识或线程不合规' 64
  IFS= read -r why && [[ $why =~ [^[:space:]] && $why != *[[:cntrl:]]* && ${#why} -le 200 ]] || die '要写明主动收轮原因' 64
  [ -d "$DIR" ] || die '没有在进行的轮次' 8
  round_lock
  [ "$(kv "$r" VERSION)" = "$1" ] && [ "$(kv "$r" SERIAL)" = "$2" ] && [ "$(kv "$r" STARTED)" = "$3" ] || die '轮次已变或已结束，重新核对 round-status' 8
  exec 9>"$LOCK"
  flock -n 9 || die '面板升级锁被占用，不收轮' 6
  # apply 可能先推了脚本、面板还没升级。旧面板建任务不拿共享锁，不能只靠查库。
  cmp -s "$SELF" "$PKG_ROUND" || die '轮次脚本与已装面板不一致，不收轮' 6
  exec 7<"$INSTALL_DIR"
  flock -n 7 || die '面板正在创建升级或退回任务，不收轮' 6
  [ ! -e "$MARKER" ] && [ ! -e "$FREEZE" ] && [ ! -e "$DIR/dist-invalid" ] || die '变更标记、冻结或换包异常，先复核' 6
  [ "$(kv "$r" KIND)" = auto ] && [ -s "$DIR/pause.env" ] || die '只允许结束已暂停放量的自动轮' 3
  [ ! -s "$DIR/revert.tsv" ] && [ ! -e "$DIR/sending" ] && ! held &&
    [ -z "$(kv "$r" CONFIRMED)$(kv "$r" HOLD_WAVE)$(kv "$r" PROBE_LOST)$(kv "$g" BAD)$(kv "$g" HOLD)$(kv "$g" AUTO_PROBE)" ] || die '存在未处理故障、下发或恢复任务' 3
  # 不按服务器汇总判断：一台服务器可有多个实例；本轮超时也可能迟到成功。
  jobs="$(psql_ro "SELECT /* cancel */ count(*) FROM server_instance_upgrades
    WHERE status IN ('sent','staged') OR (target_serial=$2 AND created_at >= to_timestamp($3) AND status='timed_out')")" || die '读不出在途任务' 3
  [ "$jobs" = 0 ] || die '还有在途或结局不明的任务' 3
  intent="$(kv "$r" CANCEL_WHY)"
  if [ -n "$intent" ]; then
    # 已作出决定，只续做换包和记账，不用重试时的原因或健康快照覆盖原决定。
    if [ ! -e "$dist" ] && [ "$(manifest "$dist.old")" = "$2"$'\t'"$1" ]; then mv -- "$dist.old" "$dist"; fi
    live="$(manifest)" || die '无法确认在用包' 8
    if [ "$live" != "$2"$'\t'"$1" ]; then
      package="$(cancel_package "$dist" "$2")"
      [ "$package" = "$(kv "$r" CANCEL_PACKAGE)" ] || die '在用包不是本次收轮的候选包' 8
      [ ! -e "$pending" ] || diff -qr "$pending" "$dist" >/dev/null || die '收轮期间候选包已变' 8
      rm -rf -- "$dist.old" "$pending"
    fi
  fi
  [ ! -e "$pending" ] || package="$(cancel_package "$pending" "$2")"
  if [ -n "$intent" ]; then
    [ "$package" = "$(kv "$r" CANCEL_PACKAGE)" ] || die '收轮期间候选包已变' 8
    finish_round failed "$intent" "$(kv "$r" CANCEL_OUTCOME)"
    return 0
  fi
  [ -z "$(kv "$r" FAILED_LOGGED)" ] || die '已经登记失败，不能主动结束' 3
  wave="$(kv "$r" WAVE)"; green="$(kv "$r" GREEN)"; at="$(kv "$g" AT)"; t="$(now)"
  [[ $wave =~ ^[1-4]$ && $(kv "$r" "WAVE${wave}_DONE") =~ ^[1-9][0-9]*$ && $(kv "$g" VERDICT) == ok &&
     $green =~ ^[1-9][0-9]*$ && $green -ge $STEP_GREEN && $(kv "$g" GREEN) == "$green" &&
     $at =~ ^[1-9][0-9]*$ && $at -le $t && $((t - at)) -lt 300 ]] || die '本步未完成或缺少近期连续健康记录' 3

  [ "$(manifest)" = "$2"$'\t'"$1" ] || die '在用包与锁定版本不符' 8
  # 已升记录按波次排列，面板返回的服务器顺序不一定相同。
  outcome="$(round_outcome)"
  installed="$(installed_at | tr ',' '\n' | sort)"
  still="$(tr ',' '\n' <<<"${outcome%%$'\t'*}" | sort)"
  [[ -n $installed && $still == "$installed" && $outcome == *$'\t\t'* ]] || die '无法确认本轮已升机器仍在新版' 3
  intent="主动结束（$4）：$why"
  kv_set "$r" "CANCEL_WHY=$intent" "CANCEL_OUTCOME=$outcome" "CANCEL_PACKAGE=$package"
  finish_round failed "$intent" "$outcome"
  echo "已主动结束 $1（序号 $2，开轮 $3），保留暂停和排除，未下发或退回"
}

cmd_end() {
  local how="${1:-}" why
  case "$how" in ok | failed) ;; *) die "end ok|failed [原因]" 64 ;; esac
  # 按字符截 300 个（cut -c 按字节截，会把中文截成半个字）
  why="$(export LC_ALL=C.UTF-8; w="$(printf '%s' "${2:-}" | tr -d '\n\t')"; printf '%s' "${w:0:300}")"
  round_lock
  [ -f "$DIR/round.env" ] || { echo "没有在进行的轮次"; return 0; }
  [ -z "$(kv "$DIR/round.env" CANCEL_WHY)" ] || die '主动收轮未完成，只能用 round-end 续做' 3
  # 失败先记（后面等锁超时、换包失败时轮次留着，之后被当成 ok 收掉也不漏），记过就在 round.env 标上 FAILED_LOGGED：
  # 同一轮再跑 end failed（等锁超时后重跑、两个 round-stop 撞车）不重复记。round.env 随收轮删掉，下一轮从头算
  if [ "$how" = failed ]; then record_failure "$why"; fi
  # 轮次期间面板升级带来的节点升级包现在换上：与 upgrade.sh 同一把锁，不和面板升级同时动 pdnd-dist
  exec 9>"$LOCK"
  # 推进（drive）收轮时不等：带 END_WAIT=0，面板升级占着锁就下一分钟再收
  if ! flock -w "${END_WAIT:-600}" 9; then
    kv_set "$DIR/gate.env" WAIT_PANEL=1 DUE_AT=
    die '收轮等待面板释放升级锁，节点包未切换；保留轮次，下次重新检查'
  fi
  finish_round "$how" "$why"
}

# 调用方持有轮次锁和升级锁。主动结束用锁内核实的快照，换包成功才记失败。
finish_round() {
  local how=$1 why=$2 outcome=${3:-} unverified
  if [ -e "$DIR/dist-invalid" ]; then
    echo "注意：面板升级换节点升级包时中途失败过，pending-dist 不可信，没换：用 deploy.sh install <面板现在的版本> 重装一次，pdnd-dist 才对得上面板" >&2
    rm -rf -- "$DIR/pending-dist" "$DIR/dist-invalid"
  elif [ -d "$DIR/pending-dist" ]; then
    rm -rf -- "$INSTALL_DIR/pdnd-dist.new" "$INSTALL_DIR/pdnd-dist.old"
    cp -a "$DIR/pending-dist" "$INSTALL_DIR/pdnd-dist.new"
    chmod 0755 "$INSTALL_DIR/pdnd-dist.new"
    find "$INSTALL_DIR/pdnd-dist.new" -mindepth 1 -maxdepth 1 -type f -exec chmod 0644 {} +
    [ -n "$SB" ] || chown -R root:root "$INSTALL_DIR/pdnd-dist.new"
    mv -- "$INSTALL_DIR/pdnd-dist" "$INSTALL_DIR/pdnd-dist.old"
    mv -- "$INSTALL_DIR/pdnd-dist.new" "$INSTALL_DIR/pdnd-dist" || { mv -- "$INSTALL_DIR/pdnd-dist.old" "$INSTALL_DIR/pdnd-dist"; die "换 pdnd-dist 失败"; }
    rm -rf -- "$INSTALL_DIR/pdnd-dist.old" "$DIR/pending-dist"
    echo "换上了轮次期间面板升级带来的节点升级包"
  fi
  # 记录：一轮一行（Tab 分隔，留最近 200 行）：收轮时刻 开轮时刻 auto|manual|catchup 版本 序号 ok|failed|unsent 线程 点名或升过的服务器（逗号分隔） 原因
  # 实际升了（装好的时刻 id:epoch，逗号分隔） 还在新版（id:epoch） 退回了（id） 没升（id）：后四列见 round_outcome。
  # prod-upgrade.sh 的 status、resume 读它（「继续上次没完成的」）
  if [ "$how" = failed ]; then record_failure "$why"; fi
  [ -n "$outcome" ] || outcome="$(round_outcome)"
  unverified="$(kv "$DIR/round.env" UNVERIFIED)"
  if [ "$how" = unsent ]; then unverified="$(kv "$DIR/round.env" HOLD_WAVE)"; fi
  if [ -n "$unverified" ] && [ "$(kv "$DIR/round.env" KIND)" = manual ] && [ "$how" = ok ]; then
    why="点名未全部完成，仅已下发的服务器通过检查${why:+；$why}"
  fi
  # 仅缺样时追加第 14 列，保留原有列号。
  [ -z "$unverified" ] || outcome+=$'\t'"$unverified"
  # 历史先完整写到临时文件。主动收轮在改名后、删轮前中断，重试保留原记录和时刻。
  local hist="$DIR/history.tsv" key
  key="$(kv "$DIR/round.env" STARTED)"$'\t'"$(kv "$DIR/round.env" VERSION)"$'\t'"$(kv "$DIR/round.env" SERIAL)"
  if { [ "$how" != unsent ] && [ -z "$(kv "$DIR/round.env" CANCEL_WHY)" ]; } || [ ! -s "$hist" ] || [ "$(tail -n 1 "$hist" | cut -f2,4,5)" != "$key" ]; then
    : >"$hist.tmp"
    [ ! -s "$hist" ] || tail -n 199 "$hist" >"$hist.tmp"
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$(now)" "$(kv "$DIR/round.env" STARTED)" "$(kv "$DIR/round.env" KIND | sed 's/^$/auto/')" \
      "$(kv "$DIR/round.env" VERSION)" "$(kv "$DIR/round.env" SERIAL)" "$how" "$(kv "$DIR/round.env" THREAD)" \
      "$(cat "$DIR/manual-ids" "$DIR"/wave[0-9] 2>/dev/null | grep -E "$UUID_RE" | awk '!seen[$0]++' | paste -sd, -)" \
      "$why$( n="$(kv "$DIR/round.env" NOTES)"; [ -z "$n" ] || printf '%s%s' "${why:+；}" "${n%; }")" \
      "$(installed_at)" "$outcome" >>"$hist.tmp"
    chmod 0644 "$hist.tmp"; mv -f -- "$hist.tmp" "$hist"
  fi
  # 升过的一轮收 ok：记下版本与时刻，healthcheck.sh 的心跳带上 round=<版本>（24 小时内），探测站推一次「收轮」叫人通知。
  # 只有全量计划授权同一份清单的后续补升。用轮次锁定的摘要，不能读刚换上的候选包。
  if [ "$how" = ok ] && [ "$(kv "$DIR/round.env" WAVE)" != 0 ] && { [ -z "$(kv "$DIR/round.env" KIND)" ] || [ "$(kv "$DIR/round.env" KIND)" = auto ]; }; then
    printf 'VERSION=%s\nSERIAL=%s\nENDED=%s\nMANIFEST_SHA=%s\n' "$(kv "$DIR/round.env" VERSION)" "$(kv "$DIR/round.env" SERIAL)" "$(now)" "$(kv "$DIR/round.env" MANIFEST_SHA)" >"$DIR/last.env.tmp"
    if [ "$(kv "$DIR/round.env" PACED)" = 1 ]; then
      printf 'PACED=1\nSLOTS=%s\n' "$(kv "$DIR/round.env" SLOTS)" >>"$DIR/last.env.tmp"
    fi
    chmod 0644 "$DIR/last.env.tmp"; mv -f -- "$DIR/last.env.tmp" "$DIR/last.env"
  fi
  rm -f -- "$DIR/round.env" "$DIR/gate.env" "$DIR/strikes.tsv" "$DIR/probe-names.tsv" "$DIR/probe.tsv" "$DIR"/probe-before[0-9]*.tsv "$DIR/manual-ids"
  rm -rf -- "$DIR/dist"
  echo "收轮：$how"
}

#--- 健康闸 ---
# 面板正在重启：pandora-serve 停着，或起来不到 RESTART_GRACE 秒（节点在重连）。只有这一段不判、不计数。
# 沙盒里看 .serve_started：内容是起来的时刻（epoch 秒），写 down 是停着，没有这个文件就是早起来了
panel_restarting() {
  local since
  if [ -n "$SB" ]; then
    [ -f "$DIR/.serve_started" ] || return 1
    since="$(cat "$DIR/.serve_started")"
    [ "$since" != down ] || return 0
  else
    systemctl is-active --quiet pandora-serve || return 0
    # 起来的时刻读不出（since=0）按「没在重启」照常判：当成重启的话健康闸一直 paused、轮次停住却不告警
    since="$(epoch_of "$(systemctl show -p ActiveEnterTimestamp --value pandora-serve 2>/dev/null)")"
  fi
  [ "$since" -gt 0 ] && [ $(( $(now) - since )) -lt "$RESTART_GRACE" ]
}
# 面板的变更还没完（变更标记 kind=panel 没到期：下载、备份、观察窗口、守护期）
panel_changing() { marker_live && [ "$(kv "$MARKER" kind)" = panel ]; }

# 合并两串逗号分隔的 id（去重、保序）
merge_ids() { printf '%s\n%s\n' "$1" "$2" | tr ',' '\n' | awk 'NF && !seen[$0]++' | paste -sd, -; }

# 上一版留下的进行中轮次（有 WAVE_DONE、没有 WAVE<n>_AT）：新判据读不懂，只取样不判，status 提示收掉
old_round() { [ -f "$DIR/round.env" ] && grep -q '^WAVE_DONE=' "$DIR/round.env" && ! grep -q '^WAVE[0-9]_AT=' "$DIR/round.env"; }

#--- 推进：面板机自己开轮、开步、下发、等结局、收轮（tick 判完健康闸后做一次）---
# 下发经本机运维套接字（pandora fleet），不用后台账号；判坏、暂停时什么都不推，等值班 round-stop 或 resume。
# 推进出岔子（没下发出去、没升成、等不到结局、版本没锁住）记成暂停（HOLD_WHY，相关的服务器进 HOLD_WAVE），心跳带 gate=hold 叫值班
PANDORA="$INSTALL_DIR/bin/pandora"
fleet() { "$PANDORA" fleet "$@"; }
# 判坏或暂停着（健康闸的、推进的）
held() { [ -n "$(kv "$DIR/round.env" BAD_IDS)$(kv "$DIR/round.env" HOLD_IDS)$(kv "$DIR/round.env" HOLD_SAMPLE)$(kv "$DIR/round.env" HOLD_PANEL)$(kv "$DIR/round.env" HOLD_LOST)$(kv "$DIR/round.env" HOLD_WHY)" ]; }
# 北京时间 08:00 到 22:40 才开轮、开新的一步（一步连等结局十几分钟，23:00 前要完）；判、等结局、收轮不看钟点
daytime() { local hm; hm="$(TZ=Asia/Shanghai date -d "@$(now)" +%H%M)"; [ "$((10#$hm))" -ge 800 ] && [ "$((10#$hm))" -lt 2240 ]; }
ferr() { head -c 300 "$DIR/.fleet.err" 2>/dev/null | tr '\n\t' '  '; }

record_hold() { # <原因> [服务器 id，逗号分隔]
  local why
  why="$(printf '%s' "$1" | tr -d '\n\t' | cut -c1-400)"
  kv_set "$DIR/round.env" "HOLD_WHY=推进暂停：$why" "HOLD_WAVE=$(merge_ids "$(kv "$DIR/round.env" HOLD_WAVE)" "${2:-}")" GREEN=0
  echo "推进：暂停：$why"
}

drive_hold() {
  record_hold "$@"
  bash "$SELF" unlease >/dev/null 2>&1 || true
}

# pandora fleet servers 的输出（12 列，见它的 --help）放进 $DIR/.servers；返回 fleet 的退出码（4：连不上套接字）
fleet_servers() {
  local rc=0
  fleet servers >"$DIR/.servers.tmp" 2>"$DIR/.fleet.err" || rc=$?
  [ "$rc" = 0 ] && mv -f -- "$DIR/.servers.tmp" "$DIR/.servers" || rm -f -- "$DIR/.servers.tmp"
  return "$rc"
}
names() { [ -f "$DIR/.servers" ] || : >"$DIR/.servers"; awk -F '\t' 'FILENAME == ARGV[1] { n[$1] = $2; next } { printf "%s%s", (k++ ? "、" : ""), ($1 in n ? n[$1] : substr($1, 1, 8)) }' "$DIR/.servers" -; }

# manifest [目录]：节点升级包（缺省面板发布包里的 pdnd-dist）的「序号 Tab 版本」
manifest() {
  local man="${1:-$INSTALL_DIR/pdnd-dist}/pdnd-manifest.json" serial version
  [ -f "$man" ] || return 1
  serial="$(grep -o '"serial"[[:space:]]*:[[:space:]]*[0-9]*' "$man" | grep -o '[0-9]*$' | head -n 1)"
  version="$(grep -o '"version"[[:space:]]*:[[:space:]]*"[^"]*"' "$man" | sed 's/.*"\([^"]*\)"$/\1/' | head -n 1)"
  [ -n "$serial" ] && [ -n "$version" ] && printf '%s\t%s\n' "$serial" "$version"
}

# candidates <版本>：在线、可升到这一版、有在跑节点的服务器 id（第 1 步从这里挑；开轮要至少有一台）
# 暂不升名单里的不算
candidates() { awk -F '\t' -v v="$1" '$3 == "online" && $7 == "available" && $8 == v && $5 + 0 > 0 { print $1 }' "$DIR/.servers" | skip_filter; }

#--- 轮次脚本随面板发布包走（审查第三批：开轮前的就绪条件）---
# 面板发布包带 deploy/node-round.sh 与它的来历 deploy/node-round.src（prod-ops push-tool.sh 的 .src 同一格式：
# 「检出 HEAD 的提交时间 提交号 文件 sha256」）。本脚本（工具目录里那份，来历 <本脚本>.src）比包里的旧就是没就绪：
# 不开轮（open_round 拒绝），tick 持锁把包里的换上来（同 push-tool 的上传锁，旧检出之后也盖不回去），下一分钟起用新的。
# 包里没有、来历读不出或与文件对不上（P4 之前的包、手动拷的）时不判，照旧开。
PKG_ROUND="$INSTALL_DIR/deploy/node-round.sh" PKG_ROUND_SRC="$INSTALL_DIR/deploy/node-round.src"
src_time() { # <来历文件> <它说的那个文件>：来历与文件对得上就打出提交时间
  local t c sh
  # 先判在不在：重定向失败的报错在 2>/dev/null 生效之前就打出来了（健康闸重放把 stderr 当误报）
  [ -f "$1" ] && read -r t c sh <"$1" || return 1
  [[ "$t" =~ ^[0-9]+$ ]] && [ "$t" -gt 0 ] && [ -f "$2" ] && [ "$(sha256sum "$2" | cut -c1-64)" = "$sh" ] && printf '%s\n' "$t"
}
script_stale() { # 本脚本比面板包里的旧（返回 0）
  local pt mt
  pt="$(src_time "$PKG_ROUND_SRC" "$PKG_ROUND")" || return 1
  [ "$(sha256sum "$SELF" | cut -c1-64)" != "$(sha256sum "$PKG_ROUND" | cut -c1-64)" ] || return 1
  mt="$(src_time "$SELF.src" "$SELF")" || return 0
  [ "$mt" -lt "$pt" ]
}
# script_sync：换上包里的（只在工具目录里换：测试与运维手里的检出不动）。持轮次锁时调
script_sync() {
  local tool="$SB/var/lib/pandora-upgrade/tool"
  [ "$(dirname "$SELF")" = "$(cd "$tool" 2>/dev/null && pwd -P)" ] || return 1
  (
    exec 8>"$tool/.push.lock"
    flock -w 30 8 || exit 1
    script_stale || exit 0
    install -m 0700 "$PKG_ROUND" "$tool/.node-round.sh.new" && mv -f -- "$tool/.node-round.sh.new" "$SELF" \
      && cp -- "$PKG_ROUND_SRC" "$SELF.src.tmp" && mv -f -- "$SELF.src.tmp" "$SELF.src"
  )
}

# 北京时间 08:00 和 20:00 起，每 15 分钟一组。只按服务器分组，与发布版本无关。
# 旧目标还没发过的机器沿用原时间，错过时段的上线即补。这里只算时间，不授予下发权限。
paced_slots() {
  local last="$DIR/last.env" prior='' slots=''
  if [ "$(kv "$last" PACED)" = 1 ]; then
    prior=$(attempted "$(kv "$last" SERIAL)") || return 1
    slots=$(kv "$last" SLOTS) || return 1
  fi
  awk -F '\t' -v t="$(kv "$DIR/round.env" STARTED)" -v prev="$slots" -v sent="$prior" '
    BEGIN {
      n=split(prev,a,","); for(i=1;i<=n;i++) {split(a[i],p,":"); due[p[1]]=p[2]}
      n=split(sent,a,"\n"); for(i=1;i<=n;i++) delete due[a[i]]
    }
    $7!="up_to_date" {
      at=due[$1]
      if (!at) {
        bucket=(index("0123456789abcdef",substr($1,length($1)))-1)%8
        at=t-t%43200+bucket*900
        if(at<t) at+=43200
      }
      printf "%s%s:%.0f", (k++ ? "," : ""), $1, at
    }' "$DIR/.servers"
}

paced_due() {
  awk -v slots="$1" -v t="$(now)" 'BEGIN {
    n=split(slots,a,","); for(i=1;i<=n;i++) {split(a[i],p,":"); due[p[1]]=p[2]}
  } due[$1]+0<=t'
}

# 跟随只授权新试点。序号只前进，同序号换包、回滚、撤回和失败过的包都不能借此重试。
# 若开轮后尚未发出试点就无人可升，允许同一份清单等节点恢复后再试。
maybe_follow() {
  local policy="$DIR/follow.env" serial version sha floor out rc=0 ids
  [ -f "$policy" ] && [ -x "$PANDORA" ] && daytime && [ ! -f "$DIR/pause.env" ] &&
    [ ! -f "$FREEZE" ] && [ ! -e "$DIR/dist-invalid" ] && [ ! -d "$DIR/pending-dist" ] || return 0
  floor=$(kv "$policy" SERIAL) || return 0
  IFS=$'\t' read -r serial version < <(manifest) || return 0
  [[ $floor =~ ^[1-9][0-9]{0,17}$ && $serial =~ ^[1-9][0-9]{0,17}$ && $version =~ ^[A-Za-z0-9._-]+$ ]] || return 0
  (( serial >= floor )) && ! withdrawn "$version" || return 0
  sha=$(sha256sum "$INSTALL_DIR/pdnd-dist/pdnd-manifest.json" | cut -c1-64) || return 0
  if (( serial == floor )); then
    [ "$sha" = "$(kv "$policy" MANIFEST_SHA)" ] && [ "$(kv "$DIR/idle.env" SERIAL)" = "$serial" ] || return 0
  fi
  [ ! -f "$DIR/failed-serials" ] || awk -F '\t' -v s="$serial" '$1==s {exit 1}' "$DIR/failed-serials" || return 0
  fleet_servers || return 0
  ids=$(candidates "$version") && [ -n "$ids" ] || return 0
  out=$(OPT_FOLLOW=1 OPT_PACED=1 open_round auto auto '' "$version" "$serial" "$sha" 2>&1) || rc=$?
  [ "$rc" = 6 ] || echo "推进：$out"
}

maybe_catchup() {
  [ -x "$PANDORA" ] && daytime && [ ! -f "$DIR/pause.env" ] || return 0
  local last="$DIR/last.env" serial version sha
  sha="$(kv "$last" MANIFEST_SHA)"
  [[ $sha =~ ^[a-f0-9]{64}$ ]] || return 0
  serial="$(kv "$last" SERIAL)"; version="$(kv "$last" VERSION)"
  [ ! -f "$DIR/follow.env" ] || [ "$(kv "$DIR/follow.env" SERIAL)" = "$serial" ] || return 0
  [ "$(manifest)" = "$serial"$'\t'"$version" ] && [ "$(sha256sum "$INSTALL_DIR/pdnd-dist/pdnd-manifest.json" | cut -c1-64)" = "$sha" ] || return 0
  [ ! -f "$DIR/failed-serials" ] || ! awk -F '\t' -v s="$serial" '$1 == s { f = 1 } END { exit !f }' "$DIR/failed-serials" || return 0
  catchup_start "$version" "$serial" "$sha"
}

# attempted <序号>：这个序号的各轮里发过升级的服务器（history.tsv：第 8 列名单减去第 13 列「没升」；没有第 13 列的旧记录
# 整个名单都算发过，不重试）。发过的不论结局都不自动补：没升成的由值班处理，退回的不再升
attempted() {
  [ -f "$DIR/history.tsv" ] || return 0
  awk -F '\t' -v s="$1" '$5 == s {
    split("", nu); m = split($13, b, ","); for (i = 1; i <= m; i++) nu[b[i]] = 1
    n = split($8, a, ","); for (i = 1; i <= n; i++) if (a[i] != "" && !(a[i] in nu)) print a[i] }' "$DIR/history.tsv" | sort -u
}

# 同一服务器可能只有一个实例先排空。只有已发实例仍全部运行目标包，才允许 fleet 再选未发实例。
split_ready() {
  local ids serial=$1 version=$2
  ids=$(grep -E "$UUID_RE" | sed "s/.*/'&'/" | paste -sd, -) || return 1
  [[ -n $ids && $serial =~ ^[0-9]+$ && $version =~ ^[A-Za-z0-9._+-]+$ ]] || return 1
  psql_ro "SELECT /* split ready */ i.server_id, unnest(array_agg(i.id) FILTER (WHERE u.id IS NULL)) FROM server_instances i
    LEFT JOIN server_instance_upgrades u ON u.instance_id=i.id AND u.target_serial=$serial
    WHERE i.server_id IN ($ids)
    GROUP BY i.server_id HAVING count(u.id)>0 AND bool_or(u.id IS NULL)
      AND bool_and(u.id IS NULL OR coalesce(u.kind='upgrade' AND u.status='succeeded'
        AND u.target_version='$version' AND i.agent_version=u.target_version
        AND i.binary_sha256=u.target_sha256,false))"
}

# catchup_start <版本> <序号> <清单摘要>：这个序号的轮次收过之后，在线、可升、不在暂不升名单里、这个序号还没发过的服务器（自动放开的、
# 收轮以后才上线的）开一次补升；没有就等下一分钟。catchup-ids 只留着给 status 看，已是这一版的移出
catchup_start() {
  local ids rc=0 out
  fleet_servers || return 0
  local eligible prior extra=
  eligible=$(candidates "$1") || return 0
  if [ "$(kv "$DIR/last.env" PACED)" = 1 ]; then
    eligible=$(paced_due "$(kv "$DIR/last.env" SLOTS)" <<<"$eligible") || return 0
  fi
  prior=$(attempted "$2") || return 0
  ids=$(grep -vxF -f <(echo "$prior") <<<"$eligible" || true)
  # --instance 对整批生效，错峰实例不能和首次下发的服务器混在一批。
  if [ -z "$ids" ] && [ -n "$eligible" ]; then
    extra=$(split_ready "$2" "$1" <<<"$eligible") || return 0
    ids=$(cut -f1 <<<"$extra" | sort -u) || return 0
  fi
  # 已经是这一版的不用补
  if [ -s "$DIR/catchup-ids" ]; then
    awk -F '\t' -v v="$1" '$4 == v { print $1 }' "$DIR/.servers" >"$DIR/.uptodate"
    grep -vxF -f <(cat "$DIR/.uptodate"; echo x) "$DIR/catchup-ids" >"$DIR/catchup-ids.tmp" || true
    mv -f -- "$DIR/catchup-ids.tmp" "$DIR/catchup-ids"
  fi
  [ -n "$ids" ] || return 0
  out="$(SPLIT_TARGETS="$extra" MANUAL_IDS="$ids" open_round auto catchup "" "$1" "$2" "$3" 2>&1)" || rc=$?
  if [ "$rc" = 0 ] && [ -f "$DIR/catchup-ids" ]; then
    grep -vxF -f <(printf '%s\n' "$ids") "$DIR/catchup-ids" >"$DIR/catchup-ids.tmp" || true
    mv -f -- "$DIR/catchup-ids.tmp" "$DIR/catchup-ids"
  fi
  [ "$rc" = 6 ] || echo "推进：${out:-补升开轮退出码 $rc}"
}

# 第 1 步的一台：固定试点（$DIR/pilot-ids，一行一个服务器 id，按顺序取第一台能升的；node-upgrade.sh 照运维项目的 NODE_PILOT_IDS 写）；没有就挑覆盖
# 「协议、架构」最多的（同样多挑用户少的），在线用户不超过全部的 10%
pick_first() { # <版本>
  psql_ro "SELECT s.id, coalesce(s.architecture, '-'),
  coalesce((SELECT string_agg(DISTINCT n.node_type, ',') FROM nodes n
            WHERE n.server_id = s.id AND n.deleted_at IS NULL AND n.serving_status = 'active' AND n.node_type IS NOT NULL), '-'),
  (SELECT count(DISTINCT a.subscription_id) FROM node_alive_ips a JOIN nodes n ON n.id = a.node_id
     WHERE n.server_id = s.id AND a.last_seen_at > now() - interval '5 minutes')
FROM servers s WHERE s.deleted_at IS NULL AND s.status = 'ready' /* coverage */" >"$DIR/.coverage" || return 1
  candidates "$1" | awk -F '\t' -v pilots="$(grep -E '^[0-9a-f-]{36}$' "$DIR/pilot-ids" 2>/dev/null | paste -sd' ' -)" -v cov="$DIR/.coverage" '
    BEGIN {
      while ((getline l < cov) > 0) { split(l, a, "\t"); arch[a[1]] = a[2]; types[a[1]] = a[3]; users[a[1]] = a[4] + 0; total += a[4] }
      np = split(pilots, P, /[ ,]+/)
    }
    { cand[$1] = 1; order[++m] = $1 }
    END {
      for (i = 1; i <= np; i++) if (P[i] in cand) { print P[i]; exit }
      for (j = 1; j <= m; j++) {
        id = order[j]; u = users[id] + 0
        if (u > total * 0.1) continue
        g = (types[id] == "" || types[id] == "-" ? 0 : split(types[id], t, ",")) + (arch[id] == "" || arch[id] == "-" ? 0 : 1)
        if (best == "" || g > bg || (g == bg && u < bu)) { best = id; bg = g; bu = u }
      }
      if (best != "") print best
    }'
}

# drive_send <n>：第 n 步还没下发的发出去，一次至多 SEND_BATCH 台，还有没发的返回 3。sent<n>.tsv 一行一台「id Tab sent|skip|no:<原因码>」，后写的算数。
# 连不上套接字、还有没发出去的返回 3：这一分钟不看结局（已发的都成功不等于这一步升完）
drive_send() {
  local n=$1 todo rc out ids=() refused kind follow=${2:-} targets= flags=()
  kind="$(kv "$DIR/round.env" KIND)"
  # 请求发出后进程退出，回执可能没落盘。按这一批的名单和目标对账，已有任务只等结局。
  if [ -s "$DIR/sending" ]; then
    fleet_servers || return 3
    awk -F '\t' -v v="$(kv "$DIR/round.env" VERSION)" '
      FILENAME == ARGV[1] {pending[$1]=1; next}
      FILENAME == ARGV[2] {delete pending[$1]; next}
      ($1 in pending) && $11 == v && $9 != "-" {print $1 "\tsent"}
    ' "$DIR/sending" "$DIR/sent$n.tsv" "$DIR/.servers" >>"$DIR/sent$n.tsv"
    rm -f -- "$DIR/sending"
  fi
  # 每一批下发前再看一次（点名升级照名单发，不看这两样）：开轮后进了暂不升名单的记成这一步不发（skip）；「节点先不动」时
  # 补升整个不发，自动的轮次把这一步还没发的记成不发（已发的照等结局、照判，留下的由之后的步升）
  if [ "$kind" != manual ]; then
    skip_ids | grep -xF -f "$DIR/wave$n" | awk -F '\t' 'FILENAME == ARGV[1] { d[$1] = 1; next } !($1 in d) { print $1 "\tskip" }' "$DIR/sent$n.tsv" - >>"$DIR/sent$n.tsv" || true
    if [ -f "$DIR/pause.env" ]; then
      [ "$kind" != catchup ] || { echo "推进：节点先不动，补升不发"; return 3; }
      awk -F '\t' 'FILENAME == ARGV[1] { d[$1] = 1; next } !($1 in d) { print $1 "\tskip" }' "$DIR/sent$n.tsv" "$DIR/wave$n" >>"$DIR/sent$n.tsv"
      echo "推进：节点先不动，第 $n 步还没发的不发了"
    fi
  fi
  # 冻结中不补发这一步还没发出去的（已发的照等结局）：返回 3，这一分钟不看结局
  if [ -f "$FREEZE" ] && [ -n "$(awk -F '\t' 'FILENAME == ARGV[1] { d[$1] = 1; next } !($1 in d)' "$DIR/sent$n.tsv" "$DIR/wave$n")" ]; then
    echo "推进：冻结中，第 $n 步还没发出去的先不发"; return 3
  fi
  todo="$(awk -F '\t' 'FILENAME == ARGV[1] { d[$1] = 1; next } !($1 in d)' "$DIR/sent$n.tsv" "$DIR/wave$n")"
  if [ -n "$follow" ]; then
    [ "$kind" = catchup ] && [ ! -f "$FREEZE" ] && daytime || return 3
    targets=$follow
    todo=$(cut -f1 <<<"$follow" | sort -u | skip_filter) || return 3
  elif [ "$kind" = catchup ] && [ -n "$todo" ] && [ "$(kv "$DIR/round.env" SPLIT)" = 1 ]; then
    targets=$(cat "$DIR/split.tsv") || return 3
    [ -n "$targets" ] || return 3
  fi
  if [ -n "$todo" ]; then
    if withdrawn "$(kv "$DIR/round.env" VERSION)"; then drive_hold '当前版本已撤回，停止下发'; return 3; fi
    # 一分钟至多发 SEND_BATCH 台，剩下的下一分钟接着发（12-12 一次发 36 台后面板被内存上限杀掉、34 台没升成）；
    # 中间健康闸判坏或暂停时 cmd_drive 不再进来，后面的就不发了。接着发之前：已发的有明确没升成的就暂停、不再往下发；
    # 重新拿（续期）变更标记，面板的升级或回滚正占着就下一分钟再发（标记会在暂停、冻结、值班 resume 时放掉或到期）
    if grep -q $'\tsent$' "$DIR/sent$n.tsv"; then
      rc=0; fleet_servers || rc=$?
      # 连不上套接字（面板正在重启）：下一分钟再看，面板一直起不来由心跳的面板健康告警
      if [ "$rc" != 0 ]; then
        [ "$rc" = 4 ] || drive_hold "第 $n 步接着发之前读不出服务器列表（pandora fleet servers 退出码 $rc：$(ferr)）"
        return 3
      fi
      ! hold_bad "$n" || return 0
    fi
    local mcur mmax t0
    mcur="$(cat "$SERVE_CGROUP/memory.current" 2>/dev/null || true)" mmax="$(cat "$SERVE_CGROUP/memory.max" 2>/dev/null || true)"
    if [[ "$mcur" =~ ^[0-9]+$ && "$mmax" =~ ^[0-9]+$ ]] && [ "$mmax" -gt 0 ] && [ $((mcur * 100)) -ge $((mmax * SEND_MEM_PCT)) ]; then
      t0="$(now)"
      if [ $((t0 - $(streak MEM "$t0"))) -ge "$SEND_MEM_WAIT" ]; then
        drive_hold "第 $n 步 $((SEND_MEM_WAIT / 60)) 分钟没发出去：面板 serve 内存一直在上限的 ${SEND_MEM_PCT}% 以上（$((mcur >> 20))M/$((mmax >> 20))M）"
      else
        echo "推进：面板 serve 内存 $((mcur >> 20))M/$((mmax >> 20))M，到了 ${SEND_MEM_PCT}%，第 $n 步这一分钟先不发"
      fi
      return 3
    fi
    streak_clear MEM
    # 名单可能来自上一分钟。发每批前重读心跳，忙的留到下一拍。
    if [ "$kind" != manual ]; then
      fleet_servers || return 3
      todo=$(awk -F '\t' 'FILENAME==ARGV[1] {if ($7=="deferred" || $7=="draining") busy[$1]=1; next} !($1 in busy)' "$DIR/.servers" - <<<"$todo") || return 3
      [ -n "$todo" ] || return 3
    fi
    mapfile -t ids < <(printf '%s\n' "$todo" | head -n "$SEND_BATCH")
    if [ -n "$targets" ]; then
      local ready server instance allowed=()
      ready=$(printf '%s\n' "${ids[@]}" | split_ready "$(kv "$DIR/round.env" SERIAL)" "$(kv "$DIR/round.env" VERSION)") || return 3
      while IFS=$'\t' read -r server instance; do
        [[ $instance =~ $UUID_RE ]] || continue
        grep -Fxq "$server"$'\t'"$instance" <<<"$targets" || continue
        flags+=(--instance "$instance")
        allowed+=("$server")
      done <<<"$ready"
      [ "${#flags[@]}" -gt 0 ] || return 3
      mapfile -t ids < <(printf '%s\n' "${allowed[@]}" | sort -u)
    fi
    # 变更标记只在下发这几秒拿着（5 分钟到期兜底：进程在中途没了也不会久挡面板）；发完马上放，等结局时不挡面板升级。
    # pdnd-dist 由轮次锁定（包锁），面板中途升级换不了这一轮在发的包
    rc=0; bash "$SELF" lease node-wave 5 "$(kv "$DIR/round.env" VERSION)" "$(kv "$DIR/round.env" THREAD)" >/dev/null 2>"$DIR/.fleet.err" || rc=$?
    if [ "$rc" = 6 ]; then echo "推进：第 $n 步这一分钟不接着发（$(ferr)）"; return 3; fi
    [ "$rc" = 0 ] || { drive_hold "拿不到变更标记（node-round.sh lease 退出码 $rc：$(ferr)）"; return 0; }
    printf '%s\n' "${ids[@]}" >"$DIR/sending.tmp" && mv -f -- "$DIR/sending.tmp" "$DIR/sending" || { cmd_unlease; return 3; }
    rc=0; out="$(fleet upgrade "${ids[@]}" "${flags[@]}" 2>"$DIR/.fleet.err")" || rc=$?
    cmd_unlease
    if [ "$rc" = 4 ]; then
      rm -f -- "$DIR/sending"
      # 面板没在跑或正在重启：下一分钟再发，连着 5 分钟发不出去才暂停
      t0="$(now)"
      [ $((t0 - $(streak SOCK "$t0"))) -lt "$SEND_WAIT" ] \
        || drive_hold "第 $n 步 5 分钟没发出去：连不上面板的本机运维套接字（$(ferr)）"
      return 3
    fi
    streak_clear SOCK
    [ "$rc" = 0 ] || { drive_hold "第 $n 步下发失败（pandora fleet upgrade 退出码 $rc：$(ferr)）"; return 0; }
    if [ -n "$follow" ]; then
      # 保留第一次的 sent。新实例在复查和发出之间离线也不能抹去已安装的实例。
      if grep -q $'\tsent\t' <<<"$out"; then kv_set "$DIR/round.env" "WAVE${n}_SENT=$(now)"; fi
      rm -f -- "$DIR/sending"
      return 0
    fi
    printf '%s\n' "$out" | awk -F '\t' 'NF >= 2 && $1 ~ /^[0-9a-f-]{36}$/ {
      print $1 "\t" ($2 == "sent" ? "sent" : ($2 == "up_to_date" || $2 == "serial_not_newer" ? "skip" : "no:" $2)) }' >>"$DIR/sent$n.tsv"
    kv_set "$DIR/round.env" "WAVE${n}_SENT=$(now)"
    rm -f -- "$DIR/sending"
    # 面板的回应里没有这几台：不再重发（重发会碰上它们已在途的任务），交值班
    awk -F '\t' 'FILENAME == ARGV[1] { d[$1] = 1; next } !($1 in d)' "$DIR/sent$n.tsv" <(printf '%s\n' "${ids[@]}") | grep -q . \
      && { drive_hold "第 $n 步：面板的回应里少了几台（$(awk -F '\t' 'FILENAME == ARGV[1] { d[$1] = 1; next } !($1 in d)' "$DIR/sent$n.tsv" <(printf '%s\n' "${ids[@]}") | names)）"; return 0; }
  fi
  refused="$(awk -F '\t' '{ s[$1] = $2 } END { for (i in s) if (s[i] ~ /^no:/) print i "\t" substr(s[i], 4) }' "$DIR/sent$n.tsv")"
  # 单台被拒（没连着、没就绪、有一次没结束等）：自动排除这一台、这一步不再等它，恢复后补升；发布包级的原因（每台都会被拒）
  # 与点名升级照旧暂停交值班。排除超过上限也暂停（skip_auto）
  if [ -n "$refused" ]; then
    local id code
    if [ "$kind" = manual ] || awk -F '\t' '$2 ~ /^(manifest_missing|signature_missing|manifest_invalid|binary_mismatch)$/ { f = 1 } END { exit !f }' <<<"$refused"; then
      drive_hold "第 $n 步有 $(printf '%s\n' "$refused" | wc -l) 台没下发（$(printf '%s\n' "$refused" | awk -F '\t' '{ printf "%s%s %s", (k++ ? "、" : ""), substr($1, 1, 8), $2 }')）" \
        "$(printf '%s\n' "$refused" | cut -f1 | paste -sd, -)"
    else
      while IFS=$'\t' read -r id code; do
        skip_auto "$id" "下发被拒：$code" || return 0
        printf '%s\tskip\n' "$id" >>"$DIR/sent$n.tsv"
      done <<<"$refused"
    fi
  fi
  # 这一步还有没发的：这一分钟不看结局
  if [ -n "$(awk -F '\t' 'FILENAME == ARGV[1] { d[$1] = 1; next } !($1 in d)' "$DIR/sent$n.tsv" "$DIR/wave$n")" ]; then
    echo "推进：第 $n 步已发 $(cut -f1 "$DIR/sent$n.tsv" | sort -u | wc -l)/$(grep -c . "$DIR/wave$n") 台，下一分钟接着发"; return 3
  fi
  return 0
}

# sent_at <n>：第 n 步最后一批发出的时刻，还没发过就是开步时刻（发不出去、等结局的时限都从这里算）
# streak <键> <epoch>：某个情况连续出现的起点（round.env 的 STREAK_<键>，上一次见到超过 2 分钟算中断、从这次重算）；
# streak_clear <键>：情况没了。冻结、暂停、夜里这些不跑到那一步的分钟会让它中断，不会把「隔了很久的两次」算成连续
streak() {
  local s l
  s="$(kv "$DIR/round.env" "STREAK_$1")"; l="$(kv "$DIR/round.env" "STREAK_${1}_SEEN")"
  { [ -n "$s" ] && [ -n "$l" ] && [ $(($2 - l)) -le 120 ]; } || s=$2
  kv_set "$DIR/round.env" "STREAK_$1=$s" "STREAK_${1}_SEEN=$2"
  printf '%s\n' "$s"
}
streak_clear() { [ -z "$(kv "$DIR/round.env" "STREAK_$1")" ] || kv_set "$DIR/round.env" "STREAK_$1=" "STREAK_${1}_SEEN="; }
sent_at() { local t; t="$(kv "$DIR/round.env" "WAVE${1}_SENT")"; printf '%s\n' "${t:-$(kv "$DIR/round.env" "WAVE${1}_AT")}"; }

# fleet 列表包含历史结局。验收要求本步有升级任务，各实例都确认装上目标摘要。
wave_jobs() {
  local at serial version ids
  at="$(kv "$DIR/round.env" "WAVE${1}_AT")"; serial="$(kv "$DIR/round.env" SERIAL)"; version="$(kv "$DIR/round.env" VERSION)"
  [[ "$at" =~ ^[0-9]+$ && "$serial" =~ ^[0-9]+$ && "$version" =~ ^[a-zA-Z0-9._+-]+$ ]] || return 1
  ids="$(grep -E "$UUID_RE" "$DIR/wave$1" | sed "s/.*/'&'/" | paste -sd, -)"
  [ -n "$ids" ] || return 1
  psql_ro "SELECT /* wave jobs */ u.server_id FROM server_instance_upgrades u
    LEFT JOIN server_instances i ON i.server_id=u.server_id AND i.id=u.instance_id
    WHERE u.server_id IN ($ids) AND u.created_at >= to_timestamp($at)
    GROUP BY u.server_id HAVING bool_and(coalesce(u.kind='upgrade' AND u.status='succeeded'
      AND u.target_version='$version' AND u.target_serial=$serial AND i.agent_version=u.target_version
      AND i.binary_sha256=u.target_sha256,false))"
}

# 补升只核本步实际下发的实例。主实例还在排空时，副实例的成功不能代替主实例的任务。
wave_res() {
  awk -F '\t' -v v="$(kv "$DIR/round.env" VERSION)" -v kind="$(kv "$DIR/round.env" KIND)" '
    FILENAME == ARGV[1] { st[$1] = $2; next }
    FILENAME == ARGV[2] { verified[$1] = 1; next }
    ($1 in st) { seen[$1] = 1; s = st[$1]
      if (s == "skip" || s ~ /^no:/) next
      if ($11 != v) print "pending\t" $1
      else if (kind == "catchup" && $9 == "succeeded" && verified[$1] && $8 == v && ($7 == "available" || $7 == "draining" || $7 == "deferred")) print $7 "\t" $1
      else if ($9 == "succeeded" && verified[$1] && $4 == v) print "ok\t" $1
      else if ($9 == "failed" || $9 == "rolled_back" || $9 == "timed_out") print "bad\t" $1 "\t" $9 ($10 == "-" ? "" : " " $10)
      else print "pending\t" $1 }
    END { for (i in st) if (st[i] == "sent" && !(i in seen)) print "bad\t" i "\t不在服务器列表里" }' "$DIR/sent$1.tsv" <(wave_jobs "$1") "$DIR/.servers"
}

# hold_bad <n> [wave_res 的输出]：已发的有没升成的就暂停（那几台进 HOLD_WAVE）、返回 0；没有返回 1
hold_bad() {
  local bad
  bad="$(printf '%s\n' "${2-$(wave_res "$1")}" | awk -F '\t' '$1 == "bad"')"
  [ -n "$bad" ] || return 1
  drive_hold "第 $1 步有 $(printf '%s\n' "$bad" | wc -l) 台没升成（$(printf '%s\n' "$bad" | cut -f2 | names)：$(printf '%s\n' "$bad" | cut -f3 | paste -sd'、' -)）" \
    "$(printf '%s\n' "$bad" | cut -f2 | paste -sd, -)"
}

# drive_wait <n>：等第 n 步发出去的每台的结局（servers 的最近一次升级）。都成功就记升完；有没成的、等太久的暂停。
# 自动的轮次这一步一台都没发出去（都被排除或已是最新）：退回上一步，下一分钟重挑（试点那一步不能空着过去）；
# 点名升级与补升照名单，没发出去的就当这一步升完，检查两次后收轮
drive_wait() {
  local n=$1 res pending
  if [ "$(kv "$DIR/round.env" KIND)" != manual ] && [ "$(kv "$DIR/round.env" KIND)" != catchup ] && ! awk -F '\t' '{ s[$1] = $2 } END { for (i in s) if (s[i] == "sent") f = 1; exit !f }' "$DIR/sent$n.tsv"; then
    rm -f -- "$DIR/wave$n" "$DIR/sent$n.tsv" "$DIR/base$n.tsv" "$DIR/probe-before$n.tsv"
    kv_set "$DIR/round.env" "WAVE=$((n - 1))" "WAVE${n}_AT=" "WAVE${n}_SENT=" "WAVE${n}_DONE="
    echo "推进：第 $n 步一台都没发出去，下一分钟重挑"
    return 0
  fi
  res="$(wave_res "$n")"
  ! hold_bad "$n" "$res" || return 0
  if grep -q '^available' <<<"$res"; then
    local follow
    follow=$(awk -F '\t' '$1 == "available" {print $2}' <<<"$res" | skip_filter) || return 0
    if [ -n "$follow" ]; then
      [ "$(sent_at "$n")" != "$(now)" ] || return 0
      follow=$(split_ready "$(kv "$DIR/round.env" SERIAL)" "$(kv "$DIR/round.env" VERSION)" <<<"$follow") || return 0
      if [ -n "$follow" ]; then drive_send "$n" "$follow" || true; return 0; fi
    fi
  fi
  # 给下一拍心跳一个预检窗口。仍在排空的实例等后续补升，不占住整轮。
  if grep -q '^draining' <<<"$res" && [ $(( $(now) - $(sent_at "$n") )) -lt "$PREFLIGHT_WAIT" ]; then return 0; fi
  pending="$(printf '%s\n' "$res" | awk -F '\t' '$1 == "pending" { print $2 }')"
  if [ -n "$pending" ]; then
    [ $(( $(now) - $(sent_at "$n") )) -lt "$OUTCOME_WAIT" ] \
      || drive_hold "第 $n 步等了 $((OUTCOME_WAIT / 60)) 分钟，还有 $(printf '%s\n' "$pending" | wc -l) 台没有结局（$(printf '%s\n' "$pending" | names)）" \
        "$(printf '%s\n' "$pending" | paste -sd, -)"
    return 0
  fi
  ( cmd_wave_done "$n" ) || return 0
  # 上一版脚本开的一步拿着 25 分钟的标记等结局：升完就放（只删 node-wave）
  cmd_unlease
}

# drive_wave <n> <id 文件>：记这一步与基线、下发。变更标记只在 drive_send 调 fleet upgrade 时拿
drive_wave() {
  local n=$1 rc=0 f=$2 down kind
  kind="$(kv "$DIR/round.env" KIND)"
  # 自动的轮次与补升下发前看可达性：最近掉过线的自动排除（恢复后补升），不拖累别的；点名升级照名单发
  if [ "$kind" != manual ]; then
    reach_split "$2" >"$DIR/.reach"
    down="$(awk -F '\t' '$2 == "down" { print $1 }' "$DIR/.reach")"
    [ -z "$down" ] || skip_auto "$down" || return 0
    awk -F '\t' '$2 == "ok" { print $1 }' "$DIR/.reach" >"$DIR/.reach-ok"
    [ -s "$DIR/.reach-ok" ] || { echo "推进：第 $n 步这一分钟没有稳定在线的服务器可升"; return 0; }
    f="$DIR/.reach-ok"
  fi
  # 下发记录先建好再记这一步：记下 WAVE=n 之后被打断时，下一分钟凭它接着发，不会把没发的一步当成发完
  : >"$DIR/sent$n.tsv"
  rc=0; ( cmd_wave "$n" ) <"$f" >"$DIR/.wave.out" 2>&1 || rc=$?
  if [ "$rc" != 0 ]; then
    rm -f -- "$DIR/sent$n.tsv"
    if [ "$rc" = 8 ] && [ -s "$DIR/.before-missing" ]; then
      local t miss; t="$(now)"
      echo "推进：第 $n 步等待探测站加测：$(cat "$DIR/.wave.out")"
      miss="$(grep -xF -f "$DIR/.before-missing" "$f" || true)"
      if [ "$kind" != manual ] && [ -n "$miss" ] && [ "$(grep -c . "$f")" -gt "$(grep -c . <<<"$miss")" ] \
        && [ $((t - $(streak PROBE "$t"))) -ge "$PREFLIGHT_WAIT" ]; then
        # 缺样的单独排除（不占失联上限），别的下一分钟照升
        skip_auto "$miss" "$PROBE_WHY" nocap || return 0
        [ "$kind" != catchup ] || { grep -vxF -f <(printf '%s\n' "$miss") "$DIR/manual-ids" >"$DIR/manual-ids.tmp" || true; mv -f -- "$DIR/manual-ids.tmp" "$DIR/manual-ids"; }
        streak_clear PROBE
      elif [ $((t - $(streak PROBE "$t"))) -ge 600 ]; then
        drive_hold "第 $n 步等待真连已满 10 分钟：$(cat "$DIR/.wave.out")" "$(paste -sd, "$DIR/.before-missing")"
      fi
    elif [ "$rc" != 7 ] && [ "$rc" != 6 ]; then
      drive_hold "记不下第 $n 步（node-round.sh wave 退出码 $rc：$(head -c 200 "$DIR/.wave.out")）"
    fi
    return 0
  fi
  streak_clear PROBE
  echo "推进：第 $n 步：$(names <"$DIR/wave$n")"
  drive_send "$n" || true
}

# end_ok：收轮（面板升级占着锁就下一分钟再收）
end_ok() {
  local rc=0
  ( END_WAIT=0 cmd_end ok ) >"$DIR/.wave.out" 2>&1 || rc=$?
  echo "推进：${1:+$1，}$(tr '\n' ' ' <"$DIR/.wave.out")"
}

cmd_drive() {
  [ -x "$PANDORA" ] && [ -f "$DIR/round.env" ] && ! held || return 0
  local wave ver rc=0 kind
  wave="$(kv "$DIR/round.env" WAVE)"; ver="$(kv "$DIR/round.env" VERSION)"; kind="$(kv "$DIR/round.env" KIND)"
  # 这一步还没升完：没发完的接着发，发完的等结局（上一版脚本开的、在途的第 3 步也走这里：已发的不重发，等结局）
  if [ "$wave" != 0 ] && [ -z "$(kv "$DIR/round.env" "WAVE${wave}_DONE")" ]; then
    # 没有下发记录（上一版脚本开的这一步没升完，或记录丢了）：发了哪几台说不准，不能当成发完
    [ -f "$DIR/sent$wave.tsv" ] || { drive_hold "第 $wave 步没有下发记录（上一版脚本开的这一步没升完，或中途被打断）：用 prod-upgrade.sh status 核对这一步的服务器，跑 round-stop 后交 xiaobai"; return 0; }
    drive_send "$wave" || return 0
    ! held || return 0
    fleet_servers || rc=$?
    if [ "$rc" != 0 ]; then [ "$rc" = 4 ] || drive_hold "读不出服务器列表（pandora fleet servers 退出码 $rc：$(ferr)）"; return 0; fi
    drive_wait "$wave"
    return 0
  fi
  [ ! -e "$DIR/dist-invalid" ] || { drive_hold "面板升级换节点升级包时中途失败过，pdnd-dist 是哪一版说不准：跑 round-stop 后交 xiaobai"; return 0; }
  if withdrawn "$ver"; then drive_hold '当前版本已撤回，停止放量'; return 0; fi
  # 到没到点：每一步升完后连续 STEP_GREEN 次有效检查。开轮（第 0 步）马上开第 1 步
  if [ "$wave" != 0 ]; then
    [ "$(kv "$DIR/gate.env" VERDICT)" = ok ] && [ "$(kv "$DIR/round.env" GREEN)" -ge "$STEP_GREEN" ] || return 0
  fi
  fleet_servers || rc=$?
  if [ "$rc" != 0 ]; then [ "$rc" = 4 ] || drive_hold "读不出服务器列表（pandora fleet servers 退出码 $rc：$(ferr)）"; return 0; fi
  # 别的版本出现在「可升到」里：pdnd-dist 没锁住
  if awk -F '\t' -v v="$ver" '$7 == "available" && $8 != v { f = 1 } END { exit !f }' "$DIR/.servers"; then
    drive_hold "可升到的版本不是这一轮锁定的 $ver：pdnd-dist 没锁住（看面板升级日志里 hold_dist 那一行），跑 round-stop 后交 xiaobai"
    return 0
  fi
  awk -F '\t' -v v="$ver" '$3 == "online" && $7 == "available" && $8 == v { print $1 }' "$DIR/.servers" | skip_filter >"$DIR/.targets"
  # 点名升级与补升：只有一步，就是开轮时记下的名单（不经 .targets、.next，免得名单丢了时拿上一轮的发），升完连续两次有效检查收轮
  if [ "$kind" = manual ] || [ "$kind" = catchup ]; then
    [ "$wave" = 0 ] || { end_ok; return 0; }
    # 补升照「节点先不动」：暂停着就不发（点名升级不受挡）
    [ "$kind" != catchup ] || [ ! -f "$DIR/pause.env" ] || return 0
    if [ "$kind" = catchup ]; then
      skip_filter <"$DIR/manual-ids" >"$DIR/manual-ids.tmp" || true; mv -f -- "$DIR/manual-ids.tmp" "$DIR/manual-ids"
    fi
    if [ "$kind" = catchup ] && [ ! -s "$DIR/manual-ids" ]; then end_ok '补升的服务器都被排除了，没有可升的'; return 0; fi
    [ -s "$DIR/manual-ids" ] && ! grep -vEq "$UUID_RE" "$DIR/manual-ids" \
      || { drive_hold "点名升级的名单（manual-ids）丢了或不对：什么都没发，跑 round-stop 后重新出计划"; return 0; }
    daytime || return 0
    drive_wave 1 "$DIR/manual-ids"
    return 0
  fi
  # 试点检查通过才排普通机器。没到点的交给收轮后的同清单补升，不占着发布锁。
  if [ "$wave" != 0 ] && [ "$(kv "$DIR/round.env" PACED)" = 1 ]; then
    local slots
    slots=$(paced_slots) || { drive_hold '无法计算错峰时间'; return 0; }
    kv_set "$DIR/round.env" "SLOTS=$slots" || return 1
    paced_due "$slots" <"$DIR/.targets" >"$DIR/.due" || return 1
    mv -f -- "$DIR/.due" "$DIR/.targets" || return 1
  fi
  # 没有可升的了、第 4 步检查过了、或夜里第 2 步以后：收轮（夜里不动节点，晚上线的由白天的补升升）
  if [ "$wave" = 4 ] || [ ! -s "$DIR/.targets" ] || { [ "$wave" -ge 2 ] && ! daytime; }; then
    [ "$wave" != 0 ] || kv_set "$DIR/idle.env" "SERIAL=$(kv "$DIR/round.env" SERIAL)" "AT=$(now)"
    end_ok; return 0
  fi
  daytime || return 0
  # 「节点先不动」（pause）：自动的轮次不开新的一步，已升的照判
  [ ! -f "$DIR/pause.env" ] || return 0
  # 选批前查全部候选的升前真连（试点也查）：缺的等一会儿，再单独排除，不拖累别的
  if [ -n "$(probe_base)" ]; then probe_preflight || return 0; fi
  if [ "$wave" = 0 ]; then
    pick_first "$ver" >"$DIR/.next" || { drive_hold "读不出服务器的协议与在线用户（挑第 1 步用）"; return 0; }
    if [ ! -s "$DIR/.next" ]; then
      kv_set "$DIR/idle.env" "SERIAL=$(kv "$DIR/round.env" SERIAL)" "AT=$(now)"
      end_ok '挑不出第 1 步的服务器（能升、在线、有在跑节点的一台都没有）'; return 0
    fi
  else
    # 试点过了：其余在线可升的一次全升（每分钟至多 SEND_BATCH 台）；之后几步只给这期间新上线的
    cp -- "$DIR/.targets" "$DIR/.next"
  fi
  drive_wave $((wave + 1)) "$DIR/.next"
}

# 在推进后看实际结果。反复选试点、续租、绿灯超出观察期后继续累加都不算进展。
watch_progress() {
  local t=$1 verdict=$2 due=$3 wave sent=0 progress
  [ -f "$DIR/round.env" ] && [ -x "$PANDORA" ] || return 0
  if held || ! daytime || panel_changing || [ -f "$FREEZE" ] || [ "$verdict" = paused ] ||
    { [ -f "$DIR/pause.env" ] && [ "$(kv "$DIR/round.env" KIND)" != manual ]; } ||
    [ "${due:-0}" -gt "$t" ]; then
    streak_clear STALL
    return 0
  fi
  wave="$(kv "$DIR/round.env" WAVE)"
  if [ -s "$DIR/sent$wave.tsv" ]; then
    sent="$(awk -F '\t' '$2 == "sent" {seen[$1]=1} END {print length(seen)}' "$DIR/sent$wave.tsv")"
  fi
  progress="$wave:$sent:$(kv "$DIR/round.env" "WAVE${wave}_DONE")"
  if [ "$progress" != "$(kv "$DIR/round.env" LAST_PROGRESS)" ]; then
    kv_set "$DIR/round.env" "LAST_PROGRESS=$progress" "STREAK_STALL=$t" "STREAK_STALL_SEEN=$t"
  elif [ $((t - $(streak STALL "$t"))) -ge 1800 ]; then
    # 计时器不持有下发租约，不能清理可能正由面板接管的变更标记。
    record_hold "轮次连续 30 分钟无进展（当前第 $wave 步，已下发 $sent 台），请复核推进日志"
  fi
}

# 旧脚本会因部分缺样把整份点名名单暂停在开步前。只归档这种未下发的计划，不代人续发。
unsent_manual() {
  local r="$DIR/round.env" missing
  [ "$(kv "$r" KIND)" = manual ] && [ "$(kv "$r" WAVE)" = 0 ] || return 1
  [[ $(kv "$r" HOLD_WHY) == '推进暂停：第 1 步等待真连已满 10 分钟：'* ]] || return 1
  [ ! -e "$DIR/dist-invalid" ] && [ ! -e "$DIR/sending" ] && [ ! -e "$DIR/wave1" ] && [ ! -e "$DIR/sent1.tsv" ] || return 1
  [ -z "$(kv "$r" WAVE1_AT)$(kv "$r" BAD_IDS)$(kv "$r" HOLD_IDS)$(kv "$r" HOLD_SAMPLE)$(kv "$r" HOLD_PANEL)$(kv "$r" HOLD_LOST)$(kv "$r" PROBE_LOST)" ] || return 1
  missing="$(kv "$r" HOLD_WAVE)"
  [ -n "$missing" ] && awk -v ids="$missing" 'BEGIN {n=split(ids,a,","); for(i=1;i<=n;i++) miss[a[i]]=1}
    $1 in miss {found++; next} {other++} END {exit !(found==n && other)}' "$DIR/manual-ids"
}

cmd_tick() {
  local t sampled=1
  install -d -m 0755 "$DIR"
  round_lock
  t="$(now)"
  local previous
  previous="$(kv "$DIR/tick.env" AT)"
  [ "$(( ${previous:-0} / 60 ))" != "$(( t / 60 ))" ] || return 0
  kv_set "$DIR/tick.env" "AT=$t"
  take_sample "$t" || sampled=0
  export IN_TICK=1
  if [ ! -f "$DIR/round.env" ]; then
    [ "$sampled" = 0 ] || { probe_sync "$t" || true; auto_recover "$t" || echo "推进：自动放开出错"; }
    revert_drive || echo "推进：待恢复清单出错"
  fi
  if script_stale; then
    if script_sync; then echo "推进：换上了面板发布包里的节点轮次脚本，下一分钟起用它"
    else echo "推进：节点轮次脚本比面板发布包里的旧、换不上，不推进"; fi
    return 0
  fi
  if [ -n "$(kv "$DIR/round.env" CANCEL_WHY)" ]; then
    echo '主动收轮未完成，只取样，等原 round-end 续做'
    return 0
  fi
  if [ ! -f "$DIR/round.env" ]; then
    # 退回的还没核对完不开新的一轮
    [ ! -s "$DIR/revert.tsv" ] || return 0
    if [ "$sampled" = 1 ]; then maybe_follow; fi
    [ -f "$DIR/round.env" ] || { maybe_catchup || echo "推进：补升出错"; }
    return 0
  fi
  ! old_round || return 0
  if unsent_manual; then
    exec 9>"$LOCK"
    flock -n 9 || return 0
    [ ! -e "$DIR/dist-invalid" ] || return 0
    finish_round unsent "$(kv "$DIR/round.env" HOLD_WHY)"
    return 0
  fi
  round_lock
  [ -f "$DIR/round.env" ] || return 0
  local wave green prev verdict bad="" hold="" problems="" unverified="" checked="" due="" i at done wat="" wdone="" bad_ids hold_ids hold_sample hold_panel
  wave="$(kv "$DIR/round.env" WAVE)"; green="$(kv "$DIR/round.env" GREEN)"
  # 持续授权下，试点要覆盖用户数和连接数的十分钟异常窗口。
  if [ "$wave" = 1 ] && [ "$(kv "$DIR/round.env" FOLLOW_PILOT)" = 1 ]; then STEP_GREEN=10; fi
  bad_ids="$(kv "$DIR/round.env" BAD_IDS)"; hold_ids="$(kv "$DIR/round.env" HOLD_IDS)"; hold_sample="$(kv "$DIR/round.env" HOLD_SAMPLE)"
  # 旧判据可能只凭两台失联就判坏，不能沿用它自动登记失败或派发退回。
  if [ -n "$bad_ids" ] && [ -z "$(kv "$DIR/round.env" CONFIRMED)" ]; then
    kv_set "$DIR/gate.env" VERDICT=hold "HOLD=$bad_ids" BAD= GREEN=0 DUE_AT= 'PROBLEMS=旧轮次判坏，需复核原始证据与待恢复清单'
    return 0
  fi
  hold_panel="$(kv "$DIR/round.env" HOLD_PANEL)"
  local hold_lost
  hold_lost="$(kv "$DIR/round.env" HOLD_LOST)"
  local hold_wave hold_why
  hold_wave="$(kv "$DIR/round.env" HOLD_WAVE)"; hold_why="$(kv "$DIR/round.env" HOLD_WHY)"
  prev="$(kv "$DIR/gate.env" VERDICT)"
  # 要判的：已升完的步。暂不升名单里、现在跑的不是这一轮版本的不判：人为停机、取证、重装不是新版的事（12-12 两台疑似被入侵
  # 要下线重装）；已经跑着新版的照判。版本看这一分钟现读的服务器列表（.servers 可能是半天前的：迟到升上新版的会被当成旧版），
  # 读不出就照判
  local unjudged=''
  if [ "$wave" != 0 ] && [ -s "$DIR/skip.tsv" ] && cat "$DIR"/wave[1-4] 2>/dev/null | grep -qxF -f <(skip_ids) && fleet_servers 2>/dev/null; then
    unjudged="$(skip_ids | awk -F '\t' -v v="$(kv "$DIR/round.env" VERSION)" 'FILENAME == ARGV[1] { s[$1] = 1; next } ($1 in s) && $4 != v { print $1 }' - "$DIR/.servers" || true)"
  fi
  for ((i = 1; i <= wave; i++)); do
    at="$(kv "$DIR/round.env" "WAVE${i}_AT")"; done="$(kv "$DIR/round.env" "WAVE${i}_DONE")"
    wat+="${at:-0} "; wdone+="${done:-0} "
    [ -n "$done" ] || continue
    checked+="$(grep -vxF -f <(printf '%s\n' "${unjudged:-x}") "$DIR/wave$i" | sed "s/\$/\t$i/" || true)"$'\n'
  done
  checked="$(printf '%s' "$checked" | grep -v '^$' || true)"
  [ "$sampled" = 0 ] || { probe_sync "$t" || true; auto_recover "$t" || echo "推进：自动放开出错"; }
  if panel_restarting; then
    verdict=paused
  elif [ "$sampled" = 0 ] && [ -n "$checked" ]; then
    verdict=hold; hold_sample=1; problems="健康闸取不到样本（psql 失败），判断不了"
  elif [ -z "$checked" ]; then
    verdict=upgrading
  else
    local out
    # 输入：要判的 id 与步、各步的基线、最近 5 分钟的样本、上一轮的计数、探测结果；输出新的计数与判坏（B）、暂停（H）的行
    out="$(printf '%s' "$checked" | awk -F '\t' -v t="$t" -v waves="$wave" -v dir="$DIR" -v wat="$wat" -v wdone="$wdone" \
      -v exempt="$(kv "$DIR/round.env" EXEMPT)" -v recent_file=<(recent $((t - 299)) "$t") \
      -v mu="$MIN_USERS" -v mc="$MIN_CONNS" -v hs="$HARD_STRIKES" -v ss="$SOFT_STRIKES" '
      BEGIN {
        split(wat, wa, " "); split(wdone, wd, " "); ne = split(exempt, ex, ","); for (i = 1; i <= ne; i++) isex[ex[i]] = 1
        for (w = 1; w <= waves; w++) {
          f = dir "/base" w ".tsv"
          while ((getline l < f) > 0) { n6 = split(l, a, "\t"); br[w, a[1]] = a[2]; bv[w, a[1], 1] = a[3]; bv[w, a[1], 2] = a[4]; bv[w, a[1], 3] = a[5]; bm[w, a[1]] = (n6 >= 6 ? a[6] : "-") }
          close(f)
          f = dir "/wave" w
          while ((getline l < f) > 0) inwave[l] = 1
          close(f)
          f = dir "/probe-before" w ".tsv"
          while ((getline l < f) > 0) { pbefore[w, l] = 1; expected[l] = 1 }
          close(f)
        }
        while ((getline l < recent_file) > 0) {
          n8 = split(l, a, "\t")
          id = a[2]
          if (a[1] >= last[id]) { last[id] = a[1]; on[id] = a[3]; run[id] = a[4]; mach[id] = (n8 >= 8 ? a[8] : "-") }
          for (m = 1; m <= 2; m++) if (a[m + 4] != "-") { s[id, m] += a[m + 4]; n[id, m]++ }
          ids[id] = 1
        }
        close(recent_file)
        f = dir "/strikes.tsv"
        while ((getline l < f) > 0) { split(l, a, "\t"); old[a[1], a[2]] = a[3] }
        close(f)
        # 探测：服务器 → 节点名；节点名 → 按时间排好的结果
        f = dir "/probe-names.tsv"
        while ((getline l < f) > 0) { split(l, a, "\t"); pn[a[1]] = pn[a[1]] "\t" a[2]; owner[a[2]] = a[1] }
        close(f)
        for (x in expected) if (!(x in owner)) { incomplete=1; break }
        f = dir "/probe.tsv"
        while ((getline l < f) > 0) {
          split(l, a, "\t"); x = a[1]; at = a[2]+0
          if (at > t || at < t-360 || !((x) in owner)) continue
          k = ++pc[x]; pt[x, k] = at; po[x, k] = (a[3] == "ok")
          id = owner[x]
          if (!(id in inwave) && on[id] == 1 && last[id] == t) {
            if (a[3] == "ok") control[at,id] = 1
            else failed[at] = 1
          }
        }
        close(f)
        name[1] = "在线用户"; name[2] = "TCP 连接"
        min[1] = mu; min[2] = mc
        # 对照组：不在任何一步里、这一项基线够大的服务器，按每一步的基线算各台「现在 / 基线」，取中位数（偶数台取偏小的）。
        # 不用合计比值：合计会被一台数离谱的服务器整个带走（12-10 一台把对照组撑到 68 倍）。
        # 离线的不算：它的在线用户记 0，算进去会把中位数压到 0，先升的掉多少都不判（12-11 日本三台整机连不上）
        for (w = 1; w <= waves; w++) for (m = 1; m <= 2; m++) {
          k = 0
          for (id in ids) if (!(id in inwave) && on[id] == 1 && !small(w, id) && n[id, m] && ((w, id, m) in bv) && bv[w, id, m] != "-" && bv[w, id, m] >= min[m]) {
            r = s[id, m] / n[id, m] / bv[w, id, m]
            for (j = ++k; j > 1 && rs[j - 1] > r; j--) rs[j] = rs[j - 1]
            rs[j] = r
          }
          ctl[w, m] = (k ? rs[int((k + 1) / 2)] : 1)
        }
      }
      # small <服务器> <步>：这一步开始时在线用户基线不到 MIN_USERS（缺数据的不算小）
      function small(w, id) { return ((w, id, 1) in bv) && bv[w, id, 1] != "-" && bv[w, id, 1] + 0 < min[1] }
      # probe_bad <服务器> <步>：它名下某个节点在这一步开始时记下的「升前 3 小时内连通过」里、升完后最近两次都连不通
      function probe_bad(id, w,   nn, nm, j, k, x, f1, f2, a1, a2, ref) {
        confirmed = missing = had = 0
        nn = split(substr(pn[id], 2), nm, "\t")
        for (j = 1; j <= nn; j++) {
          x = nm[j]; f1 = f2 = -1; a1 = a2 = 0
          if (!((w, x) in pbefore)) continue
          had++
          for (k = 1; k <= pc[x]; k++) {
            if (pt[x, k] > wd[w]) {
              if (pt[x, k] > a1) { a2 = a1; f2 = f1; a1 = pt[x, k]; f1 = po[x, k] }
              else if (pt[x, k] < a1 && pt[x, k] > a2) { a2 = pt[x, k]; f2 = po[x, k] }
            }
          }
          if (f1 == 0 && f2 == 0) {
            if (!failed[a1] && !failed[a2] && a1-a2 >= 60)
              for (ref in ids) if (control[a1,ref] && control[a2,ref] && bv[w,ref,1] >= mu && bv[w,ref,2] >= mc &&
                n[ref,1] && n[ref,2] && s[ref,1]/n[ref,1] >= 0.5*bv[w,ref,1] && s[ref,2]/n[ref,2] >= 0.5*bv[w,ref,2]) confirmed = 1
            return x
          }
          if (f1 != 1 || f2 != 1) missing = 1
        }
        return ""
      }
      {
        id = $1; w = $2
        hard = ""; cls = "lost"
        if (last[id] != t) { hard = "没有样本（不在就绪服务器里或心跳表没有它）"; cls = "lost" }
        else if (on[id] != 1) { hard = "掉线（心跳超过 90 秒）"; cls = "lost" }
        else if (mach[id] != "-" && bm[w, id] != "-" && mach[id] + 0 < bm[w, id] + 0) hard = "在线的机器 " mach[id] " 台，基线 " bm[w, id] " 台"
        else if (run[id] < br[w, id]) { hard = "在跑的节点 " run[id] "，基线 " br[w, id]; cls = "startup" }
        c = (hard != "" ? old[id, cls] + 1 : 0); print "S\t" id "\t" cls "\t" c
        if (incomplete) { print "B\t" id "\t升前真连名单缺失\tlost"; next }
        if (c >= hs) print "B\t" id "\t" hard "（连续 " c " 分钟）\t" cls
        if (hard != "" && c < hs) print "P\t" id "\t" hard
        drops = 0
        for (m = 1; m <= 2; m++) {
          b = bv[w, id, m]; why = ""
          if (!(id in isex) && !small(w, id) && b != "-" && b >= min[m]) {
            if (!n[id, m]) why = "没有数据"
            else { r = (s[id, m] / n[id, m]) / b; if (r < 0.5 * ctl[w, m]) why = sprintf("现在是基线的 %.0f%%，对照组 %.0f%%", r * 100, ctl[w, m] * 100) }
          }
          c = (why != "" ? old[id, m] + 1 : 0); print "S\t" id "\t" m "\t" c
          if (c >= ss) print "H\t" id "\t" name[m] why "（连续 " c " 分钟）"
          if (c >= ss && n[id,m] >= 4 && s[id,m]/n[id,m] < 0.5*b) drops++
        }
        x = probe_bad(id,w)
        if (x != "") print "B\t" id "\t探测站经节点「" x "」连不通：" (confirmed ? "同轮旧版正常" : "探测站或旧版对照未通过") "\t" (hard == "" && confirmed && drops == 2 ? "crash" : "lost") "\tprobe"
        # 升完 6 分钟还没有真连结果：试点那一步（第 1 步）照旧暂停，试点必须有真连证据；之后几步只记 UNVERIFIED，不拖累别的
        else if (missing) { if (t-wd[w] <= 360) print "P\t" id "\t真连样本不足\tlost"; else if (w == 1) print "B\t" id "\t真连样本不足\tlost"; else uw[id] = w }
        else if (had) okw[w] = 1
      }
      # 缺样只在同一步里有别的服务器真连实际通过时才不拦（UNVERIFIED）；整批都缺样不能当成功，照旧暂停
      END { for (id in uw) if (okw[uw[id]]) print "U\t" id; else print "B\t" id "\t真连样本不足（这一步没有一台真连成功）\tlost" }')"
    printf '%s\n' "$out" | awk -F '\t' '$1 == "S" { print $2 "\t" $3 "\t" $4 }' >"$DIR/strikes.tsv.tmp"
    mv -f -- "$DIR/strikes.tsv.tmp" "$DIR/strikes.tsv"; chmod 0644 "$DIR/strikes.tsv"
    # 数量下降也可能是停用、证书或端口冲突。先查本轮成功任务、当前摘要和明确的启动错误。
    local candidates evidence='' serial started
    candidates="$(awk -F '\t' '$1 == "B" && $4 != "lost" {print $2}' <<<"$out" | sort -u | sed "s/.*/'&'/" | paste -sd, -)"
    if [ -n "$candidates" ]; then
      serial="$(kv "$DIR/round.env" SERIAL)"; started="$(kv "$DIR/round.env" STARTED)"
      [[ "$serial" =~ ^[0-9]+$ && "$started" =~ ^[0-9]+$ ]] || die "轮次序号或开轮时间无效"
      evidence="$(psql_ro "SELECT /* gate evidence */ DISTINCT s.id, CASE WHEN EXISTS (
        SELECT 1 FROM nodes n WHERE n.server_id=s.id AND n.deleted_at IS NULL AND n.serving_status='active'
          AND n.runtime_status IN ('degraded','down') AND n.runtime_state_at >= u.created_at
          AND split_part(n.runtime_reason, ':', 1) IN ('not_started','config_apply_failed')) THEN 1 ELSE 0 END
        FROM servers s JOIN server_instance_upgrades u ON u.server_id=s.id AND u.instance_id=s.id
        WHERE s.id IN ($candidates) AND u.kind='upgrade' AND u.status='succeeded' AND u.created_at >= to_timestamp($started)
          AND u.target_serial=$serial AND u.target_sha256=s.binary_sha256 AND u.target_version=s.agent_version
          AND NOT EXISTS (SELECT 1 FROM server_instances i WHERE i.server_id=s.id AND i.id<>s.id
            AND EXISTS (SELECT 1 FROM server_identities k WHERE k.instance_id=i.id AND k.status='active'))")" || evidence=''
      out="$(awk -F '\t' 'FILENAME == ARGV[1] {valid[$1]=1; startup[$1]=$2; next}
        $1 == "B" && $4 != "lost" && (!valid[$2] || !startup[$2]) {print $1 "\t" $2 "\t" $3 "，缺少本轮程序故障证据\tlost"; next}
        {print}' <(printf '%s\n' "$evidence") - <<<"$out")"
    fi
    bad="$(printf '%s\n' "$out" | awk -F '\t' '$1 == "B" && $4 != "lost" {print $2}' | sort -u | paste -sd, -)"
    hold="$(printf '%s\n' "$out" | awk -F '\t' '$1 == "H" && !seen[$2]++ { print $2 }' | paste -sd, -)"
    # 单台失联的暂停另记（HOLD_LOST）：resume 只解除，不进 EXEMPT，影响用户的两项之后照判
    hold_lost="$(printf '%s\n' "$out" | awk -F '\t' '$1 == "B" && $4 == "lost" && !seen[$2]++ {print $2}' | paste -sd, -)"
    hold_sample=''
    unverified="$(printf '%s\n' "$out" | awk -F '\t' '$1 == "U" && !seen[$2]++ {print $2}' | paste -sd, -)"
    problems="$(printf '%s\n' "$out" | awk -F '\t' '$1 == "B" || $1 == "H" { printf "%s%s：%s", (n++ ? "；" : ""), substr($2, 1, 8), $3 }')"
    verdict=ok
    if grep -q $'^P\t' <<<"$out"; then verdict=paused; green=0; fi
    # 面板的变更还没完时的硬故障先只暂停：计数照留，标记没了以后还坏着，下一分钟就判坏
    if [ -n "$bad" ] && panel_changing; then
      hold_panel="$(merge_ids "$hold_panel" "$bad")"; bad=""
      problems="$problems（面板的变更还没完，先只暂停、不退回）"
    fi
    if [ -n "$bad" ]; then
      revert_add "$(tr ',' '\n' <<<"$bad" | grep -vxF -f <(tr ',' '\n' <<<"$bad_ids") || true)" "健康闸判坏：程序故障迹象"
    fi
  fi
  # 先保存判定，再发退回。轮次锁内只有 tick 能为健康闸发起操作。
  bad_ids="$(merge_ids "$bad_ids" "$bad")"
  if [ "$sampled" = 1 ] && [ -n "${out:-}" ]; then hold_ids=$hold; fi
  if [ -n "$bad_ids" ]; then verdict=bad
  elif [ -n "$hold_ids$hold_panel$hold_lost$hold_why" ] || [ -n "$hold_sample" ]; then verdict=hold
  fi
  [ -n "$problems" ] || problems="$(kv "$DIR/gate.env" PROBLEMS)"
  case "$problems" in *"$hold_why"*) ;; *) problems="${problems:+$problems；}$hold_why" ;; esac
  case "$verdict" in
    ok) green=$((green + 1)) ;;
    bad | hold) green=0 ;;
  esac
  # 下一步到点的时刻：连续 STEP_GREEN 次有效检查
  done="$(kv "$DIR/round.env" "WAVE${wave}_DONE")"
  if [ "$verdict" = ok ] && [ -n "$done" ]; then
    due=$(( green >= STEP_GREEN ? t : t + (STEP_GREEN - green) * 60 ))
  fi
  [ "$verdict" != ok ] || problems=""
  # 只合并通知，不给绿灯。单台只有真连不通时先等一次加测，换对象、伴随别的异常或到期就报，不重新计时。
  local auto_probe='' until='' old_until old_hold current_hold probe_lost
  probe_lost="$(kv "$DIR/round.env" PROBE_LOST)"
  if [ -n "${out:-}" ]; then
    probe_lost="$(awk -F '\t' '$1 == "B" && $5 == "probe" {print $2}' <<<"$out" | paste -sd, -)"
  fi
  old_until="$(kv "$DIR/gate.env" RECHECK_UNTIL)"; old_hold="$(kv "$DIR/gate.env" HOLD)"
  current_hold="$(merge_ids "$(merge_ids "$(merge_ids "$hold_ids" "$hold_panel")" "$hold_lost")" "$hold_wave")"
  if [ "$verdict" = hold ] && [ -z "$hold_ids$hold_panel$hold_sample$hold_why$hold_wave" ] &&
      awk -F '\t' '$1 == "B" && $4 == "lost" && $5 == "probe" { n++; next } $1 != "S" || $4 != 0 { other=1 } END {exit !(n == 1 && !other)}' <<<"${out:-}"; then
    auto_probe=1
    if [ "$prev" != hold ]; then until=$((t + 180))
    elif [ "$old_hold" = "$current_hold" ] && [[ $old_until =~ ^[0-9]+$ ]] && (( t < old_until )); then until=$old_until; fi
  fi
  kv_set "$DIR/round.env" "UNVERIFIED=$(merge_ids "$(kv "$DIR/round.env" UNVERIFIED)" "$unverified")" "GREEN=$green" "BAD_IDS=$bad_ids" "CONFIRMED=$bad_ids" "HOLD_IDS=$hold_ids" "HOLD_SAMPLE=$hold_sample" "HOLD_PANEL=$hold_panel" "HOLD_LOST=$hold_lost" "PROBE_LOST=$probe_lost"
  local old_bad; old_bad="$(kv "$DIR/gate.env" BAD)"
  kv_set "$DIR/gate.env" "AT=$t" "VERDICT=$verdict" "BAD=$bad_ids" "HOLD=$current_hold" "PROBLEMS=$problems" \
    "GREEN=$green" "DUE_AT=$due" "AUTO_PROBE=$auto_probe" "RECHECK_UNTIL=$until" WAIT_PANEL=
  if [ -z "$SB$until" ]; then
    if [[ $verdict == hold || $verdict == bad ]]; then
      if [[ $prev != "$verdict" || -n $old_until || $old_hold != "$current_hold" || $old_bad != "$bad_ids" ]]; then
        systemctl start --no-block pandora-health.service || true
      fi
    elif [[ $verdict == ok && $green == "$STEP_GREEN" ]]; then
      systemctl start --no-block pandora-health.service || true
    fi
  fi
  echo "健康闸：$verdict${problems:+：$problems}"
  if [ "$verdict" = bad ]; then
    record_failure "$problems"
    revert_drive
    if [ ! -s "$DIR/revert.tsv" ]; then ( END_WAIT=0 cmd_end failed "$problems" ); fi
    return 0
  fi
  revert_drive || echo "推进：待恢复清单出错"
  cmd_drive || echo "推进出错"
  watch_progress "$t" "$verdict" "$due"
}

cmd_status() {
  local last
  echo RELEASE_MODE=explicit
  if [ -f "$DIR/follow.env" ]; then echo FOLLOW=1; else echo FOLLOW=0; fi
  install -d -m 0755 "$DIR" "$SAMPLES"
  last="$(ls "$SAMPLES" 2>/dev/null | sed -n 's/^h\([0-9]*\)\.tsv$/\1/p' | sort -n | tail -n 1)"
  [ -z "$last" ] || last="$(tail -n 1 "$SAMPLES/h$last.tsv" | cut -f1)"
  printf 'SAMPLE_AT=%s\nSAMPLE_HOURS=%s\n' "${last:-}" "$(ls "$SAMPLES" 2>/dev/null | grep -c '^h[0-9]*\.tsv$' || true)"
  [ ! -f "$DIR/failed-serials" ] || printf 'FAILED_SERIALS=%s\n' "$(cut -f1 "$DIR/failed-serials" | paste -sd, -)"
  # 没到期的变更标记（面板升级或节点的一步）：MARKER_UNTIL 是到期的 epoch 秒，是上限，upgrade.sh 守护期一完就删掉标记
  [ ! -f "$FREEZE" ] || printf 'FREEZE_KIND=%s\nFREEZE_VERSION=%s\nFREEZE_ID=%s\nFREEZE_AT=%s\nFREEZE_REASON=%s\n' \
    "$(kv "$FREEZE" kind)" "$(kv "$FREEZE" version)" "$(kv "$FREEZE" id)" "$(kv "$FREEZE" at)" "$(kv "$FREEZE" reason | tr -d '\t')"
  if marker_live; then printf 'MARKER_KIND=%s\nMARKER_UNTIL=%s\n' "$(kv "$MARKER" kind)" "$(epoch_of "$(kv "$MARKER" until)")"; fi
  # 定时器没了（面板机重启过）或是旧版起的：重新起。status --ro（prod-upgrade.sh 出计划、看现状）只读，不起
  if [ -z "$SB" ] && [ "$(id -u)" = 0 ] && [ "${1:-}" != --ro ]; then
    gate_timer_start
    [ -z "${TIMER_RESTARTED:-}" ] || echo "GATE_TIMER=restarted"
  fi
  [ ! -f "$DIR/last.env" ] || sed 's/^/LAST_/' "$DIR/last.env"
  if [ "$(kv "$DIR/last.env" PACED)" = 1 ]; then
    awk -F= -v t="$(now)" '$1=="SLOTS" {
      n=split($2,a,","); for(i=1;i<=n;i++) {split(a[i],p,":"); if(p[2]>t) printf "%s%s",(k++ ? "," : "PACED_WAIT="),a[i]}
      if(k) print ""
    }' "$DIR/last.env"
  fi
  [ ! -f "$DIR/pause.env" ] || cat -- "$DIR/pause.env"
  [ ! -s "$DIR/skip.tsv" ] || printf 'SKIP_IDS=%s\n' "$(cut -f1 "$DIR/skip.tsv" | paste -sd, -)"
  [ ! -s "$DIR/skip.tsv" ] || ! awk -F '\t' '$3 == "auto" { f = 1 } END { exit !f }' "$DIR/skip.tsv" \
    || printf 'SKIP_AUTO_IDS=%s\n' "$(awk -F '\t' '$3 == "auto" { print $1 }' "$DIR/skip.tsv" | paste -sd, -)"
  if [ -s "$DIR/skip.tsv" ]; then
    printf 'SKIP_SCOPE_IDS=%s\n' "$(awk -F '\t' '$3 == "auto" && $4 == "scope" { print $1 }' "$DIR/skip.tsv" | paste -sd, -)"
    printf 'SKIP_PROBE_IDS=%s\n' "$(awk -F '\t' '$3 == "auto" && $4 == "升前真连失败或缺样" { print $1 }' "$DIR/skip.tsv" | paste -sd, -)"
  fi
  [ ! -s "$DIR/catchup-ids" ] || printf 'CATCHUP_IDS=%s\n' "$(paste -sd, "$DIR/catchup-ids")"
  ! script_stale || echo "SCRIPT_STALE=1"
  # 待恢复清单：REVERT_IDS 全部，REVERT_GAVEUP 交了值班的（id:原因，分号分隔），REVERT_LOG 最近几条（epoch:id:ok|gaveup|add|clear）
  if [ -s "$DIR/revert.tsv" ]; then
    printf 'REVERT_IDS=%s\n' "$(cut -f1 "$DIR/revert.tsv" | paste -sd, -)"
    ! awk -F '\t' '$2 == "gaveup" { f = 1 } END { exit !f }' "$DIR/revert.tsv" \
      || printf 'REVERT_GAVEUP=%s\n' "$(awk -F '\t' '$2 == "gaveup" { printf "%s%s:%s", (k++ ? ";" : ""), $1, $9 }' "$DIR/revert.tsv")"
  fi
  [ ! -s "$DIR/revert-log.tsv" ] || printf 'REVERT_LOG=%s\n' "$(tail -n 5 "$DIR/revert-log.tsv" | awk -F '\t' '{ print $1 ":" $2 ":" $3 }' | paste -sd, -)"
  # 最近几次程序做的排除与放开：epoch:add|recover:id，逗号分隔
  [ ! -s "$DIR/skip-log.tsv" ] || printf 'SKIP_LOG=%s\n' "$(tail -n 5 "$DIR/skip-log.tsv" | awk -F '\t' '{ print $1 ":" $2 ":" $3 }' | paste -sd, -)"
  # 最近一次收轮（history.tsv 的最后一行）
  [ ! -s "$DIR/history.tsv" ] || tail -n 1 "$DIR/history.tsv" | awk -F '\t' '{ printf "HIST_ENDED=%s\nHIST_STARTED=%s\nHIST_KIND=%s\nHIST_VERSION=%s\nHIST_SERIAL=%s\nHIST_RESULT=%s\nHIST_THREAD=%s\nHIST_IDS=%s\nHIST_WHY=%s\nHIST_INSTALLED=%s\nHIST_STILL_NEW=%s\nHIST_REVERTED=%s\nHIST_NOT_UPGRADED=%s\n", $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13 }'
  [ ! -s "$DIR/history.tsv" ] || tail -n 1 "$DIR/history.tsv" | awk -F '\t' '$14 != "" { print "HIST_UNVERIFIED=" $14 }'
  if [ ! -f "$DIR/round.env" ]; then echo "ROUND=none"; return 0; fi
  ! old_round || echo "ROUND_OLD=1"
  echo "ROUND=active"
  local candidate
  if candidate=$(replacement); then echo "REPLACEMENT=$candidate"; fi
  cat -- "$DIR/round.env"
  [ ! -f "$DIR/gate.env" ] || sed 's/^/GATE_/' "$DIR/gate.env"
  local i
  for i in 1 2 3 4; do [ ! -f "$DIR/wave$i" ] || printf 'WAVE%s_IDS=%s\n' "$i" "$(paste -sd, "$DIR/wave$i")"; done
  [ ! -f "$DIR/manual-ids" ] || printf 'MANUAL_IDS=%s\n' "$(paste -sd, "$DIR/manual-ids")"
  # 这一步每台的下发结果（id:sent|skip|no:<原因码>，后写的算数）
  [ ! -f "$DIR/sent$(kv "$DIR/round.env" WAVE).tsv" ] \
    || printf 'SENT=%s\n' "$(awk -F '\t' '{ s[$1] = $2; if (!($1 in o)) o[$1] = ++n } END { for (i in o) k[o[i]] = i; for (j = 1; j <= n; j++) printf "%s%s:%s", (j > 1 ? "," : ""), k[j], s[k[j]] }' "$DIR/sent$(kv "$DIR/round.env" WAVE).tsv")"
}

case "${1:-}" in
  timer) gate_timer_start ;;
  tick | gate) cmd_tick ;;
  lease) shift; cmd_lease "$@" ;;
  unlease) cmd_unlease ;;
  # 旧入口的 resume 能从暂停推导出锁版全量计划。双向拒绝混用，不能只看有没有 --pin。
  publish)
    case "${2:-}" in
      start) shift 2; cmd_start "$@" ;;
      manual) shift 2; cmd_manual "$@" ;;
      *) die 'publish start | manual' 64 ;;
    esac ;;
  start|manual) die '旧版节点计划已失效，请更新 prod-upgrade.sh 并重新出计划' 64 ;;
  note) shift; cmd_note "$@" ;;
  pause) shift; cmd_pause "$@" ;;
  skip) shift; cmd_skip "$@" ;;
  revert-add) shift; cmd_revert_add "$@" ;;
  revert-clear) shift; cmd_revert_clear "$@" ;;
  wave) shift; cmd_wave "$@" ;;
  wave-done) shift; cmd_wave_done "$@" ;;
  resume) shift; cmd_resume "$@" ;;
  cancel) shift; cmd_cancel "$@" ;;
  end) [ -n "$SB" ] || die '手动收轮请用 node-upgrade.sh round-end' 64; shift; cmd_end "$@" ;;
  status) shift; cmd_status "$@" ;;
  *) awk 'NR > 1 && !/^#/ {exit} NR > 1' "$0" >&2; exit 64 ;;
esac
