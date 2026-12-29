import { describe, expect, it } from 'vitest'
import { periodOf, periodUnit, type Price } from '../common/catalog'
import { payReturnUrl, paySuccessText } from '../common/PayFlow'
import { makeNaming } from '../common/purchase'
import { rebuyQuery } from '../common/orders'
import { balanceSplit } from '../common/quote'
import { BASIC, GIB, link, ONCE, PLANS as BASE_PLANS, quote, row, split, STD, sub } from '../common/testing'
import { confirmCopy, payCopy, tierNote } from './copy'
import { sameLengthTier } from '../common/quote'
import { couponLonger, defaultTier, intentOf, landingChoice, landingHref, orderRequest, parseTarget, quoteRequest, sortTiers } from './logic'
import { doneLines, doneQuery, doneSub, paidText, readDone } from './result-copy'

const price = (id: string, unit_amount: number, billing_interval: Price['billing_interval'], interval_count = 1, validity_days: number | null = null): Price => ({
  id,
  unit_amount,
  billing_interval,
  interval_count,
  validity_days,
})
const PLANS = [...BASE_PLANS, ONCE]
const q = (s: string) => new URLSearchParams(s)
const NOW = new Date('2026-10-07T12:00:00Z')

const MINE = sub({ id: 'a', label: '我的', usedGiB: 93, current_period_end: '2026-10-30T12:00:00Z' })
const MOM = sub({ id: 'b', label: '妈妈的 iPad', plan_id: 'basic', plan_name: '基础版', usedGiB: 12, capGiB: 50, current_period_end: '2026-10-12T12:00:00Z' })
const STACKABLE = sub({ id: 's1', stackable: true, plan_id: 'once', plan_name: '流量版', plan_kind: 'one_time', usedGiB: 10, capGiB: 100 })

describe('确认页地址（约定地址）', () => {
  const one = [sub()]
  const two = [MINE, MOM]
  const parse = (s: string, held = one) => parseTarget(q(s), held, PLANS)

  it('续费、换套餐、新买、叠加、重置', () => {
    expect(parse('renew=sub1')).toEqual({ target: { kind: 'renew', subId: 'sub1', fromPlans: false } })
    expect(parse('renew=sub1&from=plans')).toEqual({ target: { kind: 'renew', subId: 'sub1', fromPlans: true } })
    expect(parse('change=sub1&plan=pro')).toEqual({ target: { kind: 'change', subId: 'sub1', planId: 'pro' } })
    expect(parse('reset=sub1')).toEqual({ target: { kind: 'reset', subId: 'sub1' } })
    expect(parse('boost=sub1')).toEqual({ target: { kind: 'boost', subId: 'sub1' } })
    expect(parse('boost=nope')).toEqual({ problem: 'sub_gone' })
    expect(parse('new=pro')).toEqual({ target: { kind: 'new', planId: 'pro' } })
    expect(parse('stack=s1', [STACKABLE])).toEqual({ target: { kind: 'stack', subId: 's1' } })
  })

  it('?plan= 与 ?change-plan=：无份新买，有份先选放到哪里', () => {
    expect(parse('plan=pro', [])).toEqual({ target: { kind: 'new', planId: 'pro' } })
    expect(parse('plan=std')).toEqual({ target: { kind: 'choose', planId: 'std' } })
    expect(parse('change-plan=pro', two)).toEqual({ target: { kind: 'choose', planId: 'pro' } })
  })

  it('landingHref 四种模式', () => {
    expect(landingHref('std', { mode: 'new' }, null)).toBe('#/checkout?new=std')
    expect(landingHref('std', { mode: 'renew', subscription_id: 'a' }, 'std1')).toBe('#/checkout?renew=a&price=std1')
    expect(landingHref('once', { mode: 'stack', subscription_id: 's1' }, null)).toBe('#/checkout?stack=s1')
    expect(landingHref('pro', { mode: 'change', subscription_id: 'b' }, null)).toBe('#/checkout?change=b&plan=pro')
  })

  it('异常地址', () => {
    expect(parse('')).toEqual({ problem: 'missing' })
    expect(parse('renew=nope')).toEqual({ problem: 'sub_gone' })
    // 原来那档价格下架或没记录（迁移来的订阅）时没有 renew_until，但能续：不能落到「这一份现在不能这样操作」
    expect(parse('renew=sub1', [sub({ renew_until: null, renewal_price: null })])).toEqual({ target: { kind: 'renew', subId: 'sub1', fromPlans: false } })
    expect(parse('renew=sub1', [sub({ renewable: false, renew_until: null })])).toEqual({ problem: 'sub_gone' })
    expect(parse('change=sub1&plan=std')).toEqual({ problem: 'sub_gone' })
    expect(parse('new=gone')).toEqual({ problem: 'plan_gone' })
    expect(parse('stack=sub1')).toEqual({ problem: 'sub_gone' })
    expect(parse('stack=s1', [sub({ stackable: false })])).toEqual({ problem: 'sub_gone' })
  })
})

describe('落点页：每人份数上限', () => {
  it('只有 new 一项时自动跳', () => {
    expect(landingChoice([{ mode: 'new' }])).toEqual({ auto: { mode: 'new' }, usable: [{ mode: 'new' }], blocked: [] })
  })

  it('new 与 renew 都可选时不自动跳', () => {
    expect(landingChoice([{ mode: 'new' }, { mode: 'renew', subscription_id: 'a' }])).toEqual({
      auto: null,
      usable: [{ mode: 'new' }, { mode: 'renew', subscription_id: 'a' }],
      blocked: [],
    })
  })

  it('new 置灰时不自动跳，usable 只有 renew', () => {
    expect(
      landingChoice([
        { mode: 'new', disabled_reason: '每人最多 1 份套餐' },
        { mode: 'renew', subscription_id: 'a' },
      ]),
    ).toEqual({
      auto: null,
      usable: [{ mode: 'renew', subscription_id: 'a' }],
      blocked: [{ mode: 'new', disabled_reason: '每人最多 1 份套餐' }],
    })
  })

  it('只有置灰的 new 时 usable 为空', () => {
    expect(landingChoice([{ mode: 'new', disabled_reason: '每人最多 1 份套餐' }])).toEqual({
      auto: null,
      usable: [],
      blocked: [{ mode: 'new', disabled_reason: '每人最多 1 份套餐' }],
    })
  })
})

describe('报价与建单', () => {
  it('报价请求与 choose', () => {
    expect(quoteRequest({ kind: 'renew', subId: 'a', fromPlans: false }, [MINE], 'X')).toEqual({ action: 'renew', subscription_id: 'a', coupon_code: 'X' })
    expect(quoteRequest({ kind: 'change', subId: 'a', planId: 'pro' }, [MINE], null)).toEqual({ action: 'change', subscription_id: 'a', plan_id: 'pro' })
    expect(quoteRequest({ kind: 'new', planId: 'std' }, [MINE], null)).toEqual({ action: 'new', plan_id: 'std', new_copy: true })
    expect(quoteRequest({ kind: 'stack', subId: 's1' }, [STACKABLE], null)).toEqual({ action: 'stack', subscription_id: 's1' })
    expect(quoteRequest({ kind: 'choose', planId: 'std' }, [], null)).toBeNull()
    expect(quoteRequest({ kind: 'reset', subId: 'a' }, [MINE], null)).toEqual({ action: 'reset', subscription_id: 'a' })
  })

  it('买多久：按时长排；默认点名的 → 续费原价格 → 同样长 → 第一档', () => {
    const tiers = [row({ price_id: 'std12', interval: 'year' }), row({ price_id: 'std3', interval_count: 3 }), row({ price_id: 'std1' })]
    expect(sortTiers(tiers).map((r) => r.price_id)).toEqual(['std1', 'std3', 'std12'])
    expect(defaultTier(tiers, sub(), 'std12')?.price_id).toBe('std12')
    expect(defaultTier(tiers, sub(), null)?.price_id).toBe('std1')
    const quarterly = sub({ renewal_price: { id: 'old', unit_amount: 1, billing_interval: 'month', interval_count: 3, available: false } })
    expect(defaultTier(tiers, quarterly, null)?.price_id).toBe('std3')
  })

  it('优惠码够不上门槛：给更长的档里第一个用得上的，不跳到更短的、也不跳过能用的季付去年付', () => {
    const bad = '这个优惠码要订单满 ¥25 才能用'
    const m1 = row({ price_id: 'm1', subtotal: 1500, coupon_error: bad })
    const m3 = row({ price_id: 'm3', interval_count: 3, subtotal: 4000, discount: 800 })
    const y1 = row({ price_id: 'y1', interval: 'year', subtotal: 15000, discount: 3000 })
    const tiers = sortTiers([y1, m3, m1])
    expect(couponLonger(m1, tiers)?.price_id).toBe('m3')
    expect(couponLonger(m3, tiers)).toBeNull()
    // 季付也够不上、年付能用：给年付；更长的都用不上：没有
    expect(couponLonger(m1, [m1, { ...m3, coupon_error: bad, discount: 0 }, y1])?.price_id).toBe('y1')
    expect(couponLonger(m1, [m1, { ...m3, coupon_error: bad, discount: 0 }])).toBeNull()
  })

  it('续费的价格下架后重新报价：地址点名的旧档不在了，按同样时长选在售的新档，不落到第一档', () => {
    // 价格下架后重新取到的这一份：renewal_price 指向旧档、available=false；报价里只有在售档
    const gone = sub({ renewal_price: { id: 'old3', unit_amount: 1, billing_interval: 'month', interval_count: 3, available: false } })
    const fresh = [row({ price_id: 'std1' }), row({ price_id: 'new3', interval_count: 3 }), row({ price_id: 'std12', interval: 'year' })]
    expect(defaultTier(fresh, gone, 'old3')?.price_id).toBe('new3')
  })

  it('选的不是原价那档、它下架了：按用户选的时长改选，不跳回这一份原来的时长', () => {
    // 这一份原价是 1 个月（仍在售），用户这次选了 3 个月、那档下架；重新报价后应停在新的 3 个月
    const monthly = sub({ renewal_price: { id: 'std1', unit_amount: 1, billing_interval: 'month', interval_count: 1, available: true } })
    const fresh = [row({ price_id: 'std1' }), row({ price_id: 'new3', interval_count: 3 }), row({ price_id: 'std12', interval: 'year' })]
    expect(sameLengthTier(fresh, { interval: 'month', interval_count: 3 })?.price_id).toBe('new3')
    expect(defaultTier(fresh, monthly, null)?.price_id).toBe('std1')
    expect(sameLengthTier(fresh, { interval: 'month', interval_count: 6 })).toBeNull()
  })

  it('建单带 as_of 与 expect；stack 路径', () => {
    const r = row({ with_balance: split({ applied: 1200, payable: 1800 }) })
    const qt = quote([r], { balance: 1200 })
    const renew = orderRequest({ target: { kind: 'renew', subId: 'a', fromPlans: false }, quote: qt, row: r, split: r.with_balance, coupon: null })
    expect(renew).toEqual({ path: 'v1/me/subscriptions/a/renew', body: { price_id: 'std1', as_of: qt.as_of, expect: { total: 3000, balance_applied: 1200, payable: 1800 }, use_balance: 1200 } })
    const stack = orderRequest({ target: { kind: 'stack', subId: 's1' }, quote: qt, row: r, split: r.without_balance, coupon: null })
    expect(stack).toEqual({ path: 'v1/me/subscriptions/s1/stack', body: { price_id: 'std1', as_of: qt.as_of, expect: { total: 3000, balance_applied: 0, payable: 3000 } } })
    expect(intentOf(renew)).toEqual({ path: renew.path, body: { price_id: 'std1', use_balance: 1200 } })
  })

  it('加油包：报价不带券码，建单走 /boost 并带所选档的字节数', () => {
    const target = { kind: 'boost', subId: 'a' } as const
    expect(quoteRequest(target, [], 'SAVE10')).toEqual({ action: 'boost', subscription_id: 'a' })
    const r = row({ price_id: null, boost_bytes: 20 * GIB, subtotal: 800, total: 800, with_balance: split({ payable: 800 }) })
    const qt = quote([r])
    expect(orderRequest({ target, quote: qt, row: r, split: r.with_balance, coupon: null })).toEqual({
      path: 'v1/me/subscriptions/a/boost',
      body: { boost_bytes: 20 * GIB, as_of: qt.as_of, expect: { total: 800, balance_applied: 0, payable: 800 } },
    })
  })

  it('余额开关只在两组数之间切换；Forced 时只能用余额', () => {
    const r = row({ with_balance: split({ applied: 1200, payable: 1800 }), without_balance: split({ payable: 3000 }) })
    expect(balanceSplit(r, true).applied).toBe(1200)
    expect(balanceSplit(r, false).payable).toBe(3000)
    const forced = row({ total: 30, with_balance: split({ applied: 30, forced: true }), without_balance: split({ payable: 30 }) })
    expect(balanceSplit(forced, false)).toEqual(forced.with_balance)
  })
})

describe('确认页的钱（原型 S7 / S7b / S7c 与最低额）', () => {
  const methods = '支付宝、微信支付'
  it('S7：余额抵一部分；关掉后写有多少、现在没用', () => {
    const r = row({ with_balance: split({ applied: 1200, payable: 1800 }), without_balance: split({ payable: 3000 }) })
    const qt = quote([r], { balance: 1200 })
    const on = payCopy(qt, r, r.with_balance, true, '续费', methods)
    expect(on.balanceLine).toEqual({ on: true, locked: false, strong: '已用余额 ¥12.00', text: '' })
    expect(on.sum).toEqual({ text: '要付 ', strong: '¥18.00' })
    expect(on.button).toBe('续费，付 ¥18.00')
  })

  it('不用付钱、还退余额', () => {
    const r = row({ total: 0, refund: 900, with_balance: split(), without_balance: split() })
    expect(payCopy(quote([r], { balance: 0 }), r, r.with_balance, true, '换成基础版', methods)).toMatchObject({
      balanceLine: null,
      sum: { text: '这次不用付钱', after: '，多出的 ¥9.00 退到钱包余额' },
      button: '换成基础版',
    })
  })
})

describe('确认页的文字', () => {
  const s4 = sub({ usedGiB: 20, current_period_end: '2026-11-01T12:00:00Z' })
  const naming = makeNaming([s4], undefined)
  // 不限流量的订阅套餐只看剩余付费时间（Go proration.go）：流量两项为 0
  const credit = { paid: 3000, days_left: 24, days_total: 30, traffic_left: 0, traffic_total: 0, ratio_ppm: 800000, estimated: false, legacy_paid: false, legacy_chain: false, worth: 0 }

  it('换便宜：明细里抵多少、退多少，两格对着写流量、设备、到期日', () => {
    const r = row({
      plan_id: 'basic',
      price_id: 'basic1',
      subtotal: 1500,
      credit: 2400,
      credit_detail: credit,
      total: 0,
      refund: 900,
      period_end: '2026-11-07T12:00:00Z',
      previous_end: '2026-11-01T12:00:00Z',
    })
    const c = confirmCopy({ target: { kind: 'change', subId: s4.id, planId: 'basic' }, sub: s4, plan: BASIC, oldPlan: STD, row: r, naming, held: [s4], now: NOW })
    expect(c.rows.find((x) => x.k === '原套餐没用完的部分')?.v).toBe('−¥24.00')
    expect(c.rows.find((x) => x.k === '多出的退回余额')?.v).toBe('+¥9.00')
    expect(c.rows.find((x) => x.k === '原套餐没用完的部分')?.calc).toBe(
      '标准版这期付了 ¥30.00。还剩 24/30 天（80%），¥30.00 × 80% = ¥24.00。按下单那一刻算；送的天数不算钱。',
    )
    expect(c.notes).toEqual(['退回的 ¥9.00 在钱包里，可以用来续费、买套餐，不能提现。'])
    expect(c.swap).toEqual({
      from: { name: '标准版', facts: '每期 100G · 3 台设备 · 到 11月1日' },
      to: { name: '基础版', facts: expect.stringMatching(/^每期 50G · .+ · 到 11月7日$/) },
    })
    const at = { kind: 'change', subId: 'x', planId: 'basic' } as const
    expect(tierNote(at, r)).toBe('退 ¥9')
    expect(tierNote(at, row({ subtotal: 4500, credit: 2400, total: 2100 }))).toBe('抵完付 ¥21')
    expect(tierNote({ kind: 'new', planId: 'basic' }, r)).toBe('')
  })

  it('换套餐：订阅原份也看流量，本期按少的；按月重置的说本月这段取少、后面按天数', () => {
    const detail = { paid: 3000, days_left: 24, days_total: 30, traffic_left: 10 * 2 ** 30, traffic_total: 100 * 2 ** 30, ratio_ppm: 100000, estimated: false, legacy_paid: false, legacy_chain: false, worth: 0 }
    const r = row({ plan_id: 'basic', price_id: 'basic1', subtotal: 1500, credit: 300, credit_detail: detail, total: 1200, refund: 0, period_end: '2026-11-07T12:00:00Z', previous_end: '2026-11-01T12:00:00Z' })
    const copyFor = (oldPlan: typeof STD) => confirmCopy({ target: { kind: 'change', subId: s4.id, planId: 'basic' }, sub: s4, plan: BASIC, oldPlan, row: r, naming, held: [s4], now: NOW })
    const cycle = copyFor(STD)
    expect(cycle.rows.find((x) => x.k === '原套餐没用完的部分')?.calc).toBe(
      '标准版这期付了 ¥30.00。还剩 24/30 天（80%），本期流量还剩 10G/100G（10%），按少的那项算：¥30.00 × 10% = ¥3.00。按下单那一刻算；送的天数和流量不算钱。',
    )
    expect(cycle.notes.some((n) => typeof n === 'string' && n.startsWith('你的流量用得比天数快'))).toBe(true)
    const monthly = copyFor({ ...STD, traffic_reset: 'month' as const })
    expect(monthly.rows.find((x) => x.k === '原套餐没用完的部分')?.calc).toContain("本月流量还剩 10G/100G（10%），本月这段按天数和流量里少的那项算、后面的月份按天数算：")
    expect(monthly.notes.some((n) => typeof n === 'string' && n.startsWith('你的流量用得比天数快'))).toBe(false)
  })

  it('换套餐：转过来的套餐说明是估的；抵扣比新价多时说折成了几天、不退钱', () => {
    const detail = { ...credit, paid: 8208, estimated: true, worth: 8208 }
    const r = row({ plan_id: 'basic', price_id: 'basic1', subtotal: 1500, credit: 1500, credit_detail: detail, extend_days: 91, total: 0, refund: 0, period_end: '2027-02-07T12:00:00Z', previous_end: '2026-11-01T12:00:00Z' })
    const c = confirmCopy({ target: { kind: 'change', subId: s4.id, planId: 'basic' }, sub: s4, plan: BASIC, oldPlan: STD, row: r, naming, held: [s4], now: NOW })
    expect(c.rows.find((x) => x.k === '原套餐没用完的部分')?.calc).toMatch(/^标准版是转过来的、没有付款记录，按它现在一期的价钱 ¥82\.08 算。/)
    expect(c.rows.find((x) => x.k === '原套餐没用完的部分')?.calc).toMatch(/= ¥82\.08，只抵到基础版的价钱 ¥15\.00。/)
    expect(c.notes).toContainEqual({ b: '没用完的部分比基础版的价钱还多，多出的折成 91 天', rest: '，加在新到期日的后面，不退钱。' })
  })

  it('换套餐：转过来的套餐有原来的付款记录时，按最近一次付的算、不说是估的', () => {
    const detail = { ...credit, paid: 10000, estimated: true, legacy_paid: true, worth: 9999 }
    const r = row({ plan_id: 'basic', price_id: 'basic1', subtotal: 50000, credit: 9999, credit_detail: detail, total: 40001, refund: 0, period_end: '2026-12-01T12:00:00Z', previous_end: '2126-11-01T12:00:00Z' })
    const c = confirmCopy({ target: { kind: 'change', subId: s4.id, planId: 'basic' }, sub: s4, plan: BASIC, oldPlan: STD, row: r, naming, held: [s4], now: NOW })
    const calc = c.rows.find((x) => x.k === '原套餐没用完的部分')?.calc
    expect(calc).toMatch(/^标准版是转过来的，按原来最近一次付的 ¥100\.00 算。/)
    expect(calc).not.toContain('估')
    expect(calc).toContain('= ¥99.99。')
  })

  it('换套餐：转过来的套餐实付是顺着被换掉的旧单追出来的，说清含那几单、最多算一期价', () => {
    const detail = { ...credit, paid: 3000, estimated: true, legacy_paid: true, legacy_chain: true, worth: 2999 }
    const r = row({ plan_id: 'basic', price_id: 'basic1', subtotal: 50000, credit: 2999, credit_detail: detail, total: 47001, refund: 0, period_end: '2026-12-01T12:00:00Z', previous_end: '2126-11-01T12:00:00Z' })
    const c = confirmCopy({ target: { kind: 'change', subId: s4.id, planId: 'basic' }, sub: s4, plan: BASIC, oldPlan: STD, row: r, naming, held: [s4], now: NOW })
    const calc = c.rows.find((x) => x.k === '原套餐没用完的部分')?.calc
    expect(calc).toMatch(/^标准版是转过来的，按旧订单记录估算这期的金额为 ¥30\.00（含被换掉的那几单，最多算一期的价钱）。/)
    expect(calc).not.toContain('最近一次付的')
  })

  it('换套餐：转过来的套餐原来实付 0 时，说明为什么没有抵的', () => {
    const detail = { ...credit, paid: 0, days_left: 0, days_total: 0, ratio_ppm: 0, estimated: false, legacy_paid: true, worth: 0 }
    const r = row({ plan_id: 'basic', price_id: 'basic1', subtotal: 1500, credit: 0, credit_detail: detail, total: 1500, refund: 0, period_end: '2026-12-01T12:00:00Z', previous_end: '2126-11-01T12:00:00Z' })
    const c = confirmCopy({ target: { kind: 'change', subId: s4.id, planId: 'basic' }, sub: s4, plan: BASIC, oldPlan: STD, row: r, naming, held: [s4], now: NOW })
    expect(c.rows.some((x) => x.k === '原套餐没用完的部分')).toBe(false)
    expect(c.notes).toContainEqual({ b: '标准版这期实付 ¥0.00，没有可抵的钱', rest: '，按基础版的价钱付。' })
    // 本站付费的 0 元（不是转过来的）不说这句
    const local = confirmCopy({ target: { kind: 'change', subId: s4.id, planId: 'basic' }, sub: s4, plan: BASIC, oldPlan: STD, row: { ...r, credit_detail: { ...detail, legacy_paid: false } }, naming, held: [s4], now: NOW })
    expect(local.notes.some((n) => typeof n !== 'string' && n.b.includes('没有可抵的钱'))).toBe(false)
  })

  it('换套餐：转过来的套餐抵扣封顶又折不成天数（换去一次性）时，写明多出的不退', () => {
    const detail = { ...credit, paid: 8208, estimated: true, worth: 8208 }
    const r = row({ plan_id: 'once', price_id: 'once1', subtotal: 2000, credit: 2000, credit_detail: detail, extend_days: 0, total: 0, refund: 0 })
    const c = confirmCopy({ target: { kind: 'change', subId: s4.id, planId: 'once' }, sub: s4, plan: ONCE, oldPlan: STD, row: r, naming, held: [s4], now: NOW })
    expect(c.notes).toContainEqual({ b: '没用完的部分比流量版的价钱还多，多出的 ¥62.08 不退', rest: '，也折不成天数。' })
    expect(c.notes.some((n) => typeof n !== 'string' && n.rest.includes('加在新到期日'))).toBe(false)
  })

  it('换套餐：一次性原份取天数与流量里少的；永久的只看流量；流量用得快时提醒', () => {
    const once = sub({ id: 'o1', plan_id: 'once', plan_name: '流量版', plan_kind: 'one_time', usedGiB: 60, current_period_end: '2026-10-22T12:00:00Z' })
    const r = (detail: typeof credit, c: number) => row({ plan_id: 'std', price_id: 'std1', subtotal: 3000, credit: c, credit_detail: detail, total: 3000 - c })
    const args = (s: typeof once, rr: ReturnType<typeof row>) =>
      ({ target: { kind: 'change', subId: s.id, planId: 'std' }, sub: s, plan: STD, oldPlan: ONCE, row: rr, naming: makeNaming([s], undefined), held: [s], now: NOW }) as const
    const half = { paid: 2000, days_left: 15, days_total: 30, traffic_left: 40 * GIB, traffic_total: 100 * GIB, ratio_ppm: 400000, estimated: false, legacy_paid: false, legacy_chain: false, worth: 0 }
    const c = confirmCopy(args(once, r(half, 800)))
    expect(c.rows.find((x) => x.k === '原套餐没用完的部分')?.calc).toBe(
      '流量版付了 ¥20.00。还剩 15/30 天（50%），流量还剩 40G/100G（40%），按少的那项算：¥20.00 × 40% = ¥8.00。按下单那一刻算；送的天数和流量不算钱。',
    )
    expect(c.notes.some((n) => typeof n === 'string' && n.startsWith('你的流量用得比天数快'))).toBe(true)
    const forever = { ...once, permanent: true, current_period_end: null }
    const perm = { paid: 2000, days_left: 0, days_total: 0, traffic_left: 40 * GIB, traffic_total: 100 * GIB, ratio_ppm: 400000, estimated: false, legacy_paid: false, legacy_chain: false, worth: 0 }
    const p = confirmCopy(args(forever, r(perm, 800)))
    expect(p.rows.find((x) => x.k === '原套餐没用完的部分')?.calc).toBe(
      '流量版付了 ¥20.00。流量还剩 40G/100G（40%），¥20.00 × 40% = ¥8.00。按下单那一刻算；送的流量不算钱。',
    )
    expect(p.notes.some((n) => typeof n === 'string' && n.startsWith('你的流量用得比天数快'))).toBe(false)
  })

  it('叠加：总流量与有效期', () => {
    const r = row({ validity_days: 30, period_end: '2026-11-19T12:00:00Z', subtotal: 2000 })
    const c = confirmCopy({
      target: { kind: 'stack', subId: STACKABLE.id },
      sub: STACKABLE,
      plan: ONCE,
      row: r,
      naming: makeNaming([STACKABLE], undefined),
      held: [STACKABLE],
      now: NOW,
    })
    expect(c.rows.find((x) => x.k === '总流量')?.v).toBe('剩 90G → 加完 190G')
    expect(c.rows.find((x) => x.k === '有效期')?.v).toMatch(/→/)
  })

  it('重置：清零已用，送的流量保留，能用满上限 + 送的', () => {
    const one = sub({ usedGiB: 110, bonus_bytes: 20 * GIB, reset_price: 1500, reset_limit: 2, resets_used: 1 })
    const c = confirmCopy({ target: { kind: 'reset', subId: one.id }, sub: one, plan: STD, row: row({ subtotal: 1500 }), naming: makeNaming([one], undefined), held: [one], now: NOW })
    expect(c.rows.find((x) => x.k === '重置后能用')?.v).toBe('10G → 120G')
    expect(c.item).toEqual({ name: '标准版', facts: '本期已用 110G / 120G', pill: '本期还能买 1 次' })
  })

  it('续费：剩的流量到期不累加', () => {
    const one = sub({ usedGiB: 92 })
    const c = confirmCopy({ target: { kind: 'renew', subId: one.id, fromPlans: true }, sub: one, plan: STD, row: row(), naming: makeNaming([one], undefined), held: [one], now: NOW })
    expect(c.notes[0]).toMatch(/^剩下的 8G 用到 10月\d+日，不累加到下一期。$/)
    expect(c.alt?.href).toBe(`#/checkout?new=${one.plan_id}`)
  })

  it('续费：套餐不接新购时不给「另买一份」（点进去报价必然 409 不接受新购）', () => {
    const one = sub()
    const c = confirmCopy({ target: { kind: 'renew', subId: one.id, fromPlans: true }, sub: one, plan: { ...STD, allow_new_purchase: false }, row: row(), naming: makeNaming([one], undefined), held: [one], now: NOW })
    expect(c.alt).toBeUndefined()
  })

  it('续费：提前续过一次后，本期流量按清零日（next_reset_at）写，不按已往后延的到期日', () => {
    const early = sub({ usedGiB: 92, current_period_end: '2026-11-19T12:00:00Z', next_reset_at: '2026-10-19T12:00:00Z' })
    const c = confirmCopy({ target: { kind: 'renew', subId: early.id, fromPlans: false }, sub: early, plan: STD, row: row(), naming: makeNaming([early], undefined), held: [early], now: NOW })
    expect(c.notes[0]).toBe('剩下的 8G 用到 10月19日，不累加到下一期。')
  })
})

describe('完成页', () => {
  it('上下文经地址带到收银台回跳之后', () => {
    const ctx = { kind: 'stack' as const, subId: 'a', was: null, oldPlan: null, refund: 0, waived: 0, revive: false, stackBytes: 100 * GIB, until: null }
    expect(readDone(new URLSearchParams(doneQuery(ctx)))).toEqual(ctx)
  })

  it('花了多少：余额、渠道、免掉的差价', () => {
    const pay = (amount: number, method?: string) => ({ status: 'succeeded', amount, created_at: '', method, provider_name: 'W9 演示收银（假商户）' })
    expect(paidText({ balance_applied: 850, payments: [pay(950, 'alipay')] })).toBe('余额付了 ¥8.50，支付宝付了 ¥9.50')
    expect(paidText({ balance_applied: 0, payments: [] }, 30)).toBe('零头 ¥0.30 已免')
    expect(paidText({ balance_applied: 0, payments: [pay(3000, 'offline')] })).toBe('线下收款 ¥30.00')
    expect(paidText({ balance_applied: 850, payments: [pay(950, 'offline')] })).toBe('余额付了 ¥8.50，线下收款 ¥9.50')
  })

  it('落到的那一份按订单详情的 subscription_id 认', () => {
    const old = sub({ id: 'o', current_period_end: '2026-11-07T12:00:00Z' })
    const fresh = sub({ id: 'n', current_period_end: '2026-11-07T12:00:00Z' })
    expect(doneSub({ subscription_id: 'n' }, { kind: 'new', subId: null }, [old, fresh])?.id).toBe('n')
    expect(doneSub({ subscription_id: null }, { kind: 'stack', subId: 'o' }, [old, fresh])?.id).toBe('o')
  })

  it('续费好了', () => {
    const o = { balance_applied: 0, paid_amount: 3000, payments: [], plan_name: '标准版' } as never
    const s = sub({ current_period_end: '2026-11-19T12:00:00Z' })
    const lines = doneLines(
      { kind: 'renew', subId: s.id, was: '2026-10-19T12:00:00Z', oldPlan: null, refund: 0, waived: 0, revive: false, stackBytes: 0, until: null },
      o,
      s,
      STD,
      [s],
      makeNaming([s], undefined),
      null,
    )
    expect(lines.title).toBe('续费好了')
    expect(lines.showNewLink).toBe(false)
  })

  it('换套餐：「发生了什么」写旧套餐名（地址里的 old=），不写换完的新名字', () => {
    const o = { balance_applied: 0, paid_amount: 1200, payments: [], plan_name: '进阶版', subscription_period_end: '2026-11-07T12:00:00Z' } as never
    // 换完之后订阅已是进阶版
    const changed = sub({ id: 'a', plan_id: 'pro', plan_name: '进阶版' })
    const other = sub({ id: 'b' })
    const ctx = readDone(q('k=change&sub=a&old=标准版'))
    const multi = makeNaming([changed, other], [link('a', 'w0EE'), link('b', 'k2Zq')])
    expect(doneLines(ctx, o, changed, undefined, [changed, other], multi, null).happened[0]).toBe('「标准版 ····w0EE」已换成进阶版，用到 11月7日')
    // 起了名的照用名字；只有一份时写「你的标准版」
    const named = { ...changed, label: '妈妈的' }
    expect(doneLines(ctx, o, named, undefined, [named, other], makeNaming([named, other], undefined), null).happened[0]).toMatch(/^「妈妈的」已换成进阶版/)
    expect(doneLines(ctx, o, changed, undefined, [changed], makeNaming([changed], undefined), null).happened[0]).toMatch(/^你的标准版已换成进阶版/)
  })
})

describe('目录文案', () => {
  it('价格档归档与文案', () => {
    expect([periodOf(price('a', 1, 'month', 3)), periodOf(price('b', 1, 'year')), periodOf(price('c', 1, 'one_time'))]).toEqual(['3m', '12m', 'once'])
    expect([periodUnit('3m'), periodUnit('once')]).toEqual(['/ 季', ''])
  })
})

describe('支付', () => {
  it('回跳地址相对入口页解析、带 paid=1', () => {
    expect(payReturnUrl('o1', 'https://panel.example.com/#/checkout?plan=x')).toBe('https://panel.example.com/#/orders/o1?paid=1')
  })

  it('成功文案按订单种类', () => {
    const base = { paid_amount: 0, total_amount: 5000 }
    expect(paySuccessText({ ...base, kind: 'upgrade' })).toBe('已换好，链接不变')
    expect(paySuccessText({ ...base, kind: 'topup' })).toBe('余额 +¥50.00')
    // 到期日按站点时区：同一时刻在上海已是次日
    const renewal = { ...base, kind: 'renewal' as const, subscription_period_end: '2026-12-31T16:30:00Z' }
    expect(paySuccessText(renewal, 'Asia/Shanghai')).toBe('已开通，有效期至 2027-01-01')
    expect(paySuccessText(renewal, 'America/New_York')).toBe('已开通，有效期至 2026-12-31')
  })
})

describe('改用余额付：按原单重下的确认页参数', () => {
  const item = (plan: string | null, price: string | null) => [{ name: 'x', quantity: 1, unit_amount: 100, line_amount: 100, plan_id: plan, price_id: price }]
  it('各种类按套餐、价格档、那一份回确认页；充值与缺信息的不给', () => {
    expect(rebuyQuery({ kind: 'new', subscription_id: null, items: item('p1', 'pr1') })).toEqual({ new: 'p1', price: 'pr1' })
    expect(rebuyQuery({ kind: 'renewal', subscription_id: 's1', items: item('p1', 'pr1') })).toEqual({ renew: 's1', price: 'pr1' })
    expect(rebuyQuery({ kind: 'stack', subscription_id: 's1', items: item('p1', 'pr1') })).toEqual({ stack: 's1', price: 'pr1' })
    expect(rebuyQuery({ kind: 'upgrade', subscription_id: 's1', items: item('p2', 'pr2') })).toEqual({ change: 's1', plan: 'p2', price: 'pr2' })
    expect(rebuyQuery({ kind: 'traffic_reset', subscription_id: 's1', items: item('p1', null) })).toEqual({ reset: 's1' })
    expect(rebuyQuery({ kind: 'topup', subscription_id: null, items: item(null, null) })).toBeNull()
    expect(rebuyQuery({ kind: 'new', subscription_id: null, items: [] })).toBeNull()
  })
})
