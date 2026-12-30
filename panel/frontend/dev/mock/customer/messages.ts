import { randomUUID } from 'node:crypto'
import type { MockModule } from '../types.ts'
import { isUuid, readStrict } from './billing.ts'
import { gate, customerState, scenario, type CustomerState } from './fixtures.ts'
import { mockNow, mockDate } from '../clock.ts'

interface NotificationFixture {
  id: string
  code: string
  subject: string
  body: string
  // 点开去的用户端路径；Go 没有 omitempty，恒有（null = 按 code 跳）
  target: string | null
  sent_at: string
  read_at: string | null
}

/** 「链接添加到 Clash Verge 失败」那张工单的固定 id（tickets.ts 种子用它）：那条未读的「工单有新回复」指向它 */
export const CLASH_TICKET_ID = '0190a000-0000-7000-8000-0000000c1a50'

/** 同 Go notify 的 ticketTarget：「工单有新回复」站内信点开去那张工单 */
const ticketTarget = (ticketId: string) => `/tickets/${ticketId}`

// 挂在 CustomerState 上（WeakMap），切场景重建时跟着重建
const states = new WeakMap<CustomerState, NotificationFixture[]>()

function inbox(userId: string): NotificationFixture[] {
  const customer = customerState(userId)
  let list = states.get(customer)
  if (!list) {
    list = build()
    states.set(customer, list)
  }
  return list
}

function build(): NotificationFixture[] {
  if (scenario() === 'empty') return []
  const ago = (min: number) => new Date(mockNow() - min * 60_000).toISOString()
  const n = (code: string, subject: string, body: string, minutes: number, read: boolean, target: string | null = null): NotificationFixture => ({ id: randomUUID(), code, subject, body, target, sent_at: ago(minutes), read_at: read ? ago(minutes - 1) : null })
  const base = [
    n('ticket.replied', '工单有新回复', '你的工单「链接添加到 Clash Verge 失败」客服已回复，点击查看。', 6, false, ticketTarget(CLASH_TICKET_ID)),
    n('order.paid', '订单支付成功', '订单 PD-23392 已支付 ¥25.00，套餐已续上。', 42, false),
    n('quota.warning', '本期流量已用 80%', '专业版本期已用 320 GB / 400 GB，距离重置还有 3 天。', 60 * 26, true),
    n('security.new_login', '新设备登录提醒', '你的账号于昨天 22:14 在一台新的 macOS 设备上登录。如果不是你本人，请立即修改密码。', 60 * 30, true),
    n('subscription.expiring', '套餐将在 7 天后到期', '专业版将于 7 天后到期，续费后链接不变。', 60 * 24 * 5, true),
    // 没有去处的 code（页面上这条已读后不可点）
    n('subscription.expired', '套餐已到期', '标准版已到期。续费后接着用，链接不变。', 60 * 24 * 9, true),
  ]
  if (scenario() !== 'multi') return base
  // multi：攒了一个多月的通知（真站常见几十条），演示消息页的筛选与「再看更多」
  const more: NotificationFixture[] = []
  for (let i = 0; i < 36; i++) {
    const minutes = 60 * (20 + i * 19)
    const k = i % 6
    if (k === 0) more.push(n('order.paid', '订单支付成功', `订单 PD-${23300 - i} 已支付 ¥25.00，套餐已续上。`, minutes, i > 2))
    else if (k === 1) more.push(n('ticket.replied', '工单有新回复', `你的工单「节点 ${i} 连不上」客服已回复，点击查看。`, minutes, true))
    else if (k === 2) more.push(n('quota.warning', '本期流量已用 80%', '专业版本期已用 320 GB / 400 GB。', minutes, true))
    else if (k === 3) more.push(n('security.new_login', '新设备登录提醒', '你的账号在一台新的 Windows 设备上登录。如果不是你本人，请立即修改密码。', minutes, i > 4))
    else if (k === 4) more.push(n('subscription.link_rotated', '订阅链接已更换', '旧链接已失效，在 App 里更新为新链接即可。', minutes, true))
    else more.push(n('admin.broadcast', '双十二活动预告', '12 月 12 日年付套餐 8 折。', minutes, true))
  }
  return [...base, ...more].sort((a, b) => b.sent_at.localeCompare(a.sent_at))
}

/** 同 Go notify 的 MarkTicketRepliesRead：本人看过工单后，指向它的「工单有新回复」全部标已读（tickets.ts 的详情调） */
export function markTicketRepliesRead(userId: string, ticketId: string) {
  const now = mockDate().toISOString()
  for (const x of inbox(userId)) if (x.code === 'ticket.replied' && x.target === ticketTarget(ticketId)) x.read_at ??= now
}

// 假后端的没续原因：令牌 → 先点的原因；落地页「回到续费页」指向这一份
const churnAnswers = new Map<string, string>()
const CHURN_SUB = '00000000-0000-7000-8000-00000000c0de'

export const messages: MockModule = {
  anonymous: {
    // 召回邮件里的没续原因：不登录，令牌验签在 Go；假后端只认非空令牌、三种原因，同一令牌记一次、先点的为准
    'POST /v1/churn-reasons': async (ctx) => {
      const body = await readStrict(ctx, ['token', 'reason'])
      if (!body) return
      const reasons = ['cant_connect', 'not_needed', 'switched']
      if (typeof body.token !== 'string' || !body.token) return ctx.fail(404, 'not_found', '链接无效或已过期')
      if (typeof body.reason !== 'string' || !reasons.includes(body.reason)) return ctx.fail(422, 'validation_failed', '参数不合法', { reason: '原因只能是连不上、暂时用不着、换了别家之一' })
      const prev = churnAnswers.get(body.token)
      if (!prev) churnAnswers.set(body.token, body.reason)
      ctx.send(200, { subscription_id: CHURN_SUB, reason: prev ?? body.reason, recorded: !prev })
    },
  },
  routes: {
    'GET /v1/me/notifications': async (ctx) => {
      if (!(await gate(ctx))) return
      const list = inbox(ctx.user.userId)
      const raw = Number.parseInt(ctx.query.get('limit') ?? '', 10)
      const limit = raw > 0 && raw <= 100 ? raw : 30
      const pool = ctx.query.get('unread') === '1' ? list.filter((x) => !x.read_at) : list
      ctx.send(200, { notifications: pool.slice(0, limit), unread: list.filter((x) => !x.read_at).length })
    },
    'POST /v1/me/notifications/read-all': (ctx) => {
      const now = mockDate().toISOString()
      for (const x of inbox(ctx.user.userId)) x.read_at ??= now
      ctx.send(200, { ok: true })
    },
    'POST /v1/me/notifications/:id/read': (ctx) => {
      if (!isUuid(ctx.params.id)) return ctx.fail(500, 'internal_error', '服务暂时不可用')
      const hit = inbox(ctx.user.userId).find((x) => x.id === ctx.params.id)
      if (hit) hit.read_at ??= mockDate().toISOString()
      ctx.send(200, { ok: true })
    },
    // 最多 20 条，置顶优先、再按发布时间倒序
    'GET /v1/me/announcements': async (ctx) => {
      if (!(await gate(ctx))) return
      const list = [...customerState(ctx.user.userId).announcements].sort((a, b) => Number(b.pinned) - Number(a.pinned) || (b.published_at ?? '').localeCompare(a.published_at ?? ''))
      ctx.send(200, { announcements: list.slice(0, 20) })
    },
  },
}
