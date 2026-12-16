import { randomUUID } from 'node:crypto'
import type { MockModule, MockResult } from '../types.ts'
import { assertNoOpenChange, BillingError, createdView, fulfill, isUuid, placeOrder, readStrict, sweepExpired } from './billing.ts'
import { findPlan, PAY_METHODS, type PayMethod } from './catalog.ts'
import { gate, isLiveSub, isRevivable, customerState, type CustomerState } from './fixtures.ts'
import { normalizeLabel, profileName } from './purchase.ts'
import { assertNoPendingNew, quoteRows, quoteTime, settle } from './quote.ts'
import { mockNow } from '../clock.ts'

/** 向用户加收的手续费（分），与 Go 的 payment/service.Surcharge 同口径：应付 × 比例 / 100 + 固定，按分向上取整 */
export function surchargeOf(amount: number, m: PayMethod): number {
  if (amount <= 0) return 0
  const pctInt = Math.round(Number(m.fee_percent) * 100)
  const pctFee = Math.ceil((amount * pctInt) / 10000)
  return pctFee + m.fee_fixed
}

/** 业务拒绝写成可重放的结果（幂等表原样重放 4xx） */
function guard(run: () => MockResult): MockResult {
  try {
    return run()
  } catch (e) {
    if (e instanceof BillingError) return e.result()
    throw e
  }
}

interface MockIntent {
  total: number
  userId: string
  orderId: string
  returnUrl: string
  provider: string
  method: string
  channelPaid?: boolean
  /** 订单关闭后才查到的这笔款已转入余额（orders.ts 的查单），只记一次 */
  lateRecorded?: boolean
}
const intents = new Map<string, MockIntent>()

/** 模拟 BTCPay / CoinPayments 去渠道建发票：已经回过一次「建单中」的订单。挂在 CustomerState 上（WeakMap），切场景重建时跟着重建 */
const creatingByState = new WeakMap<CustomerState, Set<string>>()
function creatingOf(state: CustomerState): Set<string> {
  let set = creatingByState.get(state)
  if (!set) {
    set = new Set<string>()
    creatingByState.set(state, set)
  }
  return set
}

/** 订单最近发起的支付意图（POST v1/orders/{id}/query 的假渠道用），没有发起过支付时为 undefined */
export function channelIntent(userId: string, orderId: string): MockIntent | undefined {
  let last: MockIntent | undefined
  for (const it of intents.values()) if (it.userId === userId && it.orderId === orderId) last = it
  return last
}

export const checkout: MockModule = {
  anonymous: {
    'GET /v1/__mock/cashier': (ctx) => {
      const intent = intents.get(ctx.query.get('intent') ?? '')
      if (!intent) return ctx.sendRaw(404, { contentType: 'text/html; charset=utf-8', text: '<p>收银台链接已失效</p>' })
      const order = customerState(intent.userId).orders.find((o) => o.id === intent.orderId)
      const done = `v1/__mock/cashier/complete?intent=${encodeURIComponent(ctx.query.get('intent')!)}`
      const lost = `v1/__mock/cashier/lost-callback?intent=${encodeURIComponent(ctx.query.get('intent')!)}`
      ctx.sendRaw(200, {
        contentType: 'text/html; charset=utf-8',
        text: `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>假收银台</title>
<body style="font-family:sans-serif;max-width:360px;margin:48px auto;padding:0 16px;line-height:1.8">
<h3>假收银台（仅开发环境）</h3><p>订单 ${order?.order_no ?? '?'} · ¥${(intent.total / 100).toFixed(2)} · ${intent.method}</p>
<p><a href="/${done}">模拟支付成功</a></p><p><a href="/${lost}">模拟支付成功但回调丢失</a></p><p><a href="${intent.returnUrl}">取消并返回商户</a></p></body>`,
      })
    },
    'GET /v1/__mock/cashier/complete': (ctx) => {
      const intent = intents.get(ctx.query.get('intent') ?? '')
      if (!intent) return ctx.sendRaw(404, { contentType: 'text/html; charset=utf-8', text: '<p>收银台链接已失效</p>' })
      const state = customerState(intent.userId)
      const order = state.orders.find((o) => o.id === intent.orderId)
      if (order && order.status === 'pending_payment') fulfill(state, order, intent)
      ctx.res.statusCode = 302
      ctx.res.setHeader('Location', intent.returnUrl)
      ctx.res.end()
    },
    'GET /v1/__mock/cashier/lost-callback': (ctx) => {
      const intent = intents.get(ctx.query.get('intent') ?? '')
      if (!intent) return ctx.sendRaw(404, { contentType: 'text/html; charset=utf-8', text: '<p>收银台链接已失效</p>' })
      intent.channelPaid = true
      ctx.res.statusCode = 302
      ctx.res.setHeader('Location', intent.returnUrl)
      ctx.res.end()
    },
  },
  routes: {
    'GET /v1/payment-methods': async (ctx) => {
      if (!(await gate(ctx))) return
      const q = ctx.query.get('amount')
      let amount: number | null = null
      if (q !== null && q !== '') {
        const n = /^\+?\d+$/.test(q) ? Number(q) : NaN
        if (!Number.isSafeInteger(n) || n < 0) {
          return ctx.fail(422, 'validation_failed', '请求参数校验未通过', {
            amount: '金额需为非负整数（分）',
          })
        }
        if (n > 0) amount = n
      }
      ctx.send(200, {
        methods: PAY_METHODS.map((m) => {
          const res: Record<string, unknown> = {
            provider: m.provider,
            provider_name: m.provider_name,
            method: m.method,
            label: m.label,
            fee_fixed: m.fee_fixed,
            fee_percent: m.fee_percent,
            min_amount: m.min_amount,
          }
          if (amount !== null) {
            const fee = surchargeOf(amount, m)
            res.fee = fee
            res.total = amount + fee
          }
          return res
        }),
      })
    },

    'POST /v1/orders': async (ctx) => {
      const body = await readStrict(ctx, ['plan_id', 'price_id', 'use_balance', 'coupon_code', 'new_copy', 'label', 'as_of', 'expect'])
      if (!body) return
      await ctx.idempotent('order_create', () =>
        guard(() => {
          const state = customerState(ctx.user.userId)
          if (!isUuid(body.price_id)) throw new BillingError(422, 'validation_failed', '参数不合法', { price_id: '必填' })
          const plan = findPlan(body.plan_id)
          if (!plan) throw new BillingError(404, 'not_found', '套餐不存在')
          if (!plan.allowNew) throw new BillingError(409, 'conflict', '该套餐当前不接受新购')
          const newCopy = body.new_copy === true
          const label = labelOf(body.label)
          const at = quoteTime(body)
          if (!newCopy) {
            const same = state.subs.filter((s) => s.plan_id === plan.id && (isLiveSub(s) || isRevivable(s, at)))
            if (same.length > 0) {
              const msg =
                plan.kind === 'one_time'
                  ? '你已有这个一次性套餐，可以叠加到原来那一份，或选择另开一份'
                  : '你已经有一份这个套餐，请续在原来那份上（链接不变），或选择另开一份'
              throw new BillingError(409, 'conflict', msg)
            }
          }
          if (newCopy && !label && state.subs.some((s) => s.plan_id === plan.id && !s.label && (isLiveSub(s) || isRevivable(s, at)))) {
            throw new BillingError(422, 'validation_failed', '参数不合法', { label: `不起名的话，App 里会有两个「${profileName('Pandora', null, plan.name)}」，分不清哪个是哪个` })
          }
          assertNoPendingNew(state, plan.id, plan.name)
          const { row, balance } = settle(state, quoteRows(state, { action: 'new', plan_id: plan.id, coupon_code: body.coupon_code, new_copy: newCopy }, at, true), body.price_id, body)
          const price = plan.prices.find((p) => p.id === row.price_id)!
          const order = placeOrder(state, {
            kind: 'new',
            subtotal: row.subtotal,
            discount: row.discount,
            total: row.total,
            applied: balance.applied,
            waived: balance.waived,
            couponCode: row.coupon?.code,
            planName: plan.name,
            itemName: plan.name,
            price,
            effect: { type: 'new', planId: plan.id, priceId: price.id, label },
          })
          return { status: 201, body: createdView(order) }
        }),
      )
    },

    'POST /v1/me/subscriptions/:id/renew': async (ctx) => {
      const body = await readStrict(ctx, ['price_id', 'use_balance', 'coupon_code', 'as_of', 'expect'])
      if (!body) return
      await ctx.idempotent('subscription_renewal_create', () =>
        guard(() => {
          const state = customerState(ctx.user.userId)
          const sub = state.subs.find((s) => s.id === ctx.params.id)
          if (!sub) throw new BillingError(404, 'not_found', '订阅不存在')
          const plan = findPlan(sub.plan_id)
          if (plan?.kind === 'one_time') throw new BillingError(409, 'conflict', '目标套餐不允许变更')
          assertNoOpenChange(state, sub.id)
          const rows = quoteRows(state, { action: 'renew', subscription_id: sub.id, coupon_code: body.coupon_code }, quoteTime(body), true)
          const { row, balance } = settle(state, rows, (body.price_id as string | undefined) ?? sub.price_id, body)
          const plan2 = findPlan(sub.plan_id)!
          const price = plan2.prices.find((p) => p.id === row.price_id)!
          const order = placeOrder(state, {
            kind: 'renewal',
            subtotal: row.subtotal,
            discount: row.discount,
            total: row.total,
            applied: balance.applied,
            waived: balance.waived,
            couponCode: row.coupon?.code,
            planName: plan2.name,
            itemName: plan2.name,
            price,
            subscriptionId: sub.id,
            effect: { type: 'renewal', subId: sub.id, priceId: price.id },
          })
          return { status: 201, body: createdView(order) }
        }),
      )
    },

    'POST /v1/me/subscriptions/:id/stack': async (ctx) => {
      const body = await readStrict(ctx, ['price_id', 'use_balance', 'coupon_code', 'as_of', 'expect'])
      if (!body) return
      await ctx.idempotent('subscription_stack_create', () =>
        guard(() => {
          const state = customerState(ctx.user.userId)
          const sub = state.subs.find((s) => s.id === ctx.params.id)
          if (!sub) throw new BillingError(404, 'not_found', '订阅不存在')
          assertNoOpenChange(state, sub.id)
          const priceId = (body.price_id as string | undefined) ?? sub.price_id
          const rows = quoteRows(state, { action: 'stack', subscription_id: sub.id, coupon_code: body.coupon_code }, quoteTime(body), true)
          const { row, balance } = settle(state, rows, priceId, body)
          const plan = findPlan(sub.plan_id)!
          const price = plan.prices.find((p) => p.id === row.price_id)!
          const order = placeOrder(state, {
            kind: 'stack',
            subtotal: row.subtotal,
            discount: row.discount,
            total: row.total,
            applied: balance.applied,
            waived: balance.waived,
            couponCode: row.coupon?.code,
            planName: plan.name,
            itemName: plan.name,
            price,
            subscriptionId: sub.id,
            effect: { type: 'stack', subId: sub.id, priceId: price.id },
          })
          return { status: 201, body: createdView(order) }
        }),
      )
    },

    'POST /v1/me/subscriptions/:id/change-plan': async (ctx) => {
      const body = await readStrict(ctx, ['plan_id', 'price_id', 'use_balance', 'coupon_code', 'as_of', 'expect'])
      if (!body) return
      await ctx.idempotent('subscription_change_plan_create', () =>
        guard(() => {
          const state = customerState(ctx.user.userId)
          const sub = state.subs.find((s) => s.id === ctx.params.id)
          if (!sub) throw new BillingError(404, 'not_found', '订阅不存在')
          if (!isUuid(body.plan_id)) throw new BillingError(422, 'validation_failed', '参数不合法', { plan_id: '必填' })
          if (!isUuid(body.price_id)) throw new BillingError(422, 'validation_failed', '参数不合法', { price_id: '必填' })
          assertNoOpenChange(state, sub.id)
          const rows = quoteRows(state, { action: 'change', subscription_id: sub.id, plan_id: body.plan_id, coupon_code: body.coupon_code }, quoteTime(body), true)
          const { row, balance } = settle(state, rows, body.price_id, body)
          const plan = findPlan(body.plan_id)!
          const price = plan.prices.find((p) => p.id === row.price_id)!
          const order = placeOrder(state, {
            kind: 'upgrade',
            subtotal: row.subtotal,
            discount: row.discount,
            credit: row.credit,
            total: row.total,
            applied: balance.applied,
            waived: balance.waived,
            couponCode: row.coupon?.code,
            planName: plan.name,
            itemName: plan.name,
            price,
            subscriptionId: sub.id,
            effect: { type: 'upgrade', subId: sub.id, planId: plan.id, priceId: price.id, credit: row.credit, refund: row.refund },
          })
          return { status: 201, body: createdView(order) }
        }),
      )
    },

    'POST /v1/orders/:id/pay': async (ctx) => {
      const body = await readStrict(ctx, ['provider', 'method', 'return_url', 'expected_total', 'replace_intent_id'])
      if (!body) return
      const state = customerState(ctx.user.userId)
      const order = state.orders.find((o) => o.id === ctx.params.id)
      if (typeof body.provider !== 'string' || body.provider === '') return ctx.fail(422, 'validation_failed', '参数不合法', { provider: '必填' })
      if (!order) return ctx.fail(404, 'not_found', '订单不存在')
      if (order.status === 'pending_payment' && order.expires_at && new Date(order.expires_at).getTime() <= mockNow()) return ctx.fail(409, 'order_lapsed', '这张订单已超过付款期限，请取消后重新下单')
      sweepExpired(state)
      const channel = PAY_METHODS.find((m) => m.provider === body.provider && (body.method === undefined || m.method === body.method))
      if (!channel) return ctx.fail(404, 'not_found', '未知的支付渠道')
      if (order.status !== 'pending_payment') return ctx.fail(409, 'conflict', '该订单当前状态不可支付')
      if (order.payable_amount <= 0) return ctx.fail(409, 'conflict', '该订单无需外部支付')
      if (order.payable_amount < channel.min_amount) return ctx.fail(409, 'below_method_minimum', `这个付款方式最低付 ¥${(channel.min_amount / 100).toFixed(2)}，请换一种付款方式`)
      const origin = `http://${ctx.req.headers.host}`
      const returnUrl = typeof body.return_url === 'string' && body.return_url.startsWith(`${origin}/`) ? body.return_url : `${origin}/#orders`
      const surcharge = surchargeOf(order.payable_amount, channel)
      const total = order.payable_amount + surcharge
      if (body.expected_total !== undefined && body.expected_total !== total) return ctx.fail(409, 'price_changed', '实付金额已变，请刷新后重新选择付款方式。')
      const current = channelIntent(ctx.user.userId, order.id)
      if (body.replace_intent_id !== undefined) {
        const old = typeof body.replace_intent_id === 'string' && intents.get(body.replace_intent_id)
        if (!old || old !== current || old.channelPaid || !old.method || old.method !== channel.method || old.provider === channel.provider) {
          return ctx.fail(409, 'payment_unverified', '请先核实付款记录，不要重复付款。')
        }
      }
      const existing = [...intents.entries()].find(([, v]) => v === current && v.provider === channel.provider && v.method === channel.method)
      const creating = creatingOf(state)
      if (channel.provider === 'btcpay' && existing === undefined && !creating.has(order.id)) {
        creating.add(order.id)
        return ctx.fail(409, 'payment_in_progress', '支付正在发起，请稍候')
      }
      creating.delete(order.id)
      const intentId = existing?.[0] ?? randomUUID()
      order.hasIntent = true
      if (typeof body.replace_intent_id === 'string') intents.delete(body.replace_intent_id)
      intents.set(intentId, { ...existing?.[1], total, userId: ctx.user.userId, orderId: order.id, returnUrl, provider: channel.provider, method: channel.method })
      ctx.send(201, {
        intent_id: intentId,
        http_method: channel.httpMethod,
        redirect_url: `${origin}/v1/__mock/cashier?intent=${intentId}`,
        form_fields: channel.httpMethod === 'POST' ? { out_trade_no: order.order_no } : {},
        amount: order.payable_amount + surcharge,
        surcharge,
        reused: existing !== undefined,
        // 链上 USDT（Go epay onchain.go）：服务端替用户打开网关拿到的页内付款信息，omitempty；用户端现在只用 redirect_url（网关的收银台）
        ...(channel.method.startsWith('usdt') ? { display: onChainDisplay(total, channel.method.slice(5)) } : {}),
      })
    },
  },
}

/** Go payDisplay 的形状：数量是字符串、别当浮点；地址是不可用的占位串，汇率按 7.2 粗算，只为形状。
 *  Go 另带 qr（地址的 PNG 二维码 data URL，omitempty）；假后端不画 PNG，按「画不出来」让它缺席 */
function onChainDisplay(cents: number, network: string) {
  return {
    address: 'T' + 'X'.repeat(33),
    amount: (cents / 100 / 7.2).toFixed(2),
    token: 'USDT',
    network,
    expires_at: new Date(mockNow() + 10 * 60_000).toISOString(),
    expired: false,
  }
}

/** 备注名经 NormalizeLabel；不合规回 422 fields.label */
function labelOf(raw: unknown): string | null {
  if (raw === undefined || raw === null) return null
  if (typeof raw !== 'string') throw new BillingError(422, 'validation_failed', '参数不合法', { label: '须为字符串' })
  const n = normalizeLabel(raw)
  if ('error' in n) throw new BillingError(422, 'validation_failed', '参数不合法', { label: n.error })
  return n.ok || null
}
