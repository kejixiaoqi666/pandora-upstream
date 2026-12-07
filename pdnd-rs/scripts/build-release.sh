#!/usr/bin/env bash
set -Eeuo pipefail

# Rust 版节点端发布包（对应 Go 版 pdnd/release/build.sh）：只生成，不发布、不上传。
# 用法：bash pdnd-rs/scripts/build-release.sh [输出目录] [版本]
#   - 产物文件名、防御 systemd 模板、manifest.json 的结构与 Go 版一致，在线升级清单里的 file 名可以直接沿用；
#   - 两个架构都是 musl 静态链接（cargo zigbuild），不依赖目标机 glibc；
#   - 版本经 PDND_BUILD_VERSION、serial（提交时间 Unix 秒，同 Go 的 -X main.buildSerial）经 PDND_BUILD_SERIAL 编进二进制；
#   - ARCHES 可覆盖（缺省 "amd64 arm64"），只为工具链不全的机器单独出一个架构。
# 与 Go 版的差别：没有 pandora-h3-probe（Rust 版没有这个探针）；go/go_toolchain 两项换成 rust/rust_target_libc。

RS_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
REPO_DIR="$(cd -- "${RS_DIR}/.." && pwd)"
TEMPLATE_DIR="${REPO_DIR}/pdnd/release"
OUTPUT_DIR="${1:-${RS_DIR}/target/release-dist}"
VERSION="${2:-dev}"
ARCHES="${ARCHES:-amd64 arm64}"

command -v cargo >/dev/null 2>&1 || { echo "cargo is required" >&2; exit 1; }
cargo zigbuild --help >/dev/null 2>&1 || { echo "cargo-zigbuild is required (cargo install cargo-zigbuild，另需 zig)" >&2; exit 1; }
command -v sha256sum >/dev/null 2>&1 || { echo "sha256sum is required" >&2; exit 1; }

mkdir -p "${OUTPUT_DIR}"
OUTPUT_DIR="$(cd -- "${OUTPUT_DIR}" && pwd)"
[[ ! -e "${OUTPUT_DIR}/manifest.json" ]] || { echo "${OUTPUT_DIR} 已有 manifest.json；换一个空目录" >&2; exit 1; }

COMMIT="unknown"
SERIAL="0"
if command -v git >/dev/null 2>&1; then
  COMMIT="$(git -C "${REPO_DIR}" rev-parse --verify HEAD 2>/dev/null || printf '%s' unknown)"
  SERIAL="$(git -C "${REPO_DIR}" log -1 --format=%ct 2>/dev/null || printf '%s' 0)"
fi
# 有未提交改动时 serial 记 0（dev 构建，节点端拒绝在线升级到它），避免同一 serial 对应两份不同的二进制
if [[ "${COMMIT}" != unknown ]] && [[ -n "$(git -C "${REPO_DIR}" status --porcelain -- pdnd-rs pdnd/upgrade/keys 2>/dev/null)" ]]; then
  echo "warning: 工作区有未提交改动，serial 记 0（dev 构建）" >&2
  SERIAL="0"
fi
RUST_VERSION="$(rustc --version)"

target_of() {
  case "$1" in
    amd64) echo x86_64-unknown-linux-musl ;;
    arm64) echo aarch64-unknown-linux-musl ;;
    *) echo "不支持的架构 $1" >&2; return 1 ;;
  esac
}

json_escape() {
  local value="$1"
  value="${value//\\/\\\\}"
  value="${value//\"/\\\"}"
  printf '%s' "${value}"
}

ARTIFACTS=()
for arch in ${ARCHES}; do
  triple="$(target_of "${arch}")"
  name="pandora-native-linux-${arch}"
  echo "building ${triple} -> ${OUTPUT_DIR}/${name}"
  (cd "${RS_DIR}" && PDND_BUILD_VERSION="${VERSION}" PDND_BUILD_SERIAL="${SERIAL}" \
    cargo zigbuild --release --locked -p pdnd --target "${triple}")
  install -m 0755 "${CARGO_TARGET_DIR:-${RS_DIR}/target}/${triple}/release/pdnd-rs" "${OUTPUT_DIR}/${name}"
  ARTIFACTS+=("${name}")
done

# 内核层防御的 systemd 模板：直接取 Go 版发布目录里的同一份（面板安装器与它逐行一致），不另存副本。
DEFENSE_TEMPLATES=(
  pandora-native-defense.path
  pandora-native-defense.timer
  pandora-native-defense.service
)
for name in "${DEFENSE_TEMPLATES[@]}"; do
  [[ -f "${TEMPLATE_DIR}/${name}" ]] || { echo "missing kernel defense template: ${TEMPLATE_DIR}/${name}" >&2; exit 1; }
  install -m 0644 "${TEMPLATE_DIR}/${name}" "${OUTPUT_DIR}/${name}"
done

{
  printf '{\n'
  printf '  "product": "pandora-native",\n'
  printf '  "runtime": "pandora-native",\n'
  printf '  "version": "'; json_escape "${VERSION}"; printf '",\n'
  printf '  "commit": "'; json_escape "${COMMIT}"; printf '",\n'
  printf '  "serial": %s,\n' "${SERIAL}"
  printf '  "rust": "'; json_escape "${RUST_VERSION}"; printf '",\n'
  printf '  "rust_target_libc": "musl",\n'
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
  printf '  ]\n}\n'
} > "${OUTPUT_DIR}/manifest.json"

echo "release manifest: ${OUTPUT_DIR}/manifest.json"
