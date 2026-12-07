import { describe, expect, it } from 'vitest'
import { ApiError } from '../../../core/api'
import { classifyFailure } from '../../actions'
import type { PlanRow, PriceRow } from '../plans/schemas'
import { formatDateTime } from '../../../core/format'
import {
  providerTestText,
  secretLine,
  moveCode,
  LATE_KIND_LABELS,
  isOrderKindFilter,
  nextOrderSort,
  channelLines,
  orderPlanText,
  parseOrderSort,
  adapterLabel,
  adjustBody,
  adjustmentView,
  adjustProblems,
  ageDays,
  belowMinimumText,
  canCancel,
  cancelReasonLabel,
  cancelReasonProblem,
  canMarkPaid,
  canQueryChannel,
  channelLabel,
  effectiveMethods,
  emptyAdjust,
  emptyManual,
  credentialLabels,
  emptyProviderForm,
  feeLabel,
  filterStatuses,
  filterCreatedBefore,
  STALE_ORDER_SECONDS,
  isEditableProvider,
  isOrderFilter,
  lateFilterOf,
  lateFilterQuery,
  lateKindLabel,
  lateReason,
  manualBelowMinimum,
  manualBody,
  manualCreatedToast,
  manualProblems,
  methodLabel,
  minAmountHint,
  minAmountText,
  deadlineLeft,
  markPaidConfirm,
  markPaidToast,
  orderAmountFacts,
  orderMeta,
  orderBasicFacts,
  orderTimeFacts,
  payChannel,
  paymentLines,
  parseFeeFixed,
  parseFeePercent,
  parseMinAmount,
  previewParams,
  planChoiceGroups,
  priceChoices,
  purchaseLimitErrors,
  purchaseLimitsBody,
  purchaseLimitsFormFrom,
  providerBody,
  providerFormFrom,
  providerKind,
  providerMode,
  providerProblems,
  providerRowEntries,
  queriedView,
  providerNote,
  providerTag,
  commonMinAmount,
  rateLabel,
  reasonProblem,
  referenceProblem,
  reverseReason,
  todayLabel,
  todayLocal,
  toggleBody,
  isMethodCode,
  parseMethods,
  setMethodsText,
} from './logic'
import { orderCycle, orderKindLabel } from './order-view'
import { adjustmentSchema, cancelledSchema, latePaymentsSchema, manualCreatedSchema, markedPaidSchema, orderDetailSchema, orderQueriedSchema, type OrderDetail, type PaymentHistory, type Provider } from './schemas'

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
    expect(amount.get('内容')).toBe('专业版 · 月付')
    expect(amount.get('优惠')).toBe('− ¥45.00')
    expect(amount.get('余额抵扣')).toBe('¥0.00')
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
    const base = { order_no: 'PD1', payable_amount: 1000 }
    expect(markPaidConfirm({ ...base, kind: 'new' }, ' ICBC-1 ')).toBe(
      'PD1 · ¥10.00，凭证 ICBC-1。订阅将立即开通。同一张凭证不能用于别的订单。',
    )
    expect(markPaidConfirm({ ...base, kind: 'topup' }, 'R1')).toContain('余额立即入账。')
    expect(markPaidConfirm({ ...base, kind: 'traffic_reset' }, 'R1')).toContain('这一份的本期流量将立即清零。')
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
  })
})

describe('late payments, providers and adjustments', () => {
  it('labels the archived-plan case and its cancel reason (10-16)', () => {
    expect(LATE_KIND_LABELS.archived_plan).toBe('套餐归档后到账')
    expect(cancelReasonLabel('plan_archived')).toBe('套餐已归档，实付已转入用户余额')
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

  const provider = (over: Partial<Provider>): Provider => ({
    id: 'x',
    code: 'epay',
    adapter: 'epay',
    display_name: '聚合收银台',
    enabled: true,
    accepting_new: true,
    has_credentials: true,
    base_url: '',
    notify_domain: '',
    submit_path: '/submit.php',
    api_path: '/api.php',
    methods: ['alipay', 'wxpay'],
    default_method: 'alipay',
    allow_private_host: false,
    min_amount: 100,
    fee_fixed: 0,
    fee_percent: '0.00',
    has_webhook_secret: false,
    key_info: null,
    webhook_secret_info: null,
    merchant_id: '1001',
    notify_url: 'https://pay.example.test/v1/webhooks/payments/epay',
    today: 0,
    success_rate_24h: null,
    last_callback_at: null,
    ...over,
  })

  it('maps the switch to accepting_new and full stop to enabled (PAY-009)', () => {
    expect(providerMode(provider({}))).toBe('on')
    expect(providerMode(provider({ accepting_new: false }))).toBe('paused')
    expect(providerMode(provider({ enabled: false, accepting_new: true }))).toBe('off')
    expect(toggleBody('on')).toEqual({ enabled: true, accepting_new: true })
    expect(toggleBody('paused')).toEqual({ enabled: true, accepting_new: false })
    expect(toggleBody('off')).toEqual({ enabled: false, accepting_new: false })
  })

  it('formats the provider card stats and note', () => {
    const now = new Date('2026-09-24T12:00:00Z')
    expect(todayLabel(581200)).toBe('¥5,812.00')
    expect(rateLabel(0.9724)).toBe('97.2%')
    expect(rateLabel(null)).toBe('—')
    const kind = '易支付'
    const methods = ' · 支付宝 / 微信支付'
    expect(providerNote(provider({ accepting_new: false, has_credentials: false }), now)).toEqual({ text: `${kind}${methods} · 最低付款 ¥1.00 · 尚无回调`, tone: 'neutral' })
    expect(providerNote(provider({ last_callback_at: '2026-09-24T11:50:00Z' }), now)).toEqual({ text: `${kind}${methods} · 最低付款 ¥1.00 · 最近回调 10 分钟前`, tone: 'neutral' })
    // 最低付款等于各渠道的常见值时不写
    expect(providerNote(provider({ last_callback_at: '2026-09-24T11:50:00Z' }), now, 100).text).toBe(`${kind}${methods} · 最近回调 10 分钟前`)
    expect(providerNote(provider({ min_amount: 0, last_callback_at: '2026-09-24T11:50:00Z' }), now).text).toBe(`${kind}${methods} · 最近回调 10 分钟前`)
    expect(providerNote(provider({ enabled: false }), now).tone).toBe('danger')
    expect(providerNote(provider({ enabled: false }), now).text).toContain('回调也不处理')
    expect(providerNote(provider({ code: 'offline' }), now).text).toBe('内置')
  })

  it('最低付款的常见值：至少两个渠道相同、出现最多的那个；线下收款不算', () => {
    expect(commonMinAmount([provider({ min_amount: 100 }), provider({ min_amount: 100 }), provider({ min_amount: 500 })])).toBe(100)
    expect(commonMinAmount([provider({ min_amount: 100 }), provider({ min_amount: 500 })])).toBeNull()
    expect(commonMinAmount([provider({ min_amount: 100 }), provider({ code: 'offline', min_amount: 100 })])).toBeNull()
    expect(commonMinAmount([])).toBeNull()
  })

  it('builds provider status tags for the channel table', () => {
    // 常态不标；停止收新单看开关，不另标；最多一个标签，取最要紧的
    expect(providerTag(provider({}))).toBeNull()
    expect(providerTag(provider({ accepting_new: false }))).toBeNull()
    expect(providerTag(provider({ accepting_new: false, has_credentials: false }))).toEqual({ label: '未配置凭据', tone: 'warn' })
    expect(providerTag(provider({ enabled: false, has_credentials: false }))).toEqual({ label: '已完全停用', tone: 'danger' })
    expect(providerTag(provider({ adapter: 'btcpay', has_webhook_secret: false }))).toEqual({ label: '缺 Webhook 密钥', tone: 'warn' })
    expect(providerTag(provider({ code: 'offline' }))).toBeNull()
  })

  it('lists every row action in the ⋯ menu and says why the unavailable ones cannot run', () => {
    const rows = [provider({ id: 'a', code: 'epay' }), provider({ id: 'b', code: 'epay2', has_credentials: false, notify_url: '' }), provider({ id: 'c', code: 'offline' })]
    const first = providerRowEntries(rows[0]!, rows)
    expect(first.map((e) => [e.key, e.reason])).toEqual([
      ['up', '已在最前'],
      ['down', null],
      ['test', null],
      ['copyUrl', null],
      ['off', null],
    ])
    const second = providerRowEntries(rows[1]!, rows.slice(0, 2))
    expect(second.find((e) => e.key === 'down')?.reason).toBe('已在最后')
    expect(second.find((e) => e.key === 'test')?.reason).toBe('还没配置凭据')
    expect(second.find((e) => e.key === 'copyUrl')?.reason).toBe('还没有回调地址')
    expect(providerRowEntries(provider({ enabled: false }), rows).find((e) => e.key === 'off')?.reason).toBe('已经停用')
    expect(providerRowEntries(rows[2]!, rows)).toEqual([])
  })

  it('labels provider kind', () => {
    expect(providerKind(provider({ code: 'offline', adapter: 'offline' }))).toBe('内置')
    expect(providerKind(provider({ adapter: 'epay' }))).toBe('易支付')
  })

  it('prefills the provider form with the stored credentials and falls back to default_method', () => {
    expect(effectiveMethods(provider({ methods: [], default_method: 'alipay' }))).toEqual(['alipay'])
    expect(effectiveMethods(provider({ methods: [], default_method: '' }))).toEqual([])
    expect(isEditableProvider(provider({}))).toBe(true)
    expect(isEditableProvider(provider({ code: 'offline', adapter: 'offline' }))).toBe(false)
    expect(isEditableProvider(provider({ adapter: 'btcpay' }))).toBe(true)
    expect(emptyProviderForm()).toMatchObject({ adapter: 'epay', fee_fixed: '0', fee_percent: '0', webhook_secret: '' })
    expect(emptyProviderForm('btcpay')).toMatchObject({ display_name: 'BTCPay', methods: [], webhook_secret: '' })
    const legacy = providerFormFrom(provider({ methods: [], default_method: 'wxpay', submit_path: '', base_url: 'https://pay.example.com' }))
    expect(legacy).toMatchObject({ methods: ['wxpay'], default_method: 'wxpay', submit_path: '/submit.php', merchant_id: '1001', key: '', webhook_secret: '' })
  })

  it('edits the minimum payment in yuan and sends it in cents (min_amount)', () => {
    expect(parseMinAmount('1')).toBe(100)
    expect(parseMinAmount(' ¥0.50 ')).toBe(50)
    expect(parseMinAmount('1000')).toBe(100_000)
    expect(parseMinAmount('1000.01')).toBeNull()
    expect(parseMinAmount('0')).toBeNull()
    expect(parseMinAmount('0.001')).toBeNull()
    expect(parseMinAmount('-1')).toBeNull()
    expect(parseMinAmount('')).toBeNull()
    expect(minAmountText(100)).toBe('1.00')
    expect(emptyProviderForm().min_amount).toBe('1.00')
    expect(providerFormFrom(provider({ min_amount: 250 })).min_amount).toBe('2.50')
    expect(providerFormFrom(provider({ min_amount: 0 })).min_amount).toBe('1.00')
    const good = { ...emptyProviderForm(), code: 'epay2', base_url: 'https://pay.example.com', merchant_id: '1001', key: 'k' }
    expect(providerProblems({ ...good, min_amount: '0' }, 'create').min_amount).toBeDefined()
    expect(providerProblems({ ...good, min_amount: '1.5' }, 'create')).toEqual({})
    expect(providerBody({ ...good, min_amount: '1.5' }, 'create')).toMatchObject({ min_amount: 150 })
    expect(providerBody({ ...good, min_amount: '3' }, 'edit')).toMatchObject({ min_amount: 300 })
  })

  it('leaves the minimum payment out when blank: edit keeps the old value, create uses ¥1.00, never sends 0', () => {
    const good = { ...emptyProviderForm(), code: 'epay2', base_url: 'https://pay.example.com', merchant_id: '1001', key: 'k' }
    expect(providerProblems({ ...good, min_amount: '  ' }, 'create')).toEqual({})
    expect(providerProblems({ ...good, min_amount: '' }, 'edit')).toEqual({})
    expect(providerBody({ ...good, min_amount: '' }, 'edit')).not.toHaveProperty('min_amount')
    expect(providerBody({ ...good, min_amount: '' }, 'create')).not.toHaveProperty('min_amount')
    expect(providerProblems({ ...good, min_amount: '0' }, 'edit').min_amount).toBeDefined()
    expect(providerBody({ ...good, min_amount: '0' }, 'edit')).not.toHaveProperty('min_amount')
    expect(minAmountHint('edit')).toContain('留空表示不改')
    expect(minAmountHint('create')).toContain('留空按默认 ¥1.00')
  })

  it('parses fees and builds btcpay bodies', () => {
    expect(parseFeeFixed('')).toBe(0)
    expect(parseFeeFixed('0.30')).toBe(30)
    expect(parseFeeFixed('1000')).toBe(100_000)
    expect(parseFeeFixed('1000.01')).toBeNull()
    expect(parseFeeFixed('0.001')).toBeNull()
    expect(parseFeePercent('')).toBe('0')
    expect(parseFeePercent('2.5%')).toBe('2.5')
    expect(parseFeePercent('100')).toBe('100')
    expect(parseFeePercent('100.01')).toBeNull()
    expect(feeLabel({ fee_fixed: 0, fee_percent: '0.00' })).toBe('')
    expect(feeLabel({ fee_fixed: 150, fee_percent: '2.50' })).toBe('向用户加收 2.5% + ¥1.50')
    const btcpay = {
      ...emptyProviderForm('btcpay'),
      code: 'b1',
      base_url: 'https://btcpay.example.com',
      merchant_id: 's1',
      key: 'k1',
      webhook_secret: 'hook',
    }
    expect(providerBody(btcpay, 'create')).toMatchObject({ adapter: 'btcpay', webhook_secret: 'hook' })
    expect(providerBody(btcpay, 'create')).not.toHaveProperty('submit_path')
    expect(providerProblems(btcpay, 'create')).toEqual({})
    expect(providerProblems({ ...btcpay, webhook_secret: '' }, 'create').webhook_secret).toBe('必填')
    expect(providerProblems({ ...btcpay, webhook_secret: '' }, 'edit').webhook_secret).toBe('必填')
    expect(providerProblems(btcpay, 'edit')).toEqual({})
    // 编辑：密钥与 Webhook 密钥只写不读，已配置的留空 = 不改；还没配过的要填；改了站点地址要重填密钥
    const saved = { hasCredentials: true, hasWebhookSecret: true, baseURL: btcpay.base_url }
    const blank = { ...btcpay, key: '', webhook_secret: '' }
    expect(providerProblems(blank, 'edit', saved)).toEqual({})
    expect(providerProblems(blank, 'edit', { ...saved, hasWebhookSecret: false })).toEqual({ webhook_secret: '该渠道还没有 Webhook 密钥，需填写' })
    expect(providerProblems({ ...blank, merchant_id: '' }, 'edit', { ...saved, hasCredentials: false })).toMatchObject({ merchant_id: '该渠道还没有商户号，需填写', key: '该渠道还没有密钥，需填写' })
    expect(providerProblems({ ...blank, base_url: 'https://btcpay2.example.com' }, 'edit', saved)).toEqual({ key: '改了站点地址，需要重新填写密钥' })
    expect(providerProblems({ ...btcpay, webhook_secret: '', base_url: 'https://btcpay2.example.com' }, 'edit', saved)).toEqual({})
    // 新建不看渠道现状：留空一律必填
    expect(providerProblems(blank, 'create', saved)).toMatchObject({ key: '必填', webhook_secret: '必填' })
    expect(credentialLabels('btcpay')).toEqual({ merchant: 'Store ID', key: 'API Key' })
    expect(credentialLabels('coinpayments')).toEqual({ merchant: 'Client ID', key: 'Client Secret' })
    expect(credentialLabels('epay').merchant).toBe('商户号（pid）')
    const cp = { ...emptyProviderForm('coinpayments'), code: 'c1', merchant_id: 'm', key: 'k', base_url: '' }
    expect(providerProblems(cp, 'create').base_url).toBeUndefined()
  })

  it('coinbase has no merchant id: needs the API key and a webhook secret, the address may stay blank', () => {
    const cb = { ...emptyProviderForm('coinbase'), code: 'cb1', key: 'k', webhook_secret: 's' }
    expect(credentialLabels('coinbase')).toEqual({ merchant: '', key: 'API Key' })
    expect(providerProblems(cb, 'create')).toEqual({})
    expect(providerProblems({ ...cb, key: '' }, 'create').key).toBe('必填')
    expect(providerProblems({ ...cb, webhook_secret: '' }, 'create').webhook_secret).toBe('必填')
    expect(providerProblems({ ...cb, merchant_id: '' }, 'create').merchant_id).toBeUndefined()
    expect(providerProblems({ ...cb, base_url: 'http://x.example.com' }, 'create').base_url).toBeDefined()
    expect(providerProblems(cb, 'edit')).toEqual({})
    expect(providerProblems({ ...cb, key: '', webhook_secret: '' }, 'edit')).toMatchObject({ key: '必填', webhook_secret: '必填' })
    expect(providerBody(cb, 'create')).toMatchObject({ code: 'cb1', adapter: 'coinbase', key: 'k', webhook_secret: 's', base_url: '' })
    expect(adapterLabel('coinbase')).toBe('Coinbase Commerce')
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

  it('支付类型自由填写：拆分、去重、保序，默认方式不在新列表里就改成第一个', () => {
    expect(parseMethods('alipay, wxpay')).toEqual(['alipay', 'wxpay'])
    expect(parseMethods(' usdt.binance，usdt.polygon  usdt.binance ')).toEqual(['usdt.binance', 'usdt.polygon'])
    expect(parseMethods('  ')).toEqual([])
    const f = emptyProviderForm()
    expect(setMethodsText(f, 'wxpay, qqpay')).toMatchObject({ methods: ['wxpay', 'qqpay'], methods_text: 'wxpay, qqpay', default_method: 'wxpay' })
    expect(setMethodsText(f, 'wxpay,alipay')).toMatchObject({ default_method: 'alipay' })
    expect(setMethodsText(f, '')).toMatchObject({ methods: [], default_method: '' })
  })

  it('支付类型的写法与后端一致', () => {
    for (const ok of ['alipay', 'wxpay', 'qqpay', 'usdt.binance', 'usdt_trc.tron']) expect(isMethodCode(ok), ok).toBe(true)
    for (const bad of ['', 'Alipay', 'usdt.', '.tron', 'usdt.a.b', '1abc', 'offline', 'a b', 'usdt/tron', 'a'.repeat(33)]) expect(isMethodCode(bad), bad).toBe(false)
    const f = emptyProviderForm()
    expect(providerProblems({ ...f, ...setMethodsText(f, 'alipay, Bad Type'), merchant_id: '1', key: 'k', base_url: 'https://pay.example.com' }, 'create').methods).toContain('小写字母开头')
    expect(providerProblems({ ...f, ...setMethodsText(f, 'usdt.binance, usdt.polygon'), merchant_id: '1', key: 'k', base_url: 'https://pay.example.com', code: 'gm' }, 'create')).toEqual({})
  })

  it('validates the provider form like the backend and leaves blank secrets blank', () => {
    const good = { ...emptyProviderForm(), code: 'epay2', base_url: 'https://pay.example.com', merchant_id: '1001', key: 'k' }
    expect(providerProblems(good, 'create')).toEqual({})
    expect(providerProblems({ ...good, code: 'offline' }, 'create').code).toBeDefined()
    expect(providerProblems({ ...good, code: 'A b' }, 'create').code).toBeDefined()
    expect(providerProblems({ ...good, base_url: 'http://pay.example.com' }, 'create').base_url).toBe('站点地址必须使用 https')
    expect(providerProblems({ ...good, base_url: 'http://127.0.0.1:8080', allow_private_host: true }, 'create')).toEqual({})
    expect(providerProblems({ ...good, base_url: 'https://pay.example.com?a=1' }, 'create').base_url).toBeDefined()
    expect(providerProblems({ ...good, submit_path: '//evil.example.com/x' }, 'create').submit_path).toBeDefined()
    expect(providerProblems({ ...good, methods: [] }, 'create').methods).toBe('至少填一种支付类型')
    expect(providerProblems({ ...good, merchant_id: '', key: '' }, 'create')).toMatchObject({ merchant_id: '必填', key: '必填' })
    // 编辑弹窗把现值填好，清空不能保存
    expect(Object.keys(providerProblems({ ...good, merchant_id: '', key: '' }, 'edit'))).toEqual(['merchant_id', 'key'])
    expect(providerProblems(good, 'edit')).toEqual({})

    expect(providerBody(good, 'create')).toMatchObject({ code: 'epay2', adapter: 'epay', merchant_id: '1001' })
    const edit = providerBody({ ...good, merchant_id: ' ', key: '' }, 'edit')
    expect(edit).not.toHaveProperty('code')
    expect(edit).not.toHaveProperty('adapter')
    expect(edit).toMatchObject({ merchant_id: '', key: '', methods: ['alipay', 'wxpay'] })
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
  })
})

describe('订单详情的三块（基本信息、金额信息、时间信息）', () => {
  const base = orderDetailSchema.parse({
    id: 'o1', order_no: 'PD2609230001', user_email: 'user@example.test', kind: 'renewal', status: 'fulfilled',
    total_amount: 4500, payable_amount: 4500, paid_amount: 4500, balance_applied: 0,
    created_at: '2026-09-23T10:00:00Z', paid_at: '2026-09-23T10:02:00Z', provider_code: 'p', provider_name: '支付宝', method: 'alipay',
    plan_name: '专业版', interval: 'quarter', interval_count: 1, item_count: 1, manual: false,
    user_id: 'u1', state_version: 4, subtotal_amount: 4500, discount_amount: 0, coupon_id: null, manual_reason: null,
    created_by: null, created_by_email: null, subscription_id: 's1', expires_at: null,
    fulfilled_at: '2026-09-23T10:02:05Z', cancelled_at: null, expired_at: null, cancel_reason: null,
    updated_at: '2026-09-23T10:02:05Z', items: [],
  })

  it('基本信息有类型与周期，用户带链接', () => {
    const facts = orderBasicFacts(base)
    expect(facts.map((f) => f.k)).toEqual(['类型', '周期', '用户', '渠道', '来源'])
    expect(facts.find((f) => f.k === '用户')?.userLink).toBe(true)
  })

  it('时间信息按先后列：下单、支付、开通、最后更新；没发生的不列', () => {
    const keys = orderTimeFacts(base, new Date('2026-09-23T11:00:00Z')).map((f) => f.k)
    expect(keys).toEqual(['下单时间', '支付时间', '开通时间', '最后更新'])
  })
})

describe('moveCode', () => {
  const rows = [{ code: 'a' }, { code: 'b' }, { code: 'c' }]
  it('swaps with the neighbour', () => {
    expect(moveCode(rows, 'b', -1)).toEqual(['b', 'a', 'c'])
    expect(moveCode(rows, 'b', 1)).toEqual(['a', 'c', 'b'])
  })
  it('refuses at the ends and for unknown codes', () => {
    expect(moveCode(rows, 'a', -1)).toBeNull()
    expect(moveCode(rows, 'c', 1)).toBeNull()
    expect(moveCode(rows, 'x', 1)).toBeNull()
  })

  it('密钥说明：末 4 位与修改人；短密钥不写末位；旧密钥没有修改记录', () => {
    expect(secretLine(null)).toBeUndefined()
    expect(secretLine({ last4: 'wxyz', updated_at: '2026-11-30T08:00:00Z', updated_by: 'ops@example.com' })).toBe(
      `已设置 · 末 4 位 wxyz · ${formatDateTime('2026-11-30T08:00:00Z')} 由 ops@example.com 修改；留空表示不改`,
    )
    expect(secretLine({ last4: '', updated_at: null, updated_by: null })).toBe('已设置；留空表示不改')
  })

  it('测试连通的结果：通了写耗时，没通写原因，渠道原话放后面', () => {
    expect(providerTestText({ ok: true, latency_ms: 120, gateway_message: '', reason: '' })).toEqual({ text: '连通，耗时 120 ms', tone: 'ok' })
    expect(providerTestText({ ok: false, latency_ms: 80, gateway_message: 'KEY校验失败', reason: '商户查询未通过（code=-3）' })).toEqual({
      text: '没连通：商户查询未通过（code=-3）（80 ms）；渠道返回「KEY校验失败」',
      tone: 'danger',
    })
  })

})
