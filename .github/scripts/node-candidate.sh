#!/usr/bin/env bash
# 复现任务验两个独立构建；签名任务只取同一轮的清单，核对复现任务传来的摘要。
set -euo pipefail
out=${1:?}
[[ -z ${PANDORA_BUILD_SERIAL:-} && $PANDORA_VERSION != plan && $(git rev-parse HEAD) == "$GITHUB_SHA" ]]
id=$(bash .github/scripts/panel-candidate.sh "$GITHUB_SHA" "$PANDORA_VERSION")
mkdir -p "$out"
tmp=$(mktemp -d "$out/.node.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
dist="$tmp/pdnd-dist"
mkdir "$dist"
manifest="$tmp/check/pdnd-manifest.json"
gh run download "$id" -R "$GITHUB_REPOSITORY" -n node-1-manifest -D "$tmp/check"
[[ -f $manifest && ! -L $manifest && -s $manifest ]]
case ${2:?} in
  reproduce)
    gh run download "$id" -R "$GITHUB_REPOSITORY" -n node-1-binaries -D "$tmp/files"
    toolchain=$(awk '$1=="go" {print "go" $2}' pdnd/go.mod)
    for arch in amd64 arm64; do
      file="$tmp/files/pandora-native-linux-$arch"
      [[ -f $file && ! -L $file && -s $file ]]
      info=$(go version -m "$file")
      [[ ${info%%$'\n'*} == "$file: $toolchain" ]]
      awk -v arch="$arch" '$1=="build" {
        if ($2 ~ /^-tags=/) bad=1
        if ($2=="GOOS=linux") linuxOS=1
        if ($2=="GOARCH=" arch) cpu=1
        if ($2=="CGO_ENABLED=0") staticBuild=1
      } END {exit (bad || !linuxOS || !cpu || !staticBuild)}' <<< "$info"
      mv "$file" "$dist/"
    done
    # 从标签历史、序号和实际程序重写清单，不能只验候选自带的摘要。
    PANDORA_PDND_ONLY=1 bash panel/deploy/build-release.sh "$tmp" --assemble
    cmp "$manifest" "$dist/pdnd-manifest.json"
    ;;
  sign)
    [[ $id == "${3:?}" && ${4:?} =~ ^[0-9a-f]{64}$ ]]
    [[ $(sha256sum "$manifest" | cut -c1-64) == "$4" ]]
    mv "$manifest" "$dist/"
    ;;
  *) exit 2 ;;
esac
mv -T "$dist" "$out/pdnd-dist"
echo "复用 dev 首轮节点候选 $id ($2)"
if [[ $2 == reproduce ]]; then echo "candidate=$id" >> "$GITHUB_OUTPUT"; fi
