#!/usr/bin/env bash
# 性能闸门的本机入口：把机上脚本传到测试机、按提交构建、后台跑一次完整测量、取回结果、对比。
#
# 用法：
#   gate.sh setup                       （只本机模式）起数据基座、取工具、建闸门的库与管理员（见 README「本机模式」）
#   gate.sh check | seed | snapshot     机上一次性准备（见 README）
#   gate.sh build <提交>                 在测试机上构建这个提交的 pandora（git archive 的 panel/ 与 nodeapi/，不传别的）
#   gate.sh run <label> <提交>           构建 → 测试机后台跑一次（约 30 分钟）→ 等完 → 取回到结果目录
#                                        GATE_PULL_RATES / GATE_PULL_SECS / GATE_IDLE_SECS / GATE_SETTLE_SECS / GATE_RECONNECTS 可覆盖场景参数；
#                                        GATE_PPROF=1 是诊断运行：serve 开 pprof，每个窗口结束取堆剖析到 <结果>/pprof/，不拿来比
#   gate.sh wait <label> | fetch <label>
#   gate.sh compare <基线> <候选> [--aa <基线第二遍>] [--target <指标前缀>]
#
# 测试机用 ssh 别名指定：环境变量 GATE_HOST，或 GATE_ENV 指向的文件里的 GATE_HOST=…（仓库里不写机器）。
# GATE_HOST=local 是本机模式：不经 ssh，经 sudo 在当前机器上跑（Amp orb、GitHub runner），面板侧绑 0-1 号核，
# 造数、压测、编排绑其余的核。
# 结果目录缺省是仓库根的 .tmp-perf-gate/panel/（被 git 忽略），用 GATE_OUT 改。
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
top=$(git -C "$here" rev-parse --show-toplevel)
env_file=${GATE_ENV:-}
if [ -z "${GATE_HOST:-}" ] && [ -n "$env_file" ] && [ -f "$env_file" ]; then
  GATE_HOST=$(awk -F= '$1 == "GATE_HOST" { sub(/^[^=]*=/, ""); v = $0 } END { print v }' "$env_file")
fi
OUT=${GATE_OUT:-$top/.tmp-perf-gate/panel}
R=/root/gate

die() { echo "gate.sh: $*" >&2; exit 1; }
# 机上输出里万一带后台路径前缀，先打码再显示
mask() { sed -E 's#/ops_[0-9a-f]+#/ops_<隐去>#g'; }
host() { [ -n "${GATE_HOST:-}" ] || die "没设 GATE_HOST（或 GATE_ENV 指向的文件里没有）"; echo "$GATE_HOST"; }
is_local() { [ "$(host)" = local ]; }
rsh() {
  if is_local; then
    sudo -n env GATE_LAYOUT=local bash -c "$*"
  else
    ssh -o BatchMode=yes "$(host)" "$@"
  fi
}
# put <机上目录> <文件>...
put() {
  local dest=$1
  shift
  if is_local; then
    sudo -n cp "$@" "$dest"
  else
    scp -q "$@" "$(host):$dest"
  fi
}
# bg <单元名> <命令>：在机上后台跑一条长命令（ssh 断了也不影响）。本机模式放进临时单元，绑面板侧以外的核
bg() {
  local unit=$1 cmd=$2 n
  if is_local; then
    n=$(nproc --all)
    [ "$n" -ge 4 ] || die "本机模式要至少 4 个核（面板侧占 0-1）"
    sudo -n systemd-run --unit="$unit" --collect --quiet -p "AllowedCPUs=2-$((n - 1))" -p LimitNOFILE=1048576 \
      --setenv=GATE_LAYOUT=local bash -c "$cmd"
  else
    ssh -n -o BatchMode=yes "$(host)" "setsid -f bash -c $(printf '%q' "$cmd") < /dev/null"
  fi
}

push() {
  rsh "mkdir -p $R/tools/k6 $R/tools/sql $R/src $R/runs $R/logs $R/bin"
  put "$R/tools/" "$here/remote.sh" "$here/collect.py" "$here/../access_stats.py"
  put "$R/tools/k6/" "$here"/../k6/*.js
  put "$R/tools/sql/" "$here"/../sql/*.sql
}

# 本机模式的工具：k6 取钉住版本的官方二进制并核对 SHA-256，perfseed、nodesim 用当前工作区编
K6_VERSION=v2.4.0
K6_SHA256=5a5ecf23529ccf93135bc7e5b0c1cd5126ecf5f2672e22eed1556a0ab74abb87

setup_local() {
  is_local || die "setup 只用于 GATE_HOST=local；测试机按 README「测试机的前提」准备"
  local bin=$OUT/bin tmp sha
  mkdir -p "$bin"
  if [ ! -x "$bin/k6-$K6_VERSION" ]; then
    tmp=$(mktemp -d)
    curl -fsSL -o "$tmp/k6.tgz" "https://github.com/grafana/k6/releases/download/$K6_VERSION/k6-$K6_VERSION-linux-amd64.tar.gz"
    echo "$K6_SHA256  $tmp/k6.tgz" | sha256sum -c --quiet || die "k6 校验和不符"
    tar -C "$tmp" -xzf "$tmp/k6.tgz"
    mv "$tmp/k6-$K6_VERSION-linux-amd64/k6" "$bin/k6-$K6_VERSION"
    rm -rf "$tmp"
  fi
  (cd "$top/panel" && CGO_ENABLED=0 GOFLAGS='' go build -mod=readonly -o "$bin/perfseed" ./tools/perfseed)
  (cd "$top/pdnd" && CGO_ENABLED=0 GOFLAGS='' go build -mod=readonly -o "$bin/nodesim" ./release/nodesim)
  command -v redis-cli >/dev/null || sudo -n apt-get install -y -qq redis-tools >/dev/null
  # 数据基座：panel/dev 的 compose 与 .env（与 make up 相同）
  [ -s "$top/panel/dev/.env" ] || die "缺 panel/dev/.env（从 .env.example 复制后填）"
  sudo -n docker compose -f "$top/panel/dev/docker-compose.yml" --env-file "$top/panel/dev/.env" up -d --wait
  push
  rsh "mkdir -p -m 700 $R/etc"
  sudo -n install -m 0600 "$top/panel/dev/.env" "$R/etc/dev.env"
  sudo -n install -m 0755 "$bin/k6-$K6_VERSION" "$R/bin/k6"
  sudo -n install -m 0755 "$bin/perfseed" "$bin/nodesim" "$R/bin/"
  sha=$(sha12 HEAD)
  build "$sha"
  rsh "bash $R/tools/remote.sh setup $sha" 2>&1 | mask
}

sha12() { git -C "$top" rev-parse --verify "$1^{commit}" | cut -c1-12; }

build() {
  local ref=${1:?用法: build <提交>} sha
  sha=$(sha12 "$ref")
  if rsh "test -x $R/bin/pandora-$sha"; then
    echo "build: 测试机上已有 pandora-$sha"
    return 0
  fi
  if is_local; then
    # 本机模式在本机用户下编（用本机的 Go 与模块缓存），参数与 remote.sh build 相同，再放进机上目录
    local src out=$OUT/bin/pandora-$sha
    if [ ! -x "$out" ]; then
      src=$(mktemp -d)
      mkdir -p "$OUT/bin"
      git -C "$top" archive --format=tar "$sha" panel nodeapi | tar -C "$src" -xf -
      (cd "$src/panel" && GOFLAGS='' CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -buildvcs=false -trimpath -ldflags="-s -w -buildid=" -o "$out" ./cmd/pandora)
      rm -rf "$src"
    fi
    sudo -n install -D -m 0755 "$out" "$R/bin/pandora-$sha"
    echo "build: $R/bin/pandora-$sha"
    return 0
  fi
  git -C "$top" archive --format=tar "$sha" panel nodeapi | rsh "cat > $R/src/$sha.tar"
  rsh "bash $R/tools/remote.sh build $sha" 2>&1 | mask
}

state() { rsh "if [ -e $R/runs/$1/done ]; then echo done; elif [ -e $R/runs/$1/failed ]; then echo failed; else echo running; fi"; }

wait_run() {
  local label=${1:?用法: wait <label>} st last="" line
  while :; do
    st=$(state "$label")
    line=$(rsh "tail -n 1 $R/runs/$label.log 2>/dev/null" | mask || true)
    [ "$line" != "$last" ] && [ -n "$line" ] && echo "$line" && last=$line
    case $st in
      done) return 0 ;;
      failed) rsh "tail -n 20 $R/runs/$label.log" | mask >&2; die "$label 失败" ;;
    esac
    sleep 30
  done
}

fetch() {
  local label=${1:?用法: fetch <label>}
  mkdir -p "$OUT"
  rsh "tar -C $R/runs -czf - $label $label.log" | tar -C "$OUT" -xzf -
  echo "fetch: $OUT/$label"
}

run() {
  local label=${1:?用法: run <label> <提交>} ref=${2:?用法: run <label> <提交>} sha
  [[ $label =~ ^[A-Za-z0-9._-]+$ ]] || die "label 只能用字母、数字、点、下划线、连字符"
  sha=$(sha12 "$ref")
  push
  build "$sha"
  rsh "test ! -e $R/runs/$label" || die "测试机上已有 $label"
  # 跑一次约 30 分钟，放到测试机后台，ssh 断了也不影响
  # 场景参数可用本机环境变量覆盖（只收数字与空格），原样带到机上；冒烟时缩短各段用
  local envs="" v
  for v in GATE_PULL_RATES GATE_PULL_SECS GATE_IDLE_SECS GATE_SETTLE_SECS GATE_RECONNECTS GATE_PPROF; do
    [ -n "${!v:-}" ] || continue
    [[ ${!v} =~ ^[0-9\ ]+$ ]] || die "$v 只能是数字与空格"
    envs+="$v='${!v}' "
  done
  bg "gate-run-$label" "$envs bash $R/tools/remote.sh run $label $sha > $R/runs/$label.log 2>&1 < /dev/null"
  echo "run: $label（$sha）已在测试机后台开始"
  wait_run "$label"
  fetch "$label"
}

case ${1:-} in
  setup) setup_local ;;
  check | snapshot)
    push
    rsh "bash $R/tools/remote.sh $1" 2>&1 | mask ;;
  seed)
    # 造数要四十分钟上下（接入限速 + 等统计任务），放到测试机后台
    push
    bg gate-seed "bash $R/tools/remote.sh seed > $R/logs/seed.log 2>&1 < /dev/null"
    last=""
    while rsh "pgrep -f '^bash $R/tools/remote.sh seed' >/dev/null"; do
      line=$(rsh "tail -n 1 $R/logs/seed.log" | mask || true)
      [ "$line" != "$last" ] && echo "$line" && last=$line
      sleep 30
    done
    rsh "tail -n 5 $R/logs/seed.log" | mask
    rsh "tail -n 1 $R/logs/seed.log" | grep -q 'seed: 完成' || die "造数没有完成，见机上 $R/logs/seed.log" ;;
  build) shift; push; build "$@" ;;
  run) shift; run "$@" ;;
  wait) shift; wait_run "$@" ;;
  fetch) shift; fetch "$@" ;;
  compare)
    shift
    python3 -I "$here/compare.py" --root "$OUT" "$@" ;;
  *) sed -n '2,17p' "$0" >&2; exit 2 ;;
esac
