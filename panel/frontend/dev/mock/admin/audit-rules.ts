// 照 Go 的分流规则审计读口：GET /v1/guard/audit-rules（安全中心）与 GET /v1/users/:id/audit-hits（用户详情）。
// 只有审计名与次数，没有访问目标；天数 1–90，越界回 422。
import type { MockContext, MockModule } from '../types.ts'
import { userStore } from './users.ts'

const DAY_MS = 86_400_000
const NAMES = [
  { name: 'BT 下载', base: 40 },
  { name: '广告', base: 260 },
]

function parseDays(ctx: MockContext): number | null {
  const raw = ctx.query.get('days') ?? '7'
  const n = Number(raw)
  if (!/^\d+$/.test(raw) || n < 1 || n > 90) {
    ctx.fail(422, 'validation_failed', '请求参数校验未通过', { days: '天数应在 1 到 90 之间' })
    return null
  }
  return n
}

/** 前两个账号有命中，其余没有 */
function hitsFor(userIndex: number, nameIndex: number, dayNo: number): number {
  if (userIndex > 1) return 0
  return NAMES[nameIndex]!.base / (userIndex + 1) + ((dayNo + nameIndex) % 5)
}

export const auditRulesModule: MockModule = {
  routes: {
    'GET /v1/guard/audit-rules': (ctx) => {
      const days = parseDays(ctx)
      if (days === null) return
      const today = Math.floor(Date.now() / DAY_MS)
      const rules = NAMES.map((n, ni) => {
        const top = userStore.slice(0, 2).map((u, ui) => {
          let hits = 0
          for (let d = 0; d < days; d++) hits += hitsFor(ui, ni, today - d)
          return { user_id: u.id, email: u.email, hits }
        })
        return { name: n.name, hits: top.reduce((s, t) => s + t.hits, 0), subs: top.length, top: top.sort((a, b) => b.hits - a.hits) }
      }).sort((a, b) => b.hits - a.hits)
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
      const today = Math.floor(Date.now() / DAY_MS)
      const items = []
      for (let d = 0; d < days; d++) {
        const dayNo = today - d
        for (const [ni, n] of NAMES.entries()) {
          const hits = hitsFor(ui, ni, dayNo)
          if (hits > 0) items.push({ day: new Date(dayNo * DAY_MS).toISOString().slice(0, 10), name: n.name, hits })
        }
      }
      ctx.send(200, { days, items })
    },
  },
}
