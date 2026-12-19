#!/usr/bin/env bash
# 面板一键升级与回滚。在面板机上以 root 跑；agent 用 .agents/skills/prod-ops/deploy.sh 把它（连同 get.sh）上传到
# /var/lib/pandora-upgrade/tool/ 后经 systemd-run 起，SSH 断了也会跑完，输出在 journalctl -u <单元名>。
#
#   upgrade.sh upgrade <vX.Y.Z>   预检 → 下载并核对发布包 → 核对迁移线 → 留快照 → 本地加密备份（backup-postgres.sh --local-only）
#                                 → 停服换程序 → migrate up → 收敛权限 → 起服务 → 就绪后两次启动检查（约 30 秒）即完成；
#                                 停服之后任何一步失败、两次检查里不健康或被重启过，自动回滚到
#                                 刚留的快照。自动回滚退迁移被 Down 守卫拦住时不留着停服：当前程序重新迁满、起服务，退出码 3
#   upgrade.sh rollback [快照名]   回到快照（缺省最近一个）：当前程序把迁移退回快照时的版本 → 换回快照里的文件
#                                 → 收敛权限 → 起服务 → 启动检查。当前这一版的 release.env 里 PANDORA_ROLLBACK_SWAP_FROM
#                                 等于快照那一版、库停在这一版的最高号时，不退迁移、只换程序（发版时 CI 验证过旧程序跑得了
#                                 这个表结构，RUNBOOK 第 10 章），也不要 PANDORA_UPGRADE_CONFIRM_DOWN；升级失败的自动回滚同样。
#                                 手动回滚带 PANDORA_UPGRADE_CONFIRM_DOWN=1 时照旧连迁移一起退
#   upgrade.sh install <vX.Y.Z>   用这一版发布包自己的 install.sh 装它（升或回都行）：预检（含 80/443 归谁，见下面的
#                                 PANDORA_SKIP_NGINX）→ 下载并核对发布包 → 核对迁移线
#                                 → 下载并核对现在装着的那一版的包（出事回滚用，拿不到就不装）
#                                 → 本地加密备份 → 库比这一版新就先用当前程序退迁移（要 PANDORA_UPGRADE_CONFIRM_DOWN=1）
#                                 → PANDORA_ASSUME_YES=1 跑包里的 install.sh → 等就绪 → 两次启动检查。新版改了单元、
#                                 nginx、geoip 时的升级，和用 install.sh 升上来之后的回滚，都走这一条。install.sh 失败、
#                                 装完不健康：自动回到装之前的那一版（必要时用现在装着的程序退迁移，再跑那一版的 install.sh），
#                                 退不动迁移时把现在装着的程序重新迁满、起服务，退出码 3
#   upgrade.sh status             当前程序、迁移版本、安装记录、快照（能不能 rollback）、冻结、续做记录、最近一次结果与历史
#   upgrade.sh resume             做完上一次中断的变更（pandora-upgrade-resume.service 调）
#   upgrade.sh monitor <id>       只给撤掉之前起的后台检测定时器：停掉自己、删掉旧记录，别的什么都不动（见 retire_monitor）
#
# 冻结、结果与续做（RUNBOOK 第 10 章「冻结、暂停与放行」）：新版就绪过之后自动回滚绝不退迁移；回滚、回滚失败都冻结
# （/var/lib/pandora-upgrade/freeze），之后升级、install 新版本退出码 11；每次结束写 result；停服前写 journal。
# 退出码另有 11：冻结中，什么都没动。升级后的程序自动判断（报错、节点在线、业务探测、后台严重故障检测、暂停）
# 2026-12-19 撤掉（xiaobai 授权的发版流水线合并）：新版起不来或反复崩溃就换回上一版，之后出问题由人换回
#
# 生产同一时间只做一件变更：upgrade、rollback、install 拿到锁 /run/pandora-upgrade.lock 之后，看变更标记
# /var/lib/pandora-upgrade/change-in-progress（KEY=VALUE：kind=panel|node-wave、version、started、until、thread）：
# 节点的一步正在下发（node-wave）时原地等它放掉，最多 5 分钟（PANDORA_UPGRADE_NODE_WAIT）；还没放、或是别的变更没到期就不动，
# 最后一行「结论：忙」、退出码 4，过 20 分钟再试；锁被占着同样是忙；上一次变更的续做记录还在（没做完）也是忙，并拉起续做单元。
# 自己开始时写 kind=panel 的标记，结束（不管成败）删掉。节点那一半在 .agents/skills/prod-ops/node-round.sh。
# 节点轮次进行中（/var/lib/pandora-node-round/round.env 在）时不换 pdnd-dist：换上的新包收进轮次目录的
# pending-dist/，收轮时由 node-round.sh 换上（hold_dist）。
#
# 只动面板自己的文件：/opt/pandora/bin/pandora、/opt/pandora/pdnd-dist/、/opt/pandora/release.env，以及
# /opt/pandora/deploy/ 里已有的同名脚本（换成发布包里的版本，只新增 ADDED_DEPLOY_FILES 那几个）。不碰系统包、PostgreSQL / Redis / nginx 配置、
# systemd 单元、geoip、防火墙：面板机可能和别的业务共用，这些变了走 install.sh（和 upgrade 一样照常升级、出事自动回滚，不另外问用户；
# 什么时候要问见 release skill「谁来点头」）。
# 「变没变」按 install.sh 留下的安装记录 /opt/pandora/install.sha256（它最后一次装的发布包的 SHA256SUMS）判：新包里只有
# install.sh 才装的文件（INSTALL_OWNED_RE：systemd 单元、nginx 模板与渲染器、PostgreSQL 调参、logrotate、geoip、安装器）
# 与记录有一处不同，或者没有这份记录（install.sh 还没写过它的旧安装），就在改任何东西之前拒绝，列出是哪些文件，提示改用
# install.sh。手动回滚同理：快照之后用 install.sh 升过（记录变了，或快照没记、现在有记录）就拒绝，只换回程序会和新的单元、
# nginx 对不上，要回到那一版走 install（见上）。
# 为什么 install 要先退迁移：旧版程序遇到库里有它不认识的更高号迁移时，goose 的 up 什么也不做、不报错（只核对低于库里
# 最高号却没执行的），旧程序就会跑在新表结构上；它的 down 又找不到库里最高的那个迁移（version not found）。所以只能在
# 换程序之前，用认识这些迁移的当前程序退。
# 迁移对账：goose 只记号不记内容，别人的程序在库里跑过同号不同内容的迁移时，号对得上也不是同一批。pandora migrate up / down
# 每次执行都把执行的迁移记进库里的账表、执行前先对账，对不上什么都不执行（RUNBOOK 第 23 章）。本脚本在停服之前先用
# pandora migrate verify 问一次，拒绝时服务还在跑：upgrade 问新程序；要退迁移的 rollback 与 install 问当前程序（它来退），
# 再问要换上的程序（--upto 它的最高号，P4b 之前的程序答不了，要确认变量）；手动 rollback 不退迁移也问快照里的程序。
# 结论只从 verify 的 stdout 最后一行 verify-result 读，退出码 3、4 一律拒绝。
#
# 环境变量：
#   PANDORA_UPGRADE_TREE=<目录>      不下载，用这个已解好的发布目录（root 独占、带 SHA256SUMS）；这时版本参数可省
#   PANDORA_UPGRADE_PREV_TREE=<目录> 只对 install：不下载现在装着的那一版，用这个已解好的发布目录当回滚包（程序要与装着的相同）
#   PANDORA_UPGRADE_NO_ROLLBACK=1    只对 install：不准备回滚包、出事不自动回滚。只给装着的不是发过的 Release 的旧装法机器
#                                    第一次 install（RUNBOOK 第 21 章，照那一节手动回）
#   PANDORA_UPGRADE_WATCH_SECONDS    升级、回滚就绪后的启动检查，缺省 30；PANDORA_UPGRADE_WATCH_INTERVAL 缺省 15（两次）
#   PANDORA_CHANGE_THREAD            写进变更标记的线程（deploy.sh 填运维线程的 id）
#
# 退出码：0 成功；2 出事、已自动回滚；3 回滚要退迁移，或自动回滚退不动迁移（服务在跑），交运维；
# 4 忙（别的变更在进行，什么都没动）；其余失败。
# 最后一行日志是「结论：成功|已自动回滚|交运维|忙|计划变了|失败」，deploy.sh 读它
#   PANDORA_UPGRADE_FORCE=1          升级前就不健康也照样升级（缺省拒绝：本来就坏着，启动检查判断不了新版好坏）
#   PANDORA_UPGRADE_CONFIRM_DOWN=1   手动回滚需要退迁移时的确认（退迁移会丢掉新列、新表里的数据）；
#                                    升级失败时的自动回滚不需要（新版刚上线几分钟，且升级前刚做过备份）
#   PANDORA_MIGRATIONS_VERIFIED=V    库里有没有账的已执行迁移时（P4b 之前的程序或别人的程序执行的），运维按 RUNBOOK
#                                    第 23 章只读核对后确认；V 必须等于库里已执行的最高版本。交给 pandora migrate 与 install.sh
#   PANDORA_SKIP_NGINX=1|0           只对 install：这台的 80/443 归不归面板的 nginx。1 = 归别的反向代理（install.sh 不装 nginx
#                                    包、不碰 nginx 配置与证书），0 = install.sh 装并配置 nginx。不设就读 deploy.env 里的同名键
#                                    （install.sh 带过一次就记在那里）；定了的值交给这一版的 install.sh。主机上没有 nginx 命令、
#                                    两处都没定时，install 在改任何东西之前拒绝（不然 install.sh 会 apt-get install nginx）
#   PANDORA_UPGRADE_NODE_WAIT=秒     节点的一步正在下发（变更标记 kind=node-wave）时原地等它放掉的上限，缺省 300；等不到才忙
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
# 后来才加进发布包的主机脚本：上面「只换已有的同名脚本」不会新增它们，装着的没有就从发布包装上；
# 发布包里没有（回到加它之前的版本）就跳过，回滚也不删（旧版的脚本不调它）
ADDED_DEPLOY_FILES=(error-groups.sh node-round.sh node-round.src)
# install.sh 的安装记录，与只有 install.sh 才装的发布包文件（SHA256SUMS 里的相对路径）
INSTALL_RECORD="$INSTALL_DIR/install.sha256"
INSTALL_OWNED_RE='^(deploy/systemd/[^/]+|geoip/[^/]+|deploy/(install\.sh|install-lib\.sh|platform\.sh|public-base-url\.sh|nginx-pandora\.conf|render-nginx\.sh|postgresql-pandora\.conf|logrotate-pandora))$'
KEEP_SNAPSHOTS=3
# 就绪后的启动检查：缺省每 15 秒一次、两次，约 30 秒就结束这次变更（用户 12-13 定，不再同步守 30 分钟）
WATCH_SECONDS="${PANDORA_UPGRADE_WATCH_SECONDS:-30}"
WATCH_INTERVAL="${PANDORA_UPGRADE_WATCH_INTERVAL:-15}"
MARKER="$STATE_DIR/change-in-progress"
ROUND_DIR="$SB/var/lib/pandora-node-round"
HERE="$(cd "$(dirname "$0")" && pwd -P)"
# 面板机上留给别的程序读的状态（都是 KEY=VALUE、0644，巡检账号读得到；见头注释「冻结、结果与续做」）
FREEZE="$STATE_DIR/freeze"
RESULT="$STATE_DIR/result"
JOURNAL="$STATE_DIR/journal"
# 撤掉之前的后台严重故障检测留下的记录与定时器（retire_monitor 清掉，第三段删）
MONITOR="$STATE_DIR/monitor.env"
MONITOR_STATE="$STATE_DIR/monitor-state"
MONITOR_ERRORS="$STATE_DIR/monitor-errors"
MONITOR_UNIT=pandora-upgrade-monitor
# 回执（panel-receipt-access.sh install 装的）：签名脚本 sign 与管理脚本 manage，升级成功后换成发布包里的版本
RECEIPT_HOME="$SB/var/lib/pandora-receipt"

log() { printf '[%s] %s\n' "$(date -u +%FT%TZ)" "$*"; }
# 失败退出。改动做到一半（有续做记录）时：服务已停或程序与库对不上，冻结并告警（rollback-failed），续做单元接着做
die() {
  log "失败：$*" >&2
  record "${ACTION:-?}" "${FROM_LABEL:--}" "${TO_LABEL:--}" "failed: $*"
  # 没写续做记录之前（预检、核对、下载、备份）什么都没改：结果是 refused，不打失败标签
  if [ -f "$JOURNAL" ] && [ -n "${MY_JOURNAL:-}" ]; then
    # 冻结的是出事的那一版：手动回滚是要回滚掉的那一版（FROM），其余是要升上去的那一版（TO）
    local bad="${TO_LABEL:-}"
    [ "${ACTION0:-}" != rollback ] || bad="${FROM_LABEL:-}"
    freeze_set rollback-failed "$(label_version "$bad")" "$*（变更没做完，续做单元会接着做）"
    result_write failed "$*"
  else
    result_write refused "$*"
  fi
  log "结论：失败"; exit 1
}
record() {
  [ -d "$STATE_DIR" ] || return 0
  printf '%s\t%s\t%s\t%s\t%s\n' "$(date -u +%FT%TZ)" "$1" "$2" "$3" "$4" >>"$HISTORY"
}

# ---- 冻结、结果与续做（头注释「冻结、结果与续做」）
UNIT_NAME="${PANDORA_UPGRADE_UNIT:-manual-$(date -u +%Y%m%dT%H%M%SZ)}"
# 标签「v1.2.3(sha256:…)」里的版本
label_version() { printf '%s' "${1%%(*}"; }
# 一行、去掉制表符与换行、至多 300 字符：写进 KEY=VALUE 文件与心跳
one_line() { printf '%s' "$*" | tr '\n\t=' '   ' | cut -c1-300; }
# kv_write <文件> KEY=VALUE…：原子替换、0644（巡检账号与 healthcheck.sh 读）
kv_write() {
  local f="$1" tmp; shift
  tmp="$(mktemp "$f.XXXXXX")" || return 1
  { printf '%s\n' "$@" >"$tmp" && chmod 0644 "$tmp" && mv -f -- "$tmp" "$f"; } || { rm -f -- "$tmp"; return 1; }
}
# 这次运行的结局，写一次（后写的不覆盖先写的）。to 是这次关于的版本（升级、install 是目标版本，手动回滚是被回滚的那一版：
# 插件按它补 prod/、prod-failed/ 标签），第三个参数可以改它。result 是 ok|rolled-back|paused|operator|failed|refused|busy|plan-changed|frozen；
# 写完让 healthcheck 马上发一次心跳（带 upgrade=<单元>,<版本>,<结局>），不等 10 分钟
RESULT_DONE=""
FIRST_READY=""
result_write() {
  [ -z "$RESULT_DONE" ] && [ -d "$STATE_DIR" ] || return 0
  RESULT_DONE=1
  local why to from
  why="$(one_line "$2")"
  to="$(label_version "${3:-${TO_LABEL:-}}")"; from="$(label_version "${FROM_LABEL:-}")"
  local kv=("unit=$UNIT_NAME" "action=${ACTION0:-${ACTION:-?}}" "from=$from" "to=$to" "result=$1" "reason=$why" "at=$(date -u +%FT%TZ)")
  if [[ $1 == ok && $FIRST_READY =~ ^[0-9]{10}$ ]]; then kv+=("first_ready=$FIRST_READY"); fi
  kv_write "$RESULT" "${kv[@]}" || true
  # 同一份再按单元名存一份 results/<单元>：部署交错时 result 已被下一次运行覆盖，deploy.sh wait 先读这份。
  # 单元名只认 systemd 单元名里的字符、不以点开头（不会拼出别的路径）；不合法就只写 result。留 30 天
  if [[ "$UNIT_NAME" =~ ^[A-Za-z0-9][A-Za-z0-9_.@:-]{0,199}$ ]] && install -d -m 0755 "$STATE_DIR/results" 2>/dev/null; then
    kv_write "$STATE_DIR/results/$UNIT_NAME" "${kv[@]}" || true
    find "$STATE_DIR/results" -maxdepth 1 -type f -mtime +30 -delete 2>/dev/null || true
  fi
  printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$(date -u +%FT%TZ)" "$UNIT_NAME" "${ACTION0:-${ACTION:-?}}" "$to" "$1" "$why" \
    >>"$STATE_DIR/results.log" 2>/dev/null || true
  systemctl start --no-block pandora-health.service >/dev/null 2>&1 || true
}
# 冻结：kind 是 rolled-back（自动回滚了）、rollback-failed（回滚失败、旧版也起不来，或回不去又不能无损退迁移）、paused（疑似外部
# 故障或付款异常，新版留着）。冻结期间 upgrade、install 新版本一律拒绝（退出码 11），回滚照做；放行见 cmd_unfreeze
freeze_set() { # <kind> <版本> <原因>
  [ -d "$STATE_DIR" ] || return 0
  kv_write "$FREEZE" "kind=$1" "version=${2:-unknown}" "reason=$(one_line "$3")" "at=$(date -u +%FT%TZ)" \
    "unit=$UNIT_NAME" "id=$(date -u +%Y%m%dT%H%M%SZ)-$$" || true
  log "冻结（$1 ${2:-unknown}）：$3。之后的升级与 install 新版本拒绝，直到 deploy.sh freeze-clear 带证据放行"
  systemctl start --no-block pandora-health.service >/dev/null 2>&1 || true
}
# 续做记录：停服之前写、结束时删。步骤 step：swap（停了服、在换程序与迁移，新版还没起过）、started（新版起过服务）、
# rollback（在回到快照）、install（在跑某一版的 install.sh）、install-rollback（install 出事在回到上一版）。
# 中途断电、单元被杀时开机或单元失败后由 pandora-upgrade-resume.service 跑 upgrade.sh resume 按实际状态做完
journal_set() { # KEY=VALUE…（与已有的合并）
  local kv i old=()
  # 要动程序或库了：清掉撤掉之前起的后台检测（还在跑的旧定时器会拿旧记录判新版）
  retire_monitor
  if [ -f "$JOURNAL" ]; then mapfile -t old <"$JOURNAL"; fi
  for kv in "$@"; do
    for i in "${!old[@]}"; do [ "${old[$i]%%=*}" != "${kv%%=*}" ] || unset 'old[i]'; done
  done
  kv_write "$JOURNAL" ${old[@]+"${old[@]}"} "$@" || die "写不了续做记录 $JOURNAL；还没动服务"
  MY_JOURNAL=1
}
journal_clear() { rm -f -- "$JOURNAL"; MY_JOURNAL=""; }
# 换版期间两个服务不开机自启：断电重启后不会起来一个与库对不上的程序；新版或旧版验完健康再恢复（续做单元也会恢复）
autostart_off() { systemctl disable --quiet "${SERVICES[@]}" 2>/dev/null || true; }
autostart_on() { systemctl enable --quiet "${SERVICES[@]}" 2>/dev/null || log "注意：恢复两个服务的开机自启失败（systemctl enable ${SERVICES[*]}）"; }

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

# 以 pandora 用户跑某个 pandora 程序（pandora_run_as - 时以 root 跑：快照里的程序在 root 独占的目录下）：清空继承的环境，只给固定的 PATH、secrets.env 的键（配置校验要）、迁移连接串与运维的
# 确认 PANDORA_MIGRATIONS_VERIFIED（与 install-lib.sh 的 pandora_cli 同口径）；秘密只在环境里，不进参数表
pandora_run() { pandora_run_as pandora "$@"; }
pandora_run_as() {
  local who="$1" bin="$2"; shift 2
  (
    local name p=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin mig="$MIGRATION_URL" \
      verified="${PANDORA_MIGRATIONS_VERIFIED:-}" secrets="$ETC_DIR/secrets.env" config="$ETC_DIR/config.yaml"
    # 桩测试的假命令在 PATH 前面
    [ -z "$SB" ] || p="$PATH"
    while IFS= read -r name; do unset "$name" 2>/dev/null || true; done < <(compgen -e)
    export PATH="$p" HOME=/nonexistent LANG=C.UTF-8
    export_env_file "$secrets"
    export PANDORA_DATABASE_MIGRATION_URL="$mig"
    [ -z "$verified" ] || export PANDORA_MIGRATIONS_VERIFIED="$verified"
    cd /
    if [ "$who" = - ]; then exec "$bin" --config "$config" "$@"; fi
    exec runuser -u "$who" -- "$bin" --config "$config" "$@"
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
# 旧程序即使能读新库也可能把客户的订阅交回卖家。只信本次发版按架构实测的程序，
# 不从候选文件自己的版本号、摘要或迁移最高号推断兼容。开关关回去不清除存量权益。
gift_safe() { # 库版本 候选程序 经过验证的恢复摘要
  local cards actual
  (( $1 >= 231 )) || return 0
  cards=$(db_query 'SELECT EXISTS (SELECT 1 FROM reseller_gift_cards) OR EXISTS (SELECT 1 FROM subscriptions WHERE gift_card)') || return 1
  case "$cards" in f) return 0 ;; t) ;; *) return 1 ;; esac
  [[ $3 =~ ^[0-9a-f]{64}$ ]] || return 1
  actual=$(sha256sum "$2") || return 1
  [ "${actual%% *}" = "$3" ]
}
# install/upgrade 也能装同一迁移号的历史版本。只认经过双向演练的一对程序，或原样重装。
# 顺带定下 GIFT_RECOVERY：这次换版出事时回滚可以信的恢复摘要，换版前写进续做记录（换到一半时 release.env
# 可能还是旧版的，反向安装时目标包自己的恢复摘要也不是现在装着的程序）。这一对核对过，就是现在装着的程序
gift_pair_safe() {
  local db="$1" tree="$2" current="$INSTALL_DIR/bin/pandora" next="$2/bin/pandora" expected cur_sum next_sum back
  GIFT_RECOVERY=$(env_value "$tree/deploy/release-artifact.env" PANDORA_RECOVERY_SHA256)
  cur_sum=$(sha256sum "$current" | cut -c1-64) && next_sum=$(sha256sum "$next" | cut -c1-64) || return 1
  back=$(env_value "$INSTALL_DIR/release.env" PANDORA_RECOVERY_SHA256)
  if [ "$cur_sum" = "$next_sum" ] || { [[ $GIFT_RECOVERY =~ ^[0-9a-f]{64}$ ]] && [ "$GIFT_RECOVERY" = "$cur_sum" ]; } \
      || { [[ $back =~ ^[0-9a-f]{64}$ ]] && [ "$back" = "$next_sum" ]; }; then
    GIFT_RECOVERY=$cur_sum
  fi
  (( db >= 231 )) || return 0
  cmp -s "$current" "$next" && return 0
  expected=$(env_value "$tree/deploy/release-artifact.env" PANDORA_RECOVERY_SHA256)
  if [[ $expected =~ ^[0-9a-f]{64}$ ]] && [ "$(sha256sum "$current" | cut -c1-64)" = "$expected" ]; then
    [ "$(sha256sum "$next" | cut -c1-64)" = "$(env_value "$tree/deploy/release-artifact.env" PANDORA_BINARY_SHA256)" ] || return 1
    return 0
  fi
  gift_safe "$db" "$next" "$(env_value "$INSTALL_DIR/release.env" PANDORA_RECOVERY_SHA256)"
}
# 续做与后台检测只装 install 开始时核过的包：SHA256SUMS 的摘要与记下的相同，包里每个文件也与 SHA256SUMS 相符
journal_tree() { # <发布目录> <记下的 SHA256SUMS 摘要>
  [[ -n "$1" && $2 =~ ^[0-9a-f]{64}$ ]] && [ -f "$1/deploy/install.sh" ] \
    && [ "$(sha256sum "$1/SHA256SUMS" 2>/dev/null | cut -c1-64)" = "$2" ] \
    && (cd "$1" && sha256sum --quiet --strict -c SHA256SUMS) >/dev/null 2>&1
}
GIFT_REFUSAL='无法确认分销礼品卡安全：查库失败或目标程序未通过本版的客户权限与账务验证。禁止回退，暂停开新卡，保留客户管理，发布修复版'
gift_freeze() {
  NEW_LIVE=""
  log "$GIFT_REFUSAL" >&2
  healthy_now || start_services || true
  recovered_or_frozen "$GIFT_REFUSAL"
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

# ---- 迁移对账（RUNBOOK 第 23 章）
# verify_support <程序> <用户>：按 migrate 的帮助认程序，只看帮助、不连库。返回 0 认识 verify（P4b 及以后）；2 认出是
# P4b 之前的程序（帮助正常列出 up、status，没有 verify）；1 探测出错（帮助执行失败或认不出来），确认变量放不过。
# P4b 之前的程序不认识 verify：不带参数时打印帮助、退 0，带 --upto 时报 unknown flag、退 1，都不是对账结论，所以先认出它们
verify_support() {
  local help
  help="$(pandora_run_as "$2" "$1" migrate --help 2>/dev/null)" || return 1
  grep -qE '^  verify( |$)' <<<"$help" && return 0
  grep -qE '^  up( |$)' <<<"$help" && grep -qE '^  status( |$)' <<<"$help" && return 2
  return 1
}
# verify_migrations <程序> <谁> [号 N] [用户，缺省 pandora]：只读地问这个程序库里已执行的迁移（给了 N 时只看号不大于 N 的）
# 是不是它的同一批。结论只从 stdout 的最后一行读（VERIFY_RESULT）：程序非零退出后还会往 stderr 打一行错误，stderr 另收，
# 原样转给运维。返回 0 通过；1 对账没过（退出码 3、4，不看输出）；2 P4b 之前的程序（不认识 verify）；3 出错（探测出错、
# 别的退出码，或退 0 却没有结论），没有结论，确认变量放不过
verify_migrations() {
  local bin="$1" who="$2" upto="${3:-}" user="${4:-pandora}" out err rc=0
  VERIFY_RESULT=""
  verify_support "$bin" "$user" || rc=$?
  case "$rc" in
    1) log "$who的 pandora migrate --help 执行出错或认不出来，不知道它认不认识 pandora migrate verify"; return 3 ;;
    2) return 2 ;;
  esac
  err="$(mktemp)"
  out="$(pandora_run_as "$user" "$bin" migrate verify ${upto:+--upto "$upto"} 2>"$err")" || rc=$?
  VERIFY_RESULT="$(printf '%s\n' "$out" | tail -n 1)"
  if [ "$rc" = 0 ] && [ "$VERIFY_RESULT" = 'verify-result: ok' ]; then rm -f -- "$err"; return 0; fi
  printf '%s\n' "$out" | sed '/^$/d; s/^/    /' >&2
  sed 's/^/    /' "$err" >&2
  rm -f -- "$err"
  case "$rc" in
    3 | 4) log "$who与库里已执行的迁移对账没过（${VERIFY_RESULT#verify-result: }，退出码 $rc，见上）"; return 1 ;;
  esac
  log "$who对账出错（pandora migrate verify 退出码 $rc，没有对账结论，见上）"
  return 3
}
# require_verified <confirm|refuse> <程序> <谁> [号 N] [用户]：对账没过、出错都拒绝（什么都没改）。P4b 之前的程序给不出结论：
# confirm 时要运维按第 23 章核对后设确认变量（等于库里的版本）才放行；refuse 时直接拒绝（要用它跑迁移、退迁移的程序必须答得出）
require_verified() {
  local old="$1" rc=0 db
  shift
  verify_migrations "$@" || rc=$?
  case "$rc" in
    0) return 0 ;;
    1)
      case "$VERIFY_RESULT" in
        'verify-result: needs-confirmation '*)
          die "$2与库里已执行的迁移对账没过：有没有账的已执行迁移（见上）。按 RUNBOOK 第 23 章「拒绝二」只读核对，确认是同一批后设 PANDORA_MIGRATIONS_VERIFIED=${VERIFY_RESULT##* } 重跑。没有改任何东西" ;;
        *)
          die "$2与库里已执行的迁移对不上（见上）：确认变量放不过。先查 goose_db_version、账表与对方的迁移原文，由维护者决定顺延还是收编，不要手工改 goose_db_version（RUNBOOK 第 23 章「拒绝一」）。没有改任何东西" ;;
      esac ;;
    3) die "$2对账出错，没有结论（见上）：确认变量放不过，先查清原因（RUNBOOK 第 23 章）。没有改任何东西" ;;
  esac
  [ "$old" = confirm ] \
    || die "$2给不出对账结论（不认识 pandora migrate verify：P4b 之前的版本或不是本项目构建的），这一步要用它跑迁移，不用它（RUNBOOK 第 23 章）。没有改任何东西"
  db="$(db_version)" || die "读不出库里的迁移版本；没有改任何东西"
  if [ "${PANDORA_MIGRATIONS_VERIFIED:-}" = "$db" ]; then
    log "注意：$2给不出对账结论（P4b 之前的版本），按 PANDORA_MIGRATIONS_VERIFIED=$db 放行（运维已按 RUNBOOK 第 23 章核对）"
    return 0
  fi
  die "$2给不出对账结论（不认识 pandora migrate verify：P4b 之前的版本或不是本项目构建的），没法确认它与库里已执行的迁移是同一批。按 RUNBOOK 第 23 章只读核对后设 PANDORA_MIGRATIONS_VERIFIED=$db 重跑${PANDORA_MIGRATIONS_VERIFIED:+（现在设的是 $PANDORA_MIGRATIONS_VERIFIED，不等于库里的 $db）}；没有改任何东西"
}
# 发布包带不带 deploy/MIGRATE-MANIFEST 要与包里的程序对得上：认识 verify 的（P4b 及以后）必须带，且与它给出的清单逐字节相同
# （与目标版本 install.sh 的 cmp 同一个比法，不用命令替换：它吞掉末尾换行）；P4b 之前的程序必须不带（带了就不是那一版的包，
# 不让它走确认变量）；认不出程序就拒绝
check_tree_manifest() {
  local tree="$1" w s=0 rc=0
  verify_support "$tree/bin/pandora" pandora || s=$?
  (( s != 1 )) || die "包里程序的 pandora migrate --help 执行出错或认不出来，不知道它认不认识 pandora migrate verify：确认变量放不过，先查清原因（RUNBOOK 第 23 章）。没有改任何东西"
  if [ ! -f "$tree/deploy/MIGRATE-MANIFEST" ]; then
    (( s == 2 )) || die "发布包缺 deploy/MIGRATE-MANIFEST，包里的程序却认识 migrate verify（P4b 及以后的都带这份清单）：发布包不对。没有改任何东西"
    return 0
  fi
  (( s == 0 )) || die "发布包带 deploy/MIGRATE-MANIFEST，包里的程序却不认识 pandora migrate verify：发布包不对，不走确认变量。没有改任何东西"
  w="$(mktemp)"
  pandora_run "$tree/bin/pandora" migrate manifest >"$w" 2>/dev/null || rc=$?
  if [ "$rc" != 0 ] || [ ! -s "$w" ] || ! cmp -s -- "$w" "$tree/deploy/MIGRATE-MANIFEST"; then
    rm -f -- "$w"
    die "发布包里的 deploy/MIGRATE-MANIFEST 与 bin/pandora 给出的迁移清单不一致，发布包不对。没有改任何东西"
  fi
  rm -f -- "$w"
}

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
# 新版在服务过：起新版之后（NEW_LIVE）serve 的 readyz 回过 200，公开接口就可能已接收业务写入（worker 好没好都一样）。
# 从这一刻起自动回滚绝不退迁移（STARTED），续做记录同步记下（step=started），断电后续做也照这个口径
note_served() {
  [ -n "${NEW_LIVE:-}" ] && [ -z "${STARTED:-}" ] || return 0
  [ "${1:-}" = ready ] || [ "$(readyz_code "${READYZ[0]}")" = 200 ] || return 0
  STARTED=1; journal_set step=started
  log "新版 serve 已就绪：可能已接收写入，之后的自动回滚不退迁移"
}
# 起服务后最多 90 秒内要健康
wait_ready() {
  local i
  for i in $(seq 1 45); do
    note_served
    healthy_now && { note_served ready; return 0; }
    sleep 2
  done
  note_served
  return 1
}
# ---- 启动检查（prod-ops「什么时候自动回滚」只引用这里）：就绪后每 WATCH_INTERVAL 秒看一次服务与两个 readyz、systemd 重启次数。
# 被 systemd 重启过一次，或服务状态、readyz 连续两次不对，就是新版起不来或反复崩溃（WATCH_WHY 是原因），自动换回上一版。
# 报错暴增、节点在线、业务探测与后台严重故障检测 2026-12-19 撤掉：之后的问题由人照 prod-ops 换回上一版
WATCH_WHY=""
# 观察：返回 0 健康；1 不健康，WATCH_WHY 是原因
watch_window() {
  local secs="${1:-$WATCH_SECONDS}" base now bad=0 i checks
  WATCH_WHY=""
  (( WATCH_INTERVAL > 0 )) || WATCH_INTERVAL=1
  checks=$(( secs / WATCH_INTERVAL ))
  base="$(restart_count)"
  log "启动检查 ${secs} 秒（每 ${WATCH_INTERVAL} 秒查一次服务、两个 readyz 与重启次数）"
  for ((i = 1; i <= checks; i++)); do
    sleep "$WATCH_INTERVAL"
    now="$(restart_count)"
    if [ "$now" != "$base" ]; then
      WATCH_WHY="服务被 systemd 重启过（NRestarts $base → $now）"
      log "启动检查：$WATCH_WHY"; return 1
    fi
    if healthy_now; then
      bad=0
    else
      bad=$((bad + 1))
      log "启动检查：第 $i 次检查不健康（连续 $bad 次）"
      if (( bad >= 2 )); then WATCH_WHY="服务没在跑或 readyz 不是 200，连续 $bad 次"; return 1; fi
    fi
  done
  return 0
}

# 换程序前的备份（xiaobai 2026-12-19 定：每小时自动异地备份不占用发版时间，每次更新前进行本地备份）：跑装着的
# backup-postgres.sh --local-only（加密、校验、封条，放备份目录顶层，约两秒），输出进本单元的日志；失败就拒绝，$1 说明没改什么。
# 不经 pandora-backup.service：每小时那次正在传异地时，systemctl start 会排在它后面等它传完。
# 维护锁：现在的脚本只在导出、清理时拿锁，传异地前就放，自己也会等锁；12-19 之前装的脚本上传期间一直拿着锁、
# 抢不到就失败，所以先在这里等锁空出来（最多 30 分钟，等不到照样拒绝）。
pre_change_backup() {
  local lock="$SB/run/pandora-maintenance/database-maintenance.lock" started=$SECONDS
  log "本地加密备份（backup-postgres.sh --local-only；异地交给每小时的定时备份）"
  if [ -f "$lock" ]; then
    flock -w 1800 "$lock" true || die "等了 30 分钟维护锁还被占着（备份或恢复在跑）；$1"
  fi
  env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin "$INSTALL_DIR/deploy/backup-postgres.sh" --local-only \
    || die "本地备份失败（上面 backup: 开头的那行）；$1"
  log "本地备份用时 $((SECONDS - started)) 秒"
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
  # 状态目录 0711：巡检只读账号按名字读得到 result、freeze、journal、history（0644），列不出目录；快照目录仍只给 root
  install -d -m 0711 "$STATE_DIR"
  install -d -m 0700 "$SNAP_ROOT"
  mkdir -p "$LOCK_DIR"
  exec 9>"$LOCK_DIR/pandora-upgrade.lock"
  if [ "${ACTION:-}" = resume ]; then
    # 续做由升级单元的 OnFailure 或下面的拒绝拉起，那一方可能还没放锁：等一会儿
    flock -w 300 9 || busy "等了 5 分钟还有别的变更持着锁（$LOCK_DIR/pandora-upgrade.lock）；续做记录留着"
  else
    flock -n 9 || busy "已有一个升级、回滚或节点波次的开始在跑（$LOCK_DIR/pandora-upgrade.lock）"
    # 与 release.sh 的接手共用此锁，防止旧线程恢复后拿原计划重新提交。
    if [[ $ACTION == upgrade || $ACTION == install ]]; then
      if [[ -f $STATE_DIR/retired/$TO_LABEL-${PANDORA_CHANGE_THREAD:-pull} ]]; then
        log "升级已交给其他执行者，原任务停止"
        exit 4
      fi
    fi
    # 上一次变更没做完：先做完它，不在半截状态上叠新的变更（新的续做记录会盖掉恢复依据）
    if [ -f "$JOURNAL" ]; then
      systemctl start --no-block pandora-upgrade-resume.service >/dev/null 2>&1 || true
      busy "上一次变更没做完（续做记录 $JOURNAL 在，步骤 $(env_value "$JOURNAL" step)），已拉起续做单元 pandora-upgrade-resume.service；它做完再试"
    fi
  fi
  claim_marker
}

# 统一入口（prod-ops 的 prod-upgrade.sh apply）锁定的计划：持锁、核完发布包之后，改任何东西之前再核一次。
#   PANDORA_UPGRADE_EXPECT_FROM  出计划时生产的面板版本；PANDORA_UPGRADE_EXPECT_SUMS  发布包内 SHA256SUMS 的 sha256
# 对不上「结论：计划变了」、退出码 8、什么都没动（不擅自换版），重新出计划给用户确认
plan_changed() { log "计划锁定的变了：$*；什么都没动，重新出计划"; record "${ACTION:-?}" "${FROM_LABEL:--}" "${TO_LABEL:--}" "plan changed: $*"; result_write plan-changed "$*"; log "结论：计划变了"; exit 8; }
# 控制接口版本，与 prod-ops deploy.sh 的 CONTROL_API 同值（改了两边之间的约定一起加一）
CONTROL_API=1
expect_plan() { # <发布目录>
  local want="${PANDORA_UPGRADE_EXPECT_FROM:-}" cur
  if [ -n "${PANDORA_UPGRADE_EXPECT_API:-}" ] && [ "$PANDORA_UPGRADE_EXPECT_API" != "$CONTROL_API" ]; then
    plan_changed "控制接口版本不同：调用方是 $PANDORA_UPGRADE_EXPECT_API，面板机上的 upgrade.sh 是 $CONTROL_API（调用方的检出与传上去的脚本不是同一套）"
  fi
  if [ -n "$want" ]; then
    cur="$(env_value "$INSTALL_DIR/release.env" PANDORA_RELEASE_VERSION)"
    [ "$cur" = "$want" ] || plan_changed "生产现在是 ${cur:-读不出}，出计划时是 $want"
  fi
  want="${PANDORA_UPGRADE_EXPECT_SUMS:-}"
  if [ -n "$want" ]; then
    cur="$(sha256sum "$1/SHA256SUMS" | cut -c1-64)"
    [ "$cur" = "$want" ] || plan_changed "发布包内的 SHA256SUMS 是 ${cur:0:12}，计划锁定的是 ${want:0:12}"
  fi
}

# 别的变更在进行：什么都没动，退出码 4，交给调用方过一阵再试
busy() { log "忙：$*；什么都没动，20 分钟后再试"; result_write busy "$*"; log "结论：忙"; exit 4; }

# 变更标记：别的 kind 没到期就忙；否则写自己的（预计结束时间按动作估），退出时删掉
claim_marker() {
  local kind until mins=45 t waited=0
  # 节点的一步正在下发（node-wave：面板机上的 node-round.sh 拿着，等到这一步每台的结局就放，通常几分钟）：
  # 拿着升级锁原地等，最多 PANDORA_UPGRADE_NODE_WAIT 秒（缺省 300），等不到才忙；拿着锁时节点不会再开新的一步
  while [ -f "$MARKER" ]; do
    kind="$(env_value "$MARKER" kind)"; until="$(env_value "$MARKER" until)"
    [ "$kind" != panel ] && [ "$(date -u -d "$until" +%s 2>/dev/null || echo 0)" -gt "$(date +%s)" ] || break
    if [ "$kind" != node-wave ] || [ "$waited" -ge "${PANDORA_UPGRADE_NODE_WAIT:-300}" ]; then
      busy "有别的变更在进行（$kind $(env_value "$MARKER" version)，到 $until）"
    fi
    [ "$waited" != 0 ] || log "节点的一步正在下发（到 $until）：原地等它下完，最多 $(( ${PANDORA_UPGRADE_NODE_WAIT:-300} / 60 )) 分钟"
    sleep 10; waited=$((waited + 10))
  done
  case "${ACTION:-}" in install) mins=75 ;; rollback) mins=20 ;; esac
  t="$(date +%s)"
  printf 'kind=panel\nversion=%s\nstarted=%s\nuntil=%s\nthread=%s\n' "${TO_LABEL:-$ACTION}" \
    "$(date -u -d "@$t" +%FT%TZ)" "$(date -u -d "@$((t + mins * 60))" +%FT%TZ)" "${PANDORA_CHANGE_THREAD:-}" >"$MARKER.tmp"
  chmod 0644 "$MARKER.tmp"
  mv -f -- "$MARKER.tmp" "$MARKER"
  trap 'rm -f -- "$MARKER"' EXIT
}

# 节点轮次进行中：pdnd-dist 留在轮次锁定的那份（节点这一轮只升这一个版本），刚换上的这份收进 pending-dist，
# 收轮时 node-round.sh 换上。pending-dist 总是现在装着的面板那一版的包（升级、回滚、install 之后都过这一步）
# 中途失败时留下 dist-invalid：pdnd-dist 与 pending-dist 哪个是哪一版说不准，node-round.sh 不再开波次、收轮不换包，交运维重装
# 新安装器启动前已经处理过候选包；再收一次会误删 pending-dist。旧版安装器仍需补做。
hold_after_install() {
  if grep -q '^pandora_stage_node_candidate()' "$1/deploy/install-lib.sh" 2>/dev/null; then return 0; fi
  hold_dist
}

hold_dist() {
  [ -f "$ROUND_DIR/round.env" ] && [ -d "$ROUND_DIR/dist" ] || return 0
  : >"$ROUND_DIR/dist-invalid" || return 1
  # 面板这一版的包就是轮次锁定的那份（比如回滚回到了开轮时的版本）：没有要收的
  if diff -rq "$ROUND_DIR/dist" "$INSTALL_DIR/pdnd-dist" >/dev/null 2>&1; then
    rm -rf -- "$ROUND_DIR/pending-dist" && rm -f -- "$ROUND_DIR/dist-invalid"; return; fi
  rm -rf -- "$ROUND_DIR/pending-dist.new"
  cp -a "$INSTALL_DIR/pdnd-dist" "$ROUND_DIR/pending-dist.new" || return 1
  replace_dir "$ROUND_DIR/pending-dist.new" "$ROUND_DIR/pending-dist" || return 1
  rm -rf -- "$INSTALL_DIR/pdnd-dist.new"
  cp -a "$ROUND_DIR/dist" "$INSTALL_DIR/pdnd-dist.new" || return 1
  replace_dir "$INSTALL_DIR/pdnd-dist.new" "$INSTALL_DIR/pdnd-dist" || return 1
  tighten_dist || return 1
  rm -f -- "$ROUND_DIR/dist-invalid"
  log "节点轮次进行中：pdnd-dist 留在轮次锁定的那份，这一版的节点升级包收在 $ROUND_DIR/pending-dist，收轮时换上"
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
  printf '面板机上 upgrade.sh install %s，agent 用 .agents/skills/prod-ops/deploy.sh install %s（走 install 本身不用另外问用户，问不问照 release skill「谁来点头」；要退迁移时另加 PANDORA_UPGRADE_CONFIRM_DOWN=1，须先问用户）' "$1" "$1"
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
  # 节点轮次进行中时装着的是轮次锁定的那份，面板这一版真正的包在 pending-dist：快照留真正的，回滚后由 hold_dist 再收起来
  if [ -f "$ROUND_DIR/round.env" ] && [ -d "$ROUND_DIR/pending-dist" ]; then
    cp -a "$ROUND_DIR/pending-dist" "$snap/pdnd-dist"
  else
    cp -a "$INSTALL_DIR/pdnd-dist" "$snap/pdnd-dist"
  fi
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
  for name in "${ADDED_DEPLOY_FILES[@]}"; do
    [ -f "$INSTALL_DIR/deploy/$name" ] || [ ! -f "$tree/deploy/$name" ] \
      || install -m "$(case "$name" in *.sh) echo 0755 ;; *) echo 0644 ;; esac)" "$tree/deploy/$name" "$INSTALL_DIR/deploy/$name" || return 1
  done
  [ ! -f "$tree/deploy/release-artifact.env" ] || install -m 0644 "$tree/deploy/release-artifact.env" "$INSTALL_DIR/release.env" || return 1
  hold_dist || return 1
}

# 回执的签名与管理脚本随升级换成发布包里的版本（xiaobai 2026-12-19 定：不再去运维项目一个个手工重装）。只换这两个文件的
# 内容，读取授权、result-key、账号与定时器不动；没装过回执（没有 managed）不装。换不上只记一笔、保留旧文件，不影响这次升级
refresh_receipt() {
  local tree="$1" pair src dst mode tmp failed=""
  [ -f "$RECEIPT_HOME/managed" ] || return 0
  # 与 panel-receipt-access.sh 同一个前提：目录是本程序的属主（生产是 root）、0755、不是链接
  if [ -L "$RECEIPT_HOME" ] || [ "$(stat -c %u:%a -- "$RECEIPT_HOME" 2>/dev/null)" != "$(id -u):755" ]; then
    RECEIPT_NOTE="；回执脚本没换：$RECEIPT_HOME 的属主或权限不对"; log "注意：${RECEIPT_NOTE#；}"; return 0
  fi
  for pair in panel-result.sh:sign:0755 panel-receipt-access.sh:manage:0700; do
    IFS=: read -r src dst mode <<<"$pair"
    src="$tree/deploy/$src"; dst="$RECEIPT_HOME/$dst"
    [ -f "$src" ] || continue
    ! cmp -s -- "$src" "$dst" || continue
    # 同目录新建随机名的文件写好再改名：正在跑的旧脚本与回执读取看到的要么是旧的、要么是新的整份；不用固定的 .new
    # 文件名，残留的同名链接会让 root 顺着它写到别的文件（12-19 审查）
    if tmp=$(mktemp -p "$RECEIPT_HOME" .refresh.XXXXXX) && cp -- "$src" "$tmp" && chmod "$mode" -- "$tmp" \
      && mv -fT -- "$tmp" "$dst"; then log "回执：换上了发布包里的 ${dst##*/}"
    else rm -f -- "${tmp:-}" 2>/dev/null || true; failed+=" ${dst##*/}"; fi
    tmp=""
  done
  if [ -n "$failed" ]; then RECEIPT_NOTE="；回执脚本没换上：${failed# }，旧的留着"; log "注意：${RECEIPT_NOTE#；}"; fi
  return 0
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
  hold_dist || return 1
}

# 回到快照。mode=auto 是升级失败时的自动回滚；manual 时退迁移要 PANDORA_UPGRADE_CONFIRM_DOWN=1。
# 第三个参数 swap：续做一次已定为只换程序的回滚（程序可能已换回旧的，不再按装着的程序重新推导）
rollback_to() {
  local snap="$1" mode="$2" target db cur_max rec from swap swap_from snap_ver state upto snap_max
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
  (( db >= target )) || die "库里的迁移是 $db，比快照时的 $target 还低：库被别的程序退过，换回快照里的程序会跑在缺迁移的库上。先按 RUNBOOK 第 23 章查 goose_db_version；什么都没改"
  local recovery
  recovery=$(env_value "$INSTALL_DIR/release.env" PANDORA_RECOVERY_SHA256)
  # 换版前写下的恢复摘要优先：断电在换程序之后、写 release.env 之前时，release.env 还是旧版的
  if [ -f "$JOURNAL" ] && grep -q '^recovery=' "$JOURNAL"; then recovery=$(env_value "$JOURNAL" recovery); fi
  if ! gift_safe "$db" "$snap/bin/pandora" "$recovery"; then
    [ "$mode" = auto ] || die "$GIFT_REFUSAL"
    gift_freeze
  fi
  swap=""
  if (( db > target )); then
    # 自动回滚时服务已经停了、程序可能已换
    state=什么都没改
    [ "$mode" != auto ] || state="服务已停，迁移停在 $db"
    read -r cur_max _ < <(binary_migrations "$INSTALL_DIR/bin/pandora") || die "当前程序读不出迁移状态；$state"
    # 只换程序不退迁移（RUNBOOK 第 10 章「只换程序的回滚」）：当前这一版的发布包写明快照那一版的程序在它迁移后的库上
    # 验证过（release.yml 的回滚兼容检查，PANDORA_ROLLBACK_SWAP_FROM），且库正停在这一版的最高号（验证的就是这个表结构）。
    # 手动回滚带了 PANDORA_UPGRADE_CONFIRM_DOWN=1 是运维选了连迁移一起退（如 00205 那类回滚期间不记、回来不补的记录）
    swap_from="$(env_value "$INSTALL_DIR/release.env" PANDORA_ROLLBACK_SWAP_FROM)"
    snap_ver="$(env_value "$snap/release.env" PANDORA_RELEASE_VERSION)"
    if [ "${3:-}" = swap ]; then
      swap=1
    elif [ -n "$swap_from" ] && [ "$swap_from" = "$snap_ver" ] && (( db == cur_max )) \
      && { [ "$mode" = auto ] || [ "${PANDORA_UPGRADE_CONFIRM_DOWN:-}" != 1 ]; }; then
      swap=1
    else
      # 最后一道：新版服务过（可能已接收写入）就不自动退迁移，新版留着交运维
      [ "$mode" != auto ] || [ -z "${STARTED:-}" ] || keep_new "回到快照要把迁移从 $db 退到 $target"
      # 退迁移要用认识这些迁移的程序，也就是现在装着的这个（只换程序回滚过一次之后，装着的可能是不认识它们的旧程序）
      (( cur_max >= db )) || die "当前程序只认识到迁移 $cur_max，库里是 $db，没法退；$state。先 install 认识这些迁移的版本（如 upgrade.sh status 历史里最近升上去的那一版），再从那里回退"
      if [ "$mode" != auto ] && [ "${PANDORA_UPGRADE_CONFIRM_DOWN:-}" != 1 ]; then
        die "回到快照要把迁移从 $db 退到 $target，会丢掉这些迁移加的列和表里的数据。确认后加 PANDORA_UPGRADE_CONFIRM_DOWN=1 重跑；什么都没改"
      fi
      # 退迁移跑的是当前程序的 Down：先问它（migrate down 自己还会持锁再对一次账）
      require_verified refuse "$INSTALL_DIR/bin/pandora" 当前程序
    fi
  fi
  # 换回的程序要认识（退完之后的）库里的迁移，退不退迁移都问；快照目录 root 独占，以 root 跑。
  # 豁免只有一种：同一次 upgrade 运行里失败后的自动回滚（mode=auto），快照就是这次运行开始时拍的、换回的是几分钟前
  # 正在跑的程序。要退迁移时当前程序的 down 持锁先对账；库已在快照的版本时不跑 down，不做任何对账（RUNBOOK 第 23 章）
  # 只问它认识的那几号：只换程序回滚之后再升级留的快照，DB_VERSION 比快照里程序的最高号高（它当时就跑在更新的表结构上）
  upto="$target"
  snap_max="$(pandora_run_as - "$snap/bin/pandora" migrate manifest 2>/dev/null | awk '$1 ~ /^[0-9]+$/ { m = $1 } END { print m + 0 }')" || snap_max=0
  (( snap_max == 0 || snap_max >= upto )) || upto="$snap_max"
  [ "$mode" = auto ] || require_verified confirm "$snap/bin/pandora" 快照里的程序 "$upto" -
  if [ -n "$swap" ]; then
    log "回滚到快照 ${snap##*/}（$(env_value "$snap/snapshot.env" FROM)）：只换程序，迁移留在 $db（这一版的发布包写明 $snap_ver 的程序在这个表结构上验证过）"
  else
    log "回滚到快照 ${snap##*/}（$(env_value "$snap/snapshot.env" FROM)，迁移 $target）"
  fi
  local rb=same
  if [ -n "$swap" ]; then rb=swap; elif (( db > target )); then rb=down; fi
  NEW_LIVE=""
  # 续做记录的 from 一律是要回到的旧版、to 是出事的那一版：upgrade 的自动回滚已经这样记了；手动回滚第一次写
  #（它的 FROM_LABEL 是现在装着的坏版），续做时按它冻结坏版、说回到了哪一版
  local jf jt
  if [ -f "$JOURNAL" ] && [ -n "$(env_value "$JOURNAL" to)" ]; then
    jf="$(env_value "$JOURNAL" from)"; jt="$(env_value "$JOURNAL" to)"
  else
    jf="$(label_version "$from")"; jt="$(label_version "$(current_label)")"
  fi
  journal_set step=rollback "snap=$snap" "from=$jf" "to=$jt" "started=${STARTED:-}" "rb=$rb" "recovery=$recovery"
  autostart_off
  stop_services || die "停服务失败"
  gift_safe "$db" "$snap/bin/pandora" "$recovery" || gift_freeze
  if (( db > target )) && [ -z "$swap" ]; then
    log "migrate down --to $target（从 $db）"
    # 自动回滚退不动（Down 守卫，如 00220 已有退款先到的挂账案）：不留着停服，把这一版重新迁满、起回来，交运维
    if [ "$mode" = auto ] && ! pandora_run "$INSTALL_DIR/bin/pandora" migrate down --to "$target"; then
      restart_current "退迁移到 $target 失败"
    fi
    [ "$mode" = auto ] || pandora_run "$INSTALL_DIR/bin/pandora" migrate down --to "$target" \
      || die "migrate down --to $target 失败（输出见上）；服务已停，程序和文件都还没换。不要为这个恢复升级前的备份（会丢掉之后的数据）：当前这一版能用就先用 install 当前版本把服务起回来（$(install_hint "$(env_value "$INSTALL_DIR/release.env" PANDORA_RELEASE_VERSION)")），健康后再处理退不下去的原因（被迁移守卫拒绝的见 RUNBOOK 第 22 章）。之后 rollback 会因为装过 install.sh 拒绝，回到 ${from%%(*} 走 install：$(install_hint "${from%%(*}")；当前这一版也不能用就保持停服交开发"
    db="$(db_version)" || die "读不出迁移版本；服务已停"
    (( db == target )) || die "迁移退到了 $db，没到 $target；服务已停"
  fi
  restore_snapshot "$snap" || die "换回快照里的文件失败；服务已停"
  grants || die "收敛运行角色权限失败；服务已停"
  start_services || die "起服务失败（journalctl -u pandora-serve -n 50）"
  wait_ready || die "回滚后 90 秒内没有健康，旧版也起不来（journalctl -u pandora-serve -n 50）"
  watch_window || die "回滚后启动检查里不健康：$WATCH_WHY"
  autostart_on
  journal_clear
  log "回滚完成：$(current_label)，迁移 $(db_version || echo '?')"
}

cmd_upgrade() {
  local version="${1:-}" tree new_max new_applied db applied snap ts rc
  ACTION=upgrade
  [ -n "$version" ] || [ -n "${PANDORA_UPGRADE_TREE:-}" ] || die "用法：upgrade.sh upgrade <vX.Y.Z>"
  TO_LABEL="${version:-$PANDORA_UPGRADE_TREE}"
  preflight
  FROM_LABEL="$(current_label)"
  freeze_gate
  if ! healthy_now && [ "${PANDORA_UPGRADE_FORCE:-}" != 1 ]; then
    die "升级前就不健康（服务没在跑或 readyz 不是 200），启动检查没法判断新版好坏；先查清楚，确要升级加 PANDORA_UPGRADE_FORCE=1"
  fi
  tree="$(fetch_tree "$version")"
  verify_tree "$tree"
  expect_plan "$tree"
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
  # 号对上了还要内容对上：库里已执行的每个号，新程序里都是同一份迁移（新程序的 migrate up 自己还会再对一次账）
  check_tree_manifest "$tree"
  require_verified refuse "$tree/bin/pandora" 这一版
  gift_pair_safe "$db" "$tree" || die "$GIFT_REFUSAL"
  log "升级 $FROM_LABEL → $TO_LABEL；迁移 $db → $new_max"

  ts="$(date -u +%Y%m%dT%H%M%SZ)"
  snap="$(take_snapshot "$ts" "$db" "$TO_LABEL")"
  log "快照：$snap"

  pre_change_backup 没有改程序

  # 从这里起改了东西：失败就自动回滚。续做记录先写，换版期间两个服务不开机自启（中途断电不会起来一个与库对不上的程序）
  journal_set step=swap action=upgrade "unit=$UNIT_NAME" "snap=$snap" "from=$(label_version "$FROM_LABEL")" "to=$(label_version "$TO_LABEL")" \
    "recovery=$GIFT_RECOVERY"
  autostart_off
  rc=0
  log "停服务、换程序"
  stop_services || rc=1
  if [ "$rc" = 0 ]; then gift_pair_safe "$db" "$tree" || gift_freeze; fi
  [ "$rc" != 0 ] || install_tree "$tree" || rc=2
  if [ "$rc" = 0 ]; then
    log "migrate up"
    pandora_run "$INSTALL_DIR/bin/pandora" migrate up || rc=3
  fi
  if [ "$rc" = 0 ]; then grants || rc=4; fi
  if [ "$rc" = 0 ]; then
    # 起新版之前先记下：断电后续做看到 live=1 就按「可能已接收写入」处理，不退迁移
    journal_set live=1; NEW_LIVE=1
    start_services || rc=5
  fi
  if [ "$rc" = 0 ]; then
    # 就绪了 note_served 已记下 STARTED：可能已经接收了业务写入，从这里起自动回滚绝不退迁移（只换程序，或留着新版交运维）
    wait_ready || rc=6
    if [ "$rc" = 0 ]; then FIRST_READY=$(date +%s) || FIRST_READY=''; fi
  fi
  if [ "$rc" = 0 ]; then watch_window || rc=7; fi
  if [ "$rc" = 0 ]; then
    autostart_on
    record upgrade "$FROM_LABEL" "$TO_LABEL" ok
    prune_snapshots
    log "升级完成：$TO_LABEL，迁移 $(db_version || echo '?')"
    freeze_archive
    journal_clear
    refresh_receipt "$tree"
    result_write ok "升级完成，就绪后两次启动检查通过${RECEIPT_NOTE:-}"
    log "结论：成功"
    return 0
  fi
  local why=(? 停服务失败 换程序失败 迁移失败 收敛权限失败 起服务失败 起服务后90秒内不健康 启动检查里不健康)
  settle_failure "${why[$rc]}" "$(rollback_keeps_data "$snap" && echo keeps)" upgrade_rollback "$snap" "${why[$rc]}"
}

# upgrade 出事回到快照（退出码 2）；起服务之前的失败可以退迁移（新版没接收过写入），之后的只换程序（settle_failure 先挡）
upgrade_rollback() { # <快照> <原因>
  log "升级失败（$2${WATCH_WHY:+：$WATCH_WHY}），自动回滚"
  record upgrade "$FROM_LABEL" "$TO_LABEL" "failed: $2; auto rollback"
  ACTION=auto-rollback
  rollback_to "$1" auto
  record auto-rollback "$TO_LABEL" "$FROM_LABEL" ok
  freeze_set rolled-back "$(label_version "$TO_LABEL")" "$2${WATCH_WHY:+：$WATCH_WHY}；已自动回到 $(label_version "$FROM_LABEL")"
  result_write rolled-back "$2${WATCH_WHY:+：$WATCH_WHY}"
  log "已回滚到升级前（$FROM_LABEL）；升级记为失败"
  log "结论：已自动回滚"
  exit 2
}

# 新版不健康时怎么办：
#   新版就绪过、回到上一版要退迁移（会丢写进新列新表的数据）→ 不退，新版留着、冻结、告警（keep_new，退出码 3）
#   其余 → 自动回滚（后面的命令，退出码 2）
settle_failure() { # <原因> <keeps|空：回到上一版丢不丢数据> <回滚命令…>
  local why="$1" keeps="$2"; shift 2
  [ -z "${STARTED:-}" ] || [ "$keeps" = keeps ] || keep_new "$why"
  "$@"
}
# 最后一道保护（极少走到：上线前的回滚兼容检查已经要求旧程序跑得了新库）。新版留着运行，服务停了就起回来
keep_new() {
  log "$1${WATCH_WHY:+：$WATCH_WHY}；新版就绪过、可能已接收写入，回到上一版要退迁移（会丢写进新列、新表的数据），不自动退：新版留着" >&2
  healthy_now || { start_services || true; wait_ready || log "新版也没有健康（journalctl -u pandora-serve -n 50）" >&2; }
  autostart_on
  record guard "$TO_LABEL" - "unhealthy; rollback needs migrate down, left for operator"
  freeze_set rollback-failed "$(label_version "$TO_LABEL")" "$1${WATCH_WHY:+：$WATCH_WHY}；回到上一版要退迁移会丢数据，新版留着运行"
  journal_clear
  result_write operator "$1${WATCH_WHY:+：$WATCH_WHY}；回滚要退迁移，没有自动退"
  log "结论：交运维"
  exit 3
}

# 冻结闸：冻结时 upgrade、install 新版本拒绝，什么都不动（退出码 11）。PANDORA_UPGRADE_UNFREEZE 等于冻结号时放行：
# deploy.sh 在 orb 里核过放行证据（unfreeze/<被冻结的版本>-<冻结号> 标签：修复或撤销的提交要在这一版里，或误判说明）才给它
UNFREEZE_OK=""
freeze_gate() {
  [ -f "$FREEZE" ] || return 0
  local id ver
  id="$(env_value "$FREEZE" id)"; ver="$(env_value "$FREEZE" version)"
  if [ -n "${PANDORA_UPGRADE_UNFREEZE:-}" ] && [ "$PANDORA_UPGRADE_UNFREEZE" = "$id" ]; then
    log "冻结 $id（$(env_value "$FREEZE" kind) $ver）带了放行证据，这次照常；升级成功后归档冻结记录"
    UNFREEZE_OK=1; return 0
  fi
  log "冻结中（$(env_value "$FREEZE" kind) $ver：$(env_value "$FREEZE" reason)）：不升级，什么都没动。放行要证据：deploy.sh freeze-clear（RUNBOOK 第 10 章）"
  record "${ACTION:-?}" "${FROM_LABEL:--}" "${TO_LABEL:--}" "refused: frozen $id"
  result_write frozen "冻结中：$(env_value "$FREEZE" kind) $ver"
  log "结论：冻结中"
  exit 11
}
# 放行后的升级过了启动检查：冻结记录挪进 freeze-history/（冻结的是上一个出事的版本）
freeze_archive() {
  [ -n "$UNFREEZE_OK" ] && [ -f "$FREEZE" ] || return 0
  install -d -m 0755 "$STATE_DIR/freeze-history"
  mv -f -- "$FREEZE" "$STATE_DIR/freeze-history/$(env_value "$FREEZE" id)" && log "冻结已解除（证据见 unfreeze/ 标签）"
}

# 自动回滚半路退不动迁移时：用现在装着的程序把迁移重新迁满、收权、起服务（不健康也比停着强），退出码 3 交运维
restart_current() {
  log "$1（输出见上）：不留着停服，用现在装着的程序重新迁满、起服务" >&2
  pandora_run "$INSTALL_DIR/bin/pandora" migrate up || die "重新迁满也失败；服务已停"
  grants || die "收敛运行角色权限失败；服务已停"
  start_services || die "起服务失败；服务已停"
  # 执行了启动命令不算恢复：等 readyz
  wait_ready || die "$1，用现在装着的程序重新起来也 90 秒内没有健康：仍不可用"
  autostart_on
  record auto-rollback "${TO_LABEL:--}" "${FROM_LABEL:--}" "failed: $1; restarted current"
  freeze_set rollback-failed "$(label_version "${TO_LABEL:-}")" "$1；回不去，现在装着的这一版已重新起来、健康"
  journal_clear
  result_write operator "$1；回不去，现在装着的这一版已重新起来、健康"
  log "结论：交运维"
  exit 3
}

# ---- 撤掉的后台严重故障检测（2026-12-19）：撤之前的升级起过临时定时器 pandora-upgrade-monitor-<id>，每分钟调
# upgrade.sh monitor <id>。新脚本收到这个调用、或开始一次变更（journal_set）时，停掉这些定时器、删掉旧记录，别的什么都不动。
# 过一个发版周期（面板机上不再有旧定时器）后第三段删掉
retire_monitor() {
  [ -z "${MONITOR_OFF:-}" ] || return 0
  MONITOR_OFF=1
  rm -f -- "$MONITOR" "$MONITOR_STATE" "$MONITOR_ERRORS"
  systemctl stop "$MONITOR_UNIT-*.timer" >/dev/null 2>&1 || true
}

# 回到快照会不会丢数据：库还在快照时的迁移版本，或者 rollback_to 会选只换程序（与它的判据相同）
rollback_keeps_data() {
  local snap="$1" target db cur_max swap_from snap_ver
  target="$(env_value "$snap/snapshot.env" DB_VERSION)"
  db="$(db_version)" || return 1
  [ "$db" != "$target" ] || return 0
  swap_from="$(env_value "$INSTALL_DIR/release.env" PANDORA_ROLLBACK_SWAP_FROM)"
  snap_ver="$(env_value "$snap/release.env" PANDORA_RELEASE_VERSION)"
  read -r cur_max _ < <(binary_migrations "$INSTALL_DIR/bin/pandora") || return 1
  [ -n "$swap_from" ] && [ "$swap_from" = "$snap_ver" ] && [ "$db" = "$cur_max" ]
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
  # 值班回滚绑定故障版本（deploy.sh rollback 要求给快照名与 PANDORA_UPGRADE_EXPECT_FROM）：持锁后再核一次，生产已经换了版、
  # 或这个快照不是升到现在这一版时拍的，就拒绝、什么都不动
  if [ -n "${PANDORA_UPGRADE_EXPECT_FROM:-}" ]; then
    local cur snap_to
    cur="$(env_value "$INSTALL_DIR/release.env" PANDORA_RELEASE_VERSION)"
    snap_to="$(label_version "$(env_value "$snap/snapshot.env" TO)")"
    [ "$cur" = "$PANDORA_UPGRADE_EXPECT_FROM" ] || plan_changed "生产现在是 ${cur:-读不出}，要回滚的故障版本是 $PANDORA_UPGRADE_EXPECT_FROM"
    [ "$snap_to" = "$cur" ] || plan_changed "快照 $name 是升到 ${snap_to:-（没记）} 时拍的，不是升到现在的 $cur 时拍的"
  fi
  rollback_to "$snap" manual
  record rollback "$FROM_LABEL" "$TO_LABEL" ok
  [ -f "$FREEZE" ] || freeze_set rolled-back "$(label_version "$FROM_LABEL")" "值班手动回滚到 $(label_version "$TO_LABEL")"
  result_write rolled-back "手动回滚到 $(label_version "$TO_LABEL")" "$FROM_LABEL"
  log "结论：成功"
}

# install 之前先定 80/443 归谁（PANDORA_SKIP_NGINX：环境变量优先，没设读 deploy.env，逐键读；与 install.sh 同口径，只认 1、0、
# 空）。主机上没有 nginx 命令又两处都没定时拒绝：install.sh 会 apt-get install nginx，80/443 已归别的反向代理的机器上
# postinst 起不来，留下半配好的包和失败的 nginx.service，缺省站点还可能占上 [::]:80。只在已装好的面板机上（本脚本）把关；
# 新机器首装直接跑 install.sh，装上 nginx 是正常路径。定了的值经 SKIP_NGINX 交给目标版本的 install.sh
resolve_skip_nginx() {
  local v="${PANDORA_SKIP_NGINX:-}" from=环境变量
  if [ -z "$v" ]; then from="$ETC_DIR/deploy.env"; v="$(env_value "$ETC_DIR/deploy.env" PANDORA_SKIP_NGINX)"; fi
  case "$v" in
    0 | 1) ;;
    '') command -v nginx >/dev/null 2>&1 \
      || die "这台主机上没有 nginx 命令，也没定 80/443 归谁（环境变量与 deploy.env 都没有 PANDORA_SKIP_NGINX）：80/443 归别的反向代理就设 PANDORA_SKIP_NGINX=1（install.sh 不装、不碰 nginx，记进 deploy.env，以后不用再带）；要 install.sh 装上并配置 nginx 就设 PANDORA_SKIP_NGINX=0。没有改任何东西" ;;
    *) die "PANDORA_SKIP_NGINX 只认 1 或 0：$v（来自$from）。没有改任何东西" ;;
  esac
  SKIP_NGINX="$v"
}

# 用发布包自己的 install.sh 装这一版：install.sh 升上来之后的回滚（旧版），或改了单元、nginx、geoip 的新版
cmd_install() {
  local version="${1:-}" tree db new_max new_applied known cur_max cur_ver prev prev_max rc=0
  ACTION=install
  [ -n "$version" ] || [ -n "${PANDORA_UPGRADE_TREE:-}" ] || die "用法：upgrade.sh install <vX.Y.Z>"
  TO_LABEL="${version:-$PANDORA_UPGRADE_TREE}"
  preflight
  FROM_LABEL="$(current_label)"
  resolve_skip_nginx
  tree="$(fetch_tree "$version")"
  verify_tree "$tree"
  expect_plan "$tree"
  [ -f "$tree/deploy/install.sh" ] || die "发布包缺 deploy/install.sh"
  # PANDORA_SKIP_NGINX=1 只交给认得它的 install.sh：不认的旧版（v2026.10.21～10.23 等，install-lib.sh 里没有
  # pandora_load_skip_nginx_switch）只是不改 nginx 配置，照样 apt 装 nginx 系统包、防火墙开 80/443，占掉别的反向代理
  if [ "$SKIP_NGINX" = 1 ] && ! grep -q '^pandora_load_skip_nginx_switch()' "$tree/deploy/install-lib.sh" 2>/dev/null; then
    die "定了 PANDORA_SKIP_NGINX=1，但这一版的 install.sh 不认这个开关（install-lib.sh 里没有 pandora_load_skip_nginx_switch）：它会装 nginx 系统包、防火墙开 80/443，占掉这台别的反向代理的端口。换一个认这个开关的版本；没有改任何东西"
  fi
  TO_LABEL="$(env_value "$tree/deploy/release-artifact.env" PANDORA_RELEASE_VERSION)"
  TO_LABEL="${TO_LABEL:-$version}(sha256:$(sha256sum "$tree/bin/pandora" | cut -c1-12))"
  # 冻结时只挡比现在新的版本：回到旧版（回滚）、重装现在这一版（把服务起回来）照做
  local cur_v to_v
  cur_v="$(label_version "$FROM_LABEL")"; to_v="$(label_version "$TO_LABEL")"
  if [ "$cur_v" != "$to_v" ] && [ "$(printf '%s\n%s\n' "$cur_v" "$to_v" | sort -V | tail -n 1)" = "$to_v" ]; then freeze_gate; fi

  # 迁移线：库里号不大于这一版最高号的已执行迁移，这一版程序都得认识；比它高的要先退掉（见头注释）
  db="$(db_version)" || die "读不出库里的迁移版本（数据库连不上？）"
  read -r new_max new_applied < <(binary_migrations "$tree/bin/pandora") || die "这一版程序读不出迁移状态"
  gift_pair_safe "$db" "$tree" || die "$GIFT_REFUSAL"
  known="$(db_applied_count_upto "$new_max")" || die "读不出库里执行过的迁移个数"
  (( new_applied == known )) \
    || die "库里号不大于 $new_max 的迁移执行过 $known 个，这一版程序只认识其中 $new_applied 个：不是同一条迁移线。没有改任何东西"
  if (( db > new_max )); then
    [ "${PANDORA_UPGRADE_CONFIRM_DOWN:-}" = 1 ] \
      || die "这一版的迁移只到 $new_max，库里是 $db：要先把迁移退到 $new_max，会丢掉这些迁移加的列和表里的数据。确认后加 PANDORA_UPGRADE_CONFIRM_DOWN=1 重跑；没有改任何东西"
    read -r cur_max _ < <(binary_migrations "$INSTALL_DIR/bin/pandora") || die "当前程序读不出迁移状态；没有改任何东西"
    cur_ver="$(env_value "$INSTALL_DIR/release.env" PANDORA_RELEASE_VERSION)"
    (( cur_max >= db )) || die "当前程序只认识到迁移 $cur_max，库里是 $db，没法退；没有改任何东西。要用户决定是否恢复备份"
    # 退迁移跑的是当前程序的 Down：先问它（migrate down 自己还会持锁再对一次账）
    require_verified refuse "$INSTALL_DIR/bin/pandora" 当前程序
  fi
  # 这一版的迁移里号不大于它最高号的，要与库里已执行的是同一批。P4b 之前的发布包给不出结论：要确认变量
  check_tree_manifest "$tree"
  require_verified confirm "$tree/bin/pandora" 这一版 "$new_max"
  # 回滚用的包：现在装着的那一版。改任何东西之前就下载、核对好，拿不到就不装（装上了出事回不去）
  cur_ver="$(env_value "$INSTALL_DIR/release.env" PANDORA_RELEASE_VERSION)"
  prev="${PANDORA_UPGRADE_PREV_TREE:-}" prev_max=""
  if [ "${PANDORA_UPGRADE_NO_ROLLBACK:-}" = 1 ]; then
    # 只给 RUNBOOK 第 21 章「旧装法的面板机第一次 install」：装着的不是发过的 Release，下载不到回滚包，出事照那一节手动回
    prev=""
    log "注意：PANDORA_UPGRADE_NO_ROLLBACK=1，不准备回滚包：出事不自动回滚，照 RUNBOOK 第 21 章手动回"
  else
    if [ -z "$prev" ]; then
      [ -n "$cur_ver" ] || die "读不出现在装着的版本（$INSTALL_DIR/release.env），没法准备出事时回滚用的包；没有改任何东西"
      prev="$(PANDORA_UPGRADE_TREE='' fetch_tree "$cur_ver")"
    fi
    # 签名交接只信上次验签留下的摘要或本机安装记录，不能用下载包自带的摘要作凭据。
    if [ "${PANDORA_UPGRADE_SIGNED_PULL:-}" = 1 ]; then
      local trusted="${PANDORA_UPGRADE_PREV_SUMS:-}"
      [ -n "$trusted" ] || trusted=$(install_record_sum)
      [[ $trusted =~ ^[0-9a-f]{64}$ && $(sha256sum "$prev/SHA256SUMS" | cut -c1-64) == "$trusted" ]] \
        || die '回滚包与安装记录或上次签名不符，拒绝安装'
    fi
    verify_tree "$prev"
    [ -f "$prev/deploy/install.sh" ] || die "回滚用的包 $prev 缺 deploy/install.sh；没有改任何东西"
    cmp -s "$prev/bin/pandora" "$INSTALL_DIR/bin/pandora" \
      || die "回滚用的包 $prev 里的程序与现在装着的不是同一个，出事装回去的不是现在这一版；没有改任何东西"
    read -r prev_max _ < <(binary_migrations "$prev/bin/pandora") || die "回滚用的包里的程序读不出迁移状态；没有改任何东西"
    # 出事时要跑回滚包里的 install.sh：它同样要认 PANDORA_SKIP_NGINX，不然回滚会装 nginx、开 80/443（同上面对目标包的检查）
    if [ "$SKIP_NGINX" = 1 ] && ! grep -q '^pandora_load_skip_nginx_switch()' "$prev/deploy/install-lib.sh" 2>/dev/null; then
      die "定了 PANDORA_SKIP_NGINX=1，但回滚用的包（现在装着的 ${cur_ver:-这一版}）的 install.sh 不认这个开关：出事自动回滚时它会装 nginx、开 80/443。先升到认这个开关的版本再走 install；没有改任何东西"
    fi
  fi
  log "走 install：$FROM_LABEL → $TO_LABEL；库里迁移 $db，这一版最高 $new_max；出事回到 ${cur_ver:-$prev}（迁移 $prev_max）"

  pre_change_backup 没有改任何东西

  # 续做只装这里核过的两份包（中断期间被换掉的包没经过礼品卡核对），出事回滚只信这里定下的恢复摘要
  TREE_SUMS=$(sha256sum "$tree/SHA256SUMS" | cut -c1-64) || die "算不出这一版 SHA256SUMS 的摘要；没有改任何东西"
  local prev_sums=""
  [ -z "$prev" ] || prev_sums=$(sha256sum "$prev/SHA256SUMS" | cut -c1-64) || die "算不出回滚包 SHA256SUMS 的摘要；没有改任何东西"
  if (( db > new_max || db >= 231 )); then
    log "停服务，复核目标版本能否接手现有数据"
    journal_set step=install-check action=install "unit=$UNIT_NAME" "prev_tree=$prev" "prev_max=$prev_max" "tree=$tree" "skip_nginx=$SKIP_NGINX" \
      "from=$(label_version "$FROM_LABEL")" "to=$(label_version "$TO_LABEL")" \
      "recovery=$GIFT_RECOVERY" "tree_sums=$TREE_SUMS" "prev_sums=$prev_sums"
    stop_services || die "停服务失败"
    gift_pair_safe "$db" "$tree" || gift_freeze
  fi
  if (( db > new_max )); then
    journal_set step=install
    log "migrate down --to $new_max（从 $db）"
    pandora_run "$INSTALL_DIR/bin/pandora" migrate down --to "$new_max" \
      || die "migrate down --to $new_max 失败（输出见上）；服务已停、程序没换。当前这一版能用就先用 install 当前版本把服务起回来：$(install_hint "${cur_ver:-<当前版本>}")，健康后再处理退不下去的原因（被迁移守卫拒绝的见 RUNBOOK 第 22 章），修好后重跑 install；当前这一版也不能用就保持停服交开发，或经用户同意恢复刚做的备份（RUNBOOK 第 9 章）"
    db="$(db_version)" || die "读不出迁移版本；服务已停、程序没换"
    (( db <= new_max )) || die "迁移退到了 $db，没到 $new_max；服务已停、程序没换"
  fi

  log "跑这一版的 install.sh，之后两次启动检查，出事自动回到 ${cur_ver:-上一版}"
  # 续做记录：install.sh 中途断电、单元被杀时，续做单元按它回到上一版（新版就绪过就不退迁移）
  # floor：跑 install.sh 之前库的迁移号。上次只换程序回滚过时它比上一版程序的最高号高，自动回滚不能退到它以下（那是早就接收过写入的）。
  # live=1：install.sh 会起新版，断电后续做不知道它服务过没有，按服务过处理（不退迁移）
  local floor="$db"
  if [ -n "$prev" ] || [ -f "$JOURNAL" ]; then
    journal_set step=install action=install "unit=$UNIT_NAME" "prev_tree=$prev" "prev_max=$prev_max" "tree=$tree" "floor=$floor" live=1 \
      "recovery=$GIFT_RECOVERY" "tree_sums=$TREE_SUMS" "prev_sums=$prev_sums" \
      "skip_nginx=$SKIP_NGINX" "from=$(label_version "$FROM_LABEL")" "to=$(label_version "$TO_LABEL")"
    NEW_LIVE=1
  fi
  mark_install_pending || die "作废不了旧的安装记录 $INSTALL_RECORD；还没跑 install.sh"
  local why=""
  # install.sh 自己的健康检查过不了就退非零：这时新版没有就绪过
  # 安装器先于外层 wait_ready 检查就绪。只读这一次的时间，旧包没写就留空。
  local stamp
  stamp=$(mktemp "$STATE_DIR/ready.XXXXXXXX") || stamp=''
  PANDORA_READY_STAMP="${stamp##*/}" PANDORA_SKIP_NGINX="$SKIP_NGINX" PANDORA_ASSUME_YES=1 bash "$tree/deploy/install.sh" </dev/null || { rc=$?; why="install.sh 退出码 $rc"; }
  if [[ -n $stamp ]]; then
    FIRST_READY=$(cat "$stamp") || FIRST_READY=''
    # 即使外层首次探测时程序已崩溃，内层就绪后也可能已有业务写入。
    if [[ $FIRST_READY =~ ^[0-9]{10}$ ]]; then note_served ready; fi
    rm -f -- "$stamp" || true
  fi
  hold_after_install "$tree" || why="不能恢复节点轮次锁定包"
  if [ -z "$why" ]; then
    if wait_ready; then STARTED=1; else why="装完 90 秒内不健康"; fi
  else
    # install.sh 自己的健康检查过了、后面的步骤（边缘、安装记录）才失败时，新版 serve 还在服务：按服务过算
    note_served
  fi
  [ -n "$why" ] || watch_window || why="启动检查里不健康"
  if [ -n "$why" ]; then
    [ -n "$prev" ] || die "$why（输出见上）；没有回滚包（PANDORA_UPGRADE_NO_ROLLBACK=1），照 RUNBOOK 第 21 章手动回"
    settle_failure "$why" "$([ "$(db_version)" = "$prev_max" ] && echo keeps)" install_rollback "$prev" "$prev_max" "$why" "$tree" "$floor"
  fi
  if ! cmp -s "$INSTALL_RECORD" "$tree/SHA256SUMS"; then
    log "注意：install.sh 没写这一版的安装记录（P4 之前的版本不写；或 HTTPS 边缘没配好，见上），记录留在「安装中」，下一次升级仍要走 install"
  fi
  record install "$FROM_LABEL" "$TO_LABEL" ok
  log "install 完成：$(current_label)，迁移 $(db_version || echo '?')"
  freeze_archive
  journal_clear
  refresh_receipt "$tree"
  result_write ok "install 完成，就绪后两次启动检查通过${RECEIPT_NOTE:-}"
  log "结论：成功"
}

# install 出事时回到装之前的那一版：停服 → 库比它新就用现在装着的程序退迁移（与 upgrade 的自动回滚同口径，不要确认：
# 新版刚上线几分钟，且刚做过备份）→ 跑那一版自己的 install.sh → 等健康、启动检查。退不动迁移时不留着停服：把服务起回来，
# 退出码 3 交运维
install_rollback() {
  local prev="$1" prev_max="$2" why="$3" tree="$4" floor="${5:-0}" db cur_max rc=0
  log "install 失败（$why），自动回到 $FROM_LABEL"
  record install "$FROM_LABEL" "$TO_LABEL" "failed: $why; auto rollback"
  ACTION=auto-rollback
  NEW_LIVE=""
  [[ "$floor" =~ ^[0-9]+$ ]] || floor=0
  # 库在这次 install 之前就比上一版程序新（上次只换程序回滚留下的）：重装上一版要退掉早就接收过写入的迁移，不做
  (( floor <= prev_max )) || reinstall_target "$tree" "$why；上一版只认识到迁移 $prev_max，库在这次 install 之前就已是 $floor（之前只换程序回滚留下的），重装上一版要退掉早有数据的迁移"
  # rb=down：这里已确认新版没服务过，续做可以照退；keep：服务过，只有迁移没变时才走到这里
  # 停不下来就不退迁移、不换程序：还在跑的新程序会碰到退掉的表结构
  # 后台检测触发回滚时，成功安装留下的续做记录已经清掉。
  # 恢复摘要与目标包摘要由调用方从 install 开始时的记录带来（GIFT_RECOVERY、TREE_SUMS）：此刻的 release.env 是
  # 出事的那一版的，反向安装时它的恢复摘要不是要回去的程序
  local recovery="${GIFT_RECOVERY:-}"
  journal_set step=install-rollback action=install "rb=$([ -z "${STARTED:-}" ] && echo down || echo keep)" \
    "recovery=$recovery" "tree_sums=${TREE_SUMS:-}" \
    "prev_tree=$prev" "prev_max=$prev_max" "tree=$tree" "floor=$floor" "skip_nginx=$SKIP_NGINX" \
    "from=$(label_version "$FROM_LABEL")" "to=$(label_version "$TO_LABEL")" "prev_sums=$(sha256sum "$prev/SHA256SUMS" | cut -c1-64)"
  if ! stop_services; then
    start_services || true
    record auto-rollback "$TO_LABEL" "$FROM_LABEL" "failed: stop services; nothing rolled back"
    log "回滚前停服务失败（journalctl -u pandora-serve -u pandora-worker），没有退迁移、没有换程序，已把服务重新起来" >&2
    recovered_or_frozen "$why；回滚前停服务失败，没有退迁移、没有换程序"
  fi
  db="$(db_version)" || { start_services || true; wait_ready || true; die "读不出库里的迁移版本；已尝试把服务重新起来（$(healthy_now && echo 健康 || echo 仍不可用)）"; }
  gift_safe "$db" "$prev/bin/pandora" "$recovery" || gift_freeze
  if (( db > prev_max )); then
    # 最后一道：新版服务过（可能已接收写入）就不自动退迁移
    [ -z "${STARTED:-}" ] || reinstall_target "$tree" "$why；新版服务过，回到上一版要把迁移从 $db 退到 $prev_max，会丢数据"
    read -r cur_max _ < <(binary_migrations "$INSTALL_DIR/bin/pandora") || cur_max=0
    log "migrate down --to $prev_max（从 $db）"
    if (( cur_max < db )) || ! pandora_run "$INSTALL_DIR/bin/pandora" migrate down --to "$prev_max"; then
      reinstall_target "$tree" "回滚要把迁移从 $db 退到 $prev_max，退不动"
    fi
  fi
  mark_install_pending || die "作废不了安装记录；服务已停"
  PANDORA_SKIP_NGINX="$SKIP_NGINX" PANDORA_ASSUME_YES=1 bash "$prev/deploy/install.sh" </dev/null || rc=$?
  hold_after_install "$prev" || die '不能恢复节点轮次锁定包'
  [ "$rc" = 0 ] || die "回滚时上一版的 install.sh 也失败了（退出码 $rc，输出见上）"
  wait_ready || die "回滚后 90 秒内没有健康"
  watch_window || die "回滚后启动检查里不健康：$WATCH_WHY"
  autostart_on; journal_clear
  record auto-rollback "$TO_LABEL" "$FROM_LABEL" ok
  freeze_set rolled-back "$(label_version "$TO_LABEL")" "$why；已自动回到 $(label_version "$FROM_LABEL")"
  result_write rolled-back "$why"
  log "已回到 install 之前的版本：$(current_label)，迁移 $(db_version || echo '?')"
  log "结论：已自动回滚"
  exit 2
}

# 回不去时把服务起回来之后：等 readyz 判真的恢复了没有，都冻结、交运维（退出码 3）
recovered_or_frozen() { # <原因>
  local state
  if wait_ready; then state="现在装着的程序已重新起来、健康"; else state="已尝试起服务，仍不可用"; fi
  autostart_on
  freeze_set rollback-failed "$(label_version "${TO_LABEL:-}")" "$1；$state"
  journal_clear
  result_write operator "$1；$state"
  log "$state"
  log "结论：交运维"
  exit 3
}

# install 的自动回滚退不动迁移时：不只是起服务（目标版本的单元、nginx 可能还没装上，新程序会配旧单元），把目标版本的
# install.sh 再跑一遍（它幂等：迁满、装单元与主机文件、起服务），退出码 3 交运维。它也失败时最后把服务起起来，不留着停服
reinstall_target() {
  local tree="$1" rc=0
  log "$2（输出见上）：不留着停服，把这一版的 install.sh 再跑一遍" >&2
  mark_install_pending || true
  PANDORA_SKIP_NGINX="$SKIP_NGINX" PANDORA_ASSUME_YES=1 bash "$tree/deploy/install.sh" </dev/null || rc=$?
  hold_after_install "$tree" || rc=1
  if [ "$rc" != 0 ]; then
    start_services || true
    record auto-rollback "$TO_LABEL" "$FROM_LABEL" "failed: $2; reinstall target failed ($rc)"
    log "这一版的 install.sh 再跑也失败了（退出码 $rc，输出见上）：已尽量把服务起起来，程序与单元可能不是同一版，按 RUNBOOK 第 21 章处理" >&2
    recovered_or_frozen "$2；这一版的 install.sh 再跑也失败了，程序与单元可能不是同一版"
  fi
  record auto-rollback "$TO_LABEL" "$FROM_LABEL" "failed: $2; target reinstalled"
  recovered_or_frozen "$2；把这一版重新装上了"
}

# 续做（pandora-upgrade-resume.service：开机时在两个服务之前跑，升级单元失败时由 deploy.sh 起的单元的 OnFailure 跑）：
# 续做记录在说明上一次 upgrade、rollback、install 没做完（断电、单元被杀）。按记下的步骤与实际状态做完：
#   swap（还没起新版）、rollback  回到快照；rollback 照中断前定下的方式（rb=swap 只换程序，down 是确认过新版没服务过才退迁移）
#   swap 且 live=1、started      新版起过、可能已接收写入：不退迁移，把新版起回来，过了启动检查就算升级成功；起不来或
#                                反复崩溃时回到快照不丢数据才回，否则新版留着交运维
#   install                      还没起新版（live 空）回到上一版；起过就把这一版的 install.sh 再跑完、不退迁移
#   install-rollback             照中断前的结论（rb=down 才退迁移）回到上一版
#   快照不在                     用现在装着的程序迁满、起回来，冻结交运维
# 做完都写结果、发心跳；回不去就冻结（rollback-failed）
cmd_resume() {
  [ -f "$JOURNAL" ] || { log "没有续做记录，不用做什么"; exit 0; }
  ACTION=resume
  preflight
  MY_JOURNAL=1
  local step snap rb live tree
  step="$(env_value "$JOURNAL" step)"; snap="$(env_value "$JOURNAL" snap)"; rb="$(env_value "$JOURNAL" rb)"
  live="$(env_value "$JOURNAL" live)"; tree="$(env_value "$JOURNAL" tree)"
  local orig; orig="$(env_value "$JOURNAL" unit)"
  FROM_LABEL="$(env_value "$JOURNAL" from)"; TO_LABEL="$(env_value "$JOURNAL" to)"
  STARTED="$(env_value "$JOURNAL" started)"
  SKIP_NGINX="$(env_value "$JOURNAL" skip_nginx)"
  log "续做：上一次 $(env_value "$JOURNAL" action) ${FROM_LABEL} → ${TO_LABEL} 停在 $step${live:+（新版已起过或正在起）}${rb:+，回滚方式 $rb}"
  # 新版起过（live=1：起服务的命令发出去了，断电前它服务没服务过说不清）：按可能已接收写入处理，不退迁移
  if [ "$step" = swap ] && [ "$live" = 1 ]; then step=started; fi
  # install 的新版就绪过也记 started，但 install.sh 可能是失败退出的（就绪之后加固失败）：不凭启动检查判成功，
  # 照「install 中断、新版起过」核包、把这一版装完、不退迁移、交运维
  if [ "$step" = started ] && [ "$(env_value "$JOURNAL" action)" = install ]; then step=install; live=1; fi
  # 升级中断的结局（成功、自动回滚、失败）按原部署单元与 upgrade 记：面板机的拉取任务与签名回执按它们认。
  # 原单元已写过终局就不覆盖，只记续做单元
  if [ "$(env_value "$JOURNAL" action)" = upgrade ] && [[ "$orig" =~ ^[A-Za-z0-9][A-Za-z0-9_.@:-]{0,199}$ ]] \
      && [ ! -e "$STATE_DIR/results/$orig" ]; then
    UNIT_NAME="$orig" ACTION0=upgrade
  fi
  case "$step" in
    started)
      STARTED=1
      healthy_now || { start_services || true; }
      if wait_ready && watch_window; then
        autostart_on
        journal_clear
        record resume "$FROM_LABEL" "$TO_LABEL" "ok: startup checks passed"
        result_write ok "升级中断在启动检查期，续做时新版在跑、两次启动检查通过"
        log "结论：成功"; exit 0
      fi
      # 新版起不来或反复崩溃：回到快照不丢数据（迁移没变或只换程序）就回，否则新版留着交运维
      if [ -n "$snap" ] && [ -f "$snap/snapshot.env" ] && rollback_keeps_data "$snap"; then
        resume_rollback "$snap" "升级中断，新版起不来"
      fi
      recovered_or_frozen "升级中断，新版起过（不退迁移）" ;;
    swap | rollback)
      [ -n "$snap" ] && [ -f "$snap/snapshot.env" ] \
        || restart_current "续做记录里的快照 ${snap:-（空）} 不在，回不到 ${FROM_LABEL:-上一版}"
      resume_rollback "$snap" "升级中断（$step）" "$([ "$rb" = swap ] && echo swap)" ;;
    install-check)
      start_services || true
      recovered_or_frozen '安装预检中断，尚未更换程序或迁移' ;;
    install)
      # 停在跑某一版的 install.sh：起新版之前（live 空，只有确认过的先退迁移那一步）回到上一版；之后把这一版装完、不退迁移
      # 两份包都要与 install 开始时记下的一致：被换掉的包没经过礼品卡核对，不装
      GIFT_RECOVERY="$(env_value "$JOURNAL" recovery)"; TREE_SUMS="$(env_value "$JOURNAL" tree_sums)"
      journal_tree "$tree" "$TREE_SUMS" || die "这一版的包与 install 开始时核过的不一致（或续做记录没记它的摘要）：不装，未起服务，请值班核对"
      if [ "$live" = 1 ]; then
        STARTED=1
        reinstall_target "$tree" "install 中断，新版可能已起过、接收过写入，不退迁移"
      fi
      journal_tree "$(env_value "$JOURNAL" prev_tree)" "$(env_value "$JOURNAL" prev_sums)" \
        || die "回滚包与 install 开始时核过的不一致（或续做记录没记它的摘要）：不装，未起服务，请值班核对"
      install_rollback "$(env_value "$JOURNAL" prev_tree)" "$(env_value "$JOURNAL" prev_max)" "install 中断（$step），续做回到上一版" \
        "$tree" "$(env_value "$JOURNAL" floor)" ;;
    install-rollback)
      # rb=down：中断前已确认新版没服务过；keep：服务过（迁移没变才会走到这里）；没记的按服务过
      [ "$rb" = down ] && STARTED="" || STARTED=1
      local prev prev_max floor
      prev="$(env_value "$JOURNAL" prev_tree)"; prev_max="$(env_value "$JOURNAL" prev_max)"
      floor="$(env_value "$JOURNAL" floor)"
      GIFT_RECOVERY="$(env_value "$JOURNAL" recovery)"; TREE_SUMS="$(env_value "$JOURNAL" tree_sums)"
      # 回滚退不动迁移时会重装这一版：两份包都要与记下的一致
      if ! { [[ -n "$FROM_LABEL" && -n "$TO_LABEL" && "$prev_max" =~ ^[0-9]+$ && "$floor" =~ ^[0-9]+$ ]] \
          && journal_tree "$prev" "$(env_value "$JOURNAL" prev_sums)" && journal_tree "$tree" "$TREE_SUMS"; }; then
        die "install 回滚续做记录不全或回滚包校验失败，未停服，请值班核对"
      fi
      install_rollback "$prev" "$prev_max" "install 中断（$step），续做回到上一版" "$tree" "$floor" ;;
    *) die "续做记录的步骤认不出：$step" ;;
  esac
}
resume_rollback() { # <快照> <原因> [swap]
  ACTION=auto-rollback
  rollback_to "$1" auto "${3:-}"
  record auto-rollback "$TO_LABEL" "$FROM_LABEL" "ok (resumed)"
  freeze_set rolled-back "$TO_LABEL" "$2，续做回到了 $FROM_LABEL"
  result_write rolled-back "$2，续做回到了 $FROM_LABEL"
  log "结论：已自动回滚"; exit 2
}

cmd_status() {
  local s rec swap_from db
  MIGRATION_URL=""
  printf '程序：%s\n' "$(current_label)"
  db=$(db_version) || db=''
  printf '迁移：%s\n' "${db:-读不出}"
  for s in "${SERVICES[@]}"; do printf '%s：%s\n' "$s" "$(systemctl is-active "$s" 2>/dev/null || true)"; done
  if [ "$(install_record_sum)" = pending ]; then
    printf '安装记录：安装中（上一次 install 没完成，或回到了没有安装记录的旧版；下一次升级要走 install）\n'
  elif [ -f "$INSTALL_RECORD" ]; then
    printf '安装记录：有（sha256:%s）\n' "$(install_record_sum | cut -c1-12)"
  else
    printf '安装记录：没有（下一次升级要走 install）\n'
  fi
  printf '快照：\n'
  swap_from="$(env_value "$INSTALL_DIR/release.env" PANDORA_ROLLBACK_SWAP_FROM)"
  if [ -d "$SNAP_ROOT" ]; then
    for s in $(ls -1 "$SNAP_ROOT" | sort -r); do
      rec="$(env_value "$SNAP_ROOT/$s/snapshot.env" INSTALL_RECORD)"
      if [ "$(install_record_sum)" = pending ]; then rec='安装记录是「安装中」，回去要走 install'
      elif [ -z "$db" ] || ! gift_safe "$db" "$SNAP_ROOT/$s/bin/pandora" "$(env_value "$INSTALL_DIR/release.env" PANDORA_RECOVERY_SHA256)"; then
        rec='禁止回退（礼品卡兼容性未确认）'
      elif [ "${rec:-none}" = "$(install_record_sum)" ]; then
        rec='能 rollback'
        # 当前这一版发版时验证过快照那一版的程序（RUNBOOK 第 10 章）：回去只换程序、不退迁移
        [ -z "$swap_from" ] || [ "$swap_from" != "$(env_value "$SNAP_ROOT/$s/release.env" PANDORA_RELEASE_VERSION)" ] \
          || rec='能 rollback（只换程序，不退迁移）'
      else rec='之后用 install.sh 升过，回去要走 install'; fi
      printf '  %s  %s  迁移 %s  %s\n' "$s" "$(env_value "$SNAP_ROOT/$s/snapshot.env" FROM)" "$(env_value "$SNAP_ROOT/$s/snapshot.env" DB_VERSION)" "$rec"
    done
  fi
  if [ -f "$FREEZE" ]; then
    printf '冻结：%s %s（%s，%s）号 %s\n' "$(env_value "$FREEZE" kind)" "$(env_value "$FREEZE" version)" \
      "$(env_value "$FREEZE" reason)" "$(env_value "$FREEZE" at)" "$(env_value "$FREEZE" id)"
  else printf '冻结：没有\n'; fi
  [ ! -f "$JOURNAL" ] || printf '续做记录：有（%s 停在 %s，续做单元会接着做）\n' "$(env_value "$JOURNAL" action)" "$(env_value "$JOURNAL" step)"
  [ ! -f "$RESULT" ] || printf '最近一次结果：%s %s %s → %s %s（%s）\n' "$(env_value "$RESULT" unit)" "$(env_value "$RESULT" action)" \
    "$(env_value "$RESULT" from)" "$(env_value "$RESULT" to)" "$(env_value "$RESULT" result)" "$(env_value "$RESULT" reason)"
  printf '最近的历史：\n'
  [ ! -f "$HISTORY" ] || tail -n 10 "$HISTORY" | sed 's/^/  /'
}

ACTION0="${1:-}"
case "${1:-}" in
  upgrade) shift; cmd_upgrade "$@" ;;
  rollback) shift; cmd_rollback "$@" ;;
  install) shift; cmd_install "$@" ;;
  resume) cmd_resume ;;
  monitor) retire_monitor; log "后台严重故障检测已撤（2026-12-19）：停掉了旧定时器、删掉了旧记录，别的什么都没动" ;;
  status) cmd_status ;;
  *) echo "用法：upgrade.sh upgrade <vX.Y.Z> | rollback [快照名] | install <vX.Y.Z> | resume | status（见脚本头注释）" >&2; exit 64 ;;
esac
