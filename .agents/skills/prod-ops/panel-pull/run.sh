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
read -r protocol repository from target sha arch sum issued mode id digest extra <<<"$message"
[[ -z $mode || ( $mode == web && $id =~ ^[a-f0-9]{64}$ && $digest =~ ^[a-f0-9]{64}$ ) ]]
[[ $repository == shiheishan/pandora && $target == "$v" && $from =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $arch == amd64 ]]
[[ $sha =~ ^[a-f0-9]{40}$ && $sum =~ ^[a-f0-9]{64}$ && $issued =~ ^[1-9][0-9]{9}$ && -z $extra ]]
fresh() { (( issued <= EPOCHSECONDS && EPOCHSECONDS < issued + 900 )); }
fresh || exit 0
for tag in "$claim" "$v"; do
  test "$(git rev-parse --verify "refs/tags/$tag^{commit}")" = "$sha"
done
# 发版流水线合并（2026-12-19）：签名认领就是交接记录，prod-start/ 之后不再推；还有的必须指向同一提交
if git rev-parse -q --verify "refs/tags/prod-start/$v" >/dev/null; then
  test "$(git rev-parse --verify "refs/tags/prod-start/$v^{commit}")" = "$sha"
fi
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
actual=$(sed -n 's/^FROM=//p' "$root/plans/$plan.env")
[[ $actual =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
installer=/opt/pandora/deploy/install-web.sh
previous=embedded
# 只有上次前端切换成功才允许逻辑生产版本和程序版本分离。
if [[ $actual != "$from" ]]; then
  read -r prior_oid prior_base prior_mode previous _ <"$root/proof-$from"
  [[ $prior_mode == web && $prior_base == "$actual" && $previous =~ ^[a-f0-9]{64}$ ]]
  [[ $prior_oid == "$(git rev-parse "refs/tags/prod-claim/$from-1")" ]]
  awk -F '\t' -v v="$from" '$1==v && $4=="ok" {found=1} END {exit !found}' "$root/events"
fi
for pin in KIND=panel "FROM=$actual" "VERSION=$v" "COMMIT=$sha" "SUMS=$sum" "ARCH=$arch"; do
  grep -Fxq "$pin" "$root/plans/$plan.env"
done
oid=$(git rev-parse "$ref")
proof() {
  printf '%s %s %s %s %s\n' "$oid" "$actual" "$1" "${id:--}" "$previous" >"$dir/proof"
  chmod 644 "$dir/proof"
  mv "$dir/proof" "$root/proof-$v"
}
healthy() {
  local port headers code current
  current=$(bash "$installer" status) || return 1
  [[ $current == "$1" ]] || return 1
  for port in 9000 9001; do
    code=$(curl -sS --max-time 4 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/readyz") || return 1
    [[ $code == 200 ]] || return 1
    headers=$(curl -sS --max-time 4 -o /dev/null -D - "http://127.0.0.1:$port/") || return 1
    awk -v id="$1" '{sub(/\r$/,"")} NR==1 && $2==200 {ok=1}
      tolower($1)=="x-pandora-web-delivery:" {d++; delivery=$2}
      tolower($1)=="x-pandora-web-version:" {n++; version=$2}
      END {exit !(ok && d==1 && delivery==1 && n==1 && "x"version=="x"id)}' <<<"$headers" || return 1
  done
}
state=$root/../pandora-upgrade
if [[ $mode == web && -f $installer ]] && grep -Fxq MODE=upgrade "$root/plans/$plan.env" &&
   base_sha=$(git rev-parse --verify "refs/tags/$actual^{commit}") &&
   build=$(/opt/pandora/bin/pandora version) && [[ $build == "pandora $actual"$'\n'"提交 $base_sha" ]] &&
   git merge-base --is-ancestor "refs/tags/$actual" "$sha" &&
   git diff --quiet --ignore-submodules=none --no-renames "refs/tags/$actual" "$sha" -- ':(exclude)panel/frontend/**' &&
   healthy "$previous"; then
  archive=pandora-web_${v}.tar.gz
  tmp=$(mktemp -d); trap 'rm -rf -- "$tmp"' EXIT
  gh release download "$v" -p "$archive" -D "$tmp"
  printf '%s  %s\n' "$digest" "$tmp/$archive" | sha256sum -c -
else
  mode=full
fi
# 一旦有可能起过单元就不再提交。崩溃时由原单元续做，未知结果留给 release-watch。
latest=$(git ls-remote --refs origin "refs/tags/prod-claim/$v-*" "refs/tags/prod/$v" "refs/tags/prod-failed/$v" "refs/tags/prod-guard/$v")
[[ $latest == "$oid"$'\t'"$ref" && -f $root/enabled ]]
fresh
if [[ $mode == web ]]; then
  exec 8>/run/pandora-upgrade.lock
  flock -n 8 || exit 0
  # 监控可能已在到期前开始采样，直到它持锁撤掉记录才算结束。
  # 留给整包升级按原协议接替监控；先释放锁，让 upgrade.sh 自己拿。
  if [[ -e $state/monitor.env ]]; then
    exec 8>&-
    mode=full
  fi
fi
if [[ $mode == web ]]; then
  [[ ! -e $state/freeze && ! -e $state/journal && ! -e $state/retired/$v-pull ]]
  if [[ -e $state/change-in-progress ]]; then
    until=$(sed -n 's/^until=//p' "$state/change-in-progress")
    [[ -n $until ]]
    expiry=$(date -d "$until" +%s)
    (( expiry <= EPOCHSECONDS ))
  fi
  release=/opt/pandora/release.env
  [[ $(sed -n 's/^PANDORA_RELEASE_VERSION=//p' "$release") == "$actual" ]]
  binary=$(sed -n 's/^PANDORA_BINARY_SHA256=//p' "$release")
  [[ $binary =~ ^[0-9a-f]{64}$ ]]
  pid=$(systemctl show -p MainPID --value pandora-serve.service)
  [[ $pid =~ ^[1-9][0-9]*$ ]]
  printf '%s  /proc/%s/exe\n' "$binary" "$pid" | sha256sum -c -
  [[ $(/opt/pandora/bin/pandora version) == "$build" ]]
  bash "$ops/deploy.sh" paused | grep -Fx DEPLOY_PAUSED=0
  healthy "$previous"
  fresh
  mkdir "$dir"
  proof web
  unit=pandora-upgrade-$(date -u +%Y%m%dT%H%M%SZ)
  echo "$v $from" >"$dir/pending"
  : >"$dir/log"
  sync -f "$root"
  if bash "$installer" install "$tmp/$archive" "$id" >"$dir/log" 2>&1 && healthy "$id"; then
    emit ok
  else
    bash "$installer" rollback "$previous" >>"$dir/log" 2>&1
    healthy "$previous"
    emit failed
  fi
  rm "$dir/pending"
  exit 0
fi
mkdir "$dir"
proof full
echo "$sum" >"$dir/sums"
echo "$v $from" >"$dir/pending"
: >"$dir/log"
export PANDORA_PANEL_PULL=1
if [[ -f $root/$actual/sums ]]; then export PANDORA_PANEL_PREV_SUMS="$(cat "$root/$actual/sums")"; fi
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
