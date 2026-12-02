import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { subscriptionExtrasSchema } from '../src/admin/screens/nodes/subscription'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin subscription', () => {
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

  it('reads subscription extras defaults and saves them; rejects link_base_urls as unknown field', async () => {
    const initial = subscriptionExtrasSchema.parse(await json(await call('GET', '/v1/settings/subscription')))
    expect(initial).toEqual({ info_nodes: false, protocol_prefix: false, clash_fake_ip: false, fetch_limit_per_hour: 60, host_rewrites: [], import_shortlink_url: '' })

    const saved = subscriptionExtrasSchema.parse(
      await json(await call('POST', '/v1/settings/subscription', { info_nodes: true, protocol_prefix: true })),
    )
    expect(saved.info_nodes).toBe(true)
    expect(saved.protocol_prefix).toBe(true)
  })

  it('validates fetch_limit_per_hour like Go (1–10000) and keeps state on 422', async () => {
    const bad = await call('POST', '/v1/settings/subscription', { fetch_limit_per_hour: 0 })
    expect(bad.status).toBe(422)
    expect(await json(bad)).toMatchObject({
      error: { code: 'validation_failed', fields: { fetch_limit_per_hour: '每小时拉取上限要在 1 到 10000 之间' } },
    })
    const ok = subscriptionExtrasSchema.parse(await json(await call('POST', '/v1/settings/subscription', { fetch_limit_per_hour: 120 })))
    expect(ok.fetch_limit_per_hour).toBe(120)
  })

  it('validates import_shortlink_url like Go (https only, no ? #)', async () => {
    const bad = await call('POST', '/v1/settings/subscription', { import_shortlink_url: 'http://short.example.test' })
    expect(bad.status).toBe(422)
    expect(await json(bad)).toMatchObject({ error: { fields: { import_shortlink_url: '要填 https:// 开头的网址，不带 ? 和 #' } } })
    const ok = subscriptionExtrasSchema.parse(await json(await call('POST', '/v1/settings/subscription', { import_shortlink_url: ' https://short.example.test/ ' })))
    expect(ok.import_shortlink_url).toBe('https://short.example.test/')
  })

  it('rejects link_base_urls with 400 bad_request', async () => {
    expect(await json(await call('POST', '/v1/settings/subscription', { link_base_urls: ['https://sub.example.com'] }))).toMatchObject({
      error: { code: 'bad_request' },
    })
  })


  it('saves the host_rewrites list through the settings endpoint', async () => {
    const rules = [{ find: 'a.example.com', replace: 'b.example.com', formats: ['surge'], enabled: true, note: '' }]
    const res = await mockFetch(base, auth, 'POST', '/v1/settings/subscription', { host_rewrites: rules })
    const saved = subscriptionExtrasSchema.parse(await res.json())
    expect(saved.host_rewrites).toEqual(rules)
  })
})
