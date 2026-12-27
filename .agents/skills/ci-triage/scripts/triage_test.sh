#!/usr/bin/env bash
# triage.sh「是不是接着别人的红」的契约用例。一次性 git 仓库加假 gh（真 jq 跑脚本里的查询），不连 GitHub。
# dev 上的推送（按提交先后判）：
#   a 之前最近一次是绿的：这次推送新弄红的
#   b 之前已经红着、失败步骤相同：接着最早红的那次，报出它的提交、跟进线程和连着红了几次；之后转绿了没有
#   c 之前已经红着、失败步骤不同：提示这次可能另有问题；只是多了跟着红的收尾步骤不算不同
#   d 紧挨着的前一次还没跑完：暂时不判（不当成新弄红的；再往前是红的也不当成接着别人的）
#   e 往回数到一次没跑完的：照样算接着别人的，说明最早红的那次还说不准
#   f 查不到 workflow 的历史、提交不在 dev 上：不判
# PR 的 run（按它开跑的时刻判）：
#   g 开跑时 dev 已经红着：报出先红的提交；dev 在它开跑之后才红的不算，是这条分支自己的红
#   h 开跑之前 dev 上的 run 还没跑完：暂时不判
# 别的：
#   i 手动触发的 run 不出这一节
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
S="$W/state"
mkdir -p "$W/bin" "$S"

# 假 gh：run list 与 api 按参数取 $S 下的 JSON，用真 jq 跑调用方给的查询。
# workflow 的历史按 --created 的 <= / >= 过滤（脚本分两头查）；fail-wf 存在时这类查询失败
cat >"$W/bin/gh" <<'EOF'
#!/usr/bin/env bash
S="$TRIAGE_TEST_STATE"
if [ "$1 $2" = "repo view" ]; then echo test/pandora; exit 0; fi
if [ "$1 $2" = "run view" ]; then
  [ ! -f "$S/log-$3" ] || cat "$S/log-$3"
  exit 0
fi
q="."; commit=""; wf=""; url=""; created=""; kind="$1"; shift
[ "$kind" != run ] || shift
while [ $# -gt 0 ]; do
  case "$1" in
    --jq) q="$2"; shift ;;
    --commit) commit="$2"; shift ;;
    --workflow) wf="$2"; shift ;;
    --created) created="$2"; shift ;;
    -R | --branch | --event | --limit | --json) shift ;;
    *) url="$1" ;;
  esac
  shift
done
if [ "$kind" = api ]; then
  id="${url#*/runs/}"; id="${id%%/*}"
  doc='{"jobs": []}'; [ ! -f "$S/jobs-$id.json" ] || doc="$(cat "$S/jobs-$id.json")"
elif [ -n "$commit" ]; then doc="$(cat "$S/commit-$commit.json")"
elif [ -n "$wf" ]; then
  [ ! -f "$S/fail-wf" ] || { echo "HTTP 502" >&2; exit 1; }
  case "$created" in
    '<='*) doc="$(jq -c --arg t "${created#<=}" '[.[] | select(.createdAt <= $t)]' "$S/wf.json")" ;;
    '>='*) doc="$(jq -c --arg t "${created#>=}" '[.[] | select(.createdAt >= $t)]' "$S/wf.json")" ;;
    *) echo "假 gh：workflow 的历史查询没带 --created" >&2; exit 9 ;;
  esac
else echo "假 gh 不认识：$kind $*" >&2; exit 9
fi
printf '%s' "$doc" | jq -r "$q"
EOF
chmod 0755 "$W/bin/gh"
export PATH="$W/bin:$PATH" TMPDIR="$W" TRIAGE_TEST_STATE="$S"
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test

git init -q -b dev "$W/repo"
cd "$W/repo"
TID=T-01234567-89ab-7cde-8f01-23456789abcd
commit() { # <说明> [尾注]：造一个提交，输出它的 sha
  echo "$1" >>f
  git add -A
  git commit -q -m "$1" ${2:+-m "$2"}
  git rev-parse HEAD
}
C1="$(commit 'feat: 先前是绿的')"
C2="$(commit 'feat: 先红的改动' "Amp-Thread-ID: https://ampcode.com/threads/$TID")"
C3="$(commit 'fix: 夹在中间的推送')"
C4="$(commit 'fix: 被查的推送')"
C5="$(commit 'fix: 之后的推送')"
git update-ref refs/remotes/origin/dev HEAD
# PR 的头：从 C3 分出去，不在 dev 上
git checkout -q --detach "$C3"
P="$(commit 'feat: PR 的头')"
git checkout -q dev

run() { # <id> <sha> <status> <conclusion> [开跑的分钟，缺省 id×10]：一条 dev 推送 run 的 JSON
  jq -cn --argjson id "$1" --arg sha "$2" --arg st "$3" --arg c "$4" --arg at "$(printf '2026-01-01T00:%02d:00Z' "${5:-$(($1 * 10))}")" \
    '{databaseId: $id, name: "W", headSha: $sha, headBranch: "dev", event: "push", status: $st, conclusion: (if $c == "" then null else $c end), createdAt: $at}'
}
history() { printf '%s\n' "$@" | jq -cs . >"$S/wf.json"; } # workflow W 在 dev 上的推送 run
steps() { # <run id> <失败的步骤名>
  jq -cn --arg s "$2" '{jobs: [{name: "job", conclusion: "failure", steps: [{name: "Set up", conclusion: "success"}, {name: $s, conclusion: "failure"}]}]}' >"$S/jobs-$1.json"
}
section() { awk '/^-- 是不是接着别人的红/{p=1; next} /^-- /{p=0} p'; }
triage() { # 查 C4 在 dev 上的红（run 4），输出「是不是接着别人的红」那一节
  run 4 "$C4" completed failure | jq -cs . >"$S/commit-$C4.json"
  bash "$HERE/triage.sh" "$C4" "$W/out" dev 2>&1 | section
}
triage_pr() { # 查 PR 头 P 的红（run 9，在 run 3 与 run 4 之间开跑）
  run 9 "$P" completed failure 35 | jq -c '.headBranch = "feat/x" | .event = "pull_request"' | jq -cs . >"$S/commit-$P.json"
  bash "$HERE/triage.sh" "$P" "$W/out" 2>&1 | section
}
check() { # <用例> <输出> <应有的片段>…
  local name=$1 out=$2 want
  shift 2
  for want in "$@"; do
    if ! grep -qF -- "$want" <<<"$out"; then
      echo "FAIL $name：缺「$want」"; printf '%s\n' "$out" | sed 's/^/    /'; FAILED=1; return
    fi
  done
  echo "ok   $name"
}
absent() { # <用例> <输出> <不该有的片段>…
  local name=$1 out=$2 bad
  shift 2
  for bad in "$@"; do
    if grep -qF -- "$bad" <<<"$out"; then
      echo "FAIL $name：不该有「$bad」"; printf '%s\n' "$out" | sed 's/^/    /'; FAILED=1; return
    fi
  done
  echo "ok   $name"
}
steps 2 'Browser paths'; steps 3 'Browser paths'; steps 4 'Browser paths'; steps 9 'Browser paths'

# a 之前最近一次（C3）是绿的
history "$(run 1 "$C1" completed success)" "$(run 3 "$C3" completed success)" "$(run 4 "$C4" completed failure)"
out="$(triage)"
check 'a 新弄红的' "$out" "这次推送新弄红的：之前最近一次（${C3:0:9}）是绿的" '还没有新的 run，这次就是最新的一次'
absent 'a 不说接着别人' "$out" '接着'

cat >"$S/log-4" <<'EOF'
--- FAIL: TestLimit (0.04s)
    limit_test.go:64: adapters.go has 813 lines
    limit_test.go:65: second error
FAIL
=== RUN   TestRetry
    retry_test.go:23: timeout
--- FAIL: TestRetry (0.00s)
=== RUN   TestOther
    other_test.go:17: unrelated
--- PASS: TestOther (0.00s)
EOF
out="$(bash "$HERE/triage.sh" "$C4" "$W/out" dev)"
check '首次失败也给出任务和步骤' "$out" 'job › Browser paths'
check 'Go 普通和详细模式均带首条报错' "$out" 'limit_test.go:64: adapters.go has 813 lines' 'retry_test.go:23: timeout'
absent '不串到别的测试' "$out" 'second error' 'unrelated'
rm "$S/log-4"

# b C2 先红，C3 跟着红，C4 是第三次；之后 C5 转绿。run 3 和被查的 run 4 创建时间相同，两头的查询都会回它，只算一次
history "$(run 1 "$C1" completed success)" "$(run 2 "$C2" completed failure)" "$(run 3 "$C3" completed failure 40)" \
  "$(run 4 "$C4" completed failure)" "$(run 5 "$C5" completed success)"
out="$(triage)"
check 'b 接着最早红的那次' "$out" "接着 ${C2:0:9} 的红" '连着红了 2 次推送' "再往前 ${C1:0:9} 是绿的" \
  "先红的提交：feat: 先红的改动；跟进线程 $TID" '失败步骤和它相同：job › Browser paths' "在 ${C5:0:9} 转绿了"
absent 'b 不说新弄红' "$out" '新弄红'
# 更早的红（C1）被绿的（C2）隔开，不算进这条链
history "$(run 1 "$C1" completed failure)" "$(run 2 "$C2" completed success)" "$(run 3 "$C3" completed failure)" "$(run 4 "$C4" completed failure)"
out="$(triage)"
check 'b 链到绿的为止' "$out" "接着 ${C3:0:9} 的红" '连着红了 1 次推送' "再往前 ${C2:0:9} 是绿的"
absent 'b 不算被隔开的红' "$out" "${C1:0:9}"
history "$(run 1 "$C1" completed success)" "$(run 2 "$C2" completed failure)" "$(run 3 "$C3" completed failure)" \
  "$(run 4 "$C4" completed failure)" "$(run 5 "$C5" completed success)"

# c 同一条链，但这次的失败步骤和先红的那次不同
steps 4 'Unit tests'
out="$(triage)"
check 'c 失败步骤不同' "$out" "接着 ${C2:0:9} 的红" '失败步骤和它不同（这次可能另有问题，照下面查）：这次「job › Unit tests」，它「job › Browser paths」'
# 最先失败的一步相同，这次只是多了一个跟着红的收尾步骤（always() 的 Job summary）：算相同
jq -cn '{jobs: [{name: "job", conclusion: "failure", steps: [{name: "Browser paths", conclusion: "failure"}, {name: "Job summary", conclusion: "failure"}]}]}' >"$S/jobs-4.json"
out="$(triage)"
check 'c 收尾步骤跟着红算相同' "$out" '失败步骤和它相同：job › Browser paths'
absent 'c 不把收尾步骤算进去' "$out" 'Job summary' '失败步骤和它不同'
steps 4 'Browser paths'

# d 紧挨着的前一次（C3）还没跑完，再往前是绿的；之后的（C5）还红着
history "$(run 1 "$C1" completed success)" "$(run 3 "$C3" in_progress '')" "$(run 4 "$C4" completed failure)" "$(run 5 "$C5" completed failure)"
out="$(triage)"
check 'd 前一次没跑完不判' "$out" '暂时不判：这次推送之前还有 1 次推送的 run 没跑完' "还红着（最新一次在 ${C5:0:9}）"
absent 'd 不说新弄红' "$out" '新弄红'
# 再往前（C2）是红的也一样：C3 绿了这次就是新弄红的，现在说不准
history "$(run 1 "$C1" completed success)" "$(run 2 "$C2" completed failure)" "$(run 3 "$C3" in_progress '')" "$(run 4 "$C4" completed failure)"
out="$(triage)"
check 'd 前一次没跑完、再往前红着也不判' "$out" '暂时不判：这次推送之前还有 1 次推送的 run 没跑完'
absent 'd 不说接着别人' "$out" '接着' '先红的提交'

# e C2、C3 都红，再往前的 C1 还没跑完：接着别人的红是确定的，最早红的是哪次说不准
history "$(run 1 "$C1" in_progress '')" "$(run 2 "$C2" completed failure)" "$(run 3 "$C3" completed failure)" "$(run 4 "$C4" completed failure)"
out="$(triage)"
check 'e 链上有没跑完的' "$out" "接着 ${C2:0:9} 的红" '连着红了 2 次推送' "再往前 ${C1:0:9} 的 run 还没跑完"
absent 'e 不说再往前是绿的' "$out" '是绿的'

# f workflow 的历史查不到；提交不在 dev 上
touch "$S/fail-wf"
out="$(triage)"
check 'f 查不到不判' "$out" '不判：查不到这个 workflow 在 dev 上的历史'
absent 'f 不下结论' "$out" '新弄红' '接着'
rm "$S/fail-wf"
run 8 "$P" completed failure | jq -cs . >"$S/commit-$P.json"
out="$(bash "$HERE/triage.sh" "$P" "$W/out" dev 2>&1 | section)"
check 'f 提交不在 dev 上不判' "$out" '不判：提交不在 origin/dev 最近 600 个提交里'

# g PR 的 run 在 C3 与 C4 的 run 之间开跑。那时 dev 已经连着红了两次（C2、C3）；C4 的红在它之后，不算进去
history "$(run 1 "$C1" completed success)" "$(run 2 "$C2" completed failure)" "$(run 3 "$C3" completed failure)" \
  "$(run 4 "$C4" completed failure)" "$(run 5 "$C5" completed success)"
out="$(triage_pr)"
check 'g PR 开跑时 dev 已经红着' "$out" "这次 run 开跑时 dev 上这个 workflow 就红着：从 ${C2:0:9} 起连着红了 2 次推送，再往前 ${C1:0:9} 是绿的" \
  "先红的提交：feat: 先红的改动；跟进线程 $TID" '失败步骤和它相同：job › Browser paths' "在 ${C5:0:9} 转绿了"
absent 'g 不说分支自己的红' "$out" '这条分支自己的红'
# 开跑时 dev 是绿的（C3），C4 之后才红：这条分支自己的红
history "$(run 1 "$C1" completed success)" "$(run 3 "$C3" completed success)" "$(run 4 "$C4" completed failure)"
out="$(triage_pr)"
check 'g dev 之后才红的不算' "$out" "这条分支自己的红：这次 run 开跑时 dev 上这个 workflow 最近一次（${C3:0:9}）是绿的"
absent 'g 不说 dev 红着' "$out" '就红着' '先红的提交' '之后：'

# h PR 开跑之前 dev 上的那次（C3）还没跑完
history "$(run 1 "$C1" completed success)" "$(run 3 "$C3" in_progress '')" "$(run 4 "$C4" completed failure)"
out="$(triage_pr)"
check 'h PR 前一次没跑完不判' "$out" '暂时不判：这次 run 开跑之前 dev 上还有 1 次推送的 run 没跑完'
absent 'h 不下结论' "$out" '这条分支自己的红' '就红着'

# i 手动触发的 run（headBranch 也是 dev）不出这一节
run 4 "$C4" completed failure | jq -c '.event = "workflow_dispatch"' | jq -cs . >"$S/commit-$C4.json"
out="$(bash "$HERE/triage.sh" "$C4" "$W/out" dev 2>&1)"
absent 'i 手动触发的不出这一节' "$out" '是不是接着别人的红'
check 'i 照常列出失败 run' "$out" '== 失败 run 4「W」'

[ "$FAILED" = 0 ] && echo "triage_test: 全部通过" || { echo "triage_test: 有失败"; exit 1; }
