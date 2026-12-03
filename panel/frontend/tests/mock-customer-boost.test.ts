import type { Server } from 'node:http'
import { afterAll, beforeAll, beforeEach, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { customerState } from '../dev/mock/customer/fixtures'
import { quoteSchema } from '../src/customer/screens/common/quote-schema'
import { subscriptionsSchema } from '../src/customer/subscription-schema'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

const STD_PLAN = '6f1c2a10-0000-4000-8000-000000000001'
const GIB = 1024 ** 3

// 默认场景第一份是专业版；用例先改成标准版（加油包 20G ¥8、50G ¥18）
describe('mock api · customer traffic boost', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  let userId: string
  let n = 0
  const key = () => `key-boost-${++n}`
  const call = (method: string, path: string, body?: unknown, idem = false) => mockFetch(base, auth, method, path, body, idem ? key() : undefined)
  const subs = async () => subscriptionsSchema.parse(await (await call('GET', '/v1/me/subscriptions')).json())
  const quote = async (body: unknown) => {
    const res = await call('POST', '/v1/me/checkout/quote', body)
    expect(res.status, JSON.stringify(body)).toBe(200)
    return quoteSchema.parse(await res.json())
  }

  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    const cred = await loginAs(base, MOCK_ACCOUNTS.customer)
    userId = cred.user_id
    auth = bearer(cred.access_token)
  })
  afterAll(() => close(server))
  beforeEach(async () => {
    expect((await call('POST', '/v1/__mock/customer-scenario', { name: 'default' })).status).toBe(200)
    customerState(userId).subs[0]!.plan_id = STD_PLAN
  })

  it('订阅带 boosts 档位；报价每档一条，boost_bytes 在行上，可只报一档', async () => {
    const [sub] = (await subs()).subscriptions
    expect(sub!.boosts).toEqual([
      { traffic_bytes: 20 * GIB, price: 800 },
      { traffic_bytes: 50 * GIB, price: 1800 },
    ])
    const q = await quote({ action: 'boost', subscription_id: sub!.id })
    expect(q.quotes.map((r) => [r.boost_bytes, r.total, r.price_id])).toEqual([
      [20 * GIB, 800, null],
      [50 * GIB, 1800, null],
    ])
    const one = await quote({ action: 'boost', subscription_id: sub!.id, boost_bytes: 50 * GIB })
    expect(one.quotes).toHaveLength(1)
  })

  it('带券码：报价落 coupon_error、建单 422', async () => {
    const [sub] = (await subs()).subscriptions
    const q = await quote({ action: 'boost', subscription_id: sub!.id, coupon_code: 'SAVE10' })
    expect(q.quotes[0]!.coupon_error).toBe('流量加油包不能使用优惠码')
    expect(q.quotes[0]!.discount).toBe(0)
    const body = { boost_bytes: 20 * GIB, coupon_code: 'SAVE10', as_of: q.as_of, expect: { total: 800, balance_applied: 0, payable: 800 } }
    expect((await call('POST', `/v1/me/subscriptions/${sub!.id}/boost`, body, true)).status).toBe(422)
  })

  it('建单 201 → 再报价 409 order_pending → 付款后本期多出流量', async () => {
    const [sub] = (await subs()).subscriptions
    const q = await quote({ action: 'boost', subscription_id: sub!.id, boost_bytes: 20 * GIB })
    const r = q.quotes[0]!
    const body = { boost_bytes: 20 * GIB, as_of: q.as_of, expect: { total: r.total, balance_applied: 0, payable: r.total } }
    const res = await call('POST', `/v1/me/subscriptions/${sub!.id}/boost`, body, true)
    expect(res.status).toBe(201)
    const order = (await res.json()) as { order_id: string; payable_amount: number }
    expect(order.payable_amount).toBe(800)

    const again = await call('POST', '/v1/me/checkout/quote', { action: 'boost', subscription_id: sub!.id })
    expect(again.status).toBe(409)
    const err = ((await again.json()) as { error: { code: string; message: string; fields: Record<string, string> } }).error
    expect(err.code).toBe('order_pending')
    expect(err.message).toBe('你有一张还没付款的流量加油包订单，继续付款或取消后再买')
    expect(err.fields.order_id).toBe(order.order_id)

    const pay = await call('POST', `/v1/orders/${order.order_id}/pay`, { provider: 'epay', method: 'alipay', return_url: `${base}/#/x` })
    const intent = new URL(((await pay.json()) as { redirect_url: string }).redirect_url).searchParams.get('intent')!
    expect((await fetch(`${base}/v1/__mock/cashier/complete?intent=${intent}`, { redirect: 'manual' })).status).toBe(302)

    const detail = (await (await call('GET', `/v1/orders/${order.order_id}`)).json()) as { order: { status: string; kind: string; items: { name: string }[] } }
    expect(detail.order).toMatchObject({ status: 'fulfilled', kind: 'boost' })
    expect(detail.order.items[0]!.name).toBe('流量加油包 · 标准版')
    const [after] = (await subs()).subscriptions
    expect(after!.bonus_bytes).toBe(sub!.bonus_bytes + 20 * GIB)
  })

  it('没配档位的套餐报价为空；档位不在套餐里建单 409', async () => {
    const state = customerState(userId)
    const [sub] = (await subs()).subscriptions
    expect((await quote({ action: 'boost', subscription_id: sub!.id, boost_bytes: 7 * GIB })).quotes).toHaveLength(0)
    const q = await quote({ action: 'boost', subscription_id: sub!.id })
    const body = { boost_bytes: 7 * GIB, as_of: q.as_of, expect: { total: 800, balance_applied: 0, payable: 800 } }
    expect((await call('POST', `/v1/me/subscriptions/${sub!.id}/boost`, body, true)).status).toBe(409)
    state.subs[0]!.plan_id = '6f1c2a10-0000-4000-8000-000000000004' // 一次性套餐不卖
    expect((await quote({ action: 'boost', subscription_id: sub!.id })).quotes).toHaveLength(0)
  })
})
