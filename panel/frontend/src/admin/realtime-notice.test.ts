import { describe, expect, it } from 'vitest'
import { isDown, realtimeNotice } from './realtime-notice'

describe('realtime notice', () => {
  it('停下（4xx，不会再连）立刻提示，不等计时', () => {
    expect(realtimeNotice('unavailable', false)).toBe('stopped')
  })

  it('连接中 / 重连中：这一段持续满 15 秒才提示', () => {
    expect(realtimeNotice('reconnecting', false)).toBeNull()
    expect(realtimeNotice('reconnecting', true)).toBe('stalled')
    // 首次就连不上：一直是 connecting，同样算
    expect(realtimeNotice('connecting', true)).toBe('stalled')
  })

  it('连上了、关着：不提示（哪怕上一段断得很久）', () => {
    expect(realtimeNotice('open', true)).toBeNull()
    expect(realtimeNotice('off', true)).toBeNull()
  })

  it('只有 connecting / reconnecting 算连不上', () => {
    expect(['off', 'connecting', 'open', 'reconnecting', 'unavailable'].filter((s) => isDown(s as never))).toEqual(['connecting', 'reconnecting'])
  })
})
