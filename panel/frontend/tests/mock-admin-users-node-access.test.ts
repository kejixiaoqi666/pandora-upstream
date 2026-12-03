import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { nodeAccessSchema } from '../src/admin/screens/users/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin users node access', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  const SEED_USER = '1a2b3c42-0000-4000-8000-000000000002'

  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const get = (path: string) => mockFetch(base, auth, 'GET', path)

  it('returns day summaries that parse with the real schema, newest day first, with gaps', async () => {
    const res = await get(`/v1/users/${SEED_USER}/node-access?from=2026-11-01&to=2026-11-05`)
    expect(res.status).toBe(200)
    const page = nodeAccessSchema.parse(await res.json())
    expect(page.from).toBe('2026-11-01')
    expect(page.to).toBe('2026-11-05')
    expect(page.total).toBe(page.items.length)
    expect(page.items[0]!.day).toBe('2026-11-05')
    expect(page.items.every((i) => i.fail <= i.conns)).toBe(true)
    expect(page.gaps.length).toBeGreaterThan(0)
  })

  it('filters by target substring and pages with limit/offset', async () => {
    const q = `from=2026-11-01&to=2026-11-05`
    const filtered = nodeAccessSchema.parse(await (await get(`/v1/users/${SEED_USER}/node-access?${q}&dst=dns`)).json())
    expect(filtered.items.every((i) => i.dst.includes('dns'))).toBe(true)
    const page2 = nodeAccessSchema.parse(await (await get(`/v1/users/${SEED_USER}/node-access?${q}&limit=3&offset=3`)).json())
    expect(page2.items).toHaveLength(3)
    expect(page2.total).toBe(20)
  })

  it('rejects bad dates and ranges over 31 days, and unknown users', async () => {
    expect((await get(`/v1/users/${SEED_USER}/node-access?from=nope`)).status).toBe(422)
    expect((await get(`/v1/users/${SEED_USER}/node-access?from=2026-09-01&to=2026-11-05`)).status).toBe(422)
    expect((await get(`/v1/users/1a2b3c42-0000-4000-8000-0000000000ff/node-access`)).status).toBe(404)
  })
})
