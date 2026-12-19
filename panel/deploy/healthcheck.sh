#!/usr/bin/env bash
# 面板健康巡检（pandora-health.timer 每 10 分钟一次，以 root 跑）。
#
# 设计成「无声则无事」：一切正常时只往 /var/log/pandora/health.log 追一行 OK，不打扰任何人。
# 有问题才退非零 —— systemd 会把这个单元记成 failed，systemctl list-units --failed 一眼能看见。
#
# 查的：pandora-serve / pandora-worker 两个服务、用户端与后台的 /readyz、worker 与定时任务调度器的 asynq 心跳、
# Redis、PostgreSQL、磁盘、备份新鲜度、面板 HTTPS 证书剩余天数与续期结论、通知积压、节点集体失联。
#
# 本脚本不自己推消息：每一轮的结论作为心跳发给外部探测站（PANDORA_HEARTBEAT_URL，见 send_heartbeat），探测站推值班插件，
# 值班线程跑 prod-ops 的 check.sh 读这里的原文（xiaobai 2026-12-19 定，去掉 Telegram 告警渠道）。不靠面板自己的通知链路：
# 面板挂了的时候，恰恰是它最不可信。
#
# 口令只经环境变量交给单个客户端（psql 的 PGPASSWORD、redis-cli 的 REDISCLI_AUTH），心跳地址（含令牌）经 curl 的
# 标准输入配置传：都不进命令行参数。
set -u

# 安装根目录取自脚本自己的位置（<根>/deploy/healthcheck.sh，即 /opt/pandora），不写死路径。
# HEALTHCHECK_* 只给桩测试覆盖（healthcheck_mock_test.sh 以 HEALTHCHECK_LIB=1 source 本文件取函数）。
ROOT="${HEALTHCHECK_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." 2>/dev/null && pwd)}"
LOG_DIR="${HEALTHCHECK_LOG_DIR:-/var/log/pandora}"
LOG="$LOG_DIR/health.log"
DEPLOY_ENV="${HEALTHCHECK_DEPLOY_ENV:-/etc/pandora/deploy.env}"
SECRETS_ENV="${HEALTHCHECK_SECRETS_ENV:-/etc/pandora/secrets.env}"
CONFIG_FILE="${HEALTHCHECK_CONFIG:-/etc/pandora/config.yaml}"
PANDORA_BIN="${HEALTHCHECK_PANDORA_BIN:-$ROOT/bin/pandora}"

PROBLEMS=()
note(){ PROBLEMS+=("$1"); }

# 逐键读 KEY=VALUE 文件里的一个值（不 source：deploy.env 与 secrets.env 里的值不进本脚本的环境，也不执行任何内容）。
# 去掉一层成对的单引号或双引号
#   file_value <文件> <键>
file_value() {
  local v
  v="$(awk -v k="$2" 'index($0, k "=") == 1 { sub(/^[^=]*=/, ""); v = $0 } END { print v }' "$1" 2>/dev/null)"
  if [[ "$v" =~ ^\"(.*)\"$ ]] || [[ "$v" =~ ^\'(.*)\'$ ]]; then v="${BASH_REMATCH[1]}"; fi
  printf '%s' "$v"
}

# 读 config.yaml 顶层的一个标量（如 public_base_url）；没有或文件读不到时为空。只认「键: 值」一行的写法
#   config_scalar <文件> <键>
config_scalar() {
  local v
  v="$(awk -v k="$2" 'index($0, k ":") == 1 { sub(/^[^:]*:[[:space:]]*/, ""); sub(/[[:space:]]+#.*$/, ""); sub(/[[:space:]]+$/, ""); v = $0 } END { print v }' "$1" 2>/dev/null)"
  if [[ "$v" =~ ^\"(.*)\"$ ]] || [[ "$v" =~ ^\'(.*)\'$ ]]; then v="${BASH_REMATCH[1]}"; fi
  printf '%s' "$v"
}

#--- HTTPS 证书 ---
# 面板自身的 HTTPS（nginx 用的证书，edge-tls.sh 管；节点入站证书在节点机上（file 模式），不归这里）。
# 主机取对外地址 public_base_url（域名或公网 IPv4）。查的是 nginx 此刻真正下发的那张（经回环 443），
# 阈值按证书自己的寿命缩放：剩余不到寿命的 1/3（最多 14 天）才警告。6 天的 IP 证书过半就续，
# 约剩 2.2 天才报；90 天的域名证书 certbot 剩 30 天续，仍按 14 天报。
# 续期 timer（edge-tls.sh renew）的结论也接到这里：上次续期出错、或 timer 超过 36 小时没跑。
EDGE_CONF="${EDGE_CONF:-/etc/nginx/conf.d/pandora.conf}"
TLS_STATUS_FILE="${TLS_STATUS_FILE:-/var/lib/pandora/tls/status}"
PUBLIC_BASE_URL="${PUBLIC_BASE_URL:-}"

# openssl 打的日期或 ISO 时间转成 epoch 秒；GNU date 与 BSD date 都认
date_epoch() {
  date -u -d "$1" +%s 2>/dev/null \
    || date -u -j -f '%b %e %T %Y %Z' "$1" +%s 2>/dev/null \
    || date -u -j -f '%Y-%m-%dT%H:%M:%SZ' "$1" +%s 2>/dev/null
}

# nginx 在回环 443 上给这个主机下发的证书（PEM）。IP 不发 SNI（RFC 6066 不许填 IP），
# 与浏览器用 IP 直连时一致
served_cert() {
  local sni=()
  [[ "$1" =~ ^[0-9.]+$ ]] || sni=(-servername "$1")
  echo | timeout 10 openssl s_client -connect 127.0.0.1:443 "${sni[@]}" 2>/dev/null | openssl x509 2>/dev/null
}

check_tls() {
  local url host pem end start now left life threshold result message checked checked_at
  url="${PUBLIC_BASE_URL:-}"; url="${url%/}"
  # 没走 HTTPS 边缘的部署（没有 pandora.conf、对外地址不是 https://主机）不查
  [ -f "$EDGE_CONF" ] || return 0
  [[ "$url" =~ ^https://([^/:]+)$ ]] || return 0
  host="${BASH_REMATCH[1],,}"
  now=$(date -u +%s)
  pem="$(served_cert "$host")"
  if [ -z "$pem" ]; then
    note "取不到 https://$host 在用的证书（nginx 没在 443 上提供 HTTPS？）"
  else
    end=$(printf '%s\n' "$pem" | openssl x509 -noout -enddate 2>/dev/null | cut -d= -f2)
    start=$(printf '%s\n' "$pem" | openssl x509 -noout -startdate 2>/dev/null | cut -d= -f2)
    end=$(date_epoch "$end"); start=$(date_epoch "$start")
    if [ -z "$end" ] || [ -z "$start" ]; then
      note "读不出 https://$host 证书的有效期"
    else
      left=$(( end - now )); life=$(( end - start ))
      threshold=$(( life / 3 )); [ "$threshold" -lt $(( 14 * 86400 )) ] || threshold=$(( 14 * 86400 ))
      if [ "$left" -le 0 ]; then
        note "https://$host 的证书已过期"
      elif [ "$left" -lt "$threshold" ]; then
        note "https://$host 的证书还剩 $(( left / 3600 )) 小时到期（寿命 $(( life / 86400 )) 天，续期没跟上）"
      fi
    fi
  fi
  [ -f "$TLS_STATUS_FILE" ] || return 0
  result=$(awk -F= '$1 == "RESULT" { sub(/^[^=]*=/, ""); print }' "$TLS_STATUS_FILE")
  message=$(awk -F= '$1 == "MESSAGE" { sub(/^[^=]*=/, ""); print }' "$TLS_STATUS_FILE")
  checked_at=$(awk -F= '$1 == "CHECKED_AT" { sub(/^[^=]*=/, ""); print }' "$TLS_STATUS_FILE")
  [ "$result" != error ] || note "HTTPS 证书续期出错：$message（sudo $ROOT/deploy/edge-tls.sh status）"
  checked=$(date_epoch "$checked_at")
  if [ -n "$checked" ] && [ $(( now - checked )) -gt $(( 36 * 3600 )) ]; then
    note "证书续期 timer 超过 36 小时没跑（systemctl status pandora-tls-renew.timer）"
  fi
}

#--- 数据库 ---
# 本机客户端经 127.0.0.1:POSTGRES_PORT 以 postgres 超级用户连（deploy.env 的 POSTGRES_SUPER_PASSWORD），
# 口令只经 PGPASSWORD 给这一个 psql。连库 5 秒放弃；连上之后每条查询再限 10 秒（锁等待、IO 挂住时不把巡检拖到
# systemd 的 120 秒超时，那样一条告警也发不出）。PGOPTIONS 整个由这里给，调用方环境里的不带进来。
# 第一条 SELECT 1 失败后（DB_DOWN=1）后面的查询不再去连：已记了「数据库连不上」，不必每条再等一轮
DB_DOWN=0
PG_PORT=""
PG_DB=""
PG_PASSWORD=""
db_query() {
  [ "$DB_DOWN" != 1 ] || return 1
  [[ "$PG_PORT" =~ ^[0-9]+$ ]] && [ -n "$PG_DB" ] && [ -n "$PG_PASSWORD" ] || return 1
  PGPASSWORD="$PG_PASSWORD" PGCONNECT_TIMEOUT=5 PGSSLMODE=disable PGOPTIONS='-c statement_timeout=10s' \
    psql -h 127.0.0.1 -p "$PG_PORT" -U postgres -d "$PG_DB" -X -tAc "$1"
}

# 查一个计数：成功时把数字写进变量 $1、返回 0。查询失败、超时（statement_timeout 取消时 psql 非零退出、
# 没有输出）或输出不是一个数字时，记一条「<检查项>查询失败或超时」并返回 1——不能当成「查出 0」记 OK。
# 数据库已判为连不上（DB_DOWN=1）时不再重复报，前面已记了一条
#   db_count <变量名> <检查项> <SQL>
db_count() {
  local out
  printf -v "$1" '%s' ''
  [ "$DB_DOWN" != 1 ] || return 1
  if out=$(db_query "$3" 2>/dev/null) && [[ "$out" =~ ^[[:space:]]*([0-9]+)[[:space:]]*$ ]]; then
    printf -v "$1" '%s' "${BASH_REMATCH[1]}"
    return 0
  fi
  note "$2查询失败或超时（每条查询限 10 秒）"
  return 1
}

#--- Redis 与 worker 心跳 ---
# 连接串取 /etc/pandora/secrets.env 的 PANDORA_REDIS_URL（redis://[用户][:口令]@主机:端口[/库号]，rediss:// 走 TLS），
# 口令只经 REDISCLI_AUTH 给这一个 redis-cli。worker 进程里的 asynq Server 每 5 秒往 asynq:servers（有序集合，
# 分数是过期时刻）写一次心跳，Scheduler 同样写 asynq:schedulers：数「还没过期」的成员就知道 worker 在不在、卡没卡住
REDIS_HOST=""
REDIS_PORT=""
REDIS_DB=""
REDIS_USER=""
REDIS_PASS=""
REDIS_TLS=0
# 解析连接串到上面几个变量；格式不对返回 1
parse_redis_url() {
  local url="$1"
  REDIS_HOST=""; REDIS_PORT=6379; REDIS_DB=0; REDIS_USER=""; REDIS_PASS=""; REDIS_TLS=0
  [[ "$url" =~ ^(rediss?)://(([^:@/]*)(:([^@/]*))?@)?([A-Za-z0-9.-]+|\[[0-9A-Fa-f:]+\])(:([0-9]+))?(/([0-9]+))?/?(\?.*)?$ ]] || return 1
  [ "${BASH_REMATCH[1]}" != rediss ] || REDIS_TLS=1
  REDIS_USER="${BASH_REMATCH[3]}"
  REDIS_PASS="${BASH_REMATCH[5]}"
  REDIS_HOST="${BASH_REMATCH[6]}"; REDIS_HOST="${REDIS_HOST#[}"; REDIS_HOST="${REDIS_HOST%]}"
  [ -z "${BASH_REMATCH[8]}" ] || REDIS_PORT="${BASH_REMATCH[8]}"
  [ -z "${BASH_REMATCH[10]}" ] || REDIS_DB="${BASH_REMATCH[10]}"
  # 口令里的 %XX 解码（安装器生成的是十六进制口令，用不到；手填的带特殊字符时才需要）
  if [[ "$REDIS_PASS" == *%* ]]; then REDIS_PASS="$(printf '%b' "${REDIS_PASS//%/\\x}")"; fi
  return 0
}
redis_cmd() {
  local args=(--no-auth-warning -h "$REDIS_HOST" -p "$REDIS_PORT" -n "$REDIS_DB")
  [ -z "$REDIS_USER" ] || args+=(--user "$REDIS_USER")
  [ "$REDIS_TLS" != 1 ] || args+=(--tls)
  REDISCLI_AUTH="$REDIS_PASS" timeout 5 redis-cli "${args[@]}" "$@"
}

# 可单测的部分到此为止
if [ "${HEALTHCHECK_LIB:-}" = 1 ]; then
  return 0 2>/dev/null || exit 0
fi

cd "$ROOT" || exit 1
# health.log 写不进去时不能让「无声则无事」变成「无声且无记录」：目录不在就试着建，建不了就只写 journal
mkdir -p "$LOG_DIR" 2>/dev/null || true
PG_PORT="$(file_value "$DEPLOY_ENV" POSTGRES_PORT)"
PG_DB="$(file_value "$DEPLOY_ENV" POSTGRES_DB)"
PG_PASSWORD="$(file_value "$DEPLOY_ENV" POSTGRES_SUPER_PASSWORD)"
PUBLIC_BASE_URL="${PUBLIC_BASE_URL:-$(config_scalar "$CONFIG_FILE" public_base_url)}"

#--- 服务存活 ---
for s in pandora-serve pandora-worker; do
  st=$(systemctl is-active "$s" 2>/dev/null)
  [ "$st" = "active" ] || note "服务 $s 状态为 $st"
  # 常驻巡检能看到两次探活之间已经自行拉起的服务。只告警，不用旧部署的基线决定回滚。
  props=$(LC_ALL=C systemctl show "$s" -p NRestarts -p ActiveEnterTimestamp 2>/dev/null)
  if [[ $st == active && $props =~ NRestarts=[1-9] ]]; then
    started=$(sed -n 's/^ActiveEnterTimestamp=//p' <<<"$props")
    if [ -n "$started" ] && epoch=$(date -d "$started" +%s 2>/dev/null) && (( $(date +%s) - epoch < 900 )); then
      note "服务 $s 最近自动重启（$started），检查 journalctl -u $s"
    fi
  fi
done

#--- HTTP 就绪 ---
# 探的是 /readyz（serve 自己再 ping 一次 PostgreSQL 与 Redis）而不是 systemd 的状态：
# 进程活着但卡死在死锁里是最常见也最难发现的一种「假活」
for pair in "public:9000" "admin:9001"; do
  name=${pair%%:*}; port=${pair##*:}
  code=$(curl -sS -o /dev/null -w '%{http_code}' -m 8 "http://127.0.0.1:$port/readyz" 2>/dev/null)
  [ "$code" = "200" ] || note "$name 端口 $port 探活返回 ${code:-无响应}（/readyz）"
done

#--- Redis 与 worker ---
if ! parse_redis_url "$(file_value "$SECRETS_ENV" PANDORA_REDIS_URL)"; then
  note "读不出 Redis 连接串（$SECRETS_ENV 的 PANDORA_REDIS_URL）"
elif [ "$(redis_cmd PING 2>/dev/null)" != PONG ]; then
  note "Redis 连不上（或 5 秒内没回 PING）"
else
  now_s=$(date +%s)
  servers=$(redis_cmd ZCOUNT asynq:servers "$now_s" +inf 2>/dev/null)
  if ! [[ "$servers" =~ ^[0-9]+$ ]]; then
    note "读不出 worker 心跳（asynq:servers）"
  elif [ "$servers" -lt 1 ]; then
    note "worker 没有心跳（后台任务没人处理：systemctl status pandora-worker）"
  fi
  schedulers=$(redis_cmd ZCOUNT asynq:schedulers "$now_s" +inf 2>/dev/null)
  if ! [[ "$schedulers" =~ ^[0-9]+$ ]]; then
    note "读不出定时任务调度器心跳（asynq:schedulers）"
  elif [ "$schedulers" -lt 1 ]; then
    note "定时任务调度器没有心跳（到期、续费、清理都不会跑：systemctl status pandora-worker）"
  fi
fi

#--- 数据库 ---
if ! db_query 'SELECT 1' >/dev/null 2>&1; then
  note "数据库连不上（或 10 秒内查不出 SELECT 1）"
  DB_DOWN=1
fi

#--- 磁盘 ---
# /tmp 单列：它常是单独的小 tmpfs，被塞满过一次，表现是链接器报 no space left，而根分区当时还剩几十 G。
for mp in / /tmp; do
  use=$(df --output=pcent "$mp" 2>/dev/null | tail -1 | tr -dc '0-9')
  [ -n "$use" ] || continue
  [ "$use" -lt 85 ] || note "$mp 已用 ${use}%"
done

#--- 备份新鲜度 ---
# 只看「有没有跑」不够：备份脚本失败时旧文件还在，目录看着是满的。所以看最新那份的年龄。
# 目录取 config 的 backup.dir（pandora backup dir），与备份脚本、系统状态页是同一个
BK="${HEALTHCHECK_BACKUP_DIR:-$("$PANDORA_BIN" backup dir 2>/dev/null)}"
if [ -z "$BK" ]; then
  note "读不出备份目录（$PANDORA_BIN backup dir 失败）"
else
  newest=$(ls -t "$BK"/pandora-postgres-*.dump.age 2>/dev/null | head -1)
  if [ -z "$newest" ]; then
    note "备份目录 $BK 里没有任何备份"
  else
    # 每小时一次（xiaobai 2026-12-19 定），本地这份在传异地之前就写好：满 3 小时没有新的就是连着两次没出来
    age_h=$(( ($(date +%s) - $(stat -c %Y "$newest")) / 3600 ))
    [ "$age_h" -lt 3 ] || note "最新备份已经是 ${age_h} 小时前的（$(basename "$newest")）"
    sz=$(stat -c %s "$newest")
    [ "$sz" -gt 10240 ] || note "最新备份只有 ${sz} 字节，疑似空文件"
  fi
  # 备份目录所在分区的水位（和 / 是同一个分区时上面已经看过）：备份前按上一份的大小估，空闲不到 1.5 倍就不备份
  read -r bk_mount bk_use < <(df --output=target,pcent "$BK" 2>/dev/null | tail -1) || true
  bk_use="$(tr -dc '0-9' <<<"${bk_use:-}")"
  if [ -n "$bk_use" ] && [ "${bk_mount:-/}" != / ] && [ "$bk_use" -ge 85 ]; then
    note "备份目录所在的 $bk_mount 已用 ${bk_use}%"
  fi
fi

# 上次备份跑失败（脚本出错、没空间、加密失败）：旧文件还新鲜时上面看不出来，要等 3 小时；systemd 记着结果，当轮就报。
# 还没跑过（新装）时 Result 是 success，读不出来不报
bk_result="$(systemctl show pandora-backup.service -p Result --value 2>/dev/null)"
[ -z "$bk_result" ] || [ "$bk_result" = success ] || note "上次备份失败（pandora-backup.service 结果 $bk_result：journalctl -u pandora-backup）"

#--- 证书到期与续期（见上面 check_tls） ---
check_tls

#--- IP 库 ---
# update-geoip.sh 下载到的文件与钉住的 SHA-256 不一致（来源被换过或被篡改）时写这个记号，两份都装成钉的版本后删掉
GEOIP_MISMATCH="${HEALTHCHECK_GEOIP_DIR:-$ROOT/geoip}/.dbip-mismatch"
if [ -s "$GEOIP_MISMATCH" ]; then
  note "IP 库：$(head -c 300 "$GEOIP_MISMATCH" | tr -d '\r\n')（journalctl -u pandora-geoip；换钉见 RUNBOOK 第 20 章）"
fi

#--- 通知积压 ---
# 队列涨起来通常意味着 SMTP 挂了，而这件事本身不会让任何服务变成 inactive。
if db_count q "通知积压" \
  "SELECT count(*) FROM notification_deliveries WHERE status='queued' AND created_at < now() - interval '30 minutes'"; then
  [ "$q" -lt 200 ] || note "有 $q 条通知排队超过 30 分钟没发出去"
fi

if db_count f "通知发送失败" \
  "SELECT count(*) FROM notification_deliveries WHERE status='failed' AND created_at > now() - interval '6 hours'"; then
  [ "$f" -lt 50 ] || note "最近六小时有 $f 条通知发送失败"
fi

#--- 节点集体失联 ---
# 只在「本来有服务器在上报、现在全断了」时才报。节点端连上 gRPC 会话后，面板把心跳合并写进服务器的 last_heartbeat_at。
#
# 不能简单地数「有多少服务器心跳过期」：面板里完全可以有还没装节点端的服务器（草稿、还没交付的机器），
# 它们的 last_heartbeat_at 永远是空。按那个口径报警，第一天就会变成天天响、然后被忽略的那种告警。
# 只看就绪与排空中的、没删的服务器：退役的当然不再上报。
#
# 判据是两条同时成立：最近 30 分钟一条心跳都没有，且过去 7 天里曾经有过 —— 前者是「现在坏了」，后者是「以前是好的」。
if db_count recent "节点心跳（最近 30 分钟）" \
    "SELECT count(*) FROM servers WHERE deleted_at IS NULL AND status IN ('ready','draining') AND last_heartbeat_at > now() - interval '30 minutes'" &&
  db_count ever "节点心跳（7 天内）" \
    "SELECT count(*) FROM servers WHERE deleted_at IS NULL AND status IN ('ready','draining') AND last_heartbeat_at > now() - interval '7 days'"; then
  if [ "$recent" = 0 ] && [ "$ever" -gt 0 ]; then
    note "过去 30 分钟没有任何节点上报心跳（7 天内曾有 $ever 个在报）"
  fi
fi

#--- 变更与节点轮次 ---
# 变更标记（upgrade.sh 与 node-round.sh 写，KEY=VALUE，until 是 UTC ISO 时间）没到期时，心跳带 maint=<kind>：
# 探测站这段时间不推页面与心跳的翻转（升级本来就会停服、节点重连），但 gate=bad 照推。
# 节点轮次进行中（node-round.sh 的 round.env 在）时心跳带 gate=ok|hold|bad：判坏（硬故障，值班退回）、暂停（影响用户的数字
# 下滑或取不到样本，值班复核）、或 5 分钟没跑（面板机重启过、定时器没了，算 bad）都记一条告警，gate_server 是判坏或暂停的
# 服务器 id（逗号分隔，健康闸没跑时为空；心跳里只带前 5 个，多了另带 gate_count，见 send_heartbeat）。node-round.sh 平时也每分钟取样（改健康闸前拿 7 天数据重放）：取过样、最近 10 分钟
# 却没有新样本时记一条告警（定时器没了），不进心跳的 gate。
CHANGE_MARKER="${HEALTHCHECK_CHANGE_MARKER:-/var/lib/pandora-upgrade/change-in-progress}"
ROUND_DIR="${HEALTHCHECK_ROUND_DIR:-/var/lib/pandora-node-round}"
node_tool="${HEALTHCHECK_UPGRADE_STATE:-/var/lib/pandora-upgrade}/tool/node-round.sh"
# 重启后临时定时器丢失。巡检的文件系统只读，只请 systemd 恢复定时器。
if [ -f "$node_tool" ] && ! systemctl is-active pandora-node-gate.timer >/dev/null 2>&1; then
  timeout 10 bash "$node_tool" timer >/dev/null || note "节点放量暂停（健康闸定时器恢复失败）"
fi
MAINT="" GATE="" GATE_SERVER="" PROGRESS="" RECHECK=""
if [ -f "$CHANGE_MARKER" ]; then
  until_epoch="$(date -u -d "$(file_value "$CHANGE_MARKER" until)" +%s 2>/dev/null || echo 0)"
  if [ "$until_epoch" -gt "$(date +%s)" ]; then
    MAINT="$(file_value "$CHANGE_MARKER" kind)"
    [[ "$MAINT" =~ ^[a-z-]+$ ]] || MAINT=unknown
  fi
fi
if [ -f "$ROUND_DIR/round.env" ]; then
  gate_at="$(file_value "$ROUND_DIR/gate.env" AT)"
  [[ "$gate_at" =~ ^[0-9]+$ ]] || gate_at=0
  if [ $(( $(date +%s) - gate_at )) -gt 300 ]; then
    GATE=bad
    note "节点健康闸超过 5 分钟没跑（面板机重启过或定时器没了）：运维线程跑 node-upgrade.sh round-status 重新起它"
  elif [ "$(file_value "$ROUND_DIR/gate.env" VERDICT)" = bad ]; then
    GATE=bad
    GATE_SERVER="$(file_value "$ROUND_DIR/gate.env" BAD)"
    [[ "$GATE_SERVER" =~ ^[0-9a-f,-]*$ ]] || GATE_SERVER=""
    note "节点健康闸判坏：$(file_value "$ROUND_DIR/gate.env" PROBLEMS)（面板机定向退回）"
  elif [ "$(file_value "$ROUND_DIR/gate.env" VERDICT)" = hold ]; then
    GATE=hold
    GATE_SERVER="$(file_value "$ROUND_DIR/gate.env" HOLD)"
    [[ "$GATE_SERVER" =~ ^[0-9a-f,-]*$ ]] || GATE_SERVER=""
    deadline="$(file_value "$ROUND_DIR/gate.env" RECHECK_UNTIL)"
    if [[ $GATE_SERVER =~ ^[0-9a-f-]{36}$ && $deadline =~ ^[1-9][0-9]{9}$ ]] &&
        (( deadline > $(date +%s) && deadline <= gate_at + 180 )) && [ "$(file_value "$ROUND_DIR/gate.env" AUTO_PROBE)" = 1 ]; then
      RECHECK=1
      echo "节点放量暂停，自动复查到 $deadline：$GATE_SERVER" >&2
    else
      note "节点放量暂停：$(file_value "$ROUND_DIR/gate.env" PROBLEMS)（面板机持续复查）"
    fi
  else
    GATE=ok
  fi
  # 轮次进度给探测站状态页那一行：<节点端版本>,<第几步>,<这一步绿了几分钟>,<下一步到点的 epoch 秒，说不准为空>；形状不对就不带
  PROGRESS="$(file_value "$ROUND_DIR/round.env" VERSION),$(file_value "$ROUND_DIR/round.env" WAVE),$(file_value "$ROUND_DIR/gate.env" GREEN),$(file_value "$ROUND_DIR/gate.env" DUE_AT)"
  [[ "$PROGRESS" =~ ^v[0-9A-Za-z._-]{1,40},[0-4],[0-9]{1,5},[0-9]{0,11}$ ]] || PROGRESS=""
fi
# 节点退回交了值班的（node-round.sh 的待恢复清单里 gaveup：经通道退不回去，或回到旧版后核不过）：收轮以后也照样 gate=bad
if [ -s "$ROUND_DIR/revert.tsv" ]; then
  gaveup="$(awk -F '\t' '$2 == "gaveup" && $1 ~ /^[0-9a-f-]{36}$/ { print $1 }' "$ROUND_DIR/revert.tsv" | paste -sd, -)"
  if [ -n "$gaveup" ]; then
    note "节点退回没恢复：$gaveup（值班照 prod-ops「节点在线升级」：round-status 看 REVERT_GAVEUP，登录节点机 node-upgrade.sh rollback 或查机器）"
    [ "$GATE" = bad ] || { GATE=bad; GATE_SERVER="$gaveup"; }
  fi
fi

# 节点轮次由面板机自己推进，收轮时没有线程在等：24 小时内收轮的（node-round.sh 收 ok 时写 last.env）心跳带 round=<版本>，
# 探测站每个版本推一次「收轮」，值班线程据此通知改动的线程
ROUND_ENDED=""
if [ -f "$ROUND_DIR/last.env" ]; then
  ended="$(file_value "$ROUND_DIR/last.env" ENDED)"
  ROUND_ENDED="$(file_value "$ROUND_DIR/last.env" VERSION)"
  [[ "$ended" =~ ^[0-9]+$ ]] && [ $(( $(date +%s) - ended )) -lt 86400 ] && [[ "$ROUND_ENDED" =~ ^v[0-9A-Za-z._-]{1,40}$ ]] || ROUND_ENDED=""
fi

# 面板升级的结局与冻结（upgrade.sh 写，KEY=VALUE；upgrade.sh 写完结果会马上起一次本巡检，不等 10 分钟）：
#   24 小时内的结果带 upgrade=<单元>,<版本>,<结局>（探测站每个单元推一次，交接插件据此补 prod/、prod-failed/ 标签）；
#   冻结中带 freeze=<kind>,<版本>,<冻结号>（交接插件按冻结号打 freeze/<版本>-<号>） 并记一条告警（回滚了、回滚失败、暂停都要人看见；放行见 prod-ops「冻结与放行」）。
#   续做记录在却没有升级在跑（变更标记过期或没了）：上一次变更没做完、续做单元也没做完，记一条告警
UPGRADE_STATE="${HEALTHCHECK_UPGRADE_STATE:-/var/lib/pandora-upgrade}"
UPGRADE_RESULT="" FREEZE=""
if [ -f "$UPGRADE_STATE/result" ]; then
  at_epoch="$(date -u -d "$(file_value "$UPGRADE_STATE/result" at)" +%s 2>/dev/null || echo 0)"
  UPGRADE_RESULT="$(file_value "$UPGRADE_STATE/result" unit),$(file_value "$UPGRADE_STATE/result" to),$(file_value "$UPGRADE_STATE/result" result)"
  [ $(( $(date +%s) - at_epoch )) -lt 86400 ] && [[ "$UPGRADE_RESULT" =~ ^[A-Za-z0-9-]{1,60},[0-9A-Za-z._-]{1,40},[a-z-]{1,20}$ ]] || UPGRADE_RESULT=""
fi
# 签名认领的升级过了观察窗口就叫醒开发线程。只在同一单元仍在跑时发，终态优先。
panel_events="$UPGRADE_STATE/../pandora-panel-pull/events"
if [ -s "$panel_events" ]; then
  IFS=$'\t' read -r pv _ pu stage event_at < <(tail -1 "$panel_events") || stage=''
  if [[ $pv =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $pu =~ ^pandora-upgrade-[0-9]{8}T[0-9]{6}Z$ ]]; then
    if [[ $stage == guard && $UPGRADE_RESULT != "$pu,"* ]] && systemctl is-active --quiet "$pu"; then
      UPGRADE_RESULT="$pu,$pv,guard"
    # 只把签名认领的拒绝转成交接信号，不覆盖其他单元或已到的终态。
    elif [[ $stage == refused && $event_at =~ ^[1-9][0-9]{9}$ && ( -z $UPGRADE_RESULT || $UPGRADE_RESULT == "$pu,$pv,refused" ) ]] &&
         (( event_at <= EPOCHSECONDS && EPOCHSECONDS - event_at < 86400 )); then
      UPGRADE_RESULT="$pu,$pv,stuck"
    fi
  fi
fi
if [ -f "$UPGRADE_STATE/freeze" ]; then
  FREEZE="$(file_value "$UPGRADE_STATE/freeze" kind),$(file_value "$UPGRADE_STATE/freeze" version),$(file_value "$UPGRADE_STATE/freeze" id)"
  [[ "$FREEZE" =~ ^[a-z-]{1,20},[0-9A-Za-z._-]{1,40},[A-Za-z0-9-]{1,60}$ ]] || FREEZE="unknown,unknown,unknown"
  IFS=, read -r fz_kind fz_ver _ <<<"$FREEZE"
  note "面板发布冻结中（$fz_kind $fz_ver）：$(file_value "$UPGRADE_STATE/freeze" reason)"
fi
if [ -f "$UPGRADE_STATE/journal" ] && [ -z "$MAINT" ]; then
  note "面板上一次变更没做完（续做记录 $UPGRADE_STATE/journal 在、没有变更在跑）：值班跑 deploy.sh status 看，续做单元 pandora-upgrade-resume.service"
fi

if [ -d "$ROUND_DIR/samples" ]; then
  newest="$(find "$ROUND_DIR/samples" -maxdepth 1 -name 'h*.tsv' -printf '%T@\n' 2>/dev/null | sort -n | tail -n 1)"
  newest="${newest%%.*}"
  if [[ "$newest" =~ ^[0-9]+$ ]] && [ $(( $(date +%s) - newest )) -gt 600 ]; then
    stale_min=$(( ($(date +%s) - newest) / 60 ))
    note "节点取样 $stale_min 分钟没有新样本（面板机重启过、定时器没了）：运维线程跑 node-upgrade.sh round-status 重新起它"
  fi
fi

#--- 心跳 ---
# deploy.env 设了 PANDORA_HEARTBEAT_URL 时，每一轮（OK 与告警都发）给外部探测站报一次「我还活着」：
# 正文 status=ok|alert&problems=<条数>，另带上面的 maint、gate、gate_server（与 gate_count）、round、progress、upgrade、freeze（有才带），不带告警文案。探测站超过约 25 分钟没收到就报「生产机失联」，
# 补上整机宕机、断网时本巡检自己发不出告警的那个洞。地址里带令牌：经 curl 的标准输入配置（-K -）传，
# 不进命令行参数。发不出去只往 journal 写一行（不进 health.log：check.sh 看它的末行是不是 OK），
# 不改本轮结论与退出码；探测站那边会因为收不到而报
# 另带 errs=<标签,…>：本目录 error-groups.sh（与 prod-ops「报错分组」同一个脚本）此刻列出的新出现或变多的报错类，
# 只带标签 err-<12 位>（日志内容不出机器），按条数从多到少最多 20 个；探测站见到 24 小时内没报过的标签才叫醒报错分组。
# 脚本还没装（升级前的版本）、超时或输出不对都不带，心跳照发。低优先级跑（平时 20 多秒），限时取 60 秒与剩余预算
# 的较小值：单元的 TimeoutStartSec 是 120 秒，扫描最晚在开跑后第 HEALTHCHECK_SCAN_DEADLINE（缺省 90）秒结束，
# 给心跳（curl -m 10）留够；前面的检查已经很慢、剩不到 15 秒就不扫。
# timeout 给整个进程组发信号（zcat、awk 一起停），-k 3 兜住不理 TERM 的
error_labels() {
  local eg="$ROOT/deploy/error-groups.sh" budget
  [ -f "$eg" ] || return 0
  budget=$(( ${HEALTHCHECK_SCAN_DEADLINE:-90} - SECONDS ))
  [ "$budget" -le 60 ] || budget=60
  [ "$budget" -ge 15 ] || return 0
  PANDORA_LOG_DIR="$LOG_DIR" timeout -k 3 "$((budget - 3))" nice -n 19 bash "$eg" 2>/dev/null \
    | cut -f5 | grep -E '^err-[0-9a-f]{12}$' | awk '!seen[$0]++' | head -n 20 | paste -sd, -
}

# 只读每份当前日志末尾 8 MiB。摘要只用路由模板和任务类型，不含参数、请求号或用户信息。
success_samples() {
  (( ${HEALTHCHECK_SCAN_DEADLINE:-90} - SECONDS >= 10 )) || return 0
  timeout -k 1 6 nice -n 19 python3 -I - "$LOG_DIR" 2>/dev/null <<'PY'
import datetime, hashlib, json, os, re, sys, time

now, latest = int(time.time()), {}
for service in ('serve', 'worker'):
    try:
        f = open(os.path.join(sys.argv[1], service + '.log'), 'rb')
    except OSError:
        continue
    with f:
        f.seek(max(0, os.fstat(f.fileno()).st_size - 8388608))
        for raw in f.read(8388608).splitlines():
            try:
                row = json.loads(raw)
                if not isinstance(row, dict) or row.get('ops', False) is not False:
                    continue
                if service == 'serve' and row.get('msg') == 'access':
                    if type(row['status']) is not int or not 200 <= row['status'] < 300:
                        continue
                    if not re.fullmatch('[A-Z]+', row['method']) or not re.fullmatch('/(v1/|:)[a-zA-Z0-9_:/.-]+', row['route']):
                        continue
                    key = 'route:' + row['method'] + ':' + row['route']
                elif service == 'worker' and row.get('msg') == 'task done' and re.fullmatch('[a-z0-9_:.-]+', row['task']):
                    key = 'task:' + row['task']
                else:
                    continue
                stamp = datetime.datetime.fromisoformat(row['ts'].replace('Z', '+00:00'))
                if stamp.tzinfo and now-3600 < stamp.timestamp() <= now:
                    latest[key] = max(latest.get(key, 0), int(stamp.timestamp()))
            except (ValueError, TypeError, KeyError, AttributeError, OverflowError, RecursionError):
                continue
print(','.join(hashlib.sha256(k.encode()).hexdigest()[:16]+':'+str(latest[k])
               for k in sorted(latest, key=latest.get, reverse=True)[:60]))
PY
}

# 这一轮问题集合的摘要（12 位十六进制），告警原文不出本机。探测站在心跳已经是 alert 时见到摘要变了就再推一次
# （xiaobai 2026-12-19 定：告警持续期间问题集合变了也要叫醒值班），同一组问题持续不变时不重复推。
# 先去掉括号里的处理提示、服务器 id 这类长串十六进制和所有数字：备份隔了几小时、积压几条、暂停的是哪台都不算变了
problems_digest() {
  printf '%s\n' "${PROBLEMS[@]}" \
    | LC_ALL=C sed -E 's/（.*$//; s/[0-9a-f-]{8,}//g; s/[0-9]+//g' | LC_ALL=C sort -u | sha256sum | cut -c1-12
}

send_heartbeat() {
  local url
  url="$(file_value "$DEPLOY_ENV" PANDORA_HEARTBEAT_URL)"
  [ -n "$url" ] || return 0
  # 写进 curl 配置的是带引号的字符串：引号、反斜杠、控制字符会改写地址，一律不发（特殊字符要百分号编码）
  case "$url" in
    *[\"\\]* | *[[:cntrl:]]*) echo "PANDORA_HEARTBEAT_URL 含引号、反斜杠或控制字符，不发心跳" >&2; return 0 ;;
  esac
  local extra=() errs
  errs="$(error_labels)"
  [ -z "$errs" ] || extra+=(--data-urlencode "errs=$errs")
  local samples
  samples="$(success_samples)" || samples=''
  [ -z "$samples" ] || extra+=(--data-urlencode "samples=$samples")
  [ -z "$MAINT" ] || extra+=(--data-urlencode "maint=$MAINT")
  [ -z "$GATE" ] || extra+=(--data-urlencode "gate=$GATE")
  if [ "$GATE" = hold ] && [ -n "$RECHECK" ]; then extra+=(--data-urlencode gate_recheck=1); fi
  [ -z "$ROUND_ENDED" ] || extra+=(--data-urlencode "round=$ROUND_ENDED")
  [ -z "$PROGRESS" ] || extra+=(--data-urlencode "progress=$PROGRESS")
  [ -z "$UPGRADE_RESULT" ] || extra+=(--data-urlencode "upgrade=$UPGRADE_RESULT")
  [ -z "$FREEZE" ] || extra+=(--data-urlencode "freeze=$FREEZE")
  [ "$1" != alert ] || extra+=(--data-urlencode "digest=$(problems_digest)")
  # 判坏、暂停的服务器只带前 5 个，超过 5 台另带 gate_count=<总台数>：本版之前的探测站只收 200 字符（约 5 个 UUID），
  # 整串几十台会让整条心跳回 400（误报生产机失联，gate 也丢）；全部名单 round-stop、round-status 在本机读 gate.env
  if [ "$GATE" = hold ] || [ "$GATE" = bad ]; then
    # 只有健康闸这一个问题时，探测站只推 gate。旧探测站仍收到原来的 alert。
    if [ "$2" = 1 ] && [ -z "$RECHECK" ]; then extra+=(--data-urlencode gate_only=1); fi
    local ids=()
    IFS=, read -ra ids <<<"$GATE_SERVER"
    extra+=(--data-urlencode "gate_server=$(IFS=,; printf '%s' "${ids[*]:0:5}")")
    [ "${#ids[@]}" -le 5 ] || extra+=(--data-urlencode "gate_count=${#ids[@]}")
  fi
  if ! printf 'url = "%s"\n' "$url" \
      | curl -sS -f -m 10 -K - -X POST \
          --data-urlencode "status=$1" \
          --data-urlencode "problems=$2" "${extra[@]}" >/dev/null 2>&1; then
    echo "心跳发送失败（PANDORA_HEARTBEAT_URL）" >&2
  fi
}

#--- 汇报 ---
TS=$(date '+%Y-%m-%d %H:%M:%S')
if [ ${#PROBLEMS[@]} -eq 0 ]; then
  echo "$TS OK" >> "$LOG" 2>/dev/null || echo "$TS OK"
  send_heartbeat ok 0
  exit 0
fi
send_heartbeat alert "${#PROBLEMS[@]}"

MSG="潘多拉面板巡检发现 ${#PROBLEMS[@]} 个问题："
for p in "${PROBLEMS[@]}"; do MSG="$MSG"$'\n'"· $p"; done
echo "$TS ALERT ${PROBLEMS[*]}" >> "$LOG" 2>/dev/null || true
echo "$MSG" >&2

exit 1
