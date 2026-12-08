#!/usr/bin/env bash
# 部署到 Box 时的构建（amp boxes deploy 在 orb 里跑，Box 是 linux/amd64）：编 watch 到 bin/，
# 再下载钉住版本的官方 mihomo 并核下载包的 SHA-256。--no-mihomo 只编 watch（心跳接收端用）。
# mihomo 版本与摘要和 .github/workflows/subscription-e2e.yml 的 Download official mihomo 一步相同，升级时成对改。
set -euo pipefail
cd "$(dirname "$0")"
MIHOMO_VERSION=v1.19.34
MIHOMO_GZ_SHA256=223fab877e5795ce780ba39902e5f0b1113c1256ae244a7160f1165e017e9ccc

mkdir -p bin
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/watch .
[ "${1:-}" = --no-mihomo ] && exit 0
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/mihomo.gz" \
  "https://github.com/MetaCubeX/mihomo/releases/download/${MIHOMO_VERSION}/mihomo-linux-amd64-${MIHOMO_VERSION}.gz"
echo "${MIHOMO_GZ_SHA256}  $tmp/mihomo.gz" | sha256sum -c -
gunzip -c "$tmp/mihomo.gz" >bin/mihomo
chmod 0755 bin/mihomo
