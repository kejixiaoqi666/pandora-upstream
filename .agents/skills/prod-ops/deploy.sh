#!/usr/bin/env bash
# 在 orb 里对生产面板机跑 panel/deploy/upgrade.sh：把本仓库里的 upgrade.sh 与 get.sh 传到面板机的
# /var/lib/pandora-upgrade/tool/（root 0700），经 systemd-run 起成一个临时单元（SSH 断了也会跑完），
# 再跟着它的日志，退出码与 upgrade.sh 相同（0 成功；2 出事、已自动回滚；3 守护期里不健康而回滚要退迁移，或自动回滚
# 退不动迁移、服务已重新起来，交运维；4 忙：别的变更（节点的一波）还在进行或另一个升级在跑，什么都没动，20 分钟后再试；
# 其余为失败），只多一个 5：观察窗口过了、守护期开始了（用户 2026-12-10 定，仿 Amp「不干等」）。守护期（缺省 25 分钟）由
# 面板机上的单元自己盯、出事自己回滚，不用等它：upgrade 与 install 跑完就绪与 5 分钟观察窗口（约 7 分钟）就以 5 返回，
# 之后用 wait 取最终结论。守护期设成 0（PANDORA_UPGRADE_GUARD_SECONDS=0）时跟到结束，不出现 5。
# 还有 8：带了 PANDORA_UPGRADE_EXPECT_FROM / PANDORA_UPGRADE_EXPECT_SUMS（prod-upgrade.sh apply 锁定的计划）而面板机上持锁核对时
# 对不上（生产版本或发布包变了），什么都没动（upgrade.sh 的 expect_plan）。
# 再多一个 6：夜里不升（用户 2026-12-11 定）。upgrade、install 起单元之前先问 release skill 的 `release.sh night <生产版本> <版本>`：
# 北京时间 22:00 到 08:00 只 upgrade 回滚只换程序的版本（没有新迁移、或回滚兼容检查验证过生产那一版），带不在事务里
# 的迁移、回滚要退迁移的退出码 6、什么都没动，留到 08:00 以后；install 只许回到比生产旧的版本（回滚），新版本一律 6。用户当场同意的带
# PANDORA_UPGRADE_NIGHT_OK=1 放行（prod-guard 插件要人当场点放行）。
#
#   deploy.sh upgrade <vX.Y.Z>          升级到 GitHub Release 的这个版本
#   deploy.sh wait <单元名>              跟着退出码 5 时打出的那个单元到结束，按它的结论退出（0、2、3、4、其余）。不给单元名
#                                       取最近一次 pandora-upgrade-*（只给人工查看：之后可能又有别的升级、回滚，续接一定给单元名）
#   deploy.sh rollback [快照名]          回到快照（要退迁移时另加环境变量 PANDORA_UPGRADE_CONFIRM_DOWN=1，先问用户）
#   deploy.sh install <vX.Y.Z>          用这一版发布包的 install.sh 装它：改了单元、nginx、geoip 的新版（出事自动装回上一版），
#                                       以及用 install.sh 升上来之后回到上一版（要退迁移时另加 PANDORA_UPGRADE_CONFIRM_DOWN=1，先问用户）
#   deploy.sh status                    当前程序、迁移版本、安装记录、快照（能不能 rollback）与历史
#   deploy.sh ro-key                    把运维项目 secret PROD_RO_SSH_KEY 的公钥装成巡检只读账号 pandora-ro 唯一的 authorized_keys
#                                       （带 restrict：不给端口转发、agent 转发、pty）。换钥后重跑；账号由 install.sh 建，先装带它的版本
#
# 本检出比面板机上已有的 upgrade.sh、get.sh 旧时拒绝、什么都不传（退出码 1，先更新检出，见 push-tool.sh）。
# 先跑 connect.sh。传给 upgrade.sh 的环境变量只认 PANDORA_UPGRADE_*、PANDORA_MIGRATIONS_VERIFIED（库里有没有账的迁移时的
# 确认，只在按 RUNBOOK 第 23 章核对完、用户同意后设；见 upgrade.sh 头注释）与 PANDORA_SKIP_NGINX（install 用：这台的 80/443
# 归别的反向代理时设 1，install.sh 就不装 nginx 包、不碰 nginx 配置与证书；要它装 nginx 设 0。带过一次 install.sh 就记进面板机的
# /etc/pandora/deploy.env，以后不用再带；主机上没有 nginx、两处都没定时 upgrade.sh install 拒绝。见 RUNBOOK 第 21 章）。
# install 跑的是发布包里的 install.sh：它要 PANDORA_ASSUME_YES=1（upgrade.sh 给），用的是面板机上已有的配置。
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd -P)"
repo="$(cd "$here/../../.." && pwd -P)"
export SSH_AUTH_SOCK="${SSH_AUTH_SOCK_PROD:-$HOME/.ssh/prod/agent.sock}"
case "${1:-}" in upgrade | rollback | install | status | ro-key | wait) ;; *) sed -n '2,17p' "$0" >&2; exit 64 ;; esac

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

# 跟着单元 $1 的日志。$2 是 upgrade 或 install 时，日志里出现守护期开始的那一行（upgrade.sh 的 guard_period）、单元还在跑
# 就以 5 返回：守护期由单元自己盯、自己回滚，不在这里干等；别的情况跟到单元结束，按日志最后的「结论：」退出
follow() {
  local unit="$1" mode="${2:-}" rc=0 code result
  # 远端：后台跟日志，前台每 3 秒看单元还在不在跑、守护期开始没有（只在 upgrade、install 时看）
  ssh prod "journalctl -u $unit -f -o cat --no-pager & jp=\$!; rc=0
    while systemctl is-active --quiet $unit; do
      if [ '$mode' = upgrade ] || [ '$mode' = install ]; then
        journalctl -u $unit -o cat --no-pager | grep -q '守护期：再按观察窗口的口径盯' && { rc=10; break; }
      fi
      sleep 3
    done; sleep 2; kill \$jp 2>/dev/null; wait \$jp 2>/dev/null; exit \$rc" || rc=$?
  if [ "$rc" = 10 ]; then
    echo "deploy: 观察窗口过了，守护期开始：由面板机上的单元 $unit 自己盯，出事自己回滚。取最终结论：deploy.sh wait $unit"
    exit 5
  fi
  [ "$rc" = 0 ] || { echo "deploy: 跟日志的 ssh 断了（退出码 $rc）：单元照跑，用 deploy.sh wait $unit 接着跟" >&2; exit 1; }
  code="$(ssh prod "journalctl -u $unit -o cat --no-pager | sed -n 's/.*status=\([0-9]*\).*/\1/p' | tail -n 1")"
  # upgrade.sh 每次结束都写一行「结论：成功|已自动回滚|交运维|忙|失败」
  result="$(ssh prod "journalctl -u $unit --no-pager -o cat | grep -o '结论：.*' | tail -n 1")"
  echo "deploy: ${result:-（日志里没有结论行，去面板机看 journalctl -u $unit）}"
  case "$result" in
    结论：成功) exit 0 ;;
    结论：已自动回滚) exit 2 ;;
    结论：交运维) exit 3 ;;
    结论：忙) exit 4 ;;
    结论：计划变了) exit 8 ;;
    *) exit "${code:-1}" ;;
  esac
}

if [ "$1" = wait ]; then
  unit="${2:-}"
  if [ -z "$unit" ]; then
    # 单元名带起的时间（pandora-upgrade-<UTC 时间>），按名字排最后的就是最近一次
    unit="$(ssh prod "journalctl -F _SYSTEMD_UNIT" | sed -n 's/^\(pandora-upgrade-[0-9]\{8\}T[0-9]\{6\}Z\)\.service$/\1/p' | sort | tail -n 1)"
    [ -n "$unit" ] || { echo "deploy: 面板机上找不到 pandora-upgrade-* 单元的日志" >&2; exit 1; }
  fi
  [[ "$unit" =~ ^pandora-upgrade-[0-9]{8}T[0-9]{6}Z$ ]] || { echo "deploy: 单元名不合规：$unit" >&2; exit 64; }
  echo "deploy: 跟着 $unit 到结束"
  follow "$unit" wait
fi

tool=/var/lib/pandora-upgrade/tool
# 本检出比面板机上的旧时拒绝（push-tool.sh 头注释）：旧 upgrade.sh 会漏掉新版的步骤
# shellcheck source=push-tool.sh
. "$here/push-tool.sh"
push_tool "$repo/panel/deploy/upgrade.sh" "$repo/panel/deploy/get.sh" || exit 1

if [ "$1" = status ]; then
  ssh prod "bash $tool/upgrade.sh status"
  exit 0
fi

# 夜里能不能升：先不问生产版本（白天、用户当场同意时直接放行，不多连一次）；不放行再取生产版本重问。
# install 夜里只许回到比生产旧的版本（回滚）：install 失败的回滚要退迁移，不能套用 upgrade「只换程序回滚」的结论
if [ "$1" = upgrade ] || [ "$1" = install ]; then
  [[ "${2:-}" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "deploy: 版本号不合规：${2:-}" >&2; exit 64; }
  night() { bash "$repo/.agents/skills/release/release.sh" night "$1" "$2"; }
  nrc=0; night '' "$2" >/dev/null 2>&1 || nrc=$?
  if [ "$nrc" != 0 ]; then
    cur="$(ssh prod "bash $tool/upgrade.sh status" 2>/dev/null | sed -n 's/^程序：\(v[^(]*\)(.*/\1/p' | head -n 1)" || cur=""
    if [ "$1" = install ]; then
      if [ -n "$cur" ] && [ "$cur" != "$2" ] && [ "$(printf '%s\n%s\n' "$cur" "$2" | sort -V | head -n 1)" = "$2" ]; then
        echo "deploy: install $2 比生产的 $cur 旧，是回滚，夜里照做"
      else
        echo "deploy: 夜里不 install 新版本 $2（生产 ${cur:-读不出}；install 出事要退迁移），留到北京时间 08:00 以后；什么都没动" >&2; exit 6
      fi
    else
      nrc=0; night "$cur" "$2" || nrc=$?
      [ "$nrc" != 5 ] || { echo "deploy: 夜里不升 $2（见上一行），留到北京时间 08:00 以后；什么都没动" >&2; exit 6; }
      [ "$nrc" = 0 ] || { echo "deploy: 判不了夜里能不能升 $2（release.sh night 退出码 $nrc），什么都没动" >&2; exit 1; }
    fi
  fi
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
follow "$unit" "$1"
