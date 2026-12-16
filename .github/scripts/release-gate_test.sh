#!/usr/bin/env bash
# release-gate.sh 的契约用例（12-12：查不到不等于正常，没启动不等于通过）。一次性 git 仓库加假 gh，不连 GitHub：
#   a 历史 dev run 查询失败、标签提交的查询成功：不放行（原来两次查询在一个管道里，整体退 0）
#   b 区间里改了面板 Go，panel-newstack 一次都没启动：不放行；设了 GATE_DISPATCH_REF 就补跑，补跑绿了放行
#   c 必跑的都绿：放行；区间里有一个红：不放行
#   d 必跑的 run 早于最后一次改动它路径的提交（后面那次推送没启动它）：不放行
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
S="$W/state"
mkdir -p "$W/bin" "$S"

# 假 gh：api 按 URL 取 $S 下的文件（fail-<名> 存在就失败），workflow run 记一笔并按 $S/dispatch-result 造一个 run
cat >"$W/bin/gh" <<EOF
#!/usr/bin/env bash
S="$S"
if [ "\$1" = workflow ] && [ "\$2" = run ]; then exit 0; fi
if [ "\$1" = api ] && [[ "\$*" == *"/dispatches"* ]]; then
  f="\$*"; f="\${f##*/workflows/}"; f="\${f%%/dispatches*}"
  echo "\$f" >>"\$S/dispatched"
  id=\$(( 500000 + RANDOM ))
  if [ -f "\$S/dispatch-result" ]; then
    jq -c --arg f "\$f" --arg c "\$(cat "\$S/dispatch-result")" --arg sha "\$(cat "\$S/tagsha")" --argjson id "\$id" \
      '{id: \$id, name: \$f, path: (".github/workflows/" + \$f), workflow_id: \$f, head_branch: "v1", head_sha: \$sha,
        event: "workflow_dispatch", status: "completed", conclusion: \$c, created_at: (now | todate), html_url: "x"}' -n >>"\$S/sha-runs"
  fi
  echo "\$id"; exit 0
fi
[ "\$1" = api ] || { echo "假 gh 不认识：\$*" >&2; exit 9; }
url=""; q="."; shift; while [ \$# -gt 0 ]; do case "\$1" in --jq) q="\$2"; shift ;; --paginate) ;; *) url="\$1" ;; esac; shift; done
case "\$url" in
  *releases*) n=releases; doc='[{"tag_name":"v0","draft":false}]' ;;
  *"runs?branch=dev"*) n=dev-runs; doc="{\"workflow_runs\": [\$(paste -sd, "\$S/dev-runs" 2>/dev/null)]}" ;;
  *"runs?head_sha="*) n=sha-runs; doc="{\"workflow_runs\": [\$(paste -sd, "\$S/sha-runs" 2>/dev/null)]}" ;;
  *pandora-native.yml/runs*)
    n=native; doc='{"workflow_runs": [{"id": 7, "head_sha": "'"\$(cat "\$S/tagsha")"'", "event": "push"}]}'
    if [[ \$url == *per_page=10 ]]; then
      if [ -f "\$S/older" ]; then doc='{"workflow_runs": []}'; fi
      if [ -f "\$S/partial" ]; then echo "7 \$(cat "\$S/tagsha")"; exit 1; fi
      if [ -f "\$S/skipped" ]; then doc=\$(jq '.workflow_runs[0].id=8' <<<"\$doc"); fi
    else
      touch "\$S/full"
      if [ -f "\$S/partial" ]; then doc='{"workflow_runs": []}'; fi
    fi ;;
  */8/jobs*) n=jobs; doc='{"jobs": [{"name": "Native ARM64 race", "conclusion": "skipped"}]}' ;;
  */jobs*) n=jobs; doc='{"jobs": [{"name": "Native ARM64 race", "conclusion": "success"}]}' ;;
  *) echo "假 gh 不认识：\$url" >&2; exit 9 ;;
esac
[ ! -f "\$S/fail-\$n" ] || { echo "HTTP 502" >&2; exit 1; }
printf '%s' "\$doc" | jq -r "\$q"
EOF
chmod 0755 "$W/bin/gh"
export PATH="$W/bin:$PATH" GITHUB_REPOSITORY=test/pandora GATE_WAIT_SECONDS=0 GATE_POLL_SECONDS=0
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test

git init -q -b dev "$W/repo"
cd "$W/repo"
# GitHub runner 上 git 缺省转义非 ASCII 路径；本机全局关了也照 runner 来
git config core.quotePath true
mkdir -p .github/scripts .github/workflows panel/internal/x docs
cp "$HERE/release-gate.sh" "$HERE/required-workflows.sh" .github/scripts/
wf() { # <文件> <paths，空格分隔；空是不过滤>
  { printf 'name: %s\non:\n  workflow_dispatch:\n  push:\n    branches: [dev]\n' "$1"
    if [ -n "$2" ]; then printf '    paths:\n'; set -f; for p in $2; do printf '      - "%s"\n' "$p"; done; set +f; fi
    printf 'jobs: {}\n'; } >".github/workflows/$1"
}
wf gitleaks.yml ""
wf panel-newstack.yml 'panel/** !**/*.md'
git add -A; git commit -q -m base; git tag v0
echo a >panel/internal/x/a.go; git add -A; git commit -q -m go; GO="$(git rev-parse HEAD)"
echo d >docs/x.md; git add -A; git commit -q -m docs; TAG="$(git rev-parse HEAD)"
echo "$TAG" >"$S/tagsha"

run_json() { # <workflow> <提交> <结论>
  jq -cn --arg f "$1" --arg sha "$2" --arg c "$3" '{id: ((now*1000|floor) % 100000000), name: $f, path: (".github/workflows/" + $f),
    workflow_id: $f, head_branch: "dev", head_sha: $sha, event: "push", status: "completed", conclusion: $c,
    created_at: "2026-12-12T00:00:00Z", html_url: "x"}'
}
reset() { rm -f "$S"/dev-runs "$S"/sha-runs "$S"/fail-* "$S"/dispatched "$S"/dispatch-result; }
gate() { rc=0; out="$(bash .github/scripts/release-gate.sh "$TAG" 2>&1)" || rc=$?; }
expect() { # <名字> <期望退出码> <输出里要有的字>
  if [ "$rc" = "$2" ] && grep -q -- "$3" <<<"$out"; then echo "PASS $1"
  else echo "FAIL $1：期望 $2 与「$3」，实际 $rc：$(tail -n 3 <<<"$out")"; FAILED=1; fi
}
green() { reset; { run_json gitleaks.yml "$TAG" success; run_json panel-newstack.yml "$GO" success; } >"$S/dev-runs"
  run_json gitleaks.yml "$TAG" success >"$S/sha-runs"; }

# c 必跑的都绿
green; gate; expect "c 必跑的都绿：放行" 0 'ARM64 覆盖'
if [[ -f $S/full ]]; then echo 'FAIL 最近的 ARM64 已覆盖却仍翻遍历史'; FAILED=1; fi
touch "$S/older"
gate; expect '最近十次无证据时仍查历史' 0 'ARM64 覆盖'
rm -f "$S/older"
touch "$S/skipped"
gate; expect '跳过的 job 不算，继续核验历史' 0 'ARM64 覆盖：pandora-native run 7'
rm -f "$S/skipped"
touch "$S/partial"
gate; expect '查询失败不能采信残留输出' 1 '找不到覆盖标签提交'
rm -f "$S/partial"
# a 历史 run 查不到、标签提交的查得到：不放行
green; touch "$S/fail-dev-runs"; gate; expect "a 历史 run 查询失败：不放行" 1 '查不到 dev 推送的 run'
green; touch "$S/fail-releases"; gate; expect "a Release 列表查询失败：不放行" 1 '查不到已发布的 Release'
# c 区间里一个红的
reset; { run_json gitleaks.yml "$TAG" success; run_json panel-newstack.yml "$GO" failure; } >"$S/dev-runs"
gate; expect "c 区间里有红的：不放行" 1 '没过的'
# b 改了面板 Go，panel-newstack 没启动
reset; run_json gitleaks.yml "$TAG" success >"$S/dev-runs"
gate; expect "b 必跑的没启动：不放行" 1 'panel-newstack.yml'
reset; run_json gitleaks.yml "$TAG" success >"$S/dev-runs"; echo success >"$S/dispatch-result"
rc=0; out="$(GATE_DISPATCH_REF=v1 GATE_WAIT_SECONDS=5 GATE_POLL_SECONDS=1 bash .github/scripts/release-gate.sh "$TAG" 2>&1)" || rc=$?
expect "b 补跑绿了：放行" 0 'ARM64 覆盖'
grep -qx panel-newstack.yml "$S/dispatched" || { echo "FAIL b 没补跑 panel-newstack.yml"; FAILED=1; }
reset; run_json gitleaks.yml "$TAG" success >"$S/dev-runs"; echo failure >"$S/dispatch-result"
rc=0; out="$(GATE_DISPATCH_REF=v1 GATE_WAIT_SECONDS=5 GATE_POLL_SECONDS=1 bash .github/scripts/release-gate.sh "$TAG" 2>&1)" || rc=$?
expect "b 补跑红了：不放行" 1 '没过的'
# plan 的口径（GATE_MISSING_OK=1）：只缺 run 放行并说要补跑；有红的照样不放行
reset; run_json gitleaks.yml "$TAG" success >"$S/dev-runs"
rc=0; out="$(GATE_MISSING_OK=1 bash .github/scripts/release-gate.sh "$TAG" 2>&1)" || rc=$?
expect "plan 只缺 run：放行，发版时补跑" 0 '发版时补跑：panel-newstack.yml'
reset; { run_json gitleaks.yml "$TAG" failure; } >"$S/dev-runs"
rc=0; out="$(GATE_MISSING_OK=1 bash .github/scripts/release-gate.sh "$TAG" 2>&1)" || rc=$?
expect "plan 缺 run 又有红的：不放行" 1 '没过的'
# 重试发版：标签上以前手动跑绿过（早于这次补跑），这次补跑还没出结果：不拿旧的当这次的
reset; run_json gitleaks.yml "$TAG" success >"$S/dev-runs"
# 旧的手动 run 建立时间与这次补跑同一时刻（时间界分不出），只能靠 run id 认
{ run_json gitleaks.yml "$TAG" success; run_json panel-newstack.yml "$TAG" success | jq -c '.event = "workflow_dispatch" | .head_branch = "v1" | .created_at = (now | todate)'; } >"$S/sha-runs"
rc=0; out="$(GATE_DISPATCH_REF=v1 GATE_WAIT_SECONDS=3 GATE_POLL_SECONDS=1 bash .github/scripts/release-gate.sh "$TAG" 2>&1)" || rc=$?
expect "以前手动跑的不算这次补跑" 1 '补跑还没出结果'
# 同一个提交、同一分支上，推送 run 红了、之后有人手动跑绿了：手动的不顶替推送的结论
reset; { run_json gitleaks.yml "$TAG" failure; run_json panel-newstack.yml "$GO" success
  run_json gitleaks.yml "$TAG" success | jq -c '.event = "workflow_dispatch" | .created_at = "2026-12-12T05:00:00Z"'; } >"$S/dev-runs"
gate; expect "手动 run 不盖推送的红灯" 1 '没过的'
# d panel-newstack 的 run 在更早的提交上，后面又改了面板却没启动它
echo b >>panel/internal/x/a.go; git add -A; git commit -q -m go2; TAG="$(git rev-parse HEAD)"; echo "$TAG" >"$S/tagsha"
green; gate; expect "d 必跑的 run 早于最后一次改动：不放行" 1 'panel-newstack.yml'

# 文件名被 git 转义（中文）：照样算进必跑清单，panel-newstack 没启动就不放行
PREV="$TAG"
echo c >"panel/internal/x/中文.go"; git add -A; git commit -q -m zh; TAG="$(git rev-parse HEAD)"; echo "$TAG" >"$S/tagsha"
reset; { run_json gitleaks.yml "$TAG" success; run_json panel-newstack.yml "$PREV" success; } >"$S/dev-runs"; run_json gitleaks.yml "$TAG" success >"$S/sha-runs"
gate; expect "中文文件名也算改动" 1 'panel-newstack.yml'

exit "$FAILED"
