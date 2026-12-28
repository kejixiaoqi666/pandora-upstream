#!/usr/bin/env bash
# 只消费 worker 最近通过 DNS 验证的主机。独立 certbot 配置，解绑后系统 certbot.timer 不会继续续期。
# 80/443 交给外部反向代理（PANDORA_SKIP_NGINX=1）时，deploy.env 配了 PANDORA_SHOP_EDGE_NGINX（调用那台 nginx 的命令）
# 才接管：站点配置自带上游与限流区，ACME 文件放进本目录；那台 nginx 要把 $dir 按同一路径挂进去并 include edge.conf。
set -euo pipefail
export LC_ALL=C
etc=${PANDORA_ETC_DIR:-/etc/pandora}
tls=$etc/tls
dir=$tls/shops
ca=$dir/letsencrypt
webroot=${PANDORA_ACME_WEBROOT:-/var/www/pandora-acme}
conf=$dir/edge.conf
# 内置 nginx 的上游、限流区与监听地址；外部模式由 main 换掉
up=pandora_public api=pandora_api conn=pandora_conn
listen=(0.0.0.0 '[::]')
edge_nginx=()
val() { [[ -f $1 ]] || return 0; awk -F= -v key="$2" '$1==key {sub(/^[^=]*=/,""); sub(/\r$/,""); v=$0} END{print v}' "$1"; }

render() {
  local host path method cert addr
  if (( ${#edge_nginx[@]} && ${#hosts[@]} )); then
    cat <<EOF
upstream $up { server 127.0.0.1:9000 max_fails=3 fail_timeout=10s; keepalive 8; }
limit_req_zone \$binary_remote_addr zone=$api:4m rate=240r/m;
limit_conn_zone \$binary_remote_addr zone=$conn:4m;
EOF
  fi
  for host in "${hosts[@]}"; do
    printf 'server {\n'
    for addr in "${listen[@]}"; do printf '    listen %s:80;\n' "$addr"; done
    cat <<EOF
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
    printf 'server {\n'
    for addr in "${listen[@]}"; do printf '    listen %s:443 ssl;\n' "$addr"; done
    cat <<EOF
    server_name $host;
    ssl_certificate $cert/fullchain.pem;
    ssl_certificate_key $cert/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    access_log off;
EOF
    # 外部 nginx 里没有面板的错误日志与真实 IP 信任表，沿用它自己的
    (( ${#edge_nginx[@]} )) || printf '    error_log /var/log/nginx/pandora-error.log crit;\n    include %s/cloudflare-realip.conf;\n' "$etc"
    cat <<EOF
    if (\$ssl_server_name != \$host) { return 421; }
    if (\$host != $host) { return 421; }
    limit_conn $conn 32;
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
    for path in /redeem /import /v1/redeem /v1/redeem/preview /shop /v1/shop /v1/shop/pay-methods /v1/shop/renew/lookup /v1/shop/orders; do
      method=GET
      [[ $path != /v1/redeem* && $path != /v1/shop/renew/lookup && $path != /v1/shop/orders ]] || method=POST
      cat <<EOF
    location = $path {
        if (\$request_method != $method) { return 405; }
        limit_req zone=$api burst=20 nodelay;
        proxy_pass http://$up$path;
    }
EOF
    done
    # 分站的付款与查单：订单号在路径里，正则 location 不能给 proxy_pass 带路径
    cat <<EOF
    location ~ "^/v1/shop/orders/[0-9a-f-]{36}(/pay)?\$" {
        if (\$request_method != POST) { return 405; }
        limit_req zone=$api burst=20 nodelay;
        proxy_pass http://$up;
    }
EOF
    printf '    location / { return 404; }\n}\n'
  done
}

test_and_reload() {
  if (( ${#edge_nginx[@]} )); then
    "${edge_nginx[@]}" -t && "${edge_nginx[@]}" -s reload
  else
    nginx -t && systemctl reload nginx
  fi
}

apply() {
  render >"$conf.new"
  if cmp -s "$conf.new" "$conf"; then return; fi
  cp "$conf" "$conf.old"
  mv "$conf.new" "$conf"
  if ! test_and_reload; then
    mv "$conf.old" "$conf"
    exit 1
  fi
  rm -f "$conf.old"
}

main() {
  local dsn rows host email server enabled cmd addr state failed=0 attempts=0
  if [[ $(val "$etc/deploy.env" PANDORA_SKIP_NGINX) == 1 ]]; then
    cmd=$(val "$etc/deploy.env" PANDORA_SHOP_EDGE_NGINX)
    [[ -n $cmd ]] || return 0
    # 命令按空格拆成参数，不经 shell 解释
    [[ $cmd =~ ^[A-Za-z0-9_./=-]+(\ [A-Za-z0-9_./=-]+)*$ ]] || { echo "PANDORA_SHOP_EDGE_NGINX 只能是空格分隔的命令与参数" >&2; exit 1; }
    read -ra edge_nginx <<<"$cmd"
    addr=$(val "$etc/deploy.env" PANDORA_SHOP_EDGE_LISTEN)
    if [[ -n $addr ]]; then
      IFS=, read -ra listen <<<"$addr"
      for addr in "${listen[@]}"; do
        [[ $addr =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ || $addr =~ ^\[[0-9a-f:.]+\]$ ]] || { echo "PANDORA_SHOP_EDGE_LISTEN 只收逗号分隔的 IPv4 或 [IPv6]：$addr" >&2; exit 1; }
      done
    fi
    up=pandora_shop_public api=pandora_shop_api conn=pandora_shop_conn
    webroot=$dir/acme
  fi
  state=${PANDORA_TLS_STATE_DIR:-/var/lib/pandora/tls}
  install -d -m 0755 "$state"
  exec 8>"$state/lock"
  flock -n 8 || return 0
  dsn=$(val "$etc/secrets.env" PANDORA_DATABASE_URL)
  # install-lib.sh 生成的本地运行角色连接串；口令不进 argv。
  [[ $dsn =~ ^postgres://pandora_app:([a-zA-Z0-9_-]+)@127\.0\.0\.1:([0-9]+)/pandora\?sslmode=disable$ ]] || exit 1
  rows=$(PGPASSWORD="${BASH_REMATCH[1]}" PGCONNECT_TIMEOUT=5 psql -XAtq -h 127.0.0.1 -p "${BASH_REMATCH[2]}" -U pandora_app -d pandora -v ON_ERROR_STOP=1 -c "SELECT d.host FROM reseller_shop_domains d JOIN resellers r ON r.user_id=d.owner WHERE r.status='active' AND d.status IN ('issuing','active') AND d.checked_at > now()-interval '10 minutes' ORDER BY d.host")
  [[ -n $rows || -s $conf ]] || return 0
  if (( ${#edge_nginx[@]} )); then
    # 外部 nginx 的 worker 要能读 ACME 文件；证书目录由 certbot 自己设 0700
    install -d -m 0711 "$dir"
    install -d -m 0755 "$webroot"
  else
    install -d -m 0700 "$dir"
  fi
  touch "$conf"
  hosts=()
  while IFS= read -r host; do
    [[ -n $host ]] || continue
    [[ ${#host} -le 240 && $host =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || exit 1
    hosts+=("$host")
  done <<<"$rows"
  apply
  # 外部反代时没有 edge-tls.sh 写的 acme.env，按它的缺省（开）
  enabled=$(val "$tls/acme.env" ACME_ENABLED)
  [[ $enabled != 0 ]] || return 0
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
