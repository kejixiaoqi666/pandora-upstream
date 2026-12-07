// 访问日志（安全事件，不是 HTTP 访问日志）：筛选与查询串、类别与结果、账号与 IP 格（12-07 从 logic.ts 拆出，只搬不改）

import type { QueryParams } from '../../../core/api'
import { formatDateTime } from '../../../core/format'
import type { RouteQuery } from '../../../core/router'
import type { AccessCategory, AccessItem, Outcome } from './schemas'
import { OUTCOME_LABEL, actionLabel, auditOffset, trimmed } from './logic'

// ---------------------------------------------------------------------------
// 访问日志（安全事件，不是 HTTP 访问日志）
// ---------------------------------------------------------------------------
export const ACCESS_PAGE = 50

/** 实时监控的轮询间隔：审计表不在 SSE 监听里（契约） */
export const TAIL_MS = 5000

export type AccessView = 'all' | 'error' | 'admin' | 'login' | 'register' | 'subscribe' | 'blocked'

export const ACCESS_VIEWS: ReadonlyArray<readonly [AccessView, string]> = [
  ['all', '全部'],
  ['error', '仅错误'],
  ['admin', '管理端'],
  ['login', '登录'],
  ['register', '注册'],
  ['subscribe', '订阅拉取'],
  ['blocked', '被拦截'],
]

export interface AccessFilter {
  view: AccessView
  ip: string
  user: string
}

export const EMPTY_ACCESS_FILTER: AccessFilter = { view: 'all', ip: '', user: '' }

/** 分段：「仅错误」是 outcome=error（非 success，订阅拉取 ok 以外都算），其余是 category */
export function accessQuery(f: AccessFilter, offset: number): QueryParams {
  return {
    limit: ACCESS_PAGE,
    offset,
    category: f.view === 'all' || f.view === 'error' ? undefined : f.view,
    outcome: f.view === 'error' ? 'error' : undefined,
    ip: trimmed(f.ip),
    user: trimmed(f.user),
  }
}

/** 导出用的查询串：与列表同一套筛选，不带分页（后端一次最多 5000 行） */
export function accessExportQuery(f: AccessFilter): QueryParams {
  const q = accessQuery(f, 0)
  delete q.limit
  delete q.offset
  return q
}

/** 勾选的 IP 去重排好，交给名单接口；空值不算 */
export function pickedIpList(picked: ReadonlySet<string>): string[] {
  return [...picked].filter((ip) => ip.trim() !== '').sort()
}

export const CATEGORY_LABEL: Record<AccessCategory, string> = {
  login: '登录',
  register: '注册',
  reset_password: '改密',
  order: '订单',
  payment: '支付',
  ticket: '工单',
  admin: '管理',
  other: '其他',
  subscribe: '订阅',
  blocked: '被拦截',
}

/** 订阅拉取的 result（迁移 00017 CHECK）：ok / expired / rate_limited / error / not_found / revoked（00100）；
 *  被拦截行的处置（防御中心 verdict，只并进真拦下的三种）：blocked / honeypot / challenged */
const FETCH_RESULT: Record<string, string> = {
  ok: '成功',
  expired: '已过期提示',
  rate_limited: '被限流',
  error: '失败',
  not_found: '链接无效',
  revoked: '旧链接仍被拉取',
  blocked: '已拦',
  honeypot: '给了假订阅',
  challenged: '要求先验证',
}

export type AccessTone = 'ok' | 'warn' | 'bad' | 'none'

/** 结果色：成功绿；订阅拉取被限流（rate_limited）黄；其余非成功红；没有结果 none */
export function accessTone(item: Pick<AccessItem, 'outcome'>): AccessTone {
  const o = item.outcome
  if (o === undefined) return 'none'
  if (o === 'success' || o === 'ok') return 'ok'
  if (o === 'rate_limited' || o === 'challenged') return 'warn'
  return 'bad'
}

export function accessOutcomeLabel(item: Pick<AccessItem, 'outcome'>): string {
  const o = item.outcome
  if (!o) return '—'
  return OUTCOME_LABEL[o as Outcome] ?? FETCH_RESULT[o] ?? o
}

export interface AccessAccount {
  /** 「匿名 · 试登 」这类前缀；本人操作为空串 */
  prefix: string
  label: string
  /** 能打开的用户 id：本人操作是 user_id，登录失败是被试的 target_user_id；都没有为 null */
  userId: string | null
}

export function accessAccount(item: Pick<AccessItem, 'user_email' | 'user_id' | 'target_user_email' | 'target_user_id'>): AccessAccount {
  if (item.user_email || item.user_id) {
    return {
      prefix: '',
      label: item.user_email ?? `用户 ${item.user_id!.slice(0, 8)}`,
      userId: item.user_id ?? null,
    }
  }
  if (item.target_user_email || item.target_user_id) {
    return {
      prefix: '匿名 · 试登 ',
      label: item.target_user_email ?? `用户 ${item.target_user_id!.slice(0, 8)}`,
      userId: item.target_user_id ?? null,
    }
  }
  return { prefix: '', label: '匿名', userId: null }
}

/** 行里的账号展示：本人邮箱/id，或匿名试登目标账号 */
export function accessUser(item: Pick<AccessItem, 'user_email' | 'user_id' | 'target_user_email' | 'target_user_id'>): string {
  const { prefix, label } = accessAccount(item)
  return prefix + label
}

/** 访问明细的悬停提示同样不展示原始 UA。 */
export function accessTooltip(item: AccessItem): string {
  const kind = item.network_kind ? NETWORK_LABEL[item.network_kind] : undefined
  const actionLine = item.action ? `${actionLabel(item.action)}（${item.action}）` : undefined
  return [accessUser(item), actionLine, kind, formatDateTime(item.occurred_at)].filter(Boolean).join('\n')
}

const ACCESS_VIEW_SET = new Set(ACCESS_VIEWS.map(([v]) => v))

export function accessFromQuery(query: URLSearchParams): { filter: AccessFilter; offset: number } {
  const viewRaw = query.get('view') ?? 'all'
  return {
    filter: {
      view: ACCESS_VIEW_SET.has(viewRaw as AccessView) ? (viewRaw as AccessView) : 'all',
      ip: query.get('ip') ?? '',
      user: query.get('user') ?? '',
    },
    offset: auditOffset(query.get('o')),
  }
}

export function accessToQuery(f: AccessFilter, offset: number): RouteQuery {
  return {
    view: f.view === 'all' ? undefined : f.view,
    ip: f.ip || undefined,
    user: f.user || undefined,
    o: offset || undefined,
  }
}

export function accessKey(item: AccessItem, index: number): string {
  return `${item.occurred_at}|${item.category}|${item.action ?? ''}|${item.ip ?? ''}|${index}`
}

/** geoip.NetworkKind；空串是判不出来 */
export const NETWORK_LABEL: Record<string, string> = { residential: '住宅宽带', datacenter: '机房', education: '教育网', mobile: '移动网络', loopback: '本机', private: '内网' }

const ACCESS_USER_UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

/** 访问日志 IP 格：IP 后接灰色归属地（没有就只有 IP），悬停再加网络类型；没有 IP 时 ip 为「—」 */
export function accessIpText(item: Pick<AccessItem, 'ip' | 'geo' | 'network_kind'>): { ip: string; geo: string; title: string } {
  const ip = item.ip?.trim() ?? ''
  if (!ip) return { ip: '—', geo: '', title: '—' }
  const geo = item.geo?.trim() ?? ''
  const kind = item.network_kind ? NETWORK_LABEL[item.network_kind] : undefined
  return { ip, geo, title: [ip, geo, kind].filter(Boolean).join(' · ') }
}

/** 按账号筛选框里是用户 UUID 时，用本页数据解析成邮箱 */
export function accessUserFilterLabel(user: string, items: readonly AccessItem[]): string | null {
  const id = user.trim()
  if (!ACCESS_USER_UUID.test(id)) return null
  const lower = id.toLowerCase()
  for (const item of items) {
    if (item.user_id?.toLowerCase() === lower && item.user_email) return item.user_email
    if (item.target_user_id?.toLowerCase() === lower && item.target_user_email) return item.target_user_email
  }
  return null
}
