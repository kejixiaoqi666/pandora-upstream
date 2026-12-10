#!/usr/bin/env bash
# 在 orb 里备好连生产面板机的 SSH。可重复跑（已连得上就什么都不做）。
#   connect.sh        root：之后 `ssh prod '<命令>'`。只给升级、回滚与修复（deploy.sh 用它）
#   connect.sh ro     巡检只读账号 pandora-ro：之后 `ssh prod-ro '<命令>'`。日常巡检用它，不加载 root 的钥匙
#
# 输入都来自 Amp 项目的 secret / 环境变量，不进仓库、不打印。ro 用的几个（地址、端口、known_hosts、PROD_RO_*）
# 开发项目 xiaobai/pandora 与运维项目 xiaobai/pandora-ops 都有；root 的只在运维项目（prod-ops skill「在哪个项目里做」）：
#   PROD_SSH_HOST             面板机地址（必填）
#   PROD_SSH_PORT             SSH 端口（缺省 22）
#   PROD_SSH_USER             root 那一路的登录用户（缺省 root）
#   PROD_ROOT_SSH_KEY         root 的私钥全文（OpenSSH 格式；换行保留、被换成空格或字面的 \n 都认；也认整段 base64）
#   PROD_ROOT_SSH_KEY_FILE    或者给私钥文件的路径（0600），二选一
#   PROD_ROOT_SSH_PASSPHRASE  私钥的密语（没有就不设）
#   PROD_RO_SSH_KEY / PROD_RO_SSH_KEY_FILE / PROD_RO_SSH_PASSPHRASE   pandora-ro 的，格式同上
#   PROD_SSH_KNOWN_HOSTS      面板机的 known_hosts 行（可选；设了就严格核对主机公钥，没设首次连接时记下）
#
# 私钥只放进本机的 ssh-agent（套接字在 ~/.ssh/prod/agent.sock 与 agent-ro.sock，各放一把，0700 目录），不在磁盘上留
# 解密后的副本；从 secret 写出的临时文件加载完就删。
set -euo pipefail
die() { echo "connect: $*" >&2; exit 1; }
case "${1:-}" in
  '') alias=prod sock=agent.sock key_var=PROD_ROOT_SSH_KEY ;;
  ro) alias=prod-ro sock=agent-ro.sock key_var=PROD_RO_SSH_KEY ;;
  *) sed -n '2,4p' "$0" >&2; exit 64 ;;
esac
file_var="${key_var}_FILE" pass_var="${key_var%_KEY}_PASSPHRASE"

: "${PROD_SSH_HOST:?没有 PROD_SSH_HOST：只读凭据在开发项目 xiaobai/pandora 与运维项目 xiaobai/pandora-ops 里，别的项目（如 pandora-pr）没有；在这两个项目里就先 amp orb restart-processes（prod-ops skill「在哪个项目里做」）}"
dir="$HOME/.ssh/prod"
install -d -m 0700 "$HOME/.ssh" "$dir"
export SSH_AUTH_SOCK="$dir/$sock"

# 两个别名都写（没有秘密），各认各的 agent
host_block() {
  printf 'Host %s\n' "$1"
  printf '  HostName %s\n' "$PROD_SSH_HOST"
  printf '  Port %s\n' "${PROD_SSH_PORT:-22}"
  printf '  User %s\n' "$2"
  printf '  IdentityAgent %s/%s\n' "$dir" "$3"
  printf '  UserKnownHostsFile %s/known_hosts\n' "$dir"
  if [ -n "${PROD_SSH_KNOWN_HOSTS:-}" ]; then
    printf '  StrictHostKeyChecking yes\n'
  else
    printf '  StrictHostKeyChecking accept-new\n'
  fi
  printf '  BatchMode yes\n  ConnectTimeout 10\n  ServerAliveInterval 15\n  ServerAliveCountMax 4\n'
  printf '  ForwardAgent no\n  ForwardX11 no\n  ClearAllForwardings yes\n'
}
{
  host_block prod "${PROD_SSH_USER:-root}" agent.sock
  host_block prod-ro pandora-ro agent-ro.sock
} >"$dir/config"
chmod 0600 "$dir/config"
if [ -n "${PROD_SSH_KNOWN_HOSTS:-}" ]; then
  printf '%s\n' "$PROD_SSH_KNOWN_HOSTS" >"$dir/known_hosts"
  chmod 0600 "$dir/known_hosts"
fi
# 让 `ssh prod` 不用 -F 也认得：~/.ssh/config 里只加一行 Include
touch "$HOME/.ssh/config"
chmod 0600 "$HOME/.ssh/config"
grep -qxF "Include $dir/config" "$HOME/.ssh/config" \
  || { printf 'Include %s/config\n' "$dir"; cat "$HOME/.ssh/config"; } >"$HOME/.ssh/config.new"
[ ! -f "$HOME/.ssh/config.new" ] || mv -f "$HOME/.ssh/config.new" "$HOME/.ssh/config"

# ssh-agent：套接字在且答得上就复用
rc=0; ssh-add -l >/dev/null 2>&1 || rc=$?
if [ "$rc" = 2 ]; then
  rm -f -- "$SSH_AUTH_SOCK"
  ssh-agent -a "$SSH_AUTH_SOCK" >/dev/null </dev/null 2>&1 || die "起不来 ssh-agent"
  rc=1
fi
if [ "$rc" = 1 ]; then
  tmp="$(mktemp -d "$dir/.key.XXXXXX")"
  trap 'rm -rf -- "$tmp"' EXIT
  key="${!file_var:-}"
  if [ -z "$key" ]; then
    if [ -z "${!key_var:-}" ]; then
      [ "$alias" = prod ] && die "没有 $key_var：root 的钥匙只在运维项目 xiaobai/pandora-ops，升级、回滚交给那里的线程（prod-ops skill「在哪个项目里做」）；已在运维项目就设项目 secret $key_var 或 $file_var"
      die "设项目 secret $key_var（私钥全文）或 $file_var"
    fi
    secret="${!key_var}"
    key="$tmp/id"
    # PEM 头尾拆开拼：整行字面量会被 gitleaks 当成私钥
    kind='OPENSSH PRIVATE'
    head="-----BEGIN $kind KEY-----" tail="-----END $kind KEY-----"
    case "$secret" in
      *"$head"*)
        # 粘进 secret 时换行常被换成空格或字面的 \n：取头尾之间的正文，按任意空白重新断行
        body="${secret#*"$head"}"
        body="${body%"$tail"*}"
        {
          printf -- '%s\n' "$head"
          printf '%s' "${body//\\n/ }" | tr -s ' \t\r\n' '\n' | grep .
          printf -- '%s\n' "$tail"
        } >"$key" ;;
      *) printf '%s' "$secret" | base64 -d >"$key" 2>/dev/null || die "$key_var 既不是 PEM 也不是 base64" ;;
    esac
    chmod 0600 "$key"
  fi
  # 密语经 SSH_ASKPASS 脚本从环境变量读，不进参数表；密语不对时 ssh-add 会一直重问，所以限时
  printf '#!/bin/sh\nprintf "%%s\\n" "$CONNECT_PASSPHRASE"\n' >"$tmp/askpass"
  chmod 0700 "$tmp/askpass"
  CONNECT_PASSPHRASE="${!pass_var:-}" SSH_ASKPASS="$tmp/askpass" SSH_ASKPASS_REQUIRE=force DISPLAY=:0 \
    timeout 15 setsid -w ssh-add -q "$key" </dev/null >/dev/null 2>&1 \
    || die "私钥加载失败（密语不对或私钥格式不对）"
  rm -rf -- "$tmp"
  trap - EXIT
fi

ssh "$alias" true || die "连不上 $alias（地址、端口、防火墙，或服务器上 authorized_keys 没有这把公钥；prod-ro 的公钥由 deploy.sh ro-key 装）"
echo "connect: ok（ssh $alias 可用）"
