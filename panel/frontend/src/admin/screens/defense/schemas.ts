import { z } from 'zod'

// ---------------------------------------------------------------------------
// 节点防御（node/handler/defense.go：defenseOverviewResponse、defenseSettingsDTO）
// ---------------------------------------------------------------------------
export const DEFENSE_MODES = ['off', 'monitor', 'enforce'] as const
export type DefenseMode = (typeof DEFENSE_MODES)[number]

/** 按来源角色分三栏：基础设施（节点配置的网段，背后是别人的客户端）、认证过（多半是真用户）、陌生（排行只看它们）；events / sources 是三栏之和 */
const totalsSchema = z.object({
  events: z.number().int(),
  sources: z.number().int(),
  authenticated_events: z.number().int(),
  authenticated_sources: z.number().int(),
  infrastructure_events: z.number().int(),
  infrastructure_sources: z.number().int(),
  stranger_events: z.number().int(),
  stranger_sources: z.number().int(),
  observe_only_events: z.number().int(),
  /** level1–3 只数陌生来源 */
  level1_sources: z.number().int(),
  level2_sources: z.number().int(),
  level3_sources: z.number().int(),
})

const scenarioSchema = z.object({ code: z.number().int(), name: z.string(), events: z.number().int(), sources: z.number().int() })

const hourSchema = z.object({ hour: z.string(), events: z.number().int(), sources: z.number().int() })

export const NETWORK_KINDS = ['datacenter', 'scanner', 'tor', 'education', 'mobile', 'isp', 'private', 'unknown'] as const
export type NetworkKind = (typeof NETWORK_KINDS)[number]

const classSchema = z.object({
  kind: z.enum(NETWORK_KINDS),
  /** unknown 时为空串 */
  confidence: z.enum(['high', 'medium', 'low', '']),
  /** 中国大陆（港澳台不算） */
  domestic: z.boolean(),
  /** 0 = ASN 表里没有这个地址 */
  asn: z.number().int(),
  as_name: z.string(),
  country: z.string(),
  /** 稳定短码，如 asn_vendor:ALIBABA、geo:datacenter */
  evidence: z.array(z.string()),
})
export type SourceClass = z.output<typeof classSchema>

export const RISK_BANDS = ['low', 'watch', 'elevated', 'high', 'severe'] as const
export type RiskBand = (typeof RISK_BANDS)[number]

const evidenceSchema = z.object({
  /** 稳定短码，如 multi_port、node_authenticated */
  code: z.string(),
  /** 负数 = 降低风险 */
  points: z.number().int(),
  detail: z.string(),
})
export type RiskEvidence = z.output<typeof evidenceSchema>

/** 来源画像：评分只是建议，不直接处置；每一分都有一条证据 */
const riskSchema = z.object({ score: z.number().int(), band: z.enum(RISK_BANDS), evidence: z.array(evidenceSchema) })
export type SourceRisk = z.output<typeof riskSchema>

const sourceSchema = z.object({
  /** IPv4 原样，IPv6 带 /64 */
  source: z.string(),
  events: z.number().int(),
  max_level: z.number().int(),
  scenarios: z.array(z.string()),
  servers: z.number().int(),
  first_seen: z.string(),
  last_seen: z.string(),
  observe_only: z.boolean(),
  class: classSchema,
  /** 读不到画像时为 null */
  risk: riskSchema.nullable(),
  /** 此刻把它封着的规则（4 临时 / 5 长期）；没有为 null */
  rule: z.object({ level: z.number().int(), expires_at: z.string() }).nullable(),
})

/** 「按入站」一行：inbound 是节点 id，节点已删时 node_name 为空；strangers 是其中的陌生来源数 */
const inboundSchema = z.object({
  inbound: z.string(),
  node_name: z.string(),
  events: z.number().int(),
  sources: z.number().int(),
  strangers: z.number().int(),
  servers: z.number().int(),
  top_scenario: z.string(),
})

export const ATTENTION_SEVERITIES = ['ok', 'info', 'warn', 'bad'] as const
export type AttentionSeverity = (typeof ATTENTION_SEVERITIES)[number]

/** 结论层（service/defense_attention.go）：items 已按严重程度排好；verdicts 与 servers 同序，每台一句话 */
const attentionSchema = z.object({
  items: z.array(
    z.object({
      key: z.string(),
      severity: z.enum(ATTENTION_SEVERITIES),
      text: z.string(),
      /** 点过去看哪一页 */
      target: z.enum(['overview', 'rules', 'settings']),
    }),
  ),
  verdicts: z.array(z.object({ server_id: z.string(), code: z.string(), severity: z.enum(ATTENTION_SEVERITIES), summary: z.string() })),
  pending_l5: z.number().int(),
  auto_rules_24h: z.number().int(),
  active_rules: z.number().int(),
  high_risk_open: z.number().int(),
})
export type DefenseAttention = z.output<typeof attentionSchema>

const intelSchema = z.object({
  loaded: z.boolean(),
  fetched_at: z.string().nullable(),
  rows4: z.number().int(),
  rows6: z.number().int(),
  asns: z.number().int(),
  last_success_at: z.string().nullable(),
  last_error: z.string(),
  last_error_at: z.string().nullable(),
  failures: z.number().int(),
  /** 生效的数据集读不出来，已退回上一版 */
  fell_back: z.boolean(),
  /** 超过 48 小时没有成功更新 */
  stale: z.boolean(),
})
export type DefenseIntel = z.output<typeof intelSchema>

// 前缀名单（Tor 出口、云厂商地址段）各自的状态；name 是库里的来源名
const listSchema = z.object({
  name: z.string(),
  loaded: z.boolean(),
  fetched_at: z.string().nullable(),
  rows4: z.number().int(),
  rows6: z.number().int(),
  last_success_at: z.string().nullable(),
  last_error: z.string(),
  last_error_at: z.string().nullable(),
  failures: z.number().int(),
  fell_back: z.boolean(),
  /** 超过 72 小时没有成功更新 */
  stale: z.boolean(),
})
export type DefenseList = z.output<typeof listSchema>

const serverSchema = z.object({
  server_id: z.string(),
  name: z.string(),
  reported_at: z.string(),
  mode: z.string(),
  tripped: z.boolean(),
  tracked_sources: z.number().int(),
  throttled_handshakes: z.number().int(),
  refused_fallbacks: z.number().int(),
  tarpitted: z.number().int(),
  udp_observed: z.number().int(),
  would_degrade: z.number().int(),
  would_tarpit: z.number().int(),
  degraded_events: z.number().int(),
  panics: z.number().int(),
  dropped_buckets: z.number().int(),
  /** 节点实际生效的各级状态，形如 "L2=enforce,L3=monitor,L4=monitor,L5=monitor"；旧节点为空串 */
  effective_levels: z.string(),
  /** 节点已应用的开关修订号；0 = 还没应用过 */
  applied_revision: z.number().int(),
  /** 节点已应用的规则包序号；0 = 还没收到过规则包 */
  rules_seq: z.number().int(),
  /** 节点上此刻有效的规则数（所有面板合计） */
  rules_active: z.number().int(),
  /** 节点拒收规则包的累计次数（验签失败、断路器、格式不对） */
  rules_rejected: z.number().int(),
  breaker_trips: z.number().int(),
  /** 因规则丢弃的连接数 */
  rule_drops: z.number().int(),
  /** 仅观察时「本来会丢」的连接数 */
  would_rule_drop: z.number().int(),
  /** 内核层（root 助手 + nft）状态码：off / idle / ok / truncated / helper_error / no_helper / no_snapshot / unknown；旧节点为空串 */
  kernel_fw: z.string(),
  /** 内核层累计标记的端口扫描来源数 */
  kernel_fw_scan_flags: z.number().int(),
  /** 这台服务器参与合并的权限组覆盖条数；>0 时 desired_* 是覆盖后的有效档位 */
  pools: z.number().int(),
  desired_mode: z.string(),
  /** 形如 L2=enforce,L3=monitor,L4=monitor,L5=monitor */
  desired_levels: z.string(),
})
export type DefenseServer = z.output<typeof serverSchema>

export const overviewResponse = z.object({
  window_hours: z.number().int(),
  /** 窗口能选的上限：小时统计的保留天数 × 24（后台「数据保留」） */
  max_window_hours: z.number().int(),
  generated_at: z.string(),
  attention: attentionSchema,
  totals: totalsSchema,
  scenarios: z.array(scenarioSchema),
  hours: z.array(hourSchema),
  /** 只含陌生来源，按风险分降序 */
  top_sources: z.array(sourceSchema),
  inbounds: z.array(inboundSchema),
  servers: z.array(serverSchema),
  /** ASN 数据集状态；读不到时为 null */
  ip_intel: intelSchema.nullable(),
  /** 前缀名单状态；没有数据时为 [] */
  ip_lists: z.array(listSchema),
  /** 外部 IP 情报下载关着：ASN 表与 Tor / 云名单不再更新（灰名单不受影响） */
  ip_intel_fetch_paused: z.boolean(),
})
export type DefenseOverview = z.output<typeof overviewResponse>
export type DefenseScenario = z.output<typeof scenarioSchema>
export type DefenseHour = z.output<typeof hourSchema>
export type DefenseSource = z.output<typeof sourceSchema>
export type DefenseInbound = z.output<typeof inboundSchema>

export const settingsResponse = z.object({
  mode: z.enum(DEFENSE_MODES),
  level2: z.enum(DEFENSE_MODES),
  level3: z.enum(DEFENSE_MODES),
  level4: z.enum(DEFENSE_MODES),
  level5: z.enum(DEFENSE_MODES),
  revision: z.number().int(),
  /** 最近一次修改的原因；00080 之前的存量行是空串 */
  note: z.string(),
  updated_at: z.string(),
})
export type DefenseSettings = z.output<typeof settingsResponse>

// ---------------------------------------------------------------------------
// 误判回放与豁免（node/handler/defense_exempt.go：replayResponse、exemptionsResponse）
// ---------------------------------------------------------------------------
export const EXEMPTION_KINDS = ['', 'manual', 'infra'] as const
export type ExemptionKind = (typeof EXEMPTION_KINDS)[number]

const replaySourceSchema = z.object({
  /** IPv4 原样，IPv6 带 /64 */
  source: z.string(),
  class: classSchema,
  first_seen: z.string(),
  last_seen: z.string(),
  hits: z.number().int(),
  /** 空串 = 没有任何豁免 */
  exemption: z.enum(EXEMPTION_KINDS),
  exempt_note: z.string(),
  /** 非 null = 标成了「自己的机器」（只是标记，不是豁免：封国内机房照样会封它） */
  own_id: z.string().nullable(),
  own_note: z.string(),
  /** 「封国内机房」会不会封它（只封把握高的国内云厂商；把握中、低的不在封禁范围里） */
  blockable: z.boolean(),
})
export type ReplaySource = z.output<typeof replaySourceSchema>

export const replayResponse = z.object({
  /** null = 还没开始记录 */
  observed_since: z.string().nullable(),
  observed_days: z.number().int(),
  min_days: z.number().int(),
  domestic_total: z.number().int(),
  /** 还没被自家服务器或人工豁免覆盖的国内机房来源数；high_uncovered 是其中会被封的 */
  uncovered: z.number().int(),
  high_uncovered: z.number().int(),
  overseas_datacenter: z.number().int(),
  /** 标成「自己的机器」的来源数（看过了，但不是豁免） */
  own_marked: z.number().int(),
  gate_ok: z.boolean(),
  gate_reasons: z.array(z.string()),
  /** 手动切到强制执行的风险等级：1 可以启用、3 警告、4 危险 */
  risk_level: z.number().int(),
  sources: z.array(replaySourceSchema),
})
export type ReplayReport = z.output<typeof replayResponse>

export const exemptionSchema = z.object({
  id: z.string(),
  prefix: z.string(),
  note: z.string(),
  created_at: z.string(),
  expires_at: z.string().nullable(),
  /** false = 已到期，不再生效 */
  active: z.boolean(),
})
export type Exemption = z.output<typeof exemptionSchema>

/** 按域名的豁免（security/handler/defense_exempt.go：exemptionHostDTO）：后台每 5 分钟解析一次 */
export const exemptionHostSchema = z.object({
  id: z.string(),
  hostname: z.string(),
  note: z.string(),
  created_at: z.string(),
  expires_at: z.string().nullable(),
  active: z.boolean(),
  /** 最近一次成功解析的地址；解析失败时保持上一次 */
  addrs: z.array(z.string()),
  resolved_at: z.string().nullable(),
  /** 最近一次解析失败的原因，成功后为空 */
  resolve_error: z.string(),
})
export type ExemptionHost = z.output<typeof exemptionHostSchema>

/** POST 新增豁免的响应：写网段/地址回 exemption，写域名回 exemptionHost */
export const exemptionCreatedSchema = z.union([exemptionHostSchema, exemptionSchema])

export const ownSourceSchema = z.object({
  id: z.string(),
  prefix: z.string(),
  note: z.string(),
  created_at: z.string(),
})
export type OwnSource = z.output<typeof ownSourceSchema>

export const exemptionsResponse = z.object({
  manual: z.array(exemptionSchema),
  /** 自家服务器公网地址（IPv6 写 /64），只读 */
  infra: z.array(z.string()),
  /** 「自己的机器」标记（不是豁免） */
  own: z.array(ownSourceSchema),
  /** 按域名的豁免（旧版后端没有这个字段） */
  hosts: z.array(exemptionHostSchema).default([]),
})
export type ExemptionList = z.output<typeof exemptionsResponse>

// ---------------------------------------------------------------------------
// 拦截规则与策略（node/handler/defense_rules.go：defenseRulesResponse）
// ---------------------------------------------------------------------------
export const RULE_STATUSES = ['pending', 'active', 'revoked', 'expired'] as const
export type RuleStatus = (typeof RULE_STATUSES)[number]

export const ruleSchema = z.object({
  id: z.number().int(),
  /** IPv4 单地址写 /32，IPv6 来源写 /64 */
  prefix: z.string(),
  /** 4 = 临时丢弃，5 = 长期封禁 */
  level: z.union([z.literal(4), z.literal(5)]),
  /** 原因编号：1 手工、2 画像评分、3 国内机房策略、4 重犯升级 */
  reason: z.number().int(),
  origin: z.enum(['manual', 'auto']),
  status: z.enum(RULE_STATUSES),
  note: z.string(),
  /** 自动规则带画像里分数最高的几项；手工规则为空 */
  evidence: z.array(evidenceSchema),
  /** 这个来源 30 天内被封的次数（含这次） */
  strikes: z.number().int(),
  ttl_seconds: z.number().int(),
  created_at: z.string(),
  expires_at: z.string(),
  activated_at: z.string().nullable(),
  confirmed_at: z.string().nullable(),
  revoked_at: z.string().nullable(),
})
export type DefenseRule = z.output<typeof ruleSchema>

const bundleSchema = z.object({
  seq: z.number().int(),
  key_id: z.string(),
  issued_at: z.string(),
  rules: z.number().int(),
  manual: z.number().int(),
  auto: z.number().int(),
  policy: z.number().int(),
  /** 编译时因为与豁免重叠等原因没下发的条数 */
  skipped: z.number().int(),
  policy_mode: z.enum(DEFENSE_MODES),
  notes: z.array(z.string()),
})
export type RulesBundle = z.output<typeof bundleSchema>

export const policySchema = z.object({
  key: z.string(),
  mode: z.enum(DEFENSE_MODES),
  revision: z.number().int(),
  note: z.string(),
  updated_at: z.string(),
  /** ASN 数据集是否已加载（没加载时策略展开不出前缀） */
  intel_loaded: z.boolean(),
  /** 门禁是否全过：观察满 30 天且认证成功过的国内机房来源都已处理（不过也能手动开，按风险等级确认） */
  gate_ok: z.boolean(),
  gate_reasons: z.array(z.string()),
  /** 手动切到强制执行的风险等级 1–4；PUT 的响应里是 0（不现算） */
  risk_level: z.number().int(),
})
export type DefensePolicy = z.output<typeof policySchema>

const rulesNodeSchema = z.object({
  server_id: z.string(),
  name: z.string(),
  reported_at: z.string(),
  rules_seq: z.number().int(),
  rules_active: z.number().int(),
  rules_rejected: z.number().int(),
  breaker_trips: z.number().int(),
  rule_drops: z.number().int(),
  would_rule_drop: z.number().int(),
  /** 灰名单命中后真的抬了来源分数的次数 / 灰名单策略在仅观察时「本来会降级」的次数 */
  grey_applied: z.number().int(),
  would_grey: z.number().int(),
})
export type RulesNode = z.output<typeof rulesNodeSchema>

const greyListSchema = z.object({
  name: z.string(),
  loaded: z.boolean(),
  rows4: z.number().int(),
  rows6: z.number().int(),
  fetched_at: z.string().nullable(),
  last_success_at: z.string().nullable(),
  last_error: z.string(),
  last_error_at: z.string().nullable(),
  failures: z.number().int(),
  fell_back: z.boolean(),
  stale: z.boolean(),
})
export type GreyList = z.output<typeof greyListSchema>

/** 外部情报灰名单：策略、公开名单与 CrowdSec 的状态（后端不返回任何密钥） */
const greylistSchema = z.object({
  mode: z.enum(DEFENSE_MODES),
  revision: z.number().int(),
  note: z.string(),
  updated_at: z.string(),
  /** 当前规则包里的灰名单条数 */
  rules: z.number().int(),
  lists: z.array(greyListSchema),
  crowdsec: z.object({
    configured: z.boolean(),
    entries: z.number().int(),
    dropped: z.number().int(),
    synced_at: z.string().nullable(),
    last_error: z.string(),
  }),
})
export type Greylist = z.output<typeof greylistSchema>

export const rulesResponse = z.object({
  /** false = 主密钥封存器没装配，规则能管理但不能签发 */
  signer_ready: z.boolean(),
  /** null = 还没签发过规则包 */
  bundle: bundleSchema.nullable(),
  policy: policySchema,
  greylist: greylistSchema,
  pending: z.number().int(),
  rules: z.array(ruleSchema),
  nodes: z.array(rulesNodeSchema),
})
export type RulesOverview = z.output<typeof rulesResponse>

// ---------------------------------------------------------------------------
// 权限组开关覆盖（node/handler/defense_rules.go：defenseGroupsResponse、defenseGroupDTO）
// ---------------------------------------------------------------------------
export const groupSchema = z.object({
  pool_id: z.string(),
  pool_name: z.string(),
  mode: z.enum(DEFENSE_MODES),
  level2: z.enum(DEFENSE_MODES),
  level3: z.enum(DEFENSE_MODES),
  level4: z.enum(DEFENSE_MODES),
  level5: z.enum(DEFENSE_MODES),
  revision: z.number().int(),
  note: z.string(),
  updated_at: z.string(),
  /** 池已停用：覆盖仍留在库里，但池里的节点不再服务 */
  disabled: z.boolean(),
})
export type DefenseGroup = z.output<typeof groupSchema>

export const groupsResponse = z.object({ groups: z.array(groupSchema) })
