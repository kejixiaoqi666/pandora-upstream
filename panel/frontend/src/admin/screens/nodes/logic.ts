import { ApiError, isApiError } from '../../../core/api-error'
import { EMPTY_VALUE, formatCount, formatRelativeTime, regionLabel } from '../../../core/format'
import type { NodeRow, ProtocolSchema, ServingStatus } from './schemas'

export type Tone = import('../../../ui').StatusTagTone

/** 节点与服务器的语气 → `ui/Status` 圆点颜色（设计规范第 3 节：绿正常、蓝进行中、橙要处理、红出错、灰关闭） */
export const STATUS_TONE: Readonly<Record<Tone, import('../../../ui').StatusTone>> = { ok: 'ok', info: 'progress', warn: 'warn', danger: 'danger', neutral: 'off' }

// ---------------------------------------------------------------------------
// 状态：界面只有「在线 / 离线 / 已隐藏 / 已退役」（用户 2026-11-28 定草稿与已停用都叫隐藏），后端是 serving_status + stale
// ---------------------------------------------------------------------------
export type NodeFilter = 'all' | 'online' | 'offline' | 'disabled' | 'retired' | 'cert'

interface NodeState {
  filter: Exclude<NodeFilter, 'all' | 'cert'>
  label: string
  tone: Tone
  /** 状态旁的小字（现在没有用到的状态，保留给排空中一类） */
  note: string | null
}

export function nodeState(n: Pick<NodeRow, 'serving_status' | 'stale'>): NodeState {
  switch (n.serving_status) {
    case 'active':
      return n.stale ? { filter: 'offline', label: '离线', tone: 'danger', note: null } : { filter: 'online', label: '在线', tone: 'ok', note: null }
    case 'draft':
    case 'disabled':
      return { filter: 'disabled', label: '已隐藏', tone: 'neutral', note: null }
    case 'retired':
      return { filter: 'retired', label: '已下线', tone: 'neutral', note: null }
  }
}

/**
 * 「在线」一格的显示。online_users 是节点在设备识别窗口内（缺省 5 分钟）见过的用户数，节点离线后会在窗口过后降到 0：
 * 在役且心跳正常的节点照常显示人数，0 就写「0」（真的没人在线，不是没数据）；离线节点人数还大于 0 时 value「—」、
 * note「离线前 N 人在线」，降到 0 后不再提示；草稿、停用、退役的节点不服务用户，没人时写「—」
 */
export function onlineUsersView(n: Pick<NodeRow, 'serving_status' | 'stale' | 'online_users'>): { value: string; note: string | null } {
  const state = nodeState(n)
  const count = n.online_users ?? 0
  if (state.filter === 'offline') {
    if (count > 0) {
      return { value: EMPTY_VALUE, note: `离线前 ${formatCount(count)} 人在线` }
    }
    return { value: EMPTY_VALUE, note: null }
  }
  if (count > 0) return { value: formatCount(count), note: null }
  return { value: state.filter === 'online' ? '0' : EMPTY_VALUE, note: null }
}

/** 在线人数下面的小字：在线节点上这些人用了几台设备（在线 IP 数）；没有人在线、或不在线的节点不写 */
export function onlineDevicesLabel(n: Pick<NodeRow, 'serving_status' | 'stale' | 'online_users' | 'online_ips'>): string | null {
  if (nodeState(n).filter !== 'online' || !(n.online_users > 0) || !(n.online_ips > 0)) return null
  return `${formatCount(n.online_ips)} 台设备`
}

/**
 * 证书要处理：在役、报过证书状态，且申请失败（error_code 非空）或快到期 / 已过期（IP 证书 2 天内、其余 14 天内）。
 * 与 Go node/repo 的 CertAttentionBaseCond / CertFailingCond / CertExpiringCond 同口径
 */
export function certAttention(n: Pick<NodeRow, 'serving_status' | 'cert'>, now: number): boolean {
  if (n.serving_status !== 'active' || !n.cert) return false
  if (n.cert.error_code) return true
  if (!n.cert.not_after) return false
  const notAfterMs = new Date(n.cert.not_after).getTime()
  const id = n.cert.identifier ?? ''
  const isIP = id !== '' && (/^[0-9.]+$/.test(id) || id.includes(':'))
  const deadline = now + (isIP ? 2 : 14) * 86400_000
  return notAfterMs < deadline
}

/**
 * 前端筛选与搜索：节点总数不超过一页（1000）时在本地做；超过时同一组条件交给服务端
 * （GET v1/nodes 的 state 与 q、tag，node/repo 的 nodeListFilterSQL 与这里同一映射、同一组字段）。
 * 「全部」不含已退役；搜名称、展示名、服务器、国家、协议、地址、编号
 */
export function filterNodes(rows: readonly NodeRow[], filter: NodeFilter, query: string, tag = '', now = Date.now()): NodeRow[] {
  const q = query.trim().toLowerCase()
  return rows.filter((n) => {
    if (filter === 'cert') {
      if (!certAttention(n, now)) return false
    } else {
      const state = nodeState(n).filter
      if (filter === 'all' ? state === 'retired' : state !== filter) return false
    }
    if (tag && !n.tags.includes(tag)) return false
    if (!q) return true
    // 地区也按中文名搜：名称不带地区的节点（「东京 03」）搜「日本」也要找得到
    const hay = [n.name, n.display_name, n.server_name, n.country_code, regionLabel(n.country_code)?.name, n.node_type, n.server_host, String(n.node_no)]
      .filter(Boolean)
      .join(' ')
      .toLowerCase()
    return hay.includes(q)
  })
}

/**
 * 交给服务端的搜索词：服务端只认地区代码（concat_ws 里是 country_code），整词是某个已有地区的中文名时换成代码，
 * 其余原样。地区名从已取到的节点里认，不另维护一张表
 */
export function serverSearchTerm(query: string, rows: readonly Pick<NodeRow, 'country_code'>[]): string {
  const q = query.trim()
  if (!q) return q
  for (const n of rows) {
    const r = regionLabel(n.country_code)
    if (r && r.name === q) return r.code
  }
  return q
}

/**
 * 列表行首画不画旗：名称以国旗 emoji 开头的不画（emoji 就在同一位置），其余只画旗（12-06：国旗只画旗，
 * 不带「JP 日本」，地区与城市在旗的悬停里）
 */
export function regionLead(name: string): 'none' | 'flag' {
  return /^[\u{1F1E6}-\u{1F1FF}]{2}/u.test(name) ? 'none' : 'flag'
}

/**
 * 列表所有行的标签去重（区分大小写，与筛选口径一致）后按中文习惯排序
 */
export function tagOptions(rows: readonly NodeRow[]): string[] {
  const set = new Set<string>()
  for (const r of rows) {
    for (const t of r.tags) {
      set.add(t)
    }
  }
  return Array.from(set).sort((a, b) => a.localeCompare(b, 'zh-Hans-CN'))
}

/**
 * 构造批量修改节点的请求体：items 带 row_version，reason 去首尾空白
 */
export function batchEditBody(rows: readonly NodeRow[], set: Record<string, unknown>, reason: string) {
  return {
    items: rows.map((n) => ({ id: n.id, row_version: n.row_version })),
    set,
    reason: reason.trim(),
  }
}

/**
 * 批量修改被拒：后端把出错的节点名写在文案里（「节点「X」：…」），422 的原因在 fields 里，另带 node_id、row_version 两个定位键。
 * 合成一句「哪个节点、为什么」，定位键不给人看（原样交给 useFailure 会把节点编号当成原因提示出来）
 */
export function batchEditError(error: unknown): unknown {
  if (!isApiError(error) || !error.fields.node_id) return error
  const reason = Object.entries(error.fields).find(([k, v]) => k !== 'node_id' && k !== 'row_version' && v)?.[1]
  const message = error.status === 422 && reason ? error.message.replace(/^(.*」：).*$/s, (_, who: string) => who + reason) : error.message
  return new ApiError({ status: error.status, code: error.code, message, requestId: error.requestId })
}

/**
 * 列表一行显示用到的字段：NodeLine 只拿这些，memo 也只比这些——心跳时刻、版本号等
 * 不在行上显示的字段变了，不重渲染这一行。行上新显示一个字段就加进这里（类型会逼着加）。
 * tags 数组和 traffic 对象靠 react-query 的结构共享，没变时引用不变，sameNodeLine 的 Object.is 照样成立
 */
export const NODE_LINE_FIELDS = [
  'id',
  'row_version',
  'allow_standalone_sale',
  'name',
  'region_code',
  'city',
  'server_host',
  'server_port',
  'node_type',
  'server_id',
  'server_name',
  'pools',
  'online_users',
  'online_ips',
  'cpu_percent',
  'traffic_bytes_24h',
  'serving_status',
  'stale',
  'delivered_to_users',
  'delivery_note',
  'tags',
  'traffic',
  'relay_count',
  'ech_enabled',
  'cert',
] as const satisfies ReadonlyArray<keyof NodeRow>

export type NodeLineData = Pick<NodeRow, (typeof NODE_LINE_FIELDS)[number]>

export const sameNodeLine = (a: NodeLineData, b: NodeLineData): boolean => a === b || NODE_LINE_FIELDS.every((k) => Object.is(a[k], b[k]))

// ---------------------------------------------------------------------------
// 文案
// ---------------------------------------------------------------------------
/** 心跳：没有过写「从未」，其余照 formatRelativeTime */
export function heartbeatLabel(at: string | null, now?: Date): string {
  return at ? formatRelativeTime(at, now) : '从未'
}

export const addressLabel = (n: Pick<NodeRow, 'server_host' | 'server_port'>) => (n.server_host ? `${n.server_host}${n.server_port ? `:${n.server_port}` : ''}` : '未设置地址')

/** 协议显示名：node_type 小写存储，界面按惯用写法 */
const PROTOCOL_LABELS: Readonly<Record<string, string>> = {
  vless: 'VLESS',
  vmess: 'VMess',
  trojan: 'Trojan',
  shadowsocks: 'Shadowsocks',
  hysteria2: 'Hysteria2',
  tuic: 'TUIC',
  juicity: 'Juicity',
  naive: 'Naive',
  anytls: 'AnyTLS',
  shadowtls: 'ShadowTLS',
  mieru: 'Mieru',
  socks: 'SOCKS',
  http: 'HTTP',
  hy3: 'HY3',
  fless: 'Fless',
  fraw: 'Fraw',
}

export const protocolLabel = (t: string | null) => (t ? (PROTOCOL_LABELS[t] ?? t) : '未设置协议')

/** 协议卡片顺序（新建向导与下拉） */
export const PROTOCOL_ORDER = Object.keys(PROTOCOL_LABELS)

/** 新建节点「地区」下拉：国家两位代码 · 中文名；选「其他地区」时手动填两位代码 */
export const REGIONS: ReadonlyArray<readonly [string, string]> = [
  ['HK', 'HK · 香港'],
  ['TW', 'TW · 台湾'],
  ['JP', 'JP · 日本'],
  ['KR', 'KR · 韩国'],
  ['SG', 'SG · 新加坡'],
  ['US', 'US · 美国'],
  ['GB', 'GB · 英国'],
  ['DE', 'DE · 德国'],
  ['FR', 'FR · 法国'],
  ['NL', 'NL · 荷兰'],
  ['CA', 'CA · 加拿大'],
  ['AU', 'AU · 澳大利亚'],
  ['IN', 'IN · 印度'],
  ['TR', 'TR · 土耳其'],
  ['RU', 'RU · 俄罗斯'],
]

/** 协议卡片右侧小字：单 UDP 传输标 UDP，否则 TCP */
export const protocolKind = (s: ProtocolSchema) => (s.enums?.network?.length === 1 && s.enums.network[0] === 'udp' ? 'UDP' : 'TCP')

/**
 * 「显示节点」给隐藏的节点（草稿或已停用）用：后端 activate 一步推到 active，并把所在服务器置为就绪（服务器还没就绪时也能用）。
 */
export const canActivate = (n: Pick<NodeRow, 'serving_status'>) => n.serving_status === 'draft' || n.serving_status === 'disabled'

/** 下拉「暂不绑定」的说明：新建向导的服务器下拉与提示同一句 */
export const UNBOUND_HINT = '暂不绑定：节点先作为配置存着，不占端口、不下发；要上线时在详情「身份与操作」里绑定服务器'

/**
 * 「吊销身份」的影响范围文案。接入身份挂在服务器上（Go `RevokeNodeIdentity` → `revokeServerIdentities`）：
 * 吊销的是整台服务器的身份，并作废它的待用安装令牌，这台上的所有节点一起断开。文案写明服务器名和受影响的节点
 * （列表没取到时不猜数字）
 */
export interface RevokeScope {
  title: string
  description: string
  confirmTitle: string
  confirmBody: string
  doneToast: string
}

type ScopeNode = Pick<NodeRow, 'id' | 'name' | 'server_id' | 'serving_status' | 'online_users'>

/** 吊销身份的文案：接入身份挂在服务器上，吊销一个节点的身份就是吊销整台服务器（Go RevokeNodeIdentity → revokeServerIdentities），同机节点一起断开 */
export function revokeScope(node: Pick<NodeRow, 'id' | 'name' | 'server_id' | 'server_name'>, all: readonly ScopeNode[] | undefined): RevokeScope {
  const server = `「${node.server_name ?? '所在服务器'}」`
  const peers = all?.filter((n) => n.server_id === node.server_id && n.serving_status !== 'retired')
  const others = peers?.filter((n) => n.id !== node.id) ?? []
  const names = others
    .slice(0, 3)
    .map((n) => `「${n.name}」`)
    .join('、')
  const who = !peers
    ? '这台服务器上的所有节点'
    : others.length === 0
      ? `这台服务器上的 1 个节点（只有「${node.name}」）`
      : `这台服务器上的 ${peers.length} 个节点（「${node.name}」和${names}${others.length > 3 ? ` 等 ${others.length} 个` : ''}）`
  const count = peers ? ` ${peers.length} 个节点` : '所有节点'
  const online = (peers ?? []).reduce((sum, n) => sum + (n.serving_status === 'active' ? n.online_users : 0), 0)
  return {
    title: '吊销服务器身份',
    description: `接入身份属于服务器${server}，不是这一个节点：吊销后这台上的${count}一起停服，要在服务器上重新安装才能恢复。用于机器被入侵或转让。`,
    confirmTitle: `吊销服务器${server}的接入身份？`,
    confirmBody:
      `会影响${who}：一起被拒绝接入，心跳停止后显示离线；这台服务器的待用安装令牌一并作废。` +
      (online > 0 ? `这些节点上现在有 ${formatCount(online)} 人在线，会立刻断开。` : '') +
      '各节点的配置和显示状态不变；要恢复，到「服务器」页重新签发安装令牌、在机器上重新执行安装命令。',
    doneToast: `已吊销服务器${server}的接入身份，上面的${count}心跳停止后会显示离线`,
  }
}

/** 上线按钮置灰的原因：没绑服务器时返回提示，能上线（就状态而言）时返回 null */
export function activateBlock(n: Pick<NodeRow, 'server_id'>): string | null {
  return n.server_id == null ? '先在「身份与操作」里绑定服务器再显示' : null
}

/** 复制节点置灰的原因：存量草稿还没配协议时没有可复制的内容（后端同样回 409）；能复制时返回 null */
export function copyBlock(n: Pick<NodeRow, 'node_type'>): string | null {
  return n.node_type ? null : '这个节点还没有配置协议，没有可复制的内容'
}

/** 复制节点的名字校验：留空合法（后端自动取「原名 副本」，重名再加序号）；填了就 1–64 个字符，与后端 nodeValidateName 同口径 */
export function copyNameProblem(raw: string): string | null {
  const name = raw.trim()
  if (name === '') return null
  return [...name].length > 64 ? '名称必须为 1 到 64 个字符' : null
}

/** POST v1/nodes/:id/copy 的请求体：名字去空白，留空时后端自己取名 */
export const copyBody = (raw: string) => ({ name: raw.trim() })

/** 复制成功的提示：照 Xboard 留在原服务器、端口自动挑空的（后端 copyPort），复制出来是隐藏的；源节点没绑服务器时副本也不绑 */
export const nodeCopiedToast = (name: string, bound: boolean) =>
  bound
    ? `已复制「${name}」：留在原服务器，端口自动挑了空的；复制出来是隐藏的，打开列表里的开关就能显示`
    : `已复制「${name}」：复制出来是隐藏的，还没绑服务器；绑定后就能显示`

// ---------------------------------------------------------------------------
// 服务状态转换：与后端 node_status.go 的 nodeServingTransitions 一致（retired 只走 retire 接口）
// ---------------------------------------------------------------------------
const EDGES: Readonly<Record<ServingStatus, readonly ServingStatus[]>> = {
  draft: ['active', 'retired'],
  active: ['disabled', 'retired'],
  disabled: ['active', 'retired'],
  retired: [],
}

export const canTransition = (from: ServingStatus, to: ServingStatus) => EDGES[from].includes(to)

/** 批量启用 / 停用：整批有一条非法后端就整批 409，所以只提交能转的（启用还要已绑服务器），其余计数告诉管理员 */
export function batchPlan(rows: readonly NodeRow[], to: 'active' | 'disabled'): { items: Array<{ id: string; row_version: number }>; skipped: number } {
  const ok = rows.filter((n) => n.serving_status !== to && canTransition(n.serving_status, to) && (to !== 'active' || n.server_id != null))
  return { items: ok.map((n) => ({ id: n.id, row_version: n.row_version })), skipped: rows.length - ok.length }
}

/** 批量显示 / 隐藏的确认文字：实际会变的个数、跳过的个数，隐藏时写明正在用的人会断开 */
export function batchConfirmBody(rows: readonly NodeRow[], to: 'active' | 'disabled'): string {
  const plan = batchPlan(rows, to)
  const changing = new Set(plan.items.map((i) => i.id))
  if (changing.size === 0) return `选中的节点当前状态都不能${to === 'active' ? '显示' : '隐藏'}，不会有变化。`
  const skipped = plan.skipped ? `另外 ${plan.skipped} 个当前状态不能${to === 'active' ? '显示或没绑服务器' : '隐藏'}，会跳过。` : ''
  if (to === 'active') return `${changing.size} 个节点会下发给有权限的用户，用户更新订阅后就能用到。${skipped}`
  const online = rows.reduce((sum, n) => sum + (changing.has(n.id) && n.serving_status === 'active' ? n.online_users : 0), 0)
  return `${changing.size} 个节点会从用户订阅里消失。${online > 0 ? `上面现在有 ${formatCount(online)} 人在线，会断开。` : ''}${skipped}`
}

// ---------------------------------------------------------------------------
// 排序：本地上下移，完成时按新顺序给 10、20、30… 只提交变了的（每项 row_version +1，变得少冲突也少）
// ---------------------------------------------------------------------------
export function moveItem<T>(list: readonly T[], index: number, delta: -1 | 1): T[] {
  const j = index + delta
  if (j < 0 || j >= list.length) return [...list]
  const next = [...list]
  ;[next[index], next[j]] = [next[j]!, next[index]!]
  return next
}

export function orderItems(ordered: readonly Pick<NodeRow, 'id' | 'row_version' | 'sort_order'>[]): Array<{ id: string; row_version: number; sort_order: number }> {
  return ordered.map((n, i) => ({ id: n.id, row_version: n.row_version, sort_order: (i + 1) * 10 })).filter((item, i) => item.sort_order !== ordered[i]!.sort_order)
}

/** 地址查询串 f 的取值 → 状态筛选；认不出的一律 'all' */
export function parseNodeFilter(raw: string | null): NodeFilter {
  if (raw === 'online' || raw === 'offline' || raw === 'disabled' || raw === 'retired' || raw === 'cert') return raw
  return 'all'
}

/** 筛选页签上的计数（12-06 从页脚挪上来，数字就在要点的那个页签上）：「全部」不含已下线，其余按 nodeState 分 */
export function nodeCounts(rows: readonly Pick<NodeRow, 'serving_status' | 'stale'>[]): Record<Exclude<NodeFilter, 'cert'>, number> {
  const counts = { all: 0, online: 0, offline: 0, disabled: 0, retired: 0 }
  for (const n of rows) {
    const f = nodeState(n).filter
    counts[f] += 1
    if (f !== 'retired') counts.all += 1
  }
  return counts
}

// ---------------------------------------------------------------------------
// 行内显示 / 隐藏开关（照 Xboard 节点列表的「显示」开关，用户 2026-11-28 定草稿也有）：
// 在役是开，草稿与已停用是关；打开一律走上线（activate：草稿、已停用都能上，服务器随之就绪），关上走停用；退役没有开关
// ---------------------------------------------------------------------------
export interface RowToggle {
  /** 开关现在是开的（在役） */
  on: boolean
  /** 不能点的原因；null = 能点 */
  reason: string | null
}

export function rowToggle(n: Pick<NodeRow, 'serving_status' | 'server_id'>): RowToggle | null {
  if (n.serving_status === 'active') return { on: true, reason: null }
  if (n.serving_status === 'draft' || n.serving_status === 'disabled') return { on: false, reason: n.server_id == null ? '没绑服务器，先在详情里绑定' : null }
  return null
}

// ---------------------------------------------------------------------------
// 列表行末「⋯」菜单：打开详情、复制、独立售卖与跳到「身份与操作」（启停有行内开关，绑定与删除在详情页有检查与确认）
// ---------------------------------------------------------------------------
export type NodeRowKey = 'detail' | 'copy' | 'sale' | 'ops' | 'delete'

export interface NodeRowEntry {
  key: NodeRowKey
  label: string
  /** 灰着的原因；null = 能点 */
  reason: string | null
}

export function nodeRowEntries(n: Pick<NodeRow, 'node_type' | 'serving_status' | 'allow_standalone_sale'>): NodeRowEntry[] {
  return [
    { key: 'detail', label: '打开详情', reason: null },
    { key: 'copy', label: '复制节点', reason: copyBlock(n) },
    { key: 'sale', label: n.allow_standalone_sale ? '关闭独立售卖' : '允许独立售卖', reason: n.serving_status === 'retired' ? '已下线的节点不能改' : null },
    { key: 'ops', label: '身份与绑定', reason: null },
    { key: 'delete', label: '删除…', reason: null },
  ]
}

/** 新建前缀：后端「已保存但没能显示」的提示开头（nodes_serve.go 的 nodeSavedHiddenPrefix，两边逐字相同） */
export const NODE_SAVED_HIDDEN_PREFIX = '已保存为隐藏，暂未上线：'

/** 新建节点成功的提示；没能显示时后端提示已经单独弹过，这里返回 null 不重复 */
export function nodeCreatedToast(saved: { serving_status: string; warnings?: readonly string[] | null }): string | null {
  if (saved.serving_status === 'active') return '节点已保存并显示，用户更新订阅后就能用到'
  if (saved.warnings?.some((w) => w.startsWith(NODE_SAVED_HIDDEN_PREFIX))) return null
  return '节点已保存为隐藏：要显示时在列表打开开关'
}

export const FILTERS: ReadonlyArray<{ value: Exclude<NodeFilter, 'cert'>; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'online', label: '在线' },
  { value: 'offline', label: '离线' },
  { value: 'disabled', label: '已隐藏' },
  { value: 'retired', label: '已下线' },
]

/** 服务端搜索的防抖：节点超过一页、搜索交给服务端时，停手 300 毫秒再发请求 */
export const SEARCH_DEBOUNCE_MS = 300

/** 筛选 / 搜索 / 标签写回地址，默认项省略查询键 */
export function listQueryParams(f: NodeFilter, q: string, tag: string) {
  return {
    f: f === 'all' ? null : f,
    q: q || null,
    tag: tag || null,
  }
}
