#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
TEST_DIR="$(mktemp -d)"
trap 'rm -rf -- "$TEST_DIR"' EXIT

refute() {
  if grep "$@"; then
    printf 'unexpected match: %s\n' "$*" >&2
    exit 1
  fi
}

banned_words() {
  refute -iE 'aegis|AEGIS_|VALKEY_|valkey|/etc/aegispanel' "$1"
}

# 每个含 proxy_pass 的 location 块里必须有 Host 与 X-Real-IP
assert_proxy_headers_per_location() {
  awk '
    function flush() {
      if (!inloc) return
      if (buf ~ /proxy_pass/) {
        if (buf !~ /proxy_set_header X-Pandora-Shop "";/) {
          printf "location forwards untrusted shop header: %s\n", locline > "/dev/stderr"
          exit 1
        }
        if (buf !~ /proxy_set_header[[:space:]]+Host[[:space:]]+\$host;/) {
          printf "location missing Host: %s\n", locline > "/dev/stderr"
          exit 1
        }
        if (buf !~ /proxy_set_header[[:space:]]+X-Real-IP[[:space:]]+\$remote_addr;/) {
          printf "location missing X-Real-IP: %s\n", locline > "/dev/stderr"
          exit 1
        }
      }
      inloc = 0
      buf = ""
    }
    /^[[:space:]]*location / {
      flush()
      inloc = 1
      locline = $0
      buf = $0 "\n"
      next
    }
    inloc { buf = buf $0 "\n" }
    inloc && /^[[:space:]]*\}[[:space:]]*$/ { flush() }
    END { flush() }
  ' "$1"
}

path='ops_0123456789abcdef0123456789abcdef'
domain='panel.example.test'
printf 'public_base_url: https://%s\n' "$domain" >"$TEST_DIR/config.yaml"
printf 'PANDORA_ADMIN_PATH=%s\n' "$path" >"$TEST_DIR/deploy.env"
OUT="$TEST_DIR/pandora.conf"
REALIP="$TEST_DIR/realip.conf"

export PANDORA_NGINX_VERSION=1.26.3
export PANDORA_NGINX_MAIN_CONF=none
render_out="$("$SCRIPT_DIR/render-nginx.sh" "$TEST_DIR/config.yaml" "$TEST_DIR/deploy.env" "$OUT" "$REALIP")"
[[ -n "$render_out" ]]
refute -F "$path" <<<"$render_out"

refute -Fq '__PANDORA_' "$OUT"
grep -Fq "server_name $domain;" "$OUT"
grep -Fq "location = /$path/v1/auth/login" "$OUT"
grep -Fq "location = /$path/v1/auth/refresh" "$OUT"
grep -Fq "location = /$path/v1/events" "$OUT"
grep -Fq "return 301 /$path/;" "$OUT"
grep -Fq "location ^~ /$path/" "$OUT"
# 后台构建产物单独一个 location，不套 limit_req（冷启动约 90 个请求，与接口共用突发 60 会被限成 429），只放 GET / HEAD
assets_block="$(awk -v loc="location ^~ /$path/assets/ {" 'index($0, loc) { on = 1 } on { print } on && /^    }/ { exit }' "$OUT")"
[[ -n "$assets_block" ]]
refute -q 'limit_req' <<<"$assets_block"
grep -Fq 'limit_except GET { deny all; }' <<<"$assets_block"
grep -Fq "rewrite ^/$path(/.*)\$ \$1 break;" <<<"$assets_block"
grep -Fq "proxy_cookie_path /v1/auth /$path/v1/auth;" "$OUT"
grep -Eq '^limit_req_zone \$binary_remote_addr zone=pandora_refresh:' "$OUT"
grep -Fq 'limit_req zone=pandora_refresh burst=20 nodelay;' "$OUT"
[[ "$(grep -c 'limit_req zone=pandora_refresh burst=20 nodelay;' "$OUT")" -eq 2 ]]

events_block() {
  awk -v want="$1" '
    index($0, want) { on = 1 }
    on { print }
    on && /^    }$/ { exit }
  ' "$OUT"
}
pub_events="$(events_block 'location = /v1/events')"
adm_events="$(events_block "location = /$path/v1/events")"
grep -Fq 'proxy_buffering off;' <<<"$pub_events"
grep -Fq 'proxy_read_timeout 1h;' <<<"$pub_events"
grep -Fq 'proxy_buffering off;' <<<"$adm_events"
grep -Fq 'proxy_read_timeout 1h;' <<<"$adm_events"

assert_proxy_headers_per_location "$OUT"

# 工单图片上传：用户端这一条与后台那一条放宽到 12m、只放 POST，server 级仍是 2m，别处没有 12m
# 正则必须加引号：不加时 nginx 把 {36} 的花括号当块边界，nginx -t 报 pcre2 错误（11-11 上线时撞上）
upload_loc='location ~ "^/v1/support/(attachments|tickets/[0-9a-f-]{36}/attachments)$" {'
upload_block="$(awk -v loc="$upload_loc" 'index($0, loc) { on = 1 } on { print } on && /^    }$/ { exit }' "$OUT")"
[[ -n "$upload_block" ]] || { echo "missing ticket upload location" >&2; exit 1; }
grep -Fq 'client_max_body_size 12m;' <<<"$upload_block"
grep -Fq 'limit_except POST { deny all; }' <<<"$upload_block"
grep -Fq 'proxy_pass http://pandora_public;' <<<"$upload_block"
grep -Fq 'limit_req zone=pandora_api' <<<"$upload_block"
# 后台客服上传：嵌在后台 ^~ 块里（server 级正则管不到 ^~ 命中的路径），rewrite 与 proxy_pass 写全
adm_upload_loc="location ~ \"^/$path/v1/tickets/[0-9a-f-]{36}/attachments\$\" {"
adm_upload_block="$(awk -v loc="$adm_upload_loc" 'index($0, loc) { on = 1 } on { print } on && /^        }$/ { exit }' "$OUT")"
[[ -n "$adm_upload_block" ]] || { echo "missing admin ticket upload location" >&2; exit 1; }
grep -Fq 'client_max_body_size 12m;' <<<"$adm_upload_block"
grep -Fq 'limit_except POST { deny all; }' <<<"$adm_upload_block"
grep -Fq 'proxy_pass http://pandora_admin;' <<<"$adm_upload_block"
grep -Fq 'limit_req zone=pandora_adm ' <<<"$adm_upload_block"
grep -Fq "rewrite ^/$path(/.*)\$ \$1 break;" <<<"$adm_upload_block"
# 必须在后台 ^~ 块内（缩进 8 格），不能落在 server 级
grep -q "^        location ~ \"^/$path/v1/tickets/" "$OUT"
[[ "$(grep -c 'client_max_body_size 12m;' "$OUT")" -eq 2 ]] || { echo "12m must appear exactly twice" >&2; exit 1; }
[[ "$(grep -c '^    client_max_body_size 2m;' "$OUT")" -eq 1 ]] || { echo "server-level 2m missing" >&2; exit 1; }

# nginx 自己产生的错误：API 路径回 JSON 信封（map + error_page + 命名 location），限速回 429
count_eq() {
  local want="$1" pat="$2"
  [[ "$(grep -cF -- "$pat" "$OUT")" -eq "$want" ]] || { printf 'want %s x %s\n' "$want" "$pat" >&2; exit 1; }
}
count_eq 1 'map $uri $pandora_api {'
count_eq 1 '~^/v1/ 1;'
count_eq 1 "~^/$path/v1/ 1;"
count_eq 1 'limit_req_status 429;'
count_eq 1 'limit_conn_status 429;'
refute -Eq '^[[:space:]]*proxy_intercept_errors' "$OUT"
refute -Fq '@pandora_503' "$OUT"
[[ "$(grep -cE '^[[:space:]]*types \{ \}$' "$OUT")" -eq 4 ]]
for pair in '413 payload_too_large' '429 rate_limited' '502 service_unavailable' '504 timeout'; do
  code="${pair%% *}"
  name="${pair#* }"
  count_eq 1 "error_page $code @pandora_$code;"
  count_eq 1 "location @pandora_$code {"
  count_eq 1 "return $code;"
  body="$(sed -n "s/^[[:space:]]*return $code '\(.*\)';\$/\1/p" "$OUT")"
  [[ -n "$body" && "$(printf '%s\n' "$body" | wc -l | tr -d ' ')" -eq 1 ]] || {
    printf 'want exactly one JSON body for %s\n' "$code" >&2
    exit 1
  }
  body_json="${body//\$request_id/req-test}"
  # message 里的中文写成 \uXXXX，解出来必须全是非 ASCII 字符（不能残留字面的 \u）
  python3 -c 'import json,sys; d=json.loads(sys.argv[1]); e=d["error"]; assert e["code"]==sys.argv[2], e; assert e["message"] and all(ord(ch) > 127 for ch in e["message"]), e; assert e["request_id"]=="req-test", e; assert set(e)=={"code","message","request_id"}, e' "$body_json" "$name"
done

refute -Fq 'UniProxy' "$OUT"
refute -Fq '/v1/nodes/' "$OUT"
refute -Fq '9003' "$OUT"
banned_words "$OUT"

# HTTP/2：1.24.0 走 listen ... http2，不要 http2 on;
PANDORA_NGINX_VERSION=1.24.0 "$SCRIPT_DIR/render-nginx.sh" \
  "$TEST_DIR/config.yaml" "$TEST_DIR/deploy.env" "$TEST_DIR/legacy.conf" "$REALIP" >/dev/null
refute -Eq '^[[:space:]]*http2 on;' "$TEST_DIR/legacy.conf"
grep -Fq 'listen 0.0.0.0:443 ssl http2;' "$TEST_DIR/legacy.conf"
grep -Fq 'listen [::]:443 ssl http2;' "$TEST_DIR/legacy.conf"

reject_render() {
  local cfg="$1" dep="$2" out="$3" rip="$4"
  if "$SCRIPT_DIR/render-nginx.sh" "$cfg" "$dep" "$out" "$rip" >/dev/null 2>&1; then
    printf 'expected render to fail: cfg=%s dep=%s\n' "$cfg" "$dep" >&2
    exit 1
  fi
  [[ ! -e "$out" ]] || { printf 'rejected render left output file %s\n' "$out" >&2; exit 1; }
}

printf 'public_base_url: https://10.0.0.1\n' >"$TEST_DIR/bad-private.yaml"
reject_render "$TEST_DIR/bad-private.yaml" "$TEST_DIR/deploy.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'public_base_url: https://%s:8443\n' "$domain" >"$TEST_DIR/bad-port.yaml"
reject_render "$TEST_DIR/bad-port.yaml" "$TEST_DIR/deploy.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'public_base_url: https://%s/extra\n' "$domain" >"$TEST_DIR/bad-path.yaml"
reject_render "$TEST_DIR/bad-path.yaml" "$TEST_DIR/deploy.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'public_base_url: http://%s\n' "$domain" >"$TEST_DIR/bad-http.yaml"
reject_render "$TEST_DIR/bad-http.yaml" "$TEST_DIR/deploy.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'public_base_url: https://localhost\n' >"$TEST_DIR/bad-localhost.yaml"
reject_render "$TEST_DIR/bad-localhost.yaml" "$TEST_DIR/deploy.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'PANDORA_ADMIN_PATH=short\n' >"$TEST_DIR/bad-admin.env"
reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/bad-admin.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'PANDORA_ADMIN_PATH=__PANDORA_ADMIN_PATH__\n' >"$TEST_DIR/placeholder-admin.env"
reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/placeholder-admin.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_ADMIN_PATH=%s\n' "$path" "$path" >"$TEST_DIR/dup-admin.env"
reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/dup-admin.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf '# no public_base_url\nenv: production\n' >"$TEST_DIR/no-base.yaml"
reject_render "$TEST_DIR/no-base.yaml" "$TEST_DIR/deploy.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'public_base_url: https://203.0.113.10\n' >"$TEST_DIR/ip.yaml"
printf 'PANDORA_ADMIN_PATH=%s\n' "$path" >"$TEST_DIR/ip-deploy.env"
"$SCRIPT_DIR/render-nginx.sh" "$TEST_DIR/ip.yaml" "$TEST_DIR/ip-deploy.env" "$TEST_DIR/ip.conf" "$REALIP" >/dev/null
[[ "$(grep -c 'server_name 203.0.113.10;' "$TEST_DIR/ip.conf")" -eq 2 ]]

# 真实 IP 信任表：不存在时创建默认内容；已存在则字节不变
[[ -e "$REALIP" ]] && rm -f "$REALIP"
NEW_REALIP="$TEST_DIR/fresh-realip.conf"
PANDORA_NGINX_MAIN_CONF=none "$SCRIPT_DIR/render-nginx.sh" \
  "$TEST_DIR/config.yaml" "$TEST_DIR/deploy.env" "$OUT" "$NEW_REALIP" >/dev/null
[[ -f "$NEW_REALIP" ]]
refute -Fq 'set_real_ip_from' "$NEW_REALIP"
existing='set_real_ip_from 203.0.113.0/24;'
printf '%s\n' "$existing" >"$TEST_DIR/keep-realip.conf"
cp "$TEST_DIR/keep-realip.conf" "$TEST_DIR/keep-realip.before"
PANDORA_NGINX_MAIN_CONF=none "$SCRIPT_DIR/render-nginx.sh" \
  "$TEST_DIR/config.yaml" "$TEST_DIR/deploy.env" "$OUT" "$TEST_DIR/keep-realip.conf" >/dev/null
cmp -s "$TEST_DIR/keep-realip.before" "$TEST_DIR/keep-realip.conf" \
  || { printf 'existing real-IP file was modified\n' >&2; exit 1; }

# 主配置调参
NGX="$TEST_DIR/etc-nginx"
mkdir -p "$NGX/conf.d"
printf 'user www-data;\nworker_processes auto;\npid /run/nginx.pid;\n\nevents {\n\tworker_connections 768;\n}\n\nhttp {\n\tinclude /etc/nginx/conf.d/*.conf;\n}\n' >"$NGX/nginx.conf"
export PANDORA_NGINX_MAIN_CONF="$NGX/nginx.conf"
"$SCRIPT_DIR/render-nginx.sh" "$TEST_DIR/config.yaml" "$TEST_DIR/deploy.env" "$NGX/conf.d/pandora.conf" "$REALIP" >/dev/null
grep -Eq '^[[:space:]]*worker_connections 16384;' "$NGX/nginx.conf"
grep -Fq 'worker_processes 1;' "$NGX/nginx.conf"
[[ "$(grep -c 'worker_rlimit_nofile 65536;' "$NGX/nginx.conf")" -eq 1 ]]
cp "$NGX/nginx.conf" "$TEST_DIR/nginx.once"
"$SCRIPT_DIR/render-nginx.sh" "$TEST_DIR/config.yaml" "$TEST_DIR/deploy.env" "$NGX/conf.d/pandora.conf" "$REALIP" >/dev/null
cmp -s "$TEST_DIR/nginx.once" "$NGX/nginx.conf" \
  || { printf 'second render changed nginx.conf\n' >&2; exit 1; }

# 订阅域名
mkdir -p "$TEST_DIR/subtls/sub-a.example.test"
printf 'cert-dummy\n' >"$TEST_DIR/subtls/sub-a.example.test/fullchain.pem"
printf 'key-dummy\n' >"$TEST_DIR/subtls/sub-a.example.test/privkey.pem"

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_SUB_DOMAINS= sub-a.example.test , SUB-B.example.test\n' "$path" >"$TEST_DIR/sub-deploy.env"
sub_err="$TEST_DIR/sub.err"
PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" "$SCRIPT_DIR/render-nginx.sh" \
  "$TEST_DIR/config.yaml" "$TEST_DIR/sub-deploy.env" "$TEST_DIR/sub.conf" "$REALIP" 2>"$sub_err"

[[ "$(grep -c 'server_name sub-a.example.test;' "$TEST_DIR/sub.conf")" -eq 2 ]]
[[ "$(grep -c 'server_name sub-b.example.test;' "$TEST_DIR/sub.conf")" -eq 1 ]]
grep -Fq 'no certificate for subscription domain sub-b.example.test' "$sub_err"
grep -Fq "ssl_certificate $TEST_DIR/subtls/sub-a.example.test/fullchain.pem;" "$TEST_DIR/sub.conf"
refute -Fq 'sub-b.example.test/fullchain.pem' "$TEST_DIR/sub.conf"
refute -Fq 'sub-b.example.test/privkey.pem' "$TEST_DIR/sub.conf"
[[ "$(grep -c 'location = /v1/sub-probe' "$TEST_DIR/sub.conf")" -eq 1 ]]
# 探测页、票据、上报只走用户端主域名，订阅域名上不放行
refute -Fq 'sub-probe/' "$TEST_DIR/sub.conf"
# 订阅拉取、私有 DoH、导入页点击上报三条正则 location；DoH 那条只放行 GET、POST，上报那条只放行 POST
[[ "$(grep -cE 'location ~ "\^/\[0-9a-f\]\{12\}/' "$TEST_DIR/sub.conf")" -eq 3 ]]
[[ "$(grep -c '/e\$" {' "$TEST_DIR/sub.conf")" -eq 1 ]]
# 带 {n} 量词的正则 location 必须加引号：不加时 nginx 把花括号当块边界，nginx -t 失败（订阅域名的三条曾经漏了）
refute -E '^[[:space:]]*location ~\*? [^"].*\{[0-9]' "$OUT" "$TEST_DIR/sub.conf"
# sub.conf 含主站：只数订阅域名多出来的三条（上报、兑换接口、分站的写接口）
[[ "$(grep -c 'limit_except POST { deny all; }' "$TEST_DIR/sub.conf")" -eq "$(( $(grep -c 'limit_except POST { deny all; }' "$OUT") + 3 ))" ]]
# 分销礼品卡公共兑换：页面只放行 GET，接口只放行这四条路径的 POST；订阅域名上别的 /v1 照旧 404
[[ "$(grep -c 'location = /redeem {' "$TEST_DIR/sub.conf")" -eq 1 ]]
[[ "$(grep -cF 'location ~ ^/v1/redeem(/preview)?$ {' "$TEST_DIR/sub.conf")" -eq 1 ]]
# 分销商分站：页面与两个读接口只放行 GET，写接口只放行续费查询、下单、付款、查单的 POST
[[ "$(grep -c 'location = /shop {' "$TEST_DIR/sub.conf")" -eq 1 ]]
[[ "$(grep -cF 'location ~ ^/v1/shop(/pay-methods)?$ {' "$TEST_DIR/sub.conf")" -eq 1 ]]
[[ "$(grep -cF 'location ~ "^/v1/shop/(renew/lookup|orders(/[0-9a-f-]{36}(/pay)?)?)$" {' "$TEST_DIR/sub.conf")" -eq 1 ]]
refute -Fq 'location /v1/' "$TEST_DIR/sub.conf"
refute -Fq 'location ^~ /v1' "$TEST_DIR/sub.conf"
[[ "$(grep -c 'dns-query\$" {' "$TEST_DIR/sub.conf")" -eq 1 ]]
[[ "$(grep -c 'limit_except GET POST { deny all; }' "$TEST_DIR/sub.conf")" -eq 1 ]]

# 外部反向代理照 RUNBOOK 第 21 章第 10 条手写订阅域名的放行清单（PANDORA_SKIP_NGINX=1），模板加了路径那份没跟上，
# 生产的兑换页就 404 过：从渲染出的 443 块逐条取 location、方法（只放 GET 的也放 HEAD）、正文上限与 burst，与那份清单双向比对
awk '/^# 订阅域名 sub-a\.example\.test 的 443/{f=1} f; f && /^}/{exit}' "$TEST_DIR/sub.conf" | awk '
  function emit() {
    if (arg == "" || arg == "/") return
    n = split(methods, m, " "); out = ""
    for (i = 1; i <= n; i++) { out = out (i > 1 ? "、" : "") m[i]; if (m[i] == "GET") out = out "、HEAD" }
    printf "`%s`：只放 %s，正文上限 %s，burst %s\n", arg, out, body, burst
  }
  /^    client_max_body_size / { srv = $2; sub(/;$/, "", srv) }
  /^    location / {
    arg = $0; sub(/^    location /, "", arg); sub(/ \{$/, "", arg); gsub(/"/, "", arg)
    methods = ""; body = srv; burst = ""
  }
  /^        limit_except / { methods = $0; sub(/^ *limit_except /, "", methods); sub(/ \{.*/, "", methods) }
  /^        client_max_body_size / { body = $2; sub(/;$/, "", body) }
  /^        limit_req / { burst = $0; sub(/.*burst=/, "", burst); sub(/[ ;].*/, "", burst) }
  /^    }/ { emit(); arg = "" }
' | sort >"$TEST_DIR/sub-allow.expected"
awk '/^## 21\./{f=1; next} /^## /{f=0} f && /^ +- `[=~] /' "$SCRIPT_DIR/RUNBOOK.md" \
  | sed -E 's/^ +- //; s/；.*$//' | sort >"$TEST_DIR/sub-allow.runbook"
diff -u "$TEST_DIR/sub-allow.expected" "$TEST_DIR/sub-allow.runbook" \
  || { printf 'RUNBOOK 第 21 章第 10 条（订阅域名放行清单）与 render-nginx.sh 的订阅域名 443 块不一致：照上面的差异改 RUNBOOK，第 14 章的路径与自检 curl 一并核对\n' >&2; exit 1; }

[[ "$(grep -c "$path" "$TEST_DIR/sub.conf")" -eq "$(grep -c "$path" "$OUT")" ]]
refute -Fq '__PANDORA_' "$TEST_DIR/sub.conf"
assert_proxy_headers_per_location "$TEST_DIR/sub.conf"
# 订阅域名的 443 也回 429：主域名一处 + sub-a 的 443 一处（sub-b 缺证书只有 80）
[[ "$(grep -c 'limit_req_status 429;' "$TEST_DIR/sub.conf")" -eq 2 ]]
[[ "$(grep -c 'limit_conn_status 429;' "$TEST_DIR/sub.conf")" -eq 2 ]]
banned_words "$TEST_DIR/sub.conf"
[[ "$(grep -c -F 'return 308 https://$host$request_uri;' "$TEST_DIR/sub.conf")" -ge 2 ]]

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_SUB_DOMAINS=\n' "$path" >"$TEST_DIR/sub-empty-deploy.env"
"$SCRIPT_DIR/render-nginx.sh" "$TEST_DIR/config.yaml" "$TEST_DIR/sub-empty-deploy.env" "$TEST_DIR/sub-empty.conf" "$REALIP" >/dev/null
cmp -s "$OUT" "$TEST_DIR/sub-empty.conf" || { printf 'empty PANDORA_SUB_DOMAINS output differed from no sub domains\n' >&2; exit 1; }

PANDORA_NGINX_VERSION=1.24.0 PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" "$SCRIPT_DIR/render-nginx.sh" \
  "$TEST_DIR/config.yaml" "$TEST_DIR/sub-deploy.env" "$TEST_DIR/sub-legacy.conf" "$REALIP" >/dev/null 2>&1
[[ "$(grep -c 'listen 0.0.0.0:443 ssl http2;' "$TEST_DIR/sub-legacy.conf")" -eq 2 ]]
refute -Eq '^[[:space:]]*http2 on;' "$TEST_DIR/sub-legacy.conf"

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_SUB_DOMAINS=panel.example.test\n' "$path" >"$TEST_DIR/sub-rej-panel.env"
PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/sub-rej-panel.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_SUB_DOMAINS=203.0.113.9\n' "$path" >"$TEST_DIR/sub-rej-ip.env"
PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/sub-rej-ip.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_SUB_DOMAINS=bad_domain.example.test\n' "$path" >"$TEST_DIR/sub-rej-underscore.env"
PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/sub-rej-underscore.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_SUB_DOMAINS=a.example.test,a.example.test\n' "$path" >"$TEST_DIR/sub-rej-dup.env"
PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/sub-rej-dup.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_SUB_DOMAINS=foo.localhost\n' "$path" >"$TEST_DIR/sub-rej-localhost.env"
PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/sub-rej-localhost.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_SUB_DOMAINS=a.example.test\nPANDORA_SUB_DOMAINS=b.example.test\n' "$path" >"$TEST_DIR/sub-rej-multi.env"
PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/sub-rej-multi.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

# 通信域名（域名分工）：只放行 /pdnd/ 的三个路径；缺证书只渲染 80；不能等于面板域名或订阅域名
mkdir -p "$TEST_DIR/nodetls/node-a.example.test"
printf 'cert-dummy\n' >"$TEST_DIR/nodetls/node-a.example.test/fullchain.pem"
printf 'key-dummy\n' >"$TEST_DIR/nodetls/node-a.example.test/privkey.pem"
printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_NODE_DOMAINS= node-a.example.test , NODE-B.example.test\n' "$path" >"$TEST_DIR/node-deploy.env"
PANDORA_NODE_TLS_DIR="$TEST_DIR/nodetls" "$SCRIPT_DIR/render-nginx.sh" \
  "$TEST_DIR/config.yaml" "$TEST_DIR/node-deploy.env" "$TEST_DIR/node.conf" "$REALIP" 2>"$TEST_DIR/node.err" >/dev/null
[[ "$(grep -c 'server_name node-a.example.test;' "$TEST_DIR/node.conf")" -eq 2 ]]
[[ "$(grep -c 'server_name node-b.example.test;' "$TEST_DIR/node.conf")" -eq 1 ]]
grep -Fq 'no certificate for node domain node-b.example.test' "$TEST_DIR/node.err"
[[ "$(grep -c 'location ~ ^/pdnd/' "$TEST_DIR/node.conf")" -eq 1 ]]
# 通信域名的 443 不放订阅、探测与后台
node_443="$(awk '/# 通信域名 node-a.example.test 的 443/{f=1} f' "$TEST_DIR/node.conf")"
printf '%s' "$node_443" | grep -Fq 'return 404;'
! printf '%s' "$node_443" | grep -Fq 'sub-probe'

printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_NODE_DOMAINS=panel.example.test\n' "$path" >"$TEST_DIR/node-rej-panel.env"
PANDORA_NODE_TLS_DIR="$TEST_DIR/nodetls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/node-rej-panel.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"
printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_SUB_DOMAINS=both.example.test\nPANDORA_NODE_DOMAINS=both.example.test\n' "$path" >"$TEST_DIR/node-rej-sub.env"
PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" PANDORA_NODE_TLS_DIR="$TEST_DIR/nodetls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/node-rej-sub.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"
printf 'PANDORA_ADMIN_PATH=%s\nPANDORA_NODE_DOMAINS=203.0.113.9\n' "$path" >"$TEST_DIR/node-rej-ip.env"
PANDORA_NODE_TLS_DIR="$TEST_DIR/nodetls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/node-rej-ip.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"

# 说明：deploy.env 按行读（awk + mapfile），真换行进不了同一个值；
# 第二行另起一个键会被忽略（上面 sub-rej-multi 已覆盖同名键出现两次会 die 的情况）。
# 下面是 PANDORA_SUB_DOMAINS 的非法值反例，全部必须被拒绝。
sub_rej() {
  local value_file="$1"
  printf 'PANDORA_ADMIN_PATH=%s\n' "$path" >"$TEST_DIR/sub-rej-common.env"
  cat "$value_file" "$TEST_DIR/sub-rej-common.env" >"$TEST_DIR/sub-rej-case.env"
  PANDORA_SUB_TLS_DIR="$TEST_DIR/subtls" reject_render "$TEST_DIR/config.yaml" "$TEST_DIR/sub-rej-case.env" "$TEST_DIR/rej.conf" "$TEST_DIR/rej-realip.conf"
}

printf 'PANDORA_SUB_DOMAINS=a.example.test;\n' >"$TEST_DIR/sub-rej-semicolon.value"
sub_rej "$TEST_DIR/sub-rej-semicolon.value"

printf 'PANDORA_SUB_DOMAINS=a{b}.example.test\n' >"$TEST_DIR/sub-rej-brace.value"
sub_rej "$TEST_DIR/sub-rej-brace.value"

printf 'PANDORA_SUB_DOMAINS=a}.example.test\n' >"$TEST_DIR/sub-rej-rbrace.value"
sub_rej "$TEST_DIR/sub-rej-rbrace.value"

# 单引号里不展开，文件里是字面的 $host
printf 'PANDORA_SUB_DOMAINS=$host.example.test\n' >"$TEST_DIR/sub-rej-dollar.value"
sub_rej "$TEST_DIR/sub-rej-dollar.value"

printf 'PANDORA_SUB_DOMAINS=a b.example.test\n' >"$TEST_DIR/sub-rej-space.value"
sub_rej "$TEST_DIR/sub-rej-space.value"

# 反斜杠加 n 两个字符（不是真换行）
printf 'PANDORA_SUB_DOMAINS=a.example.test\\nserver\n' >"$TEST_DIR/sub-rej-literal-n.value"
sub_rej "$TEST_DIR/sub-rej-literal-n.value"

{
  printf 'PANDORA_SUB_DOMAINS='
  for i in $(seq 1 51); do
    [[ "$i" -eq 1 ]] || printf ','
    printf 's%d.example.test' "$i"
  done
  printf '\n'
} >"$TEST_DIR/sub-rej-51.value"
sub_rej "$TEST_DIR/sub-rej-51.value"

printf 'PANDORA_SUB_DOMAINS=localhost\n' >"$TEST_DIR/sub-rej-bare-localhost.value"
sub_rej "$TEST_DIR/sub-rej-bare-localhost.value"

# 模板：仅两种占位符、恰好一行 http2 on;
[[ "$(grep -cE '__PANDORA_(ADMIN_PATH|DOMAIN)__' "$SCRIPT_DIR/nginx-pandora.conf")" -ge 2 ]]
if grep -oE '__[A-Z0-9_]+__' "$SCRIPT_DIR/nginx-pandora.conf" | grep -vxE '__PANDORA_ADMIN_PATH__|__PANDORA_DOMAIN__'; then
  printf 'template has unexpected placeholders\n' >&2
  exit 1
fi
[[ "$(grep -cE '^[[:space:]]*http2 on;' "$SCRIPT_DIR/nginx-pandora.conf")" -eq 1 ]]
banned_words "$SCRIPT_DIR/nginx-pandora.conf"

printf 'render-nginx tests passed\n'
