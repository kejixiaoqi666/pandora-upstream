#!/usr/bin/env bash
# 一次性 PG18 + Redis 共用一个只有回环的网络。测试在独立用户、挂载、PID 空间运行。
set -euo pipefail
root=$(git rev-parse --show-toplevel)
here=$root/tests/node-upgrade
[[ $PWD == "$root" ]] || { echo '请在仓库根目录运行' >&2; exit 1; }
# nsenter 只认本机 PID，创建、查询和清理容器都不能跟随调用者的远端 context。
unset DOCKER_CONTEXT DOCKER_TLS DOCKER_TLS_VERIFY DOCKER_CERT_PATH DOCKER_CONFIG
export DOCKER_HOST=unix:///var/run/docker.sock
if ! docker info >/dev/null 2>&1 && ! id -nG | grep -qw docker && getent group docker | grep -qw "$(id -un)"; then
  exec sg docker -c 'bash tests/node-upgrade/run.sh'
fi
docker info >/dev/null
# 默认演练由面板收敛下发：等第一拍（serve 起来两分钟后）、撤回后再看一拍、停流后再跨两拍，给它更长的时限
limit=300
# 排空演练要等缩短后的硬上限（两次各 90 秒）和停流后的计费对账
case ${UPGRADE_DRILL:-normal} in faults|rapid) ;; normal) limit=780 ;; drain) limit=900 ;; *) exit 64 ;; esac
umask 077
mkdir -p "$root/.amp/in/orb-backup"
work=$(mktemp -d "$root/.amp/in/orb-backup/upgrade.XXXXXXXX")
pg='' redis=''
cleanup() {
  local failed=0
  if [[ -n $redis ]]; then docker rm -fv "$redis" >/dev/null || failed=1; fi
  if [[ -n $pg ]]; then docker rm -fv "$pg" >/dev/null || failed=1; fi
  rm -rf -- "$work" || failed=1
  if (( failed )); then exit 1; fi
}
trap cleanup EXIT
export TMPDIR=$work
# 与发布包一样静态编译（pdnd/release/build.sh、面板的发布构建都是 CGO_ENABLED=0）；CI 共用的 panel-build 缓存也按这个参数存，
# 开着 CGO 编时几乎每个包都对不上缓存，构建从十几秒变成两分钟
export CGO_ENABLED=0
python3 -B "$here/test_check.py"
go -C "$root/panel" build -o "$work/pandora" ./cmd/pandora
node "$here/build.mjs" "$work"
pg=$(docker run --rm -d --network none -e POSTGRES_DB=pandora_upgrade_e2e -e POSTGRES_HOST_AUTH_METHOD=trust postgres:18-alpine)
redis=$(docker run --rm -d --network "container:$pg" redis:8-alpine)
pid=$(docker inspect -f '{{.State.Pid}}' "$pg")
[[ $pid -gt 1 ]]
# 只用 sudo 进入一次性容器的网络，执行仓库代码前恢复调用者的身份并清空环境。
sudo -n nsenter -t "$pid" -n --setgid "$(id -g)" --setuid "$(id -u)" \
  /usr/bin/env -i PATH=/usr/bin:/bin HOME=/mnt TMPDIR=/mnt DOCKER_HOST="$DOCKER_HOST" \
  timeout -k 5 "$limit" unshare -Urmpf --mount-proc bash "$here/stack.sh" "$work" "$pg" "${UPGRADE_DRILL:-normal}"
