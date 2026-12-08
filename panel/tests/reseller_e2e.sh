#!/usr/bin/env bash
# 分销端到端（reseller 模块；module-order-reseller.md「分销销毁」「销毁前的预估」）：
#   1. 分销总开关关着时申请回 403；打开后申请 → 重复申请 409 → 未通过就开回 403 → 后台列表看到 → 通过 → 再通过 409；
#   2. 分销专用订阅域名组没配时开回 409，配好后：
#      订阅套餐 9.90 元 / 月，后台统一折扣 2000（打八折）→ 单价 = floor(990 × 8000 / 10000) = 792 分，开 2 份共 1584；
#      先试开 3 份（3 × 792 = 2376 > 余额 2000）按余额 409、不扣钱；一次性永久不限流量套餐 5.00 元 → 400 分；
#      每天上限 3 份：已开 3 份再开回 409；
#   3. 列表、用量、品牌名；客户第一次拉取（非浏览器 UA）才开始计时（pending → live）；
#   4. 销毁的三种退法（规则独立推出期望值，不照抄实现）：
#      待激活：原数退 792；订阅套餐已激活：按剩余时间折，刚激活时剩余比例 ∈ (1 − 1/792, 1) → floor 后正好 791；
#      一次性永久不限流量、激活后 7 天内：全额退 400，window_remaining_seconds 在 (7 天 − 10 分钟, 7 天]；
#      每次预估等于实退；同一份再销毁 409；
#   5. 余额：2000 − 1584 − 400 + 792 + 791 + 400 = 1999 分；reseller_refund 账本交易 3 笔、各自配平，全部科目无漂移；
#   6. 后台暂停分销商后再开回 403。
#
# 仍用 SQL 的步骤及原因：可服务节点（e2e 无节点端，照 e2e.sh）、账本交易条数与配平、漂移（核对库内事实，无等价只读 API）。
#
# 会建用户、订单、账本，只许在一次性库上跑：RESELLER_E2E_DISPOSABLE=YES_DELETE_FIXTURES，库名带独立的 test / e2e 段。
# 退出时把分销设置与订阅域名分组恢复成开始时的样子。
set -uo pipefail

PUB=${PUB:-http://127.0.0.1:9000}
ADM=${ADM:-http://127.0.0.1:9001}
PSQL=${PSQL:-/opt/pandora/deploy/psql.sh}
ADMIN_EMAIL=${ADMIN_EMAIL:-}
ADMIN_PASS=${ADMIN_PASS:-}

. "$(dirname "$0")/lib/kit.sh"
kit_guard RESELLER_E2E_DISPOSABLE

STAMP="$(date +%s)$RANDOM"
RS_ORIG=""; DOM_ORIG=""
# 客户端拉取用的 UA（不是浏览器、不是链接预览，才算客户第一次使用）
CLIENT_UA="clash.meta/1.18.0"

# 把 GET /v1/subscription-domains 的响应转成 PUT 的请求体；第二个参数非空时追加一个分销专用组
domains_body() {
  python3 - "$1" "${2:-}" <<'PY'
import json, sys
cur = json.loads(sys.argv[1])
groups = [{"name": g["name"], "is_default": g["is_default"], "is_reseller": g["is_reseller"],
           "domains": [{"base_url": d["base_url"], "weight": d["weight"]} for d in g["domains"]],
           "user_group_ids": g["user_group_ids"]} for g in cur["groups"]]
if sys.argv[2]:
    groups.append({"name": "分销 e2e", "is_default": False, "is_reseller": True,
                   "domains": [{"base_url": sys.argv[2], "weight": 1}], "user_group_ids": []})
print(json.dumps({"groups": groups}))
PY
}
cleanup() {
  local status=$?
  trap - EXIT
  kit_admin_login 2>/dev/null || true
  if [ -n "$RS_ORIG" ]; then
    req POST "$ADM/v1/settings/reseller" -H "$AH" -d "$RS_ORIG"
    [ "$HTTP" = 200 ] || [ "$HTTP" = 204 ] || { echo "  [恢复失败] 分销设置 HTTP $HTTP" >&2; status=1; }
  fi
  if [ -n "$DOM_ORIG" ]; then
    req PUT "$ADM/v1/subscription-domains" -H "$AH" -d "$(domains_body "$DOM_ORIG")"
    [ "$HTTP" = 200 ] || { echo "  [恢复失败] 订阅域名分组 HTTP $HTTP" >&2; status=1; }
  fi
  exit "$status"
}
trap cleanup EXIT

# me：读分销中心总览进 $BODY
me() { req GET "$PUB/v1/me/reseller" -H "$UAH"; }
# pull_link <link>：以客户端身份拉一次（连面板用户端地址，路径与 Host 都取自链接：分销链接在分销域名上，
# 域名分工按 Host 判，不能借官网域名拉）；打印状态码
pull_link() {
  local path host
  path=$(python3 -c 'import sys,urllib.parse as u;print(u.urlsplit(sys.argv[1]).path)' "$1")
  host=$(python3 -c 'import sys,urllib.parse as u;print(u.urlsplit(sys.argv[1]).netloc)' "$1")
  curl -sS -o /dev/null -w '%{http_code}' "$PUB$path" -H "Host: $host" -H "User-Agent: $CLIENT_UA" -H "X-Real-IP: 198.51.100.$((RANDOM % 200 + 20))"
}
# item <subscription id> <python 表达式，对一项 x 求值>：从 $BODY 的列表里取这一份
item() { jx "[$2 for x in d['items'] if x['id']=='$1']"; }

#-------------------------------------------------------------------------------
sec "0. 夹具：套餐、买家、分销设置"

kit_admin_login && ok "后台已登录" || { bad "后台登录失败" ""; kit_finish; exit 1; }
req GET "$ADM/v1/settings/reseller" -H "$AH"
[ "$HTTP" = 200 ] && RS_ORIG=$(jx "json.dumps({k: d[k] for k in ('enabled','discount_bp','daily_limit')})") \
  && ok "读到分销设置原值（退出时恢复）" || { bad "读分销设置失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req POST "$ADM/v1/settings/reseller" -H "$AH" -d '{"enabled":false,"discount_bp":2000,"daily_limit":3}'
[ "$HTTP" = 200 ] || [ "$HTTP" = 204 ] && ok "分销先关着：折扣 2000、每天 3 份" || bad "写分销设置失败" "HTTP $HTTP $BODY"

kit_serving_pool "rs-${STAMP}" 22301 && ok "线路（池、服务器、可服务节点）" || { bad "建线路失败" ""; kit_finish; exit 1; }
req POST "$ADM/v1/plans" -H "$AH" -H "Idempotency-Key: rs-plan-${STAMP}" \
  -d "{\"kind\":\"subscription\",\"name\":\"RS 月付 ${STAMP}\",\"visibility\":\"public\",\"traffic_bytes\":107374182400,\"max_devices\":3,
       \"pool_ids\":[\"${POOL_ID}\"],\"prices\":[{\"billing_interval\":\"month\",\"interval_count\":1,\"unit_amount\":990}],\"publish\":true}"
PLAN_SUB=$(jb "['plan']['id']")
[ -n "$PLAN_SUB" ] && ok "订阅套餐 9.90 元 / 月" || { bad "建订阅套餐失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req POST "$ADM/v1/plans" -H "$AH" -H "Idempotency-Key: rs-plan1-${STAMP}" \
  -d "{\"kind\":\"one_time\",\"name\":\"RS 永久 ${STAMP}\",\"visibility\":\"public\",\"unit_amount\":500,\"pool_ids\":[\"${POOL_ID}\"],\"publish\":true}"
PLAN_ONE=$(jb "['plan']['id']")
[ -n "$PLAN_ONE" ] && ok "一次性套餐 5.00 元、永久、不限流量" || { bad "建一次性套餐失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
PLANS=$(curl -sS "$PUB/v1/plans")
price_of() { printf '%s' "$PLANS" | python3 -c "
import sys,json
for p in json.load(sys.stdin).get('plans',[]):
    if p['id']=='$1': print(p['prices'][0]['id'], p['prices'][0]['unit_amount'])" 2>/dev/null; }
read -r PRICE_SUB AMT_SUB <<<"$(price_of "$PLAN_SUB")"
read -r PRICE_ONE AMT_ONE <<<"$(price_of "$PLAN_ONE")"
[ "$AMT_SUB" = 990 ] && [ "$AMT_ONE" = 500 ] && ok "用户端目录可见两个套餐（990 / 500 分）" || { bad "目录价格不对" "$AMT_SUB / $AMT_ONE"; kit_finish; exit 1; }

UE="rse2e_${STAMP}@example.test"; UP="Resell!E2e2026x"
UID_=$(kit_register "$UE" "$UP")
UTOK=$(kit_login "$PUB" "$UE" "$UP")
[ -n "$UID_" ] && [ -n "$UTOK" ] && ok "申请人已注册并登录" || { bad "注册或登录失败" ""; kit_finish; exit 1; }
UAH="Authorization: Bearer $UTOK"
req POST "$ADM/v1/users/$UID_/balance" -H "$AH" -H "Idempotency-Key: rs-bal-${STAMP}" -d '{"amount":2000,"reason":"reseller e2e 充值"}'
[ "$HTTP" = 200 ] && [ "$(jb "['balance']")" = 2000 ] && ok "后台加余额 2000 分" || { bad "加余额失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }

#-------------------------------------------------------------------------------
sec "1. 申请与审核"

APPLY='{"contact":"tg: @e2e_reseller","channel":"e2e 渠道","expected_volume":"10 份 / 天"}'
req POST "$PUB/v1/me/reseller/apply" -H "$UAH" -d "$APPLY"
[ "$HTTP" = 403 ] && ok "总开关关着时申请：403（$(errmsg)）" || bad "总开关关着也能申请" "HTTP $HTTP $BODY"
req POST "$ADM/v1/settings/reseller" -H "$AH" -d '{"enabled":true,"discount_bp":2000,"daily_limit":3}'
[ "$HTTP" = 200 ] || [ "$HTTP" = 204 ] && ok "打开分销" || { bad "打开分销失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
me
[ "$(jb "['enabled']")" = True ] && [ "$(jb "['status']")" = "" ] && [ "$(jb "['application']")" = None ] \
  && ok "总览：已开放、不是分销商、没有申请" || bad "申请前总览不对" "$BODY"

req POST "$PUB/v1/me/reseller/apply" -H "$UAH" -d '{"contact":"","channel":"","expected_volume":""}'
[ "$HTTP" = 422 ] && ok "联系方式空：422" || bad "空联系方式没被拒" "HTTP $HTTP $BODY"
req POST "$PUB/v1/me/reseller/apply" -H "$UAH" -d "$APPLY"
APP_ID=$(jb "['id']")
[ "$HTTP" = 201 ] && [ "$(jb "['status']")" = pending ] && ok "提交申请：201 pending" || { bad "申请失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req POST "$PUB/v1/me/reseller/apply" -H "$UAH" -d "$APPLY"
[ "$HTTP" = 409 ] && ok "审核中再申请：409（$(errmsg)）" || bad "能重复申请" "HTTP $HTTP $BODY"
req POST "$PUB/v1/me/reseller/open" -H "$UAH" -H "Idempotency-Key: rs-early-${STAMP}" \
  -d "{\"plan_id\":\"$PLAN_SUB\",\"price_id\":\"$PRICE_SUB\",\"count\":1}"
[ "$HTTP" = 403 ] && ok "没通过就开：403（$(errmsg)）" || bad "没通过也能开" "HTTP $HTTP $BODY"

req GET "$ADM/v1/reseller/applications?status=pending&limit=100" -H "$AH"
[ "$(jx "[(x['user_id'],x['email'],x['contact']) for x in d['items'] if x['id']=='$APP_ID']")" = "[('$UID_', '$UE', 'tg: @e2e_reseller')]" ] \
  && ok "后台待审列表看到这条（账号、邮箱、联系方式）" || bad "后台待审列表里没有" "$BODY"
req POST "$ADM/v1/reseller/applications/$APP_ID/approve" -H "$AH"
[ "$HTTP" = 204 ] && ok "后台通过：204" || bad "通过失败" "HTTP $HTTP $BODY"
req POST "$ADM/v1/reseller/applications/$APP_ID/approve" -H "$AH"
[ "$HTTP" = 409 ] && ok "再通过一次：409" || bad "能重复审核" "HTTP $HTTP $BODY"
req GET "$ADM/v1/resellers?limit=100" -H "$AH"
[ "$(jx "[(x['status'],x['discount_bp']) for x in d['items'] if x['user_id']=='$UID_']")" = "[('active', None)]" ] \
  && ok "后台分销商列表：active、跟统一折扣" || bad "后台分销商列表不对" "$BODY"
me
[ "$(jb "['status']")" = active ] && [ "$(jb "['discount_bp']")" = 2000 ] && [ "$(jb "['daily_limit']")" = 3 ] && [ "$(jb "['balance']")" = 2000 ] \
  && ok "总览：active、折扣 2000、每天 3 份、余额 2000" || bad "通过后总览不对" "$BODY"
req POST "$PUB/v1/me/reseller/brand" -H "$UAH" -d '{"brand_name":"E2E 加速"}'
[ "$HTTP" = 204 ] && me && [ "$(jb "['brand_name']")" = "E2E 加速" ] && ok "设品牌名" || bad "设品牌名失败" "HTTP $HTTP $BODY"

#-------------------------------------------------------------------------------
sec "2. 开订阅（折扣、余额、每日上限）"

req GET "$ADM/v1/subscription-domains" -H "$AH"
[ "$HTTP" = 200 ] && DOM_ORIG=$BODY || { bad "读订阅域名分组失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
HAS_RS=$(jx "any(g['is_reseller'] and g['domains'] for g in d['groups'])")
if [ "$HAS_RS" = False ]; then
  req POST "$PUB/v1/me/reseller/open" -H "$UAH" -H "Idempotency-Key: rs-nodom-${STAMP}" \
    -d "{\"plan_id\":\"$PLAN_SUB\",\"price_id\":\"$PRICE_SUB\",\"count\":1}"
  [ "$HTTP" = 409 ] && ok "没配分销域名时开：409（$(errmsg)）" || bad "没配分销域名也能开" "HTTP $HTTP $BODY"
  req PUT "$ADM/v1/subscription-domains" -H "$AH" -d "$(domains_body "$DOM_ORIG" "https://rs-${STAMP}.example.test")"
  [ "$HTTP" = 200 ] && ok "加分销专用域名组（退出时恢复）" || { bad "加分销域名组失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
else
  DOM_ORIG=""
  ok "已有分销专用域名组，沿用"
fi

# 份数在每日上限内（3 ≤ 3），钱不够：3 × 792 = 2376 > 2000
req POST "$PUB/v1/me/reseller/open" -H "$UAH" -H "Idempotency-Key: rs-poor-${STAMP}" \
  -d "{\"plan_id\":\"$PLAN_SUB\",\"price_id\":\"$PRICE_SUB\",\"count\":3}"
[ "$HTTP" = 409 ] && [[ "$(errmsg)" == *余额* ]] && ok "余额不够（3 × 792 > 2000）：409（$(errmsg)）" || bad "余额不够没按余额拒" "HTTP $HTTP $BODY"
me
[ "$(jb "['balance']")" = 2000 ] && [ "$(jb "['counts']['pending']")" = 0 ] && ok "被拒时不扣钱、不开" || bad "被拒却扣了钱或开了" "$BODY"

req POST "$PUB/v1/me/reseller/open" -H "$UAH" -H "Idempotency-Key: rs-open-${STAMP}" \
  -d "{\"plan_id\":\"$PLAN_SUB\",\"price_id\":\"$PRICE_SUB\",\"count\":2,\"labels\":[\"客户 A\",\"客户 B\"]}"
SUB_A=$(jb "['subscription_ids'][0]"); SUB_B=$(jb "['subscription_ids'][1]")
[ "$HTTP" = 201 ] && [ -n "$SUB_A" ] && [ -n "$SUB_B" ] && ok "开 2 份订阅套餐：201" || { bad "开通失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
[ "$(jb "['unit_price']")" = 792 ] && [ "$(jb "['total']")" = 1584 ] && ok "单价 792（990 打八折）、合计 1584" || bad "折扣价不对" "$BODY"
req POST "$PUB/v1/me/reseller/open" -H "$UAH" -H "Idempotency-Key: rs-open-${STAMP}" \
  -d "{\"plan_id\":\"$PLAN_SUB\",\"price_id\":\"$PRICE_SUB\",\"count\":2,\"labels\":[\"客户 A\",\"客户 B\"]}"
[ "$(jb "['subscription_ids'][0]")" = "$SUB_A" ] && ok "同幂等键重放回同一批" || bad "幂等重放不是同一批" "HTTP $HTTP $BODY"
me
[ "$(jb "['balance']")" = 416 ] && [ "$(jb "['counts']['pending']")" = 2 ] && ok "余额 2000 − 1584 = 416；待激活 2 份" || bad "开通后余额或计数不对" "$BODY"

req POST "$PUB/v1/me/reseller/open" -H "$UAH" -H "Idempotency-Key: rs-one-${STAMP}" \
  -d "{\"plan_id\":\"$PLAN_ONE\",\"price_id\":\"$PRICE_ONE\",\"count\":1,\"labels\":[\"客户 C\"]}"
SUB_C=$(jb "['subscription_ids'][0]")
[ "$HTTP" = 201 ] && [ "$(jb "['unit_price']")" = 400 ] && ok "开 1 份一次性：单价 400（500 打八折）" || { bad "开一次性失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req POST "$PUB/v1/me/reseller/open" -H "$UAH" -H "Idempotency-Key: rs-limit-${STAMP}" \
  -d "{\"plan_id\":\"$PLAN_ONE\",\"price_id\":\"$PRICE_ONE\",\"count\":1}"
[ "$HTTP" = 409 ] && [[ "$(errmsg)" == *每天最多开\ 3\ 份* ]] && ok "今天已开 3 份再开：409（$(errmsg)）" || bad "超过每日上限没按上限拒" "HTTP $HTTP $BODY"
me
[ "$(jb "['balance']")" = 16 ] && ok "余额 416 − 400 = 16" || bad "余额不对" "$BODY"

#-------------------------------------------------------------------------------
sec "3. 列表、用量、激活"

req GET "$PUB/v1/me/reseller/subscriptions" -H "$UAH"
[ "$(jb "['total']")" = 3 ] && ok "列表 3 份" || bad "列表份数不对" "$BODY"
[ "$(item "$SUB_A" "(x['label'],x['state'],x['period_end'],x['plan_id'])")" = "[('客户 A', 'pending', None, '$PLAN_SUB')]" ] \
  && ok "A：备注、待激活、没有期末、套餐对" || bad "A 的列表项不对" "$BODY"
LINK_B=$(item "$SUB_B" "x['link']" | python3 -c "import sys,ast;print(ast.literal_eval(sys.stdin.read())[0])" 2>/dev/null)
LINK_C=$(item "$SUB_C" "x['link']" | python3 -c "import sys,ast;print(ast.literal_eval(sys.stdin.read())[0])" 2>/dev/null)
[[ "$LINK_B" == "https://rs-${STAMP}.example.test/"* || ( -z "$DOM_ORIG" && -n "$LINK_B" ) ]] && ok "链接出在分销专用域名上" || bad "链接不在分销域名上" "$LINK_B"
req GET "$PUB/v1/me/reseller/subscriptions?state=pending" -H "$UAH"
[ "$(jb "['total']")" = 3 ] && ok "按 pending 筛：3 份" || bad "按状态筛不对" "$BODY"
req GET "$PUB/v1/me/reseller/subscriptions?state=bogus" -H "$UAH"
[ "$HTTP" = 422 ] && ok "不认识的状态：422" || bad "非法状态没被拒" "HTTP $HTTP"
req GET "$PUB/v1/me/reseller/subscriptions/$SUB_B/usage" -H "$UAH"
[ "$HTTP" = 200 ] && [ "$(jb "['first_use']")" = None ] && ok "用量：还没用过（first_use 为空）" || bad "激活前用量不对" "HTTP $HTTP $BODY"
req GET "$PUB/v1/me/reseller/plans-owned" -H "$UAH"
[ "$(jx "sorted(x['id'] for x in d)")" = "$(python3 -c "print(sorted(['$PLAN_SUB','$PLAN_ONE']))")" ] && ok "开过的套餐两个" || bad "开过的套餐不对" "$BODY"

C=$(pull_link "$LINK_B"); C2=$(pull_link "$LINK_C")
[ "$C" = 200 ] && [ "$C2" = 200 ] && ok "客户端拉取 B、C：200" || bad "拉取失败" "B=$C C=$C2"
req GET "$PUB/v1/me/reseller/subscriptions" -H "$UAH"
[ "$(item "$SUB_B" "(x['state'], x['period_end'] is not None, x['last_fetched_at'] is not None)")" = "[('live', True, True)]" ] \
  && ok "B 拉取后：live、有期末与最近拉取" || bad "B 没被激活" "$BODY"
[ "$(item "$SUB_A" "x['state']")" = "['pending']" ] && ok "没拉过的 A 仍待激活" || bad "A 状态变了" "$BODY"
req GET "$PUB/v1/me/reseller/subscriptions/$SUB_B/usage" -H "$UAH"
[ "$(jb "['first_use']")" != None ] && [ "$(jb "['last_pull']")" != None ] && ok "用量：有首次使用与最近拉取" || bad "激活后用量不对" "$BODY"
me
[ "$(jb "['counts']['pending']")" = 1 ] && [ "$(jb "['counts']['live']")" = 2 ] && ok "计数：待激活 1、使用中 2" || bad "计数不对" "$BODY"

#-------------------------------------------------------------------------------
sec "4. 销毁预估与销毁"

# destroy <id> <key>：销毁，退款分数放进 $REFUND
destroy() { req POST "$PUB/v1/me/reseller/subscriptions/$1/destroy" -H "$UAH" -H "Idempotency-Key: rs-del-$2-${STAMP}"; REFUND=$(jb "['refund']"); }
preview() { req GET "$PUB/v1/me/reseller/subscriptions/$1/destroy-preview" -H "$UAH"; }

preview "$SUB_A"
[ "$HTTP" = 200 ] && [ "$(jx "(d['rule'], d['refund'], d['activation_pending'], d['window_remaining_seconds'])")" = "('prorated', 792, True, None)" ] \
  && ok "A 预估：待激活原数退 792（rule=prorated）" || bad "A 预估不对" "HTTP $HTTP $BODY"
destroy "$SUB_A" a
[ "$HTTP" = 200 ] && [ "$REFUND" = 792 ] && ok "A 销毁：退 792" || bad "A 销毁不对" "HTTP $HTTP $BODY"
destroy "$SUB_A" a2
[ "$HTTP" = 409 ] && ok "A 再销毁：409（$(errmsg)）" || bad "能销毁两次" "HTTP $HTTP $BODY"
preview "$SUB_A"
[ "$HTTP" = 409 ] && ok "已销毁的再预估：409" || bad "已销毁的还能预估" "HTTP $HTTP $BODY"

preview "$SUB_B"; PB=$(jb "['refund']")
[ "$HTTP" = 200 ] && [ "$(jx "(d['rule'], d['activation_pending'], d['window_remaining_seconds'])")" = "('prorated', False, None)" ] \
  && ok "B 预估：已激活、按用量折算" || bad "B 预估形状不对" "HTTP $HTTP $BODY"
[ "$PB" = 791 ] && ok "B 预估退 791（刚激活，剩余比例略小于 1，792 向下取整到分）" || bad "B 预估金额不是 791" "$PB"
destroy "$SUB_B" b
[ "$HTTP" = 200 ] && [ "$REFUND" = "$PB" ] && ok "B 销毁：实退 $REFUND = 预估" || bad "B 实退与预估不一致" "HTTP $HTTP $BODY（预估 $PB）"

preview "$SUB_C"; PC=$(jb "['refund']")
[ "$HTTP" = 200 ] && [ "$(jx "(d['rule'], d['refund'], d['activation_pending'])")" = "('flat_window', 400, False)" ] \
  && ok "C 预估：永久不限流量、7 天内全退 400" || bad "C 预估不对" "HTTP $HTTP $BODY"
W=$(jb "['window_remaining_seconds']")
[ "${W:-0}" -le 604800 ] && [ "${W:-0}" -gt 604200 ] && ok "C 剩余全退时长 ${W} 秒（刚激活，接近 7 天）" || bad "C 剩余时长不对" "$W"
destroy "$SUB_C" c
[ "$HTTP" = 200 ] && [ "$REFUND" = 400 ] && ok "C 销毁：退 400" || bad "C 销毁不对" "HTTP $HTTP $BODY"
C=$(pull_link "$LINK_C")
[ "$C" = 404 ] && ok "销毁后链接拉取回 404" || bad "销毁后链接还能拉" "HTTP $C"

#-------------------------------------------------------------------------------
sec "5. 余额与账本"

me
[ "$(jb "['balance']")" = 1999 ] && ok "余额 2000 − 1584 − 400 + 792 + 791 + 400 = 1999" || bad "最终余额不对" "$BODY"
[ "$(jb "['counts']['ended']")" = 3 ] && ok "计数：已终止 3 份" || bad "终止计数不对" "$BODY"
N=$(db "SELECT count(*) FROM ledger_transactions WHERE kind = 'reseller_refund' AND source_id IN ('$SUB_A','$SUB_B','$SUB_C')")
[ "$N" = 3 ] && ok "reseller_refund 交易 3 笔（每份一笔）" || bad "退款交易条数不对" "$N"
IMB=$(db "SELECT count(*) FROM (SELECT transaction_id FROM ledger_entries e JOIN ledger_transactions t ON t.id = e.transaction_id
  WHERE t.kind = 'reseller_refund' AND t.source_id IN ('$SUB_A','$SUB_B','$SUB_C')
  GROUP BY transaction_id HAVING sum(CASE direction WHEN 'debit' THEN amount ELSE -amount END) <> 0) x")
[ "$IMB" = 0 ] && ok "退款交易都配平" || bad "有退款交易不平" "$IMB"
[ "$(kit_drift)" = 0 ] && ok "全部科目无漂移" || bad "有科目漂移" "$(kit_drift)"

#-------------------------------------------------------------------------------
sec "6. 后台暂停分销商"

req PATCH "$ADM/v1/resellers/$UID_" -H "$AH" -d '{"status":"suspended","note":"e2e 暂停"}'
[ "$HTTP" = 204 ] && ok "后台暂停：204" || bad "暂停失败" "HTTP $HTTP $BODY"
req POST "$PUB/v1/me/reseller/open" -H "$UAH" -H "Idempotency-Key: rs-susp-${STAMP}" \
  -d "{\"plan_id\":\"$PLAN_ONE\",\"price_id\":\"$PRICE_ONE\",\"count\":1}"
[ "$HTTP" = 403 ] && ok "暂停后开：403（$(errmsg)）" || bad "暂停后还能开" "HTTP $HTTP $BODY"
me
[ "$(jb "['status']")" = suspended ] && ok "总览显示 suspended" || bad "总览状态不对" "$BODY"

kit_finish
