// 节点基本信息表单：新建体与 PATCH 差量（12-07 从 logic.ts 拆出，只搬不改）

import type { NodeDetail, ProtocolSchema } from './schemas'
import { clearableSecret, fieldVisible, toProtocolConfig, visibleFields } from './protocol-form'
import type { FormValues, ProtocolField } from './protocol-form'
import { sameIds } from './routing'

// ---------------------------------------------------------------------------
// 基本信息：新建体与 PATCH 差量
// ---------------------------------------------------------------------------
export interface BasicForm {
  name: string
  displayName: string
  serverId: string
  poolIds: string[]
  nodeType: string
  host: string
  port: string
  rate: string
  country: string
}

/** 权限组必填的说明：选择框的提示与校验文案同一句 */
export const NO_POOL_HINT = '至少选一个权限组：不在任何权限组里的节点不服务任何用户'

/** 节点所属权限组的名字，用「、」连起来；没有返回 null */
export function poolNamesText(pools: readonly { name: string }[]): string | null {
  return pools.length === 0 ? null : pools.map((p) => p.name).join('、')
}

export const emptyBasic = (): BasicForm => ({ name: '', displayName: '', serverId: '', poolIds: [], nodeType: '', host: '', port: '443', rate: '1', country: '' })

/** 新建向导第 2 步：这些键的校验错误落在「连接信息」 */
export const BASIC_STEP_KEYS = ['name', 'country_code', 'server_host', 'server_port', 'server_id', 'pool_ids', 'capacity_nodes'] as const

export function basicFromRow(n: NodeDetail): BasicForm {
  return {
    name: n.name,
    displayName: n.display_name ?? '',
    serverId: n.server_id ?? '',
    poolIds: n.pools.map((p) => p.id),
    nodeType: n.node_type ?? '',
    host: n.server_host ?? '',
    port: n.server_port ? String(n.server_port) : '',
    rate: String(n.traffic_rate),
    country: n.country_code ?? '',
  }
}

/** live = 节点在役，地址必填 */
export function validateBasic(b: BasicForm, creating: boolean, live = false): Record<string, string> {
  const e: Record<string, string> = {}
  if (!b.name.trim()) e.name = '必填'
  else if ([...b.name.trim()].length > 120) e.name = '不超过 120 字'
  // 新建必须选权限组（R104）；编辑时权限组在详情『访问』里单独改，协议表单不再校验它
  if (creating && b.poolIds.length === 0) e.pool_ids = NO_POOL_HINT
  if (creating && !b.nodeType) e.node_type = '选择协议'
  if (live && !b.host.trim()) e.server_host = '必填：在役节点要有对外地址'
  const portTrim = b.port.trim()
  if (portTrim === '') {
    if (b.serverId) e.server_port = '选了服务器就要填端口（1–65535）'
  } else {
    const port = Number(portTrim)
    if (!Number.isInteger(port) || port < 1 || port > 65535) e.server_port = '1–65535'
  }
  const rate = Number(b.rate)
  if (!(rate > 0)) e.traffic_rate = '倍率必须大于 0'
  if (creating && !b.country.trim()) e.country_code = '请选择地区'
  else if (b.country && !/^[A-Za-z]{2}$/.test(b.country.trim())) e.country_code = '两位字母国家代码，如 HK'
  return e
}

export function createBody(b: BasicForm, config: Record<string, unknown>): Record<string, unknown> {
  return {
    name: b.name.trim(),
    node_type: b.nodeType,
    server_host: b.host.trim(),
    protocol_config: config,
    traffic_rate: Number(b.rate),
    ...(b.serverId ? { server_id: b.serverId } : {}),
    ...(b.port.trim() ? { server_port: Number(b.port) } : {}),
    ...(b.poolIds.length > 0 ? { pool_ids: b.poolIds } : {}),
    ...(b.displayName.trim() ? { display_name: b.displayName.trim() } : {}),
    ...(b.country.trim() ? { country_code: b.country.trim().toUpperCase() } : {}),
  }
}

/**
 * PATCH 差量：省略 = 不改。protocol_config 只在协议字段真的改了（或换了协议）才带：
 * 它是整体替换，普通键缺席就是删除；敏感键缺席由后端补回（R106），所以没动的敏感字段不带键即可。
 */
export function patchBody(row: NodeDetail, b: BasicForm, protocol: { changed: boolean; config: Record<string, unknown> }): Record<string, unknown> {
  const before = basicFromRow(row)
  const body: Record<string, unknown> = { row_version: row.row_version }
  if (b.name.trim() !== before.name) body.name = b.name.trim()
  if (b.displayName.trim() !== before.displayName) body.display_name = b.displayName.trim()
  if (!sameIds(b.poolIds, before.poolIds)) body.pool_ids = b.poolIds
  if (b.nodeType !== before.nodeType) body.node_type = b.nodeType
  if (b.host.trim() !== before.host) body.server_host = b.host.trim()
  if (b.port.trim() !== '' && b.port !== before.port) body.server_port = Number(b.port)
  if (Number(b.rate) !== row.traffic_rate) body.traffic_rate = Number(b.rate)
  if (b.country.trim().toUpperCase() !== before.country) body.country_code = b.country.trim() ? b.country.trim().toUpperCase() : null
  if (protocol.changed || b.nodeType !== before.nodeType) body.protocol_config = protocol.config
  return body
}

/** 协议是否改动：两次 toProtocolConfig 结果不同，或可见敏感字段有非空值，或要清空敏感字段 */
export function protocolChanged(
  fields: readonly ProtocolField[],
  initial: FormValues,
  current: FormValues,
  cleared: ReadonlySet<string> = new Set(),
  types?: ProtocolSchema['property_types'],
): boolean {
  if (cleared.size > 0) return true
  if (fields.some((f) => fieldVisible(f, current) && f.sensitive && (current[f.path] ?? '').trim() !== '')) return true
  const a = JSON.stringify(toProtocolConfig(fields, initial, types).config)
  const b = JSON.stringify(toProtocolConfig(fields, current, types).config)
  return a !== b
}

/** 这次保存会显式清空的敏感字段（留空且点了「清空」的），保存前要确认；只看当前可见字段 */
export const clearedSecrets = (fields: readonly ProtocolField[], current: FormValues, cleared: ReadonlySet<string>) =>
  visibleFields(fields, current)
    .filter((f) => clearableSecret(f) && cleared.has(f.path) && !(current[f.path] ?? '').trim())
    .map((f) => f.path)
