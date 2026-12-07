// 后台假后端：服务器（从 nodes-infra.ts 拆出）

import { createHash, randomUUID } from 'node:crypto'
import type { Json } from '../types.ts'
import { NODE_CAPABILITIES } from './node-capabilities.ts'
import { mockNow, mockDate } from '../clock.ts'
import { IPV4, UUID, ago, err, keepAlive, text, tooLong } from './nodes-infra-shared.ts'
import type { InfraNode } from './nodes-infra-shared.ts'

// ---------------------------------------------------------------------------
// 服务器
// ---------------------------------------------------------------------------
/** 假发布包（在线升级目标，与 Go 的 PdndTarget 对齐） */
export const UPGRADE_TARGET = { version: 'v2026.10.21', serial: 1792540800, sha256: 'a'.repeat(64) }

export interface MockIdentity { seq: number; status: 'active' | 'revoked'; issued_at: string; expires_at: string; revoked_at: string | null; revoked_reason: string | null; fingerprint: string }

export interface MockToken { expires_at: string; used: boolean; voided: boolean; join?: boolean }

/** 加进来的机器（主实例由 identity 推出，不在这里） */
export interface MockInstance { id: string; remote_ip: string; via_cdn?: boolean; hostname: string; created_at: string; last_heartbeat_at: string; revoked: boolean }

export interface MockServer {
  id: string
  name: string
  status: string
  status_reason: string | null
  row_version: number
  /** 地区两位代码与城市（迁移 00189）；认不出代码为 null、城市为空串 */
  region_code: string | null
  city: string
  hostname: string | null
  ddns_host: string | null
  public_ipv4: string | null
  public_ipv6: string | null
  private_ipv4: string | null
  architecture: string | null
  os_name: string | null
  agent_version: string | null
  last_heartbeat_at: string | null
  cpu_cores: number | null
  memory_mb: number | null
  disk_gb: number | null
  capacity_nodes: number
  notes: string | null
  created_at: string
  updated_at: string
  probe: { cpu_bp: number; mem_used_mb: number; mem_total_mb: number; disk_used_gb: number; disk_total_gb: number } | null
  binary_sha256: string | null
  last_upgrade: { status: string; target_version: string; reason_code: string | null; updated_at: string } | null
  /** 假后端内部：Hello 是否协商 upgrade_v1，不吐给前端 */
  upgradeV1: boolean
  /** 假后端内部：节点二进制发版序号，不吐给前端 */
  buildSerial: number
  /** 假后端内部：节点已配置的通道；不吐地址 */
  configuredTransports?: string[]
  /** 假后端内部：当前通道；不直接透传，按心跳换算 */
  activeTransport?: string
  /** 假后端内部：服务器的接入身份（照 server_identities 的最新一条），不吐给前端 */
  identity: MockIdentity | null
  /** 假后端内部：签发过的安装令牌，不吐给前端 */
  tokens: MockToken[]
  instances?: MockInstance[]
}

export function server(name: string, [region_code, city]: readonly [string, string], ip: string, opts: Partial<MockServer> & { cpu?: number; mem?: number; disk?: number } = {}): MockServer {
  const { cpu, mem, disk, ...rest } = opts
  const created = ago(86400 * 30)
  const defaultIdentity: MockIdentity = {
    seq: 3,
    status: 'active',
    issued_at: ago(86400 * 20),
    expires_at: new Date(mockNow() + 70 * 86400 * 1000).toISOString(),
    revoked_at: null,
    revoked_reason: null,
    fingerprint: createHash('sha256').update(name).digest('hex'),
  }
  return {
    id: randomUUID(),
    name,
    status: 'ready',
    status_reason: null,
    row_version: 3,
    region_code,
    city,
    hostname: `${name}.pandora.internal`,
    ddns_host: null,
    public_ipv4: ip,
    public_ipv6: null,
    private_ipv4: null,
    architecture: 'amd64',
    os_name: 'Debian GNU/Linux 12',
    agent_version: 'core r53',
    last_heartbeat_at: ago(6),
    cpu_cores: 4,
    memory_mb: 8192,
    disk_gb: 80,
    capacity_nodes: 8,
    notes: null,
    created_at: created,
    updated_at: created,
    probe: cpu === undefined ? null : { cpu_bp: cpu * 100, mem_used_mb: Math.round(((mem ?? 0) / 100) * 8192), mem_total_mb: 8192, disk_used_gb: Math.round(((disk ?? 0) / 100) * 80), disk_total_gb: 80 },
    binary_sha256: 'b'.repeat(64),
    last_upgrade: null,
    upgradeV1: true,
    buildSerial: 1790000000,
    identity: defaultIdentity,
    tokens: [],
    ...rest,
  }
}

export const servers: MockServer[] = []

servers.push(
  server('hk-hkg-edge-1', ['HK', ''], '192.0.2.8', {
    cpu: 58,
    mem: 64,
    disk: 31,
    binary_sha256: UPGRADE_TARGET.sha256,
    agent_version: 'v2026.10.21',
    buildSerial: UPGRADE_TARGET.serial,
    configuredTransports: ['grpc', 'websocket', 'https'],
  }),
  server('jp-tyo-edge-2', ['JP', '东京'], '192.0.2.33', { cpu: 88, mem: 52, disk: 44, upgradeV1: false, configuredTransports: ['grpc'] }),
  // 「心跳超时仍下发」演示：这台服务器失联，其上的在役节点一起离线
  server('sg-sin-edge-1', ['SG', ''], '192.0.2.7', { cpu: 47, mem: 55, disk: 38, last_heartbeat_at: ago(900) }),
  server('us-lax-edge-1', ['US', 'Los Angeles'], '192.0.2.190', {
    cpu: 34,
    mem: 40,
    disk: 22,
    agent_version: 'core r52',
    last_upgrade: { status: 'rolled_back', target_version: 'v2026.10.21', reason_code: 'confirm_timeout', updated_at: ago(3600 * 2) },
    configuredTransports: ['grpc', 'websocket'],
    activeTransport: 'websocket',
  }),
  server('de-fra-edge-1', ['DE', 'Frankfurt am Main'], '192.0.2.2', { status: 'maintenance', status_reason: '更换网卡', cpu: 22, mem: 30, disk: 18, notes: 'Hetzner FSN1，工单 #88213' }),
  server('tw-tpe-edge-1', ['TW', '台北'], '192.0.2.19', { last_heartbeat_at: ago(3600 * 5), cpu: 0, mem: 12, disk: 40 }),
  server('kr-sel-edge-1', ['KR', '首尔'], '', {
    status: 'draft',
    public_ipv4: null,
    hostname: null,
    ddns_host: null,
    architecture: null,
    os_name: null,
    agent_version: null,
    last_heartbeat_at: null,
    cpu_cores: null,
    memory_mb: null,
    disk_gb: null,
    capacity_nodes: 32,
    binary_sha256: null,
    upgradeV1: false,
    buildSerial: 0,
    identity: null,
    tokens: [{ expires_at: new Date(mockNow() + 15 * 60 * 1000).toISOString(), used: false, voided: false }],
  }),
  // R108：刚装好、还在草稿的新服务器，上面有一个接入完成待上线的节点（nodes.ts 的「大阪 01」）
  server('jp-osa-edge-1', ['JP', '大阪'], '203.0.113.30', {
    status: 'draft',
    agent_version: 'core r53',
    capacity_nodes: 16,
    identity: {
      seq: 1,
      status: 'active',
      issued_at: ago(3600),
      expires_at: new Date(mockNow() + 70 * 86400 * 1000).toISOString(),
      revoked_at: null,
      revoked_reason: null,
      fingerprint: createHash('sha256').update('jp-osa-edge-1').digest('hex'),
    },
  }),
)

// 列表按 created_at 倒序：让第一台最新，顺序与设计稿一致
servers.forEach((s, i) => (s.created_at = s.updated_at = ago(86400 * (10 + i))))

/** Go NodeStaleAfter：没有心跳或距今 ≥ 90 秒算超时 */
export const heartbeatStale = (at: string | null): boolean => !at || mockNow() - new Date(at).getTime() >= 90_000

/** 按 id 找服务器（已删除的不在数组里） */
export const serverById = (id: string | null | undefined): MockServer | undefined => (id ? servers.find((s) => s.id === id) : undefined)

/** Go HasActiveIdentity：身份 active 且没过期 */
export function serverEnrolled(s: MockServer | undefined): boolean {
  if (!s?.identity || s.identity.status !== 'active') return false
  return mockNow() < new Date(s.identity.expires_at).getTime()
}

/** Go ActiveIdentitySeqs：有效身份的 seq，没有为 null */
export function activeIdentitySeq(s: MockServer | undefined): number | null {
  if (!serverEnrolled(s) || !s?.identity) return null
  return s.identity.seq
}

/** Go revokeServerIdentities：有效身份改 revoked（revoked_at=现在、revoked_reason=reason），未用且未过期的令牌全部 voided；返回是否真吊销了一张有效身份 */
export function revokeServerIdentity(s: MockServer, reason: string): boolean {
  const id = s.identity
  if (!id || id.status !== 'active' || mockNow() >= new Date(id.expires_at).getTime()) return false
  const now = mockDate().toISOString()
  id.status = 'revoked'
  id.revoked_at = now
  id.revoked_reason = reason
  const nowMs = mockNow()
  for (const t of s.tokens) {
    if (!t.used && !t.voided && new Date(t.expires_at).getTime() > nowMs) t.voided = true
  }
  return true
}

/** GET v1/nodes/:id/identity 的响应体（Go NodeIdentity）：s 为 undefined（节点没绑服务器）回 { identity: null, bootstrap_tokens_pending: 0 } */
export function identityView(s: MockServer | undefined): { identity: Json | null; bootstrap_tokens_pending: number } {
  const nowMs = mockNow()
  if (!s) return { identity: null, bootstrap_tokens_pending: 0 }
  const bootstrap_tokens_pending = s.tokens.filter((t) => !t.used && !t.voided && new Date(t.expires_at).getTime() > nowMs).length
  if (!s.identity) return { identity: null, bootstrap_tokens_pending }
  const id = s.identity
  let status: string = id.status
  if (status === 'active' && nowMs >= new Date(id.expires_at).getTime()) status = 'expired'
  const out: Json = {
    serial: id.seq,
    status,
    spiffe_id: `spiffe://pandora/server/${s.id}`,
    fingerprint_sha256: id.fingerprint,
    issued_at: id.issued_at,
    expires_at: id.expires_at,
  }
  if (id.revoked_at) {
    out.revoked_at = id.revoked_at
    if (id.revoked_reason) out.revoked_reason = id.revoked_reason
  }
  return { identity: out, bootstrap_tokens_pending }
}

/** Go LatestServerMetrics：服务器最近一点指标（不限年龄）；没有探针或从没心跳为 null */
export function serverMetricsLatest(s: MockServer | undefined): { cpu_percent: number; mem_percent: number; at: string } | null {
  if (!s?.probe || !s.last_heartbeat_at) return null
  return {
    cpu_percent: s.probe.cpu_bp / 100,
    mem_percent: Math.round((s.probe.mem_used_mb / s.probe.mem_total_mb) * 1000) / 10,
    at: s.last_heartbeat_at,
  }
}

/** 服务器状态的中文名（与前端 infra.ts 的 SERVER_STATUS 一致），给 409 文案用 */
export const SERVER_STATUS_LABEL: Readonly<Record<string, string>> = { draft: '草稿', ready: '服务中', draining: '维护中', maintenance: '停机维护', retired: '已退役' }

keepAlive(servers, (s) => s.status !== 'retired' && serverEnrolled(s))

export function upgradeOf(s: MockServer, online: boolean): { available: boolean; target_version: string | null; reason: string | null } {
  const target_version = UPGRADE_TARGET.version
  const st = s.last_upgrade?.status
  if (st === 'sent' || st === 'staged') return { available: false, target_version, reason: 'in_progress' }
  if (s.status !== 'ready') return { available: false, target_version, reason: 'not_ready' }
  if (!online) return { available: false, target_version, reason: 'not_connected' }
  if (!s.upgradeV1) return { available: false, target_version, reason: 'no_upgrade_support' }
  const arch = (s.architecture ?? '').trim().toLowerCase()
  if (arch !== 'amd64' && arch !== 'arm64') return { available: false, target_version, reason: 'arch_unsupported' }
  if (s.binary_sha256 === UPGRADE_TARGET.sha256) return { available: false, target_version, reason: 'up_to_date' }
  if (s.buildSerial >= UPGRADE_TARGET.serial) return { available: false, target_version, reason: 'serial_not_newer' }
  return { available: true, target_version, reason: null }
}

/**
 * 机器列表每台的节点汇总（照 Go 的 instanceNodesResponse）：期望 = 这台服务器的在役节点；
 * 假后端里在线机器的节点都在跑、配置都跟上，离线的没报过，全算落后
 */
/** 能力表是 Go node/service/capabilities.go 的 nodeCapabilities 导出（node-capabilities.ts，守卫 TestMockCapabilitiesMatchGo）；假后端当访问留证已开 */
export const CAPABILITY_CODES = NODE_CAPABILITIES.map(([code]) => code)

export function capabilitiesOut(features: readonly string[], dnsKnown: boolean) {
  const out: Array<{ code: string; label: string; supported: boolean; reason: string }> = NODE_CAPABILITIES.map(([code, label, missing]) => {
    const supported = features.includes(code)
    return { code, label, supported, reason: supported ? '' : missing }
  })
  out.push({
    code: 'dns_providers',
    label: 'DNS 托管商清单',
    supported: dnsKnown,
    reason: dnsKnown ? '' : '旧版节点端没报自己认哪些 DNS-01 托管商：面板按都支持处理，选了它不认的托管商时证书会签不下来，要看节点日志',
  })
  return out
}

/** 主机器的出站组健康：服务器上第一个节点有个组 best，US-LAX-01 不通、正被跳过，示范展开写法 */
export function groupHealthOut(s: { id: string }, list: readonly { id: string; server_id: string | null }[]) {
  const n = list.find((x) => x.server_id === s.id)
  if (!n) return []
  return [
    { node_id: n.id, group: 'best', member: 'US-LAX-01', up: false },
    { node_id: n.id, group: 'best', member: 'direct', up: true },
  ]
}

export function instanceNodesOut(s: MockServer, nodes: readonly InfraNode[], online: boolean) {
  const expected = nodes.filter((n) => n.server_id === s.id && n.serving_status === 'active').length
  return online
    ? { expected, running: expected, degraded: 0, down: 0, config_current: expected, config_lagging: 0, config_failed: 0 }
    : { expected, running: 0, degraded: 0, down: 0, config_current: 0, config_lagging: expected, config_failed: 0 }
}

export function serverOut(s: MockServer, nodes: readonly InfraNode[]) {
  const mine = nodes.filter((n) => n.server_id === s.id)
  const active = mine.filter((n) => n.serving_status === 'active')
  const heartbeat_online = s.status === 'ready' && !!s.last_heartbeat_at && mockNow() - new Date(s.last_heartbeat_at).getTime() < 90_000
  const { probe } = s
  // 假后端内部字段，不吐给前端
  const rest: Partial<MockServer> = { ...s }
  delete rest.probe
  delete rest.upgradeV1
  delete rest.buildSerial
  delete rest.configuredTransports
  delete rest.activeTransport
  delete rest.identity
  delete rest.tokens
  const hasHeartbeat = !!s.last_heartbeat_at
  return {
    ...rest,
    heartbeat_online,
    // 在途会话走的通道：假后端里在线的都按 gRPC（照 Go 的 Server.Transport，离线为空）
    transport: heartbeat_online ? (s.activeTransport ?? 'grpc') : '',
    configured_transports: heartbeat_online ? (s.configuredTransports ?? []) : [],
    enrolled: serverEnrolled(s),
    upgrade: upgradeOf(s, heartbeat_online),
    node_count: mine.length,
    active_node_count: active.length,
    serving_node_count: hasHeartbeat ? active.length : 0,
    never_seen_node_count: hasHeartbeat ? 0 : active.length,
    cpu_bp: probe?.cpu_bp ?? null,
    mem_used_mb: probe?.mem_used_mb ?? null,
    mem_total_mb: probe?.mem_total_mb ?? null,
    disk_used_gb: probe?.disk_used_gb ?? null,
    disk_total_gb: probe?.disk_total_gb ?? null,
    metrics_at: serverMetricsLatest(s)?.at ?? null,
  }
}

export const SERVER_EDGES: Readonly<Record<string, readonly string[]>> = {
  draft: ['ready', 'maintenance', 'retired'],
  ready: ['draining', 'maintenance'],
  draining: ['ready', 'maintenance', 'retired'],
  maintenance: ['ready', 'draining', 'retired'],
  retired: [],
}

const SERVER_TEXT: ReadonlyArray<readonly [string, number]> = [
  ['region', 64],
  ['hostname', 253],
  ['ddns_host', 253],
  ['architecture', 32],
  ['os_name', 120],
  ['notes', 2000],
]

/** validateServerTextLimits + validateServerFields（name / IP / capacity） */
export function serverFieldErrors(body: Json, creating: boolean): Record<string, string> {
  const f: Record<string, string> = {}
  for (const [k, n] of SERVER_TEXT) if (typeof body[k] === 'string' && tooLong(text(body[k]), n)) f[k] = `内容过长，最多允许 ${n} 个字符`
  if (Object.keys(f).length) return f
  // 编辑时传了 name 就必须非空（ValidatePatchServerInput），省略才是不改
  if (creating || body.name !== undefined) {
    const name = text(body.name).trim()
    if (!name || [...name].length > 120) f.name = '名称必须为 1 到 120 个字符'
  }
  for (const k of ['public_ipv4', 'private_ipv4']) if (text(body[k]).trim() && !IPV4.test(text(body[k]).trim())) f[k] = 'IP 地址格式不正确'
  const v6 = text(body.public_ipv6).trim()
  if (v6 && (!v6.includes(':') || IPV4.test(v6))) f.public_ipv6 = 'IP 地址格式不正确'
  if (body.capacity_nodes !== undefined && !(Number.isInteger(body.capacity_nodes) && (body.capacity_nodes as number) > 0)) f.capacity_nodes = '必须大于 0'
  return f
}

/**
 * 地区文本 → [代码, 城市]：假后端只认「两位代码 城市」和一小批国家名开头的写法，完整口径以 Go 的
 * node/service/server_region.go（parseServerRegion）为准；认不出返回 null
 */
const MOCK_REGION_NAMES: Readonly<Record<string, string>> = {
  香港: 'HK', 澳门: 'MO', 台湾: 'TW', 中国: 'CN', 日本: 'JP', 新加坡: 'SG', 韩国: 'KR', 美国: 'US', 英国: 'GB', 德国: 'DE', 马来西亚: 'MY',
  'hong kong': 'HK', japan: 'JP', singapore: 'SG', 'united states': 'US', usa: 'US', 'united kingdom': 'GB', germany: 'DE', malaysia: 'MY',
}

const validRegionCode = (c: string) => /^[A-Z]{2}$/.test(c) && c !== 'ZZ' && new Intl.DisplayNames(['en'], { type: 'region', fallback: 'none' }).of(c) !== undefined

function parseMockRegion(raw: string): [string, string] | null {
  const s = raw.trim().split(/\s+/).join(' ')
  const first = s.split(' ')[0]!.toUpperCase()
  if (validRegionCode(first)) return [first, s.slice(3).trim()]
  const name = Object.keys(MOCK_REGION_NAMES)
    .filter((n) => s.toLowerCase().startsWith(n))
    .sort((a, b) => b.length - a.length)[0]
  return name ? [MOCK_REGION_NAMES[name]!, s.slice(name.length).trim()] : null
}

/** 与 Go 的 serverRegionResolve 同口径：给了 region_code / city 以它们为准，否则识别 region 文本；错误标在请求字段上 */
export function mockRegionFrom(body: Json, cur: { region_code: string | null; city: string }): { region_code: string | null; city: string } | Record<string, string> {
  if (body.region_code !== undefined || body.city !== undefined) {
    const code = body.region_code === undefined ? cur.region_code : text(body.region_code).trim().toUpperCase() || null
    const city = body.city === undefined ? (body.region_code !== undefined && !code ? '' : cur.city) : text(body.city).trim()
    if (code && !validRegionCode(code)) return { region_code: '填两位国家或地区代码，例如 MY' }
    if (tooLong(city, 64)) return { city: '内容过长，最多允许 64 个字符' }
    if (!code && city) return { city: '先填国家或地区代码再填城市' }
    return { region_code: code, city }
  }
  if (typeof body.region !== 'string') return cur
  if (!body.region.trim()) return { region_code: null, city: '' }
  const got = parseMockRegion(body.region)
  return got ? { region_code: got[0], city: got[1] } : { region: '认不出国家或地区：填两位代码或国家名，后面可以跟城市，例如「MY 吉隆坡」' }
}

export const isRegion = (v: object): v is { region_code: string | null; city: string } => 'city' in v

export const SERVER_FIELDS = ['name', 'region', 'region_code', 'city', 'hostname', 'ddns_host', 'public_ipv4', 'public_ipv6', 'private_ipv4', 'architecture', 'os_name', 'capacity_nodes', 'notes']

export const serverConflict = (s: MockServer) => err(409, 'conflict', '服务器已被其他管理员修改，请刷新后重试', { row_version: `current=${s.row_version}` })

export const findServer = (id: string | undefined) => (id && UUID.test(id) ? servers.find((s) => s.id === id) : undefined)

export const touchServer = (s: MockServer) => {
  s.row_version += 1
  s.updated_at = mockDate().toISOString()
}
