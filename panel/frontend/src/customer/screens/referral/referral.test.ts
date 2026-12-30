import { describe, expect, it } from 'vitest'
import { commissionSchema, type Commission } from '../../queries'
import { inviteSchema } from './queries'
import {
  activeCodeCount,
  canCreateCode,
  codeStatusLabel,
  commissionRecords,
  headline,
  inviteLink,
  inviteUsage,
  parseWithdrawAmount,
  payoutError,
  payoutPrefill,
  ratePercentText,
  txExplorerUrl,
  withdrawBlock,
  withdrawClosedHere,
  withdrawClosedHint,
  yuanText,
} from './logic'

const SUMMARY = {
  pending: 1180,
  available: 13560,
  withdrawing: 0,
  settled: 10000,
  invitees: 6,
  orders: 5,
  paid_invitees: 4,
  total_earned: 29740,
  rate_percent: 20,
  direct_rate_bp: 2000,
  min_withdraw: 10000,
  withdraw_enabled: true,
  withdraw_methods: ['alipay'],
  scope: 'every_order' as const,
}

const WITHDRAW_CLOSED_HINT =
  '提现已关闭，佣金解冻后会自动转入余额，可直接用余额购买与续费。关闭前已可提现的部分不会自动转，请点「转入余额」。'

function commission(over: Partial<Commission> = {}): Commission {
  return commissionSchema.parse({ summary: SUMMARY, entries: [], withdrawals: [], transfers: [], ...over })
}

describe('佣金概况 schema', () => {
  it('修订 R69 的字段 Go 无 omitempty，缺席不放行', () => {
    const missing: Record<string, unknown> = { ...SUMMARY }
    delete missing.paid_invitees
    expect(commissionSchema.safeParse({ summary: missing, entries: [], withdrawals: [], transfers: [] }).success).toBe(false)
    expect(commissionSchema.safeParse({ summary: SUMMARY, entries: [], withdrawals: [] }).success).toBe(false)
  })

  it('三个列表 Go 端以空切片初始化，null 不放行', () => {
    expect(commissionSchema.safeParse({ summary: SUMMARY, entries: null, withdrawals: [], transfers: [] }).success).toBe(false)
    expect(commissionSchema.safeParse({ summary: SUMMARY, entries: [], withdrawals: [], transfers: null }).success).toBe(false)
  })

  it('提现状态是封闭枚举', () => {
    const w = {
      id: 'w',
      amount: 1,
      method: 'alipay',
      status: 'queued',
      reject_reason: '',
      tx_hash: '',
      requested_at: '2026-09-01T00:00:00Z',
      completed_at: null,
    }
    expect(commissionSchema.safeParse({ summary: SUMMARY, entries: [], withdrawals: [w], transfers: [] }).success).toBe(false)
  })

  it('状态集合与 Go 一致', () => {
    const baseEntry = {
      amount: 1,
      base: 1,
      rate_percent: 1,
      rate_bp: 100,
      level: 1,
      share_percent: 100,
      status: 'available' as const,
      under_review: false,
      frozen_until: '2026-09-01T00:00:00Z',
      created_at: '2026-09-01T00:00:00Z',
      order_no: '',
      from: '',
      source: 'referral' as const,
    }
    expect(
      commissionSchema.safeParse({
        summary: SUMMARY,
        entries: [{ ...baseEntry, status: 'reversed' }],
        withdrawals: [],
        transfers: [],
      }).success,
    ).toBe(false)
    const baseWithdrawal = {
      id: 'w',
      amount: 1,
      method: 'alipay',
      status: 'requested' as const,
      reject_reason: '',
      tx_hash: '',
      requested_at: '2026-09-01T00:00:00Z',
      completed_at: null,
    }
    expect(
      commissionSchema.safeParse({
        summary: SUMMARY,
        entries: [],
        withdrawals: [{ ...baseWithdrawal, status: 'reviewing' }],
        transfers: [],
      }).success,
    ).toBe(false)
    const missingReview = { ...baseEntry }
    delete (missingReview as { under_review?: boolean }).under_review
    expect(commissionSchema.safeParse({ summary: SUMMARY, entries: [missingReview], withdrawals: [], transfers: [] }).success).toBe(
      false,
    )
    const missingTx = { ...baseWithdrawal }
    delete (missingTx as { tx_hash?: string }).tx_hash
    expect(commissionSchema.safeParse({ summary: SUMMARY, entries: [], withdrawals: [missingTx], transfers: [] }).success).toBe(false)
  })

  it('邀请：max_uses 可为 null，invitees 不收 null；codes 与 max_codes 必填', () => {
    const invite = { code: 'ZW8KQ4TM', invited: 0, max_uses: null, created_at: '2026-09-01T00:00:00Z' }
    const code = { code: 'ZW8KQ4TM', status: 'active' as const, invited: 0, visits: 12, max_uses: null, created_at: '2026-09-01T00:00:00Z' }
    expect(inviteSchema.parse({ invite, invitees: [], codes: [code], max_codes: 5, single_use: false }).invite.max_uses).toBeNull()
    expect(inviteSchema.safeParse({ invite, invitees: null }).success).toBe(false)
    expect(inviteSchema.safeParse({ invite, invitees: [], codes: [], max_codes: 5, single_use: false }).success).toBe(true)
  })
})

describe('邀请码列表', () => {
  const codes = [
    { code: 'A', status: 'active' as const, invited: 1, visits: 2, max_uses: null, created_at: '' },
    { code: 'B', status: 'exhausted' as const, invited: 0, visits: 0, max_uses: 1, created_at: '' },
    { code: 'C', status: 'disabled' as const, invited: 0, visits: 0, max_uses: null, created_at: '' },
  ]

  it('有效码个数与是否可再生成', () => {
    expect(activeCodeCount(codes)).toBe(1)
    expect(canCreateCode(codes, 5)).toBe(true)
    expect(canCreateCode(codes, 1)).toBe(false)
    expect(canCreateCode(codes.filter((c) => c.status !== 'active'), 5)).toBe(true)
  })

  it('状态文案', () => {
    expect(codeStatusLabel('active')).toBe('有效')
    expect(codeStatusLabel('exhausted')).toBe('已用满')
    expect(codeStatusLabel('disabled')).toBe('已停用')
  })
})

describe('邀请横幅', () => {
  it('邀请链接用查询串，不用两段式路径', () => {
    expect(inviteLink('ZW8KQ4TM', 'https://my.example.test')).toBe('https://my.example.test/?invite=ZW8KQ4TM')
  })

  it('横幅比例与首单展示；费率为 0 不提佣金', () => {
    expect(headline({ direct_rate_bp: 2000, scope: 'every_order' })).toBe('好友每次付款，你拿 20%')
    expect(headline({ direct_rate_bp: 495, scope: 'first_order' })).toBe('好友首单付款，你拿 4.95%')
    expect(headline({ direct_rate_bp: 0, scope: 'first_order' })).toBe('邀请好友注册')
  })

  it('yuanText 去掉符号给大号数字用', () => {
    expect(yuanText(13560)).toBe('135.60')
    expect(yuanText(123456789)).toBe('1,234,567.89')
  })

  it('ratePercentText 整数与小数去尾 0', () => {
    expect(ratePercentText(1000)).toBe('10')
    expect(ratePercentText(500)).toBe('5')
    expect(ratePercentText(495)).toBe('4.95')
    expect(ratePercentText(1250)).toBe('12.5')
  })

  it('邀请码用量：无上限不说，用满警示；single_use 时固定说明', () => {
    const base = { code: 'X', created_at: '' }
    const invite = (over: { invited: number; max_uses: number | null }) => ({ invite: { ...base, ...over }, single_use: false })
    expect(inviteUsage(invite({ invited: 3, max_uses: null }))).toBeNull()
    expect(inviteUsage(invite({ invited: 3, max_uses: 10 }))).toEqual({ text: '这个邀请码已有 3 人注册，还能再邀请 7 人。', exhausted: false })
    expect(inviteUsage(invite({ invited: 6, max_uses: 6 }))?.exhausted).toBe(true)
    expect(inviteUsage({ invite: { ...base, invited: 0, max_uses: null }, single_use: true })).toEqual({
      text: '一个链接只能邀请 1 位朋友，有人用它注册后，这里会换成新的。',
      exhausted: false,
    })
  })
})

describe('预填上次的收款账号', () => {
  const last = { method: 'usdt_trc20', payout_detail: 'T-old' }
  it('没选过方式：用上次的方式和账号；从没提过或上次的方式关了，第一种方式、账号空着', () => {
    expect(payoutPrefill(['alipay', 'usdt_trc20'], last, null)).toEqual({ method: 'usdt_trc20', payout: 'T-old' })
    expect(payoutPrefill(['alipay', 'usdt_trc20'], null, null)).toEqual({ method: 'alipay', payout: '' })
    expect(payoutPrefill(['alipay', 'usdt_trc20'], { method: '', payout_detail: '' }, null)).toEqual({ method: 'alipay', payout: '' })
    expect(payoutPrefill(['alipay', 'wechat'], last, null)).toEqual({ method: 'alipay', payout: '' })
  })
  it('换一种方式不带过去，同是 USDT 的另一条链也不带；换回来又有', () => {
    expect(payoutPrefill(['usdt_trc20', 'usdt_erc20'], last, 'usdt_erc20')).toEqual({ method: 'usdt_erc20', payout: '' })
    expect(payoutPrefill(['usdt_trc20', 'usdt_erc20'], last, 'usdt_trc20')).toEqual({ method: 'usdt_trc20', payout: 'T-old' })
  })
  it('手填的账号跟着当时选的方式走：后台把那种方式关了，不带到退回的方式上（ERC20 与 BEP20 地址同形，格式校验拦不住）', () => {
    const typed = { method: 'usdt_erc20', payout_detail: '0xabc' }
    expect(payoutPrefill(['usdt_bep20', 'usdt_erc20'], last, 'usdt_erc20', typed)).toEqual({ method: 'usdt_erc20', payout: '0xabc' })
    expect(payoutPrefill(['usdt_bep20'], last, 'usdt_erc20', typed)).toEqual({ method: 'usdt_bep20', payout: '' })
  })
  it('把预填的删空也算手填，不再填回来', () => {
    expect(payoutPrefill(['usdt_trc20'], last, 'usdt_trc20', { method: 'usdt_trc20', payout_detail: '' })).toEqual({ method: 'usdt_trc20', payout: '' })
  })
})

describe('申请提现', () => {
  const limits = { min: 10000, available: 13560 }

  it('元转分，上下限取概况', () => {
    expect(parseWithdrawAmount('120.5', limits)).toEqual({ cents: 12050 })
    expect(parseWithdrawAmount('135.60', limits)).toEqual({ cents: 13560 })
    expect(parseWithdrawAmount('', limits)).toEqual({ error: '请输入提现金额' })
    expect(parseWithdrawAmount('1.234', limits)).toEqual({ error: '金额最多两位小数' })
    expect(parseWithdrawAmount('99.99', limits)).toEqual({ error: '最低提现 ¥100.00' })
    expect(parseWithdrawAmount('135.61', limits)).toEqual({ error: '超过可用佣金 ¥135.60' })
  })

  it('提现关闭与无开放方式锁表单，在途提现和不足最低额也锁', () => {
    expect(withdrawBlock(SUMMARY)).toBeNull()
    expect(withdrawBlock({ ...SUMMARY, withdraw_enabled: false })).toBe('提现已关闭，佣金解冻后会自动转入余额')
    expect(withdrawBlock({ ...SUMMARY, withdraw_methods: [] })).toBe('暂未开放提现方式')
    expect(withdrawBlock({ ...SUMMARY, withdrawing: 3000 })).toBe('有一笔 ¥30.00 的提现正在处理，完成后才能再申请')
    expect(withdrawBlock({ ...SUMMARY, available: 9999 })).toBe('可用佣金满 ¥100.00 才能申请提现')
  })

  it('关提现：withdrawClosedHere 为 true，固定提示文案', () => {
    const closed = { ...SUMMARY, withdraw_enabled: false }
    expect(withdrawClosedHere(closed)).toBe(true)
    expect(withdrawClosedHint(closed)).toBe(WITHDRAW_CLOSED_HINT)
    expect(withdrawClosedHint(SUMMARY)).toBeNull()
  })

  it('payoutError 校验收款账号', () => {
    expect(payoutError('alipay', '')).toBe('请填写收款账号')
    expect(payoutError('alipay', '   ')).toBe('请填写收款账号')
    expect(payoutError('alipay', '13800000000 张三')).toBeUndefined()
    expect(payoutError('usdt_trc20', 'TBXSw8fM4jpQkGc6zZjsVABFpVN7UvXPdV')).toBeUndefined()
    expect(payoutError('usdt_trc20', '0x123')).toBe('地址格式不对：T 开头的 TRC20 地址（34 位）')
    expect(payoutError('usdt_erc20', '0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed')).toBeUndefined()
  })
})

describe('佣金记录', () => {
  const entry = (
    status: Commission['entries'][number]['status'],
    created_at: string,
    frozen_until = '2026-09-29T10:00:00Z',
    level = 1,
    under_review = false,
  ) => ({
    amount: 1180,
    base: 5900,
    rate_percent: 20,
    rate_bp: 2000,
    level,
    share_percent: 100,
    status,
    under_review,
    frozen_until,
    created_at,
    order_no: 'PD-24101',
    from: 'me***@example.com',
    source: 'referral' as 'referral' | 'shop',
  })
  const withdrawal = (status: Commission['withdrawals'][number]['status'], requested_at: string, reject_reason = '', method = 'alipay', tx_hash = '') => ({
    id: status,
    amount: 12000,
    method,
    status,
    reject_reason,
    tx_hash,
    requested_at,
    completed_at: null,
  })

  it('三类记录按时间倒序合并，出账为负，带提现方式名', () => {
    const rows = commissionRecords(
      commission({
        entries: [entry('available', '2026-09-20T02:00:00Z')],
        transfers: [{ ledger_txn_id: 't1', amount: 5000, created_at: '2026-09-22T02:00:00Z' }],
        withdrawals: [withdrawal('paid', '2026-09-10T02:00:00Z')],
      }),
    )
    expect(rows.map((r) => [r.title, r.ref, r.amount, r.status, r.tone, r.icon])).toEqual([
      ['佣金转入余额', undefined, -5000, '已完成', 'minus', 'wallet'],
      ['好友付款返佣', 'PD-24101', 1180, '可用', 'plus', 'gift'],
      ['提现', '支付宝', -12000, '已打款', 'minus', 'out'],
    ])
  })

  it('佣金状态：冻结至某日、作废划掉；多级分销标题与 meta', () => {
    const rows = commissionRecords(
      commission({
        entries: [
          entry('pending', '2026-09-22T02:00:00Z', '2026-09-29T10:00:00Z'),
          { ...entry('voided', '2026-09-01T12:00:00Z', '2026-09-01T00:00:00Z', 2), order_no: '', from: '' },
        ],
      }),
      new Date('2026-09-23T00:00:00Z'),
    )
    expect(rows[0]!.status).toBe('冻结至 09-29')
    expect(rows[1]).toMatchObject({ title: '第 2 级好友付款返佣', status: '已作废', tone: 'void' })
    expect(rows[1]!.meta).toBe('09-01')
    expect(rows[1]!.ref).toBeUndefined()
    const level1 = commissionRecords(commission({ entries: [entry('available', '2026-09-20T02:00:00Z')] }))[0]!
    expect(level1.meta).toContain('me***@example.com')
  })

  it('分站收益：标题写分站收益，不写邀请人，订单号照写', () => {
    const row = commissionRecords(commission({ entries: [{ ...entry('available', '2026-09-20T02:00:00Z'), source: 'shop', from: '' }] }))[0]!
    expect(row).toMatchObject({ title: '分站收益', ref: 'PD-24101', meta: '09-20', tone: 'plus' })
  })

  it('待复核显示审核中，不写已过的冻结日期', () => {
    const row = commissionRecords(
      commission({ entries: [entry('pending', '2026-09-22T02:00:00Z', '2026-09-01T00:00:00Z', 1, true)] }),
    )[0]!
    expect(row.status).toBe('审核中')
    expect(row.tone).toBe('plus')
  })

  it('冻结期已过、解冻任务还没跑到时写即将解冻，不写已过的日期', () => {
    const row = commissionRecords(
      commission({ entries: [entry('pending', '2026-09-22T02:00:00Z', '2026-09-29T10:00:00Z')] }),
      new Date('2026-09-29T10:30:00Z'),
    )[0]!
    expect(row.status).toBe('即将解冻')
    expect(row.tone).toBe('plus')
  })

  it('提现状态映射，驳回带原因', () => {
    const rows = commissionRecords(
      commission({
        withdrawals: [
          withdrawal('requested', '2026-09-06T02:00:00Z'),
          withdrawal('approved', '2026-09-05T02:00:00Z'),
          withdrawal('rejected', '2026-09-04T02:00:00Z', '账号与实名不一致'),
          withdrawal('paid', '2026-09-03T02:00:00Z'),
        ],
      }),
    )
    expect(rows.map((r) => r.status)).toEqual(['审核中', '打款中', '已驳回', '已打款'])
    expect(rows[2]!.meta).toMatch(/ · 账号与实名不一致$/)
    expect(rows[2]!.tone).toBe('void')
  })

  it('USDT 已打款带交易哈希与浏览器链接', () => {
    const trc = '0123456789abcdef'.repeat(4)
    const trcRow = commissionRecords(
      commission({ withdrawals: [withdrawal('paid', '2026-09-10T02:00:00Z', '', 'usdt_trc20', trc)] }),
    )[0]!
    expect(trcRow.txHash).toBe(trc)
    expect(trcRow.txUrl).toBe(`https://tronscan.org/#/transaction/${trc}`)

    const ethHash = `0x${trc}`
    const ethRow = commissionRecords(
      commission({ withdrawals: [withdrawal('paid', '2026-09-10T02:00:00Z', '', 'usdt_erc20', ethHash)] }),
    )[0]!
    expect(ethRow.txUrl).toMatch(/^https:\/\/etherscan\.io\/tx\/0x/)

    const bepRow = commissionRecords(
      commission({ withdrawals: [withdrawal('paid', '2026-09-10T02:00:00Z', '', 'usdt_bep20', ethHash)] }),
    )[0]!
    expect(bepRow.txUrl).toMatch(/^https:\/\/bscscan\.com\/tx\/0x/)

    const approved = commissionRecords(
      commission({ withdrawals: [withdrawal('approved', '2026-09-10T02:00:00Z', '', 'usdt_trc20', '')] }),
    )[0]!
    expect(approved.txHash).toBeUndefined()

    const alipay = commissionRecords(
      commission({ withdrawals: [withdrawal('paid', '2026-09-10T02:00:00Z', '', 'alipay', 'TX-0001')] }),
    )[0]!
    expect(alipay.txHash).toBeUndefined()

    const badShape = commissionRecords(
      commission({ withdrawals: [withdrawal('paid', '2026-09-10T02:00:00Z', '', 'usdt_trc20', 'not-a-hash')] }),
    )[0]!
    expect(badShape.txHash).toBe('not-a-hash')
    expect(badShape.txUrl).toBeUndefined()
  })

  it('txExplorerUrl：不是 USDT 的方式没有浏览器链接', () => {
    const trc = '0123456789abcdef'.repeat(4)
    expect(txExplorerUrl('alipay', trc)).toBeNull()
  })

  it('没有转出记录（transfers 为空数组）时照常合并', () => {
    expect(commissionRecords(commission({ entries: [entry('available', '2026-09-20T02:00:00Z')] }))).toHaveLength(1)
  })
})
