import { formatRegion } from '../../../core/format'
import { heartbeatLabel, protocolLabel, type Tone } from './logic'
import type { NodeRow, Pool, PoolStatus, Server, ServerInstance, ServerStatus, ServerUpgradeResponse, UpgradeStatus } from './schemas'

// ---------------------------------------------------------------------------
// 服务器状态
// ---------------------------------------------------------------------------
/** node/service serverStatusTransitions 原样 */
const SERVER_EDGES: Readonly<Record<ServerStatus, readonly ServerStatus[]>> = {
  draft: ['ready', 'maintenance', 'retired'],
  ready: ['draining', 'maintenance'],
  draining: ['ready', 'maintenance', 'retired'],
  maintenance: ['ready', 'draining', 'retired'],
  retired: [],
}
export const nextServerStatuses = (from: ServerStatus): readonly ServerStatus[] => SERVER_EDGES[from]

interface QuickToggle {
  to: ServerStatus
  label: string
  done: string
}

/**
 * 界面上的服务器状态只有「在线 / 离线 / 未接入」（用户 2026-11-28 定照 Xboard），存量已退役的另标「已退役」。
 * 后端五态照旧，这里只按接入与心跳（serverLink）给人看；草稿、维护都不再出现在界面上。
 */
export function serverStateView(
  s: Pick<Server, 'status' | 'enrolled' | 'heartbeat_online' | 'last_heartbeat_at'>,
  now: Date = new Date(),
): { label: string; tone: Tone } {
  if (s.status === 'retired') return { label: '已退役', tone: 'neutral' }
  switch (serverLink(s, now)) {
    case 'unenrolled':
      return { label: '未接入', tone: 'neutral' }
    case 'online':
      return { label: '在线', tone: 'ok' }
    default:
      return { label: '离线', tone: 'danger' }
  }
}

/** 卡片上的快捷按钮：不再有「标记维护」；只给存量的维护中 / 停机维护留一个「恢复服务」，免得卡在维护里出不来 */
export function quickToggle(status: ServerStatus): QuickToggle | null {
  switch (status) {
    case 'draining':
    case 'maintenance':
      return { to: 'ready', label: '恢复服务', done: '已恢复服务' }
    default:
      return null
  }
}

// ---------------------------------------------------------------------------
// 列表筛选与搜索（照 Xboard 服务器管理的搜索框 + 状态筛选）
// ---------------------------------------------------------------------------
export type ServerFilter = 'all' | 'online' | 'offline' | 'unenrolled' | 'retired'
export type ServerCoverageFilter = 'all' | 'upgrade' | 'upgrade_issue' | 'grpc_only' | 'backup_active'

export const SERVER_COVERAGE_FILTERS: ReadonlyArray<{ value: ServerCoverageFilter; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'upgrade', label: '可升级' },
  { value: 'upgrade_issue', label: '升级异常' },
  { value: 'grpc_only', label: '仅 gRPC' },
  { value: 'backup_active', label: '备用通道在用' },
]

export function serverCoverageCounts(list: readonly Server[]): Record<Exclude<ServerCoverageFilter, 'all'>, number> {
  return {
    upgrade: list.filter((s) => s.upgrade.available).length,
    upgrade_issue: list.filter((s) => ['failed', 'rolled_back', 'timed_out'].includes(s.last_upgrade?.status ?? '')).length,
    grpc_only: list.filter((s) => s.heartbeat_online && s.transport === 'grpc' && s.configured_transports.includes('grpc') && !s.configured_transports.some((t) => t !== 'grpc')).length,
    backup_active: list.filter((s) => s.transport === 'websocket' || s.transport === 'https').length,
  }
}

export function serverCoverageMatches(s: Server, f: ServerCoverageFilter): boolean {
  switch (f) {
    case 'all':
      return true
    case 'upgrade':
      return s.upgrade.available
    case 'upgrade_issue':
      return ['failed', 'rolled_back', 'timed_out'].includes(s.last_upgrade?.status ?? '')
    case 'grpc_only':
      return s.heartbeat_online && s.transport === 'grpc' && s.configured_transports.includes('grpc') && !s.configured_transports.some((t) => t !== 'grpc')
    case 'backup_active':
      return s.transport === 'websocket' || s.transport === 'https'
  }
}

export function serverTransportCoverage(s: Server): { label: string; hint: string } | null {
  if (!s.heartbeat_online) return null
  if (s.transport === 'websocket' || s.transport === 'https') return { label: '备用通道接管中', hint: '当前不是 gRPC；说明这条备用通道真实接过一次控制会话' }
  if (s.configured_transports.length === 0) return { label: '通道配置未上报', hint: '旧版节点不会上报；升级并重新接入后才能看到' }
  if (s.configured_transports.some((t) => t !== 'grpc')) return { label: '备用通道已配置', hint: '只表示节点有备用地址，不等于每条通道都验收过' }
  return { label: '仅 gRPC', hint: '需要补备用通道配置；当前在线不代表故障时能切换' }
}

/**
 * 服务器列表一行的唯一标签（12-06：行里警告最多一个短标签，≤ 8 字；完整解释在悬停与详情）。
 * 按要紧程度取第一个：状态（离线、未接入、已退役）→ 最近一次升级没成功或进行中 → 不能在线升级 → 节点端从未上报
 * → 只有 gRPC 一条控制通道 → 备用通道接管中 → 通道配置未上报。悬停文字是这台全部提示的原句（按同一顺序）。
 * 都没有返回 null（在线、正常的行不挂标签）。「可升级」不挂在行里（12-06：发版后几乎每行都是，等于没提示），
 * 由筛选里的「可升级 N」与页顶的一条提示管。
 */
export function serverRowFlag(s: Server, now: Date = new Date()): { label: string; tone: Tone; hint: string } | null {
  const state = serverStateView(s, now)
  const coverage = serverTransportCoverage(s)
  const upgradeLine = lastUpgradeLine(s, now)
  const blockNote = upgradeBlockNote(s)
  const offer = upgradeOffer(s)
  const hint = [
    serverNextStep(s, now),
    ...serverNotes(s, now),
    upgradeLine ? upgradeLine.text : null,
    blockNote,
    coverage && coverage.label !== '备用通道已配置' ? `${coverage.label}：${coverage.hint}` : null,
    offer,
  ]
    .filter((x): x is string => !!x)
    .join('\n')
  const flag = (label: string, tone: Tone) => ({ label, tone, hint })
  if (state.label !== '在线') return flag(state.label, state.tone)
  if (upgradeLine && upgradeLine.label !== '已升级') return flag(upgradeLine.label === '升级中' ? '升级中' : '升级没成功', upgradeLine.tone)
  if (blockNote) return flag('不能在线升级', 'warn')
  if (s.never_seen_node_count > 0) return flag('节点端未上报', 'warn')
  if (coverage?.label === '仅 gRPC') return flag('需补备用通道', 'warn')
  if (coverage?.label === '备用通道接管中') return flag('备用通道接管', 'neutral')
  if (coverage?.label === '通道配置未上报') return flag('通道未上报', 'neutral')
  return null
}

export const SERVER_FILTERS: ReadonlyArray<{ value: ServerFilter; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'online', label: '在线' },
  { value: 'offline', label: '离线' },
  { value: 'unenrolled', label: '未接入' },
  { value: 'retired', label: '已退役' },
]

export function parseServerFilter(raw: string | null): ServerFilter {
  return SERVER_FILTERS.find((f) => f.value === raw)?.value ?? 'all'
}

/** 在线 / 离线 / 未接入与界面状态同一口径（serverStateView），已退役单列 */
export function serverMatchesFilter(s: Pick<Server, 'status' | 'enrolled' | 'heartbeat_online' | 'last_heartbeat_at'>, f: ServerFilter, now: Date = new Date()): boolean {
  switch (f) {
    case 'all':
      return true
    case 'online':
      return serverStateView(s, now).label === '在线'
    case 'offline':
      return serverStateView(s, now).label === '离线'
    case 'unenrolled':
      return serverStateView(s, now).label === '未接入'
    case 'retired':
      return s.status === 'retired'
  }
}

/** 筛选页签上的计数（12-06 从顶部统计格挪进来）：「全部」不含已退役，与「全部」列表同口径 */
export function serverFilterCounts(list: readonly Server[], now: Date = new Date()): Record<ServerFilter, number> {
  const out: Record<ServerFilter, number> = { all: 0, online: 0, offline: 0, unenrolled: 0, retired: 0 }
  for (const s of list) {
    if (s.status !== 'retired') out.all++
    for (const f of ['online', 'offline', 'unenrolled', 'retired'] as const) if (serverMatchesFilter(s, f, now)) out[f]++
  }
  return out
}

/** 搜索词（不分大小写、空白分词都要命中）搜名称、地区、IP、主机名、备注；「全部」不带搜索词时藏掉已退役的（与节点列表同口径，要看去「已退役」） */
export function filterServers<T extends Pick<Server, 'name' | 'region_code' | 'city' | 'hostname' | 'public_ipv4' | 'public_ipv6' | 'notes' | 'status' | 'enrolled' | 'heartbeat_online' | 'last_heartbeat_at'>>(
  list: readonly T[],
  f: ServerFilter,
  query: string,
): T[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean)
  return list.filter((s) => {
    if (!serverMatchesFilter(s, f)) return false
    if (f === 'all' && s.status === 'retired' && words.length === 0) return false
    const hay = [s.name, s.region_code ? formatRegion(s.region_code) : '', s.city, s.hostname, s.public_ipv4, s.public_ipv6, s.notes].join('\n').toLowerCase()
    return words.every((w) => hay.includes(w))
  })
}

/** 服务器的公网 IP：有 IPv4 用 IPv4，没有就用 IPv6（双栈机器接入时走 IPv6，面板只回填了 IPv6）；都没有返回 '' */
export function serverPublicIp(s: Pick<Server, 'public_ipv4' | 'public_ipv6'>): string {
  return s.public_ipv4?.trim() || s.public_ipv6?.trim() || ''
}

/** 节点通道的显示名（后端 Server.transport / instance.transport 的三个值）；空或不认识返回空串 */
export function transportLabel(t: string): string {
  switch (t) {
    case 'grpc':
      return 'gRPC'
    case 'websocket':
      return 'WebSocket'
    case 'https':
      return 'HTTPS 轮询'
    default:
      return ''
  }
}

/**
 * 机器列表里一台机器的节点汇总（后端 instance.nodes，这台机器自己报的心跳与配置回执）：
 * 「节点 运行 3/4 · 配置落后 1 · 装不上 1」；面板没让这台服务器跑任何节点时返回空串
 */
export function instanceNodesLabel(n: ServerInstance['nodes']): string {
  if (n.expected === 0) return ''
  const parts = [`节点 运行 ${n.running}/${n.expected}`]
  if (n.degraded > 0) parts.push(`降级 ${n.degraded}`)
  if (n.down > 0) parts.push(`没起来 ${n.down}`)
  if (n.config_lagging > 0) parts.push(`配置落后 ${n.config_lagging}`)
  if (n.config_failed > 0) parts.push(`装不上 ${n.config_failed}`)
  return parts.join(' · ')
}

/**
 * 一台机器这次会话缺的可选能力（后端 instance.capabilities，名字与原因都由后端给）：
 * 离线或没有在途会话（清单为空）返回 null，不猜；全部支持返回空数组
 */
export function missingCapabilities(i: Pick<ServerInstance, 'online' | 'capabilities'>): ServerInstance['capabilities'] | null {
  if (!i.online || i.capabilities.length === 0) return null
  return i.capabilities.filter((c) => !c.supported)
}

/**
 * 卡片与详情副行（地区在它前面另用 ui 的 Region 画）：「IP · agent 版本 · 经通道」；没有 IP 省掉那一段；
 * 没有 agent 写「未连接」，有则「agent 1.8.2」
 */
export function serverSubtitle(s: Pick<Server, 'public_ipv4' | 'public_ipv6' | 'agent_version' | 'transport'>): string {
  const parts: string[] = []
  const ip = serverPublicIp(s)
  if (ip) parts.push(ip)
  parts.push(s.agent_version?.trim() ? `agent ${s.agent_version.trim()}` : '未连接')
  const via = transportLabel(s.transport)
  if (via) parts.push(`经 ${via}`)
  return parts.join(' · ')
}

/**
 * 卡片与详情的提示行（按顺序）：
 * status_reason 非空 → `原因：${status_reason}`；
 * status 为 ready 且 heartbeat_online 为 false → 有 last_heartbeat_at 时 `心跳 ${heartbeatLabel(at, now)}，可能已断开`，没有时「还没有收到心跳」；
 * never_seen_node_count > 0 → 这台服务器从未上报心跳…
 */
export function serverNotes(
  s: Pick<Server, 'status' | 'status_reason' | 'heartbeat_online' | 'last_heartbeat_at' | 'never_seen_node_count'>,
  now?: Date,
): string[] {
  const out: string[] = []
  if (s.status_reason?.trim()) out.push(`原因：${s.status_reason.trim()}`)
  if (s.status === 'ready' && !s.heartbeat_online) {
    out.push(s.last_heartbeat_at ? `心跳 ${heartbeatLabel(s.last_heartbeat_at, now)}，可能已断开` : '还没有收到心跳')
  }
  if (s.never_seen_node_count > 0)
    out.push(`这台服务器从未上报心跳，名下 ${s.never_seen_node_count} 个在役节点不会下发（多半还没装节点端）`)
  return out
}

/** 心跳新鲜窗口：与后端 NodeStaleAfter（90 秒）一致 */
const HEARTBEAT_FRESH_MS = 90_000

/**
 * 草稿服务器的下一步（卡片与详情同一句）；不是草稿回 null。
 * 后端的 heartbeat_online 只对 ready 为真（servers_validate 的 HeartbeatOnline），草稿要自己按 last_heartbeat_at 判 90 秒：
 * 没接入 → 「还没接入：签发安装令牌，在机器上用 root 执行」
 * 已接入且 90 秒内有心跳 → 「已接入：新建节点或把节点绑到这台，节点上线时这台自动投入服务」
 * 已接入但心跳断了 → `已接入，但节点端没连着面板（心跳 ${heartbeatLabel(at, now)}）：先在机器上检查节点端服务，再新建或绑定节点并上线`
 * 已接入但从没心跳 → 「已接入，但节点端还没连上面板：先在机器上检查节点端服务」
 */
export function serverNextStep(s: Pick<Server, 'status' | 'enrolled' | 'last_heartbeat_at'>, now: Date = new Date()): string | null {
  if (s.status !== 'draft') return null
  if (!s.enrolled) return '还没接入：签发安装令牌，在机器上用 root 执行'
  if (!s.last_heartbeat_at) return '已接入，但节点端还没连上面板：先在机器上检查节点端服务'
  if (now.getTime() - new Date(s.last_heartbeat_at).getTime() < HEARTBEAT_FRESH_MS) return '已接入：新建节点或把节点绑到这台，节点上线时这台自动投入服务'
  return `已接入，但节点端没连着面板（心跳 ${heartbeatLabel(s.last_heartbeat_at, now)}）：先在机器上检查节点端服务，再新建或绑定节点并上线`
}

/** 新建节点时所选服务器的接入状态：unknown 列表还没取到；unenrolled 没接入；never 接入了但从没心跳；offline 心跳断了；online 节点端连着面板 */
export type ServerLink = 'unknown' | 'unenrolled' | 'never' | 'offline' | 'online'

export function serverLink(
  s: Pick<Server, 'status' | 'enrolled' | 'heartbeat_online' | 'last_heartbeat_at'> | undefined,
  now: Date = new Date(),
): ServerLink {
  if (!s) return 'unknown'
  if (!s.enrolled) return 'unenrolled'
  if (!s.last_heartbeat_at) return 'never'
  if (s.status === 'ready') return s.heartbeat_online ? 'online' : 'offline'
  return now.getTime() - new Date(s.last_heartbeat_at).getTime() < HEARTBEAT_FRESH_MS ? 'online' : 'offline'
}

/** 新建节点表单「所在服务器」的提示：按 serverLink 分五种，说清保存后能不能直接显示 */
export function wizardServerHint(
  s: Pick<Server, 'status' | 'enrolled' | 'heartbeat_online' | 'last_heartbeat_at'> | undefined,
  now: Date = new Date(),
): string {
  const link = serverLink(s, now)
  switch (link) {
    case 'unknown':
      return '保存后尝试直接显示；显示不了会存为隐藏并说明原因'
    case 'unenrolled':
      return '还没接入：节点先存为隐藏；到「服务器」页签发安装令牌，在机器上用 root 执行安装命令后，在列表打开「显示」'
    case 'never':
      return '已接入，但节点端还没连上面板：保存后会显示，先在机器上检查节点端服务'
    case 'offline': {
      const at = s!.last_heartbeat_at!
      return `已接入，但节点端没连着面板（心跳 ${heartbeatLabel(at, now)}）：保存后会显示，先在机器上检查节点端服务`
    }
    case 'online':
      return s!.status === 'draft' ? '已接入：保存后直接显示，这台服务器随之投入服务' : '已接入：保存后直接显示'
  }
}

/** 新建前缀：后端「已保存但没能显示」的提示开头（nodes_serve.go 的 nodeSavedHiddenPrefix，两边逐字相同） */
export const NODE_SAVED_HIDDEN_PREFIX = '已保存为隐藏，暂未上线：'

/** 新建节点成功的提示；没能显示时后端提示已经单独弹过，这里返回 null 不重复 */
export function nodeCreatedToast(saved: { serving_status: string; warnings?: readonly string[] | null }): string | null {
  if (saved.serving_status === 'active') return '节点已保存并显示，用户更新订阅后就能用到'
  if (saved.warnings?.some((w) => w.startsWith(NODE_SAVED_HIDDEN_PREFIX))) return null
  return '节点已保存为隐藏：要显示时在列表打开开关'
}

/** 服务器详情的节点列表：server_id 等于 serverId 且未退役，保持原顺序 */
export function serverNodeLines<T extends Pick<NodeRow, 'server_id' | 'serving_status'>>(nodes: readonly T[], serverId: string): T[] {
  return nodes.filter((n) => n.server_id === serverId && n.serving_status !== 'retired')
}

/** 删除确认框的说明：名下节点怎么处理写清楚。 */
export function deleteServerNotice(s: Pick<Server, 'node_count'>): string {
  return s.node_count > 0
    ? `名下 ${s.node_count} 个节点一起处理：在役的退役、从订阅消失，草稿与已停用的解绑留作配置；机器身份吊销、节点端停服。历史流量与账单保留，删除后不能恢复。`
    : '删除后不能恢复。名下没有节点。'
}

// ---------------------------------------------------------------------------
// 占用条：CPU → cpu_bp/100，内存 → used/total，磁盘 → used/total；没有探针显示「—」
// ---------------------------------------------------------------------------
export type MeterLevel = 'normal' | 'warm' | 'hot'
export interface Meter {
  label: string
  percent: number | null
  level: MeterLevel
}
/** 设计稿三档：> 85 红、> 65 橙、其余墨色 */
export const meterLevel = (p: number): MeterLevel => (p > 85 ? 'hot' : p > 65 ? 'warm' : 'normal')

const ratio = (used: number | null, total: number | null) => (used === null || !total ? null : Math.min(100, Math.round((used / total) * 100)))

/** 占用还没有数据时的说明：没接入叫去装 agent；已接入（可能已在服务）说明还没收到上报，不再叫人去装 */
export function meterEmptyText(s: Pick<Server, 'enrolled'>): string {
  return s.enrolled ? '还没收到占用数据：agent 每分钟上报一次，稍后再看' : '装好 agent 后这里显示占用'
}

export function serverMeters(s: Pick<Server, 'cpu_bp' | 'mem_used_mb' | 'mem_total_mb' | 'disk_used_gb' | 'disk_total_gb'>): Meter[] {
  const cpu = s.cpu_bp === null ? null : Math.min(100, Math.round(s.cpu_bp / 100))
  return [
    ['CPU', cpu],
    ['内存', ratio(s.mem_used_mb, s.mem_total_mb)],
    ['磁盘', ratio(s.disk_used_gb, s.disk_total_gb)],
  ].map(([label, percent]) => ({ label: label as string, percent: percent as number | null, level: percent === null ? 'normal' : meterLevel(percent as number) }))
}

/** 卡片节点标签：GET v1/nodes 按 server_id 分组（契约：不逐台调 /servers/{id}/nodes），已退役的不列 */
export function nodesByServer(nodes: readonly NodeRow[]): Map<string, string[]> {
  const out = new Map<string, string[]>()
  for (const n of nodes) {
    if (!n.server_id || n.serving_status === 'retired') continue
    const list = out.get(n.server_id) ?? []
    list.push(`${n.name} · ${protocolLabel(n.node_type)}`)
    out.set(n.server_id, list)
  }
  return out
}

// ---------------------------------------------------------------------------
// 服务器表单：新建只需名称（其余接入后由 agent 回填），编辑是后端可改字段全集
// ---------------------------------------------------------------------------
export interface ServerForm {
  name: string
  region: string
  hostname: string
  ddnsHost: string
  publicIpv4: string
  publicIpv6: string
  privateIpv4: string
  architecture: string
  osName: string
  capacity: string
  notes: string
}

/** 表单键 → 请求字段；除 name、capacity 外都是可清空的文本（"" = 清空） */
const TEXT_FIELDS = [
  ['region', 'region', 64],
  ['hostname', 'hostname', 253],
  ['ddnsHost', 'ddns_host', 253],
  ['publicIpv4', 'public_ipv4', 0],
  ['publicIpv6', 'public_ipv6', 0],
  ['privateIpv4', 'private_ipv4', 0],
  ['architecture', 'architecture', 32],
  ['osName', 'os_name', 120],
  ['notes', 'notes', 2000],
] as const satisfies ReadonlyArray<readonly [keyof ServerForm, string, number]>

export const emptyServerForm = (): ServerForm => ({ name: '', region: '', hostname: '', ddnsHost: '', publicIpv4: '', publicIpv6: '', privateIpv4: '', architecture: '', osName: '', capacity: '32', notes: '' })

export function serverFormFrom(s: Server): ServerForm {
  return {
    name: s.name,
    // 地区照旧是一个文本框：编辑时预填「代码 城市」，保存时后端重新识别
    region: [s.region_code, s.city].filter(Boolean).join(' '),
    hostname: s.hostname ?? '',
    ddnsHost: s.ddns_host ?? '',
    publicIpv4: s.public_ipv4 ?? '',
    publicIpv6: s.public_ipv6 ?? '',
    privateIpv4: s.private_ipv4 ?? '',
    architecture: s.architecture ?? '',
    osName: s.os_name ?? '',
    capacity: String(s.capacity_nodes),
    notes: s.notes ?? '',
  }
}

const IPV4 = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/
/** 与迁移 00104 的 CHECK 同口径：至少两段的域名 */
const DDNS = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?(.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/
function isIpv6(v: string): boolean {
  if (!v.includes(':') || IPV4.test(v)) return false
  try {
    return new URL(`http://[${v}]/`).hostname.length > 2
  } catch {
    return false
  }
}

/** 与 validateServerFields / validateServerTextLimits 同口径；错误键用请求字段名，422 的 fields 可直接落回 */
export function validateServerForm(f: ServerForm): Record<string, string> {
  const errors: Record<string, string> = {}
  const name = f.name.trim()
  if (!name || [...name].length > 120) errors.name = '名称必须为 1 到 120 个字符'
  for (const [key, field, limit] of TEXT_FIELDS) {
    const v = f[key].trim()
    if (limit && [...v].length > limit) errors[field] = `内容过长，最多允许 ${limit} 个字符`
  }
  const ddns = f.ddnsHost.trim().toLowerCase()
  if (ddns && !DDNS.test(ddns)) errors.ddns_host = '填完整的域名，例如 home.example.com'
  if (f.publicIpv4.trim() && !IPV4.test(f.publicIpv4.trim())) errors.public_ipv4 = 'IP 地址格式不正确'
  if (f.privateIpv4.trim() && !IPV4.test(f.privateIpv4.trim())) errors.private_ipv4 = 'IP 地址格式不正确'
  if (f.publicIpv6.trim() && !isIpv6(f.publicIpv6.trim())) errors.public_ipv6 = 'IP 地址格式不正确'
  if (!/^\d+$/.test(f.capacity.trim()) || Number(f.capacity) <= 0) errors.capacity_nodes = '必须大于 0'
  return errors
}

/** POST v1/servers：只带填了的字段（DisallowUnknownFields，字段集与 CreateServerInput 一致） */
export function createServerBody(f: ServerForm): Record<string, unknown> {
  const body: Record<string, unknown> = { name: f.name.trim(), capacity_nodes: Number(f.capacity) }
  for (const [key, field] of TEXT_FIELDS) {
    const v = f[key].trim()
    if (v) body[field] = v
  }
  return body
}

/** PATCH v1/servers/{id}：只带改了的字段；省略 = 不改，"" = 清空，name 不能清空。没改动返回 null */
export function patchServerBody(s: Server, f: ServerForm): Record<string, unknown> | null {
  const before = serverFormFrom(s)
  const body: Record<string, unknown> = {}
  if (f.name.trim() !== before.name) body.name = f.name.trim()
  for (const [key, field] of TEXT_FIELDS) if (f[key].trim() !== before[key].trim()) body[field] = f[key].trim()
  if (Number(f.capacity) !== s.capacity_nodes) body.capacity_nodes = Number(f.capacity)
  return Object.keys(body).length ? { row_version: s.row_version, ...body } : null
}

/** 409「服务器容量不能低于当前节点占用」的 fields.capacity_nodes = "minimum=N" */
export function capacityMinimum(fields: Readonly<Record<string, string>>): number | null {
  const m = /^minimum=(\d+)$/.exec(fields.capacity_nodes ?? '')
  return m ? Number(m[1]) : null
}

// ---------------------------------------------------------------------------
// 权限组
// ---------------------------------------------------------------------------
export const POOL_STATUS: Readonly<Record<PoolStatus, { label: string; tone: Tone }>> = {
  active: { label: '启用', tone: 'neutral' },
  draining: { label: '排空中', tone: 'warn' },
  disabled: { label: '已停用', tone: 'neutral' },
}

/** 「绑定套餐」：套餐名用「、」连接，没有显示「—」 */
export const planNamesLabel = (p: Pick<Pool, 'plan_names'>) => (p.plan_names.length ? p.plan_names.join('、') : '—')

/**
 * 权限组名称旁的标签（12-06 减法：卡片改成表格行，每张卡下的整句提示删掉，只标例外）：
 * 绑了套餐但组里没有在役节点 → 「没有节点」（套餐用户拿不到线路）；没绑套餐 → 「没绑套餐」（暂不服务套餐用户）；非启用状态照写。
 */
export function poolFlags(p: Pick<Pool, 'plan_names' | 'active_nodes' | 'status'>): Array<{ label: string; tone: Tone; hint: string }> {
  const out: Array<{ label: string; tone: Tone; hint: string }> = []
  if (p.status !== 'active') out.push({ ...POOL_STATUS[p.status], hint: '不能再绑进新套餐，已有绑定照常下发' })
  if (p.plan_names.length > 0 && p.active_nodes === 0) out.push({ label: '没有节点', tone: 'warn', hint: '绑定的套餐用户拿不到线路：在节点详情「设置 › 访问」里把节点归入这个组' })
  // 没绑套餐不挂标签：「绑定套餐」列的「—」已经说了（12-06）
  return out
}

/** 设计稿显示「仅限 A、B」；没有限定为 null */
export const poolGroupsLabel = (p: Pick<Pool, 'allowed_user_groups'>) => (p.allowed_user_groups.length ? `仅限 ${p.allowed_user_groups.map((g) => g.name).join('、')}` : null)


/**
 * 契约：nodes > 0 或 plans > 0 时删除直接禁用，原因写在菜单项上（12-06：原来只在 title 里，看不到）；
 * 模板、发布记录、未用令牌这三种只有后端知道，靠 409 的消息。归档套餐不挡，删池时一起解绑（帮助里写）
 */
export function poolDeleteBlock(p: Pick<Pool, 'nodes' | 'plans'>): string | null {
  if (p.nodes > 0) return `还有 ${p.nodes} 个节点`
  if (p.plans > 0) return `绑着 ${p.plans} 个套餐`
  return null
}

export interface PoolForm {
  name: string
  code: string
  region: string
  status: PoolStatus
  /** R104「仅限用户组」名单（用户组 id）；空 = 不限定 */
  groupIds: string[]
}
export const emptyPoolForm = (): PoolForm => ({ name: '', code: '', region: '', status: 'active', groupIds: [] })
export const poolFormFrom = (p: Pool): PoolForm => ({ name: p.name, code: p.code, region: p.region, status: p.status, groupIds: p.allowed_user_groups.map((g) => g.id) })

const sameIds = (a: readonly string[], b: readonly string[]) => a.length === b.length && [...a].sort().join() === [...b].sort().join()

/**
 * POST v1/node-pools：name 必填，code 留空由后端从名字派生；status 被后端忽略，不传。
 * R104：只在真的限定了用户组时才带 allowed_user_group_ids
 */
export function createPoolBody(f: PoolForm): Record<string, unknown> {
  return {
    name: f.name.trim(),
    ...(f.code.trim() ? { code: f.code.trim() } : {}),
    ...(f.region.trim() ? { region: f.region.trim() } : {}),
    ...(f.groupIds.length ? { allowed_user_group_ids: f.groupIds } : {}),
  }
}

/** 编辑后这次保存是否会改动「仅限用户组」名单 */
export const poolGroupsChanged = (p: Pick<Pool, 'allowed_user_groups'>, f: Pick<PoolForm, 'groupIds'>) =>
  !sameIds(
    p.allowed_user_groups.map((g) => g.id),
    f.groupIds,
  )

/**
 * POST v1/node-pools/{id}：空串 = 不改，所以只带改了且非空的字段（名称与地区都清不空）；code 被后端忽略，不传。
 * R104 名单省略 = 不改、[] = 取消限定，只在名单真的变了才带。没改动返回 null
 */
export function patchPoolBody(p: Pool, f: PoolForm): Record<string, unknown> | null {
  const body: Record<string, unknown> = {}
  if (poolGroupsChanged(p, f)) body.allowed_user_group_ids = f.groupIds
  if (f.name.trim() && f.name.trim() !== p.name) body.name = f.name.trim()
  if (f.region.trim() && f.region.trim() !== p.region) body.region = f.region.trim()
  if (f.status !== p.status) body.status = f.status
  return Object.keys(body).length ? body : null
}

// ---------------------------------------------------------------------------
// 在线升级
// ---------------------------------------------------------------------------
export const UPGRADE_REASON_TEXT: Readonly<Record<string, string>> = {
  manifest_missing: '面板上没有节点端发布清单',
  signature_missing: '面板上没有有效的发布清单签名',
  manifest_invalid: '发布清单格式不对',
  binary_mismatch: '面板托管的节点端程序与发布清单不符',
  in_progress: '正在升级',
  not_ready: '服务器不在服务中',
  not_connected: '节点端没有连着面板',
  no_upgrade_support: '节点端版本太旧或没装升级助手，重装一次后才能在线升级',
  arch_unsupported: '发布清单里没有这台机器的架构',
  up_to_date: '已是最新版本',
  serial_not_newer: '目标版本不比这台上的新',
  not_found: '服务器不存在或已删除',
  download_failed: '下载新版本失败',
  sha256_mismatch: '下载的文件与发布清单的摘要不符',
  signature_invalid: '发布清单的签名验不过',
  busy: '这台已有一次升级在进行',
  apply_failed: '替换程序或重启失败，已保持旧版',
  confirm_timeout: '新版本没能连上面板，已自动装回旧版',
  rollback_failed: '装回旧版失败，需要登录服务器处理',
  unknown: '节点端没有给出原因',
}

export function upgradeReasonText(code: string | null | undefined): string {
  if (code === null || code === undefined || code === '') return '节点端没有给出原因'
  const text = UPGRADE_REASON_TEXT[code]
  return text ?? `原因码 ${code}`
}

/** 内核层防御参数：安装脚本认的就是这一个单词，命令末尾追加即可；已经带了不重复加，关掉时去掉 */
export const KERNEL_DEFENSE_FLAG = '--kernel-defense'

export function installCommandWith(command: string, kernelDefense: boolean): string {
  const base = command.trimEnd().replace(/\s+--kernel-defense$/, '')
  return kernelDefense ? `${base} ${KERNEL_DEFENSE_FLAG}` : base
}

export const UPGRADE_STATUS: Readonly<Record<UpgradeStatus, { label: string; tone: Tone }>> = {
  sent: { label: '升级中', tone: 'neutral' },
  staged: { label: '升级中', tone: 'neutral' },
  succeeded: { label: '已升级', tone: 'neutral' },
  failed: { label: '失败', tone: 'danger' },
  rolled_back: { label: '已装回旧版', tone: 'warn' },
  timed_out: { label: '超时', tone: 'warn' },
}

export function upgradeOffer(s: Pick<Server, 'upgrade'>): string | null {
  if (s.upgrade.available && s.upgrade.target_version) return `可升级到 ${s.upgrade.target_version}`
  return null
}

// serial_not_newer：节点端的发版序号只跟节点端代码走（build-release.sh），面板发版而节点端没改时最新的服务器落在这里，
// 意思同 up_to_date（二进制里写了版本号，摘要每版都不同），不是要处理的问题
const UPGRADE_BLOCK_SILENT = new Set(['not_ready', 'not_connected', 'up_to_date', 'serial_not_newer', 'in_progress'])

export function upgradeBlockNote(s: Pick<Server, 'upgrade'>): string | null {
  const { available, reason } = s.upgrade
  if (available || reason === null || UPGRADE_BLOCK_SILENT.has(reason)) return null
  return `不能在线升级：${upgradeReasonText(reason)}`
}

export function upgradeTarget(list: readonly Pick<Server, 'upgrade'>[]): string | null {
  for (const s of list) {
    if (s.upgrade.available && s.upgrade.target_version) return s.upgrade.target_version
  }
  return null
}

export function upgradeSelectable(s: Pick<Server, 'upgrade'>): boolean {
  return s.upgrade.available
}

/** 勾不了的行为什么勾不了（勾选框禁用时悬停显示）：节点端没变与已是最新都说「已是最新」 */
export function upgradeUnpickableWhy(s: Pick<Server, 'upgrade'>): string {
  const { reason } = s.upgrade
  if (reason === 'up_to_date' || reason === 'serial_not_newer') return '已是最新版本'
  return `不能在线升级：${upgradeReasonText(reason)}`
}

/** 一次批量升级最多几台：与 Go 的 UpgradeBatchMax 同值，超过后端整批拒绝 */
export const UPGRADE_BATCH_MAX = 50

/** 已勾满上限时，没勾的卡片不能再勾 */
export function upgradePickFull(picked: ReadonlySet<string>, id: string): boolean {
  return picked.size >= UPGRADE_BATCH_MAX && !picked.has(id)
}

export function pruneUpgradePicks(picked: ReadonlySet<string>, list: readonly Pick<Server, 'id' | 'upgrade'>[]): Set<string> {
  const out = new Set<string>()
  const byId = new Map(list.map((s) => [s.id, s]))
  for (const id of picked) {
    const s = byId.get(id)
    if (s && s.upgrade.available) out.add(id)
  }
  return out
}

const MS_24H = 24 * 60 * 60 * 1000

function lastUpgradePresentation(
  lu: NonNullable<Server['last_upgrade']>,
  hideSucceededAfter24h: boolean,
  now: Date,
): { label: string; tone: Tone; text: string } | null {
  const { status, target_version, reason_code, updated_at } = lu
  if (hideSucceededAfter24h && status === 'succeeded' && now.getTime() - new Date(updated_at).getTime() >= MS_24H) return null
  const { label, tone } = UPGRADE_STATUS[status]
  let text: string
  if (status === 'sent' || status === 'staged') text = `正在升级到 ${target_version}`
  else if (status === 'succeeded') text = `已升级到 ${target_version}`
  else if (status === 'rolled_back') text = `升级到 ${target_version}没成功：${upgradeReasonText(reason_code)}`
  else if (status === 'timed_out' && reason_code === null) text = `升级到 ${target_version}超时：十几分钟内没有结果，请查看节点端日志`
  else text = `升级到 ${target_version}${UPGRADE_STATUS[status].label}：${upgradeReasonText(reason_code)}`
  return { label, tone, text }
}

export function lastUpgradeLine(s: Pick<Server, 'last_upgrade'>, now: Date = new Date()): { label: string; tone: Tone; text: string } | null {
  if (s.last_upgrade === null) return null
  return lastUpgradePresentation(s.last_upgrade, true, now)
}

export function lastUpgradeDetail(s: Pick<Server, 'last_upgrade'>): { label: string; tone: Tone; text: string } | null {
  if (s.last_upgrade === null) return null
  return lastUpgradePresentation(s.last_upgrade, false, new Date())
}

export function upgradeConfirmBody(count: number, version: string): string {
  return `会重启这 ${count} 台服务器上的全部节点，正在连接的用户会断开后自动重连。新版本 3 分钟内连不上面板时，会自动装回旧版。整个过程约几分钟，结果显示在各台的卡片上。目标版本 ${version}。`
}

export function upgradeResultToast(r: ServerUpgradeResponse, names: ReadonlyMap<string, string>): { text: string; tone: 'ok' | 'danger' } {
  const failed = r.results.filter((x) => !x.ok)
  const n = r.results.length - failed.length
  const m = failed.length
  const listPart = (items: typeof failed) => {
    const shown = items.slice(0, 3).map((x) => `${names.get(x.server_id) ?? x.server_id}（${upgradeReasonText(x.reason)}）`)
    if (items.length <= 3) return shown.join('、')
    return `${shown.join('、')}等 ${m} 台`
  }
  if (m === 0) return { text: `已向 ${n} 台服务器下发升级到 ${r.target_version}`, tone: 'ok' }
  if (n === 0) return { text: `没有发起升级：${listPart(failed)}`, tone: 'danger' }
  return { text: `已向 ${n} 台下发升级，${m} 台没有发起：${listPart(failed)}`, tone: 'ok' }
}

/** 出站组一行：组名与它的成员，down 是正被跳过的成员数 */
export interface GroupHealthLine {
  group: string
  members: { member: string; up: boolean }[]
  down: number
}

/**
 * 一台机器的出站组健康（后端 instance.outbound_groups，按节点逐条）按组名汇总：每个节点各查各的，
 * 同名组在几个节点上都有时，任一节点报某成员不通就算它被跳过；组与成员保持后端给的先后。离线不显示（面板内存里没有）。
 */
export function groupHealthLines(i: Pick<ServerInstance, 'online' | 'outbound_groups'>): GroupHealthLine[] {
  if (!i.online) return []
  const byGroup = new Map<string, Map<string, boolean>>()
  for (const g of i.outbound_groups) {
    let members = byGroup.get(g.group)
    if (!members) byGroup.set(g.group, (members = new Map()))
    members.set(g.member, (members.get(g.member) ?? true) && g.up)
  }
  return [...byGroup].map(([group, members]) => {
    const list = [...members].map(([member, up]) => ({ member, up }))
    return { group, members: list, down: list.filter((m) => !m.up).length }
  })
}
