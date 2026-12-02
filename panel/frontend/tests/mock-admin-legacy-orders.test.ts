import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { legacyPageSchema } from '../src/admin/screens/billing/legacy'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 迁入的旧站订单（Go order handler/legacy.go）：页面 schema 能解析；用户详情「历史订单」页签按 user_id 读、分页；user_id 乱填 422
describe('mock api · admin legacy orders', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))
  const get = (path: string) => mockFetch(base, auth, 'GET', path)

  it('filters by user with paging; other users get none; bad user_id is 422', async () => {
    const all = legacyPageSchema.parse(await (await get('/v1/legacy-orders')).json())
    expect(all.total).toBeGreaterThan(1)
    const owner = all.orders[0]!.user_id

    const first = legacyPageSchema.parse(await (await get(`/v1/legacy-orders?user_id=${owner}&limit=2&offset=0`)).json())
    expect(first.total).toBe(all.total)
    expect(first.orders).toHaveLength(2)
    expect(first.orders.every((o) => o.user_id === owner)).toBe(true)
    const rest = legacyPageSchema.parse(await (await get(`/v1/legacy-orders?user_id=${owner}&limit=2&offset=2`)).json())
    expect(rest.orders.map((o) => o.id)).not.toContain(first.orders[0]!.id)

    const nobody = legacyPageSchema.parse(await (await get('/v1/legacy-orders?user_id=00000000-0000-4000-8000-0000000000ff')).json())
    expect(nobody).toEqual({ orders: [], total: 0 })

    const bad = await get('/v1/legacy-orders?user_id=x')
    expect(bad.status).toBe(422)
    expect(await bad.json()).toMatchObject({ error: { code: 'validation_failed', fields: { user_id: '格式不正确' } } })

    // 种子的属主在用户表里，详情页能打开
    expect((await get(`/v1/users/${owner}`)).status).toBe(200)
  })
})
