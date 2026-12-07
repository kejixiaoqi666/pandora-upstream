// 加时长与加流量：可加的订阅、救回、天数与 GB 的输入解析（12-07 从 logic.ts 拆出，只搬不改）

import { GIB } from '../../../core/format'
import type { SubscriptionRow } from './queries'
import { DAY, expiredDays } from './logic'

// ===========================================================================
// 加时长：POST v1/subscriptions/{id}/extend，口径与后端 billing.subscriptionExtendable、
// validateAdminExtend、extendSubscriptionTx 一致
// ===========================================================================
export const EXTEND_DAYS_MAX = 3650

export const EXTEND_PRESETS = [7, 30, 90] as const

/** 这次加时长是不是「救回」：已过期（状态或周期末），要二次确认 */
export function isRescue<T extends Pick<SubscriptionRow, 'status' | 'current_period_end'>>(s: T, now: Date): boolean {
  return s.status === 'expired' || expiredDays(s.current_period_end, now) !== null
}

/** 天数：1 到 3650 的整数，否则 null（后端 fields.days） */
export function parseExtendDays(input: string): number | null {
  const v = input.trim()
  if (!/^\d{1,4}$/.test(v)) return null
  const n = Number(v)
  return n >= 1 && n <= EXTEND_DAYS_MAX ? n : null
}

/** 预计新到期：从「原到期」与「现在」里更晚的那个起算，加 days 个 24 小时（后端按 UTC 加天） */
export function extendedEnd(periodEnd: string, days: number, now: Date): Date {
  const base = Math.max(new Date(periodEnd).getTime(), now.getTime())
  return new Date(base + days * DAY)
}

// ===========================================================================
// 加流量：POST v1/subscriptions/{id}/traffic-pack（路径沿用旧名），按 GB 填、提交字节
// ===========================================================================

/** 一次最多 10240 GB（后端上限 10 TiB，fields.bytes） */
export const GRANT_GB_MAX = 10240

export const GRANT_GB_PRESETS = [10, 50, 100] as const

/** GB 数：1 到 10240 的整数，换成字节；否则 null */
export function parseGrantGB(input: string): number | null {
  const v = input.trim()
  if (!/^\d{1,5}$/.test(v)) return null
  const n = Number(v)
  return n >= 1 && n <= GRANT_GB_MAX ? n * GIB : null
}
