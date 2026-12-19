import { agoText, formatDateTime, formatMoney, relativeTime } from '../../../core/format'
import { REASON_MIN, type Tone } from '../users/logic'
import { ORDER_STATUS_VIEW, orderCycle, orderKindLabel, orderWhat } from './order-view'
import type { ClientUARule, OrderQueried, OrderDetail, OrderRow, OrderSource, OrderStatus, PaymentHistory, Provider, PurchaseLimits } from './schemas'
import { LATE_KIND_LABELS } from './arrears'

export type Fields = Record<string, string>

export const chars = (s: string) => [...s.trim()].length

export const REASON_MAX = 500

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

/** 来源下拉：「全部来源」不带参数；值与后端 FilterSources 一致（旧单的空来源不单列） */
export const ORDER_SOURCE_FILTERS = [
  ['all', '全部来源'],
  ['web', '网页'],
  ['client', '客户端'],
  ['api', '接口'],
  ['admin', '后台'],
  ['reseller', '分销'],
] as const

export type OrderSourceFilter = (typeof ORDER_SOURCE_FILTERS)[number][0]

export function isOrderSourceFilter(v: string | null): v is OrderSourceFilter {
  return ORDER_SOURCE_FILTERS.some(([k]) => k === v)
}

const SOURCE_NAMES: Record<OrderSource, string> = { '': '—', web: '网页', client: '客户端', api: '接口', admin: '后台', reseller: '分销' }

/** 列表「来源」一格的短名（记来源之前的旧单写「—」） */
export function orderSourceName(o: Pick<OrderRow, 'source'>): string {
  return SOURCE_NAMES[o.source]
}

/** 来源全称：短名后接明细（网页域名、客户端名），悬停与详情用 */
export function orderSourceText(o: Pick<OrderRow, 'source' | 'source_detail'>): string {
  const name = SOURCE_NAMES[o.source]
  return o.source !== '' && o.source_detail ? `${name} · ${o.source_detail}` : name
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

/** 来源：人工单按 manual_reason 判断（不是 kind），开单人账号删掉后 email 为 null；
 *  分销中心的单写「分销」，用户端的单后接下单来源（网页 · 域名 / 客户端 · 名称 / 接口），记来源之前的旧单只写「用户端下单」 */
function sourceLabel(o: Pick<OrderDetail, 'manual_reason' | 'created_by_email' | 'source' | 'source_detail'>): string {
  if (o.manual_reason !== null) return `人工开单 · ${o.created_by_email ?? '已删除的管理员'}`
  if (o.source === 'reseller') return orderSourceText(o)
  if (o.source === '' || o.source === 'admin') return '用户端下单'
  return `用户端下单 · ${orderSourceText(o)}`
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
  payment_refunded: '渠道先通知退款，没有开通，款项进待处理到账',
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
  return `${o.manual_reason === null ? '用户端下单' : '人工开单'} · ${agoText(relativeTime(o.created_at, now))}`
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

/** offline 是系统内置的线下收款渠道（accepting_new 恒 false），只读展示 */
export const isOffline = (p: Pick<Provider, 'code'>) => p.code === 'offline'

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

// ---------------------------------------------------------------------------
// 客户端识别规则（v1/settings/order-source）：弹窗里一行一条「名称=关键字」，限制与文案同后端 settings/service/order_source.go
// ---------------------------------------------------------------------------
export const CLIENT_UA_RULE_MAX = 50
const UA_NAME_MAX = 32
const UA_KEYWORD_MIN = 2
const UA_KEYWORD_MAX = 64
// eslint-disable-next-line no-control-regex -- 就是要找控制字符
const CONTROL = /[\u0000-\u001f\u007f]/

/** 规则 → 文本框原文（一行一条） */
export function formatClientUARules(rules: readonly ClientUARule[]): string {
  return rules.map((r) => `${r.name}=${r.keyword}`).join('\n')
}

/**
 * 文本框原文 → 规则与错误：空行跳过；每行在第一个「=」处分成名称与关键字（关键字里还能有「=」），两边去空白。
 * 错误写成「第 N 行：原因」，最多报前三处，免得提示比内容还长
 */
export function parseClientUARules(text: string): { rules: ClientUARule[]; error: string } {
  const rules: ClientUARule[] = []
  const problems: string[] = []
  const seen = new Set<string>()
  text.split(/\r?\n/).forEach((raw, i) => {
    const line = raw.trim()
    if (line === '') return
    const at = line.indexOf('=')
    if (at < 0) {
      problems.push(`第 ${i + 1} 行：要写成「名称=关键字」`)
      return
    }
    const rule = { name: line.slice(0, at).trim(), keyword: line.slice(at + 1).trim() }
    const why = clientUARuleProblem(rule, seen)
    if (why) problems.push(`第 ${i + 1} 行：${why}`)
    rules.push(rule)
  })
  if (rules.length > CLIENT_UA_RULE_MAX) problems.unshift(`客户端识别规则最多 ${CLIENT_UA_RULE_MAX} 条`)
  return { rules, error: problems.slice(0, 3).join('；') }
}

function clientUARuleProblem(r: ClientUARule, seen: Set<string>): string {
  const n = [...r.name].length
  if (n === 0) return '名称必填'
  if (n > UA_NAME_MAX) return `名称最多 ${UA_NAME_MAX} 个字`
  if (CONTROL.test(r.name)) return '名称里不能有控制字符'
  const k = [...r.keyword].length
  if (k < UA_KEYWORD_MIN) return `UA 关键字至少 ${UA_KEYWORD_MIN} 个字`
  if (k > UA_KEYWORD_MAX) return `UA 关键字最多 ${UA_KEYWORD_MAX} 个字`
  if (CONTROL.test(r.keyword)) return 'UA 关键字里不能有控制字符'
  const low = r.keyword.toLowerCase()
  if (seen.has(low)) return 'UA 关键字重复了'
  seen.add(low)
  return ''
}

/** 后端 422 的 fields（键形如 client_ua_rules.3.keyword）→「第 N 条：原因」；N 数的是去掉空行后的第几条，所以写「条」不写「行」 */
export function clientUARuleServerError(fields: Record<string, string>): string {
  return Object.entries(fields)
    .map(([key, msg]) => {
      const m = /^client_ua_rules\.(\d+)\./.exec(key)
      return m ? `第 ${Number(m[1]) + 1} 条：${msg}` : msg
    })
    .slice(0, 3)
    .join('；')
}
