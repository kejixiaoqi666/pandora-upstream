import { describe, expect, it } from 'vitest'
import { portalUrl } from './site'

describe('portalUrl（侧栏「打开用户端」）', () => {
  it('用主域名的根：存的值优先，空就用配置值', () => {
    expect(portalUrl({ url: 'https://shop.example.test/', url_fallback: 'https://panel.example.test' })).toBe('https://shop.example.test/')
    expect(portalUrl({ url: '  ', url_fallback: 'https://panel.example.test:8443' })).toBe('https://panel.example.test:8443/')
  })
  it('只取源，不带路径', () => {
    expect(portalUrl({ url: 'https://shop.example.test/x/y', url_fallback: '' })).toBe('https://shop.example.test/')
  })
  it('没加载、两个都空、不是 http(s) 时退回 ../', () => {
    expect(portalUrl(undefined)).toBe('../')
    expect(portalUrl({ url: '', url_fallback: '' })).toBe('../')
    expect(portalUrl({ url: 'javascript:alert(1)', url_fallback: '' })).toBe('../')
    expect(portalUrl({ url: 'not a url', url_fallback: '' })).toBe('../')
  })
})
