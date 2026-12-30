import { formatDate } from '../../../core/format'
import type { IconName } from '../../kit'

export type MessageTab = 'notifications' | 'unread' | 'announcements'

/** 页签写在地址的 ?tab=：unread 只看未读、announcements 公告，其余都是通知 */
export function messageTab(query: URLSearchParams): MessageTab {
  const tab = query.get('tab')
  return tab === 'announcements' || tab === 'unread' ? tab : 'notifications'
}

const TARGETS: Readonly<Record<string, string>> = {
  'order.paid': '/orders',
  'ticket.replied': '/tickets',
  'subscription.expiring': '/subs',
  'subscription.inactive_warning': '/subs',
  'subscription.inactive_paused': '/subs',
  'quota.warning': '/subs',
  'subscription.link_rotated': '/subs',
  'order.pending_created': '/orders',
  'order.late_applied': '/wallet',
}

/** 通知点开后跳到哪一页：服务端给了站内路径（如续费页）用它，否则按 code；不认识的 code 返回 null，只标已读不跳转 */
export const notificationTarget = (code: string, target?: string | null): string | null =>
  target && target.startsWith('/') && !target.startsWith('//') ? target : (TARGETS[code] ?? null)

// ---------------------------------------------------------------------------
// 样稿 .nt：每条左侧一个圆形图标，按 code 取；不认识的 code 用铃铛兜底
// ---------------------------------------------------------------------------
const ICONS: Readonly<Record<string, IconName>> = {
  'order.paid': 'orders',
  'ticket.replied': 'chat',
  'subscription.expiring': 'subs',
  'subscription.expired': 'subs',
  'subscription.recall': 'subs',
  'subscription.ending': 'subs',
  'subscription.ended': 'subs',
  'subscription.inactive_warning': 'subs',
  'subscription.inactive_paused': 'subs',
  'quota.warning': 'chart',
  'subscription.link_rotated': 'subs',
  'order.pending_created': 'orders',
  'order.late_applied': 'wallet',
}

export function notificationIcon(code: string): IconName {
  const known = ICONS[code]
  if (known) return known
  if (code.startsWith('security.')) return 'shield'
  return 'bell'
}

/** 某时刻在 timeZone（站点时区，没给按浏览器本地）里是哪一天：从纪元起的日序号，相减就是差几个日历日，不受夏令时影响 */
function dayNumber(d: Date, timeZone?: string): number {
  const [y, m, day] = formatDate(d, timeZone).split('-').map(Number)
  return Date.UTC(y!, m! - 1, day!) / 86_400_000
}

/** 样稿口径：一小时内「N 分钟前」、一天内「N 小时前」、一周内「N 天前」，再早写月-日（跨年带年份）；日期按站点时区 timeZone */
export function noticeTime(at: string, now: Date = new Date(), timeZone?: string): string {
  const d = new Date(at)
  if (Number.isNaN(d.getTime())) return ''
  const seconds = Math.max(0, Math.floor((now.getTime() - d.getTime()) / 1000))
  if (seconds < 60) return '刚刚'
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes} 分钟前`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours} 小时前`
  const days = Math.floor(hours / 24)
  if (days < 7) return `${days} 天前`
  const date = formatDate(d, timeZone)
  return date.slice(0, 4) === formatDate(now, timeZone).slice(0, 4) ? date.slice(5) : date
}

type DayLabel = '今天' | '昨天' | '近 7 天' | '更早'
const DAY_LABELS: readonly DayLabel[] = ['今天', '昨天', '近 7 天', '更早']

/** 「今天 / 昨天 / 近 7 天 / 更早」分组（按站点时区 timeZone 的日历日，近 7 天 = 2–6 天前）；sent_at 为 null 的放进「更早」；空组不出现，组内保持接口顺序 */
export function groupByDay<T extends { sent_at: string | null }>(list: readonly T[], now: Date = new Date(), timeZone?: string): { label: DayLabel; items: T[] }[] {
  const today = dayNumber(now, timeZone)
  const buckets: T[][] = DAY_LABELS.map(() => [])
  for (const n of list) {
    const d = n.sent_at ? new Date(n.sent_at) : null
    const days = d && !Number.isNaN(d.getTime()) ? today - dayNumber(d, timeZone) : Infinity
    buckets[days <= 0 ? 0 : days === 1 ? 1 : days < 7 ? 2 : 3]!.push(n)
  }
  return DAY_LABELS.flatMap((label, i) => (buckets[i]!.length ? [{ label, items: buckets[i]! }] : []))
}

// ---------------------------------------------------------------------------
// 类别：按 code 前缀分，写在地址的 ?kind=
// ---------------------------------------------------------------------------
const KIND_ORDER = ['order', 'ticket', 'sub', 'security', 'other'] as const
export type NoticeKind = (typeof KIND_ORDER)[number]

export const KIND_LABEL: Readonly<Record<NoticeKind, string>> = { order: '订单', ticket: '工单', sub: '套餐', security: '安全', other: '其他' }

export function noticeKind(code: string): NoticeKind {
  if (code.startsWith('order.')) return 'order'
  if (code.startsWith('ticket.')) return 'ticket'
  if (code.startsWith('subscription.') || code.startsWith('quota.') || code.startsWith('traffic.')) return 'sub'
  if (code.startsWith('security.')) return 'security'
  return 'other'
}

/** 地址里的类别；没有或不认识的是全部（null） */
export const messageKind = (query: URLSearchParams): NoticeKind | null => KIND_ORDER.find((k) => k === query.get('kind')) ?? null

/** 列表里出现过的类别，固定顺序 */
export const noticeKinds = (list: readonly { code: string }[]): NoticeKind[] => KIND_ORDER.filter((k) => list.some((n) => noticeKind(n.code) === k))
