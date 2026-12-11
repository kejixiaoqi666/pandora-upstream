#!/usr/bin/env bash
# 发版用的三条命令（release skill）：
#
#   release.sh plan [提交]        只读。挑要发的提交：不给就从 dev 最新的推送头往回找第一个能过绿灯闸的
#                                 （与 release.yml 的 preflight 跑同一个 .github/scripts/release-gate.sh，不等没跑完的 run）；
#                                 上个 Release 以来只改了说明、skill、测试、CI 的（NO_RELEASE_PATHS）当没有新东西（退出码 3）；
#                                 算下一个版本号，列出要发的提交、新迁移、生产上走 upgrade 还是 install、守护期哪一档、DB-IP 钉，
#                                 打印一页摘要。最后一行是 `ship <提交> <版本>`，原样交给下一步。
#                                 同一时间只有一版在路上（用户 2026-12-10 定）：最新的 Release 还没有 prod/、prod-guard/、
#                                 prod-failed/ 标签（出了包、还没升到生产或还在观察窗口里），或已推了更新的 v* 标签、
#                                 release.yml 还在出包时退出码 4「已排队」，什么都不发；
#                                 那一版有了结果后再 plan，这段时间合进来的提交一起进下一版。
#   release.sh ship <提交> <版本> 用户点过头之后：再过一次绿灯闸，推之前再判一次「已排队」（是就退出码 4、什么都不推），
#                                 main 快进到这个提交、推附注标签（一次原子推送），
#                                 打印 release.yml 这次 run 的地址与 id。不签名、不建 Release，那些由 release.yml 做。
#   release.sh diff <旧版本> <新版本>  只读。两个已发布版本之间的提交、新迁移、生产走 upgrade 还是 install，
#                                 升级生产前的摘要（旧版本取 prod-ops 的 deploy.sh status），最后一行「迁移升级：」说带迁移的版本
#                                 怎么升（见 migration_verdict）。
#   release.sh threads <旧版本> <新版本>  只读。两个版本之间的提交带的 Amp-Thread-ID 尾注，去重后每行一个线程 ID（T-…），
#                                 发版流水线升级成功或失败后按它通知做这些改动的线程（release skill 第 3 节）。
#                                 带 pdnd 时只看改了节点端的提交：节点轮次收轮或被停时按它通知改动的线程（release skill 第 4 节）。
#
# 要 gh 已登录（读 Actions、推 main 与标签）、origin 是 GitHub 上的本仓库。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
repo="$(gh repo view --json nameWithOwner --jq .nameWithOwner)"
export GITHUB_REPOSITORY="$repo"

die() { echo "release: $*" >&2; exit 1; }
# 没有新东西可发：退出码 3，与出错（1）分开，定时任务据此只回一行
idle() { echo "release: $*" >&2; exit 3; }

# 改了这些不出 Release：不进发布包、不改线上行为（plan 用）。.github 里出包用到的两个文件
# （release.yml 与它写进发布包回滚结论的 rollback-compat.sh）另算，改了照样出
NO_RELEASE_PATHS=(
  ':(exclude)docs' ':(exclude).agents' ':(exclude).github' ':(exclude).githooks' ':(exclude).amp'
  ':(exclude)tests' ':(exclude)tools' ':(exclude)panel/tests' ':(exclude)pdnd/tests' ':(exclude)panel/frontend/tests'
  ':(exclude,glob)*.md' ':(exclude,glob)**/AGENTS.md' ':(exclude,glob)**/README.md'
  ':(exclude,glob)**/*_test.go' ':(exclude,glob)**/*_test.sh' ':(exclude,glob)**/*.test.ts' ':(exclude,glob)**/*.test.tsx'
  ':(exclude).gitleaks.toml' ':(exclude).git-blame-ignore-revs' ':(exclude).gitignore'
)
RELEASE_CI_PATHS=(.github/workflows/release.yml .github/scripts/rollback-compat.sh)

# 守护期分三档（用户 2026-12-11 定，为缩短两版间隔），按这一版改到的、进发布包的路径机械判定（summary 用）：
#   满守 25 分钟：碰到下面任何一条，或走 install，或改了 RELEASE_CI_PATHS；
#   不守：只改了 panel/frontend（只有嵌进程序的页面变了，守护期的判据看不出页面坏没坏）；
#   短守 10 分钟：其余。
# panel/internal/module 下每个模块都要归进 GUARD_FULL_MODULES 或 GUARD_SHORT_MODULES（新增模块时归档，审查时查，
# 见根 AGENTS.md「照样板做」与 reviewing-changes skill）；没归档的按满守算，新的钱或认证模块不会默认落到短守
GUARD_FULL_MODULES=(
  node fleet usage security                                              # 节点端与节点通道（security 的节点防御经通道下发）
  auth identity idempotency                                              # 认证与会话、幂等缓存
  payment order ledger commission giftcard promo reseller catalog        # 钱
)
GUARD_SHORT_MODULES=(access appearance audit clientlog content notify realtime report settings subscription support webhook)
GUARD_FULL_PATHS=(
  panel/db pdnd nodeapi proto                                            # 迁移、节点端
  panel/internal/pkg/authn panel/internal/pkg/jwtx panel/internal/pkg/crypto panel/internal/pkg/ratelimit   # 认证
  panel/internal/pkg/money panel/internal/pkg/db panel/internal/pkg/tx panel/internal/pkg/redisx          # 钱与它的库底座
  panel/go.mod panel/go.sum                                              # 依赖升级
)

fetch() {
  if [ "$(git rev-parse --is-shallow-repository)" = true ]; then git fetch --quiet --unshallow origin; fi
  git fetch --quiet --tags origin '+refs/heads/dev:refs/remotes/origin/dev' '+refs/heads/main:refs/remotes/origin/main'
}

# 跑绿灯闸，不等；过了返回 0，没过把原因写到 stdout
gate() {
  local out
  if out="$(GATE_WAIT_SECONDS=0 bash .github/scripts/release-gate.sh "$1" 2>&1)"; then return 0; fi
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
  count="$(git rev-list --count "${base}..${sha}")"
  migs="$(git diff --name-only --diff-filter=A "${base}" "${sha}" -- ':(glob)panel/db/migrations/*.sql' | sed 's#.*/##')"
  install="$(git diff --name-only "${base}" "${sha}" -- panel/deploy/systemd panel/deploy/install.sh panel/deploy/install-lib.sh \
    panel/deploy/platform.sh panel/deploy/public-base-url.sh panel/deploy/nginx-pandora.conf panel/deploy/render-nginx.sh \
    panel/deploy/postgresql-pandora.conf panel/deploy/logrotate-pandora)"
  geo="$(git diff "${base}" "${sha}" -- panel/deploy/build-release.sh | grep -E '^[-+]GEOIP_V[46]_' || true)"
  echo "内容：${count} 个提交"
  git log -n 30 --no-merges --format='  - %s' "${base}..${sha}"
  [ "$count" -le 30 ] || echo "  …（另有 $((count - 30)) 个）"
  if [ -n "$migs" ]; then echo "新迁移："; sed 's/^/  - /' <<<"$migs"; else echo "新迁移：无"; fi
  MIGS="$migs" INSTALL="$install$geo"
  if [ -n "$install$geo" ]; then
    echo "生产：走 deploy.sh install（出事自动装回上一版；观察 5 分钟，再按下面的守护期守）。原因："
    { [ -z "$install" ] || sed 's/^/  - /' <<<"$install"; [ -z "$geo" ] || echo "  - ip2region 换了钉"; }
  else
    echo "生产：走 deploy.sh upgrade（先加密备份，观察 5 分钟，再按下面的守护期守，不健康自动回滚）"
  fi
  guard_tier "$base" "$sha" "$install$geo"
}

# 守护期哪一档（档位与判据见文件头 GUARD_*）。打印「守护期：…」一行与命中的路径，升级线程照它带 PANDORA_UPGRADE_GUARD_SECONDS
guard_tier() {
  local base="$1" sha="$2" install="$3" changed hits m
  changed="$(git diff --name-only "${base}" "${sha}" -- . "${NO_RELEASE_PATHS[@]}")"
  # 出包用的 release.yml、rollback-compat.sh 在 NO_RELEASE_PATHS 排掉的 .github 里，单独算
  hits="$(git diff --name-only "${base}" "${sha}" -- "${RELEASE_CI_PATHS[@]}"
    git diff --name-only "${base}" "${sha}" -- "${GUARD_FULL_PATHS[@]}" \
      "${GUARD_FULL_MODULES[@]/#/panel/internal/module/}" "${NO_RELEASE_PATHS[@]}"
    # 没归档的模块按满守算
    for m in $(sed -nE 's#^panel/internal/module/([^/]+)/.*#\1#p' <<<"$changed" | sort -u); do
      [[ " ${GUARD_FULL_MODULES[*]} ${GUARD_SHORT_MODULES[*]} " == *" $m "* ]] \
        || echo "panel/internal/module/${m}/（没归进 release.sh 的守护期清单，按满守算）"
    done)"
  hits="$(sed '/^$/d' <<<"$hits")"
  if [ -n "$install" ] || [ -n "$hits" ]; then
    echo "守护期：满守 25 分钟（升级时不带 PANDORA_UPGRADE_GUARD_SECONDS）。命中满守清单："
    [ -z "$install" ] || echo "  - 走 install"
    [ -z "$hits" ] || list_paths "$hits"
  elif ! grep -qv '^panel/frontend/' <<<"$changed"; then
    echo "守护期：不守（只改了前端页面）：升级时带 PANDORA_UPGRADE_GUARD_SECONDS=0，只留 5 分钟观察窗口"
  else
    echo "守护期：短守 10 分钟（没碰满守清单）：升级时带 PANDORA_UPGRADE_GUARD_SECONDS=600"
    # 前端以外的排前面：它们是不能「不守」的原因
    [ -z "$changed" ] || list_paths "$(grep -v '^panel/frontend/' <<<"$changed"; grep '^panel/frontend/' <<<"$changed" || true)"
  fi
}

# 路径列表，最多列 15 条
list_paths() {
  local n
  n="$(wc -l <<<"$1")"
  head -n 15 <<<"$1" | sed 's/^/  - /'
  [ "$n" -le 15 ] || echo "  - …（另有 $((n - 15)) 个）"
}

# 带迁移的版本怎么升（用户 2026-12-08 定：出事有自动回滚兜底，不再先问；只有不在事务里的迁移先问，中途失败会留下一半、
# 自动回滚退不干净）。最后一行「迁移升级：」给发起升级的线程与运维线程看：
#   直接升，只换程序回滚   这一版的回滚兼容检查（发布包 release-artifact.env 的 PANDORA_ROLLBACK_SWAP_FROM）验证的就是生产版本
#   按顺序先升 <版本>       生产跳过了版本（与目标之间还有别的已发布 Release）、而目标验证的不是生产版本或要走 install：先升紧挨着
#                           生产的那一个（它的兼容检查验证的是生产版本），升完再对下一个出摘要；逐版升，每一步出事都尽量只换程序回滚
#   直接升，回滚要退迁移    兼容检查没过、没结论或登记了 ROLLBACK-BREAKING，或走 install：5 分钟观察窗口里出事自动退迁移回去，
#                           之后的守护期里出事不自动退（会丢数据），交运维
migration_verdict() {
  local old="$1" new="$2" tmp f sql from="" next=""
  [ -n "$MIGS" ] || return 0
  while read -r f; do
    sql="$(git show "refs/tags/${new}:panel/db/migrations/${f}" 2>/dev/null)" || sql=""
    if [[ "$sql" != *"+goose Up"* || "$sql" == *"goose NO TRANSACTION"* ]]; then
      echo "迁移升级：先问用户（${f} 不在一个事务里或读不到，中途失败会留下一半，自动回滚退不干净）"; return 0
    fi
  done <<<"$MIGS"
  tmp="$(mktemp -d)"
  if gh release download "$new" -R "$repo" -p "pandora-panel_${new}_linux_amd64.tar.gz" -D "$tmp" >/dev/null 2>&1; then
    # 包读不完整（tar 失败）就当没有结论，不用失败前已经读出来的那一行
    from="$(tar -xzOf "$tmp/pandora-panel_${new}_linux_amd64.tar.gz" --wildcards '*/deploy/release-artifact.env' 2>/dev/null \
      | sed -n 's/^PANDORA_ROLLBACK_SWAP_FROM=//p')" || from=""
  fi
  rm -rf "$tmp"
  if [ -z "$INSTALL" ] && [ -n "$from" ] && [ "$from" = "$old" ]; then
    echo "迁移升级：直接升，只换程序回滚（回滚兼容检查验证过 ${old} 的程序跑得了新表结构，出事不丢数据）"; return 0
  fi
  next="$(next_release "$old" "$new")"
  if [ -n "$next" ]; then
    echo "迁移升级：按顺序先升 ${next}（生产 ${old} 与 ${new} 之间还有别的 Release，${new} 的回滚兼容检查验证的是 ${from:-（没有结论）}；逐版升，每一步出事都尽量只换程序回滚）"
    return 0
  fi
  if [ -n "$INSTALL" ]; then
    echo "迁移升级：直接升，回滚要退迁移（走 install：5 分钟内出事自动退迁移、装回 ${old}；之后的守护期里出事交运维）"; return 0
  fi
  echo "迁移升级：直接升，回滚要退迁移（回滚兼容检查没过、没结论或登记了要退库：5 分钟内出事自动退迁移，之后的守护期里出事交运维）"
}

# 生产版本与目标之间、紧挨着生产版本的那个已发布 Release（在两者之间的提交线上，标签提交离生产最近）；没有就空
next_release() {
  local old="$1" new="$2" c t
  while read -r c; do
    for t in $(git tag --points-at "$c" -l 'v*'); do
      [ "$t" != "$new" ] || continue
      # 升级失败、回滚了的版本不再升（打了 prod-failed/）：跳过它，按实际生产版本算怎么升
      [ -z "$(git tag -l "prod-failed/${t}")" ] || continue
      gh release view "$t" -R "$repo" --json isDraft --jq 'select(.isDraft | not) | 1' 2>/dev/null | grep -qx 1 || continue
      printf '%s\n' "$t"; return 0
    done
  done < <(git rev-list --reverse --ancestry-path "refs/tags/${old}..refs/tags/${new}")
}

# 同一时间只有一版在路上（release skill「谁来点头」）。在路上的有两种：最新的 Release 还没有 prod/、prod-guard/、
# prod-failed/ 标签；或已推了比它新的 v* 标签、release.yml 还在出包（约 9 分钟，Release 还没建出来，last_release 看不到，
# 12-10 两次发版相隔 3 分钟就是漏了这种）。有就打印那一版并返回 0，没有返回 1，查不到 run 返回 2（不能当成不忙放行）。
# $2 是本次 ship 自己的版本号，不算
in_flight() {
  local base_tag="$1" self="${2:-}" base t st age
  if [ -z "$(git tag -l "prod/${base_tag}" "prod-guard/${base_tag}" "prod-failed/${base_tag}")" ]; then
    echo "${base_tag} 还在路上（没有 prod/、prod-guard/、prod-failed/ 标签）"; return 0
  fi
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
  local base_tag base sha="" why="" c n=0 busy
  base_tag="$(last_release)"
  base="$(git rev-parse --verify "refs/tags/${base_tag}^{commit}")"
  local rc=0
  busy="$(in_flight "$base_tag")" || rc=$?
  [ "$rc" != 2 ] || die "$busy"
  if [ "$rc" = 0 ]; then
    echo "release: 已排队：${busy}，它有结果后再 plan" >&2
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
    || ! git diff --quiet "$base" "$sha" -- "${RELEASE_CI_PATHS[@]}" \
    || idle "没有新东西可发：${base_tag} 到 ${sha:0:9} 只改了说明、skill、测试或 CI，不出 Release"
  # 已经打过标签：release.yml 还在跑，或失败了。不再打新号，免得每小时给同一个提交发一个标签
  local tagged
  tagged="$(git tag --points-at "$sha" -l 'v*' | paste -sd' ' -)"
  [ -z "$tagged" ] || die "${sha:0:9} 已打过标签 ${tagged}：先看那次 release.yml（gh run list --workflow release.yml），失败了就修好往 dev 推新提交"
  git merge-base --is-ancestor origin/main "$sha" || die "main 不能快进到 ${sha:0:9}：有人直接往 main 提交过，先把 main 合回 dev"

  local version
  version="$(next_version)"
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
  local sha version why
  sha="${1:?用法：release.sh ship <提交> <版本>}"
  version="${2:?用法：release.sh ship <提交> <版本>}"
  [[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || die "版本号不合规：$version"
  fetch
  sha="$(git rev-parse --verify "${sha}^{commit}")"
  git merge-base --is-ancestor "$sha" origin/dev || die "${sha:0:9} 不在 origin/dev 上"
  git merge-base --is-ancestor origin/main "$sha" || die "main 不能快进到 ${sha:0:9}"
  local tagged
  tagged="$(git tag --points-at "$sha" -l 'v*' | grep -vx "$version" | paste -sd' ' - || true)"
  [ -z "$tagged" ] || die "${sha:0:9} 已打过标签 ${tagged}，不再打 ${version}"
  [ -z "$(git ls-remote --tags origin "refs/tags/${version}")" ] || die "远端已有标签 ${version}：重跑 plan 取新版本号"
  why="$(gate "$sha")" || die "${sha:0:9} 过不了绿灯闸：$why"
  # 推之前再看一次有没有别的版本在路上：几路发版运行可能同时到这里（改动线程、运维线程、探测站、定时兜底），
  # 绿灯闸要跑一会儿，先重新取标签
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
  # 一次原子推送：main 快进与标签要么都上去，要么都不上去
  git push --atomic origin "${sha}:refs/heads/main" "refs/tags/${version}"
  echo "已推 main → ${sha:0:9} 与标签 ${version}"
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

case "${1:-}" in
  plan) shift; plan "$@" ;;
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
    paths=()
    [ "${4:-}" != pdnd ] || paths=(-- pdnd nodeapi ':(exclude)pdnd/tests' ':(exclude,glob)**/*_test.go' ':(exclude,glob)**/*.md')
    git log --format='%(trailers:key=Amp-Thread-ID,valueonly)' "refs/tags/$2..refs/tags/$3" "${paths[@]}" \
      | grep -oE 'T-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}' | awk '!seen[$0]++' || true ;;
  *) sed -n '2,18p' "$0" >&2; exit 64 ;;
esac
