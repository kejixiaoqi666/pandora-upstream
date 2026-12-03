#!/usr/bin/env bash
# Go 基准的改前改后对比：两个提交各开一个 worktree，各编一份测试二进制，交替（A、B、A、B…）跑，
# 最后用 benchstat 比，另出每个基准的中位数与范围。同一个提交给两遍就是量本机噪声（A/A）。
#
# 用法：
#   bench-compare.sh [选项] <基线提交> <候选提交> <包>...
#     包写成相对模块目录的路径，如 ./kernel ./outbound（pdnd）、./internal/module/subscription/render（panel）
# 选项：
#   -m <模块目录>        相对仓库根，缺省 pdnd
#   -b <正则>            -test.bench 的模式，缺省 .
#   -n <轮数>            每侧跑几轮，每轮每个基准一个样本，缺省 10
#   -t <benchtime>       -test.benchtime，缺省 1s
#   -o <结果目录>        缺省 .tmp-perf-gate/bench/<基线>-<候选>（被 git 忽略）
#   -c <核>              taskset -c 的核列表，如 2-7；缺省不绑核
#   -k <文件>            把候选提交里的这个文件（相对模块目录）拷进基线的 worktree，可重复：
#                        基准随改动一起加进来、基线上没有时用。拷的只能是 _test.go
#
# 结果目录里：base.txt、cand.txt（原始输出，benchstat 可直接读）、benchstat.txt、summary.txt、meta.txt。
set -euo pipefail

die() { echo "bench-compare.sh: $*" >&2; exit 1; }

top=$(git rev-parse --show-toplevel)
module=pdnd bench=. rounds=10 benchtime=1s out="" cpus=""
copies=()
while getopts 'm:b:n:t:o:c:k:' opt; do
  case $opt in
    m) module=$OPTARG ;;
    b) bench=$OPTARG ;;
    n) rounds=$OPTARG ;;
    t) benchtime=$OPTARG ;;
    o) out=$OPTARG ;;
    c) cpus=$OPTARG ;;
    k) copies+=("$OPTARG") ;;
    *) sed -n '2,17p' "$0" >&2; exit 2 ;;
  esac
done
shift $((OPTIND - 1))
[ $# -ge 3 ] || { sed -n '2,17p' "$0" >&2; exit 2; }
base_ref=$1 cand_ref=$2
shift 2
pkgs=("$@")
[[ $rounds =~ ^[1-9][0-9]*$ ]] || die "-n 要正整数"
for f in "${copies[@]}"; do
  [[ $f == *_test.go && $f != /* && $f != *..* ]] || die "-k 只收模块内的 _test.go 相对路径: $f"
done

base=$(git -C "$top" rev-parse --verify "$base_ref^{commit}")
cand=$(git -C "$top" rev-parse --verify "$cand_ref^{commit}")
out=${out:-$top/.tmp-perf-gate/bench/${base:0:12}-${cand:0:12}}
mkdir -p "$out"
out=$(cd "$out" && pwd)
wt=$(mktemp -d)
cleanup() {
  git -C "$top" worktree remove --force "$wt/base" >/dev/null 2>&1 || true
  git -C "$top" worktree remove --force "$wt/cand" >/dev/null 2>&1 || true
  rm -rf "$wt"
}
trap cleanup EXIT

# 两侧都编好再开始计时：编译不进测量区间，A、B 交替时也不会一侧赶上另一侧在编译
git -C "$top" worktree add --detach --quiet "$wt/base" "$base"
git -C "$top" worktree add --detach --quiet "$wt/cand" "$cand"
for f in "${copies[@]}"; do
  [ -f "$wt/cand/$module/$f" ] || die "候选提交里没有 $module/$f"
  cp "$wt/cand/$module/$f" "$wt/base/$module/$f"
done

mkdir -p "$out/bin"
for side in base cand; do
  for i in "${!pkgs[@]}"; do
    # GOFLAGS 清空：别让调用方环境里的 -race 之类混进一侧
    (cd "$wt/$side/$module" && GOFLAGS='' go test -c -o "$out/bin/$side.$i.test" "${pkgs[$i]}") \
      || die "$side 编译 ${pkgs[$i]} 失败"
  done
done

run_one() {
  local side=$1 i=$2 dir
  dir="$wt/$side/$module/${pkgs[$i]}"
  local -a cmd=("$out/bin/$side.$i.test" -test.run '^$' -test.bench "$bench" -test.benchmem
    -test.benchtime "$benchtime" -test.count 1)
  [ -z "$cpus" ] || cmd=(taskset -c "$cpus" "${cmd[@]}")
  # 包目录是工作目录：基准常读 testdata/。只留带数字的基准行与 benchstat 认的表头；
  # 失败的基准（--- FAIL）没有数字，记进 failures.txt，不让它拖掉同包其余基准
  local raw rc=0
  raw=$(cd "$dir" && "${cmd[@]}" 2>&1) || rc=$?
  grep -E '^(goos|goarch|pkg|cpu):|^Benchmark[^[:space:]]+[[:space:]]+[0-9]+[[:space:]]' <<<"$raw" \
    || die "$side ${pkgs[$i]} 没有输出基准（退出码 $rc）"
  if [ $rc -ne 0 ]; then
    grep -E -- '--- FAIL|^[[:space:]]+[^[:space:]]+_test\.go:[0-9]+:' <<<"$raw" | sed "s#^#$side ${pkgs[$i]}: #" >>"$out/failures.txt"
  fi
}

: >"$out/base.txt"
: >"$out/cand.txt"
: >"$out/failures.txt"
{
  echo "base=$base"
  echo "cand=$cand"
  echo "module=$module pkgs=${pkgs[*]} bench=$bench rounds=$rounds benchtime=$benchtime cpus=${cpus:-all}"
  echo "copied_to_base=${copies[*]:-}"
  echo "go=$(go version) nproc=$(nproc)"
  echo "loadavg_start=$(cut -d' ' -f1-3 /proc/loadavg)"
} >"$out/meta.txt"

for r in $(seq 1 "$rounds"); do
  # 每轮换一次先后：奇数轮 A 先，偶数轮 B 先，预热与漂移不偏向任何一侧
  if [ $((r % 2)) -eq 1 ]; then order=(base cand); else order=(cand base); fi
  for side in "${order[@]}"; do
    for i in "${!pkgs[@]}"; do
      run_one "$side" "$i" >>"$out/$side.txt"
    done
  done
  echo "第 $r/$rounds 轮完成"
done
echo "loadavg_end=$(cut -d' ' -f1-3 /proc/loadavg)" >>"$out/meta.txt"

# benchstat 不进任何 go.mod，按固定版本现取
(cd "$out" && GOFLAGS='' go run golang.org/x/perf/cmd/benchstat@v0.0.0-20261117185222-4febdb082b2c base.txt cand.txt) \
  >"$out/benchstat.txt"

# 中位数与范围（benchstat 给的是中位数与置信区间，性能手册要范围）
python3 -I - "$out/base.txt" "$out/cand.txt" >"$out/summary.txt" <<'PY'
import re, statistics, sys
from collections import defaultdict

def load(path):
    vals = defaultdict(list)
    pkg = ""
    for line in open(path, encoding="utf-8"):
        if line.startswith("pkg:"):
            pkg = line.split(":", 1)[1].strip()
            continue
        if not line.startswith("Benchmark"):
            continue
        f = line.split()
        name = f[0]
        for i in range(2, len(f) - 1, 2):
            vals[(pkg, name, f[i + 1])].append(float(f[i]))
    return vals

a, b = load(sys.argv[1]), load(sys.argv[2])
print(f"{'基准':<60} {'单位':<10} {'基线 中位数 [最小–最大] n':>36} {'候选 中位数 [最小–最大] n':>36} {'中位数变化':>9} 范围")
for key in sorted(set(a) | set(b)):
    pkg, name, unit = key
    xs, ys = a.get(key, []), b.get(key, [])
    def num(x):
        return f"{x:,.0f}" if abs(x) >= 1000 else f"{x:.4g}"
    def fmt(v):
        return f"{num(statistics.median(v))} [{num(min(v))}–{num(max(v))}] {len(v)}" if v else "-"
    delta = ""
    overlap = ""
    if xs and ys:
        mx, my = statistics.median(xs), statistics.median(ys)
        delta = f"{(my - mx) / mx * 100:+.1f}%" if mx else ""
        overlap = "重叠" if max(xs) >= min(ys) and max(ys) >= min(xs) else "不重叠"
    print(f"{pkg.rsplit('/', 1)[-1] + '.' + name:<60} {unit:<10} {fmt(xs):>36} {fmt(ys):>36} {delta:>9} {overlap}")
PY

cat "$out/benchstat.txt"
echo
cat "$out/summary.txt"
if [ -s "$out/failures.txt" ]; then
  echo
  echo "有基准失败（这些基准的数字不在上表里），前 20 行："
  sort "$out/failures.txt" | uniq -c | sort -rn | head -20
fi
echo "结果: $out"
