#!/usr/bin/env bash
# 在开发库上造验收场景，让真面板的页面有「像生产那样」的数据可看（先跑 ensure-dev-server.sh；只碰开发库）。
# 用法（仓库根）：bash .agents/skills/dev-server/dev-scenario.sh traffic-nodes [在役个数 32] [已删除个数 112]
#
# traffic-nodes：节点流量排行（后台仪表盘「流量」）。
#   - 节点经后台真接口建、删：复制种子节点「开发 · 东京 01」（POST /v1/nodes/:id/copy），再删掉其中一部分（DELETE /v1/nodes/:id）。
#   - 只有流量是直接写的：给这些节点在本小时与上月同一时刻各写一行 node_traffic_hourly（字节数随序号递增、上下行不对称）。
#     种子节点自己的流量不造，用 dev-node.sh probe 经本机真节点端真跑出来。
#   - 节点名都带前缀「场景流量 」，可重跑：已够数就不再建；流量行 ON CONFLICT 覆盖成同样的值。
#   - 最后打印库里算出的期望值（不经面板代码），拿去和页面上的数字对。
set -euo pipefail
root=$(git rev-parse --show-toplevel)
api() { bash "$root/.agents/skills/dev-server/devapi.sh" admin "$@"; }
sql() { bash "$root/.agents/skills/dev-server/devsql.sh" "$@"; }
body() { tail -n +2; }  # devapi 第一行是状态与 req_id
ok() { local out; out=$(api "$@"); head -1 <<<"$out" | grep -q ' 20[01] ' || { echo "$out" >&2; exit 1; }; body <<<"$out"; }

traffic_nodes() {
  local want_live=${1:-32} want_deleted=${2:-112} prefix='场景流量 '
  local src
  src=$(sql "SELECT id FROM nodes WHERE name = '开发 · 东京 01' AND deleted_at IS NULL")
  [ -n "$src" ] || { echo "没有种子节点「开发 · 东京 01」：先跑 ensure-dev-server.sh" >&2; exit 1; }
  local have total i
  have=$(sql "SELECT count(*) FROM nodes WHERE name LIKE '${prefix}%'")
  total=$((want_live + want_deleted))
  for ((i = have + 1; i <= total; i++)); do
    ok POST "/v1/nodes/$src/copy" "$(jq -nc --arg n "$(printf '%s%03d' "$prefix" "$i")" '{name:$n}')" >/dev/null
  done
  # 复制出来的显示名和种子节点一样（排行里显示的是它），按序号改成「场景 001」，好认
  local id rv dn
  while IFS='|' read -r id rv dn; do
    [ -n "$id" ] || continue
    ok PATCH "/v1/nodes/$id" "$(jq -nc --argjson v "$rv" --arg d "$dn" '{row_version:$v, display_name:$d}')" >/dev/null
  done < <(sql "SELECT id, row_version, '场景 ' || substring(name FROM '[0-9]+$') FROM nodes
                 WHERE name LIKE '${prefix}%' AND deleted_at IS NULL AND display_name IS DISTINCT FROM '场景 ' || substring(name FROM '[0-9]+$')")
  # 序号最大的 want_deleted 个删掉
  while IFS='|' read -r id rv; do
    [ -n "$id" ] || continue
    ok DELETE "/v1/nodes/$id" "$(jq -nc --argjson v "$rv" '{row_version:$v, reason:"dev-scenario traffic-nodes"}')" >/dev/null
  done < <(sql "SELECT id, row_version FROM nodes WHERE name LIKE '${prefix}%' AND deleted_at IS NULL
                 AND substring(name FROM '[0-9]+$')::int > $want_live ORDER BY name")
  # 第 i 个每小时：上行 i×11 MiB、下行 i×42 MiB。写三个小时：本小时、昨天这时、上月昨天这时（上月的是一半），
  # 所以本月日均 = 昨天那份 ÷ 已过完的天数，「较上月同期」应是 +100%（每月 1 日跑时昨天落在上月，这两项不成立）
  sql "INSERT INTO node_traffic_hourly (node_id, hour_start, upload_bytes, download_bytes, billed_bytes, updated_at)
       SELECT n.id, h.at, k * 11534336 / h.div, k * 44040192 / h.div, k * 55574528 / h.div, now()
         FROM (SELECT id, substring(name FROM '[0-9]+$')::bigint AS k FROM nodes WHERE name LIKE '${prefix}%') n
        CROSS JOIN (VALUES (date_trunc('hour', now()), 1), (date_trunc('hour', now() - interval '1 day'), 1),
                           (date_trunc('hour', now() - interval '1 month' - interval '1 day'), 2)) h(at, div)
       ON CONFLICT (node_id, hour_start) DO UPDATE
         SET upload_bytes = EXCLUDED.upload_bytes, download_bytes = EXCLUDED.download_bytes,
             billed_bytes = EXCLUDED.billed_bytes, updated_at = now()" >/dev/null
  # 上月 1 日正午（UTC）补一行 0 字节：「较上月同期」要上月从 1 日起都有记录才写
  sql "INSERT INTO node_traffic_hourly (node_id, hour_start, upload_bytes, download_bytes, billed_bytes, updated_at)
       SELECT id, date_trunc('month', now() - interval '1 month') + interval '12 hours', 0, 0, 0, now()
         FROM nodes WHERE name = '${prefix}001'
       ON CONFLICT (node_id, hour_start) DO NOTHING" >/dev/null
  echo "期望（「今天」那一段，库里直接算；「本月」是它的两倍加真跑的流量，「较上月同期」+100%）："
  sql "SELECT format('  在役节点有流量：%s 个（跑过 dev-node.sh probe 的话含种子节点「开发 · 东京 01」）', count(*) FILTER (WHERE n.deleted_at IS NULL)),
              format('  已删除节点：%s 个，合计 %s 字节（%s GiB）', count(*) FILTER (WHERE n.deleted_at IS NOT NULL),
                     sum(t.upload_bytes + t.download_bytes) FILTER (WHERE n.deleted_at IS NOT NULL),
                     round(sum(t.upload_bytes + t.download_bytes) FILTER (WHERE n.deleted_at IS NOT NULL) / 1073741824.0, 2)),
              format('  全部节点合计 %s 字节（%s GiB）', sum(t.upload_bytes + t.download_bytes),
                     round(sum(t.upload_bytes + t.download_bytes) / 1073741824.0, 2))
         FROM node_traffic_hourly t JOIN nodes n ON n.id = t.node_id
        WHERE t.hour_start >= date_trunc('hour', now())" | tr '|' '\n'
  echo "看板接口缓存 30 秒（report 的 reportCacheTTL）：页面 30 秒后刷新才是新数据。"
}

case ${1:-} in
  traffic-nodes) shift; traffic_nodes "$@" ;;
  *) sed -n '2,10p' "$0" >&2; exit 2 ;;
esac
