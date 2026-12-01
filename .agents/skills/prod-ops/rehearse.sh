#!/usr/bin/env bash
# 在面板机上用临时库演练一次升级（不碰线上库、不停服务、不改配置、不起 pandora 的服务进程）：
# 起一个只有 unix 套接字（不监听任何 TCP 端口）的临时 PostgreSQL 18 → 把最新一份加密备份解密、恢复进去 → 给迁移会读的
# 遥测表造与线上同量级的数据 → 用新发布包里的程序 migrate verify、migrate up（记每个迁移的耗时）→ 两项账本巡检、
# 关键表行数与余额合计、表结构与新建库对照 → migrate down 退回升级前的版本、再 up 一次 → 停掉临时库、删掉临时目录与解密出来的备份。
#
#   rehearse.sh run <本地发布包.tar.gz>   在 orb 里跑：先只读查线上遥测表的行数，再把本脚本、发布包（连同同目录的 <包>.sha256）
#                                         传到面板机 /var/lib/pandora-rehearse/in/，经 systemd-run 起临时单元（SSH 断了也会跑完，
#                                         CPU、IO 权重压低），跟着日志到结束。退出码 0 演练通过，其余为没通过
#   rehearse.sh host                      面板机上（由上面的单元以 root 跑）：做演练本身
#   rehearse.sh cleanup                   面板机上：停掉临时库、删掉临时目录（幂等；单元的 ExecStopPost 也调它）
#
# 先跑 connect.sh。演练用的发布包是 release.yml 的 workflow artifact（gh run download）或 Release 附件。
# 环境变量（run 时透传给面板机上的单元）：
#   REHEARSE_MIGRATIONS_VERIFIED=V   临时库里有没有账的已执行迁移时（P4b 之前的程序迁的库），按 RUNBOOK 第 23 章核对后给的确认；
#                                    只在临时库里用，不碰线上。不设时演练停在对账那一步并报出 verify 的结论
#   REHEARSE_ARCHIVE=<路径>          用这份备份（缺省备份目录里最新一份 pandora-postgres-*.dump.age）
# 只给 orb 里的桩演练用（面板机上不设）：REHEARSE_ROOT、REHEARSE_PG_BIN、REHEARSE_PG_USER、REHEARSE_BACKUP_DIR、
#   REHEARSE_AGE_IDENTITY、REHEARSE_LIVE_DATADIR、REHEARSE_NTR_TOTAL / REHEARSE_NTR_3D / REHEARSE_NTR_SPAN_DAYS（遥测行数）、
#   REHEARSE_LIVE_TOP（线上库的迁移最高号，run 读出来传给面板机；备份里的最高号与它不同就停）。
#
# 临时库：数据目录、套接字目录都在 $REHEARSE_ROOT/pg（postgres 0700），listen_addresses 为空（只有 unix 套接字，只有 root 与
# postgres 进得去），按发布包里的 deploy/postgresql-pandora.conf 起（max_connections 60、timezone UTC 等，与升级后的线上同一套）。
# 解密出来的备份在 $REHEARSE_ROOT/work/plain（root 0700），结束（成功、失败、被停）一律删掉。
set -Eeuo pipefail
umask 077
export LC_ALL=C.UTF-8

ROOT="${REHEARSE_ROOT:-/var/lib/pandora-rehearse}"
REMOTE_ROOT=/var/lib/pandora-rehearse
PGBIN="${REHEARSE_PG_BIN:-/usr/lib/postgresql/18/bin}"
PGUSER_OS="${REHEARSE_PG_USER:-postgres}"
BACKUP_DIR="${REHEARSE_BACKUP_DIR:-/var/backups/pandora}"
AGE_IDENTITY="${REHEARSE_AGE_IDENTITY:-/etc/pandora/backup-age.key}"
LIVE_DATADIR="${REHEARSE_LIVE_DATADIR:-/var/lib/postgresql/18/main}"
PORT=55433
IN="$ROOT/in" WORK="$ROOT/work" PGDIR="$ROOT/pg"
PGDATA="$PGDIR/data" SOCK="$PGDIR/run" PLAIN="$WORK/plain" OUT="$WORK/out" LOCK=/run/pandora-rehearse.pid

log() { printf '[%s] %s\n' "$(date -u +%FT%TZ)" "$*"; }
die() { log "演练失败：$*" >&2; exit 1; }

# ---------------------------------------------------------------- orb 侧
cmd_run() {
  local pkg="${1:-}" unit envs=() k counts
  [ -f "$pkg" ] && [ -f "$pkg.sha256" ] || { echo "用法：rehearse.sh run <发布包.tar.gz>（同目录要有 <包>.sha256）" >&2; exit 64; }
  [[ "${pkg##*/}" =~ ^pandora-panel_[A-Za-z0-9._-]+_linux_(amd64|arm64)\.tar\.gz$ ]] || { echo "rehearse: 发布包名不对：${pkg##*/}" >&2; exit 64; }
  export SSH_AUTH_SOCK="${SSH_AUTH_SOCK_PROD:-$HOME/.ssh/prod/agent.sock}"
  # 只读：线上遥测表的行数（迁移 00202 回填要读 node_traffic_reports 最近 3 天的行，核心备份里它只有结构）
  # 连同线上库的迁移最高号：备份要是比它旧（备份之后又跑过迁移），演练的就不是线上的样子，面板机侧会拒绝
  counts="$(ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA -F ' ' -c \"SELECT (SELECT n_live_tup FROM pg_stat_user_tables WHERE relname = 'node_traffic_reports'), (SELECT count(*) FROM node_traffic_reports WHERE received_at >= now() - interval '3 days'), (SELECT coalesce(ceil(extract(epoch FROM now() - min(received_at)) / 86400), 3)::int FROM node_traffic_reports), (SELECT coalesce(max(version_id), 0) FROM goose_db_version WHERE is_applied)\"")"
  [[ "$counts" =~ ^[0-9]+\ [0-9]+\ [0-9]+\ [0-9]+$ ]] || { echo "rehearse: 读不出线上遥测表的行数与迁移最高号：$counts" >&2; exit 1; }
  read -r ntr_total ntr_3d ntr_span live_top <<<"$counts"
  echo "rehearse: 线上库迁移到 $live_top；node_traffic_reports 约 $ntr_total 行（近 3 天 $ntr_3d 行，跨 $ntr_span 天），临时库里照这个量造"
  envs=(-E "REHEARSE_NTR_TOTAL=$ntr_total" -E "REHEARSE_NTR_3D=$ntr_3d" -E "REHEARSE_NTR_SPAN_DAYS=$ntr_span" -E "REHEARSE_LIVE_TOP=$live_top")
  for k in REHEARSE_MIGRATIONS_VERIFIED REHEARSE_ARCHIVE; do
    [ -n "${!k:-}" ] || continue
    [[ "${!k}" =~ ^[A-Za-z0-9._/-]+$ ]] || { echo "rehearse: $k 的值不合规" >&2; exit 64; }
    envs+=(-E "$k=${!k}")
  done
  ssh prod "install -d -m 0711 $REMOTE_ROOT && rm -rf $REMOTE_ROOT/in && install -d -m 0700 $REMOTE_ROOT/in"
  scp -q "$0" "$pkg" "$pkg.sha256" "prod:$REMOTE_ROOT/in/"
  ssh prod "chmod 0700 $REMOTE_ROOT/in/rehearse.sh"
  unit="pandora-rehearse-$(date -u +%Y%m%dT%H%M%SZ)"
  # 优先级压低：CPU、IO 权重 10（缺省 100），内存超过 3G 先回收；单元被停或被杀，ExecStopPost 照样清理
  ssh prod "systemd-run --unit=$unit --collect --quiet --property=Type=exec -p TimeoutStartSec=3h \
    -p CPUWeight=10 -p IOWeight=10 -p Nice=10 -p IOSchedulingClass=best-effort -p IOSchedulingPriority=7 -p MemoryHigh=3G \
    -p 'ExecStopPost=-/bin/bash $REMOTE_ROOT/in/rehearse.sh cleanup' ${envs[*]} bash $REMOTE_ROOT/in/rehearse.sh host"
  echo "rehearse: 已起单元 $unit（面板机上 journalctl -u $unit 看完整输出）"
  ssh prod "journalctl -u $unit -f -o cat --no-pager & jp=\$!; while systemctl is-active --quiet $unit; do sleep 3; done; sleep 3; kill \$jp 2>/dev/null; wait \$jp 2>/dev/null; true"
  if ssh prod "journalctl -u $unit -o cat --no-pager | grep -q '^\[.*\] 演练通过'"; then exit 0; fi
  exit 1
}

# ---------------------------------------------------------------- 面板机侧
pg_as() { runuser -u "$PGUSER_OS" -- "$@"; }
psql_t() { PGOPTIONS='-c statement_timeout=0' "$PGBIN/psql" -X -q -v ON_ERROR_STOP=1 -h "$SOCK" -p "$PORT" -U postgres "$@"; }
q() { psql_t -d "${DB:-pandora}" -tA -F ' ' -c "$1"; }

# 临时库的 postmaster：只认数据目录是本脚本的那个，绝不碰别的 PostgreSQL
our_postmaster() {
  local pid
  [ -f "$PGDATA/postmaster.pid" ] || return 1
  pid="$(head -n 1 "$PGDATA/postmaster.pid")"
  [[ "$pid" =~ ^[0-9]+$ ]] && [ -d "/proc/$pid" ] || return 1
  tr '\0' ' ' <"/proc/$pid/cmdline" | grep -qF -- "$PGDATA" || return 1
  printf '%s\n' "$pid"
}

cmd_cleanup() {
  local pid
  case "$ROOT" in /*rehearse*) ;; *) echo "rehearse: REHEARSE_ROOT 不像演练目录：$ROOT" >&2; return 1 ;; esac
  if pid="$(our_postmaster)"; then
    pg_as "$PGBIN/pg_ctl" -D "$PGDATA" -m fast -w -t 60 stop >/dev/null 2>&1 || kill -KILL "$pid" 2>/dev/null || true
    # 退出后没被收走的僵尸（State Z）也算退了
    for _ in $(seq 1 30); do awk '$1 == "State:" && $2 != "Z" { f = 1 } END { exit !f }' "/proc/$pid/status" 2>/dev/null || break; sleep 1; done
  fi
  if [ -d "$PLAIN" ]; then find "$PLAIN" -type f -exec shred -u -n 1 {} + 2>/dev/null || true; fi
  rm -rf -- "$WORK" "$PGDIR" "$IN"
  rmdir -- "$ROOT" 2>/dev/null || true
  [ "$(cat "$LOCK" 2>/dev/null)" != $$ ] || rm -f -- "$LOCK"
  log "清理完成：临时库已停，$ROOT 下的临时目录与解密出来的备份已删"
}

# 行数与余额合计（升级前后、退回后各一份，逐行比）
snapshot() {
  q "SELECT 'users', count(*) FROM users
     UNION ALL SELECT 'subscriptions', count(*) FROM subscriptions
     UNION ALL SELECT 'subscriptions.active', count(*) FROM subscriptions WHERE status = 'active'
     UNION ALL SELECT 'orders', count(*) FROM orders
     UNION ALL SELECT 'payments', count(*) FROM payments
     UNION ALL SELECT 'ledger_transactions', count(*) FROM ledger_transactions
     UNION ALL SELECT 'ledger_entries', count(*) FROM ledger_entries
     UNION ALL SELECT 'ledger_entries.amount_sum', coalesce(sum(amount), 0) FROM ledger_entries
     UNION ALL SELECT 'ledger_accounts', count(*) FROM ledger_accounts
     UNION ALL SELECT 'ledger_accounts.user_balance_sum', coalesce(sum(balance), 0) FROM ledger_accounts WHERE account_type = 'user_balance'
     UNION ALL SELECT 'ledger_accounts.balance_sum', coalesce(sum(balance), 0) FROM ledger_accounts
     UNION ALL SELECT 'balance_holds.held_sum', coalesce(sum(amount), 0) FROM balance_holds WHERE status = 'held'
     UNION ALL SELECT 'node_grants', count(*) FROM node_grants
     UNION ALL SELECT 'plans', count(*) FROM plans
     UNION ALL SELECT 'plan_versions', count(*) FROM plan_versions
     UNION ALL SELECT 'servers', count(*) FROM servers
     UNION ALL SELECT 'nodes', count(*) FROM nodes
     UNION ALL SELECT 'settings', count(*) FROM settings
     UNION ALL SELECT 'node_traffic_reports', count(*) FROM node_traffic_reports"
}

# 账本两项巡检（与 worker 的 ledger_drift、ledger_hold_mismatch 同一条 SQL；其余十二项要起 worker 才跑得了）
integrity() {
  q "SELECT 'ledger_drift', count(*) FROM ledger_accounts a
       LEFT JOIN (SELECT account_id, coalesce(sum(amount) FILTER (WHERE direction = 'debit'), 0) AS d,
                         coalesce(sum(amount) FILTER (WHERE direction = 'credit'), 0) AS c
                    FROM ledger_entries GROUP BY account_id) s ON s.account_id = a.id
      WHERE a.balance <> CASE WHEN a.account_type IN ('channel_cash', 'platform_fee_expense', 'platform_promo_expense', 'suspense')
                              THEN coalesce(s.d, 0) - coalesce(s.c, 0) ELSE coalesce(s.c, 0) - coalesce(s.d, 0) END
     UNION ALL
     SELECT 'ledger_hold_mismatch', count(*) FROM ledger_accounts a
       LEFT JOIN (SELECT user_id, sum(amount) AS held FROM balance_holds WHERE status = 'held' GROUP BY user_id) h
         ON h.user_id = a.owner_user_id
      WHERE a.account_type = 'user_balance_hold' AND a.balance <> coalesce(h.held, 0)
     UNION ALL
     SELECT 'ledger_txn_unbalanced', count(*) FROM (
       SELECT transaction_id FROM ledger_entries GROUP BY transaction_id
       HAVING sum(amount) FILTER (WHERE direction = 'debit') IS DISTINCT FROM sum(amount) FILTER (WHERE direction = 'credit')) t"
}

# 表结构（不含属主、权限、迁移账表），用来比「升级后 = 新建库」「退回后 = 升级前」
schema_dump() {
  "$PGBIN/pg_dump" -h "$SOCK" -p "$PORT" -U postgres -d "$1" --schema-only --no-owner --no-privileges \
    --exclude-schema=pandora_migrations | grep -vE '^(--|SET |SELECT pg_catalog\.set_config|\\restrict|\\unrestrict|$)' >"$2"
}
# 恢复会把 CHECK 里的表达式重新解析一遍、括号写法变了：和新建库比之前，两边都先过一遍同样的导出、导入
schema_dump_cycled() {
  DB=postgres q "DROP DATABASE IF EXISTS pandora_cmp" >/dev/null
  DB=postgres q "CREATE DATABASE pandora_cmp OWNER pandora_owner TEMPLATE template0 ENCODING 'UTF8'" >/dev/null
  "$PGBIN/pg_dump" -h "$SOCK" -p "$PORT" -U postgres -d "$1" -Fc --schema-only --exclude-schema=pandora_migrations \
    | "$PGBIN/pg_restore" -h "$SOCK" -p "$PORT" -U postgres -d pandora_cmp --exit-on-error
  schema_dump pandora_cmp "$2"
  DB=postgres q "DROP DATABASE pandora_cmp" >/dev/null
}
schema_compare() {
  local what="$1" a="$2" b="$3" n
  n="$(diff "$a" "$b" | grep -c '^[<>]' || true)"
  if [ "$n" = 0 ]; then log "表结构：$what 完全相同"; return 0; fi
  log "表结构：$what 有 $n 行不同（< 前者，> 后者，最多列 60 行）："
  diff "$a" "$b" | grep '^[<>]' | head -n 60 | sed 's/^/    /'
  return 1
}
compare_snap() {
  log "$1（左 → 右）："
  join -a1 -a2 -e '-' -o 0,1.2,2.2 <(sort "$2") <(sort "$3") | awk '{ printf "    %-34s %18s → %-18s %s\n", $1, $2, $3, ($2 == $3 ? "" : "  ← 不同") }'
}

# 以 root 跑新包里的程序：环境清空，只给它要的配置；秘密是这次现生成的、只用于临时库的值，不是线上的
pandora_tmp() {
  env -i PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/nonexistent LANG=C.UTF-8 \
    PANDORA_ENV=production PANDORA_LOG_LEVEL=warn \
    PANDORA_DATABASE_URL="$DSN" PANDORA_DATABASE_MIGRATION_URL="${MIG_DSN:-$DSN}" PANDORA_REDIS_URL=redis://127.0.0.1:1/0 \
    PANDORA_SECRETS_MASTER_KEY="$TMP_MASTER" PANDORA_AUTH_PUBLIC_JWT_SECRET="$TMP_JWT1" PANDORA_AUTH_ADMIN_JWT_SECRET="$TMP_JWT2" \
    ${PANDORA_MIGRATIONS_VERIFIED:+PANDORA_MIGRATIONS_VERIFIED=$PANDORA_MIGRATIONS_VERIFIED} \
    "$BIN" --config "$WORK/etc/config.yaml" "$@"
}
verify_line() {
  local out rc=0
  out="$(pandora_tmp migrate verify 2>"$OUT/verify.err")" || rc=$?
  VERIFY="$(printf '%s\n' "$out" | tail -n 1)"
  # 逐行列出的 goose 行可能上百行：只留头尾
  printf '%s\n' "$out" | sed '/^$/d' | awk '{ l[NR] = $0 } END { for (i = 1; i <= NR; i++) if (i <= 3 || i > NR - 4) print "    " l[i]; else if (i == 4) print "    …（中间 " NR - 7 " 行略）" }'
  [ "$rc" = 0 ] || sed 's/^/    /' "$OUT/verify.err"
  return "$rc"
}
db_top() { q "SELECT coalesce(max(version_id), 0) FROM goose_db_version WHERE is_applied"; }
# 每个迁移的耗时：goose 在迁移的事务里插版本行，tstamp 是事务开始的时刻；相邻两行之差就是前一个迁移，最后一个按结束时刻算
timings() {
  q "SELECT version_id, round(extract(epoch FROM coalesce(lead(tstamp) OVER (ORDER BY id),
            to_timestamp($2) AT TIME ZONE current_setting('TimeZone')) - tstamp)::numeric, 2)
       FROM goose_db_version WHERE id > $1 ORDER BY id" | awk '{ printf "    %05d  %8s 秒\n", $1, $2 }'
}
now_s() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now_s)" 'BEGIN { printf "%.1f", b - a }'; }

cmd_host() {
  local pkg tree need free archive t0 before_id before_top v pmpid owners r pid fresh_ok=1 down_ok=1
  [ "$(id -u)" = 0 ] || die "请用 root 跑"
  case "$ROOT" in /*rehearse*) ;; *) die "REHEARSE_ROOT 不像演练目录：$ROOT" ;; esac
  case "$ROOT/" in /var/lib/postgresql/* | /etc/postgresql/* | /opt/pandora/* | /etc/pandora/*) die "演练目录不能在线上的数据或配置目录下：$ROOT" ;; esac
  for c in initdb pg_ctl pg_restore pg_dump psql; do [ -x "$PGBIN/$c" ] || die "缺 $PGBIN/$c"; done
  for c in age runuser sha256sum tar shred join; do command -v "$c" >/dev/null || die "缺 $c"; done
  id "$PGUSER_OS" >/dev/null 2>&1 || die "没有系统用户 $PGUSER_OS"
  # 锁：记下本进程的 pid。不用 flock：fd 会被临时库的 postmaster 继承，本进程被杀后锁还在
  if [ -f "$LOCK" ] && pid="$(cat "$LOCK")" && [[ "$pid" =~ ^[0-9]+$ ]] && [ "$pid" != $$ ] \
     && tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null | grep -q 'rehearse\.sh host'; then
    die "已有一个演练在跑（pid $pid）"
  fi
  printf '%s\n' $$ >"$LOCK"
  [ -d "$IN" ] || die "没有输入目录 $IN（用 rehearse.sh run 传上来）"
  # 上一次没清干净的（被 kill -9、断电）先清掉，再从头来；输入目录留着
  if [ -e "$WORK" ] || [ -e "$PGDIR" ]; then log "上一次演练留下了临时目录，先清掉"; ( IN=/nonexistent; cmd_cleanup ); fi
  trap 'rc=$?; trap - EXIT; cmd_cleanup; exit $rc' EXIT
  trap 'exit 143' TERM INT HUP

  # ---- 第 1 步：输入与空间
  pkg="$(find "$IN" -maxdepth 1 -name 'pandora-panel_*_linux_*.tar.gz' | head -n 2)"
  [ -n "$pkg" ] && [ "$(printf '%s\n' "$pkg" | wc -l)" = 1 ] || die "$IN 里要恰好一个发布包"
  archive="${REHEARSE_ARCHIVE:-$(find "$BACKUP_DIR" -maxdepth 1 -name 'pandora-postgres-*.dump.age' | sort | tail -n 1)}"
  [ -f "$archive" ] && [ -f "$archive.sha256" ] || die "找不到备份或它的 .sha256：${archive:-（备份目录里没有）}"
  install -d -m 0700 "$WORK" "$PLAIN" "$OUT" "$WORK/etc" "$WORK/pkg"
  install -d -m 0700 -o "$PGUSER_OS" -g "$PGUSER_OS" "$PGDIR"
  need="$(du -sb "$LIVE_DATADIR" 2>/dev/null | cut -f1)" || need=""
  [[ "$need" =~ ^[0-9]+$ ]] || need=$(( $(stat -c %s "$archive") * 10 ))
  free="$(df -B1 --output=avail "$ROOT" | tail -n 1 | tr -d ' ')"
  log "第 1 步：备份 ${archive##*/}（$(du -h "$archive" | cut -f1)，$(( ($(date +%s) - $(stat -c %Y "$archive")) / 3600 )) 小时前）；库约 $((need / 1048576)) MB，演练目录所在分区空闲 $((free / 1048576)) MB"
  (( free >= need * 3 )) || die "空闲不到库体积的 3 倍，不演练"

  # ---- 第 4 步的前半：发布包核对（先核，后面要用它的程序核封条）
  (cd "$IN" && sha256sum --quiet --strict -c -- "${pkg##*/}.sha256") || die "发布包与 ${pkg##*/}.sha256 对不上"
  tar -xzf "$pkg" -C "$WORK/pkg" --no-same-owner
  tree="$(find "$WORK/pkg" -mindepth 1 -maxdepth 1 -type d | head -n 1)"
  (cd "$tree" && sha256sum --quiet --strict -c SHA256SUMS) || die "发布包里的 SHA256SUMS 校验失败"
  BIN="$tree/bin/pandora"
  "$BIN" migrate manifest >"$OUT/manifest" && cmp -s "$OUT/manifest" "$tree/deploy/MIGRATE-MANIFEST" \
    || die "发布包里的 MIGRATE-MANIFEST 与程序给出的清单不同"
  log "发布包：$(awk -F= '$1 == "PANDORA_RELEASE_VERSION" { print $2 }' "$tree/deploy/release-artifact.env")，迁移到 $(tail -n 1 "$OUT/manifest" | cut -d' ' -f1)"

  # ---- 第 3 步：核备份、解密（明文只在 root 0700 的 $PLAIN 里）
  if [ -f "$archive.seal" ]; then
    "$BIN" backup verify-local-seal "$archive" "$archive.sha256" "$archive.seal" "$AGE_IDENTITY" >/dev/null \
      || die "备份的封条核不过（不是本安装写的，或被改过）"
    log "第 3 步：封条核过"
  else
    die "备份没有封条 $archive.seal，不用来路不明的备份演练"
  fi
  (cd "${archive%/*}" && sha256sum --quiet --strict -c -- "${archive##*/}.sha256") || die "备份与 .sha256 对不上"
  t0="$(now_s)"
  nice -n 10 ionice -c2 -n7 age --decrypt --identity "$AGE_IDENTITY" --output "$PLAIN/db.dump" "$archive" || die "解密失败"
  "$PGBIN/pg_restore" --list "$PLAIN/db.dump" >"$OUT/toc" || die "解出来的不是 PostgreSQL 归档"
  log "解密：$(du -h "$PLAIN/db.dump" | cut -f1)，$(since "$t0") 秒"

  # ---- 第 2 步：临时 PostgreSQL 18（发布包里的调参；不监听 TCP，只有 0700 目录里的 unix 套接字）
  pg_as "$PGBIN/initdb" -D "$PGDATA" -U postgres --auth=trust --encoding=UTF8 --locale=C.UTF-8 >/dev/null
  install -d -m 0700 -o "$PGUSER_OS" -g "$PGUSER_OS" "$SOCK" "$PGDATA/conf.d"
  install -m 0600 -o "$PGUSER_OS" -g "$PGUSER_OS" "$tree/deploy/postgresql-pandora.conf" "$PGDATA/conf.d/pandora.conf"
  {
    printf "include_dir = 'conf.d'\n"
    printf "listen_addresses = ''\nport = %s\nunix_socket_directories = '%s'\nunix_socket_permissions = 0700\n" "$PORT" "$SOCK"
    printf "logging_collector = off\nautovacuum = off\n"
  } >>"$PGDATA/postgresql.conf"
  pg_as nice -n 10 ionice -c2 -n7 "$PGBIN/pg_ctl" -D "$PGDATA" -l "$PGDIR/postgres.log" -w -t 120 start >/dev/null \
    || { tail -n 20 "$PGDIR/postgres.log" >&2; die "临时库起不来"; }
  pmpid="$(our_postmaster)" || die "临时库起来了却找不到它的进程"
  [ "$(DB=postgres q 'SHOW listen_addresses')" = "" ] || die "临时库在监听 TCP，停下"
  if command -v ss >/dev/null && ss -ltnpH | grep -q "pid=$pmpid,"; then die "临时库在监听 TCP 端口，停下"; fi
  log "第 2 步：临时库已起（PostgreSQL $(DB=postgres q 'SHOW server_version')，pid $pmpid，只有 unix 套接字；max_connections $(DB=postgres q 'SHOW max_connections')，时区 $(DB=postgres q 'SHOW TimeZone')）"

  # 第 3 步的后半：恢复。归档里各对象的属主都先建成角色（没有口令，套接字只有 root 与 postgres 进得去），权限不恢复（迁移以属主跑，用不到）
  owners="$("$PGBIN/pg_restore" --schema-only -f - "$PLAIN/db.dump" | grep -oE '(OWNER TO|AUTHORIZATION) [a-z_][a-z0-9_]*' | awk '{ print $NF }' | sort -u || true)"
  for r in pandora_owner pandora_app $owners; do
    DB=postgres q "DO \$\$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '$r') THEN CREATE ROLE $r NOLOGIN; END IF; END \$\$" >/dev/null
  done
  # 与 bootstrap.sh roles 同样的属性与参数授权（集群级的，不在库的备份里）：迁移里的 SECURITY DEFINER 函数要设 session_replication_role
  DB=postgres q "ALTER ROLE pandora_owner LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS INHERIT" >/dev/null
  DB=postgres q "GRANT SET ON PARAMETER session_replication_role TO pandora_owner" >/dev/null
  DB=postgres q "CREATE DATABASE pandora OWNER pandora_owner TEMPLATE template0 ENCODING 'UTF8'" >/dev/null
  t0="$(now_s)"
  nice -n 10 ionice -c2 -n7 "$PGBIN/pg_restore" -h "$SOCK" -p "$PORT" -U postgres -d pandora --no-privileges --exit-on-error -j 2 \
    "$PLAIN/db.dump" || die "恢复失败"
  shred -u -n 1 "$PLAIN/db.dump"
  q "ALTER SCHEMA public OWNER TO pandora_owner" >/dev/null
  psql_t -d pandora -c 'ANALYZE' >/dev/null
  log "恢复：$(since "$t0") 秒，库 $(q "SELECT pg_size_pretty(pg_database_size('pandora'))")；解密出来的备份已删"

  # 遥测表：核心备份只带结构。迁移 00202 回填要读 node_traffic_reports 最近 3 天，按线上的行数与时间分布造（数据是造的）
  local total="${REHEARSE_NTR_TOTAL:-0}" d3="${REHEARSE_NTR_3D:-0}" span="${REHEARSE_NTR_SPAN_DAYS:-3}"
  [[ "$total$d3$span" =~ ^[0-9]+$ ]] || die "遥测行数不是数字"
  (( d3 <= total )) || d3="$total"; (( span > 3 )) || span=4
  if (( total > 0 )) && [ "$(q 'SELECT count(*) FROM node_traffic_reports')" = 0 ]; then
    t0="$(now_s)"
    q "INSERT INTO node_traffic_reports (server_id, report_id, received_at, entries, content_sha256, entry_count, upload_bytes,
         download_bytes, invalid_count, unlisted_count)
       SELECT s.ids[1 + g % array_length(s.ids, 1)], 'rehearse-' || g,
              CASE WHEN g <= $d3 THEN now() - (g::float8 / greatest($d3, 1)) * interval '71 hours'
                   ELSE now() - interval '73 hours' - ((g - $d3)::float8 / greatest($total - $d3, 1)) * ($span * interval '1 day' - interval '73 hours') END,
              '[]'::jsonb, sha256(g::text::bytea), 0, 0, 0, 0, 0
         FROM (SELECT array_agg(id) AS ids FROM servers) s, generate_series(1, $total) g
        WHERE s.ids IS NOT NULL" >/dev/null
    q "ANALYZE node_traffic_reports" >/dev/null
    log "造数据：node_traffic_reports $(q 'SELECT count(*) FROM node_traffic_reports') 行（近 3 天 $(q "SELECT count(*) FROM node_traffic_reports WHERE received_at >= now() - interval '3 days'") 行，跨 $span 天，$(since "$t0") 秒；数据是造的，只为迁移计时）"
  fi

  # ---- 第 4 步：verify → up
  TMP_MASTER="$(head -c 32 /dev/urandom | base64 -w0)" TMP_JWT1="$(head -c 32 /dev/urandom | base64 -w0)" TMP_JWT2="$(head -c 32 /dev/urandom | base64 -w0)"
  DSN="postgres://pandora_owner@/pandora?host=$SOCK&port=$PORT&sslmode=disable"
  printf 'public_base_url: https://rehearse.invalid\ngrpc:\n  node:\n    public_host: rehearse.invalid\nlog:\n  level: warn\n' >"$WORK/etc/config.yaml"
  before_top="$(db_top)" before_id="$(q 'SELECT max(id) FROM goose_db_version')"
  snapshot >"$OUT/snap.before"; integrity >"$OUT/integ.before"; schema_dump pandora "$OUT/schema.before"
  if [ -n "${REHEARSE_LIVE_TOP:-}" ] && [ "$before_top" != "$REHEARSE_LIVE_TOP" ]; then
    die "备份里迁移到 $before_top，线上库已到 $REHEARSE_LIVE_TOP：这份备份之后线上又跑过迁移，演练不代表线上。先做一份新备份（【写】先问用户：systemctl start pandora-backup.service），或用 REHEARSE_ARCHIVE 指一份新的"
  fi
  log "第 4 步：升级前库里迁移到 $before_top；migrate verify："
  verify_line || true
  case "$VERIFY" in
    'verify-result: ok') ;;
    'verify-result: needs-confirmation '*)
      v="${VERIFY##* }"
      [ "${REHEARSE_MIGRATIONS_VERIFIED:-}" = "$v" ] \
        || die "临时库对账要确认（$VERIFY）：按 RUNBOOK 第 23 章核对后，加 REHEARSE_MIGRATIONS_VERIFIED=$v 重跑（只用于临时库）"
      export PANDORA_MIGRATIONS_VERIFIED="$v"
      log "按 REHEARSE_MIGRATIONS_VERIFIED=$v 放行没有账的行（只在临时库）" ;;
    *) die "临时库对账没过：$VERIFY（RUNBOOK 第 23 章）" ;;
  esac
  t0="$(now_s)"
  pandora_tmp migrate up || die "migrate up 失败（输出见上）"
  log "migrate up：$before_top → $(db_top)，共 $(since "$t0") 秒；逐个耗时："
  timings "$before_id" "$(date +%s.%N)"
  unset PANDORA_MIGRATIONS_VERIFIED
  # 「流量上报留档」：带 retention_keep_traffic_reports 迁移的包，在有 7 天前上报的库上升级后应是 31（升级前的保留期），
  # 否则 worker 第一次清理（03:44 UTC）就删掉 7～31 天前的上报
  v="$(q "SELECT value::text FROM settings WHERE key = 'retention.traffic_reports_days'")"
  log "升级后「流量上报留档」：${v:-（没有行，取代码缺省 7）}"
  if grep -q '_retention_keep_traffic_reports\.sql ' "$OUT/manifest" \
     && [ "$(q "SELECT EXISTS (SELECT 1 FROM node_traffic_reports WHERE received_at < now() - interval '7 days')")" = t ] \
     && [ "$v" != 31 ]; then
    die "有 7 天前的上报，升级后「流量上报留档」却不是 31（是 ${v:-缺省 7}）：上线后第一次清理会删掉 7～31 天前的上报"
  fi
  verify_line || die "升级后 verify 不是 ok：$VERIFY"
  [ "$VERIFY" = 'verify-result: ok' ] || die "升级后 verify 不是 ok：$VERIFY"
  snapshot >"$OUT/snap.after"; integrity >"$OUT/integ.after"; schema_dump pandora "$OUT/schema.after"
  compare_snap "关键表行数与余额合计：升级前 → 升级后" "$OUT/snap.before" "$OUT/snap.after"
  compare_snap "账本巡检违例数：升级前 → 升级后" "$OUT/integ.before" "$OUT/integ.after"
  # 升级后的表结构要与同一个程序新建的库相同：不同说明库里有别的程序留下的东西（比如同号不同内容的迁移）
  DB=postgres q "CREATE DATABASE pandora_fresh OWNER pandora_owner TEMPLATE template0 ENCODING 'UTF8'" >/dev/null
  DSN="${DSN/\/pandora\?//pandora_fresh?}" pandora_tmp migrate up || die "新建库 migrate up 失败"
  schema_dump_cycled pandora "$OUT/schema.after.c"; schema_dump_cycled pandora_fresh "$OUT/schema.fresh.c"
  schema_compare "升级后的库 与 同一程序新建的库" "$OUT/schema.after.c" "$OUT/schema.fresh.c" || fresh_ok=0

  # ---- 第 5 步：退回升级前的版本，再 up
  t0="$(now_s)"
  pandora_tmp migrate down --to "$before_top" || die "migrate down --to $before_top 失败（输出见上）"
  log "第 5 步：migrate down --to $before_top：$(since "$t0") 秒，库里迁移 $(db_top)"
  [ "$(db_top)" = "$before_top" ] || die "退到了 $(db_top)，不是 $before_top"
  verify_line || true
  log "退回后 verify：$VERIFY（新程序看低于它最高号的库，ok 才对）"
  [ "$VERIFY" = 'verify-result: ok' ] || die "退回后 verify 不是 ok"
  snapshot >"$OUT/snap.down"; integrity >"$OUT/integ.down"; schema_dump pandora "$OUT/schema.down"
  compare_snap "关键表行数与余额合计：升级前 → 退回后" "$OUT/snap.before" "$OUT/snap.down"
  compare_snap "账本巡检违例数：升级前 → 退回后" "$OUT/integ.before" "$OUT/integ.down"
  schema_compare "退回后的库 与 升级前" "$OUT/schema.before" "$OUT/schema.down" || down_ok=0
  t0="$(now_s)"
  pandora_tmp migrate up || die "再次 migrate up 失败（输出见上）"
  verify_line || true
  [ "$VERIFY" = 'verify-result: ok' ] || die "再次升级后 verify 不是 ok：$VERIFY"
  schema_dump pandora "$OUT/schema.again"
  log "再 up：$before_top → $(db_top)，$(since "$t0") 秒"
  schema_compare "再次升级后 与 第一次升级后" "$OUT/schema.after" "$OUT/schema.again" || down_ok=0
  compare_snap "账本巡检违例数：升级前 → 再次升级后" "$OUT/integ.before" <(integrity)

  # ---- 第 6 步：清理在 EXIT 里做
  (( fresh_ok == 1 )) || die "升级后的表结构与新建库不同（见上）：库里有这一版之外的迁移留下的东西，不能升级（RUNBOOK 第 23 章）"
  (( down_ok == 1 )) || die "退回或再升级后的表结构对不上（见上）"
  log "演练通过：升级 $before_top → $(db_top)、退回、再升级都走通，表结构与新建库相同"
}

case "${1:-}" in
  run) shift; cmd_run "$@" ;;
  host) cmd_host ;;
  cleanup) cmd_cleanup ;;
  *) sed -n '2,25p' "$0" >&2; exit 64 ;;
esac
