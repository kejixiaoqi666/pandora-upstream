#!/usr/bin/env bash
# check_size_budget.sh 的自测：假文件在预算内通过、超预算失败、缺二进制失败。
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
printf 'MAX_BYTES=100\n' >"$tmp/budget.env"
mk() { head -c "$2" /dev/zero >"$tmp/dir/$1"; }
mkdir "$tmp/dir"

mk pandora-native-linux-amd64 100
if ! bash "$here/check_size_budget.sh" "$tmp/dir" "$tmp/budget.env" >/dev/null; then echo "at budget should pass" >&2; exit 1; fi

mk pandora-native-linux-amd64 101
if bash "$here/check_size_budget.sh" "$tmp/dir" "$tmp/budget.env" >/dev/null 2>&1; then echo "over budget should fail" >&2; exit 1; fi

rm "$tmp/dir/pandora-native-linux-amd64"
if bash "$here/check_size_budget.sh" "$tmp/dir" "$tmp/budget.env" >/dev/null 2>&1; then echo "missing binary should fail" >&2; exit 1; fi
echo "check_size_budget_test.sh: ok"
