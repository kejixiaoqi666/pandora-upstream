import { describe, expect, it } from 'vitest'
import {
  applyProxyForm,
  emptyProxyForm,
  groupSettingsError,
  proxySettingsError,
  sendThroughProblem,
  withSendThrough,
  splitGroupMembers,
  outboundKindLabel,
  parseProxyLink,
  parseSettings,
  proxyFormError,
  proxyFormFrom,
  proxyFormUsable,
  proxyKindOf,
  switchProxyKind,
} from './outboundProxy'

describe('proxy outbound kind', () => {
  it('maps type + tls to the kind shown in the UI', () => {
    expect(proxyKindOf('socks', {})).toBe('socks5')
    expect(proxyKindOf('http', {})).toBe('http')
    expect(proxyKindOf('http', { tls: true })).toBe('https')
    expect(proxyKindOf('http', { tls: { enabled: true } })).toBe('https')
    expect(proxyKindOf('shadowsocks', {})).toBe('shadowsocks')
    expect(proxyKindOf('vless', {})).toBeNull()
  })

  it('labels list rows and flags types the node cannot dial', () => {
    expect(outboundKindLabel('socks', '{}')).toBe('SOCKS5')
    expect(outboundKindLabel('http', '{"tls":true}')).toBe('HTTPS')
    expect(outboundKindLabel('http', '{"tls":false}')).toBe('HTTP')
    expect(outboundKindLabel('wireguard', '{}')).toBe('wireguard（节点端不支持）')
  })
})

describe('proxy form <-> settings', () => {
  it('writes exactly the keys the node reads and keeps unrelated keys', () => {
    const form = { ...emptyProxyForm(), server: ' proxy.example.com ', port: '1080', username: 'u', password: 'p@ss' }
    expect(applyProxyForm('socks5', form, { alpn: ['h2'], tls: true, server_name: 'old', insecure: true })).toEqual({
      server: 'proxy.example.com',
      server_port: 1080,
      username: 'u',
      password: 'p@ss',
      alpn: ['h2'],
    })
    expect(applyProxyForm('https', { ...form, sni: 'sni.example.com', insecure: true }, {})).toEqual({
      server: 'proxy.example.com',
      server_port: 1080,
      username: 'u',
      password: 'p@ss',
      tls: true,
      server_name: 'sni.example.com',
      insecure: true,
    })
  })

  it('reads the form back from settings, including the port alias and sni alias', () => {
    expect(proxyFormFrom({ server: 's', port: '8080', sni: 'x', insecure: true })).toEqual({ server: 's', port: '8080', username: '', password: '', sni: 'x', insecure: true })
    expect(proxyFormFrom({})).toEqual(emptyProxyForm())
  })

  it('keeps a half-typed port as text so validation can flag it', () => {
    expect(applyProxyForm('http', { ...emptyProxyForm(), server: 'a.b', port: '80x' }, {}).server_port).toBe('80x')
    expect(applyProxyForm('http', emptyProxyForm(), { server: 'old' })).toEqual({})
  })

  it('only trusts the form for flat settings', () => {
    expect(proxyFormUsable({ tls: true })).toBe(true)
    expect(proxyFormUsable({ tls: { certificate: 'x' } })).toBe(false)
    expect(proxyFormUsable(null)).toBe(false)
    expect(parseSettings('{')).toBeNull()
    expect(parseSettings('[1]')).toBeNull()
    expect(parseSettings('  ')).toEqual({})
  })

  it('switching kind adds or drops tls and its fields', () => {
    const https = switchProxyKind('https', '{"server":"a.example.com","server_port":443}')
    expect(JSON.parse(https.settings)).toEqual({ server: 'a.example.com', server_port: 443, tls: true })
    expect(https.type).toBe('http')
    const back = switchProxyKind('socks5', JSON.stringify({ server: 'a.example.com', server_port: 443, tls: true, server_name: 's', insecure: true }))
    expect(JSON.parse(back.settings)).toEqual({ server: 'a.example.com', server_port: 443 })
    expect(back.type).toBe('socks')
    expect(switchProxyKind('shadowsocks', '{"a":1}')).toEqual({ type: 'shadowsocks', settings: '{\n  "a": 1\n}' })
  })
})

describe('proxy form validation', () => {
  const ok = { ...emptyProxyForm(), server: 'proxy.example.com', port: '1080' }

  it('requires server and a 1-65535 port', () => {
    expect(proxyFormError('socks5', ok)).toBeNull()
    expect(proxyFormError('socks5', { ...ok, server: '' })).toBe('请填服务器地址')
    expect(proxyFormError('socks5', { ...ok, server: 'a b' })).toContain('域名或 IP')
    for (const port of ['', '0', '65536', '1.5', 'abc']) expect(proxyFormError('socks5', { ...ok, port })).toBe('端口为 1–65535 的整数')
    expect(proxyFormError('socks5', { ...ok, port: '65535' })).toBeNull()
    expect(proxyFormError('socks5', { ...ok, server: '2001:db8::1' })).toBeNull()
  })

  it('checks credentials per protocol', () => {
    expect(proxyFormError('socks5', { ...ok, username: 'a:b', password: 'x' })).toBeNull()
    expect(proxyFormError('http', { ...ok, username: 'a:b', password: 'x' })).toBe('HTTP 代理的用户名不能含冒号')
    expect(proxyFormError('socks5', { ...ok, password: 'x' })).toBe('填了密码就要填用户名')
    expect(proxyFormError('socks5', { ...ok, username: 'u'.repeat(256) })).toBe('用户名、密码各不超过 255 字节')
    expect(proxyFormError('socks5', { ...ok, username: '中'.repeat(86) })).toBe('用户名、密码各不超过 255 字节')
    expect(proxyFormError('https', { ...ok, sni: 'bad host' })).toBe('SNI 只能是域名')
  })
})

describe('parseProxyLink', () => {
  it('parses socks5 / http / https links with encoded credentials and a name', () => {
    const r = parseProxyLink('socks5://user:p%40ss%3Aw@proxy.example.com:1080#US%20LAX')
    expect(r).toEqual({ ok: true, kind: 'socks5', form: { ...emptyProxyForm(), server: 'proxy.example.com', port: '1080', username: 'user', password: 'p@ss:w' }, name: 'US LAX' })
    const h = parseProxyLink('http://proxy.example.com:8080')
    expect(h.ok && h.kind).toBe('http')
    const s = parseProxyLink('HTTPS://u:p@proxy.example.com:443')
    expect(s.ok && s.kind).toBe('https')
    const v6 = parseProxyLink('socks5://[2001:db8::1]:1080')
    expect(v6.ok && v6.form.server).toBe('2001:db8::1')
    const h5 = parseProxyLink('socks5h://proxy.example.com:1080')
    expect(h5.ok && h5.kind).toBe('socks5')
  })

  it('does not depend on URL host parsing (browsers return an empty host for unknown schemes)', () => {
    const real = globalThis.URL
    globalThis.URL = class {
      constructor() {
        throw new Error('URL must not be used')
      }
    } as unknown as typeof URL
    try {
      const r = parseProxyLink('https://us%40er:p%3Ass@proxy-a.example.com:8443/path?x=1#JP-HTTPS')
      expect(r).toEqual({ ok: true, kind: 'https', form: { ...emptyProxyForm(), server: 'proxy-a.example.com', port: '8443', username: 'us@er', password: 'p:ss' }, name: 'JP-HTTPS' })
      expect(parseProxyLink('socks5://proxy.example.com:80x')).toEqual({ ok: false, error: '端口为 1–65535 的整数' })
    } finally {
      globalThis.URL = real
    }
  })

  it('keeps ports that are the default of the http scheme', () => {
    const p = parseProxyLink('http://proxy.example.com:80')
    expect(p.ok && p.form.port).toBe('80')
    const q = parseProxyLink('https://proxy.example.com:443')
    expect(q.ok && q.form.port).toBe('443')
  })

  it('explains what is wrong', () => {
    expect(parseProxyLink('proxy.example.com:1080')).toEqual({ ok: false, error: '链接要以 socks5://、http:// 或 https:// 开头' })
    expect(parseProxyLink('vless://a@b.example.com:443')).toEqual({ ok: false, error: '不支持的协议 vless，只认 socks5、http、https' })
    expect(parseProxyLink('socks5://proxy.example.com')).toEqual({ ok: false, error: '缺少端口，写成 主机:端口' })
    expect(parseProxyLink('socks5://u:%E0%A4%A@proxy.example.com:1080')).toEqual({ ok: false, error: '用户名或密码的百分号编码不对' })
    expect(parseProxyLink('socks5://:1080')).toMatchObject({ ok: false })
    // 密码里可以有冒号（只有用户名不行）
    expect(parseProxyLink('http://a:b:c@proxy.example.com:80')).toMatchObject({ ok: true, form: { username: 'a', password: 'b:c' } })
  })
})

describe('outbound group', () => {
  it('validates settings the same way as the panel', () => {
    expect(groupSettingsError({ members: ['hk', 'direct'], strategy: 'hash', probe_url: 'http://cp.example.com/generate_204', probe_interval_s: 30 })).toBeNull()
    expect(groupSettingsError({})).toBe('出站组要有 1 到 16 个成员')
    expect(groupSettingsError({ members: ['hk'], server: 'x' })).toContain('不认 server')
    expect(groupSettingsError({ members: ['Block'] })).toBe('成员不能是「拦截」')
    expect(groupSettingsError({ members: ['hk', ' hk '] })).toContain('重复')
    expect(groupSettingsError({ members: ['hk'], strategy: 'random' })).toContain('策略')
    expect(groupSettingsError({ members: ['hk'], probe_url: 'https://cp.example.com/' })).toContain('检查地址')
    expect(groupSettingsError({ members: ['hk'], probe_url: 'http://u:p@cp.example.com/' })).toContain('检查地址')
    expect(groupSettingsError({ members: ['hk'], probe_interval_s: 4 })).toContain('检查间隔')
    expect(proxySettingsError('group', { members: [] })).toBe('出站组要有 1 到 16 个成员')
  })

  it('splits member text and switches kinds with clean settings', () => {
    expect(splitGroupMembers('HK-01, JP-01，direct、 SG ')).toEqual(['HK-01', 'JP-01', 'direct', 'SG'])
    expect(proxyKindOf('group', {})).toBe('group')
    expect(outboundKindLabel('group', '{"members":["hk"]}')).toBe('出站组')
    const g = switchProxyKind('group', '{"server":"a.example","server_port":1080,"password":"x"}')
    expect(g.type).toBe('group')
    expect(JSON.parse(g.settings)).toEqual({ members: [] })
    const back = switchProxyKind('socks5', '{"members":["hk"],"strategy":"hash"}')
    expect(back.type).toBe('socks')
    expect(JSON.parse(back.settings)).not.toHaveProperty('members')
  })
})

describe('send_through（源 IP）', () => {
  it('accepts unicast literals and rejects what the panel rejects', () => {
    for (const ok of ['', '  ', '192.0.2.10', ' 203.0.113.9 ', '2001:db8::10', '::ffff:192.0.2.1']) expect(sendThroughProblem(ok), ok).toBeNull()
    for (const bad of ['0.0.0.0', '::', '::ffff:0.0.0.0', '224.0.0.1', '239.1.2.3', 'ff02::1', '::ffff:224.0.0.1']) expect(sendThroughProblem(bad), bad).toMatch('通配或组播')
    for (const bad of ['fe80::1%eth0', '192.0.2.10:443', 'node.example.test', '192.0.2.010', '[2001:db8::1]']) expect(sendThroughProblem(bad), bad).toMatch('IPv4 或 IPv6')
    expect(sendThroughProblem(5)).toMatch('IP 地址')
  })

  it('direct kind keeps only the source IP and is checked on save', () => {
    const sw = switchProxyKind('direct', '{"server":"proxy.example.test","server_port":1080,"send_through":"192.0.2.10"}')
    expect(sw.type).toBe('direct')
    expect(JSON.parse(sw.settings)).toEqual({ send_through: '192.0.2.10' })
    expect(JSON.parse(switchProxyKind('direct', '{"members":["hk"]}').settings)).toEqual({})
    expect(proxySettingsError('direct', { send_through: '0.0.0.0' })).toMatch('通配')
    expect(proxySettingsError('shadowsocks', { send_through: 'x' })).toMatch('IPv4 或 IPv6')
    expect(proxySettingsError('socks', { server: 'proxy.example.test', server_port: 1080, send_through: '192.0.2.10' })).toBeNull()
    expect(groupSettingsError({ members: ['hk'], send_through: '192.0.2.10' })).toMatch('send_through')
  })

  it('edits only its own key', () => {
    expect(withSendThrough({ server: 'a', send_through: '192.0.2.1' }, ' 192.0.2.2 ')).toEqual({ server: 'a', send_through: '192.0.2.2' })
    expect(withSendThrough({ server: 'a', send_through: '192.0.2.1' }, '')).toEqual({ server: 'a' })
    expect(applyProxyForm('socks5', { ...emptyProxyForm(), server: 'b', port: '1080' }, { send_through: '192.0.2.1' })).toMatchObject({ server: 'b', send_through: '192.0.2.1' })
  })
})
