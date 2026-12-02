import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { nextTrafficEnd } from '../dev/mock/customer/nodes'
import { myNodeGrantsSchema, nodeShopSchema } from '../src/customer/screens/common/node-shop'
import { quoteSchema } from '../src/customer/screens/common/quote-schema'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

const GIB = 1024 ** 3

describe('mock api · customer 独立节点（00183 单独计流量）', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  let n = 0
  const call = (method: string, path: string, body?: unknown, idem = false) => mockFetch(base, auth, method, path, body, idem ? `node-${++n}` : undefined)
  const scenario = async (name: string) => expect((await call('POST', '/v1/__mock/customer-scenario', { name })).status).toBe(200)
  const shop = async () => nodeShopSchema.parse(await (await call('GET', '/v1/me/node-shop')).json()).items
  const grants = async () => myNodeGrantsSchema.parse(await (await call('GET', '/v1/me/node-grants')).json()).grants

  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.customer)).access_token)
  })
  afterAll(() => close(server))

  it('清零日照 Go nextGrantTrafficEnd：1/31 买的第一期到 3/3，之后 3/31、5/1，不漂移', () => {
    const jan31 = Date.parse('2026-01-31T10:00:00Z')
    expect(new Date(nextTrafficEnd(jan31, jan31)).toISOString()).toBe('2026-03-03T10:00:00.000Z')
    expect(new Date(nextTrafficEnd(jan31, Date.parse('2026-03-03T10:00:00Z'))).toISOString()).toBe('2026-03-31T10:00:00.000Z')
    expect(new Date(nextTrafficEnd(jan31, Date.parse('2026-04-02T00:00:00Z'))).toISOString()).toBe('2026-05-01T10:00:00.000Z')
  })

  it('买一个节点：用余额付清当场开通，本期 0 / 100G、一个月后清零，不收优惠码', async () => {
    await scenario('default')
    const item = (await shop()).find((i) => i.name === '东京专线')!
    expect(item).toMatchObject({ held: false, can_buy: true, traffic_bytes: 100 * GIB })
    const qr = await call('POST', '/v1/me/checkout/quote', { action: 'node', node_product_id: item.id, coupon_code: 'X' })
    const q = quoteSchema.parse(await qr.json())
    const month = q.quotes.find((r) => r.interval === 'month' && r.interval_count === 1)!
    expect(month).toMatchObject({ subtotal: 1500, discount: 0, coupon_error: '购买独立节点暂不支持优惠码', previous_end: null })

    const withCoupon = await call('POST', '/v1/me/node-orders', { price_id: month.price_id, coupon_code: 'X' }, true)
    expect(withCoupon.status).toBe(422)

    const split = month.with_balance
    const res = await call('POST', '/v1/me/node-orders', { price_id: month.price_id, use_balance: split.applied, as_of: q.as_of, expect: { total: month.total, balance_applied: split.applied, payable: split.payable } }, true)
    expect(res.status).toBe(201)
    expect(await res.json()).toMatchObject({ status: 'fulfilled', payable_amount: 0, balance_applied: 1500 })

    const g = (await grants()).find((x) => x.node_name === '东京专线')!
    expect(g).toMatchObject({ state: 'active', source: 'order', traffic: { limit_bytes: 100 * GIB, used_bytes: 0 } })
    const days = (Date.parse(g.traffic!.reset_at) - Date.now()) / 86_400_000
    expect(days).toBeGreaterThan(27)
    expect(days).toBeLessThan(32)
    // 买过以后商店里这一项变成续费
    expect((await shop()).find((i) => i.id === item.id)).toMatchObject({ held: true, can_buy: false, can_renew: true })
  })

  it('续费：到期日顺延，本期已用与清零日不动', async () => {
    await scenario('default')
    const before = (await grants()).find((x) => x.node_name === '香港 IPLC')!
    const item = (await shop()).find((i) => i.name === '香港 IPLC')!
    const q = quoteSchema.parse(await (await call('POST', '/v1/me/checkout/quote', { action: 'node', node_product_id: item.id })).json())
    const row = q.quotes.find((r) => r.interval_count === 1)!
    expect(row.previous_end).toBe(before.expires_at)
    const res = await call('POST', '/v1/me/node-orders', { price_id: row.price_id, use_balance: row.with_balance.applied, as_of: q.as_of, expect: { total: row.total, balance_applied: row.with_balance.applied, payable: row.with_balance.payable } }, true)
    expect(res.status).toBe(201)
    const after = (await grants()).find((x) => x.id === before.id)!
    expect(after.expires_at).toBe(row.period_end)
    expect(after.traffic).toEqual(before.traffic)
  })

  it('用完：只停这个节点（paused），订阅照常；后台加的不限额节点不带流量', async () => {
    await scenario('multi')
    const list = await grants()
    expect(list.find((x) => x.node_name === '香港 IPLC')).toMatchObject({ state: 'paused', traffic: { used_bytes: 100 * GIB, limit_bytes: 100 * GIB } })
    await scenario('default')
    expect((await grants()).find((x) => x.node_name === '洛杉矶 01')).toMatchObject({ state: 'active', source: 'admin', traffic: null })
  })

  it('没有在用的订阅：商店为空，报价找不到商品', async () => {
    await scenario('empty')
    expect(await shop()).toEqual([])
    const res = await call('POST', '/v1/me/checkout/quote', { action: 'node', node_product_id: '7a1c0d2e-4444-4d00-8000-000000000001' })
    // empty 场景没有商品种子；「有商品、没订阅」回 409 need_subscription 由 Go 的 TestNodeShopNeedsLivePlanPG 守
    expect(res.status).toBe(404)
  })
})
