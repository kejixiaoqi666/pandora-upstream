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
inflight='.artifacts[0].name |= sub("^rollback-"; "rollback-inflight-")'
[[ $(artifacts="$inflight" check "$proof") == "$binary" ]]
for artifacts in '.artifacts += .artifacts' ".artifacts += .artifacts | $inflight" '.artifacts[0].expired=true' '.artifacts[0].name+="x"'; do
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
