import { formatBytes, formatPercent, trimDecimals } from '../../core/format'
import type { RouteQuery } from '../../core/router'
import type { NodeTraffic } from './schemas'

export const PERIOD_OPTIONS = [
  { value: 'today', label: '今天' },
  { value: '7d', label: '7 天' },
  { value: 'month', label: '本月' },
  { value: 'last_month', label: '上月' },
  { value: 'all', label: '累计' },
  { value: 'custom', label: '自定义' },
] as const
export type PeriodName = (typeof PERIOD_OPTIONS)[number]['value']

/** 选中的时间段，原样当接口参数；只有自定义带日期 */
export interface TrafficPeriod {
  period: PeriodName
  from?: string
  to?: string
}

const DAY = /^\d{4}-\d{2}-\d{2}$/

/** 时间段记在地址上：?flow=last_month，自定义再带 from、to；缺省本月不写 */
export function periodFromQuery(query: URLSearchParams): TrafficPeriod {
  const period = PERIOD_OPTIONS.find((o) => o.value === query.get('flow'))?.value ?? 'month'
  if (period !== 'custom') return { period }
  const from = query.get('from') ?? ''
  const to = query.get('to') ?? ''
  return DAY.test(from) && DAY.test(to) ? { period, from, to } : { period: 'month' }
}

export function periodToQuery(p: TrafficPeriod): RouteQuery {
  return { flow: p.period === 'month' ? null : p.period, from: p.from ?? null, to: p.to ?? null }
}

/** 改自定义日期的一头：不合法（没填完、晚于 max）回 null；起止颠倒时另一头跟到同一天 */
export function withDay(range: { from: string; to: string }, side: 'from' | 'to', day: string, max: string): { from: string; to: string } | null {
  if (!DAY.test(day) || day < '2000-01-01' || day > max) return null
  const next = { ...range, [side]: day }
  return next.from > next.to ? { from: day, to: day } : next
}

function dayText(day: string, year: string): string {
  const [y, m, d] = day.split('-')
  return `${y === year ? '' : `${y}年`}${Number(m)}月${Number(d)}日`
}

/** 实际有记录的起止：「12月1日 – 12月25日」，跨年才写年份 */
export function rangeText(t: Pick<NodeTraffic, 'from' | 'to' | 'since'>): string {
  const from = t.since !== null && t.since > t.from && t.since <= t.to ? t.since : t.from
  const year = from.slice(0, 4) === t.to.slice(0, 4) ? t.to.slice(0, 4) : ''
  return from === t.to ? dayText(t.to, year) : `${dayText(from, year)} – ${dayText(t.to, year)}`
}

/** 选的时间段有一截早于最早的记录时说一句，免得把没有记录当成没有流量；累计本来就从最早一天算，不说 */
export function sinceNote(t: Pick<NodeTraffic, 'period' | 'from' | 'to' | 'since'>): string | null {
  if (t.since === null || t.period === 'all' || t.since <= t.from) return null
  return `${dayText(t.since, t.to.slice(0, 4))}之前没有记录`
}

/** 桶的叫法：13:00、12月3日、2026年3月 */
export function bucketText(at: string, unit: NodeTraffic['unit']): string {
  if (unit === 'hour') return `${at.slice(11)}:00`
  if (unit === 'day') return dayText(at, at.slice(0, 4))
  return `${at.slice(0, 4)}年${Number(at.slice(5, 7))}月`
}

const UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB', 'EB']
/** 纵轴的顶（× 10^k 个单位）与等分数：等分后标签仍是短数 */
const NICE = [[1, 4], [2, 4], [3, 3], [4, 4], [5, 5], [6, 3], [8, 4], [10, 5]] as const

/** 纵轴：顶取 ≥ max 的整数刻度，labels 从顶到 0 等距 */
export function byteAxis(max: number): { top: number; labels: string[] } {
  const i = max < 1 ? 0 : Math.min(UNITS.length - 1, Math.floor(Math.log2(max) / 10))
  const unit = 1024 ** i
  const value = Math.max(max / unit, 1)
  const mag = 10 ** Math.floor(Math.log10(value))
  const [nice, steps] = NICE.find(([n]) => value <= n * mag)!
  const top = nice * mag
  return { top: top * unit, labels: Array.from({ length: steps + 1 }, (_, k) => (k === steps ? '0' : `${trimDecimals((top * (steps - k)) / steps, 2)} ${UNITS[i]}`)) }
}

export interface TrafficBar {
  at: string
  downPct: number
  upPct: number
  label: string
  detail: string
  /** 还没过完的这一小时、今天、本月 */
  partial: boolean
}

export interface TrafficChartView {
  labels: string[]
  bars: TrafficBar[]
  axis: string[]
  /** 按天看、不止一天时才有；今天没过完，不算进去 */
  average: string | null
}

const PARTIAL_AXIS = { hour: null, day: '今天', month: '本月' } as const

/** today 是浏览器的今天：只有自定义的时间段要靠它判断最后一格过完没有，别的由时间段本身决定 */
export function chartView(t: NodeTraffic, today: string): TrafficChartView {
  const { top, labels } = byteAxis(Math.max(0, ...t.points.map((p) => Number(p.total_bytes))))
  const pct = (v: string) => (Number(v) / top) * 100
  const n = t.points.length
  const open = n > 0 && (t.period === 'custom' ? t.to >= today : t.period !== 'last_month')
  const text = (i: number) => (open && i === n - 1 && PARTIAL_AXIS[t.unit]) || bucketText(t.points[i]!.at, t.unit)
  const days = open ? n - 1 : n
  const counted = BigInt(t.total_bytes) - (open ? BigInt(t.points[n - 1]!.total_bytes) : 0n)
  return {
    labels,
    bars: t.points.map((p, i) => ({
      at: p.at,
      downPct: pct(p.download_bytes),
      upPct: pct(p.upload_bytes),
      label: `${text(i)}${open && i === n - 1 ? '到现在' : ''} · ${formatBytes(p.total_bytes)}`,
      detail: `下行 ${formatBytes(p.download_bytes)}，上行 ${formatBytes(p.upload_bytes)}`,
      partial: open && i === n - 1,
    })),
    axis: n === 0 ? [] : n < 3 ? [...new Set([text(0), text(n - 1)])] : [text(0), text(Math.floor((n - 1) / 2)), text(n - 1)],
    average: t.unit === 'day' && n > 1 ? formatBytes(counted / BigInt(days)) : null,
  }
}

const shiftDays = (day: string, n: number) => new Date(Date.parse(`${day}T00:00:00Z`) + n * 86_400_000).toISOString().slice(0, 10)

export interface Comparison {
  label: string
  /** 拿哪几天比哪几天，放在悬停里 */
  hint: string
  /** 这一段里拿来比的字节 */
  current: bigint
  against: TrafficPeriod & { from: string; to: string }
}

/**
 * 跟上一段比：本月比上月同期，7 天比上周同期，上月比再前一个月。今天没过完，两边都不算今天。
 * 上一段没有完整记录、或上个月没有那么多天时不比（null）
 */
export function comparison(t: NodeTraffic): Comparison | null {
  const ongoing = t.period === 'month' || t.period === '7d'
  if (!ongoing && t.period !== 'last_month') return null
  const end = ongoing ? shiftDays(t.to, -1) : t.to
  if (end < t.from) return null
  const lastMonthEnd = shiftDays(t.from, -1)
  const lastMonth = `${lastMonthEnd.slice(0, 7)}-01`
  const [from, to] =
    t.period === '7d' ? [shiftDays(t.from, -7), shiftDays(end, -7)] : [lastMonth, t.period === 'month' ? `${lastMonth.slice(0, 8)}${end.slice(8)}` : lastMonthEnd]
  if (t.since === null || t.since > from || (t.period === 'month' && to > lastMonthEnd)) return null
  return {
    label: { month: '较上月同期', '7d': '较上周同期', last_month: '较前一个月' }[t.period as 'month' | '7d' | 'last_month'],
    hint: `${rangeText({ from: t.from, to: end, since: null })}，比 ${rangeText({ from, to, since: null })}`,
    current: BigInt(t.total_bytes) - (ongoing ? BigInt(t.points.at(-1)?.total_bytes ?? 0) : 0n),
    against: { period: 'custom', from, to },
  }
}

/** 占比，写法照显示规范（取整，不到 1% 写「<1%」） */
export function sharePct(part: bigint, whole: bigint): string {
  return formatPercent(whole <= 0n ? null : Number(part) / Number(whole))
}

/** 排行里条形的宽度：按第一名比；不到 5% 的只够在名次前露出一截，不画 */
export function barPct(part: bigint, max: bigint): number {
  const pct = max <= 0n ? 0 : (Number(part) / Number(max)) * 100
  return pct < 5 ? 0 : Number(trimDecimals(pct, 1))
}

/** 节点的本月、上月、累计：从「累计」那份按月的走势里取。还没建满两个月的，上月没有记录是 null */
export function monthFigures(all: NodeTraffic): { month: string; last: string | null; total: string } {
  const at = (key: string) => all.points.find((p) => p.at === key)?.total_bytes ?? null
  const [y, m] = all.to.split('-').map(Number) as [number, number]
  const last = m === 1 ? `${y - 1}-12` : `${y}-${String(m - 1).padStart(2, '0')}`
  return { month: at(all.to.slice(0, 7)) ?? '0', last: at(last), total: all.total_bytes }
}

/** 「10月3日起」：累计从哪天算 */
export function sinceText(all: Pick<NodeTraffic, 'since' | 'to'>): string | null {
  return all.since === null ? null : `${dayText(all.since, all.to.slice(0, 4))}起`
}

/** 节点排行：还在的逐个列（顺序照后端），已删除的只留个数与合计；一个都没删是 null */
export function splitDeleted(items: NodeTraffic['items']): { live: NodeTraffic['items']; deleted: { nodes: number; total: bigint } | null } {
  const gone = items.filter((n) => n.deleted)
  return {
    live: items.filter((n) => !n.deleted),
    deleted: gone.length === 0 ? null : { nodes: gone.length, total: gone.reduce((sum, n) => sum + BigInt(n.total_bytes), 0n) },
  }
}

export interface RegionTraffic {
  /** 两位地区代码；没设地区的节点归在 null */
  code: string | null
  nodes: number
  total: bigint
}

/** 按节点所在地区合并，流量从大到小；没设地区的排最后 */
export function regionTraffic(items: NodeTraffic['items']): RegionTraffic[] {
  const by = new Map<string | null, RegionTraffic>()
  for (const n of items) {
    const row = by.get(n.country_code) ?? { code: n.country_code, nodes: 0, total: 0n }
    by.set(n.country_code, { ...row, nodes: row.nodes + 1, total: row.total + BigInt(n.total_bytes) })
  }
  return [...by.values()].sort((a, b) => Number(a.code === null) - Number(b.code === null) || (a.total === b.total ? 0 : a.total > b.total ? -1 : 1))
}
