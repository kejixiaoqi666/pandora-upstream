// 支付渠道的新建与编辑表单：类型、支付方式、最低额与手续费、凭据、校验与请求体（12-07 从 billing/logic.ts 拆出，只搬不改）

import { formatMoney, moneyInput, trimPercent } from '../../../core/format'
import type { Provider } from '../billing/schemas'
import { chars, isOffline, methodLabel } from '../billing/logic'
import type { Fields } from '../billing/logic'

// ===========================================================================
// 支付渠道的新建与编辑：易支付、BTCPay、CoinPayments、Coinbase Commerce 可在后台建 / 改；code 与类型建后不可改；
// 凭据只写不读，编辑时留空 = 不改。规则照 payment/service provider_admin.go 的
// normalizeSettings，后端仍是最终裁判（字段错误原样标回表单）。
// ===========================================================================
export const PROVIDER_ADAPTERS = [
  { value: 'epay', label: '易支付' },
  { value: 'btcpay', label: 'BTCPay Server' },
  { value: 'coinpayments', label: 'CoinPayments' },
  { value: 'coinbase', label: 'Coinbase Commerce' },
] as const

export type ProviderAdapter = (typeof PROVIDER_ADAPTERS)[number]['value']

export function adapterLabel(a: string): string {
  return PROVIDER_ADAPTERS.find((x) => x.value === a)?.label ?? a
}

/** 支付类型的写法（与后端 ValidEpayMethod 同口径）：小写字母开头，只含小写字母、数字、下划线，至多一个点（usdt.binance），至多 32 位，offline 保留 */
const METHOD_CODE = /^[a-z][a-z0-9_]*([.][a-z0-9_]+)?$/

export const isMethodCode = (m: string) => m.length <= 32 && m !== 'offline' && METHOD_CODE.test(m)

/** 把文本框里的「alipay, wxpay」拆成数组：逗号（中英文）与空白分隔，去重保序 */
export function parseMethods(text: string): string[] {
  return [...new Set(text.split(/[,，\s]+/).filter((m) => m !== ''))]
}

/** 编辑「支付类型」文本：同步方式数组，默认方式不在新列表里就改成第一个 */
export function setMethodsText(f: ProviderForm, text: string): ProviderForm {
  const methods = parseMethods(text)
  const default_method = methods.includes(f.default_method) ? f.default_method : (methods[0] ?? '')
  return { ...f, methods_text: text, methods, default_method }
}

/** 用户端实际会列出的方式：config.methods 非空用它，否则 default_method（与 PaymentMethods 的 SQL 同口径） */
export function effectiveMethods(p: Pick<Provider, 'methods' | 'default_method'>): string[] {
  if (p.methods.length > 0) return p.methods
  return p.default_method ? [p.default_method] : []
}

export const isEditableProvider = (p: Pick<Provider, 'adapter' | 'code'>) =>
  PROVIDER_ADAPTERS.some((a) => a.value === p.adapter) && !isOffline(p)

export interface ProviderForm {
  adapter: ProviderAdapter
  code: string
  display_name: string
  base_url: string
  /** 通知域名：渠道异步回调发到它，空 = 全局回调前缀 */
  notify_domain: string
  submit_path: string
  api_path: string
  methods: string[]
  /** 「支付类型」文本框原样（逗号分隔）；methods 由它解析而来，两者用 setMethodsText 一起改 */
  methods_text: string
  default_method: string
  allow_private_host: boolean
  /** 最低付款额，元（文本框原样）；提交时换成分 */
  min_amount: string
  /** 固定手续费，元 */
  fee_fixed: string
  /** 比例手续费，百分数文本 */
  fee_percent: string
  merchant_id: string
  key: string
  webhook_secret: string
}

/** 渠道最低付款额的范围（分）：与后端 provider_admin.go 的白名单校验一致，epay 默认 100（¥1.00） */
const MIN_AMOUNT_MIN = 1

const MIN_AMOUNT_MAX = 100_000

const MIN_AMOUNT_DEFAULT = 100

/** 元的文本换成分：最多两位小数，范围 0.01 到 1000；否则 null */
export function parseMinAmount(input: string): number | null {
  const text = input.trim().replace(/^¥/, '')
  if (!/^\d{1,6}(\.\d{1,2})?$/.test(text)) return null
  const [whole = '0', frac = ''] = text.split('.')
  const cents = Number(whole) * 100 + Number(frac.padEnd(2, '0'))
  return cents >= MIN_AMOUNT_MIN && cents <= MIN_AMOUNT_MAX ? cents : null
}

/** 分换成输入框里的元：100 → 1.00 */
export const minAmountText = (cents: number) => moneyInput(cents)

/** 固定手续费（元）→ 分；空串当 0 */
export function parseFeeFixed(input: string): number | null {
  const text = input.trim().replace(/^¥/, '')
  if (text === '') return 0
  if (!/^\d{1,4}(\.\d{1,2})?$/.test(text)) return null
  const [whole = '0', frac = ''] = text.split('.')
  const cents = Number(whole) * 100 + Number(frac.padEnd(2, '0'))
  return cents >= 0 && cents <= 100_000 ? cents : null
}

/** 比例手续费（%）→ 规范化字符串；空串当 '0' */
export function parseFeePercent(input: string): string | null {
  const text = input.trim().replace(/%$/, '')
  if (text === '') return '0'
  if (!/^\d{1,3}(\.\d{1,2})?$/.test(text)) return null
  const n = Number(text)
  if (!Number.isFinite(n) || n < 0 || n > 100) return null
  return trimPercent(text.includes('.') ? text : String(n))
}

export function feeLabel(p: Pick<Provider, 'fee_fixed' | 'fee_percent'>): string {
  const fixed = p.fee_fixed
  const pct = trimPercent(p.fee_percent)
  const pctNum = Number(pct)
  if (fixed === 0 && (pct === '0' || pctNum === 0)) return ''
  const parts: string[] = []
  if (pctNum > 0) parts.push(`${pct}%`)
  if (fixed > 0) parts.push(formatMoney(fixed))
  return parts.length ? `加收 ${parts.join(' + ')}` : ''
}

/** merchant 为空串表示这类渠道没有商户号这一项（界面不画输入框）。 */
export function credentialLabels(adapter: ProviderAdapter): { merchant: string; key: string } {
  if (adapter === 'coinbase') return { merchant: '', key: 'API Key' }
  if (adapter === 'btcpay') return { merchant: 'Store ID', key: 'API Key' }
  if (adapter === 'coinpayments') return { merchant: 'Client ID', key: 'Client Secret' }
  return { merchant: '商户号（pid）', key: '商户密钥' }
}

export const emptyProviderForm = (adapter: ProviderAdapter = 'epay'): ProviderForm => {
  const base = {
    adapter,
    code: '',
    allow_private_host: false,
    min_amount: minAmountText(MIN_AMOUNT_DEFAULT),
    fee_fixed: '0',
    fee_percent: '0',
    merchant_id: '',
    key: '',
    webhook_secret: '',
    notify_domain: '',
  }
  if (adapter === 'btcpay') {
    return {
      ...base,
      display_name: 'BTCPay',
      base_url: '',
      submit_path: '',
      api_path: '',
      methods: [],
      methods_text: '',
      default_method: '',
    }
  }
  if (adapter === 'coinbase') {
    return {
      ...base,
      display_name: 'Coinbase',
      base_url: '',
      submit_path: '',
      api_path: '',
      methods: [],
      methods_text: '',
      default_method: '',
    }
  }
  if (adapter === 'coinpayments') {
    return {
      ...base,
      display_name: 'CoinPayments',
      base_url: 'https://a-api.coinpayments.net',
      submit_path: '',
      api_path: '',
      methods: [],
      methods_text: '',
      default_method: '',
    }
  }
  return {
    ...base,
    display_name: '易支付',
    base_url: '',
    submit_path: '/submit.php',
    api_path: '/api.php',
    methods: ['alipay', 'wxpay'],
    methods_text: 'alipay, wxpay',
    default_method: 'alipay',
  }
}

/** 新建时切换渠道类型：保留编码、最低额、手续费与 allow_private_host */
export function switchAdapter(f: ProviderForm, adapter: ProviderAdapter): ProviderForm {
  const next = emptyProviderForm(adapter)
  return {
    ...next,
    code: f.code,
    min_amount: f.min_amount,
    fee_fixed: f.fee_fixed,
    fee_percent: f.fee_percent,
    allow_private_host: f.allow_private_host,
  }
}

/** 编辑回填：凭据一律空（只写不读）；旧渠道没有 methods 时用 default_method 起步 */
export function providerFormFrom(p: Provider): ProviderForm {
  const adapter: ProviderAdapter = PROVIDER_ADAPTERS.some((a) => a.value === p.adapter) ? (p.adapter as ProviderAdapter) : 'epay'
  const methods = adapter === 'epay' ? effectiveMethods(p) : []
  const picked = methods.length ? methods : adapter === 'epay' ? ['alipay'] : []
  return {
    adapter,
    code: p.code,
    display_name: p.display_name,
    base_url: p.base_url,
    notify_domain: p.notify_domain,
    submit_path: adapter === 'epay' ? p.submit_path || '/submit.php' : '',
    api_path: adapter === 'epay' ? p.api_path || '/api.php' : '',
    methods: picked,
    methods_text: picked.join(', '),
    default_method: adapter === 'epay' ? (picked.includes(p.default_method) ? p.default_method : picked[0]!) : '',
    allow_private_host: p.allow_private_host,
    // 旧渠道没配过最低额时后端按默认值算，表单也从默认值起步
    min_amount: minAmountText(p.min_amount > 0 ? p.min_amount : MIN_AMOUNT_DEFAULT),
    fee_fixed: moneyInput(p.fee_fixed),
    fee_percent: trimPercent(p.fee_percent),
    // 密钥与 Webhook 密钥只写不读：编辑时从空起步，留空 = 不改；商户号回显
    merchant_id: p.merchant_id,
    key: '',
    webhook_secret: '',
  }
}

/** 解析失败或空串回 null */
function parseURL(raw: string): URL | null {
  if (!raw) return null
  try {
    return new URL(raw)
  } catch {
    return null
  }
}

const PROVIDER_CODE = /^[a-z][a-z0-9_-]{1,31}$/

const PROVIDER_PATH = /^\/[A-Za-z0-9._~/-]{0,127}$/

/** 编辑时渠道的现状：密钥与 Webhook 密钥是否已配置（已配置的留空 = 不改）、保存的站点地址（改了地址必须重填密钥） */
export interface ProviderExisting {
  hasCredentials: boolean
  hasWebhookSecret: boolean
  baseURL: string
}

export function providerProblems(f: ProviderForm, mode: 'create' | 'edit', existing?: ProviderExisting): Fields {
  const out: Fields = {}
  if (mode === 'create') {
    if (!PROVIDER_CODE.test(f.code.trim())) out.code = '编码需为 2–32 位小写字母、数字、- 或 _，以字母开头'
    else if (f.code.trim() === 'offline') out.code = 'offline 是系统内置渠道的编码'
  }
  const name = chars(f.display_name)
  if (name < 1 || name > 40) out.display_name = '名称需为 1–40 个字'
  const feeFixed = parseFeeFixed(f.fee_fixed)
  if (feeFixed === null) out.fee_fixed = '写成元，如 0.30，范围 0 到 1000'
  const feePct = parseFeePercent(f.fee_percent)
  if (feePct === null) out.fee_percent = '写成百分数，如 2.5，范围 0 到 100，最多两位小数'
  const base = f.base_url.trim()
  const url = base ? parseURL(base) : null
  // CoinPayments、Coinbase 的地址可留空（后端用官方地址），其余必填；填了就按同一规则校验
  if (base || (f.adapter !== 'coinpayments' && f.adapter !== 'coinbase')) {
    if (!url || (url.protocol !== 'https:' && url.protocol !== 'http:') || url.search || url.hash || url.username)
      out.base_url = '请填写完整的站点地址，如 https://pay.example.com'
    else if (url.protocol !== 'https:' && !f.allow_private_host) out.base_url = '站点地址必须使用 https'
  }
  if (f.adapter === 'epay') {
    for (const key of ['submit_path', 'api_path'] as const) {
      const v = f[key].trim()
      if (v && (!PROVIDER_PATH.test(v) || v.startsWith('//'))) out[key] = '路径需以 / 开头，只含字母、数字与 . _ ~ / -'
    }
    if (f.methods.length === 0) out.methods = '至少填一种支付类型'
    else if (f.methods.length > 8) out.methods = '最多 8 种'
    else if (f.methods.some((m) => !isMethodCode(m))) out.methods = '类型写成小写字母开头的代号，如 alipay、wxpay、usdt.binance（只含小写字母、数字、下划线，至多一个点）'
    else if (!f.methods.includes(f.default_method)) out.default_method = '默认方式必须是已填类型之一'
  }
  // 留空 = 不传：编辑时保留原值、新建按默认 ¥1.00（后端口径）；填了就要合法，不会把空值当 0 发出去
  if (f.min_amount.trim() !== '' && parseMinAmount(f.min_amount) === null) out.min_amount = '写成元，如 1 或 0.50，范围 0.01 到 1000'
  // 新建时凭据必填；编辑时密钥与 Webhook 密钥留空 = 不改，只有渠道还没配过才要填（与后端 provider_admin.go 同口径）
  const edit = mode === 'edit' ? existing : undefined
  const needCreds = !edit?.hasCredentials
  if (f.adapter !== 'coinbase' && needCreds && !f.merchant_id.trim()) out.merchant_id = edit ? '该渠道还没有商户号，需填写' : '必填'
  if (!f.key.trim()) {
    if (needCreds) out.key = edit ? '该渠道还没有密钥，需填写' : '必填'
    // 查单时密钥出现在发往站点地址的请求里：只改地址不能把现有密钥带去别的站点
    else if (edit && base !== edit.baseURL) out.key = '改了站点地址，需要重新填写密钥'
  }
  if ((f.adapter === 'btcpay' || f.adapter === 'coinbase') && !edit?.hasWebhookSecret && !f.webhook_secret.trim())
    out.webhook_secret = edit ? '该渠道还没有 Webhook 密钥，需填写' : '必填'
  return out
}

/** PUT 的请求体没有 code / adapter（后端不收，建后不可改）；密钥与 Webhook 密钥留空原样发空串 = 不改 */
export function providerBody(f: ProviderForm, mode: 'create' | 'edit') {
  const fee_fixed = parseFeeFixed(f.fee_fixed) ?? 0
  const fee_percent = parseFeePercent(f.fee_percent) ?? '0'
  const min = parseMinAmount(f.min_amount)
  const common = {
    display_name: f.display_name.trim(),
    base_url: f.base_url.trim(),
    notify_domain: f.notify_domain.trim(),
    allow_private_host: f.allow_private_host,
    merchant_id: f.merchant_id.trim(),
    key: f.key.trim(),
    fee_fixed,
    fee_percent,
    // 最低付款额只在填了时带：后端把不传（或 0）当作「编辑保留原值、新建用默认」，所以前端从不发 0
    ...(min === null ? {} : { min_amount: min }),
  }
  if (f.adapter === 'epay') {
    const settings = {
      ...common,
      submit_path: f.submit_path.trim(),
      api_path: f.api_path.trim(),
      methods: [...f.methods],
      default_method: f.default_method,
    }
    return mode === 'create' ? { code: f.code.trim(), adapter: f.adapter, ...settings } : settings
  }
  const crypto = {
    ...common,
    ...(f.adapter === 'btcpay' || f.adapter === 'coinbase' ? { webhook_secret: f.webhook_secret.trim() } : {}),
  }
  return mode === 'create' ? { code: f.code.trim(), adapter: f.adapter, ...crypto } : crypto
}

/** 「更多设置」里的字段：有默认值、多数渠道不用动。校验或后端报错落在这里面时要自动展开，不然看不到错在哪 */
const MORE_FIELDS = ['methods', 'default_method', 'fee_fixed', 'fee_percent', 'min_amount', 'notify_domain', 'submit_path', 'api_path', 'allow_private_host']

export const hasMoreError = (errors: Fields): boolean => MORE_FIELDS.some((k) => errors[k])

/** 「更多设置」收起时的一行现状：不展开也知道会按什么收款 */
export function moreSummary(f: ProviderForm): string {
  const parts: string[] = []
  if (f.adapter === 'epay') parts.push(f.methods.map(methodLabel).join('、') || '还没填支付类型')
  const fixed = parseFeeFixed(f.fee_fixed)
  const percent = parseFeePercent(f.fee_percent)
  if (fixed !== null && percent !== null) parts.push(feeLabel({ fee_fixed: fixed, fee_percent: percent }) || '不加收手续费')
  const min = parseMinAmount(f.min_amount)
  if (min !== null) parts.push(`最低 ${formatMoney(min)}`)
  return parts.join(' · ')
}

/** 最低付款额输入框下的说明：留空的含义随新建 / 编辑不同 */
export function minAmountHint(mode: 'create' | 'edit'): string {
  return mode === 'edit' ? '留空表示不改' : `留空按默认 ¥${minAmountText(MIN_AMOUNT_DEFAULT)}`
}
