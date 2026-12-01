#!/usr/bin/env bash
# 把真面板的开发环境带到「能用」：数据基座（PG 18 + Redis）、开发构建 bin/pandora-dev、迁移与种子数据，
# 以及四个 orb 受管服务：pandora-serve、pandora-worker、customer-web、admin-web（vite，/v1 与 /__dev 代理到真面板）。
# 每个服务：健康就复用；端口在监听但不响应（卡死）就杀掉重起；没起就起；开发构建换了就重起 serve 与 worker。
# 端口写进 .amp/dev-ports.json，日志（含浏览器控制台，带 [browser]）都追加进 .amp/in/dev.log。说明见同目录 SKILL.md。
#
# 用法（在仓库根）：bash .agents/skills/dev-server/ensure-dev-server.sh [ensure|status|stop]
# 端口可用环境变量改：PANDORA_DEV_PUBLIC_PORT、PANDORA_DEV_ADMIN_PORT、PANDORA_DEV_GRPC_PORT、PANDORA_DEV_CHANNEL_PORT、
# PANDORA_DEV_WORKER_METRICS_PORT、PANDORA_DEV_CUSTOMER_WEB_PORT、PANDORA_DEV_ADMIN_WEB_PORT。
set -euo pipefail

die() {
  echo "ensure-dev-server: $*" >&2
  exit 1
}

# 只在仓库根跑：服务的 cwd、.amp/ 下的文件都按仓库根算，换个目录跑会把文件写错地方
self_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
if [ ! -f .agents/skills/dev-server/ensure-dev-server.sh ] || [ ! -f panel/go.mod ] || [ "$(pwd -P)" != "$(cd "$self_root" && pwd -P)" ]; then
  die "要在仓库根运行（现在在 $(pwd)）。先 cd $self_root 再跑：bash .agents/skills/dev-server/ensure-dev-server.sh"
fi

action=${1:-ensure}
case "$action" in ensure | status | stop) ;; *) die "不认识的子命令 $action（ensure | status | stop）" ;; esac

# shellcheck source=../../lib/orb.sh
. .agents/lib/orb.sh
is_orb && command -v amp >/dev/null || die "这里不是 Amp orb：这个脚本管的是 orb 的受管服务。本机开发在 panel/ 下 make up、make serve、make worker"
command -v jq >/dev/null || die "没有 jq"
[ -f panel/dev/.env ] || die "缺 panel/dev/.env：先跑 .agents/setup（它会生成），本机开发从 panel/dev/.env.example 复制"

root=$(pwd -P)
log="$root/.amp/in/dev.log"
ports_file="$root/.amp/dev-ports.json"
state="$root/panel/bin/.dev-server"
mkdir -p "$(dirname "$log")" "$state"

env_get() { sed -n "s/^$1=//p" panel/dev/.env | tail -n1; }
public=${PANDORA_DEV_PUBLIC_PORT:-9000}
admin=${PANDORA_DEV_ADMIN_PORT:-9001}
grpc=${PANDORA_DEV_GRPC_PORT:-9443}
channel=${PANDORA_DEV_CHANNEL_PORT:-9444}
worker_metrics=${PANDORA_DEV_WORKER_METRICS_PORT:-9102}
customer_web=${PANDORA_DEV_CUSTOMER_WEB_PORT:-5191}
admin_web=${PANDORA_DEV_ADMIN_WEB_PORT:-5192}
pg=$(env_get POSTGRES_PORT)
redis=$(env_get REDIS_PORT)

jq -n --argjson public "$public" --argjson admin "$admin" --argjson grpc "$grpc" --argjson channel "$channel" \
  --argjson worker_metrics "$worker_metrics" --argjson customer_web "$customer_web" --argjson admin_web "$admin_web" \
  --argjson postgres "${pg:-5433}" --argjson redis "${redis:-6380}" --arg log ".amp/in/dev.log" \
  '{public: $public, admin: $admin, grpc: $grpc, grpc_channel: $channel, worker_metrics: $worker_metrics,
    customer_web: $customer_web, admin_web: $admin_web, postgres: $postgres, redis: $redis, log: $log}' >"$ports_file.tmp"
mv "$ports_file.tmp" "$ports_file"

# ---- 服务表：名字、健康检查地址、在不在监听看的端口
names=(pandora-serve pandora-worker customer-web admin-web)
health_url() {
  case "$1" in
    pandora-serve) echo "http://127.0.0.1:$public/healthz http://127.0.0.1:$admin/healthz" ;;
    pandora-worker) echo "http://127.0.0.1:$worker_metrics/metrics" ;;
    # 前端除了页面能开，/__dev 还要经代理到真面板：vite 在跑但代理没挂上（比如 rebase 时它按半途的配置自行重启了）时，
    # /__dev 会落到 vite 自己的页面回落上，一键登录拿到的是空页面
    customer-web) echo "http://127.0.0.1:$customer_web/ http://127.0.0.1:$customer_web/__dev" ;;
    admin-web) echo "http://127.0.0.1:$admin_web/ http://127.0.0.1:$admin_web/__dev" ;;
  esac
}
main_port() {
  case "$1" in
    pandora-serve) echo "$public" ;;
    pandora-worker) echo "$worker_metrics" ;;
    customer-web) echo "$customer_web" ;;
    admin-web) echo "$admin_web" ;;
  esac
}
# 面板各进程的端口经环境变量给（viper 读 PANDORA_ 前缀），与 dev-ports.json 一致
panel_env="set -a && . ./dev/.env && set +a && export PANDORA_HTTP_PUBLIC_ADDR=127.0.0.1:$public PANDORA_HTTP_ADMIN_ADDR=127.0.0.1:$admin \
PANDORA_GRPC_NODE_ADDR=:$grpc PANDORA_GRPC_NODE_CHANNEL_ADDR=:$channel PANDORA_WORKER_METRICS_ADDR=127.0.0.1:$worker_metrics"
start_cmd() {
  # 去掉颜色码、每行加 [服务名] 前缀后追加进统一日志；sed -u 逐行刷出，grep 时不缺尾巴
  local tag="sed -u -e 's/\\x1b\\[[0-9;]*m//g' -e 's/^/[$1] /' >>'$log'"
  case "$1" in
    pandora-serve) echo "$panel_env && ./bin/pandora-dev serve 2>&1 | $tag" ;;
    pandora-worker) echo "$panel_env && ./bin/pandora-dev worker 2>&1 | $tag" ;;
    customer-web) echo "PANDORA_API=http://127.0.0.1:$public PANDORA_DEV_LOG='$log' npm run dev:customer -- --host 0.0.0.0 --port $customer_web --strictPort 2>&1 | $tag" ;;
    admin-web) echo "PANDORA_API=http://127.0.0.1:$admin PANDORA_DEV_LOG='$log' npm run dev:admin -- --host 0.0.0.0 --port $admin_web --strictPort 2>&1 | $tag" ;;
  esac
}
service_cwd() { case "$1" in pandora-*) echo panel ;; *) echo panel/frontend ;; esac; }

listening() { [ -n "$(ss -ltnH "sport = :$1" 2>/dev/null)" ]; }
healthy() {
  local u
  for u in $(health_url "$1"); do
    # /__dev 要 JSON：vite 只对要 HTML 的请求做页面回落，要 JSON 时没代理就是 404
    case "$u" in
      */__dev) curl -fsS -o /dev/null -m 3 -H 'Accept: application/json' "$u" 2>/dev/null || return 1 ;;
      *) curl -fsS -o /dev/null -m 3 "$u" 2>/dev/null || return 1 ;;
    esac
  done
}
listener_pids() { ss -ltnpH "sport = :$1" 2>/dev/null | grep -o 'pid=[0-9]*' | cut -d= -f2 | sort -u; }
# owned_by 判断进程是不是这个受管服务的：orb 受管服务的进程都在 systemd 单元 amp-svc-<名>.service 的 cgroup 里
owned_by() { grep -qF "/amp-svc-$2.service" "/proc/$1/cgroup" 2>/dev/null; }

# 停一个服务：先让受管服务停；还占着端口的进程只杀这个服务自己的（含被 SIGSTOP 冻住的），
# 别人的进程占着端口就报冲突退出，不碰它
stop_service() {
  local name=$1 port pid foreign=()
  port=$(main_port "$name")
  amp orb service stop "$name" >/dev/null 2>&1 || true
  for pid in $(listener_pids "$port"); do
    if owned_by "$pid" "$name"; then
      kill -CONT "$pid" 2>/dev/null || true
      kill -KILL "$pid" 2>/dev/null || true
    else
      foreign+=("$pid")
    fi
  done
  if [ ${#foreign[@]} -gt 0 ]; then
    die "$name：端口 :$port 被不属于它的进程占着（pid ${foreign[*]}：$(ps -o args= -p "${foreign[0]}" 2>/dev/null | cut -c1-80)），不动它。停掉那个进程，或设 PANDORA_DEV_*_PORT 换端口后重跑"
  fi
  for _ in $(seq 1 50); do listening "$port" || return 0; sleep 0.1; done
  die "$name：杀不掉占着 :$port 的进程（ss -ltnp 'sport = :$port' 看是谁）"
}

start_service() {
  local name=$1 expose=()
  case "$name" in
    customer-web) expose=(--portal --title "用户端（真面板）" --description "一键登录：打开 /__dev/login（user@example.test）；端口见 .amp/dev-ports.json") ;;
    admin-web) expose=(--portal --title "后台（真面板）" --description "一键登录：打开 /__dev/login（admin@example.test）；端口见 .amp/dev-ports.json") ;;
  esac
  amp orb service start "$name" --cwd "$(service_cwd "$name")" --port "$(main_port "$name")" \
    --command "$(start_cmd "$name")" "${expose[@]}" >/dev/null
}

wait_healthy() {
  local name=$1
  for _ in $(seq 1 120); do
    healthy "$name" && return 0
    sleep 0.5
  done
  echo "ensure-dev-server: $name 60 秒内没变健康，日志最后几行：" >&2
  grep -F "[$name]" "$log" | tail -n 20 >&2 || true
  exit 1
}

# 健康检查连失败两次（隔 2 秒）才算不健康，免得把刚起来、还在热身的服务当成卡死
probe() {
  local name=$1
  healthy "$name" && { echo healthy; return; }
  listening "$(main_port "$name")" || { echo down; return; }
  sleep 2
  healthy "$name" && { echo healthy; return; }
  listening "$(main_port "$name")" && echo stuck || echo down
}

if [ "$action" = status ]; then
  for name in "${names[@]}"; do printf '%-15s %s\n' "$name" "$(probe "$name")"; done
  echo "端口：$ports_file；日志：$log"
  exit 0
fi
if [ "$action" = stop ]; then
  for name in "${names[@]}"; do stop_service "$name"; echo "$name：已停"; done
  exit 0
fi

# ---- 1. 数据基座：orb 里叠覆盖配置（求快、跟着 docker 自启，.agents/lib/orb.sh），已健康时 up --wait 几乎不花时间
docker=(docker)
docker info >/dev/null 2>&1 || docker=(sudo docker)
"${docker[@]}" info >/dev/null 2>&1 || sudo systemctl start docker
dev_compose_args
(cd panel && "${docker[@]}" compose "${DEV_COMPOSE[@]}" up -d --wait --quiet-pull >/dev/null 2>&1) ||
  die "数据基座起不来：cd panel && sudo docker compose ${DEV_COMPOSE[*]} logs --tail=50"

# ---- 2. 开发构建（-tags dev 才有 /__dev 与 pandora dev 子命令），再迁移、灌种子（都可重复执行）
(cd panel && go build -tags dev -o bin/pandora-dev ./cmd/pandora)
(cd panel && set -a && . ./dev/.env && set +a && export PANDORA_LOG_LEVEL=warn && ./bin/pandora-dev migrate up >/dev/null && ./bin/pandora-dev dev seed)
bin_sum=$(sha256sum panel/bin/pandora-dev | cut -d' ' -f1)

# ---- 3. 四个服务
if [ ! -d panel/frontend/node_modules ]; then
  echo "ensure-dev-server: panel/frontend/node_modules 不在，跳过 customer-web、admin-web（先跑 .agents/setup，要项目 secret HUGEICONS_NPM_TOKEN）" >&2
  names=(pandora-serve pandora-worker)
fi
for name in "${names[@]}"; do
  st=$(probe "$name")
  if [ "$st" = healthy ] && [[ $name == pandora-* ]] && [ "$(cat "$state/$name.sha" 2>/dev/null)" != "$bin_sum" ]; then
    st=rebuilt
  fi
  case "$st" in
    healthy) echo "$name：健康，复用" ;;
    down) echo "$name：没起，启动" ;;
    stuck) echo "$name：端口 :$(main_port "$name") 在监听但不健康（不响应，或前端的 /__dev 没代理到真面板），杀掉重起" ;;
    rebuilt) echo "$name：开发构建换了，重起" ;;
  esac
  if [ "$st" != healthy ]; then
    stop_service "$name"
    start_service "$name"
    wait_healthy "$name"
    [[ $name == pandora-* ]] && echo "$bin_sum" >"$state/$name.sha"
  fi
done

echo
echo "就绪。端口：.amp/dev-ports.json；统一日志：.amp/in/dev.log（grep '\[pandora-serve\]'、'\[browser\]'）"
for name in customer-web admin-web; do
  f=".amp/portals/$name.json"
  [ -f "$f" ] && echo "$name 分享地址（Amp）：$(jq -r '.links[0].url' "$f")"
done
echo "一键登录：http://127.0.0.1:$customer_web/__dev/login（用户端）、http://127.0.0.1:$admin_web/__dev/login（后台）；自检：curl -s http://127.0.0.1:$public/__dev/preflight | jq"
