#!/usr/bin/env bash
# 每台机器有独立安装目录、运行目录和助手工作区。只替代 systemd，仍由真实助手验签、安装、交接。
set -euo pipefail
[[ $(id -u) == 0 && $PWD == /mnt/node-* && $(findmnt -n -o FSTYPE /mnt) == tmpfs ]]
mount --make-rprivate /
mount -t tmpfs tmpfs /run
mount --bind "$PWD/bin" /usr/local/bin
mount --bind "$PWD/lib" /var/lib
mount --bind "$PWD/units" /etc/systemd/system
export PATH=/usr/local/bin:/usr/bin:/bin NOTIFY_SOCKET="$PWD/notify"
native=/usr/local/bin/pandora-native
"$native" enroll --panel "$1" --ca-sha256 "$2" --token-stdin --identity-dir "$PWD/identity"
"$native" -c "$PWD/config.json" &
while :; do
  if [[ -f lib/pandora-native/upgrade/request && ! -e delay-install ]]; then
    "$native" upgrade-apply
    sha256sum "$native" >>applied
  fi
  sleep .1
done
