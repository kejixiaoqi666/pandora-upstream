import { isApiError } from '../../../core/api-error'
import { formatMoney } from '../../../core/format'
import type { Application, Reseller, ResellerSettings, SalesTotals } from './queries'

// 校验口径与 settings/service/reseller.go 同字：折扣 0–9000 万分比（最多打一折），每日上限 1–2000 份。
export const DISCOUNT_BP_MAX = 9000
const DAILY_LIMIT_MAX = 2000
const REJECT_MAX = 200
const NOTE_MAX = 200

export const APPLICATION_STATUS: Readonly<Record<Application['status'], { label: string; tone: 'warn' | 'ok' | 'neutral' }>> = {
  pending: { label: '待审核', tone: 'warn' },
  approved: { label: '已通过', tone: 'ok' },
  rejected: { label: '已驳回', tone: 'neutral' },
}

/** 万分比 → 编辑框里的百分数文字（2000 → "20"，1250 → "12.5"） */
export function bpToPercent(bp: number): string {
  return String(bp / 100)
}

/** 「打几折」的说法：0 → 不打折，2000 → 打 8 折，1250 → 打 8.75 折 */
export function discountText(bp: number): string {
  if (bp <= 0) return '不打折'
  const zhe = (10000 - bp) / 1000
  return `打 ${Number(zhe.toFixed(2))} 折`
}

export interface SettingsForm {
  enabled: boolean
  discount: string
  dailyLimit: string
  prefix: string
}

export function settingsToForm(s: ResellerSettings): SettingsForm {
  return { enabled: s.enabled, discount: bpToPercent(s.discount_bp), dailyLimit: String(s.daily_limit), prefix: s.gift_card_prefix }
}

/** 表单 → 整份请求体；不合法的项回字段错误（键与后端 422 同名） */
export function settingsBody(f: SettingsForm): { body: ResellerSettings } | { errors: Record<string, string> } {
  const errors: Record<string, string> = {}
  const bp = percentToBp(f.discount)
  if (!Number.isFinite(bp) || bp < 0 || bp > DISCOUNT_BP_MAX) errors.discount_bp = `折扣要在 0 到 ${DISCOUNT_BP_MAX / 100}% 之间`
  const limitText = f.dailyLimit.trim()
  const limit = /^\d+$/.test(limitText) ? Number(limitText) : NaN
  if (!Number.isInteger(limit) || limit < 1 || limit > DAILY_LIMIT_MAX) errors.daily_limit = `每天上限要在 1 到 ${DAILY_LIMIT_MAX} 份之间`
  const prefix = f.prefix.trim().toUpperCase()
  if (!/^[0-9A-Z]{0,8}$/.test(prefix)) errors.gift_card_prefix = '卡密前缀最多 8 位，只能是字母和数字'
  if (Object.keys(errors).length > 0) return { errors }
  return { body: { enabled: f.enabled, discount_bp: bp, daily_limit: limit, gift_card_prefix: prefix } }
}

/** 百分数文字 → 万分比；不合法回 NaN（与统一折扣同口径：最多两位小数） */
function percentToBp(text: string): number {
  const pct = text.trim()
  return /^\d+(\.\d{1,2})?$/.test(pct) ? Math.round(Number(pct) * 100) : NaN
}

/** 专属折扣比统一折扣更优惠（设的时候确认过，或统一折扣后来调低了）：照样按专属算（同 Go 的 discountOf），列表上只加个提示 */
export function aboveUnified(own: number | null, unified: number | undefined): boolean {
  return own !== null && unified !== undefined && own > unified
}

/** 列表里的一项条件：生效值，与它从哪来（专属 / 统一） */
export interface MemberTerm {
  value: string
  from: string
}

/** 列表里一位分销商的折扣（生效值）；专属比统一更优惠的在来源里写明（用户 12-01 定要提示） */
export function memberDiscount(own: number | null, unified: number | undefined): MemberTerm {
  if (own !== null) return { value: discountText(own), from: aboveUnified(own, unified) ? '专属，比统一更优惠' : '专属' }
  return { value: unified === undefined ? '—' : discountText(unified), from: '统一' }
}

/**
 * 确认弹窗的话：「比统一折扣（8 折）更优惠，每单少收约 12.5%」。少收按统一价算：(专属 − 统一) ÷ (10000 − 统一)，
 * 一位小数、去掉末尾的 0（用户 12-01 定）。
 */
export function aboveUnifiedText(own: number, unified: number): string {
  const zhe = unified <= 0 ? '不打折' : `${Number(((10000 - unified) / 1000).toFixed(2))} 折`
  const less = Number((((own - unified) / (10000 - unified)) * 100).toFixed(1))
  return `比统一折扣（${zhe}）更优惠，每单少收约 ${less}%`
}

/** 后端「比统一折扣更优惠、没确认」的 409（fields.reason = discount_above_unified）带回的当时的统一折扣；不是这种错误回 undefined */
export function unifiedFromConflict(error: unknown): number | undefined {
  if (!isApiError(error, 'conflict') || error.fields.reason !== 'discount_above_unified') return undefined
  const bp = Number(error.fields.unified_discount_bp)
  return Number.isInteger(bp) ? bp : undefined
}

/**
 * 专属折扣编辑框 → 请求体（同 Go 的 AdminUpdateReseller）：留空是改回跟统一折扣（null），否则 0–90%。
 * 可以比统一折扣更优惠，但要确认（页面按 aboveUnified 弹窗，后端没确认时回 409）。
 */
export function ownDiscountBody(text: string): { body: { discount_bp: number | null } } | { error: string } {
  if (text.trim() === '') return { body: { discount_bp: null } }
  const bp = percentToBp(text)
  const problem = discountProblem(bp)
  return problem === undefined ? { body: { discount_bp: bp } } : { error: problem }
}

/** 专属每天上限编辑框 → 请求体：留空是改回跟统一上限（null），否则 1–2000 的整数 */
export function ownDailyLimitBody(text: string): { body: { daily_limit: number | null } } | { error: string } {
  const t = text.trim()
  if (t === '') return { body: { daily_limit: null } }
  const n = /^\d+$/.test(t) ? Number(t) : NaN
  if (!Number.isInteger(n) || n < 1 || n > DAILY_LIMIT_MAX) return { error: `每天上限要在 1 到 ${DAILY_LIMIT_MAX} 份之间，留空跟统一上限` }
  return { body: { daily_limit: n } }
}

/** 列表里一位分销商的每天上限（生效值） */
export function memberDailyLimit(own: number | null, unified: number | undefined): MemberTerm {
  if (own !== null) return { value: `${own} 份`, from: '专属' }
  return { value: unified === undefined ? '—' : `${unified} 份`, from: '统一' }
}

/** 卖出的份数：开通加续费（每份一张单） */
function soldCount(t: SalesTotals): number {
  return t.opened + t.renewed
}

/** 实收（分）：他付给平台的减去销毁退给他的；退款按退的那天算，所以某个月可以是负的 */
function netIncome(t: SalesTotals): number {
  return t.spent - t.refunded
}

/** 列表「卖出」：累计份数在上、本月在下；从没卖过的只写横线 */
export function memberSold(s: Reseller['sales']): MemberTerm {
  if (soldCount(s.all) === 0) return { value: '—', from: '' }
  return { value: `${soldCount(s.all)} 份`, from: `本月 ${soldCount(s.month)} 份` }
}

/** 列表「收益」：累计实收在上、本月在下；从没有过进出的只写横线 */
export function memberIncome(s: Reseller['sales']): MemberTerm {
  if (s.all.spent === 0 && s.all.refunded === 0) return { value: '—', from: '' }
  return { value: formatMoney(netIncome(s.all)), from: `本月 ${formatMoney(netIncome(s.month))}` }
}

/** 详情里一段时间卖出的份数：「17 份（开通 12、续费 5）」 */
export function soldDetail(t: SalesTotals): string {
  return `${soldCount(t)} 份（开通 ${t.opened}、续费 ${t.renewed}）`
}

/** 详情里一段时间的收益：「¥37.80（付款 ¥40.80，退回 ¥3.00）」；没退过的只写数 */
export function incomeDetail(t: SalesTotals): string {
  if (t.refunded === 0) return formatMoney(t.spent)
  return `${formatMoney(netIncome(t))}（付款 ${formatMoney(t.spent)}，退回 ${formatMoney(t.refunded)}）`
}

export interface ApproveBody {
  discount_bp: number | null
  daily_limit: number | null
}

/** 通过申请时的条件 → 请求体（同 Go 的 Approve）：留空跟统一值；折扣 0–90%（比统一更优惠的要确认）；上限 1–2000。 */
export function approveBody(discount: string, dailyLimit: string): { body: ApproveBody } | { errors: Record<string, string> } {
  const errors: Record<string, string> = {}
  let bp: number | null = null
  if (discount.trim() !== '') {
    bp = percentToBp(discount)
    const problem = discountProblem(bp)
    if (problem !== undefined) errors.discount_bp = problem
  }
  const limit = ownDailyLimitBody(dailyLimit)
  if ('error' in limit) errors.daily_limit = limit.error
  if (Object.keys(errors).length > 0 || 'error' in limit) return { errors }
  return { body: { discount_bp: bp, daily_limit: limit.body.daily_limit } }
}

/** 分销商自己的折扣（通过申请与后台手改同一口径，同 Go 的 ownDiscountProblem）：0–90% */
function discountProblem(bp: number): string | undefined {
  return Number.isFinite(bp) && bp >= 0 && bp <= DISCOUNT_BP_MAX ? undefined : `折扣要在 0 到 ${DISCOUNT_BP_MAX / 100}% 之间`
}

/** 驳回原因：选填，最多 200 字（同 Go） */
export function rejectReasonProblem(reason: string): string | undefined {
  return [...reason.trim()].length > REJECT_MAX ? `原因最多 ${REJECT_MAX} 个字` : undefined
}

/** 后台备注：选填，最多 200 字（同 Go） */
export function noteProblem(note: string): string | undefined {
  return [...note.trim()].length > NOTE_MAX ? `备注最多 ${NOTE_MAX} 个字` : undefined
}

/** 自定义线路最多几条、每条几个字（Go reseller customLinesMax、customLineMaxLen） */
export const CUSTOM_LINES_MAX = 3
export const CUSTOM_LINE_MAX = 30

/** 地址里的筛选值：认不出的回空串（= 全部） */
export type ResellerRowKey = 'note' | 'lines' | 'clearTg' | 'clearRenew' | 'clearIntro' | 'toggle'

/**
 * 分销商行末「⋯」：备注、自定义线路（看、改、清）、清 TG 群与续费链接、暂停 / 恢复（暂停可在提示条里撤销，所以不弹确认）。行上只露「折扣」（最常改的那一项）。
 * 不能做的项照样列出，右侧写原因（不藏进悬停提示）。
 */
export function resellerRowEntries(m: Pick<Reseller, 'status' | 'telegram_url' | 'renew_url' | 'note' | 'custom_lines' | 'tagline' | 'intro'>): Array<{ key: ResellerRowKey; label: string; reason: string | null; danger?: true }> {
  return [
    { key: 'note', label: m.note ? '改备注' : '写备注', reason: null },
    { key: 'lines', label: m.custom_lines.length ? '改自定义线路' : '加自定义线路', reason: null },
    { key: 'clearTg', label: '清掉 TG 群', reason: m.telegram_url ? null : '没填 TG 群' },
    { key: 'clearRenew', label: '清掉续费链接', reason: m.renew_url ? null : '没填续费链接' },
    { key: 'clearIntro', label: '清掉简介与介绍', reason: m.tagline || m.intro ? null : '没填简介' },
    m.status === 'active' ? { key: 'toggle', label: '暂停', reason: null, danger: true } : { key: 'toggle', label: '恢复', reason: null },
  ]
}

export function parseFilter<T extends string>(raw: string | null, allowed: readonly T[]): T | '' {
  return raw !== null && (allowed as readonly string[]).includes(raw) ? (raw as T) : ''
}
