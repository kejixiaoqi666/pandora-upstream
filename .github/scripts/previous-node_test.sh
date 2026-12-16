#!/usr/bin/env bash
set -euo pipefail
script=$(realpath "$(dirname "$0")/previous-node.sh")
t=$(mktemp -d); trap 'rm -rf -- "$t"' EXIT
cd "$t"
git init -q
mkdir -p pdnd .agents/skills/release
echo 'echo v1.2.3' > .agents/skills/release/release.sh
git -c user.name=test -c user.email=test@example.invalid commit --allow-empty -qm base
git tag v1.2.3
name=pandora-panel_v1.2.3_linux_amd64
mkdir -p "$name/pdnd-dist"
echo old > "$name/pdnd-dist/pdnd-manifest.json"
echo valid > "$name/pdnd-dist/pdnd-manifest.json.sig"
tar czf package "$name"
gh() { cp package "$7/$5"; }
go() { [[ $* == *-verify* && ${BAD_SIG:-0} == 0 ]]; }
export -f gh go
digest=$(sha256sum "$name/pdnd-dist/pdnd-manifest.json" | cut -c1-64)
bash "$script" ok "$digest"
cmp ok/pdnd-manifest.json "$name/pdnd-dist/pdnd-manifest.json"
if bash "$script" stale "$(printf '0%.0s' {1..64})"; then echo '错误复用另一版签名' >&2; exit 1; fi
if BAD_SIG=1 bash "$script" bad "$digest"; then exit 1; fi
[[ ! -e stale && ! -e bad ]]

# 用正式组包脚本生成夹具和核对清单，桩只替代 GitHub 和 Go。
root=$(realpath "$(dirname "$script")/../..")
script="$root/.github/scripts/previous-node-binaries.sh"
mkdir -p panel/deploy .agents/skills/prod-ops
cp "$root/panel/deploy/build-release.sh" panel/deploy/
touch .agents/skills/prod-ops/node-round.sh
printf 'module example.org/test\ngo 1.26.1\n' > pdnd/go.mod
cp pdnd/go.mod panel/
git config user.name test
git config user.email test@example.invalid
git add panel pdnd .agents
git commit -qm node
git tag v1.2.4
git tag prod/v1.2.4
echo 'echo v1.2.4' > .agents/skills/release/release.sh
git commit -qam panel
git tag v1.2.5
name=pandora-panel_v1.2.4_linux_amd64
dist="$name/pdnd-dist"
mkdir -p "$dist"
for arch in amd64 arm64; do echo "$arch" > "$dist/pandora-native-linux-$arch"; done
gh() {
  case "$1 $2" in
    'release download') cp package "$9/$7" ;;
    'attestation verify')
      [[ ${fault:-} != source && $* == *"--repo shiheishan/pandora --signer-workflow shiheishan/pandora/.github/workflows/release.yml --source-ref refs/tags/v1.2.4 --source-digest $(git rev-parse v1.2.4)"* ]] ;;
    *) return 1 ;;
  esac
}
go() {
  case $1 in
    env) echo go1.26.1 ;;
    run) [[ $* == *-verify* && ${fault:-} != signature ]] ;;
    version)
      local arch=${3##*-} version=go1.26.1
      case "${fault:-}:$arch" in
        toolchain:arm64) version=go1.26.2 ;;
        cpu:amd64) arch=arm64 ;;
      esac
      printf '%s: %s\n\tbuild\tGOOS=linux\n\tbuild\tGOARCH=%s\n\tbuild\tCGO_ENABLED=0\n' "$3" "$version" "$arch"
      if [[ ${fault:-}:$arch == tags:arm64 ]]; then echo ' build -tags=dev'; fi ;;
    *) return 1 ;;
  esac
}
export -f gh go
PANDORA_PDND_ONLY=1 bash panel/deploy/build-release.sh "$name" --assemble
echo valid > "$dist/pdnd-manifest.json.sig"
tar czf package "$name"
mkdir hit miss
bash "$script" hit
diff -r hit "$dist"
reject() {
  if fault=$1 bash "$script" miss >log 2>&1; then echo "错误复用：$1" >&2; exit 1; fi
  [[ -z $(ls -A miss) ]]
}
for reason in source signature toolchain tags cpu; do reject "$reason"; done
for arch in amd64 arm64; do
  file="pandora-native-linux-$arch"
  echo changed > "$dist/$file"
  tar czf package "$name"
  reject "$arch"
  rm "$dist/$file"
  tar czf package "$name"
  reject "missing-$arch"
  cp "hit/$file" "$dist/"
done
tar czf package "$name"
git tag -d v1.2.4 >/dev/null
reject missing_tag
git tag v1.2.4 HEAD~1
sed -i 's/v1.2.4/v1.2.3/' "$dist/pdnd-manifest.json"
tar czf package "$name"
reject wrong_version
cp hit/pdnd-manifest.json "$dist/"
tar czf package "$name"
echo '# changed' >> panel/deploy/build-release.sh
git commit -qam inputs
reject inputs
git revert --no-edit HEAD >/dev/null
bash "$script" restored
echo changed > pdnd/source
git add pdnd/source
git commit -qm change
git revert --no-edit HEAD >/dev/null
reject reverted
