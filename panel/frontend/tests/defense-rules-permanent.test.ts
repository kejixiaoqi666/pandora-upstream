import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { dispositionOf } from '../src/admin/screens/defense/overview'
import { TTL_PERMANENT, buildRuleBody, ruleExpiryText, ttlOptions } from '../src/admin/screens/defense/rules'
import { ruleSchema } from '../src/admin/screens/defense/schemas'
import { defenseRuleText } from '../src/admin/screens/users/defense'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('node defense · permanent L5', () => {
  it('offers 永久 only for new L5 rules', () => {
    expect(ttlOptions(4, true).some((o) => o.value === TTL_PERMANENT)).toBe(false)
    expect(ttlOptions(5).some((o) => o.value === TTL_PERMANENT)).toBe(false)
    expect(ttlOptions(5, true).at(-1)).toEqual({ value: TTL_PERMANENT, label: '永久' })
  })

  it('builds a permanent body for L5 and a normal body otherwise', () => {
    expect(buildRuleBody({ prefix: '203.0.113.0/24', level: 5, ttl: TTL_PERMANENT, note: '' })).toEqual({
      ok: true,
      body: { prefix: '203.0.113.0/24', level: 5, ttl_seconds: 0, permanent: true, note: '' },
    })
    expect(buildRuleBody({ prefix: '203.0.113.9', level: 5, ttl: '86400', note: '' })).toEqual({
      ok: true,
      body: { prefix: '203.0.113.9', level: 5, ttl_seconds: 86400, note: '' },
    })
  })

  it('shows 永久 instead of a far-future date', () => {
    const base = {
      id: 1, prefix: '203.0.113.0/24', level: 5, reason: 1, origin: 'manual', status: 'active', note: '', evidence: [], strikes: 1,
      ttl_seconds: 2592000, created_at: '2026-12-14T00:00:00Z', expires_at: '9999-12-31T00:00:00Z', activated_at: null, confirmed_at: null, revoked_at: null,
    }
    expect(ruleExpiryText(ruleSchema.parse({ ...base, permanent: true }), (s) => s)).toBe('永久')
    // 旧服务端不带 permanent：照旧显示到期时间
    expect(ruleSchema.parse(base).permanent).toBeUndefined()
    const now = new Date('2026-12-14T00:00:00Z')
    expect(dispositionOf({ rule: { level: 5, expires_at: '9999-12-31T00:00:00Z', permanent: true }, max_level: 5, observe_only: false }, now).label).toBe('L5 长期封禁 · 永久')
    expect(defenseRuleText({ blocked: true, level: 5, rule_expires_at: '9999-12-31T00:00:00Z' }, now)).toBe('L5 · 永久')
  })

  describe('mock api', () => {
    let server: Server
    let base: string
    let auth: Record<string, string>
    beforeAll(async () => {
      ;({ server, base } = await serve('admin'))
      auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
    })
    afterAll(() => close(server))
    const post = (body: unknown, key: string) => mockFetch(base, auth, 'POST', '/v1/node-defense/rules', body, key)

    it('creates a permanent L5 and rejects a permanent L4', async () => {
      const ok = await post({ prefix: '198.18.7.0/24', level: 5, ttl_seconds: 0, permanent: true, note: '' }, 'perm-1')
      expect(ok.status).toBe(201)
      const r = ruleSchema.parse(await ok.json())
      expect(r.permanent).toBe(true)
      expect(r.expires_at.startsWith('9999-')).toBe(true)
      expect((await post({ prefix: '198.18.8.9', level: 4, ttl_seconds: 0, permanent: true, note: '' }, 'perm-2')).status).toBe(422)
    })
  })
})
