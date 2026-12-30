#!/usr/bin/env bash
# 仓库 Actions 缓存的清理。cache-gc.yml 每天调用一次；本地有 gh 登录（带 actions 写权限）时也能直接跑。
# 删哪些、「前缀」怎么认，规则写在 .github/workflows/cache-gc.yml 的文件头，这里只是实现，两边成对改。
# 写缓存的分支与各自写的种类读 .github/actions/branch-cache/writers：表里的分支、列出的种类每组留最新一份，
# 不在表里的 ref（含 main）下全删，表里的分支上不归它写的种类也删。
# 契约用例：cache-gc_test.sh。
#
# 定时与手动触发只认默认分支（main）上的 cache-gc.yml：本文件进 main 之前，要正式清理就在本地跑
#   bash .github/scripts/cache-gc.sh run            （先加 --dry-run 看一眼计划）
#
# 用法（仓库任意目录）：
#   cache-gc.sh plan <caches.json>   只按规则出计划，不连网（写缓存的分支照样读 writers）。输入是 gh cache list --json id,key,ref,sizeInBytes,createdAt,version
#                                    的输出；每行一条 TSV：动作(keep/delete) ref key MB 创建时间 原因 id
#   cache-gc.sh run [--dry-run]      拉仓库当前的缓存列表、出计划、按计划删（--dry-run 只打印），
#                                    用量写进 $GITHUB_STEP_SUMMARY（本地没有这个变量时打到标准输出）
set -euo pipefail
# CACHE_GC_WRITERS_FILE 只给契约用例换一张表用
WRITERS_FILE="${CACHE_GC_WRITERS_FILE:-$(cd "$(dirname "$0")/.." && pwd -P)/actions/branch-cache/writers}"

# 写缓存的分支 → JSON 对象 {"refs/heads/dev": ["go", "npm", "playwright"], ...}
writers() {
  grep -vE '^[[:space:]]*(#|$)' "$WRITERS_FILE" \
    | jq -R 'split(" ") | map(select(. != "")) | {("refs/heads/" + .[0]): .[1:]}' | jq -sc 'add // {}'
}

# 键 → 前缀与种类；认不出的键给 null，在写缓存的分支上一律不动
plan() {
  jq -r --argjson writers "$(writers)" '
    def prefix_of:
      if test("^go-.+-go[0-9][^-]*-[0-9a-f]+(-[0-9a-f]{40})?$") then capture("^(?<p>go-.+-go)[0-9]").p
      elif test("^gomod-.+-[0-9a-f]{16}$") then capture("^(?<p>gomod-.+-)[0-9a-f]{16}$").p
      elif test("^npm-.+-[0-9a-f]{64}$") then capture("^(?<p>npm-.+-)[0-9a-f]{64}$").p
      elif test("^playwright-.+-[0-9]+(\\.[0-9]+)*$") then capture("^(?<p>playwright-.+-)[0-9]+(\\.[0-9]+)*$").p
      elif test("^golangci-lint\\.cache-.+-[0-9]+-[0-9a-f]+$") then capture("^(?<p>golangci-lint\\.cache-.+-)[0-9]+-[0-9a-f]+$").p
      elif test("^node-cache-.+-[0-9a-f]{64}$") then capture("^(?<p>node-cache-.+-)[0-9a-f]{64}$").p
      else null end;
    # 种类与 writers 里的写法一致；golangci 跟着 Go 走，setup-node 的旧键算 npm
    def kind_of:
      if test("^(go|gomod|golangci-lint\\.cache)-") then "go"
      elif test("^(npm|node-cache)-") then "npm"
      elif test("^playwright-") then "playwright"
      else null end;
    [ .[] | . + {p: (.key | prefix_of), k: (.key | kind_of)} ]
    # 认不出的键各自一组（按 id），所以都是本组最新、都保留
    | group_by([.ref, (.p // ("\u0000" + (.id | tostring)))])
    | map(sort_by(.createdAt) | reverse | to_entries | map(
        .key as $i | .value
        | if ($writers[.ref] == null) then . + {action: "delete", why: "不写缓存的 ref（PR、main 等别的分支、标签）下不留"}
          elif (.k != null and (.k as $k | $writers[.ref] | index($k) | not)) then . + {action: "delete", why: "这个分支不写这类缓存"}
          elif .p == null then . + {action: "keep", why: "认不出前缀，不动"}
          elif $i == 0 then . + {action: "keep", why: "同组最新"}
          else . + {action: "delete", why: "同组有更新的一份"} end))
    | add // []
    | sort_by(.ref, .action, .key)[]
    | [.action, .ref, .key, (.sizeInBytes / 1048576 | floor), .createdAt, .why, .id] | @tsv' "$1"
}

run() {
  local dry=0
  if [ "${1:-}" = "--dry-run" ]; then dry=1; fi
  local repo="${GITHUB_REPOSITORY:-$(gh repo view --json nameWithOwner -q .nameWithOwner)}"
  # 不用 local：EXIT 时函数已经返回，trap 里还要用它
  tmp="$(mktemp -d)"
  trap 'rm -rf -- "$tmp"' EXIT
  local fields=id,key,ref,sizeInBytes,createdAt,version
  gh cache list -R "$repo" --limit 10000 --json "$fields" > "$tmp/before.json"
  plan "$tmp/before.json" > "$tmp/plan.tsv"

  printf '%s\n' "计划（$(jq length "$tmp/before.json") 份缓存；dry_run=${dry}）："
  awk -F'\t' '{printf "%-6s %-36s %6s MB  %s  %s  （%s）\n", $1, $2, $4, $5, $3, $6}' "$tmp/plan.tsv"

  local failed=0 id key
  if [ "$dry" = 0 ]; then
    while IFS=$'\t' read -r _ _ key _ _ _ id; do
      # 按 id 删：按键删会把别的 ref 下同名的缓存一起删掉
      if ! gh cache delete "$id" -R "$repo" >/dev/null 2>"$tmp/err"; then
        # gh 2.x 报「X Could not find a cache matching <id>」；面板与节点端两个 workflow 的清理 job 同时跑，
        # 另一边先删掉了同一份也是这句（12-28 dev 因此红过一次）
        if grep -qiE 'not found|could not find a cache matching|HTTP 404' "$tmp/err"; then
          echo "已经不在了（另一边的清理刚删掉，或刚被 GitHub 淘汰）：$key"
        else
          echo "::error::删除失败：$key（id $id）：$(cat "$tmp/err")"
          failed=$((failed + 1))
        fi
      fi
    done < <(awk -F'\t' '$1 == "delete"' "$tmp/plan.tsv")
  fi

  # 用量：dry_run 时「之后」是照计划推算的；真删时重新拉一遍
  if [ "$dry" = 0 ]; then
    gh cache list -R "$repo" --limit 10000 --json "$fields" > "$tmp/after.json"
  else
    awk -F'\t' '$1 == "keep" {print $7}' "$tmp/plan.tsv" | jq -R 'tonumber' | jq -s . > "$tmp/keep.json"
    jq --slurpfile k "$tmp/keep.json" '[.[] | select(.id as $i | any($k[0][]; . == $i))]' "$tmp/before.json" > "$tmp/after.json"
  fi
  local summary="${GITHUB_STEP_SUMMARY:-/dev/stdout}"
  {
    echo "## Actions 缓存用量（dry_run=${dry}）"
    echo
    echo "删 $(awk -F'\t' '$1 == "delete"' "$tmp/plan.tsv" | wc -l) 份，留 $(awk -F'\t' '$1 == "keep"' "$tmp/plan.tsv" | wc -l) 份。单位 MB（1 MB = 1048576 字节）。"
    echo
    echo "| ref | 之前 | 之后 |"
    echo "|---|---|---|"
    jq -r -n --slurpfile b "$tmp/before.json" --slurpfile a "$tmp/after.json" '
      def by_ref(x): x | group_by(.ref) | map({key: .[0].ref, value: (map(.sizeInBytes) | add)}) | from_entries;
      by_ref($b[0]) as $B | by_ref($a[0]) as $A
      | ($B + $A | keys[]) as $r
      | "| \($r) | \(($B[$r] // 0) / 1048576 | floor) | \(($A[$r] // 0) / 1048576 | floor) |"'
    jq -r -n --slurpfile b "$tmp/before.json" --slurpfile a "$tmp/after.json" '
      "| **合计** | **\($b[0] | map(.sizeInBytes) | add // 0 | ./1048576 | floor)** | **\($a[0] | map(.sizeInBytes) | add // 0 | ./1048576 | floor)** |"'
  } >> "$summary"

  # 配额是 10 GB，超过就按最久未用淘汰；之后（dry_run 时是推算的）还超过 8 GB 就提醒
  local total
  total="$(jq '[.[].sizeInBytes] | add // 0' "$tmp/after.json")"
  if [ "$total" -gt $((8 * 1024 * 1024 * 1024)) ]; then
    echo "::warning::Actions 缓存清理后仍有 $((total / 1048576)) MB，超过 8 GB（配额 10 GB，超了按最久未用淘汰）"
  fi
  [ "$failed" = 0 ]
}

case "${1:-}" in
  plan) plan "$2" ;;
  run) shift; run "$@" ;;
  *) echo "用法：$0 plan <caches.json> | run [--dry-run]" >&2; exit 2 ;;
esac
