#!/usr/bin/env bash
# install.sh 的常量与函数库（新栈）：路径与配置、PostgreSQL、Redis、发布物、服务与收尾。
# 只定义，不执行；由 install.sh 在校验发布目录后 source，桩测试也可直接 source。

#---- 1. 常量与小工具
SB="${PANDORA_INSTALL_SANDBOX:-}"
INSTALL_DIR="$SB/opt/pandora"
ETC_DIR="$SB/etc/pandora"
CONFIG_FILE="$ETC_DIR/config.yaml"
SECRETS_FILE="$ETC_DIR/secrets.env"
DEPLOY_ENV="$ETC_DIR/deploy.env"
# 备份加密用的 age 私钥：BACKUP_AGE_KEY 是本机读写的路径，BACKUP_AGE_KEY_PATH 是写进 deploy.env 的真实路径
BACKUP_AGE_KEY="$ETC_DIR/backup-age.key"
BACKUP_AGE_KEY_PATH=/etc/pandora/backup-age.key
LOG_DIR="$SB/var/log/pandora"
BACKUP_DIR="$SB/var/backups/pandora"
SYSTEMD_DIR="$SB/etc/systemd/system"
PG_ETC="$SB/etc/postgresql"
REDIS_CONF="$SB/etc/redis/redis.conf"
LOGROTATE_DIR="$SB/etc/logrotate.d"
SYSCTL_DIR="$SB/etc/sysctl.d"
CGROUP_ROOT="$SB/sys/fs/cgroup"
IF_INET6="$SB/proc/net/if_inet6"
MEMINFO="$SB/proc/meminfo"

PANDORA_USER=pandora
PG_MAJOR=18
DB_NAME=pandora
REDIS_UNIT=redis-server
SERVICES=(pandora-serve pandora-worker)
UNITS=(pandora-serve.service pandora-worker.service pandora-backup.service pandora-backup.timer
  pandora-health.service pandora-health.timer pandora-tls-renew.service pandora-tls-renew.timer
  pandora-shop-tls.service pandora-shop-tls.timer
  pandora-geoip.service pandora-geoip.timer pandora-upgrade-resume.service)
HOST_SCRIPTS=(install-web.sh admin-url.sh bootstrap.sh render-nginx.sh backup-postgres.sh verify-backup.sh restore-postgres.sh
  healthcheck.sh error-groups.sh edge-tls.sh shop-tls.sh update-cloudflare-realip.sh update-geoip.sh pg-revive.sh psql.sh node-round.sh)
# node-round.src：node-round.sh 的来历（build-release.sh 写），面板机上的节点轮次开轮前拿它核自己不比包里的旧
HOST_DATA=(configure-app-role.sql nginx-pandora.conf backup-webdav.example.json RUNBOOK.md node-round.src)
DROPIN=pandora.conf

say() { printf '\033[1;32m%s\033[0m\n' "$*"; }
die() { printf '\033[1;31m%s\033[0m\n' "$*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "缺少 $1"; }

pandora_sandboxed() { [ -n "$SB" ]; }

pandora_own() {
  chown "$1" "${@:2}"
}

#---- 2. 读写 KEY=VALUE 文件（秘密文件，绝不 source / eval）
pandora_env_value() {
  [ -f "$1" ] || { printf '\n'; return 0; }
  awk -F= -v key="$2" '$1 == key { sub(/^[^=]*=/, ""); sub(/\r$/, ""); v = $0 } END { print v }' "$1"
}

pandora_export_env_file() {
  local f="$1" line k v
  [ -f "$f" ] || return 0
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    [[ "$line" =~ ^[A-Z][A-Z0-9_]*= ]] || continue
    k="${line%%=*}"
    v="${line#*=}"
    export "$k=$v"
  done <"$f"
}

pandora_env_append_missing() {
  local env_file="$1" line tmp mode added=() orig_mode
  shift
  PANDORA_ENV_ADDED=""
  [ -f "$env_file" ] || die "找不到 $env_file"
  orig_mode="$(stat -c %a -- "$env_file")"
  for line in "$@"; do
    grep -q "^${line%%=*}=" "$env_file" || added+=("$line")
  done
  [ "${#added[@]}" -gt 0 ] || return 0
  tmp="$(mktemp "$(dirname -- "$env_file")/env.tmp.XXXXXX")"
  chmod 0600 "$tmp"
  {
    cat "$env_file"
    printf '\n# install.sh 升级时补上的新键（原有的行没动）\n'
    printf '%s\n' "${added[@]}"
  } >"$tmp"
  chmod "$orig_mode" "$tmp"
  mv -f -- "$tmp" "$env_file"
  for line in "${added[@]}"; do
    PANDORA_ENV_ADDED="${PANDORA_ENV_ADDED:+$PANDORA_ENV_ADDED }${line%%=*}"
  done
}

pandora_gen_password() { openssl rand -hex 24; }

pandora_url_host() {
  local url="${1%/}"
  [[ "$url" =~ ^https?://([^/:]+) ]] || return 1
  printf '%s\n' "${BASH_REMATCH[1],,}"
}

# 首装生成三个配置文件，口令与密钥现生成，只经 printf（内建，不进参数表）写进 umask 077 的临时文件再改名。
# secrets.env 最后写：它在不在就是「首装 / 升级」的判据，前面任何一步失败重跑仍按首装处理。
pandora_write_new_config() {
  local public_base_url="$1" grpc_public_host="$2" pg_port="$3"
  local app_pw owner_pw redis_pw super_pw master jwt_pub jwt_admin admin_path
  local deploy_tmp config_tmp secrets_tmp grpc_host
  install -d -m 0750 "$ETC_DIR"
  pandora_own root:pandora "$ETC_DIR"
  app_pw="$(pandora_gen_password)"
  owner_pw="$(pandora_gen_password)"
  redis_pw="$(pandora_gen_password)"
  super_pw="$(pandora_gen_password)"
  master="$(openssl rand -base64 32)"
  jwt_pub="$(openssl rand -hex 32)"
  jwt_admin="$(openssl rand -hex 32)"
  admin_path="ops_$(openssl rand -hex 12)"
  grpc_host="$grpc_public_host"
  [ -n "$grpc_host" ] || grpc_host="$(pandora_url_host "$public_base_url")"
  (
    umask 077
    deploy_tmp="$(mktemp "$ETC_DIR/deploy.env.tmp.XXXXXX")"
    config_tmp="$(mktemp "$ETC_DIR/config.yaml.tmp.XXXXXX")"
    secrets_tmp="$(mktemp "$ETC_DIR/secrets.env.tmp.XXXXXX")"
    printf '%s\n' \
      "POSTGRES_PORT=$pg_port" \
      "POSTGRES_DB=pandora" \
      "POSTGRES_SUPER_PASSWORD=$super_pw" \
      "PANDORA_DATABASE_MIGRATION_URL=postgres://pandora_owner:${owner_pw}@127.0.0.1:${pg_port}/pandora?sslmode=disable" \
      "PANDORA_ADMIN_PATH=$admin_path" \
      "PANDORA_SYSTEMD_HARDENING=1" >"$deploy_tmp"
    pandora_backup_env_lines >>"$deploy_tmp"
    chmod 0600 "$deploy_tmp"
    pandora_own root:root "$deploy_tmp"
    mv -f -- "$deploy_tmp" "$DEPLOY_ENV"
    printf '%s\n' \
      '# pandora 配置（install.sh 生成）。秘密不在这里，在 /etc/pandora/secrets.env' \
      'env: production' \
      "public_base_url: $public_base_url" \
      'http:' \
      '  public:' \
      '    addr: 127.0.0.1:9000' \
      '  admin:' \
      '    addr: 127.0.0.1:9001' \
      'grpc:' \
      '  node:' \
      '    addr: ":9443"' \
      "    public_host: $grpc_host" \
      'pdnd:' \
      '  dist_dir: /opt/pandora/pdnd-dist' \
      'geoip:' \
      '  ipv4_db: /opt/pandora/geoip/ip2region_v4.xdb' \
      '  ipv6_db: /opt/pandora/geoip/ip2region_v6.xdb' \
      'backup:' \
      '  dir: /var/backups/pandora' \
      'log:' \
      '  level: info' >"$config_tmp"
    chmod 0640 "$config_tmp"
    pandora_own root:pandora "$config_tmp"
    mv -f -- "$config_tmp" "$CONFIG_FILE"
    printf '%s\n' \
      "PANDORA_DATABASE_URL=postgres://pandora_app:${app_pw}@127.0.0.1:${pg_port}/pandora?sslmode=disable" \
      "PANDORA_REDIS_URL=redis://:${redis_pw}@127.0.0.1:6379/0" \
      "PANDORA_SECRETS_MASTER_KEY=$master" \
      "PANDORA_AUTH_PUBLIC_JWT_SECRET=$jwt_pub" \
      "PANDORA_AUTH_ADMIN_JWT_SECRET=$jwt_admin" >"$secrets_tmp"
    chmod 0640 "$secrets_tmp"
    pandora_own root:pandora "$secrets_tmp"
    mv -f -- "$secrets_tmp" "$SECRETS_FILE"
  )
}

# 备份加密用的 age 密钥：没有就生成（root 0600），已有的绝不覆盖（旧备份只能用它解开）。
# 公钥（recipient）记进 BACKUP_AGE_RECIPIENT。私钥与备份在同一台机器，机器整体丢失时要另存（见收尾提示）
pandora_ensure_backup_key() {
  if [ ! -f "$BACKUP_AGE_KEY" ]; then
    (umask 077 && age-keygen -o "$BACKUP_AGE_KEY" 2>/dev/null) || die "生成备份加密密钥失败（age-keygen）"
  fi
  chmod 0600 "$BACKUP_AGE_KEY"
  pandora_own root:root "$BACKUP_AGE_KEY"
  BACKUP_AGE_RECIPIENT="$(age-keygen -y "$BACKUP_AGE_KEY")" || die "读不出备份加密密钥的公钥：$BACKUP_AGE_KEY"
  [[ "$BACKUP_AGE_RECIPIENT" == age1* ]] || die "备份加密密钥的公钥不像 age 收件人：$BACKUP_AGE_KEY"
}

# deploy.env 里备份脚本要的键（backup-postgres.sh 缺了就拒绝备份）。首装写进去，升级缺了才补，已有的值不动
pandora_backup_env_lines() {
  printf '%s\n' \
    "PANDORA_BACKUP_RETENTION_DAYS=14" \
    "PANDORA_BACKUP_AGE_RECIPIENT=$BACKUP_AGE_RECIPIENT" \
    "PANDORA_BACKUP_AGE_IDENTITY=$BACKUP_AGE_KEY_PATH"
}

pandora_ensure_backup_env() {
  local lines=()
  mapfile -t lines < <(pandora_backup_env_lines)
  pandora_env_append_missing "$DEPLOY_ENV" "${lines[@]}"
}

# 升级前核对三个配置文件是 install.sh 生成的（键齐全），并把属主与权限收回到约定值；内容一个字节不改。
pandora_require_config_files() {
  local k v missing=()
  [ -f "$DEPLOY_ENV" ] && [ -f "$SECRETS_FILE" ] && [ -f "$CONFIG_FILE" ] || die "不是 install.sh 生成的，拒绝升级（缺少配置文件）"
  for k in POSTGRES_PORT POSTGRES_SUPER_PASSWORD PANDORA_DATABASE_MIGRATION_URL PANDORA_ADMIN_PATH; do
    v="$(pandora_env_value "$DEPLOY_ENV" "$k")"
    [ -n "$v" ] || missing+=("deploy.env:$k")
  done
  for k in PANDORA_DATABASE_URL PANDORA_REDIS_URL PANDORA_SECRETS_MASTER_KEY PANDORA_AUTH_PUBLIC_JWT_SECRET PANDORA_AUTH_ADMIN_JWT_SECRET; do
    v="$(pandora_env_value "$SECRETS_FILE" "$k")"
    [ -n "$v" ] || missing+=("secrets.env:$k")
  done
  grep -q '^public_base_url:' "$CONFIG_FILE" || missing+=("config.yaml:public_base_url")
  if [ "${#missing[@]}" -gt 0 ]; then
    die "不是 install.sh 生成的，拒绝升级（缺：${missing[*]}）"
  fi
  chmod 0600 "$DEPLOY_ENV"
  pandora_own root:root "$DEPLOY_ENV"
  chmod 0640 "$CONFIG_FILE" "$SECRETS_FILE"
  pandora_own root:pandora "$CONFIG_FILE" "$SECRETS_FILE"
  chmod 0750 "$ETC_DIR"
  pandora_own root:pandora "$ETC_DIR"
}

pandora_config_public_base_url() {
  awk '/^[[:space:]]*public_base_url:[[:space:]]*/ {
    line = $0
    sub(/^[^:]*:[[:space:]]*/, "", line)
    gsub(/^["'\'']|["'\'']$/, "", line)
    gsub(/^[[:space:]]+|[[:space:]]+$/, "", line)
    print line
    exit
  }' "$CONFIG_FILE" 2>/dev/null
}

#---- 3. 系统包、用户、目录
pandora_install_packages() {
  local need_apt=0 codename gpg_dir list_file
  if [ ! -x "$SB/usr/lib/postgresql/18/bin/postgres" ] && [ ! -x /usr/lib/postgresql/18/bin/postgres ]; then
    need_apt=1
    gpg_dir="$SB/etc/apt/trusted.gpg.d"
    list_file="$SB/etc/apt/sources.list.d/pgdg.list"
    install -d -m 0755 "${gpg_dir%/*}" "${list_file%/*}"
    curl -fsSL https://www.postgresql.org/media/keys/ACCC4CF8.asc | install -m 0644 /dev/stdin "$gpg_dir/postgresql.asc" \
      || die "下载 PGDG 签名公钥失败"
    codename="$(. /etc/os-release && printf '%s' "${VERSION_CODENAME:-}")"
    [ -n "$codename" ] || die "读不出 VERSION_CODENAME"
    printf '%s\n' "deb http://apt.postgresql.org/pub/repos/apt ${codename}-pgdg main" >"$list_file"
  fi
  command -v redis-server >/dev/null 2>&1 || need_apt=1
  command -v age-keygen >/dev/null 2>&1 || need_apt=1
  command -v setfacl >/dev/null 2>&1 || need_apt=1
  # PANDORA_SKIP_NGINX=1（pandora_load_skip_nginx_switch 定）：这台的 80/443 归别的反向代理，不装系统包 nginx，
  # 也不碰它的配置与证书。下面真装时同样要判：别的包缺了照样跑 apt，不能顺带把 nginx 装上
  [ "${PANDORA_SKIP_NGINX:-}" = 1 ] || command -v nginx >/dev/null 2>&1 || need_apt=1
  [ "${PANDORA_SKIP_NGINX:-}" = 1 ] || command -v certbot >/dev/null 2>&1 || need_apt=1
  [ "$need_apt" = 1 ] || return 0
  DEBIAN_FRONTEND=noninteractive apt-get update -qq || die "apt-get update 失败"
  if [ ! -x "$SB/usr/lib/postgresql/18/bin/postgres" ] && [ ! -x /usr/lib/postgresql/18/bin/postgres ]; then
    LC_ALL=C.UTF-8 LANG=C.UTF-8 DEBIAN_FRONTEND=noninteractive apt-get install -y -qq postgresql-18 postgresql-client-18 \
      || die "安装 postgresql-18 失败"
  fi
  command -v redis-server >/dev/null 2>&1 || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq redis-server \
    || die "安装 redis-server 失败"
  [ "${PANDORA_SKIP_NGINX:-}" = 1 ] || command -v nginx >/dev/null 2>&1 \
    || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq nginx || die "安装 nginx 失败"
  [ "${PANDORA_SKIP_NGINX:-}" = 1 ] || command -v certbot >/dev/null 2>&1 \
    || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq certbot || die "安装 certbot 失败"
  command -v age-keygen >/dev/null 2>&1 || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq age \
    || die "安装 age 失败（备份加密要用）"
  command -v setfacl >/dev/null 2>&1 || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq acl \
    || die "安装 acl 失败（巡检只读账号的日志读权限要用）"
}

pandora_ensure_user() {
  getent passwd pandora >/dev/null 2>&1 && return 0
  useradd --system --user-group --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin pandora \
    || die "创建系统用户 pandora 失败"
}

pandora_ensure_dirs() {
  # 不接管可能已由其他账号填充的资源树，也不跟随链接。
  local dir
  for dir in "$INSTALL_DIR" "$INSTALL_DIR/web" "$INSTALL_DIR/web/releases"; do
    if [[ ! -e $dir ]]; then mkdir -p -m 0755 "$dir"; fi
    [[ -d $dir && ! -L $dir && $(stat -c %u "$dir") == "$EUID" && $(stat -c %a "$dir") == 755 ]] || die "前端目录属主或权限不安全：$dir"
  done
  local unsafe
  unsafe=$(find "$INSTALL_DIR/web" \( ! -uid "$EUID" -o -perm /022 -o \( ! -type d ! -type f \) \) -print -quit) || die '检查前端目录失败'
  [[ -z $unsafe ]] || die '前端目录存在非部署方独占的文件'
  install -d -m 0755 "$INSTALL_DIR/bin" "$INSTALL_DIR/deploy" "$INSTALL_DIR/pdnd-dist" "$INSTALL_DIR/geoip"
  pandora_own root:root "$INSTALL_DIR/bin" "$INSTALL_DIR/deploy" "$INSTALL_DIR/pdnd-dist" "$INSTALL_DIR/geoip"
  install -d -m 0750 "$ETC_DIR"
  pandora_own root:pandora "$ETC_DIR"
  install -d -m 0750 "$LOG_DIR"
  pandora_own pandora:pandora "$LOG_DIR"
  install -d -m 0750 "$BACKUP_DIR"
  pandora_own root:pandora "$BACKUP_DIR"
  install -d -m 0755 "$SB/var/www/pandora-acme"
  pandora_own root:root "$SB/var/www/pandora-acme"
}

# 巡检只读账号 pandora-ro（prod-ops skill：每天的巡检用它登录，root 只留给升级与修复）。没有 sudo，口令是 '*'（没有可用口令，
# 但不是 '!' 锁定：UsePAM no 的 sshd 连钥匙登录也拒锁定账号），只能用钥匙登录。钥匙不随发布包走，由 prod-ops 的
# deploy.sh ro-key 写进 authorized_keys；家目录、.ssh 与 authorized_keys 都归 root，它自己改不了。它能读的只有：
#   - /var/log/pandora：ACL 给它读与列，默认 ACL 让新文件同样可读。lumberjack 轮转出的新文件沿用旧文件的权限位（服务 UMask
#     0027 不挡 0640），首次新建却是 0600、ACL 掩码为空，所以两个服务日志不存在时先建成 0640；
#   - 备份目录：只能列（文件本身 root 0600，读不了内容）；
#   - journal：systemd-journal 组；
#   - 库：configure-app-role.sql 建的同名角色，本机 peer 认证，只读巡检用到的几列。
PANDORA_RO_USER=pandora-ro
PANDORA_RO_HOME="$SB/var/lib/pandora-ro"
pandora_readonly_user_ok() {
  local ent uid gid home shell g
  ent="$(getent passwd "$PANDORA_RO_USER")" || return 1
  IFS=: read -r _ _ uid gid _ home shell <<<"$ent"
  [ "$home" = /var/lib/pandora-ro ] && [ "$shell" = /bin/bash ] || return 1
  [[ "$uid" =~ ^[0-9]+$ ]] && (( uid > 0 && uid < 1000 )) || return 1
  [ "$(getent group "$gid" | cut -d: -f1)" = "$PANDORA_RO_USER" ] || return 1
  for g in $(id -nG "$PANDORA_RO_USER") ; do
    case "$g" in "$PANDORA_RO_USER" | systemd-journal) ;; *) return 1 ;; esac
  done
}
pandora_ensure_readonly_user() {
  local keys="$PANDORA_RO_HOME/.ssh/authorized_keys" f
  if ! getent passwd "$PANDORA_RO_USER" >/dev/null 2>&1; then
    useradd --system --user-group --home-dir /var/lib/pandora-ro --no-create-home --shell /bin/bash "$PANDORA_RO_USER" \
      || die "创建巡检只读账号 $PANDORA_RO_USER 失败"
  fi
  # 同名账号已在（不管谁建的）：改任何东西之前核它是不是我们要的专用账号，不是就拒绝接管（比如在 pandora 组里能读 secrets.env、
  # 家目录不在这里时 sshd 用的不是归 root 的那份 authorized_keys）
  pandora_readonly_user_ok || die "已有的 $PANDORA_RO_USER 账号不是安装器要的专用账号（须系统 UID、主组 $PANDORA_RO_USER、附加组只能是 systemd-journal、家目录 /var/lib/pandora-ro、shell /bin/bash）：核实后删掉它或改好再重跑；什么都没改"
  usermod -p '*' "$PANDORA_RO_USER" || die "设 $PANDORA_RO_USER 的口令字段失败"
  if getent group systemd-journal >/dev/null 2>&1; then
    usermod -a -G systemd-journal "$PANDORA_RO_USER" || die "把 $PANDORA_RO_USER 加进 systemd-journal 组失败"
  fi
  install -d -m 0755 "$PANDORA_RO_HOME" "$PANDORA_RO_HOME/.ssh"
  [ -f "$keys" ] || install -m 0644 /dev/null "$keys"
  chmod 0644 "$keys"
  pandora_own root:root "$PANDORA_RO_HOME" "$PANDORA_RO_HOME/.ssh" "$keys"
  for f in serve.log worker.log; do
    [ -e "$LOG_DIR/$f" ] && continue
    install -m 0640 /dev/null "$LOG_DIR/$f" && pandora_own pandora:pandora "$LOG_DIR/$f" || die "预建 $LOG_DIR/$f 失败"
  done
  setfacl -m "u:$PANDORA_RO_USER:rx,d:u::rwx,d:g::---,d:o::---,d:u:$PANDORA_RO_USER:rx" "$LOG_DIR" \
    || die "给 $PANDORA_RO_USER 开 $LOG_DIR 的读权限失败"
  find "$LOG_DIR" -mindepth 1 -maxdepth 1 -type f -exec setfacl -m "u:$PANDORA_RO_USER:r" {} + \
    || die "给 $PANDORA_RO_USER 开 $LOG_DIR 里日志的读权限失败"
  setfacl -m "u:$PANDORA_RO_USER:rx" "$BACKUP_DIR" || die "给 $PANDORA_RO_USER 开 $BACKUP_DIR 的列目录权限失败"
}

#---- 4. PostgreSQL
pandora_pg_peer() { (cd / && runuser -u postgres -- psql -X -q -v ON_ERROR_STOP=1 "$@"); }

pandora_pg_cluster_port() {
  pg_lsclusters 2>/dev/null \
    | awk -v v="$1" '$1 == v && $2 == "main" && $4 ~ /^online/ { print $3; found = 1; exit } END { exit !found }'
}

pandora_ensure_pg_cluster() {
  local ver="$1" _
  if ! pg_lsclusters 2>/dev/null | awk -v v="$ver" '$1 == v && $2 == "main" { found = 1 } END { exit !found }'; then
    say "  初始化 PostgreSQL ${ver}/main 集群"
    LC_ALL=C pg_createcluster --locale=C.UTF-8 --encoding=UTF8 "$ver" main 2>&1 | tail -3 \
      || die "PostgreSQL ${ver}/main 集群初始化失败"
  fi
  systemctl reset-failed "postgresql@${ver}-main" 2>/dev/null || true
  systemctl start "postgresql@${ver}-main" 2>/dev/null || true
  pandora_wait_pg_online "$ver" || die "PostgreSQL ${ver}/main 起不来：journalctl -u postgresql@${ver}-main -n 50"
}

pandora_wait_pg_online() {
  local _
  for _ in $(seq 1 "${2:-15}"); do
    pandora_pg_cluster_port "$1" >/dev/null && return 0
    sleep 1
  done
  return 1
}

pandora_pg_conf_dir() { printf '%s/%s/main\n' "$PG_ETC" "$1"; }
pandora_pg_tuning_file() { printf '%s/conf.d/pandora.conf\n' "$(pandora_pg_conf_dir "$1")"; }

pandora_check_pg_conf_include() {
  local dir conf
  dir="$(pandora_pg_conf_dir "$1")"
  conf="$dir/postgresql.conf"
  [ -f "$conf" ] || die "找不到 $conf，停下（什么都还没改）"
  awk -v q="'" -v abs="$dir/conf.d" '
    /^[[:space:]]*include_dir([[:space:]=]|$)/ {
      line = $0
      sub(/^[[:space:]]*include_dir[[:space:]]*(=[[:space:]]*)?/, "", line)
      if (substr(line, 1, 1) != q) next
      line = substr(line, 2)
      end = index(line, q)
      if (end == 0) next
      v = substr(line, 1, end - 1); rest = substr(line, end + 1)
      sub(/\/$/, "", v)
      if ((v == "conf.d" || v == abs) && rest ~ /^[[:space:]]*(#.*)?$/) found = 1
    }
    END { exit !found }' "$conf" \
    || die "$conf 里没有生效的 include_dir = 'conf.d'，停下（什么都还没改）"
}

pandora_write_file() {
  install -d -m 0755 "${1%/*}"
  cat >"$1.next" && chmod 0644 "$1.next" && mv -f -- "$1.next" "$1"
}

pandora_dropin_file() { printf '%s\n' "$SYSTEMD_DIR/$1.d/$DROPIN"; }
pandora_write_dropin() {
  local file
  file="$(pandora_dropin_file "$1")"
  install -d -m 0755 "${file%/*}"
  printf '%s\n' "$2" >"$file.next" && chmod 0644 "$file.next" && mv -f -- "$file.next" "$file"
}
pandora_remove_dropin() { rm -f -- "$(pandora_dropin_file "$1")"; }
pandora_apply_dropin() {
  local file
  file="$(pandora_dropin_file "$1")"
  if [ -f "$file" ] && [ "$(cat "$file")" = "$2" ]; then return 1; fi
  pandora_write_dropin "$1" "$2"
}
pandora_restore_dropin() {
  if [ "$2" = 1 ]; then pandora_write_dropin "$1" "$3"; else pandora_remove_dropin "$1"; fi
}

pandora_pg_hardening_dropin() {
  cat <<'UNIT'
User=postgres
Group=postgres
ExecStartPre=+/usr/bin/install -d -m 2775 -o postgres -g postgres /run/postgresql
NoNewPrivileges=yes
CapabilityBoundingSet=
AmbientCapabilities=
PrivateTmp=yes
PrivateDevices=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=/var/lib/postgresql -/var/log/postgresql /run/postgresql
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
ProtectProc=invisible
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
IPAddressDeny=any
IPAddressAllow=localhost
SystemCallArchitectures=native
SystemCallErrorNumber=EPERM
SystemCallFilter=~@clock @cpu-emulation @debug @module @mount @obsolete @raw-io @reboot @swap
UNIT
}

# PostgreSQL 单元的内存上限（MiB）：本机内存的四分之一，按 256 MiB 向下取整，最少 1024。
# cgroup 的上限把三样算在一起：shared_buffers 那份不能换出的 shmem（约 150 MB）、各后端的私有内存（一个 2.5–33 MB）、
# 系统页缓存（shared_buffers 之外 PG 读表全靠它，effective_cache_size 也按它估）。以前定死 512M，12-10 生产
# （16 GB 主机、库 3.9 GB）撞上限 550 万次：平时缓存被挤到一百来 MB、反复丢了重读，PG 的 IO 压力一半时间在全卡；
# 后端私有内存涨到约 333 MiB 时缓存已不到 1 MB、没东西可回收，一小时 OOM 了 4 次。
# 最少 1024：max_connections 60 个后端各按约 8 MB 加 shmem，最坏约 650–750 MB，再给缓存留点地方；
# 取整是为了内存读数小有出入时 drop-in 不变、不白重启 PG
pandora_pg_memory_max_mb() {
  local kb
  kb="$(awk '/^MemTotal:/ { print $2; exit }' "$MEMINFO" 2>/dev/null)"
  [[ "$kb" =~ ^[0-9]+$ ]] || kb=0
  local mb=$(( kb / 1024 / 4 / 256 * 256 ))
  (( mb >= 1024 )) || mb=1024
  printf '%s\n' "$mb"
}

pandora_pg_dropin() {
  printf '%s\n' '# pandora（install.sh 生成）：资源约束一直在，隔离随 PANDORA_SYSTEMD_HARDENING' '[Service]' \
    "MemoryMax=$(pandora_pg_memory_max_mb)M" 'MemorySwapMax=0' 'OOMPolicy=continue' 'ExecStopPost=+/opt/pandora/deploy/pg-revive.sh %i'
  [ "${PANDORA_HARDENING:-1}" != 1 ] || pandora_pg_hardening_dropin
}

pandora_unit_failure_hint() {
  if [ "$(systemctl show -p ExecMainStatus --value "$1" 2>/dev/null)" = 226 ] \
      || journalctl -u "$1" -n 80 --no-pager 2>/dev/null | grep -Eq '226/NAMESPACE|step NAMESPACE'; then
    printf '%s\n' "原因是 226/NAMESPACE：这台主机不支持 systemd 沙箱要的挂载命名空间。确认是这样，就用 PANDORA_SYSTEMD_HARDENING=0 重跑（记进 deploy.env，之后的升级沿用）"
  else
    printf '%s\n' "原因看 journalctl -u $1 -n 50。确实要关掉这层加固，用 PANDORA_SYSTEMD_HARDENING=0 重跑（记进 deploy.env）"
  fi
}

pandora_pg_online_budget() {
  local started
  started="$(date +%s)"
  pandora_pg_peer -p "$1" -d postgres -c CHECKPOINT >/dev/null 2>&1 || true
  echo $(( 30 + 3 * ($(date +%s) - started) ))
}

# 调参文件进 conf.d、资源约束与隔离进 drop-in；两样都没变就不重启 PG。改了起不来：两样都还原成这次之前的样子、
# 再起一次；还原后在线返回 1（install.sh 记进 HARDEN_FAILED，服务照常装完再报错），还原后仍起不来直接 die。
pandora_apply_pg_config() {
  local ver="$1" port="$2" src="$3" unit="postgresql@$1-main.service"
  local conf dropin had_conf=0 prev_conf="" had_dropin=0 prev_dropin="" conf_changed=0 dropin_changed=0
  local what budget hint
  conf="$(pandora_pg_tuning_file "$ver")"
  dropin="$(pandora_dropin_file "$unit")"
  [ -f "$src" ] || die "找不到 PostgreSQL 调参文件 $src"
  if [ -f "$conf" ]; then had_conf=1; prev_conf="$(cat "$conf")"; fi
  if [ -f "$dropin" ]; then had_dropin=1; prev_dropin="$(cat "$dropin")"; fi
  if [ "$had_conf" != 1 ] || ! cmp -s "$src" "$conf"; then
    pandora_write_file "$conf" <"$src" || die "写 $conf 失败"
    conf_changed=1
  fi
  if pandora_apply_dropin "$unit" "$(pandora_pg_dropin)"; then dropin_changed=1; fi
  [ "$conf_changed" = 1 ] || [ "$dropin_changed" = 1 ] || return 0
  what=""
  [ "$conf_changed" != 1 ] || what="调参 $conf"
  if [ "$dropin_changed" = 1 ]; then
    [ -z "$what" ] || what+="、"
    what+="drop-in $(pandora_dropin_file "$unit")"
  fi
  budget="$(pandora_pg_online_budget "$port")"
  systemctl daemon-reload
  systemctl restart "$unit" 2>/dev/null || true
  if pandora_wait_pg_online "$ver" "$budget"; then
    say "  PostgreSQL $ver/main：已应用$what，重启后在线"
    return 0
  fi
  if [ "$dropin_changed" = 1 ]; then hint="$(pandora_unit_failure_hint "$unit")"; else hint="原因看 journalctl -u $unit -n 50。"; fi
  [ "$conf_changed" != 1 ] || hint+="这次也换了 $conf：若是其中某个参数这台机器起不来，日志里的 FATAL 行会写出是哪个"
  if [ "$had_conf" = 1 ]; then
    printf '%s\n' "$prev_conf" | pandora_write_file "$conf" || die "PostgreSQL $ver/main 起不来，写回之前的 $conf 也失败"
  else
    rm -f -- "$conf"
  fi
  pandora_restore_dropin "$unit" "$had_dropin" "$prev_dropin"
  systemctl daemon-reload
  systemctl reset-failed "$unit" 2>/dev/null || true
  systemctl restart "$unit" 2>/dev/null || true
  if pandora_wait_pg_online "$ver" "$budget"; then
    say "  ! PostgreSQL $ver/main 应用$what后起不来；调参文件与 drop-in 已还原成这次之前的样子，核实已在线。$hint" >&2
    return 1
  fi
  die "PostgreSQL $ver/main 应用$what后起不来；调参文件与 drop-in 已还原成这次之前的样子，但 $budget 秒内仍没在线（journalctl -u $unit -n 50）。$hint"
}

pandora_swap_accounting_note() {
  if [ -f "$CGROUP_ROOT/cgroup.controllers" ] && [ -e "$CGROUP_ROOT/system.slice/memory.swap.max" ]; then
    say "  面板的服务不换出到硬盘：PostgreSQL、Redis 与 pandora-serve / pandora-worker 都带 MemorySwapMax=0（cgroup v2，swap 记账已开）"
    return 0
  fi
  say "  ! 本机 cgroup 不是 v2 或没开 swap 记账：MemorySwapMax=0 被 systemd 忽略，PostgreSQL、Redis 与面板服务仍可能被换出到交换区（不影响安装）"
}

# pandora_env_set <文件> <键> <值>：把 deploy.env 里这个键改成这个值（有就原地改那一行，没有就补在末尾），其余行不动
pandora_env_set() {
  local env_file="$1" key="$2" v="$3" tmp
  if grep -q "^$key=" "$env_file"; then
    tmp="$(mktemp "$env_file.tmp.XXXXXX")"
    chmod 0600 "$tmp"
    PANDORA_KEY="$key" PANDORA_SWITCH="$v" awk 'index($0, ENVIRON["PANDORA_KEY"] "=") == 1 { print ENVIRON["PANDORA_KEY"] "=" ENVIRON["PANDORA_SWITCH"]; next } { print }' \
      "$env_file" >"$tmp" && mv -f -- "$tmp" "$env_file" || { rm -f -- "$tmp"; die "改 $env_file 的 $key 失败"; }
  else
    pandora_env_append_missing "$env_file" "$key=$v"
  fi
}

pandora_load_hardening_switch() {
  local env_file="$DEPLOY_ENV" v="${PANDORA_SYSTEMD_HARDENING:-}" from_env=1
  if [ -z "$v" ]; then
    from_env=0
    v="$(pandora_env_value "$env_file" PANDORA_SYSTEMD_HARDENING)"
  fi
  case "${v:-1}" in
    1|on|yes|true) v=1 ;;
    0|off|no|false) v=0 ;;
    *) die "PANDORA_SYSTEMD_HARDENING 只认 1（开，缺省）或 0（关）：$v" ;;
  esac
  if [ "$from_env" = 1 ] && [ -f "$env_file" ] \
      && [ "$(pandora_env_value "$env_file" PANDORA_SYSTEMD_HARDENING)" != "$v" ]; then
    pandora_env_set "$env_file" PANDORA_SYSTEMD_HARDENING "$v"
  fi
  PANDORA_HARDENING="$v"
  [ "$v" = 1 ] || say "  ! systemd 加固已按 PANDORA_SYSTEMD_HARDENING=0 关闭（记在 deploy.env）：PostgreSQL 与 Redis 没有挂载、进程、网络隔离（RUNBOOK）"
}

# PANDORA_SKIP_NGINX：这台的 80/443 归不归面板的 nginx。1 = 归别的反向代理，不装 nginx 包、不碰 nginx 配置与证书、
# 防火墙不放行 80/443；0 = install.sh 装并配置 nginx；空 = 没定（按 0 装）。同 PANDORA_SYSTEMD_HARDENING：环境变量优先
# 并记进 deploy.env，没设就读 deploy.env（逐键读，不 source）；别的值拒绝。读与校验在 [1/8] 之前（装不装 nginx 包要看它，
# 值不对时什么都还没改）；记进 deploy.env 在 [5/8] 与 PANDORA_SYSTEMD_HARDENING 一起（pandora_record_skip_nginx_switch：
# 首装时 deploy.env 那时才有，升级时停服之前不动配置）
pandora_load_skip_nginx_switch() {
  local v="${PANDORA_SKIP_NGINX:-}" from="环境变量"
  PANDORA_SKIP_NGINX_FROM_ENV=1
  if [ -z "$v" ]; then
    PANDORA_SKIP_NGINX_FROM_ENV=0
    from="$DEPLOY_ENV"
    v="$(pandora_env_value "$DEPLOY_ENV" PANDORA_SKIP_NGINX)"
  fi
  case "$v" in
    ''|0|1) ;;
    *) die "PANDORA_SKIP_NGINX 只认 1（80/443 归别的反向代理，不装不碰 nginx）或 0（install.sh 装并配置 nginx）：$v（来自$from）。什么都还没改" ;;
  esac
  PANDORA_SKIP_NGINX="$v"
}

pandora_record_skip_nginx_switch() {
  [ "${PANDORA_SKIP_NGINX_FROM_ENV:-0}" = 1 ] && [ -f "$DEPLOY_ENV" ] || return 0
  [ "$(pandora_env_value "$DEPLOY_ENV" PANDORA_SKIP_NGINX)" != "$PANDORA_SKIP_NGINX" ] || return 0
  pandora_env_set "$DEPLOY_ENV" PANDORA_SKIP_NGINX "$PANDORA_SKIP_NGINX"
  say "  PANDORA_SKIP_NGINX=$PANDORA_SKIP_NGINX 已记进 deploy.env，以后的 install 不用再带"
}

pandora_db_has_schema() {
  local out port="$1"
  out="$(pandora_pg_peer -p "$port" -d postgres -Atc "SELECT 1 FROM pg_catalog.pg_database WHERE datname = 'pandora'" 2>/dev/null)" || return 1
  [ "$out" = 1 ] || return 1
  out="$(pandora_pg_peer -p "$port" -d pandora -Atc \
    "SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'goose_db_version' LIMIT 1" 2>/dev/null)" || return 1
  [ "$out" = 1 ]
}

# 升级前备份（合并待拍板第 53–55 项）：整库，和定时的核心备份同一套——pg_dump（zstd）→ age 加密 → 解开让 pg_restore --list
# 读一遍 → 校验文件 → 用新版本的 pandora backup seal-local 写封条，放备份目录的 pre-upgrade/（root 0700，只在本机、不传异地），
# 不再有明文 .dump 落盘。新的一份核过之后才清旧的：留最新 2 份，超过 7 天的也删；以前留下的明文 pre-upgrade-*.dump 一并删掉。
# 恢复：restore-postgres.sh --archive <这份>（与定时的核心备份一样，verify-backup.sh 凭封条认它）。库里还没有迁移表就跳过。
pandora_pre_upgrade_dump() {
  local port="$1" dir f ts n=0 old cutoff stamp fail="升级前备份失败，什么都还没改（服务已停）"
  PANDORA_PRE_UPGRADE_DUMP=""
  pandora_db_has_schema "$port" || return 0
  pandora_ensure_backup_key
  dir="$BACKUP_DIR/pre-upgrade"
  install -d -m 0750 "$BACKUP_DIR"
  pandora_own root:pandora "$BACKUP_DIR"
  install -d -m 0700 "$dir"
  pandora_own root:root "$dir"
  # 名字精确到秒：同一秒里已有一份（连着升级两次）就等到下一秒，不覆盖它
  ts="$(date -u +%Y%m%dT%H%M%SZ)"
  f="$dir/pandora-postgres-$ts.dump.age"
  while [ -e "$f" ]; do
    sleep 0.2
    ts="$(date -u +%Y%m%dT%H%M%SZ)"
    f="$dir/pandora-postgres-$ts.dump.age"
  done
  # 重定向放在 umask 077 的子 shell 里面：文件一出生就是 0600
  if ! ( set -o pipefail; umask 077; cd / && runuser -u postgres -- pg_dump -Fc --compress=zstd -p "$port" -d pandora \
      | age --encrypt --recipient "$BACKUP_AGE_RECIPIENT" >"$f" ); then
    rm -f -- "$f"
    die "$fail"
  fi
  # pg_restore --list 读完目录就退出：把剩下的流读完，免得 age 被 SIGPIPE 打断当成失败
  if ! ( set -o pipefail; age --decrypt --identity "$BACKUP_AGE_KEY" "$f" \
      | { pg_restore --list >/dev/null 2>&1; rc=$?; cat >/dev/null; exit "$rc"; } ); then
    rm -f -- "$f"
    die "$fail（解开后 pg_restore 读不了）"
  fi
  ( umask 077; cd "$dir" && sha256sum -- "$(basename "$f")" >"$f.sha256" ) || { rm -f -- "$f" "$f.sha256"; die "$fail"; }
  if ! "$RELEASE_ROOT/bin/pandora" backup seal-local "$f" "$f.sha256" "$BACKUP_AGE_KEY" "$BACKUP_AGE_RECIPIENT" >/dev/null; then
    rm -f -- "$f" "$f.sha256" "$f.seal"
    die "$fail（写封条失败）"
  fi
  cutoff="$(date -u -d '-7 days' +%Y%m%dT%H%M%SZ)"
  while IFS= read -r -d '' old; do
    n=$((n + 1))
    stamp="${old##*/pandora-postgres-}"
    stamp="${stamp%.dump.age}"
    if [ "$old" != "$f" ] && { [ "$n" -gt 2 ] || [[ "$stamp" < "$cutoff" ]]; }; then
      rm -f -- "$old" "$old.sha256" "$old.seal"
    fi
  done < <(find "$dir" -maxdepth 1 -type f -name 'pandora-postgres-*.dump.age' -print0 | sort -z -r)
  find "$BACKUP_DIR" -maxdepth 1 -type f -name 'pre-upgrade-*.dump' -delete
  PANDORA_PRE_UPGRADE_DUMP="$f"
}

#---- 5. Redis
PANDORA_REDIS_BLOCK_BEGIN='# >>> pandora（install.sh 维护；手改会被下次安装覆盖）'
PANDORA_REDIS_BLOCK_END='# <<< pandora'

pandora_redis_version() {
  local out major minor
  out="$(redis-server --version 2>/dev/null | head -1)" || return 1
  case "$out" in Redis*) ;; *) return 1 ;; esac
  major="$(sed -n 's/.* v=\([0-9][0-9]*\)\.\([0-9][0-9]*\).*/\1/p' <<<"$out")"
  minor="$(sed -n 's/.* v=\([0-9][0-9]*\)\.\([0-9][0-9]*\).*/\2/p' <<<"$out")"
  [ -n "$major" ] && [ -n "$minor" ] || return 1
  printf '%s %s\n' "$major" "$minor"
}

pandora_check_redis_version() {
  local major minor
  read -r major minor <<<"$(pandora_redis_version || true)"
  if [ -z "$major" ]; then
    die "认不出 redis-server 的版本。Pandora 要 Redis 6.0 及以上，什么都还没改"
  fi
  if [ "$major" -lt 6 ]; then
    die "redis-server 是 Redis $major.$minor，太老：Pandora 要 Redis 6.0 及以上，什么都还没改"
  fi
  say "  redis-server：Redis $major.$minor"
}

pandora_redis_bind_addrs() {
  local major minor
  read -r major minor <<<"$(pandora_redis_version || true)"
  if [ -n "$major" ] && { [ "$major" -gt 6 ] || { [ "$major" -eq 6 ] && [ "${minor:-0}" -ge 2 ]; }; }; then
    echo '127.0.0.1 -::1'
    return 0
  fi
  if [ -r "$IF_INET6" ] && awk '$1 == "00000000000000000000000000000001" && $6 == "lo" { f = 1 } END { exit !f }' "$IF_INET6"; then
    echo '127.0.0.1 ::1'
  else
    echo '127.0.0.1'
  fi
}

pandora_redis_block() {
  printf '%s\n' "$PANDORA_REDIS_BLOCK_BEGIN" \
    "bind $1" \
    'protected-mode yes' \
    'port 6379' \
    'rename-command FLUSHALL ""' \
    'rename-command FLUSHDB ""' \
    'save ""' \
    'appendonly yes' \
    'appendfsync everysec' \
    'maxmemory 256mb' \
    'maxmemory-policy noeviction' \
    "$PANDORA_REDIS_BLOCK_END"
}

pandora_set_redis_block() {
  local conf="$1" tmp
  tmp="$(mktemp "$conf.XXXXXX")"
  PANDORA_RK_END="$PANDORA_REDIS_BLOCK_END" PANDORA_RK_BLOCK="$(pandora_redis_block "$2")" awk '
    index($0, "# >>> pandora") == 1 { skip = 1; next }
    skip && $0 == ENVIRON["PANDORA_RK_END"] { skip = 0; next }
    skip { next }
    { lines[++n] = $0 }
    END {
      while (n > 0 && lines[n] == "") n--
      for (i = 1; i <= n; i++) print lines[i]
      print ""
      print ENVIRON["PANDORA_RK_BLOCK"]
    }
  ' "$conf" >"$tmp" || { rm -f -- "$tmp"; die "改 $conf 的 pandora 配置块失败"; }
  if cmp -s "$tmp" "$conf"; then rm -f -- "$tmp"; return 1; fi
  cat "$tmp" >"$conf" || { rm -f -- "$tmp"; die "写回 $conf 失败"; }
  rm -f -- "$tmp"
  return 0
}

pandora_set_redis_password() {
  local conf="$1" tmp
  printf 'requirepass %s\n' "$2" | grep -qxF -f - "$conf" && return 1
  tmp="$(mktemp "$conf.XXXXXX")"
  PANDORA_RK_PASS="$2" awk '
    /^requirepass[[:space:]]/ { if (!done) print "requirepass " ENVIRON["PANDORA_RK_PASS"]; done = 1; next }
    { print }
    END { if (!done) { print ""; print "requirepass " ENVIRON["PANDORA_RK_PASS"] } }
  ' "$conf" >"$tmp" || { rm -f -- "$tmp"; die "改 $conf 的 requirepass 失败"; }
  cat "$tmp" >"$conf" || { rm -f -- "$tmp"; die "写回 $conf 失败"; }
  rm -f -- "$tmp"
  return 0
}

pandora_redis_hardening_dropin() {
  cat <<'UNIT'
NoNewPrivileges=yes
CapabilityBoundingSet=
AmbientCapabilities=
PrivateTmp=yes
PrivateDevices=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=-/var/lib/redis -/var/log/redis -/run/redis
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
ProtectProc=invisible
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
IPAddressDeny=any
IPAddressAllow=localhost
SystemCallArchitectures=native
SystemCallErrorNumber=EPERM
SystemCallFilter=
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources
UNIT
}

pandora_redis_dropin() {
  printf '%s\n' '# pandora（install.sh 生成）：资源约束一直在，隔离随 PANDORA_SYSTEMD_HARDENING' '[Service]' \
    'MemoryMax=384M' 'MemorySwapMax=0'
  [ "${PANDORA_HARDENING:-1}" != 1 ] || pandora_redis_hardening_dropin
}

pandora_redis_restart_ok() { systemctl restart "$REDIS_UNIT.service" 2>/dev/null && sleep 1 && systemctl is-active --quiet "$REDIS_UNIT.service"; }

pandora_redis_after_revert() {
  systemctl daemon-reload
  systemctl reset-failed "$REDIS_UNIT.service" 2>/dev/null || true
  if pandora_redis_restart_ok; then
    say "  ! $REDIS_UNIT 改了$2之后起不来；这一步已还原，核实 $REDIS_UNIT 照原样在跑。$3" >&2
    return 1
  fi
  die "$REDIS_UNIT 改了$2之后起不来；这一步已还原，但 $REDIS_UNIT 仍没起来（journalctl -u $REDIS_UNIT.service -n 50）。$3"
}

pandora_redis_conf_step() {
  local conf="$2" what="$3" snap hint
  shift 3
  snap="$(mktemp "$conf.pandora.XXXXXX")"
  cat "$conf" >"$snap" || { rm -f -- "$snap"; die "存 $conf 的副本失败"; }
  if ! "$@"; then rm -f -- "$snap"; return 0; fi
  if pandora_redis_restart_ok; then rm -f -- "$snap"; return 0; fi
  hint="$(pandora_unit_failure_hint "$REDIS_UNIT.service")"
  cat "$snap" >"$conf" || die "$REDIS_UNIT 改了$what之后起不来，写回 $conf 也失败（副本在 $snap）"
  rm -f -- "$snap"
  pandora_redis_after_revert "$REDIS_UNIT" "$what（$conf）" "$hint"
}

# 口令只经 REDISCLI_AUTH 给这一个 redis-cli；INFO 的行尾带 \r，去掉。
pandora_redis_cli() {
  local pass="$1" port="$2"
  shift 2
  REDISCLI_AUTH="$pass" redis-cli -h 127.0.0.1 -p "$port" "$@" 2>/dev/null | tr -d '\r'
}

# 原来没开 AOF 的 Redis 改成 appendonly yes 再重启，启动时只读（空的）AOF、不读 RDB，原有数据就没了。
# 配置文件里 AOF 已开（再装、升级）就什么都不做；否则问在跑的 Redis：没开 AOF 又有数据时，先在线
# CONFIG SET appendonly yes，等它把数据重写进 AOF（重写结束且成功）再交给下一步改配置重启。
# 返回 1：没能确认数据已进 AOF，调用方不要带 appendonly yes 重启。
pandora_redis_enable_aof_live() {
  local conf="$1" pass="$2" port out info i
  [ "$(awk '$1 == "appendonly" { v = $2 } END { print v }' "$conf")" = yes ] && return 0
  port="$(awk '$1 == "port" { p = $2 } END { print p }' "$conf")"
  port="${port:-6379}"
  if ! out="$(pandora_redis_cli "$pass" "$port" config get appendonly)" || [ "$(sed -n 1p <<<"$out")" != appendonly ]; then
    say "  ! 连不上 Redis，核不了它开没开 AOF；为免改成 AOF 重启后丢数据，没有加 pandora 配置块" >&2
    return 1
  fi
  [ "$(sed -n 2p <<<"$out")" = yes ] && return 0
  if ! info="$(pandora_redis_cli "$pass" "$port" info keyspace)"; then
    say "  ! 读不到 Redis 里有没有数据；为免改成 AOF 重启后丢数据，没有加 pandora 配置块" >&2
    return 1
  fi
  grep -q '^db[0-9]*:keys=[1-9]' <<<"$info" || return 0
  say "  Redis 里已有数据、原来没开 AOF：先在线打开 AOF，等数据写进去再重启"
  if [ "$(pandora_redis_cli "$pass" "$port" config set appendonly yes)" != OK ]; then
    say "  ! Redis 在线打开 AOF 失败；没有加 pandora 配置块，也没有重启 Redis" >&2
    return 1
  fi
  for ((i = 0; i < 600; i++)); do
    info="$(pandora_redis_cli "$pass" "$port" info persistence)" || info=""
    if grep -qx 'aof_enabled:1' <<<"$info" && grep -qx 'aof_rewrite_in_progress:0' <<<"$info" \
      && grep -qx 'aof_rewrite_scheduled:0' <<<"$info"; then
      grep -qx 'aof_last_bgrewrite_status:ok' <<<"$info" && return 0
      say "  ! Redis 把数据重写进 AOF 失败（见 journalctl -u $REDIS_UNIT -n 50）；没有加 pandora 配置块，也没有重启 Redis" >&2
      return 1
    fi
    sleep 1
  done
  say "  ! Redis 10 分钟内没把数据重写进 AOF；没有加 pandora 配置块，也没有重启 Redis。等它写完后重跑安装器" >&2
  return 1
}

# 依次改 requirepass、pandora 配置块、drop-in；每改一样就重启 redis-server 核一次，起不来就还原这一样并返回 1。
# 加配置块（含 appendonly yes）之前先确认原有数据已进 AOF（pandora_redis_enable_aof_live）。
pandora_harden_redis() {
  local conf="$1" pass="$2" unit="$REDIS_UNIT" file had=0 prev="" what hint bind
  bind="$(pandora_redis_bind_addrs)"
  if [ -f "$conf" ]; then
    pandora_redis_conf_step "$unit" "$conf" 口令 pandora_set_redis_password "$conf" "$pass" || return 1
    pandora_redis_enable_aof_live "$conf" "$pass" || return 1
    pandora_redis_conf_step "$unit" "$conf" "pandora 配置块" pandora_set_redis_block "$conf" "$bind" || return 1
  fi
  file="$(pandora_dropin_file "$unit.service")"
  if [ -f "$file" ]; then had=1; prev="$(cat "$file")"; fi
  pandora_apply_dropin "$unit.service" "$(pandora_redis_dropin)" || return 0
  what="drop-in $file"
  systemctl daemon-reload
  pandora_redis_restart_ok && return 0
  hint="$(pandora_unit_failure_hint "$unit.service")"
  pandora_restore_dropin "$unit.service" "$had" "$prev"
  pandora_redis_after_revert "$unit" "$what" "$hint"
}

pandora_redis_ping() {
  REDISCLI_AUTH="$1" redis-cli -h 127.0.0.1 -p 6379 ping 2>/dev/null | grep -q PONG
}

#---- 6. 发布物安装
pandora_install_host_files() {
  local root="$1" name
  for name in "${HOST_SCRIPTS[@]}"; do
    [ -f "$root/deploy/$name" ] || die "发布目录缺少 deploy/$name"
    install -m 0755 "$root/deploy/$name" "$INSTALL_DIR/deploy/$name"
  done
  for name in "${HOST_DATA[@]}"; do
    [ -f "$root/deploy/$name" ] || die "发布目录缺少 deploy/$name"
    install -m 0644 "$root/deploy/$name" "$INSTALL_DIR/deploy/$name"
  done
  if [ -f "$root/deploy/logrotate-pandora" ]; then
    [ -d "$LOGROTATE_DIR" ] || install -d -m 0755 "$LOGROTATE_DIR"
    install -m 0644 "$root/deploy/logrotate-pandora" "$LOGROTATE_DIR/pandora"
  fi
  pandora_own root:root "$INSTALL_DIR/deploy"/*
}

# install.sh 自己启动 serve，轮中只把候选包放进 pending-dist，不能先公开再换回。
pandora_stage_node_candidate() {
  local rd="$SB/var/lib/pandora-node-round" candidate="$1"
  [ -s "$rd/dist/pdnd-manifest.json" ] || die '节点轮次锁定包缺失，拒绝换包'
  : >"$rd/dist-invalid"
  rm -rf -- "$rd/pending-dist.new"
  if diff -rq "$rd/dist" "$candidate" >/dev/null; then
    rm -rf -- "$rd/pending-dist"
  else
    [ "$?" = 1 ] || die '无法核对节点轮次锁定包'
    cp -a "$candidate" "$rd/pending-dist.new"
    rm -rf -- "$rd/pending-dist"
    mv -- "$rd/pending-dist.new" "$rd/pending-dist"
  fi
}

pandora_install_program() {
  local root="$1" mode="$2" bin="$INSTALL_DIR/bin/pandora"
  [ -f "$root/bin/pandora" ] || die "发布目录缺少 bin/pandora"
  install -m 0755 "$root/bin/pandora" "$bin.new"
  if [ "$mode" = upgrade ] && [ -f "$bin" ]; then cp -p "$bin" "$bin.prev"; fi
  mv -f -- "$bin.new" "$bin"
  pandora_own root:root "$bin"
  local dist="$root/pdnd-dist" rd="$SB/var/lib/pandora-node-round"
  if [ -f "$rd/round.env" ]; then
    pandora_stage_node_candidate "$dist"
    dist="$rd/dist"
  fi
  install -d -m 0755 "$INSTALL_DIR/pdnd-dist"
  # 清单与签名先删：换成不带签名的包时不能留着上一版的 .sig（面板会显示可升级，节点全回 signature_invalid）
  rm -f -- "$INSTALL_DIR/pdnd-dist/pdnd-manifest.json" "$INSTALL_DIR/pdnd-dist/pdnd-manifest.json.sig"
  # 面板只把这些文件发给节点下载，从不在本机执行：一律 root 0644；目录收紧到 root 0755（别人改不了节点升级包）。
  # 旧安装或手工操作留下的宽权限一并收回
  for f in "$dist"/*; do
    [ -e "$f" ] || continue
    install -m 0644 "$f" "$INSTALL_DIR/pdnd-dist/"
  done
  chmod 0755 "$INSTALL_DIR/pdnd-dist"
  find "$INSTALL_DIR/pdnd-dist" -mindepth 1 -maxdepth 1 -type f -exec chmod 0644 {} +
  # ip2region 只随发布包换：包里是 build-release.sh 钉住提交与摘要的那一版，与程序里的读取库配套
  for f in ip2region_v4.xdb ip2region_v6.xdb; do
    [ -f "$root/geoip/$f" ] || die "发布目录缺少 geoip/$f"
    install -m 0644 "$root/geoip/$f" "$INSTALL_DIR/geoip/$f"
  done
  [ -f "$root/deploy/release-artifact.env" ] || die "发布目录缺少 deploy/release-artifact.env"
  install -m 0644 "$root/deploy/release-artifact.env" "$INSTALL_DIR/release.env"
  pandora_own root:root "$INSTALL_DIR/pdnd-dist" "$INSTALL_DIR"/pdnd-dist/* "$INSTALL_DIR/geoip" "$INSTALL_DIR/release.env"
  if [ "$dist" = "$rd/dist" ]; then
    diff -rq "$dist" "$INSTALL_DIR/pdnd-dist" || die '在用包与节点轮次锁定包不符'
    rm -f -- "$rd/dist-invalid"
  fi
}

pandora_install_units() {
  local root="$1" u
  for u in "${UNITS[@]}"; do
    [ -f "$root/deploy/systemd/$u" ] || die "发布目录缺少 deploy/systemd/$u"
    install -m 0644 "$root/deploy/systemd/$u" "$SYSTEMD_DIR/$u"
  done
  systemctl daemon-reload
}

pandora_release_version() {
  pandora_env_value "$1" PANDORA_RELEASE_VERSION
}

#---- 7. 调 pandora 与数据库角色
# 跑 pandora 子命令：先清空继承来的环境（安装时 sudo 带进来的变量不进应用），只给固定的 PATH、HOME、LANG 与 secrets.env
# 的键；第一个参数 yes 时另给迁移 DSN（只有 migrate 需要 pandora_owner）与运维的确认 PANDORA_MIGRATIONS_VERIFIED
# （RUNBOOK 第 23 章）。秘密只在环境里，不进参数表。pandora_cli 以 pandora 用户跑装好的程序；pandora_cli_as 指定用户
# （- 为 root）与程序
pandora_cli() {
  local mig="$1"
  shift
  pandora_cli_as "$PANDORA_USER" "$INSTALL_DIR/bin/pandora" "$mig" "$@"
}
pandora_cli_as() {
  local who="$1" bin="$2" mig="$3"
  shift 3
  (
    local name kv verified="${PANDORA_MIGRATIONS_VERIFIED:-}" path=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
    # 桩测试的假命令在 PATH 前面
    [ -z "$SB" ] || path="$PATH"
    while IFS= read -r name; do unset "$name" 2>/dev/null || true; done < <(compgen -e)
    while read -r _ _ name; do unset -f "$name" 2>/dev/null || true; done < <(declare -Fx)
    export PATH="$path" HOME=/nonexistent LANG=C.UTF-8
    pandora_export_env_file "$SECRETS_FILE"
    if [ "$mig" = yes ]; then
      kv="$(pandora_env_value "$DEPLOY_ENV" PANDORA_DATABASE_MIGRATION_URL)"
      export PANDORA_DATABASE_MIGRATION_URL="$kv"
      [ -z "$verified" ] || export PANDORA_MIGRATIONS_VERIFIED="$verified"
    fi
    cd /
    if [ "$who" = - ]; then exec "$bin" --config "$CONFIG_FILE" "$@"; fi
    exec runuser -u "$who" -- "$bin" --config "$CONFIG_FILE" "$@"
  )
}

# 失败码要在命令那一行取：写成 if …; fi; rc=$? 时 $? 是 if 语句自己的 0，失败会被当成成功
pandora_migrate() {
  local log rc=0
  log="$(mktemp)"
  pandora_cli yes migrate up >"$log" 2>&1 || rc=$?
  if [ "$rc" -eq 0 ]; then
    sed 's/^/    /' "$log"
  else
    sed 's/^/    /' "$log" >&2
  fi
  rm -f -- "$log"
  return "$rc"
}

pandora_bootstrap_db() {
  local stage="$1" log rc=0
  log="$(mktemp)"
  PANDORA_ETC_DIR="$ETC_DIR" bash "$INSTALL_DIR/deploy/bootstrap.sh" "$stage" >"$log" 2>&1 || rc=$?
  if [ "$rc" -eq 0 ]; then
    sed 's/^/    /' "$log"
  else
    sed 's/^/    /' "$log" >&2
  fi
  rm -f -- "$log"
  return "$rc"
}

#---- 8. 服务、健康、防火墙
pandora_stop_services() {
  systemctl stop "${SERVICES[@]}" 2>/dev/null || true
}

pandora_start_services() {
  systemctl enable "${SERVICES[@]}" || die "systemctl enable 失败"
  if ! systemctl restart "${SERVICES[@]}"; then
    die "启动 pandora 服务失败：journalctl -u pandora-serve -n 50 --no-pager"
  fi
}

# 两个 readyz（用户端 9000、后台 9001）都 200 且 worker 在跑才算健康；最多约一分钟。
pandora_services_healthy() {
  local _ code
  for _ in $(seq 1 30); do
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 http://127.0.0.1:9000/readyz 2>/dev/null)"
    [ "$code" = 200 ] || { sleep 2; continue; }
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 http://127.0.0.1:9001/readyz 2>/dev/null)"
    [ "$code" = 200 ] || { sleep 2; continue; }
    systemctl is-active --quiet pandora-worker && return 0
    sleep 2
  done
  return 1
}

# pandora_config_listen_ports 从 config.yaml 列出 serve 的监听端口（每行一个）：http.public / http.admin / grpc.node 的
# addr 与 grpc.node.channel_addr（没写按缺省 9444，写成 "" 不开）。按缩进认层级，只读 install.sh 生成的这种简单 YAML。
pandora_config_listen_ports() {
  awk '
    function port(v) { gsub(/^[ \t"'\'']+|[ \t"'\'']+$/, "", v); sub(/.*:/, "", v); return v }
    /^[[:space:]]*(#|$)/ { next }
    {
      match($0, /^ */); ind = RLENGTH
      line = $0; sub(/^ +/, "", line)
      key = line; sub(/:.*/, "", key)
      val = ""
      if (index(line, ":")) { val = line; sub(/^[^:]*:[ \t]*/, "", val); sub(/[ \t]+#.*$/, "", val) }
      while (n > 0 && ind <= lvl[n]) n--
      n++; lvl[n] = ind; name[n] = key
      path = name[1]; for (i = 2; i <= n; i++) path = path "." name[i]
      if (path == "grpc.node.channel_addr") seen_ch = 1
      if (path ~ /^(http\.(public|admin)|grpc\.node)\.addr$/ || path == "grpc.node.channel_addr") {
        p = port(val); if (p ~ /^[0-9]+$/ && p + 0 >= 1 && p + 0 <= 65535) print p + 0
      }
      if (path == "grpc.node.addr") seen_grpc = 1
    }
    END { if (!seen_grpc) print 9443; if (!seen_ch) print 9444 }
  ' "$CONFIG_FILE"
}

# 把 serve 的监听端口写进 net.ipv4.ip_local_reserved_ports（/etc/sysctl.d/90-pandora-panel.conf，并入机器上已保留的），
# 出站连接的源端口就不会占到它们：12-11 生产 serve 重启时 :9444 被一条出站连接占着，bind 报 address already in use、
# 连崩 12 次；端口范围的下限放到哪里都挡不全（如生产的 gRPC 端口 17443），保留端口才挡得住。只在 install.sh 里做，
# upgrade.sh 不动系统配置；改了监听端口要重跑 install.sh。写不进或应用不了只告警，不让安装失败。
pandora_reserve_listen_ports() {
  local ports cur merged dropin="$SYSCTL_DIR/90-pandora-panel.conf"
  if ! command -v sysctl >/dev/null 2>&1; then
    say "  ! 找不到 sysctl：没把监听端口加进保留端口，服务重启时端口可能被出站连接占住"
    return 0
  fi
  ports="$(pandora_config_listen_ports)" || ports=''
  [ -n "$ports" ] || return 0
  # 读不到已保留的（内核没有这个键、容器里）就不写：当成空的写下去，会在应用或下次开机时盖掉别人保留的端口
  if ! cur="$(sysctl -n net.ipv4.ip_local_reserved_ports 2>/dev/null)"; then
    say "  ! 读不到 net.ipv4.ip_local_reserved_ports：没把监听端口加进保留端口"
    return 0
  fi
  merged="$(printf '%s\n%s\n' "$cur" "$ports" | tr ',' '\n' | tr -d ' \t' | grep -E '^[0-9]+(-[0-9]+)?$' \
    | sort -t- -k1,1n -k2,2n -u | paste -sd, -)"
  if ! { mkdir -p "$SYSCTL_DIR" &&
    printf '%s\n' '# 由 pandora 安装器生成：serve 的监听端口不分给出站连接（并入了生成时机器上已保留的端口）' \
      "net.ipv4.ip_local_reserved_ports = $merged" >"$dropin.new" &&
    chmod 0644 "$dropin.new" && mv -f -- "$dropin.new" "$dropin"; } 2>/dev/null; then
    rm -f -- "$dropin.new" 2>/dev/null || true
    say "  ! 写不进 ${dropin#"$SB"}：没把监听端口加进保留端口"
    return 0
  fi
  if sysctl -e -p "$dropin" >/dev/null 2>&1; then
    say "  监听端口已保留：$merged"
  else
    say "  ! 保留端口已写入 ${dropin#"$SB"}，但没能立即生效（重启后生效）"
  fi
}

# 放行节点 gRPC 9443 与备用通道 9444，面板的 nginx 接 80/443 时连同它们；PANDORA_SKIP_NGINX=1 时 80/443 归别的反向代理，
# 防火墙上它们的规则归那边管，不动
pandora_open_firewall() {
  local ports=(9443 9444) p
  [ "${PANDORA_SKIP_NGINX:-}" = 1 ] || ports=(80 443 9443 9444)
  if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q '^Status: active'; then
    for p in "${ports[@]}"; do ufw allow "$p/tcp" >/dev/null 2>&1 || true; done
    return 0
  fi
  if command -v firewall-cmd >/dev/null 2>&1 && [ "$(firewall-cmd --state 2>/dev/null)" = running ]; then
    for p in "${ports[@]}"; do firewall-cmd --permanent --add-port="$p/tcp" >/dev/null 2>&1 || true; done
    firewall-cmd --reload >/dev/null 2>&1 || true
    return 0
  fi
  if [ "${PANDORA_SKIP_NGINX:-}" = 1 ]; then
    say "  没检测到 ufw / firewalld：云厂商安全组要放行 9443、9444/tcp（80、443 归接管它们的反向代理，按那边的需要放行）"
  else
    say "  没检测到 ufw / firewalld：云厂商安全组要放行 80、443、9443、9444/tcp"
  fi
}

#---- 9. 管理员与收尾
# 没有可登录的管理员时建第一个：无人值守用 PANDORA_PRESET_ADMIN_EMAIL / _PW（install.sh 从标准输入读的一行），
# 交互终端现场问（不回显），都没有就留给收尾提示里的手工命令。口令只经管道给 --password-stdin，用完清空。
pandora_admin_bootstrap() {
  local email="" pw="" pw2="" attempt has_rc=0 create_rc out
  PANDORA_ADMIN_STATE=manual
  PANDORA_ADMIN_EMAIL=""
  pandora_cli no admin has-admin >/dev/null 2>&1 || has_rc=$?
  case "$has_rc" in
    0) PANDORA_ADMIN_STATE=existing; printf '    %s\n' "库里已有可登录的管理员，不再新建"; return 0 ;;
    3) ;;
    *) printf '    %s\n' "查不到现有管理员（pandora admin has-admin 退出码 $has_rc），管理员留给你手工建" >&2; return 0 ;;
  esac
  if [ -n "${PANDORA_PRESET_ADMIN_EMAIL:-}" ] && [ -n "${PANDORA_PRESET_ADMIN_PW:-}" ]; then
    create_rc=0
    out="$(printf '%s\n' "$PANDORA_PRESET_ADMIN_PW" | pandora_cli no admin create --email "$PANDORA_PRESET_ADMIN_EMAIL" --password-stdin 2>&1)" || create_rc=$?
    PANDORA_PRESET_ADMIN_PW=""
    printf '%s\n' "$out" | sed 's/^/    /'
    if [ "$create_rc" -eq 0 ]; then
      PANDORA_ADMIN_STATE=created
      PANDORA_ADMIN_EMAIL="$PANDORA_PRESET_ADMIN_EMAIL"
    fi
    return 0
  fi
  if [ "${PANDORA_ASSUME_YES:-}" = 1 ] || [ ! -t 0 ] || [ ! -t 1 ]; then
    printf '    %s\n' "未交互建管理员，收尾提示里给出手工命令"
    return 0
  fi
  printf '    %s\n' "现在创建第一个管理员（直接回车跳过，之后再手工建）。"
  for attempt in 1 2 3; do
    printf '    管理员邮箱：'
    IFS= read -r email || email=""
    email="${email//[[:space:]]/}"
    [ -n "$email" ] || { printf '    %s\n' "跳过，之后手工建"; return 0; }
    if [[ ! "$email" =~ ^[^@]+@[^@]+\.[^@]+$ ]]; then
      printf '    %s\n' "邮箱格式不对：$email" >&2
      continue
    fi
    printf '    密码（不回显）：'
    IFS= read -r -s pw || pw=""
    printf '\n    再输一次：'
    IFS= read -r -s pw2 || pw2=""
    printf '\n'
    if [ -z "$pw" ] || [ "$pw" != "$pw2" ]; then
      pw=""; pw2=""
      printf '    %s\n' "两次密码不一致或为空，重来" >&2
      continue
    fi
    pw2=""
    create_rc=0
    out="$(printf '%s\n' "$pw" | pandora_cli no admin create --email "$email" --password-stdin 2>&1)" || create_rc=$?
    pw=""
    printf '%s\n' "$out" | sed 's/^/    /'
    if [ "$create_rc" -eq 0 ]; then
      PANDORA_ADMIN_STATE=created
      PANDORA_ADMIN_EMAIL="$email"
      return 0
    fi
    printf '    %s\n' "没建成（原因见上），重来" >&2
  done
  printf '    %s\n' "三次都没建成，管理员留给你手工建" >&2
  return 0
}

pandora_setup_edge() {
  EDGE_STATE=failed
  if [ "${PANDORA_SKIP_NGINX:-}" = 1 ]; then
    # 外部反代配了调用命令才由 shop-tls.sh 给它出店铺站点（RUNBOOK「店铺自定义兑换域名」）
    if [ -n "$(pandora_env_value "$DEPLOY_ENV" PANDORA_SHOP_EDGE_NGINX)" ]; then
      install -d -m 0755 "$ETC_DIR/tls"
      systemctl enable --now pandora-shop-tls.timer || die "无法启用店铺证书定时器"
    else
      systemctl disable --now pandora-shop-tls.timer || die "无法停用店铺证书定时器"
    fi
    EDGE_STATE=skipped
    return 0
  fi
  if ! command -v nginx >/dev/null 2>&1; then
    EDGE_STATE=no-nginx
    return 0
  fi
  local rc=0
  bash "$INSTALL_DIR/deploy/edge-tls.sh" setup || rc=$?
  if [ "$rc" = 0 ] || [ "$rc" = 3 ]; then
    systemctl enable --now pandora-shop-tls.timer || die "无法启用店铺证书定时器"
  fi
  case "$rc" in
    0) EDGE_STATE=trusted ;;
    3) EDGE_STATE=selfsigned ;;
    *) EDGE_STATE=failed ;;
  esac
  return 0
}

pandora_print_summary() {
  local d="$INSTALL_DIR/deploy" admin_path base url todo=() item create_cmd show_url edge
  admin_path="$(pandora_env_value "$DEPLOY_ENV" PANDORA_ADMIN_PATH)"
  base="$(pandora_config_public_base_url)"
  base="${base%/}"
  url="$base/$admin_path/"
  show_url="sudo $d/admin-url.sh"
  edge="sudo $d/edge-tls.sh"
  create_cmd="read -rsp '密码：' p && echo && printf '%s\n' \"\$p\" | sudo systemd-run --pipe --quiet --uid=pandora -p EnvironmentFile=/etc/pandora/secrets.env /opt/pandora/bin/pandora admin create --email <你的邮箱> --password-stdin; unset p"

  case "${EDGE_STATE:-skipped}" in
    trusted|selfsigned) ;;
    no-nginx) todo+=("装 nginx 才能从公网打开面板：apt-get install -y nginx 后 $edge setup") ;;
    failed) todo+=("HTTPS 边缘没配好（原因见上，nginx 保持原配置）：修好后 $edge setup") ;;
    skipped) todo+=("按 PANDORA_SKIP_NGINX=1 没装、没碰 nginx：在接 80/443 的反向代理里把用户端转到 127.0.0.1:9000、后台（$admin_path 前缀）转到 127.0.0.1:9001，并补齐 RUNBOOK 第 21 章「80/443 交给外部反向代理」列的边缘职责") ;;
    *) todo+=("切到 HTTPS：$edge setup") ;;
  esac
  if [ "${EDGE_STATE:-}" = selfsigned ]; then
    todo+=("换上正规证书（现在是自签）：确认 80/tcp 从公网可达后 $edge issue")
  fi
  if [ "${PANDORA_ADMIN_STATE:-manual}" = manual ]; then
    todo+=("创建管理员（下面这条整行复制）：" "    $create_cmd")
  fi
  if [ "${BACKUP_TIMER:-}" != enabled ]; then
    todo+=("开每小时备份：sudo $d/backup-postgres.sh，再 systemctl enable --now pandora-backup.timer")
  fi
  todo+=("把备份解密私钥 $BACKUP_AGE_KEY_PATH 另存到别处：机器整体丢失时，没有它解不开任何备份")

  say ""
  if [ "${MODE:-install}" = install ]; then
    say "Pandora 安装完成"
    printf '%s\n' "  现在可以做什么："
    case "${EDGE_STATE:-}" in
      trusted|selfsigned)
        printf '    %s\n' "打开管理后台：$url" "  （这个地址就是后台入口，别外传）"
        ;;
      *)
        printf '    %s\n' "面板已在本机跑起来；HTTPS 边缘配好后从这里打开管理后台：" "  $url"
        ;;
    esac
    case "${PANDORA_ADMIN_STATE:-manual}" in
      created) printf '    %s\n' "用刚建的管理员 ${PANDORA_ADMIN_EMAIL:-} 登录" ;;
      existing) printf '    %s\n' "用库里已有的管理员登录" ;;
    esac
  else
    say "Pandora 升级完成"
    printf '%s\n' "  现在可以做什么："
    printf '    %s\n' "面板已升级（${OLD_VERSION:-?} → ${NEW_VERSION:-?}），服务已重启并通过健康检查" \
      "管理后台地址没变（重看：$show_url）"
    [ -z "${PANDORA_PRE_UPGRADE_DUMP:-}" ] || printf '    %s\n' "升级前的数据库备份（加密）：$PANDORA_PRE_UPGRADE_DUMP（留最新 2 份、7 天，自动清理；恢复见 RUNBOOK 第 9 章）"
  fi

  printf '\n%s\n' "  还差什么："
  [ "${#todo[@]}" -gt 0 ] || printf '    %s\n' "没有了"
  for item in ${todo[@]+"${todo[@]}"}; do
    case "$item" in
      "    "*) printf '    %s\n' "$item" ;;
      *) printf '    · %s\n' "$item" ;;
    esac
  done

  printf '\n%s\n' "  常用操作："
  printf '    %s\n' \
    "重看后台地址  $show_url" \
    "查看状态      systemctl status pandora-serve pandora-worker" \
    "查看日志      journalctl -u pandora-serve -n 100" \
    "              tail -f /var/log/pandora/serve.log" \
    "重启          systemctl restart pandora-serve pandora-worker" \
    "配置文件      /etc/pandora/config.yaml（秘密在 secrets.env）" \
    "立刻备份      sudo $d/backup-postgres.sh" \
    "HTTPS 证书    $edge status" \
    "升级          新发布包放到 root 独占目录后：sudo <发布目录>/deploy/install.sh"
}

#---- 10. install.sh 的安装记录（给 upgrade.sh 判断要不要改走 install.sh）
# 整套装完、服务健康之后，把这次发布包的 SHA256SUMS 原样存成 $INSTALL_DIR/install.sha256。upgrade.sh 拿新包里只有
# install.sh 才会装的文件（systemd 单元、nginx 模板与渲染器、PostgreSQL 调参、logrotate、geoip、安装器本身）与它比，
# 有一处不同或没有这份记录，就拒绝升级、提示改用 install.sh。没走到这一步（中途失败）就不写，下一次仍要 install.sh。
pandora_record_install() {
  local root="$1" tmp
  tmp="$(mktemp "$INSTALL_DIR/install.sha256.XXXXXX")" || die "写不了安装记录（$INSTALL_DIR）"
  install -m 0644 "$root/SHA256SUMS" "$tmp" && mv -f -- "$tmp" "$INSTALL_DIR/install.sha256" \
    || { rm -f -- "$tmp"; die "写不了安装记录 $INSTALL_DIR/install.sha256"; }
  pandora_own root:root "$INSTALL_DIR/install.sha256"
}

# 升级时停服之后、动任何主机文件之前先把记录原子地换成一行 incomplete（「安装中」）：这次中途失败，单元、nginx
# 可能已换了一半，留着旧记录 upgrade.sh 会当成「没变」照常升级或回滚。只删文件不够：P4 之前装的机器本来就没有记录，
# 旧格式快照按「没有」比，删了还是「没有」，会判成能 rollback。upgrade.sh 见到 incomplete 就拒绝升级、拒绝所有快照的
# rollback（upgrade.sh install 跑目标版本的 install.sh 之前也写同一行）。成功后由 pandora_record_install 重写
pandora_forget_install() {
  local tmp
  tmp="$(mktemp "$INSTALL_DIR/install.sha256.XXXXXX")" || die "写不了安装记录（$INSTALL_DIR）"
  { printf 'incomplete\n' >"$tmp" && chmod 0644 "$tmp" && mv -f -- "$tmp" "$INSTALL_DIR/install.sha256"; } \
    || { rm -f -- "$tmp"; die "作废不了旧的安装记录 $INSTALL_DIR/install.sha256"; }
}

#---- 11. 迁移对账（RUNBOOK 第 23 章）
# goose 只记版本号、不记内容：库里同一个号可能是别人的另一份迁移。真正的关卡在程序里（pandora migrate up / down 先按
# 账表对账，对不上什么都不执行）；这里在停服之前先问一次，拒绝时服务还在跑。

# 发布包里的 deploy/MIGRATE-MANIFEST 要与 bin/pandora 给出的迁移清单逐字相同（发布包与程序是同一份）。
# 发布目录只要求 root 独占（可能在 pandora 用户进不去的 /root 下），所以以 root 跑，环境清空
pandora_check_release_manifest() {
  local root="$1" w rc=0
  w="$(mktemp)"
  pandora_cli_as - "$root/bin/pandora" no migrate manifest >"$w" 2>/dev/null || rc=$?
  if [ "$rc" != 0 ] || [ ! -s "$w" ] || ! cmp -s "$w" "$root/deploy/MIGRATE-MANIFEST"; then
    rm -f -- "$w"
    printf '%s\n' "发布包里的 deploy/MIGRATE-MANIFEST 与 bin/pandora 给出的迁移清单（pandora migrate manifest）不一致，发布包不对" >&2
    return 1
  fi
  rm -f -- "$w"
}

# 这一版程序只读对账（pandora migrate verify）。结论只从 stdout 的最后一行 verify-result 读：程序非零退出后还会往 stderr
# 打一行错误，stderr 另收、原样转给运维。退出码 3、4 一律拒绝；别的非零退出码、或退 0 却没有结论，都算出错拒绝
# （这一版来自核过 MIGRATE-MANIFEST 的发布包，一定认识 verify）
pandora_verify_migrations() {
  local root="$1" out err rc=0 last
  err="$(mktemp)"
  out="$(pandora_cli_as - "$root/bin/pandora" yes migrate verify 2>"$err")" || rc=$?
  last="$(printf '%s\n' "$out" | tail -n 1)"
  if [ "$rc" = 0 ] && [ "$last" = 'verify-result: ok' ]; then
    printf '%s\n' "$out" | sed '$d; /^$/d; s/^/    /'
    rm -f -- "$err"
    return 0
  fi
  printf '%s\n' "$out" | sed '/^$/d; s/^/    /' >&2
  sed 's/^/    /' "$err" >&2
  rm -f -- "$err"
  case "$rc:$last" in
    '3:verify-result: needs-confirmation '*)
      printf '%s\n' "库里有没有账的已执行迁移（见上）：按 RUNBOOK 第 23 章「拒绝二」只读核对，确认是同一批后设 PANDORA_MIGRATIONS_VERIFIED=${last##* } 重跑" >&2 ;;
    3:* | 4:*)
      printf '%s\n' "库里已执行的迁移与这一版对不上（见上，退出码 $rc）：确认变量放不过。先查 goose_db_version、账表与对方的迁移原文，由维护者决定顺延还是收编，不要手工改 goose_db_version（RUNBOOK 第 23 章「拒绝一」）" >&2 ;;
    *) printf '%s\n' "这一版程序对账出错，没有结论（pandora migrate verify 退出码 $rc，见上）：确认变量放不过，先查清原因（RUNBOOK 第 23 章）" >&2 ;;
  esac
  return 1
}
