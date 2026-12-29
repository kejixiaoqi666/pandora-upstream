#!/usr/bin/env bash
# 外部 PR 合进 dev，合并说明末行写跟进线程尾注（pr-intake skill「合」；xiaobai 12-12 定：外部贡献与自己开发共用一条上线跟踪，
# 不再靠 AI 逐条写尾注、补名单）。只读 PR 的元数据、不 checkout、不跑 PR 里的任何东西。
#
#   pr-merge.sh merge <PR号> <头 sha H> <跟进线程> <一句话说明> <审查记录文件> [--owner-ok]
#       合并前逐项核对，任一不满足就什么都不做（12-12 定：不靠 AI 记得等 CI，dev 也没有必需状态检查）：
#         - PR 还开着、指向 dev、头仍是 H；
#         - 必跑的 CI：按 PR 改的文件与 origin/dev 上各 workflow 的触发条件（.github/scripts/required-workflows.sh，
#           用 dev 上的定义，PR 自己改的触发条件不算数）算出该跑的 workflow，每个在 H 上都有 pull_request 的 run、已跑完、
#           结论 success / skipped / neutral；H 上别的 run 也不能有没过的；
#         - 审查记录：第一行 `review <H> ok`（独立审查对这个头没有致命问题），第二行 `rule <依据>`（这个修复对照的已有
#           产品规则：文档、规则文件、issue 里的原话出处）；
#         - 改到权限边界或执行环境（SENSITIVE_RE：CI、钩子、skill 与规则、部署脚本、认证与权限模块、密钥）的，
#           只有本人在线程里说了「合」才带 --owner-ok 合。
#       然后 squash 合并（--match-head-commit），正文末行写跟进线程的 Amp-Thread-ID；
#       合完不再推 track/（核验登记精简，2026-12-19：跟进只认尾注；GitHub 丢了尾注时提示把合并提交发给跟进线程），
#       在 PR 上留「已合并」评论：合并提交，加上这个 PR 里作者不是 PR 作者的提交逐条短 sha 与标题。
#       已经合过的（上次中途断了）跳过合并、照样评论。最后再跑一次 reconcile。最后一行 `merged <合并提交> <线程>`。
#       退出码：0 合了、评论好；2 头不是 H、不指向 dev 或已关闭；4 必跑的 CI 不齐、没跑完或没过；5 审查记录不对、
#       或碰了敏感位置又没有 --owner-ok（2、4、5 都什么都没做）；1 出错；3 都做好了，但 reconcile 查出别的缺口。
#   pr-merge.sh reconcile
#       只读对账：dev 上 track 记法以来（release.sh 的 TRACK_SINCE）改了发布包、却既没有 Amp-Thread-ID 尾注、也没有旧的
#       track/ 登记、又不是经本脚本合的（PR 上没有「已合并」评论）的提交，每行「<提交前 12 位> <PR 号或 -> <标题>」。有缺口退出码 3，没有 0。
#   pr-merge.sh takeover <PR号> <头 sha H> --redo
#       由我们在 dev 上重做（xiaobai 12-19 定）：PR 还开着、头仍是 H，才留「接手（重做）」评论。
#       退出码：0 评论好（已有就不重复）；2 PR 不开着或头不是 H；1 出错。
#   pr-merge.sh close <PR号> redo <dev 上的重做提交>
#   pr-merge.sh close <PR号> reject <一句原因>
#       留「关闭」评论再关 PR。redo 要求提交在 dev 上、带 PR 作者 noreply 地址的 Co-authored-by（不满足退出码 5）；reject 的原因
#       一行、200 字内，不带链接、线程号、IP（仓库公开）。已合并的不关（退出码 2）；重跑不重复评论。
#   pr-merge.sh overdue
#       只读：开着超过 72 小时、作者不是仓库主人也不是 dependabot、没有「接手」评论的 PR，
#       每行「超期：#<号> <小时数> 小时 <作者> <标题>」。有就退出码 3，没有 0、不输出。
#
# 评论都带一行看不见的记号 <!-- pandora-pr:<种类> -->，只认仓库主人账号留的，所以重跑不重复、
# 别人贴同样的记号也顶替不了。评论里不放线程链接与部署的值。
# 读的 release.sh 一律取 origin/dev 上的那份（pandora-pr 的工作区可能是旧的）。要 gh 已登录、origin 是 GitHub 上的本仓库。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
die() { echo "pr-merge: $*" >&2; exit 1; }
REPO="$(gh repo view --json nameWithOwner --jq .nameWithOwner)"
RS="$(mktemp)"
RW="$(mktemp)"
BODY="$(mktemp)"
trap 'rm -f -- "$RS" "$RW" "$BODY"' EXIT
git fetch -q origin dev --tags
git show origin/dev:.agents/skills/release/release.sh >"$RS"
git show origin/dev:.github/scripts/required-workflows.sh >"$RW"
# 权限边界与执行环境：CI、钩子、agent 的 skill 与规则、部署与安装脚本、扫描规则、认证与权限、密钥派生
SENSITIVE_RE='^(\.github/|\.githooks/|\.agents/|\.amp/|panel/deploy/|(.*/)?AGENTS\.md$|\.gitleaks\.toml$|panel/internal/module/(auth|identity|access|security)/|panel/internal/pkg/(authn|jwtx|crypto)/|proto/|nodeapi/)'

# 合并前的三项核对（PR 号、H）：不过就打印原因并以对应退出码结束
precheck() {
  local pr="$1" h="$2" review="$3" owner_ok="$4" files fj req runs bad sens info hrepo hbranch nfiles same since
  info="$(gh pr view "$pr" -R "$REPO" --json headRepositoryOwner,headRepository,headRefName,changedFiles \
    --jq '"\(.headRepositoryOwner.login)/\(.headRepository.name) \(.headRefName) \(.changedFiles)"')" || die "读不到 #$pr 的来源分支"
  read -r hrepo hbranch nfiles <<<"$info"
  # 改名的同时看新旧两个路径（把敏感文件挪到普通目录，旧路径的删除也算碰了它）；条数对不上 changedFiles（API 上限 3000）就拒绝
  # 一次读出来，每个文件一行 JSON（路径里的换行被转义，按对象数核对，不会凑数）
  fj="$(gh api --paginate "repos/$REPO/pulls/$pr/files?per_page=100" --jq '.[] | [.filename, (.previous_filename // empty)] | @json')" \
    || die "读不到 #$pr 改了哪些文件"
  [ -n "$fj" ] || die "#$pr 没有改动的文件"
  [ "$(grep -c . <<<"$fj")" = "$nfiles" ] || { echo "pr-merge: #$pr 的文件清单读不全（GitHub 报 $nfiles 个），不合" >&2; exit 4; }
  ! jq -e -s 'any(.[][]; test("[\n\r]"))' <<<"$fj" >/dev/null || { echo "pr-merge: #$pr 有带换行的文件名，不合" >&2; exit 5; }
  files="$(jq -r '.[]' <<<"$fj" | sort -u)"
  sens="$(grep -E "$SENSITIVE_RE" <<<"$files" || true)"
  if [ -n "$sens" ] && [ "$owner_ok" != 1 ]; then
    echo "pr-merge: #$pr 改到了权限边界或执行环境，不自动合（要本人在线程里说「合」再带 --owner-ok）：$(paste -sd, - <<<"$sens")" >&2; exit 5
  fi
  [ -r "$review" ] || { echo "pr-merge: 没有审查记录文件 $review" >&2; exit 5; }
  [ "$(sed -n 1p "$review")" = "review $h ok" ] \
    || { echo "pr-merge: 审查记录第一行要是「review $h ok」（审的是这个头、没有致命问题），实际：$(sed -n 1p "$review")" >&2; exit 5; }
  [[ "$(sed -n 2p "$review")" =~ ^rule\ .{4,} ]] \
    || { echo "pr-merge: 审查记录第二行要是「rule <对照的已有产品规则出处>」：没有已定的规则就是新产品决策，要本人定" >&2; exit 5; }
  req="$( { echo @pr; printf '%s\n' "$files"; } | bash "$RW" pull_request origin/dev | awk '{print $1}')" || die "算不出必跑的 workflow"
  # run 要绑定到这个 PR（同一个 H 在别的 PR、指向别的分支时的结论不能互认：pull_request 测的是与目标分支合成的提交）：
  # 同仓库的 PR 看 run 的 pull_requests 里有这个号、目标是 dev；fork 的 pull_requests 是空的，要来源仓库与分支对上、这个来源
  # 分支只开过这一个 PR，并且 run 晚于最后一次改目标分支
  same="$(gh api "repos/$REPO/pulls?state=all&head=${hrepo%%/*}:${hbranch}&per_page=100" --jq 'length')" || die "读不到同一来源分支的 PR"
  since="$(gh api --paginate "repos/$REPO/issues/$pr/timeline?per_page=100" --jq '.[] | select(.event == "base_ref_changed") | .created_at' | sort | tail -n 1)" \
    || die "读不到 #$pr 的时间线"
  runs="$(gh api --paginate "repos/$REPO/actions/runs?head_sha=$h&event=pull_request&per_page=100" \
    --jq '.workflow_runs[] | {f: (.path | split("@")[0] | split("/") | last), status, conclusion, created_at, html_url,
          prs: [.pull_requests[]? | {number, base: .base.ref}], hrepo: .head_repository.full_name, hbranch: .head_branch}')" \
    || die "读不到 $h 上的 CI run（查不到不等于通过）"
  # 同仓库的 PR 只认关联到本 PR 的 run；空关联的兜底只给 fork。改目标分支同一秒建的 run 分不出先后，不认（严格晚于）
  runs="$(jq -c --argjson pr "$pr" --arg hrepo "$hrepo" --arg hbranch "$hbranch" --arg same "$same" --arg since "${since:-}" \
      --arg fork "$([ "$hrepo" = "$REPO" ] && echo 0 || echo 1)" '
      select(.created_at > $since)
      | select(any(.prs[]; .number == $pr and .base == "dev")
               or ($fork == "1" and .prs == [] and $same == "1" and .hrepo == $hrepo and .hbranch == $hbranch))' <<<"$runs")" \
    || die "筛 $h 上的 run 时出错"
  # 每个 workflow 取最新的一次
  runs="$(jq -s 'group_by(.f) | map(sort_by(.created_at) | last)' <<<"$runs")"
  bad="$(jq -r --arg req "$req" '
      ($req | split("\n") | map(select(length > 0))) as $r
      | ([ $r[] as $w | select(any(.[]; .f == $w) | not) | "没有 run：\($w)" ]
         + [ .[] | select(.status != "completed") | "没跑完：\(.f) \(.html_url)" ]
         + [ .[] | select(.status == "completed" and (.conclusion as $c | ["success","skipped","neutral"] | index($c) | not))
                 | "没过（\(.conclusion)）：\(.f) \(.html_url)" ])[]' <<<"$runs")"
  if [ -n "$bad" ]; then
    printf 'pr-merge: %s 上必跑的 CI 不齐或没全绿，不合（第一次贡献的人的 Actions 可能要在 GitHub 上批准才跑）：\n' "$h" >&2
    printf '  %s\n' "$bad" >&2
    exit 4
  fi
  echo "核对通过：必跑 $(paste -sd, - <<<"$req") 在 $h 上都绿；审查记录对得上$([ -z "$sens" ] || echo "；本人同意合敏感位置")" >&2
}

reconcile() {
  local since base line c t pr rc=0
  since="$(sed -n 's/^TRACK_SINCE=//p' "$RS")"
  [[ "$since" =~ ^[0-9]+$ ]] || die "release.sh 里没有 TRACK_SINCE"
  base="$(git rev-list -1 --first-parent --before="@$since" origin/dev)"
  [ -n "$base" ] || die "dev 上找不到 TRACK_SINCE 之前的提交"
  while read -r line; do
    set -- $line
    [ "$2" = - ] || continue
    c="$(git rev-parse --verify "$1^{commit}")"
    (( $(git log -1 --format=%ct "$c") >= since )) || continue
    pr="$(gh api "repos/$REPO/commits/$c/pulls" --jq '.[0].number // "-"' 2>/dev/null || echo -)"
    # 经 pr-merge.sh 合的（PR 上有它的「已合并」评论）已把合并提交交给跟进线程，尾注丢了也不算缺（2026-12-19 起不推 track/）
    [ "$pr" = - ] || ! has_comment "$pr" merged || continue
    t="$(git log -1 --format=%s "$c")"
    echo "缺跟进线程：$1 ${pr} ${t:0:80}"; rc=3
  done < <(bash "$RS" owners "$base" origin/dev)
  return "$rc"
}

# 仓库主人（这些脚本以他的身份评论）在 PR 上留过带这个记号的评论没有；只认账号，不认 author_association（<PR号> <种类>）
has_comment() {
  local ids
  ids="$(gh api --paginate "repos/$REPO/issues/$1/comments?per_page=100" \
    --jq ".[] | select((.user.login | ascii_downcase) == (\"${REPO%%/*}\" | ascii_downcase))
          | select(.body | contains(\"<!-- pandora-pr:$2 -->\")) | .id")" || die "读不到 #$1 的评论"
  [ -n "$ids" ]
}

# 每种评论只留一次（<PR号> <种类> <正文>）
comment_once() {
  # 查和写在同一把锁里，同一台机器上并发跑也只留一条
  exec 9>"${TMPDIR:-/tmp}/pr-merge-comment-${REPO//\//_}-$1-$2.lock"
  flock 9
  if has_comment "$1" "$2"; then echo "pr-merge: #$1 已有「$2」评论，不重复留" >&2; return 0; fi
  printf '%s\n\n<!-- pandora-pr:%s -->\n' "$3" "$2" >"$BODY"
  gh pr comment "$1" -R "$REPO" --body-file "$BODY" >/dev/null || die "#$1 的「$2」评论没留上，重跑同一条命令"
  exec 9>&-
}

case "${1:-}" in
  merge)
    [ $# -eq 6 ] || { [ $# -eq 7 ] && [ "$7" = --owner-ok ]; } \
      || die "用法：pr-merge.sh merge <PR号> <头 sha> <跟进线程> <一句话说明> <审查记录文件> [--owner-ok]"
    pr="$2" h="$3" note="$5" review="$6" owner_ok=0
    [ "${7:-}" != --owner-ok ] || owner_ok=1
    t="$(printf '%s' "$4" | grep -oE 'T-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}' | head -n 1 || true)"
    [[ "$pr" =~ ^[0-9]+$ ]] || die "PR 号要是数字"
    [[ "$h" =~ ^[0-9a-f]{40}$ ]] || die "头 sha 要写全 40 位"
    [ -n "$t" ] || die "跟进线程要写成 T-… 或线程链接"
    # 第二行可以是「验收：<原触发条件> → <修好后的预期>」（pr-intake skill 第 5 步），原样进合并说明（verify-release.sh 从提交说明读它）
    [ -n "$note" ] && [ "${#note}" -le 400 ] || die "说明要一句话，可另起一行写验收条件（共 400 字以内）"
    read -r state base head merged < <(gh pr view "$pr" -R "$REPO" --json state,baseRefName,headRefOid,mergeCommit \
      --jq '"\(.state) \(.baseRefName) \(.headRefOid) \(.mergeCommit.oid // "-")"')
    [ -n "${state:-}" ] || die "读不到 #$pr"
    if [ "$state" != MERGED ]; then
      [ "$state" = OPEN ] || { echo "pr-merge: #$pr 是 $state，不合" >&2; exit 2; }
      [ "$base" = dev ] || { echo "pr-merge: #$pr 指向 $base，先 gh pr edit $pr --base dev" >&2; exit 2; }
      [ "$head" = "$h" ] || { echo "pr-merge: #$pr 的头已是 $head，不是审过的 $h：先审新增的 diff" >&2; exit 2; }
      precheck "$pr" "$h" "$review" "$owner_ok"
      printf '%s\n\nAmp-Thread-ID: https://ampcode.com/threads/%s\n' "$note" "$t" >"$BODY"
      # 合并前紧挨着再读一次指向（--match-head-commit 只管头、不管指向）
      [ "$(gh pr view "$pr" -R "$REPO" --json baseRefName --jq .baseRefName)" = dev ] \
        || { echo "pr-merge: #$pr 刚被改了指向，不合" >&2; exit 2; }
      gh pr merge "$pr" -R "$REPO" --squash --match-head-commit "$h" --body-file "$BODY" \
        || { echo "pr-merge: GitHub 拒绝合并（头变了、CI 没过或有冲突），什么都没做" >&2; exit 2; }
      for _ in 1 2 3 4 5 6; do
        merged="$(gh pr view "$pr" -R "$REPO" --json mergeCommit --jq '.mergeCommit.oid // "-"')"
        [ "$merged" = - ] || break; sleep 5
      done
    elif [ "$head" != "$h" ]; then
      die "#$pr 已合并，但合的头是 $head、不是 $h：人工看一下"
    fi
    [[ "$merged" =~ ^[0-9a-f]{40}$ ]] || die "#$pr 合了但读不到合并提交，过一会重跑同一条命令"
    git fetch -q origin dev --tags
    # 两次读之间被改了指向、合进了别的分支：撤不回来，马上报（合进 main 的，release.sh ship 会因 main 不能快进而拒绝发版）
    git merge-base --is-ancestor "$merged" origin/dev \
      || die "#$pr 的合并提交 $merged 不在 dev 上（合并时被改了指向？）：马上告诉 xiaobai，不要接着做"
    # 跟进只认提交尾注（核验登记精简，2026-12-19：不再推 track/）；GitHub 没照正文写尾注时跟进线程照样拿着合并提交跟到生产
    git log -1 --format='%(trailers:key=Amp-Thread-ID,valueonly)' "$merged" | grep -q "$t" \
      || echo "pr-merge: 合并提交里没有 Amp-Thread-ID 尾注：把合并提交 $merged 发给跟进线程 $t" >&2
    # 作者不是 PR 作者的提交（xiaobai 12-19 定：合并时只说结果）。已评论过的不再读，重跑不受接口影响
    if ! has_comment "$pr" merged; then
      author="$(gh pr view "$pr" -R "$REPO" --json author --jq .author.login)" || die "合好了，但读不到 #$pr 的作者、评论没留：重跑同一条命令"
      ours="$(gh api --paginate "repos/$REPO/pulls/$pr/commits?per_page=100" \
        --jq '.[] | [(.author.login // ""), .sha[0:12], (.commit.message | split("\n")[0] | .[0:100])] | @tsv')" \
        || die "合好了，但读不到 #$pr 的提交、评论没留：重跑同一条命令"
      ours="$(awk -F'\t' -v a="$author" '$1 != a { printf "- %s %s\n", $2, $3 }' <<<"$ours")"
      msg="已合进 dev，合并提交 ${merged:0:12}，会随之后的版本发布。谢谢！"
      [ -z "$ours" ] || msg+=$'\n\n'"这个 PR 里作者不是你的提交："$'\n'"$ours"
      comment_once "$pr" merged "$msg"
    fi
    rc=0; reconcile || rc=$?
    echo "merged $merged $t"
    exit "$rc" ;;
  reconcile) reconcile ;;
  takeover)
    [ $# -eq 4 ] && [ "$4" = --redo ] || die "用法：pr-merge.sh takeover <PR号> <头 sha> --redo"
    pr="$2" h="$3"
    [[ "$pr" =~ ^[0-9]+$ ]] || die "PR 号要是数字"
    [[ "$h" =~ ^[0-9a-f]{40}$ ]] || die "头 sha 要写全 40 位"
    read -r state head < <(gh pr view "$pr" -R "$REPO" --json state,headRefOid --jq '"\(.state) \(.headRefOid)"')
    [ -n "${state:-}" ] || die "读不到 #$pr"
    [ "$state" = OPEN ] || { echo "pr-merge: #$pr 是 $state，不接手" >&2; exit 2; }
    [ "$head" = "$h" ] || { echo "pr-merge: #$pr 的头已是 $head，不是审过的 $h：先审新增的 diff" >&2; exit 2; }
    comment_once "$pr" takeover "这个 PR 由我们接手：会参照它在 dev 上重做一份（提交里署你的名），合进去后关掉这个 PR 并贴出提交。"
    echo "takeover #$pr redo"; exit 0 ;;
  close)
    [ $# -eq 4 ] && { [ "$3" = redo ] || [ "$3" = reject ]; } \
      || die "用法：pr-merge.sh close <PR号> redo <dev 上的重做提交> | close <PR号> reject <一句原因>"
    pr="$2" kind="$3" arg="$4"
    [[ "$pr" =~ ^[0-9]+$ ]] || die "PR 号要是数字"
    read -r state author < <(gh pr view "$pr" -R "$REPO" --json state,author --jq '"\(.state) \(.author.login)"')
    [ -n "${state:-}" ] || die "读不到 #$pr"
    [ "$state" != MERGED ] || { echo "pr-merge: #$pr 已合并，不关" >&2; exit 2; }
    if [ "$kind" = redo ]; then
      c="$(git rev-parse --verify -q "$arg^{commit}")" || die "找不到提交 $arg"
      git merge-base --is-ancestor "$c" origin/dev || { echo "pr-merge: $c 不在 dev 上，等重做合进 dev 再关" >&2; exit 5; }
      [[ "$author" =~ ^[A-Za-z0-9-]+$ ]] || die "PR 作者 $author 不像 GitHub 用户名"
      git log -1 --format='%(trailers:key=Co-authored-by,valueonly)' "$c" | grep -qiE "[<+]$author@users\.noreply\.github\.com>" \
        || { echo "pr-merge: $c 没有 Co-authored-by: $author <…+$author@users.noreply.github.com>，没署贡献者的名不关" >&2; exit 5; }
      msg="已由 ${c:0:12} 重做并合进 dev（提交里署了你的名），这个 PR 就关掉了。谢谢！"
    else
      [ "${#arg}" -ge 4 ] && [ "${#arg}" -le 200 ] && [[ "$arg" != *$'\n'* ]] || die "原因写一句话（4 到 200 字、不换行）"
      ! grep -qiE 'ampcode\.com|T-[0-9a-f]{8}-|https?://|([0-9]{1,3}\.){3}[0-9]{1,3}' <<<"$arg" \
        || die "原因里不放链接、线程号、IP（仓库公开）"
      msg="不合并：${arg%。}。这个 PR 就关掉了，谢谢你的贡献。"
    fi
    comment_once "$pr" closed "$msg"
    [ "$state" != OPEN ] || gh pr close "$pr" -R "$REPO" >/dev/null || die "评论留了、#$pr 没关上，重跑同一条命令"
    echo "closed #$pr"; exit 0 ;;
  overdue)
    [ $# -eq 1 ] || die "用法：pr-merge.sh overdue"
    list="$(gh pr list -R "$REPO" --state open --limit 1000 --json number,author,createdAt,title \
      --jq ".[] | select(.author.login != \"${REPO%%/*}\" and .author.login != \"kejixiaoqi666\" and .author.login != \"app/dependabot\" and .author.login != \"dependabot[bot]\")
            | [.number, ((now - (.createdAt | fromdateiso8601)) / 3600 | floor), .author.login, .title[0:80]]
            | select(.[1] >= 72) | @tsv")" || die "读不到开着的 PR（查不到不等于没有超期）"
    rc=0
    while IFS=$'\t' read -r n age a t; do
      [ -n "$n" ] || continue
      has_comment "$n" takeover && continue
      echo "超期：#$n $age 小时 $a $t"; rc=3
    done <<<"$list"
    exit "$rc" ;;
  *) sed -n '2,37p' "$0" >&2; exit 64 ;;
esac
