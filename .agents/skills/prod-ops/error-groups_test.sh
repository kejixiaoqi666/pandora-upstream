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
  # 前端：新的一类带浏览器与页面；Script error 不列
  line 10T11:15:00 warn '前端报错' ',"name":"TypeError","message":"x is undefined at 12","browser":"chrome","page":"/subs"'
  line 10T11:16:00 warn '前端报错' ',"name":"TypeError","message":"x is undefined at 99","browser":"safari","page":"/home"'
  line 10T11:17:00 warn '前端报错' ',"name":"Error","message":"Script error.","browser":"qq","page":"/"'
  line 10T11:18:00 warn '前端报错' ',"name":"TypeError","message":"x is undefined at 7","browser":"chrome","page":"/subs"'
  # 启动失败：按内核主版本单列，2 条就列；同一消息别的版本另成一类，只有 1 条不列
  line 10T11:22:00 warn '前端报错' ',"source":"boot","name":"SyntaxError","message":"Unexpected token #","browser":"360","engine":"chromium 78","page":"/"'
  line 10T11:23:00 warn '前端报错' ',"source":"boot","name":"SyntaxError","message":"Unexpected token #","browser":"qq","engine":"chromium 78","page":"/"'
  line 10T11:24:00 warn '前端报错' ',"source":"boot","name":"SyntaxError","message":"Unexpected token #","browser":"360","engine":"chromium 86","page":"/"'
  # 新出现但只有 1、2 条的 warn 不列（插件、个别用户网络），error 1 条就列（上面的「旧问题」）
  line 10T11:20:00 warn '偶发 warn'; line 10T11:21:00 warn '偶发 warn'
} >"$W/serve.log"
line 10T11:45:00 error '队列卡住' >"$W/worker.log"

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
want 启动失败按内核分类 "新${T}前端${T}2${T}0${T}"
want 启动失败归类键 "[启动失败] chromium 78 SyntaxError: Unexpected token #"
absent 启动失败一条不列 "chromium 86"
absent 没变多的不列 "心跳慢"
absent ScriptError不列 "Script error"
absent info不列 "启动完成"
absent 少量新warn不列 "偶发 warn"
# 按最近 1 小时条数排序：变多（12）排第一
first="$(head -n 1 <<<"$out" | cut -f1)"
[ "$first" = 变多 ] && echo "PASS 排序" || { echo "FAIL 排序：第一行是「$first」"; FAILED=1; }
# 标签稳定：同一类两次算出同一个标签，不同类不同
l1="$(grep -F '扣款失败' <<<"$out" | cut -f5)"; l2="$(PANDORA_LOG_DIR="$W" PANDORA_NOW='2026-12-10 12:00:00' bash "$HERE/error-groups.sh" | grep -F '扣款失败' | cut -f5)"
l3="$(grep -F '队列卡住' <<<"$out" | cut -f5)"
[[ "$l1" =~ ^err-[0-9a-f]{12}$ && "$l1" = "$l2" && "$l1" != "$l3" ]] && echo "PASS 标签" || { echo "FAIL 标签：$l1 $l2 $l3"; FAILED=1; }
exit "$FAILED"
