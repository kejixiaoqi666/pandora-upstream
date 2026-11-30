import type { Application, Reseller, ResellerSettings } from './api'

// 校验口径与 settings/service/reseller.go 同字：折扣 0–9000 万分比（最多打一折），每日上限 1–2000 份。
export const DISCOUNT_BP_MAX = 9000
export const DAILY_LIMIT_MAX = 2000
const REJECT_MAX = 200
const NOTE_MAX = 200

export const APPLICATION_STATUS: Readonly<Record<Application['status'], { label: string; tone: 'warn' | 'ok' | 'neutral' }>> = {
  pending: { label: '待审核', tone: 'warn' },
  approved: { label: '已通过', tone: 'ok' },
  rejected: { label: '已驳回', tone: 'neutral' },
}

export const RESELLER_STATUS: Readonly<Record<Reseller['status'], { label: string; tone: 'ok' | 'danger' }>> = {
  active: { label: '正常', tone: 'ok' },
  suspended: { label: '已暂停', tone: 'danger' },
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
}

export function settingsToForm(s: ResellerSettings): SettingsForm {
  return { enabled: s.enabled, discount: bpToPercent(s.discount_bp), dailyLimit: String(s.daily_limit) }
}

/** 表单 → 整份请求体；不合法的项回字段错误（键与后端 422 同名） */
export function settingsBody(f: SettingsForm): { body: ResellerSettings } | { errors: Record<string, string> } {
  const errors: Record<string, string> = {}
  const bp = percentToBp(f.discount)
  if (!Number.isFinite(bp) || bp < 0 || bp > DISCOUNT_BP_MAX) errors.discount_bp = `折扣要在 0 到 ${DISCOUNT_BP_MAX / 100}% 之间`
  const limitText = f.dailyLimit.trim()
  const limit = /^\d+$/.test(limitText) ? Number(limitText) : NaN
  if (!Number.isInteger(limit) || limit < 1 || limit > DAILY_LIMIT_MAX) errors.daily_limit = `每天上限要在 1 到 ${DAILY_LIMIT_MAX} 份之间`
  if (Object.keys(errors).length > 0) return { errors }
  return { body: { enabled: f.enabled, discount_bp: bp, daily_limit: limit } }
}

/** 百分数文字 → 万分比；不合法回 NaN（与统一折扣同口径：最多两位小数） */
function percentToBp(text: string): number {
  const pct = text.trim()
  return /^\d+(\.\d{1,2})?$/.test(pct) ? Math.round(Number(pct) * 100) : NaN
}

/**
 * 专属折扣比统一折扣更优惠（统一后来调低了，或 Q11 之前设的）时，结算按统一算（同 Go 的 discountOf），
 * 列表要标出来：回标签文字「专属打 7 折未生效」；不是这种情况回空串。
 */
export function ownIgnoredText(own: number | null, unified: number | undefined): string {
  return own !== null && unified !== undefined && own > unified ? `专属${discountText(own)}未生效` : ''
}

/** 列表里一位分销商的折扣（生效值）：设了专属折扣写「专属」，比统一更优惠的写「按统一」；没设写跟的统一值 */
export function memberDiscountText(own: number | null, unified: number | undefined): string {
  if (ownIgnoredText(own, unified)) return `${discountText(unified!)}（按统一）`
  if (own !== null) return `${discountText(own)}（专属）`
  return unified === undefined ? '跟统一折扣' : `${discountText(unified)}（统一）`
}

/**
 * 专属折扣编辑框 → 请求体（同 Go 的 AdminUpdateReseller）：留空是改回跟统一折扣（null），否则 0 到统一折扣，不能比统一折扣更优惠。
 * current 是这位分销商现有的专属折扣：原样带回不拦（存量里可能比统一更优惠，只改上限时弹窗会一并带回），改成别的值才校验。
 */
export function ownDiscountBody(text: string, unified: number | undefined, current: number | null): { body: { discount_bp: number | null } } | { error: string } {
  if (text.trim() === '') return { body: { discount_bp: null } }
  const bp = percentToBp(text)
  const problem = bp === current ? undefined : discountProblem(bp, unified)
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

/** 列表里一位分销商的每天上限：设了写「专属」，没设写跟的统一值 */
export function memberDailyLimitText(own: number | null, unified: number | undefined): string {
  if (own !== null) return `每天 ${own} 份（专属）`
  return unified === undefined ? '跟统一上限' : `每天 ${unified} 份（统一）`
}

export interface ApproveBody {
  discount_bp: number | null
  daily_limit: number | null
}

/**
 * 通过申请时的条件 → 请求体（同 Go 的 Approve）：留空跟统一值；折扣 0 到统一折扣，不能比统一折扣更优惠；上限 1–2000。
 * unified 是当前统一折扣（万分比），还没读到时不在前端拦上界，交给后端。
 */
export function approveBody(discount: string, dailyLimit: string, unified: number | undefined): { body: ApproveBody } | { errors: Record<string, string> } {
  const errors: Record<string, string> = {}
  let bp: number | null = null
  if (discount.trim() !== '') {
    bp = percentToBp(discount)
    const problem = discountProblem(bp, unified)
    if (problem !== undefined) errors.discount_bp = problem
  }
  const limit = ownDailyLimitBody(dailyLimit)
  if ('error' in limit) errors.daily_limit = limit.error
  if (Object.keys(errors).length > 0 || 'error' in limit) return { errors }
  return { body: { discount_bp: bp, daily_limit: limit.body.daily_limit } }
}

/** 分销商自己的折扣（通过申请与后台手改同一口径，同 Go 的 ownDiscountProblem）：0 到统一折扣；统一折扣还没读到时只拦 90%，交给后端 */
function discountProblem(bp: number, unified: number | undefined): string | undefined {
  const max = unified ?? DISCOUNT_BP_MAX
  if (Number.isFinite(bp) && bp >= 0 && bp <= max) return undefined
  return unified === undefined ? `折扣要在 0 到 ${max / 100}% 之间` : `折扣要在 0 到统一折扣 ${max / 100}% 之间，不能比统一折扣更优惠`
}

/** 驳回原因：选填，最多 200 字（同 Go） */
export function rejectReasonProblem(reason: string): string | undefined {
  return [...reason.trim()].length > REJECT_MAX ? `原因最多 ${REJECT_MAX} 个字` : undefined
}

/** 后台备注：选填，最多 200 字（同 Go） */
export function noteProblem(note: string): string | undefined {
  return [...note.trim()].length > NOTE_MAX ? `备注最多 ${NOTE_MAX} 个字` : undefined
}

/** 地址里的筛选值：认不出的回空串（= 全部） */
export function parseFilter<T extends string>(raw: string | null, allowed: readonly T[]): T | '' {
  return raw !== null && (allowed as readonly string[]).includes(raw) ? (raw as T) : ''
}
