import { describe, expect, it } from 'vitest'
import { externalSummary, parseExternalLink, parseExternalText } from './chain-external'

const ID = '0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a'
const PK = 'AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA'

describe('chain external import: multi-protocol outbounds', () => {
  it('parses vless reality / tls links and rejects other transports', () => {
    const r = parseExternalLink(`vless://${ID}@v.example:443?type=tcp&security=reality&sni=www.example.com&fp=chrome&pbk=${PK}&sid=ab12&flow=xtls-rprx-vision#%E6%97%A5%E6%9C%AC`)
    expect(r.item).toEqual({
      name: '日本',
      type: 'vless',
      settings: { server: 'v.example', server_port: 443, uuid: ID, sni: 'www.example.com', fingerprint: 'chrome', reality_public_key: PK, reality_short_id: 'ab12', flow: 'xtls-rprx-vision' },
    })
    expect(externalSummary(r.item!)).toBe('VLESS+REALITY · v.example:443')
    const t = parseExternalLink(`vless://${ID}@[2001:db8::1]:8443?security=tls&sni=v.example&alpn=h2,http%2F1.1&allowInsecure=1`)
    expect(t.item?.settings).toEqual({ server: '2001:db8::1', server_port: 8443, uuid: ID, tls: true, sni: 'v.example', alpn: ['h2', 'http/1.1'], insecure: true })
    expect(parseExternalLink(`vless://${ID}@v.example:443?type=ws&security=tls`).error).toMatch('传输方式 ws')
    expect(parseExternalLink(`vless://bad@v.example:443`).error).toMatch('uuid')
    expect(parseExternalLink(`vless://${ID}@v.example:443?security=reality&sni=x`).error).toMatch('公钥')
    expect(parseExternalLink(`vless://${ID}@v.example:443?flow=xtls-rprx-direct&security=tls`).error).toMatch('flow')
  })

  it('parses vmess base64 json, trojan, anytls', () => {
    const vm = btoa(JSON.stringify({ v: '2', ps: 'vm', add: 'm.example', port: '443', id: ID, aid: '0', scy: 'auto', net: 'tcp', type: 'none', tls: 'tls', sni: 'm.example' }))
    expect(parseExternalLink(`vmess://${vm}`).item).toEqual({ name: 'vm', type: 'vmess', settings: { server: 'm.example', server_port: 443, uuid: ID, tls: true, sni: 'm.example' } })
    const old = btoa(JSON.stringify({ add: 'm.example', port: 443, id: ID, aid: 64 }))
    expect(parseExternalLink(`vmess://${old}`).error).toMatch('alterId')
    const ws = btoa(JSON.stringify({ add: 'm.example', port: 443, id: ID, net: 'ws' }))
    expect(parseExternalLink(`vmess://${ws}`).error).toMatch('传输方式 ws')
    expect(parseExternalLink('trojan://p%40ss@t.example:443?sni=t.example#tj').item).toEqual({ name: 'tj', type: 'trojan', settings: { server: 't.example', server_port: 443, password: 'p@ss', sni: 't.example' } })
    expect(parseExternalLink('anytls://pw@a.example:8443?insecure=1').item?.settings).toEqual({ server: 'a.example', server_port: 8443, password: 'pw', insecure: true })
    expect(parseExternalLink(`anytls://pw@a.example:8443?security=reality&pbk=${PK}&sni=x`).error).toMatch('不支持 REALITY')
  })

  it('parses hysteria2 and tuic links', () => {
    expect(parseExternalLink('hy2://pw@h.example:443?sni=h.example&obfs=salamander&obfs-password=ob#hy').item).toEqual({
      name: 'hy',
      type: 'hysteria2',
      settings: { server: 'h.example', server_port: 443, password: 'pw', sni: 'h.example', obfs_password: 'ob' },
    })
    expect(parseExternalLink('hysteria2://pw@h.example:443?mport=20000-30000').error).toMatch('端口跳跃')
    expect(parseExternalLink(`tuic://${ID}:pw@q.example:443?congestion_control=bbr&udp_relay_mode=native&alpn=h3`).item?.settings).toEqual({
      server: 'q.example',
      server_port: 443,
      uuid: ID,
      password: 'pw',
      alpn: ['h3'],
      congestion_control: 'bbr',
      udp_relay_mode: 'native',
    })
  })

  it('reads the new protocols from Clash proxies', () => {
    const yaml = [
      'proxies:',
      `  - {name: r, type: vless, server: v.example, port: 443, uuid: ${ID}, flow: xtls-rprx-vision, servername: www.example.com, client-fingerprint: chrome, reality-opts: {public-key: ${PK}, short-id: ab}}`,
      '  - name: h',
      '    type: hysteria2',
      '    server: h.example',
      '    port: 443',
      '    password: pw',
      '    up: 100 Mbps',
      '    down: 1 Gbps',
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
      '    congestion-controller: cubic',
    ].join('\n')
    const got = parseExternalText(yaml)
    expect(got[0]!.item?.settings).toEqual({ server: 'v.example', server_port: 443, uuid: ID, sni: 'www.example.com', fingerprint: 'chrome', reality_public_key: PK, reality_short_id: 'ab', flow: 'xtls-rprx-vision' })
    expect(got[1]!.item?.settings).toEqual({ server: 'h.example', server_port: 443, password: 'pw', up_mbps: 100, down_mbps: 1000 })
    expect(got[2]!.error).toMatch('传输方式 grpc')
    expect(got[3]!.item).toEqual({ name: 'tu', type: 'tuic', settings: { server: 'q.example', server_port: 443, uuid: ID, congestion_control: 'cubic' } })
  })
})
