#!/usr/bin/env bash
# 面板机定时签名。只签本机结果，不接受调用方提供的内容、版本或路径。
set -euo pipefail
root=/var/lib/pandora-panel-pull
results=/var/lib/pandora-upgrade/results
release=/opt/pandora/release.env
if [[ ${1:-} == read ]]; then
  cached=$(cat "$(dirname "$0")/result")
fi
row=$(tail -1 "$root/events")
IFS=$'\t' read -r v from unit stage at extra <<<"$row"
[[ $v =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $from =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
[[ $unit =~ ^pandora-upgrade-[0-9]{8}T[0-9]{6}Z$ && $at =~ ^[0-9]{10}$ && -z $extra ]]
current=$(sed -n 's/^PANDORA_RELEASE_VERSION=//p' "$release")
field() { sed -n "s/^$1=//p" <<<"$record"; }
record=$(cat "$results/$unit")
[[ $(field unit) == "$unit" && $(field action) =~ ^(install|upgrade)$ ]]
[[ $(field from) == "$from" && $(field to) == "$v" ]]
status=$(field result)
if [[ -e $results/$unit-monitor ]]; then
  [[ $stage == ok && $status == ok ]]
  # upgrade 的 fault_settle 从故障版回退；install_rollback 沿用安装时的起点。
  monitor_from=$from
  if [[ $(field action) == upgrade ]]; then monitor_from=$v; fi
  record=$(cat "$results/$unit-monitor")
  [[ $(field unit) == "$unit-monitor" && $(field action) == monitor ]]
  [[ $(field from) == "$monitor_from" && $(field to) == "$v" ]]
  status=$(field result)
  stage=monitor
fi
case $stage:$status in
  ok:ok) [[ $current == "$v" ]] ;;
  failed:rolled-back|monitor:rolled-back|failed:failed) [[ $current == "$from" ]] ;;
  *) echo '没有可自动确认的结局' >&2; exit 1 ;;
esac
protocol=panel-result-v1
suffix=''
if [[ $stage == ok ]]; then
  ready=$(field first_ready)
  if [[ $ready =~ ^[0-9]{10}$ ]]; then
    protocol=panel-result-v2
    suffix=" first_ready=$ready"
  fi
fi
if [[ ${1:-} == read ]]; then
  # 定时器停掉或尚未重签时，按当前实装、原单元及后台结局拒绝旧缓存。
  read -r proto _ old target _ _ original phase outcome <<<"$cached"
  [[ $proto == "$protocol" && $old == "$from" && $target == "$v" && $original == "$unit" && $phase == "$stage" && $outcome == "$status$suffix" ]]
  printf '%s\n' "$cached"
  exit 0
fi
claim=refs/tags/prod-claim/$v-1
sha=$(git -C "$root/repo" rev-parse --verify "$claim^{commit}")
oid=$(git -C "$root/repo" rev-parse --verify "$claim")
message="$protocol shiheishan/pandora $from $v $sha $oid $unit $stage $status$suffix"
sig=$(ssh-keygen -Y sign -q -n pandora-result -f "$root/result-key" <<<"$message")
printf '%s\n%s\n' "$message" "$sig"
