#!/usr/bin/env bash
# 站点风控（security 模块，后台「安全」的订阅防御、名单、判定、案件）端到端：
#   1. 设置读写：GET / PUT /v1/guard/settings（要幂等键），非法值 422，写审计 guard.settings.save；
#   2. 订阅拉取按来源 IP 限流：sub_ip_per_minute = 2，
#      监控模式下超限照常 200、只记 would_block / rate_ip 事件；拦截模式下超限回伪装 404、记 blocked；总览计数跟上；
#   3. 配置模拟 POST /v1/guard/simulate：按拟用的设置重放拉取日志，超限的算进 would_block；天数越界 422；
#   4. 名单：加 IP 拦截（订阅范围）→ 列表可见 → 这个 IP 拉取 404、别的 IP 200 → 删掉后又 200；
#      会把自己拦住的、太宽的网段 422；
#   5. 判定复核：账号判定（guard_verdicts）由每 10 分钟的行为作业按多天数据算出，e2e 等不起，用 SQL 种一条 watch，
#      再走复核 false_positive → 待处理列表不再有它 → 清除；非法值 422、没有判定的账号 404；
#   6. 案件：立案（带首份快照）→ 同一账号再立案 409 → 再存快照、比较两份 → 案件里停用账号（登录 403、旧令牌 401）
#      → 恢复（能登录）→ 改状态关案，旧修订号 409；各步写 guard.case.* 审计。
#
# 退出时把风控设置恢复成开始时的值（模式、阈值都回原样），删掉脚本加的名单。
# 会建用户、订单、审计，只许在一次性库上跑：GUARD_E2E_DISPOSABLE=YES_DELETE_FIXTURES，库名带独立的 test / e2e 段。
# 来源 IP 用 X-Real-IP 扮演，取 TEST-NET-2（198.51.100.0/24）里每次随机的一段，免得撞上前一轮的限流桶。
set -uo pipefail

PUB=${PUB:-http://127.0.0.1:9000}
ADM=${ADM:-http://127.0.0.1:9001}
PSQL=${PSQL:-/opt/pandora/deploy/psql.sh}
ADMIN_EMAIL=${ADMIN_EMAIL:-}
ADMIN_PASS=${ADMIN_PASS:-}

. "$(dirname "$0")/lib/kit.sh"
kit_guard GUARD_E2E_DISPOSABLE

STAMP="$(date +%s)$RANDOM"
CLIENT_UA="clash.meta/1.18.0"
B=$(( RANDOM % 40 * 5 + 10 ))   # 本轮的 IP 段起点，每轮不同
IP_MON="198.51.100.$B"; IP_ENF="198.51.100.$((B + 1))"; IP_DENY="198.51.100.$((B + 2))"; IP_OK="198.51.100.$((B + 3))"
GS_ORIG=""; RULE_ID=""

# settings_body <GET 的响应> <python 语句，改 b>：拼 PUT 的请求体（去掉只读的 updated_at）
settings_body() {
  python3 - "$1" "$2" <<'PY'
import json, sys
b = json.loads(sys.argv[1]); b.pop("updated_at", None)
exec(sys.argv[2])
print(json.dumps(b))
PY
}
put_settings() { req PUT "$ADM/v1/guard/settings" -H "$AH" -H "Idempotency-Key: gs-$1-${STAMP}" -d "$2"; }
cleanup() {
  local status=$?
  trap - EXIT
  kit_admin_login 2>/dev/null || true
  if [ -n "$RULE_ID" ]; then
    req DELETE "$ADM/v1/guard/rules/$RULE_ID" -H "$AH" -H "Idempotency-Key: gr-clean-${STAMP}" -d '{"reason":"guard e2e 收尾"}'
  fi
  if [ -n "$GS_ORIG" ]; then
    put_settings restore "$(settings_body "$GS_ORIG" 'b["reason"]="guard e2e 收尾恢复"')"
    [ "$HTTP" = 200 ] || { echo "  [恢复失败] 风控设置 HTTP $HTTP：服务器上可用 pandora admin guard-reset 回到监控模式" >&2; status=1; }
  fi
  exit "$status"
}
trap cleanup EXIT

# pull <ip>：以客户端身份拉一次订阅；打印状态码
pull() { curl -sS -o /dev/null -w '%{http_code}' "$PUB$LINK_PATH" -H "User-Agent: $CLIENT_UA" -H "X-Real-IP: $1"; }
# wait_event <verdict> <ip> <reason>：事件每 10 秒落库一次，最多等 30 秒
wait_event() {
  local i
  for i in $(seq 1 15); do
    req GET "$ADM/v1/guard/events?scope=subscription&verdict=$1&limit=200" -H "$AH"
    [ "$(jx "any(e['ip']=='$2' and e['reason']=='$3' for e in d['events'])")" = True ] && return 0
    sleep 2
  done
  return 1
}

#-------------------------------------------------------------------------------
sec "0. 夹具：一份订阅与它的链接"

kit_admin_login && ok "后台已登录" || { bad "后台登录失败" ""; kit_finish; exit 1; }
kit_serving_pool "gd-${STAMP}" 22401 && ok "线路（池、服务器、可服务节点）" || { bad "建线路失败" ""; kit_finish; exit 1; }
req POST "$ADM/v1/plans" -H "$AH" -H "Idempotency-Key: gd-plan-${STAMP}" \
  -d "{\"kind\":\"subscription\",\"name\":\"GD 月付 ${STAMP}\",\"visibility\":\"public\",\"traffic_bytes\":107374182400,\"max_devices\":3,
       \"pool_ids\":[\"${POOL_ID}\"],\"prices\":[{\"billing_interval\":\"month\",\"interval_count\":1,\"unit_amount\":990}],\"publish\":true}"
PLAN_ID=$(jb "['plan']['id']")
[ -n "$PLAN_ID" ] && ok "订阅套餐已上架" || { bad "建套餐失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
PRICE_ID=$(curl -sS "$PUB/v1/plans" | python3 -c "
import sys,json
for p in json.load(sys.stdin).get('plans',[]):
    if p['id']=='$PLAN_ID': print(p['prices'][0]['id'])" 2>/dev/null)
UE="gde2e_${STAMP}@example.test"; UP="Guard!E2e2026x"
UID_=$(kit_register "$UE" "$UP")
UTOK=$(kit_login "$PUB" "$UE" "$UP")
[ -n "$UID_" ] && [ -n "$UTOK" ] && ok "用户已注册并登录" || { bad "注册或登录失败" ""; kit_finish; exit 1; }
UAH="Authorization: Bearer $UTOK"
req POST "$ADM/v1/users/$UID_/balance" -H "$AH" -H "Idempotency-Key: gd-bal-${STAMP}" -d '{"amount":990,"reason":"guard e2e 充值"}'
req POST "$PUB/v1/orders" -H "$UAH" -H "Idempotency-Key: gd-order-${STAMP}" \
  -d "{\"plan_id\":\"$PLAN_ID\",\"price_id\":\"$PRICE_ID\",\"use_balance\":990}"
[ "$HTTP" = 201 ] && [ "$(jb "['payable_amount']")" = 0 ] && ok "余额买下一份套餐" || { bad "买套餐失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req GET "$PUB/v1/me/subscription-links" -H "$UAH"
LINK=$(jb "['links'][0]['url']")
LINK_PATH=$(python3 -c 'import sys,urllib.parse as u;print(u.urlsplit(sys.argv[1]).path)' "$LINK" 2>/dev/null)
[ -n "$LINK_PATH" ] && [ "$(pull "$IP_OK")" = 200 ] && ok "拿到订阅链接，能拉取" || { bad "订阅链接不可用" "$BODY"; kit_finish; exit 1; }

#-------------------------------------------------------------------------------
sec "1. 风控设置读写"

req GET "$ADM/v1/guard/settings" -H "$AH"
[ "$HTTP" = 200 ] && GS_ORIG=$BODY && ok "读到设置原值（模式 $(jb "['mode']")，退出时恢复）" || { bad "读设置失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
put_settings bad "$(settings_body "$GS_ORIG" 'b.update(mode="block", sub_ip_per_minute=-1)')"
[ "$HTTP" = 422 ] && [ "$(jx "sorted(d['error']['fields'])")" = "['mode', 'sub_ip_per_minute']" ] \
  && ok "非法模式与负的阈值：422，两个字段都指出" || bad "非法设置没被拒" "HTTP $HTTP $BODY"
req PUT "$ADM/v1/guard/settings" -H "$AH" -d "$(settings_body "$GS_ORIG" 'b["reason"]="x"')"
[ "$HTTP" = 400 ] && ok "不带幂等键：400" || bad "不带幂等键也能写" "HTTP $HTTP"
A0=$(db "SELECT count(*) FROM audit_events WHERE action = 'guard.settings.save'")
put_settings mon "$(settings_body "$GS_ORIG" 'b.update(mode="monitor", sub_ip_per_minute=2, reason="guard e2e 监控")')"
[ "$HTTP" = 200 ] && [ "$(jx "(d['mode'], d['sub_ip_per_minute'])")" = "('monitor', 2)" ] && ok "写入：监控模式、订阅每 IP 每分钟 2 次" || { bad "写设置失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
req GET "$ADM/v1/guard/settings" -H "$AH"
[ "$(jx "(d['mode'], d['sub_ip_per_minute'])")" = "('monitor', 2)" ] && ok "再读一遍是新值" || bad "读回的不是新值" "$BODY"
[ "$(db "SELECT count(*) FROM audit_events WHERE action = 'guard.settings.save'")" -gt "$A0" ] && ok "写了审计 guard.settings.save" || bad "保存设置没有审计" ""

#-------------------------------------------------------------------------------
sec "2. 订阅拉取按来源 IP 限流"

CODES=""; for i in 1 2 3 4 5; do CODES="$CODES$(pull "$IP_MON") "; done
[ "$CODES" = "200 200 200 200 200 " ] && ok "监控模式：同一 IP 连拉 5 次都是 200（只记录不拦）" || bad "监控模式拦了人" "$CODES"
wait_event would_block "$IP_MON" rate_ip && ok "记下 would_block / rate_ip 事件" || bad "监控模式没记事件" "$BODY"

put_settings enf "$(settings_body "$GS_ORIG" 'b.update(mode="enforce", sub_ip_per_minute=2, reason="guard e2e 拦截")')"
[ "$HTTP" = 200 ] && [ "$(jb "['mode']")" = enforce ] && ok "切到拦截模式" || { bad "切拦截模式失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
CODES=""; for i in 1 2 3 4; do CODES="$CODES$(pull "$IP_ENF") "; done
[ "$CODES" = "200 200 404 404 " ] && ok "拦截模式：前 2 次 200，超限回伪装 404" || bad "拦截模式限流结果不对" "$CODES"
[ "$(pull "$IP_OK")" = 200 ] && ok "别的 IP 不受影响" || bad "别的 IP 也被拦了" ""
wait_event blocked "$IP_ENF" rate_ip && ok "记下 blocked / rate_ip 事件" || bad "拦截没记事件" "$BODY"
req GET "$ADM/v1/guard/overview?hours=1" -H "$AH"
[ "$(jx "d['mode']=='enforce' and d['scope']['subscription']['totals']['blocked']>=2 and d['scope']['subscription']['totals']['would_block']>=1 and d['scope']['subscription']['reasons'].get('rate_ip',0)>=3")" = True ] \
  && ok "总览：拦截模式，订阅 blocked ≥ 2、would_block ≥ 1、rate_ip ≥ 3" || bad "总览计数不对" "$BODY"

#-------------------------------------------------------------------------------
sec "3. 配置模拟"

req POST "$ADM/v1/guard/simulate" -H "$AH" -d "$(settings_body "$GS_ORIG" 'b.update(mode="enforce", sub_ip_per_minute=1, days=1); b.pop("reason", None)')"
[ "$HTTP" = 200 ] && [ "$(jx "d['days']==1 and d['rows']>=8 and d['would_block']>=1 and any(x['reason']=='rate_ip' and x['count']>=1 for x in d['by_reason'])")" = True ] \
  && ok "每 IP 每分钟 1 次重放近 1 天：rows $(jb "['rows']")、would_block $(jb "['would_block']")，按 rate_ip 归因" || bad "模拟结果不对" "HTTP $HTTP $BODY"
req POST "$ADM/v1/guard/simulate" -H "$AH" -d "$(settings_body "$GS_ORIG" 'b.update(days=15)')"
[ "$HTTP" = 422 ] && ok "模拟 15 天：422" || bad "模拟天数越界没被拒" "HTTP $HTTP $BODY"
req GET "$ADM/v1/guard/settings" -H "$AH"
[ "$(jb "['sub_ip_per_minute']")" = 2 ] && ok "模拟不改设置" || bad "模拟改了设置" "$BODY"

#-------------------------------------------------------------------------------
sec "4. 名单增删"

add_rule() { req POST "$ADM/v1/guard/rules" -H "$AH" -H "Idempotency-Key: gr-$1-${STAMP}" "${@:3}" -d "$2"; }
add_rule self "{\"kind\":\"ip\",\"action\":\"deny\",\"scope\":\"subscription\",\"values\":[\"$IP_DENY\"]}" -H "X-Real-IP: $IP_DENY"
[ "$HTTP" = 422 ] && ok "拦自己当前的来源：422（$(jx "d['error']['fields']['values']")）" || bad "能把自己拦在外面" "HTTP $HTTP $BODY"
add_rule wide '{"kind":"ip","action":"deny","scope":"subscription","values":["10.0.0.0/8"]}'
[ "$HTTP" = 422 ] && ok "比 /16 宽的网段：422" || bad "太宽的网段没被拒" "HTTP $HTTP $BODY"
add_rule add "{\"kind\":\"ip\",\"action\":\"deny\",\"scope\":\"subscription\",\"note\":\"guard e2e\",\"reason\":\"e2e\",\"values\":[\"$IP_DENY\",\"not-an-ip\"]}"
[ "$HTTP" = 200 ] || [ "$HTTP" = 201 ] && [ "$(jx "(d['added'], d['existing'], d['invalid'])")" = "(1, 0, ['not-an-ip'])" ] \
  && ok "加 IP 拦截：新增 1、认不出的 1 条原样退回" || bad "加名单结果不对" "HTTP $HTTP $BODY"
add_rule again "{\"kind\":\"ip\",\"action\":\"deny\",\"scope\":\"subscription\",\"values\":[\"$IP_DENY\"]}"
[ "$(jx "(d['added'], d['existing'])")" = "(0, 1)" ] && ok "同一条再加：已存在 1" || bad "重复加名单结果不对" "HTTP $HTTP $BODY"
req GET "$ADM/v1/guard/rules?kind=ip&q=$IP_DENY" -H "$AH"
RULE_ID=$(jx "[r['id'] for r in d['rules'] if r['value']=='$IP_DENY'][0]")
[ -n "$RULE_ID" ] && [ "$(jx "[(r['action'],r['scope'],r['source'],r['note']) for r in d['rules'] if r['value']=='$IP_DENY']")" = "[('deny', 'subscription', 'manual', 'guard e2e')]" ] \
  && ok "名单列表里有它（deny、订阅、手工、备注）" || bad "名单列表不对" "$BODY"
[ "$(pull "$IP_DENY")" = 404 ] && ok "名单里的 IP 拉取：伪装 404" || bad "名单里的 IP 还能拉" ""
[ "$(pull "$IP_OK")" = 200 ] && ok "别的 IP 照常 200" || bad "别的 IP 被拦" ""
wait_event blocked "$IP_DENY" ip_deny && ok "记下 blocked / ip_deny 事件" || bad "名单拦截没记事件" "$BODY"
req DELETE "$ADM/v1/guard/rules/$RULE_ID" -H "$AH" -H "Idempotency-Key: gr-del-${STAMP}" -d '{"reason":"guard e2e 删除"}'
[ "$HTTP" = 204 ] && ok "删名单：204" || bad "删名单失败" "HTTP $HTTP $BODY"
DELETED=$RULE_ID; RULE_ID=""
req DELETE "$ADM/v1/guard/rules/$DELETED" -H "$AH" -H "Idempotency-Key: gr-del2-${STAMP}" -d '{}'
[ "$HTTP" = 404 ] && ok "再删一次：404" || bad "重复删名单没回 404" "HTTP $HTTP"
[ "$(pull "$IP_DENY")" = 200 ] && ok "删掉后这个 IP 又能拉" || bad "删掉后仍被拦" ""
A=$(db "SELECT string_agg(DISTINCT action, ',' ORDER BY action) FROM audit_events WHERE action IN ('guard.rule.add','guard.rule.delete') AND occurred_at > now() - interval '10 minutes'")
[ "$A" = "guard.rule.add,guard.rule.delete" ] && ok "加、删名单都写了审计" || bad "名单审计不全" "$A"

#-------------------------------------------------------------------------------
sec "5. 判定复核"

req POST "$ADM/v1/guard/verdicts/$UID_/review" -H "$AH" -H "Idempotency-Key: gv-none-${STAMP}" -d '{"review":"confirmed"}'
[ "$HTTP" = 404 ] && ok "没有判定的账号复核：404" || bad "没有判定也能复核" "HTTP $HTTP $BODY"
# 行为作业 10 分钟一趟、要多天的拉取数据才判得出，这里直接种一条判定
db "INSERT INTO guard_verdicts (user_id, verdict, score, rules) VALUES ('$UID_', 'watch', 40, 1)" >/dev/null
req GET "$ADM/v1/guard/verdicts?verdict=watch&pending=1&limit=200" -H "$AH"
[ "$(jx "[(v['email'],v['score'],v['review']) for v in d['verdicts'] if v['user_id']=='$UID_']")" = "[('$UE', 40, '')]" ] \
  && ok "待处理的观察列表里有这个账号" || bad "判定列表里没有它" "$BODY"
req POST "$ADM/v1/guard/verdicts/$UID_/review" -H "$AH" -H "Idempotency-Key: gv-bad-${STAMP}" -d '{"review":"maybe"}'
[ "$HTTP" = 422 ] && ok "非法复核值：422" || bad "非法复核值没被拒" "HTTP $HTTP $BODY"
req POST "$ADM/v1/guard/verdicts/$UID_/review" -H "$AH" -H "Idempotency-Key: gv-fp-${STAMP}" -d '{"review":"false_positive"}'
[ "$HTTP" = 204 ] && ok "标为误报：204" || bad "标误报失败" "HTTP $HTTP $BODY"
req GET "$ADM/v1/guard/verdicts?verdict=watch&pending=1&limit=200" -H "$AH"
[ "$(jx "any(v['user_id']=='$UID_' for v in d['verdicts'])")" = False ] && ok "误报不再出现在待处理里" || bad "误报仍在待处理" "$BODY"
req GET "$ADM/v1/guard/verdicts?verdict=watch&limit=200" -H "$AH"
[ "$(jx "[(v['review'], v['reviewed_until'] is not None) for v in d['verdicts'] if v['user_id']=='$UID_']")" = "[('false_positive', True)]" ] \
  && ok "全部列表里带误报标记与有效期" || bad "复核标记没落下" "$BODY"
req POST "$ADM/v1/guard/verdicts/$UID_/review" -H "$AH" -H "Idempotency-Key: gv-clr-${STAMP}" -d '{"review":""}'
req GET "$ADM/v1/guard/verdicts?verdict=watch&pending=1&limit=200" -H "$AH"
[ "$(jx "[v['review'] for v in d['verdicts'] if v['user_id']=='$UID_']")" = "['']" ] && ok "清除标记后回到待处理" || bad "清除标记不对" "$BODY"
[ "$(db "SELECT count(*) FROM audit_events WHERE action = 'guard.verdict.review' AND resource_id = '$UID_'")" = 2 ] \
  && ok "两次复核写了审计" || bad "复核审计条数不对" ""

#-------------------------------------------------------------------------------
sec "6. 立案、停用与恢复"

req POST "$ADM/v1/guard/cases" -H "$AH" -H "Idempotency-Key: gc-open-${STAMP}" -d "{\"user_id\":\"$UID_\",\"title\":\"e2e 案件\",\"note\":\"疑似分享\"}"
CASE_ID=$(jb "['id']")
[ "$HTTP" = 201 ] && [ "$(jx "(d['status'], d['revision'], d['email'])")" = "('open', 1, '$UE')" ] \
  && ok "立案：201，open、修订号 1" || { bad "立案失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
# 快照个数只在详情里给（列表与写接口的 snapshots 恒为 0）
req GET "$ADM/v1/guard/cases/$CASE_ID" -H "$AH"
[ "$(jx "(d['case']['snapshots'], len(d['snapshots']))")" = "(1, 1)" ] && ok "立案时存了首份快照" || bad "立案没有首份快照" "$BODY"
req POST "$ADM/v1/guard/cases" -H "$AH" -H "Idempotency-Key: gc-open2-${STAMP}" -d "{\"user_id\":\"$UID_\",\"title\":\"再立一次\"}"
[ "$HTTP" = 409 ] && ok "同一账号已有进行中的案件：409" || bad "能重复立案" "HTTP $HTTP $BODY"
req GET "$ADM/v1/guard/verdicts?verdict=watch&limit=200" -H "$AH"
[ "$(jx "[v['open_case'] for v in d['verdicts'] if v['user_id']=='$UID_']")" = "['$CASE_ID']" ] && ok "判定列表挂上了进行中的案件" || bad "判定列表没挂案件" "$BODY"
req POST "$ADM/v1/guard/cases/$CASE_ID/snapshots" -H "$AH" -H "Idempotency-Key: gc-snap-${STAMP}"
[ "$HTTP" = 201 ] && [ "$(jb "['intact']")" = True ] && ok "再存一份快照：201，完整" || bad "存快照失败" "HTTP $HTTP $BODY"
req GET "$ADM/v1/guard/cases/$CASE_ID" -H "$AH"
SNAPS=$(jx "' '.join(s['id'] for s in sorted(d['snapshots'], key=lambda s: s['taken_at']))")
read -r SA SB <<<"$SNAPS"
[ "$HTTP" = 200 ] && [ -n "$SB" ] && [ "$(jx "d['case']['snapshots']==2 and all(s['intact'] and len(s['sha256'])==64 for s in d['snapshots'])")" = True ] \
  && ok "案件详情：两份快照，都带 sha256 且完整" || bad "案件详情不对" "HTTP $HTTP $BODY"
req GET "$ADM/v1/guard/cases/$CASE_ID/diff?a=$SA&b=$SB" -H "$AH"
[ "$HTTP" = 200 ] && [ "$(jx "d['a']['id']=='$SA' and d['b']['id']=='$SB' and isinstance(d['changes'], list)")" = True ] \
  && ok "比较两份快照：200（$(jx "len(d['changes'])") 处变化）" || bad "比较快照失败" "HTTP $HTTP $BODY"

req POST "$ADM/v1/guard/cases/$CASE_ID/suspend" -H "$AH" -H "Idempotency-Key: gc-susp-${STAMP}" -d '{"reason":"guard e2e 停用"}'
[ "$HTTP" = 204 ] && ok "案件里停用账号：204" || bad "停用失败" "HTTP $HTTP $BODY"
[ "$(code "$PUB/v1/me" -H "$UAH")" = 401 ] && ok "停用后旧令牌 401" || bad "停用后旧令牌仍可用" ""
req POST "$PUB/v1/auth/login" -d "{\"email\":\"$UE\",\"password\":\"$UP\"}"
[ "$HTTP" = 403 ] && ok "停用后口令对：403（$(errmsg)）" || bad "停用后还能登录" "HTTP $HTTP $BODY"
req POST "$ADM/v1/guard/cases/$CASE_ID/restore" -H "$AH" -H "Idempotency-Key: gc-rest-${STAMP}"
[ "$HTTP" = 204 ] && ok "案件里恢复账号：204" || bad "恢复失败" "HTTP $HTTP $BODY"
[ -n "$(kit_login "$PUB" "$UE" "$UP")" ] && ok "恢复后能登录" || bad "恢复后登不上" ""

req PATCH "$ADM/v1/guard/cases/$CASE_ID" -H "$AH" -H "Idempotency-Key: gc-close-${STAMP}" -d '{"revision":1,"status":"closed","note":"已处理"}'
[ "$HTTP" = 200 ] && [ "$(jx "(d['status'], d['revision'], d['closed_at'] is not None)")" = "('closed', 2, True)" ] \
  && ok "关案：closed、修订号 2、有关闭时间" || bad "关案失败" "HTTP $HTTP $BODY"
req PATCH "$ADM/v1/guard/cases/$CASE_ID" -H "$AH" -H "Idempotency-Key: gc-stale-${STAMP}" -d '{"revision":1,"status":"open"}'
[ "$HTTP" = 409 ] && ok "旧修订号再改：409" || bad "旧修订号能改" "HTTP $HTTP $BODY"
req GET "$ADM/v1/guard/cases?limit=200" -H "$AH"
[ "$(jx "[c['status'] for c in d['cases'] if c['id']=='$CASE_ID']")" = "['closed']" ] && ok "案件列表里是 closed" || bad "案件列表不对" "$BODY"
A=$(db "SELECT string_agg(action, ',' ORDER BY action) FROM audit_events WHERE resource_id = '$CASE_ID'")
[ "$A" = "guard.case.open,guard.case.restore,guard.case.snapshot,guard.case.suspend,guard.case.update" ] \
  && ok "立案、快照、停用、恢复、关案都写了审计" || bad "案件审计不全" "$A"

kit_finish
