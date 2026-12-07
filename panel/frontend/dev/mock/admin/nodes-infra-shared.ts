// 后台假后端「服务器与权限组」共用的小工具（从 nodes-infra.ts 拆出）

import { createHash } from 'node:crypto'
import type { Json, MockContext, MockResult } from '../types.ts'
import { mockNow } from '../clock.ts'

// ---------------------------------------------------------------------------
// 工具
// ---------------------------------------------------------------------------
export const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })

export const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)

export const notFound = () => err(404, 'not_found', '资源不存在或无权访问')

export const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)

export const text = (v: unknown) => (typeof v === 'string' ? v : '')

export const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

export const ago = (sec: number) => new Date(mockNow() - sec * 1000).toISOString()

export const unknownField = (body: Json, allowed: readonly string[]) => Object.keys(body).find((k) => !allowed.includes(k)) ?? null

export const tooLong = (v: string, n: number) => [...v.trim()].length > n

/** 规则指向内置 direct / block：去空白、不分大小写（routing_admin.go 的 isBuiltinOutbound） */
export const isBuiltin = (v: unknown) => ['direct', 'block'].includes(text(v).trim().toLowerCase())

/** 内置出站引用的规范小写，自定义出站原样（routing_merge.go 的 canonicalRouteTag）：后端只在保存时用（routing_admin.go），下发原样用已规范的值 */
export const canonicalTag = (v: unknown) => (isBuiltin(v) ? text(v).trim().toLowerCase() : text(v))

/** 审计名最长字符数（Go accesssvc.MaxAuditNameLen） */
export const MAX_AUDIT_NAME = 32

/** 审计名登记（access 的 audit_names）：不分大小写唯一，沿用先登记的写法 */
const auditNames: string[] = []

/** 保存时把规则上的审计名换成登记的写法（Go resolveAudit）：去首尾空白，空串为不审计 */
function registerAudit(v: unknown): string {
  const name = text(v).trim()
  if (!name) return ''
  const hit = auditNames.find((n) => n.toLowerCase() === name.toLowerCase())
  if (hit) return hit
  auditNames.push(name)
  return name
}

/** 存一条规则（全局、节点私有、路由组共用）：内置出站规范成小写，审计名经登记 */
export const storedRoute = (r: Json, i: number): Json => ({
  priority: Number(r.priority) || (i + 1) * 10,
  matcher: (r.matcher as Json) ?? {},
  outbound_tag: canonicalTag(r.outbound_tag),
  enabled: r.enabled === true,
  note: text(r.note),
  audit: registerAudit(r.audit),
})

/** 审计名不合规（超长、控制字符；Go accesssvc.CleanAuditName） */
export const badAudit = (v: unknown) => {
  const name = text(v).trim()
  return [...name].length > MAX_AUDIT_NAME || [...name].some((c) => c.charCodeAt(0) < 0x20 || c.charCodeAt(0) === 0x7f)
}

/** 请求没带体（DELETE 空体）：httpx.DecodeJSON 对空体回 400，而 ctx.body() 把空体读成 {}，只能看头 */
export const emptyBody = (ctx: MockContext) => {
  const h = ctx.req.headers
  return h['content-length'] === '0' || (h['content-length'] === undefined && h['transfer-encoding'] === undefined)
}

export const IPV4 = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/

export const MOCK_CA_SHA256 = 'sha256:' + createHash('sha256').update('pandora-mock-node-ca').digest('hex')

/**
 * 心跳保活：60 秒内有心跳且 alive 的行每 10 秒刷新；心跳停在更早的（如种子里的新加坡机器）不会被拉回来。
 * alive 判断行此刻是否还该心跳（如已退役、身份已吊销就停）。定时器 unref，不拖住测试进程退出
 */
export function keepAlive<T extends { last_heartbeat_at: string | null }>(rows: readonly T[], alive: (row: T) => boolean = () => true): void {
  setInterval(() => rows.forEach((r) => r.last_heartbeat_at && mockNow() - new Date(r.last_heartbeat_at).getTime() < 60_000 && alive(r) && (r.last_heartbeat_at = ago(5))), 10_000).unref()
}

/** nodes.ts 的节点存储里服务器与权限组逻辑要读写的字段（结构类型，nodes.ts 的 Node 满足它） */
export interface InfraNode {
  id: string
  node_no: number
  name: string
  display_name: string | null
  deleted: boolean
  serving_status: string
  server_id: string | null
  pool_ids: string[]
  node_type: string | null
  server_host: string | null
  server_port: number | null
  traffic_rate: number
  sort_order: number
  created_at: string
  updated_at: string
  routing: { outbounds: Array<{ tag: string; type: string; settings: unknown }>; routes: Json[] }
  row_version: number
}

/** 路由组假接口要推进成员节点的行版本（route-groups.ts），nodes.ts 的 Node 满足它 */
export type RoutedNode = InfraNode & { row_version: number }
