#!/usr/bin/env bash
# upgrade.sh 出事时的自动发现与自动回滚（install 的观察窗口与自动回滚、观察窗口之后的守护期、自动回滚退不动迁移时不停服）。
# 桩在 upgrade_mock_lib.sh。每个场景断言应有的样子，失败时打印实际状态；对着 2026-12-08 之前的 upgrade.sh
# （UPGRADE_SH=<那一版> bash upgrade_rollback_mock_test.sh）七个全红，这就是撤掉修复后的对照。
# 场景（括号里是修之前的样子）：
#   A install 装上的新版起来以后 readyz 503：应自动回到上一版（修之前：报「install 完成」，坏着）
#   B install 中途迁移失败（真 install.sh 先停服再迁移）：应退掉已跑的迁移、回到上一版、服务在跑（修之前：停着服退出）
#   C install 回滚要退的迁移被 Down 守卫拦住（同 00220 有退款先到的挂账案）：不能留着停服，应把服务起回来、退出码 3
#   D upgrade 观察窗口（5 分钟）之后才开始崩溃重启，这一版验证过只换程序：守护期里应自动回滚（修之前：报成功，一直崩）
#   E 同 D，但这一版回滚要退迁移：不自动退迁移（会丢数据），退出码 3 交运维（修之前：报成功）
#   F 同 D，这一版没有迁移：守护期里自动回滚
#   G upgrade 的自动回滚要退的迁移被 Down 守卫拦住：不能留着停服，应把服务起回来、退出码 3（修之前：停着服退出）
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
install_to() { local tree="$1"; shift; run PANDORA_UPGRADE_TREE="$tree" PANDORA_UPGRADE_GUARD_SECONDS=4 "$@" bash "$UP" install; }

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

upgrade_guard() { local tree="$1"; shift; run PANDORA_UPGRADE_TREE="$tree" PANDORA_UPGRADE_GUARD_SECONDS=6 "$@" bash "$UP" upgrade; }
# D：观察窗口 2 次检查（两个服务，第 1–6 次查 NRestarts），之后才崩
reset
make_tree "$T/v2" v2.0.0 5 SWAPFROM=v1.0.0 LATECRASH=6
rc=0; upgrade_guard "$T/v2" || rc=$?
echo "D 实际：$(state "$rc")；重启次数 $(cat "$T/restarts" 2>/dev/null || echo 0)"
check D '窗口之后才崩、验证过只换程序：守护期里自动回滚，只换程序（程序 3、库留在 5、退出码 2）' \
  test "$rc/$(bin_max)/$(db_top)/$([ -f "$T/running" ] && echo up)" = 2/3/5/up

# E
reset
make_tree "$T/v2" v2.0.0 5 LATECRASH=6
rc=0; upgrade_guard "$T/v2" || rc=$?
echo "E 实际：$(state "$rc")"
check E '窗口之后才崩、回滚要退迁移：不自动退（库留在 5），退出码 3 交运维' \
  test "$rc/$(db_top)" = 3/5

# F
reset
make_tree "$T/v2" v2.0.0 3 LATECRASH=6
rc=0; upgrade_guard "$T/v2" || rc=$?
echo "F 实际：$(state "$rc")"
check F '窗口之后才崩、没有迁移：守护期里自动回滚（退出码 2）' \
  test "$rc/$([ -f "$T/running" ] && echo up)" = 2/up

# G：upgrade 观察窗口里不健康，这一版没验证过只换程序，自动回滚要退的迁移被 Down 守卫拦住
reset
make_tree "$T/v2" v2.0.0 5 BROKEN DOWNGUARD=5
touch "$T/guard"
rc=0; run PANDORA_UPGRADE_TREE="$T/v2" bash "$UP" upgrade || rc=$?
echo "G 实际：$(state "$rc")"
check G '自动回滚退不动迁移时不留着停服：服务在跑、退出码 3' \
  test "$rc/$([ -f "$T/running" ] && echo up)" = 3/up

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

printf '%s\n' "${results[@]}"
exit "$FAILED"
