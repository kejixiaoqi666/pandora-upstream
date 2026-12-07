import type { MockModule } from '../types.ts'
import { userStore } from './users.ts'
import { fetchesForRequest, recentAccountFetches } from './security-access.ts'

const batch = '10000000-0000-4000-8000-000000000081'
const legacyRows = ['request', 'alert', 'case', 'snapshot', 'case_event', 'verdict', 'rule_hit', 'token_history', 'daily'].map((kind, i) => ({
  source_id: `legacy:${kind}:${i + 1}`, batch_id: batch, request_id: null, kind,
  at: new Date(Date.UTC(2026, 10, 8, 8, i)).toISOString(),
  user_id: i < 4 ? null : userStore[0]!.id, email: i < 4 ? '' : userStore[0]!.email,
  ip: i === 0 || i === 4 ? '127.0.0.1' : i === 1 ? '10.0.0.1' : i === 2 ? '' : '198.51.100.23',
  source_quality: i === 0 || i === 4 ? 'loopback' : i === 1 ? 'private' : i === 2 ? 'unknown' : 'recorded',
  summary: `${kind} · 网关原始记录`, evidence: { action: 'observe', note: '历史线索，不作为实时判定', source_digest: 'a3d7'.repeat(128) }, sha256: '0'.repeat(64),
}))

// 另加一条新转发样本：网关只记放行，拉取结果仍从拉取日志读取；不改旧归档的空编号。
const owner = userStore[1]!
const fetch = recentAccountFetches(owner.id).find((r) => r.request_id !== null)!
const allowed = { ...legacyRows[0]!, source_id: 'legacy:request:10', at: fetch.at, request_id: fetch.request_id,
  user_id: owner.id, email: owner.email, ip: fetch.ip, source_quality: 'recorded', summary: '订阅请求 · 网关放行',
  evidence: { action: 'allow', note: '已放行至上游', source_digest: 'bc17'.repeat(16) } }
const rows = [allowed,
  { ...allowed, source_id: 'legacy:request:11', at: new Date(Date.parse(fetch.at) - 1000).toISOString(), summary: '网关记录了观察处置', evidence: { action: 'observe' } },
  { ...allowed, source_id: 'legacy:request:12', at: new Date(Date.parse(fetch.at) - 2000).toISOString(), request_id: '30000000-0000-4000-8000-00001234abcd', summary: '网关拦截', evidence: { action: 'block' } }, ...legacyRows]

export function gatewayRefs(key: 'ip' | 'user_id', value: string) {
  return rows.filter((r) => r[key] === value).map(({ source_id, request_id, kind, at, user_id, ip, summary }) => ({ source_id, request_id, kind, at, user_id, ip, summary }))
}

export const gatewayHistoryModule: MockModule = {
  routes: {
    'GET /v1/guard/request-lookup': (ctx) => {
      const id = (ctx.query.get('request_id') ?? '').trim().toLowerCase()
      if (!/^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(id)) return ctx.fail(422, 'validation_failed', '请求参数不合法', { request_id: '请输入带连字符的完整请求编号' })
      const gateway = rows.filter((r) => r.request_id === id).sort((a, b) => b.at.localeCompare(a.at) || a.source_id.localeCompare(b.source_id))
        .map(({ source_id, kind, at, user_id, email, evidence }) => ({ source_id, kind, at, user_id, email, action: ['allow', 'pass', 'block', 'deny', 'observe', 'challenge', 'honeypot'].includes(evidence.action) ? evidence.action : null }))
      const page = <T,>(matches: T[]) => ({ rows: matches.slice(0, 20), has_more: matches.length > 20 })
      ctx.send(200, { request_id: id, gateway: page(gateway), fetches: page(fetchesForRequest(id)) })
    },
    'GET /v1/guard/gateway-history': (ctx) => {
      const kind = ctx.query.get('kind') ?? ''
      const ip = ctx.query.get('ip') ?? ''
      const user = ctx.query.get('user_id') ?? ''
      const anonymous = ctx.query.get('anonymous') ?? ''
      const rawLimit = ctx.query.get('limit') ?? '50'
      const rawOffset = ctx.query.get('offset') ?? '0'
      if (!/^\d+$/.test(rawLimit) || Number(rawLimit) < 1 || !/^\d+$/.test(rawOffset)) return ctx.fail(422, 'validation_failed', '请求参数不合法')
      if (kind && !rows.some((r) => r.kind === kind)) return ctx.fail(422, 'validation_failed', '请求参数不合法')
      if (user && !/^[a-f0-9-]{36}$/i.test(user)) return ctx.fail(422, 'validation_failed', '请求参数不合法', { user_id: '账号编号格式不正确' })
      if (anonymous && !['all', 'loopback', 'private', 'unknown', 'identity_unknown'].includes(anonymous)) return ctx.fail(422, 'validation_failed', '请求参数不合法')
      const limit = Math.min(200, Number(rawLimit)), offset = Number(rawOffset)
      const filtered = rows.filter((r) => (!kind || r.kind === kind) && (!ip || r.ip === ip) && (!user || r.user_id === user) && (!anonymous || (!r.user_id && (anonymous === 'all' || r.source_quality === (anonymous === 'identity_unknown' ? 'recorded' : anonymous)))))
      const summary = {
        total: rows.length,
        recorded: rows.filter((r) => r.source_quality === 'recorded').length,
        loopback: rows.filter((r) => r.source_quality === 'loopback').length,
        private: rows.filter((r) => r.source_quality === 'private').length,
        unknown: rows.filter((r) => r.source_quality === 'unknown').length,
        linked: rows.filter((r) => r.user_id).length,
        anonymous: rows.filter((r) => !r.user_id).length,
        accounts: new Set(rows.flatMap((r) => r.user_id ? [r.user_id] : [])).size,
      }
      ctx.send(200, { summary, rows: filtered.slice(offset, offset + limit), total: filtered.length })
    },
  },
}
