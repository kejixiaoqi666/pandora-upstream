#!/usr/bin/env bash
# cache-gc.sh plan 的契约用例：一份造出来的缓存列表，逐条核「留 / 删」。
#   - Go：名字互为前缀的（pdnd 与 pdnd-lint、pdnd-race）、两个架构，各算各的；同名下 go.sum 或 Go 版本变了的旧份删掉
#   - golangci：按工作目录分组，换了周期号（2968 → 2969）的旧份删掉；playwright 换了版本的旧份删掉；npm 换了锁文件哈希的删掉
#   - Go 带提交的键（go-cache 每次推送重存一份）：同名下只留最新创建的，没带提交的旧格式与它同组、一起删；名字只差分片的（panel-race-app 与 panel-race-rest）各算各的
#   - 模块缓存 gomod-<OS>-<ARCH>-<模块组合>-<哈希>：组合互为前缀的（panel 与 panel_pdnd）各算各的
#   - 同一前缀下 version 不同（缓存路径改过）也只留最新一份；同一个键前缀在不同 ref 下互不影响；写缓存的分支上认不出的键不动
#   - 不写缓存的 ref 下全删：main、PR ref、别的分支（哪怕名字以写缓存的分支开头）、标签
#   - 写缓存的分支只留它写的种类：用例自带的写缓存表里 feat/frontend 只写 npm 与 playwright，它下面的 go-*、gomod-*、golangci 删掉
#   - 「最新」看创建时间，不看最近访问时间（actions/cache 按前缀恢复时取的就是最新创建的那份）
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
T="$(mktemp -d)"
trap 'rm -rf -- "$T"' EXIT

# 用例自带写缓存表，不跟仓库里的 writers 走：dev 写全套，feat/frontend 只写 npm 与 playwright
printf 'dev go npm playwright\nfeat/frontend npm playwright\n' > "$T/writers"
export CACHE_GC_WRITERS_FILE="$T/writers"

H40=3a907b65cd519d2ec0aeed0b40ed7673fc2b4292
H40B=0000000000000000000000000000000000000001
H64=44fb9f613a19906389828a47c285263c583fc772c0bf42c8be0bec59ec1dafad
H64B=0000000000000000000000000000000000000000000000000000000000000001
# id 编号：期望留下的是 1xx，期望删掉的是 2xx
cat > "$T/caches.json" <<EOF
[
  {"id":101,"ref":"refs/heads/dev","key":"go-Linux-X64-pdnd-go1.26.11-bbbbbbbbbbbbbbbb","version":"v1","sizeInBytes":1,"createdAt":"2026-12-02T00:00:00Z","lastAccessedAt":"2026-12-02T00:00:00Z"},
  {"id":201,"ref":"refs/heads/dev","key":"go-Linux-X64-pdnd-go1.26.11-aaaaaaaaaaaaaaaa","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-03T00:00:00Z"},
  {"id":202,"ref":"refs/heads/dev","key":"go-Linux-X64-pdnd-go1.26.10-cccccccccccccccc","version":"v1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":102,"ref":"refs/heads/dev","key":"go-Linux-X64-pdnd-lint-go1.26.11-aaaaaaaaaaaaaaaa","version":"v1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":103,"ref":"refs/heads/dev","key":"go-Linux-X64-pdnd-race-go1.26.11-aaaaaaaaaaaaaaaa","version":"v1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":104,"ref":"refs/heads/dev","key":"go-Linux-ARM64-pdnd-race-go1.26.11-aaaaaaaaaaaaaaaa","version":"v1","sizeInBytes":1,"createdAt":"2026-10-01T00:00:00Z","lastAccessedAt":"2026-10-01T00:00:00Z"},
  {"id":214,"ref":"refs/heads/main","key":"go-Linux-X64-pdnd-go1.26.11-aaaaaaaaaaaaaaaa","version":"v1","sizeInBytes":1,"createdAt":"2026-10-01T00:00:00Z","lastAccessedAt":"2026-10-01T00:00:00Z"},
  {"id":212,"ref":"refs/heads/dev","key":"go-Linux-X64-pdnd-go1.26.10-dddddddddddddddd","version":"v2","sizeInBytes":1,"createdAt":"2026-10-01T00:00:00Z","lastAccessedAt":"2026-10-01T00:00:00Z"},
  {"id":120,"ref":"refs/heads/dev","key":"go-Linux-X64-panel-race-rest-go1.26.12-aaaaaaaaaaaaaaaa-${H40}","version":"v1","sizeInBytes":1,"createdAt":"2026-12-24T00:10:00Z","lastAccessedAt":"2026-12-24T00:10:00Z"},
  {"id":218,"ref":"refs/heads/dev","key":"go-Linux-X64-panel-race-rest-go1.26.12-aaaaaaaaaaaaaaaa-${H40B}","version":"v1","sizeInBytes":1,"createdAt":"2026-12-23T00:10:00Z","lastAccessedAt":"2026-12-24T00:09:00Z"},
  {"id":219,"ref":"refs/heads/dev","key":"go-Linux-X64-panel-race-rest-go1.26.12-bbbbbbbbbbbbbbbb","version":"v1","sizeInBytes":1,"createdAt":"2026-12-20T00:00:00Z","lastAccessedAt":"2026-12-20T00:00:00Z"},
  {"id":121,"ref":"refs/heads/dev","key":"go-Linux-X64-panel-race-app-go1.26.12-aaaaaaaaaaaaaaaa-${H40B}","version":"v1","sizeInBytes":1,"createdAt":"2026-12-23T00:10:00Z","lastAccessedAt":"2026-12-23T00:10:00Z"},
  {"id":122,"ref":"refs/heads/dev","key":"go-Linux-X64-pdnd-race-kernel-go1.26.11-aaaaaaaaaaaaaaaa-${H40}","version":"v1","sizeInBytes":1,"createdAt":"2026-10-15T00:00:00Z","lastAccessedAt":"2026-10-15T00:00:00Z"},
  {"id":107,"ref":"refs/heads/dev","key":"golangci-lint.cache-Linux-panel-2969-${H40}","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":203,"ref":"refs/heads/dev","key":"golangci-lint.cache-Linux-panel-2968-${H40}","version":"v1","sizeInBytes":1,"createdAt":"2026-11-25T00:00:00Z","lastAccessedAt":"2026-12-03T00:00:00Z"},
  {"id":108,"ref":"refs/heads/dev","key":"golangci-lint.cache-Linux-pdnd-2968-${H40}","version":"v1","sizeInBytes":1,"createdAt":"2026-11-25T00:00:00Z","lastAccessedAt":"2026-11-25T00:00:00Z"},
  {"id":109,"ref":"refs/heads/dev","key":"playwright-chromium-shell-Linux-1.65.1","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":204,"ref":"refs/heads/dev","key":"playwright-chromium-shell-Linux-1.64.0","version":"v1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":110,"ref":"refs/heads/dev","key":"npm-Linux-X64-${H64B}","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":205,"ref":"refs/heads/dev","key":"npm-Linux-X64-${H64}","version":"v1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":111,"ref":"refs/heads/dev","key":"node-cache-Linux-x64-npm-${H64}","version":"v1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":112,"ref":"refs/heads/dev","key":"something-else-1","version":"v1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":113,"ref":"refs/heads/dev","key":"something-else-2","version":"v1","sizeInBytes":1,"createdAt":"2026-11-02T00:00:00Z","lastAccessedAt":"2026-11-02T00:00:00Z"},
  {"id":206,"ref":"refs/pull/7/merge","key":"go-Linux-X64-pdnd-go1.26.11-aaaaaaaaaaaaaaaa","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":207,"ref":"refs/pull/7/merge","key":"something-else-1","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":115,"ref":"refs/heads/dev","key":"gomod-Linux-X64-panel-bbbbbbbbbbbbbbbb","version":"m1","sizeInBytes":1,"createdAt":"2026-12-02T00:00:00Z","lastAccessedAt":"2026-12-02T00:00:00Z"},
  {"id":213,"ref":"refs/heads/dev","key":"gomod-Linux-X64-panel-aaaaaaaaaaaaaaaa","version":"m1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":116,"ref":"refs/heads/dev","key":"gomod-Linux-X64-panel_pdnd-aaaaaaaaaaaaaaaa","version":"m1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":117,"ref":"refs/heads/dev","key":"gomod-Linux-X64-panel_pdnd_tests.subscription-e2e.tools-aaaaaaaaaaaaaaaa","version":"m1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":118,"ref":"refs/heads/dev","key":"gomod-Linux-ARM64-pdnd-aaaaaaaaaaaaaaaa","version":"m1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":119,"ref":"refs/heads/feat/frontend","key":"playwright-chromium-shell-Linux-1.65.1","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":215,"ref":"refs/heads/feat/frontend","key":"go-Linux-X64-pdnd-go1.26.11-aaaaaaaaaaaaaaaa","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":216,"ref":"refs/heads/feat/frontend","key":"gomod-Linux-X64-pdnd-aaaaaaaaaaaaaaaa","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":217,"ref":"refs/heads/feat/frontend","key":"golangci-lint.cache-Linux-panel-2969-${H40}","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":114,"ref":"refs/heads/feat/frontend","key":"npm-Linux-X64-${H64B}","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":208,"ref":"refs/heads/feat/frontend","key":"npm-Linux-X64-${H64}","version":"v1","sizeInBytes":1,"createdAt":"2026-11-01T00:00:00Z","lastAccessedAt":"2026-11-01T00:00:00Z"},
  {"id":209,"ref":"refs/heads/feat/front","key":"npm-Linux-X64-${H64}","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":210,"ref":"refs/heads/dev-old","key":"go-Linux-X64-pdnd-go1.26.11-aaaaaaaaaaaaaaaa","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"},
  {"id":211,"ref":"refs/tags/v2026.1","key":"something-else-1","version":"v1","sizeInBytes":1,"createdAt":"2026-12-01T00:00:00Z","lastAccessedAt":"2026-12-01T00:00:00Z"}
]
EOF

bash "$HERE/cache-gc.sh" plan "$T/caches.json" > "$T/plan.tsv"
got="$(awk -F'\t' '{print $7, $1}' "$T/plan.tsv" | sort)"
want="$(jq -r '.[].id | "\(.) \(if . < 200 then "keep" else "delete" end)"' "$T/caches.json" | sort)"
if [ "$got" != "$want" ]; then
  echo "cache-gc test: FAIL（左边是期望，右边是实际）" >&2
  diff <(echo "$want") <(echo "$got") >&2 || true
  cat "$T/plan.tsv" >&2
  exit 1
fi
echo "cache-gc test: ok（$(wc -l < "$T/plan.tsv") 条）"

# run：要删的那份已被另一边的清理 job 删掉（gh 回「Could not find a cache matching」）不算失败；别的删除错误照样失败
mkdir -p "$T/bin"
cat > "$T/bin/gh" <<'EOF'
#!/usr/bin/env bash
case "$1 $2" in
  "cache list") jq '[.[] | select(.id == 120 or .id == 218)]' "$CACHES" ;;
  "cache delete") echo "$DELETE_ERR" >&2; exit 1 ;;
esac
EOF
chmod +x "$T/bin/gh"
gc_run() { PATH="$T/bin:$PATH" CACHES="$T/caches.json" DELETE_ERR="$1" GITHUB_REPOSITORY=o/r GITHUB_STEP_SUMMARY="$T/summary" bash "$HERE/cache-gc.sh" run > "$T/run.out" 2>&1; }
if ! gc_run "X Could not find a cache matching 218 in o/r"; then
  echo "cache-gc test: FAIL（另一边已删掉的缓存被当成删除失败）" >&2; cat "$T/run.out" >&2; exit 1
fi
if gc_run "HTTP 403: Resource not accessible by integration"; then
  echo "cache-gc test: FAIL（无权删除没有报错）" >&2; cat "$T/run.out" >&2; exit 1
fi
echo "cache-gc test: run ok"
