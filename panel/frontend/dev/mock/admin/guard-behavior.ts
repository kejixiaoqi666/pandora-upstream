import { createHash, randomUUID } from 'node:crypto'
import type { MockContext, MockModule } from '../types.ts'
import { gatewayRefs } from './gateway-history.ts'
import { guardEventsByIP, idempotentRoute } from './guard.ts'
import { behaviorUsers as users, canaries, coUseDisconnects, mockWatchGroups, verdicts, type CanaryBindingMock, type Hit } from './guard-v2-seed.ts'
import { recentAccountFetches } from './security-access.ts'
import { recordAdminAudit } from './security-audit.ts'
import { userStore } from './users.ts'
import { mockNow, mockDate } from '../clock.ts'
import { seedId } from '../ids.ts'

// ---------------------------------------------------------------------------
// 防御中心：行为判定、审核队列、唯一诱饵、合用断连、案件、溯源、配置模拟
// ---------------------------------------------------------------------------
const DAY = 86_400_000
const iso = (ms: number) => new Date(mockNow() - ms).toISOString()
const sha = (s: string) => createHash('sha256').update(s).digest('hex')

interface SubVerdict {
  subscription_id: string
  owner_user_id: string
  owner_email: string
  verdict: 'watch' | 'would_ban'
  score: number
  rules: number
  strong: boolean
  updated_at: string
  review: string
  reviewed_at: string | null
  reviewed_until: string | null
  hits: Hit[]
}
const subVerdicts: SubVerdict[] = [
  {
    subscription_id: seedId('guard-behavior:sub:reseller'),
    owner_user_id: users[1]!.id,
    owner_email: users[1]!.email,
    verdict: 'watch',
    score: 35,
    rules: 1,
    strong: true,
    updated_at: iso(2 * 3_600_000),
    review: '',
    reviewed_at: null,
    reviewed_until: null,
    hits: [{ code: 'shared_token', name: '疑似共享订阅', family: '共享', score: 35, evidence: { ips: 9, asns: 9 }, since: iso(DAY) }],
  },
]

interface Case {
  id: string
  user_id: string
  email: string
  status: string
  title: string
  note: string
  opened_at: string
  updated_at: string
  closed_at: string | null
  revision: number
  snapshots: number
}
interface Snapshot {
  id: string
  case_id: string
  taken_at: string
  sha256: string
  intact: boolean
  evidence: unknown
}
const cases: Case[] = []
const snapshots: Snapshot[] = []

const emailOf = (id: string) => users.find((u) => u.id === id)?.email ?? userStore.find((u) => u.id === id)?.email ?? ''
const notFound = (ctx: MockContext) => ctx.fail(404, 'not_found', '资源不存在或无权访问')
const net = { kind: 'isp', confidence: 'high', asn: 4134, as_name: 'EXAMPLE-NET', country: 'CN', domestic: true }

function recount(c: Case) {
  c.snapshots = snapshots.filter((s) => s.case_id === c.id).length
}

function pageRange(ctx: MockContext, def = 50) {
  const limit = Math.min(200, Math.max(1, Number(ctx.query.get('limit') ?? String(def)) || def))
  const offset = Math.max(0, Number(ctx.query.get('offset') ?? '0') || 0)
  return { limit, offset }
}

export const guardBehavior: MockModule = {
  routes: {
    'GET /v1/guard/attention': (ctx) => {
      ctx.send(200, {
        watch: verdicts.filter((v) => v.verdict === 'watch' && !v.review).length,
        would_ban: verdicts.filter((v) => v.verdict === 'would_ban' && !v.review).length,
        open_cases: cases.filter((c) => c.status === 'open').length,
        challenged_24h: 3,
        would_block_24h: 12,
      })
    },
    'GET /v1/guard/watch-groups': (ctx) => {
      ctx.send(200, { enabled: true, groups: mockWatchGroups })
    },
    'GET /v1/guard/behavior/rules': (ctx) => {
      ctx.send(200, {
        rules: [
          { code: 'shared_token', name: '疑似共享订阅', family: '共享', weight: 35, strong: true, desc: '同一个订阅在一天内被很多个不同网络使用', threshold: '24 小时内 ≥ 8 个来源 IP 且 ≥ 4 个不同 AS', accounts: 1 },
          { code: 'cross_country', name: '跨国十分钟并发', family: '共享', weight: 40, strong: true, desc: '十分钟内同一订阅从两个不同国家拉取', threshold: '≥ 2 次', accounts: 1 },
          { code: 'shared_ip', name: '多个账号共用 IP', family: '共享', weight: 10, strong: false, desc: '账号的住宅来源 IP 同时被其他多个账号使用', threshold: '同一 IP ≥ 3 个其他账号', accounts: 1 },
        ],
      })
    },
    'GET /v1/guard/verdicts': (ctx) => {
      const v = ctx.query.get('verdict') ?? ''
      const pending = ctx.query.get('pending') === '1'
      const { limit, offset } = pageRange(ctx, 20)
      const rows = verdicts.filter((x) => (!v || x.verdict === v) && (!pending || !x.review))
      ctx.send(200, { verdicts: rows.slice(offset, offset + limit), total: rows.length })
    },
    'POST /v1/guard/verdicts/:user_id/review': idempotentRoute('guard_verdict_review', async (ctx) => {
      const row = verdicts.find((x) => x.user_id === ctx.params.user_id)
      if (!row) return notFound(ctx)
      const body = (await ctx.body()) ?? {}
      const review = typeof body.review === 'string' ? body.review : ''
      if (!['', 'confirmed', 'false_positive'].includes(review)) return ctx.fail(422, 'validation_failed', '请求参数不合法', { review: '只能是确认违规或误报' })
      row.review = review
      row.reviewed_at = review ? mockDate().toISOString() : null
      if (review === 'false_positive') row.manual_review_required = false
      recordAdminAudit(ctx, { action: 'guard.verdict.review', resource_type: 'guard_verdict', resource_id: row.user_id })
      ctx.send(204)
    }),
    'GET /v1/guard/review-queue': (ctx) => {
      const { limit, offset } = pageRange(ctx, 20)
      const rows = verdicts
        .filter((v) => v.manual_review_required)
        .map((v) => ({
          ...v,
          canary: canaries.find((c) => c.user_id === v.user_id && !c.retired),
        }))
      ctx.send(200, { items: rows.slice(offset, offset + limit), total: rows.length })
    },
    'POST /v1/guard/review-queue/:user_id/approve-watch': idempotentRoute('guard_canary_approve', async (ctx) => {
      const userId = ctx.params.user_id ?? ''
      const row = verdicts.find((x) => x.user_id === userId)
      const user = users.find((u) => u.id === userId) ?? userStore.find((u) => u.id === userId)
      if (!row && !user) return notFound(ctx)
      const body = (await ctx.body()) ?? {}
      const reason = typeof body.reason === 'string' ? body.reason.trim() : typeof body.note === 'string' ? body.note.trim() : ''
      if ([...reason].length > 200) {
        return ctx.fail(422, 'validation_failed', '请求参数不合法', { reason: '原因最多 200 个字' })
      }
      const groupId = typeof body.watch_group_id === 'number' && body.watch_group_id > 0 ? body.watch_group_id : 1
      const epoch = canaries.filter((c) => c.user_id === userId).length + 1
      const digest = sha(`canary|${groupId}|${userId}|${epoch}`)
      const port = 20000 + (Number.parseInt(digest.slice(0, 6), 16) % 40000)
      const now = mockDate().toISOString()
      const binding: CanaryBindingMock = {
        binding_id: digest.slice(0, 16),
        watch_group_id: groupId,
        subscription_id: seedId(`guard-behavior:sub:${userId}`),
        user_id: userId,
        account_id: userId,
        email: row?.email ?? user?.email ?? '',
        approved_by: ctx.user.email,
        approved_at: now,
        epoch,
        bait_ip: '198.51.100.212',
        bait_port: port,
        bait_host: `b-${digest.slice(6, 18)}.edge.example.net`,
        bait_sni: `s-${digest.slice(18, 30)}.sni.example.net`,
        status: 'observing',
        assigned_at: now,
        first_delivered_at: null,
        last_delivered_at: null,
        delivered_pulls: 0,
        self_check_hits: 0,
        hostile_hits: 0,
        last_hostile_at: null,
        decided_at: null,
        decision_reason: '',
        retired: false,
        rollback_by: '',
        rollback_reason: '',
        rolled_back_at: null,
      }
      canaries.unshift(binding)
      if (row) row.manual_review_required = false
      recordAdminAudit(ctx, { action: 'guard.canary.approve', resource_type: 'user', resource_id: userId, reason })
      ctx.send(201, binding)
    }),
    'GET /v1/guard/canaries': (ctx) => {
      const status = ctx.query.get('status') ?? ''
      const { limit, offset } = pageRange(ctx, 20)
      const rows = canaries.filter((c) => !status || c.status === status)
      ctx.send(200, { canaries: rows.slice(offset, offset + limit), total: rows.length })
    },
    'POST /v1/guard/canaries/:binding_id/rollback': idempotentRoute('guard_canary_rollback', async (ctx) => {
      const b = canaries.find((c) => c.binding_id === ctx.params.binding_id)
      if (!b) return notFound(ctx)
      const body = (await ctx.body()) ?? {}
      const reason = typeof body.reason === 'string' ? body.reason.trim() : ''
      if (reason === '' || [...reason].length > 200) {
        return ctx.fail(422, 'validation_failed', '请求参数不合法', { reason: reason === '' ? '请填写回滚原因' : '回滚原因最多 200 个字' })
      }
      const now = mockDate().toISOString()
      b.status = 'rolled_back'
      b.retired = true
      b.rollback_by = ctx.user.email
      b.rollback_reason = reason
      b.rolled_back_at = now
      b.decided_at = now
      b.decision_reason = `人工误伤回滚：${reason}`
      recordAdminAudit(ctx, { action: 'guard.canary.rollback', resource_type: 'guard_canary', resource_id: b.binding_id, reason })
      ctx.send(200, b)
    }),
    'GET /v1/guard/co-use/disconnects': (ctx) => {
      const activeOnly = ctx.query.get('active_only') === '1' || ctx.query.get('active') === '1'
      const { limit, offset } = pageRange(ctx, 20)
      const now = mockNow()
      const rows = coUseDisconnects.filter((d) => !activeOnly || (!d.restored_at && Date.parse(d.blocked_until) > now))
      ctx.send(200, { disconnects: rows.slice(offset, offset + limit), total: rows.length })
    },
    'GET /v1/guard/reseller-verdicts': (ctx) => {
      const v = ctx.query.get('verdict') ?? ''
      const pending = ctx.query.get('pending') === '1'
      const rows = subVerdicts.filter((x) => (!v || x.verdict === v) && (!pending || !x.review))
      ctx.send(200, { verdicts: rows, total: rows.length })
    },
    'POST /v1/guard/reseller-verdicts/:subscription_id/review': idempotentRoute('guard_sub_verdict_review', async (ctx) => {
      const row = subVerdicts.find((x) => x.subscription_id === ctx.params.subscription_id)
      if (!row) return notFound(ctx)
      const body = (await ctx.body()) ?? {}
      const review = typeof body.review === 'string' ? body.review : ''
      if (!['', 'confirmed', 'false_positive'].includes(review)) return ctx.fail(422, 'validation_failed', '请求参数不合法', { review: '只能是确认违规或误报' })
      row.review = review
      row.reviewed_at = review ? mockDate().toISOString() : null
      recordAdminAudit(ctx, { action: 'guard.verdict.review', resource_type: 'subscription', resource_id: row.subscription_id })
      ctx.send(204)
    }),
    'GET /v1/guard/cases': (ctx) => {
      const status = ctx.query.get('status') ?? ''
      const rows = cases.filter((c) => !status || c.status === status)
      ctx.send(200, { cases: rows, total: rows.length })
    },
    'POST /v1/guard/cases': idempotentRoute('guard_case_open', async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const userId = String(body.user_id ?? '')
      if (!users.some((u) => u.id === userId) && !userStore.some((u) => u.id === userId)) return notFound(ctx)
      if (cases.some((c) => c.user_id === userId && c.status === 'open')) return ctx.fail(409, 'conflict', '这个账号已经有一个处理中的案件')
      const now = mockDate().toISOString()
      const c: Case = { id: randomUUID(), user_id: userId, email: emailOf(userId), status: 'open', title: String(body.title ?? '') || '行为异常', note: String(body.note ?? ''), opened_at: now, updated_at: now, closed_at: null, revision: 1, snapshots: 0 }
      cases.push(c)
      const v = verdicts.find((x) => x.user_id === userId)
      if (v) v.open_case = c.id
      recordAdminAudit(ctx, { action: 'guard.case.open', resource_type: 'guard_case', resource_id: c.id })
      ctx.send(201, c)
    }),
    'GET /v1/guard/cases/:id': (ctx) => {
      const c = cases.find((x) => x.id === ctx.params.id)
      if (!c) return notFound(ctx)
      ctx.send(200, { case: c, snapshots: snapshots.filter((s) => s.case_id === c.id) })
    },
    'PATCH /v1/guard/cases/:id': idempotentRoute('guard_case_update', async (ctx) => {
      const c = cases.find((x) => x.id === ctx.params.id)
      if (!c) return notFound(ctx)
      const body = (await ctx.body()) ?? {}
      if (body.revision !== c.revision) return ctx.fail(409, 'conflict', '别人刚改过，请载入最新')
      if (typeof body.note === 'string') c.note = body.note
      if (typeof body.title === 'string') c.title = body.title
      if (typeof body.status === 'string') {
        c.status = body.status
        c.closed_at = body.status === 'open' ? null : mockDate().toISOString()
      }
      c.revision += 1
      c.updated_at = mockDate().toISOString()
      ctx.send(200, c)
    }),
    'POST /v1/guard/cases/:id/snapshots': idempotentRoute('guard_case_snapshot', (ctx) => {
      const c = cases.find((x) => x.id === ctx.params.id)
      if (!c) return notFound(ctx)
      const evidence = { verdict: verdicts.find((v) => v.user_id === c.user_id) ?? null, ips: 3 + snapshots.length }
      const s: Snapshot = { id: randomUUID(), case_id: c.id, taken_at: mockDate().toISOString(), sha256: sha(JSON.stringify(evidence)), intact: true, evidence }
      snapshots.push(s)
      recount(c)
      ctx.send(201, s)
    }),
    'GET /v1/guard/cases/:id/diff': (ctx) => {
      const a = snapshots.find((s) => s.id === ctx.query.get('a'))
      const b = snapshots.find((s) => s.id === ctx.query.get('b'))
      if (!a || !b) return notFound(ctx)
      const ea = a.evidence as { ips: number }
      const eb = b.evidence as { ips: number }
      ctx.send(200, { a, b, changes: ea.ips === eb.ips ? [] : [{ path: 'ips', from: ea.ips, to: eb.ips }] })
    },
    'POST /v1/guard/cases/:id/suspend': idempotentRoute('guard_case_suspend', async (ctx) => {
      const c = cases.find((x) => x.id === ctx.params.id)
      if (!c) return notFound(ctx)
      const body = (await ctx.body()) ?? {}
      if (body.reason !== undefined && (typeof body.reason !== 'string' || body.reason.length > 2000)) return ctx.fail(422, 'validation_failed', '请求参数不合法', { reason: '原因最多 2000 个字' })
      recordAdminAudit(ctx, { action: 'guard.case.suspend', resource_type: 'guard_case', resource_id: c.id })
      ctx.send(204)
    }),
    'POST /v1/guard/cases/:id/restore': idempotentRoute('guard_case_restore', (ctx) => {
      const c = cases.find((x) => x.id === ctx.params.id)
      if (!c) return notFound(ctx)
      recordAdminAudit(ctx, { action: 'guard.case.restore', resource_type: 'guard_case', resource_id: c.id })
      ctx.send(204)
    }),
    'POST /v1/guard/simulate': (ctx) => {
      ctx.send(200, {
        days: 7,
        rows: 18400,
        truncated: false,
        pass: 17900,
        observe: 120,
        would_honeypot: 80,
        would_block: 300,
        ips: 14,
        accounts: 2,
        by_reason: [
          { reason: 'datacenter_ip', count: 220 },
          { reason: 'rate_ip', count: 80 },
        ],
        top: [{ ip: '203.0.113.45', count: 140, reason: 'datacenter_ip', accounts: 1 }],
      })
    },
    'GET /v1/guard/search': (ctx) => {
      const q = (ctx.query.get('q') ?? '').trim().toLowerCase()
      if (q.length < 2 || q.length > 200) return ctx.fail(422, 'validation_failed', '请求参数不合法', { q: '输入 2 到 200 个字符' })
      if (/^\d+\.\d+\.\d+\.\d+$/.test(q)) return ctx.send(200, { hits: [{ kind: 'ip', key: q, label: q }] })
      ctx.send(200, { hits: users.filter((u) => u.email.includes(q)).map((u) => ({ kind: 'account', key: u.id, label: u.email })) })
    },
    'GET /v1/guard/profile/ip': (ctx) => {
      const ip = ctx.query.get('ip') ?? ''
      if (!/^\d+\.\d+\.\d+\.\d+$/.test(ip)) return ctx.fail(422, 'validation_failed', '请求参数不合法', { ip: '不是合法的 IP 地址' })
      ctx.send(200, {
        ip,
        net,
        pulls: 42,
        failures: 1,
        first: iso(5 * DAY),
        last: iso(3_600_000),
        accounts: users.slice(0, 2).map((u) => ({ user_id: u.id, email: u.email, pulls: 20, last: iso(3_600_000), verdict: verdicts.find((v) => v.user_id === u.id)?.verdict ?? '' })),
        families: [{ name: 'clash', n: 40 }],
        daily: [{ day: '2026-11-02', n: 20 }],
        events: guardEventsByIP(ip),
        gateway_history: gatewayRefs('ip', ip),
        listed: '',
        owner: ip.startsWith('198.51.100') ? '示例省示例市 示例大学计算中心' : '',
        geo: ip.startsWith('198.51.100') ? { country: '中国', region: '示例省', city: '示例市', isp: '教育网', display: '中国 示例省 示例市 教育网' } : ip.includes(':') ? { country: '示例国', region: 'Example State', city: 'Example City', isp: 'Example Hosting Ltd', display: '示例国 Example State Example City Example Hosting Ltd' } : { country: '', region: '', city: '', isp: '', display: '' },
        node: ip.startsWith('198.51.100')
          ? {
              defense: { ip, events: 6, last_seen: iso(7_200_000), blocked: false, level: 0, band: 'watch', score: 35 },
              holders: users.slice(0, 2).map((u) => ({ user_id: u.id, email: u.email, nodes: 2, days: 3, hits: 41, first: iso(3 * DAY), last: iso(3_600_000) })),
            }
          : null,
      })
    },
    'GET /v1/guard/profile/account/:user_id': (ctx) => {
      // Go 按 id 找任何账号：拦截记录的「账号」列链到用户表里的人，这里也认用户表
      const u = users.find((x) => x.id === ctx.params.user_id) ?? userStore.find((x) => x.id === ctx.params.user_id)
      if (!u) return notFound(ctx)
      ctx.send(200, {
        user_id: u.id,
        email: u.email,
        verdict: verdicts.find((v) => v.user_id === u.id) ?? null,
        cases: cases.filter((c) => c.user_id === u.id),
        ips: [{ ip: '203.0.113.45', net, pulls: 30, last: iso(3_600_000) }],
        families: [{ name: 'clash', n: 30 }],
        daily: [{ day: '2026-11-02', pulls: 30, failures: 0, ips: 6 }],
        recent: recentAccountFetches(u.id),
        gateway_history: gatewayRefs('user_id', u.id),
        node: {
          days: [
            { day: '2026-11-02', devices: 3, nodes: 2, bytes: 5_368_709_120 },
            { day: '2026-11-03', devices: 11, nodes: 3, bytes: 12_884_901_888 },
          ],
          nodes: [{ node_id: '00000000-0000-4000-8000-0000000000a1', name: '日本 东京 01', devices: 11, days: 2, last: iso(3_600_000), bytes: 18_253_611_008 }],
          flagged: [{ ip: '203.0.113.45', events: 6, last_seen: iso(7_200_000), blocked: true, level: 4, band: 'severe', score: 85 }],
        },
        logins: [
          { asn: 4134, country: 'CN', kind: 'isp', domestic: true, registered: true, hits: 3, first_at: iso(9 * DAY), last_at: iso(2 * DAY) },
          { asn: 16509, country: 'US', kind: 'datacenter', domestic: false, registered: false, hits: 5, first_at: iso(3 * DAY), last_at: iso(3_600_000) },
        ],
      })
    },
    'POST /v1/guard/trace-mark': async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const text = typeof body.text === 'string' ? body.text : ''
      if (text.trim() === '') return ctx.fail(422, 'validation_failed', '请求参数不合法', { text: '粘贴订阅内容，不超过 2 MiB' })
      const hit = /pdwm-[a-z2-7]{16}/.exec(text)
      const hits = hit ? [{ mark: hit[0], user_id: users[0]!.id, email: users[0]!.email, credential_id: randomUUID(), revoked: false }] : []
      if (hits.length > 0) recordAdminAudit(ctx, { action: 'guard.trace_mark', resource_type: 'guard_trace', resource_id: null })
      ctx.send(200, { hits })
    },
  },
}
