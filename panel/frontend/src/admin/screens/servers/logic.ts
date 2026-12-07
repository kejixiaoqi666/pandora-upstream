// 服务器的纯函数：状态与快捷开关、列表筛选与搜索、接入与心跳、新建节点向导里的服务器提示、占用条（12-07 从 nodes/infra.ts 拆出，只搬不改）

import { formatRegion } from '../../../core/format'
import { heartbeatLabel, protocolLabel, type Tone } from '../nodes/logic'
import type { NodeRow } from '../nodes/schemas'
import type { Server, ServerInstance, ServerStatus } from './schemas'
import { lastUpgradeLine, upgradeBlockNote, upgradeOffer } from './upgrade'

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
