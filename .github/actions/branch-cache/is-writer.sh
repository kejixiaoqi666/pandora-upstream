#!/usr/bin/env bash
# 当前 ref（$GITHUB_REF）写不写某一类缓存（参数：go、npm 或 playwright），看同目录的 writers：
# 打印 write=true 或 write=false，调用方追加进 $GITHUB_OUTPUT。
# branch-cache 与 go-cache 都用它判断写不写缓存。go-cache 不经 branch-cache 套一层：
# composite 里再套 composite 时，actions/cache 的存缓存（post）那一步拿不到 with 的输入，什么都不存（12-01 实测）。
set -euo pipefail
kind="$1"
write=false
while read -r branch kinds; do
  if [ "${GITHUB_REF}" = "refs/heads/${branch}" ] && [[ " ${kinds} " == *" ${kind} "* ]]; then write=true; fi
done < <(grep -vE '^[[:space:]]*(#|$)' "$(dirname "$0")/writers")
echo "write=${write}"
