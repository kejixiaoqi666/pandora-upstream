/**
 * 外部落地导入的公共件，以及要入口节点端支持多协议出站（outbound_proto_v1）的协议：
 * vless / vmess / trojan 的分享链接与 Clash 写法，转成后端 chain_external_proto.go 收的平铺 settings。
 * 只收裸 TCP 承载：ws / grpc / h2 / httpupgrade 等传输逐条报出来，不悄悄按裸 TCP 存；不收跳过证书校验。
 */

export type ChainExternalType = 'shadowsocks' | 'socks' | 'http' | 'vless' | 'vmess' | 'trojan'

type ChainExternalSettings = Record<string, string | number | boolean | string[]>

export interface ChainExternalItem {
  /** 订阅里的线路名（成员名） */
  name: string
  type: ChainExternalType
  settings: ChainExternalSettings
}

export function decodeBase64(s: string): string | null {
  try {
    const norm = s.replace(/-/g, '+').replace(/_/g, '/')
    const bin = atob(norm + '='.repeat((4 - (norm.length % 4)) % 4))
    return new TextDecoder().decode(Uint8Array.from(bin, (c) => c.charCodeAt(0)))
  } catch {
    return null
  }
}

function portOf(raw: unknown): number | null {
  const n = typeof raw === 'number' ? raw : Number(String(raw ?? '').trim())
  return Number.isInteger(n) && n >= 1 && n <= 65535 ? n : null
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

/** 地址与端口的公共检查，返回 settings 起头或错误文字 */
function endpoint(rawServer: string, rawPort: unknown): ChainExternalSettings | string {
  const server = rawServer.trim().replace(/^\[|\]$/g, '')
  const port = portOf(rawPort)
  if (!server || /[\s/\\?#@]/.test(server)) return '地址不对'
  if (privateHost(server)) return '地址不能是本机、内网或保留地址'
  if (port === null) return '端口要在 1 到 65535 之间'
  return { server, server_port: port }
}

/** 口令：首尾有空白报错（节点端会去掉首尾空白，与存的不一致），全是空白当没填 */
function secretOf(raw?: string): { value: string } | string {
  if (!raw?.trim()) return { value: '' }
  return raw.trim() === raw ? { value: raw } : '密码首尾不能有空白'
}

/** 需要入口节点端支持多协议出站的协议（分享链接的 scheme） */
export const PROTO_SCHEMES = ['vless', 'vmess', 'trojan']

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

/** 各协议导入时统一的字段（取自分享链接参数或 Clash 键） */
interface ProtoFields {
  server: string
  port: unknown
  uuid?: string
  password?: string
  /** 传输方式：空或 tcp 才收 */
  network?: string
  /** none / tls / reality；trojan 自带 TLS */
  security?: string
  sni?: string
  alpn?: string
  insecure?: boolean
  fingerprint?: string
  publicKey?: string
  shortId?: string
  flow?: string
  cipher?: string
  alterId?: string
}

/** alpn 收「h2,http/1.1」或「[h2, http/1.1]」 */
function alpnList(v?: string): string[] {
  return (v ?? '')
    .replace(/^\[|\]$/g, '')
    .split(',')
    .map((s) => s.trim().replace(/^["']|["']$/g, ''))
    .filter(Boolean)
}

/** 按协议拼成后端收的平铺 settings；不合法返回错误文字 */
function buildProto(name: string, type: ChainExternalType, f: ProtoFields): ChainExternalItem | string {
  const base = endpoint(f.server, f.port)
  if (typeof base === 'string') return base
  const st: ChainExternalSettings = base
  const network = (f.network ?? '').toLowerCase()
  if (network && network !== 'tcp') return `传输方式${['grpc', 'ws'].includes(network) ? ` ${network}` : ''} 暂不支持，只能用裸 TCP`
  if (f.insecure) return '不能跳过证书校验'
  const security = (f.security ?? '').toLowerCase()
  const reality = security === 'reality' || !!f.publicKey
  if (reality && !['vless', 'trojan'].includes(type)) return `${type} 不支持 REALITY`
  if (type === 'vless' || type === 'vmess') {
    if (!UUID_RE.test(f.uuid ?? '')) return 'UUID 格式不对'
    st.uuid = f.uuid!.toLowerCase()
  }
  if (type === 'trojan') {
    const pw = secretOf(f.password)
    if (typeof pw === 'string') return pw
    if (!pw.value) return '缺少密码'
    st.password = pw.value
  }
  const tls = !reality && (type === 'trojan' || security === 'tls')
  if (type === 'vless' || type === 'vmess') {
    if (tls) st.tls = true
    else if (!reality && security && security !== 'none') return '安全层不支持'
  }
  if (tls || reality) {
    if (f.sni) st.sni = f.sni
    const alpn = alpnList(f.alpn)
    if (alpn.length) st.alpn = alpn
    if (f.fingerprint) st.fingerprint = f.fingerprint.toLowerCase()
  }
  if (reality) {
    if (!f.publicKey?.trim()) return 'REALITY 缺少公钥（pbk）'
    if (!f.sni?.trim()) return 'REALITY 缺少 sni'
    st.reality_public_key = f.publicKey.trim()
    if (f.shortId) st.reality_short_id = f.shortId
  }
  if (type === 'vless' && f.flow) {
    if (f.flow !== 'xtls-rprx-vision') return 'flow 不支持（只收 xtls-rprx-vision）'
    st.flow = f.flow
  }
  if (type === 'vmess') {
    if (f.alterId && f.alterId !== '0') return 'VMess alterId 只支持 0（AEAD）'
    const cipher = (f.cipher ?? '').toLowerCase()
    if (cipher && cipher !== 'auto') st.security = cipher
  }
  return { name: name.trim() || `${String(st.server)}:${String(st.server_port)}`, type, settings: st }
}

const insecureKeys = ['allowinsecure', 'insecure', 'allow_insecure', 'skip-cert-verify']

function skipsVerification(fields: Iterable<[string, unknown]>): boolean {
  for (const [key, value] of fields) {
    if (insecureKeys.includes(key.toLowerCase()) && !['0', 'false'].includes(String(value).toLowerCase())) return true
  }
  return false
}

/** vmess://BASE64(JSON)（v2rayN 写法） */
function vmessLink(raw: string): ChainExternalItem | string {
  const dec = decodeBase64(raw.slice(8).split('#')[0]!.trim())
  let j: Record<string, unknown>
  try {
    j = JSON.parse(dec ?? '') as Record<string, unknown>
  } catch {
    return 'vmess 链接解不开'
  }
  if (!j || typeof j !== 'object' || Array.isArray(j)) return 'vmess 链接解不开'
  const known = ['v', 'ps', 'add', 'port', 'id', 'aid', 'scy', 'net', 'type', 'host', 'path', 'tls', 'sni', 'alpn', 'fp']
  if (Object.keys(j).some((k) => !known.includes(k) && !insecureKeys.includes(k.toLowerCase()))) return '有入口节点不认识的字段，不能导入'
  const s = (k: string) => (j[k] === undefined || j[k] === null ? '' : String(j[k]))
  if (s('type') && s('type') !== 'none') return '伪装类型暂不支持'
  return buildProto(s('ps'), 'vmess', {
    server: s('add'),
    port: s('port'),
    uuid: s('id'),
    alterId: s('aid'),
    cipher: s('scy'),
    network: s('net'),
    security: s('tls'),
    sni: s('sni') || s('host'),
    alpn: s('alpn'),
    fingerprint: s('fp'),
    insecure: skipsVerification(Object.entries(j)),
  })
}

/** 解析一条要多协议出站的分享链接；scheme 已由调用方认出 */
export function parseProtoLink(raw: string, scheme: string): ChainExternalItem | string {
  if (scheme === 'vmess') return vmessLink(raw)
  let u: URL
  try {
    u = new URL(raw.replace(/^[a-z0-9+.-]+:/i, 'https:'))
  } catch {
    return '链接格式不对'
  }
  if (!u.username || u.password || u.pathname !== '/' || u.search.includes('?', 1) || u.search.includes('@') || u.hash.includes('@')) return '链接格式不对'
  const allowed = ['type', 'security', 'sni', 'peer', 'alpn', 'fp', 'pbk', 'sid', 'headerType', 'flow', 'encryption']
  for (const key of u.searchParams.keys()) {
    if (insecureKeys.includes(key.toLowerCase())) continue
    if (!allowed.includes(key) || u.searchParams.getAll(key).length > 1) return '链接参数重复或不支持'
  }
  const q = (k: string) => u.searchParams.get(k) ?? ''
  if (q('encryption') && q('encryption') !== 'none') return '不支持这种加密方式'
  const name = decodeURIComponent(u.hash.replace(/^#/, ''))
  const user = decodeURIComponent(u.username)
  const common = {
    server: u.hostname,
    port: u.port || 443,
    sni: q('sni') || q('peer'),
    alpn: q('alpn'),
    insecure: skipsVerification(u.searchParams),
    fingerprint: q('fp'),
    network: q('type'),
    security: q('security'),
    publicKey: q('pbk'),
    shortId: q('sid'),
  }
  if (q('headerType') && q('headerType') !== 'none') return '伪装类型暂不支持'
  if (scheme === 'vless') return buildProto(name, 'vless', { ...common, uuid: user, flow: q('flow') })
  if (scheme === 'trojan') return buildProto(name, 'trojan', { ...common, password: user })
  return '认不出的链接'
}

/** 一项 Clash proxy 转成多协议外部出站。 */
export function protoFromClash(p: Record<string, string>, ro?: Record<string, string>): ChainExternalItem | string {
  const type = (p.type ?? '').toLowerCase()
  if (type !== 'vless' && type !== 'vmess' && type !== 'trojan') return '协议不支持'
  const publicKey = ro?.['public-key']
  if (skipsVerification(Object.entries(p))) return '不能跳过证书校验'
  const known = ['name', 'type', 'server', 'port', 'uuid', 'password', 'network', 'tls', 'servername', 'sni', 'alpn', 'client-fingerprint', 'reality-opts', 'flow', 'cipher', 'alterId', 'udp']
  if (Object.keys(p).some((k) => !known.includes(k) && !insecureKeys.includes(k.toLowerCase()))) return '有入口节点不认识的字段，不能导入'
  return buildProto(p.name ?? '', type, {
    server: p.server ?? '',
    port: p.port,
    uuid: p.uuid,
    password: p.password,
    network: p.network,
    security: publicKey ? 'reality' : p.tls?.toLowerCase() === 'true' ? 'tls' : '',
    sni: p.servername ?? p.sni,
    alpn: p.alpn,
    fingerprint: p['client-fingerprint'],
    publicKey,
    shortId: ro?.['short-id'],
    flow: p.flow,
    cipher: p.cipher,
    alterId: p.alterId,
  })
}
