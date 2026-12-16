#!/usr/bin/env bash
# prod-upgrade.sh 的契约用例：假 ssh 把远端命令在本机的假面板机上跑（真 node-round.sh 在 NODE_ROUND_SANDBOX 里、假 pandora fleet、
# 假 psql.sh），假 sleep 让面板机每次「等一会儿」就 tick 一下，不连生产。
# 管：status 列出没升的与原因；plan nodes 按名字点名（含糊的拒绝）、--except 进暂不升名单、点到暂不升名单的阻塞、夜里阻塞；
# 待恢复清单在 status 里列出、挡住节点计划，revert-clear 移出；apply 只认没过期、没执行过的计划，节点端与计划锁定的不同退出码 8、什么都不动；点名升级经面板机的同一个执行程序下发、
# 逐台结果、完成以 0 返回；--hold-rest 暂停放量和补升；resume 不替人出计划；旧脚本不能执行节点计划；unskip 移出名单。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
PU="${PROD_UPGRADE_SH:-$HERE/prod-upgrade.sh}"
NR="$HERE/node-round.sh"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
fail() { printf 'prod-upgrade test: FAIL %s\n' "$*" >&2; [ ! -f "$W/out" ] || tail -n 30 "$W/out" >&2; exit 1; }
SB="$W/sb" G="$W/sb/var/lib/pandora-node-round"
mkdir -p "$W/bin" "$SB/opt/pandora/deploy" "$SB/opt/pandora/pdnd-dist" "$SB/opt/pandora/bin" "$SB/run" "$SB/var/lib/pandora-upgrade/tool" "$W/probe" "$G/samples"
A=0190a0b1-0000-7000-8000-00000000000a B=0190a0b1-0000-7000-8000-00000000000b
C=0190a0b1-0000-7000-8000-00000000000c D=0190a0b1-0000-7000-8000-00000000000d
# 「现在」是今天北京时间 10:00（node-round.sh 的 NODE_ROUND_NOW，prod-upgrade.sh 的 PANDORA_RELEASE_BJ_TIME）
NOW=$(TZ=Asia/Shanghai date -d "$(TZ=Asia/Shanghai date +%F) 10:00" +%s)
export FAKE="$W" SB NR NODE_ROUND_NOW="$NOW" NODE_ROUND_PROBE_DIR="$W/probe" PANDORA_RELEASE_BJ_TIME=10:00 \
  PANDORA_PROD_UPGRADE_STATE="$W/plans" PANDORA_DEPLOY_PAUSE_ENV="$W/auto-release.env" PANDORA_PROD_UPGRADE_POLL=1 PANDORA_PROD_UPGRADE_WAIT=60 AMP_CURRENT_THREAD_ID=T-test PATH="$W/bin:$PATH"

printf 'AUTO_RELEASE=on\n' >"$W/auto-release.env"
printf 'PANDORA_RELEASE_VERSION=v2\n' >"$SB/opt/pandora/release.env"
printf '{"version":"v9","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
printf '%s\t1\t2\t100\t500\t1000\t1\n%s\t1\t1\t80\t400\t800\t1\n%s\t1\t2\t100\t500\t1000\t1\n%s\t1\t1\t90\t450\t900\t1\n' "$A" "$B" "$C" "$D" >"$W/rows"
cat >"$SB/opt/pandora/deploy/psql.sh" <<'EOF'
#!/usr/bin/env bash
if [[ $* == *'/* probe names */'* ]]; then
  [ ! -f "$FAKE/names" ] || cat "$FAKE/names"; exit
fi
if [[ $* == *'/* wave jobs */'* ]]; then
  jq -r '.servers[] | select(.last=="succeeded" and .ver=="v9") | .id' "$FAKE/state.json"; exit
fi
cat "$FAKE/rows"
EOF
chmod 0755 "$SB/opt/pandora/deploy/psql.sh"
# 假 pandora fleet：服务器在 state.json；发出去的那台下一次列表就升上了（outcome 改结局）
cat >"$SB/opt/pandora/bin/pandora" <<'PY'
#!/usr/bin/env python3
import json, os, sys
F = os.environ["FAKE"] + "/state.json"
st = json.load(open(F)); a = sys.argv[1:]
if a[:2] == ["fleet", "servers"]:
    for s in st["servers"]:
        if s.get("last") == "sent":
            o = st.get("outcome", {}).get(s["id"], "succeeded"); s["last"] = o
            if o == "succeeded": s["ver"], s["avail"] = st["target"], "up_to_date"
        print("\t".join([s["id"], s["name"], s.get("online", "online"), s["ver"], "2", "2", s["avail"], st["target"],
                         s.get("last", "-"), "-", st["target"] if s.get("last") else "-", "-"]))
elif a[:2] == ["fleet", "upgrade"]:
    open(os.environ["FAKE"] + "/events", "a").write("upgrade " + " ".join(a[2:]) + "\n")
    with open(os.environ["FAKE"] + "/batches", "a") as log:
        print(os.environ["NODE_ROUND_NOW"], *a[2:], file=log)
    for i in a[2:]:
        next(x for x in st["servers"] if x["id"] == i)["last"] = "sent"; print("%s\tsent\t%s" % (i, st["target"]))
else: sys.exit("fake pandora: " + " ".join(a))
json.dump(st, open(F, "w"))
PY
chmod 0755 "$SB/opt/pandora/bin/pandora"
fleet_state() {
  jq -n --arg a "$A" --arg b "$B" --arg c "$C" --arg d "$D" --argjson x "${1:-{\}}" '{target: "v9", servers: [
    {id: $a, name: "台湾家宽1-bage"}, {id: $b, name: "日本家宽sonet"}, {id: $c, name: "香港hkt2-vv"}, {id: $d, name: "华为曼谷"}]
    | map(. + {ver: "v8", avail: "available"})} * $x' >"$W/state.json"
  : >"$W/events"
}
# 假 ssh：面板机上的路径换进沙盒，node-round.sh 换成本检出的（NODE_ROUND_SANDBOX 下跑）
cat >"$W/bin/ssh" <<'EOF'
#!/usr/bin/env bash
while [ "${1:-}" != prod ]; do shift; done; shift
cmd="$*"
if [[ $cmd == *'/node-round.sh status --ro' && -n ${ROUND_STATUS:-} ]]; then
  printf 'RELEASE_MODE=explicit\n%s\n' "$ROUND_STATUS"
  exit 0
fi
if [[ $cmd == *'/node-round.sh status --ro' && -n ${OLD_SCRIPT:-} ]]; then
  echo ROUND=none
  [ "$OLD_SCRIPT" = missing ] || echo "RELEASE_MODE=$OLD_SCRIPT"
  exit 0
fi
[[ $cmd != *'/node-round.sh '* ]] || echo "$cmd" >>"$FAKE/commands"
if [[ $cmd == *'/node-round.sh publish start '* && -n ${PUBLISH_BUSY:-} ]]; then exit 6; fi
cmd="${cmd//\/var\/lib\/pandora-upgrade\/tool\/node-round.sh/$NR}"
cmd="${cmd//\/var\/lib\/pandora-upgrade/$SB/var/lib/pandora-upgrade}"
cmd="${cmd//\/opt\/pandora/$SB/opt/pandora}"
NODE_ROUND_SANDBOX="$SB" exec bash -c "$cmd"
EOF
cat >"$W/bin/scp" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE/scp.log"
a=(); for x in "$@"; do [ "$x" = -q ] || a+=("$x"); done
d="${a[-1]#prod:}"; cp -- "${a[@]:0:${#a[@]}-1}" "${d//\/var\/lib\/pandora-upgrade/$SB/var/lib/pandora-upgrade}"
EOF
# 面板机上没有在跑的升级单元
printf '#!/usr/bin/env bash\nexit 0\n' >"$W/bin/systemctl"
printf '#!/usr/bin/env bash\ncase "$*" in "release view"*) echo v2 ;; "release download"*) echo sums ;; esac\n' >"$W/bin/gh"
# 每次等到定时器的下一分钟。同一分钟的 tick 会被去重。
echo "$NOW" >"$W/clock"
cat >"$W/bin/sleep" <<'EOF'
#!/usr/bin/env bash
read -r t <"$FAKE/clock"
if [ -n "${REPLACED_BY:-}" ]; then
  printf 'VERSION=v10\nSERIAL=10\nWAVE1_DONE=%s\n' "$t" >>"$SB/var/lib/pandora-node-round/round.env"
  exit 0
fi
echo "$((t+60))" >"$FAKE/clock"
if [ -f "$FAKE/probes" ]; then
  awk -v t="$t" '{print $1 "\t" t "\tok"}' "$FAKE/probes" >>"$FAKE/probe/nodes.tsv"
fi
NODE_ROUND_NOW=$((t+60)) NODE_ROUND_SANDBOX="$SB" bash "$NR" tick >>"$FAKE/ticks.log" 2>&1
EOF
chmod 0755 "$W/bin"/*
run() { local rc=0; bash "$PU" "$@" >"$W/out" 2>&1 || rc=$?; return "$rc"; }
plan_id() { sed -n 's/^计划号：\(p[0-9a-f]*\).*/\1/p' "$W/out"; }

fleet_state
run plan nodes 台湾
rc=0; REPLACED_BY=v10 run apply "$(plan_id)" || rc=$?
[ "$rc" = 3 ] || fail '同名单新轮完成不能让原计划报成功'
rm -rf "$G"; mkdir -p "$G/samples"

# 一次点名 43 台，另有两台可升但没点名。只给定探测输入，照常由 apply 等定时器推进。
named_round() (
  local mode=$1 rc=0 expected=43
  rm -rf "$G"; mkdir -p "$SB/etc/pandora" "$G/samples"
  echo PANDORA_HEARTBEAT_URL=sandbox >"$SB/etc/pandora/deploy.env"
  echo "$NOW" >"$W/clock"; : >"$W/ticks.log"; : >"$W/batches"; : >"$W/probe/nodes.tsv"
  jq -n '{target:"v9", servers:[range(1;46) | ("0"+tostring)[-2:] as $n |
    {id:("0190a0b1-0000-7000-8000-0000000000"+$n), name:("s"+$n), ver:"v8", avail:"available"}]}' >"$W/state.json"
  jq -r '.servers[] | [.id,.name] | @tsv' "$W/state.json" >"$W/names"
  awk '{print $1 "\t1\t1\t100\t500\t1000\t1"}' "$W/names" >"$W/rows"
  case "$mode" in
    mixed) awk 'NR%4!=1 {print $2}' "$W/names" >"$W/probes"; expected=32 ;;
    empty) : >"$W/probes"; expected=0 ;;
    error) rm "$W/probes" "$W/probe/nodes.tsv"; mkdir "$W/probe/nodes.tsv"; expected=0 ;;
    full) cut -f2 "$W/names" >"$W/probes" ;;
  esac
  if [ "$mode" = mixed ]; then
    # 旧调度器点名 43 台，11 台缺样，尚未下发就暂停。换脚本和收轮都不能重放旧授权。
    local tool="$SB/var/lib/pandora-upgrade/tool/node-round.sh" pkg="$SB/opt/pandora/deploy/node-round"
    head -43 "$W/names" | cut -f1 >"$G/manual-ids"
    printf 'KIND=manual\nWAVE=0\nVERSION=v8\nSERIAL=8\nSTARTED=%s\nTHREAD=T-old\nHOLD_WHY=推进暂停：第 1 步等待真连已满 10 分钟：升前真连样本不足\nHOLD_WAVE=%s\n' \
      "$((NOW-900))" "$(awk 'NR<=43 && NR%4==1 {print $1}' "$W/names" | paste -sd,)" >"$G/round.env"
    cp "$NR" "$tool"; { cat "$NR"; echo '# 新版'; } >"$pkg.sh"
    printf '%s c0ffee %s\n' "$NOW" "$(sha256sum "$pkg.sh" | cut -c1-64)" >"$pkg.src"
    NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW=$((NOW-180)) bash "$tool" tick
    cmp -s "$tool" "$pkg.sh" && [ -f "$G/round.env" ] || fail '旧轮次挡住脚本更新'
    : >"$G/sent1.tsv"
    NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW=$((NOW-120)) bash "$tool" tick
    [ -f "$G/round.env" ] && [ ! -s "$G/history.tsv" ] || fail '有下发记录不能自动收轮'
    rm "$G/sent1.tsv"
    NODE_ROUND_SANDBOX="$SB" NODE_ROUND_NOW=$((NOW-60)) bash "$tool" tick
    [ ! -e "$G/round.env" ] && [ ! -s "$W/batches" ] && [ ! -s "$G/failed-serials" ] &&
      [ "$(cut -f6 "$G/history.tsv")" = unsent ] && [ "$(cut -f13 "$G/history.tsv")" = "$(head -43 "$W/names" | cut -f1 | paste -sd,)" ] || fail '旧轮次应记为未下发并让出计划'
    run status && grep -q '未下发，需重新出计划' "$W/out" && grep -q '升前真连.*s01.*s41' "$W/out" || fail '应说明旧轮未下发并保留缺样名单'
    rm "$pkg.sh" "$pkg.src" "$tool" "$tool.src"
  fi
  run plan nodes s{01..43} --except s45 || fail "$mode: 应出计划"
  run apply "$(plan_id)" || rc=$?
  echo "$mode: apply=$rc +$(( $(cat "$W/clock") - NOW ))s 下发 $(awk '{n+=NF-1} END {print n+0}' "$W/batches") 台"
  awk -v t="$NOW" '{printf "+%ds", $1-t; for(i=2;i<=NF;i++)printf " s%s",substr($i,35); print ""}' "$W/batches"
  tail -2 "$W/ticks.log"
  if [ "$expected" = 0 ]; then
    [ "$rc" = 3 ] && [ ! -s "$W/batches" ] || fail "$mode: 不应下发"
    if [ "$mode" = error ]; then
      rmdir "$W/probe/nodes.tsv"
      grep -q '基线查询失败' "$G/round.env" || fail '探测出错应明确暂停'
    else
      grep -q '满 10 分钟' "$G/round.env" || fail '全缺样应等待后暂停'
    fi
    sleep 1
    [ -f "$G/round.env" ] && [ ! -s "$W/batches" ] || fail "$mode: 暂停后不能自动收轮或下发"
    exit 0
  fi
  [ "$(wc -l <"$W/batches")" = "$(((expected+7)/8))" ] || fail "$mode: 应分批下发 $expected 台"
  if [ "$mode" = mixed ]; then
    [ "$rc" = 3 ] && grep -q '升前真连' "$W/out" || fail '缺样不能报全体成功'
  else
    [ "$rc" = 0 ] || fail '全合格应成功'
  fi
  [ -s "$G/round.env" ] && [ "$(wc -l <"$G/manual-ids")" = 43 ] || fail '保留原点名名单，等待升后检查'
  for _ in {1..6}; do sleep 1; done
  tail -4 "$W/ticks.log"
  [ "$(grep -c '^健康闸：ok' "$W/ticks.log")" -ge 2 ] || fail '必须通过升后检查'
  [ ! -e "$G/round.env" ] && [ ! -e "$G/last.env" ] && [ ! -s "$G/catchup-ids" ] && [ "$(cut -f1 "$G/skip.tsv")" = "$(tail -1 "$W/names" | cut -f1)" ] || fail '应自动收轮，保留排除，点名不授权补升'
  awk -v t="$NOW" '{if ($1 != t+60*NR || NF>9) exit 1; for(i=2;i<=NF;i++) print $i}' "$W/batches" >"$W/sent" || fail '批次时间或数量不对'
  [ "$(wc -l <"$W/sent")" = "$expected" ] || fail '下发数不对'
  jq -r '.servers[] | [.id,.ver] | @tsv' "$W/state.json" | awk -v mixed="$mode" '
    FILENAME==ARGV[1] {sent[$1]++; next}
    {want=(FNR<=43 && (mixed!="mixed" || FNR%4!=1)); if (sent[$1]+0!=want || $2!=(want?"v9":"v8")) exit 1}' "$W/sent" - || fail '名单、次数或最终版本不对'
  run status || fail '应能读收轮记录'
  grep -E '最近一次收轮|收轮时：|升前真连' "$W/out"
  if [ "$mode" = mixed ]; then
    [ "$(tail -1 "$G/history.tsv" | cut -f13)" = "$(awk 'NR<=43 && NR%4==1 {print $1}' "$W/names" | paste -sd,)" ] &&
      grep -q '升前真连.*s01.*s41' "$W/out" && ! grep -q '点名升级 v9，成功' "$W/out" || fail '收轮后应列出未下发名单和原因'
  fi
)
cp "$W/rows" "$W/original"
named_round mixed
named_round empty
named_round error
named_round full
rm -rf "$G"; mkdir -p "$G/samples"; echo "$NOW" >"$W/clock"
rm "$W/commands" "$W/names" "$W/probes" "$W/probe/nodes.tsv" "$SB/etc/pandora/deploy.env"
mv "$W/original" "$W/rows"
fleet_state

# 暂停不是全量授权。没有上一轮，哪怕全部可升也不出计划。
printf 'PAUSE_AT=%s\n' "$NOW" >"$G/pause.env"
run resume && [ -z "$(plan_id)" ] && [ -f "$G/pause.env" ] && ! grep -q 'plan nodes all' "$W/out" || fail '暂停不能推导出全量计划'
rm "$G/pause.env"

# 1. status：面板版本、节点按版本分组、还没升的逐台列出
run status || fail "1: status 应正常"
grep -q '面板：生产 v2；最新 Release v2，已是最新' "$W/out" && grep -q '还没升到 v9 的 4 台' "$W/out" && grep -q '华为曼谷（v8）：可升' "$W/out" \
  || fail "1: status 内容不对"
grep -q '暂停：出包 照常；部署 照常；节点放量 未暂停' "$W/out" || fail "1: status 应列三档暂停"
grep -q '候选包' "$W/out" && grep -q '未授权补升' "$W/out" || fail '1: 没有全量成功记录不授权补升'
ROUND_STATUS=$'ROUND=active\nPACED=1\nPACED_WAIT='"$A:1704067200,$B:1704070800" run status && grep -q '本轮错峰' "$W/out" \
  && grep -q '台湾家宽1-bage.*01-01 08:00' "$W/out" && grep -q '日本家宽sonet.*01-01 09:00' "$W/out" \
  && ! grep -q '上次全量错峰' "$W/out" || fail '本轮应按服务器显示北京时间'
ROUND_STATUS=$'ROUND=none\nLAST_PACED=1' run status && grep -q '上次全量错峰' "$W/out" && grep -q '未授权补升' "$W/out" \
  && ! grep -Eq '本轮错峰|最早更新' "$W/out" || fail '上次错峰不代表本轮错峰或授权补升，无等待不列时间'
printf 'VERSION=v9\nSERIAL=9\nENDED=%s\n' "$NOW" >"$G/last.env"
run status && grep -q '未授权补升' "$W/out" || fail '1: 旧全量成功记录不能授权补升'
sha="$(sha256sum "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" | cut -c1-64)"
echo "MANIFEST_SHA=$sha" >>"$G/last.env"
run status && grep -q '与上次显式全量成功的清单一致' "$W/out" || fail '1: 清单一致才授权补升'
sed -i 's/^MANIFEST_SHA=.*/MANIFEST_SHA=invalid/' "$G/last.env"
run status && grep -q '未授权补升' "$W/out" || fail '1: 同序号不同清单不能授权补升'
rm "$G/last.env"
OLD_SCRIPT=missing run status && grep -q 'RELEASE_MODE=explicit' "$W/out" || fail '1: 旧脚本仍可看状态，但要提示升级轮次脚本'
printf 'RELEASE_PAUSED=1\nDEPLOY_PAUSED=1\n' >"$W/auto-release.env"
run status; grep -q '暂停：出包 停着；部署 停着' "$W/out" || fail "1: 两档都停时 status 应写明"
printf 'AUTO_RELEASE=on\n' >"$W/auto-release.env"

# 2. plan nodes：名字含糊拒绝；点名三台、排除曼谷；夜里阻塞
jq '.servers[0].ver="v7"' "$W/state.json" >"$W/mixed.json"
mv "$W/mixed.json" "$W/state.json"
run plan nodes 日本 && grep -q '其余还有 v7、v8' "$W/out" || fail '2: 混合版本的计划要保留完整顿号'
fleet_state
for scope in 台湾 all; do
  rc=0; OLD_SCRIPT=missing run plan nodes "$scope" || rc=$?
  [ "$rc" = 9 ] && [ -z "$(plan_id)" ] && grep -q 'RELEASE_MODE=explicit' "$W/out" || fail "2: 旧脚本不应出 $scope 计划"
  run plan nodes "$scope" --except 曼谷 || fail "2: 新脚本应出 $scope 计划"
  if [ "$scope" = 台湾 ]; then grep -q '不授权补升' "$W/out" || fail '2: 点名不能授权补升'; fi
  rc=0; OLD_SCRIPT=auto run apply "$(plan_id)" || rc=$?
  [ "$rc" = 8 ] && grep -q 'RELEASE_MODE=explicit' "$W/out" && ! grep -Eq 'node-round.sh (publish|manual|start) ' "$W/commands" \
    && [ ! -e "$G/round.env" ] && [ ! -s "$G/skip.tsv" ] || fail "2: 换回旧轮次脚本后不能执行 $scope 计划"
done
rc=0; run plan nodes 家宽 || rc=$?
[ "$rc" = 1 ] && grep -q '对上了 2 台' "$W/out" || fail "2: 含糊的名字应拒绝：$rc"
rc=0; run plan nodes 台湾 --except 曼谷 台湾 || rc=$?
[ "$rc" = 9 ] && grep -q '既被点名又在 --except 里' "$W/out" || fail '2: 多项排除也要检查点名冲突'
PANDORA_RELEASE_BJ_TIME=23:10 run plan nodes 台湾 && fail "2: 夜里不该出计划" || true
grep -q '夜里' "$W/out" && [ -z "$(plan_id)" ] || fail "2: 夜里应写明阻塞、不出计划号"
run plan nodes 台湾 日本 香港 --except 曼谷 --hold-rest || fail "2: 点名三台应出计划"
grep -q '目标版本：v9（发版序号 9' "$W/out" && grep -q '范围：3 台' "$W/out" && grep -q '排除：华为曼谷（写进暂不升名单' "$W/out" \
  && grep -q '^之后：' "$W/out" || fail "2: 计划内容不对"
P1="$(plan_id)"; [ -n "$P1" ] || fail '2: 应有计划号'

# 3. 节点端换了（同一份源码重新编，序号不变）：apply 退 8、什么都没动
cp "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json" "$W/man"
printf '{"version":"v9b","serial":9}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
rc=0; run apply "$P1" || rc=$?
[ "$rc" = 8 ] && grep -q '同一份节点端源码重新编的' "$W/out" && [ ! -e "$G/round.env" ] && [ ! -s "$G/skip.tsv" ] && [ ! -s "$W/events" ] \
  || fail "3: 版本变了应退 8、不排除、不下发：$rc"
cp "$W/man" "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
rc=0; run apply "$P1" || rc=$?; [ "$rc" = 1 ] && grep -q '已经执行过' "$W/out" || fail "3: 执行过的计划不能再用：$rc"

# 4. 点名升级：曼谷进暂不升名单，暂停放量和补升，一步下发三台，逐台结果，安装完成以 0 返回
run plan nodes 台湾 日本 香港 --except 曼谷 --hold-rest; P2="$(plan_id)"
rc=0; run apply "$P2" || rc=$?
[ "$rc" = 0 ] || fail "4: 都升上了应以 0 返回：$rc"
[ "$(cat "$W/events")" = "upgrade $A $B $C" ] || fail "4: 应一步下发三台：$(cat "$W/events")"
grep -q '台湾家宽1-bage：v9，在线，最近一次升级 succeeded' "$W/out" || fail "4: 应列逐台结果"
grep -qx "$D.*" "$G/skip.tsv" && [ -f "$G/pause.env" ] && [ "$(awk -F= '$1 == "KIND" { print $2 }' "$G/round.env")" = manual ] \
  || fail "4: 曼谷应进暂不升名单、暂停放量和补升、轮次是点名升级"
run status; grep -q '轮次：点名升级，节点端 v9' "$W/out" && grep -q '暂不升名单：华为曼谷' "$W/out" && grep -q '节点放量和补升已暂停' "$W/out" \
  || fail "4: status 应报点名升级、暂不升名单与暂停"

echo "UNVERIFIED=$B" >>"$G/round.env"
run status; grep -q '本轮真连未核验：日本家宽sonet' "$W/out" || fail '4: 未核验名单不可漏报'

cp "$G/round.env" "$W/round"
echo 'CANCEL_WHY=主动结束' >>"$G/round.env"
for op in status resume; do
  rc=0; run "$op" || rc=$?
  [ "$rc" = 3 ] && grep -q '主动收轮未完成' "$W/out" || fail "$op 不可把收轮中断报成正常"
done
mv "$W/round" "$G/round.env"

# 5. 一轮在进行时再出计划：阻塞；点到暂不升名单里的：阻塞
rc=0; run plan nodes 曼谷 || rc=$?
[ "$rc" = 9 ] && grep -q '已有一轮在进行' "$W/out" && grep -q '在暂不升名单里' "$W/out" || fail "5: 应列出两条阻塞：$rc"

# 6. 收轮后 resume：只报原点名里没升上的日本，不能扩大范围或换版重试；unskip 移出名单
NODE_ROUND_SANDBOX="$SB" bash "$NR" end failed '主动结束（T-x）：测试' >/dev/null
run status; grep -q '上轮真连未核验：日本家宽sonet' "$W/out" || fail '6: 收轮不能丢失未核验名单'
grep -q '最近一次收轮：.*v9，主动结束，' "$W/out" || fail '6: 主动结束不能显示成升级故障'
jq --arg b "$B" '(.servers[] | select(.id == $b)) |= (.ver = "v8" | .avail = "available" | .last = "rolled_back")' "$W/state.json" >"$W/s" && mv "$W/s" "$W/state.json"
run resume || fail "6: resume 应报进度"
grep -q '还有 1 台没升到 v9：日本家宽sonet' "$W/out" && [ -z "$(plan_id)" ] && ! grep -q 'plan nodes all' "$W/out" || fail '6: resume 只能报告日本'
printf '{"version":"v10","serial":10}\n' >"$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
run resume && grep -q '候选包已变' "$W/out" && [ -z "$(plan_id)" ] && [ -f "$G/pause.env" ] || fail '6: 换版后不能重试或解除暂停'
cp "$W/man" "$SB/opt/pandora/pdnd-dist/pdnd-manifest.json"
run unskip 曼谷 && [ ! -s "$G/skip.tsv" ] || fail "6: unskip 应移出暂不升名单"
# skip：不出计划直接写进暂不升名单，原因原样带上（带空格、引号、$ 也不被远端的 shell 拆开或执行）；没给原因退 64
rc=0; run skip 曼谷 || rc=$?; [ "$rc" = 64 ] && [ ! -s "$G/skip.tsv" ] || fail "6: skip 没给原因应退 64：$rc"
run skip 曼谷 --why "疑似被入侵 停机重装 \"x\" \$(touch $W/pwned)" \
  && awk -F '\t' -v d="$D" -v w="疑似被入侵 停机重装 \"x\" \$(touch $W/pwned)" '$1 == d && $4 == w { f = 1 } END { exit !f }' "$G/skip.tsv" \
  && [ ! -e "$W/pwned" ] || fail "6: skip 应写进暂不升名单并原样带上原因：$(cat "$G/skip.tsv")；$(cat "$W/out")"
run unskip 曼谷 && [ ! -s "$G/skip.tsv" ] || fail "6: skip 之后 unskip 应移出"

# 7. 面板计划锁定的生产版本变了：退 8，不调 deploy.sh
install -d -m 0700 "$W/plans"
printf 'CREATED=%s\nKIND=panel\nFROM=v1\nVERSION=v3\n' "$(date +%s)" >"$W/plans/p1234.env"
rc=0; run apply p1234 || rc=$?; [ "$rc" = 8 ] && grep -q '出计划时生产是 v1' "$W/out" || fail "7: 生产版本变了应退 8：$rc"
printf 'CREATED=%s\nKIND=panel\n' "$(( $(date +%s) - 8000 ))" >"$W/plans/p5678.env"
rc=0; run apply p5678 || rc=$?; [ "$rc" = 1 ] && grep -q '超过两小时' "$W/out" || fail "7: 过期的计划应拒绝：$rc"

# 9. 冻结（面板自动回滚后 upgrade.sh 写的 freeze）：status 列出来；节点计划阻塞
NODE_ROUND_SANDBOX="$SB" bash "$NR" end ok >/dev/null 2>&1 || true
rm -f "$G/skip.tsv" "$G/pause.env"; fleet_state
mkdir -p "$SB/var/lib/pandora-upgrade"; printf 'kind=rolled-back\nversion=v2026.12.9\nid=fz1\nreason=示例\n' >"$SB/var/lib/pandora-upgrade/freeze"
run status || fail "9: status 应正常"
grep -q '冻结：rolled-back v2026.12.9（冻结号 fz1，示例）' "$W/out" || fail "9: status 应列出冻结"
rc=0; run plan nodes all || rc=$?
[ "$rc" = 9 ] && grep -q '冻结中' "$W/out" || fail "9: 冻结中节点计划应阻塞：$rc"
rm -f "$SB/var/lib/pandora-upgrade/freeze"

# 10. 待恢复清单（面板机定向退回）：status 列出、有交值班的以 3 结束；清单不空节点计划阻塞；revert-clear 要原因、移出后照常
printf '%s\twait\t%s\t-\t2\t1\t%s\t-\t判坏：在跑的节点掉了\n%s\tgaveup\t%s\t-\t1\t0\t-\t-\t经通道退不了（nothing_to_revert）\n' \
  "$A" "$NOW" "$NOW" "$D" "$NOW" >"$G/revert.tsv"
printf '%s\t%s\tadd\t判坏\n%s\t%s\tgaveup\t退不了\n' "$NOW" "$A" "$NOW" "$D" >"$G/revert-log.tsv"
rc=0; run status || rc=$?
[ "$rc" = 3 ] && grep -q '待恢复清单（面板机在定向退回、核对四项）：台湾家宽1-bage、华为曼谷' "$W/out" \
  && grep -q '退不回来、交值班：华为曼谷：经通道退不了（nothing_to_revert）' "$W/out" && grep -q '华为曼谷 退不回来、交值班' "$W/out" \
  || fail "10: status 应列出待恢复清单、以 3 结束：$rc"
rc=0; run plan nodes all || rc=$?
[ "$rc" = 9 ] && grep -q '待恢复清单还有' "$W/out" || fail "10: 清单不空节点计划应阻塞：$rc"
rc=0; run revert-clear 曼谷 || rc=$?; [ "$rc" = 64 ] && grep -q "^$D" "$G/revert.tsv" || fail "10: revert-clear 没给原因应退 64：$rc"
run revert-clear 曼谷 台湾 --why '机器重装了' && [ ! -s "$G/revert.tsv" ] || fail "10: revert-clear 应移出：$(cat "$G/revert.tsv")"
run status || fail "10: 清单空了 status 应正常"

# 上一轮失败仍要说明原因。之后独立测试点名，不让失败记录替点名挡住自动开轮。
rc=0; run plan nodes all || rc=$?
[ "$rc" = 9 ] && grep -q -- '--retry' "$W/out" || fail '失败后不能直接全量重试'
rm "$G/failed-serials"
# 点名不带 --hold-rest 也不扩大范围。收轮后再走定时器，不能升其他机器。
run plan nodes 台湾 && run apply "$(plan_id)" || fail '点名一台应成功'
NODE_ROUND_SANDBOX="$SB" bash "$NR" end ok >/dev/null
sleep 1; sleep 1
[ "$(cat "$W/events")" = "upgrade $A" ] && [ ! -e "$G/round.env" ] && [ ! -e "$G/pause.env" ] || fail '点名后不能自动升其余机器'

# 全量计划 apply 才锁版开轮、解除暂停；旧脚本不能读懂新计划的 KIND，反过来旧计划也不能执行。
printf 'PAUSE_AT=%s\n' "$NOW" >"$G/pause.env"
rc=0; run plan nodes 日本 --paced || rc=$?
[ "$rc" = 64 ] && [ -z "$(plan_id)" ] || fail '点名不接受错峰参数'
for scope in 日本 all; do
  rc=0; run plan nodes "$scope" --follow || rc=$?
  [ "$rc" = 64 ] && [ -z "$(plan_id)" ] || fail '持续跟随只用于错峰全量'
done
ROUND_STATUS=FOLLOW=1 run status && grep -q '持续跟随已登记' "$W/out" && ! grep -q '发布节点须先' "$W/out" || fail '已登记不应提示逐版授权'
ROUND_STATUS=$'FOLLOW=1\nPAUSE_AT='"$NOW" run status && grep -q '持续跟随已登记.*暂停优先' "$W/out" || fail '暂停优先于持续跟随'
rc=0; OLD_SCRIPT=explicit run plan nodes all --paced --follow || rc=$?
[ "$rc" = 9 ] && [ -z "$(plan_id)" ] && grep -q '不支持 --follow' "$W/out" || fail '只支持显式开轮的旧脚本不应出跟随计划'
: >"$W/commands"
ROUND_STATUS=FOLLOW=0 run plan nodes all --paced --follow || fail '应能出跟随计划'
rc=0; OLD_SCRIPT=explicit run apply "$(plan_id)" || rc=$?
[ "$rc" = 8 ] && ! grep -q 'publish start' "$W/commands" || fail '执行前换回旧脚本不能降级开轮'
ROUND_STATUS=FOLLOW=0 run plan nodes all --paced --follow --except 曼谷 && grep -q '持续跟随.*不再逐版确认' "$W/out" || fail '跟随计划须明示未来授权'
follow_plan=$(plan_id)
ROUND_STATUS=FOLLOW=1 run plan nodes all --paced && grep -q '取消持续跟随授权' "$W/out" || fail '普通错峰全量应明示取消授权'
rc=0; ROUND_STATUS=FOLLOW=0 PUBLISH_BUSY=1 run apply "$follow_plan" || rc=$?
[ "$rc" = 4 ] && grep -q "publish start T-test --pin v9 9 $sha --skip-ids $D --unpause --paced --follow$" "$W/commands" || fail '跟随计划须独立锁定错峰、授权、清单与排除'
: >"$W/commands"
run plan nodes all --paced --except 曼谷 && grep -q '每天两个时段错峰' "$W/out" || fail '应明确列出错峰计划'
paced_plan=$(plan_id)
run plan nodes all --except 曼谷 || fail '全量应出计划'
P3="$(plan_id)"
for attempt in 1 2; do
  rc=0; ROUND_STATUS=FOLLOW=1 PUBLISH_BUSY=1 run apply "$paced_plan" || rc=$?
  ! grep -q -- '--follow' "$W/commands" || fail '普通全量不能继承持续授权'
  [ "$rc" = 4 ] && [ "$(grep -Fc "publish start T-test --pin v9 9 $sha --skip-ids $D --unpause --paced" "$W/commands")" = "$attempt" ] \
    || fail '错峰计划应独立保存，遇忙再执行仍按锁定清单错峰开轮'
done
: >"$W/commands"
[ -f "$G/pause.env" ] && [ ! -e "$G/round.env" ] && ! grep -qx 'KIND=nodes-auto' "$W/plans/$P3.env" || fail '出计划不应开轮、解除暂停或兼容旧执行入口'
sed 's/^KIND=.*/KIND=nodes-auto/' "$W/plans/$P3.env" >"$W/plans/pabcd.env"
rc=0; run apply pabcd || rc=$?
[ "$rc" = 8 ] && [ -f "$G/pause.env" ] && [ ! -e "$G/round.env" ] || fail '不能执行旧脚本可能由暂停推导出的计划'
run apply "$P3" || fail '应能执行锁版全量计划'
grep -Fq "publish start T-test --pin v9 9 $sha --skip-ids $D --unpause" "$W/commands" && ! grep -q -- '--paced' "$W/commands" && [ ! -e "$G/pause.env" ] \
  && grep -qx 'KIND=auto' "$G/round.env" && grep -q "^$D" "$G/skip.tsv" || fail '全量必须锁版、应用排除、解除暂停'

# 11. 面板机上的 node-round.sh 只经发版换新：status、plan、节点的 apply、revert-clear 都不推本检出的脚本（12-12 停在 dev 的检出
# 跑 status 把没发版的推上了生产）
[ ! -s "$FAKE/scp.log" ] || fail "11: 面板升级以外的子命令不该推脚本：$(cat "$FAKE/scp.log")"

# 面板带来新节点包：假标签、发布摘要和部署，跑真 plan/apply，旧轮次脚本不妨碍面板升级。
NODE_ROUND_SANDBOX="$SB" bash "$NR" end ok >/dev/null
: >"$W/commands"
mkdir -p "$W/repo/.agents/skills/"{prod-ops,release}
cp "$PU" "$W/repo/.agents/skills/prod-ops/prod-upgrade.sh"
PU="$W/repo/.agents/skills/prod-ops/prod-upgrade.sh"
printf 'push_tool() { echo push >>"$FAKE/panel"; }\n' >"${PU%/*}/push-tool.sh"
printf 'echo 新迁移：无\n' >"${PU%/*}/../release/release.sh"
printf 'case "$1" in paused) echo DEPLOY_PAUSED=0 ;; *) echo "$*" >>"$FAKE/panel" ;; esac\n' >"${PU%/*}/deploy.sh"
printf '#!/bin/sh\ncase "$3" in fetch) ;; rev-parse) echo abcdef ;; diff) exit 1 ;; *) exit 2 ;; esac\n' >"$W/bin/git"
printf '#!/bin/sh\necho "%s  SHA256SUMS"\n' "$sha" >"$W/bin/gh"
chmod 0755 "$W/bin/git"
cat >"$W/bin/systemctl" <<'EOF'
#!/bin/bash
if [[ $* == *pandora-node-gate.service* ]]; then
  echo tick-check >>"$FAKE/panel"
  if [ -f "$FAKE/unknown" ]; then exit 1; fi
  if [ -f "$FAKE/old-tick" ]; then rm "$FAKE/old-tick"; echo activating; else echo inactive; fi
fi
EOF
touch "$W/unknown"
run plan panel v3 || fail '应能出面板计划'
if run apply "$(plan_id)" || grep -q upgrade "$W/panel"; then fail '无法确认旧 tick 退出时不能部署'; fi
rm "$W/unknown"; : >"$W/panel"; touch "$W/old-tick"
OLD_SCRIPT=missing run plan panel v3 && grep -q '只提供节点候选包，不授权开轮' "$W/out" || fail '面板计划只提供候选包'
run apply "$(plan_id)" && [ "$(cat "$W/panel")" = $'push\ntick-check\ntick-check\nupgrade v3' ] && ! grep -Eq 'node-round.sh (publish|manual|start|pause) ' "$W/commands" \
  && [ ! -e "$G/round.env" ] && [ ! -e "$G/pause.env" ] || fail '面板升级只应更新轮次脚本并部署面板'
run plan panel v3 --nodes hold && run apply "$(plan_id)" && [ -f "$G/pause.env" ] && [ ! -e "$G/round.env" ] || fail '显式 hold 仍要暂停'

printf 'prod-upgrade test: PASS\n'
