#!/usr/bin/env bash
# 仅在 auto-release 受保护环境启用。签名标签就是认领记录，不另建可抢跑的队列。
set -euo pipefail
umask 077
v=$1 sha=$2
[[ $v =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $sha =~ ^[0-9a-f]{40}$ ]] || exit 64
key=${PANEL_SIGNING_KEY:?}; unset PANEL_SIGNING_KEY
git fetch -q origin --tags '+refs/heads/main:refs/remotes/origin/main'
[[ -z $(git tag -l "prod-claim/$v-*" "prod/$v" "prod-failed/$v") ]] || exit 0
base=$(bash "$(dirname "$0")/../../release/release.sh" production-base)
[[ $base =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
test "$(git rev-parse --verify "refs/tags/$v^{commit}")" = "$sha"
git merge-base --is-ancestor "$sha" origin/main
git merge-base --is-ancestor "refs/tags/$base" "$sha"
asset="pandora-panel_${v}_linux_amd64.tar.gz"
tmp=$(mktemp -d); trap 'rm -rf -- "$tmp"' EXIT
# 刚出的包，GitHub 的证明查询要几分钟才查得到（12-16 有一版出包 3 分多钟后还是 HTTP 404）：只有「查不到」才退避重试，
# 所有附件合计至多等 10 分钟（记在 $tmp/waited：manifest 在子 shell 里跑），留在 job 的 20 分钟里；
# 查得到但对不上（签发流程、标签、提交不符等）照旧立即失败
verified_download() {
  gh release download "$v" -p "$1" -D "$tmp"
  local out wait=15 waited
  while :; do
    if out=$(gh attestation verify "$tmp/$1" --repo shiheishan/pandora \
      --signer-workflow shiheishan/pandora/.github/workflows/release.yml \
      --source-ref "refs/tags/$v" --source-digest "$sha" --deny-self-hosted-runners 2>&1); then
      printf '%s\n' "$out"
      return 0
    fi
    printf '%s\n' "$out" >&2
    waited=$(cat "$tmp/waited" 2>/dev/null || echo 0)
    [[ $out == *'HTTP 404: Not Found'* ]] && ((waited + wait <= 600)) || return 1
    echo $((waited + wait)) >"$tmp/waited"
    echo "sign: $1 的来源证明还查不到，${wait} 秒后重试" >&2
    sleep "$wait"
    ((wait = wait >= 60 ? 120 : wait * 2))
  done
}
manifest() {
  # 新旧整包都有总清单的来源证明，旧版未给子清单单独出证明：一律核子清单在总清单里
  verified_download SHA256SUMS >&2
  gh release download "$v" -p "$asset.manifest.sha256" -D "$tmp"
  (cd "$tmp" && sha256sum -- "$asset.manifest.sha256") | grep -Fx -f - "$tmp/SHA256SUMS" >&2
  local line
  IFS= read -r line <"$tmp/$asset.manifest.sha256"
  [[ $line =~ ^([a-f0-9]{64})'  SHA256SUMS'$ ]]
  echo "${BASH_REMATCH[1]}"
}
shopt -s inherit_errexit
sum=$(manifest)
# 生产那一版的结果标签与版本标签指向同一个提交才签
base_sha=$(git rev-parse --verify "refs/tags/prod/$base^{commit}")
[[ $(git rev-parse --verify "refs/tags/$base^{commit}") == "$base_sha" ]]
printf '%s\n' "$key" >"$tmp/key"; unset key
claim=prod-claim/$v-1
git -c gpg.format=ssh -c user.signingkey="$tmp/key" tag -s "$claim" "$sha" \
  -m "panel-pull-v1 shiheishan/pandora $base $v $sha amd64 $sum $(date +%s)"
git push -q origin "refs/tags/$claim"
if [[ -n ${GITHUB_OUTPUT:-} ]]; then echo "claimed=$v" >>"$GITHUB_OUTPUT"; fi
