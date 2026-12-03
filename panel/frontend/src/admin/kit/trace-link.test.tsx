import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { AccountLink, IpLink, traceableIp } from './TraceLink'

describe('traceableIp', () => {
  it('收完整 IP 与网段，去掉 ::ffff: 前缀', () => {
    expect(traceableIp('203.0.113.5')).toBe('203.0.113.5')
    expect(traceableIp('::ffff:203.0.113.5')).toBe('203.0.113.5')
    expect(traceableIp('2001:db8::1')).toBe('2001:db8::1')
    expect(traceableIp('2001:db8::/64')).toBe('2001:db8::/64')
  })
  it('空值、打码、回环、带空格都不可溯源', () => {
    for (const v of [null, undefined, '', '203.0.*.*', '127.0.0.1', '::1', '0.0.0.0', 'a b']) expect(traceableIp(v)).toBeNull()
  })
})

describe('IpLink / AccountLink', () => {
  it('可溯源的 IP 渲染成链接，否则是纯文字', () => {
    expect(renderToStaticMarkup(<IpLink ip="203.0.113.5" />)).toContain('<a ')
    const plain = renderToStaticMarkup(<IpLink ip="203.0.*.*" />)
    expect(plain).not.toContain('<a ')
    expect(plain).toContain('203.0.*.*')
  })
  it('账号：有 id 用 id，邮箱次之，打码邮箱不成链接', () => {
    expect(renderToStaticMarkup(<AccountLink id="u1" email="a@b.c" />)).toContain('account=u1')
    expect(renderToStaticMarkup(<AccountLink email="a@b.c" />)).toContain('<a ')
    expect(renderToStaticMarkup(<AccountLink email="a***@b.c" />)).not.toContain('<a ')
  })
})
