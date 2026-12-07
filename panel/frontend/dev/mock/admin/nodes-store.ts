// 后台假后端：节点的存储、种子与小工具（从 nodes.ts 拆出）

import { randomUUID } from 'node:crypto'
import type { Json, MockContext, MockResult } from '../types.ts'
import { pools } from './nodes-infra.ts'
import { serverById, servers } from './nodes-infra-servers.ts'
import { NODE_PROTOCOL_SCHEMAS } from './node-schemas.ts'
import { GI, TI, type XBState, xbDefaults } from './nodes-xb.ts'
import { mockNow } from '../clock.ts'

// ---------------------------------------------------------------------------
// 工具
// ---------------------------------------------------------------------------
export const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })

export const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)

export const notFound = (message = '资源不存在或无权访问') => err(404, 'not_found', message)

export const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)

export const text = (v: unknown) => (typeof v === 'string' ? v : '')

export const int = (v: unknown) => (typeof v === 'number' && Number.isInteger(v) ? v : null)

export const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

const ago = (sec: number) => new Date(mockNow() - sec * 1000).toISOString()

const GB = 1024 ** 3

export const unknownField = (body: Json, allowed: readonly string[]) => Object.keys(body).find((k) => !allowed.includes(k)) ?? null

type Schema = { node_type: string; version: number; status: string; required: readonly string[] | null; allowed_properties: readonly string[] | null; enums?: Readonly<Record<string, readonly string[]>>; methods?: readonly string[]; property_types?: Readonly<Record<string, string>> }

export const SCHEMAS = NODE_PROTOCOL_SCHEMAS.schemas as unknown as readonly Schema[]

// ---------------------------------------------------------------------------
// 节点
// ---------------------------------------------------------------------------
export interface Node {
  id: string
  node_no: number
  row_version: number
  name: string
  deleted: boolean
  serving_status: string
  allow_standalone_sale: boolean
  relay_only: boolean
  server_id: string | null
  pool_ids: string[]
  node_type: string | null
  server_host: string | null
  server_port: number | null
  traffic_rate: number
  display_name: string | null
  country_code: string | null
  protocol_config: Json
  protocol_schema_version: number
  sort_order: number
  online_users: number
  online_ips: number
  traffic_bytes_24h: number
  created_at: string
  updated_at: string
  routing: { outbounds: Array<{ tag: string; type: string; settings: unknown }>; routes: Array<Json> }
  xb: XBState
  /** 入站证书心跳；null = 未报过 */
  cert: CertSnapshot | null
  /** REALITY 目标站自测（心跳带上来）；null = 没报过 */
  reality_target: RealitySnapshot | null
  /** 配置生效状态（Go NodeRow.EffectiveState）：假后端不推算，种子写定；缺省空串 */
  effective_state: '' | 'applied' | 'pending' | 'failed'
  /** 同 Go nodeApplyFailureResponse；phase=held 是面板暂缓下发（configSkipState），detail 是原因 */
  last_apply_failure: { phase: string; detail: string; at: string } | null
}

/** 同 Go handler 的 nodeRealityResponse */
interface RealitySnapshot {
  checked_at: string
  error_code: string | null
  tls13: boolean
  hybrid_ok: boolean
  group: number
  h2: boolean
  handshake_ms: number
}

/** 节点心跳就是所在服务器的心跳，同 Go row.ServerLastHeartbeatAt */
export const hbOf = (n: Node) => serverById(n.server_id)?.last_heartbeat_at ?? null

interface CertSnapshot {
  mode: 'acme' | 'file'
  identifier: string | null
  identifier_kind: 'domain' | 'ip' | null
  not_after: string | null
  error_code: string | null
  error_detail: string | null
  next_attempt_at: string | null
  reported_at: string
}

let nodeNo = 100

const serverAt = (i: number) => servers[i]!

export function node(p: Partial<Node> & Pick<Node, 'name' | 'node_type' | 'serving_status'>, server = 0): Node {
  nodeNo += 1
  const created = ago(86400 * 30)
  return {
    id: randomUUID(),
    node_no: nodeNo,
    row_version: 3,
    deleted: false,
    allow_standalone_sale: false,
    relay_only: false,
    server_id: serverAt(server).id,
    pool_ids: [pools[0]!.id],
    server_host: `n${nodeNo}.example.test`,
    server_port: 443,
    traffic_rate: 1,
    display_name: null,
    country_code: null,
    protocol_config: {},
    protocol_schema_version: 1,
    sort_order: (nodeNo - 100) * 10,
    online_users: 0,
    online_ips: 0,
    traffic_bytes_24h: 0,
    created_at: created,
    updated_at: created,
    routing: { outbounds: [], routes: [] },
    xb: xbDefaults(),
    cert: null,
    reality_target: null,
    effective_state: '',
    last_apply_failure: null,
    ...p,
  }
}

const fromNow = (ms: number) => new Date(mockNow() + ms).toISOString()

export const store: Node[] = [
  node(
    {
      name: '香港 01 · 原生',
      node_type: 'vless',
      serving_status: 'active',
      country_code: 'HK',
      online_users: 412,
      online_ips: 530,
      traffic_bytes_24h: Math.round(1.8 * 1024 * GB),
      protocol_config: { network: 'tcp', tls: 2, flow: 'xtls-rprx-vision', reality_settings: { dest: 'www.microsoft.com:443', server_name: 'www.microsoft.com', public_key: 'Hx3mQe9Z2y5rTq8WkVbN1cXyL0pOaSdFgHjK7uIoP4A', short_id: '6ba85179' } },
      // 目标站支持后量子：节点和它握手选到 X25519MLKEM768（4588）
      reality_target: { checked_at: ago(3 * 3600), error_code: null, tls13: true, hybrid_ok: true, group: 4588, h2: true, handshake_ms: 42 },
      xb: { ...xbDefaults(), tags: ['香港', '原生'], limit_bytes: 2 * TI, used_bytes: Math.round(1.2 * TI), reset_day: 1 },
    },
    0,
  ),
  node(
    {
      name: '香港 02 · IPLC',
      node_type: 'hysteria2',
      serving_status: 'active',
      country_code: 'HK',
      server_port: 8443,
      online_users: 288,
      online_ips: 301,
      traffic_bytes_24h: Math.round(1.12 * 1024 * GB),
      protocol_config: { cert_path: '/etc/pandora/tls.crt', key_path: '/etc/pandora/tls.key', bandwidth: { up: 200, down: 1000 } },
      cert: {
        mode: 'file',
        identifier: null,
        identifier_kind: null,
        not_after: fromNow(10 * 86400000),
        error_code: null,
        error_detail: null,
        next_attempt_at: null,
        reported_at: ago(300),
      },
      xb: {
        ...xbDefaults(),
        tags: ['香港', 'IPLC'],
        schedule: [{ start: '00:00', end: '08:00', rate: 0.5 }],
        relays: [
          {
            id: 'a1000001-0000-4000-8000-000000000001',
            name: '香港 02 · 中转 A',
            server_host: 'relay-hk-a.example.test',
            server_port: 443,
            sni: null,
            host_header: null,
            enabled: true,
            sort_order: 0,
            row_version: 1,
            created_at: ago(86400 * 14),
            updated_at: ago(86400 * 14),
          },
          {
            id: 'a1000001-0000-4000-8000-000000000002',
            name: '香港 02 · 中转 B',
            server_host: 'relay-hk-b.example.test',
            server_port: 8443,
            sni: 'n102.example.test',
            host_header: null,
            enabled: false,
            sort_order: 10,
            row_version: 1,
            created_at: ago(86400 * 13),
            updated_at: ago(86400 * 13),
          },
        ],
      },
    },
    0,
  ),
  node(
    {
      name: '东京 03',
      node_type: 'trojan',
      serving_status: 'active',
      country_code: 'JP',
      online_users: 356,
      online_ips: 402,
      traffic_bytes_24h: Math.round(1.49 * 1024 * GB),
      protocol_config: {
        network: 'tcp',
        tls: 2,
        reality_settings: {
          dest: 'www.apple.com:443',
          server_name: 'www.apple.com',
          // 读接口会抹掉私钥，假数据只要有值即可；别放像真密钥的串（gitleaks 会拦）
          private_key: 'mock-reality-private-key',
          public_key: 'Qw2Er4Ty6Ui8Op0As1Df3Gh5Jk7Lz9Xc2Vb4Nm6Qp8R',
          short_id: '3f9a7c21',
        },
      },
      // 目标站只支持 X25519：页面给出「换一个支持 X25519MLKEM768 的目标站」
      reality_target: { checked_at: ago(5 * 3600), error_code: null, tls13: true, hybrid_ok: false, group: 29, h2: true, handshake_ms: 118 },
      // 「暂缓下发」演示（诊断列里证书警告排在它前面，所以放在证书正常的这台）：私有路由用了域名分类，面板还没拿到域名表（上次下载 503）：只有这个节点等，照旧跑现有配置。
      // 原因原话照 Go：geoSiteRuleSet 的说明 + ruleSetResolverFor 拼的上次失败，去掉开头的「暂缓下发：」（configSkipState）
      routing: { outbounds: [], routes: [{ priority: 10, matcher: { geosite: ['google'] }, outbound_tag: 'direct', enabled: true, note: '谷歌直出', audit: '' }] },
      effective_state: 'pending',
      last_apply_failure: {
        phase: 'held',
        detail: '域名表还没拿到（面板发现有启用的规则用到它后，10 分钟内会去下载 v2fly 域名表；后台开关「暂停下载域名分类数据」开着时不下载）；上次下载失败：取校验和: 数据源返回 HTTP 503',
        at: ago(40),
      },
    },
    1,
  ),
  // 「心跳超时仍下发」演示——所在服务器 15 分钟没心跳，列表显示离线、仍在下发
  node(
    {
      name: '新加坡 02',
      node_type: 'shadowsocks',
      serving_status: 'active',
      country_code: 'SG',
      server_port: 8388,
      online_users: 0,
      traffic_bytes_24h: 864 * GB,
      protocol_config: { cipher: 'aes-256-gcm' },
    },
    2,
  ),
  node({ name: '洛杉矶 01', node_type: 'vless', serving_status: 'active', country_code: 'US', pool_ids: [pools[1]!.id], online_users: 96, online_ips: 110, traffic_bytes_24h: 540 * GB, protocol_config: { network: 'ws', tls: 0, ws_path: '/ws' }, xb: { ...xbDefaults(), tags: ['流媒体'], limit_bytes: 500 * GI, used_bytes: 540 * GI, reset_day: 20, exceeded_at: ago(86400) } }, 3),
  node(
    {
      name: '首尔 01 · 灰度',
      node_type: 'tuic',
      serving_status: 'disabled',
      country_code: 'KR',
      pool_ids: [pools[2]!.id],
      protocol_config: { cert_mode: 'acme' },
      // IP 证书申请失败：80 端口没放行
      cert: {
        mode: 'acme',
        identifier: '192.0.2.10',
        identifier_kind: 'ip',
        not_after: null,
        error_code: 'validation_failed',
        error_detail: 'Connection refused during HTTP-01 challenge',
        next_attempt_at: fromNow(15 * 60 * 1000),
        reported_at: ago(30),
      },
    },
    1,
  ),
  node({ name: '新加坡 03', node_type: 'anytls', serving_status: 'draft', country_code: 'SG', protocol_config: {} }, 2),
  node({ name: '台北 01', node_type: 'vmess', serving_status: 'retired', country_code: 'TW', protocol_config: { network: 'ws', tls: 0 } }, 5),
  // R105：在役但没划进权限组，不服务任何用户
  node({ name: '香港 03', node_type: 'shadowsocks', serving_status: 'active', country_code: 'HK', server_port: 8389, pool_ids: [], protocol_config: { cipher: 'aes-256-gcm' } }, 0),
  // R108：新服务器（大阪，草稿）上刚接入完的草稿节点，等「上线」一步推到 active
  node({ name: '大阪 01', node_type: 'shadowsocks', serving_status: 'draft', country_code: 'JP', server_port: 8388, pool_ids: [pools[1]!.id], protocol_config: { cipher: 'aes-256-gcm' } }, 7),
  // R113：同一台新服务器上、划进还没绑套餐的新池的节点——首次搭建的常态，上线成功但带 warnings
  node({ name: '大阪 02', node_type: 'shadowsocks', serving_status: 'draft', country_code: 'JP', server_port: 8389, pool_ids: [pools[4]!.id], protocol_config: { cipher: 'aes-256-gcm' } }, 7),
  node(
    {
      name: '法兰克福 01 · ECH',
      node_type: 'trojan',
      serving_status: 'active',
      country_code: 'DE',
      protocol_config: { network: 'tcp', tls: 1, cert_mode: 'acme' },
      cert: {
        mode: 'acme',
        identifier: 'fra1.example.com',
        identifier_kind: 'domain',
        not_after: fromNow(5 * 86400000),
        error_code: 'rate_limited',
        error_detail: null,
        next_attempt_at: fromNow(3600000),
        reported_at: ago(90),
      },
      xb: {
        ...xbDefaults(),
        tags: ['欧洲'],
        ech: { public_name: 'ech.example.test', config_list: 'YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXowMTIzNDU2Nzg5QUJDREVGR0g=', created_at: ago(86400 * 3) },
      },
    },
    4,
  ),
  // 没绑服务器的草稿：节点先作为配置存着（不占端口、不下发），详情「身份与操作」里绑定后才能上线
  node({ name: '伦敦 01', node_type: 'trojan', serving_status: 'draft', server_id: null, country_code: 'GB', protocol_config: { network: 'tcp', tls: 1, cert_mode: 'acme' } }),
  // 链式组种子（chain-groups.ts 的 seedGroup）的落地：单独几个，免得把上面的演示折进链式组；不划权限组、只放在心跳正常的服务器上
  ...([['香港 05 · 落地', 'HK', 0], ['洛杉矶 05 · 落地', 'US', 3], ['东京 05 · 落地', 'JP', 1], ['新加坡 05 · 落地', 'SG', 0], ['台北 05 · 落地', 'TW', 1]] as const).map(([name, country_code, server]) =>
    node({ name, node_type: 'shadowsocks', serving_status: 'active', country_code, server_port: 8390, pool_ids: [], protocol_config: { cipher: 'aes-256-gcm' } }, server),
  ),
]

store[0]!.routing = { outbounds: [], routes: [{ priority: 10, matcher: { domain_suffix: ['openai.com'] }, outbound_tag: 'US-LAX-01', enabled: true, note: '', audit: '' }] }
