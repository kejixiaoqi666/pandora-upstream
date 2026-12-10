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

const stringListSchema = z.preprocess((v) => (v == null ? [] : v), z.array(z.string()))

/** Guard v2 可解释证据链（security/service/guard_v2_types.go V2EvidenceChain） */
export const v2EvidenceSchema = z.object({
  total_fetches: z.number().int().default(0),
  ok_fetches: z.number().int().default(0),
  revoked_fetches: z.number().int().default(0),
  excluded_own_fetches: z.number().int().default(0),
  excluded_shared_fetches: z.number().int().default(0),
  clean_direct_fetches: z.number().int().default(0),
  clean_nets_24h: z.number().int().default(0),
  clean_asns_24h: z.number().int().default(0),
  clean_nets_7d: z.number().int().default(0),
  clean_cross_country_10m: z.number().int().default(0),
  clean_client_families: stringListSchema,
  clean_res_mob_nets: z.number().int().default(0),
  domestic_provinces: stringListSchema,
  usage_30d_gb: z.number().default(0),
  usage_7d_gb: z.number().default(0),
  active_usage_days: z.number().int().default(0),
  dst_check_ratio: z.number().default(0),
  insider_exact_hits: z.number().int().default(0),
  insider_net_hits: z.number().int().default(0),
  blacklist_hits: z.number().int().default(0),
  script_ua_hits: z.number().int().default(0),
  cloud_cluster_peers: stringListSchema,
  scanner_suppressed_shared: z.boolean().default(false),
  real_usage_damped: z.boolean().default(false),
  summary: z.string().default(''),
})
export type V2Evidence = z.output<typeof v2EvidenceSchema>

const optionalV2Evidence = z.preprocess((v) => (v === null ? undefined : v), v2EvidenceSchema.optional())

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
  disposition: z.string().default(''),
  primary_track: z.string().default(''),
  leak_score: z.number().int().default(0),
  abuse_score: z.number().int().default(0),
  resell_score: z.number().int().default(0),
  manual_review_required: z.boolean().default(false),
  archive_only_note: z.string().default(''),
  v2_evidence: optionalV2Evidence,
  updated_at: z.string(),
  review: z.string(),
  reviewed_at: z.string().nullable(),
  reviewed_until: z.string().nullable(),
  open_case: z.string().nullable(),
  hits: z.preprocess((v) => (v == null ? [] : v), z.array(hitSchema)),
})
export type Verdict = z.output<typeof verdictSchema>
export const verdictsResponse = z.object({ verdicts: z.array(verdictSchema), total: z.number().int() })

/** 唯一诱饵绑定（GET v1/guard/canaries，guard_canary_bindings） */
export const canaryBindingSchema = z.object({
  binding_id: z.string(),
  watch_group_id: z.number().int().nullable().optional().default(null),
  subscription_id: z.string().default(''),
  user_id: z.string().default(''),
  account_id: z.string().default(''),
  email: z.string().default(''),
  approved_by: z.string().default(''),
  approved_at: z.string().default(''),
  epoch: z.number().int().default(1),
  bait_ip: z.string(),
  bait_port: z.number().int(),
  bait_host: z.string(),
  bait_sni: z.string(),
  status: z.string(),
  assigned_at: z.string(),
  first_delivered_at: z.string().nullable().optional().default(null),
  last_delivered_at: z.string().nullable().optional().default(null),
  delivered_pulls: z.number().int().default(0),
  self_check_hits: z.number().int().default(0),
  hostile_hits: z.number().int().default(0),
  last_hostile_at: z.string().nullable().optional().default(null),
  decided_at: z.string().nullable().optional().default(null),
  decision_reason: z.string().default(''),
  retired: z.boolean().default(false),
  rollback_by: z.string().default(''),
  rollback_reason: z.string().default(''),
  rolled_back_at: z.string().nullable().optional().default(null),
})
export type CanaryBinding = z.output<typeof canaryBindingSchema>

export const canariesResponse = z.preprocess((raw) => {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    const r = raw as Record<string, unknown>
    const list = r.canaries ?? r.bindings ?? r.items ?? []
    const total = typeof r.total === 'number' ? r.total : Array.isArray(list) ? list.length : 0
    return { canaries: list, total }
  }
  return raw
}, z.object({ canaries: z.array(canaryBindingSchema), total: z.number().int() }))

/** 人工审核清单条目（GET v1/guard/review-queue） */
export const reviewQueueItemSchema = z.preprocess(
  (raw) => {
    if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
      const r = raw as Record<string, unknown>
      const canary = r.canary ?? r.canary_binding ?? (Array.isArray(r.canaries) ? r.canaries[0] : undefined)
      return { ...r, canary: canary ?? undefined }
    }
    return raw
  },
  z.object({
    user_id: z.string(),
    email: z.string().default(''),
    verdict: z.string().default(''),
    score: z.number().int().default(0),
    rules: z.number().int().default(0),
    strong: z.boolean().default(false),
    disposition: z.string().default(''),
    primary_track: z.string().default(''),
    leak_score: z.number().int().default(0),
    abuse_score: z.number().int().default(0),
    resell_score: z.number().int().default(0),
    manual_review_required: z.boolean().default(true),
    archive_only_note: z.string().default(''),
    updated_at: z.string().default(''),
    v2_evidence: optionalV2Evidence,
    canary: z.preprocess((v) => (v === null ? undefined : v), canaryBindingSchema.optional()),
  }),
)
export type ReviewQueueItem = z.output<typeof reviewQueueItemSchema>

export const reviewQueueResponse = z.preprocess((raw) => {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    const r = raw as Record<string, unknown>
    const list = r.items ?? r.queue ?? r.verdicts ?? r.rows ?? []
    const total = typeof r.total === 'number' ? r.total : Array.isArray(list) ? list.length : 0
    return { items: list, total }
  }
  return raw
}, z.object({ items: z.array(reviewQueueItemSchema), total: z.number().int() }))

/** 家庭合用超额短时断连租约（GET v1/guard/co-use/disconnects） */
export const coUseDisconnectSchema = z.object({
  id: z.string(),
  subscription_id: z.string(),
  user_id: z.string(),
  email: z.string().default(''),
  peak_devices: z.number().int(),
  device_limit: z.number().int(),
  disconnected_at: z.string(),
  blocked_until: z.string(),
  restored_at: z.string().nullable().optional().default(null),
  restore_reason: z.string().default(''),
  throttle_applied: z.boolean().default(false),
  prev_throttle_kbps: z.number().int().nullable().optional().default(null),
})
export type CoUseDisconnect = z.output<typeof coUseDisconnectSchema>

export const coUseDisconnectsResponse = z.preprocess((raw) => {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    const r = raw as Record<string, unknown>
    const list = r.disconnects ?? r.items ?? r.rows ?? []
    const total = typeof r.total === 'number' ? r.total : Array.isArray(list) ? list.length : 0
    return { disconnects: list, total }
  }
  return raw
}, z.object({ disconnects: z.array(coUseDisconnectSchema), total: z.number().int() }))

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
