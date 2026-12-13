#!/usr/bin/env bash
# node-gate-replay.sh 的契约用例：造 10 小时虚构的「正常」取样（6 台服务器，每分钟在线用户、连接、发送随机起落 ±30%，
# 其中一台是一个 id 下两台机器交替上报、发送速率一直算不出；另有一台一直离线；第 3 个钟头里 15 分钟没取样，那一次开轮基线只有一半），
# 拿现在的 node-round.sh 重放应没有误报（样本不到 7 天，退出码 2）：离线的不挑（真开轮只挑在线的），开轮不要求攒满基线，取样有空档的那次照样开、不误报；
# 拿一版过敏的健康闸（掉到对照组的 95% 以下、连续 1 分钟就暂停）重放应报误报（退出码 1）并列出来。
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
NR="${NODE_ROUND_SH:-$HERE/node-round.sh}"
W="$(mktemp -d)"
trap 'rm -rf -- "$W"' EXIT
fail() { printf 'node-gate-replay test: FAIL %s\n' "$*" >&2; [ ! -f "$W/out" ] || tail -n 20 "$W/out" >&2; exit 1; }
mkdir -p "$W/samples"
t0=$(( ($(date +%s) / 3600 - 20) * 3600 ))
awk -v t0="$t0" 'BEGIN {
  srand(1)
  for (m = 0; m < 600; m++) {
    t = t0 + m * 60; h = int(t / 3600)
    if (m >= 195 && m < 210) continue
    printf "%d\t0190a0b1-0000-7000-8000-000000000000\t0\t0\t0\t-\t-\t0\n", t > ("'"$W"'/samples/h" h ".tsv")
    for (s = 1; s <= 6; s++) {
      id = sprintf("0190a0b1-0000-7000-8000-%012d", s)
      u = int(100 * s * (0.7 + 0.6 * rand())); c = int(500 * s * (0.7 + 0.6 * rand())); x = int(1000000 * s * (0.7 + 0.6 * rand()))
      if (s == 6) x = "-"
      printf "%d\t%s\t1\t2\t%d\t%d\t%s\t%d\n", t, id, u, c, x, (s == 6 ? 2 : 1) > ("'"$W"'/samples/h" h ".tsv")
    }
  }
}'
run() { local rc=0; REPLAY_EVERY_HOURS=3 REPLAY_GROUP=2 REPLAY_MINUTES=30 bash "$HERE/node-gate-replay.sh" "$1" "$W/samples" >"$W/out" 2>&1 || rc=$?; echo "$rc"; }

[ "$(run "$NR")" = 2 ] && grep -q '不到 7 天' "$W/out" && grep -q '假装开了 3 次轮' "$W/out" && ! grep -q '^跳过' "$W/out" \
  || fail "现在的健康闸在正常数据上不该误报（不到 7 天退 2）：$(cat "$W/out")"
sed 's/r < 0\.5 \* ctl\[w, m\]/r < 0.95 * ctl[w, m]/; s/SOFT_STRIKES=10/SOFT_STRIKES=1/' "$NR" >"$W/touchy.sh"
grep -q '0.95 \* ctl' "$W/touchy.sh" || fail '没改出过敏的健康闸（node-round.sh 的判据换了写法？）'
[ "$(run "$W/touchy.sh")" = 1 ] && grep -q '误报' "$W/out" && grep -q 'hold' "$W/out" \
  || fail "过敏的健康闸应报误报：$(cat "$W/out")"
rc=0; bash "$HERE/node-gate-replay.sh" "$NR" "$W/nope" >/dev/null 2>&1 || rc=$?
[ "$rc" = 64 ] || fail "参数不对应退 64，实际 $rc"
printf 'node-gate-replay test: PASS\n'
