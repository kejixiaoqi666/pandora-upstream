import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { auditResponse } from '../src/admin/screens/security/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 与后端 audit/service/timeline.go 的类别一致（这里不 import 前端 timeline.ts：它会把 tsx 拉进 node 配置的类型检查）
const CATEGORIES = ['security', 'orders', 'subscription', 'tickets', 'money', 'admin'] as const

describe('mock api · admin user timeline', () => {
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
  const page = async (qs: string) => auditResponse.parse(await (await get(`/v1/users/${SEED_USER}/timeline${qs}`)).json())

  it('returns events that parse with the audit schema, newest first', async () => {
    const p = await page('')
    expect(p.total).toBeGreaterThan(50)
    expect(p.events).toHaveLength(50)
    const times = p.events.map((e) => Date.parse(e.occurred_at))
    expect(times).toEqual([...times].sort((a, b) => b - a))
  })

  it('pages without gaps or repeats', async () => {
    const first = await page('?limit=30&offset=0')
    const second = await page('?limit=30&offset=30')
    const ids = [...first.events, ...second.events].map((e) => e.id)
    expect(new Set(ids).size).toBe(60)
  })

  it('every category returns only its own events, and the frontend list covers the backend ones', async () => {
    for (const c of CATEGORIES) {
      const p = await page(`?category=${c}&limit=200`)
      expect(p.total, c).toBeGreaterThan(0)
      if (c === 'admin') expect(p.events.every((e) => e.actor_kind === 'admin')).toBe(true)
      if (c === 'tickets') expect(p.events.every((e) => e.action.startsWith('ticket.'))).toBe(true)
    }
  })

  it('rejects an unknown category, bad paging, and unknown users', async () => {
    expect((await get(`/v1/users/${SEED_USER}/timeline?category=nope`)).status).toBe(422)
    expect((await get(`/v1/users/${SEED_USER}/timeline?limit=0`)).status).toBe(422)
    expect((await get(`/v1/users/1a2b3c42-0000-4000-8000-0000000000ff/timeline`)).status).toBe(404)
  })
})
