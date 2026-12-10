#!/usr/bin/env bash
# deploy.sh 的契约用例：假 ssh 把远端命令在本机的假面板机上跑（假 systemd-run、systemctl、journalctl），不连生产。
# 管：upgrade、install 在观察窗口过了、守护期开始时以 5 返回，不等守护期跑完（用户 2026-12-10 定，仿 Amp「不干等」）；
# 守护期为 0、观察窗口里就回滚时照旧跟到结束、按结论退出；wait 接着跟到结束（给单元名、或缺省取最近一次），按结论退出；
# rollback 没有守护期，跟到结束。
# DEPLOY_SH=<别的版本的 deploy.sh> 拿它对照跑（2026-12-10 之前的版本在 a、b、c、d 上红）。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
DS="${DEPLOY_SH:-$HERE/deploy.sh}"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
mkdir -p "$W/bin" "$W/units" "$W/home"
export FAKE_DIR="$W" HOME="$W/home"

# 假 ssh：远端命令交给 bash 在本机跑（PATH 里是下面的假命令）；ro-key 之类不在这里测
cat >"$W/bin/ssh" <<'EOF'
#!/usr/bin/env bash
cmd="${*: -1}"
exec bash -c "$cmd"
EOF
cat >"$W/bin/scp" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
# 不真等：远端的 sleep 是空操作
cat >"$W/bin/sleep" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
cat >"$W/bin/install" <<'EOF'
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
run 0 'g rollback 跟到结束' rollback
# i 显式 wait 只看给的那个单元：A 在守护期回滚，之后 B 成功，wait A 仍是 2
tick
scen '2|[t] 守护期：再按观察窗口的口径盯 1500 秒' '9|[t] 结论：已自动回滚' 'END|9'
run 5 'i upgrade A 守护期开始就返回' upgrade v7
ui="$(last_unit)"
tick
scen '2|[t] 结论：成功' 'END|2'
run 0 'i rollback B 成功' rollback
run 2 'i wait A 仍按 A 的结论' wait "$ui"
# h 忙、单元名不合规
tick
scen '1|[t] 结论：忙' 'END|1'
run 4 'h upgrade 忙' upgrade v6
run 64 'h wait 单元名不合规' wait 'pandora-upgrade-x;rm'
exit "$FAILED"
