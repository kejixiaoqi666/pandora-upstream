#!/usr/bin/env bash
# 每小时报错分组（prod-ops「每小时报错分组」）：在面板机上以巡检只读账号跑，只读日志。
#   ssh prod-ro 'bash -s' < .agents/skills/prod-ops/error-groups.sh
# 把最近 1 小时的报错按 check.sh 两节排行的同一归类键分组，和再往前 24 小时比，只输出新出现或变多的类。
# 输出每行一类，Tab 分隔，按最近 1 小时条数从多到少：
#   新/变多  前端/服务端  最近1小时条数  前24小时条数  标签  归类键  补充（前端：浏览器条数；页面）
# 新 = 前 24 小时没有，且最近 1 小时至少 3 条（error 及以上的服务端报错 1 条就算；前端启动失败 2 条就算）；变多 = 最近 1 小时不少于 10 条，且不少于前 24 小时每小时平均的 3 倍。
# 标签 = err-<「前端/服务端 Tab 归类键」的 sha1 前 12 位>，修复线程打这个标签，下一次运行按它去重。
# 前端启动失败（source=boot，启动哨兵 core/boot-guard.js 报的整页没起来）单列一类，归类键带内核与主版本：「[启动失败] chromium 78 …」。
# 不列「Script error.」（跨域脚本，浏览器不给细节）。没有新问题时什么也不输出。
# 测试用：PANDORA_LOG_DIR 换日志目录，PANDORA_NOW 换「现在」（date -d 认的写法）。
set -euo pipefail
dir="${PANDORA_LOG_DIR:-/var/log/pandora}"
now="${PANDORA_NOW:-now}"
s1="$(date -d "$now 1 hour ago" +%FT%T)"
s25="$(date -d "$now 25 hours ago" +%FT%T)"
mapfile -t files < <(find "$dir" -maxdepth 1 \( -name 'serve*.log*' -o -name 'worker*.log*' \) 2>/dev/null | sort)
[ "${#files[@]}" -gt 0 ] || exit 0
for f in "${files[@]}"; do p=serve; case "${f##*/}" in worker*) p=worker ;; esac; zcat -f -- "$f" 2>/dev/null | sed "s/^/$p\t/"; done \
| timeout 120 awk -F '\t' -v s1="$s1" -v s25="$s25" '
  function field(k, line,   re, v) {
    re = "\"" k "\":\"([^\"\\\\]|\\\\.)*\""
    if (!match(line, re)) return ""
    v = substr(line, RSTART + length(k) + 4, RLENGTH - length(k) - 5)
    gsub(/\\"/, "\"", v); gsub(/\\\\/, "\\", v)
    return v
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
  }' | while IFS=$'\t' read -r kind side hour prev k extra; do
    label="err-$(printf '%s\t%s' "$side" "$k" | sha1sum | cut -c1-12)"
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$kind" "$side" "$hour" "$prev" "$label" "$k" "$extra"
  done | sort -t "$(printf '\t')" -k3,3nr
