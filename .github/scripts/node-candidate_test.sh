#!/usr/bin/env bash
# 直接拿候选任务刚编出的两架构程序做夹具，只替换 GitHub 传输。
set -euo pipefail
src=$(realpath "${1:?传入 pdnd-dist}")
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export src GITHUB_REPOSITORY=test/repo GITHUB_OUTPUT="$tmp/output" fault=none
GITHUB_SHA=$(git rev-parse HEAD)
export GITHUB_SHA
gh() {
  if [[ $1 == api ]]; then
    jq -n --arg sha "$GITHUB_SHA" --arg stamp "$(date -u -d "@${PANDORA_VERSION##*.}" +%FT%TZ)" \
      '{workflow_runs:[{id:76,run_attempt:1,path:".github/workflows/panel-candidate.yml",
        head_repository:{full_name:"test/repo"},head_branch:"dev",event:"push",head_sha:$sha,
        status:"completed",conclusion:"success",created_at:$stamp}]}'
    return
  fi
  [[ $* == "run download 76 -R test/repo -n $7 -D $9" ]]
  mkdir "$9"
  case $7 in
    node-1-manifest)
      cp "$src/pdnd-manifest.json" "$9/"
      if [[ $fault == manifest ]]; then echo x >> "$9/pdnd-manifest.json"; fi ;;
    node-1-binaries)
      cp "$src"/pandora-native-linux-* "$9/"
      case $fault in
        missing) rm "$9/pandora-native-linux-arm64" ;;
        corrupt) echo x >> "$9/pandora-native-linux-amd64" ;;
        expired) return 1 ;;
      esac ;;
    *) return 1 ;;
  esac
}
export -f gh
check() { bash .github/scripts/node-candidate.sh "$tmp/$1" "${@:2}"; }
digest=$(sha256sum "$src/pdnd-manifest.json" | cut -c1-64)
check hit reproduce
diff -r "$src" "$tmp/hit/pdnd-dist"
grep -qx candidate=76 "$GITHUB_OUTPUT"
check signed sign 76 "$digest"
cmp "$src/pdnd-manifest.json" "$tmp/signed/pdnd-dist/pdnd-manifest.json"
for fault in missing corrupt expired manifest; do
  if check miss reproduce; then echo "误收 $fault"; exit 1; fi
  [[ ! -e $tmp/miss/pdnd-dist ]]
done
if check miss sign 76 "$digest"; then exit 1; fi
fault=none
if check miss sign 77 "$digest"; then exit 1; fi
[[ ! -e $tmp/miss/pdnd-dist && $(wc -l < "$GITHUB_OUTPUT") == 1 ]]
