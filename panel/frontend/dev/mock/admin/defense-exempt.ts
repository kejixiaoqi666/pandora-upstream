import { randomUUID } from 'node:crypto'
import type { MockContext, MockResult } from '../types.ts'
import { servers } from './nodes-infra.ts'
import { recordAdminAudit } from './security.ts'
import { mockNow, mockDate } from '../clock.ts'

// ---------------------------------------------------------------------------
// 误判回放与豁免（镜像 node/handler/defense_exempt.go + service/defense_exempt.go、defense_replay.go）
// GET replay / GET exemptions / POST exemptions / DELETE exemptions/:id（写：要登录 + 幂等）
// 「自己的机器」标记（service/defense_own.go）：POST own-sources / DELETE own-sources/:id；不是豁免，见 replay()
// ---------------------------------------------------------------------------
const MIN_DAYS = 30
const MAX_LIFE_MS = 366 * 86_400_000
const MAX_MANUAL = 500
const MAX_OWN = 500
const NOTE_MAX = 200

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })

interface Addr {
  v6: boolean
  n: bigint
}
export interface Prefix extends Addr {
  bits: number
}

function parseV4(s: string): bigint | null {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(s)
  if (!m) return null
  let n = 0n
  for (const part of m.slice(1)) {
    if (Number(part) > 255) return null
    n = (n << 8n) | BigInt(part)
  }
  return n
}

function parseV6(s: string): bigint | null {
  if (!/^[0-9a-fA-F:]+$/.test(s) || s.split('::').length > 2) return null
  const [head = '', tail = ''] = s.split('::')
  const groups = (t: string) => (t === '' ? [] : t.split(':'))
  const h = groups(head)
  const t = groups(tail)
  const compressed = s.includes('::')
  if (compressed ? h.length + t.length > 7 : h.length !== 8) return null
  const all = compressed ? [...h, ...Array<string>(8 - h.length - t.length).fill('0'), ...t] : h
  let n = 0n
  for (const g of all) {
    if (g.length < 1 || g.length > 4) return null
    n = (n << 16n) | BigInt(`0x${g}`)
  }
  return n
}

function parseAddr(s: string): Addr | null {
  if (s.includes(':')) {
    const n = parseV6(s)
    return n === null ? null : { v6: true, n }
  }
  const n = parseV4(s)
  return n === null ? null : { v6: false, n }
}

const width = (a: Addr) => (a.v6 ? 128 : 32)
const mask = (a: Addr, bits: number): bigint => (bits === 0 ? 0n : (a.n >> BigInt(width(a) - bits)) << BigInt(width(a) - bits))

export function parsePrefix(raw: string): Prefix | null {
  const [addr = '', len, ...rest] = raw.split('/')
  if (rest.length > 0) return null
  const a = parseAddr(addr)
  if (!a) return null
  const bits = len === undefined ? width(a) : /^\d{1,3}$/.test(len) ? Number(len) : -1
  if (bits < 0 || bits > width(a)) return null
  return { ...a, bits, n: mask(a, bits) }
}

export const overlaps = (a: Prefix, b: Prefix): boolean => a.v6 === b.v6 && mask(a, Math.min(a.bits, b.bits)) === mask(b, Math.min(a.bits, b.bits))
const inV4 = (p: Prefix, net: string, bits: number): boolean => !p.v6 && overlaps(p, { ...(parseAddr(net) as Addr), bits })

/** Go 的 netip.Addr.IsGlobalUnicast 与 !IsPrivate：公网单播才能豁免 */
export function isPublic(p: Prefix): boolean {
  if (p.v6) {
    const top = Number(p.n >> 112n)
    if (p.n === 0n || p.n === 1n) return false // :: 与 ::1
    if ((top & 0xffc0) === 0xfe80 || (top & 0xff00) === 0xff00) return false // 链路本地、组播
    if ((top & 0xfe00) === 0xfc00) return false // fc00::/7 私网
    return true
  }
  return !(
    inV4(p, '0.0.0.0', 8) || inV4(p, '127.0.0.0', 8) || inV4(p, '169.254.0.0', 16) || inV4(p, '224.0.0.0', 4) || inV4(p, '255.255.255.255', 32) ||
    inV4(p, '10.0.0.0', 8) || inV4(p, '172.16.0.0', 12) || inV4(p, '192.168.0.0', 16)
  )
}

/** 与 parseExemptionPrefix 同：空串、非法、太宽（IPv4 短于 /16、IPv6 短于 /48）、非公网都回提示 */
function checkPrefix(raw: string): { p: Prefix } | { msg: string } {
  const s = raw.trim()
  if (s === '') return { msg: '必填：网段（如 203.0.113.0/24）或单个地址' }
  const p = parsePrefix(s)
  if (!p) return { msg: s.includes('/') ? '不是合法的网段，写成 203.0.113.0/24 或 2001:db8::/48' : '不是合法的地址或网段' }
  if (!p.v6 && p.bits < 16) return { msg: 'IPv4 网段不能比 /16 更宽，豁免范围太大等于关掉策略' }
  if (p.v6 && p.bits < 48) return { msg: 'IPv6 网段不能比 /48 更宽，豁免范围太大等于关掉策略' }
  if (!isPublic(p)) return { msg: '只能豁免公网地址' }
  return { p }
}

export const text = (p: Prefix): string => {
  if (!p.v6) {
    const o = [24n, 16n, 8n, 0n].map((sh) => String((p.n >> sh) & 255n))
    return `${o.join('.')}/${p.bits}`
  }
  const g = Array.from({ length: 8 }, (_, i) => ((p.n >> BigInt(112 - 16 * i)) & 0xffffn).toString(16))
  // 最长的连续零组压成 ::
  let best = { at: -1, len: 0 }
  for (let i = 0; i < 8; ) {
    if (g[i] !== '0') {
      i++
      continue
    }
    let j = i
    while (j < 8 && g[j] === '0') j++
    if (j - i > best.len) best = { at: i, len: j - i }
    i = j
  }
  const out = best.len >= 2 ? `${g.slice(0, best.at).join(':')}::${g.slice(best.at + best.len).join(':')}` : g.join(':')
  return `${out}/${p.bits}`
}

export interface Manual {
  id: string
  prefix: string
  note: string
  created_at: string
  expires_at: string | null
}

export const manual: Manual[] = [
  { id: randomUUID(), prefix: '192.0.2.0/24', note: '自家中转（香港）', created_at: new Date(mockNow() - 20 * 86400_000).toISOString(), expires_at: null },
  { id: randomUUID(), prefix: '198.51.100.200/32', note: '临时联调出口', created_at: new Date(mockNow() - 9 * 86400_000).toISOString(), expires_at: new Date(mockNow() - 2 * 86400_000).toISOString() },
]

export const active = (m: Manual): boolean => m.expires_at === null || Date.parse(m.expires_at) > mockNow()
const row = (m: Manual) => ({ ...m, active: active(m) })

export interface Own {
  id: string
  prefix: string
  note: string
  created_at: string
}

/** 「自己的机器」：种子是一台还没出现在回放里的备用落地机（同 Go 按 created_at 倒序） */
/** 按域名的豁免（00219）：假后端不真解析，登记时按域名稳定地编一个文档段地址 */
export interface Host {
  id: string
  hostname: string
  note: string
  created_at: string
  expires_at: string | null
  addrs: string[]
  resolved_at: string | null
  resolve_error: string
}
export const hosts: Host[] = [
  {
    id: randomUUID(),
    hostname: 'entry-sg.example.com',
    note: '自家新加坡入口（动态 IP）',
    created_at: new Date(mockNow() - 2 * 86400_000).toISOString(),
    expires_at: null,
    addrs: ['203.0.113.45'],
    resolved_at: new Date(mockNow() - 3 * 60_000).toISOString(),
    resolve_error: '',
  },
]
const HOST_RE = /^(?=.{1,253}$)([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/
const looksLikeHost = (v: string) => !v.includes('/') && !v.includes(':') && /[a-z]/i.test(v)
const hostRow = (h: Host) => ({ ...h, active: h.expires_at === null || Date.parse(h.expires_at) > mockNow() })

export const own: Own[] = [{ id: randomUUID(), prefix: '198.51.100.64/26', note: '自家落地机（备用）', created_at: new Date(mockNow() - 5 * 86400_000).toISOString() }]

/** 同 Go CreateOwnSource：宽窄、公网规则同豁免，文案换成标记的说法 */
const ownPrefixMsg = (msg: string): string => msg.replaceAll('，豁免范围太大等于关掉策略', '').replaceAll('豁免', '标记')

/** 同 Go riskOf：1 可以启用、3 警告、4 危险；只看会被封的来源（high_*） */
function riskOf(r: { observed_days: number; observed: boolean; high_uncovered: number }): number {
  if (r.high_uncovered > 0) return 4
  if (!r.observed || r.observed_days < MIN_DAYS) return 3
  return 1
}

/** 同 Go policyBlocks：「封国内机房」只封把握高的国内机房（云厂商） */
const policyBlocks = (c: Seen['cls']): boolean => c.kind === 'datacenter' && c.confidence === 'high' && c.domestic

interface Seen {
  source: string
  hits: number
  lastMin: number
  cls: { kind: string; confidence: string; domestic: boolean; asn: number; as_name: string; country: string; evidence: string[] }
}
const dc = (confidence: string, asn: number, as_name: string, evidence: string[]) => ({ kind: 'datacenter', confidence, domestic: true, asn, as_name, country: 'CN', evidence })

export function infraAddrs(): string[] {
  return [...new Set(servers.map((s) => s.public_ipv4).filter((a): a is string => !!a))].sort()
}

function seenSources(): Seen[] {
  const server = infraAddrs()[0] ?? '203.0.113.5'
  return [
    { source: '198.51.100.23', hits: 412, lastMin: 6, cls: dc('high', 45102, 'ALIBABA-CN-NET Alibaba US Technology Co., Ltd.', ['asn_vendor:ALIBABA', 'geo:datacenter']) },
    { source: server, hits: 1288, lastMin: 1, cls: dc('high', 132203, 'TENCENT-NET-AP Shenzhen Tencent Computer Systems Company Limited', ['asn_vendor:TENCENT']) },
    { source: '192.0.2.77', hits: 95, lastMin: 190, cls: dc('medium', 136958, 'UNICOM-GUANGZHOU-IDC China Unicom Guangdong IP network', ['asn_word:IDC']) },
    { source: '203.0.113.40', hits: 38, lastMin: 3 * 60, cls: dc('medium', 4837, 'CHINA169-IDC-BJ China Unicom Beijing', ['asn_word:IDC']) },
    { source: '2001:db8:77::/64', hits: 9, lastMin: 9 * 1440, cls: dc('high', 45090, 'TENCENT-NET-AP-CN', ['asn_vendor:TENCENT']) },
    { source: '198.51.100.150', hits: 1, lastMin: 5.5 * 1440, cls: dc('high', 37963, 'ALIBABA-CN-NET Hangzhou Alibaba Advertising Co.,Ltd.', ['asn_vendor:ALIBABA']) },
  ]
}

const OBSERVED_DAYS = 12

export function replay() {
  const now = mockNow()
  const manualPrefixes = manual.filter(active).map((m) => parsePrefix(m.prefix) as Prefix)
  const infra = infraAddrs().map((a) => parsePrefix(`${a}/32`) as Prefix)
  const marks = own.map((o) => ({ o, p: parsePrefix(o.prefix) as Prefix }))
  const src = seenSources().map((s) => {
    const p = parsePrefix(s.source.includes('/') ? s.source : `${s.source}/32`) as Prefix
    const srv = infra.find((i) => overlaps(i, p))
    const man = manualPrefixes.find((m) => overlaps(m, p))
    const strict = srv ? ('infra' as const) : man ? ('manual' as const) : ''
    // 自己的机器：只是标记，不是豁免
    const mark = strict ? undefined : marks.find((m) => overlaps(m.p, p))?.o
    return {
      strict,
      mark,
      row: {
        source: s.source,
        class: s.cls,
        first_seen: new Date(now - (OBSERVED_DAYS - 1) * 86400_000).toISOString(),
        last_seen: new Date(now - s.lastMin * 60_000).toISOString(),
        hits: s.hits,
        exemption: strict,
        exempt_note: srv ? `自家服务器 ${text(srv).split('/')[0]}` : man ? text(man) : '',
        own_id: mark ? mark.id : null,
        own_note: mark ? mark.note : '',
        blockable: policyBlocks(s.cls),
      },
    }
  })
  // 同 Go coveredStrict：自家服务器、人工豁免、标成自己的机器的排在后面
  const rank = (e: (typeof src)[number]) => (e.strict === '' && !e.mark ? 0 : 1)
  src.sort((a, b) => rank(a) - rank(b) || (a.row.class.confidence === 'high' ? 0 : 1) - (b.row.class.confidence === 'high' ? 0 : 1) || a.row.last_seen.localeCompare(b.row.last_seen) * -1)
  const uncovered = src.filter((e) => e.strict === '' && !e.mark)
  const blockable = uncovered.filter((e) => e.row.blockable)
  const reasons: string[] = []
  if (OBSERVED_DAYS < MIN_DAYS) reasons.push('观察期不足 30 天')
  if (blockable.length > 0) reasons.push('还有会被封的国内云厂商来源没有登记豁免，需要逐个确认')
  const counts = { high_uncovered: blockable.length }
  return {
    observed_since: new Date(now - OBSERVED_DAYS * 86400_000).toISOString(),
    observed_days: OBSERVED_DAYS,
    min_days: MIN_DAYS,
    domestic_total: src.length,
    uncovered: uncovered.length,
    high_uncovered: counts.high_uncovered,
    overseas_datacenter: 4,
    own_marked: src.filter((e) => e.mark).length,
    risk_level: riskOf({ observed: true, observed_days: OBSERVED_DAYS, ...counts }),
    gate_ok: reasons.length === 0,
    gate_reasons: reasons,
    sources: src.map((e) => e.row),
  }
}

async function createOwn(ctx: MockContext): Promise<MockResult> {
  const body = await ctx.body()
  if (!body) return err(400, 'bad_request', '请求体不是合法 JSON')
  const unknown = Object.keys(body).find((k) => !['prefix', 'note'].includes(k))
  if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
  const fields: Record<string, string> = {}
  const checked = checkPrefix(typeof body.prefix === 'string' ? body.prefix : '')
  if ('msg' in checked) fields.prefix = ownPrefixMsg(checked.msg)
  const note = typeof body.note === 'string' ? body.note.trim() : ''
  if ([...note].length > NOTE_MAX) fields.note = '备注最多 200 字'
  if (Object.keys(fields).length > 0 || 'msg' in checked) return err(422, 'validation_failed', '请求参数不合法', fields)
  const prefix = text(checked.p)
  if (own.length >= MAX_OWN) return err(409, 'conflict', '「自己的机器」标记已达上限，请先清理不用的')
  if (own.some((o) => o.prefix === prefix)) return err(422, 'validation_failed', '请求参数不合法', { prefix: '这个网段已经标记过了' })
  const o: Own = { id: randomUUID(), prefix, note, created_at: mockDate().toISOString() }
  own.unshift(o)
  recordAdminAudit(ctx, { action: 'node.defense_own.create', resource_type: 'node_defense_own_source', resource_id: o.id, reason: note })
  return { status: 201, body: o }
}

async function create(ctx: MockContext): Promise<MockResult> {
  const body = await ctx.body()
  if (!body) return err(400, 'bad_request', '请求体不是合法 JSON')
  const unknown = Object.keys(body).find((k) => !['prefix', 'note', 'expires_at'].includes(k))
  if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
  const fields: Record<string, string> = {}
  const checked = checkPrefix(typeof body.prefix === 'string' ? body.prefix : '')
  if ('msg' in checked) fields.prefix = checked.msg
  const note = typeof body.note === 'string' ? body.note.trim() : ''
  // 备注选填（11-10 起），只拦超长
  if ([...note].length > NOTE_MAX) fields.note = '备注最多 200 字'
  let expires: string | null = null
  if (body.expires_at !== null && body.expires_at !== undefined) {
    const t = typeof body.expires_at === 'string' ? Date.parse(body.expires_at) : NaN
    if (Number.isNaN(t)) return err(400, 'bad_request', 'expires_at 不是合法时间')
    if (t <= mockNow()) fields.expires_at = '到期时间必须在未来'
    else if (t > mockNow() + MAX_LIFE_MS) fields.expires_at = '到期时间最长一年；长期豁免请不填到期时间'
    else expires = new Date(t).toISOString()
  }
  const raw = typeof body.prefix === 'string' ? body.prefix.trim() : ''
  if (looksLikeHost(raw)) {
    delete fields.prefix
    const hostname = raw.toLowerCase().replace(/\.$/, '')
    if (!HOST_RE.test(hostname)) fields.prefix = '不是合法的域名'
    if (Object.keys(fields).length > 0) return err(422, 'validation_failed', '请求参数不合法', fields)
    if (manual.filter(active).length + hosts.length >= MAX_MANUAL) return err(409, 'conflict', '人工豁免已达上限，请先清理不用的')
    if (hosts.some((h) => h.hostname === hostname)) return err(422, 'validation_failed', '请求参数不合法', { prefix: '这个域名已经在豁免名单里' })
    const n = [...hostname].reduce((a, c) => (a * 31 + c.charCodeAt(0)) % 250, 7) + 1
    const h: Host = { id: randomUUID(), hostname, note, created_at: new Date(mockNow()).toISOString(), expires_at: expires, addrs: [`198.51.100.${n}`], resolved_at: new Date(mockNow()).toISOString(), resolve_error: '' }
    hosts.unshift(h)
    recordAdminAudit(ctx, { action: 'node.defense_exemption.create', resource_type: 'node_defense_exemption_host', resource_id: h.id })
    return { status: 201, body: hostRow(h) }
  }
  if (Object.keys(fields).length > 0) return err(422, 'validation_failed', '请求参数不合法', fields)
  if ('msg' in checked) return err(422, 'validation_failed', '请求参数不合法', fields)
  const prefix = text(checked.p)
  if (manual.filter(active).length >= MAX_MANUAL) return err(409, 'conflict', '人工豁免已达上限，请先清理不用的')
  if (manual.some((m) => m.prefix === prefix)) return err(422, 'validation_failed', '请求参数不合法', { prefix: '这个网段已经在豁免名单里' })
  const m: Manual = { id: randomUUID(), prefix, note, created_at: mockDate().toISOString(), expires_at: expires }
  manual.unshift(m)
  recordAdminAudit(ctx, { action: 'node.defense_exemption.create', resource_type: 'node_defense_exemption', resource_id: m.id })
  return { status: 201, body: row(m) }
}

export const defenseExemptRoutes = {
  'GET /v1/node-defense/replay': (ctx: MockContext) => ctx.send(200, replay()),
  'GET /v1/node-defense/exemptions': (ctx: MockContext) =>
    ctx.send(200, { manual: manual.map(row), infra: infraAddrs().map((a) => (a.includes(':') ? text(parsePrefix(`${a}/64`) as Prefix) : a)), own, hosts: hosts.map(hostRow) }),
  'POST /v1/node-defense/own-sources': async (ctx: MockContext) => {
    await ctx.idempotent('node_defense_own_create', () => createOwn(ctx))
  },
  'DELETE /v1/node-defense/own-sources/:id': async (ctx: MockContext) => {
    await ctx.idempotent('node_defense_own_delete', async () => {
      const body = (await ctx.body()) ?? {}
      const unknown = Object.keys(body).find((k) => k !== 'note')
      if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
      const note = typeof body.note === 'string' ? body.note.trim() : ''
      if ([...note].length > NOTE_MAX) return err(422, 'validation_failed', '请求参数不合法', { note: '原因最多 200 字' })
      const i = own.findIndex((o) => o.id === ctx.params.id)
      if (i < 0) return err(404, 'not_found', '资源不存在或无权访问')
      const [gone] = own.splice(i, 1)
      recordAdminAudit(ctx, { action: 'node.defense_own.delete', resource_type: 'node_defense_own_source', resource_id: gone!.id, reason: note })
      return { status: 204 }
    })
  },
  'POST /v1/node-defense/exemptions': async (ctx: MockContext) => {
    await ctx.idempotent('node_defense_exemption_create', () => create(ctx))
  },
  'DELETE /v1/node-defense/exemptions/:id': async (ctx: MockContext) => {
    await ctx.idempotent('node_defense_exemption_delete', async () => {
      const i = manual.findIndex((m) => m.id === ctx.params.id)
      const hi = hosts.findIndex((h) => h.id === ctx.params.id)
      if (i < 0 && hi < 0) return err(404, 'not_found', '资源不存在或无权访问')
      // 删也要原因；没有请求体等于没写原因
      const body = (await ctx.body()) ?? {}
      const unknown = Object.keys(body).find((k) => k !== 'note')
      if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
      const note = typeof body.note === 'string' ? body.note.trim() : ''
      if ([...note].length > NOTE_MAX) return err(422, 'validation_failed', '请求参数不合法', { note: '原因最多 200 字' })
      if (i < 0) {
        const [goneHost] = hosts.splice(hi, 1)
        recordAdminAudit(ctx, { action: 'node.defense_exemption.delete', resource_type: 'node_defense_exemption_host', resource_id: goneHost!.id, reason: note })
        return { status: 204 }
      }
      const [gone] = manual.splice(i, 1)
      recordAdminAudit(ctx, { action: 'node.defense_exemption.delete', resource_type: 'node_defense_exemption', resource_id: gone!.id, reason: note })
      return { status: 204 }
    })
  },
}
