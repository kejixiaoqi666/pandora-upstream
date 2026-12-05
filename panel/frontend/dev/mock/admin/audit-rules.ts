// 照 Go 的分流规则审计读口：GET /v1/guard/audit-rules（防御中心）与 GET /v1/users/:id/audit-hits（用户详情）。
// 只有审计名与次数，没有访问目标；天数 1–90，越界回 422。审计名与种子规则（nodes-infra.ts、route-groups.ts）上填的一致。
import type { MockContext, MockModule } from '../types.ts'
import { userStore } from './users.ts'
import { mockNow } from '../clock.ts'

const DAY_MS = 86_400_000
const NAMES = [
  { name: 'SMTP 外发', base: 40 },
  { name: '流媒体', base: 260 },
]
/** 有命中的账号：前三个；第三个只命中「流媒体」 */
const HIT_USERS = 3

function parseDays(ctx: MockContext): number | null {
  const raw = ctx.query.get('days') ?? '7'
  const n = Number(raw)
  if (!/^\d+$/.test(raw)) {
    ctx.fail(422, 'validation_failed', '请求参数校验未通过', { days: '格式不正确' })
    return null
  }
  if (n < 1 || n > 90) {
    ctx.fail(422, 'validation_failed', '请求参数校验未通过', { days: '天数应在 1 到 90 之间' })
    return null
  }
  return n
}

function hitsFor(userIndex: number, nameIndex: number, dayNo: number): number {
  if (userIndex >= HIT_USERS || (userIndex === 2 && nameIndex === 0)) return 0
  return Math.floor(NAMES[nameIndex]!.base / (userIndex + 1)) + ((dayNo + nameIndex) % 5)
}

const dayText = (dayNo: number) => new Date(dayNo * DAY_MS).toISOString().slice(0, 10)

export const auditRulesModule: MockModule = {
  routes: {
    'GET /v1/guard/audit-rules': (ctx) => {
      const days = parseDays(ctx)
      if (days === null) return
      const today = Math.floor(mockNow() / DAY_MS)
      const rules = NAMES.map((n, ni) => {
        const top = userStore
          .slice(0, HIT_USERS)
          .map((u, ui) => {
            let hits = 0
            for (let d = 0; d < days; d++) hits += hitsFor(ui, ni, today - d)
            const sub = u.subs[0]
            return { subscription_id: sub?.id ?? u.id, label: sub?.label ?? '', user_id: u.id, email: u.email, hits }
          })
          .filter((t) => t.hits > 0)
          .sort((a, b) => b.hits - a.hits)
        return { name: n.name, hits: top.reduce((s, t) => s + t.hits, 0), subs: top.length, top }
      })
        .filter((r) => r.hits > 0)
        .sort((a, b) => b.hits - a.hits)
      ctx.send(200, { days, rules })
    },
    'GET /v1/users/:id/audit-hits': (ctx) => {
      const ui = userStore.findIndex((u) => u.id === ctx.params.id)
      if (ui < 0) {
        ctx.fail(404, 'not_found', '资源不存在或无权访问')
        return
      }
      const days = parseDays(ctx)
      if (days === null) return
      const today = Math.floor(mockNow() / DAY_MS)
      const items: Array<{ day: string; name: string; hits: number }> = []
      for (let d = 0; d < days; d++) {
        for (const [ni, n] of NAMES.entries()) {
          const hits = hitsFor(ui, ni, today - d)
          if (hits > 0) items.push({ day: dayText(today - d), name: n.name, hits })
        }
      }
      ctx.send(200, { days, items })
    },
  },
}
