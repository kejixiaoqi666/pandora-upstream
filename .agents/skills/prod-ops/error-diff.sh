#!/usr/bin/env bash
# 每日体验日报：比较前一天与今天的 check.sh 输出，列出新出现或变多的报错类。只在 orb 里跑，不连生产。
# 用法：bash error-diff.sh <昨天的 check.sh 输出> <今天的 check.sh 输出>
# 读两节：「前端报错排行」「服务端报错排行」（各取前 30 类）。输出每行一类，Tab 分隔：
#   新/变多  今天条数  昨天条数  前端/服务端  归类键
# 按今天条数从多到少。新 = 昨天的排行里没有；变多 = 今天不少于昨天的 2 倍且多出至少 10 条。
# 不列：「Script error.」（跨域脚本，浏览器不给细节，修不了）。没有新问题时什么也不输出。
# 昨天的排行只有前 30 类，昨天排在 30 名以外的类今天会算成「新」。
set -euo pipefail
[ $# = 2 ] || { echo "用法：bash error-diff.sh <昨天> <今天>" >&2; exit 2; }
extract() {
  awk '
    /^== / { side = ""; if ($0 ~ /^== 前端报错排行/) side = "前端"; else if ($0 ~ /^== 服务端报错排行/) side = "服务端"; next }
    side == "" { next }
    /^ *[0-9]+  / {
      n = $1; k = $0; sub(/^ *[0-9]+  /, "", k)
      # 前端一类的行尾是「（浏览器 条数；页面 …）」，归类键不含它
      if (side == "前端") sub(/（[^（]*；页面 [^（]*）$/, "", k)
      print side "\t" n "\t" k
    }' "$1"
}
awk -F '\t' '
  NR == FNR { y[$1 "\t" $3] = $2; next }
  $3 ~ /Script error\.?$/ { next }
  {
    key = $1 "\t" $3; t = $2 + 0
    if (!(key in y)) print "新\t" t "\t0\t" $1 "\t" $3
    else if (t >= 2 * y[key] && t - y[key] >= 10) print "变多\t" t "\t" y[key] "\t" $1 "\t" $3
  }' <(extract "$1") <(extract "$2") | sort -t "$(printf '\t')" -k2,2nr
