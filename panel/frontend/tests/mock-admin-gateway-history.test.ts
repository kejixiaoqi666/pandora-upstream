import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { gatewayHistoryResponse } from '../src/admin/screens/security/gateway-history'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · isolated gateway history', () => {
  let server: Server, base: string, auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))
  it('lists and filters the exact Go shape', async () => {
    const call = (query: string) => mockFetch(base, auth, 'GET', `/v1/guard/gateway-history${query}`)
    const all = gatewayHistoryResponse.parse(await (await call('')).json())
    expect(all.total).toBe(12)
    expect(all.summary).toEqual({ total: 12, recorded: 8, loopback: 2, private: 1, unknown: 1, linked: 8, anonymous: 4, accounts: 2 })
    expect(all.rows.filter((r) => r.request_id === null)).toHaveLength(9)
    const single = gatewayHistoryResponse.parse(await (await call('?kind=case')).json())
    expect(single.total).toBe(1)
    expect(single.rows[0]!.kind).toBe('case')
    const local = gatewayHistoryResponse.parse(await (await call('?ip=127.0.0.1')).json())
    expect(local.rows[0]!.source_quality).toBe('loopback')
    expect((await call('?kind=invalid')).status).toBe(422)
    expect((await call('?user_id=wrong')).status).toBe(422)
    expect((await call('?limit=no')).status).toBe(422)
    for (const reason of ['loopback', 'private', 'unknown', 'identity_unknown']) {
      const result = gatewayHistoryResponse.parse(await (await call(`?anonymous=${reason}`)).json())
      expect(result.total).toBe(1)
      expect(result.rows[0]!.user_id).toBeNull()
      expect(result.summary).toEqual(all.summary)
    }
    expect(await (await call('?anonymous=all')).json()).toMatchObject({ total: 4 })
    expect(await (await call(`?anonymous=all&user_id=${all.rows.find((r) => r.user_id !== null)!.user_id}`)).json()).toMatchObject({ total: 0, summary: all.summary })
    expect(await (await call('?offset=99&limit=1')).json()).toMatchObject({ rows: [], summary: all.summary })
    expect((await call('?anonymous=bogus')).status).toBe(422)
  })
})
