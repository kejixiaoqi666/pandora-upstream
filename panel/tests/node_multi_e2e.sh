#!/usr/bin/env bash
# 服务器多实例接入端到端：一个服务器，两台真 pdnd 用同一份配置先后接入，互不踢线。
#
# 全在本机回环上：面板新二进制（pandora serve + worker，由调用方起好）、两个真 pdnd（pandora-native）。
#
# 步骤：
#   0  守卫（一次性库、二进制）
#   1  后台登录、建服务器
#   2  普通安装令牌接入第一台（主机器）：后台机器列表 1 台、在线
#   3  「加机器」令牌接入第二台：两台都在线，第一台没被踢（心跳继续走）
#   4  第二台被 SIGKILL 后用同一份身份重连：仍是 2 台，回到同一个实例号，第一台不受影响
#   5  第二台停掉后超过失联时限：只它离线，第一台仍在线
#   6  单台吊销第二台：它的身份 revoked，第一台仍 active 且在线
#   7  收尾：两个 pdnd 退出
#
# 环境变量：PUB、ADM、PSQL、ADMIN_EMAIL、ADMIN_PASS（同 node_kick_e2e.sh）
#   NODE_MULTI_E2E_DISPOSABLE=YES_DELETE_FIXTURES（必填）
#   PANDORA_NATIVE（必填，可执行的 pandora-native）
#   READY_WAIT（缺省 60）、STALE_WAIT（缺省 150：等失联判定的秒数，面板 90 秒无心跳算离线）
# 会留下服务器与审计，只许在库名含独立 test/e2e 段的一次性库上跑。
set -uo pipefail

PUB=${PUB:-http://127.0.0.1:9000}
ADM=${ADM:-http://127.0.0.1:9001}
PSQL=${PSQL:-/opt/pandora/deploy/psql.sh}
ADMIN_EMAIL=${ADMIN_EMAIL:-}
ADMIN_PASS=${ADMIN_PASS:-}
PANDORA_NATIVE=${PANDORA_NATIVE:-}
READY_WAIT=${READY_WAIT:-60}
STALE_WAIT=${STALE_WAIT:-150}

TMP=
PID_A=
PID_B=
pass=0
HTTP_CODE=
HTTP_BODY=
AH=

ok() { echo "  [ OK ] $1"; pass=$((pass + 1)); }
die() { echo "  [FAIL] $1" >&2; [ -z "${2:-}" ] || echo "         $2" >&2; exit 1; }
sec() { echo; echo "=== $1 ==="; }

cleanup() {
  local rc=$?
  if [ "$rc" -ne 0 ] && [ -n "${TMP:-}" ] && [ -d "$TMP" ]; then
    for f in "$TMP"/a.log "$TMP"/b.log; do
      [ -f "$f" ] || continue
      echo "--- $(basename "$f")（末尾 30 行）---" >&2
      tail -n 30 "$f" >&2 || true
    done
  fi
  local p
  for p in "$PID_A" "$PID_B"; do
    [ -z "$p" ] || { kill -TERM "$p" 2>/dev/null || true; wait "$p" 2>/dev/null || true; }
  done
  [ -z "${TMP:-}" ] || rm -rf "$TMP"
  exit "$rc"
}

request() {
  local method=$1 url=$2 body_file
  shift 2
  body_file=$(mktemp)
  HTTP_CODE=$(curl -sS -o "$body_file" -w '%{http_code}' -X "$method" "$url" "$@") \
    || { rm -f "$body_file"; die "request failed: $method $url"; }
  HTTP_BODY=$(cat "$body_file")
  rm -f "$body_file"
}

expect_http() {
  local expected=$1 method=$2 url=$3
  shift 3
  request "$method" "$url" "$@"
  [ "$HTTP_CODE" = "$expected" ] || die "$method $url expected $expected" "status=$HTTP_CODE body=$(printf '%s' "$HTTP_BODY" | head -c 400)"
}

json_get() {
  printf '%s' "$1" | python3 -c '
import json, sys
value = json.load(sys.stdin)
for part in sys.argv[1].split("."):
    value = value[int(part)] if isinstance(value, list) else value[part]
if value is None:
    raise SystemExit(2)
print("true" if value is True else "false" if value is False else value)
' "$2"
}

db() { "$PSQL" -X -v ON_ERROR_STOP=1 -qAtc "$1" | tr -d '[:space:]'; }

admin_auth() {
  expect_http 200 POST "$ADM/v1/auth/login" -H 'Content-Type: application/json' \
    -d "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PASS\"}"
  local login_tok
  login_tok=$(json_get "$HTTP_BODY" access_token) || die "admin login: no access_token"
  AH="Authorization: Bearer $login_tok"
}

# 机器列表里取某个字段：instance_field <序号> <字段>（序号按接口顺序，0 是主实例）
instances_json() {
  expect_http 200 GET "$ADM/v1/servers/$SERVER_ID/instances" -H "$AH"
}
instance_field() { json_get "$HTTP_BODY" "instances.$1.$2"; }
instance_count() { printf '%s' "$HTTP_BODY" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["instances"]))'; }

# 签令牌并接入：enroll_one <名字> <是否 join:true|false>；令牌只经 0600 文件喂标准输入
enroll_one() {
  local name=$1 join=$2 body='{}'
  [ "$join" = true ] && body='{"join":true}'
  expect_http 201 POST "$ADM/v1/servers/$SERVER_ID/bootstrap-token" -H "$AH" \
    -H 'Content-Type: application/json' -H "Idempotency-Key: multi-$name-$RUN" -d "$body"
  (umask 077; printf '%s' "$HTTP_BODY" > "$TMP/boot-$name.json")
  HTTP_BODY=
  python3 - "$TMP/boot-$name.json" "$TMP/token-$name" > "$TMP/parse-$name.txt" <<'PY' || { rm -f "$TMP/boot-$name.json"; die "bootstrap-token response could not be parsed"; }
import json, os, re, sys
body_path, token_path = sys.argv[1], sys.argv[2]
with open(body_path, encoding="utf-8") as f:
    body = json.load(f)
cmd = body.get("install_command") or ""
m_panel = re.search(r"--panel\s+'([^']+)'", cmd)
m_ca = re.search(r"--ca-sha256\s+'([^']+)'", cmd)
if not body.get("token") or not m_panel or not m_ca:
    raise SystemExit("install_command parse failed")
fd = os.open(token_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w", encoding="utf-8") as f:
    f.write(body["token"] + "\n")
print(m_panel.group(1))
print(m_ca.group(1))
PY
  rm -f "$TMP/boot-$name.json"
  PANEL_ADDR=$(sed -n '1p' "$TMP/parse-$name.txt")
  CA_SHA=$(sed -n '2p' "$TMP/parse-$name.txt")
  rm -f "$TMP/parse-$name.txt"
  local dir="$TMP/$name"
  mkdir -p "$dir/state"
  chmod 700 "$dir" "$dir/state"
  "$PANDORA_NATIVE" enroll --panel "$PANEL_ADDR" --ca-sha256 "$CA_SHA" --token-stdin \
    --identity-dir "$dir/identity" < "$TMP/token-$name" > "$TMP/enroll-$name.log" 2>&1
  local rc=$?
  rm -f "$TMP/token-$name"
  [ "$rc" -eq 0 ] && grep -q '^enrolled' "$TMP/enroll-$name.log" || { cat "$TMP/enroll-$name.log" >&2; die "pdnd enroll $name 失败" "rc=$rc"; }
  python3 - "$dir/config.json" "$PANEL_ADDR" "$dir/state" "$dir/identity" <<'PY' || die "write pdnd config"
import json, os, sys
out, addr, state, ident = sys.argv[1:5]
cfg = {"log_level": "info", "cache_dir": state, "panel": {"address": addr, "identity_dir": ident}}
fd = os.open(out, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w", encoding="utf-8") as f:
    json.dump(cfg, f)
PY
}

start_pdnd() {
  local name=$1
  "$PANDORA_NATIVE" -c "$TMP/$name/config.json" >> "$TMP/$name.log" 2>&1 &
  LAST_PID=$!
  sleep 1
  kill -0 "$LAST_PID" 2>/dev/null || die "pdnd $name 启动即退出"
}

# 等机器列表满足条件：wait_instances <说明> <python 判定表达式，变量 ins 是 instances 列表> <秒数>
wait_instances() {
  local what=$1 expr=$2 limit=${3:-$READY_WAIT}
  local deadline=$((SECONDS + limit))
  while :; do
    instances_json
    if printf '%s' "$HTTP_BODY" | python3 -c "import json,sys; ins=json.load(sys.stdin)['instances']; sys.exit(0 if ($expr) else 1)"; then
      ok "$what"
      return 0
    fi
    [ "$SECONDS" -lt "$deadline" ] || die "$what 超时（${limit}s）" "$(printf '%s' "$HTTP_BODY" | head -c 600)"
    sleep 2
  done
}

#-------------------------------------------------------------------------------
sec "0. 守卫"
[ "${NODE_MULTI_E2E_DISPOSABLE:-}" = YES_DELETE_FIXTURES ] || die "NODE_MULTI_E2E_DISPOSABLE=YES_DELETE_FIXTURES is required"
[ -n "$ADMIN_EMAIL" ] && [ -n "$ADMIN_PASS" ] || die "ADMIN_EMAIL / ADMIN_PASS must be explicit"
[ -n "$PANDORA_NATIVE" ] && [ -x "$PANDORA_NATIVE" ] || die "PANDORA_NATIVE must point to an executable pandora-native binary"
DB_NAME=$(db 'SELECT current_database()')
[[ "$DB_NAME" =~ (^|[-_])(test|e2e)([-_]|$) ]] || die "database name must contain a standalone test/e2e segment" "$DB_NAME"
TMP=$(mktemp -d)
chmod 700 "$TMP"
trap cleanup EXIT
RUN="$(date +%s)$RANDOM"

#-------------------------------------------------------------------------------
sec "1. 后台登录、建服务器"
admin_auth
expect_http 201 POST "$ADM/v1/servers" -H "$AH" -H 'Content-Type: application/json' \
  -d "{\"name\":\"multi-$RUN\",\"hostname\":\"multi-$RUN.example.test\",\"public_ipv4\":\"203.0.113.40\"}"
SERVER_ID=$(json_get "$HTTP_BODY" id)
[ -n "$SERVER_ID" ] || die "server id"
ok "服务器 multi-$RUN"

#-------------------------------------------------------------------------------
sec "2. 第一台（普通安装令牌）"
enroll_one a false
start_pdnd a
PID_A=$LAST_PID
wait_instances "机器列表 1 台、在线、是主实例" "len(ins)==1 and ins[0]['main'] and ins[0]['online'] and ins[0]['identity_status']=='active'"
MAIN_ID=$(instance_field 0 id)
[ "$MAIN_ID" = "$SERVER_ID" ] || die "主实例号应等于服务器 id" "$MAIN_ID"
ok "主实例号等于服务器 id"

#-------------------------------------------------------------------------------
sec "3. 加一台机器（join 令牌）"
admin_auth
enroll_one b true
instances_json
HB_A_BEFORE=$(instance_field 0 last_heartbeat_at)
[ -n "$HB_A_BEFORE" ] || die "取不到第一台的心跳时间"
start_pdnd b
PID_B=$LAST_PID
wait_instances "两台都在线" "len(ins)==2 and all(i['online'] for i in ins) and ins[0]['main'] and not ins[1]['main']"
B_ID=$(instance_field 1 id)
[ -n "$B_ID" ] && [ "$B_ID" != "$SERVER_ID" ] || die "第二台应有自己的实例号" "$B_ID"
kill -0 "$PID_A" 2>/dev/null || die "加第二台后第一台 pdnd 退出了"
# 第一台的心跳在第二台接入后继续往前走（证明没被踢出会话）
wait_instances "第一台心跳在第二台接入后继续更新" "ins[0]['last_heartbeat_at'] != '$HB_A_BEFORE'" 120
ok "第二台实例号 $B_ID，第一台未被踢"

#-------------------------------------------------------------------------------
sec "4. 第二台硬杀后重连"
kill -KILL "$PID_B" 2>/dev/null; wait "$PID_B" 2>/dev/null
start_pdnd b
PID_B=$LAST_PID
wait_instances "重连后仍是 2 台、实例号不变、两台在线" "len(ins)==2 and ins[1]['id']=='$B_ID' and all(i['online'] for i in ins)"
kill -0 "$PID_A" 2>/dev/null || die "第二台重连期间第一台 pdnd 退出了"

#-------------------------------------------------------------------------------
sec "5. 第二台停掉后失联，第一台不受影响"
kill -TERM "$PID_B" 2>/dev/null; wait "$PID_B" 2>/dev/null
PID_B=
wait_instances "只有第二台离线" "len(ins)==2 and ins[0]['online'] and not ins[1]['online']" "$STALE_WAIT"
start_pdnd b
PID_B=$LAST_PID
wait_instances "第二台重新上线" "len(ins)==2 and all(i['online'] for i in ins)"

#-------------------------------------------------------------------------------
sec "6. 单台吊销第二台"
admin_auth
expect_http 200 POST "$ADM/v1/servers/$SERVER_ID/instances/$B_ID/revoke" -H "$AH"
wait_instances "第二台已吊销且不在线、第一台仍 active 且在线" "ins[1]['identity_status']=='revoked' and not ins[1]['online'] and ins[0]['identity_status']=='active' and ins[0]['online']"
request POST "$ADM/v1/servers/$SERVER_ID/instances/$B_ID/revoke" -H "$AH"
[ "$HTTP_CODE" = 409 ] || die "再次吊销应 409" "status=$HTTP_CODE"
ok "重复吊销回 409"
kill -0 "$PID_A" 2>/dev/null || die "吊销第二台后第一台 pdnd 退出了"
CNT=$(db "SELECT count(*) FROM server_identities WHERE server_id='$SERVER_ID' AND status='active'")
[ "$CNT" = 1 ] || die "应只剩 1 份有效身份" "$CNT"
ok "库里只剩第一台的有效身份"

#-------------------------------------------------------------------------------
sec "7. 收尾"
for p in "$PID_A" "$PID_B"; do
  [ -z "$p" ] || { kill -TERM "$p" 2>/dev/null; wait "$p" 2>/dev/null; }
done
PID_A=
PID_B=
ok "pdnd 收尾"
echo
echo "通过 $pass 项"
