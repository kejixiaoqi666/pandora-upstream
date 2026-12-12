#!/usr/bin/env bash
# node-upgrade.sh 的契约用例：假 ssh（扮面板机上的后台接口、server_instance_upgrades，与节点机），不连生产。
# 管：登不进后台（两步验证、人机验证）停下不发起；口令只走标准输入且转义正确、用完登出；rollback 先经通道退回、退不了再装回 .prev；
# 轮次子命令只在面板机上调 node-round.sh；各自的退出码。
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
            print("GATE_VERDICT=%s\nGATE_BAD=%s\nGATE_DUE_AT=%s\nGATE_AT=%d\nGATE_PROBLEMS=%s" % (sc.get("gate", "ok"), sc.get("gate_bad", ""), sc.get("due", ""), int(time.time()) - sc.get("gate_age", 0), sc.get("problems", "x")))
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
if cmd.startswith("cat >") and ".note" in cmd:
    event("note-text " + sys.stdin.read()); sys.exit(0)
if cmd.startswith("install -d"):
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
printf '#!/bin/sh\necho "scp $*" >>"$FAKE_DIR/events.log"\n' >"$W/bin/scp"
chmod 0755 "$W/bin/ssh" "$W/bin/scp"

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
  FAKE_DIR="$W/run" PATH="$W/bin:$PATH" AMP_CURRENT_THREAD_ID=T-test-thread PANDORA_NODE_UPGRADE_STATE="$W/run/st" \
    PANDORA_NODE_UPGRADE_POLL=0 PANDORA_NODE_UPGRADE_WAIT=5 \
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
no_revert() { ! events | grep -q '^revert'; }
logged_out() { events | grep -q '^logout pandora_admin_rt=sid\.0\.'; }

setup '{"login": "2fa"}'
run 4 "a 两步验证：停下" rollback $A && check "a 没发起退回" no_revert
check "a 输出说清楚" grep -q '两步验证' "$W/run/out"

setup '{"login": "captcha"}'
run 4 "b 人机验证：停下" rollback $A && check "b 没发起退回" no_revert
check "b 输出说清楚" grep -q '人机验证' "$W/run/out"

setup "{\"rollback_id\": \"$A\"}"
run 0 "k rollback 装回 .prev 并以旧版连上" rollback $A
check "k 上了节点机" grep -qx node-rollback "$W/run/events.log"
check "k 节点口令不在命令行参数里" bash -c '! grep -q node-pass "$0"' "$W/run/argv.log"
check "k 后台口令经配置转义后原样到达" bash -c '! grep -q password-garbled "$0"' "$W/run/events.log"
check "k 后台口令不在任何命令行参数里" bash -c '! grep -q "pa.ss" "$0"' "$W/run/argv.log"
check "k 用完登出" logged_out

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

# 轮次：面板机上的 node-round.sh 自己推进（开步、下发、收轮），这里只有手动开轮、停轮、解除暂停、看状态
setup '{}'
run 0 "l round-start：只在面板机上开轮，不登录、不下发" round-start
check "l 开轮记下本线程" grep -qx "round start T-test-thread" "$W/run/events.log"
check "l 没登录后台、没发起升级" bash -c '! grep -q "^login\|^upgrade\|^round lease\|^round wave" "$0"' "$W/run/events.log"
setup '{}'
run 0 "l2 --retry：原因经标准输入传上去、开轮带 --retry" round-start --retry '重放证明是误判'
check "l2 原因传到面板机" grep -qx "retry-reason 重放证明是误判" "$W/run/events.log"
check "l2 开轮带 --retry" grep -q "^round start T-test-thread --retry" "$W/run/events.log"
setup '{"round_active": true}'
run 1 "l3 已有一轮：不再开" round-start && check "l3 没开轮" bash -c '! grep -q "^round start" "$0"' "$W/run/events.log"
setup '{"start_rc": 7}'
run 7 "m 取样不够：开轮退 7" round-start
setup "{\"round_active\": true, \"gate\": \"bad\", \"gate_bad\": \"$A\", \"rollback_id\": \"$A\", \"problems\": \"示例机：升后连着两次'不通'\"}"
run 0 "n round-stop：退回判坏的那台、记失败" round-stop
check "n 上了节点机退回" grep -qx node-rollback "$W/run/events.log"
check "n 收轮记失败与原因（中文原样，单引号去掉）" grep -qxF "round end failed '示例机：升后连着两次不通'" "$W/run/events.log"
setup "{\"round_active\": true, \"gate\": \"hold\"}"
run 3 "o round-status 遇到暂停：说要复核" round-status
check "o 提示 round-resume" grep -q 'round-resume' "$W/run/out"
run 0 "o round-resume 交给面板机" round-resume $A
check "o 面板机收到 resume" grep -qx "round resume $A" "$W/run/events.log"
run 0 "o2 round-resume --note：复核结论记进这一轮再解除" round-resume --note '不归开发：对照组一起掉' $A
check "o2 结论经标准输入传上去、先记再 resume" bash -c 'grep -qx "note-text 不归开发：对照组一起掉" "$0" && grep -n "^round note\|^round resume" "$0" | tail -n 2 | head -n 1 | grep -q "round note"' "$W/run/events.log"
# round-status 打出没到期的变更标记（面板的变更没完时硬故障只暂停，值班看这一行在不在）；没有标记就不打
setup "{\"round_active\": true, \"marker_in\": 600}"
run 0 "p3 round-status：面板的变更标记在" round-status
check "p3 打出变更标记" grep -q '^变更标记：panel，最晚到 ' "$W/run/out"
setup "{\"round_active\": true}"
run 0 "p3 round-status：没有变更标记" round-status
check "p3 不打变更标记" bash -c '! grep -q "变更标记" "$0"' "$W/run/out"
# r 本检出比面板机上的 node-round.sh 旧（12-10 定时器的 tick 被旧脚本覆盖）：不换、不调，退 1 说要先更新检出
setup '{"tool_newer": true}'
run 1 "r 检出比面板机上的旧：round-status 拒绝" round-status
check "r 没调 node-round.sh" bash -c '! grep -q "^round" "$0"' "$W/run/events.log"
check "r 说要先更新检出" grep -q '先更新本检出' "$W/run/out"
setup '{}'
run 0 "r 检出不旧：传进暂存、持锁换上、再调" round-status
check "r 顺序是传进暂存、持锁换上、调" bash -c 'grep -o "^scp\|^push-commit\|^round status" "$0" | tr "\n" , | grep -qx "scp,push-commit,round status,"' "$W/run/events.log"

[ "$FAILED" = 0 ] && echo "node-upgrade_test: 全部通过" || { echo "node-upgrade_test: 有失败"; exit 1; }
