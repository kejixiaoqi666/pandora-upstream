import { z } from 'zod'

// ---------------------------------------------------------------------------
// 防御中心（guard/handler/handler.go 的 DTO，键逐个对照）
// ---------------------------------------------------------------------------
export const GUARD_MODES = ['monitor', 'enforce'] as const
export type GuardMode = (typeof GUARD_MODES)[number]

export const RULE_KINDS = ['ip', 'ua', 'token'] as const
export type RuleKind = (typeof RULE_KINDS)[number]
export const RULE_ACTIONS = ['deny', 'allow'] as const
export type RuleAction = (typeof RULE_ACTIONS)[number]
export const RULE_SCOPES = ['subscription', 'site', 'all'] as const
export type RuleScope = (typeof RULE_SCOPES)[number]

export const settingsSchema = z.object({
  mode: z.enum(GUARD_MODES),
  sub_ip_per_minute: z.number().int(),
  block_datacenter: z.boolean(),
  block_scanner: z.boolean(),
  score_observe: z.number().int(),
  score_honeypot: z.number().int(),
  score_block: z.number().int(),
  site_ip_per_minute: z.number().int(),
  site_block_datacenter: z.boolean(),
  site_block_scanner: z.boolean(),
  site_challenge: z.boolean(),
  site_require_ipv4: z.boolean(),
  sub_enum_limit: z.number().int(),
  sub_watermark: z.boolean(),
  insider_group_sni: z.boolean(),
  alert_hits_per_hour: z.number().int(),
  alert_leak_ips: z.number().int(),
  sub_daily_pull_limit: z.number().int(),
  auto_ban: z.boolean(),
  block_report: z.boolean(),
  auto_ban_hits: z.number().int(),
  auto_ban_minutes: z.number().int(),
  couse_disconnect: z.boolean(),
  couse_disconnect_minutes: z.number().int(),
  updated_at: z.string(),
})
export type GuardSettings = z.output<typeof settingsSchema>

const ruleSchema = z.object({
  id: z.string(),
  kind: z.enum(RULE_KINDS),
  action: z.enum(RULE_ACTIONS),
  scope: z.enum(RULE_SCOPES),
  value: z.string(),
  note: z.string(),
  created_at: z.string(),
  /** 空是永久 */
  expires_at: z.string().nullable(),
  /** manual 后台手加，auto 自动临时封禁 */
  source: z.enum(['manual', 'auto']),
})
export type GuardRule = z.output<typeof ruleSchema>
export const rulesResponse = z.object({ rules: z.array(ruleSchema), total: z.number().int() })

const insiderSchema = z.object({
  id: z.string(),
  kind: z.enum(['email', 'ip']),
  value: z.string(),
  label: z.string(),
  note: z.string(),
  created_at: z.string(),
})
export type GuardInsider = z.output<typeof insiderSchema>
export const insidersResponse = z.object({ insiders: z.array(insiderSchema), total: z.number().int(), emails: z.number().int(), ips: z.number().int() })

export const addRulesResponse = z.object({ added: z.number().int(), existing: z.number().int(), invalid: z.array(z.string()) })

const eventSchema = z.object({
  id: z.string(),
  request_id: z.string().nullable(),
  at: z.string(),
  scope: z.enum(['subscription', 'site']),
  verdict: z.enum(['would_block', 'blocked', 'observe', 'would_honeypot', 'honeypot', 'challenged']),
  reason: z.string(),
  ip: z.string(),
  user_agent: z.string(),
  token_hash: z.string(),
  /** 按来源网络判的写 AS 名，其余为空串 */
  detail: z.string(),
  /** 令牌主人（含已吊销的凭据）；没带令牌或认不出为 null 与空串 */
  user_id: z.string().nullable(),
  email: z.string(),
})
export type GuardEvent = z.output<typeof eventSchema>
export const eventsResponse = z.object({ events: z.array(eventSchema), total: z.number().int() })

const counts = {
  pass: z.number().int(),
  would_block: z.number().int(),
  blocked: z.number().int(),
  observe: z.number().int(),
  would_honeypot: z.number().int(),
  honeypot: z.number().int(),
  challenged: z.number().int(),
}
const totalsSchema = z.object(counts)
const trendSchema = z.object({ hour: z.string(), ...counts })
const scopeStatsSchema = z.object({ totals: totalsSchema, trend: z.array(trendSchema), reasons: z.record(z.string(), z.number().int()) })
export type ScopeStats = z.output<typeof scopeStatsSchema>
export const overviewResponse = z.object({
  mode: z.enum(GUARD_MODES),
  hours: z.number().int(),
  scope: z.object({ subscription: scopeStatsSchema, site: scopeStatsSchema }),
})

/** 安全中心首页「被拦最多」两张排行（GET v1/guard/top，handler/top_hits.go）；次数是事件条数（同一来源一分钟内去重） */
const topIPSchema = z.object({ ip: z.string(), geo: z.string(), hits: z.number().int(), last: z.string() })
const topAccountSchema = z.object({ user_id: z.string(), email: z.string(), hits: z.number().int(), last: z.string(), tokens: z.number().int() })
export const topHitsResponse = z.object({
  hours: z.number().int(),
  ips: z.array(topIPSchema),
  accounts: z.array(topAccountSchema),
  unknown_token_hits: z.number().int(),
})

const bucketSchema = z.object({ key: z.string(), name: z.string(), ips: z.number().int(), fetches: z.number().int() })
export type GuardBucket = z.output<typeof bucketSchema>
export const analysisResponse = z.object({
  days: z.number().int(),
  ips: z.number().int(),
  fetches: z.number().int(),
  truncated: z.boolean(),
  kinds: z.array(bucketSchema),
  regions: z.array(bucketSchema),
  top_asns: z.array(bucketSchema),
  countries: z.array(bucketSchema),
})

const probeClassSchema = z.object({ name: z.string(), n: z.number().int() })
const probePathSchema = z.object({
  path: z.string(),
  hits: z.number().int(),
  sources: z.number().int(),
  classes: z.array(probeClassSchema),
  last_at: z.string(),
})
export type GuardProbePath = z.output<typeof probePathSchema>
export const probesResponse = z.object({
  days: z.number().int(),
  hits: z.number().int(),
  classes: z.array(probeClassSchema),
  paths: z.array(probePathSchema),
})
