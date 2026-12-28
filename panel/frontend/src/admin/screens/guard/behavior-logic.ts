import { EMPTY_VALUE, formatBytes, GIB } from '../../../core/format'
import { alertBadgeLabel } from '../security/alerts'
import type { Attention, CanaryBinding, V2Evidence } from './behavior-schemas'

export const VERDICT_NAME: Record<string, string> = { watch: '关注', would_ban: '建议封禁' }
export const CASE_STATUS: Record<string, string> = { open: '处理中', confirmed: '已确认', false_positive: '误报', closed: '已关闭' }
export const caseTitle = (c: { title: string }): string => c.title || '未命名案件'

/** Guard v2 三轨名称 */
export const TRACK_LABEL: Record<string, string> = {
  leak: '外泄',
  abuse: '探测',
  resell: '合用倒卖',
}

/** Guard v2 结论等级中文名 */
export const DISPOSITION_LABEL: Record<string, string> = {
  none: '无异常',
  co_use_watch: '家庭合用',
  observe: '轻度观察',
  watch_group: '待审入观察组',
  resell_action: '疑似倒卖',
  insider_candidate: '高疑外泄',
  abuse_block: '探测阻断',
}

/** 唯一诱饵生命周期状态名 */
export const CANARY_STATUS_LABEL: Record<string, string> = {
  observing: '观察中',
  confirmed_insider: '已坐实内鬼',
  cleared: '已清白退组',
  rolled_back: '已回滚',
}

export function canaryStatusTone(status: string): 'warn' | 'danger' | 'neutral' {
  if (status === 'confirmed_insider') return 'danger'
  if (status === 'observing') return 'warn'
  return 'neutral'
}

export function canaryAccountId(b: Pick<CanaryBinding, 'user_id' | 'account_id'>): string {
  return b.user_id || b.account_id
}

/** 大流量偶发黑名单拉取：只留档不告警、不进审核清单 */
export function isArchiveOnlyVerdict(v: { archive_only_note?: string; manual_review_required?: boolean }): boolean {
  return Boolean(v.archive_only_note && v.archive_only_note.trim().length > 0 && !v.manual_review_required)
}

export function v2DispositionTone(v: {
  disposition?: string
  verdict?: string
  archive_only_note?: string
  manual_review_required?: boolean
}): 'warn' | 'danger' | 'neutral' {
  if (isArchiveOnlyVerdict(v)) return 'neutral'
  const d = v.disposition ?? ''
  if (d === 'resell_action' || d === 'insider_candidate' || d === 'abuse_block') return 'danger'
  if (d === 'watch_group' || v.manual_review_required) return 'warn'
  if (d === 'co_use_watch' || d === 'observe' || d === 'none') return 'neutral'
  return v.verdict === 'would_ban' ? 'danger' : 'warn'
}

export function v2DispositionLabel(v: {
  disposition?: string
  verdict?: string
  archive_only_note?: string
  manual_review_required?: boolean
}): string {
  if (isArchiveOnlyVerdict(v)) return '仅留档'
  if (v.disposition && DISPOSITION_LABEL[v.disposition]) return DISPOSITION_LABEL[v.disposition]!
  if (v.verdict && VERDICT_NAME[v.verdict]) return VERDICT_NAME[v.verdict]!
  return v.disposition || v.verdict || '观察'
}

/** 后端给的 GB 数（1024 进制的小数）按统一的流量写法显示：0.14 → 143 MB，132.84 → 133 GB */
export function formatGb(gb: number): string {
  if (!Number.isFinite(gb)) return EMPTY_VALUE
  return formatBytes(Math.round(Math.max(0, gb) * GIB))
}

export function evidenceBriefText(e: V2Evidence | undefined, archiveNote = ''): string {
  if (archiveNote.trim()) return archiveNote.trim()
  if (!e) return EMPTY_VALUE
  if (e.summary.trim()) return e.summary.trim()
  return `30d ${formatGb(e.usage_30d_gb)} · 剔除自有 ${e.excluded_own_fetches} / 共用 ${e.excluded_shared_fetches} 条 · 清洁直连 ${e.clean_direct_fetches} 条`
}

export function rollbackReasonProblem(reason: string): string | undefined {
  const n = [...reason.trim()].length
  if (n === 0) return '请填写回滚原因'
  if (n > 200) return '回滚原因最多 200 个字'
  return undefined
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
 * 侧栏「安全」徽标与「待处理」页签是同一个数：建议封禁 + 处理中案件 + 待确认告警（关注只进悬停说明）；
 * 页内分段「行为判定」「案件」「告警」各带自己的数（键是「页签/子页」）
 */
export function guardBadges(
  a: Attention | undefined,
  alerts = 0,
): {
  nav: { count: number; label: string } | null
  tabs: Record<string, { count: number; label: string }>
  subs: Record<string, number>
} {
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
      nav += total
      navParts.push(parts.join('；') + note)
    }
  }
  if (alerts > 0) {
    subs['todo/alerts'] = alerts
    nav += alerts
    navParts.push(alertBadgeLabel(alerts))
  }
  const badge = nav > 0 ? { count: nav, label: navParts.join('；') } : null
  return { nav: badge, tabs: badge ? { 'security:todo': badge } : {}, subs }
}

/** 节点防御层的来源画像档位 */
export const BAND_NAME: Record<string, string> = { low: '低', watch: '观察', elevated: '偏高', high: '高', severe: '严重' }
