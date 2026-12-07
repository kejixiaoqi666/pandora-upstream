#!/usr/bin/env bash
set -Eeuo pipefail

# 校验 build-release.sh 产出的发布目录（对应 Go 版 pdnd/release/verify.sh）：核字节与清单，不把「文件存在」当验收。
# 用法：bash pdnd-rs/scripts/verify-release.sh <发布目录> [期望版本]
#   缺省要求 amd64 与 arm64 两个产物都在；ARCHES 可覆盖。

RELEASE_DIR="${1:?usage: verify-release.sh <release-dir> [expected-version]}"
EXPECTED_VERSION="${2:-}"
ARCHES="${ARCHES:-amd64 arm64}"
MANIFEST="${RELEASE_DIR}/manifest.json"

[[ -f "${MANIFEST}" ]] || { echo "missing manifest: ${MANIFEST}" >&2; exit 1; }
command -v sha256sum >/dev/null 2>&1 || { echo "sha256sum is required" >&2; exit 1; }

field() { sed -n "s/^[[:space:]]*\"$1\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" "${MANIFEST}"; }
version="$(field version)"
[[ -n "${version}" ]] || { echo "manifest version missing" >&2; exit 1; }
[[ "$(field runtime)" == "pandora-native" ]] || { echo "manifest runtime must be pandora-native" >&2; exit 1; }
[[ "$(field rust_target_libc)" == "musl" ]] || { echo "manifest rust_target_libc must be musl" >&2; exit 1; }
[[ "$(field rust)" == rustc\ * ]] || { echo "manifest rust missing" >&2; exit 1; }
if [[ -n "${EXPECTED_VERSION}" && "${version}" != "${EXPECTED_VERSION}" ]]; then
  echo "version mismatch: manifest=${version} expected=${EXPECTED_VERSION}" >&2
  exit 1
fi

for arch in ${ARCHES}; do
  name="pandora-native-linux-${arch}"
  path="${RELEASE_DIR}/${name}"
  if [[ "${OSTYPE:-}" == linux* ]]; then
    [[ -x "${path}" ]] || { echo "missing or non-executable artifact: ${path}" >&2; exit 1; }
  else
    [[ -f "${path}" ]] || { echo "missing artifact: ${path}" >&2; exit 1; }
  fi
  expected="$(awk -v name="${name}" 'index($0, "\"name\":\"" name "\"") { split($0, parts, "\"sha256\":\""); split(parts[2], hash, "\""); print hash[1]; exit }' "${MANIFEST}")"
  [[ "${#expected}" -eq 64 ]] || { echo "manifest hash missing for ${name}" >&2; exit 1; }
  actual="$(sha256sum "${path}" | awk '{print $1}')"
  [[ "${actual}" == "${expected}" ]] || { echo "hash mismatch for ${name}" >&2; exit 1; }
  if command -v file >/dev/null 2>&1; then
    description="$(file -b "${path}")"
    case "${arch}" in
      amd64) [[ "${description}" == *"x86-64"* ]] || { echo "architecture mismatch for ${name}: ${description}" >&2; exit 1; } ;;
      arm64) [[ "${description}" == *"aarch64"* || "${description}" == *"ARM64"* ]] || { echo "architecture mismatch for ${name}: ${description}" >&2; exit 1; } ;;
    esac
    [[ "${description}" == *"static"* ]] || { echo "${name} is not statically linked: ${description}" >&2; exit 1; }
  fi
  echo "verified ${name} ${actual}"
done

for name in pandora-native-defense.path pandora-native-defense.timer pandora-native-defense.service; do
  path="${RELEASE_DIR}/${name}"
  [[ -f "${path}" ]] || { echo "missing template: ${path}" >&2; exit 1; }
  expected="$(awk -v name="${name}" 'index($0, "\"" name "\"") { split($0, parts, ": \""); split(parts[2], hash, "\""); print hash[1]; exit }' "${MANIFEST}")"
  [[ "${#expected}" -eq 64 ]] || { echo "manifest hash missing for ${name}" >&2; exit 1; }
  actual="$(sha256sum "${path}" | awk '{print $1}')"
  [[ "${actual}" == "${expected}" ]] || { echo "hash mismatch for ${name}" >&2; exit 1; }
  echo "verified ${name} ${actual}"
done

echo "release verified: version=${version}"
