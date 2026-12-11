#!/usr/bin/env bash
# 生产面板机的只读巡检。在 orb 里跑：ssh prod-ro 'bash -s' < .agents/skills/prod-ops/check.sh（巡检账号 pandora-ro）；
# 以 root 跑（ssh prod）结果相同。
# 只读：不改文件、不起停服务；查库走只读事务、每条 10 秒超时；不打印任何秘密（只列键名）。
# 末尾一节「告警」逐行列出要处理的事；没有告警时那一节只有「无」。
set -uo pipefail
export LC_ALL=C.UTF-8
ALERTS=()
alert() { ALERTS+=("$*"); }
sec() { printf '\n== %s\n' "$*"; }
# root 经 psql.sh 以超级用户连；pandora-ro 经本机套接字 peer 认证连同名角色（install.sh 建，只读得到这里用到的列）
if [ "$(id -u)" = 0 ]; then
  pg_cmd=(/opt/pandora/deploy/psql.sh)
else
  pg_cmd=(psql -h /var/run/postgresql -p "$(pg_lsclusters --no-header 2>/dev/null | awk '$1 == 18 && $2 == "main" { print $3 }')" -d pandora)
fi
pg() {
  PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' \
    "${pg_cmd[@]}" -X -qtA -F ' | ' -c "$1" 2>&1
}

sec 主机
printf '%s，开机 %s，负载 %s\n' "$(. /etc/os-release && echo "$PRETTY_NAME")" "$(uptime -p)" "$(cut -d' ' -f1-3 /proc/loadavg)"
free -h | awk 'NR==2 {print "内存：已用 " $3 " / " $2 "，可用 " $7}'

sec 服务与版本
for u in pandora-serve pandora-worker; do
  st="$(systemctl show "$u" -p ActiveState -p ActiveEnterTimestamp -p NRestarts --value 2>/dev/null | tr '\n' ' ')"
  printf '%s：%s\n' "$u" "$st"
  systemctl is-active --quiet "$u" || alert "$u 不在运行"
done
printf '程序 sha256：%s\n' "$(sha256sum /opt/pandora/bin/pandora | cut -c1-16)"
printf 'release.env：%s\n' "$(grep -h '^PANDORA_RELEASE_VERSION=' /opt/pandora/release.env 2>/dev/null)"
for code in 9000 9001; do
  c="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "http://127.0.0.1:$code/readyz")"
  printf 'readyz :%s → %s\n' "$code" "$c"
  [ "$c" = 200 ] || alert "readyz :$code 回 $c"
done
systemctl --failed --no-legend --plain 2>/dev/null | awk '$1 ~ /^(pandora|postgresql@18|redis)/ {print "failed：" $1}' | while read -r l; do echo "$l"; done
fl="$(systemctl --failed --no-legend --plain 2>/dev/null | awk '$1 ~ /^(pandora|postgresql@18|redis)/' | wc -l)"
[ "$fl" = 0 ] || alert "有 $fl 个面板相关单元 failed（systemctl --failed）"
printf '巡检 health.log 最后一行：%s\n' "$(tail -n 1 /var/log/pandora/health.log 2>/dev/null)"
tail -n 1 /var/log/pandora/health.log 2>/dev/null | grep -q 'OK$' || alert "healthcheck 最近一轮不是 OK：$(tail -n 1 /var/log/pandora/health.log)"
if [ -f /var/lib/pandora-upgrade/history ]; then printf '最近一次升级/回滚：%s\n' "$(tail -n 1 /var/lib/pandora-upgrade/history)"; fi

sec 日志（最近 1 小时 warn 及以上，按消息计数）
since="$(date -d '-1 hour' +%FT%T)"
for f in /var/log/pandora/serve.log /var/log/pandora/worker.log; do
  echo "${f##*/}："
  out="$(awk -v s="$since" '/"level":"(error|warn|dpanic|panic|fatal)"/ {
      t = ""; if (match($0, /"ts":"[^"]*"/)) t = substr($0, RSTART + 6, 19); if (t < s) next
      lv = ""; if (match($0, /"level":"[a-z]*"/)) lv = substr($0, RSTART + 9, RLENGTH - 10)
      m = ""; if (match($0, /"msg":"[^"]*"/)) m = substr($0, RSTART + 7, RLENGTH - 8)
      print lv ": " m }' "$f" 2>/dev/null | sort | uniq -c | sort -rn | head -n 10)"
  printf '%s\n' "${out:-  （无）}"
  n="$(printf '%s\n' "$out" | awk '$2 ~ /^(error|dpanic|panic|fatal):/ {s += $1} END {print s + 0}')"
  [ "$n" = 0 ] || alert "${f##*/} 最近 1 小时有 $n 条 error 及以上"
done
j="$(journalctl -u pandora-serve -u pandora-worker -p warning --since '-1h' --no-pager -o cat 2>/dev/null | head -n 5)"
[ -z "$j" ] || { echo "journal（warning 及以上）："; printf '%s\n' "$j"; alert 'journal 里有 pandora 服务的 warning 及以上（多半是崩溃或被杀）'; }

sec 前端报错排行（最近 24 小时，按消息计数）
# 浏览器经 POST /v1/client-errors 报上来的（clientlog 模块），serve.log 里 msg 为「前端报错」的 warn，已在服务端脱敏。
# 连同 lumberjack 滚出来的旧文件一起读；消息里的数字归成 N 再归类，每类附各浏览器的条数与第一次见到的页面。
since24="$(date -d '-24 hours' +%FT%T)"
mapfile -t fe_files < <(find /var/log/pandora -maxdepth 1 -name 'serve*.log*' -newermt '-25 hours' 2>/dev/null | sort)
# 统计最多 60 秒（上报有限流，正常远用不了），超时就说明一句，不挡后面的数据库、节点、告警几节。
fe="$( [ "${#fe_files[@]}" = 0 ] || { zcat -f -- "${fe_files[@]}" 2>/dev/null | timeout 60 awk -v s="$since24" '
  function field(k,   re, v) {
    re = "\"" k "\":\"([^\"\\\\]|\\\\.)*\""
    if (!match($0, re)) return ""
    v = substr($0, RSTART + length(k) + 4, RLENGTH - length(k) - 5)
    gsub(/\\"/, "\"", v); gsub(/\\\\/, "\\", v)
    return v
  }
  # 「浏览器 条数」按条数从多到少连成一句；c 是 名字 → 条数
  function ranked(c,   i, j, k, m, nm, out) {
    m = 0; for (k in c) nm[++m] = k
    for (i = 2; i <= m; i++) for (j = i; j > 1 && c[nm[j]] > c[nm[j - 1]]; j--) { k = nm[j]; nm[j] = nm[j - 1]; nm[j - 1] = k }
    out = ""; for (i = 1; i <= m; i++) out = out (i > 1 ? "，" : "") nm[i] " " c[nm[i]]
    return out
  }
  /"msg":"前端报错"/ {
    t = ""; if (match($0, /"ts":"[^"]*"/)) t = substr($0, RSTART + 6, 19); if (t < s) next
    m = field("message"); gsub(/[0-9]+/, "N", m)
    k = field("name") ": " m; if (field("app") == "admin") k = "[后台] " k
    # 启动哨兵报的整页没起来，与 panel/deploy/error-groups.sh 同一个归类键
    if (field("source") == "boot") { e = field("engine"); if (e == "") e = "?"; k = "[启动失败] " e " " k }
    b = field("browser"); if (b == "") b = "?"
    # 每类自己记见过的浏览器（bl[k]），输出时只查这几个，不扫全部「类别 × 浏览器」组合
    if (!((k, b) in nb)) bl[k] = bl[k] SUBSEP b
    n[k]++; nb[k, b]++; tb[b]++; total++
    if (!(k in pg)) pg[k] = field("page")
  }
  END {
    if (!total) exit
    printf "0\t共 %d 条；按浏览器：%s\n", total, ranked(tb)
    for (k in n) {
      split("", one); m = split(substr(bl[k], 2), p, SUBSEP); for (i = 1; i <= m; i++) one[p[i]] = nb[k, p[i]]
      printf "%d\t%6d  %s（%s；页面 %s）\n", n[k], n[k], k, ranked(one), pg[k]
    }
  }'; [ "${PIPESTATUS[1]}" != 124 ] || printf '0\t（统计超过 60 秒被停下，排行不全）\n'; } | sort -t "$(printf '\t')" -k1,1nr | awk -F '\t' '$1 == 0 {head = $2; next} {rows[++r] = $2} END {if (head != "") print head; for (i = 1; i <= r && i <= 30; i++) print rows[i]}')"
printf '%s\n' "${fe:-（无）}"

sec 服务端报错排行（最近 24 小时，按消息计数）
# serve、worker 两个日志里 warn 及以上的行（不含上一节的「前端报错」），连同滚出来的旧文件一起读。
# 归类键：进程、级别、消息，加上路由模板与错误码（有的话）；不取 error 字段（里面可能有原始细节）。消息里的数字归成 N。
# 归类键与 panel/deploy/error-groups.sh（报错分组）同一套，改一边要同步另一边。
mapfile -t be_files < <(find /var/log/pandora -maxdepth 1 \( -name 'serve*.log*' -o -name 'worker*.log*' \) -newermt '-25 hours' 2>/dev/null | sort)
be="$( [ "${#be_files[@]}" = 0 ] || { for f in "${be_files[@]}"; do p=serve; case "${f##*/}" in worker*) p=worker ;; esac; zcat -f -- "$f" 2>/dev/null | sed "s/^/$p\t/"; done | timeout 60 awk -F '\t' -v s="$since24" '
  function field(k, line,   re, v) {
    re = "\"" k "\":\"([^\"\\\\]|\\\\.)*\""
    if (!match(line, re)) return ""
    v = substr(line, RSTART + length(k) + 4, RLENGTH - length(k) - 5)
    gsub(/\\"/, "\"", v); gsub(/\\\\/, "\\", v)
    return v
  }
  $2 ~ /"level":"(warn|error|dpanic|panic|fatal)"/ && $2 !~ /"msg":"前端报错"/ {
    t = field("ts", $2); if (substr(t, 1, 19) < s) next
    m = field("msg", $2); gsub(/[0-9]+/, "N", m)
    k = "[" $1 "] " field("level", $2) ": " m
    r = field("route", $2); if (r != "") k = k " route=" r
    c = field("code", $2); if (c != "") k = k " code=" c
    n[k]++
  }
  END { for (k in n) printf "%d\t%6d  %s\n", n[k], n[k], k }'; [ "${PIPESTATUS[1]}" != 124 ] || printf '999999999\t（统计超过 60 秒被停下，排行不全）\n'; } | sort -t "$(printf '\t')" -k1,1nr | cut -f2- | head -n 30)"
printf '%s\n' "${be:-（无）}"

sec 数据库
pg "SELECT 'size ' || pg_size_pretty(pg_database_size(current_database())) || '，迁移 ' || (SELECT max(version_id) FROM goose_db_version WHERE is_applied) || '（' || (SELECT max(tstamp) FROM goose_db_version)::text || '），连接 ' || (SELECT count(*) FROM pg_stat_activity WHERE datname = current_database())"
v="$(pg "SELECT code || ' ' || count || ' 自 ' || failing_since FROM integrity_checks WHERE count > 0")"
if [ -n "$v" ]; then echo "数据巡检违例："; printf '%s\n' "$v"; alert '数据巡检有违例（data-repair skill）'; fi

sec 节点
pg "SELECT status, count(*) AS n, count(*) FILTER (WHERE last_heartbeat_at > now() - interval '90 seconds') AS online FROM servers WHERE deleted_at IS NULL GROUP BY 1 ORDER BY 1"
off="$(pg "SELECT count(*) FROM servers WHERE deleted_at IS NULL AND status IN ('ready','draining') AND (last_heartbeat_at IS NULL OR last_heartbeat_at < now() - interval '90 seconds')")"
if [ "$off" != 0 ]; then
  pg "SELECT name, coalesce((now() - last_heartbeat_at)::text, '从未') FROM servers WHERE deleted_at IS NULL AND status IN ('ready','draining') AND (last_heartbeat_at IS NULL OR last_heartbeat_at < now() - interval '90 seconds') ORDER BY last_heartbeat_at NULLS FIRST LIMIT 20"
  alert "$off 台就绪服务器离线（超过 90 秒没心跳）"
fi
pg "SELECT 'agent ' || coalesce(agent_version, '?') || '：' || count(*) FROM servers WHERE deleted_at IS NULL AND status IN ('ready','draining') GROUP BY agent_version ORDER BY count(*) DESC LIMIT 5"
pg "SELECT 'nodes ' || serving_status || '/' || coalesce(runtime_status, '-') || '：' || count(*) FROM nodes WHERE deleted_at IS NULL GROUP BY serving_status, runtime_status ORDER BY 1"
bad="$(pg "SELECT count(*) FROM nodes WHERE deleted_at IS NULL AND serving_status = 'active' AND runtime_status IS DISTINCT FROM 'running'")"
[ "$bad" = 0 ] || alert "$bad 个启用的节点不是 running（后台节点页看原因）"

sec 备份
printf 'pandora-backup：%s，上次结束 %s\n' "$(systemctl show pandora-backup.service -p Result --value)" "$(systemctl show pandora-backup.service -p ExecMainExitTimestamp --value)"
[ "$(systemctl show pandora-backup.service -p Result --value)" = success ] || alert '上次备份失败（journalctl -u pandora-backup）'
bk="$(/opt/pandora/bin/pandora backup dir 2>/dev/null || echo /var/backups/pandora)"
latest="$(ls -1t "$bk"/pandora-postgres-*.dump.age 2>/dev/null | head -n 1)"
if [ -n "$latest" ]; then
  age_h=$(( ($(date +%s) - $(stat -c %Y "$latest")) / 3600 ))
  printf '最新：%s（%s 小时前，%s，封条 %s）\n' "${latest##*/}" "$age_h" "$(du -h "$latest" | cut -f1)" "$([ -f "$latest.seal" ] && echo 有 || echo 无)"
  (( age_h < 26 )) || alert "超过 26 小时没有新备份（最新一份是 $age_h 小时前）"
else
  alert '超过 26 小时没有新备份（备份目录里没有加密备份）'
fi
# 升级前备份（B1 起）：加密的 pandora-postgres-*.dump.age 放在 pre-upgrade/，install 只留最新 2 份、不超过 7 天
# pandora-ro 只能列备份目录本身（root 0700 的子目录进不去）：占用只算得到顶层，升级前备份数写「?」
if [ -x "$bk/pre-upgrade" ] || [ ! -e "$bk/pre-upgrade" ]; then
  pre="$(find "$bk/pre-upgrade" -maxdepth 1 -type f -name 'pandora-postgres-*.dump.age' 2>/dev/null | wc -l)"
else
  pre='?（巡检账号看不到）'
fi
printf '备份目录占用 %s；升级前备份 %s 份\n' "$(du -sh "$bk" 2>/dev/null | cut -f1)" "$pre"
# 旧版留下的明文 pre-upgrade-*.dump：新版第一次升级会删掉，还在说明这台没升过新版
legacy="$(find "$bk" -maxdepth 1 -type f -name 'pre-upgrade-*.dump' | wc -l)"
[ "$legacy" = 0 ] || printf '旧版留下的明文升级前转储 %s 份（升级到新版时自动删）\n' "$legacy"
# 备份只报两件事：上次失败、超过 26 小时没有新的。不查异地（用户 2026-11-30 定：不用异地备份）。

sec 磁盘
df -h / /var/backups/pandora /var/log/pandora 2>/dev/null | awk 'NR == 1 || !seen[$1]++'
for m in / /var/backups/pandora; do
  p="$(df --output=pcent "$m" 2>/dev/null | tail -n 1 | tr -dc 0-9)"
  [ -z "$p" ] || (( p < 85 )) || alert "$m 已用 $p%"
done

sec 告警
if [ "${#ALERTS[@]}" = 0 ]; then echo 无; else printf -- '- %s\n' "${ALERTS[@]}"; fi
