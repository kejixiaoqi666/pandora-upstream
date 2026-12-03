import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { OutboundFields } from './OutboundFields'

const html = (type: string, settings: unknown) =>
  renderToStaticMarkup(<OutboundFields row={{ tag: 'US-LAX-01', type, settings: JSON.stringify(settings) }} disabled={false} onChange={() => {}} />)

describe('OutboundFields', () => {
  it('shows the fill-in form for SOCKS5 with the values from settings', () => {
    const out = html('socks', { server: 'proxy.example.com', server_port: 1080, username: 'u' })
    for (const label of ['标签', '类型', '服务器', '端口', '用户名（选填）', '密码（选填）', '粘贴代理链接，一键填好']) expect(out).toContain(label)
    expect(out).toContain('value="proxy.example.com"')
    expect(out).toContain('value="1080"')
    expect(out).not.toContain('SNI')
    // JSON 框默认收着
    expect(out).not.toContain('settings（JSON）')
  })

  it('shows SNI and skip-verify only for HTTPS', () => {
    const out = html('http', { server: 'proxy.example.com', server_port: 443, tls: true, server_name: 'sni.example.com', insecure: true })
    expect(out).toContain('SNI（选填）')
    expect(out).toContain('value="sni.example.com"')
    expect(out).toContain('跳过证书校验')
    expect(html('http', { server: 'p.example.com', server_port: 8080 })).not.toContain('SNI')
  })

  it('falls back to the JSON box for Shadowsocks, nested tls and unsupported types', () => {
    expect(html('shadowsocks', { server: 's', server_port: 8388 })).toContain('settings（JSON）')
    const nested = html('http', { server: 's.example.com', server_port: 443, tls: { certificate: 'x' } })
    expect(nested).toContain('表单管不了的设置')
    expect(nested).toContain('settings（JSON）')
    const vless = html('vless', { server: 's.example.com', server_port: 443 })
    expect(vless).toContain('vless（节点端不支持）')
    expect(vless).toContain('保存会被拒绝')
  })

  it('shows an error under the fields', () => {
    const out = renderToStaticMarkup(<OutboundFields row={{ tag: '', type: 'socks', settings: '{}' }} disabled={false} error="请填服务器地址" onChange={() => {}} />)
    expect(out).toContain('role="alert"')
    expect(out).toContain('请填服务器地址')
  })

  it('direct shows only the source IP, with the JSON box folded', () => {
    const out = html('direct', { send_through: '203.0.113.9' })
    expect(out).toContain('源 IP（选填）')
    expect(out).toContain('value="203.0.113.9"')
    expect(out).not.toContain('>服务器</label>')
    expect(out).not.toContain('settings（JSON）')
    expect(out).toContain('监听 IP')
  })

  it('proxies and Shadowsocks also offer the source IP and flag a bad one', () => {
    expect(html('socks', { server: 'p.example.com', server_port: 1080 })).toContain('源 IP（选填）')
    expect(html('shadowsocks', { server: 's', server_port: 8388, send_through: '224.0.0.1' })).toContain('通配或组播')
  })

  it('group shows members in order and the strategy, no source IP', () => {
    const out = html('group', { members: ['HK-01', 'direct'], strategy: 'hash' })
    expect(out).toContain('成员（按顺序，逗号分隔）')
    expect(out).toContain('value="HK-01, direct"')
    expect(out).toContain('怎么选成员')
    expect(out).toContain('连续 3 次失败')
    expect(out).not.toContain('源 IP')
  })
})
