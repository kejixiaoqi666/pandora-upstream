import { describe, expect, it } from 'vitest'
import { minLine, usdtTransferNote } from './fee'

describe('minLine', () => {
  it('格式化为最低付款额提示', () => {
    expect(minLine({ min_amount: 2000 })).toBe('这个付款方式最低 ¥20.00')
  })
})

describe('usdtTransferNote', () => {
  it('只有链上 USDT 才有提醒', () => {
    expect(usdtTransferNote({ method: 'usdt.polygon' })).toContain('到账数量')
    expect(usdtTransferNote({ method: 'usdt.bsc' })).not.toBeNull()
    expect(usdtTransferNote({ method: 'alipay' })).toBeNull()
  })
})
