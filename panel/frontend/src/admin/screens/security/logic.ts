import { EMPTY_VALUE } from '../../../core/format'
import type { QueryParams } from '../../../core/api'
import type { RouteQuery } from '../../../core/router'
import type { TagTone } from '../../../ui'
import { ACTOR_KINDS, OUTCOMES, type ActorKind, type AuditEvent, type Outcome } from './schemas'
import { ACTION_NAMES } from './audit-actions'

const p2 = (n: number) => String(n).padStart(2, '0')

export const trimmed = (v: string) => v.trim() || undefined

/** 同一天给 HH:mm:ss，跨天给 MM-DD HH:mm:ss（浏览器本地时区）；解析不了原样返回 */
export function clockTime(at: string, now: Date = new Date()): string {
  const d = new Date(at)
  if (Number.isNaN(d.getTime())) return at
  const time = `${p2(d.getHours())}:${p2(d.getMinutes())}:${p2(d.getSeconds())}`
  const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()
  return sameDay ? time : `${p2(d.getMonth() + 1)}-${p2(d.getDate())} ${time}`
}

// ---------------------------------------------------------------------------
// 审计日志
// ---------------------------------------------------------------------------
export const AUDIT_PAGE = 50

export interface AuditFilter {
  /** 邮箱（操作人是他，或对象是这个用户）与动作代号做包含匹配，ID 精确匹配对象或操作人；对象名不能搜 */
  q: string
  /** 动作前缀，如 order. */
  action: string
  actor: ActorKind | ''
  outcome: Outcome | ''
}

export const EMPTY_AUDIT_FILTER: AuditFilter = { q: '', action: '', actor: '', outcome: '' }

const filterParams = (f: AuditFilter): QueryParams => ({ q: trimmed(f.q), action: trimmed(f.action), actor_kind: f.actor || undefined, outcome: f.outcome || undefined })

export function auditQuery(f: AuditFilter, offset: number): QueryParams {
  return { limit: AUDIT_PAGE, offset, ...filterParams(f) }
}

/** 导出：与列表同一组筛选，外加半开区间的起止日期（后端 to 含当天） */
export function exportQuery(f: AuditFilter, from: string, to: string): QueryParams {
  return { ...filterParams(f), from: trimmed(from), to: trimmed(to) }
}

const DAY_RE = /^\d{4}-\d{2}-\d{2}$/

const realDay = (v: string) => DAY_RE.test(v) && new Date(`${v}T00:00:00Z`).toISOString().startsWith(v)

/** 与 auditExportRange 同一套规则、同一组 fields 键与文案，前端先拦 */
export function validateExportRange(from: string, to: string): Record<string, string> {
  const fields: Record<string, string> = {}
  const f = from.trim()
  const t = to.trim()
  if (f && !realDay(f)) fields.from = '日期格式应为 YYYY-MM-DD'
  if (t && !realDay(t)) fields.to = '日期格式应为 YYYY-MM-DD'
  if (!fields.from && !fields.to && f && t && t < f) fields.to = '结束日期不能早于开始日期'
  return fields
}

export function hasAuditFilter(f: AuditFilter): boolean {
  return Boolean(f.q.trim() || f.action.trim() || f.actor || f.outcome)
}

export const AUDIT_SEARCH_PLACEHOLDER = '邮箱、动作代号或对象 ID'

export const ACTOR_LABEL: Record<ActorKind, string> = { user: '用户', admin: '管理员', system: '系统', anonymous: '匿名' }

/** 操作人：有邮箱给邮箱；system 显示「系统」；其余按主体类型 */
export function actorLabel(e: Pick<AuditEvent, 'actor_email' | 'actor_kind'>): string {
  return e.actor_email ?? ACTOR_LABEL[e.actor_kind]
}

const ACTION_LABEL = new Map(ACTION_NAMES)

export function actionLabel(code: string): string {
  return ACTION_LABEL.get(code) ?? code
}

export const RESOURCE_TYPE_LABEL: Readonly<Record<string, string>> = {
  admin_alert: '后台告警',
  api_token: 'AI 运维令牌',
  announcement: '公告',
  commission_entry: '佣金条目',
  coupon: '优惠券',
  feature_switch: '降级开关',
  gift_card_batch: '礼品卡批次',
  gift_card_code: '礼品卡',
  gift_card_template: '礼品卡模板',
  ip_cluster_review: '聚类复核',
  late_payment_case: '迟到付款',
  ledger_transaction: '账本流水',
  node: '节点',
  node_defense: '节点防御开关',
  node_defense_group: '权限组防御覆盖',
  node_defense_exemption: '节点防御豁免',
  node_defense_own_source: '自己的机器标记',
  node_defense_policy: '节点防御策略',
  node_cover_host: '伪装域名',
  node_defense_rule: '节点防御规则',
  node_pool: '权限组',
  node_relay: '中转',
  node_routing: '全局路由',
  node_set: '一批节点',
  plan_set: '一批套餐',
  notification_delivery: '通知投递',
  notification_template: '通知模板',
  notification_test: '测试通知',
  order: '订单',
  payment: '付款',
  payment_provider: '支付渠道',
  plan: '套餐',
  plan_version: '套餐版本',
  plugin_hook: 'Webhook 钩子',
  reseller_application: '分销申请',
  revenue_report_adjustment: '收入调整',
  route_group: '路由组',
  server: '服务器',
  server_set: '一批服务器',
  session: '会话',
  settings: '设置',
  site_slot: '外观插槽',
  site_theme: '主题',
  subscription: '订阅',
  subscription_doh_key: 'DoH 密钥',
  subscription_domains: '订阅域名',
  ticket: '工单',
  ticket_macro: '快捷回复',
  user: '用户',
  user_generation_job: '批量生成任务',
  user_group: '用户组',
  withdrawal: '提现',
}

/** Go 目前只给用户（邮箱）与工单（工单号）解析可读名，其余对象只有类型与短 id */
export function objectLabel(e: Pick<AuditEvent, 'resource_label' | 'resource_type' | 'resource_id'>): string {
  if (e.resource_label) return e.resource_label
  if (e.resource_type) {
    const typeName = RESOURCE_TYPE_LABEL[e.resource_type] ?? e.resource_type
    return e.resource_id ? `${typeName} · ${e.resource_id.slice(0, 8)}` : typeName
  }
  if (e.resource_id) return e.resource_id.slice(0, 8)
  return EMPTY_VALUE
}

export function reasonLabel(reason: string | null): string | null {
  if (reason === null) return null
  switch (reason) {
    case 'invalid_credentials':
      return '口令错误或账号不存在'
    case 'account_inactive':
      return '账号已停用或未激活'
    case 'not_admin':
      return '不是管理员却登后台'
    case 'staff_portal_blocked':
      return '后台账号登用户端被拒'
    default:
      return reason
  }
}

export const auditOffset = (raw: string | null): number => {
  const n = Number.parseInt(raw ?? '', 10)
  return Number.isFinite(n) && n >= 0 ? n : 0
}

const isActorKind = (v: string): v is ActorKind => (ACTOR_KINDS as readonly string[]).includes(v)

const isOutcome = (v: string): v is Outcome => (OUTCOMES as readonly string[]).includes(v)

export function auditFromQuery(query: URLSearchParams): { filter: AuditFilter; offset: number } {
  const actorRaw = query.get('actor') ?? ''
  const outcomeRaw = query.get('outcome') ?? ''
  return {
    filter: {
      q: query.get('q') ?? '',
      action: query.get('action') ?? '',
      actor: isActorKind(actorRaw) ? actorRaw : '',
      outcome: isOutcome(outcomeRaw) ? outcomeRaw : '',
    },
    offset: auditOffset(query.get('o')),
  }
}

export function auditToQuery(f: AuditFilter, offset: number): RouteQuery {
  return {
    q: f.q || undefined,
    action: f.action || undefined,
    actor: f.actor || undefined,
    outcome: f.outcome || undefined,
    o: offset || undefined,
  }
}

export function authLabel(ctx: AuditEvent['auth_context']): { label: string; strong: boolean } {
  if (ctx === 'reauth') return { label: '二次认证', strong: true }
  if (ctx === 'session') return { label: '会话', strong: false }
  if (ctx === 'api_token') return { label: 'AI 运维令牌', strong: true }
  return { label: EMPTY_VALUE, strong: false }
}

export const OUTCOME_LABEL: Record<Outcome, string> = { success: '成功', failure: '失败', denied: '拒绝', partial: '部分成功' }

export const OUTCOME_TONE: Record<Outcome, TagTone> = { success: 'neutral', failure: 'danger', denied: 'warn', partial: 'neutral' }

/** 术语的一句话解释：表头与标签悬停（title）用，口径照 Go（identity/service/trace_merge.go、ops_access.go 的 clusterRisk） */
export const TERM_HINT = {
  datacenterHits: '来自机房 IP（云服务器、VPN 出口）的登录等行为与订阅拉取次数；正常用户多用家里宽带或手机网络，次数多要留意',
  uaKinds: '用过几种不同的客户端标识（User-Agent：某个浏览器、Clash、sing-box 各算一种），登录等行为与订阅拉取两路各自去重后相加',
  sharedIps: '这些 IP 也被别的账号用过（两路合并去重）：可能是一家人或同一公司出口，也可能是共享、倒卖账号',
  linkedIps: '登录等行为用过的 IP 与订阅拉取用过的 IP 合并去重后的个数',
  clusterRisk: '5 个以上账号为高风险，3–4 个账号或机房出口为中风险，2 个为低风险；注册数达到 20 个的共用出口不判人，一律低风险',
  sharedEgress: '同一个来源 IP 上注册了 20 个以上账号，多半是 CDN、公司或移动网络的共用出口，不判人，排在列表最后',
  batchRegistration: '同一个来源 IP 上注册了 3–19 个账号，疑似批量注册；只是线索，是否处置由你判断',
} as const
