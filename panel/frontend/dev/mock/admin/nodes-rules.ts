// 后台假后端：节点的上线规则、下发判定、列表与详情形状、校验（从 nodes.ts 拆出）

import type { Json, MockResult } from '../types.ts'
import {
  activeIdentitySeq,
  heartbeatStale,
  serverById,
  serverEnrolled,
  serverMetricsLatest,
  SERVER_STATUS_LABEL,
  servers,
} from './nodes-infra-servers.ts'
import { pools } from './nodes-infra.ts'
import { applyXB, XB_BODY_KEYS, XB_EXCEEDED_NOTE, xbAdmin, xbErrors, xbRow } from './nodes-xb.ts'
import { mockNow, mockDate } from '../clock.ts'
import { SCHEMAS, err, hbOf, int, invalid, store, text } from './nodes-store.ts'
import type { Node } from './nodes-store.ts'

const NO_POOL_NOTE = '未划入权限组，不服务任何用户'

// 服务器状态机里能进 ready 的状态（已 ready 的不动）
const SERVER_TO_READY = ['draft', 'draining', 'maintenance']

// 节点还没绑服务器就上线时的文案（activate 与批量改状态同一条）
export const UNBOUND_ACTIVATE = '节点还没有绑定服务器，先在节点详情「身份与操作」里绑定服务器再上线'

// 新建时上线没成的提示开头，逐字同 node/service 的 nodeSavedHiddenPrefix
export const SAVED_HIDDEN_PREFIX = '已保存为隐藏，暂未上线：'

/** 上线前的检查（不含版本号与退役），照 ActivateNode 的顺序；能上线回 null */
export function activateRefusal(n: Node): string | null {
  if (!n.server_id) return UNBOUND_ACTIVATE
  if (!protocolReady(n)) return '节点的协议配置还没就绪（协议类型、对外地址、端口），补齐后再上线'
  const srv = serverById(n.server_id)
  if (!srv) return '节点所在的服务器已删除，不能上线'
  if (!serverEnrolled(srv)) return SERVER_NOT_ENROLLED
  if (srv.status !== 'ready' && !SERVER_TO_READY.includes(srv.status)) return `节点所在的服务器处于「${SERVER_STATUS_LABEL[srv.status] ?? srv.status}」，不能投入服务：把节点换绑到其他服务器后再上线`
  return null
}

export function applyActivate(n: Node): void {
  n.serving_status = 'active'
  serverById(n.server_id!)!.status = 'ready'
  touch(n)
}

/** 复制节点的端口：照 copyPort，从原端口 +1 往上挑同一台服务器上没人占的；原节点没绑或没端口回 null（复制出来不绑） */
export function copyPort(src: Node): number | null {
  if (!src.server_id || src.server_port === null) return null
  for (let p = src.server_port + 1; p <= 65535; p++) {
    if (!store.some((x) => !x.deleted && x.serving_status !== 'retired' && x.server_id === src.server_id && x.server_port === p)) return p
  }
  return null
}

/** 照 Go serverNotEnrolledMsg */
export const SERVER_NOT_ENROLLED = '服务器还没接入：先到「服务器」页签发安装令牌，在机器上用 root 执行安装命令'

/** 照 Go nodeProtocolReady：协议类型、对外地址、端口、schema 版本 */
const protocolReady = (n: Node): boolean => Boolean(n.node_type && n.server_host && n.server_port !== null && n.protocol_schema_version > 0)

/** 上线成功但不会服务任何人的提示（与 delivery_note 同口径，R105 / R113；见 node/service 的 nodeNoPoolWarning） */
export function activationWarnings(n: Node): string[] {
  if (n.pool_ids.length === 0) return [NO_POOL_NOTE]
  return pools.some((p) => n.pool_ids.includes(p.id) && p.plans.length) ? [] : ['所在权限组没有绑定任何套餐，暂时不服务任何用户']
}

// subscription.DeliveryState / NodeDeliveryFacts.Refine 的文案，与 Go 一字不差
const DELIVERY_NOTES = {
  unbound: '未绑定服务器，不下发：先在节点详情「身份与操作」里绑定服务器，再上线',
  notActive: '节点不在服务中（草稿、已停用或已退役）',
  noPool: NO_POOL_NOTE,
  poolInactive: '所在权限组未启用，不下发',
  poolUnbound: '所在权限组没有绑定任何套餐，不会出现在任何用户的订阅里',
  neverSeen: '所在服务器从未上报过心跳，不下发 —— 多半是还没在机器上安装节点端。发出去就是一条必然连不上的线路',
  exceeded: XB_EXCEEDED_NOTE,
  nodeNotReady: '协议、端口或可连地址不完整，不下发',
  serverNotReady: '所属服务器未就绪或已删除，不下发',
  stale: '心跳已超时：同套餐还有在线的节点时，订阅里先不给它；同套餐的节点都没心跳时才照发，免得用户的订阅变成空的。先查这台服务器为什么断开',
}

/** repo.DeliverableNodeCond 的镜像：与用户、套餐都无关的节点自身条件 */
function deliverable(n: Node): boolean {
  const srv = serverById(n.server_id)
  return Boolean(n.serving_status === 'active' && !n.xb.exceeded_at && srv && srv.status === 'ready' && !!srv.last_heartbeat_at)
}

/** 套餐页 GET v1/plans/{id}/pools 的 deliverable_nodes：池里节点自身可下发的个数 */
export const deliverableNodesInPool = (poolId: string): number => store.filter((n) => n.pool_ids.includes(poolId) && deliverable(n)).length

/** 防御开关的权限组覆盖要按服务器算有效档位：这台服务器上有哪些池的节点（与 Go 按 node_pool_members 合并同口径） */
export const poolIDsOfServer = (serverId: string): string[] =>
  [...new Set(store.filter((n) => !n.deleted && n.server_id === serverId).flatMap((n) => n.pool_ids))]

/** 后台节点列表的 delivered_to_users / delivery_note：按 Go nodeDeliveryVerdict 顺序判定 */
function deliveryOf(n: Node): { delivered: boolean; note: string } {
  // 删服务器时退役的节点也没有服务器，但已不能再绑，照「未在役」说（同 Go nodeDeliveryVerdict）
  if (!n.server_id && n.serving_status !== 'retired') return { delivered: false, note: DELIVERY_NOTES.unbound }
  if (n.serving_status !== 'active') return { delivered: false, note: DELIVERY_NOTES.notActive }
  if (n.pool_ids.length === 0) return { delivered: false, note: DELIVERY_NOTES.noPool }
  const own = pools.filter((p) => n.pool_ids.includes(p.id))
  if (!own.some((p) => p.status === 'active')) return { delivered: false, note: DELIVERY_NOTES.poolInactive }
  if (!own.some((p) => p.plans.length)) return { delivered: false, note: DELIVERY_NOTES.poolUnbound }
  const hb = hbOf(n)
  if (!hb) return { delivered: false, note: DELIVERY_NOTES.neverSeen }
  if (n.xb.exceeded_at) return { delivered: false, note: DELIVERY_NOTES.exceeded }
  if (!deliverable(n)) {
    const srv = serverById(n.server_id)
    return { delivered: false, note: srv?.status === 'ready' ? DELIVERY_NOTES.nodeNotReady : DELIVERY_NOTES.serverNotReady }
  }
  const fresh = mockNow() - new Date(hb).getTime() < 600_000
  return { delivered: true, note: fresh ? '' : DELIVERY_NOTES.stale }
}

export function listRow(n: Node) {
  const srv = serverById(n.server_id)
  const own = pools.filter((p) => n.pool_ids.includes(p.id)).sort((a, b) => a.name.localeCompare(b.name, 'zh'))
  const hb = hbOf(n)
  const stale = heartbeatStale(hb)
  const { delivered, note } = deliveryOf(n)
  const m = serverMetricsLatest(srv)
  return {
    id: n.id,
    node_no: n.node_no,
    row_version: n.row_version,
    name: n.name,
    serving_status: n.serving_status,
    allow_standalone_sale: n.allow_standalone_sale,
    relay_only: n.relay_only,
    server_id: n.server_id,
    server_name: srv?.name ?? null,
    pools: own.map((p) => ({ id: p.id, name: p.name, status: p.status })),
    agent_version: srv?.agent_version ?? null,
    hostname: srv?.hostname ?? null,
    public_ipv4: srv?.public_ipv4 ?? null,
    cpu_cores: srv?.cpu_cores ?? null,
    memory_mb: srv?.memory_mb ?? null,
    disk_gb: srv?.disk_gb ?? null,
    last_heartbeat_at: hb,
    stale,
    delivered_to_users: delivered,
    delivery_note: note,
    identity_serial: activeIdentitySeq(srv),
    // 与 service.nodeMovableState 同口径：草稿或已停用能改绑 / 解绑
    movable: n.serving_status !== 'retired',
    created_at: n.created_at,
    node_type: n.node_type,
    server_host: n.server_host,
    server_port: n.server_port,
    display_name: n.display_name,
    country_code: n.country_code,
    // 与 Go 的 nodeCity 同口径：服务器地区与节点国家相同时才给城市
    region_code: n.country_code,
    city: srv && n.country_code && srv.region_code === n.country_code ? srv.city : '',
    sort_order: n.sort_order,
    online_users: n.online_users,
    online_ips: n.online_ips,
    traffic_bytes_24h: n.traffic_bytes_24h,
    cpu_percent: m?.cpu_percent ?? null,
    mem_percent: m?.mem_percent ?? null,
    metrics_at: m?.at ?? null,
    granted_plans: [...new Set(own.flatMap((p) => p.plans))].sort(),
    cert: n.cert,
    reality_target: n.reality_target,
    effective_state: n.effective_state,
    last_apply_failure: n.last_apply_failure,
    ...xbRow(n.xb),
  }
}

/** GET v1/nodes?id= 的一行：列表行加上编辑表单才用的字段（对应 node/handler 的 nodeDetailResponse） */
export function detailRow(n: Node) {
  return {
    ...listRow(n),
    traffic_rate: n.traffic_rate,
    protocol_config: redact(n.protocol_config),
    protocol_schema_version: n.protocol_schema_version,
    config_validated_at: n.node_type ? n.updated_at : null,
  }
}

const ipIdentifier = (id: string | null): boolean => Boolean(id && (/^[0-9.]+$/.test(id) || id.includes(':')))

/** 照 Go CertExpiringCond：证书快到期（IP 2 天、域名 14 天内） */
export function certExpiring(n: Node): boolean {
  if (!n.cert || n.cert.not_after === null) return false
  const horizon = (ipIdentifier(n.cert.identifier) ? 2 : 14) * 86400_000
  return new Date(n.cert.not_after).getTime() < mockNow() + horizon
}

/** 照 Go CertAttentionNodes（指向 node/repo 的 CertAttentionBaseCond / CertFailingCond / CertExpiringCond） */
export function certAttention(n: Node): boolean {
  return Boolean(n.serving_status === 'active' && n.cert !== null && (n.cert.error_code !== null || certExpiring(n)))
}

/** node/repo 的 nodeListFilterSQL：后台列表的状态筛选（「离线」= 在役且心跳超过 90 秒） */
export const NODE_STATES = ['all', 'online', 'offline', 'disabled', 'retired', 'cert']

export function matchesState(n: Node, state: string): boolean {
  const stale = heartbeatStale(hbOf(n))
  switch (state) {
    case 'all':
      return n.serving_status !== 'retired'
    case 'online':
      return n.serving_status === 'active' && !stale
    case 'offline':
      return n.serving_status === 'active' && stale
    case 'disabled':
      return n.serving_status === 'draft' || n.serving_status === 'disabled'
    case 'retired':
      return n.serving_status === 'retired'
    case 'cert':
      return certAttention(n)
    default:
      return true
  }
}

/** 服务端搜索：名称、展示名、服务器名、国家、协议、地址、编号里按子串找，不分大小写 */
export function matchesSearch(n: Node, q: string): boolean {
  if (!q) return true
  const srv = serverById(n.server_id)
  const hay = [n.name, n.display_name, srv?.name, n.country_code, n.node_type, n.server_host, String(n.node_no)].filter(Boolean).join(' ').toLowerCase()
  return hay.includes(q.toLowerCase())
}

/** 按名字在任意深度删掉敏感键（node/protocol 的 Redact 与 sensitiveProtocolKey） */
// R107：mask_password（mKCP）也在抹敏名单里
const SENSITIVE = new Set(['password', 'passwd', 'secret', 'token', 'private_key', 'private-key', 'psk', 'obfs_password', 'obfs-password', 'mask_password'])

// R107：跟着开关走的密钥——请求里带了开关键且值没变时才从库里补回（关掉掩码、去掉开关、切出 mKCP 都不补）
const SECRET_SWITCH: Record<string, string> = { mask_password: 'mask' }

/**
 * R106：PATCH 的 protocol_config 是整体替换，但**缺席**的敏感键按原路径从库里补回；显式给了的（含空串与 null）
 * 以请求为准；普通键缺席仍是删除；数组两边长度相同才按下标补。换协议类型时调用方不补。返回补好的新对象
 */
export function restoreSecrets(stored: unknown, incoming: unknown): unknown {
  if (Array.isArray(stored) && Array.isArray(incoming)) return stored.length === incoming.length ? incoming.map((v, i) => restoreSecrets(stored[i], v)) : incoming
  if (!stored || !incoming || typeof stored !== 'object' || typeof incoming !== 'object' || Array.isArray(stored) || Array.isArray(incoming)) return incoming
  const from = stored as Json
  const out: Json = { ...(incoming as Json) }
  for (const [k, v] of Object.entries(from)) {
    if (k in out) out[k] = restoreSecrets(v, out[k])
    else if (SENSITIVE.has(k.toLowerCase())) {
      const sw = SECRET_SWITCH[k]
      if (!sw || (sw in out && out[sw] === from[sw])) out[k] = v
    }
  }
  return out
}

function redact(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(redact)
  if (value && typeof value === 'object') return Object.fromEntries(Object.entries(value).filter(([k]) => !SENSITIVE.has(k.toLowerCase())).map(([k, v]) => [k, redact(v)]))
  return value
}

// 照 Go protocol.Warnings（configWarnings）：VMess 裸 tcp、VLESS 不加密的裸 tcp 能保存但要提示；
// Go 的 GetAdminNode 每次读都带，新建与修改的响应也就带上
function configWarnings(n: Node): string[] {
  const c = n.protocol_config && typeof n.protocol_config === 'object' && !Array.isArray(n.protocol_config) ? (n.protocol_config as Record<string, unknown>) : {}
  if ((String(c.network ?? '') || 'tcp') !== 'tcp') return []
  if (n.node_type === 'vmess') return ['VMess 裸 tcp 特征明显、容易被识别封锁：建议改用 VLESS REALITY，或换 ws / grpc 等传输套 CDN']
  const tls = c.tls === true || c.tls === 1 || c.tls === '1' || c.tls === 2 || c.tls === '2'
  const security = String(c.security ?? '')
  if (n.node_type === 'vless' && !tls && (security === '' || security === 'none')) {
    return ['VLESS 裸 tcp 不加密：UUID 和目标地址都是明文，线路上看得见、也容易被识别封锁。只适合 IEPL 专线、国内段这类可信线路；走公网请改用 REALITY，或换 ws / grpc 等传输套 CDN']
  }
  return []
}

export function adminNode(n: Node, extra?: string[]) {
  const pick = <K extends keyof Node>(...keys: K[]) => Object.fromEntries(keys.map((k) => [k, n[k]]))
  const warnings = [...configWarnings(n), ...(extra ?? [])]
  return {
    ...pick('allow_standalone_sale', 'relay_only', 'id', 'row_version', 'name', 'server_id', 'pool_ids', 'serving_status', 'node_type', 'server_host', 'server_port', 'traffic_rate', 'display_name', 'country_code', 'protocol_schema_version', 'sort_order', 'created_at', 'updated_at'),
    protocol_config: redact(n.protocol_config),
    config_validated_at: n.updated_at,
    ...(warnings?.length ? { warnings } : {}),
    ...xbAdmin(n.xb),
  }
}

function flatten(obj: unknown, prefix = ''): Array<[string, unknown]> {
  if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return [[prefix, obj]]
  return Object.entries(obj).flatMap(([k, v]) => (v && typeof v === 'object' && !Array.isArray(v) && !['headers', 'padding_scheme'].includes(k) ? flatten(v, `${prefix}${k}.`) : [[`${prefix}${k}`, v]]))
}

/** 简化的协议校验：协议必须 stable 或 experimental（Go 的下发名单两种都收，实验只是新建时不列）、字段在 allowed 内、必填齐、枚举值合法；vless/trojan REALITY 需要五项；vless 裸 tcp / trojan 缺 tls 校验 */
export function validateProtocol(nodeType: string, config: unknown): Record<string, string> {
  const s = SCHEMAS.find((x) => x.node_type === nodeType)
  if (!s || (s.status !== 'stable' && s.status !== 'experimental')) return { node_type: `不支持的协议：${nodeType}` }
  if (!config || typeof config !== 'object' || Array.isArray(config)) return { protocol_config: '必须是 JSON 对象' }
  const fields: Record<string, string> = {}
  const flat = new Map(flatten(config))
  for (const [path, value] of flat) {
    if (!(s.allowed_properties ?? []).includes(path)) fields[`protocol_config.${path}`] = '不支持的字段'
    const options = s.enums?.[path] ?? (path === 'cipher' ? s.methods : undefined)
    if (options && !options.includes(String(value))) fields[`protocol_config.${path}`] = `只能是 ${options.join(' / ')}`
  }
  // 与真后端一致：cert_mode 缺省按 file，不必填；acme 时不要 cert_path / key_path（required 只是表单在显示时的必填标记）
  const acme = flat.get('cert_mode') === 'acme'
  // AnyTLS 选了 REALITY 就不要证书（security=reality），cert_* 不再必填
  const anyTLSReality = nodeType === 'anytls' && flat.get('security') === 'reality'
  for (const path of s.required ?? []) {
    if (path === 'cert_mode' || ((acme || anyTLSReality) && (path === 'cert_path' || path === 'key_path'))) continue
    if (!flat.has(path)) fields[`protocol_config.${path}`] = '必填'
  }
  const tlsVal = flat.get('tls')
  const netVal = flat.get('network')
  if ((nodeType === 'vless' || nodeType === 'vmess') && netVal === 'h2' && !(String(tlsVal) === '1' || (nodeType === 'vless' && String(tlsVal) === '2'))) {
    fields['protocol_config.network'] = 'h2 传输必须启用 TLS（VLESS 也可用 REALITY）：主流客户端的 h2 出站都要求加密'
  }
  if (((nodeType === 'vless' || nodeType === 'trojan') && String(tlsVal) === '2') || anyTLSReality) {
    // 照 Go Validate：内核键（server_names、short_ids…）报的错会映射回表单路径 protocol_config.reality_settings.<键>
    const realityFields: Record<string, string> = {
      dest: '必填：借用握手的真实站点，如 www.apple.com:443（需支持 TLS 1.3 + X25519）',
      server_name: '必填：至少一个，且要和 dest 的证书对得上',
      private_key: '私钥必填',
      public_key: '公钥必填（客户端要用它，不能省）',
      short_id: '必填：至少一个 short id（不超过 16 位的十六进制，可用「生成」按钮）',
    }
    for (const [key, msg] of Object.entries(realityFields)) {
      if (!flat.get(`reality_settings.${key}`)) fields[`protocol_config.reality_settings.${key}`] = msg
    }
  }
  // 照 Go takeBandwidthLimit：节点总带宽 1–100000 的整数，null 算没填
  const bandwidth = flat.get('bandwidth_limit_mbps')
  if (bandwidth !== undefined && bandwidth !== null && !(typeof bandwidth === 'number' && Number.isInteger(bandwidth) && bandwidth >= 1 && bandwidth <= 100000)) {
    fields['protocol_config.bandwidth_limit_mbps'] = '必须是 1 到 100000 之间的整数（Mbps）；不限请留空'
  }
  if (nodeType === 'trojan' && (tlsVal === undefined || tlsVal === 0 || tlsVal === '0')) {
    fields['protocol_config.tls'] = 'Trojan 普通传输必须启用 tls'
  }
  return fields
}

export const EDGES: Readonly<Record<string, readonly string[]>> = {
  draft: ['active', 'retired'],
  active: ['disabled', 'retired'],
  disabled: ['active', 'retired'],
  retired: [],
}

export function basicErrors(body: Json, creating: boolean): Record<string, string> {
  const f: Record<string, string> = {}
  const name = body.name === undefined && !creating ? null : text(body.name).trim()
  if (name !== null && (!name || [...name].length > 120)) f.name = '名称必填，不超过 120 字'
  // 新建时服务器可以不传（= 暂不绑定）；给了才要求存在
  const serverId = text(body.server_id)
  const serverExists = !serverId || servers.some((s) => s.id === serverId)
  if (creating && !serverExists) f.server_id = '服务器不存在'
  if (Array.isArray(body.pool_ids) && body.pool_ids.some((id) => !pools.some((p) => p.id === id))) f.pool_ids = '包含不存在或已停用的权限组'
  // 地址任何时候都可以空，给了才校验格式
  const host = text(body.server_host)
  if ((creating || body.server_host !== undefined) && host !== '' && !/^[A-Za-z0-9.-]+$/.test(host)) f.server_host = '必须是 IP 或 ASCII 主机名'
  const portOk = int(body.server_port) !== null && int(body.server_port)! >= 1 && int(body.server_port)! <= 65535
  if (creating) {
    // 新建：端口给了就要合法；绑了服务器时端口必填，不绑时可以空
    if (body.server_port !== undefined && body.server_port !== null && body.server_port !== '') {
      if (!portOk) f.server_port = '端口 1–65535'
    } else if (serverId && serverExists) f.server_port = '绑定了服务器就要填端口（1 到 65535）'
  } else if (body.server_port !== undefined && !portOk) {
    // 编辑：给了就必须 1–65535，不能清空
    f.server_port = '端口 1–65535'
  }
  if (body.traffic_rate !== undefined && !(Number(body.traffic_rate) > 0)) f.traffic_rate = '必须大于 0'
  if (body.country_code != null && body.country_code !== '' && !/^[A-Za-z]{2}$/.test(text(body.country_code))) f.country_code = '必须是两位字母国家代码'
  return f
}

export const findNode = (id: string | undefined) => store.find((n) => n.id === id && !n.deleted)

/** 只给 tests/mock-admin-nodes.test.ts 核对 R106 / R107 的补回：接口永远抹掉敏感键，测试只能从库里看 */
/** 没删除的节点 id（实时事件模拟取真实行用，见 events.ts） */
export const liveNodeIds = () => store.filter((n) => !n.deleted).map((n) => n.id)

export const seedNodeId = (name: string) => store.find((n) => n.name === name)!.id // 别的模块的种子按名字引用节点（id 每次起服务随机）

export const storedProtocolConfig = (id: string) => structuredClone(findNode(id)?.protocol_config ?? null)

export const touch = (n: Node) => {
  n.row_version += 1
  n.updated_at = mockDate().toISOString()
}

export const conflict = (n: Node) => err(409, 'conflict', '节点已被其他人修改，请刷新后重试', { row_version: `current=${n.row_version}` })

export function validateListTag(raw: string): { ok: true; tag: string } | { ok: false; fields: Record<string, string> } {
  const tag = raw.trim()
  if (!tag) return { ok: true, tag: '' }
  for (const ch of tag) {
    const c = ch.codePointAt(0)!
    if (c <= 0x1f || c === 0x7f) return { ok: false, fields: { tag: '标签最多 16 个字、不能含控制字符' } }
  }
  if ([...tag].length > 16) return { ok: false, fields: { tag: '标签最多 16 个字、不能含控制字符' } }
  return { ok: true, tag }
}

/** 批量/PATCH 共用的可改字段校验（pool_ids、traffic_rate、XB 字段） */
export function patchErrors(n: Node, set: Json): Record<string, string> | null {
  const f: Record<string, string> = {}
  if (Array.isArray(set.pool_ids)) {
    if (set.pool_ids.some((id) => !pools.some((p) => p.id === id))) f.pool_ids = '包含不存在或已停用的权限组'
    else if (set.pool_ids.length === 0 && n.serving_status === 'active') f.pool_ids = '在役节点必须属于至少一个权限组；不选则不服务任何用户，先停用节点再移出'
  }
  if ('traffic_rate' in set && !(Number(set.traffic_rate) > 0)) f.traffic_rate = '必须大于 0'
  const xbBody: Json = {}
  for (const k of XB_BODY_KEYS) if (k in set) xbBody[k] = set[k]
  Object.assign(f, xbErrors(xbBody))
  return Object.keys(f).length ? f : null
}

export function patchApply(n: Node, set: Json): void {
  if (Array.isArray(set.pool_ids)) n.pool_ids = [...new Set(set.pool_ids.map((id) => text(id)))].sort()
  if ('traffic_rate' in set) n.traffic_rate = Number(set.traffic_rate)
  applyXB(n.xb, set)
}

/** 与 POST /v1/nodes/status:batch 相同的状态边校验；null = 通过（此时不改状态） */
export function batchStatusCheck(rows: Node[], to: string): MockResult | null {
  if (!(to in EDGES)) return invalid({ serving_status: '不支持的服务状态' })
  for (const n of rows) {
    if (!EDGES[n.serving_status]!.includes(to)) return err(409, 'conflict', '不允许的节点服务状态转换', { serving_status: `${n.serving_status} -> ${to}` })
    if (to === 'active') {
      if (!n.server_id) return err(409, 'conflict', UNBOUND_ACTIVATE, { server_id: UNBOUND_ACTIVATE, id: n.id })
      const srv = serverById(n.server_id)
      if (!protocolReady(n) || !srv || srv.status !== 'ready') {
        return err(409, 'conflict', '节点协议未配好或所在服务器未就绪，不能启用；新服务器上的节点请用「上线」', { id: n.id })
      }
      if (!serverEnrolled(srv)) {
        return err(409, 'conflict', SERVER_NOT_ENROLLED, { server_id: SERVER_NOT_ENROLLED, id: n.id })
      }
    }
  }
  return null
}

export function batchApplyStatus(rows: Node[], to: string): void {
  for (const n of rows) {
    n.serving_status = to
    touch(n)
  }
}
