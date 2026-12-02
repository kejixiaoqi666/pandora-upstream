import { formatBytes } from '../../../core/format'

const DAY_MS = 86_400_000

/** 商品容量这类整数值去掉无意义的小数零：50.0 GB → 50 GB、1.00 TB → 1 TB；其余同 formatBytes */
export const compactBytes = (bytes: number) => formatBytes(Math.max(0, Math.round(bytes))).replace(/\.0+ /, ' ')

/** core/format 的 formatBytes 拆成数字与单位，给「大数字 + 小单位」的排版用：218 GB → ['218', 'GB'] */
export function bytesParts(bytes: number): [string, string] {
  const [num = '0', unit = 'B'] = formatBytes(Math.max(0, Math.round(bytes))).split(' ')
  return [num, unit]
}

/** 距离某时刻还有几天（向上取整，过去为 0）。 */
function daysUntil(at: string | Date, now: Date = new Date()): number {
  const t = typeof at === 'string' ? new Date(at).getTime() : at.getTime()
  return Math.max(0, Math.ceil((t - now.getTime()) / DAY_MS))
}

const pad = (n: number) => String(n).padStart(2, '0')

/**
 * 日期 YYYY-MM-DD。给了 timeZone（按日用量接口回的切日时区，修订 R48 / R50）就按它，
 * 让到期日、重置日与用量柱的日期同一口径；没给或时区名无效时用浏览器本地时区。
 */
export function formatDate(at: string | Date, timeZone?: string): string {
  const d = typeof at === 'string' ? new Date(at) : at
  if (timeZone) {
    try {
      return new Intl.DateTimeFormat('en-CA', { timeZone, year: 'numeric', month: '2-digit', day: '2-digit' }).format(d)
    } catch {
      // 落到本地时区
    }
  }
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

/** 日期 MM-DD，时区口径同 formatDate */
export const shortDate = (at: string | Date, timeZone?: string) => formatDate(at, timeZone).slice(5)

// ---------------------------------------------------------------------------
// 流量额度：quotas[] 里 metric = traffic.bytes 的那一行。现有接口不带周期字段，
// 待补字段上线后同一指标可能有多行，取周期覆盖当前时刻的那行。
// ---------------------------------------------------------------------------
interface QuotaLike {
  metric: string
  limit: number | null
  consumed: number
  remaining: number | null
  bonus_bytes?: number
  period_start?: string | null
  period_end?: string | null
}

const TRAFFIC_METRIC = 'traffic.bytes'

export function pickTrafficQuota<Q extends QuotaLike>(quotas: readonly Q[], now: Date = new Date()): Q | null {
  const rows = quotas.filter((q) => q.metric === TRAFFIC_METRIC)
  const t = now.getTime()
  const current = rows.find(
    (q) => (!q.period_start || new Date(q.period_start).getTime() <= t) && (!q.period_end || new Date(q.period_end).getTime() > t),
  )
  return current ?? rows[0] ?? null
}

export interface TrafficSummary {
  used: number
  /** 上限 + 送的；null = 不限 */
  total: number | null
  /** 还能用；null = 不限 */
  remaining: number | null
  /** 送的流量 */
  bonus: number
  /** 已用 / 总量，不限时为 0 */
  ratio: number
}

/** 契约映射：total = limit + bonus_bytes（limit 为 null 则不限）；remaining = max(0, total - consumed)。 */
export function trafficSummary(quota: QuotaLike | null): TrafficSummary | null {
  if (!quota) return null
  const bonus = quota.bonus_bytes ?? 0
  if (quota.limit === null) {
    return { used: quota.consumed, total: null, remaining: null, bonus, ratio: 0 }
  }
  const total = quota.limit + bonus
  const remaining = Math.max(0, total - quota.consumed)
  const ratio = total > 0 ? Math.min(1, quota.consumed / total) : 1
  return { used: quota.consumed, total, remaining, bonus, ratio }
}

/**
 * 下次重置时刻：一次性套餐不重置；否则 next_reset_at 优先，其次是额度行的周期末，
 * 再其次是按日用量接口的 period_end（它的窗口就是当前流量周期，修订 R47）。
 */
export function resetAtOf(
  sub: { plan_kind?: string; next_reset_at?: string | null },
  quota: { period_end?: string | null } | null,
  usage: { period_end: string | null } | undefined,
): string | null {
  if (sub.plan_kind === 'one_time') return null
  return sub.next_reset_at ?? quota?.period_end ?? usage?.period_end ?? null
}

// ---------------------------------------------------------------------------
// 预测：「按目前的速度…」。可用量 = 套餐剩余；不够用时文案保持「…比重置早。」
// ---------------------------------------------------------------------------
interface Projection {
  text: string
  short: boolean
}

/**
 * 订阅套餐的期限是下次重置（resetAt）；一次性套餐没有重置，有到期日（expiresAt）时按到期日算，永久的两个都是 null。
 */
export function projectUsage(
  summary: TrafficSummary,
  avgDailyBytes: number,
  resetAt: string | null,
  now: Date = new Date(),
  expiresAt: string | null = null,
): Projection {
  if (summary.total === null) return { text: '本期流量不限量。', short: false }
  if (avgDailyBytes <= 0) return { text: '本期还没有产生用量。', short: false }
  const left = summary.remaining ?? 0
  const runout = Math.floor(left / avgDailyBytes)
  const horizon = resetAt ?? expiresAt
  if (!horizon) return { text: `按目前的速度，约 ${runout} 天后用完。`, short: runout <= 7 }
  const what = resetAt ? '重置' : '到期'
  const projected = summary.used + avgDailyBytes * daysUntil(horizon, now)
  if (projected >= (summary.total ?? 0) * 0.95) {
    return { text: `按目前的速度，约 ${runout} 天后用完，比${what}早。`, short: true }
  }
  const span = resetAt ? '本期' : '到期前'
  return { text: `按目前的速度，${span}预计用到 ${formatBytes(Math.round(projected))}，够用。`, short: false }
}

// ---------------------------------------------------------------------------
// 本期用量柱：days[] 是到今天为止（含今天）的每日字节，日期是接口所用时区的
// YYYY-MM-DD；period_end 之前剩下的日子画成灰色矮柱「未到」。
// ---------------------------------------------------------------------------
interface UsageBar {
  date: string
  /** null = 未到 */
  bytes: number | null
  today: boolean
  /** 相对最高柱的百分比，0–100 */
  height: number
}

interface UsageBars {
  bars: UsageBar[]
  start: string
  /** 右端标签：有周期末为「MM-DD 重置」 */
  endLabel: string
  range: string
}

const MAX_BARS = 93

function addDays(ymd: string, n: number): string {
  const [y, m, d] = ymd.split('-').map(Number) as [number, number, number]
  const t = new Date(Date.UTC(y, m - 1, d + n))
  return `${t.getUTCFullYear()}-${pad(t.getUTCMonth() + 1)}-${pad(t.getUTCDate())}`
}

export function buildUsageBars(usage: { timezone: string; period_end: string | null; days: ReadonlyArray<{ date: string; bytes: number }> }): UsageBars {
  const days = usage.days.slice(-MAX_BARS)
  const last = days[days.length - 1]?.date
  const endDate = usage.period_end ? formatDate(usage.period_end, usage.timezone) : null
  const future: string[] = []
  if (last && endDate) {
    for (let d = addDays(last, 1); d < endDate && days.length + future.length < MAX_BARS; d = addDays(d, 1)) future.push(d)
  }
  const max = Math.max(1, ...days.map((d) => d.bytes))
  const bars: UsageBar[] = [
    ...days.map((d) => ({ date: d.date, bytes: d.bytes, today: d.date === last, height: (d.bytes / max) * 100 })),
    ...future.map((date) => ({ date, bytes: null, today: false, height: 0 })),
  ]
  const start = days[0]?.date.slice(5) ?? ''
  const end = endDate ? endDate.slice(5) : (last?.slice(5) ?? '')
  return { bars, start, endLabel: endDate ? `${end} 重置` : end, range: start && end ? `${start} 至 ${end}` : '' }
}
