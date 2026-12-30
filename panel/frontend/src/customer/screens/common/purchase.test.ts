import { describe, expect, it } from 'vitest'
import { planTraffic, resetPriceText } from './catalog'
import { day, dayTime, endAfter, gb, heldSubs, isLow, linkTail, makeNaming, nameIdeas, defaultCopyName, periodLabel, profileName, resetsLeft } from './purchase'
import { BASIC, GIB, ONCE, STD, link, sub } from './testing'

// 叫法（原型 sn / dn / who）、流量不足、候选名、重名必填
const MINE = sub({ id: 'a', label: '我的', usedGiB: 93 })
const MOM = sub({ id: 'b', label: '妈妈的 iPad', plan_id: 'basic', plan_name: '基础版', capGiB: 50, usedGiB: 12 })
const PLAIN = sub({ id: 'c' })

describe('叫法', () => {
  it('只有一份时直接说「你的标准版」，看不到任何「哪一份」', () => {
    const n = makeNaming([PLAIN], [link('c', 'a3f9')])
    expect(n.multi).toBe(false)
    expect(n.sn(PLAIN)).toBe('标准版')
    expect(n.who(PLAIN)).toBe('你的标准版')
    expect(n.dn(PLAIN)).toBe('标准版 ····a3f9')
  })

  it('多份时用备注名；没备注用套餐名，全名才带链接尾号', () => {
    const n = makeNaming([MINE, MOM, PLAIN], [link('a', 'a3f9'), link('b', '7c21'), link('c', '9e0d')])
    expect(n.sn(MOM)).toBe('妈妈的 iPad')
    expect(n.dn(MOM)).toBe('妈妈的 iPad · 基础版')
    expect(n.who(MOM)).toBe('「妈妈的 iPad · 基础版」')
    expect(n.sn(PLAIN)).toBe('标准版')
    expect(n.dn(PLAIN)).toBe('标准版 ····9e0d')
    expect(n.tail(PLAIN)).toBe('9e0d')
  })

  it('同款都没起名字按购买先后加序号，跳过起过的名字；页签换顺序时序号不变', () => {
    const first = sub({ id: '01' })
    const second = sub({ id: '02' })
    const taken = sub({ id: '03', label: '标准版 2' })
    const links = [link('01', 'a3f9'), link('02', '7c21')]
    for (const held of [[first, second, taken], [taken, second, first]]) {
      const n = makeNaming(held, links)
      expect(held.map(n.sn).sort()).toEqual(['标准版', '标准版 2', '标准版 3'])
      expect(n.sn(first)).toBe('标准版')
      expect(n.dn(second)).toBe('标准版 3 ····7c21')
    }
  })

  it('链接尾号取最后一段的末 4 位；配置名预览与服务端同一规则', () => {
    expect(linkTail('https://sub.example.com/s/abcdefa3f9?x=1')).toBe('a3f9')
    expect(linkTail(undefined)).toBe('')
    expect(profileName('Pandora', '  ', '标准版')).toBe('Pandora · 标准版')
    expect(profileName('Pandora', '妈妈的 iPad', '标准版')).toBe('妈妈的 iPad')
  })

  it('手上的份：生效中与过期 30 天内能救回的；彻底停用的不列', () => {
    const revivable = sub({ id: 'r', status: 'expired', changeable: true, renewable: true })
    const dead = sub({ id: 'd', status: 'expired', changeable: false, renewable: false })
    expect(heldSubs([PLAIN, revivable, dead]).map((s) => s.id)).toEqual(['c', 'r'])
  })
})

describe('流量与名字', () => {
  it('流量快用完：已用（含送的流量）过 80%', () => {
    expect(isLow(sub({ usedGiB: 80 }))).toBe(true)
    expect(isLow(sub({ usedGiB: 79 }))).toBe(false)
    expect(isLow(sub({ usedGiB: 92 }))).toBe(true)
    expect(isLow(sub({ usedGiB: 92, bonus_bytes: 30 * GIB }))).toBe(false)
    expect(isLow(sub({ usedGiB: 40 }))).toBe(false)
    expect(isLow(sub({ quotas: [] }))).toBe(false)
  })

  it('候选名排除别的份已经用的，不排除自己', () => {
    expect(nameIdeas([MINE, MOM], null)).toEqual(['爸爸的手机', '工作电脑', '孩子的平板'])
    expect(nameIdeas([MINE, MOM], MOM)).toEqual(['妈妈的 iPad', '爸爸的手机', '工作电脑', '孩子的平板'])
  })

  it('另买同款的默认名：套餐名加序号，跳过已用的名字；没有同款时不预填', () => {
    expect(defaultCopyName([PLAIN], 'std', '标准版')).toBe('标准版 2')
    expect(defaultCopyName([PLAIN, sub({ id: 'p2', label: '标准版 3' })], 'std', '标准版')).toBe('标准版 4')
    expect(defaultCopyName([MINE, sub({ id: 'p3', label: '标准版 2' })], 'std', '标准版')).toBe('标准版 3')
    expect(defaultCopyName([PLAIN], 'pro', '进阶版')).toBe('')
    // 与 Go LabelWithSuffix 一样整体不超过 16 个字
    const long = defaultCopyName([PLAIN], 'std', '一二三四五六七八九十一二三四五六七')
    expect(long).toBe('一二三四五六七八九十一二三四 2')
    expect(Array.from(long)).toHaveLength(16)
  })

  it('短写法与日期', () => {
    expect([gb(8 * GIB), gb(107 * GIB), gb(1.5 * GIB), gb(2048 * GIB), gb(300 * 1024 ** 2)]).toEqual(['8G', '107G', '1.5G', '2T', '300M'])
    expect(day('2026-11-19T12:00:00', new Date('2026-10-07T00:00:00'))).toBe('11月19日')
    expect(day('2027-01-02T12:00:00', new Date('2026-10-07T00:00:00'))).toBe('2027年1月2日')
    // 按站点时区，不看浏览器：UTC 12-31 18:30 在上海已是次年 1 月 1 日 02:30；「是不是今年」也按上海算
    const ny = '2026-12-31T18:30:00Z'
    expect(day(ny, new Date('2026-12-31T10:00:00Z'), 'Asia/Shanghai')).toBe('2027年1月1日')
    expect(day(ny, new Date('2026-12-31T17:00:00Z'), 'Asia/Shanghai')).toBe('1月1日')
    expect(dayTime(ny, new Date('2026-12-31T17:00:00Z'), 'Asia/Shanghai')).toBe('1月1日 02:30')
    expect(dayTime(ny, new Date('2026-12-31T10:00:00Z'), 'America/Los_Angeles')).toBe('12月31日 10:30')
    expect([periodLabel('month', 1), periodLabel('month', 3), periodLabel('month', 6), periodLabel('one_time', 1), periodLabel('year', 1), periodLabel('month', 12)]).toEqual([
      '1 个月',
      '3 个月',
      '半年',
      '一次',
      '1 年',
      '1 年',
    ])
    expect([planTraffic(STD), planTraffic(BASIC), planTraffic(ONCE), planTraffic({ ...STD, traffic_bytes: null })]).toEqual([
      '每期 100G',
      '每期 50G',
      '共 100G',
      '不限流量',
    ])
  })

  it('planTraffic / resetPriceText：按月重置的订阅套餐说「每月」，其余订阅说「每期」，一次性说「有效期内」', () => {
    const monthly = { ...STD, traffic_reset: 'month' as const, reset: { price: 1000, limit: 2 } }
    expect(planTraffic(monthly)).toBe('每月 100G')
    expect(planTraffic({ ...monthly, traffic_bytes: null })).toBe('不限流量')
    expect(resetPriceText(monthly)).toBe('流量重置 ¥10.00 / 次，每月最多 2 次')
    expect(resetPriceText({ ...monthly, traffic_reset: 'cycle' })).toBe('流量重置 ¥10.00 / 次，每期最多 2 次')
    expect(resetPriceText(ONCE)).toBe('流量重置 ¥5.00 / 次，有效期内最多 2 次')
    expect(resetPriceText(STD)).toBeNull()
  })

  it('resetsLeft：没开 null、不限 Infinity、有上限扣已用', () => {
    expect(resetsLeft({ reset_price: null, reset_limit: 2, resets_used: 0 })).toBeNull()
    expect(resetsLeft({ reset_price: 500, reset_limit: null, resets_used: 0 })).toBe(Number.POSITIVE_INFINITY)
    expect(resetsLeft({ reset_price: 500, reset_limit: 2, resets_used: 1 })).toBe(1)
  })

  it('endAfter：一次性永久 null，有有效天数则顺延', () => {
    const from = new Date('2026-10-01T00:00:00Z')
    expect(endAfter(from, { billing_interval: 'one_time', interval_count: 1, validity_days: null })).toBeNull()
    const end = endAfter(from, { billing_interval: 'one_time', interval_count: 1, validity_days: 30 })
    expect(end?.getUTCDate()).toBe(31)
    expect(end?.getUTCMonth()).toBe(9)
  })
})
