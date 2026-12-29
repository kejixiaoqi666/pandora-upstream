#!/usr/bin/env bash
set -Eeuo pipefail

# Verify a release directory produced by build.sh. This checks the artifact
# bytes and manifest metadata; it never treats file existence as acceptance.

RELEASE_DIR="${1:?usage: verify.sh <release-dir> [expected-version]}"
EXPECTED_VERSION="${2:-}"
MANIFEST="${RELEASE_DIR}/manifest.json"

[[ -f "${MANIFEST}" ]] || { echo "missing manifest: ${MANIFEST}" >&2; exit 1; }
command -v sha256sum >/dev/null 2>&1 || { echo "sha256sum is required" >&2; exit 1; }

version="$(sed -n 's/^[[:space:]]*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${MANIFEST}")"
[[ -n "${version}" ]] || { echo "manifest version missing" >&2; exit 1; }
runtime="$(sed -n 's/^[[:space:]]*"runtime"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${MANIFEST}")"
[[ "${runtime}" == "pandora-native" ]] || { echo "manifest runtime must be pandora-native" >&2; exit 1; }
# 构建用的 Go 工具链：manifest 里的 go_toolchain 必须与 "go version" 记的一致，
# 并等于本仓库 pdnd/go.mod 的 go 指令（找得到 go.mod 时）。本脚本没有 go.mod 可对照时只做前一项。
go_toolchain="$(sed -n 's/^[[:space:]]*"go_toolchain"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${MANIFEST}")"
go_version="$(sed -n 's/^[[:space:]]*"go"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${MANIFEST}")"
[[ -n "${go_toolchain}" ]] || { echo "manifest go_toolchain missing" >&2; exit 1; }
[[ "${go_version}" == "go version ${go_toolchain} "* ]] || { echo "manifest go (${go_version}) does not match go_toolchain (${go_toolchain})" >&2; exit 1; }
GO_MOD="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)/go.mod"
if [[ -f "${GO_MOD}" ]]; then
  # awk 直接读文件：经 tr 管道喂给会提前 exit 的 awk，pipefail 下 tr 吃 SIGPIPE，脚本以 141 静默退出（build.sh 同理）。
  want="go$(awk '{ sub(/\r$/, "") } /^go[[:space:]]+[0-9]/ { print $2; exit }' "${GO_MOD}")"
  [[ "${go_toolchain}" == "${want}" ]] || { echo "go toolchain mismatch: manifest=${go_toolchain} go.mod=${want}" >&2; exit 1; }
fi
if [[ -n "${EXPECTED_VERSION}" && "${version}" != "${EXPECTED_VERSION}" ]]; then
  echo "version mismatch: manifest=${version} expected=${EXPECTED_VERSION}" >&2
  exit 1
fi

NAMES=(
  pandora-native-linux-amd64
  pandora-native-linux-arm64
  pandora-h3-probe-linux-amd64
  pandora-h3-probe-linux-arm64
)
for name in "${NAMES[@]}"; do
  path="${RELEASE_DIR}/${name}"
  if [[ "${OSTYPE:-}" == linux* ]]; then
    [[ -x "${path}" ]] || { echo "missing or non-executable artifact: ${path}" >&2; exit 1; }
  else
    # Windows filesystems do not preserve Unix executable bits; Linux CI
    # performs the executable-mode gate above.
    [[ -f "${path}" ]] || { echo "missing artifact: ${path}" >&2; exit 1; }
  fi
  expected="$(awk -v name="${name}" 'index($0, "\"name\":\"" name "\"") { split($0, parts, "\"sha256\":\""); split(parts[2], hash, "\""); print hash[1]; exit }' "${MANIFEST}")"
  [[ "${#expected}" -eq 64 ]] || { echo "manifest hash missing for ${name}" >&2; exit 1; }
  actual="$(sha256sum "${path}" | awk '{print $1}')"
  [[ "${actual}" == "${expected}" ]] || { echo "hash mismatch for ${name}" >&2; exit 1; }
  if command -v file >/dev/null 2>&1 && [[ "${name}" == pandora-native-linux-* ]]; then
    description="$(file -b "${path}")"
    case "${name}" in
      *-amd64) [[ "${description}" == *"x86-64"* ]] || { echo "architecture mismatch for ${name}: ${description}" >&2; exit 1; } ;;
      *-arm64) [[ "${description}" == *"aarch64"* || "${description}" == *"ARM64"* ]] || { echo "architecture mismatch for ${name}: ${description}" >&2; exit 1; } ;;
    esac
  fi
  echo "verified ${name} ${actual}"
done

# 内核层防御的 systemd 模板：manifest 的 templates 里要么三个都列、都校验，要么一个都不列（旧版本的发布包没有这一段）。
# 列了一部分就是残缺的发布包。
TEMPLATES=(
  pandora-native-defense.path
  pandora-native-defense.timer
  pandora-native-defense.service
)
templates_listed=0
for name in "${TEMPLATES[@]}"; do
  if grep -q "^[[:space:]]*\"${name}\"[[:space:]]*:" "${MANIFEST}"; then
    templates_listed=$((templates_listed + 1))
  fi
done
case "${templates_listed}" in
  0) echo "note: manifest lists no kernel defense templates (older release)" ;;
  3)
    for name in "${TEMPLATES[@]}"; do
      path="${RELEASE_DIR}/${name}"
      [[ -f "${path}" ]] || { echo "missing template: ${path}" >&2; exit 1; }
      expected="$(awk -v name="${name}" 'index($0, "\"" name "\"") { split($0, parts, ": \""); split(parts[2], hash, "\""); print hash[1]; exit }' "${MANIFEST}")"
      [[ "${#expected}" -eq 64 ]] || { echo "manifest hash missing for ${name}" >&2; exit 1; }
      actual="$(sha256sum "${path}" | awk '{print $1}')"
      [[ "${actual}" == "${expected}" ]] || { echo "hash mismatch for ${name}" >&2; exit 1; }
      echo "verified ${name} ${actual}"
    done
    ;;
  *) echo "manifest lists only part of the kernel defense templates; all three must be listed and verify" >&2; exit 1 ;;
esac

# 可选伴生 V6 rn_server_bin 工件：要么两架构都列、都存在且摘要与架构一致，要么都没列（Go-only 发布）。
V6_NAMES=(
  rn-server-linux-amd64
  rn-server-linux-arm64
)
v6_listed=0
for name in "${V6_NAMES[@]}"; do
  if grep -q "\"name\":\"${name}\"" "${MANIFEST}"; then
    v6_listed=$((v6_listed + 1))
  fi
done
case "${v6_listed}" in
  0) echo "note: manifest lists no v6_core companion binaries (Go-only release)" ;;
  2)
    for name in "${V6_NAMES[@]}"; do
      path="${RELEASE_DIR}/${name}"
      if [[ "${OSTYPE:-}" == linux* ]]; then
        [[ -x "${path}" ]] || { echo "missing or non-executable v6_core artifact: ${path}" >&2; exit 1; }
      else
        [[ -f "${path}" ]] || { echo "missing v6_core artifact: ${path}" >&2; exit 1; }
      fi
      expected="$(awk -v name="${name}" 'index($0, "\"name\":\"" name "\"") { split($0, parts, "\"sha256\":\""); split(parts[2], hash, "\""); print hash[1]; exit }' "${MANIFEST}")"
      [[ "${#expected}" -eq 64 ]] || { echo "manifest hash missing for ${name}" >&2; exit 1; }
      actual="$(sha256sum "${path}" | awk '{print $1}')"
      [[ "${actual}" == "${expected}" ]] || { echo "hash mismatch for ${name}" >&2; exit 1; }
      if command -v file >/dev/null 2>&1; then
        description="$(file -b "${path}")"
        case "${name}" in
          *-amd64) [[ "${description}" == *"x86-64"* ]] || { echo "architecture mismatch for ${name}: ${description}" >&2; exit 1; } ;;
          *-arm64) [[ "${description}" == *"aarch64"* || "${description}" == *"ARM64"* ]] || { echo "architecture mismatch for ${name}: ${description}" >&2; exit 1; } ;;
        esac
      fi
      echo "verified ${name} ${actual}"
    done
    ;;
  *) echo "manifest lists only part of v6_core artifacts; both amd64 and arm64 must be listed and verify" >&2; exit 1 ;;
esac

echo "release verified: version=${version}"
