import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { auditRulesResponse } from '../src/admin/screens/security/audit-rules'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · 分流规则审计（pdnd 批 1e）', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const call = (path: string) => mockFetch(base, auth, 'GET', path)

  it('安全中心：每个审计名的总数等于各账号相加，命中多的在前；天数越界回 422', async () => {
    const d = auditRulesResponse.parse(await (await call('/v1/guard/audit-rules?days=7')).json())
    expect(d.days).toBe(7)
    expect(d.rules.length).toBeGreaterThan(0)
    for (const r of d.rules) expect(r.top.reduce((s, t) => s + t.hits, 0)).toBe(r.hits)
    expect(d.rules.map((r) => r.hits)).toEqual([...d.rules.map((r) => r.hits)].sort((a, b) => b - a))
    expect((await call('/v1/guard/audit-rules?days=91')).status).toBe(422)
    expect((await call('/v1/guard/audit-rules?days=0')).status).toBe(422)
  })

  it('用户详情：有命中的账号按天列出，与安全中心的数对得上', async () => {
    const rules = auditRulesResponse.parse(await (await call('/v1/guard/audit-rules?days=3')).json())
    const top = rules.rules[0]!.top[0]!
    const res = await call(`/v1/users/${top.user_id}/audit-hits?days=3`)
    expect(res.status).toBe(200)
    const body = (await res.json()) as { days: number; items: { day: string; name: string; hits: number }[] }
    const sum = body.items.filter((i) => i.name === rules.rules[0]!.name).reduce((s, i) => s + i.hits, 0)
    expect(sum).toBe(top.hits)
    expect((await call('/v1/users/00000000-0000-4000-8000-000000000000/audit-hits')).status).toBe(404)
  })
})
