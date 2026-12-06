import { formatBytes, formatMoney } from '../../../core/format'
import type { OnlineDevice, OrderRow, OrderStatus, ProfileIpActivity, ProfileRisk, Quota, SubscriptionRow, SubStatus, UserGroup, UserRow, UserStatus, UsersParams } from './api'
import { advBody, parseAdv, type AdvKey, type AdvState, type UserFilterBody } from './userFilter'

export type Tone = 'ok' | 'warn' | 'danger' | 'info' | 'neutral'

/** 调整余额的原因至少 5 个字（用户能看到，是对账依据；后端 fields.reason）。其余后台操作的原因 11-10 起选填，只限上限 REASON_MAX */
export const REASON_MIN = 5

// ===========================================================================
// 状态分段 → 后端 query（契约映射）
// ===========================================================================
export const STATUS_FILTERS = [
  ['all', '全部'],
  ['active', '正常'],
  ['disabled', '停用或封禁'],
  ['expired', '已过期'],
  ['deleted', '已注销'],
] as const
export type StatusFilter = (typeof STATUS_FILTERS)[number][0]

export function isStatusFilter(v: string | null): v is StatusFilter {
  return STATUS_FILTERS.some(([k]) => k === v)
}

/** 列表每页条数：缺省 25，可选 25 / 50 / 100（后端上限 100） */
export const USERS_PAGE = 25
export const USERS_PAGE_SIZES = [25, 50, 100] as const

/** 地址里的每页条数；不在档位里（含乱写）一律回缺省 */
export function parsePageSize(raw: string | null): number {
  const n = raw !== null && /^\d{1,3}$/.test(raw) ? Number.parseInt(raw, 10) : NaN
  return (USERS_PAGE_SIZES as readonly number[]).includes(n) ? n : USERS_PAGE
}

/** 列表排序的键与叫法：键同后端 sort；desc 是从大到小（新的、晚的、多的在前），asc 反过来 */
export const USER_SORTS = [
  { key: 'created', label: '注册时间', desc: '新的在前', asc: '旧的在前' },
  { key: 'last_login', label: '最近登录', desc: '新的在前', asc: '旧的在前' },
  { key: 'expire', label: '到期时间', desc: '晚的在前', asc: '早的在前' },
  { key: 'balance', label: '余额', desc: '多的在前', asc: '少的在前' },
  { key: 'invitees', label: '邀请人数', desc: '多的在前', asc: '少的在前' },
  { key: 'traffic', label: '已用流量', desc: '多的在前', asc: '少的在前' },
  { key: 'paid', label: '累计付款', desc: '多的在前', asc: '少的在前' },
] as const
export type UserSortKey = (typeof USER_SORTS)[number]['key']
export interface UserSort {
  key: UserSortKey
  dir: 'asc' | 'desc'
}
export const DEFAULT_SORT: UserSort = { key: 'created', dir: 'desc' }

/** 排序下拉的选项：值是「键:方向」，每个键先写缺省方向 */
export const SORT_OPTIONS = USER_SORTS.flatMap((s) => [
  { value: `${s.key}:desc`, label: `${s.label} · ${s.desc}` },
  { value: `${s.key}:asc`, label: `${s.label} · ${s.asc}` },
])

/** 地址里的排序（s 键、so 方向）；不认识的值一律回缺省 */
export function parseSort(key: string | null, dir: string | null): UserSort {
  const k = USER_SORTS.find((s) => s.key === key)?.key ?? DEFAULT_SORT.key
  return { key: k, dir: dir === 'asc' ? 'asc' : 'desc' }
}

/** 排序下拉的值 → 排序；不是下拉里的值返回 null */
export function sortFromOption(value: string): UserSort | null {
  const [key, dir] = value.split(':')
  return SORT_OPTIONS.some((o) => o.value === value) ? parseSort(key ?? null, dir ?? null) : null
}

export const sortOption = (s: UserSort) => `${s.key}:${s.dir}`

/** 列表的筛选条件合成发给后端的 filter：「已过期」是订阅态（sub_state），不是账号状态；「全部用户组」不带 group_id，「未分组」传 none */
export function listFilter(filter: StatusFilter, group: string, q: string, adv: AdvState): UserFilterBody {
  const body: UserFilterBody = {}
  const text = q.trim()
  if (text) body.q = text
  if (group) body.group_id = group
  if (filter === 'active') body.status = ['active']
  if (filter === 'disabled') body.status = ['suspended', 'banned']
  if (filter === 'expired') body.sub_state = 'expired'
  if (filter === 'deleted') body.status = ['deleted']
  return { ...body, ...advBody(adv) }
}

/** 列表查询参数；每页条数、排序是缺省值时不带 */
export function listParams(
  filter: StatusFilter,
  group: string,
  q: string,
  adv: AdvState,
  offset: number,
  limit: number = USERS_PAGE,
  sort: UserSort = DEFAULT_SORT,
): UsersParams {
  const params: UsersParams = { filter: listFilter(filter, group, q, adv), offset }
  if (limit !== USERS_PAGE) params.limit = limit
  if (sort.key !== DEFAULT_SORT.key) params.sort = sort.key
  if (sort.dir !== DEFAULT_SORT.dir) params.dir = sort.dir
  return params
}

// ===========================================================================
// 标签映射
// ===========================================================================
export const USER_STATUS_VIEW: Record<UserStatus, { label: string; tone: Tone }> = {
  active: { label: '正常', tone: 'neutral' },
  // 12-06 与按钮、横幅、提示同一个词（原来列表统称「已禁用」，按钮却叫「停用」「封禁」）
  suspended: { label: '已停用', tone: 'danger' },
  banned: { label: '已封禁', tone: 'danger' },
  pending: { label: '待验证', tone: 'neutral' },
  deletion_scheduled: { label: '注销中', tone: 'neutral' },
  anonymized: { label: '已匿名', tone: 'neutral' },
  deleted: { label: '已注销', tone: 'neutral' },
}

export const SUB_STATUS_VIEW: Record<SubStatus, { label: string; tone: Tone }> = {
  active: { label: '生效中', tone: 'neutral' },
  expired: { label: '已过期', tone: 'danger' },
}

/**
 * 库里 5 个状态 → 与用户端同一套叫法（用户端把超时未付归进「已取消」、结果写「超时未支付，已自动取消」，
 * `customer/screens/common/orders.ts` 的 `orderResult`）；后台要分得清，超时那种写「超时取消」
 * （订单页「已取消」筛选同样含 cancelled 与 expired；表格状态列只有 80px、标签不换行，所以不写长的「已取消（超时未支付）」）
 */
export const ORDER_STATUS_VIEW: Record<OrderStatus, { label: string; tone: Tone }> = {
  pending_payment: { label: '待支付', tone: 'warn' },
  paid: { label: '已支付', tone: 'neutral' },
  fulfilled: { label: '已支付', tone: 'neutral' },
  cancelled: { label: '已取消', tone: 'neutral' },
  expired: { label: '超时取消', tone: 'neutral' },
}

/**
 * 余额流水的类型中文名：与用户端钱包 `customer/screens/wallet/model.ts` 的 LEDGER 逐条一致（守卫在 model.test.ts），
 * 客服对着用户的截图能认出是哪一笔；认不出的按正负写「余额入账 / 余额支出」，同用户端
 */
const BALANCE_KIND_LABELS: Readonly<Record<string, string>> = {
  balance_topup: '充值',
  balance_hold: '下单用余额',
  plan_change_refund: '换套餐退回',
  balance_release: '订单取消退回',
  balance_adjusted: '人工调整',
  commission_to_balance: '佣金转入',
  gift_card_balance: '礼品卡',
  late_payment_applied: '待处理到账转入',
  late_payment_suspense: '待处理到账转入',
  reseller_refund: '分销销毁退回',
  node_purchase_refund: '单买节点退回',
  node_grant_refund: '线路下线退回',
}
export const BALANCE_KINDS = Object.keys(BALANCE_KIND_LABELS)

export function balanceKindLabel(kind: string, delta: number): string {
  return BALANCE_KIND_LABELS[kind] ?? (delta < 0 ? '余额支出' : '余额入账')
}

/** 金额列：「+¥10.00」/「−¥3.00」（减号用 U+2212，同用户端），out 表示出账 */
export function balanceDeltaView(delta: number): { text: string; out: boolean } {
  const out = delta < 0
  return { text: `${out ? '−' : '+'}${formatMoney(Math.abs(delta))}`, out }
}

/** 画像风险：后端按共用 IP 推出（identity clusterRisk，与「安全 › 风险与案件 › 风控」同一条规则）；空串 = 没有和别的账号共用 IP */
export const PROFILE_RISK_VIEW: Record<ProfileRisk, { label: string; tone: Tone }> = {
  '': { label: '正常', tone: 'neutral' },
  low: { label: '低风险', tone: 'neutral' },
  mid: { label: '中风险', tone: 'warn' },
  high: { label: '高风险', tone: 'danger' },
}

const INTERVAL_LABELS: Record<string, string> = {
  day: '日付',
  week: '周付',
  month: '月付',
  quarter: '季付',
  year: '年付',
  one_time: '一次性',
}

// 订单种类的封闭枚举归订单与收款模块；这里按字符串查，种类增删时没写到的退回空串
const KIND_LABELS: Readonly<Record<string, string>> = {
  new: '新购',
  renewal: '续费',
  upgrade: '变更套餐',
  stack: '叠加',
  topup: '余额充值',
  traffic_reset: '流量重置',
  node: '节点购买',
}

/** 续费、变更、叠加单在「买了什么」前标出类型，不然和新购长得一样 */
const KIND_PREFIXED: ReadonlySet<string> = new Set(['renewal', 'upgrade', 'stack', 'node'])

/** 订单种类的中文名（后台订单列表的「类型」列）；没写到的种类退回空串 */
export function orderKindLabel(kind: string): string {
  return KIND_LABELS[kind] ?? ''
}

/** 订单周期：月付、季付、半年付、年付、一次性；其余按月数写「N 个月」（用户 11-07：6 × 月付应写半年付）；没有周期（充值单）为空串 */
export function orderCycle(o: Pick<OrderRow, 'interval' | 'interval_count'>): string {
  const every = INTERVAL_LABELS[o.interval]
  if (!every) return ''
  const n = o.interval_count
  if (n <= 1) return every
  if (o.interval === 'month') {
    if (n === 3) return '季付'
    if (n === 6) return '半年付'
    if (n === 12) return '年付'
    return `${n} 个月`
  }
  if (o.interval === 'year') return `${n} 年`
  return `${n} × ${every}`
}

/** 订单「买了什么」：[类型 ·] 套餐名 · 周期（多项时提示还有几项）；充值单没有套餐名 */
export function orderWhat(o: Pick<OrderRow, 'plan_name' | 'interval' | 'interval_count' | 'item_count'> & { kind: string }): string {
  const tag = o.plan_name && KIND_PREFIXED.has(o.kind) ? KIND_LABELS[o.kind] : ''
  const name = o.plan_name || KIND_LABELS[o.kind] || ''
  const cycle = orderCycle(o)
  const more = o.item_count > 1 ? ` 等 ${o.item_count} 项` : ''
  return [tag, name, cycle].filter(Boolean).join(' · ') + more
}

export function initial(email: string, displayName: string | null): string {
  return (displayName?.trim() || email).slice(0, 1).toUpperCase()
}

/** 设计稿的 #10482 在后端不存在：显示 uuid 前 8 位（契约本网关通用事实） */
export function shortId(id: string): string {
  return id.slice(0, 8)
}

/** 已注销的账号邮箱是占位值，界面一律显示「已注销 #<短 id>」（与后端 DeletedShortID 同口径） */
export function userLabel(u: { id: string; email: string; status: UserStatus }): string {
  return u.status === 'deleted' ? `已注销 #${shortId(u.id)}` : u.email
}

/** 后台改邮箱、注销、改邀请人、批量封禁、改订阅的原因上限（后端最多 500 字，选填） */
export const REASON_MAX = 500

/** 选填原因：空就没问题，有就最多 REASON_MAX 字（后端 fields.reason 同文案） */
export function optionalReasonProblem(reason: string): string | null {
  return [...reason.trim()].length > REASON_MAX ? `原因最多 ${REASON_MAX} 个字` : null
}

// ===========================================================================
// 列表三列
// ===========================================================================
const DAY = 86_400_000

export function expiryView(periodEnd: string | null, now: Date): { text: string; tone: Tone } {
  if (!periodEnd) return { text: '长期有效', tone: 'neutral' }
  const days = Math.ceil((new Date(periodEnd).getTime() - now.getTime()) / DAY)
  if (days < 0) return { text: `已过期 ${-days} 天`, tone: 'danger' }
  if (days === 0) return { text: '今天到期', tone: 'warn' }
  return { text: `${days} 天后到期`, tone: days <= 7 ? 'warn' : 'neutral' }
}

/**
 * 用量警告的唯一标准（流量、设备同一条，12-06 xiaobai 定）：用到上限的 80% 起标黄，用满（≥ 100%）标红。
 * limit ≤ 0 视为已满（上限为 0 还在用）。
 */
export function usageTone(used: number, limit: number): Tone {
  if (limit <= 0 || used >= limit) return 'danger'
  return used * 5 >= limit * 4 ? 'warn' : 'neutral'
}

export function trafficView(limit: number | null, consumed: number): { text: string; percent: number; tone: Tone } {
  if (limit === null) return { text: `${formatBytes(consumed)} / 不限`, percent: 0, tone: 'neutral' }
  const percent = limit > 0 ? Math.min(100, Math.round((consumed / limit) * 100)) : 100
  return { text: `${formatBytes(consumed)} / ${formatBytes(limit)}`, percent, tone: usageTone(consumed, limit) }
}

/** 设备列：online / limit，limit 为 0 表示不限（契约）；警告按 usageTone */
export function deviceView(online: number, limit: number): { text: string; tone: Tone } {
  if (limit === 0) return { text: `${online}/不限`, tone: 'neutral' }
  return { text: `${online}/${limit}`, tone: usageTone(online, limit) }
}

/**
 * 「最近登录」一种写法（12-06）：不到 1 分钟写「刚刚」，1 小时内「N 分钟前」，1 天内「N 小时前」，
 * 7 天内「N 天前」；满 7 天写日期「MM-DD」，不是今年的写「YYYY-MM-DD」。时刻在未来（时钟偏差）按「刚刚」。
 */
export function lastSeenText(at: string, now: Date): string {
  const then = new Date(at)
  const minutes = Math.floor(Math.max(0, now.getTime() - then.getTime()) / 60_000)
  if (minutes < 1) return '刚刚'
  if (minutes < 60) return `${minutes} 分钟前`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours} 小时前`
  const ds = Math.floor(hours / 24)
  if (ds < 7) return `${ds} 天前`
  const p = (n: number) => String(n).padStart(2, '0')
  const md = `${p(then.getMonth() + 1)}-${p(then.getDate())}`
  return then.getFullYear() === now.getFullYear() ? md : `${then.getFullYear()}-${md}`
}

/** 抽屉里的设备上限显示值：覆盖 ?? 套餐规定 ?? 不限；0 同样是不限 */
export function deviceLimitLabel(s: Pick<SubscriptionRow, 'device_limit_override' | 'plan_max_devices'>): { text: string; source: 'override' | 'plan' | 'none' } {
  const value = s.device_limit_override ?? s.plan_max_devices
  const source = s.device_limit_override !== null ? 'override' : s.plan_max_devices !== null ? 'plan' : 'none'
  return { text: value === null || value === 0 ? '不限' : String(value), source }
}

export function trafficQuota(quotas: readonly Quota[]): Quota | undefined {
  return quotas.find((q) => q.metric === 'traffic.bytes')
}

// ===========================================================================
// 当前订阅：与后端 currentSubscriptionSQL 同一口径——还在用的优先，其次到期最晚、最近创建
// （详情的 subscriptions 已按 created_at 倒序）
// ===========================================================================

/** 还在用 = 订阅状态为 active（库里只有 active / expired） */
export function isLive(status: SubStatus): boolean {
  return status === 'active'
}

export function currentSubscription<T extends Pick<SubscriptionRow, 'status' | 'current_period_end'>>(subs: readonly T[]): T | undefined {
  const end = (s: T) => (s.current_period_end ? new Date(s.current_period_end).getTime() : -Infinity)
  return [...subs].sort((a, b) => Number(isLive(b.status)) - Number(isLive(a.status)) || end(b) - end(a))[0]
}

/** 换发订阅链接的候选：还在用的订阅；一个都没有时退回全部（让管理员仍能换发已过期的那份） */
export function rotatableSubscriptions<T extends Pick<SubscriptionRow, 'status'>>(subs: readonly T[]): T[] {
  const live = subs.filter((s) => isLive(s.status))
  return live.length ? live : [...subs]
}

// ===========================================================================
// 输入
// ===========================================================================
/** 调账：设计稿输入「+50 / -20」是元，转成分；非法或为 0 返回 null */
export function parseYuan(input: string): number | null {
  const text = input.trim().replace(/^¥/, '')
  if (!/^[+-]?\d+(\.\d{1,2})?$/.test(text)) return null
  const negative = text.startsWith('-')
  const [whole = '0', frac = ''] = text.replace(/^[+-]/, '').split('.')
  const cents = Number(whole) * 100 + Number(frac.padEnd(2, '0'))
  if (!Number.isSafeInteger(cents) || cents === 0) return null
  return negative ? -cents : cents
}

/** 与 identity/service validatePassword 同一策略的前端预检；返回问题描述或 null */
export function passwordProblem(p: string): string | null {
  if ([...p].length < 8) return '密码至少需要 8 个字符'
  if (new TextEncoder().encode(p).length > 256) return '密码过长'
  if (!/\p{L}/u.test(p) || !/\p{Nd}/u.test(p)) return '密码必须同时包含字母和数字'
  return null
}

// ===========================================================================
// 用户组：删除前的拦截与「被引用」列（后端 409 的情况，按同样的先后顺序）
// 专属价格不拦：没卖过的随组删除，卖过的由后端 409 拒绝（提示改用停用）
// ===========================================================================
export function groupBlocker(g: Pick<UserGroup, 'users' | 'plans' | 'coupons' | 'exclusive_pools'>): string | null {
  // R104：与后端 409 同一顺序，先看权限组名单（删了会让那个池悄悄对所有人开放）
  const pool = g.exclusive_pools[0]
  if (pool) return `权限组「${pool.name}」限定了这个组，先在权限组里把它移出名单`
  if (g.users > 0) return `组内还有 ${g.users} 位用户，先把他们移出去`
  if (g.plans > 0) return `还有 ${g.plans} 个套餐按这个组控制可见性，先解除`
  if (g.coupons > 0) return `还有 ${g.coupons} 张优惠券限定了这个组，先解除`
  return null
}

/** R104「可用权限组」列：把这个组列入限定名单的池；空 = 只能用未限定的池（显示「—」，悬停说明） */
export const EXCLUSIVE_NONE_HINT = '只能用未限定的权限组'
export const exclusivePoolsLabel = (g: Pick<UserGroup, 'exclusive_pools'>) => (g.exclusive_pools.length ? g.exclusive_pools.map((p) => p.name).join('、') : '—')

/**
 * POST v1/settings/device-limit 的请求体：strict 才带 grace；R103 的 window_minutes 省略 = 不改，只在改了时带。
 * 宽容值不合法时返回 null（页面在输入框下提示）
 */
export function devicePolicyBody(form: { mode: 'loose' | 'strict'; grace: string; window: number }, savedWindow: number): Record<string, unknown> | null {
  const g = Number(form.grace.trim())
  if (form.mode === 'strict' && !(form.grace.trim() !== '' && Number.isInteger(g) && g >= 0 && g <= 5)) return null
  return { mode: form.mode, ...(form.mode === 'strict' ? { grace: g } : {}), ...(form.window !== savedWindow ? { window_minutes: form.window } : {}) }
}

/** 设备策略改完即存的表单（窗口用字符串，和下拉的值一致） */
export interface DevicePolicyForm {
  mode: 'loose' | 'strict'
  grace: string
  window: string
}

/** 改完即存用：没有改动给 null，宽容值不合法给错误，其余同 `devicePolicyBody` */
export function devicePolicyAutoBuild(form: DevicePolicyForm, saved: DevicePolicyForm): { body: Record<string, unknown> } | { errors: Record<string, string> } | null {
  const same = form.mode === saved.mode && form.window === saved.window && (form.mode !== 'strict' || form.grace.trim() === saved.grace)
  if (same) return null
  const body = devicePolicyBody({ mode: form.mode, grace: form.grace, window: Number(form.window) }, Number(saved.window))
  return body ? { body } : { errors: { grace: '宽容值是 0 到 5 的整数' } }
}

export function groupRefs(g: Pick<UserGroup, 'plans' | 'coupons'>): string {
  const parts = [g.plans && `套餐 ${g.plans}`, g.coupons && `优惠券 ${g.coupons}`].filter(Boolean)
  return parts.length ? parts.join(' · ') : '—'
}

/** 停用组在下拉里的后缀 */
export const GROUP_DISABLED_SUFFIX = '（已停用）'
/** 下拉、勾选项里一个组的显示名：停用的组加「（已停用）」 */
export const groupOptionLabel = (g: { name: string; status: string }): string => (g.status === 'disabled' ? `${g.name}${GROUP_DISABLED_SUFFIX}` : g.name)
/**
 * 分配 / 选择类下拉的候选：隐藏停用组，但 keep 里的（当前已选的值）照样保留，不能把已有引用丢掉或显示成空。
 * 筛选类下拉不用它（停用组里还有成员，要能筛出来）。保持原顺序。
 */
export function assignableGroups<T extends { id: string; status: string }>(groups: readonly T[], keep: readonly string[] = []): T[] {
  return groups.filter((g) => g.status !== 'disabled' || keep.includes(g.id))
}
/** 停用确认的正文 */
export const GROUP_DISABLE_NOTICE = '已有成员不受影响，照样看到这个组的套餐、权限组和订阅域名。停用后不能再把用户加进这个组，后台各处的分配下拉里也不再出现它；可以随时重新启用。'
/** 删组确认的正文 */
export const GROUP_DELETE_NOTICE = '删除后无法恢复。这个组已经没有成员，也没有套餐或优惠券引用它。'

// ===========================================================================
// 批量运营：筛选与用户列表是同一套（filter JSON，条件在面板里），这里管工具栏的几项
// 「停用或封禁」在批量运营里也有一项，让列表的同名筛选能原样带过来；另外停用与封禁各一项；「已过期」是订阅态；批量运营不圈已注销，没有「已注销」
// ===========================================================================
// 「全部」是 Select 的 emptyOption（空串），不在表里
export const BULK_STATUS = [
  ['active', '正常'],
  ['disabled', '停用或封禁'],
  ['suspended', '已停用'],
  ['banned', '已封禁'],
  ['expired', '订阅已过期'],
] as const
export const BULK_EXPIRY = [
  ['7', '7 天内到期'],
  ['30', '30 天内到期'],
] as const
export type BulkStatus = (typeof BULK_STATUS)[number][0] | ''
export type BulkExpiry = (typeof BULK_EXPIRY)[number][0] | ''

export interface BulkForm {
  q: string
  status: BulkStatus
  group: string
  /** 更多筛选面板里的条件，与用户列表同一份 */
  adv: AdvState
}

/** 合成发给后端的 filter：只放有值的键（空串的 group_id 会被当成条件校验）；「订阅已过期」是 sub_state，不是账号状态 */
export function bulkFilter(f: BulkForm): UserFilterBody {
  const body: UserFilterBody = {}
  const text = f.q.trim()
  if (text) body.q = text
  if (f.group) body.group_id = f.group
  if (f.status === 'expired') body.sub_state = 'expired'
  else if (f.status === 'disabled') body.status = ['suspended', 'banned']
  else if (f.status) body.status = [f.status]
  return { ...body, ...advBody(f.adv) }
}

/** 批量运营页能认的地址状态值：与列表的 f 同名（all 与 deleted 不带过去；批量运营不圈已注销） */
const BULK_LINK_STATUS: readonly string[] = ['active', 'disabled', 'expired']

/** 从列表带过来的地址读出批量运营的初始筛选：键与列表一致（f、g、q 加高级筛选短键），不认识的值当没写 */
export function bulkFormFromQuery(query: URLSearchParams): BulkForm {
  const f = query.get('f') ?? ''
  return {
    q: query.get('q') ?? '',
    status: BULK_LINK_STATUS.includes(f) ? (f as BulkStatus) : '',
    group: query.get('g') ?? '',
    adv: parseAdv(query),
  }
}

/** 本地时区的 YYYY-MM-DD */
export function ymd(d: Date): string {
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

/** 「N 天内到期」预设 → 高级筛选的到期起止（含当天）：从今天起算 N 天，今天算第一天；选「不限」清掉两端 */
export function expiryPreset(preset: BulkExpiry, today: Date): Partial<Record<AdvKey, string | undefined>> {
  if (!preset) return { ef: undefined, et: undefined }
  const last = new Date(today.getFullYear(), today.getMonth(), today.getDate() + Number(preset) - 1)
  return { ef: ymd(today), et: ymd(last) }
}

/** 当前到期起止恰好是某个预设时返回它，否则是空（不限或自定义，自定义的在条目里看得到） */
export function expiryOf(adv: AdvState, today: Date): BulkExpiry {
  const hit = BULK_EXPIRY.find(([key]) => {
    const p = expiryPreset(key, today)
    return adv.ef === p.ef && adv.et === p.et
  })
  return hit ? hit[0] : ''
}

/** 导出默认上限 10000（契约）；群发一次最多 20000 人（后端 422） */
export const EXPORT_MAX = 10_000
export const MAIL_MAX = 20_000

export interface GenerateForm {
  count: string
  prefix: string
  domain: string
  group: string
  reason: string
}

/** 「批量生成用户」折叠组要不要强制展开：有任务在跟进（进度、下载结果在里面），或表单有没过的校验，不能让它们藏在折叠里 */
export function generateForcedOpen(jobId: string | null, errors: Record<string, string>): boolean {
  return jobId !== null || Object.values(errors).some((message) => message !== '')
}

/** 与 identity/service normalizeGenerateInput 同一套规则（后端先 trim、转小写再校验），返回按字段的问题 */
export function generateProblems(f: GenerateForm): Record<string, string> {
  const out: Record<string, string> = {}
  const n = Number(f.count.trim())
  if (!Number.isInteger(n) || n < 1 || n > 500) out.count = '一次生成 1 到 500 个'
  if (!/^[a-z0-9-]{1,20}$/.test(f.prefix.trim().toLowerCase())) out.prefix = '只能用小写字母、数字和短横线，1 到 20 位'
  const domain = f.domain.trim().toLowerCase()
  if (domain.length < 4 || domain.length > 63 || !domain.includes('.') || !/^[a-z0-9.-]+$/.test(domain)) out.domain = '域名格式不正确，如 example.com'
  if ([...f.reason.trim()].length > 500) out.reason = '原因最多 500 个字'
  return out
}

// ===========================================================================
// 设备策略：「接近或超出上限」= 有上限且在线数已到上限（契约前端过滤口径）
// ===========================================================================
export function nearLimit(devices: readonly OnlineDevice[]): OnlineDevice[] {
  return devices.filter((d) => d.limit > 0 && d.online >= d.limit)
}

/** 在线格：前 limit 格是额度，超出的画成危险色；最多画 12 格 */
export function pips(online: number, limit: number): Array<'on' | 'over' | 'off'> {
  const n = Math.min(Math.max(online, limit), 12)
  return Array.from({ length: n }, (_, i) => (i < online ? (limit > 0 && i >= limit ? 'over' : 'on') : 'off'))
}

// ===========================================================================
// 手动重置本期流量（按份：订阅卡上点哪份重置哪份）
// ===========================================================================

/** 这一份怎么称呼：有备注名写「备注名」套餐名，没有就只写套餐名 */
export function subName(s: Pick<SubscriptionRow, 'label' | 'plan_name'>): string {
  return s.label ? `「${s.label}」${s.plan_name}` : s.plan_name
}

/** 下拉与对话框里一份订阅的完整名字：称呼 · 版本 · 状态 */
export function subLabel(s: Pick<SubscriptionRow, 'label' | 'plan_name' | 'plan_version' | 'status'>): string {
  return `${subName(s)} · v${s.plan_version} · ${SUB_STATUS_VIEW[s.status].label}`
}

/** 「给这份开单」有意义的订阅：还在用的，或过期不满 30 天还能续的（其余落点规则里不出现） */
export function isOrderTarget<T extends Pick<SubscriptionRow, 'status' | 'current_period_end'>>(s: T, now: Date): boolean {
  return isLive(s.status) || extendableSubscriptions([s], now).length > 0
}

/** 按邮箱找人：GET v1/users?q= 是模糊匹配，只认邮箱完全相等（不分大小写）的那一条 */
export function exactEmail<T extends Pick<UserRow, 'email'>>(users: readonly T[], email: string): T | undefined {
  const want = email.trim().toLowerCase()
  return want ? users.find((u) => u.email.toLowerCase() === want) : undefined
}

// ===========================================================================
// 加时长：POST v1/subscriptions/{id}/extend，口径与后端 billing.subscriptionExtendable、
// validateAdminExtend、extendSubscriptionTx 一致
// ===========================================================================
export const EXTEND_DAYS_MAX = 3650
export const EXTEND_PRESETS = [7, 30, 90] as const

/** 原地续费窗口（后端过期扫描在过期满 30 天时关窗，billing/expire.go） */
const RENEWAL_WINDOW_DAYS = 30

/** 已过期整天数（周期末已过才有，否则 null） */
export function expiredDays(periodEnd: string | null, now: Date): number | null {
  if (!periodEnd) return null
  const ms = now.getTime() - new Date(periodEnd).getTime()
  return ms >= 0 ? Math.floor(ms / DAY) : null
}

/**
 * 能加时长的订阅：生效中，或已过期不满 30 天（救回：状态回到 active、流量按天数折算、
 * 旧链接恢复可用）；都要有到期时间。别的状态后端回 409，没有到期时间回 422。后台列表不带关窗时刻，
 * 按周期末推算（关窗由过期扫描一分钟内写上）。
 */
export function extendableSubscriptions<T extends Pick<SubscriptionRow, 'status' | 'current_period_end'>>(subs: readonly T[], now: Date = new Date()): T[] {
  return subs.filter((s) => {
    if (s.current_period_end === null) return false
    if (s.status === 'active') return true
    const d = expiredDays(s.current_period_end, now)
    return s.status === 'expired' && d !== null && d < RENEWAL_WINDOW_DAYS
  })
}

/** 这次加时长是不是「救回」：已过期（状态或周期末），要二次确认 */
export function isRescue<T extends Pick<SubscriptionRow, 'status' | 'current_period_end'>>(s: T, now: Date): boolean {
  return s.status === 'expired' || expiredDays(s.current_period_end, now) !== null
}

/** 天数：1 到 3650 的整数，否则 null（后端 fields.days） */
export function parseExtendDays(input: string): number | null {
  const v = input.trim()
  if (!/^\d{1,4}$/.test(v)) return null
  const n = Number(v)
  return n >= 1 && n <= EXTEND_DAYS_MAX ? n : null
}


/** 预计新到期：从「原到期」与「现在」里更晚的那个起算，加 days 个 24 小时（后端按 UTC 加天） */
export function extendedEnd(periodEnd: string, days: number, now: Date): Date {
  const base = Math.max(new Date(periodEnd).getTime(), now.getTime())
  return new Date(base + days * DAY)
}

// ===========================================================================
// 两类套餐（10-16）：订阅套餐按时间算、每周期一份流量；一次性套餐按流量算、总量不清零，有效天数可空（永久）。
// 后台详情不直接带套餐类型：按流量配额的周期认（subscription 服务 trafficPeriod：一次性是 total，订阅是 cycle）
// ===========================================================================
export type PlanKind = 'subscription' | 'one_time'

export function planKind(s: Pick<SubscriptionRow, 'quotas'>): PlanKind {
  return trafficQuota(s.quotas)?.period === 'total' ? 'one_time' : 'subscription'
}

/** 永久：订阅上的 permanent 标记（期末是远期哨兵，与套餐类型无关）。后端是唯一判断处，前端只读它 */
export function isPermanent(s: Pick<SubscriptionRow, 'permanent'>): boolean {
  return s.permanent
}

/** 订阅卡与列表的到期文案：永久的一次性不写天数 */
export function subExpiryView(s: Pick<SubscriptionRow, 'permanent' | 'current_period_end'>, now: Date): { text: string; tone: Tone } {
  return isPermanent(s) ? { text: '永久有效', tone: 'neutral' } : expiryView(s.current_period_end, now)
}

// ===========================================================================
// 风控：近 7 天登录 IP 数（画像 ips[].last 在近 7 天内的去重 IP 数，前端算）
// ===========================================================================
const LOGIN_IP_WINDOW_DAYS = 7

export function loginIps7d(ips: readonly ProfileIpActivity[], now: Date): number {
  const since = now.getTime() - LOGIN_IP_WINDOW_DAYS * DAY
  return new Set(ips.filter((r) => new Date(r.last).getTime() >= since).map((r) => r.ip)).size
}

/** 4 个以上值得看一眼（设计稿标警示色） */
export const LOGIN_IPS_WARN = 4

// ===========================================================================
// 调整余额：「增加 / 扣减」单选 + 正金额（元，最多两位小数）→ 带符号的分；不合法或为 0 返回 null
// ===========================================================================
export type BalanceDirection = 'plus' | 'minus'

export function balanceCents(direction: BalanceDirection, input: string): number | null {
  const text = input.trim().replace(/^¥/, '')
  if (!/^\d+(\.\d{1,2})?$/.test(text)) return null
  const cents = parseYuan(text)
  if (cents === null) return null
  return direction === 'minus' ? -cents : cents
}

// ===========================================================================
// 加流量：POST v1/subscriptions/{id}/traffic-pack（路径沿用旧名），按 GB 填、提交字节
// ===========================================================================
const GIB = 1024 ** 3

/** 一次最多 10240 GB（后端上限 10 TiB，fields.bytes） */
export const GRANT_GB_MAX = 10240
export const GRANT_GB_PRESETS = [10, 50, 100] as const

/** GB 数：1 到 10240 的整数，换成字节；否则 null */
export function parseGrantGB(input: string): number | null {
  const v = input.trim()
  if (!/^\d{1,5}$/.test(v)) return null
  const n = Number(v)
  return n >= 1 && n <= GRANT_GB_MAX ? n * GIB : null
}


// ===========================================================================
// 防御视图（GET v1/users/{id}/profile 的 defense 块，node 侧按 IP 现算）
// 档位名与风险色统一用节点防御模块的口径，免得两处各写一套
// ===========================================================================
export const DEFENSE_BAND_LABEL: Readonly<Record<string, string>> = {
  low: '低',
  watch: '留意',
  elevated: '偏高',
  high: '高',
  severe: '极高',
  '': '无数据',
}

/** 一句话结论：给不看细节的人也说得清现在是什么状况 */
export function defenseSummary(d: { sources: readonly unknown[]; blocked: number; worst: string }): string {
  if (d.sources.length === 0) return '这些 IP 在节点上没有防御记录。'
  const band = DEFENSE_BAND_LABEL[d.worst] ?? DEFENSE_BAND_LABEL['']
  const blocked = d.blocked > 0 ? `${d.blocked} 个来源当前被封` : '没有被封的来源'
  return `最高风险 ${band} · ${blocked}`
}
