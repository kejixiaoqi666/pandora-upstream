#!/usr/bin/env bash
# 快循环：只检查改到的 panel Go 包（相对 origin/dev 的合并基点，加工作区未提交的改动）。说明见 verify skill「快循环」。
# 用法（仓库任意目录）：bash .agents/skills/verify/be-check.sh [--rdeps] [-run 正则]
#   --rdeps   连「直接 import 改动包」的包一起 lint 和测
#   -run X    只跑名字匹配 X 的测试
# 做的事：gofmt -l 改到的文件 → go build ./...（编译期抓住下游被改坏）→ go vet 改到的包
#        → golangci-lint 只跑改到的包 → go test 改到的包（连库，口径同 make test-pg：缺省 CGO、TZ=UTC、维护库 pandora_test）
# 不做的：下游包的 lint（要的加 --rdeps）、-race、-tags dev 那一遍、全量 lint 与全量连库测试——推送前照 verify skill 跑全量。
set -euo pipefail
root=$(git rev-parse --show-toplevel)
cd "$root/panel"
rdeps=0; run=()
while [ $# -gt 0 ]; do
  case $1 in
    --rdeps) rdeps=1 ;;
    -run) run=(-run "$2"); shift ;;
  esac
  shift
done
export TZ=UTC
base=$(git merge-base HEAD origin/dev 2>/dev/null || echo HEAD)
mapfile -t files < <( { git diff --name-only "$base" -- . ; git ls-files --others --exclude-standard -- . | sed 's|^|panel/|'; } \
  | sed 's|^panel/||' | grep '\.go$' | sort -u | while read -r f; do [ -f "$f" ] && echo "$f"; done)
[ ${#files[@]} -gt 0 ] || { echo "没有改到 panel 的 Go 文件"; exit 0; }
mod=$(go list -m)
mapfile -t pkgs < <(printf '%s\n' "${files[@]}" | xargs -n1 dirname | sort -u | sed "s|^|$mod/|; s|/\.$||")
if [ $rdeps = 1 ]; then
  want=$(printf '%s\n' "${pkgs[@]}")
  mapfile -t extra < <(go list -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... \
    | awk -v want="$want" 'BEGIN{n=split(want,w,"\n"); for(i=1;i<=n;i++) W[w[i]]=1} {for(i=2;i<=NF;i++) if($i in W){print $1; break}}')
  mapfile -t pkgs < <(printf '%s\n' "${pkgs[@]}" "${extra[@]}" | sort -u)
fi
echo "== 改到 ${#files[@]} 个文件，检查 ${#pkgs[@]} 个包"
t() { local s; s=$(date +%s); "$@"; echo "   ($(( $(date +%s)-s ))s) $1 $2"; }
bad=$(gofmt -l "${files[@]}"); [ -z "$bad" ] || { echo "gofmt 不过：$bad"; exit 1; }
t go build ./...
t go vet "${pkgs[@]}"
lint="go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0" # 与 CI、verify skill 同一个版本
rel=(); for p in "${pkgs[@]}"; do rel+=("./${p#"$mod"/}"); done
[ "${rel[0]}" = "./$mod" ] && rel[0]=.
t $lint run "${rel[@]}"
if [ -f dev/.env ]; then set -a; . ./dev/.env; set +a
  export PANDORA_TEST_DATABASE_URL="postgres://postgres:$POSTGRES_SUPER_PASSWORD@127.0.0.1:$POSTGRES_PORT/pandora_test?sslmode=disable"; fi
t go test -count=1 "${run[@]}" "${pkgs[@]}"
