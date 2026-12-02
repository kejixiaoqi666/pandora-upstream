import type { Message, QueueParams, Ticket, TicketCategory, TicketDetail, TicketPriority, TicketStatus } from './api'

/** 回复与备注的长度上限（后端 trim 后 1–5000 字） */
export const MESSAGE_MAX = 5000

// ===========================================================================
// 分段筛选 → 后端 query（契约后台-02 GET v1/tickets 的映射）
// ===========================================================================
export const FILTERS = [
  ['active', '未解决'],
  ['todo', '待处理'],
  // 左栏最窄 240，五段中文放不下「SLA 超时」四个字，缩成「超时」
  ['breached', '超时'],
  ['resolved', '已解决'],
  ['all', '全部'],
] as const
export type QueueFilter = (typeof FILTERS)[number][0]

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
  auto_closed: '3 天没有新消息，自动解决',
} as const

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
 * 最后一条公开消息是客服发的给「已回复」（在等用户），已解决的给「已结束」。late = SLA 已超时且工单没结束（第三行右侧标红「SLA 超时」）
 */
export function waitLabel(t: Pick<Ticket, 'status' | 'last_reply_at' | 'sla_breached' | 'last_message_author_kind'>, now: Date): { text: string; late: boolean } {
  if (!isOpenStatus(t.status)) return { text: '已结束', late: false }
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
    lines.push({ label: '首次响应', text: `已响应 · ${messageTime(t.first_responded_at, now)}`, tone: 'ok' })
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
  if (!isOpenStatus(t.status)) lines.push({ label: '解决时限', text: t.resolved_at ? `已解决 · ${messageTime(t.resolved_at, now)}` : '已结束', tone: 'ok' })
  else lines.push(left < 0 ? { label: '解决时限', text: `已超时 ${span(-left)}`, tone: 'danger' } : { label: '解决时限', text: `剩 ${span(left)}`, tone: left < 3600 ? 'warn' : 'neutral' })
  return lines
}

// ===========================================================================
// 消息
// ===========================================================================
/** 今天的消息只给「21:04」，更早的给「09-22 11:20」，跨年再带年份 */
export function messageTime(at: string, now: Date): string {
  const d = new Date(at)
  if (Number.isNaN(d.getTime())) return at
  const p = (n: number) => String(n).padStart(2, '0')
  const hm = `${p(d.getHours())}:${p(d.getMinutes())}`
  if (d.toDateString() === now.toDateString()) return hm
  const md = `${p(d.getMonth() + 1)}-${p(d.getDate())} ${hm}`
  return d.getFullYear() === now.getFullYear() ? md : `${d.getFullYear()}-${md}`
}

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

/**
 * 新的系统消息已是中文（「客服将工单标为已解决：原因」）；迁移前留下的历史消息是
 * 「客服将工单状态改为 resolved：原因」，状态码是英文，把「改为 <状态码>」里的码换成当年界面上的叫法，其余原样
 */
const LEGACY_STATUS_TEXT = {
  open: '待处理',
  pending_user: '等待用户',
  pending_agent: '处理中',
  escalated: '已升级',
  resolved: '已解决',
  closed: '已关闭',
} as const

export function systemText(body: string): string {
  return body.replace(/改为 (open|pending_user|pending_agent|escalated|resolved|closed)(?=：|$)/, (_, code: keyof typeof LEGACY_STATUS_TEXT) => `改为「${LEGACY_STATUS_TEXT[code]}」`)
}

type BubbleKind = 'user' | 'agent' | 'system'

export function messageView(m: Message, userEmail: string, now: Date): { kind: BubbleKind; who: string; at: string } {
  const kind: BubbleKind = m.author_kind
  // 契约映射：who = author_name ?? (user ? user_email : '客服')
  const who = m.author_name ?? (m.author_kind === 'user' ? userEmail || '用户' : m.author_kind === 'system' ? '系统' : '客服')
  return { kind, who, at: messageTime(m.created_at, now) }
}

