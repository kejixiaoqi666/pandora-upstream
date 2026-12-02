import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { sourcesResponse, summaryResponse, topResponse } from '../src/admin/screens/ipintel/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin IP intel', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const get = (path: string) => mockFetch(base, auth, 'GET', path)
  const json = async (res: Response) => (await res.json()) as unknown

  it('serves a summary the page schema accepts, zero-filled per day', async () => {
    const s = summaryResponse.parse(await json(await get('/v1/node-defense/ip-intel/summary?days=7')))
    expect(s.trend).toHaveLength(7)
    expect(s.categories.map((c) => c.key)).toEqual(['scan', 'probe', 'auth', 'datacenter', 'persistent', 'manual', 'other'])
    expect(s.policy.prefixes).toBeGreaterThan(0)
    expect(summaryResponse.parse(await json(await get('/v1/node-defense/ip-intel/summary'))).days).toBe(30)
  })

  it('serves two top lists the page schema accepts, sorted and capped at 10', async () => {
    const t = topResponse.parse(await json(await get('/v1/node-defense/ip-intel/top?days=7')))
    expect(t.days).toBe(7)
    expect(t.by_bans.length).toBeGreaterThan(0)
    expect(t.by_bans.length).toBeLessThanOrEqual(10)
    expect(t.by_bans.map((e) => e.bans)).toEqual([...t.by_bans.map((e) => e.bans)].sort((a, b) => b - a))
    expect(t.by_events.map((e) => e.events)).toEqual([...t.by_events.map((e) => e.events)].sort((a, b) => b - a))
    // 命中最多的是一个没被封过的来源：事件榜里该有「没封过」的行
    expect(t.by_events[0]!.bans).toBe(0)
    expect(topResponse.parse(await json(await get('/v1/node-defense/ip-intel/top'))).days).toBe(30)
  })

  it('rejects bad parameters before reading anything', async () => {
    for (const path of ['/top?days=14', '/summary?days=14', '/sources?status=bogus', '/sources?sort=bogus', `/sources?q=${'a'.repeat(101)}`]) {
      const res = await get(`/v1/node-defense/ip-intel${path}`)
      expect(res.status, path).toBe(422)
    }
  })

  it('filters, counts tabs ignoring the status filter, and pages', async () => {
    const all = sourcesResponse.parse(await json(await get('/v1/node-defense/ip-intel/sources?limit=100')))
    expect(all.total).toBe(all.counts.all)
    expect(all.counts.live + all.counts.pending + all.counts.ended).toBe(all.counts.all)
    const live = sourcesResponse.parse(await json(await get('/v1/node-defense/ip-intel/sources?status=live&limit=100')))
    expect(live.total).toBe(all.counts.live)
    expect(live.counts.all).toBe(all.counts.all)
    expect(live.sources.every((s) => s.status === 'live')).toBe(true)
    const repeat = sourcesResponse.parse(await json(await get('/v1/node-defense/ip-intel/sources?status=repeat&limit=100')))
    expect(repeat.sources.every((s) => s.bans >= 2 || s.max_strikes >= 2)).toBe(true)
    const page = sourcesResponse.parse(await json(await get('/v1/node-defense/ip-intel/sources?limit=5&offset=5&sort=bans')))
    expect(page.sources).toHaveLength(5)
    expect(all.sources.every((s) => s.daily.length === 30)).toBe(true)
  })
})
