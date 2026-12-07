import { z } from 'zod'

// ---------------------------------------------------------------------------
// 行为判定、案件、溯源、配置模拟（guard/handler/behavior.go、profile.go 的 DTO，键逐个对照）
// ---------------------------------------------------------------------------
export const attentionSchema = z.object({
  watch: z.number().int(),
  would_ban: z.number().int(),
  open_cases: z.number().int(),
  challenged_24h: z.number().int(),
  would_block_24h: z.number().int(),
})
export type Attention = z.output<typeof attentionSchema>

const ruleDefSchema = z.object({
  code: z.string(),
  name: z.string(),
  family: z.string(),
  weight: z.number().int(),
  strong: z.boolean(),
  desc: z.string(),
  threshold: z.string(),
  accounts: z.number().int(),
})
export type RuleDef = z.output<typeof ruleDefSchema>
export const ruleCatalogResponse = z.object({ rules: z.array(ruleDefSchema) })

const hitSchema = z.object({
  code: z.string(),
  name: z.string(),
  family: z.string(),
  score: z.number().int(),
  evidence: z.unknown(),
  since: z.string(),
})
export const verdictSchema = z.object({
  user_id: z.string(),
  email: z.string(),
  verdict: z.string(),
  score: z.number().int(),
  rules: z.number().int(),
  strong: z.boolean(),
  updated_at: z.string(),
  review: z.string(),
  reviewed_at: z.string().nullable(),
  reviewed_until: z.string().nullable(),
  open_case: z.string().nullable(),
  hits: z.array(hitSchema),
})
export type Verdict = z.output<typeof verdictSchema>
export const verdictsResponse = z.object({ verdicts: z.array(verdictSchema), total: z.number().int() })

/** 分销商卖出的订阅，每份单独判定（security/handler/behavior.go 的 subVerdictDTO） */
export const subVerdictSchema = z.object({
  subscription_id: z.string(),
  owner_user_id: z.string(),
  owner_email: z.string(),
  verdict: z.string(),
  score: z.number().int(),
  rules: z.number().int(),
  strong: z.boolean(),
  updated_at: z.string(),
  review: z.string(),
  reviewed_at: z.string().nullable(),
  reviewed_until: z.string().nullable(),
  hits: z.array(hitSchema),
})
export type SubVerdict = z.output<typeof subVerdictSchema>
export const subVerdictsResponse = z.object({ verdicts: z.array(subVerdictSchema), total: z.number().int() })

const pullDaySchema =z.object({ day: z.string(), pulls: z.number().int(), failures: z.number().int(), ips: z.number().int() })

export const caseSchema = z.object({
  id: z.string(),
  user_id: z.string(),
  email: z.string(),
  status: z.string(),
  title: z.string(),
  note: z.string(),
  opened_at: z.string(),
  updated_at: z.string(),
  closed_at: z.string().nullable(),
  revision: z.number().int(),
  snapshots: z.number().int(),
})
export type GuardCase = z.output<typeof caseSchema>
export const casesResponse = z.object({ cases: z.array(caseSchema), total: z.number().int() })

export const snapshotSchema = z.object({ id: z.string(), taken_at: z.string(), sha256: z.string(), intact: z.boolean(), evidence: z.unknown() })
export const caseDetailResponse = z.object({ case: caseSchema, snapshots: z.array(snapshotSchema) })
export const diffResponse = z.object({
  a: snapshotSchema,
  b: snapshotSchema,
  changes: z.array(z.object({ path: z.string(), from: z.unknown(), to: z.unknown() })),
})

export const simulateResponse = z.object({
  days: z.number().int(),
  rows: z.number().int(),
  truncated: z.boolean(),
  pass: z.number().int(),
  observe: z.number().int(),
  would_honeypot: z.number().int(),
  would_block: z.number().int(),
  ips: z.number().int(),
  accounts: z.number().int(),
  by_reason: z.array(z.object({ reason: z.string(), count: z.number().int() })),
  top: z.array(z.object({ ip: z.string(), count: z.number().int(), reason: z.string(), accounts: z.number().int() })),
})

export const searchResponse = z.object({ hits: z.array(z.object({ kind: z.string(), key: z.string(), label: z.string() })) })

const nodeSourceSchema = z.object({
  ip: z.string(),
  events: z.number().int(),
  last_seen: z.string().nullable(),
  blocked: z.boolean(),
  level: z.number().int(),
  band: z.string(),
  score: z.number().int(),
})
const gatewayHistoryRefSchema = z.object({ source_id: z.string(), request_id: z.string().nullable(), kind: z.string(), at: z.string(), user_id: z.string().nullable(), ip: z.string(), summary: z.string() })

const netSchema = z.object({ kind: z.string(), confidence: z.string(), asn: z.number(), as_name: z.string(), country: z.string(), domestic: z.boolean() })
const countSchema = z.object({ name: z.string(), n: z.number().int() })
const dayCountSchema = z.object({ day: z.string(), n: z.number().int() })
const profileEventSchema = z.object({
  id: z.string(),
  request_id: z.string().nullable(),
  at: z.string(),
  scope: z.string(),
  verdict: z.string(),
  reason: z.string(),
  ip: z.string(),
  user_agent: z.string(),
  token_hash: z.string(),
  detail: z.string(),
  user_id: z.string().nullable(),
  email: z.string(),
})

export const ipProfileResponse = z.object({
  ip: z.string(),
  net: netSchema,
  pulls: z.number().int(),
  failures: z.number().int(),
  first: z.string().nullable(),
  last: z.string().nullable(),
  accounts: z.array(z.object({ user_id: z.string(), email: z.string(), pulls: z.number().int(), last: z.string(), verdict: z.string() })),
  families: z.array(countSchema),
  daily: z.array(dayCountSchema),
  events: z.array(profileEventSchema),
  listed: z.string(),
  owner: z.string(),
  // 归属地（ip2region 优先，IPv6 与海外 IPv4 由外部库兜底）；没有数据时各项为空串
  geo: z.object({ country: z.string(), region: z.string(), city: z.string(), isp: z.string(), display: z.string() }),
  node: z
    .object({
      defense: nodeSourceSchema.nullable(),
      holders: z.array(z.object({ user_id: z.string(), email: z.string(), nodes: z.number().int(), days: z.number().int(), hits: z.number().int(), first: z.string(), last: z.string() })),
    })
    .nullable(),
  gateway_history: z.array(gatewayHistoryRefSchema),
})
export type IPProfile = z.output<typeof ipProfileResponse>

export const accountProfileResponse = z.object({
  user_id: z.string(),
  email: z.string(),
  verdict: verdictSchema.nullable(),
  cases: z.array(caseSchema),
  ips: z.array(z.object({ ip: z.string(), net: netSchema, pulls: z.number().int(), last: z.string() })),
  families: z.array(countSchema),
  daily: z.array(pullDaySchema),
  recent: z.array(z.object({ at: z.string(), request_id: z.string().nullable(), ip: z.string(), user_agent: z.string(), family: z.string(), result: z.string() })),
  node: z
    .object({
      days: z.array(z.object({ day: z.string(), devices: z.number().int(), nodes: z.number().int(), bytes: z.number() })),
      nodes: z.array(z.object({ node_id: z.string(), name: z.string(), devices: z.number().int(), days: z.number().int(), last: z.string(), bytes: z.number() })),
      flagged: z.array(nodeSourceSchema),
    })
    .nullable(),
  gateway_history: z.array(gatewayHistoryRefSchema),
  logins: z.array(
    z.object({
      asn: z.number().int(),
      country: z.string(),
      kind: z.string(),
      domestic: z.boolean(),
      registered: z.boolean(),
      hits: z.number().int(),
      first_at: z.string(),
      last_at: z.string(),
    }),
  ),
})
export type AccountProfile = z.output<typeof accountProfileResponse>

export const traceMarkResponse = z.object({
  hits: z.array(z.object({ mark: z.string(), user_id: z.string(), email: z.string(), credential_id: z.string(), revoked: z.boolean() })),
})
