import { randomBytes } from 'node:crypto'
import type { Json, MockModule } from '../types.ts'
import { emptyBody, storedRoute } from './nodes-infra-shared.ts'
import { heartbeatStale, identityView, revokeServerIdentity, serverById, servers } from './nodes-infra-servers.ts'
import { infraRoutes, validateRouting } from './nodes-infra.ts'
import { NODE_PROTOCOL_SCHEMAS } from './node-schemas.ts'
import { nodeShopRoutes } from './node-shop.ts'
import { groupRefsOfNode, routeGroupRoutes, visibleTagsForNode } from './route-groups.ts'
import { applyXB, type XBHost, XB_BODY_KEYS, xbDefaults, xbErrors, xbRoutes } from './nodes-xb.ts'
import { mockNow } from '../clock.ts'
import {
  EDGES,
  NODE_STATES,
  SAVED_HIDDEN_PREFIX,
  SERVER_NOT_ENROLLED,
  UNBOUND_ACTIVATE,
  activateRefusal,
  activationWarnings,
  adminNode,
  applyActivate,
  basicErrors,
  batchApplyStatus,
  batchStatusCheck,
  certAttention,
  certExpiring,
  conflict,
  copyPort,
  detailRow,
  findNode,
  listRow,
  matchesSearch,
  matchesState,
  patchApply,
  patchErrors,
  restoreSecrets,
  touch,
  validateListTag,
  validateProtocol,
} from './nodes-rules.ts'
import { UUID, err, hbOf, int, invalid, node, notFound, reply, store, text, unknownField } from './nodes-store.ts'
import type { Node } from './nodes-store.ts'

// ---------------------------------------------------------------------------
// 路由
// ---------------------------------------------------------------------------
export const nodes: MockModule = {
  routes: {
    ...infraRoutes(store),
    ...routeGroupRoutes(store),
    ...nodeShopRoutes(
      (id) => findNode(id),
      () => store.filter((n) => !n.deleted && n.serving_status !== 'retired').map((n) => n.id),
    ),
    ...xbRoutes({
      find: (id) => (id === undefined ? undefined : findNode(id)),
      list: () => store.filter((n) => !n.deleted) as XBHost[],
      batchPatch: (n, set) => patchErrors(n as Node, set),
      batchApply: (n, set) => patchApply(n as Node, set),
      batchStatus: (rows, to) => batchStatusCheck(rows as Node[], to),
      batchApplyStatus: (rows, to) => batchApplyStatus(rows as Node[], to),
    }),
    'GET /v1/node-protocol-schemas': (ctx) => {
      ctx.send(200, NODE_PROTOCOL_SCHEMAS)
    },
    'GET /v1/nodes': (ctx) => {
      // 节点列表查询校验：不认得的状态、过长的搜索词、不是 UUID 的 id 回 422
      const state = ctx.query.get('state') ?? ''
      const q = (ctx.query.get('q') ?? '').trim()
      const id = (ctx.query.get('id') ?? '').trim()
      if (state && !NODE_STATES.includes(state)) return reply(ctx, invalid({ state: '只能是 all、online、offline、disabled、retired、cert 之一' }))
      if ([...q].length > 120) return reply(ctx, invalid({ q: '搜索词太长' }))
      if (id && !UUID.test(id)) return reply(ctx, invalid({ id: '格式不正确' }))
      const tagRaw = ctx.query.get('tag') ?? ''
      const tagParsed = validateListTag(tagRaw)
      if (!tagParsed.ok) return reply(ctx, invalid(tagParsed.fields))
      const tagFilter = tagParsed.tag
      // 给了 state 就由它决定含不含已退役
      const withRetired = state !== '' || ctx.query.get('include_retired') === '1'
      const limit = Number(ctx.query.get('limit'))
      const offset = Number(ctx.query.get('offset')) || 0
      const rows = store
        .filter((n) => !n.deleted && (withRetired || n.serving_status !== 'retired') && matchesState(n, state) && matchesSearch(n, q) && (!id || n.id === id) && (!tagFilter || n.xb.tags.includes(tagFilter)))
        .sort((a, b) => a.sort_order - b.sort_order || a.node_no - b.node_no)
      const size = limit >= 1 && limit <= 1000 ? limit : 500
      const page = rows.slice(offset, offset + size)
      ctx.send(200, { nodes: id ? page.map(detailRow) : page.map(listRow), total: rows.length })
    },
    'POST /v1/nodes': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('node_create', () => {
        const extra = unknownField(body, ['name', 'server_id', 'node_type', 'server_host', 'server_port', 'protocol_config', 'pool_ids', 'traffic_rate', 'display_name', 'sort_order', 'country_code', 'activate', ...XB_BODY_KEYS])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const fields = { ...basicErrors(body, true), ...validateProtocol(text(body.node_type), body.protocol_config), ...xbErrors(body) }
        if (Object.keys(fields).length) return invalid(fields)
        // 不绑服务器时不查服务器状态
        const srv = text(body.server_id) ? servers.find((s) => s.id === body.server_id) : undefined
        if (srv && srv.status !== 'ready' && srv.status !== 'draft') return err(409, 'conflict', '目标服务器当前不接受节点')
        if (store.some((n) => n.name === text(body.name).trim() && !n.deleted)) return err(409, 'conflict', '节点名称已存在')
        const n = node({
          name: text(body.name).trim(),
          node_type: text(body.node_type),
          serving_status: 'draft',
          server_host: text(body.server_host),
          server_port: int(body.server_port),
          pool_ids: Array.isArray(body.pool_ids) ? [...new Set(body.pool_ids.map((id) => text(id)))].sort() : [],
          traffic_rate: Number(body.traffic_rate) > 0 ? Number(body.traffic_rate) : 1,
          display_name: text(body.display_name) || null,
          country_code: text(body.country_code).toUpperCase() || null,
          protocol_config: body.protocol_config as Json,
        })
        n.server_id = srv?.id ?? null
        n.row_version = 1
        applyXB(n.xb, body)
        store.push(n)
        // 照 CreateNodeServing（nodes_serve.go）：activate 为真就紧接着上线；上不了不撤销，留隐藏并把原因放进 warnings
        if (body.activate !== true) return { status: 201, body: adminNode(n) }
        const refusal = activateRefusal(n)
        if (refusal) return { status: 201, body: adminNode(n, [`${SAVED_HIDDEN_PREFIX}${refusal}`]) }
        applyActivate(n)
        return { status: 201, body: adminNode(n, activationWarnings(n)) }
      })
    },
    'PATCH /v1/nodes/:id': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['allow_standalone_sale', 'relay_only', 'row_version', 'name', 'pool_ids', 'node_type', 'server_host', 'server_port', 'traffic_rate', 'display_name', 'protocol_config', 'country_code', ...XB_BODY_KEYS])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const n = findNode(ctx.params.id)
      if (!n) return reply(ctx, notFound('节点不存在'))
      if (int(body.row_version) === null) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { row_version: '必填' })
      if (body.row_version !== n.row_version) return reply(ctx, conflict(n))
      const nodeType = body.node_type === undefined ? n.node_type ?? '' : text(body.node_type)
      // 换协议类型时不补旧密钥（R106）
      const config = body.protocol_config === undefined ? n.protocol_config : nodeType === n.node_type ? restoreSecrets(n.protocol_config, body.protocol_config) : body.protocol_config
      const touched = ['node_type', 'server_host', 'server_port', 'protocol_config'].some((k) => body[k] !== undefined)
      const fields = { ...basicErrors(body, false), ...(touched ? validateProtocol(nodeType, config) : {}), ...xbErrors(body) }
      // node/service 的 PatchNode：在役节点不许清空池（无池节点不服务任何用户），草稿等仍可无池
      if (Array.isArray(body.pool_ids) && body.pool_ids.length === 0 && n.serving_status === 'active') fields.pool_ids = '在役节点必须属于至少一个权限组；不选则不服务任何用户，先停用节点再移出'
      // 对外地址可以清空，但在役节点上线前必须填
      if (body.server_host !== undefined && !text(body.server_host) && n.serving_status === 'active') fields.server_host = '必填：上线前要填对外地址'
      if (Object.keys(fields).length) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      if (body.name !== undefined && store.some((x) => x !== n && x.name === text(body.name).trim())) return ctx.fail(409, 'conflict', '节点名称已存在')
      if (typeof body.allow_standalone_sale === 'boolean') n.allow_standalone_sale = body.allow_standalone_sale
      if (typeof body.relay_only === 'boolean') n.relay_only = body.relay_only
      if (body.name !== undefined) n.name = text(body.name).trim()
      if (Array.isArray(body.pool_ids)) n.pool_ids = [...new Set(body.pool_ids.map((id) => text(id)))].sort()
      if (body.node_type !== undefined) n.node_type = nodeType
      if (body.server_host !== undefined) n.server_host = text(body.server_host)
      if (body.server_port !== undefined) n.server_port = int(body.server_port)
      if (body.traffic_rate !== undefined) n.traffic_rate = Number(body.traffic_rate)
      if (body.display_name !== undefined) n.display_name = text(body.display_name) || null
      if (body.country_code !== undefined) n.country_code = text(body.country_code).toUpperCase() || null
      if (body.protocol_config !== undefined) n.protocol_config = config as Json
      applyXB(n.xb, body)
      touch(n)
      ctx.send(200, adminNode(n))
    },
    // 复制节点，照 node/service 的 CopyNode（nodes_copy.go）：幂等；只带协议配置、池、倍率、标签、流量上限与时段倍率，
    // 复制出来是草稿（隐藏），留在原服务器与地址，端口从原端口 +1 往上挑这台没人用的（11-28 起）；不带中转、ECH 与本周期用量；名字留空时自动取「原名 副本」「原名 副本 2」……
    'POST /v1/nodes/:id/copy': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('node_copy', () => {
        const extra = Object.keys(body).find((k) => k !== 'name')
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const src = findNode(ctx.params.id)
        if (!src) return notFound('节点不存在')
        if (!src.node_type) return err(409, 'conflict', '这个节点还没有配置协议，没有可复制的内容')
        const taken = (name: string) => store.some((n) => n.name === name && !n.deleted)
        const given = text(body.name).trim()
        let name = given
        if (given) {
          if ([...given].length > 64) return invalid({ name: '名称必须为 1 到 64 个字符' })
          if (taken(given)) return err(409, 'conflict', '节点名称已存在', { name: '节点名称已存在' })
        } else {
          for (let i = 1; i <= 50 && !name; i++) {
            const candidate = `${src.name} 副本${i > 1 ? ` ${i}` : ''}`
            if (!taken(candidate)) name = candidate
          }
          if (!name) return err(409, 'conflict', '自动取的副本名都被占用了，请自己起一个名字')
        }
        const n = node({
          name,
          node_type: src.node_type,
          serving_status: 'draft',
          server_host: src.server_host,
          server_port: copyPort(src),
          pool_ids: [...src.pool_ids],
          traffic_rate: src.traffic_rate,
          display_name: src.display_name,
          country_code: src.country_code,
          protocol_config: structuredClone(src.protocol_config),
          protocol_schema_version: src.protocol_schema_version,
          sort_order: src.sort_order,
          xb: { ...xbDefaults(), tags: [...src.xb.tags], limit_bytes: src.xb.limit_bytes, reset_day: src.xb.reset_day, schedule: structuredClone(src.xb.schedule) },
        })
        n.server_id = n.server_port === null ? null : src.server_id
        n.row_version = 1
        store.push(n)
        return { status: 201, body: adminNode(n) }
      })
    },
    // 绑定 / 解绑服务器，照 node/service 的 BindNode / UnbindNode（nodes_binding.go）：幂等；
    // 判断顺序同 Go——版本号非法 422、端口范围 422、服务器 id 必填、节点不存在 404、版本冲突 409、
    // 已退役 / 在役 409、端口为空 422、目标就是当前服务器 200、服务器不存在 422、目标已退役 409、端口被占 409
    'POST /v1/nodes/:id/bind': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('node_bind', () => {
        const extra = Object.keys(body).find((k) => !['row_version', 'server_id', 'server_port', 'reason'].includes(k))
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        if (!(typeof body.row_version === 'number' && body.row_version > 0)) return invalid({ row_version: '必须提供正整数版本号' })
        if (body.server_port !== undefined && !(int(body.server_port)! >= 1 && int(body.server_port)! <= 65535)) return invalid({ server_port: '端口必须在 1 到 65535 之间' })
        if (!text(body.server_id)) return invalid({ server_id: '必填' })
        const n = findNode(ctx.params.id)
        if (!n) return notFound('节点不存在')
        if (body.row_version !== n.row_version) return conflict(n)
        if (n.serving_status === 'retired') return err(409, 'conflict', '节点已退役，不能改绑或解绑服务器')
        // 端口取请求里的，没给就沿用节点已有的
        const port = int(body.server_port) ?? n.server_port
        if (port === null) return invalid({ server_port: '绑定服务器前要先填端口' })
        const target = servers.find((s) => s.id === body.server_id)
        if (!target) return invalid({ server_id: '服务器不存在或已删除' })
        if (target.id === n.server_id && port === n.server_port) return { status: 200, body: adminNode(n) }
        if (target.id !== n.server_id && target.status === 'retired') return err(409, 'conflict', '目标服务器已退役，不接受节点')
        // 同一服务器上未退役、未删除的节点占用同一端口（假后端不区分 L4，统一按 TCP）
        const holder = store.find((x) => x !== n && !x.deleted && x.serving_status !== 'retired' && x.server_id === target.id && x.server_port === port)
        if (holder) {
          const note = `端口 ${port}/TCP 已被同一服务器上的节点「${holder.name}」占用`
          return err(409, 'conflict', `${note}，换一个端口或先退役占用的节点`, { server_port: note })
        }
        n.server_id = target.id
        n.server_port = port
        touch(n)
        return { status: 200, body: adminNode(n) }
      })
    },
    'POST /v1/nodes/:id/unbind': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('node_unbind', () => {
        const extra = Object.keys(body).find((k) => !['row_version', 'reason'].includes(k))
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        if (!(typeof body.row_version === 'number' && body.row_version > 0)) return invalid({ row_version: '必须提供正整数版本号' })
        const n = findNode(ctx.params.id)
        if (!n) return notFound('节点不存在')
        if (body.row_version !== n.row_version) return conflict(n)
        if (n.serving_status === 'retired') return err(409, 'conflict', '节点已退役，不能改绑或解绑服务器')
        // 本来就没绑：200 原样返回，不改版本
        if (!n.server_id) return { status: 200, body: adminNode(n) }
        // 在役节点解绑后就没地方跑了：先转隐藏（停用）
        if (n.serving_status === 'active') n.serving_status = 'disabled'
        n.server_id = null
        touch(n)
        return { status: 200, body: adminNode(n) }
      })
    },
    'PUT /v1/nodes/order': async (ctx) => {
      const body = await ctx.body()
      const items = Array.isArray(body?.items) ? (body!.items as Json[]) : []
      if (items.length < 1 || items.length > 200) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { items: '一次 1–200 项' })
      for (const it of items) {
        const n = findNode(text(it.id))
        if (!n) return reply(ctx, notFound('节点不存在'))
        if (it.row_version !== n.row_version) return reply(ctx, conflict(n))
      }
      for (const it of items) {
        const n = findNode(text(it.id))!
        n.sort_order = int(it.sort_order) ?? n.sort_order
        touch(n)
      }
      ctx.send(200, { ok: true, updated: items.length })
    },
    'POST /v1/nodes/status:batch': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('node_status_batch', () => {
        const items = Array.isArray(body.items) ? (body.items as Json[]) : []
        const to = text(body.serving_status)
        if (items.length < 1 || items.length > 100) return invalid({ items: '一次 1–100 项' })
        if (!(to in EDGES)) return invalid({ serving_status: '不支持的服务状态' })
        const rows: Node[] = []
        for (const it of items) {
          const n = findNode(text(it.id))
          if (!n) return notFound('节点不存在')
          if (it.row_version !== n.row_version) return conflict(n)
          rows.push(n)
        }
        const st = batchStatusCheck(rows, to)
        if (st) return st
        batchApplyStatus(rows, to)
        return { status: 200, body: { ok: true, updated: items.length, serving_status: to } }
      })
    },
    'POST /v1/nodes/reality-keypair': (ctx) => {
      ctx.send(200, { private_key: randomBytes(32).toString('base64url'), public_key: randomBytes(32).toString('base64url'), short_id: randomBytes(4).toString('hex'), hint: '私钥只在保存时写入，之后读接口不回显' })
    },
    'DELETE /v1/nodes/:id': async (ctx) => {
      const body = await ctx.body()
      if (!body || emptyBody(ctx)) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const n = findNode(ctx.params.id)
      if (!n) return reply(ctx, notFound('节点不存在'))
      if (int(body.row_version) && body.row_version !== n.row_version) return reply(ctx, conflict(n))
      n.serving_status = 'retired'
      n.deleted = true
      n.name = `${n.name}#deleted-${mockNow()}`
      ctx.send(200, { deleted: true })
    },
    // R108 / R113：一步上线，照 node/service 的 ActivateNode：幂等 node_activate；
    // 判断顺序同 Go——版本号非法 422、节点不存在 404、已是 active 回 200 不改动（先于版本号）、版本冲突 409、
    // retired 409、未绑服务器 409、协议就绪、服务器不存在、节点身份、服务器状态；服务器跟着进 ready；warnings 没有提示时不出现
    'POST /v1/nodes/:id/activate': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('node_activate', () => {
        const extra = Object.keys(body).find((k) => k !== 'row_version')
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        if (!(typeof body.row_version === 'number' && body.row_version > 0)) return invalid({ row_version: '必须提供正整数版本号' })
        const n = findNode(ctx.params.id)
        if (!n) return notFound('节点不存在')
        if (n.serving_status === 'active') return { status: 200, body: adminNode(n, activationWarnings(n)) }
        if (body.row_version !== n.row_version) return conflict(n)
        if (n.serving_status === 'retired') return err(409, 'conflict', '节点已退役，不能上线')
        const refusal = activateRefusal(n)
        if (refusal) return err(409, 'conflict', refusal, refusal === UNBOUND_ACTIVATE || refusal === SERVER_NOT_ENROLLED ? { server_id: refusal } : undefined)
        applyActivate(n)
        return { status: 200, body: adminNode(n, activationWarnings(n)) }
      })
    },

    'POST /v1/nodes/:id/revoke-identity': (ctx) => {
      const n = findNode(ctx.params.id)
      if (!n) return reply(ctx, notFound())
      // 照 Go RevokeNodeIdentity：没绑服务器、服务器没有有效身份都是 409
      if (!n.server_id) return reply(ctx, err(409, 'conflict', '节点还没放到服务器上，没有接入身份'))
      const srv = serverById(n.server_id)
      if (!srv || !revokeServerIdentity(srv, '后台吊销')) {
        return reply(ctx, err(409, 'conflict', '这台服务器没有有效的接入身份'))
      }
      ctx.send(200, { ok: true })
    },
    'GET /v1/nodes/:id/metrics': (ctx) => {
      const n = findNode(ctx.params.id)
      if (!n) return reply(ctx, notFound('节点不存在'))
      const mParam = Number(ctx.query.get('minutes'))
      const minutes = Number.isInteger(mParam) && mParam >= 1 && mParam <= 1440 ? mParam : 60
      const srv = serverById(n.server_id)
      if (!srv || !srv.last_heartbeat_at || !srv.probe) return ctx.send(200, { points: [], latest: null })
      const now = mockNow()
      const end = Date.parse(srv.last_heartbeat_at)
      const start = now - minutes * 60_000
      const timestamps: number[] = []
      for (let t = end; t >= start; t -= 600_000) {
        timestamps.push(t)
      }
      timestamps.reverse()
      if (timestamps.length === 0) return ctx.send(200, { points: [], latest: null })
      const totalOnline = store
        .filter((x) => !x.deleted && x.server_id === srv.id && x.serving_status === 'active')
        .reduce((sum, x) => sum + x.online_users, 0)
      const scale = totalOnline / 400 || 0.05
      const points = timestamps.map((at, idx) => {
        const wave = 0.5 + 0.5 * Math.sin(((at / 3600_000) % 24) / 3.8)
        const isLast = idx === timestamps.length - 1
        return {
          at: new Date(at).toISOString(),
          cpu_percent: isLast ? srv.probe!.cpu_bp / 100 : Math.round(20 + 50 * wave * scale),
          mem_percent: 55,
          load1: 0.8,
          rx_speed: Math.round(40e6 * wave * scale),
          tx_speed: Math.round(8e6 * wave * scale),
          tcp_conns: Math.round(900 * wave * scale),
        }
      })
      const lastPoint = points.at(-1)!
      ctx.send(200, {
        points,
        latest: {
          cpu_percent: srv.probe.cpu_bp / 100,
          mem_used_mb: srv.probe.mem_used_mb,
          mem_total_mb: srv.probe.mem_total_mb,
          disk_used_gb: srv.probe.disk_used_gb,
          disk_total_gb: srv.probe.disk_total_gb,
          load1: 0.8,
          load5: 0.7,
          load15: 0.6,
          tcp_conns: lastPoint.tcp_conns,
          uptime_sec: 86400 * 12,
          rx_total: 9e12,
          tx_total: 2e12,
        },
      })
    },
    'GET /v1/nodes/:id/routing': (ctx) => {
      const n = findNode(ctx.params.id)
      if (!n) return reply(ctx, notFound('节点不存在'))
      ctx.send(200, { row_version: n.row_version, groups: groupRefsOfNode(n.id), ...n.routing })
    },
    'PUT /v1/nodes/:id/routing': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const n = findNode(ctx.params.id)
      if (!n) return reply(ctx, notFound('节点不存在'))
      if (body.row_version !== n.row_version) return reply(ctx, conflict(n))
      const outbounds = (Array.isArray(body.outbounds) ? body.outbounds : []) as Array<{ tag: string; type: string; settings?: unknown }>
      const routes = (Array.isArray(body.routes) ? body.routes : []) as Json[]
      // 规则可以指向全局与所在路由组的出站（routing_refs.go 的 visibleOutboundTagsTx）
      const bad = validateRouting(outbounds, routes, visibleTagsForNode(n.id))
      if (bad) return reply(ctx, bad)
      n.routing = { outbounds: outbounds.map((o) => ({ tag: o.tag, type: o.type, settings: o.settings ?? {} })), routes: routes.map(storedRoute) }
      touch(n)
      ctx.send(200, { ok: true, row_version: n.row_version })
    },
    'GET /v1/nodes/:id/identity': (ctx) => {
      if (!UUID.test(ctx.params.id!)) return reply(ctx, notFound('节点不存在'))
      const n = findNode(ctx.params.id)
      if (!n) return reply(ctx, notFound('节点不存在'))
      // 照 Go NodeIdentity：没绑服务器回空视图（无身份、0 个令牌），身份与令牌都是服务器级的
      ctx.send(200, identityView(serverById(n.server_id)))
    },
  },
}

// ---------------------------------------------------------------------------
// 仪表盘 / 总览：节点统计（对照 node/repo/report_reads.go）
// ---------------------------------------------------------------------------

const nodeDisplayName = (n: Node) => n.display_name || n.name

/** 照 Go ReportNodeCounts：未删除且在役节点数；online 为心跳未超时的在役节点 */
export function reportNodeCounts(): { total: number; online: number; online_users: number } {
  const active = store.filter((n) => !n.deleted && n.serving_status === 'active')
  const live = active.filter((n) => !heartbeatStale(hbOf(n)))
  return { total: active.length, online: live.length, online_users: live.reduce((sum, n) => sum + n.online_users, 0) }
}

/** 照 Go OfflineNodes：在役且心跳超时，按心跳升序（无心跳排最后）、同序按 id */
export function offlineNodes(limit: number): {
  count: number
  sample: Array<{ id: string; name: string }>
  longest_offline_seconds: number | null
} {
  const rows = store
    .filter((n) => !n.deleted && n.serving_status === 'active' && heartbeatStale(hbOf(n)))
    .sort((a, b) => {
      const ha = hbOf(a)
      const hb = hbOf(b)
      if (!ha && !hb) return a.id.localeCompare(b.id)
      if (!ha) return 1
      if (!hb) return -1
      const cmp = ha.localeCompare(hb)
      return cmp !== 0 ? cmp : a.id.localeCompare(b.id)
    })
  let longest: number | null = null
  const withHb = rows.map((n) => hbOf(n)).filter((t): t is string => t !== null)
  if (withHb.length > 0) {
    const earliest = withHb.reduce((min, t) => (t < min ? t : min))
    longest = Math.floor((mockNow() - new Date(earliest).getTime()) / 1000)
  }
  return {
    count: rows.length,
    sample: rows.slice(0, limit).map((n) => ({ id: n.id, name: nodeDisplayName(n) })),
    longest_offline_seconds: rows.length === 0 ? null : longest,
  }
}

/** 照 Go CertAttentionNodes：需关注的证书汇总（未删除） */
export function certAttentionSummary(limit: number): {
  count: number
  failing: number
  expiring: number
  sample: Array<{ id: string; name: string }>
} {
  const rows = store.filter((n) => !n.deleted && certAttention(n))
  const failing = rows.filter((n) => n.cert!.error_code !== null).length
  const expiring = rows.filter((n) => certExpiring(n)).length
  const sorted = [...rows].sort((a, b) => {
    const na = a.cert!.not_after
    const nb = b.cert!.not_after
    if (na === null && nb === null) return a.id.localeCompare(b.id)
    if (na === null) return -1
    if (nb === null) return 1
    const cmp = na.localeCompare(nb)
    return cmp !== 0 ? cmp : a.id.localeCompare(b.id)
  })
  return {
    count: rows.length,
    failing,
    expiring,
    sample: sorted.slice(0, limit).map((n) => ({ id: n.id, name: nodeDisplayName(n) })),
  }
}

/** 未删除且 24h 流量 > 0，按 traffic_bytes_24h 降序 */
export function nodeTrafficRows(): Array<{ node_id: string; name: string; display_name: string | null; country_code: string | null; bytes_24h: number }> {
  return store
    .filter((n) => !n.deleted && n.traffic_bytes_24h > 0)
    .sort((a, b) => b.traffic_bytes_24h - a.traffic_bytes_24h)
    .map((n) => ({ node_id: n.id, name: n.name, display_name: n.display_name, country_code: n.country_code, bytes_24h: n.traffic_bytes_24h }))
}
