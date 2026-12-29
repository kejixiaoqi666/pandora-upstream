import { describe, expect, it } from 'vitest'
import { ApiError } from '../../../core/api-error'
import { classifyFailure } from '../../actions'
import type { PlanRow, PriceRow } from '../plans/schemas'
import { LATE_KIND_LABELS, ageDays, lateFilterOf, lateFilterQuery, lateKindLabel, lateReason } from './arrears'
import {
  clientUARuleServerError,
  formatClientUARules,
  isOrderKindFilter,
  isOrderSourceFilter,
  orderSourceName,
  orderSourceText,
  parseClientUARules,
  nextOrderSort,
  channelLines,
  orderPlanText,
  parseOrderSort,
  canCancel,
  cancelReasonLabel,
  cancelReasonProblem,
  canMarkPaid,
  canQueryChannel,
  channelLabel,
  filterStatuses,
  filterCreatedBefore,
  isOrderFilter,
  methodLabel,
  deadlineLeft,
  markPaidEffect,
  markPaidToast,
  orderAmountFacts,
  orderMeta,
  orderBasicFacts,
  orderTimeFacts,
  payChannel,
  paymentLines,
  purchaseLimitErrors,
  purchaseLimitsBody,
  purchaseLimitsFormFrom,
  queriedView,
  reasonProblem,
  referenceProblem,
} from './logic'
import { adjustBody, adjustEffect, adjustmentView, adjustProblems, emptyAdjust, reverseReason, todayLocal } from './adjust'
import {
  belowMinimumText,
  emptyManual,
  manualBelowMinimum,
  manualBody,
  manualCreatedToast,
  manualProblems,
  previewParams,
  planChoiceGroups,
  priceChoices,
} from './manual-order'
import { ORDER_KIND_FILTERS } from './logic'
import { orderCycle, orderKindLabel, STALE_ORDER_SECONDS } from './order-view'
import {
  adjustmentSchema,
  cancelledSchema,
  latePaymentsSchema,
  manualCreatedSchema,
  markedPaidSchema,
  orderDetailSchema,
  orderQueriedSchema,
  type OrderDetail,
  type PaymentHistory,
} from './schemas'

const row = { provider_name: null, method: null, balance_applied: 0, total_amount: 2500 }

describe('orders', () => {
  it('maps the status segments to the multi-value status query (R63)', () => {
    expect(filterStatuses('pending')).toBe('pending_payment')
    expect(filterStatuses('paid')).toBe('paid,fulfilled')
    expect(filterStatuses('cancelled')).toBe('cancelled,expired')
    expect(filterStatuses('all')).toBeUndefined()
    expect(isOrderFilter('paid')).toBe(true)
    expect(isOrderFilter('refunded')).toBe(false)
    expect(isOrderFilter(null)).toBe(false)
  })

  it('「超时未支付」筛选（第 13 条）：待支付 + created_at 早于 now − 阈值，与侧栏徽标口径一致', () => {
    // 这一档存在、算作合法筛选；是待支付的一种，带 created_at 上界
    expect(isOrderFilter('stale')).toBe(true)
    expect(filterStatuses('stale')).toBe('pending_payment')
    const now = new Date('2026-12-06T12:00:00.000Z')
    // now − 1800 秒：下单早于这一刻的待支付单才算超时（与 Go StaleOrderAfter、侧栏徽标同口径）
    expect(filterCreatedBefore('stale', now)).toBe(new Date(now.getTime() - STALE_ORDER_SECONDS * 1000).toISOString())
    expect(filterCreatedBefore('stale', now)).toBe('2026-12-06T11:30:00.000Z')
    // 别的筛选不带上界，照旧列全部待支付（含刚下单的）
    expect(filterCreatedBefore('pending', now)).toBeUndefined()
    expect(filterCreatedBefore('all', now)).toBeUndefined()
  })

  it('falls back from the provider to balance, manual or a dash', () => {
    expect(channelLabel({ ...row, provider_name: '聚合收银台' })).toBe('聚合收银台')
    expect(channelLabel({ ...row, provider_name: '聚合收银台', method: 'alipay' })).toBe('聚合收银台 · 支付宝')
    expect(channelLabel({ ...row, balance_applied: 2500 })).toBe('余额')
    expect(channelLabel({ ...row, balance_applied: 1000 })).toBe('—')
    expect(channelLabel(row, true)).toBe('人工')
    expect(channelLabel({ ...row, total_amount: 0 })).toBe('—')
  })

  it('labels payment methods and pay channels', () => {
    expect(methodLabel('alipay')).toBe('支付宝')
    expect(methodLabel('wxpay')).toBe('微信支付')
    expect(methodLabel('offline')).toBe('线下收款')
    expect(methodLabel('usdt_trc20')).toBe('usdt_trc20')
    expect(payChannel('易支付', 'alipay')).toBe('易支付 · 支付宝')
    expect(payChannel('易支付', null)).toBe('易支付')
    expect(payChannel('线下收款', 'offline')).toBe('线下收款')
    const base = { balance_applied: 0, total_amount: 100 }
    expect(channelLines({ ...base, provider_name: 'USDT 收款（链上）', method: 'usdt.polygon' })).toEqual({ name: 'USDT 收款（链上）', sub: methodLabel('usdt.polygon') })
    expect(channelLines({ ...base, provider_name: '易支付', method: null })).toEqual({ name: '易支付', sub: '' })
    expect(channelLines({ ...base, provider_name: '线下收款', method: 'offline' })).toEqual({ name: '线下收款', sub: '' })
    expect(channelLines({ ...base, provider_name: null, method: null })).toEqual({ name: '—', sub: '' })
  })

  it('only offers mark-paid and cancel on unpaid orders', () => {
    expect(canMarkPaid({ status: 'pending_payment', payable_amount: 100 })).toBe(true)
    expect(canMarkPaid({ status: 'pending_payment', payable_amount: 0 })).toBe(false)
    expect(canCancel({ status: 'pending_payment' })).toBe(true)
    expect(canCancel({ status: 'paid' })).toBe(false)
    expect(canCancel({ status: 'expired' })).toBe(false)
  })

  const detail = (over: Partial<OrderDetail> = {}): OrderDetail =>
    orderDetailSchema.parse({
      id: 'o1',
      order_no: 'PD2609230001',
      user_email: 'user@example.test',
      kind: 'new',
      status: 'fulfilled',
      total_amount: 0,
      payable_amount: 0,
      paid_amount: 0,
      balance_applied: 0,
      created_at: '2026-09-23T10:00:00Z',
      paid_at: null,
      provider_code: null,
      provider_name: null,
      method: null,
      plan_name: '专业版',
      interval: 'month',
      interval_count: 1,
      item_count: 1,
      manual: true,
      source: 'admin',
      source_detail: '',
      user_id: 'u1',
      state_version: 3,
      subtotal_amount: 4500,
      discount_amount: 4500,
      coupon_id: null,
      manual_reason: '补偿一个月服务',
      created_by: 'a1',
      created_by_email: 'ops@example.test',
      subscription_id: null,
      expires_at: null,
      fulfilled_at: null,
      cancelled_at: null,
      expired_at: null,
      cancel_reason: null,
      updated_at: '2026-09-23T10:00:00Z',
      items: [],
      ...over,
    })

  it('builds amount and side facts with source and manual channel', () => {
    const amount = new Map(orderAmountFacts(detail()))
    // 买了什么打头；没抵扣余额就不写这一行，应付恒写
    expect(orderAmountFacts(detail())[0]).toEqual(['专业版 · 月付', '¥0.00'])
    expect(amount.get('优惠')).toBe('− ¥45.00')
    expect(amount.has('余额抵扣')).toBe(false)
    expect(amount.get('应付')).toBe('¥0.00')
    expect(new Map(orderAmountFacts(detail({ balance_applied: 500 }))).get('余额抵扣')).toBe('− ¥5.00')
    expect(amount.has('其中会员折扣')).toBe(false)
    expect(amount.has('币种')).toBe(false)

    const sideOf = (o: OrderDetail, at: Date) => [...orderBasicFacts(o), ...orderTimeFacts(o, at)]
    const side = sideOf(detail(), new Date('2026-09-23T10:00:00Z'))
    const sideMap = new Map(side.map((f) => [f.k, f.v]))
    expect(sideMap.get('来源')).toBe('人工开单 · ops@example.test')
    expect(sideMap.get('渠道')).toBe('人工')
    expect(sideMap.get('开单原因')).toBe('补偿一个月服务')
    const userFact = side.find((f) => f.k === '用户')
    expect(userFact?.userLink).toBe(true)

    const now = new Date('2026-09-23T10:04:00Z')
    const customerSide = sideOf(
      detail({ manual_reason: null, created_by_email: null, status: 'pending_payment', expires_at: '2026-09-23T10:30:00Z' }),
      now,
    )
    const customerMap = new Map(customerSide.map((f) => [f.k, f.v]))
    expect(customerMap.get('来源')).toBe('用户端下单')
    const sourceOf = (over: Partial<OrderDetail>) =>
      new Map(sideOf(detail({ manual_reason: null, created_by_email: null, ...over }), now).map((f) => [f.k, f.v])).get('来源')
    expect(sourceOf({ source: 'client', source_detail: 'Clash Verge' })).toBe('用户端下单 · 客户端 · Clash Verge')
    expect(sourceOf({ source: 'web', source_detail: 'panel.example.com' })).toBe('用户端下单 · 网页 · panel.example.com')
    expect(sourceOf({ source: 'api', source_detail: '' })).toBe('用户端下单 · 接口')
    // 分销单不是用户自己下的，只写分销与明细；记来源之前的旧单不带明细
    expect(sourceOf({ source: 'reseller', source_detail: 'panel.example.com' })).toBe('分销 · panel.example.com')
    expect(sourceOf({ source: '', source_detail: 'stale' })).toBe('用户端下单')
    expect(customerMap.get('渠道')).toBe('—')
    const deadline = customerSide.find((f) => f.k === '支付截止')
    expect(deadline).toBeDefined()
    expect(deadline?.hint).toBe('还剩 26 分钟')

    expect(new Map(sideOf(detail({ created_by_email: null }), now).map((f) => [f.k, f.v])).get('来源')).toBe(
      '人工开单 · 已删除的管理员',
    )
    const gone = new Map(sideOf(detail({ status: 'cancelled', cancelled_at: '2026-09-23T11:00:00Z', cancel_reason: 'account_deleted' }), now).map((f) => [f.k, f.v]))
    expect(gone.get('取消原因')).toBe('账号已注销')
    expect(new Map(sideOf(detail({ cancel_reason: '用户来信要求取消' }), now).map((f) => [f.k, f.v])).get('取消原因')).toBe('用户来信要求取消')
  })

  it('builds order meta for customer vs manual', () => {
    const now = new Date('2026-09-23T10:04:00Z')
    expect(orderMeta(detail({ manual_reason: null, created_at: '2026-09-23T10:00:00Z' }), now)).toBe('用户端下单 · 4 分钟前')
    expect(orderMeta(detail({ manual_reason: '对公开单', created_at: '2026-09-23T10:00:00Z' }), now)).toBe('人工开单 · 4 分钟前')
  })

  it('words payment deadline remaining time', () => {
    const now = new Date('2026-09-23T10:00:00Z')
    expect(deadlineLeft('2026-09-23T10:26:00Z', now)).toBe('还剩 26 分钟')
    expect(deadlineLeft('2026-09-23T11:05:00Z', now)).toBe('还剩 1 小时 5 分钟')
    expect(deadlineLeft('2026-09-23T12:00:00Z', now)).toBe('还剩 2 小时')
    expect(deadlineLeft('2026-09-23T10:00:30Z', now)).toBe('还剩 1 分钟')
    expect(deadlineLeft('2026-09-23T09:59:00Z', now)).toBe('已过截止时间')
  })

  it('builds mark-paid confirm and toast copy', () => {
    expect(markPaidEffect({ payable_amount: 1000, kind: 'new' })).toBe('确认已在线下收到 ¥10.00。订阅立即开通，不能撤回。')
    expect(markPaidEffect({ payable_amount: 1000, kind: 'topup' })).toContain('余额立即入账')
    expect(markPaidEffect({ payable_amount: 1000, kind: 'traffic_reset' })).toContain('本期流量立即清零')
    expect(markPaidToast('topup')).toBe('已标记为已支付，余额已入账')
    expect(markPaidToast('traffic_reset')).toBe('已标记为已支付，本期流量已清零')
    expect(markPaidToast('new')).toBe('已标记为已支付，订阅已开通')
  })

  it('merges intents with their payments and offline receipts into one list', () => {
    const h: PaymentHistory = {
      payment_intents: [
        { id: 'i1', provider_code: 'epay', provider_name: '聚合收银台', method: 'alipay', amount: 2500, surcharge_amount: 0, status: 'cancelled', provider_ref: null, expires_at: null, created_at: '2026-09-23T10:00:00Z', updated_at: '2026-09-23T10:00:00Z' },
        { id: 'i2', provider_code: 'epay', provider_name: '聚合收银台', method: 'wxpay', amount: 2500, surcharge_amount: 0, status: 'succeeded', provider_ref: 'EP1', expires_at: null, created_at: '2026-09-23T10:05:00Z', updated_at: '2026-09-23T10:05:00Z' },
      ],
      payments: [
        { id: 'p1', payment_intent_id: 'i2', provider_code: 'epay', provider_name: '聚合收银台', provider_payment_id: 'TX9', amount: 2500, surcharge_amount: 0, fee_amount: 15, status: 'succeeded', method: 'wxpay', paid_at: '2026-09-23T10:06:00Z' },
        { id: 'p2', payment_intent_id: null, provider_code: 'offline', provider_name: '线下收款', provider_payment_id: 'offline:ICBC-1', amount: 100, surcharge_amount: 0, fee_amount: 0, status: 'succeeded', method: 'offline', paid_at: '2026-09-23T11:00:00Z' },
      ],
    }
    expect(paymentLines(h).map((l) => [l.channel, l.ref, l.amount, l.label])).toEqual([
      ['聚合收银台 · 支付宝', '—', 2500, '已关闭'],
      ['聚合收银台 · 微信支付', 'TX9', 2500, '成功'],
      ['线下收款', 'offline:ICBC-1', 100, '人工确认'],
    ])
    expect(paymentLines({ payment_intents: [], payments: [] })).toEqual([])
  })
})

describe('write forms', () => {
  it('validates purchase limits like the backend and never turns an empty box into 0', () => {
    expect(purchaseLimitsFormFrom({ max_unpaid_orders: 3, max_subscriptions: 0 })).toEqual({ max_unpaid_orders: '3', max_subscriptions: '0' })
    expect(purchaseLimitErrors({ max_unpaid_orders: '0', max_subscriptions: ' 50 ' })).toEqual({})
    expect(purchaseLimitsBody({ max_unpaid_orders: '0', max_subscriptions: ' 50 ' })).toEqual({ max_unpaid_orders: 0, max_subscriptions: 50 })
    expect(purchaseLimitErrors({ max_unpaid_orders: '', max_subscriptions: '  ' })).toEqual({
      max_unpaid_orders: '必填（0 表示不限）',
      max_subscriptions: '必填（0 表示不限）',
    })
    expect(purchaseLimitErrors({ max_unpaid_orders: '-1', max_subscriptions: '51' })).toEqual({
      max_unpaid_orders: '未支付订单上限要在 0 到 50 之间（0 表示不限）',
      max_subscriptions: '订阅数上限要在 0 到 50 之间（0 表示不限）',
    })
    expect(purchaseLimitErrors({ max_unpaid_orders: '1.5', max_subscriptions: 'abc' })).toEqual({
      max_unpaid_orders: '未支付订单上限要在 0 到 50 之间（0 表示不限）',
      max_subscriptions: '订阅数上限要在 0 到 50 之间（0 表示不限）',
    })
  })

  it('checks reasons and references by characters like Go', () => {
    expect(reasonProblem('补偿', '开单原因')).toContain('至少 5 个字')
    expect(reasonProblem('  补偿一个月  ', '开单原因')).toBeNull()
    expect(reasonProblem('字'.repeat(501), '开单原因')).toContain('最多 500')
    expect(referenceProblem('   ')).toContain('凭证号')
    expect(referenceProblem('a'.repeat(129))).toContain('128')
    expect(referenceProblem(' ICBC-1 ')).toBeNull()
  })

  const price = (over: Partial<PriceRow>): PriceRow => ({ id: 'p', unit_amount: 2500, billing_interval: 'month', interval_count: 1, validity_days: null, status: 'active', created_at: '2026-01-01T00:00:00Z', ...over })
  const plan = (over: Partial<PlanRow>): PlanRow => ({
    id: 'pl',
    row_version: 1,
    code: 'std',
    name: '标准版',
    description: null,
    kind: 'subscription',
    traffic_reset: 'cycle',
    status: 'active',
    visibility: 'public',
    recommended: false,
    allow_new_purchase: true,
    allow_renewal: true,
    prices: [],
    traffic_bytes: null,
    max_devices: 3,
    max_conns: null,
    throttle_kbps: null,
    version: 1,
    draft_version: null,
    draft_version_id: null,
    pool_ids: [],
    reset: null,
    boosts: [],
    active_subscriptions: 0,
    node_count: 1,
    ...over,
  })

  it('groups active prices by plan and sorts subscription periods', () => {
    const groups = planChoiceGroups([
      plan({ prices: [price({ id: 'y', billing_interval: 'year', interval_count: 1, unit_amount: 19900 }), price({ id: 'm3', interval_count: 3, unit_amount: 7000 }), price({ id: 'm1' })] }),
      plan({ id: 'once', name: '一次性', kind: 'one_time', prices: [price({ id: 'o', billing_interval: 'one_time', validity_days: null, unit_amount: 9900 })] }),
      plan({ id: 'draft', status: 'draft', prices: [price({ id: 'd' })] }),
    ])
    expect(groups.map((g) => [g.planName, g.planKind])).toEqual([['标准版', 'subscription'], ['一次性', 'one_time']])
    expect(groups[0]!.prices.map((p) => p.period)).toEqual(['每月', '每季度', '每年'])
    expect(groups[1]!.prices[0]).toMatchObject({ period: '永久有效', value: 'once:o', planName: '一次性' })
  })

  it('offers only active prices of published plans sorted by period', () => {
    const choices = priceChoices([
      plan({ prices: [price({ id: 'a' }), price({ id: 'b', status: 'archived' }), price({ id: 'c', billing_interval: 'year', unit_amount: 19900 })] }),
      plan({ id: 'draft', status: 'draft', prices: [price({ id: 'd' })] }),
      plan({ id: 'nover', version: null, prices: [price({ id: 'e' })] }),
    ])
    expect(choices.map((c) => c.value)).toEqual(['pl:a', 'pl:c'])
    expect(choices[0]!.planName).toBe('标准版')
    expect(choices[0]!.label).toBe('标准版 · 每月 ¥25.00')
    expect(choices[1]!.label).toBe('标准版 · 每年 ¥199.00')
  })

  it('validates the manual order and only sends reference for offline', () => {
    expect(Object.keys(manualProblems(emptyManual(), null))).toEqual(['user_id', 'price_id', 'reason'])
    const form = { ...emptyManual({ id: 'u1', email: 'user@example.test' }), choice: 'pl:a', reason: '对公转账客户开单', reference: 'X' }
    const target = { kind: 'new' as const }
    expect(manualProblems(form, target)).toEqual({})
    expect(manualBody(form, target)).toEqual({ user_id: 'u1', plan_id: 'pl', price_id: 'a', reason: '对公转账客户开单', settlement: 'pending', target: { kind: 'new' } })
    const offline = { ...form, settlement: 'offline' as const, reference: '' }
    expect(manualProblems(offline, target)).toHaveProperty('reference')
    expect(manualBody({ ...offline, reference: ' ICBC-1 ' }, target)).toMatchObject({ settlement: 'offline', reference: 'ICBC-1' })
  })

  it('refuses to submit without a placement once user and price are chosen', () => {
    const form = { ...emptyManual({ id: 'u1', email: 'user@example.test' }), choice: 'pl:a', reason: '对公转账客户开单' }
    expect(manualProblems(form, null)).toEqual({ target: '先选这单落到哪一份' })
    expect(manualBody(form, null)).not.toHaveProperty('target')
    expect(manualProblems({ ...form, choice: '' }, null)).toEqual({ price_id: '选择套餐与周期' })
    expect(manualBody(form, { kind: 'renew', subscription_id: 's1' })).toHaveProperty('target', { kind: 'renew', subscription_id: 's1' })
  })

  it('asks for the placement preview only when user, plan and price are all chosen', () => {
    const form = { ...emptyManual({ id: 'u1', email: 'user@example.test' }), choice: 'pl:a' }
    expect(previewParams(emptyManual(), null)).toBeNull()
    expect(previewParams({ ...form, choice: '' }, null)).toBeNull()
    expect(previewParams({ ...form, user: null }, null)).toBeNull()
    expect(previewParams(form, null)).toEqual({ user_id: 'u1', plan_id: 'pl', price_id: 'a' })
    expect(previewParams(form, 'sub1')).toEqual({ user_id: 'u1', plan_id: 'pl', price_id: 'a', entry_subscription_id: 'sub1' })
  })

  it('validates a revenue adjustment and omits an empty effective date', () => {
    const today = '2026-09-24'
    expect(Object.keys(adjustProblems(emptyAdjust(), today))).toEqual(['amount', 'reason'])
    const f = { ...emptyAdjust(), amount: '-12.5', reason: '重复扣款退回' }
    expect(adjustProblems(f, today)).toEqual({})
    expect(adjustBody(f)).toEqual({ amount: -1250, reason: '重复扣款退回' })
    expect(adjustProblems({ ...f, effectiveOn: '2026-09-25' }, today)).toHaveProperty('effective_on')
    expect(adjustBody({ ...f, effectiveOn: '2026-09-01' })).toHaveProperty('effective_on', '2026-09-01')
    expect(adjustProblems({ ...f, amount: '20000000000.01' }, today)).toHaveProperty('amount')
    expect(todayLocal(new Date(2026, 0, 5))).toBe('2026-01-05')
    // 金额下面的一句要说对方向：正负号填反是这张表单最容易犯的错
    expect(adjustEffect('312.4')).toBe('收入增加 ¥312.40')
    expect(adjustEffect('-12')).toBe('收入减少 ¥12.00')
    expect(adjustEffect('')).toBe('减少收入填负数，如 -12')
  })
})

describe('late payments, providers and adjustments', () => {
  it('labels the archived-plan case and its cancel reason (10-16)', () => {
    expect(LATE_KIND_LABELS.archived_plan).toBe('套餐归档后到账')
    expect(cancelReasonLabel('plan_archived')).toBe('套餐已归档，实付已转入用户余额')
    expect(LATE_KIND_LABELS.refund_before_success).toBe('退款通知先于付款到账')
    expect(cancelReasonLabel('payment_refunded')).toBe('渠道先通知退款，没有开通，款项进待处理到账')
    expect(cancelReasonLabel('user_cancelled')).toBe('用户自己取消')
    expect(cancelReasonLabel('expired')).toBe('超时未支付')
    expect(cancelReasonLabel('admin_cancelled')).toBe('管理员取消')
    expect(cancelReasonLabel('管理员填的原话')).toBe('管理员填的原话')
    // 取消原因选填（11-10 起）：空的放行，只拦超过 500 字
    expect(cancelReasonProblem('')).toBeNull()
    expect(cancelReasonProblem('短')).toBeNull()
    expect(cancelReasonProblem('长'.repeat(501))).toBe('原因最多 500 个字')
  })

  it('words late cases and filter query helpers', () => {
    expect(lateReason({ case_kind: 'released_order', order_no: 'PD1' })).toBe('订单取消后到账 · PD1')
    expect(lateKindLabel('excess_capture')).toBe('超额扣款')
    expect(lateFilterOf(null)).toBe('suspense')
    expect(lateFilterOf('all')).toBe('all')
    expect(lateFilterOf('nope')).toBe('suspense')
    expect(lateFilterOf('refunded')).toBe('refunded')
    expect(lateFilterQuery('refunded')).toBe('refunded')
    expect(lateFilterQuery('suspense')).toBeUndefined()
    expect(lateFilterQuery('all')).toBe('all')
    expect(ageDays('2026-09-20T12:00:00Z', new Date('2026-09-24T11:00:00Z'))).toBe(3)
  })

  it('warns before submit from what preview says (due / below_minimum / min_payment), without reading channels', () => {
    const below = { due: 2500, below_minimum: true }
    expect(manualBelowMinimum('pending', below, 3000)).toEqual({ due: 2500, min: 3000 })
    expect(manualBelowMinimum('grant', below, 3000)).toBeNull()
    expect(manualBelowMinimum('offline', below, 3000)).toBeNull()
    expect(manualBelowMinimum('pending', { due: 0, below_minimum: false }, 3000)).toBeNull()
    expect(manualBelowMinimum('pending', undefined, 3000)).toBeNull()
    expect(manualBelowMinimum('pending', below, undefined)).toBeNull()
    expect(belowMinimumText({ due: 30, min: 100 })).toBe('这单应付 ¥0.30，低于支付渠道的最低付款额 ¥1.00，用户没法在线付。请改用「赠送」或「线下已收款」')
  })

  it('lands the server-side below-minimum 422 on the settlement field by its fields, not its wording', () => {
    const e = new ApiError({ status: 422, code: 'validation_failed', message: '随便哪句话', fields: { settlement: '应付金额低于支付渠道的最低付款额' } })
    expect(classifyFailure(e, true)).toEqual({ kind: 'fields', fields: { settlement: '应付金额低于支付渠道的最低付款额' } })
  })

  it('shows adjustments and defaults the reversal reason', () => {
    const a = adjustmentSchema.parse({ id: 'a', amount: -1200, reason: '重复扣款退回', effective_on: '2026-09-18', created_by: 'u', created_by_email: null, created_at: '2026-09-18T10:40:00Z', reversed: false })
    expect(adjustmentView(a)).toMatchObject({ amount: '−¥12.00', tone: 'danger', state: 'open' })
    expect(adjustmentView(a).meta).toMatch(/^已删除的账号 · /)
    expect(adjustmentView({ ...a, reversed: true }).state).toBe('reversed')
    expect(adjustmentView({ ...a, reversal_of: 'b' }).state).toBe('reversal')
    expect(reverseReason(a)).toBe('冲销：重复扣款退回')
    expect([...reverseReason({ reason: '长'.repeat(500) })]).toHaveLength(500)
  })
})

describe('schemas', () => {
  it('accepts omitempty keys as absent and rejects unknown enums', () => {
    expect(cancelledSchema.parse({ order: { order_id: 'o', status: 'cancelled', state_version: 2, already_terminal: true }, already_terminal: true }).order.cancelled_at).toBeUndefined()
    const late = { cases: [{ id: 'c', case_kind: 'released_order', status: 'suspense', amount: 100, order_no: 'PD1', order_status: 'cancelled', user_id: 'u', user_email: 'user@example.test', received_at: '2026-09-20T00:00:00Z' }], total: 1, pending_amount: 100 }
    expect(latePaymentsSchema.parse(late).cases[0]!.resolved_at).toBeUndefined()
    expect(latePaymentsSchema.safeParse({ ...late, cases: [{ ...late.cases[0], case_kind: 'overdue' }] }).success).toBe(false)
    expect(latePaymentsSchema.safeParse({ cases: [], total: 0, pending_amount: 'x' }).success).toBe(false)
  })

  it('reads the snake_case mark-paid response (R2)', () => {
    expect(markedPaidSchema.safeParse({ processed: true, already_handled: false, payment_id: 'p', subscription_id: 's', ledger_txn_id: 'l' }).success).toBe(true)
    expect(markedPaidSchema.safeParse({ Processed: true, AlreadyHandled: false, PaymentID: 'p', SubscriptionID: 's', LedgerTxnID: 'l' }).success).toBe(false)
  })
})

describe('channel query (PAY-009)', () => {
  it('offers the query only on unfinished orders that went to a channel', () => {
    expect(canQueryChannel({ status: 'pending_payment', provider_code: 'epay' })).toBe(true)
    expect(canQueryChannel({ status: 'pending_payment', provider_code: null })).toBe(false)
    expect(canQueryChannel({ status: 'pending_payment', provider_code: 'offline' })).toBe(false)
    for (const status of ['paid', 'fulfilled', 'cancelled', 'expired'] as const) expect(canQueryChannel({ status, provider_code: 'epay' })).toBe(false)
  })

  it('reads the query response and says what happened', () => {
    const base = { order_id: 'o', order_no: 'PD1', provider_code: 'epay', channel_status: 'paid', reconciled: true, already_recorded: false, order_status: 'fulfilled' }
    const r = orderQueriedSchema.parse(base)
    expect(r.quarantine_kind).toBeUndefined()
    expect(queriedView(r)).toMatchObject({ tone: 'ok' })
    expect(queriedView(r).text).toContain('补记')
    expect(queriedView({ ...r, reconciled: false, already_recorded: true }).tone).toBe('info')
    // 此前已入账、当时进了挂账（后端「已入账」也带 quarantine_kind）：说清进了待处理到账
    const earlier = queriedView({ ...r, reconciled: false, already_recorded: true, quarantine_kind: 'excess_capture', order_status: 'fulfilled' })
    expect(earlier.tone).toBe('warn')
    expect(earlier.text).toContain('此前已经入账')
    expect(earlier.text).toContain('待处理到账')
    const late = orderQueriedSchema.parse({ ...base, quarantine_kind: 'released_order', order_status: 'cancelled' })
    expect(queriedView(late)).toMatchObject({ tone: 'warn' })
    expect(queriedView(late).text).toContain('待处理到账')
    // 状态名本身带「已」（已取消、已支付），不再拼成「订单已已取消」
    expect(queriedView(late).text).toContain('订单状态是「已取消」')
    expect(queriedView(late).text).not.toContain('已已')
    expect(queriedView({ ...late, order_status: 'expired' }).text).toContain('订单状态是「超时取消」')
    expect(queriedView({ ...r, channel_status: 'unpaid', reconciled: false, order_status: 'pending_payment' }).text).toContain('尚未付款')
    expect(queriedView({ ...r, channel_status: 'not_found', reconciled: false, order_status: 'pending_payment' }).text).toContain('没有这笔订单的付款记录')
    expect(orderQueriedSchema.safeParse({ ...base, channel_status: 'error' }).success).toBe(false)
    expect(orderQueriedSchema.safeParse({ ...base, quarantine_kind: 'overdue' }).success).toBe(false)
  })
})

describe('manualCreatedToast', () => {
  const base = { order_id: 'o1', order_no: 'NO1', discount_amount: 0, total_amount: 1000, balance_applied: 0, payable_amount: 1000, status: 'fulfilled' as const }
  it('新开一份：说明新开了一份订阅', () => {
    expect(manualCreatedToast(base, 'grant')).toBe('订单 NO1 已赠送开通，已新开一份订阅')
    expect(manualCreatedToast(base, 'offline', 'new')).toBe('订单 NO1 已按线下收款入账，已新开一份订阅')
    expect(manualCreatedToast(base, 'pending', 'new')).toContain('等待用户在 30 分钟内支付')
  })
  it('续一期：说明订阅链接不变', () => {
    expect(manualCreatedToast(base, 'grant', 'renew')).toBe('订单 NO1 已赠送续期，订阅链接不变')
    expect(manualCreatedToast(base, 'offline', 'renew')).toBe('订单 NO1 已按线下收款入账，订阅已续期，链接不变')
    expect(manualCreatedToast(base, 'pending', 'renew')).toBe('订单 NO1 已创建（续费），等待用户在 30 分钟内支付')
  })
  it('叠加：说明叠加到原订阅', () => {
    expect(manualCreatedToast(base, 'pending', 'stack')).toBe('订单 NO1 已创建（叠加到原订阅），等待用户在 30 分钟内支付')
    expect(manualCreatedToast(base, 'offline', 'stack')).toBe('订单 NO1 已按线下收款入账，已叠加到原订阅，链接不变')
    expect(manualCreatedToast(base, 'grant', 'stack')).toBe('订单 NO1 已赠送，已叠加到原订阅，链接不变')
  })
  it('落成原订阅上的换套餐：说明链接不变与退回余额的金额', () => {
    const changed = manualCreatedSchema.parse({ ...base, proration_credit: 995, balance_refund: 995 })
    expect(manualCreatedToast(changed, 'grant', 'change')).toBe('订单 NO1 已在原订阅上换套餐，订阅链接不变，原套餐剩余价值 ¥9.95 已退回余额')
    expect(manualCreatedToast({ ...changed, balance_refund: 0 }, 'offline', 'change')).toBe('订单 NO1 已在原订阅上换套餐，订阅链接不变')
    expect(manualCreatedToast({ ...changed, status: 'pending_payment', balance_refund: 0 }, 'pending', 'change')).toContain('在原订阅上换套餐')
    expect(manualCreatedToast(base, 'grant', 'change')).toBe('订单 NO1 已在原订阅上换套餐，订阅链接不变')
  })
})

describe('订单列表的类型筛选与排序', () => {
  it('类型下拉：缺省全部，只认后端的订单种类', () => {
    expect(isOrderKindFilter('renewal')).toBe(true)
    expect(isOrderKindFilter('all')).toBe(true)
    expect(isOrderKindFilter('addon')).toBe(false)
    expect(isOrderKindFilter(null)).toBe(false)
  })

  it('排序参数：缺省按创建时间新的在前，非法值退回缺省', () => {
    expect(parseOrderSort(null, null)).toEqual({ key: 'created', dir: 'desc' })
    expect(parseOrderSort('amount', 'asc')).toEqual({ key: 'amount', dir: 'asc' })
    expect(parseOrderSort('bogus', 'sideways')).toEqual({ key: 'created', dir: 'desc' })
  })

  it('点表头：同列翻转，换列从大到小', () => {
    expect(nextOrderSort({ key: 'created', dir: 'desc' }, 'created')).toEqual({ key: 'created', dir: 'asc' })
    expect(nextOrderSort({ key: 'created', dir: 'asc' }, 'amount')).toEqual({ key: 'amount', dir: 'desc' })
  })

  it('套餐列与周期列：充值单没有套餐与周期', () => {
    expect(orderPlanText({ plan_name: '', item_count: 1 })).toBe('—')
    expect(orderPlanText({ plan_name: '标准版', item_count: 1 })).toBe('标准版')
    expect(orderPlanText({ plan_name: '标准版', item_count: 3 })).toBe('标准版 等 3 项')
    expect(orderCycle({ interval: 'month', interval_count: 1 })).toBe('月付')
    expect(orderCycle({ interval: 'month', interval_count: 3 })).toBe('季付')
    expect(orderCycle({ interval: 'month', interval_count: 6 })).toBe('半年付')
    expect(orderCycle({ interval: 'month', interval_count: 12 })).toBe('年付')
    expect(orderCycle({ interval: 'month', interval_count: 5 })).toBe('5 个月')
    expect(orderCycle({ interval: 'year', interval_count: 1 })).toBe('年付')
    expect(orderCycle({ interval: 'year', interval_count: 2 })).toBe('2 年')
    expect(orderCycle({ interval: 'one_time', interval_count: 1 })).toBe('一次性')
    expect(orderCycle({ interval: '', interval_count: 0 })).toBe('')
    expect(orderKindLabel('upgrade')).toBe('变更套餐')
    // 筛选里能选的类型，列表和详情都得有同样的中文名
    for (const [kind, label] of ORDER_KIND_FILTERS) if (kind !== 'all') expect(orderKindLabel(kind)).toBe(label)
  })
})

describe('订单详情右栏', () => {
  const base = orderDetailSchema.parse({
    id: 'o1', order_no: 'PD2609230001', user_email: 'user@example.test', kind: 'renewal', status: 'fulfilled',
    total_amount: 4500, payable_amount: 4500, paid_amount: 4500, balance_applied: 0,
    created_at: '2026-09-23T10:00:00Z', paid_at: '2026-09-23T10:02:00Z', provider_code: 'p', provider_name: '支付宝', method: 'alipay',
    plan_name: '专业版', interval: 'quarter', interval_count: 1, item_count: 1, manual: false,
    source: 'web', source_detail: 'panel.example.com',
    user_id: 'u1', state_version: 4, subtotal_amount: 4500, discount_amount: 0, coupon_id: null, manual_reason: null,
    created_by: null, created_by_email: null, subscription_id: 's1', expires_at: null,
    fulfilled_at: '2026-09-23T10:02:05Z', cancelled_at: null, expired_at: null, cancel_reason: null,
    updated_at: '2026-09-23T10:02:05Z', items: [],
  })

  it('用户打头并带链接，周期不重复写', () => {
    const facts = orderBasicFacts(base)
    expect(facts.map((f) => f.k)).toEqual(['用户', '类型', '渠道', '来源'])
    expect(facts.find((f) => f.k === '用户')?.userLink).toBe(true)
  })

  it('时间按先后列，没发生的不列；最后更新只在与前面都不同时才写', () => {
    const keysOf = (o: OrderDetail) => orderTimeFacts(o, new Date('2026-09-23T11:00:00Z')).map((f) => f.k)
    expect(keysOf(base)).toEqual(['下单时间', '支付时间', '开通时间'])
    expect(keysOf({ ...base, updated_at: '2026-09-23T10:30:00Z' })).toEqual(['下单时间', '支付时间', '开通时间', '最后更新'])
  })
})

describe('下单来源与客户端识别规则', () => {
  it('列表短名与全称：旧单写「—」且不带明细', () => {
    expect(orderSourceName({ source: 'client' })).toBe('客户端')
    expect(orderSourceText({ source: 'client', source_detail: 'Clash Verge' })).toBe('客户端 · Clash Verge')
    expect(orderSourceText({ source: 'api', source_detail: '' })).toBe('接口')
    expect(orderSourceText({ source: '', source_detail: 'x' })).toBe('—')
    expect(isOrderSourceFilter('reseller')).toBe(true)
    expect(isOrderSourceFilter('')).toBe(false)
  })

  it('一行一条：在第一个「=」处分开，两边去空白，空行跳过', () => {
    const { rules, error } = parseClientUARules(' Clash Verge = clash-verge \n\nSing=sing-box=1.9\r\n')
    expect(error).toBe('')
    expect(rules).toEqual([
      { name: 'Clash Verge', keyword: 'clash-verge' },
      { name: 'Sing', keyword: 'sing-box=1.9' },
    ])
    expect(parseClientUARules(formatClientUARules(rules)).rules).toEqual(rules)
  })

  it('错误按原文行号报，最多三处；关键字不分大小写去重', () => {
    const { error } = parseClientUARules('A=clash\n\nB=CLASH\nnoeq\nC=x\nD=')
    expect(error).toBe('第 3 行：UA 关键字重复了；第 4 行：要写成「名称=关键字」；第 5 行：UA 关键字至少 2 个字')
    expect(parseClientUARules(Array.from({ length: 51 }, (_, i) => `n${i}=kw${i}`).join('\n')).error).toBe('客户端识别规则最多 50 条')
  })

  it('后端 fields 按条数报（下标从 0 起）', () => {
    expect(clientUARuleServerError({ 'client_ua_rules.2.keyword': 'UA 关键字重复了' })).toBe('第 3 条：UA 关键字重复了')
  })
})
