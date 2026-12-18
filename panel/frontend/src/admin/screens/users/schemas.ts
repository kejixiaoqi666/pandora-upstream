import { z } from 'zod'
import { orderRowSchema } from '../billing/schemas'

// 用户列表行、用户详情与重置流量回执的 schema：只依赖 zod 与 billing/schemas（同样是纯 zod），页面与假后端测试（node 侧）共用；queries.ts 原样转出

// ---------------------------------------------------------------------------
// 封闭枚举（迁移里的 CHECK）：未知值判为不符约定
// ---------------------------------------------------------------------------
// deleted：后台注销并匿名化（迁移 00040），邮箱换成占位值，界面显示「已注销 #<短 id>」
const USER_STATUSES = ['pending', 'active', 'suspended', 'banned', 'deletion_scheduled', 'anonymized', 'deleted'] as const
const SUB_STATUSES = ['active', 'expired'] as const
export type UserStatus = (typeof USER_STATUSES)[number]
export type SubStatus = (typeof SUB_STATUSES)[number]

const int = z.number().int()
const count = int.nonnegative()
const time = z.string()

// ---------------------------------------------------------------------------
// GET v1/users：列表行（current_subscription 是后端二补的当前订阅摘要）
// ---------------------------------------------------------------------------
const currentSubSchema = z.object({
  id: z.string(),
  plan_name: z.string(),
  status: z.enum(SUB_STATUSES),
  current_period_end: time.nullable(),
  // 永久（订阅上的 permanent 列）：期末是远期哨兵，界面写「永久有效」、不算天数
  permanent: z.boolean(),
  traffic: z.object({ limit: int.nullable(), consumed: count }),
  // 生效值：COALESCE(订阅覆盖, 套餐 max_devices, 0)，0 表示不限
  device_limit: count,
  online_devices: count,
  // 注册试用发的那一份（P13，用户 10-21 定）
  is_trial: z.boolean(),
})

const userRowShape = {
  id: z.string(),
  email: z.string(),
  display_name: z.string().nullable(),
  status: z.enum(USER_STATUSES),
  group_name: z.string(),
  group_id: z.string().nullable(),
  created_at: time,
  last_login_at: time.nullable(),
  subscription_count: count,
  active_plan: z.string().nullable(),
  balance: int,
  current_subscription: currentSubSchema.nullable(),
}
// 列表行在通用行形状上多邀请人、邀请人数、后台备注（详情另有同名字段，见下）
const listRowSchema = z.object({
  ...userRowShape,
  referrer: z.object({ id: z.string(), email: z.string() }).nullable(),
  invitee_count: count,
  admin_note: z.string().nullable(),
})
export const usersSchema = z.object({ users: z.array(listRowSchema), total: count })
export type UserRow = z.output<typeof listRowSchema>

// ---------------------------------------------------------------------------
// GET v1/users/{id}：列表行 + 资料、全部订阅（含配额与设备）、最近 20 单、是否管理员、统计
// （列表行里的 subscription_count / active_plan / current_subscription 在这里是零值，不用）
// ---------------------------------------------------------------------------
// period：配额周期（total / cycle / day / month），后台改流量上限按「指标 + 周期」定位一行
export const quotaSchema = z.object({ metric: z.string(), period: z.string(), limit: int.nullable(), consumed: count, remaining: int.nullable() })
const subscriptionSchema = z.object({
  id: z.string(),
  // 用户起的备注名（购买模型统一）：没起为 null；后台只读，改名是用户在用户端里做的事
  label: z.string().nullable(),
  // 现在的套餐（「换套餐」排除它、按它的类型筛候选）
  plan_id: z.string(),
  plan_name: z.string(),
  plan_version: int,
  status: z.enum(SUB_STATUSES),
  current_period_start: time.nullable(),
  current_period_end: time.nullable(),
  // 永久（订阅上的 permanent 列，订阅套餐、一次性套餐都可以永久）；后端按它判断，前端不再从期末日期猜
  permanent: z.boolean(),
  amount: int,
  quotas: z.array(quotaSchema),
  device_limit_override: count.nullable(),
  plan_max_devices: count.nullable(),
  // 长期覆盖（迁移 00135）：每期流量 plan 跟随套餐 / limit（traffic_override_bytes）/ unlimited；plan_traffic_bytes 是锁定版本的每期流量（null 不限）
  traffic_override: z.enum(['plan', 'limit', 'unlimited']),
  traffic_override_bytes: count.nullable(),
  plan_traffic_bytes: count.nullable(),
  // 限速覆盖（kbps，null 跟随套餐，0 不限）；plan_throttle_kbps 是版本限速（null 不限）
  throttle_override_kbps: count.nullable(),
  plan_throttle_kbps: count.nullable(),
  online_devices: count,
  // 注册试用发的那一份（P13，用户 10-21 定）
  is_trial: z.boolean(),
  // 订阅链接暂停（12-08）：来源 system 长期未用 / reseller 分销商 / admin 后台，没暂停为 null；inactivity_exempt 是不活跃豁免（只有后台能改）
  paused_at: time.nullish(),
  paused_by: z.enum(['system', 'reseller', 'admin']).nullish(),
  inactivity_exempt: z.boolean().optional(),
})
/**
 * 同一套餐、都没起备注名的多份，按创建先后编号：第一份不编号，后面的记 2、3…（界面显示「标准版 (2)」）。
 * 订阅 id 是 uuidv7，字典序就是创建顺序，所以续费、到期改变排列时编号不跳；起了备注名的不参与编号。
 */
export function numberUnnamed<T extends { id: string; label: string | null; plan_id: string }>(subs: readonly T[]): Array<T & { ordinal?: number }> {
  const seen = new Map<string, number>()
  const nth = new Map<string, number>()
  for (const s of [...subs].filter((x) => !x.label).sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))) {
    const n = (seen.get(s.plan_id) ?? 0) + 1
    seen.set(s.plan_id, n)
    if (n > 1) nth.set(s.id, n)
  }
  return subs.map((s) => (nth.has(s.id) ? { ...s, ordinal: nth.get(s.id) } : s))
}
const subscriptionsSchema = z.array(subscriptionSchema).transform(numberUnnamed)
export const userDetailSchema = z.object({
  ...userRowShape,
  email_verified: z.boolean(),
  subscriptions: subscriptionsSchema,
  recent_orders: z.array(orderRowSchema),
  is_admin: z.boolean(),
  // 10-16 起只有人民币：实收是一个数（分）
  stats: z.object({ paid_total: int, order_count: count, referral_count: count }),
  referrer: z.object({ id: z.string(), email: z.string() }).nullable(),
  telegram: z.object({ username: z.string(), bound_at: time }).nullable(),
  // 后台备注（只在后台详情出现）；没写为 null
  admin_note: z.string().nullable(),
  // 注销时间；没注销为 null
  deleted_at: time.nullable(),
  // 该邮箱此前被彻底删除的记录（再次注册的账号上标出）；没有为空数组
  purged_before: z.array(z.object({ purged_user_id: z.string(), purged_at: time, reason: z.string() })),
  // 开了两步验证（只说开没开，密钥与恢复码后台看不到）
  two_factor: z.boolean(),
})
export type UserDetail = z.output<typeof userDetailSchema>
// ordinal：同款没备注时的编号（见 numberUnnamed），只在前端算
export type SubscriptionRow = z.output<typeof subscriptionSchema> & { ordinal?: number }

// POST v1/subscriptions/{id}/traffic-reset 的回执
export const resetDoneSchema = z.object({ reset: z.literal(true), freed_bytes: count })

// ---------------------------------------------------------------------------
// GET v1/users/{id}/profile：风控画像，明文 IP 只在这里
// ---------------------------------------------------------------------------
const profileRisk = z.enum(['', 'low', 'mid', 'high'])

// 防御块（node 侧按 IP 算的事实）：档位与节点防御页同一个枚举
const defenseBand = z.enum(['low', 'watch', 'elevated', 'high', 'severe'])
export const defenseViewSchema = z.object({
  sources: z.array(
    z.object({
      source: z.string(),
      kind: z.string(),
      domestic: z.boolean(),
      asn: count,
      as_name: z.string(),
      country: z.string(),
      confidence: z.string(),
      score: count,
      band: z.union([defenseBand, z.literal('')]),
      evidence: z.array(z.object({ code: z.string(), points: int, detail: z.string() })),
      /** 当前有生效中的丢弃规则 */
      blocked: z.boolean(),
      level: count,
      rule_expires_at: time.nullable(),
      events: count,
      last_seen: time.nullable(),
    }),
  ),
  /** 这些来源里最高的风险档；空串 = 没有数据 */
  worst: z.union([defenseBand, z.literal('')]),
  blocked: count,
})

export const profileSchema = z.object({
  events: z.array(z.object({ action: z.string(), outcome: z.string(), ip: z.string(), ua: z.string(), domain: z.string(), at: time })),
  ips: z.array(
    z.object({
      ip: z.string(),
      count: count,
      first: time,
      last: time,
      accounts: count,
      geo: z.string(),
      network_kind: z.string(),
      risk: profileRisk,
    }),
  ),
  related: z.array(z.object({ id: z.string(), email: z.string() })),
  fetches: z.array(z.object({ ip: z.string(), request_id: z.string().nullable(), ua: z.string(), family: z.string(), result: z.string(), format: z.string(), at: time, ops: z.boolean().optional() })),
  fetch_sources_7d: count,
  registered_ip: z.string(),
  /** 注册 IP 的归属地；registered_overseas 为真是境外注册（观察线索，不改风险等级） */
  registered_geo: z.string(),
  registered_overseas: z.boolean(),
  /** 各 IP 风险里最高的一档（与风控聚类同一条规则）；空串 = 没有和别的账号共用 IP */
  risk: profileRisk,
  /** 这些 IP 在节点防御层的现状（node 侧按 IP 算）；没装配时 sources 为空 */
  defense: defenseViewSchema,
})

export type ProfileRisk = z.output<typeof profileRisk>
type UserProfile = z.output<typeof profileSchema>
/** 画像 IP 表里只用到时间与去重时的字段（测试夹具不必带 geo / network_kind / risk） */
export type ProfileIpActivity = Pick<UserProfile['ips'][number], 'ip' | 'count' | 'first' | 'last' | 'accounts'>
/** 用户详情里的防御块（节点侧按 IP 算的事实） */
type ProfileDefense = UserProfile['defense']
export type ProfileDefenseSource = ProfileDefense['sources'][number]

// ---------------------------------------------------------------------------
// GET v1/users/{id}/balance-entries：后台余额流水（ledger handler 的 userBalanceEntriesResponse，无 omitempty）
// 与用户端钱包 GET v1/me/balance 的 history 是同一个科目的同一批分录；金额是分，delta 入账为正
// ---------------------------------------------------------------------------
const balanceEntrySchema = z.object({
  id: z.string(),
  kind: z.string(),
  delta: int,
  balance_after: int,
  memo: z.string(),
  order_id: z.string().nullable(),
  at: time,
})
export const balanceEntriesSchema = z.object({ entries: z.array(balanceEntrySchema), total: count })

// ---------------------------------------------------------------------------
// GET v1/users/{id}/node-access：账号的节点访问日汇总（identity handler 的 nodeAccessResponse，字段都无 omitempty）
// 来源 IP 只给打码串与「显示」令牌（明文走 v1/trace/reveal）；gaps 是这段时间记录不完整的说明
// ---------------------------------------------------------------------------
const nodeAccessItemSchema = z.object({
  server_id: z.string(),
  day: z.string(),
  src_masked: z.string(),
  reveal: z.string(),
  geo: z.string(),
  network_kind: z.string(),
  inbound: z.string(),
  dst: z.string(),
  port: int,
  network: z.string(),
  conns: count,
  fail: count,
  first_at: time,
  last_at: time,
  /** 当天（UTC）有过这条连接的分钟区间 [起, 止]，UTC 0 点起算的序号 0..1439；上线前的旧行为空 */
  active: z.array(z.tuple([z.number().int(), z.number().int()])),
})
const nodeAccessGapSchema = z.object({ server_id: z.string(), day: z.string(), reason: z.string(), windows: count, lost: count })
export const nodeAccessSchema = z.object({
  from: z.string(),
  to: z.string(),
  total: count,
  items: z.array(nodeAccessItemSchema),
  gaps: z.array(nodeAccessGapSchema),
})
export type NodeAccessItem = z.output<typeof nodeAccessItemSchema>

// ---------------------------------------------------------------------------
// GET v1/users/{id}/sub-fetches：账号的订阅拉取历史（identity handler 的 userFetchesResponse），新的在前
// 来源 IP 只给打码串与「显示」令牌（明文走 v1/trace/reveal）；node_count 只有成功的拉取有，bytes 成功与过期提示有；
// token_prefix 是这次用的订阅链接的令牌前缀
// ---------------------------------------------------------------------------
export const subFetchesSchema = z.object({
  from: z.string(),
  to: z.string(),
  total: count,
  items: z.array(
    z.object({
      ip_masked: z.string(),
      reveal: z.string(),
      request_id: z.string().nullable(),
      ua: z.string(),
      family: z.string(),
      result: z.string(),
      format: z.string(),
      at: time,
      ops: z.boolean().optional(),
      node_count: z.number().int().nullable(),
      bytes: z.number().nullable(),
      token_prefix: z.string(),
    }),
  ),
})

// ---------------------------------------------------------------------------
// GET v1/users/{id}/invitees：名下被邀请人的一页（identity handler 的 admInviteesResponse）
// ---------------------------------------------------------------------------
export const inviteesSchema = z.object({
  invitees: z.array(
    z.object({
      id: z.string(),
      email: z.string(),
      display_name: z.string().nullable(),
      status: z.enum(USER_STATUSES),
      created_at: time,
      bound_at: time,
    }),
  ),
  total: count,
})

// ---------------------------------------------------------------------------
// GET v1/users/{id}/commission：与用户端 GET v1/me/commission 同一份（commission handler 的 myCommissionResponse）
// 金额整数分；第 1 级条目的 from 是打码邮箱，第 2、3 级为空串
// ---------------------------------------------------------------------------
export const userCommissionSchema = z.object({
  summary: z.object({
    pending: int,
    available: int,
    withdrawing: int,
    settled: int,
    invitees: count,
    orders: count,
    paid_invitees: count,
    total_earned: int,
    rate_percent: count,
    min_withdraw: int,
    scope: z.string(),
    direct_rate_bp: count,
    withdraw_enabled: z.boolean(),
    withdraw_methods: z.array(z.string()),
  }),
  entries: z.array(
    z.object({
      amount: int,
      base: int,
      rate_percent: count,
      rate_bp: count,
      level: int,
      share_percent: count,
      status: z.string(),
      under_review: z.boolean(),
      frozen_until: time,
      created_at: time,
      order_no: z.string(),
      from: z.string(),
    }),
  ),
  withdrawals: z.array(
    z.object({
      id: z.string(),
      amount: int,
      status: z.string(),
      method: z.string(),
      reject_reason: z.string(),
      tx_hash: z.string(),
      requested_at: time,
      completed_at: time.nullable(),
    }),
  ),
  transfers: z.array(z.object({ ledger_txn_id: z.string(), amount: int, created_at: time })),
})
export type UserCommission = z.output<typeof userCommissionSchema>
export type CommissionEntry = UserCommission['entries'][number]

// ---------------------------------------------------------------------------
// GET v1/subscriptions/{id}/traffic：一份订阅经节点的流量历史（node handler 的 subscriptionTrafficResponse）
// daily 近 31 天、day 是北京时间日期；hourly 近 72 小时、at 是整点（UTC）；没有流量的桶补 0，两个序列都是时间升序
// billed 是乘过节点倍率后实际扣进配额的字节，upload / download 是实际字节
// ---------------------------------------------------------------------------
const trafficBytes = { upload: count, download: count, billed: count }
export const subscriptionTrafficSchema = z.object({
  daily: z.array(z.object({ day: z.string(), ...trafficBytes })),
  hourly: z.array(z.object({ at: time, ...trafficBytes })),
})
export type SubscriptionTraffic = z.output<typeof subscriptionTrafficSchema>
