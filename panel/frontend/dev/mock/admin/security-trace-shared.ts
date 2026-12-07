// 后台假后端「溯源」共用的上限、错误与 IP、时间窗小工具（从 security-trace.ts 拆出）

import type { MockContext, MockResult } from '../types.ts'
import { mockNow } from '../clock.ts'

export const RANK_LIMIT = 100

export const IP_ACCOUNTS = 20

export const USER_IPS = 100

export const REVEAL_TTL_MS = 2 * 3_600_000

const TRACE_WINDOWS = new Set(['24h', '7d', '30d'])

export const TRACE_SUB_SORTS = new Set(['fetches', 'ips', 'ua_kinds', 'failures', 'last'])

export const TRACE_ACC_SORTS = new Set(['linked_ips', 'logins', 'login_ips', 'fetch_ips', 'shared_ips', 'ua_kinds', 'datacenter_hits'])

const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({
  status,
  body: { error: { code, message, ...(fields ? { fields } : {}) } },
})

export const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)

export const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)

/** 规整明文 IP 作合并键（照 Go normTraceIP，mock 不做 netip 解析） */
export function normIP(ip: string): string {
  return ip.trim()
}

/** 地区：模拟 Go Country + Region（归属地至少三段时取前两段） */
export function regionOf(geo: string): string {
  const g = geo.trim()
  if (!g) return '未知'
  const parts = g.split(/\s+/)
  if (parts.length >= 3) return `${parts[0]} ${parts[1]}`
  return g
}

/** 与 identity/service/trace.go 的 maskIP 同口径 */
export function traceMaskIp(ip: string): string {
  let s = ip.trim()
  if (!s) return ''
  if (s.toLowerCase().startsWith('::ffff:')) s = s.slice(7)
  if (s.includes('.') && /^\d+\.\d+\.\d+\.\d+$/.test(s)) {
    const [a, b] = s.split('.')
    return `${a}.${b}.*.*`
  }
  if (s.includes(':')) {
    const parts = s.split(':')
    if (parts.length >= 2) return `${parts[0]}:${parts[1]}:*`
  }
  return '*'
}

export function parseWindow(q: URLSearchParams): { window: string; since: string; sinceMs: number } | MockResult {
  const window = (q.get('window') ?? '').trim() || '24h'
  if (!TRACE_WINDOWS.has(window)) return invalid({ window: '只支持 24h、7d 或 30d' })
  const h = window === '7d' ? 7 * 24 : window === '30d' ? 30 * 24 : 24
  const sinceMs = mockNow() - h * 3_600_000
  return { window, since: new Date(sinceMs).toISOString(), sinceMs }
}

export function inWindow(iso: string, sinceMs: number): boolean {
  return Date.parse(iso) > sinceMs
}
