#!/usr/bin/env bash
# 以种子账号调真面板的 /v1 接口，一条命令（先跑 ensure-dev-server.sh；只用于开发库，口令是种子口令）。
# 用法（仓库任意目录）：bash .agents/skills/dev-server/devapi.sh admin|customer METHOD /v1/路径 ['JSON 正文']
#   缺省账号：admin → admin@example.test，customer → user@example.test；DEVAPI_EMAIL 可换。
# 令牌缓存在 .amp/in/devapi-<端>.token（开发库的虚构账号，10 分钟内复用）；401 时重登一次。
# 输出：第一行 HTTP 状态与 X-Request-ID（拿去 grep .amp/in/dev.log），后面是 JSON 正文。
set -euo pipefail
side=$1 method=$2 path=$3 body=${4:-}
root=$(git rev-parse --show-toplevel)
ports=$root/.amp/dev-ports.json
[ -f "$ports" ] || { echo "没有 $ports：先跑 bash .agents/skills/dev-server/ensure-dev-server.sh" >&2; exit 1; }
case $side in
  admin) port=$(jq -r .admin "$ports"); email=${DEVAPI_EMAIL:-admin@example.test} ;;
  customer) port=$(jq -r .public "$ports"); email=${DEVAPI_EMAIL:-user@example.test} ;;
  *) echo "第一个参数是 admin 或 customer" >&2; exit 2 ;;
esac
base=http://127.0.0.1:$port
tokf=$root/.amp/in/devapi-$side.token
mkdir -p "$root/.amp/in"
umask 077 # 令牌文件只给自己读
h=$(mktemp) b=$(mktemp)
trap 'rm -f "$h" "$b"' EXIT
login() {
  jq -nc --arg e "$email" --arg p pandora-dev-pass1 '{email:$e,password:$p}' |
    curl -sS -X POST "$base/v1/auth/login" -H 'Content-Type: application/json' -H "Origin: $base" --data-binary @- |
    jq -r '.access_token // empty' > "$tokf"
  [ -s "$tokf" ] || { echo "登录 $email 失败" >&2; exit 1; }
}
[ -s "$tokf" ] && [ -n "$(find "$tokf" -mmin -10)" ] || login
call() {
  local args=(-sS -D "$h" -o "$b" -X "$method" "$base$path" -H "Authorization: Bearer $(cat "$tokf")" -H "Origin: $base")
  [ -n "$body" ] && args+=(-H 'Content-Type: application/json' -H "Idempotency-Key: devapi-$(date +%s%N)" --data-binary "$body")
  curl "${args[@]}"
}
call
if grep -q '^HTTP/[0-9.]* 401' "$h"; then login; call; fi
printf '%s req_id=%s\n' "$(head -1 "$h" | tr -d '\r')" "$(grep -i '^x-request-id:' "$h" | cut -d' ' -f2 | tr -d '\r')"
jq . "$b" 2>/dev/null || cat "$b"
