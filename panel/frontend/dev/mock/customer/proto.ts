import { PROTO_PLANS, GIB, type CatalogPlan } from './catalog.ts'
import { makeSub, type CustomerState, type SubFixture } from './fixtures.ts'
import type { ProtoScenario } from './scenario.ts'
import { mockNow } from '../clock.ts'

// ---------------------------------------------------------------------------
// 购买流程原型（定稿后没有入库）的场景，数据照原型 SCENARIOS：
// 原型的「今天」固定 10 月 7 日，这里换成相对今天的天数（10/19 = 12 天后，10/4 = 3 天前）。
// 每份一期 30 天、按月价付费；已用流量按 GB 给。给新手做首次点击测试，任务见原型各场景的 hint。
//   proto-s1   一份标准版，流量只剩 8G
//   proto-s2   小王两份：「我的」标准版流量快用完，「妈妈的 iPad」基础版 5 天后到期，余额 ¥8.50
//   proto-s3   已有标准版，从选购页开始
//   proto-s4   标准版一期 30 天还剩 24 天出头（页上显示 25 天）、用了 20G：换大 / 换便宜；剩余价值 ¥24（只按时间算）
//   proto-s5a  兑换卡：只有一份（卡号 A7K2-STD1-M9QX / B3P8-PRO1-W4RT / C5D3-D030-H8NE / D9R1-RSET-J2LU）
//   proto-s5b  兑换卡：小王两份
//   proto-s6   妈妈那份的链接近 24 小时有 7 个地方在用（超过 2 台上限）
//   proto-s7   余额 ¥12，续费 ¥30
//   proto-s7b  余额 ¥50，够付
//   proto-s7c  余额 ¥29.50，剩 5 毛低于支付最低额
//   proto-s8   标准版 3 天前已过期
//   proto-s7d  余额 ¥0.20，用优惠码 LUCKY99 续费只要 ¥0.30：还差 ¥0.10，低于最低额下不了单
//   proto-s9   套餐改了用量：标准版那份下期起每期 100G、3 台（现在 50G、2 台）；另一份「备用机」是注册试用的基础版
// ---------------------------------------------------------------------------
const [BASIC, STD] = PROTO_PLANS as [CatalogPlan, CatalogPlan, CatalogPlan]
const DAY_MS = 86_400_000

interface ProtoSub {
  plan?: CatalogPlan
  /** 距到期的天数；≤ 0 为已过期 */
  days?: number
  used?: number
  tail?: string
  label?: string
  online?: number
  sources?: number
  /** 到期再往后推几分钟：让「按下单那一刻算」的剩余天数在测试与点击之间不掉过整天（S4 的 ¥24 正好） */
  slackMin?: number
  oldUsage?: SubFixture['oldUsage']
  trial?: boolean
}

function sub(o: ProtoSub): SubFixture {
  const plan = o.plan ?? STD
  const days = o.days ?? 12
  const fixture = makeSub({
    planId: plan.id,
    priceId: plan.prices[0]!.id,
    status: days <= 0 ? 'expired' : 'active',
    usedGiB: o.used ?? 40,
    elapsedDays: 30 - days,
    resetInDays: Math.max(1, days),
    expiresInDays: days + (o.slackMin ?? 0) / 1440,
    online: o.online ?? 1,
    sources: o.sources ?? 1,
    label: o.label ?? null,
    tail: o.tail ?? 'a3f9',
  })
  if (o.oldUsage) {
    fixture.oldUsage = o.oldUsage
    fixture.limitBytes = o.oldUsage.trafficBytes
    fixture.deviceLimit = o.oldUsage.maxDevices
  }
  if (o.trial) fixture.trial = true
  return fixture
}

const xiaowang = (leak: boolean) => ({
  balance: 850,
  subs: [
    sub({ label: '我的', days: 23, used: 93, tail: 'a3f9', online: 2, sources: 2 }),
    sub({ label: '妈妈的 iPad', plan: BASIC, days: 5, used: 12, tail: '7c21', online: 1, sources: leak ? 7 : 1 }),
  ],
})
const single = (o: ProtoSub, balance = 0) => ({ balance, subs: [sub(o)] })

const DATA: Readonly<Record<ProtoScenario, () => { balance: number; subs: SubFixture[] }>> = {
  'proto-s1': () => single({ used: 92 }),
  'proto-s2': () => xiaowang(false),
  'proto-s3': () => single({}),
  'proto-s4': () => single({ days: 24, used: 20, slackMin: 30 }),
  'proto-s5a': () => single({ used: 60 }),
  'proto-s5b': () => xiaowang(false),
  'proto-s6': () => xiaowang(true),
  'proto-s7': () => single({}, 1200),
  'proto-s7b': () => single({}, 5000),
  'proto-s7c': () => single({}, 2950),
  'proto-s8': () => single({ days: -3, used: 47 }),
  // 余额 ¥0.20，优惠码 LUCKY99 把续费压到 ¥0.30：用尽余额还差 ¥0.10，低于在线支付最低额（A 路 below_minimum）
  'proto-s7d': () => single({}, 20),
  'proto-s9': () => ({
    balance: 0,
    subs: [
      sub({ label: '我的', days: 20, used: 30, tail: 'a3f9', oldUsage: { trafficBytes: 50 * GIB, maxDevices: 2, throttleKbps: null } }),
      sub({ label: '备用机', plan: BASIC, days: 1, used: 1, tail: '5e60', trial: true }),
    ],
  }),
}

/** 每个场景开始时进入的页面（原型 start；兑换场景从钱包的兑换页开始） */
export const PROTO_START: Readonly<Record<ProtoScenario, string>> = {
  'proto-s1': '/subs',
  'proto-s2': '/subs',
  'proto-s3': '/plans',
  'proto-s4': '/subs',
  'proto-s5a': '/wallet/redeem',
  'proto-s5b': '/wallet/redeem',
  'proto-s6': '/subs',
  'proto-s7': '/subs',
  'proto-s7b': '/subs',
  'proto-s7c': '/subs',
  'proto-s8': '/subs',
  'proto-s7d': '/subs',
  'proto-s9': '/subs',
}

export function buildProto(s: ProtoScenario): CustomerState {
  const { balance, subs } = DATA[s]()
  return {
    subs,
    balance,
    ledger: balance > 0 ? [{ kind: 'balance_topup', delta: balance, memo: '充值', at: new Date(mockNow() - DAY_MS).toISOString() }] : [],
    orders: [],
    announcements: [],
    redemptions: [],
    usedCodes: new Set(),
  }
}
