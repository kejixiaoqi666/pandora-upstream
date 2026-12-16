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
   [[ ${*:4} == "--repo shiheishan/pandora --signer-workflow shiheishan/pandora/.github/workflows/release.yml --source-ref refs/tags/$VERSION --source-digest $SHA --deny-self-hosted-runners" && -f $3 && ${3##*/} != "${DENY:-}" ]];;
 'release download'*'.tar.gz -D '*) echo archive >"$7/$5";;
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
sign() { VERSION=$v SHA=$sha PANEL_SIGNING_KEY="$(cat "$W/key")" bash "$here/sign.sh" "$v" "$sha"; }
if DENY=pandora-panel_${v}_linux_amd64.tar.gz.manifest.sha256 sign; then exit 1; fi
GITHUB_OUTPUT="$W/output" sign; GITHUB_OUTPUT="$W/output" sign
test "$(cat "$W/output")" = "claimed=$v"
test "$(git tag -l 'prod-claim/*' | wc -l)" = 1
rc=0; bash .agents/skills/release/release.sh claim "$v" T-00000000-0000-0000-0000-000000000001 || rc=$?
test "$rc" = 4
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
