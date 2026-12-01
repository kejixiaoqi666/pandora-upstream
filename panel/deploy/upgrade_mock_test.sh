#!/usr/bin/env bash
# upgrade.sh 桩测试：PANDORA_UPGRADE_SANDBOX 下造 /opt/pandora 与 /etc/pandora，PATH 前放假的 systemctl、curl、runuser；
# 假 pandora 按一个文本文件当 goose_db_version（每行一个已执行的版本），假 psql.sh 读同一个文件。
# 覆盖：1 正常升级 2 迁移线不符拒绝 3 降级拒绝 4 备份失败不动程序 5 新版不健康自动回滚（退迁移、换回文件）
#       （1、5 另核 pdnd-dist 收紧到 0755 / 0644）6 迁移中途失败自动回滚 7 观察窗口里崩溃重启自动回滚 8 手动回滚要确认才退迁移 9 升级前不健康拒绝 10 快照只留 3 个
#       11 新包改了只有 install.sh 才装的文件（单元、geoip）拒绝 12 没有 install.sh 的安装记录拒绝
#       13 快照之后用 install.sh 升过，手动回滚拒绝并给出 install 的命令；status 标出这个快照要走 install
#       14 旧格式快照（没记 INSTALL_RECORD）之后用 install.sh 升过：同样拒绝；从没有过记录的照常回滚
#       15 install 回到旧版：没确认不退迁移、什么都不动；确认后备份 → 停服 → 当前程序退迁移 → 旧版 install.sh，记录换成旧版的
#       16 install 装改了单元的新版：不退迁移、跑新版 install.sh；之后同一组单元的版本 upgrade.sh 照常升
#       17 install 回到不写记录的旧版（P4 之前的发布包）：记录留在「安装中」，下一次 upgrade 拒绝；install 新版后恢复
#       18 P4 之前装的机器（没有记录、旧格式快照）第一次 install 中途失败：status 标「安装中」，rollback 拒绝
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
chmod 0755 "$T/bin"/*

# make_bin <文件> <最高迁移号> [标记…]：假 pandora。FAILAT=n 时 migrate up 到 n 就失败；SKIP=n 时程序里没有迁移 n
make_bin() {
  local f="$1" max="$2"; shift 2
  mkdir -p "$(dirname "$f")"
  cat >"$f" <<EOF
#!/usr/bin/env bash
# MAX=$max $*
db="$T/db"; max=$max; failat=\$(sed -n 's/.*FAILAT=\([0-9]*\).*/\1/p' "\$0" | head -n 1); skip=\$(sed -n 's/.*SKIP=\([0-9]*\).*/\1/p' "\$0" | head -n 1)
[ "\$1" = --config ] && shift 2
case "\$1 \$2" in
  "migrate status") echo "版本 名字 已执行"; for ((v = 1; v <= max; v++)); do [ "\$v" != "\$skip" ] || continue; grep -qx "\$v" "\$db" && a=是 || a=否; echo "\$v m\$v \$a"; done ;;
  "migrate up") for ((v = 1; v <= max; v++)); do [ "\$v" != "\$skip" ] || continue; grep -qx "\$v" "\$db" && continue; [ "\$v" != "\$failat" ] || exit 1; echo "\$v" >>"\$db"; done ;;
  "migrate down") top=\$(sort -n "\$db" | tail -n 1); [ "\$top" -le "\$max" ] || exit 1; grep -vx "\$top" "\$db" >"\$db.t" || true; mv "\$db.t" "\$db" ;;
  *) exit 3 ;;
esac
EOF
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
  echo '# install-lib' >"$d/deploy/install-lib.sh"
  # 假 install.sh（各版本内容相同，否则每一版都算「install.sh 变了」）：换程序、迁移 up、写安装记录、起服务
  cat >"$d/deploy/install.sh" <<FAKEINSTALL
#!/usr/bin/env bash
root="\$(cd "\$(dirname "\$0")/.." && pwd -P)"
[ "\${PANDORA_ASSUME_YES:-}" = 1 ] || exit 8
echo "install \$(sed -n 's/^PANDORA_RELEASE_VERSION=//p' "\$root/deploy/release-artifact.env")" >>"$T/order.log"
cp "\$root/bin/pandora" "$T/sb/opt/pandora/bin/pandora"
"$T/sb/opt/pandora/bin/pandora" migrate up
cp "\$root/deploy/release-artifact.env" "$T/sb/opt/pandora/release.env"
cp "\$root/SHA256SUMS" "$T/sb/opt/pandora/install.sha256"
touch "$T/running"
FAKEINSTALL
  echo '[Service]' >"$d/deploy/systemd/pandora-serve.service"
  echo 'xdb-v4' >"$d/geoip/ip2region_v4.xdb"
  case " $* " in *" UNIT2 "*) echo 'SystemCallFilter=@chown' >>"$d/deploy/systemd/pandora-serve.service" ;; esac
  case " $* " in *" GEO6 "*) echo 'xdb-v6' >"$d/geoip/ip2region_v6.xdb" ;; esac
  (cd "$d" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
}

cat >"$T/psql.sh" <<EOF
#!/usr/bin/env bash
# 假 psql.sh：只读事务才答
[[ "\${PGOPTIONS:-}" == *default_transaction_read_only=on* ]] || { echo 'not read-only' >&2; exit 9; }
case "\$*" in
  *"max(version_id)"*) sort -n "$T/db" | tail -n 1 | grep . || echo 0 ;;
  *"version_id <= "*) n=\$(printf '%s' "\$*" | sed -n 's/.*version_id <= \([0-9]*\).*/\1/p'); awk -v n="\$n" '\$1 <= n' "$T/db" | grep -c . || true ;;
  *"count(DISTINCT"*) grep -c . "$T/db" || true ;;
  *) exit 9 ;;
esac
EOF
chmod 0755 "$T/psql.sh"

SB="$T/sb"
reset() {
  rm -rf "$SB" "$T"/{db,running,restarts,backup_fail,order.log,ops.log,out}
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
  printf '1\n2\n3\n' >"$T/db"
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
db_top() { sort -n "$T/db" | tail -n 1; }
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

# 2. 库里有新程序不认识的迁移（另一条代码线）：拒绝，什么都不动，也不备份
reset
echo 4 >>"$T/db"
make_tree "$T/v2" v2.0.0 5 SKIP=4
if upgrade_to "$T/v2"; then fail '2: 迁移线不符应失败'; fi
grep -q '不是同一条迁移线' "$T/out" || fail '2: 应说明迁移线不符'
sed -i '/^4$/d' "$T/db"; unchanged 2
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
reset
sed -i '/install.sha256/d' "$T/v1/deploy/install.sh"
(cd "$T/v1" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
make_tree "$T/v3" v3.0.0 5 UNIT2
run PANDORA_UPGRADE_TREE="$T/v3" bash "$UP" install || fail '17: install v3 应成功'
cmp -s "$T/v3/SHA256SUMS" "$SB/opt/pandora/install.sha256" || fail '17: 安装记录应是 v3 的'
run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install || fail '17: install 回 v1 应成功'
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

printf 'upgrade mock: PASS\n'
