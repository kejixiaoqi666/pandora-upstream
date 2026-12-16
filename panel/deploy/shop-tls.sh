#!/usr/bin/env bash
# 只消费 worker 最近通过 DNS 验证的主机。独立 certbot 配置，解绑后系统 certbot.timer 不会继续续期。
set -euo pipefail
export LC_ALL=C
etc=${PANDORA_ETC_DIR:-/etc/pandora}
tls=$etc/tls
dir=$tls/shops
ca=$dir/letsencrypt
webroot=${PANDORA_ACME_WEBROOT:-/var/www/pandora-acme}
conf=$dir/edge.conf
val() { awk -F= -v key="$2" '$1==key {sub(/^[^=]*=/,""); sub(/\r$/,""); v=$0} END{print v}' "$1"; }

render() {
  local host path method cert
  for host in "${hosts[@]}"; do
    cat <<EOF
server {
    listen 0.0.0.0:80;
    listen [::]:80;
    server_name $host;
    access_log off;
    location ^~ /.well-known/acme-challenge/ { root $webroot; try_files \$uri =404; }
    location / { return 444; }
}
EOF
    cert=$ca/live/$host
    [[ -s $cert/fullchain.pem && -s $cert/privkey.pem ]] || continue
    # 续期只改变证书内容；摘要变化也必须触发 reload。
    printf '# %s\n' "$(sha256sum "$cert/fullchain.pem")"
    cat <<EOF
server {
    listen 0.0.0.0:443 ssl;
    listen [::]:443 ssl;
    server_name $host;
    ssl_certificate $cert/fullchain.pem;
    ssl_certificate_key $cert/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    access_log off;
    error_log /var/log/nginx/pandora-error.log crit;
    include $etc/cloudflare-realip.conf;
    if (\$ssl_server_name != \$host) { return 421; }
    if (\$host != $host) { return 421; }
    limit_conn pandora_conn 32;
    limit_req_status 429;
    limit_conn_status 429;
    client_max_body_size 4k;
    proxy_set_header Host \$host;
    proxy_set_header X-Pandora-Shop \$host;
    proxy_set_header X-Real-IP \$remote_addr;
    proxy_set_header X-Forwarded-For \$remote_addr;
    proxy_set_header X-Forwarded-Proto https;
    proxy_hide_header X-Pandora-Shop;
    add_header X-Pandora-Shop \$host always;
EOF
    for path in /redeem /import /v1/redeem /v1/redeem/preview; do
      method=GET
      [[ $path != /v1/* ]] || method=POST
      cat <<EOF
    location = $path {
        if (\$request_method != $method) { return 405; }
        limit_req zone=pandora_api burst=20 nodelay;
        proxy_pass http://pandora_public$path;
    }
EOF
    done
    printf '    location / { return 404; }\n}\n'
  done
}

apply() {
  render >"$conf.new"
  if cmp -s "$conf.new" "$conf"; then return; fi
  cp "$conf" "$conf.old"
  mv "$conf.new" "$conf"
  if ! nginx -t || ! systemctl reload nginx; then
    mv "$conf.old" "$conf"
    exit 1
  fi
  rm -f "$conf.old"
}

main() {
  local dsn rows host email server enabled failed=0 attempts=0
  [[ $(val "$etc/deploy.env" PANDORA_SKIP_NGINX) != 1 ]] || return 0
  exec 8>"${PANDORA_TLS_STATE_DIR:-/var/lib/pandora/tls}/lock"
  flock -n 8 || return 0
  dsn=$(val "$etc/secrets.env" PANDORA_DATABASE_URL)
  # install-lib.sh 生成的本地运行角色连接串；口令不进 argv。
  [[ $dsn =~ ^postgres://pandora_app:([a-zA-Z0-9_-]+)@127\.0\.0\.1:([0-9]+)/pandora\?sslmode=disable$ ]] || exit 1
  rows=$(PGPASSWORD="${BASH_REMATCH[1]}" PGCONNECT_TIMEOUT=5 psql -XAtq -h 127.0.0.1 -p "${BASH_REMATCH[2]}" -U pandora_app -d pandora -v ON_ERROR_STOP=1 -c "SELECT d.host FROM reseller_shop_domains d JOIN resellers r ON r.user_id=d.owner WHERE r.status='active' AND d.status IN ('issuing','active') AND d.checked_at > now()-interval '10 minutes' ORDER BY d.host")
  [[ -n $rows || -s $conf ]] || return 0
  install -d -m 0700 "$dir"
  touch "$conf"
  hosts=()
  while IFS= read -r host; do
    [[ -n $host ]] || continue
    [[ ${#host} -le 240 && $host =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || exit 1
    hosts+=("$host")
  done <<<"$rows"
  apply
  enabled=$(val "$tls/acme.env" ACME_ENABLED)
  [[ $enabled == 1 ]] || return 0
  email=$(val "$tls/acme.env" ACME_EMAIL)
  server=$(val "$tls/acme.env" ACME_SERVER)
  args=(certonly --config-dir "$ca" --non-interactive --agree-tos --webroot -w "$webroot" --keep-until-expiring)
  if [[ -n $email ]]; then args+=(--email "$email"); else args+=(--register-unsafely-without-email); fi
  [[ -z $server ]] || args+=(--server "$server")
  for host in "${hosts[@]}"; do
    if openssl x509 -in "$ca/live/$host/fullchain.pem" -checkend 2592000 -noout &>/dev/null; then continue; fi
    # 即使 CA 拒绝申请也不能每分钟重试。限制单轮时长，避免排在前面的坏域名饿死后面的。
    if [[ -f $dir/$host.try ]] && [[ -n $(find "$dir/$host.try" -mmin -60 -print) ]]; then continue; fi
    touch "$dir/$host.try"
    timeout 100 certbot "${args[@]}" --cert-name "$host" -d "$host" || failed=1
    (( ++attempts < 4 )) || break
  done
  apply
  return "$failed"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then main; fi
