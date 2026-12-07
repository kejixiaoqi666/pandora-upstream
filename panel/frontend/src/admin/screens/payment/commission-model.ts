import { formatMoney } from '../../../core/format'
import { formatShortDateTime, type Tone } from '../marketing/logic'
import type { CommissionOverview, ReviewEntry } from '../marketing/schemas'

// ---------------------------------------------------------------------------
// 佣金与提现
// ---------------------------------------------------------------------------

/** 作废原因：去掉首尾空白后按字符数 5～500；合格返回 null，否则返回提示 */
export function voidReasonError(reason: string): string | null {
  const trimmed = reason.trim()
  const len = [...trimmed].length
  if (len < 5) return '作废必须填写原因，至少 5 个字'
  if (len > 500) return '原因最多 500 个字'
  return null
}

/** 通过原因可不填；填了最多 500 字。合格返回 null，否则返回提示 */
export function approveReasonError(reason: string): string | null {
  return [...reason.trim()].length > 500 ? '原因最多 500 个字' : null
}

/**
 * 冻结期说明：未到期「冻结至 MM-DD HH:mm」；已到期「冻结期已过，通过后下一轮自动解冻」。
 * 解冻时待结科目余额不足转来的条目（underfunded）通过后解冻仍会失败、作废也冲不回，只能先核对账本，不说「会自动解冻」。
 * 受益人已注销（account_deleted）、订单已整单退回余额（order_refunded）的条目只能作废。
 */
export function freezeLabel(entry: Pick<ReviewEntry, 'frozen_until' | 'review_source'>, now: Date): string {
  if (entry.review_source === 'account_deleted') return '受益人账号已注销：只能作废，作废后冲回平台收入'
  if (entry.review_source === 'order_refunded') return '这单已退回买家余额：只能作废，作废后冲回平台收入'
  if (entry.review_source === 'underfunded') return '待结科目余额不足：通过后解冻仍会失败，作废也冲不回，请先核对账本'
  if (new Date(entry.frozen_until).getTime() <= now.getTime()) return '冻结期已过，通过后下一轮自动解冻'
  return `冻结至 ${formatShortDateTime(entry.frozen_until)}`
}

const REVIEW_TAG: Readonly<Record<ReviewEntry['review_source'], string>> = {
  same_source: '疑似同源',
  source_check: '同源检查失败',
  underfunded: '科目余额不足',
  account_deleted: '账号已注销',
  order_refunded: '订单已退款',
  other: '待复核',
}

/** 复核行上的短标签（≤ 8 字，12-06 列表行规则）；后端给的完整原因放悬停提示 */
export function reviewTag(source: ReviewEntry['review_source']): string {
  return REVIEW_TAG[source]
}

/**
 * 复核行上的冻结小字：只说冻结到什么时候。注销、退款、余额不足这几类的处理办法第二行的复核原因已经说了，
 * 完整说明在「通过」「作废」确认框里（freezeLabel），行上不再重复，返回 null。
 */
export function freezeShort(entry: Pick<ReviewEntry, 'frozen_until' | 'review_source'>, now: Date): string | null {
  if (entry.review_source === 'account_deleted' || entry.review_source === 'order_refunded' || entry.review_source === 'underfunded') return null
  if (new Date(entry.frozen_until).getTime() <= now.getTime()) return '冻结期已过'
  return `冻结至 ${formatShortDateTime(entry.frozen_until)}`
}

/** 状态映射（契约 GET v1/withdrawals）；打款只对 approved 开放 */
export function withdrawalState(status: string): { label: string; tone: Tone; canReview: boolean; canPay: boolean } {
  switch (status) {
    case 'requested':
      return { label: '待审核', tone: 'warn', canReview: true, canPay: false }
    case 'approved':
      return { label: '待打款', tone: 'neutral', canReview: false, canPay: true }
    case 'paid':
      return { label: '已打款', tone: 'neutral', canReview: false, canPay: false }
    case 'rejected':
      return { label: '已驳回', tone: 'neutral', canReview: false, canPay: false }
    default:
      return { label: status, tone: 'neutral', canReview: false, canPay: false }
  }
}

/** 四个统计（契约设计映射，formatMoney 单参） */
export function commissionStats(o: CommissionOverview): Array<{ label: string; value: string }> {
  return [
    { label: '累计佣金', value: formatMoney(o.total_earned) },
    { label: '冻结中', value: formatMoney(o.pending) },
    { label: '已提现', value: formatMoney(o.paid_out) },
    { label: '邀请注册', value: o.invited_users.toLocaleString('zh-CN') },
  ]
}
