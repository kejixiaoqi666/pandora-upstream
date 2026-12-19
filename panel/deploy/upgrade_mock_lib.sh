# upgrade.sh 桩测试共用的桩（upgrade_mock_test.sh 与 upgrade_rollback_mock_test.sh 都 source 它，不单独跑）：
# PANDORA_UPGRADE_SANDBOX 下造 /opt/pandora 与 /etc/pandora，PATH 前放假的 systemctl、curl、runuser；
# 假 pandora 按文本文件当 goose_db_version（每行「id 版本」）与账表，假 psql.sh 读同一个文件。
# UPGRADE_SH 指定被测的 upgrade.sh（缺省同目录的）：拿别的版本对照跑同一组用例。
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
UP="${UPGRADE_SH:-$HERE/upgrade.sh}"
T="$(mktemp -d)"
trap 'rm -rf -- "$T"' EXIT
fail() { printf 'upgrade mock: FAIL %s\n' "$*" >&2; [ ! -f "$T/out" ] || tail -n 30 "$T/out" >&2; exit 1; }

mkdir -p "$T/bin"
# wait_ready 的 45 轮探测照跑。假服务一直按文件回 503，等两秒也不会变；
# 观察窗口（1 秒）、锁竞争与断电用例的等待仍用真实时间。
cat >"$T/bin/sleep" <<'EOF'
#!/bin/sh
if [ "$#" = 1 ] && [ "$1" = 2 ]; then exit 0; fi
exec /bin/sleep "$@"
EOF
cat >"$T/bin/systemctl" <<EOF
#!/usr/bin/env bash
# 假 systemctl：服务在跑 = \$T/running 存在；NRestarts 在装着的程序带 CRASHLOOP 时每查一次加一；
# \$T/stop_fail 在时 stop 失败、服务照跑；带 LATECRASH=n 时，起服务之后 NRestarts 被查过 n 次以后才开始每查一次加一（观察窗口之后才崩）
printf '%s\n' "\$*" >>"$T/ops.log"
case "\$1" in
  start)
    # 结果写完叫一次巡检（--no-block pandora-health.service）：只记下来
    if [ "\$2" = --no-block ]; then echo health >>"$T/health.log"; exit 0; fi
    # 升级前备份不再经这个单元（它可能正在传异地）：经它就记下来，让顺序断言变红
    if [ "\$2" = pandora-backup.service ]; then echo backup-unit >>"$T/order.log"; exit 0; fi
    echo start >>"$T/order.log"; touch "$T/running"; rm -f "$T/nq"
    # 装着的程序带 ERRBURST：起来那一秒往 serve.log 写 80 条 error（消息「新的崩溃 N」，一次短暂爆发）；
    # 带 ONLINEDROP：节点在线从 10 台掉到 5 台（ERRSPIKE 的持续报错由假 curl 写）
    bin="$T/sb/opt/pandora/bin/pandora"
    if grep -q ERRBURST "\$bin"; then
      mkdir -p "$T/sb/var/log/pandora"
      for i in \$(seq 1 80); do printf '{"level":"error","ts":"%s","msg":"新的崩溃 %d"}\\n' "\$(date +%Y-%m-%dT%H:%M:%S.000%z)" "\$i"; done >>"$T/sb/var/log/pandora/serve.log"
    fi
    if grep -q ONLINEDROP "\$bin"; then echo 5 >"$T/online"; else echo 10 >"$T/online"; fi ;;
  # 后台检测的定时器（pandora-upgrade-monitor-*）：只记下来，不碰两个服务
  stop) case "\$*" in *pandora-upgrade-monitor*) exit 0 ;; esac; [ ! -f "$T/stop_fail" ] || exit 1; echo stop >>"$T/order.log"; rm -f "$T/running" ;;
  is-active) [ -f "$T/running" ] ;;
  show)
    case "\$*" in
      *ActiveEnterTimestamp*) if [ -f "$T/running" ]; then echo "@\$(stat -c %Y "$T/running")"; fi ;;
      *NRestarts*)
        bin="$T/sb/opt/pandora/bin/pandora"
        late=\$(sed -n 's/.*LATECRASH=\([0-9]*\).*/\1/p' "\$bin" | head -n 1)
        q=\$(( \$(cat "$T/nq" 2>/dev/null || echo 0) + 1 )); echo "\$q" >"$T/nq"
        if [ -f "$T/running" ] && { grep -q CRASHLOOP "\$bin" || { [ -n "\$late" ] && [ "\$q" -gt "\$late" ]; }; }; then
          n=\$(cat "$T/restarts" 2>/dev/null || echo 0); echo \$((n + 1)) >"$T/restarts"; echo \$((n + 1))
        else cat "$T/restarts" 2>/dev/null || echo 0; fi ;;
    esac ;;
esac
EOF
cat >"$T/bin/curl" <<EOF
#!/usr/bin/env bash
# 假 curl：只答 readyz；服务没在跑回 000，装着的程序带 BROKEN 回 503。
# 装着的程序带 ERRSPIKE 时每被问一次往 serve.log 写 10 条 error（消息「新的崩溃 N」）：每次检查都有，是持续的报错
bin="$T/sb/opt/pandora/bin/pandora"
if [ -f "$T/running" ] && grep -q ERRSPIKE "\$bin"; then
  mkdir -p "$T/sb/var/log/pandora"
  for i in \$(seq 1 10); do printf '{"level":"error","ts":"%s","msg":"新的崩溃 %d"}\\n' "\$(date +%Y-%m-%dT%H:%M:%S.000%z)" "\$i"; done >>"$T/sb/var/log/pandora/serve.log"
fi
# ERREXT：同样持续，但全是对外连接类（上游超时）
if [ -f "$T/running" ] && grep -q ERREXT "\$bin"; then
  mkdir -p "$T/sb/var/log/pandora"
  for i in \$(seq 1 10); do printf '{"level":"error","ts":"%s","msg":"查单失败 %d","error":"dial tcp: i/o timeout"}\\n' "\$(date +%Y-%m-%dT%H:%M:%S.000%z)" "\$i"; done >>"$T/sb/var/log/pandora/serve.log"
fi
# 业务探测：装着的程序带 MONEYBAD 时付款回调回 500，带 LOGINBAD 时登录回 500
case "\$*" in
  */v1/webhooks/payments/*) [ -f "$T/running" ] && grep -q MONEYBAD "\$bin" && { printf 500; exit 0; } ;;
  # 登录探测：记下经 stdin 交来的请求头与命令行参数（运维令牌只许走前者）。
  # ALT：登录第 1、3、5… 次回 500（与假 psql 的节点在线交替，每一类都只连续一次）
  */v1/auth/login*) cat >>"$T/probe.hdr"; printf '%s\n' "\$*" >>"$T/probe.argv"
    [ -f "$T/running" ] && grep -q LOGINBAD "\$bin" && { printf 500; exit 0; }
    if [ -f "$T/running" ] && grep -q ALT "\$bin"; then
      n=\$(( \$(cat "$T/alt.login" 2>/dev/null || echo 0) + 1 )); echo "\$n" >"$T/alt.login"
      [ \$((n % 2)) = 0 ] || { printf 500; exit 0; }
    fi ;;
esac
# WORKERBAD：serve 的 readyz 正常（公开接口在服务），只有 worker 的 readyz 一直 503
case "\$*" in *:9001/readyz*) [ -f "$T/running" ] && grep -q WORKERBAD "\$bin" && { printf 503; exit 0; } ;; esac
if [ ! -f "$T/running" ]; then printf 000; elif grep -q BROKEN "\$bin"; then printf 503; else printf 200; fi
EOF
# 假 nc：本机节点端口在服务在跑、且没有 \$T/nodeport_down 时通
cat >"$T/bin/nc" <<EOF
#!/usr/bin/env bash
[ -f "$T/running" ] && [ ! -f "$T/nodeport_down" ]
EOF
cat >"$T/bin/runuser" <<'EOF'
#!/usr/bin/env bash
# 假 runuser -u pandora -- cmd …：直接跑，并核对迁移连接串只在环境里
[ "$1 $2 $3" = "-u pandora --" ] || { echo "bad runuser args: $*" >&2; exit 9; }
[ "${PANDORA_DATABASE_MIGRATION_URL:-}" = postgres://pandora_owner:test-only@127.0.0.1/pandora ] || { echo 'no migration url' >&2; exit 9; }
shift 3; exec "$@"
EOF
# 假 systemd-run：只记下起后台检测定时器的命令行（用例自己按记下的 id 调 upgrade.sh monitor <id>）
cat >"$T/bin/systemd-run" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"$T/monitor-run.log"
EOF
# 假 nginx：缺省的面板机上有 nginx（用例 26 换成不含它的 PATH）
printf '#!/bin/sh\nexit 0\n' >"$T/bin/nginx"
chmod 0755 "$T/bin"/*

# 假 goose 库：$T/db 每行「id 版本」（id 只增：执行一次加一行、退迁移删行，同 goose_db_version 的 identity），
# $T/db.seq 是用过的最大 id；$T/ledger 是账表，每行「id 版本 sha」。
# 假 pandora 的逻辑在 $T/fakepandora.sh，make_bin 只写一个带标记的外壳：
#   MAX=n 程序里的最高迁移号；FAILAT=n migrate up 到 n 失败（之前的照常执行、记账）；SKIP=n 程序里没有迁移 n；
#   THEIRS=n 迁移 n 是另一份（别人的同号迁移，内容不同）；NOVERIFY 像 P4b 之前或别人构建的程序（同实测的旧程序）：
#   migrate --help 里没有 verify，verify 与 manifest 打印帮助、退 0，verify --upto 报 unknown flag、退 1，
#   执行迁移不记账、不对账，down 不认 --to；HELPFAIL 别的子命令照常，只有 migrate --help 执行失败（退 126，同没有执行权限）；
#   HANGAT=n migrate up 到 n 时卡住（等着被杀，扮断电；$T/nohang 在时不卡）；DOWNGUARD=n 时 $T/guard 在就拒绝退迁移 n（像 00204 的 Down 守卫：已退掉的照常记账，停在 n）。
#   verify 同真程序：结论打在 stdout，非零退出时再往 stderr 打一行错误
cat >"$T/fakepandora.sh" <<'FAKE'
self="$1"; shift
T='__T__'
hdr="$(head -n 2 "$self")"
max=$(sed -n 's/.*MAX=\([0-9]*\).*/\1/p' <<<"$hdr"); failat=$(sed -n 's/.*FAILAT=\([0-9]*\).*/\1/p' <<<"$hdr")
skip=$(sed -n 's/.*SKIP=\([0-9]*\).*/\1/p' <<<"$hdr"); theirs=$(sed -n 's/.*THEIRS=\([0-9]*\).*/\1/p' <<<"$hdr")
guard=$(sed -n 's/.*DOWNGUARD=\([0-9]*\).*/\1/p' <<<"$hdr")
hangat=$(sed -n 's/.*HANGAT=\([0-9]*\).*/\1/p' <<<"$hdr")
old=0; grep -q NOVERIFY <<<"$hdr" && old=1
helpfail=0; grep -q HELPFAIL <<<"$hdr" && helpfail=1
db="$T/db"; led="$T/ledger"; touch "$db" "$led"
[ "$1" = --config ] && shift 2
has() { [ "$1" != "$skip" ] && [ "$1" -ge 1 ] && [ "$1" -le "$max" ]; }
name() { if [ "$1" = "$theirs" ]; then echo "their$1"; else echo "m$1"; fi; }
sha() { printf '%s' "$(name "$1")" | sha256sum | cut -c1-64; }
top() { awk '$2 > m { m = $2 } END { print m + 0 }' "$db"; }
# check [upto]：逐行打印对不上的，最后一行 verify-result，返回 0 / 3 / 4（同 pandora migrate verify）
check() {
  local upto="${1:-0}" id v s bad=0 unrec=0 V
  V=$(top)
  while read -r id v; do
    [ -n "$id" ] || continue
    [ "$upto" = 0 ] || [ "$v" -le "$upto" ] || continue
    if ! has "$v"; then echo "  版本 $v（goose 行 id $id）：这一版没有"; bad=1; continue; fi
    s=$(awk -v i="$id" -v v="$v" '$1 == i && $2 == v { print $3 }' "$led")
    if [ -z "$s" ]; then echo "  版本 $v（goose 行 id $id）：没有账"; unrec=1
    elif [ "$s" != "$(sha "$v")" ]; then echo "  版本 $v（goose 行 id $id）：账上的内容不同"; bad=1; fi
  done <"$db"
  if [ "$bad" = 1 ]; then echo 'verify-result: mismatch'; return 4; fi
  if [ "$unrec" = 1 ] && [ "${PANDORA_MIGRATIONS_VERIFIED:-}" != "$V" ]; then echo "verify-result: needs-confirmation $V"; return 3; fi
  echo 'verify-result: ok'
}
# 执行迁移前对账；确认过的没有账的行补记
gate() {
  local out rc=0 id v
  [ "$old" = 0 ] || return 0
  out="$(check)" || rc=$?
  if [ "$rc" != 0 ]; then printf '%s\n' "$out" >&2; exit "$rc"; fi
  while read -r id v; do
    [ -n "$id" ] || continue
    awk -v i="$id" -v v="$v" '$1 == i && $2 == v { f = 1 } END { exit !f }' "$led" || echo "$id $v $(sha "$v")" >>"$led"
  done <"$db"
}
prune() { awk 'NR == FNR { k[$1 " " $2] = 1; next } ($1 " " $2) in k' "$db" "$led" >"$led.t"; mv "$led.t" "$led"; }
case "$1 $2" in
  "migrate --help")
    [ "$helpfail" = 0 ] || { echo "bash: $self: Permission denied" >&2; exit 126; }
    printf 'Available Commands:\n  down        回退\n  status      状态\n  up          执行\n'
    [ "$old" = 1 ] || printf '  manifest    清单\n  verify      只读对账\n' ;;
  "migrate manifest")
    if [ "$old" = 1 ]; then echo 'Usage: pandora migrate [command]'; exit 0; fi
    for ((v = 1; v <= max; v++)); do has "$v" || continue; printf '%d %05d_%s.sql %s\n' "$v" "$v" "$(name "$v")" "$(sha "$v")"; done ;;
  "migrate verify")
    if [ "$old" = 1 ]; then
      if [ "${3:-}" = --upto ]; then echo 'Error: unknown flag: --upto' >&2; exit 1; fi
      echo 'Usage: pandora migrate [command]'; exit 0
    fi
    upto=0; [ "${3:-}" != --upto ] || upto="$4"
    echo "verify $upto ${PANDORA_MIGRATIONS_VERIFIED:-} $(basename "$(dirname "$(dirname "$self")")")" >>"$T/verify.log"
    # 同真程序：结论打在 stdout，非零退出时 root.Execute 再往 stderr 打一行错误
    check "$upto" || { rc=$?; echo '迁移对账：库里已执行的迁移与本程序不是同一批' >&2; exit "$rc"; } ;;
  "migrate status") echo "版本 名字 已执行"; for ((v = 1; v <= max; v++)); do has "$v" || continue; awk -v v="$v" '$2 == v { f = 1 } END { exit !f }' "$db" && a=是 || a=否; echo "$v m$v $a"; done ;;
  "migrate up")
    gate
    for ((v = 1; v <= max; v++)); do
      has "$v" || continue
      awk -v v="$v" '$2 == v { f = 1 } END { exit !f }' "$db" && continue
      [ "$v" != "$failat" ] || exit 1
      [ "$v" != "$hangat" ] || [ -f "$T/nohang" ] || sleep 600
      id=$(( $(cat "$T/db.seq") + 1 )); echo "$id" >"$T/db.seq"; echo "$id $v" >>"$db"
      [ "$old" = 1 ] || echo "$id $v $(sha "$v")" >>"$led"
    done ;;
  "migrate down")
    to=-1
    if [ "${3:-}" = --to ]; then [ "$old" = 0 ] || exit 2; to="$4"; fi
    gate
    while :; do
      t=$(top); [ "$t" -gt 0 ] || break
      has "$t" || exit 1
      [ "$to" -ge 0 ] || to=$((t - 1))
      [ "$t" -gt "$to" ] || break
      if [ "$t" = "$guard" ] && [ -f "$T/guard" ]; then
        [ "$old" = 1 ] || prune; echo "拒绝回退 $t：迁移守卫" >&2; exit 1
      fi
      awk -v v="$t" '$2 != v' "$db" >"$db.t"; mv "$db.t" "$db"
    done
    [ "$old" = 1 ] || prune ;;
  *) exit 3 ;;
esac
FAKE
sed -i "s|__T__|$T|" "$T/fakepandora.sh"

# make_bin <文件> <最高迁移号> [标记…]：假 pandora 的外壳（标记见上）
make_bin() {
  local f="$1" max="$2"; shift 2
  mkdir -p "$(dirname "$f")"
  printf '#!/usr/bin/env bash\n# MAX=%s %s\nexec bash %q "$0" "$@"\n' "$max" "$*" "$T/fakepandora.sh" >"$f"
  chmod 0755 "$f"
}

# make_tree <目录> <版本> <最高迁移号> [标记…]：只有 install.sh 才装的文件（单元、安装器、geoip）缺省各版本相同；
# 标记 UNIT2 换一份 pandora-serve.service，GEO6 多一份 geoip/ip2region_v6.xdb
make_tree() {
  local d="$1" ver="$2" max="$3"; shift 3
  rm -rf "$d"; mkdir -p "$d/deploy/systemd" "$d/pdnd-dist" "$d/geoip"
  make_bin "$d/bin/pandora" "$max" "$@"
  echo "$ver" >"$d/pdnd-dist/manifest-$ver"
  printf '#!/usr/bin/env bash\necho "grants %s" >>"%s/order.log"\n' "$ver" "$T" >"$d/deploy/bootstrap.sh"
  printf -- '-- %s\n' "$ver" >"$d/deploy/configure-app-role.sql"
  cp "$T/psql.sh" "$d/deploy/psql.sh"
  echo "# healthcheck $ver" >"$d/deploy/healthcheck.sh"
  printf 'PANDORA_RELEASE_VERSION=%s\n' "$ver" >"$d/deploy/release-artifact.env"
  # 标记 SWAPFROM=<版本>：发版时验证过那一版的程序跑得了这一版的库（release.yml 的回滚兼容检查）
  local m; for m in "$@"; do
    case "$m" in SWAPFROM=*) printf 'PANDORA_ROLLBACK_SWAP_FROM=%s\n' "${m#SWAPFROM=}" >>"$d/deploy/release-artifact.env" ;; esac
  done
  # 认得 PANDORA_SKIP_NGINX 的版本 install-lib.sh 里有 pandora_load_skip_nginx_switch；标记 OLDNGINX 是不认的旧版
  case " $* " in
    *" OLDNGINX "*) echo '# install-lib' >"$d/deploy/install-lib.sh" ;;
    *) printf '# install-lib\npandora_load_skip_nginx_switch() { :; }\n' >"$d/deploy/install-lib.sh" ;;
  esac
  # 假 install.sh（各版本内容相同，否则每一版都算「install.sh 变了」）：换程序、迁移 up、写安装记录、起服务
  cat >"$d/deploy/install.sh" <<FAKEINSTALL
#!/usr/bin/env bash
root="\$(cd "\$(dirname "\$0")/.." && pwd -P)"
[ "\${PANDORA_ASSUME_YES:-}" = 1 ] || exit 8
echo "skip=\${PANDORA_SKIP_NGINX-unset}" >>"$T/install-env.log"
echo "install \$(sed -n 's/^PANDORA_RELEASE_VERSION=//p' "\$root/deploy/release-artifact.env")" >>"$T/order.log"
cp "\$root/bin/pandora" "$T/sb/opt/pandora/bin/pandora"
"$T/sb/opt/pandora/bin/pandora" migrate up || exit 1
cp "\$root/deploy/release-artifact.env" "$T/sb/opt/pandora/release.env"
cp "\$root/SHA256SUMS" "$T/sb/opt/pandora/install.sha256"
touch "$T/running"
if [[ -n \${PANDORA_READY_STAMP:-} && -f '$T/emit-ready' ]]; then
  echo 1790000001 >"$SB/var/lib/pandora-upgrade/\$PANDORA_READY_STAMP"
fi
FAKEINSTALL
  echo '[Service]' >"$d/deploy/systemd/pandora-serve.service"
  echo 'xdb-v4' >"$d/geoip/ip2region_v4.xdb"
  case " $* " in *" UNIT2 "*) echo 'SystemCallFilter=@chown' >>"$d/deploy/systemd/pandora-serve.service" ;; esac
  case " $* " in *" GEO6 "*) echo 'xdb-v6' >"$d/geoip/ip2region_v6.xdb" ;; esac
  case " $* " in *" NOVERIFY "*) ;; *) "$d/bin/pandora" migrate manifest >"$d/deploy/MIGRATE-MANIFEST" ;; esac
  (cd "$d" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
}

cat >"$T/psql.sh" <<EOF
#!/usr/bin/env bash
# 假 psql.sh：只读事务才答
[[ "\${PGOPTIONS:-}" == *default_transaction_read_only=on* ]] || { echo 'not read-only' >&2; exit 9; }
case "\$*" in
  *reseller_gift_cards*)
    if [ -f "$T/late-card" ] && [ ! -f "$T/running" ]; then echo t; else cat "$T/cards"; fi ;;
  *"max(version_id)"*) awk '\$2 > m { m = \$2 } END { print m + 0 }' "$T/db" ;;
  *"version_id <= "*) n=\$(printf '%s' "\$*" | sed -n 's/.*version_id <= \([0-9]*\).*/\1/p'); awk -v n="\$n" '\$2 <= n' "$T/db" | grep -c . || true ;;
  *"count(DISTINCT"*) grep -c . "$T/db" || true ;;
  *"interval '90 seconds'"*) [ -f "$T/online" ] || exit 9
    # 装着的程序带 ALT：第 2、4、6… 次查节点在线少一半
    if [ -f "$T/running" ] && grep -q ALT "$T/sb/opt/pandora/bin/pandora"; then
      n=\$(( \$(cat "$T/alt.online" 2>/dev/null || echo 0) + 1 )); echo "\$n" >"$T/alt.online"
      [ \$((n % 2)) = 1 ] || { echo 5; exit 0; }
    fi
    cat "$T/online" ;;
  *) exit 9 ;;
esac
EOF
chmod 0755 "$T/psql.sh"

SB="$T/sb"
reset() {
  rm -rf "$SB" "$T"/{db,db.seq,ledger,verify.log,running,restarts,nq,stop_fail,backup_fail,guard,order.log,ops.log,out,install-env.log,online,marker-seen,health.log,nodeport_down,alt.login,alt.online,probe.hdr,probe.argv,monitor-run.log,nohang}
  mkdir -p "$SB/etc/pandora" "$SB/opt/pandora/deploy" "$SB/opt/pandora/pdnd-dist"
  : >"$SB/etc/pandora/config.yaml"
  printf 'PANDORA_DATABASE_URL=postgres://pandora_app:x@127.0.0.1/pandora\nPANDORA_SECRETS_OPS_TOKEN=test-only-ops-token-0123456789abcdef\n' >"$SB/etc/pandora/secrets.env"
  printf 'POSTGRES_PORT=5432\nPANDORA_DATABASE_MIGRATION_URL=postgres://pandora_owner:test-only@127.0.0.1/pandora\n' >"$SB/etc/pandora/deploy.env"
  make_tree "$T/v1" v1.0.0 3
  cp -a "$T/v1/bin" "$SB/opt/pandora/"
  cp "$T/v1/deploy/"{bootstrap.sh,configure-app-role.sql,psql.sh,healthcheck.sh} "$SB/opt/pandora/deploy/"
  # 装着的备份脚本（像 12-19 之前的那样抢不到维护锁就失败）：只认 --local-only；backup_fail 在时失败。
  # 记下当时的变更标记，以及环境里有没有漏进来的变量
  cat >"$SB/opt/pandora/deploy/backup-postgres.sh" <<FAKEBACKUP
#!/usr/bin/env bash
cp "$T/sb/var/lib/pandora-upgrade/change-in-progress" "$T/marker-seen" 2>/dev/null || true
[ "\$*" = --local-only ] || { echo "backup-args \$*" >>"$T/order.log"; exit 1; }
[ -z "\${PANDORA_UPGRADE_SANDBOX:-}" ] || { echo backup-env >>"$T/order.log"; exit 1; }
lock="$T/sb/run/pandora-maintenance/database-maintenance.lock"
[ ! -f "\$lock" ] || flock -n "\$lock" true || { echo backup-locked >>"$T/order.log"; exit 1; }
[ ! -f "$T/backup_fail" ] && echo backup >>"$T/order.log"
FAKEBACKUP
  chmod 0755 "$SB/opt/pandora/deploy/backup-postgres.sh"
  echo "only-on-host" >"$SB/opt/pandora/deploy/update-geoip.sh"
  cp "$T/v1/pdnd-dist/"* "$SB/opt/pandora/pdnd-dist/"
  # 旧安装留下的宽权限：升级、回滚之后都要收回
  chmod 0777 "$SB/opt/pandora/pdnd-dist"; chmod 0666 "$SB/opt/pandora/pdnd-dist/"*
  cp "$T/v1/deploy/release-artifact.env" "$SB/opt/pandora/release.env"
  # 库：v1 的 install.sh 迁到 3，账都记上了
  printf '1 1\n2 2\n3 3\n' >"$T/db"; echo 3 >"$T/db.seq"
  awk '{ printf "%s %s ", $1, $2; system("printf m" $2 " | sha256sum | cut -c1-64") }' "$T/db" >"$T/ledger"
  # install.sh 装 v1 时留下的安装记录
  cp "$T/v1/SHA256SUMS" "$SB/opt/pandora/install.sha256"
  touch "$T/running"
  echo 10 >"$T/online"
}
# 现在装着的那一版的发布目录（install 出事时回滚用的包，生产上 upgrade.sh 自己下载）：$T 下版本号相同、程序逐字节相同的那个
installed_tree() {
  local d v
  v="$(sed -n 's/^PANDORA_RELEASE_VERSION=//p' "$SB/opt/pandora/release.env" 2>/dev/null)"
  for d in "$T"/*/; do
    d="${d%/}"
    [ -f "$d/deploy/release-artifact.env" ] && [ -f "$d/bin/pandora" ] || continue
    grep -qx "PANDORA_RELEASE_VERSION=$v" "$d/deploy/release-artifact.env" || continue
    cmp -s "$d/bin/pandora" "$SB/opt/pandora/bin/pandora" && { printf '%s\n' "$d"; return 0; }
  done
}
# 稳定检查缩到 2 秒；成功时起的后台检测定时器由假 systemd-run 记下（monitor_once 按 id 手动跑）；回滚包缺省是现在装着的那一版
run() {
  local rc=0
  env PATH="$T/bin:$PATH" PANDORA_UPGRADE_SANDBOX="$SB" PANDORA_UPGRADE_WATCH_SECONDS=2 PANDORA_UPGRADE_WATCH_INTERVAL=1 \
    PANDORA_UPGRADE_PREV_TREE="$(installed_tree)" \
    "$@" >"$T/out" 2>&1 || rc=$?
  return "$rc"
}
upgrade_to() { local tree="$1"; shift; run PANDORA_UPGRADE_TREE="$tree" "$@" bash "$UP" upgrade; }
# 后台检测：最近一次起的定时器的 id；按它跑一次取样（定时器每分钟调的那条命令）
monitor_id() { sed -n 's/.* monitor \([^ ]*\)$/\1/p' "$T/monitor-run.log" 2>/dev/null | tail -n 1; }
monitor_once() { local id="$1"; shift; run "$@" bash "$UP" monitor "$id"; }
db_top() { awk '$2 > m { m = $2 } END { print m + 0 }' "$T/db"; }
# 别的程序（不经账表）在库上执行一个迁移 / 退掉最高的那个：goose 行照样加、删，账不动
foreign_up() { local id; id=$(( $(cat "$T/db.seq") + 1 )); echo "$id" >"$T/db.seq"; echo "$id $1" >>"$T/db"; }
foreign_down() { awk -v v="$1" '$2 != v' "$T/db" >"$T/db.t"; mv "$T/db.t" "$T/db"; }
bin_max() { sed -n 's/^# MAX=\([0-9]*\).*/\1/p' "$SB/opt/pandora/bin/pandora"; }
unchanged() {
  [ "$(bin_max)" = 3 ] || fail "$1: 程序被换了"
  [ "$(db_top)" = 3 ] || fail "$1: 迁移变了 $(db_top)"
  [ -f "$SB/opt/pandora/pdnd-dist/manifest-v1.0.0" ] || fail "$1: pdnd-dist 变了"
  [ -f "$T/running" ] || fail "$1: 服务被停了"
  ! grep -qx stop "$T/order.log" 2>/dev/null || fail "$1: 不该停服务"
}
# 现在的冻结号（放行时交给 PANDORA_UPGRADE_UNFREEZE）
freeze_id() { sed -n 's/^id=//p' "$SB/var/lib/pandora-upgrade/freeze" 2>/dev/null; }
hist_has() { grep -F -- "$1" "$SB/var/lib/pandora-upgrade/history" >/dev/null; }
