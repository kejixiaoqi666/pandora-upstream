import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { chainGroupSchema, chainGroupsResponse, chainMemberSchema } from '../src/admin/screens/nodes/chain'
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

  it('sets a server role and rejects unknown roles', async () => {
    expect((await call('PUT', '/v1/servers/s1/role', { role: 'entry' })).status).toBe(200)
    expect((await call('PUT', '/v1/servers/s1/role', { role: 'bogus' })).status).toBe(422)
  })
})
