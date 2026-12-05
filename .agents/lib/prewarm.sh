#!/usr/bin/env bash
# orb 里在后台预热构建与 lint 缓存（~/.cache/go-build、~/.cache/golangci-lint、前端 tsc 增量与 eslint 缓存）
# 和开发构建 panel/bin/pandora-dev，让 agent 第一次跑本地检查、起真面板时缓存是热的
# （orb 2 核实测：冷时 golangci-lint 全量 225 秒，热时 2 秒；全量连库测试冷 576 秒、热约 140 秒）。
#
# 由 .agents/resume 放到后台跑（nice 19、ionice idle），不挡 agent 开工；以前在 .agents/setup 里前台跑，
# 快照过期时新线程要多等 4 分钟（12-05 实测：setup 共 370 秒，其中预热 234 秒、开发构建 111 秒）。
# 同一个 HEAD 预热完记一笔（~/.cache/pandora-prewarm/done），再睡醒不重跑；已在跑时直接退出（flock）。
# 日志：~/.cache/amp/logs/prewarm.log。手动补热：bash .agents/lib/prewarm.sh（前台跑，跑完才返回）。
# PANDORA_PREWARM=0 时什么都不做。
set -uo pipefail
cd "$(dirname "$0")/../.."
[ "${PANDORA_PREWARM:-1}" = 0 ] && exit 0

state=$HOME/.cache/pandora-prewarm
mkdir -p "$state" "$HOME/.cache/amp/logs"
exec 9>"$state/lock"
flock -n 9 || exit 0
head=$(git rev-parse HEAD 2>/dev/null) || exit 0
[ "$(cat "$state/done" 2>/dev/null)" = "$head" ] && exit 0

log=$HOME/.cache/amp/logs/prewarm.log
exec >>"$log" 2>&1
echo "prewarm: $(date -u +%FT%TZ) 开始，HEAD $head"
renice -n 19 -p $$ >/dev/null
ionice -c 3 -p $$ 2>/dev/null || true

run() { # run <名字> <命令…>：在 panel/ 下跑，打印耗时；失败只记一行
  local name=$1 s=$SECONDS rc=0
  shift
  (cd panel && "$@") >"$state/$name.log" 2>&1 || rc=$?
  if [ "$rc" = 0 ]; then
    echo "prewarm: $name $((SECONDS - s))s"
  else
    echo "prewarm: $name 退出码 $rc（$((SECONDS - s))s）：$(tail -1 "$state/$name.log")"
  fi
  return "$rc"
}

# 让路：看门狗每秒看一次本次预热之外有没有人在跑同类重活（按进程祖先认，不是 $$ 的子孙就算别人）：
# - 别人在跑 golangci-lint：停掉预热里 lint 以外的任务，预热的 lint 照跑；手动的 lint 按 .golangci.yml 的
#   allow-serial-runners 排队等它，接着用热缓存几秒出结果（同一遍分析不做两次）。
# - 别人在跑 go（build、test、vet）或前端 tsc、eslint、vitest、knip：停掉全部预热任务。
# 停掉是杀进程（连同子孙），不是暂停：暂停的进程不放内存，4 GB 的 orb 上会和手动检查一起被 OOM（12-05 实测可用内存跌到 323 MiB）。
# 被停的任务等别人跑完再整轮补一遍：Go 缓存按包落盘，已编完的不重编；tsc、eslint 冷跑也只要几十秒。
# dev 服务（vite、pandora-dev serve）不算重活，不让路。
jobs_file=$state/jobs
yielded=$state/yielded
foreign() { # 打印「lint other」：别人在跑 golangci-lint、别人在跑别的重活，各 0 或 1
  # 按进程名认，不按命令行文字认（agent 的 shell 命令行里提到 golangci-lint 不算）；golangci-lint 与它起的 go list
  # 算 lint，go run 拉起 golangci-lint 的那个 go 也算 lint
  ps -eo pid=,ppid=,comm=,args= | awk -v root=$$ '
    { pid = $1; parent[pid] = $2; comm[pid] = $3; $1 = $2 = $3 = ""; args[pid] = $0 }
    END {
      lint = other = 0
      for (p in comm) {
        islint = (comm[p] == "golangci-lint" || (comm[p] == "go" && args[p] ~ /golangci-lint/))
        q = p
        while (q > 1 && q != root) { q = parent[q]; if (comm[q] == "golangci-lint") islint = 1 }
        if (q == root) continue
        if (islint) { if (comm[p] == "golangci-lint") lint = 1 }
        else if (comm[p] == "go") other = 1
        else if (comm[p] == "node" && args[p] ~ /(tsc |eslint|vitest|knip)/) other = 1
      }
      print lint, other
    }'
}
killtree() { # killtree <pid>：杀掉一个任务和它的全部子孙
  local pids
  pids=$(ps -eo pid=,ppid= | awk -v root="$1" '
    { parent[$1] = $2 }
    END { for (p in parent) { q = p; while (q > 1 && q != root) q = parent[q]; if (q == root) print p } }')
  # shellcheck disable=SC2086 # 要按空白拆成多个 pid
  [ -n "$pids" ] && kill -TERM $pids 2>/dev/null
}
watchdog() {
  local lint other name pid
  while sleep 1; do
    read -r lint other < <(foreign)
    [ $((lint + other)) = 0 ] && continue
    while read -r name pid; do
      [ "$lint" = 1 ] && [ "$other" = 0 ] && [ "$name" = lint ] && continue
      kill -0 "$pid" 2>/dev/null || continue
      [ -f "$yielded" ] || echo "prewarm: $(date -u +%T) 有人在跑本地检查，停掉预热任务让路"
      touch "$yielded"
      killtree "$pid"
    done <"$jobs_file"
  done
}
start() { # start <名字> <命令…>：后台起一个任务，记下 pid
  run "$@" &
  echo "$1 $!" >>"$jobs_file"
  pids+=($!)
}

# 先编开发构建（真面板要它），再并行三路：Go 测试包只编不链（go test -run '^$' 每次都重链 169 个测试二进制，
# 链接不进缓存）加 vet、golangci-lint（跑完一整遍才写缓存）、前端 tsc 与 eslint（命令与 verify skill「前端快循环」逐字一致）。
# lint 的结果不看：有问题是代码的事，这里只要缓存。被让路打断的，等本地检查都结束（连续 10 秒没有）再整轮补，最多 3 轮。
watchdog &
wd=$!
for round in 1 2 3; do
  rm -f "$yielded"
  : >"$jobs_file"
  failed=0
  pids=()
  start dev-build go build -tags dev -o bin/pandora-dev ./cmd/pandora
  wait "${pids[0]}" || failed=1
  pids=()
  start tests sh -c "go list -test -export -deps ./... >/dev/null && go vet ./..."
  start lint sh -c "go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run ./... >/dev/null || [ \$? = 1 ]"
  if [ -x panel/frontend/node_modules/.bin/tsc ]; then
    start fe-tsc sh -c "cd frontend && npx --no-install tsc -p tsconfig.json --noEmit --incremental --tsBuildInfoFile node_modules/.cache/tsc/app.tsbuildinfo >/dev/null || [ \$? = 2 ]"
    start fe-eslint sh -c "cd frontend && npx --no-install eslint --cache --cache-location node_modules/.cache/eslint/ . >/dev/null || [ \$? = 1 ]"
  fi
  for p in "${pids[@]}"; do wait "$p" || failed=1; done
  : >"$jobs_file"
  [ -f "$yielded" ] || break
  failed=1
  quiet=0
  while [ "$quiet" -lt 10 ]; do
    sleep 1
    if [ "$(foreign)" = "0 0" ]; then quiet=$((quiet + 1)); else quiet=0; fi
  done
  [ "$round" -lt 3 ] && echo "prewarm: $(date -u +%T) 本地检查跑完了，补第 $((round + 1)) 轮"
done
kill "$wd" 2>/dev/null
[ "$failed" = 0 ] && echo "$head" >"$state/done"
echo "prewarm: $(date -u +%FT%TZ) 结束"
