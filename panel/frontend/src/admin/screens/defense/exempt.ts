import type { TagTone } from '../../../ui'
import type { Exemption, ExemptionKind, ReplayReport, ReplaySource } from './schemas'

// 删豁免的原因选填，与规则、策略共用一处校验（rules.ts）
export { buildWriteReason } from './rules'

// ---------------------------------------------------------------------------
// 误判回放与豁免名单
// ---------------------------------------------------------------------------
export const EXEMPT_LABEL: Readonly<Record<ExemptionKind, string>> = {
  '': '未登记',
  manual: '已登记',
  infra: '自家服务器',
}

export function exemptTone(kind: ExemptionKind): TagTone {
  if (kind === '') return 'warn'
  return 'ok'
}

/** 把握中、低的来源不在「封国内机房」的封禁范围里（Go service/defense_compile.go 的 policyBlocks） */
const NOT_BLOCKED = '把握不高：“封国内机房”只封把握高的云厂商网段，不封这类，登不登记都行'

export const exemptTitle = (s: ReplaySource): string =>
  s.own_id !== null
    ? `自己的机器${s.own_note ? `：${s.own_note}` : ''}。只是标记、不是豁免：封国内机房照样会封它，防别人借我们的机器干坏事`
    : s.exemption === ''
      ? s.blockable
        ? '认证成功的真用户来自这个网段，封国内机房会误伤；请确认后登记豁免'
        : NOT_BLOCKED
      : s.exempt_note

/** 一个来源对应的豁免网段：IPv4 写成 /32，IPv6 来源本身就是 /64 */
export const prefixOfSource = (source: string): string => (source.includes('/') ? source : `${source}/32`)

export function observedText(r: ReplayReport): string {
  if (r.observed_since === null) return '还没开始'
  return `${r.observed_days} / ${r.min_days} 天`
}

/** 手动开启「封国内机房」的风险等级（Go service/defense_risk.go 同口径）：1 可以启用、3 警告、4 危险（2 级「注意」随 7 天自动豁免一起取消，数值不重排） */
export const RISK_VIEW: Readonly<Record<number, { tone: TagTone; label: string; body: string }>> = {
  1: { tone: 'ok', label: '可以启用', body: '观察已满 30 天，会被封的国内云厂商来源都已处理，可以直接切到“强制执行”。' },
  3: {
    tone: 'warn',
    label: '警告',
    body: '观察还不满 30 天：可能还有没见过的真用户来自会被封的云厂商网段，开启后他们会被直接封掉。必须写开启原因。',
  },
  4: {
    tone: 'danger',
    label: '危险',
    body: '有会被封的国内云厂商来源认证成功过，却没有登记豁免、也没标成自己的机器：开启后它们会被直接封掉。必须写开启原因，并输入「确认开启」。',
  },
}

export const riskView = (level: number) => RISK_VIEW[level] ?? RISK_VIEW[4]!

/** 页首一句话：现在开「封国内机房」是什么风险等级（门禁没过也能手动开） */
export function gateSummary(r: Pick<ReplayReport, 'risk_level'>): { tone: TagTone; label: string } {
  const v = riskView(r.risk_level)
  return { tone: v.tone, label: r.risk_level <= 1 ? v.label : `${r.risk_level} 级 · ${v.label}` }
}

export const EXPIRY_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: '0', label: '不过期' },
  { value: '7', label: '7 天' },
  { value: '30', label: '30 天' },
  { value: '90', label: '90 天' },
  { value: '365', label: '1 年' },
]

export const NOTE_MAX = 200

export interface ExemptionForm {
  prefix: string
  note: string
  /** EXPIRY_OPTIONS 的 value：天数，0 = 不过期 */
  days: string
}

export const emptyExemptionForm: ExemptionForm = { prefix: '', note: '', days: '0' }

export interface ExemptionBody {
  prefix: string
  note: string
  expires_at: string | null
}

export type BuiltBody = { ok: true; body: ExemptionBody } | { ok: false; errors: Record<string, string> }

/** 前端只挡空网段与超长备注；网段是否合法、是否太宽以服务端为准。备注选填（11-10 起）。 */
export function buildExemptionBody(form: ExemptionForm, now: Date): BuiltBody {
  const errors: Record<string, string> = {}
  const prefix = form.prefix.trim()
  if (prefix === '') errors.prefix = '必填：网段（如 203.0.113.0/24）、单个地址或域名'
  const note = form.note.trim()
  if ([...note].length > NOTE_MAX) errors.note = `备注最多 ${NOTE_MAX} 字`
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  const days = Number(form.days)
  const expires_at = days > 0 ? new Date(now.getTime() + days * 86_400_000).toISOString() : null
  return { ok: true, body: { prefix, note, expires_at } }
}

export interface OwnBody {
  prefix: string
  note: string
}

/** 标成「自己的机器」：与豁免同样只挡空网段与超长备注，网段宽窄、重复以服务端为准 */
export function buildOwnBody(form: Pick<ExemptionForm, 'prefix' | 'note'>): { ok: true; body: OwnBody } | { ok: false; errors: Record<string, string> } {
  const errors: Record<string, string> = {}
  const prefix = form.prefix.trim()
  if (prefix === '') errors.prefix = '必填：网段（如 203.0.113.0/24）或单个地址'
  const note = form.note.trim()
  if ([...note].length > NOTE_MAX) errors.note = `备注最多 ${NOTE_MAX} 字`
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  return { ok: true, body: { prefix, note } }
}

/** 到期时间那一列：长期有效 / 某时到期 / 某时已到期 */
export function expiryText(e: Pick<Exemption, 'expires_at' | 'active'>, format: (iso: string) => string): string {
  if (e.expires_at === null) return '长期有效'
  return e.active ? `${format(e.expires_at)} 到期` : `${format(e.expires_at)} 已到期`
}

/** 来源这一行的状态标签：标成自己的机器的优先显示；不会被封的未登记来源不标警示色 */
export function sourceTag(s: ReplaySource): { tone: TagTone; label: string } {
  if (s.own_id !== null) return { tone: 'neutral', label: '自己的机器' }
  if (!s.blockable && s.exemption === '') return { tone: 'neutral', label: '不会被封' }
  return { tone: exemptTone(s.exemption), label: EXEMPT_LABEL[s.exemption] }
}

