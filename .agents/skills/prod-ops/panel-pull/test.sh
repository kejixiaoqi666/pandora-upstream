#!/usr/bin/env bash
set -euo pipefail
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_COUNT=0
here=$(cd "$(dirname "$0")" && pwd)
W=$(mktemp -d); trap 'rm -rf -- "$W"' EXIT
export HOME=$W/home FAKE_DIR=$W PANDORA_RELEASE_BJ_TIME=12:00
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
mkdir -p "$HOME" "$W/bin" "$W/units" "$W/src" "$W/state"
cp -r "$here/../../.." "$W/src/.agents"
mkdir -p "$W/src/panel/deploy"
cp "$here"/../../../../panel/deploy/{upgrade,get}.sh "$W/src/panel/deploy/"
# 复用 deploy_test 的假远端、日志和单元。选区结束于 PATH 设置。
sed -n '/^# 假 ssh：/,/^export PATH=/p' "$here/../deploy_test.sh" >"$W/setup"
source "$W/setup"
cp "$W/bin/systemctl" "$W/original-systemctl"
[[ $(command -v ssh) == "$W/bin/ssh" ]]
mv "$W/bin/ssh" "$W/bin/test-ssh"
cat >"$W/bin/ssh" <<'EOF'
#!/bin/bash
case "$*" in
 *'list-units'*) echo v1.0.0;;
 *'uname -m'*) echo x86_64;;
 *'upgrade.sh status'*) echo '程序：v1.0.0(sha256:test)';;
 *) exec test-ssh "$@";;
esac
EOF
cat >"$W/bin/gh" <<'EOF'
#!/bin/bash
case "$*" in
 'repo view'*) echo test/test;;
 'attestation verify '*)
   # PENDING=<n>：前 n 次像刚出包那样查不到证明
   n=$(cat "$FAKE_DIR/pending" 2>/dev/null || echo 0)
   if ((n < ${PENDING:-0})); then echo $((n + 1)) >"$FAKE_DIR/pending"; echo 'Error: HTTP 404: Not Found (https://api.github.com/repos/shiheishan/pandora/attestations/sha256:0)'; exit 1; fi
   [[ ${*:4} == "--repo shiheishan/pandora --signer-workflow shiheishan/pandora/.github/workflows/release.yml --source-ref refs/tags/$VERSION --source-digest $SHA --deny-self-hosted-runners" && -f $3 && ${3##*/} != "${DENY:-}" ]];;
 'release download'*' -p SHA256SUMS -D '*)
   hash=$(printf '%064d  SHA256SUMS\n' 1 | sha256sum)
   printf '%s  pandora-panel_%s_linux_amd64.tar.gz.manifest.sha256\n' "${hash%% *}" "$VERSION" >"$7/$5";;
 'release download'*'.tar.gz -D '*) echo "${ARCHIVE:-archive}" >"$7/$5";;
 'release download'*'pandora-panel_'*' -D '*) printf '%064d  SHA256SUMS\n' "${MANIFEST:-1}" >"$7/$5";;
 'release download'*' -D '*) printf '%064d  SHA256SUMS\n' 1 >"$7/$5";;
 'release download'*) printf '%064d  SHA256SUMS\n' "$(cat "$FAKE_DIR/sum")";;
 *) exit 1;;
esac
EOF
/bin/chmod +x "$W/bin/ssh" "$W/bin/gh"
printf '1\t观察\n8\t结论：成功\nEND\t8\n' >"$W/scenario"
echo 'echo launch >>"$FAKE_DIR/count"' >>"$W/bin/systemd-run"
git init -q --bare "$W/origin"
ssh-keygen -q -t ed25519 -N '' -f "$W/key"
ssh-keygen -q -t ed25519 -N '' -f "$W/other"
cd "$W/src"
git init -q -b main; git remote add origin "$W/origin"
git add .; git commit -qm base; git tag v1.0.0; git tag prod/v1.0.0
mkdir -p panel/internal; touch panel/internal/sample.go; git add .; git commit -qm target
v=v1.0.1; sha=$(git rev-parse HEAD); git tag "$v"
git push -q origin main HEAD:dev --tags
# 签名用的 sleep 只记下等了多久
mkdir -p "$W/signbin"; printf '#!/bin/bash\necho "$1" >>"$FAKE_DIR/sleeps"\n' >"$W/signbin/sleep"; /bin/chmod +x "$W/signbin/sleep"
sign() { PATH="$W/signbin:$PATH" VERSION=$v SHA=$sha PANEL_SIGNING_KEY="$(cat "$W/key")" bash "$here/sign.sh" "$v" "$sha"; }
# 证明对不上立即失败，不重试；一直查不到的重试完照样失败、不认领
if DENY=SHA256SUMS sign || MANIFEST=2 sign; then exit 1; fi
test ! -e "$W/sleeps"
if PENDING=99 sign; then exit 1; fi
test "$(paste -sd, "$W/sleeps")" = 15,30,60,120,120,120,120
test -z "$(git ls-remote origin 'refs/tags/prod-claim/*')"
# 前两次查不到，同一次运行里重试到查得到就认领
rm "$W/sleeps" "$W/pending"
PENDING=2 DENY=pandora-panel_${v}_linux_amd64.tar.gz.manifest.sha256 GITHUB_OUTPUT="$W/output" sign
test "$(paste -sd, "$W/sleeps")" = 15,30
GITHUB_OUTPUT="$W/output" sign; GITHUB_OUTPUT="$W/output" sign
test "$(cat "$W/output")" = "claimed=$v"
test "$(git tag -l 'prod-claim/*' | wc -l)" = 1
rc=0; bash .agents/skills/release/release.sh claim "$v" T-00000000-0000-0000-0000-000000000001 || rc=$?
test "$rc" = 4
# 后面 run.sh 的用例从有 prod-start/ 的旧状态开始
git tag -a -m test "prod-start/$v"; git push -q origin "refs/tags/prod-start/$v"
cd "$W/state"
touch events
git clone -qb main "$W/origin" repo
run() { bash "$here/run.sh"; }
run; test ! -e "$W/count"
touch enabled
echo "panel $(cat "$W/other.pub")" >signers
if run; then exit 1; fi
echo "panel $(cat "$W/key.pub")" >signers
echo 2 >"$W/sum"
if run; then exit 1; fi
echo 1 >"$W/sum"
# prod-start/ 撤掉之后只认签名认领；还有的指向别的提交就拒绝
git -C "$W/src" tag -f -a -m wrong "prod-start/$v" v1.0.0 >/dev/null; git -C "$W/src" push -q -f origin "refs/tags/prod-start/$v"
git -C repo tag -d "prod-start/$v" >/dev/null
if run; then exit 1; fi
test ! -e "$W/count"
git -C "$W/src" push -q origin ":refs/tags/prod-start/$v"; git -C repo tag -d "prod-start/$v" >/dev/null
run; run
test "$(wc -l <"$W/count")" = 1
test "$(cut -f4 events | paste -sd,)" = ok
unit=$(head -1 events | cut -f3)
grep -Fq 'PANDORA_UPGRADE_SIGNED_PULL=1' "$W/units/$unit/argv"
mkdir -p "$W/pandora-upgrade"
sed -i '2i if [[ $* == "start --no-block pandora-health.service" ]]; then echo wake >>"$FAKE_DIR/wakes"; exit 0; fi' "$W/bin/systemctl"
for result in ok rolled-back failed refused; do
  echo "$v v1.0.0" >"$v/pending"
  # 模拟等待进程在写终态前退出，重复接手也只能补记一次。
  : >events
  printf '2026-12-12T12:00:00Z\t%s\tupgrade\t%s\t%s\twhy\n' "$unit" "$v" "$result" >"$W/pandora-upgrade/results.log"
  run
  echo "$v v1.0.0" >"$v/pending" # 事件已落盘、删除 pending 前崩溃
  run
  expected=failed; if [[ $result == ok ]]; then expected=ok; fi
  if [[ $result == refused ]]; then expected=refused; fi
  test "$(cut -f4 events | paste -sd,)" = "$expected" || { echo "missing $expected"; exit 1; }
  test ! -e "$v/pending"
  test "$(wc -l <"$W/count")" = 1
done
test "$(wc -l <"$W/wakes")" = 1
# 从干净的认领状态再走一次真实 apply。退出码 1 不足以判拒绝，假单元另写结果流水。
mv "$v" previous
mv "$W/units" "$W/previous-units"; mkdir "$W/units"
: >events
: >"$W/pandora-upgrade/results.log"
sed -i '/^  mkdir -p .*remote"; printf/i\  r=refused; printf "%s\\t%s\\tupgrade\\tv1.0.1\\trefused\\twhy\\n" "$(date -u +%FT%TZ)" "${*: -1}" >>"$FAKE_DIR/pandora-upgrade/results.log"' "$W/bin/systemctl"
if run; then exit 1; fi
test "$(cut -f4 events)" = refused
test ! -e "$v/pending"
run
test "$(wc -l <"$W/wakes")" = 2
test "$(wc -l <"$W/count")" = 2
echo 'PASS 签名认领、未启用、错公钥、错摘要、暂停、重复交接、直接返回终态与断线补记'

# 安装器只替换系统路径和远端地址。用真实 git 与文件权限，systemctl 只记请求。
mkdir "$W/stage" "$W/system"
cd "$W/stage"
rm "$W/bin/chmod"
cp "$here"/{local.sh,run.sh,pandora-panel-pull.*} .
cp "$W/key.pub" signing.pub
sed -e "s|/var/lib/pandora-panel-pull|$W/host|g" -e "s|/etc/systemd/system/|$W/system/|g" \
  -e "s|https://github.com/shiheishan/pandora.git|$W/origin|g" "$here/install.sh" >install.sh
printf '%s\n' '#!/bin/bash' 'echo "$*" >>"$FAKE_DIR/actions"' >"$W/bin/systemctl"
bash install.sh install
[[ ! -e $W/host/enabled && $(stat -c %a "$W/host/events") == 644 && $(stat -c %a "$W/host/repo") == 700 ]]
echo record >"$W/host/events"
"$W/host/manage.sh" enable
[[ -f $W/host/enabled ]]
"$W/host/manage.sh" disable
[[ ! -e $W/host/enabled && $(cat "$W/host/events") == record ]]
diff -u <(printf '%s\n' daemon-reload 'enable --now pandora-panel-pull.timer' 'disable --now pandora-panel-pull.timer') "$W/actions"
echo 'PASS 安装默认关闭，启停只动定时器，保留事件'

# 已装好的机器换脚本（update）：换 run.sh、包装脚本与单元，公钥、事件、启用状态不动；启用着才重启定时器
: >"$W/actions"
echo '# next' >>run.sh; sed -i 's/^OnUnitInactiveSec=.*/OnUnitInactiveSec=7s/' pandora-panel-pull.timer
cp "$W/host/signers" "$W/signers.before"
bash install.sh update
cmp run.sh "$W/host/run.sh"; cmp local.sh "$W/host/bin/gh"; cmp local.sh "$W/host/bin/ssh"; cmp install.sh "$W/host/manage.sh"
grep -qx 'OnUnitInactiveSec=7s' "$W/system/pandora-panel-pull.timer"
cmp "$W/signers.before" "$W/host/signers"
[[ $(cat "$W/host/events") == record && ! -e $W/host/enabled && $(stat -c %a "$W/host/run.sh") == 700 ]]
[[ -z $(find "$W/host" -name '*.new') ]]
diff -u <(echo daemon-reload) "$W/actions"
"$W/host/manage.sh" enable; : >"$W/actions"
bash install.sh update
[[ -f $W/host/enabled ]]
diff -u <(printf '%s\n' daemon-reload 'restart pandora-panel-pull.timer') "$W/actions"
# 有拉取在跑（持着 run.sh 的锁）：等不到就什么都不换
echo '# later' >>run.sh; : >"$W/actions"
( exec 9>"$W/host/lock"; flock 9; /bin/sleep 3 ) &
/bin/sleep 0.5
if PANEL_PULL_UPDATE_WAIT=1 bash install.sh update; then echo 'FAIL 有拉取在跑时 update 没有等'; exit 1; fi
wait
if cmp -s run.sh "$W/host/run.sh" || [[ -s $W/actions ]]; then echo 'FAIL 等不到锁却换了东西'; exit 1; fi
# 没装过的机器不给 update（要走 install：它核公钥）
mkdir "$W/nohost"
sed "s|$W/host|$W/nohost|g" install.sh >install-fresh.sh
if bash install-fresh.sh update 2>/dev/null; then echo 'FAIL 没装过的机器 update 成功了'; exit 1; fi
if [[ -n $(ls -A "$W/nohost") ]]; then echo 'FAIL 没装过的机器 update 留下了文件'; exit 1; fi
"$W/host/manage.sh" disable
echo 'PASS update 原子换脚本与单元，不动公钥、事件与启用状态，有拉取在跑就等'

# push.sh：只传 origin/main 那个提交里的那一份，改过的检出拒绝、不连面板机。origin 必须是本仓库，
# 这里用 git 的 insteadOf 把它指到假远端
mkdir -p "$W/pushrepo/pull" "$W/pushbin" "$W/pushed"
git init -q --bare "$W/pushorigin"
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.$W/pushorigin.insteadOf" GIT_CONFIG_VALUE_0=https://github.com/shiheishan/pandora.git
(
  cd "$W/pushrepo"; git init -q -b main; git remote add origin https://github.com/shiheishan/pandora.git
  cp "$here"/{install.sh,run.sh,local.sh,push.sh,pandora-panel-pull.service,pandora-panel-pull.timer} pull/
  git add .; git commit -qm pull; git push -q origin main
)
printf '%s\n' '#!/bin/bash' 'echo "$1" >>"$FAKE_DIR/pushed/host"; printf "%s\n" "$2" >"$FAKE_DIR/pushed/cmd"; cat >"$FAKE_DIR/pushed/tar"' >"$W/pushbin/ssh"
/bin/chmod +x "$W/pushbin/ssh"
PATH="$W/pushbin:$PATH" bash "$W/pushrepo/pull/push.sh" >/dev/null
[[ $(cat "$W/pushed/host") == prod ]]
diff -u <(printf '%s\n' install.sh local.sh pandora-panel-pull.service pandora-panel-pull.timer run.sh) <(tar -tf "$W/pushed/tar" | sort)
grep -q 'bash install.sh update' "$W/pushed/cmd"
tar -xOf "$W/pushed/tar" run.sh | cmp - "$here/run.sh"
rm "$W/pushed/host"
echo '# 没发版的改动' >>"$W/pushrepo/pull/run.sh"
if PATH="$W/pushbin:$PATH" bash "$W/pushrepo/pull/push.sh" >/dev/null 2>&1; then echo 'FAIL 改过的检出也传了'; exit 1; fi
[[ ! -e $W/pushed/host ]]
# 索引把文件标成没变（git diff 看不出来）：照样拒绝（oracle 审查 12-24）
git -C "$W/pushrepo" update-index --assume-unchanged pull/run.sh
git -C "$W/pushrepo" diff --quiet origin/main -- pull/run.sh
if PATH="$W/pushbin:$PATH" bash "$W/pushrepo/pull/push.sh" >/dev/null 2>&1; then echo 'FAIL 索引标成没变的改动也传了'; exit 1; fi
[[ ! -e $W/pushed/host ]]
git -C "$W/pushrepo" update-index --no-assume-unchanged pull/run.sh; git -C "$W/pushrepo" checkout -q -- pull/run.sh
# 提交了但没上 origin/main 的也不传；origin 不是本仓库的不传
(cd "$W/pushrepo"; echo '# dev' >>pull/local.sh; git commit -qam dev)
if PATH="$W/pushbin:$PATH" bash "$W/pushrepo/pull/push.sh" >/dev/null 2>&1; then echo 'FAIL 没上 main 的提交也传了'; exit 1; fi
git -C "$W/pushrepo" reset -q --hard origin/main
git -C "$W/pushrepo" remote set-url origin "$W/pushorigin"
if PATH="$W/pushbin:$PATH" bash "$W/pushrepo/pull/push.sh" >/dev/null 2>&1; then echo 'FAIL origin 不是本仓库也传了'; exit 1; fi
[[ ! -e $W/pushed/host ]]
export GIT_CONFIG_COUNT=0; unset GIT_CONFIG_KEY_0 GIT_CONFIG_VALUE_0
echo 'PASS push.sh 只传 origin/main 那个提交里的那一份'

# 真标签、计划与签名回执。回执脚本只替换主机路径。
cd "$W/src"
git revert --no-edit HEAD >/dev/null
mkdir -p panel/frontend
publish() {
  v=$1
  echo "$v" >panel/frontend/ui
  git add .; git commit -qm "$v"; sha=$(git rev-parse HEAD)
  git tag "$v"
  git push -q origin main HEAD:dev --tags
}
pull() (cd "$W/state"; bash "$here/run.sh")
reject() { if "$@"; then echo "应拒绝：$*"; exit 1; fi; }
launches() { wc -l <"$W/count"; }
sum=$(printf '%064d' 1)
# 前端热切换 2026-12-24 撤掉：带 web 的旧式认领（签名是对的）面板机不执行，不留状态
publish v1.0.2
git -c gpg.format=ssh -c user.signingkey="$W/key" tag -s "prod-claim/$v-1" "$sha" \
  -m "panel-pull-v1 shiheishan/pandora v1.0.0 $v $sha amd64 $sum $(date +%s) web $sum $sum"
git push -q origin "refs/tags/prod-claim/$v-1"
before=$(launches)
reject pull
[[ ! -e $W/state/$v && $(launches) == "$before" ]]
# 只改前端的版本照样签整包认领，仓库变量 PANEL_WEB_PULL 没人读了
publish v1.0.3
PANEL_WEB_PULL=on sign
claim_oid=$(git rev-parse "refs/tags/prod-claim/$v-1")
[[ $(git tag -l --format='%(contents:subject)' "prod-claim/$v-1") =~ ^panel-pull-v1\ shiheishan/pandora\ v1\.0\.0\ v1\.0\.3\ $sha\ amd64\ $sum\ [0-9]{10}$ ]]
mkdir -p "$W/results"
sed "s|^root=.*|root=$W/state|;s|^results=.*|results=$W/results|;s|^release=.*|release=$W/release.env|" \
  "$here/../../../../panel/deploy/panel-result.sh" >"$W/sign"
cp "$W/other" "$W/state/result-key"
mv "$W/units" "$W/old"; mkdir "$W/units"
cp "$W/original-systemctl" "$W/bin/systemctl"
pull; pull
[[ $(launches) == $((before + 1)) ]]
unit=$(tail -1 "$W/state/events" | cut -f3)
# 认领记录的格式不变（五个字段）：撤掉之前那些版本的回执脚本还按它读
[[ $(cat "$W/state/proof-$v") == "$claim_oid v1.0.0 full - embedded" ]]
printf 'unit=%s\naction=upgrade\nfrom=v1.0.0\nto=%s\nresult=ok\nfirst_ready=%s\n' "$unit" "$v" "$EPOCHSECONDS" >"$W/results/$unit"
# 装着的还不是这一版：不签
echo PANDORA_RELEASE_VERSION=v1.0.0 >"$W/release.env"
reject bash "$W/sign"
echo "PANDORA_RELEASE_VERSION=$v" >"$W/release.env"
bash "$W/sign" >"$W/result"
grep -E "^panel-result-v2 shiheishan/pandora v1\.0\.0 $v $sha $claim_oid $unit ok ok first_ready=[0-9]{10}$" "$W/result"
bash "$W/sign" read | cmp - "$W/result"
# 回执只签给 run.sh 验过签的那个认领对象；交付方式不是整包的记录（热切换留下的）不签
cp "$W/state/proof-$v" "$W/proof.ok"
printf '%s v1.0.0 full - embedded\n' "$(git rev-parse v1.0.0)" >"$W/state/proof-$v"
reject bash "$W/sign"
reject bash "$W/sign" read
sed 's/ full / web /' "$W/proof.ok" >"$W/state/proof-$v"
reject bash "$W/sign"
cp "$W/proof.ok" "$W/state/proof-$v"
bash "$W/sign" read | cmp - "$W/result"
# 整包回滚后的下一版从回滚前的生产版本认领
git tag "prod/$v"; git tag "prod-failed/$v"
publish v1.0.4; sign
[[ $(git tag -l --format='%(contents:subject)' "prod-claim/$v-1" | cut -d' ' -f3) == v1.0.0 ]]
echo 'PASS 只签整包认领、不执行带 web 的旧认领、回执绑定认领对象、缓存失效、回滚后的认领基准'
