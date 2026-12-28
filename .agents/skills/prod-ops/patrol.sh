#!/usr/bin/env bash
# 定时运行的确定步骤，一条命令出结论（prod-ops skill「定时巡检」）。在开发项目的 orb 里跑，只读：
#   patrol.sh            巡检兜底：巡检只读账号跑 check.sh、看常驻线程在不在、看探测站还活着没有
#   patrol.sh errors     报错分组的第 1 步：跑仓库里的 error-groups.sh（PANDORA_WINDOW_HOURS 缺省 2），给每类标出有没有线程
#
# 第一行是结论，照抄进回复：
#   巡检兜底 <北京时间>：生产正常 | 问题都已报过（N 个） | N 个问题没报过（另有 M 个 24 小时内报过）
#   报错分组 <北京时间>：没有新报错 | 列出 N 类
# 之后每个问题一行，Tab 分隔：
#   巡检：问题  <标签 patrol-12 位>  新|已报过 <线程 ID>  <文案>
#   报错：error-groups.sh 的原行，前面加一列「无线程」「有线程 <线程 ID,…>」或「没查成」（查线程出错，改用 find_thread 查这个标签）；
#     工单补充行自己的标签没有线程、补充列里的原标签有时是「原线程 <线程 ID,…>」
# 退出码：0 这一次没有要处理的（照抄第一行、归档本次运行）；1 有要处理的（照 skill 那一节接着做）；
#   3 环境变量还没进来（先 amp orb restart-processes，再重跑一次）；64 参数不对。
# 跑到结论就给探测站打一次卡（PATROL_CHECKIN_URL，开发项目的 secret；没配不打）：探测站两个周期没等到就报「没打卡」，
#   日程停了、宿主线程被归档、运行开不出来时才有人知道（tools/watch/runs.go）。退出码 3、64 不打。
# 不打印主机地址：check.sh 的全文留在 $PATROL_OUT（缺省 /tmp/patrol-check.out），这里只打「结论」一节的条目。
#
# 标签的算法与 12-19 起的运行相同（文案去掉开头的 [异常]、括号里的内容与数字后取 sha1 前 12 位），24 小时内报过的照旧认得出来。
# 常驻线程的名单只在根 AGENTS.md「常驻任务与自动化」一节，这里从那一节取线程 ID，不另抄一份。
set -uo pipefail
export LC_ALL=C.UTF-8
HERE="$(cd "$(dirname "$0")" && pwd -P)"
ROOT="$(cd "$HERE/../../.." && pwd -P)"
REPO="${PATROL_REPO:-shiheishan/pandora}"
OUT="${PATROL_OUT:-/tmp/patrol-check.out}"
# 两条日程各隔多少分钟跑一次，打卡时带给探测站。改日程的频率时改这里、patrol_test.sh 和 error-groups.md「每 6 小时轮询」
EVERY_PATROL_MIN=240
EVERY_ERRORS_MIN=360
WATCH_STALE_MIN=90 # 探测站每 30 分钟触发一次 release-watch，失败后 5 分钟重试；连着三次没触发才算停了
SELF="${AMP_THREAD_ID:-${AMP_CURRENT_THREAD_ID:-}}"
now_bj() { TZ=Asia/Shanghai date '+%m-%d %H:%M'; }

PROBLEMS=()
problem() { PROBLEMS+=("$1"); }
label_of() { printf '%s' "$1" | sed -E 's/^\[[^]]*\] //; s/（[^）]*）|\([^)]*\)|[0-9]+//g' | sha1sum | cut -c1-12; }

# 查线程：每个匹配的线程一行「ID<Tab>标题」；CLI 出错、什么都没答或答的不是 JSON 数组时返回非零
threads() {
  local out
  out="$(amp threads search "$1" --json 2>/dev/null)" || return 1
  [ -n "$out" ] || return 1
  jq -r 'if type == "array" then .[] | [.id, (.title // "")] | @tsv else error("not an array") end' <<<"$out" 2>/dev/null
}

connect() {
  local out rc=0
  out="$(bash "$HERE/connect.sh" ro 2>&1)" || rc=$?
  [ "$rc" = 0 ] && return 0
  if [ -z "${PROD_SSH_HOST:-}" ] || { [ -z "${PROD_RO_SSH_KEY:-}" ] && [ -z "${PROD_RO_SSH_KEY_FILE:-}" ]; }; then
    echo "环境里还没有 PROD_SSH_HOST 或 PROD_RO_SSH_KEY：先运行 amp orb restart-processes，再重跑本脚本一次"
    exit 3
  fi
  return 1
}

patrol() {
  local rc=0 line id ids found age created ts label state hit new=0 seen=0

  # 1. 生产：check.sh 的退出码 0、3（只差样本）是正常；1 时每条异常、2 时每条采集失败各算一个问题
  if ! connect; then
    problem "巡检账号连不上"
  else
    ssh prod-ro 'bash -s' <"$HERE/check.sh" >"$OUT" 2>&1 || rc=$?
    case "$rc" in
      0 | 3) ;;
      1 | 2)
        found=0
        while IFS= read -r line; do
          problem "${line#- }"
          found=1
        done < <(awk '/^== 结论$/ { f = 1; next } f' "$OUT" | grep -E "^- \[$([ "$rc" = 1 ] && echo 异常 || echo 采集失败)\] ")
        [ "$found" = 1 ] || problem "check.sh 退出码 $rc 却没有列出条目（输出在 $OUT）"
        ;;
      *) problem "check.sh 没跑完（退出码 $rc，输出在 $OUT）" ;;
    esac
  fi

  # 2. 常驻线程：归档会让线程上的日程与 webhook 一起停，没钉住的 7 天后机器被删
  ids="$(awk '/^## 常驻任务与自动化$/ { f = 1; next } f && /^#/ { exit } f' "$ROOT/AGENTS.md" | grep -oE 'T-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}' | awk '!seen[$0]++')"
  if [ -z "$ids" ]; then
    problem "读不出常驻线程名单（根 AGENTS.md「常驻任务与自动化」）"
  else
    while IFS= read -r id; do
      if ! hit="$(threads "id:$id archived:false pinned:true")"; then
        problem "读不到常驻线程状态：$id"
      elif [ -z "$hit" ]; then
        if hit="$(threads "id:$id archived:true")" && [ -n "$hit" ]; then
          problem "常驻线程被归档：$(cut -f2 <<<"$hit") https://ampcode.com/threads/$id"
        elif hit="$(threads "id:$id pinned:false")" && [ -n "$hit" ]; then
          problem "常驻线程没钉住：$(cut -f2 <<<"$hit") https://ampcode.com/threads/$id"
        else
          problem "读不到常驻线程状态：$id"
        fi
      fi
    done <<<"$ids"
  fi

  # 3. 探测站：它停了，外部探测、生产机失联告警、新报错叫醒、发版的时钟一起停，而它自己发不出告警。
  #    它每 30 分钟触发一次 release-watch，最近一次运行的时间就是它还在转、还能出网的证据
  created="$(gh run list --repo "$REPO" --workflow release-watch.yml --limit 1 --json createdAt --jq '.[0].createdAt' 2>/dev/null)" || created=""
  ts=""
  [[ ! "$created" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T ]] || ts="$(date -d "$created" +%s 2>/dev/null)" || ts=""
  if [ -z "$ts" ]; then
    problem "读不到 release-watch 的运行记录（看不出探测站还在不在转）"
  else
    age=$(( ($(date +%s) - ts) / 60 ))
    [ "$age" -lt "$WATCH_STALE_MIN" ] || problem "探测站可能停了：release-watch 已 $age 分钟没有新运行（探测站每 30 分钟触发一次）"
  fi

  # 4. 去重：24 小时内有别的运行带着同一个标签就是报过；查线程出错时当没报过（宁可多报一次）
  local rows=()
  for line in ${PROBLEMS[@]+"${PROBLEMS[@]}"}; do
    label="patrol-$(label_of "$line")"
    state="新"
    if hit="$(threads "label:$label after:1d")"; then
      hit="$(cut -f1 <<<"$hit" | grep -vxF "${SELF:-none}" | head -n 1)"
      [ -z "$hit" ] || state="已报过 $hit"
    fi
    case "$state" in 新) new=$((new + 1)) ;; *) seen=$((seen + 1)) ;; esac
    rows+=("问题"$'\t'"$label"$'\t'"$state"$'\t'"$line")
  done

  if [ "${#PROBLEMS[@]}" = 0 ]; then
    echo "巡检兜底 $(now_bj)：生产正常"
    return 0
  fi
  if [ "$new" = 0 ]; then
    echo "巡检兜底 $(now_bj)：问题都已报过（$seen 个）"
  else
    echo "巡检兜底 $(now_bj)：$new 个问题没报过（另有 $seen 个 24 小时内报过）"
  fi
  printf '%s\n' "${rows[@]}"
  [ "$new" = 0 ]
}

errors() {
  local out rc=0 line label orig hit n=0
  if ! connect; then
    echo "报错分组没有执行：巡检账号连不上"
    return 1
  fi
  out="$(ssh prod-ro "PANDORA_WINDOW_HOURS=${PANDORA_WINDOW_HOURS:-2} bash -s" <"$ROOT/panel/deploy/error-groups.sh" 2>/tmp/patrol-errors.err)" || rc=$?
  if [ "$rc" != 0 ]; then
    echo "报错分组没有执行：error-groups.sh 退出码 $rc（stderr 在 /tmp/patrol-errors.err）"
    return 1
  fi
  if [ -z "$out" ]; then
    echo "报错分组 $(now_bj)：没有新报错"
    return 0
  fi
  n="$(grep -c . <<<"$out")"
  echo "报错分组 $(now_bj)：列出 $n 类"
  while IFS= read -r line; do
    label="$(cut -f5 <<<"$line")"
    # 工单补充行另带这张单的原标签：自己的标签没有线程（这批补充还没转过）时，按原标签找原来的线程
    orig=""
    [[ "$(cut -f7 <<<"$line")" =~ (^|；)原标签\ (err-[0-9a-f]{12})$ ]] && orig="${BASH_REMATCH[2]}"
    if ! [[ "$label" =~ ^err-[0-9a-f]{12}$ ]] || ! hit="$(threads "label:$label")"; then
      printf '没查成\t%s\n' "$line"
    elif [ -n "$hit" ]; then
      printf '有线程 %s\t%s\n' "$(cut -f1 <<<"$hit" | paste -sd, -)" "$line"
    elif [ -z "$orig" ]; then
      printf '无线程\t%s\n' "$line"
    elif ! hit="$(threads "label:$orig")"; then
      printf '没查成\t%s\n' "$line"
    elif [ -n "$hit" ]; then
      printf '原线程 %s\t%s\n' "$(cut -f1 <<<"$hit" | paste -sd, -)" "$line"
    else
      printf '无线程\t%s\n' "$line"
    fi
  done <<<"$out"
  return 1
}

# 打卡：地址里带令牌，经 curl 的标准输入配置传，不进命令行。打不上只在 stderr 留一句，不改结论与退出码
checkin() { # <名字> <该每隔几分钟来一次>
  local url="${PATROL_CHECKIN_URL:-}"
  [ -n "$url" ] || return 0
  if ! [[ "$url" =~ ^https://[A-Za-z0-9./_~%:-]+$ ]]; then
    echo "没打卡：PATROL_CHECKIN_URL 不是 https 地址" >&2
    return 0
  fi
  printf 'url = "%s"\n' "$url" | curl -sS -f -m 10 --retry 2 -o /dev/null -K - --data "job=$1" --data "every=$2" 2>/dev/null ||
    echo "没打上卡（连着两个周期打不上，探测站会报这条日程没打卡）" >&2
}

case "${1:-}" in
  '')
    patrol
    rc=$?
    checkin patrol "$EVERY_PATROL_MIN"
    exit "$rc"
    ;;
  errors)
    errors
    rc=$?
    checkin errors "$EVERY_ERRORS_MIN"
    exit "$rc"
    ;;
  *) sed -n '2,4p' "$0" >&2; exit 64 ;;
esac
