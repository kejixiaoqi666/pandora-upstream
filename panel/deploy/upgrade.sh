#!/usr/bin/env bash
# 面板一键升级与回滚。在面板机上以 root 跑；agent 用 .agents/skills/prod-ops/deploy.sh 把它（连同 get.sh）上传到
# /var/lib/pandora-upgrade/tool/ 后经 systemd-run 起，SSH 断了也会跑完，输出在 journalctl -u <单元名>。
#
#   upgrade.sh upgrade <vX.Y.Z>   预检 → 下载并核对发布包 → 核对迁移线 → 留快照 → 加密备份（pandora-backup.service）
#                                 → 停服换程序 → migrate up → 收敛权限 → 起服务 → 观察窗口；
#                                 停服之后任何一步失败，自动回滚到刚留的快照
#   upgrade.sh rollback [快照名]   回到快照（缺省最近一个）：当前程序把迁移退回快照时的版本 → 换回快照里的文件
#                                 → 收敛权限 → 起服务 → 观察窗口
#   upgrade.sh install <vX.Y.Z>   用这一版发布包自己的 install.sh 装它（升或回都行）：预检 → 下载并核对发布包 → 核对迁移线
#                                 → 加密备份 → 库比这一版新就先用当前程序退迁移（要 PANDORA_UPGRADE_CONFIRM_DOWN=1）
#                                 → PANDORA_ASSUME_YES=1 跑包里的 install.sh。新版改了单元、nginx、geoip 时的升级，和用
#                                 install.sh 升上来之后的回滚，都走这一条。没有观察窗口、不自动回滚：装完按 prod-ops 盯着
#   upgrade.sh status             当前程序、迁移版本、安装记录、快照（能不能 rollback）与最近的历史
#
# 只动面板自己的文件：/opt/pandora/bin/pandora、/opt/pandora/pdnd-dist/、/opt/pandora/release.env，以及
# /opt/pandora/deploy/ 里已有的同名脚本（换成发布包里的版本，不新增）。不碰系统包、PostgreSQL / Redis / nginx 配置、
# systemd 单元、geoip、防火墙：面板机可能和别的业务共用，这些变了走 install.sh 并先问用户。
# 「变没变」按 install.sh 留下的安装记录 /opt/pandora/install.sha256（它最后一次装的发布包的 SHA256SUMS）判：新包里只有
# install.sh 才装的文件（INSTALL_OWNED_RE：systemd 单元、nginx 模板与渲染器、PostgreSQL 调参、logrotate、geoip、安装器）
# 与记录有一处不同，或者没有这份记录（install.sh 还没写过它的旧安装），就在改任何东西之前拒绝，列出是哪些文件，提示改用
# install.sh。手动回滚同理：快照之后用 install.sh 升过（记录变了，或快照没记、现在有记录）就拒绝，只换回程序会和新的单元、
# nginx 对不上，要回到那一版走 install（见上）。
# 为什么 install 要先退迁移：旧版程序遇到库里有它不认识的更高号迁移时，goose 的 up 什么也不做、不报错（只核对低于库里
# 最高号却没执行的），旧程序就会跑在新表结构上；它的 down 又找不到库里最高的那个迁移（version not found）。所以只能在
# 换程序之前，用认识这些迁移的当前程序退。
# 迁移清单：goose 只记号不记内容，别人的程序在库里跑过同号不同内容的迁移时，号对得上也不是同一批。upgrade、要退迁移的
# rollback 与 install 在改任何东西之前，拿要跑迁移的程序的 migrate manifest 与凭据（存档、正在跑的程序、确认变量）逐条核
# （check_line，RUNBOOK 第 23 章）；upgrade 核过后把新清单存档，迁移跑完推水位。
#
# 环境变量：
#   PANDORA_UPGRADE_TREE=<目录>      不下载，用这个已解好的发布目录（root 独占、带 SHA256SUMS）；这时版本参数可省
#   PANDORA_UPGRADE_WATCH_SECONDS    升级、回滚后的观察窗口，缺省 180；PANDORA_UPGRADE_WATCH_INTERVAL 缺省 10
#   PANDORA_UPGRADE_FORCE=1          升级前就不健康也照样升级（缺省拒绝：本来就坏着，观察窗口判断不了新版好坏）
#   PANDORA_UPGRADE_CONFIRM_DOWN=1   手动回滚需要退迁移时的确认（退迁移会丢掉新列、新表里的数据）；
#                                    升级失败时的自动回滚不需要（新版刚上线几分钟，且升级前刚做过备份）
#   PANDORA_MIGRATIONS_VERIFIED=V    库里已执行的迁移没有清单凭据时（没有存档、正在跑的程序给不出清单），运维按 RUNBOOK
#                                    第 23 章只读核对后确认；V 必须等于库里已执行的最高版本。也原样交给 install.sh
#   PANDORA_UPGRADE_SANDBOX          只给桩测试：所有路径加这个前缀、不要求 root
#
# 记录：/var/lib/pandora-upgrade/history（每次升级、回滚一行），快照 /var/lib/pandora-upgrade/snapshots/<时间>/，留最近 3 个。
# 迁移以 pandora 用户、经 /etc/pandora/deploy.env 的 PANDORA_DATABASE_MIGRATION_URL（属主角色）跑，与 install.sh 同口径。
set -Eeuo pipefail
umask 077

SB="${PANDORA_UPGRADE_SANDBOX:-}"
INSTALL_DIR="$SB/opt/pandora"
ETC_DIR="$SB/etc/pandora"
STATE_DIR="$SB/var/lib/pandora-upgrade"
SNAP_ROOT="$STATE_DIR/snapshots"
HISTORY="$STATE_DIR/history"
LOCK_DIR="$SB/run"
SERVICES=(pandora-serve pandora-worker)
READYZ=(http://127.0.0.1:9000/readyz http://127.0.0.1:9001/readyz)
# 每次都从发布包更新、回滚时一定要换回来的三样：建角色与收权限、运维进库
REQUIRED_DEPLOY_FILES=(bootstrap.sh configure-app-role.sql psql.sh)
# install.sh 的安装记录，与只有 install.sh 才装的发布包文件（SHA256SUMS 里的相对路径）
INSTALL_RECORD="$INSTALL_DIR/install.sha256"
INSTALL_OWNED_RE='^(deploy/systemd/[^/]+|geoip/[^/]+|deploy/(install\.sh|install-lib\.sh|platform\.sh|public-base-url\.sh|nginx-pandora\.conf|render-nginx\.sh|postgresql-pandora\.conf|logrotate-pandora))$'
# 迁移清单存档（install.sh 与本脚本共用，见 install-lib.sh 第 11 节）：最后一次由本机工具迁移的那一版的
# pandora migrate manifest，与水位（那时 goose_db_version 的最大 id）
MIGRATE_RECORD_DIR="$INSTALL_DIR/migrate-record"
MIGRATE_RECORD="$MIGRATE_RECORD_DIR/manifest"
MIGRATE_MARK="$MIGRATE_RECORD_DIR/goose-mark"
KEEP_SNAPSHOTS=3
WATCH_SECONDS="${PANDORA_UPGRADE_WATCH_SECONDS:-180}"
WATCH_INTERVAL="${PANDORA_UPGRADE_WATCH_INTERVAL:-10}"
HERE="$(cd "$(dirname "$0")" && pwd -P)"

log() { printf '[%s] %s\n' "$(date -u +%FT%TZ)" "$*"; }
die() { log "失败：$*" >&2; record "${ACTION:-?}" "${FROM_LABEL:--}" "${TO_LABEL:--}" "failed: $*"; exit 1; }
record() {
  [ -d "$STATE_DIR" ] || return 0
  printf '%s\t%s\t%s\t%s\t%s\n' "$(date -u +%FT%TZ)" "$1" "$2" "$3" "$4" >>"$HISTORY"
}

# KEY=VALUE 文件逐键读，不 source
env_value() {
  [ -f "$1" ] || { printf '\n'; return 0; }
  awk -F= -v k="$2" '$1 == k { sub(/^[^=]*=/, ""); sub(/\r$/, ""); v = $0 } END { print v }' "$1"
}
export_env_file() {
  local line
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    [[ "$line" =~ ^[A-Z][A-Z0-9_]*= ]] || continue
    export "${line%%=*}=${line#*=}"
  done <"$1"
}

# 以 pandora 用户跑某个 pandora 程序：清空继承的环境，只给 secrets.env 的键与迁移连接串（与 install-lib.sh 的 pandora_cli 同口径）；
# 秘密只在环境里，不进参数表
pandora_run() {
  local bin="$1"; shift
  (
    local name p="$PATH" mig="$MIGRATION_URL" secrets="$ETC_DIR/secrets.env" config="$ETC_DIR/config.yaml"
    while IFS= read -r name; do unset "$name" 2>/dev/null || true; done < <(compgen -e)
    export PATH="$p" HOME=/nonexistent LANG=C.UTF-8
    export_env_file "$secrets"
    export PANDORA_DATABASE_MIGRATION_URL="$mig"
    cd / && exec runuser -u pandora -- "$bin" --config "$config" "$@"
  )
}

# 库里的迁移版本：只读事务、10 秒超时，经 deploy/psql.sh（超级用户，口令只经环境变量）
db_query() {
  PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' PANDORA_DEPLOY_ENV="$ETC_DIR/deploy.env" \
    "$INSTALL_DIR/deploy/psql.sh" -X -qtA -c "$1"
}
db_version() {
  local v
  v="$(db_query 'SELECT COALESCE(max(version_id), 0) FROM goose_db_version WHERE is_applied')" || return 1
  [[ "$v" =~ ^[0-9]+$ ]] || return 1
  printf '%s\n' "$v"
}
db_applied_count() {
  local v
  v="$(db_query 'SELECT count(DISTINCT version_id) FROM goose_db_version WHERE is_applied AND version_id > 0')" || return 1
  [[ "$v" =~ ^[0-9]+$ ]] || return 1
  printf '%s\n' "$v"
}
# 号不大于 $1 的已执行迁移个数（install 回到旧版时，旧程序要认识的就是这些）
db_applied_count_upto() {
  local v
  [[ "$1" =~ ^[0-9]+$ ]] || return 1
  v="$(db_query "SELECT count(DISTINCT version_id) FROM goose_db_version WHERE is_applied AND version_id > 0 AND version_id <= $1")" || return 1
  [[ "$v" =~ ^[0-9]+$ ]] || return 1
  printf '%s\n' "$v"
}

# 某个程序认识的迁移：pandora migrate status 只列程序里带的迁移（库里有、程序不认识的不列）。
# 输出「最高号 已执行个数」
binary_migrations() {
  local out
  out="$(pandora_run "$1" migrate status)" || return 1
  awk 'NR > 1 && $1 ~ /^[0-9]+$/ { max = $1; if ($3 == "是") n++ } END { if (max == "") exit 1; print max, n + 0 }' <<<"$out"
}

# ---- 迁移清单核对：goose 只记版本号、不记内容，同一个号在库里可能是别人的另一份迁移（RUNBOOK 第 23 章）。
# 与 install-lib.sh 第 11 节同口径（本脚本不 source 它），改了两边一起改。
# 清单合规：非空、每行「版本 文件名 sha256」、版本等于文件名前缀且严格递增。不认识 manifest 子命令的旧程序打印帮助、退 0
manifest_ok() {
  awk '
    !/^[1-9][0-9]* [0-9]+_[A-Za-z0-9_.-]+\.sql [0-9a-f]{64}$/ { bad = 1; exit }
    { p = $2; sub(/_.*/, "", p); if (p + 0 != $1 + 0 || $1 + 0 <= last) { bad = 1; exit } last = $1 + 0 }
    END { exit (bad || NR == 0) }' "$1"
}
manifest_max() { awk 'END { print $1 + 0 }' "$1"; }
# 两份清单在 (lo, hi] 里不一致的版本，每行「版本<TAB>第一份<TAB>第二份」，摘要截到 12 位
manifest_diff() {
  awk -v lo="$3" -v hi="$4" '
    function short(s) { return s == "" ? "（没有这个版本）" : substr(s, 1, length(s) - 52) }
    { v = $1 + 0 } v <= lo || v > hi { next }
    FILENAME == ARGV[1] { a[v] = $2 " sha256:" $3; next }
    { b[v] = $2 " sha256:" $3 }
    END {
      for (v in a) if (!(v in b) || a[v] != b[v]) d[v] = 1
      for (v in b) if (!(v in a)) d[v] = 1
      for (v in d) printf "%d\t%s\t%s\n", v, short(a[v]), short(b[v])
    }' "$1" "$2" | sort -n
}
# 某个程序的迁移清单写进 $2（以 pandora 用户跑，它可能是别人换上去的程序）；给不出合规清单返回非零
binary_manifest() { pandora_run "$1" migrate manifest >"$2" 2>/dev/null && manifest_ok "$2"; }
goose_int() {
  local v
  v="$(db_query "$1")" || return 1
  [[ "$v" =~ ^[0-9]+$ ]] || return 1
  printf '%s\n' "$v"
}

# check_line <清单> <核到的号 L> <库里的版本 V> <谁的清单> <yes|no：拿正在跑的程序作凭据>
# 清单里号不大于 L 的每一条都要有凭据且相同。凭据依次是：存档（只到 min(它的最高号, 水位之后第一个被改过的号 - 1)）
# → 正在跑的程序的 migrate manifest（被核的就是正在跑的程序时不算，自己证明不了自己）→ 运维按 RUNBOOK 第 23 章
# 只读核对后设的 PANDORA_MIGRATIONS_VERIFIED=<V>。凭据在某个号上对不上就拒绝，确认变量放不过。拒绝时什么都没改
check_line() {
  local new="$1" lim="$2" db="$3" who="$4" use_cur="$5" cover=0 hi mark changed diff cur="$STATE_DIR/manifest.cur"
  if [ -f "$MIGRATE_RECORD" ]; then
    manifest_ok "$MIGRATE_RECORD" || die "迁移清单存档 $MIGRATE_RECORD 格式不对，没法核对（RUNBOOK 第 23 章）；没有改任何东西"
    mark="$(cat -- "$MIGRATE_MARK" 2>/dev/null || true)"
    [[ "$mark" =~ ^[0-9]+$ ]] || mark=0
    changed="$(goose_int "SELECT COALESCE(min(version_id), 0) FROM goose_db_version WHERE id > $mark AND version_id > 0")" \
      || die "读不出库里的迁移记录（goose_db_version）；没有改任何东西"
    hi="$(manifest_max "$MIGRATE_RECORD")"
    (( hi < lim )) || hi="$lim"
    (( changed == 0 || changed > hi )) || hi=$((changed - 1))
    diff="$(manifest_diff "$new" "$MIGRATE_RECORD" 0 "$hi")"
    [ -z "$diff" ] || refuse_line "$who" 存档清单 "$diff"
    cover="$hi"
  fi
  if (( cover < lim )) && [ "$use_cur" = yes ] && binary_manifest "$INSTALL_DIR/bin/pandora" "$cur"; then
    hi="$(manifest_max "$cur")"
    (( hi < lim )) || hi="$lim"
    if (( hi > cover )); then
      diff="$(manifest_diff "$new" "$cur" "$cover" "$hi")"
      [ -z "$diff" ] || refuse_line "$who" 正在跑的程序 "$diff"
      cover="$hi"
    fi
  fi
  (( cover < lim )) || return 0
  if [ "${PANDORA_MIGRATIONS_VERIFIED:-}" = "$db" ]; then
    log "注意：迁移 $((cover + 1))–$lim 没有清单凭据，按 PANDORA_MIGRATIONS_VERIFIED=$db 放行（运维已按 RUNBOOK 第 23 章核对）"
    return 0
  fi
  die "库里已执行到迁移 $db，$who的迁移里 $((cover + 1))–$lim 没有清单凭据（存档只证明到 $cover；正在跑的程序给不出清单，或被核的就是它自己）。goose 只看版本号：这些号若是另一份迁移，会被跳过或退错。先按 RUNBOOK 第 23 章只读核对，确认是同一批后设 PANDORA_MIGRATIONS_VERIFIED=$db 重跑${PANDORA_MIGRATIONS_VERIFIED:+（现在设的是 $PANDORA_MIGRATIONS_VERIFIED，不等于库里的 $db）}；没有改任何东西"
}
refuse_line() {
  log "库里已执行的迁移与$1不是同一批：下面这些版本号，$1的迁移与$2对不上（goose 只看号，会把库里的那一份当成$1的跳过或退掉）："
  printf '%s\n' "$3" | awk -F '\t' -v a="$1" -v k="$2" '{ printf "    %s：%s %s；%s %s\n", $1, a, $2, k, $3 }' >&2
  die "迁移清单对不上（版本 $(printf '%s\n' "$3" | cut -f1 | paste -sd ' ' -)）：先查 goose_db_version 与对方的迁移原文，由维护者决定顺延还是收编；不要手工改 goose_db_version（RUNBOOK 第 23 章）。确认变量放不过这种情况；没有改任何东西"
}
# 核对通过后把要跑迁移的那一版清单原子地存成存档并记水位；迁移（up 或 down）跑完后再推水位
save_manifest() {
  local tmp
  { install -d -m 0700 "$MIGRATE_RECORD_DIR" && chmod 0700 "$MIGRATE_RECORD_DIR"; } || return 1
  tmp="$(mktemp "$MIGRATE_RECORD_DIR/manifest.XXXXXX")" || return 1
  { cp -- "$1" "$tmp" && chmod 0600 "$tmp" && mv -f -- "$tmp" "$MIGRATE_RECORD"; } || { rm -f -- "$tmp"; return 1; }
  save_mark
}
save_mark() {
  local id tmp
  [ -f "$MIGRATE_RECORD" ] || return 0
  id="$(goose_int 'SELECT COALESCE(max(id), 0) FROM goose_db_version')" || return 1
  tmp="$(mktemp "$MIGRATE_RECORD_DIR/goose-mark.XXXXXX")" || return 1
  { printf '%s\n' "$id" >"$tmp" && chmod 0600 "$tmp" && mv -f -- "$tmp" "$MIGRATE_MARK"; } || { rm -f -- "$tmp"; return 1; }
}
MARK_WARN='注意：没记上迁移清单存档的水位（读不出 goose_db_version）；下一次升级会要求按 RUNBOOK 第 23 章核对'

readyz_code() { curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$1" 2>/dev/null || true; }
healthy_now() {
  local s u
  for s in "${SERVICES[@]}"; do systemctl is-active --quiet "$s" || return 1; done
  for u in "${READYZ[@]}"; do [ "$(readyz_code "$u")" = 200 ] || return 1; done
}
restart_count() {
  local s n t=0
  for s in "${SERVICES[@]}"; do
    n="$(systemctl show -p NRestarts --value "$s" 2>/dev/null || true)"
    [[ "$n" =~ ^[0-9]+$ ]] || n=0
    t=$((t + n))
  done
  printf '%s\n' "$t"
}
# 起服务后最多 90 秒内要健康
wait_ready() {
  local i
  for i in $(seq 1 45); do
    healthy_now && return 0
    sleep 2
  done
  return 1
}
# 观察窗口：服务被 systemd 重启过一次就算失败；readyz 或服务状态连续两次不对算失败（一次可能是瞬时的）
watch_window() {
  local base now bad=0 i checks
  (( WATCH_INTERVAL > 0 )) || WATCH_INTERVAL=1
  checks=$(( WATCH_SECONDS / WATCH_INTERVAL ))
  base="$(restart_count)"
  log "观察 ${WATCH_SECONDS} 秒（每 ${WATCH_INTERVAL} 秒查一次服务、两个 readyz 与重启次数）"
  for ((i = 1; i <= checks; i++)); do
    sleep "$WATCH_INTERVAL"
    now="$(restart_count)"
    if [ "$now" != "$base" ]; then
      log "观察窗口：服务被 systemd 重启过（NRestarts $base → $now）"
      return 1
    fi
    if healthy_now; then
      bad=0
    else
      bad=$((bad + 1))
      log "观察窗口：第 $i 次检查不健康（连续 $bad 次）"
      (( bad < 2 )) || return 1
    fi
  done
  return 0
}

stop_services() { systemctl stop "${SERVICES[@]}"; }
start_services() { systemctl start "${SERVICES[@]}"; }
grants() { PANDORA_ETC_DIR="$ETC_DIR" bash "$INSTALL_DIR/deploy/bootstrap.sh" grants; }
current_label() {
  local v
  v="$(env_value "$INSTALL_DIR/release.env" PANDORA_RELEASE_VERSION)"
  printf '%s(sha256:%s)\n' "${v:-unknown}" "$(sha256sum "$INSTALL_DIR/bin/pandora" | cut -c1-12)"
}

preflight() {
  if [ -z "$SB" ]; then [ "$(id -u)" = 0 ] || die "请用 root 跑"; fi
  local f
  for f in "$ETC_DIR/config.yaml" "$ETC_DIR/secrets.env" "$ETC_DIR/deploy.env" "$INSTALL_DIR/bin/pandora" \
    "$INSTALL_DIR/deploy/psql.sh" "$INSTALL_DIR/deploy/bootstrap.sh"; do
    [ -f "$f" ] || die "缺少 $f：这台机器不是按 install.sh 的布局装的，本脚本不管"
  done
  MIGRATION_URL="$(env_value "$ETC_DIR/deploy.env" PANDORA_DATABASE_MIGRATION_URL)"
  [ -n "$MIGRATION_URL" ] || die "$ETC_DIR/deploy.env 缺 PANDORA_DATABASE_MIGRATION_URL（迁移要以属主角色 pandora_owner 跑，见 install.sh）"
  install -d -m 0700 "$STATE_DIR" "$SNAP_ROOT"
  mkdir -p "$LOCK_DIR"
  exec 9>"$LOCK_DIR/pandora-upgrade.lock"
  flock -n 9 || die "已有一个升级或回滚在跑"
}

verify_tree() {
  local tree="$1"
  [ -f "$tree/bin/pandora" ] && [ -f "$tree/SHA256SUMS" ] && [ -d "$tree/pdnd-dist" ] \
    || die "$tree 不像发布目录（要有 bin/pandora、SHA256SUMS、pdnd-dist/）"
  if [ -z "$SB" ] && find "$tree" -xdev \( ! -user root -o -perm /022 \) -print -quit | grep -q .; then
    die "$tree 里有不归 root 或可被他人写入的文件"
  fi
  (cd "$tree" && sha256sum --quiet --strict -c SHA256SUMS) || die "$tree 的 SHA256SUMS 校验失败"
  for f in "${REQUIRED_DEPLOY_FILES[@]}"; do
    [ -f "$tree/deploy/$f" ] || die "发布包缺 deploy/$f"
  done
}

# 只有 install.sh 才装的文件里，新发布包与安装记录不同的（含只在一边有的），每行一个路径
# （SHA256SUMS 每行「摘要  路径」，路径可带 ./ 或二进制标记 *）
install_drift() {
  awk -v re="$INSTALL_OWNED_RE" '
    { p = $0; sub(/^[0-9a-f]+ [ *]/, "", p); sub(/^\.\//, "", p) }
    p !~ re { next }
    FILENAME == ARGV[1] { old[p] = $1; next }
    { if (!(p in old) || old[p] != $1) print p; delete old[p] }
    END { for (p in old) print p }
  ' "$INSTALL_RECORD" "$1/SHA256SUMS" | sort
}

# 走 install 的命令（拒绝时给出）：面板机上直接跑，或 agent 经 prod-ops 的 deploy.sh
install_hint() {
  printf '面板机上 upgrade.sh install %s，agent 用 .agents/skills/prod-ops/deploy.sh install %s（先问用户；要退迁移时另加 PANDORA_UPGRADE_CONFIRM_DOWN=1）' "$1" "$1"
}

# 新包改了 install.sh 才装的东西就停下：upgrade.sh 只换程序，单元、nginx、geoip 会和新程序对不上
require_no_install_drift() {
  local tree="$1" version="$2" drift
  [ "$(install_record_sum)" != pending ] || die "$PENDING_WHY：这次请走 install：$(install_hint "$version")。没有改任何东西"
  [ -f "$INSTALL_RECORD" ] || die "没有 install.sh 的安装记录 $INSTALL_RECORD（新版 install.sh 装完、HTTPS 边缘也好了才写；升级中途失败会删掉）：这次请走 install：$(install_hint "$version")。之后的升级 upgrade.sh 才判断得了要不要它。没有改任何东西"
  drift="$(install_drift "$tree")"
  [ -z "$drift" ] || die "这一版改了只有 install.sh 才装的东西（$(printf '%s' "$drift" | paste -sd ' ' -)），upgrade.sh 不碰它们：请走 install：$(install_hint "$version")。没有改任何东西"
}

# 安装记录的摘要；没有记录写 none，「安装中」（一行 incomplete）写 pending。快照只在 upgrade 通过上面的检查后才拍，
# 不会记 pending；rollback_to 另外先挡 pending，所以它不会等于任何快照
install_record_sum() {
  if [ ! -f "$INSTALL_RECORD" ]; then printf 'none\n'
  elif [ "$(cat -- "$INSTALL_RECORD")" = incomplete ]; then printf 'pending\n'
  else sha256sum "$INSTALL_RECORD" | cut -c1-64; fi
}
PENDING_WHY='安装记录是「安装中」：上一次 install 没完成，或回到了没有安装记录的旧版（P4 之前的 install.sh 不写记录），单元、nginx、geoip 是哪一版说不准'

# 跑目标版本的 install.sh 之前把记录原子地换成「安装中」：目标是 P4 之前的发布包时，它的 install.sh 既不作废也不写记录，
# 不先写这一行，记录会停在原来那一版，下一次 upgrade 就会漏掉单元的变化（同 install-lib.sh 的 pandora_forget_install）
mark_install_pending() {
  local tmp
  tmp="$(mktemp "$INSTALL_RECORD.XXXXXX")" || return 1
  { printf 'incomplete\n' >"$tmp" && chmod 0644 "$tmp" && mv -f -- "$tmp" "$INSTALL_RECORD"; } || { rm -f -- "$tmp"; return 1; }
}

fetch_tree() {
  local version="$1" out
  if [ -n "${PANDORA_UPGRADE_TREE:-}" ]; then
    printf '%s\n' "$PANDORA_UPGRADE_TREE"
    return 0
  fi
  [ -f "$HERE/get.sh" ] || die "$HERE 下没有 get.sh（与本脚本同一版本，一起上传）"
  out="$(PANDORA_GET_DOWNLOAD_ONLY=1 PANDORA_VERSION="$version" PANDORA_ASSUME_YES=1 bash "$HERE/get.sh" </dev/null)" \
    || die "下载 $version 失败（输出见上）"
  printf '%s\n' "$out" | tail -n 1
}

# 快照：换掉的那几样原样留一份，加升级前的迁移版本
take_snapshot() {
  local snap="$SNAP_ROOT/$1" db="$2" to="$3"
  install -d -m 0700 "$snap" "$snap/bin"
  cp -p "$INSTALL_DIR/bin/pandora" "$snap/bin/pandora"
  cp -a "$INSTALL_DIR/pdnd-dist" "$snap/pdnd-dist"
  cp -a "$INSTALL_DIR/deploy" "$snap/deploy"
  [ ! -f "$INSTALL_DIR/release.env" ] || cp -p "$INSTALL_DIR/release.env" "$snap/release.env"
  {
    printf 'FROM=%s\n' "$FROM_LABEL"
    printf 'TO=%s\n' "$to"
    printf 'DB_VERSION=%s\n' "$db"
    printf 'INSTALL_RECORD=%s\n' "$(install_record_sum)"
  } >"$snap/snapshot.env"
  printf '%s\n' "$snap"
}

prune_snapshots() {
  local old
  while IFS= read -r old; do
    rm -rf -- "${SNAP_ROOT:?}/$old"
  done < <(ls -1 "$SNAP_ROOT" | sort -r | tail -n +$((KEEP_SNAPSHOTS + 1)))
}

# 换程序与面板自己的文件。函数在 || 里调用时 set -e 不生效，每步自己判
install_tree() {
  local tree="$1" f name
  install -m 0755 "$tree/bin/pandora" "$INSTALL_DIR/bin/pandora.new" || return 1
  mv -f -- "$INSTALL_DIR/bin/pandora.new" "$INSTALL_DIR/bin/pandora" || return 1
  rm -rf -- "$INSTALL_DIR/pdnd-dist.new"
  cp -a "$tree/pdnd-dist" "$INSTALL_DIR/pdnd-dist.new" || return 1
  replace_dir "$INSTALL_DIR/pdnd-dist.new" "$INSTALL_DIR/pdnd-dist" || return 1
  tighten_dist || return 1
  for f in "$INSTALL_DIR"/deploy/*; do
    name="${f##*/}"
    [ -f "$f" ] && [ -f "$tree/deploy/$name" ] || continue
    install -m "$(stat -c %a -- "$f")" "$tree/deploy/$name" "$f" || return 1
  done
  for name in "${REQUIRED_DEPLOY_FILES[@]}"; do
    [ -f "$INSTALL_DIR/deploy/$name" ] || install -m 0755 "$tree/deploy/$name" "$INSTALL_DIR/deploy/$name" || return 1
  done
  [ ! -f "$tree/deploy/release-artifact.env" ] || install -m 0644 "$tree/deploy/release-artifact.env" "$INSTALL_DIR/release.env" || return 1
}

# pdnd-dist 只是给节点下载的文件，面板不在本机执行：目录 root 0755、文件 root 0644，别人改不了节点升级包。
# 换上新版与回滚换回快照都过这一步，旧安装留下的宽权限（777 之类）随之收回
tighten_dist() {
  local d="$INSTALL_DIR/pdnd-dist"
  chmod 0755 "$d" || return 1
  find "$d" -mindepth 1 -maxdepth 1 -type f -exec chmod 0644 {} + || return 1
  [ -n "$SB" ] || chown -R root:root "$d" || return 1
}

# 目录整体替换：新的先就位再删旧的，中途失败旧的还在
replace_dir() {
  local new="$1" dst="$2"
  rm -rf -- "$dst.old"
  if [ -e "$dst" ]; then mv -- "$dst" "$dst.old" || return 1; fi
  mv -- "$new" "$dst" || { [ ! -e "$dst.old" ] || mv -- "$dst.old" "$dst"; return 1; }
  rm -rf -- "$dst.old"
}

restore_snapshot() {
  local snap="$1" f
  install -m 0755 "$snap/bin/pandora" "$INSTALL_DIR/bin/pandora.new" || return 1
  mv -f -- "$INSTALL_DIR/bin/pandora.new" "$INSTALL_DIR/bin/pandora" || return 1
  rm -rf -- "$INSTALL_DIR/pdnd-dist.new"
  cp -a "$snap/pdnd-dist" "$INSTALL_DIR/pdnd-dist.new" || return 1
  replace_dir "$INSTALL_DIR/pdnd-dist.new" "$INSTALL_DIR/pdnd-dist" || return 1
  tighten_dist || return 1
  for f in "$snap"/deploy/*; do
    [ -f "$f" ] || continue
    cp -p "$f" "$INSTALL_DIR/deploy/${f##*/}" || return 1
  done
  if [ -f "$snap/release.env" ]; then cp -p "$snap/release.env" "$INSTALL_DIR/release.env" || return 1; fi
}

# 回到快照。mode=auto 是升级失败时的自动回滚；manual 时退迁移要 PANDORA_UPGRADE_CONFIRM_DOWN=1
rollback_to() {
  local snap="$1" mode="$2" target db cur_max i rec from
  target="$(env_value "$snap/snapshot.env" DB_VERSION)"
  [[ "$target" =~ ^[0-9]+$ ]] || die "快照 $snap 缺 DB_VERSION"
  # 没记 INSTALL_RECORD 的旧格式快照按 none 比：快照之后才有了记录，说明 install.sh 升过
  rec="$(env_value "$snap/snapshot.env" INSTALL_RECORD)"
  from="$(env_value "$snap/snapshot.env" FROM)"
  [ "$(install_record_sum)" != pending ] \
    || die "$PENDING_WHY，只换回程序可能和它们对不上。要回到那一版（${from%%(*}）走 install：$(install_hint "${from%%(*}")。什么都没改"
  if [ "${rec:-none}" != "$(install_record_sum)" ]; then
    die "快照 ${snap##*/} 之后用 install.sh 升过（systemd 单元、nginx 等跟着换了），只换回程序会和它们对不上。要回到那一版（${from%%(*}）走 install：$(install_hint "${from%%(*}")。什么都没改"
  fi
  db="$(db_version)" || die "读不出库里的迁移版本（数据库连不上？）；什么都没改"
  if (( db > target )) && [ "$mode" != auto ] && [ "${PANDORA_UPGRADE_CONFIRM_DOWN:-}" != 1 ]; then
    die "回到快照要把迁移从 $db 退到 $target，会丢掉这些迁移加的列和表里的数据。确认后加 PANDORA_UPGRADE_CONFIRM_DOWN=1 重跑；什么都没改"
  fi
  if (( db > target )) && [ "$mode" != auto ]; then
    # 退迁移跑的是当前程序的 Down：它的清单要与库里已执行的对上（自动回滚不再核：升级前刚核过、刚存的档）
    binary_manifest "$INSTALL_DIR/bin/pandora" "$STATE_DIR/manifest.down" \
      || die "当前程序给不出迁移清单（pandora migrate manifest），没法确认它要退的迁移与库里的是同一批（RUNBOOK 第 23 章）。什么都没改"
    check_line "$STATE_DIR/manifest.down" "$db" "$db" 当前程序 no
  fi
  log "回滚到快照 ${snap##*/}（$(env_value "$snap/snapshot.env" FROM)，迁移 $target）"
  stop_services || die "停服务失败"
  if (( db > target )); then
    # 退迁移要用认识这些迁移的程序，也就是现在装着的这个
    read -r cur_max _ < <(binary_migrations "$INSTALL_DIR/bin/pandora") \
      || die "当前程序读不出迁移状态；服务已停，迁移停在 $db"
    (( cur_max >= db )) || die "当前程序只认识到迁移 $cur_max，库里是 $db，没法自动退；服务已停。要用户决定是否恢复升级前的备份"
    for ((i = 0; i < 500 && db > target; i++)); do
      log "migrate down（$db）"
      pandora_run "$INSTALL_DIR/bin/pandora" migrate down \
        || die "migrate down 在 $db 失败；服务已停。要用户决定：修好后重跑 rollback，或恢复升级前的备份（RUNBOOK 第 9 章）"
      db="$(db_version)" || die "读不出迁移版本；服务已停"
    done
    save_mark || log "$MARK_WARN"
    (( db == target )) || die "迁移退到了 $db，没到 $target；服务已停"
  fi
  restore_snapshot "$snap" || die "换回快照里的文件失败；服务已停"
  grants || die "收敛运行角色权限失败；服务已停"
  start_services || die "起服务失败（journalctl -u pandora-serve -n 50）"
  wait_ready || die "回滚后 90 秒内没有健康（journalctl -u pandora-serve -n 50）"
  watch_window || die "回滚后观察窗口里不健康"
  log "回滚完成：$(current_label)，迁移 $(db_version || echo '?')"
}

cmd_upgrade() {
  local version="${1:-}" tree new_max new_applied db applied snap ts rc
  ACTION=upgrade
  [ -n "$version" ] || [ -n "${PANDORA_UPGRADE_TREE:-}" ] || die "用法：upgrade.sh upgrade <vX.Y.Z>"
  TO_LABEL="${version:-$PANDORA_UPGRADE_TREE}"
  preflight
  FROM_LABEL="$(current_label)"
  if ! healthy_now && [ "${PANDORA_UPGRADE_FORCE:-}" != 1 ]; then
    die "升级前就不健康（服务没在跑或 readyz 不是 200），观察窗口没法判断新版好坏；先查清楚，确要升级加 PANDORA_UPGRADE_FORCE=1"
  fi
  tree="$(fetch_tree "$version")"
  verify_tree "$tree"
  require_no_install_drift "$tree" "${version:-<版本>}"
  TO_LABEL="$(env_value "$tree/deploy/release-artifact.env" PANDORA_RELEASE_VERSION)"
  TO_LABEL="${TO_LABEL:-$version}(sha256:$(sha256sum "$tree/bin/pandora" | cut -c1-12))"

  # 迁移线：库里执行过的每个版本，新程序都得认识；新程序的最高号不能比库低（那是降级，走 rollback）
  db="$(db_version)" || die "读不出库里的迁移版本（数据库连不上？）"
  applied="$(db_applied_count)" || die "读不出库里执行过的迁移个数"
  read -r new_max new_applied < <(binary_migrations "$tree/bin/pandora") || die "新程序读不出迁移状态"
  (( new_max >= db )) || die "新程序的迁移只到 $new_max，库里已是 $db：这是降级，或者不是同一条代码线。没有改任何东西"
  (( new_applied == applied )) \
    || die "库里执行过 $applied 个迁移，新程序只认识其中 $new_applied 个：库与这个版本不是同一条迁移线。没有改任何东西"
  # 号对上了还要内容对上：库里已执行的每个号，新程序里都是同一份迁移
  binary_manifest "$tree/bin/pandora" "$STATE_DIR/manifest.new" \
    || die "这一版程序给不出迁移清单（pandora migrate manifest；P4b 之前的版本或不是本项目构建的），upgrade 不装它。没有改任何东西"
  check_line "$STATE_DIR/manifest.new" "$db" "$db" 这一版 yes
  save_manifest "$STATE_DIR/manifest.new" || die "写不了迁移清单存档 $MIGRATE_RECORD；没有改程序"
  log "升级 $FROM_LABEL → $TO_LABEL；迁移 $db → $new_max"

  ts="$(date -u +%Y%m%dT%H%M%SZ)"
  snap="$(take_snapshot "$ts" "$db" "$TO_LABEL")"
  log "快照：$snap"

  log "加密备份（pandora-backup.service，含配置了的异地上传）"
  systemctl start pandora-backup.service || die "备份失败（journalctl -u pandora-backup -n 50）；没有改程序"
  [ "$(systemctl show -p Result --value pandora-backup.service 2>/dev/null)" = success ] \
    || die "备份单元结果不是 success（journalctl -u pandora-backup -n 50）；没有改程序"

  # 从这里起改了东西：失败就自动回滚
  rc=0
  log "停服务、换程序"
  stop_services || rc=1
  [ "$rc" != 0 ] || install_tree "$tree" || rc=2
  if [ "$rc" = 0 ]; then
    log "migrate up"
    pandora_run "$INSTALL_DIR/bin/pandora" migrate up || rc=3
    save_mark || log "$MARK_WARN"
  fi
  if [ "$rc" = 0 ]; then grants || rc=4; fi
  if [ "$rc" = 0 ]; then start_services || rc=5; fi
  if [ "$rc" = 0 ]; then wait_ready || rc=6; fi
  if [ "$rc" = 0 ]; then watch_window || rc=7; fi
  if [ "$rc" = 0 ]; then
    record upgrade "$FROM_LABEL" "$TO_LABEL" ok
    prune_snapshots
    log "升级完成：$TO_LABEL，迁移 $(db_version || echo '?')"
    return 0
  fi
  local why=(? 停服务失败 换程序失败 迁移失败 收敛权限失败 起服务失败 起服务后90秒内不健康 观察窗口里不健康)
  log "升级失败（${why[$rc]}），自动回滚"
  record upgrade "$FROM_LABEL" "$TO_LABEL" "failed: ${why[$rc]}; auto rollback"
  ACTION=auto-rollback
  rollback_to "$snap" auto
  record auto-rollback "$TO_LABEL" "$FROM_LABEL" ok
  log "已回滚到升级前（$FROM_LABEL）；升级记为失败"
  exit 2
}

cmd_rollback() {
  local name="${1:-}" snap
  ACTION=rollback
  preflight
  FROM_LABEL="$(current_label)"
  if [ -z "$name" ]; then name="$(ls -1 "$SNAP_ROOT" | sort -r | head -n 1)"; fi
  [ -n "$name" ] && [ -f "$SNAP_ROOT/$name/snapshot.env" ] || die "没有快照 ${name:-（一个都没有）}"
  snap="$SNAP_ROOT/$name"
  TO_LABEL="$(env_value "$snap/snapshot.env" FROM)"
  rollback_to "$snap" manual
  record rollback "$FROM_LABEL" "$TO_LABEL" ok
}

# 用发布包自己的 install.sh 装这一版：install.sh 升上来之后的回滚（旧版），或改了单元、nginx、geoip 的新版
cmd_install() {
  local version="${1:-}" tree db new_max new_applied known cur_max cur_ver i rc=0
  ACTION=install
  [ -n "$version" ] || [ -n "${PANDORA_UPGRADE_TREE:-}" ] || die "用法：upgrade.sh install <vX.Y.Z>"
  TO_LABEL="${version:-$PANDORA_UPGRADE_TREE}"
  preflight
  FROM_LABEL="$(current_label)"
  tree="$(fetch_tree "$version")"
  verify_tree "$tree"
  [ -f "$tree/deploy/install.sh" ] || die "发布包缺 deploy/install.sh"
  TO_LABEL="$(env_value "$tree/deploy/release-artifact.env" PANDORA_RELEASE_VERSION)"
  TO_LABEL="${TO_LABEL:-$version}(sha256:$(sha256sum "$tree/bin/pandora" | cut -c1-12))"

  # 迁移线：库里号不大于这一版最高号的已执行迁移，这一版程序都得认识；比它高的要先退掉（见头注释）
  db="$(db_version)" || die "读不出库里的迁移版本（数据库连不上？）"
  read -r new_max new_applied < <(binary_migrations "$tree/bin/pandora") || die "这一版程序读不出迁移状态"
  known="$(db_applied_count_upto "$new_max")" || die "读不出库里执行过的迁移个数"
  (( new_applied == known )) \
    || die "库里号不大于 $new_max 的迁移执行过 $known 个，这一版程序只认识其中 $new_applied 个：不是同一条迁移线。没有改任何东西"
  if (( db > new_max )); then
    [ "${PANDORA_UPGRADE_CONFIRM_DOWN:-}" = 1 ] \
      || die "这一版的迁移只到 $new_max，库里是 $db：要先把迁移退到 $new_max，会丢掉这些迁移加的列和表里的数据。确认后加 PANDORA_UPGRADE_CONFIRM_DOWN=1 重跑；没有改任何东西"
    read -r cur_max _ < <(binary_migrations "$INSTALL_DIR/bin/pandora") || die "当前程序读不出迁移状态；没有改任何东西"
    cur_ver="$(env_value "$INSTALL_DIR/release.env" PANDORA_RELEASE_VERSION)"
    (( cur_max >= db )) || die "当前程序只认识到迁移 $cur_max，库里是 $db，没法退；没有改任何东西。要用户决定是否恢复备份"
    # 退迁移跑的是当前程序的 Down：它的清单要与库里已执行的对上
    binary_manifest "$INSTALL_DIR/bin/pandora" "$STATE_DIR/manifest.down" \
      || die "当前程序给不出迁移清单（pandora migrate manifest），没法确认它要退的迁移与库里的是同一批（RUNBOOK 第 23 章）；没有改任何东西"
    check_line "$STATE_DIR/manifest.down" "$db" "$db" 当前程序 no
  fi
  # 这一版的迁移里号不大于 min(库, 这一版最高号) 的，要与库里已执行的是同一批。P4b 之前的发布包给不出清单：要确认变量
  if binary_manifest "$tree/bin/pandora" "$STATE_DIR/manifest.new"; then
    check_line "$STATE_DIR/manifest.new" "$(( db < new_max ? db : new_max ))" "$db" 这一版 yes
  elif [ "${PANDORA_MIGRATIONS_VERIFIED:-}" = "$db" ]; then
    log "注意：这一版程序给不出迁移清单（P4b 之前的版本），按 PANDORA_MIGRATIONS_VERIFIED=$db 放行（运维已按 RUNBOOK 第 23 章核对）"
  else
    die "这一版程序给不出迁移清单（P4b 之前的版本或不是本项目构建的），没法核对它与库里已执行的迁移是同一批。按 RUNBOOK 第 23 章核对后设 PANDORA_MIGRATIONS_VERIFIED=$db 重跑${PANDORA_MIGRATIONS_VERIFIED:+（现在设的是 $PANDORA_MIGRATIONS_VERIFIED，不等于库里的 $db）}；没有改任何东西"
  fi
  log "走 install：$FROM_LABEL → $TO_LABEL；库里迁移 $db，这一版最高 $new_max"

  log "加密备份（pandora-backup.service，含配置了的异地上传）"
  systemctl start pandora-backup.service || die "备份失败（journalctl -u pandora-backup -n 50）；没有改任何东西"
  [ "$(systemctl show -p Result --value pandora-backup.service 2>/dev/null)" = success ] \
    || die "备份单元结果不是 success（journalctl -u pandora-backup -n 50）；没有改任何东西"

  if (( db > new_max )); then
    log "停服务，用当前程序把迁移从 $db 退到 $new_max"
    stop_services || die "停服务失败"
    for ((i = 0; i < 500 && db > new_max; i++)); do
      log "migrate down（$db）"
      pandora_run "$INSTALL_DIR/bin/pandora" migrate down \
        || die "migrate down 在 $db 失败；服务已停、程序没换。要用户决定：修好后重跑 install，或恢复刚做的备份（RUNBOOK 第 9 章）；想回到原来的版本，用 install 当前版本：$(install_hint "${cur_ver:-<当前版本>}")"
      db="$(db_version)" || die "读不出迁移版本；服务已停、程序没换"
    done
    save_mark || log "$MARK_WARN"
    (( db <= new_max )) || die "迁移退到了 $db，没到 $new_max；服务已停、程序没换"
  fi

  log "跑这一版的 install.sh（没有观察窗口、不自动回滚）"
  mark_install_pending || die "作废不了旧的安装记录 $INSTALL_RECORD；还没跑 install.sh"
  PANDORA_ASSUME_YES=1 bash "$tree/deploy/install.sh" </dev/null || rc=$?
  [ "$rc" = 0 ] || die "install.sh 退出码 $rc（输出见上）。它自己的提示照做后重跑 install；升级前的备份见上"
  if ! cmp -s "$INSTALL_RECORD" "$tree/SHA256SUMS"; then
    log "注意：install.sh 没写这一版的安装记录（P4 之前的版本不写；或 HTTPS 边缘没配好，见上），记录留在「安装中」，下一次升级仍要走 install"
  fi
  record install "$FROM_LABEL" "$TO_LABEL" ok
  log "install 完成：$(current_label)，迁移 $(db_version || echo '?')。没有观察窗口：按 prod-ops「发布后盯 30 分钟」盯着"
}

cmd_status() {
  local s rec
  MIGRATION_URL=""
  printf '程序：%s\n' "$(current_label)"
  printf '迁移：%s\n' "$(db_version || echo '读不出')"
  for s in "${SERVICES[@]}"; do printf '%s：%s\n' "$s" "$(systemctl is-active "$s" 2>/dev/null || true)"; done
  if [ "$(install_record_sum)" = pending ]; then
    printf '安装记录：安装中（上一次 install 没完成，或回到了没有安装记录的旧版；下一次升级要走 install）\n'
  elif [ -f "$INSTALL_RECORD" ]; then
    printf '安装记录：有（sha256:%s）\n' "$(install_record_sum | cut -c1-12)"
  else
    printf '安装记录：没有（下一次升级要走 install）\n'
  fi
  if [ -f "$MIGRATE_RECORD" ]; then
    printf '迁移清单存档：有（到迁移 %s，水位 id %s）\n' "$(manifest_max "$MIGRATE_RECORD")" "$(cat -- "$MIGRATE_MARK" 2>/dev/null || echo '?')"
  else
    printf '迁移清单存档：没有（下一次迁移前问正在跑的程序要清单，给不出就要按 RUNBOOK 第 23 章确认）\n'
  fi
  printf '快照：\n'
  if [ -d "$SNAP_ROOT" ]; then
    for s in $(ls -1 "$SNAP_ROOT" | sort -r); do
      rec="$(env_value "$SNAP_ROOT/$s/snapshot.env" INSTALL_RECORD)"
      if [ "$(install_record_sum)" = pending ]; then rec='安装记录是「安装中」，回去要走 install'
      elif [ "${rec:-none}" = "$(install_record_sum)" ]; then rec='能 rollback'
      else rec='之后用 install.sh 升过，回去要走 install'; fi
      printf '  %s  %s  迁移 %s  %s\n' "$s" "$(env_value "$SNAP_ROOT/$s/snapshot.env" FROM)" "$(env_value "$SNAP_ROOT/$s/snapshot.env" DB_VERSION)" "$rec"
    done
  fi
  printf '最近的历史：\n'
  [ ! -f "$HISTORY" ] || tail -n 10 "$HISTORY" | sed 's/^/  /'
}

case "${1:-}" in
  upgrade) shift; cmd_upgrade "$@" ;;
  rollback) shift; cmd_rollback "$@" ;;
  install) shift; cmd_install "$@" ;;
  status) cmd_status ;;
  *) echo "用法：upgrade.sh upgrade <vX.Y.Z> | rollback [快照名] | install <vX.Y.Z> | status（见脚本头注释）" >&2; exit 64 ;;
esac
