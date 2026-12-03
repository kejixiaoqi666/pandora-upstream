#!/usr/bin/env bash
# 管理员不能登录用户端（w5account，用户 2026-10-07 定；2026-11-30 起与口令错一样回，IAM-006）：
#   - 管理员账号用正确口令登用户端：401「邮箱或密码不正确」，不透露这是管理账号，也不带任何后台路径；
#   - 口令不对时回应与口令正确时一样（禁登不能拿来枚举管理员），也与真不存在的邮箱一样；
#   - 同一账号照常能登后台；普通用户照常能登用户端；
#   - 登录失败记审计（user.login_failed），同一来源 IP 在窗口内只记一条。
#
# 会留下审计，只许在一次性库上跑：CUSTOMER_STAFF_E2E_DISPOSABLE=YES_DELETE_FIXTURES，
# 库名带独立的 test / e2e 段。来源 IP 用 X-Real-IP 扮演（冒烟栈直接信它）。
set -uo pipefail

PUB=${PUB:-http://127.0.0.1:9000}
ADM=${ADM:-http://127.0.0.1:9001}
PSQL=${PSQL:-/opt/pandora/deploy/psql.sh}
ADMIN_EMAIL=${ADMIN_EMAIL:-}
ADMIN_PASS=${ADMIN_PASS:-}

pass=0; fail=0
ok()  { echo "  [ OK ] $1"; pass=$((pass+1)); }
bad() { echo "  [FAIL] $1"; echo "         $2"; fail=$((fail+1)); }
sec() { echo; echo "=== $1 ==="; }
jqr() { python3 -c "import sys,json;d=json.load(sys.stdin);print(d$1)" 2>/dev/null; }
json(){ curl -s -H 'Content-Type: application/json' "$@"; }
status_of(){ curl -s -o /dev/null -w '%{http_code}' "$@"; }

[ "${CUSTOMER_STAFF_E2E_DISPOSABLE:-}" = YES_DELETE_FIXTURES ] \
  || { echo '[FATAL] CUSTOMER_STAFF_E2E_DISPOSABLE=YES_DELETE_FIXTURES is required' >&2; exit 1; }
[ -n "$ADMIN_EMAIL" ] && [ -n "$ADMIN_PASS" ] \
  || { echo '[FATAL] ADMIN_EMAIL / ADMIN_PASS must be explicit' >&2; exit 1; }
DB_NAME=$("$PSQL" -X -qAtc 'SELECT current_database()' | tr -d '[:space:]')
[[ "$DB_NAME" =~ (^|[-_])(test|e2e)([-_]|$) ]] \
  || { echo '[FATAL] database name must contain a standalone test/e2e segment' >&2; exit 1; }
# 注册 IP 限额是后台设置（缺省每 IP 每分钟 10 次），连着注册会撞 429：一次性库上先关掉（见 lib/signup.sh）
. "$(dirname "$0")/lib/signup.sh"
relax_signup_ip_limit

# 每次跑用一段新的文档用 IP（TEST-NET-2），免得撞上前一轮窗口里的记录
NET="198.51.100"
IP_STAFF="$NET.$((RANDOM % 50 + 10))"
IP_THROTTLE="$NET.$((RANDOM % 50 + 100))"

#-------------------------------------------------------------------------------
sec "1. 管理员用正确口令登用户端：与口令错一样回"

R=$(json -X POST "$PUB/v1/auth/login" -H "X-Real-IP: $IP_STAFF" \
  -d "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PASS\"}" -w '\n%{http_code}')
BODY=$(echo "$R" | sed '$d'); C=$(echo "$R" | tail -1)
[ "$C" = 401 ] && ok "用户端登录回 401" || bad "管理员登用户端的状态码不对" "HTTP $C"
echo "$BODY" | grep -q '邮箱或密码不正确' && ok "提示「邮箱或密码不正确」，不透露是管理账号" || bad "提示文案不对" "$BODY"
echo "$BODY" | grep -q '管理' && bad "提示里出现了「管理」字样" "$BODY" || ok "提示里没有管理账号的线索"
echo "$BODY" | grep -q 'access_token' && bad "响应里带了令牌" "" || ok "响应不含令牌"
ADM_PATH=$(python3 -c "import sys,urllib.parse as u;print(u.urlsplit(sys.argv[1]).path.strip('/'))" "$ADM")
if echo "$BODY" | python3 -c "import sys,json;m=json.load(sys.stdin)['error']['message'];sys.exit(0 if ('/' not in m and 'http' not in m) else 1)"; then
  ok "提示里没有任何路径或地址${ADM_PATH:+（后台前缀不外泄）}"
else
  bad "提示里出现了路径或地址" "$BODY"
fi

#-------------------------------------------------------------------------------
sec "2. 口令不对、邮箱不存在，回应与上面完全一样"

errsig(){ python3 -c "import sys,json;e=json.load(sys.stdin)['error'];print(e['code']+'|'+e['message'])" 2>/dev/null; }
S_OK=$(echo "$BODY" | errsig)
R=$(json -X POST "$PUB/v1/auth/login" -H "X-Real-IP: $IP_STAFF" \
  -d "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"wrong-password-e2e\"}" -w '\n%{http_code}')
BODY=$(echo "$R" | sed '$d'); C=$(echo "$R" | tail -1)
S_WRONG=$(echo "$BODY" | errsig)
R=$(json -X POST "$PUB/v1/auth/login" -H "X-Real-IP: $IP_STAFF" \
  -d "{\"email\":\"nobody_$RANDOM@example.test\",\"password\":\"wrong-password-e2e\"}" -w '\n%{http_code}')
S_NONE=$(echo "$R" | sed '$d' | errsig); C_NONE=$(echo "$R" | tail -1)
[ "$C" = 401 ] && [ -n "$S_OK" ] && [ "$S_OK" = "$S_WRONG" ] && [ "$S_OK" = "$S_NONE" ] && [ "$C_NONE" = 401 ] \
  && ok "口令对、口令错、邮箱不存在：回应一样（$S_OK）" || bad "回应可被用来枚举管理员" "$C $S_OK / $S_WRONG / $C_NONE $S_NONE"

#-------------------------------------------------------------------------------
sec "3. 后台照常；普通用户照常登用户端"

ATOK=$(json -X POST "$ADM/v1/auth/login" -d "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PASS\"}" | jqr "['access_token']")
[ -n "$ATOK" ] && ok "同一账号登后台成功" || bad "管理员登不进后台" ""
UE="staffe2e_$(date +%s)_$RANDOM@example.com"
R=$(json -X POST "$PUB/v1/auth/register/start" -d "{\"email\":\"$UE\"}")
RT=$(echo "$R" | jqr "['registration_token']"); CD=$(echo "$R" | jqr "['dev_code']")
json -X POST "$PUB/v1/auth/register/complete" \
  -d "{\"registration_token\":\"$RT\",\"code\":\"$CD\",\"password\":\"Staff!User2026\"}" >/dev/null
C=$(status_of -X POST "$PUB/v1/auth/login" -H 'Content-Type: application/json' \
  -d "{\"email\":\"$UE\",\"password\":\"Staff!User2026\"}")
[ "$C" = 200 ] && ok "普通用户照常登用户端" || bad "普通用户登用户端失败" "HTTP $C"

#-------------------------------------------------------------------------------
sec "4. 登录失败审计：被拦与口令错都记，同一 IP 窗口内只记一条"

N=$("$PSQL" -X -qAtc "SELECT count(*) FROM audit_events a JOIN users u ON u.id = a.resource_id
  WHERE u.email = '$ADMIN_EMAIL' AND a.action = 'user.login_failed'
    AND COALESCE(to_jsonb(a)->>'error_code', to_jsonb(a)->'data'->>'reason') = 'staff_portal_blocked'
    AND a.occurred_at > now() - interval '10 minutes'" | tr -d '[:space:]')
[ "${N:-0}" -ge 1 ] && ok "用户端禁登记了审计（staff_portal_blocked）" || bad "用户端禁登没有审计" "count=$N"

before=$("$PSQL" -X -qAtc "SELECT count(*) FROM audit_events WHERE action = 'user.login_failed'" | tr -d '[:space:]')
for i in 1 2 3 4 5; do
  json -X POST "$PUB/v1/auth/login" -H "X-Real-IP: $IP_THROTTLE" \
    -d "{\"email\":\"nobody${i}_$RANDOM@example.test\",\"password\":\"wrong-password-e2e\"}" >/dev/null
done
after=$("$PSQL" -X -qAtc "SELECT count(*) FROM audit_events WHERE action = 'user.login_failed'" | tr -d '[:space:]')
[ $((after - before)) -eq 1 ] && ok "同一 IP 撞 5 个账号只记 1 条失败审计" || bad "失败审计没有按 IP 聚合" "delta=$((after - before))"

echo
echo "通过 $pass 项，失败 $fail 项"
[ "$fail" -eq 0 ]
