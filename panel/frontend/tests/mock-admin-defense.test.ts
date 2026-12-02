import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { groupSchema, groupsResponse, overviewResponse, settingsResponse } from '../src/admin/screens/defense/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin node defense', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const call = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, auth, method, path, body, key)
  const json = async (res: Response) => (await res.json()) as unknown
  const full = { mode: 'enforce', level2: 'enforce', level3: 'monitor', level4: 'monitor', level5: 'monitor', note: '例行核对' }

  it('serves an overview that the page schema accepts, with every list present', async () => {
    const o = overviewResponse.parse(await json(await call('GET', '/v1/node-defense/overview')))
    expect(o.window_hours).toBe(24)
    expect(o.scenarios.length).toBeGreaterThan(0)
    expect(o.top_sources.length).toBeGreaterThan(0)
    expect(o.servers.length).toBeGreaterThan(0)
    // IPv6 来源带 /64
    expect(o.top_sources.some((s) => s.source.includes(':') && s.source.endsWith('/64'))).toBe(true)
    // 每个来源都带归类；unknown 不带依据与把握，其余带依据
    for (const s of o.top_sources) {
      if (s.class.kind === 'unknown') expect(s.class).toMatchObject({ confidence: '', evidence: [], asn: 0 })
      else expect(s.class.evidence.length).toBeGreaterThan(0)
    }
    expect(o.top_sources.map((s) => s.class.kind)).toEqual(expect.arrayContaining(['datacenter', 'scanner', 'unknown']))
    expect(o.ip_intel).toMatchObject({ loaded: true, failures: 0, fell_back: false, stale: false })
    expect(o.ip_lists.map((l) => l.name)).toEqual(['list_tor_exit', 'list_aws', 'list_gcp'])
    // 种子里「暂停下载外部 IP 情报」开着（同迁移 00209 的新装缺省）
    expect(o.ip_intel_fetch_paused).toBe(true)
    expect(o.top_sources.some((s) => s.class.kind === 'tor')).toBe(true)
    // 画像：分数等于证据之和（夹到 0–100），档位与分数一致；读不到的来源为 null
    const band = (n: number) => (n >= 80 ? 'severe' : n >= 60 ? 'high' : n >= 40 ? 'elevated' : n >= 20 ? 'watch' : 'low')
    for (const s of o.top_sources) {
      if (s.risk === null) continue
      expect(s.risk.score).toBe(Math.max(0, Math.min(100, s.risk.evidence.reduce((n, e) => n + e.points, 0))))
      expect(s.risk.band).toBe(band(s.risk.score))
    }
    expect(o.top_sources.some((s) => s.risk === null)).toBe(true)
    expect(o.top_sources.some((s) => s.risk?.evidence.some((e) => e.points < 0))).toBe(true)
    // 排行只含陌生来源，按风险分从高到低（读不到画像按 0），同分按事件数
    const keys = o.top_sources.map((s) => [s.risk?.score ?? 0, s.events] as const)
    expect(keys).toEqual([...keys].sort((a, b) => b[0] - a[0] || b[1] - a[1]))
    // 三栏角色加起来是总数；有一个来源此刻被 L4 规则封着
    const t = o.totals
    expect(t.stranger_events + t.authenticated_events + t.infrastructure_events).toBe(t.events)
    expect(t.stranger_sources + t.authenticated_sources + t.infrastructure_sources).toBe(t.sources)
    expect(o.top_sources.find((s) => s.source === '198.51.100.23')?.rule).toMatchObject({ level: 4 })
    // 按入站：按事件数降序，最后有一个节点已删（名字为空）
    const inEvents = o.inbounds.map((i) => i.events)
    expect(inEvents).toEqual([...inEvents].sort((a, b) => b - a))
    expect(o.inbounds.some((i) => i.node_name === '')).toBe(true)
    // 结论层：每台服务器一句话，与 servers 同序；待确认的 L5 与没封的高分来源都进「需要你看的」，严重的在前
    const a = o.attention
    expect(a.verdicts.map((v) => v.server_id)).toEqual(o.servers.map((s) => s.server_id))
    expect(a.verdicts.map((v) => v.code)).toEqual(expect.arrayContaining(['ok', 'offline', 'fw_helper_error', 'rules_rejected']))
    expect(a.pending_l5).toBe(1)
    expect(a.high_risk_open).toBe(2)
    expect(a.items.map((i) => i.key)).toEqual(expect.arrayContaining(['pending_l5', 'high_risk', 'auto_rules']))
    const rank = { bad: 0, warn: 1, info: 2, ok: 3 } as const
    const ranks = a.items.map((i) => rank[i.severity])
    expect(ranks).toEqual([...ranks].sort((x, y) => x - y))
  })

  it('clamps the window like the Go handler: missing or non-positive is 24, the cap follows the hourly retention', async () => {
    const get = async (q: string) => overviewResponse.parse(await json(await call('GET', `/v1/node-defense/overview${q}`)))
    expect((await get('?hours=0')).window_hours).toBe(24)
    expect((await get('?hours=abc')).window_hours).toBe(24)
    expect((await get('?hours=72')).window_hours).toBe(72)
    // 小时统计缺省留 30 天：90 天的窗口夹到 30 天，上限照实回
    expect(await get('?hours=2160')).toMatchObject({ window_hours: 720, max_window_hours: 720 })
    // 后台「数据保留」改成留 90 天：90 天窗口不再被夹
    const r = (await json(await call('GET', '/v1/settings/retention'))) as { items: Array<{ field: string; days: number }> }
    const days = Object.fromEntries(r.items.map((it) => [it.field, it.days]))
    const save = (d: Record<string, number>) => call('POST', '/v1/settings/retention', { days: d, weekly_full_backup: false })
    expect((await save({ ...days, defense_hourly_days: 90 })).status).toBe(200)
    expect(await get('?hours=2160')).toMatchObject({ window_hours: 2160, max_window_hours: 2160 })
    expect((await get('?hours=100000')).window_hours).toBe(2160)
    expect((await save(days)).status).toBe(200)
  })

  it('replaces settings whole, validates every field, and only bumps the revision on a real change', async () => {
    const start = settingsResponse.parse(await json(await call('GET', '/v1/node-defense/settings')))
    expect(start).toMatchObject({ ...full, note: '' })

    // 缺少 Idempotency-Key
    expect((await call('PUT', '/v1/node-defense/settings', full)).status).toBe(400)
    // 未知字段 400
    expect((await call('PUT', '/v1/node-defense/settings', { ...full, bogus: 1 }, 'd-1')).status).toBe(400)
    // 缺字段与非法取值：422，逐字段指出
    expect(await json(await call('PUT', '/v1/node-defense/settings', { mode: 'block', level2: 'enforce' }, 'd-2'))).toMatchObject({
      error: { code: 'validation_failed', fields: { mode: expect.any(String), level3: expect.any(String), level4: expect.any(String), level5: expect.any(String) } },
    })
    // 原因选填（11-10 起）：只拦超长
    expect(await json(await call('PUT', '/v1/node-defense/settings', { ...full, note: '改'.repeat(201) }, 'd-2c'))).toMatchObject({
      error: { code: 'validation_failed', fields: { note: '原因最多 200 字' } },
    })
    expect(settingsResponse.parse(await json(await call('GET', '/v1/node-defense/settings'))).revision).toBe(start.revision)

    // 没变化不推进修订号
    expect(settingsResponse.parse(await json(await call('PUT', '/v1/node-defense/settings', full, 'd-3'))).revision).toBe(start.revision)

    const next = { ...full, level3: 'enforce', note: '把 L3 也切到强制执行，观察一天' }
    const saved = settingsResponse.parse(await json(await call('PUT', '/v1/node-defense/settings', next, 'd-4')))
    expect(saved).toMatchObject({ ...next, revision: start.revision + 1 })
    expect(saved.note).toBe('把 L3 也切到强制执行，观察一天')
    // 同键同请求重放，不再推进
    expect(settingsResponse.parse(await json(await call('PUT', '/v1/node-defense/settings', next, 'd-4'))).revision).toBe(start.revision + 1)
    // 同键换请求体 409
    expect((await call('PUT', '/v1/node-defense/settings', full, 'd-4')).status).toBe(409)

    // 总览里节点的已应用修订号跟着走：第一台已同步，第四台落后一版
    const o = overviewResponse.parse(await json(await call('GET', '/v1/node-defense/overview')))
    expect(o.servers[0]!.applied_revision).toBe(saved.revision)
    expect(o.servers[3]!.applied_revision).toBe(saved.revision - 1)

    // 改回去，留给别的用例一个干净的状态
    expect(settingsResponse.parse(await json(await call('PUT', '/v1/node-defense/settings', full, 'd-5'))).revision).toBe(start.revision + 2)
  })

  it('needs a recent re-authentication to save', async () => {
    // 读不要求
    expect((await call('GET', '/v1/node-defense/settings')).status).toBe(200)
    expect((await call('PUT', '/v1/node-defense/settings', full, 'd-7')).status).toBe(200)
  })

  it('writes the change into the audit log', async () => {
    const next = { ...full, level5: 'off' }
    await call('PUT', '/v1/node-defense/settings', next, 'd-8')
    const audit = (await json(await call('GET', '/v1/audit?action=node.defense_settings.update'))) as { events: Array<{ action: string; resource_type: string; reason: string | null }> }
    expect(audit.events[0]).toMatchObject({ action: 'node.defense_settings.update', resource_type: 'node_defense', reason: '例行核对' })
    await call('PUT', '/v1/node-defense/settings', full, 'd-9')
  })

  it('overrides the switch per node pool, needs a reason, and merges conservatively', async () => {
    const pools = (await json(await call('GET', '/v1/node-pools'))) as { pools: Array<{ id: string; name: string; status: string; nodes: number }> }
    const withNodes = pools.pools.find((p) => p.nodes > 0)!
    expect(withNodes).toBeTruthy()
    expect(groupsResponse.parse(await json(await call('GET', '/v1/node-defense/groups'))).groups).toEqual([])

    // 原因超长 422（原因选填，11-10 起）
    expect(await json(await call('PUT', '/v1/node-defense/groups', { pool_id: withNodes.id, ...full, note: '改'.repeat(201) }, 'g-1'))).toMatchObject({
      error: { code: 'validation_failed', fields: { note: expect.any(String) } },
    })
    // 池不存在 422
    expect((await call('PUT', '/v1/node-defense/groups', { pool_id: 'nope', ...full, note: 'x' }, 'g-1b')).status).toBe(422)

    const saved = groupSchema.parse(await json(await call('PUT', '/v1/node-defense/groups', { pool_id: withNodes.id, ...full, mode: 'monitor', level3: 'off', note: ' 池里先观察 ' }, 'g-2')))
    expect(saved).toMatchObject({ pool_name: withNodes.name, mode: 'monitor', level3: 'off', revision: 1, note: '池里先观察', disabled: false })

    // 没变化不推进版号
    expect(groupSchema.parse(await json(await call('PUT', '/v1/node-defense/groups', { pool_id: withNodes.id, ...full, mode: 'monitor', level3: 'off', note: '再点一次' }, 'g-3'))).revision).toBe(1)

    // 总览里挂着这个池的服务器：面板要求跟着池走，并标出覆盖条数
    const o = overviewResponse.parse(await json(await call('GET', '/v1/node-defense/overview')))
    const covered = o.servers.filter((s) => s.pools > 0)
    expect(covered.length).toBeGreaterThan(0)
    for (const s of covered) expect(s.desired_levels).toContain('L3=off')

    // 撤掉的原因选填、超长 422；撤掉后总览回到全局
    expect((await call('DELETE', `/v1/node-defense/groups/${withNodes.id}`, { note: '改'.repeat(201) }, 'g-4')).status).toBe(422)
    expect((await call('DELETE', `/v1/node-defense/groups/${withNodes.id}`, { note: ' 不再单独设 ' }, 'g-5')).status).toBe(204)
    expect((await call('DELETE', `/v1/node-defense/groups/${withNodes.id}`, { note: '再删' }, 'g-6')).status).toBe(404)
    const after = overviewResponse.parse(await json(await call('GET', '/v1/node-defense/overview')))
    expect(after.servers.every((s) => s.pools === 0)).toBe(true)

    const audit = (await json(await call('GET', '/v1/audit?action=node.defense_group_settings.update'))) as { events: Array<{ reason: string | null }> }
    expect(audit.events[0]?.reason).toBe('池里先观察')
  })
})
