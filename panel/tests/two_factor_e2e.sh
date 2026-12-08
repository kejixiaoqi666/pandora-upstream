#!/usr/bin/env bash
# 两步验证端到端（identity 的开关与校验、auth 的登录第二步；module-identity-credentials.md「两步验证」）：
#   1. 用户端：setup 拿密钥 → 错码拒、对码开启，回 10 个恢复码；开启时吊销本人其余会话、保留当前会话；
#   2. 开启后口令登录只回待验证凭证、不发令牌；第二步错码拒，同一时间片的码用第二次拒，新码换到令牌；
#      别的登录域（后台）不认用户端的凭证；
#   3. 恢复码登录一次成功（剩 9 个、写审计），同一个恢复码第二次被拒；
#   4. 关闭要口令和动态码：口令错拒，对了关掉，之后口令登录直接发令牌；
#   5. 后台重置用户的两步验证；
#   6. 后台管理员自己走一遍：开启吊销其余后台会话 → 第二步登录 → 恢复码一次 → 关闭（退出时兜底关闭）。
#
# 动态码用 python3 标准库现算（RFC 6238：SHA1、30 秒、6 位，与面板同参数），不依赖 oathtool / pyotp。
# 面板对每个账号的动态码按时间片只认一次（前后各容一片），连续要新码时脚本会等下一个时间片，整个脚本约 2–3 分钟。
#
# 会建用户、留审计，只许在一次性库上跑：TWO_FACTOR_E2E_DISPOSABLE=YES_DELETE_FIXTURES，库名带独立的 test / e2e 段。
# 后台那一节会给 ADMIN_EMAIL 这个共用管理员开两步验证，退出时一定关掉；CI 里排在 e2e job 最后。
set -uo pipefail

PUB=${PUB:-http://127.0.0.1:9000}
ADM=${ADM:-http://127.0.0.1:9001}
PSQL=${PSQL:-/opt/pandora/deploy/psql.sh}
ADMIN_EMAIL=${ADMIN_EMAIL:-}
ADMIN_PASS=${ADMIN_PASS:-}

. "$(dirname "$0")/lib/kit.sh"
kit_guard TWO_FACTOR_E2E_DISPOSABLE

RUN="$(date +%s)_$RANDOM"

# totp <base32 密钥> <时间片号>：算这一片的 6 位动态码
totp() {
  python3 - "$1" "$2" <<'PY'
import base64, hashlib, hmac, struct, sys
s = sys.argv[1].strip().replace(' ', '').upper()
key = base64.b32decode(s + '=' * (-len(s) % 8))
h = hmac.new(key, struct.pack('>Q', int(sys.argv[2])), hashlib.sha1).digest()
o = h[-1] & 0x0f
print('%06d' % ((struct.unpack('>I', h[o:o + 4])[0] & 0x7fffffff) % 1000000))
PY
}
# fresh_code <密钥> <记录上次用到的时间片的变量名>：取一个比上次用过的更新、面板此刻认的时间片的码，放进 $C。
# 面板认 当前片 ±1；要的片超过「当前 + 1」就等时间走过去。用到的片号写回变量。
# 不能放在 $(…) 里调（子 shell 里写回的片号会丢）。
C=""
fresh_code() {
  local secret=$1 var=$2 last cur step
  last=${!var:-0}
  cur=$(( $(date +%s) / 30 ))
  step=$(( last + 1 > cur ? last + 1 : cur ))
  while [ "$step" -gt $(( $(date +%s) / 30 + 1 )) ]; do sleep 1; done
  printf -v "$var" '%s' "$step"
  C=$(totp "$secret" "$step")
}
# login_raw <base> <email> <password>：登录，正文进 $BODY、状态码进 $HTTP
login_raw() { req POST "$1/v1/auth/login" -d "{\"email\":\"$2\",\"password\":\"$3\"}"; }
# second <base> <challenge> <code>：登录第二步
second() { req POST "$1/v1/auth/login/second-factor" -d "{\"challenge\":\"$2\",\"code\":\"$3\"}"; }
tf_status() { req GET "$1/v1/me/two-factor" -H "Authorization: Bearer $2"; }
# check_totp_impl：先拿 RFC 6238 附录 B 的 SHA1 向量核一遍本脚本的算法（T=59 → 287082）
[ "$(totp GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ 1)" = 287082 ] && ok "脚本内的 TOTP 实现与 RFC 6238 测试向量一致" \
  || { bad "TOTP 实现与 RFC 6238 向量不一致" ""; kit_finish; exit 1; }

#-------------------------------------------------------------------------------
sec "1. 用户端：开启两步验证"

UE="tfe2e_${RUN}@example.com"; UP="TwoF!E2e2026x"
UID_=$(kit_register "$UE" "$UP")
[ -n "$UID_" ] && ok "用户已注册" || { bad "注册失败" ""; kit_finish; exit 1; }
OTHER=$(kit_login "$PUB" "$UE" "$UP")
KEEP=$(kit_login "$PUB" "$UE" "$UP")
[ -n "$OTHER" ] && [ -n "$KEEP" ] && ok "同一账号先登了两个会话" || { bad "登录失败" ""; kit_finish; exit 1; }

tf_status "$PUB" "$KEEP"
[ "$HTTP" = 200 ] && [ "$(jb "['enabled']")" = False ] && ok "开启前 GET /v1/me/two-factor：enabled=false" || bad "开启前状态不对" "HTTP $HTTP $BODY"

req POST "$PUB/v1/me/two-factor/enable" -H "Authorization: Bearer $KEEP" -d '{"code":"123456"}'
[ "$HTTP" = 409 ] && ok "没生成密钥就开启：409（$(errmsg)）" || bad "没生成密钥就开启没被拒" "HTTP $HTTP $BODY"

req POST "$PUB/v1/me/two-factor/setup" -H "Authorization: Bearer $KEEP"
USEC=$(jb "['secret']")
URL=$(jb "['otpauth_url']")
[ "$HTTP" = 200 ] && [ -n "$USEC" ] && [[ "$URL" == otpauth://totp/* ]] && [[ "$URL" == *"secret=$USEC"* ]] \
  && ok "setup 回密钥与 otpauth 地址（含同一密钥）" || { bad "setup 失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
[[ "$(jb "['qr']")" == data:image/png\;base64,* ]] && ok "setup 带二维码 PNG" || bad "setup 没有二维码" "$(jb "['qr']" | head -c 60)"
[[ "$URL" == *"period=30"* || "$URL" != *"period="* ]] && [[ "$URL" == *"digits=6"* || "$URL" != *"digits="* ]] \
  && ok "otpauth 参数是 30 秒、6 位（与脚本算码同参数）" || bad "otpauth 参数不是 30 秒 6 位" "$URL"

req POST "$PUB/v1/me/two-factor/enable" -H "Authorization: Bearer $KEEP" -d '{"code":"000000"}'
[ "$HTTP" = 422 ] && ok "错码开启：422" || bad "错码开启没被拒" "HTTP $HTTP $BODY"

U_STEP=0
fresh_code "$USEC" U_STEP; ENABLE_CODE=$C
req POST "$PUB/v1/me/two-factor/enable" -H "Authorization: Bearer $KEEP" -d "{\"code\":\"$C\"}"
RC_COUNT=$(jb "['recovery_codes'].__len__()")
RC1=$(jb "['recovery_codes'][0]"); RC2=$(jb "['recovery_codes'][1]")
[ "$HTTP" = 200 ] && [ "$RC_COUNT" = 10 ] && ok "对码开启：200，回 10 个恢复码" || { bad "开启失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
[ "$(jb "['recovery_codes'].__len__() and len(set(d['recovery_codes']))")" = 10 ] \
  && ok "10 个恢复码互不相同" || bad "恢复码有重复" ""

C=$(code "$PUB/v1/me" -H "Authorization: Bearer $KEEP")
[ "$C" = 200 ] && ok "开启的那个会话保留" || bad "开启后当前会话失效" "HTTP $C"
C=$(code "$PUB/v1/me" -H "Authorization: Bearer $OTHER")
[ "$C" = 401 ] && ok "开启前登的另一个会话被吊销（/v1/me 401）" || bad "其余会话仍可用" "HTTP $C"
tf_status "$PUB" "$KEEP"
[ "$(jb "['enabled']")" = True ] && [ "$(jb "['recovery_codes']")" = 10 ] && [ "$(jb "['enabled_at']")" != None ] \
  && ok "状态：enabled=true、恢复码 10 个、有开启时间" || bad "开启后状态不对" "$BODY"
A=$(db "SELECT count(*) FROM audit_events WHERE action = 'user.two_factor_enabled' AND resource_id = '$UID_'")
[ "$A" = 1 ] && ok "写了审计 user.two_factor_enabled" || bad "开启没有审计" "count=$A"

#-------------------------------------------------------------------------------
sec "2. 开启后登录：第二步"

login_raw "$PUB" "$UE" "$UP"
CH=$(jb "['challenge']")
[ "$HTTP" = 200 ] && [ "$(jb "['two_factor_required']")" = True ] && [ -n "$CH" ] && ! printf '%s' "$BODY" | grep -q access_token \
  && ok "口令对：只回 two_factor_required + 凭证，不发令牌" || bad "开启后口令登录直接发了令牌或格式不对" "HTTP $HTTP $BODY"
[ "$(jb "['expires_in']")" = 300 ] && ok "凭证 5 分钟有效" || bad "凭证有效期不是 300 秒" "$(jb "['expires_in']")"

second "$ADM" "$CH" "$(totp "$USEC" $(( $(date +%s) / 30 )))"
[ "$HTTP" != 200 ] && ok "用户端凭证拿到后台第二步：HTTP $HTTP，不发令牌" || bad "后台认了用户端的凭证" "$BODY"
second "$PUB" "$CH" "000000"
[ "$HTTP" = 422 ] && ok "第二步错码：422" || bad "错码没被拒" "HTTP $HTTP $BODY"
second "$PUB" "$CH" "$ENABLE_CODE"
[ "$HTTP" = 422 ] && ok "开启时用过的那一片的码再用：422（同一时间片只认一次）" || bad "同一时间片的码被认了第二次" "HTTP $HTTP $BODY"
fresh_code "$USEC" U_STEP
second "$PUB" "$CH" "$C"
T2=$(jb "['access_token']")
[ "$HTTP" = 200 ] && [ -n "$T2" ] && ok "新时间片的码：200，发 access" || { bad "正确的第二步被拒" "HTTP $HTTP $BODY"; }
C2=$(code "$PUB/v1/me" -H "Authorization: Bearer $T2")
[ "$C2" = 200 ] && ok "第二步换来的令牌可用" || bad "第二步的令牌不可用" "HTTP $C2"
second "$PUB" "$CH" "$C"
[ "$HTTP" != 200 ] && ok "同一凭证用过后再交：HTTP $HTTP" || bad "凭证能用第二次" "$BODY"

#-------------------------------------------------------------------------------
sec "3. 恢复码"

login_raw "$PUB" "$UE" "$UP"; CH=$(jb "['challenge']")
second "$PUB" "$CH" "$RC1"
T3=$(jb "['access_token']")
[ "$HTTP" = 200 ] && [ -n "$T3" ] && ok "恢复码登录：200" || bad "恢复码登录失败" "HTTP $HTTP $BODY"
tf_status "$PUB" "$T3"
[ "$(jb "['recovery_codes']")" = 9 ] && ok "恢复码剩 9 个" || bad "恢复码个数不对" "$BODY"
A=$(db "SELECT count(*) FROM audit_events WHERE action = 'user.two_factor_recovery_used' AND resource_id = '$UID_'")
[ "$A" = 1 ] && ok "写了审计 user.two_factor_recovery_used" || bad "用恢复码没有审计" "count=$A"
login_raw "$PUB" "$UE" "$UP"; CH=$(jb "['challenge']")
second "$PUB" "$CH" "$RC1"
[ "$HTTP" = 422 ] && ok "同一个恢复码第二次：422" || bad "恢复码能用第二次" "HTTP $HTTP $BODY"
# 恢复码大写、带不带分隔符都认（与用户手抄的形式无关）
second "$PUB" "$CH" "$(printf '%s' "$RC2" | tr -d '-' | tr 'a-z' 'A-Z')"
[ "$HTTP" = 200 ] && ok "另一个恢复码去掉分隔、改大写照样认" || bad "恢复码格式宽容不对" "HTTP $HTTP $BODY"

#-------------------------------------------------------------------------------
sec "4. 关闭"

req POST "$PUB/v1/me/two-factor/disable" -H "Authorization: Bearer $T3" -d "{\"password\":\"wrong-pass-e2e\",\"code\":\"000000\"}"
[ "$HTTP" = 422 ] && [[ "$BODY" == *password* ]] && ok "口令错关不掉：422 password" || bad "口令错也能关" "HTTP $HTTP $BODY"
fresh_code "$USEC" U_STEP
req POST "$PUB/v1/me/two-factor/disable" -H "Authorization: Bearer $T3" -d "{\"password\":\"$UP\",\"code\":\"$C\"}"
[ "$HTTP" = 200 ] && ok "口令 + 动态码关闭：200" || bad "关闭失败" "HTTP $HTTP $BODY"
tf_status "$PUB" "$T3"
[ "$(jb "['enabled']")" = False ] && ok "关闭后 enabled=false" || bad "关闭后状态不对" "$BODY"
login_raw "$PUB" "$UE" "$UP"
[ "$HTTP" = 200 ] && [ -n "$(jb "['access_token']")" ] && ok "关闭后口令登录直接发令牌" || bad "关闭后仍要第二步" "$BODY"

#-------------------------------------------------------------------------------
sec "5. 后台重置用户的两步验证"

T5=$(jb "['access_token']")
req POST "$PUB/v1/me/two-factor/setup" -H "Authorization: Bearer $T5"; USEC=$(jb "['secret']")
U_STEP=0
fresh_code "$USEC" U_STEP
req POST "$PUB/v1/me/two-factor/enable" -H "Authorization: Bearer $T5" -d "{\"code\":\"$C\"}"
[ "$HTTP" = 200 ] && ok "重新开启" || bad "重新开启失败" "HTTP $HTTP $BODY"
kit_admin_login || { bad "后台登录失败" ""; kit_finish; exit 1; }
req POST "$ADM/v1/users/$UID_/two-factor/reset" -H "$AH" -d '{"reason":"two factor e2e"}'
[ "$HTTP" = 200 ] && ok "后台重置：200" || bad "后台重置失败" "HTTP $HTTP $BODY"
login_raw "$PUB" "$UE" "$UP"
[ "$HTTP" = 200 ] && [ -n "$(jb "['access_token']")" ] && ok "重置后口令登录直接发令牌" || bad "重置后仍要第二步" "$BODY"
A=$(db "SELECT count(*) FROM audit_events WHERE action = 'user.two_factor_reset' AND resource_id = '$UID_'")
[ "$A" = 1 ] && ok "写了审计 user.two_factor_reset" || bad "重置没有审计" "count=$A"

#-------------------------------------------------------------------------------
sec "6. 后台管理员自己"

ASEC=""; A_STEP=0; ADMIN_TF_ON=0; ATOK=""
# 退出时兜底：管理员的两步验证一定关掉，后面的脚本还要只凭口令登后台
admin_tf_off() {
  [ "$ADMIN_TF_ON" = 1 ] || return 0
  fresh_code "$ASEC" A_STEP
  python3 -c 'import json,os,sys; print(json.dumps({"password": os.environ["ADMIN_PASS"], "code": sys.argv[1]}))' "$C" |
    curl -sS -o /dev/null -w '%{http_code}' -X POST "$ADM/v1/me/two-factor/disable" -H "Authorization: Bearer $ATOK" \
      -H 'Content-Type: application/json' --data-binary @- | grep -q '^200$' && ADMIN_TF_ON=0
}
cleanup() {
  local status=$?
  trap - EXIT
  if [ "$ADMIN_TF_ON" = 1 ]; then
    admin_tf_off || true
    [ "$ADMIN_TF_ON" = 0 ] || { echo "  [恢复失败] 管理员两步验证没能关掉：服务器上用 pandora admin reset-2fa" >&2; status=1; }
  fi
  exit "$status"
}
trap cleanup EXIT

kit_admin_login; ADM_OTHER=${AH#Authorization: Bearer }
kit_admin_login; ATOK=${AH#Authorization: Bearer }
[ -n "$ADM_OTHER" ] && [ -n "$ATOK" ] && ok "管理员先登了两个后台会话" || { bad "后台登录失败" ""; kit_finish; exit 1; }
req POST "$ADM/v1/me/two-factor/setup" -H "$AH"; ASEC=$(jb "['secret']")
[ "$HTTP" = 200 ] && [ -n "$ASEC" ] && ok "后台 setup 拿到密钥" || { bad "后台 setup 失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
fresh_code "$ASEC" A_STEP
req POST "$ADM/v1/me/two-factor/enable" -H "$AH" -d "{\"code\":\"$C\"}"
ARC1=$(jb "['recovery_codes'][0]")
[ "$HTTP" = 200 ] && [ -n "$ARC1" ] && { ADMIN_TF_ON=1; ok "后台开启：200，有恢复码"; } || { bad "后台开启失败" "HTTP $HTTP $BODY"; kit_finish; exit 1; }
C=$(code "$ADM/v1/me" -H "$AH")
[ "$C" = 200 ] && ok "开启的后台会话保留" || bad "开启后当前后台会话失效" "HTTP $C"
C=$(code "$ADM/v1/me" -H "Authorization: Bearer $ADM_OTHER")
[ "$C" = 401 ] && ok "另一个后台会话被吊销" || bad "另一个后台会话仍可用" "HTTP $C"

# 口令只经环境变量交给 python 拼 JSON
admin_login_raw() {
  local out
  out=$(python3 -c 'import json,os; print(json.dumps({"email": os.environ["ADMIN_EMAIL"], "password": os.environ["ADMIN_PASS"]}))' |
    curl -sS -w '\n%{http_code}' -X POST "$ADM/v1/auth/login" -H 'Content-Type: application/json' --data-binary @-)
  HTTP=${out##*$'\n'}; BODY=${out%$'\n'*}
}
admin_login_raw; CH=$(jb "['challenge']")
[ "$HTTP" = 200 ] && [ "$(jb "['two_factor_required']")" = True ] && ! printf '%s' "$BODY" | grep -q access_token \
  && ok "后台口令登录只回待验证凭证" || bad "后台开启后口令直接发了令牌" "HTTP $HTTP $BODY"
fresh_code "$ASEC" A_STEP
second "$ADM" "$CH" "$C"
NT=$(jb "['access_token']")
[ "$HTTP" = 200 ] && [ -n "$NT" ] && ok "后台第二步动态码：200" || bad "后台第二步失败" "HTTP $HTTP $BODY"
[ "$(code "$ADM/v1/me" -H "Authorization: Bearer $NT")" = 200 ] && ok "后台第二步的令牌可用" || bad "后台第二步的令牌不可用" ""
[ "$(code "$PUB/v1/me" -H "Authorization: Bearer $NT")" = 401 ] && ok "后台第二步的令牌进不了用户端" || bad "后台令牌进了用户端" ""
admin_login_raw; CH=$(jb "['challenge']")
second "$ADM" "$CH" "$ARC1"
[ "$HTTP" = 200 ] && [ -n "$(jb "['access_token']")" ] && ok "后台恢复码登录：200" || bad "后台恢复码登录失败" "HTTP $HTTP $BODY"
admin_login_raw; CH=$(jb "['challenge']")
second "$ADM" "$CH" "$ARC1"
[ "$HTTP" = 422 ] && ok "后台同一个恢复码第二次：422" || bad "后台恢复码能用第二次" "HTTP $HTTP $BODY"
# 关闭：失败也由退出时的兜底再试一次
admin_tf_off
[ "$ADMIN_TF_ON" = 0 ] && ok "后台口令 + 动态码关闭" || bad "后台关闭失败" ""
admin_login_raw
[ "$HTTP" = 200 ] && [ -n "$(jb "['access_token']")" ] && ok "关闭后后台口令登录直接发令牌" || bad "关闭后后台仍要第二步" "HTTP $HTTP"

kit_finish
