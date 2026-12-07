import type { Json, MockContext, MockModule, MockResult } from '../types.ts'
import { defenseExemptRoutes } from './defense-exempt.ts'
import { activeRuleFor, defenseRulesRoutes, nodeRuleStats, ruleCounts } from './defense-rules.ts'
import { pools } from './nodes-infra.ts'
import { servers } from './nodes-infra-servers.ts'
import { nodeTrafficRows } from './nodes.ts'
import { poolIDsOfServer } from './nodes-rules.ts'
import { ipIntelFetchPaused } from './security.ts'
import { recordAdminAudit } from './security-audit.ts'
import { defenseHourlyDays } from './system.ts'
import { mockNow, mockDate } from '../clock.ts'

// ---------------------------------------------------------------------------
// 节点防御（镜像 node/handler/defense.go + service/defense_settings.go）
// GET overview / GET settings / PUT settings（要登录 + 幂等("node_defense_settings")）
// ---------------------------------------------------------------------------
const MODES = ['off', 'monitor', 'enforce'] as const
type Mode = (typeof MODES)[number]
const FIELDS = ['mode', 'level2', 'level3', 'level4', 'level5'] as const
/** 原因与策略表同口径：选填，最多 200 字（按字符计） */
const NOTE_MAX = 200

interface Settings {
  mode: Mode
  level2: Mode
  level3: Mode
  level4: Mode
  level5: Mode
  revision: number
  note: string
  updated_at: string
}

// 与 00072 的种子行一致：总开关与 L2 强制执行，L3–L5 仅观察；00080 之前没有原因，种子为空串
const settings: Settings = { mode: 'enforce', level2: 'enforce', level3: 'monitor', level4: 'monitor', level5: 'monitor', revision: 1, note: '', updated_at: new Date(mockNow() - 3 * 86400_000).toISOString() }

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
const RANK: Record<Mode, number> = { off: 0, monitor: 1, enforce: 2 }
const lower = (a: Mode, b: Mode): Mode => (RANK[a] <= RANK[b] ? a : b)

/** 与 Go 的 UpdateDefenseSettings 同：五项都要给且取值合法、原因选填但 ≤200 字，否则整份 422 并按字段指出；内容没变不推进修订号 */
async function putSettings(ctx: MockContext): Promise<MockResult> {
  const body = await ctx.body()
  if (!body) return err(400, 'bad_request', '请求体不是合法 JSON')
  const unknown = Object.keys(body).find((k) => !(FIELDS as readonly string[]).includes(k) && k !== 'note')
  if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
  const fields: Record<string, string> = {}
  for (const f of FIELDS) if (!(MODES as readonly unknown[]).includes(body[f])) fields[f] = '取值只能是 off、monitor 或 enforce'
  const note = typeof body.note === 'string' ? body.note.trim() : ''
  if ([...note].length > NOTE_MAX) fields.note = `原因最多 ${NOTE_MAX} 字`
  if (Object.keys(fields).length > 0) return err(422, 'validation_failed', '防御开关取值不合法', fields)
  const next = Object.fromEntries(FIELDS.map((f) => [f, body[f] as Mode])) as Pick<Settings, (typeof FIELDS)[number]>
  if (FIELDS.every((f) => settings[f] === next[f])) return { status: 200, body: { ...settings } }
  Object.assign(settings, next, { revision: settings.revision + 1, note, updated_at: mockDate().toISOString() })
  recordAdminAudit(ctx, { action: 'node.defense_settings.update', resource_type: 'node_defense', resource_id: null, reason: note })
  return { status: 200, body: { ...settings } }
}

// ---------------------------------------------------------------------------
// 按权限组覆盖（镜像 node/handler/defense_rules.go 的 groups 路由与 service 的合并规则）
// ---------------------------------------------------------------------------
interface GroupRow {
  pool_id: string
  mode: Mode
  level2: Mode
  level3: Mode
  level4: Mode
  level5: Mode
  revision: number
  note: string
  updated_at: string
}

/** 种子：灰度池单独降一档（L3 关闭），其余池跟随全局 */
const groupRows: GroupRow[] = []
const findPool = (id: string) => pools.find((p) => p.id === id)
const groupDTO = (g: GroupRow) => ({
  ...g,
  pool_name: findPool(g.pool_id)?.name ?? '未知权限组',
  disabled: findPool(g.pool_id)?.status === 'disabled',
})

/** 与 Go 的逐级取最保守一致 */
const mergeModes = (...ms: Mode[]): Mode => ms.reduce((a, b) => lower(a, b))

/** 一台服务器的有效开关：全局与它挂着的各池覆盖逐级取最保守；pushRevision 取最大 */
function effectiveFor(serverId: string) {
  const ps = pools.filter((p) => poolIDsOfServer(serverId).includes(p.id))
  const rows = groupRows.filter((g) => ps.some((p) => p.id === g.pool_id))
  if (rows.length === 0) return { mode: settings.mode, level2: settings.level2, level3: settings.level3, level4: settings.level4, level5: settings.level5, pools: 0, revision: settings.revision }
  return {
    mode: mergeModes(settings.mode, ...rows.map((r) => r.mode)),
    level2: mergeModes(settings.level2, ...rows.map((r) => r.level2)),
    level3: mergeModes(settings.level3, ...rows.map((r) => r.level3)),
    level4: mergeModes(settings.level4, ...rows.map((r) => r.level4)),
    level5: mergeModes(settings.level5, ...rows.map((r) => r.level5)),
    pools: rows.length,
    revision: settings.revision,
  }
}

function putGroup(ctx: MockContext): MockResult | Promise<MockResult> {
  return (async () => {
    const body = await ctx.body()
    if (!body) return err(400, 'bad_request', '请求体不是合法 JSON')
    const allowed = ['pool_id', 'mode', 'level2', 'level3', 'level4', 'level5', 'note']
    const unknown = Object.keys(body).find((k) => !allowed.includes(k))
    if (unknown) return err(400, 'bad_request', `未知字段 ${unknown}`)
    const fields: Record<string, string> = {}
    const poolId = typeof body.pool_id === 'string' ? body.pool_id : ''
    const p = findPool(poolId)
    if (!p || p.status === 'disabled') fields.pool_id = '权限组不存在或已停用'
    for (const f of FIELDS) if (!(MODES as readonly unknown[]).includes(body[f])) fields[f] = '取值只能是 off、monitor 或 enforce'
    const note = typeof body.note === 'string' ? body.note.trim() : ''
    if ([...note].length > NOTE_MAX) fields.note = `原因最多 ${NOTE_MAX} 字`
    if (Object.keys(fields).length > 0) return err(422, 'validation_failed', '请求参数不合法', fields)
    const next = Object.fromEntries(FIELDS.map((f) => [f, body[f] as Mode])) as Pick<GroupRow, (typeof FIELDS)[number]>
    const cur = groupRows.find((g) => g.pool_id === poolId)
    if (cur && FIELDS.every((f) => cur[f] === next[f])) return { status: 200, body: groupDTO(cur) }
    if (cur) {
      Object.assign(cur, next, { revision: cur.revision + 1, note, updated_at: mockDate().toISOString() })
      recordAdminAudit(ctx, { action: 'node.defense_group_settings.update', resource_type: 'node_defense_group', resource_id: null, reason: note })
      return { status: 200, body: groupDTO(cur) }
    }
    const row: GroupRow = { pool_id: poolId, ...next, revision: 1, note, updated_at: mockDate().toISOString() }
    groupRows.push(row)
    recordAdminAudit(ctx, { action: 'node.defense_group_settings.update', resource_type: 'node_defense_group', resource_id: null, reason: note })
    return { status: 200, body: groupDTO(row) }
  })()
}

function deleteGroup(ctx: MockContext): MockResult | Promise<MockResult> {
  return (async () => {
    const body = await ctx.body()
    if (!body) return err(400, 'bad_request', '请求体不是合法 JSON')
    const note = typeof body.note === 'string' ? body.note.trim() : ''
    if ([...note].length > NOTE_MAX) return err(422, 'validation_failed', '请求参数不合法', { note: `原因最多 ${NOTE_MAX} 字` })
    const i = groupRows.findIndex((g) => g.pool_id === ctx.params.pool_id)
    if (i < 0) return err(404, 'not_found', '没有这个池的覆盖')
    groupRows.splice(i, 1)
    recordAdminAudit(ctx, { action: 'node.defense_group_settings.delete', resource_type: 'node_defense_group', resource_id: null, reason: note })
    return { status: 204 }
  })()
}

// ---------------------------------------------------------------------------
// 总览：按窗口小时数确定性地造数（同一窗口两次读到的形状一致）
// ---------------------------------------------------------------------------
const SCENARIOS: ReadonlyArray<readonly [number, string, number, number]> = [
  [1, 'reality_reject', 4210, 61],
  [3, 'handshake_reset', 1880, 37],
  [5, 'protocol_garbage', 1544, 29],
  [2, 'tls_garbage', 902, 22],
  [10, 'handshake_throttled', 655, 14],
  [9, 'multi_port', 318, 9],
  [4, 'slow_handshake', 141, 8],
  [8, 'fallback_abuse', 37, 3],
  [11, 'syn_scan', 12, 3],
  [12, 'scanner_fp', 41, 4],
]

interface MockClass {
  kind: string
  confidence: string
  domestic: boolean
  asn: number
  as_name: string
  country: string
  evidence: string[]
}

const cls = (kind: string, confidence: string, domestic: boolean, asn: number, as_name: string, country: string, evidence: string[]): MockClass => ({ kind, confidence, domestic, asn, as_name, country, evidence })

const SOURCES: ReadonlyArray<{ source: string; events: number; level: number; scenarios: string[]; servers: number; observe: boolean; lastMin: number; cls: MockClass }> = [
  { source: '198.51.100.23', events: 2210, level: 3, scenarios: ['reality_reject', 'multi_port'], servers: 3, observe: false, lastMin: 2, cls: cls('datacenter', 'high', true, 45102, 'ALIBABA-CN-NET Alibaba US Technology Co., Ltd.', 'CN', ['asn_vendor:ALIBABA', 'geo:datacenter']) },
  { source: '203.0.113.88', events: 1544, level: 2, scenarios: ['protocol_garbage', 'tls_garbage'], servers: 2, observe: false, lastMin: 9, cls: cls('datacenter', 'medium', true, 136958, 'UNICOM-GUANGZHOU-IDC China Unicom Guangdong IP network', 'CN', ['asn_word:IDC']) },
  { source: '2001:db8:4a::/64', events: 988, level: 2, scenarios: ['handshake_reset'], servers: 1, observe: false, lastMin: 21, cls: cls('scanner', 'high', false, 398324, 'CENSYS-ARIN-01', 'US', ['asn_name:CENSYS']) },
  { source: '192.0.2.171', events: 640, level: 1, scenarios: ['handshake_throttled'], servers: 2, observe: true, lastMin: 44, cls: cls('datacenter', 'high', false, 16509, 'AMAZON-02', 'US', ['asn_vendor:AMAZON']) },
  { source: '198.51.100.140', events: 417, level: 1, scenarios: ['slow_handshake', 'reality_reject'], servers: 1, observe: true, lastMin: 75, cls: cls('isp', 'medium', true, 4134, 'CHINANET-BACKBONE No.31,Jin-rong Street', 'CN', ['asn_name:CHINANET']) },
  { source: '192.0.2.88', events: 350, level: 1, scenarios: ['handshake_throttled', 'multi_port'], servers: 2, observe: true, lastMin: 100, cls: cls('tor', 'high', false, 24940, 'HETZNER-AS Hetzner Online GmbH', 'DE', ['list:tor_exit']) },
  { source: '203.0.113.200', events: 290, level: 1, scenarios: ['tls_garbage', 'scanner_fp'], servers: 1, observe: true, lastMin: 130, cls: cls('datacenter', 'medium', false, 64500, 'ACME-CUSTOMER-LTD', 'DE', ['list:aws']) },
  { source: '203.0.113.9', events: 233, level: 0, scenarios: ['tls_garbage'], servers: 1, observe: true, lastMin: 190, cls: cls('mobile', 'medium', true, 56046, 'CMNET-JIANGSU-AP China Mobile communications corporation', 'CN', ['asn_name:CMNET']) },
  { source: '192.0.2.250', events: 61, level: 0, scenarios: ['fallback_abuse'], servers: 1, observe: true, lastMin: 640, cls: cls('unknown', '', false, 0, '', '', []) },
  { source: '203.0.113.201', events: 12, level: 2, scenarios: ['syn_scan'], servers: 2, observe: false, lastMin: 6, cls: cls('datacenter', 'high', false, 14061, 'DIGITALOCEAN-ASN', 'US', ['asn_vendor:DIGITALOCEAN']) },
]

interface MockRisk {
  score: number
  band: string
  evidence: Array<{ code: string; points: number; detail: string }>
}
const ev = (code: string, points: number, detail: string) => ({ code, points, detail })

/** 与 Go 的 defprofile.Profile 同口径的几个典型画像：端口扫描的机房主机、持续探测、认证成功过的、安静的、读不到 */
const RISKS: Record<string, MockRisk | null> = {
  '198.51.100.23': { score: 100, band: 'severe', evidence: [ev('multi_port', 35, '同一来源碰了本机多个端口'), ev('net_domestic_datacenter', 25, '国内机房 / 云网络（把握高）'), ev('server_spread', 20, '同时试探 4 台服务器'), ev('rate_peak', 20, '最高每小时 1288 次'), ev('sustained', 15, '连续 26 小时都有活动'), ev('probe_traffic', 10, '握手异常、非协议字节或被拒绝的探测'), ev('scenario_variety', 10, '3 种不同的异常场景'), ev('round_the_clock', 10, '一天里 20 个钟点有活动，不像真人作息')] },
  '203.0.113.88': { score: 65, band: 'high', evidence: [ev('net_domestic_datacenter', 15, '国内机房类网络（把握中）'), ev('probe_traffic', 10, '握手异常、非协议字节或被拒绝的探测'), ev('rate_peak', 10, '最高每小时 412 次'), ev('server_spread', 10, '同时试探 2 台服务器'), ev('sustained', 10, '连续 9 小时都有活动'), ev('recurring', 10, '4 天里出现过')] },
  '2001:db8:4a::/64': { score: 50, band: 'elevated', evidence: [ev('net_scanner', 30, '已知研究型扫描器的网络'), ev('probe_traffic', 10, '握手异常、非协议字节或被拒绝的探测'), ev('rate_peak', 10, '最高每小时 233 次'), ev('panel_shared', 0, '6 个账号从这个地址登录过面板，更像共享出口，不作为真用户的佐证')] },
  '192.0.2.171': { score: 33, band: 'watch', evidence: [ev('net_overseas_datacenter', 10, '海外机房 / 云网络（把握高）'), ev('probe_traffic', 10, '握手异常、非协议字节或被拒绝的探测'), ev('port_sequential', 8, '24 次相邻连接里有 22 次源端口只比上一次大一点点'), ev('rate_peak', 5, '最高每小时 71 次')] },
  '198.51.100.140': { score: 0, band: 'low', evidence: [ev('probe_traffic', 10, '握手异常、非协议字节或被拒绝的探测'), ev('node_authenticated', -60, '最近 30 天在节点上认证成功过（5 个小时）'), ev('panel_login', -30, '最近 30 天有 1 个账号从这个地址登录过面板')] },
  '203.0.113.200': { score: 40, band: 'elevated', evidence: [ev('scanner_fp', 25, 'ClientHello 指纹与已知扫描工具（如 nmap）一致'), ev('probe_traffic', 10, '握手异常、非协议字节或被拒绝的探测'), ev('net_overseas_datacenter', 5, '海外机房 / 云网络（把握中）')] },
  '203.0.113.9': { score: 10, band: 'low', evidence: [ev('probe_traffic', 10, '握手异常、非协议字节或被拒绝的探测')] },
  '192.0.2.250': null,
  '203.0.113.201': { score: 90, band: 'severe', evidence: [ev('syn_scan', 80, '内核层判定为端口扫描：对没有监听的端口发 SYN 超过阈值'), ev('net_overseas_datacenter', 10, '海外机房 / 云网络（把握高）')] },
}

function overview(hours: number, maxHours: number) {
  const now = mockNow()
  const top = new Date(now)
  top.setMinutes(0, 0, 0)
  const scale = Math.min(1, hours / 24)
  const hourRows = []
  for (let i = hours - 1; i >= 0; i--) {
    const events = Math.round((60 + 45 * Math.sin(i * 0.9) + 30 * Math.sin(i * 0.23 + 1) + (i % 7 === 0 ? 120 : 0)) * 1.4)
    if (events <= 20) continue // 安静的小时库里没有行
    hourRows.push({ hour: new Date(top.getTime() - i * 3600_000).toISOString(), events, sources: Math.max(1, Math.round(events / 11)) })
  }
  const total = hourRows.reduce((n, h) => n + h.events, 0)
  const share = total / SCENARIOS.reduce((n, s) => n + s[2], 0)
  const level = (n: number) => SOURCES.filter((s) => s.level === n).length
  // 三栏角色：陌生是排行里那些（再加几个排行外的小来源），基础设施是入口网段折成的少数几个桶
  const strangerEvents = Math.round(total * 0.42)
  const infraEvents = Math.round(total * 0.46)
  const authEvents = total - strangerEvents - infraEvents
  const strangerSources = SOURCES.length + Math.round(12 * Math.min(1, scale + 0.25))
  const authSources = Math.round(53 * Math.min(1, scale + 0.25))
  const infraSources = 3
  // 来源排行与 Go 的 rankDefenseSources 同序：风险分降序（读不到画像按 0），同分按事件数
  const sources = SOURCES.map((s) => ({
    source: s.source,
    events: Math.round(s.events * share),
    max_level: s.level,
    scenarios: s.scenarios,
    servers: s.servers,
    first_seen: new Date(now - (s.lastMin + 300) * 60_000).toISOString(),
    last_seen: new Date(now - s.lastMin * 60_000).toISOString(),
    observe_only: s.observe,
    class: s.cls,
    risk: RISKS[s.source] ?? null,
    rule: activeRuleFor(s.source),
  })).sort((a, b) => (b.risk?.score ?? 0) - (a.risk?.score ?? 0) || b.events - a.events || a.source.localeCompare(b.source))
  const serverList = serverRows(now)
  return {
    window_hours: hours,
    max_window_hours: maxHours,
    generated_at: new Date(now).toISOString(),
    attention: attentionOf(serverList, sources, now),
    totals: {
      events: total,
      sources: strangerSources + authSources + infraSources,
      authenticated_events: authEvents,
      authenticated_sources: authSources,
      infrastructure_events: infraEvents,
      infrastructure_sources: infraSources,
      stranger_events: strangerEvents,
      stranger_sources: strangerSources,
      observe_only_events: Math.round(total * 0.18),
      level1_sources: level(1) + 2,
      level2_sources: level(2),
      level3_sources: level(3),
    },
    scenarios: SCENARIOS.map(([code, name, events, sources]) => ({ code, name, events: Math.round(events * share), sources })),
    hours: hourRows,
    top_sources: sources,
    inbounds: inboundRows(share),
    servers: serverList,
    ip_intel: {
      loaded: true,
      fetched_at: new Date(now - 5 * 3600_000).toISOString(),
      rows4: 459684,
      rows6: 123381,
      asns: 87466,
      last_success_at: new Date(now - 40 * 60_000).toISOString(),
      last_error: '',
      last_error_at: null,
      failures: 0,
      fell_back: false,
      stale: false,
    },
    ip_lists: [
      { name: 'list_tor_exit', loaded: true, fetched_at: new Date(now - 6 * 3600_000).toISOString(), rows4: 580, rows6: 378, last_success_at: new Date(now - 90 * 60_000).toISOString(), last_error: '', last_error_at: null, failures: 0, fell_back: false, stale: false },
      { name: 'list_aws', loaded: true, fetched_at: new Date(now - 30 * 3600_000).toISOString(), rows4: 938, rows6: 2161, last_success_at: new Date(now - 90 * 60_000).toISOString(), last_error: '', last_error_at: null, failures: 0, fell_back: false, stale: false },
      { name: 'list_gcp', loaded: true, fetched_at: new Date(now - 30 * 3600_000).toISOString(), rows4: 170, rows6: 17, last_success_at: new Date(now - 90 * 60_000).toISOString(), last_error: '', last_error_at: null, failures: 0, fell_back: false, stale: false },
    ],
    ip_intel_fetch_paused: ipIntelFetchPaused(),
  }
}

/** 按入站（同 repo.DefenseOverviewSince 的入站查询）：入站标签是节点 id，最后一行演示节点已删（名字为空） */
function inboundRows(share: number) {
  const named = nodeTrafficRows().slice(0, 4)
  const rows = [
    ...named.map((n, i) => ({ inbound: n.node_id, node_name: n.name, events: Math.round([3100, 1460, 610, 120][i]! * share), sources: [41, 22, 9, 3][i]!, strangers: [17, 12, 4, 1][i]!, servers: 1, top_scenario: ['reality_reject', 'auth_fail', 'protocol_garbage', 'tls_garbage'][i]! })),
    { inbound: '6f1c2a9e-0d3b-4c7e-9a51-2b8e4f7d0c13', node_name: '', events: Math.round(85 * share), sources: 2, strangers: 2, servers: 1, top_scenario: 'handshake_reset' },
  ]
  return rows.sort((a, b) => b.events - a.events || a.inbound.localeCompare(b.inbound))
}

const MODE_TEXT: Record<string, string> = { enforce: '强制执行', monitor: '仅观察', off: '关闭' }

/** 同 service.agoText */
function agoText(ms: number): string {
  const min = ms / 60_000
  if (min < 60) return `${Math.floor(min)} 分钟前`
  if (min < 48 * 60) return `${Math.floor(min / 60)} 小时前`
  return `${Math.floor(min / 60 / 24)} 天前`
}

type ServerRow = ReturnType<typeof serverRows>[number]

/** 同 service.serverVerdict：只取最要紧的一条，文案逐字照 Go */
function verdictOf(r: ServerRow, now: number): { code: string; severity: 'ok' | 'info' | 'warn' | 'bad'; summary: string } {
  const age = now - Date.parse(r.reported_at)
  if (age > 15 * 60_000) return { code: 'offline', severity: 'warn', summary: `超过 15 分钟没有上报（最后一次 ${agoText(age)}）；下面的计数是它最后一次的状态` }
  if (r.tripped) return { code: 'tripped', severity: 'bad', summary: `防御层已熄火：累计 panic ${r.panics} 次后停止一切防御动作，这台机器等于没有防御；升级到修复版本后重启节点` }
  if (r.breaker_trips > 0) return { code: 'breaker', severity: 'bad', summary: `断路器拦下规则包 ${r.breaker_trips} 次：有规则会命中大量近 7 天认证成功的来源，节点仍在用第 ${r.rules_seq} 版；把刚改的策略切回仅观察或撤销新规则` }
  if (r.rules_rejected > 0) return { code: 'rules_rejected', severity: 'warn', summary: `拒收规则包 ${r.rules_rejected} 次（验签、格式或节点版本太旧），停在第 ${r.rules_seq} 版；多半要先升级节点` }
  if (r.kernel_fw === 'helper_error') return { code: 'fw_helper_error', severity: 'warn', summary: '内核层助手没能应用最新规则，内核里仍是上一份；到节点上看 journalctl -u pandora-native-defense' }
  if (r.kernel_fw === 'no_helper') return { code: 'fw_no_helper', severity: 'warn', summary: '内核层助手没装或规则目录不可写，端口扫描只在进程内防御；重跑安装命令并加 --kernel-defense' }
  if (r.kernel_fw === 'truncated') return { code: 'fw_truncated', severity: 'warn', summary: '内核层放行名单已满：这一轮只标记、不丢包，真用户不会被误伤，但内核层拦截暂时没生效' }
  if (r.applied_revision === 0) return { code: 'settings_unknown', severity: 'info', summary: '还没应用过面板下发的开关（节点版本较旧，或刚连上），按它本地的 defense.json 运行' }
  if (r.applied_revision < settings.revision) return { code: 'settings_pending', severity: 'info', summary: `开关第 ${settings.revision} 版待应用，节点停在第 ${r.applied_revision} 版；它在线时会很快跟上` }
  return { code: 'ok', severity: 'ok', summary: `正常：${MODE_TEXT[r.mode] ?? r.mode} 模式，${r.rules_active} 条规则在节点上生效，${Math.floor(age / 60_000)} 分钟前上报` }
}

const SEVERITY_RANK = { bad: 0, warn: 1, info: 2, ok: 3 } as const

/** 同 service.defenseAttention（激增告警假后端不造：小时数据是平的） */
function attentionOf(rows: ServerRow[], sources: Array<{ risk: MockRisk | null; rule: unknown }>, now: number) {
  const counts = ruleCounts(now - 24 * 3600_000)
  const items: Array<{ key: string; severity: 'ok' | 'info' | 'warn' | 'bad'; text: string; target: 'overview' | 'rules' | 'settings' }> = []
  if (counts.pending > 0) {
    items.push({ key: 'pending_l5', severity: 'warn', target: 'rules', text: `${counts.pending} 条长期封禁（L5）提议等你确认：自动只封到 24 小时，封更久必须有人看过证据` })
  }
  const verdicts = rows.map((r) => {
    const v = verdictOf(r, now)
    if (v.severity !== 'ok') {
      const target = v.code === 'breaker' || v.code === 'rules_rejected' ? 'rules' : v.code === 'settings_pending' || v.code === 'settings_unknown' ? 'settings' : 'overview'
      items.push({ key: `server:${r.server_id}`, severity: v.severity, target, text: `${r.name}：${v.summary}` })
    }
    return { server_id: r.server_id, ...v }
  })
  const highOpen = sources.filter((s) => s.rule === null && (s.risk?.band === 'high' || s.risk?.band === 'severe')).length
  if (highOpen > 0) {
    items.push({ key: 'high_risk', severity: 'info', target: 'overview', text: `${highOpen} 个陌生来源评分到了 high 以上、还没有生效的规则：决策引擎只在 severe 才自动封，要不要手工封看排行里的原因` })
  }
  if (counts.autoSince > 0) {
    items.push({ key: 'auto_rules', severity: 'info', target: 'rules', text: `24 小时内决策引擎自动建了 ${counts.autoSince} 条规则，此刻共 ${counts.active} 条规则在生效` })
  }
  items.sort((a, b) => SEVERITY_RANK[a.severity] - SEVERITY_RANK[b.severity])
  return { items, verdicts, pending_l5: counts.pending, auto_rules_24h: counts.autoSince, active_rules: counts.active, high_risk_open: highOpen }
}

/** 取前四台服务器演示四种同步状态：已同步、本地压低、失联、待应用（保存一次开关后） */
function serverRows(now: number) {
  const eff = (cap?: { level2?: Mode }) =>
    `L2=${lower(lower(settings.mode, settings.level2), cap?.level2 ?? 'enforce')},L3=${lower(settings.mode, settings.level3)},L4=${lower(settings.mode, settings.level4)},L5=${lower(settings.mode, settings.level5)}`
  const stat = (i: number) => ({
    tracked_sources: 40 + i * 13,
    throttled_handshakes: 1200 - i * 300,
    refused_fallbacks: 90 - i * 20,
    tarpitted: 0,
    udp_observed: 31 + i,
    would_degrade: 40 + i * 4,
    would_tarpit: 7 + i,
    degraded_events: 600 - i * 120,
    panics: 0,
    dropped_buckets: 0,
  })
  const covered = servers.filter((s) => effectiveFor(s.id).pools > 0)
  const picked = [...servers.slice(0, 4), ...covered].filter((s, i, all) => all.findIndex((x) => x.id === s.id) === i).slice(0, 6)
  return picked.map((s, i) => {
    const eff0 = effectiveFor(s.id)
    const desired = {
      pools: eff0.pools,
      desired_mode: eff0.mode,
      desired_levels: `L2=${eff0.level2},L3=${eff0.level3},L4=${eff0.level4},L5=${eff0.level5}`,
    }
    // 内核层状态：按行轮流给不同的码，页面各种形态都能看到；第 3 行（失联那台）是旧节点，没有上报
    const kernel = [
      { kernel_fw: 'ok', kernel_fw_scan_flags: 27 },
      { kernel_fw: 'helper_error', kernel_fw_scan_flags: 3 },
      { kernel_fw: '', kernel_fw_scan_flags: 0 },
      { kernel_fw: 'off', kernel_fw_scan_flags: 0 },
      { kernel_fw: 'truncated', kernel_fw_scan_flags: 11 },
      { kernel_fw: 'no_snapshot', kernel_fw_scan_flags: 0 },
    ][i % 6]!
    const base = { server_id: s.id, name: s.name, tripped: false, ...stat(i), ...nodeRuleStats(i), ...kernel, ...desired }
    switch (i) {
      case 0:
        return { ...base, reported_at: new Date(now - 90_000).toISOString(), mode: eff0.mode, effective_levels: eff(), applied_revision: settings.revision }
      case 1: // 本地 defense.json 把 L2 压成仅观察
        return { ...base, reported_at: new Date(now - 140_000).toISOString(), mode: eff0.mode, effective_levels: eff({ level2: 'monitor' }), applied_revision: settings.revision }
      case 2: // 失联
        return { ...base, reported_at: new Date(now - 40 * 60_000).toISOString(), mode: 'enforce', effective_levels: '', applied_revision: 0 }
      default: // 落后一版（首版时和面板一致）
        return { ...base, reported_at: new Date(now - 200_000).toISOString(), mode: eff0.mode, effective_levels: eff(), applied_revision: Math.max(1, settings.revision - 1) }
    }
  })
}

export const defense: MockModule = {
  routes: {
    'GET /v1/node-defense/overview': (ctx) => {
      const n = Number(ctx.query.get('hours'))
      // 同 service.DefenseOverview：缺省 24，上限是小时汇总的保留期（后台「数据保留」）
      const max = defenseHourlyDays() * 24
      const hours = !Number.isInteger(n) || n <= 0 ? 24 : Math.min(n, max)
      ctx.send(200, overview(hours, max))
    },
    'GET /v1/node-defense/settings': (ctx) => ctx.send(200, { ...settings } as Json),
    'PUT /v1/node-defense/settings': async (ctx) => {
      await ctx.idempotent('node_defense_settings', () => putSettings(ctx))
    },
    'GET /v1/node-defense/groups': (ctx) => ctx.send(200, { groups: groupRows.map(groupDTO) } as Json),
    'PUT /v1/node-defense/groups': async (ctx) => {
      await ctx.idempotent('node_defense_group_settings', () => putGroup(ctx))
    },
    'DELETE /v1/node-defense/groups/:pool_id': async (ctx) => {
      await ctx.idempotent('node_defense_group_settings_delete', () => deleteGroup(ctx))
    },
    ...defenseExemptRoutes,
    ...defenseRulesRoutes,
  },
}
