import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { nodeTrafficSchema, siteTrafficSchema, userTrafficSchema } from '../src/admin/traffic/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · 流量统计', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const get = (path: string) => mockFetch(base, auth, 'GET', `/v1/dashboard/traffic/${path}`)
  const nodes = async (query: string) => nodeTrafficSchema.parse(await (await get(`nodes?${query}`)).json())

  it('各时间段的形状与单位同 Go，走势、节点、合计三处加起来一致', async () => {
    const units = { today: 'hour', '7d': 'day', month: undefined, last_month: 'day', all: 'month' }
    for (const [period, unit] of Object.entries(units)) {
      const t = await nodes(`period=${period}`)
      if (unit) expect(t.unit, period).toBe(unit)
      const sum = (rows: Array<{ total_bytes: string }>) => String(rows.reduce((n, r) => n + BigInt(r.total_bytes), 0n))
      expect(sum(t.points), period).toBe(t.total_bytes)
      expect(sum(t.items), period).toBe(t.total_bytes)
    }
  })

  it('单个节点只有它自己；已删除的节点还在累计里', async () => {
    const all = await nodes('period=all')
    expect(all.items.some((n) => n.deleted)).toBe(true)
    // 用已经过完的上月比，免得两次请求之间时钟在走
    const last = await nodes('period=last_month')
    const one = await nodes(`period=last_month&node_id=${last.items[0]!.node_id}`)
    expect(one.items).toEqual([last.items[0]])
  })

  it('网站排行：访问留证关着时是空的，打开后有数据', async () => {
    const sites = async () => siteTrafficSchema.parse(await (await get('sites?period=7d')).json())
    expect(await sites()).toMatchObject({ enabled: false, since: null, users: 0, items: [] })
    await mockFetch(base, auth, 'POST', '/v1/switches/security.access_evidence', { enabled: true, reason: '' })
    const on = await sites()
    expect(on.enabled).toBe(true)
    expect(on.items[0]!.users).toBeLessThanOrEqual(on.users)
  })

  it('用户排行按同一套时间段；自定义日期不对回 422 并标出是哪一头', async () => {
    expect(userTrafficSchema.parse(await (await get('users?period=last_month')).json()).items.length).toBeGreaterThan(0)
    const bad = await get('nodes?period=custom&from=2026-02-02&to=2026-02-01')
    expect(bad.status).toBe(422)
    expect(await bad.json()).toMatchObject({ error: { fields: { to: '不能早于开始日期' } } })
  })
})
