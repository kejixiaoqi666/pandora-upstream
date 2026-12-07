import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { deliverableNodesInPool } from '../dev/mock/admin/nodes-rules'
import {
  planPoolsSchema,
  planResponseSchema,
  planSaveResponseSchema,
  plansSchema,
} from '../src/admin/screens/plans/schemas'
import { auditResponse } from '../src/admin/screens/security/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin plans (two-kind redesign)', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>

  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })

  afterAll(() => close(server))

  const STD = '9c0e1a2b-3333-4b00-8000-000000000001'
  const FAMILY = '9c0e1a2b-3333-4b00-8000-000000000003'

  const get = (path: string) => mockFetch(base, auth, 'GET', path)
  const send = (method: string, path: string, body?: unknown, key?: string) =>
    mockFetch(base, auth, method, path, body, key)
  const detailOf = async (id: string) =>
    planResponseSchema.parse(await (await get(`/v1/plans/${id}`)).json()).plan

  const poolIds = async () => {
    const res = (await (await get(`/v1/plans/${STD}/pools`)).json()) as {
      pools: Array<{ id: string; name: string; active_nodes: number; deliverable_nodes: number }>
    }
    return {
      live: res.pools.find((p) => p.active_nodes > 0 && p.deliverable_nodes > 0)!.id,
      empty: res.pools.find((p) => p.active_nodes === 0)!.id,
    }
  }

  // 1. 列表
  it('1. lists plans match schemas, seed order, counts, and filters', async () => {
    const res = await get('/v1/plans')
    expect(res.status).toBe(200)
    const list = plansSchema.parse(await res.json()).plans

    // 代码依次是 standard、pro、family、trial、enterprise-line、annual-once
    expect(list.map((p) => p.code)).toEqual([
      'standard',
      'pro',
      'family',
      'trial',
      'enterprise-line',
      'annual-once',
    ])

    // 标准版 active_subscriptions > 0、node_count > 0
    const std = list.find((p) => p.code === 'standard')!
    expect(std.active_subscriptions).toBeGreaterThan(0)
    expect(std.node_count).toBeGreaterThan(0)

    // 专业版 draft_version_id 非空
    const pro = list.find((p) => p.code === 'pro')!
    expect(pro.draft_version_id).not.toBeNull()

    // ?kind=one_time 只回两个一次性
    const oneTimeList = plansSchema.parse(await (await get('/v1/plans?kind=one_time')).json()).plans
    expect(oneTimeList.map((p) => p.code)).toEqual(['trial', 'annual-once'])

    // ?status=bogus 回 422 带 fields.status
    const badStatus = await get('/v1/plans?status=bogus')
    expect(badStatus.status).toBe(422)
    expect(await badStatus.json()).toMatchObject({
      error: { code: 'validation_failed', fields: { status: expect.any(String) } },
    })

    // ?q=PRO 命中专业版
    const qList = plansSchema.parse(await (await get('/v1/plans?q=PRO')).json()).plans
    expect(qList.map((p) => p.code)).toEqual(['pro'])
  })

  // 2. 详情
  it('2. detail responds with descending versions, archived prices, and deliverable_nodes', async () => {
    const d = await detailOf(STD)
    // 版本降序
    for (let i = 0; i < d.versions.length - 1; i++) {
      expect(d.versions[i]!.version).toBeGreaterThan(d.versions[i + 1]!.version)
    }

    // 标准版 prices 含一条 archived
    expect(d.prices.some((p) => p.status === 'archived')).toBe(true)

    // pools 接口里 deliverable_nodes === deliverableNodesInPool(id) 且 <= active_nodes
    const poolsRes = planPoolsSchema.parse(await (await get(`/v1/plans/${STD}/pools`)).json())
    expect(poolsRes.pools.length).toBeGreaterThan(0)
    for (const pool of poolsRes.pools) {
      expect(pool.deliverable_nodes).toBe(deliverableNodesInPool(pool.id))
      expect(pool.deliverable_nodes).toBeLessThanOrEqual(pool.active_nodes)
    }
  })

  // 3. 新建订阅套餐
  it('3. creates subscription plan, validation, publish gate, and autoCode', async () => {
    const { live, empty } = await poolIds()

    // 重新登录
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)

    // 名称空与价格为空 -> 422 键 name, prices
    const emptyFields = await send(
      'POST',
      '/v1/plans',
      { kind: 'subscription', name: '  ', prices: [] },
      'create-bad-fields',
    )
    expect(emptyFields.status).toBe(422)
    expect(await emptyFields.json()).toMatchObject({
      error: { fields: { name: expect.any(String), prices: expect.any(String) } },
    })

    // 绑一个没有在线节点的池且 publish: true -> 422 pool_ids，列表条数不变
    const listBefore = plansSchema.parse(await (await get('/v1/plans')).json()).plans.length
    const noNodeRes = await send(
      'POST',
      '/v1/plans',
      {
        kind: 'subscription',
        name: '标准版',
        prices: [{ billing_interval: 'month', interval_count: 1, unit_amount: 1900 }],
        pool_ids: [empty],
        publish: true,
      },
      'create-no-nodes',
    )
    expect(noNodeRes.status).toBe(422)
    expect(await noNodeRes.json()).toMatchObject({
      error: { fields: { pool_ids: '绑定池中至少需要一个可服务节点' } },
    })
    const listAfterNoNode = plansSchema.parse(await (await get('/v1/plans')).json()).plans.length
    expect(listAfterNoNode).toBe(listBefore)

    // 绑有节点的池 -> 201、status active、code 由名称生成（「标准版」重名得到 standard-2）
    const okReq = {
      kind: 'subscription',
      name: '标准版',
      prices: [
        { billing_interval: 'month', interval_count: 1, unit_amount: 1900 },
        { billing_interval: 'month', interval_count: 3, unit_amount: null }, // 跳过 null 档
      ],
      pool_ids: [live],
      publish: true,
    }
    const createdRes = await send('POST', '/v1/plans', okReq, 'create-ok-1')
    expect(createdRes.status).toBe(201)
    const createdData = planResponseSchema.parse(await createdRes.json()).plan
    expect(createdData.status).toBe('active')
    expect(createdData.code).toBe('standard-2')
    expect(createdData.prices).toHaveLength(1)
    expect(createdData.prices[0]!.unit_amount).toBe(1900)

    // 同键重放回同样结果
    const replayRes = await send('POST', '/v1/plans', okReq, 'create-ok-1')
    expect(replayRes.status).toBe(201)
    const replayData = planResponseSchema.parse(await replayRes.json()).plan
    expect(replayData.id).toBe(createdData.id)
  })

  // 4. 新建一次性套餐
  it('4. creates one_time plan: allow_renewal validation, validity_days', async () => {
    // allow_renewal: true -> 422 allow_renewal
    const badRenewal = await send(
      'POST',
      '/v1/plans',
      {
        kind: 'one_time',
        name: '一次性测试',
        unit_amount: 9900,
        validity_days: 30,
        allow_renewal: true,
      },
      'one-time-bad-renewal',
    )
    expect(badRenewal.status).toBe(422)
    expect(await badRenewal.json()).toMatchObject({
      error: { fields: { allow_renewal: '一次性套餐不能续费' } },
    })

    // 正常建成
    const okRes = await send(
      'POST',
      '/v1/plans',
      {
        kind: 'one_time',
        name: '一次性测试',
        unit_amount: 9900,
        validity_days: 30,
      },
      'one-time-ok',
    )
    expect(okRes.status).toBe(201)
    const plan = planResponseSchema.parse(await okRes.json()).plan
    expect(plan.kind).toBe('one_time')
    expect(plan.prices[0]!.validity_days).toBe(30)
    expect(plan.prices[0]!.unit_amount).toBe(9900)
  })

  // 详情 → 一次保存的完整请求体（同前端 editBody 的形状）
  type Detail = Awaited<ReturnType<typeof detailOf>>
  const bodyOf = (d: Detail, patch: Record<string, unknown> = {}) => {
    const active = d.prices.filter((p) => p.status === 'active')
    const priceKeys =
      d.kind === 'subscription'
        ? {
            prices: active.map((p) => ({
              billing_interval: p.billing_interval,
              interval_count: p.interval_count,
              unit_amount: p.unit_amount,
            })),
          }
        : { unit_amount: active[0]?.unit_amount ?? 100, validity_days: active[0]?.validity_days ?? null }
    return {
      expected_row_version: d.row_version,
      name: d.name,
      description: d.description,
      visibility: d.visibility,
      visible_group_ids: d.visible_group_ids,
      allow_new_purchase: d.allow_new_purchase,
      allow_renewal: d.allow_renewal,
      allow_upgrade: d.allow_upgrade,
      recommended: d.recommended,
      reset: d.reset,
      traffic_bytes: d.traffic_bytes,
      max_devices: d.max_devices,
      max_conns: d.max_conns,
      throttle_kbps: d.throttle_kbps,
      ...priceKeys,
      pool_ids: d.pool_ids,
      boosts: d.boosts,
      publish: false,
      update_existing: false,
      ...patch,
    }
  }
  const save = (id: string, body: unknown, key: string) => send('PUT', `/v1/plans/${id}`, body, key)
  const saved = async (res: Response) => planSaveResponseSchema.parse(await res.json())

  // 5. 一次保存：多余字段、只写变了的块、乐观锁
  it('5. save rejects unknown fields, bumps row_version per changed block, no-op keeps it, stale is 409', async () => {
    const d = await detailOf(STD)

    const badField = await save(STD, { ...bodyOf(d), extra_field: 123 }, 'save-unknown')
    expect(badField.status).toBe(400)

    const noop = await save(STD, bodyOf(d), 'save-noop')
    expect(noop.status).toBe(200)
    expect((await saved(noop)).plan.row_version).toBe(d.row_version)

    const ok = await save(STD, bodyOf(d, { name: '标准版新名', description: '新描述' }), 'save-rename')
    expect(ok.status).toBe(200)
    const out = await saved(ok)
    expect(out.plan.name).toBe('标准版新名')
    expect(out.plan.row_version).toBe(d.row_version + 1)
    expect(out.synced_subscriptions).toBe(0)

    const conflict = await save(STD, bodyOf(d, { name: '标准版再改' }), 'save-conflict')
    expect(conflict.status).toBe(409)
    expect(await conflict.json()).toMatchObject({
      error: { code: 'conflict', fields: { row_version: expect.stringMatching(/^current=\d+/) } },
    })
  })

  // 6. 价格：停售一档、两年三年档、在售至少一档、一次性不能带周期价
  it('6. save archives a tier, accepts 2- and 3-year tiers, keeps one active price, rejects tiers on one_time', async () => {
    let d = await detailOf(STD)
    const res = await save(
      STD,
      bodyOf(d, {
        prices: [
          { billing_interval: 'month', interval_count: 3, unit_amount: null },
          { billing_interval: 'year', interval_count: 2, unit_amount: 30000 },
          { billing_interval: 'year', interval_count: 3, unit_amount: 42000 },
        ],
      }),
      'save-prices',
    )
    expect(res.status).toBe(200)
    d = (await saved(res)).plan
    const active = d.prices.filter((p) => p.status === 'active')
    expect(active.some((p) => p.billing_interval === 'month' && p.interval_count === 3)).toBe(false)
    expect(active.find((p) => p.billing_interval === 'year' && p.interval_count === 3)!.unit_amount).toBe(42000)

    const family = await detailOf(FAMILY)
    const familyFail = await save(
      FAMILY,
      bodyOf(family, {
        prices: family.prices
          .filter((p) => p.status === 'active')
          .map((p) => ({ billing_interval: p.billing_interval, interval_count: p.interval_count, unit_amount: null })),
      }),
      'save-family-last-price',
    )
    expect(familyFail.status).toBe(422)
    expect(await familyFail.json()).toMatchObject({ error: { fields: { prices: '在售套餐至少保留一档价格' } } })

    const onceRes = await send('POST', '/v1/plans', { kind: 'one_time', name: '一次性保存', unit_amount: 500 }, 'save-once-create')
    const once = planResponseSchema.parse(await onceRes.json()).plan
    const onceBad = await save(
      once.id,
      { ...bodyOf(once), prices: [{ billing_interval: 'month', interval_count: 1, unit_amount: 100 }], update_existing: true },
      'save-once-bad',
    )
    expect(onceBad.status).toBe(422)
    expect(await onceBad.json()).toMatchObject({
      error: { fields: { prices: '一次性套餐只有一个价格，不能设周期价', update_existing: '只有订阅套餐能同步老用户' } },
    })
  })

  // 7. 用量：已上架的套餐改用量直接发新版本，并照 Go 记审计
  it('7. save on a published plan publishes the new usage at once and writes audit rows', async () => {
    const d = await detailOf(FAMILY)
    const before = d.version!
    const res = await save(
      FAMILY,
      bodyOf(d, { traffic_bytes: 280 * 1024 ** 3, max_devices: 3, throttle_kbps: 80_000 }),
      'save-usage-family',
    )
    expect(res.status).toBe(200)
    const plan = (await saved(res)).plan
    expect(plan.version).toBe(before + 1)
    expect(plan.draft_version_id).toBeNull()
    expect(plan.traffic_bytes).toBe(280 * 1024 ** 3)
    const current = plan.versions.find((v) => v.version === plan.version)!

    const publishAudit = auditResponse.parse(await (await get('/v1/audit?action=plan_version.publish&limit=200')).json())
    expect(publishAudit.events[0]).toMatchObject({
      action: 'plan_version.publish',
      resource_type: 'plan_version',
      resource_id: current.id,
      actor_kind: 'admin',
      actor_email: MOCK_ACCOUNTS.admin.email,
      outcome: 'success',
    })
    const usageAudit = auditResponse.parse(await (await get('/v1/audit?action=plan.usage_update&limit=200')).json())
    expect(usageAudit.events[0]).toMatchObject({ resource_id: FAMILY })
  })

  // 7a. 只改连接数上限也发新版本；0 回 422（和 Go 的 validateUsage 同文案）
  it('7a. max_conns alone is a usage change; 0 is rejected', async () => {
    const d = await detailOf(FAMILY)
    const bad = await save(FAMILY, bodyOf(d, { max_conns: 0 }), 'save-conns-zero')
    expect(bad.status).toBe(422)
    expect(await bad.json()).toMatchObject({ error: { fields: { max_conns: '必须为正整数；不限连接数请留空' } } })
    const res = await save(FAMILY, bodyOf(d, { max_conns: 128 }), 'save-conns-128')
    expect(res.status).toBe(200)
    const plan = (await saved(res)).plan
    expect(plan.version).toBe(d.version! + 1)
    expect(plan.max_conns).toBe(128)
    expect(plan.versions.find((v) => v.version === plan.version)!.max_conns).toBe(128)
  })

  // 7b. 还没上架的套餐：publish 上架；没上架不能同步老用户
  it('7b. save with publish puts a draft plan on sale; update_existing needs a published plan', async () => {
    const { live } = await poolIds()
    const createdRes = await send(
      'POST',
      '/v1/plans',
      { kind: 'subscription', name: '保存上架', prices: [{ billing_interval: 'month', interval_count: 1, unit_amount: 1000 }], pool_ids: [live] },
      'save-draft-create',
    )
    const draft = planResponseSchema.parse(await createdRes.json()).plan
    expect(draft.status).toBe('draft')

    const noSync = await save(draft.id, bodyOf(draft, { update_existing: true }), 'save-draft-sync')
    expect(noSync.status).toBe(422)
    expect(await noSync.json()).toMatchObject({ error: { fields: { update_existing: '套餐还没上架，没有老用户可同步' } } })

    const pub = await save(draft.id, bodyOf(draft, { publish: true }), 'save-draft-publish')
    expect(pub.status).toBe(200)
    const plan = (await saved(pub)).plan
    expect(plan.status).toBe('active')
    expect(plan.version).not.toBeNull()
    expect(plan.draft_version_id).toBeNull()
  })

  // 8. 流量重置
  it('8. save turns reset off with null and validates a positive price', async () => {
    let d = await detailOf(STD)
    const off = await save(STD, bodyOf(d, { reset: null }), 'save-reset-off')
    expect(off.status).toBe(200)
    d = (await saved(off)).plan
    expect(d.reset).toBeNull()

    const bad = await save(STD, bodyOf(d, { reset: { price: 0, limit: 10 } }), 'save-reset-bad')
    expect(bad.status).toBe(422)
    expect(await bad.json()).toMatchObject({ error: { fields: { 'reset.price': '必须大于 0' } } })
  })

  // 8b. 加油包
  it('8b. save replaces boosts sorted and validates them like Go', async () => {
    const GIB = 1024 ** 3
    let d = await detailOf(STD)
    const put = await save(
      STD,
      bodyOf(d, { boosts: [{ traffic_bytes: 50 * GIB, price: 3000 }, { traffic_bytes: 10 * GIB, price: 800 }] }),
      'save-boosts',
    )
    expect(put.status).toBe(200)
    d = (await saved(put)).plan
    expect(d.boosts).toEqual([
      { traffic_bytes: 10 * GIB, price: 800 },
      { traffic_bytes: 50 * GIB, price: 3000 },
    ])

    const bad = await save(STD, bodyOf(d, { boosts: [{ traffic_bytes: 1024, price: 0 }] }), 'save-boosts-bad')
    expect(bad.status).toBe(422)
    expect(await bad.json()).toMatchObject({
      error: { fields: { 'boosts.0.traffic_bytes': '流量为 1 GiB 到 10 TiB', 'boosts.0.price': '必须大于 0' } },
    })

    const clear = await save(STD, bodyOf(d, { boosts: [] }), 'save-boosts-clear')
    expect((await saved(clear)).plan.boosts).toEqual([])
  })

  // 9. 权限组
  it('9. save updates pools and GET pools shows the bound state', async () => {
    const d = await detailOf(STD)
    const { live } = await poolIds()
    const res = await save(STD, bodyOf(d, { pool_ids: [live] }), 'save-pools')
    expect(res.status).toBe(200)
    const poolsRes = planPoolsSchema.parse(await (await get(`/v1/plans/${STD}/pools`)).json())
    expect(poolsRes.pools.find((p) => p.id === live)!.bound).toBe(true)
  })

  // 10. 同步老用户
  it('10. update_existing returns the active subscription count and audits plan.sync_subscribers', async () => {
    const d = await detailOf(STD)
    const res = await save(STD, bodyOf(d, { update_existing: true }), 'save-sync')
    expect(res.status).toBe(200)
    const out = await saved(res)
    expect(out.synced_subscriptions).toBe(d.active_subscriptions)
    const audit = auditResponse.parse(await (await get('/v1/audit?action=plan.sync_subscribers&limit=200')).json())
    expect(audit.events[0]).toMatchObject({ resource_type: 'plan', resource_id: STD })
  })

  it('old block write routes are gone', async () => {
    const d = await detailOf(STD)
    for (const block of ['basic', 'reset', 'boosts', 'prices', 'pools', 'usage']) {
      const res = await send('PUT', `/v1/plans/${STD}/${block}`, { expected_row_version: d.row_version }, `gone-${block}`)
      expect(res.status, block).toBe(404)
    }
  })
})
