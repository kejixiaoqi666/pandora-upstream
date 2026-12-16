#!/usr/bin/env bash
# 不占系统端口，不改系统 nginx。真 nginx 代理到本地回显站点，证书由桩 certbot 产生。
set -euo pipefail
T=$(mktemp -d)
trap 'if [[ -n ${pid:-} ]]; then kill "$pid"; wait "$pid" || :; fi; rm -rf "$T"' EXIT
export PANDORA_ETC_DIR=$T PANDORA_TLS_STATE_DIR=$T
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
  limit_req_zone \$binary_remote_addr zone=pandora_api:1m rate=240r/m;
  limit_conn_zone \$binary_remote_addr zone=pandora_conn:1m;
  upstream pandora_public { server unix:$T/echo.sock; }
  server {
    listen unix:$T/echo.sock;
    add_header Set-Cookie "session=returned; Secure";
    return 200 "\$request_method \$request_uri \$host \$http_x_pandora_shop \$http_cookie";
  }
EOF
sed -e "s|listen 0.0.0.0:80;|listen unix:$T/acme.sock;|" -e '/listen \[::\]/d' -e "s/0.0.0.0:443/127.0.0.1:$port/" -e 's|/var/log/nginx/pandora-error.log|stderr|' "$conf" >>"$T/nginx.conf"
echo '}' >>"$T/nginx.conf"
command nginx -p "$T" -c "$T/nginx.conf" -e stderr -g 'daemon off;' &
pid=$!
for _ in {1..100}; do [[ ! -S $T/echo.sock ]] || break; sleep 0.02; done
request() { curl -skS --noproxy '*' --resolve "shop.example.test:$port:127.0.0.1" -H 'X-Pandora-Shop: fake.test' -b 'session=sent' -D "$T/headers" "https://shop.example.test:$port/$1" "${@:2}"; }
for path in 'import?t=ID' redeem v1/redeem v1/redeem/preview; do
  method=GET
  [[ $path != v1/* ]] || method=POST
  [[ $(request "$path" -X "$method") == "$method /$path shop.example.test shop.example.test session=sent" ]]
  grep -qi '^Set-Cookie: session=returned' "$T/headers"
done
request redeem -I >/dev/null
grep -q '405' "$T/headers"
grep -qi '^X-Pandora-Shop: shop.example.test' "$T/headers"
for path in v1/redeem/holder v1/me import/; do
  [[ $(request "$path" -X POST -o /dev/null -w '%{http_code}') == 404 ]]
done
[[ $(request import -X POST -o /dev/null -w '%{http_code}') == 405 ]]
[[ $(request redeem -H 'Host: other.example.test' -o /dev/null -w '%{http_code}') == 421 ]]
: >"$T/rows"
(main)
[[ ! -s $conf ]]
echo 'shop TLS: PASS'
