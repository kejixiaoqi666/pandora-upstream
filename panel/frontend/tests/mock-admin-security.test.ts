import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { userStore } from '../dev/mock/admin/users'
import { accessResponse, auditResponse, clusterDisabled, clustersResponse, switchesResponse, type Cluster } from '../src/admin/screens/security/schemas'
import { overseasResponse } from '../src/admin/screens/security/overseas'
import { ringsResponse } from '../src/admin/screens/security/rings'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin security and operations', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const call = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, auth, method, path, body, key)
  const json = async (res: Response) => (await res.json()) as Record<string, unknown>
  const audit = async (query = '') => auditResponse.parse(await json(await call('GET', `/v1/audit${query}`)))
  const clusters = async (all = false) => clustersResponse.parse(await json(await call('GET', `/v1/ip-clusters${all ? '?include_reviewed=1' : ''}`))).clusters

  it('serves audit rows the page schema accepts, with legacy rows and filters that match Go', async () => {
    const page = await audit()
    expect(page.events).toHaveLength(50)
    expect(page.total).toBeGreaterThan(100)
    expect(page.events.every((e, i) => i === 0 || page.events[i - 1]!.occurred_at >= e.occurred_at)).toBe(true)
    const all = await audit('?limit=200')
    expect(all.events).toHaveLength(Math.min(200, all.total))
    expect((await audit('?limit=500')).events).toHaveLength(50)
    // 00080 之前的存量行没有 auth_context 与明文 IP：套餐版本多是几个月前发布的
    const legacy = (await audit('?action=plan_version.&limit=200')).events
    expect(legacy.some((e) => e.auth_context === null && e.source_ip === null && e.actor_kind === 'admin')).toBe(true)
    // 库里的操作者类型只有四种（CHECK）
    expect(all.events.every((e) => ['user', 'admin', 'system', 'anonymous'].includes(e.actor_kind))).toBe(true)

    const orders = await audit('?action=order.&limit=200')
    expect(orders.events.length).toBeGreaterThan(0)
    expect(orders.events.every((e) => e.action.startsWith('order.'))).toBe(true)
    const failed = await audit('?outcome=failure&actor_kind=anonymous&limit=200')
    expect(failed.events.every((e) => e.outcome === 'failure' && e.actor_kind === 'anonymous')).toBe(true)
    const byEmail = await audit('?q=zhou.min&limit=200')
    expect(byEmail.events.length).toBeGreaterThan(0)
    expect(byEmail.events.every((e) => e.actor_email === 'zhou.min@example.test' || e.action.includes('zhou.min'))).toBe(true)
    const target = all.events.find((e) => e.resource_id)!
    expect((await audit(`?q=${target.resource_id}`)).events.map((e) => e.id)).toContain(target.id)
  })

  it('exports CSV, validates dates and records the export itself', async () => {
    expect(await json(await call('GET', '/v1/audit/export?from=2026-13-01'))).toMatchObject({ error: { code: 'validation_failed', fields: { from: '日期格式应为 YYYY-MM-DD' } } })
    expect(await json(await call('GET', '/v1/audit/export?from=2026-09-02&to=2026-09-01'))).toMatchObject({ error: { fields: { to: '结束日期不能早于开始日期' } } })

    const res = await call('GET', '/v1/audit/export?action=user.')
    expect(res.status).toBe(200)
    expect(res.headers.get('content-type')).toBe('text/csv; charset=utf-8')
    expect(res.headers.get('content-disposition')).toMatch(/^attachment; filename="audit-\d{8}-\d{6}\.csv"$/)
    const bytes = new Uint8Array(await res.clone().arrayBuffer())
    expect([...bytes.slice(0, 3)]).toEqual([0xef, 0xbb, 0xbf])
    const lines = (await res.text()).replace(/^\ufeff/, '').trim().split('\n')
    expect(lines[0]).toBe('occurred_at,actor_kind,actor_email,action,resource_type,resource_id,resource_label,api_domain,outcome,reason,source_ip,auth_context')
    expect(lines.slice(1).every((l) => l.split(',')[3]!.startsWith('user.'))).toBe(true)

    const latest = (await audit('?action=audit.export')).events[0]!
    expect(latest).toMatchObject({ actor_email: MOCK_ACCOUNTS.admin.email, auth_context: 'session' })
  })

  it('merges audit and fetch rows into the access log with Go categories and validation', async () => {
    const all = accessResponse.parse(await json(await call('GET', '/v1/access-log?limit=200'))).items
    expect(all.some((i) => i.category === 'subscribe') && all.some((i) => i.category === 'login')).toBe(true)
    const byCategory = async (c: string) => accessResponse.parse(await json(await call('GET', `/v1/access-log?category=${c}&limit=200`))).items
    expect((await byCategory('admin')).some((i) => i.action?.startsWith('payment_provider.'))).toBe(true)
    expect((await byCategory('payment')).some((i) => i.action === 'payment.succeeded')).toBe(true)
    // omitempty：系统动作没有账号与 IP，键不出现
    const expired = (await byCategory('order')).find((i) => i.action === 'order.expired')!
    expect(expired).not.toHaveProperty('ip')
    expect(expired).not.toHaveProperty('user_id')
    // audit（溯源卡「最近操作」）：只有审计一路，各分类都在，不混拉取与被拦截
    const auditOnly = await byCategory('audit')
    expect(auditOnly.some((i) => i.category === 'login') && auditOnly.some((i) => i.category === 'payment')).toBe(true)
    expect(auditOnly.some((i) => i.category === 'subscribe' || i.category === 'blocked')).toBe(false)

    expect(await json(await call('GET', '/v1/access-log?category=http'))).toMatchObject({ error: { fields: { category: '不认识的分类' } } })
    expect(await json(await call('GET', '/v1/access-log?outcome=ok'))).toMatchObject({ error: { fields: { outcome: expect.any(String) } } })

    const errors = accessResponse.parse(await json(await call('GET', '/v1/access-log?outcome=error&limit=200'))).items
    expect(errors.length).toBeGreaterThan(0)
    expect(errors.every((i) => i.outcome !== 'success' && i.outcome !== 'ok')).toBe(true)
    const admin = accessResponse.parse(await json(await call('GET', '/v1/access-log?category=admin&limit=200'))).items
    expect(admin.every((i) => i.category === 'admin')).toBe(true)
    const subs = accessResponse.parse(await json(await call('GET', '/v1/access-log?category=subscribe&limit=200'))).items
    expect(subs.every((i) => i.category === 'subscribe' && i.action === 'subscription.fetch')).toBe(true)

    const ip = accessResponse.parse(await json(await call('GET', '/v1/access-log?ip=198.51.100.18&limit=200'))).items
    expect(ip.length).toBeGreaterThan(0)
    expect(ip.every((i) => i.ip === '198.51.100.18' && i.geo === '中国 广东 移动')).toBe(true)
    const someone = all.find((i) => i.user_id)!
    const mine = accessResponse.parse(await json(await call('GET', `/v1/access-log?user=${someone.user_id}&limit=200`))).items
    expect(mine.every((i) => i.user_id === someone.user_id)).toBe(true)
    expect((accessResponse.parse(await json(await call('GET', '/v1/access-log?limit=2&offset=1')))).items).toHaveLength(2)
  })

  it('merges guard hits as the blocked segment (only real dispositions, owner by token)', async () => {
    const blocked = accessResponse.parse(await json(await call('GET', '/v1/access-log?category=blocked&limit=200'))).items
    expect(blocked.length).toBeGreaterThan(0)
    expect(blocked.every((i) => i.category === 'blocked' && i.action?.startsWith('guard.') && ['blocked', 'honeypot', 'challenged'].includes(i.outcome ?? '') && Boolean(i.reason))).toBe(true)
    const owned = blocked.find((i) => i.user_id)!
    expect(owned.user_email).toBeTruthy()
    const mine = accessResponse.parse(await json(await call('GET', `/v1/access-log?category=blocked&user=${owned.user_id}&limit=200`))).items
    expect(mine.length).toBeGreaterThan(0)
    expect(mine.every((i) => i.user_id === owned.user_id)).toBe(true)
    // 「仅错误」带上被拦截的；只看成功时没有
    const errors = accessResponse.parse(await json(await call('GET', '/v1/access-log?outcome=error&limit=200'))).items
    expect(errors.some((i) => i.category === 'blocked')).toBe(true)
    const ok = accessResponse.parse(await json(await call('GET', '/v1/access-log?category=blocked&outcome=success&limit=200'))).items
    expect(ok).toHaveLength(0)
  })

  it('links accounts into rings by signup IP and same device + IP', async () => {
    const r = ringsResponse.parse(await json(await call('GET', '/v1/risk/rings')))
    expect(r.total).toBe(r.rings.length)
    expect(r.accounts).toBe(r.rings.reduce((n, x) => n + x.size, 0))
    // 种子：第 7、19 位同 iPhone 同 IP，第 19、33 位同 Windows 同 IP，三人一伙；第 40 位同款 iPhone 换了 IP，不在里面
    const devRing = r.rings.find((x) => x.links.some((l) => l.kind === 'device_ip' && l.ip === '198.51.100.247'))!
    expect(devRing.links.filter((l) => l.kind === 'device_ip')).toHaveLength(2)
    expect(devRing.size).toBeGreaterThanOrEqual(3)
    for (const ring of r.rings) {
      expect(ring.size).toBeGreaterThanOrEqual(2)
      expect(ring.links.every((l) => l.accounts >= 2)).toBe(true)
    }
  })

  it('lists overseas signups from registration audit rows', async () => {
    expect(await json(await call('GET', '/v1/risk/overseas?window=1y'))).toMatchObject({ error: { fields: { window: '只支持 7d、30d 或 90d' } } })
    const r = overseasResponse.parse(await json(await call('GET', '/v1/risk/overseas?window=90d')))
    expect(r.window).toBe('90d')
    expect(r.items.length).toBeGreaterThan(0)
    expect(r.overseas).toBe(r.items.length)
    expect(r.countries.reduce((n, c) => n + c.accounts, 0)).toBe(r.overseas)
    expect(r.converted).toBe(r.items.filter((i) => i.converted).length)
    for (const it of r.items) {
      expect(['中国', '香港', '澳门']).not.toContain(it.geo.split(' ')[0])
      expect(it.converted).toBe(it.traffic_used !== null && it.traffic_used >= 2 ** 30)
    }
    // 画像里的「境外注册」与这份名单同口径
    const p = await json(await call('GET', `/v1/users/${r.items[0]!.user_id}/profile`))
    expect(p).toMatchObject({ registered_overseas: true, registered_geo: r.items[0]!.geo })
  })

  it('exports the access log with the list filter and audits it', async () => {
    expect(await json(await call('GET', '/v1/access-log/export?category=http'))).toMatchObject({ error: { fields: { category: '不认识的分类' } } })
    const listed = accessResponse.parse(await json(await call('GET', '/v1/access-log?ip=198.51.100.18&limit=200'))).items
    const res = await call('GET', '/v1/access-log/export?ip=198.51.100.18')
    expect(res.status).toBe(200)
    expect(res.headers.get('content-disposition')).toBe('attachment; filename="access-log.csv"')
    const lines = (await res.text()).replace(/^\ufeff/, '').trim().split('\n')
    expect(lines[0]).toBe('时间（UTC）,分类,动作,结果,来源 IP,归属地,网络类型,账号,账号 ID,被试账号,客户端')
    // 导出前列表里的行数 = 导出行数（导出本身那条审计是管理员 IP，不在这个筛选里）
    expect(lines.length - 1).toBe(listed.length)
    expect(lines.slice(1).every((l) => l.split(',')[4] === '198.51.100.18')).toBe(true)
    const latest = (await audit('?action=security.access_exported')).events[0]!
    expect(latest.resource_type).toBe('access_log')
  })

  it('lists clusters without fresh normal reviews, rates datacenters high and marks clusters normal', async () => {
    const open = await clusters()
    const everything = await clusters(true)
    expect(everything.length).toBe(open.length + 1)
    const hidden = everything.find((c) => !open.some((o) => o.key === c.key))!
    expect(hidden.review).toMatchObject({ decision: 'normal' })
    expect(open.find((c) => c.network_kind === 'datacenter')).toMatchObject({ risk: 'high', accounts: 3 })
    expect(open.find((c) => c.ip === '')).toMatchObject({ geo: '', network_kind: '', risk: 'low' })
    expect(open.find((c) => c.review?.decision === 'normal')?.review?.expires_at).toBeTruthy()
    expect(open.every((c, i) => i === 0 || open[i - 1]!.accounts >= c.accounts)).toBe(true)

    expect((await call('POST', '/v1/ip-clusters/zz/review', {})).status).toBe(404)
    expect((await call('POST', `/v1/ip-clusters/${'ab'.repeat(32)}/review`, {})).status).toBe(404)
    const low = open.find((c) => c.risk === 'low' && c.ip !== '' && !c.review)!
    expect(await json(await call('POST', `/v1/ip-clusters/${low.key}/review`, { note: 'x'.repeat(501) }))).toMatchObject({ error: { fields: { note: '备注不能超过 500 字' } } })
    expect((await call('POST', `/v1/ip-clusters/${low.key}/review`, { note: '', extra: 1 })).status).toBe(400)
    const marked = await json(await call('POST', `/v1/ip-clusters/${low.key}/review`, { note: '同一家庭' }))
    expect(marked).toMatchObject({ key: low.key, decision: 'normal', expires_at: expect.stringMatching(/Z$/) })
    expect((await clusters()).some((c) => c.key === low.key)).toBe(false)
  })

  it('disables cluster members, skips staff and the already disabled, and replays', async () => {
    const withStaff = (await clusters()).find((c) => c.ip === '198.51.100.24')!
    const big = (await clusters()).find((c) => c.ip === '198.51.100.18')!
    const ids = (c: Cluster) => c.users.map((u) => u.id)
    const path = (c: Cluster) => `/v1/ip-clusters/${c.key}/disable-accounts`

    expect((await call('POST', path(big), { user_ids: ids(big), reason: '同一出口批量注册' }))).toHaveProperty('status', 400)
    expect(await json(await call('POST', path(big), { user_ids: ['nope'], reason: '短' }, 'dis-bad'))).toMatchObject({ error: { fields: { reason: '原因必须为 5 到 500 字', user_ids: '包含无效的账号 ID' } } })
    expect(await json(await call('POST', path(big), { user_ids: [], reason: '同一出口批量注册' }, 'dis-empty'))).toMatchObject({ error: { fields: { user_ids: '请选择 1 到 200 个账号' } } })
    expect((await call('POST', '/v1/ip-clusters/xyz/disable-accounts', { user_ids: ids(big), reason: '同一出口批量注册' }, 'dis-key')).status).toBe(404)

    const stranger = ids(withStaff)[0]!
    const body = { user_ids: [...ids(big), stranger], reason: '同一出口批量注册' }
    const first = clusterDisabled.parse(await json(await call('POST', path(big), body, 'dis-2')))
    const suspendedBefore = big.users.filter((u) => u.status === 'suspended' || u.status === 'banned').length
    expect(first.disabled).toBe(big.users.length - suspendedBefore)
    expect(first.skipped).toEqual(expect.arrayContaining([{ user_id: stranger, reason: 'not_member' }, expect.objectContaining({ reason: 'already_disabled' })]))
    expect(await json(await call('POST', path(big), body, 'dis-2'))).toEqual(first)
    expect((await call('POST', path(big), { ...body, reason: '换了原因再发一次' }, 'dis-2')).status).toBe(409)

    const after = (await clusters()).find((c) => c.key === big.key)!
    expect(after.review).toMatchObject({ decision: 'disabled', expires_at: null })
    expect(after.users.every((u) => u.status === 'suspended' || u.status === 'banned')).toBe(true)
    const user = await json(await call('GET', `/v1/users/${big.users[0]!.id}`))
    expect(user).toMatchObject({ status: expect.stringMatching(/^(suspended|banned)$/) })
    expect((await audit('?action=risk.ip_cluster.disable')).events[0]).toMatchObject({ outcome: 'partial', reason: '同一出口批量注册' })

    // 只剩后台账号可选：一个都没停成，不写结论
    const staffOnly = withStaff.users.find((u) => u.email.startsWith('zhang.wei'))!
    const none = clusterDisabled.parse(await json(await call('POST', path(withStaff), { user_ids: [staffOnly.id], reason: '同一出口批量注册' }, 'dis-3')))
    expect(none).toEqual({ disabled: 0, skipped: [{ user_id: staffOnly.id, reason: 'administrator' }] })
    expect((await clusters()).find((c) => c.key === withStaff.key)!.review).toBeNull()
  })

  it('orders switches by code and refuses what the database constraints refuse', async () => {
    const raw = await json(await call('GET', '/v1/switches'))
    const list = switchesResponse.parse(raw).switches
    expect(list).toHaveLength(19)
    expect(list.map((s) => s.code)).toEqual(['admin.writes', 'auth.registration', 'behavior.tracking', 'billing.checkout', 'marketing.giftcard.redeem', 'node.geosite_fetch', 'notify.defense_telegram', 'notify.email', 'release.admin.mcp', 'release.billing.node_shop', 'release.billing.onchain', 'release.billing.traffic_boost', 'release.reseller.gift_cards', 'release.security.insider_group', 'release.security.watch_groups', 'release.subscription.legacy_link', 'security.access_evidence', 'security.device_probe', 'security.ip_intel_fetch'])
    expect(list.find((s) => s.code === 'release.reseller.gift_cards')).toMatchObject({ enabled: false })
    // 00209：会留下用户行踪或出网的三项，新装是暂停的
    expect(list.filter((s) => s.code.startsWith('security.')).every((s) => !s.enabled && s.reason)).toBe(true)
    // 00206：域名分类数据下载种成开
    expect(list.find((s) => s.code === 'node.geosite_fetch')).toEqual({ code: 'node.geosite_fetch', enabled: true, reason: null, account_scoped: false, accounts: [] })
    // 00171：防御告警发 Telegram 种成关
    expect(list.find((s) => s.code === 'notify.defense_telegram')).toEqual({ code: 'notify.defense_telegram', enabled: false, reason: '缺省关闭，管理员确认后在后台打开', account_scoped: false, accounts: [] })
    // 00064 取消 essential：原始响应里也不该有这个键（zod 解析会丢掉多余的键，所以看 raw）
    expect(JSON.stringify(raw)).not.toContain('essential')
    // R102：三个没有代码读取的开关已从种子删除
    expect(list.some((s) => ['ops.bulk_export', 'ops.reports', 'node.autoscale'].includes(s.code))).toBe(false)
    // 00064：三个核心项没有代码读取，已删除
    expect(list.some((s) => ['auth.login', 'subscription.renewal', 'client.config_sync'].includes(s.code))).toBe(false)

    expect(await json(await call('POST', '/v1/switches/billing.checkout', { enabled: false, reason: '  ' }))).toMatchObject({ error: { code: 'conflict', message: '开关 billing.checkout 不允许该操作：关闭开关必须填写原因' } })
    expect((await call('POST', '/v1/switches/nope', { enabled: true, reason: '' })).status).toBe(404)
    expect((await call('POST', '/v1/switches/billing.checkout', { enabled: false, reason: '渠道故障', note: 1 })).status).toBe(400)

    expect(await json(await call('POST', '/v1/switches/billing.checkout', { enabled: false, reason: '渠道故障' }))).toEqual({ ok: true, enabled: false })
    expect(switchesResponse.parse(await json(await call('GET', '/v1/switches'))).switches.find((s) => s.code === 'billing.checkout')).toMatchObject({ enabled: false, reason: '渠道故障' })
    expect(await json(await call('POST', '/v1/switches/billing.checkout', { enabled: true, reason: '' }))).toEqual({ ok: true, enabled: true })
    expect(switchesResponse.parse(await json(await call('GET', '/v1/switches'))).switches.find((s) => s.code === 'billing.checkout')).toMatchObject({ enabled: true, reason: null })
    expect((await audit('?action=feature_switch.toggle')).events.slice(0, 2).map((e) => e.reason)).toEqual([null, '渠道故障'])
  })

  it('keeps release-switch account lists with the same rules and messages as Go', async () => {
    const one = async (code: string) => switchesResponse.parse(await json(await call('GET', '/v1/switches'))).switches.find((s) => s.code === code)!
    const scoped = (await switchesResponse.parse(await json(await call('GET', '/v1/switches'))).switches).filter((s) => s.account_scoped).map((s) => s.code)
    expect(scoped).toEqual(['release.billing.node_shop', 'release.billing.onchain', 'release.billing.traffic_boost', 'release.reseller.gift_cards'])
    // 种子：独立节点名单里一个正常账号、一个已停用的
    expect((await one('release.billing.node_shop')).accounts.map((a) => a.active)).toEqual([true, false])

    const add = (code: string, body: unknown) => call('POST', `/v1/switches/${code}/accounts`, body)
    const fieldOf = async (res: Response) => ((await json(res)).error as { fields?: Record<string, string> }).fields?.email
    expect(await fieldOf(await add('release.billing.onchain', { email: ' ' }))).toBe('必填')
    expect(await fieldOf(await add('release.billing.onchain', { email: 'nobody@example.test' }))).toBe('没有这个邮箱的账号')
    const suspended = userStore.find((u) => u.status === 'suspended')!.email
    expect(await fieldOf(await add('release.billing.onchain', { email: suspended }))).toBe('这个账号已停用或注销，不能加入')
    for (const code of ['release.subscription.legacy_link', 'billing.checkout']) {
      expect(await json(await add(code, { email: 'x@example.test' }))).toMatchObject({ error: { code: 'conflict', message: '这个开关只能全站开或关，不能按账号开放' } })
    }
    expect((await add('release.billing.onchain', { email: 'a@example.test', note: 1 })).status).toBe(400)

    const target = userStore.filter((u) => u.status === 'active')[3]!
    const added = await json(await add('release.billing.onchain', { email: target.email.toUpperCase() }))
    expect(added).toMatchObject({ code: 'release.billing.onchain', account_scoped: true, accounts: [{ user_id: target.id, email: target.email, active: true }] })
    // 重复加入不多一行、不多一条审计
    await add('release.billing.onchain', { email: target.email })
    expect((await one('release.billing.onchain')).accounts).toHaveLength(1)
    expect((await audit('?action=feature_switch.account_added')).events.filter((e) => e.occurred_at >= new Date(Date.now() - 60_000).toISOString())).toHaveLength(1)

    expect((await call('DELETE', `/v1/switches/release.billing.onchain/accounts/not-a-uuid`)).status).toBe(404)
    expect(await json(await call('DELETE', `/v1/switches/release.billing.onchain/accounts/${target.id}`))).toMatchObject({ accounts: [] })
    expect((await audit('?action=feature_switch.account_removed')).events.length).toBeGreaterThan(0)
  })
})
