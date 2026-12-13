import { describe, expect, it } from 'vitest'
import { externalSummary, parseExternalLink, parseExternalText } from './chain-external'

const ID = '0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a'
const PK = 'AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA'

describe('chain external import: multi-protocol outbounds', () => {
  it('rejects insecure aliases in JSON, Clash and repeated URL parameters', () => {
    for (const key of ['insecure', 'allowInsecure', 'allow_insecure', 'skip-cert-verify']) {
      const vm = (value: boolean) => btoa(JSON.stringify({ add: 'm.example', port: 443, id: ID, tls: 'tls', [key]: value }))
      expect(parseExternalLink(`vmess://${vm(true)}`).error).toMatch('证书校验')
      expect(parseExternalLink(`vmess://${vm(false)}`).item?.settings.tls).toBe(true)
      expect(parseExternalText(`proxies:\n  - {type: vmess, server: m.example, port: 443, uuid: ${ID}, tls: True, ${key}: TRUE}`)[0]!.error).toMatch('证书校验')
      expect(parseExternalLink(`trojan://pw@t.example?${key}=0&${key.toUpperCase()}=1`).error).toMatch('证书校验')
    }
  })

  it('rejects security requirements that would disappear after normalization', () => {
    expect(parseExternalLink(`vless://${ID}@v.example?security=reality&pbk=%20&sni=%20`).error).toMatch('公钥')
    expect(parseExternalLink(`vless://${ID}@v.example?security=reality&pbk=${PK}&sni=%20`).error).toMatch('sni')
    const pinned = btoa(JSON.stringify({ add: 'm.example', id: ID, port: 443, tls: 'tls', pinnedPeerCertificateChainSha256: 'pin' }))
    expect(parseExternalLink(`vmess://${pinned}`).error).toMatch('不认识的字段')
  })

  it('parses vless reality / tls links and rejects other transports', () => {
    const r = parseExternalLink(`vless://${ID}@v.example:443?type=tcp&security=reality&sni=www.example.com&fp=chrome&pbk=${PK}&sid=ab12&flow=xtls-rprx-vision#%E6%97%A5%E6%9C%AC`)
    expect(r.item).toEqual({
      name: '日本',
      type: 'vless',
      settings: { server: 'v.example', server_port: 443, uuid: ID, sni: 'www.example.com', fingerprint: 'chrome', reality_public_key: PK, reality_short_id: 'ab12', flow: 'xtls-rprx-vision' },
    })
    expect(externalSummary(r.item!)).toBe('VLESS+REALITY · v.example:443')
    const t = parseExternalLink(`vless://${ID}@[2001:db8::1]:8443?security=tls&sni=v.example&alpn=h2,http%2F1.1`)
    expect(t.item?.settings).toEqual({ server: '2001:db8::1', server_port: 8443, uuid: ID, tls: true, sni: 'v.example', alpn: ['h2', 'http/1.1'] })
    expect(parseExternalLink(`vless://${ID}@v.example:443?security=tls&allowInsecure=1`).error).toMatch('证书校验')
    expect(parseExternalLink(`vless://${ID}@10.0.0.1:443`).error).toMatch('内网')
    expect(parseExternalLink(`vless://${ID}@v.example:443?type=ws&security=tls`).error).toMatch('传输方式 ws')
    expect(parseExternalLink(`vless://bad@v.example:443`).error).toMatch('UUID')
    expect(parseExternalLink(`vless://${ID}@v.example:443?security=reality&sni=x`).error).toMatch('公钥')
    expect(parseExternalLink(`vless://${ID}@v.example:443?flow=xtls-rprx-direct&security=tls`).error).toMatch('flow')
  })

  it('parses vmess base64 json and trojan', () => {
    const vm = btoa(JSON.stringify({ v: '2', ps: 'vm', add: 'm.example', port: '443', id: ID, aid: '0', scy: 'auto', net: 'tcp', type: 'none', tls: 'tls', sni: 'm.example' }))
    expect(parseExternalLink(`vmess://${vm}`).item).toEqual({ name: 'vm', type: 'vmess', settings: { server: 'm.example', server_port: 443, uuid: ID, tls: true, sni: 'm.example' } })
    const old = btoa(JSON.stringify({ add: 'm.example', port: 443, id: ID, aid: 64 }))
    expect(parseExternalLink(`vmess://${old}`).error).toMatch('alterId')
    const ws = btoa(JSON.stringify({ add: 'm.example', port: 443, id: ID, net: 'ws' }))
    expect(parseExternalLink(`vmess://${ws}`).error).toMatch('传输方式 ws')
    expect(parseExternalLink('trojan://p%40ss@t.example:443?sni=t.example#tj').item).toEqual({ name: 'tj', type: 'trojan', settings: { server: 't.example', server_port: 443, password: 'p@ss', sni: 't.example' } })
    expect(parseExternalLink('trojan://pw@t.example:443?skip-cert-verify=true').error).toMatch('证书校验')
    expect(parseExternalLink('trojan://%20pw@t.example:443').error).toMatch('空白')
  })

  it('reads the new protocols from Clash proxies', () => {
    const yaml = [
      'proxies:',
      `  - {name: r, type: vless, server: v.example, port: 443, uuid: ${ID}, flow: xtls-rprx-vision, servername: www.example.com, client-fingerprint: chrome, reality-opts: {public-key: ${PK}, short-id: ab}}`,
      '  - name: tj',
      '    type: trojan',
      '    server: t.example',
      '    port: 443',
      '    password: pw',
      '    sni: t.example',
      '  - name: g',
      '    type: vmess',
      '    server: m.example',
      '    port: 443',
      `    uuid: ${ID}`,
      '    alterId: 0',
      '    network: grpc',
      '  - name: tu',
      '    type: tuic',
      '    server: q.example',
      '    port: 443',
      `    uuid: ${ID}`,
    ].join('\n')
    const got = parseExternalText(yaml)
    expect(got[0]!.item?.settings).toEqual({ server: 'v.example', server_port: 443, uuid: ID, sni: 'www.example.com', fingerprint: 'chrome', reality_public_key: PK, reality_short_id: 'ab', flow: 'xtls-rprx-vision' })
    expect(got[1]!.item?.settings).toEqual({ server: 't.example', server_port: 443, password: 'pw', sni: 't.example' })
    expect(got[2]!.error).toMatch('传输方式 grpc')
    expect(got[3]!.error).toMatch('暂不能拨 tuic')
  })
})
