import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { dohKeyCreatedSchema, dohKeyListSchema, dohKeySchema } from '../src/admin/screens/subscription/doh-key-model'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin site-level DoH keys', () => {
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
  const list = async () => dohKeyListSchema.parse(await (await call('GET', '/v1/doh-keys')).json())

  it('lists the seeded keys in the shape the page schema expects', async () => {
    const out = await list()
    expect(out.limit).toEqual({ default: 20000, max: 1000000 })
    expect(out.items.map((k) => [k.label, k.active])).toEqual([
      ['示例云', true],
      ['旧测试', false],
    ])
    // 已吊销的有 revoked_at，使用中的没有（Go 的指针字段恒在，值为 null）
    expect(out.items[0]!.revoked_at).toBeNull()
    expect(out.items[1]!.revoked_at).not.toBeNull()
  })

  it('creates a key and returns the plaintext once', async () => {
    const res = await call('POST', '/v1/doh-keys', { label: ' 合作站 ', note: '借出去', limit_per_hour: 0 })
    expect(res.status).toBe(201)
    const created = dohKeyCreatedSchema.parse(await res.json())
    expect(created.token).toMatch(/^pdk-[A-Za-z0-9_-]{43}$/)
    expect(created.key).toMatchObject({ label: '合作站', note: '借出去', limit_per_hour: 20000, active: true, hint: created.token.slice(-4) })
    expect(created.url).toContain(created.token)
    expect(created.backups).toHaveLength(1)
    // 列表里没有明文，只有末 4 位提示
    const row = (await list()).items.find((k) => k.id === created.key.id)
    expect(JSON.stringify(row)).not.toContain(created.token)
  })

  it('rejects duplicate labels with 409 and bad input with the Go messages', async () => {
    const dup = await call('POST', '/v1/doh-keys', { label: '示例云' })
    expect(dup.status).toBe(409)
    expect(await json(dup)).toMatchObject({ error: { code: 'conflict', message: '已有同名密钥' } })

    const noLabel = await call('POST', '/v1/doh-keys', { label: '  ' })
    expect(noLabel.status).toBe(422)
    expect(await json(noLabel)).toMatchObject({ error: { fields: { label: '名称必填，最多 40 个字' } } })

    const longNote = await call('POST', '/v1/doh-keys', { label: '长备注', note: '长'.repeat(201) })
    expect(await json(longNote)).toMatchObject({ error: { fields: { note: '备注最多 200 个字' } } })

    for (const bad of [-1, 1000001]) {
      const res = await call('POST', '/v1/doh-keys', { label: `限额${bad}`, limit_per_hour: bad })
      expect(res.status).toBe(422)
      expect(await json(res)).toMatchObject({ error: { fields: { limit_per_hour: '每小时上限必须是 1–1000000 的整数' } } })
    }
  })

  it('rejects unknown fields and wrong types like Go DisallowUnknownFields', async () => {
    expect((await call('POST', '/v1/doh-keys', { label: 'x', extra: 1 })).status).toBe(400)
    expect((await call('POST', '/v1/doh-keys', { label: 'x', limit_per_hour: 1.5 })).status).toBe(400)
    expect((await call('POST', '/v1/doh-keys', { label: 5 })).status).toBe(400)
  })

  it('updates limit and note, refuses a revoked key, 404 on unknown id', async () => {
    const created = dohKeyCreatedSchema.parse(await (await call('POST', '/v1/doh-keys', { label: '改限额' })).json())
    const upd = await call('PATCH', `/v1/doh-keys/${created.key.id}`, { note: '新备注', limit_per_hour: 500 })
    expect(upd.status).toBe(200)
    expect(dohKeySchema.parse(await upd.json())).toMatchObject({ note: '新备注', limit_per_hour: 500 })

    const over = await call('PATCH', `/v1/doh-keys/${created.key.id}`, { note: '', limit_per_hour: 2000000 })
    expect(over.status).toBe(422)

    const revokedSeed = (await list()).items.find((k) => !k.active)!
    const onRevoked = await call('PATCH', `/v1/doh-keys/${revokedSeed.id}`, { note: '', limit_per_hour: 100 })
    expect(onRevoked.status).toBe(409)
    expect(await json(onRevoked)).toMatchObject({ error: { message: '密钥已吊销，不能修改' } })

    const missing = await call('PATCH', '/v1/doh-keys/00000000-0000-4000-8000-00000000ffff', { note: '', limit_per_hour: 100 })
    expect(missing.status).toBe(404)
    expect(await json(missing)).toMatchObject({ error: { message: '密钥不存在' } })
  })

  it('revokes with 204, repeats quietly, and 404s on unknown id', async () => {
    const created = dohKeyCreatedSchema.parse(await (await call('POST', '/v1/doh-keys', { label: '待吊销' })).json())
    const first = await call('POST', `/v1/doh-keys/${created.key.id}/revoke`, { reason: '测试' })
    expect(first.status).toBe(204)
    const row = (await list()).items.find((k) => k.id === created.key.id)!
    expect(row.active).toBe(false)
    expect(row.revoked_at).not.toBeNull()
    // 没有请求体的重复吊销也是 204
    expect((await call('POST', `/v1/doh-keys/${created.key.id}/revoke`)).status).toBe(204)
    expect((await call('POST', '/v1/doh-keys/00000000-0000-4000-8000-00000000ffff/revoke')).status).toBe(404)
  })
})
