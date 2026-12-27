import type { MockContext, MockModule } from '../types.ts'
import { mockNow } from '../clock.ts'
import { nodeTrafficRows } from './nodes.ts'
import { accessEvidenceEnabled } from './security.ts'

// ---------------------------------------------------------------------------
// 流量统计（v1/dashboard/traffic/*）：照 Go 的 report/service/traffic.go。每个节点每小时的字节由节点与时刻算出来，
// 同一小时哪个时间段里看都一样，按天、按月、累计加起来对得上。站点时区固定东八区。
// ---------------------------------------------------------------------------
const HOUR = 3_600_000
const DAY = 24 * HOUR
const TZ = 8 * HOUR
const GiB = 1024 ** 3
/** 最早的记录：节点流量 130 天前，用户明细只留 90 天 */
const NODE_DAYS = 130
const USER_DAYS = 90

const USER_ROWS = [
  { user_id: '1a2b3c41-0000-4000-8000-000000000001', email_masked: 'z***@example.net', gb: 312, subs: 1 },
  { user_id: '1a2b3c42-0000-4000-8000-000000000002', email_masked: 'k***@mail.example.net', gb: 268, subs: 2 },
  { user_id: '1a2b3c43-0000-4000-8000-000000000003', email_masked: 'w***@example.org', gb: 221, subs: 1 },
  { user_id: '1a2b3c44-0000-4000-8000-000000000004', email_masked: 'm***@example.com', gb: 189, subs: 1 },
  { user_id: '1a2b3c45-0000-4000-8000-000000000005', email_masked: 'y***@mail.example.com', gb: 152, subs: 3 },
  { user_id: '1a2b3c46-0000-4000-8000-000000000006', email_masked: '***', gb: 97, subs: 1 },
]

/** 网站排行：每天多少份订阅去过；有访问记录的一天 40 份，留证 12 天前才打开 */
const SITE_ROWS: Array<[string, number]> = [
  ['example.com', 34], ['video.example', 31], ['chat.example', 27], ['example.org', 22], ['music.example', 16], ['example.net', 12],
  ['code.example', 9], ['shop.example', 7], ['news.example', 5], ['game.example', 3],
]
const SITE_DAYS = 12
const SITE_DAY_USERS = 40

/** 当地第几天（1970-01-01 为 0）与它的日期串 */
const today = () => Math.floor((mockNow() + TZ) / DAY)
const dateOf = (day: number) => new Date(day * DAY).toISOString().slice(0, 10)
const dayOf = (date: string) => Date.parse(`${date}T00:00:00Z`) / DAY

interface Source {
  id: string
  base: number // 一天的大致字节
  first: number // 有流量的第一天、最后一天
  last: number
}

function nodeSources(): Array<Source & { name: string; display_name: string | null; country_code: string | null; deleted: boolean }> {
  const t = today()
  const live = nodeTrafficRows().map((n, i) => ({
    id: n.node_id, name: n.name, display_name: n.display_name, country_code: n.country_code, deleted: false, base: n.bytes_24h,
    // 流量最小的那个是上周才建的
    first: i === 4 ? t - 6 : t - NODE_DAYS + i * 9, last: t,
  }))
  const gone = { id: '7d0f0000-0000-4000-8000-0000000000de', name: '首尔 01（旧）', display_name: null, country_code: 'KR', deleted: true, base: 700 * GiB, first: t - NODE_DAYS, last: t - 40 }
  return [...live, gone]
}

/** 某一小时的字节：晚上多、凌晨少，每天有起伏；当前这一小时按过了几分算 */
function hourBytes(s: Source, seed: number, hour: number): number {
  const day = Math.floor(hour / 24)
  if (day < s.first || day > s.last) return 0
  const now = (mockNow() + TZ) / HOUR
  if (hour > now) return 0
  const shape = 1 + 0.75 * Math.sin((((hour % 24) - 15) / 24) * 2 * Math.PI)
  const wobble = 1 + 0.22 * Math.sin(day * 0.9 + seed * 2) + 0.12 * Math.sin(day * 0.37 + seed)
  return Math.round((s.base / 24) * shape * wobble * Math.min(1, now - hour))
}

const split = (total: number, i: number) => {
  const upload = Math.floor((total * (8 + i)) / 100)
  return { upload_bytes: String(upload), download_bytes: String(total - upload), total_bytes: String(total) }
}
const add = (rows: Array<{ upload_bytes: string; download_bytes: string }>) => {
  const sum = (k: 'upload_bytes' | 'download_bytes') => rows.reduce((n, r) => n + BigInt(r[k]), 0n)
  const [up, down] = [sum('upload_bytes'), sum('download_bytes')]
  return { upload_bytes: String(up), download_bytes: String(down), total_bytes: String(up + down) }
}

/** 解析时间段；不合法时已回 422 并返回 null。since 是最早有记录的那天，没有为 null */
function windowOf(ctx: MockContext, since: number | null) {
  const period = ctx.query.get('period') || 'month'
  const t = today()
  const monthStart = dayOf(`${dateOf(t).slice(0, 7)}-01`)
  const base = { period, since: since === null ? null : dateOf(since) }
  const win = (from: number, to: number) => ({ ...base, from, to })
  switch (period) {
    case 'today': return win(t, t)
    case '7d': return win(t - 6, t)
    case 'month': return win(monthStart, t)
    case 'last_month': return win(dayOf(`${dateOf(monthStart - 1).slice(0, 7)}-01`), monthStart - 1)
    case 'all': return win(since ?? t, t)
    case 'custom': {
      const fields: Record<string, string> = {}
      const read = (k: 'from' | 'to') => {
        const v = ctx.query.get(k) ?? ''
        const d = /^\d{4}-\d{2}-\d{2}$/.test(v) ? dayOf(v) : Number.NaN
        if (Number.isNaN(d)) fields[k] = '请选择日期'
        else if (d > t) fields[k] = '不能晚于今天'
        return d
      }
      const [from, to] = [read('from'), read('to')]
      if (Object.keys(fields).length === 0 && from > to) fields.to = '不能早于开始日期'
      if (Object.keys(fields).length === 0) return win(from, to)
      ctx.fail(422, 'validation_failed', '提交的内容有误，请检查', fields)
      return null
    }
    default:
      ctx.fail(422, 'validation_failed', '提交的内容有误，请检查', { period: '只支持 today、7d、month、last_month、all、custom' })
      return null
  }
}

export const traffic: MockModule = {
  routes: {
    'GET /v1/dashboard/traffic/nodes': (ctx) => {
      const only = ctx.query.get('node_id')
      const sources = nodeSources().map((s, i) => ({ s, i })).filter(({ s }) => !only || s.id === only)
      const since = sources.length ? Math.min(...sources.map(({ s }) => s.first)) : null
      const w = windowOf(ctx, since)
      if (!w) return
      const days = w.to - w.from + 1
      const unit = w.period === 'all' || days > 92 ? 'month' : days === 1 ? 'hour' : 'day'
      const start = Math.max(w.from, since ?? 0) * 24
      const end = Math.min((w.to + 1) * 24, Math.floor((mockNow() + TZ) / HOUR) + 1)
      const points = new Map<string, Array<ReturnType<typeof split>>>()
      const items = sources.map(({ s, i }) => {
        const mine = new Map<string, number>()
        for (let h = start; since !== null && h < end; h++) {
          const date = dateOf(Math.floor(h / 24))
          const at = unit === 'month' ? date.slice(0, 7) : unit === 'day' ? date : `${date}T${String(h % 24).padStart(2, '0')}`
          mine.set(at, (mine.get(at) ?? 0) + hourBytes(s, i, h))
        }
        const parts = [...mine].map(([at, total]) => {
          const b = split(total, i)
          points.set(at, [...(points.get(at) ?? []), b])
          return b
        })
        return { node_id: s.id, name: s.name, display_name: s.display_name, country_code: s.country_code, deleted: s.deleted, ...add(parts) }
      }).filter((x) => x.total_bytes !== '0').sort((a, b) => Number(BigInt(b.total_bytes) - BigInt(a.total_bytes)))
      ctx.send(200, {
        period: w.period, from: dateOf(w.from), to: dateOf(w.to), since: w.since, unit, ...add(items),
        points: [...points].map(([at, rows]) => ({ at, ...add(rows) })), items,
      })
    },

    // 数据来自访问留证：开关关着时没有记录（真后端关掉后旧的还能看，这里只演示没开过）
    'GET /v1/dashboard/traffic/sites': (ctx) => {
      const enabled = accessEvidenceEnabled()
      const since = enabled ? today() - SITE_DAYS : null
      const w = windowOf(ctx, since)
      if (!w) return
      const days = since === null ? 0 : Math.max(0, w.to - Math.max(w.from, since) + 1)
      const items = days === 0 ? [] : SITE_ROWS.map(([site, users]) => ({ site, users: users * days }))
      ctx.send(200, { period: w.period, from: dateOf(w.from), to: dateOf(w.to), since: w.since, enabled, users: days * SITE_DAY_USERS, items })
    },

    // 带 identity 参数（任何值）直接 422
    'GET /v1/dashboard/traffic/users': (ctx) => {
      if (ctx.query.has('identity')) return ctx.fail(422, 'validation_failed', '用户流量排行只提供脱敏邮箱')
      const since = today() - USER_DAYS
      const w = windowOf(ctx, since)
      if (!w) return
      const items = USER_ROWS.map((u, i) => {
        const s = { id: u.user_id, base: u.gb * GiB, first: since, last: today() }
        let total = 0
        for (let h = Math.max(w.from, since) * 24; h < (w.to + 1) * 24; h++) total += hourBytes(s, i + 7, h)
        return { user_id: u.user_id, email_masked: u.email_masked, subscription_count: u.subs, ...split(total, i) }
      }).filter((x) => x.total_bytes !== '0').sort((a, b) => Number(BigInt(b.total_bytes) - BigInt(a.total_bytes)))
      const all = add(items)
      // 榜上 6 人之外还有别的用户
      const rest = split(Number(BigInt(all.total_bytes)) * 3, 2)
      ctx.send(200, { period: w.period, from: dateOf(w.from), to: dateOf(w.to), since: w.since, ...add([all, rest]), items })
    },
  },
}
