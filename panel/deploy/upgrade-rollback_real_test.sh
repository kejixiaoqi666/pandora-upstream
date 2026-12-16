#!/usr/bin/env bash
# 真机回滚演练：在一台一次性的 Linux 机器（GitHub runner）上，用真的 install.sh、systemd、PostgreSQL 18、Redis，
# 走一遍「装新版 → 出事 → upgrade.sh 自动回滚」，证明 upgrade_rollback_mock_test.sh 在桩上证明的东西在真机上也成立。
# 会装系统包、建用户、写 /opt/pandora 与 /etc/pandora：只在一次性的机器上跑，不在开发机、面板机上跑。
#
#   bash upgrade-rollback_real_test.sh build <工作目录>                 不要 root：从当前源码编出各个版本的程序
#   sudo bash upgrade-rollback_real_test.sh run <工作目录> <v1.tar.gz>  要 root：真装、真出事、真回滚
# 两步末尾可加同一个场景组 install 或 upgrade；不加就构建并跑全套。
#
# v1 是一个已发布的 Release 包（生产跑的就是这种包，release.yml 出的），旁边要有 <包>.sha256。
# 别的版本都由 v1 的包改出来：程序换成当前源码编的，deploy/ 下有同名源码的脚本换成当前源码的，重写清单与 SHA256SUMS。
# 当前源码之上加两条只给演练用的迁移（D1、D2，只在工作目录的源码副本里，不进仓库）：
#   good     当前源码 + D1，健康
#   broken   good 的源码，serve 与 worker 一起来就退出（新版起不来）
#   upbroken 当前源码 + D1 + D2，同样起不来；install 记录与 good 相同，走 upgrade
#   late     good 的源码，serve 与 worker 起来 75 秒后退出（观察窗口之后才出事）；同样走 upgrade
#   uplate   upbroken 的源码（带 D2），起来 75 秒后退出：新版就绪过、加过迁移才出事
#   upslow   当前源码 + D1 + D2'（建表后 pg_sleep 60 秒），健康：给「迁移中途断电」留出时间
# 场景，每一步核程序版本、库里迁移号、两个服务、两个 readyz、upgrade.sh 的退出码与结论行：
#   0 首装 v1（发布包自己的 install.sh），健康
#   A install broken：新版 install.sh 健康检查不过 → 自动退掉 D1、跑 v1 的 install.sh → 回到 v1，退出码 2
#   B install good：成功，退出码 0（守护期也盯完）；当前源码的单元给出的本机运维套接字权限对、只有 root 与面板账号用得了
#   C upgrade upbroken：起服务后不健康 → 自动退掉 D2、换回 good → 回到 good，退出码 2
#   D upgrade late：观察窗口过了、守护期里崩溃重启 → 没有新迁移，回滚不丢数据 → 自动换回 good，退出码 2
#   F upgrade upslow，迁移跑到一半整组进程 kill -9、PG 重启（断电）：两个服务停着、不开机自启、续做记录在 →
#     upgrade.sh resume 回到 good（迁移 D1）、恢复开机自启、删续做记录，退出码 2
#   E upgrade uplate：新版就绪过、带 D2，守护期里才崩 → 回滚要退迁移会丢数据 → 不退、新版留着，冻结 rollback-failed，退出码 3
# 每次回滚都冻结（rolled-back），下一个场景带冻结号（PANDORA_UPGRADE_UNFREEZE，生产由 deploy.sh freeze-clear 核证据后给）放行；
# B 之前先不带，核冻结中 install 新版本被拒（退出码 11）、什么都没动
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd -P)"
REPO="$(cd "$HERE/../.." && pwd -P)"

say() { printf '\n==> %s\n' "$*"; }
fail() { printf 'upgrade-rollback real: FAIL %s\n' "$*" >&2; exit 1; }

# ---- build：不要 root
cmd_build() {
  local W="$1" suite="${2-all}" src max d1 d2
  case "$suite" in all|install|upgrade) ;; *) fail "未知场景组：$suite" ;; esac
  mkdir -p "$W/bin"
  rm -f "$W/drill.env"
  src="$W/src"
  rm -rf "$src"; mkdir -p "$src"
  # 只拷 panel 与它的 go.mod 依赖到的目录（nodeapi 等），不动仓库本身
  (cd "$REPO" && git ls-files -z panel nodeapi proto | tar --null -T - -cf -) | tar -xf - -C "$src"
  max="$(ls "$src/panel/db/migrations" | sed -n 's/^\([0-9]\{5\}\)_.*\.sql$/\1/p' | sort | tail -n 1)"
  d1="$(printf '%05d' $((10#$max + 1)))"; d2="$(printf '%05d' $((10#$max + 2)))"
  # 只给演练用的两条迁移：各建一张空表，Down 删掉
  printf -- '-- +goose Up\nCREATE TABLE drill_probe_one (id int PRIMARY KEY);\n-- +goose Down\nDROP TABLE drill_probe_one;\n' \
    >"$src/panel/db/migrations/${d1}_drill_probe_one.sql"
  build_bin() { # <名字> <崩溃前的秒数，空 = 不崩>
    local out="$W/bin/pandora-$1" crash="$src/panel/internal/app/zz_drill_crash.go"
    rm -f -- "$crash"
    if [ -n "$2" ]; then
      cat >"$crash" <<EOF
package app

import (
	"os"
	"time"
)

// 只给真机回滚演练：serve 与 worker 起来 $2 秒后退出（0 = 一起来就退出），别的子命令照常
func init() {
	for _, a := range os.Args[1:] {
		if a == "serve" || a == "worker" {
			go func() {
				time.Sleep($2 * time.Second)
				os.Stderr.WriteString("drill-crash: " + a + " exits as designed\n")
				os.Exit(1)
			}()
			return
		}
	}
}
EOF
    fi
    # 同发布包去掉调试信息，避免每个故障版本重复生成、复制与校验这部分内容。
    (cd "$src/panel" && CGO_ENABLED=0 GOFLAGS='' go build -mod=readonly -ldflags='-s -w' -o "$out" ./cmd/pandora)
    rm -f -- "$crash"
    printf '%s ' "$1"; "$out" migrate manifest | tail -n 1
  }
  build_bin good ""
  if [ "$suite" != upgrade ]; then build_bin broken 0; fi
  if [ "$suite" != install ]; then build_bin late 75; fi
  printf -- '-- +goose Up\nCREATE TABLE drill_probe_two (id int PRIMARY KEY);\n-- +goose Down\nDROP TABLE drill_probe_two;\n' \
    >"$src/panel/db/migrations/${d2}_drill_probe_two.sql"
  if [ "$suite" != install ]; then build_bin upbroken 0; fi
  if [ "$suite" != upgrade ]; then
    build_bin uplate 75
    printf -- '-- +goose Up\nCREATE TABLE drill_probe_two (id int PRIMARY KEY);\nSELECT pg_sleep(60);\n-- +goose Down\nDROP TABLE drill_probe_two;\n' \
      >"$src/panel/db/migrations/${d2}_drill_probe_two.sql"
    build_bin upslow ""
  fi
  printf 'D1=%s\nD2=%s\nsuite=%s\n' "$((10#$d1))" "$((10#$d2))" "$suite" >"$W/drill.env"
}

# ---- run：要 root
# 发布目录与它的上级都要归 root、别人写不了（install.sh 核）：runner 上的 /opt 别人可写，放 /var/lib 下
TREES=/var/lib/pandora-drill
SB_OUT=""
# make_tree <名字> <程序> <版本号> <底包目录>：底包拷一份，换程序与 deploy 下有源码的脚本，重写清单、release.env 与 SHA256SUMS
make_tree() {
  local name="$1" bin="$2" ver="$3" base="$4" t f rel
  t="$TREES/$name"
  rm -rf "$t"; cp -a "$base" "$t"
  install -m 0755 "$bin" "$t/bin/pandora"
  if [ "$base" = "$V1" ]; then
    # v1 → 新版：deploy 下与源码同名的文件换成当前源码（install.sh、单元等），新版的安装器就是当前源码的
    while IFS= read -r f; do
      rel="${f#"$t"/deploy/}"
      [ ! -f "$REPO/panel/deploy/$rel" ] || install -m "$(stat -c %a "$f")" "$REPO/panel/deploy/$rel" "$f"
    done < <(find "$t/deploy" -type f)
    # 底包之后才加进发布包的脚本（build-release.sh 的 release_scripts，如 error-groups.sh）：新版的包里也要有，
    # 不然新版 install.sh 在起服务之前就因「发布目录缺少」退出
    for f in $(sed -n '/^release_scripts=(/,/^)/p' "$REPO/panel/deploy/build-release.sh" | sed '1d;$d'); do
      [ -f "$t/deploy/$f" ] || install -m 0755 "$REPO/panel/deploy/$f" "$t/deploy/$f"
    done
    # 节点轮次脚本与来历（build-release.sh 从 .agents/skills/prod-ops 拷，写 node-round.src）：同上，新版 install.sh 要求它们在
    [ -f "$t/deploy/node-round.sh" ] || install -m 0755 "$REPO/.agents/skills/prod-ops/node-round.sh" "$t/deploy/node-round.sh"
    [ -f "$t/deploy/node-round.src" ] || printf '0 - %s\n' "$(sha256sum "$t/deploy/node-round.sh" | cut -c1-64)" >"$t/deploy/node-round.src"
    # 同理，底包之后才加的 systemd 单元（release_units，如 pandora-upgrade-resume.service）：新版 install.sh 要求它们都在
    for f in $(sed -n '/^release_units=(/,/^)/p' "$REPO/panel/deploy/build-release.sh" | sed '1d;$d'); do
      [ -f "$t/deploy/systemd/$f" ] || install -m 0644 "$REPO/panel/deploy/systemd/$f" "$t/deploy/systemd/$f"
    done
  fi
  "$t/bin/pandora" migrate manifest >"$t/deploy/MIGRATE-MANIFEST"
  printf 'PANDORA_RELEASE_VERSION=%s\n' "$ver" >"$t/deploy/release-artifact.env"
  (cd "$t" && find bin deploy geoip pdnd-dist -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum >SHA256SUMS)
  chown -R root:root "$t"; chmod -R go-w "$t"
  SB_OUT="$t"
}

ver_now() { sed -n 's/^PANDORA_RELEASE_VERSION=//p' /opt/pandora/release.env; }
db_now() {
  PGOPTIONS='-c default_transaction_read_only=on' PANDORA_DEPLOY_ENV=/etc/pandora/deploy.env /opt/pandora/deploy/psql.sh -X -qtA \
    -c 'SELECT COALESCE(max(version_id), 0) FROM goose_db_version WHERE is_applied'
}
healthy() {
  local s u
  for s in pandora-serve pandora-worker; do systemctl is-active --quiet "$s" || return 1; done
  for u in http://127.0.0.1:9000/readyz http://127.0.0.1:9001/readyz; do
    [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$u")" = 200 ] || return 1
  done
}
# expect <场景> <版本> <程序> <迁移号>：等到健康（最多 60 秒），核版本、装着的程序逐字节相同、迁移号
expect() {
  local i
  for i in $(seq 1 30); do healthy && break; sleep 2; done
  healthy || { journalctl -u pandora-serve -n 30 --no-pager || true; fail "$1：服务不健康"; }
  [ "$(ver_now)" = "$2" ] || fail "$1：装着的是 $(ver_now)，应是 $2"
  cmp -s /opt/pandora/bin/pandora "$3" || fail "$1：装着的程序不是 $3"
  [ "$(db_now)" = "$4" ] || fail "$1：库里迁移是 $(db_now)，应是 $4"
  printf 'PASS %s：%s（程序逐字节相同），迁移 %s，两个服务与 readyz 健康\n' "$1" "$2" "$4"
}
# ops_socket <场景>：当前源码的服务单元在真 systemd 下给出本机运维套接字（pandora fleet 用，不登录，权限就是它的鉴权）：
# 目录 0750、文件 0600、都归面板账号；root 用得了；别的账号（含巡检只读账号）连不上。只在装着当前源码的单元时核（good）
ops_socket() {
  local sock=/run/pandora/ops.sock got u
  got="$(stat -c '%a %U:%G' /run/pandora 2>&1)" || true
  [ "$got" = '750 pandora:pandora' ] || fail "$1：/run/pandora 应是 750 pandora:pandora，实际 $got"
  got="$(stat -c '%F %a %U:%G' "$sock" 2>&1)" || true
  [ "$got" = 'socket 600 pandora:pandora' ] || fail "$1：$sock 应是 socket 600 pandora:pandora，实际 $got"
  /opt/pandora/bin/pandora fleet servers >/dev/null || fail "$1：root 用不了 pandora fleet servers"
  for u in nobody pandora-ro; do
    id "$u" >/dev/null 2>&1 || { [ "$u" = nobody ] && fail "$1：这台机器没有 nobody 账号，核不了"; continue; }
    ! runuser -u "$u" -- curl -s -o /dev/null --max-time 3 --unix-socket "$sock" http://pandora/v1/servers \
      || fail "$1：账号 $u 连上了本机运维套接字"
  done
  printf 'PASS %s：本机运维套接字在，root 能用，别的账号连不上\n' "$1"
}
# 阶段证据：新版真的起来过、按设计崩了（崩溃代码往 journal 写的标记），upgrade.sh 日志里有这一行
crashed() {
  # grep 读完整份输入（不用 -q）：pipefail 下 -q 提前退出会让 journalctl 吃 SIGPIPE，找到了反被判成没找到
  journalctl -u pandora-serve -u pandora-worker --since "$SINCE" --no-pager -o cat | grep 'drill-crash: ' >/dev/null \
    || { journalctl -u pandora-serve -u pandora-worker --since "$SINCE" --no-pager -n 60 || true
         fail "$1：journal 里没有新版按设计崩溃的标记（故障不是出在新版起服务之后）"; }
}
STATE=/var/lib/pandora-upgrade
freeze_kv() { sed -n "s/^$1=//p" "$STATE/freeze" 2>/dev/null; }
# frozen <场景> <种类> <版本>：冻结记录在、种类与版本对
frozen() {
  [ "$(freeze_kv kind)" = "$2" ] && [ "$(freeze_kv version)" = "$3" ] \
    || { cat "$STATE/freeze" 2>/dev/null || true; fail "$1：冻结应是 $2 $3"; }
  printf 'PASS %s：冻结 %s %s\n' "$1" "$2" "$3"
}
has() { grep -qF -- "$2" "$LOGS/$1.log" || fail "$1：upgrade.sh 日志里没有「$2」"; }
# monitor_drill <场景> <期望退出码> <期望结论>：升级成功后真 systemd 里起了后台检测定时器；停掉它（不让它和这里抢），
# 每 10 秒手动跑一次同一条命令，直到它下结论（最多 4 分钟），核退出码与结论，日志在 <场景>.log 后面
monitor_drill() {
  local name="$1" want_rc="$2" want="$3" id rc=0 i log="$LOGS/$1.log"
  id="$(sed -n 's/^id=//p' "$STATE/monitor.env" 2>/dev/null)"
  [ -n "$id" ] && systemctl is-active --quiet "pandora-upgrade-monitor-$id.timer" \
    || fail "$name：升级成功后应起了后台检测定时器 pandora-upgrade-monitor-$id.timer"
  systemctl stop "pandora-upgrade-monitor-$id.timer"
  for i in $(seq 1 24); do
    sleep 10; rc=0
    bash "$UP" monitor "$id" >>"$log" 2>&1 || rc=$?
    [ "$rc" = 0 ] || break
  done
  printf '    %s 后台检测退出码 %s\n' "$name" "$rc" | tee -a "$LOGS/timing.txt"
  [ "$rc" = "$want_rc" ] || { tail -n 60 "$log"; fail "$name：后台检测退出码 $rc，应是 $want_rc"; }
  [ "$(tail -n 1 "$log" | sed 's/^.*结论：/结论：/')" = "结论：$want" ] || { tail -n 20 "$log"; fail "$name：最后一行不是「结论：$want」"; }
  grep -q '后台检测确认' "$log" || fail "$name：应是后台检测发现的"
}
# drill <场景> <期望退出码> <期望结论> <upgrade.sh 参数…>：跑一次 upgrade.sh，量用时，核退出码与最后一行结论
drill() {
  local name="$1" want_rc="$2" want="$3" rc=0 t0 log="$LOGS/$1.log"
  shift 3
  t0="$(date +%s)"; SINCE="$(date '+%Y-%m-%d %H:%M:%S')"
  "$@" >"$log" 2>&1 || rc=$?
  printf '    %s 用时 %s 秒，退出码 %s\n' "$name" "$(( $(date +%s) - t0 ))" "$rc" | tee -a "$LOGS/timing.txt"
  grep -E '^\[[^]]*\] (升级|install|回滚|已|守护|观察|结论|失败|migrate down)' "$log" | tail -n 12 | sed 's/^/    | /'
  [ "$rc" = "$want_rc" ] || { tail -n 60 "$log"
    journalctl -u pandora-backup -u pandora-serve -u pandora-worker --since "$SINCE" --no-pager -n 80 || true; fail "$name：upgrade.sh 退出码 $rc，应是 $want_rc"; }
  [ "$(tail -n 1 "$log" | sed 's/^.*结论：/结论：/')" = "结论：$want" ] || { tail -n 20 "$log"; fail "$name：最后一行不是「结论：$want」"; }
}

cmd_run() {
  local W="$1" pkg="$2" D1 D2 v1ver t0
  local suite="${3-all}" unlock=''
  case "$suite" in all|install|upgrade) ;; *) fail "未知场景组：$suite" ;; esac
  [ "$(id -u)" = 0 ] || fail "run 要 root"
  [ ! -e /opt/pandora ] || fail "/opt/pandora 已存在：只在一次性的机器上跑"
  grep -Fxq -e 'suite=all' -e "suite=$suite" "$W/drill.env" || fail "未完成场景组 $suite 的构建"
  D1="$(sed -n 's/^D1=//p' "$W/drill.env")"; D2="$(sed -n 's/^D2=//p' "$W/drill.env")"
  LOGS="$W/logs"; mkdir -p "$LOGS"; : >"$LOGS/timing.txt"
  t0="$(date +%s)"

  say "解开 v1 发布包并核 .sha256"
  (cd "$(dirname "$pkg")" && sha256sum --quiet --strict -c "$(basename "$pkg").sha256") || fail "v1 包的 .sha256 不对"
  install -d -m 0755 -o root -g root "$TREES"
  tar -xzf "$pkg" -C "$TREES" --no-same-owner
  V1="$(find "$TREES" -mindepth 1 -maxdepth 1 -type d -name 'pandora-panel_*' | head -n 1)"
  chown -R root:root "$V1"; chmod -R go-w "$V1"
  v1ver="$(sed -n 's/^PANDORA_RELEASE_VERSION=//p' "$V1/deploy/release-artifact.env")"
  local V1MAX
  V1MAX="$("$V1/bin/pandora" migrate manifest | awk 'END { print $1 + 0 }')"
  (( D1 > V1MAX )) || fail "演练迁移 D1=$D1 不比 v1 的最高号 $V1MAX 高"
  echo "v1 = $v1ver（迁移到 $V1MAX）；演练迁移 D1=$D1、D2=$D2"

  local GOOD BROKEN UPBROKEN LATE
  make_tree good "$W/bin/pandora-good" v9999.1.1 "$V1"; GOOD="$SB_OUT"
  local UPSLOW UPLATE
  if [ "$suite" != upgrade ]; then
    make_tree broken "$W/bin/pandora-broken" v9999.1.2 "$V1"; BROKEN="$SB_OUT"
    make_tree upslow "$W/bin/pandora-upslow" v9999.1.5 "$GOOD"; UPSLOW="$SB_OUT"
    make_tree uplate "$W/bin/pandora-uplate" v9999.1.6 "$GOOD"; UPLATE="$SB_OUT"
  fi
  if [ "$suite" != install ]; then
    make_tree upbroken "$W/bin/pandora-upbroken" v9999.1.3 "$GOOD"; UPBROKEN="$SB_OUT"
    make_tree late "$W/bin/pandora-late" v9999.1.4 "$GOOD"; LATE="$SB_OUT"
  fi
  # 当前源码的 upgrade.sh（生产上 deploy.sh 传上去的就是它），观察窗口缩短；守护期按场景给
  local UP="$REPO/panel/deploy/upgrade.sh"
  local ENVS=(PANDORA_UPGRADE_WATCH_SECONDS=30 PANDORA_UPGRADE_WATCH_INTERVAL=5 PANDORA_SKIP_NGINX=1)

  say "0 首装 v1（发布包自己的 install.sh；80/443 交给外部反向代理，不装 nginx）"
  local s=0 i0; i0="$(date +%s)"
  PANDORA_ASSUME_YES=1 PANDORA_SKIP_NGINX=1 PANDORA_PUBLIC_BASE_URL=https://panel.example.test \
    bash "$V1/deploy/install.sh" </dev/null >"$LOGS/0-install-v1.log" 2>&1 || s=$?
  printf '    0 首装用时 %s 秒，退出码 %s\n' "$(( $(date +%s) - i0 ))" "$s" | tee -a "$LOGS/timing.txt"
  [ "$s" = 0 ] || { tail -n 80 "$LOGS/0-install-v1.log"; fail "0：首装 v1 失败"; }
  expect '0 首装 v1' "$v1ver" "$V1/bin/pandora" "$V1MAX"
  # 升级前备份沿 /opt/pandora 逐级核「只有 root 能写」；机器本身的 /opt 不满足时在这里就说清，不等到 A 里备份失败
  (( (8#$(stat -c %a /opt/pandora) & 0022) == 0 )) \
    || { ls -ld /opt /opt/pandora; getfacl -p /opt /opt/pandora 2>/dev/null || true; fail "0：/opt/pandora 组或他人可写，这台机器的 /opt 与生产机不一样"; }

  # 两台都从 v1 真装到 good。安装组走 A/B0/B/F/E，升级组走 B/C/D；单机默认仍跑完整链。
  if [ "$suite" != upgrade ]; then
    say "A install 起不来的新版（带 D1）：应自动退掉 D1、装回 v1"
    drill A 2 已自动回滚 env "${ENVS[@]}" PANDORA_UPGRADE_MONITOR_SECONDS=0 PANDORA_UPGRADE_TREE="$BROKEN" PANDORA_UPGRADE_PREV_TREE="$V1" \
      bash "$UP" install
    crashed A; has A "migrate down --to $V1MAX（从 $D1）"
    expect 'A 自动回到 v1' "$v1ver" "$V1/bin/pandora" "$V1MAX"
    cmp -s "$V1/SHA256SUMS" /opt/pandora/install.sha256 || fail "A：安装记录应是 v1 的"
    frozen A rolled-back v9999.1.2

    say "B0 冻结中 install 新版本：拒绝，什么都不动"
    drill B0 11 冻结中 env "${ENVS[@]}" PANDORA_UPGRADE_TREE="$GOOD" PANDORA_UPGRADE_PREV_TREE="$V1" bash "$UP" install
    expect 'B0 冻结中没动' "$v1ver" "$V1/bin/pandora" "$V1MAX"
    unlock="$(freeze_kv id)"
  fi

  say "B install 健康的新版（带 D1）：两次稳定检查过了就成功"
  drill B 0 成功 env "${ENVS[@]}" PANDORA_UPGRADE_UNFREEZE="$unlock" PANDORA_UPGRADE_MONITOR_SECONDS=0 PANDORA_UPGRADE_TREE="$GOOD" PANDORA_UPGRADE_PREV_TREE="$V1" \
    bash "$UP" install
  expect 'B 装上 good' v9999.1.1 "$GOOD/bin/pandora" "$D1"
  ops_socket 'B 装上 good'
  [ ! -e "$STATE/freeze" ] || fail "B：放行后成功了，冻结记录应归档"

  unlock=''
  if [ "$suite" != install ]; then
    say "C upgrade 起不来的新版（带 D2）：应自动退掉 D2、换回 good"
    drill C 2 已自动回滚 env "${ENVS[@]}" PANDORA_UPGRADE_MONITOR_SECONDS=0 PANDORA_UPGRADE_TREE="$UPBROKEN" bash "$UP" upgrade
    crashed C; has C "migrate down --to $D1（从 $D2）"; has C '升级失败（起服务后90秒内不健康）'
    expect 'C 自动回到 good' v9999.1.1 "$GOOD/bin/pandora" "$D1"
    frozen C rolled-back v9999.1.3

    say "D upgrade 稳定检查之后才崩的新版（没有新迁移）：升级先成功，后台检测应自动换回 good"
    drill D 0 成功 env "${ENVS[@]}" PANDORA_UPGRADE_UNFREEZE="$(freeze_kv id)" PANDORA_UPGRADE_TREE="$LATE" bash "$UP" upgrade
    monitor_drill D 2 已自动回滚
    crashed D
    expect 'D 自动回到 good' v9999.1.1 "$GOOD/bin/pandora" "$D1"
    # 两次只换程序的自动回滚之后（服务被停、起了好几回），入口还在
    ops_socket 'D 自动回到 good'
    frozen D rolled-back v9999.1.4
    unlock="$(freeze_kv id)"
  fi

  if [ "$suite" != upgrade ]; then
    say "F upgrade 迁移跑到一半断电（整组进程 kill -9、PG 重启）：resume 应回到 good、恢复开机自启"
    local pid i
    SINCE="$(date '+%Y-%m-%d %H:%M:%S')"
    setsid env "${ENVS[@]}" PANDORA_UPGRADE_UNFREEZE="$unlock" PANDORA_UPGRADE_MONITOR_SECONDS=0 PANDORA_UPGRADE_TREE="$UPSLOW" \
      bash "$UP" upgrade >"$LOGS/F.log" 2>&1 &
    pid=$!
    for i in $(seq 1 120); do grep -q '\] migrate up$' "$LOGS/F.log" && break; sleep 1; done
    grep -q '\] migrate up$' "$LOGS/F.log" || { tail -n 40 "$LOGS/F.log"; fail "F：120 秒内没走到 migrate up"; }
    sleep 5
    kill -9 -- "-$pid" 2>/dev/null || fail "F：杀不掉升级进程组 $pid"
    wait "$pid" 2>/dev/null || true
    systemctl restart "$(systemctl list-units --plain --no-legend 'postgresql@*-main.service' | awk 'NR == 1 { print $1 }')"
    for i in $(seq 1 30); do db_now >/dev/null 2>&1 && break; sleep 2; done
    [ -f "$STATE/journal" ] || fail "F：被杀之后应留着续做记录"
    [ "$(sed -n 's/^step=//p' "$STATE/journal")" = swap ] || { cat "$STATE/journal"; fail "F：续做记录应停在 swap"; }
    ! systemctl is-active --quiet pandora-serve || fail "F：被杀在迁移里，serve 不该在跑"
    [ "$(systemctl is-enabled pandora-serve 2>/dev/null || true)" != enabled ] || fail "F：换版期间 serve 不该开机自启"
    [ "$(db_now)" = "$D1" ] || fail "F：断电后半截迁移应整个没生效（库里 $(db_now)，应是 $D1）"
    echo "    F 被杀时：程序 $(ver_now)、库 $(db_now)、续做记录 swap、两个服务停着且不开机自启"
    drill F 2 已自动回滚 env "${ENVS[@]}" bash "$UP" resume
    expect 'F 续做回到 good' v9999.1.1 "$GOOD/bin/pandora" "$D1"
    [ ! -e "$STATE/journal" ] || fail "F：续做做完应删掉续做记录"
    [ "$(systemctl is-enabled pandora-serve pandora-worker | sort -u)" = enabled ] || fail "F：续做做完应恢复开机自启"
    frozen F rolled-back v9999.1.5

    say "E upgrade 就绪过、带新迁移、稳定检查之后才崩：后台检测不退迁移，新版留着、冻结 rollback-failed"
    drill E 0 成功 env "${ENVS[@]}" PANDORA_UPGRADE_UNFREEZE="$(freeze_kv id)" PANDORA_UPGRADE_TREE="$UPLATE" bash "$UP" upgrade
    monitor_drill E 3 交运维
    crashed E
    ! grep -qF 'migrate down' "$LOGS/E.log" || fail "E：新版就绪过，不该退迁移"
    [ "$(ver_now)" = v9999.1.6 ] && cmp -s /opt/pandora/bin/pandora "$UPLATE/bin/pandora" || fail "E：新版应留着"
    [ "$(db_now)" = "$D2" ] || fail "E：库里迁移应留在 $D2（是 $(db_now)）"
    frozen E rollback-failed v9999.1.6
  fi

  printf '\n用时：\n'; cat "$LOGS/timing.txt"
  printf 'upgrade-rollback real: PASS（共 %s 秒）\n' "$(( $(date +%s) - t0 ))"
}

case "${1:-}" in
  build) [ $# -eq 2 ] || [ $# -eq 3 ] || fail "用法：build <工作目录> [install|upgrade|all]"; shift; cmd_build "$@" ;;
  run) [ $# -eq 3 ] || [ $# -eq 4 ] || fail "用法：run <工作目录> <v1.tar.gz> [install|upgrade|all]"; shift; cmd_run "$@" ;;
  *) sed -n '2,22p' "$0" >&2; exit 64 ;;
esac
