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
