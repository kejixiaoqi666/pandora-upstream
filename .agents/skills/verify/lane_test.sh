#!/usr/bin/env bash
# lane.sh 的用例：每条给一组路径，核第一行的通道和要不要草稿 PR、审查。
set -uo pipefail
L="$(dirname "$0")/lane.sh"
FAILED=0
check() { # 名字 期望通道 期望含有(可空) 期望不含(可空) 路径…
  local name=$1 want=$2 has=$3 hasnt=$4; shift 4
  local out; out="$(bash "$L" --files "$@")"
  [[ $(head -1 <<<"$out") == "通道 $want" ]] || { echo "FAIL $name：$(head -1 <<<"$out")，期望 $want"; FAILED=1; return; }
  [[ -z $has || $out == *"$has"* ]] || { echo "FAIL $name：缺「$has」"; FAILED=1; return; }
  [[ -z $hasnt || $out != *"$hasnt"* ]] || { echo "FAIL $name：不该有「$hasnt」"; FAILED=1; return; }
  echo "ok   $name"
}
check 说明 轻 docs-check 草稿 AGENTS.md docs/glossary.md .agents/skills/verify/SKILL.md
check 样式 轻 草稿 审查 panel/frontend/src/styles/tokens.css
check 前端页面 普通 假后端截图 真环境 panel/frontend/src/customer/screens/subs/List.tsx
check 前后端一起 普通 真环境 假后端 panel/frontend/src/a.tsx panel/internal/module/notify/service/send.go
check 普通后端 普通 真环境 审查 panel/internal/module/notify/service/send.go
check 迁移 承重 oracle '' panel/db/migrations/00300_x.sql
check 钱加样式 承重 草稿 '' panel/frontend/src/a.css panel/internal/module/ledger/service/post.go
check 钱只改测试 轻 '' oracle panel/internal/module/ledger/service/post_test.go
check 发版脚本 承重 oracle '' .agents/skills/release/release.sh
check 发版说明 轻 '' oracle .agents/skills/release/SKILL.md
check 巡检脚本 普通 '' oracle .agents/skills/prod-ops/patrol.sh
check 只读巡检 承重 oracle '' .agents/skills/prod-ops/check.sh
check 闸门 承重 oracle '' .githooks/pre-push
check 节点通道 承重 '' '' pdnd/panel/stream.go
check 别的节点代码 普通 '' oracle pdnd/kernel/accept.go
check 前端说明 轻 '' 草稿 panel/frontend/README.md
exit $FAILED
