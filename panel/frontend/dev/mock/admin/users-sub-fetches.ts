// 照 Go identity 的 GET /v1/users/:id/sub-fetches：账号的订阅拉取历史（来源 IP 只给打码串与「显示」令牌）。
// 数据按日期区间现算（同一个区间每次一样），不存状态；虚构的客户端与文档地址段。

import type { MockRoute } from '../types.ts'
import type { User } from './users.ts'
import { mockNow } from '../clock.ts'
import { revealToken } from './users-node-access.ts'

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const DAY_RE = /^\d{4}-\d{2}-\d{2}$/
const DAY_MS = 86_400_000
const MAX_DAYS = 366

// 每天两次拉取：一次成功、一次按日轮换成限流或过期提示（与库里口径一致：线路数只有成功有，字节数成功与过期提示有）
const CLIENTS = [
  { ua: 'clash-verge/v2.0.3', family: 'clash', format: 'clash-premium', ip: '198.51.100.7' },
  { ua: 'sing-box 1.11.0', family: 'singbox', format: 'singbox', ip: '203.0.113.24' },
] as const

function parseDay(raw: string | null, fallback: number): number | null {
  if (raw === null || raw === '') return fallback
  if (!DAY_RE.test(raw)) return null
  const t = Date.parse(`${raw}T00:00:00Z`)
  return Number.isNaN(t) ? null : t
}

function parseNonNeg(raw: string | null, min: number): number | null | undefined {
  if (raw === null || raw === '') return undefined
  if (!/^\d+$/.test(raw)) return null
  const n = Number(raw)
  return n < min ? null : n
}

function maskIp(ip: string): string {
  const [a, b] = ip.split('.')
  return `${a}.${b}.*.*`
}

export function subFetchRoutes(deps: { users: User[] }): Record<string, MockRoute> {
  return {
    'GET /v1/users/:id/sub-fetches': (ctx) => {
      const id = ctx.params.id ?? ''
      if (!UUID_RE.test(id) || !deps.users.some((u) => u.id === id)) {
        ctx.fail(404, 'not_found', '资源不存在或无权访问')
        return
      }
      const today = Math.floor(mockNow() / DAY_MS) * DAY_MS
      const to = parseDay(ctx.query.get('to'), today)
      const from = parseDay(ctx.query.get('from'), (to ?? today) - 29 * DAY_MS)
      if (from === null || to === null) {
        ctx.fail(422, 'validation_failed', '请求参数校验未通过', { [from === null ? 'from' : 'to']: '日期格式应为 YYYY-MM-DD' })
        return
      }
      if (from > to) {
        ctx.fail(422, 'validation_failed', '请求参数校验未通过', { from: '开始日期不能晚于结束日期' })
        return
      }
      if ((to - from) / DAY_MS >= MAX_DAYS) {
        ctx.fail(422, 'validation_failed', '请求参数校验未通过', { from: '一次最多查一年' })
        return
      }
      const limit = parseNonNeg(ctx.query.get('limit'), 1)
      const offset = parseNonNeg(ctx.query.get('offset'), 0)
      if (limit === null || offset === null) {
        ctx.fail(422, 'validation_failed', '请求参数校验未通过', { [limit === null ? 'limit' : 'offset']: '格式不正确' })
        return
      }

      const items = []
      for (let day = to; day >= from; day -= DAY_MS) {
        const dayNo = Math.floor(day / DAY_MS)
        for (const [i, c] of CLIENTS.entries()) {
          const result = i === 0 ? 'ok' : dayNo % 3 === 0 ? 'rate_limited' : dayNo % 3 === 1 ? 'expired' : 'ok'
          items.push({
            ip_masked: maskIp(c.ip),
            reveal: revealToken(c.ip, ctx.user.userId),
            request_id: null,
            ua: c.ua,
            family: c.family,
            result,
            format: result === 'rate_limited' ? '' : c.format,
            at: new Date(day + (20 - i * 8) * 3_600_000).toISOString(),
            node_count: result === 'ok' ? 24 : null,
            bytes: result === 'ok' ? 31_000 + (dayNo % 5) * 100 : result === 'expired' ? 512 : null,
            token_prefix: i === 0 ? 'f1Z4KAbe' : 'g6RPdmMK',
          })
        }
      }
      const lim = Math.min(limit ?? 50, 200)
      const off = offset ?? 0
      ctx.send(200, {
        from: new Date(from).toISOString().slice(0, 10),
        to: new Date(to).toISOString().slice(0, 10),
        total: items.length,
        items: items.slice(off, off + lim),
      })
    },
  }
}
