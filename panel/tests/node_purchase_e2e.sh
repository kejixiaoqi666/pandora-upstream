#!/usr/bin/env bash
# 单卖节点（独立节点商品）端到端（module-order-node-shop.md「建独立节点购买单」、module-order-reads.md「用户端售卖入口的发布开关」、module-catalog / subscription 的节点授权）：
#   1. 夹具：可服务的套餐线路、要单卖的另一台节点（打开独立售卖）、后台建节点商品（月付 5.00 元）；
#   2. 发布开关 release.billing.node_shop（00210 新装种成关）：关着时用户端商品列表为空、建单 503、不落单；打开后可见；
#   3. 买家先余额全额买一份订阅套餐（买独立节点要有生效的订阅）；
#   4. 下节点单 → 易支付发起 → 签名回调（连发两次只入账一次）→ 订单履约、账本配平、平台收入 5.00；
#   5. 用户端 /me/node-grants 看到 active 授权（来源 order、一个月后到期、放进那一份），商品列表显示已持有、可续；
#      后台 /users/:id/node-grants 与 /nodes/:id/grants 都看得到；
#   6. 后台收回：收回后用户端不再生效、后台显示 revoked，重复收回 409；
#   7. 后台直接授予一条（来源 admin、长期有效），再收回。
#
# 仍用 SQL 的步骤及原因：可服务节点（e2e 无节点端，照 e2e.sh）、节点行版本（建节点的夹具函数只拿 id）、
# 订单状态、payments / 账本交易条数与配平、漂移（核对库内事实，无等价只读 API）。
#
# 会建用户、订单、账本，只许在一次性库上跑：NODE_PURCHASE_E2E_DISPOSABLE=YES_DELETE_FIXTURES，库名带独立的 test / e2e 段。
# 退出时把发布开关恢复成开始时的状态、关掉自建的易支付渠道。
set -uo pipefail

PUB=${PUB:-http://127.0.0.1:9000}
ADM=${ADM:-http://127.0.0.1:9001}
PSQL=${PSQL:-/opt/pandora/deploy/psql.sh}
ADMIN_EMAIL=${ADMIN_EMAIL:-}
ADMIN_PASS=${ADMIN_PASS:-}

. "$(dirname "$0")/lib/kit.sh"
kit_guard NODE_PURCHASE_E2E_DISPOSABLE

STAMP="$(date +%s)$RANDOM"
SWITCH=release.billing.node_shop
SWITCH_ORIG=""
EPAY_CODE="npay-${STAMP}"
EPAY_KEY="E2E_KEY_$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
EPAY_PID="20$RANDOM"
EPAY_MADE=0

set_switch() { # set_switch true|false
  req POST "$ADM/v1/switches/$SWITCH" -H "$AH" -d "{\"enabled\":$1,\"reason\":\"node purchase e2e\"}"
  [ "$HTTP" = 200 ]
}
cleanup() {
  local status=$?
  trap - EXIT
  kit_admin_login 2>/dev/null || true
  if [ -n "$SWITCH_ORIG" ]; then
    set_switch "$SWITCH_ORIG" || { echo "  [恢复失败] 发布开关 HTTP $HTTP" >&2; status=1; }
  fi
  if [ "$EPAY_MADE" = 1 ]; then
    req POST "$ADM/v1/payment-providers/${EPAY_CODE}/toggle" -H "$AH" -d '{"enabled":false,"accepting_new":false}'
    [ "$HTTP" = 200 ] || { echo "  [恢复失败] 渠道 toggle HTTP $HTTP" >&2; status=1; }
  fi
  exit "$status"
}
trap cleanup EXIT

# 易支付 MD5：非空参数按名升序 k=v&，末尾直接接密钥（照 epay_e2e.sh）
epay_sign() {
  python3 - "$EPAY_KEY" "$@" <<'PY'
import sys, hashlib
key = sys.argv[1]
params = {}
for kv in sys.argv[2:]:
    k, _, v = kv.partition('=')
    if v and k not in ('sign', 'sign_type'):
        params[k] = v
s = '&'.join(f'{k}={params[k]}' for k in sorted(params)) + key
print(hashlib.md5(s.encode()).hexdigest())
PY
}

#-------------------------------------------------------------------------------
sec "1. 夹具：套餐线路、单卖节点、节点商品"

kit_admin_login && ok "后台已登录" || { bad "后台登录失败" ""; kit_finish; exit 1; }
kit_serving_pool "np-${STAMP}" 22201 && ok "套餐线路（池、服务器、可服务节点）" || { bad "建套餐线路失败" ""; kit_finish; exit 1; }
PLAN_POOL=$POOL_ID
req POST "$ADM/v1/plans" -H "$AH" -H "Idempotency-Key: np-plan-${STAMP}" \
  -d "{\"kind\":\"subscription\",\"name\":\"NP 套餐 ${STAMP}\",\"visibility\":\"public\",\"traffic_bytes\":107374182400,\"max_devices\":3,
       \"pool_ids\":[\"${PLAN_POOL}\"],\"prices\":[{\"billing_interval\":\"month\",\"interval_count\":1,\"unit_amount\":990}],\"publish\":true}"
PLAN_ID=$(jb "['plan']['id']")
[ -n "$PLAN_ID" ] && ok "订阅套餐已建成并上架（9.90 元 / 月）" || { bad "建套餐失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
PRICE_ID=$(curl -sS "$PUB/v1/plans" | python3 -c "
import sys,json
for p in json.load(sys.stdin).get('plans',[]):
    if p['id']=='$PLAN_ID': print(p['prices'][0]['id'])" 2>/dev/null)
[ -n "$PRICE_ID" ] && ok "用户端目录可见套餐" || { bad "用户端目录里没有套餐" ""; kit_finish; exit 1; }

kit_serving_pool "nps-${STAMP}" 22202 && ok "要单卖的节点（另一个池）" || { bad "建单卖节点失败" ""; kit_finish; exit 1; }
SALE_NODE=$NODE_ID
RV=$(db "SELECT row_version FROM nodes WHERE id = '$SALE_NODE'")
req PATCH "$ADM/v1/nodes/$SALE_NODE" -H "$AH" -d "{\"row_version\":$RV,\"allow_standalone_sale\":true}"
[ "$HTTP" = 200 ] && ok "节点打开独立售卖" || { bad "打开独立售卖失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }

req POST "$ADM/v1/node-products" -H "$AH" -H "Idempotency-Key: np-prod-${STAMP}" \
  -d "{\"node_id\":\"$SALE_NODE\",\"name\":\"独享线路 ${STAMP}\",\"description\":\"e2e\",\"prices\":[{\"interval\":\"month\",\"interval_count\":1,\"amount\":500}]}"
PROD_ID=$(jb "['id']")
[ "$HTTP" = 201 ] && [ -n "$PROD_ID" ] && [ "$(jb "['status']")" = active ] && [ "$(jb "['node_live']")" = True ] \
  && ok "节点商品已上架（月付 500 分）" || { bad "建节点商品失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req POST "$ADM/v1/node-products" -H "$AH" -H "Idempotency-Key: np-prod2-${STAMP}" \
  -d "{\"node_id\":\"$SALE_NODE\",\"name\":\"重复 ${STAMP}\",\"prices\":[{\"interval\":\"month\",\"interval_count\":1,\"amount\":500}]}"
[ "$HTTP" = 409 ] && ok "同一节点再建在售商品：409" || bad "同一节点能建第二个在售商品" "HTTP $HTTP $BODY"
req GET "$ADM/v1/node-products" -H "$AH"
[ "$(jx "[p['id'] for p in d['products']].count('$PROD_ID')")" = 1 ] && ok "后台商品列表里有它" || bad "后台商品列表里没有它" "$BODY"

#-------------------------------------------------------------------------------
sec "2. 买家：注册并余额买一份订阅套餐"

UE="npe2e_${STAMP}@example.test"; UP="NodeP!E2e2026x"
UID_=$(kit_register "$UE" "$UP")
UTOK=$(kit_login "$PUB" "$UE" "$UP")
[ -n "$UID_" ] && [ -n "$UTOK" ] && ok "买家已注册并登录" || { bad "注册或登录失败" ""; kit_finish; exit 1; }
UAH="Authorization: Bearer $UTOK"
req POST "$ADM/v1/users/$UID_/balance" -H "$AH" -H "Idempotency-Key: np-bal-${STAMP}" -d '{"amount":990,"reason":"node purchase e2e 充值"}'
[ "$HTTP" = 200 ] && [ "$(jb "['balance']")" = 990 ] && ok "后台给买家加 990 分余额" || { bad "加余额失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req POST "$PUB/v1/orders" -H "$UAH" -H "Idempotency-Key: np-order-${STAMP}" \
  -d "{\"plan_id\":\"$PLAN_ID\",\"price_id\":\"$PRICE_ID\",\"use_balance\":990}"
[ "$HTTP" = 201 ] && [ "$(jb "['payable_amount']")" = 0 ] && ok "余额全额买下套餐（应付 0）" || { bad "买套餐失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
SUB_ID=$(db "SELECT id FROM subscriptions WHERE user_id = '$UID_' AND status = 'active' LIMIT 1")
[ -n "$SUB_ID" ] && ok "买家有一份生效中的订阅" || { bad "没有生效的订阅" ""; kit_finish; exit 1; }

#-------------------------------------------------------------------------------
sec "3. 发布开关"

req GET "$ADM/v1/switches" -H "$AH"
SWITCH_ORIG=$(jx "[('true' if s['enabled'] else 'false') for s in d['switches'] if s['code']=='$SWITCH'][0]")
[ "$SWITCH_ORIG" = true ] || [ "$SWITCH_ORIG" = false ] && ok "读到开关原值：$SWITCH_ORIG（退出时恢复）" || { bad "开关列表里没有 $SWITCH" "$BODY"; SWITCH_ORIG=""; kit_finish; exit 1; }
set_switch false && ok "关掉 $SWITCH" || bad "关开关失败" "HTTP $HTTP $BODY"
req GET "$PUB/v1/me/node-shop" -H "$UAH"
[ "$HTTP" = 200 ] && [ "$(jb "['items'].__len__()")" = 0 ] && ok "关着时商品列表为空" || bad "关着时仍列出商品" "HTTP $HTTP $BODY"
NPRICE=$(db "SELECT id FROM node_product_prices WHERE product_id = '$PROD_ID' AND status = 'active' LIMIT 1")
N0=$(db "SELECT count(*) FROM orders WHERE user_id = '$UID_'")
req POST "$PUB/v1/me/node-orders" -H "$UAH" -H "Idempotency-Key: np-closed-${STAMP}" -d "{\"price_id\":\"$NPRICE\",\"use_balance\":0}"
[ "$HTTP" = 503 ] && ok "关着时建单 503（$(errmsg)）" || bad "关着时建单没被拒" "HTTP $HTTP $BODY"
[ "$(db "SELECT count(*) FROM orders WHERE user_id = '$UID_'")" = "$N0" ] && ok "关着时没落单" || bad "关着时落了单" ""
set_switch true && ok "打开 $SWITCH" || { bad "开开关失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }

#-------------------------------------------------------------------------------
sec "4. 用户端商品列表"

req GET "$PUB/v1/me/node-shop" -H "$UAH"
ITEM=$(printf '%s' "$BODY" | python3 -c "
import sys,json
for it in json.load(sys.stdin)['items']:
    if it['id']=='$PROD_ID':
        p=it['prices'][0]
        print(p['id'], p['amount'], it['held'], it['can_buy'], ','.join(it['bind_targets']))" 2>/dev/null)
read -r SHOP_PRICE SHOP_AMT SHOP_HELD SHOP_BUY SHOP_TARGETS <<<"$ITEM"
[ "$SHOP_PRICE" = "$NPRICE" ] && [ "$SHOP_AMT" = 500 ] && ok "商品可见，价格 500 分" || bad "商品不可见或价格不对" "$BODY"
[ "$SHOP_HELD" = False ] && [ "$SHOP_BUY" = True ] && [ "$SHOP_TARGETS" = "$SUB_ID" ] \
  && ok "未持有、可买，放进的那份是买家唯一的订阅" || bad "持有 / 可买 / 放进哪份不对" "$ITEM"

#-------------------------------------------------------------------------------
sec "5. 下单与易支付"

prov_body=$(python3 -c "import json; print(json.dumps({
  'code':'${EPAY_CODE}','adapter':'epay','display_name':'NP Epay ${STAMP}',
  'base_url':'https://pay.example.test','methods':['alipay'],'default_method':'alipay',
  'merchant_id':'${EPAY_PID}','key':'${EPAY_KEY}'}))")
req POST "$ADM/v1/payment-providers" -H "$AH" -H "Idempotency-Key: np-prov-${STAMP}" -d "$prov_body"
[ "$HTTP" = 201 ] && EPAY_MADE=1 && ok "易支付渠道已建" || { bad "建渠道失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req POST "$ADM/v1/payment-providers/${EPAY_CODE}/toggle" -H "$AH" -d '{"enabled":true,"accepting_new":true}'
[ "$HTTP" = 200 ] && ok "渠道启用" || bad "渠道启用失败" "HTTP $HTTP $BODY"

req POST "$PUB/v1/me/node-orders" -H "$UAH" -H "Idempotency-Key: np-node-${STAMP}" -d "{\"price_id\":\"$NPRICE\",\"use_balance\":0}"
ORDER_ID=$(jb "['order_id']"); ORDER_NO=$(jb "['order_no']")
[ "$HTTP" = 201 ] && [ "$(jb "['payable_amount']")" = 500 ] && [ "$(jb "['total_amount']")" = 500 ] \
  && ok "节点单已建，应付 500 分" || { bad "建节点单失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req POST "$PUB/v1/me/node-orders" -H "$UAH" -H "Idempotency-Key: np-node-${STAMP}" -d "{\"price_id\":\"$NPRICE\",\"use_balance\":0}"
[ "$(jb "['order_id']")" = "$ORDER_ID" ] && ok "同幂等键重放回同一张单" || bad "幂等重放不是同一张单" "HTTP $HTTP $BODY"
[ "$(db "SELECT kind FROM orders WHERE id = '$ORDER_ID'")" = node ] && ok "订单种类 node" || bad "订单种类不对" ""

req POST "$PUB/v1/orders/$ORDER_ID/pay" -H "$UAH" -d "{\"provider\":\"$EPAY_CODE\",\"method\":\"alipay\"}"
[ "$HTTP" = 201 ] && ok "发起支付（201）" || bad "发起支付失败" "HTTP $HTTP $BODY"
TRADE_NO="NP${STAMP}"; MONEY="5.00"
NOTIFY="$PUB/v1/webhooks/payments/${EPAY_CODE}"
SIG=$(epay_sign "pid=${EPAY_PID}" "trade_no=${TRADE_NO}" "out_trade_no=${ORDER_NO}" "type=alipay" "money=${MONEY}" "trade_status=TRADE_SUCCESS")
URL="${NOTIFY}?pid=${EPAY_PID}&trade_no=${TRADE_NO}&out_trade_no=${ORDER_NO}&type=alipay&money=${MONEY}&trade_status=TRADE_SUCCESS&sign=${SIG}&sign_type=MD5"
R1=$(curl -sS "$URL"); R2=$(curl -sS "$URL")
[ "$R1$R2" = successsuccess ] && ok "签名回调两次都回 success" || bad "回调回执不对" "$R1 / $R2"
[ "$(db "SELECT status FROM orders WHERE id = '$ORDER_ID'")" = fulfilled ] && ok "订单 fulfilled" || bad "订单没履约" "$(db "SELECT status FROM orders WHERE id = '$ORDER_ID'")"
[ "$(db "SELECT count(*) FROM payments WHERE order_id = '$ORDER_ID'")" = 1 ] && ok "两次回调只 1 条支付记录" || bad "支付记录条数不对" ""
TXN=$(db "SELECT id FROM ledger_transactions WHERE source_type = 'order' AND source_id = '$ORDER_ID' AND kind = 'order_paid'")
[ -n "$TXN" ] && [ "$(echo "$TXN" | wc -w)" = 1 ] && ok "order_paid 账本交易 1 笔" || bad "order_paid 交易条数不对" "$TXN"
IMB=$(db "SELECT coalesce(sum(CASE direction WHEN 'debit' THEN amount ELSE -amount END),0) FROM ledger_entries WHERE transaction_id = '$TXN'")
case "$IMB" in 0|0.00) ok "该交易借贷配平" ;; *) bad "借贷不平" "$IMB" ;; esac
REV=$(db "SELECT coalesce(sum(le.amount),0) FROM ledger_entries le JOIN ledger_accounts la ON la.id = le.account_id
  WHERE la.account_type = 'platform_revenue' AND le.direction = 'credit' AND le.transaction_id = '$TXN'")
[ "$REV" = 5.00 ] && ok "平台收入贷方 5.00 元（= 商品价）" || bad "平台收入不对" "$REV"
[ "$(kit_drift)" = 0 ] && ok "全部科目无漂移" || bad "有科目漂移" "$(kit_drift)"

#-------------------------------------------------------------------------------
sec "6. 授权：用户端与后台"

req GET "$PUB/v1/me/node-grants" -H "$UAH"
G=$(printf '%s' "$BODY" | python3 -c "
import sys,json,datetime
gs=json.load(sys.stdin)['grants']
print(len(gs))
for g in gs:
    exp=g['expires_at'] and datetime.datetime.fromisoformat(g['expires_at'].replace('Z','+00:00'))
    days=(exp-datetime.datetime.now(datetime.timezone.utc)).days if exp else -1
    print(g['id'], g['state'], g['source'], g['subscription_id'], days)" 2>/dev/null)
read -r GN <<<"$(echo "$G" | head -1)"
read -r GRANT_ID GSTATE GSRC GSUB GDAYS <<<"$(echo "$G" | sed -n 2p)"
[ "$GN" = 1 ] && [ "$GSTATE" = active ] && [ "$GSRC" = order ] && ok "用户端 1 条授权：active、来源 order" || bad "用户端授权不对" "$BODY"
[ "$GSUB" = "$SUB_ID" ] && ok "授权放进了买家那一份" || bad "授权放进的那份不对" "$G"
[ "${GDAYS:-0}" -ge 27 ] && [ "${GDAYS:-99}" -le 31 ] && ok "一个月后到期（还剩 ${GDAYS} 天）" || bad "到期时间不是一个月" "$GDAYS"

req GET "$PUB/v1/me/node-shop" -H "$UAH"
HELD=$(jx "[(it['held'], it['can_renew']) for it in d['items'] if it['id']=='$PROD_ID']")
[ "$HELD" = "[(True, True)]" ] && ok "商品列表：已持有、可续" || bad "商品列表持有状态不对" "$HELD"

req GET "$ADM/v1/users/$UID_/node-grants" -H "$AH"
[ "$(jx "[(g['id'],g['node_id'],g['source'],g['status'],g['effective']) for g in d['grants']]")" = "[('$GRANT_ID', '$SALE_NODE', 'order', 'active', True)]" ] \
  && ok "后台 /users/:id/node-grants 看到这条（order、active、生效）" || bad "后台用户授权列表不对" "$BODY"
req GET "$ADM/v1/nodes/$SALE_NODE/grants" -H "$AH"
[ "$(jx "[(g['id'],g['user_id'],g['user_email']) for g in d['grants']]")" = "[('$GRANT_ID', '$UID_', '$UE')]" ] \
  && ok "后台 /nodes/:id/grants 看到这条（买家、邮箱）" || bad "后台节点授权列表不对" "$BODY"

#-------------------------------------------------------------------------------
sec "7. 后台收回"

req DELETE "$ADM/v1/node-grants/$GRANT_ID" -H "$AH" -H "Idempotency-Key: np-revoke-${STAMP}"
[ "$HTTP" = 200 ] && [ "$(jb "['deleted']")" = True ] && ok "收回：200" || bad "收回失败" "HTTP $HTTP $BODY"
req DELETE "$ADM/v1/node-grants/$GRANT_ID" -H "$AH" -H "Idempotency-Key: np-revoke2-${STAMP}"
[ "$HTTP" = 409 ] && ok "再收回一次：409（$(errmsg)）" || bad "重复收回没被拒" "HTTP $HTTP $BODY"
req GET "$ADM/v1/users/$UID_/node-grants" -H "$AH"
[ "$(jx "[(g['status'],g['effective'],g['revoked_at'] is not None) for g in d['grants'] if g['id']=='$GRANT_ID']")" = "[('revoked', False, True)]" ] \
  && ok "后台显示 revoked、不生效、有收回时间" || bad "收回后后台状态不对" "$BODY"
req GET "$PUB/v1/me/node-grants" -H "$UAH"
ST=$(jx "[g['state'] for g in d['grants'] if g['id']=='$GRANT_ID']")
[ "$ST" = "[]" ] || [ "$ST" = "['ended']" ] && ok "用户端不再有生效的这条（$ST）" || bad "收回后用户端仍生效" "$BODY"
req GET "$PUB/v1/me/node-shop" -H "$UAH"
[ "$(jx "[it['held'] for it in d['items'] if it['id']=='$PROD_ID']")" = "[False]" ] && ok "商品列表回到未持有" || bad "收回后仍显示持有" "$BODY"

#-------------------------------------------------------------------------------
sec "8. 后台直接授予"

req POST "$ADM/v1/users/$UID_/node-grants" -H "$AH" -H "Idempotency-Key: np-grant-${STAMP}" -d "{\"node_id\":\"$SALE_NODE\",\"note\":\"e2e 赠送\"}"
AG=$(jb "['id']")
[ "$HTTP" = 201 ] && [ "$(jb "['source']")" = admin ] && [ "$(jb "['expires_at']")" = None ] \
  && ok "后台授予：201，来源 admin、长期有效" || bad "后台授予失败" "HTTP $HTTP $BODY"
req GET "$PUB/v1/me/node-grants" -H "$UAH"
[ "$(jx "[(g['state'],g['source']) for g in d['grants'] if g['id']=='$AG']")" = "[('active', 'admin')]" ] \
  && ok "用户端看到后台赠的授权" || bad "用户端看不到赠的授权" "$BODY"
req DELETE "$ADM/v1/node-grants/$AG" -H "$AH" -H "Idempotency-Key: np-revoke3-${STAMP}"
[ "$HTTP" = 200 ] && ok "收回赠的授权" || bad "收回赠的授权失败" "HTTP $HTTP $BODY"
# 授权审计挂在用户上，grant_id 在 data 里
A=$(db "SELECT string_agg(action, ',' ORDER BY action) FROM audit_events WHERE resource_id = '$UID_' AND data->>'grant_id' IN ('$GRANT_ID','$AG')")
[ "$A" = "node.grant_create,node.grant_purchase,node.grant_revoke,node.grant_revoke" ] \
  && ok "购买、授予、两次收回都写了审计" || bad "授权审计不对" "$A"

kit_finish
