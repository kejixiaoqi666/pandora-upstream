import { randomUUID } from 'node:crypto'
import type { Json, MockResult } from '../types.ts'
import { activeNodesInPool, pools } from './nodes-infra.ts'
import { activeSubscriptions, GROUPS, PLAN_IDS } from './users.ts'
import { mockNow } from '../clock.ts'

// ---------------------------------------------------------------------------
// 工具与通用常量
// ---------------------------------------------------------------------------
const DAY = 86_400_000

export const GiB = 1024 ** 3

export const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

const iso = (msAgo: number) => new Date(mockNow() - msAgo).toISOString()

export const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({
  status,
  body: { error: { code, message, ...(fields ? { fields } : {}) } },
})

export const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)

export const NOT_FOUND = err(404, 'not_found', '资源不存在或无权访问')

export const stale = (current: number, kind = '套餐') =>
  err(409, 'conflict', `${kind}已被其他管理员修改，请刷新后重试`, { row_version: `current=${current}` })

export const isInt = (v: unknown): v is number => typeof v === 'number' && Number.isInteger(v)

export const str = (v: unknown) => (typeof v === 'string' ? v : '')

/** 与后端 DisallowUnknownFields 一致：多一个字段就 400 */
export function unknownField(body: Json, allowed: readonly string[]): MockResult | null {
  const extra = Object.keys(body).find((k) => !allowed.includes(k))
  return extra ? err(400, 'bad_request', `请求体包含未知字段 "${extra}"`) : null
}

const poolId = (code: string) => pools.find((p) => p.code === code)?.id ?? randomUUID()

export const livePool = (id: string) => pools.some((p) => p.id === id && p.status !== 'disabled')

// ---------------------------------------------------------------------------
// 存储类型
// ---------------------------------------------------------------------------
export interface Version {
  id: string
  version: number
  status: 'draft' | 'published'
  published_at: string | null
  traffic_bytes: number | null
  max_devices: number | null
  max_conns: number | null
  throttle_kbps: number | null
  created_by_email: string | null
  created_at: string
}

export interface Price {
  id: string
  billing_interval: 'month' | 'year' | 'one_time'
  interval_count: number
  unit_amount: number // 整数分
  validity_days: number | null
  status: 'active' | 'archived'
  created_at: string
}

export interface Plan {
  id: string
  row_version: number
  code: string
  name: string
  description: string | null
  kind: 'subscription' | 'one_time'
  traffic_reset: 'cycle' | 'month'
  status: 'draft' | 'active'
  visibility: 'public' | 'authenticated' | 'group' | 'hidden'
  visible_group_ids: string[]
  allow_new_purchase: boolean
  allow_renewal: boolean
  allow_upgrade: boolean
  recommended: boolean
  reset_price: number | null
  reset_limit: number | null
  boosts: Array<{ traffic_bytes: number; price: number }>
  current_version_id: string | null
  pool_ids: string[]
  versions: Version[] // version 降序
  prices: Price[] // created_at 降序
  created_at: string
}

// ---------------------------------------------------------------------------
// 辅助导出
// ---------------------------------------------------------------------------
export const find = (id: string) => plans.find((p) => p.id === id)

export const currentOf = (p: Plan) => p.versions.find((v) => v.id === p.current_version_id)

export const draftOf = (p: Plan) => p.versions.find((v) => v.status === 'draft')

export const trafficOf = (v: Version | undefined): number | null => v?.traffic_bytes ?? null

// ---------------------------------------------------------------------------
// 种子数据
// ---------------------------------------------------------------------------
function seedPrice(
  interval: 'month' | 'year' | 'one_time',
  count: number,
  amount: number,
  daysAgo: number,
  over: Partial<Price> = {},
): Price {
  return {
    id: randomUUID(),
    billing_interval: interval,
    interval_count: count,
    unit_amount: amount,
    validity_days: null,
    status: 'active',
    created_at: iso(daysAgo * DAY),
    ...over,
  }
}

export const plans: Plan[] = [
  // 0: 标准版 standard
  {
    id: PLAN_IDS[0]!,
    row_version: 5,
    code: 'standard',
    name: '标准版',
    description: '日常浏览与流媒体，适合个人单设备到三设备。',
    kind: 'subscription',
    traffic_reset: 'cycle',
    status: 'active',
    visibility: 'public',
    visible_group_ids: [],
    allow_new_purchase: true,
    allow_renewal: true,
    allow_upgrade: true,
    recommended: true,
    reset_price: 1000,
    reset_limit: 2,
    boosts: [
      { traffic_bytes: 10 * 1024 ** 3, price: 800 },
      { traffic_bytes: 50 * 1024 ** 3, price: 3000 },
    ],
    current_version_id: '9c0e1a2b-4444-4b00-8000-000000000102',
    pool_ids: [poolId('global')],
    versions: [
      {
        id: '9c0e1a2b-4444-4b00-8000-000000000102',
        version: 2,
        status: 'published',
        published_at: iso(55 * DAY),
        traffic_bytes: 200 * GiB,
        max_devices: 3,
        max_conns: null,
        throttle_kbps: null,
        created_by_email: 'ops@example.test',
        created_at: iso(57 * DAY),
      },
      {
        id: '9c0e1a2b-4444-4b00-8000-000000000101',
        version: 1,
        status: 'published',
        published_at: iso(200 * DAY),
        traffic_bytes: 150 * GiB,
        max_devices: 3,
        max_conns: null,
        throttle_kbps: 5000,
        created_by_email: 'ops@example.test',
        created_at: iso(202 * DAY),
      },
    ],
    prices: [
      seedPrice('year', 1, 25800, 50),
      seedPrice('month', 3, 6900, 55),
      seedPrice('month', 1, 2500, 60),
      seedPrice('month', 1, 2000, 300, { status: 'archived' }),
    ],
    created_at: iso(400 * DAY),
  },
  // 1: 专业版 pro
  {
    id: PLAN_IDS[1]!,
    row_version: 5,
    code: 'pro',
    name: '专业版',
    description: '高流量与低延迟权限组，包含亚太精选与全部权限组。',
    kind: 'subscription',
    traffic_reset: 'month',
    status: 'active',
    visibility: 'public',
    visible_group_ids: [],
    allow_new_purchase: true,
    allow_renewal: true,
    allow_upgrade: true,
    recommended: false,
    reset_price: 1800,
    reset_limit: null,
    boosts: [],
    current_version_id: '9c0e1a2b-4444-4b00-8000-000000000202',
    pool_ids: [poolId('asia'), poolId('global')],
    versions: [
      {
        id: '9c0e1a2b-4444-4b00-8000-000000000203',
        version: 3,
        status: 'draft',
        published_at: null,
        traffic_bytes: 600 * GiB,
        max_devices: 5,
        max_conns: 48,
        throttle_kbps: 300_000,
        created_by_email: 'zhou.min@example.test',
        created_at: iso(1 * DAY),
      },
      {
        id: '9c0e1a2b-4444-4b00-8000-000000000202',
        version: 2,
        status: 'published',
        published_at: iso(100 * DAY),
        traffic_bytes: 500 * GiB,
        max_devices: 5,
        max_conns: 64,
        throttle_kbps: 300_000,
        created_by_email: 'ops@example.test',
        created_at: iso(102 * DAY),
      },
      {
        id: '9c0e1a2b-4444-4b00-8000-000000000201',
        version: 1,
        status: 'published',
        published_at: iso(260 * DAY),
        traffic_bytes: 400 * GiB,
        max_devices: 5,
        max_conns: null,
        throttle_kbps: null,
        created_by_email: 'ops@example.test',
        created_at: iso(262 * DAY),
      },
    ],
    prices: [
      seedPrice('year', 1, 45000, 110),
      seedPrice('month', 1, 4500, 120),
    ],
    created_at: iso(400 * DAY),
  },
  // 2: 家庭版 family
  {
    id: PLAN_IDS[2]!,
    row_version: 5,
    code: 'family',
    name: '家庭版',
    description: '多设备共享，适合家庭与小团队。',
    kind: 'subscription',
    traffic_reset: 'cycle',
    status: 'active',
    visibility: 'public',
    visible_group_ids: [],
    allow_new_purchase: false,
    allow_renewal: true,
    allow_upgrade: true,
    recommended: false,
    reset_price: null,
    reset_limit: null,
    boosts: [],
    current_version_id: '9c0e1a2b-4444-4b00-8000-000000000301',
    pool_ids: [poolId('global')],
    versions: [
      {
        id: '9c0e1a2b-4444-4b00-8000-000000000301',
        version: 1,
        status: 'published',
        published_at: iso(140 * DAY),
        traffic_bytes: 1000 * GiB,
        max_devices: 8,
        max_conns: null,
        throttle_kbps: null,
        created_by_email: 'ops@example.test',
        created_at: iso(142 * DAY),
      },
    ],
    prices: [seedPrice('month', 1, 6800, 140)],
    created_at: iso(400 * DAY),
  },
  // 3: 体验版 trial
  {
    id: PLAN_IDS[3]!,
    row_version: 5,
    code: 'trial',
    name: '体验版',
    description: '新用户体验。',
    kind: 'one_time',
    traffic_reset: 'cycle',
    status: 'active',
    visibility: 'hidden',
    visible_group_ids: [],
    allow_new_purchase: false,
    allow_renewal: false,
    allow_upgrade: true,
    recommended: false,
    reset_price: null,
    reset_limit: null,
    boosts: [],
    current_version_id: '9c0e1a2b-4444-4b00-8000-000000000401',
    pool_ids: [poolId('global')],
    versions: [
      {
        id: '9c0e1a2b-4444-4b00-8000-000000000401',
        version: 1,
        status: 'published',
        published_at: iso(320 * DAY),
        traffic_bytes: 20 * GiB,
        max_devices: 1,
        max_conns: null,
        throttle_kbps: null,
        created_by_email: 'ops@example.test',
        created_at: iso(322 * DAY),
      },
    ],
    prices: [
      seedPrice('one_time', 1, 0, 320, { validity_days: 7 }),
    ],
    created_at: iso(400 * DAY),
  },
  // 4: 企业专线 enterprise-line
  {
    id: '9c0e1a2b-3333-4b00-8000-000000000005',
    row_version: 5,
    code: 'enterprise-line',
    name: '企业专线',
    description: '对公结算，专属权限组与 SLA。',
    kind: 'subscription',
    traffic_reset: 'cycle',
    status: 'draft',
    visibility: 'group',
    visible_group_ids: [GROUPS[1]!.id],
    allow_new_purchase: true,
    allow_renewal: true,
    allow_upgrade: true,
    recommended: false,
    reset_price: null,
    reset_limit: null,
    boosts: [],
    current_version_id: null,
    pool_ids: [poolId('enterprise')],
    versions: [
      {
        id: '9c0e1a2b-4444-4b00-8000-000000000501',
        version: 1,
        status: 'draft',
        published_at: null,
        traffic_bytes: 2000 * GiB,
        max_devices: 20,
        max_conns: null,
        throttle_kbps: null,
        created_by_email: 'ops@example.test',
        created_at: iso(3 * DAY),
      },
    ],
    prices: [seedPrice('month', 1, 199900, 3)],
    created_at: iso(400 * DAY),
  },
  // 5: 年度买断 annual-once
  {
    id: '9c0e1a2b-3333-4b00-8000-000000000006',
    row_version: 5,
    code: 'annual-once',
    name: '年度买断',
    description: '一年有效，大流量总额度。',
    kind: 'one_time',
    traffic_reset: 'cycle',
    status: 'active',
    visibility: 'public',
    visible_group_ids: [],
    allow_new_purchase: true,
    allow_renewal: false,
    allow_upgrade: true,
    recommended: false,
    reset_price: null,
    reset_limit: null,
    boosts: [],
    current_version_id: '9c0e1a2b-4444-4b00-8000-000000000601',
    pool_ids: [poolId('asia'), poolId('global')],
    versions: [
      {
        id: '9c0e1a2b-4444-4b00-8000-000000000601',
        version: 1,
        status: 'published',
        published_at: iso(20 * DAY),
        traffic_bytes: 1200 * GiB,
        max_devices: 3,
        max_conns: null,
        throttle_kbps: null,
        created_by_email: 'ops@example.test',
        created_at: iso(21 * DAY),
      },
    ],
    prices: [
      seedPrice('one_time', 1, 19900, 20, { validity_days: 365 }),
    ],
    created_at: iso(400 * DAY),
  },
]

// ---------------------------------------------------------------------------
// DTO 转换（严格对齐 Go 结构体字段）
// ---------------------------------------------------------------------------
export function priceRow(p: Price) {
  return {
    id: p.id,
    billing_interval: p.billing_interval,
    interval_count: p.interval_count,
    unit_amount: p.unit_amount,
    validity_days: p.validity_days,
    status: p.status,
    created_at: p.created_at,
  }
}

const tierOrderKey = (p: Price): number => {
  if (p.billing_interval === 'month' && p.interval_count === 1) return 1
  if (p.billing_interval === 'month' && p.interval_count === 3) return 2
  if (p.billing_interval === 'month' && p.interval_count === 6) return 3
  if (p.billing_interval === 'year' && p.interval_count === 1) return 4
  if (p.billing_interval === 'year' && p.interval_count === 2) return 4.5
  if (p.billing_interval === 'year' && p.interval_count === 3) return 4.6
  if (p.billing_interval === 'one_time' && p.interval_count === 1) return 5
  return 99
}

export function versionRow(v: Version) {
  return {
    id: v.id,
    version: v.version,
    status: v.status,
    published_at: v.published_at,
    traffic_bytes: v.traffic_bytes,
    max_devices: v.max_devices,
    max_conns: v.max_conns,
    throttle_kbps: v.throttle_kbps,
    created_by_email: v.created_by_email,
    created_at: v.created_at,
  }
}

export function listRow(p: Plan) {
  const cur = currentOf(p)
  const draft = draftOf(p)
  const usageVersion = cur ?? draft

  // prices 只给在售的、按 (month,1) (month,3) (month,6) (year,1) (one_time,1) 排
  const activePrices = p.prices
    .filter((x) => x.status === 'active')
    .sort((a, b) => tierOrderKey(a) - tierOrderKey(b))
    .map(priceRow)

  const activeSubs = activeSubscriptions(p.id)
  const nodeCount = p.pool_ids.reduce((n, pid) => n + activeNodesInPool(pid), 0)

  return {
    id: p.id,
    row_version: p.row_version,
    code: p.code,
    name: p.name,
    description: p.description,
    kind: p.kind,
    traffic_reset: p.traffic_reset,
    status: p.status,
    visibility: p.visibility,
    recommended: p.recommended,
    allow_new_purchase: p.allow_new_purchase,
    allow_renewal: p.allow_renewal,
    prices: activePrices,
    traffic_bytes: usageVersion?.traffic_bytes ?? null,
    max_devices: usageVersion?.max_devices ?? null,
    max_conns: usageVersion?.max_conns ?? null,
    throttle_kbps: usageVersion?.throttle_kbps ?? null,
    version: cur?.version ?? null,
    draft_version: draft?.version ?? null,
    draft_version_id: draft?.id ?? null,
    pool_ids: p.pool_ids,
    reset: p.reset_price !== null ? { price: p.reset_price, limit: p.reset_limit } : null,
    boosts: [...p.boosts].sort((a, b) => a.traffic_bytes - b.traffic_bytes),
    active_subscriptions: activeSubs,
    node_count: nodeCount,
  }
}

export function detail(p: Plan) {
  const row = listRow(p)
  // 详情里 prices 换成全部价格、created_at 降序
  const allPrices = [...p.prices]
    .sort((a, b) => b.created_at.localeCompare(a.created_at))
    .map(priceRow)

  const allVersions = [...p.versions]
    .sort((a, b) => b.version - a.version)
    .map(versionRow)

  return {
    ...row,
    prices: allPrices,
    visible_group_ids: p.visible_group_ids,
    allow_upgrade: p.allow_upgrade,
    versions: allVersions,
  }
}
