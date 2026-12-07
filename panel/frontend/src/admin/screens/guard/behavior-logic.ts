import { alertBadgeLabel } from '../security/alerts'
import type { Attention } from './behavior-schemas'

export const VERDICT_NAME: Record<string, string> = { watch: '关注', would_ban: '建议封禁' }
export const CASE_STATUS: Record<string, string> = { open: '处理中', confirmed: '已确认', false_positive: '误报', closed: '已关闭' }
export const NET_KIND: Record<string, string> = {
  isp: '家宽',
  mobile: '手机网络',
  datacenter: '机房',
  education: '教育网',
  scanner: '扫描器',
  tor: 'Tor 出口',
  private: '内网',
  unknown: '认不出',
}

/** 证据是后端存的 JSON，页面上只读：转成一行文字，过长截断 */
export function evidenceText(e: unknown): string {
  if (e === null || e === undefined) return ''
  const s = typeof e === 'string' ? e : JSON.stringify(e)
  return s.length > 300 ? `${s.slice(0, 300)}…` : s
}

/**
 * 防御模块角标数的待处理：建议封禁的账号 + 处理中的案件。
 * 「关注」不进角标（11-12 体检：线上关注常年一两百个，角标一直 99+ 等于没有提示），只写进悬停说明，页面里照常列出。
 */
function attentionTotal(a: Attention): number {
  return a.would_ban + a.open_cases
}

/** 对比两份快照时，值转成可读文字 */
export function diffValue(v: unknown): string {
  if (v === undefined || v === null) return '（无）'
  return typeof v === 'string' ? v : JSON.stringify(v)
}

export interface TraceStart {
  q: string
  target: { kind: 'ip' | 'account'; key: string } | null
}

/** 溯源页的地址参数：q 预填搜索；ip / account 直接打开画像（两个都给时 ip 优先） */
export function traceStartOf(query: URLSearchParams): TraceStart {
  const ip = query.get('ip')?.trim() ?? ''
  const account = query.get('account')?.trim() ?? ''
  const q = (query.get('q') ?? '').trim().slice(0, 200)
  if (ip) return { q: q || ip, target: { kind: 'ip', key: ip } }
  if (account) return { q, target: { kind: 'account', key: account } }
  return { q, target: null }
}

/** 粘贴的订阅内容里是否像带了水印标记（提交前的粗检查，真正的提取在后端） */
export function looksMarked(text: string): boolean {
  // 正文水印 pdwm-…，hy2/tuic 专属 SNI 里的 -8位短码.，或 Reality 专属 short_id（16 位十六进制，节点日志）
  return (
    /pdwm-[a-z2-7]{16}/.test(text) ||
    /-[a-z2-7]{8}\./i.test(text) ||
    /(?:short[_-]id|\bsid)["']?\s*[=:]\s*["']?[0-9a-f]{16}\b/i.test(text)
  )
}

/**
 * 侧栏「安全」徽标与页签数字：待处理页签 = 建议封禁 + 处理中案件（关注只进悬停说明），日志页签 = 待确认告警，
 * 合起来就是侧栏那个数；页内分段「行为判定」「案件」「告警」各带自己的数（键是「页签/子页」）
 */
export function guardBadges(
  a: Attention | undefined,
  alerts = 0,
): {
  nav: { count: number; label: string } | null
  tabs: Record<string, { count: number; label: string }>
  subs: Record<string, number>
} {
  const tabs: Record<string, { count: number; label: string }> = {}
  const subs: Record<string, number> = {}
  const navParts: string[] = []
  let nav = 0
  if (a) {
    const parts: string[] = []
    if (a.would_ban > 0) {
      subs['todo/behavior'] = a.would_ban
      parts.push(`建议封禁 ${a.would_ban} 个账号`)
    }
    if (a.open_cases > 0) {
      subs['todo/cases'] = a.open_cases
      parts.push(`处理中案件 ${a.open_cases} 个`)
    }
    const total = attentionTotal(a)
    // 关注不计数，只在有高风险数字时顺带说一句，免得以为页面里没别的
    const note = a.watch > 0 ? `（另有关注 ${a.watch} 个，不计入）` : ''
    if (total > 0) {
      tabs['security:todo'] = { count: total, label: parts.join('；') + note }
      nav += total
      navParts.push(parts.join('；') + note)
    }
  }
  if (alerts > 0) {
    subs['logs/alerts'] = alerts
    tabs['security:logs'] = { count: alerts, label: alertBadgeLabel(alerts) }
    nav += alerts
    navParts.push(alertBadgeLabel(alerts))
  }
  return { nav: nav > 0 ? { count: nav, label: navParts.join('；') } : null, tabs, subs }
}

/** 节点防御层的来源画像档位 */
export const BAND_NAME: Record<string, string> = { low: '低', watch: '观察', elevated: '偏高', high: '高', severe: '严重' }
