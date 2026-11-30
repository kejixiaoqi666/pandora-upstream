import type { Json, MockContext, MockModule, MockResult } from '../types.ts'

// ---------------------------------------------------------------------------
// 入口链式组（镜像 node/handler/chain.go + service/chain.go）：
// GET|POST /v1/chain-groups、GET|PATCH|DELETE /v1/chain-groups/:id、POST /v1/chain-groups/:id/members、
// PUT /v1/chain-groups/:id/order、PATCH|DELETE /v1/chain-members/:id、PUT /v1/servers/:id/role。
// 创建组与加成员带幂等 scope（chain_group_create / chain_member_add）；成员编号 code 在组内只增不回收，
// 链路（link_node_id / link_port）开通前为 null。种子为空：入口与落地要引用节点，由页面里现建。
// ---------------------------------------------------------------------------

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)
const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)
const notFound = () => err(404, 'not_found', '资源不存在或无权访问')

interface Member {
  id: string
  code: number
  landing_node_id: string
  link_node_id: string | null
  link_port: number | null
  name: string | null
  traffic_rate_factor: number
  enabled: boolean
  sort_order: number
  row_version: number
}
interface Group {
  id: string
  name: string
  entry_node_id: string
  link_protocol: 'ss2022' | 'reality'
  enabled: boolean
  row_version: number
  members: Member[]
  next_code: number
  created_at: string
  updated_at: string
}

const groups: Group[] = []
let seq = 0
const nextId = (p: string) => `${p}-0000-4000-8000-${String(++seq).padStart(12, '0')}`

const view = (g: Group): Json => {
  const { next_code: _n, ...rest } = g
  void _n
  return { ...rest, members: [...g.members].sort((a, b) => a.sort_order - b.sort_order || a.code - b.code) } as unknown as Json
}

const strict = (body: Record<string, unknown> | null, allowed: string[]): MockResult | null => {
  if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
  const extra = Object.keys(body).find((k) => !allowed.includes(k))
  return extra ? err(400, 'bad_request', `请求体包含未知字段 "${extra}"`) : null
}

const validFactor = (v: unknown): v is number => typeof v === 'number' && v > 0 && Math.round(v * 100) / 100 === v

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
        const now = new Date().toISOString()
        const g: Group = { id: nextId('c0a1'), name, entry_node_id: entry, link_protocol: protocol, enabled: body!.enabled !== false, row_version: 1, members: [], next_code: 1, created_at: now, updated_at: now }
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
      const bad = strict(body, ['row_version', 'name', 'link_protocol', 'enabled'])
      if (bad) return reply(ctx, bad)
      if (body!.row_version !== g.row_version) return reply(ctx, err(409, 'conflict', '别人刚改过，请载入最新'))
      if (typeof body!.name === 'string') {
        const name = body!.name.trim()
        if (!name) return reply(ctx, invalid({ name: '名称必填' }))
        if (groups.some((o) => o !== g && o.name === name)) return reply(ctx, err(409, 'conflict', '链式组名称已被使用'))
        g.name = name
      }
      if (typeof body!.enabled === 'boolean') g.enabled = body!.enabled
      g.row_version += 1
      g.updated_at = new Date().toISOString()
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
        const bad = strict(body, ['landing_node_id', 'name', 'traffic_rate_factor', 'enabled'])
        if (bad) return bad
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
          row_version: 1,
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
      const bad = strict(body, ['row_version', 'name', 'traffic_rate_factor', 'enabled'])
      if (bad) return reply(ctx, bad)
      if (body!.row_version !== m.row_version) return reply(ctx, err(409, 'conflict', '别人刚改过，请载入最新'))
      if ('name' in body!) m.name = typeof body!.name === 'string' && body!.name.trim() ? body!.name.trim() : null
      if (body!.traffic_rate_factor !== undefined) {
        if (!validFactor(body!.traffic_rate_factor)) return reply(ctx, invalid({ traffic_rate_factor: '倍率要大于 0，最多两位小数' }))
        m.traffic_rate_factor = body!.traffic_rate_factor
      }
      if (typeof body!.enabled === 'boolean') m.enabled = body!.enabled
      m.row_version += 1
      ctx.send(200, m as unknown as Json)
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
