import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { chainGroupSchema, chainGroupsResponse, chainMemberSchema, memberRoutePatch } from '../src/admin/screens/nodes/chain'
import { groupRoutingSchema, routeGroupsResponse } from '../src/admin/screens/nodes/routing-schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin chain groups', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  let n = 0
  const call = (method: string, path: string, body?: unknown, idem = false) => mockFetch(base, auth, method, path, body, idem ? `chain-test-${++n}` : undefined)

  it('creates a group, numbers members monotonically and keeps the numbers after a removal', async () => {
    expect((await call('POST', '/v1/chain-groups', { name: 'g', entry_node_id: 'e1' })).status).toBe(400) // 没幂等键

    const created = await call('POST', '/v1/chain-groups', { name: '日本入口', entry_node_id: 'entry-1', link_protocol: 'ss2022' }, true)
    expect(created.status).toBe(201)
    const g = chainGroupSchema.parse(await created.json())
    expect(g.members).toEqual([])

    const dupEntry = await call('POST', '/v1/chain-groups', { name: '另一个', entry_node_id: 'entry-1' }, true)
    expect(dupEntry.status).toBe(409)

    const m1 = chainMemberSchema.parse(await (await call('POST', `/v1/chain-groups/${g.id}/members`, { landing_node_id: 'l1' }, true)).json())
    const m2 = chainMemberSchema.parse(await (await call('POST', `/v1/chain-groups/${g.id}/members`, { landing_node_id: 'l2' }, true)).json())
    expect([m1.code, m2.code]).toEqual([1, 2])
    expect(m1.link_port).toBeNull()

    expect((await call('POST', `/v1/chain-groups/${g.id}/members`, { landing_node_id: 'l1' }, true)).status).toBe(409)
    expect((await call('POST', `/v1/chain-groups/${g.id}/members`, { landing_node_id: 'entry-1' }, true)).status).toBe(422)

    // 删掉编号 2 再加，编号是 3，不回收
    expect((await call('DELETE', `/v1/chain-members/${m2.id}`, { row_version: m2.row_version })).status).toBe(200)
    const m3 = chainMemberSchema.parse(await (await call('POST', `/v1/chain-groups/${g.id}/members`, { landing_node_id: 'l3' }, true)).json())
    expect(m3.code).toBe(3)

    // 重排
    const order = await call('PUT', `/v1/chain-groups/${g.id}/order`, { member_ids: [m3.id, m1.id] })
    expect(chainGroupSchema.parse(await order.json()).members.map((m) => m.code)).toEqual([3, 1])
    expect((await call('PUT', `/v1/chain-groups/${g.id}/order`, { member_ids: [m3.id] })).status).toBe(422)

    // 改倍率与启停，旧 row_version 冲突
    const patched = await call('PATCH', `/v1/chain-members/${m1.id}`, { row_version: m1.row_version, traffic_rate_factor: 1.5, enabled: false })
    const p = chainMemberSchema.parse(await patched.json())
    expect([p.traffic_rate_factor, p.enabled, p.row_version]).toEqual([1.5, false, m1.row_version + 1])
    expect((await call('PATCH', `/v1/chain-members/${m1.id}`, { row_version: m1.row_version, enabled: true })).status).toBe(409)
    expect((await call('PATCH', `/v1/chain-members/${m1.id}`, { row_version: p.row_version, traffic_rate_factor: 0 })).status).toBe(422)

    // 列表形状
    const list = chainGroupsResponse.parse(await (await call('GET', '/v1/chain-groups')).json())
    expect(list.groups.find((x) => x.id === g.id)?.members).toHaveLength(2)

    // 删组
    expect((await call('DELETE', `/v1/chain-groups/${g.id}`, { row_version: g.row_version })).status).toBe(200)
    expect((await call('GET', `/v1/chain-groups/${g.id}`)).status).toBe(404)
  })

  it('adds an external landing without a landing node and only lets external members change it', async () => {
    const g = chainGroupSchema.parse(await (await call('POST', '/v1/chain-groups', { name: '外部测试', entry_node_id: 'entry-ext' }, true)).json())
    const ext = { type: 'socks5', settings: { server: 'a.example', server_port: 1080 } }
    expect((await call('POST', `/v1/chain-groups/${g.id}/members`, { external: ext }, true)).status).toBe(422) // 没名称
    expect((await call('POST', `/v1/chain-groups/${g.id}/members`, { external: { type: 'vless', settings: {} }, name: 'x' }, true)).status).toBe(422)
    const m = chainMemberSchema.parse(await (await call('POST', `/v1/chain-groups/${g.id}/members`, { external: ext, name: '外部甲' }, true)).json())
    expect([m.landing_node_id, m.link_port, m.external?.type]).toEqual([null, null, 'socks'])
    const inner = chainMemberSchema.parse(await (await call('POST', `/v1/chain-groups/${g.id}/members`, { landing_node_id: 'landing-ext' }, true)).json())
    expect(inner.external).toBeNull()
    expect((await call('PATCH', `/v1/chain-members/${inner.id}`, { row_version: inner.row_version, external: ext })).status).toBe(422)
    expect((await call('PATCH', `/v1/chain-members/${m.id}`, { row_version: m.row_version, name: null })).status).toBe(422)
    const moved = chainMemberSchema.parse(await (await call('PATCH', `/v1/chain-members/${m.id}`, { row_version: m.row_version, external: { type: 'http', settings: { server: 'b.example', server_port: 8080 } } })).json())
    expect([moved.external?.type, moved.external?.settings.server]).toEqual(['http', 'b.example'])
  })

  it('sets a server role and rejects unknown roles', async () => {
    expect((await call('PUT', '/v1/servers/s1/role', { role: 'entry' })).status).toBe(200)
    expect((await call('PUT', '/v1/servers/s1/role', { role: 'bogus' })).status).toBe(422)
  })

  it('lets each landing pick a route group and refuses to switch routing on without any', async () => {
    const g = chainGroupSchema.parse(await (await call('POST', '/v1/chain-groups', { name: '路由测试', entry_node_id: 'entry-rt' }, true)).json())
    expect([g.route_enabled, g.route_note]).toEqual([false, ''])
    const m = chainMemberSchema.parse(await (await call('POST', `/v1/chain-groups/${g.id}/members`, { landing_node_id: 'landing-rt' }, true)).json())
    expect(m.route_group_id).toBeNull()
    expect(await (await call('PATCH', `/v1/chain-groups/${g.id}`, { row_version: g.row_version, route_enabled: true })).json()).toMatchObject({ error: { fields: { route_enabled: '先给落地选路由组再打开' } } })
    expect((await call('PATCH', `/v1/chain-groups/${g.id}`, { row_version: g.row_version, route_group_id: null })).status).toBe(400)
    expect((await call('PATCH', `/v1/chain-members/${m.id}`, { row_version: m.row_version, route_group_id: 'missing' })).status).toBe(422)
    const rg = routeGroupsResponse.parse(await (await call('GET', '/v1/route-groups')).json()).groups[0]!
    const picked = chainMemberSchema.parse(await (await call('PATCH', `/v1/chain-members/${m.id}`, { row_version: m.row_version, route_group_id: rg.id })).json())
    expect(picked.route_group_id).toBe(rg.id)
    const on = chainGroupSchema.parse(await (await call('PATCH', `/v1/chain-groups/${g.id}`, { row_version: g.row_version, name: '路由测试2', route_enabled: true })).json())
    expect([on.name, on.route_enabled, on.members[0]!.route_group_id]).toEqual(['路由测试2', true, rg.id])
    const off = chainGroupSchema.parse(await (await call('PATCH', `/v1/chain-groups/${g.id}`, { row_version: on.row_version, route_enabled: false })).json())
    expect([off.route_enabled, off.members[0]!.route_group_id]).toEqual([false, rg.id])
  })

  it('lets a landing turn off single rules of its route group by key', async () => {
    const g = chainGroupSchema.parse(await (await call('POST', '/v1/chain-groups', { name: '勾选规则', entry_node_id: 'entry-rk' }, true)).json())
    const m = chainMemberSchema.parse(await (await call('POST', `/v1/chain-groups/${g.id}/members`, { landing_node_id: 'landing-rk' }, true)).json())
    expect(m.route_rules_off).toEqual([])
    const rgs = routeGroupsResponse.parse(await (await call('GET', '/v1/route-groups')).json()).groups
    const withRules = await Promise.all(rgs.map(async (r) => ({ r, routing: groupRoutingSchema.parse(await (await call('GET', `/v1/route-groups/${r.id}/routing`)).json()) })))
    const picked = withRules.find((x) => x.routing.routes.some((rt) => rt.enabled))!
    const key = picked.routing.routes.find((rt) => rt.enabled)!.key!
    expect(key).toMatch(/^[0-9a-f]{16}$/)
    // 没选路由组时不能关
    expect((await call('PATCH', `/v1/chain-members/${m.id}`, { row_version: m.row_version, route_rules_off: [key] })).status).toBe(422)
    const p1 = chainMemberSchema.parse(await (await call('PATCH', `/v1/chain-members/${m.id}`, { row_version: m.row_version, route_group_id: picked.r.id, route_rules_off: [key] })).json())
    expect([p1.route_group_id, p1.route_rules_off]).toEqual([picked.r.id, [key]])
    expect((await call('PATCH', `/v1/chain-members/${m.id}`, { row_version: p1.row_version, route_rules_off: ['0123456789abcdef'] })).status).toBe(422)
    // 换组清空
    const other = rgs.find((r) => r.id !== picked.r.id)!
    const p2 = chainMemberSchema.parse(await (await call('PATCH', `/v1/chain-members/${m.id}`, { row_version: p1.row_version, route_group_id: other.id })).json())
    expect(p2.route_rules_off).toEqual([])
  })

  it('builds the smallest member route patch', () => {
    const none: string[] = []
    expect(memberRoutePatch({ route_group_id: 'a', route_rules_off: none }, 'a')).toEqual({})
    expect(memberRoutePatch({ route_group_id: 'a', route_rules_off: ['k1'] }, '')).toEqual({ route_group_id: null })
    expect(memberRoutePatch({ route_group_id: null, route_rules_off: none }, 'b')).toEqual({ route_group_id: 'b' })
    // 关掉的规则：同组只比集合（顺序、重复不算变化）；换组时带上新组里关掉的
    expect(memberRoutePatch({ route_group_id: 'a', route_rules_off: ['k2', 'k1'] }, 'a', ['k1', 'k2', 'k1'])).toEqual({})
    expect(memberRoutePatch({ route_group_id: 'a', route_rules_off: ['k1'] }, 'a', [])).toEqual({ route_rules_off: [] })
    expect(memberRoutePatch({ route_group_id: 'a', route_rules_off: none }, 'b', ['k9'])).toEqual({ route_group_id: 'b', route_rules_off: ['k9'] })
  })
})
