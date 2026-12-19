import { formatBytes, formatMoney } from '../../../core/format'
import type {
  OnlineDevice,
  ProfileIpActivity,
  ProfileRisk,
  Quota,
  SubscriptionRow,
  SubStatus,
  UserRow,
  UserStatus,
  UsersParams,
} from './queries'
import { advBody, type AdvState, type UserFilterBody } from './user-filter'

export type Tone = import('../../../ui').StatusTagTone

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
  // 名下生效订阅（不含分销）的在线设备数相加，没有在线的算 0；找共享账号用
  { key: 'online', label: '在线设备', desc: '多的在前', asc: '少的在前' },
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
 * 余额流水的类型中文名：与用户端钱包 `customer/screens/wallet/logic.ts` 的 LEDGER 逐条一致（守卫在 logic.test.ts），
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
export const DAY = 86_400_000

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

/** 这一份怎么称呼：有备注名写「备注名」套餐名；没有就写套餐名，同款没备注的第二份起带编号「标准版 (2)」（`numberUnnamed`） */
export function subName(s: Pick<SubscriptionRow, 'label' | 'plan_name' | 'ordinal'>): string {
  if (s.label) return `「${s.label}」${s.plan_name}`
  return s.ordinal ? `${s.plan_name} (${s.ordinal})` : s.plan_name
}

/** 下拉与对话框里一份订阅的完整名字：称呼 · 版本 · 状态 */
export function subLabel(s: Pick<SubscriptionRow, 'label' | 'plan_name' | 'ordinal' | 'plan_version' | 'status'>): string {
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
