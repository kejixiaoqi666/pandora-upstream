import { createHash, randomBytes, randomUUID } from 'node:crypto'
import type { Json, MockResult, MockRoute } from '../types.ts'
import { GROUPS, setPoolSource } from './users.ts'
import { mockNow, mockDate } from '../clock.ts'
import {
  CAPABILITY_CODES,
  SERVER_EDGES,
  SERVER_FIELDS,
  UPGRADE_TARGET,
  capabilitiesOut,
  findServer,
  groupHealthOut,
  heartbeatStale,
  instanceNodesOut,
  isRegion,
  mockRegionFrom,
  revokeServerIdentity,
  server,
  serverById,
  serverConflict,
  serverFieldErrors,
  serverOut,
  servers,
  touchServer,
  upgradeOf,
} from './nodes-infra-servers.ts'
import type { MockToken } from './nodes-infra-servers.ts'
import {
  MAX_AUDIT_NAME,
  MOCK_CA_SHA256,
  UUID,
  badAudit,
  emptyBody,
  err,
  invalid,
  isBuiltin,
  notFound,
  reply,
  storedRoute,
  text,
  tooLong,
  unknownField,
} from './nodes-infra-shared.ts'
import type { InfraNode } from './nodes-infra-shared.ts'

// ---------------------------------------------------------------------------
// 权限组：plans 是绑定的套餐版本（假数据写死），pendingTokens 模拟只有后端知道的删除阻碍
// ---------------------------------------------------------------------------
interface MockPool {
  id: string
  code: string
  name: string
  region: string | null
  status: string
  plans: string[]
  pendingTokens: number
  /** R104「仅限用户组」名单（用户组 id，排好序）；空 = 不限定 */
  groups: string[]
}

const pool = (code: string, name: string, region: string | null, plans: string[], pendingTokens = 0, groups: string[] = []): MockPool => ({ id: randomUUID(), code, name, region, status: 'active', plans, pendingTokens, groups })

// 种子：企业专线只给「企业客户」，灰度池只给「VIP」（用户组 id 取 users.ts 的 GROUPS）
export const pools: MockPool[] = [
  pool('asia', '亚太精选', 'APAC', ['专业版', '团队版']),
  pool('global', '全部线路', null, ['标准版', '专业版', '家庭版']),
  pool('beta', '灰度池', null, [], 0, [GROUPS[0]!.id]),
  pool('enterprise', '企业专线', 'CN', [], 1, [GROUPS[1]!.id]),
  // 首次搭建：新建的池还没绑套餐，上线大阪 02 会带「所在权限组没有绑定任何套餐」（R113）
  pool('kansai', '关西新线路', 'JP', []),
]

// ---------------------------------------------------------------------------
// R104 名单：带了 allowed_user_group_ids 才改名单（字段级，改名改状态不带）；
// 校验格式、重复、上限 100、存在性（跨租户同样按不存在回）；同一份名单重复提交不算变化
// ---------------------------------------------------------------------------
const groupRef = (id: string) => ({ id, name: GROUPS.find((g) => g.id === id)?.name ?? id })

setPoolSource((groupId) => pools.filter((p) => p.groups.includes(groupId)).map((p) => ({ id: p.id, name: p.name })))

/** 返回规范化名单（排序去重后），或 422；不存在的组与格式问题同一个字段键 */
function poolGroupIds(raw: unknown): string[] | MockResult {
  const bad = (msg: string) => invalid({ allowed_user_group_ids: msg })
  if (!Array.isArray(raw)) return bad('必须是无重复的用户组 UUID 列表')
  if (raw.length > 100) return bad('一个权限组最多限定 100 个用户组')
  if (raw.some((x) => typeof x !== 'string' || !UUID.test(x))) return bad('必须是无重复的用户组 UUID 列表')
  const ids = (raw as string[]).map((x) => x.toLowerCase()).sort()
  if (new Set(ids).size !== ids.length) return bad('必须是无重复的用户组 UUID 列表')
  if (ids.some((id) => !GROUPS.some((g) => g.id === id))) return bad('包含不存在的用户组')
  return ids
}

function slugify(name: string): string {
  const s = name
    .toLowerCase()
    .replace(/[ _-]/g, '-')
    .replace(/[^a-z0-9-]/g, '')
    .replace(/^-+|-+$/g, '')
  return s || `pool-${randomBytes(4).toString('hex')}`
}

// ---------------------------------------------------------------------------
// 全局路由与共用的路由校验
// ---------------------------------------------------------------------------
export const globalRouting: { outbounds: Array<{ tag: string; type: string; settings: unknown }>; routes: Json[] } = {
  outbounds: [
    { tag: 'US-LAX-01', type: 'socks', settings: { server: 'us1.example.test', server_port: 1080, username: 'demo', password: 'demo-pass' } },
    { tag: 'IP-B', type: 'direct', settings: { send_through: '203.0.113.20' } },
    { tag: 'best', type: 'group', settings: { members: ['US-LAX-01', 'direct'], strategy: 'fallback' } },
    { tag: 'HK-RELAY', type: 'shadowsocks', settings: { server: 'hk-relay.example.test', server_port: 8388 } },
  ],
  routes: [
    { priority: 10, matcher: { domain_suffix: ['doubleclick.net', 'googlesyndication.com'] }, outbound_tag: 'block', enabled: true, note: '广告', audit: '' },
    { priority: 20, matcher: { geosite: ['cn'] }, outbound_tag: 'direct', enabled: true, note: '国内直连', audit: '' },
    { priority: 25, matcher: { geoip: ['cn', 'private'] }, outbound_tag: 'direct', enabled: true, note: '国内与内网 IP', audit: '' },
    { priority: 30, matcher: { ip_cidr: ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16'] }, outbound_tag: 'direct', enabled: true, note: '私有地址', audit: '' },
    { priority: 40, matcher: { domain_suffix: ['netflix.com', 'nflxvideo.net'] }, outbound_tag: 'US-LAX-01', enabled: true, note: '流媒体', audit: '' },
    { priority: 45, matcher: { app_protocol: ['bittorrent'] }, outbound_tag: 'block', enabled: true, note: '禁止 BT', audit: '' },
    { priority: 50, matcher: { port: [25, 465, 587] }, outbound_tag: 'block', enabled: true, note: '禁止发信', audit: 'SMTP 外发' },
    { priority: 60, matcher: {}, outbound_tag: 'HK-RELAY', enabled: true, note: '兜底', audit: '' },
  ],
}

// 与 Go routingOutboundTypes 同口径：只放节点端真能拨出去的类型
const OUTBOUND_TYPES = ['direct', 'block', 'socks', 'http', 'shadowsocks', 'group']

const MATCHER_KEYS = ['domain', 'domains', 'domain_suffix', 'domain_suffixes', 'ip', 'ip_cidr', 'ip_cidrs', 'port', 'ports', 'network', 'networks', 'source', 'source_ip_cidr', 'source_cidrs', 'source_port', 'source_ports', 'geoip', 'geosite', 'app_protocol']

/**
 * validateRoutingPayload + 出站存在性：先校验出站（tag / type、重名、内置名），再校验每条规则的匹配器
 * 与兜底位置，最后看规则指向的出站是否存在（extraTags 为可额外引用的 tag，单节点传全局出站）。
 * 返回 422 或 null
 */
export function validateRouting(outbounds: ReadonlyArray<{ tag?: unknown; type?: unknown }>, routes: readonly Json[], extraTags: readonly string[] = []): MockResult | null {
  const tags = new Set(['direct', 'block'])
  for (const o of outbounds) {
    const tag = text(o.tag).trim()
    const type = text(o.type).trim().toLowerCase()
    if (!tag || !type) return invalid({ outbounds: '每条出站都要有 tag 和 type' })
    if (tags.has(tag.toLowerCase())) return invalid({ outbounds: `出站 tag 重复或占用内置名称：${tag}` })
    if (!OUTBOUND_TYPES.includes(type) || [...tag].length > 64) return invalid({ outbounds: `出站 ${tag} 的类型或标签长度不合法` })
    tags.add(tag.toLowerCase())
  }
  const lastEnabled = routes.map((r, i) => (r.enabled ? i : -1)).filter((i) => i >= 0).at(-1)
  for (const [i, r] of routes.entries()) {
    const m = (r.matcher ?? {}) as Json
    if (typeof m !== 'object' || Array.isArray(m) || Object.keys(m).some((k) => !MATCHER_KEYS.includes(k))) return invalid({ routes: `第 ${i + 1} 条规则无法跨内核下发：不支持的匹配类型` })
    if (Object.keys(m).length === 0 && r.enabled && i !== lastEnabled) return invalid({ routes: `第 ${i + 1} 条空匹配兜底规则必须放在最后` })
    if (badAudit(r.audit)) return invalid({ routes: `第 ${i + 1} 条规则的审计名最多 ${MAX_AUDIT_NAME} 个字符，不能含控制字符` })
  }
  // 引用按 tag 原样精确比较（与 Go 的 checkRouteRefs、下发和 pdnd 查表一致），内置 direct / block 不分大小写
  const exact = new Set([...outbounds.map((o) => text(o.tag).trim()), ...extraTags])
  for (const [i, r] of routes.entries()) if (!isBuiltin(r.outbound_tag) && !exact.has(text(r.outbound_tag))) return invalid({ routes: `第 ${i + 1} 条规则指向不存在的出站 "${text(r.outbound_tag)}"` })
  return null
}

/**
 * 全租户悬空引用（组与节点规则指向看不见的出站）。route-groups.ts 经 setDanglingSource 登记带组的口径；
 * 没登记时只看节点私有规则对全局与私有出站，与 00096 之前一致。不 import route-groups.ts，避免循环依赖
 */
let danglingOf: (nodes: readonly InfraNode[]) => Set<string> = (nodes) => {
  const out = new Set<string>()
  const global = new Set(globalRouting.outbounds.map((o) => o.tag))
  for (const n of nodes) {
    if (n.deleted) continue
    for (const r of n.routing.routes) {
      const tag = text(r.outbound_tag)
      if (!isBuiltin(tag) && !global.has(tag) && !n.routing.outbounds.some((o) => o.tag === tag)) out.add(`节点 ${n.display_name ?? n.name} → ${tag}`)
    }
  }
  return out
}

export const setDanglingSource = (fn: () => Set<string>) => {
  danglingOf = () => fn()
}

/** 规范 JSON 的 sha256（存储顺序，空集也有值） */
const revisionOf = () => createHash('sha256').update(JSON.stringify({ outbounds: globalRouting.outbounds, routes: globalRouting.routes })).digest('hex')

// ---------------------------------------------------------------------------
// 路由表
// ---------------------------------------------------------------------------
// 节点存储由 nodes.ts 经 infraRoutes 交进来；按池统计的在线节点数给套餐假后端用，
// 与 GET v1/node-pools 的 active_nodes 同一口径（生命周期 active 且已定协议）
let nodeStore: readonly InfraNode[] = []

export const activeNodesInPool = (poolId: string): number => nodeStore.filter((n) => n.pool_ids.includes(poolId) && n.serving_status === 'active' && n.node_type).length

export function infraRoutes(nodes: InfraNode[]): Record<string, MockRoute> {
  nodeStore = nodes
  const live = () => nodes.filter((n) => !n.deleted)
  return {
    // ---- 全局路由（静态段 routing 先于 /nodes/:id 系列）----
    'GET /v1/nodes/routing': (ctx) => {
      const online = live().filter((n) => n.serving_status === 'active' && !heartbeatStale(serverById(n.server_id)?.last_heartbeat_at ?? null)).length
      ctx.send(200, { revision: revisionOf(), outbounds: globalRouting.outbounds, routes: globalRouting.routes, online_nodes: online })
    },
    'PUT /v1/nodes/routing': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('node_routing_global_publish', () => {
        const extra = unknownField(body, ['expected_revision', 'outbounds', 'routes'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const outbounds = (Array.isArray(body.outbounds) ? body.outbounds : []) as Array<{ tag: string; type: string; settings?: unknown }>
        const routes = (Array.isArray(body.routes) ? body.routes : []) as Json[]
        const bad = validateRouting(outbounds, routes)
        if (bad) return bad
        const current = revisionOf()
        if (body.expected_revision !== current) return err(409, 'conflict', '全局路由已被其他管理员修改，请刷新后重试', { expected_revision: `current=${current}` })
        // 写之前与之后各取一次悬空引用，只拒这次新造成的（routing_refs.go），组规则与节点规则都算
        const before = danglingOf(nodes)
        const prev = { outbounds: globalRouting.outbounds, routes: globalRouting.routes }
        globalRouting.outbounds = outbounds.map((o) => ({ tag: o.tag.trim(), type: o.type.trim().toLowerCase(), settings: o.settings ?? {} }))
        globalRouting.routes = routes.map(storedRoute)
        const fresh = [...danglingOf(nodes)].filter((d) => !before.has(d)).sort()
        if (fresh.length) {
          Object.assign(globalRouting, prev)
          return err(409, 'conflict', `要删除的全局出站仍被规则引用：${fresh.join('、')}`)
        }
        const affected = live().filter((n) => n.serving_status !== 'retired').length
        return { status: 200, body: { ok: true, revision: revisionOf(), affected_nodes: affected } }
      })
    },

    // ---- 服务器 ----
    'GET /v1/servers': (ctx) => {
      const status = (ctx.query.get('status') ?? '').trim()
      const q = (ctx.query.get('q') ?? '').trim().toLowerCase()
      if (status && !(status in SERVER_EDGES)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { status: '不支持的服务器状态' })
      if ([...q].length > 120) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { q: '搜索词不能超过 120 个字符' })
      const rows = servers
        .filter((s) => (!status || s.status === status) && (!q || s.name.toLowerCase().includes(q) || (s.hostname ?? '').toLowerCase().includes(q)))
        .sort((a, b) => b.created_at.localeCompare(a.created_at))
        .map((s) => serverOut(s, nodes))
      ctx.send(200, { servers: rows, total: rows.length })
    },
    'POST /v1/servers': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, SERVER_FIELDS)
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      if (body.capacity_nodes === undefined || body.capacity_nodes === 0) body.capacity_nodes = 32
      const fields = serverFieldErrors(body, true)
      if (Object.keys(fields).length) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      const name = text(body.name).trim()
      if (servers.some((s) => s.name === name)) return ctx.fail(409, 'conflict', '服务器名称已存在')
      const region = mockRegionFrom(body, { region_code: null, city: '' })
      if (!isRegion(region)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', region)
      const opt = (k: string) => text(body[k]).trim() || null
      const s = server(name, ['', ''], '', {
        status: 'draft',
        ...region,
        hostname: opt('hostname'),
        ddns_host: opt('ddns_host')?.toLowerCase() ?? null,
        public_ipv4: opt('public_ipv4'),
        public_ipv6: opt('public_ipv6'),
        private_ipv4: opt('private_ipv4'),
        architecture: opt('architecture'),
        os_name: opt('os_name'),
        notes: opt('notes'),
        capacity_nodes: body.capacity_nodes as number,
        agent_version: null,
        last_heartbeat_at: null,
        cpu_cores: null,
        memory_mb: null,
        disk_gb: null,
        row_version: 1,
        binary_sha256: null,
        upgradeV1: false,
        buildSerial: 0,
        identity: null,
        tokens: [],
      })
      s.created_at = s.updated_at = mockDate().toISOString()
      servers.push(s)
      ctx.send(201, serverOut(s, nodes))
    },
    // 按服务器换代理身份：校验顺序与文案照 Go（服务器 1–20 台、宽限 0–72 小时、有一台不存在就 404）；人数是假的，按在役节点数给
    'POST /v1/servers/rotate-proxy-identities': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['server_ids', 'dry_run', 'grace_hours'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const raw = body.server_ids ?? []
      const dryRun = body.dry_run ?? false
      const grace = body.grace_hours ?? 0
      if (!Array.isArray(raw) || !raw.every((id) => typeof id === 'string') || typeof dryRun !== 'boolean' || !Number.isInteger(grace)) {
        return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      }
      if (!(raw as string[]).every((id) => UUID.test(id))) return reply(ctx, invalid({ server_ids: '服务器 ID 格式不正确' }))
      const ids = [...new Set(raw as string[])]
      if (ids.length < 1 || ids.length > 20) return reply(ctx, invalid({ server_ids: '一次选 1–20 台服务器' }))
      if ((grace as number) < 0 || (grace as number) > 72) return reply(ctx, invalid({ grace_hours: '宽限期是 0–72 小时' }))
      if (!ids.every((id) => findServer(id))) return ctx.fail(404, 'not_found', '有服务器不存在或已删除')
      const serving = live().filter((n) => n.server_id !== null && ids.includes(n.server_id) && n.serving_status === 'active').length
      const subscriptions = serving * 6
      ctx.send(200, {
        dry_run: dryRun,
        grace_hours: grace,
        nodes: serving,
        subscriptions,
        users: serving * 5,
        on_roster: serving * 4,
        rotated: dryRun ? 0 : subscriptions,
      })
    },
    'POST /v1/servers/upgrade': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('server_upgrade', async () => {
        const extra = unknownField(body, ['server_ids', 'instance_ids'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        // Go 侧 server_ids 缺省为空切片（走 1..50 校验）；类型不符在解码时就是 400
        const raw = body.server_ids ?? []
        if (!Array.isArray(raw) || !raw.every((id) => typeof id === 'string')) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const ids = raw as string[]
        if (!ids.every((id) => UUID.test(id))) return invalid({ server_ids: '服务器 ID 格式不正确' })
        const seen = new Set<string>()
        const unique: string[] = []
        for (const id of ids) {
          if (!seen.has(id)) {
            seen.add(id)
            unique.push(id)
          }
        }
        if (unique.length < 1 || unique.length > 50) return invalid({ server_ids: '一次选 1 到 50 台服务器' })
        const rawInst = body.instance_ids ?? []
        if (!Array.isArray(rawInst) || !rawInst.every((id) => typeof id === 'string')) return err(400, 'bad_request', '请求体不是合法的 JSON')
        if (Array.isArray(body.instance_ids) && body.instance_ids.length === 0) return invalid({ instance_ids: '至少选一台机器，或不带这个字段升整台服务器' })
        if (!(rawInst as string[]).every((id) => UUID.test(id))) return invalid({ instance_ids: '机器 ID 格式不正确' })
        const only = new Set(rawInst as string[])
        if (only.size > 50) return invalid({ instance_ids: '一次最多选 50 台机器' })
        const results: Array<{ server_id: string; ok: boolean; reason: string | null }> = []
        for (const id of unique) {
          const s = findServer(id)
          if (!s) {
            results.push({ server_id: id, ok: false, reason: 'not_found' })
            continue
          }
          const heartbeat_online = s.status === 'ready' && !!s.last_heartbeat_at && mockNow() - new Date(s.last_heartbeat_at).getTime() < 90_000
          // 假后端只给主机器建升级状态：选了机器而没选主机器时，照 Go 只看选中的那几台；加进来的机器当没连着能升的会话
          const block = only.size > 0 && !only.has(s.id) ? 'not_connected' : upgradeOf(s, heartbeat_online).reason
          if (block) {
            results.push({ server_id: id, ok: false, reason: block })
            continue
          }
          const now = mockDate().toISOString()
          s.last_upgrade = { status: 'sent', target_version: UPGRADE_TARGET.version, reason_code: null, updated_at: now }
          results.push({ server_id: id, ok: true, reason: null })
          setTimeout(() => {
            if (s.last_upgrade?.status === 'sent') {
              s.last_upgrade = { ...s.last_upgrade, status: 'staged', updated_at: mockDate().toISOString() }
            }
          }, 3000).unref()
          setTimeout(() => {
            const lu = s.last_upgrade
            if (lu && (lu.status === 'staged' || lu.status === 'sent')) {
              s.last_upgrade = { ...lu, status: 'succeeded', updated_at: mockDate().toISOString() }
              s.binary_sha256 = UPGRADE_TARGET.sha256
              s.agent_version = UPGRADE_TARGET.version
              s.buildSerial = UPGRADE_TARGET.serial
            }
          }, 8000).unref()
        }
        return { status: 200, body: { target_version: UPGRADE_TARGET.version, results } }
      })
    },
    'GET /v1/servers/:id': (ctx) => {
      const s = findServer(ctx.params.id)
      if (!s) return reply(ctx, notFound())
      ctx.send(200, serverOut(s, nodes))
    },
    'PATCH /v1/servers/:id': async (ctx) => {
      const s = findServer(ctx.params.id)
      if (!s) return reply(ctx, notFound())
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['row_version', ...SERVER_FIELDS])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      if (!(Number.isInteger(body.row_version) && (body.row_version as number) > 0)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { row_version: '必须提供正整数版本号' })
      const fields = serverFieldErrors(body, false)
      if (Object.keys(fields).length) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      if (body.row_version !== s.row_version) return reply(ctx, serverConflict(s))
      const used = nodes.filter((n) => n.server_id === s.id && n.serving_status !== 'retired').length
      if (body.capacity_nodes !== undefined && (body.capacity_nodes as number) < used) return ctx.fail(409, 'conflict', '服务器容量不能低于当前节点占用', { capacity_nodes: `minimum=${used}` })
      const name = text(body.name).trim()
      if (name && servers.some((x) => x !== s && x.name === name)) return ctx.fail(409, 'conflict', '服务器名称已存在')
      const region = mockRegionFrom(body, s)
      if (!isRegion(region)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', region)
      if (name) s.name = name
      Object.assign(s, region)
      for (const k of ['hostname', 'ddns_host', 'public_ipv4', 'public_ipv6', 'private_ipv4', 'architecture', 'os_name', 'notes'] as const) if (typeof body[k] === 'string') s[k] = text(body[k]).trim() || null
      if (body.capacity_nodes !== undefined) s.capacity_nodes = body.capacity_nodes as number
      touchServer(s)
      ctx.send(200, serverOut(s, nodes))
    },
    'POST /v1/servers/:id/status': async (ctx) => {
      const s = findServer(ctx.params.id)
      if (!s) return reply(ctx, notFound())
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['status', 'reason', 'row_version'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      if (tooLong(text(body.reason), 500)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '内容过长，最多允许 500 个字符' })
      const to = text(body.status)
      const f: Record<string, string> = {}
      if (!(Number.isInteger(body.row_version) && (body.row_version as number) > 0)) f.row_version = '必须提供正整数版本号'
      if (!(to in SERVER_EDGES)) f.status = '不支持的服务器状态'
      if (Object.keys(f).length) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', f)
      if (body.row_version !== s.row_version) return reply(ctx, serverConflict(s))
      if (!SERVER_EDGES[s.status]!.includes(to)) return ctx.fail(409, 'conflict', '不允许的服务器状态转换', { status: `${s.status} -> ${to}` })
      if (to === 'ready' && !nodes.some((n) => n.server_id === s.id && n.serving_status === 'active' && !n.deleted)) {
        return ctx.fail(409, 'conflict', '服务器还没有在役节点，不能投入服务：先新建节点或把节点绑到这台，再在节点上用「上线」（上线时这台会自动投入服务）', { nodes: 'requires_valid_active_node' })
      }
      s.status = to
      s.status_reason = text(body.reason).trim() || null
      if (to === 'retired') revokeServerIdentity(s, '服务器已退役')
      touchServer(s)
      ctx.send(200, serverOut(s, nodes))
    },
    'POST /v1/servers/:id/cutover': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('server_cutover', () => {
        const extra = unknownField(body, ['row_version', 'target_instance_id', 'reason', 'nodes', 'revoke_instance_ids'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const s = findServer(ctx.params.id)
        if (!s) return notFound()
        const fields: Record<string, string> = {}
        if (!(Number.isInteger(body.row_version) && (body.row_version as number) > 0)) fields.row_version = '必须提供正整数版本号'
        const targetID = text(body.target_instance_id)
        if (!UUID.test(targetID)) fields.target_instance_id = '必须选择目标机器'
        if (tooLong(text(body.reason), 500)) fields.reason = '内容过长，最多允许 500 个字符'
        const items = Array.isArray(body.nodes) ? body.nodes : []
        if (items.length === 0) fields.nodes = '至少选择一个节点'
        for (const [index, raw] of items.entries()) {
          if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
            fields[`nodes.${index}`] = '节点不合法'
            continue
          }
          const item = raw as Json
          const itemExtra = unknownField(item, ['id', 'row_version', 'from_host', 'to_host'])
          if (itemExtra) return err(400, 'bad_request', `请求体包含未知字段 "${itemExtra}"`)
          if (!UUID.test(text(item.id))) fields[`nodes.${index}.id`] = '节点 id 不合法'
          else if (!(Number.isInteger(item.row_version) && (item.row_version as number) > 0)) fields[`nodes.${index}.row_version`] = '必须提供正整数版本号'
          else if (!text(item.from_host).trim()) fields[`nodes.${index}.from_host`] = '必须提供当前地址'
          else if (!text(item.to_host).trim()) fields[`nodes.${index}.to_host`] = '必须是有效的 IP 或 ASCII 主机名'
          else if (text(item.from_host).trim() === text(item.to_host).trim()) fields[`nodes.${index}.to_host`] = '新地址不能与当前地址相同'
        }
        // 照 Go validateServerCutover：要吊销的机器不能含目标、不能重复
        const revokeIds = Array.isArray(body.revoke_instance_ids) ? body.revoke_instance_ids.map(text) : []
        for (const [index, id] of revokeIds.entries()) {
          if (!UUID.test(id)) fields.revoke_instance_ids = '机器 id 不合法'
          else if (id === targetID) fields.revoke_instance_ids = '不能吊销目标机器'
          else if (revokeIds.indexOf(id) !== index) fields.revoke_instance_ids = '同一台机器不能重复提交'
        }
        if (Object.keys(fields).length) return invalid(fields)
        if (body.row_version !== s.row_version) return serverConflict(s)
        const targetMain = targetID === s.id && s.identity?.status === 'active' && !heartbeatStale(s.last_heartbeat_at)
        const targetExtra = (s.instances ?? []).find((i) => i.id === targetID)
        if (!targetMain && (!targetExtra || targetExtra.revoked || heartbeatStale(targetExtra.last_heartbeat_at))) {
          return err(409, 'conflict', '目标机器尚未准备好，不能切换', { target_instance_id: '目标机器已离线或没有有效身份' })
        }
        const picked: Array<{ node: InfraNode; to: string }> = []
        for (const raw of items) {
          const item = raw as Json
          const n = nodes.find((x) => !x.deleted && x.id === item.id)
          if (!n) return notFound()
          if (n.server_id !== s.id) return err(409, 'conflict', '节点不属于这台服务器', { nodes: n.id })
          if (n.serving_status === 'retired') return err(409, 'conflict', '已退役节点不能换机', { nodes: n.id })
          if (n.row_version !== item.row_version) return err(409, 'conflict', '节点已被其他人修改，请刷新后重试', { row_version: `current=${n.row_version}` })
          if ((n.server_host ?? '') !== text(item.from_host).trim()) return err(409, 'conflict', '节点当前地址已变化，请刷新后重试', { nodes: n.id, server_host: n.server_host ?? '' })
          picked.push({ node: n, to: text(item.to_host).trim() })
        }
        // 照 Go：任一台吊销不了整笔不做（先查完再写）
        for (const id of revokeIds) {
          const main = id === s.id
          const extraInstance = (s.instances ?? []).find((i) => i.id === id)
          if (!main && !extraInstance) return err(409, 'conflict', '要吊销的机器不属于这台服务器', { revoke_instance_ids: id })
          if (main ? s.identity?.status !== 'active' : extraInstance!.revoked) {
            return err(409, 'conflict', '要吊销的机器已经没有有效的接入身份，请刷新后重试', { revoke_instance_ids: id })
          }
        }
        for (const p of picked) {
          p.node.server_host = p.to
          p.node.row_version += 1
          p.node.updated_at = mockDate().toISOString()
        }
        for (const id of revokeIds) {
          if (id === s.id) revokeServerIdentity(s, '后台吊销单台机器')
          else (s.instances ?? []).find((i) => i.id === id)!.revoked = true
        }
        if (revokeIds.length) touchServer(s)
        return { status: 200, body: { ok: true, server_id: s.id, target_instance_id: targetID, updated: picked.length, revoked_instance_ids: revokeIds } }
      })
    },
    'DELETE /v1/servers/:id': async (ctx) => {
      const s = findServer(ctx.params.id)
      if (!s) return reply(ctx, notFound())
      const body = await ctx.body()
      if (!body || emptyBody(ctx)) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['row_version'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      if (!(Number.isInteger(body.row_version) && (body.row_version as number) > 0)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { row_version: '必须提供正整数版本号' })
      if (body.row_version !== s.row_version) return reply(ctx, serverConflict(s))
      // 照 Go 一键删除：在役节点退役（从订阅消失），草稿与已停用的解绑留作配置
      for (const x of nodes.filter((n) => n.server_id === s.id)) {
        if (x.serving_status === 'active') x.serving_status = 'retired'
        else if (x.serving_status !== 'retired') x.server_id = null
        x.row_version += 1
        x.updated_at = mockDate().toISOString()
      }
      revokeServerIdentity(s, '服务器已删除')
      servers.splice(servers.indexOf(s), 1)
      ctx.send(200, { ok: true, id: s.id })
    },
    // 主机器当新版节点端（能力全有）；加进来的机器当旧版（只有名单增量、没报 DNS 清单），后台两种说明都看得到
    'GET /v1/servers/:id/instances': (ctx) => {
      const s = findServer(ctx.params.id)
      if (!s) return reply(ctx, notFound())
      const main = s.identity
        ? [{
            id: s.id, main: true, remote_ip: s.public_ipv4 ?? '', remote_via_cdn: false, hostname: s.hostname ?? '', os: s.os_name ?? '', arch: s.architecture ?? '', version: s.agent_version ?? '',
            online: s.identity.status === 'active' && !heartbeatStale(s.last_heartbeat_at), last_heartbeat_at: s.last_heartbeat_at, identity_status: s.identity.status,
            transport: s.identity.status === 'active' && !heartbeatStale(s.last_heartbeat_at) ? (s.activeTransport ?? 'grpc') : '',
            configured_transports: s.identity.status === 'active' && !heartbeatStale(s.last_heartbeat_at) ? (s.configuredTransports ?? ['grpc']) : [],
            identity_expires_at: s.identity.status === 'active' ? s.identity.expires_at : null, created_at: s.identity.issued_at,
            nodes: instanceNodesOut(s, nodes, s.identity.status === 'active' && !heartbeatStale(s.last_heartbeat_at)),
            capabilities: s.identity.status === 'active' && !heartbeatStale(s.last_heartbeat_at) ? capabilitiesOut(CAPABILITY_CODES, true) : [],
            outbound_groups: s.identity.status === 'active' && !heartbeatStale(s.last_heartbeat_at) ? groupHealthOut(s, nodes) : [],
            upgrade: upgradeOf(s, s.identity.status === 'active' && !heartbeatStale(s.last_heartbeat_at)),
            last_upgrade: s.last_upgrade,
          }]
        : []
      const extra = (s.instances ?? []).map((i) => ({
        id: i.id, main: false, remote_ip: i.remote_ip, remote_via_cdn: i.via_cdn ?? false, hostname: i.hostname, os: s.os_name ?? '', arch: s.architecture ?? '', version: s.agent_version ?? '',
        online: !i.revoked && !heartbeatStale(i.last_heartbeat_at), last_heartbeat_at: i.last_heartbeat_at, identity_status: i.revoked ? 'revoked' : 'active',
        transport: !i.revoked && !heartbeatStale(i.last_heartbeat_at) ? 'websocket' : '',
        configured_transports: !i.revoked && !heartbeatStale(i.last_heartbeat_at) ? ['grpc', 'websocket'] : [],
        identity_expires_at: i.revoked ? null : new Date(mockNow() + 90 * 86400 * 1000).toISOString(), created_at: i.created_at,
        nodes: instanceNodesOut(s, nodes, !i.revoked && !heartbeatStale(i.last_heartbeat_at)),
        capabilities: !i.revoked && !heartbeatStale(i.last_heartbeat_at) ? capabilitiesOut(['users_delta'], false) : [],
        outbound_groups: [],
        // 加进来的机器当旧版节点端：没有升级助手，不能在线升级（离线的按没连着）
        upgrade: { available: false, target_version: UPGRADE_TARGET.version, reason: i.revoked || heartbeatStale(i.last_heartbeat_at) ? 'not_connected' : 'no_upgrade_support' },
        last_upgrade: null,
      }))
      ctx.send(200, { instances: [...main, ...extra] })
    },
    // 按客户端网段看重传：虚构网段，一个网段占大头，模拟「个别用户线路拉高整机重传」
    'GET /v1/servers/:id/peer-loss': (ctx) => {
      const row = (prefix: string, conns: number, out: number, re: number, share: number) => ({
        prefix,
        conns,
        segs_out: out,
        segs_retrans: re,
        bytes_sent: out * 1200,
        bytes_retrans: re * 1200,
        retrans_permille: Math.round((re * 1000) / out),
        share_of_retrans_permille: share,
      })
      ctx.send(200, {
        window_hours: 24,
        total_segs_out: 1_200_000,
        total_segs_retrans: 69_000,
        total_retrans_permille: 57,
        peers: [row('10.8.0.0/16', 6, 90_000, 62_000, 898), row('172.16.0.0/16', 12, 160_000, 3_800, 55), row('2001:db8::/32', 3, 40_000, 1_100, 16)],
        rest_retrans_permille: 3,
      })
    },
    'POST /v1/servers/:id/instances/:instance_id/revoke': (ctx) => {
      const s = findServer(ctx.params.id)
      if (!s) return reply(ctx, notFound())
      if (ctx.params.instance_id === s.id) {
        if (!revokeServerIdentity(s, '后台吊销单台机器')) return ctx.fail(409, 'conflict', '这台机器没有有效的接入身份')
        return ctx.send(200, { ok: true })
      }
      const i = (s.instances ?? []).find((x) => x.id === ctx.params.instance_id)
      if (!i) return reply(ctx, notFound())
      if (i.revoked) return ctx.fail(409, 'conflict', '这台机器没有有效的接入身份')
      i.revoked = true
      touchServer(s)
      ctx.send(200, { ok: true })
    },
    'POST /v1/servers/:id/bootstrap-token': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('server_bootstrap_token', () => {
        const extra = unknownField(body, ['ttl_minutes', 'join'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const s = findServer(ctx.params.id)
        if (!s) return notFound()
        if (s.status === 'retired') return err(409, 'conflict', '服务器已删除或已退役，不能签发安装令牌')
        let minutes = 20
        if (body.ttl_minutes !== undefined && body.ttl_minutes !== 0) {
          const ttl = Number(body.ttl_minutes)
          if (!(Number.isInteger(ttl) && ttl >= 1 && ttl <= 60)) return invalid({ ttl_minutes: '有效期须在 1–60 分钟' })
          minutes = ttl
        }
        const token = randomBytes(32).toString('base64url')
        const expires_at = new Date(mockNow() + minutes * 60_000).toISOString()
        const join = body.join === true
        const mockToken: MockToken = { expires_at, used: false, voided: false, ...(join ? { join: true } : {}) }
        s.tokens.push(mockToken)
        const install_command = `curl --proto '=https' -fsSL 'https://panel.example.test/pdnd/install.sh' | sudo bash -s -- --panel 'panel.example.test:9443' --ca-sha256 '${MOCK_CA_SHA256}' --token '${token}'`
        // 模拟管理员在机器上执行了安装命令（假后端特有）：真后端由节点端拿令牌来接入
        setTimeout(() => {
          if (s.status === 'retired') return
          if (mockToken.used || mockToken.voided || mockNow() >= new Date(mockToken.expires_at).getTime()) return
          mockToken.used = true
          const now = mockDate().toISOString()
          if (mockToken.join) {
            const list = (s.instances ??= [])
            list.push({ id: randomUUID(), remote_ip: `203.0.113.${(list.length % 200) + 100}`, hostname: `${s.name}-${list.length + 2}.pandora.internal`, created_at: now, last_heartbeat_at: now, revoked: false })
            touchServer(s)
            return
          }
          const seq = (s.identity?.seq ?? 0) + 1
          s.identity = {
            seq,
            status: 'active',
            issued_at: now,
            expires_at: new Date(mockNow() + 90 * 86400 * 1000).toISOString(),
            revoked_at: null,
            revoked_reason: null,
            fingerprint: createHash('sha256').update(s.id + seq).digest('hex'),
          }
          s.hostname ??= `${s.name}.pandora.internal`
          s.architecture ??= 'amd64'
          s.os_name ??= 'Debian GNU/Linux 12'
          s.agent_version ??= 'core r53'
          s.cpu_cores ??= 4
          s.memory_mb ??= 8192
          s.disk_gb ??= 80
          s.probe ??= { cpu_bp: 1200, mem_used_mb: 900, mem_total_mb: 8192, disk_used_gb: 6, disk_total_gb: 80 }
          // 真后端按 gRPC 对端地址回填地区与公网 IP（只填空的；地区规整成代码与城市）
          if (!s.region_code) Object.assign(s, { region_code: 'SG', city: '' })
          if (!s.public_ipv4 && !s.public_ipv6) s.public_ipv4 = `203.0.113.${(seq % 200) + 10}`
          s.last_heartbeat_at = now
          touchServer(s)
        }, 15_000).unref()
        return {
          status: 201,
          unreplayable: true,
          body: { token, expires_at, install_command },
        }
      })
    },

    // ---- 权限组 ----
    'GET /v1/node-pools': (ctx) => {
      const rows = [...pools]
        .sort((a, b) => a.name.localeCompare(b.name, 'zh'))
        .map((p) => {
          const mine = nodes.filter((n) => n.pool_ids.includes(p.id))
          const members = mine
            .filter((n) => !n.deleted)
            .sort((a, b) => a.sort_order - b.sort_order || a.node_no - b.node_no)
            .map((n) => ({ id: n.id, name: n.name, node_no: n.node_no }))
          return {
            id: p.id,
            code: p.code,
            name: p.name,
            region: p.region ?? '',
            status: p.status,
            nodes: mine.length,
            active_nodes: activeNodesInPool(p.id),
            plans: p.plans.length,
            members,
            plan_names: [...new Set(p.plans)].sort(),
            allowed_user_groups: p.groups.map(groupRef),
          }
        })
      ctx.send(200, { pools: rows })
    },
    'POST /v1/node-pools': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['code', 'name', 'region', 'status', 'allowed_user_group_ids'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const hasGroups = body.allowed_user_group_ids !== undefined && body.allowed_user_group_ids !== null
      const name = text(body.name).trim()
      if (!name) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { name: '分组名必填' })
      const groups = hasGroups ? poolGroupIds(body.allowed_user_group_ids) : []
      if (!Array.isArray(groups)) return reply(ctx, groups)
      const code = text(body.code).trim() || slugify(name)
      if (pools.some((p) => p.code === code)) return ctx.fail(409, 'conflict', '这个分组标识已存在')
      const p = pool(code, name, text(body.region) || null, [], 0, groups)
      pools.push(p)
      ctx.send(200, { id: p.id })
    },
    'POST /v1/node-pools/:id': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['code', 'name', 'region', 'status', 'allowed_user_group_ids'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      // 省略或 null = 不改名单，[] = 取消限定
      const hasGroups = body.allowed_user_group_ids !== undefined && body.allowed_user_group_ids !== null
      const status = text(body.status)
      if (status && !['active', 'draining', 'disabled'].includes(status)) return ctx.fail(422, 'validation_failed', '状态只能是 active / draining / disabled')
      const p = pools.find((x) => x.id === ctx.params.id)
      if (!p) return reply(ctx, notFound())
      const groups = hasGroups ? poolGroupIds(body.allowed_user_group_ids) : null
      if (groups && !Array.isArray(groups)) return reply(ctx, groups)
      if (groups) p.groups = groups
      if (text(body.name).trim()) p.name = text(body.name).trim()
      if (text(body.region)) p.region = text(body.region)
      if (status) p.status = status
      ctx.send(200, { ok: true })
    },
    'DELETE /v1/node-pools/:id': (ctx) => {
      const p = pools.find((x) => x.id === ctx.params.id)
      if (!p) return reply(ctx, notFound())
      if (nodes.some((n) => n.pool_ids.includes(p.id))) return ctx.fail(409, 'conflict', '这个分组下还有节点，先把节点移到别的分组再删')
      if (p.plans.length) return ctx.fail(409, 'conflict', '还有套餐绑定着这个分组，先解除绑定再删')
      if (p.pendingTokens) return ctx.fail(409, 'conflict', '还有未使用的引导令牌绑定这个分组，请等待令牌过期后再删除')
      pools.splice(pools.indexOf(p), 1)
      ctx.send(200, { ok: true })
    },
  }
}
