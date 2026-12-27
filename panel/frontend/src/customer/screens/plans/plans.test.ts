import { describe, expect, it } from 'vitest'
import { href } from '../../../core/router'
import { makeNaming } from '../common/purchase'
import { BASIC, GIB, ONCE, PRO, STD, sub } from '../common/testing'
import { listable } from '../common/catalog'
import { cardPrice, defaultPeriod, nodeSections, onceFrom, periodChoices, planCardView, renewOrder, withPeriod } from './labels'

const NOW = new Date('2026-10-07T12:00:00Z')
const one = sub({ current_period_end: '2026-10-19T12:00:00Z', renew_until: '2026-11-19T12:00:00Z' })
const onceHeld = sub({ plan_id: 'once', plan_name: '流量版', plan_kind: 'one_time', renewable: false, stackable: true })

describe('选购页套餐卡', () => {
  it('没有份：?new= 带主价格的 &price=，小字今天起到', () => {
    const v = planCardView(STD, [], makeNaming([], undefined), NOW)
    expect(v).toMatchObject({ label: '购买', cta: '购买', href: href('/checkout', { new: 'std', price: 'std1' }), primary: true, tag: { text: '推荐', tone: 'brand' } })
    expect(v.note).toMatch(/^今天起到 11月\d+日$/)
  })

  it('选了年付：&price= 换成年付那档，今天起到按一年算', () => {
    const year = STD.prices.find((p) => p.id === 'std12')!
    const v = planCardView(STD, [], makeNaming([], undefined), NOW, year)
    expect(v.href).toBe(href('/checkout', { new: 'std', price: 'std12' }))
    expect(v.note).toMatch(/^今天起到 2027年10月\d+日$/)
    expect(planCardView(STD, [one], makeNaming([one], undefined), NOW, year).href).toBe(href('/checkout', { renew: one.id, from: 'plans', price: 'std12' }))
    expect(planCardView({ ...STD, id: 'pro' }, [one], makeNaming([one], undefined), NOW, year).href).toBe(href('/checkout', { plan: 'pro', price: 'std12' }))
  })

  it('持有同款订阅可续：续费直接去续费确认页（?renew=<那份>&from=plans，与主卡续费一样，不先问放到哪里）', () => {
    const v = planCardView(STD, [one], makeNaming([one], undefined), NOW)
    expect(v).toMatchObject({
      label: '续费',
      cta: '续费',
      href: href('/checkout', { renew: one.id, from: 'plans', price: 'std1' }),
      primary: true,
      current: true,
      tag: { text: '你在用', tone: 'ok' },
      // 要给别人另买一份由续费确认页的出路给（from=plans），卡上不重复
      note: null,
    })
  })

  it('持有同款一次性可叠加：再买一份', () => {
    const v = planCardView(ONCE, [onceHeld], makeNaming([onceHeld], undefined), NOW)
    expect(v).toMatchObject({
      label: '再买一份',
      cta: '再买一份',
      // 一次性只有一档，不带 &price=
      href: href('/checkout', { plan: 'once' }),
      note: null,
    })
  })

  it('持有同款但不能续：买这个 + 原来那份不能续', () => {
    const dead = sub({ renewable: false, renew_until: null })
    const v = planCardView(STD, [dead], makeNaming([dead], undefined), NOW)
    expect(v).toMatchObject({
      label: '购买',
      href: href('/checkout', { plan: 'std', price: 'std1' }),
      note: '原来那份不能续，会另开一份',
      current: true,
    })
  })

  it('没持有的套餐：买这个 + ?plan= + 另开或换掉', () => {
    const v = planCardView({ ...STD, id: 'pro', name: '进阶版' }, [one], makeNaming([one], undefined), NOW)
    expect(v).toMatchObject({
      label: '购买',
      cta: '购买',
      href: href('/checkout', { plan: 'pro', price: 'std1' }),
      note: null,
      current: false,
    })
  })

  it('推荐 tag（没有在用同款时）', () => {
    expect(planCardView(STD, [one], makeNaming([one], undefined), NOW).tag).toEqual({ text: '你在用', tone: 'ok' })
    expect(planCardView(STD, [], makeNaming([], undefined), NOW).tag).toEqual({ text: '推荐', tone: 'brand' })
  })

  describe('planCardView 你在用的用量', () => {
    const naming = makeNaming([], undefined)

    it('持有标准版时 shown 用 usage、nextUsage 写下期变化', () => {
      const s = sub({
        plan_id: 'std',
        usage: { traffic_bytes: 50 * GIB, device_limit: 2, throttle_kbps: null },
        next_usage: { traffic_bytes: 100 * GIB, device_limit: 3, throttle_kbps: null },
      })
      const v = planCardView(STD, [s], naming)
      expect(v.shown.traffic_bytes).toBe(50 * GIB)
      expect(v.shown.max_devices).toBe(2)
      expect(v.nextUsage).toBe('下期起每期 100G，3 台设备同时用')

      const other = planCardView(BASIC, [s], naming)
      expect(other.shown).toBe(BASIC)
      expect(other.nextUsage).toBeNull()
    })

    it('next_usage 为 null 时不写下期、shown 仍用 usage', () => {
      const s = sub({
        plan_id: 'std',
        usage: { traffic_bytes: 50 * GIB, device_limit: 2, throttle_kbps: null },
        next_usage: null,
      })
      const v = planCardView(STD, [s], naming)
      expect(v.nextUsage).toBeNull()
      expect(v.shown.traffic_bytes).toBe(50 * GIB)
    })
  })

  it('同款可续的次序与服务端一致', () => {
    const late = sub({ id: 'late', current_period_end: '2026-12-01T00:00:00Z' })
    const early = sub({ id: 'early', current_period_end: '2026-10-10T00:00:00Z' })
    const gone = sub({ id: 'gone', status: 'expired', current_period_end: '2026-10-01T00:00:00Z' })
    expect(renewOrder([gone, late, early]).map((s) => s.id)).toEqual(['early', 'late', 'gone'])
  })
})

describe('付款时长分段', () => {
  const quarterOnly = { ...PRO, id: 'q', prices: PRO.prices.filter((p) => p.interval_count === 3) }

  it('选项是在列按时间套餐时长的并集，从短到长，缺省月付', () => {
    expect(periodChoices([BASIC, quarterOnly, ONCE])).toEqual(['1m', '3m', '12m'])
    expect(defaultPeriod(['1m', '3m', '12m'])).toBe('1m')
  })

  it('一次性页签带最便宜的价', () => {
    expect(onceFrom([BASIC, ONCE, { ...ONCE, prices: [{ ...ONCE.prices[0]!, unit_amount: 1200 }] }])).toBe(1200)
    expect(onceFrom([BASIC])).toBeNull()
  })

  it('没有月付时缺省最短的那档；一档都没有为 null', () => {
    expect(defaultPeriod(periodChoices([quarterOnly]))).toBe('3m')
    expect(defaultPeriod([])).toBeNull()
  })

  it('选中年付：大价格换年付、单位 / 年', () => {
    expect(cardPrice(STD, '12m')).toEqual({ price: STD.prices[2], unit: '/ 年', perMonth: '折合 ¥25 / 月', save: null })
    expect(cardPrice(STD, '3m').perMonth).toBe('折合 ¥28 / 月')
    expect(cardPrice(STD, '1m')).toEqual({ price: STD.prices[0], unit: '/ 月', perMonth: null, save: null })
  })

  it('「省 ¥X」比的是按月付满同样时长：流量给得一样才写', () => {
    const monthly = { ...STD, traffic_reset: 'month' as const }
    expect(cardPrice(monthly, '12m').save).toBe('省 ¥60')
    expect(cardPrice(monthly, '3m').save).toBe('省 ¥6')
    expect(cardPrice(monthly, '1m').save).toBeNull()
    // 随付款时长重置：年付整年只给一份流量，不能说省；不限流量的没有这回事
    expect(cardPrice(STD, '12m').save).toBeNull()
    expect(cardPrice({ ...STD, traffic_bytes: null }, '12m').save).toBe('省 ¥60')
    // 没有月付价可比；长的比按月付还贵
    expect(cardPrice({ ...monthly, prices: monthly.prices.slice(1) }, '12m').save).toBeNull()
    expect(cardPrice({ ...monthly, prices: [monthly.prices[0]!, { ...monthly.prices[2]!, unit_amount: 36000 }] }, '12m').save).toBeNull()
  })

  it('按所选时长筛：没有这一档的套餐不列（选年付时只有季付的那款要去掉）', () => {
    expect(withPeriod([STD, quarterOnly], '12m').map((p) => p.id)).toEqual([STD.id])
    expect(withPeriod([STD, quarterOnly], '3m').map((p) => p.id)).toEqual([STD.id, 'q'])
    expect(withPeriod([STD, quarterOnly], null).map((p) => p.id)).toEqual([STD.id, 'q'])
  })

  it('一档价都没有：不报错，价格为空', () => {
    expect(cardPrice({ ...STD, prices: [] }, '1m')).toEqual({ price: null, unit: '', perMonth: null, save: null })
  })
})

describe('选购页列哪些套餐（listable）', () => {
  const held = new Set(['std'])
  it('接新购的都列', () => expect(listable({ ...STD, id: 'x' }, held)).toBe(true))
  it('关了新购、名下没有：不列', () => expect(listable({ ...STD, id: 'x', allow_new_purchase: false }, held)).toBe(false))
  it('关了新购、名下有且能续：列（只剩续）', () => expect(listable({ ...STD, allow_new_purchase: false }, held)).toBe(true))
  it('关了新购也关了续：名下有也不列', () => expect(listable({ ...STD, allow_new_purchase: false, allow_renewal: false }, held)).toBe(false))
})

describe('独立节点页签的分组与搜索', () => {
  const item = (name: string, held: boolean, can_buy = true, description = '') => ({ name, description, held, can_buy })
  const items = [item('首尔 01', false, false), item('东京专线', false, true, '适合看视频'), item('香港 IPLC', true, false), item('大阪 01', false, true, '日本原生 IP')]
  const gifted = [{ node_name: '洛杉矶 01' }]

  it('持有的进「我的」，其余能买的在前、暂停销售的沉底（不按名字排）', () => {
    const s = nodeSections(items, gifted, '')
    expect(s.mine.map((i) => i.name)).toEqual(['香港 IPLC'])
    expect(s.gifted).toEqual(gifted)
    expect(s.rest.map((i) => i.name)).toEqual(['东京专线', '大阪 01', '首尔 01'])
  })

  it('搜索按名字或说明包含、不分大小写，两组一起筛', () => {
    expect(nodeSections(items, gifted, ' 日本 ').rest.map((i) => i.name)).toEqual(['大阪 01'])
    const s = nodeSections(items, gifted, 'iplc')
    expect([s.mine.length, s.gifted.length, s.rest.length]).toEqual([1, 0, 0])
    expect(nodeSections(items, gifted, '洛杉矶').gifted).toEqual(gifted)
  })
})
