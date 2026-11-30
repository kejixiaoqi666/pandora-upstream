#!/usr/bin/env bash
# 把 DB-IP Lite 城市库与 ASN 库装成本脚本钉住的那一版（pandora-geoip.timer 每天触发，以 root 跑）。
#   - 版本与摘要钉在下面：月份 + 下载包 dbip-<city|asn>-lite-<月份>.mmdb.gz 的 SHA-256，随发布包更新。install.sh、upgrade.sh
#     换上新版本的本脚本后，下一次定时运行就装新钉的那一版。换钉的做法见 RUNBOOK 第 20 章。
#   - 已装的就是钉住的那一版（库目录里 .dbip-<city|asn>.sha256 记的摘要与钉的相同、库文件在）就跳过，不联网。
#   - 先下到临时目录，SHA-256 与钉的不一致就不装、保留旧库、推一条告警（deploy.env 的 PANDORA_ALERT_TG_TOKEN /
#     PANDORA_ALERT_TG_CHAT，可选）；下载失败（网络，或 DB-IP 已下架这个月份：它只留最近两个月）保留旧库、只记日志。
#     有任何一份没装上本脚本退非零（systemd 把单元记成 failed）。
#   - ip2region 的 IPv4 / IPv6 xdb 不在这里更新：发布包带着 build-release.sh 钉住提交与摘要的那一版，由 install.sh 装。
#   - 纯真库（qqwry.dat）官方版要登记取密钥，没有免费自动来源，不管它。
# 面板进程每 5 分钟看一次库文件，换了就自己加载，不用重启。
#
#   update-geoip.sh [库目录] [deploy.env]     （参数给测试用；缺省 /opt/pandora/geoip 与 /etc/pandora/deploy.env）
#   测试可成对覆盖下载地址与摘要：PANDORA_GEOIP_DBIP_CITY_URL 与 PANDORA_GEOIP_DBIP_CITY_SHA256（ASN 同理，只给一个就失败），
#   PANDORA_GEOIP_CURL_PROTO 放行 file://。
set -uo pipefail
umask 022

# DB-IP Lite（CC BY 4.0，要署名，见 RUNBOOK 第 20 章）：每月 1 日发布，下载站只留最近两个月。
# 换钉：月份与两个摘要一起改（下载后 sha256sum 两个 .mmdb.gz），按发布节奏至少每两个月换一次，否则新装的机器下不到。
DBIP_MONTH='2026-11'
DBIP_CITY_SHA256='b69c625515f636ac92112b71df26bb92a5748f648c79bad124ecd9ba1c97bf4a'
DBIP_ASN_SHA256='36a8c45136877d8df48ad371de6c9c97c861dedd356277f30de730c16fc0f928'
DBIP_BASE='https://download.db-ip.com/free'

GEOIP_DIR="${1:-/opt/pandora/geoip}"
ENV_FILE="${2:-/etc/pandora/deploy.env}"
CURL_PROTO="${PANDORA_GEOIP_CURL_PROTO:-=https}"

say() { printf 'update-geoip: %s\n' "$*"; }
die() { say "$*" >&2; exit 1; }
[[ "$GEOIP_DIR" = /* ]] || die '库目录必须是绝对路径'

# 地址与摘要成对覆盖（只给测试）：只给一个说明调用方弄错了，不悄悄混用钉的值
source_of() { # source_of <CITY|ASN> <缺省摘要>：输出「地址 摘要」
  local kind="$1" url_var="PANDORA_GEOIP_DBIP_$1_URL" sha_var="PANDORA_GEOIP_DBIP_$1_SHA256" lower="${1,,}"
  if [[ -n "${!url_var:-}" || -n "${!sha_var:-}" ]]; then
    [[ -n "${!url_var:-}" && -n "${!sha_var:-}" ]] || die "$url_var 与 $sha_var 要一起给"
    printf '%s %s\n' "${!url_var}" "${!sha_var}"
  else
    printf '%s %s\n' "$DBIP_BASE/dbip-$lower-lite-$DBIP_MONTH.mmdb.gz" "$2"
  fi
}
read -r CITY_URL CITY_SHA256 < <(source_of CITY "$DBIP_CITY_SHA256") || exit 1
read -r ASN_URL ASN_SHA256 < <(source_of ASN "$DBIP_ASN_SHA256") || exit 1
for s in "$CITY_SHA256" "$ASN_SHA256"; do
  [[ "$s" =~ ^[0-9a-f]{64}$ ]] || die "钉的摘要不是 64 位小写十六进制：$s"
done

WORK_DIR="$(mktemp -d)"
trap 'rm -rf -- "$WORK_DIR"' EXIT

FAILURES=()
MISMATCHES=()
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

# 校验过的新文件原子放进库目录，旧文件留作 .prev（回滚：mv .prev 回去，面板 5 分钟内自动换回）
install_new() { # install_new <新文件> <目标名>
  local dst="$GEOIP_DIR/$2" tmp
  install -d -m 0755 "$GEOIP_DIR"
  [[ ! -f "$dst" ]] || cp -p -- "$dst" "$dst.prev"
  tmp="$(mktemp "$dst.tmp.XXXXXX")"
  cp -- "$1" "$tmp" && chmod 0644 "$tmp" && mv -f -- "$tmp" "$dst" || { rm -f -- "$tmp"; return 1; }
}

update_dbip() { # update_dbip <city|asn> <地址> <摘要>
  local kind="$1" url="$2" want="$3" name="dbip-$1-lite.mmdb" marker gz mmdb got
  marker="$GEOIP_DIR/.dbip-$kind.sha256"
  if [[ -s "$GEOIP_DIR/$name" && -f "$marker" && "$(cat "$marker")" == "$want" ]]; then
    say "DB-IP $kind 已是钉住的版本，跳过"
    return 0
  fi
  gz="$WORK_DIR/$kind.mmdb.gz"
  mmdb="$WORK_DIR/$kind.mmdb"
  # 地址里没有秘密，原样记进日志，排查「下架了」时一眼能看出是哪个月份
  curl -fsS --proto "$CURL_PROTO" --tlsv1.2 --max-time 900 --retry 2 -o "$gz" "$url" 2>/dev/null \
    || { fail "DB-IP $kind：下载失败（$url；DB-IP 只留最近两个月，下架了要等升级到钉了新月份的版本）"; return 1; }
  got="$(sha256sum "$gz" | awk '{print $1}')"
  if [[ "$got" != "$want" ]]; then
    MISMATCHES+=("DB-IP $kind")
    fail "DB-IP $kind：SHA-256 是 $got，钉的是 $want，不装"
    return 1
  fi
  gzip -dc -- "$gz" >"$mmdb" || { fail "DB-IP $kind：解压失败"; return 1; }
  install_new "$mmdb" "$name" || { fail "DB-IP $kind：写入失败"; return 1; }
  printf '%s\n' "$want" >"$marker" || { fail "DB-IP $kind：写不进 $marker"; return 1; }
  # 旧版（按月份追最新）留下的记号，不再用
  rm -f -- "$GEOIP_DIR/.dbip-$kind.month"
  say "DB-IP $kind 已装上钉住的版本（$(stat -c %s "$GEOIP_DIR/$name") 字节）"
}

update_dbip city "$CITY_URL" "$CITY_SHA256"
update_dbip asn "$ASN_URL" "$ASN_SHA256"

if (( ${#MISMATCHES[@]} > 0 )); then
  # 摘要对不上说明下载到的不是钉住的那份文件（来源被换过或被篡改）：要人看。下载失败不告警，每天会重试
  alert "潘多拉面板 IP 库：$(IFS='、'; printf '%s' "${MISMATCHES[*]}") 下载到的文件与钉住的 SHA-256 不一致，没有安装（旧库保留）"
fi
if (( ${#FAILURES[@]} > 0 )); then
  say "有 ${#FAILURES[@]} 份没装上（旧库保留不动）：$(IFS='；'; printf '%s' "${FAILURES[*]}")" >&2
  exit 1
fi
say "完成"
