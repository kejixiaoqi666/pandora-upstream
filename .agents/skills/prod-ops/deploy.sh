#!/usr/bin/env bash
# 在 orb 里对生产面板机跑 panel/deploy/upgrade.sh：把本仓库里的 upgrade.sh 与 get.sh 传到面板机的
# /var/lib/pandora-upgrade/tool/（root 0700），经 systemd-run 起成一个临时单元（SSH 断了也会跑完），
# 再跟着它的日志，退出码与 upgrade.sh 相同（0 成功；2 出事、已自动回滚；3 守护期里不健康而回滚要退迁移，或自动回滚
# 退不动迁移、服务已重新起来，交运维；4 忙：别的变更（节点的一波）还在进行或另一个升级在跑，什么都没动，20 分钟后再试；
# 10 暂停：疑似外部故障或付款异常，新版留着、已冻结、已告警；11 冻结中：上次回滚或暂停之后还没放行，什么都没动；
# 其余为失败），只多一个 5：观察窗口过了、守护期开始了（用户 2026-12-10 定，仿 Amp「不干等」）。守护期（缺省 25 分钟）由
# 面板机上的单元自己盯、出事自己回滚，不用等它：upgrade 与 install 跑完就绪与 5 分钟观察窗口（约 7 分钟）就以 5 返回，
# 之后用 wait 取最终结论。守护期设成 0（PANDORA_UPGRADE_GUARD_SECONDS=0）时跟到结束，不出现 5。
# 还有 8：带了 PANDORA_UPGRADE_EXPECT_FROM / PANDORA_UPGRADE_EXPECT_SUMS（prod-upgrade.sh apply 锁定的计划）而面板机上持锁核对时
# 对不上（生产版本或发布包变了），什么都没动（upgrade.sh 的 expect_plan）。
# 12：停止部署中（dev 上 .github/auto-release.env 有 DEPLOY_PAUSED=1），upgrade、install 新版本什么都没动；回滚照做。
# 再多一个 6：夜里不升（用户 2026-12-11 定）。upgrade、install 起单元之前先问 release skill 的 `release.sh night <生产版本> <版本>`：
# 北京时间 22:00 到 08:00 只 upgrade 回滚只换程序的版本（没有新迁移、或回滚兼容检查验证过生产那一版），带不在事务里
# 的迁移、回滚要退迁移的退出码 6、什么都没动，留到 08:00 以后；install 只许回到比生产旧的版本（回滚），新版本一律 6。没有放行开关
# （12-12 定：绕过夜间判定没有放行入口）。
#
#   deploy.sh upgrade <vX.Y.Z>          升级到 GitHub Release 的这个版本
#   deploy.sh wait <单元名>              跟着退出码 5 时打出的那个单元到结束，按它的结论退出（0、2、3、4、其余）。不给单元名
#                                       取最近一次 pandora-upgrade-*（只给人工查看：之后可能又有别的升级、回滚，续接一定给单元名）
#   deploy.sh rollback <快照名>          回到快照（要退迁移时另加环境变量 PANDORA_UPGRADE_CONFIRM_DOWN=1，先问用户）。必须给快照名与
#                                       PANDORA_UPGRADE_EXPECT_FROM=<故障版本>：面板机持锁后再核，生产已换版、快照不是升到它时拍的就退 8
#   deploy.sh judge                     只读判定（与升级时观察窗口同一套判据，按升级时存的基线看两次）：最后一行「判定：…」，
#                                       退出码 0 健康、1 程序故障（照 prod-ops 回滚）、10 疑似外部故障、11 付款异常、12 没有基线
#   deploy.sh fault <版本> <原因>        确认了严重程序故障（业务复查、值班）：面板机持锁核对生产还是这一版，冻结，能无损回滚就回（2），
#                                       不能就新版留着交运维（3）；生产已换版 8
#   deploy.sh freeze-clear <被冻结的版本> fix|revert <提交> | misjudge <理由>
#                                       放行证据：只读面板机的冻结记录取冻结号，打附注标签 unfreeze/<版本>-<冻结号>，说明第一行就是
#                                       「fix <提交>」等、第二行 freeze-id=<冻结号>，推到 origin。不改生产
#                                       之后 upgrade、install 到含那个提交的版本（misjudge 时任何版本）才放行
#   deploy.sh install <vX.Y.Z>          用这一版发布包的 install.sh 装它：改了单元、nginx、geoip 的新版（出事自动装回上一版），
#                                       以及用 install.sh 升上来之后回到上一版（要退迁移时另加 PANDORA_UPGRADE_CONFIRM_DOWN=1，先问用户）
#   deploy.sh status                    当前程序、迁移版本、安装记录、快照（能不能 rollback）与历史
#   deploy.sh paused                    只读：dev 上 .github/auto-release.env 的两档暂停，打 RELEASE_PAUSED=0|1、DEPLOY_PAUSED=0|1；读不到退 4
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
# 放行冻结的号只由下面 unfreeze_id 核过 unfreeze/ 标签后自己设，不收外面带来的（不然绕过了证据）
unset PANDORA_UPGRADE_UNFREEZE
case "${1:-}" in upgrade | rollback | install | status | ro-key | wait | judge | fault | freeze-clear | paused) ;; *) sed -n '2,36p' "$0" >&2; exit 64 ;; esac

# 三档暂停（12-12 审查第三批，各管还没执行的那一段）：停止出包 RELEASE_PAUSED=1（release.sh 不 plan、ship）、停止部署 DEPLOY_PAUSED=1
# （这里不 upgrade、不 install 新版本；rollback、fault、install 回到比生产旧的照做）都写在 dev 的 .github/auto-release.env；
# 停止节点放量是面板机上的暂停自动开轮（prod-upgrade.sh plan panel … --nodes hold，resume 解除）。
# 读的是现取的 origin/dev，取不到算忙（退 4、什么都没动）：不拿旧的当没暂停。PANDORA_DEPLOY_PAUSE_ENV 只给测试，指一份本地文件代替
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

# 放行证据只在 origin 的附注标签里：unfreeze/<被冻结的版本>-<冻结号>，说明第一行严格是「fix <提交>」「revert <提交>」「misjudge <理由>」，
# 第二行（说明正文）是 freeze-id=<冻结号>：同一版解冻后再冻，冻结号变了，旧证据放行不了
# （交接插件与 release.sh frozen 按同一格式判；轻量标签、别的写法一律不算）
if [ "$1" = freeze-clear ]; then
  ver="${2:-}" kind="${3:-}"; shift 3 2>/dev/null || true; arg="$*"
  [[ "$ver" =~ ^v[A-Za-z0-9._-]+$ ]] && [ -n "$arg" ] || { echo "deploy: 用法：deploy.sh freeze-clear <版本> fix|revert <提交> | misjudge <理由>" >&2; exit 64; }
  git -C "$repo" fetch -q origin --tags
  git -C "$repo" rev-parse -q --verify "refs/tags/$ver^{commit}" >/dev/null || { echo "deploy: 没有标签 $ver" >&2; exit 1; }
  case "$kind" in
    fix | revert)
      [[ "$arg" =~ ^[0-9a-f]{7,40}$ ]] || { echo "deploy: $kind 后面要一个提交号" >&2; exit 64; }
      c="$(git -C "$repo" rev-parse -q --verify "$arg^{commit}")" || { echo "deploy: 找不到提交 $arg（先 git fetch）" >&2; exit 1; }
      # 已经在故障版本里的提交修不了它
      ! git -C "$repo" merge-base --is-ancestor "$c" "refs/tags/$ver^{commit}" || { echo "deploy: $arg 已经在 $ver 里，不是它的修复" >&2; exit 1; }
      line="$kind $c" ;;
    misjudge) line="misjudge $(printf '%s' "$arg" | tr '\n' ' ' | cut -c1-200)" ;;
    *) echo "deploy: 证据只认 fix、revert、misjudge" >&2; exit 64 ;;
  esac
  # 证据绑定这一次冻结（同一版解冻后再冻，旧证据不能放行新的冻结）：冻结号从面板机的冻结记录读，只读
  fz="$(ssh prod 'cat /var/lib/pandora-upgrade/freeze 2>/dev/null' || true)"
  [ "$(sed -n 's/^version=//p' <<<"$fz")" = "$ver" ] || { echo "deploy: 面板机现在没有冻结 $ver（冻结记录：$(sed -n 's/^version=//p' <<<"$fz")）" >&2; exit 1; }
  fid="$(sed -n 's/^id=//p' <<<"$fz")"
  [[ "$fid" =~ ^[A-Za-z0-9-]{1,60}$ ]] || { echo "deploy: 冻结记录里的冻结号认不出：$fid" >&2; exit 1; }
  t="unfreeze/$ver-$fid"
  [ -z "$(git -C "$repo" tag -l "$t")" ] || { echo "deploy: 已有 $t（标签只追加、不移动）" >&2; exit 1; }
  git -C "$repo" tag -a "$t" -m "$line" -m "freeze-id=$fid" "refs/tags/$ver^{commit}"
  git -C "$repo" push -q origin "refs/tags/$t" || { git -C "$repo" tag -d "$t" >/dev/null; echo "deploy: 推 $t 失败" >&2; exit 1; }
  echo "deploy: 已打 $t：$line"
  exit 0
fi
# 冻结号能不能放行去装 $1 这一版：面板机的冻结记录 + origin 的 unfreeze/ 标签。能就打印冻结号
unfreeze_id() {
  local target="$1" fz ver id first c
  fz="$(ssh prod 'cat /var/lib/pandora-upgrade/freeze 2>/dev/null' || true)"
  [ -n "$fz" ] || return 1
  ver="$(sed -n 's/^version=//p' <<<"$fz")"; id="$(sed -n 's/^id=//p' <<<"$fz")"
  [[ "$ver" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "deploy: 冻结记录里的版本认不出：$ver" >&2; return 1; }
  [[ "$id" =~ ^[A-Za-z0-9-]{1,60}$ ]] || { echo "deploy: 冻结记录里的冻结号认不出：$id" >&2; return 1; }
  # 证据只认 origin 上绑定这一次冻结的标签 unfreeze/<版本>-<冻结号>：精确取到临时引用（本地自建、没推上去的不算），取不到就不放行
  local ref="refs/unfreeze-check/$ver-$id"
  git -C "$repo" update-ref -d "$ref" 2>/dev/null || true
  git -C "$repo" fetch -q --no-tags origin "+refs/tags/unfreeze/$ver-$id:$ref" 2>/dev/null \
    || { echo "deploy: 冻结中（$ver，冻结号 $id），origin 上取不到 unfreeze/$ver-$id（没有这一次冻结的放行证据，或连不上 origin）" >&2; return 1; }
  [ "$(git -C "$repo" cat-file -t "$ref" 2>/dev/null)" = tag ] || { echo "deploy: 冻结中（$ver），unfreeze/$ver-$id 不是附注标签" >&2; return 1; }
  git -C "$repo" for-each-ref --format='%(contents:body)' "$ref" | grep -qx "freeze-id=$id" \
    || { echo "deploy: unfreeze/$ver-$id 的说明里没有 freeze-id=$id" >&2; return 1; }
  git -C "$repo" fetch -q --no-tags origin "+refs/tags/$ver:refs/unfreeze-check/base-$ver" 2>/dev/null || true
  [ "$(git -C "$repo" rev-parse "$ref^{commit}" 2>/dev/null)" = "$(git -C "$repo" rev-parse "refs/unfreeze-check/base-$ver^{commit}" 2>/dev/null)" ] \
    || { echo "deploy: unfreeze/$ver-$id 指的不是 $ver 那一版" >&2; return 1; }
  first="$(git -C "$repo" for-each-ref --format='%(contents:subject)' "$ref")"
  case "$first" in
    misjudge\ ?*) ;;
    fix\ * | revert\ *)
      c="${first#* }"
      [[ "$c" =~ ^[0-9a-f]{7,40}$ ]] || { echo "deploy: unfreeze/$ver-$id 写的提交不是提交号：$c" >&2; return 1; }
      git -C "$repo" merge-base --is-ancestor "$c" "refs/tags/$target^{commit}" 2>/dev/null \
        || { echo "deploy: 冻结中（$ver），$target 不含 unfreeze/$ver-$id 写的 $c" >&2; return 1; } ;;
    *) echo "deploy: unfreeze/$ver-$id 的第一行不是 fix|revert <提交> 或 misjudge <理由>：$first" >&2; return 1 ;;
  esac
  [[ "$id" =~ ^[A-Za-z0-9._-]+$ ]] || return 1
  printf '%s\n' "$id"
}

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
  # 结论只认面板机上的结果记录 /var/lib/pandora-upgrade/result（upgrade.sh 每次结束写，unit 对得上才算）；读不到明确结论一律失败
  local res unit_got
  res="$(ssh prod 'cat /var/lib/pandora-upgrade/result 2>/dev/null' || true)"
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
  follow "$unit" wait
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
if [ "$1" = judge ]; then
  rc=0; ssh prod "bash $tool/upgrade.sh judge" || rc=$?
  exit "$rc"
fi
# 值班回滚绑定故障版本与目标快照（面板机持锁后再核）
if [ "$1" = rollback ] && { [ -z "${2:-}" ] || [ -z "${PANDORA_UPGRADE_EXPECT_FROM:-}" ]; }; then
  echo "deploy: rollback 要给快照名（deploy.sh status 里看）并设 PANDORA_UPGRADE_EXPECT_FROM=<要回滚掉的故障版本>" >&2; exit 64
fi
if [ "$1" = fault ]; then
  [[ "${2:-}" =~ ^[A-Za-z0-9._-]+$ ]] && [ -n "${3:-}" ] || { echo "deploy: 用法：deploy.sh fault <版本> <原因>" >&2; exit 64; }
  # 原因可能带中文与空格：编码后经环境变量传（单元参数只许字母数字）
  export PANDORA_UPGRADE_FAULT_REASON_B64="$(printf '%s' "${*:3}" | head -c 600 | base64 -w0 | tr '+/' '-_' | tr -d '=')"
  set -- fault "$2"
fi

# 夜里能不能升：先不问生产版本（白天直接放行，不多连一次）；不放行再取生产版本重问。
# install 夜里只许回到比生产旧的版本（回滚）：install 失败的回滚要退迁移，不能套用 upgrade「只换程序回滚」的结论
if [ "$1" = upgrade ] || [ "$1" = install ]; then
  [[ "${2:-}" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "deploy: 版本号不合规：${2:-}" >&2; exit 64; }
  # 冻结中：有放行证据就把冻结号交给面板机（它持锁后自己再判；没有证据就由它拒绝、退 11）
  if uid="$(unfreeze_id "$2")"; then export PANDORA_UPGRADE_UNFREEZE="$uid"; echo "deploy: 冻结 $uid 有放行证据，这次放行"; fi
  prc=0; pf="$(pause_flags)" || prc=$?
  if [ "$prc" != 0 ] || grep -qx 'DEPLOY_PAUSED=1' <<<"$pf"; then
    # install 回到比生产旧的是回滚：停止部署与读不到开关都不挡。判断所依的生产版本交给面板机持锁再核（expect_plan），
    # 这期间生产换了版就退 8，不会变成升级
    pcur="$(ssh prod "bash $tool/upgrade.sh status" 2>/dev/null | sed -n 's/^程序：\(v[^(]*\)(.*/\1/p' | head -n 1)" || pcur=""
    if [ "$1" = install ] && [ -n "$pcur" ] && [ "$pcur" != "$2" ] && [ "$(printf '%s\n%s\n' "$pcur" "$2" | sort -V | head -n 1)" = "$2" ] \
      && { [ -z "${PANDORA_UPGRADE_EXPECT_FROM:-}" ] || [ "$PANDORA_UPGRADE_EXPECT_FROM" = "$pcur" ]; }; then
      export PANDORA_UPGRADE_EXPECT_FROM="$pcur"
      echo "deploy: install $2 比生产的 $pcur 旧，是回滚，不看停止部署，照做"
    elif [ "$prc" != 0 ]; then
      echo "deploy: 取不到 origin/dev 的 .github/auto-release.env，判不了是不是停止部署，什么都没动（忙，过一会儿再跑）" >&2; exit 4
    else
      echo "deploy: 停止部署中（dev 上 .github/auto-release.env 有 DEPLOY_PAUSED=1），不升 $2，什么都没动；删掉那一行才恢复（回滚照做）" >&2; exit 12
    fi
  fi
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
envs+=("-E" "PANDORA_UPGRADE_UNIT=$unit")
args=("$@")
# 参数只可能是版本号或快照名：两者都只含字母、数字、点、横线、下划线
for a in "${args[@]}"; do [[ "$a" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "deploy: 参数不合规：$a" >&2; exit 64; }; done
# 单元失败（被杀、出错退出）时 systemd 起续做单元：有续做记录就按实际状态做完，没有就什么都不做（pandora-upgrade-resume.service）
ssh prod "systemd-run --unit=$unit --collect --quiet -p TimeoutStartSec=2h -p OnFailure=pandora-upgrade-resume.service --property=Type=exec ${envs[*]:-} bash $tool/upgrade.sh ${args[*]}"
echo "deploy: 已起单元 $unit（面板机上 journalctl -u $unit 看完整输出）"
follow "$unit" "$1"
