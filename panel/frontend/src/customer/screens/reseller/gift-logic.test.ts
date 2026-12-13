import { describe, expect, it } from 'vitest'
import { giftCodesText, giftFileName, giftRefundSummary, giftTailQuery, giftWhen, parseGiftCount } from './gift-logic'

describe('gift-logic', () => {
  it('卡号末尾与 Go 同口径：去掉横线、空白、前缀，转大写，取最后 4 位', () => {
    expect(giftTailQuery(' pd-ab c9 ')).toBe('ABC9')
    expect(giftTailQuery('PD-7K3M-Q9XA-2BHC-w5rt')).toBe('W5RT')
    expect(giftTailQuery('-_')).toBe('')
  })

  it('复制文本第一行是兑换页，没有兑换页时只有卡密', () => {
    expect(giftCodesText(['A', 'B'], 'https://r.example.test/redeem')).toBe('兑换页：https://r.example.test/redeem\nA\nB\n')
    expect(giftCodesText(['A'], '')).toBe('A\n')
  })

  it('张数只收 1–200 的整数', () => {
    expect(parseGiftCount(' 200 ')).toEqual({ count: 200 })
    for (const bad of ['0', '201', '1.5', '-3', '']) expect(parseGiftCount(bad)).toHaveProperty('error')
  })

  it('文件名换掉不能进文件名的字符', () => {
    expect(giftFileName('月卡/100 G', 3)).toBe('礼品卡-月卡_100_G-3张.txt')
  })

  it('时间说明按状态取对应时刻；退款摘要按套餐归组', () => {
    const fmt = (iso: string) => iso.slice(5, 10)
    const c = { created_at: '2026-12-01T00:00Z', revealed_at: '2026-12-02T00:00Z', redeemed_at: '2026-12-03T00:00Z', voided_at: null }
    expect(giftWhen({ ...c, status: 'redeemed' }, fmt)).toBe('兑换于 12-03')
    expect(giftWhen({ ...c, status: 'revealed' }, fmt)).toBe('取出于 12-02')
    expect(giftRefundSummary([{ plan_name: '月卡', tail: 'AAAA' }, { plan_name: '季卡', tail: 'BBBB' }, { plan_name: '月卡', tail: 'CCCC' }])).toBe('月卡 2 张：尾号 AAAA、CCCC；季卡 1 张：尾号 BBBB')
  })
})
