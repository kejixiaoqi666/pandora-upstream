#!/usr/bin/env bash
# 用 yq v4 提取真实步骤，在临时目录用假的 release.sh、签名脚本和 git 验证交接边界。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
WORKFLOW="${WORKFLOW:-$ROOT/.github/workflows/auto-release.yml}"
WORKFLOW=$(realpath "$WORKFLOW")
W=$(mktemp -d)
trap 'rm -rf "$W"' EXIT
cd "$W"
mkdir -p .agents/skills/{release,prod-ops/panel-pull}
export GITHUB_STEP_SUMMARY=$W/summary GITHUB_OUTPUT=$W/output

step() { yq -e ".jobs.release.steps[] | select(.name == \"$1\") | .$2" "$WORKFLOW"; }
require() { yq -e "$1" "$WORKFLOW" >/dev/null || { echo "缺少发版条件：$1"; exit 1; }; }
require '.on.workflow_run.workflows | contains(["Panel receipt"]) | not'
require '.on.workflow_run.workflows | contains(["Panel candidate", "Rollback compat"])'
# 绿灯闸等 dev 上每个 push 触发的 workflow 跑完，所以谁跑完都要重新 plan；漏了的只能等 30 分钟的时钟
# （2026-12-19 漏了最慢的 Node upgrade drill，带节点改动的版本晚发）。
for f in "$ROOT"/.github/workflows/*.yml; do
  yq -e '.on.push.branches // [] | any_c(. == "dev")' "$f" >/dev/null 2>&1 || continue
  name=$(yq '.name' "$f")
  NAME=$name yq -e '.on.workflow_run.workflows | any_c(. == strenv(NAME))' "$WORKFLOW" >/dev/null 2>&1 ||
    { echo "dev 的 CI「$name」跑完不会触发自动发版，加进 workflow_run.workflows"; exit 1; }
done
require '.on.workflow_dispatch.inputs.check.default == false'
# 排队写在 job 上：if 不成立的运行（PR、别的分支的 CI 跑完）不进队列，顶不掉排着的真运行（12-24：写在 workflow 上时
# 四次触发被空运行顶掉，只能等 30 分钟的时钟）。开关是这个 job 的第一步，不另起一台 runner；后面每一步都看它
require 'has("concurrency") | not'
require '(.jobs | length) == 3 and (.jobs | has("release")) and (.jobs | has("receipt")) and (.jobs | has("preverify"))'
require '.jobs.release.concurrency.group == "auto-release" and .jobs.release.concurrency.cancel-in-progress == false'
require '.jobs.release.if | (test("github.event_name != .workflow_run.") and test("workflow_run.name == .Release.") and
  test("workflow_run.head_branch == .dev.") and test("head_repository.full_name == github.repository"))'
require '.jobs.release.steps[0].id == "switch" and (.jobs.release.steps[0] | has("if") | not)'
require '[.jobs.release.steps[] | select(.id != "switch") | (.if // "") | select((test("^steps.switch.outputs.on == .true.") or test("^steps.handoff.outputs.version != ")) | not)] | length == 0'
[[ $(yq '.jobs.receipt.if' "$WORKFLOW") == "needs.release.outputs.claimed != '' && vars.PANEL_RECEIPT == 'on'" ]]
receipt=$ROOT/.github/workflows/panel-receipt.yml
yq -e '.concurrency == "panel-receipt" and .jobs.receive.outputs.wake == "${{ steps.append.outputs.wake }}" and
  .jobs.wake.needs == "receive" and .jobs.wake.permissions.actions == "write" and (.jobs.wake.permissions | length) == 1 and
  .jobs.wake.steps[0].env.GH_TOKEN == "${{ github.token }}"' "$receipt" >/dev/null
[[ $(yq '.jobs.wake.if' "$receipt") == "needs.receive.outputs.wake == 'true'" ]]
gh() { echo "$*" >>dispatch; }
export -f gh
GITHUB_REPOSITORY=test/repo bash -eo pipefail -c "$(yq -e '.jobs.wake.steps[].run' "$receipt")"
[[ $(cat dispatch) == 'workflow run auto-release.yml -R test/repo --ref main' ]]
require '.jobs.receipt.permissions.actions == "write" and .jobs.release.permissions.actions == "read"'
# 打完标签后让 dev 头补验：派发要 actions: write，单独一个 job，只有这一项权限；release job（App 令牌、签名密钥）仍只读
require '.jobs.preverify.needs == "release" and .jobs.preverify.permissions.actions == "write" and (.jobs.preverify.permissions | length) == 1 and
  .jobs.preverify.steps[0].env.GH_TOKEN == "${{ github.token }}" and (.jobs.preverify.steps | length) == 1 and
  .jobs.release.outputs.preverify == "${{ steps.ship.outputs.preverify }}"'
[[ $(yq '.jobs.preverify.if' "$WORKFLOW") == "needs.release.outputs.preverify == 'true'" ]]
: >dispatch
GITHUB_REPOSITORY=test/repo bash -eo pipefail -c "$(yq -e '.jobs.preverify.steps[].run' "$WORKFLOW")"
[[ $(cat dispatch) == 'workflow run rollback-compat.yml -R test/repo --ref dev' ]]
require '.jobs.release.steps[] | select(.id == "handoff") | .env.PANEL_PULL == "${{ vars.PANEL_PULL }}"'
require '.jobs.release.steps[] | select(.id == "sign") | (.env.VERSION == "${{ steps.handoff.outputs.version }}" and .env.SHA == "${{ steps.handoff.outputs.sha }}")'
[[ $(step 'release.sh plan, ship' if) == "steps.switch.outputs.on == 'true' && inputs.check != true" ]]
[[ $(step 'release.sh handoff' if) == "steps.switch.outputs.on == 'true' && inputs.check != true" ]]
[[ $(step 'Sign the panel claim' if) == "steps.handoff.outputs.version != '' && vars.PANEL_PULL == 'on'" ]]
[[ $(step 'Check the App can push main' if) == "steps.switch.outputs.on == 'true' && inputs.check == true" ]]
# 开关那一步真跑：on 才放行，别的值、读不到都算关
step 'Read .github/auto-release.env on dev' run >switch.sh
for c in 'AUTO_RELEASE=on:true' 'AUTO_RELEASE=off:false' '# AUTO_RELEASE=on:false' ':false'; do
  : >"$GITHUB_OUTPUT"
  CONTENT=${c%:*} RUNNER_TEMP=$W GITHUB_REPOSITORY=test/repo bash -eo pipefail -c 'gh() { printf "%s\n" "$CONTENT"; }; . ./switch.sh'
  [[ $(cat "$GITHUB_OUTPUT") == "on=${c##*:}" ]] || { echo "开关「${c%:*}」应当是 ${c##*:}：$(cat "$GITHUB_OUTPUT")"; exit 1; }
done
: >"$GITHUB_OUTPUT"; : >"$GITHUB_STEP_SUMMARY"
step 'Check the App can push main' run >check.sh
step 'release.sh plan, ship' run >plan.sh
step 'release.sh handoff' run >handoff.sh
step 'Sign the panel claim' run >sign.sh

git() { echo "$*" >>git.calls; }
export -f git
bash -eo pipefail check.sh
[[ $(cat git.calls) == 'push --dry-run origin HEAD:refs/heads/main' ]]

cat >.agents/skills/release/release.sh <<'STUB'
case $1 in
  plan)
    if [[ ! -f received ]]; then echo '已排队：v1.2.3 还在路上'; exit 4; fi
    [[ ! -f shipped ]] || exit 3
    echo 'ship testsha v1.2.4' ;;
  ship) echo "$2 $3" >>shipped; echo 'version v1.2.4'; [[ ! -f pending ]] || echo 'preverify dev' ;;
  handoff) touch called; cat result; exit "$RC" ;;
  *) exit 1 ;;
esac
STUB
echo 'echo "$1 $2" >>signed' >.agents/skills/prod-ops/panel-pull/sign.sh

# 排队后收件重算会发，新触发不重复发。
bash -eo pipefail plan.sh
grep -q 'v1.2.3' summary
[[ ! -e shipped ]]
touch received
bash -eo pipefail plan.sh
bash -eo pipefail plan.sh
[[ $(cat shipped) == 'testsha v1.2.4' ]]
# ship 打印 preverify dev（dev 上还有没进这一版的出包改动）才交给 preverify job；没打印就不派
[[ ! -s output ]]
rm shipped; touch pending
bash -eo pipefail plan.sh
[[ $(cat output) == 'preverify=true' ]]
: >output; rm pending

# handoff 之后会签名认领，开关未明确开启时连这一步也不能调用。
target='v2026.12.1 0123456789abcdef0123456789abcdef01234567'
echo "handoff $target" >result
for pull in '' off ON; do
  if PANEL_PULL=$pull RC=0 bash -eo pipefail handoff.sh >log 2>&1; then
    echo "FAIL PANEL_PULL=$pull 未拒绝自动交接"; exit 1
  fi
  grep -q '::error::.*PANEL_PULL' log
  [[ ! -e called && ! -s output ]]
done

: >output; : >signed
printf 'release: 测试\nhandoff %s\n' "$target" >result
PANEL_PULL=on RC=0 bash -eo pipefail handoff.sh
VERSION=$(sed -n 's/^version=//p' output)
SHA=$(sed -n 's/^sha=//p' output)
[[ -n $VERSION ]]
VERSION=$VERSION SHA=$SHA bash -eo pipefail sign.sh
[[ $(cat signed) == "$target" ]]

for rc in 3 4; do
  : >output; : >summary
  echo 'release: 暂不交接' >result
  PANEL_PULL=on RC=$rc bash -eo pipefail handoff.sh
  [[ ! -s output ]]
  grep -q "handoff 退出码 $rc" summary
done
echo '全部通过'
