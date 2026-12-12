#!/usr/bin/env bash
# 按实际改动算「必须跑的 workflow」（发版绿灯闸 release-gate.sh 与外部 PR 合并 pr-merge.sh 共用，12-12 定：
# 查不到不等于正常，没启动的 workflow 不能当成绿的）。
#
#   required-workflows.sh <push|pull_request> <提交>  < 改动清单
#
# workflow 的定义取 <提交> 上的 .github/workflows/*.yml（发版取标签提交，PR 取 dev：PR 自己改了触发条件不算数）。
# 改动清单从 stdin 读（git 要带 -c core.quotePath=false，转义过的路径直接报错），按组给：一行 `@<键>` 开一组，后面每行一个改了的文件路径（git log --name-only --format=@<键> 的形状）。
# 输出每个该跑的 workflow 一行「<文件名> <最先命中它的那组的键>」：按从新到旧喂提交，键就是最新一个碰到它的提交。
#
# 判据照 GitHub 的触发规则：on.<事件> 存在；有 branches 时要含 dev（推 dev、指向 dev 的 PR）；没有 paths 时每次都跑；
# 只写了 tags 不写 branches 的不算；有 paths 时文件按顺序逐条比，最后一条命中的不带 `!` 才算（`*` 不跨 /，`**` 跨，`**/` 可以是空）。
# 只认本仓库在用的写法：块状 YAML、`branches: [a, b]` 或逐行列表、paths 逐行列表；认不出的（如 paths-ignore）直接报错，
# 不当成「不用跑」。
set -euo pipefail
event="${1:?用法：required-workflows.sh <push|pull_request> <提交>}"
ref="${2:?用法：required-workflows.sh <push|pull_request> <提交>}"
case "$event" in push | pull_request) ;; *) echo "事件只认 push、pull_request：$event" >&2; exit 64 ;; esac
cd "$(git rev-parse --show-toplevel)"

# 每个 workflow 打印一行「文件<TAB>always」或「文件<TAB>p1<US>p2…」；不在这个事件、或分支不含 dev 的不打印
defs="$(
  for f in $(git ls-tree --name-only "$ref" .github/workflows/ | grep -E '\.ya?ml$'); do
    git show "$ref:$f" | awk -v file="${f##*/}" -v ev="$event" '
      function trim(s) { sub(/^[ \t]+/, "", s); sub(/[ \t]+$/, "", s); gsub(/^["\x27]|["\x27]$/, "", s); return s }
      /^on:/ { on = 1; next }
      on && /^[^ #]/ { on = 0 }
      !on { next }
      /^  [A-Za-z_]+:/ { k = $1; sub(/:$/, "", k); inev = (k == ev); sect = ""; if (inev) seen = 1; next }
      !inev { next }
      /^    [A-Za-z_-]+:/ {
        k = $1; sub(/:$/, "", k); sect = k
        if (k == "paths-ignore" || k == "branches-ignore") { bad = k }
        if (k == "branches") {
          hasb = 1; v = $0; sub(/^[^:]*:/, "", v)
          if (v ~ /\[/) { gsub(/[\[\]]/, "", v); n = split(v, a, ","); for (i = 1; i <= n; i++) if (trim(a[i]) == "dev") dev = 1 }
        }
        if (k == "paths") hasp = 1
        if (k == "tags") hast = 1
        next
      }
      /^      - / { v = $0; sub(/^      - /, "", v); v = trim(v)
        if (sect == "branches" && v == "dev") dev = 1
        if (sect == "paths") { np++; pats = (np > 1 ? pats "\037" : "") v }
        next }
      END {
        if (bad != "") { print "BAD\t" file "\t" bad; exit }
        # 只写了 tags 的推送事件不由推分支触发
        if (!seen || (hasb && !dev) || (hast && !hasb)) exit
        print file "\t" (hasp ? pats : "always")
      }'
  done
)"
if grep -q '^BAD' <<<"$defs"; then
  echo "认不出的触发写法，判不了要不要跑：$(grep '^BAD' <<<"$defs" | cut -f2- | paste -sd, -)" >&2
  exit 1
fi

awk -F'\t' -v defs="$defs" '
  function glob2re(g,   r, i, c) {
    r = ""
    for (i = 1; i <= length(g); i++) {
      c = substr(g, i, 1)
      if (c == "*" && substr(g, i + 1, 1) == "*") {
        if (substr(g, i + 2, 1) == "/") { r = r "(.*/)?"; i += 2 } else { r = r ".*"; i++ }
      } else if (c == "*") r = r "[^/]*"
      else if (c == "?") r = r "[^/]"
      else if (index(".+()^$|{}\\", c)) r = r "\\" c
      else r = r c
    }
    return "^" r "$"
  }
  BEGIN {
    nw = split(defs, lines, "\n")
    for (w = 1; w <= nw; w++) {
      if (lines[w] == "") continue
      split(lines[w], f, "\t"); name[w] = f[1]
      if (f[2] == "always") { always[w] = 1; continue }
      np[w] = split(f[2], ps, "\037")
      for (j = 1; j <= np[w]; j++) {
        p = ps[j]; neg[w, j] = (substr(p, 1, 1) == "!")
        if (neg[w, j]) p = substr(p, 2)
        re[w, j] = glob2re(p)
      }
    }
  }
  /^@/ { key = substr($0, 2); if (first == "") first = key
    for (w = 1; w <= nw; w++) if (always[w] && !(w in hit)) hit[w] = key
    next }
  $0 == "" { next }
  # git 转义过的路径（带引号、控制字符）匹配不了规则：判不了就失败，不当成「不用跑」
  /^"/ { print "路径被 git 转义了，判不了要不要跑：" $0 > "/dev/stderr"; quoted = 1; exit }
  {
    for (w = 1; w <= nw; w++) {
      if ((w in hit) || always[w] || !(w in name)) continue
      m = 0
      for (j = 1; j <= np[w]; j++) if ($0 ~ re[w, j]) m = !neg[w, j]
      if (m) hit[w] = key
    }
  }
  END { if (quoted) exit 1; for (w = 1; w <= nw; w++) if (w in hit) print name[w], hit[w] }
'
