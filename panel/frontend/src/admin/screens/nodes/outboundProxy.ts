/**
 * 代理出站的「填表」与「粘贴链接」：把 SOCKS5 / HTTP / HTTPS 出站的 settings 与表单字段互相转换。
 * 键名就是节点端 pdnd/outbound 读的那几个（Server、ParseTLS）：server、server_port、username、password，
 * HTTPS 另有 tls、server_name、insecure。HTTPS 在库里仍是 type=http 加 tls=true，不另造类型。
 * 另有直连（只有源 IP）与出站组（在别的出站里按策略选一个），以及各出站共用的「源 IP」（send_through）。
 */

/** 界面上的出站种类；socks5 存成 type=socks，https 存成 type=http 加 tls=true */
export type ProxyKind = 'socks5' | 'http' | 'https' | 'shadowsocks' | 'direct' | 'group'

export const PROXY_KINDS: ReadonlyArray<readonly [ProxyKind, string]> = [
  ['socks5', 'SOCKS5'],
  ['http', 'HTTP'],
  ['https', 'HTTPS'],
  ['shadowsocks', 'Shadowsocks'],
  ['direct', '直连'],
  ['group', '出站组'],
]

/** 表单管的键：改表单时先清掉这些，再按表单重写；别的键（如 alpn、fingerprint）原样保留 */
const MANAGED_KEYS = ['server', 'server_port', 'port', 'username', 'password', 'tls', 'server_name', 'sni', 'insecure'] as const

export interface ProxyForm {
  server: string
  /** 输入框里的文本 */
  port: string
  username: string
  password: string
  sni: string
  insecure: boolean
}

export const emptyProxyForm = (): ProxyForm => ({ server: '', port: '', username: '', password: '', sni: '', insecure: false })

type Settings = Record<string, unknown>

/** 出站 settings 里的源 IP 键（见文件末尾「源 IP」一节） */
export const SEND_THROUGH = 'send_through'

const isObject = (v: unknown): v is Settings => !!v && typeof v === 'object' && !Array.isArray(v)

/** 解析 settings 文本：不是 JSON 对象就返回 null（只能用 JSON 框编辑） */
export function parseSettings(text: string): Settings | null {
  if (!text.trim()) return {}
  try {
    const v: unknown = JSON.parse(text)
    return isObject(v) ? v : null
  } catch {
    return null
  }
}

/** 表单能完整表达这份 settings 吗：嵌套的 tls 对象（含证书、指纹等）只能用 JSON 编辑，免得表单把它改丢 */
export const proxyFormUsable = (settings: Settings | null): settings is Settings => settings !== null && !isObject(settings.tls)

/** 这一行在界面上是哪一种；节点端不支持的类型返回 null */
export function proxyKindOf(type: string, settings: Settings | null): ProxyKind | null {
  if (type === 'socks') return 'socks5'
  if (type === 'shadowsocks') return 'shadowsocks'
  if (type === 'direct') return 'direct'
  if (type === 'group') return 'group'
  if (type === 'http') return settings && (settings.tls === true || isObject(settings.tls)) ? 'https' : 'http'
  return null
}

/** 列表里的类型文字：HTTPS 显示成 HTTPS、socks 显示成 SOCKS5，节点端不支持的原样标出 */
export function outboundKindLabel(type: string, settingsText: string): string {
  const kind = proxyKindOf(type, parseSettings(settingsText))
  return kind ? PROXY_KINDS.find(([k]) => k === kind)![1] : `${type}（节点端不支持）`
}

const text = (v: unknown): string => (typeof v === 'string' ? v : typeof v === 'number' ? String(v) : '')

export function proxyFormFrom(settings: Settings): ProxyForm {
  return {
    server: text(settings.server),
    port: text(settings.server_port ?? settings.port),
    username: text(settings.username),
    password: text(settings.password),
    sni: text(settings.server_name ?? settings.sni),
    insecure: settings.insecure === true,
  }
}

/** 按表单重写 settings：端口是纯数字就写成数字，否则原样留着让校验报错；空的键不写 */
export function applyProxyForm(kind: ProxyKind, form: ProxyForm, base: Settings): Settings {
  const rest: Settings = { ...base }
  for (const k of MANAGED_KEYS) delete rest[k]
  const out: Settings = {}
  if (form.server.trim()) out.server = form.server.trim()
  const port = form.port.trim()
  if (port) out.server_port = /^\d+$/.test(port) ? Number(port) : port
  if (form.username) out.username = form.username
  if (form.password) out.password = form.password
  if (kind === 'https') {
    out.tls = true
    if (form.sni.trim()) out.server_name = form.sni.trim()
    if (form.insecure) out.insecure = true
  }
  return { ...out, ...rest }
}

const encoder = new TextEncoder()
const HOST = /^[A-Za-z0-9.-]+$|^[0-9A-Fa-f:]+$|^[0-9A-Fa-f:.]+$/

/** 表单校验：返回第一条错误（没有就是 null）。SOCKS5 的用户名、密码各不超过 255 字节；HTTP 的用户名不能含冒号（Basic 认证以冒号分隔） */
export function proxyFormError(kind: ProxyKind, f: ProxyForm): string | null {
  const server = f.server.trim()
  if (!server) return '请填服务器地址'
  if (server.length > 253 || !HOST.test(server)) return '服务器地址只能是域名或 IP（IPv6 不加方括号）'
  const port = f.port.trim()
  if (!/^\d+$/.test(port) || Number(port) < 1 || Number(port) > 65535) return '端口为 1–65535 的整数'
  if (encoder.encode(f.username).length > 255 || encoder.encode(f.password).length > 255) return '用户名、密码各不超过 255 字节'
  if (kind !== 'socks5' && f.username.includes(':')) return 'HTTP 代理的用户名不能含冒号'
  if (f.password && !f.username) return '填了密码就要填用户名'
  if (kind === 'https' && f.sni.trim() && !/^[A-Za-z0-9.-]+$/.test(f.sni.trim())) return 'SNI 只能是域名'
  return null
}

export type ProxyLink = { ok: true; kind: ProxyKind; form: ProxyForm; name: string } | { ok: false; error: string }

const SCHEMES: Record<string, ProxyKind> = { socks5: 'socks5', socks5h: 'socks5', socks: 'socks5', http: 'http', https: 'https' }

const decode = (s: string): string | null => {
  try {
    return decodeURIComponent(s)
  } catch {
    return null
  }
}

/**
 * 解析代理链接：socks5://用户:密码@主机:端口、http://…、https://…，用户名密码按 URL 编码；
 * 端口必须写明（各家默认端口不一）；#后面的备注当出站名返回。IPv6 写 [::1]:1080。
 */
export function parseProxyLink(input: string): ProxyLink {
  const raw = input.trim()
  const m = /^([A-Za-z][A-Za-z0-9+.-]*):\/\/(.+)$/.exec(raw)
  if (!m) return { ok: false, error: '链接要以 socks5://、http:// 或 https:// 开头' }
  const kind = SCHEMES[m[1]!.toLowerCase()]
  if (!kind) return { ok: false, error: `不支持的协议 ${m[1]}，只认 socks5、http、https` }
  // 不用 URL 类：浏览器对非特殊协议不解析主机（实测 Chromium 回空主机），而 http / https 又会吞掉默认端口，分不清「没写端口」
  const hashAt = m[2]!.indexOf('#')
  const rest = hashAt < 0 ? m[2]! : m[2]!.slice(0, hashAt)
  const rawName = hashAt < 0 ? '' : m[2]!.slice(hashAt + 1)
  const authority = rest.split(/[/?]/, 1)[0]!
  const at = authority.lastIndexOf('@')
  const userinfo = at < 0 ? '' : authority.slice(0, at)
  const hostPort = authority.slice(at + 1)
  const hp = /^(\[[^\]]*\]|[^:]*)(?::(.*))?$/.exec(hostPort)
  const server = (hp?.[1] ?? '').replace(/^\[|\]$/g, '')
  if (!server) return { ok: false, error: '缺少服务器地址' }
  if (!hp?.[2]) return { ok: false, error: '缺少端口，写成 主机:端口' }
  const colon = userinfo.indexOf(':')
  const username = decode(colon < 0 ? userinfo : userinfo.slice(0, colon))
  const password = decode(colon < 0 ? '' : userinfo.slice(colon + 1))
  const name = decode(rawName)
  if (username === null || password === null || name === null) return { ok: false, error: '用户名或密码的百分号编码不对' }
  const form: ProxyForm = { ...emptyProxyForm(), server, port: hp[2], username, password }
  const error = proxyFormError(kind, form)
  if (error) return { ok: false, error }
  return { ok: true, kind, form, name: name.trim() }
}

/** 切换种类：按新种类重写 type 与 settings，表单字段沿用（切到 HTTPS 才带 tls，切走就去掉 tls、SNI 与跳过校验） */
export function switchProxyKind(kind: ProxyKind, settingsText: string): { type: string; settings: string } {
  const base = parseSettings(settingsText) ?? {}
  // 组和别的出站的键互不相干：切进切出都从干净的 settings 开始，免得把服务器、密码留在组里被拒收
  if (kind === 'group') return { type: 'group', settings: JSON.stringify(Array.isArray(base.members) ? base : { members: [] }, null, 2) }
  if (Array.isArray(base.members)) return switchProxyKind(kind, '{}')
  // 直连只认源 IP：代理的服务器、密码不带过去
  if (kind === 'direct') return { type: 'direct', settings: JSON.stringify(typeof base[SEND_THROUGH] === 'string' ? { [SEND_THROUGH]: base[SEND_THROUGH] } : {}, null, 2) }
  if (kind === 'shadowsocks') return { type: 'shadowsocks', settings: JSON.stringify(base, null, 2) }
  const next = applyProxyForm(kind, kind === 'https' ? proxyFormFrom(base) : { ...proxyFormFrom(base), sni: '', insecure: false }, base)
  return { type: kind === 'socks5' ? 'socks' : 'http', settings: JSON.stringify(next, null, 2) }
}

/** 保存前的检查：socks / http 出站必须有服务器与合法端口（节点端读不到 server 会把整份配置当坏版本）；组按组的规则查，源 IP 各类共用 */
export function proxySettingsError(type: string, settings: Settings): string | null {
  if (type === 'group') return groupSettingsError(settings)
  if (SEND_THROUGH in settings) {
    const bad = sendThroughProblem(settings[SEND_THROUGH])
    if (bad) return bad
  }
  if (type !== 'socks' && type !== 'http') return null
  if (isObject(settings.tls)) return typeof settings.server === 'string' && settings.server.trim() ? null : '请填服务器地址'
  const kind = proxyKindOf(type, settings)!
  return proxyFormError(kind, proxyFormFrom(settings))
}

// ---------------------------------------------------------------------------
// 源 IP：settings.send_through。直连出站的 socket 绑在它上面，代理 / Shadowsocks 出站连上游那一跳从它发出。
// 与 Go normalizeSendThrough、节点端 outbound.SendThrough 同口径：IP 字面量，不收通配、组播、带网卡后缀，空 = 不绑。
// 三处各一张用例表，改口径三处一起改。
// ---------------------------------------------------------------------------
const IPV4 = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/

/** IPv6 规范写法（小写、压缩零段，IPv4 映射写成 ::ffff:xxxx:yyyy）；不是 IPv6 字面量返回 null */
function canonicalIPv6(a: string): string | null {
  if (!a.includes(':') || a.includes('%') || a.includes('[') || a.includes(']')) return null
  try {
    const h = new URL(`http://[${a}]/`).hostname
    return h.length > 2 ? h.slice(1, -1) : null
  } catch {
    return null
  }
}

/** 源 IP 的错误（没有就是 null）；空串与不带这个键一样，表示不绑 */
export function sendThroughProblem(value: unknown): string | null {
  if (value === null) return null
  if (typeof value !== 'string') return '源 IP 要填 IP 地址'
  const a = value.trim()
  if (!a) return null
  const bad = '源 IP 不能是通配或组播地址（不绑就留空）'
  if (IPV4.test(a)) {
    const first = Number(a.split('.')[0])
    return a === '0.0.0.0' || (first >= 224 && first <= 239) ? bad : null
  }
  const v6 = canonicalIPv6(a)
  if (v6 === null) return '源 IP 要填本机的 IPv4 或 IPv6 地址'
  // IPv4 映射地址按 IPv4 判（与 Go 的 Unmap 一致）：::ffff:0.0.0.0 与 ::ffff:224.0.0.0/4
  if (v6 === '::' || v6 === '::ffff:0:0' || /^ff[0-9a-f]{2}:/.test(v6) || /^::ffff:e[0-9a-f]{3}:/.test(v6)) return bad
  // IPv6 链路本地（fe80::/10）不带网卡名绑不上，与 Go 同样拒
  if (/^fe[89ab][0-9a-f]:/.test(v6)) return '源 IP 不能是 IPv6 链路本地地址（fe80::/10）'
  return null
}

/** 改源 IP：空的去掉这个键（输入框里的空白原样留着，保存时由后端规整）；别的键原样保留 */
export function withSendThrough(settings: Settings, value: string): Settings {
  const rest: Settings = { ...settings }
  delete rest[SEND_THROUGH]
  return value.trim() ? { ...rest, [SEND_THROUGH]: value } : rest
}

// ---------------------------------------------------------------------------
// 出站组：settings 只认 members、strategy、probe_url、probe_interval_s，与 Go validateGroupSettings、
// 节点端 kernel/outbound_group.go 同口径（检查地址的「主机是 IP 时只收公网」只在后端查，主机名 localhost 这里也拒）
// ---------------------------------------------------------------------------
export const GROUP_STRATEGIES: ReadonlyArray<readonly [string, string]> = [
  ['fallback', '按顺序：用第一个能用的'],
  ['hash', '按用户固定：同一用户总走同一个，坏了才换'],
]

const GROUP_KEYS = new Set(['members', 'strategy', 'probe_url', 'probe_interval_s'])

/** 成员输入框的文字 → 成员标签（逗号、顿号或空白分隔，去空） */
export const splitGroupMembers = (text: string): string[] => text.split(/[,，、\s]+/).filter(Boolean)

export const groupMembersOf = (settings: Settings | null): string[] => (Array.isArray(settings?.members) ? settings.members.filter((m): m is string => typeof m === 'string') : [])

const canonicalMember = (m: string): string => {
  const t = m.trim()
  const low = t.toLowerCase()
  return low === 'direct' || low === 'block' ? low : t
}

export function groupSettingsError(settings: Settings): string | null {
  const extra = Object.keys(settings).find((k) => !GROUP_KEYS.has(k))
  if (extra) return `出站组不认 ${extra}，只认 members、strategy、probe_url、probe_interval_s`
  const members = settings.members
  if (!Array.isArray(members) || members.length === 0 || members.length > 16) return '出站组要有 1 到 16 个成员'
  const seen = new Set<string>()
  for (const m of members) {
    if (typeof m !== 'string' || !m.trim()) return '成员标签不能为空'
    const key = canonicalMember(m)
    if (key === 'block') return '成员不能是「拦截」'
    if (seen.has(key)) return `成员 ${key} 重复`
    seen.add(key)
  }
  if (settings.strategy !== undefined && !GROUP_STRATEGIES.some(([k]) => k === settings.strategy)) return '策略只能是 fallback 或 hash'
  const url = settings.probe_url
  if (url !== undefined && url !== '') {
    const shapeBad = '检查地址须是 http://主机[:端口]/路径'
    if (typeof url !== 'string' || url.length > 256 || !/^http:\/\/[^/@\s#]+(\/[^\s#]*)?$/i.test(url)) return shapeBad
    // 正则放得过的端口越界、端口不是数字、括号没配对等，new URL 会抛错；端口 0 它照收，Go 两边都拒（端口 1–65535）
    let parsed: URL
    try {
      parsed = new URL(url)
    } catch {
      return shapeBad
    }
    if (parsed.port === '0') return shapeBad
    const host = parsed.hostname.toLowerCase().replace(/\.$/, '')
    if (host === 'localhost' || host.endsWith('.localhost')) return '检查地址的主机不能是 localhost'
  }
  const iv = settings.probe_interval_s
  if (iv !== undefined && (typeof iv !== 'number' || !Number.isInteger(iv) || iv < 5 || iv > 600)) return '检查间隔为 5 到 600 秒的整数'
  return null
}
