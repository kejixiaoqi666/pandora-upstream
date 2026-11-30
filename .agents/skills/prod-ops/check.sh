#!/usr/bin/env bash
# 生产面板机的只读巡检。在 orb 里跑：ssh prod 'bash -s' < .agents/skills/prod-ops/check.sh
# 只读：不改文件、不起停服务；查库走只读事务、每条 10 秒超时；不打印任何秘密（只列键名）。
# 末尾一节「告警」逐行列出要处理的事；没有告警时那一节只有「无」。
set -uo pipefail
export LC_ALL=C.UTF-8
ALERTS=()
alert() { ALERTS+=("$*"); }
sec() { printf '\n== %s\n' "$*"; }
pg() {
  PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' \
    /opt/pandora/deploy/psql.sh -X -qtA -F ' | ' -c "$1" 2>&1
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
  (( age_h < 30 )) || alert "最新备份已是 $age_h 小时前"
  [ -f "$latest.seal" ] || alert '最新备份没有封条'
else
  alert '备份目录里没有加密备份'
fi
printf '备份目录占用 %s；升级前明文转储 %s 份\n' "$(du -sh "$bk" | cut -f1)" "$(ls -1 "$bk"/pre-upgrade-*.dump 2>/dev/null | wc -l)"
offsite=''
[ -f /etc/pandora/backup-webdav.json ] && offsite='WebDAV（backup-webdav.json）'
hook="$(awk -F= '$1 == "PANDORA_BACKUP_REMOTE_HOOK" {print $2}' /etc/pandora/deploy.env)"
[ -z "$hook" ] || offsite="${offsite:+$offsite + }远端钩子 $hook"
if [ -n "$offsite" ]; then
  echo "异地：$offsite"
  last="$(journalctl -u pandora-backup --since '-2d' --no-pager -o cat 2>/dev/null | grep -E 'offsite upload OK|webdav backup upload complete' | tail -n 1)"
  printf '最近一次异地成功：%s\n' "${last:-（2 天内没有）}"
  [ -n "$last" ] || alert '2 天内没有成功的异地备份'
else
  echo '异地：未配置'
  alert '异地备份没有配置（或被注释停用）'
fi

sec 磁盘
df -h / /var/backups/pandora /var/log/pandora 2>/dev/null | awk 'NR == 1 || !seen[$1]++'
for m in / /var/backups/pandora; do
  p="$(df --output=pcent "$m" 2>/dev/null | tail -n 1 | tr -dc 0-9)"
  [ -z "$p" ] || (( p < 85 )) || alert "$m 已用 $p%"
done

sec 告警
if [ "${#ALERTS[@]}" = 0 ]; then echo 无; else printf -- '- %s\n' "${ALERTS[@]}"; fi
