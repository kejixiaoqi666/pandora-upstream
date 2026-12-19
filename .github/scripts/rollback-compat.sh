#!/usr/bin/env bash
# 回滚兼容检查：生产在跑或即将在跑的程序（dev 推送与 release.yml 经 release-rollback.sh 传 release.sh predicted-base 的预测基准；不给时上一个已发布 Release），能不能跑在这一版迁移后的库上（RUNBOOK 第 21 章「只换程序的回滚」）。
# 过了，这一版出事时回滚只换回旧程序、不退迁移（upgrade.sh 读发布包里的 deploy/ROLLBACK-COMPAT）；
# 没过，就是这一版有旧程序扛不住的迁移（删列、改名、加没有缺省值的 NOT NULL、收紧约束、旧版收权脚本不认的新函数等），
# 要拆成两步（先发不再用旧列的代码，下一版再删），或经用户确认登记「这一版回滚要退库」（见下面 ROLLBACK-BREAKING）。
#
#   bash .github/scripts/rollback-compat.sh [基准标签]
#   ROLLBACK_CANDIDATE_BIN 可传已核验的旧包程序绝对路径，第 2 步和专项都用它（release.yml 两个架构各跑一遍）。
#
# 基准缺省是离 HEAD 最近的、是 HEAD 祖先的已发布（非草稿）Release，HEAD 自己身上的标签不算（与 release-gate.sh 同口径）；
# 要 gh 能读 Releases（GH_TOKEN）。还没有这样的 Release 就跳过。要完整历史与标签（checkout 的 fetch-depth: 0）。
#
# 做法与生产上回滚的顺序相同，库、Redis 都是一次性的容器：
#   1 新程序：pandora_owner 跑 migrate up，超级用户跑这一版的 configure-app-role.sql，pandora_app 起 serve 与 worker，
#     跑这一版的 e2e.sh 与小规模 node_smoke_e2e.sh 造数（新程序写下的行，旧程序要读得了）；
#   2 换旧程序：旧程序 migrate verify --upto 它自己的最高号（upgrade.sh 换回前问的同一句），超级用户跑旧版的
#     configure-app-role.sql（回滚换回的就是它），pandora_app 起旧 serve 与 worker，跑旧版自己的 auth_e2e.sh、e2e.sh、
#     admin_e2e.sh 与小规模 node_smoke_e2e.sh（旧程序配旧脚本，接口形状对得上），再跑这一版的 invariants.sql；
#     旧程序的日志里不许有 panic 与「列、表、函数不存在」「NOT NULL 违例」这几类 SQLSTATE；
#   3 再换回新程序（回滚之后修好再升）：起新 serve 与 worker，跑这一版的 e2e.sh 与 invariants.sql。
#   4 专项（Go 测试，另建一次性库）：新版真栈造数，候选程序接手同一笔业务，再换回新程序办完或重试，每段核对接口与库里的事实：
#     分销礼品卡（TestRollbackGiftCards）；钱的六条路径（TestRollbackMoneyPaths）：支付回调与履约只一次、余额支付扣款与分录、
#     取消后的迟到款、退款挂账与冲销重试、普通订阅归属与换链后旧链失效、节点授权付费段与准确退款。
#
# 登记：panel/db/ROLLBACK-BREAKING 的 base= 正是这个基准时，这一版回滚一律要退迁移，不跑检查。用在两种情况，都要用户确认：
# 检查没过、又确实拆不成两步；或检查过得了、但旧程序回滚期间不写新版要的记录，回到新版也补不上（如 00205 的付费段，
# RUNBOOK 第 10 章）。下一个 Release 发出去之后基准变了，这份登记自然失效，到时删掉。
#
# 结论在最后一行 `rollback-compat: <ok|broken|registered|skipped> <基准>`：
#   ok          退出 0
#   skipped     退出 0（没有基准）
#   registered  退出 0（登记了这个基准，没跑检查）
#   broken      退出 3：旧程序在新库上出错
#   起不来、编不过等别的错误退出别的非零码。
# 设了 ROLLBACK_COMPAT_OUT 时，往这个文件写一行 PANDORA_ROLLBACK_SWAP_FROM=<基准>，只有 ok 时才有值（release.yml 写进发布包）。
#
# 要 docker、go、python3、curl、openssl；不要本机的 psql（$PSQL 经 docker exec 进库）。
# 用户端、后台、节点 gRPC 用 127.0.0.1:9000 / 9001 / 9443（e2e 脚本的缺省），跑之前这几个端口要空着。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
ROOT="$PWD"

base_tag="${1:-}"
MARKER=panel/db/ROLLBACK-BREAKING

say() { printf '==> %s\n' "$*"; }
result() {
  if [ -n "${ROLLBACK_COMPAT_OUT:-}" ]; then
    local from=""
    [ "$1" != ok ] || from="$2"
    printf 'PANDORA_ROLLBACK_SWAP_FROM=%s\n' "$from" > "$ROLLBACK_COMPAT_OUT"
  fi
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '### 回滚兼容：%s（基准 %s）\n\n%s\n' "$1" "${2:--}" "${3:-}" >> "$GITHUB_STEP_SUMMARY"
  fi
  echo "rollback-compat: $1 ${2:--}"
}

if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
  echo "浅克隆：没有完整历史与标签，找不到基准。checkout 要 fetch-depth: 0" >&2
  exit 1
fi
head_commit="$(git rev-parse HEAD)"

if [ -z "$base_tag" ]; then
  repo="${GITHUB_REPOSITORY:-$(gh repo view --json nameWithOwner --jq .nameWithOwner)}"
  base=""
  # 读不到 Releases 不能当成「没有基准」放过（那样 dev 上没跑检查也是绿的）
  releases="$(gh api --paginate "repos/${repo}/releases?per_page=100" --jq '.[] | select(.draft | not) | .tag_name')" \
    || { echo "读不了 ${repo} 的 Releases（gh api 失败，GH_TOKEN？）" >&2; exit 1; }
  while read -r t; do
    [ -n "$t" ] || continue
    c="$(git rev-parse -q --verify "refs/tags/${t}^{commit}" 2>/dev/null)" || continue
    [ "$c" != "$head_commit" ] || continue
    git merge-base --is-ancestor "$c" "$head_commit" || continue
    if [ -z "$base" ] || git merge-base --is-ancestor "$base" "$c"; then base="$c"; base_tag="$t"; fi
  done <<<"$releases"
  if [ -z "$base_tag" ]; then
    result skipped "" "没有是 HEAD 祖先的已发布 Release，跳过。"
    exit 0
  fi
fi
git rev-parse -q --verify "refs/tags/${base_tag}^{commit}" >/dev/null || { echo "没有标签 $base_tag" >&2; exit 1; }
say "基准：$base_tag（$(git rev-parse --short "refs/tags/${base_tag}^{commit}")），被检查的：$(git rev-parse --short HEAD)"
registered=""
[ ! -f "$MARKER" ] || registered="$(sed -n 's/^base=//p' "$MARKER" | head -1)"
if [ "$registered" = "$base_tag" ]; then
  result registered "$base_tag" "$(printf '已在 %s 登记：这一版回滚要退迁移。\n\n%s' "$MARKER" "$(sed -n 's/^reason=//p' "$MARKER")")"
  exit 0
fi
[ -z "$registered" ] || echo "::notice::$MARKER 登记的是 $registered，基准已是 $base_tag：这份登记失效了，可以删掉"

T="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/rollback-compat.XXXXXX")"
PG_C="pandora-rbc-pg-$$"
REDIS_C="pandora-rbc-redis-$$"
PIDS=()
build_pid=""
cleanup() {
  local p
  for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
  docker rm -f "$PG_C" "$REDIS_C" >/dev/null 2>&1 || true
  # 容器或演练提前失败时，等编译退出再拆工作树，避免后台进程重建临时文件。
  if [[ -n $build_pid ]]; then wait "$build_pid" || true; fi
  git worktree remove --force "$T/base" >/dev/null 2>&1 || true
  if [ -n "${ROLLBACK_COMPAT_LOGS:-}" ]; then mkdir -p "$ROLLBACK_COMPAT_LOGS"; cp "$T"/logs/*.log "$ROLLBACK_COMPAT_LOGS"/ 2>/dev/null || true; fi
  rm -rf -- "$T"
}
trap cleanup EXIT
mkdir -p "$T/bin" "$T/logs"

if [[ -v ROLLBACK_CANDIDATE_BIN ]]; then
  [[ $ROLLBACK_CANDIDATE_BIN == /* && -f $ROLLBACK_CANDIDATE_BIN && -x $ROLLBACK_CANDIDATE_BIN ]] || {
    echo 'ROLLBACK_CANDIDATE_BIN 必须是可执行文件的绝对路径' >&2
    exit 1
  }
  say "旧程序用 $base_tag 已核验的发布包，仍编旧版 nodesim 并用旧版脚本"
  ln -s "$ROLLBACK_CANDIDATE_BIN" "$T/bin/pandora-old"
fi
say "取出 $base_tag 的源码，编译演练程序（CGO_ENABLED=0，-mod=readonly）"
git worktree add --quiet --detach "$T/base" "refs/tags/${base_tag}^{commit}"
build() { # <源码根> <后缀>
  # 两份工作树路径不同，去掉路径才能在本次检查内复用未变化的包。
  if [[ $2 == new || ! -v ROLLBACK_CANDIDATE_BIN ]]; then
    ( cd "$1/panel" && CGO_ENABLED=0 go build -trimpath -mod=readonly -o "$T/bin/pandora-$2" ./cmd/pandora )
  fi
  ( cd "$1/pdnd" && CGO_ENABLED=0 go build -trimpath -mod=readonly -o "$T/bin/nodesim-$2" ./release/nodesim )
}
(
  build "$ROOT" new
  build "$T/base" old
) &
build_pid=$!

say "起一次性 PostgreSQL 18 与 Redis 8"
rand() { openssl rand -hex 24; }
super_pw="$(rand)"; owner_pw="$(rand)"; app_pw="$(rand)"; redis_pw="$(rand)"
POSTGRES_PASSWORD="$super_pw" docker run -d --name "$PG_C" -e POSTGRES_PASSWORD -p 127.0.0.1::5432 postgres:18 >/dev/null
REDIS_PASSWORD="$redis_pw" docker run -d --name "$REDIS_C" -e REDIS_PASSWORD -p 127.0.0.1::6379 redis:8 \
  sh -c 'exec redis-server --requirepass "$REDIS_PASSWORD" --appendonly no' >/dev/null
for _ in $(seq 1 60); do
  docker exec "$PG_C" pg_isready -h 127.0.0.1 -U postgres -q 2>/dev/null && break
  sleep 1
done
docker exec "$PG_C" pg_isready -h 127.0.0.1 -U postgres -q || { echo "PostgreSQL 60 秒内没有就绪" >&2; exit 1; }
port() { docker inspect -f "{{(index (index .NetworkSettings.Ports \"$2/tcp\") 0).HostPort}}" "$1"; }
pg_port="$(port "$PG_C" 5432)"; redis_port="$(port "$REDIS_C" 6379)"

# 库名要带独立的 e2e 段（e2e 脚本的一次性库守卫）；角色与生产同形（bootstrap.sh roles）
DB=pandora_e2e
superpsql() { docker exec -i "$PG_C" psql -X -q -v ON_ERROR_STOP=1 -U postgres "$@"; }
OWNER_PW="$owner_pw" APP_PW="$app_pw" docker exec -i -e OWNER_PW -e APP_PW "$PG_C" \
  psql -X -q -v ON_ERROR_STOP=1 -U postgres -d postgres >/dev/null <<SQL
\getenv owner_password OWNER_PW
\getenv app_password APP_PW
CREATE ROLE pandora_owner LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE INHERIT PASSWORD :'owner_password';
CREATE ROLE pandora_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD :'app_password';
CREATE DATABASE $DB OWNER pandora_owner TEMPLATE template0 ENCODING 'UTF8';
GRANT SET ON PARAMETER session_replication_role TO pandora_owner;
SQL
superpsql -d "$DB" -c 'ALTER SCHEMA public OWNER TO pandora_owner' >/dev/null

wait "$build_pid"
say "容器和程序已就绪，演练期间只编译专项，三阶段结束后才使用相同端口跑测试"
CGO_ENABLED=0 go -C panel test -c -trimpath -mod=readonly -o "$T/bin/rollback.test" ./internal/app > "$T/compile.out" 2>&1 &
build_pid=$!

# e2e 脚本查库用 $PSQL：以超级用户进容器里的库（与 panel-newstack 的 e2e job 一样，脚本里有核对触发器、账本的查询）
PSQL="$T/psql.sh"
printf '#!/usr/bin/env bash\nexec docker exec -i %q psql -U postgres -d %q "$@"\n' "$PG_C" "$DB" > "$PSQL"
chmod +x "$PSQL"

# 与 panel-newstack.yml 的 e2e job 同一套环境；服务以运行角色 pandora_app 连库（生产就是这样，收权脚本的漏项会暴露）
export PANDORA_ENV=development
export PANDORA_DATABASE_URL="postgres://pandora_app:${app_pw}@127.0.0.1:${pg_port}/${DB}?sslmode=disable"
export PANDORA_DATABASE_MIGRATION_URL="postgres://pandora_owner:${owner_pw}@127.0.0.1:${pg_port}/${DB}?sslmode=disable"
export PANDORA_REDIS_URL="redis://:${redis_pw}@127.0.0.1:${redis_port}/0"
export PANDORA_SECRETS_MASTER_KEY; PANDORA_SECRETS_MASTER_KEY="$(openssl rand -base64 32)"
export PANDORA_AUTH_PUBLIC_JWT_SECRET; PANDORA_AUTH_PUBLIC_JWT_SECRET="$(openssl rand -base64 32)"
export PANDORA_AUTH_ADMIN_JWT_SECRET; PANDORA_AUTH_ADMIN_JWT_SECRET="$(openssl rand -base64 32)"
export PANDORA_GRPC_NODE_PUBLIC_HOST=127.0.0.1
export PANDORA_RATELIMIT_IP_PER_MIN=100000 PANDORA_RATELIMIT_AUTH_PER_MIN=100000
export PSQL ADMIN_EMAIL="admin-rbc@example.test"
export ADMIN_PASS; ADMIN_PASS="Rbc!Admin-$(openssl rand -hex 12)"
for v in AUTH_E2E E2E ADMIN_E2E NODE_SMOKE_E2E; do export "${v}_DISPOSABLE=YES_DELETE_FIXTURES"; done
# 节点冒烟缩小规模：这里只证明节点能接入、拿名单、上报，负载的判据由 panel-newstack 的 node-e2e 管
export SMOKE_USERS=20 SMOKE_SERVERS=2 SMOKE_SECONDS=12 SMOKE_ROUNDS=3
# 仍等两次上报加两秒余量；缩短模拟器上报周期，不减用户、轮数或负载时长。
export NODESIM_REPORT_INTERVAL=1s

grants() { # <configure-app-role.sql>
  superpsql -d "$DB" < "$1" > "$T/logs/grants.log" 2>&1 || { cat "$T/logs/grants.log" >&2; return 1; }
}
start() { # <new|old> <阶段名>
  local bin="$T/bin/pandora-$1"
  export SERVE_LOG="$T/logs/$2-serve.log" NODESIM="$T/bin/nodesim-$1"
  "$bin" serve > "$SERVE_LOG" 2>&1 & PIDS+=("$!")
  "$bin" worker > "$T/logs/$2-worker.log" 2>&1 & PIDS+=("$!")
  for _ in $(seq 1 60); do
    if curl -fsS --max-time 2 http://127.0.0.1:9000/readyz >/dev/null 2>&1 \
       && curl -fsS --max-time 2 http://127.0.0.1:9001/readyz >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  echo "$2：60 秒内 readyz 不是 200" >&2
  tail -40 "$SERVE_LOG" >&2
  return 1
}
stop() {
  local p
  for p in "${PIDS[@]}"; do kill -TERM "$p" 2>/dev/null || true; done
  for p in "${PIDS[@]}"; do wait "$p" 2>/dev/null || true; done
  PIDS=()
}
failed=()
run() { # <阶段名> <脚本路径>
  local name="$1:${2##*/}"
  echo "::group::$name"
  if bash "$2"; then echo "$name 通过"; else failed+=("$name"); echo "::error::$name 失败"; fi
  echo "::endgroup::"
}
invariants() {
  if "$PSQL" -X -v ON_ERROR_STOP=1 < panel/tests/invariants.sql > "$T/logs/$1-invariants.log" 2>&1; then
    echo "$1:invariants.sql 通过"
  else
    failed+=("$1:invariants.sql"); echo "::error::$1:invariants.sql 失败"; tail -30 "$T/logs/$1-invariants.log"
  fi
}

say "新程序：迁移、收权、造数"
"$T/bin/pandora-new" migrate up > "$T/logs/migrate.log" 2>&1 || { tail -30 "$T/logs/migrate.log" >&2; exit 1; }
grants panel/deploy/configure-app-role.sql
printf '%s\n' "$ADMIN_PASS" | "$T/bin/pandora-new" admin create --email "$ADMIN_EMAIL" --password-stdin >/dev/null
start new new
run new panel/tests/e2e.sh
run new panel/tests/node_smoke_e2e.sh
stop
# 造数失败不是旧程序的问题：新程序自己的 e2e 由 panel-newstack 管，这里直接报错退出
[ "${#failed[@]}" -eq 0 ] || { echo "新程序造数失败：${failed[*]}" >&2; exit 1; }

say "换成 $base_tag 的程序（回滚）"
old_max="$("$T/bin/pandora-old" migrate manifest | awk 'END { print $1 + 0 }')"
if "$T/bin/pandora-old" migrate verify --upto "$old_max" > "$T/logs/old-verify.log" 2>&1; then
  tail -1 "$T/logs/old-verify.log"
else
  failed+=("old:migrate verify --upto $old_max"); cat "$T/logs/old-verify.log"
fi
if grants "$T/base/panel/deploy/configure-app-role.sql"; then
  start old old || failed+=("old:serve 起不来")
else
  failed+=("old:configure-app-role.sql")
fi
if [ "${#failed[@]}" -eq 0 ]; then
  for s in auth_e2e.sh e2e.sh admin_e2e.sh node_smoke_e2e.sh; do run old "$T/base/panel/tests/$s"; done
  invariants old
fi
stop
# 列、表、函数不存在，NOT NULL 违例：旧程序的 SQL 对不上新表结构。e2e 的反例只打到 service 校验，进不了库
bad_log="$(grep -hE 'panic|SQLSTATE (42703|42P01|42883|23502)' "$T"/logs/old-serve.log "$T"/logs/old-worker.log 2>/dev/null | head -20 || true)"
if [ -n "$bad_log" ]; then failed+=("old:日志里有表结构对不上的报错"); printf '%s\n' "$bad_log"; fi

if [ "${#failed[@]}" -eq 0 ]; then
  say "再换回新程序（回滚后修好再升）"
  grants panel/deploy/configure-app-role.sql
  if start new again; then
    run again panel/tests/e2e.sh
    invariants again
  else
    failed+=("again:serve 起不来")
  fi
  stop
fi

# 单独造库，避免越权销毁等反例污染原有检查。testkit 从维护库另建进程专用库，两个测试在同一个进程里先后跑。
# 只打印阶段结果，夹具输出留在 logs/ 之外（失败时上传的日志不带它）。测试要退 0，且每个点名的阶段与组都要 PASS：
# 父测试在子测试被跳过时照样 PASS，所以测试被跳过、改名、少了一组都不能签发兼容标记。
say "专项：新版造数、候选程序接手同一笔业务、新版再升（礼品卡与钱的六条路径）"
pg_out="$T/rollback-pg.out"
go_rc=0
wait "$build_pid" || { tail -30 "$T/compile.out" >&2; exit 1; }
build_pid=""
# 直接运行本次编出的测试，沿用 go test 的包目录与默认超时，不读测试结果缓存。
(
  cd panel/internal/app || exit 1
  PANDORA_TEST_DATABASE_URL="postgres://postgres:${super_pw}@127.0.0.1:${pg_port}/postgres?sslmode=disable" \
    ROLLBACK_CANDIDATE_BIN="$T/bin/pandora-old" ROLLBACK_NEW_BIN="$T/bin/pandora-new" \
    "$T/bin/rollback.test" -test.paniconexit0 -test.timeout=10m -test.count=1 -test.v -test.run '^(TestRollbackGiftCards|TestRollbackMoneyPaths)$'
) > "$pg_out" 2>&1 || go_rc=$?
grep -E '^ +--- (PASS|FAIL|SKIP): TestRollback(GiftCards|MoneyPaths)/' "$pg_out" | awk '{print $2, $3}' || true
passed() { # <测试名> <子测试…>：顶层与每个点名的子测试都有 PASS 行
  local name="$1" sub
  shift
  grep -q "^--- PASS: $name " "$pg_out" || return 1
  for sub in "$@"; do grep -qE "^ +--- PASS: $name/$sub " "$pg_out" || return 1; done
}
money_subs=(candidate again)
for p in candidate again; do
  for g in callback_fulfil_once balance_debit_entries late_payment_after_cancel suspense_refund_retry node_paid_period_refund subscription_owner_rotate; do
    money_subs+=("$p/$g")
  done
done
gift_ok=0 money_ok=0
if passed TestRollbackGiftCards candidate again; then echo "礼品卡回滚兼容通过"; gift_ok=1; else failed+=("礼品卡回滚兼容：分销权限、客户管理、普通分销与账务"); fi
if passed TestRollbackMoneyPaths "${money_subs[@]}"; then echo "钱的六条路径跨版本接手通过"; money_ok=1; else failed+=("钱的六条路径跨版本接手：回调履约、余额扣款、迟到款、挂账冲销、换链、节点退款"); fi
if [ "$go_rc" -ne 0 ] && [ "$gift_ok$money_ok" = 11 ]; then failed+=("专项 go test 退出码 $go_rc"); fi

if [ "${#failed[@]}" -eq 0 ]; then
  result ok "$base_tag" "$base_tag 的程序在这一版迁移后的库上跑通了：这一版回滚只换程序、不退迁移。"
  exit 0
fi
why="$(printf -- '- %s\n' "${failed[@]}")"
echo "旧程序 $base_tag 在这一版的库上没过：" >&2
printf '%s\n' "$why" >&2
for f in "$T"/logs/old-*.log; do
  [ -f "$f" ] || continue
  echo "::group::${f##*/}"; tail -150 "$f"; echo "::endgroup::"
done
result broken "$base_tag" "$(printf '%s\n\n拆成两步（先发不再用旧列、旧表的代码，下一版再删），或经用户确认后在 %s 写 base=%s 与 reason=原因。' "$why" "$MARKER" "$base_tag")"
exit 3
