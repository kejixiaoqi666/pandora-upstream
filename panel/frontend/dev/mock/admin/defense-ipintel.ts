import type { MockContext, MockModule } from '../types.ts'
import { mockNow } from '../clock.ts'

// ---------------------------------------------------------------------------
// 安全 › IP 情报（镜像 security/handler/ip_intel.go + service/ip_intel.go）
// GET /v1/node-defense/ip-intel/summary?days=7|30、GET /v1/node-defense/ip-intel/sources?status&kind&category&q&sort&limit&offset
// 只读，没有幂等。种子确定性：IP 用文档保留段，单位名虚构。
// ---------------------------------------------------------------------------
const CATS = ['scan', 'probe', 'auth', 'datacenter', 'persistent', 'manual', 'other'] as const
type Cat = (typeof CATS)[number]
const DURS = ['lt_1h', 'lt_24h', 'lt_7d', 'ge_7d'] as const
const KINDS = ['datacenter', 'scanner', 'tor', 'isp', 'mobile', 'education', 'private', 'unknown'] as const
const SCENARIOS = ['reality_reject', 'tls_garbage', 'handshake_reset', 'slow_handshake', 'protocol_garbage', 'auth_fail', 'replay_hit', 'fallback_abuse', 'multi_port', 'handshake_throttled', 'syn_scan', 'scanner_fp']
const DAY = 86_400_000
type Status = 'live' | 'pending' | 'expired' | 'revoked'

interface Src {
  prefix: string
  kind: (typeof KINDS)[number]
  domestic: boolean
  asn: number
  asName: string
  owner: string
  ownerFrom: 'qqwry' | 'fallback' | ''
  status: Status
  liveUntilMs: number | null
  category: Cat
  origin: 'manual' | 'auto'
  bans: number
  maxStrikes: number
  setSeconds: number
  effSeconds: number
  firstBanMs: number
  lastBanMs: number
  actions: { scenario: string; events: number }[]
  daily: number[]
  servers: number
  lastSeenMs: number | null
}

const OWNERS: ReadonlyArray<readonly [string, 'qqwry' | 'fallback' | '', string]> = [
  ['示例云计算有限公司', 'qqwry', 'EXAMPLE-CLOUD'],
  ['样例数据中心', 'qqwry', 'SAMPLE-IDC'],
  ['测试网络科技', 'fallback', 'TESTNET-AS'],
  ['演示托管服务', 'fallback', 'DEMO-HOSTING'],
  ['', '', ''],
]

/** 简单的确定性伪随机，让种子每次一样 */
function rng(seed: number) {
  let s = seed
  return () => {
    s = (s * 1664525 + 1013904223) % 4294967296
    return s / 4294967296
  }
}

function seed(): Src[] {
  const r = rng(20261120)
  const now = mockNow()
  const out: Src[] = []
  for (let i = 0; i < 34; i++) {
    const v6 = i % 11 === 10
    const prefix = v6 ? `2001:db8:${(i + 1).toString(16)}::/64` : `${['203.0.113', '198.51.100', '192.0.2'][i % 3]}.${10 + i}/32`
    const kind = KINDS[Math.floor(r() * 5) === 0 ? Math.floor(r() * KINDS.length) : i % 4 === 0 ? 1 : 0]!
    const o = OWNERS[Math.floor(r() * OWNERS.length)]!
    const category = (i % 9 === 8 ? 'manual' : CATS[Math.floor(r() * 5)]) as Cat
    const bans = 1 + Math.floor(r() * r() * 5)
    const statusRoll = r()
    const status: Status = statusRoll < 0.28 ? 'live' : statusRoll < 0.38 ? 'pending' : statusRoll < 0.8 ? 'expired' : 'revoked'
    const lastBanAgo = status === 'live' ? r() * 20 * 3_600_000 : status === 'pending' ? r() * 3_600_000 : (1 + r() * 25) * DAY
    const ttl = [1800, 3600, 21_600, 86_400, 3 * 86_400][Math.floor(r() * 5)]!
    const evTotal = Math.floor(20 + r() * 4000)
    const daily = Array.from({ length: 30 }, (_, d) => (r() < 0.35 || d < 30 - Math.ceil((lastBanAgo + 3 * DAY) / DAY) ? 0 : Math.floor(r() * evTotal * 0.1)))
    const acts = SCENARIOS.map((s) => ({ scenario: s, events: Math.floor(r() * r() * evTotal) })).filter((a) => a.events > 0)
    acts.sort((a, b) => b.events - a.events || a.scenario.localeCompare(b.scenario))
    out.push({
      prefix,
      kind,
      domestic: kind === 'datacenter' && r() < 0.5,
      asn: o[2] ? 64_500 + (i % 8) : 0,
      asName: o[2],
      owner: v6 ? '' : o[0],
      ownerFrom: v6 ? '' : o[1],
      status,
      liveUntilMs: status === 'live' ? now + (1 + r() * 20) * 3_600_000 : null,
      category,
      origin: category === 'manual' ? 'manual' : 'auto',
      bans,
      maxStrikes: Math.max(1, bans - (r() < 0.3 ? 1 : 0)),
      setSeconds: ttl * bans,
      effSeconds: Math.floor(ttl * bans * (status === 'revoked' ? 0.3 : status === 'live' ? 0.8 : 1)),
      firstBanMs: now - lastBanAgo - (bans - 1) * 2 * DAY,
      lastBanMs: now - lastBanAgo,
      actions: acts.slice(0, 4),
      daily,
      servers: 1 + Math.floor(r() * 3),
      lastSeenMs: acts.length ? now - lastBanAgo + 600_000 : null,
    })
  }
  return out
}

const SOURCES = seed()
const kindName = (s: Src) => s.kind
const repeatOf = (s: Src) => s.bans >= 2 || s.maxStrikes >= 2

const err = (ctx: MockContext, fields: Record<string, string>) => ctx.send(422, { error: { code: 'validation_failed', message: '请求参数不合规', fields } })

function dayKey(ms: number): string {
  return new Date(ms + 8 * 3_600_000).toISOString().slice(0, 10)
}

function summary(ctx: MockContext) {
  const raw = ctx.query.get('days')
  const days = raw === null || raw === '' ? 30 : Number(raw)
  if (days !== 7 && days !== 30) return err(ctx, { days: '只能是 7 或 30' })
  const now = mockNow()
  const todayKey = dayKey(now)
  const trend = Array.from({ length: days }, (_, i) => {
    const key = dayKey(now - (days - 1 - i) * DAY)
    return { day: key, total: 0, by_cat: Object.fromEntries(CATS.map((c) => [c, 0])) as Record<Cat, number> }
  })
  const cats: Record<string, number> = {}
  const durs: Record<string, number> = {}
  // 每个来源按次数展开成若干条规则，落在最近一次封禁往前的若干天里
  for (const s of SOURCES) {
    for (let k = 0; k < s.bans; k++) {
      const at = s.lastBanMs - k * 2 * DAY
      const d = trend.find((t) => t.day === dayKey(at))
      if (!d) continue
      d.total++
      d.by_cat[s.category]++
      cats[s.category] = (cats[s.category] ?? 0) + 1
      if (s.status !== 'pending') {
        const ttl = Math.floor(s.setSeconds / s.bans)
        const b = ttl < 3600 ? 'lt_1h' : ttl < 86_400 ? 'lt_24h' : ttl < 7 * 86_400 ? 'lt_7d' : 'ge_7d'
        durs[b] = (durs[b] ?? 0) + 1
      }
    }
  }
  const kinds: Record<string, number> = {}
  for (const s of SOURCES) kinds[kindName(s)] = (kinds[kindName(s)] ?? 0) + 1
  const today = trend.find((t) => t.day === todayKey)?.total ?? 0
  const yesterday = trend.find((t) => t.day === dayKey(now - DAY))?.total ?? 0
  // 规则丢弃读节点状态的开机累计：当前各档位 L4 都是 monitor，没有真丢，只有「本来会丢」
  const wouldDrop = SOURCES.reduce((n, s) => n + s.daily.reduce((a, b) => a + b, 0), 0)
  ctx.send(200, {
    generated_at: new Date(now).toISOString(),
    days,
    cards: {
      active: SOURCES.filter((s) => s.status === 'live').length,
      new_today: today,
      new_yesterday: yesterday,
      repeat: SOURCES.filter(repeatOf).length,
      dropped: 0,
      would_drop: wouldDrop,
      longest_seconds: Math.max(0, ...SOURCES.map((s) => Math.floor(s.setSeconds / s.bans))),
      pending: SOURCES.filter((s) => s.status === 'pending').length,
    },
    trend,
    categories: CATS.map((c) => ({ key: c, n: cats[c] ?? 0 })),
    durations: DURS.map((k) => ({ key: k, n: durs[k] ?? 0 })),
    kinds: KINDS.map((k) => ({ key: k, n: kinds[k] ?? 0 })),
    policy: { mode: 'enforce', prefixes: 1402 },
    truncated: false,
  })
}

const STATUS_PARAMS = ['', 'live', 'pending', 'ended', 'repeat']
const SORTS = ['', 'recent', 'bans', 'duration']

function sources(ctx: MockContext) {
  const q = ctx.query
  const status = q.get('status') ?? ''
  const sort = q.get('sort') ?? ''
  if (!STATUS_PARAMS.includes(status)) return err(ctx, { status: '不是有效的状态' })
  if (!SORTS.includes(sort)) return err(ctx, { sort: '不是有效的排序' })
  const text = (q.get('q') ?? '').trim()
  if ([...text].length > 100) return err(ctx, { q: '搜索词太长' })
  const limit = Math.min(100, Math.max(1, Number(q.get('limit')) || 20))
  const offset = Math.max(0, Number(q.get('offset')) || 0)
  const kind = q.get('kind') ?? ''
  const category = q.get('category') ?? ''
  const needle = text.toLowerCase()
  const counts = { all: 0, live: 0, repeat: 0, pending: 0, ended: 0 }
  const kept: Src[] = []
  for (const s of SOURCES) {
    if (kind && s.kind !== kind) continue
    if (category && s.category !== category) continue
    if (needle && ![s.prefix, s.owner, s.asName, s.asn ? String(s.asn) : ''].some((v) => v.toLowerCase().includes(needle))) continue
    counts.all++
    if (s.status === 'live') counts.live++
    else if (s.status === 'pending') counts.pending++
    else counts.ended++
    if (repeatOf(s)) counts.repeat++
    const ok = status === '' || (status === 'repeat' ? repeatOf(s) : status === 'ended' ? s.status === 'expired' || s.status === 'revoked' : s.status === status)
    if (ok) kept.push(s)
  }
  if (sort === 'bans') kept.sort((a, b) => b.bans - a.bans)
  else if (sort === 'duration') kept.sort((a, b) => b.effSeconds - a.effSeconds)
  else kept.sort((a, b) => b.lastBanMs - a.lastBanMs)
  const iso = (ms: number | null) => (ms === null ? null : new Date(ms).toISOString())
  ctx.send(200, {
    total: kept.length,
    counts,
    truncated: false,
    sources: kept.slice(offset, offset + limit).map((s) => ({
      prefix: s.prefix,
      net: { kind: s.kind, confidence: s.kind === 'unknown' ? '' : 'high', domestic: s.domestic, asn: s.asn, as_name: s.asName, country: 'ZZ', evidence: [] },
      owner: s.owner,
      owner_from: s.ownerFrom,
      status: s.status,
      live_until: iso(s.liveUntilMs),
      category: s.category,
      origin: s.origin,
      bans: s.bans,
      max_strikes: s.maxStrikes,
      set_seconds: s.setSeconds,
      eff_seconds: s.effSeconds,
      first_ban: new Date(s.firstBanMs).toISOString(),
      last_ban: new Date(s.lastBanMs).toISOString(),
      actions: s.actions,
      events: s.actions.reduce((n, a) => n + a.events, 0),
      last_seen: iso(s.lastSeenMs),
      servers: s.servers,
      daily: s.daily,
    })),
  })
}

/** 窗口内的被封次数：每个来源的第 k 次封禁落在最近一次往前 2k 天（同 summary 的展开） */
function bansInWindow(s: Src, days: number, now: number): number {
  let n = 0
  for (let k = 0; k < s.bans; k++) if (now - (s.lastBanMs - k * 2 * DAY) < days * DAY) n++
  return n
}

/** 一个没被封过、但命中事件很多的来源，让「命中事件数」榜里有「没封过」的行 */
const UNBANNED = { prefix: '192.0.2.250/32', events: 48_210, throttled: 30_000, servers: 3 }

function topEntry(s: Src, days: number, now: number) {
  const events = s.daily.slice(-days).reduce((a, b) => a + b, 0)
  return {
    prefix: s.prefix,
    net: { kind: s.kind, confidence: s.kind === 'unknown' ? '' : 'high', domestic: s.domestic, asn: s.asn, as_name: s.asName, country: 'ZZ', evidence: [] },
    owner: s.owner,
    owner_from: s.ownerFrom,
    bans: bansInWindow(s, days, now),
    events,
    throttled: Math.floor(events * 0.6),
    servers: s.servers,
    last_seen: s.lastSeenMs === null ? null : new Date(s.lastSeenMs).toISOString(),
    live: s.status === 'live',
  }
}

function top(ctx: MockContext) {
  const raw = ctx.query.get('days')
  const days = raw === null || raw === '' ? 30 : Number(raw)
  if (days !== 7 && days !== 30) return err(ctx, { days: '只能是 7 或 30' })
  const now = mockNow()
  const all = SOURCES.map((s) => topEntry(s, days, now))
  const byBans = all
    .filter((e) => e.bans > 0)
    .sort((a, b) => b.bans - a.bans || a.prefix.localeCompare(b.prefix))
    .slice(0, 10)
  const unbanned = {
    prefix: UNBANNED.prefix,
    net: { kind: 'datacenter', confidence: 'high', domestic: false, asn: 64_510, as_name: 'SAMPLE-IDC', country: 'ZZ', evidence: [] },
    owner: '样例数据中心',
    owner_from: 'qqwry',
    bans: 0,
    events: UNBANNED.events,
    throttled: UNBANNED.throttled,
    servers: UNBANNED.servers,
    last_seen: new Date(now - 1_800_000).toISOString(),
    live: false,
  }
  const byEvents = [...all.filter((e) => e.events > 0), unbanned].sort((a, b) => b.events - a.events || a.prefix.localeCompare(b.prefix)).slice(0, 10)
  ctx.send(200, { generated_at: new Date(now).toISOString(), days, by_bans: byBans, by_events: byEvents })
}

export const ipIntelModule: MockModule = {
  routes: {
    'GET /v1/node-defense/ip-intel/top': (ctx) => top(ctx),
    'GET /v1/node-defense/ip-intel/summary': (ctx) => summary(ctx),
    'GET /v1/node-defense/ip-intel/sources': (ctx) => sources(ctx),
  },
}
