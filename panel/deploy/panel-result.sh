#!/usr/bin/env bash
# 面板机定时签名。只签本机结果，不接受调用方提供的内容、版本或路径。
set -euo pipefail
root=/var/lib/pandora-panel-pull
results=/var/lib/pandora-upgrade/results
release=/opt/pandora/release.env
if [[ ${1:-} == read ]]; then
  cached=$(cat "$(dirname "$0")/result")
fi
# 取时间最新的一行，不取文件最后一行：run.sh 的 reconcile 会把断线前没记上的旧结局补记到末尾
# （12-19 生产：补记一条 12-13 的 refused 后签不出当前版本，收件每分钟失败）。时间相同取靠后的
row=$(awk -F '\t' '$5 + 0 >= max { max = $5 + 0; row = $0 } END { print row }' "$root/events")
IFS=$'\t' read -r v from unit stage at extra <<<"$row"
[[ $v =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $from =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
[[ $unit =~ ^pandora-upgrade-[0-9]{8}T[0-9]{6}Z$ && $at =~ ^[0-9]{10}$ && -z $extra ]]
current=$(sed -n 's/^PANDORA_RELEASE_VERSION=//p' "$release")
actual=$from mode=full previous=embedded expected_oid=''
installer=${release%/*}/deploy/install-web.sh
if [[ -e $root/proof-$v ]]; then
  read -r expected_oid actual mode id previous <"$root/proof-$v"
  [[ $expected_oid =~ ^[a-f0-9]{40}$ && $actual =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
  [[ $mode == full || ( $mode == web && $id =~ ^[a-f0-9]{64}$ ) ]]
  [[ $previous == embedded || $previous =~ ^[a-f0-9]{64}$ ]]
fi
if [[ $mode == web ]]; then
  [[ $current == "$actual" ]]
  case $stage in
    ok) status=ok; expected=$id ;;
    failed) status=rolled-back; expected=$previous ;;
    *) exit 1 ;;
  esac
  record="first_ready=$at"
else
  field() { sed -n "s/^$1=//p" <<<"$record"; }
  record=$(cat "$results/$unit")
  [[ $(field unit) == "$unit" && $(field action) =~ ^(install|upgrade)$ ]]
  [[ $(field from) == "$actual" && $(field to) == "$v" ]]
  status=$(field result)
  if [[ -e $results/$unit-monitor ]]; then
    [[ $stage == ok && $status == ok ]]
    # upgrade 的 fault_settle 从故障版回退；install_rollback 沿用安装时的起点。
    monitor_from=$actual
    if [[ $(field action) == upgrade ]]; then monitor_from=$v; fi
    record=$(cat "$results/$unit-monitor")
    [[ $(field unit) == "$unit-monitor" && $(field action) == monitor ]]
    [[ $(field from) == "$monitor_from" && $(field to) == "$v" ]]
    status=$(field result)
    stage=monitor
  fi
  case $stage:$status in
    ok:ok) [[ $current == "$v" ]]; expected=embedded ;;
    failed:rolled-back|monitor:rolled-back|failed:failed) [[ $current == "$actual" ]]; expected=$previous ;;
    *) echo '没有可自动确认的结局' >&2; exit 1 ;;
  esac
fi
if [[ $mode == web || -f $installer || $expected != embedded ]]; then
  live=$(bash "$installer" status)
  [[ $live == "$expected" ]]
fi
protocol=panel-result-v1
suffix=''
if [[ $stage == ok ]]; then
  ready=$(sed -n 's/^first_ready=//p' <<<"$record")
  if [[ $ready =~ ^[0-9]{10}$ ]]; then
    protocol=panel-result-v2
    suffix=" first_ready=$ready"
    if [[ $mode == web ]]; then suffix+=" actual=$actual"; fi
  fi
fi
if [[ ${1:-} == read ]]; then
  # 定时器停掉或尚未重签时，按当前实装、原单元及后台结局拒绝旧缓存。
  read -r proto _ old target _ cached_oid original phase outcome <<<"$cached"
  [[ -z $expected_oid || $cached_oid == "$expected_oid" ]]
  [[ $proto == "$protocol" && $old == "$from" && $target == "$v" && $original == "$unit" && $phase == "$stage" && $outcome == "$status$suffix" ]]
  printf '%s\n' "$cached"
  exit 0
fi
claim=refs/tags/prod-claim/$v-1
sha=$(git -C "$root/repo" rev-parse --verify "$claim^{commit}")
oid=$(git -C "$root/repo" rev-parse --verify "$claim")
[[ -z $expected_oid || $oid == "$expected_oid" ]]
if [[ $mode == web ]]; then
  subject=$(git -C "$root/repo" for-each-ref --format='%(contents:subject)' "$claim")
  [[ $subject == *" web $id "* ]]
fi
message="$protocol shiheishan/pandora $from $v $sha $oid $unit $stage $status$suffix"
sig=$(ssh-keygen -Y sign -q -n pandora-result -f "$root/result-key" <<<"$message")
printf '%s\n%s\n' "$message" "$sig"
