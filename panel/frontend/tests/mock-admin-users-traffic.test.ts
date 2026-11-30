import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { subscriptionTrafficSchema, userDetailSchema } from '../src/admin/screens/users/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin subscription traffic history', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  const SEED_USER = '1a2b3c42-0000-4000-8000-000000000002'

  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const get = (path: string) => mockFetch(base, auth, 'GET', path)

  it('returns continuous 31-day and 72-hour series that parse with the real schema', async () => {
    const detail = userDetailSchema.parse(await (await get(`/v1/users/${SEED_USER}`)).json())
    const subId = detail.subscriptions[0]!.id
    const res = await get(`/v1/subscriptions/${subId}/traffic`)
    expect(res.status).toBe(200)
    const t = subscriptionTrafficSchema.parse(await res.json())
    expect(t.daily).toHaveLength(31)
    expect(t.hourly).toHaveLength(72)
    const hourGaps = t.hourly.slice(1).map((h, i) => Date.parse(h.at) - Date.parse(t.hourly[i]!.at))
    expect(new Set(hourGaps)).toEqual(new Set([3_600_000]))
    expect(t.daily.some((d) => d.billed > 0)).toBe(true)
  })

  it('404s for an unknown subscription', async () => {
    expect((await get('/v1/subscriptions/1a2b3c42-0000-4000-8000-0000000000ff/traffic')).status).toBe(404)
    expect((await get('/v1/subscriptions/not-a-uuid/traffic')).status).toBe(404)
  })
})
