#!/usr/bin/env bash
# patrol.sh 的契约用例：把 patrol.sh 拷进沙箱仓库（假 connect.sh，根 AGENTS.md 用真的那份），PATH 里放假 ssh、amp、gh，不连生产、不查真线程。
# 管：
#   第一行是结论，退出码 0 没有要处理的、1 有、3 环境变量没进来、64 参数不对；
#   check.sh 退出 0、3 算正常，1 列异常、2 列采集失败，别的退出码与列不出条目都算问题，不当正常；
#   常驻线程名单取自根 AGENTS.md「常驻任务与自动化」，被归档、没钉住、查不到各报各的；
#   探测站 90 分钟没触发 release-watch 报停，读不到运行记录也报；
#   标签与 12-19 起的运行算出来的一样（12-20 生产上「节点在线」那条是 patrol-69907d9ec69e），24 小时内别的运行报过的不再算新；
#   报错分组每类标出有线程、无线程、没查成，查线程出错不当「无线程」（否则重复开修复线程）；
#   跑到结论就打卡（带名字与周期，地址不进命令行），打不上不改结论与退出码，环境没进来（退出 3）不打。
# PATROL_SH=<别的版本> 拿它对照跑。
set -uo pipefail
export LC_ALL=C.UTF-8
HERE="$(cd "$(dirname "$0")" && pwd -P)"
ROOT="$(cd "$HERE/../../.." && pwd -P)"
PS="${PATROL_SH:-$HERE/patrol.sh}"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
SB="$W/repo/.agents/skills/prod-ops"
mkdir -p "$W/bin" "$SB" "$W/repo/panel/deploy"
cp "$PS" "$SB/patrol.sh"
cp "$ROOT/AGENTS.md" "$W/repo/AGENTS.md"
echo '# 假 check.sh：内容经假 ssh 的 stdin 丢掉' >"$SB/check.sh"
echo '# 假 error-groups.sh' >"$W/repo/panel/deploy/error-groups.sh"
printf '#!/usr/bin/env bash\nexit "${FAKE_CONNECT_RC:-0}"\n' >"$SB/connect.sh"

# 假 ssh：命令里带 PANDORA_WINDOW_HOURS 的是报错分组，别的是 check.sh；命令记进 ssh.log
cat >"$W/bin/ssh" <<'EOF'
#!/usr/bin/env bash
cat >/dev/null
printf '%s\n' "$*" >>"$FAKE_LOG/ssh.log"
case "$*" in
  *PANDORA_WINDOW_HOURS*) printf '%s' "${FAKE_ERR_OUT:-}"; exit "${FAKE_ERR_RC:-0}" ;;
  *) printf '%s\n' "${FAKE_CHECK_OUT:-结论 正常}"; exit "${FAKE_CHECK_RC:-0}" ;;
esac
EOF
# 假 amp：只认 threads search <查询> --json。FAKE_ARCHIVED、FAKE_UNPINNED 是线程 ID，FAKE_LABELS 是「标签=线程 ID」，都用空格隔开
cat >"$W/bin/amp" <<'EOF'
#!/usr/bin/env bash
q="$3"
printf '%s\n' "$q" >>"$FAKE_LOG/amp.log"
[ -z "${FAKE_AMP_FAIL:-}" ] || { echo 'amp: network error' >&2; exit 1; }
[ -z "${FAKE_FAIL_LABEL:-}" ] || [[ "$q" != *"label:$FAKE_FAIL_LABEL"* ]] || { echo 'amp: network error' >&2; exit 1; }
[ -z "${FAKE_AMP_EMPTY:-}" ] || exit 0
has() { case " $2 " in *" $1 "*) return 0 ;; esac; return 1; }
one() { printf '[{"id":"%s","title":"宿主甲","updatedAt":"2026-12-20T00:00:00Z"}]\n' "$1"; }
id="$(grep -oE 'id:T-[0-9a-f-]+' <<<"$q" | cut -d: -f2)"
label="$(grep -oE 'label:[a-z0-9-]+' <<<"$q" | cut -d: -f2)"
if [ -n "$label" ]; then
  for kv in ${FAKE_LABELS:-}; do
    [ "${kv%%=*}" = "$label" ] && { one "${kv#*=}"; exit 0; }
  done
  echo '[]'
elif [[ "$q" == *"archived:false pinned:true"* ]]; then
  if has "$id" "${FAKE_ARCHIVED:-}" || has "$id" "${FAKE_UNPINNED:-}"; then echo '[]'; else one "$id"; fi
elif [[ "$q" == *"archived:true"* ]]; then
  if has "$id" "${FAKE_ARCHIVED:-}"; then one "$id"; else echo '[]'; fi
elif [[ "$q" == *"pinned:false"* ]]; then
  if has "$id" "${FAKE_UNPINNED:-}"; then one "$id"; else echo '[]'; fi
else
  echo '[]'
fi
EOF
# 假 gh：回最近一次 release-watch 的创建时间，FAKE_GH_AGE_MIN 分钟前
cat >"$W/bin/gh" <<'EOF'
#!/usr/bin/env bash
[ -z "${FAKE_GH_FAIL:-}" ] || { echo 'gh: HTTP 502' >&2; exit 1; }
[ -z "${FAKE_GH_NONE:-}" ] || { echo null; exit 0; }
date -u -d "-${FAKE_GH_AGE_MIN:-10} minutes" +%FT%TZ
EOF
# 假 curl：命令行参数记进 curl.log，标准输入（带地址的配置）记进 curl.stdin
cat >"$W/bin/curl" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$FAKE_LOG/curl.log"
cat >>"$FAKE_LOG/curl.stdin"
exit "${FAKE_CURL_RC:-0}"
EOF
chmod +x "$W/bin"/*
export PATH="$W/bin:$PATH" FAKE_LOG="$W" PATROL_OUT="$W/check.out"
export AMP_THREAD_ID=T-00000000-0000-0000-0000-00000000self PROD_SSH_HOST=prod.invalid PROD_RO_SSH_KEY=fake
unset AMP_CURRENT_THREAD_ID PROD_RO_SSH_KEY_FILE PANDORA_WINDOW_HOURS PATROL_CHECKIN_URL

run() { : >"$W/amp.log"; : >"$W/ssh.log"; : >"$W/curl.log"; : >"$W/curl.stdin"; OUT="$(bash "$SB/patrol.sh" "$@" 2>&1)"; RC=$?; }
expect() { # <用例> <退出码> <第一行里要有的字> [输出里要有的字…]
  local name="$1" rc="$2" head="$3" want
  shift 3
  if [ "$RC" != "$rc" ]; then echo "FAIL $name：退出码 $RC，要 $rc"; printf '%s\n' "$OUT" | tail -n 8; FAILED=1; return; fi
  grep -qF -- "$head" <<<"$(head -n 1 <<<"$OUT")" || { echo "FAIL $name：第一行没有「$head」"; printf '%s\n' "$OUT" | tail -n 8; FAILED=1; return; }
  for want in "$@"; do
    grep -qF -- "$want" <<<"$OUT" || { echo "FAIL $name：输出里没有「$want」"; printf '%s\n' "$OUT" | tail -n 8; FAILED=1; return; }
  done
  echo "ok   $name"
}
lines() { [ "$(grep -c . <<<"$OUT")" = "$2" ] || { echo "FAIL $1：输出 $(grep -c . <<<"$OUT") 行，要 $2 行"; printf '%s\n' "$OUT"; FAILED=1; }; }
TAB=$'\t'
NODE='节点在线：升级后 2 台就绪服务器掉线（超过 90 秒没心跳）；另有 1 台升级前就离线'
NODE_LABEL=patrol-69907d9ec69e # 12-20 生产上的运行给这一条算出并打上的标签
DATA='数据巡检：有违例（data-repair skill）：server_offline_long 1 自 2026-12-20 01:49:00.114572+00'
DATA_LABEL=patrol-e49bb63c7ad0
report() { printf '== 服务\n  [正常] readyz:9000：200\n  [异常] 不在结论一节里的不算\n== 结论\n'; printf -- '- %s\n' "$@"; echo "结论 异常"; }

# a. 一切正常：只有一行结论；常驻线程从真的根 AGENTS.md 里读出三个以上，逐个查了「没归档且钉住」
run
expect a.正常 0 "巡检兜底 " "：生产正常"
lines a.正常 1
HOSTS="$(grep -F 'archived:false pinned:true' "$W/amp.log" | grep -oE 'T-[0-9a-f-]+' | sort -u)"
[ "$(grep -c . <<<"$HOSTS")" -ge 3 ] || { echo "FAIL a：只查了 $(grep -c . <<<"$HOSTS") 个常驻线程，根 AGENTS.md 里至少三个"; FAILED=1; }
H1="$(head -n 1 <<<"$HOSTS")"

# b. check.sh 只差样本（退出 3）：照样正常
FAKE_CHECK_RC=3 FAKE_CHECK_OUT="$(report '[无样本] 接口 POST /v1/orders：升级后没有请求')" run
expect b.无样本 0 "：生产正常"

# c. check.sh 异常（退出 1）：每条 [异常] 一个问题，标签与生产上的运行一致；别的状态与结论一节以外的不算
FAKE_CHECK_RC=1 FAKE_CHECK_OUT="$(report "[异常] $DATA" '[无样本] 任务 order:expire：没有样本' "[异常] $NODE")" run
expect c.异常 1 "：2 个问题没报过（另有 0 个 24 小时内报过）" "问题${TAB}${NODE_LABEL}${TAB}新${TAB}[异常] $NODE" "问题${TAB}${DATA_LABEL}${TAB}新${TAB}[异常] $DATA"
lines c.异常 3

# d. 数字和括号里的内容变了还是同一个标签（3 台、120 秒）
FAKE_CHECK_RC=1 FAKE_CHECK_OUT="$(report '[异常] 节点在线：升级后 3 台就绪服务器掉线（超过 120 秒没心跳）；另有 12 台升级前就离线')" run
expect d.标签稳定 1 "：1 个问题没报过" "$NODE_LABEL"

# e. check.sh 采集失败（退出 2）：列 [采集失败] 的条目
FAKE_CHECK_RC=2 FAKE_CHECK_OUT="$(report '[采集失败] 节点在线：psql: error: connection failed' "[异常] $NODE")" run
expect e.采集失败 1 "：1 个问题没报过" "[采集失败] 节点在线：psql: error"
lines e.采集失败 2

# f. 退出 1 却列不出条目、别的退出码（ssh 断了是 255）：都是问题，不当正常
FAKE_CHECK_RC=1 FAKE_CHECK_OUT='结论 异常' run
expect f1.没有条目 1 "：1 个问题没报过" "check.sh 退出码 1 却没有列出条目"
FAKE_CHECK_RC=255 FAKE_CHECK_OUT='ssh: connect to host port 22: Connection timed out' run
expect f2.没跑完 1 "：1 个问题没报过" "check.sh 没跑完（退出码 255"

# g. 连不上：环境变量在就是问题；环境变量没进来是退出 3，叫运行先刷新环境
FAKE_CONNECT_RC=1 run
expect g1.连不上 1 "：1 个问题没报过" "巡检账号连不上"
PROD_SSH_HOST='' FAKE_CONNECT_RC=1 run
expect g2.没有环境变量 3 "amp orb restart-processes"

# h. 常驻线程被归档、没钉住、查不出来，各报各的并带线程链接
FAKE_ARCHIVED="$H1" run
expect h1.被归档 1 "：1 个问题没报过" "常驻线程被归档：宿主甲 https://ampcode.com/threads/$H1"
FAKE_UNPINNED="$H1" run
expect h2.没钉住 1 "：1 个问题没报过" "常驻线程没钉住：宿主甲 https://ampcode.com/threads/$H1"
FAKE_AMP_FAIL=1 run
expect h3.查线程出错 1 "个问题没报过" "读不到常驻线程状态：$H1"
FAKE_AMP_EMPTY=1 run
expect h4.查线程没答 1 "个问题没报过" "读不到常驻线程状态：$H1"

# i. 探测站：89 分钟不报，90 分钟报停；读不到运行记录也报
FAKE_GH_AGE_MIN=89 run
expect i1.探测站还在 0 "：生产正常"
FAKE_GH_AGE_MIN=91 run
expect i2.探测站停了 1 "：1 个问题没报过" "探测站可能停了：release-watch 已 9"
FAKE_GH_FAIL=1 run
expect i3.读不到运行 1 "：1 个问题没报过" "读不到 release-watch 的运行记录"
FAKE_GH_NONE=1 run
expect i4.没有运行 1 "：1 个问题没报过" "读不到 release-watch 的运行记录"

# j. 去重：别的运行 24 小时内带着同一标签就是报过；全报过退出 0，有一个没报过退出 1；只有本次运行自己带着标签不算报过
BOTH="$(report "[异常] $DATA" "[异常] $NODE")"
FAKE_CHECK_RC=1 FAKE_CHECK_OUT="$BOTH" FAKE_LABELS="$NODE_LABEL=T-aaaa $DATA_LABEL=T-bbbb" run
expect j1.都报过 0 "：问题都已报过（2 个）" "${NODE_LABEL}${TAB}已报过 T-aaaa${TAB}" "${DATA_LABEL}${TAB}已报过 T-bbbb${TAB}"
grep -qF "label:$NODE_LABEL after:1d" "$W/amp.log" || { echo "FAIL j1：去重没按「label:<标签> after:1d」查"; FAILED=1; }
FAKE_CHECK_RC=1 FAKE_CHECK_OUT="$BOTH" FAKE_LABELS="$NODE_LABEL=T-aaaa" run
expect j2.一新一旧 1 "：1 个问题没报过（另有 1 个 24 小时内报过）" "${NODE_LABEL}${TAB}已报过 T-aaaa${TAB}" "${DATA_LABEL}${TAB}新${TAB}"
FAKE_CHECK_RC=1 FAKE_CHECK_OUT="$BOTH" FAKE_LABELS="$NODE_LABEL=$AMP_THREAD_ID $DATA_LABEL=T-bbbb" run
expect j3.自己不算 1 "：1 个问题没报过（另有 1 个 24 小时内报过）" "${NODE_LABEL}${TAB}新${TAB}"

# k. 报错分组：没有输出就是没有新报错；有输出时每类标出线程；窗口缺省 2 小时
E1="新${TAB}服务端${TAB}4${TAB}0${TAB}err-0123456789ab${TAB}下单失败 boom"
E2="变多${TAB}前端${TAB}12${TAB}9${TAB}err-ba9876543210${TAB}TypeError: x is undefined${TAB}Chrome 12"
run errors
expect k1.没有新报错 0 "报错分组 " "：没有新报错"
lines k1.没有新报错 1
grep -qF 'PANDORA_WINDOW_HOURS=2 ' "$W/ssh.log" || { echo "FAIL k1：窗口缺省不是 2 小时"; FAILED=1; }
FAKE_ERR_OUT="$E1"$'\n'"$E2"$'\n' FAKE_LABELS='err-ba9876543210=T-fix1' run errors
expect k2.列出两类 1 "：列出 2 类" "无线程${TAB}$E1" "有线程 T-fix1${TAB}$E2"
lines k2.列出两类 3
# 工单补充：这批没转过时按原标签找原线程；转过的（自己的标签挂在线程上）认作有线程；原单没线程就是无线程
E3="新${TAB}工单${TAB}2${TAB}1${TAB}err-03fb55ea7dae${TAB}[工单] TK20261210-OLDSUPPL 类别=connect 补充至 2026-12-10T11:25:00Z${TAB}新图 2 张；原标签 err-ff7f2d854462"
FAKE_ERR_OUT="$E3"$'\n' FAKE_LABELS='err-ff7f2d854462=T-orig1' run errors
expect k2b.补充找原线程 1 "：列出 1 类" "原线程 T-orig1${TAB}$E3"
FAKE_ERR_OUT="$E3"$'\n' FAKE_LABELS='err-03fb55ea7dae=T-orig1 err-ff7f2d854462=T-orig1' run errors
expect k2c.补充已转过 1 "：列出 1 类" "有线程 T-orig1${TAB}$E3"
FAKE_ERR_OUT="$E3"$'\n' run errors
expect k2d.原单没线程 1 "：列出 1 类" "无线程${TAB}$E3"
grep -qF 'label:err-ff7f2d854462' "$W/amp.log" || { echo "FAIL k2d：没按原标签查"; FAILED=1; }
# 只有原标签查不成：不当「无线程」（否则原线程查不到时重复开线程）
FAKE_ERR_OUT="$E3"$'\n' FAKE_FAIL_LABEL=err-ff7f2d854462 run errors
expect k2e.原标签查不成 1 "：列出 1 类" "没查成${TAB}$E3"
FAKE_ERR_OUT="$E1"$'\n' FAKE_AMP_FAIL=1 run errors
expect k3.查线程出错 1 "：列出 1 类" "没查成${TAB}$E1"
FAKE_ERR_OUT="$E1"$'\n' FAKE_AMP_EMPTY=1 run errors
expect k3.查线程没答 1 "：列出 1 类" "没查成${TAB}$E1"
FAKE_ERR_RC=1 FAKE_ERR_OUT='' run errors
expect k4.脚本出错 1 "报错分组没有执行：error-groups.sh 退出码 1"
PANDORA_WINDOW_HOURS=6 run errors
grep -qF 'PANDORA_WINDOW_HOURS=6 ' "$W/ssh.log" || { echo "FAIL k5：PANDORA_WINDOW_HOURS 没传到面板机"; FAILED=1; }
PROD_SSH_HOST='' FAKE_CONNECT_RC=1 run errors
expect k6.没有环境变量 3 "amp orb restart-processes"

# m. 打卡：没配地址不打；配了就带名字与周期打一次，地址只走标准输入；有问题（退出 1）照打；打不上不改结论与退出码；退出 3 不打
CHECKIN='https://hb.invalid/run/0123456789abcdef0123456789abcdef'
run
[ ! -s "$W/curl.log" ] || { echo "FAIL m0：没配 PATROL_CHECKIN_URL 也调了 curl"; FAILED=1; }
PATROL_CHECKIN_URL="$CHECKIN" run
expect m1.巡检打卡 0 "：生产正常"
lines m1.巡检打卡 1
grep -q -- '--data job=patrol --data every=240$' "$W/curl.log" || { echo "FAIL m1：打卡没带 job=patrol、every=240：$(cat "$W/curl.log")"; FAILED=1; }
grep -qxF "url = \"$CHECKIN\"" "$W/curl.stdin" || { echo "FAIL m1：地址没经标准输入给 curl"; FAILED=1; }
! grep -qF 'hb.invalid' "$W/curl.log" || { echo "FAIL m1：打卡地址进了命令行"; FAILED=1; }
PATROL_CHECKIN_URL="$CHECKIN" FAKE_GH_AGE_MIN=91 run
expect m2.有问题照打 1 "：1 个问题没报过"
[ "$(grep -c . "$W/curl.log")" = 1 ] || { echo "FAIL m2：有问题时没打卡"; FAILED=1; }
PATROL_CHECKIN_URL="$CHECKIN" run errors
expect m3.报错分组打卡 0 "：没有新报错"
grep -q -- '--data job=errors --data every=360$' "$W/curl.log" || { echo "FAIL m3：打卡没带 job=errors、every=360：$(cat "$W/curl.log")"; FAILED=1; }
PATROL_CHECKIN_URL="$CHECKIN" FAKE_CURL_RC=22 run
expect m4.打不上 0 "：生产正常" "没打上卡"
PATROL_CHECKIN_URL="$CHECKIN" PROD_SSH_HOST='' FAKE_CONNECT_RC=1 run
expect m5.环境没进来不打 3 "amp orb restart-processes"
[ ! -s "$W/curl.log" ] || { echo "FAIL m5：退出 3 也打了卡"; FAILED=1; }
PATROL_CHECKIN_URL='https://hb.invalid/run/x" -o "/tmp/y' run
expect m6.地址带引号不发 0 "：生产正常" "不是 https 地址"
[ ! -s "$W/curl.log" ] || { echo "FAIL m6：带引号的地址也发了"; FAILED=1; }

# l. 参数不对：64
run nosuch
expect l.参数 64 ""

exit "$FAILED"
