#!/usr/bin/env bash
set -euo pipefail

export PATH="$HOME/.local/go1.26.11/go/bin:$HOME/.local/pgsql18/bin:$HOME/go/bin:$PATH"
ROOT="${ROOT:-$(git -C "$(dirname "$0")" rev-parse --show-toplevel)}"
PANEL="$ROOT/panel"
PDND="$ROOT/pdnd"
LOGDIR="${LOGDIR:-$ROOT/.agy-e2e-logs}"
mkdir -p "$LOGDIR"

WORK=$(mktemp -d /tmp/pandora-agy-e2e-XXXXXX)
PANDORA_BIN="$WORK/pandora"
NODESIM_BIN="$WORK/nodesim"
MINIREDIS_BIN="$WORK/miniredisd"
SERVE_LOG="$LOGDIR/b4-e2e-serve.log"
WORKER_LOG="$LOGDIR/b4-e2e-worker.log"
REDIS_LOG="$WORK/miniredis.log"
PSQL_WRAP="$WORK/psql.sh"

E2E_DB="pandora_agy_e2e"
PG_BASE="postgres://postgres@127.0.0.1:55441/postgres?sslmode=disable"
DB_URL="postgres://postgres@127.0.0.1:55441/${E2E_DB}?sslmode=disable"

PIDS=()
cleanup() {
  for p in "${PIDS[@]:-}"; do
    kill "$p" 2>/dev/null || true
  done
  wait 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

cat > "$PSQL_WRAP" <<EOF
#!/usr/bin/env bash
exec "$HOME/.local/pgsql18/bin/psql" "$DB_URL" "\$@"
EOF
chmod +x "$PSQL_WRAP"

echo "[1/6] Recreating clean E2E DB: $E2E_DB"
psql "$PG_BASE" -X -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS ${E2E_DB} WITH (FORCE);"
psql "$PG_BASE" -X -v ON_ERROR_STOP=1 -c "CREATE DATABASE ${E2E_DB};"

echo "[2/6] Building pandora, nodesim, and miniredisd"
(cd "$PANEL" && go build -o "$PANDORA_BIN" ./cmd/pandora)
(cd "$PANEL" && go build -o "$MINIREDIS_BIN" ./tests/agy/miniredisd)
(cd "$PDND" && go build -o "$NODESIM_BIN" ./release/nodesim)

echo "[3/6] Starting miniredisd on 127.0.0.1:18379"
"$MINIREDIS_BIN" -addr 127.0.0.1:18379 > "$REDIS_LOG" 2>&1 &
PIDS+=($!)
for _ in $(seq 1 30); do
  if grep -q "listening on" "$REDIS_LOG" 2>/dev/null; then break; fi
  sleep 0.1
done

export PANDORA_ENV="development"
export PANDORA_PUBLIC_BASE_URL="http://127.0.0.1:18000"
export PANDORA_HTTP_PUBLIC_ADDR="127.0.0.1:18000"
export PANDORA_HTTP_ADMIN_ADDR="127.0.0.1:18001"
export PANDORA_GRPC_NODE_ADDR="127.0.0.1:18443"
export PANDORA_GRPC_NODE_PUBLIC_HOST="127.0.0.1"
export PANDORA_GRPC_NODE_PUBLIC_PORT="18443"
export PANDORA_GRPC_NODE_CHANNEL_ADDR="127.0.0.1:18444"
export PANDORA_GRPC_NODE_CHANNEL_PUBLIC_PORT="18444"
export PANDORA_DATABASE_URL="$DB_URL"
export PANDORA_DATABASE_MIGRATION_URL="$DB_URL"
export PANDORA_REDIS_URL="redis://127.0.0.1:18379/0"
export PANDORA_SECRETS_MASTER_KEY="AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
export PANDORA_AUTH_PUBLIC_JWT_SECRET="public-e2e-jwt-secret-must-be-32bytes-0001"
export PANDORA_AUTH_ADMIN_JWT_SECRET="admin-e2e-jwt-secret-must-be-32bytes-0002"
export PANDORA_BACKUP_DIR="$WORK/backups"
export PANDORA_RATELIMIT_AUTH_PER_MIN="200"
export PANDORA_RATELIMIT_IP_PER_MIN="1000"
export PANDORA_LOG_LEVEL="info"

export ADMIN_EMAIL="admin-e2e@example.test"
export ADMIN_PASS="AdminPass!E2e2026"

echo "[4/6] Running migrate up & admin create"
"$PANDORA_BIN" migrate up
printf '%s\n' "$ADMIN_PASS" | "$PANDORA_BIN" admin create --email "$ADMIN_EMAIL" --password-stdin

echo "[5/6] Starting pandora serve & worker on 127.0.0.1:18000/18001/18443"
"$PANDORA_BIN" serve > "$SERVE_LOG" 2>&1 &
PIDS+=($!)
"$PANDORA_BIN" worker > "$WORKER_LOG" 2>&1 &
PIDS+=($!)

for port in 18000 18001; do
  ok=0
  for _ in $(seq 1 60); do
    if curl -fsS "http://127.0.0.1:${port}/readyz" >/dev/null 2>&1; then
      ok=1
      break
    fi
    sleep 0.2
  done
  if [ "$ok" -ne 1 ]; then
    echo "[FATAL] port $port /readyz did not become ready" >&2
    tail -n 50 "$SERVE_LOG" >&2 || true
    exit 1
  fi
done

echo "[6/6] Running e2e.sh + node_smoke_e2e.sh"
export PUB="http://127.0.0.1:18000"
export ADM="http://127.0.0.1:18001"
export PSQL="$PSQL_WRAP"
export NODESIM="$NODESIM_BIN"
export SERVE_LOG="$SERVE_LOG"

E2E_DISPOSABLE=YES_DELETE_FIXTURES bash "$PANEL/tests/e2e.sh"
NODE_SMOKE_E2E_DISPOSABLE=YES_DELETE_FIXTURES \
  SMOKE_USERS=10 SMOKE_SERVERS=2 SMOKE_ROUNDS=2 SMOKE_SECONDS=6 SMOKE_PARALLEL=4 \
  bash "$PANEL/tests/node_smoke_e2e.sh"

echo "=== serve log 5xx check ==="
grep -E '"status":5[0-9]{2}' "$SERVE_LOG" || echo "0 5xx responses in serve log"
