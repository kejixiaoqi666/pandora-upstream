import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { GIFT_DEMO } from '../dev/mock/customer/reseller-gift'
import { giftBatchesSchema, giftCardsSchema, giftOpenedSchema, giftRevealedSchema } from '../src/customer/screens/reseller/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 礼品卡假后端与页面 schema 对得上，取卡密后不能退款、兑换后原卡密换密码不能取回（规则同 Go reseller_gift_pg_test.go）
describe('mock api · customer reseller gift cards', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  const call = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, key ? { ...auth, 'Idempotency-Key': key } : auth, method, path, body)
  const anon = (path: string, body: unknown) => mockFetch(base, {}, 'POST', path, body)

  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.customer)).access_token)
  })
  afterAll(async () => {
    await close(server)
  })

  it('开卡、取卡密、退款与兑换', async () => {
    const opened = await call('POST', '/v1/me/reseller/gift-cards/open', { plan_id: GIFT_DEMO.plan, price_id: GIFT_DEMO.price, count: 1 }, 'gift-open-1')
    expect(opened.status).toBe(201)
    giftOpenedSchema.parse(await opened.json())
    const list = giftCardsSchema.parse(await (await call('GET', '/v1/me/reseller/gift-cards?status=stock')).json())
    giftBatchesSchema.parse(await (await call('GET', '/v1/me/reseller/gift-card-batches')).json())
    const [a, b] = list.items
    const revealed = giftRevealedSchema.parse(await (await call('POST', '/v1/me/reseller/gift-cards/reveal', { ids: [a!.id] })).json())
    expect(revealed.cards[0]!.code).toMatch(/^PD-[0-9A-Z]{4}(-[0-9A-Z]{4}){3}$/)
    expect((await call('POST', '/v1/me/reseller/gift-cards/refund', { ids: [a!.id] }, 'gift-refund-a')).status).toBe(409)
    const refunded = await call('POST', '/v1/me/reseller/gift-cards/refund', { ids: [b!.id] }, 'gift-refund-b')
    expect(await refunded.json()).toEqual({ count: 1, total: b!.unit_price })

    const code = revealed.cards[0]!.code.toLowerCase()
    expect((await anon('/v1/redeem/preview', { code })).status).toBe(200)
    const first = await anon('/v1/redeem', { code, password: 'buyer-pass-1' })
    const held = (await first.json()) as { holder_id: string; link: string }
    expect(first.status).toBe(200)
    expect((await anon('/v1/redeem', { code, password: 'buyer-pass-1' })).status).toBe(200)
    expect((await anon('/v1/redeem', { code, password: 'other-pass-1' })).status).toBe(401)
    const rotated = (await (await anon('/v1/redeem/holder/rotate', { holder_id: held.holder_id, password: 'buyer-pass-1' })).json()) as { link: string }
    expect(rotated.link).not.toBe(held.link)
    expect((await anon('/v1/redeem', { code: 'ZZZZ-ZZZZ-ZZZZ-ZZZZ', password: 'x' })).status).toBe(409)
  })
})
