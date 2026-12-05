import { randomUUID } from 'node:crypto'
import type { MockModule } from '../types.ts'
import { isUuid } from './billing.ts'
import { gate, customerState, scenario, type CustomerState } from './fixtures.ts'
import { mockNow, mockDate } from '../clock.ts'

interface NotificationFixture {
  id: string
  code: string
  subject: string
  body: string
  sent_at: string
  read_at: string | null
}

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
  const n = (code: string, subject: string, body: string, minutes: number, read: boolean): NotificationFixture => ({ id: randomUUID(), code, subject, body, sent_at: ago(minutes), read_at: read ? ago(minutes - 1) : null })
  return [
    n('ticket.replied', '工单有新回复', '你的工单「链接添加到 Clash Verge 失败」客服已回复，点击查看。', 6, false),
    n('order.paid', '订单支付成功', '订单 PD-23392 已支付 ¥25.00，套餐已续上。', 42, false),
    n('quota.warning', '本期流量已用 80%', '专业版本期已用 320 GB / 400 GB，距离重置还有 3 天。', 60 * 26, true),
    n('security.new_login', '新设备登录提醒', '你的账号于昨天 22:14 在一台新的 macOS 设备上登录。如果不是你本人，请立即修改密码。', 60 * 30, true),
    n('subscription.expiring', '套餐将在 7 天后到期', '专业版将于 7 天后到期，续费后链接不变。', 60 * 24 * 5, true),
    // 没有去处的 code（页面上这条已读后不可点）
    n('subscription.expired', '套餐已到期', '标准版已到期。续费后接着用，链接不变。', 60 * 24 * 9, true),
  ]
}

export const messages: MockModule = {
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
