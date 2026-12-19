#!/usr/bin/env bash
set -euo pipefail
export GITHUB_REPOSITORY=example/panel GITHUB_SHA=$(git rev-parse HEAD)
base=$(printf b%.0s {1..40})
proof=amd64-v1.2.3-$base-$(printf a%.0s {1..64})
export binary=$(printf c%.0s {1..64})
gh() {
  case "$2" in
    */workflows/rollback-compat.yml/runs\?*)
      jq -n --arg sha "$GITHUB_SHA" --arg repo "$GITHUB_REPOSITORY" '
        {workflow_runs:[{id:75,run_attempt:2,path:".github/workflows/rollback-compat.yml",
          head_repository:{full_name:$repo},head_branch:"dev",event:"push",head_sha:$sha,
          status:"completed",conclusion:"success"}]}' | jq ".workflow_runs[0] |= ($change)" ;;
    */runs/75/artifacts) jq -n --arg name "rollback-2-$proof-$binary" '{artifacts:[{name:$name,expired:false}]}' | jq "${artifacts:-.}" ;;
    *) return 1 ;;
  esac
}
export -f gh
export change=. proof
check() { bash .github/scripts/release-proof.sh "$1"; }
[[ $(check "$proof") == "$binary" ]]
# 已撤掉的 inflight 前缀不再认
inflight='.artifacts[0].name |= sub("^rollback-"; "rollback-inflight-")'
for artifacts in '.artifacts += .artifacts' "$inflight" '.artifacts[0].expired=true' '.artifacts[0].name+="x"'; do
  if export artifacts && check "$proof"; then exit 1; fi
done
unset artifacts
for wrong in "${proof/amd64/arm64}" "${proof/v1/v2}" "${proof/$base/c${base:1}}" "${proof%?}b"; do
  if check "$wrong"; then exit 1; fi
done
for change in '.head_sha="old"' '.head_branch="main"' '.event="pull_request"' '.head_repository.full_name="fork/panel"' '.run_attempt=3' '.conclusion="failure"' '.status="in_progress"'; do
  if check "$proof"; then exit 1; fi
done
echo '回滚凭据：来源、提交、架构、版本、摘要和重跑隔离通过'

# 头提交只改了不触发 Rollback compat 的文件：沿父提交找最近一个有运行的，中间改的都不触发才复用（2026-12-19）
here=$PWD; W=$(mktemp -d); trap 'rm -rf "$W"' EXIT
git init -q "$W/r"; cd "$W/r"
mkdir -p .github/workflows .github/scripts panel docs
cp "$here/.github/workflows/rollback-compat.yml" .github/workflows/
cp "$here/.github/scripts/release-proof.sh" .github/scripts/
echo a >panel/a.go; git add -A; git -c user.name=t -c user.email=t@t commit -qm code
export ran=$(git rev-parse HEAD)
commit() { local g; for g in "$@"; do mkdir -p "$(dirname "$g")"; echo x >>"$g"; done; git add -A; git -c user.name=t -c user.email=t@t commit -qm "$*"; }
gh() {
  case "$2" in
    */workflows/rollback-compat.yml/runs\?*)
      if [[ -n ${failed:-} && $2 == *"head_sha=$failed&"* ]]; then
        jq -n --arg sha "$failed" --arg repo "$GITHUB_REPOSITORY" '{workflow_runs:[{id:76,run_attempt:1,path:".github/workflows/rollback-compat.yml",
          head_repository:{full_name:$repo},head_branch:"dev",event:"push",head_sha:$sha,status:"completed",conclusion:"failure"}]}'
      elif [[ $2 == *"head_sha=$ran&"* ]]; then
        jq -n --arg sha "$ran" --arg repo "$GITHUB_REPOSITORY" '{workflow_runs:[{id:75,run_attempt:2,path:".github/workflows/rollback-compat.yml",
          head_repository:{full_name:$repo},head_branch:"dev",event:"push",head_sha:$sha,status:"completed",conclusion:"success"}]}'
      else echo '{"workflow_runs":[]}'; fi ;;
    */runs/75/artifacts) jq -n --arg name "rollback-2-$proof-$binary" '{artifacts:[{name:$name,expired:false}]}' ;;
    *) return 1 ;;
  esac
}
export -f gh
reuse() { GITHUB_SHA=$(git rev-parse HEAD) bash .github/scripts/release-proof.sh "$proof" 2>/dev/null; }
commit docs/a.md README.md panel/AGENTS.md .agents/skills/x/SKILL.md .github/workflows/other.yml tools/t.go
[[ $(reuse) == "$binary" ]] || { echo 'FAIL 只改说明的头提交应复用前面提交的凭据'; exit 1; }
for f in panel/b.go panel/notes.md panel/tests/e2e.sh .agents/skills/release/release.sh .github/scripts/release-proof.sh \
  .github/scripts/release-rollback.sh .github/workflows/rollback-compat.yml .agents/skills/prod-ops/node-round.sh; do
  git reset -q --hard "$ran"; commit docs/a.md; commit "$f"; commit docs/b.md
  if reuse >/dev/null; then echo "FAIL 中间改了会触发的 $f 不能复用"; exit 1; fi
done
# 中间有一次没过的运行：不越过它去用更早的成功运行
git reset -q --hard "$ran"; commit docs/a.md; export failed=$(git rev-parse HEAD); commit docs/b.md
if reuse >/dev/null; then echo 'FAIL 中间有没过的运行时不能复用更早的'; exit 1; fi
unset failed
cd "$here"
echo '回滚凭据：只改说明的头提交沿用最近一次检查，中间改了会触发的文件不沿用'
