#!/usr/bin/env bash
# deploy.sh 的契约用例：假 ssh 把远端命令在本机的假面板机上跑（假 systemd-run、systemctl、journalctl），不连生产。
# 管：upgrade、install 在观察窗口过了、守护期开始时以 5 返回，不等守护期跑完（用户 2026-12-10 定，仿 Amp「不干等」）；
# 守护期为 0、观察窗口里就回滚时照旧跟到结束、按面板机上的结果记录（unit 对得上的）退出；wait 接着跟到结束（给单元名、或缺省取最近一次），按结论退出；
# rollback 没有守护期，跟到结束；本检出比面板机上的 upgrade.sh 旧时拒绝、什么都不传（push-tool.sh）。
# 夜里只升回滚只换程序的版本（判据在 release.sh night，那边有用例），这里只测 deploy.sh 照它的结论退出码 6、不起单元。
# DEPLOY_SH=<别的版本的 deploy.sh> 拿它对照跑（2026-12-10 之前的版本在 a、b、c、d 上红，不带 push-tool.sh 的在 j、k 上红，12-11 之前的在 n 上红）。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
DS="${DEPLOY_SH:-$HERE/deploy.sh}"
W="$(mktemp -d)"
REPO_T="$(cd "$HERE/../../.." && pwd -P)"
# deploy.sh 每次从 origin 取这一版的标签（检出不含它就切到标签的 worktree 重跑）：用一个本地裸库扮 origin（git 自己的 insteadOf，
# 脚本里没有开关），用例里的版本都在那里打成指向 HEAD 的标签
git init -q --bare "$W/origin.git"
# CI 的检出是浅的（fetch-depth 1），不开这个推不进裸库（shallow update not allowed）
git -C "$W/origin.git" config receive.shallowUpdate true
git -C "$REPO_T" push -q "$W/origin.git" "HEAD:refs/heads/dev"
for t in v1 v2 v3 v4 v5 v6 v7 v8 v9 v10; do git -C "$W/origin.git" tag "$t" "$(git -C "$REPO_T" rev-parse HEAD)"; done
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.$W/origin.git.insteadOf" GIT_CONFIG_VALUE_0="$(git -C "$REPO_T" remote get-url origin)"
cleanup() {
  git -C "$REPO_T" worktree remove --force /tmp/pandora-deploy-vbehind >/dev/null 2>&1 || true
  git -C "$REPO_T" for-each-ref --format='%(refname)' refs/pandora-deploy/ | while read -r r; do git -C "$REPO_T" update-ref -d "$r"; done
  rm -rf -- "$W"
}
trap cleanup EXIT
FAILED=0
mkdir -p "$W/bin" "$W/units" "$W/home"
# 钟点固定在北京时间中午（release.sh night 的 PANDORA_RELEASE_BJ_TIME），夜里的用例自己改
export FAKE_DIR="$W" HOME="$W/home" PANDORA_RELEASE_BJ_TIME=12:00 PANDORA_DEPLOY_PAUSE_ENV="$W/auto-release.env"
: >"$W/auto-release.env"

# 假 ssh：远端命令交给 bash 在本机跑（PATH 里是下面的假命令），面板机的 /var/lib/pandora-upgrade 换成 $FAKE_DIR/remote；
# ro-key 之类不在这里测
cat >"$W/bin/ssh" <<'EOF'
#!/usr/bin/env bash
cmd="${*: -1}"
# 有 $FAKE_DIR/status_out 时 upgrade.sh status 直接答它（扮生产版本）
case "$cmd" in *"upgrade.sh status"*) [ ! -f "$FAKE_DIR/status_out" ] || exec cat "$FAKE_DIR/status_out" ;; esac
exec bash -c "${cmd//\/var\/lib\/pandora-upgrade/$FAKE_DIR/remote}"
EOF
# 假 scp：prod:<路径> 同样换进 $FAKE_DIR/remote。有 $FAKE_DIR/scp_hook 时先跑它一次（扮另一个检出在这时传完）
cat >"$W/bin/scp" <<'EOF'
#!/usr/bin/env bash
if [ -f "$FAKE_DIR/scp_hook" ]; then h="$FAKE_DIR/scp_hook.run"; mv "$FAKE_DIR/scp_hook" "$h"; bash "$h"; fi
a=(); for x in "$@"; do [ "$x" = -q ] || a+=("$x"); done
d="${a[-1]#prod:}"
cp -- "${a[@]:0:${#a[@]}-1}" "${d//\/var\/lib\/pandora-upgrade/$FAKE_DIR/remote}"
EOF
# 不真等：远端的 sleep 是空操作
cat >"$W/bin/sleep" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
cat >"$W/bin/chmod" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
# 假 systemd-run：记下单元，照 $FAKE_DIR/scenario 演：每行「第几次 is-active<TAB>这时追加的日志」，END<TAB>n 表示第 n 次起不再 active
cat >"$W/bin/systemd-run" <<'EOF'
#!/usr/bin/env bash
u=""; for a in "$@"; do case "$a" in --unit=*) u="${a#--unit=}" ;; esac; done
mkdir -p "$FAKE_DIR/units/$u"
cp "$FAKE_DIR/scenario" "$FAKE_DIR/units/$u/scenario"
echo 0 >"$FAKE_DIR/units/$u/step"
printf '%s\n' "$*" >"$FAKE_DIR/units/$u/argv"
printf '[t] 开始\n' >"$FAKE_DIR/units/$u/log"
EOF
cat >"$W/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
# 只认 is-active --quiet <单元>：每问一次往前走一步
[ "$1" = is-active ] || exit 1
d="$FAKE_DIR/units/${*: -1}"
[ -d "$d" ] || exit 3
n=$(( $(cat "$d/step") + 1 )); echo "$n" >"$d/step"
awk -F'\t' -v n="$n" '$1 == n { print $2 }' "$d/scenario" >>"$d/log"
end="$(awk -F'\t' '$1 == "END" { print $2 }' "$d/scenario")"
# 单元结束时像 upgrade.sh 一样写面板机上的结果记录（deploy.sh 只认它，unit 要对得上）
if [ "$n" -ge "$end" ] && [ ! -f "$d/done" ]; then
  touch "$d/done"
  r="$(grep -o '结论：.*' "$d/log" | tail -n 1)"
  case "$r" in 结论：成功) r=ok ;; 结论：已自动回滚) r=rolled-back ;; 结论：交运维) r=operator ;; 结论：忙) r=busy ;;
    结论：已暂停) r=paused ;; 结论：冻结中) r=frozen ;; 结论：计划变了) r=plan-changed ;; *) r=failed ;; esac
  # 手动回滚成功时 upgrade.sh 写 rolled-back（被回滚掉的那一版冻结），与自动回滚同一个结果
  [ "$r" != ok ] || ! grep -q 'upgrade.sh rollback ' "$FAKE_DIR/units/${*: -1}/argv" || r=rolled-back
  mkdir -p "$FAKE_DIR/remote"; printf 'unit=%s\nresult=%s\nreason=测试\n' "${*: -1}" "$r" >"$FAKE_DIR/remote/result"
fi
[ "$n" -lt "$end" ]
EOF
cat >"$W/bin/journalctl" <<'EOF'
#!/usr/bin/env bash
if [ "$1" = -F ]; then ls "$FAKE_DIR/units" | sed 's/$/.service/'; echo other.service; exit 0; fi
u=""; while [ $# -gt 0 ]; do [ "$1" != -u ] || u="$2"; shift; done
cat "$FAKE_DIR/units/$u/log"
EOF
chmod 0755 "$W"/bin/*
export PATH="$W/bin:$PATH"

scen() { printf '%s\n' "$@" | tr '|' '\t' >"$W/scenario"; }
run() { # <期望退出码> <用例> deploy.sh 的参数…
  local want="$1" name="$2" rc=0; shift 2
  bash "$DS" "$@" >"$W/out" 2>&1 || rc=$?
  if [ "$rc" = "$want" ]; then echo "PASS $name：退出码 $rc"
  else echo "FAIL $name：期望退出码 $want，实际 $rc：$(tail -n 3 "$W/out" | tr '\n' ' ')"; FAILED=1; fi
}
# 单元名按秒取，两次升级之间隔开一秒，免得同名
tick() { /bin/sleep 1.1; }
last_unit() { ls "$W/units" | sort | tail -n 1; }
step_of() { cat "$W/units/$1/step"; }

# a 守护期开始就返回 5，单元还在跑（第 3 步出现守护期，第 50 步才结束）
scen '1|[t] 观察窗口' '3|[t] 守护期：再按观察窗口的口径盯 1500 秒' '50|[t] 结论：成功' 'END|50'
run 5 'a upgrade 守护期开始就返回' upgrade v1
ua="$(last_unit)"
if [ "$(step_of "$ua")" -lt 50 ] && grep -q "deploy.sh wait $ua" "$W/out"; then echo "PASS a：没等守护期，提示了 wait $ua"
else echo "FAIL a：跟到了第 $(step_of "$ua") 步或没提示 wait：$(tail -n 2 "$W/out" | tr '\n' ' ')"; FAILED=1; fi
# b wait 接着跟到结束，按结论退出
run 0 'b wait <单元> 跟到成功' wait "$ua"
# c 守护期里回滚：wait 退 2
tick
scen '2|[t] 守护期：再按观察窗口的口径盯 1500 秒' '9|[t] 结论：已自动回滚' 'END|9'
run 5 'c install 守护期开始就返回' install v2
run 2 'c wait（缺省最近一次）守护期里回滚' wait
# d 守护期里不健康、要退迁移：交运维 3
tick
scen '2|[t] 守护期：再按观察窗口的口径盯 1500 秒' '9|[t] 结论：交运维' 'END|9'
run 5 'd upgrade 守护期开始就返回' upgrade v3
run 3 'd wait 交运维' wait
# e 守护期为 0（只改前端的版本）：没有守护期那一行，跟到结束
tick
scen '2|[t] 观察窗口' '4|[t] 结论：成功' 'END|4'
run 0 'e upgrade 不守：跟到成功' upgrade v4
# f 观察窗口里出事：没到守护期就回滚，跟到结束退 2
tick
scen '2|[t] 观察窗口里不健康' '4|[t] 结论：已自动回滚' 'END|4'
run 2 'f upgrade 观察窗口里回滚' upgrade v5
# g rollback 没有守护期一说：即使日志里有那一行也跟到结束
tick
scen '2|[t] 守护期：再按观察窗口的口径盯 1500 秒' '5|[t] 结论：成功' 'END|5'
PANDORA_UPGRADE_EXPECT_FROM=v5 run 2 'g rollback 跟到结束' rollback 20261212T000000Z
grep -q 'PANDORA_UPGRADE_EXPECT_FROM=v5' "$W/units/$(last_unit)/argv" || { echo "FAIL g：没把故障版本交给面板机"; FAILED=1; }
# g2 值班回滚不给快照名或故障版本：拒绝、不起单元
before="$(ls "$W/units" | wc -l)"
run 64 'g2 rollback 不给快照名' rollback
PANDORA_UPGRADE_EXPECT_FROM= run 64 'g2 rollback 不给故障版本' rollback 20261212T000000Z
[ "$(ls "$W/units" | wc -l)" = "$before" ] || { echo "FAIL g2：起了单元"; FAILED=1; }
# i 显式 wait 只看给的那个单元：A 在守护期回滚，之后 B 成功，wait A 仍是 2
tick
scen '2|[t] 守护期：再按观察窗口的口径盯 1500 秒' '9|[t] 结论：已自动回滚' 'END|9'
run 5 'i upgrade A 守护期开始就返回' upgrade v7
ui="$(last_unit)"
tick
scen '2|[t] 结论：成功' 'END|2'
PANDORA_UPGRADE_EXPECT_FROM=v7 run 2 'i rollback B 成功' rollback 20261212T000000Z
run 2 'i wait A 仍按 A 的结论' wait "$ui"
# h 忙、单元名不合规
tick
scen '1|[t] 结论：忙' 'END|1'
run 4 'h upgrade 忙' upgrade v6
run 64 'h wait 单元名不合规' wait 'pandora-upgrade-x;rm'
# o 新的结局：疑似外部故障只暂停 10，冻结中拒绝 11；结果记录不是这个单元的（别的升级写的）不认，记失败
tick; scen '2|[t] 观察窗口' '4|[t] 结论：已暂停' 'END|4'
run 10 'o 观察窗口里疑似外部故障：暂停' upgrade v10
tick; scen '1|[t] 结论：冻结中' 'END|1'
run 11 'o 冻结中：拒绝' upgrade v10
tick; scen '1|[t] 结论：成功' 'END|1'
run 0 'o fault 跟到结束' fault v10 '登录全挂 500'
grep -q 'PANDORA_UPGRADE_FAULT_REASON_B64=' "$W/units/$(last_unit)/argv" && grep -q 'upgrade.sh fault v10$' "$W/units/$(last_unit)/argv" \
  || { echo "FAIL o：fault 的原因没经环境变量传：$(cat "$W/units/$(last_unit)/argv")"; FAILED=1; }
ux="$(last_unit)"; printf 'unit=pandora-upgrade-other\nresult=ok\n' >"$W/remote/result"
run 1 'o 结果记录不是这个单元的：不认' wait "$ux"

# n 夜里（用户 2026-12-11 定）：生产版本读不出来时判不了回滚会不会退迁移，不升，退出码 6、不起单元；PANDORA_UPGRADE_NIGHT_OK 已不放行（12-12 定：绕过安全检查没有放行入口）
tick; scen '1|[t] 结论：成功' 'END|1'
before="$(ls "$W/units" | wc -l)"
PANDORA_RELEASE_BJ_TIME=23:30 run 6 'n 夜里判不了：不升' upgrade v9
if [ "$(ls "$W/units" | wc -l)" = "$before" ] && grep -q '夜里不升 v9' "$W/out"; then echo "PASS n：没起单元"
else echo "FAIL n：起了单元或没说清：$(tail -n 2 "$W/out" | tr '\n' ' ')"; FAILED=1; fi
PANDORA_RELEASE_BJ_TIME=23:30 run 6 'n 夜里 install 新版本：不装' install v9
PANDORA_RELEASE_BJ_TIME=23:30 PANDORA_UPGRADE_NIGHT_OK=1 run 6 'n 夜里带放行开关也不升' upgrade v9

# n2 停止部署（三档暂停的第二档，dev 上 DEPLOY_PAUSED=1）：upgrade、install 新版本退 12、不起单元；paused 打两档；读不到退 4
printf 'AUTO_RELEASE=on\nDEPLOY_PAUSED=1\n' >"$W/auto-release.env"
before="$(ls "$W/units" | wc -l)"
run 12 'n2 停止部署：不升' upgrade v9
run 12 'n2 停止部署：不 install 新版本' install v9
if [ "$(ls "$W/units" | wc -l)" = "$before" ] && grep -q 'DEPLOY_PAUSED=1' "$W/out"; then echo "PASS n2：没起单元"
else echo "FAIL n2：起了单元或没说清：$(tail -n 2 "$W/out" | tr '\n' ' ')"; FAILED=1; fi
run 0 'n2 paused 打两档' paused
grep -qx 'DEPLOY_PAUSED=1' "$W/out" && grep -qx 'RELEASE_PAUSED=0' "$W/out" && echo "PASS n2：paused" || { echo "FAIL n2：paused 输出 $(cat "$W/out")"; FAILED=1; }
PANDORA_DEPLOY_PAUSE_ENV="$W/nonexist" run 4 'n2 读不到暂停开关：算忙' upgrade v9
# install 回到比生产旧的是回滚：停止部署、读不到开关都不挡，并把生产版本交给面板机持锁再核
printf '程序：v10(x)\n' >"$W/status_out"; tick; scen '1|[t] 结论：成功' 'END|1'
PANDORA_DEPLOY_PAUSE_ENV="$W/nonexist" bash "$DS" install v9 >"$W/out" 2>&1 || true
grep -q '是回滚，不看停止部署' "$W/out" && grep -q 'PANDORA_UPGRADE_EXPECT_FROM=v10' "$W/units/$(last_unit)/argv" \
  && echo "PASS n2：回滚不受停止部署挡、带上生产版本" || { echo "FAIL n2：回滚被挡或没带生产版本：$(tail -n 3 "$W/out" | tr '\n' ' ')"; FAILED=1; }
rm -f "$W/status_out"
: >"$W/auto-release.env"

# n3 检出不含要装的版本（运维检出落后）：在 /tmp 的 worktree 里切到那个标签、用它的 deploy.sh 重跑，不拿旧检出的 upgrade.sh 去升
vb="$(GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test \
  git -C "$REPO_T" commit-tree "HEAD^{tree}" -p HEAD -m 'deploy test: 比检出新的版本')"
git -C "$REPO_T" push -q "$W/origin.git" "$vb:refs/tags/vbehind"
bash "$DS" upgrade vbehind >"$W/out" 2>&1 || true
grep -q '不含 vbehind，改用 vbehind 自己的脚本' "$W/out" && [ "$(git -C /tmp/pandora-deploy-vbehind rev-parse HEAD)" = "$vb" ] \
  && echo "PASS n3：切到标签的 worktree 重跑" || { echo "FAIL n3：没切到标签：$(head -n 3 "$W/out" | tr '\n' ' ')"; FAILED=1; }
run 1 'n3 没有这个版本的标签：不升' upgrade vnosuchtag
# 控制接口版本：deploy.sh 与 upgrade.sh 同值
[ "$(sed -n 's/^CONTROL_API=//p' "$DS")" = "$(sed -n 's/^CONTROL_API=//p' "$REPO_T/panel/deploy/upgrade.sh")" ] \
  && echo "PASS n3：CONTROL_API 两边同值" || { echo "FAIL n3：deploy.sh 与 upgrade.sh 的 CONTROL_API 不同"; FAILED=1; }

# j 本检出比面板机上的 upgrade.sh 旧时拒绝、什么都不传（12-10 旧检出覆盖了面板机上较新的 node-round.sh）
T="$W/remote/tool" UP="$HERE/../../../panel/deploy/upgrade.sh"
head_t="$(git -C "$HERE" log -1 --format=%ct HEAD)"
sha() { sha256sum "$1" | cut -c1-64; }
newer() { # 面板机上的 upgrade.sh 换成别的内容，来历记成比本检出 HEAD 晚 <秒数>（负数是更早）、提交号 <提交号>
  printf '# 面板机上的另一版\n' >"$T/upgrade.sh"
  printf '%s %s %s\n' "$((head_t + $1))" "$2" "$(sha "$T/upgrade.sh")" >"$T/upgrade.sh.src"
}
units() { ls "$W/units" | wc -l; }
tick; scen '1|[t] 结论：成功' 'END|1'
before="$(units)"
newer 3600 ffffffffffffffffffffffffffffffffffffffff
run 1 'j 面板机上的更新：拒绝' upgrade v8
if [ "$(units)" = "$before" ] && grep -q '面板机上的另一版' "$T/upgrade.sh" && grep -q '比本检出 HEAD' "$W/out" && grep -q '先更新检出' "$W/out"
then echo "PASS j：没起单元、没覆盖，说清是哪个文件、要先更新检出"
else echo "FAIL j：起了单元、覆盖了或没说清：$(tail -n 3 "$W/out" | tr '\n' ' ')"; FAILED=1; fi
# k 面板机上的更旧、没有来历、来历与文件对不上（不带检查的旧检出传过）：照旧覆盖并记下本检出的来历
for c in old nosrc mismatch; do
  tick; newer -3600 0000000000000000000000000000000000000000
  case "$c" in nosrc) rm -f "$T/upgrade.sh.src" ;; mismatch) printf '# 又被改过\n' >"$T/upgrade.sh" ;; esac
  run 0 "k 面板机上的 $c：覆盖" upgrade v8
  if cmp -s "$UP" "$T/upgrade.sh" && [ "$(cat "$T/upgrade.sh.src")" = "$head_t $(git -C "$HERE" rev-parse HEAD) $(sha "$UP")" ]
  then echo "PASS k $c：传上了本检出的 upgrade.sh、来历是本检出 HEAD"
  else echo "FAIL k $c：$(cat "$T/upgrade.sh.src")"; FAILED=1; fi
done
# l 内容相同、来历更新：照常升级，来历不被改旧
tick
printf '%s %s %s\n' "$((head_t + 3600))" eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee "$(sha "$UP")" >"$T/upgrade.sh.src"
run 0 'l 同内容、来历更新：照常' upgrade v8
if grep -q '^[0-9]* eeee' "$T/upgrade.sh.src"; then echo "PASS l：来历没被改旧"; else echo "FAIL l：来历被改成了 $(cat "$T/upgrade.sh.src")"; FAILED=1; fi
# m 交错：本检出已传进暂存、还没换上时，另一个更新的检出传完了（核对时还是旧的）。持锁再核对，拒绝、不盖回去
tick
newer -3600 0000000000000000000000000000000000000000
cat >"$W/scp_hook" <<EOF
printf '# 更新的检出传的\\n' >"$T/upgrade.sh"
printf '%s %s %s\\n' "$((head_t + 3600))" dddddddddddddddddddddddddddddddddddddddd "\$(sha256sum "$T/upgrade.sh" | cut -c1-64)" >"$T/upgrade.sh.src"
EOF
before="$(units)"
run 1 'm 交错：别的检出先换上了更新的' upgrade v8
if [ "$(units)" = "$before" ] && grep -q '更新的检出传的' "$T/upgrade.sh" && grep -q '^[0-9]* dddd' "$T/upgrade.sh.src" && [ -z "$(ls -A "$T" | grep '^\.push\.' | grep -vx '\.push\.lock')" ]
then echo "PASS m：没盖回去、来历还是更新的那个、暂存目录清掉了"
else echo "FAIL m：$(cat "$T/upgrade.sh.src")；$(ls -A "$T" | tr '\\n' ' ')"; FAILED=1; fi
exit "$FAILED"
