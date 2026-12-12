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
      \"headRepositoryOwner\":{\"login\":\"\$(cat "\$st/owner" 2>/dev/null || echo fork)\"},\"headRepository\":{\"name\":\"pandora\"},\"headRefName\":\"fix\",\"changedFiles\":\$(cat "\$st/changed" 2>/dev/null || grep -c . "\$st/files")}"
    q=""; while [ \$# -gt 0 ]; do [ "\$1" != --jq ] || q="\$2"; shift; done
    printf '%s' "\$j" | jq -r "\$q" ;;
  "pr merge") b=""; h=""; while [ \$# -gt 0 ]; do case "\$1" in --body-file) b="\$2" ;; --match-head-commit) h="\$2" ;; esac; shift; done
    [ "\$h" = "\$(cat "\$st/head")" ] || exit 1
    d="\$(mktemp -d)"; git clone -q -b dev "$W/origin.git" "\$d"; mkdir -p "\$d/panel/internal/x"; echo pr >>"\$d/panel/internal/x/pr.go"
    msg="\$(cat "\$b")"; [ "\$(cat "\$st/keep-trailer" 2>/dev/null)" != 0 ] || msg="\$(head -n 1 "\$b")"
    git -C "\$d" add -A; git -C "\$d" commit -q -m "外部 PR (#7)" -m "\$msg"; git -C "\$d" push -q origin "HEAD:\$(cat "\$st/into" 2>/dev/null || echo dev)"
    git -C "\$d" rev-parse HEAD >"\$st/merged"; echo MERGED >"\$st/state"; rm -rf -- "\$d" ;;
  "api repos/test/pandora/commits/"*) echo 9 ;;
  "api repos/test/pandora/pulls?"*) cat "\$st/same" 2>/dev/null || echo 1 ;;
  "api --paginate") url="\$3"; q=""; while [ \$# -gt 0 ]; do [ "\$1" != --jq ] || q="\$2"; shift; done
    case "\$url" in
      */pulls/*/files*) jq -R -s -c 'split("\\n") | map(select(length > 0) | split(" ") | {filename: .[0], previous_filename: .[1]})' "\$st/files" | jq -r "\$q" ;;
      */timeline*) { cat "\$st/timeline" 2>/dev/null || echo '[]'; } | jq -r "\$q" ;;
      *actions/runs*) [ ! -f "\$st/runs-fail" ] || exit 1; jq -c '{workflow_runs: .}' "\$st/runs" | jq -r "\$q" ;;
      *) echo "假 gh 不认识：\$url" >&2; exit 9 ;;
    esac ;;

  *) echo "假 gh 不认识：\$*" >&2; exit 9 ;;
esac
EOF
chmod 0755 "$W/bin/gh"
export PATH="$W/bin:$PATH" GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test
pr() { mkdir -p "$W/pr"; echo "$1" >"$W/pr/state"; echo "$2" >"$W/pr/base"; echo "$3" >"$W/pr/head"; rm -f "$W/pr/merged" "$W/pr/keep-trailer" "$W/pr/into" "$W/pr/runs-fail" "$W/pr/same" "$W/pr/timeline" "$W/pr/changed" "$W/pr/owner"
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

# 正常合：尾注在、track/ 登记在，owners 查得到
pr OPEN dev "$H"
run merge 7 "$H" "https://ampcode.com/threads/$T1" '修了 x' "$W/review"
m="$(cat "$W/pr/merged")"
git fetch -q origin dev --tags
if [ "$rc" = 0 ] && [ "$(tail -n 1 <<<"$out")" = "merged $m $T1" ] && [ -n "$(git ls-remote --tags origin "track/${m:0:12}/$T1")" ] \
  && git log -1 --format=%B "$m" | grep -qx "Amp-Thread-ID: https://ampcode.com/threads/$T1"; then echo "PASS merge：合并、尾注、登记一步做完"
else echo "FAIL merge：$rc：$out"; FAILED=1; fi
# 重跑（上次中途断了）：不再合，照样成功
run merge 7 "$H" "$T1" '修了 x' "$W/review"
if [ "$rc" = 0 ] && [ "$(tail -n 1 <<<"$out")" = "merged $m $T1" ]; then echo "PASS merge：重跑不出错"; else echo "FAIL merge 重跑：$rc：$out"; FAILED=1; fi

# GitHub 没照正文写尾注：靠 track/ 登记照样找得到
pr OPEN dev "$H"; echo 0 >"$W/pr/keep-trailer"
run merge 8 "$H" "$T1" '修了 y' "$W/review"
m2="$(cat "$W/pr/merged")"
if [ "$rc" = 0 ] && grep -q '没有 Amp-Thread-ID 尾注' <<<"$out" && [ -n "$(git ls-remote --tags origin "track/${m2:0:12}/$T1")" ]; then echo "PASS merge：没有尾注也登记上"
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
exit "$FAILED"
