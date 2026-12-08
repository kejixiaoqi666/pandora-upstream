import type { MockContext, MockModule } from '../types.ts'
import { stalePendingCount } from './billing-store.ts'
import { pendingWithdrawalSums } from './marketing-commission.ts'
import { pendingApplicationCount } from './reseller.ts'
import { openTicketStats } from './tickets.ts'
import { recordAdminAudit } from './security-audit.ts'
import { certAttentionSummary, nodeTrafficRows, offlineNodes, reportNodeCounts } from './nodes.ts'
import { mockNow, mockDate } from '../clock.ts'

// ---------------------------------------------------------------------------
// 确定性的伪数据：同一天得到同一组数，刷新不跳
// ---------------------------------------------------------------------------
const DAY_MS = 86_400_000

function wave(i: number, seed: number): number {
  return Math.sin(i * 0.55 + seed) * 0.5 + Math.sin(i * 0.17 + seed * 2) * 0.35
}

/** 距今 daysAgo 天那一天的收入拆分（分）；天序号按绝对日期取，跨请求一致 */
function dailyRevenue(daysAgo: number) {
  const dayIndex = Math.floor(mockNow() / DAY_MS) - daysAgo
  const credit = Math.max(0, Math.round(620_000 + 380_000 * wave(dayIndex, 1)))
  const debit = dayIndex % 9 === 0 ? Math.round(credit * 0.04) : 0
  const adjustment = dayIndex % 13 === 0 ? -5_000 : 0
  return { credit, debit, adjustment, net: credit - debit + adjustment }
}

function localDate(daysAgo: number): string {
  const d = new Date(mockNow() - daysAgo * DAY_MS)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

/** DASH-01 的时间格式：UTC、六位小数、大写 Z */
function micros(at: Date): string {
  return at.toISOString().replace(/\.(\d{3})Z$/, '.$1000Z')
}

function sumNet(from: number, to: number, pick: 'net' | 'actual' | 'adjustment' = 'net'): number {
  let sum = 0
  for (let i = from; i < to; i++) {
    const r = dailyRevenue(i)
    sum += pick === 'net' ? r.net : pick === 'actual' ? r.credit - r.debit : r.adjustment
  }
  return sum
}

// ---------------------------------------------------------------------------
// 流量排行：字节是十进制字符串（DASH-01）；用户只给脱敏邮箱
// ---------------------------------------------------------------------------
const GiB = 1024n ** 3n
const USER_ROWS = [
  { user_id: '1a2b3c41-0000-4000-8000-000000000001', email_masked: 'z***@example.net', gb: 312n, subs: 1 },
  { user_id: '1a2b3c42-0000-4000-8000-000000000002', email_masked: 'k***@mail.example.net', gb: 268n, subs: 2 },
  { user_id: '1a2b3c43-0000-4000-8000-000000000003', email_masked: 'w***@example.org', gb: 221n, subs: 1 },
  { user_id: '1a2b3c44-0000-4000-8000-000000000004', email_masked: 'm***@example.com', gb: 189n, subs: 1 },
  { user_id: '1a2b3c45-0000-4000-8000-000000000005', email_masked: 'y***@mail.example.com', gb: 152n, subs: 3 },
  { user_id: '1a2b3c46-0000-4000-8000-000000000006', email_masked: '***', gb: 97n, subs: 1 },
] as const

const RANGE_SCALE: Record<string, bigint> = { '24h': 1n, '7d': 6n, '30d': 24n }
const RANGE_MS: Record<string, number> = { '24h': DAY_MS, '7d': 7 * DAY_MS, '30d': 30 * DAY_MS }

/** 解析 range / limit / snapshot_at；非法时已回 422 并返回 null（DASH-01：无 fields） */
function trafficWindow(ctx: MockContext) {
  const range = ctx.query.get('range') ?? '7d'
  const limitRaw = ctx.query.get('limit') ?? '10'
  const snapRaw = ctx.query.get('snapshot_at')
  if (!(range in RANGE_SCALE) || !['5', '10', '20'].includes(limitRaw)) {
    ctx.fail(422, 'validation_failed', '参数不合法：range 仅支持 24h / 7d / 30d，limit 仅支持 5 / 10 / 20')
    return null
  }
  let snapshot = mockDate()
  if (snapRaw !== null) {
    const at = new Date(snapRaw)
    const age = mockNow() - at.getTime()
    if (Number.isNaN(at.getTime()) || !/Z$/.test(snapRaw) || age < 0 || age > 31 * DAY_MS) {
      ctx.fail(422, 'validation_failed', 'snapshot_at 须为 31 天内的 RFC3339 UTC 时间')
      return null
    }
    snapshot = at
  }
  const from = new Date(snapshot.getTime() - RANGE_MS[range]!)
  return { range, limit: Number(limitRaw), scale: RANGE_SCALE[range]!, snapshot, from }
}

function bytesFromBase(bytes24h: number, scale: bigint, share: bigint) {
  const total = BigInt(Math.round(bytes24h)) * scale + 123_456n
  const upload = (total * share) / 100n
  return { upload_bytes: String(upload), download_bytes: String(total - upload), total_bytes: String(total) }
}

function bytes(gb: bigint, scale: bigint, share: bigint) {
  const total = gb * GiB * scale + 123_456n
  const upload = (total * share) / 100n
  return { upload_bytes: String(upload), download_bytes: String(total - upload), total_bytes: String(total) }
}

const BACKLOG = {
  backlog_state: 'backlogged' as const,
  counts: { ready: 186, ready_retry: 12, scheduled: 28, scheduled_retry: 9, sending_unobservable: 0, failed_total: 9, suppressed_total: 4, bounced_total: 2 },
  max_ready_lag_seconds: 1_260,
}

// 后端 report:integrity 的检查代号（顺序同后端）
const INTEGRITY_CODES = [
  'ledger_drift',
  'ledger_hold_mismatch',
  'payment_unsettled',
  'order_paid_unfulfilled',
  'order_reservation_mismatch',
  'commission_unpaid_order',
  'giftcard_redemption_mismatch',
  'subscription_expire_overdue',
  'subscription_close_overdue',
  'node_retired_runtime',
  'server_offline_long',
  'node_zero_traffic',
  'subscription_no_serving_node',
  'plan_name_traffic_mismatch',
]

// 巡检结果（照 report/service/integrity.go）：两台服务器长时间离线、一个在役节点长时间零流量在报，其余为 0；已确认的记 acked_at
const INTEGRITY_FAILING: Record<string, number> = { server_offline_long: 2, node_zero_traffic: 1 }
const integrityFailingSince = new Date(mockNow() - 2 * 86400_000).toISOString()
const integrityAcked = new Map<string, string>()

function integrityCheck(code: string, checkedAt: string) {
  const count = INTEGRITY_FAILING[code] ?? 0
  return { code, count, checked_at: checkedAt, failing_since: count > 0 ? integrityFailingSince : null, acked_at: integrityAcked.get(code) ?? null }
}

function isInt(raw: string | null): boolean {
  return raw !== null && /^-?\d+$/.test(raw)
}

export const dash: MockModule = {
  routes: {
    'GET /v1/dashboard/tasks': (ctx) => {
      const checkedAt = new Date(mockNow() - 10 * 60 * 1000).toISOString()
      const items = [
        // 与工单页、提现页同一份数据现算，处理完一张、审核完一笔，数字跟着变（不写死）
        { kind: 'tickets_open', ...openTicketStats(mockNow()) },
        { kind: 'withdrawals_pending', ...pendingWithdrawalSums() },
        { kind: 'reseller_applications', count: pendingApplicationCount() },
        { kind: 'nodes_offline', ...offlineNodes(3) },
        { kind: 'node_certs', ...certAttentionSummary(3) },
        // 与订单假后端同一份数据：待支付筛选里能看到这几张
        { kind: 'orders_pending_stale', count: stalePendingCount(1800 * 1000), threshold_seconds: 1800 },
        { kind: 'notifications_backlog', queued: BACKLOG.counts.ready + BACKLOG.counts.scheduled, failed_total: BACKLOG.counts.failed_total, backlog_state: BACKLOG.backlog_state },
        // 数据巡检：服务器长时间离线 2 台、在役节点长时间零流量 1 个在报，其余为 0（有没确认的违例时总览待办才出第四格「数据巡检」）
        { kind: 'integrity', checks: INTEGRITY_CODES.map((code) => integrityCheck(code, checkedAt)) },
      ]
      ctx.send(200, { as_of: mockDate().toISOString(), items })
    },

    // 巡检「已确认」（照 report/service/integrity_ack.go）：不认识的代号 404、没有违例 409、重复确认 / 取消没确认的不写不审计
    'POST /v1/dashboard/integrity/:code/ack': (ctx) => {
      const code = ctx.params.code ?? ''
      if (!INTEGRITY_CODES.includes(code)) return ctx.send(404, { error: { code: 'not_found', message: '不存在或已删除' } })
      if (!(INTEGRITY_FAILING[code] ?? 0)) return ctx.send(409, { error: { code: 'conflict', message: '这一项现在没有违例，不用确认' } })
      if (!integrityAcked.has(code)) {
        integrityAcked.set(code, mockDate().toISOString())
        recordAdminAudit(ctx, { action: 'integrity.acked', resource_type: 'integrity_check', resource_id: null })
      }
      ctx.send(204)
    },
    'DELETE /v1/dashboard/integrity/:code/ack': (ctx) => {
      const code = ctx.params.code ?? ''
      if (!INTEGRITY_CODES.includes(code)) return ctx.send(404, { error: { code: 'not_found', message: '不存在或已删除' } })
      if (integrityAcked.delete(code)) recordAdminAudit(ctx, { action: 'integrity.unacked', resource_type: 'integrity_check', resource_id: null })
      ctx.send(204)
    },

    'GET /v1/dashboard/backlog/notifications': (ctx) => {
      const now = mockNow()
      ctx.send(200, {
        as_of: micros(new Date(now)),
        backlog_state: BACKLOG.backlog_state,
        processor_state: 'unobservable',
        scanner_interval_seconds: 300,
        counts: BACKLOG.counts,
        oldest_ready_at: micros(new Date(now - BACKLOG.max_ready_lag_seconds * 1000)),
        max_ready_lag_seconds: BACKLOG.max_ready_lag_seconds,
        last_sent_at: micros(new Date(now - 90_000)),
        assessment: { threshold_seconds: 600, reason: 'lag_exceeded' },
      })
    },

    // yesterday / actual_yesterday / new_7_days / nodes 与 Go 一样必回
    'GET /v1/overview': (ctx) => {
      const today = dailyRevenue(0)
      const yesterday = dailyRevenue(1)
      const revenue = {
        today: today.net,
        last_7_days: sumNet(0, 7),
        last_30_days: sumNet(0, 30),
        total: sumNet(0, 400),
        actual_today: today.credit - today.debit,
        actual_7_days: sumNet(0, 7, 'actual'),
        actual_30_days: sumNet(0, 30, 'actual'),
        actual_total: sumNet(0, 400, 'actual'),
        adjustment_today: today.adjustment,
        adjustment_7_days: sumNet(0, 7, 'adjustment'),
        adjustment_30_days: sumNet(0, 30, 'adjustment'),
        adjustment_total: sumNet(0, 400, 'adjustment'),
        yesterday: yesterday.net,
        actual_yesterday: yesterday.credit - yesterday.debit,
      }
      ctx.send(200, {
        users: { total: 18_204, active: 13_870, today: 96, last_7_days: 612 },
        subscriptions: { active: 12_408, expiring_7_days: 731, expired: 5_022, new_7_days: 386 },
        revenue,
        orders: { paid_today: 142, pending: 17, failed_today: 3 },
        ledger_drift_accounts: 0,
        nodes: reportNodeCounts(),
      })
    },

    // previous_total 必回
    'GET /v1/revenue/timeseries': (ctx) => {
      const daysRaw = ctx.query.get('days')
      const days = isInt(daysRaw) ? Number(daysRaw) : 30
      if (![7, 30, 90].includes(days)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { days: '仅支持 7、30 或 90 天' })
      const points = []
      for (let i = days - 1; i >= 0; i--) {
        const r = dailyRevenue(i)
        points.push({ date: localDate(i), actual_credit: r.credit, actual_debit: r.debit, adjustment: r.adjustment, displayed_net: r.net })
      }
      ctx.send(200, { days, points, previous_total: sumNet(days, days * 2) })
    },

    // 套餐销售拆分与到期前瞻：形状与 Go salesInsightFrom 一致，金额是分；days 只收 7 / 30 / 90，缺省 30
    'GET /v1/dashboard/sales': (ctx) => {
      const daysRaw = ctx.query.get('days')
      const days = daysRaw === null ? 30 : isInt(daysRaw) ? Number(daysRaw) : 0
      if (![7, 30, 90].includes(days)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { days: '只支持 7、30、90' })
      const k = days / 30
      const kinds = [
        { kind: 'new', amount: Math.round(3_180_000 * k), orders: Math.round(212 * k) },
        { kind: 'renewal', amount: Math.round(6_920_000 * k), orders: Math.round(486 * k) },
        { kind: 'upgrade', amount: Math.round(310_000 * k), orders: Math.round(19 * k) },
        { kind: 'boost', amount: Math.round(120_000 * k), orders: Math.round(31 * k) },
      ]
      const planAmounts = [['月付 100G', 3_900_000], ['季付 300G', 2_700_000], ['年付 1T', 1_900_000], ['月付 500G', 1_300_000], ['一次性 200G', 420_000]]
      const plans = planAmounts.map(([name, amount], i) => ({ plan_id: `00000000-0000-4000-8000-00000000010${i}`, name: name as string, amount: Math.round((amount as number) * k), orders: Math.round((300 - i * 50) * k) }))
      plans.push({ plan_id: null as unknown as string, name: '其它套餐', amount: Math.round(310_000 * k), orders: Math.round(26 * k) })
      const expiring = [
        { within_days: 3, count: 148, estimate_amount: 3_560_000, no_history: 6 },
        { within_days: 7, count: 731, estimate_amount: 16_840_000, no_history: 22 },
        { within_days: 30, count: 2_906, estimate_amount: 65_210_000, no_history: 94 },
      ]
      ctx.send(200, { days, kinds, plans, expiring })
    },

    'GET /v1/dashboard/traffic/nodes': (ctx) => {
      const w = trafficWindow(ctx)
      if (!w) return
      const all = nodeTrafficRows().map((n, i) => ({
        node_id: n.node_id,
        name: n.name,
        display_name: n.display_name,
        ...bytesFromBase(n.bytes_24h, w.scale, BigInt(8 + i)),
        contributing_entry_count: 4_800 - i * 500,
        report_count: 1_440 - i * 60,
        last_report_at: micros(new Date(w.snapshot.getTime() - (i + 1) * 45_000)),
      }))
      const items = all.slice(0, w.limit)
      const reported = all.reduce((s, n) => s + BigInt(n.total_bytes), 0n)
      const returned = items.reduce((s, n) => s + BigInt(n.total_bytes), 0n)
      const unattributed = 37n * GiB * w.scale
      ctx.send(200, {
        range: w.range,
        snapshot_at: micros(w.snapshot),
        from: micros(w.from),
        to: micros(w.snapshot),
        basis: 'strict_raw_report_entries',
        items,
        totals: { reported_bytes: String(reported), attributed_bytes: String(reported - unattributed), unattributed_bytes: String(unattributed) },
        ranking: { returned_bytes: String(returned), other_node_bytes: String(reported - returned) },
        quality: { invalid_report_count: 0, invalid_entry_count: 1 },
      })
    },

    // 带 identity 参数（任何值）直接 422
    'GET /v1/dashboard/traffic/users': (ctx) => {
      if (ctx.query.has('identity')) return ctx.fail(422, 'validation_failed', '用户流量排行只提供脱敏邮箱')
      const w = trafficWindow(ctx)
      if (!w) return
      const all = USER_ROWS.map((u, i) => ({
        user_id: u.user_id,
        email_masked: u.email_masked,
        ...bytes(u.gb, w.scale, BigInt(10 + i)),
        subscription_count: u.subs,
        contributing_entry_count: 900 - i * 90,
        last_report_at: micros(new Date(w.snapshot.getTime() - (i + 2) * 60_000)),
      }))
      const items = all.slice(0, w.limit)
      const attributed = all.reduce((s, u) => s + BigInt(u.total_bytes), 0n) + 2_000n * GiB * w.scale
      const unattributed = 37n * GiB * w.scale
      const returned = items.reduce((s, u) => s + BigInt(u.total_bytes), 0n)
      ctx.send(200, {
        range: w.range,
        snapshot_at: micros(w.snapshot),
        from: micros(w.from),
        to: micros(w.snapshot),
        basis: 'strict_raw_report_entries',
        items,
        totals: { reported_bytes: String(attributed + unattributed), attributed_bytes: String(attributed), unattributed_bytes: String(unattributed) },
        ranking: { returned_bytes: String(returned), other_user_bytes: String(attributed - returned) },
        quality: { invalid_report_count: 0, invalid_entry_count: 1 },
      })
    },

    // state / components 必回，8 个组件总在
    'GET /v1/system/diagnostics': (ctx) => ctx.send(200, {
      observed_at: mockDate().toISOString(),
      fields: [
        { section: 'serve', key: 'go', label: 'Go 工具链', value: 'go1.26.10', unit: '', source: 'runtime.Version', state: 'ok' },
        { section: 'serve', key: 'http_active', label: '活跃 HTTP 请求（含长连接）', value: '3', unit: '个', source: 'Prometheus / pandora_http_inflight_requests', state: 'ok' },
        { section: 'worker', key: 'workers', label: 'worker 进程', value: '1', unit: '个', source: 'asynq Inspector 心跳', state: 'ok' },
        { section: 'node', key: 'online', label: '心跳在线节点', value: '8', unit: '个', source: 'node.ReportNodeCounts', state: 'ok' },
        { section: 'node', key: 'users_sync_delay', label: '用户同步延迟', value: '未采集', unit: '', source: '暂无准确观测来源', state: 'unknown' },
      ],
    }),
    // 各表占用（report/handler 的 tableSizes）：虚构的演示数，从大到小
    'GET /v1/system/table-sizes': (ctx) => {
      const mb = 1 << 20
      const rows: [string, number][] = [
        ['node_traffic_reports', 180 * mb], ['node_user_traffic_hourly', 150 * mb], ['access_daily', 90 * mb], ['node_metrics', 60 * mb],
        ['access_windows', 40 * mb], ['subscription_usage_daily', 12 * mb], ['node_usage_daily', 30 * mb], ['node_defense_hourly', 25 * mb],
        ['access_packed_daily', 20 * mb], ['node_alive_ips', 18 * mb], ['audit_events', 16 * mb], ['subscription_fetch_log', 14 * mb],
        ['notification_deliveries', 6 * mb], ['guard_events', 4 * mb], ['node_traffic_hourly', 3 * mb], ['users', 2 * mb],
      ]
      ctx.send(200, { tables: rows.sort((a, b) => b[1] - a[1]).map(([name, bytes]) => ({ name, bytes })) })
    },
    'GET /v1/system/status': (ctx) => {
      const now = mockNow()
      const nodeCounts = reportNodeCounts()
      const config_lagging = 0
      const nodeFabricState = nodeCounts.online < nodeCounts.total || config_lagging > 0 ? 'warn' : 'ok'
      const files = Array.from({ length: 10 }, (_, i) => {
        const at = new Date(now - (i * 24 + 5) * 3_600_000)
        return {
          name: `pandora-postgres-${at.toISOString().slice(0, 19).replace(/[-:]/g, '')}Z.dump.age`,
          size: 412_000_000 - i * 1_800_000,
          created_at: at.toISOString(),
          has_checksum: i !== 7,
          has_seal: i !== 7 && i !== 8,
        }
      })
      ctx.send(200, {
        backup: {
          dir: '/var/backups/pandora',
          readable: true,
          count: files.length,
          total_bytes: files.reduce((s, f) => s + f.size, 0),
          latest: files[0],
          latest_age_hours: 5,
          stale: false,
          missing_checksum: 1,
          missing_seal: 2,
          recent: files.slice(0, 5),
          identity_configured: true,
          offsite_configured: false,
        },
        database: { size_bytes: 3_418_000_000, connections: 23, max_connections: 200 },
        state: 'degraded',
        build: { version: 'v2026.12.18', commit: 'dd53952b3ae6a6e35794c8f3a5979486fa6852fd' },
        components: [
          { key: 'postgres', state: 'ok', latency_ms: 3.2, metrics: { size_bytes: 3_418_000_000, connections: 23, max_connections: 200 } },
          { key: 'redis', state: 'ok', latency_ms: 0.4, metrics: {} },
          { key: 'node_fabric', state: nodeFabricState, metrics: { total: nodeCounts.total, online: nodeCounts.online, config_lagging } },
          { key: 'payment_callbacks', state: 'ok', metrics: { pending: 0 } },
          {
            key: 'payment_channels',
            state: 'warn',
            metrics: {
              providers: 2,
              failed: 1,
              last_run_minutes: 3,
              results: [
                { code: 'epay', name: '示例易支付', ok: true, reason: '', latency_ms: 180 },
                { code: 'btcpay', name: '示例 BTCPay', ok: false, reason: '渠道在规定时间内没有应答', latency_ms: 10000 },
              ],
            },
            message: '支付渠道刚才没连通，5 分钟后复测：示例 BTCPay（渠道在规定时间内没有应答）',
          },
          { key: 'mail', state: 'warn', metrics: { queued: 214, retrying: 21, failed_total: 9, failed_24h: 2, sent_24h: 1_830, oldest_wait_minutes: 12, sent_p50_seconds: 4, sent_p95_seconds: 95 }, message: 'SMTP 连接超时，正在重试' },
          { key: 'telegram', state: 'ok', metrics: { queued: 48, retrying: 0, failed_total: 0, failed_24h: 0, sent_24h: 312, oldest_wait_minutes: 0, sent_p50_seconds: 1, sent_p95_seconds: 3 } },
          { key: 'sse', state: 'ok', metrics: { connections: 38 } },
          { key: 'backup', state: 'warn', metrics: { latest_age_hours: 5, stale: false, identity_configured: true, offsite_configured: false } },
          { key: 'disk', state: 'ok', metrics: { used_percent: 30, free_bytes: 339_000_000_000 } },
          { key: 'jobs', state: 'ok', metrics: { last_run_minutes: 12 } },
          { key: 'task_queues', state: 'ok', metrics: { workers: 1, pending: 3, active: 1, retry: 0, archived: 4, failed_today: 0, oldest_wait_seconds: 2 } },
          { key: 'subscription_pull', state: 'ok', metrics: { last_pull_minutes: 1 } },
          {
            key: 'tls_certs',
            state: 'warn',
            metrics: {
              domains: 2,
              min_days_left: 9,
              hosts: [
                { host: 'example.test', addresses: ['192.0.2.10'], days_left: 9, error: '' },
                { host: 'sub.example.test', addresses: ['192.0.2.11', '2001:db8::11'], days_left: 71, error: '' },
              ],
            },
            message: '证书需要关注：example.test（剩 9 天）',
          },
          { key: 'node_access', state: 'warn', metrics: { stale: 1, lossy: 0 }, message: '节点访问留证需要关注（很久没上报：示例节点）' },
          {
            key: 'geo_db',
            state: 'ok',
            metrics: {
              oldest_days: 14,
              dbs: [
                { name: 'ip2region IPv4 库', built_on: '2026-10-28', days_old: 14 },
                { name: 'DB-IP 城市库', built_on: '2026-11-01', days_old: 10 },
                { name: '纯真库（无自动更新）', built_on: '2024-09-25', days_old: 777 },
              ],
            },
          },
          { key: 'business_activity', state: 'ok', metrics: { paid_14d: 412, paid_last_hours: 1, signups_6h: 23, signups_typical: 21, pulls_6h: 5_120, pulls_typical: 4_980 } },
        ],
      })
    },

    // active_users 必回；days 1–90，非法按 14
    'GET /v1/stats/timeseries': (ctx) => {
      const raw = ctx.query.get('days')
      const n = isInt(raw) ? Number(raw) : 14
      const days = n >= 1 && n <= 90 ? n : 14
      const points = []
      for (let i = days - 1; i >= 0; i--) {
        const idx = Math.floor(mockNow() / DAY_MS) - i
        const registered = Math.max(0, Math.round(70 + 50 * wave(idx, 5)))
        points.push({
          day: localDate(i).slice(5),
          registered,
          logins: Math.round(2_400 + 900 * wave(idx, 4)),
          orders: Math.round(140 + 60 * wave(idx, 6)),
          unique_ips: Math.round(1_900 + 700 * wave(idx, 7)),
          active_users: Math.round(5_200 + 2_600 * wave(idx, 2)),
        })
      }
      ctx.send(200, { points })
    },
  },
}
