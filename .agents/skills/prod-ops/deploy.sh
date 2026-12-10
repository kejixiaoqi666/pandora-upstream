#!/usr/bin/env bash
# 在 orb 里对生产面板机跑 panel/deploy/upgrade.sh：把本仓库里的 upgrade.sh 与 get.sh 传到面板机的
# /var/lib/pandora-upgrade/tool/（root 0700），经 systemd-run 起成一个临时单元（SSH 断了也会跑完），
# 再跟着它的日志直到结束，退出码与 upgrade.sh 相同（0 成功；2 出事、已自动回滚；3 守护期里不健康而回滚要退迁移，或自动回滚
# 退不动迁移、服务已重新起来，交运维；4 忙：别的变更（节点的一波）还在进行或另一个升级在跑，什么都没动，20 分钟后再试；
# 其余为失败）。upgrade 与 install 都跑完 3 分钟观察窗口与 27 分钟守护期才结束，约 30 多分钟。
#
#   deploy.sh upgrade <vX.Y.Z>          升级到 GitHub Release 的这个版本
#   deploy.sh rollback [快照名]          回到快照（要退迁移时另加环境变量 PANDORA_UPGRADE_CONFIRM_DOWN=1，先问用户）
#   deploy.sh install <vX.Y.Z>          用这一版发布包的 install.sh 装它：改了单元、nginx、geoip 的新版（出事自动装回上一版），
#                                       以及用 install.sh 升上来之后回到上一版（要退迁移时另加 PANDORA_UPGRADE_CONFIRM_DOWN=1，先问用户）
#   deploy.sh status                    当前程序、迁移版本、安装记录、快照（能不能 rollback）与历史
#   deploy.sh ro-key                    把运维项目 secret PROD_RO_SSH_KEY 的公钥装成巡检只读账号 pandora-ro 唯一的 authorized_keys
#                                       （带 restrict：不给端口转发、agent 转发、pty）。换钥后重跑；账号由 install.sh 建，先装带它的版本
#
# 先跑 connect.sh。传给 upgrade.sh 的环境变量只认 PANDORA_UPGRADE_*、PANDORA_MIGRATIONS_VERIFIED（库里有没有账的迁移时的
# 确认，只在按 RUNBOOK 第 23 章核对完、用户同意后设；见 upgrade.sh 头注释）与 PANDORA_SKIP_NGINX（install 用：这台的 80/443
# 归别的反向代理时设 1，install.sh 就不装 nginx 包、不碰 nginx 配置与证书；要它装 nginx 设 0。带过一次 install.sh 就记进面板机的
# /etc/pandora/deploy.env，以后不用再带；主机上没有 nginx、两处都没定时 upgrade.sh install 拒绝。见 RUNBOOK 第 21 章）。
# install 跑的是发布包里的 install.sh：它要 PANDORA_ASSUME_YES=1（upgrade.sh 给），用的是面板机上已有的配置。
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd -P)"
repo="$(cd "$here/../../.." && pwd -P)"
export SSH_AUTH_SOCK="${SSH_AUTH_SOCK_PROD:-$HOME/.ssh/prod/agent.sock}"
case "${1:-}" in upgrade | rollback | install | status | ro-key) ;; *) sed -n '2,18p' "$0" >&2; exit 64 ;; esac

if [ "$1" = ro-key ]; then
  # 公钥从 secret 的私钥推出来：先清空 prod-ro 的 agent（不然 connect.sh 复用里面的旧钥匙，换钥时会把旧公钥再装一遍），
  # connect.sh ro 从当前 secret 重新载入（钥匙还没装时它最后一步连不上，忽略），再 ssh-add -L 取；载不进就停，不碰面板机
  SSH_AUTH_SOCK="$HOME/.ssh/prod/agent-ro.sock" ssh-add -D >/dev/null 2>&1 || true
  bash "$here/connect.sh" ro >/dev/null 2>&1 || true
  pub="$(SSH_AUTH_SOCK="$HOME/.ssh/prod/agent-ro.sock" ssh-add -L 2>/dev/null || true)"
  [[ "$pub" =~ ^ssh-ed25519\ [A-Za-z0-9+/=]+(\ [^[:cntrl:]]*)?$ ]] || { echo "deploy: 从 PROD_RO_SSH_KEY 取不出一把 ed25519 公钥（先设 secret 并 amp orb restart-processes）" >&2; exit 1; }
  # 整份替换（只认这一把）；文件与上级目录归 root，pandora-ro 自己改不了
  printf 'restrict %s\n' "$pub" | ssh prod 'set -eu
    getent passwd pandora-ro >/dev/null || { echo "deploy: 面板机上没有 pandora-ro：先用 deploy.sh install 装带巡检只读账号的版本" >&2; exit 1; }
    f=/var/lib/pandora-ro/.ssh/authorized_keys
    [ "$(stat -c %U "${f%/*}")" = root ] || { echo "deploy: ${f%/*} 不归 root，停下" >&2; exit 1; }
    t="$(mktemp "$f.XXXXXX")"; cat >"$t"; chown root:root "$t"; chmod 0644 "$t"; mv -f -- "$t" "$f"'
  bash "$here/connect.sh" ro
  exit 0
fi

tool=/var/lib/pandora-upgrade/tool
ssh prod "install -d -m 0700 /var/lib/pandora-upgrade $tool"
scp -q "$repo/panel/deploy/upgrade.sh" "$repo/panel/deploy/get.sh" "prod:$tool/"
ssh prod "chmod 0700 $tool/upgrade.sh $tool/get.sh"

if [ "$1" = status ]; then
  ssh prod "bash $tool/upgrade.sh status"
  exit 0
fi

envs=()
while IFS='=' read -r k _; do
  case "$k" in PANDORA_UPGRADE_* | PANDORA_MIGRATIONS_VERIFIED | PANDORA_SKIP_NGINX)
    [[ "${!k}" =~ ^[A-Za-z0-9._/-]*$ ]] || { echo "deploy: $k 的值不合规" >&2; exit 64; }
    envs+=("-E" "$k=${!k}") ;;
  esac
done < <(env)
# 变更标记里写本线程（AMP_CURRENT_THREAD_ID），值班与别的线程看得到是谁在升级
if [[ "${AMP_CURRENT_THREAD_ID:-}" =~ ^T-[A-Za-z0-9-]+$ ]]; then envs+=("-E" "PANDORA_CHANGE_THREAD=$AMP_CURRENT_THREAD_ID"); fi
unit="pandora-upgrade-$(date -u +%Y%m%dT%H%M%SZ)"
args=("$@")
# 参数只可能是版本号或快照名：两者都只含字母、数字、点、横线、下划线
for a in "${args[@]}"; do [[ "$a" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "deploy: 参数不合规：$a" >&2; exit 64; }; done
ssh prod "systemd-run --unit=$unit --collect --quiet -p TimeoutStartSec=2h --property=Type=exec ${envs[*]:-} bash $tool/upgrade.sh ${args[*]}"
echo "deploy: 已起单元 $unit（面板机上 journalctl -u $unit 看完整输出）"

# 跟日志到单元结束
ssh prod "journalctl -u $unit -f -o cat --no-pager & jp=\$!; while systemctl is-active --quiet $unit; do sleep 3; done; sleep 2; kill \$jp 2>/dev/null; wait \$jp 2>/dev/null; true"
code="$(ssh prod "journalctl -u $unit -o cat --no-pager | sed -n 's/.*status=\([0-9]*\).*/\1/p' | tail -n 1")"
# upgrade.sh 每次结束都写一行「结论：成功|已自动回滚|交运维|忙|失败」
result="$(ssh prod "journalctl -u $unit --no-pager -o cat | grep -o '结论：.*' | tail -n 1")"
echo "deploy: ${result:-（日志里没有结论行，去面板机看 journalctl -u $unit）}"
case "$result" in
  结论：成功) exit 0 ;;
  结论：已自动回滚) exit 2 ;;
  结论：交运维) exit 3 ;;
  结论：忙) exit 4 ;;
  *) exit "${code:-1}" ;;
esac
