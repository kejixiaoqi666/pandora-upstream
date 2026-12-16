#!/usr/bin/env bash
# 只做物理备份和隔离演练。退出 0 不表示异地，也不能授权跳过升级备份。
set -euo pipefail
umask 077
die() { echo "$*" >&2; exit 1; }
[[ $EUID != 0 && $# == 2 ]] || die '以非 root 用户运行：pitr.sh full|mark|verify /绝对路径/pgbackrest.conf'
conf=$2
[[ $conf =~ ^/[a-zA-Z0-9_./-]+$ && -f $conf && $(stat -Lc %a "$conf") == 600 ]] || die '配置须为 0600，路径只用字母数字和 _./-'
br=$(command -v pgbackrest)
[[ $br =~ ^/[a-zA-Z0-9_./-]+$ ]] || die 'pgbackrest 路径不合法'
[[ -z ${!PGBACKREST_@} ]] || die '请清除 pgBackRest 环境覆盖项'
repo=("$br" --config="$conf" --stanza=pandora --repo=1 --repo1-cipher-type=aes-256-cbc --log-level-console=warn)
sql=(psql -XqAtw -v ON_ERROR_STOP=1 -U postgres)
case $1 in
  full)
    exec "${repo[@]}" --type=full --archive-check backup
    ;;
  mark)
    # 先固定全备，避免恢复误选标记以后的备份。
    label=$("${repo[@]}" --output=json info | jq -er '
      .[0] | select(.status.code == 0) | [.backup[] | select(.type == "full" and .error == false)] | last.label // empty')
    name=pandora_$(openssl rand -hex 16)
    source_sql=("${sql[@]}" -d postgres)
    point=$("${source_sql[@]}" -F ' ' -c "SELECT system_identifier, timeline_id, pg_create_restore_point('$name')
      FROM pg_control_system(), pg_control_checkpoint()
      WHERE current_setting('server_version_num')::int / 10000 = 18 AND current_setting('archive_mode') = 'on' AND NOT pg_is_in_recovery()")
    [[ -n $point ]] || die '需要启用归档的 PG18 主库'
    "${source_sql[@]}" -c 'SELECT pg_switch_wal()' >/dev/null
    printf '%s %s %s\n' "$label" "$point" "$name"
    exit 0
    ;;
  verify) ;;
  *) die '未知操作' ;;
esac

read -r label sys timeline lsn name extra
[[ $label =~ ^[0-9]{8}-[0-9]{6}F$ && $sys =~ ^[0-9]+$ && $timeline =~ ^[1-9][0-9]*$ &&
   $lsn =~ ^[0-9A-F]{1,8}/[0-9A-F]{1,8}$ && $name =~ ^pandora_[0-9a-f]{32}$ && -z $extra ]] || die '恢复点格式错误'
[[ ${TMPDIR:-/tmp} =~ ^/[a-zA-Z0-9_./-]+$ ]] || die '临时目录路径不合法'
work=$(mktemp -d "${TMPDIR:-/tmp}/pitr.XXXXXXXX")
data=$work/data
# shellcheck disable=SC2317 # EXIT 触发
cleanup() {
  if [[ -f $data/postmaster.pid ]]; then
    pg_ctl -D "$data" -m immediate -w stop >&2 || die "停库失败，保留 $work"
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP
mkdir "$data" "$work/tablespaces"
"${repo[@]}" --pg1-path="$data" --tablespace-map-all="$work/tablespaces" --set="$label" --type=none restore
# 不加载源端配置、扩展、连接或归档命令。仅从指定仓同步取 WAL。
rm -f "$data/postgresql.auto.conf" "$data/standby.signal"
touch "$data/recovery.signal"
printf 'local all postgres trust\n' >"$work/hba"
cat >"$work/postgresql.conf" <<EOF
listen_addresses = ''
unix_socket_directories = '$work'
hba_file = '$work/hba'
archive_mode = off
hot_standby = on
restore_command = '$br --config=$conf --pg1-path=$data --stanza=pandora --repo=1 --no-archive-async archive-get %f "%p"'
recovery_target_timeline = '$timeline'
recovery_target_name = '$name'
recovery_target_action = 'pause'
EOF
pg_ctl -D "$data" -o "-c config_file=$work/postgresql.conf" -l "$work/server.log" -t 300 -w start >&2 || die '隔离恢复启动失败，检查全备、WAL 和恢复参数'
unset PGHOSTADDR PGSERVICE PGOPTIONS
for ((i=0; i<300; i++)); do
  state=$("${sql[@]}" -h "$work" -p 5432 -d postgres -c "SELECT pg_get_wal_replay_pause_state(),
    system_identifier = '$sys' AND pg_last_wal_replay_lsn() = '$lsn'::pg_lsn FROM pg_control_system()") || die '回放中断或目标库不可读'
  if [[ $state == 'paused|t' ]]; then
    db=${PGDATABASE:-postgres}
    [[ $db =~ ^[a-zA-Z0-9_-]+$ ]] || die '不支持的库名'
    "${sql[@]}" -h "$work" -p 5432 -d "$db" -c 'SELECT 1' >/dev/null
    printf 'replayed=%s timeline=%s full=%s offsite=unproven fast_path=denied\n' "$lsn" "$timeline" "$label"
    exit 0
  fi
  [[ $state != 'paused|f' ]] || die '恢复点 LSN 或集群标识不匹配'
  sleep 1
done
die '未在时限内回放到指定恢复点'
