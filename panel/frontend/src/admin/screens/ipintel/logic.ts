import { formatCount } from '../../../core/format'
import type { TagTone } from '../../../ui'
import { IP_CATS, type IPCat, type IPSource, type IPSummary, type IPTopEntry } from './schemas'

// 页面上的纯函数：文案、时长、图形几何。组件只负责摆放。

export const CAT_LABEL: Readonly<Record<string, string>> = {
  scan: '扫描器与端口扫描',
  probe: '协议探测',
  auth: '认证攻击',
  datacenter: '机房网络',
  persistent: '高频持续',
  manual: '管理员手工',
  other: '其他',
}

export const DUR_LABEL: Readonly<Record<string, string>> = {
  lt_1h: '不到 1 小时',
  lt_24h: '1 小时到 1 天',
  lt_7d: '1 到 7 天',
  ge_7d: '7 天及以上',
}

export const STATUS_LABEL = { live: '生效中', pending: '待确认', expired: '已到期', revoked: '已撤销' } as const

export function statusTone(s: IPSource['status']): TagTone {
  return s === 'live' ? 'danger' : s === 'pending' ? 'warn' : 'neutral'
}

/** 「2 分钟」→「2 分钟前」；「刚刚」与日期（06-12）原样 */
export function agoText(rel: string): string {
  return /(分钟|小时)$/.test(rel) ? `${rel}前` : rel
}

export const ORIGIN_LABEL: Readonly<Record<string, string>> = { manual: '管理员手工', auto: '系统自动' }

export const OWNER_FROM_LABEL: Readonly<Record<string, string>> = { qqwry: '纯真', fallback: '补漏' }

export type StatusFilter = 'all' | 'live' | 'repeat' | 'pending' | 'ended'
export const STATUS_FILTERS: readonly StatusFilter[] = ['all', 'live', 'repeat', 'pending', 'ended']
export const STATUS_FILTER_LABEL: Readonly<Record<StatusFilter, string>> = { all: '全部', live: '生效中', repeat: '重复被封', pending: '待确认', ended: '已到期' }

/** 接口的 status 参数：全部不传 */
export const statusParam = (f: StatusFilter): string | undefined => (f === 'all' ? undefined : f)

export type SortKey = 'recent' | 'bans' | 'duration'
export const SORT_LABEL: Readonly<Record<SortKey, string>> = { recent: '最近被封', bans: '封得最多', duration: '封得最久' }

/** 秒 → 「3 小时」「2 天 4 小时」「45 分钟」；不到 1 分钟写「不到 1 分钟」，0 写「—」 */
export function formatSpan(seconds: number): string {
  if (seconds <= 0) return '—'
  if (seconds < 60) return '不到 1 分钟'
  const d = Math.floor(seconds / 86400)
  const h = Math.floor((seconds % 86400) / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  if (d > 0) return h > 0 ? `${d} 天 ${h} 小时` : `${d} 天`
  if (h > 0) return m > 0 && h < 6 ? `${h} 小时 ${m} 分` : `${h} 小时`
  return `${m} 分钟`
}

/** 较昨日的变化：「+3」「-2」「持平」 */
export function deltaText(now: number, before: number): string {
  const d = now - before
  return d === 0 ? '持平' : d > 0 ? `+${d}` : String(d)
}

/** 占比百分数，整数；总数为 0 返回 0 */
export function share(n: number, total: number): number {
  return total <= 0 ? 0 : Math.round((n / total) * 100)
}

export interface TrendBar {
  day: string
  total: number
  /** 自下而上的各归类段：高度占整张图高度的比例（0–1） */
  segs: { cat: IPCat; n: number; from: number; h: number }[]
}

/** 堆叠柱：最高的一天顶到满格（至少按 1 算，全 0 时不除零） */
export function trendBars(trend: IPSummary['trend']): { bars: TrendBar[]; max: number } {
  const max = Math.max(1, ...trend.map((d) => d.total))
  const bars = trend.map((d) => {
    let acc = 0
    const segs: TrendBar['segs'] = []
    for (const cat of IP_CATS) {
      const n = d.by_cat[cat]
      if (n <= 0) continue
      segs.push({ cat, n, from: acc / max, h: n / max })
      acc += n
    }
    return { day: d.day, total: d.total, segs }
  })
  return { bars, max }
}

/** 「2026-11-20」→「11-20」 */
export const shortDay = (day: string): string => day.slice(5)

export interface DonutArc {
  key: string
  n: number
  /** SVG strokeDasharray 的两段（弧长、其余），周长按 100 记 */
  dash: [number, number]
  /** 起点偏移（百分比，负数；从 12 点钟方向顺时针） */
  offset: number
}

/** 环形图：周长记为 100，每段占百分比；总数为 0 返回空 */
export function donutArcs(items: readonly { key: string; n: number }[]): DonutArc[] {
  const total = items.reduce((s, i) => s + i.n, 0)
  if (total <= 0) return []
  let acc = 0
  const out: DonutArc[] = []
  for (const i of items) {
    if (i.n <= 0) continue
    const len = (i.n / total) * 100
    out.push({ key: i.key, n: i.n, dash: [len, 100 - len], offset: acc === 0 ? 0 : -acc })
    acc += len
  }
  return out
}

/** 近 30 天小柱：把每天的事件数换成 0–1 的高度（最高的一天为 1；全 0 返回全 0） */
export function sparkHeights(daily: readonly number[]): number[] {
  const max = Math.max(0, ...daily)
  return daily.map((n) => (max <= 0 ? 0 : n / max))
}

/** 「做了什么」标签：场景名 + 次数 */
export const actionText = (label: string, events: number): string => `${label} ${formatCount(events)}`

/** 被封次数列的第二行：累计实际封了多久；设定时长另写 */
export function banSpanText(s: Pick<IPSource, 'eff_seconds' | 'set_seconds'>): string {
  return `累计 ${formatSpan(s.eff_seconds)}`
}

/** 当前状态列的第二行：生效中写到什么时候，其余写上次被封是什么时候由组件给 */
export function untilText(s: Pick<IPSource, 'status' | 'live_until'>, fmt: (iso: string) => string): string {
  return s.status === 'live' && s.live_until ? `至 ${fmt(s.live_until)}` : ''
}

export type TopMetric = 'bans' | 'events'
export const TOP_METRICS: readonly TopMetric[] = ['bans', 'events']
export const TOP_METRIC_LABEL: Readonly<Record<TopMetric, string>> = { bans: '被封次数', events: '命中事件数' }

/** 排行条的长度：最大值顶满，其余按比例，有数的至少留 2%；全 0 返回全 0 */
export function topBarWidths(values: readonly number[]): number[] {
  const max = Math.max(0, ...values)
  return values.map((n) => (max <= 0 || n <= 0 ? 0 : Math.max(2, Math.round((n / max) * 100))))
}

/** 排行行的排序值：被封次数或事件数 */
export const topValue = (e: Pick<IPTopEntry, 'bans' | 'events'>, m: TopMetric): number => (m === 'bans' ? e.bans : e.events)

/** 排行行的第二行：另一个口径的数、被限速的事件与涉及的服务器 */
export function topDetailText(e: Pick<IPTopEntry, 'bans' | 'events' | 'throttled' | 'servers'>, m: TopMetric): string {
  const parts: string[] = []
  parts.push(m === 'bans' ? `命中 ${formatCount(e.events)} 次` : `被封 ${e.bans} 次`)
  if (e.throttled > 0) parts.push(`被限速 ${formatCount(e.throttled)}`)
  if (e.servers > 0) parts.push(`${e.servers} 台服务器`)
  return parts.join(' · ')
}

/** 排行点一行：被封过的在档案里搜它；没被封过的档案里没有，只能去溯源。
 *  IPv6 单个地址（/128）被封是按 /64 记的，档案里搜不到这个地址文本，也去溯源 */
export const topOpensArchive = (e: Pick<IPTopEntry, 'bans' | 'prefix'>): boolean => e.bans > 0 && !e.prefix.endsWith('/128')

/** 溯源页的地址：IPv4 /32 与 IPv6 /64 去掉掩码，按 IP 打开画像抽屉 */
export function traceQuery(prefix: string): { ip: string } {
  const [addr = prefix, bits] = prefix.split('/')
  return { ip: bits === '32' || bits === '128' || bits === '64' ? addr : prefix }
}
