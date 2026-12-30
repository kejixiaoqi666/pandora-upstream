#!/usr/bin/env bash
# release/build.sh 与 verify.sh 的 Go 工具链固定：不需要真 Go。
# 在临时目录里放一份 release 脚本与桩 go，实跑 build.sh 再 verify.sh，验证：
#   - 所有 go 调用（go list / run / build 全部）带 GOTOOLCHAIN=go<go.mod 的 go 指令>，
#     调用方环境里的 GOTOOLCHAIN=local 被覆盖，脚本里没有写死的版本号；
#   - manifest.json 记下 go_toolchain，verify.sh 对得上 go.mod 才通过；
#   - go 命令解析出的版本不符、产出的二进制记的版本不符、go 指令不是完整 x.y.z 都失败。
set -euo pipefail

REL="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
fail() { printf 'pdnd release toolchain: %s\n' "$*" >&2; exit 1; }
command -v sha256sum >/dev/null 2>&1 || { printf 'pdnd release toolchain: SKIP (no sha256sum)\n'; exit 0; }
T="$(mktemp -d)"
trap 'rm -rf -- "$T"' EXIT
TC_VERSION=1.26.5

mkdir -p "$T/pdnd/release" "$T/pdnd/internal/reality" "$T/stub"
cp "$REL/build.sh" "$REL/verify.sh" "$REL/check_native_stdout.sh" "$REL"/pandora-native-defense.path "$REL"/pandora-native-defense.timer "$REL"/pandora-native-defense.service "$T/pdnd/release/"
printf 'module example.test/pdnd\n\ngo %s\n' "$TC_VERSION" >"$T/pdnd/go.mod"

cat >"$T/stub/go" <<'GO'
#!/usr/bin/env bash
local_tc="${FAKE_GO_LOCAL:-go1.27.1}"
effective() {
  if [ "${FAKE_GO_IGNORE_TOOLCHAIN:-}" != 1 ] && [[ "${GOTOOLCHAIN:-}" == go1* ]]; then echo "$GOTOOLCHAIN"; else echo "$local_tc"; fi
}
printf '%s|GOTOOLCHAIN=%s\n' "$1" "${GOTOOLCHAIN-<unset>}" >>"$FAKE_GO_LOG"
[ -z "${FAKE_GO_ARGS:-}" ] || printf '%s\n' "$*" >>"$FAKE_GO_ARGS"
case "$1" in
  env) [ "${2:-}" = GOVERSION ] && effective ;;
  version)
    if [ -n "${2:-}" ]; then printf '%s: %s\n' "$2" "$(sed -n 's/^gobuild://p' "$2")"; else echo "go version $(effective) linux/amd64"; fi ;;
  build)
    out=""; prev=""
    for a in "$@"; do [ "$prev" = -o ] && out="$a"; prev="$a"; done
    printf 'gobuild:%s\n' "${FAKE_GO_BUILD_TC:-$(effective)}" >"$out" ;;
esac
exit 0
GO
# verify.sh 会用 file 看架构；桩二进制不是 ELF，按文件名给出对应的描述
cat >"$T/stub/file" <<'FILE'
#!/usr/bin/env bash
case "$2" in
  *arm64*) echo 'ELF 64-bit LSB executable, ARM aarch64' ;;
  *) echo 'ELF 64-bit LSB executable, x86-64' ;;
esac
FILE
chmod +x "$T/stub/go" "$T/stub/file"

run_build() {
  rm -rf "$T/out"; : >"$T/go.log"
  env PATH="$T/stub:$PATH" FAKE_GO_LOG="$T/go.log" GOTOOLCHAIN=local "$@" \
    bash "$T/pdnd/release/build.sh" "$T/out" toolchain-test >"$T/stdout" 2>"$T/stderr"
}
# verify.sh 的解析用了 GNU sed 的 \| 交替；macOS 的 sed 读不了，verify 这几步只在 GNU sed 上跑（CI 即是）
if sed --version >/dev/null 2>&1; then have_gnu_sed=1; else have_gnu_sed=0; fi
run_verify() { env PATH="$T/stub:$PATH" bash "$T/pdnd/release/verify.sh" "$T/out" toolchain-test >"$T/vstdout" 2>"$T/vstderr"; }

# --- 1. 正常 ---
run_build || { cat "$T/stderr" >&2; fail 'build with the pinned toolchain failed'; }
tc="go$TC_VERSION"
# 例外：读二进制里版本的 go version <文件> 故意用 GOTOOLCHAIN=local（只读文件，不触发下载）
bad="$(grep -v "GOTOOLCHAIN=${tc}\$" "$T/go.log" | grep -v '^version|GOTOOLCHAIN=local$' || true)"
[ -z "$bad" ] || fail "go invoked without the pinned toolchain:
$bad"
[ "$(grep -c '^build|' "$T/go.log")" = 4 ] || fail 'expected four go build calls'
grep -q '^list|' "$T/go.log" && grep -q '^run|' "$T/go.log" || fail 'go list / go run were not exercised'
grep -q "\"go_toolchain\": \"$tc\"" "$T/out/manifest.json" || fail "manifest lacks go_toolchain: $(cat "$T/out/manifest.json")"
if [ "$have_gnu_sed" = 1 ]; then run_verify || { cat "$T/vstderr" >&2; fail 'verify.sh rejected a correct release'; }; fi
if grep -nE '(^|[^[:alnum:]_.])go1\.[0-9]+\.[0-9]+' "$REL/build.sh" "$REL/verify.sh" | grep -v ':[[:space:]]*#'; then
  fail 'a release script hard-codes a Go version'
fi

# --- 2. verify.sh：manifest 与 go.mod 对不上 ---
if [ "$have_gnu_sed" = 1 ]; then
printf 'module example.test/pdnd\n\ngo 1.26.6\n' >"$T/pdnd/go.mod"
if run_verify; then fail 'verify.sh accepted a manifest built with a different toolchain than go.mod'; fi
grep -q 'go toolchain mismatch' "$T/vstderr" || fail "verify mismatch message: $(cat "$T/vstderr")"
sed -i.bak 's/"go_toolchain": "[^"]*",//' "$T/out/manifest.json" && rm -f "$T/out/manifest.json.bak"
if run_verify; then fail 'verify.sh accepted a manifest without go_toolchain'; fi
fi
printf 'module example.test/pdnd\n\ngo %s\n' "$TC_VERSION" >"$T/pdnd/go.mod"

# --- 3. go 命令不认 GOTOOLCHAIN ---
if run_build FAKE_GO_IGNORE_TOOLCHAIN=1; then fail 'a go command that ignores GOTOOLCHAIN was accepted'; fi
grep -q 'Go toolchain mismatch' "$T/stderr" || fail "mismatch message missing: $(cat "$T/stderr")"
grep -q '^build|' "$T/go.log" && fail 'binaries were built despite the toolchain mismatch'

# --- 4. 二进制里记的版本不符 ---
if run_build FAKE_GO_BUILD_TC=go1.20.0; then fail 'a binary built with the wrong Go was accepted'; fi
grep -q 'was built with' "$T/stderr" || fail "binary mismatch message missing: $(cat "$T/stderr")"

# --- 5. go 指令不是完整 x.y.z ---
printf 'module example.test/pdnd\n\ngo 1.26\n' >"$T/pdnd/go.mod"
if run_build; then fail 'a go directive without a patch version was accepted'; fi
grep -q 'full x.y.z' "$T/stderr" || fail "directive message missing: $(cat "$T/stderr")"

# --- 6. go.mod 很大：go 指令之后还有大量内容，读指令不能因提前退出而吃 SIGPIPE ---
{
  printf 'module example.test/pdnd\n\ngo %s\n\nrequire (\n' "$TC_VERSION"
  for i in $(seq 1 3000); do printf '\texample.test/dep%s v1.0.0 // indirect\n' "$i"; done
  printf ')\n'
} >"$T/pdnd/go.mod"
run_build || { cat "$T/stderr" >&2; fail 'build with a large go.mod failed'; }
grep -q "\"go_toolchain\": \"go$TC_VERSION\"" "$T/out/manifest.json" || fail "large go.mod: wrong go_toolchain: $(cat "$T/out/manifest.json")"
# verify.sh 读同一份 go.mod：同样的管道提前退出问题会让它以 141 静默退出（没有任何输出）
if [ "$have_gnu_sed" = 1 ]; then run_verify || { cat "$T/vstderr" >&2; fail 'verify.sh failed with a large go.mod'; }; fi

# --- 7. 只有一种构建：没有瘦身制品，也不认 PANDORA_BUILD_SLIM ---
printf 'module example.test/pdnd\n\ngo %s\n' "$TC_VERSION" >"$T/pdnd/go.mod"
: >"$T/go.args"
run_build FAKE_GO_ARGS="$T/go.args" || { cat "$T/stderr" >&2; fail 'default build failed'; }
[ "$(grep -c '^build|' "$T/go.log")" = 4 ] || fail 'build must run exactly four go builds'
if grep -q 'slim' "$T/out/manifest.json" "$T/go.args"; then fail 'build or manifest mentions slim'; fi

# --- 8. 内核层防御的 systemd 模板：随发布包出、manifest 记哈希、verify.sh 校验（三个要么都列要么都不列） ---
printf 'module example.test/pdnd\n\ngo %s\n' "$TC_VERSION" >"$T/pdnd/go.mod"
run_build || { cat "$T/stderr" >&2; fail 'build for the template checks failed'; }
for n in path timer service; do
  f="pandora-native-defense.$n"
  [ -f "$T/out/$f" ] || fail "release lacks $f"
  cmp -s "$REL/$f" "$T/out/$f" || fail "$f in the release differs from the source"
  want="$(sha256sum "$T/out/$f" | awk '{print $1}')"
  grep -q "\"$f\": \"$want\"" "$T/out/manifest.json" || fail "manifest lacks the hash of $f: $(cat "$T/out/manifest.json")"
done
[ "$(grep -c '"name":' "$T/out/manifest.json")" = 4 ] || fail 'templates must not appear as artifacts'
if [ "$have_gnu_sed" = 1 ]; then
  run_verify || { cat "$T/vstderr" >&2; fail 'verify.sh rejected a release with templates'; }
  for n in path timer service; do grep -q "verified pandora-native-defense.$n" "$T/vstdout" || fail "verify.sh did not check $n"; done
  # 篡改任何一个模板：失败
  for n in path timer service; do
    f="pandora-native-defense.$n"
    cp "$T/out/$f" "$T/$f.good"
    printf '# tampered\n' >>"$T/out/$f"
    if run_verify; then fail "verify.sh accepted a tampered $f"; fi
    grep -q "hash mismatch for $f" "$T/vstderr" || fail "tamper message for $f: $(cat "$T/vstderr")"
    cp "$T/$f.good" "$T/out/$f"
    run_verify || fail "verify.sh rejected the restored $f"
  done
  # 缺文件：失败
  mv "$T/out/pandora-native-defense.timer" "$T/timer.bak"
  if run_verify; then fail 'verify.sh accepted a release missing a listed template'; fi
  grep -q 'missing template' "$T/vstderr" || fail "missing template message: $(cat "$T/vstderr")"
  mv "$T/timer.bak" "$T/out/pandora-native-defense.timer"
  # manifest 里少列一个：失败
  cp "$T/out/manifest.json" "$T/manifest.good"
  sed -i.bak '/"pandora-native-defense.timer"/d' "$T/out/manifest.json" && rm -f "$T/out/manifest.json.bak"
  if run_verify; then fail 'verify.sh accepted a manifest listing only part of the templates'; fi
  grep -q 'only part of the kernel defense templates' "$T/vstderr" || fail "partial message: $(cat "$T/vstderr")"
  # 哈希写错：失败
  cp "$T/manifest.good" "$T/out/manifest.json"
  sed -i.bak 's/"pandora-native-defense.path": "[0-9a-f]*"/"pandora-native-defense.path": "'"$(printf '0%.0s' $(seq 1 64))"'"/' "$T/out/manifest.json" && rm -f "$T/out/manifest.json.bak"
  if run_verify; then fail 'verify.sh accepted a wrong template hash in the manifest'; fi
  # 哈希被删：失败
  cp "$T/manifest.good" "$T/out/manifest.json"
  sed -i.bak 's/"pandora-native-defense.path": "[0-9a-f]*"/"pandora-native-defense.path": ""/' "$T/out/manifest.json" && rm -f "$T/out/manifest.json.bak"
  if run_verify; then fail 'verify.sh accepted an empty template hash'; fi
  grep -q 'manifest hash missing for pandora-native-defense.path' "$T/vstderr" || fail "empty hash message: $(cat "$T/vstderr")"
  # 旧版发布包没有 templates：通过，只提示
  cp "$T/manifest.good" "$T/out/manifest.json"
  sed -i.bak '/"templates": {/,/^  },$/d' "$T/out/manifest.json" && rm -f "$T/out/manifest.json.bak"
  run_verify || { cat "$T/vstderr" >&2; fail 'verify.sh rejected an older release without templates'; }
  grep -q 'lists no kernel defense templates' "$T/vstdout" || fail "older-release note missing: $(cat "$T/vstdout")"
fi

# --- 9. 未设置 V6_CORE_DIR 时：manifest 不含 v6_core 键且产物数与纯 Go 模式完全一致 ---
printf 'module example.test/pdnd\n\ngo %s\n' "$TC_VERSION" >"$T/pdnd/go.mod"
rm -rf "$T/out"; : >"$T/go.log"
env -u V6_CORE_DIR -u PDND_SERIAL PATH="$T/stub:$PATH" FAKE_GO_LOG="$T/go.log" GOTOOLCHAIN=local \
  bash "$T/pdnd/release/build.sh" "$T/out" toolchain-test >"$T/stdout" 2>"$T/stderr" \
  || { cat "$T/stderr" >&2; fail 'pure Go build without V6_CORE_DIR failed'; }
if grep -q '"v6_core"' "$T/out/manifest.json"; then
  fail "manifest unexpectedly contains v6_core without V6_CORE_DIR: $(cat "$T/out/manifest.json")"
fi
[ "$(grep -c '"name":' "$T/out/manifest.json")" = 4 ] || fail "expected exactly 4 artifacts without V6_CORE_DIR: $(cat "$T/out/manifest.json")"
[ "$(grep -c '^build|' "$T/go.log")" = 4 ] || fail 'pure Go build without V6_CORE_DIR must invoke exactly 4 go builds'
if [ -e "$T/out/rn-server-linux-amd64" ] || [ -e "$T/out/rn-server-linux-arm64" ] || [ -e "$T/out/pdnd-manifest.json" ]; then
  fail 'unexpected V6 or pdnd-manifest artifact emitted without V6_CORE_DIR'
fi
cp "$T/out/manifest.json" "$T/manifest.purego"
# 空字符串 V6_CORE_DIR 必须与未设置产出一致
run_build V6_CORE_DIR="" || { cat "$T/stderr" >&2; fail 'build with empty V6_CORE_DIR failed'; }
cmp -s "$T/manifest.purego" "$T/out/manifest.json" || fail 'empty V6_CORE_DIR manifest differs from unset V6_CORE_DIR'
# 反向对照：显式设置 V6_CORE_DIR 与 PDND_SERIAL 时确实产出 v6_core，确保上述反向断言非空转
mkdir -p "$T/v6src"
printf '#!/bin/sh\nexit 0\n' >"$T/v6src/rn-server-linux-amd64"
printf '#!/bin/sh\nexit 0\n' >"$T/v6src/rn-server-linux-arm64"
chmod +x "$T/v6src/rn-server-linux-amd64" "$T/v6src/rn-server-linux-arm64"
run_build V6_CORE_DIR="$T/v6src" PDND_SERIAL=101 || { cat "$T/stderr" >&2; fail 'build with V6_CORE_DIR failed'; }
grep -q '"v6_core": {' "$T/out/manifest.json" || fail "manifest missing v6_core when V6_CORE_DIR is set: $(cat "$T/out/manifest.json")"
[ "$(grep -c '"name":' "$T/out/manifest.json")" = 6 ] || fail "expected 6 artifact entries with V6_CORE_DIR: $(cat "$T/out/manifest.json")"
[ -f "$T/out/pdnd-manifest.json" ] && grep -q '"v6_core"' "$T/out/pdnd-manifest.json" || fail 'pdnd-manifest.json missing v6_core when V6_CORE_DIR and PDND_SERIAL are set'

printf 'pdnd release toolchain mock: PASS\n'
