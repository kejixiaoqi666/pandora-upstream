// 套餐页单测共用的夹具：Go 形状的价格、版本、列表行与详情（12-07 从 logic.test.ts 拆出）

import type { PlanDetail, PlanRow, PriceRow, VersionRow } from './schemas'
import { GiB } from './logic'

// ---------------------------------------------------------------------------
// 夹具：虚构数据，给齐 PlanRow / PlanDetail 全部字段
// ---------------------------------------------------------------------------
export const price = (over: Partial<PriceRow> = {}): PriceRow => ({
  id: 'p1',
  billing_interval: 'month',
  interval_count: 1,
  unit_amount: 2500,
  validity_days: null,
  status: 'active',
  created_at: '2026-01-02T12:00:00',
  ...over,
})

export const version = (over: Partial<VersionRow> = {}): VersionRow => ({
  id: 'v1',
  version: 1,
  status: 'published',
  published_at: '2026-01-03T12:00:00',
  traffic_bytes: 10 * GiB,
  max_devices: 3,
  max_conns: null,
  throttle_kbps: null,
  created_by_email: 'admin@example.com',
  created_at: '2026-01-02T12:00:00',
  ...over,
})

export const planRow = (over: Partial<PlanRow> = {}): PlanRow => ({
  id: 'plan-1',
  row_version: 7,
  code: 'standard',
  name: '标准套餐',
  description: null,
  kind: 'subscription',
  traffic_reset: 'cycle',
  status: 'active',
  visibility: 'public',
  recommended: false,
  allow_new_purchase: true,
  allow_renewal: true,
  prices: [price()],
  traffic_bytes: 10 * GiB,
  max_devices: 3,
  max_conns: null,
  throttle_kbps: null,
  version: 1,
  draft_version: null,
  draft_version_id: null,
  pool_ids: ['pool-a'],
  reset: null,
  boosts: [],
  active_subscriptions: 12,
  node_count: 4,
  ...over,
})

export const planDetail = (over: Partial<PlanDetail> = {}): PlanDetail => ({
  ...planRow(),
  visible_group_ids: [],
  allow_new_purchase: true,
  allow_renewal: true,
  allow_upgrade: true,
  versions: [version()],
  ...over,
})
