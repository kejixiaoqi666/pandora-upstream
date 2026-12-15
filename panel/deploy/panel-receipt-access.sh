#!/usr/bin/env bash
# 只由运维在批准后运行。install 从标准输入读专用公钥；revoke 撤销读取，保留签名身份。
set -euo pipefail
umask 077
account=pandora-receipt
home=/var/lib/pandora-receipt
root=/var/lib/pandora-panel-pull
unit=/etc/systemd/system/pandora-receipt
[[ $EUID == 0 ]]
case ${1:-} in
  publish)
    tmp=$(mktemp "$home/.result.XXXXXX")
    trap 'rm -f "$tmp"' EXIT
    rm -f "$home/result"
    "$home/sign" >"$tmp"
    chgrp "$account" "$tmp"
    chmod 0640 "$tmp"
    mv -T "$tmp" "$home/result"
    exit 0 ;;
  install)
    read -r kind key _
    [[ $kind == ssh-ed25519 && $key =~ ^[A-Za-z0-9+/]{68}$ ]]
    ssh-keygen -lf - <<<"$kind $key" >/dev/null
    [[ -d $root/repo && -s $root/events ]]
    here=$(cd "$(dirname "$0")" && pwd)
    [[ -s $here/panel-result.sh ]]
    if ! id "$account" >/dev/null 2>&1; then
      [[ ! -e $home && ! -L $home ]]
      useradd --system --user-group --home-dir "$home" --no-create-home --shell /bin/sh --password '*' "$account"
    fi ;;
  revoke) ;;
  *) exit 64 ;;
esac
[[ $(id -Gn "$account") == "$account" && $(id -u "$account") != 0 ]]
[[ $(getent passwd "$account" | cut -d: -f6-) == "$home:/bin/sh" ]]
[[ $(getent shadow "$account" | cut -d: -f2) == '*' ]]
if [[ -e $home || -L $home ]]; then
  [[ ! -L $home && $(stat -c %u:%a "$home") == 0:755 && -f $home/managed ]]
fi
auth=$home/.ssh/authorized_keys
if [[ $1 == revoke ]]; then
  rm -f "$auth"
  systemctl disable --now pandora-receipt.timer
  systemctl stop pandora-receipt.service
  rm -f "$home/result"
  exit 0
fi
install -d -m 0755 "$home" "$home/.ssh"
touch "$home/managed"
if [[ ! -e $root/result-key ]]; then
  ssh-keygen -q -t ed25519 -N '' -C receipt -f "$root/result-key"
fi
install -m 0700 "$here/panel-result.sh" "$home/sign"
install -m 0700 "$0" "$home/manage"
printf '%s\n' '[Service]' Type=oneshot "ExecStart=$home/manage publish" NoNewPrivileges=yes PrivateNetwork=yes >"$unit.service"
printf '%s\n' '[Timer]' OnActiveSec=15s OnUnitActiveSec=60s '[Install]' WantedBy=timers.target >"$unit.timer"
chmod 0644 "$unit.service" "$unit.timer"
systemctl daemon-reload
systemctl start pandora-receipt.service
systemctl enable --now pandora-receipt.timer
printf 'restrict,command="/usr/bin/cat %s/result" %s %s\n' "$home" "$kind" "$key" >"$auth.new"
chmod 0644 "$auth.new"
mv -T "$auth.new" "$auth"
