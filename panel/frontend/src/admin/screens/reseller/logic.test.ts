import { describe, expect, it } from 'vitest'
import { approveBody, discountText, memberDailyLimitText, memberDiscountText, noteProblem, ownIgnoredText, ownDailyLimitBody, ownDiscountBody, parseFilter, rejectReasonProblem, settingsBody, settingsToForm } from './logic'

describe('分销设置表单', () => {
  it('万分比与百分数互转；折扣说法', () => {
    expect(settingsToForm({ enabled: true, discount_bp: 1250, daily_limit: 200 })).toEqual({ enabled: true, discount: '12.5', dailyLimit: '200' })
    expect(discountText(0)).toBe('不打折')
    expect(discountText(2000)).toBe('打 8 折')
    expect(discountText(1250)).toBe('打 8.75 折')
    expect(discountText(9000)).toBe('打 1 折')
  })

  it('整份请求体：合法时按万分比发', () => {
    expect(settingsBody({ enabled: false, discount: '12.5', dailyLimit: '300' })).toEqual({ body: { enabled: false, discount_bp: 1250, daily_limit: 300 } })
    expect(settingsBody({ enabled: true, discount: ' 0 ', dailyLimit: '1' })).toEqual({ body: { enabled: true, discount_bp: 0, daily_limit: 1 } })
  })

  it('越界与格式错误标到与后端同名的键，文案同 Go', () => {
    expect(settingsBody({ enabled: true, discount: '90.01', dailyLimit: '2001' })).toEqual({
      errors: { discount_bp: '折扣要在 0 到 90% 之间', daily_limit: '每天上限要在 1 到 2000 份之间' },
    })
    expect(settingsBody({ enabled: true, discount: '1.234', dailyLimit: '1.5' })).toMatchObject({ errors: { discount_bp: expect.any(String), daily_limit: expect.any(String) } })
    expect(settingsBody({ enabled: true, discount: '', dailyLimit: '' })).toMatchObject({ errors: { discount_bp: expect.any(String), daily_limit: expect.any(String) } })
  })

  it('驳回原因与备注选填、最多 200 字', () => {
    expect(rejectReasonProblem('')).toBeUndefined()
    expect(rejectReasonProblem('字'.repeat(200))).toBeUndefined()
    expect(rejectReasonProblem('字'.repeat(201))).toBe('原因最多 200 个字')
    expect(noteProblem('字'.repeat(201))).toBe('备注最多 200 个字')
  })

  it('地址筛选只认登记的值', () => {
    expect(parseFilter('active', ['active', 'suspended'] as const)).toBe('active')
    expect(parseFilter('x', ['active'] as const)).toBe('')
    expect(parseFilter(null, ['active'] as const)).toBe('')
  })
})

describe('专属折扣', () => {
  it('留空改回统一，百分数按万分比发；同通过申请，不能比统一折扣更优惠', () => {
    expect(ownDiscountBody('  ', 2000, 1500)).toEqual({ body: { discount_bp: null } })
    expect(ownDiscountBody('20', 2000, null)).toEqual({ body: { discount_bp: 2000 } })
    expect(ownDiscountBody('12.5', 2000, null)).toEqual({ body: { discount_bp: 1250 } })
    expect(ownDiscountBody('20.01', 2000, null)).toMatchObject({ error: expect.stringContaining('不能比统一折扣更优惠') })
    expect(ownDiscountBody('七折', 2000, null)).toMatchObject({ error: expect.any(String) })
    // 统一折扣没读到：只拦 90%
    expect(ownDiscountBody('50', undefined, null)).toEqual({ body: { discount_bp: 5000 } })
    expect(ownDiscountBody('90.01', undefined, null)).toMatchObject({ error: expect.stringContaining('90%') })
  })

  it('存量里比统一更优惠的专属折扣原样带回不拦，改成别的更优惠的值才拦', () => {
    expect(ownDiscountBody('30', 2000, 3000)).toEqual({ body: { discount_bp: 3000 } })
    expect(ownDiscountBody('25', 2000, 3000)).toMatchObject({ error: expect.stringContaining('不能比统一折扣更优惠') })
  })

  it('列表说法：专属优先，没设写跟的统一值', () => {
    expect(memberDiscountText(1500, 2000)).toBe('打 8.5 折（专属）')
    expect(memberDiscountText(null, 2000)).toBe('打 8 折（统一）')
    expect(memberDiscountText(null, undefined)).toBe('跟统一折扣')
    // 专属比统一更优惠：按统一算（同 Go 的 discountOf），另标「未生效」；等于统一不算
    expect(memberDiscountText(3000, 2000)).toBe('打 8 折（按统一）')
    expect(ownIgnoredText(3000, 2000)).toBe('专属打 7 折未生效')
    expect(memberDiscountText(2000, 2000)).toBe('打 8 折（专属）')
    expect(ownIgnoredText(2000, 2000)).toBe('')
    expect(ownIgnoredText(3000, undefined)).toBe('')
  })
})

describe('通过申请时的条件', () => {
  it('留空跟统一；折扣不能比统一折扣更优惠，正好等于可以', () => {
    expect(approveBody('', ' ', 2000)).toEqual({ body: { discount_bp: null, daily_limit: null } })
    expect(approveBody('15', '30', 2000)).toEqual({ body: { discount_bp: 1500, daily_limit: 30 } })
    expect(approveBody('20', '', 2000)).toEqual({ body: { discount_bp: 2000, daily_limit: null } })
    expect(approveBody('0', '', 2000)).toEqual({ body: { discount_bp: 0, daily_limit: null } })
    // 20.01% 在 0–90% 之内，但比统一 20% 更优惠
    expect(approveBody('20.01', '', 2000)).toMatchObject({ errors: { discount_bp: expect.stringContaining('不能比统一折扣更优惠') } })
    expect(approveBody('5', '', 0)).toMatchObject({ errors: { discount_bp: expect.any(String) } })
  })

  it('每天上限 1–2000 的整数；统一折扣没读到时只拦 90%', () => {
    expect(approveBody('', '0', 2000)).toMatchObject({ errors: { daily_limit: expect.stringContaining('1 到 2000') } })
    expect(approveBody('', '2001', 2000)).toMatchObject({ errors: { daily_limit: expect.any(String) } })
    expect(approveBody('', '1.5', 2000)).toMatchObject({ errors: { daily_limit: expect.any(String) } })
    expect(approveBody('50', '', undefined)).toEqual({ body: { discount_bp: 5000, daily_limit: null } })
    expect(approveBody('91', '', undefined)).toMatchObject({ errors: { discount_bp: expect.stringContaining('90%') } })
  })

  it('专属上限编辑框与列表说法', () => {
    expect(ownDailyLimitBody('')).toEqual({ body: { daily_limit: null } })
    expect(ownDailyLimitBody(' 80 ')).toEqual({ body: { daily_limit: 80 } })
    expect(ownDailyLimitBody('2001')).toMatchObject({ error: expect.any(String) })
    expect(memberDailyLimitText(50, 200)).toBe('每天 50 份（专属）')
    expect(memberDailyLimitText(null, 200)).toBe('每天 200 份（统一）')
    expect(memberDailyLimitText(null, undefined)).toBe('跟统一上限')
  })
})
