#!/usr/bin/env bash
# 每月更新 IP 归属地库（pandora-geoip.timer 触发，以 root 跑）。只更新有免费、可自动下载来源的库：
#   - DB-IP Lite 城市库与 ASN 库（外部 MMDB 兜底，CC BY 4.0，每月 1 日发布 dbip-<city|asn>-lite-YYYY-MM.mmdb.gz）
#   - ip2region 的 IPv4 与 IPv6 xdb（lionsoul2014/ip2region 的 master 分支）
# 纯真库（qqwry.dat）官方版要注册取密钥，没有免费自动更新来源，不在这里更新，状态页只显示它的库日期。
#
# 做法与 update-cloudflare-realip.sh 同一套：先下载到临时目录并校验，通过才原子替换（mv 同目录临时文件）；
# 任何一步失败都保留旧库不动，推一条告警（deploy.env 的 PANDORA_ALERT_TG_TOKEN / PANDORA_ALERT_TG_CHAT，可选），
# 本脚本退非零（systemd 把单元记成 failed）。面板进程每 5 分钟看一次库文件，换了就自己加载，不用重启。
#
# 校验的边界：来源只有 HTTPS，两家都不发布签名或可独立核对的摘要，所以这里验的是「像不像一份好库」：
#   gzip 完整、大小在合理范围、MMDB 带元数据标记与 DBIP 类型、xdb 头里的结束指针与文件大小吻合、
#   xdb 的生成时间不早于现有的。新库不会被拿来和旧库逐条比对。
#
#   update-geoip.sh [库目录] [deploy.env]     （参数给测试用；缺省 /opt/pandora/geoip 与 /etc/pandora/deploy.env）
set -uo pipefail
umask 022

GEOIP_DIR="${1:-/opt/pandora/geoip}"
ENV_FILE="${2:-/etc/pandora/deploy.env}"
# 下载地址与月份只给测试覆盖
DBIP_BASE="${PANDORA_GEOIP_DBIP_BASE:-https://download.db-ip.com/free}"
XDB_BASE="${PANDORA_GEOIP_XDB_BASE:-https://raw.githubusercontent.com/lionsoul2014/ip2region/master/data}"
NOW_MONTH="${PANDORA_GEOIP_MONTH:-$(date -u +%Y-%m)}"
CURL_PROTO="${PANDORA_GEOIP_CURL_PROTO:-=https}"

[[ "$GEOIP_DIR" = /* ]] || { printf 'update-geoip: 库目录必须是绝对路径\n' >&2; exit 1; }
WORK_DIR="$(mktemp -d)"
trap 'rm -rf -- "$WORK_DIR"' EXIT

say() { printf 'update-geoip: %s\n' "$*"; }
FAILURES=()
fail() { FAILURES+=("$1"); say "失败：$1" >&2; }

file_value() {
  [[ -f "$1" ]] || return 0
  awk -F= -v key="$2" '$1 == key { sub(/^[^=]*=/, ""); sub(/\r$/, ""); v = $0 } END { print v }' "$1"
}

alert() {
  local token chat
  token="$(file_value "$ENV_FILE" PANDORA_ALERT_TG_TOKEN)"
  chat="$(file_value "$ENV_FILE" PANDORA_ALERT_TG_CHAT)"
  [[ -n "$token" && -n "$chat" ]] || return 0
  # 令牌在 URL 里：经 curl 的标准输入配置（-K -）传，不进命令行参数
  printf 'url = "https://api.telegram.org/bot%s/sendMessage"\n' "$token" \
    | curl -sS -m 15 -K - -X POST \
        --data-urlencode "chat_id=${chat}" --data-urlencode "text=$1" >/dev/null 2>&1 || true
}

download() { # download <url> <输出>
  curl -fsS --proto "$CURL_PROTO" --tlsv1.2 --max-time 900 --retry 2 -o "$2" "$1"
}

size_of() { stat -c %s "$1" 2>/dev/null || stat -f %z "$1"; }

# 小端 u32：u32_at <文件> <偏移>
u32_at() { od -An -tu4 -j"$2" -N4 "$1" | tr -d ' \n'; }

# 校验过的新文件原子放进库目录，旧文件留作 .prev（回滚：mv .prev 回去，面板 5 分钟内自动换回）
install_new() { # install_new <新文件> <目标名>
  local dst="$GEOIP_DIR/$2" tmp
  install -d -m 0755 "$GEOIP_DIR"
  [[ ! -f "$dst" ]] || cp -p -- "$dst" "$dst.prev"
  tmp="$(mktemp "$dst.tmp.XXXXXX")"
  cp -- "$1" "$tmp" && chmod 0644 "$tmp" && mv -f -- "$tmp" "$dst" || { rm -f -- "$tmp"; return 1; }
}

# DB-IP Lite：先试本月，月初还没发布就试上月；已装的就是这个月则跳过
update_dbip() { # update_dbip <city|asn> <最小字节> <最大字节>
  local kind="$1" min="$2" max="$3" name="dbip-$1-lite.mmdb" marker month url gz mmdb got=""
  [[ -z "${PANDORA_GEOIP_RELAX_MIN:-}" ]] || min=1 # 只给测试：夹具远小于真实库
  marker="$GEOIP_DIR/.dbip-$kind.month"
  local prev_month
  prev_month="$(date -u -d "${NOW_MONTH}-15 -1 month" +%Y-%m 2>/dev/null || date -u -v-1m -j -f %Y-%m-%d "${NOW_MONTH}-15" +%Y-%m)"
  for month in "$NOW_MONTH" "$prev_month"; do
    if [[ -f "$marker" && "$(cat "$marker")" = "$month" && -s "$GEOIP_DIR/$name" ]]; then
      say "DB-IP $kind 已是 $month，跳过"
      return 0
    fi
    url="$DBIP_BASE/dbip-$kind-lite-$month.mmdb.gz"
    gz="$WORK_DIR/$kind.mmdb.gz"
    if download "$url" "$gz" 2>/dev/null; then got="$month"; break; fi
  done
  [[ -n "$got" ]] || { fail "DB-IP $kind：本月与上月都下载不到"; return 1; }
  gzip -t -- "$gz" 2>/dev/null || { fail "DB-IP $kind $got：gzip 不完整"; return 1; }
  mmdb="$WORK_DIR/$kind.mmdb"
  gzip -dc -- "$gz" >"$mmdb" || { fail "DB-IP $kind $got：解压失败"; return 1; }
  local sz; sz="$(size_of "$mmdb")"
  if (( sz < min || sz > max )); then fail "DB-IP $kind $got：大小 $sz 不在 $min–$max 之间"; return 1; fi
  grep -aq 'MaxMind\.com' "$mmdb" || { fail "DB-IP $kind $got：缺 MMDB 元数据标记"; return 1; }
  grep -aq 'DBIP' "$mmdb" || { fail "DB-IP $kind $got：数据库类型不是 DBIP"; return 1; }
  install_new "$mmdb" "$name" || { fail "DB-IP $kind $got：写入失败"; return 1; }
  printf '%s\n' "$got" >"$marker"
  say "DB-IP $kind 已更新到 $got（$sz 字节）"
}

# ip2region xdb：v4 的索引项 14 字节，v6 的 38 字节；头里第 8–11 字节起始指针、12–15 字节结束指针，
# 文件大小 = 结束指针 + 一项索引；第 4–7 字节是生成时间（unix 秒）
update_xdb() { # update_xdb <v4|v6> <最小字节> <最大字节> <索引项字节>
  local fam="$1" min="$2" max="$3" entry="$4" name="ip2region_$1.xdb" f="$WORK_DIR/ip2region_$1.xdb" sz end gen cur=0
  [[ -z "${PANDORA_GEOIP_RELAX_MIN:-}" ]] || min=1
  download "$XDB_BASE/$name" "$f" 2>/dev/null || { fail "ip2region $fam：下载失败"; return 1; }
  sz="$(size_of "$f")"
  if (( sz < min || sz > max )); then fail "ip2region $fam：大小 $sz 不在 $min–$max 之间"; return 1; fi
  end="$(u32_at "$f" 12)"; gen="$(u32_at "$f" 4)"
  if [[ -z "$end" ]] || (( sz != end + entry )); then fail "ip2region $fam：文件头与大小对不上（结束指针 ${end:-?}，大小 $sz）"; return 1; fi
  if [[ -s "$GEOIP_DIR/$name" ]]; then
    cur="$(u32_at "$GEOIP_DIR/$name" 4)"
    if [[ -n "$gen" && -n "$cur" ]] && (( gen < cur )); then fail "ip2region $fam：新库生成时间早于现有的，不替换"; return 1; fi
    if cmp -s -- "$f" "$GEOIP_DIR/$name"; then say "ip2region $fam 没有新版本，跳过"; return 0; fi
  fi
  install_new "$f" "$name" || { fail "ip2region $fam：写入失败"; return 1; }
  say "ip2region $fam 已更新（生成时间 $(date -u -d "@$gen" +%F 2>/dev/null || echo "$gen")，$sz 字节）"
}

update_dbip city 40000000 600000000
update_dbip asn 3000000 80000000
update_xdb v4 5000000 40000000 14
update_xdb v6 15000000 120000000 38

if (( ${#FAILURES[@]} > 0 )); then
  msg="潘多拉面板 IP 库月度更新有 ${#FAILURES[@]} 项失败（旧库保留不动）：$(IFS='；'; printf '%s' "${FAILURES[*]}")"
  alert "$msg"
  say "$msg" >&2
  exit 1
fi
say "完成"
