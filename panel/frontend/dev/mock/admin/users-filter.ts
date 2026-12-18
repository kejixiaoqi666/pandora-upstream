// GET /v1/users 的 filter 参数（JSON）：解析、校验与身份类条件的匹配。
// 键名、取值范围、422 的 fields 键与中文文案照 Go identity/handler/users_filter.go 与 service/admin_filter.go 写。
import type { User } from './users.ts'

export interface MockUserFilter {
  q: string
  status: string[]
  group_id: string
  sub_state: string
  email_verified?: boolean
  email_domain: string
  created_from?: number
  created_to?: number
  last_login_from?: number
  last_login_to?: number
  never_logged_in?: boolean
  has_referrer?: boolean
  referrer: string
  invitees_min: number
  has_note?: boolean
  note: string
  plan_id: string
  expire_from?: number
  expire_to?: number
  trial?: boolean
  /** 余额区间，整数分 */
  balance_min?: number
  balance_max?: number
  /** 当前订阅主流量配额行已用字节的闭区间；已用占上限的百分比下限 */
  traffic_used_min?: number
  traffic_used_max?: number
  traffic_pct_min?: number
  /** 累计付款闭区间，整数分 */
  paid_min?: number
  paid_max?: number
}

const KEYS = [
  'q', 'status', 'group_id', 'sub_state', 'email_verified', 'email_domain', 'created_from', 'created_to',
  'last_login_from', 'last_login_to', 'never_logged_in', 'has_referrer', 'referrer', 'invitees_min', 'has_note', 'note',
  'plan_id', 'expire_from', 'expire_to', 'trial', 'balance_min', 'balance_max',
  'traffic_used_min', 'traffic_used_max', 'traffic_pct_min', 'paid_min', 'paid_max',
] as const
const INT_KEYS = ['invitees_min', 'balance_min', 'balance_max', 'traffic_used_min', 'traffic_used_max', 'traffic_pct_min', 'paid_min', 'paid_max'] as const
const TRAFFIC_MAX = 2 ** 50
const PCT_MAX = 1000
const TIME_KEYS = ['created_from', 'created_to', 'last_login_from', 'last_login_to', 'expire_from', 'expire_to'] as const
const BOOL_KEYS = ['email_verified', 'never_logged_in', 'has_referrer', 'has_note', 'trial'] as const
const STRING_KEYS = ['q', 'group_id', 'sub_state', 'email_domain', 'referrer', 'note', 'plan_id'] as const
const USER_STATUSES = ['active', 'suspended', 'banned', 'deleted']
const RFC3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/
const TEXT_MAX = 200

export type ParsedFilter = { ok: true; filter: MockUserFilter } | { ok: false; fields: Record<string, string> }

export function parseUsersFilter(raw: string): ParsedFilter {
  const bad = { ok: false as const, fields: { filter: '筛选条件格式不正确' } }
  let obj: Record<string, unknown> = {}
  if (raw !== '') {
    let parsed: unknown
    try {
      parsed = JSON.parse(raw)
    } catch {
      return bad
    }
    if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) return bad
    obj = parsed as Record<string, unknown>
  }
  // Go 用 DisallowUnknownFields，并按类型解码：多余的键、类型不对都是同一句话
  for (const [k, v] of Object.entries(obj)) {
    if (!(KEYS as readonly string[]).includes(k)) return bad
    if ((STRING_KEYS as readonly string[]).includes(k) || (TIME_KEYS as readonly string[]).includes(k)) {
      if (typeof v !== 'string') return bad
    } else if ((BOOL_KEYS as readonly string[]).includes(k)) {
      if (typeof v !== 'boolean') return bad
    } else if ((INT_KEYS as readonly string[]).includes(k)) {
      if (typeof v !== 'number' || !Number.isInteger(v)) return bad
    } else if (k === 'status') {
      if (!Array.isArray(v) || v.some((s) => typeof s !== 'string')) return bad
    }
  }
  const str = (k: string) => (typeof obj[k] === 'string' ? (obj[k] as string) : '')
  const bool = (k: string) => (typeof obj[k] === 'boolean' ? (obj[k] as boolean) : undefined)
  const fields: Record<string, string> = {}

  const group = str('group_id')
  if (group && group !== 'none' && !/^[0-9a-f-]{36}$/i.test(group)) fields.group_id = '用户组必须是 uuid 或 none'
  const plan = str('plan_id')
  if (plan && !/^[0-9a-f-]{36}$/i.test(plan)) fields.plan_id = '套餐必须是 uuid'
  const times: Partial<Record<(typeof TIME_KEYS)[number], number>> = {}
  for (const k of TIME_KEYS) {
    const v = str(k)
    if (!v) continue
    const ms = RFC3339.test(v) ? Date.parse(v) : Number.NaN
    if (Number.isNaN(ms)) fields[k] = '时间格式不正确'
    else times[k] = ms
  }
  if (Object.keys(fields).length) return { ok: false, fields }

  const status = (obj.status as string[] | undefined) ?? []
  if (status.some((s) => !USER_STATUSES.includes(s))) fields.status = '状态只能是 active、suspended、banned、deleted'
  const subState = str('sub_state')
  if (subState && !['active', 'expired', 'none'].includes(subState)) fields.sub_state = '订阅状态只能是 active、expired 或 none'
  for (const k of ['q', 'referrer', 'note'] as const) {
    if ([...str(k).trim()].length > TEXT_MAX) fields[k] = '最多 200 字'
  }
  if (times.created_from !== undefined && times.created_to !== undefined && times.created_from >= times.created_to) fields.created_to = '结束时间要晚于开始时间'
  if (times.last_login_from !== undefined && times.last_login_to !== undefined && times.last_login_from >= times.last_login_to) fields.last_login_to = '结束时间要晚于开始时间'
  const never = bool('never_logged_in')
  if (never && (times.last_login_from !== undefined || times.last_login_to !== undefined)) fields.never_logged_in = '从没登录过的用户没有最近登录时间，不能再限定登录时间'
  const hasRef = bool('has_referrer')
  if (hasRef === false && str('referrer').trim()) fields.referrer = '选了「没有邀请人」就不能再按邀请人筛'
  const hasNote = bool('has_note')
  if (hasNote === false && str('note').trim()) fields.note = '选了「没有备注」就不能再按备注内容筛'
  const domain = str('email_domain').trim().replace(/^@/, '').toLowerCase()
  if (domain && (domain.length > 253 || !/^[a-z0-9.-]+$/.test(domain))) fields.email_domain = '邮箱域名只能含字母、数字、点和短横线，最长 253 个字符'
  const min = typeof obj.invitees_min === 'number' ? obj.invitees_min : 0
  if (min < 0 || min > 1_000_000) fields.invitees_min = '邀请人数只能是 1–1000000'
  if (times.expire_from !== undefined && times.expire_to !== undefined && times.expire_from >= times.expire_to) fields.expire_to = '结束时间要晚于开始时间'
  if (subState === 'none' && (plan || times.expire_from !== undefined || times.expire_to !== undefined)) fields.sub_state = '选了「没有订阅」就不能再按套餐或到期时间筛'
  const balMin = typeof obj.balance_min === 'number' ? obj.balance_min : undefined
  const balMax = typeof obj.balance_max === 'number' ? obj.balance_max : undefined
  if (balMin !== undefined && balMin < 0) fields.balance_min = '余额不会是负数'
  if (balMax !== undefined && balMax < 0) fields.balance_max = '余额不会是负数'
  if (balMin !== undefined && balMax !== undefined && balMin > balMax) fields.balance_max = '上限不能小于下限'
  const num = (k: string) => (typeof obj[k] === 'number' ? (obj[k] as number) : undefined)
  const usedMin = num('traffic_used_min')
  const usedMax = num('traffic_used_max')
  const pctMin = num('traffic_pct_min')
  for (const [k, v] of [['traffic_used_min', usedMin], ['traffic_used_max', usedMax]] as const) {
    if (v !== undefined && v < 0) fields[k] = '已用流量不会是负数'
    else if (v !== undefined && v > TRAFFIC_MAX) fields[k] = '数值太大'
  }
  if (usedMin !== undefined && usedMax !== undefined && usedMin > usedMax) fields.traffic_used_max = '上限不能小于下限'
  if (pctMin !== undefined && (pctMin < 1 || pctMin > PCT_MAX)) fields.traffic_pct_min = '已用比例只能是 1–1000'
  const paidMin = num('paid_min')
  const paidMax = num('paid_max')
  if (paidMin !== undefined && paidMin < 0) fields.paid_min = '累计付款不会是负数'
  if (paidMax !== undefined && paidMax < 0) fields.paid_max = '累计付款不会是负数'
  if (paidMin !== undefined && paidMax !== undefined && paidMin > paidMax) fields.paid_max = '上限不能小于下限'
  if (Object.keys(fields).length) return { ok: false, fields }

  return {
    ok: true,
    filter: {
      q: str('q').trim(),
      status,
      group_id: group,
      sub_state: subState,
      email_verified: bool('email_verified'),
      email_domain: domain,
      created_from: times.created_from,
      created_to: times.created_to,
      last_login_from: times.last_login_from,
      last_login_to: times.last_login_to,
      never_logged_in: never,
      has_referrer: hasRef,
      referrer: str('referrer').trim().toLowerCase(),
      invitees_min: min,
      has_note: hasNote,
      note: str('note').trim().toLowerCase(),
      plan_id: plan.toLowerCase(),
      expire_from: times.expire_from,
      expire_to: times.expire_to,
      trial: bool('trial'),
      balance_min: balMin,
      balance_max: balMax,
      traffic_used_min: usedMin,
      traffic_used_max: usedMax,
      traffic_pct_min: pctMin,
      paid_min: paidMin,
      paid_max: paidMax,
    },
  }
}

/** 订阅与余额类条件是否都满足（对应 Go 里经 subscription、ledger 端口圈人的几项）；cur 是用户的当前订阅 */
export function matchesSubMoney(u: User, f: MockUserFilter, cur: { plan_id: string; current_period_end: string | null } | undefined): boolean {
  if (f.plan_id && cur?.plan_id.toLowerCase() !== f.plan_id) return false
  if (f.expire_from !== undefined || f.expire_to !== undefined) {
    const end = cur?.current_period_end ? Date.parse(cur.current_period_end) : Number.NaN
    if (Number.isNaN(end)) return false
    if (f.expire_from !== undefined && end < f.expire_from) return false
    if (f.expire_to !== undefined && end >= f.expire_to) return false
  }
  if (f.trial !== undefined && u.subs.some((s) => s.trial === true) !== f.trial) return false
  if (f.balance_min !== undefined && u.balance < f.balance_min) return false
  if (f.balance_max !== undefined && u.balance > f.balance_max) return false
  return true
}

/** 流量与累计付款条件是否都满足（对应 Go 里经 subscription、order 端口圈人的几项）：cur 是用户的当前订阅，paid 是累计付款（整数分） */
export function matchesTrafficPaid(f: MockUserFilter, cur: { traffic_used: number; traffic_limit: number | null } | undefined, paid: number): boolean {
  if (f.traffic_used_min !== undefined || f.traffic_used_max !== undefined || f.traffic_pct_min !== undefined) {
    if (!cur) return false // 没有订阅的人不满足任何流量条件
    if (f.traffic_used_min !== undefined && cur.traffic_used < f.traffic_used_min) return false
    if (f.traffic_used_max !== undefined && cur.traffic_used > f.traffic_used_max) return false
    // 不限量不满足比例条件；上限为 0 的算已用满
    if (f.traffic_pct_min !== undefined && (cur.traffic_limit === null || cur.traffic_used * 100 < cur.traffic_limit * f.traffic_pct_min)) return false
  }
  if (f.paid_min !== undefined && paid < f.paid_min) return false
  if (f.paid_max !== undefined && paid > f.paid_max) return false
  return true
}

export const USER_SORT_KEYS = ['created', 'last_login', 'expire', 'balance', 'invitees', 'traffic', 'paid', 'online'] as const
export type UserSortKey = (typeof USER_SORT_KEYS)[number]

/** sort、dir 两个查询参数：不合法回 422，字段键照 Go（sort 在 service 校验，dir 在绑定处） */
export function parseUserSort(sort: string, dir: string): { ok: true; key: UserSortKey; desc: boolean } | { ok: false; fields: Record<string, string> } {
  if (dir !== '' && dir !== 'asc' && dir !== 'desc') return { ok: false, fields: { dir: '排序方向只能是 asc 或 desc' } }
  if (sort !== '' && !(USER_SORT_KEYS as readonly string[]).includes(sort)) {
    return { ok: false, fields: { sort: '排序只能按注册时间、最近登录、到期时间、余额、邀请人数、已用流量、累计付款或在线设备' } }
  }
  return { ok: true, key: (sort || 'created') as UserSortKey, desc: dir !== 'asc' }
}

/** 并列保持注册时间倒序；没有值（没登录过、没订阅）的永远排最后，不论升降 */
export function sortUsers<T extends { created_at: string }>(rows: T[], value: (u: T) => number | null, desc: boolean): T[] {
  return [...rows].sort((a, b) => {
    const [x, y] = [value(a), value(b)]
    if (x === null || y === null) return x === y ? b.created_at.localeCompare(a.created_at) : x === null ? 1 : -1
    return (desc ? y - x : x - y) || b.created_at.localeCompare(a.created_at)
  })
}

/** 身份类条件是否都满足（搜索词、状态、用户组、订阅态由列表接口自己判） */
export function matchesIdentity(u: User, f: MockUserFilter, inviteeCount: (id: string) => number, byId: (id: string) => User | undefined): boolean {
  if (f.email_verified !== undefined && u.email_verified !== f.email_verified) return false
  if (f.email_domain && u.email.split('@')[1]?.toLowerCase() !== f.email_domain) return false
  const created = Date.parse(u.created_at)
  if (f.created_from !== undefined && created < f.created_from) return false
  if (f.created_to !== undefined && created >= f.created_to) return false
  const login = u.last_login_at === null ? null : Date.parse(u.last_login_at)
  if (f.last_login_from !== undefined && (login === null || login < f.last_login_from)) return false
  if (f.last_login_to !== undefined && (login === null || login >= f.last_login_to)) return false
  if (f.never_logged_in !== undefined && (login === null) !== f.never_logged_in) return false
  if (f.has_referrer !== undefined && (u.referrer !== null) !== f.has_referrer) return false
  if (f.referrer) {
    const ref = u.referrer === null ? undefined : byId(u.referrer)
    if (!ref || !(ref.email.toLowerCase().includes(f.referrer) || ref.id.toLowerCase() === f.referrer)) return false
  }
  if (f.invitees_min > 0 && inviteeCount(u.id) < f.invitees_min) return false
  const note = (u.admin_note ?? '').trim()
  if (f.has_note !== undefined && (note !== '') !== f.has_note) return false
  if (f.note && !(u.admin_note ?? '').toLowerCase().includes(f.note)) return false
  return true
}
