#!/usr/bin/env bash
# auto-release.yml 交升级的两步（「release.sh handoff」与「Hand the upgrade to the ops project」）的工作流级回归测试：
# 用 yq 从工作流里原样取出这两步的 run 脚本，照 Actions 的 shell（bash --noprofile --norc -e -o pipefail）、
# 步骤间的 GITHUB_OUTPUT 与 if 条件串起来跑；release.sh 换成按场景打印的假脚本，交接 webhook 换成本机的 HTTP 服务，
# 核这一轮有没有真发出请求、请求体与签名对不对。
# 12-12 v2026.12.1797035777 的重交：摘要为空时 grep -v 退 1，这一步红，webhook 一次都没再敲；摘要超过 6000 字时
# head -c 先退、前面吃 SIGPIPE，同样红（这时 prod-start/ 已经推了）。
# 用法：bash .agents/skills/release/auto-release_test.sh（要 yq v4、python3、curl、jq；WORKFLOW 可换成别的版本的文件）
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
WORKFLOW="${WORKFLOW:-$ROOT/.github/workflows/auto-release.yml}"
command -v yq >/dev/null || { echo "要 yq v4（GitHub 的 ubuntu-latest 自带）"; exit 2; }
W="$(mktemp -d)"
SRV_PID=""
trap '[ -z "$SRV_PID" ] || kill "$SRV_PID" 2>/dev/null; rm -rf "$W"' EXIT
FAILED=0
fail() { echo "FAIL $1：$2"; FAILED=1; CF=1; }

step() { yq -e ".jobs.release.steps[] | select(.name == \"$1\") | .$2" "$WORKFLOW"; }
step "release.sh handoff" run >"$W/handoff.sh" || { echo "工作流里找不到「release.sh handoff」这一步"; exit 2; }
step "Hand the upgrade to the ops project" run >"$W/hook.sh" || { echo "工作流里找不到交接 webhook 那一步"; exit 2; }
# 交接那一步只靠 handoff 的 version 输出触发；条件改了这里的串法也得跟着改
hook_if="$(step "Hand the upgrade to the ops project" if)"
[[ "$hook_if" == *"steps.handoff.outputs.version != ''"* ]] || { echo "交接那一步的 if 变了：$hook_if"; exit 2; }
require() { yq -e "$1" "$WORKFLOW" >/dev/null || { echo "缺少发版条件：$1"; exit 1; }; }
require '.on.workflow_run.workflows[] | select(. == "Panel receipt")'
require '.jobs.switch.if | (contains("Panel receipt") and contains("main") and contains("success"))'
require '.jobs.receipt.permissions.actions == "write" and .jobs.release.permissions.actions == "read"'
[[ $hook_if == *"vars.PANEL_PULL != 'on'"* ]] || exit 1

# 19:29:08 排队、19:29:28 收件。用真实步骤验证重算会发，新触发不重复发。
step "release.sh plan, ship" run >"$W/plan.sh" || exit 2
(
  set -e
  cd "$W"
  mkdir -p .agents/skills/release
  cat >.agents/skills/release/release.sh <<'STUB'
case $1 in
  plan)
    if [[ ! -f received ]]; then echo '已排队：v1.2.3 还在路上'; exit 4; fi
    [[ ! -f shipped ]] || exit 3
    echo 'ship testsha v1.2.4' ;;
  ship) echo "$2 $3" >>shipped; echo 'version v1.2.4' ;;
esac
STUB
  export GITHUB_STEP_SUMMARY=$W/summary
  bash -eo pipefail plan.sh
  grep -q 'v1.2.3' summary && [[ ! -e shipped ]] || exit 1
  touch received
  bash -eo pipefail plan.sh
  bash -eo pipefail plan.sh
  [[ $(cat shipped) == 'testsha v1.2.4' ]]
) || { echo 'FAIL 排队后收件重算'; exit 1; }

# 交接 webhook：本机 HTTP 服务，每个请求的头与体各存一份，回 200
mkdir -p "$W/req"
python3 -I -c '
import http.server, os, sys
d = sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        n = len(os.listdir(d)) // 2
        body = self.rfile.read(int(self.headers["Content-Length"]))
        open(f"{d}/{n}.body", "wb").write(body)
        open(f"{d}/{n}.sig", "w").write(self.headers.get("X-Release-Signature", ""))
        self.send_response(200); self.end_headers()
    def log_message(self, *a): pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
open(sys.argv[2], "w").write(str(s.server_port))
s.serve_forever()
' "$W/req" "$W/port" &
SRV_PID=$!
for _ in $(seq 50); do [ -s "$W/port" ] && break; sleep 0.1; done
[ -s "$W/port" ] || { echo "本机 webhook 起不来"; exit 2; }
HOOK_URL="http://127.0.0.1:$(cat "$W/port")/hook"
HOOK_SECRET="test-hmac-secret"
SHA=0123456789abcdef0123456789abcdef01234567

# 跑一个场景：假 release.sh 打印 $2、退出 $3；照工作流串两步，记两步的退出码与发出的请求数
run_case() {
  local name="$1" out="$2" rc="$3" t="$W/case"; CF=0
  rm -rf "$t" "$W/req"/*; mkdir -p "$t/repo/.agents/skills/release" "$t/tmp"
  printf '%s\n' "$out" >"$t/out.txt"
  printf 'cat %q\nexit %s\n' "$t/out.txt" "$rc" >"$t/repo/.agents/skills/release/release.sh"
  : >"$t/output"; : >"$t/summary"
  HS_RC=0
  (cd "$t/repo" && GITHUB_OUTPUT="$t/output" GITHUB_STEP_SUMMARY="$t/summary" RUNNER_TEMP="$t/tmp" \
    bash --noprofile --norc -e -o pipefail "$W/handoff.sh") >"$t/handoff.log" 2>&1 || HS_RC=$?
  HOOK_RC=skipped
  local version sha
  version="$(sed -n 's/^version=//p' "$t/output")"
  sha="$(sed -n 's/^sha=//p' "$t/output")"
  if [ "$HS_RC" = 0 ] && [ -n "$version" ]; then
    HOOK_RC=0
    (cd "$t/repo" && VERSION="$version" SHA="$sha" RUN_URL="https://example.test/run/1" HOOK_URL="$HOOK_URL" \
      HOOK_SECRET="$HOOK_SECRET" GITHUB_RUN_ID=1 GITHUB_RUN_ATTEMPT=1 GITHUB_STEP_SUMMARY="$t/summary" RUNNER_TEMP="$t/tmp" \
      bash --noprofile --norc -e -o pipefail "$W/hook.sh") >"$t/hook.log" 2>&1 || HOOK_RC=$?
  fi
  SENT=$(( $(find "$W/req" -name '*.body' | wc -l) ))
  [ "$HS_RC" = 0 ] || { fail "$name" "release.sh handoff 这一步退出 $HS_RC：$(tail -n 3 "$t/handoff.log")"; return; }
  [ "$HOOK_RC" = 0 ] || [ "$HOOK_RC" = skipped ] || fail "$name" "交接那一步退出 $HOOK_RC：$(tail -n 3 "$t/hook.log")"
}

# 核唯一的那个请求：签名、种类、版本、提交，摘要等于 $2
check_request() {
  local name="$1" want="$2" body="$W/req/0.body" sig
  [ "$SENT" = 1 ] || { fail "$name" "应该发 1 个交接请求，实际 $SENT 个"; return; }
  sig="$(K="$HOOK_SECRET" python3 -I -c 'import hashlib, hmac, os, sys; print(hmac.new(os.environ["K"].encode(), sys.stdin.buffer.read(), hashlib.sha256).hexdigest())' <"$body")"
  [ "$(cat "$W/req/0.sig")" = "sha256=$sig" ] || fail "$name" "签名对不上"
  [ "$(jq -r '[.kind, .release, .commit] | join(" ")' "$body")" = "handoff v2026.12.1 $SHA" ] \
    || fail "$name" "请求体不对：$(jq -c '{kind, release, commit}' "$body")"
  [ "$(jq -j .summary "$body")" = "$want" ] || fail "$name" "摘要不对（$(jq -j .summary "$body" | wc -c) 字节）"
  [ "$CF" = 1 ] || echo "PASS $name"
}

# 1. 重交：除了最后一行全是 release: 行，摘要为空，照样要再敲一次 webhook
run_case "重交（空摘要）" "release: v2026.12.1 还在升级（有 prod-start/、还没有 prod/、prod-failed/），等它
重交：v2026.12.1 $SHA" 4
check_request "重交（空摘要）" ""

# 2. 首次交接，普通摘要：去掉 release: 行与最后一行
run_case "首交（普通摘要）" "== 升级生产：v2026.11.9 → v2026.12.1 ==
迁移升级：直接升
release: 夜里也能升
守护期：短守
handoff v2026.12.1 $SHA" 0
check_request "首交（普通摘要）" "== 升级生产：v2026.11.9 → v2026.12.1 ==
迁移升级：直接升
守护期：短守"

# 3. 首次交接，摘要远超 6000 字节（超过管道缓冲，截断处不能让这一步红），截成前 6000 字节
big="== 升级生产：v2026.11.9 → v2026.12.1 ==
$(for i in $(seq 1 4000); do echo "  - panel/internal/module/x/file_$i.go"; done)"
run_case "首交（超长摘要）" "$big
handoff v2026.12.1 $SHA" 0
check_request "首交（超长摘要）" "$(printf '%s\n' "$big" | head -c 6000)"

# 4. 不用交（3）、人手动升的在等（4，不打重交）、夜里不交（5）：这一步绿，不发请求
for c in "3|release: v2026.12.1 已有结果标签，不用交" "4|release: v2026.12.1 还在升级，等它" "5|release: 夜里不交 v2026.12.1"; do
  run_case "退出码 ${c%%|*} 不交" "${c#*|}" "${c%%|*}"
  [ "$SENT" = 0 ] || fail "退出码 ${c%%|*} 不交" "不该发请求，发了 $SENT 个"
  [ "$HOOK_RC" = skipped ] || fail "退出码 ${c%%|*} 不交" "交接那一步不该跑"
  grep -q "handoff 退出码 ${c%%|*}" "$W/case/summary" || fail "退出码 ${c%%|*} 不交" "摘要里没记退出码"
  [ "$CF" = 1 ] || echo "PASS 退出码 ${c%%|*} 不交"
done

[ "$FAILED" = 0 ] && echo "全部通过" || exit 1
