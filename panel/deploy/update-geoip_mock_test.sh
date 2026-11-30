#!/usr/bin/env bash
# update-geoip.sh 的桩测试：用本地 file:// 文件冒充 DB-IP 的下载源、按测试算的摘要覆盖钉的值，不需要 root、网络、systemd。
# 覆盖：首次安装（0644、记号是钉的摘要、不建 .prev）；重跑不联网就跳过；换钉后替换且旧库留 .prev；
# 摘要不符不装、保留旧库、退非零并推告警；下载失败保留旧库、退非零但不告警；地址与摘要只给一个直接拒绝；
# 脚本里钉的摘要格式正确、不再碰 ip2region。
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$SCRIPT_DIR/update-geoip.sh"
TEST_DIR="$(mktemp -d)"
trap 'rm -rf -- "$TEST_DIR"' EXIT
fail() { printf 'update-geoip mock: %s\n' "$*" >&2; exit 1; }

SRC="$TEST_DIR/src"; DEST="$TEST_DIR/geoip"; BIN="$TEST_DIR/bin"
mkdir -p "$SRC" "$BIN"
# 告警走 curl -K -：包一层假 curl，只记下发往 Telegram 的请求，其余（file:// 下载）交给真 curl
REAL_CURL="$(command -v curl)"
cat >"$BIN/curl" <<EOF
#!/usr/bin/env bash
for a in "\$@"; do
  if [ "\$a" = -K ]; then cat >>"$TEST_DIR/alerts.log"; printf '%s\n' "\$*" >>"$TEST_DIR/alerts.log"; exit 0; fi
done
exec "$REAL_CURL" "\$@"
EOF
chmod 0755 "$BIN/curl"
printf 'PANDORA_ALERT_TG_TOKEN=123456:tg-token-fixture\nPANDORA_ALERT_TG_CHAT=42\n' >"$TEST_DIR/deploy.env"

mk_gz() { { head -c 64 /dev/urandom; printf '\xab\xcd\xefMaxMind.com%s' "$2"; } | gzip -c >"$1"; }
sum() { sha256sum "$1" | awk '{print $1}'; }
CITY_SHA=""; ASN_SHA=""
pin() { # pin <标记>：造一对新库作为「钉住的版本」
  mk_gz "$SRC/city.mmdb.gz" "City-$1"; mk_gz "$SRC/asn.mmdb.gz" "ASN-$1"
  CITY_SHA="$(sum "$SRC/city.mmdb.gz")"; ASN_SHA="$(sum "$SRC/asn.mmdb.gz")"
}
run() { # 退出码放 $rc，输出放 $OUT；额外的 KEY=VALUE 参数覆盖环境
  rc=0
  OUT="$(env PATH="$BIN:$PATH" PANDORA_GEOIP_CURL_PROTO='=file' \
    PANDORA_GEOIP_DBIP_CITY_URL="file://$SRC/city.mmdb.gz" PANDORA_GEOIP_DBIP_CITY_SHA256="$CITY_SHA" \
    PANDORA_GEOIP_DBIP_ASN_URL="file://$SRC/asn.mmdb.gz" PANDORA_GEOIP_DBIP_ASN_SHA256="$ASN_SHA" \
    "$@" "$SCRIPT" "$DEST" "$TEST_DIR/deploy.env" 2>&1)" || rc=$?
}
db_has() { gzip -dc "$SRC/$1.mmdb.gz" | cmp -s - "$DEST/dbip-$1-lite.mmdb"; }

# 0. 仓库里的脚本可执行（单元直接 ExecStart 它；发布包与安装器另按 0755 装），钉的值格式对、不再下 ip2region
[[ -x "$SCRIPT" ]] || fail 'update-geoip.sh is not executable in the repository'
grep -Eq "^DBIP_MONTH='[0-9]{4}-(0[1-9]|1[0-2])'$" "$SCRIPT" || fail 'DBIP_MONTH pin missing'
for v in DBIP_CITY_SHA256 DBIP_ASN_SHA256; do
  grep -Eq "^$v='[0-9a-f]{64}'$" "$SCRIPT" || fail "$v pin missing"
done
! grep -Eq 'ip2region/(master|main)|PANDORA_GEOIP_XDB' "$SCRIPT" || fail 'ip2region must come with the release, not from a moving branch'

# 1. 首次安装
pin v1
run
[[ $rc -eq 0 ]] || fail "first install exited $rc: $OUT"
for k in city asn; do
  db_has "$k" || fail "$k db is not the pinned file"
  [[ "$(stat -c '%a' "$DEST/dbip-$k-lite.mmdb")" == 644 ]] || fail "$k mode (the panel runs as another user)"
  [[ ! -e "$DEST/dbip-$k-lite.mmdb.prev" ]] || fail "first install must not create $k .prev"
done
[[ "$(cat "$DEST/.dbip-city.sha256")" == "$CITY_SHA" ]] || fail 'city marker is not the pinned digest'
[[ ! -s "$TEST_DIR/alerts.log" ]] || fail 'first install must not alert'

# 2. 重跑：已是钉住的版本，不联网就跳过（源文件删掉也照样成功），文件不变
mv "$SRC/city.mmdb.gz" "$SRC/city.keep"; mv "$SRC/asn.mmdb.gz" "$SRC/asn.keep"
before="$(sum "$DEST/dbip-city-lite.mmdb")"
run
[[ $rc -eq 0 ]] || fail "rerun exited $rc: $OUT"
[[ "$(grep -c '已是钉住的版本，跳过' <<<"$OUT")" == 2 ]] || fail "rerun did not skip both: $OUT"
[[ "$before" == "$(sum "$DEST/dbip-city-lite.mmdb")" ]] || fail 'rerun changed the city db'
mv "$SRC/city.keep" "$SRC/city.mmdb.gz"; mv "$SRC/asn.keep" "$SRC/asn.mmdb.gz"

# 2b. 旧版（按月份追最新）留下的库与 .month 记号：不认，换成钉住的版本，记号删掉
printf '2026-10\n' >"$DEST/.dbip-asn.month"; rm -f "$DEST/.dbip-asn.sha256"
run
[[ $rc -eq 0 ]] || fail "legacy marker exited $rc: $OUT"
[[ ! -e "$DEST/.dbip-asn.month" && "$(cat "$DEST/.dbip-asn.sha256")" == "$ASN_SHA" ]] || fail 'legacy month marker not replaced'

# 3. 换钉：替换，旧库留 .prev
old_city="$(sum "$DEST/dbip-city-lite.mmdb")"
pin v2
run
[[ $rc -eq 0 ]] || fail "repin exited $rc: $OUT"
db_has city && db_has asn || fail 'repin did not install the new pinned files'
[[ "$(sum "$DEST/dbip-city-lite.mmdb.prev")" == "$old_city" ]] || fail '.prev is not the previous city db'

# 4. 下载到的文件与钉的摘要不符：不装、旧库不动、退非零、推告警（不带令牌明文进命令行）
keep() { sum "$DEST/dbip-city-lite.mmdb"; sum "$DEST/dbip-asn-lite.mmdb"; cat "$DEST/.dbip-city.sha256"; }
snap="$(keep)"
want_city="$CITY_SHA"
mk_gz "$SRC/city.mmdb.gz" 'City-tampered'
CITY_SHA="$(printf '%064d' 0 | tr 0 a)"
run
[[ $rc -ne 0 ]] || fail 'mismatch must exit non-zero'
grep -Fq "SHA-256 是 $(sum "$SRC/city.mmdb.gz")" <<<"$OUT" || fail "mismatch message: $OUT"
[[ "$snap" == "$(keep)" ]] || fail 'a mismatching download replaced the database'
grep -Fq '已是钉住的版本，跳过' <<<"$OUT" || fail 'asn should still be skipped'
grep -Fq 'bot123456:tg-token-fixture/sendMessage' "$TEST_DIR/alerts.log" || fail 'mismatch did not alert'
! grep -F -- '-K -' "$TEST_DIR/alerts.log" | grep -Fq 'tg-token-fixture' || fail 'token leaked into curl arguments'
CITY_SHA="$want_city"

# 5. 下载失败（网络或已下架）：旧库不动、退非零、不告警
keep_city() { sum "$DEST/dbip-city-lite.mmdb"; cat "$DEST/.dbip-city.sha256"; }
snap="$(keep_city)"
pin v3
rm -f "$SRC/city.mmdb.gz" "$TEST_DIR/alerts.log"
run
[[ $rc -ne 0 ]] || fail 'download failure must exit non-zero'
grep -Fq '下载失败' <<<"$OUT" || fail "download failure message: $OUT"
[[ "$snap" == "$(keep_city)" ]] || fail 'a failed download changed the city database'
db_has asn || fail 'asn should still update when city fails'
[[ ! -e "$TEST_DIR/alerts.log" ]] || fail 'a plain download failure must not alert'

# 6. 地址与摘要只给一个：直接拒绝，什么都不动
rc=0
OUT="$(env PANDORA_GEOIP_DBIP_CITY_URL="file://$SRC/x" "$SCRIPT" "$DEST" "$TEST_DIR/deploy.env" 2>&1)" || rc=$?
[[ $rc -ne 0 ]] && grep -Fq '要一起给' <<<"$OUT" || fail "half override must be rejected: $OUT"

printf 'update-geoip mock: ok\n'
