#!/usr/bin/env bash
# 本机契约验收：Rust 版 pdnd 对打 Go 写的独立验收面板（pdnd/release/acceptancepanel）。
# 用法：ACCEPT_PANEL=<acceptancepanel 可执行文件> PDND_RS=<pdnd-rs 可执行文件> bash accept-local.sh
# 只用回环地址；令牌随机生成、放 0600 临时文件，结束后整个临时目录删除。
set -euo pipefail

: "${ACCEPT_PANEL:?要给 ACCEPT_PANEL}"
: "${PDND_RS:?要给 PDND_RS}"
PORT="${ACCEPT_PORT:-19443}"
RUN_SECS="${RUN_SECS:-8}"

work="$(mktemp -d)"
panel_pid=""
cleanup() {
  [[ -n "$panel_pid" ]] && kill "$panel_pid" 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

umask 077
for p in "${SS_PORT:-18080}" "${VLESS_PORT:-28081}"; do
  if ss -Hltun "sport = :$p" | grep -q .; then echo "端口 $p 已被本机占用，换 SS_PORT / VLESS_PORT 再跑"; exit 2; fi
done
head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$work/token"
# 下发两个节点：ss2022（iPSK 随机，端口 SS_PORT）与 vless + REALITY（私钥随机，端口 VLESS_PORT）
SS_PORT="${SS_PORT:-18080}"
VLESS_PORT="${VLESS_PORT:-28081}"
ipsk="$(head -c 16 /dev/urandom | base64)"
# x25519 私钥：DER 末尾 32 字节即原始私钥，转 base64url 无填充（同 xray 口径）
rpk="$(openssl genpkey -algorithm X25519 -outform DER | tail -c 32 | base64 | tr '+/' '-_' | tr -d '=')"
printf '[{"type":"shadowsocks","config":{"server_port":%s,"method":"2022-blake3-aes-128-gcm","password":"%s"}},' \
  "$SS_PORT" "$ipsk" > "$work/nodes.json"
printf '{"type":"vless","config":{"server_port":%s,"network":"tcp","security":"reality","dest":"www.example.com:443","server_names":["www.example.com"],"private_key":"%s","short_ids":["0123abcd"]}}]' \
  "$VLESS_PORT" "$rpk" >> "$work/nodes.json"
"$ACCEPT_PANEL" -listen "127.0.0.1:$PORT" -server-name 127.0.0.1 -node-port "$SS_PORT" -nodes-file "$work/nodes.json" \
  -state "$work/state.json" -token-file "$work/token" -ca-fingerprint-out "$work/fp" \
  > "$work/panel.log" 2>&1 &
panel_pid=$!
for _ in $(seq 50); do [[ -s "$work/fp" ]] && break; sleep 0.1; done
fp="$(tr -d '\r\n' < "$work/fp")"

fail=0
check() { # 名称 条件结果
  if [[ "$2" == ok ]]; then echo "PASS $1"; else echo "FAIL $1 ($2)"; fail=1; fi
}

# 1. 指纹不对必须在发令牌之前中止
bad="sha256:$(printf '0%.0s' $(seq 64))"
if "$PDND_RS" enroll --panel "127.0.0.1:$PORT" --ca-sha256 "$bad" --token-file "$work/token" \
    --identity-dir "$work/id-bad" > "$work/enroll-bad.log" 2>&1; then
  check "错指纹拒绝接入" "竟然成功"
else
  check "错指纹拒绝接入" ok
fi

# 2. 正常接入
if "$PDND_RS" enroll --panel "127.0.0.1:$PORT" --ca-sha256 "$fp" --token-file "$work/token" \
    --identity-dir "$work/id" > "$work/enroll.log" 2>&1; then
  check "接入" ok
else
  check "接入" "$(tail -1 "$work/enroll.log")"
fi
for f in ca.pem cert.pem key.pem server_id; do
  [[ -s "$work/id/$f" ]] && check "身份文件 $f" ok || check "身份文件 $f" 缺
done
[[ ! -e "$work/id/enroll.json" ]] && check "接入日志已清理" ok || check "接入日志已清理" 还在

# 3. 跑会话
"$PDND_RS" run --panel "127.0.0.1:$PORT" --identity-dir "$work/id" --cache-dir "$work/cache" > "$work/run.log" 2>&1 &
run_pid=$!
sleep "$RUN_SECS"
# 入站在听：TCP 能连上、UDP 有监听
if (exec 3<>"/dev/tcp/127.0.0.1/$SS_PORT") 2>/dev/null; then check "ss2022 入站 TCP 在听" ok; else check "ss2022 入站 TCP 在听" 连不上; fi
ss -Hlun "sport = :$SS_PORT" | grep -q . && check "ss2022 入站 UDP 在听" ok || check "ss2022 入站 UDP 在听" 没有
if (exec 3<>"/dev/tcp/127.0.0.1/$VLESS_PORT") 2>/dev/null; then check "vless 入站 TCP 在听" ok; else check "vless 入站 TCP 在听" 连不上; fi
kill "$run_pid" 2>/dev/null || true
wait "$run_pid" 2>/dev/null || true

state="$(cat "$work/state.json")"
num() { grep -o "\"$1\":[0-9]*" <<<"$state" | head -1 | cut -d: -f2; }
echo "状态: $state"
[[ "$(num enrolls)" == 1 ]] && check "面板签发 1 次" ok || check "面板签发 1 次" "enrolls=$(num enrolls)"
[[ "$(num bad_client_certs)" == 0 ]] && check "客户端证书被面板认可" ok || check "客户端证书被面板认可" "bad=$(num bad_client_certs)"
[[ "$(num missing_request_ids)" == 0 ]] && check "带 x-request-id" ok || check "带 x-request-id" 缺
(( $(num hellos) >= 1 )) && check "Hello 被收到" ok || check "Hello 被收到" "hellos=$(num hellos)"
(( $(num heartbeats) >= 2 )) && check "心跳" ok || check "心跳" "heartbeats=$(num heartbeats)"
(( $(num heartbeats_with_metrics) >= 2 )) && check "心跳带主机指标" ok || check "心跳带主机指标" "with_metrics=$(num heartbeats_with_metrics)"
grep -qF '"last_runtime":["RUNTIME_STATUS_RUNNING"' <<<"$state" && check "运行状态报 RUNNING" ok || check "运行状态报 RUNNING" 缺
[[ -s "$work/cache/nodes/server.json" ]] && check "节点顺序已落盘" ok || check "节点顺序已落盘" 缺
grep -q '交最后一轮流量' "$work/run.log" && check "收到 SIGTERM 正常收尾" ok || check "收到 SIGTERM 正常收尾" 缺
n_sw="$(grep -o 'CONFIG_PHASE_SWITCHED' <<<"$state" | wc -l)"
(( n_sw >= 2 )) && check "两个节点都回执 switched" ok || check "两个节点都回执 switched" "switched=$n_sw"
n_rt="$(grep -o '"last_runtime":\[[^]]*\]' <<<"$state" | grep -o RUNTIME_STATUS_RUNNING | wc -l)"
(( n_rt >= 2 )) && check "两个节点都报 RUNNING" ok || check "两个节点都报 RUNNING" "running=$n_rt"
grep -q '入站已起.*protocol=shadowsocks' "$work/run.log" && check "内核起了 ss2022 入站" ok || check "内核起了 ss2022 入站" 缺
grep -q '入站已起.*protocol=vless' "$work/run.log" && check "内核起了 vless 入站" ok || check "内核起了 vless 入站" 缺
if grep -qF "$ipsk" "$work"/*.log; then check "日志不含 iPSK" 泄露; else check "日志不含 iPSK" ok; fi
if grep -qF "$rpk" "$work"/*.log; then check "日志不含 REALITY 私钥" 泄露; else check "日志不含 REALITY 私钥" ok; fi
grep -q '会话已建立' "$work/run.log" && check "拿到 Welcome" ok || check "拿到 Welcome" "$(tail -3 "$work/run.log")"
if grep -q "$(cat "$work/token")" "$work"/*.log; then check "日志不含令牌" 泄露; else check "日志不含令牌" ok; fi

if (( fail )); then echo "--- run.log 末尾 ---"; tail -n 30 "$work/run.log"; fi
exit "$fail"
