#!/usr/bin/env bash
# 用真标签工作树走到首次起容器，核对三阶段实际要执行的程序，不需要 Docker 或 Go。
set -euo pipefail
script=$(realpath "$(dirname "$0")/rollback-compat.sh")
w=$(mktemp -d); trap 'rm -rf -- "$w"' EXIT
export RUNNER_TEMP="$w" PATH="$w:$PATH"
unset ROLLBACK_CANDIDATE_BIN ROLLBACK_COMPAT_LOGS GITHUB_STEP_SUMMARY
cd "$w"
git init -q
mkdir panel pdnd
touch panel/old pdnd/old
git add panel pdnd
git -c user.name=test -c user.email=test@example.invalid commit -qm base
git tag v1
rm panel/old pdnd/old
cat >go <<'GO'
#!/usr/bin/env bash
set -eu
while [[ $1 != -o ]]; do shift; done
version=new
if [[ -f old ]]; then version=old; fi
echo "${PWD##*/}-$version" >> "$RUNNER_TEMP/builds"
echo "${PWD##*/}-$version" > "$2"
GO
cat >docker <<'DOCKER'
#!/usr/bin/env bash
set -eu
[[ $1 == run ]] || exit 0
cat "$RUNNER_TEMP"/rollback-compat.*/bin/{pandora-new,pandora-old,nodesim-new,nodesim-old} > "$RUNNER_TEMP/programs"
exit 42
DOCKER
chmod +x go docker
echo candidate > 'old package'; chmod +x 'old package'
check() {
  local rc=0
  rm -f builds programs
  bash "$script" v1 >log 2>&1 || rc=$?
  [[ $rc == "$1" ]] || { cat log; exit 1; }
}
check 42
diff -u <(printf '%s\n' panel-new panel-old pdnd-new pdnd-old) programs
export ROLLBACK_CANDIDATE_BIN="$w/old package"
check 42
diff -u <(printf '%s\n' panel-new pdnd-new pdnd-old) builds
diff -u <(printf '%s\n' panel-new candidate pdnd-new pdnd-old) programs
touch not-executable
for bad in '' 'old package' "$w/missing" "$w" "$w/not-executable"; do
  ROLLBACK_CANDIDATE_BIN="$bad" check 1
  [[ ! -e builds && ! -e programs ]]
done
