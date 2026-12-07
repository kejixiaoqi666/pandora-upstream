#!/usr/bin/env bash
# 对比基线提交（默认 v2026.12.15 / 1293572d5）与当前 HEAD 在全格式、全特性矩阵上的渲染输出字节一致性。
set -euo pipefail

BASE_REV="${1:-1293572d5}"
REPO_ROOT="$(git rev-parse --show-toplevel)"
TMP_WT="$(mktemp -d /tmp/pandora-render-base.XXXXXX)"
BASE_OUT="$(mktemp /tmp/pandora-render-base.XXXXXX.tsv)"
HEAD_OUT="$(mktemp /tmp/pandora-render-head.XXXXXX.tsv)"

cleanup() {
  git -C "$REPO_ROOT" worktree remove --force "$TMP_WT" >/dev/null 2>&1 || rm -rf "$TMP_WT"
  rm -f "$BASE_OUT" "$HEAD_OUT"
}
trap cleanup EXIT

git -C "$REPO_ROOT" worktree add --detach "$TMP_WT" "$BASE_REV" >/dev/null 2>&1
mkdir -p "$TMP_WT/panel/tests/agy/renderparity"
cp "$REPO_ROOT/panel/tests/agy/renderparity/main.go" "$TMP_WT/panel/tests/agy/renderparity/main.go"

(cd "$TMP_WT/panel" && go run ./tests/agy/renderparity > "$BASE_OUT")
(cd "$REPO_ROOT/panel" && go run ./tests/agy/renderparity > "$HEAD_OUT")

echo "BASE=$BASE_REV HEAD=$(git -C "$REPO_ROOT" rev-parse --short HEAD) cases=$(wc -l < "$HEAD_OUT" | tr -d ' ')"
diff -u "$BASE_OUT" "$HEAD_OUT"
cat "$HEAD_OUT"
echo "PARITY_OK: 0 byte differences across $(wc -l < "$HEAD_OUT" | tr -d ' ') format/feature matrix cases"
