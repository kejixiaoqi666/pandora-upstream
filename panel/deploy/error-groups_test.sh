#!/usr/bin/env bash
# error-groups.sh 的契约：在一次性的日志目录上跑，不连生产。
# 「现在」固定为 2026-12-10T12:00:00，最近 1 小时是 11:00 之后，前 24 小时是前一天 11:00 到 11:00。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
line() { # <时间> <级别> <msg> [其余 JSON 字段]
  printf '{"level":"%s","ts":"2026-12-%s.000+0100","msg":"%s"%s}\n' "$2" "$1" "$3" "${4:-}"
}
{
  # 新：只在最近 1 小时出现，数字归成 N 后两条算一类
  line 10T11:10:00 error '扣款失败 订单 123' ',"route":"/v1/orders","code":"internal_error"'
  line 10T11:20:00 error '扣款失败 订单 456' ',"route":"/v1/orders","code":"internal_error"'
  # 一直有、没变多：前 24 小时 48 条，最近 1 小时 2 条 → 不列
  for h in 12 13 14 15 16 17 18 19 20 21 22 23; do for m in 05 15 25 35; do line "09T${h}:${m}:00" warn '心跳慢'; done; done
  line 10T11:30:00 warn '心跳慢'; line 10T11:40:00 warn '心跳慢'
  # 变多：前 24 小时 24 条（每小时 1 条），最近 1 小时 12 条
  for h in 12 13 14 15 16 17 18 19 20 21 22 23; do line "09T${h}:00:00" error 'redis 超时'; line "10T0$((h % 10)):00:00" error 'redis 超时'; done
  for m in 01 02 03 04 05 06 07 08 09 10 11 12; do line "10T11:${m}:00" error 'redis 超时'; done
  # 超过 25 小时的不算基线：这一类前天有，最近 1 小时又出现，仍算新
  line 08T09:00:00 error '旧问题'; line 10T11:50:00 error '旧问题'
  # info 不算
  line 10T11:55:00 info '启动完成'
  # 只在 3 点出过一次：每小时的运行看不到（它在基线里），兜底的 24 小时窗口看得到
  line 10T03:00:00 error '夜里的错'
  # 前端：新的一类带浏览器与页面；Script error 不列
  line 10T11:15:00 warn '前端报错' ',"name":"TypeError","message":"x is undefined at 12","browser":"chrome","page":"/subs"'
  line 10T11:16:00 warn '前端报错' ',"name":"TypeError","message":"x is undefined at 99","browser":"safari","page":"/home"'
  line 10T11:17:00 warn '前端报错' ',"name":"Error","message":"Script error.","browser":"qq","page":"/"'
  line 10T11:18:00 warn '前端报错' ',"name":"TypeError","message":"x is undefined at 7","browser":"chrome","page":"/subs"'
  # 启动失败：只按消息归类，2 条就列。重放 12-11：两台安卓 UA 写的内核不同（89、91），报同一个「Unexpected token ?」，
  # 按内核分会各 1 条都不列；内核、系统、探测进补充列（老哨兵没有探测记 ?，成梯子的附 Chromium 估值）
  line 10T11:22:00 warn '前端报错' ',"source":"boot","name":"SyntaxError","message":"Unexpected token ?","browser":"chrome","engine":"chromium 89","os":"android","page":"/"'
  line 10T11:23:00 warn '前端报错' ',"source":"boot","name":"SyntaxError","message":"Unexpected token ?","browser":"chrome","engine":"chromium 91","os":"android","page":"/regions","probe":"1110000"'
  line 10T11:24:00 warn '前端报错' ',"source":"boot","name":"SyntaxError","message":"Unexpected token ?","browser":"qq","engine":"chromium 91","os":"android","page":"/","probe":"1110000"'
  # 启动失败的别的消息只有 1 条不列
  line 10T11:25:00 warn '前端报错' ',"source":"boot","name":"LoadError","message":"script failed to load","browser":"chrome","engine":"chromium 120","os":"windows","page":"/"'
  # 新出现但只有 1、2 条的 warn 不列（插件、个别用户网络），error 1 条就列（上面的「旧问题」）
  line 10T11:20:00 warn '偶发 warn'; line 10T11:21:00 warn '偶发 warn'
  # 碰壁（按天：最近 24 小时对前 6 天，最近 1 小时要有）。重放 12-10 续费页误判（49fbc72）：
  # 原价格档下架的订阅点「续费」落到 sub_gone，前 6 天没有这个代号，最近 24 小时两个标签页碰到 → 新
  line 10T02:10:00 info '用户碰壁' ',"app":"customer","kind":"checkout.sub_gone.renew","browser":"wechat","page":"/checkout"'
  line 10T11:05:00 info '用户碰壁' ',"app":"customer","kind":"checkout.sub_gone.renew","browser":"chrome","page":"/checkout"'
  # 同一提示的别的操作（重置）每天都有人碰到一次：一直有、没变多 → 不列
  for d in 04 05 06 07 08 09; do line "${d}T10:00:00" info '用户碰壁' ',"app":"customer","kind":"checkout.sub_gone.reset","page":"/checkout"'; done
  line 10T11:30:00 info '用户碰壁' ',"app":"customer","kind":"checkout.sub_gone.reset","page":"/checkout"'
  # 付款没付成是常态：每天 3 次，今天 4 次 → 不列
  for d in 04 05 06 07 08 09; do for h in 01 05 09; do line "${d}T${h}:00:00" info '用户碰壁' ',"app":"customer","kind":"done.not_paid","page":"/checkout"'; done; done
  for h in 01 05 09 11; do line "10T${h}:20:00" info '用户碰壁' ',"app":"customer","kind":"done.not_paid","page":"/checkout"'; done
  # 新代号但最近 1 小时没有（已经平息）→ 不列；新代号只有 1 次 → 不列
  line 10T01:00:00 info '用户碰壁' ',"app":"customer","kind":"pay.lapsed","page":"/checkout"'; line 10T03:00:00 info '用户碰壁' ',"app":"customer","kind":"pay.lapsed","page":"/checkout"'
  line 10T11:40:00 info '用户碰壁' ',"app":"customer","kind":"subs.cant_change","page":"/subs"'
  # 超过 7 天的不算基线
  line 02T10:00:00 info '用户碰壁' ',"app":"customer","kind":"pay.no_method","page":"/checkout"'
  line 10T09:00:00 info '用户碰壁' ',"app":"customer","kind":"pay.no_method","page":"/checkout"'; line 10T11:10:00 info '用户碰壁' ',"app":"customer","kind":"pay.no_method","page":"/checkout"'
  # 业务拒绝：报价 409 每天 5 次（前 6 天 30），今天 16 次 → 变多；下单 409 每天 5 次、今天 14 次 → 不到 3 倍，不列
  quote=',"route":"/v1/me/checkout/quote","method":"POST","status":409,"code":"quote_changed"'
  order=',"route":"/v1/me/orders","method":"POST","status":409,"code":"order_pending"'
  for d in 04 05 06 07 08 09; do for h in 01 03 05 07 09; do line "${d}T${h}:00:00" info access "$quote"; line "${d}T${h}:30:00" info access "$order"; done; done
  for h in 00 01 02 03 04 05 06 07 08 09; do line "10T${h}:00:00" info access "$quote"; line "10T${h}:30:00" info access "$order"; done
  for m in 01 02 03 04 05 06; do line "10T11:${m}:00" info access "$quote"; done
  for m in 01 02 03 04; do line "10T11:${m}:30" info access "$order"; done
  # 新拒绝：3 次就列，2 次不列；401、404、5xx、不是 /v1/ 的路由不看
  for m in 10 20 30; do line "10T11:${m}:00" info access ',"route":"/v1/me/subscriptions/:id/renew","method":"POST","status":422,"code":"validation_failed"'; done
  for m in 10 20; do line "10T11:${m}:00" info access ',"route":"/v1/auth/login","method":"POST","status":403,"code":"challenge_required"'; done
  # 重放 12-12：升级探测带运维令牌每分钟发一次空体登录（422），是我们自己的请求，不算碰壁
  for m in 11 12 13 14 15; do line "10T11:${m}:00" info access ',"route":"/v1/auth/login","method":"POST","status":422,"code":"validation_failed","ops":true'; done
  for m in 10 20 30 40; do
    line "10T11:${m}:00" info access ',"route":"/v1/me","method":"GET","status":401,"code":"unauthorized"'
    line "10T11:${m}:00" info access ',"route":"/:prefix/:token","method":"GET","status":409,"code":"conflict"'
    line "10T11:${m}:00" info access ',"route":"/v1/me","method":"GET","status":200'
  done
} >"$W/serve.log"
line 10T11:45:00 error '队列卡住' >"$W/worker.log"

# 假 psql：核查询的起点是「现在」前 1 小时，吐两张新工单与一行不像工单号的（要丢掉）
# 数据巡检：程序算错的两项有违例；查询要按代号白名单查（服务器离线等机器、配置类不在里面）
cat >"$W/psql" <<'EOF'
#!/usr/bin/env bash
q="${*: -1}"
[[ "$PGOPTIONS" == *default_transaction_read_only=on* ]] || exit 4
if [[ "$q" == *integrity_checks* ]]; then
  [[ "$q" == *"'ledger_drift'"* && "$q" != *server_offline_long* ]] || { echo "数据巡检白名单不对：$q" >&2; exit 5; }
  printf 'ledger_drift\t2\t2026-12-10T08:19Z\norder_paid_unfulfilled\t1\t2026-12-09T23:49Z\nBAD CODE\t1\tx\n'
  exit 0
fi
# 节点配置：按原因与版本归类；坏行（原因里有 Tab 拆出的多余列、版本不像版本）丢掉
if [[ "$q" == *"FROM nodes n JOIN servers s"* ]]; then
  [[ "$q" == *"'port_in_use'"* && "$q" == *"serving_cached_config"* ]] || { echo "节点配置没排除机器与配置的原因：$q" >&2; exit 6; }
  printf 'config_apply_failed\tv2026.12.2\t2\nlisten N failed\tv2026.12.2\t1\nx\tbad version!\t1\n'; exit 0
fi
# 版本异常：由 $W/versions 给 最新版本 坏 台数 其余坏 其余台数
if [[ "$q" == *"WITH s AS"* ]]; then cat "$(dirname "$0")/versions"; exit 0; fi
# 工单补充：只算用户的消息、去掉建单那条、窗口从「现在」前 1 小时起、最后一条要满 10 分钟（11:50 之前）；
# 吐一张旧单的补充与两行坏的（时间不像时间、工单号不对），由 $W/supplements 换掉
if [[ "$q" == *"WITH m AS"* ]]; then
  [[ "$q" == *"m.author_kind = 'user'"* && "$q" == *"ORDER BY f.created_at, f.id LIMIT 1"* && "$q" == *"g.hi <= '2026-12-10T11:50:00"* \
     && ( "$q" == *"m.created_at >= '2026-12-10T11:00:00"* || "$q" == *"m.created_at >= '2026-12-09T12:00:00"* ) ]] \
    || { echo "工单补充的查询不对：$q" >&2; exit 7; }
  cat "$(dirname "$0")/supplements"; exit 0
fi
[[ "$q" == *"created_at >= '2026-12-10T11:00:00"* || "$q" == *"created_at >= '2026-12-09T12:00:00"* ]] || { echo "起点不对：$q" >&2; exit 3; }
printf 'TK20261210-ABCDEFGH\tbilling\t1\nTK20261210-QRSTUVWX\tconnect\t0\nnot-a-ticket\tother\t0\n'
EOF
chmod +x "$W/psql"
export PANDORA_TICKETS_PSQL="$W/psql"
printf 'v2026.12.2\t3\t4\t1\t4\n' >"$W/versions"
printf 'TK20261201-OLDSUPPL\tconnect\t2\t1\t2\t2026-12-10T11:25:00Z\nTK20261201-BADTIMEX\tconnect\t1\t1\t0\tyesterday\nnot-a-ticket\tother\t1\t0\t0\t2026-12-10T11:30:00Z\n' >"$W/supplements"
# 假 journalctl：serve 一次 panic、一次升级时的正常停（不算），worker 一次 OOM；核时间窗是「现在」前 1 小时
cat >"$W/journalctl" <<'EOF'
#!/usr/bin/env bash
[[ "$*" == *"--since 2026-12-10 11:00:00"* || "$*" == *"--since 2026-12-09 12:00:00"* ]] || { echo "时间窗不对：$*" >&2; exit 3; }
case "$*" in
  *pandora-serve*) printf '%s\n' 'pandora-serve.service: Main process exited, code=exited, status=2/INVALIDARGUMENT' \
    'pandora-serve.service: Main process exited, code=killed, status=15/TERM' 'pandora-serve.service: Deactivated successfully.' ;;
  *pandora-worker*) printf '%s\n' 'pandora-worker.service: A process of this unit has been killed by the OOM killer.' \
    "pandora-worker.service: Failed with result 'oom-kill'." ;;
esac
EOF
chmod +x "$W/journalctl"
export PANDORA_JOURNALCTL="$W/journalctl"
export TZ=UTC
out="$(PANDORA_LOG_DIR="$W" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh")"
want() { # <说明> <期望包含的一行开头（Tab 分隔的前几列）>
  if grep -qF -- "$2" <<<"$out"; then echo "PASS $1"; else echo "FAIL $1：没有「$2」"; FAILED=1; fi
}
absent() {
  if grep -qF -- "$2" <<<"$out"; then echo "FAIL $1：不该有「$2」"; FAILED=1; else echo "PASS $1"; fi
}
T=$'\t'
want 新类合并数字 "新${T}服务端${T}2${T}0${T}"
want 新类归类键 "[serve] error: 扣款失败 订单 N route=/v1/orders code=internal_error"
want 变多 "变多${T}服务端${T}12${T}24${T}"
want 超过25小时不算基线 "新${T}服务端${T}1${T}0${T}err-"
want worker "[worker] error: 队列卡住"
want 前端新类带浏览器与页面 "新${T}前端${T}3${T}0${T}"
want 前端补充 "chrome 2，safari 1；页面 /subs"
bt="$(grep -F '[启动失败] SyntaxError' <<<"$out" | cut -f1-4 || true)"
[ "$bt" = "新${T}前端${T}3${T}0" ] && echo "PASS 启动失败不按内核分" || { echo "FAIL 启动失败不按内核分：$bt"; FAILED=1; }
want 启动失败归类键与补充 "[启动失败] SyntaxError: Unexpected token ?${T}chrome 2，qq 1；内核 chromium 89 1，chromium 91 2；系统 android 3；探测 ? 1，1110000≈chromium 76–84 2；页面 /"
absent 启动失败一条不列 "script failed to load"
absent 没变多的不列 "心跳慢"
absent ScriptError不列 "Script error"
absent info不列 "启动完成"
absent 少量新warn不列 "偶发 warn"
want 碰壁重放续费误判 "新${T}碰壁${T}2${T}0${T}"
want 碰壁归类键 "[用户端] checkout.sub_gone.renew page=/checkout${T}最近 1 小时 1"
absent 运维请求的拒绝不列 "[拒绝] POST /v1/auth/login 422"
absent 碰壁一直有的不列 "sub_gone.reset"
absent 碰壁常态不列 "done.not_paid"
absent 碰壁平息的不列 "pay.lapsed"
absent 碰壁一次不列 "subs.cant_change"
want 碰壁超过7天不算基线 "[用户端] pay.no_method page=/checkout"
want 拒绝变多 "变多${T}碰壁${T}16${T}30${T}"
want 拒绝归类键 "[拒绝] POST /v1/me/checkout/quote 409 code=quote_changed"
absent 拒绝不到3倍不列 "order_pending"
want 拒绝新类 "[拒绝] POST /v1/me/subscriptions/:id/renew 422 code=validation_failed"
absent 拒绝两次不列 "challenge_required"
absent 未登录不看 "unauthorized"
absent 订阅路径不看 "/:prefix/:token"
want 工单一张一行 "新${T}工单${T}1${T}0${T}"
want 工单归类键 "[工单] TK20261210-ABCDEFGH 类别=billing${T}图 1 张"
want 工单第二张 "[工单] TK20261210-QRSTUVWX 类别=connect${T}图 0 张"
absent 不像工单号的丢掉 "not-a-ticket"
# 旧单补充：一行，条数是补了几条与之前几条；归类键带最后一条的时间（每批新证据一个标签），补充列带原标签，
# 原标签就是这张单当初「新工单」那一行的标签（同一张单靠它找回原线程）
orig="err-$(printf '工单\t[工单] TK20261201-OLDSUPPL 类别=connect' | sha1sum | cut -c1-12)"
sup="$(grep -F 'TK20261201-OLDSUPPL' <<<"$out" || true)"
[ "$(cut -f1-4,6,7 <<<"$sup")" = "新${T}工单${T}2${T}1${T}[工单] TK20261201-OLDSUPPL 类别=connect 补充至 2026-12-10T11:25:00Z${T}新图 2 张；原标签 $orig" ] \
  && echo "PASS 工单补充" || { echo "FAIL 工单补充：$sup"; FAILED=1; }
sl="$(cut -f5 <<<"$sup")"
[[ "$sl" =~ ^err-[0-9a-f]{12}$ && "$sl" != "$orig" ]] && echo "PASS 补充标签不同于原标签" || { echo "FAIL 补充标签：$sl"; FAILED=1; }
absent 补充时间不对的丢掉 "BADTIMEX"
# 同一张单又补了一条：最后一条的时间变了，标签跟着变（新证据再叫醒一次）；没有新证据时标签不变（上面「标签稳定」那条一起核）
printf 'TK20261201-OLDSUPPL\tconnect\t3\t1\t2\t2026-12-10T11:40:00Z\n' >"$W/supplements"
sl2="$(PANDORA_LOG_DIR="$W" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh" | grep -F 'TK20261201-OLDSUPPL' | cut -f5 || true)"
[[ "$sl2" =~ ^err-[0-9a-f]{12}$ && "$sl2" != "$sl" ]] && echo "PASS 新证据新标签" || { echo "FAIL 新证据新标签：$sl $sl2"; FAILED=1; }
printf 'TK20261201-OLDSUPPL\tconnect\t2\t1\t2\t2026-12-10T11:25:00Z\n' >"$W/supplements"
sl3="$(PANDORA_LOG_DIR="$W" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh" | grep -F 'TK20261201-OLDSUPPL' | cut -f5 || true)"
[ "$sl3" = "$sl" ] && echo "PASS 没有新证据标签不变" || { echo "FAIL 没有新证据标签不变：$sl $sl3"; FAILED=1; }
want 数据巡检程序算错的列 "新${T}数据巡检${T}2${T}0${T}"
want 数据巡检归类键 "[数据巡检] ledger_drift${T}自 2026-12-10T08:19Z"
want 数据巡检第二项 "[数据巡检] order_paid_unfulfilled"
absent 数据巡检坏行丢掉 "BAD CODE"
want 进程崩溃 "新${T}进程${T}1${T}0${T}"
want 进程崩溃归类键 "[进程] pandora-serve code=exited, status=2/INVALIDARGUMENT"
want 进程OOM "[进程] pandora-worker oom-kill"
absent 正常停不算 "15/TERM"
want 节点配置按原因与版本 "新${T}节点配置${T}2${T}0${T}"
want 节点配置归类键 "[节点配置] config_apply_failed agent=v2026.12.2"
want 节点配置原因带空格 "[节点配置] listen N failed agent=v2026.12.2"
absent 节点配置坏行丢掉 "bad version"
want 版本异常 "新${T}版本${T}3${T}4${T}"
want 版本异常补充 "[版本异常] agent=v2026.12.2${T}其余版本 1/4 台坏"
absent 每小时看不到窗口外的 "夜里的错"
# 标签照「来源 Tab 归类键」算，与报错分组宿主约定的口径一致
lt="$(grep -F 'ABCDEFGH' <<<"$out" | cut -f5)"
[ "$lt" = "err-$(printf '工单\t[工单] TK20261210-ABCDEFGH 类别=billing' | sha1sum | cut -c1-12)" ] && echo "PASS 工单标签" || { echo "FAIL 工单标签：$lt"; FAILED=1; }
# 版本比不出差别（其余版本坏得一样多）、或这一版只坏 1 台：不列
for v in 'v2026.12.2\t2\t4\t2\t4' 'v2026.12.2\t1\t3\t0\t5' 'v2026.12.2\t3\t3\t0\t2'; do
  printf "$v\n" >"$W/versions"
  o="$(PANDORA_LOG_DIR="$W" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh")"
  if grep -qF '[版本异常]' <<<"$o"; then echo "FAIL 版本异常不该列：$v"; FAILED=1; else echo "PASS 版本异常不列 $v"; fi
done
# 兜底的 24 小时窗口：每小时的运行当基线的那条，这里是新的
o24="$(PANDORA_WINDOW_HOURS=24 PANDORA_LOG_DIR="$W" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh")"
grep -qF "[serve] error: 夜里的错" <<<"$o24" && echo "PASS 24 小时窗口" || { echo "FAIL 24 小时窗口：$o24"; FAILED=1; }
if PANDORA_WINDOW_HOURS=25 PANDORA_LOG_DIR="$W" bash "$HERE/error-groups.sh" >/dev/null 2>&1; then echo "FAIL 窗口超过 24 小时该拒绝"; FAILED=1; else echo "PASS 窗口超限拒绝"; fi
# 读库失败、没有日志：不出错，只是什么都不列
W3="$(mktemp -d)"
out3="$(PANDORA_TICKETS_PSQL=false PANDORA_JOURNALCTL=false PANDORA_LOG_DIR="$W3" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh" 2>"$W3/err")" && rc=0 || rc=$?
[ "$rc" = 0 ] && [ -z "$out3" ] && grep -qF '工单读不到' "$W3/err" && echo "PASS 读库失败不拦" || { echo "FAIL 读库失败不拦：rc=$rc $out3"; FAILED=1; }
# 没有日志也照列工单（两张新单与一张旧单的补充）
out4="$(PANDORA_LOG_DIR="$W3" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh")"
[ "$(grep -c "${T}工单${T}" <<<"$out4")" = 3 ] && echo "PASS 没有日志也列工单" || { echo "FAIL 没有日志也列工单：$out4"; FAILED=1; }
# 碰壁记录刚上线（基线里一条都没有）：什么都不判
W2="$(mktemp -d)"; trap 'rm -rf -- "$W" "$W2" "$W3"' EXIT
export PANDORA_TICKETS_PSQL=false PANDORA_JOURNALCTL=false
for m in 10 20 30; do line "10T11:${m}:00" info '用户碰壁' ',"app":"customer","kind":"done.not_paid","page":"/checkout"'; done >"$W2/serve.log"
out2="$(PANDORA_LOG_DIR="$W2" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh")"
[ -z "$out2" ] && echo "PASS 碰壁刚上线不判" || { echo "FAIL 碰壁刚上线不判：$out2"; FAILED=1; }
# 按最近 1 小时条数排序：变多（12）排第一
first="$(head -n 1 <<<"$out" | cut -f1)"
[ "$first" = 变多 ] && echo "PASS 排序" || { echo "FAIL 排序：第一行是「$first」"; FAILED=1; }
# 标签稳定：同一类两次算出同一个标签，不同类不同
l1="$(grep -F '扣款失败' <<<"$out" | cut -f5)"; l2="$(PANDORA_LOG_DIR="$W" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh" | grep -F '扣款失败' | cut -f5)"
l3="$(grep -F '队列卡住' <<<"$out" | cut -f5)"
[[ "$l1" =~ ^err-[0-9a-f]{12}$ && "$l1" = "$l2" && "$l1" != "$l3" ]] && echo "PASS 标签" || { echo "FAIL 标签：$l1 $l2 $l3"; FAILED=1; }
exit "$FAILED"
