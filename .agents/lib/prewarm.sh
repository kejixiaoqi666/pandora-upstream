#!/usr/bin/env bash
# 预热构建与 lint 缓存（~/.cache/go-build、~/.cache/golangci-lint、前端 tsc 增量与 eslint 缓存）
# 和开发构建 panel/bin/pandora-dev，让 agent 第一次跑本地检查、起真面板时缓存是热的
# （orb 2 核实测：冷时 golangci-lint 全量 225 秒，热时 2 秒；全量连库测试冷 576 秒、热约 140 秒）。
#
# 由 .agents/setup 在前台跑（限时，见 setup 第 10 步），结果随项目快照留下，新 orb 一开始缓存就是热的。dev 有新提交后，
# 第一个新 orb 在旧快照上重跑 setup，只重编改到的部分（12-08 实测：缓存全冷 516 秒，差约一小时的 dev 提交 25 秒）。
# 到了限时没跑完的，setup 留下 ~/.cache/pandora-prewarm/pending，由 .agents/resume 在后台低优先级再跑一遍补完，跑完删掉。
# 四路并行在 4 GB 的 a1.small 上遇到大差异会被 OOM 杀掉，所以项目默认用 a1.medium（8 GB）。
# 同一个 HEAD 预热完记一笔（~/.cache/pandora-prewarm/done），重跑直接退出；已在跑时也直接退出（flock）。
# 日志：~/.cache/amp/logs/prewarm.log。手动补热：bash .agents/lib/prewarm.sh。PANDORA_PREWARM=0 时什么都不做（运维项目的 setup 不调它）。
# lint 的结果不看：有问题是代码的事，这里只要缓存；单项失败只记一行，不让 setup 失败。
set -uo pipefail
cd "$(dirname "$0")/../.."
[ "${PANDORA_PREWARM:-1}" = 0 ] && exit 0

state=$HOME/.cache/pandora-prewarm
mkdir -p "$state" "$HOME/.cache/amp/logs"
exec 9>"$state/lock"
flock -n 9 || exit 0
head=$(git rev-parse HEAD 2>/dev/null) || exit 0
[ "$(cat "$state/done" 2>/dev/null)" = "$head" ] && { rm -f "$state/pending"; exit 0; }

log=$HOME/.cache/amp/logs/prewarm.log
exec > >(tee -a "$log") 2>&1
echo "prewarm: $(date -u +%FT%TZ) 开始，HEAD $head"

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
rm -f "$state/pending" # 跑完一整遍（哪怕单项失败）就不再由 resume 重试
echo "prewarm: $(date -u +%FT%TZ) 结束"
