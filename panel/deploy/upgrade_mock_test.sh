#!/usr/bin/env bash
# upgrade.sh 桩测试：PANDORA_UPGRADE_SANDBOX 下造 /opt/pandora 与 /etc/pandora，PATH 前放假的 systemctl、curl、runuser；
# 假 pandora 按文本文件当 goose_db_version（每行「id 版本」）与账表，假 psql.sh 读同一个文件。
# 覆盖：1 正常升级 2 迁移线不符拒绝 3 降级拒绝 4 备份失败不动程序 5 新版不健康自动回滚（退迁移、换回文件）
#       （1、5 另核 pdnd-dist 收紧到 0755 / 0644）6 迁移中途失败自动回滚 7 观察窗口里崩溃重启自动回滚 8 手动回滚要确认才退迁移 9 升级前不健康拒绝 10 快照只留 3 个
#       11 新包改了只有 install.sh 才装的文件（单元、geoip）拒绝 12 没有 install.sh 的安装记录拒绝
#       13 快照之后用 install.sh 升过，手动回滚拒绝并给出 install 的命令；status 标出这个快照要走 install
#       14 旧格式快照（没记 INSTALL_RECORD）之后用 install.sh 升过：同样拒绝；从没有过记录的照常回滚
#       15 install 回到旧版：没确认不退迁移、什么都不动；确认后备份 → 停服 → 当前程序退迁移 → 旧版 install.sh，记录换成旧版的
#       16 install 装改了单元的新版：不退迁移、跑新版 install.sh；之后同一组单元的版本 upgrade.sh 照常升
#       17 install 回到不写记录的旧版（P4 之前的发布包）：给不出对账结论要确认变量；记录留在「安装中」，下一次 upgrade
#          拒绝；install 新版后恢复
#       18 P4 之前装的机器（没有记录、旧格式快照）第一次 install 中途失败：status 标「安装中」，rollback 拒绝
#       19–23 迁移对账（RUNBOOK 第 23 章；对账本身的判定由 db/migrations 的 Go 用例在真 PG 上测，这里测脚本怎么调
#       migrate verify、怎么认结论）：19 同号不同内容拒绝、确认变量放不过 20 没有账（P4b 之前迁的库）要确认变量（设错拒绝、
#       设对放行，之后不再要）21 别的程序在库上执行过迁移（换回我们的程序后）、或退掉重跑过 22 手动回滚：当前程序对不上、
#       给不出结论、快照里的程序对不上或给不出结论、库比快照还低、程序的 migrate --help 执行出错 23 install 回旧版：当前程序与
#       目标版本都要对上（帮助执行出错不算旧程序），包里的清单要与程序逐字节一致，带清单的程序必须认识 verify
#       24、25 rollback / install 旧版本时迁移守卫拒绝退：提示 install 当前版本起服务、不提恢复升级前的备份；照做服务起回来，
#       守卫放行后 install 旧版本（确认退迁移）回到 v1
#       26 install 前定 80/443 归谁（PANDORA_SKIP_NGINX）：主机上没有 nginx、环境变量与 deploy.env 都没定时拒绝且什么都不动；
#       环境变量或 deploy.env 定了照常 install 并把值交给 install.sh；不认的值拒绝；主机上有 nginx 时不定也照常；
#       26c 定了 1、目标版本的 install.sh 不认这个开关（会装 nginx、开 80/443）时拒绝且什么都不动，定了 0 或没定时照常
#       27 只换程序的回滚（新版的 release.env 写明快照那一版验证过）：手动回滚不退迁移、不要确认；带确认变量照旧退；
#          自动回滚同样只换程序，迁移没跑完时照旧退；写的是别的版本照旧要确认；之后旧程序不认识库里的迁移，再往回退
#          在停服之前拒绝；再升回新版照常
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
UP="$HERE/upgrade.sh"
T="$(mktemp -d)"
trap 'rm -rf -- "$T"' EXIT
fail() { printf 'upgrade mock: FAIL %s\n' "$*" >&2; [ ! -f "$T/out" ] || tail -n 30 "$T/out" >&2; exit 1; }

mkdir -p "$T/bin"
cat >"$T/bin/systemctl" <<EOF
#!/usr/bin/env bash
# 假 systemctl：服务在跑 = \$T/running 存在；NRestarts 在装着的程序带 CRASHLOOP 时每查一次加一
printf '%s\n' "\$*" >>"$T/ops.log"
case "\$1" in
  start)
    if [ "\$2" = pandora-backup.service ]; then [ ! -f "$T/backup_fail" ] && echo backup >>"$T/order.log" && exit 0; exit 1; fi
    echo start >>"$T/order.log"; touch "$T/running" ;;
  stop) echo stop >>"$T/order.log"; rm -f "$T/running" ;;
  is-active) [ -f "$T/running" ] ;;
  show)
    case "\$*" in
      *Result*) [ -f "$T/backup_fail" ] && echo failed || echo success ;;
      *NRestarts*)
        if grep -q CRASHLOOP "$T/sb/opt/pandora/bin/pandora" && [ -f "$T/running" ]; then
          n=\$(cat "$T/restarts" 2>/dev/null || echo 0); echo \$((n + 1)) >"$T/restarts"; echo \$((n + 1))
        else echo 0; fi ;;
    esac ;;
esac
EOF
cat >"$T/bin/curl" <<EOF
#!/usr/bin/env bash
# 假 curl：只答 readyz；服务没在跑回 000，装着的程序带 BROKEN 回 503
if [ ! -f "$T/running" ]; then printf 000; elif grep -q BROKEN "$T/sb/opt/pandora/bin/pandora"; then printf 503; else printf 200; fi
EOF
cat >"$T/bin/runuser" <<'EOF'
#!/usr/bin/env bash
# 假 runuser -u pandora -- cmd …：直接跑，并核对迁移连接串只在环境里
[ "$1 $2 $3" = "-u pandora --" ] || { echo "bad runuser args: $*" >&2; exit 9; }
[ "${PANDORA_DATABASE_MIGRATION_URL:-}" = postgres://pandora_owner:test-only@127.0.0.1/pandora ] || { echo 'no migration url' >&2; exit 9; }
shift 3; exec "$@"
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
#   DOWNGUARD=n 时 $T/guard 在就拒绝退迁移 n（像 00204 的 Down 守卫：已退掉的照常记账，停在 n）。
#   verify 同真程序：结论打在 stdout，非零退出时再往 stderr 打一行错误
cat >"$T/fakepandora.sh" <<'FAKE'
self="$1"; shift
T='__T__'
hdr="$(head -n 2 "$self")"
max=$(sed -n 's/.*MAX=\([0-9]*\).*/\1/p' <<<"$hdr"); failat=$(sed -n 's/.*FAILAT=\([0-9]*\).*/\1/p' <<<"$hdr")
skip=$(sed -n 's/.*SKIP=\([0-9]*\).*/\1/p' <<<"$hdr"); theirs=$(sed -n 's/.*THEIRS=\([0-9]*\).*/\1/p' <<<"$hdr")
guard=$(sed -n 's/.*DOWNGUARD=\([0-9]*\).*/\1/p' <<<"$hdr")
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
  *"max(version_id)"*) awk '\$2 > m { m = \$2 } END { print m + 0 }' "$T/db" ;;
  *"version_id <= "*) n=\$(printf '%s' "\$*" | sed -n 's/.*version_id <= \([0-9]*\).*/\1/p'); awk -v n="\$n" '\$2 <= n' "$T/db" | grep -c . || true ;;
  *"count(DISTINCT"*) grep -c . "$T/db" || true ;;
  *) exit 9 ;;
esac
EOF
chmod 0755 "$T/psql.sh"

SB="$T/sb"
reset() {
  rm -rf "$SB" "$T"/{db,db.seq,ledger,verify.log,running,restarts,backup_fail,guard,order.log,ops.log,out,install-env.log}
  mkdir -p "$SB/etc/pandora" "$SB/opt/pandora/deploy" "$SB/opt/pandora/pdnd-dist"
  : >"$SB/etc/pandora/config.yaml"
  printf 'PANDORA_DATABASE_URL=postgres://pandora_app:x@127.0.0.1/pandora\n' >"$SB/etc/pandora/secrets.env"
  printf 'POSTGRES_PORT=5432\nPANDORA_DATABASE_MIGRATION_URL=postgres://pandora_owner:test-only@127.0.0.1/pandora\n' >"$SB/etc/pandora/deploy.env"
  make_tree "$T/v1" v1.0.0 3
  cp -a "$T/v1/bin" "$SB/opt/pandora/"
  cp "$T/v1/deploy/"{bootstrap.sh,configure-app-role.sql,psql.sh,healthcheck.sh} "$SB/opt/pandora/deploy/"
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
}
run() {
  local rc=0
  env PATH="$T/bin:$PATH" PANDORA_UPGRADE_SANDBOX="$SB" PANDORA_UPGRADE_WATCH_SECONDS=2 PANDORA_UPGRADE_WATCH_INTERVAL=1 \
    "$@" >"$T/out" 2>&1 || rc=$?
  return "$rc"
}
upgrade_to() { local tree="$1"; shift; run PANDORA_UPGRADE_TREE="$tree" "$@" bash "$UP" upgrade; }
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
hist_has() { grep -F -- "$1" "$SB/var/lib/pandora-upgrade/history" >/dev/null; }

# 1. 正常升级：先备份再停服务，迁移 3 → 5，文件换成新版，留快照与历史
reset
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '1: 正常升级应成功'
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] || fail "1: 程序或迁移不对 bin=$(bin_max) db=$(db_top)"
[ -f "$SB/opt/pandora/pdnd-dist/manifest-v2.0.0" ] && [ ! -f "$SB/opt/pandora/pdnd-dist/manifest-v1.0.0" ] || fail '1: pdnd-dist 没整体换掉'
dist_tight() { [ "$(stat -c %a "$SB/opt/pandora/pdnd-dist")" = 755 ] && ! find "$SB/opt/pandora/pdnd-dist" -type f ! -perm 0644 | grep -q .; }
dist_tight || fail '1: pdnd-dist 没收紧到 0755 / 0644'
grep -q 'v2.0.0' "$SB/opt/pandora/deploy/configure-app-role.sql" || fail '1: 收权限脚本没换'
[ "$(cat "$SB/opt/pandora/deploy/update-geoip.sh")" = only-on-host ] || fail '1: 不在发布包里的主机文件不该动'
grep -qx 'PANDORA_RELEASE_VERSION=v2.0.0' "$SB/opt/pandora/release.env" || fail '1: release.env 没更新'
[ "$(tr '\n' ' ' <"$T/order.log")" = 'backup stop grants v2.0.0 start ' ] || fail "1: 顺序不对：$(tr '\n' ' ' <"$T/order.log")"
hist_has $'upgrade\tv1.0.0' && hist_has $'\tok' || fail '1: 历史没记成功'
ls "$SB/var/lib/pandora-upgrade/snapshots/"*/snapshot.env >/dev/null || fail '1: 没留快照'
grep -qx 'DB_VERSION=3' "$SB"/var/lib/pandora-upgrade/snapshots/*/snapshot.env || fail '1: 快照没记升级前的迁移版本'
grep -qx 'verify 0  v2' "$T/verify.log" || fail "1: 停服前应先让新程序对账：$(cat "$T/verify.log" 2>/dev/null)"
[ "$(awk '{ print $2 }' "$T/ledger" | tr '\n' ' ')" = '1 2 3 4 5 ' ] || fail "1: 新执行的迁移应记账：$(cat "$T/ledger")"

# 2. 库里有新程序不认识的迁移（另一条代码线）：拒绝，什么都不动，也不备份
reset
foreign_up 4
make_tree "$T/v2" v2.0.0 5 SKIP=4
if upgrade_to "$T/v2"; then fail '2: 迁移线不符应失败'; fi
grep -q '不是同一条迁移线' "$T/out" || fail '2: 应说明迁移线不符'
foreign_down 4; unchanged 2
! grep -qx backup "$T/order.log" 2>/dev/null || fail '2: 不该备份'

# 3. 降级：拒绝
reset
make_tree "$T/v0" v0.9.0 2
if upgrade_to "$T/v0"; then fail '3: 降级应失败'; fi
grep -q '这是降级' "$T/out" || fail '3: 应说明是降级'
unchanged 3

# 4. 备份失败：不停服务、不换程序
reset
make_tree "$T/v2" v2.0.0 5
touch "$T/backup_fail"
if upgrade_to "$T/v2"; then fail '4: 备份失败应失败'; fi
grep -q '备份失败' "$T/out" || fail '4: 应说明备份失败'
unchanged 4

# 5. 新版起来后 readyz 503：自动回滚，迁移退回 3，程序与 pdnd-dist 换回，服务在跑，退出码 2
reset
make_tree "$T/v2" v2.0.0 5 BROKEN
rc=0; upgrade_to "$T/v2" || rc=$?
[ "$rc" = 2 ] || fail "5: 自动回滚后退出码应为 2，得到 $rc"
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] || fail "5: 没回到 v1 bin=$(bin_max) db=$(db_top)"
[ -f "$SB/opt/pandora/pdnd-dist/manifest-v1.0.0" ] && [ ! -f "$SB/opt/pandora/pdnd-dist/manifest-v2.0.0" ] || fail '5: pdnd-dist 没换回'
grep -q -- '-- v1.0.0' "$SB/opt/pandora/deploy/configure-app-role.sql" || fail '5: 收权限脚本没换回'
[ -f "$T/running" ] || fail '5: 回滚后服务应在跑'
dist_tight || fail '5: 回滚换回的 pdnd-dist 也要收紧'
grep -q 'grants v1.0.0' "$T/order.log" || fail '5: 回滚后应以旧脚本收权限'
hist_has 'auto rollback' && hist_has $'auto-rollback\tv2.0.0' || fail '5: 历史没记自动回滚'

# 6. 迁移跑到 5 之前失败（4 已执行）：自动回滚把 4 退掉
reset
make_tree "$T/v2" v2.0.0 5 FAILAT=5
rc=0; upgrade_to "$T/v2" || rc=$?
[ "$rc" = 2 ] || fail "6: 应自动回滚，退出码 $rc"
grep -q '迁移失败' "$T/out" || fail '6: 应说明迁移失败'
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] || fail "6: 没回到 v1 bin=$(bin_max) db=$(db_top)"

# 7. 观察窗口里服务被 systemd 重启：自动回滚
reset
make_tree "$T/v2" v2.0.0 5 CRASHLOOP
rc=0; upgrade_to "$T/v2" || rc=$?
[ "$rc" = 2 ] || fail "7: 应自动回滚，退出码 $rc"
grep -q 'NRestarts' "$T/out" || fail '7: 应说明重启过'
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] || fail "7: 没回到 v1"

# 8. 手动回滚：要退迁移时没确认就拒绝且不停服务；确认后回到 v1
reset
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '8: 升级应成功'
: >"$T/order.log"
if run bash "$UP" rollback; then fail '8: 没确认应拒绝'; fi
grep -q 'PANDORA_UPGRADE_CONFIRM_DOWN=1' "$T/out" || fail '8: 应提示确认变量'
[ "$(db_top)" = 5 ] && [ -f "$T/running" ] && ! grep -qx stop "$T/order.log" || fail '8: 没确认时不该动'
run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback || fail '8: 确认后应成功'
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] && [ -f "$T/running" ] || fail "8: 没回到 v1 bin=$(bin_max) db=$(db_top)"
hist_has $'rollback\tv2.0.0' || fail '8: 历史没记回滚'

# 9. 升级前就不健康：拒绝；FORCE 才升
reset
rm -f "$T/running"
make_tree "$T/v2" v2.0.0 5
if upgrade_to "$T/v2"; then fail '9: 不健康时应拒绝'; fi
grep -q 'PANDORA_UPGRADE_FORCE=1' "$T/out" || fail '9: 应提示 FORCE'
[ "$(bin_max)" = 3 ] || fail '9: 不该换程序'
upgrade_to "$T/v2" PANDORA_UPGRADE_FORCE=1 || fail '9: FORCE 后应成功'

# 10. 快照只留最近 3 个
reset
for v in 4 5 6 7; do
  make_tree "$T/v$v" "v$v.0.0" "$v"
  upgrade_to "$T/v$v" || fail "10: 升级到 v$v 应成功"
  sleep 1
done
[ "$(ls "$SB/var/lib/pandora-upgrade/snapshots" | wc -l)" = 3 ] || fail "10: 快照个数 $(ls "$SB/var/lib/pandora-upgrade/snapshots" | wc -l)"
run bash "$UP" status || fail '10: status 应成功'
grep -q '迁移：7' "$T/out" || fail '10: status 应显示迁移 7'

# 11. 新包改了 pandora-serve.service、多了一份 geoip：拒绝并列出这两个文件，什么都不动、不备份
reset
make_tree "$T/v2" v2.0.0 5 UNIT2 GEO6
if upgrade_to "$T/v2"; then fail '11: 改了单元与 geoip 应拒绝'; fi
grep -q 'deploy/systemd/pandora-serve.service geoip/ip2region_v6.xdb' "$T/out" || fail '11: 应列出变了的文件'
grep -q '请走 install：面板机上 upgrade.sh install' "$T/out" || fail '11: 应提示走 install'
unchanged 11
! grep -qx backup "$T/order.log" 2>/dev/null || fail '11: 不该备份'
[ ! -d "$SB/var/lib/pandora-upgrade/snapshots" ] || [ -z "$(ls "$SB/var/lib/pandora-upgrade/snapshots")" ] || fail '11: 不该留快照'

# 12. 没有 install.sh 的安装记录（它写记录之前装的机器）：拒绝，提示这次用 install.sh
reset
rm -f "$SB/opt/pandora/install.sha256"
make_tree "$T/v2" v2.0.0 5
if upgrade_to "$T/v2"; then fail '12: 没有安装记录应拒绝'; fi
grep -q '没有 install.sh 的安装记录' "$T/out" || fail '12: 应说明缺安装记录'
unchanged 12

# 13. 升到 v2 之后又用 install.sh 升过（安装记录变了）：回到 v2 之前的快照会和新单元对不上，拒绝，什么都不动
reset
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '13: 升级应成功'
make_tree "$T/v3" v3.0.0 5 UNIT2
cp "$T/v3/SHA256SUMS" "$SB/opt/pandora/install.sha256"
: >"$T/order.log"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '13: install.sh 之后的手动回滚应拒绝'; fi
grep -q '之后用 install.sh 升过' "$T/out" || fail '13: 应说明快照之后用 install.sh 升过'
grep -q 'upgrade.sh install v1.0.0' "$T/out" || fail '13: 应给出回到 v1.0.0 的 install 命令'
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] && [ -f "$T/running" ] && ! grep -qx stop "$T/order.log" || fail '13: 不该动'
run bash "$UP" status || fail '13: status 应成功'
grep -q '回去要走 install' "$T/out" || fail '13: status 应标出这个快照要走 install'

# 14. 旧格式快照（P4 之前的 upgrade.sh 留的，没有 INSTALL_RECORD 行）：之后用 install.sh 升过就拒绝；
#     机器上从来没有安装记录（快照与现在都是 none）照常回滚
reset
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '14: 升级应成功'
sed -i '/^INSTALL_RECORD=/d' "$SB"/var/lib/pandora-upgrade/snapshots/*/snapshot.env
cp "$T/v3/SHA256SUMS" "$SB/opt/pandora/install.sha256"
: >"$T/order.log"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '14: 旧格式快照之后用 install.sh 升过，手动回滚应拒绝'; fi
grep -q '之后用 install.sh 升过' "$T/out" || fail '14: 应说明快照之后用 install.sh 升过'
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] && [ -f "$T/running" ] && ! grep -qx stop "$T/order.log" || fail '14: 不该动'
rm -f "$SB/opt/pandora/install.sha256"
run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback || fail '14: 从没有安装记录时旧格式快照应照常回滚'
[ "$(bin_max)" = 3 ] && [ "$(db_top)" = 3 ] || fail "14: 没回到 v1 bin=$(bin_max) db=$(db_top)"

# 15. install 回到旧版（13 的局面：v2 经 upgrade.sh、之后 install.sh 换了单元）：没确认拒绝、什么都不动、不备份；
#     确认后先备份，停服，用当前程序（认识 5）把迁移退到 3，再跑 v1 的 install.sh，安装记录换成 v1 的
reset
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '15: 升级应成功'
cp "$T/v3/SHA256SUMS" "$SB/opt/pandora/install.sha256"
: >"$T/order.log"
if run PANDORA_UPGRADE_TREE="$T/v1" bash "$UP" install; then fail '15: 要退迁移没确认应拒绝'; fi
grep -q 'PANDORA_UPGRADE_CONFIRM_DOWN=1' "$T/out" || fail '15: 应提示确认变量'
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] && [ -f "$T/running" ] && [ ! -s "$T/order.log" ] || fail '15: 没确认时不该动、不该备份'
run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install || fail '15: 确认后 install 应成功'
[ "$(bin_max)" = 3 ] && [ "$(db_top)" = 3 ] && [ -f "$T/running" ] || fail "15: 没回到 v1 bin=$(bin_max) db=$(db_top)"
[ "$(tr '\n' ' ' <"$T/order.log")" = 'backup stop install v1.0.0 ' ] || fail "15: 顺序不对：$(tr '\n' ' ' <"$T/order.log")"
cmp -s "$T/v1/SHA256SUMS" "$SB/opt/pandora/install.sha256" || fail '15: 安装记录应换成 v1 的'
hist_has $'install\tv2.0.0' || fail '15: 历史没记 install'
upgrade_to "$T/v2" || fail '15: install 回来之后，同一组单元的版本 upgrade.sh 应照常升'

# 16. install 装改了单元的新版：迁移只往上走、不停服退迁移；之后同一组单元的版本 upgrade.sh 照常升
reset
make_tree "$T/v3" v3.0.0 5 UNIT2
: >"$T/order.log"
run PANDORA_UPGRADE_TREE="$T/v3" bash "$UP" install || fail '16: install 新版应成功'
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] || fail "16: 没装上 v3 bin=$(bin_max) db=$(db_top)"
[ "$(tr '\n' ' ' <"$T/order.log")" = 'backup install v3.0.0 ' ] || fail "16: 顺序不对：$(tr '\n' ' ' <"$T/order.log")"
make_tree "$T/v4" v4.0.0 6 UNIT2
upgrade_to "$T/v4" || fail '16: 单元没再变，upgrade.sh 应照常升'

# 17. install 回到 P4 之前的发布包（它的 install.sh 既不作废也不写记录）：upgrade.sh install 自己先写「安装中」，
#     不然记录停在 v3，之后单元与 v3 相同的 v4 会被 upgrade.sh 放过、新程序跑在 v1 的单元上
#     P4 之前的程序也给不出对账结论：没有 PANDORA_MIGRATIONS_VERIFIED=<库里的版本> 拒绝
reset
make_tree "$T/v1" v1.0.0 3 NOVERIFY
sed -i '/install.sha256/d' "$T/v1/deploy/install.sh"
(cd "$T/v1" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
make_tree "$T/v3" v3.0.0 5 UNIT2
run PANDORA_UPGRADE_TREE="$T/v3" bash "$UP" install || fail '17: install v3 应成功'
cmp -s "$T/v3/SHA256SUMS" "$SB/opt/pandora/install.sha256" || fail '17: 安装记录应是 v3 的'
: >"$T/order.log"
if run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install; then fail '17: 旧版给不出迁移清单、没确认应拒绝'; fi
grep -q 'PANDORA_MIGRATIONS_VERIFIED=5' "$T/out" || fail '17: 应提示确认变量'
[ "$(db_top)" = 5 ] && [ ! -s "$T/order.log" ] || fail '17: 拒绝时不该动、不该备份'
run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" install || fail '17: install 回 v1 应成功'
[ "$(bin_max)" = 3 ] && [ "$(db_top)" = 3 ] || fail "17: 没回到 v1 bin=$(bin_max) db=$(db_top)"
[ "$(cat "$SB/opt/pandora/install.sha256")" = incomplete ] || fail '17: 回到不写记录的旧版后，记录应是「安装中」'
grep -q '记录留在「安装中」' "$T/out" || fail '17: 应提示记录留在「安装中」'
run bash "$UP" status || fail '17: status 应成功'
grep -q '安装记录：安装中' "$T/out" || fail '17: status 应显示安装中'
make_tree "$T/v4" v4.0.0 6 UNIT2
: >"$T/order.log"
if upgrade_to "$T/v4"; then fail '17: 记录是「安装中」时 upgrade 应拒绝'; fi
grep -q '安装记录是「安装中」' "$T/out" && grep -q '请走 install：面板机上 upgrade.sh install' "$T/out" || fail '17: 应说明安装中并给出 install 命令'
unchanged 17
run PANDORA_UPGRADE_TREE="$T/v4" bash "$UP" install || fail '17: install v4 应成功'
cmp -s "$T/v4/SHA256SUMS" "$SB/opt/pandora/install.sha256" || fail '17: install v4 后记录应是 v4 的'

# 18. P4 之前装的机器：没有记录、快照是旧格式（none 对 none）。第一次 install v3 换了程序、单元、迁移后失败：
#     只删记录的话还是 none，会判成能 rollback（v1 的程序配 v3 的单元）；「安装中」让 status 标出、rollback 拒绝
reset
make_tree "$T/v2" v2.0.0 4
upgrade_to "$T/v2" || fail '18: 升级应成功'
sed -i '/^INSTALL_RECORD=/d' "$SB"/var/lib/pandora-upgrade/snapshots/*/snapshot.env
rm -f "$SB/opt/pandora/install.sha256"
make_tree "$T/v3" v3.0.0 5 UNIT2
sed -i 's#^cp "\$root/SHA256SUMS".*#exit 1#' "$T/v3/deploy/install.sh"
(cd "$T/v3" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
if run PANDORA_UPGRADE_TREE="$T/v3" bash "$UP" install; then fail '18: v3 的 install.sh 退 1，install 应失败'; fi
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] || fail "18: 场景前提不对 bin=$(bin_max) db=$(db_top)"
[ "$(cat "$SB/opt/pandora/install.sha256")" = incomplete ] || fail '18: install 失败后记录应是「安装中」'
run bash "$UP" status || fail '18: status 应成功'
grep -q '安装记录：安装中' "$T/out" || fail '18: status 应显示安装中'
! grep -q '能 rollback' "$T/out" && grep -q '回去要走 install' "$T/out" || fail '18: status 不该把快照标成能 rollback'
: >"$T/order.log"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '18: 安装中时 rollback 应拒绝'; fi
grep -q '安装记录是「安装中」' "$T/out" && grep -q 'upgrade.sh install v1.0.0' "$T/out" || fail '18: 应说明安装中并给出回到 v1 的 install 命令'
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] && [ -f "$T/running" ] && ! grep -qx stop "$T/order.log" || fail '18: 不该动'

# 19–23 迁移对账（RUNBOOK 第 23 章）。nothing_done <用例>：没停服、没备份
nothing_done() {
  [ -f "$T/running" ] && ! grep -qxE 'stop|backup' "$T/order.log" 2>/dev/null || fail "$1: 不该停服务、不该备份"
}
ledger_has() { awk -v v="$1" '$2 == v { f = 1 } END { exit !f }' "$T/ledger"; }

# 19. 新版的迁移 3 与库里那一份（账上记的）不同：拒绝、逐行列出 3、指向第 23 章，确认变量也放不过；不改任何东西
reset
make_tree "$T/v2" v2.0.0 5 THEIRS=3
if upgrade_to "$T/v2"; then fail '19: 同号不同内容应拒绝'; fi
grep -q '版本 3（goose 行 id 3）：账上的内容不同' "$T/out" && grep -q 'mismatch' "$T/out" \
  && grep -q 'RUNBOOK 第 23 章' "$T/out" && grep -q '不要手工改 goose_db_version' "$T/out" || fail '19: 应列出 3 并指向 RUNBOOK'
unchanged 19; nothing_done 19
if upgrade_to "$T/v2" PANDORA_MIGRATIONS_VERIFIED=3; then fail '19: 确认变量放不过同号不同内容'; fi
unchanged 19b; nothing_done 19b
grep -q '^verify 0 3 v2$' "$T/verify.log" || fail "19: 确认变量应交给新程序的 verify：$(cat "$T/verify.log")"

# 20. P4b 之前迁的库（没有账）：拒绝并提示确认变量；设错拒绝；设对放行，补记之后的升级不再要确认
reset
: >"$T/ledger"
make_tree "$T/v2" v2.0.0 5
if upgrade_to "$T/v2"; then fail '20: 没有账应拒绝'; fi
grep -q 'needs-confirmation 3' "$T/out" && grep -q 'PANDORA_MIGRATIONS_VERIFIED=3 重跑' "$T/out" || fail '20: 应提示确认变量'
unchanged 20; nothing_done 20
if upgrade_to "$T/v2" PANDORA_MIGRATIONS_VERIFIED=2; then fail '20: 确认变量设错应拒绝'; fi
unchanged 20b
upgrade_to "$T/v2" PANDORA_MIGRATIONS_VERIFIED=3 || fail '20: 设对确认变量应放行'
[ "$(db_top)" = 5 ] && ledger_has 1 && ledger_has 5 || fail "20: 放行后应升到 5、账补全：$(cat "$T/ledger")"
make_tree "$T/v3" v3.0.0 6
upgrade_to "$T/v3" || fail '20: 补记之后的升级不该再要确认'

# 21. 别人的程序在库上执行过迁移 4（之后换回我们的程序）：4 没有账，拒绝；设对确认变量才放行。
#     21b 别人的程序把 3 退掉又重跑（goose 行 id 变了，旧账行不再作证）：同样要确认
reset
foreign_up 4
make_tree "$T/v2" v2.0.0 5
if upgrade_to "$T/v2"; then fail '21: 没有账的 4 应拒绝'; fi
grep -q '版本 4（goose 行 id 4）：没有账' "$T/out" && grep -q 'needs-confirmation 4' "$T/out" || fail '21: 应列出 4'
[ "$(db_top)" = 4 ] && [ "$(bin_max)" = 3 ] || fail '21: 不该动'; nothing_done 21
upgrade_to "$T/v2" PANDORA_MIGRATIONS_VERIFIED=4 || fail '21: 设对确认变量应放行'
reset
foreign_down 3; foreign_up 3
make_tree "$T/v2" v2.0.0 5
if upgrade_to "$T/v2"; then fail '21b: 退掉重跑过的 3 应拒绝'; fi
grep -q '版本 3（goose 行 id 4）：没有账' "$T/out" || fail '21b: 应列出新的 goose 行'
unchanged 21b; nothing_done 21b

# 22. 手动回滚要退迁移：当前程序（别人换上的）的 5 对不上、给不出结论，都拒绝，确认变量放不过、什么都不动；
#     快照里的程序对不上拒绝、给不出结论要确认变量；库比快照还低拒绝
reset
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '22: 升级应成功'
snapbin="$(ls -d "$SB"/var/lib/pandora-upgrade/snapshots/*)/bin/pandora"
make_bin "$SB/opt/pandora/bin/pandora" 5 THEIRS=5
: >"$T/order.log"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" rollback; then fail '22: 当前程序的 5 不同应拒绝回滚'; fi
grep -q '版本 5（goose 行 id 5）：账上的内容不同' "$T/out" && grep -q '当前程序与库里已执行的迁移对不上' "$T/out" || fail '22: 应列出 5'
[ "$(db_top)" = 5 ] || fail '22: 不该退迁移'; nothing_done 22
make_bin "$SB/opt/pandora/bin/pandora" 5 NOVERIFY
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" rollback; then fail '22b: 当前程序给不出结论应拒绝回滚'; fi
grep -q '当前程序给不出对账结论' "$T/out" || fail '22b: 应说明当前程序给不出结论'
[ "$(db_top)" = 5 ] || fail '22b: 不该退迁移'; nothing_done 22b
make_bin "$SB/opt/pandora/bin/pandora" 5
make_bin "$snapbin" 3 THEIRS=2
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" rollback; then fail '22c: 快照里程序的 2 不同应拒绝'; fi
grep -q '版本 2（goose 行 id 2）：账上的内容不同' "$T/out" && grep -q '快照里的程序与库里已执行的迁移对不上' "$T/out" || fail '22c: 应列出 2'
grep -q '^verify 3 5 ' "$T/verify.log" || fail "22c: 快照里的程序应按 --upto 3 对账：$(cat "$T/verify.log")"
[ "$(db_top)" = 5 ] || fail '22c: 不该退迁移'; nothing_done 22c
make_bin "$snapbin" 3 NOVERIFY
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '22d: 快照里的程序给不出结论、没确认应拒绝'; fi
grep -q 'PANDORA_MIGRATIONS_VERIFIED=5' "$T/out" || fail '22d: 应提示确认变量'
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=3 bash "$UP" rollback; then fail '22d: 确认变量设错应拒绝'; fi
[ "$(db_top)" = 5 ] || fail '22d: 不该退迁移'; nothing_done 22d
run PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" rollback || fail '22d: 设对确认变量应能回滚'
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] || fail "22d: 没回到 v1 bin=$(bin_max) db=$(db_top)"
ledger_has 4 && fail '22d: 退掉的迁移的账应清掉'
# 22f（审查 R1）：快照里程序的 2 不同，设了确认变量也要拒绝（真程序在 stderr 多打一行，结论只从 stdout 读）
reset
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '22f: 升级应成功'
make_bin "$(ls -d "$SB"/var/lib/pandora-upgrade/snapshots/*)/bin/pandora" 3 THEIRS=2
: >"$T/order.log"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" rollback; then fail "22f: 快照里程序的 2 不同、设了确认变量也应拒绝 bin=$(bin_max) db=$(db_top)"; fi
grep -q 'mismatch' "$T/out" || fail '22f: 应说明 mismatch'
[ "$(db_top)" = 5 ] && [ "$(bin_max)" = 5 ] || fail '22f: 不该退迁移、换程序'; nothing_done 22f
reset
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '22e: 升级应成功'
foreign_down 5; foreign_down 4; foreign_down 3
: >"$T/order.log"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '22e: 库比快照低应拒绝'; fi
grep -q '比快照时的 3 还低' "$T/out" || fail '22e: 应说明库比快照低'
nothing_done 22e

# 22g 从 P4b 之前的版本（库里没有账）第一次升级，设对确认变量后新版起不来：同一次运行里的自动回滚不问快照里的旧程序
#     （问了它就停在服务已停：旧程序给不出结论，确认值 3 又不等于那时库里的 5），能把服务带回来；当前程序照样对账
reset
: >"$T/ledger"
make_bin "$SB/opt/pandora/bin/pandora" 3 NOVERIFY
make_tree "$T/v2" v2.0.0 5 BROKEN
rc=0; upgrade_to "$T/v2" PANDORA_MIGRATIONS_VERIFIED=3 || rc=$?
[ "$rc" = 2 ] || fail "22g: 应自动回滚、退出码 2，得到 $rc"
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] && [ -f "$T/running" ] || fail "22g: 服务没回到旧版 bin=$(bin_max) db=$(db_top)"
grep -q '^verify 0 3 pandora$' "$T/verify.log" && ! grep -q '^verify 3 ' "$T/verify.log" \
  || fail "22g: 自动回滚应只问当前程序、不问快照程序：$(cat "$T/verify.log")"
# 22h 手动 rollback 到同一个快照（库已在快照的版本，不用退迁移）仍要问快照里的程序：旧程序给不出结论，没设确认变量拒绝
: >"$T/order.log"
if run bash "$UP" rollback; then fail '22h: 手动回滚不退迁移也应问快照程序'; fi
grep -q '快照里的程序给不出对账结论' "$T/out" && grep -q 'PANDORA_MIGRATIONS_VERIFIED=3' "$T/out" || fail '22h: 应要求确认变量'
nothing_done 22h
run PANDORA_MIGRATIONS_VERIFIED=3 bash "$UP" rollback || fail '22h: 设对确认变量应能回滚'
# 22i 不退迁移的手动回滚，快照里的 P4b+ 程序 2 对不上：拒绝，确认变量放不过
reset
make_tree "$T/v2" v2.0.0 3
upgrade_to "$T/v2" || fail '22i: 升级应成功'
make_bin "$(ls -d "$SB"/var/lib/pandora-upgrade/snapshots/*)/bin/pandora" 3 THEIRS=2
: >"$T/order.log"
if run PANDORA_MIGRATIONS_VERIFIED=3 bash "$UP" rollback; then fail '22i: 快照程序对不上应拒绝'; fi
grep -q '版本 2（goose 行 id 2）：账上的内容不同' "$T/out" && grep -q '确认变量放不过' "$T/out" || fail '22i: 应列出 2'
nothing_done 22i
# 22j 快照里的程序 migrate --help 执行出错（退 126）：探测出错不等于「P4b 之前的程序」，拒绝，确认变量放不过
reset
make_tree "$T/v2" v2.0.0 3
upgrade_to "$T/v2" || fail '22j: 升级应成功'
make_bin "$(ls -d "$SB"/var/lib/pandora-upgrade/snapshots/*)/bin/pandora" 3 HELPFAIL
: >"$T/order.log"
if run PANDORA_MIGRATIONS_VERIFIED=3 bash "$UP" rollback; then fail '22j: 快照程序的帮助执行出错应拒绝'; fi
grep -q '快照里的程序的 pandora migrate --help 执行出错' "$T/out" && grep -q '确认变量放不过' "$T/out" || fail '22j: 应说明探测出错'
nothing_done 22j

# 23. install 回到旧版要退迁移：当前程序的 5 不同拒绝；目标版本的 2 不同也拒绝；包里的清单与程序不一致拒绝；
#     都不备份、不退迁移；全对上时一次 down --to 退到 3
reset
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '23: 升级应成功'
make_bin "$SB/opt/pandora/bin/pandora" 5 THEIRS=5
: >"$T/order.log"
if run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" install; then fail '23: 当前程序的 5 不同应拒绝'; fi
grep -q '版本 5（goose 行 id 5）：账上的内容不同' "$T/out" || fail '23: 应列出 5'
[ "$(db_top)" = 5 ] || fail '23: 不该退迁移'; nothing_done 23
make_bin "$SB/opt/pandora/bin/pandora" 5
make_tree "$T/v1x" v1.0.1 3 THEIRS=2
if run PANDORA_UPGRADE_TREE="$T/v1x" PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" install; then fail '23b: 目标版本的 2 不同应拒绝'; fi
grep -q '版本 2（goose 行 id 2）：账上的内容不同' "$T/out" || fail '23b: 应列出 2'
[ "$(db_top)" = 5 ] || fail '23b: 不该退迁移'; nothing_done 23b
# 23e（审查 R2）：同 23b，拒绝要发生在备份、停服、退迁移之前，不能等到目标版本的 install.sh 才拦
: >"$T/order.log"; : >"$T/ops.log"
if run PANDORA_UPGRADE_TREE="$T/v1x" PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" install; then fail '23e: 应拒绝'; fi
[ ! -s "$T/order.log" ] || fail "23e: 拒绝前做了：$(tr '\n' ' ' <"$T/order.log")"
[ "$(db_top)" = 5 ] || fail "23e: 拒绝前退了迁移 db=$(db_top)"; nothing_done 23e
make_tree "$T/v1y" v1.0.2 3
printf '1 00001_m1.sql %064d\n' 0 >"$T/v1y/deploy/MIGRATE-MANIFEST"
(cd "$T/v1y" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
if run PANDORA_UPGRADE_TREE="$T/v1y" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install; then fail '23c: 包里的清单与程序不一致应拒绝'; fi
grep -q 'deploy/MIGRATE-MANIFEST 与 bin/pandora 给出的迁移清单不一致' "$T/out" || fail '23c: 应说明清单不一致'
[ "$(db_top)" = 5 ] || fail '23c: 不该退迁移'; nothing_done 23c
# 23f 包里的程序认识 verify，却没带 MIGRATE-MANIFEST：拒绝（只有 P4b 之前的包可以没有）
rm -f "$T/v1y/deploy/MIGRATE-MANIFEST"
(cd "$T/v1y" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
if run PANDORA_UPGRADE_TREE="$T/v1y" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install; then fail '23f: 缺清单的 P4b+ 包应拒绝'; fi
grep -q '发布包缺 deploy/MIGRATE-MANIFEST' "$T/out" || fail '23f: 应说明缺清单'
[ "$(db_top)" = 5 ] || fail '23f: 不该退迁移'; nothing_done 23f
resum() { (cd "$1" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS); }
# 23g 目标版本的程序 migrate --help 执行出错：不当成 P4b 之前的程序，带不带清单都拒绝，确认变量放不过
make_tree "$T/v1z" v1.0.3 3 HELPFAIL
for c in 23g 23g-nomanifest; do
  [ "$c" = 23g ] || { rm -f "$T/v1z/deploy/MIGRATE-MANIFEST"; resum "$T/v1z"; }
  : >"$T/order.log"
  if run PANDORA_UPGRADE_TREE="$T/v1z" PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" install; then fail "$c: 帮助执行出错应拒绝"; fi
  grep -q 'pandora migrate --help 执行出错' "$T/out" && grep -q '确认变量放不过' "$T/out" || fail "$c: 应说明探测出错"
  [ "$(db_top)" = 5 ] || fail "$c: 不该退迁移"; nothing_done "$c"
done
# 23h 包里的清单比程序给出的多一个末尾空行：逐字节比、拒绝（命令替换会吞掉末尾换行，内层 install.sh 用 cmp 比，等退了库才拒）
make_tree "$T/v1n" v1.0.4 3
echo >>"$T/v1n/deploy/MIGRATE-MANIFEST"; resum "$T/v1n"
: >"$T/order.log"
if run PANDORA_UPGRADE_TREE="$T/v1n" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install; then fail '23h: 清单多一个末尾空行应拒绝'; fi
grep -q 'deploy/MIGRATE-MANIFEST 与 bin/pandora 给出的迁移清单不一致' "$T/out" || fail '23h: 应说明清单不一致'
[ "$(db_top)" = 5 ] || fail '23h: 不该退迁移'; nothing_done 23h
# 23i 包里带 MIGRATE-MANIFEST，程序却不认识 verify（清单恰好与它的输出相同）：发布包不对，拒绝，不走确认变量
make_tree "$T/v1o" v1.0.5 3 NOVERIFY
"$T/v1o/bin/pandora" migrate manifest >"$T/v1o/deploy/MIGRATE-MANIFEST"; resum "$T/v1o"
: >"$T/order.log"
if run PANDORA_UPGRADE_TREE="$T/v1o" PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=5 bash "$UP" install; then fail '23i: 带清单却不认识 verify 应拒绝'; fi
grep -q '发布包带 deploy/MIGRATE-MANIFEST，包里的程序却不认识 pandora migrate verify' "$T/out" || fail '23i: 应说明发布包不对'
[ "$(db_top)" = 5 ] || fail '23i: 不该退迁移'; nothing_done 23i
: >"$T/ops.log"
run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install || fail '23d: 都对上的 install 回 v1 应成功'
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] || fail '23d: 没回到 v1'
grep -q 'migrate down --to 3（从 5）' "$T/out" || fail '23d: 应一次 down --to 3'

# 24. 手动 rollback 退迁移时被守卫拒绝（像只恢复过核心备份后 3 天内退 00204）：服务已停、程序没换，
#     提示要给出 install 当前版本把服务起回来的命令、之后回到 v1 走 install，不能叫人恢复升级前的备份
reset
make_tree "$T/v2" v2.0.0 5 DOWNGUARD=4
upgrade_to "$T/v2" || fail '24: 升级应成功'
touch "$T/guard"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '24: 守卫拒绝时 rollback 应失败'; fi
[ "$(db_top)" = 4 ] && [ "$(bin_max)" = 5 ] && [ ! -f "$T/running" ] || fail "24: 场景前提不对 bin=$(bin_max) db=$(db_top)"
grep -q 'upgrade.sh install v2.0.0' "$T/out" || fail '24: 应给出 install 当前版本（v2.0.0）把服务起回来的命令'
grep -q 'upgrade.sh install v1.0.0' "$T/out" || fail '24: 应给出之后回到 v1.0.0 的 install 命令（rollback 会拒绝）'
! grep -q '或恢复升级前的备份' "$T/out" || fail '24: 不该叫人恢复升级前的备份'
run PANDORA_UPGRADE_TREE="$T/v2" bash "$UP" install || fail '24: install 当前版本应把服务起回来'
[ "$(db_top)" = 5 ] && [ "$(bin_max)" = 5 ] && [ -f "$T/running" ] || fail "24: install 当前版本后 bin=$(bin_max) db=$(db_top)"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '24: install 之后 rollback 应拒绝'; fi
grep -q '之后用 install.sh 升过' "$T/out" || fail '24: 应说明快照之后用 install.sh 升过'
rm -f "$T/guard"
run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install || fail '24: 守卫放行后 install 回 v1 应成功'
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] && [ -f "$T/running" ] || fail "24: 没回到 v1 bin=$(bin_max) db=$(db_top)"

# 25. install 回到旧版时被守卫拒绝：同样提示 install 当前版本起服务；照做起来，守卫放行后再 install 回 v1
reset
make_tree "$T/v2" v2.0.0 5 DOWNGUARD=4
upgrade_to "$T/v2" || fail '25: 升级应成功'
touch "$T/guard"
if run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install; then fail '25: 守卫拒绝时 install 回 v1 应失败'; fi
[ "$(db_top)" = 4 ] && [ "$(bin_max)" = 5 ] && [ ! -f "$T/running" ] || fail "25: 场景前提不对 bin=$(bin_max) db=$(db_top)"
grep -q 'upgrade.sh install v2.0.0' "$T/out" || fail '25: 应给出 install 当前版本（v2.0.0）把服务起回来的命令'
run PANDORA_UPGRADE_TREE="$T/v2" bash "$UP" install || fail '25: install 当前版本应把服务起回来'
[ "$(db_top)" = 5 ] && [ "$(bin_max)" = 5 ] && [ -f "$T/running" ] || fail "25: install 当前版本后 bin=$(bin_max) db=$(db_top)"
rm -f "$T/guard"
run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install || fail '25: 守卫放行后 install 回 v1 应成功'
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] && [ -f "$T/running" ] || fail "25: 没回到 v1 bin=$(bin_max) db=$(db_top)"

# 26. install 前定 80/443 归谁。主机上没有 nginx（PATH 里拿掉假 nginx 与 /usr/sbin）、环境变量与 deploy.env 都没定：
#     拒绝、提示 =1 与 =0 两种设法，不备份、不停服、不跑 install.sh、不动安装记录；定了（环境变量或 deploy.env）照常
#     install，值交给 install.sh（只认环境变量的旧版 install.sh 也照办）；1、0 以外的值拒绝；主机上有 nginx 时不定也照常
reset
mkdir -p "$T/nonginx"
for c in "$T/bin"/*; do [ "${c##*/}" = nginx ] || ln -sf "$c" "$T/nonginx/"; done
NONGINX="PATH=$T/nonginx:/usr/bin:/bin"
! env "$NONGINX" sh -c 'command -v nginx' >/dev/null || fail "26: 前提不成立，$NONGINX 里找得到 nginx"
rec_before="$(sha256sum <"$SB/opt/pandora/install.sha256")"
: >"$T/order.log"
if run "$NONGINX" PANDORA_UPGRADE_TREE="$T/v1" bash "$UP" install; then fail '26: 没有 nginx 又没定时应拒绝'; fi
grep -q 'PANDORA_SKIP_NGINX=1' "$T/out" && grep -q 'PANDORA_SKIP_NGINX=0' "$T/out" || fail '26: 拒绝时应提示 PANDORA_SKIP_NGINX=1 与 =0'
grep -q '没有改任何东西' "$T/out" || fail '26: 拒绝时应说没有改任何东西'
unchanged 26a
[ ! -s "$T/order.log" ] || fail "26: 拒绝前不该备份或跑 install.sh：$(tr '\n' ' ' <"$T/order.log")"
[ "$(sha256sum <"$SB/opt/pandora/install.sha256")" = "$rec_before" ] || fail '26: 拒绝时不该动安装记录'
[ ! -e "$T/install-env.log" ] || fail '26: 拒绝时不该跑 install.sh'
for v in yes true; do
  if run "$NONGINX" PANDORA_SKIP_NGINX="$v" PANDORA_UPGRADE_TREE="$T/v1" bash "$UP" install; then fail "26: PANDORA_SKIP_NGINX=$v 应拒绝"; fi
  grep -q 'PANDORA_SKIP_NGINX 只认 1 或 0' "$T/out" || fail "26: PANDORA_SKIP_NGINX=$v 拒绝时应说只认 1 或 0"
done
unchanged 26b
[ ! -s "$T/order.log" ] && [ ! -e "$T/install-env.log" ] || fail '26: 不认的值不该备份或跑 install.sh'
run "$NONGINX" PANDORA_SKIP_NGINX=1 PANDORA_UPGRADE_TREE="$T/v1" bash "$UP" install || fail '26: 环境变量定了 1 应照常 install'
[ "$(tail -n 1 "$T/install-env.log")" = skip=1 ] || fail "26: install.sh 应拿到 PANDORA_SKIP_NGINX=1：$(cat "$T/install-env.log")"
printf 'PANDORA_SKIP_NGINX=1\n' >>"$SB/etc/pandora/deploy.env"
run "$NONGINX" PANDORA_UPGRADE_TREE="$T/v1" bash "$UP" install || fail '26: deploy.env 定了 1 应照常 install'
[ "$(tail -n 1 "$T/install-env.log")" = skip=1 ] || fail "26: deploy.env 里的 1 应交给 install.sh：$(tail -n 1 "$T/install-env.log")"
run "$NONGINX" PANDORA_SKIP_NGINX=0 PANDORA_UPGRADE_TREE="$T/v1" bash "$UP" install || fail '26: 环境变量定了 0 应照常 install'
[ "$(tail -n 1 "$T/install-env.log")" = skip=0 ] || fail "26: 环境变量应优先于 deploy.env：$(tail -n 1 "$T/install-env.log")"
sed -i 's/^PANDORA_SKIP_NGINX=.*/PANDORA_SKIP_NGINX=on/' "$SB/etc/pandora/deploy.env"
if run "$NONGINX" PANDORA_UPGRADE_TREE="$T/v1" bash "$UP" install; then fail '26: deploy.env 里 PANDORA_SKIP_NGINX=on 应拒绝'; fi
grep -q 'PANDORA_SKIP_NGINX 只认 1 或 0' "$T/out" || fail '26: deploy.env 里不认的值拒绝时应说只认 1 或 0'
sed -i '/^PANDORA_SKIP_NGINX=/d' "$SB/etc/pandora/deploy.env"
run PANDORA_UPGRADE_TREE="$T/v1" bash "$UP" install || fail '26: 主机上有 nginx 时不定也应照常 install'
[ "$(tail -n 1 "$T/install-env.log")" = skip= ] || fail "26: 没定时交给 install.sh 的应是空：$(tail -n 1 "$T/install-env.log")"
# 26c. 定了 1、目标版本的 install.sh 不认这个开关（v2026.10.21～10.23 那样，会装 nginx、开 80/443）：拒绝，什么都不动；
#      定了 0 或没定（有 nginx）时旧版照常
make_tree "$T/v1old" v1.0.0 3 OLDNGINX
rec_before="$(sha256sum <"$SB/opt/pandora/install.sha256")"; lines_before="$(wc -l <"$T/install-env.log")"
: >"$T/order.log"
for how in env deployenv; do
  if [ "$how" = env ]; then
    if run "$NONGINX" PANDORA_SKIP_NGINX=1 PANDORA_UPGRADE_TREE="$T/v1old" bash "$UP" install; then fail '26c: 环境变量 1 + 不认开关的旧版应拒绝'; fi
  else
    printf 'PANDORA_SKIP_NGINX=1\n' >>"$SB/etc/pandora/deploy.env"
    if run "$NONGINX" PANDORA_UPGRADE_TREE="$T/v1old" bash "$UP" install; then fail '26c: deploy.env 1 + 不认开关的旧版应拒绝'; fi
    sed -i '/^PANDORA_SKIP_NGINX=/d' "$SB/etc/pandora/deploy.env"
  fi
  grep -q '这一版的 install.sh 不认这个开关' "$T/out" && grep -q '没有改任何东西' "$T/out" || fail "26c（$how）: 拒绝时应说这一版不认开关、没有改任何东西"
  unchanged "26c-$how"
  [ ! -s "$T/order.log" ] || fail "26c（$how）: 拒绝前不该备份或跑 install.sh：$(tr '\n' ' ' <"$T/order.log")"
  [ "$(sha256sum <"$SB/opt/pandora/install.sha256")" = "$rec_before" ] || fail "26c（$how）: 拒绝时不该动安装记录"
  [ "$(wc -l <"$T/install-env.log")" = "$lines_before" ] || fail "26c（$how）: 拒绝时不该跑 install.sh"
done
run "$NONGINX" PANDORA_SKIP_NGINX=0 PANDORA_UPGRADE_TREE="$T/v1old" bash "$UP" install || fail '26c: 定了 0 时不认开关的旧版应照常 install'
[ "$(tail -n 1 "$T/install-env.log")" = skip=0 ] || fail "26c: 应把 0 交给旧版 install.sh：$(tail -n 1 "$T/install-env.log")"
run PANDORA_UPGRADE_TREE="$T/v1old" bash "$UP" install || fail '26c: 有 nginx、没定时不认开关的旧版应照常 install'

# 27. 只换程序的回滚（RUNBOOK 第 10 章）
reset
make_tree "$T/v2" v2.0.0 5 SWAPFROM=v1.0.0
upgrade_to "$T/v2" || fail '27: 升级应成功'
run bash "$UP" status || fail '27: status 应成功'
grep -q '能 rollback（只换程序，不退迁移）' "$T/out" || fail '27: status 应标出只换程序'
: >"$T/order.log"
run bash "$UP" rollback || fail '27: 验证过的版本，手动回滚不要确认也应成功'
grep -q '只换程序，迁移留在 5' "$T/out" || fail '27: 应说明只换程序、迁移留着'
[ "$(db_top)" = 5 ] && [ "$(bin_max)" = 3 ] && [ -f "$T/running" ] || fail "27: 应换回 v1、迁移留在 5 bin=$(bin_max) db=$(db_top)"
grep -q 'grants v1.0.0' "$T/order.log" || fail '27: 应以旧脚本收权限'
hist_has $'rollback\tv2.0.0' || fail '27: 历史没记回滚'
# 旧程序不认识 4、5：再往回退（快照还是 v1 那个，库比它新）要退迁移，没有程序能退，停服之前就拒绝
: >"$T/order.log"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '27: 旧程序不认识库里的迁移，再回退应拒绝'; fi
grep -q '当前程序只认识到迁移 3，库里是 5' "$T/out" && grep -q '什么都没改' "$T/out" || fail '27: 应说明当前程序不认识、什么都没改'
[ -f "$T/running" ] && ! grep -qx stop "$T/order.log" || fail '27: 拒绝时不该停服务'
# 修好后再升回新版：迁移已在 5，照常。这次的快照记的是迁移 5、程序只认识到 3（只换程序回滚之后跑在新表结构上）：
# 再回滚到它不退迁移，只问快照里的程序它认识的那几号
upgrade_to "$T/v2" || fail '27: 只换程序回滚之后再升回新版应成功'
[ "$(db_top)" = 5 ] && [ "$(bin_max)" = 5 ] || fail "27: 应升回 v2 bin=$(bin_max) db=$(db_top)"
: >"$T/verify.log"
run bash "$UP" rollback || fail '27: 回到只换程序回滚之后留的快照应成功'
[ "$(db_top)" = 5 ] && [ "$(bin_max)" = 3 ] || fail "27: 应换回 v1、迁移留在 5 bin=$(bin_max) db=$(db_top)"
grep -q '^verify 3 ' "$T/verify.log" || fail "27: 应只问快照里的程序它认识的 3 号以内：$(tail -n 3 "$T/verify.log")"
# 带确认变量：运维选了连迁移一起退
reset
make_tree "$T/v2" v2.0.0 5 SWAPFROM=v1.0.0
upgrade_to "$T/v2" || fail '27: 升级应成功'
run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback || fail '27: 带确认变量应照旧退迁移'
[ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] || fail "27: 带确认变量应退到 3 bin=$(bin_max) db=$(db_top)"
# 写的是别的版本：照旧要确认
reset
make_tree "$T/v2" v2.0.0 5 SWAPFROM=v0.9.0
upgrade_to "$T/v2" || fail '27: 升级应成功'
if run bash "$UP" rollback; then fail '27: 验证的不是快照那一版，没确认应拒绝'; fi
grep -q 'PANDORA_UPGRADE_CONFIRM_DOWN=1' "$T/out" && [ "$(db_top)" = 5 ] || fail '27: 应照旧要确认退迁移'
# 自动回滚：新版不健康，只换程序
reset
make_tree "$T/v2" v2.0.0 5 BROKEN SWAPFROM=v1.0.0
rc=0; upgrade_to "$T/v2" || rc=$?
[ "$rc" = 2 ] || fail "27: 应自动回滚，退出码 $rc"
[ "$(db_top)" = 5 ] && [ "$(bin_max)" = 3 ] && [ -f "$T/running" ] || fail "27: 自动回滚应只换程序 bin=$(bin_max) db=$(db_top)"
# 迁移没跑完（停在 4，不是验证过的表结构）：照旧退
reset
make_tree "$T/v2" v2.0.0 5 FAILAT=5 SWAPFROM=v1.0.0
rc=0; upgrade_to "$T/v2" || rc=$?
[ "$rc" = 2 ] && [ "$(db_top)" = 3 ] && [ "$(bin_max)" = 3 ] || fail "27: 迁移没跑完应照旧退 rc=$rc bin=$(bin_max) db=$(db_top)"

printf 'upgrade mock: PASS\n'
