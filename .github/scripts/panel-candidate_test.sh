#!/usr/bin/env bash
set -euo pipefail
export GITHUB_REPOSITORY=test/repo change=.
sha=$(git rev-parse HEAD)
export sha
gh() {
  jq -n --arg sha "$sha" '{workflow_runs:[{id:76,run_attempt:1,path:".github/workflows/panel-candidate.yml",
    head_repository:{full_name:"test/repo"},head_branch:"dev",event:"push",head_sha:$sha,
    status:"completed",conclusion:"success",created_at:"2026-12-16T00:00:00Z"}]}' |
    jq ".workflow_runs[0] |= ($change)"
}
export -f gh
check() { bash .github/scripts/panel-candidate.sh "$sha" "$1"; }
v=v2026.12.1797379200
[[ $(check plan) == "$v" && $(check "$v") == 76 ]]
if check v2026.12.1797379201; then exit 1; fi
for change in '.head_sha="old"' '.head_branch="main"' '.event="pull_request"' '.head_repository.full_name="fork/repo"' '.run_attempt=2' '.conclusion="failure"' '.status="queued"' '.path="other"'; do
  if check plan; then exit 1; fi
done
