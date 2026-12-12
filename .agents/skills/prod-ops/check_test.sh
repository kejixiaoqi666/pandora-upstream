#!/usr/bin/env bash
# check.sh 的契约用例：沙箱前缀 SB 下放假日志、假 release.env，PATH 里放假 systemctl、journalctl、psql、curl，不连生产。
# 管（xiaobai 12-12 定「上线复查改成验证业务生效」）：
#   每项只有正常、异常、采集失败、无样本四种状态，退出码 0 正常、1 异常、2 采集失败、3 只差样本；
#   查库出错、日志读不到记采集失败，不当正常、也不当业务异常（旧版把 psql 的报错文字当成离线台数报异常）；
#   统计按版本生效时间切成「升级后」与等长「对照」，生效以前的旧版报错不算进升级后；
#   接口与任务要有成功样本，没有记无样本。
# CHECK_SH=<别的版本> 拿它对照跑（12-12 以前的版本没有结论行，各用例都红）。
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
CS="${CHECK_SH:-$HERE/check.sh}"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
export TZ=UTC
mkdir -p "$W/bin"

cat >"$W/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  *--failed*) exit 0 ;;
  is-active*) exit 0 ;;
  *pandora-backup*Result*) echo success ;;
  *pandora-backup*) echo "Sat 2026-12-12 03:00:00 UTC" ;;
  show*) printf 'active\nSat 2026-12-12 00:00:00 UTC\n0\n' ;;
esac
EOF
cat >"$W/bin/journalctl" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
cat >"$W/bin/curl" <<'EOF'
#!/usr/bin/env bash
printf 200
EOF
cat >"$W/bin/pg_lsclusters" <<'EOF'
#!/usr/bin/env bash
echo "18 main 5432 online postgres /x /y"
EOF
# 假 psql：有 $FAKE_PG_FAIL 时像连不上库那样报错退出；否则按查询回固定的健康结果
cat >"$W/bin/psql" <<'EOF'
#!/usr/bin/env bash
[ -z "${FAKE_PG_FAIL:-}" ] || { echo 'psql: error: connection to server on socket failed: Permission denied' >&2; exit 2; }
q="${*: -1}"
case "$q" in
  *integrity_checks*) [ -z "${FAKE_IC:-}" ] || printf '%s\n' "$FAKE_IC" ;;
  *"FILTER (WHERE last_heartbeat_at IS NULL OR"*) echo "${FAKE_OFF:-0 | 0}" ;;
  "SELECT count(*)"*) echo 0 ;;
  *升级后掉线*) [ -z "${FAKE_DETAIL_FAIL:-}" ] || { echo 'ERROR: permission denied for table servers' >&2; exit 1; } ;;
  *pg_size_pretty*) echo "size 10 MB，迁移 300（2026-12-12），连接 5" ;;
  *"GROUP BY 1"*) echo "ready | 3 | 3" ;;
  *agent_version*) echo "agent v1：3" ;;
  *serving_status*) echo "nodes active/running：5" ;;
esac
EOF
chmod +x "$W/bin"/*
export PATH="$W/bin:$PATH"

# 每个用例一个新的沙箱；$1 写 serve.log 的内容
setup() {
  SBD="$W/sb$1"; rm -rf "$SBD"
  mkdir -p "$SBD/var/log/pandora" "$SBD/opt/pandora" "$SBD/var/backups/pandora"
  echo PANDORA_RELEASE_VERSION=v2026.12.9 >"$SBD/opt/pandora/release.env"
  echo "2026-12-12T00:00:00Z OK" >"$SBD/var/log/pandora/health.log"
  : >"$SBD/var/backups/pandora/pandora-postgres-1.dump.age"
  : >"$SBD/var/log/pandora/worker.log"
  printf '%s' "${2:-}" >"$SBD/var/log/pandora/serve.log"
}
# 相对现在 N 分钟前的日志时间戳
at() { date -u -d "-$1 minutes" +%FT%T.000Z; }
run() { OUT="$(SB="$SBD" bash "$CS" "$@" 2>&1)"; RC=$?; }
expect() { # <用例> <退出码> <结论行里要有的字> [输出里要有的字…]
  local name="$1" rc="$2" want
  shift 2
  if [ "$RC" != "$rc" ]; then echo "FAIL $name：退出码 $RC，要 $rc"; printf '%s\n' "$OUT" | tail -n 15; FAILED=1; return; fi
  for want in "$@"; do
    grep -qF -- "$want" <<<"$OUT" || { echo "FAIL $name：输出里没有「$want」"; printf '%s\n' "$OUT" | tail -n 15; FAILED=1; return; }
  done
  echo "ok   $name"
}
SINCE="$(date -u -d '-60 minutes' +%FT%TZ)"
access() { printf '{"level":"info","ts":"%s","msg":"access","method":"%s","route":"%s","status":%s,"dur_ms":12.5}\n' "$(at "$1")" "${4:-POST}" "$2" "$3"; }
errline() { printf '{"level":"error","ts":"%s","msg":"%s","route":"/v1/orders"}\n' "$(at "$1")" "$2"; }
task() { printf '{"level":"%s","ts":"%s","msg":"task %s","task":"%s","dur_ms":5}\n' "$2" "$(at "$1")" "$3" "$4"; }

# a. 一切正常，接口有样本
setup a "$(access 10 /v1/auth/login 200; access 20 /v1/auth/login 200; access 30 /v1/auth/login 200; access 90 /v1/auth/login 200)"
run --since "$SINCE" --routes POST:/v1/auth/login
expect a.正常 0 "结论 正常" "接口 POST /v1/auth/login：请求 3（成功 3"

# b. 查库出错：采集失败，不是节点离线的异常（旧版把报错文字当离线台数）
setup b "$(access 10 /v1/auth/login 200)"
FAKE_PG_FAIL=1 run --since "$SINCE"
expect b.查库失败 2 "结论 采集失败" "[采集失败] 节点在线：psql: error" "[采集失败] 数据巡检：psql: error"
grep -q '\[异常\]' <<<"$OUT" && { echo "FAIL b：查库失败被记成异常"; FAILED=1; }

# c. 日志读不到：报错、接口都是采集失败，不是「无」
setup c ""
rm -f "$SBD/var/log/pandora/serve.log" "$SBD/var/log/pandora/worker.log"
run --since "$SINCE" --routes POST:/v1/orders
expect c.日志读不到 2 "结论 采集失败" "[采集失败] 服务端报错" "[采集失败] 接口"

# d. 升级后新出现的 error 类：异常；生效以前（上一版）的同样多的旧报错不算进升级后
setup d "$(for i in 1 2 3 4; do errline $((5 + i)) '下单失败 boom'; done; for i in 1 2 3 4 5 6; do errline $((70 + i)) '旧版的错'; done)"
run --since "$SINCE"
expect d.新报错 1 "结论 异常" "升级后新出现 1 类" "error 及以上共 4 条，对照 6 条"

# e. 只有生效以前的报错：升级后干净，正常
setup e "$(for i in 1 2 3 4 5 6; do errline $((70 + i)) '旧版的错'; done)"
run --since "$SINCE"
expect e.旧报错不算 0 "结论 正常" "error 及以上升级后 0 条，对照 6 条"

# f. 改了的接口升级后没人用：无样本，不算通过
setup f "$(access 90 /v1/orders 200)"
run --since "$SINCE" --routes POST:/v1/orders
expect f.无样本 3 "结论 无样本" "[无样本] 接口 POST /v1/orders"

# g. 5xx 变多：异常
setup g "$(for i in 1 2 3 4; do access $((5 + i)) /v1/orders 500; done; access 9 /v1/orders 200; access 80 /v1/orders 200)"
run --since "$SINCE" --routes POST:/v1/orders
expect g.5xx 1 "结论 异常" "5xx 变多"

# h. 定时任务：升级后还没跑是无样本；跑成功是正常；跑失败是异常
setup h "$(task 90 info done reseller:sweep_expired)"
run --since "$SINCE" --tasks reseller:sweep_expired
expect h1.任务没跑 3 "结论 无样本" "升级后还没执行过"
setup h "$(task 90 info done reseller:sweep_expired; task 10 info done reseller:sweep_expired)"
run --since "$SINCE" --tasks reseller:sweep_expired
expect h2.任务成功 0 "结论 正常" "升级后成功 1 次、失败 0 次"
setup h "$(task 90 info done reseller:sweep_expired; task 10 error failed reseller:sweep_expired)"
run --since "$SINCE" --tasks reseller:sweep_expired
expect h3.任务失败 1 "结论 异常" "[异常] 任务 reseller:sweep_expired"

# j. 只剩一侧日志（worker.log 没了）：采集失败，不能凭 serve.log 判正常
setup j "$(access 10 /v1/auth/login 200)"
rm -f "$SBD/var/log/pandora/worker.log"
run --since "$SINCE"
expect j.少一侧日志 2 "结论 采集失败" "[采集失败] 服务端报错"

# k. 一组接口逐个判：GET /v1/orders（查订单）有流量不算 POST /v1/orders（下单）的样本，refresh 没请求也单独记无样本
setup k "$(for i in 1 2 3 4; do access $((5 + i)) /v1/orders 200 GET; access $((5 + i)) /v1/auth/login 200; done)"
run --since "$SINCE" --routes POST:/v1/orders,POST:/v1/auth/login,POST:/v1/auth/refresh
expect k.逐个接口 3 "结论 无样本" "[无样本] 接口 POST /v1/orders" "[无样本] 接口 POST /v1/auth/refresh" "[正常] 接口 POST /v1/auth/login"

# l. 升级前就离线的机器（机器的事，不归开发）只列出来，不算异常：12-12 生产上 4 台 12-10 起离线，旧版每次都判异常，
#    核验结果永远记不上 ok
setup l "$(access 10 /v1/auth/login 200)"
FAKE_OFF='4 | 0' FAKE_IC='old | server_offline_long 4 自 2026-12-10 17:19:00+00' run --since "$SINCE"
expect l.旧离线不算 0 "结论 正常" "4 台升级前就离线（不归开发）" "只有升级前就在的服务器长期离线"

# m. 升级后才掉线的照样是异常；升级后新冒出的长期离线违例、别的违例也是
setup m "$(access 10 /v1/auth/login 200)"
FAKE_OFF='4 | 2' FAKE_IC='old | server_offline_long 4 自 2026-12-10 17:19:00+00' run --since "$SINCE"
expect m1.新掉线 1 "结论 异常" "[异常] 节点在线：升级后 2 台就绪服务器掉线"
FAKE_IC=$'old | server_offline_long 4 自 2026-12-10\nnew | ledger_unbalanced 1 自 2026-12-01' run --since "$SINCE"
expect m2.别的违例 1 "结论 异常" "[异常] 数据巡检：有违例（data-repair skill）：ledger_unbalanced 1"

# n. 离线台数查回来的不是两个整数：采集失败
setup n "$(access 10 /v1/auth/login 200)"
FAKE_OFF='garbage' run --since "$SINCE"
expect n.离线认不出 2 "结论 采集失败" "[采集失败] 节点在线"

# o. 离线明细查不出来、违例结果认不出：采集失败，不能凭台数判正常
setup o "$(access 10 /v1/auth/login 200)"
FAKE_OFF='4 | 0' FAKE_DETAIL_FAIL=1 run --since "$SINCE"
expect o1.明细失败 2 "结论 采集失败" "[采集失败] 节点在线：离线明细查不出来"
FAKE_IC='ledger_unbalanced 1 自 2026-12-01' run --since "$SINCE"
expect o2.违例认不出 2 "结论 采集失败" "[采集失败] 数据巡检：查询结果认不出"

# p. 带运维令牌的请求（升级探测每分钟一次空体登录，回 422）不算进接口统计：12-12 生产上探测的 422 占了升级后登录请求的八成
setup p "$(access 10 /v1/auth/login 200; access 20 /v1/auth/login 200; access 30 /v1/auth/login 200; access 90 /v1/auth/login 200
  for i in 1 2 3 4 5 6; do access $((5 + i)) /v1/auth/login 422 | sed 's/}$/,"ops":true}/'; done)"
run --since "$SINCE" --routes POST:/v1/auth/login
expect p.运维请求不算 0 "结论 正常" "接口 POST /v1/auth/login：请求 3（成功 3、4xx 0"

# i. 参数不对：64
setup i ""
run --routes "'^(/v1/a|/v1/b)\$'"
expect i.正则不收 64 ""
setup i ""
run --tasks 'a b'
expect i.参数 64 ""

exit "$FAILED"
