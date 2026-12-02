#!/usr/bin/env bash
# update-geoip.sh 的桩测试：用本地 file:// 文件冒充 DB-IP 与 ip2region 的下载源，不需要 root、网络、systemd。
# 覆盖：首次安装、重跑跳过、月份回退、替换时旧库留 .prev、坏 gzip / 缺元数据 / 文件头与大小对不上 / 生成时间倒退
# 都保留旧库不动并退非零。
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
TEST_DIR="$(mktemp -d)"
trap 'rm -rf -- "$TEST_DIR"' EXIT
fail() { printf 'update-geoip mock: %s\n' "$*" >&2; exit 1; }

SRC="$TEST_DIR/src"; DEST="$TEST_DIR/geoip"
mkdir -p "$SRC"
le32() { printf "$(printf '\\x%02x\\x%02x\\x%02x\\x%02x' $(($1 & 255)) $((($1 >> 8) & 255)) $((($1 >> 16) & 255)) $((($1 >> 24) & 255)))"; }
# mk_xdb <文件> <总大小> <生成时间> <索引项字节>：16 字节头（4–7 生成时间，12–15 结束指针）加零填充
mk_xdb() {
  { head -c 4 /dev/zero; le32 "$3"; head -c 4 /dev/zero; le32 $(($2 - $4)); } >"$1"
  head -c $(($2 - 16)) /dev/zero >>"$1"
}
mk_mmdb_gz() { # mk_mmdb_gz <文件.gz> <标记文本>
  { head -c 64 /dev/urandom; printf '\xab\xcd\xefMaxMind.com%s' "$2"; } | gzip -c >"$1"
}
run() { # run <月份> → 退出码放 $rc，输出放 $OUT
  rc=0
  OUT="$(PANDORA_GEOIP_DBIP_BASE="file://$SRC" PANDORA_GEOIP_XDB_BASE="file://$SRC" PANDORA_GEOIP_CURL_PROTO='=file' \
    PANDORA_GEOIP_RELAX_MIN=1 PANDORA_GEOIP_MONTH="$1" "$SCRIPT_DIR/update-geoip.sh" "$DEST" "$TEST_DIR/deploy.env" 2>&1)" || rc=$?
}
sum() { sha256sum "$1" | awk '{print $1}'; }

# 1. 首次安装（本月 2026-11）
mk_mmdb_gz "$SRC/dbip-city-lite-2026-11.mmdb.gz" 'DBIP-City-Lite'
mk_mmdb_gz "$SRC/dbip-asn-lite-2026-11.mmdb.gz" 'DBIP-ASN-Lite'
mk_xdb "$SRC/ip2region_v4.xdb" 400 1000 14
mk_xdb "$SRC/ip2region_v6.xdb" 600 1000 38
run 2026-11
[[ $rc -eq 0 ]] || fail "first install exited $rc: $OUT"
for f in dbip-city-lite.mmdb dbip-asn-lite.mmdb ip2region_v4.xdb ip2region_v6.xdb; do
  [[ -s "$DEST/$f" ]] || fail "missing $f after first install"
  mode="$(stat -c '%a' "$DEST/$f" 2>/dev/null || stat -f '%Lp' "$DEST/$f")"
  [[ "$mode" == 644 ]] || fail "$f mode $mode, want 644 (the panel runs as another user)"
done
[[ "$(cat "$DEST/.dbip-city.month")" == 2026-11 ]] || fail 'city month marker'
[[ ! -e "$DEST/dbip-city-lite.mmdb.prev" ]] || fail 'first install must not create .prev'

# 2. 重跑：没有新东西全部跳过，文件不变
before="$(sum "$DEST/dbip-city-lite.mmdb")$(sum "$DEST/ip2region_v4.xdb")"
run 2026-11
[[ $rc -eq 0 ]] || fail "rerun exited $rc: $OUT"
grep -Fq '已是 2026-11，跳过' <<<"$OUT" || fail "rerun did not skip DB-IP: $OUT"
grep -Fq '没有新版本，跳过' <<<"$OUT" || fail "rerun did not skip ip2region: $OUT"
[[ "$before" == "$(sum "$DEST/dbip-city-lite.mmdb")$(sum "$DEST/ip2region_v4.xdb")" ]] || fail 'rerun changed files'

# 3. 月初新月份还没发布：回退到上月，已装就是上月，跳过且成功
run 2026-12
[[ $rc -eq 0 ]] || fail "month fallback exited $rc: $OUT"
[[ "$(cat "$DEST/.dbip-city.month")" == 2026-11 ]] || fail 'fallback changed the marker'

# 4. 新月份发布：替换，旧库留 .prev
old_city="$(sum "$DEST/dbip-city-lite.mmdb")"
mk_mmdb_gz "$SRC/dbip-city-lite-2026-12.mmdb.gz" 'DBIP-City-Lite-v2'
mk_mmdb_gz "$SRC/dbip-asn-lite-2026-12.mmdb.gz" 'DBIP-ASN-Lite-v2'
mk_xdb "$SRC/ip2region_v4.xdb" 420 2000 14
run 2026-12
[[ $rc -eq 0 ]] || fail "update exited $rc: $OUT"
[[ "$(cat "$DEST/.dbip-city.month")" == 2026-12 ]] || fail 'city marker not advanced'
[[ "$(sum "$DEST/dbip-city-lite.mmdb.prev")" == "$old_city" ]] || fail '.prev is not the previous city db'
[[ "$(sum "$DEST/dbip-city-lite.mmdb")" != "$old_city" ]] || fail 'city db not replaced'

# 5. 坏数据都保留旧库、退非零（每个单独坏一个）
keep() { sum "$DEST/dbip-city-lite.mmdb"; sum "$DEST/dbip-asn-lite.mmdb"; sum "$DEST/ip2region_v4.xdb"; sum "$DEST/ip2region_v6.xdb"; }
snap="$(keep)"
bad_case() { # bad_case <名字> <期望出现的失败文本>
  run 2027-01
  [[ $rc -ne 0 ]] || fail "$1: expected non-zero exit"
  grep -Fq "$2" <<<"$OUT" || fail "$1: expected '$2' in: $OUT"
  [[ "$snap" == "$(keep)" ]] || fail "$1: a bad download replaced a good database"
}
# 5a. gzip 被截断
mk_mmdb_gz "$SRC/dbip-city-lite-2027-01.mmdb.gz" 'DBIP-City-Lite'; head -c 30 "$SRC/dbip-city-lite-2027-01.mmdb.gz" >"$SRC/trunc" && mv "$SRC/trunc" "$SRC/dbip-city-lite-2027-01.mmdb.gz"
bad_case 'truncated gzip' 'gzip 不完整'
# 5b. 缺 DBIP 类型
mk_mmdb_gz "$SRC/dbip-city-lite-2027-01.mmdb.gz" 'SomeoneElse'
bad_case 'wrong database type' '数据库类型不是 DBIP'
# 5c. 缺元数据标记
{ head -c 64 /dev/urandom; printf 'DBIP'; } | gzip -c >"$SRC/dbip-city-lite-2027-01.mmdb.gz"
bad_case 'no mmdb metadata' '缺 MMDB 元数据标记'
rm -f "$SRC/dbip-city-lite-2027-01.mmdb.gz" # 之后的用例只坏 xdb，城市库回到「本月没有、上月已装」
# 5d. xdb 头与大小对不上
mk_xdb "$SRC/ip2region_v4.xdb" 420 3000 14; printf 'x' >>"$SRC/ip2region_v4.xdb"
bad_case 'xdb size mismatch' '文件头与大小对不上'
# 5e. xdb 生成时间倒退
mk_xdb "$SRC/ip2region_v4.xdb" 420 1500 14
bad_case 'xdb older than installed' '生成时间早于现有的'

printf 'update-geoip mock: ok\n'
