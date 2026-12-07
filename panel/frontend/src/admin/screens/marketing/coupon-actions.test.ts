import { describe, expect, it } from 'vitest'
import { couponBulkPlan, couponCodesText, couponOutcomeText, couponRowEntries } from './coupon-actions'
import type { Coupon } from './schemas'

const c = (code: string, status: string): Coupon => ({ id: code, code, status }) as unknown as Coupon

describe('优惠券批量启停', () => {
  const rows = [c('A', 'active'), c('B', 'paused'), c('C', 'expired'), c('D', 'exhausted')]

  it('停用只动启用中的，启用只动已停用的，过期与用完的跳过', () => {
    expect(couponBulkPlan(rows, 'disable')).toMatchObject({ todo: [rows[0]], skipped: [rows[1], rows[2], rows[3]] })
    expect(couponBulkPlan(rows, 'enable')).toMatchObject({ todo: [rows[1]], skipped: [rows[0], rows[2], rows[3]] })
  })

  it('行菜单：启用中给「停用」，已停用给「启用」，过期用完的灰着写原因', () => {
    expect(couponRowEntries(rows[0]!).map((e) => e.key)).toEqual(['detail', 'copy', 'disable'])
    expect(couponRowEntries(rows[1]!).at(-1)).toMatchObject({ key: 'enable', reason: null })
    expect(couponRowEntries(rows[2]!).at(-1)).toMatchObject({ key: 'enable', reason: '已过期，不能再启用' })
    expect(couponRowEntries(rows[3]!).at(-1)).toMatchObject({ key: 'enable', reason: '已用完，不能再启用' })
  })

  it('复制与结果文案', () => {
    expect(couponCodesText(rows.slice(0, 2))).toBe('A\nB')
    expect(couponOutcomeText('disable', { done: 2, failed: [] }, 1)).toEqual({ text: '停用成功 2 张，跳过 1 张（已是该状态或不能切换）', tone: 'ok' })
    expect(couponOutcomeText('enable', { done: 1, failed: [{ label: 'X', message: '失败' }] }, 0).tone).toBe('danger')
  })
})
