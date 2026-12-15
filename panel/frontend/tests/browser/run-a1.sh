#!/usr/bin/env bash
# 从工作树构建，只在临时目录嵌前端，不覆盖 panel/web 或复用开发库。
set -euo pipefail
umask 077
root=$(cd "$(dirname "$0")/../../../.." && pwd)
cd "$root/panel/frontend"
docker info >/dev/null
[[ -x node_modules/.bin/playwright ]] || { echo '请先在 panel/frontend 安装依赖（npm ci）' >&2; exit 1; }
tmp=$(mktemp -d "$PWD/node_modules/.a1.XXXXXXXX")
stack=$root/panel/deploy/run-smoke-stack.sh
export SMOKE_STATE=$tmp/state BROWSER_OUT=$tmp/browser NO_COLOR=1
unset FORCE_COLOR
cleanup() {
  bash "$stack" down "$SMOKE_STATE"
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

echo '构建面板与隔离冒烟栈'
npm run build >"$tmp/build.log" 2>&1 || { echo '前端构建失败，请单跑 npm run build' >&2; exit 1; }
mkdir -p "$tmp/panel/web"
cp -R ../{go.mod,go.sum,cmd,db,internal} "$tmp/panel/"
cp ../web/*.go "$tmp/panel/web/"
cp -R dist/{customer,admin} "$tmp/panel/web/"
ln -s "$root/nodeapi" "$root/pdnd" "$tmp/"
export PANDORA_SMOKE_PUBLIC_ADDR=127.0.0.1:19000 PANDORA_SMOKE_ADMIN_ADDR=127.0.0.1:19001 PANDORA_SMOKE_GRPC_ADDR=127.0.0.1:19443
bash "$stack" up "$tmp/panel" "$SMOKE_STATE" >"$tmp/stack.log" 2>&1 || { echo '冒烟栈启动失败，检查 Go、镜像和监听端口' >&2; exit 1; }
node tests/smoke/seed.ts "$SMOKE_STATE" >"$tmp/seed.log" 2>&1 || { echo '冒烟种子失败' >&2; exit 1; }

# 只认本轮 A1 的指定失败，启动失败、其他断言失败和没跑到都不算抓到故障。
run() {
  rm -f "$BROWSER_OUT/steps.jsonl"
  A1_FAULT=$1 node_modules/.bin/playwright test -c tests/browser/playwright.config.ts customer-buy.spec.ts -g 'A：新购' --trace off >"$tmp/test.log" 2>&1
}
run normal || { echo '正常购买路径失败，检查 Chromium 和 A 组测试' >&2; exit 1; }
grep -q '"id":"A1","ok":true' "$BROWSER_OUT/steps.jsonl"
echo '通过：页面注册、渠道付款、同单入账与权益、复制链接拉取和节点凭据'
reject() {
  if run "$1" || ! grep -Fq "\"id\":\"A1\",\"ok\":false,\"seen\":\"$2" "$BROWSER_OUT/steps.jsonl"; then
    echo "未命中预期断言：$1" >&2
    exit 1
  fi
  echo "已拦截 $1：$2"
}
reject address 'A1 复制地址拉取失败：404'
reject missing 'A1 权益份数'
reject duplicate 'A1 入账笔数'
reject foreign 'A1 节点凭据属于该份订阅'
