#!/usr/bin/env bash
# 节点在线升级（RUNBOOK 第 17 章）：在运维 orb 里经 ssh prod 在面板机本机调后台接口（127.0.0.1:9001，不经公网与 nginx），
# 对指定服务器发起在线升级、等结局，再查 server_instance_upgrades 与在线情况；出事时说清楚，要回退时上节点机装回旧版。
#
#   node-upgrade.sh list                    全部服务器：在线、版本、能不能升、最近一次升级、在跑的节点数，及面板发布包里的目标版本（只读）
#   node-upgrade.sh upgrade <服务器 id>...   对这几台发起在线升级（一次最多 50 台），等每台的结局，再观察 PANDORA_NODE_UPGRADE_SETTLE 秒
#                                           （缺省 300）看还在不在线
#   node-upgrade.sh status <服务器 id>...    只读复查：在线、二进制还是不是升级后的那个、在跑的节点数有没有比升级前少（观察期巡检用）
#   node-upgrade.sh rollback <服务器 id>     先经通道退回（面板让这台服务器下每台机器自己装回上一次在线升级之前的那一版，限升级后
#                                           48 小时内，等它以旧版连上）；面板或节点说退不了时，上节点机按 RUNBOOK 17.3 装回 .prev
#                                           （root 口令取 secret NODE_SSH_PASSWORD），这一路一个服务器 id 下有几台机器时只回退主机器
#                                           （面板只记了它的地址），其余几台交人（退出码 3）
#
# 一个服务器 id 下可以有几台机器（后台「服务器 → 机器」）：在线升级给每台能升的机器各发一条任务，服务器的「可升到」是有一台能升，
# 「最近一次升级」是几台汇总的（全部成功才是 succeeded，有一台失败、超时或装回旧版就显示那一台的结局）；server_instance_upgrades 一台机器一行。
#
# 一轮（release skill 第 4 节）：节点端一个版本，三步放量，面板机上的健康闸（node-round.sh，定时器每分钟取样、判）盯着。
# 一个服务器下的几台机器总在同一步里一起升（在线升级按服务器发起，给它每台能升的机器各发一条）。
#   node-upgrade.sh round-start [--retry <为什么>]  开一轮：锁定面板发布包里的节点端（之后面板升级不换它），升第 1 步（1 台：固定试点
#                                           NODE_PILOT_IDS 的第一台，没设就挑覆盖协议与架构最多、用户不超过全部 10% 的一台）。
#                                           这个版本失败过一次时要带 --retry 写明那次为什么不是版本的错（误判、工具问题），只许重试一次
#   node-upgrade.sh round-next              到点就开下一步：第 1 步绿满 30 分钟开第 2 步（合计到一成），第 2 步绿满 30 分钟开第 3 步
#                                           （其余全部，但每个权限组留一台在线的旧版过晚高峰），第 3 步升完再盯 24 小时，
#                                           再把留下的与这期间新上线的升了（第 4 步），绿满 30 分钟收轮（没有可升的就直接收轮）；
#                                           没到点只说还差什么、几点到（退出码 0）。round-start、round-next 开出一步、没到点、
#                                           面板正在重启、忙（退 6）时都打出「下一步：<北京时间>」那一行给日程用。
#                                           面板升级时健康闸照数绿灯，只有重启的那两分钟不数（node-round.sh 头注释）
#   node-upgrade.sh round-status            轮次与健康闸；健康闸定时器没了（面板机重启过）就重新起
#   node-upgrade.sh round-resume [服务器 id…] 复核过健康闸的暂停（hold）不是版本的错：解除暂停，接着放量（这几台这一轮不再判影响用户的两项）
#   node-upgrade.sh round-stop [服务器 id…]  停下这一轮：退回健康闸判坏的与给出的服务器，记这个版本失败与原因，收轮
#
# 退出码：0 正常；1 出错（参数、连不上、接口报错、这几台现在不能升；轮次子命令的检出比面板机上的 node-round.sh 旧：
# 先更新检出，见 push-tool.sh）；2 有一台升级没成、节点仍在旧版上且在线（发不出去、
# failed、rolled_back：节点自己装回了旧版）；3 要处理（超时、rollback_failed、成功后又改报失败或回退、升级后掉线、二进制被换回、
# 在跑的节点少了，回退也没成）；4 脚本登不进后台（两步验证、人机验证、账号口令不对、被拦）：停下问 xiaobai，不绕过
# （登录被限频 429 是 1，过 15 分钟再跑）；
# 5 北京时间 22:40 到次日 08:00 不发起升级（23:00 前要升完；list、status、rollback 不受限）；
# 6 忙：面板在升级或另一步正在下发（变更标记，见 node-round.sh lease），照输出的「下一步：<北京时间>」再试；
# 7 基线还在攒（面板机取样不够 30 分钟，输出里说还差几分钟），到时候再跑。
#
# 先跑 connect.sh（root）。后台账号取 secret PROD_ADMIN_EMAIL、PROD_ADMIN_PASSWORD：经环境交给 jq 拼请求体，经 ssh 的标准输入
# 交给面板机上的 curl --config -，不进任何命令行参数；用完登出。升级前后的事实（名称、二进制摘要、在跑的节点数）记在
# PANDORA_NODE_UPGRADE_STATE（缺省本仓库的 .amp/in/orb-backup/node-upgrade/，每台一个 json），status 拿它比。
set -euo pipefail
export LC_ALL=C.UTF-8
here="$(cd "$(dirname "$0")" && pwd -P)"
repo="$(cd "$here/../../.." && pwd -P)"
export SSH_AUTH_SOCK="${SSH_AUTH_SOCK_PROD:-$HOME/.ssh/prod/agent.sock}"
state="${PANDORA_NODE_UPGRADE_STATE:-$repo/.amp/in/orb-backup/node-upgrade}"
poll="${PANDORA_NODE_UPGRADE_POLL:-15}"
settle="${PANDORA_NODE_UPGRADE_SETTLE:-300}"
# 面板从下发起 13 分钟（180 秒确认窗加 10 分钟）判 timed_out，多等两分钟让超时巡检跑到
wait_max="${PANDORA_NODE_UPGRADE_WAIT:-900}"
uuid_re='^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'

say() { printf 'node-upgrade: %s\n' "$*"; }
die() { printf 'node-upgrade: %s\n' "$1" >&2; exit "${2:-1}"; }

TOKEN='' COOKIE='' HTTP_CODE='' HTTP_BODY=''

# curl 配置文件里双引号串的转义：只有 \ 与 "
cfg_quote() { local s=$1; s=${s//\\/\\\\}; s=${s//\"/\\\"}; printf '%s' "$s"; }

# http <方法> <路径> [请求体] [幂等键]：在面板机上对后台监听发一个请求，结果放进 HTTP_CODE、HTTP_BODY。
# 令牌、口令、cookie 只在 curl 从标准输入读的配置里；HTTP_INCLUDE=1 时 HTTP_BODY 带响应头（登录取 cookie 用）
http() {
  local out
  out="$({
    printf 'url = "http://127.0.0.1:9001/v1%s"\n' "$2"
    printf 'request = "%s"\n' "$1"
    [ -z "$TOKEN" ] || printf 'header = "Authorization: Bearer %s"\n' "$TOKEN"
    [ -z "${4:-}" ] || printf 'header = "Idempotency-Key: %s"\n' "$4"
    [ "${HTTP_INCLUDE:-}" != 1 ] || printf 'include\n'
    if [ -n "${3:-}" ]; then
      printf 'header = "Content-Type: application/json"\n'
      printf 'data-binary = "%s"\n' "$(cfg_quote "$3")"
    fi
  } | ssh prod 'curl -sS --max-time 20 --config - -w "\n%{http_code}"')" \
    || die "面板机上的请求没发成（$1 $2）：先跑 connect.sh；连得上就看面板机上 curl 的报错"
  HTTP_CODE="${out##*$'\n'}"
  HTTP_BODY="${out%$'\n'*}"
}

errmsg() { jq -r '.error | "\(.code // "")：\(.message // "")\(if .fields then " " + (.fields | tostring) else "" end)"' <<<"$1" 2>/dev/null || printf '%s' "${1:0:200}"; }

login() {
  [ -n "${PROD_ADMIN_EMAIL:-}" ] && [ -n "${PROD_ADMIN_PASSWORD:-}" ] \
    || die "没有 PROD_ADMIN_EMAIL / PROD_ADMIN_PASSWORD：生产后台账号只在运维项目的 secret 里（加了要 amp orb restart-processes）" 4
  local body head json
  body="$(jq -nc '{email: env.PROD_ADMIN_EMAIL, password: env.PROD_ADMIN_PASSWORD}')"
  HTTP_INCLUDE=1 http POST /auth/login "$body"
  head="${HTTP_BODY%%$'\r\n\r\n'*}" json="${HTTP_BODY#*$'\r\n\r\n'}"
  case "$HTTP_CODE" in
    200) ;;
    401) die "后台登录被拒（401：邮箱或口令不对，或这个账号不是管理员）。不要连着重试（同一账号第 11 次失败起锁 15 分钟），问 xiaobai" 4 ;;
    403) die "后台登录被拒（403 $(errmsg "$json")：账号停用，或防御中心拦了本机来源）。问 xiaobai，不要绕过" 4 ;;
    422) if jq -e '.error.fields.captcha' >/dev/null 2>&1 <<<"$json"; then
           die "后台登录开了人机验证，脚本过不了。停下问 xiaobai 怎么给 AI 一个可用的登录方式，不要绕过" 4
         fi
         die "后台登录被拒（422 $(errmsg "$json")）" 1 ;;
    429) die "后台登录被限频（429）：过 15 分钟再跑一次，不要连着重试" 1 ;;
    *) die "后台登录失败：HTTP $HTTP_CODE $(errmsg "$json")" 1 ;;
  esac
  if [ "$(jq -r '.two_factor_required // false' <<<"$json")" = true ]; then
    die "后台账号开了两步验证，脚本过不了第二步。停下问 xiaobai 怎么给 AI 一个可用的登录方式，不要绕过" 4
  fi
  TOKEN="$(jq -r '.access_token // empty' <<<"$json")"
  [ -n "$TOKEN" ] || die "登录响应里没有令牌" 1
  COOKIE="$(printf '%s\n' "$head" | tr -d '\r' | sed -n 's/^[Ss]et-[Cc]ookie: *\(pandora_admin_rt=[^;]*\).*/\1/p' | tail -n 1)"
}

# 登出：凭 refresh cookie 吊销这次的会话（access 过期也能登出）。在 EXIT 里也跑，失败不改退出码
logout() {
  local c=$COOKIE
  TOKEN='' COOKIE=''
  [ -n "$c" ] || return 0
  printf 'url = "http://127.0.0.1:9001/v1/auth/logout"\nrequest = "POST"\nheader = "Cookie: %s"\n' "$(cfg_quote "$c")" \
    | ssh prod 'curl -sS --max-time 10 --config - -o /dev/null' >/dev/null 2>&1 || true
}
trap logout EXIT

# api：同 http，令牌过期（access 15 分钟）回 401 时重新登录一次再发
api() {
  http "$@"
  if [ "$HTTP_CODE" = 401 ]; then logout; login; http "$@"; fi
}

# 服务器列表放进 ALL（不在 $(…) 里调：重新登录得在主进程里做，子进程里登的会话登不出）
ALL=''
fetch_servers() {
  api GET /servers
  [ "$HTTP_CODE" = 200 ] || die "读服务器列表失败：HTTP $HTTP_CODE $(errmsg "$HTTP_BODY")"
  ALL=$HTTP_BODY
}

# 面板发布包里的节点端：版本与发版序号（serial 只在节点端代码改了时变，节点只升不降按它比）
target_line() {
  ssh prod 'cat /opt/pandora/pdnd-dist/pdnd-manifest.json 2>/dev/null' \
    | jq -r '"面板发布包里的节点端：\(.version)（发版序号 \(.serial)）"' 2>/dev/null \
    || echo "面板发布包里的节点端：读不到 pdnd-manifest.json（不能在线升级，RUNBOOK 第 17 章）"
}

ids_arg() {
  [ $# -ge 1 ] || die "要给服务器 id（node-upgrade.sh list 看）" 64
  [ $# -le 50 ] || die "一次最多 50 台（后台接口的上限）" 64
  local id
  for id in "$@"; do [[ "$id" =~ $uuid_re ]] || die "不是服务器 id：$id" 64; done
}

# 夜里（北京时间 22:40 到 08:00）不发起：一轮升级连观察约 20 分钟，要在 23:00 前结束
night_guard() {
  local hm
  hm="$(TZ=Asia/Shanghai date +%H%M)"
  if [ "$((10#$hm))" -ge 2240 ] || [ "$((10#$hm))" -lt 800 ]; then
    die "现在是北京时间 ${hm:0:2}:${hm:2:2}，夜里（22:40 到 08:00）不升节点，08:00 以后再跑" 5
  fi
}

row() { jq -c --arg id "$1" '.servers[] | select(.id == $id)' <<<"$2"; }

upgrade_rows() { # 最近的 server_instance_upgrades，一台机器一行（root 只读事务；在线升级按机器下发）；地址换成 <地址>，结果可以直接贴进报告
  local ids
  ids="$(printf "'%s'," "$@")"
  ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA -F ' | ' -c \"SELECT s.name, coalesce(si.hostname, left(si.id::text, 8)) || CASE WHEN si.id = s.id THEN '（主）' ELSE '' END, u.status, coalesce(u.reason_code, '-'), coalesce(left(u.detail, 200), '-'), coalesce(u.from_version, '-'), u.target_version, to_char(u.created_at AT TIME ZONE 'Asia/Shanghai', 'MM-DD HH24:MI'), coalesce(to_char(u.finished_at AT TIME ZONE 'Asia/Shanghai', 'MM-DD HH24:MI'), '-') FROM server_instance_upgrades u JOIN servers s ON s.id = u.server_id JOIN server_instances si ON si.id = u.instance_id WHERE u.server_id IN (${ids%,}) AND u.created_at > now() - interval '1 day' ORDER BY u.created_at DESC, s.name, si.created_at LIMIT $(($# * 20))\"" \
    | sed -E 's#[a-z]+://[^ |]+#<地址>#g; s#([0-9]{1,3}\.){3}[0-9]{1,3}#<IP>#g' \
    || echo "（读 server_instance_upgrades 失败）"
}

cmd_list() {
  login
  local all
  fetch_servers; all=$ALL
  target_line
  printf 'id\t名称\t状态\t在线\t版本\t地址族\t能不能升\t最近一次升级\t在跑/在役节点\n'
  jq -r '.servers[] | [
      .id, .name, .status,
      (if .heartbeat_online then "在线" else "离线" end),
      (.agent_version // "—"),
      (if .public_ipv4 == null and .public_ipv6 != null then "只记了v6（上机核对是不是只有v6）"
       elif .public_ipv4 != null and .public_ipv6 != null then "v4+v6"
       elif .public_ipv4 != null then "v4" else "—" end),
      (if .upgrade.available then "可升到 " + .upgrade.target_version else (.upgrade.reason // "—") end),
      (if .last_upgrade == null then "—" else "\(.last_upgrade.status) \(.last_upgrade.target_version) \(.last_upgrade.reason_code // "")" end),
      "\(.serving_node_count)/\(.active_node_count)"
    ] | @tsv' <<<"$all"
}

save_state() { # <id> <并进记录的 json 对象>
  install -d -m 0700 "$state"
  local f="$state/$1.json" cur='{}'
  [ ! -f "$f" ] || cur="$(cat "$f")"
  jq --argjson x "$2" '. + $x' <<<"$cur" >"$f.tmp" && mv -f "$f.tmp" "$f"
}

cmd_upgrade() {
  ids_arg "$@"
  night_guard
  login
  local all r id reason todo=() bad=() skip=()
  fetch_servers; all=$ALL
  target_line
  for id in $(printf '%s\n' "$@" | awk '!seen[$0]++'); do
    r="$(row "$id" "$all")"
    [ -n "$r" ] || { bad+=("$id：不存在"); continue; }
    if [ "$(jq -r '.upgrade.available' <<<"$r")" = true ]; then todo+=("$id"); continue; fi
    reason="$(jq -r '.upgrade.reason // "unknown"' <<<"$r")"
    case "$reason" in
      up_to_date | serial_not_newer) skip+=("$(jq -r .name <<<"$r")") ;;
      *) bad+=("$(jq -r .name <<<"$r")（$id）：$reason") ;;
    esac
  done
  [ ${#skip[@]} = 0 ] || say "已是最新、跳过：${skip[*]}"
  [ ${#bad[@]} = 0 ] || die "这几台现在不能在线升级，先从名单里去掉或处理（原因码见 RUNBOOK 第 17 章）：$(printf '\n  %s' "${bad[@]}")"
  [ ${#todo[@]} -gt 0 ] || { say "没有要升的"; say "结论：成功"; exit 0; }

  local target name
  target="$(jq -r --arg id "${todo[0]}" '.servers[] | select(.id == $id) | .upgrade.target_version' <<<"$all")"
  for id in "${todo[@]}"; do
    r="$(row "$id" "$all")"
    save_state "$id" "$(jq -c --arg t "$target" --arg at "$(date -u +%FT%TZ)" '{name, target: $t, started_at: $at,
      before: {binary_sha256, agent_version, serving: .serving_node_count, active: .active_node_count},
      succeeded_sha256: null, after: null, rollback: null}' <<<"$r")"
  done
  say "升到 $target：$(for id in "${todo[@]}"; do jq -r --arg id "$id" '.servers[] | select(.id == $id) | .name' <<<"$all"; done | paste -sd ' ')"

  local key body
  key="node-upgrade-$(cat /proc/sys/kernel/random/uuid)"
  body="$(printf '%s\n' "${todo[@]}" | jq -R . | jq -sc '{server_ids: .}')"
  api POST /servers/upgrade "$body" "$key"
  [ "$HTTP_CODE" = 200 ] || die "发起升级失败：HTTP $HTTP_CODE $(errmsg "$HTTP_BODY")"

  local worst=0 pending=() notsent=()
  for id in "${todo[@]}"; do
    if [ "$(jq -r --arg id "$id" '.results[] | select(.server_id == $id) | .ok' <<<"$HTTP_BODY")" = true ]; then
      pending+=("$id")
    else
      notsent+=("$(jq -r --arg id "$id" '.servers[] | select(.id == $id) | .name' <<<"$all")：$(jq -r --arg id "$id" '.results[] | select(.server_id == $id) | .reason // "unknown"' <<<"$HTTP_BODY")")
    fi
  done
  if [ ${#notsent[@]} -gt 0 ]; then
    say "没发出去（节点仍在旧版）：$(printf '\n  %s' "${notsent[@]}")"
    worst=2
  fi

  # 等结局：发起后这次的任务就是每台的「最近一次升级」
  local deadline=$(($(date +%s) + wait_max)) st rc still ok=() failed=() trouble=()
  while [ ${#pending[@]} -gt 0 ] && [ "$(date +%s)" -lt "$deadline" ]; do
    sleep "$poll"
    fetch_servers; all=$ALL
    still=()
    for id in "${pending[@]}"; do
      r="$(row "$id" "$all")"
      st="$(jq -r '.last_upgrade.status // "none"' <<<"$r")"
      rc="$(jq -r '.last_upgrade.reason_code // ""' <<<"$r")"
      name="$(jq -r .name <<<"$r")"
      case "$st" in
        succeeded) ok+=("$id"); say "$name：升级成功"
          # 记下成功那一刻的二进制：观察期里节点还可能把这次任务改报成 failed / rolled_back（以节点回报为准）
          save_state "$id" "$(jq -c '{succeeded_sha256: .binary_sha256}' <<<"$r")" ;;
        failed | rolled_back)
          if [ "$rc" = rollback_failed ]; then trouble+=("$name：$st $rc（要上机手动回退，RUNBOOK 17.3）")
          else failed+=("$id"); say "$name：$st $rc（节点保持或装回了旧版）"; fi ;;
        timed_out) trouble+=("$name：timed_out（面板 13 分钟没等到结局，多半升级途中失联）") ;;
        *) still+=("$id") ;;
      esac
    done
    pending=("${still[@]+"${still[@]}"}")
  done
  for id in "${pending[@]+"${pending[@]}"}"; do
    trouble+=("$(jq -r --arg id "$id" '.servers[] | select(.id == $id) | .name' <<<"$all")：等了 ${wait_max} 秒还没有结局")
  done

  # 成功的观察一阵：任务仍是 succeeded、二进制仍是成功时那个、在线、在跑的节点数不比升级前少，都对才记成升级后的基线；
  # 失败的确认已回到旧版并在线
  if [ ${#ok[@]} -gt 0 ] && [ "$settle" -gt 0 ]; then
    say "观察 ${settle} 秒"
    sleep "$settle"
  fi
  fetch_servers; all=$ALL
  local b okn=0
  for id in "${ok[@]+"${ok[@]}"}"; do
    r="$(row "$id" "$all")"
    name="$(jq -r .name <<<"$r")"
    b="$(jq -r .before.serving "$state/$id.json")"
    st="$(jq -r '.last_upgrade.status // "none"' <<<"$r")"
    rc="$(jq -r '.last_upgrade.reason_code // ""' <<<"$r")"
    if [ "$st" != succeeded ]; then
      if [ "$(jq -r .heartbeat_online <<<"$r")" = true ] && { [ "$st" = failed ] || [ "$st" = rolled_back ]; } && [ "$rc" != rollback_failed ]; then
        failed+=("$id"); say "$name：成功之后又改报 $st $rc（节点装回了旧版）"
      else
        trouble+=("$name：成功之后又改报 $st $rc")
      fi
    elif [ "$(jq -r '.binary_sha256 // ""' <<<"$r")" != "$(jq -r '.succeeded_sha256 // ""' "$state/$id.json")" ]; then
      trouble+=("$name：二进制已不是升级成功时的那个")
    elif [ "$(jq -r .heartbeat_online <<<"$r")" != true ]; then trouble+=("$name：升级后掉线")
    elif [ "$(jq -r .serving_node_count <<<"$r")" -lt "$b" ]; then trouble+=("$name：在跑的节点从 $b 台变成 $(jq -r .serving_node_count <<<"$r") 台")
    else
      okn=$((okn + 1))
      save_state "$id" "$(jq -c --arg at "$(date -u +%FT%TZ)" '{after: {binary_sha256, agent_version, serving: .serving_node_count, at: $at}}' <<<"$r")"
    fi
  done
  for id in "${failed[@]+"${failed[@]}"}"; do
    r="$(row "$id" "$all")"
    [ "$(jq -r .heartbeat_online <<<"$r")" = true ] || trouble+=("$(jq -r .name <<<"$r")：升级失败后没有重新连上面板")
  done
  [ ${#failed[@]} = 0 ] || [ "$worst" -ge 2 ] || worst=2
  [ ${#trouble[@]} = 0 ] || worst=3

  echo "server_instance_upgrades（最近，北京时间）："
  upgrade_rows "${todo[@]}"
  case "$worst" in
    0) say "结论：成功（$okn 台升到 $target）" ;;
    2) say "结论：有升级没成，节点仍在旧版上：停下这一轮，通知 xiaobai，开修复" ;;
    3) say "结论：要处理：$(printf '\n  %s' "${trouble[@]}")"
       say "掉线或二进制不对的那台跑 node-upgrade.sh rollback <id>；停下这一轮，通知 xiaobai" ;;
  esac
  exit "$worst"
}

cmd_status() {
  ids_arg "$@"
  login
  local all r id name f b sha problems=()
  fetch_servers; all=$ALL
  target_line
  for id in "$@"; do
    r="$(row "$id" "$all")"
    [ -n "$r" ] || { problems+=("$id：不存在"); continue; }
    name="$(jq -r .name <<<"$r")"
    f="$state/$id.json"
    printf '%s：%s，%s，在跑/在役节点 %s/%s，最近一次升级 %s\n' "$name" \
      "$(jq -r 'if .heartbeat_online then "在线" else "离线" end' <<<"$r")" "$(jq -r '.agent_version // "—"' <<<"$r")" \
      "$(jq -r .serving_node_count <<<"$r")" "$(jq -r .active_node_count <<<"$r")" \
      "$(jq -r 'if .last_upgrade == null then "—" else "\(.last_upgrade.status) \(.last_upgrade.target_version)" end' <<<"$r")"
    [ "$(jq -r .heartbeat_online <<<"$r")" = true ] || problems+=("$name：离线")
    case "$(jq -r '.last_upgrade.status // "none"' <<<"$r")" in
      failed | rolled_back | timed_out)
        [ -f "$f" ] && [ "$(jq -r '.rollback // empty' "$f")" != "" ] \
          || problems+=("$name：最近一次升级是 $(jq -r '"\(.last_upgrade.status) \(.last_upgrade.reason_code // "")"' <<<"$r")") ;;
    esac
    if [ -f "$f" ] && [ "$(jq -r '.after.binary_sha256 // empty' "$f")" = "" ] && [ "$(jq -r '.rollback // empty' "$f")" = "" ]; then
      problems+=("$name：这次升级没有记下成功后的基线（upgrade 没以 0 结束）")
    fi
    if [ ! -f "$f" ] && [ "$(jq -r '.last_upgrade.status // "none"' <<<"$r")" != succeeded ]; then
      problems+=("$name：本 orb 没有它的升级记录，后台的最近一次升级也不是 succeeded，判断不了")
    fi
    if [ -f "$f" ]; then
      sha="$(jq -r '.after.binary_sha256 // empty' "$f")"
      if [ "$(jq -r '.rollback // empty' "$f")" != "" ]; then
        [ "$(jq -r '.binary_sha256 // ""' <<<"$r")" = "$(jq -r .rollback.binary_sha256 "$f")" ] \
          || problems+=("$name：手动回退后的二进制又变了")
      elif [ -n "$sha" ] && [ "$(jq -r '.binary_sha256 // ""' <<<"$r")" != "$sha" ]; then
        problems+=("$name：二进制已不是升级后的那个（被装回旧版或另装过）")
      fi
      b="$(jq -r '.before.serving // 0' "$f")"
    else
      b="$(jq -r .active_node_count <<<"$r")"
    fi
    [ "$(jq -r .serving_node_count <<<"$r")" -ge "$b" ] || problems+=("$name：在跑的节点 $(jq -r .serving_node_count <<<"$r") 台，升级前 $b 台")
  done
  if [ ${#problems[@]} -gt 0 ]; then
    say "结论：要处理：$(printf '\n  %s' "${problems[@]}")"
    exit 3
  fi
  say "结论：正常"
}

# 这台服务器下身份有效的机器数（root 只读事务）
machine_count() {
  ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA -c \"SELECT count(*) /* machines */ FROM server_instances si WHERE si.server_id = '$1' AND EXISTS (SELECT 1 FROM server_identities i WHERE i.instance_id = si.id AND i.status = 'active')\""
}

# revert_rows <服务器 id> <epoch 秒>：这次发起的退回任务，一台机器一行「是否主机器|状态|原因码」（root 只读事务）
revert_rows() {
  ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA -c \"SELECT /* reverts */ (u.instance_id = u.server_id)::text, u.status, coalesce(u.reason_code, '-') FROM server_instance_upgrades u WHERE u.server_id = '$1' AND u.kind = 'revert' AND u.created_at >= to_timestamp($2) ORDER BY u.created_at, u.instance_id\""
}

# revert_channel <服务器 id>：经通道退回（POST /v1/servers/revert，面板让这台服务器下每台能退的机器自己装回上一次在线升级
# 之前的那一版，限升级后 48 小时内），逐台机器核对这次的任务（服务器上的汇总会漏掉没建上任务或目标不同的机器）。
# 每台都退回成功、服务器在线就以 0 结束整个脚本；面板一台都没发出去，或主机器自己被拒（apply_failed）、没连着而没有在途任务时
# 返回 1，由调用方登录节点机装回主机器（那一路只管主机器）；主机器已经退回了（它的 .prev 此时是刚换下的新版，
# 再登录装回 .prev 会把新版装回去）或别的结局，以 3 结束交人。
revert_channel() {
  local id=$1 r name key t0 rows deadline total main ok bad
  r="$(row "$id" "$ALL")"; name="$(jq -r .name <<<"$r")"
  key="node-revert-$(cat /proc/sys/kernel/random/uuid)"
  t0=$(($(date +%s) - 5))
  api POST /servers/revert "$(jq -nc --arg id "$id" '{server_ids: [$id]}')" "$key"
  if [ "$HTTP_CODE" != 200 ]; then
    say "$name：面板没有经通道退回（HTTP $HTTP_CODE $(errmsg "$HTTP_BODY")），改上节点机"; return 1
  fi
  if [ "$(jq -r --arg id "$id" '.results[] | select(.server_id == $id) | .ok' <<<"$HTTP_BODY")" != true ]; then
    say "$name：经通道退不了（$(jq -r --arg id "$id" '.results[] | select(.server_id == $id) | .reason // "unknown"' <<<"$HTTP_BODY")），改上节点机"; return 1
  fi
  say "$name：已经通道下发「装回上一版」，等每台机器的结局"
  deadline=$(($(date +%s) + wait_max)) rows=''
  while [ "$(date +%s)" -lt "$deadline" ]; do
    sleep "$poll"
    rows="$(revert_rows "$id" "$t0")" || rows=''
    [ -n "$rows" ] && ! grep -qE '\|(sent|staged)\|' <<<"$rows" && break
  done
  echo "server_instance_upgrades（最近，北京时间）："
  upgrade_rows "$id"
  [ -n "$rows" ] && ! grep -qE '\|(sent|staged)\|' <<<"$rows" \
    || die "$name：经通道退回等了 ${wait_max} 秒还有机器没有结局（或读不到任务）：上机看，告诉 xiaobai" 3
  main="$(awk -F'|' '$1 == "true" {print $2 "|" $3}' <<<"$rows" | tail -n 1)"
  ok="$(grep -c '|succeeded|' <<<"$rows" || true)"
  bad="$(grep -vc '|succeeded|' <<<"$rows" || true)"
  total="$(machine_count "$id" 2>/dev/null)" && [[ "$total" =~ ^[0-9]+$ ]] || total=
  fetch_servers; r="$(row "$id" "$ALL")"
  if [ "${main%%|*}" = succeeded ]; then
    if [ "$bad" = 0 ] && [ -n "$total" ] && [ "$ok" -ge "$total" ] && [ "$(jq -r .heartbeat_online <<<"$r")" = true ]; then
      save_state "$id" "$(jq -c --arg at "$(date -u +%FT%TZ)" '{rollback: {binary_sha256, at: $at, via: "channel"}}' <<<"$r")"
      say "结论：$name 的 $ok 台机器都已经通道回到上一版（主机器 $(jq -r '.agent_version // "—"' <<<"$r")）并在线"
      exit 0
    fi
    die "$name：主机器已经通道退回，但这台服务器 ${total:-?} 台机器里只有 $ok 台退回成功（见上表；没有任务的是没连着或没有可退的）。不要再登录节点机装回 .prev（主机器的 .prev 已是刚换下的新版）：其余几台经 Komari 或按 RUNBOOK 17.3 逐台处理，告诉 xiaobai" 3
  fi
  case "$main" in
    "" | "failed|apply_failed" | "failed|not_connected")
      say "$name：主机器没经通道退回（${main:-没有任务}），改上节点机装回主机器"
      [ "$ok" = 0 ] || say "注意：这台服务器另有 $ok 台已经通道退回，不用再处理"
      return 1 ;;
  esac
  die "$name：主机器经通道退回没成（$main；退回后的旧版没连上面板时节点会再装回新版）：上机看，告诉 xiaobai" 3
}

cmd_rollback() {
  [ $# = 1 ] || die "rollback 一次一台" 64
  ids_arg "$1"
  login
  local id=$1 all r name host out prev tmp rc=0
  fetch_servers; all=$ALL
  r="$(row "$id" "$all")"
  [ -n "$r" ] || die "没有这台服务器：$id"
  name="$(jq -r .name <<<"$r")"
  # 先经通道退回（一台服务器下的每台机器都退得了）；退不了再登录节点机，只退得了主机器
  revert_channel "$id" || true
  [ -n "${NODE_SSH_PASSWORD:-}" ] || die "没有 NODE_SSH_PASSWORD：这台要经 Komari 或手动按 RUNBOOK 17.3 回退，告诉 xiaobai" 3
  host="${NODE_SSH_HOST:-$(jq -r '.public_ipv4 // .public_ipv6 // .ddns_host // .hostname // empty' <<<"$r")}"
  [ -n "$host" ] || die "$name 没有记录地址：设 NODE_SSH_HOST 再跑" 3
  local machines
  # 查不到几台机器时不当成一台：照样先回退主机器，结尾以 3 交人核对其余机器
  machines="$(machine_count "$id" 2>/dev/null)" && [[ "$machines" =~ ^[0-9]+$ ]] || machines=
  if [ -z "$machines" ]; then
    say "查不到 $name 下有几台机器：先回退主机器，其余机器要人核对"
  elif [ "$machines" -gt 1 ]; then
    say "$name 下有 $machines 台机器：这里只回退主机器，另外 $((machines - 1)) 台面板没记登录地址，要人处理"
  fi
  say "$name：上节点机装回 .prev"
  tmp="$(mktemp -d)"
  trap 'rm -rf -- "$tmp"; logout' EXIT
  printf '#!/bin/sh\nprintf "%%s\\n" "$NODE_PASS"\n' >"$tmp/askpass"
  chmod 0700 "$tmp/askpass"
  install -d -m 0700 "$HOME/.ssh"
  # 口令经 SSH_ASKPASS 从环境变量读，不进参数表；只用口令认证，首次连接记下主机公钥
  out="$(NODE_PASS="$NODE_SSH_PASSWORD" SSH_ASKPASS="$tmp/askpass" SSH_ASKPASS_REQUIRE=force DISPLAY=:0 \
    timeout 120 ssh -o PubkeyAuthentication=no -o PreferredAuthentications=password,keyboard-interactive \
      -o NumberOfPasswordPrompts=1 -o UserKnownHostsFile="$HOME/.ssh/nodes_known_hosts" -o StrictHostKeyChecking=accept-new \
      -o ConnectTimeout=10 -p "${NODE_SSH_PORT:-22}" "root@$host" 'bash -s' 2>&1 <<'NODE'
set -eu
b=/usr/local/bin/pandora-native
[ -x "$b.prev" ] || { echo "没有可用的 $b.prev：按 RUNBOOK 17.3 重跑接入命令"; exit 3; }
cur="$(sha256sum "$b" | cut -c1-64)"; prev="$(sha256sum "$b.prev" | cut -c1-64)"
[ "$cur" != "$prev" ] || { echo ".prev 与当前二进制相同，没有旧版可回"; exit 3; }
systemctl stop pandora-native-upgrade.path pandora-native-upgrade.service
install -m 0755 -o root -g root "$b.prev" "$b.new"
mv -f "$b.new" "$b"
systemctl reset-failed pandora-native || true
systemctl restart pandora-native
rm -f /var/lib/pandora-native-upgrade/*
rm -f /var/lib/pandora-native/upgrade/{request,next,next.tmp,manifest.json,manifest.json.sig,applying,healthy}
systemctl reset-failed pandora-native-upgrade.path pandora-native-upgrade.service || true
systemctl start pandora-native-upgrade.path
echo "prev=$prev"
NODE
  )" || rc=$?
  printf '%s\n' "$out" | grep -v '^prev=' | sed -E 's#([0-9]{1,3}\.){3}[0-9]{1,3}#<IP>#g' || true
  prev="$(printf '%s\n' "$out" | sed -n 's/^prev=\([0-9a-f]\{64\}\)$/\1/p')"
  [ "$rc" = 0 ] && [ -n "$prev" ] || die "$name：节点机上回退没做成（退出码 $rc）。SSH 连不上就经 Komari 或手动按 RUNBOOK 17.3 做，告诉 xiaobai" 3
  save_state "$id" "$(jq -nc --arg p "$prev" --arg at "$(date -u +%FT%TZ)" '{rollback: {binary_sha256: $p, at: $at}}')"
  say "$name：已装回 .prev（${prev:0:16}），等它重新连上面板"
  local deadline=$(($(date +%s) + 180))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    sleep "$poll"
    fetch_servers; r="$(row "$id" "$ALL")"
    if [ "$(jq -r .heartbeat_online <<<"$r")" = true ] && [ "$(jq -r '.binary_sha256 // ""' <<<"$r")" = "$prev" ]; then
      if [ -z "$machines" ]; then
        die "$name 的主机器已回到旧版（$(jq -r '.agent_version // "—"' <<<"$r")）并在线；查不到这台服务器下有几台机器：在后台「服务器 → 机器」核对有没有别的机器要回退，经 Komari 或按 RUNBOOK 17.3 逐台回退，告诉 xiaobai" 3
      elif [ "$machines" -gt 1 ]; then
        die "$name 的主机器已回到旧版（$(jq -r '.agent_version // "—"' <<<"$r")）并在线；另外 $((machines - 1)) 台加进来的机器没回退：在后台「服务器 → 机器」看它们的地址与版本，经 Komari 或按 RUNBOOK 17.3 逐台回退，告诉 xiaobai" 3
      fi
      say "结论：$name 已回到旧版（$(jq -r '.agent_version // "—"' <<<"$r")）并在线"
      exit 0
    fi
  done
  die "$name：装回了旧版，但 3 分钟内没以旧版连上面板：上机看 journalctl -u pandora-native，告诉 xiaobai" 3
}

#--- 轮次 ---
tool=/var/lib/pandora-upgrade/tool
thread_ref="${AMP_CURRENT_THREAD_ID:-}"
[[ "$thread_ref" =~ ^T-[A-Za-z0-9-]+$ ]] || thread_ref=-
declare -A R=()

# 面板机上的 node-round.sh：轮次子命令开头先传本检出的那份（与 deploy.sh 传 upgrade.sh 同一个目录）；
# 本检出比面板机上的旧时拒绝（push-tool.sh），免得定时器调的子命令旧脚本不认
# shellcheck source=push-tool.sh
. "$here/push-tool.sh"
push_round_sh() { push_tool "$here/node-round.sh" || die "没传 node-round.sh（原因见上）：先更新本检出再跑"; }
round_sh() { ssh prod "bash $tool/node-round.sh $*"; }
# 轮次状态读进 R（KEY=VALUE）
load_round() {
  local out k v
  R=()
  out="$(round_sh status)" || die "读不出轮次状态（node-round.sh status）"
  while IFS='=' read -r k v; do [ -z "$k" ] || R[$k]="$v"; done <<<"$out"
}
minutes_since() { echo $(( ($(date +%s) - ${1:-0}) / 60 )); }

# 只读查每台就绪服务器的架构、在役节点的协议、5 分钟内的在线用户（选金丝雀用），TSV
coverage_rows() {
  ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=20s' /opt/pandora/deploy/psql.sh -X -qtA -F '|'" <<'SQL'
SELECT s.id, coalesce(s.architecture, '-'),
  coalesce((SELECT string_agg(DISTINCT n.node_type, ',') FROM nodes n
            WHERE n.server_id = s.id AND n.deleted_at IS NULL AND n.serving_status = 'active' AND n.node_type IS NOT NULL), '-'),
  (SELECT count(DISTINCT a.subscription_id) FROM node_alive_ips a JOIN nodes n ON n.id = a.node_id
     WHERE n.server_id = s.id AND a.last_seen_at > now() - interval '5 minutes')
FROM servers s WHERE s.deleted_at IS NULL AND s.status = 'ready';
SQL
}

# 选第 1 步的那一台：能升、在线、有在跑节点的里面，固定试点 NODE_PILOT_IDS 的第一台；没设就挑覆盖「协议、架构」最多的
# （同样多挑用户少的），在线用户不超过全部的 10%
pick_first() { # <服务器列表 json> <coverage TSV> → 一个 id
  jq -r --arg pilots "${NODE_PILOT_IDS:-}" --rawfile cov <(printf '%s\n' "$2") '
    ($cov | split("\n") | map(select(length > 0) | split("|")
      | {key: .[0], value: {arch: .[1], types: (.[2] | split(",") | map(select(. != "-"))), users: (.[3] | tonumber)}}) | from_entries) as $c
    | ([$c[] | .users] | add // 0) as $total
    | [.servers[] | select(.upgrade.available and .heartbeat_online and .serving_node_count > 0)
        | . as $s | ($c[$s.id] // {arch: "-", types: [], users: 0}) as $x
        | {id, users: $x.users, gain: (($x.types | length) + (if $x.arch == "-" then 0 else 1 end)),
           pilot: (($pilots | split(" ") | map(select(length > 0)) | index($s.id)))}] as $cand
    | ([$cand[] | select(.pilot != null)] | sort_by(.pilot) | .[0].id) //
      ([$cand[] | select(.users <= $total * 0.1)] | sort_by(-.gain, .users) | .[0].id) // empty' <<<"$1"
}

# 一步：拿变更标记（只在下发的这十几分钟里占，忙退 6）、记这一步与基线（不够退 7）、在线升级（不再干等 5 分钟：
# 健康闸接着盯）、记升完、放掉标记
run_wave() { # <n> <id>…
  local n=$1 rc=0 chunk=()
  shift
  round_sh lease node-wave 20 "${R[VERSION]}" "$thread_ref" || {
    rc=$?
    if [ "$rc" = 6 ]; then
      # 只为读标记到期时刻刷新一次状态；读不出来也照样给出时刻（按没有标记算，11 分钟内）并退 6，不改退出码
      local out k v
      R[MARKER_UNTIL]=""
      if out="$(round_sh status 2>/dev/null)"; then
        while IFS='=' read -r k v; do [ "$k" != MARKER_UNTIL ] || R[MARKER_UNTIL]="$v"; done <<<"$out"
      fi
      say "下一步：$(bj "$(wake_at)")"; exit 6
    fi
    die "拿不到变更标记（node-round.sh lease 退出码 $rc）"
  }
  rc=0; printf '%s\n' "$@" | round_sh wave "$n" || rc=$?
  if [ "$rc" != 0 ]; then
    round_sh unlease >/dev/null || true
    if [ "$rc" = 7 ]; then [ "$n" != 1 ] || round_sh end ok >/dev/null || true; exit 7; fi
    die "记不下第 $n 步（node-round.sh wave 退出码 $rc）"
  fi
  say "第 $n 步：$# 台服务器（每台下面的机器一起升）"
  # 一次最多 50 台：多了分几次发，一次失败就不再发
  while [ $# -gt 0 ]; do
    chunk=("${@:1:50}"); shift $(( $# < 50 ? $# : 50 ))
    ( trap logout EXIT; settle=0; cmd_upgrade "${chunk[@]}" ) || { rc=$?; break; }
  done
  if [ "$rc" != 0 ]; then
    round_sh unlease >/dev/null || true
    say "结论：第 $n 步没升成（node-upgrade.sh upgrade 退出码 $rc，上面列了是哪台、怎么处理）：照上面处理那几台，再跑 round-stop <那几台的 id> 停下这一轮，通知 xiaobai"
    exit "$rc"
  fi
  round_sh wave-done "$n" >/dev/null || die "记不下第 $n 步升完（node-round.sh wave-done）"
  round_sh unlease >/dev/null || true
  say "第 $n 步升完，健康闸开始盯它们"
}

# 第 3 步留下不升的：每个权限组（node_pool_members）在第 3 步之后要还剩一台在线、不是这一版、不在这一步里的服务器，这样晚高峰里
# 新版出了毛病，每组的用户还连得上一台旧版。已经有这样一台的组不用留；组里的服务器都升过了或都离线的留不了。
# 贪心挑：每次留能顾到最多还没顾到的组的那台（一样多取 id 小的），直到每组都顾到
pool_rows() { # ON_ERROR_STOP：查询出错（超时）时 psql 缺省照样退 0，空输出会被当成「没有权限组」而一个都不留
  ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=20s' /opt/pandora/deploy/psql.sh -X -v ON_ERROR_STOP=1 -qtA -F '|'" <<'SQL'
SELECT DISTINCT m.pool_id, n.server_id FROM node_pool_members m JOIN nodes n ON n.id = m.node_id
WHERE n.deleted_at IS NULL AND n.serving_status = 'active' AND n.server_id IS NOT NULL;
SQL
}
holdback_ids() { # <服务器列表 json> <pool_rows 的输出> <版本> <这一步的 id，一行一个> → 留下的 id，一行一个
  jq -r --arg v "$3" --rawfile rows <(printf '%s\n' "$2") --rawfile want <(printf '%s\n' "$4") '
    ($want | split("\n") | map(select(length > 0))) as $ids
    | [.servers[] | select(.heartbeat_online and (.agent_version // "") != $v) | .id] as $old
    | [$rows | split("\n")[] | select(length > 0) | split("|") | {pool: .[0], server: .[1]}]
    | group_by(.pool) | map(map(.server))
    | map(select((any(.[]; . as $s | ($old | index($s)) != null and ($ids | index($s)) == null) | not)
                 and any(.[]; . as $s | ($ids | index($s)) != null))) as $need
    | {need: $need, pick: []}
    | until(.need == [];
        ([.need[][] | select(. as $s | ($ids | index($s)) != null)] | group_by(.) | map({id: .[0], n: length})
          | sort_by(-.n, .id) | .[0].id) as $p
        | .pick += [$p] | .need |= map(select(index($p) == null)))
    | .pick[]' <<<"$1"
}

# 这一轮能升的：后台显示「可升到」轮次锁定的那个版本的服务器 id
round_targets() { # <服务器列表 json> <版本>
  jq -r --arg v "$2" '.servers[] | select(.upgrade.available and .upgrade.target_version == $v and .heartbeat_online) | .id' <<<"$1"
}

bj() { TZ=Asia/Shanghai date -d "@$1" '+%m-%d %H:%M'; }

# 「下一步：<北京时间>」那一行给日程用。落在夜里（22:40 到 08:00，night_guard 同一个窗口）的时刻推到次日 08:01
daytime() { # <epoch 秒> → epoch 秒
  local next=$1 hm
  hm="$(TZ=Asia/Shanghai date -d "@$next" +%H%M)"
  if [ "$((10#$hm))" -ge 2240 ] || [ "$((10#$hm))" -lt 800 ]; then
    next="$(TZ=Asia/Shanghai date -d "$(TZ=Asia/Shanghai date -d "@$(( next + 9 * 3600 ))" +%F) 08:01" +%s)"
  fi
  echo "$next"
}

# 拿不到变更标记（面板在升级，或另一步正在下发）时下一次该醒的时刻（epoch 秒）：标记到期后 1 分钟。标记的 until 只是上限，
# 守护期一完 upgrade.sh 就删掉它，所以最多 11 分钟后先醒一次再看
wake_at() {
  local now_s next
  now_s="$(date +%s)"; next="${R[MARKER_UNTIL]:-0}"
  [ "$next" -gt "$now_s" ] 2>/dev/null || next=$now_s
  next=$(( next + 60 ))
  [ $(( next - now_s )) -le 660 ] || next=$(( now_s + 660 ))
  daytime "$next"
}

# 一步刚升完：打出它最早到点的时刻。第 3 步再盯 24 小时，其余绿满 30 分钟（健康闸每分钟数一次，多留 1 分钟）
say_next() { # <刚升完的步>
  local secs=$(( 31 * 60 ))
  [ "$1" != 3 ] || secs=$(( 86400 + 60 ))
  say "下一步：$(bj "$(daytime $(( $(date +%s) + secs )))")"
}

cmd_round_start() {
  local retry=""
  if [ "${1:-}" = --retry ]; then
    retry="${2:-}"; [ -n "$retry" ] || die "--retry 要写明上一次为什么不是版本的错" 64
  fi
  night_guard
  load_round
  [ "${R[ROUND]:-}" = none ] || die "已有一轮在进行（${R[VERSION]:-?}，第 ${R[WAVE]:-?} 步）：用 round-next 接着升，或 round-stop 停下"
  login
  local all id cov
  fetch_servers; all=$ALL
  target_line
  [ "$(jq '[.servers[] | select(.upgrade.available)] | length' <<<"$all")" -gt 0 ] || { say "结论：没有可升的服务器（节点端没有新版本），不开轮"; exit 0; }
  local rc=0
  if [ -n "$retry" ]; then
    printf '%s' "$retry" | ssh prod "cat >$tool/.retry" || die "传不上重试原因"
    round_sh start "$thread_ref" --retry '"$(cat '"$tool"'/.retry)"' || rc=$?
  else
    round_sh start "$thread_ref" || rc=$?
  fi
  [ "$rc" != 7 ] || exit 7
  [ "$rc" = 0 ] || die "开轮失败（node-round.sh start 退出码 $rc，原因见上）"
  load_round
  # 后台「可升到」的必须就是这一轮锁定的版本（开轮与面板升级撞上时不是）
  if jq -e --arg v "${R[VERSION]}" '[.servers[] | select(.upgrade.available and .upgrade.target_version != $v)] | length > 0' <<<"$all" >/dev/null; then
    round_sh end ok >/dev/null || true
    die "后台「可升到」的版本不是这一轮锁定的 ${R[VERSION]}（开轮时面板刚换过包？）：已收轮，过一阵再 round-start"
  fi
  cov="$(coverage_rows)" || die "读不出服务器的协议与在线用户"
  id="$(pick_first "$all" "$cov")"
  if [ -z "$id" ]; then
    round_sh end ok >/dev/null || true
    die "挑不出第 1 步的服务器（能升、在线、有在跑节点的一台都没有），已收轮"
  fi
  say "第 1 步：$(jq -r --arg id "$id" '.servers[] | select(.id == $id) | .name' <<<"$all")"
  logout
  run_wave 1 "$id"
  say "结论：开轮，节点端 ${R[VERSION]}${retry:+（重试）}；健康闸绿满 30 分钟后跑 round-next 开第 2 步"
  say_next 1
}

cmd_round_next() {
  load_round
  [ "${R[ROUND]:-}" = active ] || { say "结论：没有在进行的轮次"; exit 0; }
  local wave="${R[WAVE]:-0}" verdict="${R[GATE_VERDICT]:-}" due="${R[GATE_DUE_AT]:-}" now_s ready=0
  now_s="$(date +%s)"
  [ -z "${R[ROUND_OLD]:-}" ] || die "面板机上是上一版脚本开的轮次，新判据读不懂：跑 round-stop 收掉（查明是误判的话之后 round-start --retry）" 3
  [ -n "${R[WAVE${wave}_DONE]:-}" ] || die "第 $wave 步没记下升完（发起它的那次 round-start / round-next 没以 0 结束）：看 round-status，有问题的跑 round-stop" 3
  case "$verdict" in
    bad) say "结论：健康闸判坏（硬故障）：${R[GATE_PROBLEMS]:-}；跑 round-stop"; exit 3 ;;
    hold) say "结论：健康闸暂停了放量：${R[GATE_PROBLEMS]:-}；复核（拿样本重放、看那几台的日志与探测站），不是版本的错跑 round-resume，是就跑 round-stop"; exit 3 ;;
    ok) ;;
    paused)
      # 面板正在重启（pandora-serve 停着，或起来不到 2 分钟）：只有这一段不计数。3 分钟后健康闸又在数了，再加这一步还差的
      local next=$(( now_s + 180 ))
      if [ "$wave" = 3 ]; then
        say "结论：面板正在重启，健康闸这两分钟不判（第 3 步升完，还在盯 24 小时）"
        [ $(( ${R[WAVE3_DONE]} + 86400 )) -le "$next" ] || next=$(( ${R[WAVE3_DONE]} + 86400 ))
      else
        say "结论：面板正在重启，健康闸这两分钟不计数（绿了 ${R[GREEN]:-0}/30 分钟，不清零）"
        next=$(( next + (${R[GREEN]:-0} < 30 ? 30 - ${R[GREEN]:-0} : 0) * 60 ))
      fi
      say "下一步：$(bj "$(daytime "$next")")"
      exit 0 ;;
    *) say "结论：健康闸现在是 ${verdict:-没有结论}，过一阵再看"; exit 0 ;;
  esac
  # 到没到点自己核：健康闸 3 分钟内跑过、这一步升完后真绿满 30 分钟；第 3 步升完满 24 小时。DUE_AT 只用来报时刻
  if [ $(( now_s - ${R[GATE_AT]:-0} )) -le 180 ]; then
    if [ "$wave" = 3 ]; then [ $(( now_s - ${R[WAVE3_DONE]:-$now_s} )) -lt 86400 ] || ready=1
    else [ "${R[GREEN]:-0}" -lt 30 ] || ready=1; fi
  fi
  if [ "$ready" = 0 ]; then
    [ $(( now_s - ${R[GATE_AT]:-0} )) -le 180 ] || say "健康闸 3 分钟没跑：跑 round-status 重新起定时器"
    if [ "$wave" = 3 ]; then say "结论：第 3 步升完，还在盯 24 小时（绿了 ${R[GREEN]:-0} 分钟）"
    else say "结论：第 $wave 步升完后绿了 ${R[GREEN]:-0}/30 分钟"; fi
    [ -z "$due" ] || say "下一步：$(bj "$(daytime "$due")")"
    exit 0
  fi
  login
  local all ids=() total done_n want
  fetch_servers; all=$ALL
  mapfile -t ids < <(round_targets "$all" "${R[VERSION]}")
  if [ "$wave" = 4 ] || [ ${#ids[@]} = 0 ]; then
    round_sh end ok || die "收轮失败（node-round.sh end）"
    say "没升的服务器（离线、不支持在线升级、签名不对等，处理见 RUNBOOK 17.4、17.5，要问用户）："
    jq -r --arg v "${R[VERSION]}" '.servers[] | select(.status == "ready" and (.agent_version // "") != $v and (.upgrade.reason // "") != "serial_not_newer")
      | "  \(.name)：\(if .heartbeat_online then "在线" else "离线" end)，\(.upgrade.reason // (if .upgrade.available then "可升到 " + .upgrade.target_version else "—" end))"' <<<"$all"
    say "结论：这一轮升完，节点端 ${R[VERSION]}"
    exit 0
  fi
  night_guard
  # 轮次锁定的版本还在不在：别的版本出现在「可升到」里说明 pdnd-dist 没锁住，停下
  if jq -e --arg v "${R[VERSION]}" '[.servers[] | select(.upgrade.available and .upgrade.target_version != $v)] | length > 0' <<<"$all" >/dev/null; then
    die "后台「可升到」的版本不是这一轮锁定的 ${R[VERSION]}：pdnd-dist 没锁住（看面板升级的日志里 hold_dist 那一行），停下交 xiaobai" 3
  fi
  if [ "$wave" = 1 ]; then
    done_n="$(printf '%s' "${R[WAVE1_IDS]:-}" | tr ',' '\n' | grep -c . || true)"
    total=$(( done_n + ${#ids[@]} ))
    want=$(( (total + 9) / 10 - done_n )); (( want >= 1 )) || want=1
    ids=("${ids[@]:0:$want}")
  elif [ "$wave" = 2 ]; then
    local rows keep=()
    rows="$(pool_rows)" || die "读不出权限组里有哪些服务器"
    mapfile -t keep < <(holdback_ids "$all" "$rows" "${R[VERSION]}" "$(printf '%s\n' "${ids[@]}")")
    if [ ${#keep[@]} -gt 0 ]; then
      say "留 ${#keep[@]} 台旧版过晚高峰（每个权限组一台，第 4 步再升）：$(for k in "${keep[@]}"; do jq -r --arg id "$k" '.servers[] | select(.id == $id) | .name' <<<"$all"; done | paste -sd '、' -)"
      mapfile -t ids < <(printf '%s\n' "${ids[@]}" | grep -vxF -f <(printf '%s\n' "${keep[@]}") || true)
    fi
    [ ${#ids[@]} -gt 0 ] || die "第 3 步要升的服务器全被留下了（每个权限组都只剩这几台）：交 xiaobai 看要不要照旧全升" 3
  fi
  logout
  run_wave $((wave + 1)) "${ids[@]}"
  case "$wave" in
    1) say "结论：第 2 步升完；绿满 30 分钟后再跑 round-next" ;;
    2) say "结论：第 3 步升完；再盯 24 小时，到点 round-next 升留下的（第 4 步），没有就收轮" ;;
    *) say "结论：第 4 步升完；绿满 30 分钟后 round-next 收轮" ;;
  esac
  say_next $((wave + 1))
}

cmd_round_status() {
  load_round
  if [ "${R[ROUND]:-}" != active ]; then say "结论：没有在进行的轮次（取样到 ${R[SAMPLE_AT]:+$(bj "${R[SAMPLE_AT]}")}，攒了 ${R[SAMPLE_HOURS]:-0} 小时）"; exit 0; fi
  printf '节点端 %s（发版序号 %s%s），第 %s 步，开轮 %s\n' "${R[VERSION]}" "${R[SERIAL]}" "${R[RETRY]:+，重试：${R[RETRY]}}" "${R[WAVE]}" "$(bj "${R[STARTED]}")"
  printf '健康闸：%s，%s 前；这一步升完后绿了 %s 分钟%s\n' "${R[GATE_VERDICT]:-没有结论}" \
    "$( [ -n "${R[GATE_AT]:-}" ] && echo "$(minutes_since "${R[GATE_AT]}") 分钟" || echo '？')" "${R[GREEN]:-0}" \
    "$( [ -z "${R[GATE_DUE_AT]:-}" ] || echo "，下一步 $(bj "${R[GATE_DUE_AT]}")")"
  [ -z "${R[GATE_PROBLEMS]:-}" ] || printf '问题：%s\n' "${R[GATE_PROBLEMS]}"
  # 没到期的变更标记：面板的变更没完时硬故障只暂停，值班看这一行在不在（到期时刻是上限，面板的守护期一完就删）
  [ -z "${R[MARKER_KIND]:-}" ] || printf '变更标记：%s，最晚到 %s\n' "${R[MARKER_KIND]}" "$(bj "${R[MARKER_UNTIL]:-0}")"
  [ -z "${R[GATE_TIMER]:-}" ] || say "健康闸定时器没在跑，已重新起"
  case "${R[GATE_VERDICT]:-}" in
    bad) say "结论：健康闸判坏，跑 round-stop"; exit 3 ;;
    hold) say "结论：健康闸暂停了放量，复核后 round-resume 或 round-stop"; exit 3 ;;
  esac
  say "结论：正常"
}

cmd_round_resume() {
  local id
  for id in "$@"; do [[ "$id" =~ $uuid_re ]] || die "不是服务器 id：$id" 64; done
  round_sh resume "$@" || die "解除暂停失败（node-round.sh resume，原因见上）"
  say "结论：已解除暂停，健康闸从 0 重新数绿灯分钟；绿满 30 分钟后 round-next"
}

cmd_round_stop() {
  local id ids=() worst=0 rc why
  for id in "$@"; do [[ "$id" =~ $uuid_re ]] || die "不是服务器 id：$id" 64; done
  load_round
  [ "${R[ROUND]:-}" = active ] || { say "结论：没有在进行的轮次"; exit 0; }
  mapfile -t ids < <({ printf '%s\n' "${R[GATE_BAD]:-}" | tr ',' '\n'; printf '%s\n' "$@"; } | grep -E "$uuid_re" | awk '!seen[$0]++')
  for id in "${ids[@]+"${ids[@]}"}"; do
    rc=0; ( cmd_rollback "$id" ) || rc=$?
    [ "$rc" = 0 ] || worst=3
  done
  why="$(printf '%s' "${R[GATE_PROBLEMS]:-手动停下}" | tr -cd '[:print:]' | tr -d "'" | cut -c1-200)"
  round_sh end failed "'$why'" || die "收轮失败（node-round.sh end）"
  round_sh unlease >/dev/null || true
  if [ "$worst" != 0 ]; then
    say "结论：这一轮已停、节点端 ${R[VERSION]} 记为失败，但有服务器没退回（见上）：交 xiaobai 经 Komari 或重跑接入命令（RUNBOOK 17.3）"
    exit 3
  fi
  say "结论：这一轮已停，节点端 ${R[VERSION]} 记为失败，退回了 ${#ids[@]} 台。查明是误判或工具问题时 round-start --retry '<为什么>' 重试一次；否则在开发项目开修复，通知 xiaobai"
}

case "${1:-}" in
  round-start) shift; push_round_sh; cmd_round_start "$@" ;;
  round-next) push_round_sh; cmd_round_next ;;
  round-status) push_round_sh; cmd_round_status ;;
  round-resume) shift; push_round_sh; cmd_round_resume "$@" ;;
  round-stop) shift; push_round_sh; cmd_round_stop "$@" ;;
  list) shift; cmd_list "$@" ;;
  upgrade) shift; cmd_upgrade "$@" ;;
  status) shift; cmd_status "$@" ;;
  rollback) shift; cmd_rollback "$@" ;;
  *) awk 'NR > 1 && !/^#/ {exit} NR > 1' "$0" >&2; exit 64 ;;
esac
