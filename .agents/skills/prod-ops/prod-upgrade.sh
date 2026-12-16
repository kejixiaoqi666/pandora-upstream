#!/usr/bin/env bash
# 生产升级的统一入口（xiaobai 12-12 定）：面板升级与节点升级都从这里看、出计划、执行、继续。先出计划（只读）：目标版本、范围、
# 排除项、风险、阻塞原因，给一个计划号；apply 才动生产，动之前重新核对计划锁定的版本，变了就拒绝（不擅自换版）。
# 执行程序与别的路径共用：面板是 deploy.sh（面板机上的 upgrade.sh），节点是面板机上的 node-round.sh（点名升级是只有一步的轮次，
# 与全量轮次同一把锁、同一份记录）。面板升级只提供候选包；节点授权必须 plan nodes 再 apply。
#
#   prod-upgrade.sh status                              只读：面板生产版本与最新 Release；节点端按版本分组、哪些还没升与原因；
#                                                       轮次与健康闸、放量暂停、补升授权、暂不升名单、最近一次收轮；在跑的面板升级
#   prod-upgrade.sh plan panel <vX|latest> [--nodes hold]
#                                                       面板升到这一版；--nodes hold 先暂停节点放量和补升；
#                                                       带不在事务里的迁移的版本不上线（计划有阻塞，退出码 9；xiaobai 12-12 定：
#                                                       日常升级零人工确认，没有专项验证的就不上，不问用户）
#   prod-upgrade.sh plan nodes <名字或 id>… [--except <名字或 id>…] [--hold-rest]
#                                                       点名升这几台（名字取后台的服务器名，唯一包含就算）；--except 的写进暂不升名单
#                                                       （全量和补升也一直跳过，unskip 才放开）；--hold-rest 暂停放量和补升
#   prod-upgrade.sh plan nodes all [--paced [--follow]] [--except …] [--retry '<为什么>']
#                                                       --follow 授权持续错峰跟随后续新版；不带则开轮时取消持续授权
#                                                       普通发布加 --paced，试点照常，其余按北京时间每天两个时段错峰更新；紧急修复不加
#                                                       全量发布（开轮才解除暂停），成功后授权同一清单的补升；失败过一次要 --retry
#   prod-upgrade.sh apply <计划号>                       执行计划（两小时内出的）
#   prod-upgrade.sh resume                              继续上次没完成的：面板部署还在跑就跟到结束；节点在推进就报进度；
#                                                       不解除暂停、不生成节点计划、不换版重试
#   prod-upgrade.sh skip <名字或 id>… --why '<原因>'     写进暂不升名单（要下线、重装的机器）：全量和补升不挑，不计入自动
#                                                       排除的上限，还没跑这一轮版本的健康闸不判；只停升级，不出计划直接写
#   prod-upgrade.sh unskip <名字或 id>…                  移出暂不升名单
#   prod-upgrade.sh revert-clear <名字或 id>… --why '<原因>'
#                                                       移出待恢复清单（面板机定向退回的）：读不出退回目标、机器重装等查明不用再退的；
#                                                       值班在节点机上退好的不用这个，面板机核过四项会自己移出
#
# 退出码：0 正常；1 出错；2、3、4、6、10、11、12 照 deploy.sh（面板；11 冻结中、12 停止部署中，都什么都没动）；4 也是节点这边忙（面板升级或回滚正在跑，什么都没动，一分钟后再 apply）；3 节点有没升成或健康闸判坏、暂停（值班照 prod-ops 处理）；
# 6 夜里不开始（面板照 release.sh night，节点 22:40 到 08:00 不开新的一步）；7 旧版节点脚本取样不足；
# 8 计划锁定的版本变了，什么都没动：重新出计划给用户确认；9 计划有阻塞（打印了原因，没出计划号）；64 用法。
#
# 持续排除只有面板机上的暂不升名单一处（skip、unskip，或计划的 --except）。面板 apply 在 deploy.sh 之前先把本检出的 node-round.sh 推上面板机。
# 先跑 connect.sh（root）。面板升级照 prod-ops「发布」先把检出切到目标版本的标签。计划存在本 orb 的
# PANDORA_PROD_UPGRADE_STATE（缺省 .amp/in/orb-backup/prod-upgrade/），升级的记录在面板机上（node-round.sh 的 history.tsv、
# upgrade.sh 的历史），换 orb 不丢。
set -euo pipefail
export LC_ALL=C.UTF-8
here="$(cd "$(dirname "$0")" && pwd -P)"
repo="$(cd "$here/../../.." && pwd -P)"
export SSH_AUTH_SOCK="${SSH_AUTH_SOCK_PROD:-$HOME/.ssh/prod/agent.sock}"
state="${PANDORA_PROD_UPGRADE_STATE:-$repo/.amp/in/orb-backup/prod-upgrade}"
poll="${PANDORA_PROD_UPGRADE_POLL:-30}"
# 点名升级等每台结局的上限：面板机下一分钟下发，面板 13 分钟判超时，推进 20 分钟没结局就暂停
wait_max="${PANDORA_PROD_UPGRADE_WAIT:-1500}"
tool=/var/lib/pandora-upgrade/tool
uuid_re='^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
thread_ref="${AMP_CURRENT_THREAD_ID:-}"
[[ "$thread_ref" =~ ^T-[A-Za-z0-9-]+$ ]] || thread_ref=-

say() { printf '%s\n' "$*"; }
die() { printf 'prod-upgrade: %s\n' "$1" >&2; exit "${2:-1}"; }
bj() { TZ=Asia/Shanghai date -d "@$1" '+%m-%d %H:%M'; }
# 北京时间 22:40 到 08:00 节点不开新的一步（与 node-round.sh 的 daytime 同值）
# PANDORA_RELEASE_BJ_TIME=HH:MM 只给测试固定钟点（与 release.sh 同一个变量）
node_night() { local hm; hm="${PANDORA_RELEASE_BJ_TIME:-$(TZ=Asia/Shanghai date +%H:%M)}"; hm="${hm/:/}"; [ "$((10#$hm))" -ge 2240 ] || [ "$((10#$hm))" -lt 800 ]; }

# shellcheck source=push-tool.sh
. "$here/push-tool.sh"
round_sh() { ssh prod "bash $tool/node-round.sh $*"; }
# 面板机上的 node-round.sh 只经发版换新：发布包带它、面板机的 tick 换上包里的（script_sync），再加 apply 面板升级时
# 从正好在目标标签上的检出推一次（push_round 只有 apply_panel 调）。别的子命令（status、plan、节点的 apply、stop、resume）
# 用面板机上已有的那份，不推：12-12 停在 dev 的检出跑只读的 status 把没发版的脚本推上了生产，之后停在 main 的检出跑 status
# 又因「面板机上的比检出新」被拒、退出
push_round() {
  push_tool "$here/node-round.sh" || die "没传 node-round.sh（原因见上）：检出要正好在目标版本的标签上"
  # 原子换脚本不影响已经加载旧函数的进程。等本次 tick 退出后，新启动的才一定读到新脚本。
  ssh prod 'for i in $(seq 1 120); do
    state=$(systemctl show -p ActiveState --value pandora-node-gate.service) || exit 1
    case "$state" in
      inactive|failed) exit 0 ;;
      activating|active|deactivating|reloading) sleep 1 ;;
      *) exit 1 ;;
    esac
  done; exit 1' || die '未能确认旧节点定时任务已退出，未部署面板'
}

#--- 生产现状：读进全局变量 ---
declare -A R=()
SERVERS='' MAN_VER='' MAN_SERIAL='' MAN_SHA='' PANEL_VER='' UNIT=''
load_round() {
  local out k v
  R=()
  # --ro：只读，不顺手起节点定时器（旧脚本可能自己开轮）
  out="$(round_sh status --ro)" || die "读不出轮次状态（node-round.sh status）"
  while IFS='=' read -r k v; do [ -z "$k" ] || R[$k]="$v"; done <<<"$out"
}
# 面板发布包里的节点端（轮次进行中是轮次锁定的那份）、面板生产版本、在跑的面板升级单元、全部服务器（pandora fleet servers 的 12 列）
load_prod() {
  local out rc=0
  out="$(ssh prod 'sed -n "s/^PANDORA_RELEASE_VERSION=//p" /opt/pandora/release.env 2>/dev/null | head -n 1
    sha256sum /opt/pandora/pdnd-dist/pdnd-manifest.json 2>/dev/null | cut -c1-64
    tr -d "\n" </opt/pandora/pdnd-dist/pdnd-manifest.json 2>/dev/null; echo
    systemctl list-units --plain --no-legend --state=activating,active "pandora-upgrade-*" 2>/dev/null | sed -n "s/^\(pandora-upgrade-[0-9TZ]*\)\.service.*/\1/p" | tail -n 1')" \
    || die "读不出面板机的现状：先跑 connect.sh"
  PANEL_VER="$(sed -n 1p <<<"$out")"
  MAN_SHA="$(sed -n 2p <<<"$out")"
  MAN_VER="$(sed -n 3p <<<"$out" | jq -r '.version // empty' 2>/dev/null || true)"
  MAN_SERIAL="$(sed -n 3p <<<"$out" | jq -r '.serial // empty' 2>/dev/null || true)"
  UNIT="$(sed -n 4p <<<"$out")"
  # 清单里的值要拼进面板机上的命令（node-round.sh manual/start --pin）：不合规的当读不到（计划会阻塞），不往下传
  [[ "$MAN_VER" =~ ^[A-Za-z0-9._-]+$ ]] && [[ "$MAN_SERIAL" =~ ^[0-9]+$ ]] && [[ "$MAN_SHA" =~ ^[0-9a-f]{64}$ ]] || MAN_VER='' MAN_SERIAL=''
  [[ "$UNIT" =~ ^pandora-upgrade-[0-9]{8}T[0-9]{6}Z$ ]] || UNIT=''
  [[ "$PANEL_VER" =~ ^v[A-Za-z0-9._-]+$ ]] || PANEL_VER=''

  SERVERS="$(ssh prod /opt/pandora/bin/pandora fleet servers)" || rc=$?
  [ "$rc" = 0 ] || die "读不出服务器列表（pandora fleet servers 退出码 $rc$([ "$rc" != 4 ] || echo '：面板没在跑或正在重启，过一两分钟再跑')）"
}
name_of() { awk -F '\t' -v id="$1" '$1 == id { print $2; f = 1 } END { if (!f) print substr(id, 1, 8) }' <<<"$SERVERS"; }
names_of() { local id out=(); for id in $(tr ',' ' ' <<<"$1"); do out+=("$(name_of "$id")"); done; local IFS='、'; printf '%s' "${out[*]}"; }
skip_list() { tr ',' '\n' <<<"${R[SKIP_IDS]:-}" | grep -E "$uuid_re" || true; }
kind_name() { case "$1" in manual) echo 点名升级 ;; catchup) echo 补升 ;; *) echo 全量发布 ;; esac; }
mode_error='面板机的轮次脚本未声明 RELEASE_MODE=explicit，可能自动开轮：先随面板升级轮次脚本，再出节点计划'
explicit_release() { [ "${R[RELEASE_MODE]:-}" = explicit ]; }
supports_follow() { [[ ${R[FOLLOW]:-} =~ ^[01]$ ]]; }
follow_error='面板机上的节点轮次脚本不支持 --follow（状态须有 FOLLOW=0 或 FOLLOW=1），请先升级面板'
last_full_matches() {
  [ -n "$MAN_VER" ] && [ "${R[LAST_VERSION]:-}" = "$MAN_VER" ] && [ "${R[LAST_SERIAL]:-}" = "$MAN_SERIAL" ] && [ "${R[LAST_MANIFEST_SHA]:-}" = "$MAN_SHA" ]
}
freeze_desc() { printf '%s %s（冻结号 %s%s）' "${R[FREEZE_KIND]:-?}" "${R[FREEZE_VERSION]:-}" "${R[FREEZE_ID]:-?}" "${R[FREEZE_REASON]:+，${R[FREEZE_REASON]}}"; }

# resolve <名字或 id>…：打印 id，一行一个（去重）。id 要在列表里；名字先全等、再按包含（不分大小写）只认唯一的一台
resolve() {
  local a ids=() m n
  for a in "$@"; do
    if [[ "$a" =~ $uuid_re ]]; then
      awk -F '\t' -v id="$a" '$1 == id { f = 1 } END { exit !f }' <<<"$SERVERS" || die "没有这台服务器：$a" 1
      ids+=("$a"); continue
    fi
    m="$(awk -F '\t' -v q="$a" '$2 == q { print $1 }' <<<"$SERVERS")"
    [ -n "$m" ] || m="$(awk -F '\t' -v q="$(tr '[:upper:]' '[:lower:]' <<<"$a")" 'index(tolower($2), q) { print $1 }' <<<"$SERVERS")"
    n="$(grep -c . <<<"$m" || true)"
    [ "$n" != 0 ] || die "没有名字里带「$a」的服务器（prod-upgrade.sh status 看全部）" 1
    [ "$n" = 1 ] || die "「$a」对上了 $n 台：$(while read -r x; do printf '%s（%s） ' "$(name_of "$x")" "${x:0:8}"; done <<<"$m")：写得更具体些，或用 id" 1
    ids+=("$m")
  done
  printf '%s\n' "${ids[@]}" | awk '!seen[$0]++'
}

#--- 计划文件：KEY=VALUE，逐键读（不 source）---
kv() { [ -f "$1" ] || return 0; awk -v k="$2" 'index($0, k "=") == 1 { v = substr($0, length(k) + 2) } END { print v }' "$1"; }
new_plan() { # KEY=VALUE…：写计划，打印计划号
  local id
  id="p$(date +%m%d%H%M)$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')"
  install -d -m 0700 "$state"
  printf '%s\n' "CREATED=$(date +%s)" "THREAD=$thread_ref" "$@" >"$state/$id.env"
  printf '%s' "$id"
}

# 计划的版式：标题、目标、范围、排除、之后、风险、阻塞。阻塞非空时不出计划号，退出码 9
RISKS=() BLOCKS=()
print_plan() { # <标题> <目标> <范围> <排除> <之后>
  say "== $1 =="
  say "目标版本：$2"
  say "范围：$3"
  say "排除：${4:-无}"
  [ -z "${5:-}" ] || say "之后：$5"
  if [ ${#RISKS[@]} -gt 0 ]; then say "风险："; printf '  - %s\n' "${RISKS[@]}"; else say "风险：无"; fi
  if [ ${#BLOCKS[@]} -gt 0 ]; then say "阻塞："; printf '  - %s\n' "${BLOCKS[@]}"; else say "阻塞：无"; fi
}
finish_plan() { # KEY=VALUE…
  local id
  if [ ${#BLOCKS[@]} -gt 0 ]; then say "结论：有阻塞，没出计划号；处理完再出一次计划"; exit 9; fi
  id="$(new_plan "$@")"
  say "计划号：$id（两小时内有效）"
  say "结论：给用户看上面的计划，同意后跑 prod-upgrade.sh apply $id"
}

#--- status ---
latest_release() { gh release view --json tagName -q .tagName 2>/dev/null || true; }

# 节点端按版本分组，还没升到发布包里那一版的逐台列出（名字、版本、在线、能不能升、在不在暂不升名单）
print_nodes() {
  local skips
  skips="$(skip_list | paste -sd, -)"
  say "节点端：候选包 ${MAN_VER:-读不到}（发版序号 ${MAN_SERIAL:-?}，清单 ${MAN_SHA:0:12}）"
  if ! explicit_release; then
    say "注意：$mode_error"
  else
    if [ "${R[FOLLOW]:-}" = 1 ]; then
      if [ -n "${R[PAUSE_AT]:-}" ]; then say '持续跟随已登记；暂停优先，暂停期间不开新轮、不补升。'
      else say '持续跟随已登记；满足安全条件时自动错峰跟随后续新版。'; fi
    else
      say '面板升级不开节点轮次；发布节点须先 prod-upgrade.sh plan nodes，再 apply。点名不授权补升。'
    fi
    if last_full_matches; then
      say '候选包与上次显式全量成功的清单一致；仅在未暂停且满足安全条件时补升。'
    else
      say '当前候选包未授权补升：没有与此清单一致的显式全量成功记录。'
    fi
  fi
  awk -F '\t' '{ c[$4]++ } END { for (v in c) printf "  %s：%d 台\n", v, c[v] }' <<<"$SERVERS" | sort
  awk -F '\t' -v v="$MAN_VER" -v skips="$skips" '
    BEGIN { n = split(skips, s, ","); for (i = 1; i <= n; i++) sk[s[i]] = 1 }
    $4 != v {
      why = ($3 == "offline" ? "离线" : ($7 == "available" ? "可升" : $7))
      if ($1 in sk) why = why "，在暂不升名单里"
      if ($9 != "-" && $9 != "succeeded") why = why "，最近一次升级 " $9 ($10 == "-" ? "" : " " $10)
      line[++k] = sprintf("  %s（%s）：%s", $2, $4, why)
    }
    END { if (k) { printf "还没升到 %s 的 %d 台：\n", v, k; for (i = 1; i <= k; i++) print line[i] } else print "全部服务器都已是 " v }' <<<"$SERVERS"
}

print_round() {
  if [ "${R[ROUND]:-}" = active ]; then
    local kind="${R[KIND]:-auto}" w="${R[WAVE]:-0}"
    printf '轮次：%s，节点端 %s，%s，%s 开始\n' "$(kind_name "$kind")" "${R[VERSION]:-?}" \
      "$(case "$kind" in manual | catchup) names_of "${R[MANUAL_IDS]:-}" ;; *) echo "第 $w 步" ;; esac)" "$(bj "${R[STARTED]:-0}")"
    if [ "$w" != 0 ] && [ -z "${R[WAVE${w}_DONE]:-}" ]; then
      say "  正在下发、等每台的结局：$(tr ',' '\n' <<<"${R[SENT]:-}" | awk -F: 'NF == 2' | while IFS=: read -r i s; do printf '%s %s；' "$(name_of "$i")" "$s"; done)"
    fi
    [ -z "${R[GATE_PROBLEMS]:-}" ] || say "  问题：${R[GATE_PROBLEMS]}"
    [ "${R[GATE_AUTO_PROBE]:-}" != 1 ] || say '  单台真连不通，恢复后自动继续，无需 round-resume'
    [ "${R[GATE_WAIT_PANEL]:-}" != 1 ] || say '  收轮等待面板释放升级锁，下一分钟自动重查'
  else
    say "轮次：没有在进行的"
  fi
  [ "${R[PACED]:-}" != 1 ] || say '本轮错峰更新'
  [ "${R[LAST_PACED]:-}" != 1 ] || say '上次全量错峰更新'
  if [ -n "${R[PACED_WAIT]:-}" ]; then
    local server epoch
    say '等待错峰，最早更新时间（北京时间）：'
    while IFS=: read -r server epoch; do
      printf '  %s：%s\n' "$(name_of "$server")" "$(bj "$epoch")"
    done < <(tr ',' '\n' <<<"${R[PACED_WAIT]}")
  fi
  [ -z "${R[MARKER_KIND]:-}" ] || say "变更标记：${R[MARKER_KIND]}，最晚到 $(bj "${R[MARKER_UNTIL]:-0}")"
  [ -z "${R[FREEZE_ID]:-}" ] || say "冻结：$(freeze_desc)：面板不升新版、节点不开轮也不开新的一步，解冻照 prod-ops"
  [ -z "${R[PAUSE_AT]:-}" ] || say "节点放量和补升已暂停（$(bj "${R[PAUSE_AT]}") 起${R[PAUSE_WHY]:+，${R[PAUSE_WHY]}}），不影响点名升级"
  [ -z "${R[SKIP_IDS]:-}" ] || say "暂不升名单：$(names_of "${R[SKIP_IDS]}")"
  [ -z "${R[SKIP_AUTO_IDS]:-}" ] || say "  其中程序自动排除（恢复正常 30 分钟且真连复核通过后自动放开）：$(names_of "${R[SKIP_AUTO_IDS]}")"
  [ -z "${R[SKIP_SCOPE_IDS]:-}" ] || say "  全部线路被探测站明确排除：$(names_of "${R[SKIP_SCOPE_IDS]}")"
  [ -z "${R[SKIP_PROBE_IDS]:-}" ] || say "  升前真连失败或缺样：$(names_of "${R[SKIP_PROBE_IDS]}")"
  [ -z "${R[CATCHUP_IDS]:-}" ] || say "补升候选（已自动放开，不代表已授权）：$(names_of "${R[CATCHUP_IDS]}")"
  [ -z "${R[SCRIPT_STALE]:-}" ] || say "节点轮次脚本比面板发布包里的旧：面板机在换（换上之前不开轮）"
  [ -z "${R[REVERT_IDS]:-}" ] || say "待恢复清单（面板机在定向退回、核对四项）：$(names_of "${R[REVERT_IDS]}")"
  if [ -n "${R[REVERT_GAVEUP]:-}" ]; then
    local g
    while IFS= read -r g; do
      [ -z "$g" ] || say "  退不回来、交值班：$(name_of "${g%%:*}")：${g#*:}"
    done <<<"$(tr ';' '\n' <<<"${R[REVERT_GAVEUP]}")"
  fi
  if [ -n "${R[REVERT_LOG]:-}" ]; then
    local rv
    say "面板机最近的定向退回："
    for rv in $(tr ',' ' ' <<<"${R[REVERT_LOG]}"); do
      printf '  %s %s %s\n' "$(bj "${rv%%:*}")" "$(name_of "$(cut -d: -f2 <<<"$rv")")" \
        "$(case "${rv##*:}" in ok) echo 已恢复 ;; gaveup) echo 退不回来、交值班 ;; add) echo 开始退回 ;; *) echo "${rv##*:}" ;; esac)"
    done
  fi
  if [ -n "${R[SKIP_LOG]:-}" ]; then
    local ev
    say "程序最近的排除与放开："
    for ev in $(tr ',' ' ' <<<"${R[SKIP_LOG]}"); do
      printf '  %s %s %s\n' "$(bj "${ev%%:*}")" "$(case "$(cut -d: -f2 <<<"$ev")" in add) echo 自动排除 ;; *) echo 自动放开 ;; esac)" "$(names_of "${ev##*:}")"
    done
  fi
  [ -z "${R[FAILED_SERIALS]:-}" ] || say "失败过的节点端发版序号：${R[FAILED_SERIALS]}"
  local result=失败
  if [ "${R[HIST_RESULT]:-}" = ok ]; then
    result=成功
    if [ "${R[HIST_KIND]:-}" = manual ] && [ -n "${R[HIST_UNVERIFIED]:-}" ]; then result=部分完成; fi
  elif [ "${R[HIST_RESULT]:-}" = unsent ]; then result='未下发，需重新出计划'
  elif [ "${R[HIST_RESULT]:-}" = replaced ]; then result='已接替，原任务独立对账'
  elif [[ ${R[HIST_WHY]:-} == 主动结束（* ]]; then result=主动结束; fi
  [ -z "${R[HIST_ENDED]:-}" ] || printf '最近一次收轮：%s %s，%s，%s 台，%s%s\n' "$(kind_name "${R[HIST_KIND]}")" \
    "${R[HIST_VERSION]}" "$result" "$(tr ',' '\n' <<<"${R[HIST_IDS]:-}" | grep -c . || true)" \
    "$(bj "${R[HIST_ENDED]}")" "${R[HIST_WHY]:+（${R[HIST_WHY]}）}"
  print_unverified 本轮
  print_unverified 上轮 HIST_
  if [ "${R[HIST_RESULT]:-}" != replaced ] && [ -n "${R[HIST_ENDED]:-}" ] && [ -n "${R[HIST_STILL_NEW]+x}" ]; then
    local cnt; cnt() { case "$1" in '?') echo '读不出' ;; '') echo 0 ;; *) tr ',' '\n' <<<"$1" | grep -c . ;; esac; }
    say "  收轮时：实际升了 $(cnt "${R[HIST_INSTALLED]:-}") 台，还在新版 $(cnt "${R[HIST_STILL_NEW]}") 台，退回了 $(cnt "${R[HIST_REVERTED]:-}") 台$([ -z "${R[HIST_REVERTED]:-}" ] || [ "${R[HIST_REVERTED]}" = '?' ] || echo "（$(names_of "${R[HIST_REVERTED]}")）")，没升 $(cnt "${R[HIST_NOT_UPGRADED]:-}") 台"
  fi
}

print_unverified() {
  local prefix=${2:-} id waiting='' unchecked=''
  [ -n "${R[${prefix}UNVERIFIED]:-}" ] || return 0
  for id in $(tr ',' ' ' <<<"${R[${prefix}UNVERIFIED]}"); do
    # 升前没进批次的和升后尚未核验的分开列。收轮后用没升名单核对。
    if [ "${R[${prefix}KIND]:-}" = manual ] && {
      { [ -z "$prefix" ] && [[ ,${R[WAVE1_IDS]:-}, != *",$id,"* ]]; } ||
      { [ -n "$prefix" ] && [[ ,${R[HIST_NOT_UPGRADED]:-}, == *",$id,"* ]]; }
    }; then
      waiting+="${waiting:+,}$id"
    else
      unchecked+="${unchecked:+,}$id"
    fi
  done
  [ -z "$waiting" ] || say "${1}升前真连失败或缺样，未下发：$(names_of "$waiting")。本次点名不自动补升。"
  [ -z "$unchecked" ] || say "${1}真连未核验：$(names_of "$unchecked")"
}

cmd_status() {
  local latest pf
  load_prod; load_round
  latest="$(latest_release)"
  say "面板：生产 ${PANEL_VER:-读不出}；最新 Release ${latest:-读不到（gh 没登录？）}$([ -z "$latest" ] || [ "$latest" != "$PANEL_VER" ] || echo '，已是最新')"
  pf="$(pauses)"
  say "暂停：出包 $(pause_word RELEASE_PAUSED "$pf")；部署 $(pause_word DEPLOY_PAUSED "$pf")；节点放量 $([ -n "${R[PAUSE_AT]:-}" ] && echo 停着 || echo 未暂停)"
  [ -z "$UNIT" ] || say "面板升级在跑：$UNIT（resume 跟到结束）"
  print_nodes
  print_round
  [ -z "${R[CANCEL_WHY]:-}" ] || die '主动收轮未完成，核对 round-status 后用原 round-end 续做' 3
  case "${R[GATE_VERDICT]:-}" in
    bad | hold) say "结论：健康闸$([ "${R[GATE_VERDICT]}" = bad ] && echo 判坏 || echo 暂停)了，值班线程照 prod-ops「节点在线升级」处理"; exit 3 ;;
  esac
  [ -z "${R[REVERT_GAVEUP]:-}" ] || { say "结论：有节点退不回来，值班线程照 prod-ops「节点在线升级」的待恢复清单处理"; exit 3; }
  say "结论：正常"
}

# 控制接口版本：本检出 deploy.sh 的 CONTROL_API（计划记下，apply 前与面板机持锁后各核一次）
control_api() { sed -n 's/^CONTROL_API=\([0-9][0-9]*\)$/\1/p' "$here/deploy.sh" | head -n 1; }
# 三档暂停里的两档（出包、部署）读 dev 上的 .github/auto-release.env（deploy.sh paused 现取）；读不到打空
pauses() { bash "$here/deploy.sh" paused 2>/dev/null || true; }
pause_word() { case "$2" in *"$1=1"*) echo 停着 ;; *"$1=0"*) echo 照常 ;; *) echo 读不出 ;; esac; }

#--- plan nodes ---
replace=''
node_target() {
  replace=''
  if [[ ${R[REPLACEMENT]:-} =~ ^([a-f0-9]{64})\ ([A-Za-z0-9._-]+)\ ([0-9]+)\ ([a-f0-9]{64})$ ]]; then
    replace=${BASH_REMATCH[1]} MAN_VER=${BASH_REMATCH[2]} MAN_SERIAL=${BASH_REMATCH[3]} MAN_SHA=${BASH_REMATCH[4]}
  fi
}

node_blocks() {
  explicit_release || BLOCKS+=("$mode_error")
  [ -n "$MAN_VER" ] && [ -n "$MAN_SERIAL" ] && [[ "$MAN_SHA" =~ ^[0-9a-f]{64}$ ]] || BLOCKS+=("面板发布包里读不出节点端（pdnd-manifest.json），不能在线升级（RUNBOOK 第 17 章）")
  if [ -n "$replace" ]; then
    RISKS+=("接替已撤回的 ${R[VERSION]}，在途机器等原任务结束后再按新授权核对")
  elif [ "${R[ROUND]:-}" = active ]; then
    BLOCKS+=("已有一轮在进行（$(kind_name "${R[KIND]:-auto}")$([ "${R[KIND]:-auto}" != auto ] || echo "第 ${R[WAVE]:-?} 步")，节点端 ${R[VERSION]:-?}）：等它收轮（status 看进度）")
  fi
  [ -z "${R[FREEZE_ID]:-}" ] || BLOCKS+=("冻结中：$(freeze_desc)：节点不开轮，解冻后再出计划")
  [ -z "${R[SCRIPT_STALE]:-}" ] || BLOCKS+=("面板机上的节点轮次脚本比面板发布包里的旧：面板机一分钟内自己换上，之后再出计划")
  [ -z "${R[REVERT_IDS]:-}" ] || BLOCKS+=("待恢复清单还有 $(names_of "${R[REVERT_IDS]}")：面板机退完、核对完再开轮（status 看进度）")
  [ "${R[MARKER_KIND]:-}" != panel ] || BLOCKS+=("面板正在升级（变更标记最晚到 $(bj "${R[MARKER_UNTIL]:-0}")）：面板部署完成再升节点")
  [ -z "$UNIT" ] || BLOCKS+=("面板升级 $UNIT 还在跑：等它结束（resume 跟着）")
}
failed_count() { tr ',' '\n' <<<"${R[FAILED_SERIALS]:-}" | grep -cx "$MAN_SERIAL" || true; }
except_note() {
  [ -z "$1" ] || printf '%s（写进暂不升名单：全量和补升一直跳过，unskip 才放开）' "$(names_of "$1")"
}

plan_nodes() {
  local picks=() excepts=() hold_rest='' retry='' all='' ids except id row others serial_fails same full_kind=nodes-full follow=''
  while [ $# -gt 0 ]; do
    case "$1" in
      --except) shift; while [ $# -gt 0 ] && [[ "$1" != --* ]]; do excepts+=("$1"); shift; done ;;
      --hold-rest) hold_rest=1; shift ;;
      --paced) full_kind=nodes-paced; shift ;;
      --follow) follow=1; shift ;;
      --retry) retry="${2:-}"; [[ -n $retry && $retry != --* ]] || die "--retry 要写明上一次为什么不是版本的错" 64; shift 2 ;;
      --*) die "不认识的参数：$1" 64 ;;
      all) all=1; shift ;;
      *) picks+=("$1"); shift ;;
    esac
  done
  [ -n "$all" ] || [ ${#picks[@]} -gt 0 ] || die "要点名（名字或 id），或 all" 64
  [ -z "$all" ] || [ ${#picks[@]} = 0 ] || die "all 与点名不能一起用" 64
  [ -n "$all" ] || [ "$full_kind" != nodes-paced ] || die '--paced 只用于 plan nodes all' 64
  [ -z "$follow" ] || [ "$full_kind" = nodes-paced ] || die '--follow 只用于 plan nodes all --paced' 64
  load_prod; load_round
  except=''
  [ ${#excepts[@]} = 0 ] || except="$(resolve "${excepts[@]}" | paste -sd, -)"
  node_target
  node_blocks
  serial_fails="$(failed_count)"
  local target="$MAN_VER（发版序号 $MAN_SERIAL，清单 ${MAN_SHA:0:12}）"

  if [ -n "$all" ]; then
    [ -z "$hold_rest" ] || die "all 不能带 --hold-rest" 64
    if [ "$serial_fails" -ge 2 ]; then BLOCKS+=("这个节点端失败过 $serial_fails 次，不再升它：等修复发出更新的节点端")
    elif [ "$serial_fails" = 1 ] && [ -z "$retry" ]; then BLOCKS+=("这个节点端上一轮失败过：查明那次不是版本的错（误判、工具问题）后带 --retry '<为什么>' 重试一次")
    fi
    [ "${R[LAST_SERIAL]:-}" != "$MAN_SERIAL" ] || BLOCKS+=("这个发版序号已经全量升过一轮（${R[LAST_VERSION]:-}），剩下的用点名升级")
    others="$(awk -F '\t' -v v="$MAN_VER" '$4 != v { print $1 }' <<<"$SERVERS" | grep -vxF -f <({ skip_list; tr ',' '\n' <<<"$except"; } | grep . || echo x) || true)"
    [ -n "$others" ] || BLOCKS+=("没有要升的服务器（除去暂不升名单都已是 $MAN_VER）")
    [ -z "$retry" ] || RISKS+=("重试上一轮失败过的节点端（$retry）：只许这一次")
    RISKS+=("试点一台，连续两次检查正常再升其余在线可升级服务器，逐台记录安装结果")
    if [ "$full_kind" = nodes-paced ]; then RISKS+=('试点照常，其余服务器按北京时间每天两个时段错峰更新')
    else RISKS+=('紧急全量，不等错峰时段。普通发布建议加 --paced'); fi
    node_night && RISKS+=("现在是夜里，面板机 08:00 以后才开第 1 步")
    local policy='取消持续跟随授权；全量成功后只授权同一份清单的补升'
    if [ -n "$follow" ]; then
      supports_follow || BLOCKS+=("$follow_error")
      full_kind=nodes-paced-follow
      policy='授权持续跟随：后续面板带来的新版节点端满足安全条件时自动错峰全量发布，不再逐版确认'
    fi
    print_plan "全量发布节点" "$target" "$(grep -c . <<<"$others" || true) 台还没升：$(names_of "$(paste -sd, <<<"$others")")" \
      "$(except_note "$except")" "apply 开轮时解除暂停，$policy；暂停期间不自动开轮、不补升"
    finish_plan "KIND=$full_kind" "VERSION=$MAN_VER" "SERIAL=$MAN_SERIAL" "SHA=$MAN_SHA" "REPLACE=$replace" "EXCEPT=$except" "RETRY=$(tr -d '\n=' <<<"$retry")"
    return
  fi

  ids="$(resolve "${picks[@]}")"
  [ "$(grep -c . <<<"$ids")" -le 50 ] || die "一次最多点 50 台" 64
  for id in $ids; do
    row="$(awk -F '\t' -v id="$id" '$1 == id' <<<"$SERVERS")"
    IFS=$'\t' read -r _ nm on ver _ _ avail tgt _ _ _ _ <<<"$row"
    [[ ,$except, != *",$id,"* ]] || BLOCKS+=("$nm 既被点名又在 --except 里")
    ! skip_list | grep -qxF "$id" || BLOCKS+=("$nm 在暂不升名单里：用户确认要升就先 prod-upgrade.sh unskip $nm")
    [ "$on" = online ] || BLOCKS+=("$nm 离线")
    if [ "$ver" = "$MAN_VER" ]; then BLOCKS+=("$nm 已经是 $MAN_VER，从名单里去掉")
    elif [ -n "$replace" ] && [ "$avail" = version_withdrawn ]; then :
    elif [ "$avail" != available ]; then BLOCKS+=("$nm 现在不能在线升级（$avail，原因码见 RUNBOOK 第 17 章）")
    elif [ "$tgt" != "$MAN_VER" ]; then BLOCKS+=("$nm 可升到的是 $tgt，不是发布包里的 $MAN_VER：pdnd-dist 不一致，交 xiaobai")
    fi
  done
  node_night && BLOCKS+=("现在是北京时间夜里（22:40 到 08:00 不开新的一步）：08:00 以后再出计划")
  [ "$serial_fails" = 0 ] || RISKS+=("这个节点端（发版序号 $MAN_SERIAL）失败过 $serial_fails 次：人点的名照升")
  same="$(awk -F '\t' -v v="$MAN_VER" '$4 != v && $4 != "-" { print $4 }' <<<"$SERVERS" | sort -u | awk '{printf "%s%s", (NR > 1 ? "、" : ""), $0}')"
  [ -z "$same" ] || RISKS+=("升完后节点端版本并存：点名的这几台 $MAN_VER，其余还有 $same")
  RISKS+=("分批下发，升前真连失败或缺样的暂不发。等安装结果（至多 20 分钟），没升成的节点自己装回旧版")
  local after='只升点名的服务器，不授权补升，不扩大到其余服务器'
  if [ -n "$hold_rest" ]; then after+='；开轮时暂停放量和补升'
  elif [ -n "${R[PAUSE_AT]:-}" ]; then after+='；保留现有暂停'
  elif [ "${R[FOLLOW]:-}" = 1 ]; then after+='；此前的持续跟随授权仍有效（要暂停加 --hold-rest）'
  elif last_full_matches; then after+='；此前全量成功的补升授权仍有效（要暂停加 --hold-rest）'; fi
  print_plan "点名升级节点" "$target" "$(grep -c . <<<"$ids") 台：$(for id in $ids; do printf '%s（%s → %s）、' "$(name_of "$id")" "$(awk -F '\t' -v id="$id" '$1 == id { print $4 }' <<<"$SERVERS")" "$MAN_VER"; done | sed 's/、$//')" \
    "$(except_note "$except")" "$after"
  finish_plan KIND=nodes-manual "VERSION=$MAN_VER" "SERIAL=$MAN_SERIAL" "SHA=$MAN_SHA" "REPLACE=$replace" "IDS=$(paste -sd, <<<"$ids")" "EXCEPT=$except" "HOLD_REST=$hold_rest"
}

#--- plan panel ---
RELEASE_SH="$repo/.agents/skills/release/release.sh"
# 发布包的指纹：面板机那个架构的包内 SHA256SUMS 的 sha256，即 Release 附件 <包>.manifest.sha256 里的那个值
# （get.sh 照它核解好的目录，upgrade.sh 的 expect_plan 持锁后再核）；读不到为空
panel_arch() { case "$(ssh prod uname -m)" in x86_64) echo amd64 ;; aarch64 | arm64) echo arm64 ;; *) echo unknown ;; esac; }
sums_digest() { # <版本> <架构>
  gh release download "$1" -p "pandora-panel_${1}_linux_${2}.tar.gz.manifest.sha256" -O - 2>/dev/null \
    | awk 'NR == 1 && $1 ~ /^[0-9a-f]{64}$/ && $2 == "SHA256SUMS" { print $1 }' || true
}

plan_panel() {
  local want="${1:-}" hold='' target tag_commit diff verdict mode sums arch node_changed nrc=0 night_line
  shift || true
  while [ $# -gt 0 ]; do
    case "$1" in
      --nodes) [ "${2:-}" = hold ] || die "--nodes 只认 hold" 64; hold=1; shift 2 ;;
      *) die "不认识的参数：$1" 64 ;;
    esac
  done
  [ -n "$want" ] || die "plan panel <vX|latest>" 64
  load_prod; load_round
  git -C "$repo" fetch -q origin --tags 2>/dev/null || die "git fetch 标签失败"
  if [ "$want" = latest ]; then
    want="$(latest_release)"; [ -n "$want" ] || die "读不到最新 Release（gh 登录了吗）"
  fi
  [[ "$want" =~ ^v[0-9][A-Za-z0-9._-]*$ ]] || die "版本号不合规：$want" 64
  [ -n "$PANEL_VER" ] || die "读不出生产现在的面板版本（/opt/pandora/release.env）"
  if [ "$want" = "$PANEL_VER" ]; then say "生产已经是 $want，不用升"; say "结论：没有要做的"; exit 0; fi
  target="$want"
  diff="$(bash "$RELEASE_SH" diff "$PANEL_VER" "$target" 2>&1)" || die "出不了 $PANEL_VER → $target 的摘要：$(tail -n 3 <<<"$diff")"
  verdict="$(grep '^迁移升级：' <<<"$diff" | tail -n 1 || true)"
  # 生产跳过了版本时按顺序先升紧挨着生产的那一版（release skill「迁移升级」），这一份计划只管这一步
  if [[ "$verdict" == 迁移升级：按顺序先升\ * ]]; then
    target="${verdict#迁移升级：按顺序先升 }"; target="${target%%（*}"
    RISKS+=("生产跳过了版本：这一步先升 $target，升完再对 $want 出计划（逐版升，出事尽量只换程序回滚）")
    diff="$(bash "$RELEASE_SH" diff "$PANEL_VER" "$target" 2>&1)" || die "出不了 $PANEL_VER → $target 的摘要"
    verdict="$(grep '^迁移升级：' <<<"$diff" | tail -n 1 || true)"
  fi
  tag_commit="$(git -C "$repo" rev-parse --verify -q "refs/tags/$target^{commit}")" || die "本检出没有标签 $target"
  arch="$(panel_arch)"
  sums="$(sums_digest "$target" "$arch")"
  [ -n "$sums" ] || BLOCKS+=("读不到 $target 的 $arch 发布包摘要（Release 附件 .manifest.sha256；Release 还没建成？）")
  [ "$(git -C "$repo" rev-parse HEAD)" = "$tag_commit" ] \
    || BLOCKS+=("检出不在 $target：先 git fetch -q origin --tags && git checkout -q --detach $target（prod-ops「发布」），再出计划")
  if grep -q '^生产：走 deploy.sh install' <<<"$diff"; then mode=install; else mode=upgrade; fi
  [[ "$verdict" != 迁移升级：不上线* ]] || BLOCKS+=("${verdict#迁移升级：}")
  night_line="$(bash "$RELEASE_SH" night "$PANEL_VER" "$target" 2>&1)" || nrc=$?
  # 夜里不升的不算阻塞：apply 交给 deploy.sh，它退出码 6、什么都不动（升级线程照旧设 08:05 的日程再 apply 同一个计划号）
  [ "$nrc" = 0 ] || RISKS+=("$(tail -n 1 <<<"$night_line")：现在 apply 会退出码 6、什么都不动，北京时间 08:00 以后再 apply")
  [ -z "$UNIT" ] || BLOCKS+=("面板升级 $UNIT 还在跑：等它结束（resume 跟着）")
  case "$(pauses)" in
    *DEPLOY_PAUSED=1*) BLOCKS+=("停止部署中（dev 上 .github/auto-release.env 有 DEPLOY_PAUSED=1）：删掉那一行之后再出计划") ;;
    '') BLOCKS+=("取不到 origin/dev 的 .github/auto-release.env，判不了是不是停止部署：过一会儿再出计划") ;;
  esac
  [ -z "${R[FREEZE_ID]:-}" ] || RISKS+=("冻结中：$(freeze_desc)：没有对应的 unfreeze 标签时 apply 退出码 11、什么都不动（面板机持锁后核）")
  [ "${R[MARKER_KIND]:-}" != node-wave ] || RISKS+=("节点的一步正在下发：面板升级在面板机上原地等它放标记，最多 5 分钟")
  node_changed=''
  git -C "$repo" diff --quiet "refs/tags/$PANEL_VER" "refs/tags/$target" -- pdnd nodeapi ':(exclude)pdnd/tests' ':(exclude,glob)**/*_test.go' ':(exclude,glob)**/*.md' 2>/dev/null || node_changed=1
  local after='面板升级只提供节点候选包，不授权开轮；发布节点须另行 plan nodes 再 apply'
  [ "${R[FOLLOW]:-}" != 1 ] || after='持续跟随已登记；未暂停且满足安全条件时自动错峰跟随新版节点端'
  [ -z "$node_changed" ] || after="节点端有改动。$after"
  [ "${R[ROUND]:-}" != active ] || after+='；当前轮次仍用原包，收轮后才换候选包'
  if [ -n "$hold" ]; then after+='；apply 先暂停节点放量和补升'
  elif [ -n "${R[PAUSE_AT]:-}" ]; then after+='；保留现有暂停'; fi
  # 没有新迁移时 diff 只有「新迁移：无」一行，下面的 grep 匹配不到：set -euo pipefail 下要兜住，否则 plan 静默退 1
  local mig
  mig="$( { grep '^新迁移' <<<"$diff" || true; } | head -n 1)$( { grep -A20 '^新迁移：$' <<<"$diff" || true; } | sed -n 's/^  - /；/p' | tr -d '\n')"
  [ -z "$mig" ] || RISKS+=("$mig")
  [ -z "$verdict" ] || RISKS+=("${verdict}")
  [ "$mode" = upgrade ] || RISKS+=("走 install（改了单元、nginx 或 geoip）：出事自动装回上一版")
  print_plan "面板升级" "$target（$arch 包 ${sums:0:12}，标签提交 ${tag_commit:0:12}）" \
    "面板 $PANEL_VER → $target（deploy.sh $mode，先加密备份，核对就绪，启动失败自动回滚）" "" "$after"
  finish_plan KIND=panel "FROM=$PANEL_VER" "VERSION=$target" "COMMIT=$tag_commit" "SUMS=$sums" "API=$(control_api)" "ARCH=$arch" "MODE=$mode" \
    "HOLD=$hold"
}

#--- apply ---
# changed <为什么>：计划锁定的东西变了，什么都没动
changed() { say "计划锁定的版本变了：$1。什么都没动：重新出计划给用户确认"; exit 8; }

apply_panel() {
  local p=$1 v mode rc=0 sums
  v="$(kv "$p" VERSION)" mode="$(kv "$p" MODE)"
  load_prod
  [ "$PANEL_VER" = "$(kv "$p" FROM)" ] || changed "出计划时生产是 $(kv "$p" FROM)，现在是 ${PANEL_VER:-读不出}"
  [ "$(git -C "$repo" rev-parse --verify -q "refs/tags/$v^{commit}")" = "$(kv "$p" COMMIT)" ] || changed "标签 $v 指向的提交变了"
  [ "$(git -C "$repo" rev-parse HEAD)" = "$(kv "$p" COMMIT)" ] || die "检出不在 $v：git checkout -q --detach $v 再 apply"
  sums="$(sums_digest "$v" "$(kv "$p" ARCH)")"
  [ -z "$(kv "$p" API)" ] || [ "$(kv "$p" API)" = "$(control_api)" ] || changed "控制接口版本变了（出计划时 $(kv "$p" API)，现在的检出是 $(control_api)）"
  [ "$sums" = "$(kv "$p" SUMS)" ] || changed "$v 的发布包摘要变了（${sums:-读不到}，计划里是 $(kv "$p" SUMS | cut -c1-12)）"
  # 旧脚本出的面板计划带着 NODE_SKIP_IDS 的排除（EXCEPT），新脚本不再替它写暂不升名单：重新出计划，免得静默漏排除
  [ -z "$(kv "$p" EXCEPT)" ] || changed "计划是旧脚本出的、带着运维项目的持续排除（NODE_SKIP_IDS 已删，排除改用 skip）"
  # 先换上目标标签的轮次脚本，旧脚本可能把新候选包当成开轮授权。
  push_round
  if [ -n "$(kv "$p" HOLD)" ]; then
    round_sh pause set "$thread_ref" "'面板先升，节点先不动'" >/dev/null || die "无法暂停节点放量和补升"
    say "节点放量和补升已暂停，resume 不解除暂停"
  fi
  say "面板：deploy.sh $mode $v"
  # 交给面板机的只有计划定的：别的 PANDORA_UPGRADE_*（另给发布目录、硬升等）一律不带（夜里放行的开关也不带：绕过夜间判定没有放行入口）。
  # 生产版本与发布包摘要由面板机持锁后再核（upgrade.sh 的 expect_plan），对不上退出码 8
  local e
  for e in $(compgen -e | grep '^PANDORA_UPGRADE_' || true); do unset "$e"; done
  unset PANDORA_MIGRATIONS_VERIFIED # 跳过迁移对账没有放行入口
  if [[ ${PANDORA_PANEL_PULL:-} == 1 ]]; then
    export PANDORA_UPGRADE_SIGNED_PULL=1
    export PANDORA_UPGRADE_PREV_SUMS="${PANDORA_PANEL_PREV_SUMS:-}"
  fi
  PANDORA_UPGRADE_EXPECT_FROM="$(kv "$p" FROM)" PANDORA_UPGRADE_EXPECT_SUMS="$(kv "$p" SUMS)" \
    bash "$here/deploy.sh" "$mode" "$v" || rc=$?
  case "$rc" in
    0) say "结论：面板已升到 $v，服务已就绪" ;;
    2) say "结论：面板出事、已自动回滚（deploy.sh 退出码 2），照 prod-ops「发布后复查」处理" ;;
    3) say "结论：要处理（deploy.sh 退出码 3），照 prod-ops「发布后复查」" ;;
    4) say "结论：忙（别的变更在进行，或上一次变更没做完、面板机已自己续做），什么都没动：一分钟后再 apply 同一个计划号" ;;
    6) say "结论：夜里不升这一版，什么都没动：08:00 以后再 apply" ;;
    10) say "结论：新版留在线上，但面板机判定暂停、已冻结并告警（deploy.sh 退出码 10）：照 prod-ops「发布后复查」处理" ;;
    11) say "结论：冻结中，面板机拒绝升级，什么都没动：解冻照 prod-ops，之后重新出计划" ;;
    12) say "结论：停止部署中（dev 上 DEPLOY_PAUSED=1），什么都没动：删掉那一行后再 apply 同一个计划号" ;;
    8) say "结论：面板机持锁核对时，生产版本或发布包与计划锁定的不同：什么都没动，重新出计划给用户确认" ;;
    *) say "结论：失败（deploy.sh 退出码 $rc）" ;;
  esac
  # 忙、夜里什么都没动，计划还能再用
  [ "$rc" != 4 ] && [ "$rc" != 6 ] && [ "$rc" != 12 ] || sed -i '/^APPLIED=/d' "$p"
  exit "$rc"
}

# 节点计划锁定的节点端：版本、序号、清单摘要都要与现在面板发布包里的相同
check_node_pin() {
  local p=$1 x
  node_target
  [ "$replace" = "$(kv "$p" REPLACE)" ] || changed '接替对象已变'
  explicit_release || changed "$mode_error"
  # 计划文件里的排除名单同样要拼进命令：只认逗号分隔的服务器 id
  for x in $(kv "$p" EXCEPT | tr ',' ' ') $(kv "$p" IDS | tr ',' ' '); do [[ "$x" =~ $uuid_re ]] || die "计划里有不是服务器 id 的：$x"; done
  [ -n "$MAN_VER" ] || changed "面板发布包里读不出节点端"
  [ "$MAN_VER $MAN_SERIAL $MAN_SHA" = "$(kv "$p" VERSION) $(kv "$p" SERIAL) $(kv "$p" SHA)" ] || changed "计划锁定节点端 $(kv "$p" VERSION)（发版序号 $(kv "$p" SERIAL)），面板发布包里现在是 ${MAN_VER:-读不到}（发版序号 ${MAN_SERIAL:-?}$([ "$MAN_SERIAL" != "$(kv "$p" SERIAL)" ] || echo '，同一份节点端源码重新编的')）"
}

same_manual() {
  local prefix=$1
  [ "${R[${prefix}KIND]:-}" = manual ] && [ "${R[${prefix}VERSION]:-}" = "$2" ] &&
    [ "${R[${prefix}SERIAL]:-}" = "$3" ] && [ "${R[${prefix}STARTED]:-}" = "$4" ]
}

# 点名升级下发后等结局：面板机下一分钟下发、等每台的结局
wait_manual() {
  local deadline=$(($(date +%s) + wait_max)) w
  while :; do
    sleep "$poll"
    load_round
    same_manual '' "$2" "$3" "$4" || break
    case "${R[GATE_VERDICT]:-}" in bad | hold) break ;; esac
    [ -z "${R[HOLD_WHY]:-}" ] || break
    [ -z "${R[WAVE1_DONE]:-}" ] || break
    [ "$(date +%s)" -lt "$deadline" ] || break
  done
  load_prod
  say "逐台结果："
  for w in $(tr ',' ' ' <<<"$1"); do
    awk -F '\t' -v id="$w" '$1 == id { printf "  %s：%s，%s，最近一次升级 %s%s\n", $2, $4, ($3 == "online" ? "在线" : "离线"), $9, ($10 == "-" ? "" : " " $10) }' <<<"$SERVERS"
  done
}

apply_nodes() {
  local p=$1 ids rc=0 except hold opened started
  ids="$(kv "$p" IDS)" except="$(kv "$p" EXCEPT)" hold="$(kv "$p" HOLD_REST)"
  load_prod; load_round
  check_node_pin "$p"
  # 排除与「其余先不动」交给面板机在同一次持锁开轮里做：版本核对、取样、锁都过了才改，开不成什么都不改
  opened=$(tr ',' '\n' <<<"$ids" | round_sh publish manual "$thread_ref" "$(kv "$p" VERSION)" "$(kv "$p" SERIAL)" "$(kv "$p" SHA)" \
    ${replace:+--replace "$replace"} ${except:+--skip-ids "$except"} ${hold:+--hold-rest}) || rc=$?
  printf '%s\n' "$opened"
  case "$rc" in
    0) ;;
    8) changed "面板机上核对时节点端已经不是计划锁定的那一版" ;;
    7) sed -i '/^APPLIED=/d' "$p"; say "结论：旧版节点脚本取样不足，未下发"; exit 7 ;;
    6) sed -i '/^APPLIED=/d' "$p"; say "结论：面板升级或回滚正在跑，什么都没动：一分钟后再 apply"; exit 4 ;;
    *) die "点名升级没开成（node-round.sh manual 退出码 $rc，原因见上）" ;;
  esac
  say "已交给面板机：下一分钟开始检查 $(names_of "$ids")，分批下发给通过检查的服务器"
  started=$(sed -n 's/^MANUAL_STARTED=//p' <<<"$opened")
  [[ $started =~ ^[0-9]+$ ]] || die '无法确认开轮时刻，请核对 status，不要重复下发' 3
  wait_manual "$ids" "$MAN_VER" "$MAN_SERIAL" "$started"
  local prefix=''
  local version serial
  version=$(kv "$p" VERSION); serial=$(kv "$p" SERIAL)
  if ! same_manual '' "$version" "$serial" "$started" || [ "${R[MANUAL_IDS]:-}" != "$ids" ]; then
    same_manual HIST_ "$version" "$serial" "$started" && [ "${R[HIST_IDS]:-}" = "$ids" ] && [ "${R[HIST_RESULT]:-}" = ok ] \
      || die '未确认这次点名升级完成，请用 prod-upgrade.sh status 核对' 3
    prefix=HIST_
  fi
  print_unverified 本次 "$prefix"
  if [ "${R[ROUND]:-}" = active ] && { [ -n "${R[HOLD_WHY]:-}" ] || [ "${R[GATE_VERDICT]:-}" = bad ] || [ "${R[GATE_VERDICT]:-}" = hold ]; }; then
    say "问题：${R[GATE_PROBLEMS]:-${R[HOLD_WHY]:-}}"
    say "结论：有服务器没升成或健康闸不健康，面板机已暂停；照 prod-ops「节点在线升级」复核：机器、线路的问题 round-resume --note '不归开发：<现象>'，版本的错 round-stop"
    exit 3
  fi
  if [ "${R[ROUND]:-}" = active ] && [ -z "${R[WAVE1_DONE]:-}" ]; then
    say "结论：等了 $((wait_max / 60)) 分钟还没全部有结局，面板机照等：prod-upgrade.sh status 看"; exit 3
  fi
  if [ -n "${R[${prefix}UNVERIFIED]:-}" ]; then say '结论：点名升级未全部完成，请用 prod-upgrade.sh status 查看后续检查。'; exit 3; fi
  say "结论：点名的服务器已升级，逐台结果见上"
  exit 0
}

apply_nodes_full() {
  local p=$1 paced=${2:-} follow=${3:-} retry except rc=0 retry_args=()
  load_prod; load_round
  check_node_pin "$p"
  [ -z "$follow" ] || supports_follow || changed "$follow_error"
  [ "${R[ROUND]:-}" != active ] || [ -n "$replace" ] || die "已有一轮在进行：status 看"
  retry="$(kv "$p" RETRY)" except="$(kv "$p" EXCEPT)"
  # 在面板机上持锁开轮、锁定计划的这一版（--pin），排除与解除暂停在开成之后才生效；夜里也开，面板机 08:00 以后开第 1 步
  if [ -n "$retry" ]; then
    printf '%s' "$retry" | ssh prod "cat >$tool/.retry" || die "传不上重试原因"
    retry_args=(--retry '"$(cat '"$tool"'/.retry)"')
  fi
  round_sh publish start "$thread_ref" "${retry_args[@]}" --pin "$(kv "$p" VERSION)" "$(kv "$p" SERIAL)" "$(kv "$p" SHA)" \
    ${replace:+--replace "$replace"} ${except:+--skip-ids "$except"} --unpause ${paced:+--paced} ${follow:+--follow} || rc=$?
  case "$rc" in
    0) ;;
    8) changed "面板机上持锁核对时节点端已经不是计划锁定的那一版" ;;
    7) sed -i '/^APPLIED=/d' "$p"; say "结论：旧版节点脚本取样不足，未下发"; exit 7 ;;
    6) sed -i '/^APPLIED=/d' "$p"; say "结论：面板升级或回滚正在跑，什么都没动：一分钟后再 apply"; exit 4 ;;
    *) die "开轮失败（node-round.sh start 退出码 $rc，原因见上）" ;;
  esac
  if [ -n "$follow" ]; then say '持续跟随已登记。'
  elif [ "${R[FOLLOW]:-}" = 1 ]; then say '已取消持续跟随授权。'; fi
  say "结论：已开轮、锁定节点端 $(kv "$p" VERSION)；面板机在北京时间 08:00 到 22:40 内先升一台再${paced:+错峰}升其余、核对安装结果、收轮，进度用 prod-upgrade.sh status 看"
}

cmd_apply() {
  local id="${1:-}" p
  [[ "$id" =~ ^p[0-9a-f]+$ ]] || die "apply <计划号>" 64
  p="$state/$id.env"
  [ -f "$p" ] || die "本 orb 没有计划 $id（换过 orb 就重新出计划）"
  [ -z "$(kv "$p" APPLIED)" ] || die "计划 $id 已经执行过（$(bj "$(kv "$p" APPLIED)")）：status 看结果，要再做就重新出计划"
  [ $(( $(date +%s) - $(kv "$p" CREATED) )) -lt 7200 ] || die "计划 $id 出了超过两小时，生产可能变了：重新出计划给用户确认"
  printf 'APPLIED=%s\n' "$(date +%s)" >>"$p"
  case "$(kv "$p" KIND)" in
    panel) apply_panel "$p" ;;
    # 新计划用新的 KIND，旧入口不认识，不能跳过 RELEASE_MODE 检查。旧计划可能是 resume 推导出来的。
    nodes-manual) apply_nodes "$p" ;;
    nodes-full) apply_nodes_full "$p" ;;
    nodes-paced) apply_nodes_full "$p" --paced ;;
    nodes-paced-follow) apply_nodes_full "$p" --paced --follow ;;
    nodes | nodes-auto) changed '旧版节点计划不能执行' ;;
    *) die "计划 $id 认不出来" ;;
  esac
}

#--- resume、unskip ---
cmd_resume() {
  local left latest
  load_prod; load_round
  if [ -n "$UNIT" ]; then
    say "面板升级 $UNIT 还在跑，跟到结束"
    exec bash "$here/deploy.sh" wait "$UNIT"
  fi
  if [ "${R[ROUND]:-}" = active ]; then
    print_round
    [ -z "${R[CANCEL_WHY]:-}" ] || die '主动收轮未完成，核对 round-status 后用原 round-end 续做' 3
    case "${R[GATE_VERDICT]:-}" in bad | hold) say "结论：面板机暂停着，照 prod-ops「节点在线升级」复核后 round-resume 或 round-stop"; exit 3 ;; esac
    if [ -n "${R[PAUSE_AT]:-}" ] && [ "${R[KIND]:-auto}" != manual ]; then
      say '结论：本轮仍在进行，暂停期间不再下发；resume 不解除暂停。'; exit 5
    fi
    say "结论：面板机在推进，不用做什么"; exit 5
  fi
  [ -z "${R[PAUSE_AT]:-}" ] || say '节点放量和补升已暂停；resume 不解除暂停，也不生成节点计划。'
  # 历史没有原计划的清单摘要。只报原名单与原目标的差距，不用当前候选包代替原计划。
  if [ "${R[HIST_KIND]:-}" = manual ] && [ -n "${R[HIST_VERSION]:-}" ]; then
    left="$(awk -F '\t' -v ids=",${R[HIST_IDS]:-}," -v v="${R[HIST_VERSION]}" 'index(ids, "," $1 ",") && $4 != v { print $1 }' <<<"$SERVERS")"
    if [ -n "$left" ]; then
      say "上一次点名升级还有 $(grep -c . <<<"$left") 台没升到 ${R[HIST_VERSION]}：$(names_of "$(paste -sd, <<<"$left")")"
      [ "${R[HIST_VERSION]} ${R[HIST_SERIAL]:-}" = "$MAN_VER $MAN_SERIAL" ] || say '候选包已变或无法核对，不换版重试。'
      say '结论：未生成计划。要重试请核对候选包，重新用 prod-upgrade.sh plan nodes 点名，再 apply。'
      return
    fi
  fi
  latest="$(latest_release)"
  if [ -n "$latest" ] && [ "$latest" != "$PANEL_VER" ]; then
    say "节点没有没做完的；面板生产 $PANEL_VER，最新 Release $latest：要升就 prod-upgrade.sh plan panel latest"; exit 0
  fi
  say "结论：没有没完成的升级"
}

cmd_skip() {
  local why='' a=() ids
  while [ $# -gt 0 ]; do
    case "$1" in
      --why) [ $# -ge 2 ] || die "--why 要跟原因" 64; why="$2"; shift 2 ;;
      *) a+=("$1"); shift ;;
    esac
  done
  [ ${#a[@]} -gt 0 ] && [ -n "$why" ] || die "skip <名字或 id>… --why '<原因>'" 64
  load_prod; load_round
  ids="$(resolve "${a[@]}")"
  printf '%s\n' "$ids" | round_sh skip add "$(printf '%q' "$thread_ref")" "$(printf '%q' "$why")" >/dev/null || die "写不进暂不升名单"
  say "结论：$(names_of "$(paste -sd, <<<"$ids")") 写进暂不升名单：全量和补升不再挑它们，不计入自动排除的上限；还没跑这一轮版本的健康闸不判（下线不算异常）。重新接入、核对在线与版本后 prod-upgrade.sh unskip"
}

cmd_unskip() {
  [ $# -gt 0 ] || die "unskip <名字或 id>…" 64
  load_prod; load_round
  local ids
  ids="$(resolve "$@")"
  printf '%s\n' "$ids" | round_sh "skip del" >/dev/null || die "移不出暂不升名单"
  say "结论：$(names_of "$(paste -sd, <<<"$ids")") 移出暂不升名单；解除排除不授权开轮或补升"
}

cmd_revert_clear() {
  local why='' a=() ids=
  while [ $# -gt 0 ]; do
    case "$1" in
      --why) [ $# -ge 2 ] || die "--why 要跟原因" 64; why="$2"; shift 2 ;;
      *) a+=("$1"); shift ;;
    esac
  done
  [ ${#a[@]} -gt 0 ] && [ -n "$why" ] || die "revert-clear <名字或 id>… --why '<原因>'" 64
  load_prod; load_round
  # 后台删掉了的服务器只剩 id：id 不过服务器列表
  local x one
  for x in "${a[@]}"; do
    if [[ "$x" =~ $uuid_re ]]; then one="$x"; else one="$(resolve "$x")"; fi
    ids="${ids:+$ids
}$one"
  done
  printf '%s\n' "$ids" | round_sh revert-clear "$(printf '%q' "$why")" >/dev/null || die "移不出待恢复清单（不在清单里？status 看）"
  say "结论：$(names_of "$(paste -sd, <<<"$ids")") 移出待恢复清单；清单空了面板机才开新的一轮"
}

case "${1:-}" in
  status) cmd_status ;;
  plan) shift
    case "${1:-}" in
      panel) shift; plan_panel "$@" ;;
      nodes) shift; plan_nodes "$@" ;;
      *) die "plan panel <vX|latest> … | plan nodes <名字或 id>… | plan nodes all" 64 ;;
    esac ;;
  apply) shift; cmd_apply "$@" ;;
  resume) cmd_resume ;;
  skip) shift; cmd_skip "$@" ;;
  unskip) shift; cmd_unskip "$@" ;;
  revert-clear) shift; cmd_revert_clear "$@" ;;
  *) awk 'NR > 1 && !/^#/ {exit} NR > 1' "$0" >&2; exit 64 ;;
esac
