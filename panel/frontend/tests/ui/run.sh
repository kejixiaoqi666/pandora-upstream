#!/usr/bin/env bash
# 界面守卫的编排（两端，假后端，不要数据库）。说明见同目录 playwright.config.ts 文件头。
# 用法（任意目录）：panel/frontend/tests/ui/run.sh [<base 提交> [<head 提交>]]
#   没有 base（空、全 0、仓库里找不到）：只跑运行时检查（当前检出）
#   有 base：base 提交的假后端先写一遍截图快照，再对 head 的假后端比截图，并跑运行时检查
#   给了 head 提交：head 也用一个临时 worktree，只比截图（pending.json 只对当前检出成立，不跑运行时检查）
# 用例、配置一律用当前检出的这份；被比的只是 vite 起出来的页面（UI_ROOT）。
# 环境变量：
#   UI_OUT       报告、test-results、改动清单与 summary.md 的目录（缺省 /tmp/pandora-ui，每次清空）
#   UI_WORK      worktree 放哪（缺省临时目录，跑完删掉；给了就保留，已在对的提交上就直接复用）
#   UI_PREPARE_ONLY=1  只准备 worktree 与依赖就退出（CI 在带令牌的步骤里先装好依赖）
#   UI_ACK       额外声明的端（customer / admin），与提交尾注 UI-Changed: 合并
# dev 上漏了尾注时，往前补的声明提交要碰到本 workflow 的 paths（如 panel/frontend 下的文件）：只改提交说明的空提交
# 不会重跑本 workflow，发版绿灯闸看到的仍是红的那次；重跑红的那次也没用，它比的还是同一段提交。
# 同目录的 compare.sh 用 source 借这里的函数（下面 main 只在直接执行时跑）。
set -euo pipefail

FRONT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
REPO=$(git -C "$FRONT" rev-parse --show-toplevel)
CONFIG="$FRONT/tests/ui/playwright.config.ts"
export UI_OUT=${UI_OUT:-/tmp/pandora-ui}

resolve() { # 提交号 → 完整 sha；空、全 0 或找不到时输出空
  local ref=${1:-}
  [[ -z $ref || $ref =~ ^0+$ ]] && return 0
  git -C "$REPO" rev-parse --verify --quiet "$ref^{commit}" || true
}

prepare_work() { # 定下 WORK（放 worktree 的目录）；临时目录在退出时连 worktree 一起删
  if [[ -n ${UI_WORK:-} ]]; then
    WORK=$UI_WORK; mkdir -p "$WORK"
  else
    WORK=$(mktemp -d)
    trap cleanup EXIT
  fi
}

cleanup() { # trap 里也是 set -e：没建的 worktree 删不掉不能顶掉脚本本来的退出码
  git -C "$REPO" worktree remove --force "$WORK/base" 2>/dev/null || true
  git -C "$REPO" worktree remove --force "$WORK/head" 2>/dev/null || true
  rm -rf "$WORK"
}

checkout() { # checkout <名字> <sha>：在 $WORK/<名字> 准备好该提交的前端，输出它的 panel/frontend 目录
  local dir="$WORK/$1" sha=$2
  if [[ $(git -C "$dir" rev-parse HEAD 2>/dev/null) != "$sha" ]]; then
    git -C "$REPO" worktree remove --force "$dir" 2>/dev/null || rm -rf "$dir"
    git -C "$REPO" worktree add --quiet --detach "$dir" "$sha" >&2
  fi
  local front="$dir/panel/frontend"
  if [[ ! -e $front/node_modules ]]; then
    # 锁文件一样就借当前检出的 node_modules，不一样才装
    if cmp -s "$FRONT/package-lock.json" "$front/package-lock.json"; then
      ln -s "$FRONT/node_modules" "$front/node_modules"
    else
      echo "$1（${sha:0:9}）的 package-lock.json 不同，npm ci" >&2
      (cd "$front" && npm ci --no-audit --no-fund >&2)
    fi
  fi
  echo "$front"
}

pw() { (cd "$FRONT" && npx playwright test -c "$CONFIG" "$@"); }

snapshot_base() { # snapshot_base <base 的前端目录>：base 的假后端写一遍截图快照到 $UI_OUT/snapshots
  export UI_SNAPSHOT_DIR="$UI_OUT/snapshots"
  UI_ROOT=$1 UI_OUT="$UI_OUT/base" pw --project=screens --update-snapshots=all --reporter=line
}

main() {
  BASE=$(resolve "${1:-}")
  HEAD_SHA=$(resolve "${2:-}")
  [[ -n ${1:-} && ! ${1:-} =~ ^0+$ && -z $BASE ]] && echo "base「$1」不是本仓库里的提交，只跑运行时检查" >&2
  prepare_work
  [[ -n $BASE ]] && BASE_FRONT=$(checkout base "$BASE")
  [[ -n $HEAD_SHA ]] && HEAD_FRONT=$(checkout head "$HEAD_SHA")
  [[ ${UI_PREPARE_ONLY:-} == 1 ]] && exit 0

  rm -rf "$UI_OUT"; mkdir -p "$UI_OUT"

  if [[ -z $BASE ]]; then
    echo "== 运行时检查（当前检出）"
    UI_ROOT=$FRONT pw --project=runtime
    exit
  fi

  # 声明：base..head 之间任一提交说明里的 `UI-Changed: customer, admin`，再并上环境里给的
  local tip=${HEAD_SHA:-HEAD}
  local trailers
  trailers=$(git -C "$REPO" log --format=%B "$BASE..$tip" | sed -n 's/^UI-Changed:[[:space:]]*//Ip')
  UI_ACK=$(echo "${UI_ACK:-} $trailers" | tr ',A-Z' ' a-z' | xargs)
  export UI_ACK
  echo "== base ${BASE:0:9} → head ${HEAD_SHA:-当前检出}；声明改动的端：${UI_ACK:-无}"

  echo "== 1/2 base 写截图快照"
  snapshot_base "$BASE_FRONT"

  local status=0
  if [[ -n $HEAD_SHA ]]; then
    echo "== 2/2 head（${HEAD_SHA:0:9}）比截图"
    UI_ROOT=$HEAD_FRONT pw --project=screens || status=$?
  else
    echo "== 2/2 当前检出比截图"
    UI_ROOT=$FRONT pw --project=screens || status=$?
  fi

  # 改动清单（job summary 用）
  {
    echo "### 界面守卫：截图与 base（${BASE:0:9}）不同的页面与打开状态"
    for app in customer admin; do
      # 每端两份：pages（每页首屏）、states（打开状态）；少一份说明那个用例没走完
      local pages="$UI_OUT/changed-$app-pages.txt" states="$UI_OUT/changed-$app-states.txt" lines
      lines=$(cat "$pages" "$states" 2>/dev/null || true)
      if [[ ! -f $pages || ! -f $states ]]; then echo "- $app：没比完（看报告）"
      elif [[ -z $lines ]]; then echo "- $app：没有"
      fi
      if [[ -n $lines ]]; then
        echo "- $app：$(grep -c . <<<"$lines") 处$([[ " $UI_ACK " == *" $app "* ]] && echo "（已由 UI-Changed 声明）")"
        sed 's/^/  - /' <<<"$lines"
      fi
    done
  } | tee "$UI_OUT/summary.md"

  # 运行时检查另起一套服务：和截图共用一个假后端时，多登录的一次会在「登录的设备」里多出一台，截图就不一样了
  if [[ -z $HEAD_SHA ]]; then
    echo "== 运行时检查（当前检出）"
    UI_ROOT=$FRONT UI_OUT="$UI_OUT/runtime" pw --project=runtime || status=$?
  fi
  exit $status
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then main "$@"; fi
