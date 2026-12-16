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
