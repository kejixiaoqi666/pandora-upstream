import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { legacyPageSchema } from '../src/customer/screens/orders/legacy-data'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 用户端「迁移前的订单」：形状照 Go order handler/legacy.go 的 myLegacyOrdersResponse（不带用户字段），schema 取页面在用的那份
describe('mock api · customer legacy orders', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.customer)).access_token)
  })
  afterAll(() => close(server))

  const get = async (path: string) => {
    const res = await mockFetch(base, auth, 'GET', path)
    expect(res.status).toBe(200)
    return legacyPageSchema.parse(await res.json())
  }
  const scenario = async (name: string) => expect((await mockFetch(base, auth, 'POST', '/v1/__mock/customer-scenario', { name })).status).toBe(200)

  it('新的在前、按 limit / offset 分页，不带用户字段', async () => {
    const first = await get('/v1/legacy-orders?limit=2&offset=0')
    expect(first.total).toBe(3)
    expect(first.orders).toHaveLength(2)
    expect(first.orders[0]!.created_at > first.orders[1]!.created_at).toBe(true)
    expect(first.orders[0]).not.toHaveProperty('user_email')
    const rest = await get('/v1/legacy-orders?limit=2&offset=2')
    expect(rest.orders.map((o) => o.status)).toEqual(['cancelled'])
  })

  it('不认识的状态回 400（同 Go ErrUnknownStatus）；empty 场景没有旧订单', async () => {
    expect((await mockFetch(base, auth, 'GET', '/v1/legacy-orders?status=paid')).status).toBe(400)
    await scenario('empty')
    expect(await get('/v1/legacy-orders')).toEqual({ orders: [], total: 0 })
    await scenario('default')
  })
})
