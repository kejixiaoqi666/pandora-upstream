#!/usr/bin/env bash
# 生产面板机的只读巡检。在 orb 里跑：ssh prod-ro 'bash -s' < .agents/skills/prod-ops/check.sh（巡检账号 pandora-ro）；
# 以 root 跑（ssh prod）结果相同。带参数：ssh prod-ro bash -s -- --routes <方法:路由,…> --tasks <类型,…> < check.sh
# （参数只许字母、数字与 _ : / . , - 这几个字符：经 ssh 时远端 shell 会再解析一遍，这样不用引号也不会被拆开或注入）
# 只读：不改文件、不起停服务；查库走只读事务、每条 10 秒超时；不打印任何秘密（只列键名）。
#
# 每个检查项明确给出一种状态（xiaobai 12-12 定：采集失败不能当正常，也不能当业务异常）：
#   正常、异常、采集失败（命令出错、读不到、超时：这一项不知道），业务项另有「无样本」（这段时间没人用、任务还没跑，证明不了好坏）。
# 末尾「结论」一节逐项列出非正常的，最后一行 `结论 <正常|异常|采集失败|无样本>`；退出码 0 全部正常，1 有异常，
# 2 没有异常但有采集失败，3 只差样本。64 参数不对。
#
# 统计按版本生效时间切开（同上：不用笼统的最近 24 小时）：生效时间取 /opt/pandora/release.env 的 ctime（升级、回滚、
# install 都会重写它），--since 可以指定。「升级后」是生效时间到现在（最多最近 24 小时），「对照」是紧挨着它之前同样长的
# 一段：生效不到 24 小时时对照是上一版，更早生效的对照是同一版的前一段。报错、接口、任务都按这两段同口径比。
#
# 参数（verify skill 的 verify-release.sh 按改动自动给出）：
#   --since <时间>     版本生效时间（date -d 认得的写法，如 2026-12-12T08:00:00Z）
#   --routes <m:r,…>   要看的接口，方法加路由模板（访问日志的 method 与 route），如 POST:/v1/auth/login,GET:/:prefix/:token：
#                      每个都单独判，请求数、4xx、5xx、平均耗时；升级后成功不到 --min 次的记无样本
#   --tasks <a,b>      要看的后台任务类型（asynq 的 task，如 reseller:sweep_expired）：升级后执行成功、失败的次数与最后一次
#   --min <n>          接口在「升级后」至少要有几次成功请求才算有样本，缺省 3
set -uo pipefail
export LC_ALL=C.UTF-8
SB="${SB:-}" # 只给 check_test.sh 用的沙箱前缀，生产为空
LOG_DIR="$SB/var/log/pandora"
INSTALL_DIR="$SB/opt/pandora"

SINCE="" ROUTES="" TASKS="" MIN=3
while [ $# -gt 0 ]; do
  case "$1" in
    --since | --routes | --tasks | --min) [ $# -ge 2 ] || { echo "check.sh: $1 要带值" >&2; exit 64; } ;;&
    --since) SINCE="$2"; shift 2 ;;
    --routes) ROUTES="$2"; shift 2 ;;
    --tasks) TASKS="$2"; shift 2 ;;
    --min) MIN="$2"; shift 2 ;;
    *) echo "check.sh: 不认识的参数 $1" >&2; exit 64 ;;
  esac
done
[[ "$MIN" =~ ^[0-9]+$ ]] || { echo "check.sh: --min 要是整数" >&2; exit 64; }
[[ "$TASKS" =~ ^[a-z0-9_:,.-]*$ ]] || { echo "check.sh: --tasks 只能是任务类型，逗号分隔" >&2; exit 64; }
[[ "$ROUTES" =~ ^([A-Z]+:/[A-Za-z0-9_:/.-]*(,|$))*$ ]] || { echo "check.sh: --routes 要写成 方法:路由,方法:路由" >&2; exit 64; }

ITEMS=()
item() { ITEMS+=("$1"$'\t'"$2"$'\t'"$3"); printf '  [%s] %s：%s\n' "$1" "$2" "$3"; }
ok() { item 正常 "$@"; }
bad() { item 异常 "$@"; }
fail() { item 采集失败 "$@"; }
nosample() { item 无样本 "$@"; }
sec() { printf '\n== %s\n' "$*"; }
# root 经 psql.sh 以超级用户连；pandora-ro 经本机套接字 peer 认证连同名角色（install.sh 建，只读得到这里用到的列）
if [ "$(id -u)" = 0 ]; then
  pg_cmd=("$INSTALL_DIR/deploy/psql.sh")
else
  pg_cmd=(psql -h /var/run/postgresql -p "$(pg_lsclusters --no-header 2>/dev/null | awk '$1 == 18 && $2 == "main" { print $3 }')" -d pandora)
fi
# 出错返回非零，报错第一行写进 PG_ERR_FILE（不混进结果，免得报错文字被当成查询结果去比较；pg 多在 $(…) 子 shell 里跑，
# 设变量传不回来，所以经文件）。pg_err 读最近一次的报错
PG_ERR_FILE="$(mktemp)"; trap 'rm -f -- "$PG_ERR_FILE"' EXIT
pg() {
  local out
  out="$(PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' \
    "${pg_cmd[@]}" -X -qtA -F ' | ' -v ON_ERROR_STOP=1 -c "$1" 2>&1)" || { printf '%s\n' "$out" | head -n 1 >"$PG_ERR_FILE"; return 1; }
  printf '%s' "$out"
}
pg_err() { local e; e="$(cat "$PG_ERR_FILE" 2>/dev/null)"; printf '%s' "${e:-查询出错（没有报错文字）}"; }
ts() { date -u -d "@$1" +%FT%TZ; }

sec 主机
printf '%s，开机 %s，负载 %s\n' "$(. /etc/os-release && echo "$PRETTY_NAME")" "$(uptime -p)" "$(cut -d' ' -f1-3 /proc/loadavg)"
free -h | awk 'NR==2 {print "内存：已用 " $3 " / " $2 "，可用 " $7}'

sec 版本与对照窗口
now="$(date +%s)"
ver="$(awk -F= '$1 == "PANDORA_RELEASE_VERSION" { v = $2 } END { print v }' "$INSTALL_DIR/release.env" 2>/dev/null)"
if [ -n "$SINCE" ]; then
  eff="$(date -d "$SINCE" +%s 2>/dev/null)" || { echo "check.sh: --since 认不出：$SINCE" >&2; exit 64; }
else
  eff="$(stat -c %Z "$INSTALL_DIR/release.env" 2>/dev/null)"
fi
if [ -n "$ver" ] && [ -n "$eff" ]; then
  ok 版本 "$ver，生效 $(ts "$eff")（$(( (now - eff) / 60 )) 分钟前）"
else
  fail 版本 "读不出现在的版本或生效时间（$INSTALL_DIR/release.env）；下面按最近 1 小时对前 1 小时比"
  eff=$((now - 3600))
fi
a_start=$eff
(( now - a_start <= 86400 )) || a_start=$((now - 86400))
(( a_start <= now )) || a_start=$now
win=$((now - a_start))
b_start=$((a_start - win))
if (( a_start == eff )); then b_label='升级前同长（上一版）'; else b_label='前一段同长（同一版）'; fi
printf '升级后：%s 起 %s 分钟；对照：%s，%s 起\n' "$(ts "$a_start")" "$((win / 60))" "$b_label" "$(ts "$b_start")"

sec 服务
for u in pandora-serve pandora-worker; do
  if st="$(systemctl show "$u" -p ActiveState -p ActiveEnterTimestamp -p NRestarts --value 2>/dev/null)"; then
    st="$(printf '%s' "$st" | tr '\n' ' ')"
    if systemctl is-active --quiet "$u"; then ok "$u" "$st"; else bad "$u" "不在运行（$st）"; fi
  else
    fail "$u" "systemctl show 出错"
  fi
done
printf '程序 sha256：%s\n' "$(sha256sum "$INSTALL_DIR/bin/pandora" 2>/dev/null | cut -c1-16)"
for code in 9000 9001; do
  c="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "http://127.0.0.1:$code/readyz")"
  # 本机连不上（000）就是服务没在听，算异常，不算采集失败
  if [ "$c" = 200 ]; then ok "readyz:$code" 200; else bad "readyz:$code" "回 $c"; fi
done
if fl="$(systemctl --failed --no-legend --plain 2>/dev/null)"; then
  fl="$(printf '%s\n' "$fl" | awk '$1 ~ /^(pandora|postgresql@18|redis)/ { printf "%s%s", s, $1; s = " " }')"
  if [ -z "$fl" ]; then ok 单元 "没有 failed 的面板相关单元"; else bad 单元 "failed：$fl"; fi
else
  fail 单元 "systemctl --failed 出错"
fi
if hl="$(tail -n 1 "$LOG_DIR/health.log" 2>/dev/null)" && [ -n "$hl" ]; then
  case "$hl" in *OK) ok 健康巡检 "$hl" ;; *) bad 健康巡检 "最近一轮不是 OK：$hl" ;; esac
else
  fail 健康巡检 "读不到 $LOG_DIR/health.log"
fi
if j="$(journalctl -q -u pandora-serve -u pandora-worker -p warning --since "@$a_start" --no-pager -o cat 2>/dev/null)"; then
  if [ -z "$j" ]; then ok journal "升级后没有 warning 及以上"; else
    printf '%s\n' "$j" | head -n 5
    bad journal "升级后 pandora 服务有 $(printf '%s\n' "$j" | wc -l) 行 warning 及以上（多半是崩溃或被杀）"
  fi
else
  fail journal "journalctl 出错"
fi

# 日志一遍读完：serve、worker（连同 lumberjack 滚出来的旧文件）里对照窗口起的行，按「升级后 a / 对照 b」两段计数。
# 输出几种行（制表符分隔）：E 服务端报错类、F 前端报错类、FH 前端总数、R 接口、T 任务、X 读不了的文件数。
# 归类键与 panel/deploy/error-groups.sh（报错分组）同一套，改一边要同步另一边。
find_ok=1
lf="$(find "$LOG_DIR" -maxdepth 1 \( -name 'serve*.log*' -o -name 'worker*.log*' \) -newermt "@$b_start" 2>/dev/null)" || find_ok=0
mapfile -t log_files < <(printf '%s\n' "$lf" | sed '/^$/d' | sort)
as="$(date -d "@$a_start" +%FT%T)"; bs="$(date -d "@$b_start" +%FT%T)"
agg="$( [ "${#log_files[@]}" = 0 ] || { for f in "${log_files[@]}"; do p=serve; case "${f##*/}" in worker*) p=worker ;; esac
    # 读不了的文件记一行 !（前面补换行：坏的压缩文件可能已经吐出不带换行的半行）
    zcat -f -- "$f" 2>/dev/null | sed "s/^/$p\t/" || printf '\n!\t%s\n' "$f"; done | timeout 120 awk -F '\t' -v as="$as" -v bs="$bs" -v routes="$ROUTES" -v tasks="$TASKS" '
  function field(k, line,   r, v) {
    r = "\"" k "\":\"([^\"\\\\]|\\\\.)*\""
    if (!match(line, r)) return ""
    v = substr(line, RSTART + length(k) + 4, RLENGTH - length(k) - 5)
    gsub(/\\"/, "\"", v); gsub(/\\\\/, "\\", v)
    return v
  }
  function num(k, line) { return match(line, "\"" k "\":-?[0-9.]+") ? substr(line, RSTART + length(k) + 3, RLENGTH - length(k) - 3) + 0 : 0 }
  # 「浏览器 条数」按条数从多到少连成一句；c 是 名字 → 条数
  function ranked(c,   i, j, k, m, nm, out) {
    m = 0; for (k in c) nm[++m] = k
    for (i = 2; i <= m; i++) for (j = i; j > 1 && c[nm[j]] > c[nm[j - 1]]; j--) { k = nm[j]; nm[j] = nm[j - 1]; nm[j - 1] = k }
    out = ""; for (i = 1; i <= m; i++) out = out (i > 1 ? "，" : "") nm[i] " " c[nm[i]]
    return out
  }
  BEGIN {
    nt = split(tasks, tl, ","); for (i = 1; i <= nt; i++) want[tl[i]] = 1
    # 要看的接口预先放进去，一条请求都没有的也输出一行全 0（判无样本），不靠有流量才出现
    nr = split(routes, rl, ","); for (i = 1; i <= nr; i++) if (rl[i] != "") { j = index(rl[i], ":"); rk[substr(rl[i], 1, j - 1) " " substr(rl[i], j + 1)] = 1 }
  }
  $1 == "!" { rf++; next }
  {
    line = $2; t = substr(field("ts", line), 1, 19)
    if (t < bs) next
    sg = t >= as ? "a" : "b"
    lv = field("level", line); m = field("msg", line)
    # 带运维令牌的请求（"ops":true：升级探测、验收脚本）是我们自己发的，不算进接口统计
    if (m == "access" && nr && line !~ /"ops":true/) {
      r = field("method", line) " " field("route", line)
      if (r in rk) {
        st = num("status", line); n[sg, r]++; dur[sg, r] += num("dur_ms", line)
        if (st >= 500 && st != 499) c5[sg, r]++; else if (st >= 400) c4[sg, r]++; else c2[sg, r]++
      }
    }
    if ((m == "task done" || m == "task failed") && (field("task", line) in want)) {
      tk = field("task", line)
      if (m == "task done") { td[sg, tk]++; if (sg == "a" && t > last[tk]) last[tk] = t } else tf[sg, tk]++
    }
    if (lv !~ /^(warn|error|dpanic|panic|fatal)$/) next
    if (m == "前端报错") {
      k = field("message", line); gsub(/[0-9]+/, "N", k)
      k = field("name", line) ": " k; if (field("app", line) == "admin") k = "[后台] " k
      # 启动哨兵报的整页没起来，与 error-groups.sh 同一个归类键（只按消息，内核版本不进键）
      if (field("source", line) == "boot") k = "[启动失败] " k
      fk[k] = 1; fe[sg, k]++; ft[sg]++
      if (sg == "a") { b = field("browser", line); if (b == "") b = "?"; if (!((k, b) in nb)) bl[k] = bl[k] SUBSEP b; nb[k, b]++; tb[b]++ }
      if (!(k in pg)) pg[k] = field("page", line)
      next
    }
    k = field("msg", line); gsub(/[0-9]+/, "N", k)
    k = "[" $1 "] " lv ": " k
    r = field("route", line); if (r != "") k = k " route=" r
    c = field("code", line); if (c != "") k = k " code=" c
    bk[k] = 1; be[sg, k]++; if (lv != "warn") ber[k] = 1
  }
  END {
    printf "X\t%d\n", rf
    for (k in bk) printf "E\t%d\t%d\t%d\t%s\n", be["a", k], be["b", k], (k in ber), k
    printf "FH\t%d\t%d\t%s\n", ft["a"], ft["b"], ranked(tb)
    for (k in fk) {
      split("", one); mm = split(substr(bl[k], 2), p, SUBSEP); for (i = 1; i <= mm; i++) one[p[i]] = nb[k, p[i]]
      printf "F\t%d\t%d\t%s（%s；页面 %s）\n", fe["a", k], fe["b", k], k, ranked(one), pg[k]
    }
    for (r in rk) printf "R\t%s\t%d\t%d\t%d\t%d\t%.1f\t%d\t%d\t%d\t%d\t%.1f\n", r, n["a", r], c2["a", r], c4["a", r], c5["a", r], n["a", r] ? dur["a", r] / n["a", r] : 0, n["b", r], c2["b", r], c4["b", r], c5["b", r], n["b", r] ? dur["b", r] / n["b", r] : 0
    for (i = 1; i <= nt; i++) printf "T\t%s\t%d\t%d\t%d\t%d\t%s\n", tl[i], td["a", tl[i]], tf["a", tl[i]], td["b", tl[i]], tf["b", tl[i]], last[tl[i]]
  }'; printf 'Z\t%s\n' "${PIPESTATUS[1]}"; } )"
logs_ok=1
if (( ! find_ok )); then logs_ok=0; why="列不全 $LOG_DIR（find 出错）"
elif [ ! -r "$LOG_DIR/serve.log" ] || [ ! -r "$LOG_DIR/worker.log" ]; then logs_ok=0; why="$LOG_DIR 下 serve.log 或 worker.log 不存在或读不了"
else
  z="$(printf '%s\n' "$agg" | awk -F '\t' '$1 == "Z" { print $2 }')" || z=""
  x="$(printf '%s\n' "$agg" | awk -F '\t' '$1 == "X" { print $2 }')" || x=""
  if [ "$z" = 124 ]; then logs_ok=0; why="日志统计超过 120 秒被停下"
  elif ! [[ "$z" =~ ^[0-9]+$ && "$x" =~ ^[0-9]+$ ]]; then logs_ok=0; why="日志统计没有给出结果"
  elif [ "$z" != 0 ]; then logs_ok=0; why="日志统计出错（退出码 $z）"
  elif [ "$x" != 0 ]; then logs_ok=0; why="$x 个日志文件读不了"; fi
fi
rows() { printf '%s\n' "$agg" | awk -F '\t' -v t="$1" '$1 == t' ; }
# 二次统计：<awk 程序> 对某类行求几个整数；出错或结果不是整数就返回非零（调用方记采集失败，不落成 0）
sums() { local o; o="$(rows "$1" | awk -F '\t' "$2")" || return 1; [[ "$o" =~ ^[0-9]+( [0-9]+)*$ ]] || return 1; printf '%s' "$o"; }

sec "服务端报错（warn 及以上，升级后 / 对照，按升级后条数排）"
if (( logs_ok )); then
  rows E | sort -t "$(printf '\t')" -k2,2nr -k3,3nr | head -n 30 | awk -F '\t' '{ printf "%6d / %-6d %s\n", $2, $3, $5 }'
  if ! v="$(sums E '$4 == 1 { a += $2; b += $3; if ($2 >= 3 && $3 == 0) nn++ } END { print a + 0, b + 0, nn + 0 }')"; then fail 服务端报错 "二次统计出错"
  elif read -r ea eb en <<<"$v"; (( en > 0 )); then bad 服务端报错 "升级后新出现 $en 类 error 及以上（每类至少 3 条、对照里没有）；error 及以上共 $ea 条，对照 $eb 条"
  elif (( ea >= 5 && ea > 2 * eb )); then bad 服务端报错 "error 及以上升级后 $ea 条，是对照（$eb 条）的两倍以上"
  else ok 服务端报错 "error 及以上升级后 $ea 条，对照 $eb 条"; fi
else
  fail 服务端报错 "$why"
fi

sec "前端报错（浏览器经 POST /v1/client-errors 报上来的，已脱敏；升级后 / 对照）"
if (( logs_ok )); then
  rows FH | awk -F '\t' '$2 + $3 > 0 { printf "共 %d / %d 条；升级后按浏览器：%s\n", $2, $3, $4 }'
  rows F | sort -t "$(printf '\t')" -k2,2nr -k3,3nr | head -n 30 | awk -F '\t' '{ printf "%6d / %-6d %s\n", $2, $3, $4 }'
  if ! v="$(sums FH '{ a += $2; b += $3 } END { print a + 0, b + 0 }')" \
    || ! boot="$(sums F 'index($4, "[启动失败]") == 1 && $2 >= 2 && $3 == 0 { n++ } END { print n + 0 }')"; then fail 前端报错 "二次统计出错"
  elif read -r fa fb <<<"$v"; (( boot > 0 )); then bad 前端报错 "升级后新出现 $boot 类页面起不来（启动失败至少 2 条、对照里没有）"
  elif (( fa >= 10 && fa > 2 * fb )); then bad 前端报错 "升级后 $fa 条，是对照（$fb 条）的两倍以上"
  else ok 前端报错 "升级后 $fa 条，对照 $fb 条"; fi
else
  fail 前端报错 "$why"
fi

if [ -n "$ROUTES" ]; then
  sec "接口（升级后：请求 成功 4xx 5xx 平均毫秒 / 对照同列）"
  if (( logs_ok )); then
    want_n="$(printf '%s' "$ROUTES" | tr ',' '\n' | sed '/^$/d' | sort -u | wc -l)"
    r="$(rows R)"
    [ "$(printf '%s' "$r" | grep -c .)" = "$want_n" ] || fail 接口 "统计结果少了接口（要 $want_n 个）"
    while IFS=$'\t' read -r _ rt na a2 a4 a5 ad nb b2 b4 b5 bd; do
      [ -n "$rt" ] || continue
      printf '%s：%d %d %d %d %sms / %d %d %d %d %sms\n' "$rt" "$na" "$a2" "$a4" "$a5" "$ad" "$nb" "$b2" "$b4" "$b5" "$bd"
      d="请求 $na（成功 $a2、4xx $a4、5xx $a5，平均 ${ad}ms），对照 $nb（成功 $b2、4xx $b4、5xx $b5，平均 ${bd}ms）"
      # 5xx：至少 3 条，并且比对照多一倍以上或超过 5%；4xx（业务拒绝）：至少 5 条，比例比对照高一倍以上且至少高 20 个百分点
      if (( a5 >= 3 && (a5 > 2 * b5 || a5 * 20 > na) )); then bad "接口 $rt" "5xx 变多：$d"
      elif (( a4 >= 5 && nb > 0 && a4 * nb > 2 * b4 * na && a4 * 100 * nb >= (b4 * 100 + 20 * nb) * na )); then bad "接口 $rt" "4xx 比例变高：$d"
      elif (( a2 < MIN )); then nosample "接口 $rt" "成功请求不到 $MIN 次：$d"
      else ok "接口 $rt" "$d"; fi
    done <<<"$r"
  else
    fail 接口 "$why"
  fi
fi

if [ -n "$TASKS" ]; then
  sec "后台任务（升级后：成功 失败 / 对照同列）"
  if (( logs_ok )); then
    t="$(rows T)"
    [ "$(printf '%s' "$t" | grep -c .)" = "$(printf '%s' "$TASKS" | tr ',' '\n' | grep -c .)" ] || fail 任务 "统计结果少了任务"
    while IFS=$'\t' read -r _ tk ad af bd bf lt; do
      [ -n "$tk" ] || continue
      d="升级后成功 $ad 次、失败 $af 次${lt:+（最后一次成功 $lt）}，对照成功 $bd 次、失败 $bf 次"
      if (( af > 0 && (ad == 0 || bf == 0 || af * (bd + bf) > 2 * bf * (ad + af)) )); then bad "任务 $tk" "$d"
      elif (( ad == 0 )); then nosample "任务 $tk" "升级后还没执行过：$d"
      else ok "任务 $tk" "$d"; fi
    done <<<"$t"
  else
    fail 任务 "$why"
  fi
fi

sec 数据库
if v="$(pg "SELECT 'size ' || pg_size_pretty(pg_database_size(current_database())) || '，迁移 ' || (SELECT max(version_id) FROM goose_db_version WHERE is_applied) || '（' || (SELECT max(tstamp) FROM goose_db_version)::text || '），连接 ' || (SELECT count(*) FROM pg_stat_activity WHERE datname = current_database())")"; then
  ok 数据库 "$v"
else
  fail 数据库 "$(pg_err)"
fi
# 服务器长期离线（server_offline_long）是机器的事、不归开发（根 AGENTS.md「职责划分」）：升级前就在的只列出来，
# 升级后才出现的才算异常；别的违例（账本、订单、订阅对不上）不管什么时候开始的都算异常
if v="$(pg "SELECT CASE WHEN code = 'server_offline_long' AND failing_since < to_timestamp($a_start) THEN 'old' ELSE 'new' END, code || ' ' || count || ' 自 ' || failing_since FROM integrity_checks WHERE count > 0")"; then
  vn="$(printf '%s\n' "$v" | sed -n 's/^new | //p')"; vo="$(printf '%s\n' "$v" | sed -n 's/^old | //p')"
  [ -z "$vo" ] || printf '升级前就有（机器离线，不归开发）：%s\n' "$(printf '%s' "$vo" | tr '\n' ';')"
  # 每行都要认得出是 new 还是 old：有一行认不出就不知道漏没漏，记采集失败
  if printf '%s\n' "$v" | grep -q -v -E '^$|^(new|old) \| '; then fail 数据巡检 "查询结果认不出：$(printf '%s' "$v" | head -n 1)"
  elif [ -n "$vn" ]; then printf '%s\n' "$vn"; bad 数据巡检 "有违例（data-repair skill）：$(printf '%s' "$vn" | tr '\n' ';')"
  elif [ -n "$vo" ]; then ok 数据巡检 "只有升级前就在的服务器长期离线"
  else ok 数据巡检 "没有违例"; fi
else
  fail 数据巡检 "$(pg_err)"
fi

sec 节点
off=""
if v="$(pg "SELECT status, count(*) AS n, count(*) FILTER (WHERE last_heartbeat_at > now() - interval '90 seconds') AS online FROM servers WHERE deleted_at IS NULL GROUP BY 1 ORDER BY 1")" \
  && off="$(pg "SELECT count(*) FILTER (WHERE last_heartbeat_at IS NULL OR last_heartbeat_at < to_timestamp($a_start)), count(*) FILTER (WHERE last_heartbeat_at >= to_timestamp($a_start)) FROM servers WHERE deleted_at IS NULL AND status IN ('ready','draining') AND (last_heartbeat_at IS NULL OR last_heartbeat_at < now() - interval '90 seconds')")" \
  && [[ "$off" =~ ^[0-9]+\ \|\ [0-9]+$ ]]; then
  # 离线分两种：升级后（对照窗口之后）才断的心跳算这一版的异常；升级前就断了的是机器的事（不归开发），只列出来
  printf '%s\n' "$v"
  off_old="${off%% *}"; off_new="${off##* }"
  if (( off_old + off_new > 0 )); then
    # 明细查不出来就不知道是哪几台、是不是这一版掉的：记采集失败（已有新掉线的下面照样记异常）
    pg "SELECT CASE WHEN last_heartbeat_at >= to_timestamp($a_start) THEN '升级后掉线' ELSE '升级前就离线' END, name, coalesce((now() - last_heartbeat_at)::text, '从未') FROM servers WHERE deleted_at IS NULL AND status IN ('ready','draining') AND (last_heartbeat_at IS NULL OR last_heartbeat_at < now() - interval '90 seconds') ORDER BY last_heartbeat_at DESC NULLS LAST LIMIT 20" || fail 节点在线 "离线明细查不出来：$(pg_err)"; echo
  fi
  if (( off_new > 0 )); then bad 节点在线 "升级后 $off_new 台就绪服务器掉线（超过 90 秒没心跳）；另有 $off_old 台升级前就离线"
  elif (( off_old > 0 )); then ok 节点在线 "没有升级后掉线的；$off_old 台升级前就离线（不归开发）"
  else ok 节点在线 "就绪服务器都在线"; fi
else
  if [ -n "$off" ] && ! [[ "$off" =~ ^[0-9]+\ \|\ [0-9]+$ ]]; then fail 节点在线 "离线台数的查询结果认不出：$off"; else fail 节点在线 "$(pg_err)"; fi
fi
if v="$(pg "SELECT 'agent ' || coalesce(agent_version, '?') || '：' || count(*) FROM servers WHERE deleted_at IS NULL AND status IN ('ready','draining') GROUP BY agent_version ORDER BY count(*) DESC LIMIT 5")"; then
  ok 节点版本 "$(printf '%s' "$v" | tr '\n' ';')"
else
  fail 节点版本 "$(pg_err)"
fi
if v="$(pg "SELECT 'nodes ' || serving_status || '/' || coalesce(runtime_status, '-') || '：' || count(*) FROM nodes WHERE deleted_at IS NULL GROUP BY serving_status, runtime_status ORDER BY 1")" \
  && nbad="$(pg "SELECT count(*) FROM nodes WHERE deleted_at IS NULL AND serving_status = 'active' AND runtime_status IS DISTINCT FROM 'running'")"; then
  printf '%s\n' "$v"
  if [ "$nbad" = 0 ]; then ok 节点运行 "启用的节点都在 running"; else bad 节点运行 "$nbad 个启用的节点不是 running（后台节点页看原因）"; fi
else
  fail 节点运行 "$(pg_err)"
fi

sec 备份
# 备份只报两件事：上次失败、超过 26 小时没有新的。不查异地（用户 2026-11-30 定：不用异地备份）。
if res="$(systemctl show pandora-backup.service -p Result --value 2>/dev/null)" && [ -n "$res" ]; then
  printf 'pandora-backup：%s，上次结束 %s\n' "$res" "$(systemctl show pandora-backup.service -p ExecMainExitTimestamp --value)"
  [ "$res" = success ] || bad 备份结果 "上次备份 $res（journalctl -u pandora-backup）"
else
  fail 备份结果 "systemctl show pandora-backup 出错"
fi
bk="$("$INSTALL_DIR/bin/pandora" backup dir 2>/dev/null || echo "$SB/var/backups/pandora")"
if listing="$(ls -1t "$bk" 2>/dev/null)"; then
  latest="$(printf '%s\n' "$listing" | grep -m 1 -E '^pandora-postgres-.*\.dump\.age$')"
  if [ -n "$latest" ]; then
    age_h=$(( ($(date +%s) - $(stat -c %Y "$bk/$latest")) / 3600 ))
    d="最新 $latest（$age_h 小时前，$(du -h "$bk/$latest" | cut -f1)，封条 $([ -f "$bk/$latest.seal" ] && echo 有 || echo 无)）"
    if (( age_h < 26 )); then ok 备份 "$d"; else bad 备份 "超过 26 小时没有新备份：$d"; fi
  else
    bad 备份 "备份目录里没有加密备份"
  fi
  # 升级前备份（B1 起）放在 pre-upgrade/：pandora-ro 进不去 root 0700 的子目录，写「?」
  if [ -x "$bk/pre-upgrade" ] || [ ! -e "$bk/pre-upgrade" ]; then
    pre="$(find "$bk/pre-upgrade" -maxdepth 1 -type f -name 'pandora-postgres-*.dump.age' 2>/dev/null | wc -l)"
  else
    pre='?（巡检账号看不到）'
  fi
  printf '备份目录占用 %s；升级前备份 %s 份\n' "$(du -sh "$bk" 2>/dev/null | cut -f1)" "$pre"
  legacy="$(printf '%s\n' "$listing" | grep -c -E '^pre-upgrade-.*\.dump$')"
  [ "$legacy" = 0 ] || printf '旧版留下的明文升级前转储 %s 份（升级到新版时自动删）\n' "$legacy"
else
  fail 备份 "列不了备份目录 $bk"
fi

sec 磁盘
df -h / "$SB/var/backups/pandora" "$LOG_DIR" 2>/dev/null | awk 'NR == 1 || !seen[$1]++'
for m in / "$SB/var/backups/pandora"; do
  if p="$(df --output=pcent "$m" 2>/dev/null | tail -n 1 | tr -dc 0-9)" && [ -n "$p" ]; then
    if (( p < 85 )); then ok "磁盘 ${m#"$SB"}" "已用 $p%"; else bad "磁盘 ${m#"$SB"}" "已用 $p%"; fi
  else
    fail "磁盘 ${m#"$SB"}" "df 出错"
  fi
done

sec 结论
rc=0
for st in 异常 采集失败 无样本; do
  for it in "${ITEMS[@]}"; do
    IFS=$'\t' read -r s k d <<<"$it"
    [ "$s" = "$st" ] || continue
    printf -- '- [%s] %s：%s\n' "$s" "$k" "$d"
    case "$s" in 异常) rc=1 ;; 采集失败) (( rc == 1 )) || rc=2 ;; 无样本) (( rc != 0 )) || rc=3 ;; esac
  done
done
case "$rc" in 0) echo "结论 正常" ;; 1) echo "结论 异常" ;; 2) echo "结论 采集失败" ;; 3) echo "结论 无样本" ;; esac
exit "$rc"
