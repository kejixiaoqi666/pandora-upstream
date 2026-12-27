#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
w=$(mktemp -d); trap 'rm -rf -- "$w"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_COUNT=0
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
cd "$w"
for k in claim result-key; do ssh-keygen -q -t ed25519 -N '' -f "$k"; done
export PANEL_CLAIM_PUB PANEL_RESULT_PUB
PANEL_CLAIM_PUB=$(cat claim.pub); PANEL_RESULT_PUB=$(cat result-key.pub)
git init -q --bare upstream
git init -q -b main repo
git -C repo remote add origin "$w/upstream"
git -C repo commit -qm initial --allow-empty
sha=$(git -C repo rev-parse HEAD)
v=v1.2.3 unit=pandora-upgrade-20261001T010203Z
git -C repo tag "$v"
git -C repo tag -a -m start "prod-start/$v"
git -C repo -c gpg.format=ssh -c user.signingkey="$w/claim" tag -s "prod-claim/$v-1" \
  -m "panel-pull-v1 shiheishan/pandora v1.2.2 $v $sha amd64 $(printf '%064d' 1) 1790000000"
git -C repo push -q origin main --tags
git clone -qb main upstream receiver
mkdir results
sed -e "s|^root=.*|root=$w|;s|^results=.*|results=$w/results|;s|^release=.*|release=$w/release|" "$here/../../panel/deploy/panel-result.sh" >sign
printf '%s\tv1.2.2\t%s\tok\t1790000090\n' "$v" "$unit" >events
echo "PANDORA_RELEASE_VERSION=$v" >release
printf 'unit=%s\naction=install\nfrom=v1.2.2\nto=%s\nresult=ok\n' "$unit" "$v" >"results/$unit"
receive() (cd receiver; bash "$here/panel-receipt.sh")
reject() { if "$@"; then echo '应拒绝' >&2; exit 1; fi; }
export GITHUB_OUTPUT=$w/output
: >output
bash sign >receipt
cp receipt result
bash sign read | cmp - receipt
grep -q '^panel-result-v1 ' receipt
echo 'first_ready=1790816555' >>"results/$unit"
reject bash sign read
bash sign >receipt
grep -q '^panel-result-v2 .* ok ok first_ready=1790816555$' receipt
cp receipt result
bash sign read | cmp - receipt
# reconcile 补记到末尾的旧结局（更早的版本与时间）不能顶掉当前版本的结局
printf 'v1.2.1\tv1.2.0\tpandora-upgrade-20260901T010203Z\trefused\t1789000000\n' >>events
bash sign | head -1 | cmp - <(head -1 receipt)
bash sign read | cmp - receipt
sed -i '$d' events
sed '1s/1790816555/1790816556/' receipt | reject receive
sed '1s/ok/failed/' receipt | reject receive
PANEL_CLAIM_PUB=$PANEL_RESULT_PUB reject receive <receipt
sed -i 's/010203/010204/' "results/$unit"
reject bash sign
sed -i 's/010204/010203/' "results/$unit"
printf '#!/bin/sh\nexit 1\n' >upstream/hooks/pre-receive; chmod +x upstream/hooks/pre-receive
reject receive <receipt
rm upstream/hooks/pre-receive
[[ -z $(git -C upstream tag -l 'prod*/*' | grep '^prod/' || :) ]]
[[ ! -s output ]]
# prod-start/ 撤掉之后只认签名认领；还有的指向别的提交就拒绝
other=$(git -C repo commit-tree -m other "$(git -C repo rev-parse HEAD^{tree})")
git -C repo tag -f -a -m wrong "prod-start/$v" "$other" >/dev/null; git -C repo push -q -f origin "refs/tags/prod-start/$v"
reject receive <receipt
git -C repo push -q origin ":refs/tags/prod-start/$v"; git -C repo tag -d "prod-start/$v" >/dev/null
git -C receiver update-ref -d "refs/receipt/prod-start/$v"
receive <receipt
[[ $(cat output) == 'wake=true' ]] || { echo '首次成功收件未唤醒发版'; exit 1; }
: >output
id=$(git -C upstream rev-parse "prod/$v")
[[ $(git -C upstream tag -l --format='%(contents:body)' "prod/$v") == first_ready=1790816555 ]]
receive <receipt
[[ $(git -C upstream rev-parse "prod/$v") == "$id" && $(git -C upstream rev-parse "prod/$v^{commit}") == "$sha" ]]
sed 's/action=install/action=monitor/;s/result=ok/result=paused/;s/Z$/Z-monitor/' "results/$unit" >"results/$unit-monitor"
reject bash sign
sed -i 's/paused/rolled-back/' "results/$unit-monitor"
echo PANDORA_RELEASE_VERSION=v1.2.2 >release
reject bash sign read
git -C repo tag prod-claim/v1.2.4-1
git -C repo push -q origin prod-claim/v1.2.4-1
bash sign | receive
[[ $(git -C upstream rev-parse "prod-failed/$v^{commit}") == "$sha" && $(git -C upstream rev-parse "prod/$v") == "$id" ]]
sed -i 's/action=install/action=upgrade/' "results/$unit"
sed -i "s/^from=.*/from=$v/" "results/$unit-monitor"
bash sign | receive
sed -i 's/^from=.*/from=v1.2.1/' "results/$unit-monitor"
reject bash sign
[[ ! -s output ]] || { echo '重复收件或回滚不应唤醒发版'; exit 1; }
sed -n '/^          set -euo pipefail/,/^      - name: Verify and append/{ /^          /p; }' "$here/../workflows/panel-receipt.yml" >read-step
rc=0
RUNNER_TEMP=$w KEY=test KNOWN=test HOST=test@receipt.invalid bash read-step >log 2>&1 || rc=$?
[[ $rc == 255 ]] && ! grep -Fq receipt.invalid log || { echo 'SSH 失败码丢失或地址泄漏'; exit 1; }
mkdir mock
printf '%s\n' 'sleep() { echo "$1" >>ticks; SECONDS=$((SECONDS + $1)); }' >clock
printf '%s\n' '#!/bin/bash' 'n=$(awk "{s+=\$1} END {print s+0}" ticks)' '((n)) || exit 255' \
  'if ((n < READY)); then echo "old old old v1.2.2"; else cat receipt; fi' >mock/ssh
chmod +x mock/*
quick() { PATH="$w/mock:$PATH" READY="$2" TARGET="$1" RUNNER_TEMP=$w KEY=test KNOWN=test HOST=test bash -c 'source clock; source read-step'; }
: >ticks
quick "$v" 42
cmp receipt result
[[ $(head -1 ticks) == 40 ]]
# 慢升级：签名在第 561 秒可读，不能等到第 600 秒才发现。
: >ticks
quick "$v" 561
cmp receipt result
awk '{s+=$1} END {print "签名收件时刻（秒）",s; exit !(s>=561 && s<=576)}' ticks
: >ticks
reject quick v1.2.4 2
awk '{s+=$1} END {exit !(s>=1195 && s<=1200)}' ticks

# 前端热切换 2026-12-24 撤掉：带 actual= 的回执（只有热切换签过）不收，同一份认领不带它的照收
rs=$here/../../.agents/skills/release/release.sh
from=v1.2.2 next=v1.2.5
git -C repo tag "$from"
git -C repo tag -a -m initial "prod/$from"
sum=$(printf '%064d' 1)
git -C repo commit -qm next --allow-empty
sha=$(git -C repo rev-parse HEAD)
git -C repo tag "$next"
git -C repo -c gpg.format=ssh -c user.signingkey="$w/claim" tag -s "prod-claim/$next-1" \
  -m "panel-pull-v1 shiheishan/pandora $from $next $sha amd64 $sum 1790000000"
git -C repo push -q origin main --tags
oid=$(git -C repo rev-parse "prod-claim/$next-1")
signed() {
  echo "$1"
  ssh-keygen -Y sign -q -f result-key -n pandora-result <<<"$1"
}
ok="panel-result-v2 shiheishan/pandora $from $next $sha $oid $unit ok ok first_ready=1790816555"
signed "$ok actual=$from" | reject receive
[[ -z $(git -C upstream tag -l "prod/$next") ]] || { echo 'FAIL 带 actual= 的回执被收下了'; exit 1; }
signed "$ok" | receive
git -C receiver fetch -q origin --tags
[[ $(cd receiver; bash "$rs" production-base) == "$next" ]]
from=$next
echo 'PASS 无值班渠道：签名、原单元、推送失败重试、重复收件、暂停、后台回滚'

# 拒绝（改任何东西之前停下，生产没变）也签得出回执（12-21 生产：签不出，收件每分钟失败，交接停到 stuck 兜底）：
# 没人接手时记 prod-failed/、不唤醒发版；接手线程认领了下一号（之后生产可能已换了版本）就只确认收到，不记结果
refused_case() { # <版本> <单元> <事件时间> <结果记录里的 from>
  git -C repo commit -qm "$1" --allow-empty
  sha=$(git -C repo rev-parse HEAD)
  git -C repo tag "$1"
  git -C repo -c gpg.format=ssh -c user.signingkey="$w/claim" tag -s "prod-claim/$1-1" \
    -m "panel-pull-v1 shiheishan/pandora $from $1 $sha amd64 $sum 1790000000"
  git -C repo push -q origin main --tags
  printf '%s\t%s\t%s\trefused\t%s\n' "$1" "$from" "$2" "$3" >>events
  printf 'unit=%s\naction=upgrade\nfrom=%s\nto=%s\nresult=refused\nreason=x\n' "$2" "$4" "$1" >"results/$2"
  bash sign >receipt
  grep -q "^panel-result-v1 shiheishan/pandora $from $1 $sha .* $2 refused refused$" receipt
  cp receipt result
  bash sign read | cmp - receipt
}
: >output
echo "PANDORA_RELEASE_VERSION=$from" >release
refused_case v1.3.0 pandora-upgrade-20261221T051406Z 1790900000 "$from"
receive <receipt
[[ $(git -C upstream rev-parse "prod-failed/v1.3.0^{commit}") == "$sha" ]] || { echo 'FAIL 拒绝没记成 prod-failed/'; exit 1; }
receive <receipt | grep -q '已收件'
[[ ! -s output ]] || { echo 'FAIL 拒绝不应唤醒发版'; exit 1; }
# 预检就拒绝（结果记录没有起点），接手线程认领了 -2 并已升到这一版：回执照签、收件只确认
refused_case v1.3.1 pandora-upgrade-20261221T052000Z 1790900100 ''
git -C repo tag -a prod-claim/v1.3.1-2 -m '认领升级：T-00000000-0000-0000-0000-000000000001' v1.3.1
git -C repo push -q origin prod-claim/v1.3.1-2
echo PANDORA_RELEASE_VERSION=v1.3.1 >release
bash sign | cmp - receipt
receive <receipt | grep -q '已由接手处理'
[[ -z $(git -C upstream tag -l 'prod-failed/v1.3.1' 'prod/v1.3.1') && ! -s output ]] || { echo 'FAIL 接手后的拒绝不应记结果'; exit 1; }
# 别的单元的结果记录、目标不同的记录照样签不出
sed -i 's/^to=.*/to=v1.3.0/' results/pandora-upgrade-20261221T052000Z
reject bash sign
echo 'PASS 拒绝：没人接手记 prod-failed/，接手后只确认收到'

# 交运维（upgrade.sh 退出码 3：新版接过流量、回滚要退迁移，留着新版）：生产在跑新版，回执照签，收件记 prod-failed/、不唤醒发版
# （之前签不出，回执服务每分钟失败，只能等仓库外的值班插件补标签）
git -C repo commit -qm v1.3.2 --allow-empty
sha=$(git -C repo rev-parse HEAD)
git -C repo tag v1.3.2
git -C repo -c gpg.format=ssh -c user.signingkey="$w/claim" tag -s prod-claim/v1.3.2-1 \
  -m "panel-pull-v1 shiheishan/pandora v1.3.1 v1.3.2 $sha amd64 $sum 1790000000"
git -C repo push -q origin main --tags
unit=pandora-upgrade-20261227T010203Z
printf 'v1.3.2\tv1.3.1\t%s\tfailed\t1790900200\n' "$unit" >>events
printf 'unit=%s\naction=upgrade\nfrom=v1.3.1\nto=v1.3.2\nresult=operator\nreason=x\n' "$unit" >"results/$unit"
echo PANDORA_RELEASE_VERSION=v1.3.2 >release
bash sign >receipt || { echo 'FAIL 交运维签不出回执'; exit 1; }
grep -q "^panel-result-v1 shiheishan/pandora v1.3.1 v1.3.2 $sha .* $unit failed operator$" receipt
: >output
receive <receipt
[[ $(git -C upstream rev-parse "prod-failed/v1.3.2^{commit}") == "$sha" && ! -s output ]] || { echo 'FAIL 交运维没记成 prod-failed/ 或唤醒了发版'; exit 1; }
echo PANDORA_RELEASE_VERSION=v1.3.1 >release
reject bash sign   # 交运维时生产留在新版；装着的是旧版就对不上
echo 'PASS 交运维：签得出回执，记 prod-failed/'

# 定时签名（manage publish）：升级进行中签不出不算失败，没有升级在跑时照样失败
mkdir -p "$w/rh" "$w/bin" "$w/pull"
sed -e "s|^home=.*|home=$w/rh|;s|^root=.*|root=$w/pull|;s|^\[\[ \$EUID == 0 \]\]$|true|" "$here/../../panel/deploy/panel-receipt-access.sh" >manage
printf '#!/bin/sh\nexit 1\n' >"$w/rh/sign"; chmod +x "$w/rh/sign"
# 假 systemctl：list-units 按名字与状态答；拉取服务是 oneshot，跑着时只在 activating 里
cat >"$w/bin/systemctl" <<'SH'
#!/bin/sh
[ "$1" = list-units ] || exit 1
for a; do case "$a" in
  --state=*) case "$a" in *activating*) ;; *) exit 0 ;; esac ;;
  'pandora-upgrade-*.service') [ "${FAKE_UPGRADE:-}" != 1 ] || echo 'pandora-upgrade-20261219T090147Z.service loaded activating start x' ;;
  pandora-panel-pull.service) [ "${FAKE_PULL:-}" != 1 ] || echo 'pandora-panel-pull.service loaded activating start x' ;;
esac; done
SH
chmod +x "$w/bin/systemctl"
mp() { PATH="$w/bin:$PATH" bash manage publish; }
FAKE_UPGRADE=1 mp || { echo 'FAIL 升级单元在跑时 publish 失败' >&2; exit 1; }
FAKE_PULL=1 reject mp   # 拉取服务平时每分钟轮询，没有升级在进行：照样报失败
mkdir -p "$w/pull/v1.2.9"; echo 'v1.2.9 v1.2.8' >"$w/pull/v1.2.9/pending"
FAKE_PULL=1 mp || { echo 'FAIL 拉取服务在升级（只换前端、或单元退出后还没写 events）时 publish 失败' >&2; exit 1; }
reject mp               # pending 留着但拉取服务没在跑（卡住）：照样报失败
echo 'PASS 定时签名：升级进行中跳过，平时签不出照样失败'
