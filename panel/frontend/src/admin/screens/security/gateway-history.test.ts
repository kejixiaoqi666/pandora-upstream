import { describe, expect, it } from 'vitest'
import { gatewayEvidenceText, gatewayHistoryResponse, sourceQuality, sourceText } from './gateway-history'

describe('gateway history source evidence', () => {
  it('marks loopback including mapped IPv6 without trusting it', () => {
    for (const ip of ['127.0.0.1', '127.99.144.44', '::1', '::ffff:127.0.0.1']) {
      expect(sourceQuality(ip)).toBe('loopback')
      expect(sourceText(ip)).toContain('真实来源未记录')
    }
    expect(sourceQuality('198.51.100.2')).toBe('recorded')
    expect(sourceText('')).toBe('真实来源未记录')
  })
  it('嵌套归档的 UA 字段不展示原文，家族和网关处置照常展示，原证据不变', () => {
    const ua = 'ExampleClient/1.0 (example device)'
    const evidence = { action: 'allow', details: [{ 'User-Agent': ua, ua_family: 'clash' }, { raw_ua: ua }] }
    const text = gatewayEvidenceText(evidence)
    expect(text).not.toContain(ua)
    expect(JSON.parse(text)).toEqual({ action: 'allow', details: [{ 'User-Agent': '（已隐藏原始 UA）', ua_family: 'clash' }, { raw_ua: '（已隐藏原始 UA）' }] })
    expect(evidence.details[0]!['User-Agent']).toBe(ua)
  })
  it('accepts empty history but not missing contract fields', () => {
    expect(gatewayHistoryResponse.parse({ summary: { total: 0, recorded: 0, loopback: 0, private: 0, unknown: 0, linked: 0, anonymous: 0, accounts: 0 }, rows: [], total: 0 })).toEqual({ summary: { total: 0, recorded: 0, loopback: 0, private: 0, unknown: 0, linked: 0, anonymous: 0, accounts: 0 }, rows: [], total: 0 })
    expect(() => gatewayHistoryResponse.parse({ rows: [{}], total: 1 })).toThrow()
  })
})
