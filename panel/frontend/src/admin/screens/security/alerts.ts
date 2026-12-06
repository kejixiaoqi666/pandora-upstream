import { z } from 'zod'

// ---------------------------------------------------------------------------
// 告警中心（notify/handler/alerts.go 的 DTO，键逐个对照）。纯数据与文案，组件在 AlertsTab.tsx。
// 外框（侧栏徽标、工作台抽屉）也用这里的 schema，所以这个文件只放 zod 与纯函数，不 import 组件。
// ---------------------------------------------------------------------------

export const ALERT_SOURCES = ['node_defense', 'sub_defense', 'access', 'integrity', 'system', 'payment'] as const
export const ALERT_SEVERITIES = ['info', 'warn', 'critical'] as const

export const alertSchema = z.object({
  id: z.string(),
  source: z.enum(ALERT_SOURCES),
  severity: z.enum(ALERT_SEVERITIES),
  title: z.string(),
  server: z.string(),
  detail: z.string(),
  advice: z.string(),
  trace: z.string(),
  hits: z.number().int(),
  first_at: z.string(),
  last_at: z.string(),
  acked_at: z.string().nullable(),
})
export type AdminAlert = z.output<typeof alertSchema>
export type AlertSource = AdminAlert['source']
export type AlertSeverity = AdminAlert['severity']

export const alertsResponse = z.object({ alerts: z.array(alertSchema), total: z.number().int(), open: z.number().int() })
export const ackAllResponse = z.object({ acked: z.number().int() })

export type AlertState = 'open' | 'all'

export const ALERT_SOURCE_LABEL: Record<AlertSource, string> = {
  node_defense: '节点防御',
  sub_defense: '订阅防御',
  access: '访问记录',
  integrity: '数据巡检',
  system: '系统组件',
  payment: '收款',
}

export const ALERT_SEVERITY_LABEL: Record<AlertSeverity, string> = { info: '提示', warn: '警告', critical: '严重' }
export const ALERT_SEVERITY_TONE: Record<AlertSeverity, 'neutral' | 'warn' | 'danger'> = { info: 'neutral', warn: 'warn', critical: 'danger' }

/** 地址上的筛选：只认 all，其余（含没给）都是待处理 */
export function alertStateFromQuery(q: URLSearchParams): AlertState {
  return q.get('state') === 'all' ? 'all' : 'open'
}

/** 「来源 · 节点 · 第 N 次」：节点为空、只触发一次的不写 */
export function alertMeta(a: Pick<AdminAlert, 'source' | 'server' | 'hits'>): string {
  const parts: string[] = [ALERT_SOURCE_LABEL[a.source]]
  if (a.server) parts.push(a.server)
  if (a.hits > 1) parts.push(`已触发 ${a.hits} 次`)
  return parts.join(' · ')
}

export interface AlertGroup {
  /** 组里最近的一条，卡片正文取它 */
  latest: AdminAlert
  /** 组内全部告警（新到旧） */
  items: AdminAlert[]
  /** 组内还没确认的 id */
  openIds: string[]
  /** 组内最早一次触发 */
  firstAt: string
}

/**
 * 同来源、同标题、同节点的告警折成一组（列表按时间新到旧，组按最近一条的先后排）。
 * 后端每次触发都落一条，同一个问题持续时一分钟一条，一条条列出来会淹掉别的告警。
 */
export function groupAlerts(list: readonly AdminAlert[]): AlertGroup[] {
  const groups = new Map<string, AlertGroup>()
  for (const a of list) {
    const key = `${a.source}\u0000${a.title}\u0000${a.server}`
    const g = groups.get(key)
    if (!g) {
      groups.set(key, { latest: a, items: [a], openIds: a.acked_at == null ? [a.id] : [], firstAt: a.first_at })
      continue
    }
    g.items.push(a)
    if (a.acked_at == null) g.openIds.push(a.id)
    if (a.first_at < g.firstAt) g.firstAt = a.first_at
    if (a.last_at > g.latest.last_at) g.latest = a
  }
  return [...groups.values()]
}

/**
 * 告警的「溯源」链接：后端只给 account=<用户 id> 或 ip=<地址>（notify 的 traceOf），这里再按同样两种形状认一遍，
 * 认不出就不给链接，免得把别的东西拼进地址。
 */
export function alertTraceQuery(trace: string): { account: string } | { ip: string } | null {
  const m = /^(account|ip)=([0-9a-fA-F:.-]{2,64})$/.exec(trace)
  const key = m?.[1]
  const value = m?.[2]
  if (!value) return null
  return key === 'account' ? { account: value } : { ip: value }
}

/** 侧栏徽标与页签数字的悬停口径 */
export function alertBadgeLabel(open: number): string {
  return `待确认告警 ${open} 条`
}
