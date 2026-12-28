#!/usr/bin/env bash
# 上线核验的方法按改动自动匹配（xiaobai 12-12 定：发布成功和业务核验成功分开，验证了这次改动的业务效果才算完成）。
# 只读，在开发项目的 orb 里跑：
#   bash .agents/skills/verify/verify-release.sh <提交> [--since <版本生效时间>]
#   git log -1 --format=%B | bash .agents/skills/verify/verify-release.sh --accept  # 离线预览提交说明
# 按这个提交改到的路径判出改动类型（登录、支付、订阅、前端、定时任务、节点程序、缺陷修复、性能，口径见 verify skill
# 「核验方法」），输出：
#   对象 <panel|pdnd> <含它的生产版本或「还没上」>      一个提交改了哪边就各一行（对象口径同 release.sh 的核验记录）；pdnd 的版本
#                                                     是节点端版本号（最早含它的 v 标签）：节点包随含它的面板版本到面板机，
#                                                     面板自己收敛，生产上 agent_version 不低于它的机器才含这次改动
#   替代 <最早含它的版本> <现在的版本>                   最早的那一版已被后续版本替代时
#   类型 <类型…>
#   证据 <类型>：<要拿到的证据>                          每类一行，check.sh 之外要自己看的也在这里
#   任务 <类型> <周期> 生效后第一次 <UTC 时间>           改到的模块里的定时任务
#   验收 <触发条件与预期>                               提交说明或旧 track/ 标签说明里的验收段；新功能和缺陷修复没有时打印「验收 缺」
#   args <check.sh 的参数>                              原样交给 check.sh
#   not-before <UTC 时间>                               最慢的任务第一次执行完以后才能核完；之前核记 no-traffic
# 退出码 0；1 出错；64 用法不对。VERIFY_NO_FETCH=1 不 fetch（测试用）。
set -euo pipefail
export LC_ALL=C.UTF-8 TZ=UTC
die() { echo "verify-release: $*" >&2; exit 1; }
# 提交钩子与上线核验共用。旧提交的 Accept: 不一定在尾注区，续行也不一定缩进。
# 一段合成一行，避免续行被当成 args 等其他输出。只有旧 track/ 的外层括号要去掉。
acceptance() {
  awk -v legacy="${1:-0}" '
    function flush() {
      if (legacy) sub(/）$/, "", body)
      if (length(body)) { print "验收 " body; found = 1 }
      else if (active) empty = 1
      body = ""; active = 0
    }
    {
      sub(/\r$/, "")
      # 「验收条件（生产只读能看）：」只跳过标题的括号，正文也可能有「）：」。
      if (/^验收(条件)?（/ && index($0, "）")) $0 = "验收" substr($0, index($0, "）") + length("）"))
      if (match(tolower($0), /^(accept|验收(条件)?)[ \t]*(:|：)|^验收(条件)?[ \t]+/)) {
        flush(); active = 1; $0 = substr($0, RLENGTH + 1)
      } else if (!NF || /^[A-Za-z0-9-]+:([ \t]|$)/ || /^[A-Za-z]+-[A-Za-z-]+:/ || /^(跑了什么|故意改坏(的结果)?|没试的|审查)(:|：)/) {
        flush()
      }
      if (!active) next
      sub(/^[ \t]+/, ""); sub(/[ \t]+$/, "")
      if (length($0)) body = body (length(body) ? " " : "") $0
    }
    END {
      flush()
      if (found && empty) print "验收条件中有空段，请核对提交说明。" > "/dev/stderr"
    }'
}
if [[ ${1:-} == --accept ]]; then
  acceptance
  exit 0
fi
[ $# -ge 1 ] || { sed -n '2,18p' "$0" >&2; exit 64; }
C="$1"; shift
SINCE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --since) [ $# -ge 2 ] || exit 64; SINCE="$2"; shift 2 ;;
    *) echo "verify-release: 不认识的参数 $1" >&2; exit 64 ;;
  esac
done
cd "$(git rev-parse --show-toplevel)"
[ -n "${VERIFY_NO_FETCH:-}" ] || git fetch -q origin --tags 2>/dev/null || die "git fetch 失败"
C="$(git rev-parse --verify "$C^{commit}")" || die "没有提交 $C"
# 进发布包的改动（去掉测试与说明），一行一个路径
mapfile -t FILES < <(git diff-tree --no-commit-id --name-only -r "$C" -- . ':(exclude,glob)**/*_test.go' ':(exclude,glob)**/*_test.sh' \
  ':(exclude,glob)**/*.test.ts' ':(exclude,glob)**/*.test.tsx' ':(exclude,glob)**/*.md' ':(exclude)panel/tests' ':(exclude)pdnd/tests' ':(exclude)panel/frontend/tests')
SUBJ="$(git log -1 --format=%s "$C")"

# ---- 对象与生效版本 ----
has() { local p; for p in "${FILES[@]}"; do [[ "$p" == $1 ]] && return 0; done; return 1; }
# 含这个提交的生产版本（prod/、prod-guard/，打了 prod-failed/ 的不算），最早的在前
versions_with() {
  local t v
  for t in $(git tag --contains "$C" -l 'prod/*' 'prod-guard/*'); do
    v="${t#*/}"
    if git show-ref --verify --quiet "refs/tags/prod-failed/$v"; then continue; fi
    echo "$v"
  done | sort -uV
}
objects=()
if has 'pdnd/*' || has 'nodeapi/*'; then objects+=(pdnd); fi
for p in "${FILES[@]}"; do
  case "$p" in
    pdnd/* | .agents/* | .github/* | .githooks/* | .amp/* | .gitleaks.toml | .git-blame-ignore-revs | .gitignore | docs/* | tools/* | tests/*) continue ;;
  esac
  objects=(panel "${objects[@]}"); break
done
[ "${#objects[@]}" -gt 0 ] || { echo "对象 无（只改说明、skill、测试、CI，不用核验）"; exit 0; }
mapfile -t vs < <(versions_with)
for o in "${objects[@]}"; do
  if [ "${#vs[@]}" = 0 ]; then echo "对象 $o 还没上"; continue; fi
  if [ "$o" = pdnd ]; then
    # 节点端版本号沿用最早含这份节点代码的正式标签，所以最早含这个提交的 v 标签就是要找的节点端版本
    nv="$(git tag --contains "$C" -l 'v*' | sort -V | head -n 1)"
    echo "对象 pdnd ${nv:-${vs[0]}}"; continue
  fi
  echo "对象 $o ${vs[-1]}"
  [ "${#vs[@]}" = 1 ] || echo "替代 ${vs[0]} ${vs[-1]}"
done

# ---- 类型 ----
types=()
add() { local t; for t in "${types[@]}"; do [ "$t" = "$1" ] && return 0; done; types+=("$1"); }
mods=()
for p in "${FILES[@]}"; do
  case "$p" in
    panel/internal/module/auth/* | panel/internal/module/identity/* | panel/internal/module/access/* | panel/internal/pkg/authn/* | panel/internal/pkg/jwtx/*) add 登录 ;;&
    panel/internal/module/order/* | panel/internal/module/payment/* | panel/internal/module/ledger/* | panel/internal/module/giftcard/* \
      | panel/internal/module/promo/* | panel/internal/module/commission/* | panel/internal/module/catalog/* | panel/internal/pkg/money/*) add 支付 ;;&
    panel/internal/module/subscription/* | panel/internal/module/node/protocol/*) add 订阅 ;;&
    panel/frontend/*) add 前端 ;;&
    pdnd/* | nodeapi/*) add 节点程序 ;;&
    panel/internal/module/*/*) m="${p#panel/internal/module/}"; m="${m%%/*}"; [[ " ${mods[*]} " == *" $m "* ]] || mods+=("$m") ;;
  esac
done
case "$SUBJ" in feat:* | feat\(* | feat!:*) add 新功能 ;; esac
case "$SUBJ" in fix* | *修*) add 缺陷修复 ;; esac
case "$SUBJ" in perf*) add 性能 ;; esac

# ---- 改到的模块里的定时任务：<类型> <cron>，读这个提交里的 task 包 ----
tasks=()
# 任务类型常量可能在 task 包，也可能在 service 包（Type: service.TaskDispatch），所以先收整个模块的「名字 = "x:y"」常量
for m in "${mods[@]}"; do
  tf=(); af=()
  while read -r f; do
    case "$f" in *_test.go) continue ;; esac
    af+=("$C:$f"); [[ "$f" == */task/* ]] && tf+=("$f")
  done < <(git ls-tree -r --name-only "$C" "panel/internal/module/$m/" | grep -E '\.go$')
  [ "${#tf[@]}" -gt 0 ] || continue
  while read -r ty cs; do tasks+=("$ty $cs"); done < <(
    { for f in "${af[@]}"; do git show "$f" | sed 's/^/C /'; done; for f in "${tf[@]}"; do git show "$C:$f" | sed 's/^/T /'; done; } | awk '
      { k = substr($0, 1, 1); l = substr($0, 3) }
      k == "C" && match(l, /^[ \t]*(const[ \t]+)?[A-Za-z][A-Za-z0-9]*[ \t]*=[ \t]*"[a-z_]+:[a-z_]+"/) {
        s = l; sub(/^[ \t]*(const[ \t]+)?/, "", s); n = s; sub(/[ \t=].*/, "", n); split(s, a, "\""); c[n] = a[2]; next }
      k != "T" { next }
      match(l, /Cronspec:[ \t]*"[^"]+"/) { split(substr(l, RSTART), a, "\""); cs = a[2] }
      match(l, /Type:[ \t]*[A-Za-z0-9.]+/) && cs != "" { t = substr(l, RSTART); sub(/Type:[ \t]*/, "", t); sub(/[^A-Za-z0-9.].*/, "", t); sub(/.*\./, "", t); p[++np] = t SUBSEP cs; cs = "" }
      END { for (i = 1; i <= np; i++) { split(p[i], x, SUBSEP); print (x[1] in c ? c[x[1]] : x[1]), x[2] } }')
done
[ "${#tasks[@]}" = 0 ] || add 定时任务

# 生效后第一次执行（调度器按 UTC，worker.go）：@every、每小时 M、每天 M H；别的写法按 24 小时算
eff="$(date -d "${SINCE:-now}" +%s)" || die "--since 认不出：$SINCE"
first_run() {
  local cs="$1" n u m h t
  if [[ "$cs" =~ ^@every\ ([0-9]+)([smh])$ ]]; then
    n="${BASH_REMATCH[1]}"; u="${BASH_REMATCH[2]}"
    case "$u" in s) echo $((eff + n)) ;; m) echo $((eff + n * 60)) ;; h) echo $((eff + n * 3600)) ;; esac
  elif [[ "$cs" =~ ^([0-9]+)\ \*\ \*\ \*\ \*$ ]]; then
    m="${BASH_REMATCH[1]}"; t=$(( eff / 3600 * 3600 + m * 60 )); (( t >= eff )) || t=$((t + 3600)); echo "$t"
  elif [[ "$cs" =~ ^([0-9]+)\ ([0-9]+)\ \*\ \*\ \*$ ]]; then
    m="${BASH_REMATCH[1]}"; h="${BASH_REMATCH[2]}"; t=$(( eff / 86400 * 86400 + h * 3600 + m * 60 )); (( t >= eff )) || t=$((t + 86400)); echo "$t"
  else echo $((eff + 86400)); fi
}

echo "类型 ${types[*]:-一般}"
for t in "${types[@]}"; do
  case "$t" in
    登录) echo "证据 登录：/v1/auth/login、/v1/auth/refresh 升级后有成功请求（会话恢复看 refresh），5xx 与 4xx 比例不比对照高" ;;
    支付) echo "证据 支付：升级后有成功下单与支付回调；只读查最近的已付订单都有对应的订阅发放与账本分录，数据巡检没有违例" ;;
    订阅) echo "证据 订阅：订阅拉取（/:prefix/:token）升级后有成功请求、5xx 不变多；探测站的订阅探测能解析、相关协议真连通" ;;
    前端) echo "证据 前端：用户端起得来（/v1/site-config 有升级后的请求），前端报错没有新的「启动失败」；改了的页面用 agent-browser 在正式域名上点一遍关键交互" ;;
    定时任务) echo "证据 定时任务：下面每个任务生效后第一次真实执行成功（task done），处理结果符合预期，失败不比对照多" ;;
    节点程序) echo "证据 节点程序：节点由面板自己收敛，不等人升；巡检账号读 servers 的 agent_version 与心跳，节点端不低于「对象 pdnd」那一版的服务器才算（一台都没有是无样本），它们在线、启用的节点都 running，serve 日志里这一版没有「节点收敛停发」，探测站真连通；只核已在新版上的服务器（verify skill「核验方法」）" ;;
    新功能) echo "证据 新功能：核对开放范围，按验收条件只读确认目标用户能完成操作，检查不应受影响的场景。部署成功不代表已开放或有人使用" ;;
    缺陷修复) echo "证据 缺陷修复：只读确认原触发条件再次出现，原错误没有复发，行为符合预期。能观察却没触发才是无样本；看不到触发条件或结果是采集失败" ;;
    性能) echo "证据 性能：同等请求量下改到的接口平均耗时（check.sh 接口一节的毫秒）、错误率达到提交说明里的预期" ;;
  esac
done
nb=0
for x in "${tasks[@]}"; do
  read -r ty cs <<<"$x"
  fr="$(first_run "$cs")"; (( fr > nb )) && nb=$fr
  echo "任务 $ty $cs 生效后第一次 $(date -u -d "@$fr" +%FT%TZ)"
done

acc="$( { git log -1 --format=%B "$C" | acceptance
          git for-each-ref --format='%(contents)' "refs/tags/track/${C:0:12}/" | acceptance 1; } | awk '!seen[$0]++')"
if [ -n "$acc" ]; then printf '%s\n' "$acc"
elif [[ " ${types[*]} " == *" 缺陷修复 "* ]]; then echo "验收 缺（从提交说明与关联线程补出原触发条件和修好后的预期，再核）"
elif [[ " ${types[*]} " == *" 新功能 "* ]]; then echo "验收 缺（从需求和关联线程补出谁做什么、应看到什么结果，再核）"; fi

# check.sh 参数：类型对应的关键接口，加上这个提交在 handler 里新增、改动的接口注册行
routes=()
for t in "${types[@]}"; do
  case "$t" in
    登录) routes+=(POST:/v1/auth/login POST:/v1/auth/refresh) ;;
    支付) routes+=(POST:/v1/orders POST:/v1/orders/:id/pay POST:/v1/webhooks/payments/:provider) ;;
    订阅) routes+=(GET:/:prefix/:token) ;;
    前端) routes+=(GET:/v1/site-config) ;;
  esac
done
for p in "${FILES[@]}"; do
  [[ "$p" == panel/internal/module/*/handler/*.go ]] || continue
  while read -r r; do routes+=("$r"); done < <(git show --format= "$C" -- "$p" | grep -E '^\+' | grep -oE 'v1\.(GET|POST|PUT|PATCH|DELETE)\("[^"]+"' | sed -E 's/^v1\.([A-Z]+)\("(.*)"$/\1:\/v1\2/')
done
args=()
if [ "${#routes[@]}" -gt 0 ]; then
  # 只留 check.sh 收的字符（经 ssh 时远端 shell 再解析一遍，不加引号也安全）
  rl="$(printf '%s\n' "${routes[@]}" | grep -E '^[A-Z]+:/[A-Za-z0-9_:/.-]*$' | awk '!seen[$0]++' | paste -sd ,)"
  [ -z "$rl" ] || args+=(--routes "$rl")
fi
if [ "${#tasks[@]}" -gt 0 ]; then
  args+=(--tasks "$(printf '%s\n' "${tasks[@]}" | awk '{ print $1 }' | awk '!seen[$0]++' | paste -sd ,)")
fi
[ -z "$SINCE" ] || args+=(--since "$SINCE")
echo "args ${args[*]}"
(( nb == 0 )) || echo "not-before $(date -u -d "@$((nb + 600))" +%FT%TZ)"
