#!/usr/bin/env bash
# 在 orb 里备好连生产面板机的 SSH：之后 `ssh prod '<命令>'` 即可。可重复跑（已连得上就什么都不做）。
#
# 输入都来自运维项目 xiaobai/pandora-ops 的 secret / 环境变量，不进仓库、不打印：
#   PROD_SSH_HOST             面板机地址（必填）
#   PROD_SSH_PORT             SSH 端口（缺省 22）
#   PROD_SSH_USER             登录用户（缺省 root）
#   PROD_ROOT_SSH_KEY         私钥全文（OpenSSH 格式；换行保留、被换成空格或字面的 \n 都认；也认整段 base64）
#   PROD_ROOT_SSH_KEY_FILE    或者给私钥文件的路径（0600），二选一
#   PROD_ROOT_SSH_PASSPHRASE  私钥的密语（没有就不设）
#   PROD_SSH_KNOWN_HOSTS      面板机的 known_hosts 行（可选；设了就严格核对主机公钥，没设首次连接时记下）
#
# 私钥只放进本机的 ssh-agent（套接字在 ~/.ssh/prod/agent.sock，0700 目录），不在磁盘上留解密后的副本；
# 从 PROD_ROOT_SSH_KEY 写出的临时文件加载完就删。
set -euo pipefail
die() { echo "connect: $*" >&2; exit 1; }

: "${PROD_SSH_HOST:?没有 PROD_SSH_HOST：生产凭据只在运维项目 xiaobai/pandora-ops 里，到那个项目开线程做（prod-ops skill「在哪个项目里做」）；已在运维项目就先 amp orb restart-processes}"
dir="$HOME/.ssh/prod"
install -d -m 0700 "$HOME/.ssh" "$dir"
export SSH_AUTH_SOCK="$dir/agent.sock"

{
  printf 'Host prod\n'
  printf '  HostName %s\n' "$PROD_SSH_HOST"
  printf '  Port %s\n' "${PROD_SSH_PORT:-22}"
  printf '  User %s\n' "${PROD_SSH_USER:-root}"
  printf '  IdentityAgent %s\n' "$SSH_AUTH_SOCK"
  printf '  UserKnownHostsFile %s/known_hosts\n' "$dir"
  if [ -n "${PROD_SSH_KNOWN_HOSTS:-}" ]; then
    printf '  StrictHostKeyChecking yes\n'
  else
    printf '  StrictHostKeyChecking accept-new\n'
  fi
  printf '  BatchMode yes\n  ConnectTimeout 10\n  ServerAliveInterval 15\n  ServerAliveCountMax 4\n'
  printf '  ForwardAgent no\n  ForwardX11 no\n  ClearAllForwardings yes\n'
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
  key="${PROD_ROOT_SSH_KEY_FILE:-}"
  if [ -z "$key" ]; then
    : "${PROD_ROOT_SSH_KEY:?设项目 secret PROD_ROOT_SSH_KEY（私钥全文）或 PROD_ROOT_SSH_KEY_FILE}"
    key="$tmp/id"
    # PEM 头尾拆开拼：整行字面量会被 gitleaks 当成私钥
    kind='OPENSSH PRIVATE'
    head="-----BEGIN $kind KEY-----" tail="-----END $kind KEY-----"
    case "$PROD_ROOT_SSH_KEY" in
      *"$head"*)
        # 粘进 secret 时换行常被换成空格或字面的 \n：取头尾之间的正文，按任意空白重新断行
        body="${PROD_ROOT_SSH_KEY#*"$head"}"
        body="${body%"$tail"*}"
        {
          printf -- '%s\n' "$head"
          printf '%s' "${body//\\n/ }" | tr -s ' \t\r\n' '\n' | grep .
          printf -- '%s\n' "$tail"
        } >"$key" ;;
      *) printf '%s' "$PROD_ROOT_SSH_KEY" | base64 -d >"$key" 2>/dev/null || die "PROD_ROOT_SSH_KEY 既不是 PEM 也不是 base64" ;;
    esac
    chmod 0600 "$key"
  fi
  # 密语经 SSH_ASKPASS 脚本从环境变量读，不进参数表；密语不对时 ssh-add 会一直重问，所以限时
  printf '#!/bin/sh\nprintf "%%s\\n" "$PROD_ROOT_SSH_PASSPHRASE"\n' >"$tmp/askpass"
  chmod 0700 "$tmp/askpass"
  SSH_ASKPASS="$tmp/askpass" SSH_ASKPASS_REQUIRE=force DISPLAY=:0 \
    timeout 15 setsid -w ssh-add -q "$key" </dev/null >/dev/null 2>&1 \
    || die "私钥加载失败（密语不对或私钥格式不对）"
  rm -rf -- "$tmp"
  trap - EXIT
fi

ssh prod true || die "连不上 prod（地址、端口、防火墙，或服务器上 authorized_keys 没有这把公钥）"
echo "connect: ok（ssh prod 可用）"
