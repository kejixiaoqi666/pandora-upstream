#!/usr/bin/env bash
# docs-check.sh 的契约用例：在临时仓库里造说明与代码，改坏一处引用，核它判红并指到「文件:行」。
#   0 引用都在（仓库里有非 UTF-8 的文件名）：通过；占位符、URL、绝对路径、接口路由、被忽略的运行时文件、英文句子里的 skill 不误报
#   1 删掉说明里写的完整路径（相对路径 service/x.go 一起红）   6 make 目标（含 -j 4）、npm 脚本不存在
#   3 删掉单独写的文件名（x.md）                               7 「<名> skill」不存在
#   4 花括号展开、全角标点隔开的两个路径里缺一个               8 glob 按 Amp 的语义：只写目录、隐含 **/、
#   5 规则文件头的 glob 匹配不到文件、规则没有 globs              ./ ../ 相对规则文件、流式与带注释的写法、看不懂的项
#   9 ALLOW 只放行登记的那份说明                               10 工作区里删了、还没 git rm 的文件
#   11 git check-ignore 出错时判红，不当成没被忽略
#   12 连生产的示例命令：缺防误执行头、heredoc 后面还有命令、一块两个 heredoc、写在行内代码里都判红（任意 .md）；
#      ~~~、缩进代码块、列表里的块一样查，ssh 带选项、scp / rsync 到 prod:、prod-ops 的脚本、代码块外的 $(ssh prod …)
#      都认；通过的说明包进外层 heredoc 跑时不调到 ssh，12-01 复审的截断反例真能调到、且判红；
#      RUNBOOK 里会改状态的本机命令块缺头判红（sql 块要 \quit 头），只读块与别的说明不管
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
expect_ok() { check || fail "$1: 应通过"; }
reset() { git -C "$R" reset -q --hard && git -C "$R" clean -qfd; }
# globs <规则头里 globs 那几行>：换掉 order.md 的文件头
globs() { printf -- '---\n%s\n---\n正文\n' "$1" >"$R/.agents/rules/order.md"; }

git init -q -b dev "$R"
mkdir -p "$R/panel/internal/order/service" "$R/panel/frontend" "$R/.agents/rules" "$R/.agents/skills/verify" "$R/docs" "$R/pdnd"
echo 'package service' >"$R/panel/internal/order/service/quote.go"
echo 'package service' >"$R/panel/internal/order/service/quote_pg_test.go"
printf 'up:\n\ttrue\ntest-pg lint-go:\n\ttrue\nVAR := x\n' >"$R/panel/Makefile"
echo '{"scripts":{"lint":"true","typecheck":"true"}}' >"$R/panel/frontend/package.json"
echo '/out/' >"$R/.gitignore"
echo '# x' >"$R/docs/glossary.md"
echo '# a' >"$R/docs/a.md"
echo '# b' >"$R/docs/b.md"
printf 'x' >"$R/docs/$(printf 'latin1-\351.bin')"  # 非 UTF-8 的文件名不能让体检崩
cat >"$R/.agents/rules/order.md" <<'EOF'
---
globs:
  - "panel/internal/order/**"
---
- 报价在 `service/quote.go`；术语见 `glossary.md`。
EOF
printf -- '---\nname: verify\n---\n本地跑 `make up`。\n' >"$R/.agents/skills/verify/SKILL.md"
# docs-check.sh 的 ALLOW 里登记了 pdnd/AGENTS.md 可以写 runtime_compat.go（讲已删的兼容层）
printf -- '# pdnd\n\n- 兼容层（`runtime_compat.go`）已删除，不再恢复。\n' >"$R/pdnd/AGENTS.md"
cat >"$R/AGENTS.md" <<'EOF'
# 根说明

- 订单报价：`panel/internal/order/service/quote.go`，规则 `order.md`，见 verify skill 与 using-agent-browser skill。
- 文档：`docs/{a,b}.md`；`docs/a.md，docs/b.md`；`panel/internal/<名>/`；`v1/orders/:id`；`https://example.com/x/y.go`；`/etc/pandora/config.yaml`；运行时产物 `out/report.json`。
- Use this skill when needed; an official skill is fine.

```bash
make -C panel -j 4 test-pg PKG=./...
cd panel/frontend && npm run lint && npm run typecheck && make -C .. lint-go
```
EOF
git -C "$R" add -A && git -C "$R" commit -qm base

# 0
expect_ok 0
grep -q 'docs-check: ok' "$T/out" || fail '0: 应输出 ok'

# 1（目录留着，只删文件，免得测到的是目录不在）
git -C "$R" rm -q panel/internal/order/service/quote.go
expect_red 1 'AGENTS.md:3: 找不到 panel/internal/order/service/quote.go'
grep -qF '.agents/rules/order.md:5: 找不到 service/quote.go' "$T/out" || fail '1: 相对路径也应判红'
reset

# 3
git -C "$R" rm -q docs/glossary.md
expect_red 3 '.agents/rules/order.md:5: 找不到 glossary.md'
reset

# 4
git -C "$R" rm -q docs/b.md
expect_red 4 'AGENTS.md:4: 找不到 docs/b.md'
[ "$(grep -c 'AGENTS.md:4: 找不到 docs/b.md' "$T/out")" -eq 2 ] || fail '4: 花括号展开与全角逗号隔开的两处都应判红'
reset

# 5
globs 'globs:
  - "panel/internal/orders/**"'
expect_red 5 '.agents/rules/order.md:3: globs 里的 panel/internal/orders/** 匹配不到任何已跟踪的文件'
globs ''
expect_red 5b '.agents/rules/order.md:1: 规则文件头没有 globs'
reset

# 6
printf 'up:\n\ttrue\nlint-go:\n\ttrue\n' >"$R/panel/Makefile"
expect_red 6 'AGENTS.md:8: Makefile 里没有目标 test-pg（make test-pg）'
echo '{"scripts":{"lint":"true"}}' >"$R/panel/frontend/package.json"
expect_red 6b 'AGENTS.md:9: package.json 里没有脚本 typecheck（npm run typecheck）'
reset
printf 'up:\n\ttrue\ntest-pg:\n\ttrue\n' >"$R/panel/Makefile"
expect_red 6c 'AGENTS.md:9: Makefile 里没有目标 lint-go（make lint-go）'
reset

# 7
git -C "$R" mv .agents/skills/verify .agents/skills/verify-old
expect_red 7 'AGENTS.md:3: 没有叫 verify 的 skill'
reset

# 8 glob 的语义
globs 'globs:
  - "panel/internal/order"'
expect_red 8a '.agents/rules/order.md:3: globs 里的 panel/internal/order 匹配不到任何已跟踪的文件'
globs 'globs:
  - "*_pg_test.go"
  - "internal/order/**"'
expect_ok '8b 隐含 **/：*_pg_test.go 与 internal/order/** 都匹配到 panel 下的文件'
globs 'globs:
  - "../../panel/internal/order/**"
  - "./order.md"'
expect_ok '8c ../ 与 ./ 相对规则文件'
globs 'globs:
  - "../../../elsewhere/**"'
expect_red 8d '.agents/rules/order.md:3: globs 里的 ../../../elsewhere/** 指到了仓库外面'
grep -q Traceback "$T/out" && fail '8d: 不应打出调用栈'
globs 'globs:
  - "../panel/internal/order/**"'
expect_red 8e '.agents/rules/order.md:3: globs 里的 ../panel/internal/order/** 匹配不到任何已跟踪的文件'
globs "globs: [\"panel/internal/order/**\", 'docs/*.md']"
expect_ok '8f 流式写法'
globs 'globs: ["panel/internal/order/**", "docs/*.txt"]'
expect_red 8g '.agents/rules/order.md:2: globs 里的 docs/*.txt 匹配不到任何已跟踪的文件'
globs 'globs:
  # 订单
  - panel/internal/order/**  # 订单模块
  - docs/{a,c}.md'
expect_ok '8h 不带引号、行尾注释、花括号'
globs 'globs:
  - panel/internal/order/**  # 订单模块
  - docs/{c,d}.md  # 都不在'
expect_red 8i '.agents/rules/order.md:4: globs 里的 docs/{c,d}.md 匹配不到任何已跟踪的文件'
globs 'globs:
  - "panel/internal/order/**" extra'
expect_red 8j '.agents/rules/order.md:3: globs 的这一项看不懂'
# * 不跨目录；**/ 是整层目录，不是任意前缀；隐含的 **/ 也只补整层
globs 'globs:
  - "panel/internal/*.go"'
expect_red 8k '.agents/rules/order.md:3: globs 里的 panel/internal/*.go 匹配不到任何已跟踪的文件'
globs 'globs:
  - "panel/**/uote.go"'
expect_red 8l '.agents/rules/order.md:3: globs 里的 panel/**/uote.go 匹配不到任何已跟踪的文件'
globs 'globs:
  - "rder/**"'
expect_red 8m '.agents/rules/order.md:3: globs 里的 rder/** 匹配不到任何已跟踪的文件'
reset

# 9
echo '- 兼容层 `runtime_compat.go` 也删了。' >>"$R/AGENTS.md"
expect_red 9 'AGENTS.md:11: 找不到 runtime_compat.go'
grep -q 'pdnd/AGENTS.md' "$T/out" && fail '9: 登记过的 pdnd/AGENTS.md 不应判红'
reset

# 10（只删工作区的文件，不 git rm）
rm "$R/docs/a.md"
expect_red 10 'AGENTS.md:4: 找不到 docs/a.md'
reset

# 11（假 git：只有 check-ignore 出错）
mkdir -p "$T/bin"
cat >"$T/bin/git" <<EOF
#!/bin/sh
[ "\$1" = check-ignore ] && { echo 'fatal: boom' >&2; exit 128; }
exec $(command -v git) "\$@"
EOF
chmod +x "$T/bin/git"
rc=0; (cd "$R" && PATH="$T/bin:$PATH" bash "$SCRIPT") >"$T/out" 2>&1 || rc=$?
[ "$rc" -ne 0 ] || fail '11: check-ignore 出错时应判红'
grep -qF 'git check-ignore 出错' "$T/out" || fail '11: 应说明 check-ignore 出错'

# 12 连生产的示例命令（任意 .md，不只说明文件）：代码块第一行是防误执行头，heredoc 至多一个且收在块尾，行内代码里不写
ops() { printf '%s\n' "$@" >"$R/docs/ops.md"; }
G='exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑'
ops '# ops' '' '```bash' "$G" "ssh prod 'bash -s' <<'REMOTE'" 'systemctl status x' 'REMOTE' '```' '' \
  '```bash' "$G" "ssh prod 'cat' <<< \"x\"" 'ssh prod "echo \$((1<<3))"' '```' '' '```bash' 'echo 只在本机' '```' \
  '停服要先问用户；ssh 到 prod 之后的是面板机上的操作，`connect.sh` 先跑。' '' \
  '1. 列表里的块，头带缩进：' '' '   ```bash' "   $G" "   ssh -t prod 'bash -s' <<'EOF'" '   true' '   EOF' '   ```'
expect_ok '12a 带头、heredoc 收在块尾、<<< 与 << 位移不算 heredoc、不连生产的块不要头、说明里不写成代码的 ssh prod、列表里缩进的头'
# 通过的说明整份包进外层 heredoc 当一条命令跑（12-01 事故的样子：agent 的 shell 工具 bash -c 一整串，stdin 是空的；
# 各种结束符），假 ssh、scp 一次都不该被调到
mkdir -p "$T/fake"
printf '#!/bin/sh\necho "ssh $*" >>"%s/calls"\n' "$T" >"$T/fake/ssh"; sed 's/"ssh /"scp /' "$T/fake/ssh" >"$T/fake/scp"
chmod +x "$T/fake/ssh" "$T/fake/scp"
wrapped() {
  local tag
  for tag in REMOTE EOF; do
    (cd "$T" && PATH="$T/fake:$PATH" bash -c "cat >/dev/null <<'$tag'
$(cat "$R/docs/ops.md")" </dev/null) >/dev/null 2>&1 || true
  done
}
rm -f "$T/calls"; wrapped
[ ! -s "$T/calls" ] || fail "12a: 通过的说明被当脚本跑时调到了 ssh：$(cat "$T/calls")"
ops '```bash' "ssh prod 'systemctl stop x'" '```'
expect_red 12b 'docs/ops.md:2: 连生产的代码块第一行要是防误执行头'
ops '```bash' "$G" "ssh prod 'bash -s' <<'REMOTE'" 'true' 'REMOTE' "ssh prod 'systemctl stop x'" '```'
expect_red 12c 'docs/ops.md:3: heredoc 的结束行 REMOTE 要是这个代码块的最后一行'
ops '```bash' "$G" "ssh prod 'bash -s' <<'A'" 'A' "ssh prod 'bash -s' <<'B'" 'B' '```'
expect_red 12d 'docs/ops.md:5: 连生产的代码块里只放一个 heredoc'
ops "停服：\`ssh prod 'systemctl stop x'\`。"
expect_red 12e 'docs/ops.md:1: 连生产的命令写在了行内代码里'
ops '```bash' 'bash .agents/skills/prod-ops/deploy.sh status' '```'
expect_red 12f 'docs/ops.md:2: 连生产的代码块第一行要是防误执行头'
# 12-01 复审的反例：第一块带头、heredoc 收在块尾，说明里的行内代码不带引号。整份包进外层 heredoc 跑时在第一块的
# REMOTE 处截断，闭合的 ``` 与行内反引号拼成命令替换，假 ssh 真的收到了 systemctl stop。docs-check 要判红
ops '```bash' "$G" "ssh prod 'bash -s' <<'REMOTE'" 'true' 'REMOTE' '```' '' \
  '停服务：`ssh prod systemctl stop pandora-serve pandora-worker`' '' '```bash' "$G" 'true' '```'
rm -f "$T/calls"; wrapped
grep -q 'ssh prod systemctl stop pandora-serve pandora-workerbash' "$T/calls" 2>/dev/null || fail '12k: 反例没有复现（假 ssh 没被调到），用例本身不对'
expect_red 12k 'docs/ops.md:8: 连生产的命令写在了行内代码里'
for inl in "\`ssh -t prod 'x'\`" "\`ssh -o ConnectTimeout=5 root@prod x\`" "\`scp a.tgz prod:/tmp/\`" "\`rsync -a d/ prod:/var/x/\`" \
  "\`bash .agents/skills/prod-ops/deploy.sh rollback\`" "\`.agents/skills/prod-ops/check.sh\`" "\`\$(ssh prod cat /x)\`"; do
  ops "说明 $inl 结束"
  expect_red "12l $inl" 'docs/ops.md:1: 连生产的命令写在了行内代码里'
done
ops '说明 $(ssh prod cat /etc/x) 不在反引号里'
expect_red 12m 'docs/ops.md:1: 代码块外写了 $(ssh … prod …)'
ops '~~~bash' "ssh prod 'systemctl stop x'" '~~~'
expect_red 12n 'docs/ops.md:2: 连生产的代码块第一行要是防误执行头'
ops '说明：' '' "    ssh prod 'systemctl stop x'" '' '后文'
expect_red 12o 'docs/ops.md:3: 连生产的代码块第一行要是防误执行头'
ops '```bash' 'ssh -o ConnectTimeout=5 prod true' '```'
expect_red 12p 'docs/ops.md:2: 连生产的代码块第一行要是防误执行头'
ops '~~~bash' "$G" "ssh prod 'bash -s' <<'EOF'" 'true' 'EOF' "ssh prod 'systemctl stop x'" '~~~'
expect_red 12q 'docs/ops.md:3: heredoc 的结束行 EOF 要是这个代码块的最后一行'
ops '- 列表项：' '' '   ```bash' "   ssh prod 'systemctl stop x'" '   ```'
expect_red 12r 'docs/ops.md:4: 连生产的代码块第一行要是防误执行头'
# 四个反引号的围栏里可以有 ```，不提前收尾
ops '````markdown' '```bash' "ssh prod 'systemctl stop x'" '```' '````'
expect_red 12s 'docs/ops.md:2: 连生产的代码块第一行要是防误执行头'
# 面板机运维手册里会改状态的本机命令块也要带头；只读的不要；sql 块的头是 \quit；占位符里的 > 不算重定向；别的说明不管
mkdir -p "$R/panel/deploy"
rb() { printf '%s\n' "$@" >"$R/panel/deploy/RUNBOOK.md"; }
rb '```bash' 'systemctl status pandora-serve' "timeout 5 bash -c '</dev/tcp/<面板主机>/9443'" 'sudo edge-tls.sh status' '```' '' \
  '```bash' "$G" 'sudo systemctl restart pandora-serve' '```' '' '```sql' '\quit  -- 示例，勿执行：x' 'UPDATE t SET a = 1;' '```' '' \
  '```sql' '-- 只读' 'SELECT 1;' '```'
ops '```bash' 'sudo systemctl restart nginx' '```'
expect_ok '12g 只读块不要头、带头的写块、sql 块用 \quit、别的说明里的本机命令不管'
rb '```bash' '  sudo systemctl stop pandora-serve pandora-worker' '```'
expect_red 12h 'panel/deploy/RUNBOOK.md:2: 会改状态的本机命令块第一行要是防误执行头「exit 1'
rb '```sql' "$G" 'BEGIN;' "UPDATE t SET a = 1 WHERE id = '<id>';" 'COMMIT;' '```'
expect_red 12i 'panel/deploy/RUNBOOK.md:2: 会改状态的本机命令块第一行要是防误执行头「\quit'
rb '```bash' "pg -c \"SELECT pg_terminate_backend(<pid>);\"" 'sudo /opt/pandora/deploy/restore-postgres.sh --archive x' '```'
expect_red 12j 'panel/deploy/RUNBOOK.md:2: 会改状态的本机命令块'
reset

echo 'docs-check test: 54 cases passed'
