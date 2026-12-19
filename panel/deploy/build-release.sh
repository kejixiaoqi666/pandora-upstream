#!/usr/bin/env bash
# 发布包构建：产出 dist/pandora-panel_<版本>_linux_{amd64,arm64}/
#   bin/pandora、pdnd-dist 下两架构节点端、geoip/ip2region_v4.xdb 与 ip2region_v6.xdb、deploy/（含迁移清单
#   MIGRATE-MANIFEST）与 SHA256SUMS，
#   再打成 .tar.gz 并写 .sha256 / .manifest.sha256 旁路校验文件。
#
# Go 工具链：panel 与 pdnd 各读自己 go.mod 的 go 指令（须为完整 x.y.z），
# 构建时 GOTOOLCHAIN=go<版本> 覆盖环境（含 local），构建后核对 go env 与 go version <二进制>。
# 实际版本写入 deploy/BUILD-INFO。
#
# IPv4 / IPv6 离线库：默认从 GEOIP_V4_URL / GEOIP_V6_URL 下载，SHA-256 须等于对应的 GEOIP_V*_SHA256；
# 缓存于输出目录 .cache/，两架构共用。可用 PANDORA_GEOIP_V4_URL 与 PANDORA_GEOIP_V4_SHA256（V6 同理）
# 同时覆盖（只给一个则失败）。提交号与 panel/go.mod 里 ip2region binding 伪版本同一提交，换版本时 URL 与摘要一起改。
#
# pdnd-dist 另有 pdnd-manifest.json（serial = 发版提交的提交时间，同值经 -X main.buildSerial 编进 pdnd）。
# 本脚本不碰签名私钥：发版 workflow 先在只有 Go 的 job 里用 PANDORA_PDND_ONLY=1 只构建节点端与清单（输出 <输出目录>/pdnd-dist），
# 签好名后把清单与 .sig 放进一个目录，再由构建全量包的 job 经 PDND_SIGNATURE_DIR 交给本脚本：
# 重新构建出的清单必须与签过名的那份逐字节相同（节点端可复现构建），才把 .sig 放进包里；两份都进 SHA256SUMS。
#
# 依赖：go、npm（Node 22.12+）、GNU tar、curl、sha256sum、make、grep。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PDND_ROOT="$(cd "$ROOT/../pdnd" && pwd)"
OUT="${1:-$ROOT/dist}"
# 只认 v* 发布标签：仓库里还有 archive/client-auth 这类带斜杠的归档标签，裸 describe
# 会取到它，版本号带斜杠，被下面的格式检查拒掉，不设 PANDORA_VERSION 就出不了包。
# 没有 v* 标签时 --always 回落到短提交号。
VERSION="${PANDORA_VERSION:-$(git -C "$ROOT" describe --tags --match 'v*' --always --dirty 2>/dev/null || echo dev)}"

# 节点端的发版序号只跟节点端的代码走（12-06 定）：取主线（--first-parent）上最近一次改动 pdnd/ 或 nodeapi/
# 的提交时间，不算节点端的测试与文档。面板发版时节点端没改，序号就和上一版相同，后台不会把所有服务器都标成「可升级」；
# 节点端改了，序号变新，照常提示。走主线是为了合并进来的旧提交也按合并的时间算，序号不会倒退。
# 浅克隆里看不到上一次改动（git 会把最早那个提交当成改了所有文件），算出来的序号不对，直接拒绝。
NODE_SERIAL_PATHS=(pdnd nodeapi ':(exclude)pdnd/tests' ':(exclude,glob)**/*_test.go' ':(exclude,glob)**/*.md')
BUILD_SERIAL="${PANDORA_BUILD_SERIAL:-}"
NODE_VERSION="$VERSION"
if [ -z "$BUILD_SERIAL" ] && git -C "$ROOT" rev-parse --git-dir >/dev/null 2>&1; then
  if [ "$(git -C "$ROOT" rev-parse --is-shallow-repository)" = true ]; then
    echo "浅克隆算不出节点端的发版序号：先 git fetch --unshallow，或设 PANDORA_BUILD_SERIAL" >&2
    exit 1
  fi
  node_change="$(git -C "$ROOT/.." log -1 --first-parent --format='%H %ct' HEAD -- "${NODE_SERIAL_PATHS[@]}")"
  BUILD_SERIAL="${node_change##* }"
  # 复用这份节点代码首次进入的正式版本。只沿主线查到该提交（含），不拿旁支或未来的标签。
  # 未打标签的首次构建仍用本次版本，演练不用创建标签。
  if [ -n "$node_change" ]; then
    distance="$(git -C "$ROOT" rev-list --first-parent --count "${node_change%% *}..HEAD")"
    first_tag="$(git -C "$ROOT" log --first-parent -n "$((distance + 1))" --decorate=short --decorate-refs='refs/tags/v*' --format=%D HEAD |
      awk -F ', ' '{for (i=1;i<=NF;i++) if ($i ~ /^tag: v[0-9]+\.[0-9]+\.[0-9]+$/) tag=substr($i,6)} END {print tag}')"
    NODE_VERSION="${first_tag:-$VERSION}"
  fi
fi
if [ -z "$BUILD_SERIAL" ]; then
  BUILD_SERIAL=0
  echo "拿不到提交时间（不是 git 工作区）：pdnd 的 build_serial 为 0，这份包的节点端不能在线升级" >&2
fi
if [[ ! "$BUILD_SERIAL" =~ ^[0-9]{1,19}$ ]]; then
  echo "BUILD_SERIAL must be 1–19 decimal digits, got: $BUILD_SERIAL" >&2
  exit 1
fi

# 面板的版本号与提交号经 -ldflags -X 编进二进制（批 8.3）：-buildvcs=false 下 build info 没有提交号，
# 后台诊断摘要的「版本」「构建提交」靠这两个值。不是 git 工作区时提交号为空，诊断照写「未记录」。
COMMIT="${PANDORA_COMMIT:-$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || true)}"
if [ -n "$COMMIT" ] && [[ ! "$COMMIT" =~ ^[0-9a-f]{40}$ ]]; then
  echo "PANDORA_COMMIT must be a full 40-char lowercase hex commit, got: $COMMIT" >&2
  exit 1
fi
# awk 直接读文件、不经管道：awk 提前 exit 时上游 tr 会吃 SIGPIPE，pipefail 下整个脚本退出（WSL 分块读 /mnt/c 时必现）
PANEL_MODULE="$(awk '{ sub(/\r$/, "") } $1 == "module" { print $2; exit }' "$ROOT/go.mod")"
if [ -z "$PANEL_MODULE" ]; then
  echo "cannot read the module path from $ROOT/go.mod" >&2
  exit 1
fi
PANEL_LDFLAGS="-s -w -buildid= -X $PANEL_MODULE/internal/app.buildVersion=$VERSION -X $PANEL_MODULE/internal/app.buildCommit=$COMMIT"

# 与 panel/go.mod 里 github.com/lionsoul2014/ip2region/binding/golang 伪版本同一提交（xdb 与读取库配套），约 11 MB。
GEOIP_V4_URL_DEFAULT='https://raw.githubusercontent.com/lionsoul2014/ip2region/f1781b7f9b7a17c96246433d83804404f0a22120/data/ip2region_v4.xdb'
GEOIP_V4_SHA256_DEFAULT='a29fb3e8b204dfdf45b9bc082e12845b5eaac18cd467849d2888baa9fde383c8'
# 同一提交的 IPv6 库，约 36 MB；读取用文件模式（不进内存），IPv6 来源的归属地靠它。
GEOIP_V6_URL_DEFAULT='https://raw.githubusercontent.com/lionsoul2014/ip2region/f1781b7f9b7a17c96246433d83804404f0a22120/data/ip2region_v6.xdb'
GEOIP_V6_SHA256_DEFAULT='1f0be1ffbbc3e4eeef10f354e01355f22f57ec649a496a17fd602539f3d384c1'

# 发布包 deploy/：拷贝与归档共用同一组名单（勿在此处再写第二份列表）。
release_scripts=(
  install.sh install-lib.sh install-web.sh public-base-url.sh platform.sh admin-url.sh bootstrap.sh
  render-nginx.sh backup-postgres.sh verify-backup.sh restore-postgres.sh healthcheck.sh
  panel-result.sh panel-receipt-access.sh
  error-groups.sh edge-tls.sh shop-tls.sh update-cloudflare-realip.sh update-geoip.sh pg-revive.sh psql.sh
)
release_data=(
  configure-app-role.sql nginx-pandora.conf postgresql-pandora.conf logrotate-pandora
  backup-webdav.example.json RUNBOOK.md config.example.yaml secrets.env.example
)
release_units=(
  pandora-serve.service pandora-worker.service pandora-backup.service pandora-backup.timer
  pandora-health.service pandora-health.timer pandora-tls-renew.service pandora-tls-renew.timer
  pandora-shop-tls.service pandora-shop-tls.timer
  pandora-geoip.service pandora-geoip.timer pandora-upgrade-resume.service
)

# 节点轮次脚本（prod-ops 的 node-round.sh）随包走：面板机上的 tick 看到包里的比自己新就换上，开轮前核对自己不比包里的旧
# （xiaobai 12-12 同意的审查第三批）。来历 node-round.src 与 prod-ops push-tool.sh 的 .src 同一格式：
# 「检出 HEAD 的提交时间 提交号 文件 sha256」，不是 git 工作区时提交时间写 0（面板机不拿它比新旧）
NODE_ROUND_SRC_FILE="$ROOT/../.agents/skills/prod-ops/node-round.sh"
[ -f "$NODE_ROUND_SRC_FILE" ] || { echo "missing .agents/skills/prod-ops/node-round.sh for the release" >&2; exit 1; }
NODE_ROUND_HEAD="$(git -C "$ROOT/.." log -1 --format='%ct %H' HEAD 2>/dev/null || true)"
NODE_ROUND_SRC="${NODE_ROUND_HEAD:-0 -} $(sha256sum "$NODE_ROUND_SRC_FILE" | awk '{print $1}')"

command -v grep >/dev/null 2>&1 || { echo "missing grep for release validation" >&2; exit 1; }
command -v cmp >/dev/null 2>&1 || { echo "missing cmp for the pdnd manifest check" >&2; exit 1; }

if [[ ! "$VERSION" =~ ^[A-Za-z0-9._-]+$ ]] || [ "$VERSION" = . ] || [ "$VERSION" = .. ]; then
  echo "PANDORA_VERSION must match [A-Za-z0-9._-]+ and cannot be . or .." >&2
  exit 1
fi

# 回滚兼容（RUNBOOK 第 10 章「只换程序的回滚」）：release.yml 的 rollback-compat job 验证过预测基准（release.sh predicted-base，一般是上一个已发布 Release）的程序跑得了这一版
# 迁移后的库时，把那个版本号交进来，写进 release-artifact.env（装到 /opt/pandora/release.env）。upgrade.sh 回滚到那一版时
# 只换程序、不退迁移；空着（没验证、没过或登记了要退库）就照旧退迁移
ROLLBACK_SWAP_FROM="${PANDORA_ROLLBACK_SWAP_FROM:-}"
if [ -n "$ROLLBACK_SWAP_FROM" ] && { [[ ! "$ROLLBACK_SWAP_FROM" =~ ^[A-Za-z0-9._-]+$ ]] || [ "$ROLLBACK_SWAP_FROM" = "$VERSION" ]; }; then
  echo "PANDORA_ROLLBACK_SWAP_FROM must match [A-Za-z0-9._-]+ and differ from PANDORA_VERSION" >&2
  exit 1
fi

# Go 工具链固定：发布构建一律用各自 go.mod 的 go 指令所指的那一版（panel 与 pdnd 分别读），
# 不写死版本号、不信构建机上恰好装着哪一版。
go_toolchain_of() {
  local dir="$1" directive
  directive="$(awk '{ sub(/\r$/, "") } /^go[[:space:]]+[0-9]/ { print $2; exit }' "$dir/go.mod")"
  if [[ ! "$directive" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "$dir/go.mod: the go directive must be a full x.y.z version to pin the toolchain, got '${directive:-none}'" >&2
    return 1
  fi
  printf 'go%s' "$directive"
}
PANEL_TOOLCHAIN="$(go_toolchain_of "$ROOT")" || exit 1
PDND_TOOLCHAIN="$(go_toolchain_of "$PDND_ROOT")" || exit 1

require_toolchain() {
  local toolchain="$1" dir="$2" resolved
  resolved="$(cd "$dir" && GOTOOLCHAIN="$toolchain" GOFLAGS='' go env GOVERSION 2>/dev/null)" || resolved=""
  [ "$resolved" = "$toolchain" ] || {
    echo "Go toolchain mismatch for $dir: go.mod requires $toolchain but the go command resolved '${resolved:-nothing}'" >&2
    echo "  (GOTOOLCHAIN=$toolchain must be installed or downloadable on this build host)" >&2
    exit 1
  }
}

# require_binary_toolchain 核产物：工具链是钉住的那个，buildinfo 里没有构建标签。
# 发布构建一个标签都不带（带 dev 就把 /__dev 一键登录发出去了）；GOFLAGS='' 在 Go 看来等于没设，
# 会回落到 go env 文件（go env -w）里的 GOFLAGS，所以只能事后按 buildinfo 核，不能只靠命令行。
require_binary_toolchain() {
  local toolchain="$1" file="$2" out built info
  out="$(GOTOOLCHAIN=local GOFLAGS='' go version "$file" 2>/dev/null)" || out=""
  built="${out##*: }"
  [ "$built" = "$toolchain" ] || {
    echo "binary ${file#"$OUT"/} was built with '${built:-unknown}', expected $toolchain" >&2
    exit 1
  }
  info="$(GOTOOLCHAIN=local GOFLAGS='' go version -m "$file" 2>/dev/null)" || {
    echo "binary ${file#"$OUT"/}: go version -m failed, cannot check its build tags" >&2
    exit 1
  }
  if printf '%s\n' "$info" | grep -Eq '^[[:space:]]+build[[:space:]]+-tags='; then
    echo "binary ${file#"$OUT"/} was built with build tags ($(printf '%s\n' "$info" | grep -Eo -- '-tags=[^[:space:]]*' | head -n1)); release builds take none (check GOFLAGS in 'go env')" >&2
    exit 1
  fi
}

command -v go >/dev/null 2>&1 || {
  echo "missing Go (the go command; the pinned toolchain $PANEL_TOOLCHAIN / $PDND_TOOLCHAIN is selected via GOTOOLCHAIN)" >&2
  exit 1
}
require_toolchain "$PANEL_TOOLCHAIN" "$ROOT"
require_toolchain "$PDND_TOOLCHAIN" "$PDND_ROOT"

# resolve_geoip_source V4|V6：定下 GEOIP_<族>_URL / GEOIP_<族>_SHA256（缺省值或成对的覆盖）。
resolve_geoip_source() {
  local fam="$1" url_set=0 sha_set=0 url sha ovr_url ovr_sha def_url def_sha
  def_url="GEOIP_${fam}_URL_DEFAULT"; def_sha="GEOIP_${fam}_SHA256_DEFAULT"
  ovr_url="PANDORA_GEOIP_${fam}_URL"; ovr_sha="PANDORA_GEOIP_${fam}_SHA256"
  url="${!def_url}"; sha="${!def_sha}"
  if [ -n "${!ovr_url:-}" ]; then url_set=1; url="${!ovr_url}"; fi
  if [ -n "${!ovr_sha:-}" ]; then sha_set=1; sha="${!ovr_sha}"; fi
  if [ "$url_set" -ne "$sha_set" ]; then
    echo "$ovr_url and $ovr_sha must both be set to override the default ip2region bundle" >&2
    exit 1
  fi
  if [[ ! "$sha" =~ ^[0-9a-fA-F]{64}$ ]]; then
    echo "GEOIP_${fam}_SHA256 must be 64 hex digits" >&2
    exit 1
  fi
  printf -v "GEOIP_${fam}_URL" '%s' "$url"
  printf -v "GEOIP_${fam}_SHA256" '%s' "$(printf '%s' "$sha" | tr '[:upper:]' '[:lower:]')"
}

# ensure_geoip_cache V4|V6：下载（或复用缓存）并核对摘要，结果路径写进 GEOIP_<族>_CACHE_FILE。
ensure_geoip_cache() {
  local fam="$1" name cache_dir cache_file tmp digest url_var sha_var
  name="ip2region_$(printf '%s' "$fam" | tr '[:upper:]' '[:lower:]')"
  url_var="GEOIP_${fam}_URL"; sha_var="GEOIP_${fam}_SHA256"
  cache_dir="$OUT/.cache"
  cache_file="$cache_dir/${name}-${!sha_var}.xdb"
  if [ -f "$cache_file" ]; then
    digest="$(sha256sum "$cache_file" | awk '{print $1}')"
    if [ "$digest" = "${!sha_var}" ]; then
      printf -v "GEOIP_${fam}_CACHE_FILE" '%s' "$cache_file"
      return 0
    fi
  fi
  command -v curl >/dev/null 2>&1 || { echo "missing curl to fetch ${name}.xdb" >&2; exit 1; }
  mkdir -p "$cache_dir"
  tmp="$(mktemp "$cache_dir/.${name}.XXXXXX")"
  curl -fsSL --retry 3 -o "$tmp" "${!url_var}"
  digest="$(sha256sum "$tmp" | awk '{print $1}')"
  if [ "$digest" != "${!sha_var}" ]; then
    rm -f "$tmp"
    echo "${name}.xdb SHA-256 mismatch: expected ${!sha_var} got $digest" >&2
    exit 1
  fi
  mv "$tmp" "$cache_file"
  printf -v "GEOIP_${fam}_CACHE_FILE" '%s' "$cache_file"
}

mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd -P)"
[ "$OUT" != / ] || { echo "release output directory cannot be /" >&2; exit 1; }

if [ -n "${PDND_SIGNATURE_DIR:-}" ]; then
  for f in pdnd-manifest.json pdnd-manifest.json.sig; do
    if [ ! -f "$PDND_SIGNATURE_DIR/$f" ] || [ -L "$PDND_SIGNATURE_DIR/$f" ]; then
      echo "PDND_SIGNATURE_DIR must hold a regular $f: ${PDND_SIGNATURE_DIR}" >&2
      exit 1
    fi
  done
  if [ "$BUILD_SERIAL" = 0 ]; then
    echo "serial 为 0 的清单签了也没有节点会接受" >&2
    exit 1
  fi
  # 下面会清空 $OUT/pdnd-dist 重新构建：签名放在里面会先被删掉，再报成「没能复现构建」
  sig_dir="$(cd "$PDND_SIGNATURE_DIR" && pwd -P)"
  case "$sig_dir/" in
    "$OUT/pdnd-dist/"*)
      echo "PDND_SIGNATURE_DIR 不能在 \$OUT/pdnd-dist 里（构建会清空它），先把两份文件拷到别处: ${PDND_SIGNATURE_DIR}" >&2
      exit 1
      ;;
  esac
fi

# 节点端两架构只构建一份，两个发布包放同样的字节。
PDND_STAGE="$OUT/pdnd-dist"
arches=(amd64 arm64)
case "${2:-}" in
  --compile) case "${3:-}" in amd64|arm64) arches=("$3");; *) exit 2;; esac ;;
  --assemble|'') ;;
  *) exit 2 ;;
esac
build_nodes() {
rm -rf "$PDND_STAGE"
mkdir -p "$PDND_STAGE"
for node_arch in "${arches[@]}"; do
  pdnd_name="pandora-native-linux-$node_arch"
  echo "building linux/$node_arch $pdnd_name"
  (cd "$PDND_ROOT" && GOTOOLCHAIN="$PDND_TOOLCHAIN" GOFLAGS='' CGO_ENABLED=0 GOOS=linux GOARCH="$node_arch" \
    go build -buildvcs=false -mod=readonly -trimpath -ldflags="-s -w -buildid= -X main.buildVersion=$NODE_VERSION -X main.buildSerial=$BUILD_SERIAL" \
    -o "$PDND_STAGE/$pdnd_name" .)
  [ -s "$PDND_STAGE/$pdnd_name" ] || {
    echo "empty node binary: linux/$node_arch $pdnd_name" >&2
    exit 1
  }
  require_binary_toolchain "$PDND_TOOLCHAIN" "$PDND_STAGE/$pdnd_name"
done
}
write_manifest() {
# VERSION 已限制在 [A-Za-z0-9._-]+，写入 JSON 不需要转义。
{
  printf '{\n'
  printf '  "schema": 1,\n'
  printf '  "version": "%s",\n' "$NODE_VERSION"
  printf '  "serial": %s,\n' "$BUILD_SERIAL"
  printf '  "artifacts": {\n'
  printf '    "linux-amd64": { "file": "pandora-native-linux-amd64", "sha256": "%s" },\n' \
    "$(sha256sum "$PDND_STAGE/pandora-native-linux-amd64" | awk '{print $1}')"
  printf '    "linux-arm64": { "file": "pandora-native-linux-arm64", "sha256": "%s" }\n' \
    "$(sha256sum "$PDND_STAGE/pandora-native-linux-arm64" | awk '{print $1}')"
  printf '  }\n}\n'
} > "$PDND_STAGE/pdnd-manifest.json"
if [ -n "${PDND_SIGNATURE_DIR:-}" ]; then
  if ! cmp -s "$PDND_SIGNATURE_DIR/pdnd-manifest.json" "$PDND_STAGE/pdnd-manifest.json"; then
    echo "pdnd 没能复现构建：这里构建出的 pdnd-manifest.json 与签过名的那份不同（同一提交、同一工具链应逐字节相同）" >&2
    diff -- "$PDND_SIGNATURE_DIR/pdnd-manifest.json" "$PDND_STAGE/pdnd-manifest.json" >&2 || true
    exit 1
  fi
  cp -- "$PDND_SIGNATURE_DIR/pdnd-manifest.json.sig" "$PDND_STAGE/pdnd-manifest.json.sig"
fi
if [ "${PANDORA_PDND_ONLY:-}" = 1 ]; then
  echo "pdnd-dist ready: $PDND_STAGE"
  exit 0
fi
}

case "${2:-}" in
  --assemble) write_manifest ;;
  --compile) ;; # 节点复现由独立的纯 Go 任务并行完成
  '') build_nodes; write_manifest ;;
esac

# DB-IP 钉的月份（deploy/update-geoip.sh 的 DBIP_MONTH）不能早于构建月的上一个月：下载站只留最近两个月，
# 再旧的话这份包新装的机器下不到 DB-IP。换钉见 RUNBOOK 第 20 章。PANDORA_BUILD_MONTH 只给桩测试固定「现在」。
DBIP_MONTH="$(sed -n "s/^DBIP_MONTH='\([0-9]\{4\}-[0-9]\{2\}\)'\$/\1/p" "$ROOT/deploy/update-geoip.sh")"
BUILD_MONTH="${PANDORA_BUILD_MONTH:-$(date -u +%Y-%m)}"
if [[ ! "$DBIP_MONTH" =~ ^[0-9]{4}-[0-9]{2}$ ]] || [[ ! "$BUILD_MONTH" =~ ^[0-9]{4}-[0-9]{2}$ ]]; then
  echo "读不出 deploy/update-geoip.sh 的 DBIP_MONTH（$DBIP_MONTH）或构建月（$BUILD_MONTH）" >&2
  exit 1
fi
OLDEST_DBIP_MONTH="$(date -u -d "$BUILD_MONTH-01 -1 month" +%Y-%m)"
if [[ "$DBIP_MONTH" < "$OLDEST_DBIP_MONTH" ]]; then
  echo "DB-IP 钉的月份 $DBIP_MONTH 早于 $OLDEST_DBIP_MONTH：下载站只留最近两个月，这份包新装的机器下不到。先换钉（RUNBOOK 第 20 章）" >&2
  exit 1
fi

resolve_geoip_source V4
resolve_geoip_source V6
build_panels() {
if [[ ${arches[0]} == amd64 ]]; then
ensure_geoip_cache V4
ensure_geoip_cache V6
fi

# 面板前端经 go:embed 编进 pandora，必须先于 Go 构建同步进 web/{admin,customer}。
command -v npm >/dev/null 2>&1 || {
  echo "missing npm (Node 22.12+): release binaries embed the panel frontend and must not ship its placeholder" >&2
  exit 1
}
# frontend-embed 会覆盖入库的两个占位 index.html；脚本退出时（成功或失败）还原，工作区不留改动。
# 只在这两个文件确实被 $ROOT 所在的仓库跟踪时还原（解包的源码树、或落在别的仓库里时跳过）。
restore_web_placeholders() {
  if git -C "$ROOT" ls-files --error-unmatch web/admin/index.html web/customer/index.html >/dev/null 2>&1; then
    git -C "$ROOT" checkout -- web/admin/index.html web/customer/index.html || true
  fi
}
trap restore_web_placeholders EXIT
PANDORA_RELEASE="$VERSION" make -C "$ROOT" frontend-embed
for app in admin customer; do
  if grep -q 'name="pandora-placeholder"' "$ROOT/web/$app/index.html"; then
    echo "web/$app still holds the placeholder entry after frontend-embed" >&2
    exit 1
  fi
done

# 迁移清单：用本机工具链跑一次 pandora migrate manifest（与二进制里内嵌的 SQL 同源、同一段代码，两架构相同），
# 随包放成 deploy/MIGRATE-MANIFEST。install.sh 核对它与 bin/pandora 的输出一致，再拿来核库里已执行的迁移（RUNBOOK 第 23 章）
if [[ ${arches[0]} == amd64 ]]; then
echo "generating deploy/MIGRATE-MANIFEST"
MIGRATE_MANIFEST="$(cd "$ROOT" && GOTOOLCHAIN="$PANEL_TOOLCHAIN" GOFLAGS='' CGO_ENABLED=0 \
  go run -buildvcs=false -trimpath ./cmd/pandora migrate manifest)"
if [ -z "$MIGRATE_MANIFEST" ] \
  || grep -Evq '^[1-9][0-9]* [0-9]+_[A-Za-z0-9_.-]+\.sql [0-9a-f]{64}$' <<<"$MIGRATE_MANIFEST"; then
  echo "pandora migrate manifest printed no manifest or a malformed one" >&2
  exit 1
fi

fi
for arch in "${arches[@]}"; do
  target="$OUT/pandora-panel_${VERSION}_linux_${arch}"
  rm -rf "$target"
  mkdir -p "$target/bin" "$target/pdnd-dist" "$target/geoip" "$target/deploy/systemd"

  echo "building linux/$arch pandora"
  (cd "$ROOT" && GOTOOLCHAIN="$PANEL_TOOLCHAIN" GOFLAGS='' CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
    go build -buildvcs=false -trimpath -ldflags="$PANEL_LDFLAGS" \
    -o "$target/bin/pandora" ./cmd/pandora)
  require_binary_toolchain "$PANEL_TOOLCHAIN" "$target/bin/pandora"
done
}

if [[ ${2:-} == --assemble ]]; then
  cmp "$PDND_STAGE/pdnd-manifest.json" "${3:?}/pdnd-manifest.json"
  GEOIP_V4_CACHE_FILE="$OUT/v4.xdb"
  GEOIP_V6_CACHE_FILE="$OUT/v6.xdb"
  printf '%s  %s\n' "$GEOIP_V4_SHA256" "$GEOIP_V4_CACHE_FILE" "$GEOIP_V6_SHA256" "$GEOIP_V6_CACHE_FILE" | sha256sum --strict -c -
  for arch in amd64 arm64; do
    target="$OUT/pandora-panel_${VERSION}_linux_${arch}"
    require_binary_toolchain "$PANEL_TOOLCHAIN" "$target/bin/pandora"
    require_binary_toolchain "$PDND_TOOLCHAIN" "$PDND_STAGE/pandora-native-linux-$arch"
    go version -m "$target/bin/pandora" | grep -E "[[:space:]]GOARCH=$arch$"
  done
  MIGRATE_MANIFEST="$(cat "$OUT/MIGRATE-MANIFEST")"
else
  build_panels
  if [[ ${2:-} == --compile ]]; then
    if [[ $3 == amd64 ]]; then
      printf '%s\n' "$MIGRATE_MANIFEST" > "$OUT/MIGRATE-MANIFEST"
      cp "$GEOIP_V4_CACHE_FILE" "$OUT/v4.xdb"
      cp "$GEOIP_V6_CACHE_FILE" "$OUT/v6.xdb"
    fi
    exit 0
  fi
fi

compressors=()
for arch in amd64 arm64; do
  target="$OUT/pandora-panel_${VERSION}_linux_${arch}"
  mkdir -p "$target/pdnd-dist" "$target/geoip" "$target/deploy/systemd"

  cp -- "$PDND_STAGE/pandora-native-linux-amd64" "$PDND_STAGE/pandora-native-linux-arm64" \
    "$PDND_STAGE/pdnd-manifest.json" "$target/pdnd-dist/"
  if [ -f "$PDND_STAGE/pdnd-manifest.json.sig" ]; then
    cp -- "$PDND_STAGE/pdnd-manifest.json.sig" "$target/pdnd-dist/"
  fi

  cp "$GEOIP_V4_CACHE_FILE" "$target/geoip/ip2region_v4.xdb"
  cp "$GEOIP_V6_CACHE_FILE" "$target/geoip/ip2region_v6.xdb"
  chmod 0644 "$target/geoip/ip2region_v4.xdb" "$target/geoip/ip2region_v6.xdb"

  for script in "${release_scripts[@]}"; do
    cp "$ROOT/deploy/$script" "$target/deploy/$script"
  done
  for data in "${release_data[@]}"; do
    cp "$ROOT/deploy/$data" "$target/deploy/$data"
  done
  cp "$NODE_ROUND_SRC_FILE" "$target/deploy/node-round.sh"
  printf '%s\n' "$NODE_ROUND_SRC" >"$target/deploy/node-round.src"
  chmod 0644 "$target/deploy/node-round.src"
  for unit in "${release_units[@]}"; do
    cp "$ROOT/deploy/systemd/$unit" "$target/deploy/systemd/$unit"
  done

  pandora_digest="$(sha256sum "$target/bin/pandora" | awk '{print $1}')"
  amd64_digest="$(sha256sum "$target/pdnd-dist/pandora-native-linux-amd64" | awk '{print $1}')"
  arm64_digest="$(sha256sum "$target/pdnd-dist/pandora-native-linux-arm64" | awk '{print $1}')"
  geoip_digest="$(sha256sum "$target/geoip/ip2region_v4.xdb" | awk '{print $1}')"
  geoip6_digest="$(sha256sum "$target/geoip/ip2region_v6.xdb" | awk '{print $1}')"
  recovery="${PANDORA_ROLLBACK_AMD64:-}"
  [ "$arch" != arm64 ] || recovery="${PANDORA_ROLLBACK_ARM64:-}"
  if [ -n "$recovery" ]; then
    [[ -n "$ROLLBACK_SWAP_FROM" && "$recovery" =~ ^[0-9a-f]{64}$ ]] || exit 1
  fi
  {
    printf 'PANDORA_RECOVERY_SHA256=%s\n' "$recovery"
    printf 'PANDORA_RELEASE_VERSION=%s\n' "$VERSION"
    printf 'PANDORA_NODE_VERSION=%s\n' "$NODE_VERSION"
    printf 'PANDORA_BINARY_SHA256=%s\n' "$pandora_digest"
    printf 'PANDORA_NATIVE_ARTIFACT_AMD64_SHA256=%s\n' "$amd64_digest"
    printf 'PANDORA_NATIVE_ARTIFACT_ARM64_SHA256=%s\n' "$arm64_digest"
    printf 'PANDORA_GEOIP_V4_SHA256=%s\n' "$geoip_digest"
    printf 'PANDORA_GEOIP_V6_SHA256=%s\n' "$geoip6_digest"
    printf 'PANDORA_ROLLBACK_SWAP_FROM=%s\n' "$ROLLBACK_SWAP_FROM"
  } > "$target/deploy/release-artifact.env"
  chmod 0644 "$target/deploy/release-artifact.env"

  {
    printf 'PANDORA_RELEASE_VERSION=%s\n' "$VERSION"
    printf 'PANEL_GO_TOOLCHAIN=%s\n' "$PANEL_TOOLCHAIN"
    printf 'PDND_GO_TOOLCHAIN=%s\n' "$PDND_TOOLCHAIN"
    printf 'GEOIP_V4_URL=%s\n' "$GEOIP_V4_URL"
    printf 'GEOIP_V6_URL=%s\n' "$GEOIP_V6_URL"
  } > "$target/deploy/BUILD-INFO"
  chmod 0644 "$target/deploy/BUILD-INFO"
  printf '%s\n' "$MIGRATE_MANIFEST" > "$target/deploy/MIGRATE-MANIFEST"
  chmod 0644 "$target/deploy/MIGRATE-MANIFEST"

  chmod 0755 "$target/bin/pandora" "$target/pdnd-dist/pandora-native-linux-amd64" "$target/pdnd-dist/pandora-native-linux-arm64"
  chmod 0644 "$target/pdnd-dist/pdnd-manifest.json"
  if [ -f "$target/pdnd-dist/pdnd-manifest.json.sig" ]; then
    chmod 0644 "$target/pdnd-dist/pdnd-manifest.json.sig"
  fi
  chmod 0755 "$target"/deploy/*.sh
  chmod 0755 "$target/geoip"
  chmod 0644 "$target"/deploy/systemd/*

  if find "$target/bin" "$target/pdnd-dist" "$target/geoip" "$target/deploy" ! -type d ! -type f -print -quit | grep -q .; then
    echo "release tree contains a non-regular object" >&2
    exit 1
  fi

  crlf_files="$(
    find "$target/deploy" -type f -print0 | xargs -0 grep -rlU $'\r' 2>/dev/null || true
  )"
  if [ -n "$crlf_files" ]; then
    echo "release tree contains CRLF line endings:" >&2
    printf '  %s\n' $crlf_files >&2
    echo "fix .gitattributes or re-checkout with eol=lf; a CRLF script dies on the target host" >&2
    exit 1
  fi

  (
    cd "$target"
    find bin pdnd-dist geoip deploy -type f -print0 \
      | sort -z \
      | xargs -0 sha256sum > SHA256SUMS
  )
  manifest_digest="$(sha256sum "$target/SHA256SUMS" | awk '{print $1}')"
  archive="$target.tar.gz"
  archive_tar="$target.tar"
  rm -f "$archive" "$archive_tar"
  target_base="$(basename "$target")"

  tar_release_scripts=()
  for script in "${release_scripts[@]}"; do
    tar_release_scripts+=("$target_base/deploy/$script")
  done
  tar_release_scripts+=("$target_base/deploy/node-round.sh")
  tar_release_data=()
  for data in "${release_data[@]}"; do
    tar_release_data+=("$target_base/deploy/$data")
  done
  tar_release_data+=(
    "$target_base/deploy/release-artifact.env"
    "$target_base/deploy/BUILD-INFO"
    "$target_base/deploy/MIGRATE-MANIFEST"
    "$target_base/deploy/node-round.src"
  )
  tar_release_units=()
  for unit in "${release_units[@]}"; do
    tar_release_units+=("$target_base/deploy/systemd/$unit")
  done

  tar -C "$OUT" --owner=0 --group=0 --numeric-owner --no-recursion \
    --mode=0755 -cf "$archive_tar" "$target_base"
  tar -C "$OUT" --owner=0 --group=0 --numeric-owner \
    --mode=0755 -rf "$archive_tar" "$target_base/bin"
  tar -C "$OUT" --owner=0 --group=0 --numeric-owner --no-recursion \
    --mode=0755 -rf "$archive_tar" "$target_base/pdnd-dist"
  tar -C "$OUT" --owner=0 --group=0 --numeric-owner \
    --mode=0755 -rf "$archive_tar" \
    "$target_base/pdnd-dist/pandora-native-linux-amd64" \
    "$target_base/pdnd-dist/pandora-native-linux-arm64"
  tar -C "$OUT" --owner=0 --group=0 --numeric-owner \
    --mode=0644 -rf "$archive_tar" "$target_base/pdnd-dist/pdnd-manifest.json"
  if [ -f "$target/pdnd-dist/pdnd-manifest.json.sig" ]; then
    tar -C "$OUT" --owner=0 --group=0 --numeric-owner \
      --mode=0644 -rf "$archive_tar" "$target_base/pdnd-dist/pdnd-manifest.json.sig"
  fi
  tar -C "$OUT" --owner=0 --group=0 --numeric-owner --no-recursion \
    --mode=0755 -rf "$archive_tar" "$target_base/geoip"
  tar -C "$OUT" --owner=0 --group=0 --numeric-owner \
    --mode=0644 -rf "$archive_tar" "$target_base/geoip/ip2region_v4.xdb" "$target_base/geoip/ip2region_v6.xdb"
  tar -C "$OUT" --owner=0 --group=0 --numeric-owner --no-recursion \
    --mode=0755 -rf "$archive_tar" "$target_base/deploy" "$target_base/deploy/systemd"
  tar -C "$OUT" --owner=0 --group=0 --numeric-owner \
    --mode=0755 -rf "$archive_tar" "${tar_release_scripts[@]}"
  tar -C "$OUT" --owner=0 --group=0 --numeric-owner \
    --mode=0644 -rf "$archive_tar" "${tar_release_data[@]}" "${tar_release_units[@]}" "$target_base/SHA256SUMS"
  (
    gzip -n "$archive_tar"
    cd "$OUT"
    sha256sum "$(basename "$archive")" > "$(basename "$archive").sha256"
    printf '%s  SHA256SUMS\n' "$manifest_digest" \
      > "$(basename "$archive").manifest.sha256"
  ) &
  compressors+=("$!")
done
rc=0
for pid in "${compressors[@]}"; do wait "$pid" || rc=$?; done
if ((rc)); then exit "$rc"; fi

echo "release artifacts written to $OUT"
