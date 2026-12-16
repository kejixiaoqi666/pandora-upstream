import { describe, expect, it } from 'vitest'
import { giftAddress, giftGroup, giftCanCancel, giftCodesText, giftFileName, giftRefundSummary, giftStatusText, giftTailQuery, giftWhen, parseGiftCount } from './gift-logic'

describe('gift-logic', () => {
  it('旧卡即使兑换时扣款也不能跟新码一起取出，平台地址缺失不回退到自定义域名', () => {
    const fresh = { shop_managed: true, pay_on_redeem: true }
    const old = { shop_managed: false, pay_on_redeem: true }
    expect(giftGroup(fresh)).not.toBe(giftGroup(old))
    expect(giftGroup(old)).not.toBe(giftGroup({ ...old, pay_on_redeem: false }))
    expect(giftAddress([fresh], 'custom', 'platform')).toBe('custom')
    expect(giftAddress([old], 'custom', 'platform')).toBe('platform')
    expect(giftAddress([fresh, old], 'custom', '')).toBe('')
  })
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
    expect(giftFileName('月卡/100 G', 3)).toBe('兑换码-月卡_100_G-3张.txt')
  })

  it('新卡取出后仍可作废，旧卡只能退没取出的', () => {
    for (const pay_on_redeem of [true, false]) {
      expect(giftCanCancel({ status: 'stock', pay_on_redeem })).toBe(true)
      expect(giftCanCancel({ status: 'revealed', pay_on_redeem })).toBe(pay_on_redeem)
      expect(giftCanCancel({ status: 'redeemed', pay_on_redeem })).toBe(false)
      expect(giftCanCancel({ status: 'voided', pay_on_redeem })).toBe(false)
      expect(giftStatusText('voided', pay_on_redeem)).toBe(pay_on_redeem ? '已作废' : '已退款')
    }
  })

  it('时间说明按状态取对应时刻；退款摘要按套餐归组', () => {
    const fmt = (iso: string) => iso.slice(5, 10)
    const c = { pay_on_redeem: true, created_at: '2026-12-01T00:00Z', revealed_at: '2026-12-02T00:00Z', redeemed_at: '2026-12-03T00:00Z', voided_at: null }
    expect(giftWhen({ ...c, status: 'redeemed' }, fmt)).toBe('兑换于 12-03')
    expect(giftWhen({ ...c, status: 'revealed' }, fmt)).toBe('取出于 12-02')
    expect(giftRefundSummary([{ plan_name: '月卡', tail: 'AAAA' }, { plan_name: '季卡', tail: 'BBBB' }, { plan_name: '月卡', tail: 'CCCC' }])).toBe('月卡 2 张：尾号 AAAA、CCCC；季卡 1 张：尾号 BBBB')
  })
})
