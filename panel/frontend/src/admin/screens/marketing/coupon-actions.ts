import type { Coupon } from './schemas'
import { couponState } from './logic'

// 优惠券列表的行菜单与批量操作（对照 Xboard：勾选后一键启停，行末菜单收齐常用动作）。
// 后端没有删除接口：券有兑换记录与账本引用，停用就是「作废」，所以菜单里没有删除。

export type CouponBulkKind = 'enable' | 'disable'

export const COUPON_BULK_LABEL: Record<CouponBulkKind, string> = { enable: '启用', disable: '停用' }

export interface CouponBulkPlan {
  todo: Coupon[]
  /** 已经是目标状态，或已过期、已用完不能切换的 */
  skipped: Coupon[]
}

/** 批量启停：只动「能切换」且状态不同的券，其余跳过（不当成失败） */
export function couponBulkPlan(rows: readonly Coupon[], kind: CouponBulkKind): CouponBulkPlan {
  const todo: Coupon[] = []
  const skipped: Coupon[] = []
  for (const c of rows) {
    const s = couponState(c.status)
    if (s.switchable && s.on === (kind === 'disable')) todo.push(c)
    else skipped.push(c)
  }
  return { todo, skipped }
}

export type CouponRowKey = 'detail' | 'copy' | 'enable' | 'disable'

export interface CouponRowEntry {
  key: CouponRowKey
  label: string
  /** 不能做时写原因（灰着显示） */
  reason: string | null
}

export function couponRowEntries(c: Coupon): CouponRowEntry[] {
  const s = couponState(c.status)
  const toggle: CouponRowEntry = s.on
    ? { key: 'disable', label: '停用', reason: null }
    : { key: 'enable', label: '启用', reason: s.switchable ? null : (s.tag?.label === '已过期' ? '已过期，不能再启用' : '已用完，不能再启用') }
  return [
    { key: 'detail', label: '查看规则与兑换记录', reason: null },
    { key: 'copy', label: '复制优惠码', reason: null },
    toggle,
  ]
}

/** 选中的券按行顺序拼成一行一个码，复制到剪贴板 */
export function couponCodesText(rows: readonly Pick<Coupon, 'code'>[]): string {
  return rows.map((c) => c.code).join('\n')
}

/** 批量结果的一句话（成功几张、跳过几张、失败几张及前两条原因） */
export function couponOutcomeText(kind: CouponBulkKind, o: { done: number; failed: Array<{ label: string; message: string }> }, skipped: number): { text: string; tone: 'ok' | 'danger' } {
  const parts = [`${COUPON_BULK_LABEL[kind]}成功 ${o.done} 张`]
  if (skipped > 0) parts.push(`跳过 ${skipped} 张（已是该状态或不能切换）`)
  if (o.failed.length > 0) {
    const first = o.failed
      .slice(0, 2)
      .map((f) => `${f.label}：${f.message}`)
      .join('；')
    parts.push(`失败 ${o.failed.length} 张（${first}${o.failed.length > 2 ? '…' : ''}）`)
  }
  return { text: parts.join('，'), tone: o.failed.length > 0 ? 'danger' : 'ok' }
}
