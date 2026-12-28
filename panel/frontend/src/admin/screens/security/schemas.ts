import { z } from 'zod'

// ---------------------------------------------------------------------------
// 审计日志（audit/handler auditEventResponse，与 auditEventSchema 对齐）
// ---------------------------------------------------------------------------
/** 与数据库 CHECK、Go 筛选参数一致，只有这四种；客服、节点代理、插件在库里不存在 */
export const ACTOR_KINDS = ['user', 'admin', 'system', 'anonymous'] as const
export type ActorKind = (typeof ACTOR_KINDS)[number]
export const OUTCOMES = ['success', 'failure', 'denied', 'partial'] as const
export type Outcome = (typeof OUTCOMES)[number]

const auditEventSchema = z.object({
  id: z.string(),
  request_id: z.string().nullable(),
  occurred_at: z.string(),
  actor_kind: z.enum(ACTOR_KINDS),
  actor_email: z.string().nullable(),
  action: z.string(),
  resource_type: z.string().nullable(),
  resource_id: z.string().nullable(),
  api_domain: z.string().nullable(),
  outcome: z.enum(OUTCOMES),
  /** 取自 after_digest.reason */
  reason: z.string().nullable(),
  /** 对象可读名；对象已删或类型不在映射里为 null */
  resource_label: z.string().nullable(),
  /** 00080 之前的记录与系统记录为 null */
  // 第二个值现在的后端不再写，只有升级前留下的旧审计行带着（库里的 CHECK 仍允许），页面要认得
  auth_context: z.enum(['session', 'reauth', 'api_token']).nullable(),
  /** 解不开（早于加密上线）为 null */
  source_ip: z.string().nullable(),
  /** 事件详情（库里 data 原样，对象；写入方约定不放秘密），展开一行时显示 */
  data: z.record(z.string(), z.unknown()),
})
export type AuditEvent = z.output<typeof auditEventSchema>
export const auditResponse = z.object({ events: z.array(auditEventSchema), total: z.number().int() })

// ---------------------------------------------------------------------------
// 访问日志（安全事件：audit_events 与 subscription_fetch_log 两路归并）
// ---------------------------------------------------------------------------
const ACCESS_CATEGORIES = ['login', 'register', 'reset_password', 'order', 'payment', 'ticket', 'admin', 'other', 'subscribe', 'blocked'] as const
export type AccessCategory = (typeof ACCESS_CATEGORIES)[number]

const accessItemSchema = z.object({
  category: z.enum(ACCESS_CATEGORIES),
  action: z.string().optional(),
  request_id: z.string().nullable(),
  user_id: z.string().optional(),
  user_email: z.string().optional(),
  /** 仅匿名的登录失败（user.login_failed）才有，是被试登的账号（审计对象） */
  target_user_id: z.string().optional(),
  target_user_email: z.string().optional(),
  ip: z.string().optional(),
  geo: z.string().optional(),
  network_kind: z.string().optional(),
  user_agent: z.string().optional(),
  /** 审计四种结果之一，或订阅拉取的原始 result（ok 即成功），或被拦截行的处置（blocked / honeypot / challenged） */
  outcome: z.string().optional(),
  /** 只有被拦截的行有：防御中心的命中原因代号 */
  reason: z.string().optional(),
  occurred_at: z.string(),
  /** 我们自己的运维请求（带对了运维令牌），统计不算它，行上标「运维」 */
  ops: z.boolean().optional(),
})
export type AccessItem = z.output<typeof accessItemSchema>
/** 没有 total：两路归并后切页，只能按「这页满没满」判断还有没有更早的 */
export const accessResponse = z.object({ items: z.array(accessItemSchema) })

// ---------------------------------------------------------------------------
// 共享 IP 聚类（identity/service IPCluster，由 IPClusters 组装）
// ---------------------------------------------------------------------------
const RISKS = ['high', 'mid', 'low'] as const
export type Risk = (typeof RISKS)[number]

const clusterUserSchema = z.object({
  id: z.string(),
  email: z.string(),
  status: z.string(),
  active_plan: z.string().nullable(),
})

const clusterReviewSchema = z.object({
  decision: z.enum(['normal', 'disabled']),
  decided_at: z.string(),
  /** disabled 没有有效期 */
  expires_at: z.string().nullable(),
})
export type ClusterReview = z.output<typeof clusterReviewSchema>

const clusterSchema = z.object({
  /** 解不开时为 "" */
  ip: z.string(),
  geo: z.string(),
  network_kind: z.string(),
  risk: z.enum(RISKS),
  /** 在这个来源 IP 上注册的账号数；shared_egress 为真是共用出口（CDN、公司、移动网络），不判人 */
  registered: z.number().int(),
  shared_egress: z.boolean(),
  /** source_ip_hash 的 hex，处置接口用它定位 */
  key: z.string(),
  accounts: z.number().int(),
  events: z.number().int(),
  first: z.string(),
  last: z.string(),
  emails: z.array(z.string()),
  users: z.array(clusterUserSchema),
  review: clusterReviewSchema.nullable(),
})
export type Cluster = z.output<typeof clusterSchema>
export const clustersResponse = z.object({ clusters: z.array(clusterSchema) })

export const clusterReviewed = z.object({ key: z.string(), decision: z.literal('normal'), expires_at: z.string() })

const SKIP_REASONS = ['self', 'administrator', 'not_member', 'already_disabled'] as const
export type SkipReason = (typeof SKIP_REASONS)[number]
export const clusterDisabled = z.object({
  disabled: z.number().int(),
  skipped: z.array(z.object({ user_id: z.string(), reason: z.enum(SKIP_REASONS) })),
})
export type ClusterDisabled = z.output<typeof clusterDisabled>

// ---------------------------------------------------------------------------
// 降级开关（settings/service Switch、handler switchItem；enabled = 功能可用）
// account_scoped 的发布开关带账号名单：全站暂停时只对名单里 active 的账号开（POST v1/switches/:code/accounts、DELETE …/accounts/:user_id，都回这一项）
// ---------------------------------------------------------------------------
const switchAccountSchema = z.object({
  user_id: z.string(),
  email: z.string(),
  active: z.boolean(),
})
export type SwitchAccount = z.output<typeof switchAccountSchema>
export const switchSchema = z.object({
  code: z.string(),
  enabled: z.boolean(),
  reason: z.string().nullable(),
  account_scoped: z.boolean(),
  accounts: z.array(switchAccountSchema),
})
export type SwitchRow = z.output<typeof switchSchema>
export const switchesResponse = z.object({ switches: z.array(switchSchema) })
export const switchSaved = z.object({ ok: z.literal(true), enabled: z.boolean() })
