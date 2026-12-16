#!/usr/bin/env bash
# --compile 后直接复用这次构建的 dist，不发单独域名上的导入页和兑换页。
set -euo pipefail
export LC_ALL=C
[[ $# == 2 && $2 =~ ^[a-zA-Z0-9._-]+$ ]] || exit 64
mkdir -p -- "$1"
out=$(realpath "$1")/pandora-web_$2.tar.gz
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
cd "$(dirname "$0")/../frontend/dist"
for app in admin customer; do
  test -d "$app/assets"
  grep -Fq "name=\"pandora-app\" content=\"$app\"" "$app/index.html"
  if grep -q pandora-placeholder "$app/index.html"; then exit 1; fi
  mkdir "$tmp/$app"
  cp -R "$app/index.html" "$app/assets" "$tmp/$app/"
done
cd "$tmp"
find admin customer ! -type d -print0 | sort -z >files
while IFS= read -r -d '' name; do
  [[ -f $name && ! -L $name && -s $name ]]
done <files
xargs -0 sha256sum <files >SHA256SUMS
tar --format=gnu --blocking-factor=1 --mtime=@0 --owner=0 --group=0 --mode=0644 \
  -cf - SHA256SUMS --null -T files | gzip -n >"$out"
sha256sum SHA256SUMS >"$out.manifest.sha256"
