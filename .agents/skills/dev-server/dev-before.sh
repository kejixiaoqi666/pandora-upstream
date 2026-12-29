#!/usr/bin/env bash
# 改前对照：把某个旧提交的前端起成第二套 vite，接在同一个真面板上，同一份数据看改前改后（先跑 ensure-dev-server.sh）。
# 用法（仓库根）：bash .agents/skills/dev-server/dev-before.sh start <提交> [admin|customer]   # 缺省 admin
#               bash .agents/skills/dev-server/dev-before.sh stop
# - 旧代码检出在 /tmp/pandora-before（git worktree，分离头），node_modules 链到本仓库的，所以只适合依赖没变的提交。
# - 受管服务 admin-web-before（端口 5292）/ customer-web-before（5291），一键登录同 /__dev/login；日志进 .amp/in/dev.log。
# - 只换前端；面板、worker、库都是现在这套。改的是 Go 代码时，改前对照用 git stash 后重跑 ensure。
set -euo pipefail
root=$(git rev-parse --show-toplevel)
ports=$root/.amp/dev-ports.json
tree=/tmp/pandora-before
case ${1:-} in
  start)
    ref=${2:?要给提交}; side=${3:-admin}
    [ -f "$ports" ] || { echo "没有 $ports：先跑 ensure-dev-server.sh" >&2; exit 1; }
    case $side in
      admin) api=$(jq -r .admin "$ports"); port=5292 ;;
      customer) api=$(jq -r .public "$ports"); port=5291 ;;
      *) echo "第三个参数是 admin 或 customer" >&2; exit 2 ;;
    esac
    git -C "$root" cat-file -e "$ref^{commit}" 2>/dev/null || git -C "$root" fetch --quiet origin "$ref"
    git -C "$root" worktree remove --force "$tree" 2>/dev/null || rm -rf "$tree"
    git -C "$root" worktree add --detach "$tree" "$ref" >/dev/null
    ln -sfn "$root/panel/frontend/node_modules" "$tree/panel/frontend/node_modules"
    name=$side-web-before
    amp orb service stop "$name" >/dev/null 2>&1 || true
    amp orb service start "$name" --port "$port" --command "cd $tree/panel/frontend && PANDORA_API=http://127.0.0.1:$api PANDORA_DEV_LOG='$root/.amp/in/dev.log' npm run dev:$side -- --host 0.0.0.0 --port $port --strictPort --bypass-lock 2>&1 | sed -u 's/^/[$name] /' >> '$root/.amp/in/dev.log'" >/dev/null
    for _ in $(seq 60); do curl -sf "http://127.0.0.1:$port/__dev" >/dev/null && break; sleep 1; done
    curl -sf "http://127.0.0.1:$port/__dev" >/dev/null || { echo "$name 60 秒内没起来，看 .amp/in/dev.log" >&2; exit 1; }
    echo "$name：$(git -C "$tree" log -1 --format='%h %s')"
    echo "一键登录：http://127.0.0.1:$port/__dev/login（改后那套在 $(jq -r ".${side}_web" "$ports")）"
    ;;
  stop)
    for name in admin-web-before customer-web-before; do amp orb service stop "$name" >/dev/null 2>&1 || true; done
    git -C "$root" worktree remove --force "$tree" 2>/dev/null || true
    ;;
  *) sed -n '2,8p' "$0" >&2; exit 2 ;;
esac
