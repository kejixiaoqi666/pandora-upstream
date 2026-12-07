import { randomUUID } from 'node:crypto'
import type { Json, MockContext, MockModule, MockResult, MockRoute } from '../types.ts'
import { deliverableNodesInPool } from './nodes-rules.ts'
import { activeNodesInPool, pools } from './nodes-infra.ts'
import { recordAdminAudit } from './security-audit.ts'
import { activeSubscriptions } from './users.ts'
import {
  autoCode,
  poolProblems,
  prepareBasic,
  publishProblems,
  validateOneTime,
  validateReset,
  checkAmount,
  validateSales,
  validateTierChanges,
  validateTiers,
  validateUsage,
} from './plans-rules.ts'
import {
  currentOf,
  detail,
  draftOf,
  err,
  find,
  invalid,
  isInt,
  listRow,
  NOT_FOUND,
  plans,
  stale,
  str,
  unknownField,
  UUID,
  type Plan,
  type Price,
  type Version,
} from './plans-store.ts'
import { mockDate } from '../clock.ts'

// ---------------------------------------------------------------------------
// 辅助函数
// ---------------------------------------------------------------------------
function checkExpected(expected: unknown): Record<string, string> | null {
  if (!isInt(expected) || expected <= 0) {
    return { expected_row_version: '必须为正整数' }
  }
  return null
}

function lockEditablePlan(p: Plan, expected: number): MockResult | null {
  if (p.row_version !== expected) {
    return stale(p.row_version)
  }
  return null
}

function parseUUIDList(field: string, raw: unknown): { ids: string[]; error?: Record<string, string> } {
  if (raw === undefined || raw === null) return { ids: [] }
  if (!Array.isArray(raw) || raw.some((x) => typeof x !== 'string' || !UUID.test(x)) || new Set(raw).size !== raw.length) {
    return { ids: [], error: { [field]: '必须是无重复的 UUID 列表' } }
  }
  return { ids: raw as string[] }
}

/** 加油包档位校验（照 Go catalog/service/boosts.go 的 validateBoosts） */
function validateBoosts(kind: string, list: readonly Json[], fields: Record<string, string>) {
  if (list.length > 0 && kind !== 'subscription') {
    fields.boosts = '只有订阅套餐能设流量加油包'
    return
  }
  if (list.length > 6) {
    fields.boosts = '最多 6 档'
    return
  }
  const seen = new Set<number>()
  list.forEach((x, i) => {
    const bytes = Number(x.traffic_bytes)
    if (!Number.isInteger(bytes) || bytes < 1024 ** 3 || bytes > 10 * 1024 ** 4) fields[`boosts.${i}.traffic_bytes`] = '流量为 1 GiB 到 10 TiB'
    else if (seen.has(bytes)) fields[`boosts.${i}.traffic_bytes`] = '这一档流量重复了'
    seen.add(bytes)
    checkAmount(`boosts.${i}.price`, x.price, true, fields)
  })
}

async function withPlan(
  ctx: MockContext,
  scope: string,
  run: (p: Plan, body: Json) => MockResult | Promise<MockResult>,
): Promise<void> {
  const body = await ctx.body()
  if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
  await ctx.idempotent(scope, () => {
    const id = ctx.params.id ?? ''
    if (!UUID.test(id)) return NOT_FOUND
    const p = find(id)
    if (!p) return NOT_FOUND
    return run(p, body)
  })
}

// ---------------------------------------------------------------------------
// 路由定义
// ---------------------------------------------------------------------------
const routes: Record<string, MockRoute> = {
  // 1. GET /v1/plans
  'GET /v1/plans': (ctx) => {
    const kind = ctx.query.get('kind') ?? ''
    const status = ctx.query.get('status') ?? ''
    const q = (ctx.query.get('q') ?? '').trim()

    const fields: Record<string, string> = {}
    if (kind !== '' && kind !== 'subscription' && kind !== 'one_time') {
      fields.kind = '不支持的套餐类型'
    }
    if (status !== '' && status !== 'draft' && status !== 'active') {
      fields.status = '不支持的套餐状态'
    }
    if ([...q].length > 100) {
      fields.q = '最多 100 个字符'
    }
    if (Object.keys(fields).length > 0) {
      return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
    }

    const qLower = q.toLowerCase()
    const rows = [...plans]
      .filter((p) => {
        if (kind && p.kind !== kind) return false
        if (status && p.status !== status) return false
        if (qLower && !p.name.toLowerCase().includes(qLower) && !p.code.toLowerCase().includes(qLower)) return false
        return true
      })
      .map(listRow)

    ctx.send(200, { plans: rows })
  },

  // 13. GET /v1/plans/:id/pools（字面段在通用写接口之前）
  'GET /v1/plans/:id/pools': (ctx) => {
    const id = ctx.params.id ?? ''
    if (!UUID.test(id)) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
    const p = find(id)
    if (!p) return ctx.fail(404, 'not_found', '资源不存在或无权访问')

    const boundSet = new Set(p.pool_ids)
    const activePools = pools
      .filter((x) => x.status !== 'disabled')
      .map((x) => ({
        id: x.id,
        name: x.name,
        active_nodes: activeNodesInPool(x.id),
        deliverable_nodes: deliverableNodesInPool(x.id),
        bound: boundSet.has(x.id),
      }))

    ctx.send(200, { pools: activePools })
  },

  // PUT /v1/plans/order：全部套餐 id 按新顺序排好，整表重排（数组顺序就是展示顺序）
  'PUT /v1/plans/order': async (ctx) => {
    const body = await ctx.body()
    if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
    await ctx.idempotent('catalog_plan_order', () => {
      const { ids, error } = parseUUIDList('ids', body.ids)
      if (error) return invalid(error)
      if (ids.length === 0) return invalid({ ids: '至少要有一个套餐' })
      const known = new Set(plans.map((p) => p.id))
      if (ids.length !== known.size || ids.some((id) => !known.has(id))) return err(409, 'conflict', '套餐列表已变化，请刷新后再调整顺序')
      const byId = new Map(plans.map((p) => [p.id, p]))
      plans.splice(0, plans.length, ...ids.map((id) => byId.get(id)!))
      recordAdminAudit(ctx, { action: 'plan.order', resource_type: 'plan_set', resource_id: null })
      return { status: 200, body: { ok: true, updated: ids.length } }
    })
  },

  // DELETE /v1/plans/:id：没用过的物理删除（purge），用过的转为已删除（soft）。假后端没有订阅、订单的引用关系，
  // 简化成草稿或隐藏的算没用过；也没有「已删除」筛选（页面批次补），两种都从列表里拿掉
  'DELETE /v1/plans/:id': async (ctx) => {
    const id = ctx.params.id ?? ''
    if (!UUID.test(id)) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
    await ctx.idempotent('catalog_plan_delete', () => {
      const p = find(id)
      if (!p) return err(404, 'not_found', '资源不存在或无权访问')
      const mode = p.status === 'draft' || p.visibility === 'hidden' ? 'purge' : 'soft'
      plans.splice(plans.indexOf(p), 1)
      recordAdminAudit(ctx, { action: 'plan.delete', resource_type: 'plan', resource_id: id })
      return { status: 200, body: { deleted: true, mode } }
    })
  },

  // 2. GET /v1/plans/:id
  'GET /v1/plans/:id': (ctx) => {
    const id = ctx.params.id ?? ''
    if (!UUID.test(id)) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
    const p = find(id)
    if (!p) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
    ctx.send(200, { plan: detail(p) })
  },

  // 3. POST /v1/plans
  'POST /v1/plans': async (ctx) => {
    const body = await ctx.body()
    if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')

    await ctx.idempotent('catalog_plan_create', () => {
      const bad = unknownField(body, [
        'kind',
        'traffic_reset',
        'name',
        'description',
        'prices',
        'unit_amount',
        'validity_days',
        'traffic_bytes',
        'max_devices',
        'max_conns',
        'throttle_kbps',
        'pool_ids',
        'reset',
        'visibility',
        'visible_group_ids',
        'allow_new_purchase',
        'allow_renewal',
        'allow_upgrade',
        'recommended',
        'publish',
      ])
      if (bad) return bad

      const kind = str(body.kind)
      const fields: Record<string, string> = {}

      // 缺省或空串按随计费周期；按月重置只给订阅套餐（Go validateTrafficReset）
      const trafficReset = body.traffic_reset === undefined || body.traffic_reset === '' ? 'cycle' : str(body.traffic_reset)
      if (trafficReset !== 'cycle' && trafficReset !== 'month') {
        fields.traffic_reset = '流量清零方式只能是随计费周期或每月重置'
      } else if (trafficReset === 'month' && kind !== 'subscription') {
        fields.traffic_reset = '只有订阅套餐能选每月重置'
      }

      // 类型与价格校验
      let tiersToCreate: Array<{ billing_interval: 'month' | 'year'; interval_count: number; unit_amount: number }> = []
      let oneTimeToCreate: { unit_amount: number; validity_days: number | null } | null = null

      if (kind === 'subscription') {
        const rawTiers = Array.isArray(body.prices) ? (body.prices as Json[]) : []
        const validTiers = rawTiers.filter((t) => t?.unit_amount !== null && t?.unit_amount !== undefined)
        validateTiers(validTiers, fields)
        if (body.unit_amount !== undefined && body.unit_amount !== null) {
          fields.unit_amount = '订阅套餐按周期定价，不能设一次性价格'
        }
        tiersToCreate = validTiers.map((t) => ({
          billing_interval: str(t.billing_interval) as 'month' | 'year',
          interval_count: Number(t.interval_count),
          unit_amount: Number(t.unit_amount),
        }))
      } else if (kind === 'one_time') {
        if (body.unit_amount === undefined || body.unit_amount === null) {
          fields.unit_amount = '一次性套餐必须设价格'
        } else {
          validateOneTime(body, fields)
          oneTimeToCreate = {
            unit_amount: Number(body.unit_amount),
            validity_days: (body.validity_days as number | null) ?? null,
          }
        }
        if (Array.isArray(body.prices) && (body.prices as unknown[]).length > 0) {
          fields.prices = '一次性套餐只有一个价格，不能设周期价'
        }
      } else {
        fields.kind = '套餐类型只能是订阅套餐或一次性套餐'
      }

      const basic = prepareBasic(body.name, body.description, fields)
      validateUsage(body, fields)

      const parsedPools = parseUUIDList('pool_ids', body.pool_ids)
      if (parsedPools.error) {
        Object.assign(fields, parsedPools.error)
      } else {
        const poolErr = poolProblems(parsedPools.ids)
        if (poolErr) fields.pool_ids = poolErr
      }

      if (body.reset !== undefined && body.reset !== null) {
        if (typeof body.reset !== 'object' || Array.isArray(body.reset)) {
          fields.reset = '必须为对象'
        } else {
          const r = body.reset as Json
          validateReset(r.price, r.limit, fields)
        }
      }

      const parsedGroups = parseUUIDList('visible_group_ids', body.visible_group_ids)
      if (parsedGroups.error) {
        Object.assign(fields, parsedGroups.error)
      }

      // planCreateFrom 的 allow_* 缺省处理
      const allowNewPurchase = body.allow_new_purchase === undefined ? true : Boolean(body.allow_new_purchase)
      const allowUpgrade = body.allow_upgrade === undefined ? true : Boolean(body.allow_upgrade)
      const allowRenewal = body.allow_renewal !== undefined ? Boolean(body.allow_renewal) : kind === 'subscription'

      const salesInput = {
        visibility: body.visibility,
        visible_group_ids: parsedGroups.ids,
        allow_new_purchase: allowNewPurchase,
        allow_renewal: allowRenewal,
        allow_upgrade: allowUpgrade,
        recommended: Boolean(body.recommended),
      }
      validateSales(kind, salesInput, fields)

      if (Object.keys(fields).length > 0) {
        return invalid(fields)
      }

      // 发布前置检查（publish: true 时失败回 422 且什么都不留）
      const willPublish = body.publish === true
      const pricesForCheck: Price[] = []
      const nowStr = mockDate().toISOString()

      if (kind === 'subscription') {
        tiersToCreate.forEach((t) => {
          pricesForCheck.push({
            id: randomUUID(),
            billing_interval: t.billing_interval,
            interval_count: t.interval_count,
            unit_amount: t.unit_amount,
            validity_days: null,
            status: 'active',
            created_at: nowStr,
          })
        })
      } else if (oneTimeToCreate) {
        pricesForCheck.push({
          id: randomUUID(),
          billing_interval: 'one_time',
          interval_count: 1,
          unit_amount: oneTimeToCreate.unit_amount,
          validity_days: oneTimeToCreate.validity_days,
          status: 'active',
          created_at: nowStr,
        })
      }

      if (willPublish) {
        const pubProb = publishProblems({ prices: pricesForCheck, pool_ids: parsedPools.ids })
        if (pubProb) {
          return invalid(pubProb)
        }
      }

      // 生成 code 并建 plan
      const allCodes = plans.map((p) => p.code)
      const code = autoCode(basic.name, allCodes)
      const planId = randomUUID()
      const versionId = randomUUID()

      const v1: Version = {
        id: versionId,
        version: 1,
        status: willPublish ? 'published' : 'draft',
        published_at: willPublish ? nowStr : null,
        traffic_bytes: (body.traffic_bytes as number | null) ?? null,
        max_devices: (body.max_devices as number | null) ?? null,
        max_conns: (body.max_conns as number | null) ?? null,
        throttle_kbps: (body.throttle_kbps as number | null) ?? null,
        created_by_email: ctx.user.email,
        created_at: nowStr,
      }

      let resetPrice: number | null = null
      let resetLimit: number | null = null
      if (body.reset !== undefined && body.reset !== null) {
        const r = body.reset as Json
        resetPrice = Number(r.price)
        resetLimit = (r.limit as number | null) ?? null
      }

      const newPlan: Plan = {
        id: planId,
        row_version: 1,
        code,
        name: basic.name,
        description: basic.description,
        kind: kind as 'subscription' | 'one_time',
        traffic_reset: trafficReset as 'cycle' | 'month',
        status: willPublish ? 'active' : 'draft',
        visibility: (salesInput.visibility as 'public' | 'authenticated' | 'group' | 'hidden') || 'public',
        visible_group_ids: salesInput.visible_group_ids,
        allow_new_purchase: salesInput.allow_new_purchase,
        allow_renewal: salesInput.allow_renewal,
        allow_upgrade: salesInput.allow_upgrade,
        recommended: salesInput.recommended,
        reset_price: resetPrice,
        reset_limit: resetLimit,
        boosts: [],
        current_version_id: willPublish ? versionId : null,
        pool_ids: parsedPools.ids,
        versions: [v1],
        prices: pricesForCheck,
        created_at: nowStr,
      }

      plans.push(newPlan)
      recordAdminAudit(ctx, { action: 'plan.create', resource_type: 'plan', resource_id: planId })
      if (willPublish) {
        recordAdminAudit(ctx, { action: 'plan_version.publish', resource_type: 'plan_version', resource_id: versionId })
      }
      return { status: 201, body: { plan: detail(newPlan) } }
    })
  },

  // 5. PUT /v1/plans/:id/sales
  'PUT /v1/plans/:id/sales': async (ctx) => {
    await withPlan(ctx, 'catalog_plan_sales', (p, b) => {
      const bad = unknownField(b, [
        'expected_row_version',
        'visibility',
        'visible_group_ids',
        'allow_new_purchase',
        'allow_renewal',
        'allow_upgrade',
        'recommended',
      ])
      if (bad) return bad
      const expErr = checkExpected(b.expected_row_version)
      if (expErr) return invalid(expErr)
      const lockErr = lockEditablePlan(p, b.expected_row_version as number)
      if (lockErr) return lockErr

      const fields: Record<string, string> = {}
      const parsedGroups = parseUUIDList('visible_group_ids', b.visible_group_ids)
      if (parsedGroups.error) Object.assign(fields, parsedGroups.error)

      const salesInput = {
        visibility: b.visibility,
        visible_group_ids: parsedGroups.ids,
        allow_new_purchase: Boolean(b.allow_new_purchase),
        allow_renewal: Boolean(b.allow_renewal),
        allow_upgrade: Boolean(b.allow_upgrade),
        recommended: Boolean(b.recommended),
      }
      validateSales(p.kind, salesInput, fields)
      if (Object.keys(fields).length > 0) return invalid(fields)

      p.visibility = (salesInput.visibility as 'public' | 'authenticated' | 'group' | 'hidden') || 'public'
      p.visible_group_ids = p.visibility === 'group' ? salesInput.visible_group_ids : []
      p.allow_new_purchase = salesInput.allow_new_purchase
      p.allow_renewal = salesInput.allow_renewal
      p.allow_upgrade = salesInput.allow_upgrade
      p.recommended = salesInput.recommended
      p.row_version += 1
      recordAdminAudit(ctx, { action: 'plan.sales_update', resource_type: 'plan', resource_id: p.id })
      return { status: 200, body: { plan: detail(p) } }
    })
  },

  // PUT /v1/plans/:id：详情一张表单一次保存（照 Go catalog/service/plan_save.go）。
  // 先全部校验，回 4xx 前不动数据；各块与现值比，只写变了的块，每块 row_version 加一；
  // 用量变了直接发新版本；publish 只对还没上架的套餐有效；update_existing 只给订阅套餐，
  // 假后端只回在用订阅数（不改用户的流量行，Go 那边由 subscription.SyncPlanVersion 切）。
  'PUT /v1/plans/:id': async (ctx) => {
    await withPlan(ctx, 'catalog_plan_save', (p, b) => {
      const bad = unknownField(b, [
        'expected_row_version',
        'name',
        'description',
        'visibility',
        'visible_group_ids',
        'allow_new_purchase',
        'allow_renewal',
        'allow_upgrade',
        'recommended',
        'reset',
        'traffic_bytes',
        'max_devices',
        'max_conns',
        'throttle_kbps',
        'prices',
        'unit_amount',
        'validity_days',
        'pool_ids',
        'boosts',
        'publish',
        'update_existing',
      ])
      if (bad) return bad
      const expErr = checkExpected(b.expected_row_version)
      if (expErr) return invalid(expErr)

      const fields: Record<string, string> = {}
      const groups = parseUUIDList('visible_group_ids', b.visible_group_ids)
      if (groups.error) return invalid(groups.error)
      const poolList = parseUUIDList('pool_ids', b.pool_ids)
      if (poolList.error) return invalid(poolList.error)

      const basic = prepareBasic(b.name, b.description, fields)
      validateUsage(b, fields)
      const poolErr = poolProblems(poolList.ids)
      if (poolErr) fields.pool_ids = poolErr
      const reset = b.reset === null || b.reset === undefined ? null : (b.reset as Json)
      if (reset) validateReset(reset.price, reset.limit, fields)

      const lockErr = lockEditablePlan(p, b.expected_row_version as number)
      if (lockErr) return lockErr

      const sales = {
        visibility: b.visibility,
        visible_group_ids: groups.ids,
        allow_new_purchase: Boolean(b.allow_new_purchase),
        allow_renewal: Boolean(b.allow_renewal),
        allow_upgrade: Boolean(b.allow_upgrade),
        recommended: Boolean(b.recommended),
      }
      validateSales(p.kind, sales, fields)
      const tiers = Array.isArray(b.prices) ? (b.prices as Json[]) : []
      const hasOnce = b.unit_amount !== undefined && b.unit_amount !== null
      if (p.kind === 'subscription') {
        if (hasOnce) fields.unit_amount = '订阅套餐按周期定价，不能设一次性价格'
        validateTierChanges(tiers, fields)
      } else {
        if (tiers.length > 0) fields.prices = '一次性套餐只有一个价格，不能设周期价'
        if (!hasOnce) fields.unit_amount = '一次性套餐必须设价格'
        else validateOneTime(b, fields)
      }
      const boostList = Array.isArray(b.boosts) ? (b.boosts as Json[]) : []
      validateBoosts(p.kind, boostList, fields)
      if (b.update_existing === true && p.kind !== 'subscription') fields.update_existing = '只有订阅套餐能同步老用户'
      if (Object.keys(fields).length > 0) return invalid(fields)

      // 价格在副本上算：在售套餐至少留一档
      const nowStr = mockDate().toISOString()
      const nextPrices = p.prices.map((x) => ({ ...x }))
      let priceChanges = 0
      if (p.kind === 'subscription') {
        for (const t of tiers) {
          const bi = str(t.billing_interval)
          const ic = Number(t.interval_count)
          const old = nextPrices.find((x) => x.status === 'active' && x.billing_interval === bi && x.interval_count === ic)
          if (t.unit_amount === null || t.unit_amount === undefined) {
            if (old) {
              old.status = 'archived'
              priceChanges++
            }
            continue
          }
          const amt = Number(t.unit_amount)
          if (old && old.unit_amount === amt) continue
          if (old) old.status = 'archived'
          nextPrices.unshift({ id: randomUUID(), billing_interval: bi as Price['billing_interval'], interval_count: ic, unit_amount: amt, validity_days: null, status: 'active', created_at: nowStr })
          priceChanges++
        }
      } else {
        const amt = Number(b.unit_amount)
        const vd = (b.validity_days as number | null) ?? null
        const old = nextPrices.find((x) => x.status === 'active' && x.billing_interval === 'one_time')
        if (!(old && old.unit_amount === amt && old.validity_days === vd)) {
          if (old) old.status = 'archived'
          nextPrices.unshift({ id: randomUUID(), billing_interval: 'one_time', interval_count: 1, unit_amount: amt, validity_days: vd, status: 'active', created_at: nowStr })
          priceChanges++
        }
      }
      if (p.status === 'active' && !nextPrices.some((x) => x.status === 'active')) return invalid({ prices: '在售套餐至少保留一档价格' })

      const usageSrc = draftOf(p) ?? currentOf(p)
      const usage = {
        traffic_bytes: (b.traffic_bytes as number | null) ?? null,
        max_devices: (b.max_devices as number | null) ?? null,
        max_conns: (b.max_conns as number | null) ?? null,
        throttle_kbps: (b.throttle_kbps as number | null) ?? null,
      }
      const usageChanged =
        !usageSrc || usageSrc.traffic_bytes !== usage.traffic_bytes || usageSrc.max_devices !== usage.max_devices || usageSrc.max_conns !== usage.max_conns || usageSrc.throttle_kbps !== usage.throttle_kbps
      const willPublish = b.publish === true && p.current_version_id === null
      if (willPublish) {
        if (!usageChanged && !draftOf(p)) return err(409, 'conflict', '套餐没有可发布的草稿版本')
        const pubErr = publishProblems({ prices: nextPrices, pool_ids: poolList.ids })
        if (pubErr) return invalid(pubErr)
      }
      if (b.update_existing === true && p.current_version_id === null && !willPublish) {
        return invalid({ update_existing: '套餐还没上架，没有老用户可同步' })
      }

      // —— 校验全部通过，开始写 ——
      const audit = (action: string, resourceType = 'plan', resourceId = p.id) => recordAdminAudit(ctx, { action, resource_type: resourceType, resource_id: resourceId })
      if (basic.name !== p.name || basic.description !== p.description) {
        p.name = basic.name
        p.description = basic.description
        p.row_version += 1
        audit('plan.update')
      }
      const vis = (str(sales.visibility) || 'public') as Plan['visibility']
      const nextGroups = vis === 'group' ? sales.visible_group_ids : []
      if (
        vis !== p.visibility ||
        [...nextGroups].sort().join() !== [...p.visible_group_ids].sort().join() ||
        sales.allow_new_purchase !== p.allow_new_purchase ||
        sales.allow_renewal !== p.allow_renewal ||
        sales.allow_upgrade !== p.allow_upgrade ||
        sales.recommended !== p.recommended
      ) {
        Object.assign(p, { visibility: vis, visible_group_ids: nextGroups, allow_new_purchase: sales.allow_new_purchase, allow_renewal: sales.allow_renewal, allow_upgrade: sales.allow_upgrade, recommended: sales.recommended })
        p.row_version += 1
        audit('plan.sales_update')
      }
      const nextResetPrice = reset ? Number(reset.price) : null
      const nextResetLimit = reset ? ((reset.limit as number | null) ?? null) : null
      if (nextResetPrice !== p.reset_price || nextResetLimit !== p.reset_limit) {
        p.reset_price = nextResetPrice
        p.reset_limit = nextResetLimit
        p.row_version += 1
        audit('plan.reset_update')
      }
      const nextBoosts = boostList.map((x) => ({ traffic_bytes: Number(x.traffic_bytes), price: Number(x.price) })).sort((a, c) => a.traffic_bytes - c.traffic_bytes)
      const boostKey = (list: ReadonlyArray<{ traffic_bytes: number; price: number }>) => JSON.stringify([...list].sort((a, c) => a.traffic_bytes - c.traffic_bytes))
      if (boostKey(nextBoosts) !== boostKey(p.boosts)) {
        p.boosts = nextBoosts
        p.row_version += 1
        audit('plan.boosts_update')
      }
      if (priceChanges > 0) {
        p.prices = nextPrices
        p.row_version += 1
        audit('plan.prices_update')
      }
      if ([...poolList.ids].sort().join() !== [...p.pool_ids].sort().join()) {
        p.pool_ids = poolList.ids
        p.row_version += 1
        audit('plan.pools_update')
      }
      const publish = (v: Version) => {
        v.status = 'published'
        v.published_at = mockDate().toISOString()
        p.current_version_id = v.id
        if (p.status === 'draft') p.status = 'active'
        p.row_version += 1
        audit('plan_version.publish', 'plan_version', v.id)
      }
      if (usageChanged) {
        let draft = draftOf(p)
        if (draft) Object.assign(draft, usage)
        else {
          draft = { id: randomUUID(), version: Math.max(0, ...p.versions.map((v) => v.version)) + 1, status: 'draft', published_at: null, ...usage, created_by_email: ctx.user.email, created_at: nowStr }
          p.versions.unshift(draft)
        }
        p.row_version += 1
        audit('plan.usage_update')
        // 已上架的套餐改用量直接发新版本
        if (p.current_version_id !== null) publish(draft)
      }
      if (willPublish) {
        const draft = draftOf(p)
        if (draft) publish(draft)
      }
      let synced = 0
      if (b.update_existing === true) {
        synced = activeSubscriptions(p.id)
        audit('plan.sync_subscribers')
      }
      return { status: 200, body: { plan: detail(p), synced_subscriptions: synced } }
    })
  },
}

const plans_: MockModule = { routes }
export { plans_ as plans }
