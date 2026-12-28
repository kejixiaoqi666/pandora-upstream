#!/usr/bin/env bash
# verify-release.sh 的契约用例：临时仓库里造一个带每日定时任务的模块、一个缺陷修复提交与 track/ 登记，不连 GitHub。
# 管（xiaobai 12-12 定）：改到的模块里的定时任务按 UTC 算出生效后第一次执行（分销到期清理 04:17 那种要等到第二天）；
# 缺陷修复带出登记的验收条件，没登记的打印「验收 缺」；改了节点端的另记对象 pdnd（版本是最早含它的 v 标签）；只改说明的不用核验。
set -euo pipefail
VR="$(cd "$(dirname "$0")" && pwd -P)/verify-release.sh"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
export VERIFY_NO_FETCH=1 GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test
cd "$W"
git init -q
mkdir -p panel/internal/module/shop/task panel/internal/module/shop/service panel/internal/module/shop/handler pdnd docs
cat >panel/internal/module/shop/service/jobs.go <<'EOF'
package service
const TaskScan = "shop:scan"
EOF
cat >panel/internal/module/shop/task/task.go <<'EOF'
package task
const TypeSweep = "shop:sweep"
func (m *Module) Periodic() []jobs.Periodic {
	return []jobs.Periodic{
		{
			Cronspec: "17 4 * * *",
			Type:     TypeSweep,
		},
		{
			Cronspec: "@every 5m",
			Type:     service.TaskScan,
		},
	}
}
EOF
echo 'package handler' >panel/internal/module/shop/handler/handler.go
git add -A && git commit -qm init
printf 'package handler\nfunc r() { v1.POST("/shop/buy", h.buy) }\n' >panel/internal/module/shop/handler/handler.go
echo 'x' >panel/internal/module/shop/service/fix.go
git add -A && git commit -qm 'fix(shop): 清理翻页'
FIX="$(git rev-parse HEAD)"
git tag -a "track/${FIX:0:12}/T-00000000-0000-0000-0000-000000000001" -m $'跟进线程：T-00000000-0000-0000-0000-000000000001（外部 PR #9：清理翻页\n验收：有到期满 30 天的分销订阅时清理任务处理完一页以上 → 预期 purged 等于到期数）' "$FIX"
# 2026-12-19 起外部 PR 的验收条件只在合并说明里（pr-merge.sh 不再推 track/）
echo 'y' >panel/internal/module/shop/service/fix.go
git add -A && git commit -qm 'fix(shop): 再修一次 (#10)' -m $'修了 z\n验收：连点两次购买 → 只建一个订单' -m 'Amp-Thread-ID: https://ampcode.com/threads/T-00000000-0000-0000-0000-000000000001'
FIX2="$(git rev-parse HEAD)"
echo 'x' >pdnd/main.go; git add -A && git commit -qm 'fix(pdnd): 收掉子流'
PD="$(git rev-parse HEAD)"
echo 'x' >docs/a.md; git add -A && git commit -qm 'docs: 说明'
DOC="$(git rev-parse HEAD)"

check() { # <用例> <输出> <要有的行…>
  local name="$1" out="$2" w
  shift 2
  for w in "$@"; do grep -qxF -- "$w" <<<"$out" || { echo "FAIL $name：没有「$w」"; printf '%s\n' "$out"; FAILED=1; return; }; done
  echo "ok   $name"
}
out="$(bash "$VR" "$FIX" --since 2026-12-12T05:00:00Z)"
check a.缺陷修复与每日任务 "$out" \
  "对象 panel 还没上" "类型 缺陷修复 定时任务" \
  "任务 shop:sweep 17 4 * * * 生效后第一次 2026-12-13T04:17:00Z" \
  "任务 shop:scan @every 5m 生效后第一次 2026-12-12T05:05:00Z" \
  "验收 有到期满 30 天的分销订阅时清理任务处理完一页以上 → 预期 purged 等于到期数" \
  "args --routes POST:/v1/shop/buy --tasks shop:sweep,shop:scan --since 2026-12-12T05:00:00Z" \
  "not-before 2026-12-13T04:27:00Z"
out="$(bash "$VR" "$FIX" --since 2026-12-12T03:00:00Z)"
check b.当天还没到点 "$out" "任务 shop:sweep 17 4 * * * 生效后第一次 2026-12-12T04:17:00Z"
check b2.合并说明里的验收 "$(bash "$VR" "$FIX2")" "验收 连点两次购买 → 只建一个订单"
out="$(bash "$VR" "$PD")"
check c.节点端 "$out" "对象 pdnd 还没上" "类型 节点程序 缺陷修复" "验收 缺（从提交说明与关联线程补出原触发条件和修好后的预期，再核）"
out="$(bash "$VR" "$DOC")"
check d.只改说明 "$out" "对象 无（只改说明、skill、测试、CI，不用核验）"
mkdir -p .githooks .amp
touch .githooks/pre-push .amp/services.yaml
git add -A && git commit -qm 'ci: 合入前检查'
check d2.开发工具不用等发版 "$(bash "$VR" HEAD)" '对象 无（只改说明、skill、测试、CI，不用核验）'
echo 'x' >panel/main.go; echo 'x' >.githooks/pre-push
git add -A && git commit -qm 'feat(shop): 增加搜索'
check e.混合提交仍验新功能 "$(bash "$VR" HEAD)" '对象 panel 还没上' '类型 新功能' '验收 缺（从需求和关联线程补出谁做什么、应看到什么结果，再核）'
echo 'y' >panel/main.go
git add -A && git commit -qm 'feat(shop): 搜索无结果时给提示' -m 'Accept: 顾客搜索不存在的商品 → 显示无结果'
check e2.新功能带出预期 "$(bash "$VR" HEAD)" '验收 顾客搜索不存在的商品 → 显示无结果'
echo 'z' >panel/main.go
git add -A && git commit -qm 'fix(shop): 保留备用渠道' -m $'验收：\n- 重启后只列备用\n  主收恢复后再列出\n- 反例：一次抖动不暂停（仍可用）' -m '跑了什么：重启测试'
check e3.验收列表 "$(bash "$VR" HEAD)" '验收 - 重启后只列备用 主收恢复后再列出 - 反例：一次抖动不暂停（仍可用）'
echo 'w' >panel/main.go
git add -A && git commit -qm 'feat(admin): 限制权限' -m $'验收条件（生产只读能看）：客服（只读）：能读工单\n反例：读用户回 403。\n跑了什么：权限测试' \
  -m $'Accept: 管理员仍能\n读用户。' -m $'Accept: 吊销后\n  返回 401\nAccept: 过期也返回 401\nAmp-Thread-ID: example\nCo-authored-by: t <t@example.test>'
check e4.多段与尾注 "$(bash "$VR" HEAD)" '验收 客服（只读）：能读工单 反例：读用户回 403。' '验收 管理员仍能 读用户。' '验收 吊销后 返回 401' '验收 过期也返回 401'
echo 'v' >panel/main.go
git add -A && git commit -qm 'fix(shop): 没写预期' -m $'验收：\n没试的：登录\nAccept:\nAmp-Thread-ID: example'
check e5.空标题不算验收 "$(bash "$VR" HEAD)" '验收 缺（从提交说明与关联线程补出原触发条件和修好后的预期，再核）'
# 节点端版本号是最早含它的 v 标签（v2 被跳过没上生产，v3 带着同一份节点包上了），面板回滚了的版本不算上了生产
git tag v1 "$FIX2"; git tag prod/v1 "$FIX2"
git tag v2 "$PD"; git tag v3 "$DOC"; git tag prod/v3 "$DOC"; git tag prod/v4 "$DOC"; git tag prod-failed/v4 "$DOC"
check f.面板回滚不算上了 "$(bash "$VR" "$FIX")" '对象 panel v3' '替代 v1 v3'
check g.节点端版本取最早含它的v标签 "$(bash "$VR" "$PD")" '对象 pdnd v2'
# 真走 git commit：缺失时提醒但提交成功，多行和多条按上线时的段数算，不把正文写进钩子日志。
mkdir -p .agents/skills/verify
cp "$VR" .agents/skills/verify/
cp "$(dirname "$VR")/../../../.githooks/commit-msg" .githooks/
git config core.hooksPath .githooks
out=$(git commit --allow-empty -qm 'fix: 未写预期' -m $'验收：\n# 注释不算' 2>&1)
check h.只提醒 "$out" 'commit-msg: 未读到验收条件，请补 Accept: 谁做什么 → 应看到什么。'
out=$(git commit --allow-empty -qm 'feat(shop): 搜索' -m $'验收：\n- 顾客能搜到商品\nAccept: 下架后搜不到' 2>&1)
check h2.提交时计数 "$out" 'commit-msg: 读到 2 段验收条件。'
[[ $out != *商品* ]] || { echo 'FAIL 钩子回显了正文'; FAILED=1; }
out=$(git commit --allow-empty -qm 'fix: 清理' -m $'验收 已下架的不显示\nAccept:\nAmp-Thread-ID:example' 2>&1)
check h3.漏写一段也提醒 "$out" '验收条件中有空段，请核对提交说明。' 'commit-msg: 读到 1 段验收条件。'
exit "$FAILED"
