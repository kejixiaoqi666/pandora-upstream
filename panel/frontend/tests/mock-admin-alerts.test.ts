import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { ackAllResponse, alertSchema, alertsResponse } from '../src/admin/screens/security/alerts'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin alerts', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const call = (method: string, path: string) => mockFetch(base, auth, method, path)
  const list = async (q = '') => alertsResponse.parse(await (await call('GET', `/v1/alerts${q}`)).json())

  it('lists open alerts by default, all with state=all; shape matches the zod schema', async () => {
    const open = await list()
    expect(open.alerts.length).toBe(4)
    expect(open.alerts.every((a) => a.acked_at === null)).toBe(true)
    expect(open.total).toBe(4)
    expect(open.open).toBe(4)
    const all = await list('?state=all')
    expect(all.total).toBe(6)
    expect(all.open).toBe(4)
    // 最近触发的在前
    const times = all.alerts.map((a) => a.last_at)
    expect([...times].sort().reverse()).toEqual(times)
  })

  it('validates state and paging like Go', async () => {
    expect((await call('GET', '/v1/alerts?state=x')).status).toBe(422)
    expect((await call('GET', '/v1/alerts?limit=0')).status).toBe(422)
    expect((await call('GET', '/v1/alerts?offset=-1')).status).toBe(422)
    expect((await list('?limit=1&offset=1')).alerts).toHaveLength(1)
  })

  it('acks one, then all; unknown id is 404', async () => {
    const first = (await list()).alerts[0]!
    const res = await call('POST', `/v1/alerts/${first.id}/ack`)
    expect(res.status).toBe(200)
    expect(alertSchema.parse(await res.json()).acked_at).not.toBeNull()
    expect((await list()).open).toBe(3)
    expect((await call('POST', '/v1/alerts/00000000-0000-4000-8000-000000000000/ack')).status).toBe(404)
    const all = ackAllResponse.parse(await (await call('POST', '/v1/alerts/ack-all')).json())
    expect(all.acked).toBe(3)
    expect(ackAllResponse.parse(await (await call('POST', '/v1/alerts/ack-all')).json()).acked).toBe(0)
    expect((await list()).open).toBe(0)
  })
})
