import { describe, expect, it } from 'vitest'
import { ApiError } from '../../../core/api-error'
import { aboveUnified, aboveUnifiedText, approveBody, discountText, memberDailyLimit, memberDiscount, memberIncome, memberSold, noteProblem, ownDailyLimitBody, ownDiscountBody, parseFilter, rejectReasonProblem, incomeDetail, resellerRowEntries, settingsBody, soldDetail, settingsToForm, unifiedFromConflict } from './logic'

describe('分销设置表单', () => {
  it('万分比与百分数互转；折扣说法', () => {
    expect(settingsToForm({ enabled: true, discount_bp: 1250, daily_limit: 200, gift_card_prefix: 'PD' })).toEqual({ enabled: true, discount: '12.5', dailyLimit: '200', prefix: 'PD' })
    expect(discountText(0)).toBe('不打折')
    expect(discountText(2000)).toBe('打 8 折')
    expect(discountText(1250)).toBe('打 8.75 折')
    expect(discountText(9000)).toBe('打 1 折')
  })

  it('整份请求体：合法时按万分比发', () => {
    expect(settingsBody({ enabled: false, discount: '12.5', dailyLimit: '300', prefix: ' gc9 ' })).toEqual({ body: { enabled: false, discount_bp: 1250, daily_limit: 300, gift_card_prefix: 'GC9' } })
    expect(settingsBody({ enabled: true, discount: ' 0 ', dailyLimit: '1', prefix: '' })).toEqual({ body: { enabled: true, discount_bp: 0, daily_limit: 1, gift_card_prefix: '' } })
  })

  it('越界与格式错误标到与后端同名的键，文案同 Go', () => {
    expect(settingsBody({ enabled: true, discount: '90.01', dailyLimit: '2001', prefix: 'PD-1' })).toEqual({
      errors: { discount_bp: '折扣要在 0 到 90% 之间', daily_limit: '每天上限要在 1 到 2000 份之间', gift_card_prefix: '卡密前缀最多 8 位，只能是字母和数字' },
    })
    expect(settingsBody({ enabled: true, discount: '1.234', dailyLimit: '1.5', prefix: 'ABCDEFGHI' })).toMatchObject({ errors: { discount_bp: expect.any(String), daily_limit: expect.any(String), gift_card_prefix: expect.any(String) } })
    expect(settingsBody({ enabled: true, discount: '', dailyLimit: '', prefix: '' })).toMatchObject({ errors: { discount_bp: expect.any(String), daily_limit: expect.any(String) } })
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
  it('留空改回统一，百分数按万分比发；范围 0–90%，比统一更优惠也能发（页面另行确认）', () => {
    expect(ownDiscountBody('  ')).toEqual({ body: { discount_bp: null } })
    expect(ownDiscountBody('20')).toEqual({ body: { discount_bp: 2000 } })
    expect(ownDiscountBody('12.5')).toEqual({ body: { discount_bp: 1250 } })
    expect(ownDiscountBody('30')).toEqual({ body: { discount_bp: 3000 } })
    expect(ownDiscountBody('90.01')).toEqual({ error: '折扣要在 0 到 90% 之间' })
    expect(ownDiscountBody('七折')).toMatchObject({ error: expect.any(String) })
  })

  it('列表说法：专属照专属算，比统一更优惠的另加提示；等于统一或统一没读到不提示', () => {
    expect(memberDiscount(1500, 2000)).toEqual({ value: '打 8.5 折', from: '专属' })
    expect(memberDiscount(3000, 2000)).toEqual({ value: '打 7 折', from: '专属，比统一更优惠' })
    expect(memberDiscount(null, 2000)).toEqual({ value: '打 8 折', from: '统一' })
    expect(memberDiscount(null, undefined)).toEqual({ value: '—', from: '统一' })
    // 统一折扣调低到 1000 后，原来不比统一优惠的 1500 也出现提示
    expect(aboveUnified(1500, 2000)).toBe(false)
    expect(aboveUnified(1500, 1000)).toBe(true)
    expect(aboveUnified(2000, 2000)).toBe(false)
    expect(aboveUnified(3000, undefined)).toBe(false)
    expect(aboveUnified(null, 0)).toBe(false)
  })

  it('确认的话按统一价算少收多少：(专属 − 统一) ÷ (10000 − 统一)', () => {
    // 统一 8 折、专属 7 折：1000 ÷ 8000 = 12.5%（错按零售价算会是 10%）
    expect(aboveUnifiedText(3000, 2000)).toBe('比统一折扣（8 折）更优惠，每单少收约 12.5%')
    expect(aboveUnifiedText(2500, 2000)).toBe('比统一折扣（8 折）更优惠，每单少收约 6.3%')
    expect(aboveUnifiedText(1000, 0)).toBe('比统一折扣（不打折）更优惠，每单少收约 10%')
    expect(aboveUnifiedText(2000, 1250)).toBe('比统一折扣（8.75 折）更优惠，每单少收约 8.6%')
  })

  it('认出后端「比统一更优惠、没确认」的 409，取当时的统一折扣', () => {
    const conflict = (fields: Record<string, string>) => new ApiError({ status: 409, code: 'conflict', message: 'x', fields, retryable: false })
    expect(unifiedFromConflict(conflict({ reason: 'discount_above_unified', unified_discount_bp: '1000' }))).toBe(1000)
    expect(unifiedFromConflict(conflict({ reason: 'other' }))).toBeUndefined()
    expect(unifiedFromConflict(new Error('x'))).toBeUndefined()
  })
})

describe('通过申请时的条件', () => {
  it('留空跟统一；折扣 0–90%，比统一更优惠也能发', () => {
    expect(approveBody('', ' ')).toEqual({ body: { discount_bp: null, daily_limit: null } })
    expect(approveBody('15', '30')).toEqual({ body: { discount_bp: 1500, daily_limit: 30 } })
    expect(approveBody('0', '')).toEqual({ body: { discount_bp: 0, daily_limit: null } })
    expect(approveBody('30', '')).toEqual({ body: { discount_bp: 3000, daily_limit: null } })
    expect(approveBody('91', '')).toMatchObject({ errors: { discount_bp: expect.stringContaining('90%') } })
  })

  it('每天上限 1–2000 的整数', () => {
    expect(approveBody('', '0')).toMatchObject({ errors: { daily_limit: expect.stringContaining('1 到 2000') } })
    expect(approveBody('', '2001')).toMatchObject({ errors: { daily_limit: expect.any(String) } })
    expect(approveBody('', '1.5')).toMatchObject({ errors: { daily_limit: expect.any(String) } })
  })

  it('专属上限编辑框与列表说法', () => {
    expect(ownDailyLimitBody('')).toEqual({ body: { daily_limit: null } })
    expect(ownDailyLimitBody(' 80 ')).toEqual({ body: { daily_limit: 80 } })
    expect(ownDailyLimitBody('2001')).toMatchObject({ error: expect.any(String) })
    expect(memberDailyLimit(50, 200)).toEqual({ value: '50 份', from: '专属' })
    expect(memberDailyLimit(null, 200)).toEqual({ value: '200 份', from: '统一' })
    expect(memberDailyLimit(null, undefined)).toEqual({ value: '—', from: '统一' })
  })
})

describe('resellerRowEntries', () => {
  it('keeps every action in the menu and says why the unavailable ones cannot run', () => {
    expect(resellerRowEntries({ status: 'active', telegram_url: '', renew_url: '', note: '', custom_lines: [], tagline: '', intro: '' }).map((e) => [e.label, e.reason])).toEqual([
      ['写备注', null],
      ['加自定义线路', null],
      ['清掉 TG 群', '没填 TG 群'],
      ['清掉续费链接', '没填续费链接'],
      ['清掉简介与介绍', '没填简介'],
      ['暂停', null],
    ])
    const suspended = resellerRowEntries({ status: 'suspended', telegram_url: 'https://t.me/x', renew_url: 'https://shop.example.test/', note: '月结', custom_lines: ['官网 a.example.test'], tagline: '', intro: '周末也回消息' })
    expect(suspended.map((e) => [e.label, e.reason])).toEqual([
      ['改备注', null],
      ['改自定义线路', null],
      ['清掉 TG 群', null],
      ['清掉续费链接', null],
      ['清掉简介与介绍', null],
      ['恢复', null],
    ])
    expect(resellerRowEntries({ status: 'active', telegram_url: '', renew_url: '', note: '', custom_lines: [], tagline: '', intro: '' })[5]?.danger).toBe(true)
    expect(suspended[5]?.danger).toBeUndefined()
  })
})

describe('分销商卖出与收益', () => {
  const t = (opened: number, renewed: number, spent: number, refunded: number) => ({ opened, renewed, spent, refunded })
  it('份数是开通加续费；收益是付款减销毁退回，本月可以是负的', () => {
    const sales = { all: t(12, 5, 4080, 300), month: t(0, 1, 240, 720) }
    expect(memberSold(sales)).toEqual({ value: '17 份', from: '本月 1 份' })
    expect(memberIncome(sales)).toEqual({ value: '¥37.80', from: '本月 -¥4.80' })
    expect(soldDetail(sales.all)).toBe('17 份（开通 12、续费 5）')
    expect(incomeDetail(sales.all)).toBe('¥37.80（付款 ¥40.80，退回 ¥3.00）')
    expect(incomeDetail(t(2, 0, 4800, 0))).toBe('¥48.00')
  })
  it('从没卖过只写横线', () => {
    const none = { all: t(0, 0, 0, 0), month: t(0, 0, 0, 0) }
    expect(memberSold(none)).toEqual({ value: '—', from: '' })
    expect(memberIncome(none)).toEqual({ value: '—', from: '' })
  })
})
