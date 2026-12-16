#!/usr/bin/env bash
set -euo pipefail
[[ $$ == 1 && $(id -u) == 0 && $(ip -o link show | awk -F ': ' '{print $2}') == lo ]]
mount --make-rprivate /
mount -t tmpfs -o mode=700 tmpfs /mnt
umask 077
export BUILD=$1 PG_CONTAINER=$2 OPS=$PWD/.agents/skills/prod-ops
export NODE_ROUND_SANDBOX=/mnt NODE_ROUND_PROBE_DIR=/mnt/probes
export PANDORA_DEPLOY_PAUSE_ENV=/mnt/pauses PANDORA_PROD_UPGRADE_STATE=/mnt/plans
export PANDORA_PROD_UPGRADE_POLL=1 PANDORA_PROD_UPGRADE_WAIT=90 PANDORA_RELEASE_BJ_TIME=10:00
export PANDORA_ENV=development PANDORA_GRPC_NODE_PUBLIC_HOST=127.0.0.1
export PANDORA_HTTP_OPS_SOCKET=/mnt/ops.sock PANDORA_PDND_DIST_DIR=/mnt/opt/pandora/pdnd-dist
export PANDORA_DATABASE_URL='postgres://postgres@127.0.0.1:5432/pandora_upgrade_e2e?sslmode=disable'
export PANDORA_DATABASE_MIGRATION_URL=$PANDORA_DATABASE_URL PANDORA_REDIS_URL=redis://127.0.0.1:6379/0
export PANDORA_SECRETS_MASTER_KEY PANDORA_AUTH_PUBLIC_JWT_SECRET PANDORA_AUTH_ADMIN_JWT_SECRET
PANDORA_SECRETS_MASTER_KEY=$(openssl rand -base64 32)
PANDORA_AUTH_PUBLIC_JWT_SECRET=$(openssl rand -base64 32)
PANDORA_AUTH_ADMIN_JWT_SECRET=$(openssl rand -base64 32)
mkdir -p /mnt/{bin,probes,run,etc/pandora,opt/pandora/{bin,deploy},var/lib/pandora-upgrade/tool}
echo PANDORA_HEARTBEAT_URL=sandbox >/mnt/etc/pandora/deploy.env
echo AUTO_RELEASE=on >/mnt/pauses
echo PANDORA_RELEASE_VERSION=v1 >/mnt/opt/pandora/release.env
ln -s "$OPS/node-round.sh" /mnt/var/lib/pandora-upgrade/tool/node-round.sh
export PSQL=/mnt/opt/pandora/deploy/psql.sh
cat >"$PSQL" <<'EOF'
#!/bin/bash
set -eu
# 调度器按模拟分钟查这一批的任务。把时间界线换回实际时刻，否则上一轮也会算进来。
args=()
for arg in "$@"; do
  if [[ $arg =~ to_timestamp\(([0-9]+)\) ]]; then
    epoch=${BASH_REMATCH[1]}
    real=$(cat "/mnt/clock/$epoch")
    arg=${arg//to_timestamp($epoch)/to_timestamp($real)}
  fi
  args+=("$arg")
done
set -- "${args[@]}"
exec docker exec -e PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=20s' "$PG_CONTAINER" psql -U postgres -d pandora_upgrade_e2e "$@"
EOF
cat >/mnt/opt/pandora/bin/pandora <<'EOF'
#!/bin/bash
exec "$BUILD/pandora" "$@" --socket "$PANDORA_HTTP_OPS_SOCKET"
EOF
# 把 prod-upgrade 的远端命令指回隔离目录。没有生产凭据或对外网络。
cat >/mnt/bin/ssh <<'EOF'
#!/bin/bash
[[ $1 == prod ]] || exit 1
shift
cmd="$*"
cmd=${cmd//\/var\/lib\/pandora-upgrade/\/mnt\/var\/lib\/pandora-upgrade}
exec bash -c "${cmd//\/opt\/pandora/\/mnt\/opt\/pandora}"
EOF
ln -s /bin/true /mnt/bin/systemctl
chmod 700 "$PSQL" /mnt/opt/pandora/bin/pandora /mnt/bin/ssh
export PATH=/mnt/bin:$PATH
for _ in {1..60}; do
  if docker exec "$PG_CONTAINER" pg_isready -h 127.0.0.1 -U postgres -d pandora_upgrade_e2e >/dev/null; then break; fi
  sleep .25
done
[[ $("$PSQL" -XAtc 'SELECT current_database()') == pandora_upgrade_e2e ]]
"$BUILD/pandora" migrate up >/mnt/migrate.log
export ADMIN_EMAIL=upgrade@example.test
printf 'Test-%s!\n' "$(openssl rand -hex 16)" >/mnt/admin-pass
"$BUILD/pandora" admin create --email "$ADMIN_EMAIL" --password-stdin </mnt/admin-pass
"$BUILD/pandora" serve >/mnt/serve.log 2>&1 &
serve=$!
"$BUILD/pandora" worker >/mnt/worker.log 2>&1 &
worker=$!
for _ in {1..60}; do
  kill -0 "$serve" "$worker"
  if curl -fs 127.0.0.1:9000/readyz >/dev/null && curl -fs 127.0.0.1:9001/readyz >/dev/null; then break; fi
  sleep .25
done
if [[ ${3:-normal} == faults ]]; then
  python3 -Bu tests/node-upgrade/faults.py "$serve"
  kill -0 "$worker"
  exit 0
fi
UPGRADE_DRILL=${3:-normal} python3 -u tests/node-upgrade/check.py
kill -0 "$serve" "$worker"
