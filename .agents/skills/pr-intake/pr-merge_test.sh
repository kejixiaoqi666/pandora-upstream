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
    j="{\"state\":\"\$(cat "\$st/state")\",\"baseRefName\":\"\$(cat "\$st/base")\",\"headRefOid\":\"\$(cat "\$st/head")\",\"mergeCommit\":{\"oid\":\"\$m\"}}"
    q=""; while [ \$# -gt 0 ]; do [ "\$1" != --jq ] || q="\$2"; shift; done
    printf '%s' "\$j" | jq -r "\$q" ;;
  "pr merge") b=""; h=""; while [ \$# -gt 0 ]; do case "\$1" in --body-file) b="\$2" ;; --match-head-commit) h="\$2" ;; esac; shift; done
    [ "\$h" = "\$(cat "\$st/head")" ] || exit 1
    d="\$(mktemp -d)"; git clone -q -b dev "$W/origin.git" "\$d"; mkdir -p "\$d/panel/internal/x"; echo pr >>"\$d/panel/internal/x/pr.go"
    msg="\$(cat "\$b")"; [ "\$(cat "\$st/keep-trailer" 2>/dev/null)" != 0 ] || msg="\$(head -n 1 "\$b")"
    git -C "\$d" add -A; git -C "\$d" commit -q -m "外部 PR (#7)" -m "\$msg"; git -C "\$d" push -q origin "HEAD:\$(cat "\$st/into" 2>/dev/null || echo dev)"
    git -C "\$d" rev-parse HEAD >"\$st/merged"; echo MERGED >"\$st/state"; rm -rf -- "\$d" ;;
  "api repos/test/pandora/commits/"*) echo 9 ;;
  *) echo "假 gh 不认识：\$*" >&2; exit 9 ;;
esac
EOF
chmod 0755 "$W/bin/gh"
export PATH="$W/bin:$PATH" GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test
pr() { mkdir -p "$W/pr"; echo "$1" >"$W/pr/state"; echo "$2" >"$W/pr/base"; echo "$3" >"$W/pr/head"; rm -f "$W/pr/merged" "$W/pr/keep-trailer" "$W/pr/into"; }

git init -q --bare "$W/origin.git"
git init -q -b dev "$W/repo"
cd "$W/repo"
git remote add origin "$W/origin.git"
mkdir -p .agents/skills/release .agents/skills/pr-intake
cp "$HERE/../release/release.sh" .agents/skills/release/
cp "$PM" .agents/skills/pr-intake/
git add -A; GIT_COMMITTER_DATE='2026-12-01T00:00:00Z' git commit -q -m base
git push -q origin dev dev:main
run() { rc=0; out="$(bash .agents/skills/pr-intake/pr-merge.sh "$@" 2>&1)" || rc=$?; }

# 头不是审过的 H：不合，什么都不做
pr OPEN dev 2222222222222222222222222222222222222222
run merge 7 "$H" "https://ampcode.com/threads/$T1" '修了 x'
if [ "$rc" = 2 ] && [ ! -f "$W/pr/merged" ]; then echo "PASS merge：头变了不合"; else echo "FAIL merge 头变了：$rc：$out"; FAILED=1; fi
pr OPEN main "$H"
run merge 7 "$H" "$T1" '修了 x'
if [ "$rc" = 2 ] && [ ! -f "$W/pr/merged" ]; then echo "PASS merge：指向 main 的不合"; else echo "FAIL merge 指向 main：$rc：$out"; FAILED=1; fi

# 正常合：尾注在、track/ 登记在，owners 查得到
pr OPEN dev "$H"
run merge 7 "$H" "https://ampcode.com/threads/$T1" '修了 x'
m="$(cat "$W/pr/merged")"
git fetch -q origin dev --tags
if [ "$rc" = 0 ] && [ "$(tail -n 1 <<<"$out")" = "merged $m $T1" ] && [ -n "$(git ls-remote --tags origin "track/${m:0:12}/$T1")" ] \
  && git log -1 --format=%B "$m" | grep -qx "Amp-Thread-ID: https://ampcode.com/threads/$T1"; then echo "PASS merge：合并、尾注、登记一步做完"
else echo "FAIL merge：$rc：$out"; FAILED=1; fi
# 重跑（上次中途断了）：不再合，照样成功
run merge 7 "$H" "$T1" '修了 x'
if [ "$rc" = 0 ] && [ "$(tail -n 1 <<<"$out")" = "merged $m $T1" ]; then echo "PASS merge：重跑不出错"; else echo "FAIL merge 重跑：$rc：$out"; FAILED=1; fi

# GitHub 没照正文写尾注：靠 track/ 登记照样找得到
pr OPEN dev "$H"; echo 0 >"$W/pr/keep-trailer"
run merge 8 "$H" "$T1" '修了 y'
m2="$(cat "$W/pr/merged")"
if [ "$rc" = 0 ] && grep -q '没有 Amp-Thread-ID 尾注' <<<"$out" && [ -n "$(git ls-remote --tags origin "track/${m2:0:12}/$T1")" ]; then echo "PASS merge：没有尾注也登记上"
else echo "FAIL merge 没尾注：$rc：$out"; FAILED=1; fi

# 读完指向、合并的那一刻被改成指向 main：合进了 main，报错、不登记
pr OPEN dev "$H"; echo main >"$W/pr/into"
run merge 10 "$H" "$T1" '修了 w'
m3="$(cat "$W/pr/merged")"
if [ "$rc" = 1 ] && grep -q '不在 dev 上' <<<"$out" && [ -z "$(git ls-remote --tags origin "track/${m3:0:12}/*")" ]; then echo "PASS merge：合进了别的分支就报错、不登记"
else echo "FAIL merge 合进别的分支：$rc：$out"; FAILED=1; fi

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
