import { describe, expect, it } from 'vitest'
import { clashProxies, externalSummary, parseExternalLink, parseExternalText } from './chain-external'

const b64 = (s: string) => btoa(s).replace(/=+$/, '')

describe('chain external import', () => {
  it('parses SIP002 and legacy ss links', () => {
    const key = btoa('0123456789abcdef')
    const sip = parseExternalLink(`ss://${b64(`2022-blake3-aes-128-gcm:${key}`)}@a.example:8388#%E9%A6%99%E6%B8%AF`)
    expect(sip.item).toEqual({ name: '香港', type: 'shadowsocks', settings: { server: 'a.example', server_port: 8388, method: '2022-blake3-aes-128-gcm', password: key } })
    expect(parseExternalLink(`ss://${b64('2022-blake3-aes-128-gcm:k1')}@a.example:1`).error).toMatch('2022 密钥')
    expect(parseExternalLink(`ss://${b64(`2022-blake3-chacha20-poly1305:${key}:${key}`)}@a.example:1`).error).toMatch('多段')
    expect(parseExternalLink(`ss://${b64('2022-blake3-chacha8-poly1305:pw')}@a.example:1`).error).toMatch('加密方式')
    expect(parseExternalLink(`ss://${b64('aes-128-gcm: pw ')}@a.example:1`).error).toMatch('空白')
    expect(parseExternalLink(`ss://${b64('aes-128-gcm:   ')}@a.example:1`).error).toMatch('缺少密码')
    const plain = parseExternalLink('ss://aes-256-gcm:p%40ss@[2001:db8::1]:443#v6')
    expect(plain.item?.settings).toEqual({ server: '2001:db8::1', server_port: 443, method: 'aes-256-gcm', password: 'p@ss' })
    const legacy = parseExternalLink(`ss://${b64('chacha20-ietf-poly1305:pw@192.0.2.1:8000')}#old`)
    expect(legacy.item?.settings.server_port).toBe(8000)
    expect(parseExternalLink(`ss://${b64('rc4-md5:pw')}@a.example:1`).error).toMatch('加密方式')
    expect(parseExternalLink(`ss://${b64('aes-128-gcm:pw')}@a.example:1/?plugin=obfs-local`).error).toMatch('plugin')
  })

  it('parses socks5 and http(s) links and reports unsupported protocols', () => {
    expect(parseExternalLink('socks5://u:p@b.example:1080#jp').item).toEqual({ name: 'jp', type: 'socks', settings: { server: 'b.example', server_port: 1080, username: 'u', password: 'p' } })
    expect(parseExternalLink('https://c.example?sni=d.example#tls').item?.settings).toEqual({ server: 'c.example', server_port: 443, tls: true, sni: 'd.example' })
    expect(parseExternalLink('http://e.example:8080').item?.name).toBe('e.example:8080')
    expect(parseExternalLink('vless://uuid@f.example:443').error).toMatch('UUID')
    expect(parseExternalLink('socks5://g.example:0').error).toMatch('端口')
    for (const q of ['allowInsecure=1', 'insecure=true', 'skip-cert-verify=true']) {
      expect(parseExternalLink(`https://c.example?${q}`).error).toMatch('证书校验')
    }
    for (const host of ['127.0.0.1', '10.1.2.3', '192.168.1.1', '[::1]', 'localhost', 'x.localhost']) {
      expect(parseExternalLink(`socks5://${host}:1080`).error).toMatch('内网')
    }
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
      '  - {name: 跳过校验, type: http, server: m.example, port: 443, tls: true, skip-cert-verify: true}',
      '  - name: 台湾',
      '    type: vmess',
      '    server: t.example',
      '    port: 443',
      'proxy-groups:',
      '  - name: x',
    ].join('\n')
    expect(clashProxies(yaml)).toHaveLength(4)
    const got = parseExternalText(yaml)
    expect(got[0]!.item?.settings).toEqual({ server: 'h.example', server_port: 8388, method: 'aes-128-gcm', password: 'a,b' })
    expect(got[1]!.item).toEqual({ name: '日本', type: 'socks', settings: { server: 'j.example', server_port: 1080 } })
    expect(got[2]!.error).toMatch('证书校验')
    expect(got[3]!.error).toMatch('UUID')
  })

  it('rejects SOCKS5 over TLS from Clash instead of downgrading it', () => {
    const yaml = ['proxies:', '  - {name: 加密socks, type: socks5, server: s.example, port: 1080, username: alice, password: s3cret, tls: true}'].join('\n')
    const [got] = parseExternalText(yaml)
    expect(got!.item).toBeUndefined()
    expect(got!.error).toMatch('SOCKS5 over TLS')
    expect(got!.where).toBe('第 1 条 · socks5 · s.example:1080')
  })

  it('never echoes credentials or the raw link in error locations', () => {
    const lines = [
      'socks5://alice:s3cret@10.0.0.1:1080#a',
      'https://bob:t0ken@c.example?allowInsecure=1',
      `ss://${b64('aes-128-gcm:s3cret')}@192.168.0.1:8388`,
      `ss://${b64('aes-128-gcm:s3cret@nope')}`,
      'vless://uuid-s3cret@f.example:443?security=reality',
      'socks5://al@ice:s3c@ret@10.0.0.2:1080',
      'weird://alice:s3cret@h.example',
    ]
    const got = parseExternalText(lines.join('\n'))
    expect(got.map((p) => p.where)).toEqual([
      '第 1 条 · socks5 · 10.0.0.1:1080',
      '第 2 条 · https · c.example',
      '第 3 条 · ss · 192.168.0.1:8388',
      '第 4 条 · ss',
      '第 5 条 · vless',
      '第 6 条 · socks5 · 10.0.0.2:1080',
      '第 7 条 · 未知协议',
    ])
    for (const p of got) {
      expect(p.error).toBeTruthy()
      expect(JSON.stringify(p)).not.toMatch(/alice|bob|s3c|t0ken|uuid|ice:|ret@/)
    }
  })

  it('keeps credentials out of errors for odd links and Clash fields', () => {
    const links = parseExternalText(
      [
        'vless://uuid-s3cret@f.example:443?token=x@s3cretHost',
        `vmess://${btoa('{"id":"uuid-s3cret","add":"f.example"}')}`,
        'ss://alice:s3cret@a.example:8388',
        'socks5://alice:s3cret@[bad',
      ].join('\n'),
    )
    expect(links.map((p) => p.where)).toEqual(['第 1 条 · vless', '第 2 条 · vmess', '第 3 条 · ss · a.example:8388', '第 4 条 · socks5'])
    const clash = parseExternalText(
      [
        'proxies:',
        '  - {name: ok, type: socks5, server: \'alice:s3cret@a.example\', port: 1080}',
        '  - {name: \'socks5://alice:s3cret@a.example:1080\', type: socks5, server: 0.0.0.0, port: 1080}',
        '  - {name: x, type: \'alice:s3cret\', server: a.example, port: 1}',
        '  - {name: \'alice:s3cret\', type: vless, server: 550e8400-e29b-41d4-a716-446655440000, port: 443}',
      ].join('\n'),
    )
    expect(clash.map((p) => p.where)).toEqual(['第 1 条 · socks5', '第 2 条 · socks5 · 0.0.0.0:1080', '第 3 条 · 未知协议', '第 4 条 · vless'])
    for (const p of [...links, ...clash]) {
      expect(p.error).toBeTruthy()
      expect(JSON.stringify(p)).not.toMatch(/alice|s3c|uuid|550e8400/)
    }
  })

  it('reads Clash booleans the way YAML does and never downgrades TLS', () => {
    const item = (fields: string) => parseExternalText(`proxies:\n  - name: s\n    type: socks5\n    server: s.example\n    port: 1080\n    username: u\n    password: p\n${fields}`)[0]!
    for (const tls of ['tls: true # 加密', 'tls: True', 'tls: TRUE', 'tls: yes', 'tls: "true"']) {
      expect(item(`    ${tls}`).error, tls).toMatch('SOCKS5 over TLS')
    }
    expect(item('    tls: false # 明文').item?.settings).toEqual({ server: 's.example', server_port: 1080, username: 'u', password: 'p' })
    expect(item('    skip-cert-verify: True').error).toMatch('证书校验')
    expect(item('    "tls": true').error).toMatch('SOCKS5 over TLS')
    expect(item('    "skip-cert-verify": true').error).toMatch('证书校验')
    const flow = (fields: string) => parseExternalText(`proxies:\n  - {type: socks5, server: s.example, port: 1080, username: u, password: p, ${fields}} # 注释`)[0]!
    expect(flow('"tls": true').error).toMatch('SOCKS5 over TLS')
    expect(flow('tls:').error).toMatch('SOCKS5 over TLS')
    expect(flow('tls: false').item?.settings).toEqual({ server: 's.example', server_port: 1080, username: 'u', password: 'p' })
    // 解析器认不出值的写法一律拒：键与冒号之间有空格、空值、没配对的引号吞掉了后面的字段
    expect(item('    tls : true').error).toMatch('认不出')
    expect(item('    tls: false\n    skip-cert-verify:').error).toMatch('证书校验')
    expect(parseExternalText("proxies:\n  - {type: socks5, server: s.example, port: 1080, username: alice, password: don't, tls: true}")[0]!.error).toMatch('认不出')
    // 嵌套字段、块标量、合并键、重复的键：密码里的内容可能盖掉 tls 或 server，整条拒，报错不带地址
    const block = (tail: string) => parseExternalText(`proxies:\n  - type: socks5\n    server: s.example\n    port: 1080\n${tail}`)[0]!
    for (const tail of ['    tls: true\n    password: |-\n      tls: false', '    password: |-\n      server: secret.example\n    tls: false', '    tls: true\n    tls: false', '    <<: *secure', '    ws-opts:\n      path: /']) {
      const got = block(tail)
      expect(got.error, tail).toMatch('认不出')
      expect(got.where, tail).toBe('第 1 条 · socks5')
    }
    expect(parseExternalText('proxies:\n  - {type: socks5, server: s.example, port: 1080, tls: false, tls: true}')[0]!.error).toMatch('认不出')
    expect(block('    tls: false\n    username: u').item?.settings).toEqual({ server: 's.example', server_port: 1080, username: 'u' })
    // 双引号里的转义不解：整条拒，报错不带地址
    expect(parseExternalText('proxies:\n  - {type: socks5, server: s.example, port: 1080, "t\\u006cs": true}')[0]!.error).toMatch('认不出')
    const esc = parseExternalText('proxies:\n  - {type: socks5, port: 1080, tls: true, password: "x\\", server: secret.example}y", server: real.example}')[0]!
    expect(esc.where).toBe('第 1 条 · socks5')
    // 分享链接参数里要 TLS 的不降级
    expect(parseExternalLink('socks5://alice:pw@s.example:1080?tls=true').error).toMatch('SOCKS5 over TLS')
    expect(parseExternalLink('socks5://s.example:1080?security=tls').error).toMatch('SOCKS5 over TLS')
    expect(parseExternalLink('http://h.example:8080?tls=1').error).toMatch('https://')
    expect(parseExternalLink('socks5://s.example:1080?tls=false').item?.settings).toEqual({ server: 's.example', server_port: 1080 })
    expect(parseExternalLink('socks5://alice:pw@s.example:1080?tls=false&tls=true').error).toMatch('SOCKS5 over TLS')
    expect(parseExternalLink('https://h.example?skip-cert-verify=false&skip-cert-verify=true').error).toMatch('证书校验')
    // 不带引号的值中间有引号：整条拒，报错不带地址
    const apos = parseExternalText("proxies:\n  - {type: socks5, port: 1080, tls: true, name: don't, server: real.example, password: 'x, server: secret.example}y'}")[0]!
    expect(apos.where).toBe('第 1 条 · socks5')
    const colonApos = parseExternalText("proxies:\n  - {type: socks5, port: 1080, tls: true, name: a:', server: real.example, password: ', server: secret.example} # y'}")[0]!
    expect(colonApos.where).toBe('第 1 条 · socks5')
    expect(parseExternalLink('https://h.example?skip-cert-verify=yes').error).toMatch('证书校验')
    expect(parseExternalLink('ss://aes-128-gcm:pw@s.example:8388?tls=true').error).toMatch('TLS')
    expect(parseExternalLink('ss://aes-128-gcm:pw@a.example:8388?remark=a?b&tls=true').error).toBeTruthy()
    expect(parseExternalLink('ss://aes-128-gcm:pw@a.example:8388?foo=1?tls=true').error).toBeTruthy()
    expect(parseExternalLink('socks5://user:pw@s.example:1080?TLS=true').error).toMatch('SOCKS5 over TLS')
    expect(parseExternalLink('https://h.example:443?allowinsecure=1').error).toMatch('证书校验')
    const ssAt = parseExternalLink('ss://badmethod:pass@secret.example:1234?more@proxy.example:8388', 1)
    expect(ssAt.where).toBe('第 1 条 · ss')
    expect(parseExternalLink('https://p.example:443?SNI=cert.example').item?.settings).toEqual({ server: 'p.example', server_port: 443, tls: true, sni: 'cert.example' })
    expect(parseExternalLink('https://p.example?sni=a.example&peer=b.example').error).toMatch('SNI')
    expect(item('    # 注释\r    tls: true').error).toMatch('SOCKS5 over TLS')
    for (const l of ['http://p.example:8080?sni=cert.example', 'socks5://p.example:1080?peer=cert.example', 'ss://aes-128-gcm:pw@p.example:8388?sni=cert.example']) {
      expect(parseExternalLink(l).error, l).toMatch('SNI')
    }
    expect(item('    tls: false\n    sni: cert.example').error).toMatch('SNI')
    // 带引号的值跨行：整条拒，报错不带地址
    const multi = parseExternalText('proxies:\n  - type: http\n    password: "first\n    server: secret.token.example\n    # last"\n    port: 99999')[0]!
    expect(multi.where).toBe('第 1 条 · http')
    // 入口节点做不到的字段、参数（证书固定等）不丢掉：整条拒
    expect(parseExternalLink('https://h.example?fingerprint=ab').error).toMatch('不认识的参数')
    expect(parseExternalLink('ss://aes-128-gcm:pw@s.example:8388?pinSHA256=abc').error).toMatch('不认识的参数')
    expect(parseExternalText('proxies:\n  - {type: http, server: h.example, port: 443, tls: true, fingerprint: ab}')[0]!.error).toMatch('不认识的字段')
    expect(parseExternalText('proxies:\n  - {type: http, server: h.example, port: 443, tls: true, ? fingerprint: ab}')[0]!.error).toBeTruthy()
    expect(parseExternalLink('ss://badmethod:pw@secret.example:1234#more@proxy.example:8388', 1).where).toBe('第 1 条 · ss')
    expect(parseExternalText('proxies:\n  - {type: vmess, server: v.example, port: 443, uuid: 550e8400-e29b-41d4-a716-446655440000}')[0]!.item?.type).toBe('vmess')
    const bs = parseExternalLink('socks5://alice.secret\\work:pass@proxy.example:1080?tls=true', 1)
    expect(bs.where).toBe('第 1 条 · socks5')
    expect(parseExternalLink('ss://aes-128-gcm:pw@a.example:8388?%70lugin=v2ray-plugin%3Btls').error).toMatch('plugin')
    const slash = parseExternalLink('socks5://alice.smith:12345/pw@proxy.example:1080?tls=true', 1)
    expect(slash.error).toMatch('转义')
    expect(slash.where).toBe('第 1 条 · socks5')
    expect(parseExternalText('proxies:\n  - {type: ss, server: s.example, port: 8388, cipher: aes-128-gcm, password: pw, tls: true}')[0]!.error).toMatch('TLS')
    // 单段的 UUID 不当主机显示
    expect(parseExternalText('proxies:\n  - {type: socks5, server: 550e8400-e29b-41d4-a716-446655440000, port: 1080, tls: true}')[0]!.where).toBe('第 1 条 · socks5')
    const https = parseExternalText('proxies:\n  - {name: h, type: http, server: h.example, port: 443, tls: True}')[0]!
    expect(https.item?.settings).toEqual({ server: 'h.example', server_port: 443, tls: true })
  })

  it('decodes a base64 subscription body and summarises a member', () => {
    const body = btoa(['socks5://k.example:1080#a', 'http://l.example:3128#b'].join('\n'))
    expect(parseExternalText(body).map((p) => p.item?.name)).toEqual(['a', 'b'])
    expect(externalSummary({ type: 'http', settings: { server: 'l.example', server_port: 443, tls: true } })).toBe('HTTPS · l.example:443')
    expect(externalSummary({ type: 'shadowsocks', settings: { server: '2001:db8::1', server_port: 1 } })).toBe('Shadowsocks · [2001:db8::1]:1')
  })
})
