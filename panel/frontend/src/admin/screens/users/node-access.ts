// 用户详情「节点访问」页签的纯函数：日期区间、缺口原因文案、目标与端口的显示。
import { formatClock } from '../../../core/format'
import { networkLabel } from '../security/trace'
import type { NodeAccessItem } from './schemas'

/** 区间选项：天数含今天（UTC 日），后端区间最长 31 天 */
export const ACCESS_RANGES = [
  { value: '1', label: '今天' },
  { value: '3', label: '近 3 天' },
  { value: '7', label: '近 7 天' },
  { value: '31', label: '近 31 天' },
] as const
export type AccessRange = (typeof ACCESS_RANGES)[number]['value']

const DAY_MS = 86_400_000

/**
 * 把一行的活跃分钟区间显示成本地时间：「09:12–09:15、13:40」，最多列 3 段，其余写「等 N 段」。
 * day 是 UTC 日期，区间是 UTC 分钟序号；旧行（没有分钟信息）返回空串，由调用方退回显示首末时间。
 */
export function activeText(day: string, active: ReadonlyArray<readonly [number, number]>, tz?: string): string {
  const base = Date.parse(day + 'T00:00:00Z')
  const seg = (s: readonly [number, number]) => {
    const a = formatClock(new Date(base + s[0] * 60_000), tz)
    return s[0] === s[1] ? a : a + '–' + formatClock(new Date(base + s[1] * 60_000), tz)
  }
  const shown = active.slice(0, 3).map(seg).join('、')
  return active.length > 3 ? shown + ` 等 ${active.length} 段` : shown
}

function utcDay(t: number): string {
  return new Date(t).toISOString().slice(0, 10)
}

/** 日汇总按 UTC 日归档，所以区间也按 UTC 日算：今天往前数 days 天（含今天） */
export function accessRange(days: AccessRange, now: Date): { from: string; to: string } {
  const n = Number(days)
  return { from: utcDay(now.getTime() - (n - 1) * DAY_MS), to: utcDay(now.getTime()) }
}

/** 节点记录器写下的缺口原因（pdnd/access/recorder.go 的 Gap*）；不认识的原样显示 */
const GAP_REASONS: Record<string, string> = {
  queue_full: '记录队列瞬时满了，丢了几条',
  disk_error: '节点写盘失败，最旧的记录丢了',
  disk_full: '节点留证目录满了，最旧的记录丢了',
}
export function gapReasonText(reason: string): string {
  return GAP_REASONS[reason] ?? reason
}

/** 把同一天同原因的缺口合并成一行文案（服务器数、窗口数、丢的条数） */
export function gapLines(gaps: ReadonlyArray<{ server_id: string; day: string; reason: string; windows: number; lost: number }>): string[] {
  const by = new Map<string, { day: string; reason: string; servers: Set<string>; windows: number; lost: number }>()
  for (const g of gaps) {
    const key = `${g.day}|${g.reason}`
    const cur = by.get(key) ?? { day: g.day, reason: g.reason, servers: new Set<string>(), windows: 0, lost: 0 }
    cur.servers.add(g.server_id)
    cur.windows += g.windows
    cur.lost += g.lost
    by.set(key, cur)
  }
  return [...by.values()]
    .sort((a, b) => b.day.localeCompare(a.day) || a.reason.localeCompare(b.reason))
    .map((g) => `${g.day} ${gapReasonText(g.reason)}（${g.servers.size} 台服务器、${g.windows} 个时间窗${g.lost > 0 ? `、约 ${g.lost} 条` : ''}）`)
}

/** 目标端口：0 表示没有端口概念（只有 IP 的 ICMP 之类），不显示 */
export function accessTarget(it: Pick<NodeAccessItem, 'dst' | 'port' | 'network'>): string {
  return `${it.dst}${it.port > 0 ? `:${it.port}` : ''} · ${it.network.toUpperCase()}`
}

export function accessSourceText(it: Pick<NodeAccessItem, 'src_masked' | 'geo' | 'network_kind'>): string {
  const extra = [it.geo, networkLabel(it.network_kind)].filter(Boolean).join(' · ')
  return extra ? `${it.src_masked}（${extra}）` : it.src_masked
}

/** 首末两个时刻（YYYY-MM-DD HH:mm）写成一段：和这一行同一天的省掉日期 */
export function spanText(day: string, first: string, last: string): string {
  const short = (t: string) => (t.startsWith(day) ? t.slice(11) : t.slice(5))
  return `${short(first)} – ${short(last)}`
}
