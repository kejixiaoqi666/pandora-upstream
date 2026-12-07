import { describe, expect, it } from 'vitest'
import { insertRule, MATCH_KINDS, renameOutbound, routeToRow, rowsToOutbounds, rowsToRoutes, rulesUsing } from './routing'

describe('routing rows', () => {
  it('reads the editable aliases and the empty fallback', () => {
    expect(routeToRow({ priority: 10, matcher: { domain_suffixes: ['example.com', 'example.org'] }, outbound_tag: 'US', enabled: true, note: '', audit: '' })).toMatchObject({ kind: 'domain_suffix', value: 'example.com, example.org' })
    expect(routeToRow({ priority: 15, matcher: { ip: ['10.0.0.0/8'] }, outbound_tag: 'direct', enabled: true, note: '', audit: '' })).toMatchObject({ kind: 'ip_cidr', value: '10.0.0.0/8' })
    expect(routeToRow({ priority: 30, matcher: {}, outbound_tag: 'direct', enabled: true, note: '', audit: '' }).kind).toBe('fallback')
  })

  it('keeps legacy matchers read-only and saves them unchanged with enabled and note', () => {
    const port = routeToRow({ priority: 20, matcher: { ports: [25, 465] }, outbound_tag: 'block', enabled: false, note: '禁止发信', audit: '' })
    expect(port.legacy).toMatchObject({ label: '端口', value: '25, 465' })
    const multi = routeToRow({ priority: 25, matcher: { domain_suffix: ['example.com'], network: 'udp' }, outbound_tag: 'direct', enabled: true, note: '', audit: '' })
    expect(multi.legacy?.label).toBe('域名后缀 + 网络')
    const { routes, errors } = rowsToRoutes([port, multi, { kind: 'fallback', value: '', outbound: 'direct', enabled: true, note: '', audit: '' }])
    expect(errors).toEqual({})
    expect(routes[0]).toEqual({ priority: 10, matcher: { ports: [25, 465] }, outbound_tag: 'block', enabled: false, note: '禁止发信', audit: '' })
    expect(routes[1]!.matcher).toEqual({ domain_suffix: ['example.com'], network: 'udp' })
    expect(MATCH_KINDS.map(([k]) => k)).toEqual(['domain_suffix', 'ip_cidr', 'geoip', 'geosite', 'app_protocol', 'fallback'])
  })

  it('edits country and domain-category conditions with the same checks as the backend', () => {
    expect(routeToRow({ priority: 10, matcher: { geoip: ['cn', 'private'] }, outbound_tag: 'direct', enabled: true, note: '', audit: '' })).toMatchObject({ kind: 'geoip', value: 'cn, private' })
    expect(routeToRow({ priority: 10, matcher: { geosite: ['google@cn'] }, outbound_tag: 'block', enabled: true, note: '', audit: '' })).toMatchObject({ kind: 'geosite', value: 'google@cn' })
    const ok = rowsToRoutes([
      { kind: 'geoip', value: 'CN, us，Private', outbound: 'direct', enabled: true, note: '', audit: '' },
      { kind: 'geosite', value: 'Google@CN geolocation-!cn', outbound: 'block', enabled: true, note: '', audit: '' },
    ])
    expect(ok.errors).toEqual({})
    expect(ok.routes.map((r) => r.matcher)).toEqual([{ geoip: ['cn', 'us', 'private'] }, { geosite: ['google@cn', 'geolocation-!cn'] }])
    const bad = rowsToRoutes([
      { kind: 'geoip', value: 'CHN', outbound: 'direct', enabled: true, note: '', audit: '' },
      { kind: 'geoip', value: 'c1', outbound: 'direct', enabled: true, note: '', audit: '' },
      { kind: 'geosite', value: 'a@b@c', outbound: 'block', enabled: true, note: '', audit: '' },
      { kind: 'geosite', value: 'google@', outbound: 'block', enabled: true, note: '', audit: '' },
      { kind: 'geosite', value: 'x'.repeat(65), outbound: 'block', enabled: true, note: '', audit: '' },
    ])
    expect(Object.keys(bad.errors)).toEqual(['0', '1', '2', '3', '4'])
    expect(bad.errors[0]).toBe('国家/地区填两位代码（如 CN、US）或 private：chn')
  })

  it('builds matchers and enforces the fallback-last rule', () => {
    const { routes, errors } = rowsToRoutes([
      { kind: 'ip_cidr', value: '10.0.0.0/8, 192.168.0.0/16', outbound: 'block', enabled: true, note: ' 备注 ', audit: '' },
      { kind: 'fallback', value: '', outbound: 'direct', enabled: true, note: '', audit: '' },
    ])
    expect(errors).toEqual({})
    expect(routes[0]).toEqual({ priority: 10, matcher: { ip_cidr: ['10.0.0.0/8', '192.168.0.0/16'] }, outbound_tag: 'block', enabled: true, note: '备注', audit: '' })
    expect(routes[1]!.matcher).toEqual({})
    const bad = rowsToRoutes([
      { kind: 'fallback', value: '', outbound: 'direct', enabled: true, note: '', audit: '' },
      { kind: 'domain_suffix', value: '', outbound: '', enabled: true, note: '', audit: '' },
    ])
    expect(bad.errors).toEqual({ 0: '兜底规则必须是最后一条启用的规则', 1: '填匹配值' })
  })

  it('carries the audit name through and validates it like Go CleanAuditName', () => {
    const row = routeToRow({ priority: 10, matcher: { port: [25] }, outbound_tag: 'block', enabled: true, note: '', audit: 'SMTP 外发' })
    expect(row.audit).toBe('SMTP 外发')
    const ok = rowsToRoutes([{ ...row, legacy: undefined, kind: 'domain_suffix', value: 'a.example', audit: '  审计甲  ' }])
    expect(ok.errors).toEqual({})
    expect(ok.routes[0]!.audit).toBe('审计甲')
    // 32 个字符（按字符不按字节）正好收，33 个拒；首尾空白不计
    const at = (audit: string) => rowsToRoutes([{ kind: 'domain_suffix', value: 'a.example', outbound: 'direct', enabled: true, note: '', audit }]).errors
    expect(at(` ${'审'.repeat(32)} `)).toEqual({})
    expect(at('审'.repeat(33))).toEqual({ 0: '审计名最多 32 个字符' })
    expect(at('a\u0001b')).toEqual({ 0: '审计名不能含控制字符' })
    expect(at('a\u007fb')).toEqual({ 0: '审计名不能含控制字符' })
  })

  it('edits app_protocol rules, lowercases them and rejects protocols the node cannot sniff', () => {
    const row = routeToRow({ priority: 10, matcher: { app_protocol: ['bittorrent', 'quic'] }, outbound_tag: 'block', enabled: true, note: '', audit: '' })
    expect(row).toMatchObject({ kind: 'app_protocol', value: 'bittorrent, quic' })
    expect(row.legacy).toBeUndefined()
    const { routes, errors } = rowsToRoutes([{ kind: 'app_protocol', value: 'TLS，Http', outbound: 'direct', enabled: true, note: '', audit: '' }])
    expect(errors).toEqual({})
    expect(routes[0]!.matcher).toEqual({ app_protocol: ['tls', 'http'] })
    const bad = rowsToRoutes([{ kind: 'app_protocol', value: 'tls, ssh', outbound: 'direct', enabled: true, note: '', audit: '' }])
    expect(bad.errors).toEqual({ 0: '应用层协议填 tls、http、quic、bittorrent：ssh' })
  })

  it('inserts new rules before a trailing fallback', () => {
    const add = { kind: 'domain_suffix' as const, value: 'example.net', outbound: 'direct', enabled: true, note: '', audit: '' }
    const fb = { kind: 'fallback' as const, value: '', outbound: 'US', enabled: true, note: '', audit: '' }
    expect(insertRule([fb], add)).toEqual([add, fb])
    expect(insertRule([add], fb)).toEqual([add, fb])
    expect(insertRule([], add)).toEqual([add])
  })

  it('counts and renames rules that point at an outbound', () => {
    const rows = [
      { kind: 'domain_suffix' as const, value: 'a', outbound: 'US-LAX-01', enabled: true, note: '', audit: '' },
      { kind: 'fallback' as const, value: '', outbound: 'direct', enabled: true, note: '', audit: '' },
    ]
    // 按 tag 原样精确匹配（与后端 checkRouteRefs、下发和 pdnd 一致）
    expect(rulesUsing(rows, 'US-LAX-01')).toBe(1)
    expect(rulesUsing(rows, 'us-lax-01')).toBe(0)
    expect(rulesUsing(rows, 'HK')).toBe(0)
    expect(renameOutbound(rows, 'US-LAX-01', ' US-SJC ').map((r) => r.outbound)).toEqual(['US-SJC', 'direct'])
    expect(renameOutbound(rows, '', 'x')).toEqual(rows)
  })

  it('validates outbound rows like validateRoutingPayload', () => {
    const ok = rowsToOutbounds([{ tag: ' US-LAX-01 ', type: 'shadowsocks', settings: '{"server":"a"}' }, { tag: 'hk', type: 'socks', settings: '{"server":"proxy.example.com","server_port":1080}' }])
    expect(ok.errors).toEqual({})
    expect(ok.outbounds).toEqual([
      { tag: 'US-LAX-01', type: 'shadowsocks', settings: { server: 'a' } },
      { tag: 'hk', type: 'socks', settings: { server: 'proxy.example.com', server_port: 1080 } },
    ])
    const bad = rowsToOutbounds([
      { tag: 'Direct', type: 'shadowsocks', settings: '{}' },
      { tag: 'hk', type: 'shadowsocks', settings: '{' },
      { tag: 'HK', type: 'shadowsocks', settings: '{}' },
      { tag: '', type: 'shadowsocks', settings: '[]' },
      { tag: 'x'.repeat(65), type: 'shadowsocks', settings: '{}' },
      { tag: 'arr', type: 'shadowsocks', settings: '[1]' },
    ])
    expect(bad.errors).toEqual({ 0: '不能叫 direct 或 block', 1: 'settings 不是合法的 JSON', 2: '标签重复', 3: '标签 1–64 字', 4: '标签 1–64 字', 5: 'settings 必须是 JSON 对象' })
  })

  it('rejects outbound types the node cannot dial and incomplete proxy settings', () => {
    const r = rowsToOutbounds([
      { tag: 'a', type: 'vless', settings: '{}' },
      { tag: 'b', type: 'wireguard', settings: '{}' },
      { tag: 'c', type: 'socks', settings: '{}' },
      { tag: 'd', type: 'http', settings: '{"server":"h","server_port":70000}' },
      { tag: 'e', type: 'http', settings: '{"server":"h.example.com","server_port":443,"tls":true}' },
    ])
    expect(r.errors).toEqual({
      0: '节点端不支持 vless，只能用 socks、http、shadowsocks、direct、group',
      1: '节点端不支持 wireguard，只能用 socks、http、shadowsocks、direct、group',
      2: '请填服务器地址',
      3: '端口为 1–65535 的整数',
    })
  })
})
