import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { findPlan } from '../dev/mock/customer/catalog'
import { customerState } from '../dev/mock/customer/fixtures'
import { rs } from '../dev/mock/customer/reseller'
import { GIFT_DEMO } from '../dev/mock/customer/reseller-gift'
import { domainSchema, giftBatchesSchema, giftCardsSchema, giftLookupSchema, giftOpenedSchema, giftRevealedSchema, resellerListSchema } from '../src/customer/screens/reseller/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 新卡在兑换时结算，旧卡仍按原价退款。
describe('mock api · customer reseller gift cards', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  let userId: string
  const path = '/v1/me/reseller/gift-cards'
  const body = { plan_id: GIFT_DEMO.plan, price_id: GIFT_DEMO.price, count: 3, pay_on_redeem: true }
  const call = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, key ? { ...auth, 'Idempotency-Key': key } : auth, method, path, body)
  const anon = (path: string, body: unknown) => mockFetch(base, {}, 'POST', path, body)

  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    const login = await loginAs(base, MOCK_ACCOUNTS.customer)
    userId = login.user_id
    auth = bearer(login.access_token)
  })
  afterAll(async () => {
    await close(server)
  })

  const cards = async () => giftCardsSchema.parse(await (await call('GET', path)).json()).items
  const batches = async () => giftBatchesSchema.parse(await (await call('GET', '/v1/me/reseller/gift-card-batches')).json()).items
  const reveal = async (id: string) => giftRevealedSchema.parse(await (await call('POST', `${path}/reveal`, { ids: [id] })).json()).cards[0]!.code
  const refund = (ids: string[], key: string) => call('POST', `${path}/refund`, { ids }, key)

  it('验证完成前和解绑后使用平台地址，启用后仍保留旧卡入口', async () => {
    const endpoint = '/v1/me/reseller/domain'
    const host = 'shop.example.test'
    const get = async () => domainSchema.parse(await (await call('GET', endpoint)).json())
    const platform = (await get()).redeem_url
    expect(await (await call('POST', endpoint, { host })).json()).toMatchObject({ host, status: 'pending', redeem_url: platform })
    expect((await call('POST', endpoint, { host: 'other.example.test' })).status).toBe(409)
    expect(await (await call('POST', `${endpoint}/verify`, {})).json()).toMatchObject({ status: 'issuing', redeem_url: platform })
    expect(await get()).toMatchObject({ status: 'active', redeem_url: `https://${host}/redeem` })
    expect(giftCardsSchema.parse(await (await call('GET', path)).json())).toMatchObject({ redeem_url: `https://${host}/redeem`, platform_redeem_url: platform })
    expect(await (await call('DELETE', endpoint)).json()).toMatchObject({ status: 'none', redeem_url: platform })
  })

  it('不接受旧客户端或超过单批上限的开卡请求', async () => {
    for (const pay_on_redeem of [undefined, false]) {
      const res = await call('POST', `${path}/open`, { ...body, pay_on_redeem }, `old-${pay_on_redeem}`)
      expect(res.status).toBe(409)
      expect(await res.text()).toContain('刷新页面')
    }
    expect((await call('POST', `${path}/open`, { ...body, count: 201 }, 'too-many')).status).toBe(422)
  })

  it('旧卡没取出按原价退款；取出后不能退，兑换不再扣款', async () => {
    const state = customerState(userId)
    const before = state.balance
    const old = (await cards()).filter((c) => !c.pay_on_redeem && c.status === 'stock')
    const code = await reveal(old[0]!.id)
    expect((await refund([old[0]!.id], 'old-denied')).status).toBe(409)
    expect(await (await refund([old[1]!.id], 'old-ok')).json()).toEqual({ count: 1, total: 1920 })
    expect(await (await anon('/v1/redeem/preview', { code })).json()).toMatchObject({ shop_managed: false })
    const held = await (await anon('/v1/redeem', { code, password: 'buyer-pass-1' })).json() as { holder_id: string; link: string }
    expect(held.holder_id).toBeTruthy()
    const rotated = await (await anon('/v1/redeem/holder/rotate', { holder_id: held.holder_id, password: 'buyer-pass-1' })).json() as { link: string }
    expect(rotated.link).not.toBe(held.link)
    expect((await call('POST', `${path}/lookup`, { code })).status).toBe(404)
    expect(state.balance).toBe(before + 1920)
    expect(await batches()).toContainEqual(expect.objectContaining({ pay_on_redeem: false, total: 9600 }))
  })

  it('历史兑换扣款密码卡仍须密码，买家可找回、重置，店家不能代管', async () => {
    const card = (await cards()).find((c) => c.pay_on_redeem && !c.shop_managed && c.status === 'stock')!
    const before = customerState(userId).balance
    const code = await reveal(card.id)
    expect(await (await anon('/v1/redeem/preview', { code })).json()).toMatchObject({ shop_managed: false })
    expect((await anon('/v1/redeem', { code, retry_token: crypto.randomUUID() })).status).toBe(422)
    const password = 'buyer-pass-1'
    const held = await (await anon('/v1/redeem', { code, password })).json() as { holder_id: string; link: string }
    expect(held.holder_id).toBeTruthy()
    const credentials = { holder_id: held.holder_id, password }
    expect(await (await anon('/v1/redeem/holder', credentials)).json()).toEqual(held)
    const rotated = await (await anon('/v1/redeem/holder/rotate', credentials)).json() as { link: string }
    expect(rotated.link).toBeTruthy()
    expect(rotated.link).not.toBe(held.link)
    expect(customerState(userId).balance).toBe(before - 2320)
    expect((await call('POST', `${path}/lookup`, { code })).status).toBe(404)
  })

  it('余额和额度用完仍能开卡；新卡取出可再看、未兑可批量作废，兑换只结算一次', async () => {
    const state = customerState(userId)
    const r = rs(userId)
    state.balance = 0
    r.openedToday = r.dailyLimit
    const opened = await call('POST', `${path}/open`, body, 'gift-open-1')
    expect(opened.status).toBe(201)
    const result = giftOpenedSchema.parse(await opened.json())
    expect(result).toMatchObject({ count: 3, unit_price: 2320, total: 0 })
    expect(await (await call('POST', `${path}/open`, body, 'gift-open-1')).json()).toEqual(result)
    const fresh = (await cards()).slice(0, result.count)
    expect(fresh).toHaveLength(3)
    for (const card of fresh) expect(card).toMatchObject({ shop_managed: true, pay_on_redeem: true, unit_price: 0, status: 'stock' })
    const [a, b, c] = fresh
    const taken = await reveal(b!.id)
    expect(await reveal(b!.id)).toBe(taken)
    expect(await (await refund([b!.id, c!.id], 'void-pair')).json()).toEqual({ count: 2, total: 0 })
    expect((await anon('/v1/redeem', { code: taken, password: 'buyer-pass-1' })).status).toBe(409)
    expect(state.balance).toBe(0)
    expect(r.openedToday).toBe(r.dailyLimit)
    const code = (await reveal(a!.id)).toLowerCase()
    expect(code.toUpperCase()).toMatch(/^PD-[0-9A-Z]{4}(-[0-9A-Z]{4}){3}$/)
    expect(await (await anon('/v1/redeem/preview', { code })).json()).toMatchObject({ shop_managed: true, redeemed: false })
    expect((await call('POST', `${path}/lookup`, { code })).status).toBe(404)
    expect((await anon('/v1/redeem', { code, password: 'buyer-pass-1' })).status).toBe(422)
    const retry_token = crypto.randomUUID()
    const redeem = () => anon('/v1/redeem', { code, retry_token })
    r.openedToday = 0
    expect((await redeem()).status).toBe(409)
    state.balance = 5000
    r.openedToday = r.dailyLimit
    expect((await redeem()).status).toBe(409)
    r.openedToday = 0
    const plan = findPlan(body.plan_id)!
    plan.allowNew = false
    try {
      expect((await redeem()).status).toBe(409)
    } finally {
      plan.allowNew = true
    }
    expect((await cards())[0]).toMatchObject({ unit_price: 0, status: 'revealed' })
    r.discountBP = 3000
    const first = await redeem()
    const held = (await first.json()) as { link: string; import_url: string }
    expect(first.status).toBe(200)
    expect(held.import_url).toBeTruthy()
    expect(held).not.toHaveProperty('holder_id')
    expect(await (await redeem()).json()).toEqual(held)
    expect((await anon('/v1/redeem', { code, retry_token: crypto.randomUUID() })).status).toBe(409)
    expect((await refund([a!.id], 'used')).status).toBe(409)
    expect(state.balance).toBe(5000 - 2030)
    expect(r.openedToday).toBe(1)
    expect((await cards())[0]).toMatchObject({ pay_on_redeem: true, unit_price: 2030, status: 'redeemed' })
    expect((await batches())[0]).toMatchObject({ id: result.batch_id, pay_on_redeem: true, unit_price: 2320, total: 0, voided: 2, redeemed: 1 })
    const { subscription_id } = giftLookupSchema.parse(await (await call('POST', `${path}/lookup`, { code })).json())
    expect((await cards())[0]).toMatchObject({ shop_managed: true, subscription_id })
    const list = resellerListSchema.parse(await (await call('GET', `/v1/me/reseller/subscriptions?q=${subscription_id}`)).json())
    expect(list).toMatchObject({ total: 1, items: [{ id: subscription_id, link: held.link }] })
    expect((await anon('/v1/redeem', { code: 'ZZZZ-ZZZZ-ZZZZ-ZZZZ', password: 'x' })).status).toBe(409)
  })
})
