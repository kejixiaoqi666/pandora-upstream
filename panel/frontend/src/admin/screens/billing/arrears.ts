// 待处理到账：筛选、状态与种类叫法、原因与天数（12-07 从 logic.ts 拆出，只搬不改）

import type { Tone } from '../users/logic'
import type { LateCase, LateKind, LateStatus } from './schemas'

// ===========================================================================
// 待处理到账（保留规则 6）：订单取消后才到账、续费或变更时订阅已结束、或超额扣款的钱，平台欠用户的
// ===========================================================================
export const LATE_FILTERS = [
  ['all', '全部', ''],
  ['suspense', '待处理', 'suspense'],
  ['applied', '已转入余额', 'applied'],
  ['refunded', '渠道已退款', 'refunded'],
] as const

export type LateFilter = (typeof LATE_FILTERS)[number][0]

/** 地址上的 s → 筛选；不认识或没有时默认只看待处理 */
export function lateFilterOf(v: string | null): LateFilter {
  if (v === 'all') return 'all'
  if (v === 'applied') return 'applied'
  if (v === 'refunded') return 'refunded'
  if (v === 'suspense') return 'suspense'
  return 'suspense'
}

/** 筛选 → 地址上的 s：默认的「待处理」不写进地址 */
export function lateFilterQuery(f: LateFilter): string | undefined {
  if (f === 'suspense') return undefined
  return f
}

export const LATE_STATUS_VIEW: Record<LateStatus, { label: string; tone: Tone }> = {
  suspense: { label: '待处理', tone: 'warn' },
  applied: { label: '已转入余额', tone: 'neutral' },
  refunded: { label: '渠道已退款', tone: 'neutral' },
}

export const LATE_KIND_LABELS: Record<LateKind, string> = {
  released_order: '订单取消后到账',
  excess_capture: '超额扣款',
  ineligible_subscription: '订阅已结束后到账',
  archived_plan: '套餐归档后到账',
  refund_before_success: '退款通知先于付款到账',
}

export function lateKindLabel(k: LateKind): string {
  return LATE_KIND_LABELS[k]
}

export function lateReason(c: Pick<LateCase, 'case_kind' | 'order_no'>): string {
  return `${LATE_KIND_LABELS[c.case_kind]} · ${c.order_no}`
}

/** 账龄：now − received_at，整天 */
export function ageDays(receivedAt: string, now: Date): number {
  const ms = now.getTime() - Date.parse(receivedAt)
  return Number.isFinite(ms) ? Math.max(0, Math.floor(ms / 86_400_000)) : 0
}
