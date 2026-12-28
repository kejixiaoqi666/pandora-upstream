// 路由：出站行的地址列（取 server 与端口）、路由规则行、出站行、路由组表单与生效来源文案（12-07 规则、出站与路由组从 logic.ts 并进来，只搬不改）

import { EMPTY_VALUE } from '../../../core/format'
import { proxySettingsError } from './outbound-proxy'
import type { Route, RoutingSource } from './routing-schemas'

/** 端口：server_port 优先，缺了退回 port；数字或数字字符串才算 */
function outboundPort(settings: Record<string, unknown>): number | string | null {
  for (const key of ['server_port', 'port']) {
    const v = settings[key]
    if (typeof v === 'number' && Number.isFinite(v)) return v
    if (typeof v === 'string' && v.trim() !== '' && Number.isFinite(Number(v))) return v
  }
  return null
}

/**
 * 出站的地址列：settings 里的 server 与 server_port（缺 server_port 时退回 port）；没有 server 时返回 '—'。
 * settings 不是对象（含 JSON 解析失败后传进来的非对象值）→ '—'；IPv6（含冒号）写成 [server]:port
 */
export function outboundAddress(settings: unknown): string {
  if (!settings || typeof settings !== 'object' || Array.isArray(settings)) return EMPTY_VALUE
  const server = (settings as Record<string, unknown>).server
  if (typeof server !== 'string' || server.trim() === '') return EMPTY_VALUE
  const port = outboundPort(settings as Record<string, unknown>)
  const host = server.includes(':') ? `[${server}]` : server
  return port === null ? host : `${host}:${port}`
}

// ---------------------------------------------------------------------------
// 路由规则行（D-D-1：下拉只放后端支持的匹配类型）
// ---------------------------------------------------------------------------
export const MATCH_KINDS = [
  ['domain_suffix', '域名后缀'],
  ['ip_cidr', 'IP 段'],
  ['geoip', '国家/地区'],
  ['geosite', '域名分类'],
  ['app_protocol', '应用层协议'],
  ['fallback', '兜底（全部）'],
] as const

export type MatchKind = (typeof MATCH_KINDS)[number][0]

/** matcher 的别名键归一到下拉值（只认可编辑的几种；其余走只读的旧类型） */
const ALIASES: Readonly<Record<string, MatchKind>> = {
  domain_suffix: 'domain_suffix',
  domain_suffixes: 'domain_suffix',
  ip: 'ip_cidr',
  ip_cidr: 'ip_cidr',
  ip_cidrs: 'ip_cidr',
  geoip: 'geoip',
  geosite: 'geosite',
  app_protocol: 'app_protocol',
}

/** 匹配值输入框的提示：国家/地区、域名分类与应用层协议给例子或可选值 */
export const MATCH_PLACEHOLDERS: Readonly<Partial<Record<MatchKind, string>>> = {
  // 按目标 IP 判断；目标是域名时新版节点按需解析后再比（pdnd-kernel-route 规则文件「分流规则匹配」一节）
  geoip: '按目标 IP：如 CN, US；内网填 private',
  geosite: 'v2fly 分类名，如 google, cn',
  app_protocol: 'tls、http、quic、bittorrent',
}

const GEOSITE_TOKEN = /^[a-z0-9!._-]{1,64}$/

/** 「应用层协议」可填的值：节点端按需嗅探认得的协议，与 Go appProtocols 同口径 */
const APP_PROTOCOLS: readonly string[] = ['tls', 'http', 'quic', 'bittorrent']

/**
 * 国家/地区、域名分类与应用层协议的值：存小写；格式与 Go validGeoIPValue / validGeoSiteValue / appProtocols 同口径
 * （两位字母代码或 private；分类名可带一个 @属性，各 1–64 个字母、数字或 - ! . _；协议只收 APP_PROTOCOLS）。不合格返回错误文案
 */
function matchValueError(kind: MatchKind, v: string): string {
  if (kind === 'geoip') return v === 'private' || /^[a-z]{2}$/.test(v) ? '' : `国家/地区填两位代码（如 CN、US）或 private：${v}`
  if (kind === 'geosite') {
    const [name = '', attr, extra] = v.split('@')
    return extra === undefined && GEOSITE_TOKEN.test(name) && (attr === undefined || GEOSITE_TOKEN.test(attr)) ? '' : `域名分类填 v2fly 域名表的分类名（如 google、cn），可带一个 @属性：${v}`
  }
  if (kind === 'app_protocol') return APP_PROTOCOLS.includes(v) ? '' : `应用层协议填 ${APP_PROTOCOLS.join('、')}：${v}`
  return ''
}

/** 不再提供新建的旧匹配类型：库里已有的规则只读显示、原样保存 */
const LEGACY_LABELS: Readonly<Record<string, string>> = {
  domain: '域名',
  domains: '域名',
  port: '端口',
  ports: '端口',
  network: '网络',
  networks: '网络',
  source: '来源 IP 段',
  source_ip_cidr: '来源 IP 段',
  source_cidrs: '来源 IP 段',
  source_port: '来源端口',
  source_ports: '来源端口',
}

export interface RuleRow {
  kind: MatchKind
  value: string
  outbound: string
  /** 界面不编辑启用与备注，保存时原样带回 */
  enabled: boolean
  note: string
  /** 审计名：填了节点就按订阅统计命中这条规则的次数（不记访问内容），空 = 不审计 */
  audit: string
  /** 旧匹配类型（或多个匹配键）：matcher 原样保存，界面只读显示 label 与 value */
  legacy?: { label: string; value: string; matcher: Record<string, unknown> }
}

const listText = (raw: unknown) => (Array.isArray(raw) ? raw : [raw]).map(String).join(', ')

export function routeToRow(r: Route): RuleRow {
  const entries = Object.entries(r.matcher)
  const base = { outbound: r.outbound_tag, enabled: r.enabled, note: r.note, audit: r.audit }
  if (entries.length === 0) return { ...base, kind: 'fallback', value: '' }
  const [key, raw] = entries[0]!
  const kind = ALIASES[key]
  if (entries.length === 1 && kind) return { ...base, kind, value: listText(raw) }
  return {
    ...base,
    kind: 'domain_suffix',
    value: '',
    legacy: {
      label: entries.map(([k]) => LEGACY_LABELS[k] ?? MATCH_KINDS.find(([m]) => m === ALIASES[k])?.[1] ?? k).join(' + '),
      value: entries.map(([, v]) => listText(v)).join('；'),
      matcher: r.matcher,
    },
  }
}

/** 新加的一条规则：域名后缀走直连 */
export const newRule = (): RuleRow => ({ kind: 'domain_suffix', value: '', outbound: 'direct', enabled: true, note: '', audit: '' })

/** 审计名最长字符数，与 Go accesssvc.MaxAuditNameLen 一致 */
export const MAX_AUDIT_NAME = 32

/** 审计名的错误（与 Go accesssvc.CleanAuditName 一致：去首尾空白后不超过 32 个字符、不含控制字符），没错为 null */
export function auditNameError(raw: string): string | null {
  const name = raw.trim()
  if ([...name].length > MAX_AUDIT_NAME) return `审计名最多 ${MAX_AUDIT_NAME} 个字符`
  if ([...name].some((c) => c.charCodeAt(0) < 0x20 || c.charCodeAt(0) === 0x7f)) return '审计名不能含控制字符'
  return null
}

/** 规则行 → PUT 的 routes；优先级按序号 ×10；错误以序号为键。旧类型的 matcher 原样带回 */
export function rowsToRoutes(rows: readonly RuleRow[]): { routes: Array<Record<string, unknown>>; errors: Record<number, string> } {
  const errors: Record<number, string> = {}
  const routes = rows.map((r, i) => {
    let matcher: Record<string, unknown> = {}
    if (r.legacy) matcher = r.legacy.matcher
    else if (r.kind !== 'fallback') {
      let parts = r.value
        .split(/[,，\s]+/)
        .map((s) => s.trim())
        .filter(Boolean)
      if (!parts.length) errors[i] = '填匹配值'
      if (r.kind === 'geoip' || r.kind === 'geosite' || r.kind === 'app_protocol') {
        parts = parts.map((p) => p.toLowerCase())
        for (const p of parts) {
          const bad = matchValueError(r.kind, p)
          if (bad) errors[i] ??= bad
        }
      }
      matcher = { [r.kind]: parts }
    }
    if (!r.outbound) errors[i] ??= '选择出站'
    const auditErr = auditNameError(r.audit)
    if (auditErr) errors[i] ??= auditErr
    return { priority: (i + 1) * 10, matcher, outbound_tag: r.outbound, enabled: r.enabled, note: r.note.trim(), audit: r.audit.trim() }
  })
  const lastEnabled = rows.map((r, i) => (r.enabled ? i : -1)).filter((i) => i >= 0)
  rows.forEach((r, i) => {
    if (r.enabled && !r.legacy && r.kind === 'fallback' && i !== lastEnabled[lastEnabled.length - 1]) errors[i] ??= '兜底规则必须是最后一条启用的规则'
  })
  return { routes, errors }
}

/** 加一条规则：末尾是兜底时插到兜底之前（设计稿「规则已添加（兜底规则之前）」），否则追加 */
export function insertRule(rows: readonly RuleRow[], row: RuleRow): RuleRow[] {
  const last = rows[rows.length - 1]
  return last?.kind === 'fallback' ? [...rows.slice(0, -1), row, last] : [...rows, row]
}

// ---------------------------------------------------------------------------
// 出站行（单节点私有出站与全局出站共用；校验与 Go validateRoutingPayload 一致）
// ---------------------------------------------------------------------------
/** 可选的出站类型：只列节点端（pdnd/outbound）真能拨出去的，与 Go routingOutboundTypes 同口径；socks 即 SOCKS5，http 带 tls 即 HTTPS，group 是出站组 */
export const OUTBOUND_TYPES = ['socks', 'http', 'shadowsocks', 'direct', 'group'] as const

export interface OutboundRow {
  tag: string
  type: string
  /** settings 的 JSON 文本 */
  settings: string
}

/** 两份行差几处（发布条上的数）：改一行、加一行、删一行、只换了顺序都各算一处 */
export function changedRows<T>(before: readonly T[], after: readonly T[]): number {
  const was = before.map((r) => JSON.stringify(r))
  const now = after.map((r) => JSON.stringify(r))
  const left = [...was]
  let added = 0
  for (const r of now) {
    const i = left.indexOf(r)
    if (i < 0) added++
    else left.splice(i, 1)
  }
  return Math.max(added, left.length) || (was.some((r, i) => r !== now[i]) ? 1 : 0)
}

export const outboundToRow = (o: { tag: string; type: string; settings: unknown }): OutboundRow => ({ tag: o.tag, type: o.type, settings: JSON.stringify(o.settings ?? {}, null, 2) })

/** 出站行 → PUT 的 outbounds；tag 1–64 字、不占 direct / block、大小写不敏感不重复，settings 必须是 JSON 对象；错误以行号为键 */
export function rowsToOutbounds(rows: readonly OutboundRow[]): { outbounds: Array<{ tag: string; type: string; settings: unknown }>; errors: Record<number, string> } {
  const errors: Record<number, string> = {}
  const seen = new Set<string>()
  const outbounds = rows.map((o, i) => {
    const tag = o.tag.trim()
    const key = tag.toLowerCase()
    if (!tag || [...tag].length > 64) errors[i] = '标签 1–64 字'
    else if (key === 'direct' || key === 'block') errors[i] = '不能叫 direct 或 block'
    else if (seen.has(key)) errors[i] = '标签重复'
    seen.add(key)
    let settings: unknown = {}
    try {
      settings = o.settings.trim() ? JSON.parse(o.settings) : {}
    } catch {
      errors[i] ??= 'settings 不是合法的 JSON'
    }
    if (!settings || typeof settings !== 'object' || Array.isArray(settings)) errors[i] ??= 'settings 必须是 JSON 对象'
    else if (!(OUTBOUND_TYPES as readonly string[]).includes(o.type)) errors[i] ??= `节点端不支持 ${o.type}，只能用 socks、http、shadowsocks、direct、group`
    else {
      const bad = proxySettingsError(o.type, settings as Record<string, unknown>)
      if (bad) errors[i] ??= bad
    }
    return { tag, type: o.type, settings }
  })
  return { outbounds, errors }
}

/**
 * 指向某个出站的规则条数：删出站前先拦，免得保存时才 422。引用按 tag 原样精确比较，
 * 与后端 checkRouteRefs、下发和 pdnd 查表一致（出站 tag 存库前已去空白）
 */
export const rulesUsing = (rows: readonly RuleRow[], tag: string) => rows.filter((r) => r.outbound === tag.trim()).length

/** 出站改名时，把指向旧名的规则一起改过去（原样精确匹配） */
export function renameOutbound(rows: readonly RuleRow[], from: string, to: string): RuleRow[] {
  const key = from.trim()
  if (!key || key === to.trim()) return [...rows]
  return rows.map((r) => (r.outbound === key ? { ...r, outbound: to.trim() } : r))
}

/** 规则的简短文字（只读列表） */
export function ruleSummary(r: Route): string {
  const row = routeToRow(r)
  if (row.legacy) return `${row.legacy.label} ${row.legacy.value}`
  return row.kind === 'fallback' ? '兜底（全部）' : `${MATCH_KINDS.find(([k]) => k === row.kind)?.[1]} ${row.value}`
}

/** 勾选框用的一行短名：备注在前，内容只列前几个值，多出的写「等 N 个」 */
export function ruleBrief(r: Route, show = 3): string {
  const row = routeToRow(r)
  let what: string
  if (row.kind === 'fallback' && !row.legacy) what = '兜底（全部）'
  else {
    const label = row.legacy ? row.legacy.label : MATCH_KINDS.find(([k]) => k === row.kind)?.[1]
    const values = (row.legacy ? row.legacy.value : row.value).split(/[,；]\s*/).filter(Boolean)
    const head = values.slice(0, show).join(', ')
    what = `${label} ${head}${values.length > show ? ` 等 ${values.length} 个` : ''}`
  }
  return `${r.note ? `${r.note} · ` : ''}${what} → ${r.outbound_tag}`
}

// ---------------------------------------------------------------------------
// 路由组（00096）：元信息表单、成员比较、可引用出站、生效来源文案
// ---------------------------------------------------------------------------
export interface GroupForm {
  name: string
  description: string
  /** 输入框里的文本，提交时转整数 */
  sortOrder: string
}

export const groupFormFrom = (g?: { name: string; description: string; sort_order: number }): GroupForm => ({ name: g?.name ?? '', description: g?.description ?? '', sortOrder: String(g?.sort_order ?? 0) })

/** 与 node/service 的 normalizeRouteGroupFields 同口径：名称去空白后 1–64 字、说明 ≤ 500 字、排序为 ±1000000 内的整数 */
export function groupFormErrors(f: GroupForm): Record<string, string> {
  const errors: Record<string, string> = {}
  const n = [...f.name.trim()].length
  if (n < 1 || n > 64) errors.name = '名称为 1 到 64 个字符'
  if ([...f.description.trim()].length > 500) errors.description = '说明最多 500 个字符'
  const order = Number(f.sortOrder.trim())
  if (!f.sortOrder.trim() || !Number.isInteger(order) || Math.abs(order) > 1_000_000) errors.sort_order = '排序是 -1000000 到 1000000 的整数'
  return errors
}

/** 新建体：三个字段都带 */
export const groupCreateBody = (f: GroupForm) => ({ name: f.name.trim(), description: f.description.trim(), sort_order: Number(f.sortOrder.trim()) })

/** PATCH 差量：只带改了的字段（后端 nil = 不改）；没改任何东西返回 null */
export function groupPatchBody(g: { name: string; description: string; sort_order: number; row_version: number }, f: GroupForm): Record<string, unknown> | null {
  const next = groupCreateBody(f)
  const body: Record<string, unknown> = {}
  if (next.name !== g.name) body.name = next.name
  if (next.description !== g.description) body.description = next.description
  if (next.sort_order !== g.sort_order) body.sort_order = next.sort_order
  return Object.keys(body).length ? { row_version: g.row_version, ...body } : null
}

/** 两组 id 是否同一集合（顺序无关）：成员没变就不发请求 */
export const sameIds = (a: readonly string[], b: readonly string[]) => a.length === b.length && [...a].sort().join() === [...b].sort().join()

/**
 * 规则编辑器的「其他范围」出站下拉项：按传入顺序（越具体越先）去重，按 tag 原样、先到先得——
 * 与生效合并里具体范围覆盖宽泛范围同名出站一致（合并与引用校验都区分大小写）
 */
export function referenceOutbounds(scopes: ReadonlyArray<{ label: string; tags: readonly string[] }>, exclude: readonly string[] = []): Array<[string, string]> {
  const seen = new Set(exclude.map((t) => t.trim()))
  const out: Array<[string, string]> = []
  for (const s of scopes) {
    for (const tag of s.tags) {
      if (seen.has(tag)) continue
      seen.add(tag)
      out.push([tag, `${tag}（${s.label}）`])
    }
  }
  return out
}

/** 生效预览里每条出站 / 规则的来源文字 */
export const sourceLabel = (s: RoutingSource) => (s.scope === 'node' ? '本节点' : s.scope === 'global' ? '全局' : `路由组 · ${s.group_name ?? ''}`)
