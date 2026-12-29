#!/usr/bin/env bash
# pr-merge.sh：合并与登记一步做完、头变了不合、重跑不出错、对账查得出没有跟进线程的合并。在一次性的 git 仓库与假 gh 上跑，
# 不连 GitHub。假 gh 的 pr merge 在 origin 的 dev 上做一个 squash 提交，正文取 --body-file（--keep-trailer=0 时丢掉尾注，
# 模拟 GitHub 不照正文写的情况）。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
PM="$HERE/pr-merge.sh"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
T1=T-00000000-0000-0000-0000-0000000000a1
H=1111111111111111111111111111111111111111

mkdir -p "$W/bin"
cat >"$W/bin/gh" <<EOF
#!/usr/bin/env bash
st="$W/pr"
case "\$1 \$2" in
  "repo view") echo test/pandora ;;
  "pr view") m="\$(cat "\$st/merged" 2>/dev/null || echo -)"
    j="{\"state\":\"\$(cat "\$st/state")\",\"baseRefName\":\"\$(cat "\$st/base")\",\"headRefOid\":\"\$(cat "\$st/head")\",\"mergeCommit\":{\"oid\":\"\$m\"},
      \"author\":{\"login\":\"contrib\"},
      \"headRepositoryOwner\":{\"login\":\"\$(cat "\$st/owner" 2>/dev/null || echo fork)\"},\"headRepository\":{\"name\":\"pandora\"},\"headRefName\":\"fix\",\"changedFiles\":\$(cat "\$st/changed" 2>/dev/null || grep -c . "\$st/files")}"
    q=""; while [ \$# -gt 0 ]; do [ "\$1" != --jq ] || q="\$2"; shift; done
    printf '%s' "\$j" | jq -r "\$q" ;;
  "pr comment") [ ! -f "\$st/comment-slow" ] || sleep 1; n="\$3"; b=""; while [ \$# -gt 0 ]; do [ "\$1" != --body-file ] || b="\$2"; shift; done
    jq -cn --rawfile body "\$b" '{author_association: "OWNER", user: {login: "test"}, body: \$body, id: 1}' >>"\$st/comments-\$n" ;;
  "pr close") echo CLOSED >"\$st/state" ;;
  "pr list") q=""; while [ \$# -gt 0 ]; do [ "\$1" != --jq ] || q="\$2"; shift; done
    jq -r "\$q" "\$st/list" ;;
  "pr merge") n="\$3"; b=""; h=""; while [ \$# -gt 0 ]; do case "\$1" in --body-file) b="\$2" ;; --match-head-commit) h="\$2" ;; esac; shift; done
    [ "\$h" = "\$(cat "\$st/head")" ] || exit 1
    d="\$(mktemp -d)"; git clone -q -b dev "$W/origin.git" "\$d"; mkdir -p "\$d/panel/internal/x"; echo pr >>"\$d/panel/internal/x/pr.go"
    msg="\$(cat "\$b")"; [ "\$(cat "\$st/keep-trailer" 2>/dev/null)" != 0 ] || msg="\$(head -n 1 "\$b")"
    git -C "\$d" add -A; git -C "\$d" commit -q -m "外部 PR (#7)" -m "\$msg"; git -C "\$d" push -q origin "HEAD:\$(cat "\$st/into" 2>/dev/null || echo dev)"
    git -C "\$d" rev-parse HEAD >"\$st/merged"; echo "\$n" >"\$st/pr-of-\$(cat "\$st/merged")"; echo MERGED >"\$st/state"; rm -rf -- "\$d" ;;
  "api repos/test/pandora/commits/"*) s="\${2#repos/test/pandora/commits/}"; cat "\$st/pr-of-\${s%%/*}" 2>/dev/null || echo 9 ;;
  "api repos/test/pandora/pulls?"*) cat "\$st/same" 2>/dev/null || echo 1 ;;
  "api --paginate") url="\$3"; q=""; while [ \$# -gt 0 ]; do [ "\$1" != --jq ] || q="\$2"; shift; done
    case "\$url" in
      */pulls/*/files*) jq -R -s -c 'split("\\n") | map(select(length > 0) | split(" ") | {filename: .[0], previous_filename: .[1]})' "\$st/files" | jq -r "\$q" ;;
      */timeline*) { cat "\$st/timeline" 2>/dev/null || echo '[]'; } | jq -r "\$q" ;;
      */issues/*/comments*) n="\${url#*/issues/}"; n="\${n%%/*}"; { cat "\$st/comments-\$n" 2>/dev/null || true; } | jq -s . | jq -r "\$q" ;;
      */pulls/*/commits*) [ ! -f "\$st/commits-fail" ] || exit 1; { cat "\$st/commits" 2>/dev/null || echo '[{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","author":{"login":"contrib"},"commit":{"message":"fix: 贡献者的修复"}}]'; } | jq -r "\$q" ;;
      *actions/runs*) [ ! -f "\$st/runs-fail" ] || exit 1; jq -c '{workflow_runs: .}' "\$st/runs" | jq -r "\$q" ;;
      *) echo "假 gh 不认识：\$url" >&2; exit 9 ;;
    esac ;;

  *) echo "假 gh 不认识：\$*" >&2; exit 9 ;;
esac
EOF
chmod 0755 "$W/bin/gh"
export PATH="$W/bin:$PATH" GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test
pr() { mkdir -p "$W/pr"; echo "$1" >"$W/pr/state"; echo "$2" >"$W/pr/base"; echo "$3" >"$W/pr/head"; rm -f "$W/pr/merged" "$W/pr/keep-trailer" "$W/pr/into" "$W/pr/runs-fail" "$W/pr/same" "$W/pr/timeline" "$W/pr/changed" "$W/pr/owner" "$W/pr/commits"
  echo panel/internal/x/pr.go >"$W/pr/files"; ci "$3" success success; printf 'review %s ok\nrule RUNBOOK 第 3 章：订阅到期后链接失效\n' "$3" >"$W/review"; }
run1() { # <workflow> <结论> [pull_requests 的 JSON] [建立时间]
  jq -cn --arg f "$1" --arg c "$2" --argjson prs "${3:-[]}" --arg at "${4:-2026-12-12T00:00:00Z}" \
    '{path: (".github/workflows/" + $f), status: "completed", conclusion: $c, created_at: $at, html_url: "x",
      pull_requests: $prs, head_repository: {full_name: "fork/pandora"}, head_branch: "fix"}'
}
ci() { # <头> <gitleaks 结论> <panel-newstack 结论，none 是没启动>
  { run1 gitleaks.yml "$2"; [ "$3" = none ] || run1 panel-newstack.yml "$3"; } | jq -s . >"$W/pr/runs"; }

git init -q --bare "$W/origin.git"
git init -q -b dev "$W/repo"
cd "$W/repo"
git remote add origin "$W/origin.git"
mkdir -p .agents/skills/release .agents/skills/pr-intake .github/scripts .github/workflows
cp "$HERE/../release/release.sh" .agents/skills/release/
cp "$PM" .agents/skills/pr-intake/
cp "$HERE/../../../.github/scripts/required-workflows.sh" .github/scripts/
printf 'name: g\non:\n  pull_request:\n  push:\n    branches: [dev]\njobs: {}\n' >.github/workflows/gitleaks.yml
printf 'name: p\non:\n  pull_request:\n    paths:\n      - "panel/**"\n      - "!**/*.md"\njobs: {}\n' >.github/workflows/panel-newstack.yml
git add -A; GIT_COMMITTER_DATE='2026-12-01T00:00:00Z' git commit -q -m base
git push -q origin dev dev:main
run() { rc=0; out="$(bash .agents/skills/pr-intake/pr-merge.sh "$@" 2>&1)" || rc=$?; }

# 头不是审过的 H：不合，什么都不做
pr OPEN dev 2222222222222222222222222222222222222222
run merge 7 "$H" "https://ampcode.com/threads/$T1" '修了 x' "$W/review"
if [ "$rc" = 2 ] && [ ! -f "$W/pr/merged" ]; then echo "PASS merge：头变了不合"; else echo "FAIL merge 头变了：$rc：$out"; FAILED=1; fi
pr OPEN main "$H"
run merge 7 "$H" "$T1" '修了 x' "$W/review"
if [ "$rc" = 2 ] && [ ! -f "$W/pr/merged" ]; then echo "PASS merge：指向 main 的不合"; else echo "FAIL merge 指向 main：$rc：$out"; FAILED=1; fi

# 合并前的核对：必跑的 CI 没启动、红了、查不到，审查记录不是这个头、没有规则出处，碰了权限边界：都不合
nomerge() { # <名字> <期望退出码> <输出里要有的字>
  run merge 7 "$H" "$T1" '修了 x' "$W/review" ${EXTRA:-}
  if [ "$rc" = "$2" ] && [ ! -f "$W/pr/merged" ] && grep -q -- "$3" <<<"$out"; then echo "PASS merge：$1"
  else echo "FAIL merge $1：期望 $2 与「$3」，实际 $rc：$out"; FAILED=1; fi
}
pr OPEN dev "$H"; ci "$H" success none; nomerge "改了面板却没跑 panel-newstack 不合" 4 '没有 run：panel-newstack.yml'
pr OPEN dev "$H"; ci "$H" success failure; nomerge "必跑的红了不合" 4 '没过（failure）：panel-newstack.yml'
pr OPEN dev "$H"; ci "$H" failure success; nomerge "别的 run 红了不合" 4 '没过（failure）：gitleaks.yml'
pr OPEN dev "$H"; touch "$W/pr/runs-fail"; nomerge "查不到 run 不当通过" 1 '查不到不等于通过'
pr OPEN dev "$H"; printf 'review %s ok\nrule x规则出处\n' 2222222222222222222222222222222222222222 >"$W/review"; nomerge "审查记录不是这个头不合" 5 '审查记录第一行'
pr OPEN dev "$H"; printf 'review %s ok\n' "$H" >"$W/review"; nomerge "没有规则出处不合" 5 '新产品决策'
pr OPEN dev "$H"; echo .github/workflows/x.yml >>"$W/pr/files"; nomerge "改了 workflow 不自动合" 5 '权限边界或执行环境'
pr OPEN dev "$H"; echo 'docs/x.yml .github/workflows/x.yml' >>"$W/pr/files"; nomerge "把 workflow 改名挪走也算碰了" 5 '.github/workflows/x.yml'
pr OPEN dev "$H"; echo 'panel/internal/y.go' >>"$W/pr/files"; echo 1 >"$W/pr/changed"; nomerge "文件清单读不全不合" 4 '读不全'
# CI 绑定到这个 PR：同一个 H 在另一个 PR（#5 指向 main）上的绿灯不算；同一来源分支开过两个 PR 时 fork 的 run 认不出是谁的；
# 改过目标分支之前的旧 run 不算
pr OPEN dev "$H"; { run1 gitleaks.yml success; run1 panel-newstack.yml success '[{"number":5,"base":{"ref":"main"}}]'; } | jq -s . >"$W/pr/runs"
nomerge "别的 PR 上的绿灯不顶替" 4 '没有 run：panel-newstack.yml'
pr OPEN dev "$H"; echo 2 >"$W/pr/same"; nomerge "来源分支开过两个 PR：认不出 run 是谁的" 4 '没有 run：gitleaks.yml'
pr OPEN dev "$H"; echo '[{"event":"base_ref_changed","created_at":"2026-12-12T01:00:00Z"}]' >"$W/pr/timeline"
nomerge "改目标分支之前的 run 不算" 4 '没有 run：'
pr OPEN dev "$H"; echo '[{"event":"base_ref_changed","created_at":"2026-12-12T00:00:00Z"}]' >"$W/pr/timeline"
nomerge "改目标分支同一秒的 run 分不出先后，不算" 4 '没有 run：'
pr OPEN dev "$H"; echo test >"$W/pr/owner"; jq -c 'map(.head_repository.full_name = "test/pandora")' "$W/pr/runs" >"$W/pr/runs2"; mv "$W/pr/runs2" "$W/pr/runs"; nomerge "同仓库的 PR 不走 fork 的空关联兜底" 4 '没有 run：'
pr OPEN dev "$H"; echo '[{"event":"base_ref_changed","created_at":"2026-12-12T01:00:00Z"}]' >"$W/pr/timeline"
{ run1 gitleaks.yml success '[]' 2026-12-12T02:00:00Z; run1 panel-newstack.yml success '[{"number":7,"base":{"ref":"dev"}}]' 2026-12-12T02:00:00Z; } | jq -s . >"$W/pr/runs"
run merge 7 "$H" "$T1" '修了 x' "$W/review"
if [ "$rc" = 0 ]; then echo "PASS merge：改目标分支后重跑的、本 PR 的 run 都认"; else echo "FAIL merge 改目标分支后：$rc：$out"; FAILED=1; fi

# 正常合：尾注在，不再推 track/（核验登记精简，2026-12-19）；PR 上留一条「已合并」评论，只列作者不是 PR 作者的提交（没关联账号的也算）。
# 贡献者自己贴的同样记号不算数
pr OPEN dev "$H"
jq -cn '[{sha: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", author: {login: "contrib"}, commit: {message: "fix: 贡献者的修复\n\n正文"}},
         {sha: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", author: {login: "test"}, commit: {message: "fix: 我们补的校验\n\n正文"}},
         {sha: "cccccccccccccccccccccccccccccccccccccccc", author: null, commit: {message: "test: 没关联账号的提交"}}]' >"$W/pr/commits"
echo '{"author_association":"COLLABORATOR","user":{"login":"contrib"},"body":"<!-- pandora-pr:merged -->","id":9}' >"$W/pr/comments-7"
run merge 7 "$H" "https://ampcode.com/threads/$T1" '修了 x' "$W/review"
m="$(cat "$W/pr/merged")"
git fetch -q origin dev --tags
c7="$(jq -sr 'map(select(.user.login == "test")) | .[].body' "$W/pr/comments-7")"
if [ "$rc" = 0 ] && [ "$(tail -n 1 <<<"$out")" = "merged $m $T1" ] && [ -z "$(git ls-remote --tags origin "track/${m:0:12}/*")" ] \
  && git log -1 --format=%B "$m" | grep -qx "Amp-Thread-ID: https://ampcode.com/threads/$T1"; then echo "PASS merge：合并带尾注、不推 track/"
else echo "FAIL merge：$rc：$out"; FAILED=1; fi
if grep -qx "已合进 dev，合并提交 ${m:0:12}，会随之后的版本发布。谢谢！" <<<"$c7" && grep -qx -- '- bbbbbbbbbbbb fix: 我们补的校验' <<<"$c7" \
  && grep -qx -- '- cccccccccccc test: 没关联账号的提交' <<<"$c7" && ! grep -q 'aaaaaaaa\|贡献者的修复\|正文\|ampcode\|T-0' <<<"$c7" \
  && grep -qx '<!-- pandora-pr:merged -->' <<<"$c7"; then echo "PASS merge：评论写合并提交与我们补的提交、不带线程"
else echo "FAIL merge 评论：$c7"; FAILED=1; fi
# 重跑（上次中途断了）：不再合，照样成功，不重复评论；评论已留过的不再读提交，接口出错也不影响
touch "$W/pr/commits-fail"; run merge 7 "$H" "$T1" '修了 x' "$W/review"; rm -f "$W/pr/commits-fail"
if [ "$rc" = 0 ] && [ "$(tail -n 1 <<<"$out")" = "merged $m $T1" ] && [ "$(jq -s 'map(select(.user.login == "test")) | length' "$W/pr/comments-7")" = 1 ]
then echo "PASS merge：重跑不出错、不重复评论"; else echo "FAIL merge 重跑：$rc：$out"; FAILED=1; fi

# GitHub 没照正文写尾注：提示把合并提交发给跟进线程，不推 track/
pr OPEN dev "$H"; echo 0 >"$W/pr/keep-trailer"
run merge 8 "$H" "$T1" '修了 y' "$W/review"
m2="$(cat "$W/pr/merged")"
if [ "$rc" = 0 ] && grep -q "没有 Amp-Thread-ID 尾注：把合并提交 $m2 发给跟进线程 $T1" <<<"$out" && [ -z "$(git ls-remote --tags origin "track/${m2:0:12}/*")" ]; then echo "PASS merge：没有尾注就提示发给跟进线程"
else echo "FAIL merge 没尾注：$rc：$out"; FAILED=1; fi

# 读完指向、合并的那一刻被改成指向 main：合进了 main，报错、不登记
pr OPEN dev "$H"; echo main >"$W/pr/into"
run merge 10 "$H" "$T1" '修了 w' "$W/review"
m3="$(cat "$W/pr/merged")"
if [ "$rc" = 1 ] && grep -q '不在 dev 上' <<<"$out" && [ -z "$(git ls-remote --tags origin "track/${m3:0:12}/*")" ]; then echo "PASS merge：合进了别的分支就报错、不登记"
else echo "FAIL merge 合进别的分支：$rc：$out"; FAILED=1; fi

# 本人说了合：碰敏感位置也合
pr OPEN dev "$H"; echo .github/workflows/x.yml >>"$W/pr/files"
run merge 11 "$H" "$T1" '改了 CI' "$W/review" --owner-ok
if [ "$rc" = 0 ] && [ -f "$W/pr/merged" ]; then echo "PASS merge：本人同意后合敏感位置"; else echo "FAIL merge --owner-ok：$rc：$out"; FAILED=1; fi

# 对账：有人在 GitHub 上直接合了、没开跟进线程
git fetch -q origin dev; git checkout -q -B dev origin/dev
echo z >>panel/internal/x/pr.go; git add -A; git commit -q -m '直接合的 (#9)'; git push -q origin dev
c="$(git rev-parse HEAD)"
run reconcile
if [ "$rc" = 3 ] && grep -q "缺跟进线程：${c:0:12} 9 " <<<"$out" && ! grep -q "${m:0:12}" <<<"$out"; then echo "PASS reconcile：查出没有跟进线程的合并"
else echo "FAIL reconcile：$rc：$out"; FAILED=1; fi
bash .agents/skills/release/release.sh track "$c" "$T1" '补登记' >/dev/null
run reconcile
if [ "$rc" = 0 ]; then echo "PASS reconcile：补登记后清零"; else echo "FAIL reconcile 补登记后：$rc：$out"; FAILED=1; fi

# 接手（重做）：头不是审过的不评论；评论只留一次
nc() { { cat "$W/pr/comments-$1" 2>/dev/null || true; } | jq -s --arg k "<!-- pandora-pr:$2 -->" 'map(select(.user.login == "test" and (.body | contains($k)))) | length'; }
PH=2222222222222222222222222222222222222222
pr OPEN dev "$PH"; run takeover 12 "$H" --redo
if [ "$rc" = 2 ] && [ "$(nc 12 takeover)" = 0 ]; then echo "PASS takeover：头不是审过的不接手"; else echo "FAIL takeover 头变了：$rc：$out"; FAILED=1; fi
run takeover 12 "$PH" /tmp/x
if [ "$rc" = 1 ] && [ "$(nc 12 takeover)" = 0 ]; then echo "PASS takeover：只接受 --redo"; else echo "FAIL takeover 非重做：$rc：$out"; FAILED=1; fi
pr OPEN dev "$PH"; run takeover 12 "$PH" --redo; run takeover 12 "$PH" --redo
if [ "$rc" = 0 ] && [ "$(nc 12 takeover)" = 1 ]; then echo "PASS takeover --redo：重跑只留一次"; else echo "FAIL takeover --redo 重跑：$rc：$out"; FAILED=1; fi
pr OPEN dev "$PH"; touch "$W/pr/comment-slow"
bash .agents/skills/pr-intake/pr-merge.sh takeover 12 "$PH" --redo >/dev/null 2>&1 & bash .agents/skills/pr-intake/pr-merge.sh takeover 12 "$PH" --redo >/dev/null 2>&1 & wait
rm -f "$W/pr/comment-slow"; rc=0
if [ "$rc" = 0 ] && [ "$(nc 12 takeover)" = 1 ] && grep -q '在 dev 上重做一份' "$W/pr/comments-12"; then echo "PASS takeover --redo：并发也只留一次重做评论"
else echo "FAIL takeover --redo：$rc：$out"; FAILED=1; fi

# 关闭：不合并要一句不带链接的原因；重做要提交在 dev 上并署了贡献者的名；已合并的不关；重跑不重复评论
pr OPEN dev "$H"; run close 13 reject '详见 https://ampcode.com/threads/T-01a28858-3fab-7592-9806-090f41267d47'
if [ "$rc" = 1 ] && [ "$(nc 13 closed)" = 0 ] && [ "$(cat "$W/pr/state")" = OPEN ]; then echo "PASS close：原因带链接不关"; else echo "FAIL close 带链接：$rc：$out"; FAILED=1; fi
run close 13 reject '和现有的封禁规则冲突。'; run close 13 reject '和现有的封禁规则冲突。'
if [ "$rc" = 0 ] && [ "$(cat "$W/pr/state")" = CLOSED ] && [ "$(nc 13 closed)" = 1 ] \
  && jq -r .body "$W/pr/comments-13" | grep -qx '不合并：和现有的封禁规则冲突。这个 PR 就关掉了，谢谢你的贡献。'
then echo "PASS close reject：评论一次、关掉"; else echo "FAIL close reject：$rc：$out"; FAILED=1; fi
git fetch -q origin dev; git checkout -q -B dev origin/dev
echo r1 >>panel/internal/x/pr.go; git commit -q -am 'feat: 重做（没署名）'; r1="$(git rev-parse HEAD)"
echo r2 >>panel/internal/x/pr.go; git commit -q -am 'feat: 重做' -m 'Co-authored-by: contrib <194041947+contrib@users.noreply.github.com>'; r2="$(git rev-parse HEAD)"
git push -q origin "$r1:refs/heads/dev"
pr OPEN dev "$H"; run close 14 redo "$r2"
if [ "$rc" = 5 ] && [ "$(nc 14 closed)" = 0 ]; then echo "PASS close redo：重做还没进 dev 不关"; else echo "FAIL close redo 不在 dev：$rc：$out"; FAILED=1; fi
run close 14 redo "$r1"
if [ "$rc" = 5 ] && [ "$(nc 14 closed)" = 0 ] && grep -q '没署贡献者的名' <<<"$out"; then echo "PASS close redo：没署名不关"; else echo "FAIL close redo 没署名：$rc：$out"; FAILED=1; fi
git push -q origin "$r2:refs/heads/dev"; run close 14 redo "$r2"
if [ "$rc" = 0 ] && [ "$(cat "$W/pr/state")" = CLOSED ] && jq -r .body "$W/pr/comments-14" | grep -qx "已由 ${r2:0:12} 重做并合进 dev（提交里署了你的名），这个 PR 就关掉了。谢谢！"
then echo "PASS close redo：评论写重做提交、关掉"; else echo "FAIL close redo：$rc：$out"; FAILED=1; fi
pr MERGED dev "$H"; run close 15 reject '和现有的封禁规则冲突'
if [ "$rc" = 2 ] && [ "$(nc 15 closed)" = 0 ]; then echo "PASS close：已合并的不关"; else echo "FAIL close 已合并：$rc：$out"; FAILED=1; fi

# 超期：开了 72 小时以上、外部作者、没有维护者留的接手评论（贡献者自己贴的记号不算）
pr OPEN dev "$H"
jq -n '[{number: 20, author: {login: "contrib"}, createdAt: (now - 100*3600 | todate), title: "老的"},
        {number: 21, author: {login: "contrib"}, createdAt: (now - 100*3600 | todate), title: "接手了"},
        {number: 22, author: {login: "contrib"}, createdAt: (now - 73*3600 | todate), title: "自己贴记号"},
        {number: 23, author: {login: "contrib"}, createdAt: (now - 71*3600 | todate), title: "还没到"},
        {number: 24, author: {login: "test"}, createdAt: (now - 100*3600 | todate), title: "自己人"},
        {number: 26, author: {login: "kejixiaoqi666"}, createdAt: (now - 100*3600 | todate), title: "贡献者自己处理"},
        {number: 25, author: {login: "app/dependabot"}, createdAt: (now - 100*3600 | todate), title: "升级"}]' >"$W/pr/list"
jq -cn '{author_association: "OWNER", user: {login: "test"}, body: "x\n\n<!-- pandora-pr:takeover -->\n", id: 1}' >"$W/pr/comments-21"
jq -cn '{author_association: "MEMBER", user: {login: "contrib"}, body: "<!-- pandora-pr:takeover -->", id: 2}' >"$W/pr/comments-22"
run overdue
if [ "$rc" = 3 ] && [ "$out" = $'超期：#20 100 小时 contrib 老的\n超期：#22 73 小时 contrib 自己贴记号' ]; then echo "PASS overdue：只列超期没人接手的外部 PR"
else echo "FAIL overdue：$rc：$out"; FAILED=1; fi
echo '[]' >"$W/pr/list"; run overdue
if [ "$rc" = 0 ] && [ -z "$out" ]; then echo "PASS overdue：没有就不输出"; else echo "FAIL overdue 空：$rc：$out"; FAILED=1; fi
exit "$FAILED"
