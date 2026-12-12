import { describe, expect, it } from 'vitest'
import { clashProxies, externalSummary, parseExternalLink, parseExternalText } from './chain-external'

const b64 = (s: string) => btoa(s).replace(/=+$/, '')

describe('chain external import', () => {
  it('parses SIP002 and legacy ss links', () => {
    const sip = parseExternalLink(`ss://${b64('2022-blake3-aes-128-gcm:k1')}@a.example:8388#%E9%A6%99%E6%B8%AF`)
    expect(sip.item).toEqual({ name: '香港', type: 'shadowsocks', settings: { server: 'a.example', server_port: 8388, method: '2022-blake3-aes-128-gcm', password: 'k1' } })
    const plain = parseExternalLink('ss://aes-256-gcm:p%40ss@[2001:db8::1]:443#v6')
    expect(plain.item?.settings).toEqual({ server: '2001:db8::1', server_port: 443, method: 'aes-256-gcm', password: 'p@ss' })
    const legacy = parseExternalLink(`ss://${b64('chacha20-ietf-poly1305:pw@1.2.3.4:8000')}#old`)
    expect(legacy.item?.settings.server_port).toBe(8000)
    expect(parseExternalLink(`ss://${b64('rc4-md5:pw')}@a.example:1`).error).toMatch('加密方式')
    expect(parseExternalLink(`ss://${b64('aes-128-gcm:pw')}@a.example:1/?plugin=obfs-local`).error).toMatch('plugin')
  })

  it('parses socks5 and http(s) links and reports unsupported protocols', () => {
    expect(parseExternalLink('socks5://u:p@b.example:1080#jp').item).toEqual({ name: 'jp', type: 'socks', settings: { server: 'b.example', server_port: 1080, username: 'u', password: 'p' } })
    expect(parseExternalLink('https://c.example?sni=d.example#tls').item?.settings).toEqual({ server: 'c.example', server_port: 443, tls: true, sni: 'd.example' })
    expect(parseExternalLink('http://e.example:8080').item?.name).toBe('e.example:8080')
    expect(parseExternalLink('wireguard://k@f.example:51820').error).toMatch('暂不能拨 wireguard')
    expect(parseExternalLink('socks5://g.example:0').error).toMatch('端口')
  })

  it('reads Clash proxies in block and flow style', () => {
    const yaml = [
      'port: 7890',
      'proxies:',
      '  - {name: "香港 01", type: ss, server: h.example, port: 8388, cipher: aes-128-gcm, password: "a,b"}',
      '  - name: 日本',
      '    type: socks5',
      '    server: j.example',
      '    port: 1080',
      '  - name: 台湾',
      '    type: hysteria',
      '    server: t.example',
      '    port: 443',
      'proxy-groups:',
      '  - name: x',
    ].join('\n')
    expect(clashProxies(yaml)).toHaveLength(3)
    const got = parseExternalText(yaml)
    expect(got[0]!.item?.settings).toEqual({ server: 'h.example', server_port: 8388, method: 'aes-128-gcm', password: 'a,b' })
    expect(got[1]!.item).toEqual({ name: '日本', type: 'socks', settings: { server: 'j.example', server_port: 1080 } })
    expect(got[2]!.error).toMatch('暂不能拨 hysteria')
  })

  it('decodes a base64 subscription body and summarises a member', () => {
    const body = btoa(['socks5://k.example:1080#a', 'http://l.example:3128#b'].join('\n'))
    expect(parseExternalText(body).map((p) => p.item?.name)).toEqual(['a', 'b'])
    expect(externalSummary({ type: 'http', settings: { server: 'l.example', server_port: 443, tls: true } })).toBe('HTTPS · l.example:443')
    expect(externalSummary({ type: 'shadowsocks', settings: { server: '2001:db8::1', server_port: 1 } })).toBe('Shadowsocks · [2001:db8::1]:1')
  })
})
