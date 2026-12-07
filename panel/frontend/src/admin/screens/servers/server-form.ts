// 服务器表单：新建只需名称（其余接入后由 agent 回填），编辑是后端可改字段全集（12-07 从 nodes/infra.ts 拆出，只搬不改）

import type { Server } from '../nodes/schemas'

// ---------------------------------------------------------------------------
// 服务器表单：新建只需名称（其余接入后由 agent 回填），编辑是后端可改字段全集
// ---------------------------------------------------------------------------
export interface ServerForm {
  name: string
  region: string
  hostname: string
  ddnsHost: string
  publicIpv4: string
  publicIpv6: string
  privateIpv4: string
  architecture: string
  osName: string
  capacity: string
  notes: string
}

/** 表单键 → 请求字段；除 name、capacity 外都是可清空的文本（"" = 清空） */
const TEXT_FIELDS = [
  ['region', 'region', 64],
  ['hostname', 'hostname', 253],
  ['ddnsHost', 'ddns_host', 253],
  ['publicIpv4', 'public_ipv4', 0],
  ['publicIpv6', 'public_ipv6', 0],
  ['privateIpv4', 'private_ipv4', 0],
  ['architecture', 'architecture', 32],
  ['osName', 'os_name', 120],
  ['notes', 'notes', 2000],
] as const satisfies ReadonlyArray<readonly [keyof ServerForm, string, number]>

export const emptyServerForm = (): ServerForm => ({ name: '', region: '', hostname: '', ddnsHost: '', publicIpv4: '', publicIpv6: '', privateIpv4: '', architecture: '', osName: '', capacity: '32', notes: '' })

export function serverFormFrom(s: Server): ServerForm {
  return {
    name: s.name,
    // 地区照旧是一个文本框：编辑时预填「代码 城市」，保存时后端重新识别
    region: [s.region_code, s.city].filter(Boolean).join(' '),
    hostname: s.hostname ?? '',
    ddnsHost: s.ddns_host ?? '',
    publicIpv4: s.public_ipv4 ?? '',
    publicIpv6: s.public_ipv6 ?? '',
    privateIpv4: s.private_ipv4 ?? '',
    architecture: s.architecture ?? '',
    osName: s.os_name ?? '',
    capacity: String(s.capacity_nodes),
    notes: s.notes ?? '',
  }
}

const IPV4 = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/

/** 与迁移 00104 的 CHECK 同口径：至少两段的域名 */
const DDNS = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?(.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/

function isIpv6(v: string): boolean {
  if (!v.includes(':') || IPV4.test(v)) return false
  try {
    return new URL(`http://[${v}]/`).hostname.length > 2
  } catch {
    return false
  }
}

/** 与 validateServerFields / validateServerTextLimits 同口径；错误键用请求字段名，422 的 fields 可直接落回 */
export function validateServerForm(f: ServerForm): Record<string, string> {
  const errors: Record<string, string> = {}
  const name = f.name.trim()
  if (!name || [...name].length > 120) errors.name = '名称必须为 1 到 120 个字符'
  for (const [key, field, limit] of TEXT_FIELDS) {
    const v = f[key].trim()
    if (limit && [...v].length > limit) errors[field] = `内容过长，最多允许 ${limit} 个字符`
  }
  const ddns = f.ddnsHost.trim().toLowerCase()
  if (ddns && !DDNS.test(ddns)) errors.ddns_host = '填完整的域名，例如 home.example.com'
  if (f.publicIpv4.trim() && !IPV4.test(f.publicIpv4.trim())) errors.public_ipv4 = 'IP 地址格式不正确'
  if (f.privateIpv4.trim() && !IPV4.test(f.privateIpv4.trim())) errors.private_ipv4 = 'IP 地址格式不正确'
  if (f.publicIpv6.trim() && !isIpv6(f.publicIpv6.trim())) errors.public_ipv6 = 'IP 地址格式不正确'
  if (!/^\d+$/.test(f.capacity.trim()) || Number(f.capacity) <= 0) errors.capacity_nodes = '必须大于 0'
  return errors
}

/** POST v1/servers：只带填了的字段（DisallowUnknownFields，字段集与 CreateServerInput 一致） */
export function createServerBody(f: ServerForm): Record<string, unknown> {
  const body: Record<string, unknown> = { name: f.name.trim(), capacity_nodes: Number(f.capacity) }
  for (const [key, field] of TEXT_FIELDS) {
    const v = f[key].trim()
    if (v) body[field] = v
  }
  return body
}

/** PATCH v1/servers/{id}：只带改了的字段；省略 = 不改，"" = 清空，name 不能清空。没改动返回 null */
export function patchServerBody(s: Server, f: ServerForm): Record<string, unknown> | null {
  const before = serverFormFrom(s)
  const body: Record<string, unknown> = {}
  if (f.name.trim() !== before.name) body.name = f.name.trim()
  for (const [key, field] of TEXT_FIELDS) if (f[key].trim() !== before[key].trim()) body[field] = f[key].trim()
  if (Number(f.capacity) !== s.capacity_nodes) body.capacity_nodes = Number(f.capacity)
  return Object.keys(body).length ? { row_version: s.row_version, ...body } : null
}

/** 409「服务器容量不能低于当前节点占用」的 fields.capacity_nodes = "minimum=N" */
export function capacityMinimum(fields: Readonly<Record<string, string>>): number | null {
  const m = /^minimum=(\d+)$/.exec(fields.capacity_nodes ?? '')
  return m ? Number(m[1]) : null
}
