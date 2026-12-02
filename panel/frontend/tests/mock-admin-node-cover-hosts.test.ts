import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin node cover hosts', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const call = (method: string, path: string, body?: unknown) => mockFetch(base, auth, method, path, body)
  const json = async (res: Response) => (await res.json()) as Record<string, unknown>
  const list = async () => (await (await call('GET', '/v1/node-cover-hosts')).json()) as Array<Record<string, string>>

  it('reads the seeded rows sorted by address', async () => {
    const rows = await list()
    expect(rows.map((r) => [r.address, r.cover_host])).toEqual([
      ['192.0.2.10', 'cdn.example.com'],
      ['198.51.100.20', 'edge.example.net'],
    ])
    expect(Object.keys(rows[0]!).sort()).toEqual(['address', 'cover_host', 'created_at', 'updated_at'])
  })

  it('creates, rewrites and deletes a row', async () => {
    const created = await call('PUT', '/v1/node-cover-hosts/203.0.113.30', { cover_host: ' CDN2.Example.org ' })
    expect(created.status).toBe(200)
    expect(await json(created)).toMatchObject({ address: '203.0.113.30', cover_host: 'cdn2.example.org' })

    // 同一地址再设：改写，不新增
    const rewritten = await call('PUT', '/v1/node-cover-hosts/203.0.113.30', { cover_host: 'cdn3.example.org' })
    expect(await json(rewritten)).toMatchObject({ address: '203.0.113.30', cover_host: 'cdn3.example.org' })
    expect((await list()).filter((r) => r.address === '203.0.113.30')).toHaveLength(1)

    const del = await call('DELETE', '/v1/node-cover-hosts/203.0.113.30')
    expect(del.status).toBe(200)
    expect(await json(del)).toEqual({ deleted: true })
    expect((await list()).some((r) => r.address === '203.0.113.30')).toBe(false)

    // 删第二次：404
    const again = await call('DELETE', '/v1/node-cover-hosts/203.0.113.30')
    expect(again.status).toBe(404)
    expect(await json(again)).toMatchObject({ error: { code: 'not_found' } })
  })

  it('validates address and domain with the Go messages', async () => {
    for (const addr of ['not-an-ip', 'fe80::1%eth0', '203.0.113.256', '01.2.3.4']) {
      const res = await call('PUT', `/v1/node-cover-hosts/${encodeURIComponent(addr)}`, { cover_host: 'ok.example.org' })
      expect(res.status).toBe(422)
      expect(await json(res)).toMatchObject({ error: { code: 'validation_failed', fields: { address: '入口地址要写 IPv4、IPv6 地址或域名' } } })
    }
    for (const host of ['', 'nodots', 'a..b.com', '-a.example.org', 'under_score.example.org', 'a b.example.org']) {
      const res = await call('PUT', '/v1/node-cover-hosts/203.0.113.31', { cover_host: host })
      expect(res.status).toBe(422)
      expect(await json(res)).toMatchObject({ error: { code: 'validation_failed', fields: { cover_host: '伪装域名要写成 a.example.com 这样的域名' } } })
    }
    expect((await list()).some((r) => r.address === '203.0.113.31')).toBe(false)
    const bad = await call('DELETE', '/v1/node-cover-hosts/nope')
    expect(bad.status).toBe(422)
  })

  it('refuses a cover domain that already belongs to another address, keeping state', async () => {
    const before = await list()
    const res = await call('PUT', '/v1/node-cover-hosts/203.0.113.32', { cover_host: 'cdn.example.com' })
    expect(res.status).toBe(409)
    expect(await json(res)).toMatchObject({ error: { code: 'conflict', message: '这个伪装域名已用于同类（IPv4 或 IPv6）的别的地址' } })
    expect(await list()).toEqual(before)
    // 同一个地址改写成自己现有的域名不算冲突
    expect((await call('PUT', '/v1/node-cover-hosts/192.0.2.10', { cover_host: 'cdn.example.com' })).status).toBe(200)
  })

  it('rejects unknown body fields', async () => {
    const res = await call('PUT', '/v1/node-cover-hosts/203.0.113.33', { cover_host: 'ok.example.org', extra: 1 })
    expect(res.status).toBe(400)
    expect(await json(res)).toMatchObject({ error: { code: 'bad_request' } })
  })

})
