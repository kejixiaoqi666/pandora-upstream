#!/usr/bin/env bash
# 报错分组（prod-ops「报错分组」）：只读日志。两处在用：
#   healthcheck.sh 每轮跑装着的这一份，把标签放进给探测站的心跳（有新标签探测站才叫醒报错分组）；
#   报错分组的运行以巡检只读账号跑仓库里这一份：ssh prod-ro 'bash -s' < panel/deploy/error-groups.sh
# 把最近 1 小时的报错按 check.sh 两节排行的同一归类键分组，和再往前 24 小时比，只输出新出现或变多的类。
# 输出每行一类，Tab 分隔，按最近 1 小时条数从多到少：
#   新/变多  前端/服务端  最近1小时条数  前24小时条数  标签  归类键  补充（前端：浏览器条数；页面）
# 新 = 前 24 小时没有，且最近 1 小时至少 3 条（error 及以上的服务端报错 1 条就算；前端启动失败 2 条就算）；变多 = 最近 1 小时不少于 10 条，且不少于前 24 小时每小时平均的 3 倍。
# 标签 = err-<「前端/服务端 Tab 归类键」的 sha1 前 12 位>，修复线程打这个标签，下一次运行按它去重。
# 前端启动失败（source=boot，启动哨兵 core/boot-guard.js 报的整页没起来）单列一类，归类键带内核与主版本：「[启动失败] chromium 78 …」。
# 不列「Script error.」（跨域脚本，浏览器不给细节）。没有新问题时什么也不输出。
# 「碰壁」类（prod-ops「用户碰壁」）：页面没崩、服务端也没报错，但用户走不下去了。两种来源：
#   前端提示：用户端落到「这一份现在不能这样操作」一类提示页时报的一行「用户碰壁」（clientlog，归类键「[用户端] <代号> page=<页面>」）；
#   业务拒绝：访问日志里 /v1/ 接口回 400、403、409、422 的（归类键「[拒绝] <方法> <路由> <状态> code=<错误码>」；401、404、429 是常态，不看）。
#   量小、一天才几条，按天看：最近 24 小时与再往前 6 天比，且最近 1 小时至少有 1 条（还在发生、每小时的运行不重复列已经平息的）。
#   新 = 前 6 天没有，最近 24 小时前端提示至少 2 条（同一标签页同一提示只报一次）、业务拒绝至少 3 条；
#   变多 = 最近 24 小时前端提示不少于 5 条、业务拒绝不少于 8 条，且不少于前 6 天每天平均的 3 倍
#   （业务拒绝一天一两条的类，偶然凑到 5 条的不算：12-04～12-10 的生产日志逐小时重放，门槛 5 会列出一次注册 422）。
#   每天平均按基线里实际有记录的天数算（日志留不满 7 天、碰壁记录刚上线几天时不偏）；基线一天都没有时这一种来源不判。
#   这几行的第 3、4 列是最近 24 小时、前 6 天的条数，补充列写最近 1 小时几条。
# 测试用：PANDORA_LOG_DIR 换日志目录，PANDORA_NOW 换「现在」（date -d 认的写法）。
set -euo pipefail
dir="${PANDORA_LOG_DIR:-/var/log/pandora}"
now="${PANDORA_NOW:-now}"
s1="$(date -d "$now 1 hour ago" +%FT%T)"
s24="$(date -d "$now 24 hours ago" +%FT%T)"
s25="$(date -d "$now 25 hours ago" +%FT%T)"
s7d="$(date -d "$now 7 days ago" +%FT%T)"
# 基线的 6 个整天（往前第 2～7 个 24 小时）各自的起点，碰壁按它数基线里有记录的天数
days="$(for i in 2 3 4 5 6 7; do date -d "$now $((i * 24)) hours ago" +%FT%T; done | paste -sd ' ')"
mapfile -t files < <(find "$dir" -maxdepth 1 \( -name 'serve*.log*' -o -name 'worker*.log*' \) 2>/dev/null | sort)
[ "${#files[@]}" -gt 0 ] || exit 0
for f in "${files[@]}"; do p=serve; case "${f##*/}" in worker*) p=worker ;; esac; zcat -f -- "$f" 2>/dev/null | sed "s/^/$p\t/"; done \
| timeout 120 awk -F '\t' -v s1="$s1" -v s24="$s24" -v s25="$s25" -v s7d="$s7d" -v days="$days" '
  function field(k, line,   re, v) {
    re = "\"" k "\":\"([^\"\\\\]|\\\\.)*\""
    if (!match(line, re)) return ""
    v = substr(line, RSTART + length(k) + 4, RLENGTH - length(k) - 5)
    gsub(/\\"/, "\"", v); gsub(/\\\\/, "\\", v)
    return v
  }
  BEGIN { split(days, dstart, " ") }
  # 碰壁：前端提示（Info）与业务拒绝（访问行，Info），在级别过滤之前收
  $1 == "serve" && ($2 ~ /"msg":"用户碰壁"/ || $2 ~ /"msg":"access"/ && $2 ~ /"status":(400|403|409|422)[,}]/) {
    t = substr(field("ts", $2), 1, 19); if (t < s7d) next
    if ($2 ~ /"msg":"access"/) {
      r = field("route", $2); if (r !~ /^\/v1\//) next
      match($2, /"status":[0-9]+/); st = substr($2, RSTART + 9, RLENGTH - 9)
      k = "[拒绝] " field("method", $2) " " r " " st " code=" field("code", $2); need = 3; more = 8; src = "r"
    } else {
      k = (field("app", $2) == "admin" ? "[后台] " : "[用户端] ") field("kind", $2) " page=" field("page", $2); need = 2; more = 5; src = "n"
    }
    if (t >= s24) { wd[k]++; wneed[k] = need; wmore[k] = more; wsrc[k] = src; if (t >= s1) wh[k]++ }
    else { wb[k]++; for (i = 1; t < dstart[i]; i++); d = src SUBSEP i; if (!(d in bday)) { bday[d] = 1; ndays[src]++ } }
    next
  }
  $2 !~ /"level":"(warn|error|dpanic|panic|fatal)"/ { next }
  {
    t = substr(field("ts", $2), 1, 19); if (t < s25) next
    if ($2 ~ /"msg":"前端报错"/) {
      if ($1 != "serve") next
      side = "前端"
      m = field("message", $2); gsub(/[0-9]+/, "N", m)
      k = field("name", $2) ": " m; if (field("app", $2) == "admin") k = "[后台] " k
      if (k ~ /Script error\.?$/) next
      # 启动哨兵报的整页没起来：单列一类，按内核主版本分（老浏览器不认新语法时各版本报的消息不同）
      if (field("source", $2) == "boot") { e = field("engine", $2); if (e == "") e = "?"; k = "[启动失败] " e " " k }
    } else {
      side = "服务端"
      m = field("msg", $2); gsub(/[0-9]+/, "N", m)
      k = "[" $1 "] " field("level", $2) ": " m
      r = field("route", $2); if (r != "") k = k " route=" r
      c = field("code", $2); if (c != "") k = k " code=" c
    }
    key = side "\t" k
    if (t >= s1) {
      h[key]++
      if (side == "前端") { b = field("browser", $2); if (b == "") b = "?"; nb[key, b]++; if (!((key, b) in seen)) { seen[key, b] = 1; bl[key] = bl[key] SUBSEP b } if (!(key in pg)) pg[key] = field("page", $2) }
    } else p[key]++
  }
  END {
    for (key in h) {
      prev = p[key] + 0
      if (prev == 0) { if (h[key] < (key ~ /^前端\t\[启动失败\] / ? 2 : 3) && key !~ /\] (error|dpanic|panic|fatal): /) continue; kind = "新" }
      else if (h[key] >= 10 && h[key] * 24 >= 3 * prev) kind = "变多"
      else continue
      extra = ""
      if (key in pg) { n = split(substr(bl[key], 2), bs, SUBSEP); for (i = 1; i <= n; i++) extra = extra (i > 1 ? "，" : "") bs[i] " " nb[key, bs[i]]; extra = extra "；页面 " pg[key] }
      split(key, kk, "\t")
      printf "%s\t%s\t%d\t%d\t%s\t%s\n", kind, kk[1], h[key], prev, kk[2], extra
    }
    for (k in wd) {
      if (!wh[k]) continue
      prev = wb[k] + 0; nd = ndays[wsrc[k]] + 0
      # 基线一天都没有（碰壁记录刚上线）时什么都不判，免得每类提示都算新的；每天平均按基线里实际有记录的天数算
      if (nd == 0) continue
      if (prev == 0) { if (wd[k] < wneed[k]) continue; kind = "新" }
      else if (wd[k] >= wmore[k] && wd[k] * nd >= 3 * prev) kind = "变多"
      else continue
      printf "%s\t碰壁\t%d\t%d\t%s\t最近 1 小时 %d\n", kind, wd[k], prev, k, wh[k]
    }
  }' | while IFS=$'\t' read -r kind side hour prev k extra; do
    label="err-$(printf '%s\t%s' "$side" "$k" | sha1sum | cut -c1-12)"
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$kind" "$side" "$hour" "$prev" "$label" "$k" "$extra"
  done | sort -t "$(printf '\t')" -k3,3nr
