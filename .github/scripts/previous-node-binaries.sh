#!/usr/bin/env bash
# 上一生产包已经独立复现过。只在输入不变时复用，任一步失败由调用方全量复现。
set -euo pipefail
out=${1:?}
[[ ! -L $out && -z ${PANDORA_BUILD_SERIAL:-} ]]
mkdir -p -- "$out"
out=$(realpath -- "$out")
entry=$(find "$out" -mindepth 1 -print -quit)
[[ -z $entry ]]

base=$(bash .agents/skills/release/release.sh production-base)
[[ $base =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
ref="refs/tags/$base"
commit=$(git rev-parse --verify "$ref^{commit}")
prod=$(git rev-parse --verify "refs/tags/prod/$base^{commit}")
[[ $prod == "$commit" ]]
git merge-base --is-ancestor "$commit" HEAD
inputs=(pdnd nodeapi go.work go.work.sum panel/deploy/build-release.sh)
git diff --quiet "$commit" HEAD -- "${inputs[@]}"
dirty=$(git status --porcelain -- "${inputs[@]}")
[[ -z $dirty ]]
# 改过再撤销也可能推进节点序号。
changed=$(git log -1 --first-parent --format=%H "$commit..HEAD" -- pdnd nodeapi)
[[ -z $changed ]]

tmp=$(mktemp -d "$(dirname "$out")/.previous-node.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
repo=shiheishan/pandora
name="pandora-panel_${base}_linux_amd64"
archive="$tmp/$name.tar.gz"
gh release download "$base" -R "$repo" -p "$name.tar.gz" -D "$tmp"
gh attestation verify "$archive" --repo "$repo" --signer-workflow "$repo/.github/workflows/release.yml" \
  --source-ref "$ref" --source-digest "$commit" --deny-self-hosted-runners

# 两个面板包各自都含双架构。只读固定的普通文件，不按包里的路径或链接落盘。
dist="$tmp/pdnd-dist"
mkdir "$dist" "$tmp/signed"
python3 - "$archive" "$name/pdnd-dist/" "$dist" <<'PY'
import pathlib, shutil, sys, tarfile

archive, prefix, dest = sys.argv[1:]
files = {prefix + name: pathlib.Path(dest, name) for name in (
    'pdnd-manifest.json', 'pdnd-manifest.json.sig',
    'pandora-native-linux-amd64', 'pandora-native-linux-arm64')}
with tarfile.open(archive, 'r|gz') as package:
    for item in package:
        if item.name not in files:
            continue
        if not item.isfile() or not item.size:
            sys.exit('节点文件不是非空普通文件')
        with package.extractfile(item) as src, files[item.name].open('xb') as dst:
            shutil.copyfileobj(src, dst)
if not all(path.exists() for path in files.values()):
    sys.exit('节点文件不全')
PY
mv "$dist"/pdnd-manifest.json{,.sig} "$tmp/signed/"
toolchain=$(awk '$1=="go" {print "go" $2}' pdnd/go.mod)
[[ $toolchain =~ ^go[0-9]+\.[0-9]+\.[0-9]+$ ]]
export GOTOOLCHAIN="$toolchain" GOFLAGS='' GOENV=off
manifest="$tmp/signed/pdnd-manifest.json"
(cd pdnd && go run -mod=readonly ./release/signmanifest -verify "$manifest.sig" -in "$manifest")
for arch in amd64 arm64; do
  file="$dist/pandora-native-linux-$arch"
  info=$(go version -m "$file")
  [[ ${info%%$'\n'*} == "$file: $toolchain" ]]
  awk -v arch="$arch" '$1=="build" {
    if ($2 ~ /^-tags=/) bad=1
    if ($2=="GOOS=linux") linuxOS=1
    if ($2=="GOARCH=" arch) cpu=1
    if ($2=="CGO_ENABLED=0") staticBuild=1
  } END {exit (bad || !linuxOS || !cpu || !staticBuild)}' <<< "$info"
  chmod 0755 "$file"
done
# 用正式组包逻辑从当前历史、标签与两个实际摘要重写清单，与已验签的原文逐字节比较。
PANDORA_PDND_ONLY=1 PDND_SIGNATURE_DIR="$tmp/signed" bash panel/deploy/build-release.sh "$tmp" --assemble
mv -T -- "$dist" "$out"
