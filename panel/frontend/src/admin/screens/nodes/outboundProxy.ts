/**
 * 代理出站的「填表」与「粘贴链接」：把 SOCKS5 / HTTP / HTTPS 出站的 settings 与表单字段互相转换。
 * 键名就是节点端 pdnd/outbound 读的那几个（Server、ParseTLS）：server、server_port、username、password，
 * HTTPS 另有 tls、server_name、insecure。HTTPS 在库里仍是 type=http 加 tls=true，不另造类型。
 */

/** 界面上的出站种类；socks5 存成 type=socks，https 存成 type=http 加 tls=true */
export type ProxyKind = 'socks5' | 'http' | 'https' | 'shadowsocks'

export const PROXY_KINDS: ReadonlyArray<readonly [ProxyKind, string]> = [
  ['socks5', 'SOCKS5'],
  ['http', 'HTTP'],
  ['https', 'HTTPS'],
  ['shadowsocks', 'Shadowsocks'],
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
  if (kind === 'shadowsocks') return { type: 'shadowsocks', settings: JSON.stringify(base, null, 2) }
  const next = applyProxyForm(kind, kind === 'https' ? proxyFormFrom(base) : { ...proxyFormFrom(base), sni: '', insecure: false }, base)
  return { type: kind === 'socks5' ? 'socks' : 'http', settings: JSON.stringify(next, null, 2) }
}

/** 保存前的检查：socks / http 出站必须有服务器与合法端口（节点端读不到 server 会把整份配置当坏版本） */
export function proxySettingsError(type: string, settings: Settings): string | null {
  if (type !== 'socks' && type !== 'http') return null
  if (isObject(settings.tls)) return typeof settings.server === 'string' && settings.server.trim() ? null : '请填服务器地址'
  const kind = proxyKindOf(type, settings)!
  return proxyFormError(kind, proxyFormFrom(settings))
}
