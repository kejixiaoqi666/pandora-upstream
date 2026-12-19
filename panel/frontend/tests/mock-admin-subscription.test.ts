import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { ruleGroupsResponseSchema } from '../src/admin/screens/subscription/rule-groups'
import { subscriptionExtrasSchema } from '../src/admin/screens/subscription/subscription'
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
    expect(initial).toEqual({ info_nodes: false, protocol_prefix: false, clash_fake_ip: false, clash_meta_dns: '', fetch_limit_per_hour: 60, host_rewrites: [], import_shortlink_url: '', import_telegram_url: '', import_guard: 'off', import_guard_minutes: 5 })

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

  it('validates import_guard like Go (off/first/window, 1–60 minutes)', async () => {
    const bad = await call('POST', '/v1/settings/subscription', { import_guard: 'always' })
    expect(bad.status).toBe(422)
    const badMin = await call('POST', '/v1/settings/subscription', { import_guard_minutes: 0 })
    expect(badMin.status).toBe(422)
    const ok = subscriptionExtrasSchema.parse(await json(await call('POST', '/v1/settings/subscription', { import_guard: 'window', import_guard_minutes: 10 })))
    expect(ok.import_guard).toBe('window')
    expect(ok.import_guard_minutes).toBe(10)
    await call('POST', '/v1/settings/subscription', { import_guard: 'off', import_guard_minutes: 5 })
  })

  it('validates import_shortlink_url like Go (https only, no ? #)', async () => {
    const bad = await call('POST', '/v1/settings/subscription', { import_shortlink_url: 'http://short.example.test' })
    expect(bad.status).toBe(422)
    expect(await json(bad)).toMatchObject({ error: { fields: { import_shortlink_url: '要填 https:// 开头的网址，不带 ? 和 #' } } })
    const ok = subscriptionExtrasSchema.parse(await json(await call('POST', '/v1/settings/subscription', { import_shortlink_url: ' https://short.example.test/ ' })))
    expect(ok.import_shortlink_url).toBe('https://short.example.test/')
  })

  it('validates clash_meta_dns like Go (common paste mistakes, blank restores built-in)', async () => {
    const bad = await call('POST', '/v1/settings/subscription', { clash_meta_dns: 'dns:\n  nameserver: [a]' })
    expect(bad.status).toBe(422)
    expect(await json(bad)).toMatchObject({ error: { fields: { clash_meta_dns: '不要写 dns: 这一行，直接写它下面的键' } } })
    const missing = await call('POST', '/v1/settings/subscription', { clash_meta_dns: 'enhanced-mode: fake-ip' })
    expect(await json(missing)).toMatchObject({ error: { fields: { clash_meta_dns: '必须写 nameserver（不写时部分客户端会改用明文的境外 DNS）' } } })
    const noProxy = await call('POST', '/v1/settings/subscription', { clash_meta_dns: 'nameserver: [a]' })
    expect(await json(noProxy)).toMatchObject({ error: { fields: { clash_meta_dns: '必须写 proxy-server-nameserver（节点域名用它解析）' } } })
    const ok = subscriptionExtrasSchema.parse(await json(await call('POST', '/v1/settings/subscription', { clash_meta_dns: '\r\nnameserver: [a]\nproxy-server-nameserver: [a]\r\n' })))
    expect(ok.clash_meta_dns).toBe('nameserver: [a]\nproxy-server-nameserver: [a]')
    const cleared = subscriptionExtrasSchema.parse(await json(await call('POST', '/v1/settings/subscription', { clash_meta_dns: ' \n' })))
    expect(cleared.clash_meta_dns).toBe('')
  })

  it('validates import_telegram_url like Go (https://t.me only)', async () => {
    const bad = await call('POST', '/v1/settings/subscription', { import_telegram_url: 'https://evil.example/group' })
    expect(bad.status).toBe(422)
    expect(await json(bad)).toMatchObject({ error: { fields: { import_telegram_url: '要填 https://t.me/ 开头的群链接，最多 200 个字符' } } })
    const ok = subscriptionExtrasSchema.parse(await json(await call('POST', '/v1/settings/subscription', { import_telegram_url: ' https://T.ME/+AbCd_12 ' })))
    expect(ok.import_telegram_url).toBe('https://t.me/+AbCd_12')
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

  // 与后端 subscription_rule_groups.go 同规则：缺省两组预置关着；整份替换、规整；fields 键与文案同字
  it('rule groups: defaults off, saves normalized, validates like Go', async () => {
    const initial = ruleGroupsResponseSchema.parse(await json(await call('GET', '/v1/settings/subscription/rule-groups')))
    expect(initial.rule_groups.map((g) => [g.preset, g.name, g.enabled, g.exclude_countries])).toEqual([
      ['claude', 'Claude', false, ['HK']],
      ['antigravity', 'Antigravity', false, ['HK']],
    ])
    expect(initial.rule_groups[0]!.rules).toContain('IP-ASN,399358')

    const reserved = await call('POST', '/v1/settings/subscription/rule-groups', {
      rule_groups: [{ preset: '', name: '流媒体', enabled: true, rules: [], exclude_countries: [] }],
    })
    expect(reserved.status).toBe(422)
    expect(await json(reserved)).toMatchObject({ error: { fields: { 'rule_groups.0.name': '「流媒体」是订阅里已有的组名或客户端内置策略，换一个' } } })

    const badRule = await call('POST', '/v1/settings/subscription/rule-groups', {
      rule_groups: [{ preset: '', name: '视频', enabled: true, rules: ['IP-CIDR,198.51.100.7/24'], exclude_countries: [] }],
    })
    expect(await json(badRule)).toMatchObject({ error: { fields: { 'rule_groups.0.rules': 'IP-CIDR 的值不对：IP-CIDR,198.51.100.7/24' } } })

    const missing = await call('POST', '/v1/settings/subscription/rule-groups', {})
    expect(missing.status).toBe(422)

    const saved = ruleGroupsResponseSchema.parse(
      await json(
        await call('POST', '/v1/settings/subscription/rule-groups', {
          rule_groups: [{ preset: 'claude', name: ' AI 助手 ', enabled: true, rules: [' domain-suffix,Example.COM ', '', 'DOMAIN-SUFFIX,example.com'], exclude_countries: ['jp', 'HK', 'JP'] }],
        }),
      ),
    )
    expect(saved.rule_groups).toEqual([{ preset: 'claude', name: 'AI 助手', enabled: true, rules: ['DOMAIN-SUFFIX,example.com'], exclude_countries: ['JP', 'HK'] }])
  })
})
