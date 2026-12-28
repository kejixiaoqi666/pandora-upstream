import { formatMbps, formatMoney } from '../../../core/format'
import type { PlanDetail, PlanRow, PriceRow } from './queries'
import { priceChips } from './list-actions'
import { parseAmount, parseOptionalInt, TIERS } from './logic'
import { planListView } from './list-actions'
import type { CreateForm } from './form'

// ---------------------------------------------------------------------------
// 用户端卡片预览：新建时边填边看、详情页右栏看现状。写套餐的人最想知道的是「用户会看到什么」。
// 只做文字版的大致样子（名称、说明、一句话价格、各周期价、额度；权限组是内部的权限组名，不给用户看，不放进预览），不照搬用户端像素。
// ---------------------------------------------------------------------------
export interface PlanPreviewData {
  /** 名称；还没填时是占位文字，titleEmpty 为 true 界面画成灰色 */
  title: string
  titleEmpty: boolean
  description: string
  /** 一句话价格：订阅取最短的在售周期，一次性写价格与有效期 */
  headline: string
  /** 各周期价格小标签 */
  cycles: string[]
  /** 额度几行 */
  facts: string[]
  recommended: boolean
}

interface PreviewInput {
  kind: PlanRow['kind']
  name: string
  description: string
  recommended: boolean
  prices: readonly PriceRow[]
  reset: PlanRow['reset']
  /** 额度那一行，直接用列表同一份文案 */
  quota: string
  maxDevices: number | null
  throttleKbps: number | null
}

function facts(i: PreviewInput): string[] {
  const out = [i.quota]
  out.push(i.maxDevices === null ? '设备数不限' : `${i.maxDevices} 台设备同时在线`)
  out.push(i.throttleKbps === null ? '不限速' : `限速 ${formatMbps(i.throttleKbps)}`)
  if (i.reset) out.push(`可付费重置已用流量（${formatMoney(i.reset.price)} / 次）`)
  return out
}

function headline(i: PreviewInput): string {
  const live = i.prices.filter((p) => p.status === 'active')
  if (live.length === 0) return '价格待定'
  if (i.kind === 'one_time') {
    const once = live.find((p) => p.billing_interval === 'one_time') ?? live[0]!
    return `${formatMoney(once.unit_amount)} 一次性${once.validity_days === null ? ' · 永久有效' : ` · 有效 ${once.validity_days} 天`}`
  }
  // 取最短的在售周期（月、季、半年、年的顺序）
  const first = TIERS.map((t) => live.find((p) => p.billing_interval === t.interval && p.interval_count === t.count)).find((p) => p !== undefined) ?? live[0]!
  return `${formatMoney(first.unit_amount)} / ${first.billing_interval === 'year' ? '年' : first.interval_count === 1 ? '月' : `${first.interval_count} 个月`}`
}

function build(i: PreviewInput): PlanPreviewData {
  const name = i.name.trim()
  return {
    title: name === '' ? '套餐名称' : name,
    titleEmpty: name === '',
    description: i.description.trim(),
    headline: headline(i),
    cycles: priceChips({ kind: i.kind, prices: [...i.prices], reset: null }).filter((c) => c !== '未定价'),
    facts: facts(i),
    recommended: i.recommended,
  }
}

/** 从详情（或列表行）看现状：用的是当前生效的额度，和列表同一份文案 */
export function previewFromPlan(p: PlanRow | PlanDetail): PlanPreviewData {
  return build({
    kind: p.kind,
    name: p.name,
    description: p.description ?? '',
    recommended: p.recommended,
    prices: p.prices,
    reset: p.reset,
    quota: planListView(p).quota,
    maxDevices: p.max_devices,
    throttleKbps: p.throttle_kbps,
  })
}

/** 从新建表单边填边看：没填或填错的价格档不显示，额度没填写「不限流量」 */
export function previewFromForm(f: CreateForm): PlanPreviewData {
  const prices: PriceRow[] = []
  if (f.kind === 'subscription') {
    for (const t of TIERS) {
      const cents = f.tiers[t.key].trim() === '' ? null : parseAmount(f.tiers[t.key])
      if (cents !== null) prices.push({ id: t.key, billing_interval: t.interval as PriceRow['billing_interval'], interval_count: t.count, unit_amount: cents, validity_days: null, status: 'active', created_at: '' })
    }
  } else {
    const cents = f.amount.trim() === '' ? null : parseAmount(f.amount)
    const days = parseOptionalInt(f.days, 36500)
    if (cents !== null) prices.push({ id: 'once', billing_interval: 'one_time', interval_count: 1, unit_amount: cents, validity_days: typeof days === 'number' ? days : null, status: 'active', created_at: '' })
  }
  const gb = parseOptionalInt(f.gb, 1048576)
  const devices = parseOptionalInt(f.devices, 2147483647)
  const resetCents = f.resetOn ? parseAmount(f.resetPrice) : null
  const traffic = typeof gb === 'number' ? gb * 1024 ** 3 : null
  const reset = f.resetOn && resetCents !== null ? { price: resetCents, limit: null } : null
  const quotaRow = { kind: f.kind, traffic_reset: f.kind === 'subscription' ? f.trafficReset : ('cycle' as const), traffic_bytes: traffic, max_devices: typeof devices === 'number' ? devices : null, reset }
  return build({
    kind: f.kind,
    name: f.name,
    description: f.description,
    recommended: false,
    prices,
    reset,
    quota: planListView({ ...previewRowBase, ...quotaRow }).quota,
    maxDevices: quotaRow.max_devices,
    throttleKbps: null,
  })
}

// planListView 要一整行；预览只用额度那一项，其余补占位
const previewRowBase: Omit<PlanRow, 'kind' | 'traffic_reset' | 'traffic_bytes' | 'max_devices' | 'reset'> = {
  boosts: [],
  id: '',
  row_version: 1,
  code: '',
  name: '',
  description: null,
  status: 'draft',
  visibility: 'public',
  recommended: false,
  allow_new_purchase: true,
  allow_renewal: true,
  prices: [],
  max_conns: null,
  throttle_kbps: null,
  version: null,
  draft_version: null,
  draft_version_id: null,
  pool_ids: [],
  active_subscriptions: 0,
  node_count: 0,
}
