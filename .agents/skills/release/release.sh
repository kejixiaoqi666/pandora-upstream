#!/usr/bin/env bash
# 发版用的三条命令（release skill）：
#
#   release.sh plan [提交]        只读。挑要发的提交：不给就从 dev 最新的推送头往回找第一个能过绿灯闸的
#                                 （与 release.yml 的 preflight 跑同一个 .github/scripts/release-gate.sh，不等没跑完的 run）；
#                                 上个 Release 以来只改了说明、skill、测试、CI 的（NO_RELEASE_PATHS）当没有新东西（退出码 3）；
#                                 算下一个版本号，列出要发的提交、新迁移、生产上走 upgrade 还是 install、守护期哪一档、DB-IP 钉，
#                                 打印一页摘要。最后一行是 `ship <提交> <版本>`，原样交给下一步。
#                                 出包一次一个（xiaobai 2026-12-19 定，代替 12-10「同一时间只有一版在路上」）：不等上一版上线，
#                                 只在已推的 v* 标签 release.yml 还在出包、或带新迁移而只改前端的上一版还没结果时退出码 4
#                                 「已排队」（见 frontend_pending）。上线由 handoff 挑最新可上的，中间的 Release 跳过、不上生产。
#                                 不分白天夜里（xiaobai 2026-12-18 定，见下面 NIGHT_QUIET_FROM）。
#   release.sh ship <提交> <版本> 推之前再判一次「已排队」（是就退出码 4、什么都不推）；绿灯闸不再重跑：plan 刚跑过，
#                                 签名之前 release.yml 还有一道（发版流水线合并第 1 步，2026-12-19），
#                                 main 快进到这个提交、推附注标签与认领标签 rel-claim/<提交>（一次原子推送：同一个提交
#                                 两路同时 ship 只推得上一路，另一路退出码 4），打印实际推上去的标签（从 origin 读）与
#                                 release.yml 这次 run 的地址与 id。不签名、不建 Release，那些由 release.yml 做。
#   release.sh predicted-base [提交] [--pending]  只读。回滚兼容检查对哪个版本的程序验证（见 predicted_base），缺省 HEAD；
#                                 还没有 prod/ 标签时什么都不打印。
#   release.sh version <提交>     只读。origin 上指向这个提交的 v* 标签（回报版本号一律用它，不抄 plan 算出的号）；没有退出码 3。
#   release.sh auto               只读。自动发版的开关开着退出码 0，关着 3（见文件末尾 auto 一段）。
#                                 开关文件另有 RELEASE_PAUSED=1 是发版暂停：plan、ship 退出码 3，什么都不发（见 paused_check）。
#   release.sh quiet              只读。升级有了结果要不要 notify_user（夜里顺利上线不推送，出事照推），打印一行「通知：…」。
#   release.sh handoff            自动发版（auto-release.yml）用：最新的 Release 还没交给升级、没有别的升级在进行、
#                                 推 prod-start/<版本> 认领并打印 `handoff <版本> <提交>`（退出码 0），
#                                 由 workflow 签名认领，面板机拉取。不用交 3，等别的升级 4（卡住超过 90 分钟时
#                                 打印「卡住：<版本>」）。发布冻结着（这一版最新的 freeze/<版本>-<冻结号> 没有同一冻结号的 unfreeze/）而这一版含被冻结的
#                                 那一版时不交（3）。
#   release.sh claim <版本> <线程> [--takeover]  升级线程开工第一步：推 prod-claim/<版本>-<n> 认领（退出码 0）；已有人认领 4，
#                                 已有结果标签 3。接手线程带 --takeover 再认领一次；同一线程重复认领同一版幂等成功。
#   release.sh wait <版本> <线程> <原因> <恢复时刻>  认领者正常等待（守护期、等变更释放）时推 prod-wait/<版本>-<n>，
#                                 release-watch 与接手在恢复时刻加 30 分钟之前不当卡住。
#   release.sh diff <旧版本> <新版本>  只读。两个已发布版本之间的提交、新迁移、生产走 upgrade 还是 install，
#                                 升级生产前的摘要（旧版本取 prod-ops 的 deploy.sh status），最后一行「迁移升级：」说带迁移的版本
#                                 怎么升（见 migration_verdict）。
#   release.sh threads <旧版本> <新版本>  只读。两个版本之间的提交现在的跟进线程（登记的 track/ 标签，没有就是 Amp-Thread-ID
#                                 尾注），去重后每行一个线程 ID（T-…），发版流水线升级成功或失败后按它通知（release skill 第 3 节）。
#                                 带 pdnd 时只看改了节点端的提交：节点轮次收轮或被停时按它通知改动的线程（release skill 第 4 节）。
#   release.sh owners <旧> <新> [pdnd]  只读。同一区间逐个提交「<提交前 12 位> <跟进线程>」，改了发布包却没有线程的写 -。
#   release.sh unverified         只读。面板或节点上生效超过 2 小时、需要接手的提交与对象（排除 ok 和 no-traffic），
#                                 每行「<生效版本> <提交> <panel|pdnd> <missing 或最后的结果> <线程>」；有退出码 0，没有 3，出错 1。
#   release.sh panel-status <提交>  只读：状态 版本 核验结果 核验版本 负责人 登记，缺项 -；详见 verify。
#   release.sh track <提交> <线程> <原因>     登记跟进线程：推 track/<提交前 12 位>/<线程>（合并外部 PR、接手时用）。
#   release.sh verified <提交> <panel|pdnd> <生效版本> <结果> <线程> <说明>  记一条核验结果：
#                                 推 checked/<提交前 12 位>/<对象>/<版本>/<序号>-<结果>（结果见 CHECK_RESULTS，只有 ok 算通过）。
#
# 要 gh 已登录（读 Actions、推 main 与标签）、origin 是 GitHub 上的本仓库。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
repo=""
init_repo() {
  repo="$(gh repo view --json nameWithOwner --jq .nameWithOwner)"
  export GITHUB_REPOSITORY="$repo"
}

die() { echo "release: $*" >&2; exit 1; }
# 没有新东西可发：退出码 3，与出错（1）分开，定时任务据此只回一行
idle() { echo "release: $*" >&2; exit 3; }

# 面板发版与升级不分白天夜里（xiaobai 2026-12-18 定，取代 12-11 的「夜里照常发，三种情况留到 08:00」）：通过检查就出包、
# 交升级、升级，走 install、带不在事务里的迁移、回滚要退迁移的也一样。夜里只剩一条：
#   NIGHT_QUIET_FROM 到 NIGHT_UNTIL（北京时间）顺利上线不 notify_user，只在出事时发（quiet 子命令）
NIGHT_QUIET_FROM=$((23 * 60))
NIGHT_UNTIL=$((8 * 60))
# PANDORA_RELEASE_BJ_TIME=HH:MM 只给测试固定钟点
bj_minutes() {
  local hm="${PANDORA_RELEASE_BJ_TIME:-}"
  hm="${hm/:/}"
  [ -n "$hm" ] || hm="$(TZ=Asia/Shanghai date +%H%M)"
  echo $((10#${hm:0:2} * 60 + 10#${hm:2:2}))
}
in_night() { # <开始的分钟数>
  local m
  m="$(bj_minutes)"
  (( m >= $1 || m < NIGHT_UNTIL ))
}

# 改了这些不出 Release：不进发布包、不改线上行为（plan 用）。.github 里出包用到的两个文件
# （release.yml 与它写进发布包回滚结论的 rollback-compat.sh）另算，改了照样出
NO_RELEASE_PATHS=(
  ':(exclude)docs' ':(exclude).agents' ':(exclude).github' ':(exclude).githooks' ':(exclude).amp'
  ':(exclude)tests' ':(exclude)tools' ':(exclude)panel/tests' ':(exclude)pdnd/tests' ':(exclude)panel/frontend/tests'
  ':(exclude,glob)*.md' ':(exclude,glob)**/AGENTS.md' ':(exclude,glob)**/README.md'
  ':(exclude,glob)**/*_test.go' ':(exclude,glob)**/*_test.sh' ':(exclude,glob)**/*.test.ts' ':(exclude,glob)**/*.test.tsx'
  ':(exclude).gitleaks.toml' ':(exclude).git-blame-ignore-revs' ':(exclude).gitignore'
)
# build-release.sh 从 skill 目录复制到面板包的运行程序，按面板改动发版、核验。
ROUND_SCRIPT=.agents/skills/prod-ops/node-round.sh
RELEASE_INPUTS=(.github/workflows/release.yml .github/scripts/rollback-compat.sh "$ROUND_SCRIPT")

fetch() {
  if [ "$(git rev-parse --is-shallow-repository)" = true ]; then git fetch --quiet --unshallow origin; fi
  git fetch --quiet --tags origin '+refs/heads/dev:refs/remotes/origin/dev' '+refs/heads/main:refs/remotes/origin/main'
}
# 发版暂停（xiaobai 12-12 定：要补的缺口没合进去之前，谁都不出新版）：dev 上 .github/auto-release.env 有 RELEASE_PAUSED=1 时
# plan、ship 退出码 3「发版暂停」，什么都不发。只写 off 不够：off 时发版运行、升级线程的「触发下一次」、探测站的 ready 照样会发；
# 开关仍是 on，auto-release.yml 照常把已出的 Release 交升级（handoff 不看暂停）。fetch 之后调
paused_check() {
  if git show origin/dev:.github/auto-release.env 2>/dev/null | grep -qx 'RELEASE_PAUSED=1'; then
    idle "发版暂停：dev 上 .github/auto-release.env 有 RELEASE_PAUSED=1，什么都不发（删掉那一行才恢复）"
  fi
}

# 跑绿灯闸，不等；过了返回 0，没过把原因写到 stdout。只缺 run（某个该跑的 workflow 没启动）的也放行，打印「发版时补跑：…」：
# 打标签后 release.yml 的绿灯闸在标签上补跑，补不齐不出包
gate() {
  local out
  if out="$(GATE_WAIT_SECONDS=0 GATE_MISSING_OK=1 bash .github/scripts/release-gate.sh "$1" 2>&1)"; then
    grep '^发版时补跑：' <<<"$out" || true
    return 0
  fi
  if grep -q '没跑完' <<<"$out"; then
    echo "CI 还没跑完：$(grep -E 'in_progress|queued' <<<"$out" | awk -F'\t' '{print $2}' | sort -u | paste -sd, -)"
  else
    grep -A3 '::error::' <<<"$out" | sed 's/^::error:://' | head -4
  fi
  return 1
}

# 上一个已发布（非草稿）的 Release 的标签提交
last_release() {
  # 按建立时间取最新：GitHub 列表的顺序不按时间（时间戳版本号 v2026.12.1796703728 排在 v2026.12.17 后面）
  gh api "repos/$repo/releases?per_page=50" --jq '[.[] | select(.draft | not)] | sort_by(.created_at) | last.tag_name'
}

# 下一个版本号：v<年>.<月>.<Unix 秒>
next_version() {
  # 年、月给人看，第三段是此刻的 Unix 秒（仿 Amp 的时间戳版本号）：按语义化版本比较也只往前走，
  # 比原来按当月序号取的 v2026.12.17 之类大，GitHub 的 latest 与任何按版本号比较的地方都不会把新版当成旧版
  date -u +'v%Y.%-m.%s'
}

# 两个提交之间：提交列表、新迁移、生产上走 upgrade 还是 install
summary() {
  local base="$1" sha="$2" count migs install geo
  count="$(git rev-list --count "${base}..${sha}")" || return 1
  migs="$(git diff --name-only --diff-filter=A "${base}" "${sha}" -- ':(glob)panel/db/migrations/*.sql')" || return 1
  migs="$(sed 's#.*/##' <<<"$migs")"
  install="$(git diff --name-only "${base}" "${sha}" -- panel/deploy/systemd panel/deploy/install.sh panel/deploy/install-lib.sh \
    panel/deploy/platform.sh panel/deploy/public-base-url.sh panel/deploy/nginx-pandora.conf panel/deploy/render-nginx.sh \
    panel/deploy/postgresql-pandora.conf panel/deploy/logrotate-pandora)" || return 1
  geo="$(git diff "${base}" "${sha}" -- panel/deploy/build-release.sh | grep -E '^[-+]GEOIP_V[46]_' || true)"
  echo "内容：${count} 个提交"
  git log -n 30 --no-merges --format='  - %s' "${base}..${sha}"
  [ "$count" -le 30 ] || echo "  …（另有 $((count - 30)) 个）"
  if [ -n "$migs" ]; then echo "新迁移："; sed 's/^/  - /' <<<"$migs"; else echo "新迁移：无"; fi
  MIGS="$migs" INSTALL="$install$geo"
  if [ -n "$install$geo" ]; then
    echo "生产：走 deploy.sh install（出事自动装回上一版；启动后检查两次）。原因："
    { [ -z "$install" ] || sed 's/^/  - /' <<<"$install"; [ -z "$geo" ] || echo "  - ip2region 换了钉"; }
  else
    echo "生产：走 deploy.sh upgrade（先加密备份，启动后检查两次，不健康自动回滚）"
  fi
  echo "部署：启动检查通过即完成，后台独立监测"
}

# 带迁移的版本怎么升（用户 2026-12-08 定：出事有自动回滚兜底，不再先问；12-12 定：日常升级零人工确认，不在事务里的迁移
# 中途失败会留下一半、自动回滚退不干净，没有专项验证就不上线，不再问用户）。最后一行「迁移升级：」给发起升级的线程与运维线程看：
#   直接升，只换程序回滚   这一版的回滚兼容检查（发布包 release-artifact.env 的 PANDORA_ROLLBACK_SWAP_FROM）验证的就是生产版本
#   按顺序先升 <版本>       生产跳过了版本（与目标之间还有别的已发布 Release）、而目标验证的不是生产版本或要走 install：先升紧挨着
#                           生产的那一个（它的兼容检查验证的是生产版本），升完再对下一个出摘要；逐版升，每一步出事都尽量只换程序回滚
#   直接升，回滚要退迁移    就绪后已可能接收写入，禁止自动退迁移。
migration_verdict() {
  local old="$1" new="$2" tmp f from="" next=""
  [ -n "$MIGS" ] || return 0
  f="$(notx_migrations "refs/tags/${new}" | head -n 1)"
  if [ -n "$f" ]; then
    echo "迁移升级：不上线（${f} 不在一个事务里或读不到，也没有在 panel/db/NOTX-VERIFIED 登记专项验证，中途失败会留下一半、自动回滚退不干净；在开发项目补登记与验证用例再发，不改已发布的迁移）"; return 0
  fi
  from="$(swap_from "$new")"
  if [ -z "$INSTALL" ] && [ -n "$from" ] && [ "$from" = "$old" ]; then
    echo "迁移升级：直接升，只换程序回滚（回滚兼容检查验证过 ${old} 的程序跑得了新表结构，出事不丢数据）"; return 0
  fi
  next="$(qualifying_release "$old" "$new")"
  if [ -n "$next" ]; then
    echo "迁移升级：按顺序先升 ${next}（生产 ${old} 与 ${new} 之间还有别的 Release，${new} 的回滚兼容检查验证的是 ${from:-（没有结论）}；逐版升，每一步出事都尽量只换程序回滚）"
    return 0
  fi
  if [ -n "$INSTALL" ]; then
    echo "迁移升级：直接升，回滚要退迁移（走 install：就绪前失败可自动退迁移，就绪后需要退迁移则交运维）"; return 0
  fi
  echo "迁移升级：直接升，回滚要退迁移（回滚兼容检查没过、没结论或登记了要退库：就绪前失败可自动退迁移，就绪后需要退迁移则交运维）"
}

# summary 算出的新迁移（$MIGS）里不在一个事务里、或在 <提交或标签> 上读不到，又没有在那个提交的 panel/db/NOTX-VERIFIED
# 登记专项验证（文件名与 sha256 都对上）的，每行一个：登记过的由 CI 的 migrations-notx.sh 核过有验证用例，照常升
notx_migrations() {
  local ref="$1" f sql reg sum
  [ -n "$MIGS" ] || return 0
  reg="$(git show "${ref}:panel/db/NOTX-VERIFIED" 2>/dev/null || true)"
  while read -r f; do
    sql="$(git show "${ref}:panel/db/migrations/${f}" 2>/dev/null)" || sql=""
    [[ -z "$sql" || "$sql" != *"+goose Up"* || "$sql" == *"goose NO TRANSACTION"* ]] || continue
    if [ -n "$sql" ]; then
      sum="$(git show "${ref}:panel/db/migrations/${f}" | sha256sum | awk '{print $1}')"
      awk -v f="$f" -v s="$sum" '$1 == f && $2 == s { ok = 1 } END { exit !ok }' <<<"$reg" && continue
    fi
    printf '%s\n' "$f"
  done <<<"$MIGS"
}

# origin 上指向 <提交> 的 v* 标签（附注标签按它指向的提交算），每行一个
remote_versions() {
  git ls-remote --tags origin 'refs/tags/v*' | awk -v c="$1" '
    $2 ~ /\^\{\}$/ { t = $2; sub(/^refs\/tags\//, "", t); sub(/\^\{\}$/, "", t); if ($1 == c) peeled[t] = 1; else other[t] = 1; next }
    { t = $2; sub(/^refs\/tags\//, "", t); if ($1 == c) light[t] = 1 }
    END { for (t in peeled) print t; for (t in light) if (!(t in other) && !(t in peeled)) print t }' | sort
}

# <版本> 发布包里回滚兼容检查验证过的程序版本（PANDORA_ROLLBACK_SWAP_FROM）；读不到、包不完整都打印空
swap_from() {
  local tmp from=""
  tmp="$(mktemp -d)"
  if gh release download "$1" -R "$repo" -p "pandora-panel_${1}_linux_amd64.tar.gz" -D "$tmp" >/dev/null 2>&1; then
    # 包读不完整（tar 失败）就当没有结论，不用失败前已经读出来的那一行
    from="$(tar -xzOf "$tmp/pandora-panel_${1}_linux_amd64.tar.gz" --wildcards '*/deploy/release-artifact.env' 2>/dev/null \
      | sed -n 's/^PANDORA_ROLLBACK_SWAP_FROM=//p')" || from=""
  fi
  rm -rf "$tmp"
  printf '%s\n' "$from"
}

# 生产 <旧> 与目标 <新> 之间先升哪一个（发版流水线合并第 2 步，2026-12-19）：从新到旧挑第一个已发布、没失败、
# 且从生产升过去回滚只换程序的 Release：两者之间没有新迁移，或它的回滚兼容检查验证的正是 <旧>。
# 一个都不满足时退回紧挨着生产的那一个（next_release）。出包排队时中间最多一个 Release，结果与 next_release 相同
qualifying_release() {
  local old="$1" new="$2" c t
  while read -r c; do
    for t in $(git tag --points-at "$c" -l 'v*'); do
      [ "$t" != "$new" ] || continue
      ! unfixed_failure "$t" "$(git rev-parse "refs/tags/${old}^{commit}")" || continue
      gh release view "$t" -R "$repo" --json isDraft --jq 'select(.isDraft | not) | 1' 2>/dev/null | grep -qx 1 || continue
      if [ -z "$(git diff --name-only --diff-filter=A "refs/tags/${old}" "refs/tags/${t}" -- ':(glob)panel/db/migrations/*.sql')" ] \
        || [ "$(swap_from "$t")" = "$old" ]; then
        printf '%s\n' "$t"; return 0
      fi
    done
  done < <(git rev-list --ancestry-path "refs/tags/${old}..refs/tags/${new}")
  next_release "$old" "$new"
}

# 生产版本与目标之间、紧挨着生产版本的那个已发布 Release（在两者之间的提交线上，标签提交离生产最近）；没有就空
next_release() {
  local old="$1" new="$2" c t
  while read -r c; do
    for t in $(git tag --points-at "$c" -l 'v*'); do
      [ "$t" != "$new" ] || continue
      # 升级失败、回滚了的版本不再升（打了 prod-failed/），含没修的失败版的也不升：跳过它，按实际生产版本算怎么升
      ! unfixed_failure "$t" "$(git rev-parse "refs/tags/${old}^{commit}")" || continue
      gh release view "$t" -R "$repo" --json isDraft --jq 'select(.isDraft | not) | 1' 2>/dev/null | grep -qx 1 || continue
      printf '%s\n' "$t"; return 0
    done
  done < <(git rev-list --reverse --ancestry-path "refs/tags/${old}..refs/tags/${new}")
}

# 出包一次一个（xiaobai 2026-12-19 定，代替 12-10「同一时间只有一版在路上」）：不等上一版上线，只等已推了比最新 Release
# 新的 v* 标签、release.yml 还在出包的那一版（几分钟，Release 还没建出来，last_release 看不到；回滚兼容的预测基准要它先发布）。
# 有就打印那一版并返回 0，没有返回 1，查不到 run 返回 2（不能当成不忙放行）。$2 是本次 ship 自己的版本号，不算
in_flight() {
  local base_tag="$1" self="${2:-}" base t st age
  base="$(git rev-parse --verify "refs/tags/${base_tag}^{commit}")"
  for t in $(git tag -l 'v*' --contains "$base"); do
    [ "$t" != "$self" ] && [ "$(git rev-parse "refs/tags/${t}^{commit}")" != "$base" ] || continue
    st="$(gh run list --workflow release.yml --branch "$t" --limit 1 --json status --jq '.[0].status // ""')" \
      || { echo "查不到 ${t} 的 release.yml run（gh 出错），不判是否在路上"; return 2; }
    # 跑完了（成功就已是 last_release，失败的标签照「发错了怎么办」往前修）不算；没有 run 的只在推上去 15 分钟内算
    if [ -n "$st" ]; then
      [ "$st" = completed ] || { echo "${t} 还在出包（release.yml ${st}）"; return 0; }
    else
      age=$(( $(date +%s) - $(git for-each-ref --format='%(creatordate:unix)' "refs/tags/${t}") ))
      [ "$age" -ge 900 ] || { echo "${t} 刚推上去，release.yml 还没起来"; return 0; }
    fi
  done
  return 1
}

plan() {
  fetch
  paused_check
  local base_tag base sha="" why="" c n=0 busy
  base_tag="$(last_release)"
  base="$(git rev-parse --verify "refs/tags/${base_tag}^{commit}")"
  local rc=0
  busy="$(in_flight "$base_tag")" || rc=$?
  [ "$rc" != 2 ] || die "$busy"
  if [ "$rc" = 0 ]; then
    echo "release: 已排队：${busy}，出完包再 plan" >&2
    exit 4
  fi
  if [ -n "${1:-}" ]; then
    sha="$(git rev-parse --verify "${1}^{commit}")"
    git merge-base --is-ancestor "$sha" origin/dev || die "$sha 不在 origin/dev 上"
    why="$(gate "$sha")" || die "$sha 过不了绿灯闸：$why"
  else
    [ -n "$(git rev-list -1 "${base}..origin/dev")" ] || idle "没有新东西可发：dev 上 ${base_tag} 之后没有新提交"
    # dev 推送的头提交（只有它们被 CI 测过），从新到旧
    local heads
    heads="$(gh api "repos/$repo/actions/runs?branch=dev&event=push&per_page=100" --jq '.workflow_runs[].head_sha' | sort -u)"
    while read -r c; do
      grep -qx "$c" <<<"$heads" || continue
      n=$((n + 1)); [ "$n" -le 5 ] || break
      if why="$(gate "$c")"; then sha="$c"; break; fi
      echo "跳过 ${c:0:9}（$(git log -1 --format=%s "$c")）：$why"
    done < <(git rev-list --first-parent "${base}..origin/dev")
    [ -n "$sha" ] || die "上个 Release ${base_tag} 之后 dev 最近 5 个推送头都过不了绿灯闸，见上面的原因"
  fi
  [ "$sha" != "$base" ] || idle "没有新东西可发：${sha:0:9} 就是 ${base_tag}"
  # 只改了说明、skill、测试、CI、探测站的不出 Release（用户 2026-12-10 定）：发布包与线上行为都不变，
  # 下一个真改动的 Release 会一并带上。发布包里的 panel/deploy/RUNBOOK.md 不算说明
  [ -n "$(git diff --name-only "$base" "$sha" -- . "${NO_RELEASE_PATHS[@]}")" ] \
    || ! git diff --quiet "$base" "$sha" -- "${RELEASE_INPUTS[@]}" \
    || idle "没有新东西可发：${base_tag} 到 ${sha:0:9} 只改了说明、skill、测试或 CI，不出 Release"
  # 已经打过标签：release.yml 还在跑，或失败了。不再打新号，免得每小时给同一个提交发一个标签
  local tagged
  tagged="$(git tag --points-at "$sha" -l 'v*' | paste -sd' ' -)"
  [ -z "$tagged" ] || die "${sha:0:9} 已打过标签 ${tagged}：先看那次 release.yml（gh run list --workflow release.yml），失败了就修好往 dev 推新提交"
  git merge-base --is-ancestor origin/main "$sha" || die "main 不能快进到 ${sha:0:9}：有人直接往 main 提交过，先把 main 合回 dev"
  if busy="$(frontend_pending "$sha")"; then
    echo "release: 已排队：${sha:0:9} 带新迁移，只改前端的 ${busy} 还没有结果（它热切还是整包升级决定回滚基准），它有结果后再 plan" >&2
    exit 4
  fi

  local version
  version="$(next_version)"
  # 候选编译时已写入版本。若旧标签占号、时序倒置或查不到候选，按原流程取新号并完整编译。
  local candidate latest head
  latest=$(git tag -l 'v[0-9]*' --sort=-v:refname | sed -n '1p')
  if [[ -f .github/scripts/panel-candidate.sh ]]; then
    # 只把仓库说明留给下次快进。脚本、工作流和随包文档都不能跳，指定提交也不换。
    head=$sha
    if [[ -z ${1:-} ]]; then
      head=$(git rev-list -1 --first-parent "$base..$sha" -- . ':(exclude,glob)docs/**/*.md' ':(exclude,glob)*.md')
    fi
    for c in "$sha" "$head"; do
      if [[ $c != "$sha" ]]; then
        [[ -n $c ]] && grep -qx "$c" <<<"$heads" && git merge-base --is-ancestor origin/main "$c" &&
          [[ -z $(git tag --points-at "$c" -l 'v*') ]] || break
      fi
      if candidate=$(GITHUB_REPOSITORY="$repo" bash .github/scripts/panel-candidate.sh "$c" plan) &&
         [[ $candidate != "$latest" ]] && printf '%s\n' "$latest" "$candidate" "$version" | sort -V -C &&
         { [[ $c == "$sha" ]] || gate "$c"; }; then
        sha=$c
        version=$candidate
        break
      fi
      [[ $head != "$sha" ]] || break
    done
  fi
  echo
  echo "== 发版计划 =="
  echo "版本：${version}（上一个 Release ${base_tag}）"
  echo "提交：${sha:0:9} $(git log -1 --format=%s "$sha")，dev 的 CI 与 ARM64 覆盖已过绿灯闸"
  summary "$base" "$sha"
  local dbip floor
  dbip="$(git show "${sha}:panel/deploy/update-geoip.sh" | sed -nE "s/^DBIP_MONTH='?([0-9]{4}-[0-9]{2})'?.*/\1/p")"
  floor="$(date -u -d "$(date -u +%Y-%m-01) -1 month" +%Y-%m)"
  if [[ "$dbip" < "$floor" ]]; then
    echo "阻断：DB-IP 钉在 ${dbip}，早于 ${floor}，build-release.sh 会拒绝出包；先换钉（RUNBOOK 第 20 章）"
    exit 1
  fi
  echo
  echo "ship ${sha} ${version}"
}

ship() {
  local sha version
  sha="${1:?用法：release.sh ship <提交> <版本>}"
  version="${2:?用法：release.sh ship <提交> <版本>}"
  [[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || die "版本号不合规：$version"
  fetch
  paused_check
  sha="$(git rev-parse --verify "${sha}^{commit}")"
  git merge-base --is-ancestor "$sha" origin/dev || die "${sha:0:9} 不在 origin/dev 上"
  git merge-base --is-ancestor origin/main "$sha" || die "main 不能快进到 ${sha:0:9}"
  local tagged
  tagged="$(git tag --points-at "$sha" -l 'v*' | grep -vx "$version" | paste -sd' ' - || true)"
  [ -z "$tagged" ] || die "${sha:0:9} 已打过标签 ${tagged}，不再打 ${version}"
  [ -z "$(git ls-remote --tags origin "refs/tags/${version}")" ] || die "远端已有标签 ${version}：重跑 plan 取新版本号"
  # 推之前再看一次有没有别的版本在路上：几路发版运行可能同时到这里（自动发版、改动线程、运维线程、探测站），
  # plan 之后可能隔了一会儿，先重新取标签
  local busy base_tag rc=0
  git fetch --quiet --tags origin
  base_tag="$(last_release)" || die "取不到最新的 Release，不推 ${version}"
  busy="$(in_flight "$base_tag" "$version")" || rc=$?
  [ "$rc" != 2 ] || die "$busy；不推 ${version}"
  if [ "$rc" = 0 ]; then
    echo "release: 已排队：${busy}，不推 ${version}" >&2
    exit 4
  fi
  if git rev-parse -q --verify "refs/tags/${version}" >/dev/null; then
    [ "$(git rev-parse "refs/tags/${version}^{commit}")" = "$sha" ] || die "本地标签 ${version} 指向别的提交，先 git tag -d ${version}"
  else
    git tag -a "$version" -m "$version" "$sha"
  fi
  # 一次原子推送：main 快进、v* 标签、认领标签 rel-claim/<提交> 要么都上去，要么都不上去。几路（自动发版、运维线程里手动发版）
  # 同时 ship 时只推得上先到的一路，两个不同名的 v* 标签不会都上去（光靠 --atomic 挡不住：两路的标签名不同、main 都是快进）：
  #   发同一个提交：认领标签同名，后到的建不了；main 已经在这个提交上时 git 把它当成没变、不看租约，所以要认领标签
  #   发不同的提交：--force-with-lease 在这里不是强推（不快进的照样被规则集拒），而是「main 还是我取到的那个才推」
  # 认领标签推上去后不删、不移动；不匹配 v*、prod*、node*，不触发 workflow
  # 认领标签是附注标签、说明里有版本号：两路各建一个不同的标签对象，后到的推不上去（同名、同对象的标签 git 当成没变）
  local main_before
  main_before="$(git rev-parse origin/main)"
  git tag -f -a "rel-claim/${sha}" -m "${version} $(hostname 2>/dev/null) $$" "$sha" >/dev/null
  if ! git push --atomic --force-with-lease="refs/heads/main:${main_before}" origin \
    "${sha}:refs/heads/main" "refs/tags/${version}" "refs/tags/rel-claim/${sha}"; then
    git fetch --quiet origin '+refs/heads/main:refs/remotes/origin/main' || true
    if [ "$(git rev-parse origin/main)" != "$main_before" ] || [ -n "$(git ls-remote --tags origin "refs/tags/rel-claim/${sha}")" ]; then
      git tag -d "$version" "rel-claim/${sha}" >/dev/null 2>&1 || true
      echo "release: 已排队：别的发版刚把 main 推到 $(git rev-parse --short origin/main)，不推 ${version}" >&2
      exit 4
    fi
    die "推 main 与标签 ${version} 失败（见上），什么都没推上去"
  fi
  # 版本号以 origin 上实际指向这个提交的标签为准（回报、通知都用这一行，不抄 plan 算出的号）
  local pushed
  pushed="$(remote_versions "$sha" | paste -sd' ' -)"
  [ "$pushed" = "$version" ] || die "推完后 origin 上指向 ${sha:0:9} 的 v* 标签是「${pushed}」，不是只有 ${version}：先查清再继续"
  echo "已推 main → ${sha:0:9} 与标签 ${version}"
  echo "version ${version}"
  local i run=""
  for i in $(seq 1 12); do
    run="$(gh run list --workflow release.yml --branch "$version" --limit 1 --json databaseId,url --jq '.[] | "\(.databaseId) \(.url)"' 2>/dev/null || true)"
    [ -z "$run" ] || break
    sleep 5
  done
  [ -n "$run" ] || die "main 与标签已推上去，但 60 秒内没看到 release.yml 的 run：不要重跑 ship，用 gh run list --workflow release.yml 看"
  echo "release.yml：${run#* }"
  echo "下一步：gh run watch ${run%% *} --exit-status"
}

# 后台回滚会追加失败标签，原来的成功标签仍在。交接、回滚兼容检查与发布巡检用同一基准。
production_base() {
  git tag -l 'prod/*' 'prod-failed/*' --sort=-v:refname | awk -F/ '
    $1 == "prod-failed" { failed[$2] = 1 }
    $1 == "prod" { versions[++n] = $2 }
    END { for (i = 1; i <= n; i++) if (!(versions[i] in failed)) { print versions[i]; break } }'
}

# 生产在跑的程序：只换过前端时 prod/ 说明里的 actual= 记着原程序的版本
production_binary_base() {
  local base actual
  base=$(production_base)
  [[ -n $base ]] || return 0
  actual=$(git for-each-ref --format='%(contents:body)' "refs/tags/prod/$base" | sed -n '/^actual=/p')
  if [[ -z $actual ]]; then echo "$base"; return 0; fi
  [[ $actual =~ ^actual=(v[0-9]+\.[0-9]+\.[0-9]+)$ ]] || die '生产程序版本记录异常'
  echo "${BASH_REMATCH[1]}"
}

# <版本> 不会被交给升级：它自己失败了，或含一个比 <生产提交> 新、在它出包之后才失败的版本（失败版之后、修好之前出的包，
# 标签不晚于失败标签）。handoff、预测基准和先升哪一版共用这一个判定
unfixed_failure() {
  local t="$1" prod_c="$2" c f fc
  c=$(git rev-parse "refs/tags/$t^{commit}")
  for f in $(git tag -l 'prod-failed/*'); do
    fc=$(git rev-parse "refs/tags/$f^{commit}")
    if git merge-base --is-ancestor "$fc" "$c" && ! git merge-base --is-ancestor "$fc" "$prod_c" &&
       (( $(git for-each-ref --format='%(creatordate:unix)' "refs/tags/$t") <= $(git for-each-ref --format='%(creatordate:unix)' "refs/tags/$f") )); then
      return 0
    fi
  done
  [ -n "$(git tag -l "prod-failed/$t")" ]
}

# 回滚兼容检查的预测基准（发版流水线合并设计，2026-12-19）：<提交> 之前最新一个已发布、不含没修的失败版的 Release
# 将来在面板机上跑的程序；生产之后没有这样的 Release 时就是生产在跑的程序。dev 上的预验证与 release.yml 都用它，
# 凭据按基准记，基准不同就不复用。排队还在时出包那一刻最新的 Release 已有结果，这里等于 production_binary_base。
# 只换前端的 Release 预测仍跑生产的程序（与 panel-pull/sign.sh 的前端热切换同一判据：和生产版只差 panel/frontend）。
# --pending（dev 上的预验证用）：已推了标签、release.yml 正在出包的版本也算，它出完包就是出包时的基准（连续发版时
# 基准漂移，2026-12-19）。它的程序取 dev 候选构建，出包时核对发布包里的程序摘要，对不上就重跑（release-rollback.sh）
predicted_base() {
  local head="$1" pending="${2:-}" prod prod_c t
  prod=$(production_base)
  [[ -n $prod ]] || return 0
  prod_c=$(git rev-parse --verify "refs/tags/$prod^{commit}")
  t=$(newest_pending "$head" "$prod_c" "$pending")
  if [[ -n $t ]] && ! frontend_only "$prod_c" "$t"; then echo "$t"; return 0; fi
  production_binary_base
}

# <提交> 之前最新一个比生产（<生产提交>）新、已发布、不含没修的失败版的 Release；没有就空。第 3 个参数非空时，
# release.yml 正在出包（排队或运行中）的标签也算
newest_pending() {
  local head="$1" prod_c="$2" pending="${3:-}" t c st
  for t in $(git tag -l 'v*' --merged "$head^" --sort=-v:refname); do
    # 预发布（带连字符）不会被交接
    [[ $t =~ ^v[0-9][0-9.]*$ ]] || continue
    c=$(git rev-parse "refs/tags/$t^{commit}")
    [[ $c != "$prod_c" ]] && git merge-base --is-ancestor "$prod_c" "$c" || continue
    ! unfixed_failure "$t" "$prod_c" || continue
    if ! gh release view "$t" -R "$repo" --json isDraft --jq 'select(.isDraft | not) | 1' 2>/dev/null | grep -qx 1; then
      [[ -n $pending ]] || continue
      st=$(gh run list -R "$repo" --workflow release.yml --branch "$t" --limit 1 --json status --jq '.[0].status // ""' 2>/dev/null) || continue
      [[ $st == queued || $st == in_progress ]] || continue
    fi
    echo "$t"; return 0
  done
}

frontend_only() { git diff --quiet --no-renames "$1" "refs/tags/$2^{commit}" -- ':(exclude)panel/frontend/**'; }

# 撤掉排队后唯一还要等的一种（oracle 审查 2026-12-19）：<提交> 带新迁移，而它的预测基准取决于一个只改前端、还没有结果的
# Release（predicted_base 按热切前端、程序不变来猜）。那一版若退回整包升级，面板机快照的版本就和新包写的回滚基准对不上
# （upgrade.sh 要求逐字相等），出事时不能只换程序。是就打印那一版，返回 0
frontend_pending() {
  local head="$1" prod prod_c t
  prod=$(production_base)
  [[ -n $prod ]] || return 1
  prod_c=$(git rev-parse --verify "refs/tags/$prod^{commit}")
  [[ -n $(git diff --name-only --diff-filter=A "$prod_c" "$head" -- ':(glob)panel/db/migrations/*.sql') ]] || return 1
  t=$(newest_pending "$head" "$prod_c")
  [[ -n $t ]] && frontend_only "$prod_c" "$t" && [[ -z $(git tag -l "prod/$t" "prod-guard/$t" "prod-failed/$t") ]] || return 1
  echo "$t"
}

# 把最新的 Release 交给升级（自动发版 auto-release.yml 用，release skill 第 3 节）。状态全在 origin 的标签里：
#   这一版已有 prod/、prod-guard/、prod-failed/            → 3 不用交
#   比生产新的 prod-start/ 那一版还没有 prod/、prod-failed/   → 4 等它（守护期也算没完）；是自动发版交出去的另打印
#                                                          「重交：<版本> <提交>」，workflow 补签尚未认领的版本
#   含上一次失败的提交、又比失败标签早推（失败那一版守护期里出的包）→ 打 prod-failed/<版本>「含 <失败版>，没修，跳过」，3
#   「迁移升级」说按顺序先升 <中间版>                       → 交中间版
# 能交就推 prod-start/<版本>（附注，说明写 HANDOFF_BY；推不上说明别的运行刚交了，4），打印摘要与最后一行 `handoff <版本> <提交>`
handoff() {
  fetch
  local tag sha start base last f target out verdict
  tag="$(last_release)"
  [ -n "$tag" ] && [ "$tag" != null ] || die "取不到最新的 Release"
  sha="$(git rev-parse --verify "refs/tags/${tag}^{commit}")"
  [ -z "$(git tag -l "prod/${tag}" "prod-guard/${tag}" "prod-failed/${tag}")" ] || idle "${tag} 已有结果标签，不用交"
  f="$(frozen "$sha")"
  [ -z "$f" ] || idle "发布冻结：${f} 的升级出了事（freeze/${f}-<冻结号>，没有放行 ${tag} 的 unfreeze/${f}-<冻结号>：要么没解冻，要么 ${tag} 不含修复提交），不交（deploy.sh freeze-clear 解冻）"
  base="$(production_base)"
  [ -n "$base" ] || die "没有 prod/ 标签，不知道生产是哪一版"
  # 比生产新、交出去了还没有 prod/、prod-failed/ 的（按版本号比，不按打标签的先后）：有就等它。交出去的记录认 prod-start/
  # 与签名认领 prod-claim/<版本>-<n> 两种（撤 prod-start/ 第一段，2026-12-19：先让读的一方认认领，之后停写 prod-start/）
  for start in $(git tag -l 'prod-start/*' 'prod-claim/*' | sed -E 's#^prod-(start|claim)/##; s#-[0-9]+$##' | sort -urV); do
    [ "$(printf '%s\n%s\n' "$base" "$start" | sort -V | tail -n 1)" = "$start" ] && [ "$start" != "$base" ] || break
    [ -z "$(git tag -l "prod/${start}" "prod-failed/${start}")" ] || continue
    # 交出去后才冻结、执行时被面板机拦下（退出码 11）的：最新的 Release 已不被冻结挡住（修复版、或判了误报）时，记成被它取代、
    # 不再等这一版，往下交最新的；最新的也被挡着就照常等放行
    if [ -n "$(frozen "$(git rev-parse "refs/tags/${start}^{commit}")")" ] && [ "$start" != "$tag" ] && [ -z "$(frozen "$sha")" ]; then
      push_record "prod-failed/${start}" "refs/tags/${start}^{commit}" "发布冻结中没升，被 ${tag} 取代（${HANDOFF_BY:-release.sh handoff}）" \
        || die "推不上 prod-failed/${start}"
      echo "release: ${start} 冻结中没升，由 ${tag} 取代" >&2
      continue
    fi
    echo "release: ${start} 还在升级（有 prod-start/ 或 prod-claim/、还没有 prod/、prod-failed/），等它" >&2
    # prod-start 推送后若签名中断，下一次自动发版可补签。人工升级不重交。
    case "$(git for-each-ref --format='%(contents:subject)' "refs/tags/prod-start/${start}")" in
      已交给升级：auto-release*) echo "重交：${start} $(git rev-parse "refs/tags/${start}^{commit}")" ;;
    esac
    exit 4
  done
  [ "$base" != "$tag" ] || idle "${tag} 已在生产"
  # 上一次的结局是失败，而这一版是失败那一版守护期里出的包（带着同样的提交、没修）：不交，记成失败
  last="$(git for-each-ref --sort=-creatordate --count=1 --format='%(refname:strip=2)' refs/tags/prod/ refs/tags/prod-failed/)"
  if [[ "$last" == prod-failed/* ]]; then
    f="${last#prod-failed/}"
    if [ "$f" != "$tag" ] && git merge-base --is-ancestor "refs/tags/${f}^{commit}" "$sha" 2>/dev/null \
      && [ "$(git for-each-ref --format='%(creatordate:unix)' "refs/tags/${tag}")" -le "$(git for-each-ref --format='%(creatordate:unix)' "refs/tags/${last}")" ]; then
      git tag -a "prod-failed/${tag}" -m "含 ${f}，没修，跳过（${HANDOFF_BY:-release.sh handoff}）" "$sha"
      git push --quiet origin "refs/tags/prod-failed/${tag}" || die "推 prod-failed/${tag} 失败"
      idle "${tag} 含升级失败的 ${f}、没修，打了 prod-failed/${tag}，不交"
    fi
  fi
  out="$(mktemp)"
  { echo "== 升级生产：${base} → ${tag} =="
    summary "$(git rev-parse --verify "refs/tags/${base}^{commit}")" "$sha"
    migration_verdict "$base" "$tag"; } >"$out"
  verdict="$(tail -n 1 "$out")"
  target="$tag"
  if [[ "$verdict" == 迁移升级：按顺序先升\ * ]]; then target="${verdict#迁移升级：按顺序先升 }"; target="${target%%（*}"; fi
  cat -- "$out"; rm -f -- "$out"
  git tag -a "prod-start/${target}" -m "已交给升级：${HANDOFF_BY:-release.sh handoff}" "refs/tags/${target}^{commit}"
  if ! git push --quiet origin "refs/tags/prod-start/${target}"; then
    git tag -d "prod-start/${target}" >/dev/null 2>&1 || true
    echo "release: 推不上 prod-start/${target}：别的运行刚交了，等它" >&2
    exit 4
  fi
  echo "handoff ${target} $(git rev-parse "refs/tags/${target}^{commit}")"
}

# 升级有了结果要不要 notify_user：北京时间 23:00 到 08:00 顺利上线不推送（出事照推），打印一行
quiet() {
  if in_night "$NIGHT_QUIET_FROM"; then echo "通知：夜里，顺利上线不 notify_user，只在出事（回滚、交运维、退出码 2、3、复查告警）时发"
  else echo "通知：白天，顺利上线也 notify_user"; fi
}

# 改动的跟进线程与核验结果（xiaobai 12-12 定：外部 PR 与自己开发共用一条上线跟踪，不再手写名单）。都记在 origin 的
# 附注标签里，只追加、普通推送、不移动不删（不匹配 v*，不触发 workflow）：
#   track/<提交前 12 位>/<线程>      这个提交由这个线程跟到生产。外部 PR 的 squash 合并由 pr-intake 的 pr-merge.sh 登记，
#                                    原线程不可用时接手的线程再登记一个；最后登记的是现在的跟进线程，没有登记的看 Amp-Thread-ID 尾注
#   checked/<版本>/<线程>           这个线程在生产 <版本> 上核验过（上线时与 1 小时后两次，verify skill「合进 dev 之后」）
TID_RE='T-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}'
# 这以前的提交不查核验结果（这套记法之前的改动按旧做法跟过了）
TRACK_SINCE=1797048000
# 过了观察窗口（prod-guard/）多久还没有核验结果算缺：上线时一次、1 小时后一次，再留些余量；太久以前的不再报
VERIFY_AFTER=$((120 * 60))
VERIFY_WINDOW=$((7 * 24 * 3600))

# <提交全号> → 跟进过它的线程，一行一个，最后一行是现在的跟进线程（尾注在前，登记的按登记时间排在后）
owners_of() {
  git log -1 --format='%(trailers:key=Amp-Thread-ID,valueonly)' "$1" | grep -oE "$TID_RE" | head -n 1 || true
  git for-each-ref --sort=creatordate --format='%(refname:strip=4)' "refs/tags/track/${1:0:12}/" | grep -xE "$TID_RE" || true
}

# 节点按实际发布轮次交接，不改同一提交的面板负责人。旧轮次没有交接记录，沿用提交负责人。
verification_owner() {
  local ref subject
  if [ "$2" = pdnd ]; then
    ref="refs/tags/node/$3"
    if ! git show-ref --verify --quiet "$ref"; then ref="refs/tags/node-failed/$3"; fi
    subject=$(git for-each-ref --format='%(contents:subject)' "$ref") || return 1
    if [[ $subject =~ ^节点验收：($TID_RE)$ ]]; then echo "${BASH_REMATCH[1]}"; return; fi
  fi
  owners_of "$1" | tail -1
}
# 这个提交改了进发布包、会改变线上行为的东西（口径同 plan 的 NO_RELEASE_PATHS）
shipped_paths() {
  local commit="$1"; shift
  git diff-tree --no-commit-id --name-only -r "$commit" -- . "${NO_RELEASE_PATHS[@]}" "$@" || return 1
  git diff-tree --no-commit-id --name-only -r "$commit" -- "$ROUND_SCRIPT"
}
ships() { [ -n "$(shipped_paths "$1")" ]; }

# owners <旧> <新> [pdnd]：区间里每个提交一行「<提交前 12 位> <跟进线程>」，新的在前；没有线程又改了发布包的写 -，
# 只改说明、skill、测试、CI 又没有线程的不列
owners() {
  local paths=() c o
  [ "${3:-}" != pdnd ] || paths=(-- pdnd nodeapi ':(exclude)pdnd/tests' ':(exclude,glob)**/*_test.go' ':(exclude,glob)**/*.md')
  for c in $(git rev-list "$(git rev-parse --verify "$1^{commit}")..$(git rev-parse --verify "$2^{commit}")" "${paths[@]}"); do
    o="$(owners_of "$c" | tail -n 1)"
    if [ -n "$o" ]; then echo "${c:0:12} $o"; elif ships "$c"; then echo "${c:0:12} -"; fi
  done
}

# 核验结果按「提交、核验对象、实际生效的版本」分别记（12-12 定：同一线程核了一个提交，不能把同一版里它跟的别的提交也算上；
# 面板与节点各记各的）：checked/<提交前 12 位>/<对象>/<生效版本>/<序号>-<结果>
#   对象 panel：改了进面板发布包的东西（NO_RELEASE_PATHS 之外、pdnd/ 之外），生效版本是含它、有 prod/ 或 prod-guard/ 的版本
#   对象 pdnd：改了节点端（口径同节点端发版序号：pdnd nodeapi，去掉测试与说明），生效版本是含它、有 node/（收轮）的版本
#   结果：ok 已验证正常（唯一算通过的）、no-traffic 还没有有效业务、collect-failed 采集失败、minor-bug、severe-bug、
#   superseded 已被后续版本替代（要在替代它的版本上再核）。同一提交与对象的结果由 check_state 判定。
# 这套记法以前（CHECK_V2_SINCE）的提交按旧记法 checked/<版本>/<线程> 认面板一侧，节点一侧不查
CHECK_V2_SINCE=1797052000
CHECK_RESULTS='ok|no-traffic|collect-failed|minor-bug|severe-bug|superseded'
PDND_PATHS=(pdnd nodeapi ':(exclude)pdnd/tests' ':(exclude,glob)**/*_test.go' ':(exclude,glob)**/*.md')

# <提交全号> → 要核的对象，一行一个（panel、pdnd）；读不到就失败（不能当成「什么都没改」）
objects_of() {
  local p d
  p="$(shipped_paths "$1" ':(exclude)pdnd')" || return 1
  d="$(git diff-tree --no-commit-id --name-only -r "$1" -- "${PDND_PATHS[@]}")" || return 1
  [ -z "$p" ] || echo panel
  [ -z "$d" ] || echo pdnd
}

# <提交全号> <对象> → 按登记时间取结果。只有更晚的有效 ok 能解除已确认的故障。
check_state() {
  local records time record version='' last='' bug='' bug_time=0 bug_version=''
  records="$(git for-each-ref --sort=version:refname --sort=creatordate --format='%(creatordate:unix) %(refname:strip=5)' "refs/tags/checked/${1:0:12}/$2/")" || return 1
  if [[ $2 == panel && -n $records ]] && git show-ref --verify --quiet "refs/tags/follow/${1:0:12}"; then
    # 迟到的旧客户端也不能用普通回执覆盖新版。故障仍按时间保留。
    local newest
    newest=$(awk -F'[ /]' '{print $2}' <<<"$records" | sort -V | tail -1) || return 1
    records=$(awk -F'[ /]' -v v="$newest" '$2==v || $3 ~ /-bug$/' <<<"$records") || return 1
  fi
  while read -r time record; do
    [ -n "$record" ] || continue
    version=${record%/*}
    if [ "$2" = panel ] && grep -Fxq "prod-failed/$version" <<<"$failed"; then
      last='' # 回滚后重上必须重新核验
      continue
    fi
    last=${record##*/}
    last=${last#*-}
    case "$last" in
      severe-bug) bug=$last; bug_time=$time; bug_version=$version ;;
      minor-bug) if [ -z "$bug" ]; then bug=$last; bug_version=$version; fi; bug_time=$time ;;
      ok) if (( time > bug_time )); then bug=''; fi ;;
    esac
  done <<<"$records"
  printf '%s' "${bug:-$last}"
  if [ "${3:-}" = with-version ]; then
    if [ -n "$bug" ]; then version=$bug_version; fi
    printf ' %s' "$version"
  fi
}

# 旧记法：有跟进线程在一个含这个提交的生产版本上记过 checked/<版本>/<线程>
legacy_ok() {
  local o v
  for o in $(owners_of "$1"); do
    for v in $(git for-each-ref --format='%(refname)' 'refs/tags/checked/'); do
      [[ "$v" =~ ^refs/tags/checked/([^/]+)/T-[^/]+$ ]] || continue
      grep -Fxq "prod-failed/${BASH_REMATCH[1]}" <<<"$failed" && continue
      [ "${v##*/}" = "$o" ] && git merge-base --is-ancestor "$1" "$v^{commit}" && return 0
    done
  done
  return 1
}

# 一段区间（<旧版本> <新版本>）里要核 <对象> 的提交，按状态各打一行「<新版本> <提交前 12 位> <对象> <状态> <跟进线程或 ->」。
# 打了就 found=1。任何一步读不到都返回失败，由调用方当成核验程序出错（不能读不到就当核过了）
gaps_in() {
  local from="$1" to="$2" obj="$3" cs c ct objs st o
  cs="$(git rev-list --reverse "refs/tags/$from..refs/tags/$to")" || return 1
  for c in $cs; do
    ct="$(git log -1 --format=%ct "$c")" || return 1
    (( ct >= TRACK_SINCE )) || continue
    objs="$(objects_of "$c")" || return 1
    grep -qx "$obj" <<<"$objs" || continue
    # 新记法（verified）对所有提交都认：新记法之前提交、之后才上生产的，线程只能用 verified 记，旧记法已没有命令能写
    (( ct >= CHECK_V2_SINCE )) || [ "$obj" = panel ] || continue
    st="$(check_state "$c" "$obj")" || return 1
    case "$st" in ok|no-traffic) continue ;; esac
    (( ct >= CHECK_V2_SINCE )) || ! legacy_ok "$c" || continue
    st="${st:-missing}"
    o="$(verification_owner "$c" "$obj" "$to")" || return 1
    echo "$to ${c:0:12} $obj $st ${o:--}"; found=1
  done
}

# 一种对象生效过的版本里，过了 VERIFY_AFTER、没超过 VERIFY_WINDOW 的逐段查缺口（<对象>）。生效：panel 是有 prod/ 或
# prod-guard/ 的（取并集：升级线程打了 prod-guard/ 后断了、没补 prod/ 的也已在生产上），去掉有 prod-failed/ 的（回滚了），
# 时间取 prod-guard/，没有取 prod/；pdnd 是有 node/（收轮）的。回滚了的版本的提交并进下一个生效版本那一段
gaps_for() {
  local obj="$1" tags failed vs now prev="" v at
  now="$(date +%s)"
  if [ "$obj" = panel ]; then
    tags="$(git tag -l 'prod/*' 'prod-guard/*')" || return 1
    failed="$(git tag -l 'prod-failed/*')" || return 1
    vs="$(sed -E 's#^prod(-guard)?/##' <<<"$tags" | grep -vxF -f <(sed 's#^prod-failed/##' <<<"$failed"; echo '') | sort -uV)" || true
  else
    tags="$(git tag -l 'node/*')" || return 1
    vs="$(sed 's#^node/##' <<<"$tags" | sort -uV)"
  fi
  for v in $vs; do
    git rev-parse -q --verify "refs/tags/$v^{commit}" >/dev/null || return 1
    at=""
    if [ "$obj" = panel ]; then
      at="$(git for-each-ref --format='%(creatordate:unix)' "refs/tags/prod-guard/$v")" || return 1
      [ -n "$at" ] || at="$(git for-each-ref --format='%(creatordate:unix)' "refs/tags/prod/$v")" || return 1
    else
      at="$(git for-each-ref --format='%(creatordate:unix)' "refs/tags/node/$v")" || return 1
    fi
    if [ -n "$prev" ] && (( now - at >= VERIFY_AFTER && now - at <= VERIFY_WINDOW )); then
      gaps_in "$prev" "$v" "$obj" || return 1
    fi
    prev="$v"
  done
}

# unverified：超过 VERIFY_AFTER 仍需接手的每行「<生效版本> <提交前 12 位> <对象> <状态> <跟进线程或 ->」。
# 需要接手退出码 0，无须接手 3，读不到、算不出来一律 1（release-watch 重试并单独告警）。
unverified() {
  local found=0
  fetch || die "取不到 origin 的标签"
  read_snapshot
  local gaps
  gaps=$(gaps_for panel && gaps_for pdnd) || die '算核验缺口时出错'
  if [ -n "$gaps" ]; then echo "$gaps"; found=1; fi
  # main 上的 release-watch 只读 dev 脚本，按 sort -V 最后一行的首列给探测站去重。
  # 只在该工作流附加排序在 v* 之后的唤醒键，旧线程手工查 unverified 的五列不变。
  if [ "${GITHUB_WORKFLOW:-}" = 'Release watch' ]; then
    local jobs key
    shopt -s inherit_errexit
    jobs=$(pending)
    if [ -n "$jobs" ]; then
      key=$(printf '%s\n' "$jobs" "$gaps" | git hash-object --stdin)
      echo "zasync.$(( $(date +%s) / 7200 )).${key:0:12}"
      found=1
    fi
  fi
  (( found )) || idle "上线超过 $((VERIFY_AFTER / 60)) 分钟的改动无须接手（待自然验证不算通过）"
}

# 发布冻结（面板机报来升级暂停、回滚失败、程序故障，值班插件打 freeze/<版本>-<冻结号>，冻结号是面板机冻结记录的 id）：
# 打印挡住 <提交> 的那个被冻结版本，没有就空。被冻结的版本是 <提交> 的祖先（或就是它）才算挡。只看这一版最新的冻结：
# 放行证据是附注标签 unfreeze/<版本>-<同一冻结号>（deploy.sh freeze-clear 写），正文有 freeze-id=<冻结号>；说明第一行
# misjudge <理由> 任何版本都放行，fix <提交>、revert <提交> 只放行含那个提交的版本（修复版也含故障提交，照样能进）。
# 同一版解冻后再冻是新的冻结号，旧证据放不行
frozen() {
  local f fc t id u why c
  for f in $(git tag -l 'freeze/*' | sed 's#^freeze/##; s#-.*##' | sort -u); do
    fc="$(git rev-parse -q --verify "refs/tags/${f}^{commit}")" || continue
    git merge-base --is-ancestor "$fc" "$1" 2>/dev/null || continue
    t="$(git for-each-ref --sort=-creatordate --count=1 --format='%(refname:strip=2)' "refs/tags/freeze/${f}-*")"
    [ -n "$t" ] || continue
    id="${t#freeze/"${f}"-}"; u="refs/tags/unfreeze/${f}-${id}"
    if [ "$(git cat-file -t "$u" 2>/dev/null)" = tag ] \
      && git for-each-ref --format='%(contents:body)' "$u" | grep -qx "freeze-id=${id}"; then
      why="$(git for-each-ref --format='%(contents:subject)' "$u")"
      case "$why" in
        misjudge\ ?*) continue ;;
        fix\ * | revert\ *)
          c="$(git rev-parse -q --verify "${why#* }^{commit}" 2>/dev/null)" || c=""
          [ -n "$c" ] && git merge-base --is-ancestor "$c" "$1" 2>/dev/null && continue ;;
      esac
    fi
    echo "$f"; return 0
  done
}

# 这一版最后一次记的正常等待到什么时候（epoch，再加 30 分钟宽限）；没有记过是 0
waiting_until() {
  local w u
  w="$(git tag -l "prod-wait/$1-*" --sort=-v:refname | head -n 1)"
  [ -n "$w" ] || { echo 0; return 0; }
  u="$(git for-each-ref --format='%(contents:body)' "refs/tags/$w" | sed -n 's/^until=\([0-9]\{9,\}\)$/\1/p' | head -n 1)"
  echo $(( ${u:-0} > 0 ? u + 1800 : 0 ))
}

# 推一个只追加的记录标签（已在 origin 上就什么都不做）：<标签> <指向的提交> <说明>
push_record() {
  if [ -z "$(git ls-remote --tags origin "refs/tags/$1")" ]; then
    git rev-parse -q --verify "refs/tags/$1" >/dev/null || git tag -a "$1" -m "$3" "$2"
    git push -q origin "refs/tags/$1"
  fi
}
thread_arg() { printf '%s' "$1" | grep -oE "$TID_RE" | head -n 1 || true; }

# 先在面板机撤销原执行者，再用同一个下一号标签争认领。推送断线可重做，不能让旧计划复活。
retire_claim() {
  local v=$1 owner=$2
  [[ $v =~ ^v[0-9]+(\.[0-9]+)*$ && ( $owner == pull || $owner =~ ^${TID_RE}$ ) ]] || return 1
  SSH_AUTH_SOCK="${SSH_AUTH_SOCK_PROD:-$HOME/.ssh/prod/agent.sock}" ssh prod "bash -s -- $v $owner" <<'REMOTE'
set -euo pipefail
v=$1 owner=$2
cd /var/lib/pandora-upgrade
if [[ -d /var/lib/pandora-panel-pull ]]; then
  exec 8>/var/lib/pandora-panel-pull/lock
  flock -n 8
fi
exec 9>/run/pandora-upgrade.lock
flock -n 9
[[ ! -e freeze && ! -e journal && ! -e change-in-progress ]]
units=$(systemctl list-units --no-legend --no-pager --plain --state=activating,active,reloading,deactivating 'pandora-upgrade-*.service')
[[ -z $units ]]
cur=$(sed -n 's/^PANDORA_RELEASE_VERSION=//p' /opt/pandora/release.env)
[[ $cur =~ ^v[0-9]+(\.[0-9]+)*$ ]]
field() { sed -n "s/^$1=//p" result; }
[[ -s result ]]
target=$(field to)
status=$(field result)
[[ $(field action) =~ ^(install|upgrade)$ && $(field unit) =~ ^pandora-upgrade-[0-9]{8}T[0-9]{6}Z$ ]]
if [[ $target == "$v" ]]; then
  if [[ $status == ok && $cur == "$v" ]]; then echo completed; exit 0; fi
  [[ $status == refused && $(field from) == "$cur" ]]
else
  [[ $target == "$cur" && $status == ok ]]
  [[ ! -e /var/lib/pandora-panel-pull/$v/pending ]]
fi
[[ $cur != "$v" && $(printf '%s\n' "$cur" "$v" | sort -V | tail -1) == "$v" ]]
install -d -m 0700 retired
touch "retired/$v-$owner"
sync -f retired
echo retired
REMOTE
}

# 只扫描显式 follow 的新任务。用远端快照，避免上一次 push 失败留下的本地回执吞掉提醒。
delivery_snapshot() {
  delivery_refs="$(git ls-remote --refs --tags origin 'follow/*' 'after/*' 'partial/*' | cut -f2 | sed 's#^refs/tags/##')"
}

delivery_commit() {
  local c objects
  c="$(git rev-parse --verify --end-of-options "$1^{commit}")"
  git merge-base --is-ancestor "$c" origin/dev || die "$1 不在 dev"
  objects="$(objects_of "$c")"
  if [ -n "${2:-}" ]; then
    grep -Fxq -- "$2" <<<"$objects" || die "提交没有这个核验对象"
  fi
  echo "$c"
}

# 按提交和对象等全部依赖。回执绑定这一次的核验记录，依赖回滚重验后会生成新编号。
resume_token() {
  local key="$1/$2" edge dep obj state evidence='' digest failed=''
  while read -r edge; do
    [[ $edge == "after/$key/"* ]] || continue
    obj=${edge##*/}; dep=${edge%/*}; dep=${dep##*/}
    [[ $dep =~ ^[0-9a-f]{12}$ && $obj =~ ^(panel|pdnd)$ ]] || die '依赖记录无效'
    failed=''; if [ "$obj" = panel ]; then failed=$rollbacks; fi
    state="$(check_state "$dep" "$obj")"
    [ "$state" = ok ] || return 0
    evidence+="$edge:$(git for-each-ref --format='%(objectname)' "refs/tags/checked/$dep/$obj/")"
  done <<<"$delivery_refs"
  [ -n "$evidence" ] || return 0
  digest=$(git hash-object --stdin <<<"$evidence")
  echo "resume-${digest:0:16}"
}

# 登记时只保留约定的接口模板、任务或线路的摘要。用最新核验标签对象作为等待编号，重核即失效。
sample_waits() {
  local rows ref id at result owner key rest short obj ver failed rollbacks
  rollbacks=$(git tag -l 'prod-failed/*')
  rows=$(git for-each-ref --sort=version:refname --sort=creatordate \
    --format='%(refname:strip=3) %(objectname) %(creatordate:unix) %(contents:subject)' refs/tags/checked/ |
    awk -F/ 'NF>=4 {latest[$1 FS $2 FS ($2=="panel" ? $3 : "")]=$0} END {for (i in latest) print latest[i]}' | sort)
  while read -r ref id at result owner key rest; do
    [[ $result == no-traffic && $key =~ ^sample-[0-9a-f]{16}$ && $at =~ ^[0-9]{10}$ ]] || continue
    IFS=/ read -r short obj ver _ <<<"$ref"
    [[ $short =~ ^[0-9a-f]{12}$ && $obj =~ ^(panel|pdnd)$ && $ver =~ ^[a-zA-Z0-9.]{1,40}$ ]] || continue
    grep -Fxq "follow/$short" <<<"$delivery_refs" || continue
    failed=''
    if [ "$obj" = panel ]; then
      failed=$rollbacks
      [ "$(check_state "$short" panel with-version)" = "no-traffic $ver" ] || continue
    else
      [ "$(check_state "$short" "$obj")" = no-traffic ] || continue
    fi
    if [ -z "${1:-}" ]; then
      echo "${id:0:16}.${key#sample-}.$at"
    elif [ "${id:0:16}" = "$1" ]; then
      owner=$(verification_owner "$short" "$obj" "$ver")
      echo "$ver $short $obj sample.$1 ${owner:--}"
    fi
  done <<<"$rows"
}

# 每条面板跟进只显示一次，版本取实际核验版本，未核验时取首次有效上线。
# 交接与认领不足以证明上线。待样本单列，不占漏回执队列，也不随原线程消失。
panel_versions() {
  awk -F/ '$1=="prod-failed" {bad[$2]=1} $1=="prod" || $1=="prod-guard" {seen[$2]=1}
    END {for (v in seen) if (!bad[v]) print v}' | sort -V
}

panel_status() {
  local c objects tags failed v owner state last registration=untracked
  [ $# = 1 ] && [[ $1 =~ ^[0-9a-f]{7,40}$ ]] || die '用法：panel-status <dev 提交 SHA>'
  c=$(delivery_commit "$1")
  objects=$(objects_of "$c")
  if [ -z "$objects" ]; then echo 'no-release - - - - -'; return; fi
  if [ "$objects" = pdnd ]; then echo 'node-only - - - - -'; return; fi
  read_snapshot
  if grep -Fxq "follow/${c:0:12}" <<<"$delivery_refs"; then
    [ "$(git rev-parse "refs/tags/follow/${c:0:12}^{commit}")" = "$c" ] || die '跟进记录无效'
    registration=follow
  fi
  tags=$(git tag --contains "$c" -l 'prod/*' 'prod-start/*' 'prod-failed/*' 'prod-guard/*')
  owner=$(verification_owner "$c" panel -)
  v=$(panel_versions <<<"$tags" | tail -1)
  if [ -z "$v" ]; then
    v=$(awk -F/ 'NF==2 {print $2}' <<<"$tags" | sort -V | tail -1)
    state=waiting
    if grep -Fxq "prod-failed/$v" <<<"$tags"; then state=failed; fi
    echo "$state ${v:--} missing - ${owner:--} $registration"
    return
  fi
  failed=$(git tag -l 'prod-failed/*')
  state=$(check_state "$c" panel with-version)
  last=${state#* }; state=${state%% *}
  if [ -z "$state" ]; then last=-
  else
    [[ $state =~ ^($CHECK_RESULTS)$ ]] && grep -Fxq -e "prod/$last" -e "prod-guard/$last" <<<"$tags" || die '面板回执无效'
  fi
  echo "online $v ${state:-missing} $last ${owner:--} $registration"
}

panel_receipts() {
  local entries tag c short objects tags failed v first last state
  failed=$(git tag -l 'prod-failed/*')
  entries=$(git for-each-ref --format='%(refname:strip=2) %(*objectname)' refs/tags/follow/)
  while read -r tag c; do
    [ -n "$tag" ] || continue
    grep -Fxq "$tag" <<<"$delivery_refs" || continue
    short=${c:0:12}; [[ $tag == "follow/$short" && $c =~ ^[0-9a-f]{40}$ ]] || die '跟进记录无效'
    objects=$(objects_of "$c")
    grep -Fxq panel <<<"$objects" || continue
    tags=$(git tag --contains "$c" -l 'prod/*' 'prod-start/*' 'prod-failed/*' 'prod-guard/*')
    first=$(panel_versions <<<"$tags" | sed -n '1p')
    if [ -z "$first" ]; then
      v=$(awk -F/ 'NF==2 {print $2}' <<<"$tags" | sort -V | tail -1)
      [[ ${v:--} =~ ^([a-zA-Z0-9.]{1,40}|-)$ ]] || die '交接版本无效'
      if grep -Fxq "prod-failed/$v" <<<"$failed"; then
        echo "$v $short failed invalid pending"
      else
        echo "${v:--} $short unknown missing pending"
      fi
      continue
    fi
    [[ $first =~ ^[a-zA-Z0-9.]{1,40}$ ]] || die '生效版本无效'
    state=$(check_state "$c" panel with-version)
    last=${state#* }; state=${state%% *}
    if [ -z "$state" ]; then
      echo "$first $short online missing pending"
      continue
    fi
    [[ $state =~ ^($CHECK_RESULTS)$ && $last =~ ^[a-zA-Z0-9.]{1,40}$ ]] || die '回执无效'
    grep -Fxq -e "prod/$last" -e "prod-guard/$last" <<<"$tags" || die '回执缺上线记录'
    echo "$last $short online received $state"
  done <<<"$entries"
}

pending() {
  local entries tag c short objects obj failed tags v at state token owner now rollbacks
  now=$(date +%s); rollbacks=$(git tag -l 'prod-failed/*')
  entries=$(git for-each-ref --format='%(refname:strip=2) %(*objectname)' refs/tags/follow/)
  while read -r tag c; do
    [ -n "$tag" ] || continue
    grep -Fxq "$tag" <<<"$delivery_refs" || continue
    short=${c:0:12}; [[ $tag == "follow/$short" && $c =~ ^[0-9a-f]{40}$ ]] || die '跟进记录无效'
    objects=$(objects_of "$c")
    for obj in $objects; do
      failed=''; if [ "$obj" = panel ]; then failed=$rollbacks; fi
      state=$(check_state "$c" "$obj")
      [ "$state" != ok ] || continue
      token=$(resume_token "$short" "$obj")
      if [ -z "$token" ] && [ -n "$state" ]; then continue; fi
      if [ "$obj" = panel ]; then
        tags=$(git tag --contains "$c" -l 'prod/*' 'prod-guard/*' --sort=-version:refname)
      else
        tags=$(git tag --contains "$c" -l 'node/*' 'node-failed/*' --sort=-version:refname)
      fi
      # 同版收轮优先于停轮，面板在守护期就能核验。只针对最近的有效版本。
      v=$(awk -F/ 'NR==FNR {bad[$2]=1; next} NF==2 && !($2 in bad) {print $2}' \
        <(printf '%s\n' "$failed") - <<<"$tags" | sort -V | tail -1)
      [ -n "$v" ] || continue
      [[ $v =~ ^[a-zA-Z0-9.]{1,40}$ ]] || die '生效版本无效'
      if [ "$obj" = pdnd ] && ! grep -Fxq "node/$v" <<<"$tags"; then
        grep -Fxq "partial/$short/$v" <<<"$delivery_refs" && continue
        state=partial; tag="node-failed/$v"
      elif [ -n "$token" ]; then
        local subjects
        subjects=$(git for-each-ref --format='%(refname:strip=5) %(contents:subject)' "refs/tags/checked/$short/$obj/")
        if awk -v token="$token" -v failed="$failed" '
          BEGIN {split(failed, names, "\n"); for (i in names) bad[names[i]]=1}
          $4 == token {split($1, path, "/"); if (!("prod-failed/" path[1] in bad)) seen=1}
          END {exit !seen}' <<<"$subjects"; then continue; fi
        state=$token
      else
        [ -z "$state" ] || continue
        state=missing; tag="node/$v"
        if [ "$obj" = panel ]; then
          tag="prod/$v"; if grep -Fxq "prod-guard/$v" <<<"$tags"; then tag="prod-guard/$v"; fi
        fi
      fi
      if [[ $state != resume-* ]]; then
        at=$(git for-each-ref --format='%(creatordate:unix)' "refs/tags/$tag")
        (( now - at >= VERIFY_AFTER )) || continue
      fi
      owner=$(verification_owner "$c" "$obj" "$v")
      echo "$v $short $obj $state ${owner:--}"
    done
  done <<<"$entries"
}

# 查询只认 origin 的标签对象。用独立引用库共享已取回的对象，不删除工作区里未推的标签。
read_snapshot() {
  local refs objects
  refs=$(git ls-remote --refs --tags origin)
  objects=$(git rev-parse --path-format=absolute --git-path objects)
  snapshot_dir=$(mktemp -d)
  trap 'rm -rf -- "$snapshot_dir"' EXIT
  git init -q --bare "$snapshot_dir"
  export GIT_DIR="$snapshot_dir" GIT_ALTERNATE_OBJECT_DIRECTORIES="$objects"
  awk 'NF {print "create",$2,$1}' <<<"$refs" | git update-ref --stdin
  delivery_refs=$(git for-each-ref --format='%(refname:strip=2)' refs/tags/follow/ refs/tags/partial/ refs/tags/after/)
}

delivery() {
  local cmd=$1 c short dep tag rollbacks n jobs
  shopt -s inherit_errexit
  shift; fetch
  if [ "$cmd" = panel-status ]; then panel_status "$@"; return; fi
  case "$cmd" in panel-receipts|pending|samples) read_snapshot ;; *) delivery_snapshot ;; esac
  if [ "$cmd" = panel-receipts ]; then panel_receipts; return; fi
  if [ "$cmd" = samples ]; then
    if [ $# = 0 ]; then sample_waits; return; fi
    [[ $1 =~ ^[0-9a-f]{16}$ ]] || die '等待编号无效'
    jobs=$(sample_waits "$1"); [ -n "$jobs" ] || exit 3
    echo "$jobs"; return
  fi
  if [ "$cmd" = pending ]; then
    jobs=$(pending); [ -n "$jobs" ] || exit 3
    echo "$jobs"; return
  fi
  [ $# -ge 1 ] || die '缺少提交'
  c=$(delivery_commit "$1"); short=${c:0:12}
  if [ "$cmd" = follow ]; then
    local objects
    objects=$(objects_of "$c"); [ -n "$objects" ] || return 0
    push_record "follow/$short" "$c" '异步交付'; return
  fi
  grep -Fxq "follow/$short" <<<"$delivery_refs" || die '未登记异步交付'
  case "$cmd" in
    after)
      [ $# = 4 ] || die 'after <提交> <对象> <依赖提交> <依赖对象>'
      delivery_commit "$c" "$2" >/dev/null
      dep=$(delivery_commit "$3" "$4")
      git merge-base --is-ancestor "$c" "$dep" && [ "$dep" != "$c" ] || die '只等后续修复，不能成环'
      tag="after/$short/$2/${dep:0:12}/$4" ;;
    partial)
      [ $# = 6 ] && [[ $2 =~ ^[a-zA-Z0-9.]{1,40}$ ]] || die 'partial <提交> <版本> <总数> <仍新版> <退回> <未升>'
      delivery_commit "$c" pdnd >/dev/null
      git merge-base --is-ancestor "$c" "refs/tags/node-failed/$2^{commit}" || die '没有含该提交的停轮记录'
      [ -z "$(git tag -l "node/$2")" ] || die '已收轮，走 verified'
      for n in "${@:3}"; do [[ $n =~ ^(0|[1-9][0-9]{0,8})$ ]] || die '数量无效'; done
      (( $3 > 0 && $3 == $4 + $5 + $6 )) || die '数量不符'
      tag="partial/$short/$2" ;;
  esac
  push_record "$tag" "$c" "$tag"
}

# quiet 不连 GitHub 也能答
case "${1:-}" in quiet | production-base | production-binary-base) ;; *) init_repo ;; esac
case "${1:-}" in
  production-base) production_base ;;
  production-binary-base) production_binary_base ;;
  predicted-base) if [[ ${2:-} == --pending ]]; then set -- "$1" HEAD --pending; fi
    [[ ${3:-} == '' || $3 == --pending ]] || die "用法：release.sh predicted-base [<提交>] [--pending]"
    predicted_base "$(git rev-parse --verify "${2:-HEAD}^{commit}")" "${3:-}" ;;
  follow|after|partial|pending|samples|panel-receipts|panel-status) delivery "$@" ;;
  plan) shift; plan "$@" ;;
  version)
    [ $# -eq 2 ] || die "用法：release.sh version <提交>"
    v="$(remote_versions "$(git rev-parse --verify "$2^{commit}")")"
    [ -n "$v" ] || idle "origin 上没有指向 ${2} 的 v* 标签"
    printf '%s\n' "$v" ;;
  quiet) quiet ;;
  handoff) handoff ;;
  claim)
    # 认领升级这一版（xiaobai 12-12 定：升级状态按版本记在标签里，不靠插件宿主的本地文件）：prod-claim/<版本>-<n>，说明写线程。
    # 升级线程开工第一步认领：已有人认领退出码 4（打印是谁），已有结果 3。接手线程带 --takeover 认领下一号：只有 prod/、
    # prod-failed/ 算完。线程退出由运维核实到具体认领号，拉取任务由面板机上的锁与记录核实。
    [ $# -eq 3 ] || { [ $# -eq 4 ] && [ "$4" = --takeover ]; } || die "用法：release.sh claim <版本> <线程> [--takeover]"
    t="$(thread_arg "$3")"; [ -n "$t" ] || die "线程要写成 T-… 或线程链接"
    fetch
    git rev-parse -q --verify "refs/tags/$2^{commit}" >/dev/null || die "没有标签 $2"
    # 同一线程再认领同一版是幂等的（接手线程先 --takeover，再照常规流程 claim 一次）：已是最后一个认领者就直接成功，
    # 只有终局（prod/、prod-failed/）才停；过了观察窗口的 prod-guard/ 不挡自己，接着核实结局
    last="$(git tag -l "prod-claim/$2-*" --sort=-v:refname | head -n 1)"
    if [ -n "$last" ] && [ "$(git for-each-ref --format='%(contents:subject)' "refs/tags/$last")" = "认领升级：$t" ]; then
      done_tag="$(git tag -l "prod/$2" "prod-failed/$2" | head -n 1)"
      [ -z "$done_tag" ] || idle "$2 已有结果标签 ${done_tag}"
      echo "claim ${last#refs/tags/} $t"; exit 0
    fi
    if [ "${4:-}" = --takeover ]; then done_tag="$(git tag -l "prod/$2" "prod-failed/$2" | head -n 1)"
    else done_tag="$(git tag -l "prod/$2" "prod-guard/$2" "prod-failed/$2" | head -n 1)"; fi
    [ -z "$done_tag" ] || idle "$2 已有结果标签 ${done_tag}"
    f="$(frozen "$(git rev-parse "refs/tags/$2^{commit}")")"
    [ -z "$f" ] || idle "发布冻结：${f}（freeze/${f}-<冻结号>，没有放行它的 unfreeze/${f}-<冻结号>），$2 含它，不认领"
    n=0
    if [[ -n $last ]]; then
      n=${last##*-}
      [[ $n =~ ^[1-9][0-9]{0,8}$ ]] || die "认领序号不合法"
      w="$(waiting_until "$2")"
      subject=$(git for-each-ref --format='%(contents:subject)' "refs/tags/$last")
      owner=${subject#认领升级：}
      if [[ $subject == 'panel-pull-v1 '* && $last == "prod-claim/$2-1" ]]; then owner=pull; fi
      if [[ ${4:-} != --takeover || $w -gt $(date +%s) || ( $owner != pull && ${PANDORA_STOPPED_CLAIM:-} != "$last" ) ]]; then
        [ "$w" -le "$(date +%s)" ] || echo "release: $2 在正常等待，到 $(date -d "@$w" -Iseconds) 之前不接手" >&2
        echo "release: $2 已有线程认领：$(git for-each-ref --format='%(contents:subject)' "refs/tags/$last")" >&2; exit 4
      fi
      verdict=$(retire_claim "$2" "$owner") || verdict=unknown
      case $verdict in
        completed) idle "$2 已升级成功，只补结果标签，不重复部署" ;;
        retired) ;;
        *) echo "release: 未确认 $last 可安全接手，查升级单元、冻结和续做记录" >&2; exit 4 ;;
      esac
    fi
    c="prod-claim/$2-$((n + 1))"
    git tag -a "$c" -m "认领升级：$t" "refs/tags/$2^{commit}"
    if ! git push -q origin "refs/tags/$c"; then
      git tag -d "$c" >/dev/null 2>&1 || true
      [ -n "$(git ls-remote --tags origin "refs/tags/$c")" ] || die "推不上 ${c}（不是别人抢先，是推送出错）"
      echo "release: 推不上 ${c}：别的线程刚认领了" >&2; exit 4
    fi
    echo "claim $c $t" ;;
  frozen)
    # 只读：<版本> 被发布冻结挡住就打印挡它的版本、退出码 0；没被挡 3（判据见 frozen()）。release-watch 与出计划用
    [ $# -eq 2 ] || die "用法：release.sh frozen <版本>"
    fetch
    c="$(git rev-parse -q --verify "refs/tags/$2^{commit}")" || die "没有标签 $2"
    f="$(frozen "$c")"; [ -n "$f" ] || idle "$2 没被冻结挡住"
    echo "$f" ;;
  wait)
    # 升级线程正常等待时记一笔（xiaobai 12-12 定：守护期、等别的变更释放、计划里的暂停，都不是卡住）：
    # prod-wait/<版本>-<n>，说明第一行「等待：<原因>」，后面 until=<epoch> 与 thread=<线程>。只有这一版现在的认领者能记，
    # 最多记 24 小时以后。release-watch 与 claim --takeover 在 until 加 30 分钟之前都不把它当卡住
    [ $# -eq 5 ] || die "用法：release.sh wait <版本> <线程> <原因> <恢复时刻（date -d 认得的，如 08:05、+25 minutes）>"
    t="$(thread_arg "$3")"; [ -n "$t" ] || die "线程要写成 T-… 或线程链接"
    [[ "$4" != *$'\n'* ]] && [ -n "$4" ] || die "原因写一行"
    until="$(TZ=Asia/Shanghai date -d "$5" +%s 2>/dev/null)" || die "认不出恢复时刻：$5"
    now="$(date +%s)"
    [ "$until" -gt "$now" ] && [ $((until - now)) -le 86400 ] || die "恢复时刻要在现在到 24 小时以内：$5"
    fetch
    last="$(git tag -l "prod-claim/$2-*" --sort=-v:refname | head -n 1)"
    [ -n "$last" ] && [ "$(git for-each-ref --format='%(contents:subject)' "refs/tags/$last")" = "认领升级：$t" ] \
      || die "$2 现在的认领者不是 $t，不能替它记等待"
    n="$(git tag -l "prod-wait/$2-*" | wc -l)"
    push_record "prod-wait/$2-$((n + 1))" "refs/tags/$2^{commit}" "等待：$4

until=$until
thread=$t" || die "推不上 prod-wait/$2-$((n + 1))"
    echo "wait $2 $(date -d "@$until" -Iseconds) $t" ;;
  auto)
    # 自动发版开着没有（release skill「自动发版的开关」）：dev 上 .github/auto-release.env 写 AUTO_RELEASE=on，
    # 且 main 上已有 auto-release.yml（workflow_run 与定时只跑默认分支上的那份）。开着退出码 0，关着 3
    fetch
    if git show origin/dev:.github/auto-release.env 2>/dev/null | grep -qx 'AUTO_RELEASE=on' \
      && git cat-file -e origin/main:.github/workflows/auto-release.yml 2>/dev/null; then echo "自动发版：开着（GitHub Actions 发版与交升级）"
    else idle "自动发版：关着（照 release skill「发版运行」）"; fi ;;
  diff)
    [ $# -eq 3 ] || die "用法：release.sh diff <生产当前版本> <要升级到的版本>"
    fetch
    echo "== 升级生产：$2 → $3 =="
    summary "$(git rev-parse --verify "refs/tags/$2^{commit}")" "$(git rev-parse --verify "refs/tags/$3^{commit}")"
    migration_verdict "$2" "$3" ;;
  ship) shift; ship "$@" ;;
  threads)
    # 第 4 个参数 pdnd：只看改了节点端的提交（口径与节点端发版序号、release skill 第 4 节「叫醒一轮」相同），节点轮次通知用
    [ $# -eq 3 ] || { [ $# -eq 4 ] && [ "$4" = pdnd ]; } || die "用法：release.sh threads <旧版本> <新版本> [pdnd]"
    fetch
    owners "refs/tags/$2" "refs/tags/$3" "${4:-}" | awk '$2 != "-" && !seen[$2]++ { print $2 }' ;;
  owners)
    [ $# -eq 3 ] || { [ $# -eq 4 ] && [ "$4" = pdnd ]; } || die "用法：release.sh owners <旧> <新> [pdnd]"
    fetch
    owners "$2" "$3" "${4:-}" ;;
  unverified) unverified ;;
  track)
    [ $# -eq 4 ] || die "用法：release.sh track <提交> <线程> <一句原因>"
    t="$(thread_arg "$3")"; [ -n "$t" ] || die "线程要写成 T-… 或线程链接"
    fetch
    sha="$(git rev-parse --verify "$2^{commit}")"
    git merge-base --is-ancestor "$sha" origin/dev || die "$2 不在 origin/dev 上"
    push_record "track/${sha:0:12}/$t" "$sha" "跟进线程：$t（$4）"
    echo "track ${sha:0:12} $t" ;;
  verified)
    # verified <提交> <panel|pdnd> <生效版本> <结果> <线程> <一句说明>：一个提交、一种对象、一个生效版本记一条
    [ $# -eq 7 ] || [ $# -eq 8 ] || die "用法：release.sh verified <提交> <panel|pdnd> <生效版本> <${CHECK_RESULTS//|/|}> <线程> <一句说明> [恢复编号]"
    obj="$3" ver="$4" res="$5"
    t="$(thread_arg "$6")"; [ -n "$t" ] || die "线程要写成 T-… 或线程链接"
    [[ "$res" =~ ^($CHECK_RESULTS)$ ]] || die "结果只认 ${CHECK_RESULTS//|/、}：$res"
    [ -n "$7" ] && [ "${#7}" -le 300 ] || die "说明要一句话（300 字以内）"
    fetch
    sha="$(git rev-parse --verify "$2^{commit}")"
    vc="$(git rev-parse -q --verify "refs/tags/$ver^{commit}")" || die "没有版本标签 $ver"
    git merge-base --is-ancestor "$sha" "$vc" || die "$ver 不含 ${sha:0:12}：生效版本要写含这个提交的那一版"
    objs="$(objects_of "$sha")" || die "读不到 ${sha:0:12} 改了什么"
    grep -qx "$obj" <<<"$objs" || die "${sha:0:12} 没有要核的 $obj 改动（要核的：$(paste -sd, - <<<"${objs:-无}")）"
    case "$obj" in
      panel)
        [ -n "$(git tag -l "prod/$ver" "prod-guard/$ver")" ] || die "$ver 没在生产面板上生效过（没有 prod/、prod-guard/）"
        [ -z "$(git tag -l "prod-failed/$ver")" ] || die "$ver 已失败或回滚，不能登记面板核验"
        if git show-ref --verify --quiet "refs/tags/follow/${sha:0:12}"; then
          owner=$(verification_owner "$sha" panel "$ver")
          [[ -z $owner || $t == "$owner" ]] || die '跟进线程已变化，请重新核对负责人'
          failed=$(git tag -l 'prod-failed/*')
          previous=$(check_state "$sha" panel with-version)
          if [[ $previous != ' '* && ${previous#* } != "$ver" && $res != *-bug ]]; then
            newest=$(printf '%s\n' "${previous#* }" "$ver" | sort -V | tail -1)
            [[ $newest == "$ver" ]] || die '已有更新版本的核验，请重查'
          fi
          if [[ $previous == "ok $ver" && $res == no-traffic ]]; then die '已有真实样本，不能退回待样本'; fi
        fi ;;
      pdnd) [ -n "$(git tag -l "node/$ver")" ] || die "$ver 的节点端还没收轮（没有 node/$ver），节点上没生效" ;;
    esac
    marker=${8:-}
    if [[ $marker == sample ]]; then
      [ "$res" = no-traffic ] || die '只对待自然验证登记样本'
      delivery_snapshot
      grep -Fxq "follow/${sha:0:12}" <<<"$delivery_refs" || die '只跟踪已登记的新任务'
      IFS= read -r condition || die '从标准输入读一行样本条件'
      [[ $condition =~ ^task:[a-z0-9_:.-]+$ || $condition =~ ^route:[A-Z]+:/(v1/|:)[a-zA-Z0-9_:/.-]+$ || $condition =~ ^node:[^[:cntrl:]]+$ ]] || die '样本条件无效'
      digest=$(printf '%s' "$condition" | sha256sum)
      marker=sample-${digest:0:16}
    elif [ $# = 8 ]; then
      shopt -s inherit_errexit
      delivery_snapshot
      jobs=$(pending)
      [[ $8 =~ ^resume-[0-9a-f]{16}$ ]] && grep -Fxq "$ver ${sha:0:12} $obj $8 $t" <<<"$jobs" || die '恢复任务已变化，请重查 pending'
    fi
    n="$(git tag -l "checked/${sha:0:12}/$obj/$ver/*" | wc -l)"
    tag="checked/${sha:0:12}/$obj/$ver/$((n + 1))-$res"
    push_record "$tag" "$sha" "$res $t${marker:+ $marker}
$7"
    echo "verified ${sha:0:12} $obj $ver $res $t"
    if [[ $marker == sample-* ]]; then
      echo wait-sample
    elif [ "$res" = no-traffic ]; then
      # 换版、换跟进线程都不重新给复查次数。回滚后首次重核仍由 check_state 保证。
      versions="$(git tag -l "checked/${sha:0:12}/$obj/*/*-no-traffic" --format='%(refname:strip=5)')"
      count=0
      while read -r entry; do
        if [ "$obj" = panel ] && git show-ref --verify --quiet "refs/tags/prod-failed/${entry%/*}"; then continue; fi
        count=$((count + 1))
      done <<<"$versions"
      if [ "$count" -eq 1 ]; then echo retry-once; else echo stop; fi
    fi ;;
  *) sed -n '2,44p' "$0" >&2; exit 64 ;;
esac
