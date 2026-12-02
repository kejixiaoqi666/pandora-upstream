import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { eventsResponse, topHitsResponse } from '../src/admin/screens/guard/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · guard top hits for the security home', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const call = (path: string) => mockFetch(base, auth, 'GET', path)

  it('ranks IPs and accounts the way Go does and validates the window', async () => {
    const top = topHitsResponse.parse(await (await call('/v1/guard/top?hours=720')).json())
    expect(top.hours).toBe(720)
    expect(top.ips.length).toBeGreaterThan(0)
    expect(top.ips.every((r, i) => i === 0 || top.ips[i - 1]!.hits >= r.hits)).toBe(true)
    expect(top.accounts.length).toBeGreaterThan(0)
    expect(top.accounts.every((a) => a.email !== '' && a.tokens >= 1)).toBe(true)
    // 账号命中合计 + 认不出的 = 带令牌的命中事件（观察不算）
    const ev = eventsResponse.parse(await (await call('/v1/guard/events?limit=200')).json()).events.filter((e) => e.verdict !== 'observe' && e.token_hash)
    expect(top.accounts.reduce((s, a) => s + a.hits, 0) + top.unknown_token_hits).toBe(ev.length)

    const bad = (await (await call('/v1/guard/top?hours=0')).json()) as { error: { fields: Record<string, string> } }
    expect(bad.error.fields.hours).toBe('填 1 到 720')
  })
})
