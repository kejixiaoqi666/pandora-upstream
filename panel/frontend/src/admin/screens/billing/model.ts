import { formatDateTime, formatMoney, relativeTime, trimPercent } from '../../../core/format'
import { periodLabel } from '../plans/model'
import type { PlanRow } from '../plans/schemas'
import { ORDER_STATUS_VIEW, orderCycle, orderKindLabel, orderWhat, parseYuan, REASON_MIN, type Tone } from '../users/model'
import type { PlacementChoice } from './placement'
import type { Adjustment, LateCase, LateKind, LateStatus, ManualCreated, OrderQueried, OrderDetail, OrderRow, OrderStatus, PaymentHistory, Placement, Provider, ProviderTest, PurchaseLimits, SecretInfo } from './schemas'

export { ORDER_STATUS_VIEW, orderCycle, orderKindLabel, orderWhat }

type Fields = Record<string, string>
const chars = (s: string) => [...s.trim()].length
const REASON_MAX = 500
const REFERENCE_MAX = 128

// ===========================================================================
// 订单
// ===========================================================================

/** 状态分段 → 后端多值 status（R63） */
// 侧栏「订单」徽标与仪表盘「超时未支付订单」数的是下单超过 STALE_ORDER_SECONDS 还没付的单（Go StaleOrderAfter）；
// 「超时未支付」这一档就是它们点进来落到的筛选：待支付 + created_at 早于 now − 阈值，数目与徽标相等（问题清单第 13 条）。
export const STALE_ORDER_SECONDS = 1800

export const ORDER_FILTERS = [
  ['all', '全部', ''],
  ['stale', '超时未支付', 'pending_payment'],
  ['pending', '待支付', 'pending_payment'],
  ['paid', '已支付', 'paid,fulfilled'],
  ['cancelled', '已取消', 'cancelled,expired'],
] as const
export type OrderFilter = (typeof ORDER_FILTERS)[number][0]

export function isOrderFilter(v: string | null): v is OrderFilter {
  return ORDER_FILTERS.some(([k]) => k === v)
}

export function filterStatuses(f: OrderFilter): string | undefined {
  return ORDER_FILTERS.find(([k]) => k === f)?.[2] || undefined
}

/** 「超时未支付」筛选要带的 created_at 上界（ISO）：now − 阈值；其余筛选不带 */
export function filterCreatedBefore(f: OrderFilter, now: Date): string | undefined {
  return f === 'stale' ? new Date(now.getTime() - STALE_ORDER_SECONDS * 1000).toISOString() : undefined
}

/** 类型下拉：「全部类型」不带参数；值就是后端的订单种类 */
export const ORDER_KIND_FILTERS = [
  ['all', '全部类型'],
  ['new', '新购'],
  ['renewal', '续费'],
  ['upgrade', '变更套餐'],
  ['stack', '叠加'],
  ['topup', '余额充值'],
  ['traffic_reset', '流量重置'],
  ['node', '节点购买'],
  ['boost', '流量加油包'],
] as const
export type OrderKindFilter = (typeof ORDER_KIND_FILTERS)[number][0]

export function isOrderKindFilter(v: string | null): v is OrderKindFilter {
  return ORDER_KIND_FILTERS.some(([k]) => k === v)
}

/** 列表排序：缺省按创建时间新的在前；可改按金额。地址上只写偏离缺省的部分 */
export type OrderSortKey = 'created' | 'amount'
export interface OrderSort {
  key: OrderSortKey
  dir: 'asc' | 'desc'
}
export const DEFAULT_ORDER_SORT: OrderSort = { key: 'created', dir: 'desc' }

export function parseOrderSort(sort: string | null, dir: string | null): OrderSort {
  const key: OrderSortKey = sort === 'amount' ? 'amount' : 'created'
  return { key, dir: dir === 'asc' ? 'asc' : 'desc' }
}

/** 点表头：同一列翻转方向，换列时金额从大到小、时间从新到旧 */
export function nextOrderSort(cur: OrderSort, key: OrderSortKey): OrderSort {
  return cur.key === key ? { key, dir: cur.dir === 'desc' ? 'asc' : 'desc' } : { key, dir: 'desc' }
}

/** 「套餐」列：充值单没有套餐写「—」；一单多项时提示还有几项 */
export function orderPlanText(o: Pick<OrderRow, 'plan_name' | 'item_count'>): string {
  if (!o.plan_name) return '—'
  return o.item_count > 1 ? `${o.plan_name} 等 ${o.item_count} 项` : o.plan_name
}

const METHOD_LABELS: Readonly<Record<string, string>> = {
  alipay: '支付宝',
  wxpay: '微信支付',
  qqpay: 'QQ 钱包',
  'usdt.binance': 'USDT（BSC）',
  'usdt.polygon': 'USDT（Polygon）',
  'usdt.tron': 'USDT（TRC20）',
  'usdt.solana': 'USDT（Solana）',
  'usdt.ethereum': 'USDT（以太坊）',
  offline: '线下收款',
}

/** 支付方式的中文名；不认识的原样显示 */
export function methodLabel(method: string): string {
  return METHOD_LABELS[method] ?? method
}

/** 渠道名 + 方式：有方式且不是线下时写「渠道 · 方式」，否则只写渠道名 */
export function payChannel(providerName: string, method: string | null | undefined): string {
  if (!method || method === 'offline') return providerName
  return `${providerName} · ${methodLabel(method)}`
}

/** 订单列表渠道格的两行：第一行渠道名，第二行支付方式（没有方式或线下时为空串）；没有渠道时按 channelLabel 写一行 */
export function channelLines(o: Pick<OrderRow, 'provider_name' | 'method' | 'balance_applied' | 'total_amount'>): { name: string; sub: string } {
  if (!o.provider_name) return { name: channelLabel(o), sub: '' }
  return { name: o.provider_name, sub: !o.method || o.method === 'offline' ? '' : methodLabel(o.method) }
}

/**
 * 渠道列：有入账或支付尝试就是渠道名（含支付方式）；否则全额余额支付显示「余额」，人工单显示「人工」（抽屉按
 * manual_reason 传；列表的人工单改在订单号旁挂「人工」标识，R114），其余「—」
 */
export function channelLabel(
  o: Pick<OrderRow, 'provider_name' | 'method' | 'balance_applied' | 'total_amount'>,
  manual = false,
): string {
  if (o.provider_name) return payChannel(o.provider_name, o.method)
  if (o.balance_applied > 0 && o.balance_applied === o.total_amount) return '余额'
  return manual ? '人工' : '—'
}

/** 来源：人工单按 manual_reason 判断（不是 kind），开单人账号删掉后 email 为 null */
function sourceLabel(o: Pick<OrderDetail, 'manual_reason' | 'created_by_email'>): string {
  if (o.manual_reason === null) return '用户端下单'
  return `人工开单 · ${o.created_by_email ?? '已删除的管理员'}`
}

const PENDING: readonly OrderStatus[] = ['pending_payment']

/** 标记已支付：后端只收 pending_payment，且应付大于 0 */
export function canMarkPaid(o: Pick<OrderRow, 'status' | 'payable_amount'>): boolean {
  return o.status === 'pending_payment' && o.payable_amount > 0
}

/**
 * 向渠道查单（PAY-009）：只对发起过支付的未完结订单开放。待支付单没有入账，
 * 列表行的 provider_code 就是最近一次支付尝试的渠道；为空说明从没发起过支付（后端回 409）
 */
export function canQueryChannel(o: Pick<OrderRow, 'status' | 'provider_code'>): boolean {
  return o.status === 'pending_payment' && !!o.provider_code && !isOffline({ code: o.provider_code })
}

/** 查单结果的一句话与色调：渠道怎么说、这次有没有补记、补记后订单是什么状态 */
export function queriedView(r: OrderQueried): { tone: Tone; text: string } {
  const status = ORDER_STATUS_VIEW[r.order_status].label
  if (r.channel_status === 'not_found') return { tone: 'neutral', text: `渠道 ${r.provider_code} 没有这笔订单的付款记录，订单未变（${status}）。` }
  if (r.channel_status === 'unpaid') return { tone: 'neutral', text: `渠道 ${r.provider_code} 显示尚未付款，订单未变（${status}）。` }
  if (r.already_recorded && r.quarantine_kind)
    return {
      tone: 'warn',
      text: `渠道确认已付款；这笔钱此前已经入账（回调或之前的查单），当时进了待处理到账（${LATE_KIND_LABELS[r.quarantine_kind]}），没有重复记账。订单：${status}。`,
    }
  if (r.already_recorded) return { tone: 'info', text: `渠道确认已付款；这笔钱此前已经入账（回调或之前的查单），没有重复记账。订单：${status}。` }
  if (r.quarantine_kind)
    return {
      tone: 'warn',
      text: `渠道确认已付款，但订单状态是「${status}」，款项已补记进待处理到账（${LATE_KIND_LABELS[r.quarantine_kind]}），可在「待处理到账」里处理。`,
    }
  if (r.reconciled) return { tone: 'ok', text: `渠道确认已付款，已按回调同一流程补记入账。订单：${status}。` }
  return { tone: 'warn', text: `渠道确认已付款，但没有补记，订单：${status}。` }
}

/** 取消：只对还没支付的单开放；有入账的单后端也会回 409 */
export function canCancel(o: Pick<OrderRow, 'status'>): boolean {
  return PENDING.includes(o.status)
}

/** 抽屉 facts（设计稿：用户 / 内容 / 金额 / 渠道 / 来源），按契约补上应付、余额抵扣、过期时间与取消原因 */
// 系统写的取消原因是代码（后台取消填了原因写的是管理员的原文，原样显示；没填写 admin_cancelled）
const CANCEL_REASON_LABELS: Readonly<Record<string, string>> = {
  account_deleted: '账号已注销',
  admin_cancelled: '管理员取消',
  expired: '超时未支付',
  plan_archived: '套餐已归档，实付已转入用户余额',
  user_cancelled: '用户自己取消',
}

export function cancelReasonLabel(reason: string): string {
  return CANCEL_REASON_LABELS[reason] ?? reason
}

/** 详情主栏「金额」块：内容、金额、优惠（>0 才有）、余额抵扣（恒有）、应付（恒有）、实收（>0 才有） */
export function orderAmountFacts(o: OrderDetail): Array<[string, string]> {
  const money = (n: number) => formatMoney(n)
  const facts: Array<[string, string]> = [
    ['内容', orderWhat(o)],
    ['金额', money(o.total_amount)],
  ]
  if (o.discount_amount > 0) facts.push(['优惠', `− ${money(o.discount_amount)}`])
  facts.push(['余额抵扣', money(o.balance_applied)])
  facts.push(['应付', money(o.payable_amount)])
  if (o.paid_amount > 0) facts.push(['实收', money(o.paid_amount)])
  return facts
}

export interface SideFactView {
  k: string
  v: string
  hint?: string
  userLink?: boolean
}

/** 详情「基本信息」块（照 Xboard 订单弹窗的三块：基本信息、金额信息、时间信息）：类型、周期、用户、渠道、来源、开单原因、取消原因 */
export function orderBasicFacts(o: OrderDetail): SideFactView[] {
  const facts: SideFactView[] = [{ k: '类型', v: orderKindLabel(o.kind) || '—' }]
  const cycle = orderCycle(o)
  if (cycle) facts.push({ k: '周期', v: cycle })
  facts.push(
    { k: '用户', v: o.user_email, userLink: true },
    { k: '渠道', v: channelLabel(o, o.manual_reason !== null) },
    { k: '来源', v: sourceLabel(o) },
  )
  if (o.manual_reason) facts.push({ k: '开单原因', v: o.manual_reason })
  if (o.cancel_reason) facts.push({ k: '取消原因', v: cancelReasonLabel(o.cancel_reason) })
  return facts
}

/** 详情「时间信息」块：下单、支付截止（待支付时带剩余时间）、支付、开通、取消、过期、最后更新 */
export function orderTimeFacts(o: OrderDetail, now: Date): SideFactView[] {
  const facts: SideFactView[] = [{ k: '下单时间', v: formatDateTime(o.created_at) }]
  if (PENDING.includes(o.status) && o.expires_at) {
    facts.push({ k: '支付截止', v: formatDateTime(o.expires_at), hint: deadlineLeft(o.expires_at, now) })
  }
  if (o.paid_at) facts.push({ k: '支付时间', v: formatDateTime(o.paid_at) })
  if (o.fulfilled_at) facts.push({ k: '开通时间', v: formatDateTime(o.fulfilled_at) })
  if (o.cancelled_at) facts.push({ k: '取消时间', v: formatDateTime(o.cancelled_at) })
  if (o.expired_at) facts.push({ k: '过期时间', v: formatDateTime(o.expired_at) })
  facts.push({ k: '最后更新', v: formatDateTime(o.updated_at) })
  return facts
}

/** 详情页头副行：来源 · 多久前，如「用户端下单 · 4 分钟前」「人工开单 · 10-15」 */
export function orderMeta(o: Pick<OrderDetail, 'manual_reason' | 'created_at'>, now: Date): string {
  return `${o.manual_reason === null ? '用户端下单' : '人工开单'} · ${ago(o.created_at, now)}`
}

/** 支付截止的剩余时间：「还剩 26 分钟」「还剩 1 小时 5 分钟」「还剩 2 小时」；已过为「已过截止时间」 */
export function deadlineLeft(expiresAt: string, now: Date): string {
  const ms = new Date(expiresAt).getTime() - now.getTime()
  if (ms <= 0) return '已过截止时间'
  const minutes = Math.ceil(ms / 60000)
  if (minutes < 60) return `还剩 ${minutes} 分钟`
  const h = Math.floor(minutes / 60)
  const m = minutes % 60
  return `还剩 ${h} 小时${m ? ` ${m} 分钟` : ''}`
}

/** 标记已支付第二步确认框的正文 */
export function markPaidConfirm(o: Pick<OrderDetail, 'order_no' | 'payable_amount' | 'kind'>, reference: string): string {
  const tail =
    o.kind === 'topup'
      ? '余额立即入账。'
      : o.kind === 'node'
        ? '节点将立即授权给买家。'
        : o.kind === 'traffic_reset'
          ? '这一份的本期流量将立即清零。'
          : o.kind === 'boost'
            ? '这一份的本期流量将立即增加，本期结束作废。'
            : '订阅将立即开通。'
  return `${o.order_no} · ${formatMoney(o.payable_amount)}，凭证 ${reference.trim()}。${tail}同一张凭证不能用于别的订单。`
}

/** 标记已支付成功的提示 */
export function markPaidToast(kind: OrderDetail['kind']): string {
  if (kind === 'topup') return '已标记为已支付，余额已入账'
  if (kind === 'traffic_reset') return '已标记为已支付，本期流量已清零'
  if (kind === 'boost') return '已标记为已支付，本期流量已增加'
  if (kind === 'node') return '已标记为已支付，节点已授权'
  return '已标记为已支付，订阅已开通'
}

// ---------------------------------------------------------------------------
// 支付记录：设计每行一个状态——以支付尝试为行，有对应入账的显示入账状态；线下入账没有
// 支付尝试，单独成行并标「人工确认」
// ---------------------------------------------------------------------------
interface PayLine {
  key: string
  channel: string
  ref: string
  amount: number
  label: string
  tone: Tone
  at: string
  surcharge?: number
}

const INTENT_VIEW: Record<string, { label: string; tone: Tone }> = {
  requires_action: { label: '等待回调', tone: 'warn' },
  succeeded: { label: '成功', tone: 'neutral' },
  cancelled: { label: '已关闭', tone: 'neutral' },
  expired: { label: '已关闭', tone: 'neutral' },
}
const PAYMENT_VIEW: Record<string, { label: string; tone: Tone }> = {
  succeeded: { label: '成功', tone: 'neutral' },
}

export function paymentLines(h: PaymentHistory): PayLine[] {
  const byIntent = new Map(h.payments.filter((p) => p.payment_intent_id).map((p) => [p.payment_intent_id!, p]))
  const intentIds = new Set(h.payment_intents.map((i) => i.id))
  const lines: PayLine[] = h.payment_intents.map((i) => {
    const p = byIntent.get(i.id)
    const view = p ? PAYMENT_VIEW[p.status]! : INTENT_VIEW[i.status]!
    return {
      key: i.id,
      channel: payChannel(i.provider_name, p?.method ?? i.method),
      ref: p?.provider_payment_id ?? i.provider_ref ?? '—',
      amount: p?.amount ?? i.amount,
      ...view,
      at: p?.paid_at ?? i.created_at,
      surcharge: (() => {
        const s = p?.surcharge_amount ?? i.surcharge_amount
        return s > 0 ? s : undefined
      })(),
    }
  })
  for (const p of h.payments) {
    if (p.payment_intent_id && intentIds.has(p.payment_intent_id)) continue
    const offline = p.provider_code === 'offline' && p.status === 'succeeded'
    lines.push({
      key: p.id,
      channel: payChannel(p.provider_name, p.method),
      ref: p.provider_payment_id,
      amount: p.amount,
      ...(offline ? { label: '人工确认', tone: 'neutral' as Tone } : PAYMENT_VIEW[p.status]!),
      at: p.paid_at,
      surcharge: p.surcharge_amount > 0 ? p.surcharge_amount : undefined,
    })
  }
  return lines.sort((a, b) => a.at.localeCompare(b.at))
}

// ===========================================================================
// 通用校验：与 Go 同规则（去首尾空白后按字数，不按字节）
// ===========================================================================
export function reasonProblem(text: string, what: string): string | null {
  const n = chars(text)
  if (n < REASON_MIN) return `请写清${what}，至少 ${REASON_MIN} 个字`
  if (n > REASON_MAX) return `${what}最多 ${REASON_MAX} 个字`
  return null
}

/** 取消订单的原因选填（用户 2026-11-10 定）：只拦超长，文案与 Go 的 checkReason 一致 */
export function cancelReasonProblem(text: string): string | null {
  return chars(text) > REASON_MAX ? `原因最多 ${REASON_MAX} 个字` : null
}

export function referenceProblem(text: string): string | null {
  const n = chars(text)
  if (n === 0) return '请填写线下凭证号（银行流水号、收据编号等）'
  if (n > REFERENCE_MAX) return `凭证号最多 ${REFERENCE_MAX} 个字`
  return null
}

// ===========================================================================
// 人工开单：POST v1/orders/manual（R64 / R74；balance 按 D-C-3（已决，5.A.2）不提供）
// ===========================================================================
export type Settlement = 'grant' | 'pending' | 'offline'
export const SETTLEMENTS: ReadonlyArray<{ value: Settlement; label: string; hint: string }> = [
  { value: 'pending', label: '待用户支付', hint: '生成一张待支付订单，系统会通知用户到用户端「订单」里付款；30 分钟内不付自动过期' },
  { value: 'offline', label: '线下已收款', hint: '已通过转账等方式收到钱：填凭证号，当场入账并开通，同时计收入与佣金' },
  { value: 'grant', label: '赠送（0 元）', hint: '全额减免、当场开通，不计收入' },
]

export interface ManualForm {
  user: { id: string; email: string } | null
  /** `${plan_id}:${price_id}` */
  choice: string
  settlement: Settlement
  reference: string
  reason: string
}

export const emptyManual = (user: ManualForm['user'] = null): ManualForm => ({ user, choice: '', settlement: 'pending', reference: '', reason: '' })

export interface PriceChoice {
  value: string
  label: string
  amount: number
  planId: string
  planName: string
  planKind: PlanRow['kind']
  period: string
}

export interface PlanChoiceGroup {
  planId: string
  planName: string
  planKind: PlanRow['kind']
  prices: PriceChoice[]
}

function pricePeriod(x: PlanRow['prices'][number]): string {
  if (x.billing_interval !== 'one_time') return periodLabel(x.billing_interval, x.interval_count)
  if (x.validity_days === null) return '永久有效'
  return `${x.validity_days} 天有效`
}

/** 在售套餐（已发布、有当前版本）的价格候选，按套餐分组、组内按周期排序。 */
export function planChoiceGroups(plans: readonly PlanRow[]): PlanChoiceGroup[] {
  return plans
    .filter((p) => p.status === 'active' && p.version !== null)
    .map((p) => ({
      planId: p.id,
      planName: p.name,
      planKind: p.kind,
      prices: p.prices
        .filter((x) => x.status === 'active')
        .toSorted((a, b) => {
          if (p.kind === 'one_time') return a.unit_amount - b.unit_amount
          const months = (x: typeof a) => x.billing_interval === 'year' ? x.interval_count * 12 : x.interval_count
          return months(a) - months(b)
        })
        .map((x) => ({
          value: `${p.id}:${x.id}`,
          label: `${pricePeriod(x)} ${formatMoney(x.unit_amount)}`,
          amount: x.unit_amount,
          planId: p.id,
          planName: p.name,
          planKind: p.kind,
          period: pricePeriod(x),
        })),
    }))
    .filter((p) => p.prices.length > 0)
}

/** 兼容调用方：平铺同一批分组后的候选，保留旧的完整显示文案。 */
export function priceChoices(plans: readonly PlanRow[]): PriceChoice[] {
  return planChoiceGroups(plans).flatMap((p) => p.prices.map((x) => ({ ...x, label: `${p.planName} · ${x.period} ${formatMoney(x.amount)}` })))
}

/** 前端预检，键名与后端 fields 一致（user_id / price_id / target / reference / reason） */
export function manualProblems(f: ManualForm, target: PlacementChoice | null): Fields {
  const out: Fields = {}
  if (!f.user) out.user_id = '先搜索并选中一位用户'
  if (!f.choice) out.price_id = '选择套餐与周期'
  else if (f.user && !target) out.target = '先选这单落到哪一份'
  if (f.settlement === 'offline') {
    const r = referenceProblem(f.reference)
    if (r) out.reference = r
  }
  const reason = reasonProblem(f.reason, '开单原因')
  if (reason) out.reason = reason
  return out
}

/** 只在 offline 时带 reference（别的结算方式后端忽略，但 DisallowUnknownFields 之外也不该多发） */
export function manualBody(f: ManualForm, target: PlacementChoice | null) {
  const [plan_id = '', price_id = ''] = f.choice.split(':')
  return {
    user_id: f.user?.id ?? '',
    plan_id,
    price_id,
    reason: f.reason.trim(),
    settlement: f.settlement,
    ...(target ? { target } : {}),
    ...(f.settlement === 'offline' ? { reference: f.reference.trim() } : {}),
  }
}

/** 待支付单低于最低付款额：应付与门槛（分），用来在提交前写明原因 */
interface BelowMinimum {
  due: number
  min: number
}

/**
 * 后台待支付单的应付低于站点最低付款额时，用户没法在线付，服务端回 422 fields.settlement。preview 已经按建单
 * 同一个判定给出每个落点的 due（换套餐先抵原套餐没用完的部分）与 below_minimum，顶层给 min_payment，
 * 页面只把它写成人话、不重算。赠送与线下已收款不走在线支付，不受限
 */
export function manualBelowMinimum(
  settlement: Settlement,
  option: Pick<Placement, 'due' | 'below_minimum'> | undefined,
  minPayment: number | undefined,
): BelowMinimum | null {
  if (settlement !== 'pending' || !option?.below_minimum || !minPayment) return null
  return { due: option.due, min: minPayment }
}

export function belowMinimumText(b: BelowMinimum): string {
  return `这单应付 ${formatMoney(b.due)}，低于支付渠道的最低付款额 ${formatMoney(b.min)}，用户没法在线付。请改用「赠送」或「线下已收款」`
}

/** preview 的请求体：用户、套餐、价格都选好才发；入口订阅（从订阅行点「给这份开单」）只影响默认值 */
export function previewParams(f: ManualForm, entrySubscriptionId: string | null) {
  if (!f.user || !f.choice) return null
  const [plan_id = '', price_id = ''] = f.choice.split(':')
  if (!plan_id || !price_id) return null
  return { user_id: f.user.id, plan_id, price_id, ...(entrySubscriptionId ? { entry_subscription_id: entrySubscriptionId } : {}) }
}

// ===========================================================================
// 待处理到账（保留规则 6）：订单取消后才到账、续费或变更时订阅已结束、或超额扣款的钱，平台欠用户的
// ===========================================================================
export const LATE_FILTERS = [
  ['all', '全部', ''],
  ['suspense', '待处理', 'suspense'],
  ['applied', '已转入余额', 'applied'],
  ['refunded', '渠道已退款', 'refunded'],
] as const
export type LateFilter = (typeof LATE_FILTERS)[number][0]

/** 地址上的 s → 筛选；不认识或没有时默认只看待处理 */
export function lateFilterOf(v: string | null): LateFilter {
  if (v === 'all') return 'all'
  if (v === 'applied') return 'applied'
  if (v === 'refunded') return 'refunded'
  if (v === 'suspense') return 'suspense'
  return 'suspense'
}

/** 筛选 → 地址上的 s：默认的「待处理」不写进地址 */
export function lateFilterQuery(f: LateFilter): string | undefined {
  if (f === 'suspense') return undefined
  return f
}

export const LATE_STATUS_VIEW: Record<LateStatus, { label: string; tone: Tone }> = {
  suspense: { label: '待处理', tone: 'warn' },
  applied: { label: '已转入余额', tone: 'neutral' },
  refunded: { label: '渠道已退款', tone: 'neutral' },
}

export const LATE_KIND_LABELS: Record<LateKind, string> = {
  released_order: '订单取消后到账',
  excess_capture: '超额扣款',
  ineligible_subscription: '订阅已结束后到账',
  archived_plan: '套餐归档后到账',
}

export function lateKindLabel(k: LateKind): string {
  return LATE_KIND_LABELS[k]
}

export function lateReason(c: Pick<LateCase, 'case_kind' | 'order_no'>): string {
  return `${LATE_KIND_LABELS[c.case_kind]} · ${c.order_no}`
}

/** 账龄：now − received_at，整天 */
export function ageDays(receivedAt: string, now: Date): number {
  const ms = now.getTime() - Date.parse(receivedAt)
  return Number.isFinite(ms) ? Math.max(0, Math.floor(ms / 86_400_000)) : 0
}

// ===========================================================================
// 支付渠道（PAY-009）：开关只动 accepting_new，「完全停用」才动 enabled
// ===========================================================================
export type ProviderMode = 'on' | 'paused' | 'off'

/** offline 是系统内置的线下收款渠道（accepting_new 恒 false），只读展示 */
export const isOffline = (p: Pick<Provider, 'code'>) => p.code === 'offline'

export function providerMode(p: Pick<Provider, 'enabled' | 'accepting_new'>): ProviderMode {
  if (!p.enabled) return 'off'
  return p.accepting_new ? 'on' : 'paused'
}

/** 把某个渠道在列表里挪一位，返回新的代码顺序；已在头 / 尾或找不到返回 null */
export function moveCode(rows: readonly { code: string }[], code: string, dir: -1 | 1): string[] | null {
  const codes = rows.map((r) => r.code)
  const i = codes.indexOf(code)
  const j = i + dir
  if (i < 0 || j < 0 || j >= codes.length) return null
  ;[codes[i], codes[j]] = [codes[j]!, codes[i]!]
  return codes
}

/** 开 = 收新单，关 = 停止新单但回调照常（设计的「停用」）；完全停用连回调也不处理 */
export function toggleBody(target: ProviderMode): { enabled: boolean; accepting_new: boolean } {
  if (target === 'on') return { enabled: true, accepting_new: true }
  if (target === 'paused') return { enabled: true, accepting_new: false }
  return { enabled: false, accepting_new: false }
}

export function todayLabel(today: number): string {
  return formatMoney(today)
}

/** 渠道列表上方的统计（不含系统内置的 offline） */
export type ProviderRowKey = 'up' | 'down' | 'test' | 'copyUrl' | 'off'

/**
 * 行末「⋯」菜单：排序、测试连通、复制回调地址、完全停用。不能做的项照样列出，右侧直接写原因（不藏进悬停提示）。
 * 系统内置的线下收款没有菜单（返回空）。
 */
export function providerRowEntries(p: Provider, rows: readonly Pick<Provider, 'id'>[]): Array<{ key: ProviderRowKey; label: string; reason: string | null; danger?: true }> {
  if (isOffline(p)) return []
  const mode = providerMode(p)
  return [
    { key: 'up', label: '上移', reason: rows[0]?.id === p.id ? '已在最前' : null },
    { key: 'down', label: '下移', reason: rows[rows.length - 1]?.id === p.id ? '已在最后' : null },
    { key: 'test', label: '测试连通', reason: !isEditableProvider(p) ? '这类渠道不支持' : p.has_credentials ? null : '还没配置凭据' },
    { key: 'copyUrl', label: '复制回调地址', reason: p.notify_url ? null : '还没有回调地址' },
    { key: 'off', label: '完全停用…', reason: mode === 'off' ? '已经停用' : null, danger: true },
  ]
}

/** 类型标签：offline 是「内置」，其余按 adapterLabel */
export function providerKind(p: Pick<Provider, 'code' | 'adapter'>): string {
  if (isOffline(p)) return '内置'
  return adapterLabel(p.adapter)
}

export function rateLabel(rate: number | null): string {
  return rate === null ? '—' : `${(rate * 100).toFixed(1)}%`
}

/** relativeTime 给「N 分钟 / N 小时」时补「前」，「刚刚」与日期原样 */
function ago(at: string, now: Date): string {
  const rel = relativeTime(at, now)
  return /^\d+ (分钟|小时)$/.test(rel) ? `${rel}前` : rel
}

/** 渠道名后的标签：收单状态 + 缺的配置；offline 没有标签 */
/**
 * 渠道行的状态标签，最多一个（12-06 列表行每件事只说一次）：常态不标；「停止收新单」开关已经看得出，不再标。
 * 按要紧程度取第一个：完全停用 > 未配置凭据 > 未配置 Webhook 密钥。
 */
export function providerTag(p: Provider): { label: string; tone: Tone } | null {
  if (isOffline(p)) return null
  if (providerMode(p) === 'off') return { label: '已完全停用', tone: 'danger' }
  if (!p.has_credentials) return { label: '未配置凭据', tone: 'warn' }
  if ((p.adapter === 'btcpay' || p.adapter === 'coinbase') && !p.has_webhook_secret) return { label: '缺 Webhook 密钥', tone: 'warn' }
  return null
}

/**
 * 各渠道都一样的最低付款不逐行写（12-06）：出现最多、且至少两个渠道相同的那个值算「常见值」，只写和它不同的。
 * 线下收款不参与；没有出现两次以上的值时返回 null（每行照写）。
 */
export function commonMinAmount(rows: readonly Pick<Provider, 'code' | 'min_amount'>[]): number | null {
  const counts = new Map<number, number>()
  for (const r of rows) if (!isOffline(r)) counts.set(r.min_amount, (counts.get(r.min_amount) ?? 0) + 1)
  let best: number | null = null
  let bestN = 1
  for (const [v, n] of counts) if (n > bestN) [best, bestN] = [v, n]
  return best
}

/** 密钥输入框下的说明：「已设置 · 末 4 位 1234 · 11-30 08:00 由 a@example.com 修改」；没设返回 undefined */
export function secretLine(info: SecretInfo | null): string | undefined {
  if (!info) return undefined
  const parts = ['已设置']
  if (info.last4) parts.push(`末 4 位 ${info.last4}`)
  if (info.updated_at) parts.push(`${formatDateTime(info.updated_at)}${info.updated_by ? ` 由 ${info.updated_by}` : ''} 修改`)
  return `${parts.join(' · ')}；留空表示不改`
}

/** 测试连通的结果一句话：通了写耗时，没通写原因，渠道原话放在后面 */
export function providerTestText(r: ProviderTest): { text: string; tone: Tone } {
  const said = r.gateway_message ? `；渠道返回「${r.gateway_message}」` : ''
  if (r.ok) return { text: `连通，耗时 ${r.latency_ms} ms${said}`, tone: 'ok' }
  return { text: `没连通：${r.reason || '原因未知'}（${r.latency_ms} ms）${said}`, tone: 'danger' }
}

/** 渠道行第二行：类型、支付方式、（与常见值不同的）最低付款、手续费、最近回调；线下收款只写类型 */
export function providerNote(p: Provider, now: Date, commonMin: number | null = null): { text: string; tone: Tone } {
  if (isOffline(p)) return { text: providerKind(p), tone: 'neutral' }
  const mode = providerMode(p)
  const parts: string[] = [providerKind(p)]
  if (mode === 'off') parts.push('回调也不处理')
  if (p.adapter === 'epay') {
    const methods = effectiveMethods(p)
    if (methods.length > 0) parts.push(methods.map(methodLabel).join(' / '))
  }
  if (p.min_amount > 0 && p.min_amount !== commonMin) parts.push(`最低付款 ${formatMoney(p.min_amount)}`)
  const fee = feeLabel(p)
  if (fee) parts.push(fee)
  parts.push(p.last_callback_at ? `最近回调 ${ago(p.last_callback_at, now)}` : '尚无回调')
  const tone: Tone = mode === 'off' ? 'danger' : 'neutral'
  return { text: parts.join(' · '), tone }
}

// ===========================================================================
// 支付渠道的新建与编辑：易支付、BTCPay、CoinPayments、Coinbase Commerce 可在后台建 / 改；code 与类型建后不可改；
// 凭据只写不读，编辑时留空 = 不改。规则照 payment/service provider_admin.go 的
// normalizeSettings，后端仍是最终裁判（字段错误原样标回表单）。
// ===========================================================================
export const PROVIDER_ADAPTERS = [
  { value: 'epay', label: '易支付' },
  { value: 'btcpay', label: 'BTCPay Server' },
  { value: 'coinpayments', label: 'CoinPayments' },
  { value: 'coinbase', label: 'Coinbase Commerce' },
] as const
export type ProviderAdapter = (typeof PROVIDER_ADAPTERS)[number]['value']

export function adapterLabel(a: string): string {
  return PROVIDER_ADAPTERS.find((x) => x.value === a)?.label ?? a
}

/** 支付类型的写法（与后端 ValidEpayMethod 同口径）：小写字母开头，只含小写字母、数字、下划线，至多一个点（usdt.binance），至多 32 位，offline 保留 */
const METHOD_CODE = /^[a-z][a-z0-9_]*([.][a-z0-9_]+)?$/
export const isMethodCode = (m: string) => m.length <= 32 && m !== 'offline' && METHOD_CODE.test(m)

/** 把文本框里的「alipay, wxpay」拆成数组：逗号（中英文）与空白分隔，去重保序 */
export function parseMethods(text: string): string[] {
  return [...new Set(text.split(/[,，\s]+/).filter((m) => m !== ''))]
}

/** 编辑「支付类型」文本：同步方式数组，默认方式不在新列表里就改成第一个 */
export function setMethodsText(f: ProviderForm, text: string): ProviderForm {
  const methods = parseMethods(text)
  const default_method = methods.includes(f.default_method) ? f.default_method : (methods[0] ?? '')
  return { ...f, methods_text: text, methods, default_method }
}

/** 用户端实际会列出的方式：config.methods 非空用它，否则 default_method（与 PaymentMethods 的 SQL 同口径） */
export function effectiveMethods(p: Pick<Provider, 'methods' | 'default_method'>): string[] {
  if (p.methods.length > 0) return p.methods
  return p.default_method ? [p.default_method] : []
}

export const isEditableProvider = (p: Pick<Provider, 'adapter' | 'code'>) =>
  PROVIDER_ADAPTERS.some((a) => a.value === p.adapter) && !isOffline(p)

export interface ProviderForm {
  adapter: ProviderAdapter
  code: string
  display_name: string
  base_url: string
  /** 通知域名：渠道异步回调发到它，空 = 全局回调前缀 */
  notify_domain: string
  submit_path: string
  api_path: string
  methods: string[]
  /** 「支付类型」文本框原样（逗号分隔）；methods 由它解析而来，两者用 setMethodsText 一起改 */
  methods_text: string
  default_method: string
  allow_private_host: boolean
  /** 最低付款额，元（文本框原样）；提交时换成分 */
  min_amount: string
  /** 固定手续费，元 */
  fee_fixed: string
  /** 比例手续费，百分数文本 */
  fee_percent: string
  merchant_id: string
  key: string
  webhook_secret: string
}

/** 渠道最低付款额的范围（分）：与后端 provider_admin.go 的白名单校验一致，epay 默认 100（¥1.00） */
const MIN_AMOUNT_MIN = 1
const MIN_AMOUNT_MAX = 100_000
const MIN_AMOUNT_DEFAULT = 100

/** 元的文本换成分：最多两位小数，范围 0.01 到 1000；否则 null */
export function parseMinAmount(input: string): number | null {
  const text = input.trim().replace(/^¥/, '')
  if (!/^\d{1,6}(\.\d{1,2})?$/.test(text)) return null
  const [whole = '0', frac = ''] = text.split('.')
  const cents = Number(whole) * 100 + Number(frac.padEnd(2, '0'))
  return cents >= MIN_AMOUNT_MIN && cents <= MIN_AMOUNT_MAX ? cents : null
}

/** 分换成输入框里的元：100 → 1.00 */
export const minAmountText = (cents: number) => (cents / 100).toFixed(2)

/** 固定手续费（元）→ 分；空串当 0 */
export function parseFeeFixed(input: string): number | null {
  const text = input.trim().replace(/^¥/, '')
  if (text === '') return 0
  if (!/^\d{1,4}(\.\d{1,2})?$/.test(text)) return null
  const [whole = '0', frac = ''] = text.split('.')
  const cents = Number(whole) * 100 + Number(frac.padEnd(2, '0'))
  return cents >= 0 && cents <= 100_000 ? cents : null
}

/** 比例手续费（%）→ 规范化字符串；空串当 '0' */
export function parseFeePercent(input: string): string | null {
  const text = input.trim().replace(/%$/, '')
  if (text === '') return '0'
  if (!/^\d{1,3}(\.\d{1,2})?$/.test(text)) return null
  const n = Number(text)
  if (!Number.isFinite(n) || n < 0 || n > 100) return null
  return trimPercent(text.includes('.') ? text : String(n))
}

export function feeLabel(p: Pick<Provider, 'fee_fixed' | 'fee_percent'>): string {
  const fixed = p.fee_fixed
  const pct = trimPercent(p.fee_percent)
  const pctNum = Number(pct)
  if (fixed === 0 && (pct === '0' || pctNum === 0)) return ''
  const parts: string[] = []
  if (pctNum > 0) parts.push(`${pct}%`)
  if (fixed > 0) parts.push(formatMoney(fixed))
  return parts.length ? `向用户加收 ${parts.join(' + ')}` : ''
}

/** merchant 为空串表示这类渠道没有商户号这一项（界面不画输入框）。 */
export function credentialLabels(adapter: ProviderAdapter): { merchant: string; key: string } {
  if (adapter === 'coinbase') return { merchant: '', key: 'API Key' }
  if (adapter === 'btcpay') return { merchant: 'Store ID', key: 'API Key' }
  if (adapter === 'coinpayments') return { merchant: 'Client ID', key: 'Client Secret' }
  return { merchant: '商户号（pid）', key: '商户密钥' }
}

export const emptyProviderForm = (adapter: ProviderAdapter = 'epay'): ProviderForm => {
  const base = {
    adapter,
    code: '',
    allow_private_host: false,
    min_amount: minAmountText(MIN_AMOUNT_DEFAULT),
    fee_fixed: '0',
    fee_percent: '0',
    merchant_id: '',
    key: '',
    webhook_secret: '',
    notify_domain: '',
  }
  if (adapter === 'btcpay') {
    return {
      ...base,
      display_name: 'BTCPay',
      base_url: '',
      submit_path: '',
      api_path: '',
      methods: [],
      methods_text: '',
      default_method: '',
    }
  }
  if (adapter === 'coinbase') {
    return {
      ...base,
      display_name: 'Coinbase',
      base_url: '',
      submit_path: '',
      api_path: '',
      methods: [],
      methods_text: '',
      default_method: '',
    }
  }
  if (adapter === 'coinpayments') {
    return {
      ...base,
      display_name: 'CoinPayments',
      base_url: 'https://a-api.coinpayments.net',
      submit_path: '',
      api_path: '',
      methods: [],
      methods_text: '',
      default_method: '',
    }
  }
  return {
    ...base,
    display_name: '易支付',
    base_url: '',
    submit_path: '/submit.php',
    api_path: '/api.php',
    methods: ['alipay', 'wxpay'],
    methods_text: 'alipay, wxpay',
    default_method: 'alipay',
  }
}

/** 新建时切换渠道类型：保留编码、最低额、手续费与 allow_private_host */
export function switchAdapter(f: ProviderForm, adapter: ProviderAdapter): ProviderForm {
  const next = emptyProviderForm(adapter)
  return {
    ...next,
    code: f.code,
    min_amount: f.min_amount,
    fee_fixed: f.fee_fixed,
    fee_percent: f.fee_percent,
    allow_private_host: f.allow_private_host,
  }
}

/** 编辑回填：凭据一律空（只写不读）；旧渠道没有 methods 时用 default_method 起步 */
export function providerFormFrom(p: Provider): ProviderForm {
  const adapter: ProviderAdapter = PROVIDER_ADAPTERS.some((a) => a.value === p.adapter) ? (p.adapter as ProviderAdapter) : 'epay'
  const methods = adapter === 'epay' ? effectiveMethods(p) : []
  const picked = methods.length ? methods : adapter === 'epay' ? ['alipay'] : []
  return {
    adapter,
    code: p.code,
    display_name: p.display_name,
    base_url: p.base_url,
    notify_domain: p.notify_domain,
    submit_path: adapter === 'epay' ? p.submit_path || '/submit.php' : '',
    api_path: adapter === 'epay' ? p.api_path || '/api.php' : '',
    methods: picked,
    methods_text: picked.join(', '),
    default_method: adapter === 'epay' ? (picked.includes(p.default_method) ? p.default_method : picked[0]!) : '',
    allow_private_host: p.allow_private_host,
    // 旧渠道没配过最低额时后端按默认值算，表单也从默认值起步
    min_amount: minAmountText(p.min_amount > 0 ? p.min_amount : MIN_AMOUNT_DEFAULT),
    fee_fixed: (p.fee_fixed / 100).toFixed(2),
    fee_percent: trimPercent(p.fee_percent),
    // 密钥与 Webhook 密钥只写不读：编辑时从空起步，留空 = 不改；商户号回显
    merchant_id: p.merchant_id,
    key: '',
    webhook_secret: '',
  }
}

/** 解析失败或空串回 null */
function parseURL(raw: string): URL | null {
  if (!raw) return null
  try {
    return new URL(raw)
  } catch {
    return null
  }
}

const PROVIDER_CODE = /^[a-z][a-z0-9_-]{1,31}$/
const PROVIDER_PATH = /^\/[A-Za-z0-9._~/-]{0,127}$/

/** 编辑时渠道的现状：密钥与 Webhook 密钥是否已配置（已配置的留空 = 不改）、保存的站点地址（改了地址必须重填密钥） */
export interface ProviderExisting {
  hasCredentials: boolean
  hasWebhookSecret: boolean
  baseURL: string
}

export function providerProblems(f: ProviderForm, mode: 'create' | 'edit', existing?: ProviderExisting): Fields {
  const out: Fields = {}
  if (mode === 'create') {
    if (!PROVIDER_CODE.test(f.code.trim())) out.code = '编码需为 2–32 位小写字母、数字、- 或 _，以字母开头'
    else if (f.code.trim() === 'offline') out.code = 'offline 是系统内置渠道的编码'
  }
  const name = chars(f.display_name)
  if (name < 1 || name > 40) out.display_name = '名称需为 1–40 个字'
  const feeFixed = parseFeeFixed(f.fee_fixed)
  if (feeFixed === null) out.fee_fixed = '写成元，如 0.30，范围 0 到 1000'
  const feePct = parseFeePercent(f.fee_percent)
  if (feePct === null) out.fee_percent = '写成百分数，如 2.5，范围 0 到 100，最多两位小数'
  const base = f.base_url.trim()
  const url = base ? parseURL(base) : null
  // CoinPayments、Coinbase 的地址可留空（后端用官方地址），其余必填；填了就按同一规则校验
  if (base || (f.adapter !== 'coinpayments' && f.adapter !== 'coinbase')) {
    if (!url || (url.protocol !== 'https:' && url.protocol !== 'http:') || url.search || url.hash || url.username)
      out.base_url = '请填写完整的站点地址，如 https://pay.example.com'
    else if (url.protocol !== 'https:' && !f.allow_private_host) out.base_url = '站点地址必须使用 https'
  }
  if (f.adapter === 'epay') {
    for (const key of ['submit_path', 'api_path'] as const) {
      const v = f[key].trim()
      if (v && (!PROVIDER_PATH.test(v) || v.startsWith('//'))) out[key] = '路径需以 / 开头，只含字母、数字与 . _ ~ / -'
    }
    if (f.methods.length === 0) out.methods = '至少填一种支付类型'
    else if (f.methods.length > 8) out.methods = '最多 8 种'
    else if (f.methods.some((m) => !isMethodCode(m))) out.methods = '类型写成小写字母开头的代号，如 alipay、wxpay、usdt.binance（只含小写字母、数字、下划线，至多一个点）'
    else if (!f.methods.includes(f.default_method)) out.default_method = '默认方式必须是已填类型之一'
  }
  // 留空 = 不传：编辑时保留原值、新建按默认 ¥1.00（后端口径）；填了就要合法，不会把空值当 0 发出去
  if (f.min_amount.trim() !== '' && parseMinAmount(f.min_amount) === null) out.min_amount = '写成元，如 1 或 0.50，范围 0.01 到 1000'
  // 新建时凭据必填；编辑时密钥与 Webhook 密钥留空 = 不改，只有渠道还没配过才要填（与后端 provider_admin.go 同口径）
  const edit = mode === 'edit' ? existing : undefined
  const needCreds = !edit?.hasCredentials
  if (f.adapter !== 'coinbase' && needCreds && !f.merchant_id.trim()) out.merchant_id = edit ? '该渠道还没有商户号，需填写' : '必填'
  if (!f.key.trim()) {
    if (needCreds) out.key = edit ? '该渠道还没有密钥，需填写' : '必填'
    // 查单时密钥出现在发往站点地址的请求里：只改地址不能把现有密钥带去别的站点
    else if (edit && base !== edit.baseURL) out.key = '改了站点地址，需要重新填写密钥'
  }
  if ((f.adapter === 'btcpay' || f.adapter === 'coinbase') && !edit?.hasWebhookSecret && !f.webhook_secret.trim())
    out.webhook_secret = edit ? '该渠道还没有 Webhook 密钥，需填写' : '必填'
  return out
}

/** PUT 的请求体没有 code / adapter（后端不收，建后不可改）；密钥与 Webhook 密钥留空原样发空串 = 不改 */
export function providerBody(f: ProviderForm, mode: 'create' | 'edit') {
  const fee_fixed = parseFeeFixed(f.fee_fixed) ?? 0
  const fee_percent = parseFeePercent(f.fee_percent) ?? '0'
  const min = parseMinAmount(f.min_amount)
  const common = {
    display_name: f.display_name.trim(),
    base_url: f.base_url.trim(),
    notify_domain: f.notify_domain.trim(),
    allow_private_host: f.allow_private_host,
    merchant_id: f.merchant_id.trim(),
    key: f.key.trim(),
    fee_fixed,
    fee_percent,
    // 最低付款额只在填了时带：后端把不传（或 0）当作「编辑保留原值、新建用默认」，所以前端从不发 0
    ...(min === null ? {} : { min_amount: min }),
  }
  if (f.adapter === 'epay') {
    const settings = {
      ...common,
      submit_path: f.submit_path.trim(),
      api_path: f.api_path.trim(),
      methods: [...f.methods],
      default_method: f.default_method,
    }
    return mode === 'create' ? { code: f.code.trim(), adapter: f.adapter, ...settings } : settings
  }
  const crypto = {
    ...common,
    ...(f.adapter === 'btcpay' || f.adapter === 'coinbase' ? { webhook_secret: f.webhook_secret.trim() } : {}),
  }
  return mode === 'create' ? { code: f.code.trim(), adapter: f.adapter, ...crypto } : crypto
}

/** 最低付款额输入框下的说明：留空的含义随新建 / 编辑不同 */
export function minAmountHint(mode: 'create' | 'edit'): string {
  return mode === 'edit' ? '留空表示不改' : `留空按默认 ¥${minAmountText(MIN_AMOUNT_DEFAULT)}`
}

// ===========================================================================
// 收入调整（报表口径，只追加）
// ===========================================================================
const ADJUST_MAX = 1_000_000_000_000

export interface AdjustForm {
  amount: string
  reason: string
  /** YYYY-MM-DD，空 = 租户今天 */
  effectiveOn: string
}
export const emptyAdjust = (): AdjustForm => ({ amount: '', reason: '', effectiveOn: '' })

/** 本地日期 YYYY-MM-DD：生效日输入框的上限（租户今天由后端最终判定） */
export function todayLocal(now: Date = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`
}

export function adjustProblems(f: AdjustForm, today: string): Fields {
  const out: Fields = {}
  const cents = parseYuan(f.amount)
  if (cents === null) out.amount = '金额写成 +312.40 或 -12，最多两位小数，不能为 0'
  else if (Math.abs(cents) > ADJUST_MAX) out.amount = '调整金额必须非零且绝对值不超过 100 亿'
  const reason = reasonProblem(f.reason, '调整原因')
  if (reason) out.reason = reason
  if (f.effectiveOn && !/^\d{4}-\d{2}-\d{2}$/.test(f.effectiveOn)) out.effective_on = '日期格式应为 YYYY-MM-DD'
  else if (f.effectiveOn > today) out.effective_on = '生效日期不能晚于今天'
  return out
}

export function adjustBody(f: AdjustForm) {
  return { amount: parseYuan(f.amount) ?? 0, reason: f.reason.trim(), ...(f.effectiveOn ? { effective_on: f.effectiveOn } : {}) }
}

export function adjustmentView(a: Adjustment) {
  const reversal = a.reversal_of !== undefined
  return {
    amount: `${a.amount > 0 ? '+' : '−'}${formatMoney(Math.abs(a.amount))}`,
    tone: (a.amount < 0 ? 'danger' : 'neutral') as Tone,
    meta: `${a.created_by_email ?? '已删除的账号'} · ${formatDateTime(a.created_at)}`,
    /** 冲销单与已冲销的都不能再冲销（后端 409） */
    state: reversal ? ('reversal' as const) : a.reversed ? ('reversed' as const) : ('open' as const),
  }
}

/** 冲销原因的默认值：「冲销：」+ 原因（原因 ≥ 5 字，拼出来必然够长），截到 500 字 */
export function reverseReason(a: Pick<Adjustment, 'reason'>): string {
  return [...`冲销：${a.reason}`].slice(0, REASON_MAX).join('')
}

/** 购买限制弹窗的表单：存输入框原文，清空时不悄悄变成 0（= 不限） */
export type PurchaseLimitsForm = { max_unpaid_orders: string; max_subscriptions: string }

export function purchaseLimitsFormFrom(v: PurchaseLimits): PurchaseLimitsForm {
  return { max_unpaid_orders: String(v.max_unpaid_orders), max_subscriptions: String(v.max_subscriptions) }
}

const PURCHASE_LIMIT_RANGE: Record<keyof PurchaseLimitsForm, string> = {
  max_unpaid_orders: '未支付订单上限要在 0 到 50 之间（0 表示不限）',
  max_subscriptions: '订阅数上限要在 0 到 50 之间（0 表示不限）',
}

/** GET/POST v1/settings/purchase：范围文案与后端 fields 一致；空的标「必填（0 表示不限）」 */
export function purchaseLimitErrors(form: PurchaseLimitsForm): Record<string, string> {
  const out: Fields = {}
  for (const key of ['max_unpaid_orders', 'max_subscriptions'] as const) {
    const text = form[key].trim()
    if (text === '') out[key] = '必填（0 表示不限）'
    else if (!/^\d+$/.test(text) || Number(text) > 50) out[key] = PURCHASE_LIMIT_RANGE[key]
  }
  return out
}

/** 校验通过后转成请求体（两个键整份提交） */
export function purchaseLimitsBody(form: PurchaseLimitsForm): PurchaseLimits {
  return { max_unpaid_orders: Number(form.max_unpaid_orders.trim()), max_subscriptions: Number(form.max_subscriptions.trim()) }
}

/** 开单成功的提示：按落点说清续了、换了还是新开了，换套餐时带上原订阅剩余价值的去向 */
export function manualCreatedToast(r: ManualCreated, settlement: Settlement, kind: PlacementChoice['kind'] = 'new'): string {
  if (kind === 'change') {
    const refund = r.balance_refund !== undefined && r.balance_refund > 0 ? `，原套餐剩余价值 ${formatMoney(r.balance_refund)} 已退回余额` : ''
    return settlement === 'pending'
      ? `订单 ${r.order_no} 已创建（在原订阅上换套餐），等待用户在 30 分钟内支付`
      : `订单 ${r.order_no} 已在原订阅上换套餐，订阅链接不变${refund}`
  }
  if (kind === 'renew') {
    return settlement === 'pending'
      ? `订单 ${r.order_no} 已创建（续费），等待用户在 30 分钟内支付`
      : settlement === 'offline'
        ? `订单 ${r.order_no} 已按线下收款入账，订阅已续期，链接不变`
        : `订单 ${r.order_no} 已赠送续期，订阅链接不变`
  }
  if (kind === 'stack') {
    return settlement === 'pending'
      ? `订单 ${r.order_no} 已创建（叠加到原订阅），等待用户在 30 分钟内支付`
      : settlement === 'offline'
        ? `订单 ${r.order_no} 已按线下收款入账，已叠加到原订阅，链接不变`
        : `订单 ${r.order_no} 已赠送，已叠加到原订阅，链接不变`
  }
  return settlement === 'pending'
    ? `订单 ${r.order_no} 已创建，等待用户在 30 分钟内支付`
    : settlement === 'offline'
      ? `订单 ${r.order_no} 已按线下收款入账，已新开一份订阅`
      : `订单 ${r.order_no} 已赠送开通，已新开一份订阅`
}
