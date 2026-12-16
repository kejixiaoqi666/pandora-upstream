#!/usr/bin/env bash
# 仅在 auto-release 受保护环境启用。签名标签就是认领记录，不另建可抢跑的队列。
set -euo pipefail
umask 077
v=$1 sha=$2
[[ $v =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $sha =~ ^[0-9a-f]{40}$ ]] || exit 64
key=${PANEL_SIGNING_KEY:?}; unset PANEL_SIGNING_KEY
git fetch -q origin --tags '+refs/heads/main:refs/remotes/origin/main'
[[ -z $(git tag -l "prod-claim/$v-*" "prod/$v" "prod-guard/$v" "prod-failed/$v") ]] || exit 0
base=$(git tag -l 'prod/*' --sort=-v:refname | sed -n '1s,^prod/,,p')
[[ $base =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
for ref in "$v" "prod-start/$v"; do
  test "$(git rev-parse --verify "refs/tags/$ref^{commit}")" = "$sha"
done
git merge-base --is-ancestor "$sha" origin/main
git merge-base --is-ancestor "refs/tags/$base" "$sha"
asset="pandora-panel_${v}_linux_amd64.tar.gz"
tmp=$(mktemp -d); trap 'rm -rf -- "$tmp"' EXIT
gh release download "$v" -p "$asset.manifest.sha256" -D "$tmp"
sum=$(awk 'NR==1 && $2=="SHA256SUMS" {print $1}' "$tmp/$asset.manifest.sha256")
[[ $sum =~ ^[a-f0-9]{64}$ ]]
printf '%s\n' "$key" >"$tmp/key"; unset key
claim=prod-claim/$v-1
git -c gpg.format=ssh -c user.signingkey="$tmp/key" tag -s "$claim" "$sha" \
  -m "panel-pull-v1 shiheishan/pandora $base $v $sha amd64 $sum $(date +%s)"
git push -q origin "refs/tags/$claim"
if [[ -n ${GITHUB_OUTPUT:-} ]]; then echo "claimed=$v" >>"$GITHUB_OUTPUT"; fi
