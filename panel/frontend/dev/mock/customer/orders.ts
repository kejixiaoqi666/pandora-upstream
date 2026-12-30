import type { MockModule } from '../types.ts'
import { cancelOrder, fulfill, isUuid, moveBalance, orderDetail, orderRow, sweepExpired } from './billing.ts'
import { channelIntent } from './checkout.ts'
import { gate, customerState } from './fixtures.ts'
import { isProto, scenario } from './scenario.ts'
import { mockNow } from '../clock.ts'

const STATUSES = new Set(['pending_payment', 'paid', 'fulfilled', 'cancelled', 'expired'])
const COUNT_GROUPS = {
  open: ['pending_payment'],
  paid: ['paid', 'fulfilled'],
  closed: ['cancelled', 'expired'],
} as const

// 查单的按账号限流（后端 ByAccount("order_query", time.Minute, 6)）
const queryLog = new Map<string, number[]>()

// 迁入的旧站订单（只读留档，Go order handler/legacy.go 的 myLegacyOrdersResponse，本人的，不带用户字段）：
// empty 与购买原型（proto-*）场景没有（整块不画），其余场景同一组 3 笔，新的在前；status / kind 不认识回 400，同 Go legacyParams
const LEGACY_ORDERS = [
  { id: '0190a000-0000-7000-8000-0000000000c1', trade_no: '2025090712300011223', kind: 'renewal', status: 'completed', plan_name: '年卡', period: 'yearly', total_amount: 9900, discount_amount: 1000, handling_amount: 0, balance_amount: 1200, payment_name: '支付宝', commission_amount: 990, created_at: '2025-09-07T04:30:00Z', paid_at: '2025-09-07T04:31:00Z' },
  { id: '0190a000-0000-7000-8000-0000000000c2', trade_no: '2025061009100055412', kind: 'reset_traffic', status: 'completed', plan_name: '年卡', period: 'reset_traffic', total_amount: 500, discount_amount: 0, handling_amount: 0, balance_amount: 0, payment_name: '微信支付', commission_amount: 0, created_at: '2025-06-10T01:10:00Z', paid_at: '2025-06-10T01:12:00Z' },
  { id: '0190a000-0000-7000-8000-0000000000c3', trade_no: '2025030115200099887', kind: 'new', status: 'cancelled', plan_name: '月卡', period: 'monthly', total_amount: 1500, discount_amount: 0, handling_amount: 0, balance_amount: 0, payment_name: null, commission_amount: 0, created_at: '2025-03-01T07:20:00Z', paid_at: null },
]
const LEGACY_STATUSES = new Set(['completed', 'cancelled', 'offset'])
const LEGACY_KINDS = new Set(['new', 'renewal', 'upgrade', 'reset_traffic'])

export const orders: MockModule = {
  routes: {
    'GET /v1/legacy-orders': async (ctx) => {
      if (!(await gate(ctx))) return
      const list = (key: string) => (ctx.query.get(key) ?? '').split(',').map((s) => s.trim()).filter(Boolean)
      const statuses = list('status')
      const kinds = list('kind')
      if (statuses.some((s) => !LEGACY_STATUSES.has(s))) return ctx.fail(400, 'bad_request', '不支持的订单状态')
      if (kinds.some((k) => !LEGACY_KINDS.has(k))) return ctx.fail(400, 'bad_request', '不支持的订单类型')
      const limitRaw = Number(ctx.query.get('limit') ?? '20')
      const limit = Number.isInteger(limitRaw) && limitRaw >= 1 ? Math.min(limitRaw, 100) : 20
      const offset = Math.max(0, Number(ctx.query.get('offset') ?? '0') || 0)
      const all = (scenario() === 'empty' || isProto() ? [] : LEGACY_ORDERS).filter((o) => (!statuses.length || statuses.includes(o.status)) && (!kinds.length || kinds.includes(o.kind)))
      ctx.send(200, { orders: all.slice(offset, offset + limit), total: all.length })
    },

    'GET /v1/orders': async (ctx) => {
      if (!(await gate(ctx))) return
      const raw = ctx.query.get('status')
      const wanted = raw ? raw.split(',').filter(Boolean) : []
      if (wanted.some((s) => !STATUSES.has(s))) return ctx.fail(400, 'bad_request', '不支持的订单状态')
      const limitRaw = Number(ctx.query.get('limit') ?? '20')
      const limit = Number.isInteger(limitRaw) && limitRaw >= 1 && limitRaw <= 100 ? limitRaw : 20
      const offset = Math.max(0, Number(ctx.query.get('offset') ?? '0') || 0)
      const state = customerState(ctx.user.userId)
      sweepExpired(state)
      const sorted = [...state.orders].sort((a, b) => b.created_at.localeCompare(a.created_at))
      const all = sorted.filter((o) => wanted.length === 0 || wanted.includes(o.status))
      const count = (group: readonly string[]) => state.orders.filter((o) => group.includes(o.status)).length
      ctx.send(200, {
        orders: all.slice(offset, offset + limit).map(orderRow),
        total: all.length,
        counts: { open: count(COUNT_GROUPS.open), paid: count(COUNT_GROUPS.paid), closed: count(COUNT_GROUPS.closed) },
      })
    },

    // 不存在、不属于本人、非 UUID 一律 404
    'GET /v1/orders/:id': async (ctx) => {
      if (!(await gate(ctx))) return
      const state = customerState(ctx.user.userId)
      sweepExpired(state)
      const order = state.orders.find((o) => o.id === ctx.params.id)
      if (!order) return ctx.fail(404, 'not_found', '订单不存在')
      const body = orderDetail(state, order)
      // 换套餐单另带原套餐抵掉的与多出退回余额的钱（Go myOrderDetailBody，omitempty：legacy 场景当旧后端、不带）
      const e = order.effect
      ctx.send(200, e.type === 'upgrade' && scenario() !== 'legacy' ? { order: { ...body.order, proration_credit: e.credit, balance_refund: e.refund } } : body)
    },

    // 契约：非 UUID 回 400（与详情的 404 不一致，照后端）；已取消重复取消回 200 already_terminal
    'POST /v1/orders/:id/cancel': (ctx) => {
      if (!isUuid(ctx.params.id)) return ctx.fail(400, 'bad_request', '订单 ID 不合法')
      const state = customerState(ctx.user.userId)
      sweepExpired(state)
      const order = state.orders.find((o) => o.id === ctx.params.id)
      if (!order) return ctx.fail(404, 'not_found', '订单不存在')
      const view = () => ({ order_id: order.id, status: 'cancelled', state_version: 2, cancelled_at: order.cancelled_at, cancel_reason: order.cancel_reason })
      if (order.status === 'cancelled') return ctx.send(200, { ...view(), already_terminal: true })
      if (order.status === 'expired') return ctx.fail(409, 'conflict', '订单已过期')
      if (order.status !== 'pending_payment') return ctx.fail(409, 'conflict', '订单已支付或正在处理，不能取消')
      cancelOrder(state, order)
      ctx.send(200, { ...view(), already_terminal: false })
    },

    // 「我已支付，刷新状态」（PAY-009 主动查单）：假渠道按假收银台的记录回答。
    // 「模拟支付成功但回调丢失」过的单查到已付并补记履约；发起过支付但没付的回 unpaid；
    // 没发起过支付回 409；种子里那张已发起支付的待支付充值单发起过支付但假收银台无记录，回 503 用来看「查询失败」；每账号每分钟 6 次
    'POST /v1/orders/:id/query': (ctx) => {
      const state = customerState(ctx.user.userId)
      sweepExpired(state)
      const order = isUuid(ctx.params.id) ? state.orders.find((o) => o.id === ctx.params.id) : undefined
      if (!order) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const now = mockNow()
      const recent = (queryLog.get(ctx.user.userId) ?? []).filter((t) => now - t < 60_000)
      if (recent.length >= 6) return ctx.fail(429, 'rate_limited', '请求过于频繁，请稍后再试')
      queryLog.set(ctx.user.userId, [...recent, now])
      const intent = channelIntent(ctx.user.userId, order.id)
      if (!intent && !order.hasIntent) return ctx.fail(409, 'conflict', '该订单从未发起过支付，无法向渠道查单')
      // 种子里那张已发起支付的待支付充值单发起过支付，但假收银台里没有它的意图：当作渠道查不到结果
      if (!intent) return ctx.fail(503, 'service_unavailable', '渠道查单失败，请稍后再试')
      const view = (channel: 'paid' | 'unpaid', reconciled: boolean, already: boolean, quarantine?: string) =>
        ctx.send(200, {
          order_id: order.id,
          order_no: order.order_no,
          provider_code: intent.provider,
          channel_status: channel,
          reconciled,
          already_recorded: already,
          ...(quarantine ? { quarantine_kind: quarantine } : {}),
          order_status: order.status,
        })
      if (!intent.channelPaid) return view('unpaid', false, false)
      if (order.status === 'pending_payment') {
        fulfill(state, order, intent)
        return view('paid', true, false)
      }
      // 订单取消或超时后才到的款（Go payment afterSettleQuarantine）：挂账后同一事务自动转入余额（手续费不退），
      // 回 released_order；再查是此前已入账，同样带 released_order（Go 读那笔收款的挂账案）。关单 1 分钟内自动重买这里不模拟
      if ((order.status === 'cancelled' || order.status === 'expired') && !intent.lateRecorded) {
        intent.lateRecorded = true
        moveBalance(state, 'late_payment_applied', order.payable_amount, `订单 ${order.order_no} 关闭后到账，转入余额`)
        return view('paid', true, false, 'released_order')
      }
      view('paid', false, true, intent.lateRecorded ? 'released_order' : undefined)
    },
  },
}
