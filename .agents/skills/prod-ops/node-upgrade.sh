#!/usr/bin/env bash
# 节点的回退与轮次的手动操作（RUNBOOK 第 17 章）。升节点（点名或交给轮次）、看版本与进度一律走统一入口 prod-upgrade.sh，
# 执行程序是面板机上的 node-round.sh；这里只剩出事时的退回与值班对轮次的复核：
#
#   node-upgrade.sh rollback <服务器 id> [--to <摘要>]
#                                           退回到指定的那一版（主机器二进制的 sha256；缺省取它最近一次成功的在线升级之前的摘要，
#                                           即 server_instance_upgrades 的 from_sha256，没有就退出码 3、什么都不做）。已经是那一版并在线就直接算成功；
#                                           先经通道退回（经面板机本机的后台接口 127.0.0.1:9001，面板让这台服务器下每台机器自己装回
#                                           上一次在线升级之前的那一版，限升级后 48 小时内，等它以旧版连上）；面板或节点说退不了时，
#                                           上节点机按 RUNBOOK 17.3 装回 .prev（root 口令取 secret NODE_SSH_PASSWORD），这一路一个服务器 id
#                                           下有几台机器时只回退主机器（面板只记了它的地址），其余几台交人（退出码 3）。
#                                           节点机上只在 .prev 的摘要等于目标时才装（通道退回过一次后 .prev 是换下来的坏版，不盲装）
#   node-upgrade.sh round-start [--retry <为什么>]  手动开一轮：这个版本失败过一次、查明那次不是版本的错（误判、工具问题）时带
#                                           --retry 写明原因，只许重试一次（平时面板机自己开轮，失败过的版本不自己开）
#   node-upgrade.sh round-status            轮次、健康闸与推进；健康闸定时器没了（面板机重启过）或是旧版起的就重新起
#   node-upgrade.sh round-resume [--note '<不归开发：现象>'] [服务器 id…]
#                                           复核过暂停（hold）不是版本的错：解除暂停，面板机接着推进（健康闸暂停的那几台这一轮
#                                           不再判影响用户的两项；推进暂停里没下发、没升成、等不到结局的那几台这一步不再等）。
#                                           --note 把复核结论记进这一轮（收轮时进记录）：机器、线路、配置的问题只记这里
#   node-upgrade.sh round-stop [服务器 id…]  停下这一轮：退回健康闸判坏的与给出的服务器，记这个版本失败与原因，收轮
#
# 一个服务器 id 下可以有几台机器（后台「服务器 → 机器」）：server_instance_upgrades 一台机器一行，退回逐台核对。
#
# 退出码：0 正常；1 出错（参数、连不上、接口报错；轮次子命令的检出比面板机上的 node-round.sh 旧：先更新检出，见 push-tool.sh）；
# 3 要处理（回退没成、多机服务器只回退了主机器、轮次判坏或暂停）；4 脚本登不进后台（两步验证、人机验证、账号口令不对、被拦）：
# 停下问 xiaobai，不绕过（登录被限频 429 是 1，过 15 分钟再跑）；7 round-start 时基线还在攒（面板机取样不够 30 分钟）。
#
# 先跑 connect.sh（root）。后台账号取 secret PROD_ADMIN_EMAIL、PROD_ADMIN_PASSWORD：经环境交给 jq 拼请求体，经 ssh 的标准输入
# 交给面板机上的 curl --config -，不进任何命令行参数；用完登出。回退的事实（二进制摘要）记在 PANDORA_NODE_UPGRADE_STATE
# （缺省本仓库的 .amp/in/orb-backup/node-upgrade/，每台一个 json）。
set -euo pipefail
export LC_ALL=C.UTF-8
here="$(cd "$(dirname "$0")" && pwd -P)"
repo="$(cd "$here/../../.." && pwd -P)"
export SSH_AUTH_SOCK="${SSH_AUTH_SOCK_PROD:-$HOME/.ssh/prod/agent.sock}"
state="${PANDORA_NODE_UPGRADE_STATE:-$repo/.amp/in/orb-backup/node-upgrade}"
poll="${PANDORA_NODE_UPGRADE_POLL:-15}"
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

ids_arg() {
  [ $# -ge 1 ] || die "要给服务器 id（node-upgrade.sh list 看）" 64
  [ $# -le 50 ] || die "一次最多 50 台（后台接口的上限）" 64
  local id
  for id in "$@"; do [[ "$id" =~ $uuid_re ]] || die "不是服务器 id：$id" 64; done
}

row() { jq -c --arg id "$1" '.servers[] | select(.id == $id)' <<<"$2"; }

upgrade_rows() { # 最近的 server_instance_upgrades，一台机器一行（root 只读事务；在线升级按机器下发）；地址换成 <地址>，结果可以直接贴进报告
  local ids
  ids="$(printf "'%s'," "$@")"
  ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA -F ' | ' -c \"SELECT s.name, coalesce(si.hostname, left(si.id::text, 8)) || CASE WHEN si.id = s.id THEN '（主）' ELSE '' END, u.status, coalesce(u.reason_code, '-'), coalesce(left(u.detail, 200), '-'), coalesce(u.from_version, '-'), u.target_version, to_char(u.created_at AT TIME ZONE 'Asia/Shanghai', 'MM-DD HH24:MI'), coalesce(to_char(u.finished_at AT TIME ZONE 'Asia/Shanghai', 'MM-DD HH24:MI'), '-') FROM server_instance_upgrades u JOIN servers s ON s.id = u.server_id JOIN server_instances si ON si.id = u.instance_id WHERE u.server_id IN (${ids%,}) AND u.created_at > now() - interval '1 day' ORDER BY u.created_at DESC, s.name, si.created_at LIMIT $(($# * 20))\"" \
    | sed -E 's#[a-z]+://[^ |]+#<地址>#g; s#([0-9]{1,3}\.){3}[0-9]{1,3}#<IP>#g' \
    || echo "（读 server_instance_upgrades 失败）"
}

save_state() { # <id> <并进记录的 json 对象>
  install -d -m 0700 "$state"
  local f="$state/$1.json" cur='{}'
  [ ! -f "$f" ] || cur="$(cat "$f")"
  jq --argjson x "$2" '. + $x' <<<"$cur" >"$f.tmp" && mv -f "$f.tmp" "$f"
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
revert_channel() { # <服务器 id> <目标摘要>
  local id=$1 to=$2 r name key t0 rows deadline total main ok bad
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
    [ "$(jq -r '.binary_sha256 // ""' <<<"$r")" = "$to" ] \
      || die "$name：主机器经通道退回了，但现在的摘要（$(jq -r '.binary_sha256 // "—"' <<<"$r" | cut -c1-16)）不是要回到的那一版（${to:0:16}）：上机看，告诉 xiaobai" 3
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

# target_of <服务器 id>：主机器最近一次成功的在线升级之前的「版本 Tab 摘要」（server_instance_upgrades 的 from_*，root 只读事务）。
# 面板经通道退回的目标也是它（fleet 的 reverts.go），退回任务（kind = revert）不算，所以退过一次以后目标不变。
# 最近那一次缺升级前的摘要时打出「-」（调用方当没有目标），不往更早的升级找：那不是面板会退回的那一版
target_of() {
  ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA -F '	' -c \"SELECT /* revert target */ coalesce(from_version, '-'), coalesce(from_sha256, '-') FROM server_instance_upgrades WHERE server_id = '$1' AND instance_id = server_id AND kind = 'upgrade' AND status = 'succeeded' ORDER BY created_at DESC LIMIT 1\""
}

cmd_rollback() {
  { [ $# = 1 ] || { [ $# = 3 ] && [ "$2" = --to ]; }; } || die "rollback <服务器 id> [--to <摘要>]，一次一台" 64
  ids_arg "$1"
  local id=$1 to="${3:-}" tver='' t ch all r name host out now tmp rc=0 machines
  # 通道退回装的是面板自己选的那一版（最近一次成功升级之前的）：--to 给的不是它（或查不到）就不走通道，只走核对摘要的节点机那一路
  t="$(target_of "$id")" || t=''
  ch="${t#*$'\t'}"
  [[ "$ch" =~ ^[0-9a-f]{64}$ ]] || ch=''
  # 只在没给 --to 时用缺省目标：给了空的 --to（调用方的变量是空的）照样当没有目标，退 3
  if [ $# = 1 ]; then to="$ch" tver="${t%%$'\t'*}"; fi
  [[ "$to" =~ ^[0-9a-f]{64}$ ]] \
    || die "不知道 $id 该回到哪一版（没有它成功的在线升级记录、记录里没有升级前的摘要，或 --to 不是 sha256）：什么都没做。查清后带 --to <摘要> 再跑，告诉 xiaobai" 3
  login
  fetch_servers; all=$ALL
  r="$(row "$id" "$all")"
  [ -n "$r" ] || die "没有这台服务器：$id"
  name="$(jq -r .name <<<"$r")"
  say "$name：退回目标 ${tver:+$tver，}摘要 ${to:0:16}"
  # 查不到几台机器时不当成一台：照样先回退主机器，结尾以 3 交人核对其余机器
  machines="$(machine_count "$id" 2>/dev/null)" && [[ "$machines" =~ ^[0-9]+$ ]] || machines=
  # 只有一台机器、它已经是目标那一版并在线：不再退（再退一次会被节点拒绝，转到节点机就可能把刚换下的坏版装回去）。
  # 几台机器的服务器照常走下去：主机器是目标不等于别的机器也是
  if [ "$machines" = 1 ] && [ "$(jq -r '.binary_sha256 // ""' <<<"$r")" = "$to" ] && [ "$(jq -r .heartbeat_online <<<"$r")" = true ]; then
    say "结论：$name 已经是要回到的那一版（$(jq -r '.agent_version // "—"' <<<"$r")）并在线，不用退"
    exit 0
  fi
  # 先经通道退回（一台服务器下的每台机器都退得了）；退不了再登录节点机，只退得了主机器
  if [ "$to" = "$ch" ]; then
    revert_channel "$id" "$to" || true
  else
    say "$name：要回到的那一版不是面板经通道会装的那一版（${ch:+${ch:0:16}}${ch:-查不到}），不走通道"
  fi
  [ -n "${NODE_SSH_PASSWORD:-}" ] || die "没有 NODE_SSH_PASSWORD：这台要经 Komari 或手动按 RUNBOOK 17.3 回退，告诉 xiaobai" 3
  host="${NODE_SSH_HOST:-$(jq -r '.public_ipv4 // .public_ipv6 // .ddns_host // .hostname // empty' <<<"$r")}"
  [ -n "$host" ] || die "$name 没有记录地址：设 NODE_SSH_HOST 再跑" 3
  if [ -z "$machines" ]; then
    say "查不到 $name 下有几台机器：先回退主机器，其余机器要人核对"
  elif [ "$machines" -gt 1 ]; then
    say "$name 下有 $machines 台机器：这里只回退主机器，另外 $((machines - 1)) 台面板没记登录地址，要人处理"
  fi
  say "$name：上节点机装回 .prev（只在它就是要回到的那一版时装）"
  tmp="$(mktemp -d)"
  trap 'rm -rf -- "$tmp"; logout' EXIT
  printf '#!/bin/sh\nprintf "%%s\\n" "$NODE_PASS"\n' >"$tmp/askpass"
  chmod 0700 "$tmp/askpass"
  install -d -m 0700 "$HOME/.ssh"
  # 口令经 SSH_ASKPASS 从环境变量读，不进参数表；只用口令认证，首次连接记下主机公钥
  out="$(NODE_PASS="$NODE_SSH_PASSWORD" SSH_ASKPASS="$tmp/askpass" SSH_ASKPASS_REQUIRE=force DISPLAY=:0 \
    timeout 120 ssh -o PubkeyAuthentication=no -o PreferredAuthentications=password,keyboard-interactive \
      -o NumberOfPasswordPrompts=1 -o UserKnownHostsFile="$HOME/.ssh/nodes_known_hosts" -o StrictHostKeyChecking=accept-new \
      -o ConnectTimeout=10 -p "${NODE_SSH_PORT:-22}" "root@$host" "bash -s -- $to" 2>&1 <<'NODE'
set -eu
# $1 是要回到的那一版的摘要。NODE_ROOT 只在用例里设（假节点机的根目录），节点机上为空
t=$1 r=${NODE_ROOT:-}
b=$r/usr/local/bin/pandora-native
cur="$(sha256sum "$b" | cut -c1-64)"
if [ "$cur" = "$t" ]; then echo "已经是要回到的那一版，没动"; echo "now=$t"; exit 0; fi
[ -x "$b.prev" ] || { echo "没有可用的 $b.prev：按 RUNBOOK 17.3 重跑接入命令"; exit 3; }
prev="$(sha256sum "$b.prev" | cut -c1-64)"
[ "$prev" = "$t" ] || { echo ".prev（$(printf %.16s "$prev")）不是要回到的那一版（$(printf %.16s "$t")）：不装，按 RUNBOOK 17.3 处理"; exit 3; }
systemctl stop pandora-native-upgrade.path pandora-native-upgrade.service
install -m 0755 "$b.prev" "$b.new"
[ "$(sha256sum "$b.new" | cut -c1-64)" = "$t" ] || { rm -f "$b.new"; echo "拷出的摘要不符：没装"; exit 3; }
mv -f "$b.new" "$b"
systemctl reset-failed pandora-native || true
systemctl restart pandora-native
rm -f "$r"/var/lib/pandora-native-upgrade/*
rm -f "$r"/var/lib/pandora-native/upgrade/{request,next,next.tmp,manifest.json,manifest.json.sig,applying,healthy}
systemctl reset-failed pandora-native-upgrade.path pandora-native-upgrade.service || true
systemctl start pandora-native-upgrade.path
echo "now=$t"
NODE
  )" || rc=$?
  printf '%s\n' "$out" | grep -v '^now=' | sed -E 's#([0-9]{1,3}\.){3}[0-9]{1,3}#<IP>#g' || true
  now="$(printf '%s\n' "$out" | sed -n 's/^now=\([0-9a-f]\{64\}\)$/\1/p')"
  [ "$rc" = 0 ] && [ "$now" = "$to" ] || die "$name：节点机上回退没做成（退出码 $rc）。SSH 连不上就经 Komari 或手动按 RUNBOOK 17.3 做，告诉 xiaobai" 3
  save_state "$id" "$(jq -nc --arg p "$to" --arg at "$(date -u +%FT%TZ)" '{rollback: {binary_sha256: $p, at: $at}}')"
  say "$name：节点机上已是要回到的那一版（${to:0:16}），等它重新连上面板"
  local deadline=$(($(date +%s) + 180))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    sleep "$poll"
    fetch_servers; r="$(row "$id" "$ALL")"
    if [ "$(jq -r .heartbeat_online <<<"$r")" = true ] && [ "$(jq -r '.binary_sha256 // ""' <<<"$r")" = "$to" ]; then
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
# 运维项目设了固定试点 NODE_PILOT_IDS（空格分隔的服务器 id）时一并写进面板机的轮次目录，面板机开第 1 步时先挑它
push_round_sh() {
  push_tool "$here/node-round.sh" || die "没传 node-round.sh（原因见上）：先更新本检出再跑"
  [ -n "${NODE_PILOT_IDS:-}" ] || return 0
  printf '%s\n' $NODE_PILOT_IDS | grep -E "$uuid_re" | ssh prod 'install -d -m 0755 /var/lib/pandora-node-round && cat >/var/lib/pandora-node-round/pilot-ids.tmp && chmod 0644 /var/lib/pandora-node-round/pilot-ids.tmp && mv -f /var/lib/pandora-node-round/pilot-ids.tmp /var/lib/pandora-node-round/pilot-ids' \
    || die "传不上固定试点（NODE_PILOT_IDS）"
}
round_sh() { ssh prod "bash $tool/node-round.sh $*"; }
# 轮次状态读进 R（KEY=VALUE）
load_round() {
  local out k v
  R=()
  out="$(round_sh status)" || die "读不出轮次状态（node-round.sh status）"
  while IFS='=' read -r k v; do [ -z "$k" ] || R[$k]="$v"; done <<<"$out"
}
minutes_since() { echo $(( ($(date +%s) - ${1:-0}) / 60 )); }

bj() { TZ=Asia/Shanghai date -d "@$1" '+%m-%d %H:%M'; }

# 手动开一轮：失败过一次的版本查明是误判或工具问题后带 --retry 重试（平时面板机自己开轮，见 node-round.sh 的推进）
cmd_round_start() {
  local retry="" rc=0
  if [ "${1:-}" = --retry ]; then
    retry="${2:-}"; [ -n "$retry" ] || die "--retry 要写明上一次为什么不是版本的错" 64
  fi
  load_round
  [ "${R[ROUND]:-}" = none ] || die "已有一轮在进行（${R[VERSION]:-?}，第 ${R[WAVE]:-?} 步）：面板机在推进，round-status 看"
  if [ -n "$retry" ]; then
    printf '%s' "$retry" | ssh prod "cat >$tool/.retry" || die "传不上重试原因"
    round_sh start "$thread_ref" --retry '"$(cat '"$tool"'/.retry)"' || rc=$?
  else
    round_sh start "$thread_ref" || rc=$?
  fi
  [ "$rc" != 7 ] || exit 7
  [ "$rc" = 0 ] || die "开轮失败（node-round.sh start 退出码 $rc，原因见上）"
  say "结论：开轮${retry:+（重试）}；面板机下一分钟（北京时间 08:00 到 22:40）开第 1 步，之后自己推进，round-status 看"
}

cmd_round_status() {
  load_round
  [ -z "${R[LAST_VERSION]:-}" ] || printf '上一轮：节点端 %s，%s 收轮\n' "${R[LAST_VERSION]}" "$(bj "${R[LAST_ENDED]:-0}")"
  if [ "${R[ROUND]:-}" != active ]; then say "结论：没有在进行的轮次（取样到 ${R[SAMPLE_AT]:+$(bj "${R[SAMPLE_AT]}")}，攒了 ${R[SAMPLE_HOURS]:-0} 小时）"; exit 0; fi
  printf '节点端 %s（发版序号 %s%s），第 %s 步，开轮 %s\n' "${R[VERSION]}" "${R[SERIAL]}" "${R[RETRY]:+，重试：${R[RETRY]}}" "${R[WAVE]}" "$(bj "${R[STARTED]}")"
  printf '健康闸：%s，%s 前；这一步升完后绿了 %s 分钟%s\n' "${R[GATE_VERDICT]:-没有结论}" \
    "$( [ -n "${R[GATE_AT]:-}" ] && echo "$(minutes_since "${R[GATE_AT]}") 分钟" || echo '？')" "${R[GREEN]:-0}" \
    "$( [ -z "${R[GATE_DUE_AT]:-}" ] || echo "，下一步 $(bj "${R[GATE_DUE_AT]}")")"
  [ -z "${R[GATE_PROBLEMS]:-}" ] || printf '问题：%s\n' "${R[GATE_PROBLEMS]}"
  # 没到期的变更标记：面板的变更没完时硬故障只暂停，值班看这一行在不在（到期时刻是上限，面板的守护期一完就删）
  [ -z "${R[MARKER_KIND]:-}" ] || printf '变更标记：%s，最晚到 %s\n' "${R[MARKER_KIND]}" "$(bj "${R[MARKER_UNTIL]:-0}")"
  [ -z "${R[GATE_TIMER]:-}" ] || say "健康闸定时器没在跑或是旧版起的，已重新起"
  [ -n "${R[WAVE${R[WAVE]}_DONE]:-}" ] || [ "${R[WAVE]:-0}" = 0 ] || printf '第 %s 步正在下发、等每台的结局\n' "${R[WAVE]}"
  case "${R[GATE_VERDICT]:-}" in
    bad) say "结论：健康闸判坏，跑 round-stop"; exit 3 ;;
    hold) say "结论：健康闸暂停了放量，复核后 round-resume 或 round-stop"; exit 3 ;;
  esac
  say "结论：正常"
}

cmd_round_resume() {
  local id
  # --note '<不归开发：现象>'：复核结论记进这一轮（收轮时进 history.tsv），机器、线路的问题只记这里，不交开发、不通知
  if [ "${1:-}" = --note ]; then
    [ -n "${2:-}" ] || die "--note 要写复核结论" 64
    printf '%s' "$2" | ssh prod "cat >$tool/.note" || die "传不上复核结论"
    round_sh note '"$(cat '"$tool"'/.note)"' || die "记不下复核结论（node-round.sh note）"
    shift 2
  fi
  for id in "$@"; do [[ "$id" =~ $uuid_re ]] || die "不是服务器 id：$id" 64; done
  round_sh resume "$@" || die "解除暂停失败（node-round.sh resume，原因见上）"
  say "结论：已解除暂停，面板机下一分钟接着推进；健康闸从 0 重新数绿灯分钟"
}

cmd_round_stop() {
  local id ids=() worst=0 rc why panel_n=0
  for id in "$@"; do [[ "$id" =~ $uuid_re ]] || die "不是服务器 id：$id" 64; done
  load_round
  [ "${R[ROUND]:-}" = active ] || { say "结论：没有在进行的轮次"; exit 0; }
  mapfile -t ids < <({ printf '%s\n' "${R[GATE_BAD]:-}" | tr ',' '\n'; printf '%s\n' "$@"; } | grep -E "$uuid_re" | awk '!seen[$0]++')
  for id in "${ids[@]+"${ids[@]}"}"; do
    # 面板机已在退的（待恢复清单里的）不再从这里退：两边同时退会互相打架；退不回去的面板机记 gaveup，按退出码 3 那条处理
    if tr ',' '\n' <<<"${R[REVERT_IDS]:-}" | grep -qxF "$id"; then
      say "${id:0:8}：面板机已在定向退回（待恢复清单），这里不再退；结局看 round-status 的 REVERT_*"
      panel_n=$((panel_n + 1)); continue
    fi
    rc=0; ( cmd_rollback "$id" ) || rc=$?
    [ "$rc" = 0 ] || worst=3
  done
  # 处理过的都交给面板机复核四项（摘要、心跳、在跑的节点、真连），没退回的由它接着退（有限次），恢复前不开新的一轮
  # 交不上就不收轮：收轮会删掉升前的基线与真连记录，这几台就没人核了。先暂停自动开轮（挡住这一轮新的一步，尽力），重跑 round-stop；
  # 收轮后暂停还在，prod-upgrade.sh resume 或 plan nodes all 解除
  if [ "${#ids[@]}" != 0 ] && ! printf '%s\n' "${ids[@]}" | round_sh revert-add "'round-stop 处理过'" >/dev/null; then
    round_sh pause set "$thread_ref" "'round-stop 没交上复核'" >/dev/null || true
    die "没能交给面板机复核（node-round.sh revert-add），没有收轮、已暂停自动开轮：过几分钟重跑 round-stop" 3
  fi
  # 只删控制字符和单引号（原因要放进单引号传上面板机）；按字符截 200 个，中文不能删、不能截半个
  why="$(export LC_ALL=C.UTF-8; w="$(printf '%s' "${R[GATE_PROBLEMS]:-手动停下}" | tr -d "\000-\037\177'")"; printf '%s' "${w:0:200}")"
  round_sh end failed "'$why'" || die "收轮失败（node-round.sh end）"
  round_sh unlease >/dev/null || true
  if [ "$worst" != 0 ]; then
    say "结论：这一轮已停、节点端 ${R[VERSION]} 记为失败，但有服务器没退回（见上）：交 xiaobai 经 Komari 或重跑接入命令（RUNBOOK 17.3）"
    exit 3
  fi
  say "结论：这一轮已停，节点端 ${R[VERSION]} 记为失败，退回了 $(( ${#ids[@]} - panel_n )) 台$([ "$panel_n" = 0 ] || echo "，面板机在退 $panel_n 台（round-status 看 REVERT_*）")。查明是误判或工具问题时 round-start --retry '<为什么>' 重试一次；否则在开发项目开修复，通知 xiaobai"
}

case "${1:-}" in
  round-start) shift; push_round_sh; cmd_round_start "$@" ;;
  round-status) push_round_sh; cmd_round_status ;;
  round-resume) shift; push_round_sh; cmd_round_resume "$@" ;;
  round-stop) shift; push_round_sh; cmd_round_stop "$@" ;;
  rollback) shift; cmd_rollback "$@" ;;
  *) awk 'NR > 1 && !/^#/ {exit} NR > 1' "$0" >&2; exit 64 ;;
esac
