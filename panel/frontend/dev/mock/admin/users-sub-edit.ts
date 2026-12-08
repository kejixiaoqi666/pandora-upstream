import type { MockRoute } from '../types.ts'
import type { Sub, User } from './users.ts'
import { mockNow } from '../clock.ts'

const QUOTA_MAX_BYTES = 10 * 1024 ** 4
const VALID_PERIODS = new Set(['total', 'cycle', 'day', 'month'])
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

/** 原因选填（11-10 起）：缺省或空串都行，给了最多 500 字 */
function reasonProblem(v: unknown): string | null {
  if (v === undefined) return null
  if (typeof v !== 'string' || [...v.trim()].length > 500) return '原因最多 500 个字'
  return null
}

function findSub(users: User[], subId: string | undefined): { user: User; sub: Sub } | null {
  if (!subId) return null
  for (const user of users) {
    const sub = user.subs.find((s) => s.id === subId)
    if (sub) return { user, sub }
  }
  return null
}

// ---------------------------------------------------------------------------
// 后台改单份订阅的流量上限（与 subscription handler/admin_edit.go 同形）
// ---------------------------------------------------------------------------
export function subEditRoutes(store: { users: User[] }): Record<string, MockRoute> {
  return {
    // 订阅链接暂停 / 恢复 / 不活跃豁免（12-08，subscription handler/inactivity.go 同形）
    'POST /v1/subscriptions/:id/pause': (ctx) => {
      const hit = findSub(store.users, ctx.params.id)
      if (!hit) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      if (hit.sub.status !== 'active') return ctx.fail(409, 'conflict', '这份订阅不在生效中')
      if (hit.sub.paused_by) return ctx.fail(409, 'conflict', '这份订阅已经是暂停状态')
      hit.sub.paused_by = 'admin'
      hit.sub.paused_at = new Date(mockNow()).toISOString()
      ctx.send(204)
    },
    'POST /v1/subscription-inactivity/resume': async (ctx) => {
      const body = await ctx.body()
      const ids = Array.isArray(body?.ids) ? (body.ids as unknown[]).filter((v): v is string => typeof v === 'string') : []
      if (ids.length === 0 || ids.length > 500) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { ids: '要恢复的订阅须为 1 到 500 份' })
      let resumed = 0
      for (const id of ids) {
        const hit = findSub(store.users, id)
        if (hit?.sub.paused_by) {
          hit.sub.paused_by = null
          hit.sub.paused_at = null
          resumed++
        }
      }
      ctx.send(200, { resumed })
    },
    'GET /v1/subscription-inactivity/paused': (ctx) => {
      const by = ctx.query.get('by') ?? ''
      if (by && !['system', 'reseller', 'admin'].includes(by)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { by: '来源只能是 system、reseller、admin' })
      const limit = Math.min(Math.max(Number(ctx.query.get('limit') ?? 50) || 50, 1), 200)
      const offset = Math.max(Number(ctx.query.get('offset') ?? 0) || 0, 0)
      const rows = store.users.flatMap((u) =>
        u.subs
          .filter((s) => s.paused_by && (!by || s.paused_by === by))
          .map((s) => ({
            id: s.id,
            user_id: u.id,
            user_email: u.email,
            plan_id: s.plan_id,
            plan_name: s.plan_name,
            label: s.label,
            reseller: false,
            paused_at: s.paused_at ?? new Date(mockNow()).toISOString(),
            paused_by: s.paused_by,
            current_period_end: s.permanent ? null : s.current_period_end,
          })),
      )
      rows.sort((a, b) => b.paused_at.localeCompare(a.paused_at))
      ctx.send(200, { items: rows.slice(offset, offset + limit), total: rows.length })
    },
    'PUT /v1/subscriptions/:id/inactivity-exempt': async (ctx) => {
      const body = await ctx.body()
      if (typeof body?.exempt !== 'boolean') return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { exempt: '须为 true 或 false' })
      const hit = findSub(store.users, ctx.params.id)
      if (!hit) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      hit.sub.inactivity_exempt = body.exempt
      ctx.send(204)
    },
    'POST /v1/subscriptions/:id/quota': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const hit = findSub(store.users, ctx.params.id)
      if (!hit) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const { sub } = hit
      if (sub.status !== 'active') return ctx.fail(409, 'conflict', '这一份已停用，不能再改')
      const reasonErr = reasonProblem(body.reason)
      if (reasonErr) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: reasonErr })

      const period = typeof body.period === 'string' ? body.period : ''
      if (!VALID_PERIODS.has(period)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { period: '配额周期不合法' })
      const metric = typeof body.metric === 'string' ? body.metric : ''
      if (metric !== 'traffic.bytes' || period !== 'cycle') {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { metric: '这一份没有这个配额' })
      }

      const limit = body.limit_bytes
      if (limit !== null && !(typeof limit === 'number' && Number.isInteger(limit) && limit >= 0 && limit <= QUOTA_MAX_BYTES)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { limit_bytes: '流量上限须在 0 到 10 TiB 之间，留空表示不限' })
      }

      sub.traffic_limit = limit as number | null
      ctx.send(200, { ok: true })
    },
  }
}

/**
 * 「调整」的内部步骤（4.7 起不再是单独的接口，同 Go 删了路由、留着 service 方法）：
 * 换套餐、每期流量、到期、限速、设备数，校验与文案只写这一份，由 users-adjust.ts 逐项调。
 */
export type SubEditStep = 'change_plan' | 'traffic_override' | 'period_end' | 'speed_override' | 'device_limit'

export function subEditSteps(store: { users: User[] }): Record<SubEditStep, MockRoute> {
  return {
    // 改到期（service/admin_edit.go 的 AdminSetPeriodEnd）
    period_end: async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const hit = findSub(store.users, ctx.params.id)
      if (!hit) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const { sub } = hit
      if (sub.status !== 'active') return ctx.fail(409, 'conflict', '只能改正在生效的订阅；已过期的请用「加时长」救回')

      const raw = typeof body.period_end === 'string' ? body.period_end : ''
      const t = Date.parse(raw)
      if (!raw || Number.isNaN(t)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { period_end: '时间格式不正确' })
      const now = mockNow()
      const max = new Date(now)
      max.setFullYear(max.getFullYear() + 10)
      if (!(t > now) || t > max.getTime()) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { period_end: '到期时间须晚于现在，且不超过 10 年' })
      }

      sub.current_period_end = new Date(t).toISOString()
      sub.permanent = false
      ctx.send(200, { ok: true })
    },

    // 换套餐（service/admin_plan.go 同口径）：
    // 只换套餐与锁定版本，到期、流量、已用不动；设备数原来跟随套餐、换过去会变时写成覆盖保持不变；同类型才能换
    change_plan: async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      if (Object.keys(body).some((k) => k !== 'plan_id')) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const planId =typeof body.plan_id === 'string' ? body.plan_id : ''
      if (!UUID.test(planId)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { plan_id: '请选择套餐' })
      const target = planSource?.(planId) ?? null
      if (!target) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { plan_id: '套餐不存在' })
      if (!target.published) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { plan_id: '这个套餐还没有发布过版本，不能换过去' })
      }
      const hit = findSub(store.users, ctx.params.id)
      if (!hit) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const { sub } = hit
      if (renewalClosed(sub)) return ctx.fail(409, 'conflict', '这一份已停用，不能再改')
      if (sub.plan_id === target.id) return ctx.fail(409, 'conflict', '这一份已经是这个套餐')
      const from = planSource?.(sub.plan_id) ?? null
      const fromKind = from?.kind ?? sub.kind ?? 'subscription'
      const fromReset = from?.traffic_reset ?? 'cycle'
      if (fromKind !== target.kind || fromReset !== target.traffic_reset) {
        const shape = fromKind === 'one_time' ? '现在是一次性套餐' : fromReset === 'month' ? '现在是每月重置流量的订阅套餐' : '现在是按计费周期重置流量的订阅套餐'
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { plan_id: `只能换成同类型、同流量重置方式的套餐（${shape}）` })
      }

      if (sub.device_limit_override === null && sub.plan_max_devices !== target.max_devices) {
        sub.device_limit_override = sub.plan_max_devices ?? 0
      }
      // 每期流量与限速同理（Go 的 frozenOverrides）：没覆盖、而新旧套餐不同的，冻结成覆盖
      const planTraffic = sub.plan_traffic_bytes !== undefined ? sub.plan_traffic_bytes : sub.traffic_limit
      if ((sub.traffic_override ?? 'plan') === 'plan' && planTraffic !== target.traffic_bytes) {
        sub.traffic_override = planTraffic === null ? 'unlimited' : 'limit'
      }
      const planThrottle = sub.plan_throttle_kbps ?? null
      if ((sub.throttle_override_kbps ?? null) === null && planThrottle !== target.throttle_kbps) {
        sub.throttle_override_kbps = planThrottle ?? 0
      }
      sub.plan_traffic_bytes = target.traffic_bytes
      sub.plan_throttle_kbps = target.throttle_kbps
      sub.plan_id = target.id
      sub.plan_name = target.name
      sub.plan_version = target.version
      sub.plan_max_devices = target.max_devices
      ctx.send(200, { ok: true })
    },

    // 长期覆盖（service/overrides.go 同口径）：
    // 每期流量 mode plan / limit / unlimited，本期上限当场改成新的生效值；只给订阅套餐。限速 null 跟随、0 不限、最大 10000000
    traffic_override: async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      if (Object.keys(body).some((k) => k !== 'mode' && k !== 'limit_bytes')) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const mode = body.mode
      const limit = body.limit_bytes ?? null
      if (mode === 'plan' || mode === 'unlimited') {
        if (limit !== null) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { limit_bytes: '跟随套餐或不限时不填流量' })
      } else if (mode === 'limit') {
        if (!(typeof limit === 'number' && Number.isInteger(limit) && limit >= 0 && limit <= QUOTA_MAX_BYTES)) {
          return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { limit_bytes: '每期流量须在 0 到 10 TiB 之间' })
        }
      } else {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { mode: '流量覆盖方式不合法' })
      }
      const hit = findSub(store.users, ctx.params.id)
      if (!hit) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const { sub } = hit
      if (renewalClosed(sub)) return ctx.fail(409, 'conflict', '这一份已停用，不能再改')
      if ((sub.kind ?? 'subscription') !== 'subscription') {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { mode: '一次性套餐的流量是总量、不按期清零，请用「改流量上限」' })
      }
      const planTraffic = sub.plan_traffic_bytes !== undefined ? sub.plan_traffic_bytes : sub.traffic_limit
      sub.plan_traffic_bytes = planTraffic
      sub.traffic_override = mode
      sub.traffic_limit = mode === 'limit' ? (limit as number) : mode === 'unlimited' ? null : planTraffic
      ctx.send(200, { ok: true })
    },

    speed_override: async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      if (Object.keys(body).some((k) => k !== 'throttle_kbps')) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const kbps = body.throttle_kbps ?? null
      if (kbps !== null && !(typeof kbps === 'number' && Number.isInteger(kbps) && kbps >= 0 && kbps <= 10_000_000)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { throttle_kbps: '限速须在 0 到 10000000 kbps 之间（0 不限速），留空跟随套餐' })
      }
      const hit = findSub(store.users, ctx.params.id)
      if (!hit) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      if (renewalClosed(hit.sub)) return ctx.fail(409, 'conflict', '这一份已停用，不能再改')
      hit.sub.throttle_override_kbps = kbps as number | null
      ctx.send(200, { ok: true })
    },

    // 设备数：limit 0–1000 或 null（不存在 404）
    device_limit: async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const limit = body.limit
      if (limit !== null && !(typeof limit === 'number' && Number.isInteger(limit) && limit >= 0 && limit <= 1000)) return ctx.fail(422, 'validation_failed', '设备数需在 0 到 1000 之间')
      const hit = findSub(store.users, ctx.params.id)
      if (!hit) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      hit.sub.device_limit_override = limit as number | null
      ctx.send(200, { ok: true })
    },
  }
}

/** 换套餐要的套餐信息；由 plans-store.ts 经 setPlanSource 登记（它 import users.ts，反过来 import 会成环） */
export interface PlanBrief {
  id: string
  name: string
  kind: 'subscription' | 'one_time'
  traffic_reset: 'cycle' | 'month'
  published: boolean
  version: number
  max_devices: number | null
  /** 当前版本的每期流量（null 不限）与限速（kbps，null 不限） */
  traffic_bytes: number | null
  throttle_kbps: number | null
}
let planSource: ((id: string) => PlanBrief | null) | null = null
export function setPlanSource(f: (id: string) => PlanBrief | null) {
  planSource = f
}

/** 续费窗口已关（过期满 30 天），同 Go 的 StateEnded */
function renewalClosed(sub: Sub): boolean {
  if (sub.status !== 'expired' || !sub.current_period_end) return false
  return Date.parse(sub.current_period_end) + 30 * 86_400_000 <= mockNow()
}
