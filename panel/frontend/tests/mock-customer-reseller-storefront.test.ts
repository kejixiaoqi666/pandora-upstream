import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { linkUrl } from '../dev/mock/customer/fixtures'
import { rs } from '../dev/mock/customer/reseller'
import { commissionSchema, resellerMeSchema } from '../src/customer/queries'
import { storefrontOrdersSchema, storefrontSchema } from '../src/customer/screens/reseller/schemas'
import { createdSchema, intentSchema, lookupSchema, orderSchema, payMethodsSchema, shopSchema } from '../src/customer/shop/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 分销分站：分销中心里的设置与订单、客户在分站上买与续费、付款开通、利润记进佣金（契约「分销分站」）。
describe('mock api · customer reseller storefront', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  let userId: string
  const S = 'k3f9q2xa'
  const call = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, auth, method, path, body, key)
  const anon = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, {}, method, path, body, key)
  const json = async <T>(res: Response | Promise<Response>, schema: { parse: (x: unknown) => T }) => schema.parse(await (await res).json())

  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    const login = await loginAs(base, MOCK_ACCOUNTS.customer)
    userId = login.user_id
    auth = bearer(login.access_token)
  })
  afterAll(async () => {
    await close(server)
  })

  it('总览带发布开关；演示分站开着，按套餐列出标了价的档', async () => {
    expect((await json(call('GET', '/v1/me/reseller'), resellerMeSchema)).storefront_released).toBe(true)
    const front = await json(call('GET', '/v1/me/reseller/storefront'), storefrontSchema)
    expect(front).toMatchObject({ enabled: true, code: S, url: `https://rsub.example.test/shop?s=${S}` })
    const listed = front.items.filter((i) => i.amount !== null)
    expect(listed.length).toBe(6)
    for (const i of front.items) expect(i.cost).toBe(Math.trunc((i.list_amount * 8000) / 10000))
    const shop = await json(anon('GET', `/v1/shop?s=${S}`), shopSchema)
    expect(shop.title).toBe('小蓝加速')
    expect(shop.plans.map((p) => [p.name, p.prices.length])).toEqual([
      ['标准版', 3],
      ['专业版', 2],
      ['永久版', 1],
    ])
    expect((await anon('GET', '/v1/shop?s=nope')).status).toBe(404)
  })

  it('保存是全量：低于拿货价、超上限标到那一行，什么都不改；没列的下架', async () => {
    const front = await json(call('GET', '/v1/me/reseller/storefront'), storefrontSchema)
    const [a, b] = front.items
    const bad = await call('PUT', '/v1/me/reseller/storefront', { enabled: true, title: '小蓝', prices: [{ price_id: a!.price_id, amount: a!.cost - 1 }, { price_id: b!.price_id, amount: 1_000_001 }] })
    expect(bad.status).toBe(422)
    const fields = ((await bad.json()) as { error: { fields: Record<string, string> } }).error.fields
    expect(fields[`prices.${a!.price_id}`]).toBe(`不能低于拿货价 ¥${(a!.cost / 100).toFixed(2)}`)
    expect(fields[`prices.${b!.price_id}`]).toBe('不能超过 ¥10000')
    expect((await call('PUT', '/v1/me/reseller/storefront', { enabled: true, title: 'x'.repeat(41), prices: [] })).status).toBe(422)
    expect((await call('PUT', '/v1/me/reseller/storefront', { enabled: true, title: '', prices: [], extra: 1 })).status).toBe(400)
    expect((await json(call('GET', '/v1/me/reseller/storefront'), storefrontSchema)).items.filter((i) => i.amount !== null).length).toBe(6)

    const keep = front.items.filter((i) => i.amount !== null).map((i) => ({ price_id: i.price_id, amount: i.amount! }))
    const saved = await json(call('PUT', '/v1/me/reseller/storefront', { enabled: true, title: '', prices: keep.slice(1) }), storefrontSchema)
    expect(saved.items.find((i) => i.price_id === keep[0]!.price_id)?.amount).toBeNull()
    // 分站名留空时用品牌名，再没有用「订阅商店」
    expect((await json(anon('GET', `/v1/shop?s=${S}`), shopSchema)).title).toBe('订阅商店')
    await call('PUT', '/v1/me/reseller/storefront', { enabled: true, title: '小蓝加速', prices: keep })
  })

  it('关掉分站或关掉发布开关后，公开接口回 404', async () => {
    const front = await json(call('GET', '/v1/me/reseller/storefront'), storefrontSchema)
    const prices = front.items.filter((i) => i.amount !== null).map((i) => ({ price_id: i.price_id, amount: i.amount! }))
    await call('PUT', '/v1/me/reseller/storefront', { enabled: false, title: front.title, prices })
    expect((await anon('GET', `/v1/shop?s=${S}`)).status).toBe(404)
    await call('PUT', '/v1/me/reseller/storefront', { enabled: true, title: front.title, prices })
    await call('POST', '/v1/__mock/storefront', { released: false })
    expect((await json(call('GET', '/v1/me/reseller'), resellerMeSchema)).storefront_released).toBe(false)
    expect((await anon('GET', `/v1/shop?s=${S}`)).status).toBe(404)
    await call('POST', '/v1/__mock/storefront', { released: true })
    expect((await anon('GET', `/v1/shop?s=${S}`)).status).toBe(200)
  })

  it('新买：下单幂等、付款走假收银台、开通后给链接，利润记成分站收益', async () => {
    const shop = await json(anon('GET', `/v1/shop?s=${S}`), shopSchema)
    const price = shop.plans[0]!.prices[0]!
    const methods = await json(anon('GET', `/v1/shop/pay-methods?s=${S}&amount=${price.amount}`), payMethodsSchema)
    expect(methods.methods.every((m) => m.total !== undefined)).toBe(true)

    const body = { s: S, price_id: price.price_id, link: '' }
    expect((await anon('POST', '/v1/shop/orders', body)).status).toBe(400)
    const first = await anon('POST', '/v1/shop/orders', body, 'shop-new-1')
    expect(first.status).toBe(201)
    const created = createdSchema.parse(await first.json())
    expect(createdSchema.parse(await (await anon('POST', '/v1/shop/orders', body, 'shop-new-1')).json())).toEqual(created)
    expect((await anon('POST', '/v1/shop/orders', { ...body, link: 'x' }, 'shop-new-1')).status).toBe(409)

    const path = `/v1/shop/orders/${created.order_id}`
    expect((await anon('POST', path, { token: 'f'.repeat(64), refresh: false })).status).toBe(404)
    // 编号对不上这张单的分站：付款、查单都当不存在
    expect((await anon('POST', `${path}/pay`, { s: 'zzzzzzzz', token: created.token, provider: 'epay', method: 'alipay' })).status).toBe(404)
    expect((await anon('POST', path, { s: 'zzzzzzzz', token: created.token, refresh: false })).status).toBe(404)
    expect((await json(anon('POST', path, { s: S, token: created.token, refresh: false }), orderSchema)).status).toBe('pending')
    const intent = await json(anon('POST', `${path}/pay`, { s: S, token: created.token, provider: 'epay', method: 'alipay' }), intentSchema)
    const cashier = new URL(intent.redirect_url)
    const done = await fetch(`${base}${cashier.pathname}/complete${cashier.search}`, { redirect: 'manual' })
    expect(done.status).toBe(302)
    // 回跳地址不带 token
    expect(done.headers.get('location')).toBe(`/shop/shop.html?s=${S}#order=${created.order_id}`)

    const order = await json(anon('POST', path, { s: S, token: created.token, refresh: false }), orderSchema)
    expect(order.status).toBe('fulfilled')
    expect(order.subscription).toMatchObject({ import_url: '', activation_pending: true, expires_at: null })
    expect(rs(userId).subs.some((x) => linkUrl(x.token) === order.subscription!.link)).toBe(true)

    const recent = await json(call('GET', '/v1/me/reseller/storefront/orders?limit=20'), storefrontOrdersSchema)
    const row = recent.items.find((o) => o.order_no === created.order_no)!
    expect(row).toMatchObject({ status: 'fulfilled', amount: price.amount, profit: price.amount - 2320 })
    const commission = await json(call('GET', '/v1/me/commission'), commissionSchema)
    expect(commission.entries.find((e) => e.order_no === created.order_no)).toMatchObject({ source: 'shop', from: '', amount: row.profit, status: 'pending' })
  })

  it('回调丢了：查单 refresh 才开通', async () => {
    const shop = await json(anon('GET', `/v1/shop?s=${S}`), shopSchema)
    const created = await json(anon('POST', '/v1/shop/orders', { s: S, price_id: shop.plans[1]!.prices[0]!.price_id, link: '' }, 'shop-lost'), createdSchema)
    const path = `/v1/shop/orders/${created.order_id}`
    const intent = await json(anon('POST', `${path}/pay`, { s: S, token: created.token, provider: 'epay', method: 'wxpay' }), intentSchema)
    const cashier = new URL(intent.redirect_url)
    await fetch(`${base}${cashier.pathname}/lost-callback${cashier.search}`, { redirect: 'manual' })
    // 编号对不上这张单的分站：付款、查单都当不存在
    expect((await anon('POST', `${path}/pay`, { s: 'zzzzzzzz', token: created.token, provider: 'epay', method: 'alipay' })).status).toBe(404)
    expect((await anon('POST', path, { s: 'zzzzzzzz', token: created.token, refresh: false })).status).toBe(404)
    expect((await json(anon('POST', path, { s: S, token: created.token, refresh: false }), orderSchema)).status).toBe('pending')
    expect((await json(anon('POST', path, { s: S, token: created.token, refresh: true }), orderSchema)).status).toBe('fulfilled')
    expect((await anon('POST', `${path}/pay`, { s: S, token: created.token, provider: 'epay', method: 'alipay' })).status).toBe(409)
  })

  it('续费：按链接查到本店的订阅，付完顺延，链接不变；一次性套餐不能续', async () => {
    const r = rs(userId)
    const sub = r.subs.find((x) => x.id === '0193a000-0000-7000-8000-00000000d003')!
    const link = linkUrl(sub.token)
    expect((await anon('POST', '/v1/shop/renew/lookup', { s: S, link: 'https://sub.example.test/s/nope' })).status).toBe(404)
    const found = await json(anon('POST', '/v1/shop/renew/lookup', { s: S, link }), lookupSchema)
    expect(found).toMatchObject({ plan_name: '标准版', renewable: true, activation_pending: false })
    expect(found.prices.length).toBe(3)

    const before = sub.periodEnd!
    const created = await json(anon('POST', '/v1/shop/orders', { s: S, price_id: found.prices[0]!.price_id, link }, 'shop-renew'), createdSchema)
    expect(created.kind).toBe('renewal')
    const intent = await json(anon('POST', `/v1/shop/orders/${created.order_id}/pay`, { s: S, token: created.token, provider: 'epay', method: 'alipay' }), intentSchema)
    const cashier = new URL(intent.redirect_url)
    await fetch(`${base}${cashier.pathname}/complete${cashier.search}`, { redirect: 'manual' })
    const order = await json(anon('POST', `/v1/shop/orders/${created.order_id}`, { s: S, token: created.token, refresh: false }), orderSchema)
    // 续费单不回链接：付款的人本来就有，分销商换了链接后旧续费单也拿不到新的
    expect(order.subscription).toMatchObject({ link: '', import_url: '' })
    expect(sub.periodEnd!).toBeGreaterThan(before)

    const forever = r.subs.find((x) => x.permanent)!
    expect(await json(anon('POST', '/v1/shop/renew/lookup', { s: S, link: linkUrl(forever.token) }), lookupSchema)).toMatchObject({ renewable: false, prices: [] })
    expect((await anon('POST', '/v1/shop/orders', { s: S, price_id: found.prices[0]!.price_id, link: linkUrl(forever.token) }, 'shop-renew-forever')).status).toBe(409)
  })

  it('自有域名上（不带 s）开通后给添加页面的地址', async () => {
    const shop = await json(anon('GET', '/v1/shop'), shopSchema)
    const created = await json(anon('POST', '/v1/shop/orders', { s: '', price_id: shop.plans[0]!.prices[0]!.price_id, link: '' }, 'shop-own'), createdSchema)
    const intent = await json(anon('POST', `/v1/shop/orders/${created.order_id}/pay`, { s: S, token: created.token, provider: 'epay', method: 'alipay' }), intentSchema)
    const cashier = new URL(intent.redirect_url)
    const done = await fetch(`${base}${cashier.pathname}/complete${cashier.search}`, { redirect: 'manual' })
    expect(done.headers.get('location')).toBe(`/shop/shop.html#order=${created.order_id}`)
    const order = await json(anon('POST', `/v1/shop/orders/${created.order_id}`, { s: S, token: created.token, refresh: false }), orderSchema)
    expect(order.subscription?.import_url).toMatch(/^https:\/\/.+\/import$/)
  })
})
