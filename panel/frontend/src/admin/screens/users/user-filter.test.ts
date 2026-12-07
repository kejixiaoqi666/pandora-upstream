import { describe, expect, it } from 'vitest'
import { advBody, advChips, advQuery, filterParam, gbToBytes, isYmd, parseAdv, patchAdv, yuanToCents, type AdvState } from './user-filter'

const q = (s: string) => new URLSearchParams(s)

describe('parseAdv / advQuery', () => {
  it('reads valid values and drops anything malformed', () => {
    expect(
      parseAdv(q('ev=1&hr=1&hn=1&nl=1&ed=%40Example.TEST&cf=2026-11-01&ct=2026-11-07&im=3&rf=%20inv%20&nt=vip')),
    ).toEqual({ ev: '1', hr: '1', hn: '1', nl: '1', ed: 'example.test', cf: '2026-11-01', ct: '2026-11-07', im: '3', rf: 'inv', nt: 'vip' })
    expect(parseAdv(q('ev=2&hr=yes&nl=0&cf=2026-02-30&ct=11-07&lf=x&im=0&im=-1'))).toEqual({})
    expect(parseAdv(q('im=1000001&ed=&rf=%20&nt=' + 'a'.repeat(201)))).toEqual({})
    expect(parseAdv(q('ed=a%20b.com'))).toEqual({})
    expect(parseAdv(q('im=1000000'))).toEqual({ im: '1000000' })
  })

  it('resolves contradictory combinations typed into the address', () => {
    expect(parseAdv(q('nl=1&lf=2026-01-01&lt=2026-01-02'))).toEqual({ nl: '1' })
    expect(parseAdv(q('hr=0&rf=x'))).toEqual({ hr: '0' })
    expect(parseAdv(q('hn=0&nt=x'))).toEqual({ hn: '0' })
    expect(parseAdv(q('cf=2026-02-01&ct=2026-01-01'))).toEqual({ cf: '2026-02-01' })
    expect(parseAdv(q('lf=2026-02-01&lt=2026-01-01'))).toEqual({ lf: '2026-02-01' })
    // 不矛盾的组合原样保留
    expect(parseAdv(q('hr=1&rf=x&hn=1&nt=y&cf=2026-01-01&ct=2026-01-01'))).toEqual({ hr: '1', rf: 'x', hn: '1', nt: 'y', cf: '2026-01-01', ct: '2026-01-01' })
  })

  it('writes back only what is set', () => {
    const out = advQuery({ ev: '1', nt: 'x' })
    expect(out.ev).toBe('1')
    expect(out.nt).toBe('x')
    expect(out.ed).toBeUndefined()
    expect(Object.keys(out)).toHaveLength(23)
  })

  it('round-trips through the query string', () => {
    const adv: AdvState = { ev: '0', cf: '2026-01-02', lf: '2026-03-04', lt: '2026-03-05', hr: '1', rf: 'a b', im: '2' }
    const sp = new URLSearchParams()
    for (const [k, v] of Object.entries(advQuery(adv))) if (v) sp.set(k, v)
    expect(parseAdv(sp)).toEqual(adv)
  })
})

describe('isYmd', () => {
  it('rejects impossible days', () => {
    expect(isYmd('2026-02-28')).toBe(true)
    expect(isYmd('2028-02-29')).toBe(true)
    expect(isYmd('2026-02-29')).toBe(false)
    expect(isYmd('2026-13-01')).toBe(false)
    expect(isYmd('2026-1-1')).toBe(false)
  })
})

describe('patchAdv', () => {
  it('sets, replaces and clears keys', () => {
    expect(patchAdv({ ev: '1' }, { ed: 'a.test' })).toEqual({ ev: '1', ed: 'a.test' })
    expect(patchAdv({ ev: '1' }, { ev: '0' })).toEqual({ ev: '0' })
    expect(patchAdv({ ev: '1', ed: 'a.test' }, { ev: undefined })).toEqual({ ed: 'a.test' })
    expect(patchAdv({ ev: '1' }, { ev: '' })).toEqual({})
  })

  it('never-logged-in and login dates exclude each other', () => {
    expect(patchAdv({ lf: '2026-01-01', lt: '2026-01-02' }, { nl: '1' })).toEqual({ nl: '1' })
    expect(patchAdv({ nl: '1' }, { lf: '2026-01-01' })).toEqual({ lf: '2026-01-01' })
    expect(patchAdv({ nl: '1' }, { lt: '2026-01-01' })).toEqual({ lt: '2026-01-01' })
  })

  it('"no referrer" / "no note" drop their content, and content drops "no ..."', () => {
    expect(patchAdv({ rf: 'x' }, { hr: '0' })).toEqual({ hr: '0' })
    expect(patchAdv({ hr: '0' }, { rf: 'x' })).toEqual({ rf: 'x' })
    expect(patchAdv({ hr: '1' }, { rf: 'x' })).toEqual({ hr: '1', rf: 'x' })
    expect(patchAdv({ nt: 'x' }, { hn: '0' })).toEqual({ hn: '0' })
    expect(patchAdv({ hn: '0' }, { nt: 'x' })).toEqual({ nt: 'x' })
  })

  it('keeps date ranges ordered by pulling the other end along', () => {
    expect(patchAdv({ cf: '2026-01-01', ct: '2026-01-10' }, { cf: '2026-02-01' })).toEqual({ cf: '2026-02-01', ct: '2026-02-01' })
    expect(patchAdv({ cf: '2026-01-05', ct: '2026-01-10' }, { ct: '2026-01-02' })).toEqual({ cf: '2026-01-02', ct: '2026-01-02' })
    expect(patchAdv({ lf: '2026-01-01' }, { lt: '2026-01-01' })).toEqual({ lf: '2026-01-01', lt: '2026-01-01' })
    expect(patchAdv({}, { cf: '2026-05-05' })).toEqual({ cf: '2026-05-05' })
  })
})

describe('advChips', () => {
  it('is empty without conditions', () => {
    expect(advChips({})).toEqual([])
  })

  it('makes one chip per condition and a date range counts once', () => {
    const chips = advChips({ ev: '0', cf: '2026-11-01', ct: '2026-11-07', nl: '1', hr: '1', rf: 'a', im: '3', hn: '0' })
    expect(chips.map((c) => c.label)).toEqual([
      '邮箱未验证',
      '注册 2026-11-01 ~ 2026-11-07',
      '从没登录过',
      '有邀请人',
      '邀请人含「a」',
      '邀请人数 ≥ 3',
      '没有备注',
    ])
    expect(chips[1]!.keys).toEqual(['cf', 'ct'])
  })

  it('writes open and single-day ranges plainly', () => {
    expect(advChips({ cf: '2026-11-01' })[0]!.label).toBe('注册 2026-11-01 起')
    expect(advChips({ lt: '2026-11-07' })[0]!.label).toBe('最近登录 2026-11-07 前')
    expect(advChips({ cf: '2026-11-03', ct: '2026-11-03' })[0]!.label).toBe('注册 2026-11-03')
  })
})

describe('advBody / filterParam', () => {
  it('maps every key to the backend field', () => {
    const body = advBody({ ev: '1', ed: 'a.test', nl: '1', hr: '0', rf: 'x', im: '4', hn: '1', nt: 'vip' })
    expect(body).toEqual({
      email_verified: true,
      email_domain: 'a.test',
      never_logged_in: true,
      has_referrer: false,
      referrer: 'x',
      invitees_min: 4,
      has_note: true,
      note: 'vip',
    })
  })

  it('turns inclusive end dates into the next local midnight', () => {
    const body = advBody({ cf: '2026-11-01', ct: '2026-11-07', lf: '2026-10-01', lt: '2026-10-31' })
    expect(body.created_from).toBe(new Date(2026, 10, 1).toISOString())
    expect(body.created_to).toBe(new Date(2026, 10, 8).toISOString())
    expect(body.last_login_from).toBe(new Date(2026, 9, 1).toISOString())
    // 10 月 31 日含当天，右端是 11 月 1 日零点
    expect(body.last_login_to).toBe(new Date(2026, 10, 1).toISOString())
    expect(new Date(body.created_to!).getTime() - new Date(body.created_from!).getTime()).toBeGreaterThanOrEqual(7 * 23 * 3600_000)
  })

  it('omits the param when nothing is set', () => {
    expect(filterParam({})).toBeUndefined()
    expect(filterParam({ q: 'a', email_verified: false })).toBe('{"q":"a","email_verified":false}')
  })
})

describe('订阅与余额条件', () => {
  const PLAN = '11111111-2222-4333-8444-555555555555'

  it('reads valid values and drops malformed ones', () => {
    expect(parseAdv(q(`pl=${PLAN.toUpperCase()}&ef=2026-11-01&et=2026-11-30&tr=0&bn=10&bx=100.5`))).toEqual({
      pl: PLAN,
      ef: '2026-11-01',
      et: '2026-11-30',
      tr: '0',
      bn: '10',
      bx: '100.5',
    })
    // 套餐不是 uuid、日期不存在、试用不是 1/0、金额多于两位小数 / 负数 / 前导零 / 非数字
    expect(parseAdv(q('pl=abc&ef=2026-02-30&et=x&tr=2&bn=1.234&bx=-1'))).toEqual({})
    expect(parseAdv(q('bn=007&bx=1e3'))).toEqual({})
    expect(parseAdv(q('bn=0&bx=0.05'))).toEqual({ bn: '0', bx: '0.05' })
  })

  it('turns yuan into integer cents without floating point error', () => {
    expect(yuanToCents('0')).toBe(0)
    expect(yuanToCents('1')).toBe(100)
    expect(yuanToCents('1.5')).toBe(150)
    expect(yuanToCents('0.07')).toBe(7)
    // 浮点算 19.99 * 100 会得 1998.9999999999998
    expect(yuanToCents('19.99')).toBe(1999)
    expect(yuanToCents('999999999.99')).toBe(99_999_999_999)
  })

  it('resolves reversed ranges typed into the address', () => {
    expect(parseAdv(q('ef=2026-02-01&et=2026-01-01'))).toEqual({ ef: '2026-02-01' })
    expect(parseAdv(q('bn=10&bx=9.99'))).toEqual({ bn: '10' })
    expect(parseAdv(q('bn=10&bx=10'))).toEqual({ bn: '10', bx: '10' })
    // 10 比 9 大，要按数值比、不能按字符串比
    expect(parseAdv(q('bn=9&bx=10'))).toEqual({ bn: '9', bx: '10' })
  })

  it('patchAdv keeps the new ranges ordered by pulling the other end along', () => {
    expect(patchAdv({ ef: '2026-01-01', et: '2026-01-10' }, { ef: '2026-02-01' })).toEqual({ ef: '2026-02-01', et: '2026-02-01' })
    expect(patchAdv({ ef: '2026-01-05', et: '2026-01-10' }, { et: '2026-01-02' })).toEqual({ ef: '2026-01-02', et: '2026-01-02' })
    expect(patchAdv({ bn: '5', bx: '50' }, { bn: '100' })).toEqual({ bn: '100', bx: '100' })
    expect(patchAdv({ bn: '5', bx: '50' }, { bx: '1' })).toEqual({ bn: '1', bx: '1' })
    expect(patchAdv({ bn: '5' }, { bx: '50' })).toEqual({ bn: '5', bx: '50' })
    expect(patchAdv({ pl: PLAN, tr: '1' }, { pl: undefined })).toEqual({ tr: '1' })
  })

  it('maps to backend fields: end dates are inclusive, money is cents', () => {
    const body = advBody({ pl: PLAN, ef: '2026-11-01', et: '2026-11-07', tr: '1', bn: '1.5', bx: '99' })
    expect(body).toEqual({
      plan_id: PLAN,
      expire_from: new Date(2026, 10, 1).toISOString(),
      expire_to: new Date(2026, 10, 8).toISOString(),
      trial: true,
      balance_min: 150,
      balance_max: 9900,
    })
    // 余额上限 0 元是有意义的条件（只要没余额的人），不能被当成没填
    expect(advBody({ bx: '0' })).toEqual({ balance_max: 0 })
    expect(advBody({ tr: '0' })).toEqual({ trial: false })
  })

  it('chips name the plan and write ranges plainly', () => {
    const names = (id: string) => (id === PLAN ? '标准版' : undefined)
    const labels = (adv: AdvState) => advChips(adv, names).map((c) => c.label)
    expect(labels({ pl: PLAN, tr: '1', ef: '2026-11-01', et: '2026-11-07', bn: '10', bx: '100' })).toEqual([
      '套餐 标准版',
      '到期 2026-11-01 ~ 2026-11-07',
      '领过试用',
      '余额 10 ~ 100 元',
    ])
    expect(labels({ pl: '99999999-2222-4333-8444-555555555555' })).toEqual(['套餐 指定套餐'])
    expect(labels({ bn: '10' })).toEqual(['余额 ≥ 10 元'])
    expect(labels({ bx: '0' })).toEqual(['余额 ≤ 0 元'])
    expect(labels({ tr: '0', et: '2026-11-07' })).toEqual(['到期 2026-11-07 前', '没领过试用'])
    expect(advChips({ ef: '2026-11-03', et: '2026-11-03' })[0]!.keys).toEqual(['ef', 'et'])
  })

  describe('流量用量与累计付款', () => {
    it('reads valid values and drops malformed ones', () => {
      expect(parseAdv(q('un=1.5&ux=500&up=80&pn=10&px=99.5'))).toEqual({ un: '1.5', ux: '500', up: '80', pn: '10', px: '99.5' })
      // 流量最多两位小数、不带前导零、不超过 1 PiB（1048576 GB）；比例是 1–1000 的整数
      expect(parseAdv(q('un=1.234&ux=-1'))).toEqual({})
      expect(parseAdv(q('un=007&ux=1e3'))).toEqual({})
      expect(parseAdv(q('un=1048576'))).toEqual({ un: '1048576' })
      expect(parseAdv(q('un=1048577'))).toEqual({})
      expect(parseAdv(q('up=0&pn=abc'))).toEqual({})
      expect(parseAdv(q('up=1000'))).toEqual({ up: '1000' })
      expect(parseAdv(q('up=1001'))).toEqual({})
      expect(parseAdv(q('up=80.5'))).toEqual({})
    })

    it('turns GB into integer bytes (1 GB = 2^30)', () => {
      expect(gbToBytes('0')).toBe(0)
      expect(gbToBytes('1')).toBe(1_073_741_824)
      expect(gbToBytes('1.5')).toBe(1_610_612_736)
      expect(gbToBytes('0.01')).toBe(10_737_418)
      expect(gbToBytes('1048576')).toBe(2 ** 50)
    })

    it('resolves reversed ranges by number, not by string', () => {
      expect(parseAdv(q('un=10&ux=9.5'))).toEqual({ un: '10' })
      expect(parseAdv(q('un=9&ux=10'))).toEqual({ un: '9', ux: '10' })
      expect(parseAdv(q('pn=100&px=99.99'))).toEqual({ pn: '100' })
      expect(patchAdv({ un: '5', ux: '50' }, { un: '100' })).toEqual({ un: '100', ux: '100' })
      expect(patchAdv({ pn: '5', px: '50' }, { px: '1' })).toEqual({ pn: '1', px: '1' })
      // 流量和付款是两对，互不牵连
      expect(patchAdv({ un: '5', px: '50' }, { un: '100' })).toEqual({ un: '100', px: '50' })
    })

    it('maps to backend fields: GB to bytes, yuan to cents, percent as number', () => {
      expect(advBody({ un: '1', ux: '2.5', up: '80', pn: '10.5', px: '200' })).toEqual({
        traffic_used_min: 1_073_741_824,
        traffic_used_max: 2_684_354_560,
        traffic_pct_min: 80,
        paid_min: 1050,
        paid_max: 20000,
      })
      // 上限 0 是有意义的条件（只要没用过的人 / 没付过钱的人）
      expect(advBody({ ux: '0' })).toEqual({ traffic_used_max: 0 })
      expect(advBody({ px: '0' })).toEqual({ paid_max: 0 })
    })

    it('chips write ranges plainly', () => {
      const labels = (adv: AdvState) => advChips(adv).map((c) => c.label)
      expect(labels({ un: '1', ux: '5' })).toEqual(['已用流量 1 ~ 5 GB'])
      expect(labels({ un: '1' })).toEqual(['已用流量 ≥ 1 GB'])
      expect(labels({ ux: '0' })).toEqual(['已用流量 ≤ 0 GB'])
      expect(labels({ up: '80' })).toEqual(['已用比例 ≥ 80%'])
      expect(labels({ pn: '10', px: '100' })).toEqual(['累计付款 10 ~ 100 元'])
      expect(labels({ px: '0' })).toEqual(['累计付款 ≤ 0 元'])
      expect(advChips({ un: '1', ux: '2' })[0]!.keys).toEqual(['un', 'ux'])
      expect(advChips({ pn: '1', px: '2' })[0]!.keys).toEqual(['pn', 'px'])
    })
  })
})
