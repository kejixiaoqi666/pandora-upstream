// 用户详情「邀请与佣金」页签的纯函数：条目状态、级别、佣金口径的说法
import { formatDateTime, formatMoney } from '../../../core/format'
import { withdrawalState } from '../payment/commission-model'
import type { CommissionEntry, UserCommission } from './queries'

/** 佣金条目现在的状态：冻结中写到哪天，待复核、已解冻、已作废各一句 */
export function entryStateLabel(e: Pick<CommissionEntry, 'status' | 'under_review' | 'frozen_until'>, now: Date): string {
  if (e.status === 'voided') return '已作废'
  if (e.status === 'available') return '已解冻'
  if (e.status === 'pending') {
    if (e.under_review) return '待复核'
    return new Date(e.frozen_until).getTime() > now.getTime() ? `冻结至 ${formatDateTime(e.frozen_until).slice(0, 10)}` : '即将解冻'
  }
  return e.status
}

/** 级别：第 1 级是直接邀请的人付款，多级分销开着时才会有第 2、3 级 */
export function levelLabel(level: number, sharePercent: number): string {
  if (level <= 1) return sharePercent > 0 && sharePercent < 100 ? `直接邀请 · ${sharePercent}%` : '直接邀请'
  return `第 ${level} 级 · ${sharePercent}%`
}

/** 佣金口径：比例（含这个人单独设置的）和计佣范围 */
export function termsLabel(s: Pick<UserCommission['summary'], 'rate_percent' | 'scope'>): string {
  if (s.rate_percent <= 0) return '不计佣（比例 0%）'
  return `${s.rate_percent}% · ${s.scope === 'first_order' ? '只算首单' : '每笔订单'}`
}

/** 页签上方的汇总格 */
export function commissionStats(s: UserCommission['summary']): Array<{ label: string; value: string }> {
  return [
    { label: '邀请人数', value: String(s.invitees) },
    { label: '付费好友', value: String(s.paid_invitees) },
    { label: '累计佣金', value: formatMoney(s.total_earned) },
    { label: '冻结中', value: formatMoney(s.pending) },
    { label: '可提现', value: formatMoney(s.available) },
    { label: '提现中', value: formatMoney(s.withdrawing) },
    { label: '已提现', value: formatMoney(s.settled) },
  ]
}

/** 提现状态叫法与「支付 › 佣金与提现」同一份 */
export const withdrawalLabel = (status: string): string => withdrawalState(status).label
