import type { Json, MockContext, MockModule, MockResult } from '../types.ts'
import { routeGroups, routeKey } from './route-groups.ts'
import { mockDate, mockNow } from '../clock.ts'
import { seedNodeId } from './nodes-rules.ts'

// ---------------------------------------------------------------------------
// 入口链式组（镜像 node/handler/chain.go + service/chain.go）：
// GET|POST /v1/chain-groups、GET|PATCH|DELETE /v1/chain-groups/:id、POST /v1/chain-groups/:id/members、
// PUT /v1/chain-groups/:id/order、PATCH|DELETE /v1/chain-members/:id、PUT /v1/servers/:id/role。
// 创建组与加成员带幂等 scope（chain_group_create / chain_member_add）；成员编号 code 在组内只增不回收，
// 链路（link_node_id / link_port）开通前为 null。种子一个组（seedGroup），入口与落地按名字引用 nodes.ts 的种子节点。
// ---------------------------------------------------------------------------

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)
const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)
const notFound = () => err(404, 'not_found', '资源不存在或无权访问')

interface Member {
  id: string
  code: number
  landing_node_id: string | null
  link_node_id: string | null
  link_port: number | null
  name: string | null
  traffic_rate_factor: number
  enabled: boolean
  sort_order: number
  route_group_id: string | null
  route_rules_off: string[]
  row_version: number
  /** 外部落地（00230）：没有落地节点与链路 */
  external: { type: string; settings: Record<string, unknown> } | null
}
interface Group {
  id: string
  name: string
  entry_node_id: string
  link_protocol: 'ss2022' | 'reality'
  enabled: boolean
  route_enabled: boolean
  row_version: number
  members: Member[]
  next_code: number
  created_at: string
  updated_at: string
  /** 只有种子带：假后端不算配置文档，别的组恒空 */
  route_exits?: Json[]
}

let seq = 0
const nextId = (p: string) => `${p}-0000-4000-8000-${String(++seq).padStart(12, '0')}`

/**
 * 种子：入口「香港 01 · 原生」带 5 个落地（nodes.ts 末尾的「… · 落地」；编号 5 已移除，演示编号不回收），开着路由；
 * 演示自定义线路名与沿用落地名、倍率不同、停用且链路还没开通的一个、一个解锁出口故障
 */
function seedGroup(): Group {
  const at = new Date(mockNow() - 86400_000 * 5).toISOString()
  const [hk, jp] = routeGroups
  const member = (code: number, landing: string, name: string | null, factor: number, port: number | null, route: string | null, enabled = true): Member => ({
    id: nextId('c0b2'),
    code,
    landing_node_id: seedNodeId(landing),
    link_node_id: port === null ? null : nextId('c0c3'),
    link_port: port,
    name,
    traffic_rate_factor: factor,
    enabled,
    sort_order: 0,
    route_group_id: route,
    route_rules_off: [],
    row_version: 2,
    external: null,
  })
  const members = [
    member(1, '香港 05 · 落地', '高级 | 香港极速 01', 1, 30101, hk!.id),
    member(2, '洛杉矶 05 · 落地', '高级 | 美国极速 01', 1.5, 30102, hk!.id),
    member(3, '东京 05 · 落地', '高级 | 日本极速 01', 1, 30103, jp!.id),
    member(4, '新加坡 05 · 落地', null, 2, 30104, null),
    member(6, '台北 05 · 落地', '高级 | 台湾极速 01', 1, null, null, false),
    { ...member(7, '台北 05 · 落地', '高级 | 韩国外部 01', 1, null, null), landing_node_id: null, external: { type: 'shadowsocks', settings: { server: 'kr.example.com', server_port: 8388, method: '2022-blake3-aes-128-gcm', password: 'mock' } } },
  ].map((m, i) => ({ ...m, sort_order: i }))
  return {
    id: nextId('c0a1'),
    name: '极速链式',
    entry_node_id: seedNodeId('香港 01 · 原生'),
    link_protocol: 'ss2022',
    enabled: true,
    route_enabled: true,
    row_version: 3,
    members,
    next_code: 8,
    created_at: at,
    updated_at: at,
    route_exits: [
      { tag: 'HK-UNLOCK', state: 'ok', since: at, error: '' },
      { tag: 'JP-RELAY', state: 'down', since: new Date(mockNow() - 3600_000 * 2).toISOString(), error: 'dial tcp: i/o timeout' },
    ],
  }
}

const groups: Group[] = [seedGroup()]

const view = (g: Group): Json => {
  const { next_code: _n, route_exits: exits, ...rest } = g
  void _n
  // 假后端不算配置文档，route_note 恒空；出口状态只有种子带，开关开着才回（同 Go）
  return { ...rest, route_note: '', route_exits: g.route_enabled ? (exits ?? []) : [], members: [...g.members].sort((a, b) => a.sort_order - b.sort_order || a.code - b.code).map(memberView) } as unknown as Json
}

// 路由组被删后照 Go 的 ON DELETE SET NULL 显示为没选
const memberView = (m: Member): Member => (m.route_group_id && !routeGroups.some((r) => r.id === m.route_group_id) ? { ...m, route_group_id: null, route_rules_off: [] } : m)

const strict = (body: Record<string, unknown> | null, allowed: string[]): MockResult | null => {
  if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
  const extra = Object.keys(body).find((k) => !allowed.includes(k))
  return extra ? err(400, 'bad_request', `请求体包含未知字段 "${extra}"`) : null
}

/** 外部出站（同 Go validateChainExternal 的粗校验：类型、地址、端口；细节以后端为准） */
const EXTERNAL_TYPES: Record<string, string> = {
  shadowsocks: 'shadowsocks',
  ss: 'shadowsocks',
  socks: 'socks',
  socks5: 'socks',
  http: 'http',
  vless: 'vless',
  vmess: 'vmess',
  trojan: 'trojan',
  anytls: 'anytls',
  hysteria2: 'hysteria2',
  hy2: 'hysteria2',
  tuic: 'tuic',
}
function parseExternal(v: unknown): Member['external'] | string {
  const o = v as { type?: unknown; settings?: unknown } | null
  const type = typeof o?.type === 'string' ? EXTERNAL_TYPES[o.type.toLowerCase()] : undefined
  if (!type) return '类型不支持，入口节点能拨 shadowsocks、socks、http、vless、vmess、trojan、anytls、hysteria2、tuic'
  const st = o!.settings as Record<string, unknown> | null
  if (!st || typeof st !== 'object' || Array.isArray(st)) return 'settings 要是 JSON 对象'
  if (typeof st.server !== 'string' || !st.server.trim()) return '缺少 server'
  if (typeof st.server_port !== 'number' || !Number.isInteger(st.server_port) || st.server_port < 1 || st.server_port > 65535) return '端口要在 1 到 65535 之间'
  return { type, settings: st }
}

const validFactor = (v: unknown): v is number => typeof v === 'number' && v > 0 && Math.round(v * 100) / 100 === v

function addExternal(g: Group, body: Record<string, unknown>): MockResult {
  if (body.landing_node_id) return invalid({ external: '外部落地不能同时选落地节点' })
  const name = typeof body.name === 'string' ? body.name.trim() : ''
  if (!name) return invalid({ name: '外部落地要填名称' })
  const ext = parseExternal(body.external)
  if (typeof ext === 'string') return invalid({ external: ext })
  if (g.members.length >= 50) return invalid({ external: '一个组最多 50 个落地' })
  const factor = body.traffic_rate_factor === undefined ? 1 : body.traffic_rate_factor
  if (!validFactor(factor)) return invalid({ traffic_rate_factor: '倍率要大于 0，最多两位小数' })
  const m: Member = { id: nextId('c0b2'), code: g.next_code++, landing_node_id: null, link_node_id: null, link_port: null, name, traffic_rate_factor: factor, enabled: body.enabled !== false, sort_order: g.members.length, route_group_id: null, route_rules_off: [], row_version: 1, external: ext }
  g.members.push(m)
  return { status: 201, body: m as unknown as Json }
}

export const chainGroupsModule: MockModule = {
  routes: {
    'GET /v1/chain-groups': (ctx) => ctx.send(200, { groups: groups.map(view) }),
    'POST /v1/chain-groups': (ctx) =>
      ctx.idempotent('chain_group_create', async () => {
        const body = await ctx.body()
        const bad = strict(body, ['name', 'entry_node_id', 'link_protocol', 'enabled'])
        if (bad) return bad
        const name = typeof body!.name === 'string' ? body!.name.trim() : ''
        if (!name) return invalid({ name: '名称必填' })
        const entry = typeof body!.entry_node_id === 'string' ? body!.entry_node_id : ''
        if (!entry) return invalid({ entry_node_id: '请选择入口节点' })
        const protocol = body!.link_protocol === 'reality' ? 'reality' : 'ss2022'
        if (groups.some((g) => g.name === name)) return err(409, 'conflict', '链式组名称已被使用')
        if (groups.some((g) => g.entry_node_id === entry)) return err(409, 'conflict', '这个入口节点已有链式组')
        const now = mockDate().toISOString()
        const g: Group = { id: nextId('c0a1'), name, entry_node_id: entry, link_protocol: protocol, enabled: body!.enabled !== false, route_enabled: false, row_version: 1, members: [], next_code: 1, created_at: now, updated_at: now }
        groups.push(g)
        return { status: 201, body: view(g) }
      }),
    'GET /v1/chain-groups/:id': (ctx) => {
      const g = groups.find((x) => x.id === ctx.params.id)
      if (!g) return reply(ctx, notFound())
      ctx.send(200, view(g))
    },
    'PATCH /v1/chain-groups/:id': async (ctx) => {
      const g = groups.find((x) => x.id === ctx.params.id)
      if (!g) return reply(ctx, notFound())
      const body = await ctx.body()
      const bad = strict(body, ['row_version', 'name', 'link_protocol', 'enabled', 'route_enabled'])
      if (bad) return reply(ctx, bad)
      if (body!.row_version !== g.row_version) return reply(ctx, err(409, 'conflict', '别人刚改过，请载入最新'))
      if (typeof body!.name === 'string') {
        const name = body!.name.trim()
        if (!name) return reply(ctx, invalid({ name: '名称必填' }))
        if (groups.some((o) => o !== g && o.name === name)) return reply(ctx, err(409, 'conflict', '链式组名称已被使用'))
      }
      // 路由总开关（同 Go applyChainRoutePatch：从关到开时组里要有落地选了路由组；先校验再写）
      const routeOn = typeof body!.route_enabled === 'boolean' ? body!.route_enabled : g.route_enabled
      if (routeOn && !g.route_enabled && !g.members.map(memberView).some((m) => m.route_group_id)) return reply(ctx, invalid({ route_enabled: '先给落地选路由组再打开' }))
      if (typeof body!.name === 'string') g.name = body!.name.trim()
      g.route_enabled = routeOn
      if (typeof body!.enabled === 'boolean') g.enabled = body!.enabled
      g.row_version += 1
      g.updated_at = mockDate().toISOString()
      ctx.send(200, view(g))
    },
    'DELETE /v1/chain-groups/:id': async (ctx) => {
      const i = groups.findIndex((x) => x.id === ctx.params.id)
      if (i < 0) return reply(ctx, notFound())
      const body = await ctx.body()
      if (body?.row_version !== groups[i]!.row_version) return reply(ctx, err(409, 'conflict', '别人刚改过，请载入最新'))
      groups.splice(i, 1)
      ctx.send(200, { deleted: true })
    },
    'POST /v1/chain-groups/:id/members': (ctx) =>
      ctx.idempotent('chain_member_add', async () => {
        const g = groups.find((x) => x.id === ctx.params.id)
        if (!g) return notFound()
        const body = await ctx.body()
        const bad = strict(body, ['landing_node_id', 'external', 'name', 'traffic_rate_factor', 'enabled'])
        if (bad) return bad
        if (body!.external != null) return addExternal(g, body!)
        const landing = typeof body!.landing_node_id === 'string' ? body!.landing_node_id : ''
        if (!landing) return invalid({ landing_node_id: '请选择落地节点' })
        if (landing === g.entry_node_id) return invalid({ landing_node_id: '入口节点不能同时当落地' })
        if (g.members.some((m) => m.landing_node_id === landing)) return err(409, 'conflict', '这个落地节点已在组里')
        if (g.members.length >= 50) return invalid({ landing_node_id: '一个组最多 50 个落地' })
        const factor = body!.traffic_rate_factor === undefined ? 1 : body!.traffic_rate_factor
        if (!validFactor(factor)) return invalid({ traffic_rate_factor: '倍率要大于 0，最多两位小数' })
        const m: Member = {
          id: nextId('c0b2'),
          code: g.next_code++,
          landing_node_id: landing,
          link_node_id: null,
          link_port: null,
          name: typeof body!.name === 'string' && body!.name.trim() ? body!.name.trim() : null,
          traffic_rate_factor: factor,
          enabled: body!.enabled !== false,
          sort_order: g.members.length,
          route_group_id: null,
          route_rules_off: [],
          row_version: 1,
          external: null,
        }
        g.members.push(m)
        return { status: 201, body: m as unknown as Json }
      }),
    'PUT /v1/chain-groups/:id/order': async (ctx) => {
      const g = groups.find((x) => x.id === ctx.params.id)
      if (!g) return reply(ctx, notFound())
      const body = await ctx.body()
      const bad = strict(body, ['member_ids'])
      if (bad) return reply(ctx, bad)
      const ids = body!.member_ids
      if (!Array.isArray(ids) || ids.length !== g.members.length || new Set(ids).size !== ids.length || !ids.every((id) => g.members.some((m) => m.id === id))) {
        return reply(ctx, invalid({ member_ids: '成员列表要与组内成员一致' }))
      }
      ids.forEach((id, i) => {
        g.members.find((m) => m.id === id)!.sort_order = i
      })
      ctx.send(200, view(g))
    },
    'PATCH /v1/chain-members/:id': async (ctx) => {
      const m = groups.flatMap((g) => g.members).find((x) => x.id === ctx.params.id)
      if (!m) return reply(ctx, notFound())
      const body = await ctx.body()
      const bad = strict(body, ['row_version', 'name', 'traffic_rate_factor', 'enabled', 'route_group_id', 'route_rules_off', 'external'])
      if (bad) return reply(ctx, bad)
      if (body!.row_version !== m.row_version) return reply(ctx, err(409, 'conflict', '别人刚改过，请载入最新'))
      // 外部出站（同 Go）：只有外部成员能改；外部成员名称必填
      let ext = m.external
      if (body!.external != null) {
        if (!m.external) return reply(ctx, invalid({ external: '自己的落地不能改成外部落地，删掉后重新加' }))
        const got = parseExternal(body!.external)
        if (typeof got === 'string') return reply(ctx, invalid({ external: got }))
        ext = got
      }
      if (m.external && 'name' in body! && !(typeof body!.name === 'string' && body!.name.trim())) return reply(ctx, invalid({ name: '外部落地要填名称' }))
      // 路由组（同 Go checkRouteGroupExists：要存在；null = 不选）先校验再写
      const rg = body!.route_group_id
      if ('route_group_id' in body! && rg !== null && (typeof rg !== 'string' || !routeGroups.some((r) => r.id === rg))) return reply(ctx, invalid({ route_group_id: '路由组不存在' }))
      if (body!.traffic_rate_factor !== undefined && !validFactor(body!.traffic_rate_factor)) return reply(ctx, invalid({ traffic_rate_factor: '倍率要大于 0，最多两位小数' }))
      // 关掉的规则（同 Go normalizeRulesOff）：换路由组先清空；给了就要全是所选路由组启用规则的键
      const nextGroup = 'route_group_id' in body! ? (rg as string | null) : m.route_group_id
      let nextOff = nextGroup !== m.route_group_id ? [] : m.route_rules_off
      if ('route_rules_off' in body!) {
        const off = body!.route_rules_off
        if (!Array.isArray(off) || off.some((k) => typeof k !== 'string')) return reply(ctx, invalid({ route_rules_off: '格式不对' }))
        if (off.length > 0) {
          const grp = routeGroups.find((r) => r.id === nextGroup)
          if (!grp) return reply(ctx, invalid({ route_rules_off: '没选路由组，不能关规则' }))
          const valid = new Set(grp.routes.filter((r) => (r as { enabled?: boolean }).enabled).map(routeKey))
          if (off.some((k) => !valid.has(k as string))) return reply(ctx, invalid({ route_rules_off: '规则已变化，请刷新后重新勾选' }))
        }
        nextOff = [...new Set(off as string[])].sort()
      }
      if ('route_group_id' in body!) m.route_group_id = rg as string | null
      m.route_rules_off = nextOff
      if ('name' in body!) m.name = typeof body!.name === 'string' && body!.name.trim() ? body!.name.trim() : null
      if (body!.traffic_rate_factor !== undefined) {
        if (!validFactor(body!.traffic_rate_factor)) return reply(ctx, invalid({ traffic_rate_factor: '倍率要大于 0，最多两位小数' }))
        m.traffic_rate_factor = body!.traffic_rate_factor
      }
      if (typeof body!.enabled === 'boolean') m.enabled = body!.enabled
      m.external = ext
      m.row_version += 1
      ctx.send(200, memberView(m) as unknown as Json)
    },
    'DELETE /v1/chain-members/:id': async (ctx) => {
      for (const g of groups) {
        const i = g.members.findIndex((x) => x.id === ctx.params.id)
        if (i < 0) continue
        const body = await ctx.body()
        if (body?.row_version !== g.members[i]!.row_version) return reply(ctx, err(409, 'conflict', '别人刚改过，请载入最新'))
        g.members.splice(i, 1)
        return ctx.send(200, { deleted: true })
      }
      reply(ctx, notFound())
    },
    'PUT /v1/servers/:id/role': async (ctx) => {
      const body = await ctx.body()
      const bad = strict(body, ['role'])
      if (bad) return reply(ctx, bad)
      if (!['landing', 'entry', 'exit'].includes(String(body!.role))) return reply(ctx, invalid({ role: '角色只能是落地、入口或出口' }))
      ctx.send(200, { ok: true })
    },
  },
}
