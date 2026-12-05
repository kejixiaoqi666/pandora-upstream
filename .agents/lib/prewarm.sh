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

# 先编开发构建（真面板要它），再并行三路：Go 测试包只编不链（go test -run '^$' 每次都重链 169 个测试二进制，
# 链接不进缓存）加 vet、golangci-lint（跑完一整遍才写缓存）、前端 tsc 与 eslint（命令与 verify skill「前端快循环」逐字一致）。
# lint 的结果不看：有问题是代码的事，这里只要缓存。
failed=0
run dev-build go build -tags dev -o bin/pandora-dev ./cmd/pandora || failed=1
pids=()
run tests sh -c "go list -test -export -deps ./... >/dev/null && go vet ./..." &
pids+=($!)
run lint sh -c "go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run ./... >/dev/null || [ \$? = 1 ]" &
pids+=($!)
if [ -x panel/frontend/node_modules/.bin/tsc ]; then
  run fe-tsc sh -c "cd frontend && npx --no-install tsc -p tsconfig.json --noEmit --incremental --tsBuildInfoFile node_modules/.cache/tsc/app.tsbuildinfo >/dev/null || [ \$? = 2 ]" &
  pids+=($!)
  run fe-eslint sh -c "cd frontend && npx --no-install eslint --cache --cache-location node_modules/.cache/eslint/ . >/dev/null || [ \$? = 1 ]" &
  pids+=($!)
fi
for p in "${pids[@]}"; do wait "$p" || failed=1; done
[ "$failed" = 0 ] && echo "$head" >"$state/done"
echo "prewarm: $(date -u +%FT%TZ) 结束"
