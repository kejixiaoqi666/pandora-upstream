#!/usr/bin/env bash
# 只复用上一生产版的签名和清单。节点程序仍用当前源码独立复现，组包时逐字节比较清单。
set -euo pipefail
out=${1:?}
base=$(bash .agents/skills/release/release.sh production-base)
[[ $base =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
ref="refs/tags/$base"
git merge-base --is-ancestor "$ref" HEAD
git diff --quiet "$ref" HEAD -- pdnd nodeapi go.work go.work.sum panel/deploy/build-release.sh
# 同一棵树也可能经历修改再撤销，导致节点序号改变。
changed=$(git log -1 --first-parent --format=%H "$ref..HEAD" -- pdnd nodeapi)
[[ -z $changed ]]
tmp=$(mktemp -d); trap 'rm -rf -- "$tmp"' EXIT
name="pandora-panel_${base}_linux_amd64"
gh release download "$base" -p "$name.tar.gz" -D "$tmp"
for file in pdnd-manifest.json pdnd-manifest.json.sig; do
  tar xOzf "$tmp/$name.tar.gz" "$name/pdnd-dist/$file" > "$tmp/$file"
done
digest=$(sha256sum "$tmp/pdnd-manifest.json" | cut -c1-64)
[[ $digest == "${2:?}" ]]
(cd pdnd && GOFLAGS='' go run -mod=readonly ./release/signmanifest -verify "$tmp/pdnd-manifest.json.sig" -in "$tmp/pdnd-manifest.json")
mkdir -p "$out"
cp "$tmp"/pdnd-manifest.json{,.sig} "$out/"
echo "复用 $base 的节点签名，组包时核对独立构建结果"
