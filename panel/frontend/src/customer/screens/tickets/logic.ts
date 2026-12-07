import type { TagTone } from '../../../ui'
import type { TicketDetail, TicketMessage, TicketRow } from './queries'

// ---------------------------------------------------------------------------
// 子路由：#/tickets（列表，宽屏右侧显示第一张）、#/tickets/new[?order=<订单 id>]、#/tickets/<id>
// ---------------------------------------------------------------------------
type TicketRoute = { kind: 'list' } | { kind: 'new'; orderId: string | null } | { kind: 'ticket'; id: string }

export function ticketRoute(rest: readonly string[], query: URLSearchParams): TicketRoute {
  const [first] = rest
  if (!first) return { kind: 'list' }
  if (first === 'new') return { kind: 'new', orderId: query.get('order') || null }
  return { kind: 'ticket', id: first }
}

// ---------------------------------------------------------------------------
// 状态（契约用户端-07 列表映射）
// ---------------------------------------------------------------------------
export function ticketStatus(t: Pick<TicketRow, 'status' | 'closed_reason'>): { label: string; tone: TagTone } {
  if (t.status === 'open') return { label: '处理中', tone: 'warn' }
  if (t.closed_reason === 'withdrawn') return { label: '已撤回', tone: 'neutral' }
  if (t.closed_reason === 'auto_closed') return { label: '已自动解决', tone: 'neutral' }
  return { label: '已解决', tone: 'neutral' }
}

/** 撤回：未解决且客服还没回复过（withdraw.go 数的是 author_kind=agent 的消息） */
export const canWithdraw = (t: Pick<TicketDetail, 'status' | 'messages'>) => t.status === 'open' && !t.messages.some((m) => m.author_kind === 'agent')
/** 问题已解决（关闭）：照设计稿，客服回复过才给；后端未解决即可关，前端更严 */
export const canClose = (t: Pick<TicketDetail, 'status' | 'messages'>) =>
  t.status === 'open' && t.messages.some((m) => m.author_kind === 'agent')

/** 一条消息显示的正文：客服撤回的消息后端回空正文，写一句话；只发图的消息没有正文，回 null（不画气泡，只画图） */
export function messageText(m: Pick<TicketMessage, 'body' | 'withdrawn'>): string | null {
  if (m.withdrawn) return '客服已撤回这条消息'
  return m.body || null
}

/** D-F-2 已决（5.A.2）：客服不显示姓名；系统消息居中灰字，不需要作者 */
export function authorLabel(m: Pick<TicketMessage, 'author_kind'>): string {
  return m.author_kind === 'user' ? '我' : m.author_kind === 'agent' ? '客服' : '系统'
}

/** 会话里气泡上方的时分：日期已由日期分隔线给出（浏览器本地时区） */
export function clockTime(at: string): string {
  const d = new Date(at)
  if (Number.isNaN(d.getTime())) return at
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

/** 设计稿口径：今天只写时分，今年写月-日 时分，更早带年份（浏览器本地时区） */
export function messageTime(at: string, now: Date = new Date()): string {
  const d = new Date(at)
  if (Number.isNaN(d.getTime())) return at
  const p = (n: number) => String(n).padStart(2, '0')
  const hm = `${p(d.getHours())}:${p(d.getMinutes())}`
  if (d.toDateString() === now.toDateString()) return hm
  const md = `${p(d.getMonth() + 1)}-${p(d.getDate())}`
  return d.getFullYear() === now.getFullYear() ? `${md} ${hm}` : `${d.getFullYear()}-${md} ${hm}`
}

// ---------------------------------------------------------------------------
// 会话排版：按天分隔；同一人 10 分钟内连发的几条并成一组，只在组首写「谁 · 时间」
// ---------------------------------------------------------------------------
const GROUP_GAP_MS = 10 * 60 * 1000

export type ThreadItem =
  | { kind: 'day'; key: string; label: string }
  | { kind: 'system'; key: string; m: TicketMessage }
  | { kind: 'msg'; key: string; m: TicketMessage; head: boolean }

/** 分隔条上的日期：今天、昨天、今年写月-日，更早带年份 */
export function dayLabel(at: string, now: Date = new Date()): string {
  const d = new Date(at)
  if (Number.isNaN(d.getTime())) return ''
  if (d.toDateString() === now.toDateString()) return '今天'
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1)
  if (d.toDateString() === yesterday.toDateString()) return '昨天'
  const p = (n: number) => String(n).padStart(2, '0')
  const md = `${p(d.getMonth() + 1)}-${p(d.getDate())}`
  return d.getFullYear() === now.getFullYear() ? md : `${d.getFullYear()}-${md}`
}

export function threadItems(messages: readonly TicketMessage[], now: Date = new Date()): ThreadItem[] {
  const out: ThreadItem[] = []
  let day = ''
  let prev: TicketMessage | null = null
  for (const m of messages) {
    const d = new Date(m.created_at).toDateString()
    if (d !== day) {
      day = d
      prev = null
      out.push({ kind: 'day', key: `day-${m.id}`, label: dayLabel(m.created_at, now) })
    }
    if (m.author_kind === 'system') {
      out.push({ kind: 'system', key: m.id, m })
      prev = null
      continue
    }
    const head =
      !prev || prev.author_kind !== m.author_kind || new Date(m.created_at).getTime() - new Date(prev.created_at).getTime() > GROUP_GAP_MS
    out.push({ kind: 'msg', key: m.id, m, head })
    prev = m
  }
  return out
}

/** 既没正文也没图、也不是撤回：图片在附件表上线前就丢了（11 月早期的几条），给一句占位，别留一个空头 */
export const lostMessage = (m: Pick<TicketMessage, 'body' | 'withdrawn' | 'attachments'>) => !m.withdrawn && !m.body && m.attachments.length === 0

/** 列表行右上角的时间（样稿 .ti-m time）：今天只写时分，今年写月-日，更早写年-月-日（浏览器本地时区） */
export function listTime(at: string, now: Date = new Date()): string {
  const d = new Date(at)
  if (Number.isNaN(d.getTime())) return ''
  const p = (n: number) => String(n).padStart(2, '0')
  if (d.toDateString() === now.toDateString()) return `${p(d.getHours())}:${p(d.getMinutes())}`
  const md = `${p(d.getMonth() + 1)}-${p(d.getDate())}`
  return d.getFullYear() === now.getFullYear() ? md : `${d.getFullYear()}-${md}`
}

// ---------------------------------------------------------------------------
// 新建表单：与 support.create 同口径（去首尾空白、按字数计），设计稿只要求标题，后端要求正文 ≥ 10 字
// ---------------------------------------------------------------------------
const SUBJECT_RANGE = [4, 120] as const
const BODY_RANGE = [10, 5000] as const
export const REPLY_MAX = 5000

export interface TicketErrors {
  category?: string
  subject?: string
  body?: string
}

const runes = (s: string) => [...s.trim()].length

export function validateTicket(input: { category: string; subject: string; body: string }): TicketErrors {
  const errors: TicketErrors = {}
  // 分类必选：后端不再补默认分类，空的回 422
  if (!input.category) errors.category = '请选择问题分类'
  const s = runes(input.subject)
  const b = runes(input.body)
  if (s === 0) errors.subject = '请填写标题'
  else if (s < SUBJECT_RANGE[0] || s > SUBJECT_RANGE[1]) errors.subject = `标题需在 ${SUBJECT_RANGE[0]}–${SUBJECT_RANGE[1]} 字之间`
  if (b < BODY_RANGE[0]) errors.body = `至少写 ${BODY_RANGE[0]} 个字，客服才好判断`
  else if (b > BODY_RANGE[1]) errors.body = `详细描述最多 ${BODY_RANGE[1]} 字`
  return errors
}
