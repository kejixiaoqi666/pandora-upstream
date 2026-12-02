import type { Server } from 'node:http'
import { randomUUID } from 'node:crypto'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { resellerMeSchema } from '../src/portal/reseller-entry'
import { listSchema, openedSchema, renewedSchema, destroyedSchema, rotatedSchema } from '../src/portal/screens/reseller/api'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · portal reseller center', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  const call = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, auth, method, path, body, key)
  const me = async () => resellerMeSchema.parse(await (await call('GET', '/v1/me/reseller')).json())
  const list = async (q = '') => listSchema.parse(await (await call('GET', `/v1/me/reseller/subscriptions${q}`)).json())

  beforeAll(async () => {
    ;({ server, base } = await serve('portal'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.portal)).access_token)
  })
  afterAll(() => close(server))

  it('不是分销商：总览可读、列表 403、申请一次后再申请 409', async () => {
    const m = await me()
    expect(m).toMatchObject({ enabled: true, status: '', application: null, balance: 0 })
    expect((await call('GET', '/v1/me/reseller/subscriptions')).status).toBe(403)
    expect((await call('POST', '/v1/me/reseller/apply', { contact: '' })).status).toBe(422)
    expect((await call('POST', '/v1/me/reseller/apply', { contact: 'Telegram @demo', channel: '', expected_volume: '' })).status).toBe(201)
    const again = await call('POST', '/v1/me/reseller/apply', { contact: 'x' })
    expect(again.status).toBe(409)
    expect((await me()).application?.status).toBe('pending')
  })

  it('成为分销商后：开一批扣余额、续费、换链接、销毁退款，整条路径与页面 schema 对得上', async () => {
    expect((await call('POST', '/v1/__mock/reseller', { status: 'active', balance: 100_000 })).status).toBe(204)
    const before = await me()
    expect(before.status).toBe('active')
    const seeded = await list()
    expect(seeded.total).toBeGreaterThan(0)

    // 没带幂等键 400
    const body = { plan_id: '6f1c2a10-0000-4000-8000-000000000001', price_id: '6f1c2a10-0000-4000-8000-000000000011', count: 2, labels: ['A1', 'A2'] }
    expect((await call('POST', '/v1/me/reseller/open', body)).status).toBe(400)
    const res = await call('POST', '/v1/me/reseller/open', body, randomUUID())
    expect(res.status).toBe(201)
    const opened = openedSchema.parse(await res.json())
    expect(opened).toMatchObject({ unit_price: 2320, total: 4640 })
    expect((await me()).balance).toBe(before.balance - 4640)

    const pendingRows = (await list('?state=pending')).items.filter((i) => opened.subscription_ids.includes(i.id))
    expect(pendingRows.map((i) => i.label).sort()).toEqual(['A1', 'A2'])
    expect(pendingRows.every((i) => i.period_end === null && i.link.startsWith('https://'))).toBe(true)

    // 按链接续：认不出的整批 422
    const bad = await call('POST', '/v1/me/reseller/renew', { subscription_ids: [], links: [pendingRows[0]!.link, 'https://r.example.test/0123456789ab/nope'] }, randomUUID())
    expect(bad.status).toBe(422)
    const renewed = renewedSchema.parse(await (await call('POST', '/v1/me/reseller/renew', { subscription_ids: [], links: [pendingRows[0]!.link] }, randomUUID())).json())
    expect(renewed).toEqual({ count: 1, total: 2320 })

    // 搜索框贴链接也能搜到那一份（同 Go）
    const byLink = await list(`?q=${encodeURIComponent(pendingRows[1]!.link)}`)
    expect(byLink.items.map((i) => i.id)).toEqual([pendingRows[1]!.id])

    const rotated = rotatedSchema.parse(await (await call('POST', `/v1/me/reseller/subscriptions/${pendingRows[1]!.id}/rotate`, undefined, randomUUID())).json())
    expect(rotated.link).not.toBe(pendingRows[1]!.link)
    expect((await list(`?q=${encodeURIComponent(pendingRows[1]!.link)}`)).total).toBe(0)

    // 待激活的销毁：全额退回（开通 + 待激活期间的续费）
    const destroyed = destroyedSchema.parse(await (await call('POST', `/v1/me/reseller/subscriptions/${pendingRows[0]!.id}/destroy`, undefined, randomUUID())).json())
    expect(destroyed.refund).toBe(4640)
    const twice = await call('POST', `/v1/me/reseller/subscriptions/${pendingRows[0]!.id}/destroy`, undefined, randomUUID())
    expect(twice.status).toBe(409)
  })

  it('暂停后只能看，不能开', async () => {
    await call('POST', '/v1/__mock/reseller', { status: 'suspended' })
    expect((await call('GET', '/v1/me/reseller/subscriptions')).status).toBe(200)
    const res = await call('POST', '/v1/me/reseller/open', { plan_id: 'x', price_id: 'y', count: 1, labels: [] }, randomUUID())
    expect(res.status).toBe(403)
    expect(await res.json()).toMatchObject({ error: { message: '你的分销资格已暂停，请联系客服' } })
  })
})
