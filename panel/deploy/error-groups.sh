#!/usr/bin/env bash
# 报错分组（prod-ops「报错分组」）：只读日志。两处在用：
#   healthcheck.sh 每轮跑装着的这一份，把标签放进给探测站的心跳（有新标签探测站才叫醒报错分组）；
#   报错分组的运行以巡检只读账号跑仓库里这一份：ssh prod-ro 'bash -s' < panel/deploy/error-groups.sh
# 把最近 1 小时的报错按 check.sh 两节排行的同一归类键分组，和再往前 24 小时比，只输出新出现或变多的类。
# 输出每行一类，Tab 分隔，按最近 1 小时条数从多到少：
#   新/变多  前端/服务端  最近1小时条数  前24小时条数  标签  归类键  补充（前端：浏览器条数；启动失败另有内核、系统、探测的条数；页面）
# 新 = 前 24 小时没有，且最近 1 小时至少 3 条（error 及以上的服务端报错 1 条就算；前端启动失败 2 条就算）；变多 = 最近 1 小时不少于 10 条，且不少于前 24 小时每小时平均的 3 倍。
# 标签 = err-<「前端/服务端 Tab 归类键」的 sha1 前 12 位>，修复线程打这个标签，下一次运行按它去重。
# 前端启动失败（source=boot，启动哨兵 core/boot-guard.js 报的整页没起来）单列一类，只按报错消息归类：「[启动失败] SyntaxError: Unexpected token ?」；
#   补充列在浏览器之后另列内核、系统与能力探测（估真实引擎版本，见下面的 probe）的分布：UA 自报的内核版本不可信，不进归类键。
# 不列「Script error.」（跨域脚本，浏览器不给细节）。没有新问题时什么也不输出。
# 「碰壁」类（prod-ops「用户碰壁」）：页面没崩、服务端也没报错，但用户走不下去了。两种来源：
#   前端提示：用户端落到「这一份现在不能这样操作」一类提示页时报的一行「用户碰壁」（clientlog，归类键「[用户端] <代号> page=<页面>」）；
#   业务拒绝：访问日志里 /v1/ 接口回 400、403、409、422 的（归类键「[拒绝] <方法> <路由> <状态> code=<错误码>」；401、404、429 是常态，不看；
#     带运维令牌的请求（访问行有 "ops":true）不看）。
#   量小、一天才几条，按天看：最近 24 小时与再往前 6 天比，且最近 1 小时至少有 1 条（还在发生、每小时的运行不重复列已经平息的）。
#   新 = 前 6 天没有，最近 24 小时前端提示至少 2 条（同一标签页同一提示只报一次）、业务拒绝至少 3 条；
#   变多 = 最近 24 小时前端提示不少于 5 条、业务拒绝不少于 8 条，且不少于前 6 天每天平均的 3 倍
#   （业务拒绝一天一两条的类，偶然凑到 5 条的不算：12-04～12-10 的生产日志逐小时重放，门槛 5 会列出一次注册 422）。
#   每天平均按基线里实际有记录的天数算（日志留不满 7 天、碰壁记录刚上线几天时不偏）；基线一天都没有时这一种来源不判。
#   这几行的第 3、4 列是最近 24 小时、前 6 天的条数，补充列写最近 1 小时几条。
# 「工单」类（xiaobai 12-11 定：工单里报的系统 bug 也算新报错）：最近 1 小时新建的工单每张一行「新 工单 1 0 标签 [工单] <工单号> 类别=<类别> 图 N 张」，
#   用户在最近 1 小时里给工单补了消息或图的每张另一行「… 补充至 <时间>」，补充列带原标签（写法见下面 tickets()），
#   读库：root 经 psql.sh，巡检账号经本机套接字（configure-app-role.sql 第 10 节给的列）；读不到只少这几行。
#   测试用：PANDORA_TICKETS_PSQL 换掉 psql（收到与 psql 相同的参数，数据巡检也经它读）。
# 「数据巡检」类：integrity_checks 里程序算错的几项还有违例时每项一行「新 数据巡检 <违例数> 0 标签 [数据巡检] <代号> 自 <时间>」。
# 「进程」类：最近 1 小时 serve、worker 非正常退出（panic、被杀、OOM）每种一行「新 进程 <次数> 0 标签 [进程] <单元> <退出原因>」。
# 「版本异常」类：节点端混着几个版本时，最新那一版的服务器坏的比例（24 小时内掉线、或有启用的节点因程序原因没在跑）是其余版本的两倍以上，
#   且至少坏 2 台、占这一版的一半：「新 版本 <坏的台数> <这一版台数> 标签 [版本异常] agent=<版本>」，补充列写其余版本坏了几台。
#   全网只有一个版本时比不出来，不判（那时靠「节点配置」与 pdnd 自己报的异常退出）。
# 「节点配置」类：在线服务器上启用的节点没在跑、原因是程序的（面板下发的配置装不上、节点端起不来），按原因与节点端版本归类：
#   「新 节点配置 <节点数> 0 标签 [节点配置] <原因> agent=<版本>」。端口被别的程序占、证书、靠缓存服务是机器或配置的事，不列。
# 「业务停转」不是单独的来源：serve 评估系统状态时后台作业、任务队列、业务指标不可用会记 warn「业务停转」（code=组件，见 report system_alerts.go），照日志归类。
# 测试用：PANDORA_LOG_DIR 换日志目录，PANDORA_NOW 换「现在」（date -d 认的写法）。
# PANDORA_WINDOW_HOURS（1–24，缺省 1）是「最近」的长度：每小时报错分组的日程用 2 小时，漏跑一次也接得住心跳与叫醒那一环断掉时漏的
#   （重叠的照标签去重，不重复开线程）；比的基线仍是再往前 24 小时，「变多」按每小时的平均比。
set -euo pipefail
dir="${PANDORA_LOG_DIR:-/var/log/pandora}"
now="${PANDORA_NOW:-now}"
win="${PANDORA_WINDOW_HOURS:-1}"
[[ "$win" =~ ^([1-9]|1[0-9]|2[0-4])$ ]] || { echo "error-groups.sh: PANDORA_WINDOW_HOURS 要是 1 到 24 的整数" >&2; exit 2; }
s1="$(date -d "$now $win hours ago" +%FT%T)"
s1z="$(date -d "$now $win hours ago" +%FT%T%z)"
s24="$(date -d "$now 24 hours ago" +%FT%T)"
s25="$(date -d "$now $((win + 24)) hours ago" +%FT%T)"
s7d="$(date -d "$now 7 days ago" +%FT%T)"
squiet="$(date -d "$now 10 minutes ago" +%FT%T%z)"
# 基线的 6 个整天（往前第 2～7 个 24 小时）各自的起点，碰壁按它数基线里有记录的天数
days="$(for i in 2 3 4 5 6 7; do date -d "$now $((i * 24)) hours ago" +%FT%T; done | paste -sd ' ')"
mapfile -t files < <(find "$dir" -maxdepth 1 \( -name 'serve*.log*' -o -name 'worker*.log*' \) 2>/dev/null | sort)
logs() {
[ "${#files[@]}" -gt 0 ] || return 0
for f in "${files[@]}"; do p=serve; case "${f##*/}" in worker*) p=worker ;; esac; zcat -f -- "$f" 2>/dev/null | sed "s/^/$p\t/"; done \
| timeout 120 awk -F '\t' -v s1="$s1" -v win="$win" -v s24="$s24" -v s25="$s25" -v s7d="$s7d" -v days="$days" '
  function field(k, line,   re, v) {
    re = "\"" k "\":\"([^\"\\\\]|\\\\.)*\""
    if (!match(line, re)) return ""
    v = substr(line, RSTART + length(k) + 4, RLENGTH - length(k) - 5)
    gsub(/\\"/, "\"", v); gsub(/\\\\/, "\\", v)
    return v
  }
  # 某一类在补充列里按某一维（b 浏览器、e 内核、o 系统、p 探测）计数，按第一次见到的顺序列出「值 条数」
  function tally(key, d, v) { if (v == "") v = "?"; if (!((key, d, v) in cnt)) lst[key, d] = lst[key, d] SUBSEP v; cnt[key, d, v]++ }
  function dist(key, d,   n, vs, i, out) { n = split(substr(lst[key, d], 2), vs, SUBSEP); for (i = 1; i <= n; i++) out = out (i > 1 ? "，" : "") vs[i] " " cnt[key, d, vs[i]]; return out }
  # 启动哨兵的能力探测（core/boot-guard.js 的 probe）：7 位依次是 Array#flat、globalThis、Promise.allSettled、String#replaceAll、
  # Array#at、Array#findLast、Array#toSorted 有没有，Chromium 依次从 69、71、76、85、92、97、110 起有。
  # 前面全 1、后面全 0 时附上按 Chromium 估的主版本区间（Safari、Firefox 的版本另算，看位就行）；不成梯子的（被改过的环境）只列原串
  function probe(v,   n) {
    if (v !~ /^1*0*$/ || length(v) != 7) return v
    n = index(v "0", "0") - 1
    return v "≈chromium " (n == 0 ? "<69" : n == 7 ? "≥110" : cv[n] "–" (cv[n + 1] - 1))
  }
  BEGIN { split(days, dstart, " "); split("69 71 76 85 92 97 110", cv, " ") }
  # 碰壁：前端提示（Info）与业务拒绝（访问行，Info），在级别过滤之前收
  $1 == "serve" && ($2 ~ /"msg":"用户碰壁"/ || $2 ~ /"msg":"access"/ && $2 ~ /"status":(400|403|409|422)[,}]/) {
    t = substr(field("ts", $2), 1, 19); if (t < s7d) next
    if ($2 ~ /"msg":"access"/) {
      # 带运维令牌的（"ops":true，升级探测、验收脚本）是我们自己的请求，不算碰壁
      r = field("route", $2); if (r !~ /^\/v1\// || $2 ~ /"ops":true/) next
      match($2, /"status":[0-9]+/); st = substr($2, RSTART + 9, RLENGTH - 9)
      k = "[拒绝] " field("method", $2) " " r " " st " code=" field("code", $2); need = 3; more = 8; src = "r"
    } else {
      k = (field("app", $2) == "admin" ? "[后台] " : "[用户端] ") field("kind", $2) " page=" field("page", $2); need = 2; more = 5; src = "n"
    }
    if (t >= s24) { wd[k]++; wneed[k] = need; wmore[k] = more; wsrc[k] = src; if (t >= s1) wh[k]++ }
    else { wb[k]++; for (i = 1; t < dstart[i]; i++); d = src SUBSEP i; if (!(d in bday)) { bday[d] = 1; ndays[src]++ } }
    next
  }
  $2 !~ /"level":"(warn|error|dpanic|panic|fatal)"/ { next }
  {
    t = substr(field("ts", $2), 1, 19); if (t < s25) next
    if ($2 ~ /"msg":"前端报错"/) {
      if ($1 != "serve") next
      side = "前端"
      m = field("message", $2); gsub(/[0-9]+/, "N", m)
      k = field("name", $2) ": " m; if (field("app", $2) == "admin") k = "[后台] " k
      if (k ~ /Script error\.?$/) next
      # 启动哨兵报的整页没起来：单列一类，只按报错消息分；UA 里的内核版本不可信（12-11 两台写 89、91 的安卓都不认 ??），
      # 内核、系统与哨兵的能力探测放进补充列看分布
      boot = field("source", $2) == "boot"; if (boot) k = "[启动失败] " k
    } else {
      side = "服务端"
      m = field("msg", $2); gsub(/[0-9]+/, "N", m)
      k = "[" $1 "] " field("level", $2) ": " m
      r = field("route", $2); if (r != "") k = k " route=" r
      c = field("code", $2); if (c != "") k = k " code=" c
    }
    key = side "\t" k
    if (t >= s1) {
      h[key]++
      if (side == "前端") {
        tally(key, "b", field("browser", $2)); if (!(key in pg)) pg[key] = field("page", $2)
        if (boot) { isboot[key] = 1; tally(key, "e", field("engine", $2)); tally(key, "o", field("os", $2)); v = field("probe", $2); tally(key, "p", v == "" ? "" : probe(v)) }
      }
    } else p[key]++
  }
  END {
    for (key in h) {
      prev = p[key] + 0
      if (prev == 0) { if (h[key] < (key ~ /^前端\t\[启动失败\] / ? 2 : 3) && key !~ /\] (error|dpanic|panic|fatal): /) continue; kind = "新" }
      else if (h[key] >= 10 && h[key] * 24 >= 3 * prev * win) kind = "变多"
      else continue
      extra = ""
      if (key in pg) {
        extra = dist(key, "b")
        if (key in isboot) extra = extra "；内核 " dist(key, "e") "；系统 " dist(key, "o") "；探测 " dist(key, "p")
        extra = extra "；页面 " pg[key]
      }
      split(key, kk, "\t")
      printf "%s\t%s\t%d\t%d\t%s\t%s\n", kind, kk[1], h[key], prev, kk[2], extra
    }
    for (k in wd) {
      if (!wh[k]) continue
      prev = wb[k] + 0; nd = ndays[wsrc[k]] + 0
      # 基线一天都没有（碰壁记录刚上线）时什么都不判，免得每类提示都算新的；每天平均按基线里实际有记录的天数算
      if (nd == 0) continue
      if (prev == 0) { if (wd[k] < wneed[k]) continue; kind = "新" }
      else if (wd[k] >= wmore[k] && wd[k] * nd >= 3 * prev) kind = "变多"
      else continue
      printf "%s\t碰壁\t%d\t%d\t%s\t最近 1 小时 %d\n", kind, wd[k], prev, k, wh[k]
    }
  }'
}
db() { # <只读 SQL>：root 经 psql.sh，巡检账号经本机套接字；Tab 分隔、不带表头
  local cmd
  if [ -n "${PANDORA_TICKETS_PSQL:-}" ]; then cmd=("$PANDORA_TICKETS_PSQL")
  elif [ "$(id -u)" = 0 ]; then cmd=(/opt/pandora/deploy/psql.sh)
  else cmd=(psql -h /var/run/postgresql -p "$(pg_lsclusters --no-header 2>/dev/null | awk '$1 == 18 && $2 == "main" { print $3 }' || true)" -d pandora)
  fi
  PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=5s' PGCONNECT_TIMEOUT=5 timeout 15 "${cmd[@]}" -X -q -tA -F $'\t' -c "$1" 2>/dev/null
}
# 工单：最近 1 小时新建的每张一行（一张一个标签，各叫醒一次；是不是系统 bug 由报错分组的运行读工单判）。
# 归类键只有工单号与类别（工单号是随机串，不是个人信息），标题、正文、邮箱不进输出。读库失败只在 stderr 说一句，报错几类照出。
# 用户后来补的消息（补图、补现象；建单那条不算，客服、系统消息不算，客服改自己的消息也不算）每张单另出一行
# 「新 工单 <补了几条> <之前用户发过几条> 标签 [工单] <工单号> 类别=<类别> 补充至 <最后一条的 UTC 时间> 新图 N 张；原标签 err-…」：
# 归类键带最后一条的时间，所以每批新证据一个新标签、叫醒一次，同一批在之后几轮里标签不变，靠探测站的 24 小时去重不再叫醒；
# 最后一条发出满 10 分钟才列（用户连着发几条、先传图再补字时合成一批，不拆成几次叫醒）；
# 原标签是这张单「新工单」那一行的标签，运行用它找到原来的修复线程，把补充转过去，不另开线程。
tickets() {
  db "SELECT t.ticket_no, t.category, (SELECT count(*) FROM ticket_attachments a WHERE a.ticket_id = t.id)
       FROM tickets t WHERE t.created_at >= '$s1z' ORDER BY t.created_at LIMIT 50" \
  | awk -F '\t' '$1 ~ /^TK[0-9]{8}-[A-Z2-7]{8}$/ && $2 ~ /^[a-z_]+$/ && $3 ~ /^[0-9]+$/ {
      printf "新\t工单\t1\t0\t[工单] %s 类别=%s\t图 %d 张\n", $1, $2, $3 }' \
  || echo "error-groups.sh: 工单读不到（库连不上或没有授权），这一次不列工单" >&2
  db "WITH m AS (SELECT m.ticket_id, m.id, m.created_at FROM ticket_messages m
                  WHERE m.author_kind = 'user' AND m.created_at >= '$s1z'
                    AND m.id <> (SELECT f.id FROM ticket_messages f WHERE f.ticket_id = m.ticket_id AND f.author_kind = 'user'
                                  ORDER BY f.created_at, f.id LIMIT 1)),
       g AS (SELECT ticket_id, count(*) AS n, min(created_at) AS lo, max(created_at) AS hi FROM m GROUP BY ticket_id)
     SELECT t.ticket_no, t.category, g.n,
            (SELECT count(*) FROM ticket_messages p WHERE p.ticket_id = t.id AND p.author_kind = 'user' AND p.created_at < g.lo),
            (SELECT count(*) FROM ticket_attachments a JOIN m ON m.id = a.message_id WHERE m.ticket_id = t.id),
            to_char(g.hi AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"')
       FROM g JOIN tickets t ON t.id = g.ticket_id WHERE g.hi <= '$squiet' ORDER BY g.hi LIMIT 50" \
  | while IFS=$'\t' read -r no cat n prev img hi; do
      [[ "$no" =~ ^TK[0-9]{8}-[A-Z2-7]{8}$ && "$cat" =~ ^[a-z_]+$ && "$n$prev$img" =~ ^[0-9]+$ && "$hi" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$ ]] || continue
      printf '新\t工单\t%d\t%d\t[工单] %s 类别=%s 补充至 %s\t新图 %d 张；原标签 err-%s\n' "$n" "$prev" "$no" "$cat" "$hi" "$img" \
        "$(printf '工单\t[工单] %s 类别=%s' "$no" "$cat" | sha1sum | cut -c1-12)"
    done \
  || echo "error-groups.sh: 工单补充读不到，这一次不列补充" >&2
}
# 数据巡检（xiaobai 12-12 定：每日 AI 巡检取消，钱、订单、订阅对不上算程序缺陷，走报错分组开修复线程）：
# integrity_checks 里还有违例的每项一行，只要还在就列（标签只按代号算，同一项靠去重与「修过又复发」管）。
# 只列程序算错的几项；服务器离线、节点零流量、有效订阅没节点、套餐名与额度不符是机器或后台配置的事，不归开发（根 AGENTS.md「职责划分」）。
integrity() {
  db "SELECT code, count, to_char(failing_since AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI\"Z\"') FROM integrity_checks
       WHERE count > 0 AND code IN ('ledger_drift', 'ledger_hold_mismatch', 'payment_unsettled', 'order_paid_unfulfilled',
         'order_reservation_mismatch', 'commission_unpaid_order', 'giftcard_redemption_mismatch',
         'subscription_expire_overdue', 'subscription_close_overdue', 'node_retired_runtime') ORDER BY code" \
  | awk -F '\t' '$1 ~ /^[a-z_]+$/ && $2 ~ /^[0-9]+$/ { printf "新\t数据巡检\t%d\t0\t[数据巡检] %s\t自 %s\n", $2, $1, $3 }' \
  || echo "error-groups.sh: 数据巡检读不到，这一次不列" >&2
}
# 进程崩溃：最近 1 小时 serve、worker 非正常退出（panic、被杀、OOM），systemd 拉起后 readyz 又是好的，日志里只剩一行。
# 按单元与退出原因归类；正常停（升级、重启）是「Deactivated successfully」，不算。测试用：PANDORA_JOURNALCTL 换掉 journalctl。
crashes() {
  local u jc="${PANDORA_JOURNALCTL:-journalctl}"
  for u in pandora-serve pandora-worker; do
    timeout 15 "$jc" -u "$u" --since "$(date -d "$now $win hours ago" '+%F %T')" --until "$(date -d "$now" '+%F %T')" --no-pager -o cat 2>/dev/null \
    | awk -v u="$u" '
        /Main process exited, code=/ && !/status=(0\/SUCCESS|15\/TERM)/ { m = $0; sub(/.*Main process exited, /, "", m); sub(/\.$/, "", m); n[m]++ }
        /Failed with result .oom-kill./ { n["oom-kill"]++ }
        END { for (m in n) printf "新\t进程\t%d\t0\t[进程] %s %s\t\n", n[m], u, m }' || true
  done
}
# 节点运行状态里程序的原因：去掉端口、数字这些尾巴再归类。不算的前缀与上面的说明一致
node_reason_sql="left(regexp_replace(split_part(n.runtime_reason, ':', 1), '[0-9]+', 'N', 'g'), 60)"
# 状态至少停了 10 分钟才算（runtime_state_at 是状态最近一次变的时间）：刚下发配置、刚接入时一闪而过的 not_started 不报
node_bad_sql="n.deleted_at IS NULL AND n.serving_status = 'active' AND n.runtime_status IN ('degraded', 'down')
  AND n.runtime_state_at < now() - interval '10 minutes'
  AND n.runtime_reason IS NOT NULL AND $node_reason_sql NOT IN ('serving_cached_config', 'port_in_use') AND $node_reason_sql NOT LIKE 'cert%'"
nodecfg() {
  db "SELECT $node_reason_sql, coalesce(s.agent_version, '?'), count(*) FROM nodes n JOIN servers s ON s.id = n.server_id
       WHERE s.deleted_at IS NULL AND s.status IN ('ready', 'draining') AND s.last_heartbeat_at > now() - interval '90 seconds'
         AND $node_bad_sql GROUP BY 1, 2 ORDER BY 3 DESC LIMIT 10" \
  | awk -F '\t' '$1 ~ /^[ -~]{1,60}$/ && $2 ~ /^[0-9A-Za-z._+?-]{1,64}$/ && $3 ~ /^[0-9]+$/ {
      printf "新\t节点配置\t%d\t0\t[节点配置] %s agent=%s\t\n", $3, $1, $2 }' \
  || echo "error-groups.sh: 节点运行状态读不到，这一次不列" >&2
}
versions() {
  db "WITH s AS (
       SELECT coalesce(s.agent_version, '?') AS v,
              s.last_heartbeat_at < now() - interval '5 minutes'
                OR EXISTS (SELECT 1 FROM nodes n WHERE n.server_id = s.id AND $node_bad_sql) AS bad
         FROM servers s WHERE s.deleted_at IS NULL AND s.status IN ('ready', 'draining')
          AND s.last_heartbeat_at > now() - interval '24 hours'),
     top AS (SELECT max(v) AS v FROM s WHERE v <> '?')
     SELECT top.v, count(*) FILTER (WHERE s.v = top.v AND s.bad), count(*) FILTER (WHERE s.v = top.v),
            count(*) FILTER (WHERE s.v <> top.v AND s.bad), count(*) FILTER (WHERE s.v <> top.v)
       FROM s, top GROUP BY top.v" \
  | awk -F '\t' '$1 ~ /^[0-9A-Za-z._+-]{1,64}$/ && $3 >= 3 && $5 >= 3 && $2 >= 2 && $2 * 2 >= $3 && $2 * $5 >= 2 * $4 * $3 {
      printf "新\t版本\t%d\t%d\t[版本异常] agent=%s\t其余版本 %d/%d 台坏\n", $2, $3, $1, $4, $5 }' \
  || echo "error-groups.sh: 服务器版本读不到，这一次不列" >&2
}
{ logs; tickets; integrity; crashes; nodecfg; versions; } | while IFS=$'\t' read -r kind side hour prev k extra; do
    label="err-$(printf '%s\t%s' "$side" "$k" | sha1sum | cut -c1-12)"
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$kind" "$side" "$hour" "$prev" "$label" "$k" "$extra"
  done | sort -t "$(printf '\t')" -k3,3nr
