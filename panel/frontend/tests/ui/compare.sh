#!/usr/bin/env bash
# 改前改后的截图画廊（给人看，不判红）：和 run.sh 同一套用例（每页首屏加打开状态），base 先写快照，再对 head 比，
# 不管有没有不同都跑完，把每张图整理成
#   $UI_OUT/compare/<端>/<页面或状态>-<宽度>-{before,after,diff}.png
# 再写一页 $UI_OUT/compare/index.md 列出每张、像素是否不同。
# 用法（任意目录）：panel/frontend/tests/ui/compare.sh <base 提交> [<head 提交>]
#   没给 head：比当前检出（含没提交的改动）
# 环境变量同 run.sh（UI_OUT 缺省 /tmp/pandora-ui，每次清空；UI_WORK）。worktree、依赖、起服务都借 run.sh 的函数
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/run.sh"

BASE=$(resolve "${1:-}")
[[ -z $BASE ]] && { echo "用法：compare.sh <base 提交> [<head 提交>]；「${1:-}」不是本仓库里的提交" >&2; exit 2; }
HEAD_SHA=$(resolve "${2:-}")
[[ -n ${2:-} && -z $HEAD_SHA ]] && { echo "head「$2」不是本仓库里的提交" >&2; exit 2; }
prepare_work
BASE_FRONT=$(checkout base "$BASE")
HEAD_FRONT=$FRONT HEAD_LABEL=当前检出
[[ -n $HEAD_SHA ]] && HEAD_FRONT=$(checkout head "$HEAD_SHA") HEAD_LABEL=${HEAD_SHA:0:9}

rm -rf "$UI_OUT"; mkdir -p "$UI_OUT"
echo "== 1/2 base（${BASE:0:9}）写截图快照"
snapshot_base "$BASE_FRONT" || echo "base 那一遍没跑干净（看上面），照样往下比" >&2
echo "== 2/2 head（$HEAD_LABEL）比截图"
# 两端都当已声明：不同只记下、不判红；--update-snapshots=none 保证不改 base 的快照
UI_ACK="customer admin" UI_ROOT=$HEAD_FRONT pw --project=screens --update-snapshots=none || true

# 整理：head 那一遍给每张写了结论（UI_OUT/shots-<端>-<部分>.tsv：快照文件名、相同 / 不同 / 新 / 没打开、不同时的 actual 与 diff 路径）。
# before 是 base 的快照；相同的 after 就是 before；新的在 UI_OUT/new/
GALLERY="$UI_OUT/compare"
mkdir -p "$GALLERY"
rows=()
seen=" "
for tsv in "$UI_OUT"/shots-*.tsv; do
  [[ -e $tsv ]] || continue
  while IFS=$'\t' read -r png verdict actual diff; do
    file=${png%.png} app=${png%%-*}
    name=${file#*-} dir="$GALLERY/$app"
    seen+="$png "
    mkdir -p "$dir"
    before="$UI_OUT/snapshots/$png"
    if [[ -f $before ]]; then cp "$before" "$dir/$name-before.png"; fi
    case $verdict in
      相同) cp "$before" "$dir/$name-after.png" ;;
      新) cp "$UI_OUT/new/$png" "$dir/$name-after.png" ;;
      不同)
        if [[ -f $actual ]]; then cp "$actual" "$dir/$name-after.png"; fi
        if [[ -f $diff ]]; then cp "$diff" "$dir/$name-diff.png"; fi
        verdict="**不同**"
        ;;
      没打开) verdict="**head 上没打开**" ;;
    esac
    rows+=("$app|$name|$verdict")
  done <"$tsv"
done
# base 有、head 那一遍没走到的（用例中途失败）
for f in "$UI_OUT"/snapshots/*.png; do
  [[ -e $f ]] || continue
  png=$(basename "$f")
  [[ $seen == *" $png "* ]] && continue
  file=${png%.png} app=${png%%-*}
  name=${file#*-}
  mkdir -p "$GALLERY/$app"
  cp "$f" "$GALLERY/$app/$name-before.png"
  rows+=("$app|$name|head 那一遍没走到（看报告）")
done

link() { [[ -f $GALLERY/$1/$2-$3.png ]] && echo "[$3]($1/$2-$3.png)" || echo "—"; }
{
  echo "# 截图画廊：base ${BASE:0:9} → head $HEAD_LABEL"
  echo
  echo "每行一张：页面（\`<页面>-<宽度>\`）或打开状态（\`<状态>-<宽度>\`，状态清单见 tests/ui/pages.ts 的 openStates）。"
  echo "图在同目录 \`<端>/<名字>-{before,after,diff}.png\`；HTML 报告（含滑动对比）在 \`$UI_OUT/html\`。"
  for app in customer admin; do
    echo
    echo "## $app"
    echo
    echo "| 名字 | 像素 | before | after | diff |"
    echo "| --- | --- | --- | --- | --- |"
    for r in "${rows[@]}"; do
      IFS='|' read -r a name verdict <<<"$r"
      [[ $a == "$app" ]] || continue
      echo "| $name | $verdict | $(link "$app" "$name" before) | $(link "$app" "$name" after) | $(link "$app" "$name" diff) |"
    done
  done
} >"$GALLERY/index.md"

total=${#rows[@]}
changed=$(printf '%s\n' "${rows[@]}" | grep -c '|\*\*不同\*\*$' || true)
echo "== 画廊：$GALLERY/index.md（$total 张，$changed 张不同）"
