# shellcheck shell=bash
# e2e 共用小工具（reseller_e2e、two_factor_e2e、node_purchase_e2e、guard_e2e 在用）。
#
# 用法：脚本开头设好 PUB、ADM、PSQL、ADMIN_EMAIL、ADMIN_PASS 后
#   . "$(dirname "$0")/lib/kit.sh"
#   kit_guard XXX_E2E_DISPOSABLE      # 一次性库确认 + 库名核对，不过就退出
# 计数：ok / bad / sec，最后 kit_finish 汇总并按失败数退出。
# 请求：req METHOD URL [curl 参数…] 把状态码放进 $HTTP、正文放进 $BODY；jb "['a'][0]" 从 $BODY 取值。

pass=0; fail=0
ok()  { echo "  [ OK ] $1"; pass=$((pass+1)); }
bad() { echo "  [FAIL] $1"; echo "         ${2:-}"; fail=$((fail+1)); }
sec() { echo; echo "=== $1 ==="; }
jqr() { python3 -c "import sys,json;d=json.load(sys.stdin);print(d$1)" 2>/dev/null; }
db()  { "$PSQL" -X -qAtc "$1" | tr -d '[:space:]'; }
code(){ curl -sS -o /dev/null -w '%{http_code}' "$@"; }

HTTP=""; BODY=""
req() {
  local m=$1 u=$2 out
  shift 2
  out=$(curl -sS -w '\n%{http_code}' -X "$m" "$u" -H 'Content-Type: application/json' "$@")
  HTTP=${out##*$'\n'}
  BODY=${out%$'\n'*}
  [ "$BODY" = "$HTTP" ] && BODY=""
  return 0
}
jb() { printf '%s' "$BODY" | jqr "$1"; }
# jx '<python 表达式>'：对 $BODY 解出的 d 求值并打印（列表推导、计数之类 jb 写不了的）
jx() { printf '%s' "$BODY" | python3 -c "import sys,json;d=json.load(sys.stdin);print($1)" 2>/dev/null; }
# 错误信封里的码（去掉每次不同的 request_id）
errcode() { printf '%s' "$BODY" | python3 -c "import sys,json;print(json.load(sys.stdin)['error']['code'])" 2>/dev/null; }
errmsg()  { printf '%s' "$BODY" | python3 -c "import sys,json;print(json.load(sys.stdin)['error']['message'])" 2>/dev/null; }

# kit_guard <确认变量名>：只许在一次性库上跑（照 auth_e2e.sh），再关掉注册 IP 限额（lib/signup.sh）
kit_guard() {
  local var=$1 name
  [ "${!var:-}" = YES_DELETE_FIXTURES ] || { echo "[FATAL] $var=YES_DELETE_FIXTURES is required" >&2; exit 1; }
  [ -n "${ADMIN_EMAIL:-}" ] && [ -n "${ADMIN_PASS:-}" ] \
    || { echo '[FATAL] ADMIN_EMAIL / ADMIN_PASS must be explicit' >&2; exit 1; }
  name=$(db 'SELECT current_database()')
  [[ "$name" =~ (^|[-_])(test|e2e)([-_]|$) ]] \
    || { echo '[FATAL] database name must contain a standalone test/e2e segment' >&2; exit 1; }
  # shellcheck source=signup.sh
  . "$(dirname "${BASH_SOURCE[0]}")/signup.sh"
  relax_signup_ip_limit || exit 1
}

# kit_admin_login：后台登录，令牌放进 $AH（"Authorization: Bearer …"）。口令只经环境变量交给 python 拼 JSON。
AH=""
kit_admin_login() {
  local tok
  tok=$(python3 -c 'import json,os; print(json.dumps({"email": os.environ["ADMIN_EMAIL"], "password": os.environ["ADMIN_PASS"]}))' |
    curl -sS -X POST "$ADM/v1/auth/login" -H 'Content-Type: application/json' --data-binary @- | jqr "['access_token']")
  [ -n "$tok" ] || return 1
  AH="Authorization: Bearer $tok"
}

# kit_register <email> <password>：走完两步注册（非生产模式回 dev_code），打印 user_id
kit_register() {
  local r rt cd
  r=$(curl -sS -X POST "$PUB/v1/auth/register/start" -H 'Content-Type: application/json' -d "{\"email\":\"$1\"}")
  rt=$(echo "$r" | jqr "['registration_token']"); cd=$(echo "$r" | jqr "['dev_code']")
  [ "$cd" = None ] && cd=""
  curl -sS -X POST "$PUB/v1/auth/register/complete" -H 'Content-Type: application/json' \
    -d "{\"registration_token\":\"$rt\",\"code\":\"$cd\",\"password\":\"$2\"}" | jqr "['user_id']"
}

# kit_login <base> <email> <password>：打印 access_token（登不上打印空）
kit_login() {
  curl -sS -X POST "$1/v1/auth/login" -H 'Content-Type: application/json' \
    -d "{\"email\":\"$2\",\"password\":\"$3\"}" | jqr "['access_token']"
}

# kit_serving_pool <标签> <端口>：建权限组、服务器、shadowsocks 节点，并用 SQL 标成可服务（e2e 无节点端，照 e2e.sh）。
# 设 POOL_ID、SERVER_ID、NODE_ID；失败返回非零。
POOL_ID=""; SERVER_ID=""; NODE_ID=""
kit_serving_pool() {
  local tag=$1 port=$2 cipher
  cipher=$(curl -sS "$ADM/v1/node-protocol-schemas" -H "$AH" | python3 -c '
import sys,json
for s in json.load(sys.stdin).get("schemas",[]):
    if s.get("node_type")=="shadowsocks":
        m=s.get("methods") or []
        print(m[0] if m else "aes-128-gcm"); raise SystemExit
print("aes-128-gcm")' 2>/dev/null)
  POOL_ID=$(curl -sS -X POST "$ADM/v1/node-pools" -H "$AH" -H 'Content-Type: application/json' \
    -d "{\"code\":\"$tag\",\"name\":\"Pool $tag\"}" | jqr "['id']")
  [ -n "$POOL_ID" ] || return 1
  SERVER_ID=$(curl -sS -X POST "$ADM/v1/servers" -H "$AH" -H 'Content-Type: application/json' \
    -d "{\"name\":\"$tag-s1\",\"hostname\":\"$tag.example.test\",\"public_ipv4\":\"203.0.113.$((RANDOM % 200 + 20))\"}" | jqr "['id']")
  [ -n "$SERVER_ID" ] || return 1
  NODE_ID=$(curl -sS -X POST "$ADM/v1/nodes" -H "$AH" -H 'Content-Type: application/json' -H "Idempotency-Key: $tag-node" \
    -d "{\"name\":\"$tag-n1\",\"server_id\":\"$SERVER_ID\",\"pool_ids\":[\"$POOL_ID\"],\"node_type\":\"shadowsocks\",\"server_host\":\"$tag.example.test\",\"server_port\":$port,\"traffic_rate\":1,\"display_name\":\"Line $tag\",\"protocol_config\":{\"cipher\":\"$cipher\"}}" | jqr "['id']")
  [ -n "$NODE_ID" ] || return 1
  db "UPDATE servers SET status = 'ready', last_heartbeat_at = now() WHERE id = '$SERVER_ID'" >/dev/null
  db "UPDATE nodes SET serving_status = 'active' WHERE id = '$NODE_ID'" >/dev/null
}

# kit_drift：账本科目余额缓存与分录合计对不上的科目数（DriftAccounts 口径，照 e2e.sh）
kit_drift() {
  db "SELECT count(*) FROM ledger_accounts a
  LEFT JOIN (SELECT account_id,
                    coalesce(sum(amount) FILTER (WHERE direction = 'debit'), 0) AS d,
                    coalesce(sum(amount) FILTER (WHERE direction = 'credit'), 0) AS c
               FROM ledger_entries GROUP BY account_id) s ON s.account_id = a.id
 WHERE a.balance <> CASE WHEN a.account_type IN ('channel_cash','platform_fee_expense','platform_promo_expense','suspense')
                         THEN coalesce(s.d,0) - coalesce(s.c,0) ELSE coalesce(s.c,0) - coalesce(s.d,0) END"
}

kit_finish() {
  echo
  echo "通过 $pass 项，失败 $fail 项"
  [ "$fail" -eq 0 ]
}
