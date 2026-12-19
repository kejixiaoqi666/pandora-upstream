#!/usr/bin/env bash
set -euo pipefail
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_COUNT=0
here=$(cd "$(dirname "$0")" && pwd)
W=$(mktemp -d); trap 'rm -rf -- "$W"' EXIT
export HOME=$W/home FAKE_DIR=$W PANDORA_RELEASE_BJ_TIME=12:00 PANDORA_DEPLOY_PAUSE_ENV=$W/pause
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
 *'fleet servers'*) exit 0;;
 *'node-round.sh status'*) cat "$FAKE_DIR/round.env";;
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
printf 'ROUND=active\nWAVE=0\nGREEN=0\n' >"$W/round.env"
cp "$W/round.env" "$W/original"
mkdir -p "$W/remote/tool"
echo old >"$W/remote/tool/node-round.sh"
printf '1\t观察\n8\t结论：成功\nEND\t8\n' >"$W/scenario"
echo 'echo launch >>"$FAKE_DIR/count"' >>"$W/bin/systemd-run"
echo AUTO_RELEASE=on >"$W/pause"
git init -q --bare "$W/origin"
ssh-keygen -q -t ed25519 -N '' -f "$W/key"
ssh-keygen -q -t ed25519 -N '' -f "$W/other"
cd "$W/src"
git init -q -b main; git remote add origin "$W/origin"
git add .; git commit -qm base; git tag v1.0.0; git tag prod/v1.0.0
mkdir -p panel/internal; touch panel/internal/sample.go; git add .; git commit -qm target
v=v1.0.1; sha=$(git rev-parse HEAD); git tag "$v"; git tag -a -m test prod-start/$v
git push -q origin main HEAD:dev --tags
# 签名用的 sleep 只记下等了多久
mkdir -p "$W/signbin"; printf '#!/bin/bash\necho "$1" >>"$FAKE_DIR/sleeps"\n' >"$W/signbin/sleep"; /bin/chmod +x "$W/signbin/sleep"
sign() { PATH="$W/signbin:$PATH" VERSION=$v SHA=$sha PANEL_SIGNING_KEY="$(cat "$W/key")" bash "$here/sign.sh" "$v" "$sha"; }
# prod-start/ 要撤掉（2026-12-19）：指向别的提交就拒签；删掉之后下面照常签（没有也签）
git tag -f -a -m wrong "prod-start/$v" v1.0.0 >/dev/null; git push -q -f origin "refs/tags/prod-start/$v"
if sign; then exit 1; fi
test -z "$(git ls-remote origin 'refs/tags/prod-claim/*')"
git push -q origin ":refs/tags/prod-start/$v"; git tag -d "prod-start/$v" >/dev/null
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
echo DEPLOY_PAUSED=1 >>"$W/pause"
if run; then exit 1; fi
test ! -e "$W/count"
echo AUTO_RELEASE=on >"$W/pause"
# prod-start/ 撤掉之后只认签名认领；还有的指向别的提交就拒绝
git -C "$W/src" tag -f -a -m wrong "prod-start/$v" v1.0.0 >/dev/null; git -C "$W/src" push -q -f origin "refs/tags/prod-start/$v"
git -C repo tag -d "prod-start/$v" >/dev/null
if run; then exit 1; fi
test ! -e "$W/count"
git -C "$W/src" push -q origin ":refs/tags/prod-start/$v"; git -C repo tag -d "prod-start/$v" >/dev/null
run; run
test "$(wc -l <"$W/count")" = 1
cmp "$W/original" "$W/round.env"
cmp "$here/../node-round.sh" "$W/remote/tool/node-round.sh"
grep -Fq " $sha " "$W/remote/tool/node-round.sh.src"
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
echo 'PASS 签名认领、旧入口互斥、未启用、错公钥、错摘要、暂停、重复交接、直接返回终态与断线补记'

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

# 真标签、计划与签名回执。替换主机路径、两个 HTTP 端口和安装器。
cd "$W/src"
git revert --no-edit HEAD >/dev/null
mkdir -p panel/frontend
publish() {
  v=$1
  echo "$v" >panel/frontend/ui
  git add .; git commit -qm "$v"; sha=$(git rev-parse HEAD)
  git tag "$v"; git tag -am start "prod-start/$v"
  git push -q origin main HEAD:dev --tags
}
publish v1.0.2
sign
[[ $(git tag -l --format='%(contents:subject)' "prod-claim/$v-1") != *' web '* ]]
export PANEL_WEB_PULL=on
publish v1.0.3
for name in "pandora-web_$v.tar.gz" "pandora-web_$v.tar.gz.manifest.sha256"; do
  if DENY=$name sign; then exit 1; fi
done
sign
id=$(printf '%064d' 1)
[[ $(git tag -l --format='%(contents:subject)' "prod-claim/$v-1") == *" web $id "* ]]
mkdir -p "$W/deploy" "$W/results"
sed "s|/opt/pandora/|$W/|g;s|/run/pandora-upgrade.lock|$W/upgrade.lock|" "$here/run.sh" >"$W/run"
sed "s|^root=.*|root=$W/state|;s|^results=.*|results=$W/results|;s|^release=.*|release=$W/release.env|" \
  "$here/../../../../panel/deploy/panel-result.sh" >"$W/sign"
cp "$W/other" "$W/state/result-key"
printf '#!/bin/bash\necho pandora v1.0.0\necho 提交 %s\n' "$(git rev-parse v1.0.0)" >"$W/bin/pandora"
chmod +x "$W/bin/pandora"
printf 'PANDORA_RELEASE_VERSION=v1.0.0\nPANDORA_BINARY_SHA256=%s\n' "$(sha256sum /proc/$$/exe | cut -c1-64)" >"$W/release.env"
printf '#!/bin/bash\necho %s\n' "$$" >"$W/bin/systemctl"
cat >"$W/deploy/install-web.sh" <<'EOF'
set -eu
case $1 in
  status) cat "$FAKE_DIR/live"; exit ;;
  install|rollback) if flock -n "$FAKE_DIR/upgrade.lock" true; then exit 42; fi ;;
  *) exit 1 ;;
esac
echo "$1 ${!#}" >>"$FAKE_DIR/web-actions"
echo "${!#}" >"$FAKE_DIR/live"
EOF
cat >"$W/bin/curl" <<'EOF'
#!/bin/bash
live=$(cat "$FAKE_DIR/live")
if [[ ${!#} == */readyz ]]; then echo 200; exit; fi
if [[ ${!#} == *9001/ && $live != embedded && ${BAD:-} == yes ]]; then live=wrong; fi
printf 'HTTP/1.1 200 OK\r\nX-Pandora-Web-Version: %s\r\nX-Pandora-Web-Delivery: %s\r\n' "$live" "${DELIVERY:-1}"
EOF
chmod +x "$W/bin/curl"
pull() (cd "$W/state"; bash "$W/run")
reject() { if "$@"; then echo "应拒绝：$*"; exit 1; fi; }
echo embedded >"$W/live"
ARCHIVE=changed reject pull
(exec 7>"$W/upgrade.lock"; flock 7; pull)
test ! -e "$W/state/$v"
BAD=yes pull
[[ $(cat "$W/live") == embedded && $(tail -1 "$W/web-actions") == 'rollback embedded' ]]
bash "$W/sign" | grep '^panel-result-v1 .* failed rolled-back$'
publish v1.0.4; sign; pull; pull
[[ $(cat "$W/live") == "$id" && $(wc -l <"$W/web-actions") == 3 ]]
bash "$W/sign" >"$W/result"
bash "$W/sign" read | cmp - "$W/result"
echo embedded >"$W/live"
reject bash "$W/sign" read
echo "$id" >"$W/live"
git tag "prod/$v"
publish v1.0.5; sign
# 不支持热切换的进程走原整包。计划从程序版本开始，回执从上一逻辑版开始。
mv "$W/units" "$W/old"; mkdir "$W/units"
cp "$W/original-systemctl" "$W/bin/systemctl"
DELIVERY=0 pull
unit=$(tail -1 "$W/state/events" | cut -f3)
grep -q ' full ' "$W/state/proof-$v"
printf 'unit=%s\naction=upgrade\nfrom=v1.0.0\nto=%s\nresult=ok\n' "$unit" "$v" >"$W/results/$unit"
echo "PANDORA_RELEASE_VERSION=$v" >"$W/release.env"
reject bash "$W/sign"
echo embedded >"$W/live"
bash "$W/sign" | grep "^panel-result-v1 shiheishan/pandora v1.0.4 $v .* ok ok$"
printf 'unit=%s-monitor\naction=monitor\nfrom=%s\nto=%s\nresult=rolled-back\n' "$unit" "$v" "$v" >"$W/results/$unit-monitor"
echo PANDORA_RELEASE_VERSION=v1.0.0 >"$W/release.env"
reject bash "$W/sign"
echo "$id" >"$W/live"
bash "$W/sign" | grep "^panel-result-v1 shiheishan/pandora v1.0.4 $v .* monitor rolled-back$"
git tag "prod/$v"; git tag "prod-failed/$v"
publish v1.0.6; sign
base=$(git tag -l --format='%(contents:subject)' "prod-claim/$v-1" | cut -d' ' -f3)
echo "整包回滚后认领基准：$base"
mv "$W/units" "$W/old2"; mkdir "$W/units"
sed -i "2i if [[ \$* == 'show -p MainPID --value pandora-serve.service' ]]; then echo $$; exit; fi" "$W/bin/systemctl"
printf 'PANDORA_BINARY_SHA256=%s\n' "$(sha256sum /proc/$$/exe | cut -c1-64)" >>"$W/release.env"
printf 'id=test\nversion=v1.0.0\nuntil=%s\n' "$((EPOCHSECONDS+600))" >"$W/pandora-upgrade/monitor.env"
[[ $base == v1.0.4 ]]
pull
grep ' full ' "$W/state/proof-$v"
[[ $(wc -l <"$W/web-actions") == 3 ]]
grep -E '^panel-result-v2 .* ok ok first_ready=[0-9]{10} actual=v1\.0\.0$' "$W/result"
touch panel/backend.go
publish v1.0.7; sign
[[ $(git tag -l --format='%(contents:subject)' "prod-claim/$v-1") != *' web '* ]]
echo 'PASS 默认关闭、双附件来源、篡改、互斥、双端核验回退、缓存失效、前端之后整包回执'
