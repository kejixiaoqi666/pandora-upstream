import { describe, expect, it } from 'vitest'
import { collectDevice } from './device-probe'

const env = (over: Partial<NonNullable<Parameters<typeof collectDevice>[0]>> = {}) => ({
  navigator: { platform: 'MacIntel', hardwareConcurrency: 10 },
  screen: { width: 1512, height: 982 },
  devicePixelRatio: 2,
  timezone: () => 'Asia/Shanghai',
  ...over,
})

describe('设备特征收集', () => {
  it('按后端 deviceKey 的格式收集', () => {
    expect(collectDevice(env())).toEqual({ platform: 'MacIntel', screen: '1512x982@2', cores: 10, timezone: 'Asia/Shanghai' })
    expect(collectDevice(env({ devicePixelRatio: 1 })).screen).toBe('1512x982')
    expect(collectDevice(env({ devicePixelRatio: 1.25 })).screen).toBe('1512x982@1.25')
  })

  it('不认的值置空，不让后端 422', () => {
    const got = collectDevice(
      env({
        navigator: { platform: 'Linux <x86_64>', hardwareConcurrency: 0 },
        screen: { width: 0, height: 0 },
        timezone: () => {
          throw new Error('no Intl')
        },
      }),
    )
    expect(got).toEqual({ platform: 'Linux x86_64', screen: '', cores: 0, timezone: '' })
    expect(collectDevice(env({ timezone: () => 'Asia/上海' })).timezone).toBe('')
  })
})
