import type { Json, MockContext, MockRoute } from '../types.ts'
import type { SubEditStep } from './users-sub-edit.ts'
import type { User } from './users.ts'
import { mockNow } from '../clock.ts'

// 后台「调整」表单 POST /v1/subscriptions/:id/adjust（Go subscription handler/admin_adjust.go、service/admin_adjust.go）：
// 每项交给 users-sub-edit.ts 的内部步骤（换套餐、每期流量、到期、限速、设备数，4.7 起不再是单独的接口），
// 备注与一次性总量借现有的单项路由；校验与文案只写一份。任一项失败就把属主（含订阅）还原成提交前的样子，模拟一个事务。
// 字段错误收成表单键（Go 的 asAdjustField）。已用流量只有这个入口，就地写。

const KEYS = ['plan_id', 'traffic', 'used_bytes', 'period_end', 'speed', 'devices', 'admin_note'] as const
const MAX_USED = 2 ** 50

type StepResult = { ok: true } | { ok: false; status: number; code: string; message: string; fields?: Record<string, string> }
type Step = { field: string; exec: () => Promise<StepResult> }

const invalid = (field: string, msg: string): StepResult => ({ ok: false, status: 422, code: 'validation_failed', message: '请求参数校验未通过', fields: { [field]: msg } })

export function adjustRoutes(deps: { users: User[]; route: (key: string) => MockRoute; steps: Record<SubEditStep, MockRoute> }): Record<string, MockRoute> {
  return {
    'POST /v1/subscriptions/:id/adjust': async (ctx) => {
      const body = await ctx.body()
      if (!body || Object.keys(body).some((k) => !(KEYS as readonly string[]).includes(k))) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      if (KEYS.every((k) => body[k] === undefined || body[k] === null)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { adjust: '没有要改的内容' })
      }
      const used = body.used_bytes
      if (used !== undefined && used !== null && !(typeof used === 'number' && Number.isInteger(used) && used >= 0 && used <= MAX_USED)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { used_bytes: '已用流量须在 0 到 1 PiB 之间' })
      }
      const user = deps.users.find((u) => u.subs.some((s) => s.id === ctx.params.id))
      if (!user) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const id = ctx.params.id!
      const subOf = () => user.subs.find((s) => s.id === id)!
      const call = (route: MockRoute, params: Record<string, string>, b: Json) => () => runStep(ctx, route, params, b)
      const step = (name: SubEditStep, b: Json) => call(deps.steps[name], { id }, b)

      // 顺序同 Go：备注 → 套餐 → 流量 → 已用 → 到期 → 限速 → 设备数
      const steps: Step[] = []
      if (typeof body.admin_note === 'string') steps.push({ field: 'admin_note', exec: call(deps.route('POST /v1/users/:id/note'), { id: user.id }, { admin_note: body.admin_note }) })
      if (typeof body.plan_id === 'string' && body.plan_id !== subOf().plan_id) steps.push({ field: 'plan_id', exec: step('change_plan', { plan_id: body.plan_id }) })
      const traffic = body.traffic as Json | null | undefined
      if (traffic) {
        steps.push({
          field: 'traffic',
          exec: async () => {
            // 一次性套餐落总量上限（同 Go adjustTraffic）
            if ((subOf().kind ?? 'subscription') !== 'one_time') return step('traffic_override', traffic)()
            if (traffic.mode !== 'limit' && traffic.mode !== 'unlimited') return invalid('traffic', '一次性套餐的流量是总量，只能填具体流量或不限')
            const limit = traffic.mode === 'unlimited' ? null : (traffic.limit_bytes ?? null)
            if (traffic.mode === 'limit' && limit === null) return invalid('traffic', '请填流量')
            return call(deps.route('POST /v1/subscriptions/:id/quota'), { id },{ metric: 'traffic.bytes', period: 'total', limit_bytes: limit })()
          },
        })
      }
      if (typeof used === 'number') {
        steps.push({
          field: 'used_bytes',
          exec: async () => {
            const s = subOf()
            if (s.status === 'expired' && s.current_period_end && mockNow() - Date.parse(s.current_period_end) > 30 * 86_400_000) {
              return { ok: false, status: 409, code: 'conflict', message: '这一份已停用，不能再改' }
            }
            s.traffic_used = used
            return { ok: true }
          },
        })
      }
      if (typeof body.period_end === 'string') steps.push({ field: 'period_end', exec: step('period_end', { period_end: body.period_end }) })
      const speed = body.speed as Json | null | undefined
      if (speed) steps.push({ field: 'throttle_kbps', exec: step('speed_override', speed) })
      const devices = body.devices as Json | null | undefined
      if (devices) steps.push({ field: 'device_limit', exec: step('device_limit', { limit: devices.limit ?? null }) })

      const before = structuredClone(user)
      const applied: string[] = []
      for (const step of steps) {
        const r = await step.exec()
        if (!r.ok) {
          Object.assign(user, structuredClone(before))
          const fields = r.fields && Object.keys(r.fields).length > 0 ? { [step.field]: Object.values(r.fields)[0]! } : undefined
          return ctx.fail(r.status, r.code, r.message, fields)
        }
        applied.push(step.field)
      }
      ctx.send(200, { applied })
    },
  }
}

/** 用一个只截住结果的上下文跑单项路由 */
async function runStep(ctx: MockContext, route: MockRoute, params: Record<string, string>, body: Json): Promise<StepResult> {
  let out: StepResult = { ok: true }
  await route({
    ...ctx,
    params,
    body: async () => body,
    send: (status) => {
      if (status >= 300) out = { ok: false, status, code: 'internal_error', message: '' }
    },
    fail: (status, code, message, fields) => {
      out = { ok: false, status, code, message, fields }
    },
  })
  return out
}
