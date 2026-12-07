import { describe, expect, it } from 'vitest'
import { parseSpeedKbps, parseTrafficGiB } from './overrides'
import { GiB } from './sub-edit'

describe('长期覆盖的输入', () => {
  it('每期流量输入：GiB 转字节，越界或乱写报错', () => {
    expect(parseTrafficGiB(' 30 ')).toEqual({ bytes: 30 * GiB })
    expect(parseTrafficGiB('0')).toEqual({ bytes: 0 })
    expect(parseTrafficGiB('1.5')).toEqual({ bytes: 1.5 * GiB })
    expect(parseTrafficGiB('10240')).toEqual({ bytes: 10240 * GiB })
    for (const bad of ['', '-1', 'abc', '10240.01', '1e3']) expect(parseTrafficGiB(bad)).toHaveProperty('error')
  })

  it('限速输入：Mbps 转 kbps，必须大于 0、不超过 10000 Mbps', () => {
    expect(parseSpeedKbps('2')).toEqual({ kbps: 2000 })
    expect(parseSpeedKbps('0.001')).toEqual({ kbps: 1 })
    expect(parseSpeedKbps('10000')).toEqual({ kbps: 10_000_000 })
    for (const bad of ['', '0', '0.0004', '10000.001', 'x']) expect(parseSpeedKbps(bad)).toHaveProperty('error')
  })
})
