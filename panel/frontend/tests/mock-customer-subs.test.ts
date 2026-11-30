import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { subscriptionsSchema } from '../src/customer/subscription-schema'
import { renameSchema } from '../src/customer/screens/subs/schemas'
import { giftCardSchema } from '../src/customer/screens/wallet/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 设计稿 2.5 / 2.7 / 2.8 / 2.9：订阅列表新字段、改名、按份换新链接、礼品卡落点、流量包转移、原型场景
describe('mock api · customer subscriptions (purchase model)', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  let n = 0
  const call = (method: string, path: string, body?: unknown, idem = false) => mockFetch(base, auth, method, path, body, idem ? `s-${++n}` : undefined)
  const scenario = async (name: string) => expect((await call('POST', '/v1/__mock/customer-scenario', { name })).status).toBe(200)
  const subs = async () => subscriptionsSchema.parse(await (await call('GET', '/v1/me/subscriptions')).json())

  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.customer)).access_token)
  })
  afterAll(() => close(server))

  it('列表带备注名、配置名、续到哪天；送的流量在 bonus_bytes，顶层只有 subscriptions', async () => {
    await scenario('proto-s2')
    const list = await subs()
    expect(Object.keys(list)).toEqual(['subscriptions'])
    expect(list.subscriptions.map((s) => [s.label, s.client_name, s.changeable])).toEqual([
      ['我的', '我的', true],
      ['妈妈的 iPad', '妈妈的 iPad', true],
    ])
    expect(list.subscriptions.every((s) => s.renew_until !== null)).toBe(true)
    await scenario('default')
    const [pro] = (await subs()).subscriptions
    // 默认场景第一份送了 20G：剩余 = 上限 + 送的 − 已用，配额行也带 bonus_bytes
    expect([pro!.plan_kind, pro!.bonus_bytes, pro!.quotas[0]!.bonus_bytes]).toEqual(['subscription', 20 * 1024 ** 3, 20 * 1024 ** 3])
    expect(pro!.quotas[0]!.remaining).toBe(pro!.traffic_limit! + pro!.bonus_bytes - pro!.traffic_used)
  })

  it('改名：同一用户下不分大小写唯一（409），超长 422，空串清除', async () => {
    await scenario('proto-s2')
    const [mine, mom] = (await subs()).subscriptions
    expect((await call('PATCH', `/v1/me/subscriptions/${mom!.id}`, { label: '我的' })).status).toBe(409)
    expect((await call('PATCH', `/v1/me/subscriptions/${mom!.id}`, { label: '一二三四五六七八九十一二三四五六七' })).status).toBe(422)
    const ok = renameSchema.parse(await (await call('PATCH', `/v1/me/subscriptions/${mom!.id}`, { label: ' 妈妈 ' })).json())
    expect(ok).toEqual({ label: '妈妈', client_name: '妈妈' })
    expect(renameSchema.parse(await (await call('PATCH', `/v1/me/subscriptions/${mine!.id}`, { label: null })).json())).toEqual({ label: null, client_name: 'Pandora · 标准版' })
  })

  it('换新链接按份限频：换了 A 马上换 B 可以，10 分钟内再换 A 回 429 并写剩余分钟', async () => {
    await scenario('proto-s6')
    const [a, b] = (await subs()).subscriptions
    expect((await call('POST', `/v1/me/subscriptions/${a!.id}/rotate`)).status).toBe(200)
    expect((await call('POST', `/v1/me/subscriptions/${b!.id}/rotate`)).status).toBe(200)
    const again = await call('POST', `/v1/me/subscriptions/${a!.id}/rotate`)
    expect(again.status).toBe(429)
    expect(((await again.json()) as { error: { message: string } }).error.message).toMatch(/^操作太频繁，请 \d+ 分钟后再试$/)
  })

  it('礼品卡落点：同款卡预选同款（S5b），不同款卡不预选；choice 不在选项里回 422 且卡没被用掉', async () => {
    await scenario('proto-s5b')
    const preview = async (code: string) => giftCardSchema.parse(((await (await call('POST', '/v1/gift-cards/preview', { code })).json()) as { card: unknown }).card)
    const std = await preview('A7K2-STD1-M9QX')
    expect(std.placement?.options.map((o) => [o.kind, o.badge ?? ''])).toEqual([
      ['renew', 'same_plan'],
      ['new', ''],
      ['change', ''],
    ])
    expect(std.placement?.default_key).toBe(std.placement?.options[0]?.key)
    const pro = await preview('B3P8-PRO1-W4RT')
    expect(pro.placement?.default_key).toBe('')
    const days = await preview('C5D3-D030-H8NE')
    expect(days.placement?.options[0]).toMatchObject({ kind: 'extend_days', badge: 'soonest_expiry', label: '妈妈的 iPad' })
    expect((await preview('GC-0923-H2K9-7QPA')).placement).toBeNull()
    const stale = await call('POST', '/v1/gift-cards/redeem', { code: 'B3P8-PRO1-W4RT', choice: { kind: 'renew', subscription_id: 'nope' } }, true)
    expect(stale.status).toBe(422)
    const none = await call('POST', '/v1/gift-cards/redeem', { code: 'B3P8-PRO1-W4RT' }, true)
    expect(none.status).toBe(422)
    const ok = await call('POST', '/v1/gift-cards/redeem', { code: 'B3P8-PRO1-W4RT', choice: { kind: 'new' } }, true)
    expect(ok.status).toBe(200)
    expect((await subs()).subscriptions).toHaveLength(3)
  })

  it('每一份不带已删的字段（流量包、币种、配额重置方式），与 Go 的 mySubscriptionResponse 一致', async () => {
    for (const s of ['default', 'multi', 'proto-s2'] as const) {
      await scenario(s)
      const raw = (await (await call('GET', '/v1/me/subscriptions')).json()) as { subscriptions: Array<Record<string, unknown>> }
      expect(raw.subscriptions.length).toBeGreaterThan(0)
      for (const sub of raw.subscriptions) {
        for (const gone of ['legacy_movable_pack_bytes', 'pack_remaining_bytes', 'currency', 'quota_reset_strategy']) expect(Object.keys(sub)).not.toContain(gone)
      }
    }
  })

  it('原型场景入口：切场景并跳到起始页', async () => {
    const res = await fetch(`${base}/v1/__mock/proto?s=proto-s5a`, { redirect: 'manual' })
    expect(res.status).toBe(302)
    expect(res.headers.get('location')).toBe('/#/wallet/redeem')
    expect((await fetch(`${base}/v1/__mock/proto?s=default`, { redirect: 'manual' })).status).toBe(422)
  })

  it('proto-s9：改了用量的那份带 next_usage，试用那份 is_trial；其余场景 next_usage 为 null、is_trial 为 false', async () => {
    const GIB = 1024 ** 3
    await scenario('proto-s9')
    const list = await subs()
    const mine = list.subscriptions.find((s) => s.label === '我的')
    const trial = list.subscriptions.find((s) => s.label === '备用机')
    expect(mine).toBeDefined()
    expect(trial).toBeDefined()
    expect(mine!.usage).toEqual({ traffic_bytes: 50 * GIB, device_limit: 2, throttle_kbps: null })
    expect(mine!.next_usage).toEqual({ traffic_bytes: 100 * GIB, device_limit: 3, throttle_kbps: null })
    expect(mine!.is_trial).toBe(false)
    expect(trial!.is_trial).toBe(true)
    expect(trial!.next_usage).toBeNull()
    await scenario('default')
    for (const s of (await subs()).subscriptions) {
      expect(s.next_usage).toBeNull()
      expect(s.is_trial).toBe(false)
    }
  })
})
