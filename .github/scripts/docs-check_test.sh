#!/usr/bin/env bash
# docs-check.sh 的契约用例：在临时仓库里造说明与代码，改坏一处引用，核它判红并指到「文件:行」。
#   0 引用都在：通过；占位符、URL、绝对路径、接口路由、被忽略的运行时文件不误报
#   1 删掉说明里写的完整路径          5 规则文件头的 glob 匹配不到文件、规则没有 globs
#   2 删掉相对路径（service/x.go）     6 make 目标、npm 脚本不存在
#   3 删掉单独写的文件名（x.md）       7 「<名> skill」不存在
#   4 花括号展开里的一项不存在
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
SCRIPT="$HERE/docs-check.sh"
T="$(mktemp -d)"
trap 'rm -rf -- "$T"' EXIT
fail() { printf 'docs-check test: FAIL %s\n' "$*" >&2; [ ! -f "$T/out" ] || cat "$T/out" >&2; exit 1; }

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
R="$T/repo"
check() { local rc=0; (cd "$R" && bash "$SCRIPT") >"$T/out" 2>&1 || rc=$?; return "$rc"; }
# expect_red <用例> <应出现在输出里的一行>
expect_red() {
  if check; then fail "$1: 应判红"; fi
  grep -qF -- "$2" "$T/out" || fail "$1: 输出里应有「$2」"
}
reset() { git -C "$R" reset -q --hard && git -C "$R" clean -qfd; }

git init -q -b dev "$R"
mkdir -p "$R/panel/internal/order/service" "$R/panel/frontend" "$R/.agents/rules" "$R/.agents/skills/verify" "$R/docs"
echo 'package service' >"$R/panel/internal/order/service/quote.go"
printf 'up:\n\ttrue\ntest-pg:\n\ttrue\n' >"$R/panel/Makefile"
echo '{"scripts":{"lint":"true","typecheck":"true"}}' >"$R/panel/frontend/package.json"
echo '/out/' >"$R/.gitignore"
echo '# x' >"$R/docs/glossary.md"
echo '# a' >"$R/docs/a.md"
echo '# b' >"$R/docs/b.md"
cat >"$R/.agents/rules/order.md" <<'EOF'
---
globs:
  - "panel/internal/order/**"
---
- 报价在 `service/quote.go`；术语见 `glossary.md`。
EOF
printf -- '---\nname: verify\n---\n本地跑 `make up`。\n' >"$R/.agents/skills/verify/SKILL.md"
cat >"$R/AGENTS.md" <<'EOF'
# 根说明

- 订单报价：`panel/internal/order/service/quote.go`，规则 `order.md`，见 verify skill 与 using-agent-browser skill。
- 文档：`docs/{a,b}.md`；`panel/internal/<名>/`；`v1/orders/:id`；`https://example.com/x/y.go`；`/etc/pandora/config.yaml`；运行时产物 `out/report.json`。

```bash
make -C panel test-pg PKG=./...
cd panel/frontend && npm run lint && npm run typecheck
```
EOF
git -C "$R" add -A && git -C "$R" commit -qm base

# 0
check || fail '0: 引用都在，应通过'
grep -q 'docs-check: ok' "$T/out" || fail '0: 应输出 ok'

# 1
# 目录留着（只删文件），免得目录一起没了、测到的是目录不在
echo 'package service' >"$R/panel/internal/order/service/keep.go"
git -C "$R" rm -q panel/internal/order/service/quote.go && git -C "$R" add -A
expect_red 1 'AGENTS.md:3: 找不到 panel/internal/order/service/quote.go'
grep -qF '.agents/rules/order.md:5: 找不到 service/quote.go' "$T/out" || fail '2: 相对路径也应判红'
reset

# 3
git -C "$R" rm -q docs/glossary.md
expect_red 3 '.agents/rules/order.md:5: 找不到 glossary.md'
reset

# 4
git -C "$R" rm -q docs/b.md
expect_red 4 'AGENTS.md:4: 找不到 docs/b.md'
reset

# 5
sed -i 's#panel/internal/order/\*\*#panel/internal/orders/**#' "$R/.agents/rules/order.md"
expect_red 5 '.agents/rules/order.md:3: globs 里的 panel/internal/orders/** 匹配不到任何已跟踪的文件'
printf -- '---\n---\n正文\n' >"$R/.agents/rules/order.md"
expect_red 5b '.agents/rules/order.md:1: 规则文件头没有 globs'
reset

# 6
printf 'up:\n\ttrue\n' >"$R/panel/Makefile"
expect_red 6 'AGENTS.md:7: Makefile 里没有目标 test-pg（make test-pg）'
echo '{"scripts":{"lint":"true"}}' >"$R/panel/frontend/package.json"
expect_red 6b 'AGENTS.md:8: package.json 里没有脚本 typecheck（npm run typecheck）'
reset

# 7
git -C "$R" mv .agents/skills/verify .agents/skills/verify-old
expect_red 7 'AGENTS.md:3: 没有叫 verify 的 skill'
reset

echo 'docs-check test: 9 cases passed'
