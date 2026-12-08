import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { noContent } from '../../../core/api'
import { seedFor } from '../../../core/snapshot'
import { useToast } from '../../../ui'
import { useFailure } from '../../actions'
import { TASKS_QUERY_KEY } from '../../tasks'

// ---------------------------------------------------------------------------
// 共用片段。zod 是和后端对账的防线：按契约与 Go 实际编码写全、写严，后端必回的
// 字段一律必填，只有 Go 按条件放键或 omitempty 的才写 optional；多一个未知 kind 就判为不符约定。
// ---------------------------------------------------------------------------
const int = z.number().int()
const count = int.nonnegative()
/** DASH-01：numeric 聚合的字节一律是十进制字符串，禁止 JSON number */
const decimalBytes = z.string().regex(/^\d+$/)

// ---------------------------------------------------------------------------
// GET v1/dashboard/backlog/notifications（DASH-01 冻结）
// 仪表盘已不显示通知积压（10-16 设计稿：归「系统状态」）；schema 只剩 tests/smoke 在核对。
// 后端接口保留：容量测试 panel/tests/perf/k6/bulk_mail.js 靠它看群发后队列积压清空曲线（10-21 核实）
// ---------------------------------------------------------------------------
export const backlogSchema = z.object({
  as_of: z.string(),
  backlog_state: z.enum(['clear', 'backlogged']),
  processor_state: z.literal('unobservable'),
  scanner_interval_seconds: count,
  counts: z.object({
    ready: count,
    ready_retry: count,
    scheduled: count,
    scheduled_retry: count,
    sending_unobservable: count,
    failed_total: count,
    suppressed_total: count,
    bounced_total: count,
  }),
  oldest_ready_at: z.string().nullable(),
  max_ready_lag_seconds: count,
  last_sent_at: z.string().nullable(),
  assessment: z.object({ threshold_seconds: count, reason: z.enum(['no_due_backlog', 'within_threshold', 'lag_exceeded']) }),
})

// ---------------------------------------------------------------------------
// GET v1/overview（report/service Overview）
// ---------------------------------------------------------------------------
// 全站只有人民币：营收是一个对象（分），不再按币种分行
const revenueRowSchema = z.object({
  today: int,
  last_7_days: int,
  last_30_days: int,
  total: int,
  actual_today: int,
  actual_7_days: int,
  actual_30_days: int,
  actual_total: int,
  adjustment_today: int,
  adjustment_7_days: int,
  adjustment_30_days: int,
  adjustment_total: int,
  yesterday: int,
  actual_yesterday: int,
})
export const overviewSchema = z.object({
  users: z.object({ total: count, active: count, today: count, last_7_days: count }),
  subscriptions: z.object({ active: count, expiring_7_days: count, expired: count, new_7_days: count }),
  revenue: revenueRowSchema,
  orders: z.object({ paid_today: count, pending: count, failed_today: count }),
  ledger_drift_accounts: count,
  nodes: z.object({ total: count, online: count, online_users: count }),
})
export type Overview = z.output<typeof overviewSchema>

// ---------------------------------------------------------------------------
// GET v1/revenue/timeseries（previous_total 为紧邻前一等长区间的 displayed_net 合计）
// ---------------------------------------------------------------------------
/** 趋势卡的区间：收入与注册日活共用 7 / 30 / 90 天 */
export type RevenueDays = 7 | 30 | 90
const revenuePointSchema = z.object({
  date: z.string().regex(/^\d{4}-\d{2}-\d{2}$/),
  actual_credit: int,
  actual_debit: int,
  adjustment: int,
  displayed_net: int,
})
export const revenueSchema = z.object({
  days: count,
  points: z.array(revenuePointSchema),
  previous_total: int,
})
export type RevenuePoint = z.output<typeof revenuePointSchema>

// ---------------------------------------------------------------------------
// GET v1/dashboard/traffic/{nodes,users}（DASH-01 冻结）。用户排行只有脱敏邮箱
// （D-A-2 已决（5.A.2）：照此显示，也不得用别处已加载的对象补回完整邮箱）
// ---------------------------------------------------------------------------
const trafficBase = {
  range: z.enum(['24h', '7d', '30d']),
  snapshot_at: z.string(),
  from: z.string(),
  to: z.string(),
  basis: z.literal('strict_raw_report_entries'),
  totals: z.object({ reported_bytes: decimalBytes, attributed_bytes: decimalBytes, unattributed_bytes: decimalBytes }),
  quality: z.object({ invalid_report_count: count, invalid_entry_count: count }),
}
const trafficItemBase = {
  upload_bytes: decimalBytes,
  download_bytes: decimalBytes,
  total_bytes: decimalBytes,
  last_report_at: z.string(),
}
export const nodeTrafficSchema = z.object({
  ...trafficBase,
  items: z.array(z.object({ node_id: z.string(), name: z.string(), display_name: z.string().nullable(), ...trafficItemBase })),
  ranking: z.object({ returned_bytes: decimalBytes, other_node_bytes: decimalBytes }),
})
export const userTrafficSchema = z.object({
  ...trafficBase,
  items: z.array(z.object({ user_id: z.string(), email_masked: z.string(), subscription_count: count, ...trafficItemBase })),
  ranking: z.object({ returned_bytes: decimalBytes, other_user_bytes: decimalBytes }),
})
export type NodeTraffic = z.output<typeof nodeTrafficSchema>
export type UserTraffic = z.output<typeof userTrafficSchema>

// ---------------------------------------------------------------------------
// GET v1/system/status（backup / database / state / components）。
// backup 段是 Go 按条件放键的 map：读不到目录时只有 dir / readable / message，没有备份时没有 latest 等，故保持可选
// ---------------------------------------------------------------------------
// has_seal：本地备份的封条（<归档>.seal）在不在；没有封条的恢复不了，后端不把它算作最新备份
const backupFileSchema = z.object({ name: z.string(), size: count, created_at: z.string(), has_checksum: z.boolean(), has_seal: z.boolean() })
const backupSchema = z.object({
  dir: z.string(),
  readable: z.boolean(),
  message: z.string().optional(),
  count: count.optional(),
  total_bytes: count.optional(),
  latest: backupFileSchema.optional(),
  latest_age_hours: count.optional(),
  stale: z.boolean().optional(),
  missing_checksum: count.optional(),
  missing_seal: count.optional(),
  recent: z.array(backupFileSchema).optional(),
  identity_configured: z.boolean().optional(),
  identity_hint: z.string().optional(),
  // 异地备份是可选的：没配是正常状态；offsite_problem 只在配了却停了或连续几天没传成时出现
  offsite_configured: z.boolean().optional(),
  offsite_last_ok_at: z.string().optional(),
  offsite_problem: z.string().optional(),
})
const componentState = z.enum(['ok', 'warn', 'down', 'unknown'])
// 修订 R52：metrics 对象总在（可为 {}），字段只在 ok / warn 时保证齐全，down / unknown 时任何字段都可能缺，一律按可选解析
// latency_ms / message 在 Go 里是 omitempty（只在探测成功 / 有话要说时出现），同样可选
const componentBase = { state: componentState, latency_ms: z.number().nonnegative().optional(), message: z.string().optional() }
// 等待与耗时只算非营销通知（群发排在最后，等得久是设计）；没有排队 / 没有送达时为 null
const queueMetrics = z.object({
  queued: count.optional(),
  retrying: count.optional(),
  failed_total: count.optional(),
  failed_24h: count.optional(),
  sent_24h: count.optional(),
  oldest_wait_minutes: count.nullable().optional(),
  sent_p50_seconds: count.nullable().optional(),
  sent_p95_seconds: count.nullable().optional(),
})
const componentSchema = z.discriminatedUnion('key', [
  // postgres 的三项照抄 database 段：数据库状态读失败而 SELECT 1 成功时 Go 写进去的是 nil（system_components.go），所以可为 null
  z.object({ key: z.literal('postgres'), ...componentBase, metrics: z.object({ size_bytes: count.nullable().optional(), connections: count.nullable().optional(), max_connections: count.nullable().optional() }) }),
  z.object({ key: z.literal('redis'), ...componentBase, metrics: z.object({}) }),
  z.object({ key: z.literal('node_fabric'), ...componentBase, metrics: z.object({ total: count.optional(), online: count.optional(), config_lagging: count.optional() }) }),
  z.object({ key: z.literal('payment_callbacks'), ...componentBase, metrics: z.object({ pending: count.optional() }) }),
  // 支付渠道定时连通测试（后端 report/service/system_business.go）：每小时一次，没连通的 5 分钟后复测
  z.object({
    key: z.literal('payment_channels'),
    ...componentBase,
    metrics: z.object({
      providers: count.optional(),
      failed: count.optional(),
      last_run_minutes: count.optional(),
      results: z.array(z.object({ code: z.string(), name: z.string(), ok: z.boolean(), reason: z.string(), latency_ms: count })).optional(),
    }),
  }),
  z.object({ key: z.literal('mail'), ...componentBase, metrics: queueMetrics }),
  z.object({ key: z.literal('telegram'), ...componentBase, metrics: queueMetrics }),
  z.object({ key: z.literal('sse'), ...componentBase, metrics: z.object({ connections: count.optional() }) }),
  // 运维看板类（后端 report/service/system_extra.go）：磁盘、后台作业、订阅拉取、对外证书
  z.object({ key: z.literal('disk'), ...componentBase, metrics: z.object({ used_percent: count.optional(), free_bytes: count.optional() }) }),
  z.object({ key: z.literal('jobs'), ...componentBase, metrics: z.object({ last_run_minutes: count.optional() }) }),
  z.object({
    key: z.literal('task_queues'),
    ...componentBase,
    metrics: z.object({
      workers: count.optional(),
      pending: count.optional(),
      active: count.optional(),
      retry: count.optional(),
      archived: count.optional(),
      failed_today: count.optional(),
      oldest_wait_seconds: count.optional(),
    }),
  }),
  z.object({ key: z.literal('subscription_pull'), ...componentBase, metrics: z.object({ last_pull_minutes: count.optional() }) }),
  z.object({
    key: z.literal('tls_certs'),
    ...componentBase,
    metrics: z.object({
      domains: count.optional(),
      min_days_left: z.number().int().optional(),
      // 逐域名：解析到的地址、证书剩几天（解析不到或连不上为 null，error 写原因）
      hosts: z.array(z.object({ host: z.string(), addresses: z.array(z.string()), days_left: z.number().int().nullable(), error: z.string() })).optional(),
    }),
  }),
  z.object({ key: z.literal('node_access'), ...componentBase, metrics: z.object({ stale: count.optional(), lossy: count.optional() }) }),
  z.object({
    key: z.literal('geo_db'),
    ...componentBase,
    metrics: z.object({
      oldest_days: count.optional(),
      // 逐个库：名字、库日期（YYYY-MM-DD，读不到为空串）、距今天数（读不到为 null）
      dbs: z.array(z.object({ name: z.string(), built_on: z.string(), days_old: z.number().int().nullable() })).optional(),
    }),
  }),
  // 业务指标（后端 report/service/system_business.go）：成交空档、最近 6 小时注册与订阅拉取和前几天同一时段的中位数
  z.object({
    key: z.literal('business_activity'),
    ...componentBase,
    metrics: z.object({
      paid_14d: count.optional(),
      paid_last_hours: count.nullable().optional(),
      signups_6h: count.optional(),
      signups_typical: count.optional(),
      pulls_6h: count.optional(),
      pulls_typical: count.optional(),
    }),
  }),
  z.object({
    key: z.literal('backup'),
    ...componentBase,
    metrics: z.object({
      latest_age_hours: count.nullable().optional(),
      stale: z.boolean().optional(),
      identity_configured: z.boolean().optional(),
      offsite_configured: z.boolean().optional(),
    }),
  }),
])
export const systemStatusSchema = z.object({
  backup: backupSchema,
  database: z.union([z.object({ size_bytes: count, connections: count, max_connections: count }), z.object({ error: z.string() })]),
  state: z.enum(['ok', 'degraded']),
  // 8 个组件总在（各自探测失败只把那一项标成 down / unknown），backup 也在其中
  components: z.array(componentSchema),
  // serve 进程的版本号与构建提交，拿不到为空串；旧缓存里没有这一项
  build: z.object({ version: z.string(), commit: z.string() }).optional(),
})
export type BackupFile = z.output<typeof backupFileSchema>
export type BackupStatus = z.output<typeof backupSchema>
export type ComponentState = z.output<typeof componentState>
export type SystemComponent = z.output<typeof componentSchema>
export type SystemStatus = z.output<typeof systemStatusSchema>

// ---------------------------------------------------------------------------
// GET v1/stats/timeseries
// ---------------------------------------------------------------------------
const activityPointSchema = z.object({
  day: z.string().regex(/^\d{2}-\d{2}$/),
  registered: count,
  logins: count,
  orders: count,
  unique_ips: count,
  active_users: count,
})
export const activitySchema = z.object({ points: z.array(activityPointSchema) })
export type ActivityPoint = z.output<typeof activityPointSchema>

// ---------------------------------------------------------------------------
// 查询 hook。
// GET v1/dashboard/tasks 不在这里：它与侧栏徽标共用，在 src/admin/tasks.ts。
// ---------------------------------------------------------------------------
const MINUTE = 60_000

const OVERVIEW_KEY = ['admin', 'dash', 'overview'] as const
const REVENUE_KEY = (days: RevenueDays) => ['admin', 'dash', 'revenue', days] as const
const ACTIVITY_KEY = (days: RevenueDays) => ['admin', 'dash', 'activity', days] as const
const SALES_KEY = (days: RevenueDays) => ['admin', 'dash', 'sales', days] as const
const SYSTEM_KEY = ['admin', 'dash', 'system'] as const

export function useOverview() {
  const api = useApi()
  return useQuery({
    queryKey: OVERVIEW_KEY,
    queryFn: ({ signal }) => api.get('v1/overview', overviewSchema, { signal }),
    meta: { topics: ['orders.changed', 'subscriptions.changed', 'nodes.changed'], persist: true },
    ...seedFor(OVERVIEW_KEY, overviewSchema),
    refetchInterval: MINUTE,
  })
}

export function useRevenue(days: RevenueDays) {
  const api = useApi()
  return useQuery({
    queryKey: REVENUE_KEY(days),
    queryFn: ({ signal }) => api.get('v1/revenue/timeseries', revenueSchema, { signal, query: { days } }),
    meta: { topics: ['orders.changed'], persist: true },
    ...seedFor(REVENUE_KEY(days), revenueSchema),
    // 切区间时保留上一张图，不闪骨架
    placeholderData: keepPreviousData,
  })
}

/** 仪表盘固定取近 24 小时前 10 名（后端只收 5 / 10 / 20），显示时由 rankView 截到前 8 名 */
const TRAFFIC_QUERY = { range: '24h', limit: 10 } as const

export function useNodeTraffic() {
  const api = useApi()
  return useQuery({
    queryKey: ['admin', 'dash', 'traffic', 'nodes'],
    queryFn: ({ signal }) => api.get('v1/dashboard/traffic/nodes', nodeTrafficSchema, { signal, query: TRAFFIC_QUERY }),
    refetchInterval: 5 * MINUTE,
  })
}

/** DASH-01：以节点排行的 snapshot_at 为锚点，两张排行口径一致；切到「用户」才请求 */
export function useUserTraffic(enabled: boolean, snapshotAt: string | undefined) {
  const api = useApi()
  return useQuery({
    queryKey: ['admin', 'dash', 'traffic', 'users', snapshotAt ?? null],
    queryFn: ({ signal }) =>
      api.get('v1/dashboard/traffic/users', userTrafficSchema, { signal, query: { ...TRAFFIC_QUERY, snapshot_at: snapshotAt } }),
    enabled,
    placeholderData: keepPreviousData,
  })
}

export function useSystemStatus() {
  const api = useApi()
  return useQuery({
    queryKey: SYSTEM_KEY,
    queryFn: ({ signal }) => api.get('v1/system/status', systemStatusSchema, { signal }),
    meta: { persist: true },
    ...seedFor(SYSTEM_KEY, systemStatusSchema),
    refetchInterval: MINUTE,
  })
}

export function useActivity(days: RevenueDays) {
  const api = useApi()
  return useQuery({
    queryKey: ACTIVITY_KEY(days),
    queryFn: ({ signal }) => api.get('v1/stats/timeseries', activitySchema, { signal, query: { days } }),
    meta: { persist: true },
    ...seedFor(ACTIVITY_KEY(days), activitySchema),
    refetchInterval: 5 * MINUTE,
    // 切区间时保留上一张图，不闪骨架
    placeholderData: keepPreviousData,
  })
}

// ---------------------------------------------------------------------------
// GET v1/dashboard/sales（report handler salesInsight）：套餐销售的类型与套餐拆分，加未来 30 天的到期前瞻。金额都是分。
// plan_id 为 null 的一行是「其它套餐」；kind 是 Go 订单类型里算销售的四种（含流量加油包）
// ---------------------------------------------------------------------------
export const salesSchema = z.object({
  days: count,
  kinds: z.array(z.object({ kind: z.enum(['new', 'renewal', 'upgrade', 'boost']), amount: int, orders: count })),
  plans: z.array(z.object({ plan_id: z.string().nullable(), name: z.string(), amount: int, orders: count })),
  expiring: z.array(z.object({ within_days: count, count, estimate_amount: int, no_history: count })),
})
export type Sales = z.output<typeof salesSchema>

export function useSales(days: RevenueDays) {
  const api = useApi()
  return useQuery({
    queryKey: SALES_KEY(days),
    queryFn: ({ signal }) => api.get('v1/dashboard/sales', salesSchema, { signal, query: { days } }),
    meta: { topics: ['orders.changed'], persist: true },
    ...seedFor(SALES_KEY(days), salesSchema),
    placeholderData: keepPreviousData,
  })
}

export const diagnosticsSchema = z.object({
  observed_at: z.string(),
  fields: z.array(z.object({
    section: z.enum(['serve', 'worker', 'node']), key: z.string(), label: z.string(),
    value: z.string(), unit: z.string(), source: z.string(), state: z.enum(['ok', 'warn', 'down', 'unknown']),
  })),
})

// ---------------------------------------------------------------------------
// POST / DELETE v1/dashboard/integrity/:code/ack：数据巡检「已确认」与取消（204）。
// 后端本身幂等（重复确认不重写），不带幂等键；成功后重取待办，「要处理」与侧栏一起变
// ---------------------------------------------------------------------------
export function useIntegrityAck() {
  const api = useApi()
  const qc = useQueryClient()
  const fail = useFailure()
  const toast = useToast()
  return useMutation({
    mutationFn: ({ code, ack }: { code: string; ack: boolean }) =>
      (ack ? api.post(`v1/dashboard/integrity/${code}/ack`, noContent) : api.delete(`v1/dashboard/integrity/${code}/ack`, noContent)).then(() => ack),
    onSuccess: (ack) => {
      toast(ack ? '已确认，结果没超出现在的范围就不再提醒' : '已取消确认，这一项回到「要处理」')
      void qc.invalidateQueries({ queryKey: TASKS_QUERY_KEY })
    },
    onError: (error) => {
      fail(error)
      void qc.invalidateQueries({ queryKey: TASKS_QUERY_KEY })
    },
  })
}
