#!/usr/bin/env bash
# install.sh 端到端桩测试：不需要 root、数据库、Redis、nginx、网络（CI：GNU coreutils）。
# 用例 10–14 是迁移对账（RUNBOOK 第 23 章）：install.sh 怎么调 pandora migrate verify、怎么认结论（对账本身的判定由
# db/migrations 的 Go 用例在真 PG 上测）：通过放行、mismatch 拒绝且确认变量放不过、没有账时要确认变量（设错拒绝、设对放行
# 并交给 migrate up）、不认识 verify 的程序不算通过、包里的清单与程序不符拒绝。
set -euo pipefail

DEPLOY="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
T="$(mktemp -d)"
trap 'rm -rf -- "$T"' EXIT

EV="$T/events.log"
ARGV="$T/argv.log"
OUT="$T/out.log"
REL="$T/rel"
SB="$T/sb"
STUB="$T/stub"

fail() {
  if [ -f "$OUT" ]; then
    printf '%s\n' '--- last 40 lines of out.log ---' >&2
    tail -n 40 "$OUT" >&2 || true
  fi
  printf 'install-mock: %s\n' "$*" >&2
  exit 1
}

event() { printf '%s\n' "$*" >>"$EV"; }
argv_log() { printf '%s\n' "$*" >>"$ARGV"; }

reset_logs() { : >"$EV"; : >"$ARGV"; : >"$OUT"; : >"$T/psql.stdin.log"; }

reset_flags() {
  rm -rf "$T/flags" "$T/state"
  mkdir -p "$T/flags" "$T/state"
}

prepare_sandbox() {
  rm -rf "$SB"
  mkdir -p "$SB/etc/redis" "$SB/etc/postgresql/18/main/conf.d" \
    "$SB/etc/nginx" "$SB/etc/logrotate.d" "$SB/etc/systemd/system" \
    "$SB/usr/lib/postgresql/18/bin" "$SB/var/backups/pandora" \
    "$SB/sys/fs/cgroup" "$SB/proc/net"
  printf '%s\n' \
    'bind 127.0.0.1 -::1' \
    'port 6379' \
    '# requirepass foobared' >"$SB/etc/redis/redis.conf"
  printf '%s\n' "include_dir = 'conf.d'" >"$SB/etc/postgresql/18/main/postgresql.conf"
  printf '#!/bin/sh\nexit 0\n' >"$SB/usr/lib/postgresql/18/bin/postgres"
  chmod 0755 "$SB/usr/lib/postgresql/18/bin/postgres"
  printf '00000000000000000000000000000001 01 80 10 80       lo\n' >"$SB/proc/net/if_inet6"
  printf 'MemTotal:       16379904 kB\nMemFree:          629760 kB\n' >"$SB/proc/meminfo"
}

deploy_real_files() {
  local root="$1/deploy"
  mkdir -p "$root/systemd"
  local f
  for f in install.sh install-lib.sh public-base-url.sh platform.sh bootstrap.sh admin-url.sh \
    render-nginx.sh configure-app-role.sql nginx-pandora.conf postgresql-pandora.conf \
    config.example.yaml secrets.env.example; do
    cp "$DEPLOY/$f" "$root/$f"
  done
  for f in backup-postgres.sh verify-backup.sh restore-postgres.sh healthcheck.sh error-groups.sh \
    shop-tls.sh update-cloudflare-realip.sh update-geoip.sh pg-revive.sh psql.sh backup-webdav.example.json RUNBOOK.md; do
    printf '# p7-ops placeholder: %s\n' "$f" >"$root/$f"
  done
  printf '# logrotate placeholder\n' >"$root/logrotate-pandora"
  cat >"$root/edge-tls.sh" <<'EDGE'
#!/usr/bin/env bash
set -euo pipefail
T="__TEST_ROOT__"
EV="$T/events.log"
printf 'edge-tls %s\n' "$*" >>"$EV"
rc=3
[ -f "$T/flags/edge_rc" ] && rc="$(cat "$T/flags/edge_rc")"
exit "$rc"
EDGE
  sed -i.bak "s|__TEST_ROOT__|$T|g" "$root/edge-tls.sh" && rm -f "$root/edge-tls.sh.bak"
  chmod 0755 "$root/edge-tls.sh"
  cp "$DEPLOY/systemd/pandora-serve.service" "$DEPLOY/systemd/pandora-worker.service" "$root/systemd/"
  for u in pandora-backup.service pandora-backup.timer pandora-health.service pandora-health.timer \
    pandora-shop-tls.service pandora-shop-tls.timer pandora-tls-renew.service pandora-tls-renew.timer pandora-geoip.service pandora-geoip.timer pandora-upgrade-resume.service; do
    printf '# placeholder %s\n' "$u" >"$root/systemd/$u"
  done
}

le32() { printf "$(printf '\\x%02x\\x%02x\\x%02x\\x%02x' $(($1 & 255)) $((($1 >> 8) & 255)) $((($1 >> 16) & 255)) $((($1 >> 24) & 255)))"; }
# mk_xdb <文件> <生成时间> <内容标记>：16 字节头（4–7 字节小端生成时间）后接标记文本
mk_xdb() { { head -c 4 /dev/zero; le32 "$2"; head -c 8 /dev/zero; printf '%s\n' "$3"; } >"$1"; }

# man <版本:名字>…：迁移清单（「版本 文件名 sha256」），摘要取名字的 sha256，名字不同内容就不同
man() {
  local spec v n
  for spec in "$@"; do
    v="${spec%%:*}"; n="${spec#*:}"
    printf '%d %05d_%s.sql %s\n' "$v" "$v" "$n" "$(printf '%s' "$n" | sha256sum | cut -c1-64)"
  done
}
OURS3="$(man 1:base 2:next 3:three)"
OURS4="$(man 1:base 2:next 3:three 4:later)"

# make_release <版本> <标记> [geoip 时间]：假 pandora 内嵌迁移清单 MANIFEST（缺省 OURS3）；OLD_PROGRAM=1 时像
# P4b 之前或别人构建的程序：migrate manifest 与 verify 打印帮助、退 0。migrate up 按清单往 $T/state/goose（「id 版本」）
# 里加行。对账结论由 $T/state/verdict 定：没有这个文件是 ok；mismatch；unrecorded（没有账，确认变量等于库里最高版本才过，
# migrate up 放行后补记，文件删掉）。verify 与 up 用同一个判定（真程序的 up 也先对账）
make_release() {
  local ver="$1" marker="$2" gen="${3:-1000}" manifest="${MANIFEST:-$OURS3}" old="${OLD_PROGRAM:-0}"
  local root="$REL/pandora-panel_${ver}_linux_amd64"
  rm -rf "$root"
  mkdir -p "$root/bin" "$root/pdnd-dist" "$root/geoip" "$root/deploy/systemd"
  cat >"$root/bin/pandora" <<PAN
#!/usr/bin/env bash
# $marker
set -euo pipefail
T='$T'
EV="\$T/events.log"
ARGV="\$T/argv.log"
argv_log() { printf '%s\\n' "\$*" >>"\$ARGV"; }
event() { printf '%s\\n' "\$*" >>"\$EV"; }
argv_log "pandora \$*"
# install-lib 的 pandora_cli 总是先给 --config <路径>
if [ "\${1:-}" = --config ]; then shift 2; fi
event "pandora \$*"
db=0; mig=0; canary="\${LEAK_CANARY:-}"
[ -n "\${PANDORA_DATABASE_URL:-}" ] && db=1
[ -n "\${PANDORA_DATABASE_MIGRATION_URL:-}" ] && mig=1
event "pandora-env \$1 db=\$db mig=\$mig canary=\$canary verified=\${PANDORA_MIGRATIONS_VERIFIED:-}"
MANIFEST='$manifest'
g="\$T/state/goose"
# verdict：打印对账结论，退 0 / 3 / 4
verdict() {
  local v top
  v="\$(cat "\$T/state/verdict" 2>/dev/null || echo ok)"
  top=\$( [ -f "\$g" ] && awk '\$2 > m { m = \$2 } END { print m + 0 }' "\$g" || echo 0)
  case "\$v" in
    broken) printf 'mock: 连不上库\\\\n' >&2; return 1 ;;
    mismatch) printf '  版本 3（goose 行 id 4，执行于 2026-01-01 00:00:00）：账上记的是 00003_x.sql，这一版是 00003_three.sql\\nverify-result: mismatch\\n'; return 4 ;;
    unrecorded)
      if [ "\${PANDORA_MIGRATIONS_VERIFIED:-}" != "\$top" ]; then
        printf '  版本 1（goose 行 id 2，执行于 2026-01-01 00:00:00）：没有账\\nverify-result: needs-confirmation %s\\n' "\$top"; return 3
      fi ;;
  esac
  printf 'verify-result: ok\\n'
}
case "\${1:-}" in
  migrate)
    case "\${2:-}" in
      manifest|verify)
        if [ $old = 1 ]; then printf 'Usage:\\n  pandora migrate [command]\\n'; exit 0; fi
        if [ "\$2" = manifest ]; then printf '%s\\n' "\$MANIFEST"; exit 0; fi
        # 同真程序：结论打在 stdout，非零退出时 root.Execute 再往 stderr 打一行错误
        rc=0; verdict || rc=\$?
        [ "\$rc" = 0 ] || printf '迁移对账：库里已执行的迁移与本程序不是同一批\\n' >&2
        exit "\$rc" ;;
      up)
        if [ $old = 0 ]; then
          rc=0; out="\$(verdict)" || rc=\$?
          if [ "\$rc" != 0 ]; then printf '迁移对账没过，什么都没执行：\\n%s\\n' "\$out" >&2; exit "\$rc"; fi
          rm -f "\$T/state/verdict"
        fi ;;
      *) exit 2 ;;
    esac
    if [ -f "\$T/flags/migrate_fail" ]; then
      printf 'goose: mock failure\\n' >&2
      exit 1
    fi
    mkdir -p "\$T/flags" "\$T/state"
    touch "\$T/flags/has_schema"
    [ -s "\$g" ] || echo '1 0' >"\$g"
    cur=\$(awk '\$2 > m { m = \$2 } END { print m + 0 }' "\$g"); id=\$(awk '\$1 > m { m = \$1 } END { print m + 0 }' "\$g")
    while read -r v _; do
      [ "\$v" -gt "\$cur" ] || continue
      id=\$((id + 1)); echo "\$id \$v" >>"\$g"
    done <<<"\$MANIFEST"
    exit 0
    ;;
  admin)
    case "\${2:-}" in
      has-admin)
        [ -f "\$T/state/admin" ] && exit 0
        exit 3
        ;;
      create)
        stdin="\$(cat)"
        exp="\$(cat "\$T/expected_admin_pw" 2>/dev/null || true)"
        if [ "\$stdin" = "\$exp" ] && [ -n "\$exp" ]; then
          event admin-pw-ok
        else
          event admin-pw-bad
        fi
        touch "\$T/state/admin"
        printf '管理员已就绪\\n'
        exit 0
        ;;
    esac
    ;;
esac
exit 0
PAN
  chmod 0755 "$root/bin/pandora"
  printf 'pdnd-amd64-%s\n' "$ver" >"$root/pdnd-dist/pandora-native-linux-amd64"
  printf 'pdnd-arm64-%s\n' "$ver" >"$root/pdnd-dist/pandora-native-linux-arm64"
  printf '{"schema":1,"version":"%s"}\n' "$ver" >"$root/pdnd-dist/pdnd-manifest.json"
  # 只有 t1 带签名：升级到不带签名的 t2 后不能留着 t1 的 .sig
  if [ "$ver" = t1 ]; then printf '{"key_id":"0000000000000000","sig":"stub"}\n' >"$root/pdnd-dist/pdnd-manifest.json.sig"; fi
  mk_xdb "$root/geoip/ip2region_v4.xdb" "$gen" "geoip-$ver"
  mk_xdb "$root/geoip/ip2region_v6.xdb" "$gen" "geoip6-$ver"
  deploy_real_files "$root"
  printf '%s\n' "$manifest" >"$root/deploy/MIGRATE-MANIFEST"
  cat >"$root/deploy/release-artifact.env" <<EOF
PANDORA_RELEASE_VERSION=$ver
PANDORA_BINARY_SHA256=deadbeef
PANDORA_NATIVE_ARTIFACT_AMD64_SHA256=deadbeef
PANDORA_NATIVE_ARTIFACT_ARM64_SHA256=deadbeef
PANDORA_GEOIP_V4_SHA256=deadbeef
PANDORA_GEOIP_V6_SHA256=deadbeef
EOF
  ( cd "$root" && find bin pdnd-dist geoip deploy -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS )
  printf '%s\n' "$root"
}

make_stubs() {
  mkdir -p "$STUB"
  cat >"$STUB/apt-get" <<'S'
#!/usr/bin/env bash
T='__T__'
printf '%s\n' "apt-get $*" >>"$T/events.log"
printf '%s\n' "apt-get $*" >>"$T/argv.log"
exit 0
S
  cat >"$STUB/systemctl" <<'S'
#!/usr/bin/env bash
T='__T__'
printf '%s\n' "systemctl $*" >>"$T/events.log"
printf '%s\n' "systemctl $*" >>"$T/argv.log"
case "$1" in
  is-active)
    if [ "$2" = pandora-worker ] && [ -f "$T/flags/worker_down" ]; then exit 3; fi
    # 停过就不在跑，起过又在跑；stop_fail 时 stop 失败、两个服务照跑
    if [ -f "$T/flags/stopped" ] && [[ " $* " == *" pandora-serve "* ]]; then exit 3; fi
    exit 0
    ;;
  stop) case " $* " in *" pandora-serve "*) [ ! -f "$T/flags/stop_fail" ] || exit 1; mkdir -p "$T/flags"; touch "$T/flags/stopped" ;; esac ;;
  start|restart) rm -f "$T/flags/stopped" ;;
  is-enabled) exit 1 ;;
esac
exit 0
S
  cat >"$STUB/runuser" <<'S'
#!/usr/bin/env bash
T='__T__'
user=''
while [ $# -gt 0 ]; do
  case "$1" in
    -u) user="$2"; shift 2 ;;
    --) shift; break ;;
    *) shift ;;
  esac
done
printf '%s\n' "runuser $user $*" >>"$T/events.log"
exec "$@"
S
  cat >"$STUB/psql" <<'S'
#!/usr/bin/env bash
T='__T__'
ARGV="$T/argv.log"
EV="$T/events.log"
printf '%s\n' "psql $*" >>"$ARGV"
printf '%s\n' "psql $*" >>"$EV"
own=0; app=0; super=0
[ -n "${PANDORA_OWNER_PASSWORD:-}" ] && own=1
[ -n "${PANDORA_APP_PASSWORD:-}" ] && app=1
[ -n "${PANDORA_SUPER_PASSWORD:-}" ] && super=1
echo "psql-env owner=$own app=$app super=$super" >>"$EV"
q=''
while [ $# -gt 0 ]; do
  case "$1" in
    -Atc|-c) q="$2"; shift 2 ;;
    *) shift ;;
  esac
done
# goose_db_version 由假 pandora 的 migrate up 写在 $T/state/goose（每行「id 版本」）
g="$T/state/goose"
if [[ "$q" == *"max(version_id)"* ]]; then
  [ -f "$g" ] && awk '$2 > m { m = $2 } END { print m + 0 }' "$g" || echo 0; exit 0
fi
if [[ "$q" == *"max(id)"* ]]; then
  [ -f "$g" ] && awk '$1 > m { m = $1 } END { print m + 0 }' "$g" || echo 0; exit 0
fi
if [[ "$q" == *"min(version_id)"* ]]; then
  n="$(sed -n 's/.*WHERE id > \([0-9]*\) AND.*/\1/p' <<<"$q")"
  [ -f "$g" ] && awk -v n="$n" '$1 > n && $2 > 0 && (m == "" || $2 < m) { m = $2 } END { print m + 0 }' "$g" || echo 0; exit 0
fi
if [[ "$q" == *to_regclass* ]]; then
  [ -f "$T/flags/has_schema" ] && printf '1\n' || true
  exit 0
fi
if [[ "$q" == *"datname = 'pandora'"* ]]; then
  [ -f "$T/flags/has_schema" ] && printf '1\n' || true
  exit 0
fi
if [[ "$q" == *goose_db_version* ]]; then
  [ -f "$T/flags/has_schema" ] && printf '1\n' || true
  exit 0
fi
[ -z "$q" ] || exit 0
stdin_all="$(cat)"
printf '%s' "$stdin_all" >>"$T/psql.stdin.log"
if [[ "$stdin_all" == *pandora_owner* ]] && [[ "$stdin_all" == *getenv* ]]; then
  echo bootstrap-roles >>"$EV"
fi
if [[ "$stdin_all" == *configure-app-role* ]] || [[ "$stdin_all" == *'缺少角色 pandora_owner'* ]] || [[ "$stdin_all" == *'pandora_app IN DATABASE'* ]]; then
  echo bootstrap-grants >>"$EV"
fi
exit 0
S
  # age-keygen 桩：-o 写一把虚构私钥，-y 打印虚构收件人
  cat >"$STUB/age-keygen" <<'S'
#!/usr/bin/env bash
T='__T__'
printf '%s\n' "age-keygen $*" >>"$T/argv.log"
case "$1" in
  -o) printf '%s\n' 'AGE-SECRET-KEY-1MOCKMOCKMOCKMOCKMOCKMOCKMOCKMOCKMOCKMOCKMOCKMOCKMOCKMOCKMOCK' >"$2" ;;
  -y) printf '%s\n' 'age1mockrecipientmockrecipientmockrecipientmockrecipientmock' ;;
  *) exit 2 ;;
esac
S
  # age 桩：加密、解密都原样透传，记一行
  cat >"$STUB/age" <<'S'
#!/usr/bin/env bash
T='__T__'
printf '%s\n' "age $*" >>"$T/argv.log"
in=''
while [ $# -gt 0 ]; do
  case "$1" in
    --recipient|--identity) shift 2 ;;
    -*) shift ;;
    *) in="$1"; shift ;;
  esac
done
if [ -n "$in" ]; then exec cat -- "$in"; fi
exec cat
S
  for name in pg_createcluster pg_restore journalctl sleep useradd usermod setfacl; do
    cat >"$STUB/$name" <<'S'
#!/usr/bin/env bash
T='__T__'
printf '%s\n' "NAME $*" >>"$T/argv.log"
exit 0
S
    sed -i.bak "s/NAME/$name/" "$STUB/$name" && rm -f "$STUB/$name.bak"
  done
  cat >"$STUB/pg_lsclusters" <<'S'
#!/usr/bin/env bash
T='__T__'
printf '%s\n' 'pg_lsclusters 18 main 5432 online' >>"$T/events.log"
printf '18  main    5432 online postgres /var/lib/postgresql/18/main /var/log/postgresql/postgresql-18-main.log\n'
S
  cat >"$STUB/pg_dump" <<'S'
#!/usr/bin/env bash
T='__T__'
printf '%s\n' "pg_dump $*" >>"$T/argv.log"
printf '%s\n' "pg_dump $*" >>"$T/events.log"
printf 'FAKEDUMP\n'
S
  cat >"$STUB/redis-server" <<'S'
#!/usr/bin/env bash
if [ "${1:-}" = --version ]; then
  printf '%s\n' 'Redis server v=7.0.15 sha=00000000:0 malloc=jemalloc-5.3.0 bits=64 build=0'
  exit 0
fi
exit 0
S
  # redis-cli 桩：在跑的 Redis 缺省没开 AOF、没数据；flags/redis_keys 表示有数据。CONFIG SET appendonly yes 之后
  # INFO persistence 前两次答重写还在跑、第三次答完成（flags/aof_rewrite_err 时完成但失败）。不带口令什么都不答。
  cat >"$STUB/redis-cli" <<'S'
#!/usr/bin/env bash
T='__T__'
[ -n "${REDISCLI_AUTH:-}" ] || exit 0
while [ "${1:-}" = -h ] || [ "${1:-}" = -p ]; do shift 2; done
printf '%s\n' "redis-cli $*" >>"$T/events.log"
aof="$T/state/redis_aof"
case "$*" in
  ping) printf 'PONG\n' ;;
  'config get appendonly') printf 'appendonly\r\n%s\r\n' "$(cat "$aof" 2>/dev/null || echo no)" ;;
  'config set appendonly yes') echo yes >"$aof"; echo 0 >"$T/state/redis_polls"; printf 'OK\n' ;;
  'info keyspace')
    printf '# Keyspace\r\n'
    [ -f "$T/flags/redis_keys" ] && printf 'db0:keys=3,expires=0,avg_ttl=0\r\n'
    ;;
  'info persistence')
    n=$(($(cat "$T/state/redis_polls" 2>/dev/null || echo 0) + 1))
    echo "$n" >"$T/state/redis_polls"
    on=0; [ -f "$aof" ] && on=1
    busy=0; [ "$on" = 1 ] && [ "$n" -lt 3 ] && busy=1
    st=ok; [ -f "$T/flags/aof_rewrite_err" ] && st=err
    printf 'aof_enabled:%s\r\naof_rewrite_in_progress:%s\r\naof_rewrite_scheduled:0\r\naof_last_bgrewrite_status:%s\r\n' "$on" "$busy" "$st"
    ;;
esac
exit 0
S
  ln -sf /bin/true "$STUB/certbot"
  cat >"$STUB/nginx" <<'S'
#!/usr/bin/env bash
if [ "${1:-}" = -v ]; then
  printf 'nginx version: nginx/1.26.3\n' >&2
fi
exit 0
S
  cat >"$STUB/ufw" <<'S'
#!/usr/bin/env bash
T='__T__'
printf '%s\n' "ufw $*" >>"$T/argv.log"
if [ "$1" = status ]; then
  if [ -f "$T/flags/ufw_inactive" ]; then printf 'Status: inactive\n'; else printf 'Status: active\n'; fi
fi
exit 0
S
  cat >"$STUB/firewall-cmd" <<'S'
#!/usr/bin/env bash
exit 1
S
  cat >"$STUB/getent" <<'S'
#!/usr/bin/env bash
T='__T__'
[ "$1" = passwd ] && [ "$2" = pandora ] && [ -f "$T/state/user" ] && exit 0
if [ "$1" = passwd ] && [ "$2" = pandora-ro ] && [ -f "$T/state/ro_user" ]; then
  printf 'pandora-ro:x:990:990::/var/lib/pandora-ro:/bin/bash\n'; exit 0
fi
if [ "$1" = group ] && [ "$2" = 990 ]; then printf 'pandora-ro:x:990:\n'; exit 0; fi
exit 1
S
  cat >"$STUB/useradd" <<'S'
#!/usr/bin/env bash
T='__T__'
mkdir -p "$T/state"
if [ "${!#}" = pandora-ro ]; then touch "$T/state/ro_user"; else touch "$T/state/user"; fi
printf '%s\n' "useradd $*" >>"$T/events.log"
exit 0
S
  cat >"$STUB/chown" <<'S'
#!/usr/bin/env bash
T='__T__'
owner="$1"; path="$2"
printf '%s\n' "chown $owner $path" >>"$T/events.log"
printf '%s\n' "chown $owner $path" >>"$T/argv.log"
exit 0
S
  cat >"$STUB/id" <<'S'
#!/usr/bin/env bash
T='__T__'
if [ "${1:-}" = -u ]; then printf '0\n'; exit 0; fi
if [ "${1:-}" = -nG ] && [ "${2:-}" = pandora-ro ]; then
  if [ -f "$T/flags/ro_in_pandora" ]; then printf 'pandora-ro pandora\n'; else printf 'pandora-ro\n'; fi
  exit 0
fi
exec /usr/bin/id "$@"
S
  # 保留端口：-n 读 $T/state/reserved（没有是空），-p 记一条事件
  cat >"$STUB/sysctl" <<'S'
#!/usr/bin/env bash
T='__T__'
if [ "${1:-}" = -n ]; then
  [ -f "$T/flags/sysctl_read_fail" ] && exit 255
  cat "$T/state/reserved" 2>/dev/null || true; exit 0
fi
printf '%s\n' "sysctl $*" >>"$T/events.log"
exit 0
S
  cat >"$STUB/curl" <<'S'
#!/usr/bin/env bash
T='__T__'
printf '%s\n' "curl $*" >>"$T/argv.log"
out=''; code='200'
[ -f "$T/flags/readyz_fail" ] && code='503'
if [[ $* == *:9000/readyz && -f $T/flags/public_once ]]; then touch "$T/flags/readyz_fail"; fi
args=("$@")
i=0
while [ $i -lt ${#args[@]} ]; do
  if [ "${args[$i]}" = -o ]; then : >"${args[$((i+1))]}"; fi
  i=$((i+1))
done
if [ -n "$out" ]; then printf '%s' "$out"; else printf '%s' "$code"; fi
exit 0
S
  for s in "$STUB"/*; do
    [ -f "$s" ] || continue
    sed -i.bak "s|__T__|$T|g" "$s" && rm -f "$s.bak"
    chmod 0755 "$s"
  done
}

run_install() {
  local rel_root="$1" admin_email="${2:-}"
  reset_logs
  local env_args=(
    "PANDORA_INSTALL_SANDBOX=$SB"
    "PANDORA_ASSUME_YES=1"
    "PANDORA_PUBLIC_BASE_URL=https://panel.example.test"
    "LEAK_CANARY=leak"
    "PATH=$STUB:/usr/bin:/bin"
  )
  [ -n "$admin_email" ] && env_args+=("PANDORA_ADMIN_EMAIL=$admin_email")
  local rc=0
  if [ -n "$admin_email" ] && [ -f "$T/expected_admin_pw" ]; then
    printf '%s\n' "$(cat "$T/expected_admin_pw")" | env "${env_args[@]}" bash "$rel_root/deploy/install.sh" >"$OUT" 2>&1 || rc=$?
  else
    env "${env_args[@]}" bash "$rel_root/deploy/install.sh" >"$OUT" 2>&1 || rc=$?
  fi
  return "$rc"
}

lineno() { grep -n -m1 -e "$1" "$EV" | cut -d: -f1; }
lineno_last() { grep -n -e "$1" "$EV" | tail -1 | cut -d: -f1; }

secret_values() {
  local sec="$SB/etc/pandora/secrets.env" dep="$SB/etc/pandora/deploy.env" admin_pw=""
  [ -f "$T/expected_admin_pw" ] && admin_pw="$(cat "$T/expected_admin_pw")"
  python3 - "$sec" "$dep" "$admin_pw" <<'PY'
import re, sys, base64
sec, dep, admin = sys.argv[1], sys.argv[2], sys.argv[3]
def kv(path):
    d={}
    for line in open(path):
        line=line.strip()
        if not line or line.startswith('#') or '=' not in line: continue
        k,v=line.split('=',1); d[k]=v
    return d
s=kv(sec); e=kv(dep)
vals=[]
for k in ('PANDORA_SECRETS_MASTER_KEY','PANDORA_AUTH_PUBLIC_JWT_SECRET','PANDORA_AUTH_ADMIN_JWT_SECRET'):
    vals.append(s[k])
vals.append(e.get('POSTGRES_SUPER_PASSWORD',''))
u=s.get('PANDORA_DATABASE_URL','')
m=re.match(r'^postgres://[^:]+:([^@]+)@', u)
if m: vals.append(m.group(1))
u=s.get('PANDORA_REDIS_URL','')
m=re.match(r'^redis://:([^@]+)@', u)
if m: vals.append(m.group(1))
u=e.get('PANDORA_DATABASE_MIGRATION_URL','')
m=re.match(r'^postgres://[^:]+:([^@]+)@', u)
if m: vals.append(m.group(1))
if admin: vals.append(admin)
for v in vals:
    if v: print(v)
PY
}

assert_no_secret_leaks() {
  local v
  while IFS= read -r v; do
    [ -n "$v" ] || continue
    if grep -Fq "$v" "$ARGV" "$OUT" "$EV" "$T/psql.stdin.log" 2>/dev/null; then
      fail "secret leaked into logs: (${#v} chars)"
    fi
  done < <(secret_values)
  local ap
  ap="$(sed -n 's/^PANDORA_ADMIN_PATH=//p' "$SB/etc/pandora/deploy.env" | tail -1)"
  if [ -n "$ap" ] && grep -Fq "$ap" "$ARGV" "$EV"; then fail 'admin path in argv/events'; fi
  return 0
}

# --- 初始化 ----------------------------------------------------------------
make_stubs
prepare_sandbox
reset_flags
REL_ROOT="$(make_release t1 '# build=t1')"

# --- 用例 1：首装（带管理员） ------------------------------------------------
ADMIN_PW="Mock-Admin-$(openssl rand -hex 8)"
printf '%s\n' "$ADMIN_PW" >"$T/expected_admin_pw"
mkdir -p "$SB/var/lib/pandora-upgrade"
PANDORA_READY_STAMP=ready.abcdefgh run_install "$REL_ROOT" 'admin@example.test' || fail "case1 exit $?: $(tail -5 "$OUT")"
grep -Exq '[0-9]{10}' "$SB/var/lib/pandora-upgrade/ready.abcdefgh" || fail 'case1 缺首次就绪时间'

for want in 'env: production' 'public_base_url: https://panel.example.test' 'addr: 127.0.0.1:9000' \
  'addr: 127.0.0.1:9001' 'public_host: panel.example.test'; do
  grep -q "$want" "$SB/etc/pandora/config.yaml" || fail "config missing: $want"
done
keys_sec=$(grep -E '^[A-Z][A-Z0-9_]*=' "$SB/etc/pandora/secrets.env" | cut -d= -f1 | sort)
keys_dep=$(grep -E '^[A-Z][A-Z0-9_]*=' "$SB/etc/pandora/deploy.env" | cut -d= -f1 | sort)
[ "$keys_sec" = "PANDORA_AUTH_ADMIN_JWT_SECRET
PANDORA_AUTH_PUBLIC_JWT_SECRET
PANDORA_DATABASE_URL
PANDORA_REDIS_URL
PANDORA_SECRETS_MASTER_KEY" ] || fail "secrets keys: $keys_sec"
[ "$keys_dep" = "PANDORA_ADMIN_PATH
PANDORA_BACKUP_AGE_IDENTITY
PANDORA_BACKUP_AGE_RECIPIENT
PANDORA_BACKUP_RETENTION_DAYS
PANDORA_DATABASE_MIGRATION_URL
PANDORA_SYSTEMD_HARDENING
POSTGRES_DB
POSTGRES_PORT
POSTGRES_SUPER_PASSWORD" ] || fail "deploy keys: $keys_dep"
grep -q '^PANDORA_SECRETS_MASTER_KEY=' "$SB/etc/pandora/secrets.env" || fail 'no master key'
jwt_pub="$(sed -n 's/^PANDORA_AUTH_PUBLIC_JWT_SECRET=//p' "$SB/etc/pandora/secrets.env")"
jwt_adm="$(sed -n 's/^PANDORA_AUTH_ADMIN_JWT_SECRET=//p' "$SB/etc/pandora/secrets.env")"
[ "$jwt_pub" != "$jwt_adm" ] || fail 'JWT secrets must differ'
master="$(sed -n 's/^PANDORA_SECRETS_MASTER_KEY=//p' "$SB/etc/pandora/secrets.env")"
python3 -c "import base64,sys; d=base64.b64decode(sys.argv[1]); sys.exit(0 if len(d)==32 else 1)" "$master" || fail 'master key not 32 bytes b64'
[ "$(stat -c %a "$SB/etc/pandora/secrets.env")" = 640 ] || fail 'secrets mode'
[ "$(stat -c %a "$SB/etc/pandora/config.yaml")" = 640 ] || fail 'config mode'
[ "$(stat -c %a "$SB/etc/pandora/deploy.env")" = 600 ] || fail 'deploy mode'
[ "$(stat -c %a "$SB/etc/pandora/backup-age.key")" = 600 ] || fail 'backup key mode'
grep -q "chown root:root $SB/etc/pandora/backup-age.key" "$EV" || fail 'chown backup key'
grep -q '^PANDORA_BACKUP_AGE_IDENTITY=/etc/pandora/backup-age.key$' "$SB/etc/pandora/deploy.env" || fail 'backup identity path'
grep -q '^PANDORA_BACKUP_AGE_RECIPIENT=age1' "$SB/etc/pandora/deploy.env" || fail 'backup recipient'

# 监听端口进保留端口（12-11 生产 serve 重启时 :9444 被出站连接占住），在起服务之前应用
grep -qx 'net.ipv4.ip_local_reserved_ports = 9000,9001,9443,9444' "$SB/etc/sysctl.d/90-pandora-panel.conf" \
  || fail "reserved ports: $(cat "$SB/etc/sysctl.d/90-pandora-panel.conf" 2>/dev/null)"
[ -n "$(lineno "^sysctl -e -p $SB/etc/sysctl.d/90-pandora-panel.conf")" ] || fail 'reserved ports not applied'
[ "$(lineno '^sysctl -e -p')" -lt "$(lineno 'systemctl .*start.*pandora-serve')" ] || fail 'reserved ports applied after start'

# 巡检只读账号：系统账号、没有可用口令、家目录与 authorized_keys 归 root；日志与备份目录用 ACL 只给它读
grep -q '^useradd --system --user-group --home-dir /var/lib/pandora-ro --no-create-home --shell /bin/bash pandora-ro$' "$EV" \
  || fail "readonly user not created: $(grep '^useradd' "$EV")"
grep -qx "usermod -p \* pandora-ro" "$T/argv.log" || fail 'readonly user password field not set to *'
[ "$(stat -c %a "$SB/var/lib/pandora-ro/.ssh/authorized_keys")" = 644 ] || fail 'readonly authorized_keys mode'
grep -q "chown root:root $SB/var/lib/pandora-ro" "$EV" || fail 'readonly home owner'
[ "$(stat -c %a "$SB/var/log/pandora/serve.log")" = 640 ] || fail 'serve.log not pre-created 0640'
grep -qx "setfacl -m u:pandora-ro:rx,d:u::rwx,d:g::---,d:o::---,d:u:pandora-ro:rx $SB/var/log/pandora" "$T/argv.log" \
  || fail "log dir ACL: $(grep setfacl "$T/argv.log")"
grep -q "^setfacl -m u:pandora-ro:r .*$SB/var/log/pandora/serve.log" "$T/argv.log" || fail 'log file ACL'
grep -qx "setfacl -m u:pandora-ro:rx $SB/var/backups/pandora" "$T/argv.log" || fail 'backup dir ACL'
grep -q "chown root:pandora $SB/etc/pandora/secrets.env" "$EV" || fail 'chown secrets'
grep -q "chown root:pandora $SB/etc/pandora/config.yaml" "$EV" || fail 'chown config'
grep -q "chown root:root $SB/etc/pandora/deploy.env" "$EV" || fail 'chown deploy'
cmp -s "$DEPLOY/postgresql-pandora.conf" "$SB/etc/postgresql/18/main/conf.d/pandora.conf" || fail 'pg conf'
[ -f "$SB/etc/systemd/system/postgresql@18-main.service.d/pandora.conf" ] || fail 'pg dropin'
# PG 的内存上限随主机内存：16 GB 主机（15996 MiB）给四分之一、按 256 MiB 向下取整；小机器与读不到内存时不低于 1024
grep -qx 'MemoryMax=3840M' "$SB/etc/systemd/system/postgresql@18-main.service.d/pandora.conf" \
  || fail "pg MemoryMax: $(grep MemoryMax "$SB/etc/systemd/system/postgresql@18-main.service.d/pandora.conf")"
for c in '2009412 1024' '4026532 1024' '8152000 1792' 'x 1024'; do
  mkdir -p "$T/mi/proc"
  if [ "${c% *}" = x ]; then rm -f "$T/mi/proc/meminfo"; else printf 'MemTotal: %s kB\n' "${c% *}" >"$T/mi/proc/meminfo"; fi
  got="$(PANDORA_INSTALL_SANDBOX="$T/mi" bash -c 'source "$1"; pandora_pg_memory_max_mb' _ "$DEPLOY/install-lib.sh")"
  [ "$got" = "${c#* }" ] || fail "pg MemoryMax for MemTotal ${c% *} kB: $got"
done
[ -f "$SB/etc/systemd/system/redis-server.service.d/pandora.conf" ] || fail 'redis dropin'
for u in pandora-serve.service pandora-worker.service pandora-backup.service pandora-backup.timer \
  pandora-health.service pandora-health.timer pandora-tls-renew.service pandora-tls-renew.timer \
  pandora-geoip.service pandora-geoip.timer pandora-upgrade-resume.service; do
  [ -f "$SB/etc/systemd/system/$u" ] || fail "missing unit $u"
done
[ -x "$SB/opt/pandora/bin/pandora" ] || fail 'no pandora bin'
[ -f "$SB/opt/pandora/pdnd-dist/pandora-native-linux-amd64" ] || fail 'pdnd amd64'
[ -f "$SB/opt/pandora/pdnd-dist/pandora-native-linux-arm64" ] || fail 'pdnd arm64'
[ "$(stat -c %a "$SB/opt/pandora/pdnd-dist")" = 755 ] || fail 'pdnd-dist dir mode'
[ "$(stat -c %a "$SB/opt/pandora/pdnd-dist/pandora-native-linux-amd64")" = 644 ] || fail 'pdnd binary mode'
[ "$(stat -c %a "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json")" = 644 ] || fail 'manifest mode'
[ "$(stat -c %a "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json.sig")" = 644 ] || fail 'manifest sig mode'
[ -f "$SB/opt/pandora/geoip/ip2region_v4.xdb" ] || fail 'geoip'
[ -f "$SB/opt/pandora/geoip/ip2region_v6.xdb" ] || fail 'geoip v6'
[ -f "$SB/opt/pandora/release.env" ] || fail 'release.env'
for f in admin-url.sh bootstrap.sh render-nginx.sh backup-postgres.sh verify-backup.sh restore-postgres.sh \
  healthcheck.sh error-groups.sh edge-tls.sh update-cloudflare-realip.sh update-geoip.sh pg-revive.sh psql.sh; do
  [ -f "$SB/opt/pandora/deploy/$f" ] || fail "host script $f"
done
redis_conf="$SB/etc/redis/redis.conf"
[ "$(grep -c '^# >>> pandora' "$redis_conf")" = 1 ] || fail 'redis pandora blocks'
grep -q 'maxmemory 256mb' "$redis_conf" && grep -q 'maxmemory-policy noeviction' "$redis_conf" || fail 'redis memory'
grep -q 'appendonly yes' "$redis_conf" && grep -q 'appendfsync everysec' "$redis_conf" || fail 'redis aof'
grep -q 'rename-command FLUSHALL ""' "$redis_conf" || fail 'redis flushall'
grep -q 'rename-command FLUSHDB ""' "$redis_conf" || fail 'redis flushdb'
[ "$(grep -c '^requirepass ' "$redis_conf")" = 1 ] || fail 'requirepass count'
rpw="$(awk '/^requirepass /{print $2}' "$redis_conf")"
url_pw="$(sed -n 's/^PANDORA_REDIS_URL=//p' "$SB/etc/pandora/secrets.env" | sed -n 's|^redis://:\([^@]*\)@.*|\1|p')"
[ "$rpw" = "$url_pw" ] || fail 'redis pass mismatch'
# 新装的 Redis 没数据：问过 AOF 与数据，不在线打开 AOF，直接改配置重启
grep -q '^redis-cli config get appendonly$' "$EV" && grep -q '^redis-cli info keyspace$' "$EV" || fail 'case1 did not ask redis about aof/data'
! grep -q '^redis-cli config set' "$EV" || fail 'case1 empty redis should not be switched live'
roles_ln="$(lineno 'bootstrap-roles')"
mig_ln="$(lineno 'pandora migrate up')"
grants_ln="$(lineno 'bootstrap-grants')"
restart_ln="$(lineno 'systemctl restart pandora-serve pandora-worker')"
admin_ln="$(lineno 'pandora admin create')"
edge_ln="$(lineno 'edge-tls setup')"
[ -n "$roles_ln" ] && [ -n "$mig_ln" ] && [ -n "$grants_ln" ] && [ -n "$restart_ln" ] && [ -n "$admin_ln" ] && [ -n "$edge_ln" ] \
  || fail "order markers missing: roles=$roles_ln mig=$mig_ln grants=$grants_ln"
[ "$roles_ln" -lt "$mig_ln" ] || fail 'roles after migrate'
[ "$mig_ln" -lt "$grants_ln" ] || fail 'migrate after grants'
[ "$grants_ln" -lt "$restart_ln" ] || fail 'grants after restart'
[ "$restart_ln" -lt "$admin_ln" ] || fail 'restart after admin'
[ "$admin_ln" -lt "$edge_ln" ] || fail 'admin after edge'
grep -q 'pandora-env migrate db=1 mig=1 canary=' "$EV" || fail 'migrate env'
grep -q 'pandora-env admin.*mig=0' "$EV" || fail 'admin mig=0'
grep -q 'admin-pw-ok' "$EV" || fail 'admin pw ok'
grep -q 'admin-pw-bad' "$EV" && fail 'admin pw bad'
grep -q 'psql-env owner=1 app=1 super=1' "$EV" || fail 'bootstrap passwords in env'
# pandora_cli 清空了继承的环境：LEAK_CANARY 不该到达 pandora
if grep -q '^pandora-env .*canary=[^[:space:]]' "$EV"; then
  fail "canary leaked: $(grep '^pandora-env .*canary=[^[:space:]]' "$EV" | head -1)"
fi
grep -q 'ufw allow 9443/tcp' "$ARGV" || fail 'ufw 9443'
grep -q 'ufw allow 9444/tcp' "$ARGV" || fail 'ufw 9444'
grep -q 'ufw allow 443/tcp' "$ARGV" || fail 'ufw 443'
cmp -s "$REL_ROOT/SHA256SUMS" "$SB/opt/pandora/install.sha256" || fail 'install record is not the release SHA256SUMS'
[ "$(stat -c %a "$SB/opt/pandora/install.sha256")" = 644 ] || fail 'install record mode'
# 首装：核了包里的清单（以 root 跑包里的程序，环境清空），没有库可对、不跑 verify；真正的关卡在 migrate up 里
grep -q '^pandora migrate manifest$' "$EV" && ! grep -q 'runuser pandora .*migrate manifest' "$EV" || fail 'case1 release manifest check'
! grep -q '^pandora migrate verify' "$EV" || fail 'case1 should not verify on a fresh install'
assert_no_secret_leaks
HASH_SEC="$(sha256sum <"$SB/etc/pandora/secrets.env" | awk '{print $1}')"
HASH_CFG="$(sha256sum <"$SB/etc/pandora/config.yaml" | awk '{print $1}')"
HASH_DEP="$(sha256sum <"$SB/etc/pandora/deploy.env" | awk '{print $1}')"

# --- 用例 2：重跑幂等 --------------------------------------------------------
run_install "$REL_ROOT" '' || fail "case2 exit $?: $(tail -5 "$OUT")"
grep -q '升级' "$OUT" || fail 'case2 no upgrade text'
[ "$(sha256sum <"$SB/etc/pandora/secrets.env" | awk '{print $1}')" = "$HASH_SEC" ] || fail 'secrets changed'
[ "$(sha256sum <"$SB/etc/pandora/config.yaml" | awk '{print $1}')" = "$HASH_CFG" ] || fail 'config changed'
[ "$(sha256sum <"$SB/etc/pandora/deploy.env" | awk '{print $1}')" = "$HASH_DEP" ] || fail 'deploy changed'
[ "$(grep -c '^# >>> pandora' "$redis_conf")" = 1 ] || fail 'case2 redis blocks'
[ "$(grep -c '^requirepass ' "$redis_conf")" = 1 ] || fail 'case2 requirepass'
# 配置里 AOF 已开（再装、升级）：不再去问在跑的 Redis
! grep -q '^redis-cli config' "$EV" || fail 'case2 asked redis about aof although the config has it on'
stop_ln="$(lineno 'systemctl stop pandora-serve pandora-worker')"
mig2_ln="$(lineno 'pandora migrate up')"
[ -n "$stop_ln" ] && [ -n "$mig2_ln" ] && [ "$stop_ln" -lt "$mig2_ln" ] || fail 'case2 stop before migrate'
! grep -q 'pandora admin create' "$EV" || fail 'case2 admin create again'

# --- 用例 3：升级 ------------------------------------------------------------
REL_ROOT2="$(make_release t2 '# build=t2')"
# 撤掉的节点轮次（2026-12-19）还留着状态、以前的包装过它的脚本：装上的节点升级包就是这一版发布包里的，deploy/ 里那两份删掉
rd="$SB/var/lib/pandora-node-round"
mkdir -p "$rd"; touch "$rd/round.env"; cp -a "$SB/opt/pandora/pdnd-dist" "$rd/dist"; cp -a "$SB/opt/pandora/pdnd-dist" "$rd/pending-dist"
touch "$SB/opt/pandora/deploy/node-round.sh" "$SB/opt/pandora/deploy/node-round.src"
# 撤掉的前端热切换（2026-12-24）留下的切换脚本、前端包目录与指针：同样删掉
mkdir -p "$SB/opt/pandora/web/releases/old"; touch "$SB/opt/pandora/web/current.build" "$SB/opt/pandora/web/releases/old/SHA256SUMS"
touch "$SB/opt/pandora/deploy/install-web.sh"
run_install "$REL_ROOT2" '' || fail "leftover round install: $(tail -5 "$OUT")"
diff -rq "$REL_ROOT2/pdnd-dist" "$SB/opt/pandora/pdnd-dist" || fail 'leftover round: pdnd-dist is not this release'
[ ! -e "$SB/opt/pandora/deploy/node-round.sh" ] && [ ! -e "$SB/opt/pandora/deploy/node-round.src" ] || fail 'leftover round: node-round scripts kept'
[ ! -e "$SB/opt/pandora/deploy/install-web.sh" ] && [ ! -e "$SB/opt/pandora/web" ] || fail 'leftover web swap: install-web.sh or web/ kept'
run_install "$REL_ROOT" '' || fail "leftover round reinstall t1: $(tail -5 "$OUT")"
diff -rq "$REL_ROOT/pdnd-dist" "$SB/opt/pandora/pdnd-dist" || fail 'leftover round: back to t1 did not install t1 pdnd-dist'
rm -rf "$rd"
# 旧的升级前备份：一份明文（以前的写法），三份加密的（昨天、前天、很久以前）
mkdir -p "$SB/var/backups/pandora/pre-upgrade"
printf 'OLD\n' >"$SB/var/backups/pandora/pre-upgrade-20000101-000000.dump"
for d in '-1 day' '-2 days' '2000-01-01'; do
  old="$SB/var/backups/pandora/pre-upgrade/pandora-postgres-$(date -u -d "$d" +%Y%m%dT%H%M%SZ).dump.age"
  printf 'OLD\n' >"$old"; printf 'x\n' >"$old.sha256"; printf 'x\n' >"$old.seal"
done
day1="pandora-postgres-$(date -u -d '-1 day' +%Y%m%d)"
run_install "$REL_ROOT2" '' || fail "case3 exit $?: $(tail -5 "$OUT")"
grep -q 'pg_dump' "$EV" || fail 'case3 no pg_dump'
# 升级前备份加密、带校验文件与封条，放 pre-upgrade/；以前的明文 .dump 删掉，旧的加密备份只留最新 2 份、7 天内
pre="$SB/var/backups/pandora/pre-upgrade"
newpre="$(find "$pre" -maxdepth 1 -name 'pandora-postgres-*.dump.age' | sort | tail -1)"
[ -n "$newpre" ] && [ -f "$newpre.sha256" ] || fail "no encrypted pre-upgrade backup: $(ls -la "$pre" 2>&1)"
[ "$(stat -c %a "$pre")" = 700 ] && [ "$(stat -c %a "$newpre")" = 600 ] || fail 'pre-upgrade backup modes'
grep -qx 'FAKEDUMP' "$newpre" || fail 'pre-upgrade backup is not the dump piped through age'
grep -q "^age --encrypt --recipient age1mock" "$ARGV" || fail 'pre-upgrade backup was not encrypted'
grep -q "^pandora backup seal-local $newpre $newpre.sha256 " "$ARGV" || fail 'pre-upgrade backup was not sealed'
( cd "$pre" && sha256sum -c --quiet "$(basename "$newpre").sha256" ) || fail 'pre-upgrade checksum'
ls "$SB/var/backups/pandora"/pre-upgrade-*.dump >/dev/null 2>&1 && fail 'plaintext pre-upgrade dump on disk'
# 用例 2 也是升级、已留了一份：最新 2 份是这两次的，预先放的三份（昨天、前天、很久以前）连同校验文件与封条都删掉
[ "$(find "$pre" -name '*.dump.age' | wc -l)" = 2 ] && ! ls "$pre/$day1"* >/dev/null 2>&1 \
  && ! ls "$pre"/pandora-postgres-2000* >/dev/null 2>&1 || fail "pre-upgrade retention: $(ls "$pre")"
grep -q '# build=t2' "$SB/opt/pandora/bin/pandora" || fail 'not t2'
grep -q '# build=t1' "$SB/opt/pandora/bin/pandora.prev" || fail 'no prev t1'
grep -q 'PANDORA_RELEASE_VERSION=t2' "$SB/opt/pandora/release.env" || fail 'release t2'
grep -q '"version":"t2"' "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" || fail 'manifest t2'
[ ! -e "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json.sig" ] || fail 'stale t1 manifest signature kept'
stop3="$(lineno_last 'systemctl stop pandora-serve pandora-worker')"
dump3="$(lineno_last 'pg_dump')"
mig3="$(lineno_last 'pandora migrate up')"
start3="$(lineno_last 'systemctl restart pandora-serve pandora-worker')"
[ -n "$stop3" ] && [ -n "$dump3" ] && [ -n "$mig3" ] && [ -n "$start3" ] || fail 'case3 markers'
[ "$stop3" -lt "$dump3" ] && [ "$dump3" -lt "$mig3" ] && [ "$mig3" -lt "$start3" ] || fail 'case3 order'
[ "$(sha256sum <"$SB/etc/pandora/secrets.env" | awk '{print $1}')" = "$HASH_SEC" ] || fail 'case3 secrets'
assert_no_secret_leaks

# --- 用例 3b：ip2region 只随发布包换：装着的（哪怕更新）也换成包里钉住的那一版；安装记录跟着换 ------
GEO="$SB/opt/pandora/geoip"
mk_xdb "$GEO/ip2region_v4.xdb" 3000 newer-on-host
REL_GEO="$(make_release t3-geo '# build=t3-geo' 2000)"
run_install "$REL_GEO" '' || fail "case3b exit $?: $(tail -5 "$OUT")"
grep -q 'geoip-t3-geo' "$GEO/ip2region_v4.xdb" || fail 'case3b: 包里钉住的 v4 库没有装上'
grep -q 'geoip6-t3-geo' "$GEO/ip2region_v6.xdb" || fail 'case3b: 包里钉住的 v6 库没有装上'
[ "$(stat -c %a "$GEO/ip2region_v4.xdb")" = 644 ] || fail 'case3b: xdb mode'
cmp -s "$REL_GEO/SHA256SUMS" "$SB/opt/pandora/install.sha256" || fail 'case3b: 安装记录没换成这次发布包的'

# --- 用例 3c：升级时停不下服务（stop 失败、服务照跑）：在换程序、迁移、写 pdnd-dist 之前拒绝，什么都没动 ------
bin_before="$(sha256sum <"$SB/opt/pandora/bin/pandora")"; dist_before="$(cat "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json")"
rec_before="$(cat "$SB/opt/pandora/install.sha256")"
mkdir -p "$T/flags"; touch "$T/flags/stop_fail"
if run_install "$REL_ROOT" ''; then fail 'case3c: 停不下服务也装完了'; fi
rm -f "$T/flags/stop_fail"
grep -q '停不下 pandora 服务' "$OUT" || fail "case3c: 没说停不下：$(tail -3 "$OUT")"
! grep -q '^pandora migrate up' "$EV" || fail 'case3c: 停不下还跑了迁移'
[ "$(sha256sum <"$SB/opt/pandora/bin/pandora")" = "$bin_before" ] && [ "$(cat "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json")" = "$dist_before" ] \
  && [ "$(cat "$SB/opt/pandora/install.sha256")" = "$rec_before" ] || fail 'case3c: 停不下还换了程序、节点升级包或安装记录'

# --- 用例 3d：安装目录不是部署方独占的真实目录（换成了指向别处的链接，或别的账号能写）：停服务、删旧文件之前就拒绝 ------
# 安装时要递归删掉 <安装目录>/web（撤掉的前端热切换留下的），目录不安全就什么都不能动（oracle 审查 12-24）
mv "$SB/opt/pandora" "$T/real-pandora"; mkdir -p "$T/elsewhere/web"; touch "$T/elsewhere/web/keep"
ln -s "$T/elsewhere" "$SB/opt/pandora"
if run_install "$REL_ROOT" ''; then fail 'case3d: 安装目录是链接也装了'; fi
grep -q '安装目录属主或权限不安全' "$OUT" || fail "case3d: 没说安装目录不安全：$(tail -3 "$OUT")"
[ -e "$T/elsewhere/web/keep" ] || fail 'case3d: 沿着链接删了别处的 web/'
! grep -q 'systemctl stop pandora-serve' "$EV" || fail 'case3d: 拒绝之前停了服务'
rm "$SB/opt/pandora"; mv "$T/real-pandora" "$SB/opt/pandora"
chmod 0777 "$SB/opt/pandora"
if run_install "$REL_ROOT" ''; then fail 'case3d: 安装目录别的账号能写也装了'; fi
grep -q '安装目录属主或权限不安全' "$OUT" || fail "case3d: 没说安装目录不安全（0777）：$(tail -3 "$OUT")"
! grep -q 'systemctl stop pandora-serve' "$EV" || fail 'case3d: 拒绝之前停了服务（0777）'
chmod 0755 "$SB/opt/pandora"

# --- 用例 4：首装迁移失败 ----------------------------------------------------
prepare_sandbox
reset_flags
REL_C4="$(make_release t1-c4 '# build=t1-c4')"
touch "$T/flags/migrate_fail"
rc=0; run_install "$REL_C4" '' || rc=$?
[ "$rc" -ne 0 ] || fail 'case4 should fail'
grep -q '迁移失败' "$OUT" || fail 'case4 no migrate failure msg'
if grep -qE 'systemctl (enable|start|restart) pandora-(serve|worker)' "$EV"; then
  fail "case4 started pandora services: $(grep systemctl "$EV")"
fi
grep -q 'pandora admin create' "$EV" && fail 'case4 admin create'
grep -q 'edge-tls setup' "$EV" && fail 'case4 edge-tls'
[ ! -e "$SB/opt/pandora/install.sha256" ] || fail 'case4 wrote an install record although install failed'

# --- 用例 5：升级迁移失败 ----------------------------------------------------
rm -f "$T/flags/migrate_fail"
run_install "$REL_C4" '' || fail 'case5 first success'
touch "$T/flags/migrate_fail"
rc=0; run_install "$REL_C4" '' || rc=$?
[ "$rc" -ne 0 ] || fail 'case5 second should fail'
grep -q 'systemctl stop pandora-serve pandora-worker' "$EV" || fail 'case5 no stop'
stop5="$(lineno 'systemctl stop pandora-serve pandora-worker')"
if tail -n +"$((stop5 + 1))" "$EV" | grep -qE 'systemctl (enable|start|restart) pandora-(serve|worker)'; then
  fail 'case5 started services after stop'
fi
# 停服之后就把记录换成「安装中」：单元、nginx 可能已换了一半，upgrade.sh 不能再按旧记录判「没变」，
# 也不能当成「没有记录」（P4 之前装的机器的旧格式快照按没有比，会判成能 rollback）
[ "$(cat "$SB/opt/pandora/install.sha256" 2>/dev/null)" = incomplete ] || fail 'case5 install record is not "incomplete" after a failed upgrade'
[ "$(stat -c %a "$SB/opt/pandora/install.sha256")" = 644 ] || fail 'case5 install record mode'
[ -z "$(find "$SB/opt/pandora" -maxdepth 1 -name 'install.sha256.*')" ] || fail 'case5 left a temp record file'

# --- 用例 6：无管理员信息的首装 ------------------------------------------------
prepare_sandbox
reset_flags
rm -f "$T/expected_admin_pw"
REL_C6="$(make_release t1-c6 '# build=t1-c6')"
run_install "$REL_C6" '' || fail 'case6 should succeed'
grep -q 'pandora admin create' "$EV" && fail 'case6 admin create'
grep -q 'admin create --email' "$OUT" && grep -q -- '--password-stdin' "$OUT" || fail 'case6 manual admin hint'

# --- 用例 7：健康检查不过 ----------------------------------------------------
prepare_sandbox
reset_flags
REL_C7="$(make_release t1-c7 '# build=t1-c7')"
touch "$T/flags/readyz_fail"
mkdir -p "$SB/var/lib/pandora-upgrade"
stamp="$SB/var/lib/pandora-upgrade/ready.abcdefgh"
: >"$stamp"
rc=0; PANDORA_READY_STAMP=ready.abcdefgh run_install "$REL_C7" '' || rc=$?
[ "$rc" -ne 0 ] || fail 'case7 should fail'
grep -q 'journalctl' "$OUT" || fail 'case7 no journalctl hint'
[ ! -s "$stamp" ] || fail 'case7 从未就绪却报了服务过'

# 公开接口只在第一次探测时返回 200，管理接口一直失败。能写入过，不等于整套服务就绪。
reset_flags
touch "$T/flags/public_once"
rc=0; PANDORA_READY_STAMP=ready.abcdefgh run_install "$REL_C7" '' || rc=$?
[ "$rc" -ne 0 ] && grep -q '健康检查没通过' "$OUT" || fail 'case7 只公开接口就绪不能报安装成功'
grep -qx served "$stamp" || fail 'case7 漏报公开接口短暂就绪，或误报了完整就绪时间'

# --- 用例 7b：已有的 pandora-ro 不是专用账号（在 pandora 组里，能读 secrets.env）：拒绝接管，不改口令、不装钥匙文件 ------
prepare_sandbox
reset_flags
REL_C7B="$(make_release t1-c7b '# build=t1-c7b')"
mkdir -p "$T/state"; touch "$T/state/ro_user" "$T/flags/ro_in_pandora"
rc=0; run_install "$REL_C7B" '' || rc=$?
[ "$rc" -ne 0 ] || fail 'case7b took over a pandora-ro account that is in the pandora group'
grep -q '不是安装器要的专用账号' "$OUT" || fail "case7b no refusal message: $(tail -3 "$OUT")"
grep -q '^usermod' "$T/argv.log" && fail 'case7b changed the existing account before refusing'
[ ! -e "$SB/var/lib/pandora-ro/.ssh/authorized_keys" ] || fail 'case7b created the key file'
rm -f "$T/state/ro_user" "$T/flags/ro_in_pandora"

# --- 用例 8：发布包被改过 ----------------------------------------------------
prepare_sandbox
reset_flags
REL_C8="$(make_release t1-c8 '# build=t1-c8')"
printf '\n# tamper\n' >>"$REL_C8/bin/pandora"
rc=0; run_install "$REL_C8" '' || rc=$?
[ "$rc" -ne 0 ] || fail 'case8 should fail'
grep -q 'apt-get' "$EV" && fail 'case8 ran apt-get'
grep -q '^systemctl ' "$EV" && fail 'case8 ran systemctl'

# --- 用例 9：HTTPS 边缘没配好：照常装完、退 0，但不写安装记录并提示重跑 ---------------
prepare_sandbox
reset_flags
REL_C9="$(make_release t1-c9 '# build=t1-c9')"
echo 1 >"$T/flags/edge_rc"
run_install "$REL_C9" '' || fail "case9 exit $?: $(tail -5 "$OUT")"
grep -q 'edge-tls setup' "$EV" || fail 'case9 edge-tls not run'
[ ! -e "$SB/opt/pandora/install.sha256" ] || fail 'case9 wrote an install record although the edge failed'
grep -q '没写安装记录' "$OUT" || fail 'case9 no rerun hint'
rm -f "$T/flags/edge_rc"
PANDORA_SKIP_NGINX=1 run_install "$REL_C9" '' || fail "case9 skip-nginx exit $?: $(tail -5 "$OUT")"
cmp -s "$REL_C9/SHA256SUMS" "$SB/opt/pandora/install.sha256" || fail 'case9 PANDORA_SKIP_NGINX=1 should still write the record'

# --- 用例 9b：主机上没有 nginx（80/443 归别的反向代理）：PANDORA_SKIP_NGINX=1 时不装 nginx 包、不跑 edge-tls、防火墙只放行
# 9443/9444，照写安装记录，开关记进 deploy.env；之后不带也照办；显式 0 改记 0 并装 nginx 包；1、0、空以外的值（环境变量或
# deploy.env 里的）在动手之前拒绝（PATH 是 $STUB:/usr/bin:/bin，拿掉桩就找不到 nginx）------------------------------------
prepare_sandbox
reset_flags
REL_C9B="$(make_release t1-c9b '# build=t1-c9b')"
mv "$STUB/nginx" "$T/nginx.stub"
PANDORA_SKIP_NGINX=1 run_install "$REL_C9B" '' || fail "case9b skip-nginx exit $?: $(tail -5 "$OUT")"
grep -q '^apt-get' "$EV" && fail "case9b PANDORA_SKIP_NGINX=1 still ran apt-get: $(grep '^apt-get' "$EV" | head -3)"
grep -q 'edge-tls' "$EV" && fail 'case9b PANDORA_SKIP_NGINX=1 still ran edge-tls'
cmp -s "$REL_C9B/SHA256SUMS" "$SB/opt/pandora/install.sha256" || fail 'case9b PANDORA_SKIP_NGINX=1 should write the record'
[ "$(grep -c '^PANDORA_SKIP_NGINX=' "$SB/etc/pandora/deploy.env")" = 1 ] && grep -q '^PANDORA_SKIP_NGINX=1$' "$SB/etc/pandora/deploy.env" \
  || fail "case9b fresh install should record PANDORA_SKIP_NGINX=1 in deploy.env: $(grep SKIP "$SB/etc/pandora/deploy.env")"
[ "$(stat -c %a "$SB/etc/pandora/deploy.env")" = 600 ] || fail 'case9b deploy.env mode'
# 防火墙：80/443 归别的反向代理，只放行节点的两个端口
grep -q 'ufw allow 9443/tcp' "$ARGV" && grep -q 'ufw allow 9444/tcp' "$ARGV" || fail 'case9b should still open 9443/9444'
grep -qE 'ufw allow (80|443)/tcp' "$ARGV" && fail "case9b PANDORA_SKIP_NGINX=1 opened 80/443: $(grep -E 'ufw allow (80|443)/' "$ARGV")"
# 收尾提示：不叫人去跑 edge-tls.sh setup，而是说反向代理转到哪、去 RUNBOOK 看边缘职责
grep -q 'edge-tls.sh setup' "$OUT" && fail 'case9b summary still tells to run edge-tls.sh setup'
grep -q '127.0.0.1:9000' "$OUT" && grep -q '127.0.0.1:9001' "$OUT" && grep -q 'RUNBOOK 第 21 章' "$OUT" \
  || fail 'case9b summary should point the external proxy at 127.0.0.1:9000 / 9001 and RUNBOOK'
# 不带开关重跑（升级）：按 deploy.env 照办
run_install "$REL_C9B" '' || fail "case9b persisted rerun exit $?: $(tail -5 "$OUT")"
grep -q '^apt-get' "$EV" && fail "case9b persisted switch ignored, ran apt-get: $(grep '^apt-get' "$EV" | head -3)"
grep -q 'edge-tls' "$EV" && fail 'case9b persisted switch ignored, ran edge-tls'
grep -qE 'ufw allow (80|443)/tcp' "$ARGV" && fail 'case9b persisted switch ignored, opened 80/443'
grep -q 'disable --now pandora-shop-tls.timer' "$EV" || fail 'case9b external proxy without PANDORA_SHOP_EDGE_NGINX should keep the shop timer off'
# 外部反代配了调用命令：店铺定时器开着，shop-tls.sh 要写的 tls 目录先建好（单元里 /etc 只读）
echo 'PANDORA_SHOP_EDGE_NGINX=nginx' >>"$SB/etc/pandora/deploy.env"
run_install "$REL_C9B" '' || fail "case9b shop edge rerun exit $?: $(tail -5 "$OUT")"
grep -q 'enable --now pandora-shop-tls.timer' "$EV" && ! grep -q 'disable --now pandora-shop-tls.timer' "$EV" \
  || fail "case9b PANDORA_SHOP_EDGE_NGINX should enable the shop timer: $(grep shop-tls "$EV")"
[ -d "$SB/etc/pandora/tls" ] || fail 'case9b PANDORA_SHOP_EDGE_NGINX should create etc/pandora/tls'
sed -i '/^PANDORA_SHOP_EDGE_NGINX=/d' "$SB/etc/pandora/deploy.env"
# 显式 0：改记 0，装 nginx 包
PANDORA_SKIP_NGINX=0 run_install "$REL_C9B" '' || fail "case9b explicit 0 exit $?: $(tail -5 "$OUT")"
grep -q '^apt-get install .*nginx' "$EV" || fail 'case9b PANDORA_SKIP_NGINX=0 should install the nginx package'
[ "$(grep -c '^PANDORA_SKIP_NGINX=' "$SB/etc/pandora/deploy.env")" = 1 ] && grep -q '^PANDORA_SKIP_NGINX=0$' "$SB/etc/pandora/deploy.env" \
  || fail "case9b explicit 0 should replace the deploy.env line: $(grep SKIP "$SB/etc/pandora/deploy.env")"
# 不认的值：环境变量的与 deploy.env 里的，都在 [1/8] 之前拒绝，deploy.env 不动
dep_before="$(sha256sum <"$SB/etc/pandora/deploy.env")"
rc=0; PANDORA_SKIP_NGINX=yes run_install "$REL_C9B" '' || rc=$?
[ "$rc" -ne 0 ] || fail 'case9b PANDORA_SKIP_NGINX=yes should be refused'
grep -q 'PANDORA_SKIP_NGINX 只认 1' "$OUT" || fail 'case9b no hint for a bad env value'
grep -qE '^(apt-get|systemctl) ' "$EV" && fail "case9b bad env value still did something: $(grep -E '^(apt-get|systemctl) ' "$EV" | head -3)"
[ "$(sha256sum <"$SB/etc/pandora/deploy.env")" = "$dep_before" ] || fail 'case9b bad env value changed deploy.env'
sed -i 's/^PANDORA_SKIP_NGINX=.*/PANDORA_SKIP_NGINX=true/' "$SB/etc/pandora/deploy.env"
rc=0; run_install "$REL_C9B" '' || rc=$?
[ "$rc" -ne 0 ] || fail 'case9b PANDORA_SKIP_NGINX=true in deploy.env should be refused'
grep -q 'PANDORA_SKIP_NGINX 只认 1' "$OUT" || fail 'case9b no hint for a bad deploy.env value'
grep -qE '^(apt-get|systemctl) ' "$EV" && fail 'case9b bad deploy.env value still did something'
mv "$T/nginx.stub" "$STUB/nginx"

# --- 用例 9c：nginx 与 age-keygen 都缺、PANDORA_SKIP_NGINX=1：为 age 照样跑 apt，但不能顺带把 nginx 装上 ------------------
# （装完 age 桩里仍没有 age-keygen，后面生成备份密钥会失败；这里只看 [1/8] 装了什么）。另核新机器上不定开关照旧装 nginx
prepare_sandbox
reset_flags
REL_C9C="$(make_release t1-c9c '# build=t1-c9c')"
mv "$STUB/nginx" "$T/nginx.stub"
mv "$STUB/age-keygen" "$T/age-keygen.stub"
PANDORA_SKIP_NGINX=1 run_install "$REL_C9C" '' || true
grep -q '\[2/8\]' "$OUT" || fail "case9c did not get past [1/8]: $(tail -5 "$OUT")"
grep -q '^apt-get install -y -qq age$' "$EV" || fail "case9c should install age: $(grep '^apt-get' "$EV" | head -5)"
grep -q '^apt-get install .*nginx' "$EV" && fail 'case9c PANDORA_SKIP_NGINX=1 installed nginx alongside age'
mv "$T/age-keygen.stub" "$STUB/age-keygen"
# 新机器上直接跑 install.sh、没定开关：照旧装 nginx 包（拒绝只在 upgrade.sh install 里），deploy.env 不写这个键
prepare_sandbox
reset_flags
run_install "$REL_C9C" '' || fail "case9c fresh install without the switch exit $?: $(tail -5 "$OUT")"
grep -q '^apt-get install .*nginx' "$EV" || fail 'case9c fresh install without the switch should install the nginx package'
grep -q '^PANDORA_SKIP_NGINX=' "$SB/etc/pandora/deploy.env" && fail 'case9c fresh install without the switch should not record it'
mv "$T/nginx.stub" "$STUB/nginx"

# --- 用例 9d：没有 ufw / firewalld 时的提示：PANDORA_SKIP_NGINX=1 只叫人放行 9443、9444 ------------------------------------
prepare_sandbox
reset_flags
REL_C9D="$(make_release t1-c9d '# build=t1-c9d')"
touch "$T/flags/ufw_inactive"
PANDORA_SKIP_NGINX=1 run_install "$REL_C9D" '' || fail "case9d exit $?: $(tail -5 "$OUT")"
grep -q '没检测到 ufw / firewalld：云厂商安全组要放行 9443、9444/tcp' "$OUT" || fail 'case9d no-firewall hint should list only 9443/9444'
PANDORA_SKIP_NGINX=0 run_install "$REL_C9D" '' || fail "case9d explicit 0 exit $?: $(tail -5 "$OUT")"
grep -q '没检测到 ufw / firewalld：云厂商安全组要放行 80、443、9443、9444/tcp' "$OUT" || fail 'case9d no-firewall hint without the switch should list 80/443'
rm -f "$T/flags/ufw_inactive"

# --- 用例 9e：原来没开 AOF、已有数据的 Redis：先在线 CONFIG SET appendonly yes，等重写完成再加配置块重启 ------------
# （直接带 appendonly yes 重启，Redis 只读空的 AOF、不读 RDB，数据就没了）。重写失败时不加配置块、不重启，安装器报加固没生效
prepare_sandbox
reset_flags
REL_C9E="$(make_release t1-c9e '# build=t1-c9e')"
touch "$T/flags/redis_keys"
run_install "$REL_C9E" '' || fail "case9e exit $?: $(tail -5 "$OUT")"
set_ln="$(lineno '^redis-cli config set appendonly yes$' || true)"
[ -n "$set_ln" ] || fail 'case9e did not switch aof on live'
done_ln="$(grep -n '^redis-cli info persistence$' "$EV" | sed -n 3p | cut -d: -f1 || true)"
[ -n "$done_ln" ] && [ "$done_ln" -gt "$set_ln" ] || fail 'case9e did not wait for the rewrite to finish'
[ "$(grep -c '^redis-cli info persistence$' "$EV")" = 3 ] || fail 'case9e kept polling after the rewrite finished'
rs_ln="$(tail -n +"$set_ln" "$EV" | grep -n -m1 '^systemctl restart redis-server' | cut -d: -f1 || true)"
[ -n "$rs_ln" ] && [ "$((set_ln + rs_ln - 1))" -gt "$done_ln" ] || fail 'case9e restarted redis before the rewrite finished'
grep -q 'appendonly yes' "$SB/etc/redis/redis.conf" || fail 'case9e no pandora block'
prepare_sandbox
reset_flags
touch "$T/flags/redis_keys" "$T/flags/aof_rewrite_err"
rc=0; run_install "$REL_C9E" '' || rc=$?
[ "$rc" -ne 0 ] || fail 'case9e failed rewrite should report hardening failure'
grep -q '重写进 AOF 失败' "$OUT" || fail 'case9e no rewrite failure message'
! grep -q 'appendonly yes' "$SB/etc/redis/redis.conf" || fail 'case9e wrote appendonly yes although the rewrite failed'
set_ln="$(lineno '^redis-cli config set appendonly yes$' || true)"
[ -n "$set_ln" ] || fail 'case9e (rewrite error) did not switch aof on live'
! tail -n +"$set_ln" "$EV" | grep -q '^systemctl restart redis-server' || fail 'case9e restarted redis although the rewrite failed'

# --- 迁移对账（RUNBOOK 第 23 章）------------------------------------------------
# mm_setup：干净机器上装好一版（库里迁到 3），再造一版要升上去的包 MM_REL（清单 OURS4）
mm_n=0
mm_setup() {
  prepare_sandbox
  reset_flags
  rm -f "$T/expected_admin_pw"
  mm_n=$((mm_n + 1))
  local r
  r="$(make_release "mm$mm_n-base" '# build=mm-base')"
  run_install "$r" '' || fail "mm setup $mm_n exit: $(tail -5 "$OUT")"
  MM_REL="$(MANIFEST="$OURS4" OLD_PROGRAM="${1:-0}" make_release "mm$mm_n-new" '# build=mm-new')"
}
db_top() { awk '$2 > m { m = $2 } END { print m + 0 }' "$T/state/goose"; }
# refused <用例> <发布目录> <输出里要有的文案>…：退非零，服务没停，程序没换，库里的迁移没动
refused() {
  local c="$1" r="$2" rc=0 bin top w
  shift 2
  bin="$(sha256sum <"$SB/opt/pandora/bin/pandora")"
  top="$(db_top)"
  run_install "$r" '' || rc=$?
  [ "$rc" -ne 0 ] || fail "$c: 应拒绝"
  for w in "$@"; do grep -qF -- "$w" "$OUT" || fail "$c: 输出里没有「$w」"; done
  ! grep -q 'systemctl stop pandora-serve pandora-worker' "$EV" || fail "$c: 拒绝前停了服务"
  ! grep -q 'pandora migrate up' "$EV" || fail "$c: 拒绝前跑了迁移"
  [ "$(sha256sum <"$SB/opt/pandora/bin/pandora")" = "$bin" ] || fail "$c: 程序被换了"
  [ "$(db_top)" = "$top" ] || fail "$c: 库里的迁移变了"
}

# --- 用例 10：对账通过：停服之前以 root 跑这一版的 migrate verify（带迁移连接串、清空了环境），放行并迁到 4 ------
mm_setup
run_install "$MM_REL" '' || fail "case10 exit: $(tail -5 "$OUT")"
[ "$(db_top)" = 4 ] || fail 'case10 db'
ver10="$(lineno '^pandora migrate verify' || true)"; stop10="$(lineno 'systemctl stop pandora-serve pandora-worker' || true)"
[ -n "$ver10" ] && [ -n "$stop10" ] && [ "$ver10" -lt "$stop10" ] || fail 'case10 verify should run before stopping services'
grep -q '^pandora-env migrate db=1 mig=1 canary= verified=$' "$EV" || fail 'case10 verify env'
! grep -q 'runuser pandora .*migrate verify' "$EV" || fail 'case10 release program should run as root'

# --- 用例 11：mismatch：拒绝、逐行列出、指向第 23 章，确认变量也放不过 ----------------------------------
mm_setup
echo mismatch >"$T/state/verdict"
refused case11 "$MM_REL" '版本 3（goose 行 id 4' 'verify-result: mismatch' '确认变量放不过' '不要手工改 goose_db_version' '第 23 章'
PANDORA_MIGRATIONS_VERIFIED=3 refused case11-verified "$MM_REL" 'verify-result: mismatch'

# --- 用例 12：没有账（P4b 之前迁的库）：拒绝并提示确认变量；设错拒绝；设对放行，确认变量交给 verify 与 migrate up，
#     其它子命令拿不到 ------------------------------------------------------------------------------------
mm_setup
echo unrecorded >"$T/state/verdict"
refused case12 "$MM_REL" 'verify-result: needs-confirmation 3' 'PANDORA_MIGRATIONS_VERIFIED=3 重跑'
PANDORA_MIGRATIONS_VERIFIED=2 refused case12-wrong "$MM_REL" 'needs-confirmation 3'
PANDORA_MIGRATIONS_VERIFIED=3 run_install "$MM_REL" '' || fail "case12 verified exit: $(tail -5 "$OUT")"
[ "$(db_top)" = 4 ] && [ ! -f "$T/state/verdict" ] || fail 'case12 should migrate and record'
[ "$(grep -c '^pandora-env migrate .*verified=3$' "$EV")" = 2 ] || fail "case12 verified should reach verify and up: $(grep pandora-env "$EV")"
! grep -q '^pandora-env admin .*verified=3' "$EV" || fail 'case12 verified leaked to admin'
run_install "$MM_REL" '' || fail 'case12 rerun after the confirmed install should pass without confirmation'

# --- 用例 13：这一版程序不认识 verify（打印帮助、退 0）：不算通过 ------------------------------------------
mm_setup 1
printf '%s\n' 'Usage:' '  pandora migrate [command]' >"$MM_REL/deploy/MIGRATE-MANIFEST"
( cd "$MM_REL" && find bin pdnd-dist geoip deploy -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS )
refused case13 "$MM_REL" '对账出错，没有结论'
# --- 用例 13b：verify 非零退出却没有结论（比如连不上库）：算出错拒绝，确认变量放不过 ------------------------
mm_setup
echo broken >"$T/state/verdict"
PANDORA_MIGRATIONS_VERIFIED=3 refused case13b "$MM_REL" '对账出错，没有结论' 'pandora migrate verify 退出码 1' 'mock: 连不上库'

# --- 用例 14：包里的清单文件与程序对不上：拒绝 --------------------------------------------------------------
mm_setup
printf '%s\n' "$OURS3" >"$MM_REL/deploy/MIGRATE-MANIFEST"
( cd "$MM_REL" && find bin pdnd-dist geoip deploy -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS )
refused case14 "$MM_REL" 'deploy/MIGRATE-MANIFEST 与 bin/pandora 给出的迁移清单（pandora migrate manifest）不一致'

# --- 用例 15：保留端口照配置里的监听端口（改过的 gRPC 端口、关掉的备用通道），并入机器上已保留的，去重排序 ------------
(
  cfg="$T/listen.yaml"
  printf '%s\n' 'env: production' 'http:' '  public:' '    addr: 127.0.0.1:9000' '  admin:' '    addr: "127.0.0.1:9001"' \
    'grpc:' '  node:' '    addr: ":17443"  # 改过' '    public_host: panel.example.test' '    channel_addr: ""' \
    'pdnd:' '  addr: ":1"' >"$cfg"
  printf '9001,30000-30005 ,8080\n' >"$T/state/reserved"
  reset_logs
  PANDORA_INSTALL_SANDBOX="$SB" PATH="$STUB:/usr/bin:/bin" bash -c '
    set -euo pipefail
    . "$1/install-lib.sh"
    CONFIG_FILE="$2"
    pandora_reserve_listen_ports' _ "$REL_ROOT/deploy" "$cfg" >"$OUT" 2>&1 || fail "case15 exit $?"
  got="$(grep -v '^#' "$SB/etc/sysctl.d/90-pandora-panel.conf")"
  [ "$got" = 'net.ipv4.ip_local_reserved_ports = 8080,9000,9001,17443,30000-30005' ] || fail "case15 reserved: $got"
  reserve() {
    reset_logs
    PANDORA_INSTALL_SANDBOX="$SB" PATH="$STUB:/usr/bin:/bin" bash -c '
      set -euo pipefail
      . "$1/install-lib.sh"
      CONFIG_FILE="$2"
      pandora_reserve_listen_ports
      echo reached-next-step' _ "$REL_ROOT/deploy" "$cfg" >"$OUT" 2>&1 || fail "case15 $1 exit $?"
    grep -qx reached-next-step "$OUT" || fail "case15 $1: install would stop"
    ! grep -q '^sysctl -e -p' "$EV" || fail "case15 $1: applied anyway"
  }
  # 读不到已保留的：不写、不应用（不拿空列表盖掉别人的），安装接着往下走
  before="$(cat "$SB/etc/sysctl.d/90-pandora-panel.conf")"
  touch "$T/flags/sysctl_read_fail"
  reserve read-fail
  [ "$(cat "$SB/etc/sysctl.d/90-pandora-panel.conf")" = "$before" ] || fail 'case15 read-fail rewrote the file'
  rm -f "$T/flags/sysctl_read_fail"
  # 写不进：只告警，安装接着往下走
  mv "$SB/etc/sysctl.d" "$SB/etc/sysctl.d.bak" && : >"$SB/etc/sysctl.d"
  reserve write-fail
  rm -f "$SB/etc/sysctl.d" && mv "$SB/etc/sysctl.d.bak" "$SB/etc/sysctl.d"
  rm -f "$T/state/reserved"
)

printf 'install mock: 21 cases passed\n'
