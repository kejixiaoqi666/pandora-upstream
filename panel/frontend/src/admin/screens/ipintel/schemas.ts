import { z } from 'zod'
import { NETWORK_KINDS } from '../defense/schemas'

// ---------------------------------------------------------------------------
// 安全 › IP 情报（security/handler/ip_intel.go：ipIntelSummaryDTO、ipIntelSourcesDTO）
// ---------------------------------------------------------------------------

/** 原因归类：手工 / 扫描器与端口扫描 / 协议探测 / 认证攻击 / 机房网络 / 高频持续 / 其他；顺序固定，趋势每天都带齐 */
export const IP_CATS = ['scan', 'probe', 'auth', 'datacenter', 'persistent', 'manual', 'other'] as const
export type IPCat = (typeof IP_CATS)[number]

const bucket = z.object({ key: z.string(), n: z.number().int() })

const catCounts = z.object({
  scan: z.number().int(),
  probe: z.number().int(),
  auth: z.number().int(),
  datacenter: z.number().int(),
  persistent: z.number().int(),
  manual: z.number().int(),
  other: z.number().int(),
})

export const summaryResponse = z.object({
  generated_at: z.string(),
  days: z.number().int(),
  cards: z.object({
    active: z.number().int(),
    new_today: z.number().int(),
    new_yesterday: z.number().int(),
    repeat: z.number().int(),
    /** 各节点按面板规则实际丢弃的连接数（自节点开机起累计，不分窗口） */
    dropped: z.number().int(),
    /** monitor 档位下「本来会丢」的连接数（同样是累计） */
    would_drop: z.number().int(),
    longest_seconds: z.number().int(),
    pending: z.number().int(),
  }),
  trend: z.array(z.object({ day: z.string(), total: z.number().int(), by_cat: catCounts })),
  categories: z.array(bucket),
  durations: z.array(bucket),
  kinds: z.array(bucket),
  /** 国内机房策略展开的网段：不算具体来源，只在原因占比里单列 */
  policy: z.object({ mode: z.string(), prefixes: z.number().int() }),
  /** 规则多到读不完（取最近的），趋势与分布偏少 */
  truncated: z.boolean(),
})
export type IPSummary = z.output<typeof summaryResponse>

const classSchema = z.object({
  kind: z.enum(NETWORK_KINDS),
  confidence: z.enum(['high', 'medium', 'low', '']),
  domestic: z.boolean(),
  asn: z.number().int(),
  as_name: z.string(),
  country: z.string(),
  evidence: z.array(z.string()),
})

export const IP_STATUSES = ['live', 'pending', 'expired', 'revoked'] as const

export const sourceSchema = z.object({
  /** 前缀，IPv4 一般是 x.x.x.x/32，IPv6 是 /64 */
  prefix: z.string(),
  net: classSchema,
  /** 归属单位；没查到为空串 */
  owner: z.string(),
  /** qqwry 纯真 / fallback 补漏库 / 空 */
  owner_from: z.enum(['qqwry', 'fallback', '']),
  status: z.enum(IP_STATUSES),
  live_until: z.string().nullable(),
  category: z.enum(IP_CATS),
  origin: z.enum(['manual', 'auto', '']),
  bans: z.number().int(),
  max_strikes: z.number().int(),
  /** 设定时长合计（秒） */
  set_seconds: z.number().int(),
  /** 实际封过的累计时长（秒），撤销或到期后按实际算 */
  eff_seconds: z.number().int(),
  first_ban: z.string(),
  last_ban: z.string(),
  actions: z.array(z.object({ scenario: z.string(), events: z.number().int() })),
  events: z.number().int(),
  last_seen: z.string().nullable(),
  servers: z.number().int(),
  /** 近 30 天每天的事件数，最老的在前（北京时间分天） */
  daily: z.array(z.number().int()),
})
export type IPSource = z.output<typeof sourceSchema>

/** 排行里的一个来源（security/handler/ip_intel.go：ipIntelTopEntryDTO） */
export const topEntrySchema = z.object({
  prefix: z.string(),
  net: classSchema,
  owner: z.string(),
  owner_from: z.enum(['qqwry', 'fallback', '']),
  /** 窗口内被封次数（封禁前缀覆盖到它的都算） */
  bans: z.number().int(),
  /** 窗口内命中防御的事件数 */
  events: z.number().int(),
  /** 其中被节点降级或拖延（L2 以上）的事件数 */
  throttled: z.number().int(),
  servers: z.number().int(),
  last_seen: z.string().nullable(),
  /** 此刻正被封 */
  live: z.boolean(),
})
export type IPTopEntry = z.output<typeof topEntrySchema>

export const topResponse = z.object({
  generated_at: z.string(),
  days: z.number().int(),
  by_bans: z.array(topEntrySchema),
  by_events: z.array(topEntrySchema),
})
export type IPTop = z.output<typeof topResponse>

export const sourcesResponse = z.object({
  total: z.number().int(),
  counts: z.object({ all: z.number().int(), live: z.number().int(), repeat: z.number().int(), pending: z.number().int(), ended: z.number().int() }),
  truncated: z.boolean(),
  sources: z.array(sourceSchema),
})
