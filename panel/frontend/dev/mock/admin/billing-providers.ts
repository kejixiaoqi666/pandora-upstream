// 后台假后端：支付渠道设置的校验（从 billing.ts 拆出）

import type { Json, MockResult } from '../types.ts'
import { err, type Provider } from './billing-store.ts'
import { chars, str } from './billing-store.ts'

// ---- 支付渠道写入：照 billing/provider_admin.go / dto.go ----
// 用户 2026-10-07 定：易支付只出支付宝和微信
// 支付类型自由填写（与 Go 的 ValidEpayMethod 同口径）
const METHOD_CODE = /^[a-z][a-z0-9_]*([.][a-z0-9_]+)?$/

const validMethod = (m: string) => m.length <= 32 && m !== 'offline' && METHOD_CODE.test(m)

export const ONLINE_ADAPTERS = ['epay', 'btcpay', 'coinpayments', 'coinbase'] as const

const COINPAYMENTS_DEFAULT = 'https://a-api.coinpayments.net'

const COINBASE_DEFAULT = 'https://api.commerce.coinbase.com'

export const PROVIDER_SETTINGS = [
  'display_name',
  'base_url',
  'notify_domain',
  'submit_path',
  'api_path',
  'methods',
  'default_method',
  'allow_private_host',
  'min_amount',
  'fee_fixed',
  'fee_percent',
  'merchant_id',
  'key',
  'webhook_secret',
] as const

const PROVIDER_PATH = /^\/[A-Za-z0-9._~/-]{0,127}$/

const PRIVATE_HOST = /^(localhost|127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/

/** 解析失败或空串回 null */
function parseURL(raw: string): URL | null {
  if (!raw) return null
  try {
    return new URL(raw)
  } catch {
    return null
  }
}

interface ProviderSettings {
  config: Pick<
    Provider,
    'display_name' | 'base_url' | 'notify_domain' | 'submit_path' | 'api_path' | 'methods' | 'default_method' | 'allow_private_host' | 'fee_fixed' | 'fee_percent'
  >
  min_amount: number | null
  fee_fixed: number
  fee_percent: string
  merchant_id: string
  key: string
  webhook_secret: string
}

/** fee_percent 是 Go 的 *string：不是字符串在解码时就 400；不是十进制数 422（handler），超范围或超过两位小数 422（service） */
function normalizeFeePercent(body: Json, f: Record<string, string>): string | null {
  if (body.fee_percent === undefined || body.fee_percent === null) return null
  const s = str(body.fee_percent).trim()
  if (/[eE]/.test(s) || !/^-?\d+(\.\d+)?$/.test(s)) {
    f.fee_percent = '比例手续费需是数字，如 2.5'
    return null
  }
  const n = Number(s)
  if (n < 0 || n > 100 || (s.split('.')[1]?.length ?? 0) > 2) {
    f.fee_percent = '比例手续费需在 0 到 100 之间，最多两位小数'
    return null
  }
  return n.toFixed(2)
}

export function providerSettings(body: Json, adapter: string): { ok: ProviderSettings } | { fields: Record<string, string> } | { bad: MockResult } {
  const rawMin = body.min_amount
  if (rawMin !== undefined && rawMin !== null && (typeof rawMin !== 'number' || !Number.isInteger(rawMin))) return { bad: err(400, 'bad_request', '请求体不是合法的 JSON') }
  const rawFeeFixed = body.fee_fixed
  if (rawFeeFixed !== undefined && rawFeeFixed !== null && (typeof rawFeeFixed !== 'number' || !Number.isInteger(rawFeeFixed))) return { bad: err(400, 'bad_request', '请求体不是合法的 JSON') }
  if (body.fee_percent !== undefined && body.fee_percent !== null && typeof body.fee_percent !== 'string') return { bad: err(400, 'bad_request', '请求体不是合法的 JSON') }
  const f: Record<string, string> = {}
  const display_name = str(body.display_name).trim()
  if (chars(display_name) < 1 || chars(display_name) > 40) f.display_name = '名称需为 1–40 个字'
  const allow = body.allow_private_host === true
  let base_url = str(body.base_url).trim().replace(/\/+$/, '')
  if (adapter === 'coinpayments' && !base_url) base_url = COINPAYMENTS_DEFAULT.replace(/\/+$/, '')
  if (adapter === 'coinbase' && !base_url) base_url = COINBASE_DEFAULT
  const needBase = adapter === 'epay' || adapter === 'btcpay'
  const url = base_url ? parseURL(base_url) : null
  if (needBase) {
    if (!url || (url.protocol !== 'https:' && url.protocol !== 'http:') || url.search || url.hash || url.username) f.base_url = '请填写完整的站点地址，如 https://pay.example.com'
    else if (url.protocol !== 'https:' && !allow) f.base_url = '站点地址必须使用 https'
    else if (!allow && PRIVATE_HOST.test(url.hostname)) f.base_url = `渠道配置校验未通过：主机 "${url.hostname}" 解析到非公网地址`
  } else if (base_url) {
    if (!url || (url.protocol !== 'https:' && url.protocol !== 'http:') || url.search || url.hash || url.username) f.base_url = '请填写完整的站点地址，如 https://pay.example.com'
    else if (url.protocol !== 'https:' && !allow) f.base_url = '站点地址必须使用 https'
  }
  const notify_domain = str(body.notify_domain).trim().replace(/\/+$/, '').toLowerCase()
  if (notify_domain) {
    const nu = parseURL(notify_domain)
    if (!nu || nu.pathname !== '/' || nu.search || nu.hash || nu.username || notify_domain.length > 200) f.notify_domain = '请填写完整的域名地址，如 https://pay-cb.example.com，不带路径'
    else if (nu.protocol !== 'https:' && !allow) f.notify_domain = '通知域名必须使用 https'
  }
  let submit_path = ''
  let api_path = ''
  const methods: string[] = []
  let default_method = ''
  if (adapter === 'epay') {
    const paths = { submit_path: str(body.submit_path).trim() || '/submit.php', api_path: str(body.api_path).trim() || '/api.php' }
    for (const k of ['submit_path', 'api_path'] as const) if (!PROVIDER_PATH.test(paths[k]) || paths[k].startsWith('//')) f[k] = '路径需以 / 开头，只含字母、数字与 . _ ~ / -'
    submit_path = paths.submit_path
    api_path = paths.api_path
    const raw = Array.isArray(body.methods) ? body.methods.map((m) => str(m).trim()) : []
    for (const m of raw) {
      if (!validMethod(m)) f.methods = '支付类型写成小写字母开头的代号，如 alipay、wxpay、usdt.binance（只含小写字母、数字、下划线，至多一个点）'
      else if (!methods.includes(m)) methods.push(m)
    }
    if (methods.length === 0 && !f.methods) f.methods = '至少填一种支付类型'
    default_method = str(body.default_method).trim() || (methods[0] ?? '')
    if (!f.methods && !methods.includes(default_method)) f.default_method = '默认方式必须是已填类型之一'
  }
  const min_amount = typeof rawMin === 'number' && rawMin !== 0 ? rawMin : null
  if (min_amount !== null && (min_amount < 1 || min_amount > 100_000)) f.min_amount = '最低付款额需在 ¥0.01 到 ¥1000.00 之间'
  let fee_fixed = 0
  if (rawFeeFixed !== undefined && rawFeeFixed !== null) {
    if (rawFeeFixed < 0) f.fee_fixed = '固定手续费不能为负'
    else if (rawFeeFixed > 100_000) f.fee_fixed = '固定手续费需在 ¥0 到 ¥1000.00 之间，最多两位小数'
    else fee_fixed = rawFeeFixed
  }
  const feePercentNorm = normalizeFeePercent(body, f)
  const webhook_secret = str(body.webhook_secret).trim()
  if (webhook_secret && [...webhook_secret].length > 256) f.webhook_secret = 'Webhook 密钥最多 256 个字符'
  if (Object.keys(f).length) return { fields: f }
  const fee_percent = feePercentNorm ?? '0.00'
  return {
    ok: {
      config: {
        display_name,
        base_url,
        notify_domain,
        submit_path,
        api_path,
        methods,
        default_method,
        allow_private_host: allow,
        fee_fixed,
        fee_percent,
      },
      min_amount,
      fee_fixed,
      fee_percent,
      merchant_id: str(body.merchant_id).trim(),
      key: str(body.key).trim(),
      webhook_secret,
    },
  }
}

export function normalizeNotifyBase(raw: string): { ok: string } | { field: string } {
  const v = raw.trim().replace(/\/+$/, '')
  if (v === '') return { ok: '' }
  const u = parseURL(v)
  if (!u || u.protocol !== 'https:' || u.search || u.hash || u.username) return { field: '请填写完整的地址，如 https://pay-cb.example.com，不带查询串' }
  if (v.length > 200) return { field: '请填写完整的地址，如 https://pay-cb.example.com，不带查询串' }
  return { ok: v }
}
