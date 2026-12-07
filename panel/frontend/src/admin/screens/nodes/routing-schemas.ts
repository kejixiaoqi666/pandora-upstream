// 路由的 zod schema：出站与规则、节点与全局路由、路由组与生效预览、保存回执（12-07 从 schemas.ts 拆出，只搬不改）

import { z } from 'zod'
import { iso, list, uuid } from './schemas'

const outboundSchema = z.object({ tag: z.string(), type: z.string(), settings: z.unknown() })

const routeSchema = z.object({
  priority: z.number(),
  matcher: z.record(z.string(), z.unknown()),
  outbound_tag: z.string(),
  enabled: z.boolean(),
  note: z.string(),
  /** 审计名（分流规则审计），空 = 不审计 */
  audit: z.string(),
})

export type Outbound = z.output<typeof outboundSchema>

export type Route = z.output<typeof routeSchema>

/** 节点所在的路由组（00096），按生效顺序（sort_order 小的先） */
const routeGroupRefSchema = z.object({ id: uuid, name: z.string(), sort_order: z.number() })

export type RouteGroupRef = z.output<typeof routeGroupRefSchema>

export const nodeRoutingSchema = z.object({ row_version: z.number(), groups: list(routeGroupRefSchema), outbounds: list(outboundSchema), routes: list(routeSchema) })

export type NodeRouting = z.output<typeof nodeRoutingSchema>

export const globalRoutingSchema = z.object({ revision: z.string(), outbounds: list(outboundSchema), routes: list(routeSchema), online_nodes: z.number() })

export type GlobalRouting = z.output<typeof globalRoutingSchema>

// ---------------------------------------------------------------------------
// 路由组（00096）：GET v1/route-groups、组内路由、节点生效预览
// ---------------------------------------------------------------------------
export const routeGroupSchema = z.object({
  id: uuid,
  name: z.string(),
  description: z.string(),
  sort_order: z.number(),
  row_version: z.number(),
  outbound_count: z.number(),
  rule_count: z.number(),
  members: z.array(z.object({ id: uuid, name: z.string() })),
  created_at: iso,
  updated_at: iso,
})

export type RouteGroup = z.output<typeof routeGroupSchema>

export const routeGroupsResponse = z.object({ groups: z.array(routeGroupSchema) })

/** 路由组规则多一个只读的规则键（00182，链式组落地勾选规则用；保存时不发） */
const groupRouteSchema = routeSchema.extend({ key: z.string().optional() })

export const groupRoutingSchema = z.object({ row_version: z.number(), outbounds: list(outboundSchema), routes: list(groupRouteSchema) })

export type GroupRouting = z.output<typeof groupRoutingSchema>

/** 生效出站 / 规则的来源层；group_id / group_name 只在 scope = group 时出现（omitempty） */
const routingSourceSchema = z.object({ scope: z.enum(['node', 'group', 'global']), group_id: uuid.optional(), group_name: z.string().optional() })

export type RoutingSource = z.output<typeof routingSourceSchema>

export const effectiveRoutingSchema = z.object({
  groups: z.array(routeGroupRefSchema),
  outbounds: z.array(z.object({ tag: z.string(), type: z.string(), settings: z.unknown(), source: routingSourceSchema })),
  routes: z.array(z.object({ matcher: z.record(z.string(), z.unknown()), outbound: z.string(), source: routingSourceSchema, audit: z.string() })),
})

export const routingSaved = z.object({ ok: z.literal(true), row_version: z.number() })

export const globalRoutingSaved = z.object({ ok: z.literal(true), revision: z.string(), affected_nodes: z.number() })

export const routeGroupUpdated = z.object({ group: routeGroupSchema, affected_nodes: z.number() })

export const groupRoutingSaved = z.object({ ok: z.literal(true), row_version: z.number(), affected_nodes: z.number() })

export const routeGroupDeleted = z.object({ deleted: z.literal(true), affected_nodes: z.number() })
