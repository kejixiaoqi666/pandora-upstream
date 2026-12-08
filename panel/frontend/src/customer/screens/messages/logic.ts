import type { IconName } from '../../kit'

export type MessageTab = 'notifications' | 'announcements'

export const messageTab = (query: URLSearchParams): MessageTab => (query.get('tab') === 'announcements' ? 'announcements' : 'notifications')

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

/** 通知点开后跳到哪一页；不认识的 code 返回 null，只标已读不跳转 */
export const notificationTarget = (code: string): string | null => TARGETS[code] ?? null

// ---------------------------------------------------------------------------
// 样稿 .nt：每条左侧一个圆形图标，按 code 取；不认识的 code 用铃铛兜底
// ---------------------------------------------------------------------------
const ICONS: Readonly<Record<string, IconName>> = {
  'order.paid': 'orders',
  'ticket.replied': 'chat',
  'subscription.expiring': 'subs',
  'subscription.expired': 'subs',
  'subscription.recall': 'subs',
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

/** 样稿口径：一小时内「N 分钟前」、一天内「N 小时前」、一周内「N 天前」，再早写月-日（跨年带年份）；浏览器本地时区 */
export function noticeTime(at: string, now: Date = new Date()): string {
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
  const p = (n: number) => String(n).padStart(2, '0')
  const md = `${p(d.getMonth() + 1)}-${p(d.getDate())}`
  return d.getFullYear() === now.getFullYear() ? md : `${d.getFullYear()}-${md}`
}

type DayLabel = '今天' | '昨天' | '近 7 天' | '更早'
const DAY_LABELS: readonly DayLabel[] = ['今天', '昨天', '近 7 天', '更早']

/** 「今天 / 昨天 / 近 7 天 / 更早」分组（按浏览器本地日期，近 7 天 = 2–6 天前）；sent_at 为 null 的放进「更早」；空组不出现，组内保持接口顺序 */
export function groupByDay<T extends { sent_at: string | null }>(list: readonly T[], now: Date = new Date()): { label: DayLabel; items: T[] }[] {
  const midnight = (d: Date) => new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()
  const today = midnight(now)
  const buckets: T[][] = DAY_LABELS.map(() => [])
  for (const n of list) {
    const d = n.sent_at ? new Date(n.sent_at) : null
    // 按日历日相差几天（用本地零点相减再四舍五入，夏令时差一小时也不错位）
    const days = d && !Number.isNaN(d.getTime()) ? Math.round((today - midnight(d)) / 86_400_000) : Infinity
    buckets[days <= 0 ? 0 : days === 1 ? 1 : days < 7 ? 2 : 3]!.push(n)
  }
  return DAY_LABELS.flatMap((label, i) => (buckets[i]!.length ? [{ label, items: buckets[i]! }] : []))
}

// ---------------------------------------------------------------------------
// 筛选：全部 / 未读 / 按类别（类别按 code 前缀；只列有通知的类别）
// ---------------------------------------------------------------------------
export type NoticeKind = 'order' | 'ticket' | 'sub' | 'security' | 'other'
export type NoticeFilter = 'all' | 'unread' | NoticeKind

const KIND_LABEL: Readonly<Record<NoticeKind, string>> = { order: '订单', ticket: '工单', sub: '套餐', security: '安全', other: '其他' }
const KIND_ORDER: readonly NoticeKind[] = ['order', 'ticket', 'sub', 'security', 'other']

export function noticeKind(code: string): NoticeKind {
  if (code.startsWith('order.')) return 'order'
  if (code.startsWith('ticket.')) return 'ticket'
  if (code.startsWith('subscription.') || code.startsWith('quota.') || code.startsWith('traffic.')) return 'sub'
  if (code.startsWith('security.')) return 'security'
  return 'other'
}

interface NoticeLike {
  code: string
  read_at: string | null
}

export function matchesFilter(n: NoticeLike, f: NoticeFilter): boolean {
  if (f === 'all') return true
  if (f === 'unread') return !n.read_at
  return noticeKind(n.code) === f
}

/** 筛选项：「全部」「未读」恒在，只有「未读」带数；类别只列有通知的，只有一类时不列（等于「全部」） */
export function noticeFilters(list: readonly NoticeLike[]): { value: NoticeFilter; label: string; count?: number }[] {
  const kinds = KIND_ORDER.filter((k) => list.some((n) => noticeKind(n.code) === k)).map((k) => ({ value: k as NoticeFilter, label: KIND_LABEL[k] }))
  return [
    { value: 'all', label: '全部' },
    { value: 'unread', label: '未读', count: list.filter((n) => !n.read_at).length },
    ...(kinds.length > 1 ? kinds : []),
  ]
}
