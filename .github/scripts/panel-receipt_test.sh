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

# 连续两次只切前端，回滚凭据一直绑定原程序。
rs=$here/../../.agents/skills/release/release.sh
from=v1.2.2
git -C repo tag "$from"
git -C repo tag -a -m initial "prod/$from"
sum=$(printf '%064d' 1)
for next in v1.2.5 v1.2.6; do
  git -C repo commit -qm web --allow-empty
  sha=$(git -C repo rev-parse HEAD)
  git -C repo tag "$next"
  git -C repo tag -a -m start "prod-start/$next"
  git -C repo -c gpg.format=ssh -c user.signingkey="$w/claim" tag -s "prod-claim/$next-1" \
    -m "panel-pull-v1 shiheishan/pandora $from $next $sha amd64 $sum 1790000000 web $sum $sum"
  git -C repo push -q origin main --tags
  oid=$(git -C repo rev-parse "prod-claim/$next-1")
  web_result() {
    local msg="panel-result-v2 shiheishan/pandora $from $next $sha $oid $unit ok ok first_ready=1790816555 actual=$1"
    echo "$msg"
    ssh-keygen -Y sign -q -f result-key -n pandora-result <<<"$msg"
  }
  web_result v1.2.3 | reject receive
  web_result v1.2.2 | receive
  git -C receiver fetch -q origin --tags
  [[ $(cd receiver; bash "$rs" production-base) == "$next" ]]
  [[ $(cd receiver; bash "$rs" production-binary-base) == v1.2.2 ]]
  from=$next
done
echo 'PASS 无值班渠道：签名、原单元、推送失败重试、重复收件、暂停、后台回滚'
