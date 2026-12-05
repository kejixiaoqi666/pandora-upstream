import type { MockModule } from '../types.ts'
import { gate, MOCK_TIMEZONE, customerState, SCENARIOS, setScenario, zoneMidnight } from './fixtures.ts'
import { PROTO_START } from './proto.ts'
import { isProto, scenario } from './scenario.ts'
import { mockNow } from '../clock.ts'

export const overview: MockModule = {
  anonymous: {
    'POST /v1/__mock/customer-scenario': async (ctx) => {
      const body = await ctx.body()
      const name = typeof body?.name === 'string' ? body.name : ''
      if (!setScenario(name)) return ctx.fail(422, 'validation_failed', `场景只能是 ${SCENARIOS.join(' / ')}`, { name: '未知场景' })
      ctx.send(200, { scenario: name })
    },
    // 首次点击测试用：GET /v1/__mock/proto?s=proto-s2[&to=/plans] 切到原型场景（重建状态）并跳到该场景的起始页；也收 crowded（看东西多了的排版，起始页我的套餐）。
    // 登录态在浏览器里（内存里的 access 加 HttpOnly 的 refresh cookie），切场景不登出；测试员每个任务开一次这个地址就从头来
    'GET /v1/__mock/proto': (ctx) => {
      const name = ctx.query.get('s') ?? ''
      if (!(name.startsWith('proto-') || name === 'crowded') || !setScenario(name)) return ctx.fail(422, 'validation_failed', `场景只能是 ${SCENARIOS.filter((s) => s.startsWith('proto-')).join(' / ')}`)
      const to = ctx.query.get('to')
      const s = scenario()
      const target = to && /^\/[\w/?=&.-]*$/.test(to) ? to : isProto(s) ? PROTO_START[s] : '/subs'
      ctx.res.statusCode = 302
      ctx.res.setHeader('Location', `/#${target}`)
      ctx.res.setHeader('Cache-Control', 'no-store')
      ctx.res.end()
    },
  },
  routes: {
    // 测试用：把本人所有待支付单的付款期限拨到一分钟前（不关单），走「超过付款期限」的两条 409
    'POST /v1/__mock/expire-orders': (ctx) => {
      const state = customerState(ctx.user.userId)
      const past = new Date(mockNow() - 60_000).toISOString()
      let n = 0
      for (const o of state.orders) {
        if (o.status !== 'pending_payment') continue
        o.expires_at = past
        n++
      }
      ctx.send(200, { aged: n })
    },
    // 修订 R47：days 须为 1–93 的整数（422 fields.days）；不是本人的订阅一律 404；缺省窗口为本期流量周期，最多 93 天，无数据的日子补 0
    'GET /v1/me/subscriptions/:id/usage': async (ctx) => {
      if (!(await gate(ctx))) return
      const raw = ctx.query.get('days')
      let limit = 93
      if (raw !== null) {
        const n = Number(raw)
        if (!/^\d+$/.test(raw) || n < 1 || n > 93) return ctx.fail(422, 'validation_failed', '参数不合法', { days: '须为 1–93 的整数' })
        limit = n
      }
      const sub = customerState(ctx.user.userId).subs.find((s) => s.id === ctx.params.id)
      if (!sub) return ctx.fail(404, 'not_found', '资源不存在')
      const days = sub.days.slice(-limit)
      const total = days.reduce((s, d) => s + d.bytes, 0)
      ctx.send(200, {
        timezone: MOCK_TIMEZONE,
        period_start: zoneMidnight(days[0]!.date),
        period_end: sub.resetAt,
        days,
        today_bytes: days[days.length - 1]!.bytes,
        avg_daily_bytes: Math.floor(total / days.length),
      })
    },
  },
}
