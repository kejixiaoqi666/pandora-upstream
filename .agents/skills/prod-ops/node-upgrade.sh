#!/usr/bin/env bash
# 节点在线升级（RUNBOOK 第 17 章）：在运维 orb 里经 ssh prod 在面板机本机调后台接口（127.0.0.1:9001，不经公网与 nginx），
# 对指定服务器发起在线升级、等结局，再查 server_upgrades 与在线情况；出事时说清楚，要回退时上节点机装回旧版。
#
#   node-upgrade.sh list                    全部服务器：在线、版本、能不能升、最近一次升级、在跑的节点数，及面板发布包里的目标版本（只读）
#   node-upgrade.sh upgrade <服务器 id>...   对这几台发起在线升级（一次最多 50 台），等每台的结局，再观察 PANDORA_NODE_UPGRADE_SETTLE 秒
#                                           （缺省 300）看还在不在线
#   node-upgrade.sh status <服务器 id>...    只读复查：在线、二进制还是不是升级后的那个、在跑的节点数有没有比升级前少（观察期巡检用）
#   node-upgrade.sh rollback <服务器 id>     上节点机按 RUNBOOK 17.3 装回 .prev（root 口令取 secret NODE_SSH_PASSWORD），等它重新连上面板
#
# 退出码：0 正常；1 出错（参数、连不上、接口报错、这几台现在不能升）；2 有一台升级没成、节点仍在旧版上且在线（发不出去、
# failed、rolled_back：节点自己装回了旧版）；3 要处理（超时、rollback_failed、成功后又改报失败或回退、升级后掉线、二进制被换回、
# 在跑的节点少了，回退也没成）；4 脚本登不进后台（两步验证、人机验证、账号口令不对、被拦）：停下问 xiaobai，不绕过
# （登录被限频 429 是 1，过 15 分钟再跑）；
# 5 北京时间 22:40 到次日 08:00 不发起升级（23:00 前要升完；list、status、rollback 不受限）。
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

upgrade_rows() { # 最近的 server_upgrades（root 只读事务）；地址换成 <地址>，结果可以直接贴进报告
  local ids
  ids="$(printf "'%s'," "$@")"
  ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA -F ' | ' -c \"SELECT s.name, u.status, coalesce(u.reason_code, '-'), coalesce(left(u.detail, 200), '-'), coalesce(u.from_version, '-'), u.target_version, to_char(u.created_at AT TIME ZONE 'Asia/Shanghai', 'MM-DD HH24:MI'), coalesce(to_char(u.finished_at AT TIME ZONE 'Asia/Shanghai', 'MM-DD HH24:MI'), '-') FROM server_upgrades u JOIN servers s ON s.id = u.server_id WHERE u.server_id IN (${ids%,}) ORDER BY u.created_at DESC LIMIT $(($# * 2))\"" \
    | sed -E 's#[a-z]+://[^ |]+#<地址>#g; s#([0-9]{1,3}\.){3}[0-9]{1,3}#<IP>#g' \
    || echo "（读 server_upgrades 失败）"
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

  echo "server_upgrades（最近，北京时间）："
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

cmd_rollback() {
  [ $# = 1 ] || die "rollback 一次一台" 64
  ids_arg "$1"
  [ -n "${NODE_SSH_PASSWORD:-}" ] || die "没有 NODE_SSH_PASSWORD：这台要经 Komari 或手动按 RUNBOOK 17.3 回退，告诉 xiaobai" 3
  login
  local id=$1 all r name host out prev tmp rc=0
  fetch_servers; all=$ALL
  r="$(row "$id" "$all")"
  [ -n "$r" ] || die "没有这台服务器：$id"
  name="$(jq -r .name <<<"$r")"
  host="${NODE_SSH_HOST:-$(jq -r '.public_ipv4 // .public_ipv6 // .ddns_host // .hostname // empty' <<<"$r")}"
  [ -n "$host" ] || die "$name 没有记录地址：设 NODE_SSH_HOST 再跑" 3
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
      say "结论：$name 已回到旧版（$(jq -r '.agent_version // "—"' <<<"$r")）并在线"
      exit 0
    fi
  done
  die "$name：装回了旧版，但 3 分钟内没以旧版连上面板：上机看 journalctl -u pandora-native，告诉 xiaobai" 3
}

case "${1:-}" in
  list) shift; cmd_list "$@" ;;
  upgrade) shift; cmd_upgrade "$@" ;;
  status) shift; cmd_status "$@" ;;
  rollback) shift; cmd_rollback "$@" ;;
  *) awk 'NR > 1 && !/^#/ {exit} NR > 1' "$0" >&2; exit 64 ;;
esac
