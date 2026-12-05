#!/usr/bin/env bash
# 改前改后逐像素对比：两次 ui-shots.sh 的输出目录里同名的 PNG 一张张比，列出差异像素占比，并给有差的出一张差异图。
# 用法：bash .agents/skills/run-pandora/scripts/ui-diff.sh <改前目录> <改后目录> [阈值，缺省 0.001 即 0.1%]
# 退出码：0 全部在阈值内；1 有超出阈值的页面（差异图在 <改后目录>/diff/）。
# 假后端要用同一个 PANDORA_MOCK_NOW 起，否则倒计时、「几分钟前」会让每次都有差。
set -euo pipefail
BEFORE=$1; AFTER=$2; LIMIT=${3:-0.001}
mkdir -p "$AFTER/diff"
over=0
for a in "$AFTER"/*.png; do
  b="$BEFORE/$(basename "$a")"
  if [ ! -f "$b" ]; then echo "只在改后有：$(basename "$a")"; over=1; continue; fi
  # AE 输出形如「2824 (0.000612847)」；尺寸不同时 compare 报错，按整页不同算
  out=$(magick compare -metric AE -fuzz 2% "$b" "$a" "$AFTER/diff/$(basename "$a")" 2>&1 || true)
  ratio=$(echo "$out" | sed -n 's/.*(\([0-9.e+-]*\)).*/\1/p')
  [ -n "$ratio" ] || ratio=1
  if awk -v r="$ratio" -v l="$LIMIT" 'BEGIN{exit !(r>l)}'; then
    printf '有差  %-50s %s\n' "$(basename "$a")" "$out"; over=1
  else
    printf '相同  %-50s %s\n' "$(basename "$a")" "$out"; rm -f "$AFTER/diff/$(basename "$a")"
  fi
done
exit $over
