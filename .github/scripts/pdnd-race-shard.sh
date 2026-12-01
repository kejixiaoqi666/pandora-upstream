#!/usr/bin/env bash
# pdnd 的 race 测试分片（pandora-native.yml 的 linux-race 与 linux-arm64-runtime 共用）。
# kernel 一个包的 race 测试本身就要 6 分钟上下，其余包串着跑（-p 1）也要 3 分多钟，是整个 workflow 的最长一段。
# kernel 按顶层测试、其余按包分片：按下面耗时表从重到轻、再按名字逐个分给当前累计最轻的一片（表里没有的按缺省值算）。
# 每一片都算同一份分配、只跑自己那份，所以 1..n 片合起来正好是全部，互不重叠；
# 新加的测试、新加的包自动落进某一片，不用改清单。分片名形如 kernel-2of3、rest-1of2，同一种的 1..n 片都要在 matrix 里列全。
#
# 用法（在 pdnd/ 下）：bash ../.github/scripts/pdnd-race-shard.sh <kernel|rest>-<i>of<n> <日志文件>
# DRY_RUN=1 时只打印这一片要跑的 go test 命令，不跑（核对各片的并集用）。
set -euo pipefail
export LC_ALL=C  # 各片的排序必须一致

[ "$#" -eq 2 ] || { echo "用法: $0 <kernel|rest>-<i>of<n> <日志文件>" >&2; exit 2; }
shard="$1"
log="$2"

[[ "${shard}" =~ ^(kernel|rest)-([0-9]+)of([0-9]+)$ ]] || { echo "分片名不对: ${shard}（应形如 kernel-1of3、rest-2of2）" >&2; exit 2; }
kind="${BASH_REMATCH[1]}"
i="${BASH_REMATCH[2]}"
n="${BASH_REMATCH[3]}"
(( n >= 1 && i >= 1 && i <= n )) || { echo "分片序号越界: ${shard}" >&2; exit 2; }

# 耗时表只用来排轻重：名字改了、删了，那一行就不起作用，不影响覆盖面。某片明显偏长时按 go test 的耗时更新。
# kernel 里耗时 5 秒以上的顶层测试（12-01 在 2 核 orb 上 -race -p 1 量的秒数，go test -json 的 Elapsed）；缺省 0.3 秒
KERNEL_WEIGHTS='
TestHY3TCPFallbackLooksLikeHTTPS 76
TestSaltBloomMemoryTracksLoad 39
TestSaltBloomFloodIsBounded 24
TestNodeCapEnforcedEndToEnd 12
TestDefenseScenariosThroughRealInbounds 12
TestSaltBloomRampRetentionNotBelowOld 11
TestQUICUDPSessionQuotaWiring 11
TestFlessRealTCPUDP 10
TestXHTTPUnauthSessionsCannotPinMemory 9
TestHY3Obfs2RejectsOtherClients 9
TestSourceGuardMemoryBounded 9
TestFrawRealTCPUDPRevocation 9
TestSharedBucketAcrossInboundsEndToEnd 8
TestVLESSRealityVisionInnerTLS13Direct 7
TestUOTRoutesByDomain 6
TestTrojanAdapterEnforcesSpeedLimit 6
TestDelUsersKicksLiveConnections 6
TestFlessNativeSeparateProcesses 5
TestShadowsocksUDPDownlinkBurstWithoutUplink 5
TestShadowsocksSamePortTCPAndUDPInterop 5
TestConnErrorHookVLESSUnknownUUID 5
TestConnErrorHookShadowsocks2022WrongPSK 5
TestConnErrorHookVMessUnknownAuthID 5
TestConnErrorHookShadowsocksWrongKey 5
'

# kernel 以外耗时 3 秒以上的包（12-01 CI 上 race 的 go test 自报秒数）；缺省 1 秒
REST_WEIGHTS='
github.com/aegispanel/nodeagent/frawwire 35
github.com/aegispanel/nodeagent/cmd/pandora-h3-probe 24
github.com/aegispanel/nodeagent/internal/nativewire/hysteria2 22
github.com/aegispanel/nodeagent/node 14
github.com/aegispanel/nodeagent/outbound 10
github.com/aegispanel/nodeagent/certs 9
github.com/aegispanel/nodeagent/fwhelper 7
github.com/aegispanel/nodeagent 6
github.com/aegispanel/nodeagent/panel 6
github.com/aegispanel/nodeagent/internal/nativewire/tuic 6
github.com/aegispanel/nodeagent/internal/nativewire/mkcp 6
github.com/aegispanel/nodeagent/core 5
github.com/aegispanel/nodeagent/internal/tlsfp 4
github.com/aegispanel/nodeagent/internal/nativewire/shadowtls 3
github.com/aegispanel/nodeagent/flesswire 3
'

run() {
  if [ -n "${DRY_RUN:-}" ]; then
    printf '%s\n' "$*"
    return
  fi
  "$@" | tee "${log}"
}

# 分配：stdin 每行一个名字，$1 是耗时表、$2 是缺省耗时；打印分给第 i 片的名字
assign() {
  awk -v d="$2" 'NR == FNR { if (NF == 2) w[$1] = $2; next } NF { print (($1 in w) ? w[$1] : d), $1 }' \
    <(printf '%s\n' "$1") - |
    sort -k1,1gr -k2,2 |
    awk -v i="${i}" -v n="${n}" '{
      best = 1
      for (s = 2; s <= n; s++) if (load[s] < load[best]) best = s
      load[best] += $1
      if (best == i) print $2
    }'
}

case "${kind}" in
  kernel)
    # 带 -race 列测试：编出的就是下面要跑的那份测试二进制，构建缓存直接复用
    list="$(go test -mod=readonly -race -list '.' ./kernel)"
    names="$(grep -E '^(Test|Example|Fuzz)' <<<"${list}" | sort -u)"
    [ -n "${names}" ] || { echo "kernel 包里没列出测试" >&2; exit 1; }
    mine="$(assign "${KERNEL_WEIGHTS}" 0.3 <<<"${names}" | paste -sd '|')"
    [ -n "${mine}" ] || { echo "kernel 包的第 ${i} 片没分到测试" >&2; exit 1; }
    run go test -mod=readonly -p 1 -race -count=1 -run "^(${mine})\$" ./kernel
    ;;
  rest)
    # 除 kernel 以外的全部包；go list 失败时由 -e 直接终止，不会变成空列表静默跑零个包
    all="$(go list -mod=readonly ./...)"
    pkgs="$(grep -vx 'github.com/aegispanel/nodeagent/kernel' <<<"${all}" | assign "${REST_WEIGHTS}" 1)"
    [ -n "${pkgs}" ] || { echo "kernel 以外的第 ${i} 片没分到包" >&2; exit 1; }
    # shellcheck disable=SC2086 # 包列表按空白拆开
    run go test -mod=readonly -p 1 -race -count=1 ${pkgs}
    ;;
esac
