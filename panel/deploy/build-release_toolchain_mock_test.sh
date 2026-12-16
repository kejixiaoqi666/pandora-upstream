#!/usr/bin/env bash
# build-release.sh 的 Go 工具链固定、geoip 下载与发布树：不需要真 Go、npm、GNU tar、网络。
# 在临时目录里放一份 build-release.sh 与桩 go / npm / tar / curl，实跑整条构建，验证：
#   1. 正常构建产物与 release-artifact.env（5 键）、无 migrations/goose/旧二进制名；
#   2. 所有 go build 带 GOTOOLCHAIN=go<panel|pdnd 版本>，BUILD-INFO 写两版本；
#   3. curl 每个库只调一次，缓存命中后不再下载；
#   4–6. 摘要/只给 URL/工具链三种失败；
#   7. 脚本静态禁词；
#   8. pdnd 发布清单（摘要与二进制一致、serial 编进 pdnd）、只构建节点端、带外签名的复现核对；
#   1、2a 迁移清单 deploy/MIGRATE-MANIFEST（go run 生成、进 SHA256SUMS，格式不对拒绝出包）；
#   1b release-artifact.env 的 PANDORA_ROLLBACK_SWAP_FROM（回滚兼容检查过了的上一个 Release）。
set -euo pipefail

DEPLOY="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
fail() { printf 'build-release toolchain: %s\n' "$*" >&2; exit 1; }
for tool in make sha256sum realpath gzip; do
  command -v "$tool" >/dev/null 2>&1 || { printf 'build-release toolchain: SKIP (no %s)\n' "$tool"; exit 0; }
done

T="$(mktemp -d)"
trap 'rm -rf -- "$T"' EXIT
PANEL_TC_VERSION=1.26.8
PDND_TC_VERSION=1.26.7
FAKE_XDB='fake-xdb'
FAKE_XDB_SHA="$(printf '%s' "$FAKE_XDB" | sha256sum | awk '{print $1}')"

mkdir -p "$T/tree/panel" "$T/tree/pdnd" "$T/stub"
cp -R "$DEPLOY" "$T/tree/panel/deploy"
mkdir -p "$T/tree/.agents/skills/prod-ops"; printf '#!/usr/bin/env bash\n' >"$T/tree/.agents/skills/prod-ops/node-round.sh"
printf 'module example.test/panel\ngo %s\n' "$PANEL_TC_VERSION" >"$T/tree/panel/go.mod"
printf 'module example.test/pdnd\ngo %s\n' "$PDND_TC_VERSION" >"$T/tree/pdnd/go.mod"
cat >"$T/tree/panel/Makefile" <<'MK'
frontend-embed:
	mkdir -p web/admin web/customer
	echo real > web/admin/index.html
	echo real > web/customer/index.html
MK

# 清单里 p7 尚未改名的文件：占位即可，测的是 build-release 拷贝与失败语义。
for f in nginx-pandora.conf logrotate-pandora RUNBOOK.md; do
  [ -f "$T/tree/panel/deploy/$f" ] || : >"$T/tree/panel/deploy/$f"
done
for u in pandora-backup.service pandora-backup.timer pandora-health.service pandora-health.timer \
  pandora-shop-tls.service pandora-shop-tls.timer pandora-tls-renew.service pandora-tls-renew.timer pandora-geoip.service pandora-geoip.timer pandora-upgrade-resume.service; do
  [ -f "$T/tree/panel/deploy/systemd/$u" ] || : >"$T/tree/panel/deploy/systemd/$u"
done

mkdir -p "$T/tree/panel/cmd/pandora" "$T/tree/pdnd"
: >"$T/tree/panel/cmd/pandora/main.go"
: >"$T/tree/pdnd/main.go"

GEOIP_ENV=(
  "PANDORA_GEOIP_V4_URL=https://example.test/x.xdb"
  "PANDORA_GEOIP_V4_SHA256=$FAKE_XDB_SHA"
  "PANDORA_GEOIP_V6_URL=https://example.test/x6.xdb"
  "PANDORA_GEOIP_V6_SHA256=$FAKE_XDB_SHA"
)

cat >"$T/stub/go" <<'GO'
#!/usr/bin/env bash
local_tc="${FAKE_GO_LOCAL:-go1.27.1}"
effective() {
  if [ "${FAKE_GO_IGNORE_TOOLCHAIN:-}" != 1 ] && [[ "${GOTOOLCHAIN:-}" == go1* ]]; then echo "$GOTOOLCHAIN"; else echo "$local_tc"; fi
}
[ -n "${FAKE_GO_ARGS_LOG:-}" ] && printf '%s|%s\n' "$PWD" "$*" >>"$FAKE_GO_ARGS_LOG"
printf '%s|%s|GOTOOLCHAIN=%s\n' "$1" "$PWD" "${GOTOOLCHAIN-<unset>}" >>"$FAKE_GO_LOG"
case "$1" in
  env) [ "${2:-}" = GOVERSION ] && effective ;;
  version)
    # go version [-m] <文件>：-m 时照真 go 多打 buildinfo，带过构建标签的有一行「\tbuild\t-tags=…」
    if [ "${2:-}" = -m ]; then
      printf '%s: %s\n\tpath\texample.test/cmd\n' "$3" "$(sed -n 's/^gobuild://p' "$3")"
      tags="$(sed -n 's/^gotags://p' "$3")"
      [ -z "$tags" ] || printf '\tbuild\t-tags=%s\n' "$tags"
    elif [ -n "${2:-}" ]; then printf '%s: %s\n' "$2" "$(sed -n 's/^gobuild://p' "$2")"; else echo "go version $(effective) linux/amd64"; fi ;;
  build)
    out=""; prev=""
    for a in "$@"; do [ "$prev" = -o ] && out="$a"; prev="$a"; done
    printf 'gobuild:%s\n' "${FAKE_GO_BUILD_TC:-$(effective)}" >"$out"
    # FAKE_GO_BUILD_TAGS 模拟 go env 文件里的 GOFLAGS=-tags=…：GOFLAGS='' 等于没设，go 会回落到它。
    # FAKE_GO_TAGGED=panel|pdnd 只污染一种产物（面板是 bin/pandora，其余是节点端），两种各自都要被拒
    case "${FAKE_GO_TAGGED:-all}:$out" in
      all:* | panel:*/bin/pandora) tagged=1 ;;
      pdnd:*/bin/pandora | panel:*) tagged=0 ;;
      *) tagged=1 ;;
    esac
    [ -z "${FAKE_GO_BUILD_TAGS:-}" ] || [ "$tagged" = 0 ] || printf 'gotags:%s\n' "$FAKE_GO_BUILD_TAGS" >>"$out" ;;
  run)
    # 只有 go run ./cmd/pandora migrate manifest：FAKE_GO_RUN_HELP=1 时像不认识子命令的程序那样打印帮助、退 0
    if [ "${FAKE_GO_RUN_HELP:-}" = 1 ]; then printf 'Usage:\n  pandora migrate [command]\n'
    else printf '1 00001_base.sql %064d\n2 00002_next.sql %s\n' 0 "$(printf '%064d' 2 | tr 0 a)"; fi ;;
esac
exit 0
GO
printf '#!/usr/bin/env bash\nexit 0\n' >"$T/stub/npm"
cat >"$T/stub/tar" <<'TAR'
#!/usr/bin/env bash
prev=""
for a in "$@"; do [ "$prev" = -cf ] && : >"$a"; prev="$a"; done
exit 0
TAR
cat >"$T/stub/curl" <<'CURL'
#!/usr/bin/env bash
out=""
prev=""
for a in "$@"; do
  case "$a" in
    -o) prev=o ;;
    -*) ;;
    *)
      if [ "$prev" = o ]; then out="$a"; prev=""; fi ;;
  esac
done
printf '%s' 'fake-xdb' >"$out"
printf 'curl %s\n' "$*" >>"$FAKE_CURL_LOG"
exit 0
CURL
chmod +x "$T/stub/go" "$T/stub/npm" "$T/stub/tar" "$T/stub/curl"

# 构建月固定成 DB-IP 钉的月份：测试结果不随日历变；钉旧了的守卫在 7a 段单独测
DBIP_MONTH="$(sed -n "s/^DBIP_MONTH='\(.*\)'$/\1/p" "$DEPLOY/update-geoip.sh")"
run_build() {
  local keep_out=0
  local -a args=()
  if [ "${1:-}" = --compile ]; then args=(--compile "$2"); shift 2; fi
  if [ "${1:-}" = --keep-out ]; then keep_out=1; shift; fi
  if [ "$keep_out" = 0 ]; then
    rm -rf "$T/out"
    : >"$T/curl.log"
  fi
  : >"$T/go.log"
  : >"$T/goargs.log"
  env PATH="$T/stub:$PATH" FAKE_GO_LOG="$T/go.log" FAKE_CURL_LOG="$T/curl.log" \
    FAKE_GO_ARGS_LOG="$T/goargs.log" \
    PANDORA_BUILD_MONTH="$DBIP_MONTH" PANDORA_VERSION=toolchain-test PANDORA_BUILD_SERIAL=1792540800 PANDORA_COMMIT=0123456789abcdef0123456789abcdef01234567 GOTOOLCHAIN=local "$@" \
    bash "$T/tree/panel/deploy/build-release.sh" "$T/out" "${args[@]}" >"$T/stdout" 2>"$T/stderr"
}

assert_release_tree() {
  local arch root
  arch="$1"
  root="$T/out/pandora-panel_toolchain-test_linux_${arch}"
  [ -f "$root/bin/pandora" ] || fail "missing bin/pandora ($arch)"
  [ -f "$root/pdnd-dist/pandora-native-linux-amd64" ] || fail "missing amd64 native ($arch)"
  [ -f "$root/pdnd-dist/pandora-native-linux-arm64" ] || fail "missing arm64 native ($arch)"
  [ -f "$root/geoip/ip2region_v4.xdb" ] || fail "missing geoip ($arch)"
  [ -f "$root/geoip/ip2region_v6.xdb" ] || fail "missing geoip v6 ($arch)"
  [ -f "$root/deploy/release-artifact.env" ] || fail "missing release-artifact.env ($arch)"
  [ -f "$root/deploy/BUILD-INFO" ] || fail "missing BUILD-INFO ($arch)"
  grep -qx 'PANDORA_RELEASE_VERSION=toolchain-test' "$root/deploy/release-artifact.env" || fail "release version ($arch)"
  for key in PANDORA_BINARY_SHA256 PANDORA_NATIVE_ARTIFACT_AMD64_SHA256 \
    PANDORA_NATIVE_ARTIFACT_ARM64_SHA256 PANDORA_GEOIP_V4_SHA256 PANDORA_GEOIP_V6_SHA256; do
    grep -q "^${key}=" "$root/deploy/release-artifact.env" || fail "missing $key ($arch)"
  done
  local n_units
  n_units="$(find "$root/deploy/systemd" -maxdepth 1 -type f | wc -l | tr -d ' ')"
  [ "$n_units" = 13 ] || fail "expected 13 systemd units ($arch), got $n_units"
  local script
  for script in install.sh install-lib.sh install-web.sh public-base-url.sh platform.sh admin-url.sh bootstrap.sh \
    render-nginx.sh backup-postgres.sh verify-backup.sh restore-postgres.sh healthcheck.sh \
    panel-result.sh panel-receipt-access.sh \
    error-groups.sh edge-tls.sh shop-tls.sh update-cloudflare-realip.sh update-geoip.sh pg-revive.sh psql.sh node-round.sh; do
    [ -f "$root/deploy/$script" ] || fail "missing deploy/$script ($arch)"
  done
  # 节点轮次脚本的来历：第三列是包里那份的 sha256（面板机拿它核来历与文件对得上）
  [ "$(awk '{ print $3 }' "$root/deploy/node-round.src")" = "$(sha256sum "$root/deploy/node-round.sh" | awk '{print $1}')" ] \
    || fail "deploy/node-round.src 与 node-round.sh 对不上 ($arch)"
  for script in configure-app-role.sql nginx-pandora.conf postgresql-pandora.conf logrotate-pandora \
    backup-webdav.example.json RUNBOOK.md config.example.yaml secrets.env.example; do
    [ -f "$root/deploy/$script" ] || fail "missing deploy/$script ($arch)"
  done
  [ ! -e "$root/migrations" ] || fail "migrations must not exist ($arch)"
  find "$root" -name goose -print -quit | grep -q . && fail "goose must not exist ($arch)"
  find "$root" -name 'aegis-*' -print -quit | grep -q . && fail "aegis-named file must not exist ($arch)"
  grep -q 'geoip/ip2region_v4.xdb' "$root/SHA256SUMS" || fail "SHA256SUMS missing geoip line ($arch)"
  grep -q 'geoip/ip2region_v6.xdb' "$root/SHA256SUMS" || fail "SHA256SUMS missing geoip v6 line ($arch)"
  [ -f "$root/pdnd-dist/pdnd-manifest.json" ] || fail "missing pdnd-manifest.json ($arch)"
  local amd64_sha arm64_sha
  amd64_sha="$(sha256sum "$root/pdnd-dist/pandora-native-linux-amd64" | awk '{print $1}')"
  arm64_sha="$(sha256sum "$root/pdnd-dist/pandora-native-linux-arm64" | awk '{print $1}')"
  grep -Fq "\"linux-amd64\": { \"file\": \"pandora-native-linux-amd64\", \"sha256\": \"$amd64_sha\" }" "$root/pdnd-dist/pdnd-manifest.json" \
    || fail "manifest amd64 sha ($arch)"
  grep -Fq "\"linux-arm64\": { \"file\": \"pandora-native-linux-arm64\", \"sha256\": \"$arm64_sha\" }" "$root/pdnd-dist/pdnd-manifest.json" \
    || fail "manifest arm64 sha ($arch)"
  grep -Fq '"serial": 1792540800,' "$root/pdnd-dist/pdnd-manifest.json" || fail "manifest serial ($arch)"
  grep -Fq '"version": "toolchain-test",' "$root/pdnd-dist/pdnd-manifest.json" || fail "manifest version ($arch)"
  grep -Fq '"schema": 1,' "$root/pdnd-dist/pdnd-manifest.json" || fail "manifest schema ($arch)"
  grep -q 'pdnd-dist/pdnd-manifest.json' "$root/SHA256SUMS" || fail "SHA256SUMS missing manifest ($arch)"
  # 迁移清单：go run 出来的原样进包、进 SHA256SUMS
  [ "$(cat "$root/deploy/MIGRATE-MANIFEST")" = "$(printf '1 00001_base.sql %064d\n2 00002_next.sql %s' 0 "$(printf '%064d' 2 | tr 0 a)")" ] \
    || fail "deploy/MIGRATE-MANIFEST content ($arch): $(cat "$root/deploy/MIGRATE-MANIFEST")"
  grep -q ' deploy/MIGRATE-MANIFEST$' "$root/SHA256SUMS" || fail "SHA256SUMS missing MIGRATE-MANIFEST ($arch)"
}

# --- 1. 正常构建 ---
run_build "${GEOIP_ENV[@]}" || { cat "$T/stderr" >&2; fail 'build with pinned toolchains failed'; }
assert_release_tree amd64
assert_release_tree arm64

panel_tc="go$PANEL_TC_VERSION"
pdnd_tc="go$PDND_TC_VERSION"
mutating="$(grep -E '^(build|run)\|' "$T/go.log")"
[ -n "$mutating" ] || fail 'the stub go was never asked to build'
bad="$(grep -Ev "GOTOOLCHAIN=(${panel_tc}|${pdnd_tc})\$" <<<"$mutating" || true)"
[ -z "$bad" ] || fail "go invoked without a pinned toolchain:\n$bad"
grep -E '^build\|.*/tree/pdnd\|' "$T/go.log" | grep -vq "GOTOOLCHAIN=${pdnd_tc}\$" && fail 'a pdnd build did not use the pdnd go.mod toolchain'
grep -qE '^build\|.*/tree/pdnd\|' "$T/go.log" || fail 'pdnd was never built'
grep -E '^build\|' "$T/go.log" | grep -v '/tree/pdnd|' | grep -vq "GOTOOLCHAIN=${panel_tc}\$" && fail 'a panel build did not use the panel go.mod toolchain'
[ "$(grep -c '^build|.*/tree/panel|' "$T/go.log")" -eq 2 ] || fail 'expected two panel pandora builds (amd64+arm64)'
[ "$(grep -c '^run|.*/tree/panel|' "$T/go.log")" -eq 1 ] || fail 'expected one go run for the migrate manifest'
grep -q '/tree/panel|run -buildvcs=false -trimpath ./cmd/pandora migrate manifest$' "$T/goargs.log" || fail 'migrate manifest not generated from ./cmd/pandora'
info="$T/out/pandora-panel_toolchain-test_linux_amd64/deploy/BUILD-INFO"
grep -qx "PANEL_GO_TOOLCHAIN=$panel_tc" "$info" && grep -qx "PDND_GO_TOOLCHAIN=$pdnd_tc" "$info" || fail "BUILD-INFO content: $(cat "$info")"

for arch in amd64 arm64; do
  [ ! -f "$T/out/pandora-panel_toolchain-test_linux_${arch}/pdnd-dist/pdnd-manifest.json.sig" ] \
    || fail "unexpected .sig without PDND_SIGNATURE_DIR ($arch)"
done
cmp -s "$T/out/pandora-panel_toolchain-test_linux_amd64/pdnd-dist/pdnd-manifest.json" \
  "$T/out/pandora-panel_toolchain-test_linux_arm64/pdnd-dist/pdnd-manifest.json" || fail 'the two packages carry different pdnd manifests'
# goargs.log 每行是「目录|全部参数」：节点端只构建一份（两架构各一次），都要带 buildSerial。
pdnd_builds="$(grep -E '/tree/pdnd\|build ' "$T/goargs.log" || true)"
[ "$(grep -c . <<<"$pdnd_builds")" = 2 ] || fail "expected two pdnd builds in goargs.log, got: $pdnd_builds"
grep -vq -- '-X main.buildSerial=1792540800' <<<"$pdnd_builds" && fail 'pdnd build missing buildSerial ldflag'
# 面板两次构建都带版本号与提交号（批 8.3：-buildvcs=false 下诊断摘要的「版本」「构建提交」靠它们）
panel_builds="$(grep -E '/tree/panel\|build .*cmd/pandora' "$T/goargs.log" || true)"
[ "$(grep -c . <<<"$panel_builds")" = 2 ] || fail "expected two panel builds in goargs.log, got: $panel_builds"
grep -vq -- '-X example.test/panel/internal/app.buildVersion=toolchain-test' <<<"$panel_builds" && fail 'panel build missing buildVersion ldflag'
grep -vq -- '-X example.test/panel/internal/app.buildCommit=0123456789abcdef0123456789abcdef01234567' <<<"$panel_builds" && fail 'panel build missing buildCommit ldflag'

# --- 1b. 回滚兼容：没给是空行；给了上一个 Release 就照写；不合规或等于这一版拒绝出包 ---
grep -qx 'PANDORA_ROLLBACK_SWAP_FROM=' "$T/out/pandora-panel_toolchain-test_linux_amd64/deploy/release-artifact.env" \
  || fail 'release-artifact.env should carry an empty PANDORA_ROLLBACK_SWAP_FROM by default'
amd64=$(printf amd64 | sha256sum | cut -c1-64)
arm64=$(printf arm64 | sha256sum | cut -c1-64)
run_build "${GEOIP_ENV[@]}" PANDORA_ROLLBACK_SWAP_FROM=toolchain-prev PANDORA_ROLLBACK_AMD64="$amd64" PANDORA_ROLLBACK_ARM64="$arm64" || { cat "$T/stderr" >&2; fail 'build with PANDORA_ROLLBACK_SWAP_FROM failed'; }
for arch in amd64 arm64; do
  grep -qx "PANDORA_RECOVERY_SHA256=${!arch}" "$T/out/pandora-panel_toolchain-test_linux_${arch}/deploy/release-artifact.env" || fail "wrong recovery digest ($arch)"
  grep -qx 'PANDORA_ROLLBACK_SWAP_FROM=toolchain-prev' "$T/out/pandora-panel_toolchain-test_linux_${arch}/deploy/release-artifact.env" \
    || fail "PANDORA_ROLLBACK_SWAP_FROM not written ($arch)"
done
for bad in 'v1 2' toolchain-test; do
  if run_build "${GEOIP_ENV[@]}" PANDORA_ROLLBACK_SWAP_FROM="$bad"; then fail "PANDORA_ROLLBACK_SWAP_FROM='$bad' was accepted"; fi
  grep -q 'PANDORA_ROLLBACK_SWAP_FROM must match' "$T/stderr" || fail "swap-from message missing: $(cat "$T/stderr")"
done

# --- 2a. 迁移清单生成不出来（程序不认识 manifest 子命令、打印帮助退 0）：拒绝出包 ---
if run_build FAKE_GO_RUN_HELP=1 "${GEOIP_ENV[@]}"; then fail 'a malformed migrate manifest was accepted'; fi
grep -q 'malformed' "$T/stderr" || fail "manifest message missing: $(cat "$T/stderr")"
run_build "${GEOIP_ENV[@]}" || { cat "$T/stderr" >&2; fail 'rebuild after 2a failed'; }

# --- 3. curl 每个库一次（v4、v6 共两次）；再构建命中缓存 ---
curl_calls="$(wc -l <"$T/curl.log" | tr -d ' ')"
[ "$curl_calls" = 2 ] || fail "expected two curl calls (v4, v6), got $curl_calls"
run_build --keep-out "${GEOIP_ENV[@]}" || fail 'cached rebuild failed'
[ "$(wc -l <"$T/curl.log" | tr -d ' ')" = 2 ] || fail 'curl must not run again when cache hits'

# --- 4. 摘要对不上 ---
rm -rf "$T/out"
if run_build "${GEOIP_ENV[0]}" PANDORA_GEOIP_V4_SHA256=0000000000000000000000000000000000000000000000000000000000000000; then
  fail 'wrong geoip digest was accepted'
fi
grep -q 'SHA-256 mismatch' "$T/stderr" || fail "digest message missing: $(cat "$T/stderr")"
cache_glob="$T/out/.cache/ip2region_v4-*.xdb"
if compgen -G "$cache_glob" >/dev/null; then
  fail 'cache file left after digest mismatch'
fi

# --- 5. 只给 URL ---
if run_build PANDORA_GEOIP_V4_URL=https://example.test/x.xdb; then
  fail 'URL without SHA was accepted'
fi
grep -q 'PANDORA_GEOIP_V4_URL and PANDORA_GEOIP_V4_SHA256' "$T/stderr" || fail "override pair message missing: $(cat "$T/stderr")"

# --- 6. 工具链三种失败 ---
if run_build FAKE_GO_IGNORE_TOOLCHAIN=1 "${GEOIP_ENV[@]}"; then fail 'go ignoring GOTOOLCHAIN was accepted'; fi
grep -q 'Go toolchain mismatch' "$T/stderr" || fail "mismatch message missing: $(cat "$T/stderr")"

if run_build FAKE_GO_BUILD_TC=go1.20.0 "${GEOIP_ENV[@]}"; then fail 'wrong binary Go version was accepted'; fi
grep -q 'was built with' "$T/stderr" || fail "binary mismatch message missing: $(cat "$T/stderr")"

# 发布包不许带构建标签：GOFLAGS='' 在 Go 看来等于没设，会回落到 go env 文件里的 GOFLAGS（如 -tags=dev，带上就把 /__dev 发出去了）
# 面板、节点端分别单独受污染，各自都要被拒（只测两种一起污染时，先构建的节点端先失败，掩盖面板没被核）
if run_build FAKE_GO_BUILD_TAGS=dev FAKE_GO_TAGGED=panel "${GEOIP_ENV[@]}"; then fail 'panel binary built with -tags=dev was accepted'; fi
grep -q 'bin/pandora was built with build tags' "$T/stderr" || fail "panel build tags message missing: $(cat "$T/stderr")"
if run_build FAKE_GO_BUILD_TAGS=dev FAKE_GO_TAGGED=pdnd "${GEOIP_ENV[@]}"; then fail 'pdnd binary built with -tags=dev was accepted'; fi
grep -q 'pdnd-dist/pandora-native-linux-[a-z0-9]* was built with build tags' "$T/stderr" || fail "pdnd build tags message missing: $(cat "$T/stderr")"

printf 'module example.test/panel\ngo 1.26\n' >"$T/tree/panel/go.mod"
if run_build "${GEOIP_ENV[@]}"; then fail 'go directive without patch was accepted'; fi
grep -q 'full x.y.z' "$T/stderr" || fail "directive message missing: $(cat "$T/stderr")"
printf 'module example.test/panel\ngo %s\n' "$PANEL_TC_VERSION" >"$T/tree/panel/go.mod"

for arch in amd64 arm64; do
  run_build --compile "$arch" "${GEOIP_ENV[@]}" || { cat "$T/stderr" >&2; fail "panel compile failed ($arch)"; }
  [[ -s $T/out/pandora-panel_toolchain-test_linux_$arch/bin/pandora ]] || fail "missing panel ($arch)"
  [[ ! -e $T/out/pdnd-dist ]] || fail "panel job also built node ($arch)"
done

# --- 8. 只构建节点端；带外签名经 PDND_SIGNATURE_DIR 放进包里 ---
run_build PANDORA_PDND_ONLY=1 || { cat "$T/stderr" >&2; fail 'pdnd-only build failed'; }
[ -f "$T/out/pdnd-dist/pdnd-manifest.json" ] || fail 'pdnd-only build wrote no manifest'
[ ! -e "$T/out/pandora-panel_toolchain-test_linux_amd64" ] || fail 'pdnd-only build must not build the panel package'
[ ! -s "$T/curl.log" ] || fail 'pdnd-only build must not download geoip'
grep -q '^build|.*/tree/panel|' "$T/go.log" && fail 'pdnd-only build must not build pandora'
signed="$T/signed"
rm -rf "$signed"
mkdir -p "$signed"
cp "$T/out/pdnd-dist/pdnd-manifest.json" "$signed/"
printf '{"key_id":"0000000000000000","sig":"stub"}\n' >"$signed/pdnd-manifest.json.sig"

run_build "${GEOIP_ENV[@]}" PDND_SIGNATURE_DIR="$signed" || { cat "$T/stderr" >&2; fail 'build with PDND_SIGNATURE_DIR failed'; }
for arch in amd64 arm64; do
  root="$T/out/pandora-panel_toolchain-test_linux_${arch}"
  cmp -s "$root/pdnd-dist/pdnd-manifest.json.sig" "$signed/pdnd-manifest.json.sig" || fail "missing or wrong .sig ($arch)"
  grep -q 'pdnd-dist/pdnd-manifest.json.sig' "$root/SHA256SUMS" || fail "SHA256SUMS missing .sig ($arch)"
done

# 签过名的清单与重新构建出的不同（节点端没复现）：拒绝
sed 's/"serial": 1792540800/"serial": 1792540801/' "$T/out/pdnd-dist/pdnd-manifest.json" >"$signed/pdnd-manifest.json"
if run_build "${GEOIP_ENV[@]}" PDND_SIGNATURE_DIR="$signed"; then
  fail 'a signed manifest that differs from the rebuilt one was accepted'
fi
grep -q '没能复现' "$T/stderr" || fail "reproducibility message missing: $(cat "$T/stderr")"

rm -f "$signed/pdnd-manifest.json.sig"
if run_build "${GEOIP_ENV[@]}" PDND_SIGNATURE_DIR="$signed"; then
  fail 'PDND_SIGNATURE_DIR without .sig was accepted'
fi
printf '{}\n' >"$signed/pdnd-manifest.json.sig"
if run_build "${GEOIP_ENV[@]}" PDND_SIGNATURE_DIR="$signed" PANDORA_BUILD_SERIAL=0; then
  fail 'signing with serial 0 was accepted'
fi
grep -q serial "$T/stderr" || fail "serial 0 message missing: $(cat "$T/stderr")"

# 签名就地放在 $OUT/pdnd-dist 里：构建会先清空它，必须一开始就拒绝，不能报成「没能复现」
run_build PANDORA_PDND_ONLY=1 || { cat "$T/stderr" >&2; fail 'pdnd-only build failed'; }
printf '{"key_id":"0000000000000000","sig":"stub"}\n' >"$T/out/pdnd-dist/pdnd-manifest.json.sig"
if run_build --keep-out "${GEOIP_ENV[@]}" PDND_SIGNATURE_DIR="$T/out/pdnd-dist"; then
  fail 'PDND_SIGNATURE_DIR inside $OUT/pdnd-dist was accepted'
fi
grep -q '不能在' "$T/stderr" || fail "in-place signature message missing: $(cat "$T/stderr")"
[ -f "$T/out/pdnd-dist/pdnd-manifest.json.sig" ] || fail 'in-place signature was deleted'

if run_build "${GEOIP_ENV[@]}" PANDORA_BUILD_SERIAL=abc; then
  fail 'non-numeric BUILD_SERIAL was accepted'
fi

# --- 8c. 不设 PANDORA_BUILD_SERIAL：序号是主线上最近一次改动节点端代码的提交时间 ---
# 面板发版时节点端没变，序号不变（后台就不会把所有服务器标成「可升级」）；节点端改了，序号变新。
serial_now() {
  run_build PANDORA_PDND_ONLY=1 PANDORA_BUILD_SERIAL= || { cat "$T/stderr" >&2; fail "pdnd-only build failed ($1)"; }
  sed -n 's/.*"serial": \([0-9]*\),.*/\1/p' "$T/out/pdnd-dist/pdnd-manifest.json"
}
commit_at() { # <提交时间> <说明> <要改的文件…>
  local at="$1" msg="$2"; shift 2
  local f
  for f in "$@"; do mkdir -p "$(dirname "$T/tree/$f")"; printf '%s\n' "$msg" >>"$T/tree/$f"; done
  git -C "$T/tree" add -A
  GIT_AUTHOR_DATE="@$at +0000" GIT_COMMITTER_DATE="@$at +0000" git -C "$T/tree" -c user.name=t -c user.email=t@example.test commit -qm "$msg"
}
expect_serial() { # <期望> <情形>
  local got
  got="$(serial_now "$2")"
  [ "$got" = "$1" ] || fail "serial for '$2': want $1, got $got"
}
git -C "$T/tree" init -q -b main
commit_at 1792000000 'first' pdnd/main.go nodeapi/api.go panel/main.go
expect_serial 1792000000 'first build'
git -C "$T/tree" tag v2026.10.1792000000
run_build PANDORA_BUILD_SERIAL= PANDORA_VERSION=v2026.10.1792000000 PANDORA_PDND_ONLY=1 || fail 'first node release'
cp "$T/out/pdnd-dist/pdnd-manifest.json" "$T/first-manifest"
commit_at 1792100000 'panel only' panel/main.go panel/deploy/notes.txt
git -C "$T/tree" tag v2026.10.1792100000
run_build PANDORA_BUILD_SERIAL= PANDORA_VERSION=v2026.10.1792100000 PANDORA_PDND_ONLY=1 || fail 'panel-only release'
cmp "$T/first-manifest" "$T/out/pdnd-dist/pdnd-manifest.json" || fail 'panel release changed node manifest'
[ "$(grep -Fc 'main.buildVersion=v2026.10.1792000000 ' "$T/goargs.log")" = 2 ] || fail 'node binary changed version with panel'
expect_serial 1792000000 'panel changed, node unchanged'
commit_at 1792200000 'node tests and docs only' pdnd/kernel/x_test.go pdnd/tests/perf/a.txt pdnd/README.md
expect_serial 1792000000 'node tests and docs changed'
cmp "$T/first-manifest" "$T/out/pdnd-dist/pdnd-manifest.json" || fail 'tests or docs changed node manifest'
commit_at 1792300000 'node code' pdnd/kernel/x.go
git -C "$T/tree" tag v2026.10.1792300000
expect_serial 1792300000 'node code changed'
grep -Fq '"version": "v2026.10.1792300000"' "$T/out/pdnd-dist/pdnd-manifest.json" || fail 'new node code kept old version'
commit_at 1792400000 'nodeapi' nodeapi/api.go
expect_serial 1792400000 'nodeapi changed'
# 旁支上更早的节点端改动合进主线：按合并的时间算，序号不倒退
git -C "$T/tree" checkout -qb side HEAD~1
commit_at 1792350000 'old side change' pdnd/kernel/y.go
git -C "$T/tree" checkout -q main
GIT_COMMITTER_DATE='@1792500000 +0000' git -C "$T/tree" -c user.name=t -c user.email=t@example.test merge -q --no-ff -m 'merge side' side
expect_serial 1792500000 'older side branch merged later'
# 浅克隆算不出来：拒绝，而不是悄悄用最新提交的时间
rm -rf "$T/shallow"
git clone -q --depth 1 "file://$T/tree" "$T/shallow"
mkdir -p "$T/shallow/panel/deploy"
cp "$T/tree/panel/deploy/build-release.sh" "$T/shallow/panel/deploy/"
if env PATH="$T/stub:$PATH" PANDORA_VERSION=toolchain-test PANDORA_PDND_ONLY=1 PANDORA_BUILD_SERIAL= \
  bash "$T/shallow/panel/deploy/build-release.sh" "$T/out-shallow" >"$T/stdout" 2>"$T/stderr"; then
  fail 'a shallow clone was accepted'
fi
grep -q '浅克隆' "$T/stderr" || fail "shallow clone message missing: $(cat "$T/stderr")"
rm -rf "$T/tree/.git" "$T/shallow"

# --- 7a. DB-IP 钉的月份早于构建月的上一个月：拒绝出包；正好是上一个月照常出 ---
next2="$(date -u -d "$DBIP_MONTH-01 +2 month" +%Y-%m)"
next1="$(date -u -d "$DBIP_MONTH-01 +1 month" +%Y-%m)"
if run_build "${GEOIP_ENV[@]}" PANDORA_BUILD_MONTH="$next2"; then fail 'stale DBIP_MONTH was accepted'; fi
grep -q '下载站只留最近两个月' "$T/stderr" || fail 'stale DBIP_MONTH error does not explain why'
run_build "${GEOIP_ENV[@]}" PANDORA_BUILD_MONTH="$next1" || { cat "$T/stderr" >&2; fail 'DBIP_MONTH of the previous month was rejected'; }

# --- 7. 静态禁词 ---
for word in aegis goose PREBUILT migrations; do
  if grep -qi "$word" "$DEPLOY/build-release.sh"; then
    fail "build-release.sh must not contain $word"
  fi
done
if grep -nE '(^|[^[:alnum:]_.])go1\.[0-9]+\.[0-9]+' "$DEPLOY/build-release.sh" | grep -v '^[0-9]*:[[:space:]]*#'; then
  fail 'build-release.sh hard-codes a Go version'
fi

grep -Fq 'require_binary_toolchain "$PANEL_TOOLCHAIN" "$target/bin/pandora"' "$DEPLOY/build-release.sh" || fail 'panel binary is not checked after build'
grep -Fq 'require_binary_toolchain "$PDND_TOOLCHAIN" "$PDND_STAGE/$pdnd_name"' "$DEPLOY/build-release.sh" || fail 'pdnd binaries are not checked'

printf 'build-release toolchain mock: PASS\n'
