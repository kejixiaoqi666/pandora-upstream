/**
 * 链式组「外部落地」的导入：把粘贴的分享链接或 Clash 配置里的 proxies 转成成员的外部出站（type + settings）。
 * 类型只有入口节点（pdnd/outbound）能拨的，与后端 node/service/chain_external.go 同口径：shadowsocks、socks、http（含 HTTPS）
 * 各版本都行；vless、vmess、trojan、anytls、hysteria2、tuic 在 chain-external-proto.ts，要入口节点端支持多协议出站（后端加成员时把关）。
 * 认得出但入口节点拨不了的协议（hysteria v1、wireguard、ssr…）逐条报出来，不静默丢掉。
 */

import { decodeBase64, endpoint, parseProtoLink, PROTO_SCHEMES, protoFromClash, short, type ChainExternalItem, type ChainExternalType } from './chain-external-proto'

export type { ChainExternalItem, ChainExternalType } from './chain-external-proto'

/** 一条解析结果：成功是 item，失败是 error（带原文的前一截，便于对上是哪一条） */
export type ChainExternalParsed = { item: ChainExternalItem; error?: undefined; source: string } | { item?: undefined; error: string; source: string }

/** 与节点端 outbound.secureShadowsocksMethods 同表 */
export const CHAIN_SS_METHODS = [
  'aes-128-gcm',
  'aes-192-gcm',
  'aes-256-gcm',
  'chacha20-ietf-poly1305',
  'xchacha20-ietf-poly1305',
  '2022-blake3-aes-128-gcm',
  '2022-blake3-aes-256-gcm',
  '2022-blake3-chacha20-poly1305',
  '2022-blake3-chacha8-poly1305',
] as const

const UNSUPPORTED = ['hysteria', 'wireguard', 'wg', 'mieru', 'naive', 'naive+https', 'ssr', 'snell', 'juicity']

const SUPPORTED_HINT = '入口节点能拨 Shadowsocks、SOCKS5、HTTP(S)、VLESS、VMess、Trojan、AnyTLS、Hysteria2、TUIC'

export const CHAIN_EXTERNAL_LABEL: Record<ChainExternalType, string> = {
  shadowsocks: 'Shadowsocks',
  socks: 'SOCKS5',
  http: 'HTTP',
  vless: 'VLESS',
  vmess: 'VMess',
  trojan: 'Trojan',
  anytls: 'AnyTLS',
  hysteria2: 'Hysteria2',
  tuic: 'TUIC',
}

/** 列表里一行外部落地的摘要：「Shadowsocks · a.example:8388」 */
export function externalSummary(ext: { type: string; settings: Record<string, unknown> }): string {
  const label = CHAIN_EXTERNAL_LABEL[ext.type as ChainExternalType] ?? ext.type
  const tls = ext.type === 'http' && ext.settings.tls === true ? 'S' : ext.settings.reality_public_key ? '+REALITY' : ''
  const server = String(ext.settings.server ?? '')
  const host = server.includes(':') ? `[${server}]` : server
  return `${label}${tls} · ${host}:${String(ext.settings.server_port ?? '')}`
}

/** 按类型拼成后端收的 settings；缺字段或不合法返回错误文字 */
function build(name: string, type: ChainExternalType, f: { server: string; port: unknown; method?: string; password?: string; username?: string; tls?: boolean; sni?: string; insecure?: boolean }): ChainExternalItem | string {
  const settings = endpoint(f.server, f.port)
  if (typeof settings === 'string') return settings
  if (type === 'shadowsocks') {
    const method = (f.method ?? '').trim().toLowerCase()
    if (!(CHAIN_SS_METHODS as readonly string[]).includes(method)) return `加密方式不支持：${method || '空'}（只收 AEAD 与 2022 系列）`
    if (!f.password) return '缺少密码'
    settings.method = method
    settings.password = f.password
  } else {
    if (f.username) settings.username = f.username
    if (f.password) settings.password = f.password
    if (type === 'http' && f.tls) {
      settings.tls = true
      if (f.sni) settings.sni = f.sni
      if (f.insecure) settings.insecure = true
    }
  }
  return { name: name.trim() || `${String(settings.server)}:${String(settings.server_port)}`, type, settings }
}

/** 解析一条分享链接（ss / socks5 / socks / http / https，以及 chain-external-proto.ts 的几种） */
export function parseExternalLink(raw: string): ChainExternalParsed {
  const source = short(raw)
  const scheme = /^([a-z0-9+.-]+):\/\//i.exec(raw)?.[1]?.toLowerCase() ?? ''
  if (UNSUPPORTED.includes(scheme)) return { source, error: `入口节点暂不能拨 ${scheme} 出站，${SUPPORTED_HINT}` }
  if (scheme === 'ss') return parseSS(raw, source)
  if (PROTO_SCHEMES.includes(scheme)) {
    const got = parseProtoLink(raw, scheme)
    return typeof got === 'string' ? { source, error: got } : { source, item: got }
  }
  if (!['socks5', 'socks', 'http', 'https'].includes(scheme)) return { source, error: '认不出的链接' }
  let u: URL
  try {
    u = new URL(raw.replace(/^socks5?:/i, 'http:'))
  } catch {
    return { source, error: '链接格式不对' }
  }
  const type: ChainExternalType = scheme.startsWith('socks') ? 'socks' : 'http'
  const name = decodeURIComponent(u.hash.replace(/^#/, ''))
  const sni = u.searchParams.get('sni') ?? u.searchParams.get('peer') ?? ''
  const insecure = ['1', 'true'].includes(u.searchParams.get('allowInsecure') ?? u.searchParams.get('insecure') ?? '')
  const got = build(name, type, {
    server: u.hostname,
    port: u.port || (scheme === 'https' ? 443 : scheme === 'http' ? 80 : 1080),
    username: decodeURIComponent(u.username),
    password: decodeURIComponent(u.password),
    tls: scheme === 'https',
    sni,
    insecure,
  })
  return typeof got === 'string' ? { source, error: got } : { source, item: got }
}

/** ss://BASE64(method:pass)@host:port#name（SIP002），或整段 BASE64(method:pass@host:port)#name */
function parseSS(raw: string, source: string): ChainExternalParsed {
  const body = raw.slice(5)
  const hashAt = body.indexOf('#')
  const name = hashAt >= 0 ? decodeURIComponent(body.slice(hashAt + 1)) : ''
  let main = (hashAt >= 0 ? body.slice(0, hashAt) : body).split('?')[0]!.replace(/\/$/, '')
  if (/[?&]plugin=/.test(body)) return { source, error: '带 plugin 的 Shadowsocks 入口节点不支持' }
  if (!main.includes('@')) {
    const dec = decodeBase64(main)
    if (!dec || !dec.includes('@')) return { source, error: 'ss 链接解不开' }
    main = dec
  }
  const at = main.lastIndexOf('@')
  let user = decodeURIComponent(main.slice(0, at))
  if (!user.includes(':')) user = decodeBase64(user) ?? ''
  const colon = user.indexOf(':')
  if (colon < 0) return { source, error: 'ss 链接里没有加密方式与密码' }
  const hostPort = main.slice(at + 1)
  const m = /^(\[[^\]]+\]|[^:]+):(\d+)$/.exec(hostPort)
  if (!m) return { source, error: 'ss 链接里的地址端口不对' }
  const got = build(name, 'shadowsocks', { server: m[1]!, port: m[2], method: user.slice(0, colon), password: user.slice(colon + 1) })
  return typeof got === 'string' ? { source, error: got } : { source, item: got }
}

/** 去掉 YAML 标量的引号 */
function scalar(v: string): string {
  const t = v.trim()
  if ((t.startsWith('"') && t.endsWith('"')) || (t.startsWith("'") && t.endsWith("'"))) return t.slice(1, -1)
  return t
}

/** 拆 Clash 行内写法 `{name: a, type: ss, ...}` 的键值（值里不含逗号与花括号） */
function flowMap(text: string): Record<string, string> {
  const out: Record<string, string> = {}
  const inner = text.trim().replace(/^\{/, '').replace(/\}$/, '')
  let depth = 0
  let quote = ''
  let cur = ''
  const parts: string[] = []
  for (const ch of inner) {
    if (quote) {
      if (ch === quote) quote = ''
    } else if (ch === '"' || ch === "'") quote = ch
    else if (ch === '{' || ch === '[') depth++
    else if (ch === '}' || ch === ']') depth--
    else if (ch === ',' && depth === 0) {
      parts.push(cur)
      cur = ''
      continue
    }
    cur += ch
  }
  if (cur.trim()) parts.push(cur)
  for (const p of parts) {
    const i = p.indexOf(':')
    if (i > 0) out[p.slice(0, i).trim()] = scalar(p.slice(i + 1))
  }
  return out
}

/** 从 Clash 配置里取 proxies 下的每一项（行内 `- {…}` 与缩进块两种写法）；不是 Clash 配置返回 null */
export function clashProxies(text: string): Record<string, string>[] | null {
  const lines = text.split(/\r?\n/)
  const start = lines.findIndex((l) => /^proxies:\s*$/.test(l))
  if (start < 0) return null
  const out: Record<string, string>[] = []
  let cur: Record<string, string> | null = null
  let itemIndent = -1
  for (const line of lines.slice(start + 1)) {
    if (!line.trim() || line.trim().startsWith('#')) continue
    if (/^\S/.test(line)) break // 下一个顶层键
    const dash = /^(\s*)-\s+(.*)$/.exec(line)
    if (dash && (itemIndent < 0 || dash[1]!.length === itemIndent)) {
      itemIndent = dash[1]!.length
      const rest = dash[2]!
      if (rest.trim().startsWith('{')) {
        out.push(flowMap(rest))
        cur = null
      } else {
        cur = {}
        out.push(cur)
        const i = rest.indexOf(':')
        if (i > 0) cur[rest.slice(0, i).trim()] = scalar(rest.slice(i + 1))
      }
      continue
    }
    const kv = /^\s+([\w-]+):\s*(.*)$/.exec(line)
    if (cur && kv && kv[2] !== '') cur[kv[1]!] = scalar(kv[2]!)
  }
  return out
}

/** 一项 Clash proxy 转成外部出站 */
export function fromClash(p: Record<string, string>): ChainExternalParsed {
  const name = p.name ?? ''
  const source = short(name || `${p.server ?? ''}:${p.port ?? ''}`)
  const type = (p.type ?? '').toLowerCase()
  const yes = (v?: string) => v === 'true'
  if (type === 'ss') {
    if (p.plugin) return { source, error: '带 plugin 的 Shadowsocks 入口节点不支持' }
    const got = build(name, 'shadowsocks', { server: p.server ?? '', port: p.port, method: p.cipher, password: p.password })
    return typeof got === 'string' ? { source, error: got } : { source, item: got }
  }
  if (type === 'socks5' || type === 'http') {
    const tls = type === 'http' && yes(p.tls)
    const got = build(name, type === 'socks5' ? 'socks' : 'http', { server: p.server ?? '', port: p.port, username: p.username, password: p.password, tls, sni: p.sni, insecure: yes(p['skip-cert-verify']) })
    return typeof got === 'string' ? { source, error: got } : { source, item: got }
  }
  const proto = protoFromClash(p, flowMap)
  if (proto !== null) return typeof proto === 'string' ? { source, error: proto } : { source, item: proto }
  return { source, error: `入口节点暂不能拨 ${type || '未知'} 出站，${SUPPORTED_HINT}` }
}

/** 解析粘贴的整段文本：Clash 配置取 proxies，否则按行当分享链接（整段 BASE64 订阅先解开） */
export function parseExternalText(text: string): ChainExternalParsed[] {
  const proxies = clashProxies(text)
  if (proxies) return proxies.map(fromClash)
  let body = text.trim()
  if (body && !body.includes('://')) body = decodeBase64(body.replace(/\s+/g, '')) ?? body
  return body
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean)
    .map(parseExternalLink)
}
