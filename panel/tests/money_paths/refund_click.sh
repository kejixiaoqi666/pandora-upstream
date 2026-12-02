#!/usr/bin/env bash
# 「渠道已退款」浏览器真实路径（B2）：造一笔停在挂账的到账 → 在后台页面上真点「渠道已退款」→ 核对库里的收口。
#
# 分三步，中间那步在浏览器里做（ego-browser 跑在桌面那一侧，拿不到本脚本的环境变量）：
#   1. bash refund_click.sh prepare   经真接口建易支付渠道、注册用户、下单、发起支付，推两笔带真签名的不同收款
#                                     → 第二笔进挂账（excess_capture）；把浏览器要用的值写进同目录 .state.json（0600，被 git 忽略）
#   2. ego-browser nodejs -e "await import('file:///<本目录>/refund_click.mjs')"
#                                     后台登录 → 收款 › 待处理到账 → 原因太短被页面拦下 → 填原因点「确认已退款」→ 看到提示
#   3. bash refund_click.sh verify    案为 refunded、原因照存、一笔 late_payment_refunded、一条 late_payment.refunded 审计（操作者是这个管理员）、
#                                     用户余额不动、订单仍已履约、账本每科目与每笔交易都平；最后删掉 .state.json
#
# 仍用 SQL 的步骤：建套餐（发布要可服务节点，这里没有节点端）、核对库内事实（无等价只读接口）。
# 环境：PUB、ADM、PSQL、ADMIN_EMAIL、ADMIN_PASS（必填）；MONEY_PATHS_DISPOSABLE=YES_DELETE_FIXTURES（必填，库名要带独立的 test / e2e 段）。
# ADMIN_UI：浏览器打开的后台地址（缺省 $ADM/；本机用 vite 时如 http://127.0.0.1:5187/，PANDORA_API 指向 $ADM）。
# 要浏览器，CI 不跑；本机跑法见 docs/money-paths-manual-check.md 开头。
set -uo pipefail

PUB=${PUB:-http://127.0.0.1:9000}
ADM=${ADM:-http://127.0.0.1:9001}
PSQL=${PSQL:-/opt/pandora/deploy/psql.sh}
ADMIN_EMAIL=${ADMIN_EMAIL:-}
ADMIN_PASS=${ADMIN_PASS:-}
ADMIN_UI=${ADMIN_UI:-$ADM/}
HERE=$(cd "$(dirname "$0")" && pwd)
STATE="$HERE/.state.json"
REASON="用户重复付款，已在渠道后台全额原路退款（e2e）"

pass=0; fail=0
ok()   { echo "  [ OK ] $1"; pass=$((pass+1)); }
bad()  { echo "  [FAIL] $1"; echo "         $2"; fail=$((fail+1)); }
die()  { echo "  [FATAL] $1" >&2; exit 1; }
db()   { "$PSQL" -X -qAtc "$1" | tr -d '[:space:]'; }
jqr()  { python3 -c "import sys,json;d=json.load(sys.stdin);print(d$1)" 2>/dev/null; }
json() { curl -sS -H 'Content-Type: application/json' "$@"; }
st()   { python3 -c "import json,sys;print(json.load(open(sys.argv[1]))[sys.argv[2]])" "$STATE" "$1"; }

[ "${MONEY_PATHS_DISPOSABLE:-}" = YES_DELETE_FIXTURES ] || die 'MONEY_PATHS_DISPOSABLE=YES_DELETE_FIXTURES is required'
[ -n "$ADMIN_EMAIL" ] && [ -n "$ADMIN_PASS" ] || die 'ADMIN_EMAIL / ADMIN_PASS must be explicit'
DB_NAME=$(db 'SELECT current_database()')
[[ "$DB_NAME" =~ (^|[-_])(test|e2e)([-_]|$) ]] || die 'database name must contain a standalone test/e2e segment'

# 管理员令牌：口令只经环境变量交给 python 拼 JSON，不进命令行参数
admin_token() {
  python3 -c 'import json,os; print(json.dumps({"email": os.environ["ADMIN_EMAIL"], "password": os.environ["ADMIN_PASS"]}))' |
    curl -sS -X POST "$ADM/v1/auth/login" -H 'Content-Type: application/json' --data-binary @- | jqr "['access_token']"
}

# 易支付 MD5：非空参数按名升序 k=v&，末尾直接接密钥（同 epay_e2e.sh）
epay_sign() {
  python3 - "$EPAY_KEY" "$@" <<'PY'
import sys, hashlib
key = sys.argv[1]
params = {}
for kv in sys.argv[2:]:
    k, _, v = kv.partition('=')
    if v and k not in ('sign', 'sign_type'):
        params[k] = v
print(hashlib.md5(('&'.join(f'{k}={params[k]}' for k in sorted(params)) + key).encode()).hexdigest())
PY
}

prepare() {
  echo "=== prepare ==="
  # 只注册一个用户，用不着放宽注册的 IP 限额（缺省每分钟 10 次）
  local stamp tok ah
  stamp="$(date +%s)$RANDOM"
  EPAY_CODE="epay-rc-${stamp}"
  EPAY_KEY="RC_KEY_$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  EPAY_PID="10$RANDOM"
  tok=$(admin_token); [ -n "$tok" ] || die '管理员登录失败'
  ah="Authorization: Bearer $tok"

  local body c
  body=$(python3 -c "import json; print(json.dumps({'code':'${EPAY_CODE}','adapter':'epay','display_name':'退款点击 ${stamp}',
    'base_url':'https://pay.example.test','methods':['alipay'],'default_method':'alipay','merchant_id':'${EPAY_PID}','key':'${EPAY_KEY}'}))")
  c=$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$ADM/v1/payment-providers" -H "$ah" -H 'Content-Type: application/json' \
    -H "Idempotency-Key: rc-prov-${stamp}" -d "$body")
  [ "$c" = 201 ] && ok "易支付渠道已建" || die "建渠道 HTTP $c"
  c=$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$ADM/v1/payment-providers/${EPAY_CODE}/toggle" -H "$ah" \
    -H 'Content-Type: application/json' -d '{"enabled":true,"accepting_new":true}')
  [ "$c" = 200 ] && ok "渠道在收款" || die "toggle HTTP $c"

  local plan ver price
  plan=$(db "INSERT INTO plans (code, name, kind) VALUES ('rc-${stamp}', '退款点击套餐 ${stamp}', 'subscription') RETURNING id")
  ver=$(db "INSERT INTO plan_versions (plan_id, version, max_devices) VALUES ('${plan}', 1, 3) RETURNING id")
  db "INSERT INTO quota_definitions (plan_version_id, metric, period, limit_value) VALUES ('${ver}', 'traffic.bytes', 'cycle', 107374182400)" >/dev/null
  db "UPDATE plan_versions SET status = 'published', frozen_at = now() WHERE id = '${ver}'" >/dev/null
  db "UPDATE plans SET status = 'active', current_version_id = '${ver}' WHERE id = '${plan}'" >/dev/null
  price=$(db "INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count) VALUES ('${plan}', 'subscription', 12.00, 'month', 1) RETURNING id")
  [ -n "$price" ] && ok "套餐已建（SQL）" || die '建套餐失败'

  local email upass r rtok dev uid utok
  email="rc_${stamp}@example.test"
  upass="Rc!E2e2026-$(head -c 6 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  r=$(json -X POST "$PUB/v1/auth/register/start" -d "{\"email\":\"${email}\"}")
  rtok=$(echo "$r" | jqr "['registration_token']"); dev=$(echo "$r" | jqr "['dev_code']" || true)
  r=$(json -X POST "$PUB/v1/auth/register/complete" -d "{\"registration_token\":\"${rtok}\",\"code\":\"${dev:-}\",\"password\":\"${upass}\"}")
  uid=$(echo "$r" | jqr "['user_id']"); [ -n "$uid" ] || die "注册失败：$r"
  utok=$(json -X POST "$PUB/v1/auth/login" -d "{\"email\":\"${email}\",\"password\":\"${upass}\"}" | jqr "['access_token']")
  [ -n "$utok" ] && ok "用户已注册并登录" || die '用户登录失败'

  local order_id order_no otn sig money url
  r=$(json -X POST "$PUB/v1/orders" -H "Authorization: Bearer $utok" -H "Idempotency-Key: rc-order-${stamp}" \
    -d "{\"plan_id\":\"${plan}\",\"price_id\":\"${price}\"}")
  order_id=$(echo "$r" | jqr "['order_id']"); order_no=$(echo "$r" | jqr "['order_no']")
  [ -n "$order_id" ] || die "下单失败：$r"
  c=$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$PUB/v1/orders/${order_id}/pay" -H "Authorization: Bearer $utok" \
    -H 'Content-Type: application/json' -d "{\"provider\":\"${EPAY_CODE}\",\"method\":\"alipay\"}")
  [ "$c" = 201 ] || die "发起支付 HTTP $c"
  otn=$(db "SELECT out_trade_no FROM payment_intents WHERE order_id = '${order_id}' ORDER BY created_at DESC LIMIT 1")
  money=12.00
  for trade in "RC-A-${stamp}" "RC-B-${stamp}"; do
    sig=$(epay_sign "pid=${EPAY_PID}" "trade_no=${trade}" "out_trade_no=${otn}" "type=alipay" "money=${money}" "trade_status=TRADE_SUCCESS")
    url="$PUB/v1/webhooks/payments/${EPAY_CODE}?pid=${EPAY_PID}&trade_no=${trade}&out_trade_no=${otn}&type=alipay&money=${money}&trade_status=TRADE_SUCCESS&sign=${sig}&sign_type=MD5"
    r=$(curl -sS "$url")
    [ "$r" = success ] && ok "收款回调 ${trade} → success" || bad "收款回调 ${trade}" "响应=${r}"
  done

  local case_id kind
  case_id=$(db "SELECT id FROM late_payment_cases WHERE order_id = '${order_id}' AND status = 'suspense'")
  kind=$(db "SELECT case_kind FROM late_payment_cases WHERE id = '${case_id}'")
  [ -n "$case_id" ] && [ "$kind" = excess_capture ] && ok "第二笔进挂账 ${case_id}" || die "没有挂账案（kind=${kind}）"

  # 浏览器要的值：管理员口令写进 0600 文件，不打印
  umask 077
  python3 - "$STATE" <<PY
import json, os, sys
json.dump({"admin_ui": os.environ.get("ADMIN_UI", ""), "admin_email": os.environ["ADMIN_EMAIL"], "admin_pass": os.environ["ADMIN_PASS"],
           "user_email": "${email}", "user_id": "${uid}", "case_id": "${case_id}", "order_id": "${order_id}",
           "order_no": "${order_no}", "reason": "${REASON}"}, open(sys.argv[1], "w"), ensure_ascii=False)
PY
  ok "浏览器参数已写入 $(basename "$STATE")，下一步跑 refund_click.mjs"
}

verify() {
  echo "=== verify ==="
  [ -f "$STATE" ] || die "没有 $STATE，先跑 prepare"
  local case_id uid order_id admin_id n
  case_id=$(st case_id); uid=$(st user_id); order_id=$(st order_id)
  [ "$(db "SELECT status FROM late_payment_cases WHERE id = '${case_id}'")" = refunded ] && ok "案为 refunded" || bad "案状态" "$(db "SELECT status FROM late_payment_cases WHERE id = '${case_id}'")"
  n=$("$PSQL" -X -qAtc "SELECT count(*) FROM late_payment_cases WHERE id = '${case_id}' AND resolution_reason = '${REASON}'")
  [ "$n" = 1 ] && ok "处理原因照存" || bad "处理原因" "count=${n}"
  n=$(db "SELECT count(*) FROM ledger_transactions WHERE kind = 'late_payment_refunded' AND source_id = (SELECT payment_id FROM late_payment_cases WHERE id = '${case_id}')")
  [ "$n" = 1 ] && ok "一笔 late_payment_refunded" || bad "冲销笔数" "${n}"
  admin_id=$(db "SELECT id FROM users WHERE email = lower('${ADMIN_EMAIL}')")
  n=$(db "SELECT count(*) FROM audit_events WHERE action = 'late_payment.refunded' AND resource_id = '${case_id}' AND actor_id = '${admin_id}'")
  [ "$n" = 1 ] && ok "审计 late_payment.refunded，操作者是该管理员" || bad "审计" "count=${n}"
  n=$(db "SELECT COALESCE(sum(balance), 0) FROM ledger_accounts WHERE account_type = 'user_balance' AND owner_user_id = '${uid}'")
  [[ "$n" =~ ^0(\.00)?$ ]] && ok "用户余额不动" || bad "用户余额" "${n}"
  [ "$(db "SELECT status FROM orders WHERE id = '${order_id}'")" = fulfilled ] && ok "原订单仍已履约" || bad "订单状态" ""
  n=$(db "SELECT count(*) FROM (SELECT transaction_id FROM ledger_entries GROUP BY transaction_id
          HAVING SUM(CASE WHEN direction = 'debit' THEN amount ELSE -amount END) <> 0) x")
  [ "$n" = 0 ] && ok "每笔交易借贷相等" || bad "借贷不平的交易" "${n}"
  n=$(db "SELECT count(*) FROM (SELECT a.id FROM ledger_accounts a LEFT JOIN ledger_entries e ON e.account_id = a.id
          GROUP BY a.id, a.account_type, a.balance HAVING a.balance <> (CASE WHEN a.account_type IN
          ('channel_cash','platform_fee_expense','platform_promo_expense','suspense')
          THEN COALESCE(SUM(CASE WHEN e.direction='debit' THEN e.amount ELSE -e.amount END),0)
          ELSE COALESCE(SUM(CASE WHEN e.direction='credit' THEN e.amount ELSE -e.amount END),0) END)) x")
  [ "$n" = 0 ] && ok "科目余额缓存等于分录合计" || bad "漂移科目" "${n}"
  rm -f "$STATE"
}

case "${1:-}" in
  prepare) prepare ;;
  verify) verify ;;
  *) die "用法：$0 prepare | verify" ;;
esac
echo; echo "通过 ${pass}，失败 ${fail}"
[ "$fail" -eq 0 ]
