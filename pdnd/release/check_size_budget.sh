#!/usr/bin/env bash
# 用法: check_size_budget.sh <build.sh 的输出目录> [预算文件]
# 检查 pandora-native-linux-amd64 的体积不超过 size-budget.env 里的预算。只管 amd64：另一种架构的体积不同，预算按 amd64 定。
set -euo pipefail

dir="${1:?usage: check_size_budget.sh <release dir> [budget file]}"
budget="${2:-$(dirname "$0")/size-budget.env}"
# shellcheck disable=SC1090
source "$budget"

fail=0
check() {
  local file="$1" max="$2" label="$3"
  if [ ! -f "$file" ]; then
    echo "skip ${label}: ${file} not found"
    return 0
  fi
  local size
  size="$(wc -c <"$file" | tr -d ' ')"
  if [ "$size" -gt "$max" ]; then
    echo "FAIL ${label}: ${size} bytes > budget ${max} bytes ($(( (size - max) )) over)" >&2
    fail=1
  else
    echo "ok   ${label}: ${size} bytes <= budget ${max} bytes"
  fi
}

[ -f "${dir}/pandora-native-linux-amd64" ] || { echo "missing ${dir}/pandora-native-linux-amd64" >&2; exit 1; }
check "${dir}/pandora-native-linux-amd64" "${MAX_BYTES}" native
exit "${fail}"
