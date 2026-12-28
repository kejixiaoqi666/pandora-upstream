import { randomInt, randomUUID } from 'node:crypto'
import type { MockModule } from '../types.ts'
import { BillingError, readStrict } from './billing.ts'
import { gate, customerState, scenario, type CustomerState } from './fixtures.ts'
import { personalCodeSingleUse } from './signup.ts'
import { mockNow, mockDate } from '../clock.ts'

const DAY_MS = 86_400_000
const RATE_PERCENT = 20
const MIN_WITHDRAW = 10_000

// ---------------------------------------------------------------------------
// 状态：挂在 CustomerState 对象上（WeakMap），切场景重建 CustomerState 时这里跟着重建
// ---------------------------------------------------------------------------
interface EntryFixture {
  amount: number
  base: number
  level: number
  share_percent: number
  status: 'pending' | 'available' | 'voided'
  frozen_until: string
  under_review: boolean
  created_at: string
  order_no: string
  from: string
  /** referral 邀请返利；shop 分销分站收益（from 为空） */
  source: 'referral' | 'shop'
}

interface WithdrawalFixture {
  id: string
  amount: number
  method: string
  /** 收款账号：真后端封存，只经 last-payout 给回本人，佣金概况里不带 */
  payout_detail: string
  status: 'requested' | 'approved' | 'rejected' | 'paid'
  tx_hash: string
  reject_reason: string
  requested_at: string
  completed_at: string | null
}

const MAX_CODES = 5

interface InviteCodeFixture {
  code: string
  status: 'active' | 'exhausted' | 'disabled'
  invited: number
  visits: number
  max_uses: number | null
  created_at: string
}

interface CommissionState {
  /** null = 还没有活动邀请码，GET v1/me/invite 时懒生成（与后端一致，是个会写库的 GET） */
  code: string | null
  codeCreatedAt: string
  maxUses: number | null
  codes: InviteCodeFixture[]
  withdrawEnabled: boolean
  withdrawMethods: string[]
  invitees: Array<{ email: string; bound_at: string; risk_flag: 'none' | 'suspicious' | 'confirmed_fraud' }>
  entries: EntryFixture[]
  withdrawals: WithdrawalFixture[]
  transfers: Array<{ ledger_txn_id: string; amount: number; created_at: string }>
}

const states = new WeakMap<CustomerState, CommissionState>()

function commissionState(userId: string): CommissionState {
  const customer = customerState(userId)
  let state = states.get(customer)
  if (!state) {
    state = build()
    states.set(customer, state)
  }
  return state
}

const ago = (days: number) => new Date(mockNow() - days * DAY_MS).toISOString()

function build(): CommissionState {
  const s = scenario()
  if (s === 'empty') {
    return {
      code: null,
      codeCreatedAt: '',
      maxUses: null,
      codes: [],
      withdrawEnabled: true,
      withdrawMethods: ['alipay'],
      invitees: [],
      entries: [],
      withdrawals: [],
      transfers: [],
    }
  }
  const entry = (
    daysAgo: number,
    amount: number,
    status: EntryFixture['status'],
    from: string,
    order: number,
    frozenInDays = -1,
    level = 1,
    share_percent = 100,
    under_review = false,
  ): EntryFixture => ({
    amount,
    base: (amount * 100) / RATE_PERCENT,
    level,
    share_percent,
    status,
    frozen_until: ago(-frozenInDays),
    under_review,
    created_at: ago(daysAgo),
    order_no: `PD-2${order}`,
    from,
    source: 'referral',
  })
  // 分站收益（分销分站订单的利润）：不经邀请，没有邀请人，订单号是分站单号
  const shopEntry = (daysAgo: number, amount: number, status: EntryFixture['status'], order: number, frozenInDays = -1): EntryFixture => ({
    ...entry(daysAgo, amount, status, '', order, frozenInDays),
    base: amount,
    order_no: `SF-2${order}`,
    source: 'shop',
  })
  const withdrawals: WithdrawalFixture[] = [
    {
      id: randomUUID(),
      amount: 10_000,
      method: 'usdt_trc20',
      payout_detail: 'TBXSw8fM4jpQkGc6zZjsVABFpVN7UvXPdV',
      status: 'paid',
      tx_hash: '0123456789abcdef'.repeat(4),
      reject_reason: '',
      requested_at: ago(20),
      completed_at: ago(18),
    },
    {
      id: randomUUID(),
      amount: 12_000,
      method: 'alipay',
      payout_detail: '13800000000 张三',
      status: 'rejected',
      tx_hash: '',
      reject_reason: '收款账号与实名不一致，请核对后重新申请',
      requested_at: ago(45),
      completed_at: ago(44),
    },
  ]
  // multi：一笔申请中的提现，申请表应当锁住，再申请回 409
  if (s === 'multi')
    withdrawals.unshift({
      id: randomUUID(),
      amount: 3_000,
      method: 'alipay',
      payout_detail: '13800000000 张三',
      status: 'requested',
      tx_hash: '',
      reject_reason: '',
      requested_at: ago(1),
      completed_at: null,
    })
  // multi：邀请码有使用上限且已用满
  const maxUses = s === 'multi' ? 6 : null
  const invitees = [
    { email: 'me***@example.com', bound_at: ago(3), risk_flag: 'none' as const },
    { email: 'ha***@mail.example.org', bound_at: ago(4), risk_flag: 'none' as const },
    { email: 'to***@example.net', bound_at: ago(8), risk_flag: 'none' as const },
    { email: 'k.***@mail.example.com', bound_at: ago(31), risk_flag: 'suspicious' as const },
    { email: 'ya***@example.org', bound_at: ago(42), risk_flag: 'confirmed_fraud' as const },
    { email: 'li***@mail.example.net', bound_at: ago(72), risk_flag: 'none' as const },
  ]
  const codeStatus: InviteCodeFixture['status'] = maxUses !== null && invitees.length >= maxUses ? 'exhausted' : 'active'
  const codes: InviteCodeFixture[] = [
    {
      code: 'ZW8KQ4TM',
      status: codeStatus,
      invited: invitees.length,
      visits: 12,
      max_uses: maxUses,
      created_at: ago(90),
    },
  ]
  return {
    code: 'ZW8KQ4TM',
    codeCreatedAt: ago(90),
    maxUses,
    codes,
    withdrawEnabled: s !== 'legacy',
    withdrawMethods: ['alipay', 'usdt_trc20', 'usdt_erc20'],
    invitees,
    entries: [
      shopEntry(1, 1_180, 'pending', 4120, 6),
      entry(2, 1_180, 'pending', 'me***@example.com', 4101, 5),
      shopEntry(9, 2_000, 'available', 4066),
      entry(6, 2_780, 'available', 'to***@example.net', 4087),
      entry(12, 1_580, 'pending', 'ha***@mail.example.org', 4050, -2, 1, 100, true),
      // 第 2 级：后端不给上级看下线邮箱，from 为空
      entry(29, 980, 'available', '', 3962, -1, 2, 30),
      entry(40, 1_980, 'voided', 'ya***@example.org', 3890),
      entry(50, 19_800, 'available', 'to***@example.net', 3811),
      entry(70, 5_000, 'available', 'li***@mail.example.net', 3702),
    ],
    withdrawals,
    transfers: [{ ledger_txn_id: randomUUID(), amount: 5_000, created_at: ago(24) }],
  }
}

// ---------------------------------------------------------------------------
// 口径：与 Go MyCommission 同口径
// available = 已解冻条目合计 − 在途提现（requested + approved）− 已打款 − 已转余额（summary 显示时 <0 取 0）
// pending = pending 条目合计（含待复核）；withdrawing = requested + approved；settled = paid
// orders / total_earned / paid_invitees 不计 voided 条目
// ---------------------------------------------------------------------------
const sum = <T>(list: readonly T[], pick: (x: T) => number) => list.reduce((acc, x) => acc + pick(x), 0)
const IN_FLIGHT = new Set(['requested', 'approved'])

const available = (c: CommissionState) =>
  sum(c.entries, (e) => (e.status === 'available' ? e.amount : 0)) -
  sum(c.withdrawals, (w) => (IN_FLIGHT.has(w.status) ? w.amount : 0)) -
  sum(c.withdrawals, (w) => (w.status === 'paid' ? w.amount : 0)) -
  sum(c.transfers, (t) => t.amount)

function summary(c: CommissionState) {
  const live = c.entries.filter((e) => e.status !== 'voided')
  const avail = available(c)
  return {
    pending: sum(c.entries, (e) => (e.status === 'pending' ? e.amount : 0)),
    available: Math.max(0, avail),
    withdrawing: sum(c.withdrawals, (w) => (IN_FLIGHT.has(w.status) ? w.amount : 0)),
    settled: sum(c.withdrawals, (w) => (w.status === 'paid' ? w.amount : 0)),
    invitees: c.invitees.length,
    orders: live.length,
    rate_percent: RATE_PERCENT,
    direct_rate_bp: RATE_PERCENT * 100,
    min_withdraw: MIN_WITHDRAW,
    withdraw_enabled: c.withdrawEnabled,
    withdraw_methods: c.withdrawMethods,
    // R81 / R114：计佣范围（真后端已上线，legacy 场景也照回）；multi 场景取「首单」，横幅写「好友首单付费」
    scope: scenario() === 'multi' ? 'first_order' : 'every_order',
    // R69：Go 的 CommissionSummary 无 omitempty，各场景恒在
    // 只算直接邀请（第 1 级）的人，与后端同口径
    paid_invitees: new Set(live.filter((e) => e.level === 1 && e.source === 'referral').map((e) => e.from)).size,
    total_earned: sum(live, (e) => e.amount),
  }
}

// 8 位，字母表 A–Z2–9 去掉 0/O/1/I/L（identity/invite.go）
const CODE_ALPHABET = 'ABCDEFGHJKMNPQRSTUVWXYZ23456789'
const newCode = () => Array.from({ length: 8 }, () => CODE_ALPHABET[randomInt(CODE_ALPHABET.length)]).join('')

function sortInviteCodes(codes: readonly InviteCodeFixture[]): InviteCodeFixture[] {
  return [...codes]
    .sort((a, b) => {
      if (a.status === 'active' && b.status !== 'active') return -1
      if (b.status === 'active' && a.status !== 'active') return 1
      return b.created_at.localeCompare(a.created_at)
    })
    .slice(0, 50)
}

function earliestActiveInvite(c: CommissionState): InviteCodeFixture | null {
  const actives = c.codes.filter((x) => x.status === 'active').sort((a, b) => a.created_at.localeCompare(b.created_at))
  return actives[0] ?? null
}

function ensurePrimaryCode(c: CommissionState): InviteCodeFixture {
  if (!c.code) {
    c.code = newCode()
    c.codeCreatedAt = mockDate().toISOString()
    c.codes.push({
      code: c.code,
      status: 'active',
      invited: c.invitees.length,
      visits: 12,
      max_uses: c.maxUses,
      created_at: c.codeCreatedAt,
    })
  } else if (c.codes.length === 0) {
    c.codes.push({
      code: c.code,
      status: c.maxUses !== null && c.invitees.length >= c.maxUses ? 'exhausted' : 'active',
      invited: c.invitees.length,
      visits: 12,
      max_uses: c.maxUses,
      created_at: c.codeCreatedAt,
    })
  }
  const primary = earliestActiveInvite(c)
  if (primary) return primary
  return c.codes[0]!
}

function isValidUSDTAddress(method: string, address: string): boolean {
  const a = address.trim()
  if (method === 'usdt_trc20') return /^T[1-9A-HJ-NP-Za-km-z]{33}$/.test(a)
  if (method === 'usdt_erc20' || method === 'usdt_bep20') return /^0x[0-9a-fA-F]{40}$/.test(a)
  return true
}

export const referral: MockModule = {
  routes: {
    'GET /v1/me/invite': async (ctx) => {
      if (!(await gate(ctx))) return
      const c = commissionState(ctx.user.userId)
      const primary = ensurePrimaryCode(c)
      ctx.send(200, {
        invite: { code: primary.code, invited: primary.invited, max_uses: primary.max_uses, created_at: primary.created_at },
        invitees: c.invitees.slice(0, 100),
        codes: sortInviteCodes(c.codes),
        max_codes: MAX_CODES,
        single_use: personalCodeSingleUse(),
      })
    },

    'POST /v1/me/invite/codes': async (ctx) => {
      if (!(await gate(ctx))) return
      const body = await readStrict(ctx, [])
      if (!body) return
      const c = commissionState(ctx.user.userId)
      ensurePrimaryCode(c)
      const active = c.codes.filter((x) => x.status === 'active').length
      if (active >= MAX_CODES) return ctx.fail(409, 'conflict', '最多同时持有 5 个邀请码')
      const row: InviteCodeFixture = {
        code: newCode(),
        status: 'active',
        invited: 0,
        visits: 0,
        max_uses: null,
        created_at: mockDate().toISOString(),
      }
      c.codes.push(row)
      ctx.send(200, row)
    },

    'GET /v1/me/commission': async (ctx) => {
      if (!(await gate(ctx))) return
      const c = commissionState(ctx.user.userId)
      ctx.send(200, {
        summary: summary(c),
        entries: c.entries.slice(0, 100).map((e) => ({ ...e, rate_percent: RATE_PERCENT, rate_bp: RATE_PERCENT * 100 })),
        withdrawals: c.withdrawals.slice(0, 50).map((w) => ({ ...w, payout_detail: undefined })),
        transfers: c.transfers.slice(0, 50),
      })
    },

    // 自己最近一次申请的方式与账号；没提过、那次被驳回时两项都空（同 Go LastPayout）
    'GET /v1/me/withdrawals/last-payout': async (ctx) => {
      if (!(await gate(ctx))) return
      const last = commissionState(ctx.user.userId).withdrawals[0]
      const usable = last && last.status !== 'rejected'
      ctx.send(200, { method: usable ? last.method : '', payout_detail: usable ? last.payout_detail : '' })
    },

    // 修订 R5：幂等 commission_withdrawal_request；检查顺序照 RequestWithdrawal
    'POST /v1/me/withdrawals': async (ctx) => {
      const body = await readStrict(ctx, ['amount', 'method', 'payout_detail'])
      if (!body) return
      if (
        (body.amount !== undefined && !Number.isInteger(body.amount)) ||
        (body.method !== undefined && typeof body.method !== 'string') ||
        (body.payout_detail !== undefined && typeof body.payout_detail !== 'string')
      ) {
        return ctx.fail(400, 'bad_request', '请求体字段类型不对')
      }
      await ctx.idempotent('commission_withdrawal_request', () => {
        const c = commissionState(ctx.user.userId)
        if (!c.withdrawEnabled) {
          // 只有人民币，关着时一律拒绝
          return new BillingError(409, 'conflict', '提现已关闭：佣金解冻后将自动转入余额，不能申请提现').result()
        }
        const method = typeof body.method === 'string' ? body.method.trim() : ''
        if (!method) {
          return new BillingError(422, 'validation_failed', '参数不合法', { method: '请选择提现方式' }).result()
        }
        if (!c.withdrawMethods.includes(method)) {
          return new BillingError(422, 'validation_failed', '参数不合法', { method: '这种提现方式暂未开放，请换一种' }).result()
        }
        const payout = typeof body.payout_detail === 'string' ? body.payout_detail.trim() : ''
        if (!payout) {
          return new BillingError(422, 'validation_failed', '参数不合法', { payout_detail: '请填写收款账号' }).result()
        }
        if (!isValidUSDTAddress(method, payout)) {
          return new BillingError(422, 'validation_failed', '参数不合法', { payout_detail: '地址格式不对，请核对后重填' }).result()
        }

        const amount = (body.amount as number | undefined) ?? 0
        if (amount < MIN_WITHDRAW) return new BillingError(422, 'validation_failed', '提现金额低于最低限额').result()
        if (c.entries.length === 0) return new BillingError(422, 'validation_failed', '没有可提现的佣金').result()
        if (c.withdrawals.some((w) => IN_FLIGHT.has(w.status))) return new BillingError(409, 'conflict', '还有正在处理的提现申请').result()
        const avail = available(c)
        if (avail <= 0) return new BillingError(422, 'validation_failed', '没有可提现的佣金').result()
        if (amount > avail) return new BillingError(409, 'conflict', '提现金额超过可提现余额').result()
        const id = randomUUID()
        c.withdrawals.unshift({
          id,
          amount,
          method,
          payout_detail: payout,
          status: 'requested',
          tx_hash: '',
          reject_reason: '',
          requested_at: mockDate().toISOString(),
          completed_at: null,
        })
        return { status: 200, body: { id } }
      })
    },

    // 修订 R7：与提现同一口径；成功即记进钱包余额与流水
    'POST /v1/me/commission/transfer': async (ctx) => {
      const body = await readStrict(ctx, ['amount'])
      if (!body) return
      if (body.amount !== undefined && !Number.isInteger(body.amount)) return ctx.fail(400, 'bad_request', '请求体字段类型不对')
      await ctx.idempotent('commission_transfer_to_balance', () => {
        const amount = (body.amount as number | undefined) ?? 0
        if (amount <= 0) return new BillingError(422, 'validation_failed', '参数不合法', { amount: '转入金额必须大于 0' }).result()
        const c = commissionState(ctx.user.userId)
        if (amount > available(c)) return new BillingError(409, 'conflict', '可提现佣金不足。冻结期内的佣金要等解冻后才能转出，提现处理中的金额也不能再转').result()
        const txn = randomUUID()
        const at = mockDate().toISOString()
        c.transfers.unshift({ ledger_txn_id: txn, amount, created_at: at })
        const wallet = customerState(ctx.user.userId)
        wallet.balance += amount
        wallet.ledger.unshift({ kind: 'commission_to_balance', delta: amount, memo: '', at })
        return { status: 200, body: { ledger_txn_id: txn, amount } }
      })
    },
  },
}

/** 分站订单付款后记一笔分站收益（storefront.ts 调；冻结期同邀请返利，演示取 7 天） */
export function addShopEarning(userId: string, amount: number, orderNo: string) {
  if (amount <= 0) return
  commissionState(userId).entries.unshift({
    amount,
    base: amount,
    level: 1,
    share_percent: 100,
    status: 'pending',
    frozen_until: ago(-7),
    under_review: false,
    created_at: mockDate().toISOString(),
    order_no: orderNo,
    from: '',
    source: 'shop',
  })
}
