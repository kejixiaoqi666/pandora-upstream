// 服务器的 zod schema：列表与详情、在线升级回执、实例、安装令牌、切换与删除回执、对端丢包（12-07 从 nodes/schemas.ts 拆出，只搬不改）

import { z } from 'zod'
import { iso, list, uuid } from '../nodes/schemas'

// ---------------------------------------------------------------------------
// 服务器（GET v1/servers 与 /servers/{id}，node/handler 的 serverResponse）：指针字段全是 null 而不是缺键
// ---------------------------------------------------------------------------
// 库里只有这五态（00018_node.sql）
const SERVER_STATUSES = ['draft', 'ready', 'draining', 'maintenance', 'retired'] as const

export type ServerStatus = (typeof SERVER_STATUSES)[number]

export const UPGRADE_STATUSES = ['sent', 'staged', 'succeeded', 'failed', 'rolled_back', 'timed_out'] as const

export type UpgradeStatus = (typeof UPGRADE_STATUSES)[number]

/** 最近一次在线升级任务（服务器的是各台机器汇总的，机器的是它自己的）；没升过为 null */
const lastUpgradeSchema = z
  .object({ status: z.enum(UPGRADE_STATUSES), target_version: z.string(), reason_code: z.string().nullable(), updated_at: iso })
  .nullable()

/** 现在能不能在线升级（服务器的看它下面任一台，机器的看它自己）；reason 是不能升的原因码 */
const upgradeOptionSchema = z.object({ available: z.boolean(), target_version: z.string().nullable(), reason: z.string().nullable() })

export const serverSchema = z.object({
  id: uuid,
  name: z.string(),
  status: z.enum(SERVER_STATUSES),
  status_reason: z.string().nullable(),
  row_version: z.number(),
  /** 地区的两位代码（迁移 00189），认不出为 null；显示用 ui 的 Region */
  region_code: z.string().nullable(),
  /** 城市，没有为空串 */
  city: z.string(),
  hostname: z.string().nullable(),
  /** 动态地址（家宽）机器的 DDNS 域名，后台录入；自家基础设施的 IP 按它现解析 */
  ddns_host: z.string().nullable(),
  public_ipv4: z.string().nullable(),
  public_ipv6: z.string().nullable(),
  private_ipv4: z.string().nullable(),
  architecture: z.string().nullable(),
  os_name: z.string().nullable(),
  agent_version: z.string().nullable(),
  last_heartbeat_at: iso.nullable(),
  heartbeat_online: z.boolean(),
  /** 在途会话走的通道 grpc / websocket / https；没有在途会话为空 */
  transport: z.string(),
  /** 在线节点自报已配置的通道种类；离线或旧节点为空 */
  configured_transports: list(z.string()),
  /** 服务器有有效的接入身份（node/service 的 HasActiveIdentity 口径）：签发令牌、在机器上装好节点端后为 true，吊销或退役后为 false */
  enrolled: z.boolean(),
  cpu_cores: z.number().nullable(),
  memory_mb: z.number().nullable(),
  disk_gb: z.number().nullable(),
  capacity_nodes: z.number(),
  notes: z.string().nullable(),
  node_count: z.number(),
  active_node_count: z.number(),
  serving_node_count: z.number(),
  never_seen_node_count: z.number(),
  created_at: iso,
  updated_at: iso,
  cpu_bp: z.number().nullable(),
  mem_used_mb: z.number().nullable(),
  mem_total_mb: z.number().nullable(),
  disk_used_gb: z.number().nullable(),
  disk_total_gb: z.number().nullable(),
  metrics_at: iso.nullable(),
  binary_sha256: z.string().nullable(),
  upgrade: upgradeOptionSchema,
  last_upgrade: lastUpgradeSchema,
})

// 三个列表 Go 侧都以空切片起步，不会是 null，按严格数组写
export const serversResponse = z.object({ servers: z.array(serverSchema), total: z.number() })

export type Server = z.output<typeof serverSchema>

export const serverUpgradeResponse = z.object({
  target_version: z.string(),
  results: z.array(z.object({ server_id: uuid, ok: z.boolean(), reason: z.string().nullable() })),
})

export type ServerUpgradeResponse = z.output<typeof serverUpgradeResponse>

/** 按服务器换代理身份（预览与真换同形）；grace_hours 是旧凭据在没选的服务器上的宽限小时数 */
export const proxyRotationResponse = z.object({
  dry_run: z.boolean(),
  grace_hours: z.number().int(),
  nodes: z.number().int(),
  subscriptions: z.number().int(),
  users: z.number().int(),
  on_roster: z.number().int(),
  rotated: z.number().int(),
})

export type ProxyRotationResponse = z.output<typeof proxyRotationResponse>

export const bootstrapTokenResponse = z.object({ token: z.string(), expires_at: iso, install_command: z.string() })

/** 服务器下的一台机器（同一份配置同时接入的多台里的一台）；主实例是存量与重新接入的那台 */
export const serverInstance = z.object({
  id: z.string(),
  main: z.boolean(),
  remote_ip: z.string(),
  /** remote_ip 是 CDN 边缘（经 WebSocket 接入时记下的），不是机器的地址 */
  remote_via_cdn: z.boolean(),
  hostname: z.string(),
  os: z.string(),
  arch: z.string(),
  version: z.string(),
  online: z.boolean(),
  last_heartbeat_at: iso.nullable(),
  /** 这台机器在途会话走的通道 grpc / websocket / https；没有在途会话为空 */
  transport: z.string(),
  configured_transports: list(z.string()),
  /** active、revoked、superseded；空 = 还没接入成功 */
  identity_status: z.string(),
  identity_expires_at: iso.nullable(),
  created_at: iso,
  /** 这台机器自己报的节点状态汇总；多机时与服务器合并的那份可能不同 */
  nodes: z.object({
    expected: z.number().int(),
    running: z.number().int(),
    degraded: z.number().int(),
    down: z.number().int(),
    config_current: z.number().int(),
    config_lagging: z.number().int(),
    config_failed: z.number().int(),
  }),
  /** 在途会话协商到的可选能力（Go node/service/capabilities.go）；reason 只在不支持时有：原因与影响。没有在途会话为空 */
  capabilities: list(z.object({ code: z.string(), label: z.string(), supported: z.boolean(), reason: z.string() })),
  /** 最近一拍心跳报的出站组成员健康（只在面板内存）：up=false 表示节点连续检查失败、正跳过它。离线或没用出站组为空 */
  outbound_groups: list(z.object({ node_id: z.string(), group: z.string(), member: z.string(), up: z.boolean() })),
  /** 这台机器现在能不能在线升级（后台机器列表的「升级」按钮看它） */
  upgrade: upgradeOptionSchema.extend({
    /** 断线或旧面板没有自检信息 */
    preflight: z.object({
      process: z.enum(['legacy', 'unknown', 'draining', 'clear']),
      backup: z.enum(['unknown', 'missing', 'invalid', 'mismatch', 'unverified', 'expired', 'verified']),
      checked_at: iso.nullable(),
    }).optional(),
  }),
  /** 这台机器最近一次在线升级任务（升级按机器下发）；没升过为 null */
  last_upgrade: lastUpgradeSchema,
})

export const serverInstancesResponse = z.object({ instances: list(serverInstance) })

export type ServerInstance = z.infer<typeof serverInstance>

export const serverDeleted = z.object({ ok: z.literal(true), id: uuid })

export const serverCutoverResponse = z.object({
  ok: z.literal(true),
  server_id: uuid,
  target_instance_id: uuid,
  updated: z.number().int(),
  revoked_instance_ids: z.array(uuid),
})

// 服务器按客户端网段看重传（GET v1/servers/:id/peer-loss，只读；网段是 IPv4 /16、IPv6 /32 的前缀，prefix 为空串是「其余」合计）
const peerLossRowSchema = z.object({
  prefix: z.string(),
  conns: z.number(),
  segs_out: z.number(),
  segs_retrans: z.number(),
  bytes_sent: z.number(),
  bytes_retrans: z.number(),
  retrans_permille: z.number(),
  share_of_retrans_permille: z.number(),
})

export const peerLossSchema = z.object({
  window_hours: z.number(),
  total_segs_out: z.number(),
  total_segs_retrans: z.number(),
  total_retrans_permille: z.number(),
  peers: list(peerLossRowSchema),
  rest_retrans_permille: z.number().nullable(),
})

export type PeerLoss = z.output<typeof peerLossSchema>
