import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { globalRoutingSchema } from '../src/admin/screens/nodes/routing-schemas'
import { auditRulesResponse } from '../src/admin/screens/security/audit-rules'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · 分流规则审计', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const call = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, auth, method, path, body, key)

  it('安全中心：每个审计名的总数等于各订阅相加，命中多的在前；天数越界回 422', async () => {
    const d = auditRulesResponse.parse(await (await call('GET', '/v1/guard/audit-rules?days=7')).json())
    expect(d.days).toBe(7)
    expect(d.rules.length).toBe(2)
    for (const r of d.rules) expect(r.top.reduce((s, t) => s + t.hits, 0)).toBe(r.hits)
    expect(d.rules.map((r) => r.hits)).toEqual([...d.rules.map((r) => r.hits)].sort((a, b) => b - a))
    for (const days of ['0', '91', 'x']) expect((await call('GET', `/v1/guard/audit-rules?days=${days}`)).status).toBe(422)
  })

  it('用户详情：有命中的账号按天列出，与安全中心的数对得上', async () => {
    const rules = auditRulesResponse.parse(await (await call('GET', '/v1/guard/audit-rules?days=3')).json())
    const rule = rules.rules[0]!
    const top = rule.top[0]!
    const res = await call('GET', `/v1/users/${top.user_id}/audit-hits?days=3`)
    expect(res.status).toBe(200)
    const body = (await res.json()) as { days: number; items: { day: string; name: string; hits: number }[] }
    expect(body.items.filter((i) => i.name === rule.name).reduce((s, i) => s + i.hits, 0)).toBe(top.hits)
    expect((await call('GET', '/v1/users/00000000-0000-4000-8000-000000000000/audit-hits')).status).toBe(404)
  })

  it('分流规则：审计名去空白、不分大小写沿用先登记的写法，超长回 422', async () => {
    const g = globalRoutingSchema.parse(await (await call('GET', '/v1/nodes/routing')).json())
    expect(g.routes.find((r) => r.note === '禁止发信')?.audit).toBe('SMTP 外发')
    const put = (routes: unknown[], key: string) => call('PUT', '/v1/nodes/routing', { expected_revision: g.revision, outbounds: g.outbounds, routes }, key)
    const long = await put([{ priority: 10, matcher: { port: [25] }, outbound_tag: 'block', enabled: true, note: '', audit: '审'.repeat(33) }], 'a-1')
    expect(await long.json()).toMatchObject({ error: { fields: { routes: '第 1 条规则的审计名最多 32 个字符，不能含控制字符' } } })
    const ok = await put(
      [
        { priority: 10, matcher: { port: [25] }, outbound_tag: 'block', enabled: true, note: '', audit: '  Probe-A ' },
        { priority: 20, matcher: { port: [465] }, outbound_tag: 'block', enabled: true, note: '', audit: 'probe-a' },
      ],
      'a-2',
    )
    expect(ok.status).toBe(200)
    const saved = globalRoutingSchema.parse(await (await call('GET', '/v1/nodes/routing')).json())
    expect(saved.routes.map((r) => r.audit)).toEqual(['Probe-A', 'Probe-A'])
  })
})
