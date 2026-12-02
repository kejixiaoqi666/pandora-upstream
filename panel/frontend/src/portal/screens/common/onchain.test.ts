import { describe, expect, it } from 'vitest'
import { countdownText, networkLabel, secondsLeft, usable, type OnChainDisplay } from './onchain'

const d = (over: Partial<OnChainDisplay> = {}): OnChainDisplay => ({ address: '0x1', amount: '2.7581', token: 'USDT', network: 'polygon', expires_at: '2026-11-05T12:10:00Z', expired: false, ...over })
const NOW = Date.parse('2026-11-05T12:00:00Z')

describe('onchain', () => {
  it('链名：认识的给全称，不认识的大写', () => {
    expect(networkLabel('polygon')).toBe('Polygon')
    expect(networkLabel('BSC')).toBe('BSC（BEP20）')
    expect(networkLabel('tron')).toBe('TRON（TRC20）')
    expect(networkLabel('foo')).toBe('FOO')
  })

  it('倒计时：向上取整、不为负、没有到期时间是 null', () => {
    expect(secondsLeft('2026-11-05T12:09:59.500Z', NOW)).toBe(600)
    expect(secondsLeft('2026-11-05T11:00:00Z', NOW)).toBe(0)
    expect(secondsLeft(null, NOW)).toBeNull()
    expect(secondsLeft('x', NOW)).toBeNull()
    expect(countdownText(581)).toBe('09:41')
    expect(countdownText(0)).toBe('00:00')
  })

  it('还能不能转：渠道判超时或到期都不能', () => {
    expect(usable(d(), NOW)).toBe(true)
    expect(usable(d({ expired: true }), NOW)).toBe(false)
    expect(usable(d(), Date.parse('2026-11-05T12:10:01Z'))).toBe(false)
    expect(usable(d({ expires_at: null }), NOW)).toBe(true)
  })
})
