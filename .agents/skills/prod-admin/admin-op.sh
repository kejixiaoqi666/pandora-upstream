#!/usr/bin/env bash
# 替 xiaobai 做「管理员在生产后台点的事」的通用执行器（prod-admin skill）。只在运维项目 xiaobai/pandora-ops 里、connect.sh（root）之后用。
# 请求体由用它的线程照前端那个页面的保存函数拼好写进步骤文件；本脚本只管登录、分类、核旧值、执行、回读、记录。
#
#   admin-op.sh get <路径>                  只发 GET（如 /plans、'/users?limit=5'），打印脱敏后的响应，随时可用
#   admin-op.sh plan <步骤文件>             不写任何东西：校验、分类、读现状，打印「现在是什么、要改成什么」（整张表单的 PUT 只列
#                                           请求体里和现状不同的字段，漏带或一项不改出不了计划），
#                                           把锁定的计划写到 <检出根>/.amp/in/orb-backup/admin-op/<计划号>.json
#   admin-op.sh apply <计划号> [--confirmed] 重读现状，和出计划时不一样就什么都不做（8）；按顺序执行，每步回读核对，
#                                           每步前后各取一次全量读数逐字段比，越出 may_change 就停；哪步失败就停，打印做了哪几步、各自怎么撤。有要本人点的步骤时必须带字面的 --confirmed
#                                           （prod-guard 看到它就弹框等 xiaobai 点）；计划号写字面值，不用变量
#   admin-op.sh show <计划号>               打印计划与执行进度
#   admin-op.sh list                        列出本检出里的计划与状态
#   admin-op.sh guard-probe                 探 prod-guard 在不在岗：在岗时这条命令被它拒绝；真跑起来就打印一句、退出码 9，
#                                           这时不执行带 --confirmed 的计划
#
# 分三类（表在同目录 routes.json）：free 直接做；confirm 等本人点（白名单外的写操作，含钱的规则、发信、动用户、任何 DELETE）；
# refuse 一律拒绝（请求体里有非空的密钥类字段、改管理员账号口令两步验证与签发密钥的路由），出不了计划。
#
# 每个写请求带幂等键 admin-op-<计划号>-<步号>，进度记在计划旁的 <计划号>.progress.json：重跑时做完的跳过；发出去没等到
# 结果的，现状已满足结果条件就记做完，现状没变时只有面板对这条路由做幂等重放（routes.json 的 replay_safe）才用同一个键再发，
# 别的停下交人核对，不发第二遍。同一个计划同时只许一个 apply（flock）。
#
# 退出码：0 正常；1 出错（连不上、接口报错、某步执行或回读没过、全量读数越出 may_change、结果不确定：已停，做过的步骤与撤法已打印）；4 登不进后台（两步验证、
# 人机验证、口令不对、被拦：停下问 xiaobai，不绕过）；5 有一律拒绝的步骤（没出计划号）；6 有要本人点的步骤但没带 --confirmed
# （什么都没做）；8 现状和出计划时不一样、计划文件被改过或分类变了（什么都没做，重新出计划）；9 现状不满足步骤的旧值条件
# （没出计划号；guard-probe 真跑起来也是 9：守卫不在岗）；64 用法或步骤文件不合格。
set -euo pipefail
export LC_ALL=C.UTF-8
self="$(readlink -f "$0")"
# prod-guard 按这个文件名认它：被拷到别处或改了名就不跑
case "$self" in
  */.agents/skills/prod-admin/admin-op.sh) ;;
  *) printf 'admin-op: 只从检出里的 .agents/skills/prod-admin/admin-op.sh 运行（现在是 %s）\n' "$self" >&2; exit 64 ;;
esac
# 守卫探测：新版 prod-guard 认得这条命令并直接拒绝它；真跑到这里就说明守卫没在岗。什么都不连、什么都不读
if [ "${1:-}" = guard-probe ] && [ $# = 1 ]; then
  echo "prod-guard 没有拦下这条探测：守卫没加载或不是新版。不要执行带 --confirmed 的计划，先重新加载配置再探一次" >&2
  exit 9
fi
here="${self%/*}"
repo="${self%/.agents/skills/prod-admin/admin-op.sh}"
dir="$repo/.amp/in/orb-backup/admin-op"
routes="$here/routes.json"
export SSH_AUTH_SOCK="${SSH_AUTH_SOCK_PROD:-$HOME/.ssh/prod/agent.sock}"
id_re='^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$'
write_path_re='^(/[A-Za-z0-9._~:@-]+)+$'
read_path_re='^(/[A-Za-z0-9._~:@-]+)+(\?[A-Za-z0-9._~:@/=&,%+-]*)?$'

APPLYING=''
say() { printf 'admin-op: %s\n' "$*"; }
die() {
  printf 'admin-op: %s\n' "$(mask_text "$1")" >&2
  [ -z "$APPLYING" ] || apply_summary >&2
  exit "${2:-1}"
}

# shellcheck source=../prod-ops/admin-api.sh
. "$here/../prod-ops/admin-api.sh"
# 请求体与响应经这个 0700 目录里的文件交给 jq，不进命令行参数
TMPD="$(mktemp -d)"
trap 'logout; rm -rf -- "$TMPD"' EXIT
put() { printf '%s\n' "$2" >"$TMPD/$1"; printf '%s' "$TMPD/$1"; }

jq -e '[.free, .read_post, .refuse, .replay_safe] | all(type == "array" and length > 0)' "$routes" >/dev/null 2>&1 && jq -e '.secret_field | type == "string"' "$routes" >/dev/null 2>&1 \
  || { printf 'admin-op: 分类表 %s 不完整，不跑\n' "$routes" >&2; exit 1; }
SECRET_RE="$(jq -r .secret_field "$routes")"

# 脱敏：密钥类字段的非空值换成 ***，邮箱留前后两位（同 prod-ops 的 ticket.sh）。不是 JSON 的响应（CSV 之类）不打印
JQ_MASK='def mask_str: gsub("(?<l>[A-Za-z0-9._%+-]{1,64})@(?<d>[A-Za-z0-9-]+(\\.[A-Za-z0-9-]+)*\\.[A-Za-z]{2,})";
    "\(.l[0:2])***\(if (.l | length) > 4 then .l[-2:] else "" end)@\(.d)");
  def mask: walk(if type == "object" then with_entries(if (.key | test($sec; "i")) and ((.value | type) as $t | $t == "string" or $t == "object" or $t == "array") and .value != "" and .value != null then .value = "***" else . end)
    elif type == "string" then mask_str else . end);'
mask_json() { jq -c --arg sec "$SECRET_RE" "$JQ_MASK mask" 2>/dev/null <<<"$1" || printf '（不是 JSON，%s 字节，不打印）' "${#1}"; }
mask_text() { jq -Rr --arg sec "$SECRET_RE" "$JQ_MASK mask_str" <<<"$1" 2>/dev/null || printf '（无法脱敏，不打印）'; }
short() { local s=$1 n=${2:-300}; [ "${#s}" -le "$n" ] && printf '%s' "$s" || printf '%s…' "${s:0:$n}"; }

# 逐字段比两份 JSON：leafdiff 给出不同的地方 {path（点分）, has_old, has_new, old, new}，值已脱敏成一行文字。
# 对象按键、数组按下标往下比；元素都是带不重复 id 的对象的数组按 id 配对（路径里写 id），整个多出来或没了的只报一行。
# allowed 判一条差异是否落在路径模式里（按段比，* 配任意一段，前缀即可：plan.prices 管住它下面的一切）
JQ_DIFF='def keyed: length == 0 or (all(.[]; type == "object" and (.id | type) == "string" and .id != "") and (map(.id) | unique | length) == length);
  def bykey: map({key: .id, value: .}) | from_entries;
  def gone($p; $ia; $ib; $x; $y): {p: $p, has_old: $ia, has_new: $ib, x: $x, y: $y};
  def dd($a; $b; $p):
    if $a == $b then empty
    elif ($a | type) == "object" and ($b | type) == "object" then
      (($a | keys_unsorted) + ($b | keys_unsorted) | unique)[] as $k
      | if ($a | has($k)) and ($b | has($k)) then dd($a[$k]; $b[$k]; $p + [$k]) else gone($p + [$k]; $a | has($k); $b | has($k); $a[$k]; $b[$k]) end
    elif ($a | type) == "array" and ($b | type) == "array" then
      if ($a | keyed) and ($b | keyed) then
        # 按 id 配对看不出先后，两边都有的 id 换了先后另报一行
        ([$a[].id] as $ia | [$b[].id] as $ib | [$ia[] | select(IN($ib[]))] as $x | [$ib[] | select(IN($ia[]))] as $y
          | if $x != $y then gone($p + ["（顺序）"]; true; true; $x; $y) else empty end),
        dd($a | bykey; $b | bykey; $p)
      else range([$a, $b] | map(length) | max) as $i
        | if $i < ($a | length) and $i < ($b | length) then dd($a[$i]; $b[$i]; $p + [$i]) else gone($p + [$i]; $i < ($a | length); $i < ($b | length); $a[$i]; $b[$i]) end
      end
    else gone($p; true; true; $a; $b) end;
  def shown($segs): if any($segs[]; test($sec; "i")) and . != null and . != "" and . != false then "\"***\""
    else mask | tojson | if length > 240 then .[:240] + "…" else . end end;
  def leafdiff($a; $b): [dd($a; $b; []) | (.p | map(tostring)) as $seg
    | {path: (.p | map(tostring) | join(".") | if . == "" then "（整个）" else . end), has_old, has_new,
       old: (if .has_old then .x | shown($seg) else "（没有）" end), new: (if .has_new then .y | shown($seg) else "（没有）" end)}];
  def allowed($pats): (.path | split(".")) as $s
    | any($pats[]; split(".") as $q | ($q | length) <= ($s | length) and all(range($q | length); $q[.] == "*" or $q[.] == $s[.]));'
# diff_json <旧 json> <新 json>：leafdiff 的结果（JSON 数组）放进 DIFF
DIFF=''
diff_json() {
  put da "$1" >/dev/null; put db "$2" >/dev/null
  DIFF="$(jq -cn --arg sec "$SECRET_RE" --slurpfile a "$TMPD/da" --slurpfile b "$TMPD/db" "$JQ_MASK $JQ_DIFF"' leafdiff($a[0]; $b[0])')"
}
# lines <DIFF> [最多几行]：一行一条，超出的只报条数
lines() {
  jq -r --argjson max "${2:-40}" '(.[:$max][] | "\(.path)：\(.old) → \(.new)"), (if length > $max then "…还有 \(length - $max) 条" else empty end)' <<<"$1"
}

# 用线程写的 jq 表达式算值：环境清空（拿不到口令等环境变量），输入从标准输入进，结果放进 JQV
JQV=''
# 失败时丢掉已经输出的部分结果；只有编译错误（只含表达式本身）才给出诊断，运行时错误的诊断可能带着响应里的值，不给
userjq() { # <表达式> <输入 json> [jq 参数…]
  local prog=$1 in=$2; shift 2
  if JQV="$(env -i PATH="$PATH" LC_ALL=C.UTF-8 jq -c "$@" "$prog" 2>"$TMPD/jqerr" <<<"$in")"; then return 0; fi
  if grep -q 'compile error' "$TMPD/jqerr"; then
    JQV="表达式写错了：$(head -c 400 "$TMPD/jqerr" | tr '\n' ' ')"
  else
    JQV="运行时出错（内容不打印，免得带出响应里的值）"
  fi
  return 1
}

# 路由表：hit 按方法与 gin 模板匹配具体路径
JQ_ROUTE='def tre: "^" + (split("/") | map(if startswith(":") then "[^/]+" elif startswith("*") then ".*"
    else gsub("(?<c>[.+?^$()\\[\\]{}|\\\\])"; "\\\(.c)") end) | join("/")) + "$";
  def hit($m; $p): (.route | tre) as $re | (.method == "*" or .method == $m) and ($p | test($re));'
# route_in <表名> <方法> <路径>：命中就打印那条的说明并返回 0
route_in() {
  jq -er --arg m "$2" --arg p "${3%%\?*}" "$JQ_ROUTE"' [.["'"$1"'"][] | select(hit($m; $p))] | first | select(.) | "\(.method) \(.route)：\(.why)"' "$routes"
}

ME=''
# 发布开关名单里可以直接加的测试账号（运维项目的环境变量，不进仓库）；没配就是空，那条白名单永远不成立
TESTER="$(jq -rn 'env.PROD_TEST_ACCOUNT_EMAIL // "" | ascii_downcase | gsub("^\\s+|\\s+$"; "")')"
whoami_admin() {
  api GET /me
  [ "$HTTP_CODE" = 200 ] || die "读不到登录的管理员（HTTP $HTTP_CODE）"
  ME="$(jq -r '.email // "" | ascii_downcase' <<<"$HTTP_BODY")"
}

# read_state <步 json>：发读现状的请求，按 pick 取值；原始响应放进 RAW，取出的值放进 PICK
RAW='' PICK=''
read_state() {
  local s=$1 m p b pick why
  m="$(jq -r .read.method <<<"$s")" p="$(jq -r .read.path <<<"$s")"
  b="$(jq -c '.read.body // empty' <<<"$s")" pick="$(jq -r '.read.pick // "."' <<<"$s")"
  if why="$(route_in refuse "$m" "$p")"; then die "读现状用的 $m $p 一律拒绝（$why）" 5; fi
  api "$m" "$p" "$b"
  case "$HTTP_CODE" in 2??) ;; *) die "读现状失败（$m $p）：HTTP $HTTP_CODE $(errmsg "$HTTP_BODY")" ;; esac
  RAW=$HTTP_BODY
  userjq "$pick" "$RAW" || die "pick 表达式出错（$m $p）：$JQV" 64
  PICK=$JQV
}
sha() { jq -cS . <<<"$1" | sha256sum | cut -c1-64; }

# classify <步 json>（读现状之后调，用 RAW 与 ME）：free / confirm / refuse 放进 CLS，理由放进 WHY
CLS='' WHY=''
# refused <步 json>：不看现状就能判的一律拒绝（拒绝的路由、请求体里非空的密钥类字段），理由放进 WHY
refused() {
  local s=$1 out
  if WHY="$(route_in refuse "$(jq -r .method <<<"$s")" "$(jq -r .path <<<"$s")")"; then return 0; fi
  out="$(jq -r --arg sec "$SECRET_RE" '[paths(scalars) as $q | select(($q | map(select(type == "string")) | last // "") | test($sec; "i"))
      | select(getpath($q) | . != null and . != "" and . != false) | $q | map(tostring) | join(".")] | join("、")' <<<"$(jq -c '.body // null' <<<"$s")")"
  [ -n "$out" ] || return 1
  WHY="请求体里有非空的密钥类字段（$out），只能 xiaobai 自己在后台填"
}
classify() {
  local s=$1 m p
  m="$(jq -r .method <<<"$s")" p="$(jq -r .path <<<"$s")"
  if refused "$s"; then CLS=refuse; return; fi
  if [ "$m" = DELETE ]; then CLS=confirm WHY="DELETE 都要本人点"; return; fi
  if ! WHY="$(route_in free "$m" "$p")"; then CLS=confirm WHY="不在直接做的白名单里"; return; fi
  local when
  when="$(jq -r --arg m "$m" --arg p "$p" "$JQ_ROUTE"' [.free[] | select(hit($m; $p))] | first | .when' "$routes")"
  put body "$(jq -c '.body // null' <<<"$s")" >/dev/null
  put read "$(jq -c .read <<<"$s")" >/dev/null
  jq -c . >"$TMPD/current" 2>/dev/null <<<"$RAW" || echo null >"$TMPD/current"
  userjq '$b[0] as $body | $r[0] as $read | $c[0] as $current | ('"$when"')' 'null' -n \
    --slurpfile b "$TMPD/body" --slurpfile r "$TMPD/read" --slurpfile c "$TMPD/current" --arg path "$p" --arg self "$ME" --arg tester "$TESTER" || JQV=false
  if [ "$JQV" = true ]; then CLS=free; else CLS=confirm WHY="不满足白名单的条件（$WHY）"; fi
}

usage() { awk 'NR > 1 && !/^#/ {exit} NR > 1' "$self" | sed 's/^# \{0,1\}//' >&2; exit 64; }

cmd_get() {
  [ $# = 1 ] || die "get <路径>，如 get /plans" 64
  local why
  [[ "$1" =~ $read_path_re ]] && ! jq -en --arg p "${1%%\?*}" '$p | test("/\\.\\.?(/|$)")' >/dev/null \
    || die "路径不合格：$1（以 / 开头、不带 /v1，只许字母数字与 ._~:@-，查询串另许 /=&,%+）" 64
  if why="$(route_in refuse GET "$1")"; then die "GET $1 一律拒绝（$why）" 5; fi
  login
  api GET "$1"
  printf '%s\n' "$(mask_json "$HTTP_BODY")"
  case "$HTTP_CODE" in 2??) ;; *) die "GET $1：HTTP $HTTP_CODE" ;; esac
}

# 步骤文件（或锁定的计划）的校验：不合格就 64。plan 与 apply 都过一遍，计划文件里的东西不因为摘要对得上就可信
validate() { # <json>
  local bad
  bad="$(jq -r --arg wr "$write_path_re" --arg rr "$read_path_re" --slurpfile t "$routes" '
    def dots: test("/\\.\\.?(/|$)");
    def readok($m; $p): $m == "GET" or ([$t[0].read_post[] | select(.method == $m and .route == $p)] | length > 0);
    [ (if (.reason | type) != "string" or (.reason | length) < 10 then "reason：写一句来由（谁、什么时候、在哪条消息里要的）" else empty end),
      (if (.steps | type) != "array" or (.steps | length) == 0 or (.steps | length) > 20 then "steps：1 到 20 步" else empty end),
      ((if (.steps | type) == "array" then .steps else [] end) | to_entries[] | (.key + 1) as $n | .value
        | if type != "object" then "第 \($n) 步：不是对象" else
          (if (.title | type) != "string" or .title == "" then "第 \($n) 步：缺 title" else empty end),
          (if (.summary | type) != "string" or .summary == "" or (.summary | length) > 120 then "第 \($n) 步：summary 要有，不超过 120 字（确认框里给 xiaobai 看的一行：改什么、从什么改成什么、影响多少人）" else empty end),
          (if (.summary // "" | tostring | test("@[A-Za-z0-9-]+\\.")) then "第 \($n) 步：summary 里不写邮箱" else empty end),
          (if ([.method] | inside(["POST", "PUT", "PATCH", "DELETE"]) | not) then "第 \($n) 步：method 只能是 POST、PUT、PATCH、DELETE（只读用 get 子命令）" else empty end),
          (if (.path | type) != "string" or (.path | test($wr) | not) or (.path | dots) or (.path | startswith("/v1/")) then "第 \($n) 步：path 不合格（以 / 开头、不带 /v1、不带查询串）" else empty end),
          (if has("body") | not then "第 \($n) 步：缺 body（没有就写 null）" else empty end),
          (if (.read | type) != "object" or (.read.method | type) != "string" or (.read.path | type) != "string" or (.read.path | test($rr) | not) or (.read.path | dots)
              or (readok(.read.method; (.read.path | sub("\\?.*$"; ""))) | not)
            then "第 \($n) 步：read 要是 GET，或只读的 POST（\([$t[0].read_post[] | .route] | join("、"))）" else empty end),
          (if (.read.pick // "." | type) != "string" then "第 \($n) 步：read.pick 要是 jq 表达式" else empty end),
          (if (.read | type) == "object" and (.read | has("as_body")) and ((.read.as_body | type) != "string" or .read.as_body == "") then "第 \($n) 步：read.as_body 要是 jq 表达式" else empty end),
          (if .method == "PUT" and ((.read | type) != "object" or (.read | has("as_body") | not)) then "第 \($n) 步：PUT 是整张表单，要写 read.as_body（jq：照前端的保存函数，把读现状的整个响应拼成和 body 同形状的请求体，即什么都不改时会发的那份）" else empty end),
          (if has("may_change") and ((.may_change | type) != "array" or (.may_change | length) == 0 or (.may_change | all(type == "string" and test("^[^.]+(\\.[^.]+)*$")) | not))
            then "第 \($n) 步：may_change 是非空的路径数组（点分，数组下标写数字或 *，如 plan.prices、providers.0.methods）" else empty end),
          (if .method == "PUT" and (has("may_change") | not) then "第 \($n) 步：PUT 要写 may_change（改完以后全量读数里只许这些路径变，如 plan.prices、plan.row_version）" else empty end),
          (if (.before | type) != "string" or .before == "" then "第 \($n) 步：缺 before（对现状的条件，jq）" else empty end),
          (if (.after | type) != "string" or .after == "" then "第 \($n) 步：缺 after（对结果的条件，jq）" else empty end),
          (if (.undo | type) != "string" or .undo == "" then "第 \($n) 步：缺 undo（一句怎么撤回）" else empty end),
          (if ([.read.pick, .read.as_body, .before, .after] | map(strings) | any(test("\\b(import|include)\\b"))) then "第 \($n) 步：pick、as_body、before、after 里不用 import、include" else empty end)
          end)
    ] | .[]' <<<"$1" 2>&1)" || die "步骤文件不是合格的 JSON" 64
  [ -z "$bad" ] || die "步骤文件不合格：
$bad" 64
}

cmd_plan() {
  [ $# = 1 ] || die "plan <步骤文件>" 64
  local f=$1 src n i s snap view refused=0 unmet=0 confirms=0 badform=0 id plan before_ok asb want fd form_sha
  [ -f "$f" ] || die "没有这个文件：$f" 64
  src="$(jq -c . "$f" 2>/dev/null)" || die "步骤文件不是 JSON：$f" 64
  validate "$src"
  n="$(jq '.steps | length' <<<"$src")"
  login
  whoami_admin
  say "来由：$(mask_text "$(jq -r .reason <<<"$src")")"
  : >"$TMPD/steps"
  for ((i = 0; i < n; i++)); do
    s="$(jq -c ".steps[$i]" <<<"$src")"
    read_state "$s"
    classify "$s"
    userjq "$(jq -r .before <<<"$s")" "$PICK" || die "第 $((i + 1)) 步的 before 表达式出错：$JQV" 64
    before_ok=$JQV
    snap="$(sha "$PICK")" view="$(mask_json "$PICK")"
    # 有 as_body（PUT 必有）：把现状拼成请求体的形状，和要发的 body 逐个叶子比，只打印不同的那几个
    asb="$(jq -r '.read.as_body // empty' <<<"$s")" fd='[]' form_sha=''
    if [ -n "$asb" ]; then
      userjq "$asb" "$RAW" || die "第 $((i + 1)) 步的 read.as_body 表达式出错：$JQV" 64
      [ "$(jq -sc 'length' <<<"$JQV")" = 1 ] || die "第 $((i + 1)) 步的 read.as_body 要正好给出一个值" 64
      diff_json "$JQV" "$(jq -c .body <<<"$s")"
      fd=$DIFF form_sha="$(sha "$JQV")"
      want="和现状不同的 $(jq length <<<"$fd") 个字段（其余照现状原样带上）：
$(lines "$fd" | sed 's/^/     /')"
      if jq -e 'length == 0' >/dev/null <<<"$fd"; then
        want="和现状完全一样：这一步什么都不改" badform=1
      elif jq -e 'any(.has_old and (.has_new | not))' >/dev/null <<<"$fd"; then
        want="$want
   请求体漏带了现状里有的字段（上面「→ （没有）」的那几行）：整张表单漏带的非指针字段会被清零。照前端的保存函数补上；真不该发的，从 as_body 里也去掉"
        badform=1
      fi
    else
      want="$(short "$(mask_json "$(jq -c .body <<<"$s")")")"
    fi
    printf '\n%d. [%s] %s\n   %s %s\n   为什么是这类：%s\n   现在：%s\n   要改成：%s\n   旧值条件：%s\n' \
      $((i + 1)) "$CLS" "$(jq -r .title <<<"$s")" "$(jq -r .method <<<"$s")" "$(jq -r .path <<<"$s")" "$(mask_text "$WHY")" \
      "$(short "$view")" "$want" \
      "$([ "$before_ok" = true ] && echo 满足 || echo "不满足（结果是 $(jq -r 'if type == "boolean" or type == "null" then tostring else type end' <<<"$before_ok" 2>/dev/null || echo 不是 JSON)）")"
    if jq -e 'has("may_change")' >/dev/null <<<"$s"; then
      printf '   改完全量读数里只许变：%s\n' "$(jq -r '.may_change | join("、")' <<<"$s")"
    fi
    printf '   怎么撤：%s\n' "$(mask_text "$(jq -r .undo <<<"$s")")"
    [ "$CLS" != refuse ] || refused=1
    [ "$CLS" != confirm ] || confirms=$((confirms + 1))
    [ "$before_ok" = true ] || unmet=1
    put fd "$fd" >/dev/null
    jq -c --arg c "$CLS" --arg snap "$snap" --arg view "$view" --argjson n $((i + 1)) --slurpfile fd "$TMPD/fd" --arg fs "$form_sha" \
      '. + {n: $n, class: $c, snapshot_sha256: $snap, snapshot: $view} + (if $fs == "" then {} else {form_sha256: $fs} end) + (if $fd[0] == [] then {} else {body_diff: [$fd[0][] | "\(.path)：\(.old) → \(.new)"]} end)' <<<"$s" >>"$TMPD/steps"
  done
  echo
  [ "$refused" = 0 ] || die "有一律拒绝的步骤（见上）：没出计划号。密钥、管理员账号这类只能 xiaobai 自己在后台做" 5
  [ "$badform" = 0 ] || die "有整张表单的步骤请求体和现状对不上（见上）：没出计划号。照前端的保存函数改步骤文件再出计划" 64
  [ "$unmet" = 0 ] || die "有步骤的旧值条件不满足（见上）：现状和你以为的不一样，先 get 看清再改步骤文件；没出计划号" 9
  [ "$confirms" -le 10 ] || die "要本人点的步骤有 $confirms 步：确认框最多列 10 步，拆成几份计划" 64
  install -d -m 0700 "$dir"
  plan="$(jq -cS --slurpfile steps "$TMPD/steps" --arg at "$(date -u +%FT%TZ)" --arg src "$(basename "$f")" \
    '{version: 1, created_at: $at, source: $src, reason: .reason, steps: $steps}' <<<"$src")"
  id="$(printf '%s\n' "$plan" | sha256sum | cut -c1-16)"
  (umask 077 && printf '%s\n' "$plan" | jq -S . >"$dir/$id.json")
  say "计划号 $id（$dir/$id.json）"
  if [ "$confirms" -gt 0 ]; then
    say "有 $confirms 步要 xiaobai 本人点：bash .agents/skills/prod-admin/admin-op.sh apply $id --confirmed"
  else
    say "都可以直接做：bash .agents/skills/prod-admin/admin-op.sh apply $id"
  fi
}

# 计划与进度
PLAN='' PROG='' ID=''
load_plan() { # <计划号>
  ID=$1
  [[ "$ID" =~ $id_re ]] || die "计划号不合格：$ID" 64
  local f="$dir/$ID.json"
  [ -f "$f" ] || die "没有计划 $ID（$f）：先 plan" 8
  PLAN="$(jq -cS . "$f" 2>/dev/null)" || die "计划文件不是 JSON：$f" 8
  # 摘要按读进来的这一份算，之后只用 PLAN，不再读文件
  [ "$(printf '%s\n' "$PLAN" | sha256sum | cut -c1-16)" = "$ID" ] || die "计划 $ID 的文件被改过（内容和计划号对不上）：什么都没做，重新出计划" 8
  PROG='{}'
  if [ -f "$dir/$ID.progress.json" ]; then PROG="$(jq -c 'if type == "object" then . else {} end' "$dir/$ID.progress.json" 2>/dev/null || echo '{}')"; fi
}
save_prog() { # <步号> <并进去的 json>
  PROG="$(jq -c --arg n "$1" --argjson x "$2" '.[$n] = ((.[$n] // {}) + $x)' <<<"$PROG")"
  printf '%s\n' "$PROG" >"$dir/$ID.progress.json.tmp" && mv -f "$dir/$ID.progress.json.tmp" "$dir/$ID.progress.json"
  write_record
}
state_of() { jq -r --arg n "$1" '.[$n].state // "todo"' <<<"$PROG"; }

# 记录：运维线程把它贴进运维记录。改前改后的值在写进进度时已脱敏，整份再过一遍邮箱掩码
write_record() {
  put plan "$PLAN" >/dev/null; put prog "$PROG" >/dev/null
  jq -rn --slurpfile p "$TMPD/plan" --slurpfile g "$TMPD/prog" --arg id "$ID" '$p[0] as $p | $g[0] as $g |
    "# 后台操作记录 \($id)\n\n- 来由：\($p.reason)\n- 出计划：\($p.created_at)（步骤文件 \($p.source)）\n",
    ($p.steps[] | (.n | tostring) as $n | ($g[$n] // {}) as $x |
      "## \(.n). \(.title)\n\n- 类：\(.class)；请求：\(.method) \(.path)\n- 状态：\({"todo": "没做", "sending": "已发出、结果不确定", "outside": "做了，但全量读数里 may_change 之外的字段也变了（待人核对）", "done": "做完"}[$x.state // "todo"])\($x.at // "" | if . != "" then "（\(.)）" else "" end)\n- 改前：`\($x.before // .snapshot)`\n- 改后：`\($x.after // "—")`\n"
      + (if .body_diff then "- 请求体和现状不同的字段（出计划时）：\n" + ([.body_diff[] | "  - `\(.)`\n"] | add) else "" end)
      + (if $x.changes then "- 全量读数改前 → 改后：\n" + ([$x.changes[] | "  - `\(.)`\n"] | add // "") else "" end)
      + "- 怎么撤：\(.undo)\n")' \
    | jq -Rr --arg sec "$SECRET_RE" "$JQ_MASK mask_str" >"$dir/$ID.record.md"
}

apply_summary() {
  [ -n "$PLAN" ] || return 0
  printf '\n执行到这里为止：\n'
  put plan "$PLAN" >/dev/null; put prog "$PROG" >/dev/null
  jq -rn --slurpfile p "$TMPD/plan" --slurpfile g "$TMPD/prog" '$g[0] as $g |
    $p[0].steps[] | (.n | tostring) as $n | ($g[$n].state // "todo") as $st
    | "  \(.n). \(.title)：\({"todo": "没做", "sending": "已发出、结果不确定（先核对它生效没有；重跑同一条 apply 会先核对，做过的不再发）", "outside": "做了，但 may_change 之外的字段也变了（见记录）", "done": "做完"}[$st])"
      + (if $st != "todo" then "；撤回：\(.undo)" else "" end)' | jq -Rr --arg sec "$SECRET_RE" "$JQ_MASK mask_str"
  printf '记录：%s\n' "$dir/$ID.record.md"
}

# form_ok <步 json>（read_state 之后）：有 as_body 的步骤，把现状重新拼成请求体，和出计划时的摘要比。
# 支付渠道这类没有版本号的整张表单，别人改了表单里 pick 之外的字段也要退 8，免得把它覆盖回旧值
form_ok() {
  local s=$1 asb
  asb="$(jq -r '.read.as_body // empty' <<<"$s")"
  [ -n "$asb" ] || return 0
  jq -e 'has("form_sha256")' >/dev/null <<<"$s" || die "第 $(jq -r .n <<<"$s") 步有 as_body 却没有 form_sha256：计划不是这一版 plan 出的，重新出计划" 8
  userjq "$asb" "$RAW" || die "第 $(jq -r .n <<<"$s") 步的 read.as_body 表达式出错：$JQV" 64
  [ "$(sha "$JQV")" = "$(jq -r .form_sha256 <<<"$s")" ] \
    || die "第 $(jq -r .n <<<"$s") 步「$(jq -r .title <<<"$s")」的整张表单和出计划时不一样（有人改了 pick 之外的字段）：这一步没发，重新出计划" 8
}
# full_check <改前全量读数（已脱敏）> <步 json>（回读之后）：和现在的全量读数（脱敏后）逐字段比，DIFF、outside、changes
full_check() {
  diff_json "$1" "$(mask_json "$RAW")"
  put diff "$DIFF" >/dev/null; put mc "$(jq -c '.may_change // null' <<<"$2")" >/dev/null
  outside="$(jq -cn --arg sec "$SECRET_RE" --slurpfile d "$TMPD/diff" --slurpfile mc "$TMPD/mc" "$JQ_MASK $JQ_DIFF"' if $mc[0] == null then [] else [$d[0][] | select(allowed($mc[0]) | not)] end')"
  changes="$(jq -c '[.[] | "\(.path)：\(.old) → \(.new)"] | if length > 60 then .[:60] + ["…还有 \(length - 60) 条"] else . end' <<<"$DIFF")"
  put ch "$changes" >/dev/null
}
outside_die() { # <步 json> <说明>
  die "第 $(jq -r .n <<<"$1") 步「$(jq -r .title <<<"$1")」$2，但全量读数里 may_change 之外的字段也变了：
$(lines "$outside" 20 | sed 's/^/  /')
已停；先 get 看清是这一步清掉的（请求体漏带字段：照记录里的「改前」补回）还是别人同时改的"
}

cmd_apply() {
  local confirmed=0
  case "$#" in
    1) ;;
    2) [ "$2" = --confirmed ] || die "apply <计划号> [--confirmed]" 64; confirmed=1 ;;
    *) die "apply <计划号> [--confirmed]" 64 ;;
  esac
  [[ "$1" =~ $id_re ]] || die "计划号不合格：$1" 64
  install -d -m 0700 "$dir"
  exec 9>"$dir/$1.lock"
  flock -n 9 || die "计划 $1 正有另一个 apply 在跑：等它结束，不并发" 1
  load_plan "$1"
  validate "$PLAN"
  local n i s st key m p b outside='[]' changes='[]' ok
  n="$(jq '.steps | length' <<<"$PLAN")"
  if [ "$(jq '[.[] | select(.state == "done")] | length' <<<"$PROG")" = "$n" ]; then
    say "计划 $ID 已经全部做完，没再发请求。记录：$dir/$ID.record.md"; exit 0
  fi
  # 计划里写的类只用来决定要不要 --confirmed；下面按当前的分类表重算，不信计划文件
  if [ "$confirmed" = 0 ] && jq -e '[.steps[] | select(.class != "free")] | length > 0' >/dev/null <<<"$PLAN"; then
    die "计划 $ID 有要 xiaobai 本人点的步骤（$(jq -r '[.steps[] | select(.class != "free") | .n] | map(tostring) | join("、")' <<<"$PLAN")）：什么都没做。照原样带上 --confirmed 再跑（计划号写字面值），由确认框等他点" 6
  fi
  for ((i = 0; i < n; i++)); do
    s="$(jq -c ".steps[$i]" <<<"$PLAN")"
    if refused "$s"; then die "第 $((i + 1)) 步一律拒绝（$WHY）：什么都没做" 5; fi
  done
  login
  whoami_admin
  # 先把没做完的每一步的现状都读一遍，核对没变、分类没变，再开始写
  for ((i = 0; i < n; i++)); do
    s="$(jq -c ".steps[$i]" <<<"$PLAN")"
    st="$(state_of $((i + 1)))"
    [ "$st" != done ] || continue
    read_state "$s"
    [ "$st" != outside ] || die "第 $((i + 1)) 步「$(jq -r .title <<<"$s")」上次做了，但全量读数里 may_change 之外的字段也变了（见记录 $dir/$ID.record.md）：脚本不再往下做。先核对那些字段：是这一步带出来的正常变化就把它加进 may_change、剩下的步骤重新出一份计划；是被清掉的就照记录里的「改前」补回" 1
    if [ "$st" = sending ]; then
      if [ "$(sha "$PICK")" != "$(jq -r .snapshot_sha256 <<<"$s")" ]; then
        # 上次发出后没等到结果：现状已变、且结果条件成立，就是做成了，不再发
        put resp null >/dev/null
        userjq '$r[0] as $response | ('"$(jq -r .after <<<"$s")"')' "$PICK" --slurpfile r "$TMPD/resp" || true
        if [ "$JQV" = true ]; then
          if jq -e 'has("may_change")' >/dev/null <<<"$s"; then
            # 上次发之前存下的全量基线：拿它核对这次读到的全量读数，越出 may_change 就记 outside
            jq -e --arg n $((i + 1)) '.[$n] | has("base")' >/dev/null <<<"$PROG" \
              || die "第 $((i + 1)) 步上次已发出，结果条件成立，但没有发之前的全量基线，核对不了别的字段有没有被清掉：脚本不往下做，先 get 和出计划时的现状逐字段比" 1
            full_check "$(jq -c --arg n $((i + 1)) '.[$n].base' <<<"$PROG")" "$s"
            if [ "$outside" != '[]' ]; then
              save_prog $((i + 1)) "$(jq -nc --arg a "$(mask_json "$PICK")" --slurpfile ch "$TMPD/ch" '{state: "outside", after: $a, changes: $ch[0]}')"
              outside_die "$s" "上次已发出、这次核对结果条件成立"
            fi
          else changes='[]'; put ch '[]' >/dev/null; fi
          save_prog $((i + 1)) "$(jq -nc --arg a "$(mask_json "$PICK")" --arg at "$(date -u +%FT%TZ)" --slurpfile ch "$TMPD/ch" '{state: "done", after: $a, at: $at, changes: $ch[0], note: "上次已发出，这次核对结果条件成立"}')"
          say "第 $((i + 1)) 步上次已经做成（结果条件成立），不再发"
          continue
        fi
        die "第 $((i + 1)) 步上次已发出，现在的现状既不是出计划时的、也不满足结果条件：什么都没再做，先 get 看清" 8
      fi
      if ! route_in replay_safe "$(jq -r .method <<<"$s")" "$(jq -r .path <<<"$s")" >/dev/null; then
        die "第 $((i + 1)) 步「$(jq -r .title <<<"$s")」上次发出后没等到结果，读到的现状看不出它生效没有，这条接口面板又不做幂等重放：脚本不再发。先核对它生效没有（get、后台审计、收件箱）：生效了就不用再做，没生效就把还没做的步骤重新出一份计划" 1
      fi
    fi
    [ "$(sha "$PICK")" = "$(jq -r .snapshot_sha256 <<<"$s")" ] \
      || die "第 $((i + 1)) 步「$(jq -r .title <<<"$s")」的现状和出计划时不一样（现在：$(short "$(mask_json "$PICK")" 200)）：什么都没做，重新出计划" 8
    form_ok "$s"
    classify "$s"
    [ "$CLS" != refuse ] || die "第 $((i + 1)) 步一律拒绝（$WHY）：什么都没做" 5
    [ "$CLS" = "$(jq -r .class <<<"$s")" ] || die "第 $((i + 1)) 步的分类变了（计划里是 $(jq -r .class <<<"$s")，现在是 $CLS）：什么都没做，重新出计划" 8
    [ "$CLS" = free ] || [ "$confirmed" = 1 ] || die "第 $((i + 1)) 步要本人点：带上 --confirmed" 6
  done
  APPLYING=1
  for ((i = 0; i < n; i++)); do
    s="$(jq -c ".steps[$i]" <<<"$PLAN")"
    [ "$(state_of $((i + 1)))" != done ] || continue
    m="$(jq -r .method <<<"$s")" p="$(jq -r .path <<<"$s")" b="$(jq -c '.body // empty' <<<"$s")"
    key="admin-op-$ID-$((i + 1))"
    # 发之前再读一次：它是这一步全量读数的基线（前面的步骤可能刚改过同一份读数），现状也再核一遍
    read_state "$s"
    [ "$(sha "$PICK")" = "$(jq -r .snapshot_sha256 <<<"$s")" ] \
      || die "第 $((i + 1)) 步「$(jq -r .title <<<"$s")」发出之前现状变了（现在：$(short "$(mask_json "$PICK")" 200)）：这一步没发，已停。pick 别取到前面步骤会改的东西" 8
    form_ok "$s"
    # 全量基线脱敏后存进进度：断线后重跑也拿它核对
    put base "$(mask_json "$RAW")" >/dev/null
    jq -e . "$TMPD/base" >/dev/null 2>&1 || put base null >/dev/null
    save_prog $((i + 1)) "$(jq -nc --arg b "$(jq -r .snapshot <<<"$s")" --slurpfile base "$TMPD/base" '{state: "sending", before: $b, base: $base[0]}')"
    api "$m" "$p" "$b" "$key"
    case "$HTTP_CODE" in
      2??) ;;
      4??) save_prog $((i + 1)) '{"state": "todo"}'
        die "第 $((i + 1)) 步「$(jq -r .title <<<"$s")」被拒：$m $p 回 HTTP $HTTP_CODE $(errmsg "$HTTP_BODY")。已停，后面的步骤没做" ;;
      *) die "第 $((i + 1)) 步「$(jq -r .title <<<"$s")」：$m $p 回 HTTP $HTTP_CODE $(errmsg "$HTTP_BODY")，做没做成不确定。已停，后面的步骤没做" ;;
    esac
    jq -c . >"$TMPD/resp" 2>/dev/null <<<"$HTTP_BODY" || echo null >"$TMPD/resp"
    read_state "$s"
    # 全量读数改前改后逐字段比，进记录；有 may_change 的，越出它的变化算没过（越出优先：不论结果条件成不成立都记 outside）
    full_check "$(cat "$TMPD/base")" "$s"
    ok=true; userjq '$r[0] as $response | ('"$(jq -r .after <<<"$s")"')' "$PICK" --slurpfile r "$TMPD/resp" || ok=false
    [ "$JQV" = true ] || ok=false
    if [ "$outside" != '[]' ]; then
      save_prog $((i + 1)) "$(jq -nc --arg a "$(mask_json "$PICK")" --slurpfile ch "$TMPD/ch" '{state: "outside", after: $a, changes: $ch[0]}')"
      outside_die "$s" "发出去了（HTTP $HTTP_CODE），结果条件$([ "$ok" = true ] && echo 成立 || echo 不成立)"
    fi
    if [ "$ok" != true ]; then
      save_prog $((i + 1)) "$(jq -nc --arg a "$(mask_json "$PICK")" --slurpfile ch "$TMPD/ch" '{after: $a, changes: $ch[0]}')"
      die "第 $((i + 1)) 步「$(jq -r .title <<<"$s")」发出去了（HTTP $HTTP_CODE），但回读不满足结果条件（现在：$(short "$(mask_json "$PICK")" 200)）。已停；这一步按「已发出、结果不确定」处理，先 get 看清"
    fi
    save_prog $((i + 1)) "$(jq -nc --arg a "$(mask_json "$PICK")" --arg at "$(date -u +%FT%TZ)" --slurpfile ch "$TMPD/ch" '{state: "done", after: $a, at: $at, changes: $ch[0]}')"
    say "$((i + 1)). $(jq -r .title <<<"$s")：做完（改前 $(short "$(jq -r .snapshot <<<"$s")" 160)；改后 $(short "$(mask_json "$PICK")" 160)）"
    say "   全量读数变了 $(jq length <<<"$DIFF") 处$(jq -r 'if has("may_change") then "（都在 may_change 里）" else "" end' <<<"$s")："
    lines "$DIFF" 20 | sed 's/^/     /'
  done
  APPLYING=''
  say "计划 $ID 全部做完。记录：$dir/$ID.record.md（贴进运维记录）"
}

cmd_show() {
  [ $# = 1 ] || die "show <计划号>" 64
  load_plan "$1"
  write_record
  cat "$dir/$ID.record.md"
}

cmd_list() {
  [ -d "$dir" ] || { say "还没有计划（$dir）"; return 0; }
  local f id g
  for f in "$dir"/*.json; do
    case "$f" in *.progress.json) continue ;; esac
    [ -f "$f" ] || continue
    id="$(basename "$f" .json)" g="$dir/$id.progress.json"
    [ -f "$g" ] || g="$(put empty '{}')"
    jq -r --arg id "$id" --slurpfile g "$g" \
      '"\($id)  \(.created_at)  \(.steps | length) 步（\([.steps[] | select(.class != "free")] | length) 步要本人点）  已做 \([$g[0][] | select(.state == "done")] | length)  \(.reason | .[0:60])"' "$f" \
      | jq -Rr --arg sec "$SECRET_RE" "$JQ_MASK mask_str"
  done
}

case "${1:-}" in
  get) shift; cmd_get "$@" ;;
  plan) shift; cmd_plan "$@" ;;
  apply) shift; cmd_apply "$@" ;;
  show) shift; cmd_show "$@" ;;
  list) shift; cmd_list "$@" ;;
  *) usage ;;
esac
