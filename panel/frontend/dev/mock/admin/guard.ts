import { createHash, randomUUID } from 'node:crypto'
import type { MockContext, MockModule, MockResult, MockRoute } from '../types.ts'
import { geoOf } from './security-shared.ts'
import { recordAdminAudit } from './security-audit.ts'
import { setGuardHitSource } from './security-access.ts'
import { openTraceToken } from './security-trace.ts'
import { userStore } from './users.ts'
import { mockNow, mockDate } from '../clock.ts'

/**
 * 把用 ctx.send / ctx.fail 写响应的路由包进 ctx.idempotent（与 Go 的 k.Idempotency 同 scope）：
 * 截住这次响应当作结果交给幂等层，2xx 才可重放；guard-behavior.ts 也用它
 */
export function idempotentRoute(scope: string, route: MockRoute): MockRoute {
  return (ctx) =>
    ctx.idempotent(scope, async () => {
      let result: MockResult = { status: 500, body: { error: { code: 'internal_error', message: '服务暂时不可用，请稍后重试' } } }
      await route({
        ...ctx,
        send: (status, body) => {
          result = { status, body }
        },
        fail: (status, code, message, fields) => {
          result = { status, body: { error: { code, message, ...(fields ? { fields } : {}) } } }
        },
      })
      return result
    })
}


// ---------------------------------------------------------------------------
// 防御中心（镜像 guard/handler/handler.go + service/service.go）
// GET overview / settings / rules / events；PUT settings、POST rules、DELETE rules/:id 是写
// ---------------------------------------------------------------------------

const HOUR = 3_600_000
const sha = (s: string) => createHash('sha256').update(s).digest('hex')

interface Rule {
  id: string
  kind: 'ip' | 'ua' | 'token'
  action: 'deny' | 'allow'
  scope: 'subscription' | 'site' | 'all'
  value: string
  note: string
  created_at: string
  expires_at: string | null
  source: 'manual' | 'auto'
}

const settings = {
  mode: 'monitor' as 'monitor' | 'enforce',
  sub_ip_per_minute: 0,
  block_datacenter: true,
  block_scanner: false,
  score_observe: 30,
  score_honeypot: 60,
  score_block: 90,
  site_ip_per_minute: 0,
  site_block_datacenter: false,
  site_block_scanner: false,
  site_challenge: false,
  site_require_ipv4: false,
  sub_enum_limit: 0,
  sub_watermark: false,
  insider_group_sni: false,
  alert_hits_per_hour: 0,
  alert_leak_ips: 8,
  sub_daily_pull_limit: 0,
  auto_ban: false,
  block_report: false,
  auto_ban_hits: 30,
  auto_ban_minutes: 60,
  couse_disconnect: false,
  couse_disconnect_minutes: 5,
  updated_at: new Date(mockNow() - 2 * 86_400_000).toISOString(),
}

let onCouseDisable: (() => void) | null = null
export function setCouseDisableHook(fn: () => void) {
  onCouseDisable = fn
}

const ago = (ms: number) => new Date(mockNow() - ms).toISOString()
const manual = (r: Omit<Rule, 'id' | 'expires_at' | 'source'>): Rule => ({ id: randomUUID(), ...r, expires_at: null, source: 'manual' })

const rules: Rule[] = [
  manual({ kind: 'ip', action: 'deny', scope: 'all', value: '203.0.113.0/24', note: '机房段，反复扫订阅', created_at: ago(5 * 86_400_000) }),
  manual({ kind: 'ua', action: 'deny', scope: 'subscription', value: 'python-requests', note: '脚本拉取', created_at: ago(4 * 86_400_000) }),
  manual({ kind: 'ua', action: 'deny', scope: 'subscription', value: 'go-http-client', note: '', created_at: ago(4 * 86_400_000) }),
  manual({ kind: 'ip', action: 'allow', scope: 'all', value: '198.51.100.20', note: '公司出口', created_at: ago(3 * 86_400_000) }),
  manual({ kind: 'token', action: 'deny', scope: 'subscription', value: sha('leaked-token-example'), note: '已泄露的链接', created_at: ago(86_400_000) }),
  // 自动临时封禁的一条（照 Go 的 UpsertAutoBan：订阅范围的 IP 拦截、带到期时间、备注写次数与原因）
  { id: randomUUID(), kind: 'ip', action: 'deny', scope: 'subscription', value: '192.0.2.88', note: '自动封禁：10 分钟内坏请求 42 次（猜订阅链接）', created_at: ago(20 * 60_000), expires_at: new Date(mockNow() + 40 * 60_000).toISOString(), source: 'auto' },
]

const REASONS = ['ip_deny', 'ua_deny', 'token_deny', 'rate_ip', 'datacenter_ip', 'score_honeypot'] as const
const AS_NAMES = ['EXAMPLE-CLOUD-1', 'EXAMPLE-HOSTING-AS', 'DEMO-IDC-NET']
const UAS = ['python-requests/2.31.0', 'Go-http-client/1.1', 'curl/8.4.0', 'okhttp/4.12.0']
const IPS = ['203.0.113.45', '203.0.113.77', '192.0.2.88', '198.51.100.141']

interface Event {
  id: string
  request_id: string | null
  at: string
  scope: 'subscription' | 'site'
  verdict: 'would_block' | 'blocked' | 'observe' | 'would_honeypot' | 'honeypot' | 'challenged'
  reason: string
  ip: string
  user_agent: string
  token_hash: string
  detail: string
  user_id: string | null
  email: string
}

// 令牌 tok-0…tok-3 是用户表前四位的订阅（Go 按令牌哈希反查主人），tok-4…tok-6 认不出（扫描器乱猜的）
const tokenOwner = (i: number) => (i % 7 < 4 ? userStore[i % 7] : undefined)

const events: Event[] = Array.from({ length: 36 }, (_, i) => ({
  id: randomUUID(),
  request_id: i < 8 ? randomUUID() : null,
  at: new Date(mockNow() - (i * 37 + 3) * 60_000).toISOString(),
  scope: (i % 6 === 5 ? 'site' : 'subscription') as 'subscription' | 'site',
  // 每 4 条有 1 条是切拦截模式之后真拦下的（访问日志「被拦截」分段只看这些）
  verdict: (REASONS[i % REASONS.length] === 'score_honeypot' ? (i % 4 === 0 ? 'honeypot' : 'would_honeypot') : i % 4 === 0 ? 'blocked' : 'would_block') as Event['verdict'],
  reason: REASONS[i % REASONS.length]!,
  ip: IPS[i % IPS.length]!,
  user_agent: UAS[i % UAS.length]!,
  token_hash: sha(`tok-${i % 7}`).slice(0, 12),
  user_id: tokenOwner(i)?.id ?? null,
  email: tokenOwner(i)?.email ?? '',
  detail: REASONS[i % REASONS.length] === 'datacenter_ip' ? AS_NAMES[i % AS_NAMES.length]! : REASONS[i % REASONS.length] === 'score_honeypot' ? '65 分：ua_script、datacenter' : '',
}))

setGuardHitSource(() => events)

export const guardEventsByIP = (ip: string) => events.filter((e) => e.ip === ip)

/** 首页两张排行（照 Go security/service/top_hits.go）：命中规则的都算、观察不算；账号按令牌主人合并，认不出的只计条数；各取前 10 */
function topHits(hours: number) {
  const since = mockNow() - hours * HOUR
  const rows = events.filter((e) => e.verdict !== 'observe' && Date.parse(e.at) >= since)
  const ips = new Map<string, { hits: number; last: string }>()
  const accounts = new Map<string, { user_id: string; email: string; hits: number; last: string; tokens: Set<string> }>()
  let unknown = 0
  for (const e of rows) {
    const ip = ips.get(e.ip) ?? { hits: 0, last: e.at }
    ip.hits++
    if (e.at > ip.last) ip.last = e.at
    ips.set(e.ip, ip)
    if (!e.token_hash) continue
    if (!e.user_id) {
      unknown++
      continue
    }
    const a = accounts.get(e.user_id) ?? { user_id: e.user_id, email: e.email, hits: 0, last: e.at, tokens: new Set<string>() }
    a.hits++
    a.tokens.add(e.token_hash)
    if (e.at > a.last) a.last = e.at
    accounts.set(e.user_id, a)
  }
  const byHits = <T extends { hits: number; last: string }>(a: T, b: T) => b.hits - a.hits || b.last.localeCompare(a.last)
  return {
    hours,
    ips: [...ips.entries()].map(([ip, v]) => ({ ip, geo: geoOf(ip).geo, ...v })).sort(byHits).slice(0, 10),
    accounts: [...accounts.values()].map(({ tokens, ...a }) => ({ ...a, tokens: tokens.size })).sort(byHits).slice(0, 10),
    unknown_token_hits: unknown,
  }
}

function overview(hours: number) {
  const now = mockNow()
  // 与后端同口径：起点 = (现在 − hours 小时) 落到整点，排到当前小时，共 hours+1 根
  const start = Math.floor((now - hours * HOUR) / HOUR) * HOUR
  const zero = () => ({ pass: 0, would_block: 0, blocked: 0, observe: 0, would_honeypot: 0, honeypot: 0, challenged: 0 })
  const sub = { totals: zero(), trend: [] as unknown[], reasons: {} as Record<string, number> }
  for (let i = 0; i <= hours; i++) {
    const h = start + i * HOUR
    const day = new Date(h).getUTCHours()
    const pass = 40 + ((i * 17) % 55) + (day >= 12 && day <= 22 ? 60 : 0)
    const would = i % 5 === 0 ? 0 : 1 + (i % 4)
    const hp = i % 7 === 0 ? 1 : 0
    const obs = i % 3 === 0 ? 2 : 0
    sub.totals.pass += pass
    sub.totals.would_block += would
    sub.totals.would_honeypot += hp
    sub.totals.observe += obs
    if (would > 0) {
      const r = REASONS[i % 5]!
      sub.reasons[r] = (sub.reasons[r] ?? 0) + would
    }
    if (hp > 0) sub.reasons.score_honeypot = (sub.reasons.score_honeypot ?? 0) + hp
    if (obs > 0) sub.reasons.score_observe = (sub.reasons.score_observe ?? 0) + obs
    sub.trend.push({ hour: new Date(h).toISOString(), ...zero(), pass, would_block: would, would_honeypot: hp, observe: obs })
  }
  const site = { totals: zero(), trend: [] as unknown[], reasons: {} as Record<string, number> }
  for (let i = 0; i <= hours; i++) {
    const h = start + i * HOUR
    const pass = 6 + ((i * 5) % 14)
    const would = i % 9 === 0 ? 1 : 0
    site.totals.pass += pass
    site.totals.would_block += would
    if (would > 0) site.reasons.ip_deny = (site.reasons.ip_deny ?? 0) + would
    site.trend.push({ hour: new Date(h).toISOString(), ...zero(), pass, would_block: would })
  }
  return { mode: settings.mode, hours, scope: { subscription: sub, site } }
}

function normalize(kind: string, raw: string): string | null {
  const v = raw.trim()
  if (v === '') return null
  if (kind === 'ip') return /^(\d{1,3}\.){3}\d{1,3}(\/\d{1,2})?$/.test(v) || /^[0-9a-fA-F:]+(\/\d{1,3})?$/.test(v) ? v : null
  if (kind === 'ua') return [...v].length >= 2 && v.length <= 200 ? v.toLowerCase() : null
  if (kind === 'token') {
    if (/^[0-9a-fA-F]{64}$/.test(v)) return v.toLowerCase()
    return v.length >= 8 && v.length <= 200 ? sha(v) : null
  }
  return null
}

/** 照 Go 的 requireReason：选填，去空白后最多 200 个字（按字符数） */
function reasonProblem(raw: unknown): string | null {
  const n = typeof raw === 'string' ? [...raw.trim()].length : 0
  return n > 200 ? '修改原因最多 200 个字' : null
}

/** 照 Go 的 ruleTooWide：IPv4 前缀比 /16 短、IPv6 比 /32 短（不带前缀的单个地址不算宽） */
function tooWide(v: string): boolean {
  const [addr = '', bits] = v.split('/')
  if (bits === undefined) return false
  return Number(bits) < (addr.includes(':') ? 32 : 16)
}

/** 公网来源：排除回环、内网、链路本地、未指定（照 Go service 的 publicSource） */
function isPublicIp(ip: string): boolean {
  const v = ip.toLowerCase()
  if (v.includes(':')) return !(v === '::1' || v === '::' || v.startsWith('fe80:') || v.startsWith('fc') || v.startsWith('fd'))
  const [a = 0, b = 0] = v.split('.').map(Number)
  if (a === 127 || a === 10 || a === 0 || a >= 224) return false
  if (a === 192 && b === 168) return false
  if (a === 172 && b >= 16 && b <= 31) return false
  if (a === 169 && b === 254) return false
  return true
}

// 内鬼名单（只增不删）：邮箱 + IP，不参与判定
interface Insider {
  id: string
  kind: 'email' | 'ip'
  value: string
  label: string
  note: string
  created_at: string
}
// 内鬼组：当前在组的账号（入组、移出都只追加事件，这里只放当前状态）
const insiderAccounts: { user_id: string; email: string; reason: string; created_at: string }[] = []

const insiders: Insider[] = [
  { id: randomUUID(), kind: 'email', value: 'leaker.one@example.com', label: '内鬼账号', note: '', created_at: '2026-11-21T12:00:00.000Z' },
  { id: randomUUID(), kind: 'email', value: 'leaker.two@example.com', label: '待复核账号', note: '', created_at: '2026-11-21T12:00:00.000Z' },
  { id: randomUUID(), kind: 'ip', value: '203.0.113.77', label: '内鬼账号', note: '', created_at: '2026-11-21T12:00:00.000Z' },
]

export const guard: MockModule = {
  routes: {
    'GET /v1/guard/challenge': (ctx) => {
      ctx.send(200, { captcha: null })
    },
    'POST /v1/guard/challenge': (ctx) => {
      ctx.fail(403, 'captcha_required', '请先完成人机验证')
    },
    'GET /v1/guard/overview': (ctx) => {
      const n = Number(ctx.query.get('hours') ?? '24')
      if (!Number.isInteger(n) || n < 1 || n > 720) return ctx.fail(422, 'validation_failed', '请求参数不合法', { hours: '填 1 到 720' })
      ctx.send(200, overview(n))
    },
    'GET /v1/guard/top': (ctx) => {
      const n = Number(ctx.query.get('hours') ?? '24')
      if (!Number.isInteger(n) || n < 1 || n > 720) return ctx.fail(422, 'validation_failed', '请求参数不合法', { hours: '填 1 到 720' })
      ctx.send(200, topHits(n))
    },
    'GET /v1/guard/settings': (ctx) => ctx.send(200, { ...settings }),
    'PUT /v1/guard/settings': idempotentRoute('guard_settings_save', async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const mode = body.mode
      const per = body.sub_ip_per_minute
      const flags = ['block_datacenter', 'block_scanner', 'site_block_datacenter', 'site_block_scanner', 'site_challenge', 'site_require_ipv4', 'sub_watermark', 'insider_group_sni'] as const
      const nums = ['score_observe', 'score_honeypot', 'score_block', 'site_ip_per_minute', 'alert_hits_per_hour', 'alert_leak_ips', 'sub_enum_limit'] as const
      const fields: Record<string, string> = {}
      if (mode !== 'monitor' && mode !== 'enforce') fields.mode = '只能是监控或拦截'
      if (typeof per !== 'number' || !Number.isInteger(per) || per < 0 || per > 100000) fields.sub_ip_per_minute = '填 0 到 100000，0 表示不额外限制'
      // 照 Go 的 withBanDefaults + validateSettings：阈值与时长填 0 补缺省
      const isInt = (v: unknown): v is number => typeof v === 'number' && Number.isInteger(v)
      const daily = body.sub_daily_pull_limit
      const hits = body.auto_ban_hits === 0 ? 30 : body.auto_ban_hits
      const mins = body.auto_ban_minutes === 0 ? 60 : body.auto_ban_minutes
      const couseDisconnect = body.couse_disconnect === undefined ? false : body.couse_disconnect
      const couseMins = body.couse_disconnect_minutes === undefined || body.couse_disconnect_minutes === 0 ? 5 : body.couse_disconnect_minutes
      if (!isInt(daily) || daily < 0 || daily > 100000) fields.sub_daily_pull_limit = '填 0 到 100000，0 表示不限'
      if (!isInt(hits) || hits < 5 || hits > 10000) fields.auto_ban_hits = '填 5 到 10000'
      if (!isInt(mins) || mins < 5 || mins > 43200) fields.auto_ban_minutes = '填 5 到 43200 分钟（30 天）'
      if (typeof body.auto_ban !== 'boolean') fields.auto_ban = '格式不正确'
      if (typeof couseDisconnect !== 'boolean') fields.couse_disconnect = '格式不正确'
      if (!isInt(couseMins) || couseMins < 1 || couseMins > 60) fields.couse_disconnect_minutes = '填 1 到 60 分钟'
      const reasonMsg = reasonProblem(body.reason)
      if (reasonMsg) fields.reason = reasonMsg
      if (Object.keys(fields).length > 0) return ctx.fail(422, 'validation_failed', '请求参数不合法', fields)
      settings.mode = mode as 'monitor' | 'enforce'
      settings.sub_ip_per_minute = per as number
      for (const k of flags) {
        if (typeof body[k] !== 'boolean') fields[k] = '格式不正确'
      }
      for (const k of nums) {
        const v = body[k]
        if (typeof v !== 'number' || !Number.isInteger(v) || v < 0) fields[k] = '格式不正确'
      }
      if (Object.keys(fields).length > 0) return ctx.fail(422, 'validation_failed', '请求参数不合法', fields)
      for (const k of flags) settings[k] = body[k] as boolean
      for (const k of nums) settings[k] = body[k] as number
      settings.sub_daily_pull_limit = daily as number
      settings.auto_ban = body.auto_ban as boolean
      settings.block_report = body.block_report === true
      settings.auto_ban_hits = hits as number
      settings.auto_ban_minutes = mins as number
      const wasCouseOn = settings.couse_disconnect
      settings.couse_disconnect = couseDisconnect as boolean
      settings.couse_disconnect_minutes = couseMins as number
      if (wasCouseOn && !couseDisconnect) onCouseDisable?.()
      settings.updated_at = mockDate().toISOString()
      recordAdminAudit(ctx, { action: 'guard.settings.save', resource_type: 'guard_settings', resource_id: null, reason: String(body.reason ?? '').trim() })
      ctx.send(200, { ...settings })
    }),
    'GET /v1/guard/rules': (ctx) => {
      const kind = ctx.query.get('kind') ?? ''
      const action = ctx.query.get('action') ?? ''
      const scope = ctx.query.get('scope') ?? ''
      const q = (ctx.query.get('q') ?? '').trim().toLowerCase()
      const limit = Math.min(200, Math.max(1, Number(ctx.query.get('limit') ?? '50') || 50))
      const offset = Math.max(0, Number(ctx.query.get('offset') ?? '0') || 0)
      const rows = rules
        .filter((r) => (!kind || r.kind === kind) && (!action || r.action === action) && (!scope || r.scope === scope) && (!q || r.value.toLowerCase().includes(q) || r.note.toLowerCase().includes(q)))
        .sort((a, b) => b.created_at.localeCompare(a.created_at))
      ctx.send(200, { rules: rows.slice(offset, offset + limit), total: rows.length })
    },
    'POST /v1/guard/rules': idempotentRoute('guard_rule_add', async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const kind = String(body.kind ?? '')
      const action = String(body.action ?? '')
      const scope = String(body.scope ?? '')
      const values = Array.isArray(body.values) ? body.values.map(String) : []
      const fields: Record<string, string> = {}
      if (!['ip', 'ua', 'token'].includes(kind)) fields.kind = '类型不对'
      if (!['deny', 'allow'].includes(action)) fields.action = '动作不对'
      if (!['subscription', 'site', 'all'].includes(scope)) fields.scope = '范围不对'
      if (values.length === 0 || values.length > 1000) fields.values = '一次填 1 到 1000 条'
      const expMin = body.expires_minutes ?? 0
      if (typeof expMin !== 'number' || !Number.isInteger(expMin) || expMin < 0 || expMin > 525600) fields.expires_minutes = '填 0 到 525600 分钟（一年），0 表示永久'
      const expiresAt = typeof expMin === 'number' && expMin > 0 ? new Date(mockNow() + expMin * 60_000).toISOString() : null
      const reasonMsg = reasonProblem(body.reason)
      if (reasonMsg) fields.reason = reasonMsg
      if (Object.keys(fields).length > 0) return ctx.fail(422, 'validation_failed', '请求参数不合法', fields)
      const invalid: string[] = []
      let added = 0
      let existing = 0
      const seen = new Set<string>()
      let valid = 0
      for (const raw of values) {
        if (raw.trim() === '') continue
        const v = normalize(kind, raw)
        if (v === null) {
          invalid.push(raw.trim())
          continue
        }
        const wide = kind === 'ip' ? tooWide(v) : false
        if (wide) return ctx.fail(422, 'validation_failed', '请求参数不合法', { values: `网段太宽（${v}）：IPv4 不能比 /16 宽，IPv6 不能比 /32 宽` })
        valid++
        if (seen.has(v)) continue
        seen.add(v)
        if (rules.some((r) => r.kind === kind && r.action === action && r.scope === scope && r.value === v)) {
          existing++
          continue
        }
        rules.push({ id: randomUUID(), kind: kind as Rule['kind'], action: action as Rule['action'], scope: scope as Rule['scope'], value: v, note: String(body.note ?? '').trim(), created_at: mockDate().toISOString(), expires_at: expiresAt, source: 'manual' })
        added++
      }
      if (valid === 0) return ctx.fail(422, 'validation_failed', '请求参数不合法', { values: '没有一条能识别：IP 写单个地址或网段，UA 至少 2 个字符，令牌写原文或 64 位哈希' })
      recordAdminAudit(ctx, { action: 'guard.rule.add', resource_type: 'guard_rule', resource_id: null, reason: String(body.reason ?? '').trim() })
      ctx.send(201, { added, existing, invalid })
    }),
    // 溯源页「加入名单」：照 Go identity 的 TraceAddRule——令牌换明文 IP，拦截不收本机与内网，其余同 POST /v1/guard/rules
    'POST /v1/trace/rules': async (ctx: MockContext) => {
      const body = (await ctx.body()) ?? {}
      const action = String(body.action ?? '')
      const scope = String(body.scope ?? '')
      const fields: Record<string, string> = {}
      if (!['deny', 'allow'].includes(action)) fields.action = '动作不对'
      if (!['subscription', 'site', 'all'].includes(scope)) fields.scope = '范围不对'
      const expMin = body.expires_minutes ?? 0
      if (typeof expMin !== 'number' || !Number.isInteger(expMin) || expMin < 0 || expMin > 525600) fields.expires_minutes = '填 0 到 525600 分钟（一年），0 表示永久'
      const reasonMsg = reasonProblem(body.reason)
      if (reasonMsg) fields.reason = reasonMsg
      const ip = openTraceToken(String(body.token ?? ''), ctx.user.userId)
      if (!ip) fields.token = '已失效，请刷新列表后再试'
      else if (action === 'deny' && !isPublicIp(ip)) fields.action = '这是本机或内网地址，不是真实访客，不能拦截'
      if (Object.keys(fields).length > 0 || !ip) return ctx.fail(422, 'validation_failed', '请求参数不合法', fields)
      const exists = rules.some((r) => r.kind === 'ip' && r.action === action && r.scope === scope && r.value === ip)
      if (!exists) {
        // 走到这里 fields 为空，expMin 已校验过是整数；这里再收窄一次类型
        const minutes = typeof expMin === 'number' ? expMin : 0
        const expiresAt = minutes > 0 ? new Date(mockNow() + minutes * 60_000).toISOString() : null
        rules.push({ id: randomUUID(), kind: 'ip', action: action as Rule['action'], scope: scope as Rule['scope'], value: ip, note: String(body.note ?? '').trim(), created_at: mockDate().toISOString(), expires_at: expiresAt, source: 'manual' })
        recordAdminAudit(ctx, { action: 'guard.rule_add', resource_type: 'guard_rule', resource_id: null, reason: String(body.reason ?? '').trim() })
      }
      ctx.send(201, { existing: exists })
    },
    'DELETE /v1/guard/rules/:id': idempotentRoute('guard_rule_delete', async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const reasonMsg = reasonProblem(body.reason)
      if (reasonMsg) return ctx.fail(422, 'validation_failed', '请求参数不合法', { reason: reasonMsg })
      const i = rules.findIndex((r) => r.id === ctx.params.id)
      if (i < 0) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const [gone] = rules.splice(i, 1)
      recordAdminAudit(ctx, { action: 'guard.rule.delete', resource_type: 'guard_rule', resource_id: gone!.id, reason: String(body.reason ?? '').trim() })
      ctx.send(204)
    }),
    'GET /v1/guard/insiders': (ctx) => {
      const kind = ctx.query.get('kind') ?? ''
      const q = (ctx.query.get('q') ?? '').trim().toLowerCase()
      const limit = Math.min(200, Math.max(1, Number(ctx.query.get('limit') ?? '50') || 50))
      const offset = Math.max(0, Number(ctx.query.get('offset') ?? '0') || 0)
      const rows = insiders
        .filter((r) => (!kind || r.kind === kind) && (!q || r.value.includes(q) || r.label.toLowerCase().includes(q) || r.note.toLowerCase().includes(q)))
        .sort((a, b) => b.created_at.localeCompare(a.created_at))
      ctx.send(200, {
        insiders: rows.slice(offset, offset + limit),
        total: rows.length,
        emails: insiders.filter((r) => r.kind === 'email').length,
        ips: insiders.filter((r) => r.kind === 'ip').length,
      })
    },
    'GET /v1/guard/insider-accounts': (ctx) => ctx.send(200, { accounts: [...insiderAccounts] }),
    'POST /v1/guard/insider-accounts': async (ctx: MockContext) => {
      const body = (await ctx.body()) ?? {}
      const userID = String(body.user_id ?? '')
      if (userID === '') return ctx.fail(422, 'validation_failed', '请求参数不合法', { user_id: '缺少账号' })
      const reason = String(body.reason ?? '').trim()
      const added = !insiderAccounts.some((a) => a.user_id === userID)
      if (added) insiderAccounts.unshift({ user_id: userID, email: '', reason, created_at: mockDate().toISOString() })
      if (added) recordAdminAudit(ctx, { action: 'guard.insider_account.add', resource_type: 'user', resource_id: userID, reason })
      ctx.send(201, { added })
    },
    'POST /v1/guard/insider-accounts/:id/remove': async (ctx: MockContext) => {
      const body = (await ctx.body()) ?? {}
      const userID = ctx.params.id ?? ''
      const reason = String(body.reason ?? '').trim()
      const i = insiderAccounts.findIndex((a) => a.user_id === userID)
      if (i >= 0) {
        insiderAccounts.splice(i, 1)
        recordAdminAudit(ctx, { action: 'guard.insider_account.remove', resource_type: 'user', resource_id: userID, reason })
      }
      ctx.send(200, { removed: i >= 0 })
    },
    'POST /v1/guard/insiders': idempotentRoute('guard_insider_add', async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const entries = Array.isArray(body.entries) ? (body.entries as Record<string, unknown>[]) : []
      const fields: Record<string, string> = {}
      if (entries.length === 0 || entries.length > 1000) fields.entries = '一次填 1 到 1000 条'
      const reasonMsg = reasonProblem(body.reason)
      if (reasonMsg) fields.reason = reasonMsg
      if (Object.keys(fields).length > 0) return ctx.fail(422, 'validation_failed', '请求参数不合法', fields)
      const invalid: string[] = []
      let added = 0
      let existing = 0
      for (const e of entries) {
        const kind = e.kind === 'email' || e.kind === 'ip' ? e.kind : null
        const raw = String(e.value ?? '').trim()
        if (raw === '') continue
        const value = kind === 'email' ? raw.toLowerCase() : raw
        const ok = kind === 'email' ? /^[^@\s]+@[^@\s]+$/.test(value) : kind === 'ip' && (normalize('ip', value) !== null && !value.includes('/'))
        if (!kind || !ok) {
          invalid.push(raw)
          continue
        }
        if (insiders.some((r) => r.kind === kind && r.value === value)) existing += 1
        else {
          insiders.push({ id: randomUUID(), kind, value, label: String(e.label ?? '').trim(), note: String(body.note ?? '').trim(), created_at: mockDate().toISOString() })
          added += 1
        }
      }
      recordAdminAudit(ctx, { action: 'guard.insider.add', resource_type: 'guard_insider', resource_id: null, reason: String(body.reason ?? '').trim() })
      ctx.send(201, { added, existing, invalid })
    }),
    'GET /v1/guard/ip-analysis': (ctx) => {
      const days = Number(ctx.query.get('days') ?? '7')
      if (!Number.isInteger(days) || days < 1 || days > 30) return ctx.fail(422, 'validation_failed', '请求参数不合法', { days: '填 1 到 30' })
      const k = (key: string, ips: number, fetches: number, name = '') => ({ key, name, ips: ips * days, fetches: fetches * days })
      ctx.send(200, {
        days,
        ips: 640 * days,
        fetches: 9200 * days,
        truncated: false,
        kinds: [k('isp', 420, 6100), k('mobile', 130, 2100), k('datacenter', 60, 640), k('education', 20, 240), k('unknown', 10, 120)],
        regions: [k('domestic', 500, 7600), k('overseas', 135, 1600), k('unknown', 5, 0)],
        top_asns: [k('4134', 160, 2200, 'CHINANET-BACKBONE'), k('4837', 120, 1700, 'CHINA169-BACKBONE'), k('9808', 90, 1300, 'CMNET'), k('16509', 30, 330, 'AMAZON-02'), k('13335', 8, 60, 'CLOUDFLARENET')],
        countries: [k('CN', 500, 7600), k('US', 60, 700), k('JP', 40, 450), k('HK', 25, 330), k('SG', 10, 120)],
      })
    },
    'GET /v1/guard/probes': (ctx) => {
      const days = Number(ctx.query.get('days') ?? '7')
      if (!Number.isInteger(days) || days < 1 || days > 30) return ctx.fail(422, 'validation_failed', '请求参数不合法', { days: '填 1 到 30' })
      const now = mockNow()
      const row = (path: string, hits: number, sources: number, classes: [string, number][], ago: number) => ({
        path,
        hits: hits * days,
        sources: Math.min(sources * days, hits * days),
        classes: classes.map(([name, n]) => ({ name, n: n * days })),
        last_at: new Date(now - ago * 60_000).toISOString(),
      })
      const paths = [
        row('/.env', 120, 34, [['zgrab', 70], ['curl', 50]], 4),
        row('/wp-login.php', 80, 21, [['python-requests', 60], ['empty', 20]], 12),
        row('/phpmyadmin/index.php', 41, 9, [['curl', 41]], 55),
        row('/***/***', 16, 3, [['browser', 16]], 190),
        row('/actuator/health', 9, 5, [['go-http-client', 9]], 340),
      ]
      ctx.send(200, {
        days,
        hits: paths.reduce((s, p) => s + p.hits, 0),
        classes: [{ name: 'zgrab', n: 70 * days }, { name: 'curl', n: 91 * days }, { name: 'python-requests', n: 60 * days }, { name: 'empty', n: 20 * days }, { name: 'browser', n: 16 * days }, { name: 'go-http-client', n: 9 * days }].sort((a, b) => b.n - a.n),
        paths,
      })
    },
    'GET /v1/guard/events': (ctx) => {
      const scope = ctx.query.get('scope') ?? ''
      const verdict = ctx.query.get('verdict') ?? ''
      const limit = Math.min(200, Math.max(1, Number(ctx.query.get('limit') ?? '50') || 50))
      const offset = Math.max(0, Number(ctx.query.get('offset') ?? '0') || 0)
      const rows = events.filter((e) => (!scope || e.scope === scope) && (!verdict || e.verdict === verdict))
      ctx.send(200, { events: rows.slice(offset, offset + limit), total: rows.length })
    },
  },
}
