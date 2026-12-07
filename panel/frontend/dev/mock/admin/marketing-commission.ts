// 后台假后端：佣金、待复核佣金与提现（从 marketing.ts 拆出）

import { randomUUID } from 'node:crypto'
import { days } from './marketing-shared.ts'

// ---------------------------------------------------------------------------
// 佣金与提现（契约后台-06 · 佣金与提现，R4 R6；overview 的 total_earned / invited_users / scope
// 与 config 的 scope 后端已上线（R67 R68），前端 schema 按必填收紧，这里必须恒返回）
// ---------------------------------------------------------------------------
// 待复核佣金：同源嫌疑、同源检查失败、解冻时余额不足三种来源各一条（原因文案同 Go 的常量）。
// 处理过的条目不删，只改 status（与库里一样）：列表只列 pending 且待复核的，再次处理回 409。
interface ReviewEntryRow {
  id: string
  order_no: string
  referrer_email: string
  referee_email: string
  amount: number
  review_reason: string
  review_source: 'same_source' | 'source_check' | 'underfunded' | 'account_deleted' | 'order_refunded' | 'other'
  created_at: string
  frozen_until: string
  status: 'pending' | 'voided'
  review_required: boolean
}

export const reviewEntries: ReviewEntryRow[] = [
  { id: '01900000-0000-7000-8000-00000000c004', order_no: 'P20261007D4', referrer_email: 'grace@example.com', referee_email: 'heidi@example.com', amount: 100, review_reason: '订单已退款，请作废', review_source: 'order_refunded', created_at: '2026-10-07T09:10:00Z', frozen_until: '2026-10-10T09:10:00Z', status: 'pending', review_required: true },
  { id: '01900000-0000-7000-8000-00000000c003', order_no: 'P20261005C2', referrer_email: 'erin@example.com', referee_email: 'frank@example.com', amount: 4200, review_reason: '待结佣金科目余额不足，无法解冻 ¥42.00', review_source: 'underfunded', created_at: '2026-10-05T08:40:00Z', frozen_until: '2026-10-08T08:40:00Z', status: 'pending', review_required: true },
  { id: '01900000-0000-7000-8000-00000000c002', order_no: 'P20261003B7', referrer_email: 'carol@example.com', referee_email: 'dave@example.com', amount: 990, review_reason: '同源检查失败，需人工确认推荐人与购买人是否同源', review_source: 'source_check', created_at: '2026-10-03T11:05:00Z', frozen_until: '2026-10-06T11:05:00Z', status: 'pending', review_required: true },
  { id: '01900000-0000-7000-8000-00000000c001', order_no: 'P20261001A1', referrer_email: 'alice@example.com', referee_email: 'bob@example.com', amount: 2580, review_reason: '推荐人与购买人来自同一来源地址', review_source: 'same_source', created_at: '2026-10-01T03:20:00Z', frozen_until: '2026-12-31T03:20:00Z', status: 'pending', review_required: true },
]

export const awaitingReview = () => reviewEntries.filter((x) => x.status === 'pending' && x.review_required)

export const WITHDRAW_METHODS = ['alipay', 'wechat', 'bank', 'paypal', 'usdt_trc20', 'usdt_erc20', 'usdt_bep20'] as const

export const commission = {
  rate_percent: 20,
  freeze_days: 7,
  min_withdraw: 10000,
  scope: 'first_order' as 'first_order' | 'every_order',
  distribution_enabled: false,
  distribution_levels: [0, 0, 0] as [number, number, number],
  withdraw_enabled: true,
  withdraw_methods: ['alipay'] as string[],
}

interface Withdrawal {
  id: string
  email: string
  user_id: string
  amount: number
  status: string
  method: string
  payout_detail: string
  payout_reference: string
  paid_usdt_amount: string | null
  reject_reason: string
  requested_at: string
  completed_at: string | null
  earned_total: number
}

const withdrawal = (email: string, amount: number, status: string, payout: string, ageDays: number, extra: Partial<Withdrawal> = {}): Withdrawal => ({
  id: randomUUID(),
  email,
  user_id: randomUUID(),
  amount,
  status,
  method: 'alipay',
  payout_detail: payout,
  payout_reference: '',
  paid_usdt_amount: null,
  reject_reason: '',
  requested_at: days(-ageDays),
  completed_at: null,
  earned_total: amount * 3,
  ...extra,
})

/** USDT 打款：校验流水号与实付数量；非 USDT 带了 paid_usdt_amount 也在这里拦 */
export function usdtPaidErrors(method: string, ref: string, paidUsdt: unknown): Record<string, string> | null {
  const fields: Record<string, string> = {}
  const trimmed = ref.trim()
  if (method === 'usdt_trc20') {
    if (!/^[0-9a-fA-F]{64}$/.test(trimmed)) fields.payout_reference = 'TRC20 交易哈希应为 64 位十六进制'
  } else if (method === 'usdt_erc20' || method === 'usdt_bep20') {
    if (!/^0x[0-9a-fA-F]{64}$/.test(trimmed)) fields.payout_reference = '交易哈希应为 0x 开头加 64 位十六进制'
  }
  if (paidUsdt !== undefined && paidUsdt !== null && paidUsdt !== '') {
    if (!method.startsWith('usdt_')) fields.paid_usdt_amount = '只有 USDT 提现才记录实付 USDT 数量'
    else {
      const s = typeof paidUsdt === 'string' ? paidUsdt : String(paidUsdt)
      if (!/^\d+(\.\d{1,6})?$/.test(s) || !(Number(s) > 0)) fields.paid_usdt_amount = '实付 USDT 数量需大于 0，最多 6 位小数'
    }
  }
  return Object.keys(fields).length ? fields : null
}

export const withdrawals: Withdrawal[] = [
  withdrawal('chen.l@example.com', 42000, 'requested', '支付宝 · 138****2201', 0.1),
  withdrawal('dora@mail.example.net', 128000, 'requested', 'USDT · TBXSw8fM4jpQkGc6zZjsVABFpVN7UvXPdV', 0.5, { method: 'usdt_trc20' }),
  withdrawal('m.chen@example.com', 30000, 'approved', '支付宝 · 186****0932', 1.2),
  withdrawal('yx_agent@example.org', 260000, 'paid', '银行卡 · 招商 **** 7781', 4, {
    completed_at: days(-3),
    method: 'bank',
    payout_reference: 'CMB-20261010-0001',
  }),
  withdrawal('sp4m@spam.example.test', 18000, 'rejected', '支付宝 · 150****1188', 5, { reject_reason: '邀请关系异常，多个账号共用同一设备', earned_total: 18000 }),
  withdrawal('late@example.test', 50000, 'rejected', '银行卡 · 建设 **** 1024', 7, { method: 'other', reject_reason: '收款账户信息有误，请核对后重新申请' }),
  withdrawal('usdt.payee@example.test', 88000, 'approved', '0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed', 0.8, { method: 'usdt_erc20' }),
]

/** 仪表盘待办的提现项（同 Go commission 的 PendingWithdrawalSums）：status = requested 的笔数与合计金额（分） */
export function pendingWithdrawalSums(): { count: number; amount: number } {
  const waiting = withdrawals.filter((w) => w.status === 'requested')
  return { count: waiting.length, amount: waiting.reduce((sum, w) => sum + w.amount, 0) }
}
