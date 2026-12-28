#!/usr/bin/env bash
# 不占系统端口，不改系统 nginx。真 nginx 代理到本地回显站点，证书由桩 certbot 产生。
set -euo pipefail
T=$(mktemp -d)
trap 'if [[ -n ${pid:-} ]]; then kill "$pid"; wait "$pid" || :; fi; rm -rf "$T"' EXIT
export PANDORA_ETC_DIR=$T PANDORA_TLS_STATE_DIR=$T/state
source "$(dirname "$0")/shop-tls.sh"
mkdir -p "$tls"
touch "$etc/deploy.env" "$etc/cloudflare-realip.conf"
echo 'ACME_ENABLED=1' >"$tls/acme.env"
printf 'PANDORA_DATABASE_URL=postgres://pandora_app:%s@127.0.0.1:5432/pandora?sslmode=disable\n' test >"$etc/secrets.env"
echo shop.example.test >"$T/rows"
psql() { cat "$T/rows"; }
systemctl() { echo "$*" >>"$T/reloads"; }
nginx() { return 0; }
timeout() {
  [[ $2 == certbot && ${!#} == shop.example.test ]] || exit 1
  grep -q 'acme-challenge' "$conf"
  echo "${*:2}" >"$T/certbot.args"
  local dest=$ca/live/shop.example.test
  mkdir -p "$dest"
  openssl req -x509 -newkey rsa:2048 -nodes -days 10 -subj /CN=shop.example.test -keyout "$dest/privkey.pem" -out "$dest/fullchain.pem" 2>/dev/null
}
(main)
[[ $(wc -l <"$T/reloads") == 2 ]]
(main)
[[ $(wc -l <"$T/reloads") == 2 ]]
touch -d '2 hours ago' "$dir/shop.example.test.try"
(main)
[[ $(wc -l <"$T/reloads") == 3 ]]
port=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')

# $1 是 http 级的附加配置（内置 nginx 的上游与限流区在面板模板里，这里补上）
start_nginx() {
  cat >"$T/nginx.conf" <<EOF
pid $T/nginx.pid;
error_log stderr;
events {}
http {
  client_body_temp_path $T/body;
  proxy_temp_path $T/proxy;
  fastcgi_temp_path $T/fastcgi;
  uwsgi_temp_path $T/uwsgi;
  scgi_temp_path $T/scgi;
  access_log off;
  $1
  server {
    listen unix:$T/echo.sock;
    add_header Set-Cookie "session=returned; Secure";
    return 200 "\$request_method \$request_uri \$host \$http_x_pandora_shop \$http_cookie";
  }
EOF
  sed -e "s|listen [0-9.]*:80;|listen unix:$T/acme.sock;|" -e '/listen \[/d' -e "s/listen [0-9.]*:443/listen 127.0.0.1:$port/" \
    -e 's|/var/log/nginx/pandora-error.log|stderr|' -e "s|server 127.0.0.1:9000|server unix:$T/echo.sock|" "$conf" >>"$T/nginx.conf"
  echo '}' >>"$T/nginx.conf"
  rm -f "$T/echo.sock" "$T/acme.sock"
  command nginx -p "$T" -c "$T/nginx.conf" -e stderr -g 'daemon off;' &
  pid=$!
  for _ in {1..100}; do [[ ! -S $T/echo.sock ]] || break; sleep 0.02; done
}
request() { curl -skS --noproxy '*' --resolve "shop.example.test:$port:127.0.0.1" -H 'X-Pandora-Shop: fake.test' -b 'session=sent' -D "$T/headers" "https://shop.example.test:$port/$1" "${@:2}"; }
check_site() {
  local path method
  for path in 'import?t=ID' redeem v1/redeem v1/redeem/preview 'shop?s=abcd2345' 'v1/shop?s=abcd2345' v1/shop/pay-methods \
    v1/shop/renew/lookup v1/shop/orders v1/shop/orders/0d9f3c1e-7a2b-4c5d-8e6f-1a2b3c4d5e6f v1/shop/orders/0d9f3c1e-7a2b-4c5d-8e6f-1a2b3c4d5e6f/pay; do
    method=GET
    [[ $path != v1/redeem* && $path != v1/shop/renew/* && $path != v1/shop/orders* ]] || method=POST
    [[ $(request "$path" -X "$method") == "$method /$path shop.example.test shop.example.test session=sent" ]]
    grep -qi '^Set-Cookie: session=returned' "$T/headers"
  done
  request redeem -I >/dev/null
  grep -q '405' "$T/headers"
  grep -qi '^X-Pandora-Shop: shop.example.test' "$T/headers"
  for path in v1/redeem/holder v1/me import/ v1/shop/orders/not-an-id v1/shop/orders/0d9f3c1e-7a2b-4c5d-8e6f-1a2b3c4d5e6f/cancel; do
    [[ $(request "$path" -X POST -o /dev/null -w '%{http_code}') == 404 ]]
  done
  [[ $(request import -X POST -o /dev/null -w '%{http_code}') == 405 ]]
  [[ $(request redeem -H 'Host: other.example.test' -o /dev/null -w '%{http_code}') == 421 ]]
}
start_nginx "limit_req_zone \$binary_remote_addr zone=pandora_api:1m rate=240r/m;
  limit_conn_zone \$binary_remote_addr zone=pandora_conn:1m;
  upstream pandora_public { server unix:$T/echo.sock; }"
check_site
kill "$pid"; wait "$pid" || :; pid=
: >"$T/rows"
(main)
[[ ! -s $conf ]]

# 外部反代：配了调用命令才接管；没有 acme.env 也签；站点自带上游与限流区，只听指定地址，ACME 文件在店铺目录里
rm -rf "$dir" "$T/reloads" "$tls/acme.env"
printf 'PANDORA_SKIP_NGINX=1\n' >"$etc/deploy.env"
echo shop.example.test >"$T/rows"
(main)
[[ ! -e $dir && ! -e $T/reloads ]]
printf 'PANDORA_SKIP_NGINX=1\nPANDORA_SHOP_EDGE_NGINX=edge-nginx -c x\nPANDORA_SHOP_EDGE_LISTEN=127.0.0.1,[::1]\n' >"$etc/deploy.env"
edge-nginx() { echo "$*" >>"$T/reloads"; }
(main)
[[ $(<"$T/reloads") == $'-c x -t\n-c x -s reload\n-c x -t\n-c x -s reload' ]]
[[ " $(<"$T/certbot.args") " == *" -w $dir/acme "* ]]
[[ $(stat -c %a "$dir") == 711 && $(stat -c %a "$dir/acme") == 755 ]]
# set -e 不管 ! 与 && 前半句的失败，断言都显式退出
grep -q 'listen 127.0.0.1:443 ssl;' "$conf" || exit 1
grep -q 'listen \[::1\]:80;' "$conf" || exit 1
if grep -qE '0\.0\.0\.0|\[::\]|cloudflare-realip|pandora-error|pandora_public|zone=pandora_api' "$conf"; then exit 1; fi
# 坏的地址与命令在动手之前拒绝
printf 'PANDORA_SKIP_NGINX=1\nPANDORA_SHOP_EDGE_NGINX=edge-nginx\nPANDORA_SHOP_EDGE_LISTEN=0.0.0.0;x\n' >"$etc/deploy.env"
if (main) 2>/dev/null; then exit 1; fi
printf 'PANDORA_SKIP_NGINX=1\nPANDORA_SHOP_EDGE_NGINX=edge-nginx $(id)\n' >"$etc/deploy.env"
if (main) 2>/dev/null; then exit 1; fi
[[ $(wc -l <"$T/reloads") == 4 ]]
start_nginx ''
mkdir -p "$dir/acme/.well-known/acme-challenge"
echo token-body >"$dir/acme/.well-known/acme-challenge/tok"
[[ $(curl -sS --unix-socket "$T/acme.sock" http://shop.example.test/.well-known/acme-challenge/tok) == token-body ]]
check_site
echo 'shop TLS: PASS'
