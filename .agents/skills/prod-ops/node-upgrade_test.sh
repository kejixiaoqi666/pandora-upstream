#!/usr/bin/env bash
# node-upgrade.sh 的契约用例：假 ssh（扮面板机上的后台接口、发布清单、server_instance_upgrades，与节点机）加假 date，不连生产。
# 管：登不进后台（两步验证、人机验证）停下不发起；口令只走标准输入且转义正确；成功、节点自己装回旧版、超时、升级后掉线、
# 不能升的服务器、夜里、令牌中途过期重新登录、status 发现二进制被换回、rollback 先经通道退回、退不了再装回 .prev，
# 各自的退出码与有没有发起升级。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
NU="${NODE_UPGRADE_SH:-$HERE/node-upgrade.sh}"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
FAILED=0
mkdir -p "$W/bin"

cat >"$W/bin/ssh" <<'PY'
#!/usr/bin/env python3
# 假 ssh：prod 上的 curl --config - / 清单 / psql，与 root@<节点> 的 bash -s
import json, os, re, sys
W = os.environ["FAKE_DIR"]
args = sys.argv[1:]
with open(W + "/argv.log", "a") as f:
    f.write(" ".join(args) + "\n")
def jload(n):
    return json.load(open(W + "/" + n))
def jsave(n, v):
    json.dump(v, open(W + "/" + n, "w"))
sc, st = jload("scenario.json"), jload("state.json")
def event(e):
    with open(W + "/events.log", "a") as f:
        f.write(e + "\n")
cmd = args[-1]
if "/var/lib/pandora-upgrade/tool" in cmd and "mktemp -d" in cmd:
    # push-tool.sh 建暂存目录
    print(".push.abcd1234"); sys.exit(0)
if "/var/lib/pandora-upgrade/tool" in cmd and "flock" in cmd:
    # push-tool.sh 持锁核对并换上：tool_newer 时扮面板机上的 node-round.sh 比本检出新
    sys.stdin.read()
    event("push-commit")
    if sc.get("tool_newer"):
        print("push-tool: 面板机上的 node-round.sh 来自提交 abc（x），比本检出 HEAD def（y）新", file=sys.stderr); sys.exit(3)
    sys.exit(0)
m = re.search(r"bash \S*node-round\.sh (.*)$", cmd)
if m:
    # 面板机上的 node-round.sh：记下子命令，status 按轮次状态答，lease 按场景退出
    sub = m.group(1).split()
    extra = ""
    if sub[0] == "wave":
        extra = " " + " ".join(sys.stdin.read().split())
    event("round " + " ".join(sub) + extra)
    if sub[0] == "status":
        import time
        if st.get("leased") and sc.get("status_rc"):
            sys.exit(sc["status_rc"])
        if st.get("round") or sc.get("round_active"):
            print("ROUND=active\nVERSION=v9\nSERIAL=9\nWAVE=%s\nWAVE1_DONE=1\nWAVE2_DONE=1\nWAVE3_DONE=%s\nWAVE4_DONE=1\nGREEN=%s\nWAVE1_IDS=%s" % (sc.get("wave", 1), sc.get("wave3_done", 1), sc.get("green", 0), sc.get("wave1_ids", "")))
            print("GATE_VERDICT=%s\nGATE_BAD=%s\nGATE_DUE_AT=%s\nGATE_AT=%d\nGATE_PROBLEMS=x" % (sc.get("gate", "ok"), sc.get("gate_bad", ""), sc.get("due", ""), int(time.time()) - sc.get("gate_age", 0)))
            if sc.get("old_round"):
                print("ROUND_OLD=1")
        else:
            print("ROUND=none")
        if "marker_in" in sc:
            print("MARKER_KIND=panel\nMARKER_UNTIL=%d" % (int(time.time()) + sc["marker_in"]))
    if sub[0] == "start":
        st["round"] = True; jsave("state.json", st)
    if sub[0] == "lease":
        st["leased"] = True; jsave("state.json", st)
        sys.exit(sc.get("lease_rc", 0))
    if sub[0] == "wave":
        sys.exit(sc.get("wave_rc", 0))
    if sub[0] == "start" and sc.get("start_rc"):
        sys.exit(sc["start_rc"])
    if sub[0] == "start" and "--retry" in sub and "retry_file" not in st:
        st["retry_file"] = True; jsave("state.json", st)
    sys.exit(0)
if cmd.startswith("cat >") and ".retry" in cmd:
    event("retry-reason " + sys.stdin.read()); sys.exit(0)
if cmd.startswith("install -d"):
    sys.exit(0)
if "-F '|'" in cmd:
    # 同一个 psql 口答两种查询：权限组里有哪些服务器（pools），与第 1 步挑服务器用的覆盖（coverage）
    q = sys.stdin.read()
    if "node_pool_members" in q and sc.get("pools_error"):
        # 像真 psql：查询出错时只有带 ON_ERROR_STOP=1 才退非零，否则报错后照样退 0、没有输出
        print("ERROR:  canceling statement due to statement timeout", file=sys.stderr)
        sys.exit(3 if "ON_ERROR_STOP=1" in cmd else 0)
    for line in sc.get("pools" if "node_pool_members" in q else "coverage", []):
        print(line)
    sys.exit(0)
if any(a.startswith("root@") for a in args):
    sys.stdin.read()
    event("node-rollback")
    if sc.get("node_fail"):
        print("没有可用的 /usr/local/bin/pandora-native.prev"); sys.exit(3)
    for s in st["servers"]:
        if s["id"] == sc["rollback_id"]:
            s["binary_sha256"], s["heartbeat_online"] = "a" * 64, True
    jsave("state.json", st)
    print("prev=" + "a" * 64); sys.exit(0)
if "pdnd-manifest.json" in cmd:
    print(json.dumps({"version": "v9", "serial": 9})); sys.exit(0)
if "/* reverts */" in cmd:
    for line in sc.get("revert_rows", []):
        print(line)
    sys.exit(0)
if "/* machines */" in cmd:
    if sc.get("machines_fail"):
        print("psql: error: connection refused"); sys.exit(2)
    print(sc.get("machines", 1)); sys.exit(0)
if "psql.sh" in cmd:
    print("s1 | VM-1（主） | succeeded | - | - | v8 | v9 | 12-10 10:00 | 12-10 10:03"); sys.exit(0)
if "curl" not in cmd:
    sys.exit("假 ssh 不认识：" + cmd)
def quoted(s):
    # 像 curl 读配置一样：反斜杠转义下一个字符，第一个没转义的双引号就是结尾，后面不许再有东西
    v, i = "", 0
    while i < len(s):
        if s[i] == "\\" and i + 1 < len(s):
            v += {"t": "\t", "n": "\n", "r": "\r", "v": "\v"}.get(s[i + 1], s[i + 1]); i += 2
        elif s[i] == '"':
            if s[i + 1:].strip():
                sys.exit("假 ssh：配置里引号没转义：" + s)
            return v
        else:
            v += s[i]; i += 1
    sys.exit("假 ssh：配置里引号没闭合：" + s)
cfg = {"header": []}
for line in sys.stdin.read().splitlines():
    m = re.match(r'^(\S+)(?: = "(.*))?$', line)
    k, v = m.group(1), m.group(2)
    if v is not None:
        v = quoted(v)
    if k == "header":
        cfg["header"].append(v)
    else:
        cfg[k] = v
hdr = {h.split(":", 1)[0].lower(): h.split(":", 1)[1].strip() for h in cfg["header"]}
path, method = cfg["url"].split("/v1", 1)[1], cfg["request"]
def out(code, body, head=""):
    if "include" in cfg:
        sys.stdout.write("HTTP/1.1 %d X\r\n%s\r\n" % (code, head) + json.dumps(body))
    else:
        sys.stdout.write(json.dumps(body))
    sys.stdout.write("\n%d" % code); sys.exit(0)
if path == "/auth/login":
    body = json.loads(cfg["data-binary"])
    event("login")
    if body["password"] != os.environ["PROD_ADMIN_PASSWORD"]:
        event("password-garbled")
    if sc.get("login") == "2fa":
        out(200, {"two_factor_required": True, "challenge": "c", "expires_in": 300})
    if sc.get("login") == "captcha":
        out(422, {"error": {"code": "validation_failed", "message": "x", "fields": {"captcha": "人机验证未通过，请重试"}}})
    st["token"] = "tok%d" % (st.get("logins", 0) + 1); st["logins"] = st.get("logins", 0) + 1; jsave("state.json", st)
    out(200, {"access_token": st["token"], "token_type": "Bearer", "expires_in": 900, "user_id": "u"},
        "Set-Cookie: pandora_admin_rt=sid.0.%s; Path=/v1/auth; HttpOnly\r\n" % st["token"])
if path == "/auth/logout":
    event("logout " + hdr.get("cookie", "")); sys.exit(0)
if hdr.get("authorization") != "Bearer " + st.get("token", "-"):
    out(401, {"error": {"code": "unauthorized", "message": "需要登录"}})
if method == "GET" and path == "/servers":
    st["gets"] = st.get("gets", 0) + 1
    if st["gets"] == sc.get("expire_at_get"):
        st["token"] = "expired"; jsave("state.json", st)
        out(401, {"error": {"code": "unauthorized", "message": "需要登录"}})
    for s in st["servers"]:
        job = s.get("last_upgrade")
        if job and job["status"] == "succeeded" and sc.get("outcome", {}).get(s["id"]) == "flip":
            # 节点改报：成功之后又装回了旧版（fleet 允许 succeeded → rolled_back），仍在线
            job["status"], job["reason_code"] = "rolled_back", "confirm_timeout"
            s["binary_sha256"], s["agent_version"] = "0" * 64, "v8"
        if job and job["status"] == "sent" and st["gets"] > st.get("sent_at_get", 0):
            o = sc["outcome"][s["id"]]
            o = "succeeded" if o == "flip" else o
            job["status"] = o
            if o == "succeeded":
                s["binary_sha256"], s["agent_version"] = "b" * 64, "v9"
                s["upgrade"] = {"available": False, "target_version": "v9", "reason": "up_to_date"}
            s["heartbeat_online"] = sc.get("online_after", {}).get(s["id"], True)
    jsave("state.json", st)
    out(200, {"servers": st["servers"], "total": len(st["servers"])})
if method == "POST" and path == "/servers/upgrade":
    if not hdr.get("idempotency-key"):
        out(400, {"error": {"code": "bad_request", "message": "此接口要求有效的 Idempotency-Key 请求头"}})
    ids = json.loads(cfg["data-binary"])["server_ids"]
    event("upgrade " + " ".join(ids))
    st["sent_at_get"] = st.get("gets", 0)
    res = []
    for s in st["servers"]:
        if s["id"] in ids:
            s["last_upgrade"] = {"status": "sent", "target_version": "v9", "reason_code": None, "updated_at": "2026-12-10T10:00:00Z"}
            res.append({"server_id": s["id"], "ok": True, "reason": None})
    jsave("state.json", st)
    out(200, {"target_version": "v9", "results": res})
if method == "POST" and path == "/servers/revert" and "revert" in sc:
    # 经通道退回：revert = ok（节点以旧版连上）/ refuse（面板说退不了）/ apply_failed（节点拒绝）/ timeout（退回后旧版没连上）
    if not hdr.get("idempotency-key"):
        out(400, {"error": {"code": "bad_request", "message": "此接口要求有效的 Idempotency-Key 请求头"}})
    ids = json.loads(cfg["data-binary"])["server_ids"]
    event("revert " + " ".join(ids))
    if sc["revert"] == "refuse":
        out(200, {"target_version": "", "results": [{"server_id": i, "ok": False, "reason": "no_revert_support"} for i in ids]})
    for s in st["servers"]:
        if s["id"] in ids:
            if sc["revert"] == "ok":
                s["last_upgrade"] = {"status": "succeeded", "target_version": "v8", "reason_code": None, "updated_at": "2026-12-10T10:00:00Z"}
                s["binary_sha256"], s["agent_version"] = "a" * 64, "v8"
            elif sc["revert"] == "apply_failed":
                s["last_upgrade"] = {"status": "failed", "target_version": "v8", "reason_code": "apply_failed", "updated_at": "2026-12-10T10:00:00Z"}
            else:
                s["last_upgrade"] = {"status": "rolled_back", "target_version": "v8", "reason_code": "confirm_timeout", "updated_at": "2026-12-10T10:00:00Z"}
    jsave("state.json", st)
    out(200, {"target_version": "", "results": [{"server_id": i, "ok": True, "reason": None} for i in ids]})
out(404, {"error": {"code": "not_found", "message": path}})
PY
cat >"$W/bin/date" <<'SH'
#!/usr/bin/env bash
# 假 date：只替换北京时间的「时分」，其余交给真的
if [ "$*" = "+%H%M" ] && [ -n "${FAKE_HM:-}" ]; then echo "$FAKE_HM"; exit 0; fi
exec /bin/date "$@"
SH
printf '#!/bin/sh\necho "scp $*" >>"$FAKE_DIR/events.log"\n' >"$W/bin/scp"
chmod 0755 "$W/bin/ssh" "$W/bin/date" "$W/bin/scp"

A=11111111-1111-4111-8111-111111111111 B=22222222-2222-4222-8222-222222222222 C=33333333-3333-4333-8333-333333333333
server() { # <id> <名称> <能不能升的原因，空为能升>
  jq -nc --arg id "$1" --arg n "$2" --arg r "$3" '{id: $id, name: $n, status: "ready", heartbeat_online: true,
    agent_version: "v8", binary_sha256: ("0" * 64), public_ipv4: null, public_ipv6: "2001:db8::1",
    serving_node_count: 2, active_node_count: 2, last_upgrade: null,
    upgrade: (if $r == "" then {available: true, target_version: "v9", reason: null} else {available: false, target_version: "v9", reason: $r} end)}'
}
# setup <场景 json>：三台服务器，C 不在线、不能升（not_connected）
setup() {
  rm -rf "$W/run"; mkdir -p "$W/run"
  jq -n --argjson a "$(server $A s-a '')" --argjson b "$(server $B s-b '')" --argjson c "$(server $C s-c not_connected)" \
    '{servers: [$a, $b, $c]}' >"$W/run/state.json"
  printf '%s' "$1" >"$W/run/scenario.json"
}
run() { # <期望退出码> <用例名> <参数…>：跑一次，退出码不对就红
  local want=$1 name=$2 rc=0; shift 2
  FAKE_DIR="$W/run" PATH="$W/bin:$PATH" FAKE_HM="${FAKE_HM:-1000}" AMP_CURRENT_THREAD_ID=T-test-thread PANDORA_NODE_UPGRADE_STATE="$W/run/st" \
    PANDORA_NODE_UPGRADE_POLL=0 PANDORA_NODE_UPGRADE_SETTLE=0 PANDORA_NODE_UPGRADE_WAIT=5 \
    PROD_ADMIN_EMAIL=admin@example.test PROD_ADMIN_PASSWORD='pa"ss\word 1' NODE_SSH_PASSWORD=node-pass \
    bash "$NU" "$@" >"$W/run/out" 2>&1 || rc=$?
  if [ "$rc" != "$want" ]; then
    echo "FAIL $name：退出码 $rc，期望 $want"; sed 's/^/    /' "$W/run/out"; FAILED=1; return 1
  fi
  echo "ok   $name"
}
check() { # <用例名> <条件命令…>
  local name=$1; shift
  "$@" || { echo "FAIL $name"; sed 's/^/    /' "$W/run/out"; FAILED=1; }
}
events() { cat "$W/run/events.log" 2>/dev/null || true; }
no_upgrade() { ! events | grep -q '^upgrade'; }
logged_out() { events | grep -q '^logout pandora_admin_rt=sid\.0\.'; }

setup '{"login": "2fa"}'
run 4 "a 两步验证：停下" upgrade $A $B && check "a 没发起升级" no_upgrade
check "a 输出说清楚" grep -q '两步验证' "$W/run/out"

setup '{"login": "captcha"}'
run 4 "b 人机验证：停下" upgrade $A && check "b 没发起升级" no_upgrade
check "b 输出说清楚" grep -q '人机验证' "$W/run/out"

setup "{\"outcome\": {\"$A\": \"succeeded\", \"$B\": \"succeeded\"}}"
run 0 "c 两台都成功" upgrade $A $B
check "c 一次发起两台" grep -qx "upgrade $A $B" "$W/run/events.log"
check "c 口令经配置转义后原样到达" bash -c '! grep -q password-garbled "$0"' "$W/run/events.log"
check "c 口令不在任何命令行参数里" bash -c '! grep -q "pa.ss" "$0"' "$W/run/argv.log"
check "c 用完登出" logged_out
check "c 记下升级后的二进制" test "$(jq -r .after.binary_sha256 "$W/run/st/$A.json")" = "$(printf 'b%.0s' {1..64})"

run 0 "d status：仍是升级后的二进制" status $A $B
jq --arg id $A '(.servers[] | select(.id == $id) | .binary_sha256) = ("c" * 64)' "$W/run/state.json" >"$W/run/s" && mv "$W/run/s" "$W/run/state.json"
run 3 "d status：二进制被换回" status $A $B
check "d 说出是哪台" grep -q 's-a：二进制已不是升级后的那个' "$W/run/out"

setup "{\"outcome\": {\"$A\": \"flip\"}}"
run 2 "d2 成功之后观察期里又装回旧版：不算成功" upgrade $A
check "d2 没把旧二进制记成升级后的基线" test "$(jq -r .after "$W/run/st/$A.json")" = null
run 3 "d2 status 也不报正常" status $A

setup "{\"outcome\": {\"$A\": \"succeeded\", \"$B\": \"rolled_back\"}}"
run 2 "e 一台节点自己装回旧版" upgrade $A $B

setup "{\"outcome\": {\"$A\": \"timed_out\"}}"
run 3 "f 超时" upgrade $A

setup "{\"outcome\": {\"$A\": \"succeeded\"}, \"online_after\": {\"$A\": false}}"
run 3 "g 升级后掉线" upgrade $A
check "g 说出掉线" grep -q 's-a：升级后掉线' "$W/run/out"

setup '{}'
run 1 "h 有一台不能升：整批不发" upgrade $A $C && check "h 没发起升级" no_upgrade
check "h 写出原因码" grep -q 'not_connected' "$W/run/out"

setup '{}'
FAKE_HM=2300 run 5 "i 夜里不升" upgrade $A && check "i 没发起升级" no_upgrade
FAKE_HM=0759 run 5 "i 早上 8 点前不升" upgrade $A
FAKE_HM=2240 run 5 "i 22:40 起不再发起" upgrade $A
FAKE_HM=0800 run 0 "i 8 点以后可以列" list

setup "{\"outcome\": {\"$A\": \"succeeded\"}, \"expire_at_get\": 3}"
run 0 "j 令牌中途过期：重新登录接着等" upgrade $A
check "j 登录两次、登出两次" test "$(grep -c '^login' "$W/run/events.log"):$(grep -c '^logout' "$W/run/events.log")" = 2:2

setup "{\"rollback_id\": \"$A\"}"
run 0 "k rollback 装回 .prev 并以旧版连上" rollback $A
check "k 上了节点机" grep -qx node-rollback "$W/run/events.log"
check "k 节点口令不在命令行参数里" bash -c '! grep -q node-pass "$0"' "$W/run/argv.log"

setup "{\"rollback_id\": \"$A\", \"machines\": 3}"
run 3 "k 多机服务器只回退了主机器：其余几台交人" rollback $A
check "k 主机器照样回退" grep -qx node-rollback "$W/run/events.log"
check "k 说明另外 2 台要人处理" grep -q '另外 2 台加进来的机器没回退' "$W/run/out"

setup "{\"rollback_id\": \"$A\", \"machines_fail\": true}"
run 3 "k 查不到几台机器：主机器照样回退，结尾交人" rollback $A
check "k 查不到几台时主机器照样回退" grep -qx node-rollback "$W/run/events.log"

setup "{\"rollback_id\": \"$A\", \"node_fail\": true}"
run 3 "k 节点机上没有 .prev：交人" rollback $A
# 经通道退回（计划第 3 步）：逐台机器核对这次的退回任务。都成功不登录节点机；面板一台都没发、主机器被拒时才登录（只管主机器）；
# 主机器已退回而别的机器没退回（没建上任务或被拒）时交人，且不再登录（主机器的 .prev 已是刚换下的新版）
k2() { # <用例名> <期望退出码> <期望登录节点机 yes|no> <场景 json 片段>
  setup "{\"rollback_id\": \"$A\", $4}"
  run "$2" "k2 $1" rollback $A || return 0
  if [ "$3" = yes ]; then check "k2 $1：登录了节点机" grep -qx node-rollback "$W/run/events.log"
  else check "k2 $1：没登录节点机" bash -c "! grep -qx node-rollback '$W/run/events.log'"; fi
}
k2 "三台都经通道退回" 0 no '"revert": "ok", "machines": 3, "revert_rows": ["true|succeeded|-", "false|succeeded|-", "false|succeeded|-"]'
check "k2 发了退回" grep -qx "revert $A" "$W/run/events.log"
k2 "面板说退不了：改上节点机" 0 yes '"revert": "refuse"'
k2 "主机器被拒（没有 .prev 等）：改上节点机" 0 yes '"revert": "apply_failed", "revert_rows": ["true|failed|apply_failed"]'
k2 "退回后旧版没连上：交人" 3 no '"revert": "timeout", "revert_rows": ["true|rolled_back|confirm_timeout"]'
k2 "主机器退回了、另一台没建上任务：交人" 3 no '"revert": "ok", "machines": 2, "revert_rows": ["true|succeeded|-"]'
k2 "主机器退回了、另一台被拒：交人，不把新版装回主机器" 3 no '"revert": "ok", "machines": 2, "revert_rows": ["true|succeeded|-", "false|failed|apply_failed"]'

# 期望的醒来时刻（北京时间 MM-DD HH:MM；用例两边各取一次「现在」，跨分钟时差一分钟，所以比时取前一分钟或这一分钟）：现在 + <秒> + 1 分钟 + <绿灯分钟>，落在夜里（22:40 到 08:00）就是次日 08:01
expect_wake() {
  local t=$(( $(/bin/date +%s) + $1 + 60 + $2 * 60 )) hm
  hm="$(TZ=Asia/Shanghai /bin/date -d "@$t" +%H%M)"
  if [ "$((10#$hm))" -ge 2240 ]; then t=$(( t + 86400 )); fi
  if [ "$((10#$hm))" -ge 2240 ] || [ "$((10#$hm))" -lt 800 ]; then TZ=Asia/Shanghai /bin/date -d "@$t" '+%m-%d 08:01'; return; fi
  TZ=Asia/Shanghai /bin/date -d "@$t" '+%m-%d %H:%M'
}

# 轮次：开轮挑第 1 步的一台、拿变更标记、记这一步、在线升级、记升完、放掉标记；忙、基线不够时整轮不动；
# 判坏后 round-stop 退回判坏的那台、记失败与原因；暂停时 round-next 不开下一步；到点开下一步到一成
setup "{\"outcome\": {\"$A\": \"succeeded\", \"$B\": \"succeeded\"}, \"coverage\": [\"$A|amd64|vless|10\", \"$B|arm64|hysteria2,vless|10\", \"$C|amd64|vless|500\"]}"
run 0 "l round-start：升第 1 步" round-start
check "l 开轮、拿标记、记这一步、升、记升完、放标记，依次" bash -c 'grep "^round \(start\|lease\|wave\|unlease\)\|^upgrade" "$0" | sed "s/ T-.*//; s/ [0-9a-f-]\{36\}//g" | tr "\n" "," | grep -qx "round start,round lease node-wave 20 v9,round wave 1,upgrade,round wave-done 1,round unlease,"' "$W/run/events.log"
check "l 变更标记与轮次记下本线程" bash -c 'grep -qx "round lease node-wave 20 v9 T-test-thread" "$0" && grep -qx "round start T-test-thread" "$0"' "$W/run/events.log"
check "l 第 1 步只有一台：覆盖最多的 B" grep -qx "round wave 1 $B" "$W/run/events.log"
check "l 开出一步后给出下一步的时刻：31 分钟后" grep -qxE "node-upgrade: 下一步：($(expect_wake 1740 0)|$(expect_wake 1800 0))" "$W/run/out"
setup "{\"outcome\": {\"$A\": \"succeeded\"}, \"coverage\": [\"$A|amd64|vless|10\", \"$B|arm64|hysteria2,vless|10\"]}"
NODE_PILOT_IDS="$A $B" run 0 "l 设了固定试点：第 1 步是试点的第一台" round-start
check "l 第 1 步是 A" grep -qx "round wave 1 $A" "$W/run/events.log"
setup "{\"outcome\": {\"$A\": \"succeeded\", \"$B\": \"succeeded\"}, \"coverage\": [\"$B|arm64|vless|10\"]}"
run 0 "l2 --retry：原因经标准输入传上去、开轮带 --retry" round-start --retry '重放证明是误判'
check "l2 原因传到面板机" grep -qx "retry-reason 重放证明是误判" "$W/run/events.log"
check "l2 开轮带 --retry" grep -q "^round start T-test-thread --retry" "$W/run/events.log"
setup "{\"lease_rc\": 6, \"marker_in\": 300, \"coverage\": [\"$A|amd64|vless|10\"]}"
run 6 "m 面板在升级：忙，不升" round-start && check "m 没发起升级" no_upgrade
check "m 忙时给出标记到期后一分钟的时刻" grep -qxE "node-upgrade: 下一步：($(expect_wake 240 0)|$(expect_wake 300 0))" "$W/run/out"
setup "{\"lease_rc\": 6, \"status_rc\": 1, \"coverage\": [\"$A|amd64|vless|10\"]}"
run 6 "m 忙且读不出状态：仍退 6、给出时刻" round-start && check "m2 没发起升级" no_upgrade
check "m2 给出 11 分钟内的时刻" grep -qxE "node-upgrade: 下一步：($(expect_wake 0 0)|$(expect_wake 60 0))" "$W/run/out"
setup "{\"start_rc\": 7, \"coverage\": [\"$A|amd64|vless|10\"]}"
run 7 "m 取样不够：开轮退 7，不升" round-start && check "m 没发起升级" no_upgrade
setup "{\"wave_rc\": 7, \"coverage\": [\"$A|amd64|vless|10\"]}"
run 7 "m 第 1 步记不下（基线不够）：退 7，不升" round-start && check "m 没发起升级" no_upgrade
check "m 放掉变更标记、收掉空轮" bash -c 'grep -qx "round unlease" "$0" && grep -qx "round end ok" "$0"' "$W/run/events.log"
setup "{\"round_active\": true, \"gate\": \"bad\", \"gate_bad\": \"$A\", \"rollback_id\": \"$A\"}"
run 0 "n round-stop：退回判坏的那台、记失败" round-stop
check "n 上了节点机退回" grep -qx node-rollback "$W/run/events.log"
check "n 收轮记失败与原因" grep -q "^round end failed" "$W/run/events.log"
setup "{\"round_active\": true, \"gate\": \"bad\", \"gate_bad\": \"$A\"}"
run 3 "n round-next 遇到判坏：不开下一步" round-next && check "n 没发起升级" no_upgrade
setup "{\"round_active\": true, \"gate\": \"hold\"}"
run 3 "o round-next 遇到暂停：不开下一步、说要复核" round-next && check "o 没发起升级" no_upgrade
check "o 提示 round-resume" grep -q 'round-resume' "$W/run/out"
run 0 "o round-resume 交给面板机" round-resume $A
check "o 面板机收到 resume" grep -qx "round resume $A" "$W/run/events.log"
# 健康闸 paused 只在面板重启的那两分钟（面板守护期里照数绿灯）：不升，下一步 = 3 分钟后再加这一步还差的绿灯分钟，
# 不看变更标记还有多久（标记还有 40 分钟也一样）；第 3 步是升完满 24 小时的时刻
setup "{\"round_active\": true, \"gate\": \"paused\", \"green\": 35, \"marker_in\": 2400}"
run 0 "p2 面板正在重启、绿灯已满：不升、3 分钟后再看" round-next && check "p2 没发起升级" no_upgrade
check "p2 下一步 = 3 分钟后" grep -qxE "node-upgrade: 下一步：($(expect_wake 60 0)|$(expect_wake 120 0))" "$W/run/out"
setup "{\"round_active\": true, \"gate\": \"paused\", \"green\": 25, \"marker_in\": 2400}"
run 0 "p2 面板正在重启、绿灯还差 5 分钟" round-next
check "p2 下一步 = 3 分钟后再加 5 分钟" grep -qxE "node-upgrade: 下一步：($(expect_wake 60 5)|$(expect_wake 120 5))" "$W/run/out"
setup "{\"round_active\": true, \"gate\": \"paused\", \"wave\": 3, \"wave3_done\": $(( $(/bin/date +%s) - 3600 ))}"
run 0 "p2 第 3 步盯 24 小时时面板重启：不升" round-next && check "p2 第 3 步没发起升级" no_upgrade
check "p2 下一步 = 第 3 步升完满 24 小时" grep -qxE "node-upgrade: 下一步：($(expect_wake 82680 0)|$(expect_wake 82740 0))" "$W/run/out"
# round-status 打出没到期的变更标记（面板的变更没完时硬故障只暂停，值班看这一行在不在）；没有标记就不打
setup "{\"round_active\": true, \"marker_in\": 600}"
run 0 "p3 round-status：面板的变更标记在" round-status
check "p3 打出变更标记" grep -q '^变更标记：panel，最晚到 ' "$W/run/out"
setup "{\"round_active\": true}"
run 0 "p3 round-status：没有变更标记" round-status
check "p3 不打变更标记" bash -c '! grep -q "变更标记" "$0"' "$W/run/out"
setup "{\"round_active\": true, \"due\": \"$(( $(date +%s) + 600 ))\"}"
run 0 "p 没到点：不升、说几点" round-next && check "p 没发起升级" no_upgrade
check "p 给出下一步的时刻" grep -q 'node-upgrade: 下一步：' "$W/run/out"
setup "{\"round_active\": true, \"due\": \"1\", \"green\": 5}"
run 0 "p DUE_AT 已过但绿灯分钟不够：不升" round-next && check "p 绿灯不够没发起升级" no_upgrade
setup "{\"round_active\": true, \"due\": \"1\", \"green\": 30, \"gate_age\": 600}"
run 0 "p 健康闸 10 分钟没跑：不升" round-next && check "p 健康闸不新鲜没发起升级" no_upgrade
check "p 提示重新起定时器" grep -q '健康闸 3 分钟没跑' "$W/run/out"
setup "{\"round_active\": true, \"old_round\": true}"
run 3 "p 上一版开的轮次：要先收掉" round-next && check "p 旧轮次没发起升级" no_upgrade
setup "{\"round_active\": true, \"due\": \"1\", \"green\": 30, \"wave1_ids\": \"$C\", \"outcome\": {\"$A\": \"succeeded\"}}"
run 0 "p 到点：开第 2 步，合计到一成（3 台里 1 台已升，再升 1 台）" round-next
check "p 第 2 步只有一台" bash -c 'grep -q "^round wave 2 [0-9a-f-]*$" "$0"' "$W/run/events.log"
check "p 第 2 步升完给出下一步：31 分钟后" grep -qxE "node-upgrade: 下一步：($(expect_wake 1740 0)|$(expect_wake 1800 0))" "$W/run/out"
# r 本检出比面板机上的 node-round.sh 旧（12-10 定时器的 tick 被旧脚本覆盖）：不换、不调，退 1 说要先更新检出
setup '{"tool_newer": true}'
run 1 "r 检出比面板机上的旧：round-status 拒绝" round-status
check "r 没调 node-round.sh" bash -c '! grep -q "^round" "$0"' "$W/run/events.log"
check "r 说要先更新检出" grep -q '先更新本检出' "$W/run/out"
setup '{}'
run 0 "r 检出不旧：传进暂存、持锁换上、再调" round-status
check "r 顺序是传进暂存、持锁换上、调" bash -c 'grep -o "^scp\|^push-commit\|^round status" "$0" | tr "\n" , | grep -qx "scp,push-commit,round status,"' "$W/run/events.log"
# 第 3 步每个权限组留一台在线的旧版过晚高峰。P1 只有 A，P2 有 A、B，P3 有 B、C（C 在线、旧版、不在这一步，已顾到）：
# 留 A 一台就顾到 P1、P2（挑能顾到最多组的，不是 id 最小的那台就完事），第 3 步只升 B
setup "{\"round_active\": true, \"due\": \"1\", \"green\": 30, \"wave\": 2, \"outcome\": {\"$B\": \"succeeded\"},
  \"pools\": [\"p1|$A\", \"p2|$B\", \"p2|$A\", \"p3|$B\", \"p3|$C\"]}"
run 0 "q 第 3 步：每个权限组留一台旧版" round-next
check "q 第 3 步只升 B" grep -qx "round wave 3 $B" "$W/run/events.log"
check "q 说留了 A" grep -q '留 1 台旧版过晚高峰.*s-a' "$W/run/out"
check "q 第 3 步升完给出下一步：24 小时后" grep -qxE "node-upgrade: 下一步：($(expect_wake 86340 0)|$(expect_wake 86400 0))" "$W/run/out"
setup "{\"round_active\": true, \"due\": \"1\", \"green\": 30, \"wave\": 2, \"outcome\": {\"$A\": \"succeeded\"},
  \"pools\": [\"p1|$A\", \"p1|$B\", \"p2|$B\"]}"
run 0 "q 一台顾两组：留 B（顾到 P1、P2），升 A" round-next
check "q 第 3 步只升 A" grep -qx "round wave 3 $A" "$W/run/events.log"
setup "{\"round_active\": true, \"due\": \"1\", \"green\": 30, \"wave\": 2, \"pools\": [\"p1|$A\", \"p2|$B\"]}"
run 3 "q 全被留下：不升、交人" round-next && check "q 全留下没发起升级" no_upgrade
setup "{\"round_active\": true, \"due\": \"1\", \"green\": 30, \"wave\": 2, \"pools_error\": true}"
run 1 "q 读权限组的查询出错：不升（不能当成没有权限组而全升）" round-next && check "q 查询出错没发起升级" no_upgrade
setup "{\"round_active\": true, \"due\": \"1\", \"wave\": 3, \"outcome\": {\"$A\": \"succeeded\", \"$B\": \"succeeded\"}}"
run 0 "q 第 3 步盯满 24 小时：升留下的（第 4 步）" round-next
check "q 第 4 步升 A、B" grep -qx "round wave 4 $A $B" "$W/run/events.log"
check "q 第 4 步不收轮" bash -c '! grep -q "^round end" "$0"' "$W/run/events.log"
setup "{\"round_active\": true, \"due\": \"1\", \"wave\": 3}"
jq '.servers |= map(.upgrade.available = false)' "$W/run/state.json" >"$W/run/s.tmp" && mv "$W/run/s.tmp" "$W/run/state.json"
run 0 "q 第 3 步盯满、没有留下的：收轮" round-next
check "q 没有留下的收轮 ok" grep -qx "round end ok" "$W/run/events.log"
setup "{\"round_active\": true, \"due\": \"1\", \"green\": 30, \"wave\": 4}"
run 0 "q 第 4 步绿满：收轮" round-next
check "q 第 4 步之后收轮 ok" grep -qx "round end ok" "$W/run/events.log"
check "q 第 4 步之后不再升" no_upgrade

[ "$FAILED" = 0 ] && echo "node-upgrade_test: 全部通过" || { echo "node-upgrade_test: 有失败"; exit 1; }
