#!/usr/bin/env bash
# 把一个提交的 CI 失败压成一页：GitHub Actions 上每个失败 run 的失败测试与首条报错、已知偶发项。
# 用法：triage.sh <sha 或分支> [输出目录] [分支]   只读；完整失败日志存进输出目录（默认 $TMPDIR/ci-triage-<sha>）。
#   同一个 sha 推到两个分支时 gh run list --commit 会把别的分支的 run 也列出来：
#   第一个参数是分支名时只取这个分支的 run；是 sha 时用第三个参数（或环境变量 CI_BRANCH）指定分支，
#   不指定就列出全部并标出 headBranch，跨了多个分支会提示。
#   浏览器购买路径步骤红了时，另取整个 run 的日志（<id>.full.log）读结果表，按失败 / 已登记 fixme / 未执行分开。
set -euo pipefail
ref="${1:?sha 或分支}"
repo="$(gh repo view --json nameWithOwner -q .nameWithOwner)"
git fetch -q origin 2>/dev/null || true
branch="${3:-${CI_BRANCH:-}}"
if git rev-parse -q --verify "origin/$ref" >/dev/null; then sha="$(git rev-parse "origin/$ref")"; branch="${branch:-$ref}"; else sha="$(git rev-parse "$ref")"; fi
out="${2:-${TMPDIR:-/tmp}/ci-triage-${sha:0:12}}"
mkdir -p "$out"
echo "提交 $(git log -1 --format='%h %s' "$sha")"
echo "日志目录 $out"

echo
echo "== GitHub Actions"
runs="$(gh run list -R "$repo" --commit "$sha" ${branch:+--branch "$branch"} --json databaseId,name,conclusion,status,headBranch,createdAt,event \
  --jq '.[] | "\(.databaseId)\t\(.name)\t\(.status)/\(.conclusion)\t\(.headBranch)\t\(.createdAt)\t\(.event)"')"
[ -n "$runs" ] || { echo "  ${branch:+分支 $branch 上}这个提交没有 run（工作分支还没开 PR、路径过滤没触发，或一次推多个提交时只有最新那个有 run）"; exit 0; }
[ -z "$branch" ] || echo "  只取分支 $branch 的 run"
printf '%s\n' "$runs" | awk -F'\t' '{printf "  %s  %s  %s  [%s]\n", $1, $2, $3, $4}'
if [ -z "$branch" ] && [ "$(printf '%s\n' "$runs" | cut -f4 | sort -u | wc -l)" -gt 1 ]; then
  echo "  注意：这个提交在多个分支都有 run（见方括号里的 headBranch），别把别的分支的红算到当前分支上；用第三个参数指定分支重跑"
fi

# 红了先分清是谁先弄红的。发版绿灯闸按 workflow 取提交顺序上最新的一次 push run（.github/scripts/release-gate.sh），
# 所以同一个 workflow 在这次推送之前最近的那次已经红着，这次就是接着它的红：往回找到最早红的那次，报出提交与跟进线程，
# 比两边的失败步骤，再看之后转绿了没有。查不到历史、紧挨着的前一次还没跑完时照实说，不下结论。
# PR 的 run 测的是分支合进 dev 之后的样子：它开跑时 dev 上这个 workflow 已经红着，PR 上多半跟着红，同样报出来；
# dev 在它开跑之后才红的不算（测的不是那个 dev）。手动、定时触发的 run 不判。
failed_steps() { # <run id>：失败的 job 与它最先失败的那一步，排好序拼成一行
  # 只取最先失败的：后面带 always() 的收尾步骤（写 job summary、传产物）常跟着红，同一个原因在两次 run 里跟着红的收尾步骤不一样
  # （12-24 界面守卫超时：第一次红在 head 比截图，之后几次红在 base 写快照，summary.md 没写出来，Job summary 一步才跟着红）
  gh api "repos/$repo/actions/runs/$1/jobs?filter=latest&per_page=100" --jq '
    [.jobs[] | select(.conclusion == "failure" or .conclusion == "timed_out" or .conclusion == "cancelled")
      | .name + " › " + ([.steps[]? | select(.conclusion == "failure" or .conclusion == "timed_out" or .conclusion == "cancelled") | .name] | first // "-")]
    | sort | join("；")' 2>/dev/null || true
}
lineage() { # <workflow 名> <这次的 run id> <这次 run 的创建时间> <dev 或 pr>
  local wf=$1 id=$2 at=$3 mode=$4 mine=$5 hist rows verdict kind a b c d e theirs tid tail_note before_me="这次推送之前"
  local first_id="" first_sha="" n=0 green="-" unsure="-" waiting=0 now="" now_sha=""
  local fields='.[] | [.databaseId, .headSha, .status, (.conclusion // "-"), $side] | @tsv'
  echo "-- 是不是接着别人的红"
  hist="$(git rev-list --first-parent -n 600 origin/dev 2>/dev/null)" || hist=""
  if [ "$mode" = dev ] && ! grep -qx "$sha" <<<"$hist"; then echo "  不判：提交不在 origin/dev 最近 600 个提交里"; return 0; fi
  # 按这次 run 的创建时间分两头取（不是「最近 N 次」：排查隔了一阵的提交时，最近的 run 里没有它前后的那几次）
  if ! rows="$(gh run list -R "$repo" --workflow "$wf" --branch dev --event push --created "<=$at" --limit 40 \
      --json databaseId,headSha,status,conclusion --jq "\"before\" as \$side | $fields" &&
    gh run list -R "$repo" --workflow "$wf" --branch dev --event push --created ">=$at" --limit 100 \
      --json databaseId,headSha,status,conclusion --jq "\"after\" as \$side | $fields")"; then
    echo "  不判：查不到这个 workflow 在 dev 上的历史"; return 0
  fi
  verdict="$(printf '%s\n--\n%s\n' "$hist" "$rows" | python3 -c '
import sys
sha, mode, self_id = sys.argv[1:4]
hist, rows = sys.stdin.read().split("\n--\n", 1)
order = {s: i for i, s in enumerate(hist.split())}  # 0 是最新的提交
ok = {"success", "skipped", "neutral"}  # 同发版绿灯闸：被取消的不算通过
runs = {}
for line in rows.splitlines():
    p = line.split("\t")
    if len(p) == 5 and p[1] in order and p[0] != self_id:
        # 两头的查询都含创建时间正好相同的 run：先查到的（before）为准
        runs.setdefault(p[0], {"id": p[0], "sha": p[1], "done": p[2] == "completed", "ok": p[3] in ok, "idx": order[p[1]], "side": p[4]})
runs = list(runs.values())
if mode == "dev":  # 按提交先后分：这次推送之前的、之后的
    me = order[sha]
    before = [r for r in runs if r["idx"] > me]
    after = [r for r in runs if r["idx"] < me]
else:  # PR 的头不在 dev 上，按这次 run 开跑的时刻分
    before = [r for r in runs if r["side"] == "before"]
    after = [r for r in runs if r["side"] == "after"]
chain, green, unsure, waiting = [], None, None, 0
for r in sorted(before, key=lambda r: r["idx"]):  # 离得近的在前
    if not r["done"]:
        if chain:  # 往回数到一次没跑完的：最早红的是哪次说不准，链先停在这
            unsure = r
            break
        waiting += 1
    elif r["ok"]:
        green = r
        break
    else:
        chain.append(r)
if waiting:  # 紧挨着的前一次没跑完：它绿了这次就是新弄红的，它红了这次才是接着的，现在判不了
    print("waiting", waiting, sep="\t")
elif chain:
    print("inherited", chain[-1]["id"], chain[-1]["sha"], len(chain), green["sha"] if green else "-", unsure["sha"] if unsure else "-", sep="\t")
else:
    print("new", green["sha"] if green else "-", sep="\t")
state = ("latest", sha)
for r in sorted(after, key=lambda r: -r["idx"]):  # 离得近的在前
    if not r["done"]:
        state = ("pending", r["sha"])
    elif r["ok"]:
        state = ("green", r["sha"])
        break
    else:
        state = ("red", r["sha"])
print("now", *state, sep="\t")
' "$sha" "$mode" "$id")" || { echo "  不判：算不出这个 workflow 的先后"; return 0; }
  while IFS=$'\t' read -r kind a b c d e; do
    case "$kind" in
      inherited) first_id=$a; first_sha=$b; n=$c; green=$d; unsure=$e ;;
      new) green=$a ;;
      waiting) waiting=$a ;;
      now) now=$a; now_sha=$b ;;
    esac
  done <<<"$verdict"
  [ "$mode" = dev ] || before_me="这次 run 开跑之前 dev 上"
  if [ "$waiting" -gt 0 ]; then
    echo "  暂时不判：${before_me}还有 ${waiting} 次推送的 run 没跑完，等它们出结果后重跑本脚本。"
  elif [ -n "$first_sha" ]; then
    tail_note=""
    [ "$green" = - ] || tail_note="，再往前 ${green:0:9} 是绿的"
    [ "$unsure" = - ] || tail_note="，再往前 ${unsure:0:9} 的 run 还没跑完"
    if [ "$mode" = dev ]; then echo "  接着 ${first_sha:0:9} 的红：dev 上这个 workflow 从它起已经连着红了 ${n} 次推送${tail_note}。"
    else echo "  这次 run 开跑时 dev 上这个 workflow 就红着：从 ${first_sha:0:9} 起连着红了 ${n} 次推送${tail_note}。"; fi
    tid="$(git log -1 --format=%B "$first_sha" | grep -oE 'Amp-Thread-ID: .*T-[0-9a-f-]{36}' | grep -oE 'T-[0-9a-f-]{36}' | head -n 1 || true)"
    echo "  先红的提交：$(git log -1 --format=%s "$first_sha")；跟进线程 ${tid:-没有尾注}"
    theirs="$(failed_steps "$first_id")"
    if [ -z "$mine" ] || [ -z "$theirs" ]; then echo "  失败步骤没查到，自己对一下两边的 run：$id 与 $first_id"
    elif [ "$mine" = "$theirs" ]; then echo "  失败步骤和它相同：$mine。再对照 run $first_id 和 $id 的失败测试与报错，同一步也可能有新问题。"
    else echo "  失败步骤和它不同（这次可能另有问题，照下面查）：这次「$mine」，它「$theirs」"; fi
  elif [ "$mode" = dev ]; then
    echo "  这次推送新弄红的：$([ "$green" = - ] && echo "dev 上这个 workflow 之前没查到 run" || echo "之前最近一次（${green:0:9}）是绿的")。"
  else
    echo "  这条分支自己的红：$([ "$green" = - ] && echo "这次 run 开跑之前 dev 上这个 workflow 没查到 run" || echo "这次 run 开跑时 dev 上这个 workflow 最近一次（${green:0:9}）是绿的")。"
    return 0
  fi
  case "$now" in
    green) echo "  之后：dev 上这个 workflow 在 ${now_sha:0:9} 转绿了。" ;;
    red) echo "  之后：dev 上这个 workflow 还红着（最新一次在 ${now_sha:0:9}）。" ;;
    pending) echo "  之后：dev 上这个 workflow 最新一次（${now_sha:0:9}）还在跑。" ;;
    *) echo "  之后：dev 上这个 workflow 还没有新的 run$([ "$mode" != dev ] || echo "，这次就是最新的一次")。" ;;
  esac
}

printf '%s\n' "$runs" | while IFS=$'\t' read -r id name state head_branch created event; do
  case "$state" in */failure|*/cancelled|*/timed_out) ;; *) continue ;; esac
  log="$out/$id.log"
  gh run view "$id" -R "$repo" --log-failed > "$log" 2>&1 || true
  # 去掉「job<TAB>step<TAB>时间戳 」前缀与颜色码，只留正文
  clean="$out/$id.txt"
  # BSD sed 不认 \t，用 perl
  perl -pe 's/^[^\t]*\t[^\t]*\t\x{FEFF}?[0-9TZ:.-]+ //; s/\e\[[0-9;]*m//g; s/\^\[\[[0-9;]*m//g' "$log" > "$clean"
  echo
  echo "== 失败 run $id「$name」（$state）"
  steps="$(failed_steps "$id")"
  case "$event/$head_branch" in
    push/dev) lineage "$name" "$id" "$created" dev "$steps" ;;
    pull_request/*) lineage "$name" "$id" "$created" pr "$steps" ;;
  esac
  echo "-- 失败步骤"
  echo "  ${steps:-没查到失败步骤，查看 run $id 的日志}"
  grep -E '^##\[error\]' "$clean" | sort -u | head -8 | sed 's/^/  /' || true
  echo "-- Go 失败测试（含首条报错）"
  # 普通输出先印 FAIL 再印报错；-v 先印 RUN 和报错，最后印 FAIL。
  awk '
    /^=== (RUN|CONT|NAME) +/ { active=$3; pending=""; next }
    /^[[:space:]]*--- FAIL: / {
      if (++n > 20) exit
      print "  " $0
      pending=$3; active=""
      if (first[pending] != "") { print "    → " first[pending]; delete first[pending]; pending="" }
      next
    }
    /^(===|[[:space:]]*--- |FAIL|ok[[:space:]])/ { active=pending=""; next }
    /_test\.go:[0-9]+:/ {
      sub(/^[[:space:]]+/, "")
      if (pending != "") { print "    → " $0; pending="" }
      else if (active != "" && !(active in first)) first[active]=$0
    }
  ' "$clean"
  echo "-- SQL 报错"
  grep -oE 'ERROR: [^(]{0,120}\(SQLSTATE [0-9A-Z]+\)' "$clean" | sort | uniq -c | sort -rn | head -8 | sed 's/^/  /' || true
  echo "-- 前端 vitest"
  grep -E '^ *FAIL +tests/|Failed Tests|Tests +[0-9]+ failed' "$clean" | sort -u | head -10 | sed 's/^/  /' || true
  grep -E 'Serialized Error|返回 [0-9]{3} ' "$clean" | sort -u | head -5 | sed 's/^/  /' || true
  echo "-- e2e 脚本与不变量"
  grep -E '\[FAIL\]|_e2e\.sh 失败|invariants\.sql 失败' "$clean" | head -12 | sed 's/^/  /' || true
  # 浏览器购买路径（panel-smoke 的 Playwright 步骤，见 .agents/rules/frontend-browser-e2e.md）
  if grep -qE $'\tBrowser purchase paths' "$log"; then
    echo "-- 浏览器购买路径（Playwright）"
    grep -E '^ *[0-9]+\) (\[chromium\] › )?tests/browser/|^ *[0-9]+ (failed|flaky|skipped|passed|did not run)|Error in global setup' "$clean" \
      | perl -CSD -Mutf8 -pe 's/ *─+$//' | head -15 | sed 's/^/  /' || true
    grep -E '^ *(Error|TimeoutError): ' "$clean" | awk '!seen[$0]++' | head -6 | sed 's/^ */  报错 → /' || true
    # 前提没满足：种子、最低付款额、限流、SQL 夹具。这类先查栈与种子，不是页面回归
    grep -oE '用户端报价的最低付款额 90 秒内没变成 100[^"]{0,40}|套餐 [^ ]+ 没发布出去|SQL 夹具「[^」]+」失败|返回 429|rate_limited' "$clean" \
      | sort | uniq -c | head -6 | sed 's/^/  前提未满足：/' || true
    # 结果表在「Browser path table」步骤的输出里（那步自己是绿的，--log-failed 不含），取整个 run 的日志
    full="$out/$id.full.log"
    [ -s "$full" ] || gh run view "$id" -R "$repo" --log > "$full" 2>/dev/null || true
    awk -F'\t' '$2 ~ /Browser path table/ {print $3}' "$full" | perl -CSD -pe 's/^\x{FEFF}?[0-9TZ:.-]+ //' \
      | python3 -c '
import sys
rows = [l.rstrip("\n") for l in sys.stdin if l.startswith("| ") and l.rstrip().endswith("|")]
by = {}
for r in rows:
    cells = [c.strip() for c in r.strip().strip("|").split(" | ")]
    by.setdefault(cells[-1], []).append(cells)
if not rows:
    print("结果表没取到（步骤没跑到、或日志已过期）")
    sys.exit()
print("结果表：" + "，".join(f"{k} {len(v)}" for k, v in by.items()))
for c in by.get("失败", [])[:10]:
    print(f"失败（这次红的原因）{c[0]}：{c[1][:150]}")
if by.get("失败（产品问题）"):
    print("失败（产品问题）= PRODUCT_ISSUES 里已登记的 test.fixme，不是这次红的原因：" + "、".join(c[0].split()[0] for c in by["失败（产品问题）"]))
if by.get("未执行"):
    print("未执行 = 同一个 test 里前一步失败、或在步骤之外就报错（登录、种子），看上面的报错：" + "、".join(c[0].split()[0] for c in by["未执行"]))
' | sed 's/^/  /' || true
    echo "  截图与 trace 在产物 browser-paths（十几到几十 MB，按需下）：gh run download $id -R $repo -n browser-paths -D $out/$id-browser"
    echo "  看 shots/<步骤>-fail.png 与 test-results/*/trace.zip（npx playwright show-trace <trace.zip>）"
  fi
  echo "-- 已知偶发"
  if grep -qE 'recent account payments have failed|spending limit needs to be increased' "$log"; then
    echo "  Actions 没启动（付款问题）：gh run rerun $id -R $repo"
  fi
done
