// 收入调整（报表口径，只追加）：表单、校验、请求体与列表显示（12-07 从 logic.ts 拆出，只搬不改）

import { formatDateTime, formatMoney, localDate } from '../../../core/format'
import { parseYuan, type Tone } from '../users/logic'
import type { Adjustment } from './schemas'
import { REASON_MAX, reasonProblem } from './logic'
import type { Fields } from './logic'

// ===========================================================================
// 收入调整（报表口径，只追加）
// ===========================================================================
const ADJUST_MAX = 1_000_000_000_000

export interface AdjustForm {
  amount: string
  reason: string
  /** YYYY-MM-DD，空 = 租户今天 */
  effectiveOn: string
}

export const emptyAdjust = (): AdjustForm => ({ amount: '', reason: '', effectiveOn: '' })

/** 本地日期 YYYY-MM-DD：生效日输入框的上限（租户今天由后端最终判定） */
export function todayLocal(now: Date = new Date()): string {
  return localDate(now)
}

export function adjustProblems(f: AdjustForm, today: string): Fields {
  const out: Fields = {}
  const cents = parseYuan(f.amount)
  if (cents === null) out.amount = '金额写成 +312.40 或 -12，最多两位小数，不能为 0'
  else if (Math.abs(cents) > ADJUST_MAX) out.amount = '调整金额必须非零且绝对值不超过 100 亿'
  const reason = reasonProblem(f.reason, '调整原因')
  if (reason) out.reason = reason
  if (f.effectiveOn && !/^\d{4}-\d{2}-\d{2}$/.test(f.effectiveOn)) out.effective_on = '日期格式应为 YYYY-MM-DD'
  else if (f.effectiveOn > today) out.effective_on = '生效日期不能晚于今天'
  return out
}

export function adjustBody(f: AdjustForm) {
  return { amount: parseYuan(f.amount) ?? 0, reason: f.reason.trim(), ...(f.effectiveOn ? { effective_on: f.effectiveOn } : {}) }
}

export function adjustmentView(a: Adjustment) {
  const reversal = a.reversal_of !== undefined
  return {
    amount: `${a.amount > 0 ? '+' : '−'}${formatMoney(Math.abs(a.amount))}`,
    tone: (a.amount < 0 ? 'danger' : 'neutral') as Tone,
    meta: `${a.created_by_email ?? '已删除的账号'} · ${formatDateTime(a.created_at)}`,
    /** 冲销单与已冲销的都不能再冲销（后端 409） */
    state: reversal ? ('reversal' as const) : a.reversed ? ('reversed' as const) : ('open' as const),
  }
}

/** 冲销原因的默认值：「冲销：」+ 原因（原因 ≥ 5 字，拼出来必然够长），截到 500 字 */
export function reverseReason(a: Pick<Adjustment, 'reason'>): string {
  return [...`冲销：${a.reason}`].slice(0, REASON_MAX).join('')
}
