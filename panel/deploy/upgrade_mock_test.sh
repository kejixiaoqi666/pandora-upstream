#!/usr/bin/env bash
# upgrade.sh 桩测试：PANDORA_UPGRADE_SANDBOX 下造 /opt/pandora 与 /etc/pandora，PATH 前放假的 systemctl、curl、runuser；
# 假 pandora 按文本文件当 goose_db_version（每行「id 版本」）与账表，假 psql.sh 读同一个文件。
# 覆盖：1 正常升级 2 迁移线不符拒绝 3 降级拒绝 4 备份失败不动程序 4b 维护锁被占着时等它放了再备份（只跑装着的 backup-postgres.sh --local-only）5 新版不健康自动回滚（退迁移、换回文件）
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
#       28 变更标记：别的变更没到期是忙（退出码 4），过期的当没有，升级期间写 kind=panel、结束删掉
#       29 节点轮次进行中 pdnd-dist 不换、新包收进 pending-dist，回滚后跟着对
#       1r 回执的 sign 与 manage 随升级换成发布包里的；没装过回执不装；换不上保留旧文件、升级照样成功
#       30 持续的报错暴增（新消息散在多个秒里）、节点在线少 20% 以上：观察窗口里自动回滚；一两秒的爆发、起来后宽限期里的、
#          发布前就有的消息变多不算
set -euo pipefail
lib="$(cd "$(dirname "$0")" && pwd -P)/upgrade_mock_lib.sh"
dist_tight() { [ "$(stat -c %a "$SB/opt/pandora/pdnd-dist")" = 755 ] && ! find "$SB/opt/pandora/pdnd-dist" -type f ! -perm 0644 | grep -q .; }

# 各组在自己的子进程里建沙箱、注册清理钩子。共享发布包的场景留在同一组。
(
# shellcheck source=upgrade_mock_lib.sh
source "$lib"

# 1. 正常升级：先备份再停服务，迁移 3 → 5，文件换成新版，留快照与历史
reset
make_tree "$T/v2" v2.0.0 5
echo '# error-groups v2.0.0' >"$T/v2/deploy/error-groups.sh"
upgrade_to "$T/v2" || fail '1: 正常升级应成功'
grep -Exq 'first_ready=[0-9]{10}' "$SB/var/lib/pandora-upgrade/result" || fail '1: 缺首次就绪时间'
# 后来才加进发布包的主机脚本（ADDED_DEPLOY_FILES）：装着的没有也装上，0755
grep -q 'v2.0.0' "$SB/opt/pandora/deploy/error-groups.sh" && [ "$(stat -c %a "$SB/opt/pandora/deploy/error-groups.sh")" = 755 ] \
  || fail '1: 新加进发布包的 error-groups.sh 没装上'
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] || fail "1: 程序或迁移不对 bin=$(bin_max) db=$(db_top)"
[ -f "$SB/opt/pandora/pdnd-dist/manifest-v2.0.0" ] && [ ! -f "$SB/opt/pandora/pdnd-dist/manifest-v1.0.0" ] || fail '1: pdnd-dist 没整体换掉'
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

# 1r. 回执脚本随升级换成发布包里的（xiaobai 12-19 定，不再手工重装）：装过回执的只换 sign 与 manage 的内容、权限照旧，
#     读取授权不动；没装过回执的不装；换不上只记一笔、保留旧文件，升级照样成功
rh="$SB/var/lib/pandora-receipt"
receipt_tree() {
  make_tree "$T/v2" v2.0.0 5
  echo '# sign v2' >"$T/v2/deploy/panel-result.sh"; echo '# manage v2' >"$T/v2/deploy/panel-receipt-access.sh"
  (cd "$T/v2" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
}
receipt_home() {
  mkdir -p "$rh/.ssh"; chmod 0755 "$rh"; touch "$rh/managed"; echo key >"$rh/.ssh/authorized_keys"
  echo '# sign v1' >"$rh/sign"; echo '# manage v1' >"$rh/manage"; chmod 0755 "$rh/sign"; chmod 0700 "$rh/manage"
}
reset; receipt_tree; receipt_home
upgrade_to "$T/v2" || fail '1r: 带回执的升级应成功'
cmp -s "$T/v2/deploy/panel-result.sh" "$rh/sign" && cmp -s "$T/v2/deploy/panel-receipt-access.sh" "$rh/manage" || fail '1r: 回执脚本没换上'
[ "$(stat -c %a "$rh/sign") $(stat -c %a "$rh/manage")" = '755 700' ] || fail '1r: 回执脚本权限不对'
[ "$(cat "$rh/.ssh/authorized_keys")" = key ] || fail '1r: 读取授权不该动'
reset; receipt_tree
upgrade_to "$T/v2" || fail '1r: 没装过回执的升级应成功'
[ ! -e "$rh" ] || fail '1r: 没装过回执不该装'
# 残留的同名链接（sign.new → 读取授权）：不能顺着它写
reset; receipt_tree; receipt_home; ln -s "$rh/.ssh/authorized_keys" "$rh/sign.new"
upgrade_to "$T/v2" || fail '1r: 有残留链接时升级应成功'
[ "$(cat "$rh/.ssh/authorized_keys")" = key ] && cmp -s "$T/v2/deploy/panel-result.sh" "$rh/sign" || fail '1r: 不能顺着残留链接写到别的文件'
# 换不上（sign 被换成了目录）：保留原样、记一笔，manage 照换，升级照样成功
reset; receipt_tree; receipt_home; rm "$rh/sign"; mkdir -p "$rh/sign/x"
upgrade_to "$T/v2" || fail '1r: 回执脚本换不上时升级照样应成功'
[ -d "$rh/sign/x" ] && cmp -s "$T/v2/deploy/panel-receipt-access.sh" "$rh/manage" || fail '1r: 换不上的应保留原样、别的照换'
[ -z "$(find "$rh" -maxdepth 1 -name '.refresh.*')" ] || fail '1r: 换不上时临时文件应清掉'
grep -qx 'result=ok' "$SB/var/lib/pandora-upgrade/result" && grep -q '回执脚本没换上：sign' "$SB/var/lib/pandora-upgrade/result" \
  || fail "1r: 结果应是成功并记下没换上：$(cat "$SB/var/lib/pandora-upgrade/result")"
[ "$(bin_max)" = 5 ] || fail '1r: 不该回滚'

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

# 4b. 维护锁被占着（装着的旧版备份脚本正在传异地，抢不到锁就失败）：等它放锁再备份，不失败
reset
make_tree "$T/v2" v2.0.0 5
mkdir -p "$SB/run/pandora-maintenance"; : >"$SB/run/pandora-maintenance/database-maintenance.lock"
flock "$SB/run/pandora-maintenance/database-maintenance.lock" sleep 2 &
holder=$!
sleep 0.3
upgrade_to "$T/v2" || fail "4b: 锁放了之后应照常升级：$(tr '\n' ' ' <"$T/order.log")"
wait "$holder"
[ "$(tr '\n' ' ' <"$T/order.log")" = 'backup stop grants v2.0.0 start ' ] || fail "4b: 顺序不对：$(tr '\n' ' ' <"$T/order.log")"
grep -q '本地备份用时' "$T/out" || fail '4b: 应记下本地备份用时'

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

# 7. 观察窗口里服务被 systemd 重启：新版就绪过，自动回滚只换程序（这一版验证过 v1 跑得了新库），迁移留着；
#    结果记 rolled-back、冻结 rolled-back、续做记录删掉、两个服务恢复开机自启
reset
make_tree "$T/v2" v2.0.0 5 CRASHLOOP SWAPFROM=v1.0.0
rc=0; upgrade_to "$T/v2" PANDORA_UPGRADE_UNIT=pandora-upgrade-20261212T000000Z || rc=$?
[ "$rc" = 2 ] || fail "7: 应自动回滚，退出码 $rc"
grep -q 'NRestarts' "$T/out" || fail '7: 应说明重启过'
[ "$(db_top)" = 5 ] && [ "$(bin_max)" = 3 ] || fail "7: 应只换回 v1、迁移留在 5 bin=$(bin_max) db=$(db_top)"
st="$SB/var/lib/pandora-upgrade"
grep -qx 'result=rolled-back' "$st/result" && grep -qx 'unit=pandora-upgrade-20261212T000000Z' "$st/result" \
  && grep -qx 'to=v2.0.0' "$st/result" || fail "7: 结果不对：$(cat "$st/result" 2>/dev/null)"
cmp -s "$st/result" "$st/results/pandora-upgrade-20261212T000000Z" || fail '7: 应按单元名再存一份同样的结果'
grep -qx 'kind=rolled-back' "$st/freeze" && grep -qx 'version=v2.0.0' "$st/freeze" || fail '7: 应冻结 v2.0.0'
if grep -q '^first_ready=' "$st/result"; then fail '7: 回滚不能报成功就绪'; fi
[ ! -f "$st/journal" ] || fail '7: 回滚完续做记录应删掉'
grep -q '^enable --quiet pandora-serve pandora-worker' "$T/ops.log" || fail '7: 应恢复开机自启'
grep -qx health "$T/health.log" || fail '7: 写完结果应叫一次巡检发心跳'
# 7b. 同样崩溃，但这一版没验证过只换程序：新版就绪过、可能已接收写入，不自动退迁移；新版留着、冻结 rollback-failed，退出码 3
reset
make_tree "$T/v2" v2.0.0 5 CRASHLOOP
rc=0; upgrade_to "$T/v2" PANDORA_UPGRADE_UNIT=pandora-upgrade-7b || rc=$?
[ "$rc" = 3 ] && [ "$(db_top)" = 5 ] && [ "$(bin_max)" = 5 ] && [ -f "$T/running" ] \
  || fail "7b: 应留着新版、不退迁移 rc=$rc bin=$(bin_max) db=$(db_top)"
grep -qx 'kind=rollback-failed' "$st/freeze" && grep -qx 'result=operator' "$st/result" || fail '7b: 应冻结 rollback-failed、结果 operator'
# 7c. 冻结中再升级：拒绝、什么都不动，退出码 11；带对的放行号照常升，成功后冻结归档
: >"$T/order.log"
make_tree "$T/v3" v3.0.0 6
rc=0; upgrade_to "$T/v3" PANDORA_UPGRADE_UNIT=pandora-upgrade-7c || rc=$?
[ "$rc" = 11 ] && [ "$(bin_max)" = 5 ] && [ ! -s "$T/order.log" ] && grep -q '结论：冻结中' "$T/out" \
  && grep -qx 'result=frozen' "$st/result" || fail "7c: 冻结中应拒绝 rc=$rc"
# 部署交错：result 已是 7c 的，7b 的结局仍能按单元名取回
grep -qx 'result=operator' "$st/results/pandora-upgrade-7b" && grep -qx 'result=frozen' "$st/results/pandora-upgrade-7c" \
  || fail "7c: 按单元名的结果不对：$(cat "$st/results/pandora-upgrade-7b" 2>/dev/null)"
# 单元名不合法（会拼出别的路径）：只写 result，不按单元名存
rc=0; upgrade_to "$T/v3" PANDORA_UPGRADE_UNFREEZE=wrong PANDORA_UPGRADE_UNIT=../evil || rc=$?
[ "$rc" = 11 ] || fail "7c: 放行号不对应拒绝 rc=$rc"
grep -qx 'unit=../evil' "$st/result" && [ ! -e "$st/evil" ] && [ "$(ls "$st/results")" = "$(printf 'pandora-upgrade-7b\npandora-upgrade-7c')" ] \
  || fail "7c: 不合法的单元名不该按单元名存：$(ls "$st" "$st/results")"
id="$(sed -n 's/^id=//p' "$st/freeze")"
upgrade_to "$T/v3" PANDORA_UPGRADE_UNFREEZE="$id" || fail '7c: 带对的放行号应能升'
[ "$(bin_max)" = 6 ] && [ ! -f "$st/freeze" ] && [ -f "$st/freeze-history/$id" ] || fail '7c: 升级成功后冻结应归档'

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
) &
upgrade_pid=$!

(
# shellcheck source=upgrade_mock_lib.sh
source "$lib"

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

# 同一程序、改过安装脚本并重算清单的回滚包不能靠自校验过关。
reset
make_tree "$T/v2" v2.0.0 5 UNIT2
echo '# changed' >>"$T/v1/deploy/install.sh"
(cd "$T/v1" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
if run PANDORA_UPGRADE_TREE="$T/v2" PANDORA_UPGRADE_SIGNED_PULL=1 bash "$UP" install; then fail '回滚安装脚本被换仍放行'; fi
grep -q '回滚包与安装记录' "$T/out" || fail '应明确拒绝不可信回滚包'
unchanged 14b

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
if grep -q '^first_ready=' "$SB/var/lib/pandora-upgrade/result"; then fail '15: 旧安装器不能推算首次就绪'; fi
[ "$(bin_max)" = 3 ] && [ "$(db_top)" = 3 ] && [ -f "$T/running" ] || fail "15: 没回到 v1 bin=$(bin_max) db=$(db_top)"
[ "$(tr '\n' ' ' <"$T/order.log")" = 'backup stop install v1.0.0 ' ] || fail "15: 顺序不对：$(tr '\n' ' ' <"$T/order.log")"
cmp -s "$T/v1/SHA256SUMS" "$SB/opt/pandora/install.sha256" || fail '15: 安装记录应换成 v1 的'
hist_has $'install\tv2.0.0' || fail '15: 历史没记 install'
upgrade_to "$T/v2" || fail '15: install 回来之后，同一组单元的版本 upgrade.sh 应照常升'

# 16. install 装改了单元的新版：迁移只往上走、不停服退迁移；之后同一组单元的版本 upgrade.sh 照常升
reset
make_tree "$T/v3" v3.0.0 5 UNIT2
: >"$T/order.log"
touch "$T/emit-ready"
run PANDORA_UPGRADE_TREE="$T/v3" bash "$UP" install || fail '16: install 新版应成功'
grep -qx 'first_ready=1790000001' "$SB/var/lib/pandora-upgrade/result" || fail '16: 应保留内层就绪时间'
rm "$T/emit-ready"
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] || fail "16: 没装上 v3 bin=$(bin_max) db=$(db_top)"
[ "$(tr '\n' ' ' <"$T/order.log")" = 'backup install v3.0.0 ' ] || fail "16: 顺序不对：$(tr '\n' ' ' <"$T/order.log")"
make_tree "$T/v4" v4.0.0 6 UNIT2
upgrade_to "$T/v4" || fail '16: 单元没再变，upgrade.sh 应照常升'

# 安装器看到过就绪，外层开始探测时新版已经崩溃：可能接收过写入，不能退库。
reset
make_tree "$T/v3" v3.0.0 5 UNIT2 BROKEN
touch "$T/emit-ready"
rc=0; run PANDORA_UPGRADE_TREE="$T/v3" PANDORA_UPGRADE_PREV_TREE="$T/v1" bash "$UP" install || rc=$?
rm "$T/emit-ready"
[[ $rc == 3 && $(bin_max) == 5 && $(db_top) == 5 ]] || fail "16b: 就绪后不应退迁移 rc=$rc bin=$(bin_max) db=$(db_top)"
grep -qx 'kind=rollback-failed' "$SB/var/lib/pandora-upgrade/freeze" || fail '16b: 不能无损退回时应冻结'
if grep -q 'migrate down' "$T/out" || grep -qx 'install v1.0.0' "$T/order.log"; then fail '16b: 不应退库或重装旧版'; fi

# 17. install 回到 P4 之前的发布包（它的 install.sh 既不作废也不写记录）：upgrade.sh install 自己先写「安装中」，
#     不然记录停在 v3，之后单元与 v3 相同的 v4 会被 upgrade.sh 放过、新程序跑在 v1 的单元上
#     P4 之前的程序也给不出对账结论：没有 PANDORA_MIGRATIONS_VERIFIED=<库里的版本> 拒绝
reset
make_tree "$T/v1" v1.0.0 3 NOVERIFY
sed -i '/install.sha256/d' "$T/v1/deploy/install.sh"
(cd "$T/v1" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
make_tree "$T/v3" v3.0.0 5 UNIT2
# 装着的就是这个旧版的程序（install 出事时回滚用它的包）
cp "$T/v1/bin/pandora" "$SB/opt/pandora/bin/pandora"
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

# 18. P4 之前装的机器：没有记录、快照是旧格式（none 对 none）。第一次 install v3 换了程序、单元、迁移后被打断（机器重启、
#     单元被杀，upgrade.sh 没机会自动回滚；install.sh 自己失败时它会自动回滚，见 upgrade_rollback_mock_test.sh）：
#     只删记录的话还是 none，会判成能 rollback（v1 的程序配 v3 的单元）；「安装中」让 status 标出、rollback 拒绝
reset
make_tree "$T/v2" v2.0.0 4
upgrade_to "$T/v2" || fail '18: 升级应成功'
sed -i '/^INSTALL_RECORD=/d' "$SB"/var/lib/pandora-upgrade/snapshots/*/snapshot.env
rm -f "$SB/opt/pandora/install.sha256"
make_tree "$T/v3" v3.0.0 5 UNIT2
sed -i 's#^cp "\$root/SHA256SUMS".*#kill -9 $PPID; exit 1#' "$T/v3/deploy/install.sh"
(cd "$T/v3" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
# 子 shell 收走 bash 报「Killed」的那一行
if ( run PANDORA_UPGRADE_TREE="$T/v3" bash "$UP" install ) 2>/dev/null; then fail '18: install 被打断，应失败'; fi
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] || fail "18: 场景前提不对 bin=$(bin_max) db=$(db_top)"
[ "$(cat "$SB/opt/pandora/install.sha256")" = incomplete ] || fail '18: install 失败后记录应是「安装中」'
run bash "$UP" status || fail '18: status 应成功'
grep -q '安装记录：安装中' "$T/out" || fail '18: status 应显示安装中'
! grep -q '能 rollback' "$T/out" && grep -q '回去要走 install' "$T/out" || fail '18: status 不该把快照标成能 rollback'
# 被打断留下了续做记录：别的变更一律先拒绝（忙），不在半截状态上叠变更
rc=0; run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback || rc=$?
[ "$rc" = 4 ] && grep -q '上一次变更没做完' "$T/out" || fail "18: 有续做记录时 rollback 应拒绝（忙），实际 $rc"
# 续做记录没了（如更早的版本被打断）时，「安装中」仍让 rollback 拒绝
rm -f "$SB/var/lib/pandora-upgrade/journal"
: >"$T/order.log"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '18: 安装中时 rollback 应拒绝'; fi
grep -q '安装记录是「安装中」' "$T/out" && grep -q 'upgrade.sh install v1.0.0' "$T/out" || fail '18: 应说明安装中并给出回到 v1 的 install 命令'
[ "$(bin_max)" = 5 ] && [ "$(db_top)" = 5 ] && [ -f "$T/running" ] && ! grep -qx stop "$T/order.log" || fail '18: 不该动'

) &
install_pid=$!

(
# shellcheck source=upgrade_mock_lib.sh
source "$lib"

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
# 生产上升级单元失败后续做单元接着做：退不动就用装着的 v2 迁满、起回来，冻结的是出事的 v2，交运维
rc=0; run bash "$UP" resume || rc=$?
[ "$rc" = 3 ] && [ "$(db_top)" = 5 ] && [ "$(bin_max)" = 5 ] && [ -f "$T/running" ] \
  && [ "$(sed -n 's/^version=//p' "$SB/var/lib/pandora-upgrade/freeze")" = v2.0.0 ] \
  || fail "24: resume 应用 v2 起回来、冻结 v2（rc=$rc bin=$(bin_max) db=$(db_top)）"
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
# 生产上续做单元接着做：新版（v1）还没起过，回到 install 之前的 v2（迁满、起服务）
rc=0; run bash "$UP" resume || rc=$?
[ "$rc" = 2 ] && [ "$(db_top)" = 5 ] && [ "$(bin_max)" = 5 ] && [ -f "$T/running" ] \
  || fail "25: resume 应回到 v2 并起服务（rc=$rc bin=$(bin_max) db=$(db_top)）"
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
) &
migration_pid=$!

(
# shellcheck source=upgrade_mock_lib.sh
source "$lib"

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
# 回滚冻结了 v2：修好后再升要带放行号（deploy.sh 核过 unfreeze/ 标签才给）
if upgrade_to "$T/v2"; then fail '27: 回滚后冻结中，再升应拒绝'; fi
upgrade_to "$T/v2" PANDORA_UPGRADE_UNFREEZE="$(freeze_id)" || fail '27: 只换程序回滚之后再升回新版应成功'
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

# 28. 变更标记：别的变更（节点的一波）没到期 → 忙（退出码 4、结论：忙），什么都不动；过期的当没有。
#     升级期间写着 kind=panel 的标记，结束后删掉
MK="$SB/var/lib/pandora-upgrade/change-in-progress"
reset
make_tree "$T/v2" v2.0.0 5
mkdir -p "${MK%/*}"
printf 'kind=node-wave\nversion=v9\nstarted=2026-12-10T00:00:00Z\nuntil=%s\nthread=T-x\n' "$(date -u -d '+30 minutes' +%FT%TZ)" >"$MK"
rc=0; upgrade_to "$T/v2" PANDORA_UPGRADE_NODE_WAIT=0 || rc=$?
[ "$rc" = 4 ] && grep -q '结论：忙' "$T/out" || fail "28: 节点波次等满还没放应忙，退出码 $rc"
unchanged 28
grep -q '^kind=node-wave' "$MK" || fail '28: 忙的时候不该动别人的标记'
# 节点的一步正在下发：原地等，等的时候标记放了就接着升（不退 4）
( sleep 3; rm -f "$MK" ) &
rc=0; upgrade_to "$T/v2" PANDORA_UPGRADE_NODE_WAIT=60 || rc=$?
wait
[ "$rc" = 0 ] && grep -q '原地等它下完' "$T/out" || fail "28: 等的时候节点放了标记应接着升，退出码 $rc"
reset
make_tree "$T/v2" v2.0.0 5
mkdir -p "${MK%/*}"
printf 'kind=node-wave\nversion=v9\nstarted=2026-12-10T00:00:00Z\nuntil=%s\nthread=T-x\n' "$(date -u -d '+30 minutes' +%FT%TZ)" >"$MK"
sed -i "s/^until=.*/until=$(date -u -d '-1 minute' +%FT%TZ)/" "$MK"
upgrade_to "$T/v2" PANDORA_CHANGE_THREAD=T-test || fail '28: 过期的标记应当没有，升级应成功'
grep -q '^kind=panel' "$T/marker-seen" && grep -q '^thread=T-test' "$T/marker-seen" || fail "28: 升级期间应写 kind=panel 的标记：$(cat "$T/marker-seen" 2>/dev/null)"
[ ! -e "$MK" ] || fail '28: 升级结束应删掉标记'

# 28b. 统一入口锁定的计划（prod-upgrade.sh apply）：生产版本、包内 SHA256SUMS 或控制接口版本与计划不同 → 结论：计划变了、退出码 8、什么都不动；
#      对得上照常升
reset
make_tree "$T/v2" v2.0.0 5
cur="$(awk -F= '$1 == "PANDORA_RELEASE_VERSION" { print $2 }' "$SB/opt/pandora/release.env")"
sums="$(sha256sum "$T/v2/SHA256SUMS" | cut -c1-64)"
rc=0; upgrade_to "$T/v2" PANDORA_UPGRADE_EXPECT_FROM=v0.9.9 PANDORA_UPGRADE_EXPECT_SUMS="$sums" || rc=$?
[ "$rc" = 8 ] && grep -q '结论：计划变了' "$T/out" && grep -q '出计划时是 v0.9.9' "$T/out" || fail "28b: 生产版本变了应退 8，退出码 $rc"
unchanged 28b
rc=0; upgrade_to "$T/v2" PANDORA_UPGRADE_EXPECT_FROM="$cur" PANDORA_UPGRADE_EXPECT_SUMS="$(printf '%064d' 0)" || rc=$?
[ "$rc" = 8 ] && grep -q '计划锁定的是 000000000000' "$T/out" || fail "28b: 发布包变了应退 8，退出码 $rc"
unchanged 28b
# 控制接口版本（deploy.sh 的 CONTROL_API）与面板机上的 upgrade.sh 不同：调用方的检出与传上去的脚本不是同一套，退 8
rc=0; upgrade_to "$T/v2" PANDORA_UPGRADE_EXPECT_API=999 PANDORA_UPGRADE_EXPECT_FROM="$cur" PANDORA_UPGRADE_EXPECT_SUMS="$sums" || rc=$?
[ "$rc" = 8 ] && grep -q '控制接口版本不同' "$T/out" || fail "28b: 控制接口版本不同应退 8，退出码 $rc"
unchanged 28b
upgrade_to "$T/v2" PANDORA_UPGRADE_EXPECT_API="$(sed -n 's/^CONTROL_API=//p' "$UP")" PANDORA_UPGRADE_EXPECT_FROM="$cur" PANDORA_UPGRADE_EXPECT_SUMS="$sums" \
  || fail '28b: 计划对得上应照常升'

# 29. 节点轮次进行中：pdnd-dist 留在轮次锁定的那份，新版的收进 pending-dist；自动回滚回到开轮时的版本后 pending-dist 清掉；
#     轮次里升两次再回滚一次，pending-dist 是回滚后那一版的
RD="$SB/var/lib/pandora-node-round"
reset
mkdir -p "$RD"; printf 'VERSION=v1\nSERIAL=1\n' >"$RD/round.env"; cp -a "$SB/opt/pandora/pdnd-dist" "$RD/dist"
make_tree "$T/v2" v2.0.0 5
upgrade_to "$T/v2" || fail '29: 升级应成功'
[ -f "$SB/opt/pandora/pdnd-dist/manifest-v1.0.0" ] && [ ! -f "$SB/opt/pandora/pdnd-dist/manifest-v2.0.0" ] || fail '29: 轮次中 pdnd-dist 应留在锁定的那份'
[ -f "$RD/pending-dist/manifest-v2.0.0" ] || fail '29: 新版的节点升级包应收进 pending-dist'
dist_tight || fail '29: pdnd-dist 应收紧'
make_tree "$T/v3" v3.0.0 6 BROKEN
rc=0; upgrade_to "$T/v3" || rc=$?
[ "$rc" = 2 ] || fail "29: v3 不健康应自动回滚，退出码 $rc"
[ -f "$SB/opt/pandora/pdnd-dist/manifest-v1.0.0" ] && [ -f "$RD/pending-dist/manifest-v2.0.0" ] && [ ! -f "$RD/pending-dist/manifest-v3.0.0" ] \
  || fail "29: 回滚到 v2 后 pending-dist 应是 v2 的：$(ls "$RD/pending-dist" 2>/dev/null)"
run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback "$(ls -1 "$SB/var/lib/pandora-upgrade/snapshots" | sort | head -n 1)" || fail '29: 手动回滚到 v1 应成功'
[ -f "$SB/opt/pandora/pdnd-dist/manifest-v1.0.0" ] && [ ! -e "$RD/pending-dist" ] || fail '29: 回到开轮时的版本后 pending-dist 应清掉'

# 30. 判据按类别各自计数（起来后宽限 0 秒，观察 14 秒、每秒看一次）。v2 写明验证过 v1（回滚只换程序）：
#     新版持续冒出大量新的程序报错 → 自动回滚；起来那一秒的一次爆发（12-10 PG 崩溃恢复那 1.5 秒）不回滚；同样多但发布前
#     24 小时就有这条消息 → 不回滚；起来后宽限期里的报错不数；新报错全是对外连接类（上游超时）→ 只暂停（10，新版留着、冻结 paused）；
#     节点在线少一半而本机节点端口通、没有程序报错 → 只暂停；端口也不通 → 回滚；登录接口 500 → 回滚；付款回调 500 → 停发布（10）
sig() { local tree="$1"; shift; upgrade_to "$tree" PANDORA_UPGRADE_SIGNAL_INTERVAL=0 PANDORA_UPGRADE_WATCH_SECONDS=14 PANDORA_UPGRADE_SIGNAL_GRACE=0 "$@"; }
log_seed() { mkdir -p "$SB/var/log/pandora"; printf '{"level":"%s","ts":"%s","msg":"%s"}\n' "$1" "$(date -d "${3:-now}" +%Y-%m-%dT%H:%M:%S.000%z)" "$2" >"$SB/var/log/pandora/serve.log"; }
st="$SB/var/lib/pandora-upgrade"
reset; log_seed info 起来了
make_tree "$T/v2" v2.0.0 5 ERRSPIKE SWAPFROM=v1.0.0
rc=0; sig "$T/v2" || rc=$?
[ "$rc" = 2 ] && grep -q '新出现的散在 [0-9]* 个不同的秒里：「新的崩溃 N」' "$T/out" && [ "$(bin_max)" = 3 ] && [ -f "$T/running" ] \
  || fail "30: 持续的新报错应自动回滚，退出码 $rc"
reset; log_seed info 起来了
make_tree "$T/v2" v2.0.0 5 ERRBURST SWAPFROM=v1.0.0
sig "$T/v2" || fail '30: 一两秒的报错爆发不该回滚'
# 业务探测带运维令牌（访问行记 ops，报错分组与接口统计不把探测当用户；12-12 生产一次升级 30 条空体登录的 422 被列成新的碰壁），
# 令牌经 stdin 交给 curl、不进命令行参数
grep -qx 'X-Pandora-Ops: test-only-ops-token-0123456789abcdef' "$T/probe.hdr" && ! grep -q 'test-only-ops-token' "$T/probe.argv" \
  || fail "30: 登录探测没经 stdin 带运维令牌（$(grep -c . "$T/probe.hdr" 2>/dev/null) 行头）"
grep -q '算一次短暂爆发、不判' "$T/out" && [ "$(bin_max)" = 5 ] || fail '30: 爆发应记一笔、新版留着'
reset; log_seed error '新的崩溃 7' '-1 hour'
make_tree "$T/v2" v2.0.0 5 ERRSPIKE SWAPFROM=v1.0.0
sig "$T/v2" || fail '30: 发布前就有的报错变多不该回滚'
reset; log_seed info 起来了
make_tree "$T/v2" v2.0.0 5 ERRSPIKE SWAPFROM=v1.0.0
sig "$T/v2" PANDORA_UPGRADE_SIGNAL_GRACE=60 || fail '30: 起来后宽限期里的报错不该数'
reset; log_seed info 起来了
make_tree "$T/v2" v2.0.0 5 ERREXT SWAPFROM=v1.0.0
rc=0; sig "$T/v2" || rc=$?
[ "$rc" = 10 ] && [ "$(bin_max)" = 5 ] && grep -q '全是对外连接类' "$T/out" && grep -qx 'kind=paused' "$st/freeze" \
  && grep -qx 'result=paused' "$st/result" || fail "30: 上游超时类报错应只暂停、新版留着，退出码 $rc bin=$(bin_max)"
reset
make_tree "$T/v2" v2.0.0 5 ONLINEDROP SWAPFROM=v1.0.0
rc=0; sig "$T/v2" || rc=$?
[ "$rc" = 10 ] && [ "$(bin_max)" = 5 ] && grep -q '本机节点端口通' "$T/out" || fail "30: 节点掉线而本机端口通应只暂停，退出码 $rc"
reset; touch "$T/nodeport_down"
make_tree "$T/v2" v2.0.0 5 ONLINEDROP SWAPFROM=v1.0.0
rc=0; sig "$T/v2" || rc=$?
[ "$rc" = 2 ] && grep -q '就绪服务器 5 台，发布前 10 台' "$T/out" && [ "$(bin_max)" = 3 ] || fail "30: 节点掉线且本机端口不通应自动回滚，退出码 $rc"
reset
make_tree "$T/v2" v2.0.0 5 LOGINBAD SWAPFROM=v1.0.0
rc=0; sig "$T/v2" || rc=$?
[ "$rc" = 2 ] && grep -q '登录接口回 5xx' "$T/out" && [ "$(bin_max)" = 3 ] || fail "30: 登录接口 500 应自动回滚，退出码 $rc"
reset
make_tree "$T/v2" v2.0.0 5 MONEYBAD SWAPFROM=v1.0.0
rc=0; sig "$T/v2" || rc=$?
[ "$rc" = 10 ] && [ "$(bin_max)" = 5 ] && grep -q '付款异常' "$st/freeze" || fail "30: 付款回调 500 应停发布、新版留着，退出码 $rc"
# 30b. 各类各自计数：登录探测失败与节点掉线轮流出现（每一类都只连续一次）凑不成「连续两次」，不判；
#      共用一个计数时（12-12 之前）第二次检查就判了
reset
make_tree "$T/v2" v2.0.0 5 ALT SWAPFROM=v1.0.0
sig "$T/v2" || fail "30b: 两类交替出现不该判：$(grep '连续' "$T/out" | tail -n 2)"
grep -q '登录接口回 5xx 或连不上（这一类连续 1 次）' "$T/out" && grep -q '少了 20% 以上.*（这一类连续 1 次）' "$T/out" \
  && [ "$(bin_max)" = 5 ] || fail '30b: 两类都应各记一次、新版留着'

) &
rollback_pid=$!

# 即使一组失败也等其余组收尾，不能让最后一组的成功盖掉前面的失败。
result=0
for pid in "$upgrade_pid" "$install_pid" "$migration_pid" "$rollback_pid"; do
  wait "$pid" || result=1
done
if (( result )); then exit 1; fi
printf 'upgrade mock: PASS\n'
