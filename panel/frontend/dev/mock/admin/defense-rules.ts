import type { MockContext, MockResult } from '../types.ts'
import { active, infraAddrs, isPublic, manual, overlaps, parsePrefix, replay, text, type Prefix } from './defense-exempt.ts'
import { servers } from './nodes-infra-servers.ts'
import { recordAdminAudit } from './security-audit.ts'
import { mockNow, mockDate } from '../clock.ts'

// ---------------------------------------------------------------------------
// 拦截规则与策略（镜像 node/handler/defense_rules.go + service/defense_rules.go、defense_compile.go）
// GET rules / POST rules / POST rules/:id/confirm / DELETE rules/:id / PUT policy（写：要登录 + 幂等）
// ---------------------------------------------------------------------------
const NOTE_MAX = 200
const HOUR = 3600
const DAY = 24 * HOUR
const TTL = { 4: [60, DAY], 5: [HOUR, 30 * DAY] } as const
const PROPOSAL_LIFE_MS = 7 * DAY * 1000
const POLICY_PREFIXES = 3409
const MODES = ['off', 'monitor', 'enforce']

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
const ago = (ms: number): string => new Date(mockNow() - ms).toISOString()
const later = (ms: number): string => new Date(mockNow() + ms).toISOString()

type Status = 'pending' | 'active' | 'revoked' | 'expired'
interface Ev {
  code: string
  points: number
  detail: string
}
interface Rule {
  id: number
  prefix: string
  level: 4 | 5
  reason: number
  origin: 'manual' | 'auto'
  status: Status
  note: string
  evidence: Ev[]
  strikes: number
  ttl_seconds: number
  permanent: boolean
  created_at: string
  expires_at: string
  activated_at: string | null
  confirmed_at: string | null
  revoked_at: string | null
}

const SCAN_EVIDENCE: Ev[] = [
  { code: 'score', points: 92, detail: 'severe' },
  { code: 'multi_port', points: 35, detail: '同一来源碰了本机多个端口' },
  { code: 'auth_attack', points: 15, detail: '认证失败或重放' },
  { code: 'probe_traffic', points: 10, detail: '握手异常、非协议字节或被拒绝的探测' },
  { code: 'server_spread', points: 10, detail: '同时试探 3 台服务器' },
]

let nextId = 6
const rules: Rule[] = [
  { id: 5, prefix: '198.51.100.23/32', level: 4, reason: 4, origin: 'auto', status: 'active', note: '', evidence: SCAN_EVIDENCE, strikes: 2, ttl_seconds: HOUR, permanent: false, created_at: ago(20 * 60_000), expires_at: later(40 * 60_000), activated_at: ago(20 * 60_000), confirmed_at: null, revoked_at: null },
  { id: 4, prefix: '203.0.113.88/32', level: 5, reason: 4, origin: 'auto', status: 'pending', note: '', evidence: SCAN_EVIDENCE, strikes: 4, ttl_seconds: 7 * DAY, permanent: false, created_at: ago(35 * 60_000), expires_at: later(PROPOSAL_LIFE_MS - 35 * 60_000), activated_at: null, confirmed_at: null, revoked_at: null },
  { id: 3, prefix: '203.0.113.250/32', level: 4, reason: 1, origin: 'manual', status: 'active', note: '联调时发现的爆破源', evidence: [], strikes: 1, ttl_seconds: 6 * HOUR, permanent: false, created_at: ago(2 * 3600_000), expires_at: later(4 * 3600_000), activated_at: ago(2 * 3600_000), confirmed_at: ago(2 * 3600_000), revoked_at: null },
  { id: 2, prefix: '192.0.2.171/32', level: 4, reason: 2, origin: 'auto', status: 'expired', note: '', evidence: SCAN_EVIDENCE, strikes: 1, ttl_seconds: 600, permanent: false, created_at: ago(5 * 3600_000), expires_at: ago(5 * 3600_000 - 600_000), activated_at: ago(5 * 3600_000), confirmed_at: null, revoked_at: null },
  { id: 1, prefix: '192.0.2.250/32', level: 4, reason: 1, origin: 'manual', status: 'revoked', note: '误封，已撤销', evidence: [], strikes: 1, ttl_seconds: HOUR, permanent: false, created_at: ago(30 * 3600_000), expires_at: ago(29 * 3600_000), activated_at: ago(30 * 3600_000), confirmed_at: ago(30 * 3600_000), revoked_at: ago(29.5 * 3600_000) },
]

const policy = { key: 'cn_datacenter', mode: 'monitor', revision: 1, note: '', updated_at: ago(3 * DAY * 1000) }
/** 外部情报灰名单策略（key=greylist）：只降级不封禁，没有误判回放门禁 */
const greyPolicy = { mode: 'monitor', revision: 2, note: '先观察一周', updated_at: ago(2 * DAY * 1000) }
const GREY_RULES = 412
const bundle = { seq: 7, issued_at: ago(4 * 60_000) }

function bump(): void {
  bundle.seq += 1
  bundle.issued_at = mockDate().toISOString()
}

const live = (r: Rule): boolean => r.status === 'pending' || r.status === 'active'
const view = (r: Rule): Rule => (r.status === 'active' && Date.parse(r.expires_at) <= mockNow() ? { ...r, status: 'expired' } : r)
const sweep = (): void => {
  for (const r of rules) if (live(r) && Date.parse(r.expires_at) <= mockNow()) r.status = 'expired'
}

/** 与 service.parseRulePrefix 同：单个 IPv4 写 /32、单个 IPv6 写 /64；IPv4 不比 /16 宽，IPv6 不比 /32 宽；只能封公网地址 */
function checkPrefix(raw: string): { p: Prefix } | { msg: string } {
  const s = raw.trim()
  if (s === '') return { msg: '必填：来源地址或网段（如 203.0.113.9 或 203.0.113.0/24）' }
  let p = parsePrefix(s)
  if (!p) return { msg: s.includes('/') ? '不是合法的网段' : '不是合法的地址或网段' }
  if (!s.includes('/') && p.v6) p = parsePrefix(`${s}/64`) as Prefix
  if (!p.v6 && p.bits < 16) return { msg: 'IPv4 网段不能比 /16 更宽；整段机房请用策略' }
  if (p.v6 && p.bits < 32) return { msg: 'IPv6 网段不能比 /32 更宽' }
  if (!isPublic(p)) return { msg: '只能封公网地址' }
  return { p }
}

/** 与豁免（自家服务器、有效的人工豁免）重叠返回说明 */
function exemptionConflict(p: Prefix): string {
  const own = infraAddrs().find((a) => overlaps(parsePrefix(a.includes(':') ? `${a}/64` : `${a}/32`) as Prefix, p))
  if (own) return `自家服务器 ${own}`
  const man = manual.filter(active).find((m) => overlaps(parsePrefix(m.prefix) as Prefix, p))
  return man ? man.prefix : ''
}

function bundleView() {
  sweep()
  const flying = rules.filter((r) => r.status === 'active')
  const dropped = flying.filter((r) => exemptionConflict(parsePrefix(r.prefix) as Prefix) !== '')
  const sent = flying.filter((r) => !dropped.includes(r))
  const policyCount = policy.mode === 'off' ? 0 : POLICY_PREFIXES
  const greyCount = greyPolicy.mode === 'off' ? 0 : GREY_RULES
  return {
    seq: bundle.seq,
    key_id: '9f3a1c7be2d04856',
    issued_at: bundle.issued_at,
    rules: sent.length + policyCount + greyCount,
    manual: sent.filter((r) => r.origin === 'manual').length,
    auto: sent.filter((r) => r.origin === 'auto').length,
    policy: policyCount,
    skipped: dropped.length,
    policy_mode: policy.mode,
    notes: dropped.map((r) => `规则 #${r.id} 与豁免重叠，未下发`),
  }
}

function overview() {
  sweep()
  const b = bundleView()
  const gate = replay()
  const now = mockNow()
  const order = (r: Rule) => (r.status === 'pending' ? 0 : live(r) ? 1 : 2)
  const list = rules
    .filter((r) => live(r) || Date.parse(r.revoked_at ?? r.expires_at) >= now - 7 * DAY * 1000)
    .map(view)
    .sort((a, c) => order(a) - order(c) || Date.parse(c.created_at) - Date.parse(a.created_at))
  const seqs = [b.seq, b.seq, 0, Math.max(1, b.seq - 1)]
  return {
    signer_ready: true,
    bundle: b,
    policy: { ...policy, intel_loaded: true, gate_ok: gate.gate_ok, gate_reasons: gate.gate_reasons, risk_level: gate.risk_level },
    greylist: {
      ...greyPolicy,
      rules: greyPolicy.mode === 'off' ? 0 : GREY_RULES,
      lists: [
        { name: 'grey_scanners', loaded: true, rows4: 318, rows6: 12, fetched_at: ago(50 * 60_000), last_success_at: ago(50 * 60_000), last_error: '', last_error_at: null, failures: 0, fell_back: false, stale: false },
        { name: 'grey_abuse', loaded: true, rows4: 94, rows6: 0, fetched_at: ago(30 * 3600_000), last_success_at: ago(30 * 3600_000), last_error: '下载超时', last_error_at: ago(20 * 60_000), failures: 3, fell_back: false, stale: true },
      ],
      crowdsec: { configured: true, entries: 4821, dropped: 0, synced_at: ago(40_000), last_error: '' },
    },
    pending: list.filter((r) => r.status === 'pending').length,
    rules: list,
    nodes: servers.slice(0, 4).map((s, i) => ({
      server_id: s.id,
      name: s.name,
      reported_at: new Date(now - [90_000, 140_000, 40 * 60_000, 200_000][i]!).toISOString(),
      rules_seq: seqs[i]!,
      rules_active: seqs[i] === 0 ? 0 : b.rules,
      rules_rejected: i === 3 ? 1 : 0,
      breaker_trips: 0,
      rule_drops: i === 0 ? 14 : 0,
      would_rule_drop: 20 + i * 7,
      grey_applied: greyPolicy.mode === 'enforce' ? 31 + i * 5 : 0,
      would_grey: greyPolicy.mode === 'monitor' ? 120 + i * 40 : 0,
    })),
  }
}

/** defense.ts 的服务器行要用：节点上报的规则状态与这里的规则包同口径 */
export function nodeRuleStats(i: number): { rules_seq: number; rules_active: number; rules_rejected: number; breaker_trips: number; rule_drops: number; would_rule_drop: number } {
  const o = overview().nodes[i]
  return o
    ? { rules_seq: o.rules_seq, rules_active: o.rules_active, rules_rejected: o.rules_rejected, breaker_trips: o.breaker_trips, rule_drops: o.rule_drops, would_rule_drop: o.would_rule_drop }
    : { rules_seq: 0, rules_active: 0, rules_rejected: 0, breaker_trips: 0, rule_drops: 0, would_rule_drop: 0 }
}

/** 总览结论层的规则计数（同 repo.DefenseRuleCounts）：待确认且没过期、生效且没过期、since 之后自动建的 */
export function ruleCounts(sinceMs: number): { pending: number; active: number; autoSince: number } {
  sweep()
  const now = mockNow()
  const fresh = (r: Rule) => Date.parse(r.expires_at) > now
  return {
    pending: rules.filter((r) => r.status === 'pending' && fresh(r)).length,
    active: rules.filter((r) => r.status === 'active' && fresh(r)).length,
    autoSince: rules.filter((r) => r.origin === 'auto' && Date.parse(r.created_at) >= sinceMs).length,
  }
}

/** 来源此刻生效的规则（同 rankDefenseSources：取级别最高、同级到期最晚的一条）；source 是总览里的来源键 */
export function activeRuleFor(source: string): { level: number; expires_at: string; permanent: boolean } | null {
  sweep()
  const key = source.includes('/') ? source : `${source}/32`
  let best: Rule | null = null
  for (const r of rules) {
    if (r.status !== 'active' || r.prefix !== key) continue
    if (!best || r.level > best.level || (r.level === best.level && Date.parse(r.expires_at) > Date.parse(best.expires_at))) best = r
  }
  return best ? { level: best.level, expires_at: best.expires_at, permanent: best.permanent } : null
}

async function create(ctx: MockContext): Promise<MockResult> {
  const body = await ctx.body()
  if (!body) return err(400, 'bad_request', '请求体不是合法 JSON')
  const unknown = Object.keys(body).find((k) => !['prefix', 'level', 'ttl_seconds', 'permanent', 'note'].includes(k))
  if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
  if ((body.level !== undefined && typeof body.level !== 'number') || (body.ttl_seconds !== undefined && typeof body.ttl_seconds !== 'number') || (body.permanent !== undefined && typeof body.permanent !== 'boolean')) {
    return err(400, 'bad_request', '字段类型不对')
  }
  const fields: Record<string, string> = {}
  const checked = checkPrefix(typeof body.prefix === 'string' ? body.prefix : '')
  if ('msg' in checked) fields.prefix = checked.msg
  const level = body.level
  const permanent = body.permanent === true
  const ttl = permanent ? TTL[5][1] : typeof body.ttl_seconds === 'number' ? body.ttl_seconds : 0
  if (level !== 4 && level !== 5) fields.level = '级别只能是 4（临时丢弃）或 5（长期封禁）'
  else if (permanent && level !== 5) fields.ttl = '只有 L5（长期封禁）可以设为永久'
  else if (!permanent && (ttl < TTL[level][0] || ttl > TTL[level][1])) fields.ttl = '有效期超出范围：L4 为 1 分钟到 24 小时，L5 为 1 小时到 30 天，或选永久'
  const note = typeof body.note === 'string' ? body.note.trim() : ''
  // 原因选填（11-10 起），只拦超长
  if ([...note].length > NOTE_MAX) fields.note = '备注最多 200 字'
  if (Object.keys(fields).length > 0 || 'msg' in checked || (level !== 4 && level !== 5)) return err(422, 'validation_failed', '请求参数不合法', fields)
  sweep()
  const conflict = exemptionConflict(checked.p)
  if (conflict) return err(422, 'validation_failed', '请求参数不合法', { prefix: `与豁免重叠，不能封：${conflict}` })
  const prefix = text(checked.p)
  if (rules.some((r) => live(r) && r.prefix === prefix && r.level === level)) return err(409, 'conflict', '这个网段已经有一条同级别的在途规则')
  const nowIso = mockDate().toISOString()
  const r: Rule = {
    id: nextId++, prefix, level, reason: 1, origin: 'manual', status: 'active', note, evidence: [], strikes: 1, ttl_seconds: ttl, permanent,
    created_at: nowIso, expires_at: permanent ? '9999-12-31T00:00:00Z' : later(ttl * 1000), activated_at: nowIso, confirmed_at: nowIso, revoked_at: null,
  }
  rules.unshift(r)
  bump()
  recordAdminAudit(ctx, { action: 'node.defense_rule.create', resource_type: 'node_defense_rule', resource_id: String(r.id) })
  return { status: 201, body: r }
}

async function confirm(ctx: MockContext): Promise<MockResult> {
  const id = Number(ctx.params.id)
  if (!Number.isInteger(id) || id <= 0) return err(404, 'not_found', '资源不存在或无权访问')
  const body = (await ctx.body()) ?? {}
  const unknown = Object.keys(body).find((k) => k !== 'ttl_seconds' && k !== 'note')
  if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
  const r = rules.find((x) => x.id === id)
  if (!r) return err(404, 'not_found', '资源不存在或无权访问')
  // 原因选填：与 Go 的 requireDefenseReason 同口径，超长在碰规则之前回 422
  const note = typeof body.note === 'string' ? body.note.trim() : ''
  if ([...note].length > NOTE_MAX) return err(422, 'validation_failed', '请求参数不合法', { note: '原因最多 200 字' })
  if (r.status !== 'pending' || Date.parse(r.expires_at) <= mockNow()) return err(409, 'conflict', '这条提议已经处理过或已过期')
  let ttl = r.ttl_seconds
  if (typeof body.ttl_seconds === 'number' && body.ttl_seconds !== 0) {
    if (body.ttl_seconds < TTL[5][0] || body.ttl_seconds > TTL[5][1]) return err(422, 'validation_failed', '请求参数不合法', { ttl: '有效期超出该级别允许的范围' })
    ttl = body.ttl_seconds
  }
  const conflict = exemptionConflict(parsePrefix(r.prefix) as Prefix)
  if (conflict) return err(409, 'conflict', `该前缀现在与豁免重叠，不能封：${conflict}`)
  const nowIso = mockDate().toISOString()
  Object.assign(r, { status: 'active', ttl_seconds: ttl, activated_at: nowIso, confirmed_at: nowIso, expires_at: later(ttl * 1000) })
  bump()
  recordAdminAudit(ctx, { action: 'node.defense_rule.confirm', resource_type: 'node_defense_rule', resource_id: String(r.id), reason: note })
  return { status: 200, body: r }
}

async function revoke(ctx: MockContext): Promise<MockResult> {
  const id = Number(ctx.params.id)
  const r = Number.isInteger(id) && id > 0 ? rules.find((x) => x.id === id) : undefined
  sweep()
  if (!r || !live(r)) return err(404, 'not_found', '资源不存在或无权访问')
  // 原因选填：没有请求体按没写原因处理（同 Go 的 revokeDefenseRule）
  const body = (await ctx.body()) ?? {}
  const unknown = Object.keys(body).find((k) => k !== 'note')
  if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
  const note = typeof body.note === 'string' ? body.note.trim() : ''
  if ([...note].length > NOTE_MAX) return err(422, 'validation_failed', '请求参数不合法', { note: '原因最多 200 字' })
  r.status = 'revoked'
  r.revoked_at = mockDate().toISOString()
  bump()
  recordAdminAudit(ctx, { action: 'node.defense_rule.revoke', resource_type: 'node_defense_rule', resource_id: String(r.id), reason: note })
  return { status: 204 }
}

const RISK_NAMES: Record<number, string> = { 1: '可以启用', 3: '警告', 4: '危险' }
const RISK_CONFIRM_TEXT = '确认开启'

/** 同 Go checkEnforceAck：1 级直接过；等级对不上 409；3 级起要原因；4 级还要确认语 */
function checkEnforceAck(level: number, ack: { level: number; confirmText: string }, note: string): MockResult | null {
  if (level <= 1) return null
  if (ack.level !== level) return err(409, 'conflict', `现在的风险等级是 ${level} 级（${RISK_NAMES[level]}），请按这个等级重新确认`)
  const fields: Record<string, string> = {}
  if (level >= 3 && note.trim() === '') fields.note = '风险等级为警告及以上，必须写开启原因'
  if (level === 4 && ack.confirmText.trim() !== RISK_CONFIRM_TEXT) fields.confirm_text = `请输入「${RISK_CONFIRM_TEXT}」`
  return Object.keys(fields).length > 0 ? err(422, 'validation_failed', '请求参数不合法', fields) : null
}

async function putPolicy(ctx: MockContext): Promise<MockResult> {
  const body = await ctx.body()
  if (!body) return err(400, 'bad_request', '请求体不是合法 JSON')
  const unknown = Object.keys(body).find((k) => !['key', 'mode', 'note', 'ack_level', 'confirm_text'].includes(k))
  if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
  // 同 Go policyRequest：ack_level 是整数、confirm_text 是字符串，类型不对是 JSON 解码失败
  if ((body.ack_level !== undefined && !Number.isInteger(body.ack_level)) || (body.confirm_text !== undefined && typeof body.confirm_text !== 'string')) {
    return err(400, 'bad_request', '请求体不是合法的 JSON')
  }
  const ack = { level: (body.ack_level as number | undefined) ?? 0, confirmText: (body.confirm_text as string | undefined) ?? '' }
  const fields: Record<string, string> = {}
  const key = body.key === undefined ? 'cn_datacenter' : body.key
  if (key !== 'cn_datacenter' && key !== 'greylist') fields.key = '只能是 cn_datacenter 或 greylist'
  const mode = typeof body.mode === 'string' ? body.mode : ''
  if (!MODES.includes(mode)) fields.mode = '取值只能是 off、monitor 或 enforce'
  const note = typeof body.note === 'string' ? body.note.trim() : ''
  if ([...note].length > NOTE_MAX) fields.note = '原因最多 200 字'
  if (Object.keys(fields).length > 0) return err(422, 'validation_failed', '请求参数不合法', fields)
  if (key === 'greylist') {
    const same = { key, mode: greyPolicy.mode, revision: greyPolicy.revision, note: greyPolicy.note, updated_at: greyPolicy.updated_at, intel_loaded: true, gate_ok: true, gate_reasons: [] as string[], risk_level: 0 }
    if (mode === greyPolicy.mode) return { status: 200, body: same }
    Object.assign(greyPolicy, { mode, note, revision: greyPolicy.revision + 1, updated_at: mockDate().toISOString() })
    bump()
    recordAdminAudit(ctx, { action: 'node.defense_policy.update', resource_type: 'node_defense_policy', resource_id: null, reason: note })
    return { status: 200, body: { ...same, mode, revision: greyPolicy.revision, note, updated_at: greyPolicy.updated_at } }
  }
  // PUT 的回包同 Go policyFrom：没有门禁与风险读数（gate_ok false、risk_level 0）
  const out = { key: policy.key, mode: policy.mode, revision: policy.revision, note: policy.note, updated_at: policy.updated_at, intel_loaded: false, gate_ok: false, gate_reasons: [] as string[], risk_level: 0 }
  if (mode === policy.mode) return { status: 200, body: out }
  if (mode === 'enforce') {
    const refused = checkEnforceAck(replay().risk_level, ack, note)
    if (refused) return refused
  }
  Object.assign(policy, { mode, note, revision: policy.revision + 1, updated_at: mockDate().toISOString() })
  bump()
  recordAdminAudit(ctx, { action: 'node.defense_policy.update', resource_type: 'node_defense_policy', resource_id: null, reason: note })
  return { status: 200, body: { ...out, mode, revision: policy.revision, note, updated_at: policy.updated_at } }
}

export const defenseRulesRoutes = {
  'GET /v1/node-defense/rules': (ctx: MockContext) => ctx.send(200, overview()),
  'POST /v1/node-defense/rules': async (ctx: MockContext) => {
    await ctx.idempotent('node_defense_rule_create', () => create(ctx))
  },
  'POST /v1/node-defense/rules/:id/confirm': async (ctx: MockContext) => {
    await ctx.idempotent('node_defense_rule_confirm', () => confirm(ctx))
  },
  'DELETE /v1/node-defense/rules/:id': async (ctx: MockContext) => {
    await ctx.idempotent('node_defense_rule_revoke', () => revoke(ctx))
  },
  'PUT /v1/node-defense/policy': async (ctx: MockContext) => {
    await ctx.idempotent('node_defense_policy_update', () => putPolicy(ctx))
  },
}
