import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { legacyPageSchema } from '../billing/legacy'
import { planOptionsKey } from '../plans/queries'
import { auditResponse } from '../security/schemas'
import { exactEmail, USERS_PAGE } from './logic'
import { signupSettingsSchema } from './signup-settings'
import { bulkBanSchema, generationJobSchema, generationJobsSchema } from './ops-schemas'
import { balanceEntriesSchema, inviteesSchema, nodeAccessSchema, profileSchema, subFetchesSchema, quotaSchema, subscriptionTrafficSchema, userCommissionSchema, userDetailSchema, usersSchema } from './schemas'
import { TIMELINE_PAGE } from './timeline'
import { filterParam, type UserFilterBody } from './user-filter'
export { bulkBanSchema }

export {
  profileSchema,
  resetDoneSchema,
  userDetailSchema,
  usersSchema,
  type CommissionEntry,
  type SubStatus,
  type SubscriptionRow,
  type UserCommission,
  type UserDetail,
  type UserRow,
  type UserStatus,
  type ProfileDefenseSource,
  type ProfileIpActivity,
  type ProfileRisk,
} from './schemas'

const int = z.number().int()
const count = int.nonnegative()
const time = z.string()

export type Quota = z.output<typeof quotaSchema>

// ---------------------------------------------------------------------------
// GET v1/user-groups：用户组页、筛选下拉与各处的分配下拉
// ---------------------------------------------------------------------------
// 停用的组：分配下拉里隐藏（当前值照样显示并标「（已停用）」），不能再加新成员；已有成员不受影响
const userGroupSchema = z.object({
  id: z.string(),
  code: z.string(),
  name: z.string(),
  description: z.string(),
  status: z.enum(['active', 'disabled']),
  users: count,
  plans: count,
  coupons: count,
  // R104：把这个组列入「仅限用户组」名单的权限组（只读）；Go 的 nil 切片可能编成 null，归一成 []
  exclusive_pools: z
    .array(z.object({ id: z.string(), name: z.string() }))
    .nullable()
    .transform((v) => v ?? []),
})
export const userGroupsSchema = z.object({ groups: z.array(userGroupSchema) })
export type UserGroup = z.output<typeof userGroupSchema>

// ---------------------------------------------------------------------------
// 写接口的响应
// ---------------------------------------------------------------------------
export const okSchema = z.object({ ok: z.literal(true) })
/** 「调整」的回执（POST v1/subscriptions/{id}/adjust）：生效的表单键 */
export const adjustedSchema = z.object({ applied: z.array(z.string()) }).strict()
export const statusSetSchema = z.object({ ok: z.literal(true), status: z.enum(['active', 'suspended', 'banned']) })
export const passwordResetSchema = z.object({ ok: z.literal(true), sessions_revoked: z.literal(true) })
// R11 / 5.A D-B-1：换发后不回令牌，只有用户邮箱与旧链接已吊销
export const rotatedSchema = z.object({ user_email: z.string(), old_revoked: z.literal(true) }).strict()
// 终止订阅：回属主邮箱，订阅立即到期、续费窗口关闭、链接吊销
export const terminatedSchema = z.object({ user_email: z.string(), terminated: z.literal(true) }).strict()
// 例外：「复制订阅地址」是受控放开的唯一一处——要重新认证、要原因、写审计；响应只有属主邮箱与地址（含令牌），不进任何持久 state
// import_open_until：订阅导入限时开着时，这次复制同时开的导入窗口关到什么时候（老版本后端没有这一项）
export const revealedSchema = z.object({ user_email: z.string(), url: z.string().min(1), import_open_until: z.string().nullable().optional() }).strict()
export const balanceSchema = z.object({ balance: int })
// POST v1/subscriptions/{id}/extend：billing.AdminExtendOutput（无 omitempty）
export const extendedSchema = z.object({
  subscription_id: z.string(),
  user_email: z.string(),
  days: int.positive(),
  previous_end: time,
  period_end: time,
})

export const groupSavedSchema = z.object({ id: z.string() })

// 后台改邮箱 / 备注 / 邀请人 / 注销（xb-reg）
export const emailSetSchema = z.object({ ok: z.literal(true), email: z.string() })
// POST v1/guard/insider-accounts：added 为假表示早已在组里
export const insiderJoinedSchema = z.object({ added: z.boolean() })
// POST v1/guard/insider-accounts/{id}/remove：removed 为假表示本来就不在组里
export const insiderRemovedSchema = z.object({ removed: z.boolean() })
// GET v1/guard/insider-accounts：当前在组的账号（各自最后一次入组的原因与时间）
const insiderAccountsSchema = z.object({
  accounts: z.array(z.object({ user_id: z.string(), email: z.string(), reason: z.string(), created_at: time })),
})
export const userDeletedSchema = z.object({ ok: z.literal(true), short_id: z.string(), terminated_subscriptions: count })
// GET v1/users/{id}/purge-preview：彻底删除前各类数据的条数与挡着的原因；POST v1/users/{id}/purge 回清掉的条数
// active_subscriptions 是他自己生效中的订阅份数，balance 是余额（分，含待付订单冻结的），reseller_subscriptions 是他卖出、还在生效的分销订阅，
// paid_node_grants 是还有效的付费节点授权；任一不为 0 时 blockers 里有对应原因，彻底删除回 409（Q4）
export const userPurgePreviewSchema = z.object({
  email: z.string(), status: z.string(), counts: z.record(z.string(), count),
  active_subscriptions: count, balance: z.number().int(), reseller_subscriptions: count, paid_node_grants: count, blockers: z.array(z.string()),
})
export const userPurgedSchema = z.object({ ok: z.literal(true), short_id: z.string(), counts: z.record(z.string(), count) })
// POST v1/users/bulk/ban：skipped 的键是 self / admin / already_banned / deleted，只列出现过的

// ---------------------------------------------------------------------------
// 批量运营：预览 / 生成 / 群发（筛选条件就是用户列表的 filter，放在请求体的 filter 字段里；后端 DisallowUnknownFields，空值不传）
// ---------------------------------------------------------------------------
export const bulkPreviewSchema = z.object({
  total: count,
  samples: z.array(z.string()),
  sample_rows: z.array(z.object({ email: z.string(), plan_name: z.string().nullable(), current_period_end: time.nullable(), permanent: z.boolean() })),
})
// 批量生成任务与加流量的 schema 在 ops-schemas.ts（不依赖 React，假后端测试也引用）
export { createdUserSchema, generationJobSchema, trafficGrantedSchema, type GenerationJob } from './ops-schemas'
/** 一个批量生成任务的进度：没结束时每 1.5 秒轮询一次，结束即停 */
export function useGenerationJob(id: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'generation-job', id],
    queryFn: ({ signal }) => api.get(`v1/users/bulk/generate/jobs/${encodeURIComponent(id!)}`, generationJobSchema, { signal }),
    enabled: id !== null,
    refetchInterval: (q) => (q.state.data && (q.state.data.status === 'succeeded' || q.state.data.status === 'failed') ? false : 1500),
  })
}

/** 最近的批量生成任务（最多 20 个，最新在前） */
export function useGenerationJobs() {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'generation-jobs'],
    queryFn: ({ signal }) => api.get('v1/users/bulk/generate/jobs', generationJobsSchema, { signal }).then((r) => r.jobs),
  })
}
export const bulkMailSchema = z.object({ queued: count, skipped: count })
/** POST v1/users/{id}/mail：给单个用户发邮件，恒回 queued: true */
export const userMailSchema = z.object({ queued: z.literal(true) })

// ---------------------------------------------------------------------------
// GET v1/devices：生效中的订阅按在线数倒序，最多 200 条
// ---------------------------------------------------------------------------
const onlineDeviceSchema = z.object({
  subscription_id: z.string(),
  user_id: z.string(),
  email: z.string(),
  plan: z.string(),
  // 生效值，0 表示不限
  limit: count,
  online: count,
  nodes: count,
  overridden: z.boolean(),
  exceeded: z.boolean(),
  last_seen_at: time.nullable(),
})
// R103：设备识别窗口只有这四档（分钟），缺行按 5
export const DEVICE_WINDOWS = [5, 10, 30, 60] as const
export type DeviceWindow = (typeof DEVICE_WINDOWS)[number]
export const devicesSchema = z.object({
  devices: z.array(onlineDeviceSchema),
  mode: z.enum(['loose', 'strict']),
  grace: count,
  window_minutes: z.union([z.literal(5), z.literal(10), z.literal(30), z.literal(60)]),
})
export type OnlineDevice = z.output<typeof onlineDeviceSchema>
export type DeviceMode = z.output<typeof devicesSchema>['mode']

// POST v1/subscriptions/{id}/traffic-reset：清掉的字节数

// ---------------------------------------------------------------------------
// GET v1/plans：筛选的「套餐」下拉与「换套餐」的候选只取这几项
// ---------------------------------------------------------------------------
export const planOptionsSchema = z.object({
  plans: z.array(
    z.object({
      id: z.string(),
      name: z.string(),
      status: z.enum(['draft', 'active']),
      // 「换套餐」只列同类型、同流量重置方式的（catalog planRow）
      kind: z.enum(['subscription', 'one_time']),
      traffic_reset: z.enum(['cycle', 'month']),
    }),
  ),
})

// ---------------------------------------------------------------------------
// 查询
// ---------------------------------------------------------------------------
export const UK = ['admin', 'users'] as const
/** 后台余额流水每页条数，与 Go 缺省一致 */
export const BALANCE_ENTRIES_PAGE = 20
/** 用户详情「邀请与佣金」下线名单每页条数，与 Go 缺省一致 */
export const INVITEES_PAGE = 20

export interface UsersParams {
  /** 筛选条件；后端只认一个 filter 参数（JSON） */
  filter: UserFilterBody
  offset: number
  /** 每页条数；不给用缺省 USERS_PAGE */
  limit?: number
  /** 排序键与方向；不给是注册时间、新的在前 */
  sort?: string
  dir?: string
}

export function useUsers(params: UsersParams) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'list', params],
    queryFn: ({ signal }) =>
      api.get('v1/users', usersSchema, { signal, query: { filter: filterParam(params.filter), offset: params.offset, limit: params.limit ?? USERS_PAGE, sort: params.sort, dir: params.dir } }),
    meta: { topics: ['subscriptions.changed', 'orders.changed'] },
    placeholderData: keepPreviousData,
  })
}

export function useUser(id: string | null) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'detail', id],
    queryFn: ({ signal }) => api.get(`v1/users/${encodeURIComponent(id!)}`, userDetailSchema, { signal }),
    enabled: id !== null,
    meta: { topics: ['subscriptions.changed', 'orders.changed'] },
  })
}

export function useUserGroups() {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'groups'],
    queryFn: ({ signal }) => api.get('v1/user-groups', userGroupsSchema, { signal }).then((r) => r.groups),
    staleTime: 5 * 60_000,
  })
}

export function useUserProfile(id: string) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'profile', id],
    queryFn: ({ signal }) => api.get(`v1/users/${encodeURIComponent(id)}/profile`, profileSchema, { signal }),
  })
}

/** 某用户的余额流水（只读，新的在前）；订单结算、取消会动余额，跟着 orders.changed 刷新 */
export function useBalanceEntries(id: string, offset: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'balance-entries', id, offset],
    queryFn: ({ signal }) =>
      api.get(`v1/users/${encodeURIComponent(id)}/balance-entries`, balanceEntriesSchema, { signal, query: { limit: BALANCE_ENTRIES_PAGE, offset } }),
    meta: { topics: ['orders.changed'] },
    placeholderData: keepPreviousData,
  })
}

/** 「历史订单」页签每页条数 */
export const LEGACY_ORDERS_PAGE = 20

/**
 * 某用户迁入的旧站历史订单（只读留档，`GET v1/legacy-orders?user_id=`，新的在前）。
 * 迁入后不再变，不挂实时事件、5 分钟内不重取；第一页同时决定详情页要不要显示这个页签（同一个查询键，页签里不再多发一次）。
 */
export function useUserLegacyOrders(id: string, offset: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'legacy-orders', id, offset],
    queryFn: ({ signal }) => api.get('v1/legacy-orders', legacyPageSchema, { signal, query: { user_id: id, limit: LEGACY_ORDERS_PAGE, offset } }),
    staleTime: 5 * 60_000,
    placeholderData: keepPreviousData,
  })
}

/** 某用户名下的被邀请人（绑定时间新的在前） */
export function useUserInvitees(id: string, offset: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'invitees', id, offset],
    queryFn: ({ signal }) => api.get(`v1/users/${encodeURIComponent(id)}/invitees`, inviteesSchema, { signal, query: { limit: INVITEES_PAGE, offset } }),
    placeholderData: keepPreviousData,
  })
}

/** 某用户的佣金汇总、明细、提现与转余额（与用户端「我的佣金」同一份）；订单结算会计提，跟着 orders.changed 刷新 */
export function useUserCommission(id: string) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'commission', id],
    queryFn: ({ signal }) => api.get(`v1/users/${encodeURIComponent(id)}/commission`, userCommissionSchema, { signal }),
    meta: { topics: ['orders.changed'] },
  })
}

/**
 * 按邮箱找人（设备策略只有 subscription_id + email、手动重置只填邮箱）：filter 里的 q 是模糊匹配，
 * 取邮箱完全相等的那条；找不到返回 null
 */
export function useFindUserByEmail() {
  const api = useApi()
  return useCallback(
    async (email: string) => {
      const r = await api.get('v1/users', usersSchema, { query: { filter: filterParam({ q: email.trim() }), limit: 100, offset: 0 } })
      return exactEmail(r.users, email) ?? null
    },
    [api],
  )
}

export function usePlanOptions() {
  const api = useApi()
  return useQuery({
    // 挂在套餐的键前缀下：套餐页写后按前缀失效会一并刷新；别的管理员改了套餐靠 plans.changed
    queryKey: planOptionsKey('users'),
    queryFn: ({ signal }) => api.get('v1/plans', planOptionsSchema, { signal }).then((r) => r.plans),
    staleTime: 5 * 60_000,
    meta: { topics: ['plans.changed'] },
  })
}

/** 预览是只读的 POST：按筛选条件做查询键，条件变了自动重拉 */
export function useBulkPreview(filter: UserFilterBody) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'bulk', filter],
    queryFn: ({ signal }) => api.post('v1/users/bulk/preview', bulkPreviewSchema, { signal, body: { filter } }),
    placeholderData: keepPreviousData,
  })
}

export function useDevices() {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'devices'],
    queryFn: ({ signal }) => api.get('v1/devices', devicesSchema, { signal }),
    // 在线数是 5 分钟窗口，一分钟刷一次足够
    refetchInterval: 60_000,
  })
}

/** 写成功后：列表、详情与设备策略重拉（分组人数变了时连带用户组） */
export function useInvalidateUsers() {
  const client = useQueryClient()
  return useCallback(
    (withGroups = false) =>
      Promise.all([
        client.invalidateQueries({ queryKey: [...UK, 'list'] }),
        client.invalidateQueries({ queryKey: [...UK, 'detail'] }),
        client.invalidateQueries({ queryKey: [...UK, 'balance-entries'] }),
        // 时间线（操作记录）跟着一起刷新：调余额、停用之后切回去就是新的（原来要等 2 分钟）
        client.invalidateQueries({ queryKey: [...UK, 'timeline'] }),
        client.invalidateQueries({ queryKey: [...UK, 'devices'] }),
        client.invalidateQueries({ queryKey: [...UK, 'bulk'] }),
        withGroups ? client.invalidateQueries({ queryKey: [...UK, 'groups'] }) : undefined,
      ]),
    [client],
  )
}

// GET v1/settings/signup：SignupGrowth（营销）与 SignupSecurity（安全）两个组件共用
export function useSignupSettings() {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'signup-settings'],
    queryFn: ({ signal }) => api.get('v1/settings/signup', signupSettingsSchema, { signal }),
  })
}

/** 账号的操作时间线（只读，新的在前）：本人做的加别人对这个账号做的；与审计列表同形 */
export function useUserTimeline(id: string, category: string, offset: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'timeline', id, category, offset],
    queryFn: ({ signal }) =>
      api.get(`v1/users/${encodeURIComponent(id)}/timeline`, auditResponse, {
        signal,
        query: { ...(category ? { category } : {}), limit: TIMELINE_PAGE, offset },
      }),
    placeholderData: keepPreviousData,
  })
}

export const NODE_ACCESS_PAGE = 50
export const SUB_FETCH_PAGE = 50

/** 账号的订阅拉取历史（只读，新的在前） */
export function useSubFetches(id: string, query: { from: string; to: string; offset: number }) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'sub-fetches', id, query],
    queryFn: ({ signal }) =>
      api.get(`v1/users/${encodeURIComponent(id)}/sub-fetches`, subFetchesSchema, {
        signal,
        query: { from: query.from, to: query.to, limit: SUB_FETCH_PAGE, offset: query.offset },
      }),
    placeholderData: keepPreviousData,
  })
}

/** 账号的节点访问日汇总（只读，新的在前）；每次查询后端都会写一条审计，所以不自动重取 */
export function useNodeAccess(id: string, query: { from: string; to: string; dst: string; offset: number }) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'node-access', id, query],
    queryFn: ({ signal }) =>
      api.get(`v1/users/${encodeURIComponent(id)}/node-access`, nodeAccessSchema, {
        signal,
        query: { from: query.from, to: query.to, ...(query.dst ? { dst: query.dst } : {}), limit: NODE_ACCESS_PAGE, offset: query.offset },
      }),
    placeholderData: keepPreviousData,
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: false,
  })
}

/** 账号的分流规则审计命中：每天每个审计名的次数，只有名字与次数 */
const userAuditHitsSchema = z.object({
  days: z.number(),
  items: z.array(z.object({ day: z.string(), name: z.string(), hits: z.number() })),
})

export function useUserAuditHits(id: string, days: number) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'audit-hits', id, days],
    queryFn: ({ signal }) => api.get(`v1/users/${encodeURIComponent(id)}/audit-hits`, userAuditHitsSchema, { signal, query: { days } }),
    placeholderData: keepPreviousData,
    staleTime: 60_000,
  })
}

export function useUserPurgePreview(id: string, enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'purge-preview', id],
    queryFn: ({ signal }) => api.get(`v1/users/${encodeURIComponent(id)}/purge-preview`, userPurgePreviewSchema, { signal }),
    enabled,
    // 预览要反映此刻的数据：每次打开都重取，不用缓存
    gcTime: 0,
    staleTime: 0,
  })
}

/** 这个账号现在是否在内鬼组里：取整个组（人数很少）再按 id 找；每次打开都重取，决定对话框是「加入」还是「移出」 */
export function useInsiderMembership(userId: string, enabled: boolean) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'insider-accounts'],
    queryFn: ({ signal }) => api.get('v1/guard/insider-accounts', insiderAccountsSchema, { signal }),
    enabled,
    gcTime: 0,
    staleTime: 0,
    select: (d) => d.accounts.find((a) => a.user_id === userId) ?? null,
  })
}

/** 一份订阅的流量历史（近 31 天按日、近 72 小时按小时）；入账是每小时汇总，所以 1 分钟内不重取 */
export function useSubscriptionTraffic(subId: string) {
  const api = useApi()
  return useQuery({
    queryKey: [...UK, 'traffic', subId],
    queryFn: ({ signal }) => api.get(`v1/subscriptions/${encodeURIComponent(subId)}/traffic`, subscriptionTrafficSchema, { signal }),
    staleTime: 60_000,
  })
}
