import { describe, expect, it } from 'vitest'
import { formatDateTime } from '../../../core/format'
import {
  providerTestText,
  secretLine,
  moveCode,
  providerKind,
  providerMode,
  providerRowEntries,
  providerNote,
  providerTag,
  commonMinAmount,
  rateLabel,
  routeView,
  supportsRoutingRole,
  todayLabel,
  toggleBody,
} from './providers'
import {
  adapterLabel,
  effectiveMethods,
  credentialLabels,
  emptyProviderForm,
  feeLabel,
  isEditableProvider,
  minAmountHint,
  minAmountText,
  parseFeeFixed,
  parseFeePercent,
  parseMinAmount,
  providerBody,
  providerFormFrom,
  providerProblems,
  isMethodCode,
  parseMethods,
  setMethodsText,
} from './provider-form'
import type { Provider } from '../billing/schemas'

describe('late payments, providers and adjustments', () => {
  const provider = (over: Partial<Provider>): Provider => ({
    id: 'x',
    code: 'epay',
    adapter: 'epay',
    display_name: '聚合收银台',
    enabled: true,
    accepting_new: true,
    routing_role: 'normal',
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

  it('只省略已展示健康的方式，零样本不写成失败，原因与时间可独立出现', () => {
    const route = { method: 'alipay', state: 'recovering', reason: '下单超时', samples: 0, successes: 0, weight: 10 } as const
    const now = new Date('2026-09-24T12:00:00Z')
    const note = providerNote(provider({ routes: [route] }), now).text
    expect(note).toContain('微信支付')
    expect(note).not.toContain('支付宝')
    expect(routeView(route)).toMatchObject({ method: '支付宝', label: '恢复中', issue: '下单超时', sample: '近期暂无有效样本' })
    const at = now.toISOString()
    expect(routeView({ ...route, method: 'custom', reason: '', last_issue_at: at, samples: 3 })).toMatchObject({
      method: 'custom', issue: `最近异常 ${formatDateTime(at)}`, sample: '近期独立用户 0/3 成功',
    })
  })

  it('仅微信或支付宝可选角色，暂停收新单不隐藏角色', () => {
    expect(supportsRoutingRole(provider({ methods: ['qqpay', 'wxpay'] }))).toBe(true)
    expect(supportsRoutingRole(provider({ methods: [], default_method: 'alipay', accepting_new: false }))).toBe(true)
    expect(supportsRoutingRole(provider({ methods: ['qqpay'] }))).toBe(false)
    expect(supportsRoutingRole(provider({ adapter: 'btcpay' }))).toBe(false)
    expect(supportsRoutingRole(provider({ code: 'offline' }))).toBe(false)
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
