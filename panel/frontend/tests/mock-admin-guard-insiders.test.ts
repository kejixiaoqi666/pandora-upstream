import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { addRulesResponse, insidersResponse } from '../src/admin/screens/guard/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin 内鬼名单（只增不删，不参与判定）', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>

  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const get = async (path: string) => insidersResponse.parse(await (await mockFetch(base, auth, 'GET', path)).json())
  // 与 Go 一样挂了幂等键（scope guard_insider_add）：每次意图一把键
  const post = (body: Record<string, unknown>, key: string) => mockFetch(base, auth, 'POST', '/v1/guard/insiders', body, key)

  it('lists seeds with per-kind counts and filters by kind and query', async () => {
    const all = await get('/v1/guard/insiders')
    expect(all.total).toBe(all.emails + all.ips)
    const emails = await get('/v1/guard/insiders?kind=email')
    expect(emails.insiders.every((r) => r.kind === 'email')).toBe(true)
    expect(emails.total).toBe(all.emails)
    const q = await get('/v1/guard/insiders?q=leaker.one')
    expect(q.insiders).toHaveLength(1)
  })

  it('adds once, reports existing and invalid, lowercases emails', async () => {
    const body = { reason: '', entries: [{ kind: 'email', value: 'New.Leaker@Example.com', label: '内鬼账号' }, { kind: 'ip', value: '198.51.100.9', label: '内鬼IP' }, { kind: 'ip', value: '198.51.100.0/24', label: '' }, { kind: 'email', value: 'not-an-email', label: '' }] }
    expect((await mockFetch(base, auth, 'POST', '/v1/guard/insiders', body)).status).toBe(400)
    const first = addRulesResponse.parse(await (await post(body, 'ins-1')).json())
    expect(first).toEqual({ added: 2, existing: 0, invalid: ['198.51.100.0/24', 'not-an-email'] })
    // 同键同请求（双击、断网重试）回放第一次的结果，不再算一遍
    expect(addRulesResponse.parse(await (await post(body, 'ins-1')).json())).toEqual(first)
    const again = addRulesResponse.parse(await (await post(body, 'ins-2')).json())
    expect(again.added).toBe(0)
    expect(again.existing).toBe(2)
    expect((await get('/v1/guard/insiders?q=new.leaker')).insiders[0]!.value).toBe('new.leaker@example.com')
  })

  it('has no delete or update route; empty batch is refused', async () => {
    expect((await mockFetch(base, auth, 'DELETE', '/v1/guard/insiders/x')).status).toBe(404)
    expect((await post({ reason: '', entries: [] }, 'ins-3')).status).toBe(422)
  })
})
