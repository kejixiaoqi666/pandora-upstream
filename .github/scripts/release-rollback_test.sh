#!/usr/bin/env bash
# A 装整包，B 只换前端，C 出包时只能用 A 的程序证明回滚兼容。
set -euo pipefail
scripts=$(realpath "$(dirname "$0")")
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
cd "$t"
git init -q
mkdir -p .agents/skills/release .github/scripts
cp "$scripts"/release-proof.sh .github/scripts/
cat >.agents/skills/release/release.sh <<'SH'
case $1 in
  production-base) echo "${LOGICAL-v1.0.2}" ;;
  production-binary-base) echo "${PROGRAM-v1.0.1}"; exit "${RC:-0}" ;;
  *) exit 1 ;;
esac
SH
cat >.github/scripts/rollback-compat.sh <<'SH'
set -eu
[[ $(cat "$ROLLBACK_CANDIDATE_BIN") == "$1" ]]
echo "$1" >>checks
if [[ ${BROKEN:-} == "$1" ]]; then echo "rollback-compat: broken $1"; exit 1; fi
echo "PANDORA_ROLLBACK_SWAP_FROM=$1" > "$ROLLBACK_COMPAT_OUT"
echo "rollback-compat: ok $1"
SH
export ARCH=${ARCH:-amd64} GITHUB_REPOSITORY=test/panel GITHUB_OUTPUT=$t/output
for v in v1.0.1 v1.0.2 v1.0.3; do
  git -c user.name=test -c user.email=test@example.invalid commit --allow-empty -qm "$v"
  git tag "$v"
  name=pandora-panel_${v}_linux_${ARCH}
  mkdir -p "$name/bin"
  echo "$v" > "$name/bin/pandora"
  tar czf "$name.tar.gz" "$name"
done
export GITHUB_SHA=$(git rev-parse HEAD)
git update-ref refs/remotes/origin/main refs/tags/v1.0.2
sleep() { echo wait >>waits; }
export -f sleep
gh() {
  case "$1 $2" in
    'release list') echo v1.0.2 ;;
    'release view')
      if [[ ${READY:-now} == never || ( ${READY:-now} == late && ! -s waits ) ]]; then return 1; fi
      echo "sha256:$(sha256sum "pandora-panel_${3}_linux_${ARCH}.tar.gz" | cut -c1-64)" ;;
    'attestation verify')
      [[ ${DENY:-} != yes && $* == *"--repo test/panel --signer-workflow test/panel/.github/workflows/release.yml --source-ref refs/tags/v1.0.2 --source-digest $(git rev-parse v1.0.2) --deny-self-hosted-runners" ]] ;;
    'release download') echo "$3" >>downloads; cp "$5" "$7/" ;;
    api*/runs/75/artifacts) jq -n --arg name "rollback-1-$PROOF" --arg next "rollback-inflight-1-${NEXT:-}" \
      '{artifacts:[{name:$name,expired:false},{name:$next,expired:false}]}' ;;
    api*/workflows/*) jq -n --arg sha "$GITHUB_SHA" '{workflow_runs:[{id:75,run_attempt:1,path:".github/workflows/rollback-compat.yml",
      head_repository:{full_name:"test/panel"},head_branch:"dev",event:"push",head_sha:$sha,status:"completed",conclusion:"success"}]}' ;;
    *) return 1 ;;
  esac
}
export -f gh
run() {
  : >output
  : >downloads
  : >checks
  : >waits
  RUNNER_TEMP=$(mktemp -d "$t/run.XXXXXX") bash "$scripts/release-rollback.sh" "$1"
  cat output
}
run candidate
export PROOF=$(sed -n 's/^proof=//p' output)
run release
expected=$(echo v1.0.1 | sha256sum | cut -c1-64)
[[ $PROOF == "$ARCH-v1.0.1-"*"-$expected" && ! -s downloads ]]
grep -Fxq "$ARCH=v1.0.1:$expected" output
# dev 到发版之间真正换过程序，旧凭据不能命中。
PROGRAM=v1.0.2 run release
[[ $(cat downloads) == v1.0.2 ]]
LOGICAL=v1.0.1 READY=late run inflight
[[ ! -s waits && ! -s checks && ! -s output ]]
LOGICAL=v1.0.1 run inflight
[[ $(cat checks) == v1.0.2 ]]
export NEXT=$(sed -n 's/^proof=//p' output)
PROGRAM=v1.0.2 run release
[[ ! -s downloads && ! -s checks ]]
grep -Fxq "$ARCH=v1.0.2:$(echo v1.0.2 | sha256sum | cut -c1-64)" output
run release
[[ ! -s downloads && ! -s checks ]]
# 同一标签的包内容变了，不能沿用原证明。
name=pandora-panel_v1.0.2_linux_${ARCH}
echo changed >"$name/metadata"
tar czf "$name.tar.gz" "$name"
PROGRAM=v1.0.2 run release
[[ $(cat checks) == v1.0.2 ]]
run inflight
[[ ! -s downloads && ! -s output ]] # 热切换的逻辑版本已上线
LOGICAL=v1.0.1 READY=never run inflight
[[ ! -s waits && ! -s downloads && ! -s output ]]
export RUNNER_TEMP=$(mktemp -d "$t/run.XXXXXX")
if LOGICAL=v1.0.1 DENY=yes bash "$scripts/release-rollback.sh" inflight; then exit 1; fi
[[ ! -s checks && ! -s output ]]
if BROKEN=v1.0.2 PROGRAM=v1.0.2 bash "$scripts/release-rollback.sh" release; then exit 1; fi
[[ $(cat checks) == v1.0.2 && ! -s output ]]
git tag prod-failed/v1.0.2
LOGICAL=v1.0.1 run inflight
[[ ! -s downloads && ! -s output ]]
for mode in candidate release; do
  export RUNNER_TEMP=$(mktemp -d "$t/run.XXXXXX")
  if RC=1 bash "$scripts/release-rollback.sh" "$mode"; then exit 1; fi
  if PROGRAM='' bash "$scripts/release-rollback.sh" "$mode"; then exit 1; fi
  PROGRAM='' LOGICAL='' run "$mode"
  grep -q "^$ARCH=v1.0.2:" output
done
