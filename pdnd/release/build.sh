#!/usr/bin/env bash
set -Eeuo pipefail

# Reproducible, CGO-free Linux release builder for Pandora NativeCore.
# Run from any directory: ./release/build.sh [output-dir] [version].

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
OUTPUT_DIR="${1:-${ROOT_DIR}/release/dist}"
VERSION="${2:-dev}"
bash "${ROOT_DIR}/release/check_native_stdout.sh"
mkdir -p "${OUTPUT_DIR}"
# Resolve relative staging paths before the per-architecture build changes
# directory into ROOT_DIR; otherwise the output would be looked up under
# pdnd/ rather than at the caller's requested location.
OUTPUT_DIR="$(cd -- "${OUTPUT_DIR}" && pwd)"

if ! command -v go >/dev/null 2>&1; then
  echo "go is required" >&2
  exit 1
fi

# Go 工具链固定为 go.mod 的 go 指令（x.y.z），不写死版本号、不信构建机上恰好装着哪一版：
# 本机 Go 比它新时 go 命令会直接用本机版本编，发布物里的标准库就取决于谁来打包。
# 下面所有 go 调用（含 go list / go run 自检）继承这个 GOTOOLCHAIN，覆盖环境里已有的值（包括 local）。
# awk 直接读文件：经管道喂给会提前 exit 的 awk，在 pipefail 下 go.mod 大到管道写不完时 tr 吃 SIGPIPE，脚本以 141 退出。
GO_DIRECTIVE="$(awk '{ sub(/\r$/, "") } /^go[[:space:]]+[0-9]/ { print $2; exit }' "${ROOT_DIR}/go.mod")"
if [[ ! "${GO_DIRECTIVE}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "go.mod: the go directive must be a full x.y.z version to pin the toolchain, got '${GO_DIRECTIVE:-none}'" >&2
  exit 1
fi
GO_TOOLCHAIN="go${GO_DIRECTIVE}"
export GOTOOLCHAIN="${GO_TOOLCHAIN}"
RESOLVED_TOOLCHAIN="$(cd "${ROOT_DIR}" && go env GOVERSION 2>/dev/null)" || RESOLVED_TOOLCHAIN=""
if [[ "${RESOLVED_TOOLCHAIN}" != "${GO_TOOLCHAIN}" ]]; then
  echo "Go toolchain mismatch: go.mod requires ${GO_TOOLCHAIN} but the go command resolved '${RESOLVED_TOOLCHAIN:-nothing}'" >&2
  echo "  (GOTOOLCHAIN=${GO_TOOLCHAIN} must be installed or downloadable on this build host)" >&2
  exit 1
fi
# 产出后读二进制里记的构建版本（GOTOOLCHAIN=local 只读文件，不触发下载），对不上就停
require_binary_toolchain() {
  local out built
  out="$(GOTOOLCHAIN=local go version "$1" 2>/dev/null)" || out=""
  built="${out##*: }"
  if [[ "${built}" != "${GO_TOOLCHAIN}" ]]; then
    echo "binary $(basename "$1") was built with '${built:-unknown}', expected ${GO_TOOLCHAIN}" >&2
    exit 1
  fi
}

# 发布物不许链 sing-box（Go 1.27 下它用 go:linkname 取 x/net 的私有符号，链接失败；CI 同口径查全部测试）。
DEFAULT_DEPS="$(cd "${ROOT_DIR}" && go list -mod=readonly -deps .)"
if grep -q 'github.com/sagernet/sing-box' <<<"${DEFAULT_DEPS}"; then
  echo "release unexpectedly depends on github.com/sagernet/sing-box" >&2
  exit 1
fi
# Exercise the host build's registry self-check before producing either
# cross-compiled artifact. This catches capability/adapter drift even when the
# target binary cannot run on the current build host.
# 这里要 cd：脚本声称「从任何目录跑都行」，而这一行是唯一一个漏了 cd 的
# go 调用——同文件里 go list、go build 全都包在 (cd "${ROOT_DIR}" && ...)
# 里。从仓库根目录跑时它会报 "cannot find main module"，因为 go.mod 在
# pdnd/ 下面。本地一直是在 pdnd/ 里跑的，所以没露出来，直到进了 CI。
(cd "${ROOT_DIR}" && go run -mod=readonly . --self-check >/dev/null)

GO_VERSION="$(go version)"
COMMIT="unknown"
if command -v git >/dev/null 2>&1; then
  COMMIT="$(git -C "${ROOT_DIR}/.." rev-parse --verify HEAD 2>/dev/null || printf '%s' unknown)"
fi

json_escape() {
  local value="$1"
  value="${value//\\/\\\\}"
  value="${value//\"/\\\"}"
  printf '%s' "${value}"
}

for arch in amd64 arm64; do
  target="${OUTPUT_DIR}/pandora-native-linux-${arch}"
  echo "building linux/${arch} -> ${target}"
  (cd "${ROOT_DIR}" && CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" \
    go build -mod=readonly -trimpath -ldflags "-s -w -X main.buildVersion=${VERSION}" \
    -o "${target}" .)
  chmod 0755 "${target}"
  require_binary_toolchain "${target}"
done

for arch in amd64 arm64; do
  target="${OUTPUT_DIR}/pandora-h3-probe-linux-${arch}"
  echo "building REALITY H3 probe linux/${arch} -> ${target}"
  (cd "${ROOT_DIR}" && CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" \
    go build -mod=readonly -trimpath -ldflags "-s -w" \
    -o "${target}" ./cmd/pandora-h3-probe)
  chmod 0755 "${target}"
  require_binary_toolchain "${target}"
done

ARTIFACTS=(
  pandora-native-linux-amd64
  pandora-native-linux-arm64
  pandora-h3-probe-linux-amd64
  pandora-h3-probe-linux-arm64
)

# 可选伴生 V6 rn_server_bin 工件：仅当显式设置 V6_CORE_DIR 时纳入发布目录与 manifest.json；
# 未设置时产出与现行 Go-only 发布逐字节一致。
# 缺省 ABI 标识必须与 pdnd/v6core/types.go 中的 ExpectedManifestABIVersion 保持一致
# （manifest "v6-abi-1" <-> 二进制 --abi-version "0x00010000"），由 abi_test.go 双向校验。
V6_CORE_DIR="${V6_CORE_DIR:-}"
V6_ABI_VERSION="${V6_ABI_VERSION:-v6-abi-1}"
V6_ARTIFACTS=()
if [[ -n "${V6_CORE_DIR}" ]]; then
  if [[ ! "${V6_ABI_VERSION}" =~ ^[A-Za-z0-9._+-]{1,64}$ ]]; then
    echo "invalid V6_ABI_VERSION: ${V6_ABI_VERSION}" >&2
    exit 1
  fi
  case "${V6_ABI_VERSION}" in
    v6-abi-1) ;;
    *)
      echo "unsupported V6_ABI_VERSION: ${V6_ABI_VERSION} (expected: v6-abi-1)" >&2
      exit 1
      ;;
  esac
  for arch in amd64 arm64; do
    v6_name="rn-server-linux-${arch}"
    v6_src="${V6_CORE_DIR}/${v6_name}"
    [[ -f "${v6_src}" && ! -L "${v6_src}" ]] || { echo "missing v6 core artifact: ${v6_src}" >&2; exit 1; }
    if [[ "${OSTYPE:-}" == linux* ]]; then
      [[ -x "${v6_src}" ]] || { echo "non-executable v6 core artifact: ${v6_src}" >&2; exit 1; }
    fi
    install -m 0755 "${v6_src}" "${OUTPUT_DIR}/${v6_name}"
    V6_ARTIFACTS+=("${v6_name}")
  done
fi

# 内核层防御的 systemd 模板（面板安装器里的 heredoc 与它们逐行一致，面板测试钉住）：随发布包一起出，manifest 记哈希，
# verify.sh 校验。助手本身就是 pandora-native 的 defense-apply 子命令，哈希已含在上面的制品里。
DEFENSE_TEMPLATES=(
  pandora-native-defense.path
  pandora-native-defense.timer
  pandora-native-defense.service
)
for name in "${DEFENSE_TEMPLATES[@]}"; do
  [[ -f "${ROOT_DIR}/release/${name}" ]] || { echo "missing kernel defense template: ${ROOT_DIR}/release/${name}" >&2; exit 1; }
  install -m 0644 "${ROOT_DIR}/release/${name}" "${OUTPUT_DIR}/${name}"
done

{
  printf '{\n'
  printf '  "product": "pandora-native",\n'
  printf '  "runtime": "pandora-native",\n'
  printf '  "version": "'; json_escape "${VERSION}"; printf '",\n'
  printf '  "commit": "'; json_escape "${COMMIT}"; printf '",\n'
  printf '  "go": "'; json_escape "${GO_VERSION}"; printf '",\n'
  printf '  "go_toolchain": "'; json_escape "${GO_TOOLCHAIN}"; printf '",\n'
  printf '  "cgo": false,\n'
  printf '  "templates": {\n'
  last=$(( ${#DEFENSE_TEMPLATES[@]} - 1 ))
  for i in "${!DEFENSE_TEMPLATES[@]}"; do
    name="${DEFENSE_TEMPLATES[$i]}"
    sep=","
    [[ "${i}" -eq "${last}" ]] && sep=""
    printf '    "%s": "%s"%s\n' "${name}" "$(sha256sum "${OUTPUT_DIR}/${name}" | awk '{print $1}')" "${sep}"
  done
  printf '  },\n'
  printf '  "artifacts": [\n'
  last=$(( ${#ARTIFACTS[@]} - 1 ))
  for i in "${!ARTIFACTS[@]}"; do
    name="${ARTIFACTS[$i]}"
    sep=","
    [[ "${i}" -eq "${last}" ]] && sep=""
    printf '    {"name":"%s","sha256":"%s"}%s\n' "${name}" "$(sha256sum "${OUTPUT_DIR}/${name}" | awk '{print $1}')" "${sep}"
  done
  if [[ "${#V6_ARTIFACTS[@]}" -gt 0 ]]; then
    printf '  ],\n'
    printf '  "v6_core": {\n'
    printf '    "abi_version": "'; json_escape "${V6_ABI_VERSION}"; printf '",\n'
    printf '    "artifacts": [\n'
    last_v6=$(( ${#V6_ARTIFACTS[@]} - 1 ))
    for i in "${!V6_ARTIFACTS[@]}"; do
      name="${V6_ARTIFACTS[$i]}"
      sep=","
      [[ "${i}" -eq "${last_v6}" ]] && sep=""
      printf '      {"name":"%s","sha256":"%s"}%s\n' "${name}" "$(sha256sum "${OUTPUT_DIR}/${name}" | awk '{print $1}')" "${sep}"
    done
    printf '    ]\n  }\n}\n'
  else
    printf '  ]\n}\n'
  fi
} > "${OUTPUT_DIR}/manifest.json"

# 可选产出面向节点在线升级（pdnd/upgrade + signmanifest）的 schema:1 pdnd-manifest.json（仅当显式给 PDND_SERIAL 时写出）。
if [[ -n "${PDND_SERIAL:-}" ]]; then
  if [[ ! "${PDND_SERIAL}" =~ ^[1-9][0-9]*$ ]]; then
    echo "PDND_SERIAL must be a positive integer, got '${PDND_SERIAL}'" >&2
    exit 1
  fi
  amd64_sha="$(sha256sum "${OUTPUT_DIR}/pandora-native-linux-amd64" | awk '{print $1}')"
  arm64_sha="$(sha256sum "${OUTPUT_DIR}/pandora-native-linux-arm64" | awk '{print $1}')"
  {
    printf '{\n'
    printf '  "schema": 1,\n'
    printf '  "version": "'; json_escape "${VERSION}"; printf '",\n'
    printf '  "serial": %s,\n' "${PDND_SERIAL}"
    printf '  "artifacts": {\n'
    if [[ "${#V6_ARTIFACTS[@]}" -gt 0 ]]; then
      v6_amd64_sha="$(sha256sum "${OUTPUT_DIR}/rn-server-linux-amd64" | awk '{print $1}')"
      v6_arm64_sha="$(sha256sum "${OUTPUT_DIR}/rn-server-linux-arm64" | awk '{print $1}')"
      printf '    "linux-amd64": {"file": "pandora-native-linux-amd64", "sha256": "%s", "v6_core": {"file": "rn-server-linux-amd64", "sha256": "%s", "abi_version": "' "${amd64_sha}" "${v6_amd64_sha}"; json_escape "${V6_ABI_VERSION}"; printf '"}},\n'
      printf '    "linux-arm64": {"file": "pandora-native-linux-arm64", "sha256": "%s", "v6_core": {"file": "rn-server-linux-arm64", "sha256": "%s", "abi_version": "' "${arm64_sha}" "${v6_arm64_sha}"; json_escape "${V6_ABI_VERSION}"; printf '"}}\n'
    else
      printf '    "linux-amd64": {"file": "pandora-native-linux-amd64", "sha256": "%s"},\n' "${amd64_sha}"
      printf '    "linux-arm64": {"file": "pandora-native-linux-arm64", "sha256": "%s"}\n' "${arm64_sha}"
    fi
    printf '  }\n}\n'
  } > "${OUTPUT_DIR}/pdnd-manifest.json"
  echo "pdnd upgrade manifest: ${OUTPUT_DIR}/pdnd-manifest.json"
fi

echo "release manifest: ${OUTPUT_DIR}/manifest.json"
