#!/usr/bin/env bash
# 造数工具 perfseed 冒烟：小规模走一遍 infra → nodesim 接入 → activate → users，核对造出来的数。
#
# 为什么要有：perfseed 经后台 API 建数据、再用属主角色直接写库，接口或表结构一改它就悄悄坏掉，
# 只有到性能闸门的测试机上才发现（11-12 体检：activate 还调已删的 POST /v1/plans/complete，回 405）。
#
# 步骤：
#   0  一次性库与环境变量守卫，编 perfseed（或用 PERFSEED 给的）
#   1  perfseed infra：建用户组、权限组、服务器与节点，签接入令牌
#   2  nodesim 用令牌接入，等全部 enrolled + connected
#   3  perfseed activate：节点上线、建并发布两个套餐
#   4  perfseed users：属主角色直写用户、订阅、订单与按天用量
#   5  SQL 核对：服务器 ready、节点 active、套餐已发布、用户与订阅数、users.csv 行数
#   6  再跑一遍三步，确认可续跑（已做过的跳过、不重复建）
#
# 环境变量：ADM、PSQL、ADMIN_EMAIL、ADMIN_PASS（同 auth_e2e.sh）；PERFSEED_E2E_DISPOSABLE=YES_DELETE_FIXTURES；
#   NODESIM（必填）；PANDORA_DATABASE_MIGRATION_URL（属主 DSN，users 用）、PANDORA_SECRETS_MASTER_KEY、
#   PANDORA_REDIS_URL（与 serve 同一份，users 用来派生订阅令牌、推进名单纪元）；
#   可选 PERFSEED（已编好的二进制，缺省在 panel 下现编）、SEED_SERVERS(3)、SEED_USERS(40)、SEED_DAYS(3)。
# 只许在库名含独立 test/e2e 段的一次性库上跑。
set -uo pipefail

ADM=${ADM:-http://127.0.0.1:9001}
PSQL=${PSQL:-/opt/pandora/deploy/psql.sh}
ADMIN_EMAIL=${ADMIN_EMAIL:-}
ADMIN_PASS=${ADMIN_PASS:-}
SEED_SERVERS=${SEED_SERVERS:-3}
SEED_USERS=${SEED_USERS:-40}
SEED_DAYS=${SEED_DAYS:-3}

pass=0
fail=0
SIM_PID=

ok()  { echo "  [ OK ] $1"; pass=$((pass + 1)); }
bad() { echo "  [FAIL] $1"; echo "         $2"; fail=$((fail + 1)); }
sec() { echo; echo "=== $1 ==="; }
fatal() { echo "[FATAL] $1" >&2; [ -z "${2:-}" ] || echo "         $2" >&2; exit 1; }
db() { "$PSQL" -X -v ON_ERROR_STOP=1 -qAtc "$1" | tr -d '[:space:]'; }
kv() { sed -n "s/^$2=//p" "$1" | head -n1; }

cleanup() {
  if [[ -n "${SIM_PID:-}" ]] && kill -0 "$SIM_PID" 2>/dev/null; then
    kill -TERM "$SIM_PID" 2>/dev/null || true
    wait "$SIM_PID" 2>/dev/null || true
  fi
  rm -rf "${TMP:-}"
}

#-------------------------------------------------------------------------------
sec "0. 守卫"

[ "${PERFSEED_E2E_DISPOSABLE:-}" = YES_DELETE_FIXTURES ] \
  || fatal "PERFSEED_E2E_DISPOSABLE=YES_DELETE_FIXTURES is required"
[ -n "$ADMIN_EMAIL" ] && [ -n "$ADMIN_PASS" ] || fatal "ADMIN_EMAIL / ADMIN_PASS must be explicit"
[ -n "${NODESIM:-}" ] && [ -x "$NODESIM" ] || fatal "NODESIM must point to an executable nodesim binary"
[ -n "${PANDORA_DATABASE_MIGRATION_URL:-}" ] && [ -n "${PANDORA_SECRETS_MASTER_KEY:-}" ] && [ -n "${PANDORA_REDIS_URL:-}" ] \
  || fatal "PANDORA_DATABASE_MIGRATION_URL / PANDORA_SECRETS_MASTER_KEY / PANDORA_REDIS_URL must be set (same as serve)"

DB_NAME=$(db 'SELECT current_database()')
[[ "$DB_NAME" =~ (^|[-_])(test|e2e)([-_]|$) ]] \
  || fatal "database name must contain a standalone test/e2e segment" "$DB_NAME"
# perfseed users 要求库里还没有订单（只给空面板造数）
[ "$(db 'SELECT count(*) FROM orders')" = 0 ] || fatal "perfseed 只在没有订单的空库上跑；本脚本要排在会下单的脚本前面"

TMP=$(mktemp -d)
trap cleanup EXIT
OUT="$TMP/data"
mkdir -p -m 700 "$OUT" "$TMP/state"

# 口令与机密只进 0600 文件，不进命令行
(umask 077
 printf '%s\n' "$ADMIN_PASS" > "$TMP/admin.pass"
 head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$TMP/user.pass"
 printf 'PANDORA_DATABASE_MIGRATION_URL=%s\n' "$PANDORA_DATABASE_MIGRATION_URL" > "$TMP/deploy.env"
 printf 'PANDORA_SECRETS_MASTER_KEY=%s\nPANDORA_REDIS_URL=%s\n' "$PANDORA_SECRETS_MASTER_KEY" "$PANDORA_REDIS_URL" > "$TMP/secrets.env")

if [ -z "${PERFSEED:-}" ]; then
  PERFSEED="$TMP/perfseed"
  (cd "$(dirname "$0")/.." && go build -mod=readonly -o "$PERFSEED" ./tools/perfseed) || fatal "编 perfseed 失败"
fi
[ -x "$PERFSEED" ] || fatal "PERFSEED 不可执行" "$PERFSEED"
ok "守卫通过（库 $DB_NAME），perfseed 就绪"

seed_infra() {
  "$PERFSEED" infra --admin-url "$ADM" --admin-email "$ADMIN_EMAIL" --admin-password-file "$TMP/admin.pass" \
    --out-dir "$OUT" --servers "$SEED_SERVERS"
}
seed_activate() {
  "$PERFSEED" activate --admin-url "$ADM" --admin-email "$ADMIN_EMAIL" --admin-password-file "$TMP/admin.pass" --out-dir "$OUT"
}
seed_users() {
  "$PERFSEED" users --dsn-file "$TMP/deploy.env" --secrets-env "$TMP/secrets.env" --out-dir "$OUT" \
    --user-password-file "$TMP/user.pass" --users "$SEED_USERS" --history-days "$SEED_DAYS" --expired-percent 10 --seed 1
}

#-------------------------------------------------------------------------------
sec "1. perfseed infra"
if seed_infra > "$TMP/infra.log" 2>&1; then ok "infra：$SEED_SERVERS 台服务器与节点、接入令牌"
else cat "$TMP/infra.log"; fatal "perfseed infra 失败"; fi

#-------------------------------------------------------------------------------
sec "2. nodesim 接入"
PANEL=$(kv "$OUT/nodesim.env" PANEL)
CA=$(kv "$OUT/nodesim.env" CA_SHA256)
[ -n "$PANEL" ] && [ -n "$CA" ] || fatal "nodesim.env 缺 PANEL 或 CA_SHA256"
"$NODESIM" --panel "$PANEL" --ca-sha256 "$CA" --tokens-file "$OUT/tokens" \
  --state-dir "$TMP/state" --status-file "$TMP/status.json" --report-interval 5s \
  --enroll-concurrency 1 --log-level warn > "$TMP/nodesim.log" 2>&1 &
SIM_PID=$!
connected=0
for _ in $(seq 1 90); do
  connected=$(python3 -I -c '
import json, sys
try:
    d = json.load(open(sys.argv[1]))
except Exception:
    print(0); sys.exit()
print(sum(1 for s in d.get("servers", {}).values() if s.get("enrolled") and s.get("connected")))
' "$TMP/status.json")
  [ "$connected" = "$SEED_SERVERS" ] && break
  sleep 1
done
if [ "$connected" = "$SEED_SERVERS" ]; then ok "nodesim：$SEED_SERVERS 台 enrolled + connected"
else tail -n 30 "$TMP/nodesim.log"; fatal "nodesim 只接上 $connected / $SEED_SERVERS 台"; fi

#-------------------------------------------------------------------------------
sec "3. perfseed activate"
if seed_activate > "$TMP/activate.log" 2>&1; then ok "activate：节点上线、套餐建好并发布"
else cat "$TMP/activate.log"; fatal "perfseed activate 失败"; fi

#-------------------------------------------------------------------------------
sec "4. perfseed users"
if seed_users > "$TMP/users.log" 2>&1; then ok "users：$(tail -n 1 "$TMP/users.log")"
else cat "$TMP/users.log"; fatal "perfseed users 失败"; fi

#-------------------------------------------------------------------------------
sec "5. 核对造出来的数"
n=$(db "SELECT count(*) FROM servers WHERE status = 'ready'")
[ "$n" -ge "$SEED_SERVERS" ] && ok "服务器 ready：$n" || bad "服务器 ready 数不对" "得到 $n，期望 ≥ $SEED_SERVERS"
n=$(db "SELECT count(*) FROM nodes WHERE serving_status = 'active'")
[ "$n" -ge "$SEED_SERVERS" ] && ok "节点 active：$n" || bad "节点 active 数不对" "得到 $n，期望 ≥ $SEED_SERVERS"
n=$(python3 -I -c 'import json,sys; print(len(json.load(open(sys.argv[1]))["plans"]))' "$OUT/catalog.json")
m=$(db "SELECT count(DISTINCT p.id) FROM plans p JOIN plan_versions v ON v.plan_id = p.id WHERE v.status = 'published'")
[ "$n" = 2 ] && [ "$m" -ge 2 ] && ok "套餐：catalog.json $n 个，库里已发布 $m 个" || bad "套餐数不对" "catalog=$n published=$m"
n=$(db "SELECT count(*) FROM subscriptions")
[ "$n" = "$SEED_USERS" ] && ok "订阅：$n" || bad "订阅数不对" "得到 $n，期望 $SEED_USERS"
n=$(db "SELECT count(*) FROM subscriptions WHERE status = 'expired'")
[ "$n" -ge 1 ] && ok "已过期订阅：$n" || bad "没有已过期的订阅（--expired-percent 10）" "$n"
n=$(( $(wc -l < "$OUT/users.csv") - 1 ))
[ "$n" = "$SEED_USERS" ] && ok "users.csv：$n 行" || bad "users.csv 行数不对" "得到 $n"

#-------------------------------------------------------------------------------
sec "6. 可续跑"
servers_before=$(db "SELECT count(*) FROM servers")
plans_before=$(db "SELECT count(*) FROM plans")
if seed_infra > "$TMP/infra2.log" 2>&1 && seed_activate > "$TMP/activate2.log" 2>&1; then
  [ "$(db 'SELECT count(*) FROM servers')" = "$servers_before" ] && [ "$(db 'SELECT count(*) FROM plans')" = "$plans_before" ] \
    && ok "再跑 infra / activate 跳过已做的，不重复建" || bad "再跑重复建了数据" "servers $servers_before→$(db 'SELECT count(*) FROM servers') plans $plans_before→$(db 'SELECT count(*) FROM plans')"
else
  bad "再跑 infra / activate 失败" "$(tail -n 5 "$TMP/infra2.log" "$TMP/activate2.log")"
fi

echo
echo "perfseed_e2e：通过 $pass，失败 $fail"
[ "$fail" -eq 0 ]
