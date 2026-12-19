#!/usr/bin/env bash
# 在 orb 里对生产面板机跑 panel/deploy/upgrade.sh：把本仓库里的 upgrade.sh 与 get.sh 传到面板机的
# /var/lib/pandora-upgrade/tool/（root 0700），经 systemd-run 起成一个临时单元（SSH 断了也会跑完），
# 再跟着它的日志，退出码与 upgrade.sh 相同（0 已就绪；2 出事、已自动回滚；3 需要运维处理，如自动回滚
# 退不动迁移、服务已重新起来，交运维；4 忙：别的变更（节点的一波）还在进行或另一个升级在跑，什么都没动，一分钟后再试；
# 10「暂停」、11「冻结中」只出现在 2026-12-19 之前的单元留下的结果里，第三段删；
# 其余为失败）。
# 还有 8：带了 PANDORA_UPGRADE_EXPECT_FROM / PANDORA_UPGRADE_EXPECT_SUMS（prod-upgrade.sh apply 锁定的计划）而面板机上持锁核对时
# 对不上（生产版本或发布包变了），什么都没动（upgrade.sh 的 expect_plan）。
# 不分白天夜里（xiaobai 2026-12-18 定，取代 12-11 的夜里退出码 6）：upgrade、install 随时照做。
#
#   deploy.sh upgrade <vX.Y.Z>          升级到 GitHub Release 的这个版本
#   deploy.sh wait <单元名>              续接断线或旧版退出码 5 留下的单元，按最终结论退出。不给单元名
#                                       取最近一次 pandora-upgrade-*（只给人工查看：之后可能又有别的升级、回滚，续接一定给单元名）
#   deploy.sh rollback <快照名>          回到快照（要退迁移时另加环境变量 PANDORA_UPGRADE_CONFIRM_DOWN=1，先问用户）。必须给快照名与
#                                       PANDORA_UPGRADE_EXPECT_FROM=<故障版本>：面板机持锁后再核，生产已换版、快照不是升到它时拍的就退 8
#   deploy.sh install <vX.Y.Z>          用这一版发布包的 install.sh 装它：改了单元、nginx、geoip 的新版（出事自动装回上一版），
#                                       以及用 install.sh 升上来之后回到上一版（要退迁移时另加 PANDORA_UPGRADE_CONFIRM_DOWN=1，先问用户）
#   deploy.sh status                    当前程序、迁移版本、安装记录、快照（能不能 rollback）与历史
#   deploy.sh paused                    只读，只留给面板机上还没重装的 panel-pull/run.sh：打 RELEASE_PAUSED=0|1、DEPLOY_PAUSED=0|1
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
case "${1:-}" in upgrade | rollback | install | status | ro-key | wait | paused) ;; *) sed -n '2,29p' "$0" >&2; exit 64 ;; esac

# 发版暂停与停止部署已撤（发版流水线合并，2026-12-19，xiaobai 授权）：upgrade、install 不再看 dev 上的 .github/auto-release.env。
# paused 子命令只留给面板机上还没重装的 panel-pull/run.sh（它在前端热切换前调一次），run.sh 重装后第三段删。
# PANDORA_DEPLOY_PAUSE_ENV 只给测试，指一份本地文件代替
pause_flags() {
  local f
  if [ -n "${PANDORA_DEPLOY_PAUSE_ENV:-}" ]; then f="$(cat -- "$PANDORA_DEPLOY_PAUSE_ENV")" || return 4
  else
    # 写明 refspec：单分支检出里 fetch origin dev 不一定更新 origin/dev
    timeout 60 git -C "$repo" fetch -q origin +refs/heads/dev:refs/remotes/origin/dev 2>/dev/null || return 4
    f="$(git -C "$repo" show origin/dev:.github/auto-release.env 2>/dev/null)" || return 4
  fi
  printf 'RELEASE_PAUSED=%s\nDEPLOY_PAUSED=%s\n' "$(grep -qx 'RELEASE_PAUSED=1' <<<"$f" && echo 1 || echo 0)" \
    "$(grep -qx 'DEPLOY_PAUSED=1' <<<"$f" && echo 1 || echo 0)"
}
if [ "$1" = paused ]; then
  pause_flags || { echo "deploy: 取不到 origin/dev 的 .github/auto-release.env，判不了暂停" >&2; exit 4; }
  exit 0
fi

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

# 新旧单元都跟到结束，日志只给人看。
follow() {
  local unit="$1" rc=0 result
  ssh prod "journalctl -u $unit -f -o cat --no-pager & jp=\$!
    while systemctl is-active --quiet $unit; do sleep 3; done
    kill \$jp 2>/dev/null; wait \$jp 2>/dev/null; exit 0" || rc=$?
  [ "$rc" = 0 ] || { echo "deploy: 跟日志的 ssh 断了（退出码 $rc）：单元照跑，用 deploy.sh wait $unit 接着跟" >&2; exit 1; }
  # 结论只认面板机上的结果记录 /var/lib/pandora-upgrade/result（upgrade.sh 每次结束写，unit 对得上才算）；读不到明确结论一律失败
  local res unit_got
  res="$(ssh prod "cat /var/lib/pandora-upgrade/results/$unit 2>/dev/null || cat /var/lib/pandora-upgrade/result 2>/dev/null" || true)"
  unit_got="$(sed -n 's/^unit=//p' <<<"$res")"
  result="$(sed -n 's/^result=//p' <<<"$res")"
  [ "$unit_got" = "$unit" ] || result=""
  echo "deploy: 结果 ${result:-（没有这个单元的结果记录，去面板机看 journalctl -u $unit）} $(sed -n 's/^reason=//p' <<<"$res")"
  case "$result" in
    ok) exit 0 ;;
    rolled-back) exit 2 ;;
    operator) exit 3 ;;
    busy) exit 4 ;;
    plan-changed) exit 8 ;;
    paused) exit 10 ;;
    frozen) exit 11 ;;
    *) exit 1 ;;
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
  follow "$unit"
fi

# 传上面板机的 upgrade.sh、get.sh、node-round.sh 不能比要装的版本旧（12-12：运维检出落后于 dev，v2026.12.1797062349 的升级
# 跑的 upgrade.sh 不含已发布的修复）：upgrade、install 时本检出不含这个版本的标签提交，就在 /tmp 的一次性 worktree 里切到标签、
# 用那里的 deploy.sh 重跑（那里 HEAD 就是标签，不会再切），在传任何脚本之前。标签每次现从 origin 取到单独的 ref，以它为准
# （不信本地留着的同名标签）；取不到、或本地同名标签指向别的提交就拒绝
if [ "$1" = upgrade ] || [ "$1" = install ]; then
  [[ "${2:-}" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "deploy: 版本号不合规：${2:-}" >&2; exit 64; }
  tref="refs/pandora-deploy/$2"
  timeout 60 git -C "$repo" fetch -q --no-tags origin "+refs/tags/$2:$tref" 2>/dev/null \
    && tagc="$(git -C "$repo" rev-parse -q --verify "$tref^{commit}")" \
    || { echo "deploy: 从 origin 取不到标签 $2，判不了升级脚本新不新，什么都没动" >&2; exit 1; }
  ltag="$(git -C "$repo" rev-parse -q --verify "refs/tags/$2^{commit}" 2>/dev/null || true)"
  [ -z "$ltag" ] || [ "$ltag" = "$tagc" ] \
    || { echo "deploy: 本地标签 $2（${ltag:0:12}）与 origin 上的（${tagc:0:12}）不同，什么都没动：删掉本地的再跑" >&2; exit 1; }
  if ! git -C "$repo" merge-base --is-ancestor "$tagc" HEAD; then
    wt="/tmp/pandora-deploy-$2"
    git -C "$repo" worktree remove --force "$wt" >/dev/null 2>&1 || rm -rf -- "$wt"
    git -C "$repo" worktree prune
    git -C "$repo" worktree add -q --detach "$wt" "$tagc" || { echo "deploy: 建不了 $2 的 worktree，什么都没动" >&2; exit 1; }
    echo "deploy: 本检出（$(git -C "$repo" rev-parse --short HEAD)）不含 $2，改用 $2 自己的脚本（$wt）"
    exec bash "$wt/.agents/skills/prod-ops/deploy.sh" "$@"
  fi
fi

tool=/var/lib/pandora-upgrade/tool
# 控制接口版本：deploy.sh 与它传上去的 upgrade.sh 之间约定（环境变量、退出码、结果记录）的版本，改了约定两边一起加一。
# 交给面板机的 upgrade.sh 持锁核对（expect_plan），对不上退 8、什么都没动；prod-upgrade.sh 出计划时记下、apply 前再核
CONTROL_API=1
export PANDORA_UPGRADE_EXPECT_API="$CONTROL_API"
# 本检出比面板机上的旧时拒绝（push-tool.sh 头注释）：旧 upgrade.sh 会漏掉新版的步骤
# shellcheck source=push-tool.sh
. "$here/push-tool.sh"
push_tool "$repo/panel/deploy/upgrade.sh" "$repo/panel/deploy/get.sh" || exit 1

if [ "$1" = status ]; then
  ssh prod "bash $tool/upgrade.sh status"
  exit 0
fi
# 值班回滚绑定故障版本与目标快照（面板机持锁后再核）
if [ "$1" = rollback ] && { [ -z "${2:-}" ] || [ -z "${PANDORA_UPGRADE_EXPECT_FROM:-}" ]; }; then
  echo "deploy: rollback 要给快照名（deploy.sh status 里看）并设 PANDORA_UPGRADE_EXPECT_FROM=<要回滚掉的故障版本>" >&2; exit 64
fi

if [ "$1" = upgrade ] || [ "$1" = install ]; then
  [[ "${2:-}" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "deploy: 版本号不合规：${2:-}" >&2; exit 64; }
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
envs+=("-E" "PANDORA_UPGRADE_UNIT=$unit")
args=("$@")
# 参数只可能是版本号或快照名：两者都只含字母、数字、点、横线、下划线
for a in "${args[@]}"; do [[ "$a" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "deploy: 参数不合规：$a" >&2; exit 64; }; done
# 单元失败（被杀、出错退出）时 systemd 起续做单元：有续做记录就按实际状态做完，没有就什么都不做（pandora-upgrade-resume.service）
ssh prod "systemd-run --unit=$unit --collect --quiet -p TimeoutStartSec=2h -p OnFailure=pandora-upgrade-resume.service --property=Type=exec ${envs[*]:-} bash $tool/upgrade.sh ${args[*]}"
echo "deploy: 已起单元 $unit（面板机上 journalctl -u $unit 看完整输出）"
follow "$unit"
