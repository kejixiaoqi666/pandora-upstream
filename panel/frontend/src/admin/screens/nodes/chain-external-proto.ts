/**
 * 外部落地导入的公共件，以及要入口节点端支持多协议出站（outbound_proto_v1）的协议：
 * vless / vmess / trojan / anytls / hysteria2 / tuic 的分享链接与 Clash 写法，转成后端 chain_external_proto.go 收的平铺 settings。
 * 只收裸 TCP 承载：ws / grpc / h2 / httpupgrade 等传输、端口跳跃逐条报出来，不悄悄按裸 TCP 存。
 */

export type ChainExternalType = 'shadowsocks' | 'socks' | 'http' | 'vless' | 'vmess' | 'trojan' | 'anytls' | 'hysteria2' | 'tuic'

export type ChainExternalSettings = Record<string, string | number | boolean | string[]>

export interface ChainExternalItem {
  /** 订阅里的线路名（成员名） */
  name: string
  type: ChainExternalType
  settings: ChainExternalSettings
}

export const short = (s: string) => (s.length > 48 ? `${s.slice(0, 48)}…` : s)

export function decodeBase64(s: string): string | null {
  try {
    const norm = s.replace(/-/g, '+').replace(/_/g, '/')
    const bin = atob(norm + '='.repeat((4 - (norm.length % 4)) % 4))
    return new TextDecoder().decode(Uint8Array.from(bin, (c) => c.charCodeAt(0)))
  } catch {
    return null
  }
}

export function portOf(raw: unknown): number | null {
  const n = typeof raw === 'number' ? raw : Number(String(raw ?? '').trim())
  return Number.isInteger(n) && n >= 1 && n <= 65535 ? n : null
}

/** 地址与端口的公共检查，返回 settings 起头或错误文字 */
export function endpoint(rawServer: string, rawPort: unknown): ChainExternalSettings | string {
  const server = rawServer.trim().replace(/^\[|\]$/g, '')
  const port = portOf(rawPort)
  if (!server || /[\s/\\?#@]/.test(server)) return '地址不对'
  if (port === null) return '端口要在 1 到 65535 之间'
  return { server, server_port: port }
}

/** 需要入口节点端支持多协议出站的协议（分享链接的 scheme） */
export const PROTO_SCHEMES = ['vless', 'vmess', 'trojan', 'anytls', 'hysteria2', 'hy2', 'tuic']

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

/** 各协议导入时统一的字段（取自分享链接参数或 Clash 键） */
interface ProtoFields {
  server: string
  port: unknown
  uuid?: string
  password?: string
  /** 传输方式：空或 tcp 才收 */
  network?: string
  /** none / tls / reality；trojan、anytls、hy2、tuic 自带 TLS */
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
  obfs?: string
  obfsPassword?: string
  up?: string
  down?: string
  hop?: string
  congestion?: string
  udpMode?: string
}

/** alpn 收「h2,http/1.1」或「[h2, http/1.1]」 */
function alpnList(v?: string): string[] {
  return (v ?? '')
    .replace(/^\[|\]$/g, '')
    .split(',')
    .map((s) => s.trim().replace(/^["']|["']$/g, ''))
    .filter(Boolean)
}

/** 带宽：「100」「100 Mbps」「1 Gbps」→ Mbps 整数；认不出返回 null */
function mbps(v?: string): number | null {
  if (!v?.trim()) return 0
  const m = /^(\d+)\s*(m|mbps|g|gbps)?$/i.exec(v.trim())
  if (!m) return null
  const n = Number(m[1])
  return /^g/i.test(m[2] ?? '') ? n * 1000 : n
}

/** 按协议拼成后端收的平铺 settings；不合法返回错误文字 */
export function buildProto(name: string, type: ChainExternalType, f: ProtoFields): ChainExternalItem | string {
  const base = endpoint(f.server, f.port)
  if (typeof base === 'string') return base
  const st: ChainExternalSettings = base
  const network = (f.network ?? '').toLowerCase()
  if (network && network !== 'tcp') return `传输方式 ${network} 暂不支持，只能用裸 TCP`
  if (f.hop) return '端口跳跃暂不支持，只能用单个端口'
  const security = (f.security ?? '').toLowerCase()
  const reality = security === 'reality' || !!f.publicKey
  if (reality && !['vless', 'trojan'].includes(type)) return `${type} 不支持 REALITY`
  if (type === 'vless' || type === 'vmess' || type === 'tuic') {
    if (!UUID_RE.test(f.uuid ?? '')) return 'uuid 格式不对'
    st.uuid = f.uuid!.toLowerCase()
  }
  if (type === 'trojan' || type === 'anytls' || type === 'hysteria2') {
    if (!f.password) return '缺少密码'
    st.password = f.password
  }
  if (type === 'tuic' && f.password) st.password = f.password
  const tlsBuiltIn = type !== 'vless' && type !== 'vmess'
  const tls = !reality && (tlsBuiltIn || security === 'tls')
  if (type === 'vless' || type === 'vmess') {
    if (tls) st.tls = true
    else if (!reality && security && security !== 'none') return `安全层 ${security} 不支持`
  }
  if (tls || reality) {
    if (f.sni) st.sni = f.sni
    const alpn = alpnList(f.alpn)
    if (alpn.length) st.alpn = alpn
    if (f.insecure && !reality) st.insecure = true
    if (f.fingerprint && type !== 'hysteria2' && type !== 'tuic') st.fingerprint = f.fingerprint.toLowerCase()
  }
  if (reality) {
    if (!f.publicKey) return 'REALITY 缺少公钥（pbk）'
    if (!f.sni) return 'REALITY 缺少 sni'
    st.reality_public_key = f.publicKey
    if (f.shortId) st.reality_short_id = f.shortId
  }
  if (type === 'vless' && f.flow) {
    if (f.flow !== 'xtls-rprx-vision') return `flow ${f.flow} 不支持（只收 xtls-rprx-vision）`
    st.flow = f.flow
  }
  if (type === 'vmess') {
    if (f.alterId && f.alterId !== '0') return 'VMess alterId 只支持 0（AEAD）'
    const cipher = (f.cipher ?? '').toLowerCase()
    if (cipher && cipher !== 'auto') st.security = cipher
  }
  if (type === 'hysteria2') {
    if (f.obfs && f.obfs !== 'salamander') return `混淆 ${f.obfs} 不支持（只收 salamander）`
    if (f.obfsPassword) st.obfs_password = f.obfsPassword
    const up = mbps(f.up)
    const down = mbps(f.down)
    if (up === null || down === null) return '带宽写法认不出（要 Mbps 数字）'
    if (up) st.up_mbps = up
    if (down) st.down_mbps = down
  }
  if (type === 'tuic') {
    if (f.congestion) st.congestion_control = f.congestion.toLowerCase()
    if (f.udpMode) st.udp_relay_mode = f.udpMode.toLowerCase()
  }
  return { name: name.trim() || `${String(st.server)}:${String(st.server_port)}`, type, settings: st }
}

const truthy = (v: string | null | undefined) => ['1', 'true'].includes((v ?? '').toLowerCase())

/** vmess://BASE64(JSON)（v2rayN 写法） */
function vmessLink(raw: string): ChainExternalItem | string {
  const dec = decodeBase64(raw.slice(8).split('#')[0]!.trim())
  let j: Record<string, unknown>
  try {
    j = JSON.parse(dec ?? '') as Record<string, unknown>
  } catch {
    return 'vmess 链接解不开'
  }
  const s = (k: string) => (j[k] === undefined || j[k] === null ? '' : String(j[k]))
  if (s('type') && s('type') !== 'none') return `伪装类型 ${s('type')} 暂不支持`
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
    insecure: truthy(s('allowInsecure')),
  })
}

/** 解析一条要多协议出站的分享链接；scheme 已由调用方认出 */
export function parseProtoLink(raw: string, scheme: string): ChainExternalItem | string {
  if (scheme === 'vmess') return vmessLink(raw)
  let u: URL
  try {
    u = new URL(raw.replace(/^[a-z0-9+.-]+:/i, 'http:'))
  } catch {
    return '链接格式不对'
  }
  const q = (k: string) => u.searchParams.get(k) ?? ''
  const name = decodeURIComponent(u.hash.replace(/^#/, ''))
  const user = decodeURIComponent(u.username)
  const pass = decodeURIComponent(u.password)
  const common = {
    server: u.hostname,
    port: u.port || 443,
    sni: q('sni') || q('peer'),
    alpn: q('alpn'),
    insecure: truthy(q('allowInsecure') || q('insecure') || q('allow_insecure')),
    fingerprint: q('fp'),
  }
  if (q('headerType') && q('headerType') !== 'none') return `伪装类型 ${q('headerType')} 暂不支持`
  switch (scheme) {
    case 'vless':
      return buildProto(name, 'vless', { ...common, uuid: user, network: q('type'), security: q('security'), publicKey: q('pbk'), shortId: q('sid'), flow: q('flow') })
    case 'trojan':
      return buildProto(name, 'trojan', { ...common, password: user, network: q('type'), security: q('security'), publicKey: q('pbk'), shortId: q('sid') })
    case 'anytls':
      return buildProto(name, 'anytls', { ...common, password: user, network: q('type'), security: q('security'), publicKey: q('pbk') })
    case 'hysteria2':
    case 'hy2':
      return buildProto(name, 'hysteria2', { ...common, password: pass ? `${user}:${pass}` : user, obfs: q('obfs'), obfsPassword: q('obfs-password'), hop: q('mport'), up: q('upmbps'), down: q('downmbps') })
    case 'tuic':
      return buildProto(name, 'tuic', { ...common, uuid: user, password: pass, congestion: q('congestion_control'), udpMode: q('udp_relay_mode') })
  }
  return '认不出的链接'
}

/** 一项 Clash proxy（已拆成扁平键值）转成多协议外部出站；不是这几种返回 null */
export function protoFromClash(p: Record<string, string>, nested: (text: string) => Record<string, string>): ChainExternalItem | string | null {
  const type = (p.type ?? '').toLowerCase()
  const map: Record<string, ChainExternalType> = { vless: 'vless', vmess: 'vmess', trojan: 'trojan', anytls: 'anytls', hysteria2: 'hysteria2', tuic: 'tuic' }
  const t = map[type]
  if (!t) return null
  const ro = p['reality-opts']?.trim().startsWith('{') ? nested(p['reality-opts']) : {}
  const publicKey = p['public-key'] ?? ro['public-key']
  return buildProto(p.name ?? '', t, {
    server: p.server ?? '',
    port: p.port,
    uuid: p.uuid,
    password: p.password,
    network: p.network,
    security: publicKey ? 'reality' : p.tls === 'true' ? 'tls' : '',
    sni: p.servername ?? p.sni,
    alpn: p.alpn,
    insecure: p['skip-cert-verify'] === 'true',
    fingerprint: p['client-fingerprint'],
    publicKey,
    shortId: p['short-id'] ?? ro['short-id'],
    flow: p.flow,
    cipher: p.cipher,
    alterId: p.alterId,
    obfs: p.obfs,
    obfsPassword: p['obfs-password'],
    up: p.up,
    down: p.down,
    hop: p.ports,
    congestion: p['congestion-controller'],
    udpMode: p['udp-relay-mode'],
  })
}
