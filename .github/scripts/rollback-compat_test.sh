#!/usr/bin/env bash
# 用真标签工作树走到首次迁移，核对并行准备和三阶段的程序，不需要 Docker 或 Go。
set -euo pipefail
script=$(realpath "$(dirname "$0")/rollback-compat.sh")
w=$(mktemp -d); trap 'rm -rf -- "$w"' EXIT
export RUNNER_TEMP="$w" PATH="$w:$PATH"
unset ROLLBACK_CANDIDATE_BIN ROLLBACK_COMPAT_LOGS GITHUB_STEP_SUMMARY
cd "$w"
git init -q
mkdir -p panel/deploy pdnd
touch panel/deploy/configure-app-role.sql
touch panel/old pdnd/old
git add panel pdnd
git -c user.name=test -c user.email=test@example.invalid commit -qm base
git tag v1
rm panel/old pdnd/old
cat >go <<'GO'
#!/usr/bin/env bash
set -eu
if [[ $* == *' test '* ]]; then
  touch "$RUNNER_TEMP/compiled"
  exit 0
fi
while [[ $1 != -o ]]; do shift; done
version=new
if [[ -f old ]]; then version=old; fi
echo "${PWD##*/}-$version" >> "$RUNNER_TEMP/builds"
if [[ $2 == */pandora-new ]]; then
  for _ in {1..100}; do [[ ! -f $RUNNER_TEMP/started ]] || break; sleep .02; done
  [[ -f $RUNNER_TEMP/started ]] || exit 43
  [[ ${FAIL:-} != build ]] || exit 44
  cp "$RUNNER_TEMP/new" "$2"
  exit 0
fi
echo "${PWD##*/}-$version" > "$2"
GO
cat >docker <<'DOCKER'
#!/usr/bin/env bash
set -eu
[[ $1 == run ]] || exit 0
touch "$RUNNER_TEMP/started"
[[ ${FAIL:-} != docker ]] || exit 45
DOCKER
cat >new <<'NEW'
#!/usr/bin/env bash
set -eu
cat "${0%/*}"/{pandora-old,nodesim-new,nodesim-old} > "$RUNNER_TEMP/programs"
exit 42
NEW
chmod +x go docker new
echo candidate > 'old package'; chmod +x 'old package'
check() {
  local rc=0
  rm -f builds programs started compiled
  bash "$script" v1 >log 2>&1 || rc=$?
  [[ $rc == "$1" ]] || { cat log; echo "预期退出 $1，实际 $rc"; exit 1; }
}
# PR 直接用退出码判定。命中基准必须失败，过期的登记不能挡住正常演练。
mkdir -p panel/db
echo 'base=v1' >panel/db/ROLLBACK-BREAKING
ROLLBACK_COMPAT_OUT="$w/result" check 3
grep -Fxq 'rollback-compat: registered v1' log
grep -Fxq 'PANDORA_ROLLBACK_SWAP_FROM=' result
echo 'base=v0' >panel/db/ROLLBACK-BREAKING
check 1
diff -u <(printf '%s\n' panel-old pdnd-new pdnd-old) programs
rm panel/db/ROLLBACK-BREAKING
export ROLLBACK_CANDIDATE_BIN="$w/old package"
check 1
diff -u <(printf '%s\n' panel-new pdnd-new pdnd-old) builds
diff -u <(printf '%s\n' candidate pdnd-new pdnd-old) programs
[[ -f compiled ]]
FAIL=build check 44
[[ ! -e programs ]]
FAIL=docker check 45
[[ ! -e programs ]]
touch not-executable
for bad in '' 'old package' "$w/missing" "$w" "$w/not-executable"; do
  ROLLBACK_CANDIDATE_BIN="$bad" check 1
  [[ ! -e builds && ! -e programs ]]
done
