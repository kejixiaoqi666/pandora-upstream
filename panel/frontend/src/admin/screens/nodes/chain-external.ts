/**
 * 链式组「外部落地」的导入：把粘贴的分享链接或 Clash 配置里的 proxies 转成成员的外部出站（type + settings）。
 * 只接收入口节点能拨的类型；新增协议还需后台检查入口的 outbound_proto_v1 能力。
 */
import { decodeBase64, parseProtoLink, PROTO_SCHEMES, protoFromClash, type ChainExternalItem, type ChainExternalType } from './chain-external-proto'

export type { ChainExternalItem, ChainExternalType } from './chain-external-proto'

/**
 * 一条解析结果：成功是 item，失败是 error。where 只用来对上是哪一条：序号、协议、地址:端口，
 * 不带原链接（原文里常有用户名、密码、令牌，不能回显到界面）。
 */
export type ChainExternalParsed = { item: ChainExternalItem; error?: undefined; where: string } | { item?: undefined; error: string; where: string }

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
] as const

/** 2022 系列每段密钥 base64 解出来的字节数（与节点端、后端同口径）；chacha20 只能一段 */
const SS2022_KEY_LEN: Record<string, number> = {
  '2022-blake3-aes-128-gcm': 16,
  '2022-blake3-aes-256-gcm': 32,
  '2022-blake3-chacha20-poly1305': 32,
}

function ss2022KeyError(method: string, password: string): string | null {
  const want = SS2022_KEY_LEN[method]
  if (!want) return null
  const parts = password.split(':')
  if (method.includes('chacha20') && parts.length > 1) return '2022-blake3-chacha20-poly1305 不支持多段密钥'
  for (const part of parts) {
    if (!/^[A-Za-z0-9+/]+={0,2}$/.test(part)) return '2022 密钥要是 base64'
    try {
      if (atob(part).length !== want) return `2022 密钥长度不对（要 ${want} 字节）`
    } catch {
      return '2022 密钥要是 base64'
    }
  }
  return null
}

/** 本机、内网、保留地址（后端按完整规则再判一次，这里只挡常见的） */
function privateHost(host: string): boolean {
  const h = host.toLowerCase().replace(/\.$/, '')
  if (h === 'localhost' || h.endsWith('.localhost')) return true
  const v4 = /^(\d+)\.(\d+)\.(\d+)\.(\d+)$/.exec(h)
  if (v4) {
    const [a, b] = [Number(v4[1]), Number(v4[2])]
    return a === 0 || a === 10 || a === 127 || (a === 169 && b === 254) || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168) || (a === 100 && b >= 64 && b <= 127) || a >= 224
  }
  return h === '::' || h === '::1' || /^f[cd]/.test(h) || /^fe[89ab]/.test(h)
}

const UNSUPPORTED = ['hysteria2', 'hy2', 'hysteria', 'tuic', 'anytls', 'wireguard', 'mieru', 'naive', 'ssr', 'snell']

export const CHAIN_EXTERNAL_LABEL: Record<ChainExternalType, string> = { shadowsocks: 'Shadowsocks', socks: 'SOCKS5', http: 'HTTP', vless: 'VLESS', vmess: 'VMess', trojan: 'Trojan' }

/** 列表里一行外部落地的摘要：「Shadowsocks · a.example:8388」 */
export function externalSummary(ext: { type: string; settings: Record<string, unknown> }): string {
  const label = CHAIN_EXTERNAL_LABEL[ext.type as ChainExternalType] ?? ext.type
  const tls = ext.type === 'http' && ext.settings.tls === true ? 'S' : ext.settings.reality_public_key ? '+REALITY' : ''
  const server = String(ext.settings.server ?? '')
  const host = server.includes(':') ? `[${server}]` : server
  return `${label}${tls} · ${host}:${String(ext.settings.server_port ?? '')}`
}

/** 报错定位里能显示的协议名：只收认得的；主机只收像域名、IP 的字面，别的（夹着 @、:// 的凭据或载荷）一律不显示 */
const KNOWN_PROTOS = ['ss', 'socks', 'socks5', 'http', 'https', ...PROTO_SCHEMES, ...UNSUPPORTED]
// 域名至少两段（单段的 UUID、载荷不算），IPv6 必须带冒号
const SAFE_HOST = /^(?:[a-z0-9-]+\.)+[a-z0-9-]+\.?$|^[0-9a-f]*:[0-9a-f:.]*$/i

/**
 * 「第 3 条 · socks5 · b.example:1080」：只拼序号、协议、主机与端口，不含用户名密码与参数。
 * host 只能传已经按 URL 或 ss 格式拆出来的主机；认不出、解不开的链接不传，免得把载荷当主机显示。
 */
function whereOf(n: number | undefined, proto: string, host?: string, port?: unknown): string {
  const parts: string[] = []
  if (n) parts.push(`第 ${n} 条`)
  parts.push(KNOWN_PROTOS.includes(proto.toLowerCase()) ? proto.toLowerCase() : '未知协议')
  const h = (host ?? '').trim().replace(/^\[|\]$/g, '')
  const p = String(port ?? '')
  if (h && SAFE_HOST.test(h)) parts.push(`${h.includes(':') ? `[${h}]` : h}${/^\d{1,5}$/.test(p) ? `:${p}` : ''}`)
  return parts.join(' · ')
}

/** YAML 布尔：true / false 不分大小写；没写这个键是 false；空值与别的写法认不出，返回 null（调用方按不安全处理） */
function boolOf(v?: string): boolean | null {
  if (v === undefined) return false
  const t = v.toLowerCase()
  return t === 'true' ? true : t === 'false' ? false : null
}

function portOf(raw: unknown): number | null {
  const n = typeof raw === 'number' ? raw : Number(String(raw ?? '').trim())
  return Number.isInteger(n) && n >= 1 && n <= 65535 ? n : null
}

function hostOf(raw: string): string {
  return raw.replace(/^\[|\]$/g, '')
}

/** 按类型拼成后端收的 settings；缺字段或不合法返回错误文字 */
function build(name: string, type: ChainExternalType, f: { server: string; port: unknown; method?: string; password?: string; username?: string; tls?: boolean; sni?: string; insecure?: boolean }): ChainExternalItem | string {
  const server = hostOf(f.server.trim())
  const port = portOf(f.port)
  if (!server || /[\s/\\?#@]/.test(server)) return '地址不对'
  if (privateHost(server)) return '地址不能是本机、内网或保留地址'
  if (port === null) return '端口要在 1 到 65535 之间'
  if (f.insecure) return '不能跳过证书校验'
  // 只有 HTTPS 用得上 SNI；别的情况给了 SNI，丢掉就等于悄悄换了要校验的名字，拒掉
  if (f.sni && !(type === 'http' && f.tls)) return 'SNI 只能和 HTTPS 一起用'
  if (f.password && f.password.trim() && f.password.trim() !== f.password) return '密码首尾不能有空白'
  const password = f.password?.trim() ? f.password : ''
  const settings: ChainExternalItem['settings'] = { server, server_port: port }
  if (type === 'shadowsocks') {
    const method = (f.method ?? '').trim().toLowerCase()
    // 不把填的值插进提示：格式不对的链接里，这个位置可能是用户名
    if (!(CHAIN_SS_METHODS as readonly string[]).includes(method)) return '加密方式不支持（只收 AEAD 与 2022 系列）'
    if (!password) return '缺少密码'
    const keyErr = ss2022KeyError(method, password)
    if (keyErr) return keyErr
    settings.method = method
    settings.password = password
  } else {
    if (f.username) settings.username = f.username
    if (password) settings.password = password
    if (type === 'http' && f.tls) {
      settings.tls = true
      if (f.sni) settings.sni = f.sni
    }
  }
  return { name: name.trim() || `${server}:${port}`, type, settings }
}

/** 链接参数：键不分大小写、可以重复，每个值都看，有一个命中就算 */
function anyParam(q: URLSearchParams, keys: string[], hit: (v: string) => boolean): boolean {
  const want = keys.map((k) => k.toLowerCase())
  return [...q].some(([k, v]) => want.includes(k.toLowerCase()) && hit(v.toLowerCase()))
}

/** 跳过证书校验的参数：只有明确写 0 或 false 才算没跳过 */
const paramsInsecure = (q: URLSearchParams) => anyParam(q, ['allowInsecure', 'insecure', 'skip-cert-verify'], (v) => !['0', 'false'].includes(v))

/** 参数里另要 TLS 或别的安全层：只有空、0、false、none 才算没要 */
const paramsWantTLS = (q: URLSearchParams) => anyParam(q, ['tls', 'security'], (v) => !['', '0', 'false', 'none'].includes(v))

/**
 * 只认这几个链接参数（上面两条另外按值查）；别的参数（证书固定、客户端证书、混淆……）入口节点做不到，
 * 丢掉就等于悄悄去掉一条安全要求，所以带了就整条拒
 */
const LINK_PARAMS = ['sni', 'peer', 'allowinsecure', 'insecure', 'skip-cert-verify', 'tls', 'security', 'plugin']
const unknownParam = (q: URLSearchParams) => [...q.keys()].some((k) => !LINK_PARAMS.includes(k.toLowerCase()))

/** 解析一条分享链接；n 是第几条（从 1 起，报错定位用） */
export function parseExternalLink(raw: string, n?: number): ChainExternalParsed {
  const scheme = /^([a-z0-9+.-]+):\/\//i.exec(raw)?.[1]?.toLowerCase() ?? ''
  // 解析成功之前只给序号和协议：vless、vmess 一类的 userinfo、参数、BASE64 载荷里都可能有凭据
  const where = whereOf(n, scheme)
  if (UNSUPPORTED.includes(scheme)) return { where, error: `入口节点暂不能拨 ${scheme} 出站` }
  if (PROTO_SCHEMES.includes(scheme)) {
    try {
      const got = parseProtoLink(raw, scheme)
      return typeof got === 'string' ? { where, error: got } : { where, item: got }
    } catch {
      return { where, error: '链接格式不对' }
    }
  }
  if (scheme === 'ss') return parseSS(raw, n)
  if (!['socks5', 'socks', 'http', 'https'].includes(scheme)) return { where: whereOf(n, ''), error: '认不出的链接' }
  // 地址段（第一个 / ? # 之前）之后还有 @：多半是用户名或密码里有没转义的 / ? #，URL 会把凭据的一截当成主机，拒掉
  const rest = raw.slice(scheme.length + 3)
  const authEnd = rest.search(/[/?#\\]/) // URL 把反斜杠也当路径分隔
  if (authEnd >= 0 && rest.slice(authEnd).includes('@')) return { where, error: '链接里的用户名、密码要把 / ? # @ 转义（写成 %2F %3F %23 %40）' }
  let u: URL
  try {
    u = new URL(raw.replace(/^socks5?:/i, 'http:'))
  } catch {
    return { where, error: '链接格式不对' }
  }
  const at = whereOf(n, scheme, u.hostname, u.port || undefined)
  const type: ChainExternalType = scheme.startsWith('socks') ? 'socks' : 'http'
  const name = decodeURIComponent(u.hash.replace(/^#/, ''))
  // sni / peer 键不分大小写；给了两个不同的名字就不知道该校验哪个，拒掉
  const snis = [...new Set([...u.searchParams].filter(([k]) => ['sni', 'peer'].includes(k.toLowerCase())).map(([, v]) => v))]
  if (snis.length > 1) return { where: at, error: '链接里给了不止一个 SNI' }
  const sni = snis[0] ?? ''
  const insecure = paramsInsecure(u.searchParams)
  // TLS 只看 scheme（https://）；参数里另要 TLS 或别的安全层的，入口节点做不到，拒掉，不按明文导入
  const wantsTLS = paramsWantTLS(u.searchParams)
  if (unknownParam(u.searchParams) || anyParam(u.searchParams, ['plugin'], () => true)) return { where: at, error: '链接里有入口节点不认识的参数（如证书固定），不能导入' }
  if (wantsTLS && scheme !== 'https') return { where: at, error: scheme === 'http' ? '要 TLS 请写成 https:// 链接' : '入口节点不支持 SOCKS5 over TLS，不能按明文 SOCKS5 导入' }
  const got = build(name, type, {
    server: u.hostname,
    port: u.port || (scheme === 'https' ? 443 : scheme === 'http' ? 80 : 1080),
    username: decodeURIComponent(u.username),
    password: decodeURIComponent(u.password),
    tls: scheme === 'https',
    sni,
    insecure,
  })
  return typeof got === 'string' ? { where: at, error: got } : { where: at, item: got }
}

/** ss://BASE64(method:pass)@host:port#name（SIP002），或整段 BASE64(method:pass@host:port)#name */
function parseSS(raw: string, n?: number): ChainExternalParsed {
  // 地址在解开 BASE64 之后才知道；解开前报错只给序号和协议
  let where = whereOf(n, 'ss')
  const body = raw.slice(5)
  const hashAt = body.indexOf('#')
  const name = hashAt >= 0 ? decodeURIComponent(body.slice(hashAt + 1)) : ''
  let main = (hashAt >= 0 ? body.slice(0, hashAt) : body).split('?')[0]!.replace(/\/$/, '')
  const beforeHash = hashAt >= 0 ? body.slice(0, hashAt) : body
  // 第二个 ? 会让后面的参数并进前一个的值里，看不全，拒掉
  // 参数里还有 @：多半是密码里有没转义的 ?，地址会取错，拒掉
  const query = beforeHash.includes('?') ? beforeHash.slice(beforeHash.indexOf('?') + 1) : ''
  // 名称（# 之后）里有 @：多半是密码里有没转义的 #，地址会取错，拒掉
  if (query.includes('?') || query.includes('@') || (hashAt >= 0 && body.slice(hashAt).includes('@'))) return { where, error: 'ss 链接的参数写法认不出' }
  const q = new URLSearchParams(query)
  if (/[?&]plugin=/i.test(body) || anyParam(q, ['plugin'], () => true)) return { where, error: '带 plugin 的 Shadowsocks 入口节点不支持' }
  if (unknownParam(q)) return { where, error: '链接里有入口节点不认识的参数（如证书固定），不能导入' }
  if (anyParam(q, ['sni', 'peer'], (v) => v !== '')) return { where, error: 'SNI 只能和 HTTPS 一起用' }
  if (paramsInsecure(q)) return { where, error: '不能跳过证书校验' }
  if (paramsWantTLS(q)) return { where, error: 'Shadowsocks 不能再套 TLS，入口节点不支持' }
  if (!main.includes('@')) {
    const dec = decodeBase64(main)
    if (!dec || !dec.includes('@')) return { where, error: 'ss 链接解不开' }
    main = dec
  }
  const at = main.lastIndexOf('@')
  let user = decodeURIComponent(main.slice(0, at))
  if (!user.includes(':')) user = decodeBase64(user) ?? ''
  const colon = user.indexOf(':')
  if (colon < 0) return { where, error: 'ss 链接里没有加密方式与密码' }
  const hostPort = main.slice(at + 1)
  const m = /^(\[[^\]]+\]|[^:]+):(\d+)$/.exec(hostPort)
  if (!m) return { where, error: 'ss 链接里的地址端口不对' }
  where = whereOf(n, 'ss', m[1], m[2])
  const got = build(name, 'shadowsocks', { server: m[1]!, port: m[2], method: user.slice(0, colon), password: user.slice(colon + 1) })
  return typeof got === 'string' ? { where, error: got } : { where, item: got }
}

/** YAML 标量：带引号的取引号里的内容，不带引号的去掉行尾注释（空白后的 #） */
function scalar(v: string): string {
  const t = v.trim()
  const q = t[0]
  if (q === '"' || q === "'") {
    const end = t.indexOf(q, 1)
    if (end > 0) return t.slice(1, end)
  }
  return t.replace(/\s+#.*$/, '').trim()
}

/** YAML 键：带引号的 `"tls"` 与 `tls` 是同一个键 */
function keyOf(k: string): string {
  return k.trim().replace(/^(["'])(.*)\1$/, '$2')
}

/**
 * 这里不是完整的 YAML 解析器，只认平铺的 `key: value`。别的写法（嵌套字段、块标量 `|` `>`、锚点与合并键
 * `& * <<`、标签 `!`、重复的键、没收尾的行内写法）可能让密码里的内容盖掉 tls、server，或从别处继承 tls，
 * 所以整条记作「认不出」，fromClash 整条拒掉，不猜。
 */
const unreadable = new WeakSet<Record<string, string>>()

/** 记一个键值；写法认不出或键重复时把整条记作认不出 */
function put(rec: Record<string, string>, rawKey: string, rawValue: string) {
  const key = keyOf(rawKey)
  const v = rawValue.trim()
  if (key === '<<' || key in rec || /^[&*!|>]/.test(v)) unreadable.add(rec)
  // 带引号的值必须在本行收尾，收尾之后只能是注释（跨行的引号串会把密码里的内容读成别的字段）
  const q = v[0]
  if (q === '"' || q === "'") {
    const end = v.indexOf(q, 1)
    const after = end < 0 ? '' : v.slice(end + 1).trim()
    if (end < 0 || (after && !after.startsWith('#'))) unreadable.add(rec)
  }
  rec[key] = scalar(v)
}

/** 拆 Clash 行内写法 `{name: a, type: ss, ...}` 的键值（值里不含逗号与花括号）；收尾的 `}` 之后（如行尾注释）不要 */
function flowMap(text: string): Record<string, string> {
  const out: Record<string, string> = {}
  const inner = text.trim().replace(/^\{/, '')
  let quote = ''
  let quoted = false // 刚收尾一个引号串，后面只能是空白、逗号、冒号或 }
  let cur = ''
  let closed = false
  let reality = false
  const parts: string[] = []
  for (const [i, ch] of [...inner].entries()) {
    if (quote) {
      if (ch === quote) {
        quote = ''
        quoted = true
      }
      cur += ch
      continue
    }
    if (quoted && !/[\s,:}]/.test(ch)) unreadable.add(out)
    if (ch !== ' ' && ch !== '\t') quoted = false
    if (ch === '"' || ch === "'") {
      // 引号只能开在键或值的开头；不带引号的值中间出现引号（don't）会让后面的逗号、} 对不上，整条认不出
      const before = cur.trim()
      if (before !== '' && !/^(["']?)[\w-]+\1:$/.test(before)) unreadable.add(out)
      quote = ch
    } else if (ch === '{' && !reality && /^\s*reality-opts:\s*$/.test(cur)) {
      reality = true
    } else if (ch === '}' && reality) {
      reality = false
    } else if (ch === '}') {
      closed = true
      // 收尾之后只能是注释
      const after = [...inner].slice(i + 1).join('').trim()
      if (after && !after.startsWith('#')) unreadable.add(out)
      break
    } else if (ch === '{' || ch === '[' || ch === ']') {
      unreadable.add(out) // 嵌套的映射或列表
    } else if (ch === ',' && !reality) {
      parts.push(cur)
      cur = ''
      continue
    }
    cur += ch
  }
  if (!closed) unreadable.add(out) // 跨行或引号没配对，后面的字段可能被吞掉
  if (cur.trim()) parts.push(cur)
  for (const p of parts) {
    const i = p.indexOf(':')
    if (i > 0) put(out, p.slice(0, i), p.slice(i + 1))
    else if (p.trim()) unreadable.add(out)
  }
  return out
}

/** 从 Clash 配置里取 proxies 下的每一项（行内 `- {…}` 与缩进块两种写法）；不是 Clash 配置返回 null */
export function clashProxies(text: string): Record<string, string>[] | null {
  const lines = text.split(/\r\n|\r|\n/)
  const start = lines.findIndex((l) => /^proxies:\s*$/.test(l))
  if (start < 0) return null
  const out: Record<string, string>[] = []
  const raws: string[] = []
  let last: Record<string, string> | null = null
  let isFlow = false
  let itemIndent = -1
  let fieldIndent = -1
  for (const line of lines.slice(start + 1)) {
    if (!line.trim() || line.trim().startsWith('#')) continue
    if (/^\S/.test(line)) break // 下一个顶层键
    const dash = /^(\s*)-\s+(.*)$/.exec(line)
    if (dash && (itemIndent < 0 || dash[1]!.length === itemIndent)) {
      itemIndent = dash[1]!.length
      const rest = dash[2]!
      raws.push(rest)
      isFlow = rest.trim().startsWith('{')
      last = isFlow ? flowMap(rest) : {}
      out.push(last)
      if (!isFlow) {
        fieldIndent = line.length - rest.length // 第一个键所在的列，后面的键要对齐它
        const i = rest.indexOf(':')
        if (i > 0) put(last, rest.slice(0, i), rest.slice(i + 1))
        else unreadable.add(last)
      }
      continue
    }
    if (!last) continue
    raws[raws.length - 1] += `\n${line}`
    const kv = /^(\s+)(["']?)([\w-]+)\2:(?:\s+(.*))?$/.exec(line)
    // 行内写法后面还有行、缩进不对齐（嵌套或块标量的内容）、不是 key: value 的，都认不出
    if (isFlow || !kv || kv[1]!.length !== fieldIndent) unreadable.add(last)
    else put(last, kv[3]!, kv[4] ?? '')
  }
  // 兜底：原文里出现了 tls / skip-cert-verify 键、却没解析出值的（`tls : true` 一类），也按认不出处理；
  // 带反斜杠的（双引号里的转义会改变键名、提前收尾字符串）不解，整条按认不出处理
  out.forEach((p, i) => {
    if (raws[i]!.includes('\\')) unreadable.add(p)
    for (const key of ['tls', 'skip-cert-verify']) {
      if (p[key] === undefined && new RegExp(`(^|[\\s{,])["']?${key}["']?\\s*:`).test(raws[i]!)) unreadable.add(p)
    }
  })
  return out
}

const CLASH_FIELDS = ['name', 'type', 'server', 'port', 'cipher', 'password', 'username', 'tls', 'sni', 'skip-cert-verify', 'udp', 'plugin']

/** 一项 Clash proxy 转成外部出站 */
export function fromClash(p: Record<string, string>, n?: number): ChainExternalParsed {
  const name = p.name ?? ''
  const type = (p.type ?? '').toLowerCase()
  // 认不出的写法里 server 也可能是被盖掉的，只给序号和协议
  if (unreadable.has(p)) return { where: whereOf(n, type), error: '这一条的写法认不出（只认平铺的 key: value），请改写后再导入' }
  // 只有入口节点能拨的类型才显示 server（像域名、IP 的才显示）；名称是自由文本，可能是整条分享链接，不显示
  const supported = type === 'ss' || type === 'socks5' || type === 'http'
  const where = whereOf(n, type, supported ? p.server : undefined, p.port)
  const tls = boolOf(p.tls)
  const insecure = boolOf(p['skip-cert-verify'])
  // 认不出的布尔写法不猜：跳过证书校验按「开了」拒，TLS 按「要加密」处理，都不会降级成明文或不校验
  if (insecure !== false) return { where, error: '不能跳过证书校验' }
  if (PROTO_SCHEMES.includes(type)) {
    if (tls === null) return { where, error: '认不出 tls 的取值，只收 true 或 false' }
    const ro = p['reality-opts'] ? flowMap(p['reality-opts']) : undefined
    if (ro && (unreadable.has(ro) || !ro['public-key'] || Object.keys(ro).some((k) => !['public-key', 'short-id'].includes(k)))) return { where, error: 'REALITY 参数认不出' }
    const got = protoFromClash(p, ro)
    return typeof got === 'string' ? { where, error: got } : { where, item: got }
  }
  // 只认入口节点做得到的字段；别的（证书固定、客户端证书、混淆……）丢掉就等于悄悄去掉一条要求，带了就整条拒
  if (supported && Object.keys(p).some((k) => !CLASH_FIELDS.includes(k))) return { where, error: '有入口节点不认识的字段（如证书固定），不能导入' }
  if (type === 'ss') {
    if (p.plugin) return { where, error: '带 plugin 的 Shadowsocks 入口节点不支持' }
    if (tls !== false) return { where, error: 'Shadowsocks 不能再套 TLS，入口节点不支持' }
    const got = build(name, 'shadowsocks', { server: p.server ?? '', port: p.port, method: p.cipher, password: p.password, sni: p.sni })
    return typeof got === 'string' ? { where, error: got } : { where, item: got }
  }
  if (type === 'socks5' || type === 'http') {
    // 节点端的 SOCKS5 出站不支持套 TLS：没明确写 false 的逐条报错，不降级成明文 SOCKS5（否则凭据走明文）
    if (type === 'socks5' && tls !== false) return { where, error: '入口节点不支持 SOCKS5 over TLS，不能按明文 SOCKS5 导入' }
    if (tls === null) return { where, error: '认不出 tls 的取值，只收 true 或 false' }
    const got = build(name, type === 'socks5' ? 'socks' : 'http', { server: p.server ?? '', port: p.port, username: p.username, password: p.password, tls, sni: p.sni })
    return typeof got === 'string' ? { where, error: got } : { where, item: got }
  }
  return { where, error: `入口节点暂不能拨 ${KNOWN_PROTOS.includes(type) ? type : '这种'} 出站` }
}

/** 解析粘贴的整段文本：Clash 配置取 proxies，否则按行当分享链接（整段 BASE64 订阅先解开） */
export function parseExternalText(text: string): ChainExternalParsed[] {
  const proxies = clashProxies(text)
  if (proxies) return proxies.map((p, i) => fromClash(p, i + 1))
  let body = text.trim()
  if (body && !body.includes('://')) body = decodeBase64(body.replace(/\s+/g, '')) ?? body
  return body
    .split(/\r\n|\r|\n/)
    .map((l) => l.trim())
    .filter(Boolean)
    .map((l, i) => parseExternalLink(l, i + 1))
}
