import type { MockModule } from '../types.ts'
import { assertNoPendingBoost, BillingError, createdView, isUuid, placeOrder, readStrict } from './billing.ts'
import { findPlan } from './catalog.ts'
import { isLiveSub, customerState } from './fixtures.ts'
import { quoteRows, quoteTime, settle } from './quote.ts'

export const boost: MockModule = {
  routes: {
    'POST /v1/me/subscriptions/:id/boost': async (ctx) => {
      const body = await readStrict(ctx, ['boost_bytes', 'use_balance', 'coupon_code', 'as_of', 'expect'])
      if (!body) return
      await ctx.idempotent('order_create', () => {
        try {
          if (typeof body.boost_bytes !== 'number' || !Number.isInteger(body.boost_bytes) || body.boost_bytes <= 0) {
            throw new BillingError(422, 'validation_failed', '参数不合法', { boost_bytes: '必填，选一档' })
          }
          const state = customerState(ctx.user.userId)
          const subId = ctx.params.id
          if (!isUuid(subId)) throw new BillingError(404, 'not_found', '订阅不存在')
          const sub = state.subs.find((s) => s.id === subId)
          if (!sub) throw new BillingError(404, 'not_found', '订阅不存在')
          if (!isLiveSub(sub)) throw new BillingError(422, 'validation_failed', '这一份不在生效中，不能加流量')
          const plan = findPlan(sub.plan_id)
          if (!plan || plan.kind !== 'subscription' || sub.limitBytes === null || sub.limitBytes <= 0 || !plan.boosts?.some((b) => b.bytes === body.boost_bytes)) {
            throw new BillingError(409, 'conflict', '这个套餐不提供这一档流量加油包')
          }
          assertNoPendingBoost(state, sub.id)
          const planName = plan.name ?? sub.plan_name
          const rows = quoteRows(state, { action: 'boost', subscription_id: sub.id, boost_bytes: body.boost_bytes, coupon_code: body.coupon_code }, quoteTime(body), true)
          const { row, balance } = settle(state, rows, null, body)
          const order = placeOrder(state, {
            kind: 'boost',
            subtotal: row.subtotal,
            discount: 0,
            total: row.total,
            applied: balance.applied,
            waived: balance.waived,
            planName,
            itemName: `流量加油包 · ${planName}`,
            subscriptionId: sub.id,
            effect: { type: 'boost', subId: sub.id, bytes: body.boost_bytes },
          })
          return { status: 201, body: createdView(order) }
        } catch (e) {
          if (e instanceof BillingError) return e.result()
          throw e
        }
      })
    },
  },
}
