#!/usr/bin/env bash
# 真 nginx 上验 JSON 错误页（http 级 map $uri $pandora_api + error_page 502 + 命名 location @pandora_502）：
# 用 render-nginx.sh 渲染正式模板、装进系统 nginx（Debian / Ubuntu 的 nginx 包），面板不起，
# 9000 / 9001 上没人听，nginx 连上游被拒 → 502：
#   - 用户端 API（/v1/…）与后台 API（/<后台前缀>/v1/…，rewrite 去前缀之后）回与面板同形的 JSON 信封，
#     带 Cache-Control: no-store 与 nosniff，request_id 是 nginx 的 $request_id；
#   - 回环运维入口 127.0.0.1:9080 与主 443 server 同一个 server 块，两边都验；
#   - 非 API 路径（用户端首页、后台首页）仍回 nginx 默认的 502 HTML 页；
#   - 带扩展名的 API 路径（/v1/probe.html）也是 application/json（命名 location 里 types { } 清空了扩展名映射）；
#   - 请求体超过 client_max_body_size 回 413 信封，认证路径连打超过 burst 回 429 信封；
#   - 边缘的 /readyz、/healthz 回 403；80 上面板域名 308 跳 https，未知 Host 断开（444）；
#   - 缺省信任表不采信客户端自填的 X-Real-IP / CF-Connecting-IP（访问日志记 TCP 对端）；
#   - 后台构建产物 /<后台前缀>/assets/ 不限速（连打 100 次没有 429，对照：后台接口会 429）、只放 GET。
# render-nginx_test.sh 只核渲染出的文本，本测试核真 nginx 的行为（map 与命名 location 的求值、
# location 匹配优先级、types { } 后的 Content-Type、real_ip 模块）。删 Docker 装法前这些由
# panel-docker.yml 的 compose 栈顺带实测（10-21 挪到这里）。
# 要 root、会写 /etc/pandora 与 /etc/nginx：只在一次性的 CI runner 上跑
# （.github/workflows/panel-deploy.yml 的 deploy-nginx-error-pages），/etc/pandora 已存在就拒绝。
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

die() { printf 'nginx-error-pages: %s\n' "$*" >&2; exit 1; }

[[ "$(id -u)" -eq 0 ]] || die "需要 root（写 /etc/pandora 与 /etc/nginx/conf.d）"
for c in nginx curl python3 openssl systemctl ss; do
  command -v "$c" >/dev/null 2>&1 || die "缺少命令 $c"
done
[[ ! -e /etc/pandora ]] || die "/etc/pandora 已存在：本测试只在一次性的 CI runner 上跑，不碰已有安装"
[[ ! -e /etc/nginx/conf.d/pandora.conf ]] || die "/etc/nginx/conf.d/pandora.conf 已存在"
# 模板听 [::]:80 与 [::]:443：内核没开 IPv6 时 nginx 起不来，先说清楚
# （procfs 文件 stat 的大小恒为 0，不能用 -s；ipv6.disable=1 时文件不存在，sysctl 关掉时为空）
{ [[ -r /proc/net/if_inet6 ]] && grep -q . /proc/net/if_inet6; } \
  || die "内核没开 IPv6（/proc/net/if_inet6 不存在或为空），模板的 [::] 监听起不来"
# 上游端口上有人在听就测不到 502
for port in 9000 9001; do
  if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
    die "127.0.0.1:$port 上有进程在听，测不到上游不可用时的 502"
  fi
done

TEST_DIR="$(mktemp -d)"
trap 'rm -rf -- "$TEST_DIR"' EXIT

domain='panel.example.test'
admin_path="adm_$(openssl rand -hex 16)"
printf 'public_base_url: https://%s\n' "$domain" >"$TEST_DIR/config.yaml"
printf 'PANDORA_ADMIN_PATH=%s\n' "$admin_path" >"$TEST_DIR/deploy.env"

# 模板写死的证书位置（生产上由 edge-tls.sh 维护）：这里放一张一天有效的自签证书
install -d -m 0755 /etc/pandora /etc/pandora/tls /etc/pandora/tls/live
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=$domain" \
  -keyout /etc/pandora/tls/live/privkey.pem -out /etc/pandora/tls/live/fullchain.pem 2>/dev/null
chmod 0600 /etc/pandora/tls/live/privkey.pem

# nginx 包自带的默认站点也 listen 80 default_server，与 pandora.conf 冲突（edge-tls.sh 装机时同样停用它）
rm -f -- /etc/nginx/sites-enabled/default
# 真实 IP 信任表由渲染器按缺省路径建「不信任任何代理」的默认文件；主配置的 worker 调参照装机时一样做
bash "$SCRIPT_DIR/render-nginx.sh" "$TEST_DIR/config.yaml" "$TEST_DIR/deploy.env" /etc/nginx/conf.d/pandora.conf
nginx -t
# 先停掉 apt 装包时起的 nginx，再确认 80 / 443 没人听。GitHub 的 ubuntu-26.04 runner 偶尔有别的进程占着
# 0.0.0.0:443（12-08、12-10 各一次，同一镜像、本 job 之前的步骤都不听 443；重跑换台机器就过），nginx 起不来只报
# Address already in use、看不出是谁：这里记下占用者，等最多 60 秒让它放开，还占着就带着占用者失败
systemctl stop nginx
for i in $(seq 1 60); do
  busy="$(ss -Hltnp '( sport = :80 or sport = :443 )')"
  [[ -n "$busy" ]] || break
  [[ "$i" -gt 1 ]] || printf 'nginx-error-pages: 80 / 443 上有进程在听，等它放开：\n%s\n' "$busy" >&2
  [[ "$i" -lt 60 ]] || die "60 秒后 80 / 443 仍被占用：$busy"
  sleep 1
done
systemctl start nginx

# 请求一次，校验状态码与 Content-Type；正文写到 $TEST_DIR/body，响应头写到 $TEST_DIR/headers
fetch() {
  local want_status="$1" want_type="$2"
  shift 2
  local got
  got="$(curl -sS -o "$TEST_DIR/body" -D "$TEST_DIR/headers" -w '%{http_code} %{content_type}' --max-time 10 "$@")" \
    || die "请求失败：$*"
  case "$got" in
    "$want_status $want_type"*) ;;
    *) cat "$TEST_DIR/body" >&2; die "期望 $want_status $want_type，实际 $got（${*: -1}）" ;;
  esac
}

header_is() {
  local name="$1" value="$2"
  tr -d '\r' <"$TEST_DIR/headers" | grep -qiE "^${name}: ${value}\$" || {
    cat "$TEST_DIR/headers" >&2
    die "响应头缺 $name: $value"
  }
}

# assert_envelope <说明> [错误码 中文原文]：缺省是上游不可用的 502 信封
assert_envelope() {
  local what="$1" code="${2:-service_unavailable}" message="${3:-服务暂时不可用，请稍后重试}"
  header_is 'Cache-Control' 'no-store'
  header_is 'X-Content-Type-Options' 'nosniff'
  python3 - "$TEST_DIR/body" "$what" "$code" "$message" <<'PY'
import json, re, sys
body, what, code, message = sys.argv[1:5]
doc = json.load(open(body, encoding="utf-8"))
assert set(doc) == {"error"}, (what, doc)
e = doc["error"]
assert set(e) == {"code", "message", "request_id"}, (what, e)
assert e["code"] == code, (what, e)
assert e["message"] == message, (what, e)
assert re.fullmatch(r"[0-9a-f]{32}", e["request_id"]), (what, e)
PY
  printf 'ok  %s\n' "$what"
}

loop='http://127.0.0.1:9080'
tls=(-k --resolve "$domain:443:127.0.0.1")

fetch 502 application/json "$loop/v1/site-config"
assert_envelope '回环入口 用户端 API /v1/site-config → 502 信封'

fetch 502 application/json "$loop/$admin_path/v1/dashboard"
assert_envelope '回环入口 后台 API /<前缀>/v1/dashboard → 502 信封'

fetch 502 application/json "${tls[@]}" "https://$domain/v1/site-config"
assert_envelope '443 用户端 API /v1/site-config → 502 信封'

fetch 502 application/json "${tls[@]}" "https://$domain/$admin_path/v1/dashboard"
assert_envelope '443 后台 API /<前缀>/v1/dashboard → 502 信封'

fetch 502 text/html "$loop/"
printf 'ok  %s\n' '回环入口 用户端首页 / → nginx 默认 502 页'

fetch 502 text/html "$loop/$admin_path/"
printf 'ok  %s\n' '回环入口 后台首页 /<前缀>/ → nginx 默认 502 页'

fetch 502 application/json "$loop/v1/probe.html"
assert_envelope '回环入口 带扩展名的 API 路径 /v1/probe.html → 仍是 JSON 信封（types { }）'

# 超过 client_max_body_size 2m：curl 对大请求体先发 Expect: 100-continue，nginx 按 Content-Length 直接回 413
head -c 3000000 /dev/zero >"$TEST_DIR/big"
fetch 413 application/json -X POST --data-binary "@$TEST_DIR/big" "$loop/v1/orders"
assert_envelope '回环入口 请求体超过 2m → 413 信封' payload_too_large '请求内容过大'

# 认证路径 12r/m、burst 8 nodelay：连打 12 次，最后一次一定超限（前面的没有上游，回 502）
for _ in 1 2 3 4 5 6 7 8 9 10 11; do
  curl -s -o /dev/null --max-time 10 "$loop/v1/auth/login" || true
done
fetch 429 application/json "$loop/v1/auth/login"
assert_envelope '回环入口 认证路径超过 burst → 429 信封' rate_limited '操作太频繁，请稍后再试'

# 只给本机健康检查用的探针在边缘拒绝（location = 精确匹配，不能被正则 location 截走转给面板）
for u in "$loop/readyz" "$loop/healthz"; do
  fetch 403 text/html "$u"
done
fetch 403 text/html "${tls[@]}" "https://$domain/readyz"
fetch 403 text/html "${tls[@]}" "https://$domain/healthz"
printf 'ok  %s\n' '/readyz、/healthz 在回环入口与 443 上都回 403'

# 80：面板域名 308 跳 https（保留路径与查询串），别的 Host 直接断开（return 444，curl 退出码 52）
fetch 308 '' -H "Host: $domain" "http://127.0.0.1/v1/site-config?a=1"
header_is 'Location' "https://$domain/v1/site-config\\?a=1"
printf 'ok  %s\n' '80 上面板域名 → 308 https'
rc=0
curl -sS -o /dev/null --max-time 10 -H 'Host: other.example.test' http://127.0.0.1/ 2>/dev/null || rc=$?
[[ "$rc" -eq 52 ]] || die "80 上未知 Host 应被断开（curl 退出码 52），实际 $rc"
printf 'ok  %s\n' '80 上未知 Host → 断开（444）'

# 缺省信任表（render-nginx.sh 建的空文件）不信任任何代理：客户端自填的头不能改掉访问日志里的来源 IP
fetch 502 application/json -H 'X-Real-IP: 203.0.113.7' -H 'CF-Connecting-IP: 203.0.113.7' \
  -H 'X-Forwarded-For: 203.0.113.7' "$loop/v1/site-config"
last="$(tail -n 1 /var/log/nginx/pandora-access.log)"
[[ "$last" == "127.0.0.1 - "* ]] || die "访问日志应记 TCP 对端 127.0.0.1，实际：${last%% *}"
printf 'ok  %s\n' '缺省不采信 X-Real-IP / CF-Connecting-IP / X-Forwarded-For'

# 后台构建产物（/<前缀>/assets/）不套 limit_req：冷启动连空闲预取约 90 个请求，同一来源连打 100 次一次 429 都不能有
# （面板没起，都是 502）；只放 GET / HEAD。对照：同一来源连打后台接口，突发 60 用完就回 429，说明这台 nginx 上的限速
# 确实生效，上面的「不限速」不是测不出来
for i in $(seq 1 100); do
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "$loop/$admin_path/assets/chunk-$i.js")"
  [[ "$code" == 502 ]] || die "后台构建产物第 $i 个请求回 $code，应是 502（不该被限速成 429）"
done
fetch 403 text/html -X POST "$loop/$admin_path/assets/chunk-1.js"
saw429=0
for _ in $(seq 1 100); do
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "$loop/$admin_path/v1/dashboard")"
  if [[ "$code" == 429 ]]; then saw429=1; break; fi
done
[[ "$saw429" -eq 1 ]] || die "对照：后台接口连打 100 次没有 429，限速没生效，构建产物不限速的检查不成立"
printf 'ok  %s\n' '后台构建产物连打 100 次不被限速、只放 GET；同样连打后台接口会 429'

echo "nginx error pages: all checks passed"
