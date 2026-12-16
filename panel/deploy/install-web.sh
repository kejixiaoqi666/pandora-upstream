#!/usr/bin/env bash
# 调用方持升级锁，传签名认领中的 ID。绝不执行包中程序，也不读同源摘要附件。
set -euo pipefail
umask 022
export PANDORA_WEB_ROOT=/opt/pandora/web
exec /opt/pandora/bin/pandora web "$@"
