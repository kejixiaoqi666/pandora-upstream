import { formatClock, formatRelativeTime } from '../../../core/format'
import type { Message, QueueParams, Ticket, TicketCategory, TicketDetail, TicketPriority, TicketStatus } from './queries'

/** 回复与备注的长度上限（后端 trim 后 1–5000 字） */
export const MESSAGE_MAX = 5000

/**
 * 回复后的提示。工单只有「未解决 / 已解决」两种状态（STATUS_OPTIONS）：只回复不改状态，
 * 改前写「状态改为等待用户」，说的是系统里没有的状态。
 */
export function replyToast(mode: 'reply' | 'resolve'): string {
  return mode === 'resolve' ? '已回复，工单已解决' : '已回复，工单仍是未解决'
}

// ===========================================================================
// 分段筛选 → 后端 query（契约后台-02 GET v1/tickets 的映射）
// ===========================================================================
export const FILTERS = [
  ['todo', '待处理'],
  ['active', '未解决'],
  // 左栏最窄 240，五段中文放不下「SLA 超时」四个字，缩成「超时」
  ['breached', '超时'],
  ['resolved', '已解决'],
  ['all', '全部'],
] as const
export type QueueFilter = (typeof FILTERS)[number][0]

/** 打开工单默认停在「待处理」：先看等我们回的，已回复的在「未解决」里 */
export const DEFAULT_FILTER: QueueFilter = 'todo'

/** 筛选写进地址的值：默认的那个不写 */
export function filterQuery(filter: QueueFilter): QueueFilter | undefined {
  return filter === DEFAULT_FILTER ? undefined : filter
}

const UNRESOLVED = 'open'

export function isFilter(value: string | null): value is QueueFilter {
  return FILTERS.some(([v]) => v === value)
}

export function queueParams(filter: QueueFilter, q: string): QueueParams {
  const text = q.trim()
  // 搜索跨所有状态（含已解决、已关闭），最近动过的在前；不受当前页签限制，否则关闭的单永远搜不到
  if (text) return { q: text, sort: 'recent' }
  const base: QueueParams = {}
  switch (filter) {
    case 'active':
      return { ...base, status: UNRESOLVED }
    case 'todo':
      // 待处理 = 未解决且最后一条公开消息不是客服发的（用户在等客服）
      return { ...base, status: UNRESOLVED, awaiting_agent: '1' }
    case 'breached':
      return { ...base, breached: '1' }
    case 'resolved':
      // 关闭就是已解决（原因看 closed_reason）；最近动过的在前
      return { ...base, status: 'resolved', sort: 'recent' }
    case 'all':
      return { ...base, sort: 'recent' }
  }
}

// ===========================================================================
// 状态：只有未解决 / 已解决两个（已升级是 escalated_at 徽标，不是状态）
// ===========================================================================
type Tone = 'danger' | 'neutral' | 'info' | 'ok'

const STATUS_VIEW: Record<TicketStatus, { label: string; tone: Tone }> = {
  open: { label: '未解决', tone: 'info' },
  resolved: { label: '已解决', tone: 'ok' },
}

export function statusView(status: TicketStatus) {
  return STATUS_VIEW[status]
}

/**
 * 队列行上要不要写状态（12-06 每件事只说一次）：「未解决 / 待处理 / 超时」都是未解决的，「已解决」页签只有已解决的，
 * 页签已经说了；只有「全部」和搜索（搜索跨全部状态）时才写。
 */
export function rowShowsStatus(filter: QueueFilter, q: string): boolean {
  return filter === 'all' || q.trim() !== ''
}

/** 队列行上最多一个标记：SLA 超时优先，其次已升级；都没有返回 null */
export function rowFlag(late: boolean, escalated: boolean): { label: string; tone: 'danger' | 'warn' } | null {
  if (late) return { label: 'SLA 超时', tone: 'danger' }
  if (escalated) return { label: '已升级', tone: 'warn' }
  return null
}

/** 「状态」下拉：两个状态都能直接设（已解决会先问说明；标回未解决即重新打开） */
export function STATUS_OPTIONS() {
  return (Object.keys(STATUS_VIEW) as TicketStatus[]).map((value) => ({ value, label: STATUS_VIEW[value].label }))
}

function isOpenStatus(status: TicketStatus): boolean {
  return status === 'open'
}

/** 优先级文案；圆点颜色按优先级值本身取（样稿 .pd.low / normal / high / urgent） */
export const PRIORITY_LABELS: Record<TicketPriority, string> = {
  low: '低',
  normal: '中',
  high: '高',
  urgent: '紧急',
}

export const CATEGORY_LABELS: Record<TicketCategory, string> = {
  connect: '连不上',
  slow: '速度慢',
  billing: '支付',
  traffic: '流量',
  other: '其他',
}

// 已解决的方式（closed_reason）：关闭就是已解决，这里只说是谁、怎么解决的
export const CLOSED_REASON_LABELS = {
  user_closed: '用户自己关闭',
  withdrawn: '用户撤回',
  agent_closed: '客服标为已解决',
  auto_closed: '长时间没有新消息，自动解决',
} as const

/**
 * 对话头「上一张 / 下一张」落在哪：选中的还在列表里就取它两边；刚解决、从列表里消失的，
 * 用它原来的位置 last——那个位置现在就是下一张。last 为 -1（没在这份列表里出现过）时下一张是第一张。
 */
export function neighbors<T extends { id: string }>(list: readonly T[], selected: string | null, last: number): { prev?: T; next?: T } {
  const at = list.findIndex((t) => t.id === selected)
  if (at >= 0) return { prev: list[at - 1], next: list[at + 1] }
  return last < 0 ? { next: list[0] } : { prev: list[last - 1], next: list[last] }
}

/** 快捷回复插到光标处（选中了一段就替换那一段），已写的字不动；caret 是插完后光标的位置 */
export function insertText(body: string, text: string, start: number, end: number): { body: string; caret: number } {
  return { body: body.slice(0, start) + text + body.slice(end), caret: start + text.length }
}

// ===========================================================================
// 时长
// ===========================================================================
function span(seconds: number): string {
  const minutes = Math.max(1, Math.floor(seconds / 60))
  if (minutes < 60) return `${minutes} 分钟`
  const hours = Math.floor(minutes / 60)
  if (hours < 48) return minutes % 60 ? `${hours} 小时 ${minutes % 60} 分` : `${hours} 小时`
  return `${Math.floor(hours / 24)} 天`
}

/**
 * 队列行第一行右侧的等待时长（样稿「等 1 小时 30 分」）：= now − last_reply_at（契约：包含 system 消息，近似值）；
 * 最后一条公开消息是客服发的给「已回复」（在等用户）；已解决的写结束时间（状态标签已写「已解决」，这里不再重复一遍）。late = SLA 已超时且工单没结束（第三行右侧标红「SLA 超时」）
 */
export function waitLabel(
  t: Pick<Ticket, 'status' | 'last_reply_at' | 'sla_breached' | 'last_message_author_kind'> & { resolved_at?: string | null },
  now: Date,
): { text: string; late: boolean } {
  if (!isOpenStatus(t.status)) return { text: formatRelativeTime(t.resolved_at ?? t.last_reply_at, now), late: false }
  const late = t.sla_breached === true
  if (t.last_message_author_kind === 'agent') return { text: '已回复', late }
  const seconds = (now.getTime() - new Date(t.last_reply_at).getTime()) / 1000
  return { text: `等 ${span(Math.max(0, seconds))}`, late }
}

/** 列表行第三行的短编号：工单号后 6 位 */
export function shortNo(ticketNo: string): string {
  return ticketNo.slice(-6)
}

interface SlaLine {
  label: string
  text: string
  tone: 'ok' | 'warn' | 'danger' | 'neutral'
}

/** 属性栏「时限」的两行：首次响应与解决时限，已完成 / 剩余 / 已超时 */
export function slaLines(t: Pick<TicketDetail, 'status' | 'sla_first_response_due' | 'sla_resolution_due' | 'first_responded_at' | 'resolved_at'>, now: Date): SlaLine[] {
  const lines: SlaLine[] = []
  const due = (at: string) => (new Date(at).getTime() - now.getTime()) / 1000
  if (t.first_responded_at) {
    lines.push({ label: '首次响应', text: `已响应 · ${formatRelativeTime(t.first_responded_at, now)}`, tone: 'ok' })
  } else {
    const left = due(t.sla_first_response_due)
    lines.push(
      !isOpenStatus(t.status)
        ? { label: '首次响应', text: '未响应即已结束', tone: 'neutral' }
        : left < 0
          ? { label: '首次响应', text: `已超时 ${span(-left)}`, tone: 'danger' }
          : { label: '首次响应', text: `剩 ${span(left)}`, tone: left < 3600 ? 'warn' : 'neutral' },
    )
  }
  const left = due(t.sla_resolution_due)
  if (!isOpenStatus(t.status)) lines.push({ label: '解决时限', text: t.resolved_at ? `已解决 · ${formatRelativeTime(t.resolved_at, now)}` : '已结束', tone: 'ok' })
  else lines.push(left < 0 ? { label: '解决时限', text: `已超时 ${span(-left)}`, tone: 'danger' } : { label: '解决时限', text: `剩 ${span(left)}`, tone: left < 3600 ? 'warn' : 'neutral' })
  return lines
}

// ===========================================================================
// 消息
// ===========================================================================
/** 对话里的日期分隔（样稿 .day）：今天 / 昨天 / 09-22，跨年带年份 */
export function dayLabel(at: string, now: Date): string {
  const d = new Date(at)
  if (Number.isNaN(d.getTime())) return at
  if (d.toDateString() === now.toDateString()) return '今天'
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1)
  if (d.toDateString() === yesterday.toDateString()) return '昨天'
  const p = (n: number) => String(n).padStart(2, '0')
  const md = `${p(d.getMonth() + 1)}-${p(d.getDate())}`
  return d.getFullYear() === now.getFullYear() ? md : `${d.getFullYear()}-${md}`
}

export { autoReplyText, systemText } from '../../../core/ticket-text'

type BubbleKind = 'user' | 'agent' | 'system'

/** at 只给时分：哪一天写在对话里的日期分隔上 */
export function messageView(m: Message, userEmail: string): { kind: BubbleKind; who: string; at: string } {
  const kind: BubbleKind = m.author_kind
  // 契约映射：who = author_name ?? (user ? user_email : '客服')
  const who = m.author_name ?? (m.author_kind === 'user' ? userEmail || '用户' : m.author_kind === 'system' ? '系统' : '客服')
  return { kind, who, at: formatClock(m.created_at) }
}

/** 同一个人隔得不超过这么久连着发的算一组 */
const GROUP_GAP_MS = 5 * 60_000

type ThreadRow = { message: Message; first: boolean; last: boolean }

/** 对话按天分段，段里标出每条是不是一组的头和尾（同一个人、中间没有别人插话、相隔不超过 5 分钟）。
 *  撤回的不进组：它不写名字，当了组头后面几条就看不出是谁发的 */
export function threadDays(messages: readonly Message[], now: Date): { key: string; label: string; rows: ThreadRow[] }[] {
  const days: { key: string; label: string; rows: ThreadRow[] }[] = []
  for (const message of messages) {
    const label = dayLabel(message.created_at, now)
    let day = days.at(-1)
    if (day?.label !== label) {
      day = { key: message.id, label, rows: [] }
      days.push(day)
    }
    const prev = day.rows.at(-1)
    const joined =
      prev !== undefined &&
      !prev.message.withdrawn &&
      !message.withdrawn &&
      prev.message.author_kind === message.author_kind &&
      prev.message.author_name === message.author_name &&
      Date.parse(message.created_at) - Date.parse(prev.message.created_at) <= GROUP_GAP_MS
    if (joined) prev.last = false
    day.rows.push({ message, first: !joined, last: true })
  }
  return days
}

