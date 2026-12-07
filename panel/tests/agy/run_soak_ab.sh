#!/usr/bin/env bash
# run_soak_ab.sh — 5 万用户规模本机混合流量长稳压测与 A/B 对照调度脚本（全部仅打 127.0.0.1，端口 21xxx，库 pandora_agy4*）。
#
# 子命令：
#   prepare   构建 base(1293572d5) 与 head 的 pandora/nodesim 及 miniredisd/soakload，并准备 5 万用户模板库 pandora_agy4_tmpl + fixture.json
#   round     克隆干净 pandora_agy4，启动指定版本 serve/worker/nodesim，按给定 duration 跑混合流量并采集按分钟指标与开头/中间/结尾 pprof
#
# 用法：
#   bash panel/tests/agy/run_soak_ab.sh prepare --state-dir /tmp/pandora-soak-state
#   bash panel/tests/agy/run_soak_ab.sh round --state-dir /tmp/pandora-soak-state --which base --name base-r1 --duration 10m --out-dir ./soak-logs/soak-base-r1
set -euo pipefail

export PATH="$HOME/.local/go1.26.11/go/bin:$HOME/.local/pgsql18/bin:$PATH"
export TZ=UTC

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
PANEL_DIR="$REPO_ROOT/panel"
PDND_DIR="$REPO_ROOT/pdnd"

BASE_REF="1293572d5"
PG_BASE_URL="postgres://postgres@127.0.0.1:55441/postgres?sslmode=disable"
TMPL_DB="pandora_agy4_tmpl"
RUN_DB="pandora_agy4"
TMPL_URL="postgres://postgres@127.0.0.1:55441/${TMPL_DB}?sslmode=disable"
RUN_URL="postgres://postgres@127.0.0.1:55441/${RUN_DB}?sslmode=disable"

PUB_PORT=21000
ADM_PORT=21001
REDIS_PORT=21379
GRPC_PORT=21443
CHAN_PORT=21444
SERVE_PPROF_PORT=21606
WORKER_PPROF_PORT=21607
SERVE_METRICS_PORT=21909
WORKER_METRICS_PORT=21910

ADMIN_EMAIL="admin-soak@example.test"
ADMIN_PASS="AdminPass!Soak2026"
USER_PASS="UserPass!Soak2026"
SUB_PREFIX="a1b2c3d4e5f6"

CMD="${1:-}"
shift || true

STATE_DIR="/tmp/pandora-soak-state"
WHICH="head"
ROUND_NAME="round"
DURATION="10m"
SAMPLE_INTERVAL="1m"
CPU_PROFILE_SEC="15"
OUT_DIR=""
SKIP_BUILD=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --state-dir) STATE_DIR="$2"; shift 2 ;;
    --which) WHICH="$2"; shift 2 ;;
    --name) ROUND_NAME="$2"; shift 2 ;;
    --duration) DURATION="$2"; shift 2 ;;
    --sample-interval) SAMPLE_INTERVAL="$2"; shift 2 ;;
    --cpu-profile-sec) CPU_PROFILE_SEC="$2"; shift 2 ;;
    --out-dir) OUT_DIR="$2"; shift 2 ;;
    --skip-build) SKIP_BUILD=1; shift ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

PIDS=()
TMP_DIRS=()
cleanup() {
  for p in "${PIDS[@]:-}"; do
    if [[ -n "$p" ]] && kill -0 "$p" 2>/dev/null; then
      kill -TERM "$p" 2>/dev/null || true
    fi
  done
  sleep 1
  for p in "${PIDS[@]:-}"; do
    if [[ -n "$p" ]] && kill -0 "$p" 2>/dev/null; then
      kill -KILL "$p" 2>/dev/null || true
    fi
  done
  wait 2>/dev/null || true
  for d in "${TMP_DIRS[@]:-}"; do
    rm -rf "$d" 2>/dev/null || true
  done
}
trap cleanup EXIT

export_common_env() {
  local db_url="$1" backup_dir="$2"
  export PANDORA_ENV="development"
  export PANDORA_PUBLIC_BASE_URL="http://127.0.0.1:${PUB_PORT}"
  export PANDORA_HTTP_PUBLIC_ADDR="127.0.0.1:${PUB_PORT}"
  export PANDORA_HTTP_ADMIN_ADDR="127.0.0.1:${ADM_PORT}"
  export PANDORA_HTTP_PUBLIC_PPROF_ADDR="127.0.0.1:${SERVE_PPROF_PORT}"
  export PANDORA_OBSERVABILITY_METRICS_ADDR="127.0.0.1:${SERVE_METRICS_PORT}"
  export PANDORA_WORKER_PPROF_ADDR="127.0.0.1:${WORKER_PPROF_PORT}"
  export PANDORA_WORKER_METRICS_ADDR="127.0.0.1:${WORKER_METRICS_PORT}"
  export PANDORA_GRPC_NODE_ADDR="127.0.0.1:${GRPC_PORT}"
  export PANDORA_GRPC_NODE_PUBLIC_HOST="127.0.0.1"
  export PANDORA_GRPC_NODE_PUBLIC_PORT="${GRPC_PORT}"
  export PANDORA_GRPC_NODE_CHANNEL_ADDR="127.0.0.1:${CHAN_PORT}"
  export PANDORA_GRPC_NODE_CHANNEL_PUBLIC_PORT="${CHAN_PORT}"
  export PANDORA_DATABASE_URL="$db_url"
  export PANDORA_DATABASE_MIGRATION_URL="$db_url"
  export PANDORA_REDIS_URL="redis://127.0.0.1:${REDIS_PORT}/0"
  export PANDORA_SECRETS_MASTER_KEY="AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
  export PANDORA_AUTH_PUBLIC_JWT_SECRET="public-soak-jwt-secret-must-be-32bytes-0001"
  export PANDORA_AUTH_ADMIN_JWT_SECRET="admin-soak-jwt-secret-must-be-32bytes-0002"
  export PANDORA_BACKUP_DIR="$backup_dir"
  export PANDORA_RATELIMIT_AUTH_PER_MIN="10000"
  export PANDORA_RATELIMIT_IP_PER_MIN="100000"
  export PANDORA_LOG_LEVEL="warn"
}

wait_ready() {
  for port in "$PUB_PORT" "$ADM_PORT"; do
    local ok=0
    for _ in $(seq 1 80); do
      if curl -fsS "http://127.0.0.1:${port}/readyz" >/dev/null 2>&1; then
        ok=1
        break
      fi
      sleep 0.25
    done
    if [[ "$ok" -ne 1 ]]; then
      echo "[FATAL] port $port /readyz did not become ready" >&2
      return 1
    fi
  done
}

start_redis() {
  local log="$1"
  "$STATE_DIR/bin/miniredisd" -addr "127.0.0.1:${REDIS_PORT}" > "$log" 2>&1 &
  PIDS+=($!)
  for _ in $(seq 1 40); do
    if grep -q "listening on" "$log" 2>/dev/null; then
      return 0
    fi
    sleep 0.1
  done
  echo "[FATAL] miniredisd failed to start" >&2
  return 1
}

do_prepare() {
  mkdir -p "$STATE_DIR/bin"
  local tmp
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/pandora-soak-prep.XXXXXX")"
  TMP_DIRS+=("$tmp")

  if [[ "$SKIP_BUILD" -eq 0 ]]; then
    echo "[prepare 1/5] Building HEAD binaries (pandora, nodesim, miniredisd, soakload)..."
    (cd "$PANEL_DIR" && go build -o "$STATE_DIR/bin/pandora-head" ./cmd/pandora)
    (cd "$PANEL_DIR" && go build -o "$STATE_DIR/bin/miniredisd" ./tests/agy/miniredisd)
    (cd "$PANEL_DIR" && go build -o "$STATE_DIR/bin/soakload" ./tests/agy/soakload)
    (cd "$PDND_DIR" && go build -o "$STATE_DIR/bin/nodesim-head" ./release/nodesim)

    echo "[prepare 2/5] Extracting and building BASE ($BASE_REF) binaries in isolated temp dir..."
    mkdir -p "$tmp/base"
    git -C "$REPO_ROOT" archive "$BASE_REF" | tar -x -C "$tmp/base"
    (cd "$tmp/base/panel" && go build -o "$STATE_DIR/bin/pandora-base" ./cmd/pandora)
    (cd "$tmp/base/pdnd" && go build -o "$STATE_DIR/bin/nodesim-base" ./release/nodesim)
  else
    echo "[prepare 1-2/5] Reusing existing binaries in $STATE_DIR/bin (--skip-build)"
  fi

  echo "[prepare 3/5] Creating template DB $TMPL_DB and running migrate + 50k seed_perf.sql..."
  psql "$PG_BASE_URL" -X -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS ${RUN_DB} WITH (FORCE);"
  psql "$PG_BASE_URL" -X -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS ${TMPL_DB} WITH (FORCE);"
  psql "$PG_BASE_URL" -X -v ON_ERROR_STOP=1 -c "CREATE DATABASE ${TMPL_DB};"

  export_common_env "$TMPL_URL" "$tmp/backups"
  start_redis "$tmp/redis.log"
  "$STATE_DIR/bin/pandora-head" migrate up
  printf '%s\n' "$ADMIN_PASS" | "$STATE_DIR/bin/pandora-head" admin create --email "$ADMIN_EMAIL" --password-stdin
  psql "$TMPL_URL" -X -v ON_ERROR_STOP=1 -f "$SCRIPT_DIR/seed_perf.sql" > "$tmp/seed.log"
  psql "$TMPL_URL" -X -v ON_ERROR_STOP=1 <<SQL
INSERT INTO settings (key, value) VALUES
  ('subscription.fetch_limit_per_hour', '10000'::jsonb),
  ('subscription.path_prefix', '"${SUB_PREFIX}"'::jsonb),
  ('signup.ip_per_min', '10000'::jsonb),
  ('signup.ip_per_day', '100000'::jsonb)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now();
SQL

  echo "[prepare 4/5] Seeding soak epay provider, published soak plan, and 40 live API users into template DB..."
  "$STATE_DIR/bin/pandora-head" serve > "$tmp/serve.log" 2>&1 &
  local spid=$!
  PIDS+=($spid)
  wait_ready

  python3 - "$STATE_DIR/fixture.json" "$TMPL_URL" "$SUB_PREFIX" "$ADMIN_EMAIL" "$ADMIN_PASS" "$USER_PASS" "$PUB_PORT" "$ADM_PORT" <<'PY'
import json, sys, urllib.request, urllib.error, subprocess, secrets

out_path, db_url, sub_prefix, adm_email, adm_pass, user_pass, pub_port, adm_port = sys.argv[1:9]
pub = f"http://127.0.0.1:{pub_port}"
adm = f"http://127.0.0.1:{adm_port}"

def req(method, url, body=None, token=None, idem=None):
    data = json.dumps(body).encode() if body is not None else None
    headers = {"Content-Type": "application/json"} if body is not None else {}
    if token:
        headers["Authorization"] = "Bearer " + token
    if idem:
        headers["Idempotency-Key"] = idem
    r = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(r, timeout=20) as resp:
            return resp.status, json.loads(resp.read().decode())
    except urllib.error.HTTPError as e:
        raise RuntimeError(f"{method} {url} -> {e.code} {e.read().decode()}")

_, login_res = req("POST", adm + "/v1/auth/login", {"email": adm_email, "password": adm_pass})
atok = login_res["access_token"]
req("POST", adm + "/v1/settings/signup", {"ip_limit_enabled": False}, atok)

# 获取 perf-pool-1 id（内含 50 台 perf-node 供订阅渲染与发布套餐）
perf_pool_id = subprocess.check_output(
    ["psql", db_url, "-X", "-qAtc", "SELECT id FROM node_pools WHERE code = 'perf-pool-1' LIMIT 1;"],
    text=True
).strip()
if not perf_pool_id:
    raise RuntimeError("perf-pool-1 not found")

# 建 soak-pool + 1 个静态占位节点（仅确保发布套餐满足 DeliverableNodeCond，每轮另有 3 个真 nodesim 节点接入）
_, pool_res = req("POST", adm + "/v1/node-pools", {"code": "soak-pool", "name": "Soak Pool"}, atok)
soak_pool_id = pool_res["id"]

epay_code = "epay-soak"
epay_pid = "10888"
epay_key = "SOAK_EPAY_KEY_" + secrets.token_hex(8)
req("POST", adm + "/v1/payment-providers", {
    "code": epay_code, "adapter": "epay", "display_name": "Soak Epay",
    "base_url": "https://pay.example.test", "methods": ["alipay"], "default_method": "alipay",
    "merchant_id": epay_pid, "key": epay_key
}, atok, idem="soak-prov-create")
req("POST", adm + f"/v1/payment-providers/{epay_code}/toggle", {"enabled": True, "accepting_new": True}, atok)

_, plan_res = req("POST", adm + "/v1/plans", {
    "kind": "subscription", "name": "Soak Plan", "visibility": "public",
    "traffic_bytes": 107374182400, "pool_ids": [perf_pool_id, soak_pool_id],
    "prices": [{"billing_interval": "month", "interval_count": 1, "unit_amount": 990}],
    "publish": True
}, atok, idem="soak-plan-create")
plan_id = plan_res["plan"]["id"]
price_id = plan_res["plan"]["prices"][0]["id"]

# 创建 40 个真密码活跃用户：10 auth, 10 refresh, 10 read, 10 write
roles = ["auth"] * 10 + ["refresh"] * 10 + ["read"] * 10 + ["write"] * 10
users = []
for idx, role in enumerate(roles, 1):
    email = f"soak_{role}_{idx:02d}@example.test"
    _, st = req("POST", pub + "/v1/auth/register/start", {"email": email})
    _, comp = req("POST", pub + "/v1/auth/register/complete", {
        "registration_token": st["registration_token"],
        "code": st.get("dev_code", ""),
        "password": user_pass,
    })
    uid = comp["user_id"]
    _, grant = req("POST", adm + "/v1/orders/manual", {
        "user_id": uid, "plan_id": plan_id, "price_id": price_id, "reason": "soak fixture", "settlement": "grant"
    }, atok, idem=f"soak-grant-{idx}")
    sub_id = grant.get("subscription_id") or grant.get("id") or (grant.get("subscription") or {}).get("id", "")
    if not sub_id:
        sub_id = subprocess.check_output(
            ["psql", db_url, "-X", "-qAtc", f"SELECT id FROM subscriptions WHERE user_id = '{uid}' LIMIT 1;"],
            text=True
        ).strip()
    users.append({
        "email": email, "password": user_pass, "sub_id": sub_id, "sub_token": "", "role": role
    })

# 取出 500 个 5 万用户库里的 seeded 订阅令牌（perf-token-<node_uid>）
uids = subprocess.check_output(
    ["psql", db_url, "-X", "-qAtc",
     "SELECT node_uid FROM subscriptions WHERE node_uid BETWEEN 100001 AND 100500 ORDER BY node_uid;"],
    text=True
).splitlines()
seed_tokens = [f"perf-token-{u.strip()}" for u in uids if u.strip()]

fixture = {
    "sub_prefix": sub_prefix,
    "seed_tokens": seed_tokens,
    "users": users,
    "epay_code": epay_code,
    "epay_pid": epay_pid,
    "epay_key": epay_key,
    "perf_pool_id": perf_pool_id,
    "soak_pool_id": soak_pool_id,
    "plan_id": plan_id,
    "price_id": price_id,
}
with open(out_path, "w", encoding="utf-8") as f:
    json.dump(fixture, f, indent=2)
print(f"[prepare] fixture written: {len(seed_tokens)} seed_tokens, {len(users)} live users, perf_pool={perf_pool_id}, soak_pool={soak_pool_id}")
PY

  echo "[prepare 5/5] Stopping temp serve/redis and freezing template DB $TMPL_DB..."
  for p in "${PIDS[@]:-}"; do
    kill -TERM "$p" 2>/dev/null || true
  done
  wait 2>/dev/null || true
  PIDS=()
  psql "$TMPL_URL" -X -v ON_ERROR_STOP=1 -c "ANALYZE;"
  echo "[prepare] DONE! State saved in $STATE_DIR"
}

do_round() {
  if [[ -z "$OUT_DIR" ]]; then
    echo "--out-dir is required for round" >&2
    exit 2
  fi
  mkdir -p "$OUT_DIR"
  local tmp
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/pandora-soak-round.XXXXXX")"
  TMP_DIRS+=("$tmp")

  local pandora_bin nodesim_bin
  if [[ "$WHICH" == "base" ]]; then
    pandora_bin="$STATE_DIR/bin/pandora-base"
    nodesim_bin="$STATE_DIR/bin/nodesim-base"
  elif [[ "$WHICH" == "head" ]]; then
    pandora_bin="$STATE_DIR/bin/pandora-head"
    nodesim_bin="$STATE_DIR/bin/nodesim-head"
  else
    echo "invalid --which: $WHICH (must be base or head)" >&2
    exit 2
  fi

  echo "================================================================"
  echo "[round $ROUND_NAME] which=$WHICH duration=$DURATION out=$OUT_DIR"
  echo "================================================================"

  echo "[$ROUND_NAME 1/5] Cloning clean $RUN_DB from $TMPL_DB..."
  psql "$PG_BASE_URL" -X -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS ${RUN_DB} WITH (FORCE);"
  psql "$PG_BASE_URL" -X -v ON_ERROR_STOP=1 -c "CREATE DATABASE ${RUN_DB} TEMPLATE ${TMPL_DB};"

  echo "[$ROUND_NAME 2/5] Starting miniredisd, serve ($WHICH), and worker ($WHICH) on 21xxx..."
  start_redis "$OUT_DIR/miniredis.log"
  export_common_env "$RUN_URL" "$tmp/backups"
  "$pandora_bin" serve > "$OUT_DIR/serve.log" 2>&1 &
  local serve_pid=$!
  PIDS+=($serve_pid)
  "$pandora_bin" worker > "$OUT_DIR/worker.log" 2>&1 &
  local worker_pid=$!
  PIDS+=($worker_pid)
  wait_ready

  echo "[$ROUND_NAME 3/5] Provisioning 3 live nodesim servers/nodes and waiting for mTLS enroll + user roster..."
  local tokens_file="$tmp/tokens"
  umask 077
  : > "$tokens_file"
  local sim_info
  sim_info=$(python3 - "$STATE_DIR/fixture.json" "$tokens_file" "$ADMIN_EMAIL" "$ADMIN_PASS" "$ADM_PORT" "$ROUND_NAME" <<'PY'
import json, re, sys, urllib.request, urllib.error

fix_path, tokens_path, adm_email, adm_pass, adm_port, rname = sys.argv[1:7]
adm = f"http://127.0.0.1:{adm_port}"
fix = json.load(open(fix_path))
soak_pool = fix["soak_pool_id"]
perf_pool = fix["perf_pool_id"]

def req(method, url, body=None, token=None, idem=None):
    data = json.dumps(body).encode() if body is not None else None
    headers = {"Content-Type": "application/json"} if body is not None else {}
    if token:
        headers["Authorization"] = "Bearer " + token
    if idem:
        headers["Idempotency-Key"] = idem
    r = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(r, timeout=20) as resp:
            return resp.status, json.loads(resp.read().decode())
    except urllib.error.HTTPError as e:
        raise RuntimeError(f"{method} {url} -> {e.code} {e.read().decode()}")

_, lr = req("POST", adm + "/v1/auth/login", {"email": adm_email, "password": adm_pass})
atok = lr["access_token"]
_, sc = req("GET", adm + "/v1/node-protocol-schemas", token=atok)
cipher = "aes-128-gcm"
for s in sc.get("schemas", []):
    if s.get("node_type") == "shadowsocks" and s.get("methods"):
        cipher = s["methods"][0]
        break

panel_addr = ""
ca_sha = ""
nodes = []
for i in range(1, 4):
    _, srv = req("POST", adm + "/v1/servers", {
        "name": f"soak-s{i}", "hostname": f"soak-s{i}.example.test", "public_ipv4": f"198.51.100.{240+i}"
    }, atok)
    sid = srv["id"]
    _, nd = req("POST", adm + "/v1/nodes", {
        "name": f"soak-n{i}", "server_id": sid, "pool_ids": [soak_pool, perf_pool],
        "node_type": "shadowsocks", "server_host": f"soak-s{i}.example.test",
        "server_port": 21700 + i, "traffic_rate": 1, "display_name": f"Soak Node {i}",
        "protocol_config": {"cipher": cipher}
    }, atok, idem=f"soak-node-{rname}-{i}")
    nodes.append((nd["id"], nd["row_version"]))
    _, bt = req("POST", adm + f"/v1/servers/{sid}/bootstrap-token", {}, atok, idem=f"soak-bt-{rname}-{i}")
    cmd = bt.get("install_command") or ""
    mp = re.search(r"--panel\s+'([^']+)'", cmd)
    mc = re.search(r"--ca-sha256\s+'([^']+)'", cmd)
    if not mp or not mc:
        raise RuntimeError("failed to parse install_command: " + cmd)
    panel_addr, ca_sha = mp.group(1), mc.group(1)
    with open(tokens_path, "a", encoding="utf-8") as tf:
        tf.write(f"s{i} {bt['token']}\n")

print(json.dumps({"panel": panel_addr, "ca": ca_sha, "nodes": nodes}))
PY
)
  local panel_addr ca_sha
  panel_addr=$(printf '%s' "$sim_info" | python3 -c 'import json,sys; print(json.load(sys.stdin)["panel"])')
  ca_sha=$(printf '%s' "$sim_info" | python3 -c 'import json,sys; print(json.load(sys.stdin)["ca"])')

  mkdir -p "$tmp/sim-state"
  local sim_status="$OUT_DIR/nodesim-status.json"
  "$nodesim_bin" --panel "$panel_addr" --ca-sha256 "$ca_sha" --tokens-file "$tokens_file" \
    --state-dir "$tmp/sim-state" --status-file "$sim_status" \
    --report-interval 5s > "$OUT_DIR/nodesim.log" 2>&1 &
  local sim_pid=$!
  PIDS+=($sim_pid)

  # 等 3 台 nodesim enrolled + connected
  python3 - "$sim_status" <<'PY'
import json, sys, time
p = sys.argv[1]
deadline = time.time() + 60
while time.time() < deadline:
    try:
        d = json.load(open(p))
        srvs = d.get("servers", {})
        if len(srvs) == 3 and all(srvs.get(f"s{i}", {}).get("enrolled") and srvs.get(f"s{i}", {}).get("connected") for i in range(1, 4)):
            sys.exit(0)
    except Exception:
        pass
    time.sleep(0.5)
raise SystemExit("timeout waiting for 3 nodesim servers to enroll & connect")
PY

  # 激活 3 个节点触发名单下发（每台接入 perf-pool-1 + soak-pool 约 5040 活跃用户）
  python3 - "$sim_info" "$ADMIN_EMAIL" "$ADMIN_PASS" "$ADM_PORT" "$ROUND_NAME" <<'PY'
import json, sys, urllib.request
info = json.loads(sys.argv[1])
adm_email, adm_pass, adm_port, rname = sys.argv[2:6]
adm = f"http://127.0.0.1:{adm_port}"
def req(method, url, body=None, token=None, idem=None):
    data = json.dumps(body).encode() if body is not None else None
    headers = {"Content-Type": "application/json"} if body is not None else {}
    if token: headers["Authorization"] = "Bearer " + token
    if idem: headers["Idempotency-Key"] = idem
    r = urllib.request.Request(url, data=data, headers=headers, method=method)
    with urllib.request.urlopen(r, timeout=20) as resp:
        return json.loads(resp.read().decode())
atok = req("POST", adm + "/v1/auth/login", {"email": adm_email, "password": adm_pass})["access_token"]
for i, (nid, rv) in enumerate(info["nodes"], 1):
    req("POST", adm + f"/v1/nodes/{nid}/activate", {"row_version": rv}, atok, idem=f"soak-act-{rname}-{i}")
PY

  # 等名单下发到位
  python3 - "$sim_status" <<'PY'
import json, sys, time
p = sys.argv[1]
deadline = time.time() + 60
while time.time() < deadline:
    try:
        d = json.load(open(p))
        srvs = d.get("servers", {})
        ok = True
        tot_users = 0
        for i in range(1, 4):
            nds = srvs.get(f"s{i}", {}).get("nodes", {})
            if not nds:
                ok = False; break
            for nv in nds.values():
                uc = nv.get("user_count", 0)
                if uc < 100:
                    ok = False; break
                tot_users += uc
        if ok:
            print(f"[nodesim] 3 nodes active & synced, total user_count across 3 nodes = {tot_users}")
            sys.exit(0)
    except Exception:
        pass
    time.sleep(1)
raise SystemExit("timeout waiting for nodesim user roster sync")
PY

  echo "[$ROUND_NAME 4/5] Running soakload for $DURATION (interval=$SAMPLE_INTERVAL, cpu-pprof=${CPU_PROFILE_SEC}s)..."
  "$STATE_DIR/bin/soakload" \
    -pub "http://127.0.0.1:${PUB_PORT}" \
    -serve-metrics "http://127.0.0.1:${SERVE_METRICS_PORT}/metrics" \
    -worker-metrics "http://127.0.0.1:${WORKER_METRICS_PORT}/metrics" \
    -serve-pprof "http://127.0.0.1:${SERVE_PPROF_PORT}" \
    -worker-pprof "http://127.0.0.1:${WORKER_PPROF_PORT}" \
    -nodesim-status "$sim_status" \
    -serve-pid "$serve_pid" \
    -worker-pid "$worker_pid" \
    -psql "$HOME/.local/pgsql18/bin/psql" \
    -pg-url "$PG_BASE_URL" \
    -pg-db "$RUN_DB" \
    -fixture "$STATE_DIR/fixture.json" \
    -out "$OUT_DIR" \
    -duration "$DURATION" \
    -sample-interval "$SAMPLE_INTERVAL" \
    -cpu-profile-sec "$CPU_PROFILE_SEC" 2>&1 | tee "$OUT_DIR/soakload.log"

  echo "[$ROUND_NAME 5/5] Checking serve/worker logs for 5xx/panic..."
  {
    echo "serve_5xx=$(grep -Ec '"status":5[0-9]{2}' "$OUT_DIR/serve.log" || true)"
    echo "serve_panic=$(grep -Ec 'panic:' "$OUT_DIR/serve.log" || true)"
    echo "worker_panic=$(grep -Ec 'panic:' "$OUT_DIR/worker.log" || true)"
  } | tee "$OUT_DIR/log-audit.txt"
}

case "$CMD" in
  prepare) do_prepare ;;
  round) do_round ;;
  *)
    echo "usage: $0 <prepare|round> [flags]" >&2
    exit 2
    ;;
esac
