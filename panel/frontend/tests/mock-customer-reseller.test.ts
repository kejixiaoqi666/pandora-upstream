import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · customer reseller destroy-preview', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>

  const call = (path: string) => mockFetch(base, auth, 'GET', path)

  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    const login = await loginAs(base, MOCK_ACCOUNTS.customer)
    auth = bearer(login.access_token)
  })

  afterAll(async () => {
    await close(server)
  })

  it('7 天全退的规则带窗口剩余秒数，按用量折算的为 null', async () => {
    const flat = await call('/v1/me/reseller/subscriptions/0193a000-0000-7000-8000-00000000d001/destroy-preview')
    expect(flat.status).toBe(200)
    expect(await flat.json()).toEqual({ rule: 'flat_window', refund: 2400, activation_pending: false, window_remaining_seconds: 4 * 86400 })
    const expired = await call('/v1/me/reseller/subscriptions/0193a000-0000-7000-8000-00000000d002/destroy-preview')
    expect(await expired.json()).toMatchObject({ rule: 'flat_window', refund: 0, window_remaining_seconds: 0 })
    const prorated = await call('/v1/me/reseller/subscriptions/0193a000-0000-7000-8000-00000000d003/destroy-preview')
    expect(await prorated.json()).toMatchObject({ rule: 'prorated', window_remaining_seconds: null })
  })

  it('不是自己的分销订阅回 404', async () => {
    const res = await call('/v1/me/reseller/subscriptions/0193a000-0000-7000-8000-0000000000ff/destroy-preview')
    expect(res.status).toBe(404)
    expect(((await res.json()) as { error: { code: string } }).error.code).toBe('not_found')
  })

  it('不带登录头回 401', async () => {
    const res = await mockFetch(base, {}, 'GET', '/v1/me/reseller/subscriptions/0193a000-0000-7000-8000-00000000d001/destroy-preview')
    expect(res.status).toBe(401)
  })
})

describe('mock api · customer reseller center', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>

  const call = (method: string, path: string, body?: unknown, key?: string) =>
    mockFetch(base, key ? { ...auth, 'Idempotency-Key': key } : auth, method, path, body)

  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    const login = await loginAs(base, MOCK_ACCOUNTS.customer)
    auth = bearer(login.access_token)
  })

  afterAll(async () => {
    await close(server)
  })

  it('开一份按折扣从余额扣，列表多一份待激活；销毁待激活的原数退回', async () => {
    const me0 = (await (await call('GET', '/v1/me/reseller')).json()) as { balance: number; discount_bp: number; counts: { pending: number } }
    // 标准版月付 ¥29.00，8 折 → ¥23.20 一份
    const open = await call('POST', '/v1/me/reseller/open', { plan_id: '6f1c2a10-0000-4000-8000-000000000001', price_id: '6f1c2a10-0000-4000-8000-000000000011', count: 1, labels: ['X1'] }, 'k-open-1')
    expect(open.status).toBe(201)
    const opened = (await open.json()) as { subscription_ids: string[]; unit_price: number; total: number }
    expect(opened).toMatchObject({ unit_price: 2320, total: 2320 })
    const me1 = (await (await call('GET', '/v1/me/reseller')).json()) as { balance: number; counts: { pending: number } }
    expect(me1.balance).toBe(me0.balance - 2320)
    expect(me1.counts.pending).toBe(me0.counts.pending + 1)

    const id = opened.subscription_ids[0]!
    const preview = (await (await call('GET', `/v1/me/reseller/subscriptions/${id}/destroy-preview`)).json()) as { refund: number; activation_pending: boolean }
    expect(preview).toMatchObject({ refund: 2320, activation_pending: true })
    const destroyed = await call('POST', `/v1/me/reseller/subscriptions/${id}/destroy`, undefined, 'k-destroy-1')
    expect(await destroyed.json()).toEqual({ refund: 2320 })
    const me2 = (await (await call('GET', '/v1/me/reseller')).json()) as { balance: number }
    expect(me2.balance).toBe(me1.balance + 2320)
    // 同键重放只拿录下的响应，不再退一次
    await call('POST', `/v1/me/reseller/subscriptions/${id}/destroy`, undefined, 'k-destroy-1')
    expect(((await (await call('GET', '/v1/me/reseller')).json()) as { balance: number }).balance).toBe(me2.balance)
  })

  it('按链接续费有认不出的整批 422、不扣钱；一次性套餐不能续', async () => {
    const before = ((await (await call('GET', '/v1/me/reseller')).json()) as { balance: number }).balance
    const res = await call('POST', '/v1/me/reseller/renew', { subscription_ids: [], links: ['https://x.example.test/s/nope12345678'], price_id: null }, 'k-renew-1')
    expect(res.status).toBe(422)
    expect(((await res.json()) as { error: { fields: { links: string } } }).error.fields.links).toContain('…12345678')
    const once = await call('POST', '/v1/me/reseller/renew', { subscription_ids: ['0193a000-0000-7000-8000-00000000d001'], links: [], price_id: null }, 'k-renew-2')
    expect(once.status).toBe(409)
    expect(((await (await call('GET', '/v1/me/reseller')).json()) as { balance: number }).balance).toBe(before)
  })

  it('改客户账号密码按登录口令规则校验（与后端 validatePassword 同一套），空的重新随机', async () => {
    const path = '/v1/me/reseller/subscriptions/0193a000-0000-7000-8000-00000000d001/password'
    const letters = await call('POST', path, { password: 'abcdefgh' })
    expect(letters.status).toBe(422)
    expect(((await letters.json()) as { error: { fields: { password: string } } }).error.fields.password).toBe('密码必须同时包含字母和数字')
    // 上限是 256 字节，不是 128 个字符
    const long = 'a1'.repeat(100)
    const ok = await call('POST', path, { password: long })
    expect(ok.status).toBe(200)
    expect(await ok.json()).toEqual({ password: long })
    const random = (await (await call('POST', path, { password: '' })).json()) as { password: string }
    expect(random.password).not.toBe(long)
    expect(random.password.length).toBeGreaterThanOrEqual(8)
  })

  it('总开关关了：总览 enabled 为假，开订阅 403「分销暂未开放」', async () => {
    await call('POST', '/v1/__mock/reseller', { enabled: false })
    expect(((await (await call('GET', '/v1/me/reseller')).json()) as { enabled: boolean }).enabled).toBe(false)
    const res = await call('POST', '/v1/me/reseller/open', { plan_id: '6f1c2a10-0000-4000-8000-000000000001', price_id: '6f1c2a10-0000-4000-8000-000000000011', count: 1, labels: [] }, 'k-open-2')
    expect(res.status).toBe(403)
    expect(((await res.json()) as { error: { message: string } }).error.message).toBe('分销暂未开放')
    await call('POST', '/v1/__mock/reseller', { enabled: true })
  })
})
