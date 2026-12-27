#!/usr/bin/env bash
# upgrade.sh 出事时的自动发现与自动回滚（install 的启动检查与自动回滚、自动回滚退不动迁移时不停服）。
# 桩在 upgrade_mock_lib.sh。每个场景断言应有的样子，失败时打印实际状态；对着 2026-12-08 之前的 upgrade.sh
# （UPGRADE_SH=<那一版> bash upgrade_rollback_mock_test.sh）七个全红，这就是撤掉修复后的对照。
# 场景（括号里是修之前的样子）：
#   A install 装上的新版起来以后 readyz 503：应自动回到上一版（修之前：报「install 完成」，坏着）
#   B install 中途迁移失败（真 install.sh 先停服再迁移）：应退掉已跑的迁移、回到上一版、服务在跑（修之前：停着服退出）
#   C install 回滚要退的迁移被 Down 守卫拦住（同 00220 有退款先到的挂账案）：不能留着停服，应把服务起回来、退出码 3
#   D upgrade 两次启动检查之后才开始崩溃重启：升级照常成功、不起后台检测（2026-12-19 撤掉，之后由人换回）；
#     撤之前起的旧检测定时器调 upgrade.sh monitor <id> 时只停掉自己、删掉旧记录
#   G upgrade 的自动回滚要退的迁移被 Down 守卫拦住：不能留着停服，应把服务起回来；起回来仍不健康不算恢复（修之前：停着服退出）
#   K 升级中途被杀（断电、单元被杀，还没起新版）：upgrade.sh resume 回到快照（可以退迁移），服务在跑、开机自启恢复
#   L 升级在启动检查期被杀（新版就绪过）：resume 不退迁移、不换程序，把新版起着，过了启动检查按原部署单元记成功；
#     install 就绪后被杀（L2）不凭启动检查判成功，重装这一版交运维
#   P 值班 rollback 绑定故障版本：生产不是那一版拒绝（8），什么都不动
#   Q 新版 serve 服务过、worker 起不来：不退迁移（3）
#   R 只换程序回滚过后 install 新版失败：不退到这次 install 之前的库以下（3）
#   S 只换程序的回滚中途断电：resume 照「只换程序」做完（2）
#   T 有续做记录时别的变更拒绝（4）；快照不在时 resume 起回装着的程序、冻结（3）
#   I install 回滚时停服务失败：不退迁移、不装上一版，服务起着，退出码 3
#   J PANDORA_SKIP_NGINX=1 而回滚包的 install.sh 不认这个开关：改任何东西之前拒绝
#   H 拿不到回滚包、回滚包的程序不是装着的：拒绝；PANDORA_UPGRADE_NO_ROLLBACK=1 时装、不自动回滚
set -euo pipefail
# shellcheck source=upgrade_mock_lib.sh
source "$(cd "$(dirname "$0")" && pwd -P)/upgrade_mock_lib.sh"
results=()
check() { # <场景> <条件描述> <命令…>
  local name="$1" what="$2"; shift 2
  if "$@"; then results+=("PASS $name：$what"); else results+=("FAIL $name：$what"); FAILED=1; fi
}
FAILED=0
order_lines() { if [ -s "$T/order.log" ]; then wc -l <"$T/order.log"; else echo 0; fi; }
state() { printf 'rc=%s 程序迁移号=%s 库=%s 服务=%s' "$1" "$(bin_max)" "$(db_top)" "$([ -f "$T/running" ] && echo 在跑 || echo 停着)"; }

# 真 install.sh 在 [4/8] 先停服，迁移失败时不起服务（install.sh 第 188 行）：假 install.sh 照此补一行先停服
realistic_install() {
  local d
  for d in "$@"; do
    sed -i '3a rm -f "'"$T"'/running"; echo stop >>"'"$T"'/order.log"' "$d/deploy/install.sh"
    (cd "$d" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
  done
}
reset_install() { # 现在装着 v1（迁移 3），安装记录是同一份 install.sh 写的
  reset
  realistic_install "$T/v1"
  cp "$T/v1/SHA256SUMS" "$SB/opt/pandora/install.sha256"
}
install_to() { local tree="$1"; shift; run PANDORA_UPGRADE_TREE="$tree" "$@" bash "$UP" install; }

reset_install
mkdir -p "$SB/var/lib/pandora-upgrade/retired"
touch "$SB/var/lib/pandora-upgrade/retired/v3.0.0-T-old"
for op in upgrade install; do
  rc=0; run PANDORA_CHANGE_THREAD=T-old bash "$UP" "$op" v3.0.0 || rc=$?
  check "$op" '交出去的计划不能恢复执行' test "$rc/$(order_lines)" = 4/0
done

# A
reset_install
make_tree "$T/v3" v3.0.0 5 UNIT2 BROKEN; realistic_install "$T/v3"
rc=0; install_to "$T/v3" || rc=$?
echo "A 实际：$(state "$rc")；$(grep -o 'install 完成[^。]*' "$T/out" | head -n 1)"
check A '新版装完不健康，自动回到 v1（迁移 3，服务在跑，退出码 2）' \
  test "$rc/$(bin_max)/$(db_top)/$([ -f "$T/running" ] && echo up)" = 2/3/3/up

# B
reset_install
make_tree "$T/v3" v3.0.0 5 UNIT2 FAILAT=5; realistic_install "$T/v3"
rc=0; install_to "$T/v3" || rc=$?
echo "B 实际：$(state "$rc")"
check B 'install 中途迁移失败，退掉已跑的 4、回到 v1、服务在跑（退出码 2）' \
  test "$rc/$(bin_max)/$(db_top)/$([ -f "$T/running" ] && echo up)" = 2/3/3/up

# C
reset_install
make_tree "$T/v3" v3.0.0 5 UNIT2 BROKEN DOWNGUARD=5; realistic_install "$T/v3"
touch "$T/guard"
rc=0; install_to "$T/v3" || rc=$?
echo "C 实际：$(state "$rc")"
check C '回滚退不动迁移时不留着停服：把这一版的 install.sh 再跑一遍（单元与程序同一版）、服务在跑、退出码 3' \
  test "$rc/$([ -f "$T/running" ] && echo up)/$(grep -cx 'install v3.0.0' "$T/order.log")" = 3/up/2

# D：就绪后两次启动检查就结束（退出码 0），之后才崩：后台严重故障检测 2026-12-19 撤掉，升级照常成功、不起定时器
st="$SB/var/lib/pandora-upgrade"
reset
make_tree "$T/v2" v2.0.0 5 SWAPFROM=v1.0.0 LATECRASH=6
rc=0; upgrade_to "$T/v2" PANDORA_UPGRADE_UNIT=pandora-upgrade-D || rc=$?
echo "D 实际：$(state "$rc")；起过的定时器 $(grep -c . "$T/monitor-run.log" 2>/dev/null || echo 0) 个"
check D '升级两次检查过了就成功（退出码 0）、部署结果 ok、不起任何定时器、不留检测记录' \
  test "$rc/$(sed -n 's/^result=//p' "$st/results/pandora-upgrade-D")/$([ -s "$T/monitor-run.log" ] && echo timer)/$([ -f "$st/monitor.env" ] && echo mon)" = 0/ok//
# 撤之前起的旧检测定时器还会每分钟调 upgrade.sh monitor <id>：停掉自己、删掉旧记录，程序与库都不动
printf 'id=old\nversion=v2.0.0\n' >"$st/monitor.env"; echo READY=1 >"$st/monitor-state"; : >"$T/ops.log"
rc=0; run bash "$UP" monitor old || rc=$?
check D '旧检测定时器调 monitor：退出码 0、停掉旧定时器、删掉旧记录、程序与库不动' \
  test "$rc/$(grep -c 'stop pandora-upgrade-monitor-\*\.timer' "$T/ops.log")/$([ -f "$st/monitor.env" ] || [ -f "$st/monitor-state" ] && echo left)/$(bin_max)/$(db_top)" = 0/1//5/5

# G：upgrade 观察窗口里不健康，这一版没验证过只换程序，自动回滚要退的迁移被 Down 守卫拦住
reset
make_tree "$T/v2" v2.0.0 5 BROKEN DOWNGUARD=5
touch "$T/guard"
rc=0; run PANDORA_UPGRADE_TREE="$T/v2" bash "$UP" upgrade || rc=$?
echo "G 实际：$(state "$rc")"
# 新版本身起不来：重新起来也不健康，「执行了启动命令」不算恢复，结果记失败（旧版也回不去）、不留冻结记录
check G '自动回滚退不动迁移时不留着停服：服务起着；新版重新起来也不健康，不算恢复，退出码 1、结果 failed、不冻结' \
  test "$rc/$([ -f "$T/running" ] && echo up)/$(sed -n 's/^result=//p' "$SB/var/lib/pandora-upgrade/result")/$([ -e "$SB/var/lib/pandora-upgrade/freeze" ] && echo frozen)" = 1/up/failed/

# I：install 装完不健康，回滚时停服务失败（一个服务还在跑）：不退迁移、不跑上一版的 install.sh，服务起着，退出码 3
reset_install
make_tree "$T/v3" v3.0.0 5 UNIT2 BROKEN; realistic_install "$T/v3"
touch "$T/stop_fail"
rc=0; install_to "$T/v3" || rc=$?
echo "I 实际：$(state "$rc")"
check I '回滚前停服失败：不退迁移（库留在 5）、不装上一版、服务在跑、退出码 3' \
  test "$rc/$(db_top)/$(grep -cx 'install v1.0.0' "$T/order.log")/$([ -f "$T/running" ] && echo up)" = 3/5/0/up

# J：80/443 归别的反向代理（PANDORA_SKIP_NGINX=1），回滚包（装着的那一版）的 install.sh 不认这个开关：改任何东西之前拒绝
reset_install
make_tree "$T/v1" v1.0.0 3 OLDNGINX; realistic_install "$T/v1"
cp "$T/v1/bin/pandora" "$SB/opt/pandora/bin/pandora"
make_tree "$T/v3" v3.0.0 5 UNIT2; realistic_install "$T/v3"
rc=0; install_to "$T/v3" PANDORA_SKIP_NGINX=1 || rc=$?
echo "J 实际：$(state "$rc")"
check J '回滚包不认 PANDORA_SKIP_NGINX 就不装：没备份、程序库服务都没动' \
  test "$rc/$(bin_max)/$(db_top)/$(order_lines)/$(grep -c '回滚用的包' "$T/out")" = 1/3/3/0/1

# H：install 拿不到回滚包（下载失败），或回滚包里的程序与装着的不同：改任何东西之前拒绝，不备份、不停服
reset_install
make_tree "$T/v3" v3.0.0 5 UNIT2; realistic_install "$T/v3"
rc=0; run PANDORA_UPGRADE_TREE="$T/v3" PANDORA_UPGRADE_PREV_TREE= bash "$UP" install || rc=$?
echo "H 实际：$(state "$rc")（没有回滚包）"
check H '拿不到回滚包就不装：程序、库、服务都没动，没备份' \
  test "$rc/$(bin_max)/$(db_top)/$([ -f "$T/running" ] && echo up)/$(order_lines)" = 1/3/3/up/0
make_tree "$T/other" v1.0.0 4
rc=0; run PANDORA_UPGRADE_TREE="$T/v3" PANDORA_UPGRADE_PREV_TREE="$T/other" bash "$UP" install || rc=$?
echo "H 实际：$(state "$rc")（回滚包的程序不是装着的）"
check H '回滚包的程序与装着的不同就不装' \
  test "$rc/$(bin_max)/$(db_top)/$(grep -c '不是同一个' "$T/out")/$(order_lines)" = 1/3/3/1/0
# 旧装法第一次 install 明说不要回滚包：照样装、照样观察，不健康时停下（不自动回滚），提示照 RUNBOOK 手动回
make_tree "$T/v3" v3.0.0 5 UNIT2 BROKEN; realistic_install "$T/v3"
rc=0; run PANDORA_UPGRADE_TREE="$T/v3" PANDORA_UPGRADE_PREV_TREE= PANDORA_UPGRADE_NO_ROLLBACK=1 bash "$UP" install || rc=$?
echo "H 实际：$(state "$rc")（PANDORA_UPGRADE_NO_ROLLBACK=1）"
check H 'PANDORA_UPGRADE_NO_ROLLBACK=1：装上、发现不健康、不自动回滚，退出码 1 并指向 RUNBOOK' \
  test "$rc/$(bin_max)/$(grep -c 'RUNBOOK 第 21 章手动回' "$T/out")" = 1/5/2
# 每次结束都有 deploy.sh 读的结论行
check '结论行' '最后一行是「结论：失败」' test "$(tail -n 1 "$T/out" | sed 's/.*结论：/结论：/')" = '结论：失败'

# 在后台起一次升级，等到 <条件> 成立后整组杀掉（kill -9：不跑任何收尾，同断电）
kill_upgrade_when() { # <条件命令> <upgrade 的环境变量…>（KILL_CMD=install 杀的是 install）
  local cond="$1" pid i; shift
  setsid env PATH="$T/bin:$PATH" PANDORA_UPGRADE_SANDBOX="$SB" PANDORA_UPGRADE_WATCH_INTERVAL=1 \
    "$@" bash "$UP" "${KILL_CMD:-upgrade}" >"$T/out.bg" 2>&1 &
  pid=$!
  for i in $(seq 1 100); do eval "$cond" && break; /bin/sleep 0.2; done
  kill -9 -- "-$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true
}
autostart() { tail -n 1 "$T/ops.log" | grep -q '^enable' || grep -q '^enable --quiet' "$T/ops.log"; }

# C、G、I 的恢复途中断电：第二次起新版时公开接口已响应。续做时即使先前的阻碍消失也不能再退库。
for fault in upgrade install stop; do
  reset
  make_tree "$T/v2" v2.0.0 5 BROKEN DOWNGUARD=5
  touch "$T/interrupt-recovery"
  if [ "$fault" = stop ]; then touch "$T/stop_fail"; else touch "$T/guard"; fi
  cmd=install; [ "$fault" != upgrade ] || cmd=upgrade
  KILL_CMD=$cmd kill_upgrade_when '[ -f "$T/recovered" ]' PANDORA_UPGRADE_TREE="$T/v2" PANDORA_UPGRADE_PREV_TREE="$T/v1"
  [ -f "$T/recovered" ] && [ "$(db_top)" = 5 ] || fail "$fault：没有在新版重新响应后中断"
  rm -f "$T/running" "$T/guard" "$T/stop_fail"
  rc=0; run bash "$UP" resume || rc=$?
  echo "恢复中断 $fault 实际：$(state "$rc")"
  check "恢复中断 $fault" '续做不再退库，起回新版交运维，不把失败报成成功' \
    test "$rc/$(bin_max)/$(db_top)/$(grep -c 'migrate down' "$T/out")/$([ -f "$T/running" ] && echo up)/$(sed -n 's/^result=//p' "$st/result")/$([ -f "$st/journal" ] && echo j)" \
    = 3/5/5/0/up/operator/
done

# K
reset
make_tree "$T/v2" v2.0.0 5 HANGAT=5
# 桩分两次写版本和账，等迁移 4 完整落账再模拟断电，避免杀在两次写之间。
kill_upgrade_when 'grep -qx "step=swap" "$st/journal" 2>/dev/null && [ "$(db_top)" = 4 ] && grep -q "^[0-9]* 4 " "$T/ledger"' PANDORA_UPGRADE_TREE="$T/v2" \
  PANDORA_UPGRADE_UNIT=pandora-upgrade-20261219T010203Z
echo "K 被杀时：$(state -)；续做记录 $(sed -n 's/^step=//p' "$st/journal" 2>/dev/null)"
rc=0; run bash "$UP" resume || rc=$?
echo "K 实际：$(state "$rc")"
check K '中途被杀后 resume 回到 v1（退掉已跑的 4）、服务在跑、续做记录删掉、结果 rolled-back、恢复开机自启' \
  test "$rc/$(bin_max)/$(db_top)/$([ -f "$T/running" ] && echo up)/$([ -f "$st/journal" ] && echo j)/$(sed -n 's/^result=//p' "$st/result")/$(grep -c '^enable --quiet' "$T/ops.log")" \
  = 2/3/3/up//rolled-back/1
# 自动回滚的结局也按原部署单元与 upgrade 记，面板机拉取任务（run.sh reconcile）按「单元、upgrade、目标版本」找到它
check K '续做回滚的结局记在原部署单元名下（upgrade/rolled-back），results.log 按单元与目标版本找得到' \
  test "$(sed -n 's/^result=//p;s/^action=//p' "$st/results/pandora-upgrade-20261219T010203Z" 2>/dev/null | paste -sd/)/$(awk -F '\t' '$2=="pandora-upgrade-20261219T010203Z" && $3=="upgrade" && $4=="v2.0.0" {print $5}' "$st/results.log" 2>/dev/null)" \
  = upgrade/rolled-back/rolled-back
rc=0; run bash "$UP" resume || rc=$?
check K '没有续做记录时 resume 什么都不做' test "$rc" = 0

# L
reset
make_tree "$T/v2" v2.0.0 5
kill_upgrade_when 'grep -qx "step=started" "$st/journal" 2>/dev/null' PANDORA_UPGRADE_TREE="$T/v2" PANDORA_UPGRADE_WATCH_SECONDS=60 \
  PANDORA_UPGRADE_UNIT=pandora-upgrade-L
rm -f "$T/running"   # 断电：服务也没了
rc=0; run bash "$UP" resume || rc=$?
echo "L 实际：$(state "$rc")"
check L '启动检查期被杀：resume 不退迁移、新版起着、过了启动检查记成功、退出码 0' \
  test "$rc/$(bin_max)/$(db_top)/$([ -f "$T/running" ] && echo up)/$(sed -n 's/^result=//p' "$st/result")" = 0/5/5/up/ok
# 结果按原部署单元与 upgrade 记：面板机的拉取任务（run.sh reconcile）与签名回执按单元名、动作找它
check L '续做的成功结果记在原部署单元名下（action=upgrade）' \
  test "$(sed -n 's/^result=//p;s/^action=//p' "$st/results/pandora-upgrade-L" 2>/dev/null | paste -sd/)" = upgrade/ok
# L2：install 的新版就绪过（也记 started）之后被杀：install.sh 可能是失败退出的，续做不凭启动检查判成功，
#     照「install 中断、新版起过」把这一版装完、不退迁移、交运维（退出码 3）
reset_install
make_tree "$T/v3" v3.0.0 3 UNIT2; realistic_install "$T/v3"
KILL_CMD=install kill_upgrade_when 'grep -qx "step=started" "$st/journal" 2>/dev/null' PANDORA_UPGRADE_TREE="$T/v3" PANDORA_UPGRADE_PREV_TREE="$T/v1"
: >"$T/order.log"
rc=0; run bash "$UP" resume || rc=$?
echo "L2 实际：$(state "$rc")"
check L2 'install 就绪后被杀：续做重装这一版、不判成功、退出码 3' \
  test "$rc/$(grep -cx 'install v3.0.0' "$T/order.log")/$(sed -n 's/^result=//p' "$st/result")" = 3/1/operator

# P
reset
make_tree "$T/v2" v2.0.0 5 SWAPFROM=v1.0.0
run PANDORA_UPGRADE_TREE="$T/v2" bash "$UP" upgrade || true
snapn="$(ls -1 "$st/snapshots" | sort | tail -n 1)"
rc=0; run PANDORA_UPGRADE_EXPECT_FROM=v7.0.0 bash "$UP" rollback "$snapn" || rc=$?
check P '要回滚的故障版本不是生产这一版：退出码 8、什么都不动' test "$rc/$(bin_max)" = 8/5
rc=0; run PANDORA_UPGRADE_EXPECT_FROM=v2.0.0 bash "$UP" rollback "$snapn" || rc=$?
check P '对得上就回滚，结果记 rolled-back、to 是被回滚掉的 v2.0.0' \
  test "$rc/$(bin_max)/$(sed -n 's/^result=//p' "$st/result")/$(sed -n 's/^to=//p' "$st/result")" = 0/3/rolled-back/v2.0.0

# Q：管理接口失败、公开接口只好过一次、两个服务只启动了一个，或只有安装器看到过公开接口就绪。
for fault in WORKERBAD FLASH STARTFAIL PUBLICONLY; do
  reset
  rc=0
  if [ "$fault" = PUBLICONLY ]; then
    make_tree "$T/v2" v2.0.0 5 UNIT2 BROKEN PUBLICONLY
    install_to "$T/v2" || rc=$?
  else
    make_tree "$T/v2" v2.0.0 5 "$fault"
    upgrade_to "$T/v2" || rc=$?
  fi
  echo "Q $fault 实际：$(state "$rc")"
  check "Q $fault" '公开接口服务过：不退迁移、新版留着、交运维、不报完整就绪时间' \
    test "$rc/$(bin_max)/$(db_top)/$(grep -c 'migrate down' "$T/out")/$(sed -n 's/^result=//p' "$st/result")/$(grep -c '^first_ready=' "$st/result")" = 3/5/5/0/operator/0
done

# R：上次只换程序回滚过（v1 的程序跑在迁移 5 的库上，5 早就接收过写入），再 install 新版失败：自动回滚不能退到 v1 的 3
reset
make_tree "$T/v2" v2.0.0 5 SWAPFROM=v1.0.0
upgrade_to "$T/v2" || true
run PANDORA_UPGRADE_EXPECT_FROM=v2.0.0 bash "$UP" rollback "$(ls -1 "$st/snapshots" | sort | tail -n 1)" || true
[ "$(bin_max)/$(db_top)" = 3/5 ] || echo "R 前提不对：$(state -)"
make_tree "$T/v3" v3.0.0 6 UNIT2 FAILAT=6; realistic_install "$T/v3"
rc=0; install_to "$T/v3" || rc=$?
echo "R 实际：$(state "$rc")"
check R 'install 失败回滚：库不低于这次 install 之前的 5、没有退到 3、服务在跑、退出码 3' \
  test "$rc/$(db_top)/$(grep -c 'migrate down --to 3' "$T/out")/$([ -f "$T/running" ] && echo up)" = 3/5/0/up

# S：只换程序的回滚换完程序后断电（程序已是 v1、库在 5、服务停着）：resume 照中断前定的「只换程序」做完，不按换过的程序重新推导
reset
make_tree "$T/v2" v2.0.0 5 SWAPFROM=v1.0.0
upgrade_to "$T/v2" || true
snapd="$st/snapshots/$(ls -1 "$st/snapshots" | sort | tail -n 1)"
rm -f "$T/running"; cp "$T/v1/bin/pandora" "$SB/opt/pandora/bin/pandora"
printf 'step=rollback\nsnap=%s\nfrom=v1.0.0\nto=v2.0.0\nstarted=1\nrb=swap\n' "$snapd" >"$st/journal"
rc=0; run bash "$UP" resume || rc=$?
echo "S 实际：$(state "$rc")"
check S '只换程序回滚中断：resume 回到 v1、迁移留在 5、服务在跑、续做记录删掉、退出码 2' \
  test "$rc/$(bin_max)/$(db_top)/$([ -f "$T/running" ] && echo up)/$([ -f "$st/journal" ] && echo j)" = 2/3/5/up/

# T：上一次变更没做完（续做记录在）：别的变更拒绝（忙）且不动续做记录；快照不在时 resume 用装着的程序起回来、冻结交运维
reset
printf 'step=swap\nsnap=%s\nfrom=v1.0.0\nto=v2.0.0\n' "$st/snapshots/gone" >"$T/journal.want"
mkdir -p "$st"; cp "$T/journal.want" "$st/journal"
make_tree "$T/v2" v2.0.0 5
rc=0; upgrade_to "$T/v2" || rc=$?
check T '有续做记录时 upgrade 拒绝（忙）、什么都不动、续做记录原样' \
  test "$rc/$(bin_max)/$(cmp -s "$T/journal.want" "$st/journal" && echo same)" = 4/3/same
rm -f "$T/running"
rc=0; run bash "$UP" resume || rc=$?
echo "T 实际：$(state "$rc")"
check T '快照不在：resume 用装着的程序起回来、结果 operator、删续做记录、退出码 3' \
  test "$rc/$([ -f "$T/running" ] && echo up)/$(sed -n 's/^result=//p' "$st/result")/$([ -f "$st/journal" ] && echo j)" = 3/up/operator/

# 已经开卡：库与快照版本相同也不能光凭版本放行。故意让快照记录的库比程序新。
reset
make_tree "$T/v2" v2.0.0 3 SWAPFROM=v1.0.0
upgrade_to "$T/v2" || fail '开卡前升级'
foreign_up 231
snap=$(echo "$SB"/var/lib/pandora-upgrade/snapshots/*)
sed -i 's/^DB_VERSION=.*/DB_VERSION=231/' "$snap/snapshot.env"
echo t >"$T/cards"
: >"$T/order.log"
if run PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" rollback; then fail '礼品卡：旧程序不能接手'; fi
grep -q '礼品卡' "$T/out" && ! grep -qx stop "$T/order.log" || fail '礼品卡：停服前应拒绝'
echo unknown >"$T/cards"
if run bash "$UP" rollback; then fail '礼品卡：未知结果不能放行'; fi
echo f >"$T/cards"; touch "$T/late-card"
rc=0; run bash "$UP" rollback || rc=$?
[ "$rc" = 3 ] && [ -f "$T/running" ] && cmp -s "$SB/opt/pandora/bin/pandora" "$T/v2/bin/pandora" || fail '礼品卡：停服间隙写入应恢复当前程序并冻结'
rm "$T/late-card"
echo t >"$T/cards"
if run PANDORA_UPGRADE_TREE="$T/v1" PANDORA_UPGRADE_CONFIRM_DOWN=1 bash "$UP" install; then fail '礼品卡：install 不得降级'; fi
grep -q '礼品卡' "$T/out" || fail '礼品卡：install 应在退迁移之前拒绝'
results+=('PASS 礼品卡：旧版、查询异常、停服间隙开卡、确认降级均不能绕过')

# 模拟同一版号下替换了候选程序：值班回滚必须拒绝；恢复原文件后才允许接手。
digest=$(sha256sum "$snap/bin/pandora" | cut -c1-64)
echo "PANDORA_RECOVERY_SHA256=$digest" >>"$SB/opt/pandora/release.env"
echo '# changed' >>"$snap/bin/pandora"
rc=0; run PANDORA_UPGRADE_EXPECT_FROM=v2.0.0 bash "$UP" rollback "${snap##*/}" || rc=$?
[ "$rc" = 1 ] && grep -q '礼品卡' "$T/out" && [ -f "$T/running" ] || fail '礼品卡：文件变化必须在停服前拒绝'
cp "$T/v1/bin/pandora" "$snap/bin/pandora"
rc=0; run PANDORA_UPGRADE_EXPECT_FROM=v2.0.0 bash "$UP" rollback "${snap##*/}" || rc=$?
[ "$rc" = 0 ] && [ -f "$T/running" ] && cmp -s "$snap/bin/pandora" "$SB/opt/pandora/bin/pandora" || fail '礼品卡：已验证文件应能恢复'
results+=('PASS 礼品卡：值班回滚拒绝被替换的程序，原文件可恢复')

# 换版中断与反向安装：回滚该信的恢复摘要是换版前核过的那一对，不是出事时 release.env 里的。
# gift_meta <包> <恢复摘要>：发版时写进 release-artifact.env 的两项（同 build-release.sh），重算 SHA256SUMS
gift_meta() {
  printf 'PANDORA_RECOVERY_SHA256=%s\nPANDORA_BINARY_SHA256=%s\n' "$2" "$(sha256sum "$1/bin/pandora" | cut -c1-64)" >>"$1/deploy/release-artifact.env"
  (cd "$1" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
}
sum_of() { sha256sum "$1" | cut -c1-64; }
# 装着 v2（迁移 232，开卡之前升上来的），之后开了卡；$1 是 v2 验证过、可以回去的旧程序（可空）
gift_base() {
  reset; echo f >"$T/cards"
  make_tree "$T/v2" v2.0.0 232; gift_meta "$T/v2" "${1:-}"
  upgrade_to "$T/v2" || fail '礼品卡：开卡前升到 v2'
  echo t >"$T/cards"
}

# 升级断电在换完程序、写 release.env 之前：续做应回到快照里的 v2（v3 发版时验证过它），不能冻结在半装的 v3 上
gift_base
make_tree "$T/v3" v3.0.0 233 HANGAT=233; gift_meta "$T/v3" "$(sum_of "$T/v2/bin/pandora")"
kill_upgrade_when 'grep -qx step=swap "$st/journal" 2>/dev/null && grep -q HANGAT "$SB/opt/pandora/bin/pandora"' PANDORA_UPGRADE_TREE="$T/v3"
cp "$T/v2/deploy/release-artifact.env" "$SB/opt/pandora/release.env"
rc=0; run bash "$UP" resume || rc=$?
echo "礼品卡断电续做 实际：$(state "$rc")"
check 礼品卡 '升级断电在写 release.env 之前：续做按换版前记下的恢复摘要回到 v2（退出码 2）' \
  test "$rc/$(bin_max)/$(db_top)/$([ -f "$T/running" ] && echo up)" = 2/232/232/up

# 反向 install（v2 回到它验证过的 v1.5）：v1.5 出事时应回到 v2，不能拿 v1.5 自己的恢复摘要把 v2 拒掉
make_tree "$T/v15" v1.5.0 232 LATECRASH=1; gift_meta "$T/v15" ''
gift_base "$(sum_of "$T/v15/bin/pandora")"
rc=0; install_to "$T/v15" || rc=$?
echo "礼品卡反向 install 实际：$(state "$rc")"
check 礼品卡 '反向 install 出事：回到装之前的 v2（退出码 2）' \
  test "$rc/$(cmp -s "$SB/opt/pandora/bin/pandora" "$T/v2/bin/pandora" && echo v2)" = 2/v2
# install 中途断电（v3 已起过），之后有人换掉了 v3 的包（连 SHA256SUMS 一起）：续做不能装换过的包；包没动时照常装完
gift_install_killed() {
  gift_base
  make_tree "$T/v3" v3.0.0 233 HANGAT=233; gift_meta "$T/v3" "$(sum_of "$T/v2/bin/pandora")"
  KILL_CMD=install kill_upgrade_when 'grep -qx live=1 "$st/journal" 2>/dev/null && grep -q HANGAT "$SB/opt/pandora/bin/pandora"' \
    PANDORA_UPGRADE_TREE="$T/v3" PANDORA_UPGRADE_PREV_TREE="$T/v2"
  touch "$T/nohang"
}
gift_install_killed
make_bin "$T/v3/bin/pandora" 233 EVIL
(cd "$T/v3" && find bin deploy geoip pdnd-dist -type f -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
: >"$T/order.log"
rc=0; run bash "$UP" resume || rc=$?
echo "礼品卡 install 续做（包被换）实际：$(state "$rc")"
check 礼品卡 'install 续做时包被换掉：拒绝（不跑它的 install.sh，结果 failed）' \
  test "$([ "$rc" != 0 ] && echo refused)/$(grep -c '^install ' "$T/order.log")/$(grep -c EVIL "$SB/opt/pandora/bin/pandora")/$(sed -n 's/^result=//p' "$st/result")" \
  = refused/0/0/failed
gift_install_killed
rc=0; run bash "$UP" resume || rc=$?
echo "礼品卡 install 续做（包没动）实际：$(state "$rc")"
check 礼品卡 'install 续做时包没动：把 v3 装完（退出码 3 交运维，迁移 233）' \
  test "$rc/$(bin_max)/$(db_top)/$([ -f "$T/running" ] && echo up)" = 3/233/233/up

printf '%s\n' "${results[@]}"
exit "$FAILED"
