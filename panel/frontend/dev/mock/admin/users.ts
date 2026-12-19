import { randomUUID } from 'node:crypto'
import { passwordProblem } from '../../../src/core/password.ts'
import type { MockContext, MockModule } from '../types.ts'
import { editRoutes } from './users-edit.ts'
import { matchesIdentity, matchesSubMoney, matchesTrafficPaid, parseUserSort, parseUsersFilter, sortUsers, type MockUserFilter } from './users-filter.ts'
import { ledgerRoutes, recordAdjust, type LedgerDeps } from './users-ledger.ts'
import { referralRoutes } from './users-referral.ts'
import { nodeAccessRoutes } from './users-node-access.ts'
import { subFetchRoutes } from './users-sub-fetches.ts'
import { trafficRoutes } from './users-traffic.ts'
import { userTimelineRoutes } from './users-timeline.ts'
import { opsRoutes } from './users-ops.ts'
import { subEditRoutes, subEditSteps } from './users-sub-edit.ts'
import { adjustRoutes } from './users-adjust.ts'
import { mockNow, mockDate } from '../clock.ts'

// ---------------------------------------------------------------------------
// 数据：确定性生成，vite 重启即复原。前 6 个用户的 id 与仪表盘流量排行里的一致，
// 从排行点进来能打开同一个人
// ---------------------------------------------------------------------------
const DAY = 86_400_000
const GiB = 1024 ** 3
const iso = (msAgo: number) => new Date(mockNow() - msAgo).toISOString()

type SubStatus = 'active' | 'expired'

export interface Sub {
  id: string
  /** 用户起的备注名（购买模型统一）；后台只读 */
  label: string | null
  plan_id: string
  plan_name: string
  plan_version: number
  status: SubStatus
  kind?: 'subscription' | 'one_time'
  current_period_start: string | null
  current_period_end: string | null
  /** 永久（后端订阅上的 permanent 列）：期末是 100 年后的哨兵 */
  permanent: boolean
  amount: number
  /** 订单与收款假后端还在读，那边改完后删 */
  currency: string
  traffic_limit: number | null
  traffic_used: number
  device_limit_override: number | null
  plan_max_devices: number | null
  /** 每期流量的长期覆盖（Go 迁移 00135），缺省跟随套餐；limit 时覆盖值就是 traffic_limit */
  traffic_override?: 'plan' | 'limit' | 'unlimited'
  /** 锁定版本的每期流量；缺省取 traffic_limit（没设过覆盖时两者相同） */
  plan_traffic_bytes?: number | null
  /** 限速覆盖（kbps，0 不限），缺省跟随套餐；plan_throttle_kbps 是版本限速，缺省不限 */
  throttle_override_kbps?: number | null
  plan_throttle_kbps?: number | null
  online_devices: number
  /** 订单与收款假后端还在读，那边改完后删 */
  /** 本期送的量，缺省 0 */
  bonus_bytes?: number
  /** 注册试用发的那一份（Go 按 subscription_trials 判），缺省不是 */
  trial?: boolean
  /** 订阅链接暂停（12-08）：来源与时间；不活跃豁免 */
  paused_by?: 'system' | 'reseller' | 'admin' | null
  paused_at?: string | null
  inactivity_exempt?: boolean
  created_at: string
  /** 只用于 q 反查，永不出现在响应里（保留规则 2） */
  token: string
}

export interface User {
  id: string
  email: string
  display_name: string | null
  status: 'pending' | 'active' | 'suspended' | 'banned' | 'deletion_scheduled' | 'anonymized' | 'deleted'
  group_id: string | null
  created_at: string
  last_login_at: string | null
  email_verified: boolean
  balance: number
  /** 订单与收款假后端还在读，那边改完后删 */
  currency: string
  subs: Sub[]
  /** 还没加到任何一份的流量包余量（字节）：订单与收款假后端还在读，那边改完后删 */
  referrer: string | null
  telegram: { username: string; bound_at: string } | null
  /** 后台不分角色：是不是管理员 */
  is_admin: boolean
  /** 后台备注（只在后台详情出现）；缺省视为 null */
  admin_note?: string | null
  /** 注销时间；缺省视为 null（没注销） */
  deleted_at?: string | null
  /** 该邮箱此前被彻底删除的记录（再次注册的账号上标出）；缺省视为空 */
  purged_before?: Array<{ purged_user_id: string; purged_at: string; reason: string }>
  /** 开了两步验证；缺省视为没开 */
  two_factor?: boolean
}

export interface Group {
  id: string
  code: string
  name: string
  description: string
  /** 停用的组不能再加新成员，已有成员不受影响 */
  status: 'active' | 'disabled'
  /** 引用计数：套餐可见性、专属价格、优惠券限定（后端按表实时数，这里是固定种子） */
  plans: number
  coupons: number
}

// 权限组的「仅限用户组」名单归节点假后端（nodes-infra.ts）：它经 setPoolSource 登记回来，
// 用户组列表的 exclusive_pools 与删组的 409 就与权限组页同一份数据（R104）；没登记时视为没有限定
type PoolRef = { id: string; name: string }
let poolSource: (groupId: string) => PoolRef[] = () => []
export function setPoolSource(fn: (groupId: string) => PoolRef[]): void {
  poolSource = fn
}
export const exclusivePoolsOf = (groupId: string) => poolSource(groupId)

// 用户画像（GET v1/users/:id/profile）由审计与订阅拉取算出，数据归 security.ts：它经 setProfileSource 登记回来，
// 与审计日志、访问日志、风控聚类是同一份数据；没登记时回空画像（形状照 identity/handler 的 userProfileResponse）
type ProfileSource = (u: User) => Record<string, unknown>
let profileSource: ProfileSource = () => ({ events: [], ips: [], related: [], fetches: [], fetch_sources_7d: 0, registered_ip: '', registered_geo: '', registered_overseas: false, risk: '' })
export function setProfileSource(fn: ProfileSource): void {
  profileSource = fn
}

export const GROUPS: Group[] = [
  { id: '9c0e1a2b-2222-4b00-8000-000000000001', code: 'vip', name: 'VIP', description: '长期付费与大客户', status: 'active', plans: 2, coupons: 1 },
  { id: '9c0e1a2b-2222-4b00-8000-000000000002', code: 'enterprise', name: '企业客户', description: '对公结算', status: 'active', plans: 1, coupons: 0 },
  { id: '9c0e1a2b-2222-4b00-8000-000000000003', code: 'trial', name: '体验用户', description: '', status: 'active', plans: 0, coupons: 2 },
]

const PLANS: Array<[string, number, number | null, number | null]> = [
  // 名称, 月价（分）, 流量上限（GiB）, 套餐设备数
  ['标准版', 2500, 200, 3],
  ['专业版', 4500, 500, 5],
  ['家庭版', 6800, 1000, 8],
  ['体验版', 0, 20, 1],
]
// 套餐 id 固定：批量运营按 plan_id 筛当前订阅的套餐；plans-store.ts 用同一组 id 建目录
export const PLAN_IDS = PLANS.map((_, k) => `9c0e1a2b-3333-4b00-8000-00000000000${k + 1}`)

// 仓库公开：邮箱只用保留域（RFC 2606），本地名照旧
const DOMAINS = ['example.com', 'example.net', 'example.org', 'mail.example.com', 'mail.example.test', 'mail.example.net', 'mail.example.org']
const NAMES = ['zhang.wei', 'k.liu', 'wu.qing', 'm.chen', 'yao_ops', 'tomato', 'grace.h', 'lin.xiao', 'sec.check', 'mira', 'hu.jun', 'sun.yue', 'zhao.lei', 'qian.fei', 'luo.an', 'ma.teng', 'he.xin', 'gao.yu', 'lin.bo', 'xu.ke']

function makeSub(i: number, j: number, state: 'live' | 'expired'): Sub {
  const [name, price, gib, devices] = PLANS[(i + j) % PLANS.length]!
  const planId = PLAN_IDS[(i + j) % PLANS.length]!
  const start = mockNow() - ((i * 3 + j * 11) % 28) * DAY - (state === 'expired' ? 40 * DAY : 0)
  const end = start + 30 * DAY
  const status: SubStatus = state === 'expired' ? 'expired' : 'active'
  const limit = gib === null ? null : gib * GiB
  const used = limit === null ? (i * 7 + 3) * GiB : Math.round(limit * (((i * 37 + j * 11) % 100) / 100))
  return {
    id: randomUUID(),
    label: null,
    plan_id: planId,
    plan_name: name,
    plan_version: 1 + ((i + j) % 3),
    status,
    current_period_start: new Date(start).toISOString(),
    current_period_end: new Date(end).toISOString(),
    permanent: false,
    amount: price,
    currency: 'CNY',
    traffic_limit: limit,
    traffic_used: used,
    device_limit_override: i % 11 === 5 ? 10 : null,
    plan_max_devices: devices,
    online_devices: state === 'live' ? (i * 5 + j) % ((devices ?? 3) + 2) : 0,
    created_at: new Date(start - DAY).toISOString(),
    token: `tk${String(i).padStart(3, '0')}${j}`,
  }
}

const FIXED_IDS = Array.from({ length: 6 }, (_, i) => `${(0x1a2b3c41 + i).toString(16)}-0000-4000-8000-00000000000${i + 1}`)

const users: User[] = Array.from({ length: 48 }, (_, i) => {
  const email = `${NAMES[i % NAMES.length]}${i >= NAMES.length ? Math.floor(i / NAMES.length) + 1 : ''}@${DOMAINS[i % DOMAINS.length]}`
  const subs: Sub[] = []
  if (i % 7 !== 6) subs.push(makeSub(i, 0, i % 8 === 3 ? 'expired' : 'live'))
  if (i % 10 === 2) subs.push(makeSub(i, 1, 'expired'))
  if (i % 12 === 1) subs.push(makeSub(i, 2, 'live'))
  return {
    id: FIXED_IDS[i] ?? randomUUID(),
    email,
    display_name: i % 4 === 0 ? `用户${i + 1}` : null,
    status: i % 15 === 9 ? 'suspended' : i % 23 === 17 ? 'banned' : i % 19 === 11 ? 'pending' : 'active',
    group_id: i % 5 === 1 ? GROUPS[0]!.id : i % 11 === 4 ? GROUPS[1]!.id : i % 13 === 6 ? GROUPS[2]!.id : null,
    created_at: iso((i * 3 + 2) * DAY),
    // i % 19 === 11 是 pending：Go 只让 active 账号登录成功，没激活的从没登录过
    last_login_at: i % 6 === 5 || i % 19 === 11 ? null : iso(((i * 47) % 600) * 60_000),
    email_verified: i % 8 !== 7,
    balance: (i * 1375) % 26500,
    currency: 'CNY',
    subs,
    referrer: null,
    telegram: i % 3 === 0 ? { username: NAMES[i % NAMES.length]!.replace(/[._]/g, ''), bound_at: iso((i + 1) * DAY) } : null,
    is_admin: i === 0,
  }
})
// k.liu（第 2 位）登录不上的场景：最后一次成功登录在两天前，之后全是冲着他的登录失败（审计种子在 security.ts）
users[1]!.last_login_at = iso(2 * DAY)
// 邀请关系：每隔几个人由第 0 号邀请
for (let i = 2; i < users.length; i += 4) users[i]!.referrer = users[0]!.id
// 第 6 位又邀请了两个人，列表上能看到不同的邀请人与邀请人数
users[8]!.referrer = users[5]!.id
users[12]!.referrer = users[5]!.id
// 几位带后台备注（列表上用户名下一行显示）
users[9]!.admin_note = '代理商，月底对账'
users[19]!.admin_note = '工单投诉过，回复时留意语气'
users[29]!.admin_note = '内部测试号'

// ---------------------------------------------------------------------------
// 落点演示数据（购买模型统一）：固定 id 的种子用户里布置「多份订阅」，后台开单的落点、
// 订阅行上的按份操作才有东西可点。只改备注名与一条同款订阅，其余沿用上面的确定性生成
// ---------------------------------------------------------------------------
// 第 2 位（…02）：专业版 + 体验版，两份都在用、不同款。开别的套餐时没有默认落点
// 第 5 位（…05）：该邮箱曾被彻底删除后再次注册（后台详情标出）
users[4]!.purged_before = [{ purged_user_id: randomUUID(), purged_at: new Date(mockNow() - 40 * DAY).toISOString(), reason: '用户要求删除全部数据' }]
// 第 1、3 位（…01、…03）：开了两步验证（详情右栏「两步验证 · 已开启」与「关闭」）
users[0]!.two_factor = true
users[2]!.two_factor = true
const duo = users[1]!.subs
if (duo.length === 2) {
  duo[0]!.label = '我的手机'
  duo[1]!.label = '妈妈的 iPad'
}
// 第 3 位（…03）：加一份一次性套餐（流量畅用 500G，永久）
const user3 = users[2]!
const user3Start = mockNow() - 20 * DAY
const user3End = new Date(user3Start)
user3End.setFullYear(user3End.getFullYear() + 100)
user3.subs.push({
  id: randomUUID(),
  label: null,
  plan_id: PLAN_IDS[0]!,
  plan_name: '流量畅用 500G',
  plan_version: 1,
  status: 'active',
  kind: 'one_time',
  current_period_start: new Date(user3Start).toISOString(),
  current_period_end: user3End.toISOString(),
  permanent: true,
  amount: 9900,
  currency: 'CNY',
  traffic_limit: 500 * GiB,
  traffic_used: 120 * GiB,
  device_limit_override: null,
  plan_max_devices: 3,
  online_devices: 1,
  bonus_bytes: 0,
  created_at: new Date(user3Start - DAY).toISOString(),
  token: 'tk002ot',
})

// 第 4 位（…04）：加一份一次性套餐（短期 100G，有效 30 天）
const user4 = users[3]!
const user4Start = mockNow() - 5 * DAY
const user4End = user4Start + 30 * DAY
user4.subs.push({
  id: randomUUID(),
  label: null,
  plan_id: PLAN_IDS[0]!,
  plan_name: '短期 100G',
  plan_version: 1,
  status: 'active',
  kind: 'one_time',
  current_period_start: new Date(user4Start).toISOString(),
  current_period_end: new Date(user4End).toISOString(),
  permanent: false,
  amount: 1900,
  currency: 'CNY',
  traffic_limit: 100 * GiB,
  traffic_used: 30 * GiB,
  device_limit_override: null,
  plan_max_devices: 3,
  online_devices: 0,
  bonus_bytes: 0,
  created_at: new Date(user4Start - DAY).toISOString(),
  token: 'tk003ot',
})

// 第 6 位（…06）：再加一份同款（专业版）订阅，两份同款都在用。开专业版时默认续到期更早的那份
const twin = users[5]!
const twinFirst = twin.subs[0]
if (twinFirst) {
  const second: Sub = {
    ...twinFirst,
    id: randomUUID(),
    label: '备用',
    status: 'active',
    current_period_start: new Date(Date.parse(twinFirst.current_period_start ?? '') + 12 * DAY).toISOString(),
    current_period_end: new Date(Date.parse(twinFirst.current_period_end ?? '') + 12 * DAY).toISOString(),
    traffic_used: Math.round((twinFirst.traffic_limit ?? 100 * GiB) * 0.82),
    online_devices: 0,
    token: 'tk005b',
    created_at: new Date(Date.parse(twinFirst.created_at) + 12 * DAY).toISOString(),
  }
  twinFirst.label = '常用'
  twinFirst.status = 'active'
  twin.subs.push(second)
}

// 第 5 位（…05）：唯一那份是注册试用发的（P13 标「试用」）；试用不建订单，价格快照为 0
const trialSub = users[4]!.subs[0]
if (trialSub) {
  trialSub.trial = true
  trialSub.amount = 0
}

// ---------------------------------------------------------------------------
// 视图：列表行与详情，字段与 Go 的 json tag 一一对应
// ---------------------------------------------------------------------------
/** 还在用 = 订阅状态 active，库里只有 active / expired */
const isLiveSub = (s: Pick<Sub, 'status'>) => s.status === 'active'

/** 与后端 currentSubscriptionSQL 同一挑法：还在用的优先，其次到期最晚、最近创建 */
function current(u: User): Sub | undefined {
  return [...u.subs].sort(
    (a, b) =>
      Number(isLiveSub(b)) - Number(isLiveSub(a)) ||
      Date.parse(b.current_period_end ?? '') - Date.parse(a.current_period_end ?? '') ||
      b.created_at.localeCompare(a.created_at),
  )[0]
}

const groupName = (id: string | null) => GROUPS.find((g) => g.id === id)?.name ?? ''
const effectiveLimit = (s: Sub) => s.device_limit_override ?? s.plan_max_devices ?? 0

function row(u: User) {
  const cs = current(u)
  const activePlan = [...u.subs].filter(isLiveSub).sort((a, b) => b.created_at.localeCompare(a.created_at))[0]
  return {
    id: u.id,
    email: u.email,
    display_name: u.display_name,
    status: u.status,
    group_name: groupName(u.group_id),
    group_id: u.group_id,
    created_at: u.created_at,
    last_login_at: u.last_login_at,
    subscription_count: u.subs.length,
    active_plan: activePlan?.plan_name ?? null,
    balance: u.balance,
    current_subscription: cs
      ? {
          id: cs.id,
          plan_name: cs.plan_name,
          status: cs.status,
          current_period_end: cs.current_period_end,
          permanent: cs.permanent,
          traffic: { limit: cs.traffic_limit, consumed: cs.traffic_used },
          device_limit: effectiveLimit(cs),
          online_devices: cs.online_devices,
          is_trial: cs.trial ?? false,
        }
      : null,
  }
}

// ---------------------------------------------------------------------------
// 订单归订单与收款（billing.ts）：它用 seedOrders 建订单表，再经 setOrderSource 登记回来，
// 详情的最近订单与统计就与订单页同一份数据（人工开单、标记已支付在抽屉里看得见）；没登记时退回种子
// ---------------------------------------------------------------------------
export type SeedOrder = ReturnType<typeof seedOrders>[number]

/** 每条订阅一张订单：首张新购、其余续费，免费套餐直接履约，每第三张已过期（没付） */
export function seedOrders(u: User) {
  return u.subs.map((s, k) => ({
    id: randomUUIDFor(`${u.id}-o${k}`),
    order_no: `PD${u.created_at.slice(2, 10).replaceAll('-', '')}${String(k + 1).padStart(4, '0')}`,
    user_email: u.email,
    kind: (k === 0 ? 'new' : 'renewal') as string,
    status: (s.amount === 0 ? 'fulfilled' : k % 3 === 2 ? 'expired' : 'paid') as string,
    currency: s.currency,
    total_amount: s.amount,
    payable_amount: s.amount,
    paid_amount: k % 3 === 2 ? 0 : s.amount,
    balance_applied: 0,
    created_at: s.created_at,
    paid_at: (k % 3 === 2 ? null : s.created_at) as string | null,
    provider_code: (s.amount ? 'epay' : null) as string | null,
    provider_name: (s.amount ? '聚合收银台' : null) as string | null,
    plan_name: s.plan_name,
    interval: 'month',
    interval_count: 1,
    item_count: 1,
    // R95 / R114：manual_reason 非空即人工单；种子订单都不是
    manual: false,
    // 没登记订单表时的兜底；登记后来源以 billing-store.ts 的种子为准
    source: 'web' as string,
    source_detail: '',
    // 以下不是列表行字段：billing.ts 建订单表时用，详情响应前剥掉
    sub_id: s.id,
    plan_id: s.plan_id,
  }))
}

type OrderView = Omit<SeedOrder, 'sub_id' | 'plan_id'>
let orderSource: ((userId: string) => OrderView[]) | null = null
/** 剥掉只给 billing.ts 建表用的两个键 */
function listView(o: SeedOrder): OrderView {
  const view: Partial<SeedOrder> = { ...o }
  delete view.sub_id
  delete view.plan_id
  return view as OrderView
}
export function setOrderSource(source: (userId: string) => OrderView[]): void {
  orderSource = source
}

/** 余额流水（users-ledger.ts）要用户的订单：与详情的最近订单同一份 */
const ledgerDeps: LedgerDeps = {
  users,
  ordersOf: (u) => (orderSource ? orderSource(u.id) : seedOrders(u).map(listView)),
}

function detail(u: User) {
  const orders: OrderView[] = orderSource ? orderSource(u.id) : seedOrders(u).map(listView)
  const referrer = users.find((r) => r.id === u.referrer)
  return {
    ...row(u),
    // 详情不填这三个（后端 GetUser 零值输出）
    subscription_count: 0,
    active_plan: null,
    current_subscription: null,
    email_verified: u.email_verified,
    subscriptions: [...u.subs]
      .sort((a, b) => b.created_at.localeCompare(a.created_at))
      .map((s) => ({
        id: s.id,
        label: s.label,
        plan_id: s.plan_id,
        plan_name: s.plan_name,
        plan_version: s.plan_version,
        status: s.status,
        current_period_start: s.current_period_start,
        current_period_end: s.current_period_end,
        permanent: s.permanent,
        amount: s.amount,
        quotas: [
          {
            metric: 'traffic.bytes',
            period: s.kind === 'one_time' ? 'total' : 'cycle',
            limit: s.traffic_limit,
            consumed: s.traffic_used,
            remaining: s.traffic_limit === null ? null : Math.max(0, s.traffic_limit - s.traffic_used),
          },
        ],
        device_limit_override: s.device_limit_override,
        plan_max_devices: s.plan_max_devices,
        traffic_override: s.traffic_override ?? 'plan',
        traffic_override_bytes: s.traffic_override === 'limit' ? s.traffic_limit : null,
        plan_traffic_bytes: s.plan_traffic_bytes !== undefined ? s.plan_traffic_bytes : s.traffic_limit,
        throttle_override_kbps: s.throttle_override_kbps ?? null,
        plan_throttle_kbps: s.plan_throttle_kbps ?? null,
        online_devices: s.online_devices,
        is_trial: s.trial ?? false,
        paused_at: s.paused_at ?? null,
        paused_by: s.paused_by ?? null,
        inactivity_exempt: s.inactivity_exempt ?? false,
      })),
    recent_orders: orders.sort((a, b) => b.created_at.localeCompare(a.created_at)).slice(0, 20),
    is_admin: u.is_admin,
    stats: {
      paid_total: orders.filter((o) => o.status === 'paid' || o.status === 'fulfilled').reduce((sum, o) => sum + o.paid_amount, 0),
      order_count: orders.length,
      referral_count: users.filter((r) => r.referrer === u.id).length,
    },
    referrer: referrer ? { id: referrer.id, email: referrer.email } : null,
    telegram: u.telegram,
    admin_note: u.admin_note ?? null,
    deleted_at: u.deleted_at ?? null,
    purged_before: u.purged_before ?? [],
    two_factor: u.two_factor ?? false,
  }
}

/** 稳定的伪 uuid：同一个种子得到同一个 id（订单没有独立存储，刷新后 id 不跳） */
function randomUUIDFor(seed: string): string {
  let h = 2166136261
  for (const ch of seed) h = Math.imul(h ^ ch.charCodeAt(0), 16777619) >>> 0
  const hex = (n: number) => (n >>> 0).toString(16).padStart(8, '0')
  const a = hex(h)
  const b = hex(Math.imul(h, 2654435761))
  const c = hex(Math.imul(h ^ 0x9e3779b9, 40503))
  return `${a}-${b.slice(0, 4)}-4${b.slice(5, 8)}-8${c.slice(1, 4)}-${c}${a.slice(0, 4)}`
}

function hasSubState(u: User, state: string): boolean {
  const live = u.subs.some(isLiveSub)
  if (state === 'active') return live
  if (state === 'expired') return u.subs.length > 0 && !live
  return u.subs.length === 0
}

function envelope(code: string, message: string, fields?: Record<string, string>) {
  return { error: { code, message, ...(fields ? { fields } : {}) } }
}

const reasonOk = (v: unknown) => typeof v === 'string' && [...v.trim()].length >= 5
/** 选填原因（11-10 起）：缺省或空串都行，给了就限字数 */
const optionalReasonOk = (v: unknown, max: number) => v === undefined || (typeof v === 'string' && [...v.trim()].length <= max)
const findUser = (ctx: MockContext) => users.find((u) => u.id === ctx.params.id)

/** 套餐列表的「有效订阅」（plans-store.ts 用）：与 catalog/service ListPlans 同口径，status 为 active */
export function activeSubscriptions(planId: string): number {
  return users.reduce((n, u) => n + u.subs.filter((s) => s.plan_id === planId && isLiveSub(s)).length, 0)
}

/** 同一份用户数组：billing.ts 开单开订阅、挂账转入余额时直接改这里 */
export const userStore: User[] = users

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const inviteeCount = (id: string) => users.filter((x) => x.referrer === id).length
const byId = (id: string) => users.find((x) => x.id === id)

/** 累计付款（整数分）：已付、已履约订单的实付合计，口径同详情的 stats.paid_total；没有订单是 0 */
const paidOf = (u: User) =>
  (orderSource ? orderSource(u.id) : seedOrders(u).map(listView))
    .filter((o) => o.status === 'paid' || o.status === 'fulfilled')
    .reduce((sum, o) => sum + o.paid_amount, 0)

/** 用户筛选条件是否都满足：用户列表与批量运营（预览、导出、群发、封禁）用同一份，照 Go 里 userListQuery 的全部条件 */
function matchesUserFilter(u: User, f: MockUserFilter): boolean {
  const q = f.q.toLowerCase()
  // 粘贴整条订阅地址时取最后一段
  const token = q.split('/').at(-1)?.split('?')[0] ?? ''
  return (
    (!q || u.email.toLowerCase().includes(q) || (u.display_name ?? '').toLowerCase().includes(q) || u.id === q || u.subs.some((s) => s.token === token)) &&
    (f.status.length === 0 || f.status.includes(u.status)) &&
    (!f.group_id || (f.group_id === 'none' ? u.group_id === null : u.group_id === f.group_id)) &&
    (!f.sub_state || hasSubState(u, f.sub_state)) &&
    matchesIdentity(u, f, inviteeCount, byId) &&
    matchesSubMoney(u, f, current(u)) &&
    matchesTrafficPaid(f, current(u), paidOf(u))
  )
}

const users_: MockModule = {
  routes: {
    // ---- 读 -----------------------------------------------------------------
    'GET /v1/users': (ctx) => {
      const qs = ctx.query
      // 筛选条件整个在 filter 里（JSON），旧的 q / status / group_id / sub_state 散参数已去掉
      const parsed = parseUsersFilter(qs.get('filter') ?? '')
      if (!parsed.ok) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', parsed.fields)
      const order = parseUserSort(qs.get('sort') ?? '', qs.get('dir') ?? '')
      if (!order.ok) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', order.fields)
      const f = parsed.filter
      let limit = Number.parseInt(qs.get('limit') ?? '', 10)
      if (!(limit > 0 && limit <= 100)) limit = 25
      const offset = Math.max(0, Number.parseInt(qs.get('offset') ?? '', 10) || 0)
      // 照 Go ListUsers：没选状态、又不是按 id 精确查时不含已注销
      const exact = UUID_RE.test(f.q.trim())
      const hideDeleted = f.status.length === 0 && !exact
      const hits = users.filter((u) => matchesUserFilter(u, f) && !(hideDeleted && u.status === 'deleted'))
      const sortValue = {
        created: (u: User) => Date.parse(u.created_at),
        last_login: (u: User) => (u.last_login_at === null ? null : Date.parse(u.last_login_at)),
        expire: (u: User) => {
          const end = current(u)?.current_period_end
          return end ? Date.parse(end) : null
        },
        balance: (u: User) => u.balance,
        invitees: (u: User) => inviteeCount(u.id),
        traffic: (u: User) => current(u)?.traffic_used ?? null,
        paid: (u: User) => paidOf(u),
        // 与 Go 的 OnlineDevices 同口径：名下生效订阅的在线设备相加，没有在线的算 0
        online: (u: User) => u.subs.filter(isLiveSub).reduce((n, s) => n + s.online_devices, 0),
      }[order.key]
      const sorted = sortUsers(hits, sortValue, order.desc)
      const listRow = (u: User) => {
        const ref = u.referrer === null ? undefined : byId(u.referrer)
        return {
          ...row(u),
          referrer: ref ? { id: ref.id, email: ref.email } : null,
          invitee_count: inviteeCount(u.id),
          admin_note: u.admin_note ?? null,
        }
      }
      ctx.send(200, { users: sorted.slice(offset, offset + limit).map(listRow), total: sorted.length })
    },

    'GET /v1/user-groups': (ctx) => {
      ctx.send(200, { groups: GROUPS.map((g) => ({ ...g, users: users.filter((u) => u.group_id === g.id).length, exclusive_pools: exclusivePoolsOf(g.id) })) })
    },

    'GET /v1/users/:id': (ctx) => {
      const u = findUser(ctx)
      if (!u) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      ctx.send(200, detail(u))
    },

    // 风控画像：明文 IP 只在这里；画像由审计与订阅拉取现算，属主是 security.ts（经 setProfileSource 登记）
    'GET /v1/users/:id/profile': (ctx) => {
      const u = findUser(ctx)
      if (!u) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      ctx.send(200, profileSource(u))
    },

    // ---- 写 -----------------------------------------------------------------
    // 启用 / 停用 / 封禁：无幂等；原因选填 ≤500 字（11-10 起，422 带 fields.reason）
    'POST /v1/users/:id/status': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const status = typeof body.status === 'string' ? body.status : ''
      if (!['active', 'suspended', 'banned'].includes(status)) return ctx.fail(400, 'bad_request', '不支持的账号状态')
      if (!optionalReasonOk(body.reason, 500)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '原因最多 500 个字' })
      if (ctx.params.id === ctx.user.userId) return ctx.fail(409, 'conflict', '不能变更自己的账号状态')
      const u = findUser(ctx)
      if (!u) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      u.status = status as User['status']
      ctx.send(200, { ok: true, status })
    },

    // 设新密码：无幂等；不回显新密码
    'POST /v1/users/:id/reset-password': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      // R101：reason 可选，缺省或空串不校验；给了就限 500 字（照旧写进审计）
      if (body.reason !== undefined && (typeof body.reason !== 'string' || [...body.reason.trim()].length > 500)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '原因最多 500 字' })
      if (ctx.params.id === ctx.user.userId) return ctx.fail(400, 'bad_request', '改自己的密码请用「修改密码」，那里会先验证当前密码')
      const problem = passwordProblem(typeof body.new_password === 'string' ? body.new_password : '')
      if (problem) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { password: problem })
      if (!findUser(ctx)) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      ctx.send(200, { ok: true, sessions_revoked: true })
    },

    // 换发订阅链接：path 是订阅 id；R11 不回令牌；原因选填 ≤200 字（11-10 起）
    'POST /v1/subscriptions/:id/rotate': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      if (!optionalReasonOk(body.reason, 200)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '原因最多 200 个字' })
      const owner = users.find((u) => u.subs.some((s) => s.id === ctx.params.id))
      const sub = owner?.subs.find((s) => s.id === ctx.params.id)
      if (!owner || !sub) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      sub.token = `tk${randomUUID().slice(0, 8)}`
      ctx.send(200, { user_email: owner.email, old_revoked: true })
    },

    // 终止订阅：path 是订阅 id；原因选填 ≤200 字（11-10 起）；立即到期（真后端另关续费窗口、吊销链接）
    'POST /v1/subscriptions/:id/terminate': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      if (!optionalReasonOk(body.reason, 200)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '原因最多 200 个字' })
      const owner = users.find((u) => u.subs.some((s) => s.id === ctx.params.id))
      const sub = owner?.subs.find((s) => s.id === ctx.params.id)
      if (!owner || !sub) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      sub.status = 'expired'
      sub.current_period_end = mockDate().toISOString()
      ctx.send(200, { user_email: owner.email, terminated: true })
    },

    // 复制订阅地址：path 是订阅 id；原因选填（≤200 字，没填记缺省说明进审计）；回属主邮箱与地址，是唯一回令牌的接口（真后端另带 Cache-Control: no-store）
    'POST /v1/subscriptions/:id/reveal': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      if (body.reason !== undefined && (typeof body.reason !== 'string' || [...body.reason.trim()].length > 200)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '原因最多 200 个字' })
      }
      const owner = users.find((u) => u.subs.some((s) => s.id === ctx.params.id))
      const sub = owner?.subs.find((s) => s.id === ctx.params.id)
      if (!owner || !sub) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      ctx.send(200, { user_email: owner.email, url: `https://sub.example.test/s/${sub.token}`, import_open_until: null })
    },

    // 人工调账：幂等 admin_user_balance_adjust
    'POST /v1/users/:id/balance': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('admin_user_balance_adjust', () => {
        const amount = typeof body.amount === 'number' && Number.isInteger(body.amount) ? body.amount : 0
        if (amount === 0) return { status: 422, body: envelope('validation_failed', '调整金额不能为 0') }
        if (!reasonOk(body.reason)) return { status: 422, body: envelope('validation_failed', '请求参数校验未通过', { reason: '调整原因至少 5 个字' }) }
        const u = findUser(ctx)
        if (!u) return { status: 404, body: envelope('not_found', '资源不存在或无权访问') }
        // 照 Go ledger AdjustBalance：已注销账号只拒加钱，扣减照常
        if (amount > 0 && u.status === 'deleted') return { status: 409, body: envelope('conflict', '账号已注销') }
        if (u.balance + amount < 0) return { status: 409, body: envelope('conflict', '余额不足，无法扣减') }
        recordAdjust(u, ledgerDeps, amount, String(body.reason))
        u.balance += amount
        return { status: 200, body: { balance: u.balance } }
      })
    },

    // 分配用户组：无幂等；空串移出分组；不存在 422 无 fields；
    // 目标组停用且用户不在其中回 409，已在组内再提交幂等 200
    'POST /v1/users/:id/group': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const groupId = typeof body.group_id === 'string' ? body.group_id : ''
      const u = findUser(ctx)
      const target = groupId ? GROUPS.find((g) => g.id === groupId) : undefined
      if (!u || (groupId && !target)) return ctx.fail(422, 'validation_failed', '用户或分组不存在')
      if (target && target.status === 'disabled' && u.group_id !== groupId) {
        return ctx.fail(409, 'conflict', '这个分组已停用，不能再加入新成员')
      }
      u.group_id = groupId || null
      ctx.send(200, { ok: true })
    },

    // 运营类：用户组增删改、批量运营、设备策略、流量重置（users-ops.ts）
    ...opsRoutes({ users, groups: GROUPS, current, matches: matchesUserFilter, effectiveLimit, exclusivePools: exclusivePoolsOf }),
    // 后台改邮箱 / 显示名与备注 / 邀请人、注销（users-edit.ts）；改单份订阅的流量上限（users-sub-edit.ts）
    ...editRoutes({ users }),
    ...subEditRoutes({ users }),
    // 「调整」表单：逐项交给 users-sub-edit.ts 的内部步骤与上面的备注、上限路由，失败整笔还原（users-adjust.ts）
    ...adjustRoutes({ users, route: (key) => users_.routes![key]!, steps: subEditSteps({ users }) }),
    // 余额流水（只读，users-ledger.ts）
    ...ledgerRoutes(ledgerDeps),
    // 邀请与佣金（只读，users-referral.ts）
    ...referralRoutes({ users, ordersOf: (u) => (orderSource ? orderSource(u.id) : seedOrders(u).map(listView)) }),
    // 节点访问日汇总（只读，users-node-access.ts）
    ...nodeAccessRoutes({ users }),
    // 订阅拉取记录（只读，users-sub-fetches.ts）
    ...subFetchRoutes({ users }),
    // 订阅流量历史（只读，users-traffic.ts）
    ...trafficRoutes({ users }),
    // 操作时间线（只读，users-timeline.ts）
    ...userTimelineRoutes({ users }),
  },
}

export { users_ as users }
