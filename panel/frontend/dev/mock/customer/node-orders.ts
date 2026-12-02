import type { MockModule } from '../types.ts'
import { BillingError, createdView, placeOrder, readStrict } from './billing.ts'
import { customerState } from './fixtures.ts'
import { nodeOffer, nodeQuoteRows } from './nodes.ts'
import { quoteTime, settle } from './quote.ts'

// ---------------------------------------------------------------------------
// 买（或续）独立节点：POST /v1/me/node-orders（照 Go order/service/node_order.go 的 CreateNodeOrder，幂等 node_order_create）。
// 金额走报价 action=node，带 as_of + expect 重算比对；不收优惠码；同一商品已有待付单回 409 order_pending。
// 单独成文件：nodes.ts 被 quote.ts 引用，这里要反过来用 quote.ts 的 settle，放在一起会成环。
// ---------------------------------------------------------------------------
export const nodeOrders: MockModule = {
  routes: {
    'POST /v1/me/node-orders': async (ctx) => {
      const body = await readStrict(ctx, ['price_id', 'subscription_id', 'use_balance', 'coupon_code', 'as_of', 'expect'])
      if (!body) return
      await ctx.idempotent('node_order_create', () => {
        try {
          if (body.coupon_code !== undefined && body.coupon_code !== '') throw new BillingError(422, 'validation_failed', '购买独立节点暂不支持优惠码')
          const state = customerState(ctx.user.userId)
          const at = quoteTime(body)
          const offer = nodeOffer(state, body.price_id, body.subscription_id, at)
          const { row, balance } = settle(state, nodeQuoteRows(state, offer.productId, undefined, at), offer.price.id, body)
          const order = placeOrder(state, {
            kind: 'node',
            subtotal: row.subtotal,
            discount: 0,
            total: row.total,
            applied: balance.applied,
            itemName: offer.name,
            price: offer.price,
            subscriptionId: offer.subId ?? undefined,
            effect: { type: 'node', productId: offer.productId, priceId: offer.price.id, subId: offer.subId },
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
