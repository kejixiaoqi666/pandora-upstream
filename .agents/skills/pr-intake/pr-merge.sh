#!/usr/bin/env bash
# 外部 PR 合进 dev 与登记跟进线程一步做完（pr-intake skill「合」；xiaobai 12-12 定：外部贡献与自己开发共用一条上线跟踪，
# 不再靠 AI 逐条写尾注、补名单）。只读 PR 的元数据、不 checkout、不跑 PR 里的任何东西。
#
#   pr-merge.sh merge <PR号> <头 sha H> <跟进线程> <一句话说明>
#       PR 指向 dev、还开着、头仍是 H 才 squash 合并（--match-head-commit），正文末行写跟进线程的 Amp-Thread-ID；
#       合完用 release.sh track 推 track/<合并提交前 12 位>/<线程> 登记（尾注丢了也找得到），再跑一次 reconcile。
#       已经合过的（上次中途断了）跳过合并、照样登记。最后一行 `merged <合并提交> <线程>`。
#       退出码：0 合了并登记好；2 头不是 H、不指向 dev 或已关闭（什么都没做）；1 出错；3 合了、登记好，但 reconcile 查出别的缺口。
#   pr-merge.sh reconcile
#       只读对账：dev 上 track 记法以来（release.sh 的 TRACK_SINCE）改了发布包、却既没有 Amp-Thread-ID 尾注也没有 track/
#       登记的提交，每行「<提交前 12 位> <PR 号或 -> <标题>」。有缺口退出码 3，没有 0。
#
# 读的 release.sh 一律取 origin/dev 上的那份（pandora-pr 的工作区可能是旧的）。要 gh 已登录、origin 是 GitHub 上的本仓库。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
die() { echo "pr-merge: $*" >&2; exit 1; }
REPO="$(gh repo view --json nameWithOwner --jq .nameWithOwner)"
RS="$(mktemp)"
BODY="$(mktemp)"
trap 'rm -f -- "$RS" "$BODY"' EXIT
git fetch -q origin dev --tags
git show origin/dev:.agents/skills/release/release.sh >"$RS"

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
    t="$(git log -1 --format=%s "$c")"
    echo "缺跟进线程：$1 ${pr} ${t:0:80}"; rc=3
  done < <(bash "$RS" owners "$base" origin/dev)
  return "$rc"
}

case "${1:-}" in
  merge)
    [ $# -eq 5 ] || die "用法：pr-merge.sh merge <PR号> <头 sha> <跟进线程> <一句话说明>"
    pr="$2" h="$3" note="$5"
    t="$(printf '%s' "$4" | grep -oE 'T-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}' | head -n 1 || true)"
    [[ "$pr" =~ ^[0-9]+$ ]] || die "PR 号要是数字"
    [[ "$h" =~ ^[0-9a-f]{40}$ ]] || die "头 sha 要写全 40 位"
    [ -n "$t" ] || die "跟进线程要写成 T-… 或线程链接"
    # 第二行可以是「验收：<原触发条件> → <修好后的预期>」（pr-intake skill 第 5 步），原样进合并说明与 track/ 登记
    [ -n "$note" ] && [ "${#note}" -le 400 ] || die "说明要一句话，可另起一行写验收条件（共 400 字以内）"
    read -r state base head merged < <(gh pr view "$pr" -R "$REPO" --json state,baseRefName,headRefOid,mergeCommit \
      --jq '"\(.state) \(.baseRefName) \(.headRefOid) \(.mergeCommit.oid // "-")"')
    [ -n "${state:-}" ] || die "读不到 #$pr"
    if [ "$state" != MERGED ]; then
      [ "$state" = OPEN ] || { echo "pr-merge: #$pr 是 $state，不合" >&2; exit 2; }
      [ "$base" = dev ] || { echo "pr-merge: #$pr 指向 $base，先 gh pr edit $pr --base dev" >&2; exit 2; }
      [ "$head" = "$h" ] || { echo "pr-merge: #$pr 的头已是 $head，不是审过的 $h：先审新增的 diff" >&2; exit 2; }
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
      || die "#$pr 的合并提交 $merged 不在 dev 上（合并时被改了指向？）：马上告诉 xiaobai，不要登记"
    git log -1 --format='%(trailers:key=Amp-Thread-ID,valueonly)' "$merged" | grep -q "$t" \
      || echo "pr-merge: 合并提交里没有 Amp-Thread-ID 尾注，靠 track/ 登记找跟进线程" >&2
    bash "$RS" track "$merged" "$t" "外部 PR #$pr：$note" >/dev/null
    [ "$(bash "$RS" owners "$merged^" "$merged" | awk '{print $2}')" = "$t" ] || die "登记后 owners 仍查不到 $t"
    rc=0; reconcile || rc=$?
    echo "merged $merged $t"
    exit "$rc" ;;
  reconcile) reconcile ;;
  *) sed -n '2,15p' "$0" >&2; exit 64 ;;
esac
