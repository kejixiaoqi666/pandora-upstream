// 照 Go identity 的 GET /v1/users/:id/node-access：账号的节点访问日汇总（来源 IP 只给打码串与「显示」令牌）。
// 数据按日期区间现算（同一个区间每次一样），不存状态；虚构域名与文档地址段。

import type { MockRoute } from '../types.ts'
import type { User } from './users.ts'
import { mockNow } from '../clock.ts'

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const DAY_RE = /^\d{4}-\d{2}-\d{2}$/
const DAY_MS = 86_400_000
const MAX_DAYS = 31

const SERVER = '1a2b3c61-0000-4000-8000-000000000001'
const TARGETS: ReadonlyArray<{ dst: string; port: number; network: 'tcp' | 'udp'; conns: number; fail: number }> = [
  { dst: 'video.example.test', port: 443, network: 'tcp', conns: 42, fail: 0 },
  { dst: 'chat.example.test', port: 443, network: 'tcp', conns: 17, fail: 2 },
  { dst: 'dns.example.test', port: 53, network: 'udp', conns: 120, fail: 0 },
  { dst: '203.0.113.9', port: 8080, network: 'tcp', conns: 3, fail: 3 },
]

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

export function nodeAccessRoutes(deps: { users: User[] }): Record<string, MockRoute> {
  return {
    'GET /v1/users/:id/node-access': (ctx) => {
      const id = ctx.params.id ?? ''
      if (!UUID_RE.test(id) || !deps.users.some((u) => u.id === id)) {
        ctx.fail(404, 'not_found', '资源不存在或无权访问')
        return
      }
      const today = Math.floor(mockNow() / DAY_MS) * DAY_MS
      const from = parseDay(ctx.query.get('from'), today)
      const to = parseDay(ctx.query.get('to'), today)
      if (from === null || to === null) {
        ctx.fail(422, 'validation_failed', '请求参数校验未通过', { [from === null ? 'from' : 'to']: '日期格式应为 YYYY-MM-DD' })
        return
      }
      if (to < from || (to - from) / DAY_MS + 1 > MAX_DAYS) {
        ctx.fail(422, 'validation_failed', '请求参数校验未通过', { from: `日期范围要在 1 到 ${MAX_DAYS} 天之间` })
        return
      }
      const limit = parseNonNeg(ctx.query.get('limit'), 1)
      const offset = parseNonNeg(ctx.query.get('offset'), 0)
      if (limit === null || offset === null) {
        ctx.fail(422, 'validation_failed', '请求参数校验未通过', { [limit === null ? 'limit' : 'offset']: '格式不正确' })
        return
      }
      const dstFilter = (ctx.query.get('dst') ?? '').toLowerCase()

      const items = []
      const gaps = []
      for (let day = to; day >= from; day -= DAY_MS) {
        const dayText = new Date(day).toISOString().slice(0, 10)
        const dayNo = Math.floor(day / DAY_MS)
        for (const [i, t] of TARGETS.entries()) {
          if (dstFilter && !t.dst.includes(dstFilter)) continue
          // 每天、每个目标略有不同，让表看起来不是复制粘贴
          const conns = t.conns + ((dayNo + i) % 7)
          items.push({
            server_id: SERVER,
            day: dayText,
            src_masked: '198.51.100.*',
            reveal: revealToken('198.51.100.7', ctx.user.userId),
            geo: '香港',
            network_kind: i === 3 ? 'datacenter' : 'residential',
            inbound: 'in-1',
            dst: t.dst,
            port: t.port,
            network: t.network,
            conns,
            fail: Math.min(t.fail, conns),
            first_at: new Date(day + 3 * 3_600_000).toISOString(),
            last_at: new Date(day + (20 + i) * 3_600_000).toISOString(),
            active: i === 0 ? [] : [[3 * 60 + 5, 3 * 60 + 9], [(20 + i) * 60, (20 + i) * 60]],
          })
        }
        if (dayNo % 5 === 0) gaps.push({ server_id: SERVER, day: dayText, reason: 'queue_full', windows: 1, lost: 4 })
      }
      const lim = Math.min(limit ?? 50, 200)
      const off = offset ?? 0
      ctx.send(200, {
        from: new Date(from).toISOString().slice(0, 10),
        to: new Date(to).toISOString().slice(0, 10),
        total: items.length,
        items: items.slice(off, off + lim),
        gaps,
      })
    },
  }
}

/** 「显示」令牌：与 security-trace.ts 的 traceTokenFor 同格式（mock- + base64url(秒|管理员 id|IP)），让溯源的 reveal 接口认得（那边不能 import，会成环） */
export function revealToken(ip: string, adminId: string): string {
  const sec = Math.floor(mockNow() / 1000)
  return `mock-${Buffer.from(`${sec}|${adminId}|${ip}`, 'utf8').toString('base64url')}`
}
