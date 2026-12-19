#!/usr/bin/env bash
# 面板数据库的加密备份（pandora-backup.timer 每小时一次，以 root 跑；xiaobai 2026-12-19 定，原来每天一次）：
#   核心备份：pg_dump（custom 格式，带属主与权限，zstd；遥测明细表只带结构）→ 流式让 pg_restore --list 核一遍目录
#   → age 加密 → 先发布校验文件再发布归档 → pandora backup seal-local 写本地封条
#   → 本地留存（2 天内的每份都留，再往前每天留最新一份，留 PANDORA_BACKUP_RETENTION_DAYS 天，缺省 14）→ 放掉维护锁
#   → 配了 /etc/pandora/backup-webdav.json 就 pandora backup webdav-upload 传异地 → 可选的 PANDORA_BACKUP_REMOTE_HOOK
#   → 后台开了「每周一份全量」、最新一份全量满 7 天时重新拿锁再做一份全量（只在本地）。
# 开始前按上一份的大小估这一次，备份目录空闲不到估值的 1.5 倍就不开始。
# 带 --local-only 只做本地这一份核心备份（不传异地、不跑异地 hook、不做每周全量）：升级换程序前（upgrade.sh）
# 与手工改库前用它；定时单元不带，异地由每小时这一次传。
# 带 --full 只做一份全量（不排除任何表，放 full/，只在本地，留最新 2 份）：整理大表等要整库回退点的操作前用它。
# 升级前备份由安装器写（install-lib.sh 的 pandora_pre_upgrade_dump，同样加密、校验、封条），放 pre-upgrade/。
# Redis 不备份（会话丢了只需重新登录，任务丢了靠对账补）。
# 备份目录取 `pandora backup dir`（config 的 backup.dir，与后台系统状态页读的是同一个），不在 deploy.env 里另写一份。
# 读 /etc/pandora/deploy.env（root 所有、0600、单链接）里的 POSTGRES_DB / POSTGRES_PORT / POSTGRES_SUPER_PASSWORD 与 PANDORA_BACKUP_*。
set -Eeuo pipefail
umask 077
cd "$(dirname "$0")"
die() { echo "backup: $*" >&2; exit 1; }
require_command() { command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"; }
require_trusted_parent_chain() {
  local path="$1" parent mode
  [[ "$path" = /* && "$(readlink -m -- "$path")" = "$path" ]] \
    || die "trusted path must be absolute and normalized: $path"
  parent="$(dirname "$path")"
  while :; do
    [ -d "$parent" ] && [ ! -L "$parent" ] \
      || die "trusted path parent is not a real directory: $parent"
    [ "$(stat -c %u -- "$parent")" = 0 ] \
      || die "trusted path parent must be root-owned: $parent"
    mode=$((8#$(stat -c %a -- "$parent")))
    (( (mode & 0022) == 0 )) \
      || die "trusted path parent must not be group/world writable: $parent"
    [ "$parent" = / ] && break
    parent="$(dirname "$parent")"
  done
}
load_trusted_env() {
  local env_file="$1" env_fd mode path_id fd_id
  require_trusted_parent_chain "$env_file"
  [ -f "$env_file" ] && [ ! -L "$env_file" ] \
    || die "environment file must be a regular non-symlink: $env_file"
  [ "$(stat -c %u -- "$env_file")" = 0 ] && [ "$(stat -c %h -- "$env_file")" = 1 ] \
    || die "environment file must be root-owned with one link"
  mode=$((8#$(stat -c %a -- "$env_file")))
  (( (mode & 0177) == 0 )) || die "environment file mode must be 0400 or 0600"
  exec {env_fd}<"$env_file"
  path_id="$(stat -Lc %d:%i -- "$env_file")"
  fd_id="$(stat -Lc %d:%i -- "/proc/self/fd/$env_fd")"
  [ "$path_id" = "$fd_id" ] || die "environment file changed while opening"
  # 逐行读 KEY=VALUE，不 source、不展开：值原样取（去掉一层成对引号）。只收 POSTGRES_* 与 PANDORA_* 两组键，
  # 文件里写了 PATH、IFS 之类也不会改到本脚本的运行环境；赋的是普通变量，不导出给子进程
  local line key value
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    [[ "$line" =~ ^([A-Z][A-Z0-9_]*)=(.*)$ ]] || continue
    key="${BASH_REMATCH[1]}" value="${BASH_REMATCH[2]}"
    [[ "$key" == POSTGRES_* || "$key" == PANDORA_* ]] || continue
    if [[ "$value" =~ ^\"(.*)\"$ ]] || [[ "$value" =~ ^\'(.*)\'$ ]]; then value="${BASH_REMATCH[1]}"; fi
    printf -v "$key" '%s' "$value"
  done <&"$env_fd"
  exec {env_fd}<&-
}
# 以超级用户跑 PostgreSQL 客户端（psql、pg_dump、pg_restore、createdb、dropdb）：本机客户端经
# 127.0.0.1:POSTGRES_PORT 以 postgres 超级用户连（不用 runuser 切到 postgres：备份单元的系统调用过滤
# 不许切换用户）。口令只经环境变量 PGPASSWORD 给这一个客户端，不进命令行参数、不导出给整个脚本。
# 只读归档目录（pg_restore --list）不连库，不要求凭据；要连库的先过 pandora_pg_require_login。
# 备份、校验、恢复三件套各带一份（只信任自己，不 source 共用文件），backup-scripts_mock_test.sh 核对逐字一致。
pandora_pg() {
  local tool="$1"; shift
  PGPASSWORD="${POSTGRES_SUPER_PASSWORD-}" PGHOST=127.0.0.1 PGPORT="${POSTGRES_PORT-}" PGUSER=postgres \
    PGSSLMODE=disable "$tool" "$@"
}
# 核对要用到的本机客户端
pandora_pg_require() {
  local tool
  for tool in "$@"; do require_command "$tool"; done
}
# 连库要的凭据：postgres 超级用户的口令与本机端口
pandora_pg_require_login() {
  : "${POSTGRES_SUPER_PASSWORD:?POSTGRES_SUPER_PASSWORD is required}"
  [[ "${POSTGRES_PORT:-}" =~ ^[0-9]+$ ]] || die "POSTGRES_PORT must be a port number"
}
# 唯一的参数：--local-only（只做本地这一份核心备份）或 --full（只做一份本地全量）
mode=core
local_only=0
case "${1-}" in
  "") ;;
  --local-only) local_only=1 ;;
  --full) mode=full; local_only=1 ;;
  *) die "usage: backup-postgres.sh [--local-only|--full]" ;;
esac
[ "$#" -le 1 ] || die "usage: backup-postgres.sh [--local-only|--full]"
require_command readlink
require_command stat
# 部署脚本的变量文件（安装器写的 /etc/pandora/deploy.env，root 所有、0600）；PANDORA_DEPLOY_ENV 只给桩测试改路径
load_trusted_env "${PANDORA_DEPLOY_ENV:-/etc/pandora/deploy.env}"

# 跑 root 所有、单链接、不可他写的程序（发布包的 pandora 二进制），与 verify-backup.sh 同一份
run_trusted_executable() {
  local executable="$1" executable_fd path_id fd_id mode rc; shift
  require_trusted_parent_chain "$executable"
  [ -f "$executable" ] && [ ! -L "$executable" ] && [ -x "$executable" ] \
    || die "trusted executable is not a regular executable file"
  [ "$(stat -c %u -- "$executable")" = 0 ] && [ "$(stat -c %h -- "$executable")" = 1 ] \
    || die "trusted executable must be root-owned with one link"
  mode=$((8#$(stat -c %a -- "$executable")))
  (( (mode & 06022) == 0 )) || die "trusted executable has an unsafe mode"
  exec {executable_fd}<"$executable"
  path_id="$(stat -Lc %d:%i -- "$executable")"
  fd_id="$(stat -Lc %d:%i -- "/proc/self/fd/$executable_fd")"
  [ "$path_id" = "$fd_id" ] || die "trusted executable changed while opening"
  "/proc/self/fd/$executable_fd" "$@" || rc=$?
  exec {executable_fd}<&-
  return "${rc:-0}"
}
validate_hook() {
  local hook="$1" label="$2" mode
  [ -z "$hook" ] && return 0
  require_trusted_parent_chain "$hook"
  [ -f "$hook" ] && [ ! -L "$hook" ] && [ -x "$hook" ] \
    || die "$label is not a trusted executable file: $hook"
  [ "$(stat -c %u -- "$hook")" = 0 ] && [ "$(stat -c %h -- "$hook")" = 1 ] \
    || die "$label must be root-owned with one link"
  mode=$((8#$(stat -c %a -- "$hook")))
  (( (mode & 06022) == 0 )) || die "$label has an unsafe mode"
}
run_hook() {
  local hook="$1" hook_fd path_id fd_id rc; shift
  [ -z "$hook" ] && return 0
  validate_hook "$hook" hook
  exec {hook_fd}<"$hook"
  path_id="$(stat -Lc %d:%i -- "$hook")"
  fd_id="$(stat -Lc %d:%i -- "/proc/self/fd/$hook_fd")"
  [ "$path_id" = "$fd_id" ] || die "hook changed while opening"
  env -i PATH=/usr/bin:/bin "/proc/self/fd/$hook_fd" "$@" || rc=$?
  exec {hook_fd}<&-
  return "${rc:-0}"
}

: "${POSTGRES_DB:?POSTGRES_DB is required}"
: "${PANDORA_BACKUP_AGE_RECIPIENT:?PANDORA_BACKUP_AGE_RECIPIENT is required; plaintext backups are forbidden}"
: "${PANDORA_BACKUP_AGE_IDENTITY:?PANDORA_BACKUP_AGE_IDENTITY is required: every local backup is sealed with it}"
[[ "$PANDORA_BACKUP_AGE_IDENTITY" = /* ]] || die "PANDORA_BACKUP_AGE_IDENTITY must be an absolute path"
# 本地核心备份留几天（合并待拍板第 12 项：14 天）；最新一份不管多旧都留。旧的 PANDORA_BACKUP_RETENTION_COUNT 不再读
retention_days="${PANDORA_BACKUP_RETENTION_DAYS:-14}"
[[ "$retention_days" =~ ^[1-9][0-9]{0,3}$ ]] || die "PANDORA_BACKUP_RETENTION_DAYS must be a positive integer (days)"
# 全量备份（--full 与每周一份）留最新几份
full_keep=2
# 缺省取安装根目录（本脚本在 <根>/deploy/ 下）的 bin/pandora
pandora_bin="${PANDORA_BACKUP_BIN:-$(dirname -- "$PWD")/bin/pandora}"
[[ "$pandora_bin" = /* ]] || die "PANDORA_BACKUP_BIN must be an absolute path"
# 异地备份：这个文件在就上传（与系统状态页「异地备份已配置」同一个判断）；只给桩测试改路径
webdav_config="${PANDORA_BACKUP_WEBDAV_CONFIG:-/etc/pandora/backup-webdav.json}"
[[ "$webdav_config" = /* ]] || die "PANDORA_BACKUP_WEBDAV_CONFIG must be an absolute path"

case "$PANDORA_BACKUP_AGE_RECIPIENT" in
  *CHANGE_ME*|*REPLACE*) die "replace the placeholder PANDORA_BACKUP_AGE_RECIPIENT" ;;
  age1*|age-plugin-*) ;;
  *) die "PANDORA_BACKUP_AGE_RECIPIENT does not look like an age recipient" ;;
esac

remote_hook="${PANDORA_BACKUP_REMOTE_HOOK:-}"
failure_hook="${PANDORA_BACKUP_FAILURE_HOOK:-}"
if [ "$remote_hook" = managed-pair ]; then
  if [ -e "$webdav_config" ] || [ -L "$webdav_config" ]; then
    die 'managed-pair cannot be combined with signed WebDAV'
  fi
else
  validate_hook "$remote_hook" PANDORA_BACKUP_REMOTE_HOOK
fi
validate_hook "$failure_hook" PANDORA_BACKUP_FAILURE_HOOK
require_command age
pandora_pg_require pg_dump pg_restore psql
pandora_pg_require_login
require_command sha256sum
require_command find
require_command flock
require_command ln
require_command install
require_command df

# 备份目录：config 的 backup.dir（pandora backup dir 已核过是规范的绝对路径、不是 /）
backup_dir="$(run_trusted_executable "$pandora_bin" backup dir)" || die "cannot read backup.dir (pandora backup dir failed)"
[[ "$backup_dir" = /* && "$backup_dir" != / ]] || die "backup.dir must be an absolute path other than /: $backup_dir"
# 核心备份只带结构、不带数据的表（遥测明细，见 internal/pkg/dbbackup 的 TelemetryTables）
exclude_args=()
if [ "$mode" = core ]; then
  telemetry="$(run_trusted_executable "$pandora_bin" backup telemetry-tables)" || die "cannot read the telemetry table list (pandora backup telemetry-tables failed)"
  while IFS= read -r table; do
    [[ "$table" =~ ^[a-z_][a-z0-9_]*$ ]] || die "unexpected table name from pandora backup telemetry-tables: $table"
    exclude_args+=("--exclude-table-data=public.$table")
  done <<<"$telemetry"
  [ "${#exclude_args[@]}" -gt 0 ] || die "pandora backup telemetry-tables printed no tables"
fi

# 维护锁：备份与恢复共用。放在只归备份单元的运行目录里（RuntimeDirectory=pandora-maintenance），
# 不与面板服务的运行目录共用：服务停下时 systemd 会删它们的运行目录，恢复正是先停服务再动库。
# 只在读库与清理本地归档时拿着（几秒；每周全量另拿一次），传异地前放掉：升级前的 --local-only 不用等上传。
# 被占着就等，最多 30 分钟（每小时这一次与升级前那一次撞上时，后到的等几秒，不失败）
maintenance_lock_dir=/run/pandora-maintenance
maintenance_lock=/run/pandora-maintenance/database-maintenance.lock
install -d -m 0700 -- "$maintenance_lock_dir"
require_trusted_parent_chain "$maintenance_lock"
[ "$(stat -c %u -- "$maintenance_lock_dir")" = 0 ] \
  || die "database maintenance lock directory must be root-owned"
state_mode=$((8#$(stat -c %a -- "$maintenance_lock_dir")))
# 掩码是 0077 而不是 0177：目录必须保留属主的执行位，否则连自己都进不去
(( (state_mode & 0077) == 0 )) || die "database maintenance lock directory mode must be 0700"
take_maintenance_lock() {
  exec 9>"$maintenance_lock"
  flock -w 1800 9 || die "database backup or restore is still running after 30 minutes"
}
take_maintenance_lock

workdir=""
tmp=""
tmp_checksum=""
fifo=""
validator_status=""
on_exit() {
  local rc=$?
  trap - EXIT ERR INT TERM
  [ -n "$tmp" ] && [ -f "$tmp" ] && rm -f -- "$tmp"
  [ -n "$tmp_checksum" ] && [ -f "$tmp_checksum" ] && rm -f -- "$tmp_checksum"
  [ -n "$fifo" ] && [ -p "$fifo" ] && rm -f -- "$fifo"
  [ -n "$validator_status" ] && [ -f "$validator_status" ] && rm -f -- "$validator_status"
  [ -n "$workdir" ] && [ -d "$workdir" ] && rmdir -- "$workdir" 2>/dev/null || true
  if [ "$rc" -ne 0 ] && [ -n "$failure_hook" ]; then
    run_hook "$failure_hook" backup_failed "$rc" || true
  fi
  exit "$rc"
}
trap on_exit EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# 备份目录由安装器建成 root:pandora 0750：面板（以 pandora 用户跑）的系统状态页要列目录、看最新几份的时间与大小；
# 文件本身都是 0600（umask 077），面板读不到内容。这里只在目录不存在时建成 0700，不改已有目录的属组与权限
#（备份单元的系统调用过滤不许 chown）。目录必须是 root 所有的真目录，组不可写、其他人无权限。
# 顶层只放每天的核心备份；全量备份放 full/（root 独占），升级前备份由安装器放 pre-upgrade/
[ -e "$backup_dir" ] || install -d -m 0700 -- "$backup_dir"
[ -d "$backup_dir" ] && [ ! -L "$backup_dir" ] || die "backup.dir is not a real directory: $backup_dir"
[ "$(stat -c %u -- "$backup_dir")" = 0 ] || die "backup.dir must be root-owned: $backup_dir"
dir_mode=$((8#$(stat -c %a -- "$backup_dir")))
(( (dir_mode & 0027) == 0 )) || die "backup.dir must not be group-writable or accessible to others (0700 or 0750): $backup_dir"
full_dir="$backup_dir/full"
if [ "$mode" = full ] || [ -e "$full_dir" ]; then
  [ -e "$full_dir" ] || install -d -m 0700 -- "$full_dir"
  [ -d "$full_dir" ] && [ ! -L "$full_dir" ] && [ "$(stat -c %u -- "$full_dir")" = 0 ] \
    && (( (8#$(stat -c %a -- "$full_dir") & 0077) == 0 )) || die "full backup directory must be a root-owned 0700 directory: $full_dir"
fi

# 一个目录里最新一份归档（名字里是 UTC 时间戳，字典序即时间序）；没有输出空串。
# 取最后一条用 tail（读完整个流），不用 sort -r | head：head 读到第一条就退出，sort 后面的写收到 SIGPIPE，
# pipefail 让脚本失败（12-13 生产 82 份归档时升级前备份因此被拒）
newest_archive() {
  find "$1" -maxdepth 1 -type f -name 'pandora-postgres-*.dump.age' -print0 | sort -z | tail -z -n 1 | tr -d '\0'
}

# 备份前按同一目录里上一份归档的大小估这一次（没有上一份时按库大小的五分之一估：实测整库归档约为库的 15%），
# 备份目录的空闲空间不到估值的 1.5 倍就不开始：touch 第二个参数给的标记（系统状态页据它告警），以失败退出。
# 核心备份用 .space-short，全量用 .full-space-short（都在备份目录顶层：面板读不了 root 0700 的 full/），
# 免得全量没空间时状态页说核心备份没开始
check_space() {
  local dir="$1" marker="$2" prev estimate avail
  prev="$(newest_archive "$dir")"
  if [ -n "$prev" ]; then
    estimate="$(stat -c %s -- "$prev")"
  else
    estimate="$(pandora_pg psql -d "$POSTGRES_DB" -Atc 'SELECT pg_database_size(current_database()) / 5' 2>/dev/null)" || estimate=""
  fi
  [[ "$estimate" =~ ^[0-9]+$ ]] || estimate=0
  avail="$(df -PB1 -- "$dir" | awk 'NR == 2 { print $4 }')"
  [[ "$avail" =~ ^[0-9]+$ ]] || die "cannot read the free space of $dir"
  if (( avail * 2 < estimate * 3 )); then
    touch -- "$backup_dir/$marker"
    die "not enough free space in $dir: $avail bytes free, estimated archive $estimate bytes (needs 1.5x); nothing was written"
  fi
}

# 出一份加密归档：pg_dump（custom 格式，带属主与权限，zstd 压缩）→ 流式让 pg_restore --list 核一遍目录 → age 加密
# → 先发布校验文件再发布归档 → pandora backup seal-local 写本地封条。$1 是目录，其余是给 pg_dump 的额外参数。
# 写完把归档路径放在全局变量 archive、checksum 里
make_archive() {
  local dir="$1" stamp hash validator_pid; shift
  # 归档名精确到秒：上一份刚好在同一秒写完（连跑两次）时等到下一秒再取，不报「已存在」
  for _ in 1 2 3; do
    stamp="$(date -u +%Y%m%dT%H%M%SZ)"
    archive="$dir/pandora-postgres-${stamp}.dump.age"
    checksum="${archive}.sha256"
    [ -e "$archive" ] || [ -e "$checksum" ] || break
    sleep 1
  done
  [ ! -e "$archive" ] && [ ! -e "$checksum" ] || die "backup artifact already exists: $archive"
  workdir="$(mktemp -d "$dir/.pandora-postgres-${stamp}.XXXXXX")"
  tmp="$workdir/archive.tmp"
  tmp_checksum="$workdir/archive.sha256.tmp"
  fifo="$workdir/plain.dump.fifo"
  validator_status="$workdir/validator.status"
  mkfifo -m 0600 "$fifo"

  # pg_restore --list may stop reading after the archive TOC. Keep the same FIFO
  # descriptor open and drain any remaining dump bytes so tee never receives
  # SIGPIPE. Persist the validator exit code for the parent after the drain.
  (
    set +e
    exec 3<"$fifo"
    pandora_pg pg_restore --list <&3 >/dev/null
    validator_rc=$?
    cat <&3 >/dev/null
    printf '%s\n' "$validator_rc" >"$validator_status"
    exec 3<&-
  ) &
  validator_pid=$!
  # 带属主与权限导出：restore-postgres.sh 照原样还原属主与权限
  pandora_pg pg_dump -d "$POSTGRES_DB" \
      --format=custom --compress=zstd "$@" \
    | tee "$fifo" \
    | age --encrypt --recipient "$PANDORA_BACKUP_AGE_RECIPIENT" >"$tmp"
  wait "$validator_pid" || die "backup validator process failed"
  [ -f "$validator_status" ] || die "backup validator did not report a result"
  [ "$(cat "$validator_status")" = "0" ] || die "pg_restore rejected the streamed custom-format dump"
  rm -f -- "$validator_status"
  validator_status=""
  rm -f -- "$fifo"
  fifo=""

  [ -s "$tmp" ] || die "encrypted backup is empty"

  hash="$(sha256sum "$tmp" | awk '{print $1}')"
  printf '%s  %s\n' "$hash" "$(basename "$archive")" >"$tmp_checksum"
  # Publish the checksum first. This may leave a harmless orphan checksum after
  # a crash, but never exposes an archive without the checksum required by every
  # verifier. Cross-file atomic publication is not available on a normal FS.
  ln -- "$tmp_checksum" "$checksum" || die "checksum destination already exists"
  rm -f -- "$tmp_checksum"
  tmp_checksum=""
  ln -- "$tmp" "$archive" || die "backup destination already exists"
  rm -f -- "$tmp"
  tmp=""
  rmdir -- "$workdir"
  workdir=""

  # 本地封条（<归档>.seal）：用这台安装的 age 私钥派生的 HMAC 签归档与校验文件，verify-backup.sh 凭它确认
  # 这份备份是本安装写出的（见 internal/pkg/dbbackup 的 LocalSealSchema）。封不上就算备份失败，并把刚发布的
  # 归档与校验文件撤掉：留在原地的话，系统状态页与留存都会把它当成一份备份，可它恢复不了。
  # 封条前还核私钥推出的收件人就是 PANDORA_BACKUP_AGE_RECIPIENT：对不上的私钥封得上、却解不开这份备份
  if ! run_trusted_executable "$pandora_bin" backup seal-local "$archive" "$checksum" "$PANDORA_BACKUP_AGE_IDENTITY" "$PANDORA_BACKUP_AGE_RECIPIENT" >/dev/null; then
    rm -f -- "$archive" "$checksum" "${archive}.seal"
    die "sealing the local backup failed (age identity $PANDORA_BACKUP_AGE_IDENTITY readable, root-owned, 0600, one valid AGE-SECRET-KEY-1 line matching PANDORA_BACKUP_AGE_RECIPIENT?); the unsealed archive was removed"
  fi
  echo "backup size: $(stat -c %s -- "$archive") bytes ($(basename "$archive"))"
}

# 删一份归档连同 .sha256、.seal
drop_archive() { rm -f -- "$1" "$1.sha256" "$1.seal"; }

# 全量备份（不排除表）：--full 手动做，或每周一份；只在本地 full/，不传异地。留最新 full_keep 份
make_full() {
  local kept=0 old
  [ -e "$full_dir" ] || install -d -m 0700 -- "$full_dir"
  check_space "$full_dir" .full-space-short
  make_archive "$full_dir"
  full_archive="$archive"
  rm -f -- "$backup_dir/.full-space-short"
  while IFS= read -r -d '' old; do
    kept=$((kept + 1))
    if [ "$kept" -gt "$full_keep" ]; then drop_archive "$old"; fi
  done < <(find "$full_dir" -maxdepth 1 -type f -name 'pandora-postgres-*.dump.age' -print0 | sort -z -r)
}

if [ "$mode" = full ]; then
  make_full
  trap - EXIT INT TERM
  echo "backup complete: $full_archive"
  exit 0
fi

check_space "$backup_dir" .space-short
make_archive "$backup_dir" "${exclude_args[@]}"
rm -f -- "$backup_dir/.space-short"

# 留存只动本脚本在这个目录里写出的文件，按归档名里的 UTC 时间（xiaobai 2026-12-19 定）：2 天内的每份都留，
# 再往前每天（UTC 日）留最新一份，留到 retention_days 天；最新一份不管多旧都留。从新到旧走一遍，每天先遇到的就是那天最新的
#（2 天内留下的也占住它那一天，过了 2 天它仍是那天最新的，照留）。只有校验文件与封条都在的才算一份、占名额：
# 断电留下的没封条的归档恢复不了（verify-backup.sh 拒绝），也可能是另一个进程正在封的，它只按 retention_days 留
hourly_cutoff="$(date -u -d '-2 days' +%Y%m%dT%H%M%SZ)"
cutoff="$(date -u -d "-$retention_days days" +%Y%m%dT%H%M%SZ)"
first=1
declare -A kept_days=()
while IFS= read -r -d '' old; do
  name="$(basename "$old")"
  stamp="${name#pandora-postgres-}"
  stamp="${stamp%.dump.age}"
  day="${stamp:0:8}"
  if [ ! -f "$old.sha256" ] || [ ! -f "$old.seal" ]; then
    [[ "$stamp" < "$cutoff" ]] && drop_archive "$old"
    continue
  fi
  keep="$first"
  if [[ ! "$stamp" < "$cutoff" ]] && { [[ ! "$stamp" < "$hourly_cutoff" ]] || [ -z "${kept_days[$day]:-}" ]; }; then keep=1; fi
  [ "$keep" = 1 ] || drop_archive "$old"
  first=0
  kept_days[$day]=1
done < <(find "$backup_dir" -maxdepth 1 -type f -name 'pandora-postgres-*.dump.age' -print0 | sort -z -r)

# 读库与清理做完了：放掉维护锁，再传异地（几分钟），这期间升级前备份与恢复都不用等
exec 9>&-

# 旧版可能只打印帮助就退出 0，不代表异地已收件。
upload_pair() {
  local receipt
  receipt=$(run_trusted_executable "$pandora_bin" backup upload-pair "$archive" "$checksum") || return 1
  [[ $receipt == 'backup-pair-v1 verified' ]]
}

# 只记固定阶段名，不打印 hook 路径或参数。日志不能改变上传的退出码。
time_offsite() {
  local stage="$1" started=$SECONDS result=0; shift
  "$@" || result=$?
  printf 'backup timing: stage=%s seconds=%d rc=%d\n' "$stage" "$((SECONDS - started))" "$result" >&2
  return "$result"
}

# 异地（WebDAV 或远端 hook）：只传已加密、已校验、已封条的文件，明文 dump 从不落盘。传失败时本地这份照常留着（已封条、可恢复），
# 但本次备份记为失败（单元 failed、巡检与失败 hook 都看得见）。结果记成备份目录里两个空文件的修改时间：
# 传成 .offsite-ok，没传成 .offsite-failed（面板只能列目录，系统状态页据它们判断「配了异地却几天没传成」）
if [ "$local_only" = 0 ] && { [ -e "$webdav_config" ] || [ -n "$remote_hook" ]; }; then
  if [ "$remote_hook" != managed-pair ] && [ -e "$webdav_config" ] && ! time_offsite webdav run_trusted_executable "$pandora_bin" backup webdav-upload --webdav-config "$webdav_config" "$archive" "$checksum"; then
    touch -- "$backup_dir/.offsite-failed"
    die "offsite WebDAV upload failed; the sealed local backup $archive is kept (details: journalctl -u pandora-backup.service)"
  fi
  if [ "$remote_hook" = managed-pair ]; then
    if ! time_offsite managed-pair upload_pair; then
      touch -- "$backup_dir/.offsite-failed"
      die 'managed-pair upload failed; sealed local backup kept'
    fi
  elif [ -n "$remote_hook" ] && ! time_offsite remote-hook run_hook "$remote_hook" "$archive" "$checksum"; then
    touch -- "$backup_dir/.offsite-failed"
    die "PANDORA_BACKUP_REMOTE_HOOK failed; the sealed local backup $archive is kept"
  fi
  touch -- "$backup_dir/.offsite-ok"
fi

# 每周一份全量（后台「数据保留」里的开关，缺省关）：最新一份全量满 7 天就做（每小时都看一次，做完之后一周内都不满足，
# 不会多做；差半小时以内也算：定时器有几分钟随机延迟，免得每周往后漂一小时）；读不到开关当成关，不影响核心备份。
# 全量要读库，重新拿维护锁
weekly="$(pandora_pg psql -d "$POSTGRES_DB" -Atc "SELECT value::text FROM settings WHERE key = 'retention.backup_weekly_full'" 2>/dev/null)" || weekly=""
full_due() {
  local last_full last_stamp
  last_full="$( [ -d "$full_dir" ] && newest_archive "$full_dir" )" || last_full=""
  last_stamp="${last_full##*/pandora-postgres-}"
  [ -z "$last_full" ] || [[ "${last_stamp%.dump.age}" < "$(date -u -d '-7 days +30 minutes' +%Y%m%dT%H%M%SZ)" ]]
}
if [ "$local_only" = 0 ] && [ "$weekly" = true ]; then
  # 拿到锁后再判一次：等锁期间可能有人手动做了 --full
  if full_due && take_maintenance_lock && full_due; then
    core_archive="$archive"
    make_full
    echo "weekly full backup complete: $full_archive"
    archive="$core_archive"
  fi
elif [ "$weekly" != true ]; then
  # 开关关了：以前全量没空间留下的标记不再有意义（手动 --full 成功时也会清）
  rm -f -- "$backup_dir/.full-space-short"
fi

trap - EXIT INT TERM
echo "backup complete: $archive"
