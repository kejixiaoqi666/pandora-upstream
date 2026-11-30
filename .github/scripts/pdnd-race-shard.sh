#!/usr/bin/env bash
# pdnd 的 race 测试分片（pandora-native.yml 的 linux-race 与 linux-arm64-runtime 共用）。
# kernel 一个包 race 就要 3.5～5 分钟，是整个 workflow 的最长一段：按顶层测试名排序后交替分成两半，
# kernel-1、kernel-2 各跑一半；rest 跑 kernel 以外的全部包。新加的测试自动落进某一片，不用改清单。
#
# 用法（在 pdnd/ 下）：bash ../.github/scripts/pdnd-race-shard.sh <kernel-1|kernel-2|rest> <日志文件>
set -euo pipefail

[ "$#" -eq 2 ] || { echo "用法: $0 <kernel-1|kernel-2|rest> <日志文件>" >&2; exit 2; }
shard="$1"
log="$2"

case "${shard}" in
  kernel-1 | kernel-2)
    n="${shard#kernel-}"
    # 带 -race 列测试：编出的就是下面要跑的那份测试二进制，构建缓存直接复用
    list="$(go test -mod=readonly -race -list '.' ./kernel)"
    names="$(grep -E '^(Test|Example|Fuzz)' <<<"${list}" | sort | awk -v n="${n}" 'NR % 2 == n % 2' | paste -sd '|')"
    [ -n "${names}" ] || { echo "kernel 包里没列出测试" >&2; exit 1; }
    go test -mod=readonly -p 1 -race -count=1 -run "^(${names})\$" ./kernel | tee "${log}"
    ;;
  rest)
    # 除 kernel 以外的全部包；go list 失败时由 -e 直接终止，不会变成空列表静默跑零个包
    all="$(go list -mod=readonly ./...)"
    pkgs="$(grep -vx 'github.com/aegispanel/nodeagent/kernel' <<<"${all}")"
    # shellcheck disable=SC2086 # 包列表按空白拆开
    go test -mod=readonly -p 1 -race -count=1 ${pkgs} | tee "${log}"
    ;;
  *)
    echo "未知分片: ${shard}" >&2
    exit 2
    ;;
esac
