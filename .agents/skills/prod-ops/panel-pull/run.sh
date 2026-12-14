#!/usr/bin/env bash
# systemd 的 WorkingDirectory 是本机私有状态目录。安装时固定 origin 和验签公钥。
set -euo pipefail
umask 077
root=$PWD
exec 9>lock
flock -n 9 || exit 0
emit() {
  local tmp=$root/events.new
  cat "$root/events" >"$tmp"
  printf '%s\t%s\t%s\t%s\t%s\n' "$v" "$from" "$unit" "$1" "${2:-$EPOCHSECONDS}" >>"$tmp"
  chmod 644 "$tmp"
  mv "$tmp" "$root/events"
  sync -f "$root"
}
# 等待进程可能比升级单元先退出。联网前按原单元和目标版查结果，只补记，不再 apply。
results=$root/../pandora-upgrade/results.log
reconcile() {
  local pending=$1 row at result stage epoch
  [[ -s $results ]] || return 0
  row=$(awk -F '\t' -v u="$unit" -v v="$v" '$2==u && ($3=="install" || $3=="upgrade") && $4==v {print $1,$5}' "$results")
  [[ -n $row && $row != *$'\n'* ]] || return 0
  read -r at result <<<"$row"
  case $result in
    ok|refused) stage=$result ;;
    rolled-back|failed|operator|paused) stage=failed ;;
    *) return 0 ;;
  esac
  if ! grep -Fq "$unit"$'\t'"$stage"$'\t' "$root/events"; then
    epoch=$(date -d "$at" +%s)
    emit "$stage" "$epoch"
    # upgrade.sh 触发的心跳可能早于事件落盘。拒绝只叫接手，不打失败标签。
    if [[ $stage == refused ]]; then systemctl start --no-block pandora-health.service || true; fi
  fi
  rm "$pending"
}
if [[ -s $results ]]; then
  for pending in "$root"/v*/pending; do
    [[ -f $pending ]] || continue
    read -r v from <"$pending"
    unit=$(sed -nE 's/^deploy: 已起单元 (pandora-upgrade-[0-9]{8}T[0-9]{6}Z)（.*/\1/p' "${pending%/*}/log")
    [[ $unit =~ ^pandora-upgrade-[0-9]{8}T[0-9]{6}Z$ ]] || continue
    reconcile "$pending"
  done
fi
[[ -f enabled ]] || exit 0
cd repo
git fetch -q --no-tags origin '+refs/heads/main:refs/remotes/origin/main' '+refs/heads/dev:refs/remotes/origin/dev' 'refs/tags/*:refs/tags/*'
claim=$(git for-each-ref --sort=-v:refname --count=1 --format='%(refname:strip=2)' refs/tags/prod-claim/)
[[ $claim =~ ^prod-claim/(v[0-9]+\.[0-9]+\.[0-9]+)-1$ ]] || exit 0
v=${BASH_REMATCH[1]}
dir=$root/$v
[[ ! -e $dir && -z $(git tag -l "prod/$v" "prod-guard/$v" "prod-failed/$v") ]] || exit 0
ref=refs/tags/$claim
message=$(git for-each-ref --format='%(contents:subject)' "$ref")
[[ $message == 'panel-pull-v1 '* ]] || exit 0
git -c gpg.program=/bin/false -c gpg.x509.program=/bin/false -c gpg.ssh.allowedSignersFile="$root/signers" verify-tag "$ref"
read -r protocol repository from target sha arch sum issued extra <<<"$message"
[[ $repository == shiheishan/pandora && $target == "$v" && $from =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $arch == amd64 ]]
[[ $sha =~ ^[a-f0-9]{40}$ && $sum =~ ^[a-f0-9]{64}$ && $issued =~ ^[1-9][0-9]{9}$ && -z $extra ]]
fresh() { (( issued <= EPOCHSECONDS && EPOCHSECONDS < issued + 900 )); }
fresh || exit 0
for tag in "$claim" "$v" "prod-start/$v"; do
  test "$(git rev-parse --verify "refs/tags/$tag^{commit}")" = "$sha"
done
git merge-base --is-ancestor "$sha" origin/main
git merge-base --is-ancestor "refs/tags/$from" "$sha"
test "$from" != "$v" && test "$(printf '%s\n' "$from" "$v" | sort -V | tail -1)" = "$v" || exit 1
git checkout -q --detach --force "$sha"
git clean -qfdx
ops=.agents/skills/prod-ops
export PANDORA_PROD_UPGRADE_STATE=$root/plans
bash "$ops/prod-upgrade.sh" plan panel "$v" >"$root/plan"
plan=$(sed -nE 's/^计划号：(p[0-9a-f]+)（.*/\1/p' "$root/plan")
[[ $plan =~ ^p[0-9a-f]+$ ]]
for pin in KIND=panel "FROM=$from" "VERSION=$v" "COMMIT=$sha" "SUMS=$sum" "ARCH=$arch"; do
  grep -Fxq "$pin" "$root/plans/$plan.env"
done
# 一旦有可能起过单元就不再提交。崩溃时由原单元续做，未知结果留给 release-watch。
latest=$(git ls-remote --refs origin "refs/tags/prod-claim/$v-*" "refs/tags/prod/$v" "refs/tags/prod-failed/$v" "refs/tags/prod-guard/$v")
[[ $latest == "$(git rev-parse "$ref")"$'\t'"$ref" && -f $root/enabled ]]
fresh
mkdir "$dir"
echo "$sum" >"$dir/sums"
echo "$v $from" >"$dir/pending"
: >"$dir/log"
export PANDORA_PANEL_PULL=1
if [[ -f $root/$from/sums ]]; then export PANDORA_PANEL_PREV_SUMS="$(cat "$root/$from/sums")"; fi
sync -f "$root"
rc=0
bash "$ops/prod-upgrade.sh" apply "$plan" >"$dir/log" 2>&1 || rc=$?
unit=$(sed -nE 's/^deploy: 已起单元 (pandora-upgrade-[0-9]{8}T[0-9]{6}Z)（.*/\1/p' "$dir/log")
[[ $unit =~ ^pandora-upgrade-[0-9]{8}T[0-9]{6}Z$ ]] || exit 1
case $rc in
  0) emit ok ;;
  2|3|10) emit failed ;;
  *) reconcile "$dir/pending"; exit "$rc" ;;
esac
rm "$dir/pending"
